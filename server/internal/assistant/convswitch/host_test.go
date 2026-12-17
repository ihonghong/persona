package convswitch

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/proto"
)

// fakeHost is the component's Host in its tests: the platform's fake, and no conversation, logical switch, model or
// fleet behind it. A test that needs one of those answers gives this struct the field that says it.
type fakeHost struct {
	*platformtest.FakeBase
}

var errNoFake = errors.New("convswitch test: not faked")

func (fakeHost) AccessibleConversationOnMachine(context.Context, string, string, string) (proto.Session, error) {
	return proto.Session{}, errNoFake
}

func (fakeHost) ConversationSwitch() ConversationSwitch { return nil }

func (fakeHost) ConfirmOutbound(context.Context, string, string, string, string, string, json.RawMessage) (bool, string, error) {
	return false, "", errNoFake
}

func (fakeHost) ConversationSwitchBlocked(string, string, proto.Session, bool) bool { return false }

func (fakeHost) DirectionMachine(context.Context, string) string { return "" }

func (fakeHost) LimitFallbackStatus(context.Context, ConversationSwitchItem, proto.Session, ConversationSwitchFallback) (bool, bool) {
	return false, false
}

func (h fakeHost) AutoFresh() RotationPolicy { return h }
func (fakeHost) Valid(context.Context, ConversationSwitchState, ConversationSwitchItem, ConversationSwitchAutoFresh) bool {
	return true
}
func (fakeHost) Committed(ConversationSwitchBatch) {}
func (fakeHost) HistoryWake()                      {}

func (fakeHost) KnownSpace(context.Context, string) (string, error) { return "", nil }

func (fakeHost) LimitRestoreNodeOffline(context.Context, string) bool { return false }

func (fakeHost) LinkDown(error) bool { return false }

func (fakeHost) LogicalChanged() {}

func (fakeHost) MachineID(context.Context) string { return "" }

func (fakeHost) Models() SwitchModels { return nil }

func (fakeHost) Refusal(_ context.Context, code string) error { return errors.New(code) }

// New builds the component on a fake Host alone, so the component's tests compile and run without the assistant's root
// package, which is what a component is for (docs/server/architecture.md "The assistant root package"); its routes are
// the batch's start and its status.
func TestNewTakesNoService(t *testing.T) {
	base := platformtest.NewBase(t)
	c := New(fakeHost{base})
	if c.host.Store() == nil {
		t.Fatal("the component's Host hands it no store")
	}
	c.Routes()
	want := []string{"POST /api/v1/assistant/conversation-switches", "GET /api/v1/assistant/conversation-switches/{batch}"}
	if got := base.Patterns(); !slices.Equal(got, want) {
		t.Fatalf("routes %v, want %v", got, want)
	}
}
