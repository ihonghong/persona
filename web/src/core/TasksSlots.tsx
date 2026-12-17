// The Tasks slots (core/module-host.ts `tasksSlots`, #19908): where Core `/tasks` and `/tasks/:id`
// mount optional module enhancements (`tasks.page` and `tasks.detail`). A module loads only when it
// is enabled and the slot is active; while off, zero chunks and zero locale catalogs are requested
// and Core `/tasks` stays completely untouched. A module that fails to load or throws falls back to
// Core rather than breaking the page.
import { moduleSlots } from "../lib/ui-placements-module-slots";
import { SlotBoundary } from "./SlotBoundary";
import { useEffect, useMemo, useState, type ReactNode } from "react";
import { useModuleSlot } from "./module-contributions";
import { tasksSlotFillers } from "./module-page-slots";
import {
  loadModule,
  useModuleStates,
  type TaskDetailSlotProps,
  type TasksPageSlotProps,
  type TasksSlot,
  type TasksSlotComponents,
} from "./module-host";

/** Whether any currently enabled module declares a filler for `slot` (triggers zero loads). */
export function useHasTasksSlot(slot: TasksSlot): boolean {
  return useModuleSlot(slot, moduleSlots[slot], tasksSlotFillers).length > 0;
}

/** Enabled module components for a Tasks slot; loads missing modules lazily only while `active` is true. */
export function useTasksSlot<S extends TasksSlot>(
  slot: S,
  active = true,
): {
  fillers: { id: string; Component: NonNullable<TasksSlotComponents[S]> }[];
  pending: boolean;
  hasEnabled: boolean;
} {
  const states = useModuleStates();
  const [failedIds, setFailedIds] = useState<ReadonlySet<string>>(() => new Set());
  const all = useModuleSlot(slot, moduleSlots[slot], tasksSlotFillers<S>, active);
  const missing = all
    .filter((f) => !f.Component && !failedIds.has(f.id))
    .map((f) => f.id)
    .join(",");

  useEffect(() => {
    if (!active || !missing) return;
    let live = true;
    for (const id of missing.split(",")) {
      loadModule(id).catch((e: unknown) => {
        console.error(`module "${id}" could not load`, e);
        if (!live) return;
        setFailedIds((prev) => {
          if (prev.has(id)) return prev;
          const next = new Set(prev);
          next.add(id);
          return next;
        });
      });
    }
    return () => {
      live = false;
    };
  }, [active, missing]);

  // Clear load failure memory if a module's state changes (for example, re-enabled after toggling).
  useEffect(() => {
    setFailedIds((prev) => (prev.size ? new Set() : prev));
  }, [states]);

  const fillers = useMemo(
    () =>
      all.filter(
        (f): f is typeof f & { Component: NonNullable<TasksSlotComponents[S]> } => Boolean(f.Component),
      ),
    [all],
  );
  const pending = active && all.some((f) => !f.Component && !failedIds.has(f.id));
  return { fillers, pending, hasEnabled: all.length > 0 };
}

/** `tasks.page` outlet: draws the first enabled module's page view when active, falling back cleanly to Core. */
export function TasksPageSlot({
  active = true,
  fallback,
  loadingFallback,
  ...props
}: TasksPageSlotProps & {
  active?: boolean;
  fallback: ReactNode;
  loadingFallback?: ReactNode;
}) {
  const { fillers, pending } = useTasksSlot("tasks.page", active);
  if (!active) return <>{fallback}</>;
  const first = fillers[0];
  if (first) {
    const Part = first.Component;
    return (
      <SlotBoundary id={first.id} fallback={fallback}>
        <Part {...props} />
      </SlotBoundary>
    );
  }
  if (pending && loadingFallback !== undefined) return <>{loadingFallback}</>;
  return <>{fallback}</>;
}

/** `tasks.detail` outlet: draws lightweight context sections contributed by enabled modules inside `TaskDetailView`. */
export function TaskDetailSlot(props: TaskDetailSlotProps) {
  const { fillers } = useTasksSlot("tasks.detail", true);
  if (fillers.length === 0) return null;
  return (
    <>
      {fillers.map(({ id, Component: Part }) => (
        <SlotBoundary key={id} id={id} fallback={null}>
          <Part {...props} />
        </SlotBoundary>
      ))}
    </>
  );
}
