import { describe, expect, it } from "vitest";
import { collectBlockedReviewIds, completedInternalCardReview, distinctReviewSources, isInternalCardReviewLine, parseInternalCardReview } from "./internal-card-review";
import type { ChatLine } from "./turns";

describe("parseInternalCardReview", () => {
  it("detects canonical zh-Hans, en, and ja internal card-review prompts", () => {
    expect(parseInternalCardReview({ text: "请审核这张内部卡片（agent_question）。interaction_id=ix_1" })).toEqual({ source: "agent_question" });
    expect(parseInternalCardReview({ text: "@Persona 请审核这张内部卡片（confirm_outbound）。" })).toEqual({ source: "confirm_outbound" });
    expect(parseInternalCardReview({ text: "Non-owner card (agent_question) routed to you for a decision." })).toEqual({ source: "agent_question" });
    expect(parseInternalCardReview({ text: "Card (agent_question) routed to you for a decision." })).toEqual({ source: "agent_question" });
    expect(parseInternalCardReview({ text: "この内部カード（agent_question）を審査してください。" })).toEqual({ source: "agent_question" });
  });

  it("ignores ordinary user messages", () => {
    expect(parseInternalCardReview({ text: "Please review my PR" })).toBeNull();
    expect(parseInternalCardReview({ text: "" })).toBeNull();
    expect(parseInternalCardReview(undefined)).toBeNull();
  });
});

function reviewSegment(source: string, opts: { live?: boolean; turnContinues?: true; emptyResponse?: true; cut?: true } = {}): ChatLine {
  return {
    kind: "segment",
    id: `seg-${source}`,
    live: opts.live ?? false,
    seg: {
      id: `seg-${source}`,
      steps: [],
      tools: 0,
      thoughts: 0,
      replies: 0,
      folds: [],
      turnContinues: opts.turnContinues,
      emptyResponse: opts.emptyResponse,
      cut: opts.cut,
      user: { id: `u-${source}`, text: `请审核这张内部卡片（${source}）。`, images: [], contexts: [] },
    },
  } as ChatLine;
}

describe("completedInternalCardReview", () => {
  it("returns the source for a settled review segment", () => {
    expect(completedInternalCardReview(reviewSegment("agent_permission"))).toEqual({ source: "agent_permission" });
  });

  it("excludes a live review turn so it stays a visible live row", () => {
    expect(completedInternalCardReview(reviewSegment("agent_question", { live: true }))).toBeNull();
  });

  it("excludes a segment a later turn continues", () => {
    expect(completedInternalCardReview(reviewSegment("confirm_outbound", { turnContinues: true }))).toBeNull();
  });

  it("excludes an unanswered review (emptyResponse) so its Retry affordance stays on the standalone row", () => {
    expect(completedInternalCardReview(reviewSegment("agent_permission", { emptyResponse: true }))).toBeNull();
  });

  it("excludes an interrupted/error-cut review so the retry/error card stays visible", () => {
    expect(completedInternalCardReview(reviewSegment("agent_question", { cut: true }))).toBeNull();
  });

  it("ignores non-segment lines and ordinary segments", () => {
    expect(completedInternalCardReview({ kind: "notice", id: "n", item: {} } as unknown as ChatLine)).toBeNull();
    expect(completedInternalCardReview({
      kind: "segment", id: "s", live: false,
      seg: { id: "s", steps: [], tools: 0, thoughts: 0, replies: 0, folds: [], user: { id: "u", text: "hello", images: [], contexts: [] } },
    } as ChatLine)).toBeNull();
  });
});

describe("isInternalCardReviewLine", () => {
  it("recognizes the review prompt regardless of turn state (nav exclusion)", () => {
    expect(isInternalCardReviewLine(reviewSegment("agent_permission"))).toBe(true);
    expect(isInternalCardReviewLine(reviewSegment("agent_permission", { live: true, emptyResponse: true, cut: true }))).toBe(true);
    expect(isInternalCardReviewLine({ kind: "notice", id: "n", item: {} } as unknown as ChatLine)).toBe(false);
  });
});

