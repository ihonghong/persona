// The composer's one panel for + and @ (#5324, cindy's AtMentionPanel, at the owner's request). From the + it covers the
// box, a search box on top taking the keys; a typed @ opens it above the box, filtered by the text after the @, the keys
// staying in the box (ComposerPanelHandle). An empty query lists "Add" (files or images, Plan mode where the session has
// modes) and a few of each resource; a typed one every match in one list. The resources are Persona's (iOS
// PromptComposer.swift): files this chat's tools touched and the session's folder (a query with a slash browses that folder
// on the session's computer: `src/` lists src), the hub's workspaces in the Persona assistant, other sessions. Picking a
// folder keeps browsing, a file types `@path `, a workspace or a session becomes a context chip (Composer.tsx).
import { useEffect, useId, useImperativeHandle, useMemo, useRef, useState, type ReactNode, type Ref } from "react";
import { api, enc } from "../../lib/api";
import { stampedHeaders } from "../../lib/manager-choice";
import { PickerMenu, type PickerButton } from "./PickerMenu";
import { useSkillCatalog, type CatalogMemory, type SkillCatalogState } from "./useSkillCatalog";
import { SkillDetail, SkillRow } from "./SkillRow";
import { SkillCatalogStatus } from "./SkillCatalogStatus";
import type { FsListing } from "../../lib/files";
import { stateOf } from "../../lib/format";
import { rowKey } from "../../lib/child-sessions";
import { displayTitle } from "../../lib/mentions";
import { browseTarget, byPrefix, EMPTY_SESSION_LIMIT, foldSearch, nameMatches, otherSessions, pageSessions, rankMentionSessions, relPath, sessionDetail, sessionQuote } from "../../lib/mentions-panel";
import { machineWithHub } from "../../lib/mesh";
import { stateName } from "../../lib/state-labels";
import type { ContextRef } from "../../lib/links";
import type { RepositoryMentionRow } from "../../lib/mentions-repositories";
import type { ModelRoles } from "../../lib/model-profiles";
import { permissionModeLook } from "../../lib/header-mode";
import { modeTitle } from "../../lib/session-actions";
import type { Todo } from "../../lib/todos";
import type { Machine, Session } from "../../lib/types";
import type { Workspace } from "../../lib/workspace-board";
import { useStore } from "../../lib/store";
import { useCloseOnBack } from "../../lib/back-close";
import { hasFinePointer, NARROW, useMedia } from "../../lib/viewport";
import { useComposition } from "../../lib/ime";
import { Icon, type IconName } from "../../ui/icons";
import { StatusMark } from "../../ui/StatusMark";
import { t } from "../../i18n";
import { matchingSkills, type MentionSkill, type MentionSource } from "../../lib/skill-mentions";
import type { ComposerPlusMenuEntryID } from "./composer-actions-placements";
import { isMenuAction, planComposerBuckets, type ComposerEntry, type ComposerLayoutPlan } from "./composer-layout/resolve";

export type { SkillCatalogState };

export interface MentionDirectoryRequest {
  machineId: string;
  dir: string;
  cwd?: string;
  taskFiles: boolean;
  fileManager?: string;
}

export type MentionDirectoryLoader = (
  request: MentionDirectoryRequest,
  signal: AbortSignal,
) => Promise<FsListing | null>;

export interface MentionRowsOptions {
  /** Explicit session candidates; skips reading `useStore` when supplied via `ComposerPanel`. */
  sessions?: readonly Session[];
  /** Explicit todos for bound-agent ranking and finished-task detection. */
  todos?: readonly Todo[];
  /** Explicit machine list for machine-name filtering and secondary labels. */
  machines?: readonly Machine[];
  /** Static directory listings keyed by folder path; skips fetching for provided paths (and skips default `api` when `loadDirectory` is absent). */
  directoryListings?: Readonly<Record<string, FsListing | null>>;
  /** Custom directory listing loader replacing `GET /machines/:mid/fs`. */
  loadDirectory?: MentionDirectoryLoader;
}

export interface ComposerPanelProps {
  /** "plus": opened from the + with its own search box; "at": a typed @, filtered by `query`. */
  from: "plus" | "at";
  query?: string;
  source?: MentionSource;
  machineId?: string;
  /** The Add files row: files and images where the session has a computer, images only elsewhere; none when the box is off. */
  attach?: "files" | "images";
  /** The Plan mode check row, where the session has modes. */
  plan?: { on: boolean };
  onPick: (pick: PanelPick) => void;
  /** Esc, Backspace in an empty search, a click outside: `refocus` puts the caret back in the message box. */
  onClose: (refocus: boolean) => void;
  handle?: Ref<ComposerPanelHandle>;
  memory?: CatalogMemory;
  assistant?: AssistantMentions;
  /** Explicit mention rows; skips `useStore`, `/fs` reads, and default skill-catalog reads when supplied. */
  rows?: MentionRow[];
  /** Explicit loading state (used with controlled `rows`, or combined with internal loading). */
  loading?: boolean;
  /** Explicit session candidates; skips reading `useStore` when supplied. */
  sessions?: readonly Session[];
  /** Explicit todos for bound-agent ranking and finished-task detection. */
  todos?: readonly Todo[];
  /** Explicit machines for session machine-name filtering and labels in controlled mode. */
  sessionMachines?: readonly Machine[];
  /** Listbox element ID wired to the controlling input's `aria-controls`. */
  listId?: string;
  /** Called when the active option's DOM ID changes (for `aria-activedescendant` on the composer input). */
  onActiveOptionChange?: (optionId: string | undefined) => void;
  /** Called with a localized polite live-region summary when the `@` list count changes. */
  onStatusChange?: (announcement: string) => void;
  /** Static directory listings keyed by folder path; skips `/fs` reads when supplied. */
  directoryListings?: Readonly<Record<string, FsListing | null>>;
  /** Custom directory listing loader replacing `GET /machines/:mid/fs` when `rows` is omitted. */
  loadDirectory?: MentionDirectoryLoader;
  /** Explicit skill catalog and status; skips `useSkillCatalog` when supplied. */
  skillCatalog?: SkillCatalogState;
  /** Controlled search value for `from="plus"`. */
  search?: string;
  /** Called when the `from="plus"` search value changes. */
  onSearchChange?: (search: string) => void;
  /** Whether a narrow-screen Back gesture closes the `from="plus"` panel; defaults to true. */
  closeOnBack?: boolean;
  menuPlacements?: ComposerLayoutPlan;
  renderOverflowControl?: (entry: ComposerEntry) => ReactNode;
}

