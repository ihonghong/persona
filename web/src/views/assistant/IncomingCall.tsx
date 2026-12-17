// The incoming urgent call card (#20818's web side, docs/web/web.md "Incoming calls"; IncomingCallHost.tsx loads it): at
// the page's top, who calls and about what, Decline and Answer, a ring while it rings, and a system notification when
// the page is not in front. Every device that can ring rings at once and the first answer has the call (the hub's 409
// for a later one): another device's answer turns the card into "Answered on another device" for a moment, any other
// end takes it away. Answer reports it, opens the call's conversation (its matter and its card are there) and asks for
// a voice call there (lib/voice-request.ts), unless a module takes the call's kind (core/module-host.ts
// takeAnsweredCall: the weekly review's meeting walks the review in its presenter, #19127). A review meeting's call is
// named for the meeting. In the desktop app the call rings the app too (#21403): its notification's Answer and Decline
// act as this card's.
import { useEffect, useRef, useState } from "react";
import { takeAnsweredCall } from "../../core/module-page-slots";
import { t } from "../../i18n";
import { api, ApiError } from "../../lib/api";
import { conversationRoute } from "../../lib/conversation-page";
import type { DesktopRingAction } from "../../lib/desktop-types";
import { closeNotification, postNotification } from "../../lib/notify";
import { navigate } from "../../lib/router";
import { getState, onHubEvent } from "../../lib/store";
import { requestVoiceCall, type OutboundCallContextPacket } from "../../lib/voice-request";
import { Button } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { DEFAULT_REALTIME_FALLBACK_MS, launchOutboundCall } from "./outbound-call";

/** GET /api/v1/assistant/calls/{id}: what the card reads of a call. */
export interface IncomingCallView {
  id: string;
  title: string;
  state: string;
  kind?: string;
  body?: string;
  happening?: string;
  machine_id?: string;
  conversation_id?: string;
  context_packet?: OutboundCallContextPacket;
}

/** ringing; answering (this page's answer is on its way); elsewhere (another device answered). */
type Phase = "ringing" | "answering" | "elsewhere";

/** How long "Answered on another device" stays. */
const ELSEWHERE_MS = 2_000;
/** The ring stops by itself after this (the manager counts a call missed at 45 s). */
const RING_MAX_MS = 50_000;

export function callTitle(c: Pick<IncomingCallView, "kind">): string {
  return c.kind === "review" ? t("assistant-urgentcall.incoming_review") : t("assistant-urgentcall.incoming_urgent");
}

