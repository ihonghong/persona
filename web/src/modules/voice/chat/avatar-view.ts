// What the call's page knows about the avatar on screen, shared by the stage (VoiceAvatarStage.tsx) and the bar's
// three-way switch (VoiceBar.tsx): the mode shown, where it is drawn, and the page's state that decides both (a narrow
// page, a card or keyboard needing room, reduced motion, the tab seen). The layout maths itself is ../avatar-layout.ts.
import { useEffect, useRef, useState } from "react";
import { useChatStageHost, type ChatStageHost } from "../../../ui/chat-stage";
import { NARROW, useMedia } from "../../../lib/viewport";
import { avatarPlace, shownAvatarMode, type AvatarDisplayMode, type AvatarPlace } from "../avatar-layout";
import type { VoiceConversation, VoiceSnapshot } from "../conversation";

/** The column beside the conversation and the layer over it: the host's own, else the chat page's around `host`
 *  (ChatView.tsx draws them in `[data-chat-call]`, core/ChatSlots.tsx). */
export function stageHosts(stage: ChatStageHost): { side: HTMLDivElement | null; cover: HTMLDivElement | null } {
  const call = stage.host?.closest("[data-chat-call]");
  return {
    side: stage.side ?? call?.querySelector<HTMLDivElement>(":scope > [data-chat-stage-side]") ?? null,
    cover: stage.cover ?? call?.querySelector<HTMLDivElement>(":scope > [data-chat-stage-cover]") ?? null,
  };
}

/** Follows `prefers-reduced-motion`; `call` re-checks whether its video is wanted at each change. */
export function useReducedMotion(call: VoiceConversation | null): boolean {
  const [reduced, setReduced] = useState(() =>
    typeof matchMedia === "function" ? matchMedia("(prefers-reduced-motion: reduce)").matches : false,
  );
  const callRef = useRef(call);
  callRef.current = call;
  useEffect(() => {
    if (typeof matchMedia !== "function") return;
    const mq = matchMedia("(prefers-reduced-motion: reduce)");
    const sync = () => {
      setReduced(mq.matches);
      callRef.current?.refreshAvatarVisibility();
    };
    setReduced(mq.matches);
    mq.addEventListener?.("change", sync);
    return () => mq.removeEventListener?.("change", sync);
  }, []);
  return reduced;
}

/** Tracks `:root[data-kb]` written by `useKeyboardFrame` (lib/viewport.ts) while an on-screen keyboard is open. */
export function useDocumentKeyboard(): boolean {
  const [open, setOpen] = useState(() =>
    typeof document !== "undefined" && document.documentElement.hasAttribute("data-kb"),
  );
  useEffect(() => {
    if (typeof document === "undefined" || typeof MutationObserver === "undefined") return;
    const root = document.documentElement;
    const sync = () => setOpen(root.hasAttribute("data-kb"));
    sync();
    const obs = new MutationObserver(sync);
    obs.observe(root, { attributes: true, attributeFilter: ["data-kb"] });
    return () => obs.disconnect();
  }, []);
  return open;
}

export interface AvatarView {
  /** The call negotiated the avatar and the page can show something of it (under reduced motion: its poster). */
  available: boolean;
  /** The mode shown: the one chosen on this device, else the page's default (narrow: Full screen, wide: Side by side). */
  mode: AvatarDisplayMode;
  /** Where the stage draws now. */
  place: AvatarPlace;
  narrow: boolean;
  /** A narrow page's card needing an answer, or its keyboard, needs the room: a banner shrinks, Full screen gives way. */
  needsRoom: boolean;
  reducedMotion: boolean;
  posterURL: string | null;
}

/** The avatar's mode and place on this page, from the call's snapshot and the page around it. */
export function useAvatarView(call: VoiceConversation | null, snap: VoiceSnapshot | null): AvatarView {
  const stage = useChatStageHost();
  const narrowScreen = useMedia(NARROW);
  const kbOpen = useDocumentKeyboard();
  const reducedMotion = useReducedMotion(call);
  const narrow = stage.narrow ?? narrowScreen;
  const posterURL = snap?.avatarPosterState === "ready" ? (snap.avatarPoster ?? null) : null;
  const available = Boolean(snap?.avatarNegotiated && (!reducedMotion || posterURL));
  const mode = shownAvatarMode(snap?.avatarMode ?? null, narrow);
  const needsRoom = Boolean(stage.compact) || (narrow && kbOpen);
  let place = avatarPlace(mode, narrow, needsRoom);
  // a page without the places beside or over its conversation draws the stage over it
  const { side, cover } = stageHosts(stage);
  if ((place === "cover" && !cover) || (place === "side" && !side)) place = "banner";
  return { available, mode, place, narrow, needsRoom, reducedMotion, posterURL };
}
