import type { ShellContribution } from "../../core/ui-contracts";
import { uIPlacementRegionID, type UIPlacementVisibility } from "../../lib/ui-placements-wire";

type Action = Extract<ShellContribution, { role: "composer"; region: "core/composer.actions" }>;

export const COMPOSER_ACTIONS_REGION = uIPlacementRegionID("core/composer.actions" satisfies Action["region"]);

export type ComposerActionEntryID = Action["id"];

export const COMPOSER_ACTIONS_DEFAULTS = {
  "core/composer.open-attachments": "pinned",
  "core/composer.model": "pinned",
  "module/voice/dictation": "pinned",
  "core/composer.context-meter": "pinned",
  "core/composer.attach-local": "more",
  "core/composer.attach-plan": "more",
  "core/composer.reference-file": "more",
  "core/composer.reference-session": "more",
  "core/composer.reference-skill": "more",
  "core/composer.permission-mode": "pinned",
  "core/composer.follow-up-mode": "hidden",
} as const satisfies Record<ComposerActionEntryID, UIPlacementVisibility>;

// The shipped order and menu membership come from the same binding as the defaults.
export const COMPOSER_ACTIONS_ENTRY_IDS = Object.keys(COMPOSER_ACTIONS_DEFAULTS) as readonly ComposerActionEntryID[];
export type ComposerPlusMenuEntryID = {
  [ID in ComposerActionEntryID]: typeof COMPOSER_ACTIONS_DEFAULTS[ID] extends "more" ? ID : never
}[ComposerActionEntryID];

export const composerActionsPlacementBinding = {
  region: "core/composer.actions" satisfies Action["region"],
  entries: COMPOSER_ACTIONS_DEFAULTS,
} as const;
