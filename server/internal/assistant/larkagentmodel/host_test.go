package larkagentmodel

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/convswitch"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// fakeHost is the component's Host in its tests: the platform's fake, with the models and the conversation switch book
// on the fake's memory store, the origin and logical switch answers a test gives, and a record of what the component
// asked. Its own store is the logical switch store (switchStore) over that memory store.
type fakeHost struct {
	*platformtest.FakeBase
	mem    *platformtest.MemStore
	models *models.Component
	book   *convswitch.Component

	mu          sync.Mutex
	lark        bool   // LarkAgentConversation's answer
	larkx       bool   // LarkxChannelOrigin's answer
	engine      string // LogicalEngine's identity; "" answers that the launcher prepares no segment
	segmentsOff bool   // SegmentsEnabled's answer is its opposite
	asked       []string
	sent        []map[string]any // a copy of the params each LogicalSendModel was handed
}

func newFakeHost(t *testing.T) *fakeHost {
	t.Helper()
	b := platformtest.NewBase(t)
	h := &fakeHost{FakeBase: b, mem: b.MemStore()}
	h.models = models.New(&modelsHost{FakeBase: b})
	h.book = convswitch.New(&bookHost{FakeBase: b})
	return h
}

func (h *fakeHost) note(method string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.asked = append(h.asked, method)
}

func (h *fakeHost) askedOf(method string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := 0
	for _, m := range h.asked {
		if m == method {
			n++
		}
	}
	return n
}

func (h *fakeHost) Store() platform.Store { return &switchStore{MemStore: h.mem} }

func (h *fakeHost) ConversationExecutionNow(machine string, row proto.Session, _ *db.LogicalConversation) models.ConversationExecution {
	return executionOf(machine, row)
}

func (h *fakeHost) ConversationSwitchResolver(defaultMachine string) convswitch.Resolver {
	return func(ctx context.Context, targetMachine, id string) (proto.Session, error) {
		machine := cmp.Or(targetMachine, defaultMachine)
		row, ok := h.Session(ctx, machine, id)
		if !ok {
			return proto.Session{}, errors.New("conversation not found")
		}
		row.MachineID = machine
		return row, nil
	}
}

func (h *fakeHost) Convswitch() *convswitch.Component { return h.book }

func (h *fakeHost) HistoryWake() { h.note("HistoryWake") }

func (h *fakeHost) LarkAgentConversation(context.Context, string, string) bool {
	h.note("LarkAgentConversation")
	return h.lark
}

func (h *fakeHost) LarkxChannelOrigin(context.Context, string, string) bool {
	h.note("LarkxChannelOrigin")
	return h.larkx
}

func (h *fakeHost) LogicalChanged() { h.note("LogicalChanged") }

func (h *fakeHost) LogicalEngine(context.Context, string, string) (string, bool, error) {
	h.note("LogicalEngine")
	return h.engine, h.engine != "", nil
}

func (h *fakeHost) LogicalSendModel(_ context.Context, _ string, _ string, p map[string]any) (bool, error) {
	h.note("LogicalSendModel")
	h.mu.Lock()
	defer h.mu.Unlock()
	h.sent = append(h.sent, maps.Clone(p))
	return true, nil
}

func (h *fakeHost) Models() *models.Component { return h.models }

func (h *fakeHost) SegmentsEnabled(context.Context) bool { return !h.segmentsOff }

func (h *fakeHost) SessionEngineAgent(row proto.Session) string { return row.Agent }

// executionOf is what a conversation at its first segment runs on: what its row says.
func executionOf(machine string, row proto.Session) models.ConversationExecution {
	return models.ConversationExecution{Machine: cmp.Or(row.MachineID, machine), Launcher: row.Launcher, Model: row.Model, Effort: row.Effort}
}

// switchStore is the logical switch store the component and the book's PlanItem read: the memory store's settings,
// and no logical conversation (every conversation is at its first segment). A store method nothing here reads
// panics on the nil interface.
type switchStore struct {
	*platformtest.MemStore
	ports.LogicalSwitchStore
}

func (*switchStore) LogicalConversation(context.Context, string, string) (*db.LogicalConversation, error) {
	return nil, nil
}

// The conversation stays busy so repeated inputs find the saved first-turn batch.
type bookHost struct {
	nilBookHost
	*platformtest.FakeBase
}

type nilBookHost struct{ convswitch.Host }

type bookModels struct{ convswitch.SwitchModels }

func (bookModels) ExecDecl(context.Context) models.ExecDecl { return models.ExecDecl{} }
func (*bookHost) Models() convswitch.SwitchModels           { return bookModels{} }

func (h *bookHost) ConversationSwitchBlocked(string, string, proto.Session, bool) bool { return true }

