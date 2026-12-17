package agytext

import (
	"net/url"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/nwverse/persona/server/internal/agentexec/agy/filelinks"
	"github.com/nwverse/persona/server/internal/lazyre"
)

var (
	fenceRe    = lazyre.New(`^((?:[ \t]*>[ \t]?)*)[ \t]*(?:(?:[-*+]|\d{1,9}[.)])[ \t]+)?[ \t]*(` + "`{3,}" + `|~{3,})(.*)$`)
	listItemRe = lazyre.New(`^(?:[ \t]*>)*[ \t]*(?:[-*+]|\d{1,9}[.)])[ \t]`)
	quotePreRe = lazyre.New(`^(?:[ \t]*>[ \t]?)+`)
)

// AssistantText normalizes local file links outside code while preserving fences, lists and indented code.
func AssistantText(raw string) string {
	if !filelinks.ContainsFileScheme(raw) {
		return raw
	}
	lines := strings.Split(raw, "\n")
	var fenceCh byte
	fenceLen := 0
	blank, inList, inIndented := true, false, false
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		indented := strings.HasPrefix(line, "    ") || strings.HasPrefix(line, "\t")
		if fenceLen > 0 {
			rest := strings.TrimSpace(quotePreRe.ReplaceAllString(line, ""))
			if len(rest) >= fenceLen && rest[0] == fenceCh && strings.Trim(rest, string(fenceCh)) == "" {
				fenceLen = 0
			}
			blank = false
			continue
		}
		if inIndented {
			if trimmed == "" || indented {
				continue
			}
			inIndented = false
		}
		if trimmed != "" && !strings.HasPrefix(line, " ") && !strings.HasPrefix(line, "\t") {
			inList = listItemRe.MatchString(line) || (inList && !blank)
		}
		if open := fenceRe.FindStringSubmatch(line); open != nil && !(open[2][0] == '`' && strings.ContainsRune(open[3], '`')) {
			fenceCh, fenceLen = open[2][0], len(open[2])
			blank = false
			continue
		}
		if blank && !inList && trimmed != "" && indented {
			inIndented = true
			continue
		}
		blank = trimmed == ""
		lines[i] = filelinks.RewriteFileLinksLine(line)
	}
	return strings.Join(lines, "\n")
}

// ImagePath returns the local path for an Antigravity media reference, or "" when it is not a safe local path.
func ImagePath(ref string) string {
	name := ref
	if strings.HasPrefix(strings.ToLower(ref), "file://") {
		parsed, err := url.Parse(ref)
		if err != nil || parsed.User != nil || (parsed.Host != "" && !strings.EqualFold(parsed.Host, "localhost")) ||
			strings.ContainsAny(ref, "?#\\") || strings.Contains(strings.ToLower(parsed.EscapedPath()), "%2f") {
			return ""
		}
		name = parsed.Path
		if runtime.GOOS == "windows" {
			if strings.Contains(strings.ToLower(parsed.EscapedPath()), "%5c") {
				return ""
			}
			name = strings.TrimPrefix(name, "/")
		}
		if !filepath.IsAbs(name) {
			return ""
		}
	}
	name = filepath.FromSlash(name)
	if name == "" || strings.ContainsRune(name, 0) || strings.HasPrefix(filepath.ToSlash(name), "//") || strings.HasPrefix(name, `\\`) ||
		(!filepath.IsAbs(name) && !filepath.IsLocal(name)) {
		return ""
	}
	if runtime.GOOS == "windows" {
		if volume := filepath.VolumeName(name); volume != "" && !filepath.IsLocal(strings.TrimLeft(name[len(volume):], `\`)) {
			return ""
		}
	} else if first, _, _ := strings.Cut(name, "/"); strings.ContainsRune(first, ':') {
		if parsed, err := url.Parse(first); err == nil && parsed.Scheme != "" {
			return ""
		}
	}
	return filepath.Clean(name)
}

// AttachedImagePaths returns the safe local paths listed in a prompt's attached images block.
func AttachedImagePaths(text string) map[string]bool {
	var paths map[string]bool
	for {
		_, rest, open := strings.Cut(text, "<attached_images>")
		block, tail, closed := strings.Cut(rest, "</attached_images>")
		if !open || !closed {
			return paths
		}
		for line := range strings.SplitSeq(block, "\n") {
			if path := ImagePath(strings.TrimSpace(line)); path != "" {
				if paths == nil {
					paths = make(map[string]bool)
				}
				paths[path] = true
			}
		}
		text = tail
	}
}
