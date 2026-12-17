import { Fragment, useId, useState, type CSSProperties, type ComponentType } from "react";
import { t } from "../../i18n";
import type { RolePipeline, RolePipelineAttempt, RolePipelineStage, RolePipelineVerifySeat } from "../../lib/role-pipeline";
import { stateName } from "../../lib/state-labels";
import { ROLE_PIPELINE_SEAT_STATES, type RolePipelineSummary } from "../../lib/task-core-wire";
import type { TodoAgent } from "../../lib/todos";
import { cx } from "../../ui/atoms";
import { DisclosureChevron } from "../../ui/Disclosure";
import { DisclosureSection } from "../../ui/DisclosureSection";
import { Icon } from "../../ui/icons";
import type { LinkedAgents } from "../tasks/task-linked-agents";
import type { StoppedStage } from "./role-pipeline-status";
import { seatStateLabel } from "./role-pipeline-seats";

export interface TaskWorkflow {
  summary: RolePipelineSummary;
  userCheck: boolean;
  linkedAgents: LinkedAgents;
  EvidenceText: ComponentType<{ text: string; session?: never } | { text?: never; session: TodoAgent }>;
}

// A receipt can be accepted even when it asks for changes, or reports a blocked seat.
// Only the manager's stage projection can mark a stage complete. Never mix two snapshots.
function matchingSummary(pipeline: RolePipeline, summary: RolePipelineSummary) {
  return summary.updated_at === pipeline.updated_at && summary.state === pipeline.state &&
    summary.current === pipeline.current && summary.rework_rounds === pipeline.rework_rounds &&
    summary.total === pipeline.stages.length && summary.stages?.length === summary.total &&
    summary.stages.every((s, i) => {
      const stage = pipeline.stages[i];
      return s.id === stage.id && s.role === stage.role && s.kind === stage.kind &&
        (!s.verify_seats || (s.verify_seats.length === stage.verify_seats?.length &&
          s.verify_seats.every((seat, j) => seat.role === stage.verify_seats?.[j].role && seat.state === stage.verify_seats[j].state)));
    }) ? summary : undefined;
}

// Older projections can retain a done flag after rework or a cancelled retry.
// Only tally the same unambiguous completion marks the user can see below.
function canShowDone(summary: RolePipelineSummary, index: number) {
  const stage = summary.stages[index];
  return !stage.current && !stage.sent_back && (index < summary.current ||
    (index === summary.current && (summary.state === "completed" || summary.state === "pending_review")));
}

export function WorkflowHeading({ pipeline, workflow }: { pipeline: RolePipeline; workflow: TaskWorkflow }) {
  const summary = matchingSummary(pipeline, workflow.summary);
  const progress = summary && summary.stages.every((s, i) => !s.done || canShowDone(summary, i))
    ? t("role-pipeline.stage_progress", { done: summary.stages.filter((s) => s.done).length, total: summary.total })
    : "";
  return (
    <div data-workflow-summary className="flex min-w-0 flex-1 flex-wrap items-center gap-x-2 gap-y-0.5">
      <h2 className="m-0 inline-flex items-center gap-1.5 text-meta font-semibold text-ink">
        <Icon name="workflow" size={16} className="text-ink-2" />
        {t("role-pipeline.workflow")}
      </h2>
      {progress && <span className="text-label tabular-nums text-ink-2">{progress}</span>}
    </div>
  );
}

type Row = {
  index: number;
  stage: RolePipelineStage;
  seat?: RolePipelineVerifySeat;
  parallel?: boolean;
  title: string;
  status: string;
  tone: "done" | "active" | "attention" | "error" | "muted";
};

