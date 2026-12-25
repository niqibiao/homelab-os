package main

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"homelab-agent/internal/config"
	"homelab-agent/internal/drive"
	"homelab-agent/internal/httpx"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

var uploadReadIdleTimeout = 60 * time.Second

type deadlineRefreshReadCloser struct {
	io.ReadCloser
	rc      *http.ResponseController
	timeout time.Duration
}

func (d *deadlineRefreshReadCloser) Read(p []byte) (int, error) {
	n, err := d.ReadCloser.Read(p)
	if n > 0 {
		_ = d.rc.SetReadDeadline(time.Now().Add(d.timeout))
	}
	return n, err
}

func extendUploadReadDeadline(w http.ResponseWriter, r *http.Request) {
	timeout := uploadReadIdleTimeout
	if timeout <= 0 {
		timeout = 60 * time.Second
	}
	rc := http.NewResponseController(w)
	_ = rc.SetReadDeadline(time.Now().Add(timeout))
	if r.Body != nil {
		r.Body = &deadlineRefreshReadCloser{
			ReadCloser: r.Body,
			rc:         rc,
			timeout:    timeout,
		}
	}
}

type batchRenameItem struct {
	From string `json:"from"`
	To   string `json:"to"`
}

type batchRenameOp struct {
	from    string
	to      string
	srcPath string
	tmpPath string
	dstPath string
}

type driveDeleteItem struct {
	name      string
	fullPath  string
	isSymlink bool
}

type driveMoveOp struct {
	name string
	src  string
	dst  string
}

var fileRenameNoReplace = renameNoReplace

type fileWritesDeps interface {
	Confirmed(r *http.Request, op, target string) bool
	RecordAudit(kind, level, summary string, fields map[string]string)
	SiteConfig() *config.SiteConfig
}

type agentFileWritesDeps struct{ a *Agent }

func (d agentFileWritesDeps) Confirmed(r *http.Request, op, target string) bool {
	return d.a.confirmed(r, op, target)
}

func (d agentFileWritesDeps) RecordAudit(kind, level, summary string, fields map[string]string) {
	d.a.recordAudit(kind, level, summary, fields)
}

func (d agentFileWritesDeps) SiteConfig() *config.SiteConfig {
	return d.a.siteConfig()
}

type fileWritesRoutes struct{ deps fileWritesDeps }

func (h fileWritesRoutes) register(mux *http.ServeMux) {
	mux.HandleFunc("/api/v1/files/batch-rename", h.handleFilesBatchRename)
	mux.HandleFunc("/api/v1/files/delete", h.handleFilesDelete)
	mux.HandleFunc("/api/v1/files/mkdir", h.handleFilesMkdir)
	mux.HandleFunc("/api/v1/files/move", h.handleFilesMove)
	mux.HandleFunc("/api/v1/files/upload", h.handleFilesUpload)
}

// pinDriveDir holds the validated directory open so the following writes cannot be
// redirected by a symlink that another user of the share swaps in.
func pinDriveDir(w http.ResponseWriter, base, dir string) (string, func(), bool) {
	pinned, release, err := drive.PinDir(base, dir)
	if err != nil {
		writeJSONStatus(w, http.StatusConflict, map[string]any{"ok": false, "error": "目录已变化，请刷新后重试"})
		return "", nil, false
	}
	return pinned, release, true
}

