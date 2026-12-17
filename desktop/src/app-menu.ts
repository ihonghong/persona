import type { EntryPreferences } from "./entry-preferences.js";
import type { MenuItemConstructorOptions } from "electron";
import { SHORTCUTS, TRAY, type NATIVE_ROLES, type ShortcutOn } from "./shell-actions.js";
import type { DesktopStrings } from "./strings.js";

type AppItem = Omit<MenuItemConstructorOptions, "role" | "submenu"> & {
  role?: typeof NATIVE_ROLES[number];
  submenu?: AppItem[];
};

/** The macOS menu keeps Electron's default roles even when no shortcuts are enabled. */
export function appMenuTemplate(
  platform: NodeJS.Platform,
  appName: string,
  strings: DesktopStrings,
  entries: EntryPreferences,
  actions: Readonly<Record<ShortcutOn<"view">, () => void>>,
): MenuItemConstructorOptions[] | null {
  if (platform !== "darwin") return null;
  const showLocate = entries.enabled("locateInSidebar");
  return [
    {
      label: appName, role: "appMenu", type: "submenu", submenu: [
        { label: strings.app_menu_about ?? "About Persona", role: "about", type: "normal" },
        { type: "separator" },
        { role: "services", type: "normal" },
        { type: "separator" },
        { label: strings.app_menu_hide ?? "Hide Persona", role: "hide", type: "normal" },
        { role: "hideOthers", type: "normal" },
        { role: "unhide", type: "normal" },
        { type: "separator" },
        { label: strings[TRAY.quit] ?? "Quit Persona", role: "quit", type: "normal" },
      ],
    },
    {
      role: "fileMenu", type: "submenu", submenu: [
        { role: "close", type: "normal" },
      ],
    },
    {
      role: "editMenu", type: "submenu", submenu: [
        { role: "undo", type: "normal" },
        { role: "redo", type: "normal" },
        { type: "separator" },
        { role: "cut", type: "normal" },
        { role: "copy", type: "normal" },
        { role: "paste", type: "normal" },
        { role: "pasteAndMatchStyle", type: "normal" },
        { role: "delete", type: "normal" },
        { role: "selectAll", type: "normal" },
        { type: "separator" },
        {
          label: "Substitutions", type: "submenu", submenu: [
            { role: "showSubstitutions", type: "normal" },
            { type: "separator" },
            { role: "toggleSmartQuotes", type: "normal" },
            { role: "toggleSmartDashes", type: "normal" },
            { role: "toggleTextReplacement", type: "normal" },
          ],
        },
        {
          label: "Speech", type: "submenu", submenu: [
            { role: "startSpeaking", type: "normal" },
            { role: "stopSpeaking", type: "normal" },
          ],
        },
      ],
    },
    {
      role: "viewMenu", type: "submenu", submenu: [
        { role: "reload", type: "normal" },
        { role: "forceReload", type: "normal" },
        { role: "toggleDevTools", type: "normal" },
        { type: "separator" },
        { role: "resetZoom", type: "normal" },
        { role: "zoomIn", type: "normal" },
        { role: "zoomOut", type: "normal" },
        { type: "separator" },
        { role: "togglefullscreen", type: "normal" },
        { type: "separator", visible: showLocate },
        { label: strings[SHORTCUTS.locateInSidebar.title] ?? "Locate Current Conversation in Sidebar", type: "normal", visible: showLocate, click: actions.locateInSidebar },
      ],
    },
    {
      role: "windowMenu", type: "submenu", submenu: [
        { role: "minimize", type: "normal" },
        { role: "zoom", type: "normal" },
        { type: "separator" },
        { role: "front", type: "normal" },
      ],
    },
  ] satisfies AppItem[];
}
