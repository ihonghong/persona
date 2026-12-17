import type { EntryPreferences } from "./entry-preferences.js";
import { LIVE, type TrayLiveAction } from "./shell-actions.js";
import type { DesktopLive, DesktopLiveAction, DesktopLiveCall, DesktopLiveRecording } from "../../spec/desktop-bridge.js";

// What the page keeps live (#21379, docs/desktop/desktop.md "Calls and meetings"): a call and a meeting being recorded,
// and whether it can start either. While one is live the computer does not sleep while idle and the app is not suspended
// (a closed lid still sleeps it), the tray offers its actions, and Quit asks first. No Electron here at run time: the power blocker comes in, so all of it is unit-tested.

/** Names longer than this are cut: the tray shows one line. */
const NAME_MOST = 80;

const NONE: DesktopLive = { offers: { call: false, meeting: false } };

function name(value: unknown): string {
  return typeof value === "string" ? value.replace(/\s+/g, " ").trim().slice(0, NAME_MOST) : "";
}

/** What the page sent, kept to the bridge's shape; anything else reads as nothing live and nothing offered. */
export function parseLive(value: unknown): DesktopLive {
  if (!value || typeof value !== "object") return NONE;
  const v = value as Record<string, unknown>;
  const out: { call?: DesktopLiveCall; recording?: DesktopLiveRecording; offers: DesktopLive["offers"] } = {
    offers: { call: false, meeting: false },
  };
  const offers = v.offers as Record<string, unknown> | undefined;
  if (offers && typeof offers === "object") out.offers = { call: offers.call === true, meeting: offers.meeting === true };
  const call = v.call as Record<string, unknown> | undefined;
  if (call && typeof call === "object" && name(call.name)) {
    const since = typeof call.since === "number" && Number.isFinite(call.since) && call.since > 0 ? Math.floor(call.since) : undefined;
    out.call = since === undefined ? { name: name(call.name), muted: call.muted === true } : { name: name(call.name), muted: call.muted === true, since };
  }
  const recording = v.recording as Record<string, unknown> | undefined;
  if (recording && typeof recording === "object" && name(recording.name)) out.recording = { name: name(recording.name), paused: recording.paused === true };
  return out;
}

/** A call or a recording is live: the computer stays awake and Quit asks first. */
export function busy(live: DesktopLive): boolean {
  return Boolean(live.call || live.recording);
}

/** The tray's words for the live section, in the system's language (locales/*.json `tray_*`). */
export interface LiveLabels {
  readonly call: string;
  readonly startMeeting: string;
  /** "On a call with {name}" */
  readonly onCall: string;
  readonly mute: string;
  readonly unmute: string;
  readonly hangUp: string;
  /** "Recording “{name}”" */
  readonly recording: string;
  readonly stopRecording: string;
}

export type { TrayLiveAction } from "./shell-actions.js";

/** Only a shortcut starts work and needs the window brought forward. */
export function startsLive(action: DesktopLiveAction): boolean {
  const placement = LIVE[action];
  return "tray" in placement && placement.tray !== "required";
}

export interface LiveMenuItem {
  readonly label: string;
  readonly action?: TrayLiveAction;
}

/** The tray's live section: the call (its status line, Mute or Unmute, Hang Up), the recording (its status line, Stop
 *  Recording), then enabled shortcuts the page offers: Call Persona while no call is live, Start Meeting while nothing records. */
export function liveMenu(live: DesktopLive, labels: LiveLabels, entries: EntryPreferences): LiveMenuItem[] {
  const items: LiveMenuItem[] = [];
  if (live.call) {
    items.push({ label: labels.onCall.replace("{name}", live.call.name) });
    items.push(live.call.muted ? { label: labels.unmute, action: "unmute" } : { label: labels.mute, action: "mute" });
    items.push({ label: labels.hangUp, action: "hang-up" });
  }
  if (live.recording) {
    items.push({ label: labels.recording.replace("{name}", live.recording.name) });
    items.push({ label: labels.stopRecording, action: "stop-recording" });
  }
  if (entries.enabled("trayCall")) {
    if (live.offers.call && !live.call) items.push({ label: labels.call, action: "call" });
  }
  if (entries.enabled("trayMeeting")) {
    if (live.offers.meeting && !live.recording) items.push({ label: labels.startMeeting, action: "start-meeting" });
  }
  return items;
}

/** The system's power blocker, as Electron's powerSaveBlocker has it. */
export interface PowerBlocker {
  start(kind: "prevent-app-suspension"): number;
  stop(id: number): void;
}

/** The latest live state, and the power blocker held while it is busy. */
export class DesktopLiveState {
  private live: DesktopLive = NONE;
  private blocker: number | undefined;

  constructor(private readonly power: PowerBlocker, private readonly changed: (live: DesktopLive) => void) {}

  get(): DesktopLive {
    return this.live;
  }

  busy(): boolean {
    return busy(this.live);
  }

  /** Takes what the page sent; tells `changed` only when it differs. */
  set(value: unknown): void {
    const next = parseLive(value);
    if (JSON.stringify(next) === JSON.stringify(this.live)) return;
    this.live = next;
    if (busy(next) && this.blocker === undefined) this.blocker = this.power.start("prevent-app-suspension");
    if (!busy(next) && this.blocker !== undefined) {
      this.power.stop(this.blocker);
      this.blocker = undefined;
    }
    this.changed(next);
  }

  /** The page went (reloaded, signed out, its window replaced): nothing is live any more. */
  clear(): void {
    this.set(NONE);
  }
}
