/**
 * Pure TypeScript Lark bot token source & extension turn-off warnings (#31910, #31925, #32121).
 * Zero ArkUI imports and ArkTS-strict compliant.
 */

export const LARK_BOT_STATUS_PATH: string = '/api/v1/bots/feishu';
export const LARK_BOT_TOKEN_SOURCE_PATH: string = '/api/v1/bots/feishu/token-source';
export const LARK_BOT_TOKEN_TEST_PATH: string = '/api/v1/bots/feishu/token-source/test';

export type LarkTokenSource = 'secret' | 'extension';

export interface LarkTokenProviderOption {
  readonly id: string;
  readonly name: string;
  readonly extension: string;
}

export interface LarkTokenStatus {
  readonly at: number;
  readonly ok: boolean;
  readonly call: string;
  readonly error: string;
}

export interface LarkTokenSourceView {
  readonly source: LarkTokenSource;
  readonly provider: string;
  readonly providerName: string;
  readonly providers: readonly LarkTokenProviderOption[];
  readonly status: LarkTokenStatus | null;
  readonly configSecretIgnored: boolean;
  readonly configTokenSourceInvalid: boolean;
}

export interface LarkBotCredentialsState {
  readonly enabled: boolean;
  readonly appId: string;
  readonly domain: string;
  readonly configured: boolean;
  readonly secretStored: boolean;
  readonly hasSecret: boolean;
  readonly fromConfig: boolean;
  readonly connected: boolean;
  readonly pairedOwnerName: string;
  readonly managedProfileKept: boolean;
  readonly managedProfileActive: boolean;
  readonly tokenSource: LarkTokenSourceView;
}

function asRecord(value: Object | undefined | null): Record<string, Object> | undefined {
  if (!value || typeof value !== 'object' || Array.isArray(value)) return undefined;
  return value as Record<string, Object>;
}

function readText(raw: Record<string, Object> | undefined, key: string): string {
  if (!raw) return '';
  const val = raw[key];
  return typeof val === 'string' ? val.trim() : '';
}

function readBool(raw: Record<string, Object> | undefined, key: string): boolean {
  return !!raw && raw[key] === true;
}

function readNumber(raw: Record<string, Object> | undefined, key: string): number {
  if (!raw) return 0;
  const val = raw[key];
  return typeof val === 'number' && Number.isFinite(val) ? val : 0;
}

export function isLarkBotConfigured(raw: Record<string, Object> | undefined | null): boolean {
  const rec = asRecord(raw);
  if (!rec) return false;
  if (typeof rec['configured'] === 'boolean') return rec['configured'] === true;
  return rec['has_secret'] === true;
}

export function isLarkSecretStored(raw: Record<string, Object> | undefined | null): boolean {
  const rec = asRecord(raw);
  if (!rec) return false;
  if (typeof rec['secret_stored'] === 'boolean') return rec['secret_stored'] === true;
  return rec['has_secret'] === true;
}

export function parseLarkTokenSourceView(raw: Record<string, Object> | undefined | null): LarkTokenSourceView {
  const rec = asRecord(raw);
  const rawSource = readText(rec, 'token_source');
  const source: LarkTokenSource = rawSource === 'extension' ? 'extension' : 'secret';

  const providers: LarkTokenProviderOption[] = [];
  if (rec && Array.isArray(rec['token_providers'])) {
    const items = rec['token_providers'] as Object[];
    for (let i = 0; i < items.length; i += 1) {
      const p = asRecord(items[i]);
      if (!p) continue;
      const id = readText(p, 'id');
      if (!id) continue;
      providers.push({
        id: id,
        name: readText(p, 'name') || id,
        extension: readText(p, 'extension')
      });
    }
  }

  const provider = source === 'extension' ? readText(rec, 'token_provider') : '';
  const matchedOption = providers.find((item: LarkTokenProviderOption) => item.id === provider);
  const providerName = source === 'extension'
    ? (readText(rec, 'token_provider_name') || matchedOption?.name || provider)
    : '';

  let status: LarkTokenStatus | null = null;
  const rawStatus = asRecord(rec ? rec['token_status'] : undefined);
  if (rawStatus) {
    const at = readNumber(rawStatus, 'at');
    if (at > 0 && typeof rawStatus['ok'] === 'boolean') {
      status = {
        at: at,
        ok: rawStatus['ok'] === true,
        call: readText(rawStatus, 'call'),
        error: readText(rawStatus, 'error')
      };
    }
  }

  return {
    source: source,
    provider: provider,
    providerName: providerName,
    providers: providers,
    status: status,
    configSecretIgnored: readBool(rec, 'config_secret_ignored'),
    configTokenSourceInvalid: source === 'extension' && readBool(rec, 'config_token_source_invalid')
  };
}

export function parseLarkBotCredentialsState(raw: Record<string, Object> | undefined | null): LarkBotCredentialsState {
  const rec = asRecord(raw);
  const owner = asRecord(rec ? rec['owner'] : undefined);
  const larkcli = asRecord(rec ? rec['larkcli'] : undefined);
  return {
    enabled: readBool(rec, 'enabled'),
    appId: readText(rec, 'app_id'),
    domain: readText(rec, 'domain'),
    configured: isLarkBotConfigured(rec),
    secretStored: isLarkSecretStored(rec),
    hasSecret: readBool(rec, 'has_secret'),
    fromConfig: readBool(rec, 'from_config'),
    connected: readBool(rec, 'connected'),
    pairedOwnerName: readText(owner, 'name'),
    managedProfileKept: readBool(larkcli, 'managed_profile_kept'),
    managedProfileActive: readBool(larkcli, 'managed_profile_active'),
    tokenSource: parseLarkTokenSourceView(rec)
  };
}

export function buildSwitchTokenSourcePayload(
  providerId: string,
  appId: string,
  domain: string = ''
): Record<string, Object> | null {
  const cleanProvider = providerId.trim();
  const cleanApp = appId.trim();
  if (!cleanProvider || !cleanApp) return null;
  const body: Record<string, Object> = {
    provider: cleanProvider,
    app_id: cleanApp
  };
  const cleanDomain = domain.trim();
  if (cleanDomain) {
    body['domain'] = cleanDomain;
  }
  return body;
}

export function buildClearLarkAppPayload(): Record<string, Object> {
  return { app_id: '' };
}

export function isLarkTokenSwitchAgain(view: LarkTokenSourceView, pickedProviderId: string): boolean {
  const clean = pickedProviderId.trim();
  return view.source === 'extension' && !!view.provider && clean === view.provider;
}

export function parseExtensionTurnOffWarnings(raw: Record<string, Object> | undefined | null): string[] {
  const rec = asRecord(raw);
  if (!rec || !Array.isArray(rec['turn_off_warnings'])) return [];
  const items = rec['turn_off_warnings'] as Object[];
  const warnings: string[] = [];
  for (let i = 0; i < items.length; i += 1) {
    const item = items[i];
    if (typeof item === 'string') {
      const text = (item as string).trim();
      if (text && !warnings.includes(text)) warnings.push(text);
    } else {
      const obj = asRecord(item);
      if (!obj) continue;
      const text = readText(obj, 'message') || readText(obj, 'text') || readText(obj, 'reason');
      if (text && !warnings.includes(text)) warnings.push(text);
    }
  }
  return warnings;
}

export function formatExtensionTurnOffWarningMessage(
  extensionName: string,
  warnings: readonly string[]
): string {
  const base = extensionName.trim();
  if (!warnings.length) return base;
  return base ? base + '\n\n' + warnings.join('\n') : warnings.join('\n');
}
