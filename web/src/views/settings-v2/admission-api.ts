// Typed client & pure validation for GET/PUT /api/v1/assistant/admission (#26889).
// Lives inside the lazy Settings v2 Admission chunk so FIRST_SCREEN_BUDGET is untouched.
import { ApiError, api } from "../../lib/api";
import { MANAGER_HEADER } from "../../lib/manager-choice";

export const BYTES_PER_GIB = 1024 * 1024 * 1024;
export const MAX_WINDOWS_PER_LEVEL = 16;
export const ISO_WEEKDAYS = [1, 2, 3, 4, 5, 6, 7] as const;
export type IsoWeekday = (typeof ISO_WEEKDAYS)[number];

export type AdmissionTimezoneSource =
  | "window"
  | "machine"
  | "node"
  | "settings"
  | "assistant"
  | "utc";

export interface AdmissionWindow {
  name?: string;
  start: string;
  end: string;
  days?: number[];
  timezone?: string;
  min_memory_bytes?: number;
  max_claude_procs?: number;
  load_per_core?: number;
  max_swap_percent?: number;
  min_free_disk_bytes?: number;
}

export interface MachineAdmission {
  min_memory_bytes?: number;
  max_claude_procs?: number;
  load_per_core?: number;
  max_swap_percent?: number;
  min_free_disk_bytes?: number;
  dedicated_capabilities?: string[];
  windows?: AdmissionWindow[];
  timezone?: string;
}

export interface AdmissionSettings {
  revision?: number;
  enabled?: boolean;
  load_per_core?: number;
  max_swap_percent?: number;
  direction_cap?: number;
  direction_cap_by_direction?: Record<string, number>;
  direction_cap_by_project?: Record<string, number>;
  min_memory_bytes?: number;
  max_claude_procs?: number;
  hub_min_memory_bytes?: number;
  hub_max_claude_procs?: number;
  hub_as_worker?: boolean | null;
  min_free_disk_bytes?: number;
  windows?: AdmissionWindow[];
  timezone?: string;
  machines?: Record<string, MachineAdmission>;
  launcher_groups?: unknown[];
  runtime_busy_max_wait_minutes?: number;
  [key: string]: unknown;
}

export interface AdmissionDefaults {
  min_memory_bytes: number;
  hub_min_memory_bytes: number;
  darwin_min_memory_bytes: number;
  max_claude_procs: number;
  hub_max_claude_procs: number;
  load_per_core: number;
  max_swap_percent: number;
}

export interface AdmissionEffective {
  min_memory_bytes: number;
  max_claude_procs: number;
  load_per_core: number;
  max_swap_percent: number;
  min_free_disk_bytes: number;
}

export interface AdmissionMachineView {
  id: string;
  name?: string;
  os?: string;
  is_hub: boolean;
  effective: AdmissionEffective;
  dedicated_capabilities?: string[];
  active_window?: string;
  timezone?: string;
  timezone_source?: AdmissionTimezoneSource | string;
}

export interface AdmissionView {
  revision: number;
  settings: AdmissionSettings;
  defaults: AdmissionDefaults;
  machines: AdmissionMachineView[];
}

export interface ThresholdDraft {
  minMemoryGiB: string;
  maxProcs: string;
  loadPerCore: string;
  maxSwapPercent: string;
  minFreeDiskGiB: string;
}

export interface WindowDraft extends ThresholdDraft {
  id: string;
  name: string;
  start: string;
  end: string;
  days: number[];
  timezone: string;
}

export interface MachineDraft extends ThresholdDraft {
  timezone: string;
  windows: WindowDraft[];
}

export interface AdmissionDraft {
  global: MachineDraft;
  machines: Record<string, MachineDraft>;
}

export type AdmissionFieldKey =
  | "min_memory_bytes"
  | "max_claude_procs"
  | "load_per_core"
  | "max_swap_percent"
  | "min_free_disk_bytes"
  | "timezone"
  | "start"
  | "end";

export type AdmissionValidationIssue =
  | { scope: string; windowId?: string; code: "positive" | "positive_int" | "swap_range" | "clock_time"; field: AdmissionFieldKey }
  | { scope: string; windowId?: string; code: "same_time"; value: string }
  | { scope: string; windowId?: string; code: "timezone"; field: "timezone"; value: string }
  | { scope: string; windowId?: string; code: "dup_window_name"; name: string }
  | { scope: string; windowId?: string; code: "max_windows"; max: number }
  | { scope: string; windowId?: string; code: "overlap"; a: string; b: string };

