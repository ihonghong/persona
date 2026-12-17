import { memo, useEffect, useId, useMemo, useRef } from "react";
import { t } from "../../i18n";
import { lineItemIds } from "../../lib/chat-search";
import type { FeedItem } from "../../lib/feed";
import { clock } from "../../lib/format";
import { distinctReviewSources, parseInternalCardReview } from "../../lib/internal-card-review";
import type { BackgroundFoldCategory } from "../../lib/main-chat-fold";
import type { ChatLine } from "../../lib/turns";
import type { Item } from "../../lib/types";
import { DisclosureBody, DisclosureHeader } from "../../ui/DisclosureSection";
import { StatusMark } from "../../ui/StatusMark";
import type { BackgroundFoldLine, FoldGroupLines, InternalReviewLine } from "../assistant/Handoff";
import { FeedLineView } from "../assistant/Tasks";
import { useChatContext } from "./chat-context";
import { useExpanded } from "./expanded";
import { ChatLineView } from "./Lines";
import { useReveal } from "./search-reveal";

const CATEGORY_KEY: Record<BackgroundFoldCategory, string> = {
  supervision: "chat-lines.bg_cat_supervision",
  conversation: "chat-lines.bg_cat_conversation",
  patrol: "chat-lines.bg_cat_patrol",
  scheduled_task: "chat-lines.bg_cat_scheduled_task",
  extension: "chat-lines.bg_cat_extension",
  notice: "chat-lines.bg_cat_notice",
};
const CATEGORY_ORDER = Object.keys(CATEGORY_KEY) as BackgroundFoldCategory[];

function lineLastTs(line: ChatLine): string | undefined {
  if (line.kind === "supervision") return line.lines.reduceRight<string | undefined>((found, child) => found ?? lineLastTs(child), undefined) ?? line.start;
  if (line.kind === "segment") return line.seg.answer?.ts ?? line.seg.end ?? line.seg.user?.ts ?? line.seg.start;
  return line.kind === "recaps" ? line.items.at(-1)?.ts : line.item.ts;
}

function latestGroupTime(lines: FoldGroupLines, feedByLine?: ReadonlyMap<string, readonly FeedItem[]>): string {
  let bestTs: string | undefined;
  let bestMs = -Infinity;
  const consider = (ts?: string) => {
    const ms = ts ? Date.parse(ts) : NaN;
    if (Number.isFinite(ms) && ms >= bestMs) { bestMs = ms; bestTs = ts; }
  };
  for (const line of lines) {
    consider(lineLastTs(line));
    feedByLine?.get(line.id)?.forEach((item) => consider(item.at));
  }
  return clock(bestTs);
}

/** One restrained summary phrase for a contiguous inline group of folded main-chat background rounds. */
export function summarizeBackgroundGroup(lines: readonly BackgroundFoldLine[]): string {
  const count = lines.length;
  if (lines.some((line) => line.live)) return t("chat-lines.bg_group_running", { count });
  if (count === 1) return t("chat-lines.bg_group_single", { kind: t(CATEGORY_KEY[lines[0]!.foldCategory]) });
  const counts = new Map<BackgroundFoldCategory, number>();
  for (const line of lines) counts.set(line.foldCategory, (counts.get(line.foldCategory) ?? 0) + 1);
  const breakdown = CATEGORY_ORDER
    .filter((cat) => counts.has(cat))
    .map((cat) => t("chat-lines.bg_group_part", { kind: t(CATEGORY_KEY[cat]), count: counts.get(cat)! }))
    .join(" · ");
  return t("chat-lines.bg_group_many", { count, breakdown });
}

/** One restrained summary for a consecutive run of completed internal card reviews. A single shared source names it;
 *  a mixed run stays a concise count. */
export function summarizeReviewGroup(lines: readonly InternalReviewLine[]): string {
  const reviews = lines
    .map((line) => parseInternalCardReview(line.seg.user))
    .filter((r): r is NonNullable<typeof r> => r !== null);
  const sources = distinctReviewSources(reviews);
  const count = lines.length;
  if (sources.length === 1) return t("chat-delegate.review_group_same", { count, source: sources[0]! });
  return t("chat-delegate.review_group_mixed", { count });
}

