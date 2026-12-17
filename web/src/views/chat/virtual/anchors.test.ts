// @vitest-environment jsdom
import { afterEach, describe, expect, it } from "vitest";
import { chatLineRow, anchorContentTop, captureSemanticAnchor, restoreSemanticAnchor } from "./anchors";

function scroller(html: string): HTMLElement {
  const sc = document.createElement("div");
  sc.setAttribute("data-chat-scroll", "");
  sc.innerHTML = `<div data-line="seg:u1#0">${html}</div>`;
  document.body.append(sc);
  // jsdom has no layout: give the pieces the geometry the anchor code reads.
  const viewTop = 100;
  Object.defineProperty(sc, "scrollTop", { value: 0, writable: true, configurable: true });
  sc.getBoundingClientRect = () => new DOMRect(0, viewTop, 800, 600);
  const row = chatLineRow(sc, "seg:u1#0")!;
  row.getBoundingClientRect = () => new DOMRect(0, 40, 800, 400);
  const item = sc.querySelector<HTMLElement>("[data-items]")!;
  item.getBoundingClientRect = () => new DOMRect(0, 120, 800, 200);
  return sc;
}

afterEach(() => { document.body.innerHTML = ""; });

describe("semantic reading anchor", () => {
  it("captures the item under the view top and its intra-item offset", () => {
    const sc = scroller('<section><div data-items="u1#0" data-user-bubble=""></div></section>');
    const a = captureSemanticAnchor(chatLineRow(sc, "seg:u1#0"), { session: "mac/s1", line: "seg:u1#0", contentTop: -60 }, sc.scrollTop);
    expect(a).toMatchObject({ sessionKey: "mac/s1", segmentId: "seg:u1#0", itemId: "u1#0", offset: 20, intraOffset: 80, scrollTop: 0 });
    expect(anchorContentTop(sc, a)).toBe(20); // item top 120 minus view top 100 + scrollTop 0
  });

  it("uses the current slot when the mounted row still has its old transform", () => {
    const sc = scroller('<section><div data-items="u1#0"></div></section>');
    const line = "seg:u1#0";
    sc.scrollTop = 1000;
    const a = captureSemanticAnchor(chatLineRow(sc, line), { session: "mac/s1", line, contentTop: 910 }, sc.scrollTop);
    expect(a).toMatchObject({ itemId: "u1#0", offset: -10, intraOffset: 80 });
    expect(anchorContentTop(sc, a, { offsetOfLine: () => 960 })).toBe(1040);
  });

  it("restores the same item and offset after content above moved", () => {
    const sc = scroller('<section><div data-items="u1#0" data-user-bubble=""></div></section>');
    const a = captureSemanticAnchor(chatLineRow(sc, "seg:u1#0"), { session: "mac/s1", line: "seg:u1#0", contentTop: -60 }, sc.scrollTop);
    const item = sc.querySelector<HTMLElement>("[data-items]")!;
    const writes: number[] = [];
    // the row scrolled down by 40: the item's viewport offset is now -20 instead of +20
    item.getBoundingClientRect = () => new DOMRect(0, 80, 800, 200);
    expect(restoreSemanticAnchor(sc, a, undefined, (top) => writes.push(top))).toBe(true);
    expect(writes).toEqual([0]); // item top 80 minus view top 100 = -20; wanted 20 -> clamped at the top
  });

  it("keeps a reader scroll made before compensation and absorbs only the layout change", () => {
    const sc = scroller('<section><div data-items="u1#0" data-user-bubble=""></div></section>');
    const a = captureSemanticAnchor(chatLineRow(sc, "seg:u1#0"), { session: "mac/s1", line: "seg:u1#0", contentTop: -60 }, sc.scrollTop);
    const item = sc.querySelector<HTMLElement>("[data-items]")!;
    let contentTop = 20;
    item.getBoundingClientRect = () => new DOMRect(0, 100 + contentTop - sc.scrollTop, 800, 200);
    // The reader scrolls down 10 px: the anchor's viewport offset becomes 10.
    sc.scrollTop = 10;
    // Then 100 px of content is inserted above the anchor.
    contentTop += 100;
    const writes: number[] = [];
    const write = (top: number) => { writes.push(top); sc.scrollTop = top; };
    expect(restoreSemanticAnchor(sc, a, undefined, write)).toBe(true);
    expect(writes).toEqual([110]); // contentTop 120 minus the desired viewport offset 10
    // A second 40 px layout change compensates on top of the first without counting the first write as reader scroll.
    contentTop += 40;
    restoreSemanticAnchor(sc, a, undefined, write);
    expect(writes).toEqual([110, 150]);
  });

  it("falls back to the virtualizer's slot for an unmounted row", () => {
    const sc = scroller('<section><div data-items="u1#0" data-user-bubble=""></div></section>');
    const a = captureSemanticAnchor(chatLineRow(sc, "seg:u1#0"), { session: "mac/s1", line: "seg:u1#0", contentTop: -60 }, sc.scrollTop);
    sc.innerHTML = ""; // the row was recycled
    const contentTop = anchorContentTop(sc, a, { offsetOfLine: (line) => line === "seg:u1#0" ? 900 : undefined });
    expect(contentTop).toBe(980); // slot 900 + intra offset 80
    const writes: number[] = [];
    restoreSemanticAnchor(sc, a, { offsetOfLine: () => 900 }, (top) => writes.push(top));
    // content top 980, current viewport offset 980, wanted 20, scrollTop 0 -> write 960
    expect(writes).toEqual([960]);
  });
});
