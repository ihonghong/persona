package extmgr

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// larkSentManager is a manager with the ledger in memory and a computer "box" connected.
func larkSentManager(t *testing.T) (*Manager, *sentLedgerStore) {
	t.Helper()
	h := newTestManager(t)
	st := newSentLedgerStore()
	h.store = st
	box := newMachine(h, MachineConfig{ID: "box", Name: "box"})
	h.machines, h.byID["box"] = append(h.machines, box), box
	return h, st
}

func larkSentParams(t *testing.T, s proto.LarkSent, extra map[string]any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	if extra != nil {
		var m map[string]any
		_ = json.Unmarshal(raw, &m)
		for k, v := range extra {
			m[k] = v
		}
		if raw, err = json.Marshal(m); err != nil {
			t.Fatal(err)
		}
	}
	return raw
}

// A write a node's gate proxy told of is a row of connector lark: the call as the action, where it went, what it said,
// the computer and conversation it ran for and how the gate let it through, in the shapes the gated writes use.
func TestRecordNodeSentWritesARow(t *testing.T) {
	h, st := larkSentManager(t)
	ctx := context.Background()
	send := func(s proto.LarkSent) {
		t.Helper()
		if _, err := h.RecordNodeSent(ctx, "box", larkSentParams(t, s, nil)); err != nil {
			t.Fatalf("%+v: %v", s, err)
		}
	}

	send(proto.LarkSent{Command: "ex", Method: "post", Path: "/conversations/oc_1/messages", Text: "hello", SessionID: "conv1",
		LetThrough: proto.LarkLetThrough{Kind: proto.LarkThroughCard, InteractionID: "ix_9", AnsweredBy: proto.AnsweredByAssistant, EditedFrom: "original text"}})
	send(proto.LarkSent{Method: "POST", Path: "/messages/om_2/reactions",
		LetThrough: proto.LarkLetThrough{Kind: proto.LarkThroughAlways, EditedFrom: "must not leak"}})
	send(proto.LarkSent{Method: "POST", Path: "/conversations", Text: "hi",
		LetThrough: proto.LarkLetThrough{Kind: proto.LarkThroughRule, Rule: &proto.LarkRule{Method: "POST", Path: "/conversations", Body: map[string]any{"type": "p2p"}, Action: "allow"}}})
	send(proto.LarkSent{Method: "DELETE", Path: "/messages/om_3",
		LetThrough: proto.LarkLetThrough{Kind: proto.LarkThroughRule, Rule: &proto.LarkRule{Method: "*", Path: "**", Action: "allow"}}})
	send(proto.LarkSent{Method: "GET", Path: "/links/open",
		LetThrough: proto.LarkLetThrough{Kind: proto.LarkThroughCard, InteractionID: "ix_get"}})

	rows := st.all()
	if len(rows) != 5 {
		t.Fatalf("rows %+v", rows)
	}
	r := rows[0]
	if r.Connector != connector.Lark || r.Action != "POST /conversations/oc_1/messages" || r.Text != "hello" || r.Summary != r.Action || r.At.IsZero() {
		t.Fatalf("row %+v", r)
	}
	if target := objectOf(t, r.Target); target["method"] != "POST" || target["path"] != "/conversations/oc_1/messages" || target["conversation"] != "oc_1" || target["command"] != "ex" || len(target) != 4 {
		t.Fatalf("target %s", r.Target)
	}
	if origin := objectOf(t, r.Origin); origin["machine_id"] != "box" || origin["session_id"] != "conv1" || len(origin) != 2 {
		t.Fatalf("origin %s", r.Origin)
	}
	if through := objectOf(t, r.LetThrough); through["kind"] != "card" || through["interaction_id"] != "ix_9" || through["answered_by"] != "assistant" || through["edited_from"] != "original text" || len(through) != 4 {
		t.Fatalf("let through %s", r.LetThrough)
	}

	if target := objectOf(t, rows[1].Target); target["message"] != "om_2" || target["conversation"] != nil || len(target) != 3 {
		t.Fatalf("target %s", rows[1].Target)
	}
	if origin := objectOf(t, rows[1].Origin); origin["session_id"] != nil || len(origin) != 1 {
		t.Fatalf("a write the node knew no conversation of: origin %s", rows[1].Origin)
	}
	if through := objectOf(t, rows[1].LetThrough); through["kind"] != "conversation_always" || len(through) != 1 {
		t.Fatalf("let through %s", rows[1].LetThrough)
	}

	through := objectOf(t, rows[2].LetThrough)
	rule, _ := through["rule"].(map[string]any)
	if through["kind"] != "rule" || rule["connector"] != "lark" || rule["action"] != "POST /conversations" || rule["decision"] != "allow" ||
		objectOf(t, mustJSON(rule["match"]))["type"] != "p2p" || len(rule) != 4 {
		t.Fatalf("let through %s", rows[2].LetThrough)
	}
	if target := objectOf(t, rows[2].Target); len(target) != 2 { // a path with no ids and a call with no command name none
		t.Fatalf("target %s", rows[2].Target)
	}
	if rule, _ := objectOf(t, rows[3].LetThrough)["rule"].(map[string]any); rule["action"] != "*" || rule["match"] != nil {
		t.Fatalf("a rule for any call: %s", rows[3].LetThrough)
	}
	if rows[4].Action != "GET /links/open" {
		t.Fatalf("the side-effecting GET was not recorded: %+v", rows[4])
	}
}

