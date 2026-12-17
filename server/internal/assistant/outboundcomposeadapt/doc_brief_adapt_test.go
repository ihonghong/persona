package outboundcomposeadapt

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/outboundcompose"
	"github.com/nwverse/persona/server/internal/visiblewrite"
)

type docBriefStubHost struct {
	*stubHost
	docBriefMode outboundcompose.Mode
}

func (h *docBriefStubHost) DocBriefMode(context.Context) outboundcompose.Mode {
	return h.docBriefMode
}

type stubDocAdaptCompleter struct {
	calls atomic.Int32
	text  string
}

func (c *stubDocAdaptCompleter) Complete(_ context.Context, _ outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error) {
	c.calls.Add(1)
	return outboundcompose.NewCompletionResponse(c.text, "doc-brief-model", 100, 200), nil
}

const adaptValidBrief = `## 决策摘要

### 问题与背景
当前夜间结算对账任务在高峰时段会出现延迟与部分单据积压，导致次日财务核算无法按时闭环。本次方案将夜间对账链路切换为分片重试架构，避免单个异常批次拖慢整体出账进度，并统一补齐监控告警。

### 现状与已完成
已完成核心分片调度改造并在预发环境连续验证三天，异常批次隔离和幂等重放均已跑通；历史存量数据迁移脚本也已准备就绪，当前待确认上线窗口与回滚策略。

### 待拍板事项
- 问题：是否开启七天双写灰度？选项：开启七天双写对比或直接切换。建议与理由：建议开启七天双写，因为可以逐日比对新旧账务差异并降低切换风险。错选代价：若直接切换，发现口径偏差时人工回补成本高。

### 可跳过章节
如仅做上线拍板，可跳过「分片表结构变更明细」与「历史数据回填脚本参数」两个技术实现章节。`

const adaptProposalBody = "# 结算对账改造方案\r\n\r\n" +
	"## 背景\r\n" +
	"本次改造解决 73829104 在夜间高峰期的对账积压问题，保障次日财务核算按时闭环。\r\n\r\n" +
	"## 现状与已完成\r\n" +
	"已完成核心分片调度改造并在预发环境连续验证三天。\r\n\r\n" +
	"## 待拍板\r\n" +
	"- 是否开启七天双写灰度：建议开启七天双写，因为可对比差异降低风险。\r\n\r\n" +
	"## 分片表结构变更明细\r\n" +
	"索引与表字段定义细节。\r\n"

