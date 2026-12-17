package taskworkspace

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
)

// Hash the same bytes we send, including any pagination cursor and the encoder's newline.
func writeWorkspaceJSON(w http.ResponseWriter, r *http.Request, value any) error {
	var body bytes.Buffer
	if err := json.NewEncoder(&body).Encode(value); err != nil {
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return err
	}
	tag := fmt.Sprintf(`"%x"`, sha256.Sum256(body.Bytes()))
	w.Header().Set("Cache-Control", "private, no-cache")
	w.Header().Set("ETag", "W/"+tag)
	if matchesWorkspaceETag(r.Header.Values("If-None-Match"), tag) {
		w.WriteHeader(http.StatusNotModified)
		return nil
	}
	w.Header().Set("Content-Type", "application/json")
	_, err := w.Write(body.Bytes())
	return err
}

// If-None-Match compares weakly. A comma inside a quoted tag is part of the tag.
func matchesWorkspaceETag(values []string, tag string) bool {
	for _, value := range values {
		start, quoted := 0, false
		for i := 0; i <= len(value); i++ {
			if i < len(value) && value[i] == '"' {
				quoted = !quoted
			}
			if i < len(value) && (value[i] != ',' || quoted) {
				continue
			}
			candidate := strings.TrimSpace(value[start:i])
			if candidate == "*" || strings.TrimPrefix(candidate, "W/") == tag {
				return true
			}
			start = i + 1
		}
	}
	return false
}