// Only a computer of this manager's tells it of a send, and the computer is the connection's: whatever the params
// name as the machine, the origin, the connector or the action is not believed.
func TestRecordNodeSentTrustsTheConnectionOnly(t *testing.T) {
	h, st := larkSentManager(t)
	ctx := context.Background()
	s := proto.LarkSent{Method: "POST", Path: "/conversations/oc_1/messages", Text: "hi", LetThrough: proto.LarkLetThrough{Kind: proto.LarkThroughAlways}}

	for _, machine := range []string{"", "stranger"} {
		_, err := h.RecordNodeSent(ctx, machine, larkSentParams(t, s, nil))
		wantRPCCode(t, "machine "+machine, err, extension.CodePermissionDenied)
	}
	if rows := st.all(); len(rows) != 0 {
		t.Fatalf("rows from a computer nobody knows: %+v", rows)
	}

	forged := map[string]any{"machine_id": "stranger", "origin": map[string]any{"machine_id": "stranger", "extension": "x"},
		"connector": "github", "action": "other", "summary": "forged",
		"origin_kind": "main", "node_id": "stranger", "lang": "en", "voice_tier": "A", "pipeline_version": "spoof",
		"edit_reason": "tone"}
	if _, err := h.RecordNodeSent(ctx, "box", larkSentParams(t, s, forged)); err != nil {
		t.Fatal(err)
	}
	rows := st.all()
	if len(rows) != 1 || rows[0].Connector != "lark" || rows[0].Action != "POST /conversations/oc_1/messages" || rows[0].MessageRef != "" || rows[0].Summary != rows[0].Action {
		t.Fatalf("rows %+v", rows)
	}
	if rows[0].NodeID != wireids.MachineID("box") || rows[0].OriginKind != connectorwire.SentOriginAPI ||
		rows[0].Lang != proto.VoiceLintLangZh || rows[0].VoiceTier != "" ||
		rows[0].PipelineVersion != connectorwire.SentVoicePipelineVersion || rows[0].EditReason != "" {
		t.Fatalf("forged observability fields leaked: %+v", rows[0])
	}
	if origin := objectOf(t, rows[0].Origin); origin["machine_id"] != "box" || len(origin) != 1 {
		t.Fatalf("origin %s", rows[0].Origin)
	}
	if through := objectOf(t, rows[0].LetThrough); through["kind"] != "conversation_always" || len(through) != 1 {
		t.Fatalf("let through %s", rows[0].LetThrough)
	}
}

// A report that is not a write, or does not say how it got through, is refused and nothing is written; the text is cut
// to 4000 characters and cleaned like a gated write's; without a database there is no ledger.
func TestRecordNodeSentChecksWhatItIsTold(t *testing.T) {
	h, st := larkSentManager(t)
	ctx := context.Background()
	always := proto.LarkLetThrough{Kind: proto.LarkThroughAlways}
	for name, s := range map[string]proto.LarkSent{
		"a read":              {Method: "GET", Path: "/me", LetThrough: always},
		"no method":           {Path: "/me", LetThrough: always},
		"no path":             {Method: "POST", LetThrough: always},
		"a path past a host":  {Method: "POST", Path: "api.example.test/x", LetThrough: always},
		"no way through":      {Method: "POST", Path: "/x"},
		"an unknown way":      {Method: "POST", Path: "/x", LetThrough: proto.LarkLetThrough{Kind: "auto"}},
		"a rule left out":     {Method: "POST", Path: "/x", LetThrough: proto.LarkLetThrough{Kind: proto.LarkThroughRule}},
		"a rule that confirm": {Method: "POST", Path: "/x", LetThrough: proto.LarkLetThrough{Kind: proto.LarkThroughRule, Rule: &proto.LarkRule{Method: "*", Path: "**", Action: "confirm"}}},
	} {
		_, err := h.RecordNodeSent(ctx, "box", larkSentParams(t, s, nil))
		wantRPCCode(t, name, err, "invalid_params")
	}
	if _, err := h.RecordNodeSent(ctx, "box", json.RawMessage(`[1]`)); err == nil {
		t.Error("params that are no object were taken")
	}
	if rows := st.all(); len(rows) != 0 {
		t.Fatalf("rows %+v", rows)
	}

	long := strings.Repeat("好", connector.SentTextMost+50)
	if _, err := h.RecordNodeSent(ctx, "box", larkSentParams(t, proto.LarkSent{Method: "PUT", Path: "/docs/" + strings.Repeat("x", 500), Text: long + "\x00",
		SessionID: "conv\x00", LetThrough: always}, nil)); err != nil {
		t.Fatal(err)
	}
	r := st.all()[0]
	if r.Text != strings.Repeat("好", connector.SentTextMost) || len([]rune(r.Action)) > sentValueMost+10 || strings.Contains(string(r.Origin), `\u0000`) {
		t.Fatalf("row %q… %d characters of action, origin %s", r.Text[:6], len([]rune(r.Action)), r.Origin)
	}

	h.store = newKeepStore() // no ledger behind it
	_, err := h.RecordNodeSent(ctx, "box", larkSentParams(t, proto.LarkSent{Method: "POST", Path: "/x", LetThrough: always}, nil))
	wantRPCCode(t, "without a database", err, "no_database")
}

