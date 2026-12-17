// A stored Health conversation in the default panel while its module is off. This is deliberately separate from
// ChatView: useTranscript's readOnly mode never subscribes as the visible writer, and no composer, pending-answer card,
// fork, rewind, rename, archive or delete action is mounted. Transcript rows and ChatSearch stay the real ones.
// A message link's `landAt` (`?at=`) lands through the same lib/land-message as the writer chat, read-only.
import { useEffect, useMemo, useRef, useState } from "react";
import { lineItemIds, lineOfItem, type ChatSearchHit } from "../../lib/chat-search";
import { useShownManager } from "../../lib/manager-choice";
import { SEARCH_PAGES } from "../../lib/chat-search-history";
import { ReadOnlyFileContext } from "../../lib/panel";
import { useStore } from "../../lib/store";
import { emptyTaskIndex } from "../../lib/tasks";
import { chatLines } from "../../lib/turns";
import { NO_WORKFLOW_CALLS } from "../../lib/workflow-reads";
import { Button, Loading, toast } from "../../ui/atoms";
import { conversationTitle } from "../assistant/conversations";
import { Empty } from "../assistant/parts";
import { ChatContext, collaborationRolesEnabled, type ChatContextValue } from "./chat-context";
import { ChatLineView } from "./Lines";
import { ReadOnlyHeader } from "./ReadOnlyHeader";
import { ChatSearch, type LoadOutcome } from "./ChatSearch";
import type { MessageView } from "./land-message";
import { useTranscript } from "./useTranscript";
import { t } from "../../i18n";

// The reader's own scroll or key press cancels an in-flight landing, as in the writer chat: it must not fight the
// reader to a message they already moved away from.
const CANCEL_EVENTS = ["wheel", "touchstart", "keydown", "pointerdown"] as const;