const CLOCK_TIME_RE = /^(?:[01][0-9]|2[0-3]):[0-5][0-9]$/;
const WEEK_MINUTES = 7 * 24 * 60;
let nextWindowUid = 1;

export function createWindowDraft(partial?: Partial<WindowDraft>): WindowDraft {
  return {
    id: partial?.id ?? `w-${nextWindowUid++}`,
    name: partial?.name ?? "",
    start: partial?.start ?? "09:00",
    end: partial?.end ?? "18:00",
    days: partial?.days ? [...partial.days] : [],
    timezone: partial?.timezone ?? "",
    minMemoryGiB: partial?.minMemoryGiB ?? "",
    maxProcs: partial?.maxProcs ?? "",
    loadPerCore: partial?.loadPerCore ?? "",
    maxSwapPercent: partial?.maxSwapPercent ?? "",
    minFreeDiskGiB: partial?.minFreeDiskGiB ?? "",
  };
}

export function emptyMachineDraft(): MachineDraft {
  return {
    minMemoryGiB: "",
    maxProcs: "",
    loadPerCore: "",
    maxSwapPercent: "",
    minFreeDiskGiB: "",
    timezone: "",
    windows: [],
  };
}

export function bytesToGiBString(bytes?: number | null): string {
  if (typeof bytes !== "number" || !Number.isFinite(bytes) || bytes <= 0) return "";
  const gib = bytes / BYTES_PER_GIB;
  return String(Number(gib.toFixed(2)));
}

export function formatBytesAsGiB(bytes?: number | null): string {
  const s = bytesToGiBString(bytes);
  return s ? `${s} GiB` : "";
}

export function formatPositiveNumber(value?: number | null): string {
  if (typeof value !== "number" || !Number.isFinite(value) || value <= 0) return "";
  return String(Number(value.toFixed(2)));
}

export function isValidClockTime(value: string): boolean {
  return CLOCK_TIME_RE.test(value);
}

export function clockMinutes(value: string): number {
  if (!isValidClockTime(value)) return -1;
  return Number(value.slice(0, 2)) * 60 + Number(value.slice(3, 5));
}

export function isOvernightWindow(start: string, end: string): boolean {
  const s = clockMinutes(start);
  const e = clockMinutes(end);
  return s >= 0 && e >= 0 && s > e;
}

export function isValidIanaTimezone(tz: string): boolean {
  const trimmed = tz.trim();
  if (!trimmed) return true;
  try {
    new Intl.DateTimeFormat("en-US", { timeZone: trimmed });
    return true;
  } catch {
    return false;
  }
}

export function isAdmissionConflictError(err: unknown): boolean {
  return err instanceof ApiError && err.status === 409;
}

function toWindowDraft(w: AdmissionWindow): WindowDraft {
  return createWindowDraft({
    name: w.name ?? "",
    start: w.start ?? "",
    end: w.end ?? "",
    days: Array.isArray(w.days) ? w.days.filter((d) => Number.isInteger(d) && d >= 1 && d <= 7) : [],
    timezone: w.timezone ?? "",
    minMemoryGiB: bytesToGiBString(w.min_memory_bytes),
    maxProcs: formatPositiveNumber(w.max_claude_procs),
    loadPerCore: formatPositiveNumber(w.load_per_core),
    maxSwapPercent: formatPositiveNumber(w.max_swap_percent),
    minFreeDiskGiB: bytesToGiBString(w.min_free_disk_bytes),
  });
}

function diskBytesToGiBString(bytes?: number | null, allowZero = false): string {
  if (allowZero && bytes === 0) return "0";
  return bytesToGiBString(bytes);
}

function toMachineDraft(m?: MachineAdmission): MachineDraft {
  if (!m) return emptyMachineDraft();
  return {
    minMemoryGiB: bytesToGiBString(m.min_memory_bytes),
    maxProcs: formatPositiveNumber(m.max_claude_procs),
    loadPerCore: formatPositiveNumber(m.load_per_core),
    maxSwapPercent: formatPositiveNumber(m.max_swap_percent),
    minFreeDiskGiB: diskBytesToGiBString(m.min_free_disk_bytes, true),
    timezone: m.timezone ?? "",
    windows: Array.isArray(m.windows) ? m.windows.map(toWindowDraft) : [],
  };
}