func (h fileWritesRoutes) handleFilesBatchRename(w http.ResponseWriter, r *http.Request) {
	if !requireSharedStorage(w, h.deps.SiteConfig()) {
		return
	}
	if r.Method != http.MethodPost {
		writeAPIError(w, http.StatusMethodNotAllowed, httpx.CodeMethodNotAllowed, "method not allowed")
		return
	}
	var body struct {
		Root  string            `json:"root"`
		Dir   string            `json:"dir"`
		Items []batchRenameItem `json:"items"`
	}
	if err := decodeJSONBody(w, r, &body, 256*1024); err != nil {
		writeDecodeJSONError(w, err, "bad json")
		return
	}
	if len(body.Items) == 0 || len(body.Items) > 500 {
		writeJSONStatus(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "重命名项数需在 1 ~ 500 之间"})
		return
	}
	if !driveFilesMu.TryLock() {
		writeJSONStatus(w, http.StatusConflict, map[string]any{"ok": false, "error": "其他文件操作正在进行，请稍后再试"})
		return
	}
	defer driveFilesMu.Unlock()
	root, realBase, realDir, cleanRel, status, errMsg := writableDriveDir(strings.TrimSpace(body.Root), body.Dir)
	if errMsg != "" {
		writeJSONStatus(w, status, map[string]any{"ok": false, "error": errMsg})
		return
	}
	dirInfo, err := os.Stat(realDir)
	if err != nil || !dirInfo.IsDir() {
		writeJSONStatus(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "目标目录不存在"})
		return
	}
	ops, status, errMsg := validateBatchRenameOps(root, realBase, realDir, cleanRel, body.Items)
	if errMsg != "" {
		writeJSONStatus(w, status, map[string]any{"ok": false, "error": errMsg})
		return
	}
	if len(ops) == 0 {
		writeJSON(w, map[string]any{"ok": true, "renamed": 0})
		return
	}
	pinned, release, ok := pinDriveDir(w, realBase, realDir)
	if !ok {
		return
	}
	defer release()
	for i := range ops {
		ops[i].srcPath, ops[i].dstPath = filepath.Join(pinned, ops[i].from), filepath.Join(pinned, ops[i].to)
	}
	if status, rbOk, errMsg := executeTwoPhaseRename(pinned, ops); errMsg != "" {
		writeJSONStatus(w, status, map[string]any{"ok": false, "rolledBack": rbOk, "error": errMsg})
		return
	}
	h.deps.RecordAudit("operation", "notice", fmt.Sprintf("批量重命名 %d 项文件", len(ops)), map[string]string{
		"root": root.ID, "dir": cleanRel, "count": strconv.Itoa(len(ops)), "client": requestClientIP(r),
	})
	writeJSON(w, map[string]any{"ok": true, "renamed": len(ops)})
}

func validateBatchRenameOps(root driveFileRoot, realBase, realDir, cleanRel string, items []batchRenameItem) ([]batchRenameOp, int, string) {
	// Read existing entries for case-insensitive conflict detection (critical on exFAT volumes).
	dirEntries, err := os.ReadDir(realDir)
	if err != nil {
		return nil, http.StatusInternalServerError, "无法读取目录"
	}
	caseInsensitiveFS := strings.EqualFold(root.Filesystem, "exfat") || strings.EqualFold(root.Filesystem, "vfat")
	normKey := func(name string) string {
		if caseInsensitiveFS {
			return strings.ToLower(name)
		}
		return name
	}
	existingKeys := make(map[string]string, len(dirEntries))
	for _, de := range dirEntries {
		existingKeys[normKey(de.Name())] = de.Name()
	}

	seenFrom := make(map[string]bool, len(items))
	seenTo := make(map[string]bool, len(items))
	mounts := mountedPaths()
	ops := make([]batchRenameOp, 0, len(items))

	for _, it := range items {
		from := it.From
		to := strings.TrimSpace(it.To)
		if protectedEntry(root, cleanRel, from) || protectedEntry(root, cleanRel, to) {
			return nil, http.StatusForbidden, fmt.Sprintf("系统关键目录 %s 禁止重命名", from)
		}
		if !isValidFileName(from) || !isValidFileName(to) {
			return nil, http.StatusBadRequest, fmt.Sprintf("非法文件名: %q -> %q", from, to)
		}
		if caseInsensitiveFS && (strings.ContainsAny(to, `:*?"<>|`) || strings.HasSuffix(to, ".")) {
			return nil, http.StatusBadRequest, fmt.Sprintf("exFAT 硬盘不支持该字符或以点结尾: %q", to)
		}
		if from == to {
			continue
		}
		fk, tk := normKey(from), normKey(to)
		if seenFrom[fk] {
			return nil, http.StatusBadRequest, "重复的源文件: " + from
		}
		if seenTo[tk] {
			return nil, http.StatusConflict, "目标文件名冲突: " + to
		}
		seenFrom[fk], seenTo[tk] = true, true

		srcPath := filepath.Join(realDir, from)
		fi, err := os.Lstat(srcPath)
		if err != nil {
			return nil, http.StatusNotFound, "源文件不存在: " + from
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			if resolved, rerr := filepath.EvalSymlinks(srcPath); rerr != nil || !isSubpath(realBase, resolved) {
				return nil, http.StatusForbidden, "禁止重命名越界软链接: " + from
			}
		}
		if fi.IsDir() && containsMount(srcPath, mounts) {
			return nil, http.StatusForbidden, "目录包含挂载点，禁止移动或重命名"
		}
		ops = append(ops, batchRenameOp{
			from:    from,
			to:      to,
			srcPath: srcPath,
			dstPath: filepath.Join(realDir, to),
		})
	}

	for _, op := range ops {
		tk := normKey(op.to)
		if existingName, exists := existingKeys[tk]; exists && !seenFrom[tk] {
			return nil, http.StatusConflict, fmt.Sprintf("目标文件已存在: %s (冲突于 %s)", op.to, existingName)
		}
	}
	return ops, http.StatusOK, ""
}

