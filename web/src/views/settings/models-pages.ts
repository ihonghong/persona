// Settings › Models is one page per layer of execution: where models come from (connections), what each computer can
// run (computers), one use's own model (uses), plus any sub-pages registered by enabled feature modules
// (core/module-host.ts `modelsPages`). This file is the tab's URL grammar: which page an address asks for, and which
// pages are available. No words here, so a link builder can use it off the first screen.
import { enabledModelsPageAnchors, enabledModelsPages } from "../../core/module-settings";
import {
  CORE_MODELS_PAGES,
  type CoreModelsPage,
  type ModuleModelsPage,
} from "../../core/module-host";

export { CORE_MODELS_PAGES, type CoreModelsPage };

/** A core Settings › Models page, or a page key registered by an enabled module. */
export type ModelsPage = CoreModelsPage | (string & {});

/** The query parameter that names the page: /settings?tab=models&view=connections. */
export const MODELS_VIEW_PARAM = "view";

export function isModelsPage(v: string | null | undefined, extras: readonly ModuleModelsPage[] = enabledModelsPages()): v is ModelsPage {
  if (!v) return false;
  return (CORE_MODELS_PAGES as readonly string[]).includes(v) || extras.some((p) => p.key === v);
}

// Every core place inside the tab a link or a search result can name: a section's element id, or a group's
// data-settings-group. A link from before the pages (#settings-providers, …) opens the page that holds its section.
const CORE_PAGE_OF_ANCHOR: Record<string, CoreModelsPage> = {
  "settings-providers": "connections",
  "settings-execution-channels": "connections",
  "execution-channels": "connections",
  "settings-model-groups": "connections",
  "settings-runtimes": "computers",
  "settings-discovered-tools": "computers",
  "discovered-tools": "computers",
  "settings-model-config": "uses",
  "model-profiles": "uses",
};

/** The page that holds `anchor`; null for a place neither core nor any enabled module knows (the shown page stays). */
export function modelsPageOfAnchor(anchor: string): ModelsPage | null {
  return CORE_PAGE_OF_ANCHOR[anchor] ?? enabledModelsPageAnchors().get(anchor) ?? null;
}

/** The page an address asks for, null when it names none (the hub's first page is shown). An open use (`purpose`)
 *  is on its page whatever else the address says; then the place its fragment names; then a provider to open or to
 *  add (`launcher=`, `add=1`: lib/readiness.ts), which the providers list takes; then the page it names. */
export function requestedModelsPage(search: string, hash: string, purpose: string | null): ModelsPage | null {
  if (purpose) return "uses";
  const anchored = hash.startsWith("#") ? modelsPageOfAnchor(hash.slice(1)) : null;
  if (anchored) return anchored;
  const q = new URLSearchParams(search);
  if (q.get("launcher") || q.get("add") === "1") return "connections";
  const view = q.get(MODELS_VIEW_PARAM);
  return isModelsPage(view) ? view : null;
}

/** The pages a hub has, in order: core pages (no Computers before the execution catalog), with each enabled module's
 *  Models page inserted before its `before` core page (or appended when omitted), excluding pages reported missing. */
export function availableModelsPages(
  has: { catalog: boolean; missing?: ReadonlySet<string> },
  extras: readonly ModuleModelsPage[] = enabledModelsPages(),
): ModelsPage[] {
  const core: CoreModelsPage[] = has.catalog ? ["connections", "computers", "uses"] : ["connections", "uses"];
  const visible = extras.filter((p) => !has.missing?.has(p.key));
  const out: ModelsPage[] = [];
  for (const c of core) {
    for (const e of visible) {
      if (e.before === c) out.push(e.key);
    }
    out.push(c);
  }
  for (const e of visible) {
    if (!e.before || !core.includes(e.before)) out.push(e.key);
  }
  return out;
}

/** The page to show: the one asked for when the hub has it, else its first. */
export function shownModelsPage(requested: ModelsPage | null, pages: readonly ModelsPage[]): ModelsPage {
  return requested && pages.includes(requested) ? requested : pages[0];
}
