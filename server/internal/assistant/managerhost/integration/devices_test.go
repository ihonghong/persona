package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
)

type stubDevices struct {
	assistant.Devices
	calls []string
}

func (f *stubDevices) Has(id string) bool { return id == "box" }

func (f *stubDevices) CallNode(_ context.Context, id, method string, _ json.RawMessage) (json.RawMessage, error) {
	f.calls = append(f.calls, id+" "+method)
	return json.RawMessage(`{"ok":true}`), nil
}

// The assistant's calls to a node go straight to its own device layer; what the hub answers (its lists, following a
// conversation, a send under the apps' once-only guard) and machines it does not have still go to the hub.
func TestDeviceCallsGoToTheDevicesFirst(t *testing.T) {
	d := &stubDevices{}
	b := assistant.NewBusHub(assistant.BusOptions{Hub: "http://127.0.0.1:1", Token: "jb_x", Devices: d})
	ctx := context.Background()
	for _, method := range []string{assistant.DeviceSessionSend, assistant.DeviceSessionStart, assistant.DeviceSessionItems, assistant.DeviceAssistantSend} {
		if out, err := b.DeviceCall(ctx, assistant.DeviceCall{Device: "box", Method: method}); err != nil || string(out) != `{"ok":true}` {
			t.Fatalf("%s: %s %v", method, out, err)
		}
	}
	for _, c := range []assistant.DeviceCall{{Device: "box", Method: assistant.DeviceSessionsList}, {Device: "box", Method: assistantwire.DeviceSessionFollow},
		{Device: "box", Method: assistantwire.DeviceSessionSendOnce}, {Device: assistant.DeviceAll, Method: assistant.DeviceDevicesList},
		{Device: "elsewhere", Method: assistant.DeviceSessionSend}} {
		if _, err := b.DeviceCall(ctx, c); !errors.Is(err, bus.ErrOffline) { // to the hub, which is not there
			t.Fatalf("%s %s went to %v", c.Device, c.Method, err)
		}
	}
	if len(d.calls) != 4 {
		t.Fatalf("the devices got %v", d.calls)
	}
}
