// @vitest-environment jsdom
// Settings › Models as pages (#18378, #19426): core pages, module-registered pages and Computers rows,
// 404 fallback, state preservation across tab switches, and assistant resets.
import { act, useEffect, useState } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { connectModuleHub, loadedModule, MODULES_FEATURE, registerModule, resetModulesForTest, type ModuleModelsPageProps } from "../../core/module-host";
import { initI18n, t } from "../../i18n";
import { clearExecutionCatalogCache } from "../../lib/execution";
import { getState, reset, subscribe } from "../../lib/store";
import type { ModelsPage } from "./models-pages";
import { ModelsSettings } from "./ModelsSettings";

// The pages' own cards have their tests; here only where each is mounted.
vi.mock("./ModelConfiguration", () => ({
  ModelConfiguration: ({ open }: { open: string | null }) => <div data-card="model-config" data-open={open ?? undefined} />,
}));
vi.mock("./ExecutionChannelsCard", () => ({ ExecutionChannelsCard: () => <div data-card="channels" /> }));

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let status: { catalog: number; extraMissing: boolean };
let host: HTMLDivElement;
let root: Root;

const json = (body: unknown, code = 200) => new Response(JSON.stringify(body), { status: code, headers: { "content-type": "application/json" } });
const flush = async () => {
  for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); });
};

const onPage = vi.fn<(page: ModelsPage) => void>();
const onPurpose = vi.fn();

function SyntheticPage({ onMissing, onPage: go }: ModuleModelsPageProps) {
  const [draft, setDraft] = useState("");
  useEffect(() => {
    if (status.extraMissing) onMissing();
  }, [onMissing]);
  if (status.extraMissing) return null;
  return (
    <section id="settings-synthetic-page">
      <div data-card="synthetic-page">
        <input aria-label="Synthetic draft" value={draft} onChange={(e) => setDraft(e.target.value)} />
        <button type="button" onClick={() => go("connections")}>Go connections</button>
      </div>
    </section>
  );
}

function SyntheticComputerRow() {
  return <section id="settings-synthetic-row"><div data-card="synthetic-row" /></section>;
}

function registerSyntheticModule() {
  registerModule({
    id: "execution-pools",
    feature: "module.execution-pools",
    title: () => "Synthetic",
    description: () => "Synthetic",
    modelsPages: [{
      key: "synthetic",
      before: "connections",
      label: () => "Synthetic",
      hint: () => "Synthetic page hint.",
      anchors: ["settings-synthetic-page"],
    }],
    settingsRows: ["models.computers"],
    load: async () => ({
      modelsPages: { synthetic: SyntheticPage },
      settingsRows: { "models.computers": SyntheticComputerRow },
    }),
  });
}

async function mount(requested: ModelsPage | null, purpose: string | null = null, manager?: string) {
  await act(async () => {
    root.render(
      <ModelsSettings requested={requested} onPage={onPage} manager={manager} providers={<div data-card="providers" />} purpose={purpose} onPurpose={onPurpose} onProviders={() => {}} />,
    );
  });
  await flush();
}

const shown = () => host.querySelector("[data-models-page]")?.getAttribute("data-models-page");
const segments = () => [...host.querySelectorAll<HTMLButtonElement>('[role="radiogroup"] [role="radio"]')];
const labels = () => segments().map((b) => b.textContent);
/** The mocked cards on the page shown; one of a page opened before is kept, hidden. */
const cards = () => [...host.querySelectorAll<HTMLElement>("[data-card]")].filter((el) => !el.closest("[hidden]")).map((el) => el.dataset.card);
const panels = () => [...host.querySelectorAll<HTMLElement>("[data-models-panel]")].map((el) => `${el.dataset.modelsPanel}${el.hidden ? " (hidden)" : ""}`);

beforeEach(async () => {
  clearExecutionCatalogCache();
  await initI18n("en");
  reset();
  connectModuleHub(getState, subscribe);
  resetModulesForTest();
  Object.assign(getState(), { loaded: true, features: [MODULES_FEATURE], machines: [{ id: "m1", name: "Office Mac", online: true }] });
  status = { catalog: 200, extraMissing: false };
  onPage.mockClear();
  onPurpose.mockClear();
  vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL) => {
    const url = String(input);
    if (url.includes("/execution/catalog")) {
      return status.catalog === 200 ? json({ runtimes: [{ runtime: "codex" }], channels: [], machines: [] }) : json({ error: "not found" }, status.catalog);
    }
    return json({ error: "not found" }, 404);
  }));
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  reset();
  resetModulesForTest();
  vi.unstubAllGlobals();
});

