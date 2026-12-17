// The Tasks page's session pane (#30043, docs/web/web.md "Tasks page panes"): the selected task's Agent session as its
// full conversation (the same ChatView the session page draws, header, ⋯ and composer included), beside the task
// detail. The page's pane toggles sit in its header; ↗ opens the session's own page. A task with no Agent lists its
// subtasks' Agents, or says nobody works on it and offers the detail's own hand-off.
import { useMemo, type CSSProperties, type ReactNode } from "react";
import { t } from "../../i18n";
import { openFromPage } from "../../lib/handoff";
import { useStore } from "../../lib/store";
import { isCancelled, type Todo, type TodoAgent } from "../../lib/todos";
import { Button, IconButton, Loading } from "../../ui/atoms";
import { Empty } from "../../ui/Empty";
import { Icon } from "../../ui/icons";
import { TreePaneSplitter } from "../../ui/TreePaneSplitter";
import { SubtaskPanelRow, sortSubtasks } from "../assistant/TaskPanel";
import { useTaskLookup } from "../assistant/Tasks";
import { useChatSurface } from "../chat/chat-surface";
import { TasksDetailToggle, TasksRailToggle } from "./TasksRailToggle";
import {
  commitTaskSessionWidth,
  resetTaskSessionWidth,
  setTaskDetailFolded,
  setTaskSessionFolded,
  setTaskSessionWidth,
  TASKS_DETAIL_MIN,
  TASKS_SESSION_MIN,
  type TaskPaneLayout,
} from "./tasks-session-layout";
import "./tasks-core.css";

/** The detail toggle: folds the detail, or brings it back. When three panes do not fit (the detail folded for room),
 *  bringing it back folds the session pane instead, as one pane of the two is all there is room for. */
export function toggleTaskDetail(panes: TaskPaneLayout): void {
  if (panes.detail) setTaskDetailFolded(true);
  else if (panes.detailAutoFolded) setTaskSessionFolded(true);
  else setTaskDetailFolded(false);
}

export interface TaskSessionPaneProps {
  tabbed: boolean;
  panes: TaskPaneLayout;
  /** The task, once read; undefined while its detail loads. */
  task?: { id: string; title: string; manager?: string };
  /** The Agent shown: picked with Show here, else the primary one, else the latest past one. */
  agent?: TodoAgent;
  /** The detail pane's element id (the toggles and the splitter control it). */
  detailId: string;
  railCollapsed: boolean;
  onToggleRail?: () => void;
  /** Hand the task to an Agent: the detail's own hand-off dialog; absent where the task cannot be handed over. */
  onHandOver?: () => void;
  /** Selects a subtask in the tree. */
  onOpenTask: (id: string, manager?: string) => void;
}

/** The detail and session panes right of the tree, with the drag handle between them while both are open. */
export function TaskPanes({ panes, detailId, sessionId, detail, session }: { panes: TaskPaneLayout; detailId: string; sessionId: string; detail: ReactNode; session: ReactNode }) {
  const both = panes.detail && panes.session;
  // The handle reads the detail's width (it sits on the detail's right edge, as the tree's does) while the page keeps
  // the session pane's: a window resized gives or takes room from the detail, the session pane keeps its width.
  const detailWidth = panes.room - panes.sessionWidth;
  return (
    <div className="tasks-panes" data-testid="tasks-panes" data-detail={panes.detail ? "open" : "folded"} data-session={panes.session ? "open" : "folded"}>
      <div id={detailId} className="tasks-panes-detail" hidden={!panes.detail}>
        {detail}
      </div>
      {both && (
        <TreePaneSplitter
          value={detailWidth}
          min={TASKS_DETAIL_MIN}
          max={Math.max(TASKS_DETAIL_MIN, panes.room - TASKS_SESSION_MIN)}
          onResize={(w) => setTaskSessionWidth(panes.room - w)}
          onCommit={(w) => commitTaskSessionWidth(panes.room - w)}
          onReset={resetTaskSessionWidth}
          label={t("tasks-core.session_resize_label")}
          title={t("tasks-core.resize_title")}
          controls={detailId}
          className="tasks-split-splitter"
        />
      )}
      {panes.session && (
        <section
          id={sessionId}
          className="tasks-panes-session"
          data-testid="tasks-session-pane"
          data-full={panes.detail ? "false" : "true"}
          aria-label={t("tasks-core.session_pane_label")}
          style={{ "--tasks-session-w": `${panes.sessionWidth}px` } as CSSProperties}
        >
          {session}
        </section>
      )}
    </div>
  );
}

