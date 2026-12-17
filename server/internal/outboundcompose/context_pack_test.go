package outboundcompose

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/visiblewrite"
)

func TestFilterSnippetsPrivacyScopeMatrix(t *testing.T) {
	scopes := []visiblewrite.PrivacyScope{
		visiblewrite.PrivacyOwnerPrivate,
		visiblewrite.PrivacyInternalWorkspace,
		visiblewrite.PrivacyExternalShared,
		visiblewrite.PrivacyPublic,
	}

	// Order of restrictiveness: OwnerPrivate > InternalWorkspace > ExternalShared > Public.
	// A snippet with scope S is allowed into target T iff !S.IsMoreRestrictiveThan(T).
	for si, srcScope := range scopes {
		for ti, dstScope := range scopes {
			wantAllowed := si >= ti
			snip := NewContextSnippet(
				SourceTodoNotes,
				"SyncWorker clamps negative batch sizes to zero",
				srcScope,
				"acct-work",
				visiblewrite.ProvenanceAgent,
			)
			allowed, filtered := FilterSnippets([]ContextSnippet{snip}, dstScope, "acct-work")
			if wantAllowed {
				if len(allowed) != 1 || filtered != 0 {
					t.Errorf("src=%s dst=%s: got allowed=%d filtered=%d, want 1/0", srcScope, dstScope, len(allowed), filtered)
				}
			} else {
				if len(allowed) != 0 || filtered != 1 {
					t.Errorf("src=%s dst=%s: got allowed=%d filtered=%d, want 0/1 (fail-closed violation)", srcScope, dstScope, len(allowed), filtered)
				}
			}
		}
	}
}

func TestFilterSnippetsFailClosedInvalidScopeAndAccountIsolation(t *testing.T) {
	validSnippet := NewContextSnippet(
		SourceProjectMemory,
		"BatchExporter drops rows when cursor is empty",
		visiblewrite.PrivacyInternalWorkspace,
		"acct-alpha",
		visiblewrite.ProvenanceAgent,
	)
	invalidScopeSnippet := NewContextSnippet(
		SourceProjectMemory,
		"Unclassified note",
		visiblewrite.PrivacyScope{},
		"acct-alpha",
		visiblewrite.ProvenanceAgent,
	)
	unscopedSnippet := NewContextSnippet(
		SourceProjectSummary,
		"Shared workspace summary without account pin",
		visiblewrite.PrivacyInternalWorkspace,
		"",
		visiblewrite.ProvenanceAgent,
	)

	// 1. Invalid target scope rejects everything fail-closed.
	allowed, filtered := FilterSnippets([]ContextSnippet{validSnippet, unscopedSnippet}, visiblewrite.PrivacyScope{}, "acct-alpha")
	if len(allowed) != 0 || filtered != 2 {
		t.Fatalf("invalid target scope: got allowed=%d filtered=%d, want 0/2", len(allowed), filtered)
	}

	// 2. Invalid snippet scope rejected.
	allowed, filtered = FilterSnippets([]ContextSnippet{invalidScopeSnippet, validSnippet}, visiblewrite.PrivacyInternalWorkspace, "acct-alpha")
	if len(allowed) != 1 || filtered != 1 {
		t.Fatalf("invalid snippet scope: got allowed=%d filtered=%d, want 1/1", len(allowed), filtered)
	}

	// 3. Account mismatch rejected; empty target account rejects scoped snippet.
	allowed, filtered = FilterSnippets([]ContextSnippet{validSnippet}, visiblewrite.PrivacyInternalWorkspace, "acct-beta")
	if len(allowed) != 0 || filtered != 1 {
		t.Fatalf("cross-account leak: got allowed=%d filtered=%d, want 0/1", len(allowed), filtered)
	}
	allowed, filtered = FilterSnippets([]ContextSnippet{validSnippet}, visiblewrite.PrivacyInternalWorkspace, "")
	if len(allowed) != 0 || filtered != 1 {
		t.Fatalf("empty target account with scoped snippet: got allowed=%d filtered=%d, want 0/1", len(allowed), filtered)
	}

	// 4. Case-insensitive account match succeeds; unscoped non-public snippet is REJECTED on scoped sends (fail-closed I6),
	//    allowed only on unscoped workspace sends or when marked PrivacyPublic.
	publicUnscoped := NewContextSnippet(
		SourceProjectSummary,
		"Public release notes available to all audiences",
		visiblewrite.PrivacyPublic,
		"",
		visiblewrite.ProvenanceAgent,
	)
	invalidSourceSnippet := NewContextSnippet(
		SnippetSource{},
		"Missing source enum snippet",
		visiblewrite.PrivacyPublic,
		"",
		visiblewrite.ProvenanceAgent,
	)
	allowed, filtered = FilterSnippets([]ContextSnippet{validSnippet, unscopedSnippet, publicUnscoped, invalidSourceSnippet}, visiblewrite.PrivacyInternalWorkspace, "ACCT-ALPHA")
	if len(allowed) != 2 || filtered != 2 {
		t.Fatalf("scoped target with matching + unscoped-internal + public + invalid-source: got allowed=%d filtered=%d, want 2/2", len(allowed), filtered)
	}
	// On unscoped workspace target (targetAccountScope == ""), unscoped workspace snippet is allowed.
	allowed, filtered = FilterSnippets([]ContextSnippet{unscopedSnippet}, visiblewrite.PrivacyInternalWorkspace, "")
	if len(allowed) != 1 || filtered != 0 {
		t.Fatalf("unscoped workspace send: got allowed=%d filtered=%d, want 1/0", len(allowed), filtered)
	}
}