export function ReadOnlyChatView({ mid, sid, landAt, onToggleSidebar, headerActions }: { mid: string; sid: string; landAt?: string; onToggleSidebar: () => void; headerActions?: React.ReactNode }) {
  const session = useStore((s) => (s.sessions[mid] ?? []).find((x) => x.session_id === sid));
  const shownManager = useShownManager();
  const collaborationRoles = useStore((s) => collaborationRolesEnabled(s.assistant, session?.manager ?? s.machines.find((m) => m.id === mid)?.manager ?? shownManager));
  const tr = useTranscript(mid, sid, { assistant: true, readOnly: true, updatedAt: session?.updated_at, rev: session?.rev });
  const lines = useMemo(() => chatLines(tr.items, { collaborationRoles }), [tr.items, collaborationRoles]);
  const [search, setSearch] = useState({ open: false, query: "" });
  const scroller = useRef<HTMLDivElement>(null);
  // The same scope the writer chat would use for this conversation, so landing's fold opening (expanded.ts) and the
  // rows' open/closed state share one key and a folded target actually unfolds here.
  const chatScope = `${mid}/${sid}:`;
  const ctx = useMemo<ChatContextValue>(() => ({ tasks: emptyTaskIndex(), subagents: [], scope: chatScope, workflowCalls: NO_WORKFLOW_CALLS, collaborationRoles }), [chatScope, collaborationRoles]);
  // Without a pending message link the first page opens at its bottom; with one, no tail flash before the landing.
  const landing = useRef(0);
  const cancelled = useRef(false);
  const pendingLand = useRef(landAt);
  useEffect(() => {
    pendingLand.current = landAt;
  }, [mid, sid, landAt]);
  useEffect(() => {
    const el = scroller.current;
    if (el && tr.firstRead && !pendingLand.current) el.scrollTop = el.scrollHeight;
  }, [sid, tr.firstRead]);
  useEffect(() => {
    const el = scroller.current;
    if (!el) return;
    const cancel = () => { cancelled.current = true; };
    for (const ev of CANCEL_EVENTS) el.addEventListener(ev, cancel, { passive: true });
    return () => {
      for (const ev of CANCEL_EVENTS) el.removeEventListener(ev, cancel);
    };
  }, []);
  // The landing reads the latest transcript and lines through refs, so paging an earlier page in does not restart it.
  const trNow = useRef(tr);
  trNow.current = tr;
  const linesNow = useRef(lines);
  linesNow.current = lines;
  const messageView = useMemo<MessageView>(() => ({
    scope: chatScope,
    transcript: () => trNow.current,
    lineFor: (id) => lineOfItem(linesNow.current, trNow.current.items, id),
    beginSeek: () => scroller.current,
    land: (row, sc) => {
      // A row taller than the viewport aligns to its top instead of centering its middle past the viewport.
      const tall = row.getBoundingClientRect().height > sc.clientHeight;
      row.scrollIntoView({ block: tall ? "start" : "center" });
    },
  }), [chatScope]);
  // `?at=` on the archive's address: once the first page is in, land on that message; one further up is paged back
  // for, across the same bounded history the in-chat search uses. Unmounting, another conversation, another target
  // or the reader scrolling cancels the landing.
  useEffect(() => {
    const target = pendingLand.current;
    if (!target || tr.loading || !tr.firstRead) return;
    pendingLand.current = undefined;
    cancelled.current = false;
    const gen = ++landing.current;
    const current = () => landing.current === gen && !cancelled.current;
    let pages = 0;
    void import("./land-message").then(
      ({ landMessage }) => landMessage({
        target, mid, sid, view: messageView, fromLink: true, current,
        loadEarlier: async (stop) => {
          while (!stop() && pages < SEARCH_PAGES && trNow.current.hasMore) {
            const read = await trNow.current.loadEarlier({ waitForRetry: true });
            if (!read) break;
            pages++;
          }
        },
      }),
      () => {
        if (current()) toast(t("chat-chatview.search_not_found"));
      },
    );
    return () => {
      landing.current++;
    };
  }, [mid, sid, landAt, tr.loading, tr.firstRead, messageView]);
  const pick = (hit: ChatSearchHit) => {
    setSearch((s) => ({ ...s, open: false }));
    const line = lines.find((l) => lineItemIds(l).includes(hit.itemId));
    if (line) requestAnimationFrame(() => document.querySelector(`[data-line="${CSS.escape(line.id)}"]`)?.scrollIntoView({ block: "center" }));
  };
  const loadEarlierForSearch = async (onPage: (n: number) => void): Promise<LoadOutcome> => {
    const read = await tr.loadEarlier({ waitForRetry: true });
    if (read) onPage(1);
    return null;
  };
  return (
    <div className="flex h-full min-w-0 flex-col" data-testid="health-readonly-chat">
      <ReadOnlyHeader title={session ? conversationTitle(session) : "Health"} actions={headerActions} onToggleSidebar={onToggleSidebar} onSearch={() => setSearch((s) => ({ ...s, open: true }))} />
      <div ref={scroller} data-chat-scroll className="min-h-0 flex-1 overflow-y-auto">
        <div data-chat-content className="mx-auto flex w-full max-w-(--chat-stream-max) flex-col gap-3.5 px-5 pt-7 pb-10 sm:px-8">
          {tr.hasMore && (
            <div className="flex justify-center">
              <Button tone="quiet" busy={tr.loadingEarlier} onClick={() => void tr.loadEarlier()}>{t("spaces.load_earlier")}</Button>
            </div>
          )}
          {tr.loading && !tr.items.length && <div className="flex justify-center py-16"><Loading label={t("chat-chatview.loading_chat")} /></div>}
          {tr.error && !tr.items.length && (
            <div className="flex flex-col items-center gap-3 py-16 text-center">
              <p className="text-meta text-ink-2">{tr.error}</p>
              <Button onClick={tr.reload} icon="retry">{t("chat-chatview.retry")}</Button>
            </div>
          )}
          {!tr.loading && !tr.error && !tr.items.length && <Empty icon="heart" title={t("spaces.empty_title")}>{t("spaces.empty_readonly_body")}</Empty>}
          <ChatContext.Provider value={ctx}>
            <ReadOnlyFileContext.Provider value={true}>
              {lines.map((line) => <ChatLineView key={line.id} line={line} mid={mid} sid={sid} assistant expandFold={tr.expandFold} />)}
            </ReadOnlyFileContext.Provider>
          </ChatContext.Provider>
        </div>
      </div>
      <div role="status" data-chat-readonly className="flex shrink-0 items-center justify-center border-t border-line px-4 py-3 text-label text-ink-3">
        {t("chat-chatview.view_only")}
      </div>
      <ChatSearch
        open={search.open}
        query={search.query}
        onQuery={(query) => setSearch((s) => ({ ...s, query }))}
        items={tr.items}
        rounds={lines.filter((line) => line.kind === "segment").length}
        hasMore={tr.hasMore}
        onLoadEarlier={loadEarlierForSearch}
        onPick={pick}
        onClose={() => setSearch((s) => ({ ...s, open: false }))}
      />
    </div>
  );
}