describe("distinctReviewSources", () => {
  it("keeps first-seen order and de-duplicates", () => {
    expect(distinctReviewSources([
      { source: "agent_permission" }, { source: "agent_question" }, { source: "agent_permission" },
    ])).toEqual(["agent_permission", "agent_question"]);
  });

  it("drops empty sources", () => {
    expect(distinctReviewSources([{ source: "" }, { source: "x" }])).toEqual(["x"]);
  });
});

describe("collectBlockedReviewIds", () => {
  const rev = (id: string, extra: Record<string, unknown> = {}): ChatLine => ({
    kind: "segment", id, live: false,
    seg: {
      id, steps: [], tools: 0, thoughts: 0, replies: 0, folds: [],
      user: { id: `${id}-u`, text: "请审核这张内部卡片（agent_permission）。", images: [], contexts: [] },
      ...extra,
    },
  } as ChatLine);
  const answered = (id: string) => rev(id, { answer: { id: `${id}-a`, role: "assistant", kind: "text", text: "Done." } });
  const apiError = (id = "err-1"): ChatLine => ({ kind: "apiError", id, item: { id, role: "assistant", kind: "text", text: "API Error: 502" } as never, info: {} as never, count: 1 });
  const errorNotice = (id = "n-err"): ChatLine => ({ kind: "notice", id, item: { id, role: "system", kind: "notice", text: "API Error: 502 bad gateway" } as never });
  const normalAnswer = (id: string): ChatLine => ({ kind: "segment", id, live: false, seg: { id, steps: [], tools: 0, thoughts: 0, replies: 0, folds: [], user: { id: `${id}-u`, text: "next owner question", images: [], contexts: [] } } } as ChatLine);
  const toolReview = (id: string, tool: string, result: Record<string, unknown> | undefined): ChatLine => rev(id, {
    steps: [{
      kind: "tool", id: "t1", images: [],
      use: { id: "tu1", role: "assistant", kind: "tool_use", tool_name: `mcp__persona__${tool}`, tool_input: {} },
      ...(result ? { result: { id: "tr1", role: "user", kind: "tool_result", text: "{}", ...result } } : {}),
    }],
  });

  it("blocks empty/cut/live reviews and reviews directly followed by an apiError", () => {
    const lines = [
      answered("ok1"),
      rev("empty", { emptyResponse: true }),
      rev("cut", { cut: true }),
      rev("errRev"), apiError(),
      rev("noticeRev"), errorNotice(),
      answered("ok2"),
    ];
    expect([...collectBlockedReviewIds(lines)].sort()).toEqual(["cut", "empty", "errRev", "noticeRev"]);
  });

  it("does not block a clean answered review whose following line is the next turn's segment", () => {
    const lines = [answered("r1"), normalAnswer("next"), rev("r2")];
    // r1 has an answer; the next-turn segment boundary stops error adjacency. r2 is bare/unclosed -> blocked.
    expect(collectBlockedReviewIds(lines)).toEqual(new Set(["r2"]));
  });

  it("blocks a review followed by an error notice before the next turn", () => {
    const lines = [answered("r1"), errorNotice()];
    expect(collectBlockedReviewIds(lines)).toEqual(new Set(["r1"]));
  });

  it("blocks an unanswered review without closure in any host state", () => {
    const blocked = collectBlockedReviewIds([answered("answered"), rev("unresolved")]);
    expect(blocked.has("unresolved")).toBe(true);
    expect(blocked.has("answered")).toBe(false);
  });

  it("keeps a silent review completed by a successful terminal review tool", () => {
    for (const tool of ["interaction_answer", "supervision_finish", "task_review"]) {
      const blocked = collectBlockedReviewIds([toolReview(`silent-${tool}`, tool, { is_error: false })]);
      expect(blocked.has(`silent-${tool}`)).toBe(false);
    }
  });

  it("does not treat an explicit no-op supervision_finish receipt as closure", () => {
    // The server's no-hold receipt is non-error but records no disposition: `{"ok":true,"noop":true}`.
    const noop = { is_error: false, text: JSON.stringify({ ok: true, noop: true, message: "no finish disposition needed" }) };
    const id = "noop-finish";
    expect(collectBlockedReviewIds([toolReview(id, "supervision_finish", noop)]).has(id)).toBe(true);
    // A normal non-noop successful silent finish still closes.
    expect(collectBlockedReviewIds([toolReview("real-finish", "supervision_finish", { is_error: false, text: '{"ok":true}' })]).has("real-finish")).toBe(false);
  });

  it("keeps the review blocked when a failed or missing interaction_answer is followed by a no-op finish", () => {
    const noopResult = { id: "tr-finish", seq: 4, role: "user" as const, kind: "tool_result" as const, text: JSON.stringify({ ok: true, noop: true }) };
    const failedInteraction = {
      kind: "tool" as const, id: "t1", images: [],
      use: { id: "tu1", seq: 2, role: "assistant" as const, kind: "tool_use" as const, tool_use_id: "c1", tool_name: "mcp__persona__interaction_answer", tool_input: {} },
      result: { id: "tr1", seq: 3, role: "user" as const, kind: "tool_result" as const, tool_use_id: "c1", text: "answer failed", is_error: true },
    };
    const noopFinishStep = {
      kind: "tool" as const, id: "t2", images: [],
      use: { id: "tu2", seq: 3, role: "assistant" as const, kind: "tool_use" as const, tool_use_id: "c2", tool_name: "mcp__persona__supervision_finish", tool_input: {} },
      result: noopResult,
    };
    const afterFailed = rev("noop-after-failed", { steps: [failedInteraction, noopFinishStep] });
    expect(collectBlockedReviewIds([afterFailed]).has("noop-after-failed")).toBe(true);

    // interaction_answer called with no receipt at all, then the no-op finish.
    const missingInteraction = { ...failedInteraction, result: undefined };
    const afterMissing = rev("noop-after-missing", { steps: [missingInteraction, noopFinishStep] });
    expect(collectBlockedReviewIds([afterMissing]).has("noop-after-missing")).toBe(true);
  });

  it("does not treat system-role text promoted to answer as a real reply", () => {
    const systemAnswer = (id: string, extra: Record<string, unknown> = {}) => rev(id, {
      answer: { id: `${id}-sys`, seq: 9, role: "system", kind: "text", text: "Internal status note" },
      ...extra,
    });
    expect(collectBlockedReviewIds([systemAnswer("system-only")]).has("system-only")).toBe(true);

    // System text after a failed interaction_answer must still not close the turn.
    const afterFailedTool = systemAnswer("system-after-failed", {
      steps: [{
        kind: "tool", id: "t1", images: [],
        use: { id: "tu1", seq: 2, role: "assistant", kind: "tool_use", tool_name: "mcp__persona__interaction_answer", tool_input: {} },
        result: { id: "tr1", seq: 3, role: "user", kind: "tool_result", text: "boom", is_error: true },
      }],
    });
    expect(collectBlockedReviewIds([afterFailedTool]).has("system-after-failed")).toBe(true);
  });

  it("blocks a terminal review tool whose receipt is an error for every tool", () => {
    for (const tool of ["interaction_answer", "supervision_finish", "task_review"]) {
      const id = `bad-${tool}`;
      const blocked = collectBlockedReviewIds([toolReview(id, tool, { is_error: true })]);
      expect(blocked.has(id)).toBe(true);
    }
  });

  it("blocks an idle supervision_finish tool call with no receipt (no positive closure)", () => {
    const blocked = collectBlockedReviewIds([toolReview("no-receipt", "supervision_finish", undefined)]);
    expect(blocked.has("no-receipt")).toBe(true);
  });

  it("does not treat pre-tool progress text as closure when the terminal tool fails or has no receipt", () => {
    // The progress text is promoted to seg.answer but sits BEFORE the terminal tool (lower seq). For each of the 3
    // tools and both unresolved receipt states (error / missing), the review must stay blocked.
    for (const tool of ["interaction_answer", "supervision_finish", "task_review"]) {
      for (const state of ["error", "missing"] as const) {
        const id = `progress-${tool}-${state}`;
        const step: Record<string, unknown> = {
          kind: "tool", id: "t1", images: [],
          use: { id: "tu1", seq: 2, role: "assistant", kind: "tool_use", tool_name: `mcp__persona__${tool}`, tool_input: {} },
        };
        if (state === "error") step.result = { id: "tr1", seq: 3, role: "user", kind: "tool_result", text: "boom", is_error: true };
        const line = rev(id, {
          answer: { id: "progress", seq: 1, role: "assistant", kind: "text", text: "Let me check that card…" },
          steps: [step],
        });
        const blocked = collectBlockedReviewIds([line]);
        expect(blocked.has(id), `${tool}/${state}`).toBe(true);
      }
    }
  });

  it("accepts a genuine final reply after an unresolved terminal tool", () => {
    // Terminal tool failed, but a real final reply follows it (higher seq): the turn did close with text.
    const line = rev("final-after-tool", {
      answer: { id: "final", seq: 4, role: "assistant", kind: "text", text: "Decision recorded." },
      steps: [{
        kind: "tool", id: "t1", images: [],
        use: { id: "tu1", seq: 2, role: "assistant", kind: "tool_use", tool_name: "mcp__persona__task_review", tool_input: {} },
        result: { id: "tr1", seq: 3, role: "user", kind: "tool_result", text: "boom", is_error: true },
      }],
    });
    expect(collectBlockedReviewIds([line]).has("final-after-tool")).toBe(false);
  });

  it("blocks the stateUnknown/compactingTail shape: no emptyResponse marker and no closure", () => {
    // turnLines suppresses emptyResponse in those states, so the segment is marker-free but still unanswered.
    const blocked = collectBlockedReviewIds([rev("suppressed")]);
    expect(blocked.has("suppressed")).toBe(true);
  });

  it("does not treat narration / heartbeat-quiet promoted text as a closing reply", () => {
    for (const flag of ["narration", "codex_heartbeat_quiet"] as const) {
      const id = `narration-${flag}`;
      const line = rev(id, {
        // The narration sits after the failed tool (high seq) but is not a real answer.
        answer: { id: "n", seq: 9, role: "assistant", kind: "text", text: "…", [flag]: true },
        steps: [{
          kind: "tool", id: "t1", images: [],
          use: { id: "tu1", seq: 2, role: "assistant", kind: "tool_use", tool_name: "mcp__persona__supervision_finish", tool_input: {} },
          result: { id: "tr1", seq: 3, role: "user", kind: "tool_result", text: "boom", is_error: true },
        }],
      });
      expect(collectBlockedReviewIds([line]).has(id), flag).toBe(true);
    }
  });

  it("uses the global max seq across out-of-order unresolved parallel terminal tools", () => {
    // Two parallel calls: call2 (use seq5) fails receipt at seq6; an intermediate text is promoted at seq7;
    // call1 (use seq4) only gets its failure receipt at seq8, AFTER the text. The text must not close the turn.
    const parallelSteps = [
      {
        kind: "tool" as const, id: "t1", images: [],
        use: { id: "tu1", seq: 4, role: "assistant" as const, kind: "tool_use" as const, tool_use_id: "c1", tool_name: "mcp__persona__interaction_answer", tool_input: {} },
        result: { id: "tr1", seq: 8, role: "user" as const, kind: "tool_result" as const, tool_use_id: "c1", text: "boom", is_error: true },
      },
      {
        kind: "tool" as const, id: "t2", images: [],
        use: { id: "tu2", seq: 5, role: "assistant" as const, kind: "tool_use" as const, tool_use_id: "c2", tool_name: "mcp__persona__task_review", tool_input: {} },
        result: { id: "tr2", seq: 6, role: "user" as const, kind: "tool_result" as const, tool_use_id: "c2", text: "boom", is_error: true },
      },
    ];
    const line = rev("out-of-order", {
      answer: { id: "mid", seq: 7, role: "assistant", kind: "text", text: "Working on it…" },
      steps: parallelSteps,
    });
    expect(collectBlockedReviewIds([line]).has("out-of-order")).toBe(true);

    // A real final reply after the global max (seq 9 > 8) does close it.
    const closed = rev("after-global-max", {
      answer: { id: "final", seq: 9, role: "assistant", kind: "text", text: "Done." },
      steps: parallelSteps,
    });
    expect(collectBlockedReviewIds([closed]).has("after-global-max")).toBe(false);
  });
});
