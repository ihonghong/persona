// @vitest-environment jsdom
import { act, type ReactNode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import { forgetBlockHeights } from "./block-cache";
import { VirtualBlockList, type VirtualBlock } from "./VirtualBlockList";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let scroller: HTMLDivElement;
let host: HTMLDivElement;
let root: Root;

beforeEach(() => {
  forgetBlockHeights();
  scroller = document.createElement("div");
  scroller.setAttribute("data-chat-scroll", "");
  Object.defineProperty(scroller, "clientHeight", { configurable: true, value: 500 });
  Object.defineProperty(scroller, "clientWidth", { configurable: true, value: 800 });
  Object.defineProperty(scroller, "scrollTop", { configurable: true, writable: true, value: 0 });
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

function blocks(count = 24): VirtualBlock[] {
  return Array.from({ length: count }, (_, index) => ({ key: `b${index}`, start: index * 100, estimate: 80 }));
}

async function draw(list = blocks(), renderBlock: (index: number) => ReactNode = (index) => <p data-block-text>block {index}</p>) {
  await act(async () => root.render(
    <VirtualBlockList sessionKey="mac/s1" segmentIdentity="seg1" blocks={list} renderBlock={renderBlock} />,
  ));
  await settle();
}

const mountedBlocks = () => [...host.querySelectorAll<HTMLElement>("[data-vblock]")].map((el) => Number(el.dataset.vblockIndex));

describe("oversized reply block virtualization", () => {
  it("mounts only blocks near the viewport and recycles them in both scroll directions", async () => {
    await draw();
    const first = mountedBlocks();
    expect(first.length).toBeGreaterThan(0);
    expect(first.length).toBeLessThan(24);
    expect(first).toContain(0);

    scroller.scrollTop = 1_600;
    await act(async () => scroller.dispatchEvent(new Event("scroll")));
    await settle();
    const later = mountedBlocks();
    expect(later.some((index) => index > 10)).toBe(true);
    expect(later).not.toContain(0);

    scroller.scrollTop = 0;
    await act(async () => scroller.dispatchEvent(new Event("scroll")));
    await settle();
    expect(mountedBlocks()).toContain(0);
  });

  it("pins a block with an active selection or focused control", async () => {
    await draw();
    const text = host.querySelector<HTMLElement>('[data-vblock-index="0"] [data-block-text]')!;
    const range = document.createRange();
    range.selectNodeContents(text);
    const selection = window.getSelection()!;
    selection.removeAllRanges();
    selection.addRange(range);
    document.dispatchEvent(new Event("selectionchange"));
    await settle();

    scroller.scrollTop = 1_600;
    await act(async () => scroller.dispatchEvent(new Event("scroll")));
    await settle();
    expect(mountedBlocks()).toContain(0);

    selection.removeAllRanges();
    document.dispatchEvent(new Event("selectionchange"));
    await settle();
    await act(async () => scroller.dispatchEvent(new Event("scroll")));
    await settle();
    expect(mountedBlocks()).not.toContain(0);
  });
});
