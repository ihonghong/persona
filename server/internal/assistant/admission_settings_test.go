//go:build !assistant_shard || assistant_todo

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/admissionline"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// assistant.admission is one of persona_settings' own settings, so the assistant sees it in action list and can read
// and (after the phone approval card) change it.
func TestAdmissionSettingIsListedAndReadable(t *testing.T) {
	s := newTestService(t, newFakeHub().withMachine())
	r := s.Tool(context.Background(), ToolCall{Name: "persona_settings",
		Arguments: json.RawMessage(`{"action":"list","query":"assistant.admission"}`)})
	if !strings.Contains(r.Content[0].Text, admissionSettingsKey) {
		t.Fatalf("the settings list does not name %s: %s", admissionSettingsKey, r.Content[0].Text)
	}
	r = s.Tool(context.Background(), ToolCall{Name: "persona_settings",
		Arguments: json.RawMessage(`{"action":"get","key":"assistant.admission"}`)})
	var got AdmissionSettings
	if err := json.Unmarshal([]byte(r.Content[0].Text), &got); err != nil {
		t.Fatalf("get must return a valid AdmissionSettings JSON object: %v (%q)", err, r.Content[0].Text)
	}
}

// Other non-positive lines are refused before any approval card: the positiveOr* fallback must not silently ignore them.
func TestAdmissionSettingRejectsNonPositiveLines(t *testing.T) {
	s := newTestService(t, newFakeHub().withMachine())
	bad := []string{
		`{"direction_cap_by_direction":{"dir-1":-2}}`,
		`{"machines":{"m1":{"max_claude_procs":0}}}`,
	}
	for _, v := range bad {
		r := s.Tool(context.Background(), ToolCall{Name: "persona_settings", MachineID: "mac", SessionID: "main-1",
			Arguments: json.RawMessage(`{"action":"set","key":"assistant.admission","value":` + v + `}`)})
		if !r.IsError || !strings.Contains(r.Content[0].Text, "positive") {
			t.Fatalf("value %s must be refused as non-positive, got %q", v, r.Content[0].Text)
		}
	}
}

// A valid change reaches the phone as an approval card and, on the user's allow, is stored and read by the next gate
// decision: the settings cache is dropped instead of serving the pre-approval lines.
func TestAdmissionSettingChangeAfterApproval(t *testing.T) {
	s := newTestService(t, newFakeHub().withMachine())
	setSettings(t, s, func(v *Settings) { v.Main, v.Leaders = "main-1", nil })
	// Prime the cache with the code defaults.
	before := s.admissionSettings(context.Background())

	done := make(chan string, 1)
	go func() {
		r := s.Tool(context.Background(), ToolCall{Name: "persona_settings", MachineID: "mac", SessionID: "main-1",
			Arguments: json.RawMessage(`{"action":"set","key":"assistant.admission","value":{"direction_cap_by_direction":{"dir-9":2}}}`)})
		done <- r.Content[0].Text
	}()
	card, ok := awaitCard(s)
	if !ok {
		t.Fatal("no approval card")
	}
	yes := true
	if _, err := s.Action(context.Background(), Action{Op: "answer", InteractionID: card.ID,
		Answer: json.RawMessage(mustMarshal(proto.Resolution{Allow: &yes}))}); err != nil {
		t.Fatal(err)
	}
	out := resultOf(t, done, 5*time.Second)
	if !strings.Contains(out, "updated") {
		t.Fatalf("the approved change was not applied: %q", out)
	}
	// The cache now carries the approved lines and resolves the direction's cap from its new map.
	got := s.admissionSettings(context.Background())
	if got.DirectionCapByDirection["dir-9"] != 2 {
		t.Fatalf("approved lines not read back: %+v (before: %+v)", got, before)
	}
	if cap := s.directionCap(context.Background(), "dir-9", "", got); cap != 2 {
		t.Fatalf("the gate must use the approved direction line, got %d", cap)
	}
}

