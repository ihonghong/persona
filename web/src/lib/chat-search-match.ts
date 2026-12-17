// Search in chat's matching (docs/web/web.md "Search in chat", Android ChatSearch.kt, parity N26): literal,
// case-insensitive matching over what is loaded of a chat (words, quoted contexts, thoughts, tool names, tool input and
// output, system events), newest first, at most SEARCH_LIMIT hits. What of an item is searched is the shared rule of
// spec/fixtures/chat-search: what the chat can show, never a hidden tag (#6281). Loaded with the search panel only.
import { assistantCardText } from "./assistant-card-text";
import { cardReply } from "./assistant-card-actions";
import type { ChatSearchHit, ChatSearchResults, SearchCategory } from "./chat-search";
import { injectedOf } from "./injected";
import type { Item } from "./types";
import { parseUserText, sortItems } from "./turns";

export const SEARCH_LIMIT = 100;
/** How much of the text shows before and after the first match. */
const BEFORE = 45;
const AFTER = 110;

/** Every string in a tool's input, in order (keys are not searched). */
function strings(v: unknown): string[] {
  if (typeof v === "string") return [v];
  if (Array.isArray(v)) return v.flatMap(strings);
  if (v && typeof v === "object") return Object.values(v).flatMap(strings);
  return [];
}

/** What of an item is searched, and as what (spec/fixtures/chat-search): what the chat can show of it. */
export function searchFields(item: Item): [SearchCategory, string][] {
  const out: [SearchCategory, string][] = [];
  const add = (c: SearchCategory, text?: string) => text?.trim() && out.push([c, text]);
  switch (item.kind) {
    case "text": {
      if (item.role !== "user") {
        add("text", assistantCardText(item.text ?? ""));
        break;
      }
      // a message Persona wrote for the model: the line the chat shows of it (and what a scheduled task asks), never
      // its words for the model
      const injected = injectedOf(item);
      if (injected) {
        add("event", [injected.line, injected.detail].filter(Boolean).join("\n"));
        break;
      }
      // your messages: their words without the tags contexts, files, photos and a card's answer travel in; a quoted
      // context (its chip opens to it) and a file's name as shown
      const p = parseUserText(item.text ?? "");
      add("text", cardReply(p.text)?.text ?? p.text);
      for (const c of p.contexts) add("quoted", [c.title, c.text].filter(Boolean).join("\n"));
      for (const f of p.files) add("text", f.name);
      break;
    }
    case "thinking":
      add("thinking", item.text);
      break;
    case "tool_use":
      add("tool_input", item.text);
      add("tool_name", item.tool_name);
      add("tool_input", strings(item.tool_input).join("\n"));
      break;
    case "tool_result":
      add("tool_output", item.text);
      break;
    case "notice":
    case "recap":
      add("event", item.text);
      break;
    case "visualization":
      // the card's header is all of it the chat shows as words; the fragment's bytes are not searched
      add("event", item.visualization?.title);
      break;
    default:
      return out;
  }
  if (item.task) add("event", [item.task.title, item.task.detail, item.task.status].filter(Boolean).join("\n"));
  return out;
}

/** Case-insensitive matches of `lowNeedle` in `text`, returned as `[start, end]` UTF-16 spans in `text`. */
function matchRanges(text: string, lowNeedle: string, firstOnly = false): [number, number][] {
  const folded = text.toLowerCase();
  if (folded.length === text.length) {
    const at0 = folded.indexOf(lowNeedle);
    if (at0 < 0) return [];
    if (firstOnly) return [[at0, at0 + lowNeedle.length]];
    const out: [number, number][] = [];
    for (let at = at0; at >= 0; at = folded.indexOf(lowNeedle, at + lowNeedle.length)) out.push([at, at + lowNeedle.length]);
    return out;
  }
  const starts: number[] = [];
  const ends: number[] = [];
  let hay = "";
  const Segmenter = (Intl as { Segmenter?: typeof Intl.Segmenter }).Segmenter;
  if (Segmenter) {
    for (const { segment, index } of new Segmenter(undefined, { granularity: "grapheme" }).segment(text)) {
      const low = segment.toLowerCase();
      hay += low;
      for (let i = 0; i < low.length; i++) {
        starts.push(index);
        ends.push(index + segment.length);
      }
    }
  } else {
    for (let i = 0; i < text.length; ) {
      const part = String.fromCodePoint(text.codePointAt(i)!);
      const low = part.toLowerCase();
      hay += low;
      for (let j = 0; j < low.length; j++) {
        starts.push(i);
        ends.push(i + part.length);
      }
      i += part.length;
    }
  }
  const out: [number, number][] = [];
  let prevEnd = 0;
  for (let at = hay.indexOf(lowNeedle); at >= 0; at = hay.indexOf(lowNeedle, at + lowNeedle.length)) {
    const a = Math.max(prevEnd, starts[at]);
    const b = ends[at + lowNeedle.length - 1];
    if (b > a) {
      out.push([a, b]);
      if (firstOnly) return out;
      prevEnd = b;
    }
  }
  return out;
}

