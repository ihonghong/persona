// @vitest-environment jsdom
// The transcript virtualizer mounts only the visible window, genuinely unmounts rows that leave it (desktop and touch
// alike: there is no pointer-media branch), and keeps pinned rows alive (selection, focus, open control, streaming).
import { act, createRef } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import { forgetMeasuredHeights, heightCacheKey, setMeasuredHeight } from "./height-cache";
import type { VirtualTranscriptController, VirtualTranscriptRow } from "./types";
import { VirtualTranscriptRows } from "./VirtualTranscriptRows";
import { pinReason } from "./pins";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const measurements = { sessionKey: "mac/s1", widthBucket: 20 };

function rows(count = 40): VirtualTranscriptRow[] {
  return Array.from({ length: count }, (_, index) => {
    const identity = `seg${index}#0`;
    return {
      key: identity,
      lineId: identity,
      kind: "segment",
      estimate: 120,
      segment: {
        identity,
        seg: { id: identity, steps: [], tools: 0, thoughts: 0, replies: 0, folds: [] },
        live: index === count - 1,
      },
      node: (
        <div data-test-row={identity}>
          row {index}
          <button type="button" data-row-button>open</button>
          <span data-row-words>words {index}</span>
        </div>
      ),
    };
  });
}

let scroller: HTMLDivElement;
let host: HTMLDivElement;
let root: Root;

beforeEach(() => {
  forgetMeasuredHeights();
  scroller = document.createElement("div");
  scroller.setAttribute("data-chat-scroll", "");
  Object.defineProperty(scroller, "clientHeight", { configurable: true, value: 600 });
  Object.defineProperty(scroller, "clientWidth", { configurable: true, value: 800 });
  scroller.scrollTop = 0;
  host = document.createElement("div");
  scroller.append(host);
  document.body.append(scroller);
  root = createRoot(host);
});

afterEach(async () => {
  await act(async () => root.unmount());
  scroller.remove();
  document.body.innerHTML = "";
  window.getSelection()?.removeAllRanges();
});

const settle = () => act(async () => {
  await new Promise((resolve) => requestAnimationFrame(() => resolve(undefined)));
  await new Promise((resolve) => setTimeout(resolve, 0));
});

async function draw(list = rows()) {
  await act(async () => root.render(<div data-virtual-transcript="" />)); // clear
  const controller = createRef<VirtualTranscriptController>();
  await act(async () => root.render(<VirtualTranscriptRows measurements={measurements} rows={list} scroller={scroller} controllerRef={controller} scrollToOffset={(top) => { scroller.scrollTop = top; }} />));
  await settle();
  return controller;
}

const mounted = () => [...host.querySelectorAll<HTMLElement>("[data-virtual-row]")].map((el) => el.dataset.line);
const scrollTo = async (top: number) => {
  scroller.scrollTop = top;
  await act(async () => scroller.dispatchEvent(new Event("scroll")));
  await settle();
};

