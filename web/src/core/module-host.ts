// The module host (#13434, part of #13430 "Persona Core and modules"; docs/web/web.md "Modules"). Persona Core is the
// app without its optional features; each optional feature is a module under src/modules/<id>/ that reaches the shell
// only through what it registers here. This file knows no module: src/modules/index.ts (the module list, the only place
// module ids appear) registers each module's static descriptor, and the shell reads the registry back (its routes, its
// sidebar entries, its titles), never a module's code.
//
// A module is present only while it is enabled: the hub serves it (the hub flag rule below) and this browser has not
// hidden it in its integration detail (core/module-switch.ts). A hidden module has no sidebar
// entry and does not load its code or strings. Its page can show a Settings link when the current assistant has it off.
// Its code and strings load on first use (loadModule), never at start.
// General owns the permanent browser switches. Labs admits only reversible trials with a stable default and a tracked exit.
//
// Field names follow the module contract of #13430 section 4 (`id`, `api`, `needs`, `wants`, `feature`, `shell_places`,
// `settings`, `chat_card_kinds`, `composer_actions`, `chat_accessories`, `i18n_namespaces`), in this codebase's camelCase:
//   id → id · api → api · needs → needs · wants → wants · feature → feature
//   shell_places → routes + extensionPages + navItems + kbKinds + standalonePages
//   settings → settingsTabs + settingsRows · chat_card_kinds → cardRenderers · composer_actions + chat_accessories → chatSlots
//   i18n_namespaces → i18nNamespaces (+ locales)
// Served: id, api (checked against MODULE_API), needs (the ESLint boundary), feature, routes, navItems, extensionPages
// (reserved `/extension/<id>/…` pages, also shell_places), kbKinds (the knowledge detail's `kb.detail` slot, also
// shell_places), standalonePages (a page drawn without the app shell, served by main.tsx; also shell_places),
// settingsRows (rows in a core Settings page's section, SETTINGS_ROW_PLACES; also `settings`), navItems' `shown`,
// i18nNamespaces / locales, chatSlots (#13846: ChatView,
// Composer and Interactions draw what a module's code fills, ChatSlotOutlet), shellSlots (#20622: the sidebar, the rail and
// a narrow screen's page draw what a module keeps live away from its page, core/ShellSlots.tsx; also shell_places), settingsTabs (Settings draws the module's
// page under its own category) and cardRenderers (a pending card of a kind the core has no card for). Declared but not
// yet served: wants. registerModule refuses a descriptor that fills it, or that names a slot, a tab or a card kind the
// shell does not have or keeps for itself, so nothing is silently dropped; loadModule refuses code that does not fill
// what its descriptor names.
// The other contract fields (hub_routes, mcp_tools, prompt_sections, background_jobs, …) belong to the server.
//
// The hub flag rule (agreed for every client on #13844): a module's `feature` is `module.<id>` (moduleFeature). A hub
// that publishes module flags also announces the marker MODULES_FEATURE. The current online assistant's list takes
// precedence over the hello. A marked list without the module's flag turns it off. With no marker the host leaves it on, so
// defaults never change and nothing waits on the hello to draw. Each hub's last module flags are remembered per hub
// (origin and reverse-proxy subpath, #14431) and used on reload until the new hello arrives, so an off module is neither
// drawn nor fetched while waiting for the hello.
import type { ChatSlot, LiveSlot, ModuleSlot } from "./ui-contracts";
import type { ComponentType, ReactElement, ReactNode, RefObject } from "react";
import { useSyncExternalStore } from "react";
import { addCatalogs, type CatalogLoaders } from "../i18n";
import type { IconName } from "../ui/icons";
import type { UIColor } from "../lib/extension-ui-v6";
import type { InboxItem } from "../lib/inbox";
import type { MailAccount } from "../lib/agent-settings";
import type { FileContent } from "../lib/files";
import type { Route } from "../lib/router";
import type { KBDetail, KBEntry } from "../lib/kb";
import type { AgentLaunch } from "../lib/new-agent";
import type { State } from "../lib/store";
import type { Interaction, Item, Session } from "../lib/types";
import type { TaskDetailsResponse, TaskSummary } from "../features/tasks/types";
import { moduleSwitchedOff, subscribeModuleSwitches } from "./module-switch";
import { readHubModules, rememberHubModules } from "./module-hub-storage";

import { MODULES_FEATURE } from "./module-flags";

// The hub flag names (the rule above) live in module-flags.ts, so a descriptor can name its flag without the host.
export { MODULES_FEATURE, moduleFeature } from "./module-flags";

/** The typed chat slots a module may fill (#13430 `composer_actions`, `chat_accessories`), each drawn by the chat page
 *  where the comment on ChatSlotComponents says. */
export type { ChatSlot };
export const CHAT_SLOTS: readonly ChatSlot[] = "composer.trailingAction chat.tail chat.bar interaction.asked starter.trailingAction".split(" ") as ChatSlot[];

/** The typed shell slots a module may fill: what it keeps going outside the page that started it (a voice call, #20622),
 *  drawn by the shell on every page. A shell slot never loads a module: only code already in draws (a chat page loaded
 *  it to start what is live), so a first screen without anything live draws and loads nothing. What is live outlives
 *  the module's switch (#22594): a module turned off while its code is in still draws its live part, since something it
 *  started (a meeting recording, a call) keeps going and must stay in reach until it ends; the part draws nothing once
 *  nothing is live. */
export type ShellSlot = keyof LiveSlot;
export const SHELL_SLOTS: readonly ShellSlot[] = ["shell.live"];

/** A call this device answered (the hub's urgent calls, docs/assistant/urgent-call.md) that a module may take on by its
 *  `kind` (#19127: the weekly review's meeting walks the review): the call's id and kind, its conversation, and the rest
 *  of the hub's `GET /api/v1/assistant/calls/{id}` for the module to read what its kind adds. The core names no kind. */
export interface AnsweredCall {
  id: string;
  kind: string;
  machineId?: string;
  conversationId?: string;
  /** The hub's call as read, for the fields the kind adds. */
  info: Readonly<Record<string, unknown>>;
}

