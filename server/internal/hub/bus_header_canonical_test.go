package hub

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/startops"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// busHeaderTestStore backs a real connected assistant.Service in memory so
// end-to-end Hub -> Bus -> Manager HTTP tests can observe inbox senders,
// cardanswer attribution, interactive turns, and startops caller scoping.
type busHeaderTestStore struct {
	*settingsStore
	mu         sync.Mutex
	inboxItems [][]byte
	answerers  []db.CardAnswerer
	turns      map[string]db.AssistantTurn
	*startops.MemStore
	seenStartCallers map[proto.StartOpID]string
}

func newBusHeaderTestStore(inboxItems ...[]byte) *busHeaderTestStore {
	return &busHeaderTestStore{
		settingsStore:    &settingsStore{vals: map[string][]byte{}},
		inboxItems:       inboxItems,
		turns:            map[string]db.AssistantTurn{},
		MemStore:         startops.NewMemStore(nil, 0),
		seenStartCallers: map[proto.StartOpID]string{},
	}
}

func (s *busHeaderTestStore) PutInboxItem(context.Context, string, []byte, time.Time, *time.Time) error {
	return nil
}

func (s *busHeaderTestStore) InboxItems(_ context.Context, _ time.Time, each func(raw []byte) error) error {
	s.mu.Lock()
	items := slices.Clone(s.inboxItems)
	s.mu.Unlock()
	for _, raw := range items {
		if err := each(raw); err != nil {
			return err
		}
	}
	return nil
}

func (s *busHeaderTestStore) StoredInboxSources(context.Context) ([]string, error) { return nil, nil }
func (s *busHeaderTestStore) StoredInboxSourceLabels(context.Context) ([]db.InboxSourceLabel, error) {
	return nil, nil
}
func (s *busHeaderTestStore) DoneInboxItems(context.Context, db.InboxDoneQuery) ([]db.InboxRow, error) {
	return nil, nil
}
func (s *busHeaderTestStore) DoneInboxDays(context.Context, string, bool) ([]db.InboxDay, error) {
	return nil, nil
}
func (s *busHeaderTestStore) DoneInboxItemsByID(context.Context, []string) ([][]byte, error) {
	return nil, nil
}
func (s *busHeaderTestStore) PurgeInboxItems(context.Context, time.Time) (int64, error) {
	return 0, nil
}
func (s *busHeaderTestStore) DeleteInboxSource(context.Context, string, []string) ([]string, error) {
	return nil, nil
}

func (s *busHeaderTestStore) RecordInteractionAnswerer(_ context.Context, _ string, _ *time.Time, a db.CardAnswerer) error {
	s.mu.Lock()
	s.answerers = append(s.answerers, a)
	s.mu.Unlock()
	return nil
}

func (s *busHeaderTestStore) recordedAnswerers() []db.CardAnswerer {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.answerers)
}

func (s *busHeaderTestStore) EnqueueAssistantTurn(_ context.Context, turn db.AssistantTurn) (*db.AssistantTurn, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if existing, ok := s.turns[turn.ID]; ok {
		cp := existing
		return &cp, nil
	}
	if turn.State == "" {
		turn.State = "queued"
	}
	s.turns[turn.ID] = turn
	cp := turn
	return &cp, nil
}

func (s *busHeaderTestStore) AssistantTurn(_ context.Context, id string) (*db.AssistantTurn, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.turns[id]
	if !ok {
		return nil, nil
	}
	cp := t
	return &cp, nil
}

func (s *busHeaderTestStore) ClaimAssistantTurn(context.Context) (*db.AssistantTurn, error) {
	return nil, nil
}

func (s *busHeaderTestStore) SettleAssistantTurn(context.Context, db.AssistantTurn, string, json.RawMessage, time.Duration) error {
	return nil
}

func (s *busHeaderTestStore) RecoverAssistantTurns(context.Context, time.Time, time.Time) error {
	return nil
}

func (s *busHeaderTestStore) BeginAssistantStartOp(ctx context.Context, op db.AssistantStartOp) (*db.AssistantStartOp, bool, error) {
	stored, claimed, err := s.MemStore.BeginAssistantStartOp(ctx, op)
	if claimed {
		s.mu.Lock()
		s.seenStartCallers[op.OpID] = op.Caller
		s.mu.Unlock()
	}
	return stored, claimed, err
}

