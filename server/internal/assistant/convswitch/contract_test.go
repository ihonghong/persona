package convswitch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func (chatModels) SameExecutionNow(_ context.Context, a, b models.ConversationExecution) bool {
	return models.SameConversationExecution(a, b)
}

func TestConditionalSwitchRechecksSource(t *testing.T) {
	ref := assistantwire.SessionRef{MachineID: "origin", SessionID: "chat"}
	c := &db.LogicalConversation{MachineID: ref.MachineID, SessionID: ref.SessionID, Epoch: 2,
		Segments: []logwire.Segment{{ID: "active", MachineID: "other", SessionID: "private", State: "active"}}}
	before := models.ConversationExecution{Machine: "other", Launcher: "claude", Model: "old", PermissionMode: "plan"}
	source, err := NewSnapshot(ref, proto.Session{}, c, before, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	item := ConversationSwitchItem{Machine: ref.MachineID, ConversationID: ref.SessionID, OperationID: "change", ExpectedEpoch: 2,
		Before: before, Target: models.ConversationExecution{Machine: "other", Launcher: "codex", Model: "new"}}
	q := item.conditional(&ConversationSwitchBatch{}, source, models.ExecDecl{})
	if err := q.Check(t.Context(), chatModels{}, source); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*SwitchSnapshot){
		"logical session":  func(s *SwitchSnapshot) { s.logical.SessionID = "another" },
		"physical machine": func(s *SwitchSnapshot) { s.physical.MachineID = "origin" },
		"physical session": func(s *SwitchSnapshot) { s.physical.SessionID = "new" },
		"active segment":   func(s *SwitchSnapshot) { s.segment = "later" },
		"epoch":            func(s *SwitchSnapshot) { s.epoch++ },
		"revision":         func(s *SwitchSnapshot) { s.pick.Revision++ },
		"model":            func(s *SwitchSnapshot) { s.execution.Model = "manual" },
		"permission":       func(s *SwitchSnapshot) { s.execution.PermissionMode = "default" },
	} {
		t.Run(name, func(t *testing.T) {
			now := source
			change(&now)
			if err := q.Check(t.Context(), chatModels{}, now); !errors.Is(err, errChanged) {
				t.Fatalf("stale approval: %v", err)
			}
		})
	}
	c.Switch = &db.ConversationSwitch{OperationID: "pending", Phase: "preparing"}
	busy, err := NewSnapshot(ref, proto.Session{}, c, before, time.Time{})
	if err != nil || !errors.Is(q.Check(t.Context(), chatModels{}, busy), db.ErrConversationSwitchBusy) {
		t.Fatalf("another operation must keep this one queued: %+v %v", busy, err)
	}
	c.Deleted = true
	if _, err := NewSnapshot(ref, proto.Session{}, c, before, time.Time{}); !errors.Is(err, errUnavailable) {
		t.Fatalf("deleted source: %v", err)
	}
}

func TestConditionalSwitchOriginalPickChangedSinceInspection(t *testing.T) {
	ref := assistantwire.SessionRef{MachineID: "server", SessionID: "chat"}
	before := models.ConversationExecution{Machine: "server", Launcher: "claude"}
	source, err := NewSnapshot(ref, proto.Session{}, nil, before, time.Unix(100, 0))
	if err != nil {
		t.Fatal(err)
	}
	item := ConversationSwitchItem{Machine: ref.MachineID, ConversationID: ref.SessionID, OperationID: "reset", ExpectedEpoch: 1, Before: before, ResetPick: true}
	q := item.conditional(&ConversationSwitchBatch{}, source, models.ExecDecl{})
	source.pickedAt = source.pickedAt.Add(time.Second)
	if err := q.Check(t.Context(), chatModels{}, source); !errors.Is(err, errChanged) {
		t.Fatalf("same execution was picked again before reset: %v", err)
	}
}

func TestLogicalSwitchCarry(t *testing.T) {
	var legacy LogicalSwitchRequest
	if err := json.Unmarshal([]byte(`{"fresh_segment":true}`), &legacy); err != nil || legacy.Carry != assistantwire.SegmentCarryUnset {
		t.Fatalf("legacy switch: %+v, %v", legacy, err)
	}
	if b, err := json.Marshal(legacy); err != nil || bytes.Contains(b, []byte(`"carry"`)) {
		t.Fatalf("legacy request gained a carry mode: %s, %v", b, err)
	}
	for _, raw := range []string{`"other"`, `""`, `null`} {
		var request LogicalSwitchRequest
		if err := json.Unmarshal([]byte(`{"fresh_segment":true,"carry":`+raw+`}`), &request); err == nil {
			t.Fatalf("preparation accepted %s", raw)
		}
	}
	if _, err := json.Marshal(LogicalSwitchRequest{FreshSegment: true, Carry: "future"}); err == nil {
		t.Fatal("persisted an invalid carry mode")
	}
}