func (*bookHost) ConversationSwitch() convswitch.ConversationSwitch { return busySwitch{} }

type busySwitch struct{ convswitch.ConversationSwitch }

func (busySwitch) Inspect(_ context.Context, k convswitch.OperationKey, row proto.Session) (convswitch.SwitchSnapshot, error) {
	machine, _, _, _ := k.Address()
	return convswitch.NewSnapshot(k.Conversation(), row, nil, executionOf(machine, row), time.Time{})
}
func (busySwitch) Observe(context.Context, convswitch.OperationKey) (convswitch.Receipt, error) {
	return convswitch.Receipt{}, nil
}
func (busySwitch) Apply(context.Context, convswitch.ConditionalSwitch) (convswitch.Receipt, error) {
	return convswitch.Receipt{}, db.ErrConversationSwitchBusy
}

// modelsHost is the models' Host: the platform's fake (its memory store and its log), and no conversation picked
// through a logical conversation. A Host method nothing here answers panics on the nil Host, which nilModelsHost
// holds deeper than the fake's methods.
type modelsHost struct {
	nilModelsHost
	*platformtest.FakeBase
}

type nilModelsHost struct{ models.Host }

func (h *modelsHost) LogicalPickConversation(context.Context, string, string) (*db.LogicalConversation, error) {
	return nil, nil
}

// AdmissionLauncherGroups is none: no launcher group is saved.
func (h *modelsHost) AdmissionLauncherGroups(context.Context) ([]models.LauncherGroup, bool) {
	return nil, false
}

// Settings is the settings of an assistant on the computer "server" with nothing else saved.
func (h *modelsHost) Settings(context.Context) models.SettingsView {
	return models.NewSettingsView("server", "", "server", "", "", nil, false)
}

// larkChat is the existing Lark /agent conversation the tests send to: the assistant's, on lark-custom with Claude
// Code.
var larkChat = proto.Session{SessionID: "lark-chat", MachineID: "server", Assistant: true, Launcher: "lark-custom",
	Agent: "claude", Model: "selected", Effort: "high"}

// bindLarkAgent saves b as the Lark /agent purpose's own binding.
func bindLarkAgent(t *testing.T, h *fakeHost, b assistantwire.ModelBinding) {
	t.Helper()
	if err := h.models.SaveModelRecord(context.Background(), models.PurposeLarkAgent, 0, b); err != nil {
		t.Fatal(err)
	}
}

// New builds the component on a fake Host alone, so its tests compile and run without the assistant's root package,
// which is what a component is for (docs/server/architecture.md "The assistant root package").
func TestNewTakesNoService(t *testing.T) {
	c := New(newFakeHost(t))
	if _, ok := c.host.Store().(ports.LogicalSwitchStore); !ok {
		t.Fatal("the fake's store is no logical switch store")
	}
}

// A launcher or a model the message names itself keeps its precedence: the component leaves the send alone and asks
// nothing. A blank model names none.
func TestAnExplicitLauncherOrModelIsLeftAlone(t *testing.T) {
	ctx := context.Background()
	for _, params := range []map[string]any{
		{"launcher": "lark-custom"},
		{"model": "one-message"},
		{"launcher": "other-custom", "model": "one-message", "effort": "low"},
	} {
		h := newFakeHost(t)
		h.lark = true
		want := maps.Clone(params)
		handled, err := New(h).FollowsCurrentModel(ctx, "server", larkChat.SessionID, params)
		if handled || err != nil || !maps.Equal(params, want) {
			t.Fatalf("%v: handled=%v err=%v params=%v", want, handled, err, params)
		}
		if len(h.asked) != 0 {
			t.Fatalf("%v: the component asked %v", want, h.asked)
		}
	}
	h := newFakeHost(t)
	params := map[string]any{"model": "  "}
	if handled, err := New(h).FollowsCurrentModel(ctx, "server", larkChat.SessionID, params); handled || err != nil {
		t.Fatalf("a blank model on no Lark /agent conversation: handled=%v err=%v", handled, err)
	}
	if h.askedOf("LarkAgentConversation") != 1 {
		t.Fatalf("a blank model was taken as the message's own: asked %v", h.asked)
	}
}