export function settingsToDraft(settings: AdmissionSettings | null | undefined): AdmissionDraft {
  const s = settings ?? {};
  const machines: Record<string, MachineDraft> = {};
  if (s.machines && typeof s.machines === "object") {
    for (const [id, entry] of Object.entries(s.machines)) {
      if (!id.trim()) continue;
      machines[id] = toMachineDraft(entry);
    }
  }
  return {
    global: {
      minMemoryGiB: bytesToGiBString(s.min_memory_bytes),
      maxProcs: formatPositiveNumber(s.max_claude_procs),
      loadPerCore: formatPositiveNumber(s.load_per_core),
      maxSwapPercent: formatPositiveNumber(s.max_swap_percent),
      minFreeDiskGiB: bytesToGiBString(s.min_free_disk_bytes),
      timezone: s.timezone ?? "",
      windows: Array.isArray(s.windows) ? s.windows.map(toWindowDraft) : [],
    },
    machines,
  };
}

function parsePositiveFloat(raw: string): { ok: true; value?: number } | { ok: false } {
  const trimmed = raw.trim();
  if (!trimmed) return { ok: true, value: undefined };
  const n = Number(trimmed);
  if (!Number.isFinite(n) || n <= 0) return { ok: false };
  return { ok: true, value: n };
}

function parsePositiveInt(raw: string): { ok: true; value?: number } | { ok: false } {
  const trimmed = raw.trim();
  if (!trimmed) return { ok: true, value: undefined };
  if (!/^\d+$/.test(trimmed)) return { ok: false };
  const n = Number(trimmed);
  if (!Number.isSafeInteger(n) || n <= 0) return { ok: false };
  return { ok: true, value: n };
}

function parseSwapPercent(raw: string): { ok: true; value?: number } | { ok: false } {
  const parsed = parsePositiveFloat(raw);
  if (!parsed.ok) return { ok: false };
  if (parsed.value !== undefined && parsed.value > 100) return { ok: false };
  return parsed;
}

function parseGiBBytes(raw: string, allowZero = false): { ok: true; value?: number } | { ok: false } {
  const trimmed = raw.trim();
  if (!trimmed) return { ok: true, value: undefined };
  const n = Number(trimmed);
  if (!Number.isFinite(n) || (allowZero ? n < 0 : n <= 0)) return { ok: false };
  if (n === 0) return { ok: true, value: 0 };
  const bytes = Math.round(n * BYTES_PER_GIB);
  if (!Number.isFinite(bytes) || bytes <= 0) return { ok: false };
  return { ok: true, value: bytes };
}

/** Reference Mondays in northern & southern DST seasons (matching Go admissionline.overlapWeeks). */
const OVERLAP_REF_UTC = [
  Date.UTC(2026, 0, 5, 12, 0, 0),
  Date.UTC(2026, 6, 6, 12, 0, 0),
];

function timezoneOffsetMinutesAt(tz: string, utcMs: number): number {
  const trimmed = tz.trim();
  if (!trimmed) return 0;
  try {
    const parts = new Intl.DateTimeFormat("en-US", {
      timeZone: trimmed,
      year: "numeric",
      month: "2-digit",
      day: "2-digit",
      hour: "2-digit",
      minute: "2-digit",
      hour12: false,
    }).formatToParts(new Date(utcMs));
    const get = (type: string) => Number(parts.find((p) => p.type === type)?.value ?? 0);
    const hour = get("hour") === 24 ? 0 : get("hour");
    const asUtc = Date.UTC(get("year"), get("month") - 1, get("day"), hour, get("minute"));
    return Math.round((asUtc - utcMs) / 60_000);
  } catch {
    return 0;
  }
}

function localWeekIntervals(w: Pick<AdmissionWindow, "start" | "end" | "days">): [number, number][] {
  const start = clockMinutes(w.start);
  const end = clockMinutes(w.end);
  if (start < 0 || end < 0 || start === end) return [];
  const days = w.days && w.days.length > 0 ? w.days : [1, 2, 3, 4, 5, 6, 7];
  const out: [number, number][] = [];
  for (const d of days) {
    const base = (d - 1) * 1440;
    if (start < end) {
      out.push([base + start, base + end]);
    } else {
      const s = base + start;
      const e = base + 1440 + end;
      if (e <= WEEK_MINUTES) {
        out.push([s, e]);
      } else {
        out.push([s, WEEK_MINUTES]);
        out.push([0, e - WEEK_MINUTES]);
      }
    }
  }
  return out;
}