func TestFilterSnippetsDropsInternalWorkspaceForExternalSharedRegardlessOfAccount(t *testing.T) {
	unscopedTodo := NewContextSnippet(
		SourceTodoNotes,
		"Internal todo note without account scope",
		visiblewrite.PrivacyInternalWorkspace,
		"",
		visiblewrite.ProvenanceAgent,
	)
	unscopedProject := NewContextSnippet(
		SourceProjectMemory,
		"Internal project memory without account scope",
		visiblewrite.PrivacyInternalWorkspace,
		"",
		visiblewrite.ProvenanceAgent,
	)
	scopedProject := NewContextSnippet(
		SourceProjectSummary,
		"Internal project summary tagged with account",
		visiblewrite.PrivacyInternalWorkspace,
		"acct-work",
		visiblewrite.ProvenanceAgent,
	)
	sameThreadExternal := NewContextSnippet(
		SourceThreadHistory,
		"Same-thread incoming message in external_shared group",
		visiblewrite.PrivacyExternalShared,
		"",
		visiblewrite.ProvenanceHuman,
	)
	publicSnippet := NewContextSnippet(
		SourceProjectSummary,
		"Public changelog note",
		visiblewrite.PrivacyPublic,
		"",
		visiblewrite.ProvenanceAgent,
	)

	// Empty targetAccountScope (e.g. Lark group with empty SourceAccount): all internal_workspace snippets dropped!
	allowed, filtered := FilterSnippets(
		[]ContextSnippet{unscopedTodo, unscopedProject, scopedProject, sameThreadExternal, publicSnippet},
		visiblewrite.PrivacyExternalShared,
		"",
	)
	if len(allowed) != 2 || filtered != 3 {
		t.Fatalf("external_shared with empty account: got allowed=%d filtered=%d, want 2/3", len(allowed), filtered)
	}
	for _, s := range allowed {
		if s.Scope().IsMoreRestrictiveThan(visiblewrite.PrivacyExternalShared) {
			t.Fatalf("internal snippet leaked into external_shared: %+v", s)
		}
	}

	// Non-empty targetAccountScope: all internal_workspace snippets (scoped or unscoped) STILL dropped!
	allowed, filtered = FilterSnippets(
		[]ContextSnippet{unscopedTodo, unscopedProject, scopedProject, publicSnippet},
		visiblewrite.PrivacyExternalShared,
		"acct-work",
	)
	if len(allowed) != 1 || filtered != 3 {
		t.Fatalf("external_shared with populated account: got allowed=%d filtered=%d, want 1/3", len(allowed), filtered)
	}
	if allowed[0].Scope() != visiblewrite.PrivacyPublic {
		t.Fatalf("expected only PrivacyPublic snippet retained, got %s", allowed[0].Scope())
	}
}

