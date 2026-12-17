// Card identity and validation for the interactive renderer. Plain message text only needs the fence scanner and summaries.
import { assistantBlocks, cardFallback, cardTooLarge, recoverCardFallback, type AssistantBlock } from "./assistant-card-text";
import { isObject, openTarget } from "./assistant-card-actions";
import { KNOWN_ITEMS } from "./extension-ui-known-items";
import { isForbiddenProtoKey, SET_ACTION_KEYS_MOST, validateDataModel, validateExprNode } from "./view-expr";

export { cardReply, openTarget, requiresOpenConfirmation, type CardReply, type OpenTarget } from "./assistant-card-actions";

export { assistantBlocks, assistantCardSummary, assistantCardText, CARD_MOST, cardFallback, cardTooLarge, TEXT_MOST, type AssistantBlock } from "./assistant-card-text";

/** At most this many named pages (AssistantPagesMost). */
export const PAGES_MOST = 8;

/** A text block's key: `<item id>/<n>` (AssistantBlockKey). Opaque past here: never split on / or #. */
export const blockKey = (itemId: string, index: number) => `${itemId}/${index}`;

/** The same JSON, whatever its spacing: how a rendered block is told apart from the others of its text. */
export function sameJSON(a: string, b: string): boolean {
  try {
    return JSON.stringify(JSON.parse(a)) === JSON.stringify(JSON.parse(b));
  } catch {
    return false;
  }
}

/**
 * Which numbered block of `text` a drawn code block is: the one with the same JSON. Undefined when none or more than
 * one is (a block nested in a list, two identical cards): it is drawn, but no answer is kept for it.
 */
export function blockOf(text: string, code: string): AssistantBlock | undefined {
  if (cardTooLarge(code)) return undefined;
  const found = assistantBlocks(text).filter((b) => b.language === "persona-view" && !cardTooLarge(b.raw) && sameJSON(b.raw, code));
  return found.length === 1 ? found[0] : undefined;
}

/** The JSON a card is, read and held to the hub's rules, or why it is not one (it then shows its fallback). */
export function checkCard(code: string): { raw: Record<string, unknown> } | { problem: string; fallback: string } {
  if (cardTooLarge(code)) return { problem: "too_large", fallback: recoverCardFallback(code) };
  let raw: unknown;
  try {
    raw = JSON.parse(code);
  } catch {
    return { problem: "json", fallback: recoverCardFallback(code) };
  }
  const fallback = cardFallback(raw);
  if (!isObject(raw)) return { problem: "object", fallback };
  if (!fallback) return { problem: "fallback", fallback };
  if (typeof raw.type === "string") {
    const { fallback: fb, ...item } = raw;
    raw = { fallback: fb, sections: [{ items: [item] }] };
  }
  const view = raw as Record<string, unknown>;
  if (!Array.isArray(view.sections)) return { problem: "sections", fallback };
  if (view.model !== undefined) {
    const modelCheck = validateDataModel(view.model);
    if (!modelCheck.ok) return { problem: "model", fallback };
  }
  const pages = isObject(view.pages) ? view.pages : {};
  if (Object.keys(pages).length > PAGES_MOST) return { problem: "pages", fallback };
  const ids = new Set<string>();
  const check = (page: unknown, root: boolean): string => {
    if (!isObject(page)) return "page";
    if (!root && page.pages !== undefined) return "nested_pages";
    for (const s of Array.isArray(page.sections) ? page.sections : []) {
      for (const it of isObject(s) && Array.isArray(s.items) ? s.items : []) {
        if (!isObject(it)) continue;
        if (it.type === "field" && it.kind === "secret") return "secret";
        for (const a of [it.action, isObject(it.button) ? it.button.action : undefined]) {
          if (!isObject(a)) continue;
          if (typeof a.id !== "string" || !a.id || ids.has(a.id)) return "action_id";
          ids.add(a.id);
          const p = actionProblem(a, pages);
          if (p) return p;
        }
      }
    }
    return "";
  };
  const problem = check(view, true) || Object.values(pages).map((p) => check(p, false)).find(Boolean) || (cardKnown(view) ? "" : "component");
  return problem ? { problem, fallback } : { raw: view };
}

/** A component this web draws in a card (html shows its fallback); any other, the whole card shows its fallback, like the hub refuses it. */
const cardItem = (it: Record<string, unknown>) => typeof it.type === "string" && (it.type === "html" || KNOWN_ITEMS.includes(it.type));

/** Whether every component of a card (its pages too) is one this web draws: a live card from a newer hub may not be. */
export function cardKnown(raw: Record<string, unknown>): boolean {
  const pages = isObject(raw.pages) ? Object.values(raw.pages) : [];
  return [raw, ...pages].every((page) => {
    if (!isObject(page)) return true;
    if (typeof page.type === "string") return cardItem(page);
    const sections = Array.isArray(page.sections) ? page.sections : [];
    return sections.every((s) => !isObject(s) || !Array.isArray(s.items) || s.items.every((it) => !isObject(it) || cardItem(it)));
  });
}

/** checkAssistantAction: exactly one of reply, open, push (a root page), pop, or set (UI v14); submit only with reply; set cannot carry confirm or submit. */
function actionProblem(a: Record<string, unknown>, pages: Record<string, unknown>): string {
  const push = isObject(a.push) ? a.push : undefined;
  const setTarget = isObject(a.set) ? a.set : undefined;
  const kinds = [
    typeof a.reply === "string" && a.reply !== "",
    typeof a.open === "string" && a.open !== "",
    !!push,
    a.pop === true,
    !!setTarget,
  ].filter(Boolean).length;
  if (kinds !== 1) return "action_kind";
  if (a.submit === true && !a.reply) return "action_submit";
  if (setTarget) {
    if (a.confirm !== undefined && a.confirm !== "") return "action_set_confirm";
    const entries = Object.entries(setTarget);
    if (entries.length < 1 || entries.length > SET_ACTION_KEYS_MOST) return "action_set";
    for (const [k, v] of entries) {
      if (!k || isForbiddenProtoKey(k)) return "action_set";
      if (!validateExprNode(v).ok) return "action_set";
    }
  }
  if (typeof a.reply === "string" && a.reply && !a.reply.trim()) return "action_reply";
  if (typeof a.open === "string" && a.open && openProblem(a.open)) return "action_open";
  if (push && (typeof push.page !== "string" || !push.page || push.ui || push.state || !(push.page in pages))) return "action_push";
  return "";
}

/** Why `target` may not be opened ("" it may). */
export function openProblem(target: string): string {
  return openTarget(target) ? "" : "open";
}
