// @vitest-environment jsdom
// Independent Settings › Messages page and vendor-neutral localStorage migration tests.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import { setToken } from "../../lib/api";
import {
  getDisabledMessagingSources,
  getMessagesCodingMix,
  getMessagesHome,
  getMessagesMix,
  isMessagingSourceEnabled,
  LEGACY_CODING_MIX_KEY,
  LEGACY_LARK_HOME_KEY,
  LEGACY_MIX_KEY,
  MESSAGES_CODING_MIX_KEY,
  MESSAGES_DISABLED_SOURCES_KEY,
  MESSAGES_HOME_KEY,
  MESSAGES_MIX_KEY,
  setMessagesHome,
  setMessagingSourceEnabled,
} from "../../lib/messages-prefs";
import { resetSourceConversationsForTest, resolveMessagingCapabilities } from "../../lib/messaging-sources";
import { getState, reset } from "../../lib/store";
import { MessagesSettings } from "./MessagesSettings";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

const flush = async (n = 12) => {
  for (let i = 0; i < n; i++) await act(async () => { await Promise.resolve(); });
};

beforeEach(() => {
  localStorage.clear();
  reset();
  resetSourceConversationsForTest();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  localStorage.clear();
  reset();
  resetSourceConversationsForTest();
  vi.unstubAllGlobals();
});

describe("messages-prefs legacy key migration", () => {
  it("migrates legacy lark.* browser keys to vendor-neutral messages.* keys on read", () => {
    localStorage.setItem(LEGACY_LARK_HOME_KEY, "1");
    localStorage.setItem(LEGACY_MIX_KEY, "0");
    localStorage.setItem(LEGACY_CODING_MIX_KEY, "1");

    expect(getMessagesHome()).toBe(true);
    expect(localStorage.getItem(MESSAGES_HOME_KEY)).toBe("1");
    expect(localStorage.getItem(LEGACY_LARK_HOME_KEY)).toBeNull();

    expect(getMessagesMix()).toBe(false);
    expect(localStorage.getItem(MESSAGES_MIX_KEY)).toBe("0");
    expect(localStorage.getItem(LEGACY_MIX_KEY)).toBeNull();

    expect(getMessagesCodingMix()).toBe(true);
    expect(localStorage.getItem(MESSAGES_CODING_MIX_KEY)).toBe("1");
    expect(localStorage.getItem(LEGACY_CODING_MIX_KEY)).toBeNull();
  });

  it("defaults home off, AI assistants on, coding Agents off, and all sources enabled", () => {
    expect(getMessagesHome()).toBe(false);
    expect(getMessagesMix()).toBe(true);
    expect(getMessagesCodingMix()).toBe(false);
    expect(getDisabledMessagingSources()).toEqual([]);
    expect(isMessagingSourceEnabled("community_dm")).toBe(true);
  });

  it("toggles per-source visibility independently", () => {
    setMessagingSourceEnabled("community_dm", false);
    expect(isMessagingSourceEnabled("community_dm")).toBe(false);
    expect(isMessagingSourceEnabled("work_chat")).toBe(true);
    setMessagingSourceEnabled("community_dm", true);
    expect(isMessagingSourceEnabled("community_dm")).toBe(true);
  });

  it("invalidates disabled-sources cache on cross-tab storage removal of messages.disabledSources", () => {
    setMessagingSourceEnabled("community_dm", false);
    expect(getDisabledMessagingSources()).toEqual(["community_dm"]);
    expect(isMessagingSourceEnabled("community_dm")).toBe(false);

    // Simulate another tab re-enabling the last disabled source (which calls removeItem + fires StorageEvent).
    localStorage.removeItem(MESSAGES_DISABLED_SOURCES_KEY);
    window.dispatchEvent(new StorageEvent("storage", {
      key: MESSAGES_DISABLED_SOURCES_KEY,
      oldValue: JSON.stringify(["community_dm"]),
      newValue: null,
    }));

    expect(getDisabledMessagingSources()).toEqual([]);
    expect(isMessagingSourceEnabled("community_dm")).toBe(true);
  });
});

