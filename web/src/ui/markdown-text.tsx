import type { Ref } from "react";
import { t } from "../i18n";
import { assistantCardText } from "../lib/assistant-card-text";

/** Readable text while the renderer loads, or for a block that is too long to parse. */
export function MarkdownText({ text, small, compact, ref }: { text: string; small?: boolean; compact?: boolean; ref?: Ref<HTMLDivElement> }) {
  return <div ref={ref} className={`prose-j whitespace-pre-wrap break-words select-text ${small ? "prose-sm" : ""} ${compact ? "prose-compact" : ""}`}>{assistantCardText(text, t("ui-assistantcard.unavailable"))}</div>;
}
