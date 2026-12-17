package extmgr

import (
	"net/http"
	"testing"
	"time"
)

// The owner's auto-join rules: only their own apps read and set them, every rule is off until set, and a set that is
// not valid is refused without changing anything.
func TestMeetingsRulesRoutes(t *testing.T) {
	w := newBotWorld(t)
	w.h.meetingsRoutes(w.mux.(*http.ServeMux))
	w.pair(t)
	svc := installFakeMeetingService(w.h)
	if code, out := w.doAsCaller(t, ownApp, "GET", "/api/v1/meetings/rules", ""); code != http.StatusConflict || out["code"] != codeMeetingsOff {
		t.Fatalf("no provider: %d %v", code, out)
	}
	svc.provider = routeProvider{start: time.Now().Add(26 * time.Hour).Truncate(time.Second)}
	for _, p := range []principal{{Role: roleFull, ID: "dev_paired", Paired: true}, {Role: roleFull, ID: "dev_ext", Extension: "x"}, {Role: roleAnswer, ID: "w"}} {
		if code, out := w.doAsCaller(t, p, "PUT", "/api/v1/meetings/rules", `{"provider":"fake","rules":[{"kind":"organizer","on":true}]}`); code != http.StatusForbidden || out["code"] != codeMeetingsForbidden {
			t.Fatalf("%+v: %d %v", p, code, out)
		}
	}
	code, out := w.doAsCaller(t, ownApp, "GET", "/api/v1/meetings/rules", "")
	sets, _ := out["sets"].([]any)
	if code != http.StatusOK || len(sets) != 1 {
		t.Fatalf("rules: %d %v", code, out)
	}
	set := sets[0].(map[string]any)
	rules, _ := set["rules"].([]any)
	if set["provider"] != "fake" || len(rules) != 3 || set["include_private"] != nil || set["include_unanswered"] != nil {
		t.Fatalf("default set: %v", set)
	}
	for _, r := range rules {
		if r.(map[string]any)["on"] != nil {
			t.Fatalf("a rule is on by default: %v", set)
		}
	}
	for _, body := range []string{`{"provider":"fake","rules":[{"kind":"title","on":true}]}`, `{"provider":"fake","rules":[{"kind":"all","on":true}]}`, `{`} {
		if code, out := w.doAsCaller(t, ownApp, "PUT", "/api/v1/meetings/rules", body); code != http.StatusBadRequest || out["code"] != codeMeetingsInvalid {
			t.Fatalf("%s: %d %v", body, code, out)
		}
	}
	code, out = w.doAsCaller(t, ownApp, "PUT", "/api/v1/meetings/rules",
		`{"provider":"fake","rules":[{"kind":"organizer","on":true},{"kind":"title","keywords":["Weekly"]}],"exclude_keywords":["1:1"]}`)
	rules, _ = out["rules"].([]any)
	if code != http.StatusOK || len(rules) != 3 || rules[0].(map[string]any)["on"] != true || rules[1].(map[string]any)["on"] != nil {
		t.Fatalf("set: %d %v", code, out)
	}
	code, out = w.doAsCaller(t, ownApp, "GET", "/api/v1/meetings/rules", "")
	sets, _ = out["sets"].([]any)
	if code != http.StatusOK || len(sets) != 1 || sets[0].(map[string]any)["exclude_keywords"].([]any)[0] != "1:1" {
		t.Fatalf("rules after the set: %d %v", code, out)
	}
}