/** Where the shell draws `shell.live`: the sidebar's foot (a wide screen's column and a narrow screen's drawer), the
 *  folded rail, and a strip over a narrow screen's page. */
export type ShellLivePlace = "sidebar" | "rail" | "top";

/** The components a module's code gives for the shell slots its descriptor names: `shell.live` with its place, drawing
 *  nothing while nothing of the module is live away from its own page. */
export interface ShellSlotComponents {
  "shell.live"?: ComponentType<{ place: ShellLivePlace }>;
}

/** What a chat page hands every chat slot: which conversation it shows, and what of it a slot may read or do. */
export interface ChatPageProps {
  mid: string;
  sid: string;
  /** This page's own id: the same conversation may be open twice (a page and a side panel). */
  owner: string;
  session: Session | undefined;
  /** Persona's own conversation, not an Agent's. */
  assistant: boolean;
  /** Who answers here, in words (the Agent's title, or Persona's name). */
  label: string;
  /** Persona's name. */
  persona: string;
  /** Whether a message can be sent from here now (online, and the session takes one). */
  canSend: boolean;
  /** The transcript as the page has it, read when asked. */
  items: () => readonly Item[];
  /** The cards waiting on the user in this conversation. */
  cards: readonly Interaction[];
  /** Stops the Agent's turn, where it can be stopped. */
  onStopAgent?: () => void;
}

/** What a module offers at the composer's trailing end (`composer.trailingAction`): drawn by the composer in its own
 *  style (a tool button; with an empty box and nothing to stop, a `primary` one takes the Send button's place, round). */
export interface ComposerAction {
  placementId: `module/${string}/${string}`;
  icon: IconName;
  /** Its accessible name. */
  name: string;
  /** Its tooltip. */
  label: string;
  /** A primary action draws stronger, and takes the Send button's place while there is nothing to send or stop. */
  primary: boolean;
  onClick: () => void;
  /** Its own `data-` attributes (a test id), over the composer's `data-testid="composer-action"`. */
  attributes?: Readonly<Record<`data-${string}`, string>>;
}

/** What the new-conversation page hands `starter.trailingAction`: there is no conversation yet, and the page opens one
 *  for the module (docs/web/web.md "Modules"). */
export interface StarterPageProps {
  /** Who answers there, in words (Persona's name). */
  label: string;
  /** Whether the page can open a conversation now (online, set up, no first message on its way). Turning false while
   *  `open` is still on its way (the page went offline) means the module stops wanting it. */
  canStart: boolean;
  /**
   * Opens the conversation with no first message, with the page's picks (model, computer, assistant; the main
   * conversation on the main page), and moves the page to it unless `wanted()` has turned false by then. Settles with
   * its row, or null when it did not start (the page says why) or is no longer wanted (the page stays where it is).
   */
  open: (wanted: () => boolean) => Promise<{ machine_id: string; session_id: string } | null>;
  /** How the module's call on its way to a conversation the page opens stands now, from its press on, told again to a
   *  page that mounts while one is on its way (the user left and came back): "opening" while it waits for its
   *  conversation, "ending" once hung up before that start is over, null with none (and as the module's part goes). The
   *  page holds its box by this alone (`open` holds nothing): while one opens, so it sends no first message of its own
   *  beside it, and on the main page while one ends too, since its start may still make the main conversation. */
  calling: (state: "opening" | "ending" | null) => void;
}

/** Where a module's `chat.bar` is drawn: over the composer (last in the dock above it), or in the composer's place. */
export type ChatBarPlace = "dock" | "composer";

/**
 * The components a module's code gives for the chat slots its descriptor names:
 * - `composer.trailingAction`: mounted while authorized or receiving an explicit call request. It tells the page
 *   its action with `offer` (undefined: none now). The first module with an offer has the
 *   place.
 * - `chat.tail`: at the end of the thread, after the last message.
 * - `chat.bar`: drawn twice, with `place`: in the dock over the composer, and where the composer is. While one says
 *   `take(true)`, the composer (its draft kept) and the Assistant's action rows give it their place.
 * - `interaction.asked`: in a pending card's kicker row, after its kind: a mark about the card (or nothing).
 * - `starter.trailingAction`: the new-conversation page's composer, with no conversation yet (`StarterPageProps`); it
 *   offers its action as `composer.trailingAction` does, and may draw what it shows while the page opens one.
 */
export interface ChatSlotComponents {
  "composer.trailingAction"?: ComponentType<ChatPageProps & { offer: (action: ComposerAction | undefined) => void }>;
  "chat.tail"?: ComponentType<ChatPageProps>;
  "chat.bar"?: ComponentType<ChatPageProps & { place: ChatBarPlace; take: (taken: boolean) => void }>;
  "interaction.asked"?: ComponentType<{ interaction: Interaction }>;
  "starter.trailingAction"?: ComponentType<StarterPageProps & { offer: (action: ComposerAction | undefined) => void }>;
}

/** A page of the module (#13430 `shell_places`): every address under `/<base>` and under each alias opens it. */
export interface ModuleRoute {
  /** The address' first segment (`health` for `/health/…`). Must not be one of the core's. */
  base: string;
  /** Older addresses that open the same page, as their leading segments (`["tracks", "health"]` for `/tracks/health/…`). */
  aliases?: readonly (readonly string[])[];
  /** Accepts an explicit owning assistant in `?manager=`. */
  managerScoped?: boolean;
  /** The window title while the page is open. Its key must be in the first screen's catalog: it is read before the
   *  module's own strings are in. */
  title: () => string;
}

/** A sidebar entry of the module (#13430 `shell_places`). Its label is read before the module's code or strings load,
 *  so its keys live in the shell's own namespaces (sidebar.json), not the module's. */
export interface ModuleNavItem {
  /** The entry's key (Settings › General › Sidebar pages keeps the order and the hidden ones by it). */
  key: string;
  /** The address it opens, in the app (`/health`), and the route base it lights up for. */
  path: string;
  icon: IconName;
  label: () => string;
  short?: () => string;
  /** Its icon's color with Colored sidebar icons (lib/sidebar-icons.ts). */
  color?: UIColor;
  /** The core page it comes right after, in the default order. */
  after: string;
  /** When the entry shows at all while the module is on (a browser's own choice, what the hub reads): read with each
   *  look at the sidebar, `subscribe` calls back when it may have changed. None: always. Its address still opens. */
  shown?: { get: () => boolean; subscribe: (listener: () => void) => () => void };
}

