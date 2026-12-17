import { describe, expect, it, vi } from "vitest";
import { DEFAULT_REALTIME_FALLBACK_MS, launchOutboundCall } from "./outbound-call";

describe("launchOutboundCall (reusable outbound realtime + 2s fallback)", () => {
  it("enters realtime mode when ready arrives before 2 s", async () => {
    vi.useFakeTimers();
    try {
      const seen: { mid: string; sid: string; callID: string; opening?: string }[] = [];
      const promise = launchOutboundCall({
        callID: "call_oncall_1",
        machineID: "hub",
        conversationID: "main",
        contextPacket: {
          call_id: "call_oncall_1",
          purpose: "oncall",
          title: "P0 oncall: IndexService",
          opening_line: "Calling about a P0 oncall notice in IndexService.",
          fallback_after_ms: 2_000,
        },
        requestRealtime: (mid, sid, outbound) => {
          seen.push({ mid, sid, callID: outbound.callID, opening: outbound.contextPacket?.opening_line });
          setTimeout(() => outbound.onOutcome?.("ready"), 450);
        },
      });
      await vi.advanceTimersByTimeAsync(500);
      expect(await promise).toBe("realtime");
      expect(seen).toEqual([
        {
          mid: "hub",
          sid: "main",
          callID: "call_oncall_1",
          opening: "Calling about a P0 oncall notice in IndexService.",
        },
      ]);
    } finally {
      vi.useRealTimers();
    }
  });

  it("falls back to walkie-talkie within 2 s when realtime setup times out", async () => {
    vi.useFakeTimers();
    try {
      const promise = launchOutboundCall({
        callID: "call_timeout_1",
        machineID: "hub",
        conversationID: "main",
        requestRealtime: () => {
          // Never reports ready or fallback.
        },
      });
      await vi.advanceTimersByTimeAsync(DEFAULT_REALTIME_FALLBACK_MS);
      expect(await promise).toBe("walkie_talkie");
    } finally {
      vi.useRealTimers();
    }
  });

  it("falls back immediately when realtime reports failure or throws", async () => {
    const mode1 = await launchOutboundCall({
      callID: "call_fail_1",
      machineID: "hub",
      conversationID: "main",
      requestRealtime: (_mid, _sid, outbound) => outbound.onOutcome?.("fallback"),
    });
    expect(mode1).toBe("walkie_talkie");

    const mode2 = await launchOutboundCall({
      callID: "call_report_1",
      machineID: "hub",
      conversationID: "main",
      contextPacket: {
        call_id: "call_report_1",
        purpose: "report",
        title: "Agent report ready",
        opening_line: "Your agent finished checking the logs.",
      },
      requestRealtime: () => {
        throw new Error("voice unavailable");
      },
    });
    expect(mode2).toBe("walkie_talkie");
  });
});
