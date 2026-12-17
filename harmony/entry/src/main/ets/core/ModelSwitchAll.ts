/**
 * Pure TypeScript Switch-All Models contract matching `schema/wire/model-switch-all.schema.json`
 * (#33671, #33740, #33872). Zero ArkUI imports and ArkTS-strict compliant.
 */

export type ModelSwitchSourceGroup = 'launcher' | 'managed' | 'api';

export type ModelSwitchSourceHealth = 'ok' | 'limited' | 'down' | 'unknown';

export type ModelSwitchTargetKind = 'default' | 'override' | 'routine' | 'preset' | 'conversation' | 'unknown';

export type ModelSwitchSkipCode =
  | 'already_matches'
  | 'incompatible'
  | 'read_only'
  | 'triage_in_use'
  | 'launcher_required'
  | 'invalid_model'
  | 'no_active_profile'
  | 'balanced_kept'
  | 'background_kept'
  | 'keeps_its_agent'
  | 'pinned_direction'
  | 'pinned_conversation'
  | 'unknown';

export interface ModelSwitchSourceModel {
  readonly id: string;
  readonly name: string;
  readonly efforts: readonly string[];
  readonly defaultEffort: string;
}

export interface ModelSwitchSource {
  readonly provider: string;
  readonly name: string;
  readonly group: ModelSwitchSourceGroup;
  readonly agent: string;
  readonly health: ModelSwitchSourceHealth;
  readonly healthNote: string;
  readonly models: readonly ModelSwitchSourceModel[];
}

export interface ModelSwitchSourcesSnapshot {
  readonly sources: readonly ModelSwitchSource[];
  readonly balanced: boolean;
  readonly backgroundOptIn: boolean;
}

export interface ModelSwitchSourceTarget {
  readonly provider: string;
  readonly model?: string;
  readonly effort?: string;
}

export interface BuildModelSwitchAllRequestOptions {
  readonly provider: string;
  readonly expectedRevision: string;
  readonly dryRun: boolean;
  readonly model?: string;
  readonly effort?: string;
  readonly sources?: readonly ModelSwitchSourceTarget[];
  readonly backgroundOptIn: boolean;
  readonly includeBackground?: boolean;
  readonly includeOverrides?: boolean;
  readonly includeTiers?: boolean;
  readonly tiersOnly?: boolean;
}

export interface ModelSwitchSkippedEntry {
  readonly kind: ModelSwitchTargetKind;
  readonly id: string;
  readonly name: string;
  readonly code: ModelSwitchSkipCode;
  readonly reason: string;
}

export interface PartitionedModelSwitchSkips {
  readonly keptByDefault: readonly ModelSwitchSkippedEntry[];
  readonly otherSkips: readonly ModelSwitchSkippedEntry[];
}

export interface ModelSwitchAllSummary {
  readonly dryRun: boolean;
  readonly applied: boolean;
  readonly revision: string;
  readonly changesCount: number;
  readonly skipped: readonly ModelSwitchSkippedEntry[];
  readonly undoReceipt: string;
}

function asRecord(value: Object | undefined | null): Record<string, Object> | undefined {
  if (!value || typeof value !== 'object' || Array.isArray(value)) return undefined;
  return value as Record<string, Object>;
}

function readText(raw: Record<string, Object> | undefined, key: string): string {
  if (!raw) return '';
  const value = raw[key];
  return typeof value === 'string' ? value.trim() : '';
}

function readStrings(raw: Record<string, Object> | undefined, key: string): string[] {
  if (!raw || !Array.isArray(raw[key])) return [];
  const items = raw[key] as Object[];
  const out: string[] = [];
  for (let i = 0; i < items.length; i += 1) {
    if (typeof items[i] === 'string') {
      const s = (items[i] as string).trim();
      if (s) out.push(s);
    }
  }
  return out;
}

const KNOWN_GROUPS: readonly ModelSwitchSourceGroup[] = ['launcher', 'managed', 'api'];
const KNOWN_HEALTHS: readonly ModelSwitchSourceHealth[] = ['ok', 'limited', 'down', 'unknown'];
const KNOWN_KINDS: readonly ModelSwitchTargetKind[] = ['default', 'override', 'routine', 'preset', 'conversation'];
const KNOWN_SKIP_CODES: readonly ModelSwitchSkipCode[] = [
  'already_matches',
  'incompatible',
  'read_only',
  'triage_in_use',
  'launcher_required',
  'invalid_model',
  'no_active_profile',
  'balanced_kept',
  'background_kept',
  'keeps_its_agent',
  'pinned_direction',
  'pinned_conversation'
];

export function decodeModelSwitchSkipCode(raw: string): ModelSwitchSkipCode {
  const clean = (raw || '').trim();
  for (let i = 0; i < KNOWN_SKIP_CODES.length; i += 1) {
    if (KNOWN_SKIP_CODES[i] === clean) return KNOWN_SKIP_CODES[i];
  }
  return 'unknown';
}

function decodeGroup(raw: string): ModelSwitchSourceGroup {
  for (let i = 0; i < KNOWN_GROUPS.length; i += 1) {
    if (KNOWN_GROUPS[i] === raw) return KNOWN_GROUPS[i];
  }
  return 'api';
}

function decodeHealth(raw: string): ModelSwitchSourceHealth {
  for (let i = 0; i < KNOWN_HEALTHS.length; i += 1) {
    if (KNOWN_HEALTHS[i] === raw) return KNOWN_HEALTHS[i];
  }
  return 'unknown';
}