/** The places in core Settings pages where a module adds rows (#13404: the Lark connector's section of Settings ›
 *  Connectors; #19426: the Computers sub-page of Settings › Models). Each is drawn by the page where its comment says,
 *  with the rows of the enabled modules naming it. */
export type SettingsRowPlace = Extract<ModuleSlot, "connectors.lark" | "models.computers">;
export const SETTINGS_ROW_PLACES: readonly SettingsRowPlace[] = ["connectors.lark", "models.computers"];

/** The core sub-pages of Settings › Models: a module's `modelsPages` key may not collide with one. */
export const CORE_MODELS_PAGES = ["connections", "computers", "uses"] as const;
export type CoreModelsPage = (typeof CORE_MODELS_PAGES)[number];

/** A sub-page a module contributes to Settings › Models (e.g. Pools, #19426). Its label and hint are read before the
 *  module's strings load, so their keys live in shell namespaces (settings-features.json). */
export interface ModuleModelsPage {
  /** Its `?view=` value; lower-case hyphenated, not a core Models page. */
  key: string;
  label: () => string;
  hint: () => string;
  /** Optional core Models page this page appears right before; omitted appends after core pages. */
  before?: CoreModelsPage;
  /** Fragment or group anchors inside this page (for deep links and Settings search). */
  anchors?: readonly string[];
}

/** What a module's Settings › Models sub-page receives. */
export interface ModuleModelsPageProps {
  /** Report that the hub returned 404 for this page's routes, hiding the page until the assistant changes. */
  onMissing: () => void;
  /** Navigate to another Settings › Models sub-page (for example, `"connections"` from an empty state). */
  onPage: (page: string) => void;
}

/** A Settings search entry contributed by an enabled module inside a core Settings category. */
export interface ModuleSettingsSearch {
  tab: "models";
  group: () => string;
  hint?: () => string;
  anchor: string;
  /** Models sub-page holding this section (a core Models page or one of this module's `modelsPages`). */
  modelsPage?: string;
  /** Fragment or group anchors that open `modelsPage`. */
  anchors?: readonly string[];
}

/** A Settings mount declared by an enabled module. Each descriptor keeps its existing renderer contract. */
export type SettingsContribution = Readonly<{ module: string } & (
  | { kind: "tab"; tab: Readonly<ModuleSettingsTab> }
  | { kind: "row"; place: SettingsRowPlace }
  | { kind: "models-page"; page: Readonly<ModuleModelsPage> }
  | { kind: "search"; entry: Readonly<ModuleSettingsSearch> }
)>;

/** The typed slots a module may fill in the New Agent dialog (#19426). */
export type NewAgentSlot = Extract<ModuleSlot, "advanced.options">;
export const NEW_AGENT_SLOTS: readonly NewAgentSlot[] = ["advanced.options"];

/** Optional launch fields a New Agent slot merges onto the launch request before `launchAgent`. */
export type NewAgentLaunchPatch = Partial<Pick<AgentLaunch, "pool" | "stickyMachine" | "launcher">>;

/** What a New Agent slot component receives. */
export interface NewAgentSlotProps {
  open: boolean;
  machineId: string;
  /** Report the extra launch fields for this start, or undefined when none apply. */
  offer: (patch: NewAgentLaunchPatch | undefined) => void;
}

export interface NewAgentSlotComponents {
  "advanced.options"?: ComponentType<NewAgentSlotProps>;
}

/** The typed slots a module may fill in Core `/tasks` and `/tasks/:id` (#19908). */
export type TasksSlot = Extract<ModuleSlot, "tasks.page" | "tasks.detail">;
export const TASKS_SLOTS: readonly TasksSlot[] = ["tasks.page", "tasks.detail"];

/** What Core `/tasks` hands a `tasks.page` slot filler. */
export interface TasksPageSlotProps {
  selectedId?: string;
  /** Scoped manager target for list/board headers (`undefined` follows active hub scope). */
  manager?: string;
  /** Effective manager for the open task detail pane. */
  detailManager: string;
  /** Core task summaries already loaded by `/tasks` to enrich board rows without redundant reads. */
  tasks: readonly TaskSummary[];
  /** Whether the owning manager supports Core task writes. */
  canWrite: boolean;
  /** Narrow single-pane viewport. */
  narrow: boolean;
  /** Monotonically increments on manual refresh or task mutations. */
  refreshTick: number;
  /** Opens a task in Core `/tasks/:id`. */
  onSelectTask: (id: string, manager?: string) => void;
  /** Switches back to Core's minimalist flat list view. */
  onSwitchToBasic: () => void;
  /** Requests a Core list/board refresh. */
  onRefresh: () => void;
  /** Opens Core's quick-create form when writing is supported. */
  onNewTask?: () => void;
  /** Optional mobile sidebar toggle. */
  onToggleSidebar?: () => void;
  /** Core quick-create form when currently open. */
  composerSlot?: ReactNode;
  /** Core detail pane (`TaskDetailView` or empty placeholder). */
  detailPane: ReactNode;
}

/** What Core `/tasks/:id` (`TaskDetailView`) hands a `tasks.detail` slot filler. */
export interface TaskDetailSlotProps {
  taskId: string;
  /** Effective owning manager ID. */
  manager: string;
  /** Loaded Core task detail envelope. */
  detail: TaskDetailsResponse;
  /** Whether the owning manager supports writes. */
  canWrite: boolean;
  /** Opens another task in Core `/tasks/:id`. */
  onOpenTask: (id: string, manager?: string) => void;
  /** Triggers a Core detail reload after a module-side update. */
  onMutated: () => void;
}

export interface TasksSlotComponents {
  "tasks.page"?: ComponentType<TasksPageSlotProps>;
  "tasks.detail"?: ComponentType<TaskDetailSlotProps>;
}

/** A Settings category of the module (#13430 `settings`), in one of Settings' groups. Its words are read before the
 *  module's strings are in (the Settings sidebar, its search), so its keys live in the shell's namespaces. */
