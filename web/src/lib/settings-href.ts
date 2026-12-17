// Settings URL and category types shared by the headless client and the view. Keeping this pure module in lib/
// lets scoped Assistant clients build links without importing the default panel.
export type CoreTab = "general" | "appearance" | "messaging" | "persona" | "prompts" | "notifications" | "models" | "agents" | "integrations" | "channels" | "connectors" | "sources" | "extensions" | "shortcuts" | "advanced" | "devices" | "hub" | "managers" | "knowledge" | "avatar" | "labs";
/** A feature module's category (core/module-host.ts `settingsTabs`): its key, never a core one. */
export type ModuleTab = string & { readonly moduleTab?: never };
/** A category: one of the core's, or an enabled module's. */
export type Tab = CoreTab | ModuleTab;
export const AGENT_KINDS = ["claude", "codex", "agy", "omp", "grok"] as const;
export type AgentTab = (typeof AGENT_KINDS)[number];
export type CoreSettingsSection = "providers" | "model-config" | "runtimes" | "execution-channels" | "translation" | "repositories" | "knowledge-items" | AgentTab;
/** A feature module's section inside a core Settings page. */
export type ModuleSettingsSection = string & { readonly moduleSection?: never };
export type SettingsSection = CoreSettingsSection | ModuleSettingsSection;

// The tab whose page opens one of its items, and the query parameter that names it.
export const SUB: Partial<Record<Tab, string>> = { models: "purpose", channels: "channel", extensions: "extension", connectors: "connector", sources: "state", integrations: "integration", hub: "page" };

/** The stable DOM anchor of the Collaboration roles editor on Settings › Models & engines › By use. */
export const COLLABORATION_ROLES_SETTINGS_ANCHOR = "settings-collaboration-roles";

/** The URL of a category (and its open item). "General" is plain /settings on a wide screen, where that opens it; on a
 *  phone /settings is the list, so it is named. */
export function settingsHref(tab: Tab, id: string | null, phone: boolean, manager?: string | null, section?: SettingsSection | null): string {
  const param = SUB[tab];
  // Only the Recovery page is a Hub item with its own URL.
  const item = tab === "hub" && id !== "recovery" ? null : id;
  const query = `/settings?tab=${tab}${item && param ? `&${param}=${encodeURIComponent(item)}` : ""}${manager ? `&manager=${encodeURIComponent(manager)}` : ""}`;
  return `${tab === "general" && !phone ? "/settings" : query}${section ? `#settings-${section}` : ""}`;
}

export type IntegrationFilter = "all" | import("./integrations-projection-wire").IntegrationFilterCapability;
export type DataFlowTab = "overview" | "rules" | "sources" | "inbox-automation";
export type IntegrationScope = { kind: "current" } | { kind: "owned"; manager: string };

export type IntegrationView =
  (
    | { kind: "list" | "catalog" | "markets" | "sent" | "unavailable" }
    | { kind: "data-flow"; tab?: DataFlowTab }
    | { kind: "builtin" | "builtin_module" | "extension" | "channel" | "connector"; id: string }
    | { kind: "page"; id: string; ui: string }
    | { kind: "source"; state: string }
    | { kind: "item"; market: string; id: string }
  ) & { prefill?: string };

export interface IntegrationsRoute {
  scope: IntegrationScope;
  view: IntegrationView;
  filter: IntegrationFilter;
}

export function integrationScope(manager?: string | null): IntegrationScope {
  return manager ? { kind: "owned", manager } : { kind: "current" };
}

export function integrationManager(scope: IntegrationScope): string | undefined {
  return scope.kind === "owned" ? scope.manager : undefined;
}

export const withOwner = (id: string, owner?: string) => owner ? `${id}@${owner}` : id;

export function unifiedSub(view: IntegrationView, owner?: string): string | null {
  switch (view.kind) {
    case "list":
    case "unavailable": return null;
    case "sent": return withOwner("-sent", owner);
    case "catalog": return "-market";
    case "markets": return "-markets";
    case "item": return `-market/${view.market}/${withOwner(view.id, owner)}`;
    case "page": return `ext:${withOwner(view.id, owner)}/ui/${view.ui}`;
    case "data-flow": return withOwner("-sources", owner);
    case "source": return `${withOwner("-sources", owner)}/${encodeURIComponent(view.state)}`;
    case "extension": return `ext:${withOwner(view.id, owner)}`;
    default: return `${view.kind}:${withOwner(view.id, owner)}`;
  }
}

export function integrationQuery({ scope, view, filter }: IntegrationsRoute): URLSearchParams {
  const owner = integrationManager(scope);
  const sub = unifiedSub(view, owner);
  const query = new URLSearchParams({ tab: "integrations" });
  if (owner) query.set("manager", owner);
  if (sub) query.set("integration", sub);
  if (filter !== "all") query.set("filter", filter);
  if (view.kind === "data-flow" && view.tab) query.set("flow", view.tab);
  if (view.prefill !== undefined) query.set("set", view.prefill);
  return query;
}

/** Shareable integration links retain the owner syntax understood by older Web clients. */
export function integrationHref(view: IntegrationView, manager?: string | null, filter: IntegrationFilter = "all"): string {
  return `/settings?${integrationQuery({ scope: integrationScope(manager), view, filter })}`;
}

export function isIntegrationDetailRoute(view: IntegrationView): boolean {
  return view.kind === "builtin" || view.kind === "builtin_module" || view.kind === "extension" ||
    view.kind === "channel" || view.kind === "connector" || view.kind === "source";
}