export function IncomingCall({ id, onGone, onFallback }: { id: string; onGone: () => void; onFallback?: (call: IncomingCallView) => void }) {
  const [call, setCall] = useState<IncomingCallView | null>(null);
  const [phase, setPhase] = useState<Phase>("ringing");
  const gone = useRef(onGone);
  gone.current = onGone;

  useEffect(() => {
    let live = true;
    api<IncomingCallView>(`/assistant/calls/${encodeURIComponent(id)}`).then(
      (c) => live && (c.state === "ringing" ? setCall(c) : gone.current()),
      () => live && gone.current(),
    );
    return () => {
      live = false;
    };
  }, [id]);

  useEffect(
    () =>
      onHubEvent("urgent_call", (m) => {
        if (m.id !== id || m.state === "ringing") return;
        if (m.state === "answered") setPhase((p) => (p === "answering" ? p : "elsewhere"));
        else gone.current();
      }),
    [id],
  );

  useEffect(() => {
    if (phase !== "elsewhere") return;
    const timer = setTimeout(() => gone.current(), ELSEWHERE_MS);
    return () => clearTimeout(timer);
  }, [phase]);

  const ringing = call !== null && phase === "ringing";
  useRing(ringing);
  // the card's own Answer and Decline, for the desktop app's notification buttons (set below, each render)
  const act = useRef<{ answer: () => void; decline: () => void }>({ answer: () => {}, decline: () => {} });
  useEffect(() => {
    if (!call || !ringing) return;
    if (document.visibilityState === "visible" && document.hasFocus()) return; // the card is in front: it is the ring
    const app = window.personaDesktop;
    if (app?.ring) {
      // the desktop app rings like a phone (#21403): its notification's Answer and Decline, the Dock, the window in
      // front without the keyboard; what the person does there comes back as this card's own buttons
      app.ring({ id: call.id, title: callTitle(call), body: call.title, answer: t("assistant-urgentcall.answer"), decline: t("assistant-urgentcall.decline") });
      const off = app.onRingAction?.((rid: string, action: DesktopRingAction) => {
        if (rid !== call.id) return;
        if (action === "answer") act.current.answer();
        else if (action === "decline") act.current.decline();
      });
      return () => {
        off?.();
        app.stopRing?.(call.id);
      };
    }
    const tag = `call:${call.id}`;
    postNotification({ title: callTitle(call), body: call.title, tag, url: location.pathname }, () => window.focus());
    return () => closeNotification(tag);
  }, [call, ringing]);

  if (!call) return null;

  const report = (state: "answered" | "declined") => api(`/assistant/calls/${encodeURIComponent(id)}/state`, { method: "POST", json: { state } });
  const answer = async () => {
    setPhase("answering");
    try {
      await report("answered");
    } catch (e) {
      setPhase(e instanceof ApiError && e.status === 409 ? "elsewhere" : "ringing");
      return;
    }
    // a module that takes this kind of call goes on with it on its own page (the weekly review's meeting walks the
    // review, #19127); else the call is the conversation's, with a voice call
    const taken = await takeAnsweredCall({ id: call.id, kind: call.kind || "urgent", machineId: call.machine_id, conversationId: call.conversation_id, info: call as unknown as Record<string, unknown> });
    if (taken) {
      gone.current();
      return;
    }
    const s = getState();
    if (call.machine_id && call.conversation_id) {
      const fallbackAfterMs = call.context_packet?.fallback_after_ms ?? DEFAULT_REALTIME_FALLBACK_MS;
      // Start the 2 s fallback deadline immediately at answer time through the reusable outbound block (M6).
      void launchOutboundCall({
        callID: call.id,
        machineID: call.machine_id,
        conversationID: call.conversation_id,
        contextPacket: call.context_packet,
        timeoutMs: fallbackAfterMs,
        requestRealtime: (mid, sid, outbound) => requestVoiceCall(mid, sid, undefined, outbound),
      }).then((mode) => {
        if (mode === "walkie_talkie") onFallback?.(call);
      });
      navigate(conversationRoute(call.machine_id, call.conversation_id, s.sessions, s.assistant));
    }
    gone.current();
  };
  const decline = () => {
    void report("declined").catch(() => {});
    gone.current();
  };
  act.current = { answer: () => void answer(), decline };

  return (
    <div
      role="alertdialog"
      aria-label={`${callTitle(call)} · ${call.title}`}
      data-testid="incoming-call"
      data-phase={phase}
      className="fixed inset-x-3 top-3 z-50 mx-auto flex max-w-sm flex-col gap-3 rounded-2xl bg-surface p-3.5 shadow-overlay"
    >
      <div className="flex min-w-0 items-center gap-3">
        <span className="flex size-11 shrink-0 items-center justify-center rounded-full bg-ai text-surface">
          <Icon name="call" size={20} stroke={2} />
        </span>
        <div className="min-w-0 flex-1">
          <div className="truncate text-card-title font-semibold text-ink">{callTitle(call)}</div>
          <div className="truncate text-meta text-ink-2">{call.title}</div>
        </div>
      </div>
      {phase === "ringing" ? (
        <div className="flex gap-2">
          <Button tone="secondary" icon="hangUp" testId="incoming-call-decline" onClick={decline} className="flex-1 text-red">
            {t("assistant-urgentcall.decline")}
          </Button>
          {/* the one solid button: green, as a phone's Answer */}
          <button
            type="button"
            data-testid="incoming-call-answer"
            onClick={() => void answer()}
            className="flex h-9 flex-1 items-center justify-center gap-1.5 rounded-control bg-green text-meta font-medium text-surface transition-[filter] hover:brightness-110"
          >
            <Icon name="call" size={15} stroke={2.1} />
            {t("assistant-urgentcall.answer")}
          </button>
        </div>
      ) : (
        <div role="status" className="flex items-center justify-center gap-1.5 text-meta text-ink-2">
          {phase === "elsewhere" && <Icon name="check" size={14} stroke={2.2} />}
          {phase === "elsewhere" ? t("assistant-urgentcall.answered_elsewhere") : t("assistant-urgentcall.answering")}
        </div>
      )}
    </div>
  );
}

/** Two short rising notes every 2.5 s while on, for at most RING_MAX_MS. Plays where the page may make sound (it has
 *  had a gesture); where it may not, the system notification's own sound is the ring. */
function useRing(on: boolean) {
  useEffect(() => {
    if (!on || typeof AudioContext === "undefined") return;
    let ctx: AudioContext;
    try {
      ctx = new AudioContext();
    } catch {
      return;
    }
    void ctx.resume().catch(() => {});
    const ring = () => {
      if (ctx.state !== "running") return;
      const t0 = ctx.currentTime;
      for (const [freq, at] of [[659, 0], [880, 0.24]] as const) {
        const osc = ctx.createOscillator();
        const gain = ctx.createGain();
        osc.frequency.value = freq;
        gain.gain.setValueAtTime(0.0001, t0 + at);
        gain.gain.exponentialRampToValueAtTime(0.14, t0 + at + 0.02);
        gain.gain.exponentialRampToValueAtTime(0.0001, t0 + at + 0.3);
        osc.connect(gain).connect(ctx.destination);
        osc.start(t0 + at);
        osc.stop(t0 + at + 0.35);
      }
    };
    ring();
    const every = setInterval(ring, 2_500);
    const stop = setTimeout(() => clearInterval(every), RING_MAX_MS);
    return () => {
      clearInterval(every);
      clearTimeout(stop);
      void ctx.close().catch(() => {});
    };
  }, [on]);
}