func executeTwoPhaseRename(realDir string, ops []batchRenameOp) (int, bool, string) {
	// Two-phase atomic-style rename using unique temporary names to handle swaps, shifts, and case-only renames on exFAT.
	var nonce [6]byte
	_, _ = rand.Read(nonce[:])
	nonceHex := hex.EncodeToString(nonce[:])
	for i := range ops {
		ops[i].tmpPath = filepath.Join(realDir, fmt.Sprintf(".hl_rename_%s_%d", nonceHex, i))
	}

	movedToTmp := 0
	for i, op := range ops {
		if err := fileRenameNoReplace(op.srcPath, op.tmpPath); err != nil {
			rbOk := true
			for j := movedToTmp - 1; j >= 0; j-- {
				if rerr := fileRenameNoReplace(ops[j].tmpPath, ops[j].srcPath); rerr != nil {
					rbOk = false
				}
			}
			statusCode := http.StatusInternalServerError
			if os.IsExist(err) {
				statusCode = http.StatusConflict
			}
			return statusCode, rbOk, fmt.Sprintf("重命名失败 (%s)", op.from)
		}
		movedToTmp = i + 1
	}

	movedToDst := 0
	for i, op := range ops {
		if err := fileRenameNoReplace(op.tmpPath, op.dstPath); err != nil {
			rbOk := true
			for j := movedToDst - 1; j >= 0; j-- {
				if rerr := fileRenameNoReplace(ops[j].dstPath, ops[j].tmpPath); rerr != nil {
					rbOk = false
				}
			}
			for j := len(ops) - 1; j >= 0; j-- {
				if rerr := fileRenameNoReplace(ops[j].tmpPath, ops[j].srcPath); rerr != nil {
					rbOk = false
				}
			}
			statusCode := http.StatusInternalServerError
			if os.IsExist(err) {
				statusCode = http.StatusConflict
			}
			return statusCode, rbOk, fmt.Sprintf("写入目标文件名失败 (%s)", op.to)
		}
		movedToDst = i + 1
	}
	return http.StatusOK, true, ""
}

