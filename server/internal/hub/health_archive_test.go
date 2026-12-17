package hub

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extwire"
)

// TestHealthArchiveScopedTokensRotate: a scoped device token of health.archive.read reads the archive's routes and
// nothing else, a second one issued later works beside it, and revoking the first leaves the second working
// (docs/assistant/health-archive.md "Credentials for a consumer, and rotating them").
func TestHealthArchiveScopedTokensRotate(t *testing.T) {
	h, srv := healthIntakeHub(t)
	var mu sync.Mutex
	var seen []assistantwire.HTTPRequest
	connectGuardManager(t, h, srv.URL, assistantwire.AssistantID, func(method string, raw json.RawMessage) (any, error) {
		if method == assistantwire.MethodHTTP {
			var req assistantwire.HTTPRequest
			if err := json.Unmarshal(raw, &req); err != nil {
				t.Error(err)
			}
			mu.Lock()
			seen = append(seen, req)
			mu.Unlock()
			return assistantwire.HTTPResponse{Status: 200, Body: []byte(`{"changes":[],"next":"0","has_more":false,"high_water":"0"}`)}, nil
		}
		return map[string]any{}, nil
	})
	mux := h.routes()
	mint := func(scope string) (string, string) {
		t.Helper()
		code, out := call(t, mux, "POST", "/api/v1/auth/tokens", h.cfg.Token, `{"name":"Consumer","kind":"other","scopes":["`+scope+`"]}`)
		if code != http.StatusOK || out["role"] != roleScoped {
			t.Fatalf("issuance of %s: %d %v", scope, code, out)
		}
		return out["id"].(string), out["token"].(string)
	}
	lastRole := func() string {
		mu.Lock()
		defer mu.Unlock()
		if len(seen) == 0 {
			return ""
		}
		return http.Header(seen[len(seen)-1].Header).Get(assistantwire.RoleHeader)
	}
	oldID, oldTok := mint(extwire.ScopeHealthArchiveRead)
	reads := []string{
		"/api/v1/assistant/health/archive/changes?after=0",
		"/api/v1/assistant/health/archive/samples?type=heart_rate",
		"/api/v1/assistant/health/archive/status",
		"/api/v1/assistant/health/archive/settings",
		"/api/v1/assistant/health/archive/batches/b1",
	}
	for _, path := range reads {
		if code, out := call(t, mux, "GET", path, oldTok, ""); code != http.StatusOK || lastRole() != roleScoped {
			t.Fatalf("scoped read %s: %d %v (role %q)", path, code, out, lastRole())
		}
	}
	forwarded := len(seen)
	for _, c := range []struct{ method, path string }{
		{"POST", "/api/v1/assistant/health/archive/batches"},
		{"PUT", "/api/v1/assistant/health/archive/settings"},
		{"GET", "/api/v1/assistant/health/intake/changes"},
		{"GET", "/api/v1/sessions"},
		{"GET", "/api/v1/assistant/entries"},
	} {
		if code, out := call(t, mux, c.method, c.path, oldTok, "{}"); code != http.StatusForbidden || out["code"] != "permission_denied" {
			t.Fatalf("%s %s with the archive scope: %d %v", c.method, c.path, code, out)
		}
	}
	if len(seen) != forwarded {
		t.Fatal("a refused request reached the manager")
	}
	_, agentsTok := mint(extwire.ScopeAgentsRead)
	if code, out := call(t, mux, "GET", reads[0], agentsTok, ""); code != http.StatusForbidden || out["scope"] != extwire.ScopeHealthArchiveRead {
		t.Fatalf("agents.read must not read the archive: %d %v", code, out)
	}
	// Rotation: a new token beside the old; both work until the old is revoked explicitly.
	_, newTok := mint(extwire.ScopeHealthArchiveRead)
	for _, tok := range []string{oldTok, newTok} {
		if code, _ := call(t, mux, "GET", reads[0], tok, ""); code != http.StatusOK {
			t.Fatalf("both tokens must work during a rotation: %d", code)
		}
	}
	if code, out := call(t, mux, "DELETE", "/api/v1/auth/tokens/"+oldID, h.cfg.Token, ""); code != http.StatusOK {
		t.Fatalf("revoke: %d %v", code, out)
	}
	if code, _ := call(t, mux, "GET", reads[0], oldTok, ""); code != http.StatusUnauthorized {
		t.Fatalf("revoked token: %d", code)
	}
	if code, _ := call(t, mux, "GET", reads[0], newTok, ""); code != http.StatusOK {
		t.Fatalf("the new token after the old one's revocation: %d", code)
	}
}

// TestHealthArchiveUploadForwardsItsEncoding: the phone's gzip batch reaches the manager byte for byte with its
// Content-Encoding, the full credential's role on it.
func TestHealthArchiveUploadForwardsItsEncoding(t *testing.T) {
	h, srv := healthIntakeHub(t)
	var got assistantwire.HTTPRequest
	var mu sync.Mutex
	connectGuardManager(t, h, srv.URL, assistantwire.AssistantID, func(method string, raw json.RawMessage) (any, error) {
		if method == assistantwire.MethodHTTP {
			mu.Lock()
			_ = json.Unmarshal(raw, &got)
			mu.Unlock()
			return assistantwire.HTTPResponse{Status: 200, Body: []byte(`{}`)}, nil
		}
		return map[string]any{}, nil
	})
	var body bytes.Buffer
	zw := gzip.NewWriter(&body)
	_, _ = zw.Write([]byte(`{"v":1}`))
	_ = zw.Close()
	req := httptest.NewRequest("POST", "/api/v1/assistant/health/archive/batches", bytes.NewReader(body.Bytes()))
	req.RemoteAddr = "127.0.0.1:12345"
	req.Header = http.Header{"Authorization": {"Bearer " + h.cfg.Token}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}, "Content-Encoding": {"gzip"}}
	w := httptest.NewRecorder()
	h.routes().ServeHTTP(w, req)
	mu.Lock()
	defer mu.Unlock()
	if w.Code != http.StatusOK || http.Header(got.Header).Get("Content-Encoding") != "gzip" || !bytes.Equal(got.Body, body.Bytes()) ||
		http.Header(got.Header).Get(assistantwire.RoleHeader) != roleFull || !strings.HasSuffix(got.Path, "/archive/batches") {
		t.Fatalf("forwarded: %d %+v", w.Code, got)
	}
}
