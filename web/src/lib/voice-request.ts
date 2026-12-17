// A request to start a voice call in a conversation from outside its page (#20818's web side): answering an urgent call
// opens its conversation and talks there, and a missed call's Call back talks in its conversation. The voice module's
// composer entry (modules/voice/chat/slots.tsx) takes the request when its page shows that conversation and can call;
// the core never imports the module. The click that asked has already happened: the call starts on the page's sticky
// user activation, as a browser allows after any earlier gesture.

/** Reusable context packet for launching an outbound call into a realtime duplex voice session. */
export interface OutboundCallContextPacket {
  call_id: string;
  kind?: string;
  purpose?: string;
  rule_id?: string;
  rule_text?: string;
  title: string;
  opening_line: string;
  reason?: string;
  body?: string;
  severity?: string;
  source_ref?: string;
  conversation_id?: string;
  machine_id?: string;
  interaction_id?: string;
  fallback_after_ms?: number;
}

/** Optional outbound-call metadata carried alongside a voice call request. */
export interface OutboundVoiceRequest {
  callID: string;
  contextPacket?: OutboundCallContextPacket;
  fallbackAfterMs?: number;
  onOutcome?: (outcome: "ready" | "fallback") => void;
  /** Aborted as soon as the request settles to fallback so a late realtime connection is ended immediately. */
  signal?: AbortSignal;
}

/** How long a request waits for its page to show the conversation, unless it says otherwise. */
const REQUEST_MS = 20_000;
const DEFAULT_FALLBACK_MS = 2_000;

interface PendingVoiceRequest {
  mid: string;
  sid: string;
  until: number;
  outbound?: OutboundVoiceRequest;
  deadlineTimer?: ReturnType<typeof setTimeout>;
  settle?: (outcome: "ready" | "fallback") => void;
}

let pending: PendingVoiceRequest | null = null;
const listeners = new Set<() => void>();

function clearPendingDeadline(p: PendingVoiceRequest | null): void {
  if (p?.deadlineTimer !== undefined) {
    clearTimeout(p.deadlineTimer);
    p.deadlineTimer = undefined;
  }
}

/** Asks for a voice call in conversation sid on computer mid (one at a time: a newer request replaces it), for `within`
 *  ms from now (a call pressed where its conversation was still to be opened asks once it is open, for longer).
 *  When `outbound` is provided, its fallback timer starts immediately at answer time so a missing or unready page
 *  cannot hang past `fallbackAfterMs` (default 2000 ms). */
export function requestVoiceCall(mid: string, sid: string, within = REQUEST_MS, outbound?: OutboundVoiceRequest): void {
  clearPendingDeadline(pending);
  let req: PendingVoiceRequest;
  if (outbound?.onOutcome) {
    let settled = false;
    const rawOnOutcome = outbound.onOutcome;
    const controller = new AbortController();
    const settle = (outcome: "ready" | "fallback") => {
      if (settled) return;
      settled = true;
      clearPendingDeadline(req);
      if (pending === req) pending = null;
      if (outcome === "fallback" && !controller.signal.aborted) {
        controller.abort();
      }
      rawOnOutcome(outcome);
    };
    const fallbackMs = Math.max(1, outbound.fallbackAfterMs ?? outbound.contextPacket?.fallback_after_ms ?? DEFAULT_FALLBACK_MS);
    req = {
      mid,
      sid,
      until: Date.now() + within,
      outbound: { ...outbound, fallbackAfterMs: fallbackMs, onOutcome: settle, signal: controller.signal },
      settle,
    };
    req.deadlineTimer = setTimeout(() => settle("fallback"), fallbackMs);
  } else {
    req = { mid, sid, until: Date.now() + within, outbound };
  }
  pending = req;
  listeners.forEach((l) => l());
}

/** Lets a page load the handler for an explicit request without consuming it. */
export function hasVoiceRequest(mid: string, sid: string): boolean {
  return pending?.mid === mid && pending.sid === sid && Date.now() <= pending.until;
}

/** The request for this conversation, taken (true once): false when there is none, or it is too old. */
export function takeVoiceCall(mid: string, sid: string): boolean {
  return takeVoiceCallRequest(mid, sid) !== null;
}

/** Takes the pending request for this conversation along with any outbound call metadata.
 *  The answer-moment deadline timer remains armed until `outbound.onOutcome("ready" | "fallback")` settles. */
export function takeVoiceCallRequest(mid: string, sid: string): { outbound?: OutboundVoiceRequest } | null {
  const p = pending;
  if (!p || p.mid !== mid || p.sid !== sid) return null;
  pending = null;
  if (Date.now() > p.until) {
    p.settle?.("fallback");
    return null;
  }
  return { outbound: p.outbound };
}

/** Tells l of each new request; returns the stop. */
export function onVoiceRequest(l: () => void): () => void {
  listeners.add(l);
  return () => void listeners.delete(l);
}
