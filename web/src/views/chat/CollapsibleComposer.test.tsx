// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ComposerSurfaceContext } from "../../lib/composer-collapse";
import { fromDraftImage, setComposerImages } from "../../lib/composer-images";
import { addComposerPasted, getComposerPasted, removeComposerPasted } from "../../lib/composer-pasted";
import { sendDraft, storeDraft } from "../../lib/drafts";
import { EXPAND_COMPOSER_EVENT } from "../../core/ui-contracts";
import { CollapsibleComposer } from "./CollapsibleComposer";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

let mediaMatches = false;
const mediaListeners = new Set<() => void>();
const sharedMql = {
  get matches() {
    return mediaMatches;
  },
  media: "(max-width: 1023px)",
  onchange: null,
  addEventListener(_ev: string, fn: () => void) {
    mediaListeners.add(fn);
  },
  removeEventListener(_ev: string, fn: () => void) {
    mediaListeners.delete(fn);
  },
  addListener(fn: () => void) {
    mediaListeners.add(fn);
  },
  removeListener(fn: () => void) {
    mediaListeners.delete(fn);
  },
  dispatchEvent: () => false,
};

window.matchMedia = (() => sharedMql) as unknown as typeof window.matchMedia;

function stubMedia(matches: boolean) {
  mediaMatches = matches;
  for (const fn of mediaListeners) fn();
}

beforeEach(() => {
  localStorage.clear();
  vi.useFakeTimers();
  stubMedia(false);
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.useRealTimers();
  vi.restoreAllMocks();
});

