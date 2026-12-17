import type * as TodoTriage from "./todo-triage";

/** The subset of today's triage the dev shadow compares against. */
export type TodoTriageModule = Pick<typeof TodoTriage, "triage" | "supersededFailedStarts" | "openMergePRs">;

let loader: (() => Promise<TodoTriageModule>) | null = null;

/** The shell (App) registers the first-screen triage module so the early-loading dev shadow can read it without
 *  importing App itself or splitting triage into the recorder's chunk. */
export function registerTodoTriageLoader(fn: () => Promise<TodoTriageModule>): () => void {
  loader = fn;
  return () => {
    if (loader === fn) loader = null;
  };
}

export function loadTodoTriage(): Promise<TodoTriageModule> {
  if (!loader) return Promise.reject(new Error("todo triage loader is not registered"));
  return loader();
}
