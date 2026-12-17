// @vitest-environment jsdom
// Pictures in replies (#9475): with the hub's remote image route a reply's pictures load through it at once, with no
// gate and no request to their host; what other people wrote waits for a click (then the hub); a hub without the route
// keeps #8162's gate. Runs are one picture or squares, and the viewer pages through every picture of the reply.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ChatActionsContext } from "../views/chat/chat-actions";
import { t } from "../i18n";
import { setToken } from "../lib/api";
import { getState } from "../lib/store";
import { REMOTE_IMAGES_FEATURE } from "../lib/reply-images";
import { resetSignedURLCache } from "../lib/url-sign";
import { mockUrlSignFetch } from "../test/url-sign-fixture";
import { Markdown } from "./Markdown";
import { forgetMarkdown } from "./markdown-cache";
import { loadReplyImages } from "./reply-images-lazy";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
// the image viewer measures its stage; jsdom has no ResizeObserver
(globalThis as { ResizeObserver?: unknown }).ResizeObserver ??= class {
  observe() {}
  unobserve() {}
  disconnect() {}
};

const reply = [
  "**Kitchen** (same post)",
  "![kitchen](https://img.example.com/a.jpg)",
  "![bath](https://img.example.com/b.jpg)",
  "It has a washer.",
  "",
  "![room](https://img.example.com/c.jpg)",
  "",
  "an icon ![icon](https://img.example.com/i.png) in a line",
].join("\n");

let host: HTMLDivElement;
let root: Root;
let srcSets: string[];
let setAttrSpy: ReturnType<typeof vi.spyOn> | undefined;
const flush = async () => {
  for (let i = 0; i < 6; i++) await act(async () => { await Promise.resolve(); });
};

beforeEach(async () => {
  resetSignedURLCache();
  setToken("tok-test");
  vi.stubGlobal("fetch", mockUrlSignFetch());
  forgetMarkdown();
  await loadReplyImages();
  await import("./ReplyImages");
  await import("./ExternalImageGate");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  srcSets = [];
  const origSetAttr = HTMLImageElement.prototype.setAttribute;
  setAttrSpy = vi.spyOn(HTMLImageElement.prototype, "setAttribute").mockImplementation(function (this: HTMLImageElement, name: string, value: string) {
    if (name.toLowerCase() === "src") srcSets.push(value);
    return origSetAttr.call(this, name, value);
  });
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  setAttrSpy?.mockRestore();
  Object.assign(getState(), { features: [] });
  resetSignedURLCache();
  vi.unstubAllGlobals();
});

/** Until `ready` holds (the runs' chunk resolves at its own pace under a loaded test run), at most about 3 s. */
const until = async (ready: () => boolean) => {
  for (let i = 0; i < 300 && !ready(); i++) await act(async () => { await new Promise((r) => setTimeout(r, 10)); });
};
const draw = async (text: string, askImages = false) => {
  await act(async () => root.render(<Markdown text={text} lineBreaks askImages={askImages} />));
  await flush();
  await until(() => host.querySelector("[data-reply-images]") !== null);
  await flush();
};
const thirdParty = () => srcSets.filter((s) => s.includes("img.example.com") && !s.includes("/api/v1/remote-image"));