function workflowRows(p: RolePipeline, workflow: TaskWorkflow, currentLabel: string, stopped?: StoppedStage): Row[] {
  const summary = matchingSummary(p, workflow.summary);
  return p.stages.flatMap((stage, index) => {
    const projection = summary?.stages[index];
    const current = index === p.current;
    const seats = stage.verify_seats?.slice(0, 4) ?? [];
    const parallel = seats.length > 1;
    const row: Row = {
      index, stage, parallel, status: "", tone: "muted",
      title: parallel ? t(stage.kind === "review" ? "role-pipeline.review_summary" : "role-pipeline.verify_summary")
        : t(`role-pipeline.kind_${stage.kind}`),
    };
    if (current && stopped) {
      row.status = stopped.label;
      row.tone = stopped.red ? "error" : "attention";
    } else if (current && (p.state === "needs_user" || p.personal_turn?.waiting)) {
      row.status = t("role-pipeline.awaiting_agent");
      row.tone = "attention";
    } else if (current && (p.state === "running" || p.state === "ready" || p.state === "rework")) {
      row.status = currentLabel;
      row.tone = p.state === "rework" ? "attention" : "active";
    } else if (projection?.sent_back) {
      row.status = t("role-pipeline.seat_state_changes");
      row.tone = "attention";
    } else if (summary && projection?.done && canShowDone(summary, index)) {
      row.status = t("role-pipeline.state_completed");
      row.tone = "done";
    } else if (current && p.state === "cancelled") {
      row.status = t("role-pipeline.state_cancelled");
    }
    if (!parallel) return [row];
    const branches = seats.map((seat): Row => ({
      index, stage, seat, title: seat.role,
      status: ["pending", "running", "failed", "passed", "changes"].includes(seat.state)
        ? seatStateLabel(seat.state) : t("role-pipeline.stage_unknown"),
      tone: seat.state === "passed" ? "done" : seat.state === "changes" ? "attention"
        : seat.state === "failed" ? "error" : seat.state === "running" ? "active" : "muted",
    }));
    return [...branches, row];
  });
}

const statusTone: Record<Row["tone"], string> = {
  done: "text-green", attention: "text-attention", error: "text-red", active: "text-accent-ink", muted: "text-ink-2",
};

// A group snapshot is replaced on re-entry. Count terminal rows only in that snapshot,
// never in the receipts log. A timeout ends a seat without passing the review.
function GroupProgress({ stage }: { stage: RolePipelineStage }) {
  const seats = stage.verify_seats ?? [];
  const roles = stage.parallel_roles;
  const head = seats[0]?.head;
  if (!head || seats.length > 4 || (roles && roles.length !== seats.length) ||
    new Set(seats.map((s) => s.role)).size !== seats.length ||
    !seats.every((s) => s.head === head && (!roles || roles.includes(s.role)) && ROLE_PIPELINE_SEAT_STATES.includes(s.state))) return null;
  const ended = seats.filter((s) => s.state === "passed" || s.state === "failed" || s.state === "changes").length;
  return (
    <>
      <span data-workflow-group-progress className="shrink-0 tabular-nums">
        {t("role-pipeline.group_finished", { ended, total: seats.length })}
      </span>
      <code className="min-w-0 truncate font-mono text-label text-ink-3" title={head}>{head.slice(0, 10)}</code>
    </>
  );
}

function Evidence({ data, workflow, problem }: {
  problem: boolean;
  data: Pick<RolePipelineAttempt, "head" | "artifact_ref" | "summary" | "findings">;
  workflow: TaskWorkflow;
}) {
  const { EvidenceText } = workflow;
  return (
    <>
      {data.summary && <p className="m-0 whitespace-pre-wrap text-ink"><EvidenceText text={data.summary} /></p>}
      {data.findings?.length ? (
        <div className="flex flex-col gap-1">
          <span className="text-label font-medium text-ink-2">{t(problem ? "role-pipeline.finding_label" : "role-pipeline.evidence")}</span>
          <ul className={cx("m-0 list-disc space-y-1 pl-4", problem && "marker:text-attention")}>
            {data.findings.map((finding, i) => <li key={i}><EvidenceText text={finding} /></li>)}
          </ul>
        </div>
      ) : null}
      {data.artifact_ref && (
        <div className="flex min-w-0 items-start gap-1.5 text-ink-2">
          <Icon name="file-text" size={15} className="mt-0.5 shrink-0" />
          <span><EvidenceText text={data.artifact_ref} /></span>
        </div>
      )}
      {data.head && (
        <div className="flex min-w-0 items-start gap-1.5 text-ink-2">
          <Icon name="commit" size={15} className="mt-0.5 shrink-0" />
          <code className="break-all font-mono text-label tracking-tight text-balance">{data.head}</code>
        </div>
      )}
    </>
  );
}

