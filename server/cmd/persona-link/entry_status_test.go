package main

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/link"
)

// What status says about the entry hubs the hub named (docs/operations/link.md "Entry hubs"): listed after the
// proxy, as they are tried; the one in use marked; in --json as via.
func TestStatusListsTheEntryHubs(t *testing.T) {
	f := newFakeEnv(t)
	t.Setenv("PERSONA_LANG", "en")
	const hub = "0f1e2d3c-0000-4000-8000-000000000000"
	entries := []link.Entry{{URL: "https://entry.example.com", FP: "pin-a"}, {URL: "https://203.0.113.7:8443"}}
	if err := link.Update(f.configPath(), func(c *link.Config) error {
		*c = link.Config{Hub: hub, Machine: "pi", FP: "pin", Token: "jd_x", Via: entries,
			Endpoints: []link.Endpoint{{URL: "https://192.0.2.10:18662", Kind: "lan"}, {URL: "https://" + hub + ".persona.invalid:18662", Kind: "name"}}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := link.SetProxy(f.configPath(), proxyWithSecret); err != nil {
		t.Fatal(err)
	}
	statusText := func() string {
		t.Helper()
		f.out.Reset()
		_ = status(f.env, nil)
		noSecret(t, "status", f.out.String())
		return f.out.String()
	}
	txt := statusText()
	proxy := strings.Index(txt, "  · Proxy http://proxy.example:8080\n")
	first := strings.Index(txt, "  · Entry server https://entry.example.com\n")
	second := strings.Index(txt, "  · Entry server https://203.0.113.7:8443\n")
	if proxy < 0 || first < proxy || second < first {
		t.Fatalf("status lists the entry hubs after the proxy:\n%s", txt)
	}

	release, err := link.LockRun(f.configPath())
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	since := f.now()
	f.saveStatus(t, link.Status{State: "connected", Mode: link.ModeActive, Machine: "pi", Address: "https://203.0.113.7:8443",
		Kind: link.KindEntry, Since: &since, Node: "online"}, 4242)
	txt = statusText()
	for _, want := range []string{"Connected · Entry server 203.0.113.7:8443", "  · Entry server https://203.0.113.7:8443 (in use)\n"} {
		if !strings.Contains(txt, want) {
			t.Fatalf("status output missing %q:\n%s", want, txt)
		}
	}
	if strings.Contains(txt, "https://192.0.2.10:18662 (in use") {
		t.Fatalf("a direct address marked in use:\n%s", txt)
	}
	f.out.Reset()
	_ = status(f.env, []string{"--json"})
	var rep report
	if err := json.Unmarshal(f.out.Bytes(), &rep); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(rep.Via, entries) || rep.Link == nil || rep.Link.Kind != link.KindEntry {
		t.Fatalf("status --json: %s", f.out.String())
	}

	// Proxy-only mode skips them, and says so.
	if err := link.SetProxyAlways(f.configPath(), true); err != nil {
		t.Fatal(err)
	}
	if txt := statusText(); !strings.Contains(txt, "  · Entry server https://entry.example.com (proxy-only mode is set)\n") {
		t.Fatalf("proxy-only mode:\n%s", txt)
	}
}