// The card the user approves says the lines that change, not the two settings as JSON: a computer's override reads
// with its number and unit, the side that was not set reads as the line it falls back to, and nothing is cut off.
func TestAdmissionSettingCardSaysTheLinesThatChange(t *testing.T) {
	s := newTestService(t, newFakeHub().withMachine())
	setSettings(t, s, func(v *Settings) { v.Main, v.Leaders = "main-1", nil })

	done := make(chan string, 1)
	go func() {
		r := s.Tool(context.Background(), ToolCall{Name: "persona_settings", MachineID: "mac", SessionID: "main-1",
			Arguments: json.RawMessage(`{"action":"set","key":"assistant.admission","value":{"machines":{"laptop":` +
				`{"max_claude_procs":2,"min_memory_bytes":4294967296}},"launcher_groups":[{"name":"shared-pool",` +
				`"launchers":["claude","claude-team","claude-night"],"cap":3}]}}`)})
		done <- r.Content[0].Text
	}()
	card, ok := awaitCard(s)
	if !ok {
		t.Fatal("no approval card")
	}
	for _, raw := range []string{`{"`, "max_claude_procs", "min_memory_bytes", "launcher_groups", "…"} {
		if strings.Contains(card.Summary, raw) {
			t.Errorf("the card shows %q:\n%s", raw, card.Summary)
		}
	}
	// laptop's two lines with what they were (the built-in 20 and 2.0 GiB), and the whole launcher group.
	for _, said := range []string{"laptop", "20", "2.0 GiB", "4.0 GiB", "shared-pool", "claude, claude-team, claude-night"} {
		if !strings.Contains(card.Summary, said) {
			t.Errorf("the card does not say %q:\n%s", said, card.Summary)
		}
	}
	no := false
	if _, err := s.Action(context.Background(), Action{Op: "answer", InteractionID: card.ID,
		Answer: json.RawMessage(mustMarshal(proto.Resolution{Allow: &no}))}); err != nil {
		t.Fatal(err)
	}
	resultOf(t, done, 5*time.Second)
	if got := s.admissionSettings(context.Background()); len(got.Machines) != 0 || len(got.LauncherGroups) != 0 {
		t.Fatalf("a refused card changed the setting: %+v", got)
	}
}

type admissionTestStore struct {
	over        *memOver // the store, whose Setting is setting
	mu          sync.Mutex
	failErr     error
	onAdmission func() // optional hook invoked after reading assistant.admission
}

func (a *admissionTestStore) setting(ctx context.Context, key string, dst any) (bool, error) {
	if key == admissionSettingsKey {
		a.mu.Lock()
		err := a.failErr
		hook := a.onAdmission
		a.mu.Unlock()
		if err != nil {
			return false, err
		}
		found, readErr := a.over.memStore.Setting(ctx, key, dst)
		if hook != nil {
			hook()
		}
		return found, readErr
	}
	return a.over.memStore.Setting(ctx, key, dst)
}

