import type { JSONStore } from "./store.js";
import { ISLAND, SHORTCUTS, type Shortcut } from "./shell-actions.js";

export type ShortcutSurface = typeof SHORTCUTS[Shortcut]["surface"];
type DesktopEntry = Shortcut | typeof ISLAND;
export type SavedEntries = Partial<Record<DesktopEntry, unknown>>;

export class EntryPreferences {
  private readonly choices: Partial<Record<DesktopEntry, boolean>> = {};
  private readonly shortcuts;

  constructor(private readonly platform: NodeJS.Platform, private readonly store: Pick<JSONStore, "update">, saved?: SavedEntries) {
    const mac = platform === "darwin";
    const keys = Object.keys(SHORTCUTS) as Shortcut[];
    this.shortcuts = keys.filter(key => mac || SHORTCUTS[key].surface === "tray");
    for (const key of this.shortcuts) this.choices[key] = saved?.[key] === true;
    this.choices[ISLAND] = mac && saved?.[ISLAND] === true;
  }

  enabled(key: DesktopEntry): boolean {
    return this.choices[key] === true;
  }

  settings() {
    return this.shortcuts.map(key => ({ key, ...SHORTCUTS[key], enabled: this.enabled(key) }));
  }

  // Only registered shortcuts may be written from local Settings. Keep the previous choice on disk errors.
  async setShortcut(key: unknown, enabled: unknown): Promise<ShortcutSurface> {
    const item = this.shortcuts.find(id => id === key);
    if (!item || typeof enabled !== "boolean") throw new TypeError("Invalid desktop shortcut");
    await this.save(item, enabled);
    return SHORTCUTS[item].surface;
  }

  async setIsland(enabled: boolean): Promise<void> {
    await this.save(ISLAND, this.platform === "darwin" && enabled);
  }

  private async save(key: DesktopEntry, enabled: boolean): Promise<void> {
    await this.store.update({ [key]: enabled });
    this.choices[key] = enabled;
  }
}
