// Segment height estimates shared by the chat's virtualizer (off-screen rows before they are measured) and
// SegmentView's first-draw --seg-est (used while the exchange is still outside the measured height cache).
import type { UserMessage } from "../../../lib/turns";
import type { WorkNode } from "../../../lib/work-groups";

/** A message longer than this many lines folds to ten of them (FOLDED), with "Expand" under it (the reference client's UserMessage). */
export const BUBBLE_MAX_LINES = 14;
/** Before it is measured: about this many characters to a line of the 488 px bubble. */
const CHARS_PER_LINE = 30;
/** Characters to a line of a bubble narrower than any drawn (a phone's holds about 17 wide ones): a message within
 *  BUBBLE_MAX_LINES even there is short in any bubble, and is not measured. */
export const NARROWEST_CHARS = 10;

/** How many lines a message takes in its bubble, by its text (the bubble measures itself once drawn). */
export function bubbleLines(text: string, perLine = CHARS_PER_LINE): number {
  return text.split("\n").reduce((n, l) => n + Math.max(1, Math.ceil([...l].length / perLine)), 0);
}

/** ModelChangeDivider's height as drawn (Chrome, 2026-11-12): its 8 px above and below, the chip's 4 px padding, 1 px
 *  border and 16.5 px line (11 px text, the inherited 1.5). The exchange's 14 px gap comes on top. */
export const MODEL_DIVIDER_HEIGHT = 42.5;
/** EngineSwitchDivider's height folded: the model change divider's row (the same 8 px above and below, and a chip of the
 *  same padding, border and 16.5 px line; its 12 px icons are shorter than the line). The handoff opened adds its own
 *  once drawn. */
export const ENGINE_DIVIDER_HEIGHT = MODEL_DIVIDER_HEIGHT;
/** Compact tool view card height estimate before a deferred turn mounts. */
export const TOOL_VIEW_HEIGHT = 244;
/** A promoted source's collapsed row before it mounts: card padding and the inline disclosure. */
const PROMOTED_RELAY_SOURCE_HEIGHT = 40;

/** A finished exchange's height in px before it is first drawn, by its text the way bubbleLines counts it: its bubble
 *  (folded past BUBBLE_MAX_LINES), its words at 2.5 times the bubble's characters to a line (the column is wider, and
 *  Markdown's short and blank lines take less than a line), a row for each other block, and the model change divider
 *  when it has one (`modelChange`), the engine switch divider folded likewise (`engineSwitch`). Once drawn it keeps
 *  its own measured height in the virtualizer's height cache. */
export function segmentHeight(user: UserMessage | undefined, nodes: WorkNode[], modelChange = false, engineSwitch = false, toolViews = 0): number {
  // gap: the exchange's blocks stand 14 px apart (`gap-3.5`, cindy's msg-stream-items)
  const line = 24, gap = 14, row = 28;
  const lines = user && !user.promotedRelay ? bubbleLines(user.text) : 0;
  let h = user ? (user.promotedRelay ? PROMOTED_RELAY_SOURCE_HEIGHT : (lines > BUBBLE_MAX_LINES ? 10 : lines) * line + 20 + (user.images.length ? 102 : 0)) : 0;
  for (const n of nodes) h += n.kind === "step" && n.step.kind === "text" ? bubbleLines(n.step.item.text ?? "", CHARS_PER_LINE * 2.5) * line : row;
  if (modelChange) h += MODEL_DIVIDER_HEIGHT;
  if (engineSwitch) h += ENGINE_DIVIDER_HEIGHT;
  if (toolViews > 0) h += toolViews * TOOL_VIEW_HEIGHT + Math.max(0, toolViews - 1) * 8;
  return Math.round(h + gap * Math.max(0, nodes.length + (user ? 1 : 0) + (modelChange ? 1 : 0) + (engineSwitch ? 1 : 0) + (toolViews > 0 ? 1 : 0) - 1));
}
