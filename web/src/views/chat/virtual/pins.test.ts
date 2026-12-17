// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { hasActiveSelection, hasDomFocus, hasOpenOverlayOrForm, isPinnedRow, observePinChanges, pinReason } from "./pins";

function row(html: string): HTMLElement {
  const el = document.createElement("section");
  el.innerHTML = html;
  document.body.append(el);
  return el;
}

afterEach(() => {
  document.body.innerHTML = "";
  window.getSelection()?.removeAllRanges();
});

describe("virtualizer pin rules", () => {
  it("pins an exchange with an active text selection", () => {
    const el = row("<p>selectable words</p>");
    const p = el.querySelector("p")!;
    const range = document.createRange();
    range.selectNodeContents(p);
    const selection = window.getSelection()!;
    selection.removeAllRanges();
    selection.addRange(range);
    expect(hasActiveSelection(el)).toBe(true);
    expect(pinReason(el)).toBe("selection");
    selection.removeAllRanges();
    expect(isPinnedRow(el)).toBe(false);
  });

  it("pins DOM focus inside the row, but not body focus", () => {
    const el = row('<button type="button">open</button>');
    const button = el.querySelector("button")!;
    button.focus();
    expect(hasDomFocus(el)).toBe(true);
    expect(pinReason(el)).toBe("focus");
    button.blur();
    (document.activeElement as HTMLElement | null)?.blur?.();
    expect(hasDomFocus(el)).toBe(false);
  });

  it("pins open menus/popovers/forms and expanded controls", () => {
    const menu = row('<button aria-haspopup="menu" aria-expanded="true">more</button>');
    expect(hasOpenOverlayOrForm(menu)).toBe(true);
    expect(pinReason(menu)).toBe("overlay");
    const portalOwner = row('<div data-message-overlay=""></div>');
    expect(isPinnedRow(portalOwner)).toBe(true);
    const closed = row('<button aria-haspopup="menu" aria-expanded="false">more</button>');
    expect(hasOpenOverlayOrForm(closed)).toBe(false);
    const form = row('<form><input value="draft" /></form>');
    expect(isPinnedRow(form)).toBe(true);
    const expanded = row('<div aria-expanded="true">inspect</div>');
    expect(isPinnedRow(expanded)).toBe(true);
    const searchHit = row('<span data-search-hit="">hit</span>');
    expect(isPinnedRow(searchHit)).toBe(true);
  });
});

describe("pin change observation", () => {
  it("notifies on selection and expanded-control changes, and stops when unsubscribed", async () => {
    const onChange = vi.fn();
    const off = observePinChanges(document, onChange);
    const el = document.createElement("div");
    el.setAttribute("aria-expanded", "false");
    document.body.append(el);
    el.setAttribute("aria-expanded", "true");
    await new Promise((resolve) => requestAnimationFrame(() => resolve(undefined)));
    await new Promise((resolve) => setTimeout(resolve, 0));
    expect(onChange).toHaveBeenCalled();
    off();
    const calls = onChange.mock.calls.length;
    el.setAttribute("aria-expanded", "false");
    document.dispatchEvent(new Event("selectionchange"));
    await new Promise((resolve) => setTimeout(resolve, 0));
    expect(onChange).toHaveBeenCalledTimes(calls);
  });
});
