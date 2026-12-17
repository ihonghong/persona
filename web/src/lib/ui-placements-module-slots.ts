import type { ModuleBinding } from "../core/ui-contracts";

// Shipped page positions keep their fallback on a hub without a placement.
const launchPlacement = { region: "core/agents.launch-surface", id: "module/execution-pools/advanced.options" } as const satisfies ModuleBinding;
export const moduleSlots = {
  "advanced.options": launchPlacement,
  "models.computers": { region: "core/settings.web-shell", id: "module/execution-pools/models.computers" },
  "connectors.lark": { region: "core/settings.web-shell", id: "module/lark/connectors.lark" },
  "tasks.page": { region: "core/tasks.board-toolbar", id: "module/task-workspace/board-mode" },
  "tasks.detail": { region: "core/tasks.detail-content", id: "module/task-workspace/tasks.detail" },
} as const satisfies Record<string, ModuleBinding>;