describe("with the hub's remote image route", () => {
  beforeEach(() => Object.assign(getState(), { features: [REMOTE_IMAGES_FEATURE] }));

  it("draws a reply's pictures at once through the hub, never from their host", async () => {
    await draw(reply);
    const runs = host.querySelectorAll("[data-reply-images]");
    expect(runs).toHaveLength(2); // the pair under the line of text, and the lone one
    expect(runs[0].querySelectorAll("[data-reply-picture]")).toHaveLength(2);
    expect(runs[1].querySelectorAll("[data-reply-picture]")).toHaveLength(1);
    expect(host.querySelector("[data-external-image]")).toBeNull();
    expect(thirdParty()).toEqual([]);
    expect(srcSets.filter((s) => s.startsWith("/api/v1/remote-image?url=https%3A%2F%2Fimg.example.com%2F"))).toHaveLength(4);
    // the text around them stays, cut where it was
    expect(host.textContent).toContain("Kitchen (same post)");
    expect(host.textContent).toContain("It has a washer.");
    // the icon stays in its line, the line's height
    const icon = host.querySelector<HTMLImageElement>('img[alt="icon"]');
    expect(icon?.style.height).toBe("1.2em");
  });

  it("draws eight as six squares, the sixth counting two more, and a lone one its fixed height", async () => {
    await draw(Array.from({ length: 8 }, (_, i) => `![p${i}](https://img.example.com/${i}.jpg)`).join("\n") + "\n\ntext\n\n![one](https://img.example.com/one.jpg)");
    const [squares, lone] = [...host.querySelectorAll("[data-reply-images]")];
    expect(squares.querySelectorAll("[data-reply-picture]")).toHaveLength(6);
    expect(squares.textContent).toBe("+2");
    const box = lone.querySelector<HTMLElement>("[data-reply-picture]")!;
    expect(box.style.height).toBe("300px"); // its final height before it arrives (jsdom drops the width's min())
  });

  it("opens the viewer on every picture of the reply, at the one clicked", async () => {
    await draw(reply);
    await act(async () => host.querySelectorAll<HTMLElement>("[data-reply-picture]")[2].click());
    await act(async () => { await import("../views/chat/ImageViewer"); });
    await until(() => (document.body.textContent ?? "").includes("3 / 4"));
    expect(document.body.textContent).toContain("3 / 4");
  });

  it("groups adjacent virtual pictures and pages from a mounted gallery to an offscreen picture", async () => {
    host.setAttribute("data-chat-scroll", "");
    Object.defineProperty(host, "clientHeight", { value: 600 });
    Object.defineProperty(host, "clientWidth", { value: 800 });
    const photo = (i: number) => `![photo ${i}](https://img.example.com/${i}.jpg)`;
    const text = [photo(1), photo(2), ...Array(48).fill("Long paragraph. ".repeat(90)), photo(3)].join("\n\n");
    await act(async () => root.render(<Markdown text={text} virtualSessionKey="chat" virtualSegmentKey="reply" />));
    await until(() => host.querySelectorAll("[data-reply-picture]").length >= 2);
    expect(host.querySelectorAll("[data-virtual-blocks] [data-reply-images]")).toHaveLength(1);
    expect(host.querySelectorAll("[data-reply-picture]")).toHaveLength(2);
    expect(host.querySelector('[data-reply-picture-src$="/3.jpg"]')).toBeNull();
    await act(async () => host.querySelectorAll<HTMLElement>("[data-reply-picture]")[1].click());
    await act(async () => { await import("../views/chat/ImageViewer"); });
    await until(() => Boolean(document.querySelector('[role="dialog"]')));
    expect(document.body.textContent).toContain("2 / 3");
    await act(async () => { window.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowRight" })); });
    expect(document.body.textContent).toContain("3 / 3");
    expect(thirdParty()).toEqual([]);
  });

  it("offers comments only on readable pictures of a reply in a writable chat", async () => {
    const chat = { draftKey: "computer/gallery", title: "Gallery", canCompose: true, speaker: "Agent", images: () => [] };
    const renderChat = async (canCompose: boolean, replyItem?: string) => {
      await act(async () => root.render(
        <ChatActionsContext.Provider value={{ ...chat, canCompose }}>
          <Markdown text={reply} lineBreaks replyItem={replyItem} />
        </ChatActionsContext.Provider>,
      ));
    };
    const action = () => [...document.querySelectorAll<HTMLButtonElement>('[role="dialog"] button')]
      .find((button) => button.textContent === t("chat-comments.comment_image"));
    await renderChat(false, "reply-2");
    await until(() => Boolean(host.querySelector("[data-reply-picture]")));
    await act(async () => host.querySelector<HTMLElement>("[data-reply-picture]")!.click());
    await until(() => Boolean(document.querySelector('[role="dialog"] img[src]')));
    expect(action()).toBeUndefined();
    await renderChat(true);
    expect(action()).toBeUndefined();
    await renderChat(true, "reply-2");
    await flush();
    expect(action()?.disabled).toBe(false);
    await act(async () => document.querySelector('[role="dialog"] img')!.dispatchEvent(new Event("error")));
    expect(action()?.disabled).toBe(true);
  });

  it("keeps what other people wrote waiting for a click, then loads it through the hub", async () => {
    await draw(reply, true);
    expect(srcSets).toEqual([]);
    const asked = host.querySelectorAll<HTMLElement>('[data-reply-picture="asked"]');
    expect(asked).toHaveLength(2);
    await act(async () => asked[0].click());
    await flush();
    expect(srcSets).toHaveLength(2);
    expect(srcSets.every((s) => s.startsWith("/api/v1/remote-image?"))).toBe(true);
    expect(host.querySelector("[data-external-image=gate]")).not.toBeNull(); // the inline icon keeps its gate
  });
});

describe("without the route (an older hub)", () => {
  it("loads nothing until asked, as #8162 had it", async () => {
    await draw(reply);
    expect(srcSets).toEqual([]);
    expect(host.querySelectorAll('[data-reply-picture="asked"]')).toHaveLength(2);
    expect(host.querySelector("[data-external-image=gate]")).not.toBeNull();
  });
});
