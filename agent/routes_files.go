package main

import (
	"encoding/json"
	"fmt"
	"homelab-agent/internal/drive"
	"homelab-agent/internal/httpx"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

type driveListEntry struct {
	Protected   bool   `json:"protected,omitempty"`
	Name        string `json:"name"`
	Path        string `json:"path"`
	IsDir       bool   `json:"isDir"`
	Size        int64  `json:"size"`
	ModTime     string `json:"modTime"`
	ModUnix     int64  `json:"modUnix"`
	Ext         string `json:"ext"`
	Previewable string `json:"previewable"`
}

type filesRoutes struct{ a *Agent }

func (h filesRoutes) register(mux *http.ServeMux) {
	mux.HandleFunc("/api/v1/files/roots", h.handleFilesRoots)
	mux.HandleFunc("/api/v1/files/list", h.handleFilesList)
	mux.HandleFunc("/api/v1/files/raw", h.handleFilesRaw)
}

func (h filesRoutes) handleFilesRoots(w http.ResponseWriter, r *http.Request) {
	if !requireSharedStorage(w, h.a.siteConfig()) {
		return
	}
	if r.Method != http.MethodGet {
		writeAPIError(w, http.StatusMethodNotAllowed, httpx.CodeMethodNotAllowed, "method not allowed")
		return
	}
	writeJSON(w, map[string]any{"ok": true, "roots": buildDriveFileRoots()})
}

func buildDriveListEntry(de os.DirEntry, root driveFileRoot, realBase, realTarget, cleanRel string, mounts map[string]bool, showHidden bool) (entry driveListEntry, hidden bool, ok bool) {
	name := de.Name()
	entryFull := filepath.Join(realTarget, name)
	if isProtectedDrivePath(root, realBase, entryFull) {
		return driveListEntry{}, false, false
	}
	// Verify symlinks do not escape root or point to protected paths
	if de.Type()&os.ModeSymlink != 0 {
		resolved, err := filepath.EvalSymlinks(entryFull)
		if err != nil || !isSubpath(realBase, resolved) || isProtectedDrivePath(root, realBase, resolved) {
			return driveListEntry{}, false, false
		}
	}
	isHidden := strings.HasPrefix(name, ".") || strings.EqualFold(name, "$RECYCLE.BIN") || strings.EqualFold(name, "System Volume Information") || name == "lost+found" || (root.ID == "nvme" && cleanRel == "/" && name == "docker")
	if isHidden && !showHidden {
		return driveListEntry{}, true, false
	}
	fi, err := os.Stat(entryFull)
	if err != nil {
		return driveListEntry{}, false, false
	}
	entryRel := "/" + name
	if cleanRel != "/" {
		entryRel = cleanRel + "/" + name
	}
	ext := ""
	preview := ""
	if !fi.IsDir() {
		ext = strings.TrimPrefix(strings.ToLower(filepath.Ext(name)), ".")
		preview = classifyPreviewKind(ext)
	}
	return driveListEntry{
		Protected:   protectedEntry(root, cleanRel, name) || (fi.IsDir() && containsMount(entryFull, mounts)),
		Name:        name,
		Path:        entryRel,
		IsDir:       fi.IsDir(),
		Size:        fi.Size(),
		ModTime:     fi.ModTime().In(cstZone).Format("2006-01-02 15:04"),
		ModUnix:     fi.ModTime().Unix(),
		Ext:         ext,
		Previewable: preview,
	}, false, true
}

func (h filesRoutes) handleFilesList(w http.ResponseWriter, r *http.Request) {
	if !requireSharedStorage(w, h.a.siteConfig()) {
		return
	}
	if r.Method != http.MethodGet {
		writeAPIError(w, http.StatusMethodNotAllowed, httpx.CodeMethodNotAllowed, "method not allowed")
		return
	}
	rootID := strings.TrimSpace(r.URL.Query().Get("root"))
	relPath := r.URL.Query().Get("path")
	showHidden := r.URL.Query().Get("hidden") == "1"
	root, realBase, realTarget, cleanRel, status, errMsg := resolveSafeDrivePath(rootID, relPath)
	if errMsg != "" {
		writeAPIError(w, status, apiErrorCodeForStatus(status), errMsg)
		return
	}
	info, err := os.Stat(realTarget)
	if err != nil {
		writeAPIError(w, http.StatusNotFound, httpx.CodeNotFound, "path not found")
		return
	}
	if !info.IsDir() {
		writeAPIError(w, http.StatusBadRequest, httpx.CodeBadRequest, "path is not a directory")
		return
	}
	dir, err := drive.OpenDir(realBase, realTarget)
	if err != nil {
		log.Printf("files: open directory %s failed: %v", cleanRel, err)
		writeAPIError(w, http.StatusInternalServerError, httpx.CodeInternalError, "读取目录失败")
		return
	}
	defer dir.Close()
	mounts := mountedPaths()
	writeStatus, _ := driveWriteRestriction(root, realBase, realTarget, cleanRel, mounts)
	// Send one JSON array in small batches. The browser already sorts the
	// complete listing. Never retain a whole directory or a whole JSON copy.
	ctx := r.Context()
	total, hiddenCount := 0, 0
	enc := json.NewEncoder(w)
	started := false
	for {
		if ctx.Err() != nil {
			return
		}
		batch, readErr := dir.ReadDir(128)
		if readErr != nil && readErr != io.EOF {
			// A truncated JSON response is rejected by the client, so a partial
			// list can never be presented as a complete selection.
			if !started {
				log.Printf("files: read directory %s failed: %v", cleanRel, readErr)
				writeAPIError(w, http.StatusInternalServerError, httpx.CodeInternalError, "目录读取失败")
			}
			return
		}
		if !started {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			if _, err := io.WriteString(w, `{"entries":[`); err != nil {
				return
			}
			started = true
		}
		for _, de := range batch {
			if ctx.Err() != nil {
				return
			}
			entry, hidden, ok := buildDriveListEntry(de, root, realBase, realTarget, cleanRel, mounts, showHidden)
			if hidden {
				hiddenCount++
				continue
			}
			if !ok {
				continue
			}
			if total > 0 {
				if _, err := io.WriteString(w, ","); err != nil {
					return
				}
			}
			if err := enc.Encode(entry); err != nil {
				return
			}
			total++
		}
		if readErr == io.EOF {
			break
		}
	}
	if ctx.Err() != nil {
		return
	}
	meta, err := json.Marshal(map[string]any{
		"ok": true, "root": root.ID, "rootLabel": root.Label,
		"readOnly": writeStatus != 0, "mountPoint": root.MountPoint,
		"path": cleanRel, "totalCount": total, "hiddenCount": hiddenCount,
	})
	if err == nil {
		if _, err := io.WriteString(w, "],"); err == nil {
			_, _ = w.Write(meta[1:])
		}
	}
}

func (h filesRoutes) handleFilesRaw(w http.ResponseWriter, r *http.Request) {
	if !requireSharedStorage(w, h.a.siteConfig()) {
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeAPIError(w, http.StatusMethodNotAllowed, httpx.CodeMethodNotAllowed, "method not allowed")
		return
	}
	rootID := strings.TrimSpace(r.URL.Query().Get("root"))
	relPath := r.URL.Query().Get("path")
	forceDownload := r.URL.Query().Get("download") == "1"
	_, realBase, realTarget, _, status, errMsg := resolveSafeDrivePath(rootID, relPath)
	if errMsg != "" {
		writeAPIError(w, status, apiErrorCodeForStatus(status), errMsg)
		return
	}
	fi, err := os.Stat(realTarget)
	if err != nil {
		writeAPIError(w, http.StatusNotFound, httpx.CodeNotFound, "file not found")
		return
	}
	if fi.IsDir() || !fi.Mode().IsRegular() {
		writeAPIError(w, http.StatusBadRequest, httpx.CodeBadRequest, "not a regular file")
		return
	}
	f, err := drive.OpenFile(realBase, realTarget)
	if err != nil {
		log.Printf("files: open file failed: %v", err)
		writeAPIError(w, http.StatusInternalServerError, httpx.CodeInternalError, "failed to open file")
		return
	}
	defer f.Close()

	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; media-src 'self'; img-src 'self'; sandbox")
	w.Header().Set("Cache-Control", "private, max-age=60")

	ext := strings.TrimPrefix(strings.ToLower(filepath.Ext(fi.Name())), ".")
	safeMime := safeInlineMime(ext)
	encodedName := url.PathEscape(fi.Name())
	if forceDownload || safeMime == "" {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename*=UTF-8''%s`, encodedName))
	} else {
		w.Header().Set("Content-Type", safeMime)
		w.Header().Set("Content-Disposition", fmt.Sprintf(`inline; filename*=UTF-8''%s`, encodedName))
	}
	http.ServeContent(w, r, fi.Name(), fi.ModTime(), f)
}
