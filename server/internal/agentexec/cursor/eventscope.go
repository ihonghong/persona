package cursor

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/proto"
)

func shortHash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])[:16]
}

func isKnownUnscopedAlwaysTool(toolName string) bool {
	if strings.HasPrefix(toolName, "mcp__") {
		return true
	}
	switch toolName {
	case "WebSearch", "WebFetch", "Grep", "Glob", "Agent":
		return true
	}
	return false
}

func hasPathOrCommandInput(raw json.RawMessage) bool {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return false
	}
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return true
	}
	return valueHasPathOrCommandKey(v, 0)
}

func valueHasPathOrCommandKey(v any, depth int) bool {
	if depth > 8 {
		return true
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Map:
		for _, k := range rv.MapKeys() {
			key := k.String()
			switch strings.ReplaceAll(strings.ToLower(key), "_", "") {
			case "filepath", "path", "targetfile", "absolutepath", "directorypath", "searchpath",
				"notebookpath", "source", "destination", "target",
				"command", "commandline", "cmd", "script":
				return true
			}
			if valueHasPathOrCommandKey(rv.MapIndex(k).Interface(), depth+1) {
				return true
			}
		}
	case reflect.Slice, reflect.Array:
		for i := 0; i < rv.Len(); i++ {
			if valueHasPathOrCommandKey(rv.Index(i).Interface(), depth+1) {
				return true
			}
		}
	}
	return false
}

func isWindowsDriveOrUNC(p string) bool {
	if len(p) >= 3 && ((p[0] >= 'A' && p[0] <= 'Z') || (p[0] >= 'a' && p[0] <= 'z')) && p[1] == ':' && (p[2] == '\\' || p[2] == '/') {
		return true
	}
	return strings.HasPrefix(p, `\\`)
}

// cursorRealPath resolves symlinks through the filesystem evaluator. This matches
// the pre-extraction node realPath(nil) -> localpath.ResolveExisting(p,
// (*codexListPass)(nil).evalSymlinks), whose nil receiver fell back to
// filepath.EvalSymlinks. ResolveExisting requires a non-nil evaluator.
func cursorRealPath(p string) string { return localpath.ResolveExisting(p, filepath.EvalSymlinks) }

func runtimeFileRuleScope(input json.RawMessage, home string) string {
	var a struct {
		FilePath     string `json:"file_path"`
		NotebookPath string `json:"notebook_path"`
	}
	if json.Unmarshal(input, &a) != nil {
		return ""
	}
	p := strings.TrimSpace(a.FilePath)
	if p == "" {
		p = strings.TrimSpace(a.NotebookPath)
	}
	if p == "" || truncatedCommandNoteRe.MatchString(p) {
		return ""
	}
	p = proto.ExpandHome(p, home)
	if p == "." || strings.HasSuffix(p, "/") || strings.HasSuffix(p, `\`) {
		return ""
	}
	for _, seg := range strings.FieldsFunc(p, func(r rune) bool { return r == '/' || r == '\\' }) {
		if seg == "." || seg == ".." {
			return ""
		}
	}
	winPath := isWindowsDriveOrUNC(p)
	if !winPath && !filepath.IsAbs(p) {
		return ""
	}
	cleanHome := ""
	if home != "" {
		cleanHome = filepath.Clean(home)
	}
	if winPath {
		slash := strings.ReplaceAll(p, `\`, "/")
		if strings.HasPrefix(slash, "//") {
			parts := strings.Split(strings.TrimPrefix(slash, "//"), "/")
			if len(parts) < 4 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
				return ""
			}
		}
		dir := path.Dir(slash)
		if len(dir) <= 3 && strings.HasSuffix(strings.TrimSuffix(dir, "/"), ":") {
			return ""
		}
		if dir == "." || dir == "/" || path.Dir(dir) == dir {
			return ""
		}
		if cleanHome != "" {
			homeSlash := strings.TrimSuffix(strings.ReplaceAll(cleanHome, `\`, "/"), "/")
			if strings.EqualFold(strings.TrimSuffix(slash, "/"), homeSlash) || strings.EqualFold(strings.TrimSuffix(dir, "/"), homeSlash) {
				return ""
			}
		}
		if identity.InSpace(slash) || identity.InSpace(dir) {
			return ""
		}
		if runtime.GOOS != "windows" {
			if !strings.HasPrefix(dir, "/") {
				dir = "/" + dir
			}
			trimmed := strings.TrimSuffix(dir, "/")
			if trimmed == "" {
				return ""
			}
			return "/" + trimmed + "/**"
		}
	}
	cleanP := filepath.Clean(p)
	dir := filepath.Dir(cleanP)
	if filepath.Dir(dir) == dir {
		return ""
	}
	samePath := func(a, b string) bool {
		if runtime.GOOS == "windows" {
			return strings.EqualFold(a, b)
		}
		return a == b
	}
	if cleanHome != "" && (samePath(cleanP, cleanHome) || samePath(dir, cleanHome)) {
		return ""
	}
	if fi, err := os.Lstat(cleanP); err == nil && (fi.Mode()&os.ModeSymlink != 0 || fi.IsDir()) {
		return ""
	}
	realP := cursorRealPath(cleanP)
	realDir := cursorRealPath(dir)
	if !samePath(filepath.Dir(realP), realDir) || samePath(filepath.Dir(realDir), realDir) {
		return ""
	}
	if cleanHome != "" && samePath(realDir, cursorRealPath(cleanHome)) {
		return ""
	}
	if identity.InSpace(cleanP) || identity.InSpace(dir) || identity.InSpace(realP) || identity.InSpace(realDir) {
		return ""
	}
	slashDir := filepath.ToSlash(dir)
	if !strings.HasPrefix(slashDir, "/") {
		slashDir = "/" + slashDir
	}
	trimmed := strings.TrimSuffix(slashDir, "/")
	if trimmed == "" {
		return ""
	}
	return "/" + trimmed + "/**"
}
