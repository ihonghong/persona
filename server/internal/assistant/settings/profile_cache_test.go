package settings_test

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/settings"
)

type countingStore struct {
	*platformtest.MemStore
	reads   atomic.Int64
	entered chan struct{}
	once    sync.Once
	gate    chan struct{}
}

func (s *countingStore) Setting(ctx context.Context, key string, dst any) (bool, error) {
	if key == settings.ProfileKey {
		s.reads.Add(1)
		if s.entered != nil {
			s.once.Do(func() { close(s.entered) })
		}
		if s.gate != nil {
			select {
			case <-s.gate:
			case <-ctx.Done():
				return false, ctx.Err()
			}
		}
	}
	return s.MemStore.Setting(ctx, key, dst)
}

func TestProfileCacheCoalescesConcurrentLoads(t *testing.T) {
	mem := new(platformtest.MemStore)
	if err := mem.PutSetting(t.Context(), settings.ProfileKey, "shared"); err != nil {
		t.Fatal(err)
	}
	st := &countingStore{MemStore: mem, entered: make(chan struct{}), gate: make(chan struct{})}
	cache := new(settings.ProfileCache[string])
	identity := func(v string, _ *int) string { return v }

	const n = 16
	var wg sync.WaitGroup
	results := make([]string, n)
	launch := func(idx int) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got, ok := cache.Load(t.Context(), func() platform.Store { return st }, identity, t.Logf)
			if !ok || got == nil {
				t.Errorf("caller %d got no profile", idx)
				return
			}
			results[idx] = *got
		}()
	}
	launch(0)
	<-st.entered
	for i := 1; i < n; i++ {
		launch(i)
	}
	close(st.gate)
	wg.Wait()
	for i, got := range results {
		if got != "shared" {
			t.Fatalf("caller %d got %q, want shared", i, got)
		}
	}
	if got := st.reads.Load(); got != 1 {
		t.Fatalf("concurrent loads issued %d store reads, want 1", got)
	}
}

func TestReviewReloadReadsPastAFreshProfile(t *testing.T) {
	cache := new(settings.ProfileCache[string])
	old := "before"
	cache.Replace(&old, time.Now())
	mem := new(platformtest.MemStore)
	if err := mem.PutSetting(t.Context(), settings.ProfileKey, "after"); err != nil {
		t.Fatal(err)
	}
	identity := func(v string, _ *int) string { return v }
	got, ok := cache.Reload(t.Context(), func() platform.Store { return mem }, identity, t.Logf)
	if !ok || got == nil || *got != "after" {
		t.Fatal("review used an earlier profile")
	}
	retained, ok := cache.Reload(t.Context(), func() platform.Store { return nil }, identity, t.Logf)
	if !ok || retained != got {
		t.Fatal("storeless reload lost the authoritative profile")
	}
}

func TestProfileSourceRefreshKeepsThePairAndSeesPhoneEdits(t *testing.T) {
	st := &platformtest.MemStore{}
	const paris = "Europe/Paris"
	st.SetRaw(settings.ProfileKey, []byte(`"Europe/Paris"`))
	cache := new(settings.ProfileCache[string])
	_, _, _, publish := cache.PairedRead(false)
	first := paris
	if _, ok := publish(&first); !ok {
		t.Fatal("could not seed the joint read")
	}
	read := func() settings.SourceChanges {
		return cache.RefreshSources(t.Context(), settings.DomainInputs{}, settings.DomainInputs{},
			func() platform.Store { return st }, func(zone string, _ *int) string { return zone }, t.Logf,
			func(zone string) settings.SavedDefaults { return settings.SavedDefaults{}.WithMain("", "", zone) })
	}
	if c := read(); c.View() || c.Profile() || c.Context() {
		t.Fatal("unchanged row invalidated a consumer")
	}
	if pair, fresh, _, _ := cache.PairedRead(false); pair != &first || !fresh {
		t.Fatal("a source check broke the joint read")
	}
	st.SetRaw(settings.ProfileKey, []byte(`"Asia/Tokyo"`))
	if c := read(); !c.Profile() || !c.Context() || !c.View() || c.Inventory() || c.Language() || c.Extensions() || len(c.Launchers()) != 0 {
		t.Fatalf("phone edit reached the wrong consumers: %+v", c)
	}
	st.FailSettings(context.DeadlineExceeded)
	if c := read(); c.View() || c.Profile() || c.Context() {
		t.Fatal("a read failure looked like an empty saved zone")
	}
}