// The ids a path names are read the way REST paths say them, or not at all.
func TestGatePathIDs(t *testing.T) {
	for path, want := range map[string]map[string]string{
		"/conversations/oc_1/messages":         {"conversation": "oc_1"},
		"/conversations/oc_1/messages/om_2":    {"conversation": "oc_1", "message": "om_2"},
		"/messages/om_2/reactions":             {"message": "om_2"},
		"/conversations":                       {},
		"/conversations/":                      {},
		"/conversations//messages":             {},
		"/messages/om_1/forward/messages/om_2": {},
		"/search/page":                         {},
		"/conversations/*/read-position":       {},
	} {
		got := gatePathIDs(path)
		if len(got) != len(want) {
			t.Errorf("%s: %v, want %v", path, got, want)
			continue
		}
		for k, v := range want {
			if got[k] != v {
				t.Errorf("%s: %v, want %v", path, got, want)
			}
		}
	}
}

// The id the API's answer gave is the row's message_ref only for a route that creates one message in a conversation its
// path names (the text send and the attachments'): another write's answer may carry the id of a message that is not the
// one it wrote, and a wrong ref is worse than none. The id is the node's word as the API said it, trimmed, with no NUL,
// and none at all when it is over 200 characters (not cut: a cut id points at nothing); a report without one (an older
// node, or an answer that had none) is a row all the same.
func TestRecordNodeSentKeepsTheMessageRefOfACreationRoute(t *testing.T) {
	h, st := larkSentManager(t)
	ctx := context.Background()
	always := proto.LarkLetThrough{Kind: proto.LarkThroughAlways}
	for _, c := range []struct{ name, method, path, ref, want string }{
		{"a text send", "POST", "/conversations/oc_1/messages", "om_1", "om_1"},
		{"an id of the API's own form", "POST", "/conversations/oc_1/messages", "x:123/45", "x:123/45"},
		{"an image", "POST", "/conversations/oc_1/images", "om_2", "om_2"},
		{"a file", "POST", "/conversations/oc_1/files", "om_3", "om_3"},
		{"an attachment", "POST", "/conversations/oc_1/attachments", "om_4", "om_4"},
		{"trimmed and without NUL", "POST", "/conversations/oc_1/messages", " om_\x005 \n", "om_5"},
		{"exactly 200 characters", "POST", "/conversations/oc_1/messages", strings.Repeat("长", 200), strings.Repeat("长", 200)},
		{"over 200 characters is none, not cut", "POST", "/conversations/oc_1/messages", strings.Repeat("长", 201), ""},
		{"an answer with none", "POST", "/conversations/oc_1/messages", "", ""},
		{"a reply", "POST", "/messages/om_1/replies", "om_new", ""},
		{"a forward", "POST", "/messages/om_1/forward", "om_new", ""},
		{"a reaction", "POST", "/messages/om_1/reactions", "om_1", ""},
		{"a read position", "POST", "/conversations/oc_1/read-position", "om_77", ""},
		{"a conversation's settings", "POST", "/conversations/oc_1/settings", "om_77", ""},
		{"an edit", "PUT", "/conversations/oc_1/messages", "om_8", ""},
		{"no conversation", "POST", "/conversations//messages", "om_9", ""},
		{"a wildcard conversation", "POST", "/conversations/*/messages", "om_9", ""},
		{"a deeper path", "POST", "/conversations/oc_1/messages/om_1", "om_9", ""},
		{"a new conversation", "POST", "/conversations", "oc_new", ""},
		{"another collection's messages", "POST", "/threads/oc_1/messages", "om_9", ""},
		{"another collection's files", "POST", "/documents/d1/files", "om_9", ""},
	} {
		before := len(st.all())
		if _, err := h.RecordNodeSent(ctx, "box", larkSentParams(t, proto.LarkSent{Method: c.method, Path: c.path, Text: "hi", MessageRef: c.ref, LetThrough: always}, nil)); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		rows := st.all()
		if len(rows) != before+1 || rows[before].MessageRef != c.want || rows[before].Text != "hi" {
			t.Errorf("%s: %+v, want message_ref %q", c.name, rows[before:], c.want)
		}
	}
}