// The mention source shape lives in lib/skill-mentions so task editors can build one without the panel host.
export type { MentionSource };

type MentionContext = Pick<ContextRef, "kind" | "title" | "url" | "text" | "attrs">;

export type MentionRow =
  | { kind: "skill"; id: string; skill: MentionSkill }
  | { kind: "role"; id: string; handle: string; name: string; detail: string }
  | { kind: "file"; id: string; name: string; detail: string; insert: string; dir: boolean }
  | { kind: "workspace"; id: string; name: string; detail: string; workspace: Workspace; toContext: () => MentionContext }
  | { kind: "direction"; id: string; name: string; detail: string; toContext: () => MentionContext }
  | RepositoryMentionRow
  | { kind: "session"; id: string; name: string; detail: string; session: Session; lead?: boolean; toContext: () => MentionContext };

/** The panel's own rows: the box's file picker and the session's Plan mode. */
export type PanelAction = "attach" | "plan";
export type PanelPick = { kind: "action"; action: PanelAction } | { kind: "row"; row: MentionRow } | { kind: "browse"; insert: string };

export interface ComposerPanelHandle {
  /** A key pressed in the message box while the panel is open from a typed @ (↑ ↓ move, Enter / Tab pick): true when the
   *  panel took it, so the box does nothing else with it. */
  key: (key: string) => boolean;
}

type Entry = { kind: "action"; key: PanelAction; label: string; icon: IconName; hint?: string; checked?: boolean } | { kind: "row"; row: MentionRow };

const NO_SESSIONS: Record<string, Session[]> = {};
const NO_ROWS: Session[] = [];
const NO_TASK_ROWS: Record<string, Session> = {};
const NO_TODOS: Todo[] = [];
const NO_MACHINES: Machine[] = [];
const EMPTY_CATALOG: SkillCatalogState = {};
const MAX_ROWS = 40;
/** An empty query shows this many of each non-session resource (cindy's EMPTY_QUERY_CONTEXT_SECTION_LIMIT); typing finds the rest. */
const EMPTY_PER_GROUP = 3;

export interface AssistantMentions {
  rows: (query: string) => MentionRow[];
  browsingRows?: (query: string) => MentionRow[];
  machineName?: (machineId: string) => string;
  loading: boolean;
}

function makeMachineResolver(machines: readonly Machine[], override?: (id: string) => string): (id: string) => string {
  if (override) return override;
  if (!machines.length) return () => "";
  const list = machines as Machine[];
  return (id: string) => (list.some((m) => m.id === id) ? machineWithHub(id, list) : "");
}