describe("CollapsibleComposer", () => {
  it("starts collapsed in split mode and expands on click or EXPAND_COMPOSER_EVENT", () => {
    act(() => {
      root.render(
        <ComposerSurfaceContext.Provider value="split">
          <CollapsibleComposer draftKey="m1/s1" isEmptyWelcome={false} placeholder="Send to agent…">
            {({ collapsed }) => <textarea data-testid="box" data-collapsed={String(collapsed)} />}
          </CollapsibleComposer>
        </ComposerSurfaceContext.Provider>,
      );
    });

    expect(host.querySelector("[data-composer-collapsed-bar]")).not.toBeNull();
    expect(host.querySelector('[data-collapsible-composer]')?.getAttribute("data-composer-collapsed")).toBe("true");

    act(() => {
      host.querySelector<HTMLButtonElement>("[data-composer-collapsed-bar]")!.click();
    });
    expect(host.querySelector("[data-composer-collapsed-bar]")).toBeNull();
    expect(host.querySelector('[data-collapsible-composer]')?.getAttribute("data-composer-collapsed")).toBe("false");

    // Manual collapse and expand via keyboard shortcut event.
    act(() => {
      host.querySelector<HTMLButtonElement>("[data-composer-collapse-btn]")!.click();
    });
    expect(host.querySelector("[data-composer-collapsed-bar]")).not.toBeNull();

    act(() => {
      window.dispatchEvent(new Event(EXPAND_COMPOSER_EVENT));
    });
    expect(host.querySelector("[data-composer-collapsed-bar]")).toBeNull();
  });

  it("renders the optional modelSummary only inside the collapsed bar (#26163)", () => {
    act(() => {
      root.render(
        <ComposerSurfaceContext.Provider value="split">
          <CollapsibleComposer
            draftKey="m1/s1"
            isEmptyWelcome={false}
            placeholder="Send"
            modelSummary={<span data-collapsed-model="test">Codex · GPT-5.5</span>}
          >
            {() => <textarea data-testid="box" />}
          </CollapsibleComposer>
        </ComposerSurfaceContext.Provider>,
      );
    });
    const bar = host.querySelector("[data-composer-collapsed-bar]")!;
    const summary = bar.querySelector("[data-collapsed-model='test']");
    expect(summary).not.toBeNull();
    expect(summary?.textContent).toContain("GPT-5.5");

    // Expanding removes the collapsed bar (and its summary); the expanded composer owns the full ModelPill.
    act(() => {
      (bar as HTMLButtonElement).click();
    });
    expect(host.querySelector("[data-composer-collapsed-bar]")).toBeNull();
    expect(host.querySelector("[data-collapsed-model='test']")).toBeNull();
  });

  it("does not render a modelSummary on the always-expanded desktop surface", () => {
    act(() => {
      root.render(
        <ComposerSurfaceContext.Provider value="normal">
          <CollapsibleComposer
            draftKey="m1/s1"
            isEmptyWelcome={false}
            modelSummary={<span data-collapsed-model="test">Codex · GPT-5.5</span>}
          >
            {() => <textarea data-testid="box" />}
          </CollapsibleComposer>
        </ComposerSurfaceContext.Provider>,
      );
    });
    expect(host.querySelector("[data-composer-collapsed-bar]")).toBeNull();
    expect(host.querySelector("[data-collapsed-model='test']")).toBeNull();
  });

  it("never auto-collapses on normal desktop view, and auto-collapses after idle timeout in mobile/split when empty while protecting unsaved text", () => {
    // Normal desktop view stays always expanded with no collapse chrome even after idle timeout.
    act(() => {
      root.render(
        <CollapsibleComposer draftKey="m1/s2-desktop" isEmptyWelcome={false} idleTimeoutMs={5_000}>
          {() => <textarea data-testid="box" />}
        </CollapsibleComposer>,
      );
    });
    expect(host.querySelector("[data-composer-collapsed-bar]")).toBeNull();
    expect(host.querySelector("[data-composer-collapse-btn]")).toBeNull();
    act(() => {
      vi.advanceTimersByTime(20_000);
    });
    expect(host.querySelector("[data-composer-collapsed-bar]")).toBeNull();

    // In split mode, expanding then typing protects unsaved text; clearing allows idle auto-collapse after 5s.
    act(() => {
      root.render(
        <ComposerSurfaceContext.Provider value="split">
          <CollapsibleComposer draftKey="m1/s2" isEmptyWelcome={false} idleTimeoutMs={5_000}>
            {() => <textarea data-testid="box" />}
          </CollapsibleComposer>
        </ComposerSurfaceContext.Provider>,
      );
    });
    expect(host.querySelector("[data-composer-collapsed-bar]")).not.toBeNull();

    act(() => {
      host.querySelector<HTMLButtonElement>("[data-composer-collapsed-bar]")!.click();
    });
    expect(host.querySelector("[data-composer-collapsed-bar]")).toBeNull();

    // Typing resets timer and unsynced textarea text prevents auto-collapse.
    const box = host.querySelector<HTMLTextAreaElement>('[data-testid="box"]')!;
    act(() => {
      box.value = "work in progress";
      box.dispatchEvent(new Event("input", { bubbles: true }));
    });
    act(() => {
      vi.advanceTimersByTime(6_000);
    });
    expect(host.querySelector("[data-composer-collapsed-bar]")).toBeNull();

    // Clearing the textarea allows idle auto-collapse after 5s.
    act(() => {
      box.value = "";
      box.dispatchEvent(new Event("input", { bubbles: true }));
    });
    act(() => {
      vi.advanceTimersByTime(5_100);
    });
    expect(host.querySelector("[data-composer-collapsed-bar]")).not.toBeNull();
  });

  it("expands immediately when an external draft event or stored draft arrives", () => {
    storeDraft("m1/s3", "");
    act(() => {
      root.render(
        <ComposerSurfaceContext.Provider value="side-panel">
          <CollapsibleComposer draftKey="m1/s3" isEmptyWelcome={false}>
            {() => <textarea data-testid="box" />}
          </CollapsibleComposer>
        </ComposerSurfaceContext.Provider>,
      );
    });

    expect(host.querySelector("[data-composer-collapsed-bar]")).not.toBeNull();

    // Background send-failure recovery ("unsent") expands so text stays visible without stealing focus from another element.
    const outside = document.createElement("button");
    document.body.append(outside);
    outside.focus();
    act(() => {
      sendDraft("m1/s3", { type: "unsent", text: "failed send" });
    });
    expect(host.querySelector("[data-composer-collapsed-bar]")).toBeNull();
    expect(document.activeElement).toBe(outside);
    outside.remove();

    // Collapse again, then explicit user append expands immediately.
    act(() => {
      host.querySelector<HTMLButtonElement>("[data-composer-collapse-btn]")!.click();
    });
    expect(host.querySelector("[data-composer-collapsed-bar]")).not.toBeNull();

    act(() => {
      sendDraft("m1/s3", { type: "append", text: "quoted snippet" });
    });
    expect(host.querySelector("[data-composer-collapsed-bar]")).toBeNull();
  });

  it("collapses split panes during initial transcript load and collapses mobile once transcript arrives", () => {
    // Split panes start collapsed even before transcript items load.
    act(() => {
      root.render(
        <ComposerSurfaceContext.Provider value="split">
          <CollapsibleComposer draftKey="m1/s4" isEmptyWelcome>
            {() => <textarea data-testid="box" />}
          </CollapsibleComposer>
        </ComposerSurfaceContext.Provider>,
      );
    });
    expect(host.querySelector("[data-composer-collapsed-bar]")).not.toBeNull();

    // Narrow mobile screen starts expanded while empty/loading, NEVER auto-focuses mobile keyboard, then collapses when transcript arrives.
    let mobileAutoFocus: boolean | null = null;
    act(() => {
      stubMedia(true);
      root.render(
        <CollapsibleComposer key="mobile" draftKey="m1/s5" isEmptyWelcome>
          {({ autoFocus }) => {
            mobileAutoFocus = autoFocus;
            return <textarea data-testid="box" />;
          }}
        </CollapsibleComposer>,
      );
    });
    expect(mobileAutoFocus).toBe(false);
    expect(host.querySelector("[data-composer-collapsed-bar]")).toBeNull();

    act(() => {
      root.render(
        <CollapsibleComposer key="mobile" draftKey="m1/s5" isEmptyWelcome={false}>
          {() => <textarea data-testid="box" />}
        </CollapsibleComposer>,
      );
    });
    expect(host.querySelector("[data-composer-collapsed-bar]")).not.toBeNull();
  });

  it("keeps autoFocus stable across collapse, protects real staged attachments/quotes, and scopes EXPAND_COMPOSER_EVENT", () => {
    const autoFocusValues: boolean[] = [];
    stubMedia(true);
    act(() => {
      root.render(
        <CollapsibleComposer draftKey="m1/s6" isEmptyWelcome={false} idleTimeoutMs={4_000}>
          {({ autoFocus }) => {
            autoFocusValues.push(autoFocus);
            return (
              <div>
                <div data-composer-attachments>
                  <div data-state="ready">img.png</div>
                </div>
                <textarea data-testid="box" />
              </div>
            );
          }}
        </CollapsibleComposer>,
      );
    });

    // Expand on mobile first.
    act(() => {
      host.querySelector<HTMLButtonElement>("[data-composer-collapsed-bar]")!.click();
    });
    expect(host.querySelector("[data-composer-collapsed-bar]")).toBeNull();

    // Populated [data-composer-attachments] > * must block idle auto-collapse even when textarea is empty.
    act(() => {
      vi.advanceTimersByTime(5_000);
    });
    expect(host.querySelector("[data-composer-collapsed-bar]")).toBeNull();

    // Manual collapse must NOT flip autoFocus (preventing Composer draft-restore effect from overwriting unsaved text).
    act(() => {
      host.querySelector<HTMLButtonElement>("[data-composer-collapse-btn]")!.click();
    });
    expect(host.querySelector("[data-composer-collapsed-bar]")).not.toBeNull();
    expect(new Set(autoFocusValues).size).toBe(1);

    // Widening back to desktop immediately expands without losing state.
    act(() => {
      stubMedia(false);
    });
    expect(host.querySelector("[data-composer-collapsed-bar]")).toBeNull();

    // Scoped EXPAND_COMPOSER_EVENT in multi-pane split only expands the targeted pane.
    act(() => {
      root.render(
        <ComposerSurfaceContext.Provider value="split">
          <div data-split-pane="pane-1" data-focused="true">
            <CollapsibleComposer draftKey="m1/p1" isEmptyWelcome={false}>
              {() => <textarea />}
            </CollapsibleComposer>
          </div>
          <div data-split-pane="pane-2" data-focused="false">
            <CollapsibleComposer draftKey="m1/p2" isEmptyWelcome={false}>
              {() => <textarea />}
            </CollapsibleComposer>
          </div>
        </ComposerSurfaceContext.Provider>,
      );
    });
    const pane1 = host.querySelector('[data-split-pane="pane-1"]')!;
    const pane2 = host.querySelector('[data-split-pane="pane-2"]')!;
    expect(pane1.querySelector("[data-composer-collapsed-bar]")).not.toBeNull();
    expect(pane2.querySelector("[data-composer-collapsed-bar]")).not.toBeNull();

    act(() => {
      window.dispatchEvent(new CustomEvent(EXPAND_COMPOSER_EVENT, { detail: { targetContainer: pane1 } }));
    });
    expect(pane1.querySelector("[data-composer-collapsed-bar]")).toBeNull();
    expect(pane2.querySelector("[data-composer-collapsed-bar]")).not.toBeNull();
  });

  it("stays expanded on narrow switches when a session holds pending images or pasted blocks, while honoring manual collapse", () => {
    URL.createObjectURL ??= () => "blob:collapsible/1";
    URL.revokeObjectURL ??= () => {};
    stubMedia(true);
    const imgKey = "m1/with-img";
    const emptyKey = "m1/empty-chat";
    const pastedKey = "m1/with-pasted";
    const img = fromDraftImage({ name: "photo.png", mime: "image/png", data: btoa("img") });
    setComposerImages(imgKey, [img]);
    addComposerPasted(pastedKey, "Large pasted snippet");
    try {
      act(() => {
        root.render(
          <CollapsibleComposer draftKey={imgKey} isEmptyWelcome={false}>
            {() => <textarea data-testid="box" />}
          </CollapsibleComposer>,
        );
      });
      expect(host.querySelector("[data-composer-collapsed-bar]")).toBeNull();

      // Switching to an empty session collapses cleanly; switching back to the session with an image expands again.
      act(() => {
        root.render(
          <CollapsibleComposer draftKey={emptyKey} isEmptyWelcome={false}>
            {() => <textarea data-testid="box" />}
          </CollapsibleComposer>,
        );
      });
      expect(host.querySelector("[data-composer-collapsed-bar]")).not.toBeNull();

      act(() => {
        root.render(
          <CollapsibleComposer draftKey={imgKey} isEmptyWelcome={false}>
            {() => <textarea data-testid="box" />}
          </CollapsibleComposer>,
        );
      });
      expect(host.querySelector("[data-composer-collapsed-bar]")).toBeNull();

      // Explicit manual collapse stays collapsed until the session changes or new content arrives.
      act(() => {
        host.querySelector<HTMLButtonElement>("[data-composer-collapse-btn]")!.click();
      });
      expect(host.querySelector("[data-composer-collapsed-bar]")).not.toBeNull();

      // Switching to a session with a pasted block expands it immediately.
      act(() => {
        root.render(
          <CollapsibleComposer draftKey={pastedKey} isEmptyWelcome={false}>
            {() => <textarea data-testid="box" />}
          </CollapsibleComposer>,
        );
      });
      expect(host.querySelector("[data-composer-collapsed-bar]")).toBeNull();
    } finally {
      setComposerImages(imgKey, []);
      for (const block of getComposerPasted(pastedKey)) removeComposerPasted(pastedKey, block.id);
    }
  });
});