type nodeSentInteractionMemStore struct {
	*sentLedgerStore
	recs map[string]*db.InteractionRecord
}

func (s *nodeSentInteractionMemStore) InteractionRecord(_ context.Context, id string) (*db.InteractionRecord, error) {
	return s.recs[id], nil
}

func TestRecordNodeSentVoiceGateMetadata(t *testing.T) {
	h, baseStore := larkSentManager(t)
	cardRep := &proto.VoiceLintReport{
		Lang: proto.VoiceLintLangZh,
		HardBlocks: []proto.VoiceLintHardBlock{
			{Code: proto.VoiceLintHardBlockCodeUNPROMPTEDCOMMITMENT, Msg: "unprompted offer"},
		},
	}
	yes := true
	st := &nodeSentInteractionMemStore{
		sentLedgerStore: baseStore,
		recs: map[string]*db.InteractionRecord{
			"ix_store": {
				Interaction: proto.Interaction{
					ID: "ix_store", MachineID: "box", SessionID: "s_store",
					EditableText: "Deploying the release update now.", LintReport: cardRep,
				},
				Resolution: &proto.Resolution{
					Allow: &yes, EditedText: "Deploying the release update now.", EditReason: proto.VoiceLintEditReasonTone,
				},
			},
			"ix_n1_edited": {
				Interaction: proto.Interaction{
					ID: "ix_n1_edited", MachineID: "box", SessionID: "s_store",
					EditableText: "Original draft line 1\r\nline 2", LintReport: cardRep,
				},
				Resolution: &proto.Resolution{
					Allow: &yes, EditedText: "Shortened draft", EditReason: proto.VoiceLintEditReasonTone,
				},
			},
			"ix_crlf_only": {
				Interaction: proto.Interaction{
					ID: "ix_crlf_only", MachineID: "box", SessionID: "s_store",
					EditableText: "Line 1\r\nLine 2",
				},
				Resolution: &proto.Resolution{
					Allow: &yes, EditedText: "Line 1\nLine 2", EditReason: proto.VoiceLintEditReasonTone,
				},
			},
			"ix_other_machine": {
				Interaction: proto.Interaction{
					ID: "ix_other_machine", MachineID: "other-box", SessionID: "s_store", LintReport: cardRep,
				},
			},
		},
	}
	h.store = st

	// 1. Manager-attested NodeSentContext (origin_kind + card lint_hits + attested edit_reason) persists edit_reason;
	// node-supplied edit_reason cannot override manager-attested reason.
	ctxMain := connectorwire.WithNodeSentContext(context.Background(), connectorwire.NodeSentContext{
		OriginKind:    connectorwire.SentOriginMain,
		LintHits:      cardRep,
		EditReason:    proto.VoiceLintEditReasonOverstepped,
		HasCardRecord: true,
	})
	if _, err := h.RecordNodeSent(ctxMain, "box", larkSentParams(t, proto.LarkSent{
		Command: "ex", Method: "POST", Path: "/conversations/oc_1/messages",
		Text: "收到，我看下", SessionID: "s_main", // i18n-ignore: Chinese text test fixture
		LetThrough: proto.LarkLetThrough{
			Kind: proto.LarkThroughCard, InteractionID: "ix_1",
			EditedFrom: "要不我先帮你改一下文档",                      // i18n-ignore: Chinese text test fixture
			EditReason: proto.VoiceLintEditReasonFactError, // spoofed: manager attested overstepped wins
		},
	}, nil)); err != nil {
		t.Fatal(err)
	}

	// 2. Store InteractionRecord fallback: unedited card ignores forged EditReason.
	if _, err := h.RecordNodeSent(context.Background(), "box", larkSentParams(t, proto.LarkSent{
		Command: "ex", Method: "POST", Path: "/conversations/oc_1/messages",
		Text: "Deploying the release update now.", SessionID: "s_store",
		LetThrough: proto.LarkLetThrough{
			Kind: proto.LarkThroughCard, InteractionID: "ix_store",
			EditedFrom: "Deploying the release update now.", // identical to Text -> unedited
			EditReason: proto.VoiceLintEditReasonTone,
		},
	}, nil)); err != nil {
		t.Fatal(err)
	}

	// 3. Cross-machine InteractionID never leaks another machine's LintReport; non-text route leaves PipelineVersion and Lang empty.
	if _, err := h.RecordNodeSent(context.Background(), "box", larkSentParams(t, proto.LarkSent{
		Command: "ex", Method: "POST", Path: "/messages/om_2/reactions",
		SessionID: "s_store",
		LetThrough: proto.LarkLetThrough{
			Kind: proto.LarkThroughCard, InteractionID: "ix_other_machine",
		},
	}, nil)); err != nil {
		t.Fatal(err)
	}

	// 4. Uncarded message write (LarkThroughAlways) falls back to deterministic voicelint for LintHits and ignores EditReason.
	ctxInbox := connectorwire.WithNodeSentContext(context.Background(), connectorwire.NodeSentContext{
		OriginKind: connectorwire.SentOriginInboxAgent,
	})
	if _, err := h.RecordNodeSent(ctxInbox, "box", larkSentParams(t, proto.LarkSent{
		Command: "ex", Method: "POST", Path: "/conversations/oc_1/messages",
		Text: "要不我先帮你改一下文档", SessionID: "s_inbox", // i18n-ignore: Chinese unprompted commitment fixture
		LetThrough: proto.LarkLetThrough{
			Kind: proto.LarkThroughAlways, EditedFrom: "old", EditReason: proto.VoiceLintEditReasonTone,
		},
	}, nil)); err != nil {
		t.Fatal(err)
	}

	// 5. N-1 node omitting LetThrough.EditReason still persists manager-attested Resolution.EditReason when genuinely edited.
	if _, err := h.RecordNodeSent(context.Background(), "box", larkSentParams(t, proto.LarkSent{
		Command: "ex", Method: "POST", Path: "/conversations/oc_1/messages",
		Text: "Shortened draft", SessionID: "s_store",
		LetThrough: proto.LarkLetThrough{
			Kind: proto.LarkThroughCard, InteractionID: "ix_n1_edited",
			EditedFrom: "Original draft line 1\r\nline 2",
		},
	}, nil)); err != nil {
		t.Fatal(err)
	}

	// 6. Spoofed nonexistent InteractionID cannot inject EditReason.
	if _, err := h.RecordNodeSent(context.Background(), "box", larkSentParams(t, proto.LarkSent{
		Command: "ex", Method: "POST", Path: "/conversations/oc_1/messages",
		Text: "Sent message text here", SessionID: "s_store",
		LetThrough: proto.LarkLetThrough{
			Kind: proto.LarkThroughCard, InteractionID: "ix_nonexistent",
			EditedFrom: "Different original draft",
			EditReason: proto.VoiceLintEditReasonOverstepped,
		},
	}, nil)); err != nil {
		t.Fatal(err)
	}

	// 7. CRLF-only diff in manager Resolution or node EditedFrom does not persist EditReason;
	// and edited card where node sends EditedFrom == Text (with CRLF) also drops EditReason.
	if _, err := h.RecordNodeSent(context.Background(), "box", larkSentParams(t, proto.LarkSent{
		Command: "ex", Method: "POST", Path: "/conversations/oc_1/messages",
		Text: "Line 1\nLine 2", SessionID: "s_store",
		LetThrough: proto.LarkLetThrough{
			Kind: proto.LarkThroughCard, InteractionID: "ix_crlf_only",
			EditedFrom: "Line 1\r\nLine 2",
			EditReason: proto.VoiceLintEditReasonTone,
		},
	}, nil)); err != nil {
		t.Fatal(err)
	}
	if _, err := h.RecordNodeSent(ctxMain, "box", larkSentParams(t, proto.LarkSent{
		Command: "ex", Method: "POST", Path: "/conversations/oc_1/messages",
		Text: "Same\nText", SessionID: "s_main",
		LetThrough: proto.LarkLetThrough{
			Kind: proto.LarkThroughCard, InteractionID: "ix_1",
			EditedFrom: "Same\r\nText",
		},
	}, nil)); err != nil {
		t.Fatal(err)
	}

	// 8. Non-text delete route leaves PipelineVersion empty.
	if _, err := h.RecordNodeSent(context.Background(), "box", larkSentParams(t, proto.LarkSent{
		Command: "ex", Method: "DELETE", Path: "/messages/om_3",
		SessionID:  "s_store",
		LetThrough: proto.LarkLetThrough{Kind: proto.LarkThroughAlways},
	}, nil)); err != nil {
		t.Fatal(err)
	}

	rows := baseStore.all()
	if len(rows) != 9 {
		t.Fatalf("got %d rows, want 9", len(rows))
	}
	if r := rows[0]; r.NodeID != wireids.MachineID("box") || r.OriginKind != connectorwire.SentOriginMain ||
		r.Lang != proto.VoiceLintLangZh || r.PipelineVersion != connectorwire.SentVoicePipelineVersion ||
		r.EditReason != proto.VoiceLintEditReasonOverstepped || r.LintHits == nil || len(r.LintHits.HardBlocks) != 1 {
		t.Fatalf("row 0 = %+v", r)
	}
	if r := rows[1]; r.OriginKind != connectorwire.SentOriginAPI || r.Lang != proto.VoiceLintLangEn ||
		r.PipelineVersion != connectorwire.SentVoicePipelineVersion ||
		r.EditReason != "" || r.LintHits == nil || len(r.LintHits.HardBlocks) != 1 {
		t.Fatalf("row 1 = %+v", r)
	}
	if r := rows[2]; r.Lang != "" || r.PipelineVersion != "" || r.LintHits != nil || r.EditReason != "" {
		t.Fatalf("row 2 (reaction route) = %+v", r)
	}
	if r := rows[3]; r.OriginKind != connectorwire.SentOriginInboxAgent || r.Lang != proto.VoiceLintLangZh ||
		r.PipelineVersion != connectorwire.SentVoicePipelineVersion ||
		r.EditReason != "" || r.LintHits == nil || len(r.LintHits.HardBlocks) == 0 ||
		r.LintHits.HardBlocks[0].Code != proto.VoiceLintHardBlockCodeUNPROMPTEDCOMMITMENT {
		t.Fatalf("row 3 = %+v (lint_hits=%+v)", r, r.LintHits)
	}
	if r := rows[4]; r.EditReason != proto.VoiceLintEditReasonTone || r.PipelineVersion != connectorwire.SentVoicePipelineVersion || r.LintHits == nil {
		t.Fatalf("row 4 (N-1 node attested EditReason) = %+v", r)
	}
	if r := rows[5]; r.EditReason != "" || r.PipelineVersion != connectorwire.SentVoicePipelineVersion {
		t.Fatalf("row 5 (spoofed nonexistent card) = %+v", r)
	}
	if r := rows[6]; r.EditReason != "" {
		t.Fatalf("row 6 (CRLF-only resolution edit) = %+v", r)
	}
	if r := rows[7]; r.EditReason != "" {
		t.Fatalf("row 7 (CRLF-only EditedFrom == Text) = %+v", r)
	}
	if r := rows[8]; r.PipelineVersion != "" || r.LintHits != nil || r.EditReason != "" {
		t.Fatalf("row 8 (DELETE non-text route) = %+v", r)
	}
}

