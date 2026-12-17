import { useMemo, useSyncExternalStore } from "react";
import type { ShellContribution } from "../../core/ui-contracts";
import { credentialOwner, subscribeCredentialOwner } from "../../lib/api";
import { leaderTimelineFullLog, leaderTimelineModeKey, setLeaderTimelineBarHidden, useLeaderTimelineBarHidden } from "../../lib/leader-timeline-bar";
import { foldsBackgroundRounds } from "../../lib/background-fold";
import { resolveLeaderTimelineMode } from "../../lib/main-chat-fold";
import type { AssistantInfo } from "../../lib/types";
import { usePublicUIPlacements } from "../../lib/ui-placements-client";
import { PHONE, useMedia } from "../../lib/viewport";
import type { ProjectedConversationChrome } from "./conversation-chrome-placements";
import { useExpanded } from "./expanded";
import type { ResolvedMessageFooterPlacements } from "./message-footer-placements";
import { projectMessageProcessBlocks } from "./message-process-blocks-placements";

type Display = Extract<ShellContribution, { role: "display-mode" }>;

interface ConversationDisplay {
  chrome: ProjectedConversationChrome;
  assistantInfo: AssistantInfo | null;
  sid: string;
  isMain: boolean;
  isDirectionLeader: boolean;
  notFound: boolean;
}

export function projectMessageDisplayMode(
  { chrome, assistantInfo, sid, isMain, isDirectionLeader, notFound }: ConversationDisplay, preferredFullLog: boolean,
) {
  // Before the hub replies, the cached main conversation already folds background rounds.
  const foldBackground = assistantInfo ? foldsBackgroundRounds(sid, assistantInfo) : isMain;
  const foldRoutineRelayReplies = isMain && sid === assistantInfo?.main && assistantInfo.fold_routine_relay_replies;
  // Hiding the switcher in Labs keeps an opted-in timeline focused without changing its saved choice.
  const hidden = assistantInfo?.hide_leader_view_bar === true;
  const leaderTimelineMode = resolveLeaderTimelineMode({
    enabled: chrome.showLeaderTimeline, isDirectionLeader,
    preferredFullLog: preferredFullLog && !hidden,
  });
  const leaderControls = leaderTimelineMode !== "legacy" && foldBackground && !notFound && !hidden
    ? leaderTimelineMode : undefined;
  return { foldBackground, foldRoutineRelayReplies, leaderTimelineMode, leaderControls };
}

export function useMessageDisplayMode(sessionKey: string, conversation: ConversationDisplay) {
  const credOwner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, () => "");
  const barHidden = useLeaderTimelineBarHidden();
  const leaderModeKey = leaderTimelineModeKey(sessionKey);
  const [leaderPreferredFullLog, setLeaderPreferredFullLog] = useExpanded(`${credOwner}:${sessionKey}:leader-view`, leaderTimelineFullLog(sessionKey));
  const { foldBackground, foldRoutineRelayReplies, leaderTimelineMode, leaderControls } =
    projectMessageDisplayMode(conversation, leaderPreferredFullLog);
  const leaderView = useMemo(() => {
    if (!leaderControls) return;
    const setLeaderTimeline = (full: boolean) => {
      setLeaderPreferredFullLog(full);
      try { localStorage.setItem(leaderModeKey, full ? "full" : "focused"); } catch { /* ignore storage errors */ }
    };
    return {
      expanded: leaderControls === "full",
      barHidden,
      collapse: () => setLeaderTimeline(false),
      expand: () => setLeaderTimeline(true),
      dismiss: () => setLeaderTimelineBarHidden(true),
      restore: () => setLeaderTimelineBarHidden(false),
    };
  }, [leaderControls, barHidden, leaderModeKey, setLeaderPreferredFullLog]);
  return { foldBackground, foldRoutineRelayReplies, leaderTimelineMode, leaderView };
}

// Rows also render outside the writer chat. Project just their own region in every host.
export function useMessageProcessBlocks() {
  const placements = usePublicUIPlacements();
  const phone = useMedia(PHONE);
  return useMemo(() => projectMessageProcessBlocks(placements, phone ? "compact" : "regular"), [placements, phone]);
}

export function showsTurnUsage(placements?: ResolvedMessageFooterPlacements) {
  const id = "core/message.turn-usage" satisfies Extract<Display, { region: "core/message.footer" }>["id"];
  return !placements?.live || placements.visibility[id] === "pinned";
}