export interface ModuleSettingsTab {
  /** Its `?tab=` value: the module's id, or the id and a hyphenated suffix (`garden`, `garden-plots`). */
  key: string;
  label: () => string;
  /** The one line under it on a phone's list of categories. */
  hint: () => string;
  icon: IconName;
  /** The group it is listed in, after the group's own categories (views/settings/nav.ts NAV_GROUPS). */
  group: "assistant" | "device" | "hub" | "labs";
}

/** What a module's Settings page receives: which of its categories is open, and an optional deep-linked manager. */
export interface ModuleSettingsProps {
  tab: string;
  /** Explicit owning manager from a deep link (`?manager=`); omitted follows the current assistant. */
  manager?: string;
}

/** What a module's card renderer receives: the pending card (its `kind` is one the module names in `cardRenderers`). */
export interface ModuleCardProps {
  interaction: Interaction;
}

/** What a module's page receives: the address' segments after its base, and the shell's sidebar toggle. */
export interface ModulePageProps {
  path: readonly string[];
  manager?: string;
  onToggleSidebar?: () => void;
}

/** What a module's page drawn under a reserved extension-page id receives (`/extension/<id>/<ui>`). */
export interface ModuleExtensionPageProps {
  extension: string;
  ui: string;
  onToggleSidebar?: () => void;
}

/** The parts of a knowledge entry's page that a module draws for an entry of a kind it names (`kbKinds`, the
 *  `kb.detail` slot): the core lays the page out and puts each part where it goes. All optional. */
export interface ModuleKBDetailParts {
  /** Buttons after "Ask Persona". */
  actions?: ReactNode;
  /** Sections first in the page's body. */
  lead?: ReactNode;
  /** Sections after the entry's own facts and imported notes. */
  sections?: ReactNode;
  /** Sections after the code directories. */
  tail?: ReactNode;
  /** Dialogs the parts open. */
  dialogs?: ReactNode;
  /** The module shows the entry's summary itself: the page leaves its profile out. */
  hideProfile?: boolean;
}

/** What the `kb.detail` slot's component receives: the entry and its page's means, and `children`, the page laid out
 *  around the parts it gives. It renders `children(parts)`; before its code is in, the page draws with no parts. */
export interface ModuleKBDetailProps {
  kind: string;
  id: string;
  /** Opened from a search. */
  query?: string;
  /** The entry's detail; undefined until read. */
  detail?: KBDetail;
  entry: KBEntry;
  /** The credentials and assistant the page reads and writes with. */
  auth: { token: string; tokenOwner: string; headers: Record<string, string> };
  /** Whether the page still belongs to the same owner and assistant. */
  current: () => boolean;
  manager: string;
  /** Reads the detail again. */
  reload: (signal?: AbortSignal) => Promise<boolean>;
  onSaved: () => void;
  onOpen: (e: KBEntry) => void;
  /** The page's scroller. */
  scroller: RefObject<HTMLDivElement | null>;
  children: (parts: ModuleKBDetailParts) => ReactNode;
}

/** File kinds offered to optional previews. The viewer keeps the file and its download action. */
export type ModuleFileKind = "office" | "workbook";

export interface ModuleFilePreviewProps {
  mid: string;
  cwd?: string;
  file: FileContent;
  onDownload: () => void;
}

export interface ModuleMailboxSettingsProps {
  manager?: string;
  hideInboxSwitch?: boolean;
  reloadKey?: number;
  onHasAccounts?: (hasAccounts: boolean) => void;
}

export interface ModuleMailboxInboxSwitchProps {
  manager?: string;
  grouped?: boolean;
}

/** A module's code, loaded on first use. */
export interface ModuleCode {
  mailbox?: {
    Body: ComponentType<{ item: InboxItem; onLatest?: () => void }>;
    Compose: ComponentType<{ accounts: MailAccount[]; onClose: () => void }>;
    Settings: ComponentType<ModuleMailboxSettingsProps>;
    InboxSwitch: ComponentType<ModuleMailboxInboxSwitchProps>;
    accounts: (manager?: string) => Promise<MailAccount[]>;
  };
  FilePreview?: ComponentType<ModuleFilePreviewProps>;
  /** The page its routes open. */
  Page?: ComponentType<ModulePageProps>;
  /** The page its `extensionPages` ids open. */
  ExtensionPage?: ComponentType<ModuleExtensionPageProps>;
  /** The parts of a knowledge entry's page for the `kbKinds` it names. */
  KBDetail?: ComponentType<ModuleKBDetailProps>;
  /** What it draws in the chat slots its descriptor names (`chatSlots`). */
  chat?: ChatSlotComponents;
  /** What it draws in the shell slots its descriptor names (`shellSlots`). */
  shell?: ShellSlotComponents;
  /** Takes on an answered call of each kind its descriptor names (`callKinds`): true once it has (it opens its own page
   *  for the call), false to leave the call to the shell's own voice. */
  calls?: Readonly<Record<string, (call: AnsweredCall) => boolean>>;
  /** Its Settings pages, by `settingsTabs` key. */
  settings?: Readonly<Record<string, ComponentType<ModuleSettingsProps>>>;
  /** Its Settings › Models sub-pages, by `modelsPages` key. */
  modelsPages?: Readonly<Record<string, ComponentType<ModuleModelsPageProps>>>;
  /** Its pending cards, by `cardRenderers` kind. */
  cards?: Readonly<Record<string, ComponentType<ModuleCardProps>>>;
  /** Its rows in core Settings pages, by `settingsRows` place. */
  settingsRows?: Partial<Readonly<Record<SettingsRowPlace, ComponentType>>>;
  /** What it draws in the New Agent slots its descriptor names (`newAgentSlots`). */
  newAgent?: NewAgentSlotComponents;
  /** What it draws in the Tasks slots its descriptor names (`tasksSlots`). */
  tasks?: TasksSlotComponents;
  /** The page its `standalonePages` open (main.tsx draws what it returns as the whole page, with no app shell), given
   *  the page's address. It takes from the address what must not stay there (a token in the fragment) before App
   *  could read it; null when the address is not one of its pages after all, and the app opens instead. */
  Standalone?: (address: string) => ReactElement | null;
}

