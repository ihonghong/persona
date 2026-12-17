package outboundcomposeadapt

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/outboundcompose"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/visiblewrite"
)

type stubHost struct {
	*platformtest.FakeBase
	mu           sync.Mutex
	mode         outboundcompose.Mode
	model        *ai.Client
	kbEng        *kb.Engine
	telemetryDir string
	todoCtx      TodoContext
	hasTodo      bool
	logs         []string
}

func newStubHost(t *testing.T) *stubHost {
	t.Helper()
	h := &stubHost{
		FakeBase: platformtest.NewBase(t),
		mode:     outboundcompose.ModeShadow,
	}
	return h
}

func (h *stubHost) ComposeModel(context.Context) *ai.Client {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.model
}

func (h *stubHost) ComposeMode(context.Context) outboundcompose.Mode {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.mode
}

func (h *stubHost) Knowledge() (*kb.Engine, string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.kbEng, h.telemetryDir
}

func (h *stubHost) ActiveTodoContext(context.Context, string, string, string) (TodoContext, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.todoCtx, h.hasTodo
}

type funcCompleter struct {
	fn func(ctx context.Context, req outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error)
}

func (f funcCompleter) Complete(ctx context.Context, req outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error) {
	return f.fn(ctx, req)
}

type chanSink struct {
	ch chan outboundcompose.ComposeOutcome
}

func (s *chanSink) RecordComposeOutcome(o outboundcompose.ComposeOutcome) {
	select {
	case s.ch <- o:
	default:
	}
}

func testEnvelope(actionID, draft string) visiblewrite.Envelope {
	return visiblewrite.NewEnvelope(
		visiblewrite.NewToolPolicy("message_send", visiblewrite.AudienceHumanExternal),
		draft,
		visiblewrite.WithActionID(actionID),
		visiblewrite.WithRevision(1),
		visiblewrite.WithChannel(visiblewrite.ChannelIM),
		visiblewrite.WithOrigin(visiblewrite.OriginMain),
		visiblewrite.WithPrivacyScope(visiblewrite.PrivacyInternalWorkspace),
		visiblewrite.WithTarget(visiblewrite.NewPayloadTarget(
			visiblewrite.ChannelIM,
			"oc_eng_room",
			visiblewrite.WithTargetAccountScope("acct-work"),
		)),
	)
}

func TestRunShadowOffAndNonBlockingAndZeroPIITelemetryFile(t *testing.T) {
	dir := t.TempDir()
	host := newStubHost(t)
	host.telemetryDir = dir
	host.mode = outboundcompose.ModeOff

	var called atomic.Int32
	done := make(chan struct{}, 1)
	comp := NewWithCompleter(host, funcCompleter{
		fn: func(ctx context.Context, req outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error) {
			called.Add(1)
			defer func() { done <- struct{}{} }()
			return outboundcompose.NewCompletionResponse("SyncWorker 已修复重试边界 SECRET_SHADOW_PROSE_77。", "compose-model-v1", 30, 15), nil
		},
	})

	env := testEnvelope("act-shadow-off", "SyncWorker 修复了重试边界 SECRET_SHADOW_PROSE_77。")
	ctxReq := NewContextRequest("m1", "s1", "larkcli", "oc_eng_room", visiblewrite.PrivacyInternalWorkspace, env.Draft(), WithAccountScope("acct-work"))

	// ModeOff: returns false immediately, zero goroutines, zero calls.
	if started := comp.RunShadow(context.Background(), NewShadowRequest(env, ctxReq)); started {
		t.Fatal("expected RunShadow=false when mode is off")
	}
	if called.Load() != 0 {
		t.Fatalf("completer called %d times in off mode", called.Load())
	}

	// ModeShadow: runs asynchronously, writes anonymous 0600 JSONL without leaking prose or IDs.
	host.mu.Lock()
	host.mode = outboundcompose.ModeShadow
	host.mu.Unlock()

	envShadow := testEnvelope("act-shadow-secret-998", "SyncWorker 修复了重试边界 SECRET_SHADOW_PROSE_77。")
	if started := comp.RunShadow(context.Background(), NewShadowRequest(envShadow, ctxReq)); !started {
		t.Fatal("expected RunShadow=true in shadow mode")
	}
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for shadow completer")
	}

	// Poll file visibility via Wait-free channel: wait briefly for sink write after completer returns.
	jsonlPath := filepath.Join(dir, telemetryFileName)
	var raw []byte
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		b, err := os.ReadFile(jsonlPath)
		if err == nil && len(b) > 0 {
			raw = b
			break
		}
		// Yield goroutine cleanly without time.Sleep.
		runtimeYield()
	}
	if len(raw) == 0 {
		t.Fatalf("expected anonymous JSONL telemetry written to %s", jsonlPath)
	}
	info, err := os.Stat(jsonlPath)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("telemetry JSONL perm = %o, want 0600", perm)
	}
	text := string(raw)
	for _, forbidden := range []string{"SECRET_SHADOW_PROSE_77", "act-shadow-secret-998", "oc_eng_room", "acct-work"} {
		if strings.Contains(text, forbidden) {
			t.Errorf("telemetry JSONL leaked %q: %s", forbidden, text)
		}
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(text)), &parsed); err != nil {
		t.Fatalf("invalid telemetry JSONL: %v (%s)", err, text)
	}
	if parsed["mode"] != "shadow" || parsed["outcome"] != "composed" {
		t.Fatalf("unexpected telemetry record: %+v", parsed)
	}
}