function Receipt({ attempt, workflow }: { attempt: RolePipelineAttempt; workflow: TaskWorkflow }) {
  const verdict = !attempt.accepted ? t("role-pipeline.receipt_refused")
    : attempt.kind === "blocked" ? t("agent-goal.status_blocked")
      : attempt.verdict === "changes" ? t("role-pipeline.receipt_changes")
        : attempt.verdict === "pass" ? t("role-pipeline.receipt_pass") : t("role-pipeline.receipt_received");
  return (
    <div data-workflow-receipt data-workflow-round={attempt.round} data-workflow-head={attempt.head}
      className="flex min-w-0 flex-col gap-2">
      <div className="flex flex-wrap items-center gap-x-2 gap-y-1 text-label text-ink-2">
        <span>{attempt.role}</span>
        <span>{t("tasks-core.round_label", { round: attempt.round })}</span>
        <span className={cx("font-medium", (!attempt.accepted || attempt.kind === "blocked" || attempt.verdict === "changes") && "text-attention")}>
          {verdict}
        </span>
      </div>
      {attempt.reason && <span className="text-attention">{attempt.reason}</span>}
      <Evidence data={attempt} workflow={workflow} problem={attempt.kind === "blocked" || attempt.verdict === "changes"} />
    </div>
  );
}

function Session({ row, pipeline, workflow }: { row: Row; pipeline: RolePipeline; workflow: TaskWorkflow }) {
  if (row.parallel || row.stage.personal_agent) return null;
  const ref = row.seat ?? pipeline.stage_sessions?.findLast((s) => s.stage_index === row.index);
  if (!ref?.machine_id || !ref.session_id) return null;
  const matches = ({ agent }: { agent: TodoAgent }) => agent.machine_id === ref.machine_id && agent.session_id === ref.session_id;
  const linked = workflow.linkedAgents.activeAgents.find(matches) ?? workflow.linkedAgents.historyAgents.find(matches);
  if (!linked) return null;
  const label = "state" in linked ? stateName(linked.state) : linked.pillLabel;
  const { EvidenceText } = workflow;
  return (
    <div className="flex min-w-0 flex-wrap items-center justify-between gap-1.5 border-t border-line pt-2">
      <span className="min-w-0 flex-1 truncate text-label text-ink-2">
        {[linked.agent.title || t("todo-timeline.agent"), label].filter(Boolean).join(" · ")}
      </span>
      <div data-testid="workflow-session" className="[&_a]:inline-flex [&_a]:min-h-11 [&_a]:items-center">
        <EvidenceText session={linked.agent} />
      </div>
    </div>
  );
}