export function TaskSessionPane({ tabbed, panes, task, agent, detailId, railCollapsed, onToggleRail, onHandOver, onOpenTask }: TaskSessionPaneProps) {
  const { ChatView } = useChatSurface();
  const detailFolded = !panes.detail;
  const lead = (
    <>
      {detailFolded && onToggleRail && <TasksRailToggle collapsed={railCollapsed} onToggle={onToggleRail} testId="tasks-toggle-rail" />}
      <TasksDetailToggle folded={detailFolded} onToggle={() => toggleTaskDetail(panes)} controls={detailId} />
    </>
  );
  // the task the session belongs to, said above its title while the detail is folded
  const eyebrow = detailFolded && task ? (
    // brings the folded task detail back from the session pane's header
    <button
      type="button"
      data-testid="tasks-session-task"
      title={task.title}
      onClick={() => toggleTaskDetail(panes)}
      className="tasks-session-eyebrow touch-hit"
    >
      <span className="truncate">{task.title}</span>
      <Icon name="chevronRight" size={11} stroke={2} className="shrink-0" />
    </button>
  ) : undefined;

  const close = tabbed && (
    // folds the task conversation without unlinking its Agent
    <IconButton icon="x" size={32} iconSize={18} label={t("tasks-core.session_pane_close")}
      testId="tasks-session-close" onClick={() => setTaskSessionFolded(true)} />
  );

  if (agent) {
    const page = { name: "session" as const, mid: agent.machine_id, sid: agent.session_id };
    return (
      <div className="flex min-h-0 flex-1 flex-col" data-testid="tasks-session-chat" data-agent={`${agent.machine_id}/${agent.session_id}`}>
        <ChatView
          key={`${agent.machine_id}/${agent.session_id}`}
          mid={agent.machine_id}
          sid={agent.session_id}
          panel={{
            kind: "agent",
            onClose: () => setTaskSessionFolded(true),
            lead,
            eyebrow,
            openPage: (
              <>
                {/* opens the session shown in the Tasks page's session pane as its own page */}
                <IconButton icon="arrowUpRight" label={t("sidepanel.open_agent_page")} testId="tasks-session-open-page" onClick={() => openFromPage(page)} />
                {close}
              </>
            ),
            items: [],
          }}
        />
      </div>
    );
  }

  return (
    <div className="flex min-h-0 flex-1 flex-col" data-testid="tasks-session-empty-pane">
      {/* the chat header's height and rhythm (ChatView Header) */}
      <header className="flex h-14 shrink-0 items-center gap-2 border-b border-line px-3 sm:px-4">
        {lead}
        <div className="flex min-w-0 flex-1 flex-col justify-center">
          {eyebrow}
          <h2 className="truncate text-meta font-medium text-ink">{t("tasks-core.session_pane_label")}</h2>
        </div>
        {close}
      </header>
      {task ? <NoAgentBody task={task} onHandOver={onHandOver} onOpenTask={onOpenTask} /> : <div className="flex flex-1 items-center justify-center p-6"><Loading /></div>}
    </div>
  );
}

function NoAgentBody({ task, onHandOver, onOpenTask }: { task: { id: string; manager?: string }; onHandOver?: () => void; onOpenTask: (id: string, manager?: string) => void }) {
  const todos = useStore((s) => s.todos);
  const lookup = useTaskLookup();
  const subtasks = useMemo(
    () =>
      todos.filter(
        (x) =>
          x.id !== task.id &&
          x.part_of?.trim() === task.id &&
          !isCancelled(x) &&
          (!task.manager || !x.manager || x.manager === task.manager),
      ),
    [todos, task.id, task.manager],
  );
  const sorted = useMemo(() => sortSubtasks(subtasks, lookup), [subtasks, lookup]);
  if (sorted.length > 0) {
    return (
      <div className="min-h-0 flex-1 overflow-y-auto px-4 py-3" data-testid="tasks-session-subtasks">
        <p className="mb-2 text-submeta font-medium text-ink-2">{t("tasks-core.session_pane_subtasks")}</p>
        <div className="divide-y divide-line overflow-hidden rounded-card border border-line bg-surface">
          {sorted.map((child: Todo) => (
            <SubtaskPanelRow key={child.id} child={child} onOpen={(c) => onOpenTask(c.id, c.manager ?? task.manager)} />
          ))}
        </div>
      </div>
    );
  }
  return (
    <div className="flex min-h-0 flex-1 flex-col" data-testid="tasks-session-no-agent">
      <Empty
        icon="agent"
        title={t("tasks-core.session_pane_empty")}
        action={onHandOver && (
          // the detail's own hand-off (core/tasks.handoff), offered where the task's session would be
          <Button tone="primary" size="sm" icon="hand" testId="tasks-session-hand-over" onClick={onHandOver} className="whitespace-nowrap">
            {t("tasks-core.action_hand_over")}
          </Button>
        )}
      />
    </div>
  );
}
