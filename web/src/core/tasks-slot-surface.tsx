// The stable Tasks slot surface the Core tasks pages consume. The slot hosts (./TasksSlots) own module loading and
// contribution state and are protected shell machinery; pages read them through this injectable surface instead of
// importing the *Slots host directly. The default binding is the real implementation; tests that mock ./TasksSlots
// replace the same module the binding reads.
import { createContext, useContext } from "react";
import { TaskDetailSlot, TasksPageSlot, useHasTasksSlot, useTasksSlot } from "./TasksSlots";

export interface TasksSlotSurface {
  TasksPageSlot: typeof TasksPageSlot;
  TaskDetailSlot: typeof TaskDetailSlot;
  useTasksSlot: typeof useTasksSlot;
  useHasTasksSlot: typeof useHasTasksSlot;
}

const DEFAULT_TASKS_SLOTS: TasksSlotSurface = {
  TasksPageSlot,
  TaskDetailSlot,
  useTasksSlot,
  useHasTasksSlot,
};

const TasksSlotContext = createContext<TasksSlotSurface>(DEFAULT_TASKS_SLOTS);

export function TasksSlotSurfaceProvider({ value, children }: { value?: Partial<TasksSlotSurface>; children: React.ReactNode }) {
  return <TasksSlotContext.Provider value={{ ...DEFAULT_TASKS_SLOTS, ...value }}>{children}</TasksSlotContext.Provider>;
}

export function useTasksSlotSurface(): TasksSlotSurface {
  return useContext(TasksSlotContext);
}