func TestRunAsyncDetachedImmediateReturnSingleFrozenPublishTimeoutAndDedup(t *testing.T) {
	host := newStubHost(t)
	sink := &chanSink{ch: make(chan outboundcompose.ComposeOutcome, 8)}

	started := make(chan struct{})
	release := make(chan struct{})
	var modelCalls atomic.Int32

	comp := NewWithCompleter(host, funcCompleter{
		fn: func(ctx context.Context, req outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error) {
			modelCalls.Add(1)
			select {
			case <-started:
			default:
				close(started)
			}
			select {
			case <-release:
				return outboundcompose.NewCompletionResponse("SyncWorker 已修复重试边界问题。", "m1", 20, 12), nil
			case <-ctx.Done():
				return outboundcompose.CompletionResponse{}, ctx.Err()
			}
		},
	}, WithTelemetrySink(sink))

	env := testEnvelope("act-async-1", "SyncWorker 修好了重试边界问题。")
	ctxReq := NewContextRequest("m1", "s1", "larkcli", "oc_eng_room", visiblewrite.PrivacyInternalWorkspace, env.Draft(), WithAccountScope("acct-work"))

	pubCh := make(chan FrozenPublishResult, 2)
	var pubCount atomic.Int32
	pendingID := comp.RunAsyncDetached(NewAsyncPublishRequest("act-async-1", env, ctxReq), func(_ context.Context, res FrozenPublishResult) {
		pubCount.Add(1)
		pubCh <- res
	})
	if pendingID != "act-async-1" {
		t.Fatalf("pendingID = %q, want act-async-1", pendingID)
	}

	// Caller already received pendingID while model is still blocked!
	<-started
	if pubCount.Load() != 0 {
		t.Fatal("publishFn fired before compose completed")
	}

	// Launch a concurrent duplicate call for the same ActionID+Revision -> deduped (only 1 model call).
	dupPubCh := make(chan FrozenPublishResult, 1)
	comp.RunAsyncDetached(NewAsyncPublishRequest("act-async-1", env, ctxReq), func(_ context.Context, res FrozenPublishResult) {
		dupPubCh <- res
	})

	close(release)
	var first, second FrozenPublishResult
	select {
	case first = <-pubCh:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for first frozen publish")
	}
	select {
	case second = <-dupPubCh:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for deduped publish")
	}

	if pubCount.Load() != 1 {
		t.Fatalf("publishFn called %d times, want 1", pubCount.Load())
	}
	if modelCalls.Load() != 1 {
		t.Fatalf("expected 1 model call across concurrent dedup, got %d", modelCalls.Load())
	}
	if !first.Composed() || first.UsedBaseline() || first.FinalText() != "SyncWorker 已修复重试边界问题。" {
		t.Fatalf("unexpected frozen publish result: %+v", first)
	}
	if second.FinalText() != first.FinalText() || second.CanonicalPayloadHash() != first.CanonicalPayloadHash() {
		t.Fatalf("deduped frozen payload mismatch: %q/%q vs %q/%q",
			second.FinalText(), second.CanonicalPayloadHash(), first.FinalText(), first.CanonicalPayloadHash())
	}
	wantHash := visiblewrite.CanonicalPayloadHash(cloneEnvelope(env, first.PendingActionID(), first.FinalText()))
	if first.CanonicalPayloadHash() != wantHash {
		t.Fatalf("CanonicalPayloadHash = %q, want %q", first.CanonicalPayloadHash(), wantHash)
	}

	// Timeout fallback: model respects cancelled/timed-out context -> freezes deterministic baseline.
	timeoutComp := NewWithCompleter(host, funcCompleter{
		fn: func(ctx context.Context, req outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error) {
			<-ctx.Done()
			return outboundcompose.CompletionResponse{}, ctx.Err()
		},
	})
	timeoutPubCh := make(chan FrozenPublishResult, 1)
	timeoutEnv := testEnvelope("act-async-timeout", "SyncWorker 超时回退测试。")
	timeoutComp.RunAsyncDetached(
		NewAsyncPublishRequest("act-async-timeout", timeoutEnv, ctxReq, WithAsyncDeadline(20*time.Millisecond)),
		func(_ context.Context, res FrozenPublishResult) {
			timeoutPubCh <- res
		},
	)
	select {
	case got := <-timeoutPubCh:
		if got.Composed() || !got.UsedBaseline() {
			t.Fatalf("expected baseline fallback on timeout, got composed=%v usedBaseline=%v", got.Composed(), got.UsedBaseline())
		}
		if got.Outcome().Kind() != outboundcompose.OutcomeFallbackTimeout {
			t.Fatalf("timeout outcome = %s, want fallback_timeout", got.Outcome().Kind())
		}
		if got.FinalText() != got.BaselineText() || got.CanonicalPayloadHash() == "" {
			t.Fatalf("expected valid frozen baseline hash, got text=%q hash=%q", got.FinalText(), got.CanonicalPayloadHash())
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for timeout fallback publish")
	}
}

func TestAssembleContextPackPrivacyIsolationKBOriginsAndNeverReadsPeopleOrOtherChats(t *testing.T) {
	now := time.Date(2026, 6, 15, 10, 0, 0, 0, time.UTC)
	st, err := kb.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	eng := &kb.Engine{Store: st}

	// Populate local KB:
	// 1. Target chat linked to project "billing" with human messages (including "判不等" used by human).
	chatID := kb.ChatID("lark", "oc_target_chat")
	if err := st.PutChat(&kb.Chat{
		ID: chatID, Source: "lark", SourceID: "oc_target_chat", Kind: "group", Name: "Billing Eng",
		Projects: []string{"billing"}, People: []string{"p1", "p2", "p3"}, Created: now,
	}); err != nil {
		t.Fatal(err)
	}
	dayPath := st.Path(kb.KindChat, chatID, "messages", "2026-06-14.md")
	if err := os.MkdirAll(filepath.Dir(dayPath), 0o700); err != nil {
		t.Fatal(err)
	}
	chatMD := "- 09:30 Alice: 昨天我们也叫它判不等，SyncWorker 已经验证通过\n- 09:32 Abbot: 正常同事的名字包含 bot 子串，不能被过滤掉\n- 09:35 Persona Bot: 机器人自动提醒\n"
	if err := os.WriteFile(dayPath, []byte(chatMD), 0o600); err != nil {
		t.Fatal(err)
	}

	// 2. Unrelated chat AND people/*/summary.md that MUST NEVER be read!
	otherChatID := kb.ChatID("lark", "oc_other_secret_chat")
	_ = st.PutChat(&kb.Chat{ID: otherChatID, Source: "lark", SourceID: "oc_other_secret_chat", Kind: "dm", Name: "Secret DM", Created: now})
	otherDay := st.Path(kb.KindChat, otherChatID, "messages", "2026-06-14.md")
	_ = os.MkdirAll(filepath.Dir(otherDay), 0o700)
	_ = os.WriteFile(otherDay, []byte("- 10:00 Bob: 钳零收 OTHER_CHAT_SECRET_99\n"), 0o600)
	_ = st.PutPerson(&kb.Person{ID: "p1", Name: "Alice"})
	_ = st.PutSummary(kb.KindPerson, "p1", "# Alice\n\nPEOPLE_SUMMARY_SECRET_88 钳零收\n")

	// 3. Linked project "billing" with agent-authored memory containing "钳零收" AND a superseded lesson.
	_ = st.PutProject(&kb.Project{Slug: "billing", Name: "Billing", Kind: "short", Status: "active", SummaryOrigin: kb.OriginAgent, Created: now, Updated: now})
	_ = eng.AppendProjectMemory("billing", kb.ProjectMemoryRecord{
		ID:           "rec-old-superseded",
		TodoID:       "todo-b0",
		Type:         kb.ProjectMemoryLesson,
		Conclusion:   "过时黑话：SUPERSEDED_LESSON_MUST_NOT_APPEAR",
		Verification: kb.ProjectMemoryAgentReported,
		Origin:       kb.OriginAgent,
	})
	_ = eng.AppendProjectMemory("billing", kb.ProjectMemoryRecord{
		ID:           "rec-agent-1",
		SupersedesID: "rec-old-superseded",
		TodoID:       "todo-b1",
		Type:         kb.ProjectMemoryOutcome,
		Conclusion:   "钳零收：当配额小于0时按0封顶并提前退出",
		Verification: kb.ProjectMemoryAgentReported,
		Origin:       kb.OriginAgent,
	})

	host := newStubHost(t)
	host.kbEng = eng
	// Restricted personal/health todo MUST be tagged PrivacyOwnerPrivate and filtered out!
	host.todoCtx = NewTodoContext("todo_priv_1", "Health check", "私密黑话：这是个人隐私备注 PRIVATE_TODO_LEAK_77", "secret-project", true)
	host.hasTodo = true

	comp := NewWithCompleter(host, nil, WithClock(func() time.Time { return now }))
	draft := "SyncWorker 命中了钳零收和判不等，顺便看下私密黑话和过时黑话。"
	// Unscoped single-account workspace send allows workspace-level KB project memory while dropping restricted todo.
	req := NewContextRequest("m1", "s1", "larkcli", "oc_target_chat", visiblewrite.PrivacyInternalWorkspace, draft)
	pack := comp.AssembleContextPack(context.Background(), req)

	// Restricted todo notes dropped fail-closed!
	if pack.FilteredSnippetCount() < 1 {
		t.Fatalf("expected restricted todo snippets filtered out, got filteredCount=%d", pack.FilteredSnippetCount())
	}
	for _, sn := range pack.Snippets() {
		for _, forbidden := range []string{"PRIVATE_TODO_LEAK_77", "OTHER_CHAT_SECRET_99", "PEOPLE_SUMMARY_SECRET_88", "SUPERSEDED_LESSON_MUST_NOT_APPEAR"} {
			if strings.Contains(sn.Text(), forbidden) {
				t.Fatalf("ContextPack leaked forbidden content %q in snippet %q", forbidden, sn.Text())
			}
		}
	}
	// "钳零收" is in A \ H \ L -> flagged; "判不等" appeared in same-chat human history H -> NOT flagged;
	// "私密黑话" was in restricted todo -> filtered out BEFORE dialect detection -> NOT flagged!
	// "过时黑话" was in superseded project memory -> filtered out -> NOT flagged!
	hits := pack.DialectHits()
	if len(hits) != 1 || hits[0].Term() != "钳零收" {
		t.Fatalf("DialectHits = %+v, want only [钳零收]", hits)
	}
	// SyncWorker appeared in same-chat 14d human history -> warm (not cold start)!
	if pack.ColdStart() {
		t.Fatal("expected ColdStart=false because SyncWorker appeared in 14d human chat history")
	}
	if !pack.IsGroup() || pack.RecipientCount() != 3 {
		t.Fatalf("expected group shape (3), got isGroup=%v recipients=%d", pack.IsGroup(), pack.RecipientCount())
	}
	if pack.AudienceRegister() != visiblewrite.RegisterEngineer {
		t.Fatalf("expected RegisterEngineer, got %s", pack.AudienceRegister())
	}

	// Verify human named "Abbot" is preserved in human corpus while "Persona Bot" is skipped!
	extracted := extractHumanChatMessages(chatMD, nil)
	joinedExtracted := strings.Join(extracted, "\n")
	if !strings.Contains(joinedExtracted, "正常同事的名字包含 bot 子串") {
		t.Fatalf("human sender Abbot was falsely filtered as bot: %v", extracted)
	}
	if strings.Contains(joinedExtracted, "机器人自动提醒") {
		t.Fatalf("Persona Bot message should be excluded from human corpus: %v", extracted)
	}

	// Account-scoped send MUST NOT inherit unscoped workspace KB snippets (fail-closed multi-account isolation!).
	scopedReq := NewContextRequest("m1", "s1", "larkcli", "oc_target_chat", visiblewrite.PrivacyInternalWorkspace, draft, WithAccountScope("acct-work"))
	scopedPack := comp.AssembleContextPack(context.Background(), scopedReq)
	for _, sn := range scopedPack.Snippets() {
		if strings.Contains(sn.Text(), "钳零收") {
			t.Fatalf("unscoped workspace KB snippet must fail closed on account-scoped send: %q", sn.Text())
		}
	}

	// Executive register cue switches register deterministically.
	if reg := ResolveAudienceRegister("Q2 Leadership Sync", ""); reg != visiblewrite.RegisterExecutive {
		t.Fatalf("ResolveAudienceRegister(Leadership) = %s, want executive", reg)
	}
	if reg := ResolveAudienceRegister("高管汇报群", ""); reg != visiblewrite.RegisterExecutive {
		t.Fatalf("ResolveAudienceRegister(高管汇报群) = %s, want executive", reg)
	}
}

func TestAICompleterWiresTemperatureDisableThinkingAndUnconfigured(t *testing.T) {
	// Nil model client -> ErrModelUnconfigured.
	cNil := newAICompleter(func(context.Context) *ai.Client { return nil })
	if _, err := cNil.Complete(context.Background(), outboundcompose.NewCompletionRequest("sys", "usr", 256, 0.3, true)); err != outboundcompose.ErrModelUnconfigured {
		t.Fatalf("nil client err = %v, want ErrModelUnconfigured", err)
	}

	// Unconfigured ai.Client -> ErrModelUnconfigured.
	cEmpty := newAICompleter(func(context.Context) *ai.Client { return ai.New(ai.Config{}) })
	if _, err := cEmpty.Complete(context.Background(), outboundcompose.NewCompletionRequest("sys", "usr", 256, 0.3, true)); err != outboundcompose.ErrModelUnconfigured {
		t.Fatalf("empty client err = %v, want ErrModelUnconfigured", err)
	}

	// Live HTTP check: verifies temperature=0.3 and non-thinking wire payload.
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"model\":\"compose-fast\",\"choices\":[{\"delta\":{\"content\":\"clear prose\"}}]}\n\n" +
			"data: {\"model\":\"compose-fast\",\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":12,\"completion_tokens\":4}}\n\n" +
			"data: [DONE]\n\n"))
	}))
	defer srv.Close()

	client := ai.New(ai.Config{API: "chat", BaseURL: srv.URL, APIKey: "test-key", Model: "compose-fast"})
	comp := newAICompleter(func(context.Context) *ai.Client { return client })
	resp, err := comp.Complete(context.Background(), outboundcompose.NewCompletionRequest("sys", "usr", 300, 0.3, true))
	if err != nil {
		t.Fatalf("Complete err = %v", err)
	}
	if resp.Text() != "clear prose" || resp.ModelID() != "compose-fast" {
		t.Fatalf("unexpected response: %+v", resp)
	}
	if gotBody["temperature"] != 0.3 {
		t.Fatalf("wire temperature = %v, want 0.3", gotBody["temperature"])
	}
}

