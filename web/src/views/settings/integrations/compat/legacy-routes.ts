// Inbound integration bookmarks, including links saved by earlier Web and native clients.
import { isLegacyIntegrationTab, parseSettingsPath, splitSettingsOwner, type LegacyIntegrationTab } from "../../../../lib/deep-links";
import { decodeURIComponentSafe } from "../../../../lib/uri";
import {
  SUB, integrationHref, integrationManager, integrationQuery, integrationScope, unifiedSub,
  type DataFlowTab, type IntegrationFilter, type IntegrationsRoute, type IntegrationView,
} from "../../../../lib/settings-href";

type IntegrationTab = "integrations" | LegacyIntegrationTab;
type ViewAddress = { view: IntegrationView; owner?: string };

const BUILTIN_IDS = new Set(["mail", "feishu-bot", "lark", "imessage", "github", "larkcli"]);
const BUILTIN_CHANNEL_IDS = new Set(["apps", "voice", "feishu-mention", "feishu"]);
const CONNECTOR_ANCHORS = new Map([["#lark", "lark"], ["#sent", "-sent"]]);
// Keep the URL vocabulary exhaustive without adding the projection decoder to Settings preloads.
const URL_FILTERS = { all: true, channels: true, data: true, tools: true } satisfies Record<IntegrationFilter, true>;

export function isIntegrationTab(tab: string | null): tab is IntegrationTab {
  return tab === "integrations" || isLegacyIntegrationTab(tab);
}

export function normalizeDataFlowTab(value: string | null | undefined): DataFlowTab | undefined {
  return value === "overview" || value === "rules" || value === "sources" || value === "inbox-automation" ? value : undefined;
}

function sourceView(state?: string | null, tab?: DataFlowTab): IntegrationView {
  if (state) return { kind: "source", state };
  return tab ? { kind: "data-flow", tab } : { kind: "data-flow" };
}

function objectView(kind: "builtin" | "builtin_module" | "extension" | "channel" | "connector", sub: string): ViewAddress {
  const { id, manager } = splitSettingsOwner(sub);
  return { view: id ? { kind, id } : { kind: "list" }, owner: manager };
}

function extensionView(sub: string): ViewAddress {
  if (sub === "-market") return { view: { kind: "catalog" } };
  if (sub === "-markets") return { view: { kind: "markets" } };
  const item = /^-market\/([^/]+)\/([^/@]+)(?:@([^/]+))?$/.exec(sub);
  if (item) return { view: { kind: "item", market: item[1]!, id: item[2]! }, owner: item[3] };
  const page = /^([^/@-][^/@]*)(?:@([^/]+))?\/ui\/([^/]+)$/.exec(sub);
  if (page) return { view: { kind: "page", id: page[1]!, ui: page[3]! }, owner: page[2] };
  if (sub.startsWith("-") || sub.includes("/")) return { view: { kind: "list" } };
  return objectView("extension", sub);
}