describe("resolveMessagingCapabilities", () => {
  it("treats minimal empty capabilities and explicit read_only as read-only", () => {
    expect(resolveMessagingCapabilities({ capabilities: [] }).canSend).toBe(false);
    expect(resolveMessagingCapabilities({ capabilities: [] }).isReadOnly).toBe(true);
    expect(resolveMessagingCapabilities({ capabilities: ["pinned", "accounts"] }).canSend).toBe(false);
    expect(resolveMessagingCapabilities({ capabilities: ["send", "read_only"] }).canSend).toBe(false);
  });

  it("enables send/read when explicitly declared or for v1 legacy write sources", () => {
    const minimalSend = resolveMessagingCapabilities({ capabilities: ["send", "read"] });
    expect(minimalSend.canSend).toBe(true);
    expect(minimalSend.canRead).toBe(true);
    expect(minimalSend.hasPinned).toBe(false);
    expect(minimalSend.hasAccounts).toBe(false);

    const legacyV1 = resolveMessagingCapabilities({ capabilities: ["accounts", "pinned", "mentions", "attachments"] });
    expect(legacyV1.canSend).toBe(true);
    expect(legacyV1.canRead).toBe(true);
    expect(legacyV1.hasPinned).toBe(true);
    expect(legacyV1.hasAccounts).toBe(true);
  });
});

describe("Settings › Messages page", () => {
  it("lists discovered messaging sources, capability badges, and toggles independently of any connector", async () => {
    Object.assign(getState(), { features: ["messaging"], loaded: true });
    vi.stubGlobal("fetch", vi.fn(async (url: string) => {
      if (url.includes("/api/v1/messaging")) {
        return {
          ok: true,
          status: 200,
          text: async () => JSON.stringify({
            sources: [
              { extension: "work-ext", id: "work_chat", name: "Work Chat", icon: "chat", capabilities: ["send", "read", "pinned"] },
              { extension: "dm-ext", id: "community_dm", name: "Community DM", icon: "chat", capabilities: ["read_only"] },
            ],
          }),
          headers: new Headers(),
        };
      }
      return { ok: true, status: 200, text: async () => "{}", headers: new Headers() };
    }));

    await act(async () => root.render(<MessagesSettings />));
    await flush();

    // Home switch starts off and toggles on without Lark.
    const homeBtn = host.querySelector<HTMLButtonElement>(`button[aria-label="${t("settings-messages.show_label")}"]`)!;
    expect(homeBtn.getAttribute("aria-checked")).toBe("false");
    await act(async () => homeBtn.click());
    expect(getMessagesHome()).toBe(true);

    // Both discovered sources appear with accurate capability pills and default-on toggles.
    const workRow = host.querySelector('[data-messaging-source="work_chat"]')!;
    const dmRow = host.querySelector('[data-messaging-source="community_dm"]')!;
    expect(workRow.textContent).toContain("Work Chat");
    expect(workRow.textContent).toContain(t("settings-messages.source_interactive"));
    expect(dmRow.textContent).toContain("Community DM");
    expect(dmRow.textContent).toContain(t("settings-messages.source_read_only"));

    const dmToggle = dmRow.querySelector<HTMLButtonElement>('button[role="switch"]')!;
    expect(dmToggle.getAttribute("aria-checked")).toBe("true");
    await act(async () => dmToggle.click());
    expect(isMessagingSourceEnabled("community_dm")).toBe(false);
    expect(isMessagingSourceEnabled("work_chat")).toBe(true);
  });

  it("shows a helpful empty state when no messaging sources are installed", async () => {
    setMessagesHome(true);
    Object.assign(getState(), { features: [], loaded: true });
    vi.stubGlobal("fetch", vi.fn(async () => ({
      ok: false,
      status: 404,
      text: async () => JSON.stringify({ error: "not found" }),
      headers: new Headers(),
    })));

    await act(async () => root.render(<MessagesSettings />));
    await flush();

    expect(host.textContent).toContain(t("settings-messages.sources_empty"));
    expect(host.textContent).toContain(t("settings-messages.mix_label"));
    expect(host.textContent).toContain(t("settings-messages.coding_mix_label"));
  });
});