func TestRecordNodeSentSkipVoiceLint(t *testing.T) {
	h, st := larkSentManager(t)
	params := larkSentParams(t, proto.LarkSent{
		Command:    "ex",
		Method:     "POST",
		Path:       "/conversations/oc_1/messages",
		Text:       "要不我直接帮你把配置改掉", // i18n-ignore: Chinese unprompted-commitment fixture
		SessionID:  "s_main",
		LetThrough: proto.LarkLetThrough{Kind: proto.LarkThroughAlways},
	}, nil)

	// Gate mode "off": SkipVoiceLint=true skips fallback voicelint on cardless node sends.
	ctxOff := connectorwire.WithNodeSentContext(context.Background(), connectorwire.NodeSentContext{
		OriginKind:    connectorwire.SentOriginMain,
		SkipVoiceLint: true,
	})
	if _, err := h.RecordNodeSent(ctxOff, "box", params); err != nil {
		t.Fatal(err)
	}
	// Gate mode "advisory"/"strict": SkipVoiceLint=false still records raw LintHits on cardless sends.
	ctxOn := connectorwire.WithNodeSentContext(context.Background(), connectorwire.NodeSentContext{
		OriginKind:    connectorwire.SentOriginMain,
		SkipVoiceLint: false,
	})
	if _, err := h.RecordNodeSent(ctxOn, "box", params); err != nil {
		t.Fatal(err)
	}
	rows := st.all()
	if len(rows) != 2 {
		t.Fatalf("got %d rows, want 2", len(rows))
	}
	if rows[0].LintHits != nil {
		t.Fatalf("off mode cardless send must skip voicelint, got lint_hits=%+v", rows[0].LintHits)
	}
	if rows[1].LintHits == nil || len(rows[1].LintHits.HardBlocks) == 0 ||
		rows[1].LintHits.HardBlocks[0].Code != proto.VoiceLintHardBlockCodeUNPROMPTEDCOMMITMENT {
		t.Fatalf("enabled mode cardless send missing raw UNPROMPTED_COMMITMENT lint_hits: %+v", rows[1].LintHits)
	}
}

