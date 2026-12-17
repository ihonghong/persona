// The assistant's cards in a reply's text (docs/assistant/assistant-views.md "Card identity"): where the ```persona-view blocks are and
// what each one's key is, by the same rules as the hub (sdk/go/wire/assistantblocks.go, the shared vectors in
// schema/extension/examples/assistant-text/fences.json): standalone CommonMark fences only (backticks or tildes, a
// longer outer fence, any case of the language, LF / CRLF / CR), an example inside another code block does not count,
// a block that does not read still takes its number, and one never closed shows its fallback only.
import { isObject } from "./extension-ui-read";

export interface AssistantBlock {
  /** The n-th persona-view block of the text, from 0; -1 for a persona-card block (not numbered). */
  index: number;
  start: number;
  end: number;
  language: string;
  raw: string;
  complete: boolean;
}

/** At most this many bytes of a card (AssistantViewMost). */
export const CARD_MOST = 64 << 10;
/** The most characters of a fallback, a reply or an HTML bridge text. */
export const TEXT_MOST = 2000;

function fence(line: string): { char: string; n: number; info: string } | null {
  line = line.replace(/\n$/, "").replace(/\r$/, "");
  const spaces = line.length - line.replace(/^ +/, "").length;
  if (spaces > 3) return null;
  line = line.slice(spaces);
  if (line.length < 3 || (line[0] !== "`" && line[0] !== "~")) return null;
  const char = line[0];
  let n = 0;
  while (n < line.length && line[n] === char) n++;
  if (n < 3) return null;
  let info = line.slice(n).trim();
  if (char === "`" && info.includes("`")) return null;
  const first = info.split(/\s+/).filter(Boolean)[0];
  if (first) info = first;
  return { char, n, info: info.toLowerCase() };
}

/** The persona-view and persona-card blocks of a text, in order (AssistantViewBlocks). */
export function assistantBlocks(text: string): AssistantBlock[] {
  const out: AssistantBlock[] = [];
  let char = "";
  let length = 0;
  let start = 0;
  let content = 0;
  let index = 0;
  let language = "";
  let position = 0;
  const lineEnding = /[\r\n]/g;
  const card = (l: string) => l === "persona-view" || l === "persona-card";
  while (position < text.length) {
    let end = text.length;
    lineEnding.lastIndex = position;
    const m = lineEnding.exec(text);
    if (m) {
      end = m.index + 1;
      if (text[end - 1] === "\r" && end < text.length && text[end] === "\n") end++;
    }
    const line = text.slice(position, end);
    const f = fence(line);
    if (!char) {
      if (f) [char, length, language, start, content] = [f.char, f.n, f.info, position, position + line.length];
    } else if (f && f.char === char && f.n >= length && f.info === "") {
      if (card(language)) {
        const ordinal = language === "persona-view" ? index++ : -1;
        out.push({ index: ordinal, start, end: position + line.length, language, raw: text.slice(content, position), complete: true });
      }
      char = "";
    }
    position += line.length;
  }
  if (char && card(language)) out.push({ index: language === "persona-view" ? index : -1, start, end: text.length, language, raw: text.slice(content), complete: false });
  return out;
}

/** A card's plain-text fallback, when there is one under the exact field name (never HTML or raw JSON). */
export function cardFallback(raw: unknown): string {
  if (!isObject(raw) || typeof raw.fallback !== "string") return "";
  return raw.fallback.trim().slice(0, TEXT_MOST);
}

/** The wire limit is in bytes. Only encode text whose UTF-16 length leaves the answer uncertain. */
export function cardTooLarge(code: string): boolean {
  return code.length > CARD_MOST || (code.length * 3 > CARD_MOST && new TextEncoder().encode(code).length > CARD_MOST);
}

/** Recover a complete top-level fallback before a malformed or oversized payload, as the hub does for summaries. */
export function recoverCardFallback(code: string): string {
  // Allow a fully escaped 2,000-character string plus leading fields. Never examine the full payload here.
  const prefix = code.slice(0, 16_384);
  const token = /[ \t\r\n]*("(?:[^"\\]|\\[\s\S])*"|[{}[\]:,]|[^"{}[\]:,\s]+)/y;
  const next = () => token.exec(prefix)?.[1];
  if (next() !== "{") return "";
  try {
    for (let key = next(); key?.startsWith('"') && next() === ":"; key = next()) {
      const start = token.lastIndex;
      // Find the end of this value without looking for keys inside a string or nested object.
      let depth = 0;
      for (let value = next(); value; value = next()) {
        if (value === "{" || value === "[") depth++;
        if (value === "}" || value === "]") depth--;
        if (depth <= 0) break;
      }
      const value: unknown = JSON.parse(prefix.slice(start, token.lastIndex));
      if (JSON.parse(key) === "fallback" && typeof value === "string") {
        const fallback = value.trim().slice(0, TEXT_MOST);
        if (fallback) return fallback;
      }
      if (next() !== ",") break;
    }
  } catch {
    // The prefix ended mid-value or the JSON broke before a fallback could be read.
  }
  return "";
}

/** A card's readable text while it cannot be drawn, including the title of a legacy card. */
export function assistantCardSummary(language: string, code: string): string {
  if (cardTooLarge(code)) return recoverCardFallback(code);
  try {
    const raw: unknown = JSON.parse(code);
    const title = language === "persona-card" && isObject(raw) && typeof raw.title === "string" ? raw.title.trim().slice(0, TEXT_MOST) : "";
    return title || cardFallback(raw);
  } catch {
    return recoverCardFallback(code);
  }
}

/** Replace card fences with their readable text. Keep the surrounding lines intact. */
export function assistantCardText(markdown: string, unavailable = ""): string {
  if (!/persona-(?:view|card)/i.test(markdown)) return markdown;
  let out = "";
  let at = 0;
  for (const block of assistantBlocks(markdown)) {
    const lineEnd = /(?:\r\n|\r|\n)$/.exec(markdown.slice(block.end - 2, block.end))?.[0] ?? "";
    const summary = assistantCardSummary(block.language, block.raw) || (block.complete ? unavailable : "");
    out += markdown.slice(at, block.start) + summary + lineEnd;
    at = block.end;
  }
  return out + markdown.slice(at);
}