func TestSanitizeSnippetTextStripsInternalIDsHostPathsAndTruncates(t *testing.T) {
	raw := "Ref todo_9a8b7c and ix_12345 in sess_alpha-9 (act_001) at /Users/alice/文档/机密.md, /users/lower/x.txt, /home/bob/app.py, /var/log/svc.log, /tmp/scratch/out.log, ~/secret/key.pem, C:\\Users\\carol\\secret.txt, D:/work/priv.go, and \\\\filesrv\\share\\priv.doc — BatchWriter handles retries cleanly.\n\n  " + strings.Repeat("细节说明", 80)
	got := SanitizeSnippetText(raw, MaxSnippetRunes)

	for _, forbidden := range []string{
		"todo_9a8b7c", "ix_12345", "sess_alpha-9", "act_001",
		"/Users/alice", "机密.md", "/users/lower", "/home/bob", "/var/log", "/tmp/scratch",
		"~/secret", `C:\Users\carol`, "D:/work/priv.go", `\\filesrv\share`,
	} {
		if strings.Contains(got, forbidden) {
			t.Errorf("sanitized snippet still contains %q: %q", forbidden, got)
		}
	}
	if !strings.Contains(got, "BatchWriter") {
		t.Errorf("expected technical symbol BatchWriter preserved, got %q", got)
	}
	if n := utf8.RuneCountInString(got); n > MaxSnippetRunes {
		t.Errorf("rune count = %d, want <= %d", n, MaxSnippetRunes)
	}
	if !strings.HasSuffix(got, "…") {
		t.Errorf("expected truncated snippet to end with ellipsis, got %q", got)
	}
}

func TestDetectColdStart(t *testing.T) {
	cases := []struct {
		name     string
		draft    string
		entities []string
		recent   []string
		wantCold bool
	}{
		{
			name:     "technical symbol absent from recent 14d thread triggers cold start",
			draft:    "SyncWorker 已经修复了 retry_limit=0 的边界问题",
			recent:   []string{"下午三点开周会", "好的收到"},
			wantCold: true,
		},
		{
			name:     "technical symbol present in recent human thread is warm",
			draft:    "SyncWorker 已经修复了 retry_limit=0 的边界问题",
			recent:   []string{"昨天 SyncWorker 在重跑时卡住了"},
			wantCold: false,
		},
		{
			name:     "entity label present in recent human thread is warm",
			draft:    "这个指标口径我已经核对好了",
			entities: []string{"订单对账服务"},
			recent:   []string{"订单对账服务今天的数据看着偏低"},
			wantCold: false,
		},
		{
			name:     "entity label absent and empty human history is cold",
			draft:    "这个指标口径我已经核对好了",
			entities: []string{"订单对账服务"},
			recent:   nil,
			wantCold: true,
		},
		{
			name:     "short ASCII token requires boundary match",
			draft:    "已升级到 v2 接口",
			recent:   []string{"dev2server 已经重启"},
			wantCold: true,
		},
		{
			name:     "no technical symbols or entity labels is not cold start",
			draft:    "下午有空吗，我们聊一下排期",
			recent:   nil,
			wantCold: false,
		},
		{
			name:     "numbered list items do not falsely mark cold start as warm",
			draft:    "1. SyncWorker 已修复 2. 请确认回归",
			recent:   []string{"1. 今天先同步一下进度"},
			wantCold: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := DetectColdStart(tc.draft, tc.entities, tc.recent); got != tc.wantCold {
				t.Fatalf("DetectColdStart() = %v, want %v", got, tc.wantCold)
			}
		})
	}
}

func TestBuildContextPackDropsOutOfScopeBeforeDialectDetection(t *testing.T) {
	privateDialect := NewContextSnippet(
		SourceTodoNotes,
		"钳零收：当配额为负数时强制把限额截断为0并提前结束循环",
		visiblewrite.PrivacyOwnerPrivate,
		"acct-work",
		visiblewrite.ProvenanceAgent,
	)
	inScopeSnippet := NewContextSnippet(
		SourceProjectMemory,
		"BatchRunner 会在失败后自动回退到单条处理",
		visiblewrite.PrivacyInternalWorkspace,
		"acct-work",
		visiblewrite.ProvenanceAgent,
	)
	pack := BuildContextPack(
		"这里走了钳零收，BatchRunner 没报错",
		visiblewrite.PrivacyInternalWorkspace,
		"acct-work",
		[]ContextSnippet{privateDialect, inScopeSnippet},
		nil,
		nil,
		WithRecipientCount(4),
	)
	if pack.FilteredSnippetCount() != 1 {
		t.Fatalf("FilteredSnippetCount = %d, want 1", pack.FilteredSnippetCount())
	}
	if len(pack.DialectHits()) != 0 {
		t.Fatalf("private snippet leaked into DialectHits: %+v", pack.DialectHits())
	}
	if !pack.IsGroup() {
		t.Fatal("expected IsGroup=true when RecipientCount >= 3")
	}
	for _, sn := range pack.Snippets() {
		if strings.Contains(sn.Text(), "钳零收") {
			t.Fatalf("private snippet leaked into ContextPack: %q", sn.Text())
		}
	}
}

