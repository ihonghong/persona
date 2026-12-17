// @vitest-environment jsdom
import { composerModes, mockComposerPlacements } from "../../test/composer-placements";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import { loadPages } from "../../lib/lazy-page";
import { sendDraft } from "../../lib/drafts";
import { COMPACT_COMPOSER } from "./composer-grow";
import { iconNodes } from "../../ui/icon-library/Icon";

const view = vi.hoisted(() => {
  const state = { wide: true };
  (globalThis as Record<string, unknown>).matchMedia = (q: string) => ({
    get matches() { return q === COMPACT_COMPOSER && !state.wide; },
    addEventListener() {},
    removeEventListener() {},
  });
  return state;
});
const { Composer } = await import("./Composer");

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;
beforeAll(async () => {
  await loadPages();
});
beforeEach(() => {
  view.wide = true;
  vi.stubGlobal("ResizeObserver", class { observe() {} disconnect() {} });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  act(() => sendDraft("stop-in-bar", { type: "replace", text: "" }));
  vi.unstubAllGlobals();
});

const stop = () => host.querySelectorAll<HTMLButtonElement>('[data-testid="composer-stop"]');
const draw = (props: Partial<React.ComponentProps<typeof Composer>>) =>
  act(() => root.render(<Composer draftKey="stop-in-bar" placeholder="" onSend={async () => true} working onStop={() => {}} {...props} />));
const type = (text: string) => act(() => {
  const box = host.querySelector("textarea")!;
  Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(box, text);
  box.dispatchEvent(new Event("input", { bubbles: true }));
});

describe("Composer Stop and Send", () => {
  it.each(composerModes)("keeps foreground Stop and delivery independent of optional tools (%s)", async (mode) => {
    mockComposerPlacements(mode);
    const onStop = vi.fn();
    const onSend = vi.fn(async () => true);
    await draw({ onSend, onStop, trailing: <span data-model-pill />, leading: <span data-permission /> });
    await act(async () => vi.dynamicImportSettled());
    for (const selector of ["[data-composer-plus]", "[data-model-pill]", "[data-permission]"]) {
      expect(Boolean(host.querySelector(selector))).toBe(mode !== "hidden");
    }
    expect(Boolean(host.querySelector('[data-ui-placement="core/composer.attach-local"]'))).toBe(mode === "pinned");
    type("Continue here");
    expect(stop()).toHaveLength(1);
    act(() => stop()[0].click());
    expect(onStop).toHaveBeenCalledOnce();
    await draw({ working: false, onSend });
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="composer-send"]')!.click());
    expect(onSend).toHaveBeenCalledExactlyOnceWith(expect.objectContaining({ text: "Continue here" }));
  });

  it.each([true, false])("swaps Send for Stop only during a turn and keeps Stop beside Queue (wide: %s)", (wide) => {
    view.wide = wide;
    const send = () => host.querySelector<HTMLButtonElement>('[data-testid="composer-send"]');
    draw({ working: false });
    expect(send()?.disabled).toBe(true);
    expect(stop()).toHaveLength(0);

    draw({ deliveryMode: "queue" });
    expect(send()).toBeNull();
    expect(stop()).toHaveLength(1);
    const button = stop()[0];
    expect(button.title).toContain("Esc");
    type("one more thing");
    expect(stop()[0]).toBe(button);
    expect(button.nextElementSibling).toBe(send());
    expect(send()?.getAttribute("aria-label")).toBe(t("chat-composer.queue"));

    type("");
    expect(send()).toBeNull();
    draw({ working: false });
    expect(stop()).toHaveLength(0);
    expect(send()?.disabled).toBe(true);
  });

  it.each([true, false])("rejects an unknown module action in either position (primary %s)", (primary) => {
    draw({ working: false, action: { placementId: "module/example/new", icon: "heart", name: "New", label: "New", primary, onClick() {} } });
    expect(host.querySelector('[data-testid="composer-action"]')).toBeNull();
    expect(host.querySelector('[data-testid="composer-send"]')).toBeTruthy();
  });

  it.each(["send", "queue"] as const)("puts the secondary action and dictation before Stop and %s", (deliveryMode) => {
    vi.stubGlobal("isSecureContext", true);
    vi.stubGlobal("SpeechRecognition", class {});
    draw({ deliveryMode, action: { placementId: "module/voice/call", icon: "voice", name: "Voice chat", label: "Voice chat", primary: false, onClick() {} } });
    type("one more thing");

    const action = host.querySelector('[data-testid="composer-action"]');
    const dictation = host.querySelector("[data-dictation-control]");
    const send = host.querySelector<HTMLButtonElement>('[data-testid="composer-send"]')!;
    expect(stop()).toHaveLength(1);
    expect(dictation).not.toBeNull();
    expect(action?.nextElementSibling).toBe(dictation);
    expect(dictation?.nextElementSibling).toBe(stop()[0]);
    expect(stop()[0].nextElementSibling).toBe(send);
    expect(send.getAttribute("aria-label")).toBe(t(deliveryMode === "queue" ? "chat-composer.queue" : "chat-composer.send"));
    expect(send.disabled).toBe(false);
  });

  it.each([{ typed: false }, { typed: true }])("keeps Stop accessible and shows the stopping spinner (typed: $typed)", ({ typed }) => {
    const onStop = vi.fn();
    draw({ onStop });
    if (typed) type("one more thing");

    expect(stop()).toHaveLength(1);
    const button = stop()[0];
    expect(button.getAttribute("aria-label")).toBe(t("chat-composer.interrupt"));
    expect(button.title).toBe(t("chat-composer.interrupt_hint"));
    expect(button.classList.contains("touch-hit")).toBe(true);
    expect(button.classList.contains("bg-ink")).toBe(false);
    expect(button.classList.contains("text-red")).toBe(true);
    expect(button.querySelector('svg[aria-hidden="true"] path')?.getAttribute("d")).toBe(iconNodes("stop")?.[0]?.[1].d); // the stop square
    act(() => button.click());
    expect(onStop).toHaveBeenCalledOnce();

    draw({ onStop, stopping: true });
    expect(button.getAttribute("aria-label")).toBe(t("chat-composer.stopping"));
    expect(button.title).toBe(t("chat-composer.stopping"));
    expect(button.disabled).toBe(true);
    if (typed) expect(host.querySelector("textarea")?.value).toBe("one more thing");
    expect(button.querySelector('[aria-hidden="true"]')?.classList.contains("border-t-ink-2")).toBe(true);
    expect(Boolean(host.querySelector('[data-testid="composer-send"]'))).toBe(typed);
    act(() => button.click());
    expect(onStop).toHaveBeenCalledOnce();
  });
});
