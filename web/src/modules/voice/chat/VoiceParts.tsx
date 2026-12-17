// The first screen's part of a voice call in the conversation's page (docs/assistant/voice.md 6.1, docs/web/web.md "Voice
// chat"): the composer's entry, and the call's own parts as stand-ins for VoiceCall.tsx, a chunk of its own: the bar, its
// captions at the thread's end, the row after a call ended by itself and the dialog that says why a call cannot start.
// That chunk loads with the call's code when the page's first call starts (voiceCalls.start waits for both, so the bar
// takes the composer's place at once), or as soon as the composer's button explains instead of starting; a first screen
// without a call never draws any of them.
import { Suspense, useEffect, useMemo, useRef, useState } from "react";
import { t } from "../../../i18n";
import { BASE } from "../../../lib/base";
import { lazyPage, type LazyPageComponent } from "../../../lib/lazy-page";
import { onVoiceRequest, takeVoiceCallRequest, type OutboundVoiceRequest } from "../../../lib/voice-request";
import { browserVoice, entryMode, evaluate, httpsAddress, type VoiceAvailability } from "../availability";
import { voiceCalls, type VoiceOwner } from "../calls";
import { dial, hangUp, takeDialing, useDialing } from "../dialing";
import { callsElsewhere, deviceLabel, endCallElsewhere } from "../elsewhere";
import { helloAddresses, useVoiceProbe } from "../support";
import { recentLines } from "../wire";
import type { Item, Session } from "../../../lib/types";
import type { StarterPageProps } from "../../../core/module-host";
import { lazyDialog } from "../../../views/LazyOverlay";
import { toast } from "../../../ui/atoms";

/** What the composer offers: start a call, or say why it cannot start here. */
export interface VoiceOffer {
  mode: "start" | "explain";
  label: string;
  onClick: () => void;
}

/** Why the button explains (VoiceCall.tsx words it): the availability, and the hub's HTTPS address for this page. */
export interface VoiceUnavailableWhy {
  availability: VoiceAvailability;
  https: string | null;
}

const loadCall = () => import("./VoiceCall");
/** Drawn only while this page has a call, which starts once the chunk is in: in a Suspense of its own all the same. */
function callPart<P extends object>(Part: LazyPageComponent<P>) {
  return (props: P) => (
    <Suspense fallback={null}>
      <Part {...props} />
    </Suspense>
  );
}
const Bar = lazyPage(() => loadCall().then((m) => m.VoiceBar));
const Tail = lazyPage(() => loadCall().then((m) => m.VoiceTail));
const Ended = lazyPage(() => loadCall().then((m) => m.VoiceEnded));
const UnavailableDialog = lazyDialog(() => loadCall().then((m) => m.VoiceUnavailableDialog));
const ReplaceDialog = lazyDialog(() => loadCall().then((m) => m.VoiceReplaceDialog));
/** The bar (VoiceCall.tsx): the composer turns into it in place while the call is live. */
export const VoiceBar = callPart(Bar);
/** The call's captions at the end of the thread. */
export const VoiceTail = callPart(Tail);
/** Over the composer after a call ended by itself, until the page leaves the conversation. */
export const VoiceEnded = callPart(Ended);
/** Every part the page draws for a call, loaded with the call's code (voiceCalls.start `ui`). */
const preloadCall = () => Promise.all([Bar.preload(), Tail.preload(), Ended.preload(), UnavailableDialog.preload(), ReplaceDialog.preload()]);

/**
 * The composer's voice entry for this page, and the dialog that explains why it cannot start (docs/assistant/voice.md 6.1).
 * `items`: the transcript as the page has it, read when the call starts (`start.recent`). `opens`: the page has no
 * conversation yet and opens one for the call (the new-conversation page, 6.14): the press dials (dialing.ts) instead.
 */
