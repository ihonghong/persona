// What the voice module draws in the chat slots (core/module-host.ts ChatSlotComponents, docs/web/web.md "Voice chat"):
// the composer's voice button and the dialog on why a call cannot start, the call's captions at the thread's end, its bar
// in the composer's place while it is live (the composer keeps its draft underneath) and the row after it ended by
// itself, and the mark on the card the call is asking about; and, in the shell, the live strip of a call no page shows. On
// the new-conversation page (`starter.trailingAction`, docs/assistant/voice.md 6.14) the same button dials: the page opens
// the conversation, "Calling…" shows from the press (dialing.ts), and the conversation's page starts the call. The
// call belongs to the page (the same chat may be open twice, a page and a side panel): `owner` is the page's id; as the
// page leaves the conversation the call goes on detached, and a page of the same conversation takes it back (#20622).
import { useEffect, useLayoutEffect, useMemo } from "react";
import { t } from "../../../i18n";
import type { ChatSlotComponents, ComposerAction, ShellSlotComponents } from "../../../core/module-host";
import { Icon } from "../../../ui/icons";
import { useVoiceAsking, useVoiceCall, useVoiceState, voiceCalls } from "../calls";
import { hangUp, useDialing } from "../dialing";
import { useVoiceEntry, VoiceBar, VoiceEnded, VoiceTail, type VoiceOffer } from "./VoiceParts";
import { VoiceDialing } from "./VoiceDialing";
import { LiveCall } from "./LiveCall";

export const chat: ChatSlotComponents = {
  "composer.trailingAction": function VoiceEntry({ mid, sid, owner, session, label, canSend, items, offer }) {
    const o = useMemo(() => ({ mid, sid, owner }), [mid, sid, owner]);
    const entry = useVoiceEntry({ ...o, session, items, label, off: !canSend });
    useOffer(entry.offer, offer);
    return entry.dialog;
  },
  "chat.tail": function VoiceCaptions({ mid, sid, owner, persona }) {
    const o = useMemo(() => ({ mid, sid, owner }), [mid, sid, owner]);
    return useVoiceState(o) ? <VoiceTail owner={o} persona={persona} /> : null;
  },
  "chat.bar": function VoiceCallBar({ mid, sid, owner, session, cards, label, persona, onStopAgent, place, take }) {
    const o = useMemo(() => ({ mid, sid, owner }), [mid, sid, owner]);
    // The live bar owns the call even when the optional Start entry is hidden.
    useEffect(() => {
      if (place !== "composer") return;
      voiceCalls.adopt(o);
      return () => voiceCalls.leave(o);
    }, [o, place]);
    const state = useVoiceState(o);
    const call = useVoiceCall(o);
    // a call pressed on the new-conversation page, until this page starts it
    const dialing = useDialing(mid, sid);
    const live = state === "live";
    useLayoutEffect(() => {
      if (place === "composer") take(live || Boolean(dialing));
    }, [place, live, dialing, take]);
    if (place === "dock") return state === "ended" ? <VoiceEnded owner={o} /> : null;
    if (!live && dialing) return <div className="shrink-0"><VoiceDialing dialing={dialing} /></div>;
    return live && call ? (
      <div className="shrink-0">
        <VoiceBar call={call} session={session} cards={cards} label={label} persona={persona} onStopAgent={onStopAgent ?? (() => {})} />
      </div>
    ) : null;
  },
  // the card stays a quiet surface: a neutral chip, the voice's color only on its mark
  "interaction.asked": function AskedByVoice({ interaction }) {
    if (!useVoiceAsking(interaction)) return null;
    return (
      <span data-testid="voice-asking" className="ml-0.5 inline-flex min-w-0 items-center gap-1 rounded-full bg-inset px-1.5 py-px text-[10.5px] font-medium whitespace-nowrap text-ink-2 shadow-hairline">
        <Icon name="voice" size={10} stroke={2.4} className="shrink-0 text-ai" />
        <span className="truncate">{t("voice.asking_mark")}</span>
      </span>
    );
  },
  // the new-conversation page's entry: the same button, which dials; "Calling…" over the box while the page opens the
  // conversation for it
  "starter.trailingAction": function StarterVoiceEntry({ label, canStart, open, calling, offer }) {
    const entry = useVoiceEntry({ mid: "", sid: "", owner: "starter", session: undefined, items: noItems, label, off: !canStart, opens: open });
    const dialing = useDialing();
    // the page can no longer start one (it went offline, or something needs setting up first): the call still waiting
    // for its conversation is hung up, so the page does not move to it
    useEffect(() => {
      if (!canStart && dialing && !dialing.sid) hangUp(dialing);
    }, [canStart, dialing]);
    // how the call on its way stands, for the page's box: told as it changes, and to a page that mounts while one is on
    // its way (the user left the page and came back), so a typed message never makes a second start beside it
    const state = dialing && !dialing.sid ? (dialing.ending ? "ending" : "opening") : null;
    useEffect(() => calling(state), [state, calling]);
    // gone with a call on its way (the module switched off): the page's box is not left held
    useEffect(() => () => calling(null), [calling]);
    useOffer(dialing ? undefined : entry.offer, offer);
    return (
      <>
        {dialing && <div className="mb-2"><VoiceDialing dialing={dialing} /></div>}
        {entry.dialog}
      </>
    );
  },
};

const noItems = () => [];

/** Tells the composer the entry's button (the same on both pages). */
function useOffer(e: VoiceOffer | undefined, offer: (action: ComposerAction | undefined) => void) {
  useLayoutEffect(() => {
    offer(e && { placementId: "module/voice/call", icon: e.mode === "start" ? "call" : "voice", name: t("voice.call"), label: e.label, primary: e.mode === "start", onClick: e.onClick, attributes: { "data-testid": "composer-voice", "data-voice-mode": e.mode } });
  }, [e, offer]);
  useLayoutEffect(() => () => offer(undefined), [offer]);
}

/** The shell's live strip while the call's conversation is not on screen (#20622). */
export const shell: ShellSlotComponents = { "shell.live": LiveCall };