function unifiedView(sub: string): ViewAddress {
  const sent = /^-sent(?:@([^/]+))?$/.exec(sub);
  if (sent) return { view: { kind: "sent" }, owner: sent[1] };
  const source = /^-sources(?::(overview|rules|sources))?(?:@([^/]+))?(?:\/(.*))?$/s.exec(sub);
  if (source) {
    const raw = source[3];
    const state = raw && !/^\s*[\[{]/.test(raw) ? decodeURIComponentSafe(raw) : raw;
    const flowTab = normalizeDataFlowTab(source[1]);
    return { view: sourceView(state, flowTab), owner: source[2] };
  }

  const object = /^(builtin_module|builtin|extension|ext|channel|connector):(.*)$/.exec(sub);
  if (object) {
    const [, prefix, id] = object;
    switch (prefix) {
      case "ext":
      case "extension": return id?.includes("/") ? extensionView(id) : objectView("extension", id ?? "");
      case "builtin_module":
      case "builtin":
      case "channel":
      case "connector": return id && !id.includes("/") ? objectView(prefix, id) : { view: { kind: "list" } };
    }
  }

  return BUILTIN_IDS.has(splitSettingsOwner(sub).id) ? objectView("builtin", sub) : extensionView(sub);
}

function legacyView(tab: LegacyIntegrationTab, sub: string): ViewAddress {
  switch (tab) {
    case "sources": {
      const source = /^@([^/]+)(?:\/(.*))?$/s.exec(sub);
      return source ? { view: sourceView(source[2]), owner: source[1] } : { view: sourceView(sub) };
    }
    case "connectors": {
      const sent = /^-sent(?:@([^/]+))?$/.exec(sub);
      if (sent) return { view: { kind: "sent" }, owner: sent[1] };
      const { id } = splitSettingsOwner(sub);
      return objectView(id === "mail" || id === "lark" || id === "feishu-bot" ? "builtin" : "connector", sub);
    }
    case "channels": {
      const { id, manager } = splitSettingsOwner(sub);
      return id === "feishu" ? { view: { kind: "builtin", id: "feishu-bot" }, owner: manager } : objectView("channel", sub);
    }
    case "extensions":
      return extensionView(sub);
  }
}

function defaultFilter(tab: IntegrationTab, view: IntegrationView): IntegrationFilter {
  if (view.kind !== "list") return "all";
  if (tab === "channels") return "channels";
  if (tab === "connectors") return "data";
  return "all";
}

export function decodeIntegrationsRoute(
  tab: IntegrationTab,
  sub: string | null,
  query = new URLSearchParams(),
  { pathOwner, actionOwner, hash }: { pathOwner?: string; actionOwner?: string; hash?: string } = {},
): IntegrationsRoute {
  if (tab === "extensions" && (sub === "-channels" || sub?.startsWith("-channels/"))) {
    tab = "channels";
    sub = sub.slice("-channels/".length) || null;
  }
  const parsed = tab === "integrations" ? unifiedView(sub ?? "") : legacyView(tab, sub ?? "");
  // A legacy page can carry its original view when two unified views share a legacy destination.
  // Accept that hint only if both representations address the same legacy page.
  const hint = tab !== "integrations" && query.has("integration") ? unifiedView(query.get("integration")!) : null;
  const hinted = hint
    ? legacyIntegrationTarget({ scope: integrationScope(), view: hint.view, filter: "all" })
    : null;
  const useHint = hinted?.tab === tab && unifiedSub(legacyView(hinted.tab, hinted.sub ?? "").view) === unifiedSub(parsed.view);
  const rawView = useHint ? hint!.view : parsed.view;
  const queryFlow = normalizeDataFlowTab(query.get("flow"))
    ?? (hash === "#inbox-todo-forward" || hash === "#sent" ? "rules" : undefined);
  const view: IntegrationView = rawView.kind === "data-flow" && !rawView.tab && queryFlow
    ? { ...rawView, tab: queryFlow }
    : rawView;
  const requestedFilter = query.get("filter");
  const filter = requestedFilter === null ? defaultFilter(tab, view)
    : Object.hasOwn(URL_FILTERS, requestedFilter) ? requestedFilter as IntegrationFilter : "all";
  const owners = new Set([...query.getAll("manager"), pathOwner, parsed.owner, useHint ? hint!.owner : undefined].filter(Boolean));
  const [owner] = owners;
  // The action owner is a claim too, even when its successful destination would follow the current assistant.
  if (actionOwner) owners.add(actionOwner);
  if (owners.size > 1) return { scope: integrationScope(), view: { kind: "unavailable" }, filter };

  const values = query.getAll("set");
  return {
    scope: integrationScope(owner),
    view: values.length === 1 ? { ...view, prefill: values[0]! } : view,
    filter,
  };
}

/** Decode every supported bookmark before resolving the assistant that owns the page. */
export function readIntegrationsAddress(search: string, path = "/settings", hash = "", actionOwner?: string) {
  const query = new URLSearchParams(search);
  // Keep a path's owner separate so a conflicting query or item owner cannot overwrite it.
  const pathRoute = parseSettingsPath(path);
  const rawTab = pathRoute?.tab ?? query.get("tab");
  // The old mirror editor lived on the server page and recorded its own assistant in the query.
  if (rawTab === "hub" && query.get("page") !== "recovery"
      && (hash === "#mirrors" || (!hash && query.has("manager")))) {
    return {
      tab: "integrations" as const,
      route: decodeIntegrationsRoute("integrations", "-markets", query, { actionOwner }),
      anchoredItem: true,
      movedMirror: true,
    };
  }
  const tab = rawTab === "plugins" ? "extensions" : rawTab === "sent" ? "connectors" : rawTab;
  if (!isIntegrationTab(tab)) return null;
  const sub = rawTab === "sent" ? "-sent"
    : pathRoute?.sub ?? query.get(SUB[tab]!) ?? (tab === "extensions" ? query.get("plugin") : null);
  const anchorSub = tab === "integrations" && hash === "#inbox-todo-forward" ? "-sources"
    : tab === "integrations" || tab === "connectors" ? CONNECTOR_ANCHORS.get(hash) : undefined;
  return {
    tab,
    route: decodeIntegrationsRoute(tab, sub || anchorSub || null, query, { pathOwner: pathRoute?.manager, actionOwner, hash }),
    anchoredItem: !sub && Boolean(anchorSub),
    movedMirror: false,
  };
}

/** A Settings action uses a local path, including the relative settings_url form sent by older hubs. */
export function readIntegrationsLink(href: string, actionOwner?: string) {
  const parts = /^(\/?settings(?:\/[^?#]*)?)(\?[^#]*)?(#.*)?$/.exec(href);
  if (!parts) return null;
  const [, rawPath = "", search = "", hash = ""] = parts;
  const path = rawPath.startsWith("/") ? rawPath : `/${rawPath}`;
  const address = readIntegrationsAddress(search, path, hash, actionOwner);
  return address && { ...address, path, search, hash };
}

export function larkSettingsBackHref(href?: string): string {
  if (!href) return integrationHref({ kind: "builtin", id: "feishu-bot" });
  const link = readIntegrationsLink(href);
  if (!link || link.route.view.kind === "unavailable") return href;
  const { scope, view, filter } = link.route;
  return integrationHref(view, integrationManager(scope), filter) + link.hash;
}

/** Recognize the paired address in a bookmark generated by the former Web switcher. */
function legacyIntegrationTarget({ view, filter }: IntegrationsRoute): { tab: LegacyIntegrationTab; sub: string | null } {
  switch (view.kind) {
    case "list":
    case "unavailable": return { tab: filter === "channels" ? "channels" : filter === "data" ? "connectors" : "extensions", sub: null };
    case "sent": return { tab: "connectors", sub: "-sent" };
    case "data-flow": return { tab: "sources", sub: null };
    case "source": return { tab: "sources", sub: view.state };
    case "catalog":
    case "markets":
    case "item": return { tab: "extensions", sub: unifiedSub(view) };
    case "page": return { tab: "extensions", sub: `${view.id}/ui/${view.ui}` };
    case "extension": return { tab: "extensions", sub: view.id };
    case "channel": return { tab: "channels", sub: view.id };
    case "connector": return { tab: "connectors", sub: view.id };
    case "builtin_module":
    case "builtin": return { tab: BUILTIN_CHANNEL_IDS.has(view.id) ? "channels" : "connectors", sub: view.id };
  }
}

export function redirectIntegrationAddress(search: string, hash: string, path: string, address: NonNullable<ReturnType<typeof readIntegrationsAddress>>): string | null {
  const { route, tab, anchoredItem } = address;
  if (route.view.kind === "unavailable") return null;
  const q = new URLSearchParams(search);
  if (tab === "integrations" && !anchoredItem && (path === "/settings" || path === "/settings/")) {
    const owner = integrationManager(route.scope);
    if (!owner || q.get("manager")) return null;
    q.set("manager", owner);
  } else {
    for (const key of ["tab", "manager", "integration", "filter", "flow", "channel", "connector", "extension", "plugin", "state", "set", "purpose"]) {
      q.delete(key);
    }
    integrationQuery(route).forEach((value, key) => q.set(key, value));
  }
  return `/settings?${q}${address.movedMirror ? "#mirrors" : hash}`;
}