function decodeTargetKind(raw: string): ModelSwitchTargetKind {
  for (let i = 0; i < KNOWN_KINDS.length; i += 1) {
    if (KNOWN_KINDS[i] === raw) return KNOWN_KINDS[i];
  }
  return 'unknown';
}

export function parseModelSwitchSources(raw: Object | undefined | null): ModelSwitchSourcesSnapshot {
  const rec = asRecord(raw);
  const sources: ModelSwitchSource[] = [];
  if (rec && Array.isArray(rec['sources'])) {
    const rows = rec['sources'] as Object[];
    for (let i = 0; i < rows.length; i += 1) {
      const s = asRecord(rows[i]);
      if (!s) continue;
      const provider = readText(s, 'provider');
      if (!provider) continue;
      const models: ModelSwitchSourceModel[] = [];
      if (Array.isArray(s['models'])) {
        const rawModels = s['models'] as Object[];
        for (let j = 0; j < rawModels.length; j += 1) {
          const m = asRecord(rawModels[j]);
          if (!m) continue;
          const id = readText(m, 'id');
          if (!id) continue;
          models.push({
            id: id,
            name: readText(m, 'name') || id,
            efforts: readStrings(m, 'efforts'),
            defaultEffort: readText(m, 'default_effort')
          });
        }
      }
      sources.push({
        provider: provider,
        name: readText(s, 'name') || provider,
        group: decodeGroup(readText(s, 'group')),
        agent: readText(s, 'agent'),
        health: decodeHealth(readText(s, 'health')),
        healthNote: readText(s, 'health_note'),
        models: models
      });
    }
  }
  return {
    sources: sources,
    balanced: rec?.['balanced'] === true,
    backgroundOptIn: rec?.['background_opt_in'] === true
  };
}

export function buildModelSwitchAllRequest(opts: BuildModelSwitchAllRequestOptions): Record<string, Object> {
  const body: Record<string, Object> = {
    provider: opts.provider.trim(),
    expected_revision: opts.expectedRevision.trim(),
    dry_run: opts.dryRun === true
  };
  if (opts.model && opts.model.trim()) {
    body['model'] = opts.model.trim();
  }
  if (opts.effort && opts.effort.trim()) {
    body['effort'] = opts.effort.trim();
  }
  if (opts.sources && opts.sources.length >= 2) {
    const encodedSources: Record<string, Object>[] = [];
    for (let i = 0; i < opts.sources.length; i += 1) {
      const target = opts.sources[i];
      const entry: Record<string, Object> = { provider: target.provider.trim() };
      if (target.model && target.model.trim()) entry['model'] = target.model.trim();
      if (target.effort && target.effort.trim()) entry['effort'] = target.effort.trim();
      encodedSources.push(entry);
    }
    body['sources'] = encodedSources;
  }
  // Only include `include_background: true` when the selected manager explicitly supports `background_opt_in` (#33740).
  if (opts.backgroundOptIn === true && opts.includeBackground === true) {
    body['include_background'] = true;
  }
  if (opts.includeOverrides === true) {
    body['include_overrides'] = true;
  }
  if (opts.includeTiers === true) {
    body['include_tiers'] = true;
  }
  if (opts.tiersOnly === true) {
    body['tiers_only'] = true;
  }
  return body;
}

/**
 * Legacy hubs that omit `background_opt_in` switch `kb` background purposes during Switch all models;
 * require explicit confirmation before dispatching unless `tiers_only` (#33872).
 */
export function requiresLegacyBackgroundSwitchConfirm(
  sources: ModelSwitchSourcesSnapshot,
  tiersOnly: boolean = false
): boolean {
  return !sources.backgroundOptIn && !tiersOnly;
}

export function partitionModelSwitchSkips(skipped: readonly ModelSwitchSkippedEntry[]): PartitionedModelSwitchSkips {
  const keptByDefault: ModelSwitchSkippedEntry[] = [];
  const otherSkips: ModelSwitchSkippedEntry[] = [];
  for (let i = 0; i < skipped.length; i += 1) {
    const entry = skipped[i];
    if (entry.code === 'background_kept') {
      keptByDefault.push(entry);
    } else {
      otherSkips.push(entry);
    }
  }
  return { keptByDefault: keptByDefault, otherSkips: otherSkips };
}

export function parseModelSwitchAllResult(raw: Object | undefined | null): ModelSwitchAllSummary {
  const rec = asRecord(raw);
  const skipped: ModelSwitchSkippedEntry[] = [];
  if (rec && Array.isArray(rec['skipped'])) {
    const rawSkipped = rec['skipped'] as Object[];
    for (let i = 0; i < rawSkipped.length; i += 1) {
      const item = asRecord(rawSkipped[i]);
      if (!item) continue;
      const id = readText(item, 'id');
      if (!id) continue;
      skipped.push({
        kind: decodeTargetKind(readText(item, 'kind')),
        id: id,
        name: readText(item, 'name') || id,
        code: decodeModelSwitchSkipCode(readText(item, 'code')),
        reason: readText(item, 'reason')
      });
    }
  }
  const changesCount = rec && Array.isArray(rec['changes']) ? (rec['changes'] as Object[]).length : 0;
  return {
    dryRun: rec?.['dry_run'] === true,
    applied: rec?.['applied'] === true,
    revision: readText(rec, 'revision'),
    changesCount: changesCount,
    skipped: skipped,
    undoReceipt: readText(rec, 'undo_receipt')
  };
}

export function parseModelSwitchUndoReceipt(raw: Object | undefined | null): string {
  const rec = asRecord(raw);
  return readText(rec, 'undo_receipt');
}

export function isSwitchAllUndoAvailable(receipt: string, applied: boolean): boolean {
  return applied && receipt.trim().length > 0;
}
