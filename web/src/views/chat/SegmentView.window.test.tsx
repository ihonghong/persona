// @vitest-environment jsdom
// SegmentView always draws its full mounted body: the chat's bidirectional virtualizer owns whether the exchange is in
// the DOM (ChatView), so there is no one-way IntersectionObserver gate left inside the segment.
import { act, type ReactNode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import * as api from "../../lib/api";
import { emptyTaskIndex } from "../../lib/tasks";
import { chatLines, type Segment } from "../../lib/turns";
import type { Item } from "../../lib/types";
import { ChatContext } from "./chat-context";
import { SegmentView } from "./SegmentView";

vi.mock("../../ui/MarkdownOnDemand", () => ({ MarkdownOnDemand: ({ text }: { text: string }) => <div data-markdown>{text}</div> }));
vi.mock("./MessageActions", () => ({ MessageActions: ({ children }: { children?: ReactNode }) => <>{children}</> }));
vi.mock("./LazyFileCards", () => ({ LazyFileCards: () => null, LazyReplyFiles: () => null }));
vi.mock("./LazyTurnExtras", () => ({ LazyTurnImages: () => null, LazyReplyPorts: () => null, LazyTurnChanges: () => null }));
vi.mock("../../lib/message-send", async (importOriginal) => ({ ...await importOriginal<typeof import("../../lib/message-send")>(), useMessageFeedback: () => "" }));

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

class FakeIntersectionObserver {
  static all: FakeIntersectionObserver[] = [];
  readonly observed = new Set<Element>();
  disconnected = false;
  constructor(_callback: IntersectionObserverCallback, readonly options?: IntersectionObserverInit) {
    FakeIntersectionObserver.all.push(this);
  }
  observe(el: Element) { this.observed.add(el); }
  unobserve(el: Element) { this.observed.delete(el); }
  disconnect() { this.disconnected = true; this.observed.clear(); }
}

function segment(work: Item[] = []): Segment {
  const items: Item[] = [
    { id: "u1#0", seq: 1, role: "user", kind: "text", text: "Find the synthetic question" },
    ...work,
    { id: "a2#0", seq: 2 + work.length, role: "assistant", kind: "text", text: "The **synthetic answer** is ready." },
  ];
  const line = chatLines(items).find((l) => l.kind === "segment");
  if (!line || line.kind !== "segment") throw new Error("fixture has no exchange");
  return line.seg;
}

describe("mounted exchanges", () => {
  let host: HTMLDivElement;
  let root: Root;

  beforeEach(() => {
    FakeIntersectionObserver.all = [];
    vi.stubGlobal("IntersectionObserver", FakeIntersectionObserver);
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
  });

  afterEach(async () => {
    await act(async () => root.unmount());
    host.remove();
    vi.unstubAllGlobals();
  });

  function draw(seg: Segment, live = false) {
    root.render(
      <ChatContext.Provider value={{ tasks: emptyTaskIndex(), subagents: [], scope: "m/s:" }}>
        <SegmentView seg={seg} live={live} mid="m" sid="s" streaming={live ? "Live synthetic words" : undefined} expandFold={async () => {}} />
      </ChatContext.Provider>,
    );
  }

  it("draws the whole body at once, without an IntersectionObserver gate or a placeholder", async () => {
    await act(async () => draw(segment()));
    const section = host.querySelector<HTMLElement>("section[data-segment]");
    expect(section).not.toBeNull();
    expect(section!.style.getPropertyValue("--seg-est")).toMatch(/^\d+px$/);
    expect(section!.dataset.segmentIdentity).toBeTruthy();
    expect(host.querySelector("[data-segment-placeholder]")).toBeNull();
    expect(host.querySelector("[data-markdown]")?.textContent).toBe("The **synthetic answer** is ready.");
    expect(FakeIntersectionObserver.all).toHaveLength(0);

    // A live exchange is always the same immediate path.
    await act(async () => draw(segment(), true));
    expect(host.textContent).toContain("Live synthetic words");
    expect(FakeIntersectionObserver.all).toHaveLength(0);
  });

  it("keeps a promoted relay's original out of its collapsed source header", async () => {
    const original = "Synthetic relay transport details\n".repeat(8).trim();
    const seg = segment();
    seg.user = { ...seg.user!, text: original, source: { kind: "conversation", title: "Synthetic source" }, promotedRelay: true };
    await act(async () => draw(seg));
    await act(async () => vi.dynamicImportSettled());
    const source = host.querySelector('[data-message-source="conversation"]');
    expect(source?.textContent).not.toContain(original);
    const disclosure = source?.querySelector<HTMLButtonElement>("button[aria-expanded]");
    expect(disclosure?.getAttribute("aria-expanded")).toBe("false");
    expect(source?.querySelector("[data-markdown]")).toBeNull();
    await act(async () => disclosure!.click());
    expect(source?.querySelector("[data-markdown]")?.textContent).toContain("Synthetic relay transport details");
  });

  it("uses a localized promoted Inbox source header and discloses its original on request", async () => {
    await initI18n("zh-Hans");
    const seg = segment();
    const original = 'Inbox auto-forward fallback for task "Review" (todo-demo)\nCanonical URL: https://example.com/review';
    seg.user = { ...seg.user!, id: "legacy-inbox-notice", text: original, source: { kind: "notice", title: "Task Review" }, promotedRelay: true };
    await act(async () => draw(seg));
    await act(async () => vi.dynamicImportSettled());
    const source = host.querySelector('[data-message-source="notice"]');
    const disclosure = source?.querySelector<HTMLButtonElement>("button[aria-expanded]");
    expect(source?.textContent).toContain("已转交督办");
    expect(source?.textContent).toContain("Review");
    expect(source?.textContent).not.toContain("Task Review");
    expect(source?.textContent).not.toContain("Canonical URL");
    await act(async () => disclosure!.click());
    expect(source?.querySelector("[data-markdown]")?.textContent).toContain("Canonical URL");
    await act(async () => disclosure!.click());
    expect(source?.textContent).not.toContain("Canonical URL");
  });

  it("discloses a promoted scheduled prompt and a promoted extension's original event", async () => {
    const detail = "Fictional original source details.";
    for (const [kind, injectedKind] of [["patrol", "followup"], ["extension", "extension_event"]]) {
      const seg = segment();
      seg.user = {
        ...seg.user!, id: kind, source: { kind, title: "Release desk" }, promotedRelay: true,
        injected: { kind: injectedKind, line: "Source summary", detail }, promptHidden: kind === "patrol",
      };
      await act(async () => draw(seg));
      await act(async () => vi.dynamicImportSettled());
      const source = host.querySelector(`[data-message-source="${kind}"]`);
      expect(source?.textContent).not.toContain(detail);
      await act(async () => source?.querySelector<HTMLButtonElement>("button[aria-expanded]")?.click());
      expect(source?.querySelector("[data-markdown]")?.textContent).toContain(detail);
    }
  });

  it("loads a shortened promoted source when the reader opens it", async () => {
    const seg = segment();
    const preview: Item = { id: "historical-notice", seq: 1, role: "user", kind: "text", text: "Source preview", full_size: 20_000 };
    const load = vi.spyOn(api, "fullItem").mockResolvedValue({ ...preview, text: "The full historical source" });
    try {
      seg.user = { ...seg.user!, id: preview.id, text: preview.text!, source: { kind: "notice" }, rawInput: [preview], promotedRelay: true };
      await act(async () => draw(seg));
      await act(async () => vi.dynamicImportSettled());
      const source = host.querySelector('[data-message-source="notice"]');
      expect(load).not.toHaveBeenCalled();
      await act(async () => source?.querySelector<HTMLButtonElement>("button[aria-expanded]")?.click());
      expect(load).toHaveBeenCalledWith("m", "s", preview.id);
      expect(source?.querySelector("[data-markdown]")?.textContent).toBe("The full historical source");
    } finally {
      load.mockRestore();
    }
  });
});