func TestSentLedgerRecordsEntityObservationsIndependentlyOfVoiceGate(t *testing.T) {
	// 1. Node send with SkipVoiceLint=true (gate "off"): still records anonymous Observations for bare IDs,
	// while keeping HardBlocks/SoftHints empty and clean sends nil.
	h, st := larkSentManager(t)
	ctxOff := connectorwire.WithNodeSentContext(context.Background(), connectorwire.NodeSentContext{
		OriginKind:    connectorwire.SentOriginMain,
		SkipVoiceLint: true,
	})
	if _, err := h.RecordNodeSent(ctxOff, "box", larkSentParams(t, proto.LarkSent{
		Command:    "ex",
		Method:     "POST",
		Path:       "/conversations/ch_1/messages",
		Text:       "任务 305132802 已合入 !258", // i18n-ignore: Chinese test fixture
		SessionID:  "s_main",
		LetThrough: proto.LarkLetThrough{Kind: proto.LarkThroughAlways},
	}, nil)); err != nil {
		t.Fatal(err)
	}
	if _, err := h.RecordNodeSent(ctxOff, "box", larkSentParams(t, proto.LarkSent{
		Command:    "ex",
		Method:     "POST",
		Path:       "/conversations/ch_1/messages",
		Text:       "收到，已处理", // i18n-ignore: Chinese test fixture
		SessionID:  "s_main",
		LetThrough: proto.LarkLetThrough{Kind: proto.LarkThroughAlways},
	}, nil)); err != nil {
		t.Fatal(err)
	}
	rows := st.all()
	if len(rows) != 2 {
		t.Fatalf("got %d rows, want 2", len(rows))
	}
	if rows[0].LintHits == nil || len(rows[0].LintHits.HardBlocks) != 0 || len(rows[0].LintHits.SoftHints) != 0 ||
		len(rows[0].LintHits.Observations) != 2 ||
		rows[0].LintHits.Observations[0].Code != proto.VoiceLintObservationCodeBARELABELEDENTITYID ||
		rows[0].LintHits.Observations[1].Code != proto.VoiceLintObservationCodeBAREMRREF {
		t.Fatalf("off-mode node send observations = %+v", rows[0].LintHits)
	}
	if rows[1].LintHits != nil {
		t.Fatalf("clean node send must keep LintHits nil, got %+v", rows[1].LintHits)
	}

	// 2. Connector sentRow: GitHub comments exempt autolinked # and owner/repo# refs,
	// still observe GitLab !258 refs, and mail_send records bare IDs.
	ghAuto := sentRow(connector.Sent{
		Connector: "github",
		Action:    "github_comment",
		Text:      "Follow-up to org-name/repo.name#120853343 and issue #120853344 looks good.",
		Through:   connector.LetThrough{Kind: connector.ThroughRule},
	}, nil)
	if ghAuto.LintHits != nil {
		t.Fatalf("github_comment autolinked # refs should keep LintHits nil, got %+v", ghAuto.LintHits)
	}
	ghBang := sentRow(connector.Sent{
		Connector: "github",
		Action:    "github_comment",
		Text:      "Follow-up to !258 looks good.",
		Through:   connector.LetThrough{Kind: connector.ThroughRule},
	}, nil)
	if ghBang.LintHits == nil || len(ghBang.LintHits.Observations) != 1 ||
		ghBang.LintHits.Observations[0].Code != proto.VoiceLintObservationCodeBAREMRREF {
		t.Fatalf("github_comment must still observe !258 as BARE_MR_REF, got %+v", ghBang.LintHits)
	}
	ghBare := sentRow(connector.Sent{
		Connector: "github",
		Action:    "github_comment",
		Text:      "Tracked in task 305132802.",
		Through:   connector.LetThrough{Kind: connector.ThroughRule},
	}, nil)
	if ghBare.LintHits == nil || len(ghBare.LintHits.Observations) != 1 ||
		ghBare.LintHits.Observations[0].Code != proto.VoiceLintObservationCodeBARELABELEDENTITYID {
		t.Fatalf("github_comment bare task ID observations = %+v", ghBare.LintHits)
	}
	mailRow := sentRow(connector.Sent{
		Connector: "mail",
		Action:    "mail_send",
		Text:      "Please approve deploy 15528421.",
		Through:   connector.LetThrough{Kind: connector.ThroughRule},
	}, nil)
	if mailRow.LintHits == nil || len(mailRow.LintHits.Observations) != 1 ||
		mailRow.LintHits.Observations[0].Code != proto.VoiceLintObservationCodeBARELABELEDENTITYID {
		t.Fatalf("mail_send bare deploy ID observations = %+v", mailRow.LintHits)
	}

	// 3. writeSentRow (sent_authored.go): model drafts record observations; owner-authored and bot sends stay nil;
	// github connector autolinks # refs while flagging !258.
	stAuth := newSentLedgerStore()
	h.store = stAuth
	h.writeSentRow(context.Background(), db.SentAsUser{
		Connector: "examplechat",
		Action:    sentMessageAction,
		Text:      "Cluster 501410382 recovered.",
		Authored:  proto.SentAuthoredModel,
	}, "inbox draft test")
	h.writeSentRow(context.Background(), db.SentAsUser{
		Connector: "examplechat",
		Action:    sentMessageAction,
		Text:      "All green now.",
		Authored:  proto.SentAuthoredModel,
	}, "inbox clean test")
	h.writeSentRow(context.Background(), db.SentAsUser{
		Connector: "examplechat",
		Action:    sentMessageAction,
		Text:      "Cluster 501410382 owner typed.",
		Authored:  proto.SentAuthoredOwner,
	}, "inbox owner test")
	h.writeSentRow(context.Background(), db.SentAsUser{
		Connector: "larkcli",
		Action:    sentMessageAction,
		Target:    json.RawMessage(`{"chat":"ch_1","identity":"bot"}`),
		Text:      "Cluster 501410382 bot message.",
		Authored:  proto.SentAuthoredModel,
	}, "inbox bot test")
	h.writeSentRow(context.Background(), db.SentAsUser{
		Connector: "github",
		Action:    sentMessageAction,
		Text:      "Linked org/repo#120853343.",
		Authored:  proto.SentAuthoredModel,
	}, "inbox github autolink test")
	authRows := stAuth.all()
	if len(authRows) != 5 {
		t.Fatalf("got %d authored rows, want 5", len(authRows))
	}
	if authRows[0].LintHits == nil || len(authRows[0].LintHits.Observations) != 1 ||
		authRows[0].LintHits.Observations[0].Code != proto.VoiceLintObservationCodeBARELABELEDENTITYID {
		t.Fatalf("writeSentRow observations = %+v", authRows[0].LintHits)
	}
	if authRows[1].LintHits != nil {
		t.Fatalf("writeSentRow clean text must keep LintHits nil, got %+v", authRows[1].LintHits)
	}
	if authRows[2].LintHits != nil {
		t.Fatalf("writeSentRow owner-authored send must keep LintHits nil, got %+v", authRows[2].LintHits)
	}
	if authRows[3].LintHits != nil {
		t.Fatalf("writeSentRow bot-identity send must keep LintHits nil, got %+v", authRows[3].LintHits)
	}
	if authRows[4].LintHits != nil {
		t.Fatalf("writeSentRow github cross-repo # autolink must keep LintHits nil, got %+v", authRows[4].LintHits)
	}

	// 4. extensionSentRecord: owner-authored and bot-identity sends stay nil; model user sends record observations.
	hExt := newTestManager(t)
	stExt := newSentLedgerStore()
	hExt.store = stExt
	spec := sentExtensionSpec(t, hExt, "example-obs", `[{"id":"obschat","name":"Obs Chat","capabilities":["status"],"sends_as_user":true}]`)
	for _, params := range []string{
		`{"contribution":"obschat","target":{"chat":"ch_1","identity":"user"},"text":"Cluster 501410382 recovered.","authored":"model"}`,
		`{"contribution":"obschat","target":{"chat":"ch_1","identity":"user"},"text":"Cluster 501410382 owner typed.","authored":"owner"}`,
		`{"contribution":"obschat","target":{"chat":"ch_1","identity":"bot"},"text":"Cluster 501410382 bot sent.","authored":"model"}`,
	} {
		if err := sentRecord(spec, params); err != nil {
			t.Fatal(err)
		}
	}
	extRows := stExt.all()
	if len(extRows) != 3 {
		t.Fatalf("got %d ext rows, want 3", len(extRows))
	}
	if extRows[0].LintHits == nil || len(extRows[0].LintHits.Observations) != 1 ||
		extRows[0].LintHits.Observations[0].Code != proto.VoiceLintObservationCodeBARELABELEDENTITYID {
		t.Fatalf("extensionSentRecord model user send observations = %+v", extRows[0].LintHits)
	}
	if extRows[1].LintHits != nil {
		t.Fatalf("extensionSentRecord owner send must keep LintHits nil, got %+v", extRows[1].LintHits)
	}
	if extRows[2].LintHits != nil {
		t.Fatalf("extensionSentRecord bot send must keep LintHits nil, got %+v", extRows[2].LintHits)
	}
}