describe("Settings › Messages › roundtables from Feishu groups (#24839)", () => {
  it("stays off until a template is chosen, then turns on with that template", async () => {
    Object.assign(getState(), { features: ["messaging"], loaded: true });
    const puts: { url: string; body: unknown }[] = [];
    let lark = { enabled: false, template_group_id: "", topics: 0, requests: [], bindings: [] };
    const json = (v: unknown) => ({ ok: true, status: 200, text: async () => JSON.stringify(v), headers: new Headers() });
    vi.stubGlobal("fetch", vi.fn(async (url: string, init?: RequestInit) => {
      if (url.includes("/settings/collab/lark")) {
        if (init?.method === "PUT") {
          const body = JSON.parse(String(init.body));
          puts.push({ url, body });
          lark = { ...lark, ...body, enabled: body.enable_requests === true };
        }
        return json(lark);
      }
      if (url.includes("/settings/collab")) return json({ enabled: true, writable: true });
      if (url.includes("/collab/groups")) return json({ groups: [{ id: "grp_panel", name: "Panel", visibility: "private", default_policy: { mode: "roundtable" }, epoch: 0, created_at: "", updated_at: "" }] });
      return json({});
    }));

    await act(async () => root.render(<MessagesSettings />));
    await flush();

    const sw = host.querySelector<HTMLButtonElement>(`button[aria-label="${t("settings-messages.collab_lark_label")}"]`)!;
    expect(sw).toBeTruthy();
    expect(sw.getAttribute("aria-checked")).toBe("false");
    expect(sw.disabled).toBe(true);

    const select = host.querySelector<HTMLSelectElement>(`select[aria-label="${t("settings-messages.collab_lark_template")}"]`)!;
    expect([...select.options].map((o) => o.textContent)).toEqual([t("settings-messages.collab_lark_template_none"), "Panel"]);
    await act(async () => {
      select.value = "grp_panel";
      select.dispatchEvent(new Event("change", { bubbles: true }));
    });
    await flush();
    expect(puts.at(-1)?.body).toEqual({ template_group_id: "grp_panel" });
    expect(sw.disabled).toBe(false);

    await act(async () => sw.click());
    await flush();
    expect(puts.at(-1)?.body).toEqual({ enable_requests: true, template_group_id: "grp_panel" });
    expect(sw.getAttribute("aria-checked")).toBe("true");
  });

  it("is not offered while group collaboration is off", async () => {
    Object.assign(getState(), { features: ["messaging"], loaded: true });
    vi.stubGlobal("fetch", vi.fn(async (url: string) => ({
      ok: true, status: 200, headers: new Headers(),
      text: async () => JSON.stringify(url.includes("/settings/collab") ? { enabled: false, writable: true } : {}),
    })));
    await act(async () => root.render(<MessagesSettings />));
    await flush();
    expect(host.querySelector(`[data-settings-row="messages-collab-lark"]`)).toBeNull();
  });
});

