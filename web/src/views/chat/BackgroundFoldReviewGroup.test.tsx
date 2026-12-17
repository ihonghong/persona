// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { currentLanguage, initI18n } from "../../i18n";
import { reset } from "../../lib/store";
import { emptyTaskIndex } from "../../lib/tasks";
import { chatLines } from "../../lib/turns";
import type { Item } from "../../lib/types";
import { completedInternalCardReview } from "../../lib/internal-card-review";
import type { InternalReviewLine } from "../assistant/Handoff";
import { ChatContext } from "./chat-context";
import { BackgroundFoldGroup, summarizeReviewGroup } from "./BackgroundFoldGroup";
import { forgetExpanded } from "./expanded";
import { forgetReveals, revealItem, undoReveals } from "./search-reveal";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
window.matchMedia ??= ((media: string) => ({
  matches: false, media, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false,
})) as typeof window.matchMedia;

const at = (iso: string) => iso;
const reviewInput = (id: string, seq: number, ts: string, source: string): Item => ({
  id, seq, ts, role: "user", kind: "text", client_msg_id: `rev-${seq}`,
  // i18n-ignore: fixed canonical routed-card prompt marker
  text: `请审核这张内部卡片（${source}）。interaction_id=ix_${seq}`,
});
const answer = (id: string, seq: number, ts: string, text: string): Item => ({ id, seq, ts, role: "assistant", kind: "text", text });

function reviewLines(items: Item[]): InternalReviewLine[] {
  return chatLines(items, { main: true, background: true, pushGrading: true })
    .filter((l): l is InternalReviewLine => l.kind === "segment" && completedInternalCardReview(l) !== null);
}

const origLang = currentLanguage();
let host: HTMLDivElement;
let root: Root;

beforeEach(async () => {
  await initI18n("zh-Hans");
  forgetExpanded();
  forgetReveals();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  forgetExpanded();
  forgetReveals();
  reset();
  await initI18n(origLang);
});

function renderGroup(lines: InternalReviewLine[], scope = "mac/s1:") {
  act(() => root.render(
    <ChatContext.Provider value={{ tasks: emptyTaskIndex(), subagents: [], scope }}>
      <BackgroundFoldGroup id={lines[0]!.id} lines={lines} mid="mac" sid="s1" expandFold={async () => {}} />
    </ChatContext.Provider>,
  ));
}

const toggle = () => host.querySelector<HTMLButtonElement>('[data-testid="background-fold-toggle"]')!;

describe("BackgroundFoldGroup rendering aggregated card reviews", () => {
  const twoSame = reviewLines([
    reviewInput("g1-u#0", 1, at("2026-12-10T09:00:00Z"), "agent_permission"),
    answer("g1-a#0", 2, at("2026-12-10T09:00:05Z"), "First review conclusion."),
    reviewInput("g2-u#0", 3, at("2026-12-10T09:10:00Z"), "agent_permission"),
    answer("g2-a#0", 4, at("2026-12-10T09:10:05Z"), "Second review conclusion."),
  ]);
  const mixed = reviewLines([
    reviewInput("m1-u#0", 1, at("2026-12-10T09:00:00Z"), "agent_permission"),
    answer("m1-a#0", 2, at("2026-12-10T09:00:05Z"), "One."),
    reviewInput("m2-u#0", 3, at("2026-12-10T09:10:00Z"), "agent_question"),
    answer("m2-a#0", 4, at("2026-12-10T09:10:05Z"), "Two."),
  ]);

  it("localizes exact count and shared source across zh-Hans, en, ja (pure summary)", async () => {
    expect(summarizeReviewGroup(twoSame)).toBe("已后台审核 2 张卡片（agent_permission）");
    expect(summarizeReviewGroup(mixed)).toBe("已后台审核 2 张卡片");
    await initI18n("en");
    expect(summarizeReviewGroup(twoSame)).toBe("Reviewed 2 background cards (agent_permission)");
    expect(summarizeReviewGroup(mixed)).toBe("Reviewed 2 background cards");
    await initI18n("ja");
    expect(summarizeReviewGroup(twoSame)).toBe("バックグラウンドのカードを 2 枚確認しました（agent_permission）");
    expect(summarizeReviewGroup(mixed)).toBe("バックグラウンドのカードを 2 枚確認しました");
  });

  it("renders the zh summary bar for same-source and mixed runs", () => {
    renderGroup(twoSame);
    expect(toggle().textContent).toContain("已后台审核 2 张卡片（agent_permission）");
    renderGroup(mixed);
    expect(toggle().textContent).toContain("已后台审核 2 张卡片");
  });

  it("is collapsed/lazy with no aria-controls target while closed (Nit)", () => {
    renderGroup(twoSame);
    expect(toggle().getAttribute("aria-expanded")).toBe("false");
    expect(toggle().getAttribute("aria-controls")).toBeNull();
    expect(host.querySelector("[data-background-fold-body]")).toBeNull();
    expect(host.textContent).not.toContain("First review conclusion.");
  });

  it("expands with a valid aria-controls target and reveals the individual SegmentView review bars", async () => {
    renderGroup(twoSame);
    act(() => toggle().click());
    expect(toggle().getAttribute("aria-expanded")).toBe("true");
    const controls = toggle().getAttribute("aria-controls");
    expect(controls).toBeTruthy();
    expect(document.getElementById(controls!)).not.toBeNull();
    expect(host.querySelectorAll("[data-background-fold-item]")).toHaveLength(2);
    const innerBars = host.querySelectorAll("[data-internal-card-review]");
    expect(innerBars).toHaveLength(2);
    expect(innerBars[0]!.getAttribute("data-internal-card-review")).toBe("agent_permission");

    const innerToggle = host.querySelector<HTMLButtonElement>('[data-internal-card-review="agent_permission"] button')!;
    await act(async () => { innerToggle.click(); await vi.dynamicImportSettled(); });
    expect(host.textContent).toContain("First review conclusion.");
  });

  it("auto-expands group and matched nested review on search reveal, then restores on undo", async () => {
    renderGroup(twoSame, "mac/s1:");
    expect(toggle().getAttribute("aria-expanded")).toBe("false");
    act(() => { revealItem("mac/other:", "g2-a#0"); });
    expect(toggle().getAttribute("aria-expanded")).toBe("false");

    await act(async () => { revealItem("mac/s1:", "g2-a#0"); await vi.dynamicImportSettled(); });
    expect(toggle().getAttribute("aria-expanded")).toBe("true");
    expect(host.textContent).toContain("Second review conclusion.");

    act(() => { undoReveals(); });
    expect(toggle().getAttribute("aria-expanded")).toBe("false");
  });
});
