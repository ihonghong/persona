import type { BrowserWindow, Event, Input, KeyboardEvent, Menu, WebContents } from "electron";
import { ZOOM, zoomRoles, type ZoomRole } from "./shell-actions.js";

const MIN_ZOOM = 0.25;
const DEFAULT_ZOOM = 1;
const MAX_ZOOM = 5;
// Chromium's standard page zoom steps.
const ZOOM_FACTORS = [MIN_ZOOM, 1 / 3, 0.5, 2 / 3, 0.75, 0.8, 0.9, DEFAULT_ZOOM, 1.1, 1.25, 1.5, 1.75, 2, 2.5, 3, 4, MAX_ZOOM];
const ZOOM_EPSILON = 0.0001;
// Older native menu steps are close to, but not exactly at, the browser presets.
const ZOOM_STEP_EPSILON = 0.005;

interface ZoomContents extends Pick<WebContents, "getZoomFactor" | "setZoomFactor" | "setZoomMode"> {
  on(event: "before-input-event", listener: (event: Event, input: Input) => void): void;
  on(event: "did-navigate", listener: () => void): void;
  once(event: "destroyed", listener: () => void): void;
}

function zoomAction(input: Input): ZoomRole | undefined {
  if (input.type !== "keyDown" || !input.control || input.alt || input.meta || input.isComposing) return;
  return zoomRoles.find(role => {
    const binding = ZOOM[role];
    return (!input.shift || binding.shift) && binding.keys.some(key => key === input.key);
  });
}

/** One local page zoom for the desktop windows, independent of Chromium's per-origin zoom. */
export class WindowZoom {
  private factor: number | undefined;
  private saving: Promise<void> | undefined;
  private readonly windows = new Set<ZoomContents>();
  private readonly enabled: boolean;

  constructor(platform: NodeJS.Platform, private readonly save: (factor: number) => Promise<void>) {
    this.enabled = platform === "win32" || platform === "linux";
  }

  restore(saved: unknown): void {
    if (this.factor === undefined && typeof saved === "number" && saved >= MIN_ZOOM && saved <= MAX_ZOOM) {
      this.factor = saved;
      this.applyToWindows(saved, true);
    }
  }

  pendingSave(): Promise<void> | undefined { return this.saving; }

  connectMenu(menu: Menu | null): void {
    if (!this.enabled || !menu) return;
    // Keep Electron's menu, including the roles, labels and accelerators it provides.
    for (const item of menu.items.flatMap(group => group.submenu?.items ?? [])) {
      const role = item.role?.toLowerCase();
      const action = zoomRoles.find(key => key.toLowerCase() === role);
      if (!action) continue;
      const nativeClick = item.click.bind(item);
      item.click = (event: KeyboardEvent, window: BrowserWindow | null, focusedContents: WebContents | null) => {
        const contents = focusedContents ?? window?.webContents;
        if (contents && this.windows.has(contents)) this.change(contents, action);
        else nativeClick(event, window, focusedContents);
      };
    }
  }

  attach(contents: ZoomContents): void {
    if (!this.enabled) return;
    this.windows.add(contents);
    // With no desktop preference yet, leave settings from older Electron builds in place.
    if (this.factor !== undefined) {
      contents.setZoomMode("isolated");
      contents.setZoomFactor(this.factor);
    }
    contents.on("did-navigate", () => {
      if (this.factor !== undefined) contents.setZoomFactor(this.factor);
    });
    contents.once("destroyed", () => this.windows.delete(contents));
    // Consume zoom shortcuts before either the page or an optional native menu can handle them.
    contents.on("before-input-event", (event, input) => {
      const action = zoomAction(input);
      if (!action) return;
      event.preventDefault();
      this.change(contents, action);
    });
  }

  private change(contents: ZoomContents, action: ZoomRole): void {
    const current = contents.getZoomFactor();
    let next = DEFAULT_ZOOM;
    if (action === "zoomIn") next = ZOOM_FACTORS.find(factor => factor > current * (1 + ZOOM_STEP_EPSILON)) ?? MAX_ZOOM;
    if (action === "zoomOut") next = ZOOM_FACTORS.findLast(factor => factor < current * (1 - ZOOM_STEP_EPSILON)) ?? MIN_ZOOM;
    if (next === this.factor && Math.abs(current - next) < ZOOM_EPSILON) return;
    const firstChange = this.factor === undefined;
    this.factor = next;
    this.applyToWindows(next, firstChange);
    // A disk failure must leave the live zoom usable.
    const saving = this.save(next).catch(() => {});
    this.saving = saving;
    void saving.then(() => {
      if (this.saving === saving) this.saving = undefined;
    });
  }

  private applyToWindows(factor: number, isolate: boolean): void {
    for (const window of this.windows) {
      if (isolate) window.setZoomMode("isolated");
      window.setZoomFactor(factor);
    }
  }
}
