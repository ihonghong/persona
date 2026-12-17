// @vitest-environment jsdom
import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { act, useState } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  window.matchMedia ??= ((query: string) => ({ matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
});
vi.mock("./ConfigurationManager", () => ({ ConfigurationManager: ({ children }: { children: (id: string) => unknown }) => children("assistant") }));
vi.mock("./ModelProfiles", () => ({ ModelProfiles: () => null }));
vi.mock("./SafetyApprovalsSettings", () => ({ SafetyApprovalsSettings: () => null }));
const toasts = vi.hoisted(() => [] as string[]);
vi.mock("../../ui/atoms", async (original) => ({ ...await original<typeof import("../../ui/atoms")>(), toast: (text: string) => { toasts.push(text); } }));
import { initI18n } from "../../i18n";
import { MANAGER_HEADER } from "../../lib/manager-choice";
import type { ModelConfigurationBody } from "../../lib/model-config";
import { getState, reset as resetStore } from "../../lib/store";
import { ModelConfiguration } from "./ModelConfiguration";
import { ModelSwitchAllCard } from "./ModelSwitchAllCard";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

// Each fixture is named in full, so scripts/ci/paths.py knows which two files this test reads (a path built from a
// variable would make every file under spec/fixtures an input of the web check).
const fixture = (file: string) => JSON.parse(readFileSync(file, "utf8"));
const catalogs = fixture(resolve(import.meta.dirname, "../../../../spec/fixtures/model-inheritance/catalogs.json")) as { inheritance: ModelConfigurationBody };
const switchAll = fixture(resolve(import.meta.dirname, "../../../../spec/fixtures/model-switch-all/commands.json")) as Record<string, unknown[]>;
const json = (value: unknown, status = 200) => new Response(JSON.stringify(value), { status });

describe("Switch all models on the Everyday models card (#30020)", () => {
  let host: HTMLDivElement;
  let root: Root;
  const flush = async () => { for (let i = 0; i < 10; i++) await act(async () => { await Promise.resolve(); }); };
  const q = <T extends Element = HTMLElement>(id: string) => host.querySelector<T & HTMLElement>(`[data-testid="${id}"]`);
  const click = async (id: string) => { await act(async () => q(id)!.click()); await flush(); };
  const pick = async (id: string, value: string) => {
    const el = q<HTMLSelectElement>(id)!;
    await act(async () => { el.value = value; el.dispatchEvent(new Event("change", { bubbles: true })); });
    await flush();
  };

  function catalog(switchAllOn: boolean): ModelConfigurationBody {
    const copy = structuredClone(catalogs.inheritance);
    copy.override_writes = true;
    copy.switch_all = switchAllOn;
    return copy;
  }

  interface Answers {
    switchAll?: (sent: { dry_run: boolean; expected_revision: string }) => Response | undefined;
    switchAllAsync?: (sent: { dry_run: boolean; expected_revision: string }) => Promise<Response | undefined>;
    restore?: () => Response | undefined;
    catalog?: () => ModelConfigurationBody;
    other?: (url: string, method: string, sent: unknown) => Response | undefined;
  }

  async function render(
    body: ModelConfigurationBody,
    calls: { url: string; body?: unknown; method?: string; headers?: Headers }[],
    answers: Answers = {},
    options: { directCard?: boolean } = {},
  ) {
    const preview = structuredClone(switchAll.ModelSwitchAllResult[0]) as { dry_run: boolean; applied: boolean; undo_receipt?: string };
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      const sent = init?.body ? JSON.parse(String(init.body)) : undefined;
      calls.push({ url, body: sent, method: init?.method ?? "GET", headers: new Headers(init?.headers) });
      const other = answers.other?.(url, init?.method ?? "GET", sent);
      if (other) return other;
      if (url.includes("/model-config/switch-sources")) return json(switchAll.ModelSwitchSources[0]);
      if (url.includes("/model-config/switch-all")) {
        const asyncAnswer = await answers.switchAllAsync?.(sent);
        if (asyncAnswer) return asyncAnswer;
        const answer = answers.switchAll?.(sent);
        if (answer) return answer;
        return json(sent.dry_run ? { ...preview, dry_run: true, applied: false, undo_receipt: undefined } : { ...preview, dry_run: false, applied: true, undo_receipt: "receipt-1" });
      }
      if (url.includes("/model-config/overrides/restore")) return answers.restore?.() ?? json({ restored: [] });
      if (url.includes("/model-config")) return json(answers.catalog?.() ?? body);
      return json({ error: "not found" }, 404);
    }));
    function Harness() {
      const [manager, setManager] = useState("assistant");
      const [open, onOpen] = useState<string | null>(null);
      if (options.directCard) {
        return <>
          <button data-testid="change-switch-all-manager" onClick={() => setManager("work")}>Change manager</button>
          <ModelSwitchAllCard manager={manager} revision={body.overrides_revision ?? ""} onChanged={() => {}} />
        </>;
      }
      return <ModelConfiguration open={open} onOpen={onOpen} onProviders={() => {}} />;
    }
    await act(async () => root.render(<Harness />));
    await flush();
  }

  beforeEach(async () => {
    await initI18n("en");
    resetStore();
    Object.assign(getState(), { features: [], machines: [], sessions: {}, assistant: undefined });
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
  });

  afterEach(async () => {
    act(() => root.unmount());
    host.remove();
    vi.unstubAllGlobals();
    resetStore();
    await initI18n("zh-Hans");
  });

  it("is hidden when the Manager or the Hub does not offer it", async () => {
    await render(catalog(false), []);
    expect(q("model-effective-overview")).not.toBeNull();
    expect(q("switch-all-open")).toBeNull();
  });

  it("previews with the catalog revision, applies the same request and undoes with the receipt", async () => {
    const calls: { url: string; body?: unknown }[] = [];
    const body = catalog(true);
    await render(body, calls);
    await click("switch-all-open");
    expect(q("switch-all-apply")).toHaveProperty("disabled", true);
    const sources = switchAll.ModelSwitchSources[0] as { sources: { provider: string }[] };
    await pick("switch-all-source", sources.sources[0].provider);
    expect(q<HTMLInputElement>("switch-all-followDefaults")!.checked).toBe(false);
    await click("switch-all-preview");
    const previewCall = calls.find((c) => c.url.includes("/switch-all"))!;
    expect(previewCall.body).toMatchObject({ provider: sources.sources[0].provider, dry_run: true, expected_revision: body.overrides_revision, follow_defaults: false });
    expect(q("switch-all-preview-list")).not.toBeNull();
    await click("switch-all-apply");
    const applyCall = calls.filter((c) => c.url.includes("/switch-all")).at(-1)!;
    expect(applyCall.body).toMatchObject({ dry_run: false, expected_revision: body.overrides_revision });
    await click("switch-all-undo");
    const restore = calls.find((c) => c.url.includes("/overrides/restore"));
    expect(restore?.body).toEqual({ undo_receipt: "receipt-1" });
  });

  // #30107 review: the hub checks expected_revision before a dry run, so a stale revision refused every later preview.
  it("reloads the catalog on a 409 and previews with the new revision", async () => {
    const calls: { url: string; body?: unknown }[] = [];
    const body = catalog(true);
    let loads = 0;
    await render(body, calls, {
      catalog: () => ({ ...body, overrides_revision: ++loads > 1 ? "rev-new" : body.overrides_revision }),
      switchAll: (sent) => (sent.expected_revision === "rev-new" ? undefined : json({ error: "changed" }, 409)),
    });
    await click("switch-all-open");
    const sources = switchAll.ModelSwitchSources[0] as { sources: { provider: string }[] };
    await pick("switch-all-source", sources.sources[0].provider);
    await click("switch-all-preview");
    expect(host.querySelector('[data-testid="switch-all-panel"] [role="alert"]')?.textContent).toContain("preview again");
    expect(loads).toBeGreaterThan(1);
    await click("switch-all-preview");
    expect(calls.filter((c) => c.url.includes("/switch-all")).at(-1)?.body).toMatchObject({ dry_run: true, expected_revision: "rev-new" });
    expect(q("switch-all-preview-list")).not.toBeNull();
  });

  // #30107 review: an Undo that fails says so on the banner, where Undo is; an expired receipt takes Undo away.
  for (const [status, words] of [[410, "10 minutes"], [409, "changed after the switch"]] as const) {
    it(`says a ${status} Undo on the banner and takes Undo away`, async () => {
      await render(catalog(true), [], { restore: () => json({ error: "no" }, status) });
      await click("switch-all-open");
      const sources = switchAll.ModelSwitchSources[0] as { sources: { provider: string }[] };
      await pick("switch-all-source", sources.sources[0].provider);
      await click("switch-all-preview");
      await click("switch-all-apply");
      await click("switch-all-undo");
      expect(q("switch-all-undo-error")?.textContent).toContain(words);
      expect(q("switch-all-undo")).toBeNull();
    });
  }
  // The entry says how many are pinned, a direction lead can be pinned and returned to the defaults
  // with a toast each, a switch says first how many pinned ones it will skip, and its preview lists them.
  it("pins and unpins direction leads and says what a switch will skip", async () => {
    const calls: { url: string; body?: unknown; method?: string }[] = [];
    const listed = structuredClone(switchAll.ModelDirectionPins[0]) as { pins: { direction_id: string; provider: string; model?: string }[]; leads: { direction_id: string; title: string; pinned?: boolean }[] };
    const picks = structuredClone(switchAll.ModelConversationPicks[0]) as { conversations: { session_id: string; pinned?: boolean }[] };
    picks.conversations[0].pinned = true;
    const preview = structuredClone(switchAll.ModelSwitchAllResult[0]) as { skipped: unknown[] };
    preview.skipped = [...preview.skipped, { kind: "conversation", id: picks.conversations[0].session_id, name: "Pinned chat", code: "pinned_conversation", reason: "pinned" }];
    await render(catalog(true), calls, {
      other: (url, method, sent) => {
        if (url.endsWith("/model-config/direction-pins")) return json(listed);
        if (url.includes("/model-config/conversation-picks")) return json(picks);
        if (url.includes("/model-config/direction-pins/") && method === "PUT") {
          const id = decodeURIComponent(url.split("/").at(-1)!);
          const pin = { direction_id: id, ...(sent as object) } as { direction_id: string; provider: string };
          listed.pins.push(pin);
          return json(pin);
        }
        if (url.includes("/model-config/direction-pins/") && method === "DELETE") {
          listed.pins = listed.pins.filter((p) => !url.endsWith(p.direction_id));
          return json({ removed: true });
        }
        if (url.includes("/model-config/switch-all")) return json({ ...preview, dry_run: true, applied: false, undo_receipt: undefined });
        return undefined;
      },
    });
    expect(q("switch-all-pinned-count")?.textContent).toBe("Pinned directions: 1 · Pinned conversations: 1");
    await click("switch-all-open");
    expect(q("direction-pin-status-s-lead")?.textContent).toBe("Claude Code · claude-default · high");
    expect(q("direction-pin-status-s-lead-2")?.textContent).toBe("Follows the defaults");
    expect(q("switch-all-will-skip")?.textContent).toBe("Pinned directions to skip: 1");
    await click("switch-all-followDefaults");
    expect(q("switch-all-will-skip")?.textContent).toBe("Pinned to skip — directions: 1, conversations: 1");

    await click("direction-pin-s-lead-2");
    await pick("direction-pin-model", "claude-small");
    await click("direction-pin-save");
    const put = calls.find((c) => c.method === "PUT" && c.url.includes("/direction-pins/s-lead-2"));
    expect(put?.body).toEqual({ provider: "launcher.claude", model: "claude-small" });
    expect(toasts).toContain("Pinned “Docs lead” to Claude Code · claude-small");
    expect(q("direction-pin-status-s-lead-2")?.textContent).toBe("Claude Code · claude-small");
    expect(q("switch-all-will-skip")?.textContent).toBe("Pinned to skip — directions: 2, conversations: 1");

    await click("direction-unpin-s-lead");
    expect(calls.some((c) => c.method === "DELETE" && c.url.includes("/direction-pins/s-lead"))).toBe(true);
    expect(toasts).toContain("“Release lead” now follows the global defaults");
    expect(q("direction-pin-status-s-lead")?.textContent).toBe("Follows the defaults");

    const sources = switchAll.ModelSwitchSources[0] as { sources: { provider: string }[] };
    await pick("switch-all-source", sources.sources[0].provider);
    await click("switch-all-preview");
    expect(q("switch-all-pinned-skipped")?.textContent).toContain("Pinned, skipped (1)");
    expect(q(`switch-all-pinned-skip-${picks.conversations[0].session_id}`)?.textContent).toContain("Pinned chat");
  });

  // Audit A19: the list says each source's health and the quota it has left, and under the pickers for the chosen one.
  it("shows each source's health and remaining quota", async () => {
    await render(catalog(true), []);
    await click("switch-all-open");
    const options = [...q<HTMLSelectElement>("switch-all-source")!.querySelectorAll("option")].map((o) => o.textContent);
    expect(options).toContain("Claude Code (62% left)");
    expect(options).toContain("Managed channel (Quota is low.)");
    expect(options).toContain("Fixture API (status unknown)");
    await pick("switch-all-source", "launcher.claude");
    expect(q("switch-all-source-status")?.textContent).toBe("Claude Code: 62% left");
    await pick("switch-all-source", "launcher.channel");
    expect(q("switch-all-source-status")?.textContent).toBe("Managed channel: Quota is low.");
  });

  // Audit A15: the preview lists the conversations that will follow (folded), next to the pinned ones it skips.
  it("lists the conversations that will follow with their role, model, time and next turn", async () => {
    const preview = structuredClone(switchAll.ModelSwitchAllResult[0]) as { conversations: Record<string, unknown>[]; skipped: unknown[] };
    preview.conversations = [
      ...preview.conversations,
      { session_id: "s-lead", machine_id: "server", title: "Release lead", current: { provider: "launcher.codex", model: "codex-model" }, role: "supervisor", other_engine: true },
      { session_id: "s-other", machine_id: "server", title: "Notes", current: { provider_name: "Claude Code", model: "claude-small" }, role: "other", launcher_change: true },
    ];
    preview.skipped = [...preview.skipped, { kind: "conversation", id: "s-pinned", name: "Pinned chat", code: "pinned_conversation", reason: "pinned" }];
    await render(catalog(true), [], { other: (url) => (url.includes("/model-config/switch-all") ? json({ ...preview, dry_run: true, applied: false }) : undefined) });
    await click("switch-all-open");
    await pick("switch-all-source", "launcher.claude");
    await click("switch-all-followDefaults");
    await click("switch-all-preview");
    expect(q("switch-all-conversations")?.textContent).toContain("Conversations that will follow the defaults (3)");
    expect(q("switch-all-conversation-session-1")).toBeNull();
    await click("switch-all-conversations-toggle");
    const main = q("switch-all-conversation-session-1")!.textContent;
    expect(main).toContain("Main conversation");
    expect(main).toContain("launcher.claude · claude-small · Chosen in the conversation ·");
    expect(q("switch-all-conversation-session-1")!.querySelector("time")?.getAttribute("datetime")).toBe("2026-12-01T08:00:00Z");
    expect(q("switch-all-conversation-s-lead")?.textContent).toContain("Supervisor");
    expect(q("switch-all-conversation-s-lead")?.textContent).toContain("Hands off next message");
    expect(q("switch-all-conversation-s-other")?.textContent).toContain("New launcher next turn");
    expect(q("switch-all-conversation-s-other")?.textContent).not.toContain("Supervisor");
    // A pinned conversation is listed once, under "Pinned, skipped", never among those that follow.
    expect(q("switch-all-conversation-s-pinned")).toBeNull();
    expect(q("switch-all-pinned-skip-s-pinned")).not.toBeNull();
  });

  // Audit A11: assistant.follow_defaults_across_agents is saved at once, refreshes the preview and says when conversation
  // segments are off (it cannot take effect then).
  it("saves following the defaults to another kind of agent and says when segments are off", async () => {
    const calls: { url: string; body?: unknown; method?: string; headers?: Headers }[] = [];
    let saved = false;
    await render(catalog(true), calls, {
      other: (url, method, sent) => {
        if (url.endsWith("/assistant/segments")) return json({ enabled: false });
        if (url.endsWith("/assistant") && method === "PUT") {
          saved = (sent as { follow_defaults_across_agents: boolean }).follow_defaults_across_agents;
          return json({ manager: "assistant", follow_defaults_across_agents: saved });
        }
        if (url.endsWith("/assistant")) return json({ manager: "assistant", follow_defaults_across_agents: saved });
        return undefined;
      },
    });
    await click("switch-all-open");
    const toggle = q("switch-all-across")!.querySelector<HTMLButtonElement>("[role=switch]")!;
    expect(toggle.getAttribute("aria-checked")).toBe("false");
    expect(q("switch-all-across-needs-segments")).toBeNull();
    await pick("switch-all-source", "launcher.claude");
    await click("switch-all-preview");
    expect(q("switch-all-preview-list")).not.toBeNull();
    await act(async () => toggle.click());
    await flush();
    const put = calls.find((c) => c.method === "PUT" && c.url.endsWith("/assistant"));
    expect(put?.body).toEqual({ follow_defaults_across_agents: true });
    // The write names its manager in the header, not only in the query (docs/protocol/protocol.md).
    expect(put?.headers?.get(MANAGER_HEADER)).toBeTruthy();
    expect(put?.url).not.toContain("manager=");
    expect(q("switch-all-across")!.querySelector("[role=switch]")?.getAttribute("aria-checked")).toBe("true");
    expect(q("switch-all-across-needs-segments")?.textContent).toContain("conversation segments");
    expect(q("switch-all-preview-list")).toBeNull();
  });

  it("shows no cross-agent switch on a server without the setting, and puts it back when saving fails", async () => {
    await render(catalog(true), [], { other: (url) => (url.endsWith("/assistant") ? json({ manager: "assistant" }) : undefined) });
    await click("switch-all-open");
    expect(q("switch-all-across")).toBeNull();
    act(() => root.unmount());
    root = createRoot(host);
    await render(catalog(true), [], {
      other: (url, method) => (url.endsWith("/assistant") ? (method === "PUT" ? json({ error: "nope" }, 500) : json({ follow_defaults_across_agents: false })) : undefined),
    });
    await click("switch-all-open");
    const toggle = q("switch-all-across")!.querySelector<HTMLButtonElement>("[role=switch]")!;
    await act(async () => toggle.click());
    await flush();
    expect(q("switch-all-across")!.querySelector("[role=switch]")?.getAttribute("aria-checked")).toBe("false");
    expect(toasts.at(-1)).toContain("Couldn't save");
  });

  it("says nothing about pins on a server without them", async () => {
    await render(catalog(true), [], { other: (url) => (url.includes("direction-pins") || url.includes("conversation-picks") ? json({ error: "not found" }, 404) : undefined) });
    expect(q("switch-all-pinned-count")).toBeNull();
    await click("switch-all-open");
    expect(q("direction-pins-section")).toBeNull();
    expect(q("switch-all-will-skip")).toBeNull();
  });

  // The hub relays a model write only to the Manager its X-Persona-Manager header names (docs/protocol/protocol.md,
  // #30530): the preview, the switch, its Undo and a direction pin's Pin and Follow the defaults all name this page's.
  it("names the page's Manager in the header of every write", async () => {
    const calls: { url: string; body?: unknown; method?: string; headers?: Headers }[] = [];
    const listed = structuredClone(switchAll.ModelDirectionPins[0]) as { pins: { direction_id: string; provider: string }[]; leads: unknown[] };
    await render(catalog(true), calls, {
      other: (url, method, sent) => {
        if (url.endsWith("/model-config/direction-pins")) return json(listed);
        if (url.includes("/model-config/direction-pins/") && method === "PUT") {
          const pin = { direction_id: decodeURIComponent(url.split("/").at(-1)!), ...(sent as object) } as { direction_id: string; provider: string };
          listed.pins = [...listed.pins.filter((p) => p.direction_id !== pin.direction_id), pin];
          return json(pin);
        }
        if (url.includes("/model-config/direction-pins/") && method === "DELETE") {
          listed.pins = listed.pins.filter((p) => !url.endsWith(p.direction_id));
          return json({ removed: true });
        }
        return undefined;
      },
    });
    await click("switch-all-open");
    await click("direction-pin-s-lead-2");
    await click("direction-pin-save");
    await click("direction-unpin-s-lead");
    const sources = switchAll.ModelSwitchSources[0] as { sources: { provider: string }[] };
    await pick("switch-all-source", sources.sources[0].provider);
    await click("switch-all-preview");
    await click("switch-all-apply");
    await click("switch-all-undo");
    const writes = calls.filter((c) => c.method !== "GET").map((c) => `${c.method} ${new URL(c.url, "http://hub").pathname.replace(/^.*\/model-config/, "")} ${c.headers?.get(MANAGER_HEADER)}`);
    expect(writes).toEqual([
      "PUT /direction-pins/s-lead-2 assistant",
      "DELETE /direction-pins/s-lead assistant",
      "POST /switch-all assistant",
      "POST /switch-all assistant",
      "POST /overrides/restore assistant",
    ]);
  });

  // The hub replaces a whole pin on PUT, so editing one keeps the effort it was pinned with (#30528 review).
  it("keeps a direction pin's effort when its model is edited", async () => {
    const calls: { url: string; body?: unknown; method?: string }[] = [];
    const listed = structuredClone(switchAll.ModelDirectionPins[0]) as { pins: { direction_id: string; provider: string; model?: string; effort?: string }[]; leads: unknown[] };
    await render(catalog(true), calls, {
      other: (url, method, sent) => {
        if (url.endsWith("/model-config/direction-pins")) return json(listed);
        if (url.includes("/model-config/direction-pins/") && method === "PUT") {
          const pin = { direction_id: decodeURIComponent(url.split("/").at(-1)!), ...(sent as object) } as { direction_id: string; provider: string };
          listed.pins = [...listed.pins.filter((p) => p.direction_id !== pin.direction_id), pin];
          return json(pin);
        }
        return undefined;
      },
    });
    await click("switch-all-open");
    expect(q("direction-pin-status-s-lead")?.textContent).toBe("Claude Code · claude-default · high");
    await click("direction-pin-s-lead");
    await pick("direction-pin-model", "claude-small");
    await click("direction-pin-save");
    const put = calls.find((c) => c.method === "PUT" && c.url.includes("/direction-pins/s-lead"));
    expect(put?.body).toEqual({ provider: "launcher.claude", model: "claude-small", effort: "high" });
    expect(toasts).toContain("Pinned “Release lead” to Claude Code · claude-small · high");
    expect(q("direction-pin-status-s-lead")?.textContent).toBe("Claude Code · claude-small · high");
  });

  // A former lead's pin is kept but not applied (the hub skips only current leads), so it is not counted (#30528 review).
  it("counts only current leads' pins as directions a switch skips", async () => {
    const listed = structuredClone(switchAll.ModelDirectionPins[0]) as { pins: { direction_id: string; provider: string }[]; leads: unknown[] };
    listed.pins.push({ direction_id: "s-former-lead", provider: "launcher.claude" });
    await render(catalog(true), [], { other: (url) => (url.endsWith("/model-config/direction-pins") ? json(listed) : undefined) });
    expect(q("switch-all-pinned-count")?.textContent).toBe("Pinned directions: 1");
    await click("switch-all-open");
    expect(q("switch-all-will-skip")?.textContent).toBe("Pinned directions to skip: 1");
    expect(q("direction-pin-row-s-former-lead")).toBeNull();
  });

  it("hides balanced pool mode when the server does not advertise balanced", async () => {
    const older = structuredClone(switchAll.ModelSwitchSources[0]) as { balanced?: boolean; sources: unknown[] };
    delete older.balanced;
    await render(catalog(true), [], { other: (url) => (url.includes("/switch-sources") ? json(older) : undefined) });
    await click("switch-all-open");
    expect(q("switch-all-mode-balanced")).toBeNull();
    expect(q("switch-all-source")).not.toBeNull();
  });

  it("previews and applies a balanced pool with sources[], auto-created profile notice, and X-Persona-Manager", async () => {
    const calls: { url: string; body?: unknown; method?: string; headers?: Headers }[] = [];
    const balPreview = structuredClone(switchAll.ModelSwitchAllResult[0]) as Record<string, unknown>;
    balPreview.will_create_profile = true;
    balPreview.active_profile_id = "balanced";
    balPreview.active_profile_name = "Balanced";
    await render(catalog(true), calls, {
      switchAll: (sent) => json(sent.dry_run
        ? { ...balPreview, dry_run: true, applied: false, undo_receipt: undefined }
        : { ...balPreview, dry_run: false, applied: true, created_profile: true, undo_receipt: "bal-receipt" }),
    });
    await click("switch-all-open");
    // Default mode is single source.
    expect(q("switch-all-source")).not.toBeNull();
    await click("switch-all-mode-balanced");
    expect(q("switch-all-balanced-picker")).not.toBeNull();
    expect(q("switch-all-preview")).toHaveProperty("disabled", true);
    // Checking 1 launcher + 1 API is still < 2 launcher/managed sources.
    await click("switch-all-balanced-source-launcher.claude");
    await click("switch-all-balanced-source-fixture-api");
    expect(q("switch-all-preview")).toHaveProperty("disabled", true);
    // Adding a second launcher/managed source enables preview and allows picking a per-source model.
    await click("switch-all-balanced-source-launcher.channel");
    await pick("switch-all-balanced-model-launcher.claude", "claude-small");
    expect(q("switch-all-preview")).toHaveProperty("disabled", false);

    await click("switch-all-preview");
    const previewCall = calls.filter((c) => c.url.includes("/switch-all")).at(-1)!;
    expect(previewCall.headers?.get(MANAGER_HEADER)).toBe("assistant");
    expect(previewCall.body).toMatchObject({
      provider: "launcher.claude",
      sources: [
        { provider: "launcher.claude", model: "claude-small" },
        { provider: "fixture-api" },
        { provider: "launcher.channel" },
      ],
      include_tiers: true,
      dry_run: true,
    });
    expect(q("switch-all-will-create-profile")?.textContent).toContain("Balanced");
    expect(q("switch-all-balanced-badge-core")?.textContent).toBe("Balanced pool");
    expect(q("switch-all-preview-list")?.textContent).toContain("Claude Code · claude-default · xhigh + Codex · codex-model · xhigh");

    await click("switch-all-apply");
    const applyCall = calls.filter((c) => c.url.includes("/switch-all")).at(-1)!;
    expect(applyCall.headers?.get(MANAGER_HEADER)).toBe("assistant");
    expect(applyCall.body).toMatchObject({ dry_run: false, sources: [{ provider: "launcher.claude", model: "claude-small" }, { provider: "fixture-api" }, { provider: "launcher.channel" }] });

    await click("switch-all-undo");
    const restoreCall = calls.find((c) => c.url.includes("/overrides/restore"))!;
    expect(restoreCall.headers?.get(MANAGER_HEADER)).toBe("assistant");
    expect(restoreCall.body).toEqual({ undo_receipt: "bal-receipt" });
  });

  it("shows pick source and time in conversation preview and handles legacy picks without a source", async () => {
    const hourAgo = new Date(Date.now() - 2 * 3600_000).toISOString();
    const preview = structuredClone(switchAll.ModelSwitchAllResult[0]) as { conversations: Record<string, unknown>[] };
    preview.conversations = [
      { session_id: "s-app", machine_id: "server", title: "Main chat", current: { provider: "launcher.claude", provider_name: "Claude Code", model: "claude-small" }, role: "main", source: "app", picked_at: hourAgo },
      { session_id: "s-tier", machine_id: "server", title: "Tier run", current: { provider: "launcher.claude", provider_name: "Claude Code", model: "claude-small" }, role: "other", source: "tier", picked_at: hourAgo },
      { session_id: "s-chat", machine_id: "server", title: "Lark cmd", current: { provider: "launcher.claude", provider_name: "Claude Code", model: "claude-small" }, role: "supervisor", source: "chat" },
      { session_id: "s-lastgood", machine_id: "server", title: "Restored", current: { provider: "launcher.claude", provider_name: "Claude Code", model: "claude-small" }, role: "other", source: "last_good", picked_at: hourAgo },
      { session_id: "s-legacy", machine_id: "server", title: "Older pick", current: { provider: "launcher.claude", provider_name: "Claude Code", model: "claude-small" }, role: "other", picked_at: hourAgo },
    ];
    await render(catalog(true), [], { switchAll: () => json({ ...preview, dry_run: true, applied: false, undo_receipt: undefined }) });
    await click("switch-all-open");
    await pick("switch-all-source", "launcher.claude");
    await click("switch-all-followDefaults");
    await click("switch-all-preview");
    await click("switch-all-conversations-toggle");
    expect(q("switch-all-conversation-s-app")?.textContent).toContain("Chosen in the conversation ·");
    expect(q("switch-all-conversation-s-tier")?.textContent).toContain("Started on a tier ·");
    expect(q("switch-all-conversation-s-chat")?.textContent).toContain("Set by a chat command");
    expect(q("switch-all-conversation-s-lastgood")?.textContent).toContain("Put back on the last working setting ·");
    // Legacy pick without source falls back to "Model set <time>" without error.
    expect(q("switch-all-conversation-s-legacy")?.textContent).toContain("Model set ");
  });

  // Audit A4: "Also replace balanced pools" (tiers_mode) sits under Agent presets, off by default, enabled only when
  // Agent presets are checked in single-source mode, hidden in balanced-pool mode, and surfaced in the preview.
  it("controls tiers_mode under Agent presets, hides it in balanced mode, and surfaces replacing balanced pools in preview", async () => {
    const calls: { url: string; body?: unknown; method?: string; headers?: Headers }[] = [];
    const presetChange = {
      kind: "preset",
      id: "economy",
      name: "economy",
      before: { provider: "launcher.codex", provider_name: "Codex", model: "codex-model", effort: "low" },
      after: { provider: "launcher.claude", provider_name: "Claude Code", model: "claude-default", effort: "low" },
    };
    const baseResult = structuredClone(switchAll.ModelSwitchAllResult[0]) as {
      changes: Record<string, unknown>[];
      skipped: Record<string, unknown>[];
    };
    await render(catalog(true), calls, {
      switchAll: (sent) => {
        const req = sent as { dry_run: boolean; tiers_mode?: string };
        const result = structuredClone(baseResult);
        if (req.tiers_mode === "all") {
          result.changes = [result.changes[0], presetChange];
          result.skipped = result.skipped.filter((s) => s.code !== "balanced_kept");
        } else {
          result.changes = [result.changes[0]];
        }
        return json({ ...result, dry_run: req.dry_run, applied: !req.dry_run, undo_receipt: req.dry_run ? undefined : "receipt-tiers" });
      },
    });
    await click("switch-all-open");
    const sub = () => q<HTMLInputElement>("switch-all-replaceBalancedTiers");
    // Off and disabled until Agent presets are checked.
    expect(sub()?.checked).toBe(false);
    expect(sub()?.disabled).toBe(true);

    // Without include_tiers, tiers_mode is omitted.
    await pick("switch-all-source", "launcher.claude");
    await click("switch-all-preview");
    expect((calls.filter((c) => c.url.includes("/switch-all")).at(-1)?.body as Record<string, unknown>).tiers_mode).toBeUndefined();

    // Checking include_tiers enables the sub-option, still off by default -> tiers_mode: "keep_balanced".
    await click("switch-all-includeTiers");
    expect(sub()?.disabled).toBe(false);
    expect(sub()?.checked).toBe(false);
    await click("switch-all-preview");
    const keepCall = calls.filter((c) => c.url.includes("/switch-all")).at(-1)!;
    expect(keepCall.headers?.get(MANAGER_HEADER)).toBe("assistant");
    expect(keepCall.body).toMatchObject({ include_tiers: true, tiers_mode: "keep_balanced", dry_run: true });
    expect(q("switch-all-replace-balanced-notice")).toBeNull();

    // Turning on "Also replace balanced pools" sends tiers_mode: "all" and shows the preview notice.
    await click("switch-all-replaceBalancedTiers");
    expect(sub()?.checked).toBe(true);
    await click("switch-all-preview");
    const allCall = calls.filter((c) => c.url.includes("/switch-all")).at(-1)!;
    expect(allCall.headers?.get(MANAGER_HEADER)).toBe("assistant");
    expect(allCall.body).toMatchObject({ include_tiers: true, tiers_mode: "all", dry_run: true });
    expect(q("switch-all-replace-balanced-notice")?.textContent).toContain("Replacing balanced pools");
    expect(q("switch-all-preview-list")?.textContent).toContain("economy");

    // Switching to Balanced pool mode hides the sub-option and omits tiers_mode on preview.
    await click("switch-all-mode-balanced");
    expect(sub()).toBeNull();
    await click("switch-all-balanced-source-launcher.claude");
    await click("switch-all-balanced-source-launcher.channel");
    await click("switch-all-preview");
    const balCall = calls.filter((c) => c.url.includes("/switch-all")).at(-1)!;
    expect(balCall.headers?.get(MANAGER_HEADER)).toBe("assistant");
    expect((balCall.body as Record<string, unknown>).tiers_mode).toBeUndefined();
    expect(q("switch-all-replace-balanced-notice")).toBeNull();

    // Switching back to Single source restores the sub-option; unchecking Agent presets clears and disables it.
    await click("switch-all-mode-single");
    expect(sub()?.checked).toBe(true);
    await click("switch-all-includeTiers");
    expect(sub()?.checked).toBe(false);
    expect(sub()?.disabled).toBe(true);
  });

  it("shows each direction lead's title and falls back to the short session id when unnamed", async () => {
    const namedId = "agy-11112222-3333-4444-5555-666677778888";
    const unnamedId = "agy-a1b2c3d4-0000-4000-8000-000000000001";
    const listed = {
      pins: [{ direction_id: unnamedId, provider: "launcher.claude", model: "claude-default" }],
      leads: [
        { direction_id: namedId, title: "Platform supervisor", pinned: false },
        { direction_id: unnamedId, title: "   ", pinned: true },
      ],
    };
    await render(catalog(true), [], {
      other: (url, method) => {
        if (url.endsWith("/model-config/direction-pins")) return json(listed);
        if (url.includes("/model-config/direction-pins/") && method === "DELETE") {
          listed.pins = [];
          return json({ removed: true });
        }
        return undefined;
      },
    });
    await click("switch-all-open");
    expect(q(`direction-pin-title-${namedId}`)?.textContent).toBe("Platform supervisor");
    expect(q(`direction-pin-title-${unnamedId}`)?.textContent).toBe("agy-a1b2");
    await click(`direction-unpin-${unnamedId}`);
    expect(toasts).toContain("“agy-a1b2” now follows the global defaults");
  });

  it("omits (0) from the Apply button before preview and whenever changes is empty", async () => {
    let mode: "with-changes" | "conversations-only" | "profile-only" | "empty" = "with-changes";
    const base = structuredClone(switchAll.ModelSwitchAllResult[0]) as {
      changes: Record<string, unknown>[];
      conversations: Record<string, unknown>[];
      skipped: Record<string, unknown>[];
    };
    await render(catalog(true), [], {
      switchAll: () => {
        if (mode === "with-changes") {
          return json({ ...base, changes: [base.changes[0]], conversations: [], will_create_profile: false, dry_run: true, applied: false, undo_receipt: undefined });
        }
        if (mode === "conversations-only") {
          return json({ ...base, changes: [], conversations: [base.conversations[0]], will_create_profile: false, dry_run: true, applied: false, undo_receipt: undefined });
        }
        if (mode === "profile-only") {
          return json({ ...base, changes: [], conversations: [], will_create_profile: true, active_profile_id: "balanced", active_profile_name: "Balanced", dry_run: true, applied: false, undo_receipt: undefined });
        }
        return json({ ...base, changes: [], conversations: [], will_create_profile: false, dry_run: true, applied: false, undo_receipt: undefined });
      },
    });
    await click("switch-all-open");
    // Before preview: disabled and no "(0)".
    expect(q("switch-all-apply")).toHaveProperty("disabled", true);
    expect(q("switch-all-apply")?.textContent).toBe("Apply");

    // Preview with changes > 0 shows count.
    await pick("switch-all-source", "launcher.claude");
    await click("switch-all-preview");
    expect(q("switch-all-apply")).toHaveProperty("disabled", false);
    expect(q("switch-all-apply")?.textContent).toBe("Apply (1)");

    // Changing an option clears preview and reverts to plain "Apply".
    await click("switch-all-followDefaults");
    expect(q("switch-all-apply")).toHaveProperty("disabled", true);
    expect(q("switch-all-apply")?.textContent).toBe("Apply");

    // Preview with changes == 0 but conversations > 0 is enabled without "(0)".
    mode = "conversations-only";
    await click("switch-all-preview");
    expect(q("switch-all-apply")).toHaveProperty("disabled", false);
    expect(q("switch-all-apply")?.textContent).toBe("Apply");

    // Preview with changes == 0 and will_create_profile is enabled without "(0)".
    mode = "profile-only";
    await click("switch-all-preview");
    expect(q("switch-all-apply")).toHaveProperty("disabled", false);
    expect(q("switch-all-apply")?.textContent).toBe("Apply");

    // Preview with nothing to apply stays disabled without "(0)".
    mode = "empty";
    await click("switch-all-preview");
    expect(q("switch-all-apply")).toHaveProperty("disabled", true);
    expect(q("switch-all-apply")?.textContent).toBe("Apply");
  });

  it("labels routine reset changes as following defaults so identical bindings do not read A -> A", async () => {
    const base = structuredClone(switchAll.ModelSwitchAllResult[0]) as Record<string, unknown>;
    base.changes = [
      {
        kind: "routine",
        id: "task.daily-digest",
        name: "Daily digest",
        before: { provider: "launcher.claude", provider_name: "Claude Code" },
        after: { provider: "launcher.claude", provider_name: "Claude Code" },
      },
      {
        kind: "routine",
        id: "task.weekly-sync",
        name: "Weekly sync",
        before: { provider: "launcher.claude", provider_name: "Claude Code", model: "claude-old" },
        after: { provider: "launcher.codex", provider_name: "Codex" },
      },
    ];
    await render(catalog(true), [], {
      switchAll: () => json({ ...base, dry_run: true, applied: false, undo_receipt: undefined }),
    });
    await click("switch-all-open");
    await pick("switch-all-source", "launcher.claude");
    await click("switch-all-clearRoutines");
    await click("switch-all-preview");
    expect(q("switch-all-change-task.daily-digest")?.textContent).toContain(
      "Claude Code · Source's default model → Follows defaults · Claude Code · Source's default model",
    );
    expect(q("switch-all-change-task.weekly-sync")?.textContent).toContain(
      "Claude Code · claude-old → Follows defaults · Codex · Source's default model",
    );
  });

  it("keeps background processing off by default, omits include_background when false, shows the kept-by-default preview section, and sends include_background: true when opted in", async () => {
    const calls: { url: string; body?: unknown }[] = [];
    const base = structuredClone(switchAll.ModelSwitchAllResult[0]) as {
      skipped: { kind: string; id: string; name: string; code: string; reason: string }[];
    };
    await render(catalog(true), calls, {
      switchAll: (sent) => {
        const req = sent as { dry_run: boolean; include_background?: boolean };
        const skipped = req.include_background ? base.skipped.filter((s) => s.code !== "background_kept") : base.skipped;
        return json({ ...base, skipped, dry_run: req.dry_run, applied: !req.dry_run, undo_receipt: req.dry_run ? undefined : "receipt-bg" });
      },
    });
    await click("switch-all-open");
    const box = q<HTMLInputElement>("switch-all-includeBackground")!;
    expect(box.checked).toBe(false);
    expect(box.closest("label")?.textContent).toContain("rate limits or risk controls");

    await pick("switch-all-source", "launcher.claude");
    await click("switch-all-preview");
    const defaultBody = calls.filter((c) => c.url.includes("/switch-all")).at(-1)?.body as Record<string, unknown>;
    expect(defaultBody).toMatchObject({ dry_run: true });
    expect(Object.prototype.hasOwnProperty.call(defaultBody, "include_background")).toBe(false);
    expect(q("switch-all-background-skipped")?.textContent).toContain("Background processing kept unchanged (1)");
    expect(q("switch-all-background-skip-kb")?.textContent).toContain("Kept by default");
    expect(q("switch-all-background-skip-kb")?.textContent).toContain("rate limits or risk controls");

    // Balanced mode with includeBackground off also omits include_background.
    await click("switch-all-mode-balanced");
    await click("switch-all-balanced-source-launcher.claude");
    await click("switch-all-balanced-source-launcher.channel");
    await click("switch-all-preview");
    const defaultBalancedBody = calls.filter((c) => c.url.includes("/switch-all")).at(-1)?.body as Record<string, unknown>;
    expect(defaultBalancedBody).toMatchObject({ dry_run: true });
    expect(Object.prototype.hasOwnProperty.call(defaultBalancedBody, "include_background")).toBe(false);

    // Turning on includeBackground clears the preview and sends include_background: true in both modes.
    await click("switch-all-mode-single");
    await click("switch-all-includeBackground");
    expect(box.checked).toBe(true);
    expect(q("switch-all-preview-list")).toBeNull();
    await click("switch-all-preview");
    expect(calls.filter((c) => c.url.includes("/switch-all")).at(-1)?.body).toMatchObject({
      include_background: true,
      dry_run: true,
    });
    expect(q("switch-all-background-skipped")).toBeNull();

    await click("switch-all-mode-balanced");
    await click("switch-all-preview");
    expect(calls.filter((c) => c.url.includes("/switch-all")).at(-1)?.body).toMatchObject({
      include_background: true,
      dry_run: true,
    });
  });

  it("requires explicit legacy background-switch confirmation and omits include_background", async () => {
    const calls: { url: string; body?: unknown }[] = [];
    const older = structuredClone(switchAll.ModelSwitchSources[0]) as { background_opt_in?: boolean; balanced?: boolean; sources: unknown[] };
    delete older.background_opt_in;
    await render(catalog(true), calls, {
      other: (url) => (url.includes("/switch-sources") ? json(older) : undefined),
    }, { directCard: true });
    await click("switch-all-open");
    expect(q("switch-all-includeBackground")).toBeNull();
    expect(q("switch-all-legacy-background-warning")?.textContent).toContain("Applying will switch them too");
    const confirm = q<HTMLInputElement>("switch-all-legacy-background-confirm")!;
    expect(confirm.checked).toBe(false);

    await pick("switch-all-source", "launcher.claude");
    await click("switch-all-preview");
    expect(q("switch-all-apply")).toHaveProperty("disabled", true);
    await click("switch-all-apply");
    expect(calls.filter((c) => c.url.includes("/switch-all"))).toHaveLength(1);
    const firstPreview = calls.filter((c) => c.url.includes("/switch-all"))[0].body as Record<string, unknown>;
    expect(Object.prototype.hasOwnProperty.call(firstPreview, "include_background")).toBe(false);

    await click("switch-all-legacy-background-confirm");
    expect(q("switch-all-apply")).toHaveProperty("disabled", true); // Confirmation invalidates the old preview.
    await click("switch-all-preview");
    expect(q("switch-all-apply")).toHaveProperty("disabled", false);
    await click("switch-all-apply");
    const writes = calls.filter((c) => c.url.includes("/switch-all"));
    expect(writes).toHaveLength(3);
    expect(writes[1].body).toMatchObject({ dry_run: true });
    expect(writes[2].body).toMatchObject({ dry_run: false });
    expect(writes.every((c) => !Object.prototype.hasOwnProperty.call(c.body, "include_background"))).toBe(true);

    // Closing/reopening and changing Managers both clear the legacy acknowledgment.
    await click("switch-all-open");
    expect(q<HTMLInputElement>("switch-all-legacy-background-confirm")?.checked).toBe(false);
    expect(q("switch-all-apply")).toHaveProperty("disabled", true);
    await click("change-switch-all-manager");
    expect(q<HTMLInputElement>("switch-all-legacy-background-confirm")?.checked).toBe(false);
    expect(q("switch-all-apply")).toHaveProperty("disabled", true);
  });

  it("discards a preview response after closing and reopening with no source selected", async () => {
    const calls: { url: string; body?: unknown }[] = [];
    const result = structuredClone(switchAll.ModelSwitchAllResult[0]) as Record<string, unknown>;
    let releasePreview!: (response: Response) => void;
    const delayedPreview = new Promise<Response>((resolve) => { releasePreview = resolve; });
    await render(catalog(true), calls, {
      switchAllAsync: async (sent) => sent.dry_run ? delayedPreview : undefined,
    }, { directCard: true });
    await click("switch-all-open");
    await pick("switch-all-source", "launcher.claude");
    await click("switch-all-preview");
    expect(calls.filter((c) => c.url.includes("/switch-all"))).toHaveLength(1);

    const close = Array.from(host.querySelectorAll("button")).find((button) => button.textContent?.trim() === "Close");
    await act(async () => close!.click());
    await flush();
    await click("switch-all-open");
    expect(q("switch-all-preview-list")).toBeNull();
    expect(q("switch-all-apply")).toHaveProperty("disabled", true);

    releasePreview(json({ ...result, dry_run: true, applied: false, undo_receipt: undefined }));
    await flush();
    expect(q("switch-all-preview-list")).toBeNull();
    expect(q("switch-all-apply")).toHaveProperty("disabled", true);
    expect(calls.filter((c) => c.url.includes("/switch-all"))).toHaveLength(1);
  });
});