function useMentionRowsCore(
  query: string,
  source: MentionSource | undefined,
  machineId: string | undefined,
  candidateSessions: readonly Session[],
  skills?: MentionSkill[],
  assistant?: AssistantMentions,
  options?: Pick<MentionRowsOptions, "directoryListings" | "loadDirectory" | "todos" | "machines"> & { from?: "at" | "plus" },
): { rows: MentionRow[]; loading: boolean; hiddenCount: number } {
  // Composer remounts this panel when the execution environment changes.
  const cache = useRef(new Map<string, FsListing | null>());
  const [, setTick] = useState(0);
  const requestSeq = useRef(0);
  const [loadingReq, setLoadingReq] = useState<{ key: string; seq: number } | null>(null);
  const files = useMemo(() => source?.files() ?? [], [source]);

  const directoryListings = options?.directoryListings;
  const loadDirectory = options?.loadDirectory;
  const loadDirRef = useRef(loadDirectory);
  useEffect(() => {
    loadDirRef.current = loadDirectory;
  }, [loadDirectory]);

  const cwd = source?.cwd;
  const target = source ? browseTarget(query, cwd) : null;
  const taskFiles = Boolean(source?.referenceFiles);
  const fileManager = taskFiles ? source?.fileManager : undefined;
  const dir = !source || !machineId || source.allowsFileQuery?.(query) === false ? null : target ? target.dir : cwd ?? null;
  const hasStaticListings = directoryListings !== undefined;
  const hasStaticDir = Boolean(dir && directoryListings && Object.prototype.hasOwnProperty.call(directoryListings, dir));
  const staticListing = hasStaticDir && dir ? directoryListings![dir] : undefined;
  const hasLoadDirectory = Boolean(loadDirectory);
  const cacheKey = dir
    ? JSON.stringify([hasLoadDirectory ? "custom" : "default", taskFiles ? fileManager ?? "" : "", machineId ?? "", taskFiles ? cwd ?? "" : "", dir])
    : null;
  const skipFetch = !dir || !machineId || !cacheKey || hasStaticDir || (hasStaticListings && !hasLoadDirectory) || cache.current.has(cacheKey);

  useEffect(() => {
    if (skipFetch || !dir || !machineId || !cacheKey) {
      requestSeq.current += 1;
      setLoadingReq(null);
      return;
    }
    let live = true;
    const seq = ++requestSeq.current;
    const ac = new AbortController();
    const timer = setTimeout(() => {
      if (!live || ac.signal.aborted || requestSeq.current !== seq) return;
      setLoadingReq({ key: cacheKey, seq });
      let request: Promise<FsListing | null>;
      try {
        request = loadDirRef.current
          ? Promise.resolve(loadDirRef.current({ machineId, dir, cwd, taskFiles, fileManager }, ac.signal))
          : api<FsListing>(
              `/machines/${enc(machineId)}/fs?path=${enc(dir)}&cwd=${enc(cwd ?? "")}${taskFiles ? "&task_input=1" : ""}`,
              { signal: ac.signal, headers: stampedHeaders(fileManager) },
            );
      } catch {
        request = Promise.resolve(null);
      }
      request
        .then((l) => {
          if (!live || ac.signal.aborted || requestSeq.current !== seq) return;
          cache.current.set(cacheKey, l ?? null);
        })
        .catch(() => {
          if (!live || ac.signal.aborted || requestSeq.current !== seq) return;
          cache.current.set(cacheKey, null); // not a folder / unreadable: no rows from it
        })
        .finally(() => {
          if (!live || ac.signal.aborted || requestSeq.current !== seq) return;
          setLoadingReq((cur) => (cur?.seq === seq ? null : cur));
          setTick((n) => n + 1);
        });
    }, 120);
    return () => {
      live = false;
      clearTimeout(timer);
      ac.abort();
      setLoadingReq((cur) => (cur?.seq === seq ? null : cur));
    };
  }, [skipFetch, cacheKey, dir, machineId, cwd, taskFiles, fileManager, hasLoadDirectory]);

  const listing = hasStaticDir ? staticListing : cacheKey ? cache.current.get(cacheKey) : undefined;
  const todos = options?.todos;
  const machines = options?.machines ?? NO_MACHINES;
  const panelFrom = options?.from ?? "at";
  const resolveMachineName = useMemo(
    () => makeMachineResolver(machines, assistant?.machineName),
    [machines, assistant?.machineName],
  );
  const { rows, hiddenCount } = useMemo<{ rows: MentionRow[]; hiddenCount: number }>(() => {
    if (!source) return { rows: [], hiddenCount: 0 };
    if (target) {
      const entries = (listing?.entries ?? []).filter((e) => nameMatches(e.name, target.filter));
      const ordered = [...byPrefix(entries.filter((e) => e.dir), (e) => e.name, target.filter), ...byPrefix(entries.filter((e) => !e.dir), (e) => e.name, target.filter)];
      const fileRows: MentionRow[] = ordered.slice(0, MAX_ROWS).map((e) => ({
        kind: "file",
        id: `fs:${target.typed}${e.name}`,
        name: e.dir ? `${e.name}/` : e.name,
        detail: target.typed,
        insert: `@${target.typed}${e.name}${e.dir ? "/" : " "}`,
        dir: e.dir,
      }));
      const repoRows = assistant?.browsingRows ? assistant.browsingRows(query) : [];
      const shown = [...fileRows, ...repoRows].slice(0, MAX_ROWS);
      return { rows: shown, hiddenCount: 0 };
    }
    const q = foldSearch(query);
    const out: MentionRow[] = [];
    const used = new Set<string>();
    for (const p of files) {
      const rel = relPath(p, cwd);
      if (q && !foldSearch(rel).includes(q)) continue;
      used.add(rel);
      const slash = rel.lastIndexOf("/");
      out.push({ kind: "file", id: `used:${p}`, name: rel.slice(slash + 1), detail: slash > 0 ? rel.slice(0, slash) : t("chat-composerpanel.used_files"), insert: `@${rel} `, dir: false });
    }
    const top = (listing?.entries ?? []).filter((e) => nameMatches(e.name, q) && !used.has(e.name));
    const orderedTop = [...byPrefix(top.filter((x) => x.dir), (x) => x.name, q), ...byPrefix(top.filter((x) => !x.dir), (x) => x.name, q)];
    for (const e of orderedTop.slice(0, 12)) {
      out.push({ kind: "file", id: `top:${e.name}`, name: e.dir ? `${e.name}/` : e.name, detail: e.dir ? t("chat-composerpanel.folder") : t("chat-composerpanel.session_dir"), insert: `@${e.name}${e.dir ? "/" : " "}`, dir: e.dir });
    }
    if (assistant) {
      out.push(...assistant.rows(query));
    }
    const sessionCap = panelFrom === "at" ? EMPTY_SESSION_LIMIT : EMPTY_PER_GROUP;
    let rankedTotal = 0;
    if (source.sessions !== false) {
      if (panelFrom === "at") {
        const rankedSessions = rankMentionSessions(candidateSessions, query, {
          except: source.self,
          todos,
          machineName: resolveMachineName,
        });
        rankedTotal = rankedSessions.total;
        const leadKeys = new Set(rankedSessions.lead.map((s) => rowKey(s.machine_id, s.session_id)));
        for (const s of rankedSessions.sessions) {
          out.push({
            kind: "session",
            id: `session:${s.machine_id}/${s.session_id}`,
            name: displayTitle(s),
            detail: sessionDetail(s, resolveMachineName),
            session: s,
            lead: leadKeys.has(rowKey(s.machine_id, s.session_id)) || undefined,
            toContext: () => ({ kind: "context", ...sessionQuote(s) }),
          });
        }
      } else {
        for (const s of otherSessions([...candidateSessions], source.self, query)) {
          out.push({
            kind: "session",
            id: `session:${s.machine_id}/${s.session_id}`,
            name: displayTitle(s),
            detail: sessionDetail(s),
            session: s,
            toContext: () => ({ kind: "context", ...sessionQuote(s) }),
          });
        }
      }
    }
    // A large skill inventory must not crowd the existing resource groups out of the empty panel.
    const matches: MentionRow[] = matchingSkills(skills ?? [], q).map(skill => ({ kind: "skill", id: `skill:${skill.id}`, skill }));
    const roleRows = out.filter((row) => row.kind === "role");
    const leadRows = panelFrom === "at" ? out.filter((row) => row.kind === "session" && row.lead) : [];
    const resources = out.filter((row) => row.kind !== "role" && !(panelFrom === "at" && row.kind === "session" && row.lead));
    const limited = q.trim() ? resources : firstOfEach(resources, sessionCap);
    const capped = [...leadRows, ...limited].slice(0, MAX_ROWS);
    const shownSessions = capped.filter((row) => row.kind === "session").length;
    return {
      rows: [...roleRows, ...matches, ...capped],
      hiddenCount: panelFrom === "at" ? Math.max(0, rankedTotal - shownSessions) : 0,
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [query, source, listing, candidateSessions, cwd, files, assistant, skills, todos, resolveMachineName, panelFrom]);

  const loading = Boolean(cacheKey && loadingReq?.key === cacheKey && !listing);
  return { rows, loading: Boolean(loading || assistant?.loading), hiddenCount };
}

/** The rows for what is typed; the folder listings come from the session's computer (`/fs`), read once per folder while
 *  the panel is open. */
export function useMentionRows(
  query: string,
  source: MentionSource | undefined,
  machineId: string | undefined,
  skills?: MentionSkill[],
  assistant?: AssistantMentions,
  options?: MentionRowsOptions,
): { rows: MentionRow[]; loading: boolean; hiddenCount: number } {
  const wantStore = options?.sessions === undefined && Boolean(source && source.sessions !== false);
  const sessions = useStore((s) => (wantStore ? s.sessions : NO_SESSIONS));
  // A paging hub keeps unopened Agents in the list's rows.
  const listed = useStore((s) => (wantStore ? s.sessionSummaries : NO_ROWS));
  const taskRows = useStore((s) => (wantStore ? s.taskRows : NO_TASK_ROWS)) ?? NO_TASK_ROWS;
  const storeTodos = useStore((s) => (wantStore && options?.todos === undefined ? s.todos : NO_TODOS)) ?? NO_TODOS;
  const storeMachines = useStore((s) => (wantStore && options?.machines === undefined ? s.machines : NO_MACHINES)) ?? NO_MACHINES;
  const candidateSessions = useMemo(
    () => (options?.sessions !== undefined ? options.sessions : wantStore ? pageSessions(sessions, listed, Object.values(taskRows)) : NO_ROWS),
    [options?.sessions, wantStore, sessions, listed, taskRows],
  );
  return useMentionRowsCore(query, source, machineId, candidateSessions, skills, assistant, {
    ...options,
    todos: options?.todos ?? storeTodos,
    machines: options?.machines ?? storeMachines,
  });
}

/** With an empty query, a few of each resource: files, workspaces, directions, repositories, and top-ranked sessions. */
function firstOfEach(rows: MentionRow[], sessionCap: number): MentionRow[] {
  const seen = new Map<string, number>();
  return rows.filter((r) => {
    const group = r.id.split(":", 1)[0];
    const cap = group === "session" ? sessionCap : EMPTY_PER_GROUP;
    const n = seen.get(group) ?? 0;
    seen.set(group, n + 1);
    return n < cap;
  });
}

export function ComposerPanel(props: ComposerPanelProps) {
  if (props.rows === undefined && props.source?.roles) {
    return <RoleMentionRows {...props} manager={props.source.roles === true ? undefined : props.source.roles} />;
  }
  return <ComposerPanelWithRoles {...props} />;
}

function RoleMentionRows({ manager, assistant: surrounding, ...props }: ComposerPanelProps & { manager?: string }) {
  const [result, setResult] = useState<{ manager?: string; data: ModelRoles | null }>();
  useEffect(() => {
    const request = new AbortController();
    void import("../../lib/model-profiles")
      .then((m) => m.modelRoles(manager, { signal: request.signal }))
      .then((data) => { if (!request.signal.aborted) setResult({ manager, data }); })
      .catch(() => { if (!request.signal.aborted) setResult({ manager, data: null }); });
    return () => request.abort();
  }, [manager]);
  const active = result?.manager === manager ? result : undefined;
  const assistant = useMemo<AssistantMentions>(() => ({
    ...surrounding,
    rows: (query) => {
      const key = foldSearch(query.trim());
      const roles: MentionRow[] = [];
      const purposeMatches: MentionRow[] = [];
      for (const [handle, role] of Object.entries(active?.data?.roles ?? {})) {
        const display = role.display_name?.replace(/^@/, "");
        const purpose = role.description?.trim();
        const identityMatches = !key || foldSearch(handle).includes(key) || (Boolean(display) && foldSearch(display!).includes(key));
        if (!identityMatches && !(Boolean(purpose) && foldSearch(purpose!).includes(key))) continue;
        const resolved = role.effective_resolved;
        (identityMatches ? roles : purposeMatches).push({
          kind: "role", id: `role:${handle}`, handle, name: `@${display || handle}`,
          detail: purpose || resolved?.model_name?.trim() || resolved?.model?.trim()
            || role.candidates?.[0]?.model?.trim() || role.model?.trim() || resolved?.provider_name?.trim() || "",
        });
      }
      return [...roles, ...purposeMatches, ...(surrounding?.rows(query) ?? [])];
    },
    loading: !active || Boolean(surrounding?.loading),
  }), [active, surrounding]);
  return <ComposerPanelWithRoles {...props} assistant={assistant} />;
}

function ComposerPanelWithRoles(props: ComposerPanelProps) {
  if (props.rows === undefined && props.skillCatalog === undefined && Boolean(props.source?.skills)) {
    return <DefaultSkillCatalogBridge {...props} />;
  }
  return (
    <ComposerPanelWithCatalog
      {...props}
      resolvedCatalog={props.skillCatalog ?? EMPTY_CATALOG}
      hasSkillStatus={props.skillCatalog !== undefined}
    />
  );
}

function DefaultSkillCatalogBridge(props: ComposerPanelProps) {
  const catalog = useSkillCatalog(props.source?.skills, props.machineId, props.source?.cwd, props.memory);
  return <ComposerPanelWithCatalog {...props} resolvedCatalog={catalog} hasSkillStatus />;
}

interface ComposerPanelWithCatalogProps extends ComposerPanelProps {
  resolvedCatalog: SkillCatalogState;
  hasSkillStatus: boolean;
}

function ComposerPanelWithCatalog(props: ComposerPanelWithCatalogProps) {
  const [innerSearch, setInnerSearch] = useState("");
  const currentSearch = props.search ?? innerSearch;
  const updateSearch = (next: string) => {
    if (props.search === undefined) setInnerSearch(next);
    props.onSearchChange?.(next);
  };
  const q = props.from === "plus" ? currentSearch : (props.query ?? "");
  const skillStatus = props.hasSkillStatus ? props.resolvedCatalog.status : undefined;

  if (props.rows !== undefined) {
    return (
      <ComposerPanelView
        {...props}
        q={q}
        currentSearch={currentSearch}
        updateSearch={updateSearch}
        resolvedRows={props.rows}
        resolvedLoading={Boolean(props.loading)}
        hiddenCount={0}
        skillStatus={skillStatus}
      />
    );
  }
  if (props.sessions !== undefined || !props.source || props.source.sessions === false) {
    return (
      <ControlledMentionRowsBridge
        {...props}
        q={q}
        currentSearch={currentSearch}
        updateSearch={updateSearch}
        candidateSessions={props.sessions ?? NO_ROWS}
        candidateTodos={props.todos ?? NO_TODOS}
        candidateMachines={props.sessionMachines ?? NO_MACHINES}
        skillStatus={skillStatus}
      />
    );
  }
  return (
    <StoreMentionRowsBridge
      {...props}
      q={q}
      currentSearch={currentSearch}
      updateSearch={updateSearch}
      skillStatus={skillStatus}
    />
  );
}

interface MentionRowsBridgeProps extends ComposerPanelWithCatalogProps {
  q: string;
  currentSearch: string;
  updateSearch: (next: string) => void;
  skillStatus: SkillCatalogState["status"];
}

function StoreMentionRowsBridge(props: MentionRowsBridgeProps) {
  const sessions = useStore((s) => s.sessions);
  const listed = useStore((s) => s.sessionSummaries);
  const taskRows = useStore((s) => s.taskRows) ?? NO_TASK_ROWS;
  const storeTodos = useStore((s) => s.todos) ?? NO_TODOS;
  const storeMachines = useStore((s) => s.machines) ?? NO_MACHINES;
  const candidateSessions = useMemo(
    () => pageSessions(sessions, listed, props.from === "at" ? Object.values(taskRows) : NO_ROWS),
    [sessions, listed, taskRows, props.from],
  );
  return (
    <ControlledMentionRowsBridge
      {...props}
      candidateSessions={candidateSessions}
      candidateTodos={props.todos ?? storeTodos}
      candidateMachines={props.sessionMachines ?? storeMachines}
    />
  );
}

function ControlledMentionRowsBridge({
  candidateSessions,
  candidateTodos,
  candidateMachines,
  ...props
}: MentionRowsBridgeProps & {
  candidateSessions: readonly Session[];
  candidateTodos: readonly Todo[];
  candidateMachines: readonly Machine[];
}) {
  const { rows, loading, hiddenCount } = useMentionRowsCore(
    props.q,
    props.source,
    props.machineId,
    candidateSessions,
    props.resolvedCatalog.catalog?.skills,
    props.assistant,
    {
      directoryListings: props.directoryListings,
      loadDirectory: props.loadDirectory,
      todos: candidateTodos,
      machines: candidateMachines,
      from: props.from,
    },
  );
  return (
    <ComposerPanelView
      {...props}
      resolvedRows={rows}
      resolvedLoading={Boolean(loading || props.loading)}
      hiddenCount={hiddenCount}
    />
  );
}

interface ComposerPanelViewProps extends MentionRowsBridgeProps {
  resolvedRows: MentionRow[];
  resolvedLoading: boolean;
  hiddenCount: number;
}

const nativeMenu = planComposerBuckets([], "standalone", false);

function rowPlacement(kind: MentionRow["kind"]): ComposerPlusMenuEntryID | undefined {
  if (kind === "file") return "core/composer.reference-file";
  if (kind === "session") return "core/composer.reference-session";
  if (kind === "skill") return "core/composer.reference-skill";
}

function panelActions(layout: ComposerLayoutPlan, attach: ComposerPanelProps["attach"], plan: ComposerPanelProps["plan"]) {
  const actions: Extract<Entry, { kind: "action" }>[] = [];
  for (const id of layout.plusMenuOrder) {
    if (layout.visibility[id] !== "more") continue;
    if (id === "core/composer.attach-local" && attach) {
      actions.push({ kind: "action", key: "attach", label: t(attach === "files" ? "chat-composerpanel.add_files" : "chat-composerpanel.add_images"), icon: "clip", hint: attach === "files" ? t("chat-composerpanel.add_files_hint") : undefined });
    } else if (id === "core/composer.attach-plan" && plan) {
      actions.push({ kind: "action", key: "plan", label: modeTitle("plan"), icon: permissionModeLook("plan").icon, checked: plan.on });
    }
  }
  return actions;
}

function ComposerPanelView({
  from,
  source,
  attach,
  plan,
  onPick,
  onClose,
  handle,
  listId,
  onActiveOptionChange,
  onStatusChange,
  closeOnBack = true,
  menuPlacements,
  renderOverflowControl,
  hasSkillStatus,
  q,
  currentSearch,
  updateSearch,
  resolvedRows: rows,
  resolvedLoading: loading,
  hiddenCount,
  skillStatus,
}: ComposerPanelViewProps) {
  const plusPlacements = from === "plus" ? menuPlacements ?? nativeMenu : undefined;
  const overflowControls = renderOverflowControl && plusPlacements?.overflow
    .filter(({ id }) => !isMenuAction(id))
    .map(renderOverflowControl).filter(Boolean);
  const searchLabel = t(source?.directions ? "chat-composerpanel.search_assistant" : source?.skills || hasSkillStatus ? "chat-composerpanel.search_skills" : "chat-composerpanel.search");
  const browsing = Boolean(source && browseTarget(q, source.cwd));
  const empty = !q.trim();
  const rolesFirst = from === "at" && empty && rows.some((row) => row.kind === "role");

  const entries = useMemo<Entry[]>(() => {
    const layout = plusPlacements ?? nativeMenu;
    const actions = panelActions(layout, attach, plan);

    // The + menu accepts only registered categories. Keep individual matches and the typed @ picker in source order.
    const orderedRows = plusPlacements ? rows.filter(({ kind }) => {
      const id = rowPlacement(kind);
      if (!id) return layout.resourceKinds.has(kind);
      return layout.visibility[id] === "more" || layout.visibility[id] === "pinned";
    }) : rows;
    if (plusPlacements?.live && empty) {
      // The shipped Assistant groups precede the movable groups. Stable sorting preserves order within each group.
      const rank = (row: MentionRow) => {
        const id = rowPlacement(row.kind);
        return id ? layout.plusMenuOrder.indexOf(id) : -1;
      };
      orderedRows.sort((a, b) => rank(a) - rank(b));
    }
    const resources: Extract<Entry, { kind: "row" }>[] = orderedRows.map((row) => ({ kind: "row", row }));
    if (browsing) return resources;
    if (from === "at" && empty) {
      // Match iOS #29922: open Agents bound to this conversation lead ahead of roles, actions, skills, files and other groups.
      const leadSessions = resources.filter(({ row }) => row.kind === "session" && row.lead);
      const roles = resources.filter(({ row }) => row.kind === "role");
      const rest = resources.filter(({ row }) => !(row.kind === "session" && row.lead) && row.kind !== "role");
      return [...leadSessions, ...roles, ...actions, ...rest];
    }
    if (empty) return [...actions, ...resources];
    // a typed query is a resource first: an Add row comes after them, and only when a word of it starts with the query,
    // so `@a` + Enter picks api.ts rather than opening the file picker
    const lq = foldSearch(q.trim());
    const starts = (label: string) => {
      const l = foldSearch(label);
      return l.startsWith(lq) || l.split(/[\s…]+/).some((w) => w.startsWith(lq));
    };
    const matchedActions = actions.filter((a) => starts(a.label));
    if (from === "at") {
      // Match iOS #29922: matching open Agents bound to this conversation still lead on typed queries.
      const leadSessions = resources.filter(({ row }) => row.kind === "session" && row.lead);
      const rest = resources.filter(({ row }) => !(row.kind === "session" && row.lead));
      return [...leadSessions, ...rest, ...matchedActions];
    }
    return [...resources, ...matchedActions];
  }, [attach, plan, rows, empty, browsing, q, from, plusPlacements]);

  const statusText = useMemo(() => {
    if (from !== "at") return "";
    if (hiddenCount > 0) return t("chat-composerpanel.announce_shown_more", { shown: entries.length, more: hiddenCount });
    if (entries.length > 0) return t("chat-composerpanel.announce_shown", { shown: entries.length });
    if (loading || skillStatus === "loading") return "";
    return t(browsing ? "chat-composerpanel.no_match_in_folder" : "chat-composerpanel.no_match");
  }, [from, entries.length, hiddenCount, loading, skillStatus, browsing]);
  const reportStatus = useRef(onStatusChange);
  reportStatus.current = onStatusChange;
  useEffect(() => {
    if (from === "at") reportStatus.current?.(statusText);
  }, [from, statusText]);

  const fallbackListId = useId();
  const resolvedListId = listId ?? fallbackListId;

  const itemKey = (e: Entry) => e.kind === "action" ? e.key : e.row.id;
  const [selection, setSelection] = useState<{ query: string; id: string }>();
  const current = Math.max(0, selection?.query === q ? entries.findIndex(e => itemKey(e) === selection.id) : 0);
  const setActive = (index: number) => setSelection({ query: q, id: itemKey(entries[index]) });
  const selected = entries[current];
  const skill = selected?.kind === "row" && selected.row.kind === "skill" ? selected.row.skill : undefined;

  const browse = (insert: string) => {
    if (from === "plus") updateSearch(insert.slice(1));
    else onPick({ kind: "browse", insert });
  };
  const choose = (e: Entry) => {
    if (e.kind === "action") return onPick({ kind: "action", action: e.key });
    // Scheduled file inputs accept regular files within the execution folder.
    if (source?.referenceFiles && e.row.kind === "file" && e.row.dir) return browse(e.row.insert);
    onPick({ kind: "row", row: e.row });
  };
  const key = (k: string): boolean => {
    if (!entries.length) return false;
    if (k === "ArrowDown" || k === "ArrowUp") {
      setActive((current + (k === "ArrowDown" ? 1 : entries.length - 1)) % entries.length);
      return true;
    }
    if (k === "Enter" || k === "Tab") {
      choose(entries[current]);
      return true;
    }
    const folder = selected?.kind === "row" && selected.row.kind === "file" && selected.row.dir ? selected.row : null;
    if (k === "ArrowRight" && folder) {
      browse(folder.insert);
      return true;
    }
    return false;
  };
  useImperativeHandle(handle, () => ({ key }));

  // A press outside closes the panel in both + and @ modes (capture phase so stopping propagation on an outer container
  // cannot keep the popover stuck open; pointerdown covers touch taps as well as mouse clicks).
  const root = useRef<HTMLDivElement>(null);
  useEffect(() => {
    const down = (e: Event) => {
      const target = e.target as Element | null;
      if (root.current?.contains(target)) return;
      if (from === "plus") {
        if (target?.closest?.('[data-composer-plus],[data-ui-placement^="core/composer.reference-"],[role="dialog"],[role="menu"]')) return;
      } else if (target?.closest?.("[data-composer-input]")) {
        return;
      }
      onClose(false);
    };
    document.addEventListener("pointerdown", down, true);
    return () => document.removeEventListener("pointerdown", down, true);
  }, [from, onClose]);
  // on a narrow screen Back closes it too, staying in the chat
  const narrow = useMedia(NARROW);
  useCloseOnBack(from === "plus" && closeOnBack, () => onClose(false), narrow);

  // the search box takes the keys at once; not on a touch screen alone, where the focus would raise the keyboard over the rows
  const searchBox = useRef<HTMLInputElement>(null);
  const ime = useComposition();
  useEffect(() => {
    if (from === "plus" && hasFinePointer()) searchBox.current?.focus({ preventScroll: true });
  }, [from]);

  const group = (e: Entry) => {
    if (e.kind === "action") return t("chat-composerpanel.add");
    if (e.row.kind === "session" && e.row.lead) return t("chat-composerpanel.this_chat");
    return t(({ skill: "chat-composerpanel.skills", role: "chat-composerpanel.roles", file: "chat-composerpanel.files",
      session: "chat-composerpanel.sessions", workspace: "chat-composerpanel.workspaces",
      direction: "chat-composerpanel.directions",
      repository: "chat-composerpanel.repositories" } as const)[e.row.kind]);
  };
  const row = (e: Entry, common: PickerButton) => {
    if (e.kind === "action") {
      return (
        // renders the composer's attachment and plan picker actions
        <button key={`action:${e.key}`} {...common} data-panel-action={e.key} aria-checked={e.checked === undefined ? undefined : e.checked} title={e.hint} className="relative flex h-9 w-full items-center gap-2 rounded-control px-2.5 text-left text-sm text-ink [@media(pointer:coarse)]:h-11">
          <Icon name={e.icon} size={14} stroke={2} className="shrink-0" />
          <span className="min-w-0 flex-1 truncate">{e.label}</span>
          {e.checked && <Icon name="check" size={13} stroke={2.5} className="shrink-0 text-ink" />}
        </button>
      );
    }
    const r = e.row;
    if (r.kind === "skill") return <SkillRow skill={r.skill} common={common} />;
    if (r.kind === "role") {
      const handle = `@${r.handle}`;
      return (
        // picks a role within the composer picker
        <button {...common} title={[r.name, handle !== r.name && handle, r.detail].filter(Boolean).join(" · ")}
          className="relative flex h-11 w-full items-center gap-2 rounded-control px-2.5 text-left">
          <Icon name="sparkles" size={16} className="shrink-0 text-accent-ink" />
          <span className="flex min-w-0 flex-1 flex-col gap-0.5">
            <span className="truncate text-sm leading-tight font-medium text-ink">{r.name}</span>
            {r.detail && <span className="truncate text-xs leading-tight text-ink-2">{r.detail}</span>}
          </span>
          {handle !== r.name && <span className="max-w-1/3 shrink-0 truncate text-meta text-ink-3">{handle}</span>}
        </button>
      );
    }
    const folder = r.kind === "file" && r.dir;
    if (from !== "at") {
      return (
        // picks a resource within the composer picker
        <button key={r.id} {...common} title={r.detail ? `${r.name} · ${r.detail}` : r.name} className="relative flex h-9 w-full items-center gap-2 rounded-control px-2.5 text-left text-sm text-ink [@media(pointer:coarse)]:h-11"
          aria-keyshortcuts={folder ? "ArrowRight" : undefined}
          onClick={(event) => {
            if (folder && (event.target as Element).closest("[data-browse-folder]")) browse(r.insert);
            else common.onClick?.(event);
          }}>
          <Icon name={r.kind === "session" || r.kind === "direction" ? "chat" : r.kind === "repository" ? "git" : r.kind === "workspace" || r.dir ? "folder" : "file"} size={16} className="shrink-0 text-ink-3" />
          <span className="min-w-0 flex-1 truncate">{r.name}</span>
          {r.detail && <span className="ml-auto max-w-[min(240px,50%)] shrink-0 truncate pl-2 text-xs text-ink-3">{r.detail}</span>}
          {folder && <span data-browse-folder title={t("chat-composerpanel.browse_folder")} aria-hidden className="-mr-2 flex h-full w-11 shrink-0 items-center justify-center rounded-control text-ink-3 hover:bg-hover-2"><Icon name="chevronRight" size={14} /></span>}
        </button>
      );
    }
    const sessionPhase = r.kind === "session" ? stateOf(r.session) : undefined;
    const activeStatus = sessionPhase === "needs_you" || sessionPhase === "working" ? sessionPhase : undefined;
    const optionAriaLabel = r.kind === "session"
      ? [r.name, activeStatus ? stateName(activeStatus) : undefined, r.detail].filter(Boolean).join(", ")
      : r.detail ? `${r.name}, ${r.detail}` : undefined;
    return (
      // picks a resource within the composer picker
      <button key={r.id} {...common} aria-label={optionAriaLabel} title={r.detail ? `${r.name} · ${r.detail}` : r.name} className="relative flex h-9 w-full items-center gap-2 rounded-control px-2.5 text-left text-sm text-ink [@media(pointer:coarse)]:h-11"
        aria-keyshortcuts={folder ? "ArrowRight" : undefined}
        onClick={(event) => {
          if (folder && (event.target as Element).closest("[data-browse-folder]")) browse(r.insert);
          else common.onClick?.(event);
        }}>
        {activeStatus ? (
          <span className="flex size-4 shrink-0 items-center justify-center">
            <StatusMark state={activeStatus} size="sm" label={false} />
          </span>
        ) : (
          <Icon name={r.kind === "session" || r.kind === "direction" ? "chat" : r.kind === "repository" ? "git" : r.kind === "workspace" || r.dir ? "folder" : "file"} size={16} className="shrink-0 text-ink-3" />
        )}
        <span className="flex min-w-0 flex-1 items-center gap-2 [@media(pointer:coarse)]:flex-col [@media(pointer:coarse)]:items-stretch [@media(pointer:coarse)]:gap-0.5">
          <span data-picker-title className="min-w-0 flex-1 truncate [@media(pointer:coarse)]:flex-none [@media(pointer:coarse)]:leading-tight">{r.name}</span>
          {r.detail && <span className="ml-auto max-w-[min(240px,40%)] shrink-0 truncate text-xs text-ink-3 [@media(pointer:coarse)]:ml-0 [@media(pointer:coarse)]:max-w-none [@media(pointer:coarse)]:leading-tight">{r.detail}</span>}
        </span>
        {folder && <span data-browse-folder title={t("chat-composerpanel.browse_folder")} aria-hidden className="-mr-2 flex h-full w-11 shrink-0 items-center justify-center rounded-control text-ink-3 hover:bg-hover-2"><Icon name="chevronRight" size={14} /></span>}
      </button>
    );
  };

  return (
    <PickerMenu root={root} mode={from} label={t("chat-composerpanel.label")}
      listId={resolvedListId} onActiveOptionChange={onActiveOptionChange}
      items={entries} current={current} itemKey={itemKey} group={group} onHover={setActive} onPick={choose}
      renderRow={row} title={skill?.name} detail={skill && <SkillDetail skill={skill} />}
      hasDetails={rows.some(row => row.kind === "skill")}
      onKeyDown={from === "at" ? (e) => {
        if (e.key === "Escape") {
          e.preventDefault();
          e.stopPropagation();
          onClose(true);
        }
      } : undefined}
      onBlur={(e) => {
        const related = e.relatedTarget as Element | null;
        if (from === "plus") {
          if (!root.current?.contains(related) && !related?.closest?.('[role="dialog"],[role="menu"]')) onClose(false);
        } else if (!root.current?.contains(related) && !related?.closest?.("[data-composer-input]")) {
          onClose(false);
        }
      }}
      header={from === "plus" && (
        <div className="relative shrink-0 px-1 pb-1.5">
          <Icon name="search" size={12} stroke={2} className="pointer-events-none absolute top-1/2 left-3.5 -translate-y-1/2 text-ink-3" />
          <input
            ref={searchBox}
            type="text"
            value={currentSearch}
            data-composer-panel-search
            aria-label={searchLabel}
            placeholder={searchLabel}
            onChange={(e) => updateSearch(e.target.value)}
            {...ime.handlers}
            onBlur={ime.onBlur}
            onKeyDown={(e) => {
              if (ime.busy(e.nativeEvent)) {
                // the IME's own Escape (cancelling a candidate) must not reach ChatView's interrupt on the window
                if (e.key === "Escape") e.stopPropagation();
                return;
              }
              if (e.key === "Escape" || (e.key === "Backspace" && !currentSearch)) {
                // closing the panel only: kept from ChatView's interrupt on the window
                e.preventDefault();
                e.stopPropagation();
                onClose(true);
                return;
              }
              if (e.key !== "Tab" && key(e.key)) e.preventDefault();
            }}
            className="h-8 w-full truncate rounded-full border border-line bg-transparent pr-2 pl-7 text-[13px] text-ink outline-none placeholder:text-ink-3 focus:border-line-strong [@media(pointer:coarse)]:text-[16px]"
          />
        </div>
      )}
      empty={!entries.length && !(from === "plus" && empty && overflowControls?.length) && !(from === "at" && empty && hiddenCount > 0) && skillStatus !== "loading" && (
        <div className="flex h-9 items-center justify-center text-meta text-ink-3">
          {loading ? t("chat-composerpanel.reading_folder") :
            browsing ? t("chat-composerpanel.no_match_in_folder") : t("chat-composerpanel.no_match")}
        </div>
      )}
      footer={<>
        {from === "plus" && Boolean(overflowControls?.length) && (
          <div data-composer-overflow className="mt-1 flex min-h-0 flex-wrap items-center gap-x-3 gap-y-1 overflow-y-auto border-t border-line px-2 py-1.5 empty:hidden">
            {overflowControls}
          </div>
        )}
        <SkillCatalogStatus status={skillStatus} />
        {from === "at" && hiddenCount > 0 ? (
          <div data-picker-more-hint className="mt-1 shrink-0 truncate border-t border-line px-2.5 pt-1.5 pb-1 text-xs text-ink-3">
            {t(empty ? "chat-composerpanel.more_type_to_filter" : "chat-composerpanel.more_keep_typing", { count: hiddenCount })}
          </div>
        ) : from === "at" && empty && !rolesFirst && entries.length > 0 ? (
          <div className="mt-1 shrink-0 truncate border-t border-line px-2.5 pt-1.5 pb-1 text-xs text-ink-3">{searchLabel}</div>
        ) : null}
      </>} />
  );
}
