// Reusable "outbound call into a realtime session with a context packet" coordinator.
// Shared by answered urgent/oncall calls and future post-hangup report callbacks:
// tries realtime duplex voice (`mode: "call"`) and falls back to walkie-talkie mode
// within `timeoutMs` (default 2000 ms) if realtime cannot be established in time.
import type { OutboundCallContextPacket, OutboundVoiceRequest } from "../../lib/voice-request";

export const DEFAULT_REALTIME_FALLBACK_MS = 2_000;

export type OutboundCallMode = "realtime" | "walkie_talkie";

export interface OutboundCallLaunchOptions {
  callID: string;
  machineID: string;
  conversationID: string;
  contextPacket?: OutboundCallContextPacket;
  /** Maximum time (ms) to wait for realtime voice readiness before falling back. */
  timeoutMs?: number;
  /** Starts the realtime duplex voice attempt; invokes `outbound.onOutcome` on ready or fallback. */
  requestRealtime: (mid: string, sid: string, outbound: OutboundVoiceRequest) => void;
  /** Optional timer injection for deterministic unit tests. */
  setTimer?: typeof setTimeout;
  clearTimer?: typeof clearTimeout;
}

/**
 * Attempts to enter a realtime duplex voice session for an answered outbound call.
 * Resolves to `"realtime"` if the realtime session becomes live before the deadline,
 * or `"walkie_talkie"` within `timeoutMs` (default 2000 ms) on setup error or timeout.
 */
export function launchOutboundCall(opts: OutboundCallLaunchOptions): Promise<OutboundCallMode> {
  const timeoutMs = Math.max(1, opts.timeoutMs ?? opts.contextPacket?.fallback_after_ms ?? DEFAULT_REALTIME_FALLBACK_MS);
  const schedule = opts.setTimer ?? setTimeout;
  const cancel = opts.clearTimer ?? clearTimeout;

  return new Promise<OutboundCallMode>((resolve) => {
    let settled = false;
    const finish = (mode: OutboundCallMode) => {
      if (settled) return;
      settled = true;
      cancel(timer);
      resolve(mode);
    };
    const timer = schedule(() => finish("walkie_talkie"), timeoutMs);
    try {
      opts.requestRealtime(opts.machineID, opts.conversationID, {
        callID: opts.callID,
        contextPacket: opts.contextPacket,
        fallbackAfterMs: timeoutMs,
        onOutcome: (outcome) => finish(outcome === "ready" ? "realtime" : "walkie_talkie"),
      });
    } catch {
      finish("walkie_talkie");
    }
  });
}
