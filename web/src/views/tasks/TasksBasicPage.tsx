// Always-on minimalist flat Core Tasks page (#19908, P2-9).
// Fetches only `/api/v1/tasks` (never `board`) and renders a clean flat list alongside
// an independent `(manager, id)` cold-read `TaskDetailView`.

import { Suspense, lazy, useCallback, useEffect, useId, useMemo, useRef, useState, useSyncExternalStore, type CSSProperties } from "react";
import { useTasksSlotSurface } from "../../core/tasks-slot-surface";
import { formatDate, t } from "../../i18n";
import { credentialOwner, errorText, subscribeCredentialOwner } from "../../lib/api";
import { ago } from "../../lib/format";
import { defaultManager, useChosenManager, useShownManager } from "../../lib/manager-choice";
import { multiManager, useRoster } from "../../lib/managers";
import { navigate } from "../../lib/router";
import { composing } from "../../lib/send-history";
import { useStore } from "../../lib/store";
import { usePublicUIPlacements } from "../../lib/ui-placements-client";
import { ONE_PANE, useMedia } from "../../lib/viewport";
import { Button, cx, IconButton, Loading, PageLoading, Spinner, toast } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { SearchField } from "../../ui/SearchField";
import { onSegmentKey, SegmentedTrack } from "../../ui/Segmented";
import { TreePaneSplitter } from "../../ui/TreePaneSplitter";
import {
  createTask,
  filterTaskSummaries,
  getCachedTaskCounts,
  getCachedTaskDetail,
  getCachedTaskList,
  invalidateCachedTaskLists,
  isTaskManagerOfflineError,
  isTaskSearchUnavailableError,
  isTasksContractsUnavailableError,
  isTerminalTaskPhase,
  listTasks,
  parseCoreTaskPhase,
  resolveTargetTasksCapability,
  setCachedTaskList,
  shouldContinueTaskPaging,
  subscribeTaskCache,
  taskCompositeKey,
  taskListApiFilter,
  taskStatusLabel,
  tasksSearchOnHub,
  taskPhaseTone,
  taskWaitWords,
  type TaskListFilter,
  type TaskCreateRetry,
  type TaskSummary,
} from "../../features/tasks";
import { TaskDetailView } from "./TaskDetailView";
import { TasksRailToggle } from "./TasksRailToggle";
import { useTasksRailCollapsed, useTasksSplitWidth } from "./tasks-split-layout";
import { clearShownTaskAgents, useTaskPaneLayout } from "./tasks-session-layout";
import { taskRowHover, TaskRowHoverHost } from "./TaskRowHover";
import { TasksViewSwitcher, type TasksViewMode } from "./TasksViewSwitcher";
import { projectTasksBoardToolbar, TASKS_BOARD_FIND } from "./tasks-board-toolbar-placements";
import "./tasks-core.css";

export interface TasksBasicPageProps {
  selectedId?: string;
  manager?: string;
  onToggleSidebar?: () => void;
}

const RolePipelineMiniRail = lazy(() => import("../assistant/RolePipelineMiniRail"));

const LIST_PAGE_LIMIT = 50;
// Cap consecutive cursor pages that yield zero new matching rows so rolling-upgrade
// Hub filtering or misbehaving cursors cannot loop forever.
const MAX_EMPTY_AUTO_PAGES = 8;
const TASKS_VIEW_KEY = "persona.tasks.view";

function readTasksViewPref(): TasksViewMode {
  try {
    return localStorage.getItem(TASKS_VIEW_KEY) === "basic" ? "basic" : "workspace";
  } catch {
    return "workspace";
  }
}

function writeTasksViewPref(mode: TasksViewMode): void {
  try {
    if (mode === "workspace") localStorage.removeItem(TASKS_VIEW_KEY);
    else localStorage.setItem(TASKS_VIEW_KEY, mode);
  } catch {
    // ignore storage failures in private browsing
  }
}

function waitSummary(task: TaskSummary): string {
  return taskWaitWords(task.wait);
}

