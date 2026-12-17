import { formatDate, t } from "../../i18n";
import { backgroundWorkLine, type BackgroundWork } from "../../lib/background-work";
import { reviewState } from "../../lib/supervision";
import type { Todo } from "../../lib/todos";
import { workflowCounts } from "../../lib/workflow-reads";

/** A count with the step under way, then the rest of the line ("1/8 done · Verify and merge · Running a command"). */
export interface StepLine {
  count: string;
  title: string;
  rest?: string;
}

/** A task row's second line. `detail`: the whole line; `step`: the same line in its parts, when it names the step under
 *  way. */
export function TaskActivityDetail({ activity, detail, step, pr, todo }: { activity?: BackgroundWork; detail?: string; step?: StepLine; pr?: string; todo?: Todo }) {
  return <>
    <BackgroundWorkDetail activity={activity} detail={detail} step={step} pr={pr} />
    {todo && <NextCheck todo={todo} />}
  </>;
}

function NextCheck({ todo }: { todo: Todo }) {
  const parked = todo.supervision?.parked;
  if (!parked || parked.waiting_on !== "date" || reviewState(todo) !== "parked") return null;
  const time = formatDate(parked.until, { dateStyle: "medium", timeStyle: "short" });
  return time ? <div className="truncate text-xs text-ink-2" title={time}>{t("task-wait.recheck", { time })}</div> : null;
}

/** Workflow counts never disappear behind an ellipsized phase, even on a narrow tray or with large text. */
function BackgroundWorkDetail({ activity, detail, step, pr }: { activity?: BackgroundWork; detail?: string; step?: StepLine; pr?: string }) {
  if (!activity?.workflow || !activity.workflows) return step ? <StepDetail step={step} detail={detail} pr={pr} />
    : <div className="truncate text-xs text-ink-2" title={detail}>{[detail, pr].filter(Boolean).join(" · ")}</div>;
  const other = activity.tasks || activity.subagents ? backgroundWorkLine({ ...activity, workflows: 0, workflow: undefined }) : undefined;
  return <>
    <div className="flex min-w-0 items-center gap-1 text-xs text-ink-2" title={detail}>
      <span className="min-w-0 truncate">{activity.workflow.phase || t("chat-runningstatusbar.background_workflow")}</span>
      <span className="shrink-0 whitespace-nowrap tabular-nums"> · {workflowCounts(activity.workflow)}{activity.workflows > 1 ? ` · ${t("chat-runningstatusbar.more_workflows", { count: activity.workflows - 1 })}` : ""}</span>
    </div>
    {(activity.tasks || activity.subagents || pr) ? <div className="truncate text-xs text-ink-2" title={other}>{[activity.tasks || activity.subagents ? other : undefined, pr].filter(Boolean).join(" · ")}</div> : null}
  </>;
}

/** One line that is never two: the count stays whole, the step's title is what is cut when the row is narrow, and what
 *  comes after it keeps its words up to 45% of the line; the whole line on hover. */
function StepDetail({ step, detail, pr }: { step: StepLine; detail?: string; pr?: string }) {
  // the separators keep their spaces at the parts' edges (whitespace-pre), so no part may hold a line break
  const rest = [step.rest, pr].filter(Boolean).join(" · ").replace(/\s+/g, " ");
  return (
    <div data-step-line className="flex min-w-0 text-xs text-ink-2" title={detail}>
      <span className="shrink-0 whitespace-pre tabular-nums">{`${step.count} · `}</span>
      <span data-step-title className="min-w-0 truncate">{step.title}</span>
      {rest && <span className="max-w-[45%] shrink-0 overflow-hidden text-ellipsis whitespace-pre">{` · ${rest}`}</span>}
    </div>
  );
}