// The unified larkx channel's ordinary origin follows the purpose only once the Lark /agent purpose has a binding of
// its own: with none it keeps its pre-#25834 send path, and the component leaves the send alone.
func TestTheChannelOriginWithNoOverrideIsLeftAlone(t *testing.T) {
	ctx := context.Background()
	h := newFakeHost(t)
	h.lark, h.larkx = true, true
	h.SetSessions("server", larkChat)
	c := New(h)
	if c.OverrideSaved(ctx) {
		t.Fatal("an override is saved before any was")
	}
	params := map[string]any{"text": "continue"}
	handled, err := c.FollowsCurrentModel(ctx, "server", larkChat.SessionID, params)
	if handled || err != nil || len(params) != 1 {
		t.Fatalf("the channel origin with no override: handled=%v err=%v params=%v", handled, err, params)
	}
	if h.askedOf("LarkxChannelOrigin") != 1 || h.askedOf("LogicalSendModel") != 0 || h.askedOf("LogicalEngine") != 0 {
		t.Fatalf("asked %v", h.asked)
	}

	// With an override saved, the same conversation follows it.
	bindLarkAgent(t, h, assistantwire.ModelBinding{Provider: "launcher.lark-custom", Model: "selected-new", Effort: "low"})
	if !c.OverrideSaved(ctx) {
		t.Fatal("the saved override is not seen")
	}
	params = map[string]any{"text": "continue"}
	handled, err = c.FollowsCurrentModel(ctx, "server", larkChat.SessionID, params)
	if !handled || err != nil || params["launcher"] != "lark-custom" || params["model"] != "selected-new" {
		t.Fatalf("the channel origin with an override: handled=%v err=%v params=%v", handled, err, params)
	}
}

// When the purpose's launcher runs on the conversation's engine, the component applies the whole binding (launcher,
// model and effort) to the send and hands it to the logical send's model step marked as inherited, and queues no
// switch: once on the conversation's own launcher, once on another launcher of the same engine.
func TestTheSameEngineAppliesTheBinding(t *testing.T) {
	ctx := context.Background()
	for _, launcher := range []string{"lark-custom", "other-custom"} {
		h := newFakeHost(t)
		h.lark = true
		h.engine = "claude"
		h.SetSessions("server", larkChat)
		bindLarkAgent(t, h, assistantwire.ModelBinding{Provider: "launcher." + launcher, Model: "selected-new", Effort: "low"})
		params := map[string]any{"text": "continue", "model_fingerprint": "stale"}
		handled, err := New(h).FollowsCurrentModel(ctx, "server", larkChat.SessionID, params)
		if !handled || err != nil {
			t.Fatalf("%s: handled=%v err=%v", launcher, handled, err)
		}
		if params["launcher"] != launcher || params["model"] != "selected-new" || params["effort"] != "low" {
			t.Fatalf("%s: the binding was not applied: %v", launcher, params)
		}
		if params["model_fingerprint"] == "stale" {
			t.Fatalf("%s: the old model's fingerprint stayed: %v", launcher, params)
		}
		if _, ok := params[InheritedModelKey]; ok {
			t.Fatalf("%s: the inherited mark outlived the step: %v", launcher, params)
		}
		if want := map[bool]int{true: 0, false: 1}[launcher == larkChat.Launcher]; h.askedOf("LogicalEngine") != want {
			t.Fatalf("%s: the launcher's execution identity was asked %d times, want %d", launcher, h.askedOf("LogicalEngine"), want)
		}
		if len(h.sent) != 1 || h.sent[0][InheritedModelKey] != true {
			t.Fatalf("%s: the logical send's model step saw %v", launcher, h.sent)
		}
		if state, _, err := h.book.Load(ctx); err != nil || len(state.Batches) != 0 || h.askedOf("LogicalChanged") != 0 {
			t.Fatalf("%s: a switch was queued: %+v %v", launcher, state, err)
		}
	}
}

// When the purpose's launcher runs on another engine, the component queues one automatic switch onto it in the
// conversation switch book, a first-turn batch the original input waits behind, and leaves the send's params to the
// caller. A second input before the switch ran queues no second one.
func TestADifferentEngineQueuesOneSwitch(t *testing.T) {
	ctx := context.Background()
	h := newFakeHost(t)
	h.lark = true
	h.engine = "codex"
	h.SetSessions("server", larkChat)
	bindLarkAgent(t, h, assistantwire.ModelBinding{Provider: "launcher.codex", Model: "new-model", Effort: "high"})
	c := New(h)
	for i := 0; i < 2; i++ {
		params := map[string]any{"text": "continue in the existing topic"}
		handled, err := c.FollowsCurrentModel(ctx, "server", larkChat.SessionID, params)
		if handled || err != nil || len(params) != 1 {
			t.Fatalf("input %d: handled=%v err=%v params=%v", i, handled, err, params)
		}
	}
	state, _, err := h.book.Load(ctx)
	if err != nil || len(state.Batches) != 1 || len(state.Batches[0].Items) != 1 {
		t.Fatalf("not one queued switch: %+v %v", state, err)
	}
	batch := state.Batches[0]
	item := batch.Items[0]
	if !batch.FirstTurn || batch.ID == "" || item.Outcome != convswitch.Queued || item.Machine != "server" ||
		item.ConversationID != larkChat.SessionID {
		t.Fatalf("not the conversation's queued first-turn switch: %+v", batch)
	}
	if id, ok := strings.CutPrefix(item.OperationID, "lark-model:"); !ok || len(id) != 32 {
		t.Fatalf("not the automatic Lark model switch: %q", item.OperationID)
	}
	if item.Target.Launcher != "codex" || item.Target.Model != "new-model" || item.Target.Effort != "high" || item.Target.Machine != "server" {
		t.Fatalf("the switch's target is not the purpose's binding: %+v", item.Target)
	}
	if h.askedOf("LogicalChanged") != 1 || h.askedOf("HistoryWake") != 1 || h.askedOf("LogicalSendModel") != 0 {
		t.Fatalf("asked %v", h.asked)
	}
}

