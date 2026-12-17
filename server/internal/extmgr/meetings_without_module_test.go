//go:build persona_core_only || persona_without_lark

package extmgr

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
)

// Without the lark module the core still builds and runs the meetings layer, with no provider: nothing to list, the
// routes answer meetings_off, and the hello has no meetings_join.
func TestMeetingsWithoutTheLarkModuleListNoProvider(t *testing.T) {
	h := &Manager{}
	if got := h.meetingProviders(); len(got) != 0 {
		t.Fatalf("providers without the lark module: %v", got)
	}
	if h.meetingsOn() || slices.Contains(h.features(), meetingsJoinFeature) {
		t.Fatal("meetings on without a provider")
	}
	mux := http.NewServeMux()
	h.meetingsRoutes(mux)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/meetings/upcoming", nil)
	req = req.WithContext(withPrincipal(req.Context(), principal{Role: roleFull, ID: "dev_phone", Name: "iPhone"}))
	mux.ServeHTTP(rec, req)
	var out struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if rec.Code != http.StatusConflict || out.Code != codeMeetingsOff {
		t.Fatalf("upcoming without a provider: %d %s", rec.Code, rec.Body)
	}
}
