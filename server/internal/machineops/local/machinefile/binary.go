package machinefile

import (
	"bytes"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/filemime"
)

// BinaryExtensionHint is a lightweight listing-time hint (exact binary refusal uses byte sniffing).
var BinaryExtensionHint = map[string]bool{
	".png": true, ".jpg": true, ".jpeg": true, ".gif": true, ".webp": true, ".bmp": true, ".ico": true, ".heic": true, ".avif": true,
	".pdf": true, ".zip": true, ".gz": true, ".tgz": true, ".tar": true, ".bz2": true, ".xz": true, ".zst": true, ".7z": true, ".rar": true,
	".mp3": true, ".wav": true, ".flac": true, ".m4a": true, ".ogg": true, ".mp4": true, ".mov": true, ".mkv": true, ".webm": true, ".avi": true,
	".exe": true, ".dll": true, ".so": true, ".dylib": true, ".wasm": true, ".bin": true, ".o": true, ".a": true, ".class": true, ".jar": true,
	".dmg": true, ".pkg": true, ".iso": true, ".deb": true, ".rpm": true, ".apk": true, ".ipa": true,
	".sqlite": true, ".db": true, ".woff": true, ".woff2": true, ".ttf": true, ".otf": true,
	".docx": true, ".xlsx": true, ".pptx": true, ".doc": true, ".xls": true, ".ppt": true,
}

// IsBinaryExtension reports whether name carries an extension that is usually binary at listing time.
func IsBinaryExtension(name string) bool {
	return BinaryExtensionHint[strings.ToLower(filepath.Ext(name))]
}

// IsBinaryPreviewContent detects binary payloads so raw text rendering is refused.
func IsBinaryPreviewContent(path string, data []byte, trimLeadingUTF8, trimTrailingUTF8 bool) (bool, string) {
	sniff := data[:min(len(data), filemime.SniffBytes)]
	mime := filemime.Mime(path, sniff)
	if len(data) == 0 {
		return false, mime
	}
	if bytes.IndexByte(data, 0) >= 0 {
		return true, mime
	}
	if StreamedMIME(mime) {
		return true, mime
	}
	check := data
	if trimLeadingUTF8 {
		check = TrimLeadingPartialRune(check)
	}
	if trimTrailingUTF8 {
		check = TrimTrailingPartialRune(check)
	}
	if !utf8.Valid(check) {
		return true, mime
	}
	// Reject payloads with a high density of non-text C0 control bytes (allow \t, \n, \v, \f, \r, ESC).
	badCtrl := 0
	for _, b := range check {
		if b < 0x20 && b != '\t' && b != '\n' && b != '\v' && b != '\f' && b != '\r' && b != 0x1b {
			badCtrl++
		}
	}
	if badCtrl > 0 && (badCtrl*50 > len(check) || badCtrl > 16) {
		return true, mime
	}
	return false, mime
}

// TrimLeadingPartialRune skips up to 3 leading UTF-8 continuation bytes when a slice begins mid-rune.
func TrimLeadingPartialRune(b []byte) []byte {
	for i := 0; i < 3 && len(b) > 0; i++ {
		if (b[0] & 0xc0) != 0x80 {
			break
		}
		b = b[1:]
	}
	return b
}

// TrimTrailingPartialRune removes up to 4 trailing bytes until the slice is valid UTF-8 (or empty).
func TrimTrailingPartialRune(b []byte) []byte {
	for i := 0; i < 4 && len(b) > 0; i++ {
		if utf8.Valid(b) {
			return b
		}
		b = b[:len(b)-1]
	}
	return b
}

// StreamedMIME reports whether a MIME type's bytes are never shown as text, so a file.read stream
// skips reading a page of it. SVG stays text so it can be previewed as markup.
func StreamedMIME(m string) bool {
	switch {
	case strings.HasPrefix(m, "image/svg"):
		return false
	case strings.HasPrefix(m, "image/"), strings.HasPrefix(m, "video/"), strings.HasPrefix(m, "audio/"):
		return true
	}
	for _, p := range []string{"application/pdf", "application/zip", "application/x-tar", "application/gzip",
		"application/x-bzip2", "application/x-xz", "application/zstd", "application/x-7z-compressed", "application/vnd.rar",
		"application/x-rar-compressed", "application/msword", "application/vnd.ms-",
		"application/vnd.openxmlformats", "application/vnd.oasis", "application/vnd.apple."} {
		if strings.HasPrefix(m, p) {
			return true
		}
	}
	return false
}