/** A module's static descriptor: small, imported at start by the module list, naming what it contributes. */
export interface ModuleDescriptor {
  /** Lower-case, hyphenated (#13430 section 2): the directory under src/modules. */
  id: string;
  /** The hub feature flag that says the hub serves it, `moduleFeature(id)` (`module.<id>`); none for a module that
   *  does not depend on the hub. Off only on a hub that publishes module flags (MODULES_FEATURE) without this one. */
  feature?: string;
  /** The module API it is written against (#13430 `api`); MODULE_API when absent. Another version is refused. */
  api?: number;
  /** Other modules it may import (ESLint holds it to this list: eslint.modules.config.mjs). */
  needs?: readonly string[];
  /** Declared, not yet served: modules it uses when they are there (#13430 `wants`). */
  wants?: readonly string[];
  /** Its name and one line on what it does, for Settings search and module navigation (shell namespaces). */
  title: () => string;
  description: () => string;
  routes?: readonly ModuleRoute[];
  /** Its pages and Settings can present stored records while the serving assistant has the module off. */
  keepsHistory?: true;
  /** Reserved extension-page ids it draws (`/extension/<id>/<ui>`, #13430 `shell_places`): a page the hub serves as a
   *  declarative extension page of its own, under an id no extension can have (ids starting with "-"). */
  extensionPages?: readonly string[];
  navItems?: readonly ModuleNavItem[];
  /** Pages it draws on their own, without the app shell: no sign-in flow, no sidebar (#14404, #13430 `shell_places`),
   *  each the first segment of its addresses (`screen` for `/screen/<machine>`). Before App loads, main.tsx asks
   *  src/modules/standalone.ts (the modules that have one) and draws `ModuleCode.Standalone`; there the hub's flag is
   *  read from one hello of its own (hubServesHere). Inside the app, standaloneAt / standaloneOn. The code comes from
   *  the module's `standalone.tsx`, which the build preloads on these addresses and lets load without waiting for the
   *  rest of the catalog (vite.config.ts): that file and what it imports statically read only the first screen's core
   *  strings, and the module's own. Not a core address, nor another module's page. */
  standalonePages?: readonly string[];
  /** Knowledge entry kinds whose page it adds parts to (`kb.detail`, #13430 `shell_places`): `ModuleCode.KBDetail`.
   *  One module per kind. */
  kbKinds?: readonly string[];
  /** Supplies live mailbox actions alongside archived Inbox items. Only one provider may own them. */
  mailbox?: true;
  /** File kinds drawn by this module's FilePreview. Each kind has one owner. */
  filePreviews?: readonly ModuleFileKind[];
  /** Its Settings categories; its code's `settings` draws each. */
  settingsTabs?: readonly ModuleSettingsTab[];
  /** Sub-pages it contributes to Settings › Models; its code's `modelsPages` draws each. */
  modelsPages?: readonly ModuleModelsPage[];
  /** Settings search entries it contributes to core Settings categories while enabled. */
  settingsSearch?: readonly ModuleSettingsSearch[];
  /** Places in core Settings pages it adds rows to (SETTINGS_ROW_PLACES); its code's `settingsRows` draws each. */
  settingsRows?: readonly SettingsRowPlace[];
  /** The New Agent slots it fills; its code's `newAgent` draws each. */
  newAgentSlots?: readonly NewAgentSlot[];
  /** The Tasks slots it fills; its code's `tasks` draws each. */
  tasksSlots?: readonly TasksSlot[];
  /** The chat slots it fills; its code's `chat` draws each. */
  chatSlots?: readonly ChatSlot[];
  /** The shell slots it fills; its code's `shell` draws each, once a page loaded that code. */
  shellSlots?: readonly ShellSlot[];
  /** The kinds of answered calls it takes on (a hub call's `kind`, e.g. `review`), handed to its code's `calls`; its code
   *  loads only once such a call is answered. */
  callKinds?: readonly string[];
  /** The pending-card kinds it renders, none the core has a card for; its code's `cards` draws each. */
  cardRenderers?: readonly string[];
  /** Its namespaces (`<id>` or `<id>-…`), loaded with its code from the shared or module-local locale directory. */
  i18nNamespaces?: readonly string[];
  /** Those namespaces' catalog, one loader per language (`?catalog=module-<id>`, web/i18n-catalogs.ts). */
  locales?: CatalogLoaders;
  /** Its code: a dynamic import(), so it is its own chunk. */
  load: () => Promise<ModuleCode>;
}

/** Whether a module is there now: "on", or "off" (switched off here, or a hub that publishes module flags lacks its
 *  flag). */
export type ModuleState = "on" | "off";

/** What the host reads of the hub: the hello's features, whether it loaded, and whether the hello arrived. The shell
 *  connects the store (connectModuleHub, App.tsx); the router imports this file, so it does not import the store itself.
 *  Until a hello arrives, any remembered module flags for this hub apply; an unseen hub has every module on. */
export type HubState = Pick<State, "features" | "loaded"> & Partial<Pick<State, "conn">>;
type ManagerModules = {
  read: (id?: string) => readonly string[] | undefined;
  subscribe: (l: () => void) => () => void;
};
const NO_HUB: HubState = { features: [], loaded: false };
let hubState: () => HubState = () => NO_HUB;
let managerModules: ManagerModules | undefined;
let offHubConn: (() => void) | undefined;

const hasLiveHello = (s: Pick<State, "features"> & Partial<Pick<State, "loaded" | "conn">>) =>
  Boolean(s.features.length || s.loaded || s.conn === "online");

export function connectModuleHub(get: () => HubState, subscribe: (l: () => void) => () => void, manager?: ManagerModules): void {
  offHubConn?.();
  hubState = get;
  managerModules = manager;
  // Both hello and reset() replace state.features with a new array reference, so watching reference changes persists
  // every hello's module flags and forgets them on reset() even before a hello has flushed.
  let lastFeatures: readonly string[] = get().features;
  const offHello = subscribe(() => {
    const s = get();
    if (s.features !== lastFeatures) rememberHubModules((lastFeatures = s.features));
    if (enabledKey() !== lastEnabled) changed();
  });
  const offManager = manager?.subscribe(changed);
  offHubConn = () => { offHello(); offManager?.(); };
  changed();
}