func TestBuildContextPackPrioritizesDialectSnippetsAndIncludesInAllowedTexts(t *testing.T) {
	raw := make([]ContextSnippet, 0, 20)
	for i := 0; i < 15; i++ {
		raw = append(raw, NewContextSnippet(
			SourceProjectMemory,
			"SyncWorker 常规说明项 "+strings.Repeat("甲", i+1),
			visiblewrite.PrivacyInternalWorkspace,
			"acct-work",
			visiblewrite.ProvenanceAgent,
		))
	}
	dialectSnippet := NewContextSnippet(
		SourceTodoNotes,
		"钳零收：当配额为负数时按0封顶，相关开关名为 quota_floor_zero",
		visiblewrite.PrivacyInternalWorkspace,
		"acct-work",
		visiblewrite.ProvenanceAgent,
	)
	raw = append(raw, dialectSnippet)

	pack := BuildContextPack(
		"SyncWorker 这里命中了钳零收。",
		visiblewrite.PrivacyInternalWorkspace,
		"acct-work",
		raw,
		nil,
		nil,
	)
	if len(pack.Snippets()) != maxContextPackSnippets {
		t.Fatalf("len(Snippets) = %d, want %d", len(pack.Snippets()), maxContextPackSnippets)
	}
	if !strings.Contains(pack.Snippets()[0].Text(), "钳零收") {
		t.Fatalf("expected dialect snippet prioritized first, got %q", pack.Snippets()[0].Text())
	}
	allowedTexts := strings.Join(pack.AllowedSnippetTexts(), "\n")
	if !strings.Contains(allowedTexts, "quota_floor_zero") {
		t.Fatalf("expected dialect snippet text in AllowedSnippetTexts(), got %q", allowedTexts)
	}
}

func FuzzFilterSnippets(f *testing.F) {
	f.Add("todo_123 /Users/test/a.go normal text", uint8(1), uint8(2), "acct-a", "acct-b")
	f.Add("C:\\Temp\\file.log ix_999 sess_abc", uint8(3), uint8(3), "acct-a", "acct-a")
	f.Add(strings.Repeat("甲乙丙丁", 90), uint8(2), uint8(4), "", "acct-a")

	scopes := []visiblewrite.PrivacyScope{
		{},
		visiblewrite.PrivacyOwnerPrivate,
		visiblewrite.PrivacyInternalWorkspace,
		visiblewrite.PrivacyExternalShared,
		visiblewrite.PrivacyPublic,
	}

	f.Fuzz(func(t *testing.T, text string, srcIdx, dstIdx uint8, srcAcct, dstAcct string) {
		srcScope := scopes[int(srcIdx)%len(scopes)]
		dstScope := scopes[int(dstIdx)%len(scopes)]
		sn := NewContextSnippet(SourceTodoNotes, text, srcScope, srcAcct, visiblewrite.ProvenanceAgent)
		allowed, _ := FilterSnippets([]ContextSnippet{sn}, dstScope, dstAcct)
		for _, out := range allowed {
			if !dstScope.Valid() || !out.Scope().Valid() {
				t.Fatalf("allowed snippet with invalid scope: src=%v dst=%v", out.Scope(), dstScope)
			}
			if out.Scope().IsMoreRestrictiveThan(dstScope) {
				t.Fatalf("privacy leak: src=%s allowed into dst=%s", out.Scope(), dstScope)
			}
			if out.AccountScope() != "" && !strings.EqualFold(out.AccountScope(), strings.TrimSpace(dstAcct)) {
				t.Fatalf("account leak: srcAcct=%q allowed into dstAcct=%q", out.AccountScope(), dstAcct)
			}
			if strings.TrimSpace(dstAcct) != "" && out.Scope() != visiblewrite.PrivacyPublic && out.AccountScope() == "" {
				t.Fatalf("unscoped non-public snippet allowed into scoped target %q", dstAcct)
			}
			if utf8.RuneCountInString(out.Text()) > MaxSnippetRunes {
				t.Fatalf("snippet exceeds %d runes: %d", MaxSnippetRunes, utf8.RuneCountInString(out.Text()))
			}
		}
	})
}