func (h fileWritesRoutes) handleFilesDelete(w http.ResponseWriter, r *http.Request) {
	if !requireSharedStorage(w, h.deps.SiteConfig()) {
		return
	}
	if r.Method != http.MethodPost {
		writeAPIError(w, http.StatusMethodNotAllowed, httpx.CodeMethodNotAllowed, "method not allowed")
		return
	}
	var body struct {
		Root  string   `json:"root"`
		Dir   string   `json:"dir"`
		Names []string `json:"names"`
	}
	if err := decodeJSONBody(w, r, &body, 256*1024); err != nil {
		writeDecodeJSONError(w, err, "bad json")
		return
	}
	if len(body.Names) == 0 || len(body.Names) > 500 {
		writeJSONStatus(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "删除项数需在 1 ~ 500 之间"})
		return
	}
	if !driveFilesMu.TryLock() {
		writeJSONStatus(w, http.StatusConflict, map[string]any{"ok": false, "error": "其他文件操作正在进行，请稍后再试"})
		return
	}
	defer driveFilesMu.Unlock()
	root, realBase, realDir, cleanRel, status, errMsg := writableDriveDir(strings.TrimSpace(body.Root), body.Dir)
	if errMsg != "" {
		writeJSONStatus(w, status, map[string]any{"ok": false, "error": errMsg})
		return
	}
	dirInfo, err := os.Stat(realDir)
	if err != nil || !dirInfo.IsDir() {
		writeJSONStatus(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "目标目录不存在"})
		return
	}
	for _, name := range body.Names {
		if !isValidFileName(name) {
			writeJSONStatus(w, http.StatusBadRequest, map[string]any{"ok": false, "error": fmt.Sprintf("非法文件名: %q", name)})
			return
		}
		if protectedEntry(root, cleanRel, name) {
			writeJSONStatus(w, http.StatusForbidden, map[string]any{"ok": false, "error": fmt.Sprintf("系统核心目录 %s 受保护，禁止删除", name)})
			return
		}
	}
	confirmTarget := driveDeleteTarget(root.ID, cleanRel, body.Names)
	if !h.deps.Confirmed(r, "drive-delete", confirmTarget) {
		writeJSONStatus(w, http.StatusPreconditionRequired, map[string]any{
			"ok":            false,
			"error":         "需要二次确认",
			"confirmOp":     "drive-delete",
			"confirmTarget": confirmTarget,
		})
		return
	}
	targets, status, errMsg := collectDeleteTargets(root, realBase, realDir, body.Names)
	if errMsg != "" {
		writeJSONStatus(w, status, map[string]any{"ok": false, "error": errMsg})
		return
	}
	pinned, release, ok := pinDriveDir(w, realBase, realDir)
	if !ok {
		return
	}
	defer release()
	deleted := 0
	for _, t := range targets {
		var derr error
		t.fullPath = filepath.Join(pinned, t.name)
		if t.isSymlink {
			derr = os.Remove(t.fullPath)
		} else {
			derr = os.RemoveAll(t.fullPath)
		}
		if derr != nil {
			h.deps.RecordAudit("operation", "warn", fmt.Sprintf("永久删除中断（已删 %d 项）", deleted), map[string]string{
				"root": body.Root, "dir": cleanRel, "failed": t.name, "client": requestClientIP(r),
			})
			writeJSONStatus(w, http.StatusInternalServerError, map[string]any{
				"ok":      false,
				"deleted": deleted,
				"error":   fmt.Sprintf("删除 %s 失败", t.name),
			})
			return
		}
		deleted++
	}
	h.deps.RecordAudit("operation", "warn", fmt.Sprintf("永久删除 %d 项文件", deleted), map[string]string{"root": body.Root, "dir": cleanRel, "client": requestClientIP(r)})
	writeJSON(w, map[string]any{"ok": true, "deleted": deleted})
}