describe("Feishu roundtable approvals", () => {
  const request = {
    id: "req-1", chat_id: "group-A", chat_name: "Design Team", root_id: "root-1", mode: "topic",
    topic: "Review the itinerary", members: ["Planner", "Reviewer"],
  };
  const summary = { id: "preview-2", text: "<b>Monday</b>\nTwo options." };
  const binding = { id: "grant-2", chat_id: "group-B", root_id: "root-2", mode: "chat", group_id: "grp_2", summary };
  const view = { enabled: true, template_group_id: "grp_panel", topics: 1, requests: [request], bindings: [binding] };
  const reply = (v: unknown, status = 200) => new Response(JSON.stringify(v), { status });

  async function mount(read: () => unknown, write: () => Response | Promise<Response>, writable = true, groupListAvailable = true) {
    Object.assign(getState(), { features: ["messaging"], loaded: true });
    const writes: unknown[] = [];
    vi.stubGlobal("fetch", vi.fn(async (url: string, init?: RequestInit) => {
      if (url.includes("/settings/collab/lark")) {
        if (init?.method !== "PUT") return reply(read());
        const body = JSON.parse(String(init.body));
        writes.push(body);
        return write();
      }
      if (url.includes("/settings/collab")) return reply({ enabled: true, writable });
      if (url.includes("/collab/groups")) return groupListAvailable ? reply({ groups: [{ id: "grp_panel", name: "Panel" }] }) : reply({}, 404);
      return reply({});
    }));
    await act(async () => root.render(<MessagesSettings />));
    await flush();
    return writes;
  }
  async function click(label: string) {
    const button = [...document.querySelectorAll("button")].find((b) => b.textContent === label);
    expect(button, label).toBeTruthy();
    await act(async () => button!.click());
    await flush();
  }
  const dialog = () => document.querySelector('[role="dialog"]');
  const toggle = () => host.querySelector<HTMLButtonElement>('[data-settings-row="messages-collab-lark"] button')!;

  it("holds the existing server's blanket permission closed, even with a template selected", async () => {
    const legacy = { enabled: true, template_group_id: "grp_panel", topics: 1 };
    const writes = await mount(() => legacy, () => reply({ ...legacy, enabled: false }));
    expect(host.textContent).toContain(t("settings-messages.collab_lark_legacy"));
    expect(host.querySelector<HTMLSelectElement>('[data-settings-row="messages-collab-lark-template"] select')?.disabled).toBe(true);
    await act(async () => toggle().click());
    await flush();
    expect(toggle().disabled).toBe(true);
    await act(async () => toggle().click());
    expect(writes).toEqual([{ enabled: false }]);
  });

  it("shows the exact destination and people before approving, shares only the reviewed summary ID, then revokes that binding", async () => {
    const writes = await mount(() => view, () => reply(view));
    await click(t("settings-messages.collab_lark_review_request"));
    expect(dialog()?.textContent).toContain("Design Team");
    expect(dialog()?.textContent).toContain("group-A");
    expect(dialog()?.textContent).toContain("root-1");
    expect(dialog()?.textContent).toContain(request.topic);
    expect(dialog()?.textContent).toContain("Planner, Reviewer");
    expect(dialog()?.textContent).not.toContain("group-B");
    expect(writes).toEqual([]);
    await click(t("settings-messages.collab_lark_approve"));
    expect(writes).toEqual([{ approve_request: request.id }]);
    expect(host.textContent).not.toContain(summary.text);
    await click(t("settings-messages.collab_lark_review_summary"));
    expect(dialog()?.textContent).toContain("group-B");
    expect(dialog()?.textContent).toContain("root-2");
    expect(dialog()?.textContent).toContain(summary.text);
    expect(dialog()?.querySelector("b")).toBeNull();
    await click(t("common.cancel"));
    expect(writes).toHaveLength(1);
    await click(t("settings-messages.collab_lark_review_summary"));
    await click(t("settings-messages.collab_lark_share"));
    expect(writes.at(-1)).toEqual({ share_summary: summary.id });
    await click(t("settings-messages.collab_lark_review_revoke"));
    expect(dialog()?.textContent).toContain("group-B");
    await click(t("settings-messages.collab_lark_revoke"));
    expect(writes).toEqual([{ approve_request: request.id }, { share_summary: summary.id }, { revoke_binding: binding.id }]);
  });

  it("keeps denial and discard separate from granting and sending, and confirms a reset", async () => {
    const writes = await mount(() => view, () => reply(view));
    await click(t("settings-messages.collab_lark_review_request"));
    await click(t("settings-messages.collab_lark_deny"));
    await click(t("settings-messages.collab_lark_review_summary"));
    await click(t("settings-messages.collab_lark_discard"));
    expect(writes).toEqual([{ reject_request: request.id }, { discard_summary: summary.id }]);
    await act(async () => toggle().click());
    expect(dialog()?.textContent).toContain(t("settings-messages.collab_lark_reset_title"));
    expect(writes).toHaveLength(2);
    await click(t("settings-messages.collab_lark_reset"));
    expect(writes.at(-1)).toEqual({ enabled: false });
  });

  it("refreshes after an uncertain send and never retries the old preview", async () => {
    let state = view;
    const writes = await mount(() => state, () => {
      state = { ...view, bindings: [] };
      return reply({ error: "unconfirmed" }, 409);
    });
    await click(t("settings-messages.collab_lark_review_summary"));
    await click(t("settings-messages.collab_lark_share"));
    expect(dialog()).toBeNull();
    expect(host.textContent).not.toContain(t("settings-messages.collab_lark_review_summary"));
    state = view;
    await click(t("settings-messages.collab_lark_refresh"));
    expect(host.textContent).toContain(t("settings-messages.collab_lark_review_summary"));
    expect(writes).toEqual([{ share_summary: summary.id }]);
  });

  it("retries a failed permissions read without acting on a request", async () => {
    let unavailable = true;
    const writes = await mount(() => {
      if (unavailable) throw new TypeError("offline");
      return view;
    }, () => reply(view));
    expect(host.textContent).toContain(t("settings-messages.collab_lark_read_failed"));
    expect(host.textContent).not.toContain(request.chat_id);
    unavailable = false;
    await click(t("settings.retry"));
    expect(host.textContent).toContain(request.chat_id);
    expect(dialog()).toBeNull();
    expect(writes).toEqual([]);
  });

  it("keeps revocation available if the template list cannot load", async () => {
    const writes = await mount(() => view, () => reply(view), true, false);
    expect(host.textContent).toContain(t("settings-messages.collab_lark_groups_failed"));
    await click(t("settings-messages.collab_lark_review_revoke"));
    await click(t("settings-messages.collab_lark_revoke"));
    expect(writes).toEqual([{ revoke_binding: binding.id }]);
  });

  it("retires an open confirmation when the owner changes", async () => {
    let state = view;
    const writes = await mount(() => state, () => reply(view));
    await click(t("settings-messages.collab_lark_review_summary"));
    expect(dialog()?.textContent).toContain(summary.text);
    state = { ...view, requests: [], bindings: [] };
    await act(async () => setToken("replacement-owner"));
    await flush();
    expect(dialog()).toBeNull();
    expect(host.textContent).not.toContain(request.chat_id);
    expect(writes).toEqual([]);
  });

  it("never grants a destination this client cannot identify", async () => {
    const writes = await mount(() => ({ ...view, requests: [{ ...request, mode: "future" }] }), () => reply(view));
    await click(t("settings-messages.collab_lark_review_request"));
    expect(dialog()?.textContent).toContain(t("settings-messages.collab_lark_unknown"));
    await click(t("settings-messages.collab_lark_approve"));
    expect(writes).toEqual([]);
  });

  it("only submits a pending approval once and shows feedback immediately", async () => {
    let finish!: (response: Response) => void;
    const deferred = new Promise<Response>((resolve) => { finish = resolve; });
    const writes = await mount(() => view, () => deferred);
    await click(t("settings-messages.collab_lark_review_request"));
    const approve = [...dialog()!.querySelectorAll("button")].find((button) => button.textContent === t("settings-messages.collab_lark_approve"))!;
    await act(async () => {
      approve.click();
      approve.click();
    });
    expect(dialog()?.textContent).toContain(t("settings-messages.collab_lark_saving"));
    expect(writes).toEqual([{ approve_request: request.id }]);
    await act(async () => finish(reply({ ...view, requests: [] })));
    await flush();
    expect(dialog()).toBeNull();
    expect(host.textContent).not.toContain(t("settings-messages.collab_lark_review_request"));
  });

  it("keeps review content and actions out of a read-only session", async () => {
    const writes = await mount(() => view, () => reply(view), false);
    expect(toggle().disabled).toBe(true);
    expect(host.textContent).not.toContain(request.chat_id);
    expect(host.textContent).not.toContain(t("settings-messages.collab_lark_review_summary"));
    expect(writes).toEqual([]);
  });
});