const MODULE_ID = /^[a-z][a-z0-9]*(-[a-z0-9]+)*$/;

/** The module API this shell serves (#13430 `api`). */
export const MODULE_API = 1;

/** The pending-card kinds the core draws itself (views/chat/Interactions.tsx InteractionCard): no module renders them. */
export const CORE_CARD_KINDS: ReadonlySet<string> = new Set("question plan permission screen elicitation".split(" "));


/** The first segments of the core's own addresses (lib/router.ts parse, and what the hub serves beside the app): a
 *  module's base or standalone page may not be one. lib/router.test.ts keeps it in step with parse. */
export const CORE_PATHS: ReadonlySet<string> = new Set([
  "s", "t", "persona", "j", "workspace-board", "requests", "overview", "history", "tracks", "assistant", "inbox", "messages",
  "starred", "published", "artifacts", "notifications", "routines", "kb", "space", "machines", "terminal", "shell", "a", "agents", "compare", "settings",
  "subscriptions", "extension", "plugin", "todos", "tasks", "review-center", "lark-oauth", "authorize-browser", "api", "login", "share", "admin",
  "assets", "split", "file", "report",
]);
/** Core addresses whose deeper paths a module may take as an alias: `/tracks/<slug>` of a space it has its own page for. */
const ALIASABLE: ReadonlySet<string> = new Set(["tracks"]);

const routePaths = (r: ModuleRoute): (readonly string[])[] => [[r.base], ...(r.aliases ?? [])];
/** Whether two paths would route the same address: one is a prefix of the other. */
const overlaps = (a: readonly string[], b: readonly string[]) => a.slice(0, Math.min(a.length, b.length)).every((x, i) => x === b[i]);
const registry = new Map<string, ModuleDescriptor>();
const listeners = new Set<() => void>();
let revision = 0;
let lastEnabled = "";
const changed = () => {
  lastEnabled = enabledKey();
  revision++;
  listeners.forEach((l) => l());
};

/** Registers a module's descriptor (src/modules/index.ts). A second registration of the same id, a malformed id, or a
 *  route base another module already claims is a programming error. */
export function registerModule(d: ModuleDescriptor): void {
  const fail = (msg: string): never => {
    throw new Error(`module "${d.id}" ${msg}`);
  };
  const checkUnique = (items: readonly string[] | undefined, what: string, of: (m: ModuleDescriptor) => readonly string[] | undefined) => {
    for (const x of items ?? []) {
      const other = [...registry.values()].find((m) => of(m)?.includes(x));
      if (other) fail(`${what} "${x}", which "${other.id}" has`);
    }
  };
  if (!MODULE_ID.test(d.id)) throw new Error(`module id "${d.id}" is not lower-case and hyphenated`);
  if (registry.has(d.id)) fail("is registered twice");
  if ((d.api ?? MODULE_API) !== MODULE_API) fail(`is written for module API ${d.api}; this shell serves ${MODULE_API}`);
  if (d.wants?.length) fail("contributes wants, which the web shell does not serve yet");
  const checkSlots = (slots: readonly string[] = [], allowed: readonly string[], kind: string) => {
    for (const slot of slots) if (!allowed.includes(slot)) fail(`fills the ${kind} "${slot}", which the web shell does not have`);
  };
  checkSlots(d.chatSlots, CHAT_SLOTS, "chat slot");
  checkSlots(d.shellSlots, SHELL_SLOTS, "shell slot");
  checkSlots(d.settingsRows, SETTINGS_ROW_PLACES, "Settings place");
  checkSlots(d.newAgentSlots, NEW_AGENT_SLOTS, "New Agent slot");
  checkSlots(d.tasksSlots, TASKS_SLOTS, "Tasks slot");
  const ownModelsPages = new Set<string>();
  for (const page of d.modelsPages ?? []) {
    if (!MODULE_ID.test(page.key)) fail(`claims the Models page "${page.key}", which is not lower-case and hyphenated`);
    if ((CORE_MODELS_PAGES as readonly string[]).includes(page.key)) fail(`claims the Models page "${page.key}", a core page`);
    if (ownModelsPages.has(page.key)) fail(`claims the Models page "${page.key}" twice`);
    if (page.before && !CORE_MODELS_PAGES.includes(page.before)) fail(`places Models page "${page.key}" before unknown core page "${page.before}"`);
    ownModelsPages.add(page.key);
  }
  checkUnique(d.modelsPages?.map((p) => p.key), "claims the Models page", (m) => m.modelsPages?.map((p) => p.key));
  for (const entry of d.settingsSearch ?? []) {
    if (entry.modelsPage && !(CORE_MODELS_PAGES as readonly string[]).includes(entry.modelsPage) && !ownModelsPages.has(entry.modelsPage)) {
      fail(`indexes Settings search anchor "${entry.anchor}" under unknown Models page "${entry.modelsPage}"`);
    }
  }
  for (const tab of d.settingsTabs ?? []) {
    if (tab.key !== d.id && !tab.key.startsWith(`${d.id}-`)) fail(`claims the Settings category "${tab.key}", which is not its id or its id and a suffix`);
  }
  for (const kind of d.cardRenderers ?? []) {
    if (CORE_CARD_KINDS.has(kind)) fail(`renders the card kind "${kind}", which the core draws`);
  }
  checkUnique(d.cardRenderers, "renders the card kind", (m) => m.cardRenderers);
  for (const kind of d.callKinds ?? []) if (!/^[a-z][a-z0-9_]*$/.test(kind)) fail(`takes the call kind "${kind}", which is not a call kind`);
  checkUnique(d.callKinds, "takes the call kind", (m) => m.callKinds);
  const standaloneOwner = (base: string) => [...registry.values()].find((m) => m.standalonePages?.includes(base));
  for (const r of d.routes ?? []) {
    for (const path of routePaths(r)) {
      if (path.length === 1 && CORE_PATHS.has(path[0]!)) fail(`claims /${path[0]}, a core address`);
      const page = standaloneOwner(path[0]!);
      if (page) fail(`claims /${path.join("/")}, which "${page.id}" draws as a page of its own`);
      if (path.length > 1 && CORE_PATHS.has(path[0]!) && !ALIASABLE.has(path[0]!)) fail(`claims /${path.join("/")}, under the core address /${path[0]}`);
      for (const other of registry.values()) {
        const taken = (other.routes ?? []).flatMap(routePaths).find((o) => overlaps(o, path));
        if (taken) fail(`claims /${path.join("/")}, which "${other.id}" has (/${taken.join("/")})`);
      }
    }
  }
  for (const id of d.extensionPages ?? []) {
    if (!/^-[a-z][a-z0-9-]*$/.test(id)) fail(`claims the extension page id "${id}", which is not a reserved one (it must start with "-")`);
  }
  for (const base of d.standalonePages ?? []) {
    if (!/^[a-z][a-z0-9-]*$/.test(base)) fail(`claims the page of its own "${base}", which is not one address segment`);
    if (CORE_PATHS.has(base)) fail(`claims /${base} as a page of its own, a core address`);
    const other = standaloneOwner(base);
    if (other) fail(`claims /${base} as a page of its own, which "${other.id}" has`);
    const routed = [...registry.values(), d].find((m) => (m.routes ?? []).flatMap(routePaths).some((p) => p[0] === base));
    if (routed) fail(`claims /${base} as a page of its own, which "${routed.id}" routes in the app`);
  }
  checkUnique(d.extensionPages, "claims the extension page id", (m) => m.extensionPages);
  checkUnique(d.kbKinds, "claims the knowledge kind", (m) => m.kbKinds);
  checkUnique(d.filePreviews, "previews the file kind", (m) => m.filePreviews);
  if (d.mailbox && registeredModules().some((m) => m.mailbox)) fail("the mailbox already has a provider");
  registry.set(d.id, d);
  changed();
}

