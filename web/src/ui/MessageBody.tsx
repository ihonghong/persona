import type { Ref } from "react";
import { MarkdownOnDemand } from "./MarkdownOnDemand";

/** Keep the measured answer and its Markdown together. Actions and card ownership live in the transcript. */
export function MessageBody({ ref, text, mid, cwd, itemId, fingerprint, live, fade, virtualSessionKey, virtualSegmentKey, virtualFoldState }: {
  ref: Ref<HTMLDivElement>;
  text: string;
  mid?: string;
  cwd?: string;
  itemId?: string;
  fingerprint?: string;
  live: boolean;
  fade?: boolean;
  /** Owning conversation, segment identity and fold state for block-level virtualization of an oversized finished reply. */
  virtualSessionKey?: string;
  virtualSegmentKey?: string;
  virtualFoldState?: string;
}) {
  return (
    <div ref={ref} className="[&_.prose-j]:text-[length:var(--chat-body)]! [&_.prose-j]:leading-[1.6]!" data-answer={live ? "streaming" : true} data-source-fingerprint={fingerprint} data-items={itemId}>
      <MarkdownOnDemand text={text} mid={mid} cwd={cwd} replyItem={itemId} streaming={live || undefined} fade={fade || undefined} lineBreaks
        virtualSessionKey={virtualSessionKey} virtualSegmentKey={virtualSegmentKey} virtualFoldState={virtualFoldState} />
    </div>
  );
}
