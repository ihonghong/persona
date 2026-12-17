package outboundcompose

import (
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/visiblewrite"
)

func TestDetectAgentDialectSyntheticCases(t *testing.T) {
	agentSnippets := []ContextSnippet{
		NewContextSnippet(
			SourceTodoNotes,
			"钳零收：当配额计算结果小于0时直接按0封顶并提前结束批处理",
			visiblewrite.PrivacyInternalWorkspace,
			"acct-1",
			visiblewrite.ProvenanceAgent,
		),
		NewContextSnippet(
			SourceProjectMemory,
			"判不等：新旧规则引擎返回字段数量不一致时判定为校验失败",
			visiblewrite.PrivacyInternalWorkspace,
			"acct-1",
			visiblewrite.ProvenanceAgent,
		),
		NewContextSnippet(
			SourceProjectSummary,
			"伪绿：监控面板展示成功但下游消息实际上未落盘",
			visiblewrite.PrivacyInternalWorkspace,
			"acct-1",
			visiblewrite.ProvenanceAgent,
		),
		NewContextSnippet(
			SourceTodoNotes,
			"静默丢批：批量同步超时后直接跳过整批记录且不产生错误日志",
			visiblewrite.PrivacyInternalWorkspace,
			"acct-1",
			visiblewrite.ProvenanceAgent,
		),
	}

	draft := "这次回放命中了钳零收，且比对阶段触发判不等；日报显示伪绿是因为底层出现静默丢批。整体来看问题排查已完成。"
	hits := DetectAgentDialect(draft, agentSnippets, nil)

	hitByTerm := make(map[string]DialectHit, len(hits))
	for _, h := range hits {
		hitByTerm[h.Term()] = h
	}
	for _, wantTerm := range []string{"钳零收", "判不等", "伪绿", "静默丢批"} {
		h, ok := hitByTerm[wantTerm]
		if !ok {
			t.Errorf("expected agent dialect term %q to be detected; got hits=%v", wantTerm, hitTerms(hits))
			continue
		}
		if h.Snippet() == "" || utf8.RuneCountInString(h.Snippet()) > MaxSnippetRunes {
			t.Errorf("hit %q invalid snippet len=%d", wantTerm, utf8.RuneCountInString(h.Snippet()))
		}
	}
	// Common everyday Chinese phrases in L must NEVER be flagged even if present in A.
	for _, common := range []string{"整体来看", "问题排查", "已完成"} {
		if _, bad := hitByTerm[common]; bad {
			t.Errorf("common Chinese phrase %q falsely flagged as agent dialect", common)
		}
	}
}

func TestDetectAgentDialectHumanCorpusAndProvenanceExclusions(t *testing.T) {
	agentSnippets := []ContextSnippet{
		NewContextSnippet(
			SourceTodoNotes,
			"钳零收：当配额小于0时按0封顶；判不等：字段不匹配即失败",
			visiblewrite.PrivacyInternalWorkspace,
			"acct-1",
			visiblewrite.ProvenanceAgent,
		),
		// Human-authored snippet must NOT be part of Agent corpus A.
		NewContextSnippet(
			SourceProjectMemory,
			"手写黑话：仅人工笔记使用的表达",
			visiblewrite.PrivacyInternalWorkspace,
			"acct-1",
			visiblewrite.ProvenanceHuman,
		),
	}
	// Human used "钳零收" in the thread -> in H, so NOT agent dialect.
	humanCorpus := []string{"我昨天排查的时候也叫它钳零收，你确认下边界条件"}
	draft := "这里触发了钳零收和判不等，顺便核对下手写黑话。"
	hits := DetectAgentDialect(draft, agentSnippets, humanCorpus)

	terms := hitTerms(hits)
	if len(terms) != 1 || terms[0] != "判不等" {
		t.Fatalf("got dialect hits %v, want only [判不等]", terms)
	}
}