const isLow = (s: string, i: number) => {
  const c = s.charCodeAt(i);
  return c >= 0xdc00 && c <= 0xdfff;
};

const graphemeSegmenter = (() => {
  const Segmenter = (Intl as { Segmenter?: typeof Intl.Segmenter }).Segmenter;
  return Segmenter ? new Segmenter(undefined, { granularity: "grapheme" }) : null;
})();

const isPlainAscii = (c: number) => c >= 0x20 && c <= 0x7e;

/** True when UTF-16 offset `i` is guaranteed by UAX #29 to sit on a grapheme cluster boundary (assuming `\r` normalized). */
function isSafeGraphemeBreak(text: string, i: number): boolean {
  if (i <= 0 || i >= text.length) return true;
  const prev = text.charCodeAt(i - 1);
  const curr = text.charCodeAt(i);
  if (prev === 0x0a || curr === 0x0a) return true;
  return isPlainAscii(prev) && isPlainAscii(curr);
}

/** Snaps a snippet cut offset outward so multi-codepoint grapheme clusters are never split at an ellipsis. */
function snapGrapheme(text: string, idx: number, edge: "start" | "end"): number {
  if (idx <= 0 || idx >= text.length || isSafeGraphemeBreak(text, idx)) return idx;
  if (!graphemeSegmenter) {
    if (!isLow(text, idx)) return idx;
    return edge === "start" ? idx - 1 : idx + 1;
  }
  let lo = idx - 1;
  while (lo > 0 && !isSafeGraphemeBreak(text, lo)) lo--;
  let hi = idx + 1;
  while (hi < text.length && !isSafeGraphemeBreak(text, hi)) hi++;
  const rel = idx - lo;
  for (const { segment, index } of graphemeSegmenter.segment(text.slice(lo, hi))) {
    const segEnd = index + segment.length;
    if (rel === index) return idx;
    if (rel > index && rel < segEnd) return lo + (edge === "start" ? index : segEnd);
  }
  return idx;
}

export function searchChat(items: Item[], query: string): ChatSearchResults {
  const needle = query.replace(/\r\n?/g, "\n").trim();
  if (!needle) return { hits: [], truncated: false };
  const lowNeedle = needle.toLowerCase();
  const snippetNeedle = lowNeedle.replace(/\s*\n\s*/g, " ");
  const seen = new Set<string>();
  const hits: ChatSearchHit[] = [];
  const unique = new Map<string, Item>();
  for (const item of items) {
    // ChatView puts live items before cached fold steps: an exact duplicate keeps that first copy; a newer seq wins below.
    const key = `${item.id}\0${item.seq}`;
    if (!unique.has(key)) unique.set(key, item);
  }
  for (const item of sortItems([...unique.values()]).reverse()) {
    if (seen.has(item.id)) continue;
    seen.add(item.id);
    for (const [category, rawText] of searchFields(item)) {
      const text = rawText.includes("\r") ? rawText.replace(/\r\n?/g, "\n") : rawText;
      const [first] = matchRanges(text, lowNeedle, true);
      if (!first) continue;
      if (hits.length === SEARCH_LIMIT) return { hits, truncated: true };
      const start = snapGrapheme(text, Math.max(0, first[0] - BEFORE), "start");
      const end = snapGrapheme(text, Math.min(text.length, first[1] + AFTER), "end");
      const snippet = (start > 0 ? "…" : "") + text.slice(start, end).replace(/\s*\n\s*/g, " ") + (end < text.length ? "…" : "");
      const ranges = matchRanges(snippet, snippetNeedle);
      hits.push({ itemId: item.id, category, snippet, ranges });
    }
  }
  return { hits, truncated: false };
}

/** The hits by category, the categories in the order they first come. */
export function groupHits(hits: ChatSearchHit[]): [SearchCategory, ChatSearchHit[]][] {
  const groups = new Map<SearchCategory, ChatSearchHit[]>();
  for (const h of hits) groups.set(h.category, [...(groups.get(h.category) ?? []), h]);
  return [...groups];
}

/** The snippet cut at its matches: [text, matched] pieces. */
export function snippetParts(hit: ChatSearchHit): [string, boolean][] {
  const len = hit.snippet.length;
  const normalized: [number, number][] = [];
  for (const [rawA, rawB] of hit.ranges) {
    if (!Number.isFinite(rawA) || !Number.isFinite(rawB)) continue;
    const a = Math.max(0, Math.min(len, Math.trunc(rawA)));
    const b = Math.max(0, Math.min(len, Math.trunc(rawB)));
    if (b > a) normalized.push([a, b]);
  }
  normalized.sort((x, y) => x[0] - y[0] || x[1] - y[1]);
  const out: [string, boolean][] = [];
  let at = 0;
  for (const [a, b] of normalized) {
    const start = Math.max(at, a);
    if (b <= start) continue;
    if (start > at) out.push([hit.snippet.slice(at, start), false]);
    out.push([hit.snippet.slice(start, b), true]);
    at = b;
  }
  if (at < len) out.push([hit.snippet.slice(at), false]);
  return out;
}
