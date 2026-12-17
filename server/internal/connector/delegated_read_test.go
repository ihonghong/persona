package connector

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

type ambiguousProvider struct{ *fake }

func (c ambiguousProvider) Tools() []proto.Tool {
	return []proto.Tool{{Name: "example_send"}, {Name: "example_lookup"}, {Name: "example_messages"}}
}
func (c ambiguousProvider) Actions() []proto.Tool { return []proto.Tool{{Name: "example_lookup"}} }

func TestDelegatedConnectorProof(t *testing.T) {
	c := &fake{id: "example", status: Status{State: StateOK}}
	ambiguous := ambiguousProvider{c}
	if DelegableRead(ambiguous, "example_send") || DelegableRead(ambiguous, "example_lookup") || !ChatProvider(ambiguous) {
		t.Fatal("invalid declaration accepted")
	}
	r := NewRegistry(nil)
	if err := r.Add(c); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, source string
		ok           bool
	}{
		{"example_read", "connector:example", true},
		{"example_read", "connector:other", false},
		{"example_comment", "connector:example", false},
	} {
		ctx := WithDelegatedRead(WithOwnerCaller(t.Context()), tc.name, tc.source, false, nil, func(context.Context, string, string) bool { return true })
		if OwnerCallerOf(ctx) {
			t.Fatal("owner identity crossed the boundary")
		}
		action, result := r.PrepareCall(ctx, tc.name, json.RawMessage(`{}`))
		if action != nil || result == nil || result.IsError == tc.ok {
			t.Fatalf("%+v: %+v", tc, result)
		}
	}
	c.status.State = StateDisabled
	ctx := WithDelegatedRead(t.Context(), "example_read", "connector:example", false, nil, nil)
	if _, r := r.PrepareCall(ctx, "example_read", nil); r == nil || !r.IsError {
		t.Fatal("disabled provider executed")
	}
}