function RowDetail({ row, pipeline, workflow }: { row: Row; pipeline: RolePipeline; workflow: TaskWorkflow }) {
  const { seat, stage, index } = row;
  const receipts = pipeline.attempts?.filter((a) => a.stage_index === index && (!seat || a.role === seat.role)).reverse() ?? [];
  // Receipts retain the reporting role and round. A retry can be running again
  // before it has a receipt, while stages before the return point remain valid.
  const candidate = !row.parallel && !seat && receipts[0]?.role === stage.role ? receipts[0] : undefined;
  const latest = candidate && (candidate.round === pipeline.rework_rounds + 1 ||
    (index < pipeline.current && candidate.round <= pipeline.rework_rounds &&
      pipeline.reworks?.length === pipeline.rework_rounds &&
      pipeline.reworks.every((r) => r.round < candidate.round || r.to_stage > index))) ? candidate : undefined;
  const prior = latest ? receipts.slice(1) : receipts;
  const packets = row.parallel ? pipeline.reworks?.filter((r) => r.from_stage === index).reverse() ?? [] : [];
  return (
    <div data-workflow-detail className="flex min-w-0 select-text flex-col gap-2 rounded-control bg-inset p-3 text-meta leading-relaxed text-ink [overflow-wrap:anywhere] @xl/workflow:gap-3">
      <div className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1">
        <h3 className="m-0 inline-flex min-w-0 items-center gap-1.5 text-sm font-semibold">
          <Icon name={row.parallel ? "merge" : "agent"} size={16} className="shrink-0 text-ink-2" />
          {row.parallel || seat ? row.title : stage.personal_agent?.name || stage.role}
        </h3>
        <span className={cx("text-label font-medium", statusTone[row.tone])}>{row.status}</span>
      </div>
      {index === pipeline.current && pipeline.personal_turn?.id && !pipeline.personal_turn.session_key &&
        <span className="text-attention">{t("role-pipeline.delivery_unconfirmed")}</span>}
      {row.parallel ? (
        stage.verify_seats?.slice(0, 4).map((s) => (s.summary || s.findings?.length) ? (
          <div key={s.role} className="flex min-w-0 flex-col gap-1">
            <span className="text-label font-medium text-ink-2">{s.role}</span>
            <Evidence data={{ summary: s.summary, findings: s.findings }} workflow={workflow} problem={s.state === "changes" || s.state === "failed"} />
          </div>
        ) : null)
      ) : seat ? (
        <Evidence data={seat} workflow={workflow} problem={seat.state === "changes" || seat.state === "failed"} />
      ) : latest ? (
        <Receipt attempt={latest} workflow={workflow} />
      ) : (
        <>
          <span className="text-ink-2">{t("role-pipeline.no_receipt")}</span>
          {!receipts.length && !pipeline.rework_rounds && <Evidence data={{ head: pipeline.stage_heads?.[index] }} workflow={workflow} problem={false} />}
        </>
      )}
      {(prior.length > 0 || packets.length > 0) && (
        <DisclosureSection lazy header={t("role-pipeline.receipts")} headerClassName="flex min-h-8 items-center gap-1.5 text-label font-medium text-ink-2 pointer-coarse:min-h-11"
          bodyClassName="mt-2 flex min-w-0 flex-col gap-3">
          {prior.map((a, i) => <Receipt key={i} attempt={a} workflow={workflow} />)}
          {packets.map((r) => (
            <div key={r.round} data-workflow-rework={r.round} className="flex min-w-0 flex-col gap-2 border-t border-line pt-2">
              <span className="text-label text-ink-2">{t("role-pipeline.rework_round", { round: r.round })}</span>
              <Evidence data={r} workflow={workflow} problem />
            </div>
          ))}
        </DisclosureSection>
      )}
      {(seat || latest || !receipts.length) && <Session row={row} pipeline={pipeline} workflow={workflow} />}
    </div>
  );
}