describe("bidirectional transcript virtualization", () => {
  it("mounts only the visible window and swaps it when scrolling down and back up", async () => {
    const controller = await draw();
    const first = mounted();
    expect(first.length).toBeGreaterThan(0);
    expect(first.length).toBeLessThan(40);
    expect(first).toContain("seg0#0");
    // The final exchange is streaming, so it is pinned even when its slot is outside the visible window.
    expect(first).toContain("seg39#0");
    expect(first).not.toContain("seg20#0");
    expect(host.querySelector('[data-line="seg0#0"]')).not.toBeNull();

    await scrollTo(6_000); // past the total estimate: the last rows
    const bottom = mounted();
    expect(bottom).toContain("seg39#0");
    expect(bottom).not.toContain("seg0#0");
    expect(host.querySelector('[data-line="seg0#0"]')).toBeNull();

    await scrollTo(0);
    const back = mounted();
    expect(back).toContain("seg0#0");
    expect(back).not.toContain("seg20#0");

    // The controller can place an unmounted row from the virtualizer's slot data.
    const offset = controller.current?.offsetOfLine("seg30#0");
    expect(offset).toBeGreaterThan(0);
    expect(controller.current?.indexOfLine("seg30#0")).toBe(30);
    expect(controller.current?.isMounted("seg30#0")).toBe(false);
    expect(controller.current?.revealLine("seg30#0")).toBe(false);
    await settle();
    expect(controller.current?.isMounted("seg30#0")).toBe(true);
    expect(mounted()).toContain("seg30#0");
    controller.current?.unpinLine("seg30#0");
  });

  it("transfers the latest preview position when the day divider disappears during lazy loading", async () => {
    const controller = createRef<VirtualTranscriptController>();
    let reading = { line: "seg3#0", contentTop: 68 };
    scroller.scrollTop = 40;
    const windowed = <VirtualTranscriptRows measurements={measurements} rows={rows()} scroller={scroller} controllerRef={controller}
      getReading={() => reading} scrollToOffset={(top) => { scroller.scrollTop = top; }} />;
    // The preview loses a 40px divider, compensates, then the reader scrolls another 10px.
    reading = { line: reading.line, contentTop: 28 };
    scroller.scrollTop = 10;
    await act(async () => root.render(windowed));
    await settle();
    expect(controller.current!.offsetOfLine(reading.line)! - scroller.scrollTop).toBe(18);
  });

  it("seeds the first window from the preview without carrying its heights across widths or sessions", async () => {
    const list = rows();
    const controller = createRef<VirtualTranscriptController>();
    const heights = new Map([[list[0]!.key, 900]]);
    const render = async (options: typeof measurements) => {
      await act(async () => root.render(<VirtualTranscriptRows rows={list} scroller={scroller}
        controllerRef={controller} measurements={{ ...options, heights }} />));
      await settle();
      return controller.current!.offsetOfLine("seg1#0");
    };
    expect(await render(measurements)).toBe(914);
    expect(await render({ ...measurements, widthBucket: 10 })).toBe(134);
    expect(await render({ ...measurements, sessionKey: "mac/s2" })).toBe(134);
    expect(await render(measurements)).toBe(914);
  });

  it("uses the measured-height cache for a recycled row's slot", async () => {
    const list = rows();
    setMeasuredHeight(heightCacheKey({ ...measurements, segmentIdentity: list[0]!.segment!.identity, foldState: "" }), 900);
    const controller = await draw(list);
    await settle();
    // At the end the first row is unmounted, but its content offset still carries the cached 900 px plus the rows before it.
    await scrollTo(6_000);
    const offset = controller.current?.offsetOfLine("seg1#0");
    expect(offset).toBeGreaterThanOrEqual(900);
  });

  it("pins an active selection, DOM focus, an open control and the streaming row", async () => {
    const controller = await draw();
    const words = host.querySelector<HTMLElement>('[data-line="seg0#0"] [data-row-words]')!;
    const range = document.createRange();
    range.selectNodeContents(words);
    const selection = window.getSelection()!;
    selection.removeAllRanges();
    selection.addRange(range);
    document.dispatchEvent(new Event("selectionchange"));
    await settle();

    await scrollTo(6_000);
    expect(controller.current?.isMounted("seg0#0")).toBe(true);
    expect(host.querySelector('[data-line="seg0#0"]')).not.toBeNull();
    // the live exchange is pinned even at the other end
    expect(host.querySelector('[data-line="seg39#0"]')).not.toBeNull();

    selection.removeAllRanges();
    document.dispatchEvent(new Event("selectionchange"));
    await settle();
    await scrollTo(6_000);
    expect(host.querySelector('[data-line="seg0#0"]')).toBeNull();
  });

  it("keeps the focused DOM node when prepending moves its row out of range before the next frame", async () => {
    const list = rows();
    const controller = await draw(list);
    const focused = host.querySelector<HTMLButtonElement>('[data-line="seg0#0"] button')!;
    const older = Array.from({ length: 30 }, (_, i) => ({ key: `older-${i}`, node: "Older", estimate: 100 }));
    await act(async () => {
      focused.focus();
      root.render(<VirtualTranscriptRows measurements={measurements} rows={[...older, ...list]} scroller={scroller} controllerRef={controller} />);
    });
    expect(controller.current?.indexOfLine("seg0#0")).toBe(30);
    expect(document.activeElement).toBe(focused);
    expect(focused.isConnected).toBe(true);
    await act(async () => root.render(null));
    expect(controller.current).toBeNull();
  });

  it("keeps focus and an open menu's trigger mounted off screen", async () => {
    const controller = await draw();
    const button = host.querySelector<HTMLButtonElement>('[data-line="seg0#0"] [data-row-button]')!;
    button.focus();
    expect(document.activeElement).toBe(button);
    const rowEl = button.closest<HTMLElement>("[data-virtual-row]")!;
    expect(pinReason(rowEl)).toBe("focus");
    await settle();
    await scrollTo(6_000);
    expect(controller.current?.isMounted("seg0#0")).toBe(true);

    button.blur();
    button.setAttribute("aria-haspopup", "menu");
    button.setAttribute("aria-expanded", "true");
    await settle();
    await scrollTo(3_000);
    expect(controller.current?.isMounted("seg0#0")).toBe(true);

    button.setAttribute("aria-expanded", "false");
    await settle();
    button.blur();
    await scrollTo(6_000);
    expect(host.querySelector('[data-line="seg0#0"]')).toBeNull();
  });
});
