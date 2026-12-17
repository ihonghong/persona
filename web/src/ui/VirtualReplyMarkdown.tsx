// Block-level virtualization for an oversized finished reply (loaded on demand by Markdown.tsx only past
// LONG_REPLY_BLOCK_VIRTUALIZE_CHARS, so neither this nor @tanstack/react-virtual is part of the Markdown chunk).
// The full reply remains one Answer with one set of message actions; only blocks near the viewport are mounted, while
// pinned blocks (selection, focus, open menu/form) and the measured-height cache keep the reply's height and reading
// position stable.
import { useMemo, type ReactNode } from "react";
import { MarkdownPartStart } from "./markdown-context";
import { splitVirtualMarkdownBlocks } from "./long-reply-blocks";
import { VirtualBlockList } from "../views/chat/virtual/VirtualBlockList";

export default function VirtualReplyMarkdown({ text, sessionKey, segmentIdentity, foldState, render }: {
  text: string;
  sessionKey: string;
  segmentIdentity: string;
  foldState?: string;
  render: (content: string, fade: boolean) => ReactNode;
}) {
  const split = useMemo(() => splitVirtualMarkdownBlocks(text), [text]);
  const part = (content: string, start: number) => (
    <MarkdownPartStart.Provider value={start}>{render(content, false)}</MarkdownPartStart.Provider>
  );
  if (!split) return part(text, 0);
  return (
    <VirtualBlockList
      sessionKey={sessionKey}
      segmentIdentity={segmentIdentity}
      foldState={foldState}
      blocks={split.blocks}
      renderBlock={(index) => part(split.contents[index]!, split.blocks[index]!.start)}
    />
  );
}