function shiftWeekIntervals(intervals: readonly [number, number][], shiftMinutes: number): [number, number][] {
  const mod = ((shiftMinutes % WEEK_MINUTES) + WEEK_MINUTES) % WEEK_MINUTES;
  if (mod === 0) return intervals.map(([s, e]) => [s, e]);
  const out: [number, number][] = [];
  for (const [s, e] of intervals) {
    const ns = s + mod;
    const ne = e + mod;
    if (ne <= WEEK_MINUTES) {
      out.push([ns, ne]);
    } else if (ns >= WEEK_MINUTES) {
      out.push([ns - WEEK_MINUTES, ne - WEEK_MINUTES]);
    } else {
      out.push([ns, WEEK_MINUTES]);
      out.push([0, ne - WEEK_MINUTES]);
    }
  }
  return out;
}

function intervalsOverlap(a: readonly [number, number][], b: readonly [number, number][]): boolean {
  for (const [s1, e1] of a) {
    for (const [s2, e2] of b) {
      if (s1 < e2 && s2 < e1) return true;
    }
  }
  return false;
}

/** Reports whether two valid windows at the same level overlap at any minute of the week. Adjacent windows return false. */
export function windowsOverlap(
  a: Pick<AdmissionWindow, "start" | "end" | "days" | "timezone">,
  b: Pick<AdmissionWindow, "start" | "end" | "days" | "timezone">,
): boolean {
  const intA = localWeekIntervals(a);
  const intB = localWeekIntervals(b);
  if (intA.length === 0 || intB.length === 0) return false;
  const tzA = (a.timezone ?? "").trim();
  const tzB = (b.timezone ?? "").trim();
  if (tzA === tzB) {
    return intervalsOverlap(intA, intB);
  }
  for (const refMs of OVERLAP_REF_UTC) {
    const shiftA = -timezoneOffsetMinutesAt(tzA, refMs);
    const shiftB = -timezoneOffsetMinutesAt(tzB, refMs);
    if (intervalsOverlap(shiftWeekIntervals(intA, shiftA), shiftWeekIntervals(intB, shiftB))) {
      return true;
    }
  }
  return false;
}

function windowDisplayLabel(w: Pick<WindowDraft, "name">, index: number): string {
  const trimmed = w.name.trim();
  return trimmed ? `"${trimmed}"` : `#${index + 1}`;
}

function validateThresholds(
  draft: ThresholdDraft,
  scope: string,
  issues: AdmissionValidationIssue[],
  windowId?: string,
): {
  min_memory_bytes?: number;
  max_claude_procs?: number;
  load_per_core?: number;
  max_swap_percent?: number;
  min_free_disk_bytes?: number;
} {
  const out: {
    min_memory_bytes?: number;
    max_claude_procs?: number;
    load_per_core?: number;
    max_swap_percent?: number;
    min_free_disk_bytes?: number;
  } = {};

  const mem = parseGiBBytes(draft.minMemoryGiB);
  if (!mem.ok) issues.push({ scope, windowId, code: "positive", field: "min_memory_bytes" });
  else if (mem.value !== undefined) out.min_memory_bytes = mem.value;

  const procs = parsePositiveInt(draft.maxProcs);
  if (!procs.ok) issues.push({ scope, windowId, code: "positive_int", field: "max_claude_procs" });
  else if (procs.value !== undefined) out.max_claude_procs = procs.value;

  const load = parsePositiveFloat(draft.loadPerCore);
  if (!load.ok) issues.push({ scope, windowId, code: "positive", field: "load_per_core" });
  else if (load.value !== undefined) out.load_per_core = load.value;

  const swap = parseSwapPercent(draft.maxSwapPercent);
  if (!swap.ok) issues.push({ scope, windowId, code: "swap_range", field: "max_swap_percent" });
  else if (swap.value !== undefined) out.max_swap_percent = swap.value;

  const allowDiskZero = !windowId && scope !== "global";
  const disk = parseGiBBytes(draft.minFreeDiskGiB, allowDiskZero);
  if (!disk.ok) issues.push({ scope, windowId, code: "positive", field: "min_free_disk_bytes" });
  else if (disk.value !== undefined) out.min_free_disk_bytes = disk.value;

  return out;
}

