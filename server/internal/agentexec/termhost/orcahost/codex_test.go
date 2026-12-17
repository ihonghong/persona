package orcahost

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/orcart/orcarttest"
)

func TestCodexLaunchDefaultsKeepCachedLauncherIntact(t *testing.T) {
	fake := orcarttest.New(t)
	driver := testHost(fake)
	const method = "settings.getAgentLaunch"
	fake.Handle(method, func(map[string]any) any {
		return map[string]any{"settings": map[string]any{"agentDefaultArgs": map[string]string{"codex": "--model example"}}}
	})
	cached := []string{"codex", "sentinel", "sentinel"}
	got, err := driver.CodexLaunchDefaults(t.Context(), cached[:1], strings.Fields, errors.New)
	if err != nil || !slices.Equal(got, []string{"codex", "--model", "example"}) {
		t.Fatalf("stock launcher: %q, %v", got, err)
	}
	if !slices.Equal(cached, []string{"codex", "sentinel", "sentinel"}) {
		t.Fatalf("changed cached argv: %q", cached)
	}
	got, err = driver.CodexLaunchDefaults(t.Context(), cached, strings.Fields, errors.New)
	if err != nil || !slices.Equal(got, cached) || fake.Count(method) != 1 {
		t.Fatalf("configured launcher: %q, %v, calls: %v", got, err, fake.Trace())
	}
}