export function useVoiceEntry(o: VoiceOwner & { session: Session | undefined; items: () => readonly Item[]; label: string; off?: boolean; opens?: StarterPageProps["open"] }): { offer: VoiceOffer | undefined; dialog: React.ReactNode } {
  const probe = useVoiceProbe();
  const [why, setWhy] = useState<VoiceUnavailableWhy | null>(null);
  // a call is live with another conversation, or on another of the owner's devices (#21320): who or where it is, and
  // the start the question's confirm makes (inside its click)
  const [replace, setReplace] = useState<{ other: string; start: () => void; elsewhere?: boolean } | null>(null);
  const items = useRef(o.items);
  items.current = o.items;
  // whether it can send, and whether it is a meeting's room, is all that matters of the session here: the object changes
  // on every push
  const sendable = Boolean(o.session) && !o.off;
  const sessionRef = useRef(o.session);
  sessionRef.current = o.session;
  const opens = useRef(o.opens);
  opens.current = o.opens;
  const starter = Boolean(o.opens) && !o.off;
  const availability = useMemo(
    () => evaluate({ session: sendable ? sessionRef.current : undefined, opens: starter, extensions: probe.extensions, info: probe.info, browser: browserVoice(), offer: probe.callsOffer }),
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [sendable, starter, probe, o.session?.source_kind, o.session?.capabilities?.send, o.session?.origin],
  );
  const mode = entryMode(availability);
  const extensionID = availability.kind === "available" ? availability.extensionID : "";
  const manager = availability.kind === "available" ? availability.manager : undefined;
  const { mid, sid, owner, label } = o;
  const offer = useMemo<VoiceOffer | undefined>(() => {
    if (!mode) return undefined;
    if (mode === "start") {
      // inside the click: the call makes its audio before anything is awaited; it is on once its parts are in too. With
      // no conversation yet, the press dials: the page opens the conversation, whose page starts the call with this audio
      const start = starter
        ? () => {
            voiceCalls.end(); // a call live elsewhere ends now ("End and Call"), not when the conversation is open
            dial(label, (wanted) => opens.current?.(wanted) ?? Promise.resolve(null));
            voiceCalls.preload(preloadCall);
          }
        : () => {
            // a call still on its way to a conversation being opened (dialing.ts) ends: this one replaces it, as a new
            // press does, so that start neither moves the page away nor takes this call's place when it opens
            hangUp();
            void voiceCalls.start({ mid, sid, owner, extensionID, ...(manager ? { manager } : {}), label, recent: recentLines(items.current()), ui: preloadCall });
          };
      return {
        mode,
        label: starter ? t("voice.call_new_hint", { name: label }) : t("voice.call_hint"),
        // a call live with another conversation, or on another device, is not ended by a tap here: the question first,
        // as on the iPhone; confirmed, this call starts inside the click and the other device is asked to hang up
        onClick: () => {
          const other = voiceCalls.callOn({ mid, sid, owner }) ? null : voiceCalls.liveLabel;
          const away = callsElsewhere().find((c) => !c.ending);
          if (other !== null) setReplace({ other, start });
          else if (away) setReplace({ other: deviceLabel(away), elsewhere: true, start: () => { start(); void endCallElsewhere(away); } });
          else start();
        },
      };
    }
    return {
      mode,
      label: t("voice.voice_unavailable_hint"),
      onClick: () => setWhy({ availability, https: httpsAddress(helloAddresses(), location, BASE) }),
    };
  }, [mode, starter, extensionID, manager, mid, sid, owner, label, availability]);
  // a call asked for from outside this page (an urgent call answered, a missed one called back: lib/voice-request.ts)
  // starts once the page can call; the click that asked was the gesture
  const startHere = useRef<((outbound?: OutboundVoiceRequest) => void) | null>(null);
  // a call pressed on the new-conversation page that this conversation cannot take after all (its voice needs setting
  // up, its session takes no messages…): it ends here and says why, rather than "Connecting…" fading after 30 s. Not
  // while the answer is still coming (the hub's voice being asked, the new conversation's row on its way).
  const waiting = useDialing(mid, sid || "-");
  const cannot = Boolean(waiting && !starter && !waiting.ending) && availability.kind !== "available" && availability.kind !== "unknown" && availability.kind !== "noConversation";
  useEffect(() => {
    if (!cannot || !waiting) return;
    hangUp(waiting);
    if (mode === "explain") setWhy({ availability, https: httpsAddress(helloAddresses(), location, BASE) });
    else toast(t("voice.end_target"), "error");
  }, [cannot, waiting, mode, availability]);
  // a call pressed on the new-conversation page brings the audio that press made (dialing.ts); one asked for from
  // elsewhere (an urgent call answered, a missed one called back) ends a call still on its way, as a new press does, so
  // that start neither moves the page away nor takes this call's place when it opens
  startHere.current = mode === "start" && !starter ? (outbound?: OutboundVoiceRequest) => {
    if (outbound?.signal?.aborted) {
      outbound.onOutcome?.("fallback");
      return;
    }
    const contexts = takeDialing(mid, sid);
    if (!contexts) hangUp();
    void voiceCalls.start({
      mid, sid, owner, extensionID, ...(manager ? { manager } : {}), label, recent: recentLines(items.current()),
      ui: preloadCall, contexts, callID: outbound?.callID, contextPacket: outbound?.contextPacket,
    }).then((call) => {
      if (!outbound?.onOutcome) {
        if (outbound?.signal?.aborted && call && !call.over) call.end({ kind: "user" });
        return;
      }
      if (!call || outbound.signal?.aborted) {
        if (call && !call.over) call.end({ kind: "user" });
        outbound.onOutcome("fallback");
        return;
      }
      let settled = false;
      const onAbort = () => finish("fallback");
      const finish = (outcome: "ready" | "fallback") => {
        if (settled) return;
        settled = true;
        clearTimeout(timer);
        unsub();
        outbound.signal?.removeEventListener("abort", onAbort);
        if (outcome === "fallback" && !call.over) call.end({ kind: "user" });
        outbound.onOutcome?.(outcome);
      };
      const check = () => {
        if (outbound.signal?.aborted) {
          finish("fallback");
          return;
        }
        const phase = call.getSnapshot().phase;
        if (phase.kind === "live") finish("ready");
        else if (phase.kind === "ended") finish("fallback");
      };
      const unsub = call.subscribe(check);
      outbound.signal?.addEventListener("abort", onAbort, { once: true });
      const timer = setTimeout(() => finish("fallback"), outbound.fallbackAfterMs ?? 2_000);
      check();
    });
  } : null;
  const unavailableNow = !starter && availability.kind !== "unknown" && mode !== "start";
  useEffect(() => {
    const take = () => {
      if (startHere.current) {
        const req = takeVoiceCallRequest(mid, sid);
        if (req) startHere.current(req.outbound);
        return;
      }
      if (unavailableNow) {
        const req = takeVoiceCallRequest(mid, sid);
        if (req?.outbound?.onOutcome) req.outbound.onOutcome("fallback");
      }
    };
    take();
    return onVoiceRequest(take);
  }, [mid, sid, mode, unavailableNow]);
  // the button explains: what its click opens starts loading now, so the click draws it at once
  const explains = mode === "explain";
  useEffect(() => {
    if (explains) UnavailableDialog.preload().catch(() => {});
  }, [explains]);
  const dialog = (
    <>
      <UnavailableDialog open={Boolean(why)} why={why} onClose={() => setWhy(null)} />
      <ReplaceDialog
        open={Boolean(replace)}
        other={replace?.other ?? ""}
        elsewhere={replace?.elsewhere}
        name={label}
        onConfirm={() => {
          replace?.start();
          setReplace(null);
        }}
        onClose={() => setReplace(null)}
      />
    </>
  );
  return { offer, dialog };
}
