package deepseekspeech

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	failForbidden  = "forbidden"
	failNotFound   = "not_found"
	failBusy       = "busy"
	failNetwork    = "network"
	failInvalidURL = "invalid_url"
	failFailed     = "failed"
)

type failure struct {
	kind    string
	service string // "asr" or "tts"
	status  int
	msg     string
	err     error
}

func (f *failure) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s %s", f.service, f.kind)
	if f.status != 0 {
		fmt.Fprintf(&b, ", status %d", f.status)
	}
	if f.msg != "" {
		fmt.Fprintf(&b, ": %s", cut(f.msg, 200))
	}
	if f.err != nil {
		fmt.Fprintf(&b, ": %v", f.err)
	}
	return b.String()
}

func (f *failure) Unwrap() error { return f.err }

func kindOf(err error) string {
	var f *failure
	if errors.As(err, &f) {
		return f.kind
	}
	return failFailed
}

func statusOf(err error) int {
	var f *failure
	if errors.As(err, &f) {
		return f.status
	}
	return 0
}

func transcriptionCode(err error) string {
	switch kindOf(err) {
	case failForbidden:
		return wire.TEUpstreamForbidden
	case failBusy:
		return wire.TEUpstreamBusy
	case failNetwork:
		return wire.TEUpstreamUnavailable
	}
	return wire.TEUpstreamFailed
}

func speakStatus(err error) (int, string) {
	switch kindOf(err) {
	case failForbidden:
		return http.StatusBadGateway, "upstream_forbidden"
	case failBusy, failNetwork:
		return http.StatusServiceUnavailable, "upstream_unavailable"
	}
	return http.StatusBadGateway, "upstream_failed"
}

func classifyHTTP(status int, msg string) string {
	switch status {
	case http.StatusUnauthorized, http.StatusForbidden:
		return failForbidden
	case http.StatusNotFound:
		return failNotFound
	case http.StatusTooManyRequests, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return failBusy
	}
	m := strings.ToLower(msg)
	switch {
	case strings.Contains(m, "invalid api key"), strings.Contains(m, "incorrect api key"),
		strings.Contains(m, "unauthorized"), strings.Contains(m, "authentication"):
		return failForbidden
	case strings.Contains(m, "rate limit"), strings.Contains(m, "quota"), strings.Contains(m, "overloaded"):
		return failBusy
	}
	return failFailed
}

// readErrorMessage extracts a human-readable error message from OpenAI-style JSON
// (`{"error":{"message":...}}`, `{"error":"..."}`, `{"detail":"..."}`) or plain text.
func readErrorMessage(body io.Reader) string {
	if body == nil {
		return ""
	}
	raw, _ := io.ReadAll(io.LimitReader(body, 2048))
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return ""
	}
	var payload struct {
		Error  json.RawMessage `json:"error"`
		Detail any             `json:"detail"`
		Msg    string          `json:"message"`
	}
	if json.Unmarshal(raw, &payload) != nil {
		return cut(trimmed, 200)
	}
	if len(payload.Error) > 0 {
		var nested struct {
			Message string `json:"message"`
		}
		if json.Unmarshal(payload.Error, &nested) == nil && strings.TrimSpace(nested.Message) != "" {
			return cut(strings.TrimSpace(nested.Message), 200)
		}
		var plain string
		if json.Unmarshal(payload.Error, &plain) == nil && strings.TrimSpace(plain) != "" {
			return cut(strings.TrimSpace(plain), 200)
		}
	}
	if payload.Msg != "" {
		return cut(strings.TrimSpace(payload.Msg), 200)
	}
	if payload.Detail != nil {
		return cut(strings.TrimSpace(fmt.Sprint(payload.Detail)), 200)
	}
	return cut(trimmed, 200)
}

func cut(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

func isTransient(err error) bool {
	switch kindOf(err) {
	case failBusy, failNetwork:
		return true
	case failFailed:
		st := statusOf(err)
		return st >= 500
	}
	return false
}
