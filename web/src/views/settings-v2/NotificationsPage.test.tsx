// @vitest-environment jsdom
// Settings v2 NotificationsPage consolidation, 1:1 SSOT right-rail TOC, lazy Message Sources,
// and real read/write controls (#23352).
import { act, Suspense } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";

const mediaState = vi.hoisted(() => ({ phone: false, reduced: false }));
vi.hoisted(() => {
  window.matchMedia = ((query: string) => ({
    get matches() {
      if (query === "(prefers-reduced-motion: reduce)") return mediaState.reduced;
      if (query.includes("max-width")) return mediaState.phone;
      return false;
    },
    media: query,
    onchange: null,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
});

import { initI18n, t } from "../../i18n";
import { setToken } from "../../lib/api";
import { EXTENSION_NOTIFY_CATEGORIES_FEATURE } from "../../lib/extension-alerts";
import { loadPages } from "../../lib/lazy-page";
import { resetSourceConversationsForTest } from "../../lib/messaging-sources";
import { writeSettingsScrollMode } from "../../lib/settings/scroll-mode";
import { getState, reset as resetStore } from "../../lib/store";
import { SettingsV2Shell } from "./SettingsV2Shell";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let appShell: HTMLDivElement;
let root: Root;

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });

const flush = async (times = 10) => {
  for (let i = 0; i < times; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
};

function installMockObservers(scrollerWidth = 1052) {
  class FakeResizeObserver {
    private cb: ResizeObserverCallback;
    constructor(cb: ResizeObserverCallback) {
      this.cb = cb;
    }
    observe(target: Element) {
      Object.defineProperty(target, "clientWidth", { configurable: true, value: scrollerWidth });
      this.cb(
        [{ contentRect: { width: scrollerWidth } } as ResizeObserverEntry],
        {} as ResizeObserver,
      );
    }
    unobserve() {}
    disconnect() {}
  }

  class FakeIntersectionObserver {
    observe() {}
    unobserve() {}
    disconnect() {}
  }

  vi.stubGlobal("ResizeObserver", FakeResizeObserver);
  vi.stubGlobal("IntersectionObserver", FakeIntersectionObserver);
}

beforeAll(async () => {
  await loadPages();
});

beforeEach(async () => {
  mediaState.phone = false;
  mediaState.reduced = false;
  localStorage.clear();
  resetStore();
  resetSourceConversationsForTest();
  writeSettingsScrollMode(false);
  await initI18n("en");
  installMockObservers(1052);
  vi.stubGlobal("Notification", {
    permission: "granted",
    requestPermission: vi.fn(async () => "granted"),
  });

  appShell = document.createElement("div");
  appShell.setAttribute("data-app-shell", "");
  host = document.createElement("div");
  appShell.append(host);
  document.body.append(appShell);
  root = createRoot(host);
});

afterEach(async () => {
  act(() => root.unmount());
  appShell.remove();
  resetStore();
  setToken("");
  localStorage.clear();
  resetSourceConversationsForTest();
  writeSettingsScrollMode(false);
  history.replaceState(null, "", "/settings");
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  await initI18n("zh-Hans");
});

describe("Settings v2 NotificationsPage", () => {
  it("consolidates notifications and lazy message sources into 4 titled cards with 1:1 right-rail TOC and zero outer footers", async () => {
    const requests: { url: string; method: string; body?: unknown }[] = [];
    let prefsBody = {
      input: true,
      done: "long",
      long_turn_seconds: 30,
      quiet: { enabled: false, start: "23:00", end: "07:00" },
    };
    let lnEnabled = true;
    let urgentRing = true;

    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = typeof input === "string" ? input : input.toString();
        const method = init?.method ?? "GET";
        const body = typeof init?.body === "string" ? JSON.parse(init.body) : undefined;
        requests.push({ url, method, body });

        if (url.includes("/devices/") && url.includes("/prefs")) {
          if (method === "PUT" && body && typeof body === "object") {
            prefsBody = { ...prefsBody, ...(body as typeof prefsBody) };
          }
          return json(prefsBody);
        }
        if (url.includes("/push/ln-mode")) {
          if (method === "PUT" && body && typeof body === "object" && "enabled" in body) {
            lnEnabled = Boolean((body as { enabled: boolean }).enabled);
          }
          return json({ enabled: lnEnabled });
        }
        if (url.includes("/assistant/urgent-call")) {
          if (method === "PUT" && body && typeof body === "object" && "ring_computers" in body) {
            urgentRing = Boolean((body as { ring_computers: boolean }).ring_computers);
          }
          return json({ can_write: true, settings: { ring_computers: urgentRing } });
        }
        if (url.includes("/api/v1/messaging")) {
          return json({
            sources: [
              { id: "feishu", name: "Feishu", capabilities: ["read", "send"] },
              { id: "mail", name: "Mail", capabilities: ["read_only"] },
            ],
          });
        }
        return json({});
      }),
    );

    history.replaceState(null, "", "/settings?tab=notifications");
    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await act(async () => vi.dynamicImportSettled());
    await flush();

    // Exactly 4 titled cards, zero untitled cards, zero outer footers.
    const groups = [...host.querySelectorAll<HTMLElement>("[data-group]")];
    expect(groups).toHaveLength(4);
    const titles = groups.map((g) => g.querySelector("[data-group-title]")?.textContent?.trim());
    expect(titles).toEqual([
      "Browser & Offline",
      "Sound & Quiet Hours",
      "Agent Alerts",
      "Message Sources",
    ]);
    expect(host.querySelectorAll("[data-group-footer]")).toHaveLength(0);

    // SSOT right-rail TOC aligns 1:1 with the 4 cards.
    const rail = host.querySelector('[data-settings-toc="rail"]');
    expect(rail).not.toBeNull();
    const tocItems = [...rail!.querySelectorAll("button")].map((b) => b.textContent?.trim());
    expect(tocItems).toEqual(titles);

    // Card 1: Browser notifications switch enables Always show switch.
    const sysSwitch = host.querySelector<HTMLButtonElement>(
      '[data-settings-row="notify-system"] [role="switch"]',
    )!;
    const alwaysSwitch = host.querySelector<HTMLButtonElement>(
      '[data-settings-row="notify-system-always"] [role="switch"]',
    )!;
    expect(alwaysSwitch.disabled).toBe(true);
    await act(async () => sysSwitch.click());
    await flush();
    expect(sysSwitch.getAttribute("aria-checked")).toBe("true");
    expect(alwaysSwitch.disabled).toBe(false);

    // Card 2: Alert sound, Urgent calls ring computers, and Quiet hours work inside one card.
    const soundSwitch = host.querySelector<HTMLButtonElement>(
      '[data-settings-row="notify-sound"] [role="switch"]',
    )!;
    await act(async () => soundSwitch.click());
    expect(localStorage.getItem("persona.attentionSound")).toBe("1");

    const urgentSwitch = host.querySelector<HTMLButtonElement>(
      '[data-settings-row="notify-urgent-computers"] [role="switch"]',
    )!;
    expect(urgentSwitch.getAttribute("aria-checked")).toBe("true");
    await act(async () => urgentSwitch.click());
    await flush();
    expect(requests.some((r) => r.url.includes("/assistant/urgent-call") && r.method === "PUT")).toBe(
      true,
    );

    const quietSwitch = host.querySelector<HTMLButtonElement>(
      '[data-settings-row="notify-quiet"] [role="switch"]',
    )!;
    expect(host.querySelector('input[type="time"]')).toBeNull();
    await act(async () => quietSwitch.click());
    await flush();
    expect(host.querySelectorAll('input[type="time"]')).toHaveLength(2);
    const quietPut = requests.find(
      (r) =>
        r.url.includes("/prefs") &&
        r.method === "PUT" &&
        typeof r.body === "object" &&
        r.body !== null &&
        "quiet" in r.body,
    );
    expect(quietPut).toBeDefined();

    // Card 3: When something needs you, When an agent finishes segmented radios, and Low-distraction mode.
    const inputSwitch = host.querySelector<HTMLButtonElement>(
      '[data-settings-row="notify-input"] [role="switch"]',
    )!;
    await act(async () => inputSwitch.click());
    await flush();
    expect(prefsBody.input).toBe(false);

    const radios = [...host.querySelectorAll<HTMLButtonElement>('[role="radio"]')];
    expect(radios).toHaveLength(3);
    expect(radios[1].getAttribute("aria-checked")).toBe("true");
    await act(async () => radios[2].click());
    await flush();
    expect(prefsBody.done).toBe("always");

    const lowDistractionSwitch = host.querySelector<HTMLButtonElement>(
      '[data-settings-row="low-distraction"] [role="switch"]',
    )!;
    expect(lowDistractionSwitch.getAttribute("aria-checked")).toBe("true");
    expect(host.querySelector('[data-settings-row="held-pushes"]')).not.toBeNull();
    await act(async () => lowDistractionSwitch.click());
    await flush();
    expect(lnEnabled).toBe(false);
    expect(host.querySelector('[data-settings-row="held-pushes"]')).toBeNull();

    // Card 4: Lazy-loaded Message Sources (sidebar entry, discovered sources, AI assistants, coding Agents).
    expect(host.querySelector('[data-settings-row="messages-entry"]')).not.toBeNull();
    expect(host.querySelector('[data-messaging-source="feishu"]')).not.toBeNull();
    expect(host.querySelector('[data-messaging-source="mail"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-row="messages-agents"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-row="messages-mix-coding"]')).not.toBeNull();

    const feishuSwitch = host.querySelector<HTMLButtonElement>(
      '[data-messaging-source="feishu"] [role="switch"]',
    )!;
    expect(feishuSwitch.getAttribute("aria-checked")).toBe("true");
    await act(async () => feishuSwitch.click());
    expect(feishuSwitch.getAttribute("aria-checked")).toBe("false");
  });

  it("handles hub prefs load failure with retry and unsupported low-distraction cleanly while keeping Alert sound usable", async () => {
    let prefsCalls = 0;
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL) => {
        const url = typeof input === "string" ? input : input.toString();
        if (url.includes("/devices/") && url.includes("/prefs")) {
          prefsCalls++;
          if (prefsCalls === 1) return json({ error: "hub unreachable" }, 500);
          return json({ input: true, done: "off", quiet: { enabled: false, start: "23:00", end: "07:00" } });
        }
        if (url.includes("/push/ln-mode")) {
          return json({ error: "not found" }, 404);
        }
        if (url.includes("/api/v1/messaging")) {
          return json({ sources: [] });
        }
        return json({});
      }),
    );

    history.replaceState(null, "", "/settings?tab=notifications");
    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await act(async () => vi.dynamicImportSettled());
    await flush();

    // Alert sound works even when hub prefs failed.
    const soundSwitch = host.querySelector<HTMLButtonElement>(
      '[data-settings-row="notify-sound"] [role="switch"]',
    )!;
    await act(async () => soundSwitch.click());
    expect(localStorage.getItem("persona.attentionSound")).toBe("1");

    // Low-distraction explains unsupported hub cleanly.
    expect(host.textContent).toContain("Update your Persona server");

    // Retry reloads hub prefs and unlocks Agent Alerts controls.
    const retryBtn = [...host.querySelectorAll<HTMLButtonElement>("button")].find(
      (b) => b.textContent?.trim() === "Retry",
    )!;
    expect(retryBtn).toBeDefined();
    await act(async () => retryBtn.click());
    await flush();
    expect(host.querySelector('[role="radiogroup"]')).not.toBeNull();
  });

  it("wires Hub group collaboration and Feishu roundtable template controls with search jump, template validation, and permission gating", async () => {
    await initI18n("zh-Hans");
    let collab = { enabled: false, writable: true };
    let lark = { enabled: false, template_group_id: "", topics: 0, requests: [], bindings: [] };
    const puts: { url: string; body: unknown }[] = [];

    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = typeof input === "string" ? input : input.toString();
        const method = (init?.method ?? "GET").toUpperCase();
        const body = typeof init?.body === "string" ? JSON.parse(init.body) : undefined;
        if (url.includes("/devices/") && url.includes("/prefs")) {
          return json({ input: true, done: "long", quiet: { enabled: false, start: "23:00", end: "07:00" } });
        }
        if (url.includes("/push/ln-mode")) return json({ enabled: false });
        if (url.includes("/api/v1/messaging")) return json({ sources: [] });
        if (url.includes("/settings/collab/lark")) {
          if (method === "PUT" && body) {
            puts.push({ url, body });
            lark = { ...lark, ...(body as typeof lark), enabled: body.enable_requests === true };
          }
          return json(lark);
        }
        if (url.includes("/settings/collab")) {
          if (method === "PUT" && body) {
            puts.push({ url, body });
            collab = { ...collab, ...(body as typeof collab) };
          }
          return json(collab);
        }
        if (url.includes("/collab/groups")) {
          return json({
            groups: [
              { id: "grp_panel", name: "Review Panel", visibility: "private", default_policy: { mode: "roundtable" }, epoch: 0, created_at: "", updated_at: "" },
            ],
          });
        }
        return json({});
      }),
    );

    history.replaceState(null, "", "/settings");
    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });

    // Search direct jump to messaging#messages-collab -> NotificationsPage
    const search = host.querySelector<HTMLInputElement>("[data-settings-search-input]")!;
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(search, t("settings-messages.collab_group"));
      search.dispatchEvent(new Event("input", { bubbles: true }));
    });
    const result = [...host.querySelectorAll<HTMLButtonElement>(".sv2-search-result")]
      .find((b) => b.textContent?.includes(t("settings-messages.collab_group")));
    expect(result).toBeDefined();
    await act(async () => result!.click());
    await act(async () => vi.dynamicImportSettled());
    await flush();

    expect(location.search + location.hash).toBe("?tab=notifications#messages-collab");
    const collabRow = host.querySelector<HTMLElement>('[data-settings-row="messages-collab"]')!;
    expect(collabRow).not.toBeNull();
    expect(collabRow.style.boxShadow).toContain("var(--accent)");

    // Feishu roundtable controls stay hidden until collaboration is turned on
    expect(host.querySelector('[data-settings-row="messages-collab-lark"]')).toBeNull();

    const collabSwitch = collabRow.querySelector<HTMLButtonElement>('[role="switch"]')!;
    await act(async () => collabSwitch.click());
    await flush();
    expect(puts.at(-1)?.body).toEqual({ enabled: true });

    // Template validation: roundtable switch stays disabled until a template group is selected
    const larkSwitch = host.querySelector<HTMLButtonElement>('[data-settings-row="messages-collab-lark"] [role="switch"]')!;
    expect(larkSwitch).not.toBeNull();
    expect(larkSwitch.disabled).toBe(true);

    const templateSelect = host.querySelector<HTMLSelectElement>('[data-settings-row="messages-collab-lark-template"] select')!;
    expect([...templateSelect.options].map((o) => o.textContent)).toEqual([
      t("settings-messages.collab_lark_template_none"),
      "Review Panel",
    ]);
    await act(async () => {
      templateSelect.value = "grp_panel";
      templateSelect.dispatchEvent(new Event("change", { bubbles: true }));
    });
    await flush();
    expect(puts.at(-1)?.body).toEqual({ template_group_id: "grp_panel" });
    expect(larkSwitch.disabled).toBe(false);

    await act(async () => larkSwitch.click());
    await flush();
    expect(puts.at(-1)?.body).toEqual({ enable_requests: true, template_group_id: "grp_panel" });
    expect(larkSwitch.getAttribute("aria-checked")).toBe("true");

    // Hub read-only permission (writable: false) disables both switches and template selector
    collab = { enabled: true, writable: false };
    act(() => root.unmount());
    root = createRoot(host);
    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await act(async () => vi.dynamicImportSettled());
    await flush();
    expect(host.querySelector<HTMLButtonElement>('[data-settings-row="messages-collab"] [role="switch"]')?.disabled).toBe(true);
    expect(host.querySelector<HTMLButtonElement>('[data-settings-row="messages-collab-lark"] [role="switch"]')?.disabled).toBe(true);
    expect(host.querySelector<HTMLSelectElement>('[data-settings-row="messages-collab-lark-template"] select')?.disabled).toBe(true);

    // 403 Forbidden (non-owner) hides collab controls gracefully
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL) => {
        const url = typeof input === "string" ? input : input.toString();
        if (url.includes("/settings/collab")) return json({ error: "forbidden" }, 403);
        if (url.includes("/devices/") && url.includes("/prefs")) {
          return json({ input: true, done: "long", quiet: { enabled: false, start: "23:00", end: "07:00" } });
        }
        if (url.includes("/push/ln-mode")) return json({ enabled: false });
        if (url.includes("/api/v1/messaging")) return json({ sources: [] });
        return json({});
      }),
    );
    act(() => root.unmount());
    root = createRoot(host);
    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await act(async () => vi.dynamicImportSettled());
    await flush();
    expect(host.querySelector('[data-settings-row="messages-collab"]')).toBeNull();
  });

  it("mounts ExtensionAlertSettings in Settings v2 when announced, reaches it via search, aligns 1:1 TOC, and honors credential & read-only fences", async () => {
    await initI18n("zh-Hans");
    setToken("user-a");
    Object.assign(getState(), {
      features: [EXTENSION_NOTIFY_CATEGORIES_FEATURE],
      readOnlySession: false,
      loaded: true,
    });
    const puts: { url: string; body: unknown }[] = [];
    let categories = [
      { extension: "health", extension_name: "Health reminders", id: "meds", title: "Medication reminders", enabled: true, can_disable: false },
      { extension: "health", extension_name: "Health reminders", id: "water", title: "Water reminders", enabled: true, can_disable: true },
    ];

    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = typeof input === "string" ? input : input.toString();
        const body = typeof init?.body === "string" ? JSON.parse(init.body) : undefined;
        if (url.includes("/devices/") && url.includes("/prefs")) {
          return json({ input: true, done: "long", quiet: { enabled: false, start: "23:00", end: "07:00" } });
        }
        if (url.includes("/push/ln-mode")) return json({ enabled: false });
        if (url.includes("/api/v1/messaging")) return json({ sources: [] });
        if (url.includes("/notification-categories")) {
          return json({ categories });
        }
        if (url.includes("/contributions/notification_categories/")) {
          puts.push({ url, body });
          categories = categories.map((c) =>
            url.endsWith(`/${c.id}`) ? { ...c, enabled: Boolean((body as { enabled?: boolean })?.enabled) } : c,
          );
          return json({ ok: true });
        }
        return json({});
      }),
    );

    history.replaceState(null, "", "/settings");
    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });

    // Search direct jump to notifications#extension-alerts
    const search = host.querySelector<HTMLInputElement>("[data-settings-search-input]")!;
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(search, t("settings-notifications.extension_alerts_title"));
      search.dispatchEvent(new Event("input", { bubbles: true }));
    });
    const result = [...host.querySelectorAll<HTMLButtonElement>(".sv2-search-result")]
      .find((b) => b.textContent?.includes(t("settings-notifications.extension_alerts_title")));
    expect(result).toBeDefined();
    await act(async () => result!.click());
    await act(async () => vi.dynamicImportSettled());
    await flush();

    expect(location.search + location.hash).toBe("?tab=notifications#extension-alerts");
    const extGroup = host.querySelector<HTMLElement>('[data-settings-group="extension-alerts"]')!;
    expect(extGroup).not.toBeNull();
    expect(extGroup.querySelector<HTMLElement>(":scope > .rounded-card")?.style.boxShadow).toContain("var(--accent)");

    // 1:1 right-rail TOC includes Extension alerts alongside the 4 base cards
    const rail = host.querySelector('[data-settings-toc="rail"]')!;
    const tocItems = [...rail.querySelectorAll("button")].map((b) => b.textContent?.trim());
    expect(tocItems).toEqual([
      t("settings-v2.section_notify_browser"),
      t("settings-v2.section_notify_sound_quiet"),
      t("settings-v2.section_notify_agents"),
      t("settings-notifications.extension_alerts_title"),
      t("settings-v2.section_notify_messages"),
    ]);

    // can_disable: false stays disabled; editable row toggles and writes contribution PUT
    const medsSwitch = extGroup.querySelector<HTMLButtonElement>('[role="switch"][aria-label="Medication reminders"]')!;
    const waterSwitch = extGroup.querySelector<HTMLButtonElement>('[role="switch"][aria-label="Water reminders"]')!;
    expect(medsSwitch.disabled).toBe(true);
    expect(waterSwitch.disabled).toBe(false);

    await act(async () => waterSwitch.click());
    await flush();
    expect(puts).toHaveLength(1);
    expect(puts[0].url).toContain("/health/-/contributions/notification_categories/water");
    expect(puts[0].body).toEqual({ enabled: false });
    expect(waterSwitch.getAttribute("aria-checked")).toBe("false");

    // Credential switch hides the prior login's rows and reloads under the new token
    categories = [
      { extension: "brief", extension_name: "Daily briefing", id: "morning", title: "Morning briefing", enabled: true, can_disable: true },
    ];
    await act(async () => setToken("user-b"));
    await flush();
    expect(host.querySelector('[role="switch"][aria-label="Water reminders"]')).toBeNull();
    expect(host.querySelector('[role="switch"][aria-label="Morning briefing"]')).not.toBeNull();

    // Read-only session disables all extension alert switches
    Object.assign(getState(), { readOnlySession: true });
    act(() => root.unmount());
    root = createRoot(host);
    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await act(async () => vi.dynamicImportSettled());
    await flush();
    expect(host.querySelector<HTMLButtonElement>('[role="switch"][aria-label="Morning briefing"]')?.disabled).toBe(true);
  });

  it("mounts AttentionDecaySettings in Settings v2 when hub supports decay, aligns 1:1 TOC, reaches via search, and restores a category", async () => {
    await initI18n("zh-Hans");
    setToken("decay");
    let decayState = {
      available: true,
      recording: true,
      enabled: true,
      mode: "apply",
      delivery: "held",
      min_resolved: 4,
      ignore_threshold: 0.8,
      categories: [
        {
          source_key: "assistant",
          kind: "notify_user",
          presented: 4,
          acted: 0,
          dismissed: 3,
          timeout: 1,
          resolved: 4,
          ignore_rate: 1,
          restored: false,
          action: "held",
        },
      ],
    };
    const puts: { url: string; body: unknown }[] = [];

    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = typeof input === "string" ? input : input.toString();
        const method = (init?.method ?? "GET").toUpperCase();
        const body = typeof init?.body === "string" ? JSON.parse(init.body) : undefined;
        if (url.includes("/devices/") && url.includes("/prefs")) {
          return json({ input: true, done: "long", quiet: { enabled: false, start: "23:00", end: "07:00" } });
        }
        if (url.includes("/push/ln-mode")) return json({ enabled: false });
        if (url.includes("/api/v1/messaging")) return json({ sources: [] });
        if (url.includes("/assistant/attention")) {
          if (method === "PUT" && body && typeof body === "object" && "decay" in body) {
            puts.push({ url, body });
            const patch = (body as { decay: { restore?: { source_key: string; kind: string } } }).decay;
            if (patch.restore) {
              decayState = {
                ...decayState,
                categories: decayState.categories.map((c) =>
                  c.source_key === patch.restore?.source_key && c.kind === patch.restore?.kind
                    ? { ...c, restored: true, action: "none" }
                    : c,
                ),
              };
            }
          }
          return json({ attention: { mode: "normal" }, can_write: true, decay: decayState });
        }
        return json({});
      }),
    );

    history.replaceState(null, "", "/settings");
    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });

    // Search direct jump to notifications#attention-decay
    const search = host.querySelector<HTMLInputElement>("[data-settings-search-input]")!;
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(search, t("settings-notifications.decay_title"));
      search.dispatchEvent(new Event("input", { bubbles: true }));
    });
    const result = [...host.querySelectorAll<HTMLButtonElement>(".sv2-search-result")]
      .find((b) => b.textContent?.includes(t("settings-notifications.decay_title")));
    expect(result).toBeDefined();
    await act(async () => result!.click());
    await act(async () => vi.dynamicImportSettled());
    await flush();

    expect(location.search + location.hash).toBe("?tab=notifications#attention-decay");
    const decayGroup = host.querySelector<HTMLElement>('[data-settings-group="attention-decay"]')!;
    expect(decayGroup).not.toBeNull();

    // 1:1 right-rail TOC includes Auto-quiet reminders alongside the 4 base cards
    const rail = host.querySelector('[data-settings-toc="rail"]')!;
    const tocItems = [...rail.querySelectorAll("button")].map((b) => b.textContent?.trim());
    expect(tocItems).toEqual([
      t("settings-v2.section_notify_browser"),
      t("settings-v2.section_notify_sound_quiet"),
      t("settings-v2.section_notify_agents"),
      t("settings-notifications.decay_title"),
      t("settings-v2.section_notify_messages"),
    ]);

    // One-click restore works inside NotificationsPage
    const restore = decayGroup.querySelector<HTMLButtonElement>('[data-testid="attention-decay-restore-assistant-notify_user"]')!;
    expect(restore).not.toBeNull();
    await act(async () => restore.click());
    await flush();
    expect(puts).toHaveLength(1);
    expect(puts[0].body).toEqual({ decay: { restore: { source_key: "assistant", kind: "notify_user" } } });
    expect(decayGroup.querySelector('[data-testid="attention-decay-restore-assistant-notify_user"]')).toBeNull();
  });
});