func (s *busHeaderTestStore) startOpCaller(opID proto.StartOpID) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.seenStartCallers[opID]
}

func seededLarkInboxItemJSON(t *testing.T, id string) []byte {
	t.Helper()
	now := time.Now().UTC()
	raw, err := json.Marshal(assistant.InboxItem{
		ID:        id,
		Source:    "lark",
		Kind:      assistant.KindGroup,
		Last:      "700999",
		UpdatedAt: now,
		Lark: &assistantwire.InboxLark{
			AccountID: 2,
			FeedID:    "700123456",
			ReplyTo:   "700999",
		},
		Suggestion: &assistant.InboxSuggestion{
			Version: 1,
			Kind:    assistant.SuggestReply,
			Text:    "Draft reply",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func registerSampleInboxPrepare(h *Hub) {
	fakeExtOf(h).onApp(assistantwire.AppInbox, assistantwire.InboxOutboundPrepare, func(json.RawMessage) (any, error) {
		return assistantwire.InboxOutboundPrepareResult{
			Options: []assistantwire.InboxOutboundOption{
				{
					Key:       "lark:acct:2:user",
					Connector: "lark",
					OptionKey: "acct:2",
					Label:     "Example User",
					Identity:  connectorwire.OutboundIdentityUser,
				},
			},
		}, nil
	})
}

func countOutboundBusMethod(h *Hub, method string) int64 {
	s := h.bus.stats
	s.mu.Lock()
	defer s.mu.Unlock()
	var total int64
	for k, row := range s.rows {
		if !k.inbound && k.kind == rpc.FrameRequest && k.name == method {
			total += row.count
		}
	}
	return total
}

func addForgedHeaders(h http.Header) {
	h["X-Persona-Device-Id"] = []string{"dev_forged_canon"}
	h["X-Persona-Device-ID"] = []string{"dev_forged_legacy"}
	h["x-persona-device-id"] = []string{"dev_forged_lower"}
	h["X-PERSONA-DEVICE-ID"] = []string{"dev_forged_upper"}
	h["x-persona-role"] = []string{roleFull}
	h["X-PERSONA-ROLE"] = []string{roleFull}
	h["x-persona-person"] = []string{"1"}
	h["x-persona-admin"] = []string{"1"}
	h["x-persona-extension"] = []string{"forged-ext"}
	h["x-persona-device-name"] = []string{"Forged Device"}
	h["x-persona-client"] = []string{"web/99"}
	h["X-Persona-CSRF"] = []string{"csrf-secret"}
	h["x-persona-csrf"] = []string{"csrf-secret-lower"}
	h[compat.HeaderName("X-Persona-CSRF")] = []string{"csrf-secret-legacy"}
}

type busHeaderHubStore struct {
	*pairStore
	ops *clientOpsStore
}

func (s *busHeaderHubStore) BeginClientOp(ctx context.Context, op db.ClientOp) (*db.ClientOp, bool, error) {
	return s.ops.BeginClientOp(ctx, op)
}

func (s *busHeaderHubStore) ClientOp(ctx context.Context, id string) (*db.ClientOp, error) {
	return s.ops.ClientOp(ctx, id)
}

func (s *busHeaderHubStore) FinishClientOp(ctx context.Context, id, state string, result json.RawMessage) error {
	return s.ops.FinishClientOp(ctx, id, state, result)
}

func (s *busHeaderHubStore) ForgetClientOp(_ context.Context, id string) error {
	s.ops.mu.Lock()
	delete(s.ops.ops, id)
	s.ops.mu.Unlock()
	return nil
}

// End-to-end regression over the real Hub -> JSON bus -> real assistant.Service
// serveHTTP path verifying canonical header propagation for buffered and
// streamed requests, fail-closed auth, cardanswer, quiet-messages, interactive
// turns, and startops caller isolation.
func TestBusHeaderCanonicalEndToEnd(t *testing.T) {
	h := newTestHub(t)
	tokStore := &busHeaderHubStore{
		pairStore: newPairStore(),
		ops:       &clientOpsStore{ops: map[string]db.ClientOp{}},
	}
	h.store = tokStore
	h.cfg.Token = "master-bus-header-tok"

	ctx := t.Context()
	future := time.Now().Add(time.Hour)
	for _, entry := range []struct {
		dt    db.DeviceToken
		token string
	}{
		{db.DeviceToken{ID: "dev_phone_1", Name: "Phone One", Kind: "phone", Role: roleFull}, "jd_phone_1"},
		{db.DeviceToken{ID: "dev_phone_2", Name: "Phone Two", Kind: "phone", Role: roleFull}, "jd_phone_2"},
		{db.DeviceToken{ID: "dev_watch_1", Name: "Watch One", Kind: "watch", Role: roleAnswer}, "jd_watch_1"},
		{db.DeviceToken{ID: "dev_ro_1", Name: "RO One", Kind: tokenKindReadOnly, Role: roleReadOnly, ExpiresAt: &future}, "jd_ro_1"},
		{db.DeviceToken{ID: "dev_scoped_1", Name: "Scoped One", Kind: "other", Role: roleScoped, Scopes: []string{"inbox.read", "inbox.write", "agents.read", "conversations.quiet_write"}}, "jd_scoped_1"},
	} {
		if err := tokStore.CreateDeviceToken(ctx, entry.dt, hashToken(entry.token)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tokStore.CreatePairToken(ctx, hashToken("jp_pair_bus_hdr"), future, ""); err != nil {
		t.Fatal(err)
	}
	f := fakeExtOf(h)
	extTok := f.issue("example-ext", "Example Ext", extension.HubScopes)
	f.mu.Lock()
	f.openAll = true
	f.mu.Unlock()

	registerSampleInboxPrepare(h)

	m := newMachine(h, MachineConfig{ID: "box", Name: "Box", Kind: "local"})
	m.online = true
	m.info.Home = "/home/example"
	h.machines, h.byID["box"] = []*Machine{m}, m

	logs := &syncBuffer{}
	h.logger = log.New(logs, "", 0)
	h.bus.stats = &busStats{logf: h.logf, timer: time.NewTimer(time.Hour)}
	t.Cleanup(func() { h.bus.stats.flush(true) })

	mgrStore := newBusHeaderTestStore(seededLarkInboxItemJSON(t, "lark:bus1"))
	if err := mgrStore.PutSetting(ctx, "assistant", assistant.Settings{MachineID: "box", Main: "conv-quiet"}); err != nil {
		t.Fatal(err)
	}
	connectAssistant(t, h, mgrStore)
	m.setSessions([]proto.Session{
		{
			MachineID: "box",
			SessionID: "conv-quiet",
			Title:     "Quiet Target",
			Cwd:       identity.AssistantDir(m.info.Home),
			Assistant: true,
			Status:    proto.StatusIdle,
			UpdatedAt: time.Now().UTC(),
		},
	})
	routes := h.routes()

	send := func(method, path, token, body string, forge bool, extra map[string]string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.RemoteAddr = "127.0.0.1:12345"
		req.Header = http.Header{"Authorization": {"Bearer " + token}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		if forge {
			addForgedHeaders(req.Header)
		}
		for k, v := range extra {
			req.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		routes.ServeHTTP(w, req)
		return w
	}

	untrusted := []struct {
		name  string
		token string
	}{
		{"master_token", h.cfg.Token},
		{"pairing_token", "jp_pair_bus_hdr"},
		{"answer_only_watch", "jd_watch_1"},
		{"readonly_token", "jd_ro_1"},
		{"scoped_token", "jd_scoped_1"},
		{"extension_token", extTok},
	}

	t.Run("inbox_senders_and_selected_sender_routes", func(t *testing.T) {
		w := send(http.MethodGet, "/api/v1/inbox/lark:bus1/senders", "jd_phone_1", "", true, nil)
		if w.Code != http.StatusOK {
			t.Fatalf("paired full device GET /senders = %d %s, want 200", w.Code, w.Body.String())
		}
		var out assistantwire.InboxSendersResponse
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode senders: %v (%s)", err, w.Body.String())
		}
		if out.DefaultSender != "lark:acct:2:user" || len(out.Options) != 1 || out.Options[0].Key != "lark:acct:2:user" {
			t.Fatalf("unexpected senders payload: %+v", out)
		}

		// POST /reply and POST /suggestion with selected_sender pass ownFullDevice for paired full devices.
		replyW := send(http.MethodPost, "/api/v1/inbox/lark:bus1/reply", "jd_phone_1", `{"text":"hello","selected_sender":"bad key"}`, true, nil)
		if replyW.Code != http.StatusBadRequest {
			t.Fatalf("paired full device POST /reply = %d %s, want 400 (past ownFullDevice)", replyW.Code, replyW.Body.String())
		}
		sugW := send(http.MethodPost, "/api/v1/inbox/lark:bus1/suggestion", "jd_phone_1", `{"version":1,"action":"confirm","selected_sender":"bad key"}`, true, nil)
		if sugW.Code != http.StatusBadRequest {
			t.Fatalf("paired full device POST /suggestion = %d %s, want 400 (past ownFullDevice)", sugW.Code, sugW.Body.String())
		}

		for _, tc := range untrusted {
			for _, route := range []struct{ method, path, body string }{
				{http.MethodGet, "/api/v1/inbox/lark:bus1/senders", ""},
				{http.MethodPost, "/api/v1/inbox/lark:bus1/reply", `{"text":"hello","selected_sender":"lark:acct:2:user"}`},
				{http.MethodPost, "/api/v1/inbox/lark:bus1/suggestion", `{"version":1,"action":"confirm","selected_sender":"lark:acct:2:user"}`},
			} {
				rw := send(route.method, route.path, tc.token, route.body, true, nil)
				if rw.Code != http.StatusForbidden {
					t.Fatalf("%s %s %s = %d %s, want 403", tc.name, route.method, route.path, rw.Code, rw.Body.String())
				}
			}
		}
	})

	t.Run("outbound_tone_adapt_buffered_and_streamed", func(t *testing.T) {
		const path = "/api/v1/assistant/outbound/adapt-tone"
		const sameIDBody = `{"text":"hello","from_identity":"bot","to_identity":"bot"}`

		// Buffered MethodHTTP: passes Hub + Manager ownFullDevice, reaches route validation (400 tone_adapt_invalid_request).
		w := send(http.MethodPost, path, "jd_phone_1", sameIDBody, true, nil)
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), assistantwire.CodeToneAdaptInvalidRequest) {
			t.Fatalf("buffered paired full device adapt-tone = %d %s, want 400 %s", w.Code, w.Body.String(), assistantwire.CodeToneAdaptInvalidRequest)
		}

		// Streamed MethodHTTPStreamed (>= bodyStreamMin): reaches Manager serveHTTP via streamedBody
		// and passes ownFullDevice before hitting the route's MaxBytesReader (400, never 403).
		if !h.managerCan(assistantwire.AssistantID, assistantwire.CapabilityHTTPBodyStream) {
			t.Fatal("connected assistant did not advertise http_body_stream")
		}
		beforeStreamed := countOutboundBusMethod(h, assistantwire.MethodHTTPStreamed)
		beforeInline := countOutboundBusMethod(h, assistantwire.MethodHTTP)
		large := `{"text":"` + strings.Repeat("a", bodyStreamMin) + `","from_identity":"bot","to_identity":"user"}`
		sw := send(http.MethodPost, path, "jd_phone_1", large, true, nil)
		if sw.Code != http.StatusBadRequest || !strings.Contains(sw.Body.String(), assistantwire.CodeToneAdaptInvalidRequest) {
			t.Fatalf("streamed paired full device adapt-tone = %d %s, want 400 %s", sw.Code, sw.Body.String(), assistantwire.CodeToneAdaptInvalidRequest)
		}
		if gotStreamed := countOutboundBusMethod(h, assistantwire.MethodHTTPStreamed); gotStreamed != beforeStreamed+1 {
			t.Fatalf("outbound %s count = %d, want %d", assistantwire.MethodHTTPStreamed, gotStreamed, beforeStreamed+1)
		}
		if gotInline := countOutboundBusMethod(h, assistantwire.MethodHTTP); gotInline != beforeInline {
			t.Fatalf("streamed request fell back to %s (count %d -> %d)", assistantwire.MethodHTTP, beforeInline, gotInline)
		}
		if strings.Contains(logs.String(), "turned down") {
			t.Fatalf("streamed upload was turned down:\n%s", logs.String())
		}
		eventually(t, 5*time.Second, "the relay let go", func() bool { return relaysLeft(h) == 0 })

		for _, tc := range untrusted {
			rw := send(http.MethodPost, path, tc.token, sameIDBody, true, nil)
			if rw.Code != http.StatusForbidden {
				t.Fatalf("%s adapt-tone = %d %s, want 403", tc.name, rw.Code, rw.Body.String())
			}
		}
	})

	t.Run("cardanswer_records_real_device_id", func(t *testing.T) {
		args := json.RawMessage(`{"why_owner":"visible_to_others","prior_decision":"none","new_context":"a new message","questions":[{"question":"Send?","recommend":"Yes","options":[{"label":"Yes"},{"label":"No"}]}]}`)
		done := make(chan proto.ToolResult, 1)
		go func() { done <- h.callAssistantTool(ctx, m, "conv-quiet", "ask_user", args) }()
		eventually(t, 10*time.Second, "pending interaction", func() bool { return len(h.pendingInteractions()) > 0 })
		ix := h.pendingInteractions()[0]

		rw := send(http.MethodPost, "/api/v1/interactions/"+ix.ID+"/resolve", "jd_phone_1", `{"answers":{"Send?":"Yes"}}`, true, nil)
		if rw.Code != http.StatusOK {
			t.Fatalf("resolve = %d %s, want 200", rw.Code, rw.Body.String())
		}
		res := <-done
		if res.IsError {
			t.Fatalf("tool result error: %+v", res)
		}
		eventually(t, 5*time.Second, "recorded card answerer", func() bool {
			return len(mgrStore.recordedAnswerers()) > 0
		})
		got := mgrStore.recordedAnswerers()[0]
		if got.Kind != db.AnsweredOnDevice || got.DeviceID != "dev_phone_1" || got.Device != "Phone One" || got.Role != roleFull || !got.Owner {
			t.Fatalf("recorded answerer = %+v, want AnsweredOnDevice dev_phone_1 Phone One full owner=true", got)
		}
	})

	t.Run("quiet_messages_per_device_rate_isolation", func(t *testing.T) {
		const path = "/api/v1/assistant/conversations/conv-quiet/quiet-messages"
		var limited bool
		for i := range 30 {
			body, _ := json.Marshal(map[string]string{
				"text":            "status update",
				"idempotency_key": "dev1-" + string(rune('a'+i/26)) + string(rune('a'+i%26)),
			})
			w := send(http.MethodPost, path, "jd_phone_1", string(body), true, nil)
			if w.Code == http.StatusTooManyRequests {
				limited = true
				break
			}
			if w.Code != http.StatusAccepted {
				t.Fatalf("dev_phone_1 quiet-message #%d = %d %s, want 202 or 429", i, w.Code, w.Body.String())
			}
		}
		if !limited {
			t.Fatal("dev_phone_1 never hit its per-device rate limit")
		}
		// Distinct paired device must use its own rate bucket ("api:dev_phone_2") and succeed.
		w2 := send(http.MethodPost, path, "jd_phone_2", `{"text":"from device two","idempotency_key":"dev2-first"}`, true, nil)
		if w2.Code != http.StatusAccepted {
			t.Fatalf("dev_phone_2 quiet-message = %d %s, want 202 (distinct device rate bucket)", w2.Code, w2.Body.String())
		}
	})

	t.Run("interactive_turn_and_startops_device_attribution", func(t *testing.T) {
		const turnID = "11111111-2222-4333-8444-555555555555"
		w := send(http.MethodPost, "/api/v1/assistant/conversations?defer_start="+turnID, "jd_phone_1", `{"prompt":"hello","machine_id":"box"}`, true, nil)
		if w.Code != http.StatusAccepted {
			t.Fatalf("defer_start = %d %s, want 202", w.Code, w.Body.String())
		}
		turn, err := mgrStore.AssistantTurn(ctx, turnID)
		if err != nil || turn == nil {
			t.Fatalf("stored turn = %+v, err=%v", turn, err)
		}
		if turn.DeviceID != "dev_phone_1" {
			t.Fatalf("turn.DeviceID = %q, want dev_phone_1", turn.DeviceID)
		}
		// Owner device reads the turn; another device is rejected with 404.
		if rw := send(http.MethodGet, "/api/v1/assistant/turns/"+turnID, "jd_phone_1", "", false, nil); rw.Code != http.StatusOK {
			t.Fatalf("owner GET turn = %d %s, want 200", rw.Code, rw.Body.String())
		}
		if rw := send(http.MethodGet, "/api/v1/assistant/turns/"+turnID, "jd_phone_2", "", false, nil); rw.Code != http.StatusNotFound {
			t.Fatalf("other device GET turn = %d %s, want 404", rw.Code, rw.Body.String())
		}

		// startops.CallerOf records "dev:dev_phone_1" on POST /api/v1/assistant/conversations with X-Persona-Op-Id.
		const opID = proto.StartOpID("22222222-2222-4333-8444-555555555555")
		ow := send(http.MethodPost, "/api/v1/assistant/conversations", "jd_phone_1", `{"prompt":"hi","machine_id":"box"}`, true, map[string]string{
			"X-Persona-Op-Id": string(opID),
		})
		if ow.Code == http.StatusInternalServerError {
			t.Fatalf("start with op_id = %d %s, unexpected 500", ow.Code, ow.Body.String())
		}
		if gotCaller := mgrStore.startOpCaller(opID); gotCaller != "dev:dev_phone_1" {
			t.Fatalf("start op caller = %q, want dev:dev_phone_1 (status=%d body=%s)", gotCaller, ow.Code, ow.Body.String())
		}
	})
}

// Verifies both directions of a rolling upgrade:
//  1. Old hub sending non-canonical "X-Persona-Device-ID" over MethodHTTP and
//     MethodHTTPStreamed -> new manager canonicalizes and recognizes the device.
//  2. New hub forwarding buffered and streamed requests -> emits only canonical
//     header keys (including "X-Persona-Device-Id") so an old manager reading
//     http.Header(p.Header).Get("X-Persona-Device-ID") works immediately.
func TestBusHeaderRollingUpgradeBidirectional(t *testing.T) {
	t.Run("old_hub_to_new_manager_buffered_and_streamed", func(t *testing.T) {
		h := newTestHub(t)
		logs := &syncBuffer{}
		h.logger = log.New(logs, "", 0)
		h.bus.stats = &busStats{logf: h.logf, timer: time.NewTimer(time.Hour)}
		t.Cleanup(func() { h.bus.stats.flush(true) })
		registerSampleInboxPrepare(h)
		mgrStore := newBusHeaderTestStore(seededLarkInboxItemJSON(t, "lark:legacy1"))
		connectAssistant(t, h, mgrStore)

		// Buffered MethodHTTP with legacy non-canonical hub spelling.
		var res assistantwire.HTTPResponse
		legacyReq := assistantwire.HTTPRequest{
			Method: http.MethodGet,
			Path:   "/api/v1/inbox/lark:legacy1/senders",
			Header: map[string][]string{
				"X-Persona-Device-ID": {"dev_legacy_hub"},
				"x-persona-role":      {roleFull},
				"accept-language":     {"en"},
			},
		}
		if err := h.callHTTP(t.Context(), assistantwire.AssistantID, legacyReq, &res); err != nil {
			t.Fatalf("legacy buffered callHTTP: %v", err)
		}
		if res.Status != http.StatusOK {
			t.Fatalf("legacy buffered GET /senders = %d %s, want 200", res.Status, res.Body)
		}
		var senders assistantwire.InboxSendersResponse
		if err := json.Unmarshal(res.Body, &senders); err != nil || senders.DefaultSender != "lark:acct:2:user" {
			t.Fatalf("legacy buffered senders = %+v err=%v", senders, err)
		}

		// Streamed MethodHTTPStreamed (>= bodyStreamMin) with legacy non-canonical hub spelling.
		beforeStreamed := countOutboundBusMethod(h, assistantwire.MethodHTTPStreamed)
		beforeInline := countOutboundBusMethod(h, assistantwire.MethodHTTP)
		var streamRes assistantwire.HTTPResponse
		legacyStreamReq := assistantwire.HTTPRequest{
			Method: http.MethodPost,
			Path:   "/api/v1/assistant/outbound/adapt-tone",
			Header: map[string][]string{
				"X-Persona-Device-ID": {"dev_legacy_hub"},
				"x-persona-role":      {roleFull},
				"content-type":        {"application/json"},
			},
			Body: []byte(`{"text":"` + strings.Repeat("b", bodyStreamMin) + `","from_identity":"bot","to_identity":"user"}`),
		}
		if err := h.callHTTP(t.Context(), assistantwire.AssistantID, legacyStreamReq, &streamRes); err != nil {
			t.Fatalf("legacy streamed callHTTP: %v", err)
		}
		if streamRes.Status != http.StatusBadRequest || !strings.Contains(string(streamRes.Body), assistantwire.CodeToneAdaptInvalidRequest) {
			t.Fatalf("legacy streamed adapt-tone = %d %s, want 400 %s", streamRes.Status, streamRes.Body, assistantwire.CodeToneAdaptInvalidRequest)
		}
		if gotStreamed := countOutboundBusMethod(h, assistantwire.MethodHTTPStreamed); gotStreamed != beforeStreamed+1 {
			t.Fatalf("legacy outbound %s count = %d, want %d", assistantwire.MethodHTTPStreamed, gotStreamed, beforeStreamed+1)
		}
		if gotInline := countOutboundBusMethod(h, assistantwire.MethodHTTP); gotInline != beforeInline {
			t.Fatalf("legacy streamed request fell back to %s (count %d -> %d)", assistantwire.MethodHTTP, beforeInline, gotInline)
		}
		if strings.Contains(logs.String(), "turned down") {
			t.Fatalf("legacy streamed upload was turned down:\n%s", logs.String())
		}
		eventually(t, 5*time.Second, "the relay let go", func() bool { return relaysLeft(h) == 0 })
	})

	t.Run("new_hub_wire_headers_canonical_for_old_manager", func(t *testing.T) {
		h, srv := bodyHub(t)
		const phoneToken = "jd_rolling_phone"
		h.store = &tokenStore{memStore: *newMemStore(), rows: map[string]db.DeviceToken{
			hashToken(phoneToken): {ID: "dev_rolling_1", Name: "Rolling Phone", Kind: "phone", Role: roleFull},
		}, rev: map[string]bool{}}
		m := &bodyManager{}
		connectBodyManager(t, h, srv, nil, true, m)

		routes := h.routes()
		for _, tc := range []struct {
			name   string
			body   []byte
			method string
		}{
			{"buffered", []byte(`{"small":true}`), assistantwire.MethodHTTP},
			{"streamed", append([]byte(`{"pad":"`), append(bytes.Repeat([]byte("z"), bodyStreamMin), []byte(`"}`)...)...), assistantwire.MethodHTTPStreamed},
		} {
			req := httptest.NewRequest(http.MethodPut, "/api/v1/recordings/"+tc.name, bytes.NewReader(tc.body))
			req.RemoteAddr = "127.0.0.1:12345"
			req.Header = http.Header{"Authorization": {"Bearer " + phoneToken}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}, "Cookie": {"session=secret"}, "Content-Type": {"application/json"}}
			addForgedHeaders(req.Header)
			req.Header["x-custom"] = []string{"lower"}
			req.Header["X-Custom"] = []string{"canon"}
			w := httptest.NewRecorder()
			routes.ServeHTTP(w, req)
			if w.Code != http.StatusOK {
				t.Fatalf("%s: status=%d body=%s", tc.name, w.Code, w.Body.String())
			}
		}

		how, got := m.requests()
		if !slices.Equal(how, []string{assistantwire.MethodHTTP, assistantwire.MethodHTTPStreamed}) {
			t.Fatalf("methods = %v, want [http.request http.request_streamed]", how)
		}
		for i, relayed := range got {
			for k := range relayed.Header {
				if http.CanonicalHeaderKey(k) != k {
					t.Fatalf("req[%d]: non-canonical key %q on wire (%v)", i, k, relayed.Header)
				}
			}
			if _, legacyPresent := relayed.Header["X-Persona-Device-ID"]; legacyPresent {
				t.Fatalf("req[%d]: legacy non-canonical X-Persona-Device-ID leaked on wire", i)
			}
			// Simulate an old manager doing raw cast r.Header = http.Header(p.Header) and
			// calling r.Header.Get("X-Persona-Device-ID").
			oldMgrHeader := http.Header(relayed.Header)
			if oldMgrHeader.Get("X-Persona-Device-ID") != "dev_rolling_1" {
				t.Fatalf("req[%d]: old manager Get(X-Persona-Device-ID) = %q, want dev_rolling_1", i, oldMgrHeader.Get("X-Persona-Device-ID"))
			}
			if oldMgrHeader.Get(assistantwire.RoleHeader) != roleFull ||
				oldMgrHeader.Get(assistantwire.DeviceNameHeader) != "Rolling Phone" ||
				oldMgrHeader.Get(assistantwire.PersonHeader) != "1" ||
				oldMgrHeader.Get(assistantwire.AdminHeader) != "" ||
				oldMgrHeader.Get(assistantwire.ExtensionHeader) != "" ||
				oldMgrHeader.Get("Authorization") != "" ||
				oldMgrHeader.Get("Cookie") != "" ||
				oldMgrHeader.Get("X-Persona-CSRF") != "" ||
				oldMgrHeader.Get(compat.HeaderName("X-Persona-CSRF")) != "" {
				t.Fatalf("req[%d]: unexpected metadata headers: %v", i, relayed.Header)
			}
			if !slices.Equal(oldMgrHeader.Values("X-Custom"), []string{"canon", "lower"}) {
				t.Fatalf("req[%d]: X-Custom = %v, want [canon lower]", i, oldMgrHeader.Values("X-Custom"))
			}
		}

		// forwardAdminHTTP sets X-Persona-Admin: 1 and strips X-Persona-CSRF (and legacy alias).
		adminReq := httptest.NewRequest(http.MethodPost, "/api/v1/admin/usage/refresh", strings.NewReader(`{}`))
		adminReq.Header.Set("Content-Type", "application/json")
		adminReq.Header.Set("X-Persona-CSRF", "admin-csrf-secret")
		adminReq.Header["x-persona-csrf"] = []string{"admin-csrf-lower"}
		adminReq.Header.Set(compat.HeaderName("X-Persona-CSRF"), "admin-csrf-legacy")
		adminReq.Header.Set("Cookie", "persona_admin=secret")
		aw := httptest.NewRecorder()
		h.forwardAdminHTTP(aw, adminReq, assistantwire.AssistantID)
		if aw.Code != http.StatusOK {
			t.Fatalf("forwardAdminHTTP status=%d body=%s", aw.Code, aw.Body.String())
		}
		_, gotAfterAdmin := m.requests()
		adminWire := http.Header(gotAfterAdmin[len(gotAfterAdmin)-1].Header)
		if adminWire.Get(assistantwire.AdminHeader) != "1" ||
			adminWire.Get("X-Persona-CSRF") != "" ||
			adminWire.Get(compat.HeaderName("X-Persona-CSRF")) != "" ||
			adminWire.Get("Cookie") != "" {
			t.Fatalf("forwardAdminHTTP leaked credentials or missed admin header: %v", adminWire)
		}
	})
}

func TestBusReplyHeaderCanonicalizationAndGzipDecode(t *testing.T) {
	h := newTestHub(t)
	mgr, _ := connectInboxManager(t, h)

	plain := []byte(`{"ok":true,"payload":"` + strings.Repeat("hello ", 100) + `"}`)
	var zipped bytes.Buffer
	gz := gzip.NewWriter(&zipped)
	if _, err := gz.Write(plain); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}

	mgr.mu.Lock()
	mgr.http = func(context.Context, assistantwire.HTTPRequest) (any, error) {
		return assistantwire.HTTPResponse{
			Status: http.StatusOK,
			Header: map[string][]string{
				"content-type":     {"application/json"},
				"content-encoding": {"gzip"},
				"content-length":   {"999"},
				"etag":             {`"v1"`},
				"connection":       {"keep-alive"},
				"x-trace":          {"lower"},
				"X-Trace":          {"canon"},
			},
			Body: zipped.Bytes(),
		}, nil
	}
	mgr.mu.Unlock()

	req := httptest.NewRequest(http.MethodGet, "/api/v1/assistant", nil)
	req.RemoteAddr = "127.0.0.1:12345"
	req.Header = http.Header{"Authorization": {"Bearer " + h.cfg.Token}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}, "Accept-Encoding": {"identity"}}
	w := httptest.NewRecorder()
	h.routes().ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d body = %s", w.Code, w.Body.String())
	}
	if !bytes.Equal(w.Body.Bytes(), plain) {
		t.Fatalf("decoded body mismatch: got %q", w.Body.String())
	}
	if w.Header().Get("Content-Encoding") != "" || w.Header().Get("Content-Length") != "" || w.Header().Get("Connection") != "" {
		t.Fatalf("stale or hop headers survived: %v", w.Header())
	}
	if w.Header().Get("ETag") != `W/"v1"` {
		t.Fatalf("ETag = %q, want W/\"v1\"", w.Header().Get("ETag"))
	}
	if !slices.Equal(w.Header().Values("X-Trace"), []string{"canon", "lower"}) {
		t.Fatalf("X-Trace = %v, want [canon lower]", w.Header().Values("X-Trace"))
	}
}