/** Every registered module, in registration order (enabled or not). */
export function registeredModules(): readonly ModuleDescriptor[] {
  return [...registry.values()];
}

export function moduleById(id: string): ModuleDescriptor | undefined {
  return registry.get(id);
}

function managerServes(feature: string | undefined, manager?: string): boolean | undefined {
  if (!feature?.startsWith("module.")) return undefined;
  const features = managerModules?.read(manager);
  return features?.includes(MODULES_FEATURE) ? features.includes(feature) : undefined;
}

/** Whether the selected assistant explicitly advertises a module list that leaves this module off. */
export const moduleDisabledForManager = (d: ModuleDescriptor) => managerServes(d.feature) === false;

/** Module flags follow the selected assistant's publication, with the live or remembered hello as fallback. */
export function hubServes(feature: string | undefined, s: Pick<State, "features"> & Partial<Pick<State, "loaded" | "conn">> = hubState(), manager?: string): boolean {
  if (!feature) return true;
  const offered = managerServes(feature, manager);
  if (offered !== undefined) return offered;
  if (hasLiveHello(s)) return !s.features.includes(MODULES_FEATURE) || s.features.includes(feature);
  const kept = readHubModules();
  return !kept || kept.includes(feature);
}

/** Whether `d` is offered and its switch is on in this browser. */
export function moduleState(d: ModuleDescriptor, s: HubState = hubState(), manager?: string): ModuleState {
  if (moduleSwitchedOff(d.id)) return "off";
  return hubServes(d.feature, s, manager) ? "on" : "off";
}

export const moduleOn = (id: string, s?: HubState, manager?: string) => {
  const d = registry.get(id);
  return d !== undefined && moduleState(d, s, manager) === "on";
};

/** The enabled modules, for code outside React. */
export function enabledModules(s?: HubState): ModuleDescriptor[] {
  return [...registry.values()].filter((d) => moduleState(d, s) === "on");
}

/** History can be opened while the assistant has paused the module. The browser's own hide switch still applies. */
export function modulePagesVisible(d: ModuleDescriptor, s?: HubState, manager?: string): boolean {
  return !moduleSwitchedOff(d.id) && (d.keepsHistory === true || hubServes(d.feature, s, manager));
}

/** A module page or its assistant-specific unavailable notice, "absent" for other disabled pages, null when unclaimed. */
export function moduleRouteAt(segments: readonly string[], manager?: string): Extract<Route, { name: "module" }> | "absent" | null {
  for (const d of registry.values()) {
    for (const r of d.routes ?? []) {
      const prefix = routePaths(r).find((p) => p.length <= segments.length && p.every((x, i) => segments[i] === x));
      if (!prefix) continue;
      if (manager && r.managerScoped) {
        if (moduleSwitchedOff(d.id)) return "absent";
        return { name: "module", module: d.id, base: r.base, path: segments.slice(prefix.length), manager };
      }
      if (!modulePagesVisible(d) && !moduleDisabledForManager(d)) return "absent";
      return { name: "module", module: d.id, base: r.base, path: segments.slice(prefix.length) };
    }
  }
  return null;
}

const moduleWith = (has: (d: ModuleDescriptor) => boolean | undefined): ModuleDescriptor | "absent" | null => {
  for (const d of registry.values()) if (has(d)) return moduleState(d) === "off" ? "absent" : d;
  return null;
};

/** The module that draws an extension-page id: its descriptor while it is on, "absent" while it is off
 *  (the router answers the address as an unknown one), null for an id no module has. */
export function moduleExtensionAt(extension: string): ModuleDescriptor | "absent" | null {
  return moduleWith((d) => d.extensionPages?.includes(extension));
}

/** The module that adds parts to a knowledge entry's page of this kind: its descriptor while it is on (or pending),
 *  "absent" while it is off, null for a kind no module names. */
export function moduleKBKindAt(kind: string): ModuleDescriptor | "absent" | null {
  return moduleWith((d) => d.kbKinds?.includes(kind));
}

/** The module that draws the page at these address segments on its own (`standalonePages`): its descriptor while it
 *  is on, "absent" while it is off (main.tsx drops the address' fragment, so a token meant for the page is not taken
 *  for a sign-in, and the app answers the address as an unknown one), null for an address no module has. Inside the
 *  app; before App, main.tsx asks src/modules/standalone.ts, which does the same with this browser's switch. */