function validateAndSerializeLevel(
  level: MachineDraft,
  scope: string,
  issues: AdmissionValidationIssue[],
): MachineAdmission {
  const thresholds = validateThresholds(level, scope, issues);
  const out: MachineAdmission = { ...thresholds };

  const tz = level.timezone.trim();
  if (tz) {
    if (!isValidIanaTimezone(tz)) {
      issues.push({ scope, code: "timezone", field: "timezone", value: tz });
    } else {
      out.timezone = tz;
    }
  }

  if (level.windows.length > MAX_WINDOWS_PER_LEVEL) {
    issues.push({ scope, code: "max_windows", max: MAX_WINDOWS_PER_LEVEL });
  }

  const seenNames = new Set<string>();
  const serializedWindows: AdmissionWindow[] = [];
  const validForOverlap: { index: number; draft: WindowDraft; wire: AdmissionWindow }[] = [];

  for (let i = 0; i < level.windows.length; i++) {
    const w = level.windows[i];
    const start = w.start.trim();
    const end = w.end.trim();
    const name = w.name.trim();
    let timeValid = true;

    if (name) {
      if (seenNames.has(name)) {
        issues.push({ scope, windowId: w.id, code: "dup_window_name", name });
      } else {
        seenNames.add(name);
      }
    }

    if (!isValidClockTime(start)) {
      issues.push({ scope, windowId: w.id, code: "clock_time", field: "start" });
      timeValid = false;
    }
    if (!isValidClockTime(end)) {
      issues.push({ scope, windowId: w.id, code: "clock_time", field: "end" });
      timeValid = false;
    }
    if (timeValid && start === end) {
      issues.push({ scope, windowId: w.id, code: "same_time", value: start });
      timeValid = false;
    }

    const wtz = w.timezone.trim();
    let tzValid = true;
    if (wtz && !isValidIanaTimezone(wtz)) {
      issues.push({ scope, windowId: w.id, code: "timezone", field: "timezone", value: wtz });
      tzValid = false;
    }

    const wLimits = validateThresholds(w, scope, issues, w.id);
    const days = [...new Set(w.days.filter((d) => Number.isInteger(d) && d >= 1 && d <= 7))].sort((a, b) => a - b);

    const wire: AdmissionWindow = {
      ...(name ? { name } : {}),
      start,
      end,
      ...(days.length > 0 ? { days } : {}),
      ...(wtz ? { timezone: wtz } : {}),
      ...wLimits,
    };
    serializedWindows.push(wire);
    if (timeValid && tzValid) {
      validForOverlap.push({ index: i, draft: w, wire });
    }
  }

  for (let i = 0; i < validForOverlap.length; i++) {
    for (let j = i + 1; j < validForOverlap.length; j++) {
      const first = validForOverlap[i];
      const second = validForOverlap[j];
      if (windowsOverlap(first.wire, second.wire)) {
        issues.push({
          scope,
          windowId: second.draft.id,
          code: "overlap",
          a: windowDisplayLabel(first.draft, first.index),
          b: windowDisplayLabel(second.draft, second.index),
        });
      }
    }
  }

  if (serializedWindows.length > 0) {
    out.windows = serializedWindows;
  }

  return out;
}

function isEmptyMachineAdmission(m: MachineAdmission): boolean {
  return (
    m.min_memory_bytes === undefined &&
    m.max_claude_procs === undefined &&
    m.load_per_core === undefined &&
    m.max_swap_percent === undefined &&
    m.min_free_disk_bytes === undefined &&
    (!m.dedicated_capabilities || m.dedicated_capabilities.length === 0) &&
    !m.timezone &&
    (!m.windows || m.windows.length === 0)
  );
}

