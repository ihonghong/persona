package node

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/compaction"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestCompactRecoveryDeliveryRetryAndRestart(t *testing.T) {
	n := assistantNode(t)
	const id = "11111111-2222-3333-4444-555555555555"
	n.state.put(id, sessionState{Launcher: "claude", Cwd: "/example", CompactProfile: compaction.Discussion(), CompactInstructions: "discussion", DiscussionLedger: `{"version":1}`})
	n.contextCompacted(id)
	st, _ := n.state.get(id)
	if st.RecoveryPending == "" {
		t.Fatal("compaction did not create a checkpoint")
	}
	// A restart keeps only what the hub kept: the record goes the way state.put and state.load take it, through the
	// hub's db.NodeSession, which once dropped the checkpoint (#24652).
	raw, err := json.Marshal(st) // state.put
	if err != nil {
		t.Fatal(err)
	}
	var kept db.NodeSession
	if err := json.Unmarshal(raw, &kept); err != nil {
		t.Fatal(err)
	}
	if raw, err = json.Marshal(map[string]db.NodeSession{id: kept}); err != nil { // state.load
		t.Fatal(err)
	}
	var reloaded map[string]sessionState
	if err := json.Unmarshal(raw, &reloaded); err != nil {
		t.Fatal(err)
	}
	loaded := reloaded[id]
	if loaded.DiscussionLedger != st.DiscussionLedger || loaded.CompactProfile != st.CompactProfile || loaded.CompactInstructions != st.CompactInstructions || loaded.RecoveryPending != st.RecoveryPending || loaded.RecoveryHookPending != st.RecoveryHookPending {
		t.Fatalf("hub copy lost the checkpoint: %q/%v, want %q/%v", loaded.RecoveryPending, loaded.RecoveryHookPending, st.RecoveryPending, st.RecoveryHookPending)
	}
	n.state = newState()
	n.state.merge(reloaded)
	// A manager on the previous format still sends an opaque block with the same recovery ID.
	answer := contextAnswer{RecoveryID: loaded.RecoveryPending, Recovery: `<persona-context kind="context" title="Compaction recovery" checkpoint="` + loaded.RecoveryPending + `">Recovery records</persona-context>`}
	first, _ := n.turnContext(id, answer) // failed delivery: no commit
	second, commit := n.turnContext(id, answer)
	if first != second || !strings.Contains(second, answer.Recovery) {
		t.Fatal("failed delivery consumed recovery")
	}
	commit()
	st, _ = n.state.get(id)
	if st.RecoveryPending != "" {
		t.Fatal("confirmed delivery did not consume recovery")
	}
	if duplicate, _ := n.turnContext(id, answer); strings.Contains(duplicate, answer.Recovery) {
		t.Fatal("consumed checkpoint was delivered twice")
	}
	n.contextCompacted(id)
	fresh, _ := n.state.get(id)
	if fresh.RecoveryPending == answer.RecoveryID {
		t.Fatal("new compaction reused its checkpoint")
	}
	_, staleCommit := n.turnContext(id, answer)
	staleCommit()
	freshAfter, _ := n.state.get(id)
	if freshAfter.RecoveryPending != fresh.RecoveryPending {
		t.Fatal("stale delivery consumed a newer checkpoint")
	}
}

func TestCompactRecoverySummaryInstructionsReachRuntimes(t *testing.T) {
	n := assistantNode(t)
	const id = "11111111-2222-3333-4444-555555555555"
	instructions := prompts.RenderCompactInstructions("zh-Hans")
	n.state.put(id, sessionState{CompactInstructions: instructions})
	if got := n.assistantCompactCommand(id); got != "/compact "+instructions {
		t.Fatalf("Claude command: %q", got)
	}
	config := n.codexAssistantConfig("proc-test", []string{"persona"}, codexThreadOptions{compactPrompt: n.assistantCompactInstructions(id)})
	if config["compact_prompt"] != instructions {
		t.Fatalf("Codex compact prompt: %q", config["compact_prompt"])
	}

	// External runtimes (e.g. Antigravity) also receive the aligned compact instructions.
	rn, hub := runtimeNode(t)
	assistantHub(hub)
	rtID := agyAgent + "-" + id
	cwd := filepath.Join(rn.home, ".persona", "assistant")
	rn.state.put(rtID, sessionState{Launcher: agyAgent, Cwd: cwd, CompactInstructions: instructions})
	host := dialAgyCompanionForStoppedTest(t, rn, rtID, time.Now().Add(-time.Minute))
	var sent map[string]any
	setRuntimeAnswer(host, func(method string, raw json.RawMessage) (any, error) {
		if method == "session.send" {
			if err := json.Unmarshal(raw, &sent); err != nil {
				return nil, err
			}
		}
		return map[string]any{"ok": true}, nil
	})
	if err := rn.assistantCompactRuntime(context.Background(), rtID, false); err != nil {
		t.Fatalf("assistantCompactRuntime: %v", err)
	}
	if sent["text"] != "/compact "+instructions || sent["compact_only"] != true {
		t.Fatalf("unexpected maintenance command: text=%q, compact_only=%v", sent["text"], sent["compact_only"])
	}
}

func TestCompactRecoveryDoesNotFetchIntentionallyOmittedContext(t *testing.T) {
	n, asked := closeoutHookNode(t, func(string, json.RawMessage) (any, error) { return contextAnswer{Text: "PRIVATE_OWNER_STATE"}, nil })
	const id = "11111111-2222-3333-4444-555555555555"
	n.state.put(id, sessionState{Launcher: "claude", Cwd: "/example", CompactProfile: compaction.Discussion(), CompactInstructions: "discussion"})
	n.contextCompacted(id)
	block, commit := n.turnContext(id, contextAnswer{}) // guest/public delivery intentionally supplied no context
	commit()
	if block != "" || asked.Load() != 0 {
		t.Fatalf("omitted context fetched owner state: %q (%d asks)", block, asked.Load())
	}
	st, _ := n.state.get(id)
	if st.RecoveryPending == "" {
		t.Fatal("omitted context consumed a future authorized recovery")
	}
}

func TestCompactRecoveryRefreshesOnlyAPrefetchFromBeforeItsCheckpoint(t *testing.T) {
	n, asked := closeoutHookNode(t, func(method string, raw json.RawMessage) (any, error) {
		var p struct {
			RecoveryID string `json:"recovery_id"`
		}
		if method != "assistant.context" {
			return nil, &rpc.Error{Code: "unexpected", Message: method}
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		out := contextAnswer{Text: "snapshot", RecoveryID: p.RecoveryID}
		if p.RecoveryID != "" {
			out.Recovery = "recovered checkpoint"
		}
		return out, nil
	})
	const id = "11111111-2222-3333-4444-555555555555"
	n.state.put(id, sessionState{Launcher: "claude", Cwd: "/example"})
	prefetched := n.assistantContext(id)
	n.contextCompacted(id)
	block, commit := n.turnContext(id, prefetched)
	if !strings.Contains(block, "recovered checkpoint") || asked.Load() != 2 {
		t.Fatalf("prefetch not refreshed: %q (%d asks)", block, asked.Load())
	}
	commit()
	// A request already made for this checkpoint must not be fetched again after an empty/unsupported answer.
	n.contextCompacted(id)
	current := n.assistantContext(id)
	current.Recovery, current.RecoveryID = "", ""
	_, _ = n.turnContext(id, current)
	if asked.Load() != 3 {
		t.Fatalf("same-checkpoint answer retried immediately: %d asks", asked.Load())
	}
}