/** Summary for any homogeneous inline fold group: classified background rounds or card-review segments. */
export function summarizeFoldGroup(lines: FoldGroupLines): string {
  // Groups are homogeneous by construction (Handoff enforces one kind per run).
  if (lines[0]?.kind === "segment") return summarizeReviewGroup(lines as readonly InternalReviewLine[]);
  return summarizeBackgroundGroup(lines as readonly BackgroundFoldLine[]);
}

/** Restrained inline fold bar for consecutive main-chat background rounds; opens lazily in place to the real renderers. */
export const BackgroundFoldGroup = memo(function BackgroundFoldGroup({
  id, lines, feedByLine, mid, sid, expandFold, streamingFor, latestReplyId, dockTurnClock, liveLabel,
}: {
  id: string; lines: FoldGroupLines; feedByLine?: ReadonlyMap<string, readonly FeedItem[]>;
  mid: string; sid: string; expandFold: (f: Item) => Promise<boolean | void>;
  streamingFor?: (line: ChatLine) => string | undefined; latestReplyId?: string; dockTurnClock?: boolean; liveLabel?: string;
}) {
  const { scope } = useChatContext();
  const stateKey = `${scope}bg-group:${id}`;
  const [open, setOpen] = useExpanded(stateKey);
  const bodyId = useId();
  const live = lines.some((line) => line.live);
  const itemIds = useMemo(() => lines.flatMap(lineItemIds), [lines]);
  // Guard reveal undo callbacks against unmount and scope/id ABA switches.
  const activeRef = useRef({ key: "", gen: 0 });
  useEffect(() => {
    const gen = activeRef.current.gen + 1;
    activeRef.current = { key: stateKey, gen };
    return () => { activeRef.current = { key: "", gen: gen + 1 }; };
  }, [stateKey]);
  useReveal(scope, itemIds, () => {
    if (open) return;
    const { key, gen } = activeRef.current;
    if (key !== stateKey) return;
    setOpen(true);
    return () => { if (activeRef.current.key === key && activeRef.current.gen === gen) setOpen(false); };
  });
  const summary = useMemo(() => summarizeFoldGroup(lines), [lines]);
  const timeLabel = useMemo(() => latestGroupTime(lines, feedByLine), [lines, feedByLine]);
  return (
    <section className="flex min-w-0 flex-col" data-background-fold-group={id} data-background-fold-count={lines.length} data-background-fold-live={live ? "true" : "false"} data-background-fold-state={open ? "expanded" : "collapsed"}>
      <DisclosureHeader open={open} onToggle={() => setOpen((o) => !o)} chevron="end" chevronSize={14} controls={open ? bodyId : undefined} testId="background-fold-toggle"
        className="touch-hit flex w-full min-w-0 items-center gap-2 rounded-control py-1 text-[length:var(--chat-secondary)] text-ink-3 transition-colors hover:text-ink-2 focus-visible:outline-2 focus-visible:outline-accent motion-reduce:transition-none pointer-coarse:min-h-11">
        {live && <StatusMark state="working" size="sm" label={false} />}
        <span className="min-w-0 flex-1 truncate">{summary}</span>
        {timeLabel && <span className="ml-auto shrink-0 tabular-nums text-ink-3">{timeLabel}</span>}
      </DisclosureHeader>
      <DisclosureBody open={open} lazy id={bodyId} className="mt-1 flex min-w-0 flex-col border-l-2 border-tool-rail pl-2">
        <div className="flex min-w-0 flex-col gap-1" data-background-fold-body>
          {lines.map((line) => (
            <div key={line.id} className="flex min-w-0 flex-col gap-2" data-background-fold-item={line.id}>
              <ChatLineView line={line} mid={mid} sid={sid} streaming={streamingFor?.(line)} expandFold={expandFold} assistant latestReplyId={latestReplyId}
                dockTurnClock={(line.live && dockTurnClock) || undefined} liveLabel={(line.live && liveLabel) || undefined} />
              {feedByLine?.get(line.id)?.map((item) => <div key={item.id} data-activity-feed={item.kind}><FeedLineView item={item} simplified /></div>)}
            </div>
          ))}
        </div>
      </DisclosureBody>
    </section>
  );
});
