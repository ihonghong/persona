// @vitest-environment jsdom
// The menu over selected words (#31799) has no rows of its own: every row comes from the registered
// core/message.selection-toolbar projection (selectionMenuEntries) plus the comment field's registered entry, and
// SelectionMenu.tsx only draws them. A row written by hand, in either file, fails here.
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../../i18n";
import type { PublicPlacements } from "../../lib/ui-placements-client";
import { WEB_UI_PLACEMENT_REGISTRY } from "../../lib/ui-placements-registry";
import { uIPlacementID, uIPlacementManagerID, uIPlacementRevision, uIPlacementScope, type UIPlacementBucket } from "../../lib/ui-placements-wire";
import {
  SELECTION_SAVE_ENTRY,
  SELECTION_TOOLBAR_DEFAULTS,
  SELECTION_TOOLBAR_ENTRY_IDS,
  SELECTION_TOOLBAR_REGION,
  resolveSelectionToolbarPlacements,
  selectionMenuEntries,
  type SelectionMenuEntryID,
  type SelectionToolbarEntryID,
} from "./selection-toolbar-placements";

let snapshot: PublicPlacements | undefined;
vi.mock("../../lib/ui-placements-client", async (original) => ({
  ...(await original<typeof import("../../lib/ui-placements-client")>()),
  usePublicUIPlacements: () => snapshot,
}));

const { CommentBar } = await import("./CommentBar");
const { preloadCommentBar } = await import("./CommentBarOverlay");

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const COPY = "core/message.selection-copy";
const SHARE = "core/message.selection-share";
const TRANSLATE = "core/message.selection-translate";
const SIDE = "core/message.selection-ask-on-side";
const IMAGE = "core/message.selection-add-image";

/** The labels the menu shows for each entry: the test's own copy of the mapping, so a row added in CommentBar without
 *  an entry, or an entry drawn under another label, shows up as a difference. */
const LABEL: Record<SelectionMenuEntryID, () => string> = {
  [COPY]: () => t("chat-messageactions.copy"),
  [SHARE]: () => t("chat-comments.share_image"),
  [TRANSLATE]: () => t("chat-messageactions.translate"),
  [SIDE]: () => t("side-question.action"),
  [IMAGE]: () => t("chat-comments.add_images"),
  [SELECTION_SAVE_ENTRY]: () => t("chat-comments.add_comment"),
};

const registered = (): Set<string> => {
  const region = WEB_UI_PLACEMENT_REGISTRY["conversation.message-selection"][0];
  return new Set<string>([...region.entries, SELECTION_SAVE_ENTRY]);
};

function snapshotWith(regular: Pick<UIPlacementBucket, "order" | "entries">): PublicPlacements {
  const owner = { kind: "hub_public", hub_scope: "hub-selection-menu-test", manager_id: uIPlacementManagerID("m-owner") } as const;
  const recommended: UIPlacementBucket = {
    scope: uIPlacementScope("global"),
    region_id: SELECTION_TOOLBAR_REGION,
    entries: SELECTION_TOOLBAR_ENTRY_IDS.map((id) => ({ id: uIPlacementID(id), visibility: SELECTION_TOOLBAR_DEFAULTS[id], binding: { hosts: ["web"] } })),
  };
  return {
    layout: {
      owner,
      revision: uIPlacementRevision("rev-1"),
      baseline: [recommended],
      overrides: [{ scope: uIPlacementScope("web:regular"), region_id: SELECTION_TOOLBAR_REGION, ...regular }],
    },
    recommendation: { digest: "digest-rev-1", baseline: [recommended] },
  };
}

describe("selectionMenuEntries", () => {
  const all = () => true;

  it("lists the projected entries in their order, the comment field before Add images, a divider per kind", () => {
    expect(selectionMenuEntries(SELECTION_TOOLBAR_ENTRY_IDS, all)).toEqual([
      { id: COPY, divider: false },
      { id: SHARE, divider: false },
      { id: TRANSLATE, divider: true },
      { id: SIDE, divider: false },
      { id: SELECTION_SAVE_ENTRY, divider: true },
      { id: IMAGE, divider: false },
    ]);
  });

  it("leaves out what is not offered and keeps a reordered layout's order", () => {
    const visible: SelectionToolbarEntryID[] = [IMAGE, TRANSLATE, COPY];
    expect(selectionMenuEntries(visible, (id) => id !== TRANSLATE)).toEqual([
      { id: SELECTION_SAVE_ENTRY, divider: false },
      { id: IMAGE, divider: false },
      { id: COPY, divider: true },
    ]);
    expect(selectionMenuEntries([COPY, SIDE], all).map((row) => row.id)).toEqual([COPY, SIDE, SELECTION_SAVE_ENTRY]);
    expect(selectionMenuEntries([], all)).toEqual([{ id: SELECTION_SAVE_ENTRY, divider: false }]);
  });

  it("only ever names registered entries", () => {
    const ids = registered();
    for (const row of selectionMenuEntries(SELECTION_TOOLBAR_ENTRY_IDS, all)) expect(ids.has(row.id)).toBe(true);
  });
});

