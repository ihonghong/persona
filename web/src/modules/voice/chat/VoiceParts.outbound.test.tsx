// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Session } from "../../../lib/types";
import type { VoiceProbe } from "../support";
import { voiceCalls } from "../calls";
import { requestVoiceCall } from "../../../lib/voice-request";
import { launchOutboundCall } from "../../../views/assistant/outbound-call";
import { useVoiceEntry } from "./VoiceParts";

let activeProbe: VoiceProbe = {
  extensions: [],
  info: { kind: "info", info: { protocol: 2, features: ["target", "runs", "call"], setup: [] } },
};
vi.mock("../support", async (orig) => ({ ...(await orig<typeof import("../support")>()), useVoiceProbe: () => activeProbe }));
vi.mock("../elsewhere", () => ({ callsElsewhere: () => [], deviceLabel: () => "phone", endCallElsewhere: async () => {} }));

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

function Entry({ session }: { session: Session }) {
  const entry = useVoiceEntry({ mid: session.machine_id, sid: session.session_id, owner: "test", session, items: () => [], label: "Persona" });
  return <>{entry.dialog}</>;
}

let host: HTMLDivElement;
let root: Root;
beforeEach(() => {
  vi.stubGlobal("isSecureContext", true);
  vi.stubGlobal("AudioWorkletNode", function AudioWorkletNode() {});
  Object.defineProperty(navigator, "mediaDevices", { configurable: true, value: { getUserMedia: async () => ({}) } });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
  vi.useRealTimers();
});

describe("outbound call realtime fallback and late-live cleanup", () => {
  it("falls back immediately when the conversation page cannot start voice", async () => {
    vi.useFakeTimers();
    activeProbe = {
      extensions: [],
      info: { kind: "info", info: { protocol: 2, features: ["target", "runs", "call"], setup: [] } },
    };
    const session = { machine_id: "server", session_id: "8a1d2c3e-0000-4000-8000-000000000009", assistant: true, title: "Persona" } as Session;
    const outcomes: string[] = [];
    act(() => root.render(<Entry session={session} />));
    act(() =>
      requestVoiceCall(session.machine_id, session.session_id, undefined, {
        callID: "call_unavailable",
        fallbackAfterMs: 2_000,
        onOutcome: (o) => outcomes.push(o),
      }),
    );
    await act(async () => {
      await vi.advanceTimersByTimeAsync(2_500);
    });
    expect(outcomes).toEqual(["fallback"]);
  });

  it("ends a realtime call that connects after the 2 s fallback deadline", async () => {
    vi.useFakeTimers();
    activeProbe = {
      extensions: [{ id: "voice", name: "Voice", kind: "voice", status: "running" }],
      info: { kind: "info", info: { protocol: 2, features: ["target", "runs", "call"], setup: [] } },
    };
    const session = { machine_id: "server", session_id: "8a1d2c3e-0000-4000-8000-00000000000a", assistant: true, title: "Persona" } as Session;
    let phase: { kind: string } = { kind: "connecting" };
    const subs = new Set<() => void>();
    const ended: unknown[] = [];
    const call = {
      over: false,
      getSnapshot: () => ({ phase }),
      subscribe: (fn: () => void) => {
        subs.add(fn);
        return () => subs.delete(fn);
      },
      end: (why: unknown) => {
        ended.push(why);
        call.over = true;
      },
    };
    // start resolves at 1 s; realtime session only goes live at 2.5 s (past the 2 s deadline).
    const start = vi.spyOn(voiceCalls, "start").mockImplementation(
      () => new Promise((resolve) => setTimeout(() => resolve(call as never), 1_000)) as never,
    );
    setTimeout(() => {
      phase = { kind: "live" };
      subs.forEach((fn) => fn());
    }, 2_500);

    act(() => root.render(<Entry session={session} />));
    let mode = "";
    act(() => {
      void launchOutboundCall({
        callID: "call_latelive",
        machineID: session.machine_id,
        conversationID: session.session_id,
        timeoutMs: 2_000,
        requestRealtime: (mid, sid, outbound) => requestVoiceCall(mid, sid, undefined, outbound),
      }).then((m) => {
        mode = m;
      });
    });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(2_100);
    });
    expect(start).toHaveBeenCalledTimes(1);
    expect(mode).toBe("walkie_talkie");
    expect(ended.length).toBeGreaterThan(0);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(5_000);
    });
    expect(ended.length > 0 || phase.kind !== "live").toBe(true);
  });

  it("ends a realtime call whose start() resolves after the fallback deadline", async () => {
    vi.useFakeTimers();
    activeProbe = {
      extensions: [{ id: "voice", name: "Voice", kind: "voice", status: "running" }],
      info: { kind: "info", info: { protocol: 2, features: ["target", "runs", "call"], setup: [] } },
    };
    const session = { machine_id: "server", session_id: "8a1d2c3e-0000-4000-8000-00000000000b", assistant: true, title: "Persona" } as Session;
    const ended: unknown[] = [];
    const call = {
      over: false,
      getSnapshot: () => ({ phase: { kind: "live" } }),
      subscribe: () => () => {},
      end: (why: unknown) => {
        ended.push(why);
        call.over = true;
      },
    };
    vi.spyOn(voiceCalls, "start").mockImplementation(
      () => new Promise((resolve) => setTimeout(() => resolve(call as never), 2_800)) as never,
    );

    act(() => root.render(<Entry session={session} />));
    let mode = "";
    act(() => {
      void launchOutboundCall({
        callID: "call_latestart",
        machineID: session.machine_id,
        conversationID: session.session_id,
        timeoutMs: 2_000,
        requestRealtime: (mid, sid, outbound) => requestVoiceCall(mid, sid, undefined, outbound),
      }).then((m) => {
        mode = m;
      });
    });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(2_100);
    });
    expect(mode).toBe("walkie_talkie");
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1_000);
    });
    expect(ended.length).toBeGreaterThan(0);
  });
});
