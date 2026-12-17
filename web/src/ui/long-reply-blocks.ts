// Top-level block split for an oversized finished reply: the streaming splitter's blocks (fences, lists, quotes,
// tables, HTML, math and definitions stay whole), reused so the long-reply reader virtualizes at the same boundaries
// as Android's long-reply reader. Pure text work: no virtualizer import here.
import type { VirtualBlock } from "../views/chat/virtual/VirtualBlockList";
import { longMarkdownBlocks } from "./stream/chunks";

export function estimateVirtualBlock(content: string): number {
  // Rough first-pass height: prose wraps about 70 characters per line at the chat's body size; code is a little denser.
  const lines = Math.max(1, Math.ceil(content.length / 70));
  const fenced = content.includes("```") || content.includes("~~~");
  return Math.max(28, Math.ceil((fenced ? lines * 20 : lines * 25) + 16));
}

export function splitVirtualMarkdownBlocks(text: string): { blocks: VirtualBlock[]; contents: string[] } | null {
  // Top-level blocks from the shared streaming splitter (fences, lists, quotes, tables, HTML, math and definitions stay
  // whole). A single top-level block stays on the normal rich path below.
  const { blocks: scanned, definitions, needsDocument } = longMarkdownBlocks(text, 32_768);
  // Nested or multiline definitions and footnote backlinks need document-wide resolution.
  if (needsDocument || scanned.length < 2) return null;
  const prefix = definitions.length ? definitions.join("\n") + "\n\n" : "";
  const blocks: VirtualBlock[] = [];
  const contents: string[] = [];
  for (let i = 0; i < scanned.length; i++) {
    const block = scanned[i]!;
    let end = block.end;
    // Keep picture runs in a single parse so the image plugin can group adjacent paragraphs.
    // Inspect only the boundary lines. Prose containing inline images still gets its own slots.
    while (i + 1 < scanned.length) {
      const last = text.slice(scanned[i]!.start, end).trimEnd();
      if (!last.slice(last.lastIndexOf("\n") + 1).trimStart().startsWith("![")) break;
      const next = scanned[i + 1]!;
      if (!text.slice(next.start, next.end).trimStart().startsWith("![")) break;
      end = next.end;
      i++;
    }
    const raw = text.slice(block.start, end);
    if (!raw.trim()) continue;
    // Reference definitions are collected in document order by longMarkdownBlocks; a block that uses them gets the
    // definitions prefixed so it renders the same as it did inside the whole document.
    const content = prefix && raw.includes("[") && !raw.startsWith(prefix) ? prefix + raw : raw;
    blocks.push({ key: String(block.start), start: block.start, estimate: estimateVirtualBlock(content) });
    contents.push(content);
  }
  return blocks.length >= 2 ? { blocks, contents } : null;
}
