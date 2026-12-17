package captures

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/aiwire"
	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/domainkit/defect"
)

// modulePorts are a test registry's ports; loop registration uses none of them.
type modulePorts struct{}

func (modulePorts) Install(seam.Route)                      {}
func (modulePorts) Full(*http.Request) bool                 { return true }
func (modulePorts) Write(http.ResponseWriter, error, error) {}
func (modulePorts) Report(*http.Request, defect.Defect)     {}

// moduleStore is a capture store over the platform fake: each round the loop takes is signalled on rounds, so a test
// waits on the channel instead of sleeping.
type moduleStore struct {
	*platformtest.MemStore
	rounds chan struct{}
}

func (s *moduleStore) InsertCapture(context.Context, db.Capture) (db.Capture, bool, error) {
	return db.Capture{}, false, nil
}
func (s *moduleStore) Captures(context.Context, db.CaptureFilter) ([]db.Capture, error) {
	return nil, nil
}
func (s *moduleStore) CapturesToSort(context.Context, int, int) ([]db.Capture, error) {
	select {
	case s.rounds <- struct{}{}:
	default:
	}
	return nil, nil // no rows: the round ends without a model call
}
func (s *moduleStore) SetCaptureResult(context.Context, string, string, []byte, []byte, string, bool) (bool, error) {
	return true, nil
}

// nilModelsHost holds the models.Host interface so a test host answers only what it overrides or the fake base
// provides; any other models method panics on the nil interface if a test path reaches it.
type nilModelsHost struct{ models.Host }

// moduleModelsHost is the models host the loop reaches: the fake base supplies Store and Hello, and Settings is the
// one view the model resolution reads. The intermediate nilModelsHost keeps the fake's methods unambiguous.
type moduleModelsHost struct {
	nilModelsHost
	*platformtest.FakeBase
}

func (moduleModelsHost) Settings(context.Context) models.SettingsView {
	return models.NewSettingsView("server", "main", "server", "", "", nil, false)
}

// moduleLoopHost is the Host the loop uses in this test: the sort host's category normalizer, a capture store and a
// models component over the fake.
type moduleLoopHost struct {
	sortHost
	st     *moduleStore
	models *models.Component
}

func (h moduleLoopHost) Store() platform.Store {
	if h.st == nil {
		return nil
	}
	return h.st
}
func (h moduleLoopHost) Models() *models.Component { return h.models }

func newModuleLoopHost(t *testing.T, withStore bool) *moduleLoopHost {
	t.Helper()
	base := platformtest.NewBase(t)
	var st *moduleStore
	if withStore {
		st = &moduleStore{MemStore: base.MemStore(), rounds: make(chan struct{}, 16)}
		base.SetStore(st)
		base.SetHello(assistantwire.Hello{Models: assistantwire.HubModels{AI: aiwire.Config{
			BaseURL: "http://127.0.0.1:1", Model: "fake", APIKey: "k",
		}}})
	} else {
		base.SetStore(nil)
	}
	mh := &moduleModelsHost{FakeBase: base}
	return &moduleLoopHost{sortHost: sortHost{}, st: st, models: models.New(mh)}
}

// waitRound waits for the next loop round the store signalled, or fails after a bounded deadline.
func waitRound(t *testing.T, st *moduleStore) {
	t.Helper()
	select {
	case <-st.rounds:
	case <-time.After(5 * time.Second):
		t.Fatal("the registered capture loop did not run a round in time")
	}
}

// The module registers the capture loop under its frozen name; StartLoops starts the component's Loop with the
// registry context, which performs its immediate round and wakes again when the shared Work is kicked. The seam's own
// tests prove StartLoops returns immediately and propagates cancellation to registered loops.
func TestModuleRegistersAndRunsTheLoop(t *testing.T) {
	h := newModuleLoopHost(t, true)
	work := &Work{}
	c := New(h, work)
	p := modulePorts{}
	reg := seam.NewRegistry(p, p, p, p)
	reg.Register(NewModule(c))
	reg.Seal()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	reg.StartLoops(ctx)

	waitRound(t, h.st) // the immediate startup round
	// A new capture kicks the same Work the root's POST route holds: the registered loop takes another round at once.
	work.kick()
	waitRound(t, h.st)
}

// The component loop exits when its context is canceled, rather than leaving the registered goroutine running.
func TestLoopStopsOnContextCancel(t *testing.T) {
	h := newModuleLoopHost(t, true)
	c := New(h, &Work{})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		c.Loop(ctx)
		close(done)
	}()

	waitRound(t, h.st)
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("capture Loop did not return after context cancellation")
	}
}

// A manager without a database starts the loop with a Host whose Store is nil: the component's Loop returns at once,
// as the central captureLoop did, instead of spinning.
func TestModuleLoopWithoutStoreReturns(t *testing.T) {
	h := newModuleLoopHost(t, false)
	c := New(h, &Work{})
	done := make(chan struct{})
	go func() { c.Loop(context.Background()); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Loop blocked without a store")
	}
}

// The loop name is taken once in a registry: another module registering "capture-sort" is a defect naming both owners.
func TestModuleLoopNameIsTakenOnce(t *testing.T) {
	h := newModuleLoopHost(t, true)
	c := New(h, &Work{})
	p := modulePorts{}
	reg := seam.NewRegistry(p, p, p, p)
	reg.Register(NewModule(c))
	raisesModule(t, `loop "capture-sort" is registered twice, by "capture-sort" and "other-capture"`, func() {
		reg.Register(otherCaptureLoop{})
	})
}

type otherCaptureLoop struct{}

func (otherCaptureLoop) Name() seam.ModuleName { return seam.NewModuleName("other-capture") }
func (otherCaptureLoop) Register(k seam.Kernel) {
	k.Loop(seam.NewLoopName("capture-sort"), func(context.Context) {})
}

func raisesModule(t *testing.T, want string, f func()) {
	t.Helper()
	defer func() {
		d, ok := recover().(defect.Defect)
		if !ok {
			t.Fatalf("want a defect.Defect containing %q, got none", want)
		}
		if !strings.Contains(d.Error(), want) {
			t.Fatalf("defect %q does not say %q", d.Error(), want)
		}
	}()
	f()
}
