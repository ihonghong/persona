/**
 * Pure TypeScript / ArkTS-strict coordinator for extension `side_panel` pages (#29519):
 * placement parsing, per-extension panel toggle lookup, independent navigation stack with
 * `push_not_page` guard, remembered state across pages, and owner-scoped revocation cleanup.
 */

import { parseExtensionUploadSpec } from './ExtensionPageUploads.ts';
import type { ExtensionUploadSpec } from './ExtensionPageUploads.ts';

export type ExtensionSidePanelPresentation = 'split' | 'sheet';

export interface ExtensionSidePanelPlace {
  readonly key: string;
  readonly extensionId: string;
  readonly extensionName: string;
  readonly uiId: string;
  readonly title: string;
  readonly upload?: ExtensionUploadSpec;
}

export interface ExtensionSidePanelFrame {
  readonly uiId: string;
  readonly state: string;
  readonly title: string;
}

export interface ExtensionSidePanelStateSnapshot {
  readonly open: boolean;
  readonly owner: string;
  readonly place?: ExtensionSidePanelPlace;
  readonly stack: ExtensionSidePanelFrame[];
  readonly rememberedState: string;
}

export const SIDE_PANEL_SPLIT_MIN_WIDTH_VP: number = 840;
export const SIDE_PANEL_MAX_STACK_DEPTH: number = 8;

function asRecord(value: Object | null | undefined): Record<string, Object> | undefined {
  if (value === null || value === undefined || typeof value !== 'object' || Array.isArray(value)) {
    return undefined;
  }
  return value as Record<string, Object>;
}

function textVal(rec: Record<string, Object>, key: string): string {
  const val = rec[key];
  return typeof val === 'string' ? val as string : '';
}

/** Parses `placement === 'side_panel'` entries from `/api/v1/extensions/-/ui` responses. */
export function parseSidePanelPlaces(uiRows: readonly Object[], owner: string): ExtensionSidePanelPlace[] {
  const out: ExtensionSidePanelPlace[] = [];
  const seen = new Set<string>();
  for (let i = 0; i < uiRows.length; i++) {
    const row = asRecord(uiRows[i]);
    if (!row) continue;
    if (textVal(row, 'placement') !== 'side_panel') continue;
    const extensionId = textVal(row, 'extension') || textVal(row, 'plugin');
    const uiId = textVal(row, 'id');
    if (!extensionId || !uiId) continue;
    const key = JSON.stringify([owner, extensionId, uiId]);
    if (seen.has(key)) continue;
    seen.add(key);
    out.push({
      key: key,
      extensionId: extensionId,
      extensionName: textVal(row, 'extension_name'),
      uiId: uiId,
      title: textVal(row, 'title') || uiId,
      upload: parseExtensionUploadSpec(row['upload'])
    });
  }
  return out;
}

/** Finds an extension's offerable side panel excluding the currently viewed UI id. */
export function sidePanelForExtension(
  places: readonly ExtensionSidePanelPlace[],
  extensionId: string,
  currentUiId: string = ''
): ExtensionSidePanelPlace | undefined {
  if (!extensionId) return undefined;
  for (let i = 0; i < places.length; i++) {
    const p = places[i];
    if (p.extensionId === extensionId && p.uiId !== currentUiId) return p;
  }
  return undefined;
}

/** Subtitle alongside the panel header title matching Web `nameBesideTitle`. */
export function sidePanelSubtitle(extensionName: string, title: string): string {
  const cleanName = extensionName.trim();
  const cleanTitle = title.trim();
  if (!cleanName || cleanName === cleanTitle) return '';
  return cleanName;
}

/**
 * Enforces the server/web `push_not_page` contract:
 * inside a `side_panel`, an action may omit `ui` (pushing onto its own id) or push to a full page
 * (`nav_page`/`extension_page`), never to another `side_panel` contribution.
 */
export function canPushInSidePanel(
  places: readonly ExtensionSidePanelPlace[],
  extensionId: string,
  targetUiId: string,
  currentUiId: string
): boolean {
  if (!targetUiId || targetUiId === currentUiId) return true;
  for (let i = 0; i < places.length; i++) {
    const p = places[i];
    if (p.extensionId === extensionId && p.uiId === targetUiId) return false;
  }
  return true;
}

/** Selects inline side-by-side split pane on wide screens/tablets and sheet overlay on compact phones. */
export function sidePanelPresentationMode(viewportWidthVp: number): ExtensionSidePanelPresentation {
  return Number.isFinite(viewportWidthVp) && viewportWidthVp >= SIDE_PANEL_SPLIT_MIN_WIDTH_VP ? 'split' : 'sheet';
}

