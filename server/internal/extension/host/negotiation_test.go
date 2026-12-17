package host

import (
	"context"
	"encoding/json"
	"net"
	"testing"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/negotiation"
	"github.com/nwverse/persona/server/internal/rpc"
)

func initializeResultForTest(t *testing.T, answer extension.InitializeResult) (extension.InitializeResult, bool) {
	t.Helper()
	hostConn, programConn := net.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	hostPeer := rpc.New("host-negotiation-test", hostConn)
	hostPeer.Cancels = cancelableMethods(false)
	programPeer := rpc.New("program-negotiation-test", programConn)
	programPeer.OnRequest = func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		if method != extension.MInitialize {
			return nil, &rpc.Error{Code: extension.CodeUnknownMethod, Message: method}
		}
		return answer, nil
	}
	serveDone := make(chan struct{}, 2)
	go func() {
		_ = hostPeer.Serve(ctx, hostConn)
		serveDone <- struct{}{}
	}()
	go func() {
		_ = programPeer.Serve(ctx, programConn)
		serveDone <- struct{}{}
	}()
	t.Cleanup(func() {
		cancel()
		_ = hostConn.Close()
		_ = programConn.Close()
		for range 2 {
			<-serveDone
		}
	})

	p := &Proc{spec: Spec{Init: func(context.Context) (extension.InitializeParams, error) {
		return extension.InitializeParams{Extension: extension.ExtensionInfo{ID: "demo", Version: "1.0.0"}}, nil
	}}}
	s := &session{peer: hostPeer}
	if err := p.initialize(ctx, s); err != nil {
		t.Fatal(err)
	}
	if !hostPeer.Cancels["connector.archive.changes"] || hostPeer.Cancels["ui.page.mount"] != (answer.UIPageCancellation == 1) {
		t.Fatalf("cancellation methods after initialize: %v", hostPeer.Cancels)
	}
	p.mu.Lock()
	p.sess = s
	p.mu.Unlock()
	return p.Result()
}

func TestLegacyInitializeKeepsOldBehavior(t *testing.T) {
	got, ok := initializeResultForTest(t, extension.InitializeResult{
		Protocol: extension.Protocol,
		ID:       "demo",
		Version:  "1.0.0",
		Contributes: map[string]json.RawMessage{
			"connectors": json.RawMessage(`[{"id":"legacy"}]`),
		},
	})
	if !ok || got.HostCapabilities != nil {
		t.Fatalf("legacy initialize: ok=%v capabilities=%#v, want an initialized result with no declaration", ok, got.HostCapabilities)
	}
	if string(got.Contributes["connectors"]) != `[{"id":"legacy"}]` {
		t.Fatalf("legacy contributions changed: %s", got.Contributes["connectors"])
	}
	encoded, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &fields); err != nil {
		t.Fatal(err)
	}
	if _, present := fields["host_capabilities"]; present {
		t.Fatalf("legacy result grew a non-empty declaration on re-encode: %s", encoded)
	}
}

func TestInitializeRetainsExplicitHostCapabilities(t *testing.T) {
	capabilities := negotiation.Set{{Name: negotiation.UIActionDeadline, Methods: []negotiation.Method{{
		Contribution: "connection", Name: negotiation.UIActionMethod, Version: 4, DeadlineMS: 90_000,
	}}}}
	got, ok := initializeResultForTest(t, extension.InitializeResult{
		Protocol: extension.Protocol, ID: "demo", Version: "1.0.0", HostCapabilities: capabilities,
	})
	if !ok {
		t.Fatal("initialized result is unavailable")
	}
	answer := got.HostCapabilities.Negotiate(negotiation.Request{
		Capability: negotiation.UIActionDeadline, Contribution: "connection", Method: negotiation.UIActionMethod,
		MaxVersion: 1, MaxDeadlineMS: 35_000,
	})
	if answer.Status != negotiation.Supported || answer.Version != 1 || answer.DeadlineMS != 35_000 {
		t.Fatalf("initialized capabilities negotiated as %+v", answer)
	}
}

func TestInitializeKeepsArchiveAndPageCancellation(t *testing.T) {
	_, ok := initializeResultForTest(t, extension.InitializeResult{Protocol: extension.Protocol, ID: "demo", Version: "1.0.0", UIPageCancellation: 1})
	if !ok {
		t.Fatal("missing initialized result")
	}
}
