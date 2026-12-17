package hub

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestHealthCatalogMediaUsesDefaultManagerAndFullDevice(t *testing.T) {
	h, srv := healthIntakeHub(t)
	defaultManager := connectGuardManager(t, h, srv.URL, assistantwire.AssistantID, func(method string, raw json.RawMessage) (any, error) {
		if method != assistantwire.MethodHTTP {
			return map[string]any{}, nil
		}
		var req assistantwire.HTTPRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			t.Error(err)
		}
		if role := req.CanonicalHeader().Get(assistantwire.RoleHeader); role != roleFull {
			t.Errorf("manager received role %q", role)
		}
		if req.CanonicalHeader().Get(assistantwire.HealthCatalogHeader) != "1" || strings.Contains(req.Query, "sig=") {
			t.Error("invalid metadata reached default manager")
		}
		return assistantwire.HTTPResponse{Status: 200, Body: []byte("synthetic frame")}, nil
	})
	other := connectGuardManager(t, h, srv.URL, "m-0d0d0d", func(method string, raw json.RawMessage) (any, error) {
		if method != assistantwire.MethodHTTP {
			return map[string]any{}, nil
		}
		var req assistantwire.HTTPRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			t.Error(err)
		}
		if !strings.HasPrefix(req.Path, "/api/v1/assistant/health/intake/ui") || req.CanonicalHeader().Get(assistantwire.HealthCatalogHeader) != "" {
			t.Error("other manager got the Health media route or a forged bridge header")
		}
		return assistantwire.HTTPResponse{Status: 200, Body: []byte("{}")}, nil
	})
	mux := h.routes()
	path := assistantwire.HealthCatalogMediaPrefix + "synthetic-token"
	code, watch := call(t, mux, "POST", "/api/v1/auth/tokens", h.cfg.Token, `{"name":"Synthetic watch","kind":"watch"}`)
	if code != 200 || watch["role"] != roleAnswer {
		t.Fatal("could not create an answer credential")
	}
	code, phone := call(t, mux, "POST", "/api/v1/auth/tokens", h.cfg.Token, `{"name":"Synthetic phone","kind":"phone"}`)
	if code != 200 || phone["role"] != roleFull {
		t.Fatal("could not create a full device credential")
	}
	token := phone["token"].(string)
	for _, tc := range []struct {
		target, token, manager string
		status                 int
	}{
		{path, "", "", 401},
		{path, watch["token"].(string), "", 403},
		{path, token, other.id, 403},
		{path + "?manager=" + other.id, token, "", 403},
		{path + "?w=320", token, "", 200},
	} {
		r := httptest.NewRequest("GET", tc.target, nil)
		r.RemoteAddr = "127.0.0.1:12345"
		if tc.token != "" {
			r.Header = map[string][]string{"Authorization": {"Bearer " + tc.token}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}
		}
		r.Header.Set(assistantwire.HealthCatalogHeader, "forged")
		r.Header.Set(assistantwire.RoleHeader, "full")
		r.Header.Set(ManagerHeader, tc.manager)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != tc.status {
			t.Fatalf("media status %d, want %d", w.Code, tc.status)
		}
		if w.Code == 200 && (w.Body.String() != "synthetic frame" || w.Header().Get("Cache-Control") != "private, no-store") {
			t.Fatal("the image relay did not return the private frame")
		}
	}
	body, err := json.Marshal(map[string][]string{"urls": {path}})
	if err != nil {
		t.Fatal(err)
	}
	code, signed := call(t, mux, "POST", "/api/v1/auth/url-sign", token, string(body))
	if code != 200 {
		t.Fatalf("sign media URL: %d", code)
	}
	signedRequest := httptest.NewRequest("GET", signed["urls"].([]any)[0].(string), nil)
	signedRequest.RemoteAddr = "127.0.0.1:12345"
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, signedRequest)
	if w.Code != 200 || w.Body.String() != "synthetic frame" {
		t.Fatalf("signed Web request: %d", w.Code)
	}
	r := httptest.NewRequest("POST", "/api/v1/assistant/health/intake/ui", strings.NewReader("{}"))
	r.RemoteAddr = "127.0.0.1:12345"
	r.Header = map[string][]string{"Authorization": {"Bearer " + token}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}
	r.Header.Set(ManagerHeader, other.id)
	r.Header.Set(assistantwire.HealthCatalogHeader, "1")
	w = httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	if w.Code != 200 || strings.Count(other.log(), assistantwire.MethodHTTP+" ") != 1 ||
		strings.Count(defaultManager.log(), assistantwire.MethodHTTP+" ") != 2 {
		t.Fatalf("unexpected relay counts or nondefault receive status %d", w.Code)
	}
	if got, omitQuery := requestLogPath(path); !omitQuery || strings.Contains(got, "synthetic-token") {
		t.Fatal("business log retained the image token")
	}
}