func TestAdmissionSettingsCacheResilience(t *testing.T) {
	t.Run("transient read failure keeps last-good settings and does not poison cache", func(t *testing.T) {
		st := &admissionTestStore{}
		st.over = &memOver{memStore: &memStore{}, setting: st.setting}
		s := New(Options{Hub: newFakeHub().withMachine(), Store: func() Store { return st.over }, Logf: testLogf(t)})
		ctx := context.Background()

		off, cap3 := false, 3
		if err := st.over.PutSetting(ctx, admissionSettingsKey, AdmissionSettings{Enabled: &off, DirectionCap: &cap3}); err != nil {
			t.Fatal(err)
		}
		got := s.admissionSettings(ctx)
		if got.Enabled == nil || *got.Enabled || got.DirectionCap == nil || *got.DirectionCap != 3 {
			t.Fatalf("primed settings = %+v, want enabled=false cap=3", got)
		}

		// Expire cache and inject a transient store read failure.
		s.admission.mu.Lock()
		s.admission.at = time.Now().Add(-admissionSettingsFresh - time.Second)
		s.admission.mu.Unlock()
		st.mu.Lock()
		st.failErr = errors.New("database busy")
		st.mu.Unlock()

		fallback := s.admissionSettings(ctx)
		if fallback.Enabled == nil || *fallback.Enabled || fallback.DirectionCap == nil || *fallback.DirectionCap != 3 {
			t.Fatalf("transient error dropped last-good settings: %+v", fallback)
		}
		if s.admissionEnabled(ctx) {
			t.Fatal("transient read error unexpectedly re-enabled admission gate")
		}

		// Once the store recovers, the next read must fetch the latest value immediately (cache TTL was not poisoned).
		cap7 := 7
		if err := st.over.PutSetting(ctx, admissionSettingsKey, AdmissionSettings{Enabled: &off, DirectionCap: &cap7}); err != nil {
			t.Fatal(err)
		}
		st.mu.Lock()
		st.failErr = nil
		st.mu.Unlock()
		recovered := s.admissionSettings(ctx)
		if recovered.DirectionCap == nil || *recovered.DirectionCap != 7 {
			t.Fatalf("after store recovery got %+v, want cap=7 immediately", recovered)
		}
	})

	t.Run("cold read failure does not poison cache for subsequent healthy callers", func(t *testing.T) {
		st := &admissionTestStore{}
		st.over = &memOver{memStore: &memStore{}, setting: st.setting}
		s := New(Options{Hub: newFakeHub().withMachine(), Store: func() Store { return st.over }, Logf: testLogf(t)})
		ctx := context.Background()

		off, cap5 := false, 5
		if err := st.over.PutSetting(ctx, admissionSettingsKey, AdmissionSettings{Enabled: &off, DirectionCap: &cap5}); err != nil {
			t.Fatal(err)
		}
		st.mu.Lock()
		st.failErr = context.Canceled
		st.mu.Unlock()
		_ = s.admissionSettings(ctx)

		st.mu.Lock()
		st.failErr = nil
		st.mu.Unlock()
		got := s.admissionSettings(ctx)
		if got.Enabled == nil || *got.Enabled || got.DirectionCap == nil || *got.DirectionCap != 5 {
			t.Fatalf("healthy caller after cold failure got %+v, want enabled=false cap=5", got)
		}
	})

	t.Run("stale in-flight read cannot overwrite newer setAdmission update", func(t *testing.T) {
		st := &admissionTestStore{}
		st.over = &memOver{memStore: &memStore{}, setting: st.setting}
		s := New(Options{Hub: newFakeHub().withMachine(), Store: func() Store { return st.over }, Logf: testLogf(t)})
		setSettings(t, s, func(v *Settings) { v.Main, v.Leaders = "main-1", nil })
		ctx := context.Background()

		cap2 := 2
		if err := st.over.PutSetting(ctx, admissionSettingsKey, AdmissionSettings{DirectionCap: &cap2}); err != nil {
			t.Fatal(err)
		}

		// Start an admissionSettings read and pause it right after reading cap=2 from the store.
		entered := make(chan struct{})
		release := make(chan struct{})
		var once sync.Once
		st.mu.Lock()
		st.onAdmission = func() {
			once.Do(func() {
				close(entered)
				<-release
			})
		}
		st.mu.Unlock()

		staleDone := make(chan AdmissionSettings, 1)
		go func() {
			staleDone <- s.admissionSettings(ctx)
		}()
		select {
		case <-entered:
		case <-time.After(3 * time.Second):
			t.Fatal("stale read did not enter store")
		}

		// While the stale read is paused, apply an approved setAdmission change to cap=9.
		st.mu.Lock()
		st.onAdmission = nil
		st.mu.Unlock()
		setDone := make(chan string, 1)
		go func() {
			r := s.Tool(ctx, ToolCall{Name: "persona_settings", MachineID: "mac", SessionID: "main-1",
				Arguments: json.RawMessage(`{"action":"set","key":"assistant.admission","value":{"direction_cap":9}}`)})
			setDone <- r.Content[0].Text
		}()
		card, ok := awaitCard(s)
		if !ok {
			t.Fatal("no approval card")
		}
		yes := true
		if _, err := s.Action(ctx, Action{Op: "answer", InteractionID: card.ID,
			Answer: json.RawMessage(mustMarshal(proto.Resolution{Allow: &yes}))}); err != nil {
			t.Fatal(err)
		}
		if out := resultOf(t, setDone, 5*time.Second); !strings.Contains(out, "updated") {
			t.Fatalf("setAdmission failed: %q", out)
		}

		// Release the stale read and verify the cache retains cap=9 instead of regressing to cap=2.
		close(release)
		var staleGot AdmissionSettings
		select {
		case staleGot = <-staleDone:
		case <-time.After(3 * time.Second):
			t.Fatal("stale read did not complete")
		}
		if staleGot.DirectionCap == nil || *staleGot.DirectionCap != 9 {
			t.Fatalf("stale reader returned cap=%v, want newer cap=9", staleGot.DirectionCap)
		}
		after := s.admissionSettings(ctx)
		if after.DirectionCap == nil || *after.DirectionCap != 9 {
			t.Fatalf("cache regressed to %+v after stale read completed, want cap=9", after)
		}
	})

	t.Run("getAdmission and setAdmission propagate store read errors", func(t *testing.T) {
		st := &admissionTestStore{}
		st.over = &memOver{memStore: &memStore{}, setting: st.setting}
		s := New(Options{Hub: newFakeHub().withMachine(), Store: func() Store { return st.over }, Logf: testLogf(t)})
		setSettings(t, s, func(v *Settings) { v.Main, v.Leaders = "main-1", nil })
		ctx := context.Background()

		st.mu.Lock()
		st.failErr = errors.New("storage unavailable")
		st.mu.Unlock()

		getRes := s.Tool(ctx, ToolCall{Name: "persona_settings",
			Arguments: json.RawMessage(`{"action":"get","key":"assistant.admission"}`)})
		if !getRes.IsError || !strings.Contains(getRes.Content[0].Text, "storage unavailable") {
			t.Fatalf("getAdmission swallowed store error: isError=%v text=%q", getRes.IsError, getRes.Content[0].Text)
		}

		setRes := s.Tool(ctx, ToolCall{Name: "persona_settings", MachineID: "mac", SessionID: "main-1",
			Arguments: json.RawMessage(`{"action":"set","key":"assistant.admission","value":{"direction_cap":4}}`)})
		if !setRes.IsError || !strings.Contains(setRes.Content[0].Text, "storage unavailable") {
			t.Fatalf("setAdmission swallowed store error: isError=%v text=%q", setRes.IsError, setRes.Content[0].Text)
		}
	})
}

