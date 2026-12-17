// Pure projection for assistant-private Composer Saved Prompts (`core/composer.saved-prompts`, #28869 Phase 2-c2).
// Only `saved-prompt/fill_draft/<prompt-id>` entries pinned for Web are projected, bound strictly to the active assistant.
import type { ShellProjection } from "../../core/ui-contracts";
import type { SavedPromptRowSnapshot } from "../../lib/saved-prompt-rows";
import type { PrivatePlacements } from "../../lib/ui-placements-client";
import { projectUIPlacements, webUIPlacementScope, type UIPlacementFormFactor } from "../../lib/ui-placements-projection";
import { uIPlacementID, uIPlacementRegionID, type UIPlacementID } from "../../lib/ui-placements-wire";

export const COMPOSER_SAVED_PROMPTS_REGION = uIPlacementRegionID("core/composer.saved-prompts");
export const SAVED_PROMPT_FILL_DRAFT_PREFIX = "saved-prompt/fill_draft/";

export interface PinnedSavedPromptEntry {
  placementId: UIPlacementID;
  promptId: string;
}

export interface PinnedSavedPromptAction extends PinnedSavedPromptEntry {
  /** Display name without leading slash. */
  name: string;
  /** Draft text from the same assistant's saved-prompts library (fill_draft only, never auto-sent). */
  text: string;
  /** Active assistant manager ID bound at projection time. */
  manager: string;
  /** Active assistant generation bound at projection time. */
  generation: number;
}

/** Extract the prompt ID from a `saved-prompt/fill_draft/<id>` placement ID; rejects any other action namespace. */
export function savedPromptIDFromPlacementID(id: string): string | null {
  if (!id.startsWith(SAVED_PROMPT_FILL_DRAFT_PREFIX)) return null;
  const promptId = id.slice(SAVED_PROMPT_FILL_DRAFT_PREFIX.length);
  return promptId && !promptId.includes("/") ? promptId : null;
}

export function savedPromptPlacementID(promptId: string): UIPlacementID {
  return uIPlacementID(`${SAVED_PROMPT_FILL_DRAFT_PREFIX}${promptId}`);
}

/** Project pinned Web `fill_draft` prompt IDs in region order, honoring any explicit region limit. */
export function projectPinnedComposerSavedPrompts(
  placements: PrivatePlacements | undefined,
  formFactor: UIPlacementFormFactor,
  activeManager: string,
): PinnedSavedPromptEntry[] {
  if (!placements || !activeManager) return [];
  if (placements.layout.owner.kind !== "assistant_private" || placements.layout.owner.manager_id !== activeManager) {
    return [];
  }
  const bucket: ShellProjection | undefined = projectUIPlacements(
    placements.layout,
    placements.recommendation,
    webUIPlacementScope(formFactor),
  ).find((item) => item.region_id === COMPOSER_SAVED_PROMPTS_REGION);
  if (!bucket?.entries?.length) return [];

  const pinned: PinnedSavedPromptEntry[] = [];
  for (const entry of bucket.entries) {
    if (entry.visibility !== "pinned" || !entry.binding?.hosts.includes("web")) continue;
    const promptId = savedPromptIDFromPlacementID(entry.id);
    if (!promptId) continue;
    pinned.push({ placementId: entry.id, promptId });
  }
  if (bucket.limit !== undefined && bucket.limit >= 0) {
    return pinned.slice(0, bucket.limit);
  }
  return pinned;
}

/** Resolve pinned quick actions against the same assistant's loaded saved-prompt catalog, dropping deleted prompts. */
export function resolvePinnedComposerSavedPrompts(
  projected: readonly PinnedSavedPromptEntry[], catalog: SavedPromptRowSnapshot, activeManager: string, generation: number,
): PinnedSavedPromptAction[] {
  if (!projected.length || catalog.manager !== activeManager || !catalog.rows.length) return [];

  const byKey = new Map(catalog.rows.map((row) => [row.key, row]));

  const actions: PinnedSavedPromptAction[] = [];
  for (const entry of projected) {
    const prompt = byKey.get(`saved:${entry.promptId}`);
    if (!prompt) continue;
    actions.push({
      ...entry,
      name: prompt.word.replace(/^\//, ""),
      text: prompt.text,
      manager: activeManager,
      generation,
    });
  }
  return actions;
}
