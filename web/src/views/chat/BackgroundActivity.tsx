import { useEffect, useMemo } from "react";
import { buildTaskIndex } from "../../lib/tasks";
import { chatLines } from "../../lib/turns";
import { loadFeed, loadedFrom, retainFeedConversation, useEarlierFeed, useFeed, type FeedItem } from "../../lib/feed";
import { splitBackgroundActivity } from "../../lib/quiet-activity";
import { useStore } from "../../lib/store";
import { NO_WORKFLOW_CALLS } from "../../lib/workflow-reads";
import { t } from "../../i18n";
import { Button, Dialog, Loading } from "../../ui/atoms";
import { CardConversation } from "../../ui/AssistantCard";
import { FeedLineView } from "../assistant/Tasks";
import { HeldPushesEntry } from "../assistant/HeldPushes";
import { ChatContext, type ChatContextValue } from "./chat-context";
import { ChatLineView } from "./Lines";
import { useTranscript } from "./useTranscript";

const NO_FEED: FeedItem[] = [];
const NO_SUBAGENTS: never[] = [];

/** The same read-only full quiet-round renderer from either entry. Nothing here calls viewSession or marks seen. */
export default function BackgroundActivity({ open, onClose, mid, sid, updatedAt, rev, live = false, collaborationRoles = false }: {
  open: boolean;
  onClose: () => void;
  mid: string;
  sid: string;
  updatedAt?: string;
  rev?: number;
  live?: boolean;
  collaborationRoles?: boolean;
}) {
  return (
    <Dialog open={open} onClose={onClose} title={t("chat-chatview.background_activity")} width={760}>
      {open && <ActivityBody mid={mid} sid={sid} updatedAt={updatedAt} rev={rev} live={live} collaborationRoles={collaborationRoles} />}
    </Dialog>
  );
}

function ActivityBody({ mid, sid, updatedAt, rev, live, collaborationRoles }: { mid: string; sid: string; updatedAt?: string; rev?: number; live: boolean; collaborationRoles: boolean }) {
  const tr = useTranscript(mid, sid, { assistant: true, updatedAt, rev, readOnly: true });
  const feed = useFeed((s) => s.feeds[sid] ?? NO_FEED);
  const needsYou = useStore((s) => s.interactions.some((ix) => ix.machine_id === mid && ix.session_id === sid));
  const pushGrading = useStore((s) => s.pushGrading);
  // The main chat's own opt-in: rounds it folds as routine relay replies must be here too (ChatView passes the same).
  const foldRoutineRelayReplies = useStore((s) => sid === s.assistant?.main && s.assistant.fold_routine_relay_replies === true);
  useEffect(() => {
    const release = retainFeedConversation(sid);
    void loadFeed(sid);
    return release;
  }, [sid]);
  const oldest = useMemo(() => loadedFrom(tr.items), [tr.items]);
  useEarlierFeed(tr.firstRead ? sid : undefined, oldest);
  const activity = useMemo(
    () => splitBackgroundActivity(chatLines(tr.items, { background: true, main: true, pushGrading, foldRoutineRelayReplies, live, needsYou, collaborationRoles }), feed, tr.hasMore ? oldest : undefined).activity,
    [tr.items, tr.hasMore, oldest, feed, live, needsYou, pushGrading, foldRoutineRelayReplies, collaborationRoles],
  );
  const tasks = useMemo(() => buildTaskIndex(tr.items), [tr.items]);
  const ctx = useMemo<ChatContextValue>(() => ({ tasks, subagents: NO_SUBAGENTS, scope: `${mid}/${sid}:background:`, workflowCalls: NO_WORKFLOW_CALLS, collaborationRoles }), [tasks, mid, sid, collaborationRoles]);
  return (
    <div className="flex flex-col gap-4" data-background-activity>
      <HeldPushesEntry className="inline-flex h-8 shrink-0 items-center gap-2 self-start rounded-full bg-field px-3 text-label font-medium text-ink-2 transition-colors hover:bg-hover hover:text-ink" />
      {tr.loading && !tr.items.length && <div className="flex justify-center py-10"><Loading /></div>}
      {tr.error && !tr.items.length && <div className="flex flex-col items-center gap-3 py-8 text-center"><p className="text-meta text-ink-2">{tr.error}</p><Button icon="retry" onClick={tr.reload}>{t("chat-chatview.retry")}</Button></div>}
      {!tr.loading && !activity.length && !tr.error && <p className="py-8 text-center text-meta text-ink-3">{t("chat-background.background_empty")}</p>}
      <ChatContext.Provider value={ctx}>
        <CardConversation.Provider value={sid}>
          {activity.map(({ line, feed }) => (
            <section key={line.id} className="flex min-w-0 flex-col gap-3" data-background-round={line.id}>
              <ChatLineView line={line} mid={mid} sid={sid} expandFold={tr.expandFold} assistant />
              {feed.map((item) => <div key={item.id} data-activity-feed={item.kind}><FeedLineView item={item} simplified /></div>)}
            </section>
          ))}
        </CardConversation.Provider>
      </ChatContext.Provider>
      {tr.hasMore && <Button tone="quiet" disabled={tr.loadingEarlier} onClick={() => void tr.loadEarlier({ waitForRetry: true })}>{t(tr.loadingEarlier ? "chat-chatview.loading_earlier" : "chat-background.background_load_earlier")}</Button>}
    </div>
  );
}