func collectDeleteTargets(root driveFileRoot, realBase, realDir string, names []string) ([]driveDeleteItem, int, string) {
	seen := make(map[string]bool, len(names))
	targets := make([]driveDeleteItem, 0, len(names))
	mounts := mountedPaths()
	caseInsensitive := strings.EqualFold(root.Filesystem, "exfat") || strings.EqualFold(root.Filesystem, "vfat")
	for _, name := range names {
		key := name
		if caseInsensitive {
			key = strings.ToLower(name)
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		targetPath := filepath.Join(realDir, name)
		if !isSubpath(realBase, targetPath) || targetPath == realBase {
			return nil, http.StatusForbidden, "路径越界，禁止删除"
		}
		fi, lerr := os.Lstat(targetPath)
		if lerr != nil {
			return nil, http.StatusNotFound, "文件或目录不存在: " + name
		}
		if fi.IsDir() && containsMount(targetPath, mounts) {
			return nil, http.StatusForbidden, "目录包含挂载点，禁止删除"
		}
		targets = append(targets, driveDeleteItem{
			name:      name,
			fullPath:  targetPath,
			isSymlink: fi.Mode()&os.ModeSymlink != 0,
		})
	}
	return targets, http.StatusOK, ""
}

func (h fileWritesRoutes) handleFilesMkdir(w http.ResponseWriter, r *http.Request) {
	if !requireSharedStorage(w, h.deps.SiteConfig()) {
		return
	}
	if r.Method != http.MethodPost {
		writeAPIError(w, http.StatusMethodNotAllowed, httpx.CodeMethodNotAllowed, "method not allowed")
		return
	}
	var body struct {
		Root string `json:"root"`
		Dir  string `json:"dir"`
		Name string `json:"name"`
	}
	if err := decodeJSONBody(w, r, &body, 8192); err != nil {
		writeDecodeJSONError(w, err, "bad json")
		return
	}
	name := strings.TrimSpace(body.Name)
	if !isValidFileName(name) {
		writeJSONStatus(w, http.StatusBadRequest, map[string]any{"ok": false, "error": fmt.Sprintf("非法文件夹名: %q", name)})
		return
	}
	if !driveFilesMu.TryLock() {
		writeJSONStatus(w, http.StatusConflict, map[string]any{"ok": false, "error": "其他文件操作正在进行，请稍后再试"})
		return
	}
	defer driveFilesMu.Unlock()
	root, realBase, realDir, cleanRel, status, errMsg := writableDriveDir(strings.TrimSpace(body.Root), body.Dir)
	if errMsg != "" {
		writeJSONStatus(w, status, map[string]any{"ok": false, "error": errMsg})
		return
	}
	caseInsensitiveFS := strings.EqualFold(root.Filesystem, "exfat") || strings.EqualFold(root.Filesystem, "vfat")
	if caseInsensitiveFS && (strings.ContainsAny(name, `:*?"<>|`) || strings.HasSuffix(name, ".")) {
		writeJSONStatus(w, http.StatusBadRequest, map[string]any{"ok": false, "error": fmt.Sprintf("exFAT 硬盘不支持该字符或以点结尾: %q", name)})
		return
	}
	targetPath := filepath.Join(realDir, name)
	if !isSubpath(realBase, targetPath) {
		writeJSONStatus(w, http.StatusForbidden, map[string]any{"ok": false, "error": "路径越界"})
		return
	}
	if protectedEntry(root, cleanRel, name) {
		writeJSONStatus(w, http.StatusForbidden, map[string]any{"ok": false, "error": "受保护的系统目录"})
		return
	}
	pinned, release, ok := pinDriveDir(w, realBase, realDir)
	if !ok {
		return
	}
	defer release()
	if err := os.Mkdir(filepath.Join(pinned, name), 0o755); err != nil {
		if os.IsExist(err) {
			writeJSONStatus(w, http.StatusConflict, map[string]any{"ok": false, "error": "同名文件或文件夹已存在: " + name})
			return
		}
		writeJSONStatus(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "新建文件夹失败"})
		return
	}
	newRel := path.Clean("/" + strings.TrimPrefix(cleanRel, "/") + "/" + name)
	h.deps.RecordAudit("operation", "info", "新建文件夹 "+name, map[string]string{
		"root": root.ID, "dir": cleanRel, "path": newRel, "client": requestClientIP(r),
	})
	writeJSON(w, map[string]any{"ok": true, "path": newRel})
}

