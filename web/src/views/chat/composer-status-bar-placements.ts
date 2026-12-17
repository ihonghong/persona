import type { ShellContribution } from "../../core/ui-contracts";
import type { UIPlacementVisibility } from "../../lib/ui-placements-wire";

type Status = Extract<ShellContribution, { role: "status-bar"; region: "core/composer.status-bar" }>;

export const COMPOSER_STATUS_BAR_REGION = "core/composer.status-bar" satisfies Status["region"];

export const COMPOSER_STATUS_SOURCE = "core/composer.status-source" satisfies Status["id"];
export const COMPOSER_STATUS_WORKSPACE = "core/composer.status-workspace" satisfies Status["id"];
export const COMPOSER_STATUS_QUOTA = "core/composer.status-quota" satisfies Status["id"];

export const composerStatusBarPlacementBinding = {
  region: COMPOSER_STATUS_BAR_REGION,
  entries: {
    [COMPOSER_STATUS_SOURCE]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [COMPOSER_STATUS_WORKSPACE]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [COMPOSER_STATUS_QUOTA]: { defaultVisibility: "pinned" as UIPlacementVisibility },
  },
} as const;

export type ComposerStatusBarEntryID = keyof typeof composerStatusBarPlacementBinding.entries;