func TestDocWriteLedgerPersistenceRotationZeroPIIAndSymlinkSafety(t *testing.T) {
	dir := t.TempDir()
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	ledger := NewDocWriteLedger(dir, func() time.Time { return base })
	ledger.maxSize = 460 // ~225B/line: 2 lines fit, 3rd line triggers exactly one rotation so url1 stays in .1

	url1 := "https://team.feishu.cn/docx/doxcnSecretToken123?from=copylink#section"
	if !ledger.Record(url1, base, "rev1", visiblewrite.ProvenanceAgent, "lark.docx.write", "acct-alpha", visiblewrite.PrivacyExternalShared) {
		t.Fatal("failed to record url1")
	}
	for i := 0; i < 2; i++ {
		u := fmt.Sprintf("https://docs.example.org/proposals/secret-doc-%d?token=leakme", i)
		ledger.Record(u, base.Add(time.Duration(i+1)*time.Minute), "r", visiblewrite.ProvenanceAgent, "doc_brief", "acct-alpha", visiblewrite.PrivacyExternalShared)
	}

	// Verify 0600 permissions, rotation (.1 created), and ZERO PII on disk.
	activePath := filepath.Join(dir, docLedgerFileName)
	backupPath := activePath + ".1"
	info, err := os.Lstat(activePath)
	if err != nil {
		t.Fatalf("lstat active ledger: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("ledger file perm = %o, want 0600", perm)
	}
	if _, err := os.Lstat(backupPath); err != nil {
		t.Fatalf("expected rotated .1 backup file: %v", err)
	}
	for _, p := range []string{activePath, backupPath} {
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		text := string(raw)
		for _, forbidden := range []string{"doxcnSecretToken123", "team.feishu.cn", "acct-alpha", "secret-doc-", "leakme"} {
			if strings.Contains(text, forbidden) {
				t.Fatalf("ledger file %s leaked raw PII %q:\n%s", p, forbidden, text)
			}
		}
	}

	// Reload from disk in a fresh DocWriteLedger and verify Lookup matches via normalized key.
	reloaded := NewDocWriteLedger(dir, func() time.Time { return base.Add(10 * 24 * time.Hour) })
	rec, ok := reloaded.Lookup("https://other-tenant.larkoffice.com/docx/doxcnSecretToken123", "acct-alpha", visiblewrite.PrivacyExternalShared)
	if !ok || rec.Origin() != visiblewrite.ProvenanceAgent || !rec.LastWrittenAt().Equal(base) {
		t.Fatalf("reloaded Lookup failed: ok=%v rec=%+v", ok, rec)
	}

	// Cross-account and stricter PrivacyScope MUST fail closed (Invariant I6).
	if _, ok := reloaded.Lookup(url1, "acct-beta", visiblewrite.PrivacyExternalShared); ok {
		t.Fatal("cross-account lookup leaked record across acct-alpha -> acct-beta")
	}
	if _, ok := reloaded.Lookup(url1, "", visiblewrite.PrivacyExternalShared); ok {
		t.Fatal("untagged lookup leaked account-scoped record")
	}
	reloaded.Record("https://team.feishu.cn/docx/doxcnPrivate99", base, "r1", visiblewrite.ProvenanceAgent, "doc_brief", "acct-alpha", visiblewrite.PrivacyOwnerPrivate)
	if _, ok := reloaded.Lookup("https://team.feishu.cn/docx/doxcnPrivate99", "acct-alpha", visiblewrite.PrivacyExternalShared); ok {
		t.Fatal("owner_private doc record leaked into external_shared lookup")
	}

	// Symlink safety: refuse both reading AND writing/rotating when active or .1 is a symlink.
	symDir := t.TempDir()
	target := filepath.Join(symDir, "victim.txt")
	if err := os.WriteFile(target, []byte("untouched"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(symDir, docLedgerFileName)); err != nil {
		t.Fatal(err)
	}
	symLedger := NewDocWriteLedger(symDir, func() time.Time { return base })
	symLedger.Record("https://team.feishu.cn/docx/doxcnSymTest1", base, "r", visiblewrite.ProvenanceAgent, "t", "", visiblewrite.PrivacyExternalShared)
	gotVictim, _ := os.ReadFile(target)
	if string(gotVictim) != "untouched" {
		t.Fatalf("symlink target was overwritten: %q", string(gotVictim))
	}

	// Symlink .1 backup refuses rotation.
	symBackupDir := t.TempDir()
	victim2 := filepath.Join(symBackupDir, "victim2.txt")
	if err := os.WriteFile(victim2, []byte("untouched2"), 0o600); err != nil {
		t.Fatal(err)
	}
	active2 := filepath.Join(symBackupDir, docLedgerFileName)
	if err := os.WriteFile(active2, []byte(strings.Repeat("x", 400)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim2, active2+".1"); err != nil {
		t.Fatal(err)
	}
	symBackupLedger := NewDocWriteLedger(symBackupDir, func() time.Time { return base })
	symBackupLedger.maxSize = 200
	symBackupLedger.Record("https://team.feishu.cn/docx/doxcnSymTest2", base, "r", visiblewrite.ProvenanceAgent, "t", "", visiblewrite.PrivacyExternalShared)
	gotVictim2, _ := os.ReadFile(victim2)
	if string(gotVictim2) != "untouched2" {
		t.Fatalf("symlink .1 backup target was overwritten: %q", string(gotVictim2))
	}

	// Bounded in-memory index <= maxCap.
	bounded := NewDocWriteLedger("", func() time.Time { return base })
	bounded.maxCap = 8
	for i := 0; i < 20; i++ {
		bounded.Record(fmt.Sprintf("https://team.feishu.cn/docx/doxcnBound%03d", i), base, "r", visiblewrite.ProvenanceAgent, "t", "", visiblewrite.PrivacyExternalShared)
	}
	if bounded.Len() > 8 {
		t.Fatalf("bounded index grew to %d > 8", bounded.Len())
	}
}

func TestRecordNodeDocWriteAndCheckLocalDocLinksModesAndIsolation(t *testing.T) {
	kbDir := t.TempDir()
	t0 := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	now := t0
	sh := newStubHost(t)
	sh.telemetryDir = kbDir
	sh.mode = outboundcompose.ModeOff
	host := &docBriefStubHost{
		stubHost:     sh,
		docBriefMode: outboundcompose.ModeEnforce,
	}
	comp := NewWithCompleter(host, nil, WithClock(func() time.Time { return now }))

	// Record a node docx write (MethodLarkSent) and a legacy doc write.
	docxParams := json.RawMessage(`{"command":"lark-cli","method":"POST","path":"/open-apis/docx/v1/documents/doxcnStale001/blocks/blk_1/children"}`)
	if !comp.RecordNodeDocWrite(docxParams) {
		t.Fatal("expected /open-apis/docx write to be recorded")
	}
	docParams := json.RawMessage(`{"command":"lark-cli","method":"PATCH","path":"/open-apis/doc/v2/doccnOld002/batch_update","account":"acct-work"}`)
	if !comp.RecordNodeDocWrite(docParams) {
		t.Fatal("expected /open-apis/doc write to be recorded")
	}
	// Non-doc IM sends and GET requests must be ignored.
	if comp.RecordNodeDocWrite(json.RawMessage(`{"method":"POST","path":"/open-apis/im/v1/messages"}`)) {
		t.Fatal("IM message send must not be recorded in DocWriteLedger")
	}
	if comp.RecordNodeDocWrite(json.RawMessage(`{"method":"GET","path":"/open-apis/docx/v1/documents/doxcnStale001"}`)) {
		t.Fatal("GET read must not be recorded in DocWriteLedger")
	}

	msgText := "请评审这个方案文档 https://example.feishu.cn/docx/doxcnStale001?from=copy"

	// At +3 days (fresh): no stale hint even in enforce mode.
	now = t0.Add(3 * 24 * time.Hour)
	if cnt, hint := comp.CheckLocalDocLinks(context.Background(), outboundcompose.ModeEnforce, msgText, "", visiblewrite.PrivacyExternalShared, i18n.En); cnt != 0 || hint != "" {
		t.Fatalf("fresh doc falsely flagged: cnt=%d hint=%q", cnt, hint)
	}

	// Advance clock to +9 days (> 7d stale).
	now = t0.Add(9 * 24 * time.Hour)

	// ModeOff: returns (0, "").
	if cnt, hint := comp.CheckLocalDocLinks(context.Background(), outboundcompose.ModeOff, msgText, "", visiblewrite.PrivacyExternalShared, i18n.En); cnt != 0 || hint != "" {
		t.Fatalf("ModeOff returned (%d, %q), want (0, \"\")", cnt, hint)
	}

	// ModeShadow: detects staleCount=1 and logs anonymous telemetry, returns empty hint (zero card change!).
	if cnt, hint := comp.CheckLocalDocLinks(context.Background(), outboundcompose.ModeShadow, msgText, "", visiblewrite.PrivacyExternalShared, i18n.En); cnt != 1 || hint != "" {
		t.Fatalf("ModeShadow returned (%d, %q), want (1, \"\")", cnt, hint)
	}

	// ModeEnforce: returns localized non-blocking hint in en / zh-Hans / ja.
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		cnt, hint := comp.CheckLocalDocLinks(context.Background(), outboundcompose.ModeEnforce, msgText, "", visiblewrite.PrivacyExternalShared, lang)
		want := i18n.T(lang, "assistant-outbound.doc_stale_local_hint")
		if cnt != 1 || hint != want {
			t.Fatalf("ModeEnforce lang=%s got (%d, %q), want (1, %q)", lang, cnt, hint, want)
		}
	}

	// Account-scope isolation (I6): acct-work doc MUST match acct-work, NEVER acct-personal or "".
	workMsg := "Review https://example.feishu.cn/docs/doccnOld002"
	if cnt, hint := comp.CheckLocalDocLinks(context.Background(), outboundcompose.ModeEnforce, workMsg, "acct-work", visiblewrite.PrivacyExternalShared, i18n.En); cnt != 1 || hint == "" {
		t.Fatalf("same account lookup failed: (%d, %q)", cnt, hint)
	}
	if cnt, hint := comp.CheckLocalDocLinks(context.Background(), outboundcompose.ModeEnforce, workMsg, "acct-personal", visiblewrite.PrivacyExternalShared, i18n.En); cnt != 0 || hint != "" {
		t.Fatalf("cross-account lookup leaked stale hint: (%d, %q)", cnt, hint)
	}
	if cnt, hint := comp.CheckLocalDocLinks(context.Background(), outboundcompose.ModeEnforce, workMsg, "", visiblewrite.PrivacyExternalShared, i18n.En); cnt != 0 || hint != "" {
		t.Fatalf("empty account lookup leaked acct-work record: (%d, %q)", cnt, hint)
	}

	// Human-authored doc older than 30 days MUST NEVER trigger stale hint.
	comp.DocWriteLedger().Record("https://example.feishu.cn/docx/doxcnHuman003", t0.Add(-30*24*time.Hour), "r1", visiblewrite.ProvenanceHuman, "human", "", visiblewrite.PrivacyExternalShared)
	if cnt, hint := comp.CheckLocalDocLinks(context.Background(), outboundcompose.ModeEnforce, "See https://example.feishu.cn/docx/doxcnHuman003", "", visiblewrite.PrivacyExternalShared, i18n.En); cnt != 0 || hint != "" {
		t.Fatalf("human doc falsely triggered stale hint: (%d, %q)", cnt, hint)
	}
}

func TestRunProposalDecisionBriefModesAndLedgerRecord(t *testing.T) {
	kbDir := t.TempDir()
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	sh := newStubHost(t)
	sh.telemetryDir = kbDir
	sh.mode = outboundcompose.ModeOff
	host := &docBriefStubHost{
		stubHost:     sh,
		docBriefMode: outboundcompose.ModeOff,
	}
	completer := &stubDocAdaptCompleter{text: adaptValidBrief}
	comp := NewWithCompleter(host, completer, WithClock(func() time.Time { return now }))

	docURL := "https://team.feishu.cn/docx/doxcnProposal99"
	req := NewDocBriefRequest(
		"mac", "s1",
		visiblewrite.PurposeProposalReview,
		outboundcompose.DocOpNew,
		adaptProposalBody,
		WithDocBriefActionID("act_doc_99"),
		WithDocBriefDocKey(docURL),
		WithDocBriefAccountScope("acct-a"),
		WithDocBriefAsk("请确认七天双写灰度方案"),
	)

	// 1. ModeOff: zero LLM calls, untouched rawBody.
	resOff := comp.RunProposalDecisionBrief(context.Background(), req)
	if resOff.Inserted() || resOff.FinalDoc() != adaptProposalBody || completer.calls.Load() != 0 {
		t.Fatalf("ModeOff failed: inserted=%v calls=%d", resOff.Inserted(), completer.calls.Load())
	}

	// 2. ModeShadow: calls LLM, returns untouched rawBody, does NOT record enforce write.
	host.docBriefMode = outboundcompose.ModeShadow
	resShadow := comp.RunProposalDecisionBrief(context.Background(), req)
	if resShadow.Inserted() || resShadow.FinalDoc() != adaptProposalBody || resShadow.BriefText() == "" {
		t.Fatalf("ModeShadow failed: inserted=%v briefLen=%d", resShadow.Inserted(), len(resShadow.BriefText()))
	}
	if _, ok := comp.DocWriteLedger().Lookup(docURL, "acct-a", visiblewrite.PrivacyExternalShared); ok {
		t.Fatal("ModeShadow should not record an enforce write into DocWriteLedger")
	}

	// 3. ModeEnforce: inserts brief above byte-for-byte untouched rawBody and records agent write in DocWriteLedger.
	host.docBriefMode = outboundcompose.ModeEnforce
	resEnf := comp.RunProposalDecisionBrief(context.Background(), req)
	if !resEnf.Inserted() || !strings.HasPrefix(resEnf.FinalDoc(), outboundcompose.DocBriefMarker+"\n") ||
		!strings.HasSuffix(resEnf.FinalDoc(), "\n\n---\n\n"+adaptProposalBody) {
		t.Fatalf("ModeEnforce failed to insert brief cleanly: inserted=%v", resEnf.Inserted())
	}
	rec, ok := comp.DocWriteLedger().Lookup(docURL, "acct-a", visiblewrite.PrivacyExternalShared)
	if !ok || rec.Origin() != visiblewrite.ProvenanceAgent || rec.Tool() != "doc_brief" {
		t.Fatalf("expected agent write recorded in DocWriteLedger, got ok=%v rec=%+v", ok, rec)
	}

	// 4. Partial edit is 100% bypassed even in enforce mode (zero extra LLM calls).
	callsBefore := completer.calls.Load()
	partialReq := NewDocBriefRequest(
		"mac", "s1",
		visiblewrite.PurposeProposalReview,
		outboundcompose.DocOpPartialEdit,
		adaptProposalBody,
		WithDocBriefActionID("act_doc_partial"),
	)
	resPartial := comp.RunProposalDecisionBrief(context.Background(), partialReq)
	if resPartial.Inserted() || resPartial.FinalDoc() != adaptProposalBody || completer.calls.Load() != callsBefore {
		t.Fatalf("partial edit must be 100%% bypassed: inserted=%v calls=%d->%d", resPartial.Inserted(), callsBefore, completer.calls.Load())
	}
}

func TestPass1HardeningDocLedgerPollutionPrivacyAndConcurrency(t *testing.T) {
	t.Run("reject_polluting_paths_and_spoofed_hosts", func(t *testing.T) {
		kbDir := t.TempDir()
		sh := newStubHost(t)
		sh.telemetryDir = kbDir
		host := &docBriefStubHost{stubHost: sh, docBriefMode: outboundcompose.ModeEnforce}
		comp := NewWithCompleter(host, nil)

		pollutingPayloads := []string{
			`{"command":"lark-cli","method":"POST","path":"/open-apis/docx/v1/documents/blocks/convert"}`,
			`{"command":"lark-cli","method":"POST","path":"/open-apis/doc/v1/documents/blocks/convert"}`,
			`{"command":"lark-cli","method":"POST","path":"/open-apis/wiki/v2/spaces/7001/nodes"}`,
			`{"command":"gh","method":"POST","path":"/repos/acme/docs/issues"}`,
			`{"command":"gh","method":"POST","path":"/repos/acme/wiki/pulls"}`,
			`{"command":"gh","method":"POST","path":"/docs/someToken123"}`,
			`{"command":"lark-cli","method":"POST","path":"/docx/settings"}`,
			`{"command":"lark-cli","method":"POST","path":"/docs/new"}`,
		}
		for _, raw := range pollutingPayloads {
			if comp.RecordNodeDocWrite(json.RawMessage(raw)) {
				t.Fatalf("polluting payload must NOT be recorded in DocWriteLedger: %s", raw)
			}
		}
		if comp.DocWriteLedger().Len() != 0 {
			t.Fatalf("expected empty ledger after rejected payloads, got %d", comp.DocWriteLedger().Len())
		}

		// Reserved web paths and spoofed Notion/Google hosts must NOT extract as doc URLs.
		nonDocMsg := "Links: https://team.feishu.cn/wiki/settings https://team.feishu.cn/wiki/spaces " +
			"https://team.feishu.cn/docs/new https://team.feishu.cn/drive/folder/docs/abc123 " +
			"https://open.feishu.cn/open-apis/docx/v1/documents/blocks/convert " +
			"https://fake-notion.so.evil.com/page/abc https://evil-docs.google.com.attacker.test/edit"
		if keys := ExtractDocRefKeys(nonDocMsg); len(keys) != 0 {
			t.Fatalf("non-doc/spoofed URLs extracted keys %v, want empty", keys)
		}

		// Valid anchored Feishu web URL + valid Notion subdomain still extract cleanly.
		validMsg := "See https://team.feishu.cn/docx/doxcnValid888 and https://team.notion.so/Proposal-abc"
		keys := ExtractDocRefKeys(validMsg)
		if len(keys) != 2 || keys[0] != "feishu:docx/doxcnValid888" || keys[1] != "url:team.notion.so/Proposal-abc" {
			t.Fatalf("valid doc URL extraction = %v", keys)
		}
	})

	t.Run("privacy_scope_drops_internal_and_fail_closes_owner_private", func(t *testing.T) {
		kbDir := t.TempDir()
		sh := newStubHost(t)
		sh.telemetryDir = kbDir
		sh.hasTodo = true
		sh.todoCtx = NewTodoContext("todo1", "Internal Secret Todo", "INTERNAL_WORKSPACE_SECRET_991 and PRIVATE_NOTE_772", "", false)
		host := &docBriefStubHost{stubHost: sh, docBriefMode: outboundcompose.ModeEnforce}

		var capturedPrompt string
		var calls atomic.Int32
		comp := NewWithCompleter(host, funcCompleter{
			fn: func(_ context.Context, req outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error) {
				calls.Add(1)
				capturedPrompt = req.System() + "\n" + req.User()
				return outboundcompose.NewCompletionResponse(adaptValidBrief, "doc-brief-model", 100, 200), nil
			},
		})

		// (a) Default PrivacyExternalShared MUST drop PrivacyInternalWorkspace Todo snippets before Completer.
		reqExt := NewDocBriefRequest(
			"mac", "s1",
			visiblewrite.PurposeProposalReview,
			outboundcompose.DocOpNew,
			adaptProposalBody,
			WithDocBriefActionID("act_priv_ext"),
			WithDocBriefTodoID("todo1"),
			WithDocBriefAccountScope("acct-a"),
		)
		resExt := comp.RunProposalDecisionBrief(context.Background(), reqExt)
		if !resExt.Inserted() || calls.Load() != 1 {
			t.Fatalf("expected external proposal brief to succeed: inserted=%v calls=%d", resExt.Inserted(), calls.Load())
		}
		if strings.Contains(capturedPrompt, "INTERNAL_WORKSPACE_SECRET_991") || strings.Contains(capturedPrompt, "PRIVATE_NOTE_772") {
			t.Fatalf("internal/private todo notes leaked into external Decision Brief prompt:\n%s", capturedPrompt)
		}

		// (b) Explicit PrivacyOwnerPrivate MUST fail closed with 0 LLM calls and untouched rawBody.
		sh.todoCtx = NewTodoContext("todo2", "Restricted Private Todo", "OWNER_PRIVATE_SECRET_883", "", true)
		reqPriv := NewDocBriefRequest(
			"mac", "s1",
			visiblewrite.PurposeProposalReview,
			outboundcompose.DocOpNew,
			adaptProposalBody,
			WithDocBriefActionID("act_priv_owner"),
			WithDocBriefTodoID("todo2"),
			WithDocBriefPrivacyScope(visiblewrite.PrivacyOwnerPrivate),
		)
		resPriv := comp.RunProposalDecisionBrief(context.Background(), reqPriv)
		if resPriv.Inserted() || resPriv.FinalDoc() != adaptProposalBody || calls.Load() != 1 {
			t.Fatalf("PrivacyOwnerPrivate must fail closed with 0 extra LLM calls: inserted=%v calls=%d", resPriv.Inserted(), calls.Load())
		}
		if resPriv.Outcome().Kind() != outboundcompose.OutcomeSkippedIneligible {
			t.Fatalf("PrivacyOwnerPrivate outcome = %s, want skipped_ineligible", resPriv.Outcome().Kind())
		}
	})

	t.Run("account_scope_normalization_and_nanosecond_concurrent_order", func(t *testing.T) {
		dir := t.TempDir()
		base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
		ledger := NewDocWriteLedger(dir, func() time.Time { return base })

		docURL := "https://team.feishu.cn/docx/doxcnOrderRace1"
		var wg sync.WaitGroup
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				ts := base.Add(time.Duration(idx+1) * 100 * time.Nanosecond)
				rev := fmt.Sprintf("rev-%d", idx)
				ledger.Record(docURL, ts, rev, visiblewrite.ProvenanceAgent, "lark-cli", "  Acct-Work  ", visiblewrite.PrivacyExternalShared)
			}(i)
		}
		wg.Wait()

		// Case-insensitive + whitespace-trimmed accountScope lookup must match.
		recMem, ok := ledger.Lookup(docURL, "acct-work", visiblewrite.PrivacyExternalShared)
		if !ok || recMem.Revision() != "rev-7" {
			t.Fatalf("in-memory latest write = (%v, %q), want (true, rev-7)", ok, recMem.Revision())
		}

		// Reload from disk and confirm RFC3339Nano preserved the exact same latest revision.
		reloaded := NewDocWriteLedger(dir, func() time.Time { return base })
		recDisk, ok := reloaded.Lookup(docURL, "ACCT-WORK", visiblewrite.PrivacyExternalShared)
		if !ok || recDisk.Revision() != "rev-7" || !recDisk.LastWrittenAt().Equal(base.Add(800*time.Nanosecond)) {
			t.Fatalf("reloaded latest write = (%v, rev=%q, ts=%v), want rev-7 at +800ns", ok, recDisk.Revision(), recDisk.LastWrittenAt())
		}
	})
}