/** Owner-scoped coordinator preserving persistent side-panel stack & state across page navigation. */
export class ExtensionSidePanelCoordinator {
  private owner: string = '';
  private places: ExtensionSidePanelPlace[] = [];
  private isOpen: boolean = false;
  private activePlace: ExtensionSidePanelPlace | undefined = undefined;
  private stack: ExtensionSidePanelFrame[] = [];
  private rememberedStates: Map<string, string> = new Map<string, string>();
  lastError: string = '';

  setOwner(nextOwner: string): void {
    if (this.owner === nextOwner) return;
    this.owner = nextOwner;
    this.places = [];
    this.isOpen = false;
    this.activePlace = undefined;
    this.stack = [];
    this.lastError = '';
  }

  reconcilePlaces(nextPlaces: readonly ExtensionSidePanelPlace[], owner: string): void {
    if (this.owner !== owner) {
      this.setOwner(owner);
    }
    const copy: ExtensionSidePanelPlace[] = [];
    for (let i = 0; i < nextPlaces.length; i++) copy.push(nextPlaces[i]);
    this.places = copy;

    if (!this.isOpen || !this.activePlace) return;
    let updated: ExtensionSidePanelPlace | undefined = undefined;
    for (let i = 0; i < this.places.length; i++) {
      if (this.places[i].key === this.activePlace.key) {
        updated = this.places[i];
        break;
      }
    }
    if (!updated) {
      this.isOpen = false;
      this.activePlace = undefined;
      this.stack = [];
      return;
    }
    this.activePlace = updated;
  }

  openPlace(place: ExtensionSidePanelPlace): boolean {
    let authorized = false;
    for (let i = 0; i < this.places.length; i++) {
      if (this.places[i].key === place.key) {
        authorized = true;
        break;
      }
    }
    if (!authorized) {
      this.lastError = 'extension_side_panel_unavailable';
      return false;
    }
    this.lastError = '';
    const remembered = this.rememberedStates.get(place.key) || '';
    this.activePlace = place;
    this.isOpen = true;
    this.stack = [{ uiId: place.uiId, state: remembered, title: place.title }];
    return true;
  }

  close(): void {
    this.isOpen = false;
    this.lastError = '';
  }

  isPlaceOpen(place: ExtensionSidePanelPlace | undefined): boolean {
    return !!place && this.isOpen && this.activePlace?.key === place.key;
  }

  toggleForExtension(extensionId: string, currentUiId: string = ''): boolean {
    const candidate = sidePanelForExtension(this.places, extensionId, currentUiId);
    if (!candidate) return false;
    if (this.isPlaceOpen(candidate)) {
      this.close();
      return false;
    }
    return this.openPlace(candidate);
  }

  updateCurrentState(state: string): void {
    if (!this.activePlace || this.stack.length === 0) return;
    const topIdx = this.stack.length - 1;
    const top = this.stack[topIdx];
    this.stack[topIdx] = { uiId: top.uiId, state: state, title: top.title };
    if (this.stack.length === 1 && top.uiId === this.activePlace.uiId) {
      this.rememberedStates.set(this.activePlace.key, state);
    }
  }

  pushFrame(targetUiId: string, state: string = '', title: string = ''): boolean {
    if (!this.isOpen || !this.activePlace || this.stack.length === 0) return false;
    if (this.stack.length >= SIDE_PANEL_MAX_STACK_DEPTH) {
      this.lastError = 'extension_ui_stack_limit';
      return false;
    }
    const current = this.stack[this.stack.length - 1];
    const resolvedUi = targetUiId || current.uiId;
    if (!canPushInSidePanel(this.places, this.activePlace.extensionId, resolvedUi, this.activePlace.uiId)) {
      this.lastError = 'extension_side_panel_push_not_page';
      return false;
    }
    this.lastError = '';
    this.stack.push({
      uiId: resolvedUi,
      state: state,
      title: title || this.activePlace.title
    });
    return true;
  }

  popFrame(): boolean {
    if (!this.isOpen || this.stack.length <= 1) return false;
    this.stack.pop();
    this.lastError = '';
    return true;
  }

  rememberedStateFor(key: string): string {
    return this.rememberedStates.get(key) || '';
  }

  snapshot(): ExtensionSidePanelStateSnapshot {
    const stackCopy: ExtensionSidePanelFrame[] = [];
    for (let i = 0; i < this.stack.length; i++) stackCopy.push(this.stack[i]);
    return {
      open: this.isOpen,
      owner: this.owner,
      place: this.activePlace,
      stack: stackCopy,
      rememberedState: this.activePlace ? this.rememberedStateFor(this.activePlace.key) : ''
    };
  }
}