/** Validates the draft and builds a clean AdmissionSettings payload preserving untouched server fields. */
export function buildValidatedSettings(
  baseSettings: AdmissionSettings | null | undefined,
  draft: AdmissionDraft,
): { settings: AdmissionSettings; issues: AdmissionValidationIssue[] } {
  const issues: AdmissionValidationIssue[] = [];
  const globalLevel = validateAndSerializeLevel(draft.global, "global", issues);

  // Preserve unrelated server fields (e.g. direction_cap, launcher_groups, hub_*, enabled) without mutating them.
  const next: AdmissionSettings = { ...(baseSettings ?? {}) };
  delete next.revision;

  const assignOrDelete = <K extends keyof AdmissionSettings>(key: K, value: AdmissionSettings[K] | undefined) => {
    if (value === undefined) delete next[key];
    else next[key] = value;
  };

  assignOrDelete("min_memory_bytes", globalLevel.min_memory_bytes);
  assignOrDelete("max_claude_procs", globalLevel.max_claude_procs);
  assignOrDelete("load_per_core", globalLevel.load_per_core);
  assignOrDelete("max_swap_percent", globalLevel.max_swap_percent);
  assignOrDelete("min_free_disk_bytes", globalLevel.min_free_disk_bytes);
  assignOrDelete("timezone", globalLevel.timezone);
  assignOrDelete("windows", globalLevel.windows);

  const machinesOut: Record<string, MachineAdmission> = {};
  for (const [id, mDraft] of Object.entries(draft.machines)) {
    const trimmedId = id.trim();
    if (!trimmedId) continue;
    const serialized = validateAndSerializeLevel(mDraft, trimmedId, issues);
    const prevDedicated = baseSettings?.machines?.[trimmedId]?.dedicated_capabilities;
    if (Array.isArray(prevDedicated) && prevDedicated.length > 0) {
      serialized.dedicated_capabilities = [...prevDedicated];
    }
    if (!isEmptyMachineAdmission(serialized)) {
      machinesOut[trimmedId] = serialized;
    }
  }
  if (Object.keys(machinesOut).length > 0) {
    next.machines = machinesOut;
  } else {
    delete next.machines;
  }

  return { settings: next, issues };
}

/** Stable comparison snapshot to detect unsaved edits reliably. */
export function serializeDraftForCompare(draft: AdmissionDraft): string {
  const normLevel = (level: MachineDraft) => ({
    minMemoryGiB: level.minMemoryGiB.trim(),
    maxProcs: level.maxProcs.trim(),
    loadPerCore: level.loadPerCore.trim(),
    maxSwapPercent: level.maxSwapPercent.trim(),
    minFreeDiskGiB: level.minFreeDiskGiB.trim(),
    timezone: level.timezone.trim(),
    windows: level.windows.map((w) => ({
      name: w.name.trim(),
      start: w.start.trim(),
      end: w.end.trim(),
      days: [...w.days].sort((a, b) => a - b),
      timezone: w.timezone.trim(),
      minMemoryGiB: w.minMemoryGiB.trim(),
      maxProcs: w.maxProcs.trim(),
      loadPerCore: w.loadPerCore.trim(),
      maxSwapPercent: w.maxSwapPercent.trim(),
      minFreeDiskGiB: w.minFreeDiskGiB.trim(),
    })),
  });
  const machineEntries = Object.entries(draft.machines)
    .map(([id, m]) => [id.trim(), normLevel(m)] as const)
    .filter(([, m]) => (
      m.minMemoryGiB !== "" ||
      m.maxProcs !== "" ||
      m.loadPerCore !== "" ||
      m.maxSwapPercent !== "" ||
      m.minFreeDiskGiB !== "" ||
      m.timezone !== "" ||
      m.windows.length > 0
    ))
    .sort(([a], [b]) => a.localeCompare(b));

  return JSON.stringify({
    global: normLevel(draft.global),
    machines: machineEntries,
  });
}

export function machineHasOverrides(draft: MachineDraft | undefined): boolean {
  if (!draft) return false;
  return Boolean(
    draft.minMemoryGiB.trim() ||
    draft.maxProcs.trim() ||
    draft.loadPerCore.trim() ||
    draft.maxSwapPercent.trim() ||
    draft.minFreeDiskGiB.trim() ||
    draft.timezone.trim() ||
    draft.windows.length > 0,
  );
}

export function fetchAdmissionView(
  manager: string,
  options?: { signal?: AbortSignal; dedupe?: boolean },
): Promise<AdmissionView> {
  return api<AdmissionView>("/assistant/admission", {
    headers: { [MANAGER_HEADER]: manager },
    signal: options?.signal,
    dedupe: options?.dedupe ?? false,
  });
}

export function saveAdmissionSettings(
  manager: string,
  expectedRevision: number,
  settings: AdmissionSettings,
  signal?: AbortSignal,
): Promise<AdmissionView> {
  return api<AdmissionView>("/assistant/admission", {
    method: "PUT",
    headers: { [MANAGER_HEADER]: manager },
    json: { expected_revision: expectedRevision, settings },
    signal,
  });
}