func TestDetectAgentDialectIgnoresCodeURLsPlaceholdersAndDeduplicatesSubgrams(t *testing.T) {
	agentSnippets := []ContextSnippet{
		NewContextSnippet(
			SourceTodoNotes,
			"静默丢批：整批跳过不报错",
			visiblewrite.PrivacyInternalWorkspace,
			"acct-1",
			visiblewrite.ProvenanceAgent,
		),
	}

	// Only inside code fence / inline code / placeholder -> zero hits.
	codeOnlyDraft := "```txt\n静默丢批\n```\n查看 `静默丢批` 和 ⟦r1⟧ 以及 https://example.com/静默丢批"
	if hits := DetectAgentDialect(codeOnlyDraft, agentSnippets, nil); len(hits) != 0 {
		t.Fatalf("expected 0 hits inside code/URL/placeholder, got %v", hitTerms(hits))
	}

	// In prose, "静默丢批" (4-char) must deduplicate over overlapping 3-char subgrams ("静默丢", "默丢批").
	proseDraft := "下游出现了静默丢批现象"
	hits := DetectAgentDialect(proseDraft, agentSnippets, nil)
	if len(hits) != 1 || hits[0].Term() != "静默丢批" {
		t.Fatalf("expected single deduped 4-char hit [静默丢批], got %v", hitTerms(hits))
	}
}

func TestDetectAgentDialectTildePrefixAndEmbeddedTwoCharTerm(t *testing.T) {
	// Lines starting with "~" or "~~" must NOT open a fenced code block and swallow subsequent prose!
	agentSnippets := []ContextSnippet{
		NewContextSnippet(
			SourceTodoNotes,
			"这次回归属于伪绿现象，实际接口超时未落盘；下游也会出现静默丢批问题",
			visiblewrite.PrivacyInternalWorkspace,
			"acct-1",
			visiblewrite.ProvenanceAgent,
		),
	}
	draft := "~10分钟后同步\n~~旧方案~~\n刚才跑通的其实是伪绿，而且底层还有静默丢批。"
	hits := DetectAgentDialect(draft, agentSnippets, nil)
	got := hitTerms(hits)
	hasFakeGreen, hasSilentDrop := false, false
	for _, term := range got {
		if term == "伪绿" {
			hasFakeGreen = true
		}
		if term == "静默丢批" {
			hasSilentDrop = true
		}
	}
	if !hasFakeGreen || !hasSilentDrop {
		t.Fatalf("expected tilde-prefixed prose to still detect [伪绿, 静默丢批], got %v", got)
	}
}

func TestCommonChineseLexiconIntegrity(t *testing.T) {
	lex := commonChineseLexicon()
	if len(lex) < 1500 || len(lex) > 5000 {
		t.Fatalf("expected compact lexicon size in [1500, 5000], got %d", len(lex))
	}
	for _, want := range []string{"上下文", "一致性", "问题排查", "灰度发布", "基本完成", "一劳永逸"} {
		if !IsCommonChineseTerm(want) {
			t.Errorf("expected everyday term %q in lexicon", want)
		}
	}
	for _, dialect := range []string{"钳零收", "判不等", "伪绿", "静默丢批"} {
		if IsCommonChineseTerm(dialect) {
			t.Errorf("synthetic agent dialect %q must not be in common lexicon", dialect)
		}
	}
	for term := range lex {
		n := utf8.RuneCountInString(term)
		if n < 2 || n > 4 {
			t.Fatalf("lexicon entry %q has invalid rune len %d", term, n)
		}
		for _, r := range term {
			if !unicode.Is(unicode.Han, r) {
				t.Fatalf("lexicon entry %q contains non-Han rune %q", term, r)
			}
		}
	}
	if strings.Contains(zhCommonLexiconRaw, "http://") || strings.Contains(zhCommonLexiconRaw, "https://") {
		t.Fatal("lexicon file must not contain URLs")
	}
}

func hitTerms(hits []DialectHit) []string {
	out := make([]string, len(hits))
	for i, h := range hits {
		out[i] = h.Term()
	}
	return out
}