func (h fileWritesRoutes) handleFilesMove(w http.ResponseWriter, r *http.Request) {
	if !requireSharedStorage(w, h.deps.SiteConfig()) {
		return
	}
	if r.Method != http.MethodPost {
		writeAPIError(w, http.StatusMethodNotAllowed, httpx.CodeMethodNotAllowed, "method not allowed")
		return
	}
	var body struct {
		Root    string   `json:"root"`
		FromDir string   `json:"fromDir"`
		ToDir   string   `json:"toDir"`
		Names   []string `json:"names"`
	}
	if err := decodeJSONBody(w, r, &body, 256*1024); err != nil {
		writeDecodeJSONError(w, err, "bad json")
		return
	}
	if len(body.Names) == 0 || len(body.Names) > 500 {
		writeJSONStatus(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "移动项数需在 1 ~ 500 之间"})
		return
	}
	if !driveFilesMu.TryLock() {
		writeJSONStatus(w, http.StatusConflict, map[string]any{"ok": false, "error": "其他文件操作正在进行，请稍后再试"})
		return
	}
	defer driveFilesMu.Unlock()
	rootID := strings.TrimSpace(body.Root)
	root, realBase, realFrom, cleanFrom, status, errMsg := writableDriveDir(rootID, body.FromDir)
	if errMsg != "" {
		writeJSONStatus(w, status, map[string]any{"ok": false, "error": errMsg})
		return
	}
	_, _, realTo, cleanTo, status2, errMsg2 := writableDriveDir(rootID, body.ToDir)
	if errMsg2 != "" {
		writeJSONStatus(w, status2, map[string]any{"ok": false, "error": errMsg2})
		return
	}
	if cleanFrom == cleanTo {
		writeJSON(w, map[string]any{"ok": true, "moved": 0})
		return
	}
	toInfo, err := os.Stat(realTo)
	if err != nil || !toInfo.IsDir() {
		writeJSONStatus(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "目标文件夹不存在"})
		return
	}
	ops, status, errMsg := collectMoveOps(root, realBase, realFrom, realTo, cleanFrom, cleanTo, body.Names)
	if errMsg != "" {
		writeJSONStatus(w, status, map[string]any{"ok": false, "error": errMsg})
		return
	}
	pinnedFrom, releaseFrom, ok := pinDriveDir(w, realBase, realFrom)
	if !ok {
		return
	}
	defer releaseFrom()
	pinnedTo, releaseTo, ok := pinDriveDir(w, realBase, realTo)
	if !ok {
		return
	}
	defer releaseTo()
	for i := range ops {
		ops[i].src, ops[i].dst = filepath.Join(pinnedFrom, ops[i].name), filepath.Join(pinnedTo, ops[i].name)
	}
	moved := 0
	for i, op := range ops {
		if err := fileRenameNoReplace(op.src, op.dst); err != nil {
			rbOk := true
			for j := i - 1; j >= 0; j-- {
				if rbErr := fileRenameNoReplace(ops[j].dst, ops[j].src); rbErr != nil {
					rbOk = false
				}
			}
			sc := http.StatusInternalServerError
			if os.IsExist(err) {
				sc = http.StatusConflict
			}
			writeJSONStatus(w, sc, map[string]any{"ok": false, "rolledBack": rbOk, "error": fmt.Sprintf("移动 %s 失败（目标可能已存在同名项）", op.name)})
			return
		}
		moved++
	}
	h.deps.RecordAudit("operation", "notice", fmt.Sprintf("移动 %d 项文件", moved), map[string]string{
		"root": root.ID, "fromDir": cleanFrom, "toDir": cleanTo, "count": strconv.Itoa(moved), "client": requestClientIP(r),
	})
	writeJSON(w, map[string]any{"ok": true, "moved": moved})
}