describe("the pages a hub has", () => {
  it("shows core pages only when no module registers a Models page", async () => {
    await mount(null);
    expect(labels()).toEqual([
      t("execution.models_page_connections"),
      t("execution.models_page_computers"),
      t("execution.models_page_uses"),
    ]);
    expect(shown()).toBe("connections");
    expect(cards()).toEqual(["providers", "channels"]);
    // a link to a page not available opens the first page it has
    await mount("synthetic");
    expect(shown()).toBe("connections");
  });

  it("opens on a module-registered page when its module flag is on, and hides it when off", async () => {
    registerSyntheticModule();
    // hub publishes module flags without module.execution-pools -> off
    await mount(null);
    expect(labels()).toEqual([
      t("execution.models_page_connections"),
      t("execution.models_page_computers"),
      t("execution.models_page_uses"),
    ]);
    expect(shown()).toBe("connections");

    // hub turns module.execution-pools on -> Synthetic appears before Connections
    Object.assign(getState(), { loaded: true, features: [MODULES_FEATURE, "module.execution-pools"] });
    await act(async () => {
      root.render(
        <ModelsSettings requested={null} onPage={onPage} providers={<div data-card="providers" />} purpose={null} onPurpose={onPurpose} onProviders={() => {}} />,
      );
    });
    await act(async () => {
      await vi.waitFor(() => expect(loadedModule("execution-pools")).toBeDefined());
    });
    await flush();
    expect(labels()).toEqual([
      "Synthetic",
      t("execution.models_page_connections"),
      t("execution.models_page_computers"),
      t("execution.models_page_uses"),
    ]);
    expect(shown()).toBe("synthetic");
    expect(segments().map((b) => b.getAttribute("aria-checked"))).toEqual(["true", "false", "false", "false"]);
    expect(document.getElementById("settings-synthetic-page")).not.toBeNull();
    expect(panels()).toEqual(["synthetic", "connections (hidden)"]);
  });

  it("drops a module page when its component calls onMissing and resets when manager changes", async () => {
    registerSyntheticModule();
    Object.assign(getState(), { loaded: true, features: [MODULES_FEATURE, "module.execution-pools"] });
    status.extraMissing = true;
    await mount(null);
    expect(shown()).toBe("connections");
    expect(labels()).not.toContain("Synthetic");
    expect(cards()).toEqual(["providers", "channels"]);

    status.extraMissing = false;
    await mount("synthetic", null, "m-other");
    expect(shown()).toBe("synthetic");
    expect(labels()).toContain("Synthetic");
  });

  it("has no Computers page on a hub from before the execution catalog", async () => {
    status.catalog = 404;
    await mount("computers");
    expect(labels()).toEqual([t("execution.models_page_connections"), t("execution.models_page_uses")]);
    expect(shown()).toBe("connections");
  });
});

describe("each page", () => {
  it("keeps its sections' anchors and renders models.computers rows when a module is on", async () => {
    registerSyntheticModule();
    Object.assign(getState(), { loaded: true, features: [MODULES_FEATURE, "module.execution-pools"] });

    await mount("connections");
    expect(document.getElementById("settings-providers")?.querySelector('[data-card="providers"]')).not.toBeNull();
    expect(document.getElementById("settings-execution-channels")?.querySelector('[data-card="channels"]')).not.toBeNull();
    expect(document.getElementById("settings-model-config")).toBeNull();

    await mount("computers");
    expect(shown()).toBe("computers");
    expect(document.getElementById("settings-runtimes")).not.toBeNull();
    expect(document.getElementById("settings-synthetic-row")?.querySelector('[data-card="synthetic-row"]')).not.toBeNull();

    await mount("uses", "kb");
    expect(shown()).toBe("uses");
    expect(document.getElementById("settings-model-config")?.querySelector('[data-card="model-config"]')?.getAttribute("data-open")).toBe("kb");
    expect(cards()).toEqual(["model-config"]);
    expect(panels()).toEqual(["connections (hidden)", "computers (hidden)", "uses"]);
  });

  it("keeps what was typed on a page while another is looked at", async () => {
    registerSyntheticModule();
    Object.assign(getState(), { loaded: true, features: [MODULES_FEATURE, "module.execution-pools"] });
    await mount("synthetic");
    const input = () => host.querySelector<HTMLInputElement>('input[aria-label="Synthetic draft"]')!;
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input(), "Night shift");
      input().dispatchEvent(new Event("input", { bubbles: true }));
    });
    await mount("connections");
    expect(shown()).toBe("connections");
    expect(cards()).toEqual(["providers", "channels"]);
    await mount("synthetic");
    expect(input().value).toBe("Night shift");
    expect(panels()).toEqual(["synthetic", "connections (hidden)"]);
  });

  it("starts another assistant's pages over", async () => {
    registerSyntheticModule();
    Object.assign(getState(), { loaded: true, features: [MODULES_FEATURE, "module.execution-pools"] });
    await mount("connections");
    await mount("synthetic");
    expect(panels()).toEqual(["synthetic", "connections (hidden)"]);
    await mount("synthetic", null, "m-other");
    expect(panels()).toEqual(["synthetic"]);
  });

  it("says in one line what it is for", async () => {
    await mount("connections");
    expect(host.textContent).toContain(t("execution.models_page_connections_hint"));
    await mount("uses");
    expect(host.textContent).toContain(t("execution.models_page_uses_hint"));
    expect(host.textContent).not.toContain(t("execution.models_page_connections_hint"));
  });

  it("asks for the page a segment names, and lets a module page switch to another page", async () => {
    registerSyntheticModule();
    Object.assign(getState(), { loaded: true, features: [MODULES_FEATURE, "module.execution-pools"] });
    await mount(null);
    await act(async () => segments()[2].click());
    expect(onPage).toHaveBeenLastCalledWith("computers");
    const go = [...host.querySelectorAll("button")].find((b) => b.textContent?.trim() === "Go connections");
    await act(async () => go!.click());
    expect(onPage).toHaveBeenLastCalledWith("connections");
  });
});