export default function RolePipelineWorkflow({ pipeline, workflow, currentLabel, stopped }: {
  stopped?: StoppedStage;
  pipeline: RolePipeline;
  workflow: TaskWorkflow;
  currentLabel: string;
}) {
  const id = useId();
  const [selected, setSelected] = useState<{ stage: string; role?: string } | null>();
  const rows = workflowRows(pipeline, workflow, currentLabel, stopped);
  const chosen = rows.find((r) => selected === undefined
    ? r.index === pipeline.current && !r.seat
    : r.stage.id === selected?.stage && r.seat?.role === selected?.role);
  // One panel follows its trigger in the tab order. Container width, including when the conversation
  // pane opens, determines whether the same panel occupies a second column or unfolds below the row.
  return (
    <div data-role-pipeline-rail data-role-workflow className="@container/workflow min-w-0 px-2 pb-2 sm:px-3 sm:pb-3">
      <div className={cx("grid min-w-0 grid-cols-1 items-start gap-x-3",
        chosen && "@xl/workflow:grid-cols-2 @xl/workflow:[grid-template-rows:repeat(var(--workflow-rows),max-content)_auto]")}
        style={{ "--workflow-rows": rows.length } as CSSProperties}>
        {rows.map((row, i) => {
          const open = chosen === row;
          const { stage, seat } = row;
          const firstSeat = seat && stage.verify_seats?.[0] === seat;
          const toggleExpanded = () => setSelected(open ? null : { stage: stage.id, role: seat?.role });
          const who = !row.parallel && !seat && (stage.personal_agent?.name || stage.role);
          return (
            <Fragment key={JSON.stringify([stage.id, seat?.role])}>
              <div className="relative col-start-1 min-w-0 py-0.5">
                {i > 0 && <span aria-hidden className="absolute left-5 top-0 h-1/2 border-l border-line" />}
                {i < rows.length - 1 && <span aria-hidden className="absolute left-5 bottom-0 h-1/2 border-l border-line" />}
                {firstSeat && (
                  <div className="relative flex min-h-9 items-center gap-2 pl-2 text-label font-medium text-ink-2">
                    <span className="flex size-6 shrink-0 items-center justify-center rounded-full bg-field text-ink-2">
                      <Icon name="branch" size={14} />
                    </span>
                    <span className="shrink-0">{t("role-pipeline.parallel_label")}</span>
                    <GroupProgress stage={stage} />
                  </div>
                )}
                <div className={cx("relative", seat && "pl-9")}>
                  {seat && <span aria-hidden className="absolute left-5 top-1/2 w-4 border-t border-line" />}
                  <button type="button" id={`${id}-row-${i}`} data-workflow-stage={!seat ? row.index : undefined}
                    data-workflow-seat={seat?.role} aria-expanded={open} aria-controls={open ? id : undefined}
                    onClick={toggleExpanded}
                    className={cx("relative flex min-h-11 w-full min-w-0 items-center gap-2 rounded-control px-2 py-1 text-left focus-visible:outline-2 focus-visible:outline-accent",
                      open ? "bg-accent-tint/60 ring-1 ring-inset ring-ink-3/50" : "hover:bg-hover",
                      seat && !open && "bg-inset")}>
                    {!seat && (
                      <span aria-hidden className={cx("flex size-6 shrink-0 items-center justify-center rounded-full text-label font-medium",
                        row.tone === "done" ? "bg-green-tint text-green" : row.tone === "attention" ? "bg-orange-tint text-attention" : "bg-field text-ink-2")}>
                        {row.parallel ? <Icon name="merge" size={15} /> : row.tone === "done" ? <Icon name="check" size={14} /> : row.index + 1}
                      </span>
                    )}
                    <span className="flex min-w-0 flex-1 flex-wrap items-baseline gap-x-2">
                      <span className="truncate text-meta font-medium text-ink">{row.title}</span>
                      {who && <span className="truncate text-label text-ink-2">{who}</span>}
                    </span>
                    {row.status && (
                      <span className={cx("inline-flex shrink-0 items-center gap-1 text-label font-medium", statusTone[row.tone])}>
                        {seat && <Icon name={row.tone === "done" ? "circle-check" : row.tone === "attention" || row.tone === "error" ? "alertCircle" : "clock"} size={13} />}
                        {row.status}
                      </span>
                    )}
                    <DisclosureChevron open={open} className="shrink-0 text-ink-3" />
                  </button>
                </div>
              </div>
              {open && (
                <div id={id} role="region" aria-labelledby={`${id}-row-${i}`}
                  className="col-start-1 min-w-0 py-1 @xl/workflow:col-start-2 @xl/workflow:row-start-1 @xl/workflow:row-end-[-1] @xl/workflow:py-0.5">
                  <RowDetail key={JSON.stringify([pipeline.rework_rounds, stage.role, stage.verify_seats?.[0]?.head])}
                    row={row} pipeline={pipeline} workflow={workflow} />
                </div>
              )}
            </Fragment>
          );
        })}
      </div>
    </div>
  );
}
