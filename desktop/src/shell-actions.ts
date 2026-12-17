import type { DesktopLiveAction, DesktopRingAction } from "../../spec/desktop-bridge.js";
import type { MenuItemConstructorOptions } from "electron";

// Local Settings owns only these opt-ins. Notifications owns the island window.
// A surface can be optional without making any of its in-progress controls optional.
export const SHORTCUTS = {
  trayCall: { title: "tray_call", hint: "shortcut_call_help", surface: "tray" },
  trayMeeting: { title: "tray_start_meeting", hint: "shortcut_meeting_help", surface: "tray" },
  locateInSidebar: { title: "view_locate_in_sidebar", hint: "shortcut_locate_help", surface: "view" },
  fileMenu: { title: "shortcut_files", hint: "shortcut_files_help", surface: "file" },
} as const;
export type Shortcut = keyof typeof SHORTCUTS;
export type ShortcutOn<Surface extends typeof SHORTCUTS[Shortcut]["surface"]> = {
  [K in Shortcut]: typeof SHORTCUTS[K]["surface"] extends Surface ? K : never
}[Shortcut];
export const ISLAND = "island";

export const FILE = {
  browser: "file_play_browser", player: "file_play_default", reveal: "file_show_finder",
} as const;

// Always reachable. Open brings back the current window, connects or returns to recovery.
// Only the updater phase decides when Check and Restart are offered.
export const TRAY = { open: "tray_open", quit: "tray_quit" } as const;
export const UPDATE = { check: "update_check", restart: "update_restart" } as const;

// Electron supplies the native accelerators. Only Windows and Linux intercept local zoom keys.
export const ZOOM = {
  zoomIn: { keys: ["=", "+"], shift: true },
  zoomOut: { keys: ["-"], shift: false },
  resetZoom: { keys: ["0"], shift: false },
} as const;
export type ZoomRole = keyof typeof ZOOM;
export const zoomRoles = Object.keys(ZOOM) as ZoomRole[];

export const NATIVE_ROLES = [
  "appMenu", "about", "services", "hide", "hideOthers", "unhide", "quit",
  "fileMenu", "close", "editMenu", "undo", "redo", "cut", "copy", "paste", "pasteAndMatchStyle",
  "delete", "selectAll", "showSubstitutions", "toggleSmartQuotes", "toggleSmartDashes",
  "toggleTextReplacement", "startSpeaking", "stopSpeaking",
  "viewMenu", "reload", "forceReload", "toggleDevTools", ...zoomRoles, "togglefullscreen",
  "windowMenu", "minimize", "zoom", "front",
] as const satisfies readonly MenuItemConstructorOptions["role"][];

// A bridge verb alone grants no placement. Each host binds only the verbs in its column.
// The island's row opens the session and its buttons use their existing tones.
type LivePlacement = {
  tray?: "required" | ShortcutOn<"tray">;
  island?: "row" | "green" | "red" | "plain";
};
export const LIVE = {
  call: { tray: "trayCall" },
  "start-meeting": { tray: "trayMeeting" },
  mute: { tray: "required", island: "plain" },
  unmute: { tray: "required", island: "plain" },
  "hang-up": { tray: "required", island: "red" },
  "stop-recording": { tray: "required", island: "red" },
  "pause-recording": { island: "plain" },
  "resume-recording": { island: "plain" },
  answer: { island: "green" },
  decline: { island: "red" },
  open: { island: "row" },
} as const satisfies Partial<Record<DesktopLiveAction | DesktopRingAction, LivePlacement>>;

type OnHost<H extends keyof LivePlacement> = {
  [K in keyof typeof LIVE]: H extends keyof typeof LIVE[K] ? K : never
}[keyof typeof LIVE];
export type TrayLiveAction = OnHost<"tray">;
export type IslandLiveAction = OnHost<"island">;
