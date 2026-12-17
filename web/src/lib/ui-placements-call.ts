import type { ModuleBinding } from "../core/ui-contracts";

// Both composers start the same call and share its accessories.
export const callPlacement = { region: "core/composer.trailing-actions", id: "module/voice/call" } as const satisfies ModuleBinding;
