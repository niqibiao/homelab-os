package drive

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"homelab-agent/internal/config"
)

// Root describes a configured storage volume exposed to the file browser.
type Root struct {
	RequireMount bool    `json:"-"`
	System       bool    `json:"-"` // holds application data, see IsProtectedRelPath
	DataDir      string  `json:"-"` // the agent's own data directory when it is on this root
	ID           string  `json:"id"`
	Label        string  `json:"label"`
	Subtitle     string  `json:"subtitle"`
	MountPoint   string  `json:"mountPoint"`
	Filesystem   string  `json:"filesystem"`
	Exists       bool    `json:"exists"`
	TotalGb      float64 `json:"totalGb"`
	UsedGb       float64 `json:"usedGb"`
	FreeGb       float64 `json:"freeGb"`
}

// DefaultRoots returns an empty slice when no site-configured storage roots exist.
func DefaultRoots() []Root {
	return []Root{}
}

// RootsFromSite builds Drive roots from SiteConfig, returning an empty slice when unconfigured.
func RootsFromSite(site *config.SiteConfig) []Root {
	if site == nil || len(site.DriveRoots) == 0 {
		return DefaultRoots()
	}
	out := make([]Root, 0, len(site.DriveRoots))
	for _, r := range site.DriveRoots {
		if r.Key == "" || r.Path == "" {
			continue
		}
		dataDir := site.RouterDataDirPath()
		cleanRoot := filepath.Clean(r.Path)
		cleanData := filepath.Clean(dataDir)
		if dataDir != "" && !IsSubpath(cleanRoot, cleanData) && !IsSubpath(cleanData, cleanRoot) {
			dataDir = ""
		}
		out = append(out, Root{
			ID:           r.Key,
			System:       dataDir != "" || filepath.Clean(r.Path) == filepath.Clean(site.PrimaryStorageMount()),
			DataDir:      dataDir,
			RequireMount: r.RequireMount,
			Label:        r.Label,
			Subtitle:     r.Subtitle,
			MountPoint:   r.Path,
			Filesystem:   r.Filesystem,
		})
	}
	if len(out) == 0 {
		return DefaultRoots()
	}
	return out
}

func round1(v float64) float64 {
	return float64(int(v*10+0.5)) / 10
}

// BuildFileRoots enriches configured roots with current filesystem capacity stats.
func BuildFileRoots(roots []Root) []Root {
	out := make([]Root, 0, len(roots))
	for _, r := range roots {
		item := r
		if st, err := os.Stat(r.MountPoint); err == nil && st.IsDir() {
			item.Exists = true
			var fs syscall.Statfs_t
			if syscall.Statfs(r.MountPoint, &fs) == nil && fs.Blocks > 0 {
				total := float64(fs.Blocks) * float64(fs.Bsize) / (1024 * 1024 * 1024)
				avail := float64(fs.Bavail) * float64(fs.Bsize) / (1024 * 1024 * 1024)
				used := total - float64(fs.Bfree)*float64(fs.Bsize)/(1024*1024*1024)
				if used < 0 {
					used = 0
				}
				item.TotalGb = round1(total)
				item.UsedGb = round1(used)
				item.FreeGb = round1(avail)
			}
		}
		out = append(out, item)
	}
	return out
}

// IsSubpath reports whether target equals base or lies strictly beneath base.
func IsSubpath(base, target string) bool {
	if target == base {
		return true
	}
	prefix := base
	if !strings.HasSuffix(prefix, string(os.PathSeparator)) {
		prefix += string(os.PathSeparator)
	}
	return strings.HasPrefix(target, prefix)
}

// ResolveSafeDrivePath validates rootID and rawRel against path traversal,
// symlink escapes, and the protected secret denylist.
func ResolveSafeDrivePath(roots []Root, rootID, rawRel string) (Root, string, string, string, int, string) {
	var root Root
	found := false
	for _, r := range roots {
		if r.ID == rootID {
			root = r
			found = true
			break
		}
	}
	if !found {
		return root, "", "", "", http.StatusBadRequest, "invalid drive root"
	}
	realBase, err := filepath.EvalSymlinks(root.MountPoint)
	if err != nil {
		return root, "", "", "", http.StatusServiceUnavailable, "drive mount unavailable"
	}
	if strings.ContainsRune(rawRel, 0) {
		return root, "", "", "", http.StatusBadRequest, "invalid path"
	}
	// Reject raw traversal segments before cleaning so callers cannot probe ..
	for _, seg := range strings.Split(strings.ReplaceAll(rawRel, "\\", "/"), "/") {
		if seg == ".." {
			return root, "", "", "", http.StatusForbidden, "path traversal blocked"
		}
	}
	cleanRel := filepath.Clean("/" + rawRel)
	if !strings.HasPrefix(cleanRel, "/") {
		cleanRel = "/" + cleanRel
	}
	if IsProtectedRelPath(root, cleanRel) {
		return root, realBase, "", cleanRel, http.StatusNotFound, "path not found"
	}
	joined := filepath.Join(realBase, strings.TrimPrefix(cleanRel, "/"))
	realTarget, err := filepath.EvalSymlinks(joined)
	if err != nil {
		if os.IsNotExist(err) {
			return root, realBase, "", cleanRel, http.StatusNotFound, "path not found"
		}
		return root, realBase, "", cleanRel, http.StatusForbidden, "invalid target path"
	}
	if !IsSubpath(realBase, realTarget) {
		return root, realBase, "", cleanRel, http.StatusForbidden, "symlink escape blocked"
	}
	if IsProtectedDrivePath(root, realBase, realTarget) {
		return root, realBase, "", cleanRel, http.StatusNotFound, "path not found"
	}
	return root, realBase, realTarget, cleanRel, 0, ""
}

// ClassifyPreviewKind maps a lower-case file extension to a UI preview category.
func ClassifyPreviewKind(ext string) string {
	switch ext {
	case "jpg", "jpeg", "png", "webp", "gif", "avif", "bmp":
		return "image"
	case "mp4", "m4v", "mov", "webm":
		return "video"
	case "mp3", "m4a", "wav", "flac", "ogg", "aac":
		return "audio"
	case "pdf":
		return "pdf"
	case "txt", "md", "json", "yaml", "yml", "log", "conf", "ini", "csv", "sh", "toml":
		return "text"
	default:
		return ""
	}
}

// SafeInlineMime returns an allowlisted inline MIME type for safe file preview.
func SafeInlineMime(ext string) string {
	switch ext {
	case "jpg", "jpeg":
		return "image/jpeg"
	case "png":
		return "image/png"
	case "webp":
		return "image/webp"
	case "gif":
		return "image/gif"
	case "avif":
		return "image/avif"
	case "bmp":
		return "image/bmp"
	case "mp4", "m4v":
		return "video/mp4"
	case "mov":
		return "video/quicktime"
	case "webm":
		return "video/webm"
	case "mp3":
		return "audio/mpeg"
	case "m4a":
		return "audio/mp4"
	case "wav":
		return "audio/wav"
	case "flac":
		return "audio/flac"
	case "ogg":
		return "audio/ogg"
	case "aac":
		return "audio/aac"
	case "pdf":
		return "application/pdf"
	case "txt", "md", "json", "yaml", "yml", "log", "conf", "ini", "csv", "sh", "toml":
		return "text/plain; charset=utf-8"
	default:
		return ""
	}
}

// IsValidFileName validates a single path component for creation, rename, or upload.
func IsValidFileName(name string) bool {
	if name == "" || name == "." || name == ".." || len(name) > 255 {
		return false
	}
	if strings.ContainsAny(name, `/\`) {
		return false
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}