func collectMoveOps(root driveFileRoot, realBase, realFrom, realTo, cleanFrom, cleanTo string, names []string) ([]driveMoveOp, int, string) {
	seen := make(map[string]bool, len(names))
	mounts := mountedPaths()
	ops := make([]driveMoveOp, 0, len(names))
	caseInsensitive := strings.EqualFold(root.Filesystem, "exfat") || strings.EqualFold(root.Filesystem, "vfat")
	for _, name := range names {
		if !isValidFileName(name) {
			return nil, http.StatusBadRequest, fmt.Sprintf("非法文件名: %q", name)
		}
		if protectedEntry(root, cleanFrom, name) || protectedEntry(root, cleanTo, name) {
			return nil, http.StatusForbidden, fmt.Sprintf("系统核心目录 %s 受保护，禁止移动", name)
		}
		key := name
		if caseInsensitive {
			key = strings.ToLower(name)
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		src := filepath.Join(realFrom, name)
		dst := filepath.Join(realTo, name)
		if !isSubpath(realBase, src) || !isSubpath(realBase, dst) {
			return nil, http.StatusForbidden, "路径越界"
		}
		fi, lerr := os.Lstat(src)
		if lerr != nil {
			return nil, http.StatusNotFound, "源文件不存在: " + name
		}
		if fi.IsDir() && (realTo == src || isSubpath(src, realTo)) {
			return nil, http.StatusBadRequest, fmt.Sprintf("不能将文件夹 %s 移动到自身或其子目录中", name)
		}
		if fi.IsDir() && containsMount(src, mounts) {
			return nil, http.StatusForbidden, "目录包含挂载点，禁止移动或重命名"
		}
		ops = append(ops, driveMoveOp{name: name, src: src, dst: dst})
	}
	return ops, http.StatusOK, ""
}

func (h fileWritesRoutes) handleFilesUpload(w http.ResponseWriter, r *http.Request) {
	if !requireSharedStorage(w, h.deps.SiteConfig()) {
		return
	}
	if r.Method != http.MethodPost {
		writeAPIError(w, http.StatusMethodNotAllowed, httpx.CodeMethodNotAllowed, "method not allowed")
		return
	}
	extendUploadReadDeadline(w, r)
	rootID := strings.TrimSpace(r.URL.Query().Get("root"))
	dirRel := r.URL.Query().Get("dir")
	if !driveFilesMu.TryLock() {
		writeJSONStatus(w, http.StatusConflict, map[string]any{"ok": false, "error": "其他文件操作正在进行，请稍后再试"})
		return
	}
	defer driveFilesMu.Unlock()
	root, realBase, realDir, cleanRel, status, errMsg := writableDriveDir(rootID, dirRel)
	if errMsg != "" {
		writeJSONStatus(w, status, map[string]any{"ok": false, "error": errMsg})
		return
	}
	dirInfo, err := os.Stat(realDir)
	if err != nil || !dirInfo.IsDir() {
		writeJSONStatus(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "目标目录不存在"})
		return
	}
	caseInsensitiveFS := strings.EqualFold(root.Filesystem, "exfat") || strings.EqualFold(root.Filesystem, "vfat")
	mr, err := r.MultipartReader()
	if err != nil {
		writeJSONStatus(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "无效的上传格式"})
		return
	}
	pinned, release, ok := pinDriveDir(w, realBase, realDir)
	if !ok {
		return
	}
	defer release()
	uploaded := 0
	var uploadedNames []string
	for {
		part, perr := mr.NextPart()
		if perr == io.EOF {
			break
		}
		if perr != nil {
			writeJSONStatus(w, http.StatusBadRequest, map[string]any{"ok": false, "uploaded": uploaded, "error": "读取上传流失败"})
			return
		}
		rawName, sc, msg := writeUploadedPart(part, root, cleanRel, pinned, uploaded, caseInsensitiveFS)
		if msg != "" {
			writeJSONStatus(w, sc, map[string]any{"ok": false, "uploaded": uploaded, "error": msg})
			return
		}
		if rawName != "" {
			uploaded++
			uploadedNames = append(uploadedNames, rawName)
		}
	}
	if uploaded == 0 {
		writeJSONStatus(w, http.StatusBadRequest, map[string]any{"ok": false, "uploaded": 0, "error": "未检测到上传文件"})
		return
	}
	h.deps.RecordAudit("operation", "info", fmt.Sprintf("上传 %d 项文件", uploaded), map[string]string{
		"root": root.ID, "dir": cleanRel, "count": strconv.Itoa(uploaded), "client": requestClientIP(r),
	})
	writeJSON(w, map[string]any{"ok": true, "uploaded": uploaded, "names": uploadedNames})
}

// writeUploadedPart stores one file in dir, a directory pinned by pinDriveDir.
func writeUploadedPart(part *multipart.Part, root driveFileRoot, cleanRel, dir string, uploaded int, caseInsensitiveFS bool) (string, int, string) {
	defer part.Close()
	rawName := part.FileName()
	if rawName == "" || rawName == "." || rawName == ".." {
		return "", http.StatusOK, ""
	}
	if uploaded >= 500 || protectedEntry(root, cleanRel, rawName) || !isValidFileName(rawName) ||
		(caseInsensitiveFS && (strings.ContainsAny(rawName, `:*?"<>|`) || strings.HasSuffix(rawName, ".") || strings.HasSuffix(rawName, " "))) {
		return "", http.StatusBadRequest, "非法文件名: " + rawName
	}
	dstPath := filepath.Join(dir, rawName)
	// Stream straight to temp file in target dir so multi-GB uploads use almost zero RAM.
	tmpFile, terr := os.CreateTemp(dir, ".hl_up_*")
	if terr != nil {
		return "", http.StatusInternalServerError, "创建临时文件失败"
	}
	tmpPath := tmpFile.Name()
	_, copyErr := io.Copy(tmpFile, part)
	_ = tmpFile.Chmod(0o644)
	closeErr := tmpFile.Close()
	if copyErr != nil || closeErr != nil {
		_ = os.Remove(tmpPath)
		return "", http.StatusInternalServerError, "写入文件失败"
	}
	if rnErr := fileRenameNoReplace(tmpPath, dstPath); rnErr != nil {
		_ = os.Remove(tmpPath)
		if os.IsExist(rnErr) {
			return "", http.StatusConflict, fmt.Sprintf("目标已存在同名文件: %s", rawName)
		}
		return "", http.StatusInternalServerError, fmt.Sprintf("保存 %s 失败", rawName)
	}
	return rawName, http.StatusOK, ""
}
