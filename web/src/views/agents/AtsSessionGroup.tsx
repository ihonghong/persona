import { Fragment, type ReactNode } from "react";
import { t } from "../../i18n";
import { isActiveAtsSession } from "../../lib/agent-groups";
import { timeMs } from "../../lib/times";
import type { Session } from "../../lib/types";
import { useFolded } from "../../lib/use-folded";
import { useSidebarRows } from "../sidebar-rows-surface";

export function AtsSessionGroup<T>({ foldKey, rows, sessionOf, identity, isOpen, renderRow, machine, partial, children }: {
  foldKey: string;
  rows: readonly T[];
  sessionOf: (row: T) => Session;
  identity: (row: T) => string;
  isOpen: (row: T) => boolean;
  renderRow: (row: T) => ReactNode;
  machine?: string;
  partial?: boolean;
  children?: ReactNode;
}) {
  const { SubHeading } = useSidebarRows();
  const active: T[] = [];
  const done: T[] = [];
  for (const row of rows) (isActiveAtsSession(sessionOf(row)) ? active : done).push(row);
  const newest = (a: T, b: T) => {
    const time = (s: Session) => timeMs(s.updated_at) || timeMs(s.started_at);
    return time(sessionOf(b)) - time(sessionOf(a));
  };
  active.sort(newest);
  done.sort(newest);
  const [folded, toggle] = useFolded(foldKey, active.length === 0, { holds: rows.some(isOpen), follow: true, all: false });
  const [doneFolded, toggleDone] = useFolded(`${foldKey}:done`, true, { holds: done.some(isOpen), all: false });
  const title = machine ? t("sidebar.ats_tasks_on_machine", { machine }) : t("sidebar.ats_tasks");
  const render = (row: T) => <Fragment key={identity(row)}>{renderRow(row)}</Fragment>;
  const tally = t(partial ? "sidebar.ats_loaded_counts" : "sidebar.ats_counts", { active: active.length, done: done.length });
  return (
    <div className="py-1" data-ats-sessions="" data-group-open={!folded}>
      <SubHeading label={title} folded={folded} onToggle={toggle}
        tally={<span className="shrink-0 text-submeta tabular-nums text-ink-3">{tally}</span>} />
      {!folded && <div className="sidebar-indent">
        {active.map(render)}
        {active.length === 0 ? done.map(render) : done.length > 0 && <>
          <SubHeading label={t("sidebar.ats_done", { count: done.length })} folded={doneFolded} onToggle={toggleDone} />
          {!doneFolded && done.map(render)}
        </>}
        {children}
      </div>}
    </div>
  );
}