export function TasksBasicPage({ selectedId, manager: routeManager, onToggleSidebar }: TasksBasicPageProps) {
  const { TasksPageSlot, useHasTasksSlot, useTasksSlot } = useTasksSlotSurface();
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const rolesOn = useStore((s) => s.assistant?.collaboration_roles === true);
  const roster = useRoster();
  const chosenManager = useChosenManager();
  const shownManager = useShownManager();
  const narrow = useMedia(ONE_PANE);
  const publicPlacements = usePublicUIPlacements();
  const boardPlacement = useMemo(
    () => projectTasksBoardToolbar(publicPlacements, narrow ? "compact" : "regular"),
    [publicPlacements, narrow],
  );
  const isMultiManager = multiManager(roster);

  // In a multi-manager hub, omitting the target would read an aggregate even on the default assistant's page.
  const listManager = (!selectedId && routeManager?.trim()) || (isMultiManager ? shownManager : (chosenManager ?? undefined));
  const detailCapability = resolveTargetTasksCapability({ roster, linkManager: routeManager, selectedManager: listManager });
  const detailManager = detailCapability.manager ?? defaultManager();

  const [filter, setFilter] = useState<TaskListFilter>("active");
  const apiFilter = taskListApiFilter(filter);

  // The search (#25604): the managers search every task's title and notes where the roster says they can, once typing
  // pauses; otherwise (an older hub, or one that refused it) the page searches the titles of the rows it has loaded.
  const [query, setQuery] = useState("");
  useEffect(() => {
    if (!boardPlacement.showBoardFind && query) {
      setQuery("");
    }
  }, [boardPlacement.showBoardFind, query]);
  const words = query.trim();
  const searchOnHub = useMemo(() => tasksSearchOnHub({ roster, targetManager: listManager }), [roster, listManager]);
  const [searchRefused, setSearchRefused] = useState(false);
  const [hubWords, setHubWords] = useState("");
  useEffect(() => {
    if (!words) setSearchRefused(false);
    if (!words || !searchOnHub || searchRefused) {
      setHubWords("");
      return;
    }
    const timer = window.setTimeout(() => setHubWords(words), 300);
    return () => window.clearTimeout(timer);
  }, [words, searchOnHub, searchRefused]);
  const search = hubWords || undefined;
  /** The words the page itself filters loaded rows by: typed, and not (yet) searched on the managers. */
  const localWords = hubWords ? "" : words;
  /** The page searches only what it has loaded, and says so. */
  const searchLoadedOnly = Boolean(words) && (!searchOnHub || searchRefused);

  // Subscribe to cache updates so detail edits / deletes reflect immediately in list rows.
  const cacheVersion = useSyncExternalStore(
    subscribeTaskCache,
    () => {
      const entry = getCachedTaskList(listManager, filter, search);
      return `${listManager ?? ""}:${filter}:${search ?? ""}:${entry?.fetchedAt ?? 0}:${entry?.tasks.length ?? 0}:${entry?.nextCursor ?? ""}:${entry?.revision ?? ""}`;
    },
    () => "::0:0::",
  );
  void cacheVersion;

  const cachedList = getCachedTaskList(listManager, filter, search);
  const requestScope = `${owner}\u0000${listManager ?? ""}\u0000${filter}\u0000${search ?? ""}`;
  const [settledScope, setSettledScope] = useState<string>("");
  const [loading, setLoading] = useState(!cachedList);
  const [loadingMore, setLoadingMore] = useState(false);
  const [scopedListError, setScopedListError] = useState<{ scope: string; error: unknown } | null>(null);
  const [loadMoreError, setLoadMoreError] = useState<unknown>(null);
  const [emptyAutoPages, setEmptyAutoPages] = useState(0);
  const [continueEmptyPaging, setContinueEmptyPaging] = useState(false);
  const [refreshTick, setRefreshTick] = useState(0);
  const listError = scopedListError?.scope === requestScope ? scopedListError.error : null;
  const kernelUnavailable = isTasksContractsUnavailableError(listError);
  const managerOffline = isTaskManagerOfflineError(listError);
  const isInitialLoading = !cachedList && !listError && (loading || settledScope !== requestScope);

  const [quickTitle, setQuickTitle] = useState("");
  const [quickCreating, setQuickCreating] = useState(false);
  const [composerOpen, setComposerOpen] = useState(false);
  const [newTitle, setNewTitle] = useState("");
  const [newNotes, setNewNotes] = useState("");
  const [creating, setCreating] = useState(false);
  const [viewMode, setViewMode] = useState<TasksViewMode>(readTasksViewPref);
  const quickInputRef = useRef<HTMLInputElement>(null);
  const quickCreateRetry = useRef<TaskCreateRetry>({});
  const fullCreateRetry = useRef<TaskCreateRetry>({});
  const titleInputRef = useRef<HTMLInputElement>(null);
  const bodyRef = useRef<HTMLDivElement>(null);
  const detailHostRef = useRef<HTMLDivElement>(null);
  const scrollRef = useRef<HTMLDivElement>(null);
  const sentinelRef = useRef<HTMLDivElement>(null);
  const loadingMoreRef = useRef(false);
  const loadMoreAbortRef = useRef<AbortController | null>(null);
  const listPaneId = useId();

  const hasWorkspaceSlot = useHasTasksSlot("tasks.page");
  const workspaceActive = hasWorkspaceSlot && viewMode === "workspace" && !kernelUnavailable;
  const { fillers: activeWorkspaceFillers, pending: workspacePending } = useTasksSlot("tasks.page", workspaceActive);
  const showBasic = !workspacePending && activeWorkspaceFillers.length === 0;
  const rail = useTasksRailCollapsed({ narrow });
  const isRailCollapsed = rail.collapsed;
  const splitPane = useTasksSplitWidth({
    containerRef: bodyRef,
    observeKey: !narrow && showBasic && !isRailCollapsed,
  });

  // the detail and the session pane right of the tree (#30043), from the room the detail's host has
  const panes = useTaskPaneLayout(detailHostRef, narrow, `${Boolean(selectedId)}:${narrow}`);
  // an Agent picked with Show here is kept while the Tasks page is open
  useEffect(() => clearShownTaskAgents, []);

  const chooseViewMode = useCallback((next: TasksViewMode) => {
    setViewMode(next);
    writeTasksViewPref(next);
  }, []);

  const toggleComposer = useCallback(() => {
    setComposerOpen((open) => !open);
    requestAnimationFrame(() => titleInputRef.current?.focus());
  }, []);

  const refreshList = useCallback(() => {
    invalidateCachedTaskLists(listManager, filter);
    setLoadMoreError(null);
    setRefreshTick((n) => n + 1);
  }, [listManager, filter]);

  useEffect(() => {
    loadMoreAbortRef.current?.abort();
    loadMoreAbortRef.current = null;
    loadingMoreRef.current = false;
    setLoadingMore(false);
    setLoadMoreError(null);
    setEmptyAutoPages(0);
    setContinueEmptyPaging(false);

    const ac = new AbortController();
    const prev = getCachedTaskList(listManager, filter, search);
    setLoading(!prev);
    setScopedListError(null);

    const load = async () => {
      try {
        const res = await listTasks({
          manager: listManager,
          filter: apiFilter,
          limit: LIST_PAGE_LIMIT,
          search,
          etag: prev?.etag,
          signal: ac.signal,
          owner,
        });
        if (ac.signal.aborted || credentialOwner() !== owner) return;
        if (!res.notModified) {
          setCachedTaskList(
            listManager,
            {
              tasks: res.data.tasks,
              counts: res.data.counts,
              nextCursor: res.data.next_cursor,
              etag: res.etag,
              revision: res.revision,
              fetchedAt: Date.now(),
            },
            "replace",
            filter,
            search,
          );
        } else if (prev && (res.revision !== prev.revision || res.etag !== prev.etag)) {
          setCachedTaskList(
            listManager,
            { ...prev, etag: res.etag ?? prev.etag, revision: res.revision ?? prev.revision, fetchedAt: Date.now() },
            "replace",
            filter,
            search,
          );
        }
        setSettledScope(requestScope);
        setLoading(false);
      } catch (err) {
        if (ac.signal.aborted || credentialOwner() !== owner) return;
        if (search && isTaskSearchUnavailableError(err)) {
          // A manager that cannot search joined after the roster was read: search the loaded rows until the words clear.
          setSearchRefused(true);
          setLoading(false);
          return;
        }
        setScopedListError({ scope: requestScope, error: err });
        setSettledScope(requestScope);
        setLoading(false);
      }
    };
    void load();
    return () => {
      ac.abort();
      loadMoreAbortRef.current?.abort();
      loadMoreAbortRef.current = null;
      loadingMoreRef.current = false;
    };
  }, [listManager, filter, apiFilter, search, owner, refreshTick, requestScope]);

  const loadMore = useCallback(async () => {
    const current = getCachedTaskList(listManager, filter, search);
    if (!current?.nextCursor || loadingMoreRef.current) return;
    loadingMoreRef.current = true;
    setLoadingMore(true);
    setLoadMoreError(null);
    const ac = new AbortController();
    loadMoreAbortRef.current = ac;
    try {
      const res = await listTasks({
        manager: listManager,
        filter: apiFilter,
        limit: LIST_PAGE_LIMIT,
        cursor: current.nextCursor,
        search,
        signal: ac.signal,
        owner,
      });
      if (ac.signal.aborted || credentialOwner() !== owner) return;
      if (!res.notModified) {
        const prevKeys = new Set(current.tasks.map((item) => taskCompositeKey(item.manager, item.id)));
        const newlyMatched = filterTaskSummaries(res.data.tasks, filter, "").filter(
          (item) => !prevKeys.has(taskCompositeKey(item.manager, item.id)),
        ).length;
        const nextCursor =
          res.data.next_cursor && res.data.next_cursor !== current.nextCursor
            ? res.data.next_cursor
            : undefined;
        setCachedTaskList(
          listManager,
          {
            tasks: res.data.tasks,
            counts: res.data.counts,
            nextCursor,
            etag: res.etag,
            revision: res.revision,
            fetchedAt: Date.now(),
          },
          "append",
          filter,
          search,
        );
        if (newlyMatched > 0) {
          setEmptyAutoPages(0);
          setContinueEmptyPaging(false);
        } else {
          setEmptyAutoPages((n) => n + 1);
          setContinueEmptyPaging(Boolean(nextCursor));
        }
      }
    } catch (err) {
      if (ac.signal.aborted || credentialOwner() !== owner) return;
      setContinueEmptyPaging(false);
      setLoadMoreError(err);
    } finally {
      if (loadMoreAbortRef.current === ac) {
        loadMoreAbortRef.current = null;
        loadingMoreRef.current = false;
        setLoadingMore(false);
      }
    }
  }, [listManager, filter, apiFilter, search, owner]);

  const listCapability = resolveTargetTasksCapability({ roster, selectedManager: listManager, readError: listError });
  const canWriteList = listCapability.canWrite;

  const handleQuickCreate = async () => {
    const title = quickTitle.trim();
    if (!title || quickCreating || !canWriteList) return;
    setQuickCreating(true);
    try {
      const reply = await createTask({ title }, listCapability.manager, undefined, quickCreateRetry.current);
      setQuickTitle("");
      refreshList();
      const createdId = reply.task.id;
      const createdMgr = reply.task.manager || listManager;
      toast(t("tasks-core.created_quick", { title: reply.task.title || title }), "ok", {
        label: t("tasks-core.view_details"),
        run: () => selectTaskById(createdId, createdMgr),
      });
      requestAnimationFrame(() => quickInputRef.current?.focus());
    } catch (err) {
      toast(t("tasks-core.create_failed", { error: errorText(err) }), "error");
    } finally {
      setQuickCreating(false);
    }
  };

  const handleCreate = async (e: React.FormEvent) => {
    e.preventDefault();
    const title = newTitle.trim();
    if (!title || creating || !canWriteList) return;
    setCreating(true);
    try {
      const reply = await createTask(
        { title, ...(newNotes.trim() ? { notes: newNotes.trim() } : {}) },
        listCapability.manager,
        undefined,
        fullCreateRetry.current,
      );
      setNewTitle("");
      setNewNotes("");
      setComposerOpen(false);
      toast(t("tasks-core.created"), "ok");
      refreshList();
      navigate({
        name: "tasks",
        id: reply.task.id,
        ...(reply.task.manager ? { manager: reply.task.manager } : {}),
      });
    } catch (err) {
      toast(t("tasks-core.create_failed", { error: errorText(err) }), "error");
    } finally {
      setCreating(false);
    }
  };

  const tasks = useMemo(() => cachedList?.tasks ?? [], [cachedList]);
  const counts = cachedList?.counts ?? getCachedTaskCounts(listManager) ?? { open: 0, closed: 0, needs_you: 0 };
  const visible = useMemo(() => filterTaskSummaries(tasks, filter, localWords), [tasks, filter, localWords]);
  const canLoadMore = useMemo(
    () =>
      emptyAutoPages < MAX_EMPTY_AUTO_PAGES &&
      shouldContinueTaskPaging({
        filter,
        tasks,
        counts,
        nextCursor: cachedList?.nextCursor,
      }),
    [emptyAutoPages, filter, tasks, counts, cachedList?.nextCursor],
  );
  const autoPagingEmpty = visible.length === 0 && !localWords && (canLoadMore || loadingMore || Boolean(loadMoreError));
  const shouldAutoContinueEmpty =
    canLoadMore &&
    !loadMoreError &&
    ((visible.length === 0 && !localWords) || (continueEmptyPaging && (!localWords || visible.length > 0)));

  // Automatically load the next cursor page when the bottom sentinel approaches the scroll viewport,
  // or immediately continue when a filtered page returned no matching rows so unchanged list height
  // cannot stall pagination (bounded by MAX_EMPTY_AUTO_PAGES).
  useEffect(() => {
    if (!canLoadMore || isInitialLoading || loadingMore || loadMoreError) return;
    if (localWords && visible.length === 0) return;

    if ((visible.length === 0 && !localWords) || continueEmptyPaging) {
      void loadMore();
      return;
    }

    const sentinel = sentinelRef.current;
    const root = scrollRef.current;
    if (!sentinel || typeof IntersectionObserver === "undefined") return;
    let triggered = false;
    const io = new IntersectionObserver(
      (entries) => {
        if (triggered || !entries.some((entry) => entry.isIntersecting)) return;
        triggered = true;
        void loadMore();
      },
      { root, rootMargin: "160px" },
    );
    io.observe(sentinel);
    return () => io.disconnect();
  }, [
    canLoadMore,
    showBasic,
    continueEmptyPaging,
    isInitialLoading,
    loadingMore,
    loadMoreError,
    cachedList?.nextCursor,
    localWords,
    visible.length,
    loadMore,
  ]);

  const hasMultipleTaskManagers = useMemo(() => {
    const ids = new Set<string>();
    for (const item of tasks) {
      const id = item.manager?.trim();
      if (id) {
        ids.add(id);
        if (ids.size > 1) return true;
      }
    }
    return false;
  }, [tasks]);
  // Only show the owning assistant on rows in a true multi-assistant aggregate view.
  const showManagerOnRows = !listManager && (isMultiManager || hasMultipleTaskManagers);

  const managerNameOf = useCallback(
    (id: string) => roster?.managers.find((m) => m.id === id)?.name ?? id,
    [roster],
  );

  const selectTask = useCallback((task: TaskSummary) => {
    navigate({
      name: "tasks",
      id: task.id,
      ...(task.manager ? { manager: task.manager } : {}),
    });
  }, []);

  const selectTaskById = useCallback((id: string, manager?: string) => {
    const resolvedManager = manager?.trim() || listManager;
    navigate({
      name: "tasks",
      id,
      ...(resolvedManager ? { manager: resolvedManager } : {}),
    });
  }, [listManager]);

  const selectedKey = selectedId ? taskCompositeKey(detailManager, selectedId) : undefined;
  const showListPane = !narrow || !selectedId;
  const showDetailPane = !narrow || Boolean(selectedId);
  const showBasicSplitter = !narrow && showListPane && showDetailPane && !isRailCollapsed;

  const filterLabel =
    filter === "needs_you" ? t("tasks-core.filter_needs_you") : filter === "done" ? t("tasks-core.filter_done") : t("tasks-core.filter_active");
  const emptyState = () => {
    if (words) {
      return {
        title: t("tasks-core.search_none_title", { query: words }),
        body: searchLoadedOnly
          ? t("tasks-core.search_none_loaded", { filter: filterLabel, count: tasks.length })
          : t("tasks-core.search_none_hub", { filter: filterLabel }),
      };
    }
    if (filter === "needs_you") {
      return { title: t("tasks-core.empty_needs_you_title"), body: t("tasks-core.empty_needs_you_body") };
    }
    if (filter === "done") {
      return { title: t("tasks-core.empty_done_title"), body: t("tasks-core.empty_done_body") };
    }
    return { title: t("tasks-core.empty_active_title"), body: t("tasks-core.empty_active_body") };
  };

  const filters: { id: TaskListFilter; label: string; count: number }[] = [
    { id: "active", label: t("tasks-core.filter_active"), count: counts.open },
    { id: "needs_you", label: t("tasks-core.filter_needs_you"), count: counts.needs_you },
    { id: "done", label: t("tasks-core.filter_done"), count: counts.closed },
  ];

  const composerElement = composerOpen && canWriteList ? (
    <form
      onSubmit={(e) => void handleCreate(e)}
      className="flex flex-col gap-2 border-b border-line bg-inset px-4 py-3"
      data-testid="tasks-create-form"
    >
      <input
        ref={titleInputRef}
        type="text"
        value={newTitle}
        placeholder={t("tasks-core.new_title_placeholder")}
        onChange={(e) => setNewTitle(e.target.value)}
        className="tasks-core-input"
        required
      />
      <textarea
        rows={2}
        value={newNotes}
        placeholder={t("tasks-core.new_notes_placeholder")}
        onChange={(e) => setNewNotes(e.target.value)}
        className="tasks-core-input resize-y"
      />
      <div className="flex flex-wrap justify-end gap-2">
        <Button tone="quiet" size="sm" onClick={() => setComposerOpen(false)}>
          {t("tasks-core.cancel")}
        </Button>
        <Button tone="primary" size="sm" type="submit" busy={creating} disabled={!newTitle.trim()}>
          {creating ? t("tasks-core.creating") : t("tasks-core.create")}
        </Button>
      </div>
    </form>
  ) : null;

  const detailPlaceholderElement = (
    <div
      className="tasks-core-detail-pane @container"
      data-testid="tasks-detail-placeholder"
      data-rail-collapsed={isRailCollapsed ? "true" : "false"}
    >
      {!narrow && (
        <header className="tasks-core-placeholder-bar" data-testid="tasks-placeholder-bar">
          <TasksRailToggle
            collapsed={isRailCollapsed}
            onToggle={rail.toggle}
            testId="tasks-toggle-rail"
          />
        </header>
      )}
      <div className="tasks-core-placeholder-enter flex flex-1 flex-col items-center justify-center p-8 text-center">
        <Icon name="target" size={28} className="mb-3 text-ink-3" />
        <p className="text-sm font-medium text-ink">{t("tasks-core.empty_select_title")}</p>
        <p className="mt-1 max-w-xs text-tree-row text-ink-3">{t("tasks-core.empty_select_body")}</p>
      </div>
    </div>
  );

  const detailPaneElement = selectedId ? (
    <TaskDetailView
      key={selectedKey}
      taskId={selectedId}
      manager={routeManager || listManager}
      canWrite={detailCapability.canWrite}
      onBack={narrow ? () => navigate({ name: "tasks" }) : undefined}
      onMutated={refreshList}
      onDeleted={() => navigate({ name: "tasks" }, true)}
      onToggleSidebar={onToggleSidebar}
      railCollapsed={isRailCollapsed}
      onToggleRail={!narrow ? rail.toggle : undefined}
      panes={panes}
    />
  ) : (
    detailPlaceholderElement
  );

  const basicLeftPane = showListPane ? (
    <>
      <section
        id={listPaneId}
        className="tasks-core-list-pane"
        data-split-pane={!narrow ? "true" : "false"}
        data-collapsed={isRailCollapsed ? "true" : "false"}
        data-rail-animating={rail.animating ? "true" : "false"}
        style={!narrow ? ({ "--tasks-split-w": `${splitPane.width}px` } as CSSProperties) : undefined}
        aria-hidden={isRailCollapsed || undefined}
        inert={isRailCollapsed || undefined}
        aria-label={t("tasks-core.title")}
      >
        <header className="tasks-core-header">
          <div className="flex min-w-0 items-center gap-1.5">
            {onToggleSidebar && (
              // keeps the sidebar reachable on narrow Tasks screens
              <IconButton icon="sidebar" label={t("app.sidebar")} onClick={onToggleSidebar} className="lg:hidden" />
            )}
            <h1 className="truncate text-card-title font-semibold tracking-[-0.01em] text-ink">
              {t("tasks-core.title")}
            </h1>
          </div>
          <div className="flex shrink-0 items-center gap-1">
            {hasWorkspaceSlot && !kernelUnavailable && (
              <TasksViewSwitcher mode="basic" onChange={chooseViewMode} />
            )}
            {/* refreshes the Core tasks list */}
            <IconButton icon="retry" size={26} iconSize={14} label={t("tasks-core.refresh")} onClick={refreshList} />
            {!kernelUnavailable && canWriteList && (
              // opens the Core new-task creation composer
              <Button
                tone="primary"
                size="sm"
                icon="plus"
                className="tasks-header-new-btn"
                aria-label={t("tasks-core.new_task")}
                title={t("tasks-core.new_task")}
                testId="tasks-new-btn"
                onClick={toggleComposer}
              >
                <span className="tasks-header-new-label">{t("tasks-core.new_task_short")}</span>
              </Button>
            )}
          </div>
        </header>

      <div className="tasks-core-pane-enter">
        {composerElement}

        {!kernelUnavailable && (
              <div className="tasks-core-toolbar">
                <SegmentedTrack
                  role="radiogroup"
                  label={t("tasks-core.filter_label")}
                  className="tasks-core-filter-track rounded-control bg-inset p-0.5 shadow-hairline"
                  thumbClassName="rounded-chip bg-surface shadow-btn"
                >
                  {filters.map((item, i) => {
                    const selected = filter === item.id;
                    return (
                      // switches between Active, Needs you, and Done task list filters
                      <button
                        key={item.id}
                        type="button"
                        role="radio"
                        aria-checked={selected}
                        tabIndex={selected ? 0 : -1}
                        data-selected={selected ? "true" : "false"}
                        onClick={() => setFilter(item.id)}
                        onKeyDown={(e) => onSegmentKey(e, i, filters.length, (j) => setFilter(filters[j]!.id))}
                        className={cx(
                          "relative z-[1] flex items-center justify-center gap-1.5 rounded-chip px-2 py-1.5 text-label font-medium transition-colors whitespace-nowrap",
                          selected ? "text-ink" : "text-ink-2 hover:text-ink",
                        )}
                      >
                        <span className="tasks-core-filter-label">{item.label}</span>
                        <span
                          className={cx(
                            "text-submeta tabular-nums",
                            item.id === "needs_you" && item.count > 0
                              ? "font-semibold text-attention"
                              : selected
                                ? "text-ink-2"
                                : "text-ink-3",
                          )}
                        >
                          {item.count}
                        </span>
                      </button>
                    );
                  })}
                </SegmentedTrack>

                {boardPlacement.showBoardFind && (
                  <div data-ui-placement={TASKS_BOARD_FIND}>
                    <SearchField
                      value={query}
                      onChange={setQuery}
                      placeholder={t("tasks-core.search_placeholder")}
                      tone="inset"
                      size="sm"
                    />
                  </div>
                )}

                {canWriteList && (
                  <div className="tasks-core-quick-add" data-testid="tasks-quick-add">
                    <Icon name="plus" size={14} stroke={2.1} className="shrink-0 text-ink-3" />
                    <input
                      ref={quickInputRef}
                      type="text"
                      value={quickTitle}
                      disabled={quickCreating}
                      data-testid="tasks-quick-add-input"
                      aria-label={t("tasks-core.quick_add_label")}
                      placeholder={t("tasks-core.quick_add_placeholder")}
                      onChange={(e) => setQuickTitle(e.target.value)}
                      onKeyDown={(e) => {
                        if (composing(e.nativeEvent)) return;
                        if (e.key === "Enter") {
                          e.preventDefault();
                          void handleQuickCreate();
                        } else if (e.key === "Escape") {
                          e.preventDefault();
                          setQuickTitle("");
                          e.currentTarget.blur();
                        }
                      }}
                      className="tasks-core-quick-input"
                    />
                    {quickCreating ? (
                      <Spinner size={12} />
                    ) : quickTitle.trim() ? (
                      // submits the inline quick-add task title
                      <IconButton
                        icon="enter"
                        size={24}
                        iconSize={12}
                        label={t("tasks-core.quick_add_submit")}
                        onClick={() => void handleQuickCreate()}
                      />
                    ) : null}
                  </div>
                )}
              </div>
            )}

            <div ref={scrollRef} className="tasks-core-scroll">
              {isInitialLoading ? (
                <div className="flex h-48 items-center justify-center">
                  <Loading />
                </div>
              ) : kernelUnavailable ? (
                <div className="flex flex-col items-center gap-3 px-6 py-12 text-center" data-testid="tasks-kernel-off">
                  <Icon name="target" size={24} className="text-ink-3" />
                  <h2 className="text-card-title font-semibold text-ink">{t("tasks-core.kernel_off_title")}</h2>
                  <p className="max-w-xs text-meta text-ink-2">{t("tasks-core.kernel_off_body")}</p>
                  <div className="flex flex-wrap items-center justify-center gap-2">
                    {/* opens settings when the tasks kernel is off */}
                    <Button tone="primary" size="sm" onClick={() => navigate("/settings?tab=hub")}>
                      {t("tasks-core.open_labs")}
                    </Button>
                    {/* retries reading tasks when the kernel check fails */}
                    <Button tone="secondary" size="sm" icon="retry" onClick={refreshList}>
                      {t("tasks-core.retry")}
                    </Button>
                  </div>
                </div>
              ) : listError && !cachedList ? (
                <div className="flex flex-col items-center gap-3 px-6 py-12 text-center" role="alert" data-testid="tasks-list-error">
                  <Icon name="alertCircle" size={24} className="text-orange" />
                  <h2 className="text-card-title font-semibold text-ink">
                    {managerOffline ? t("tasks-core.offline_title") : t("tasks-core.list_error_title")}
                  </h2>
                  <p className="max-w-xs text-meta text-ink-2">
                    {managerOffline ? t("tasks-core.offline_body") : errorText(listError)}
                  </p>
                  {/* retries loading the task list after an error */}
                  <Button tone="secondary" size="sm" icon="retry" onClick={refreshList}>
                    {t("tasks-core.retry")}
                  </Button>
                </div>
              ) : visible.length === 0 && !autoPagingEmpty ? (
                <div className="flex flex-col items-center gap-2 px-6 py-12 text-center" data-testid="tasks-list-empty">
                  <Icon name={words ? "search" : "target"} size={22} className="text-ink-3" />
                  <p className="text-meta font-medium text-ink">{emptyState().title}</p>
                  <p className="max-w-xs text-tree-row text-ink-3">{emptyState().body}</p>
                  {words && (
                    <div className="mt-1 flex flex-wrap items-center justify-center gap-2">
                      {searchLoadedOnly && canLoadMore && (
                        // loads additional task pages while searching loaded rows
                        <Button tone="primary" size="sm" busy={loadingMore} testId="tasks-search-load-more" onClick={() => void loadMore()}>
                          {t("tasks-core.load_more")}
                        </Button>
                      )}
                      {/* clears the active task search from the empty state */}
                      <Button
                        tone={searchLoadedOnly && canLoadMore ? "secondary" : "primary"}
                        size="sm"
                        testId="tasks-search-clear"
                        onClick={() => setQuery("")}
                      >
                        {t("tasks-core.search_clear")}
                      </Button>
                    </div>
                  )}
                </div>
              ) : (
                <div className="tasks-core-list-wrap">
                  {visible.length > 0 && (
                    <ul role="list" className="tasks-core-list" data-testid="tasks-flat-list">
                      {visible.map((task) => {
                        const key = taskCompositeKey(task.manager, task.id);
                        const isSelected = selectedKey === key;
                        const parsedPhase = parseCoreTaskPhase(task.phase);
                        const isNeedsYou = parsedPhase === "needs_you";
                        const isTerminal = isTerminalTaskPhase(task.phase);
                        const statusTone = isTerminal ? "muted" : taskPhaseTone(task.phase);
                        const statusText = taskStatusLabel(task);
                        const rawWaitText = waitSummary(task);
                        const waitText = rawWaitText && rawWaitText !== statusText ? rawWaitText : "";
                        const cachedDetail = getCachedTaskDetail(task.manager, task.id);
                        const agentCount = cachedDetail?.detail.task.agents.length ?? 0;
                        const managerLabel = showManagerOnRows && task.manager ? managerNameOf(task.manager) : "";

                        return (
                          <li key={key} className="tasks-core-list-item">
                            {/* selects a task row to open it in the split detail pane */}
                            <button
                              type="button"
                              className="tasks-core-row"
                              data-selected={isSelected ? "true" : "false"}
                              data-needs-you={isNeedsYou ? "true" : "false"}
                              data-terminal={isTerminal ? "true" : "false"}
                              data-task-row={task.id}
                              onClick={() => selectTask(task)}
                              {...taskRowHover({ id: task.id, manager: task.manager, title: task.title })}
                            >
                              <div className="tasks-core-row-head">
                                <span
                                  className={cx(
                                    "tasks-core-row-title truncate text-meta",
                                    isTerminal ? "font-normal text-ink-2" : "font-medium text-ink",
                                  )}
                                >
                                  {task.title}
                                </span>
                                <span className="tasks-core-row-time shrink-0 text-submeta text-ink-3 tabular-nums">
                                  {ago(task.updated_at) || formatDate(task.updated_at)}
                                </span>
                              </div>
                              <div className="tasks-core-row-meta text-submeta text-ink-3">
                                <span className="tasks-core-status" data-tone={statusTone} data-phase={typeof parsedPhase === "string" ? parsedPhase : "unknown"}>
                                  <span className="tasks-core-status-dot" aria-hidden="true" />
                                  <span>{statusText}</span>
                                </span>
                                {waitText && (
                                  <>
                                    <span className="tasks-core-meta-sep" aria-hidden="true">·</span>
                                    <span className="min-w-0 truncate text-ink-2" title={waitText}>{waitText}</span>
                                  </>
                                )}
                                {agentCount > 0 && (
                                  <>
                                    <span className="tasks-core-meta-sep" aria-hidden="true">·</span>
                                    <span className="shrink-0 tabular-nums text-ink-3">
                                      {t("tasks-core.agent_count", { count: agentCount })}
                                    </span>
                                  </>
                                )}
                                {managerLabel && (
                                  <>
                                    <span className="tasks-core-meta-sep" aria-hidden="true">·</span>
                                    <span className="shrink-0 text-ink-3" data-testid="task-row-manager">
                                      {managerLabel}
                                    </span>
                                  </>
                                )}
                              </div>
                            </button>
                            {rolesOn && task.role_pipeline && (
                              <div className="px-3" onClick={(e) => e.stopPropagation()}>
                                <Suspense fallback={null}>
                                  <RolePipelineMiniRail todo={task} />
                                </Suspense>
                              </div>
                            )}
                          </li>
                        );
                      })}
                    </ul>
                  )}

                  {searchLoadedOnly && visible.length > 0 && (
                    <p className="px-4 py-2 text-submeta text-ink-3" data-testid="tasks-search-loaded-only">
                      {t("tasks-core.search_loaded_only", { count: tasks.length })}
                    </p>
                  )}

                  {(loadingMore || shouldAutoContinueEmpty) && (
                    <div className="tasks-core-load-footer" data-testid="tasks-loading-more">
                      <Loading label={t("tasks-core.loading_more")} />
                    </div>
                  )}

                  {!loadingMore && Boolean(loadMoreError) && (
                    <div className="tasks-core-load-error" role="alert" data-testid="tasks-load-more-error">
                      <span className="min-w-0 truncate text-submeta text-ink-2">
                        {t("tasks-core.load_more_failed")}
                      </span>
                      {/* retries cursor pagination after a load-more failure */}
                      <Button
                        tone="secondary"
                        size="sm"
                        icon="retry"
                        testId="tasks-load-more-retry"
                        onClick={() => {
                          setEmptyAutoPages(0);
                          void loadMore();
                        }}
                      >
                        {t("tasks-core.retry")}
                      </Button>
                    </div>
                  )}

                  {canLoadMore && !loadingMore && !loadMoreError && !shouldAutoContinueEmpty && (
                    <div
                      ref={sentinelRef}
                      className="tasks-core-sentinel"
                      data-testid="tasks-load-more-sentinel"
                      aria-hidden="true"
                    />
                  )}
                </div>
              )}
            </div>
          </div>
        </section>
      {showBasicSplitter && (
        <TreePaneSplitter
          value={splitPane.width}
          min={splitPane.min}
          max={splitPane.max}
          onResize={splitPane.setWidth}
          onCommit={splitPane.commitWidth}
          onReset={splitPane.resetWidth}
          label={t("tasks-core.resize_label")}
          title={t("tasks-core.resize_title")}
          controls={listPaneId}
          className="tasks-split-splitter"
        />
      )}
    </>
  ) : null;

  const basicFallback = selectedId ? (
    basicLeftPane
  ) : (
    <>
      {basicLeftPane}
      {showDetailPane && detailPlaceholderElement}
    </>
  );

  return (
    <div
      className="tasks-core-shell @container"
      data-testid={showBasic ? "tasks-basic-page" : undefined}
    >
      <div ref={bodyRef} className="tasks-core-body">
        <TasksPageSlot
          active={workspaceActive}
          selectedId={selectedId}
          manager={listManager}
          detailManager={detailManager}
          tasks={tasks}
          canWrite={canWriteList}
          narrow={narrow}
          refreshTick={refreshTick}
          onSelectTask={selectTaskById}
          onSwitchToBasic={() => chooseViewMode("basic")}
          onRefresh={refreshList}
          onNewTask={canWriteList ? toggleComposer : undefined}
          onToggleSidebar={onToggleSidebar}
          composerSlot={composerElement}
          detailPane={selectedId ? null : detailPlaceholderElement}
          loadingFallback={showListPane ? <PageLoading className="flex-1" /> : null}
          fallback={basicFallback}
        />

        {showDetailPane && selectedId && (
          <div key="tasks-shared-detail" ref={detailHostRef} className="tasks-core-detail-host">
            {detailPaneElement}
          </div>
        )}
        <TaskRowHoverHost />
      </div>
    </div>
  );
}