// Only the assistant's own conversation follows the purpose: with no row, a row that is not the assistant's, a pane's
// row or a deleted row the component leaves the send alone and asks for no execution identity, though the purpose's
// launcher runs on another engine.
func TestRowsNotTheAssistantsAreLeftAlone(t *testing.T) {
	ctx := context.Background()
	deleted := larkChat
	deleted.SetDeleted(true)
	for name, row := range map[string]*proto.Session{
		"no row":   nil,
		"not its":  {SessionID: larkChat.SessionID, MachineID: "server", Launcher: "lark-custom", Agent: "claude"},
		"a pane's": {SessionID: larkChat.SessionID, MachineID: "server", Assistant: true, PaneID: "%1", Launcher: "lark-custom", Agent: "claude"},
		"deleted":  &deleted,
	} {
		h := newFakeHost(t)
		h.lark = true
		h.engine = "codex"
		if row != nil {
			h.SetSessions("server", *row)
		}
		bindLarkAgent(t, h, assistantwire.ModelBinding{Provider: "launcher.codex", Model: "new-model", Effort: "high"})
		params := map[string]any{"text": "continue"}
		handled, err := New(h).FollowsCurrentModel(ctx, "server", larkChat.SessionID, params)
		if handled || err != nil || len(params) != 1 {
			t.Fatalf("%s: handled=%v err=%v params=%v", name, handled, err, params)
		}
		if h.askedOf("LogicalEngine") != 0 || h.askedOf("LogicalSendModel") != 0 || h.askedOf("LogicalChanged") != 0 {
			t.Fatalf("%s: asked %v", name, h.asked)
		}
		if state, _, err := h.book.Load(ctx); err != nil || len(state.Batches) != 0 {
			t.Fatalf("%s: a switch was queued: %+v %v", name, state, err)
		}
	}
}

// What the component cannot do it says, and it neither sends on the previous model nor queues a switch: a launcher
// the node cannot run the conversation on, a manager without logical segments asked to move it to another engine,
// and an effort the binding names that the launcher's model step drops (an Orchestrator model takes none).
func TestWhatCannotFollowIsRefused(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name        string
		binding     assistantwire.ModelBinding
		segmentsOff bool
		handled     bool
		err         string
	}{
		{name: "no segment on the node", binding: assistantwire.ModelBinding{Provider: "launcher.codex", Model: "new-model"},
			handled: true, err: `launcher "codex" cannot run an existing Lark /agent conversation on server`},
		{name: "no logical segments", binding: assistantwire.ModelBinding{Provider: "launcher.codex", Model: "new-model"},
			segmentsOff: true, err: "this hub cannot move an existing Lark /agent conversation to another runtime; update the manager"},
		{name: "the effort dropped", binding: assistantwire.ModelBinding{Provider: "launcher.lark-custom", Model: "gemini-orchestrator", Effort: "high"},
			handled: true, err: `the current Lark /agent effort "high" was not applied to launcher "lark-custom"`},
	} {
		h := newFakeHost(t)
		h.lark = true
		h.segmentsOff = tc.segmentsOff
		h.SetSessions("server", larkChat)
		bindLarkAgent(t, h, tc.binding)
		handled, err := New(h).FollowsCurrentModel(ctx, "server", larkChat.SessionID, map[string]any{"text": "continue"})
		if handled != tc.handled || err == nil || err.Error() != tc.err {
			t.Fatalf("%s: handled=%v err=%v, want handled=%v err=%q", tc.name, handled, err, tc.handled, tc.err)
		}
		if h.askedOf("LogicalSendModel") != 0 || h.askedOf("LogicalChanged") != 0 {
			t.Fatalf("%s: asked %v", tc.name, h.asked)
		}
		if state, _, err := h.book.Load(ctx); err != nil || len(state.Batches) != 0 {
			t.Fatalf("%s: a switch was queued: %+v %v", tc.name, state, err)
		}
	}
}