// The settings API reads the setting with its revision and writes it with compare-and-set: a stale revision is a
// conflict, a malformed document is refused before the store, and a fresh write bumps the revision.
func TestAdmissionSettingsAPI(t *testing.T) {
	s := newTestService(t, newFakeHub().withMachine())
	const path = "/api/v1/assistant/admission"
	rec := serve(s, "GET", path, "")
	if rec.Code != 200 {
		t.Fatalf("GET = %d: %s", rec.Code, rec.Body)
	}
	var view assistantwire.AdmissionView
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if view.Revision != 0 || view.Defaults.LoadPerCore == 0 {
		t.Fatalf("first read: revision=%d defaults=%+v", view.Revision, view.Defaults)
	}
	good := `{"expected_revision":0,"settings":{"max_claude_procs":4,"windows":[{"start":"22:00","end":"08:00"}]}}`
	if rec = serve(s, "PUT", path, good); rec.Code != 200 {
		t.Fatalf("PUT = %d: %s", rec.Code, rec.Body)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if view.Revision != 1 || view.Settings.MaxClaudeProcs == nil || *view.Settings.MaxClaudeProcs != 4 {
		t.Fatalf("after write: revision=%d settings=%+v", view.Revision, view.Settings)
	}
	// The same expected revision is stale now.
	if rec = serve(s, "PUT", path, good); rec.Code != 409 {
		t.Fatalf("stale write = %d: %s", rec.Code, rec.Body)
	}
	// A malformed window is refused without touching the store.
	bad := `{"expected_revision":1,"settings":{"windows":[{"start":"9:00","end":"10:00"}]}}`
	if rec = serve(s, "PUT", path, bad); rec.Code != 400 {
		t.Fatalf("bad window = %d: %s", rec.Code, rec.Body)
	}
	if got := s.admissionSettings(t.Context()); got.Revision != 1 || got.MaxClaudeProcs == nil || *got.MaxClaudeProcs != 4 {
		t.Fatalf("the refused write changed the setting: %+v", got)
	}
	if view.Settings.HubAsWorker != nil || admissionline.HubAsWorker(s.admissionSettings(t.Context())) {
		t.Fatalf("hub_as_worker must default to off: %+v", view.Settings)
	}
	// hub_as_worker round-trips through the API and reaches the placement read.
	if rec = serve(s, "PUT", path, `{"expected_revision":1,"settings":{"max_claude_procs":4,"hub_as_worker":true}}`); rec.Code != 200 {
		t.Fatalf("PUT hub_as_worker = %d: %s", rec.Code, rec.Body)
	}
	if rec = serve(s, "GET", path, ""); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"hub_as_worker":true`) {
		t.Fatalf("GET after hub_as_worker = %d: %s", rec.Code, rec.Body)
	}
	if !admissionline.HubAsWorker(s.admissionSettings(t.Context())) {
		t.Fatalf("placement does not read hub_as_worker: %+v", s.admissionSettings(t.Context()))
	}
	// A non-boolean value is refused and leaves the switch as it was.
	if rec = serve(s, "PUT", path, `{"expected_revision":2,"settings":{"hub_as_worker":"yes"}}`); rec.Code != 400 {
		t.Fatalf("non-boolean hub_as_worker = %d: %s", rec.Code, rec.Body)
	}
	if !admissionline.HubAsWorker(s.admissionSettings(t.Context())) {
		t.Fatal("the refused write changed hub_as_worker")
	}
}
