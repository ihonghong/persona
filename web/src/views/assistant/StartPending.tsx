// What the new-conversation page shows while a first message's start is on its way (#1697, views/PersonaAssistant.tsx
// `Starter`): the page is the conversation's already, the message at its top and "Preparing" under it, the box docked
// at the bottom, so nothing moves when the conversation itself takes over. Part of the start's chunk
// (assistant/start-conversation.ts), which the page asks for as it shows: in by the time a message is sent, so this
// draws at once (lib/lazy-page.ts), and none of it is on the first screen.
import { useEffect, useState } from "react";
import { effectiveLauncher, NEW_CONVERSATION, pickedLauncher } from "../../lib/assistant-chat";
import { startOfDay } from "../../lib/feed";
import { outboxMessage } from "../../lib/outbox";
import { getState } from "../../lib/store";
import { EASE, Loading } from "../../ui/atoms";
import { t } from "../../i18n";
import type { Outgoing } from "../../lib/composer-outgoing";
import { SETTLE_MS as MOVE_MS } from "../../ui/motion";
import { UserBubble } from "../chat/SegmentView";
import { DayLine } from "./Tasks";

/** How long a start may take before the page says it is still at it (#1697). */
export const SLOW_START_MS = 8000;

/** The first message `sending` on its way, on computer `mid`; `still`: the main conversation's empty layout after a
 *  clear was there already, so it comes in without moving. Drawn as the message is sent, it takes that moment for the
 *  message's time and the launcher picked for it (the picks stay until the start is over). "Preparing" gives way to
 *  "Still starting claude…" once the start has taken SLOW_START_MS, so it does not look stuck. */
export function StartPending({ sending, mid, still }: { sending: { out: Outgoing }; mid: string; still: boolean }) {
  const [at] = useState(Date.now);
  const [launcher] = useState(() => effectiveLauncher({ isNew: true, picked: pickedLauncher(NEW_CONVERSATION), config: getState().assistant?.launcher }));
  const [slow, setSlow] = useState(false);
  useEffect(() => {
    const timer = setTimeout(() => setSlow(true), SLOW_START_MS);
    return () => clearTimeout(timer);
  }, []);
  return (
    // the conversation page's middle (ChatView): match ChatView's [data-chat-content] padding and gap so the first
    // bubble stays at the same vertical position when ChatView takes over
    <div className="relative min-h-0 flex-1 overflow-y-auto" data-start-pending>
      <div className="mx-auto flex w-full reading flex-col gap-3.5 px-5 pt-7 pb-10 sm:px-8" style={still ? undefined : { animation: `fade-up ${MOVE_MS}ms ${EASE} ${MOVE_MS / 2}ms both` }}>
        {/* what the conversation page opens with, before and after its transcript comes (ChatView's `opening`) */}
        <div className="text-center text-submeta text-ink-3">{t("chat-chatview.chat_start")}</div>
        <DayLine date={startOfDay(at)} />
        <div className="flex flex-col gap-1.5">
          <UserBubble msg={outboxMessage({ id: "starting", text: sending.out.text, images: sending.out.images, at, state: "sending" })} mid={mid} sid="" sendState="sending" starting />
        </div>
        <div className="flex items-center gap-2.5">
          <Loading label={slow ? t("personaassistant.still_starting", { launcher }) : t("chat-chatview.preparing")} />
        </div>
      </div>
    </div>
  );
}