export function standaloneAt(segments: readonly string[]): ModuleDescriptor | "absent" | null {
  const base = segments[0];
  return base ? moduleWith((d) => d.standalonePages?.includes(base)) : null;
}

/** Whether an enabled module draws the page at /<base> on its own: what the core's links to it ask before they show. */
export function standaloneOn(base: string, s?: Pick<State, "features" | "loaded">): boolean {
  return enabledModules(s).some((d) => d.standalonePages?.includes(base));
}

/** A module route's address in the app. */
export function modulePath(r: { base: string; path: readonly string[]; manager?: string }): string {
  return `/${[r.base, ...r.path].map(encodeURIComponent).join("/")}${r.manager ? `?manager=${encodeURIComponent(r.manager)}` : ""}`;
}

/** A module page's window title. */
export function moduleTitle(r: { module: string; base: string }): string | undefined {
  return registry.get(r.module)?.routes?.find((x) => x.base === r.base)?.title();
}

/** A module route's sidebar entry: its module's entry for that base. */
export function moduleNavItem(r: { module: string; base: string }): ModuleNavItem | undefined {
  return registry.get(r.module)?.navItems?.find((n) => n.path === `/${r.base}`);
}

/** The sidebar key a module route lights. */
export function moduleNavKey(r: { module: string; base: string }): string {
  return moduleNavItem(r)?.key ?? `module:${r.module}`;
}

/** The enabled modules' sidebar entries, those with a `shown` condition only while it holds. */
export function enabledNavItems(s?: Pick<State, "features" | "loaded">): ModuleNavItem[] {
  return enabledModules(s).flatMap((d) => d.navItems ?? []).filter((n) => !n.shown || n.shown.get());
}

/** Calls `l` when what is enabled may have changed: a registration, the switch, the hub's features. */
export function subscribeModules(l: () => void): () => void {
  listeners.add(l);
  const offSwitch = subscribeModuleSwitches(() => {
    lastEnabled = enabledKey();
    l();
  });
  const onChange = () => {
    if (enabledKey() !== lastEnabled) changed();
  };
  // the sidebar entries' own conditions (`shown`)
  const offShown = [...registry.values()].flatMap((d) => d.navItems ?? []).flatMap((n) => (n.shown ? [n.shown.subscribe(onChange)] : []));
  return () => {
    listeners.delete(l);
    offSwitch();
    offShown.forEach((off) => off());
  };
}

const shownKey = (d: ModuleDescriptor) => (d.navItems ?? []).map((n) => (n.shown && !n.shown.get() ? "-" : "+")).join("");
const enabledKey = () => [...registry.values()]
  .map((d) => `${d.id}:${moduleDisabledForManager(d) ? "unavailable" : moduleState(d)}${shownKey(d)}`)
  .join(",");
const snapshot = () => `${revision}|${enabledKey()}`;

/** Re-renders the caller when the enabled modules change; returns a key of their states. */
export function useModuleStates(): string {
  return useSyncExternalStore(subscribeModules, snapshot, snapshot);
}

const loads = new Map<string, Promise<ModuleCode>>();
/** Each module's code once it is in, for what draws it in place (the chat slots) rather than as a lazy page. */
const loaded = new Map<string, ModuleCode>();

/** Loads a module's strings and code once, or again after a failure. A compiled archive may also load on demand
 *  while the module is off. */
export function loadModule(id: string, manager?: string): Promise<ModuleCode> {
  const d = registry.get(id);
  if (!d) return Promise.reject(new Error(`no module "${id}"`));
  if (!modulePagesVisible(d, undefined, manager)) return Promise.reject(new Error(`module "${id}" is not enabled`));
  let p = loads.get(id);
  if (!p) {
    // strings first: a module's code may read them as it loads (module-scope t() calls)
    p = (d.locales ? addCatalogs(d.locales) : Promise.resolve())
      .then(() => {
        // The switch or hub flags may have changed while the catalog was in flight.
        if (!modulePagesVisible(d, undefined, manager)) throw new Error(`module "${id}" is not enabled`);
        // Validate on demand alongside the module download.
        return Promise.all([d.load(), import("./module-code")]);
      })
      .then(([code, { checkCode }]) => checkCode(d, code));
    p.then(
      (code) => {
        loaded.set(id, code);
        changed();
      },
      () => loads.delete(id),
    );
    loads.set(id, p);
  }
  return p;
}

/** A module's code if it is in already (loadModule resolved), for drawing in place. */
export function loadedModule(id: string): ModuleCode | undefined {
  return loaded.get(id);
}

/** The enabled modules that name a chat slot, each with what its code draws there once it is in. */
export function chatSlotFillers<S extends ChatSlot>(slot: S, s?: Pick<State, "features" | "loaded">): { id: string; Component: NonNullable<ChatSlotComponents[S]> | undefined }[] {
  return enabledModules(s)
    .filter((d) => d.chatSlots?.includes(slot))
    .map((d) => ({ id: d.id, Component: loaded.get(d.id)?.chat?.[slot] as NonNullable<ChatSlotComponents[S]> | undefined }));
}

/** The modules whose code is in and draws a shell slot (a shell slot never asks for a module's code), on or off: what a
 *  module keeps live outlives its switch (ShellSlot). */
export function shellSlotFillers<S extends ShellSlot>(slot: S): { id: string; Component: NonNullable<ShellSlotComponents[S]> }[] {
  return [...registry.values()]
    .filter((d) => d.shellSlots?.includes(slot))
    .flatMap((d) => {
      const Component = loaded.get(d.id)?.shell?.[slot] as NonNullable<ShellSlotComponents[S]> | undefined;
      return Component ? [{ id: d.id, Component }] : [];
    });
}

/** The enabled module that renders a card kind. */
export function cardRendererOf(kind: string, s?: Pick<State, "features" | "loaded">): ModuleDescriptor | undefined {
  return enabledModules(s).find((d) => d.cardRenderers?.includes(kind));
}

/** Tests only: forget every module and load. */
export function resetModulesForTest(): void {
  registry.clear();
  loads.clear();
  loaded.clear();
  changed();
}