describe("SelectionMenu.tsx is a renderer only", () => {
  const source = readFileSync(join(__dirname, "SelectionMenu.tsx"), "utf8").replace(/^\s*\/\/.*$/gm, "");

  it("names no action, label or handler and adds no row", () => {
    expect(source).not.toMatch(/\bt\(/); // no copy of its own
    expect(source).not.toMatch(/from\s+["'][^"']*i18n["']/);
    expect(source).not.toMatch(/core\/message\.|protected\//); // no entry it would add
    expect(source).not.toMatch(/\[\s*\{/); // no literal list of rows
    expect(source).not.toMatch(/onSelect:\s*(?:async\b|function\b|\([^)]*\)\s*=>(?!\s*void\b))/); // no handler of its own (its type is fine)
    expect(source.match(/<Menu\b/g)).toHaveLength(1);
    expect(source).toMatch(/items=\{rows\.map\(/);
  });
});

describe("the menu CommentBar opens over the words", () => {
  let host: HTMLDivElement;
  let root: Root;

  beforeAll(async () => {
    await initI18n("en");
    await preloadCommentBar();
  });

  beforeEach(() => {
    snapshot = undefined;
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
    Object.defineProperty(window, "innerWidth", { value: 1280, configurable: true });
    Object.defineProperty(window, "innerHeight", { value: 800, configurable: true });
    window.matchMedia = vi.fn().mockImplementation((query: string) => ({
      matches: query === "(any-pointer: fine)", media: query, addEventListener: () => {}, removeEventListener: () => {},
      addListener: () => {}, removeListener: () => {}, dispatchEvent: () => false,
    }));
  });

  afterEach(() => {
    act(() => root.unmount());
    host.remove();
    vi.restoreAllMocks();
  });

  const props = {
    selectionText: "The widget refreshes every 15 minutes",
    onSave: vi.fn(),
    onCancel: vi.fn(),
    onShareImage: vi.fn(),
    onSideQuestion: vi.fn(),
    onTranslateSelection: vi.fn(async () => "translated"),
    onAddImages: vi.fn(async () => {}),
  };
  // the label of each row (MenuRow's flex-1 span), without its shortcut hint or letter
  const rows = () => [...document.querySelectorAll('[role="menu"] [role^="menuitem"]')].map((row) => row.querySelector(".flex-1")?.textContent);
  const expected = (visible: readonly SelectionToolbarEntryID[]) => selectionMenuEntries(visible, () => true).map((row) => LABEL[row.id]());

  it("draws exactly the rows of the bundled projection", () => {
    act(() => root.render(<CommentBar {...props} menuAt={{ x: 40, y: 40 }} />));
    expect(rows()).toEqual(expected(resolveSelectionToolbarPlacements(undefined, "regular").visible));
    expect(rows()).toHaveLength(SELECTION_TOOLBAR_ENTRY_IDS.length + 1);
    expect(document.querySelector("[data-comment-bar]")?.getAttribute("data-menu-open")).toBe("true");
  });

  it("follows the user's layout: a hidden entry has no row, a moved one moves", () => {
    snapshot = snapshotWith({
      order: [uIPlacementID(TRANSLATE), uIPlacementID(COPY)],
      entries: [{ id: uIPlacementID(SHARE), visibility: "hidden" }],
    });
    const { visible } = resolveSelectionToolbarPlacements(snapshot, "regular");
    expect(visible).not.toContain(SHARE);
    act(() => root.render(<CommentBar {...props} menuAt={{ x: 40, y: 40 }} />));
    expect(rows()).toEqual(expected(visible));
    expect(rows()).not.toContain(t("chat-comments.share_image"));
  });

  it("updates the open menu and toolbar together without losing the comment field", () => {
    for (const visibility of ["hidden", "pinned", "hidden"] as const) {
      snapshot = snapshotWith({ entries: [{ id: uIPlacementID(SHARE), visibility }] });
      act(() => root.render(<CommentBar {...props} menuAt={{ x: 40, y: 40 }} />));
      expect(rows().includes(LABEL[SHARE]())).toBe(visibility === "pinned");
      expect(Boolean(document.querySelector(`[data-ui-placement="${SHARE}"]`))).toBe(visibility === "pinned");
      expect(rows()).toContain(LABEL[SELECTION_SAVE_ENTRY]());
    }
  });

  it("has no menu without a place to open it", () => {
    act(() => root.render(<CommentBar {...props} />));
    expect(document.querySelector('[role="menu"]')).toBeNull();
    expect(document.querySelector("[data-comment-bar]")?.hasAttribute("data-menu-open")).toBe(false);
  });
});