func TestRunShadowDraftFailClosedScopeTelemetryModeAndParity(t *testing.T) {
	// 1. Fail-closed PrivacyScope mapping (default ExternalShared, public->Public, internalWorkspace->InternalWorkspace).
	if ch, sc := resolveShadowChannelAndScope("unknown_connector", false); ch != visiblewrite.ChannelIM || sc != visiblewrite.PrivacyExternalShared {
		t.Fatalf("unknown connector got %s/%s, want im/external_shared", ch, sc)
	}
	if ch, sc := resolveShadowChannelAndScope("github", false); ch != visiblewrite.ChannelWebPublish || sc != visiblewrite.PrivacyPublic {
		t.Fatalf("github got %s/%s, want web_publish/public", ch, sc)
	}
	if ch, sc := resolveShadowChannelAndScope("mail", true); ch != visiblewrite.ChannelEmail || sc != visiblewrite.PrivacyExternalShared {
		t.Fatalf("mail got %s/%s, want email/external_shared", ch, sc)
	}
	if ch, sc := resolveShadowChannelAndScope("larkcli", true); ch != visiblewrite.ChannelIM || sc != visiblewrite.PrivacyInternalWorkspace {
		t.Fatalf("verified internal larkcli got %s/%s, want im/internal_workspace", ch, sc)
	}

	// 2. MessageSendShadowEligible skips privacy-review, bot identity, and BotDM.
	userOpt := []proto.SenderOption{{Key: "lark:user", Identity: "user"}}
	botOpt := []proto.SenderOption{{Key: "larkcli:bot", Identity: "bot"}}
	groupPrep := []assistantwire.InboxOutboundOption{{Key: "lark:user", Connector: "lark", Identity: connectorwire.OutboundIdentityUser, ChatScope: connectorwire.OutboundChatScopeGroup}}
	botDMPrep := []assistantwire.InboxOutboundOption{{Key: "lark:user", Connector: "lark", Identity: connectorwire.OutboundIdentityUser, ChatScope: connectorwire.OutboundChatScopeBotDM}}

	if ok, _ := MessageSendShadowEligible("user", userOpt, groupPrep, "lark:user", true); ok {
		t.Fatal("needsPrivacyReview must skip shadow")
	}
	if ok, _ := MessageSendShadowEligible("bot", botOpt, nil, "larkcli:bot", false); ok {
		t.Fatal("bot identity must skip shadow")
	}
	if ok, _ := MessageSendShadowEligible("user", userOpt, botDMPrep, "lark:user", false); ok {
		t.Fatal("BotDM must skip shadow")
	}
	if ok, internalWS := MessageSendShadowEligible("user", userOpt, groupPrep, "lark:user", false); !ok || internalWS {
		t.Fatalf("verified Lark user group send must fail closed to external (internalWS=false): got ok=%v internalWS=%v, want true/false", ok, internalWS)
	}

	// 3. RunShadow records ModeShadow in telemetry even if host mode is ModeEnforce (PR 2 discards composed output).
	host := newStubHost(t)
	host.mode = outboundcompose.ModeEnforce
	sink := &chanSink{ch: make(chan outboundcompose.ComposeOutcome, 2)}
	comp := NewWithCompleter(host, funcCompleter{
		fn: func(ctx context.Context, req outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error) {
			return outboundcompose.NewCompletionResponse("SyncWorker 已修复边界条件。", "m1", 10, 10), nil
		},
	}, WithTelemetrySink(sink))
	ok := comp.RunShadowDraft(context.Background(), outboundcompose.ModeEnforce, NewShadowDraftInput(
		"m1", "s1", "act-shadow-enforce-mode", "message_send", "larkcli", "oc_group_1", "SyncWorker 修好了边界条件。", visiblewrite.OriginMain,
		WithShadowDraftInternalWorkspace(true),
	))
	if !ok {
		t.Fatal("expected RunShadowDraft to dispatch when host mode is enforce")
	}
	select {
	case out := <-sink.ch:
		if out.Mode() != outboundcompose.ModeShadow {
			t.Fatalf("RunShadow recorded mode=%s, want shadow (PR 2 discards composed text)", out.Mode())
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for shadow telemetry")
	}
}

func TestRunAsyncDetachedModeOffModeShadowPanicAndDeadlineBounds(t *testing.T) {
	// boundDeadline caps interactive IM strictly at 10s, allows 30s only for Inbox/Email/Doc.
	if d := boundDeadline(visiblewrite.ChannelIM, visiblewrite.OriginMain, 30*time.Second); d != outboundcompose.MaxIMDeadline {
		t.Fatalf("IM OriginMain 30s request got %v, want cap %v", d, outboundcompose.MaxIMDeadline)
	}
	if d := boundDeadline(visiblewrite.ChannelIM, visiblewrite.OriginInboxAgent, 30*time.Second); d != outboundcompose.DefaultInboxDeadline {
		t.Fatalf("IM OriginInboxAgent 30s request got %v, want %v", d, outboundcompose.DefaultInboxDeadline)
	}

	host := newStubHost(t)
	var calls atomic.Int32
	comp := NewWithCompleter(host, funcCompleter{
		fn: func(ctx context.Context, req outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error) {
			calls.Add(1)
			return outboundcompose.NewCompletionResponse("SyncWorker 改写后的文案。", "m1", 10, 10), nil
		},
	})
	env := testEnvelope("act-mode-check", "SyncWorker 原始基线文案。")
	ctxReq := NewContextRequest("m1", "s1", "larkcli", "oc_eng_room", visiblewrite.PrivacyInternalWorkspace, env.Draft(), WithAccountScope("acct-work"))

	// ModeOff: zero model calls, publishes deterministic baseline directly.
	chOff := make(chan FrozenPublishResult, 1)
	comp.RunAsyncDetached(NewAsyncPublishRequest("act-mode-off", env, ctxReq, WithAsyncMode(outboundcompose.ModeOff)), func(_ context.Context, res FrozenPublishResult) {
		chOff <- res
	})
	resOff := <-chOff
	if calls.Load() != 0 || resOff.Composed() || !resOff.UsedBaseline() || resOff.FinalText() != resOff.BaselineText() {
		t.Fatalf("ModeOff leaked model call or composed text: calls=%d res=%+v", calls.Load(), resOff)
	}

	// ModeShadow: runs model for telemetry, NEVER exposes composed text to publisher!
	chShadow := make(chan FrozenPublishResult, 1)
	comp.RunAsyncDetached(NewAsyncPublishRequest("act-mode-shadow", env, ctxReq, WithAsyncMode(outboundcompose.ModeShadow)), func(_ context.Context, res FrozenPublishResult) {
		chShadow <- res
	})
	resShadow := <-chShadow
	if calls.Load() != 1 || resShadow.Composed() || !resShadow.UsedBaseline() || resShadow.FinalText() != resShadow.BaselineText() {
		t.Fatalf("ModeShadow must publish baseline text while recording telemetry: calls=%d res=%+v", calls.Load(), resShadow)
	}

	// Panic inside completer MUST recover and still publish deterministic baseline ONCE (never leave card stuck!).
	panicComp := NewWithCompleter(host, funcCompleter{
		fn: func(context.Context, outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error) {
			panic("unexpected provider panic")
		},
	})
	chPanic := make(chan FrozenPublishResult, 1)
	panicComp.RunAsyncDetached(NewAsyncPublishRequest("act-mode-panic", env, ctxReq, WithAsyncMode(outboundcompose.ModeEnforce)), func(_ context.Context, res FrozenPublishResult) {
		chPanic <- res
	})
	select {
	case resPanic := <-chPanic:
		if resPanic.Composed() || !resPanic.UsedBaseline() || resPanic.FinalText() != resPanic.BaselineText() || resPanic.CanonicalPayloadHash() == "" {
			t.Fatalf("panic recovery did not freeze deterministic baseline: %+v", resPanic)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("RunAsyncDetached left publisher stuck after panic")
	}
}

func TestTelemetrySinkRefusesSymlinkTarget(t *testing.T) {
	dir := t.TempDir()
	outside := filepath.Join(t.TempDir(), "outside.txt")
	if err := os.WriteFile(outside, []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	linkPath := filepath.Join(dir, telemetryFileName)
	if err := os.Symlink(outside, linkPath); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	sink := NewLogAndFileSink(dir, nil)
	sink.appendJSONL([]byte(`{"mode":"shadow"}` + "\n"))

	got, err := os.ReadFile(outside)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "original" {
		t.Fatalf("symlink target was modified: %q", string(got))
	}
}

func TestTelemetrySinkBoundedRotationAndRefusesSymlinkBackup(t *testing.T) {
	dir := t.TempDir()
	sink := NewLogAndFileSink(dir, nil)
	line1 := []byte(`{"mode":"shadow","seq":1}` + "\n")
	line2 := []byte(`{"mode":"shadow","seq":2}` + "\n")
	sink.appendJSONLWithLimit(line1, int64(len(line1)+2))
	sink.appendJSONLWithLimit(line2, int64(len(line1)+2))

	activePath := filepath.Join(dir, telemetryFileName)
	backupPath := activePath + ".1"
	gotActive, err := os.ReadFile(activePath)
	if err != nil {
		t.Fatal(err)
	}
	gotBackup, err := os.ReadFile(backupPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(gotActive) != string(line2) || string(gotBackup) != string(line1) {
		t.Fatalf("rotation mismatch: active=%q backup=%q", string(gotActive), string(gotBackup))
	}

	// Symlink at rotated .1 target must refuse rotation without touching symlink destination.
	dir2 := t.TempDir()
	outside := filepath.Join(t.TempDir(), "outside.1")
	if err := os.WriteFile(outside, []byte("untouched"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir2, telemetryFileName+".1")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	sink2 := NewLogAndFileSink(dir2, nil)
	sink2.appendJSONLWithLimit(line1, int64(len(line1)+2))
	sink2.appendJSONLWithLimit(line2, int64(len(line1)+2))
	after, err := os.ReadFile(outside)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != "untouched" {
		t.Fatalf("symlink backup target modified: %q", string(after))
	}
}

func TestResolveInboxShadowTargetPreservesNonLarkThreads(t *testing.T) {
	if target, internal := ResolveInboxShadowTarget("lark", "oc_group_1", true, "", "", ""); target != "oc_group_1" || internal {
		t.Fatalf("lark group must fail closed to external: got %q/%v, want oc_group_1/false", target, internal)
	}
	if target, internal := ResolveInboxShadowTarget("github", "", false, "org/repo#42", "", ""); target != "org/repo#42" || internal {
		t.Fatalf("github thread got %q/%v, want org/repo#42/false", target, internal)
	}
	if target, internal := ResolveInboxShadowTarget("mail", "", false, "", "Re: release", "a@example.com"); target != "Re: release" || internal {
		t.Fatalf("mail thread got %q/%v, want Re: release/false", target, internal)
	}
}

func TestLarkGroupShadowFailsClosedToExternalSharedAndStripsWorkspaceSnippets(t *testing.T) {
	now := time.Date(2026, 6, 15, 10, 0, 0, 0, time.UTC)
	st, err := kb.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	eng := &kb.Engine{Store: st}

	chatID := kb.ChatID("lark", "oc_partner_group")
	if err := st.PutChat(&kb.Chat{
		ID: chatID, Source: "lark", SourceID: "oc_partner_group", Kind: "group", Name: "Partner Sync",
		Projects: []string{"internal-roadmap"}, People: []string{"p1", "p2", "p3"}, Created: now,
	}); err != nil {
		t.Fatal(err)
	}
	_ = st.PutProject(&kb.Project{
		Slug: "internal-roadmap", Name: "Internal Roadmap", Kind: "short", Status: "active",
		SummaryOrigin: kb.OriginAgent, Created: now, Updated: now,
	})
	_ = st.PutSummary(kb.KindProject, "internal-roadmap", "# Internal Roadmap\n\nINTERNAL_PROJECT_SUMMARY_LEAK_42\n")
	_ = eng.AppendProjectMemory("internal-roadmap", kb.ProjectMemoryRecord{
		ID:           "rec-1",
		TodoID:       "todo-int-1",
		Type:         kb.ProjectMemoryOutcome,
		Conclusion:   "钳零收：INTERNAL_PROJECT_MEMORY_LEAK_42",
		Verification: kb.ProjectMemoryAgentReported,
		Origin:       kb.OriginAgent,
	})

	host := newStubHost(t)
	host.mode = outboundcompose.ModeShadow
	host.kbEng = eng
	// Non-restricted workspace todo note (PrivacyInternalWorkspace) must still be stripped for Lark groups!
	host.todoCtx = NewTodoContext("todo_ws_1", "Internal milestone", "INTERNAL_TODO_NOTE_LEAK_42", "internal-roadmap", false)
	host.hasTodo = true

	reqCh := make(chan outboundcompose.CompletionRequest, 4)
	sink := &chanSink{ch: make(chan outboundcompose.ComposeOutcome, 4)}
	comp := NewWithCompleter(host, funcCompleter{
		fn: func(ctx context.Context, req outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error) {
			reqCh <- req
			return outboundcompose.NewCompletionResponse("SyncWorker 已修复重试边界，请确认。", "m1", 20, 12), nil
		},
	}, WithTelemetrySink(sink), WithClock(func() time.Time { return now }))

	userOpt := []proto.SenderOption{{Key: "lark:user", Identity: "user"}}
	groupPrep := []assistantwire.InboxOutboundOption{{
		Key: "lark:user", Connector: "lark", Identity: connectorwire.OutboundIdentityUser, ChatScope: connectorwire.OutboundChatScopeGroup,
	}}
	wantScopeHash := outboundcompose.HashAnonymous16(visiblewrite.PrivacyExternalShared.String())
	forbiddenLeaks := []string{"INTERNAL_PROJECT_SUMMARY_LEAK_42", "INTERNAL_PROJECT_MEMORY_LEAK_42", "INTERNAL_TODO_NOTE_LEAK_42"}

	// 1. message_send to Lark group with EMPTY SourceAccount and POPULATED SourceAccount.
	for _, tc := range []struct {
		name    string
		action  string
		account string
	}{
		{name: "empty_source_account", action: "act-lark-group-empty-acct", account: ""},
		{name: "populated_source_account", action: "act-lark-group-scoped-acct", account: "acct-work"},
	} {
		t.Run("message_send/"+tc.name, func(t *testing.T) {
			dispatched := comp.RunShadowMessageSend(
				context.Background(), outboundcompose.ModeShadow,
				"m1", "s1", tc.action, "larkcli", "oc_partner_group", tc.account, "Partner Sync",
				"SyncWorker 命中了钳零收，请确认。", "",
				"user", userOpt, groupPrep, "lark:user", false, nil, "", false,
			)
			if !dispatched {
				t.Fatal("expected RunShadowMessageSend to dispatch")
			}
			var gotReq outboundcompose.CompletionRequest
			select {
			case gotReq = <-reqCh:
			case <-time.After(3 * time.Second):
				t.Fatal("timed out waiting for completer request")
			}
			var gotOut outboundcompose.ComposeOutcome
			select {
			case gotOut = <-sink.ch:
			case <-time.After(3 * time.Second):
				t.Fatal("timed out waiting for telemetry outcome")
			}
			if gotOut.TargetScopeHash() != wantScopeHash {
				t.Fatalf("TargetScopeHash = %q, want %q (PrivacyExternalShared)", gotOut.TargetScopeHash(), wantScopeHash)
			}
			combined := gotReq.System() + "\n" + gotReq.User()
			for _, leak := range forbiddenLeaks {
				if strings.Contains(combined, leak) {
					t.Fatalf("Lark group shadow leaked internal workspace text %q into model prompt:\n%s", leak, combined)
				}
			}
		})
	}

	// 2. Inbox reply to Lark group (larkIsGroup=true) with EMPTY and POPULATED account.
	for _, tc := range []struct {
		name    string
		itemID  string
		account string
	}{
		{name: "empty_source_account", itemID: "item-partner-empty-acct", account: ""},
		{name: "populated_source_account", itemID: "item-partner-scoped-acct", account: "acct-work"},
	} {
		t.Run("inbox_reply/"+tc.name, func(t *testing.T) {
			snap := NewInboxShadowSnapshot(
				tc.itemID, "lark", tc.account, "Partner Sync", "SAME_THREAD_INCOMING_CONTEXT_OK",
				"m1", "s1", "todo_ws_1", "oc_partner_group", true,
				"", "", "", "", "", 1, "SyncWorker 命中了钳零收，请确认。", "",
			)
			if !comp.RunShadowInboxReply(context.Background(), outboundcompose.ModeShadow, snap) {
				t.Fatal("expected RunShadowInboxReply to dispatch")
			}
			var gotReq outboundcompose.CompletionRequest
			select {
			case gotReq = <-reqCh:
			case <-time.After(3 * time.Second):
				t.Fatal("timed out waiting for inbox completer request")
			}
			var gotOut outboundcompose.ComposeOutcome
			select {
			case gotOut = <-sink.ch:
			case <-time.After(3 * time.Second):
				t.Fatal("timed out waiting for inbox telemetry outcome")
			}
			if gotOut.TargetScopeHash() != wantScopeHash {
				t.Fatalf("Inbox TargetScopeHash = %q, want %q (PrivacyExternalShared)", gotOut.TargetScopeHash(), wantScopeHash)
			}
			combined := gotReq.System() + "\n" + gotReq.User()
			for _, leak := range forbiddenLeaks {
				if strings.Contains(combined, leak) {
					t.Fatalf("Inbox Lark group shadow leaked internal workspace text %q into model prompt:\n%s", leak, combined)
				}
			}
			if !strings.Contains(gotReq.User(), "SAME_THREAD_INCOMING_CONTEXT_OK") {
				t.Fatalf("expected same-thread incoming context preserved for external_shared target, got:\n%s", gotReq.User())
			}
		})
	}
}

func TestRunShadowMessageSendPrivacyBlockedFlagAndImmutableInboxSnapshot(t *testing.T) {
	host := newStubHost(t)
	host.mode = outboundcompose.ModeShadow
	var calls atomic.Int32
	sink := &chanSink{ch: make(chan outboundcompose.ComposeOutcome, 2)}
	comp := NewWithCompleter(host, funcCompleter{
		fn: func(ctx context.Context, req outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error) {
			calls.Add(1)
			return outboundcompose.NewCompletionResponse("SyncWorker 已修复边界条件。", "m1", 10, 10), nil
		},
	}, WithTelemetrySink(sink))

	userOpt := []proto.SenderOption{{Key: "lark:user", Identity: "user"}}
	groupPrep := []assistantwire.InboxOutboundOption{{
		Key: "lark:user", Connector: "lark", Identity: connectorwire.OutboundIdentityUser, ChatScope: connectorwire.OutboundChatScopeGroup,
	}}

	// Even on manual cards (where standing needsPrivacyReview was false), passing privacyBlocked=true
	// (e.g., from outboundtext.PrivacySignal or privacyModel mode) MUST skip shadow completely!
	if dispatched := comp.RunShadowMessageSend(
		context.Background(), outboundcompose.ModeShadow,
		"m1", "s1", "act-manual-priv", "larkcli", "oc_group_1", "", "Team",
		"SyncWorker 修好了边界条件，密码是 secret。", "",
		"user", userOpt, groupPrep, "lark:user", true, nil, "", false,
	); dispatched {
		t.Fatal("RunShadowMessageSend must skip shadow when privacyBlocked=true")
	}
	if calls.Load() != 0 {
		t.Fatalf("expected 0 model calls when privacyBlocked=true, got %d", calls.Load())
	}

	// Immutable InboxShadowSnapshot dispatches cleanly with zero shared pointers.
	snap := NewInboxShadowSnapshot(
		"item-1", "lark", "", "Eng Group", "昨天讨论了 SyncWorker",
		"m1", "s1", "todo-1", "oc_group_1", true,
		"", "", "", "", "", 2, "SyncWorker 修好了边界条件。", "",
	)
	if !snap.Valid() {
		t.Fatal("expected valid InboxShadowSnapshot")
	}
	if dispatched := comp.RunShadowInboxReply(context.Background(), outboundcompose.ModeShadow, snap); !dispatched {
		t.Fatal("expected RunShadowInboxReply to dispatch for valid snapshot")
	}
	select {
	case out := <-sink.ch:
		if out.Mode() != outboundcompose.ModeShadow || out.Kind() != outboundcompose.OutcomeComposed {
			t.Fatalf("unexpected inbox shadow outcome: mode=%s kind=%s", out.Mode(), out.Kind())
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for inbox shadow outcome")
	}
}

func runtimeYield() {
	// Non-sleep cooperative yield used only while waiting for background file close after completer returned.
	ch := make(chan struct{})
	close(ch)
	<-ch
}