func TestBatchLedgerRequiresApprovedCardInSameConversation(t *testing.T) {
	h, st := larkSentManager(t)
	yes := true
	rec := &db.InteractionRecord{Interaction: proto.Interaction{ID: "card", MachineID: "box", SessionID: "s", OwnerProposal: true, ToolName: "propose_external_actions"}, Resolution: &proto.Resolution{Allow: &yes}}
	h.store = &nodeSentInteractionMemStore{sentLedgerStore: st, recs: map[string]*db.InteractionRecord{"card": rec}}
	msg := proto.LarkSent{Method: "POST", Path: "/messages/M/replies", SessionID: "s", Text: "reply", LetThrough: proto.LarkLetThrough{Kind: proto.LarkThroughCard, InteractionID: "card", BatchItem: 2}}
	record := func() error { _, err := h.RecordNodeSent(t.Context(), "box", larkSentParams(t, msg, nil)); return err }
	if err := record(); err != nil {
		t.Fatal(err)
	}
	if through := objectOf(t, st.all()[0].LetThrough); through["interaction_id"] != "card" || through["batch_item"] != float64(2) {
		t.Fatal(through)
	}
	for _, session := range []string{"", "other"} {
		msg.SessionID = session
		if record() == nil {
			t.Fatal("accepted mismatched session")
		}
	}
	msg.SessionID = "s"
	rec.Interaction.MachineID = "elsewhere"
	if record() == nil {
		t.Fatal("accepted mismatched machine")
	}
	rec.Interaction.MachineID = "box"
	yes = false
	if record() == nil || len(st.all()) != 1 {
		t.Fatal("accepted denied card")
	}
}
