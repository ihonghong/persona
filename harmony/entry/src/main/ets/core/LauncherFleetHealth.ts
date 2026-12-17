/**
 * Pure TypeScript fleet-wide launcher health aggregation and blocked-default-launcher warnings (#33661).
 * Zero ArkUI imports and ArkTS-strict compliant.
 */

export type DefaultLauncherHealthState = 'healthy' | 'partial_blocked' | 'all_blocked';

export interface BlockedLauncherSummary {
  readonly launcher: string;
  readonly blockedMachines: number;
  readonly totalMachines: number;
  readonly failingMachines: number;
  readonly healthyMachines: number;
  readonly kind: string;
  readonly error: string;
}

export interface DefaultLauncherHealthReport {
  readonly launcher: string;
  readonly state: DefaultLauncherHealthState;
  readonly affectedPurposes: readonly string[];
  readonly blockedSummary: BlockedLauncherSummary | null;
  readonly recommendedFallback: string;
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

function readInt(raw: Record<string, Object> | undefined, key: string, fallback: number = 0): number {
  if (!raw) return fallback;
  const value = raw[key];
  return typeof value === 'number' && Number.isFinite(value) ? Math.max(0, Math.floor(value)) : fallback;
}

export function normalizeLauncherName(raw?: string): string {
  const clean = (raw || '').trim();
  if (!clean) return '';
  if (clean.startsWith('launcher.')) return clean.slice('launcher.'.length).trim();
  if (clean.startsWith('native:')) return clean.slice('native:'.length).trim();
  return clean;
}

export function providerToLauncherName(providerId?: string): string {
  const clean = (providerId || '').trim();
  return clean.startsWith('launcher.') ? clean.slice('launcher.'.length).trim() : '';
}

export function launcherToProviderId(launcher: string): string {
  const clean = normalizeLauncherName(launcher);
  return clean ? 'launcher.' + clean : '';
}

function makeSummary(launcher: string, entry: Record<string, Object>): BlockedLauncherSummary {
  const blockedMachines = readInt(entry, 'blocked_machines', 1);
  const failingMachines = readInt(entry, 'failing_machines');
  const healthyMachines = readInt(entry, 'healthy_machines');
  const totalMachines = Math.max(readInt(entry, 'total_machines'), blockedMachines + failingMachines + healthyMachines);
  return {
    launcher: launcher,
    blockedMachines: blockedMachines,
    totalMachines: totalMachines,
    failingMachines: failingMachines,
    healthyMachines: healthyMachines,
    kind: readText(entry, 'kind') || 'blocked',
    error: readText(entry, 'error') || readText(entry, 'reason')
  };
}

export function parseBlockedLaunchersFromCatalog(
  catalog: Record<string, Object> | undefined | null
): Map<string, BlockedLauncherSummary> {
  const out = new Map<string, BlockedLauncherSummary>();
  if (!catalog) return out;
  const raw = catalog['blocked_launchers'];
  if (!raw) return out;
  if (Array.isArray(raw)) {
    const items = raw as Object[];
    for (let i = 0; i < items.length; i += 1) {
      const item = items[i];
      if (typeof item === 'string') {
        const name = normalizeLauncherName(item);
        if (name) {
          out.set(name, makeSummary(name, {}));
        }
      } else {
        const rec = asRecord(item);
        if (!rec) continue;
        const name = normalizeLauncherName(readText(rec, 'launcher') || readText(rec, 'name'));
        if (name) {
          out.set(name, makeSummary(name, rec));
        }
      }
    }
    return out;
  }
  const mapRec = asRecord(raw);
  if (!mapRec) return out;
  const keys = Object.keys(mapRec);
  for (let i = 0; i < keys.length; i += 1) {
    const key = keys[i];
    const value = mapRec[key];
    const name = normalizeLauncherName(key);
    if (!name) continue;
    if (value === true) {
      out.set(name, makeSummary(name, {}));
    } else if (typeof value === 'string') {
      out.set(name, {
        launcher: name,
        blockedMachines: 1,
        totalMachines: 1,
        failingMachines: 0,
        healthyMachines: 0,
        kind: 'blocked',
        error: value.trim()
      });
    } else {
      const rec = asRecord(value);
      if (rec) {
        out.set(name, makeSummary(name, rec));
      }
    }
  }
  return out;
}

function purposeEffectiveProviderId(row: Record<string, Object>): string {
  const eff = asRecord(row['effective']);
  return readText(eff, 'provider') || readText(row, 'provider') || readText(row, 'effective_provider');
}

export function evaluateDefaultLauncherHealth(
  purposes: readonly Record<string, Object>[],
  providers: readonly Record<string, Object>[],
  catalog?: Record<string, Object> | null
): DefaultLauncherHealthReport {
  const blockedMap = parseBlockedLaunchersFromCatalog(catalog);
  const k1 = asRecord(catalog ?? undefined);
  const k1DefaultHealthy = k1 && typeof k1['default_agent_launcher_healthy'] === 'boolean'
    ? (k1['default_agent_launcher_healthy'] as boolean)
    : undefined;
  const k1Fallback = normalizeLauncherName(k1 ? readText(k1, 'recommended_fallback') : '');

  let defaultPurpose: Record<string, Object> | undefined = undefined;
  const preferredIds = ['agent.new', 'main', 'assistant'];
  for (let i = 0; i < preferredIds.length; i += 1) {
    const hit = purposes.find((row: Record<string, Object>) => readText(row, 'id') === preferredIds[i]);
    if (hit) {
      defaultPurpose = hit;
      break;
    }
  }
  const launcher = defaultPurpose ? providerToLauncherName(purposeEffectiveProviderId(defaultPurpose)) : '';
  if (!launcher) {
    return {
      launcher: '',
      state: 'healthy',
      affectedPurposes: [],
      blockedSummary: null,
      recommendedFallback: ''
    };
  }

  let summary = blockedMap.get(launcher) || null;
  const targetProviderId = launcherToProviderId(launcher);
  const matchingProvider = providers.find((p: Record<string, Object>) => {
    const id = readText(p, 'id');
    const name = normalizeLauncherName(readText(p, 'name'));
    return id === targetProviderId || name === launcher;
  });
  const providerHealth = readText(matchingProvider, 'health').toLowerCase();
  const providerStatus = readText(matchingProvider, 'status').toLowerCase();
  const providerBlocked = providerHealth === 'down' || providerHealth === 'blocked' || providerStatus === 'blocked';

  if (!summary && (k1DefaultHealthy === false || providerBlocked)) {
    summary = {
      launcher: launcher,
      blockedMachines: 1,
      totalMachines: 1,
      failingMachines: 0,
      healthyMachines: 0,
      kind: 'blocked',
      error: readText(matchingProvider, 'health_note')
    };
  }

  if (!summary) {
    return {
      launcher: launcher,
      state: 'healthy',
      affectedPurposes: [],
      blockedSummary: null,
      recommendedFallback: ''
    };
  }

  const state: DefaultLauncherHealthState =
    summary.healthyMachines === 0 || (k1DefaultHealthy === false && summary.healthyMachines <= 0)
      ? 'all_blocked'
      : 'partial_blocked';

  const affectedPurposes: string[] = [];
  for (let i = 0; i < purposes.length; i += 1) {
    const row = purposes[i];
    if (providerToLauncherName(purposeEffectiveProviderId(row)) === launcher) {
      const label = readText(row, 'title') || readText(row, 'name') || readText(row, 'id');
      if (label && !affectedPurposes.includes(label)) {
        affectedPurposes.push(label);
      }
    }
  }

  let recommendedFallback = k1Fallback && k1Fallback !== launcher ? k1Fallback : '';
  if (!recommendedFallback) {
    for (let i = 0; i < providers.length; i += 1) {
      const prov = providers[i];
      if (prov['hidden'] === true) continue;
      const pid = readText(prov, 'id');
      const candLauncher = providerToLauncherName(pid) || normalizeLauncherName(readText(prov, 'name'));
      if (!candLauncher || candLauncher === launcher) continue;
      if (blockedMap.has(candLauncher)) continue;
      const h = readText(prov, 'health').toLowerCase();
      if (h === 'down' || h === 'blocked') continue;
      recommendedFallback = candLauncher;
      break;
    }
  }

  return {
    launcher: launcher,
    state: state,
    affectedPurposes: affectedPurposes,
    blockedSummary: summary,
    recommendedFallback: recommendedFallback
  };
}
