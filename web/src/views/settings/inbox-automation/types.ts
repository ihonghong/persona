// Wire contract for assistant.inbox_automation (#32859).
// Shapes mirror server/internal/assistant/inboxrun/types.go exactly; the web
// client never hand-edits JSON, this is the typed surface the form edits.

export const CONFIG_KEY = "assistant.inbox_automation";
export const AUDIT_KEY = "assistant.inbox_automation_audit";

export const LIMITS = {
  minIntervalSeconds: 60,
  maxIntervalSeconds: 86_400,
  minTimeoutSeconds: 1,
  maxTimeoutSeconds: 300,
  defaultTimeoutSeconds: 30,
  maxCommandArgs: 32,
  maxArgLength: 4096,
  maxPathLength: 1024,
  maxOutputBytes: 256 * 1024,
  maxAuditEntries: 200,
  maxSources: 32,
  maxScripts: 32,
  maxRules: 128,
} as const;

export const TAG_KEYS = ["repo", "chat", "sender"] as const;
export type TagKey = (typeof TAG_KEYS)[number];

export const SOURCE_FORMATS = ["jsonl", "lines"] as const;
export type SourceFormat = (typeof SOURCE_FORMATS)[number];

export const TIERS = ["action", "fyi", "noise"] as const;
export type Tier = (typeof TIERS)[number];

export const VERDICTS = ["done", "fyi", "escalate"] as const;
export type Verdict = (typeof VERDICTS)[number];

/** Sources a rule may match. "command" is the zero-token deterministic path. */
export const RULE_SOURCES = ["command", "github", "lark", "mail"] as const;
export type RuleSource = (typeof RULE_SOURCES)[number];

export interface AutomationTag {
  key: TagKey | string;
  value: string;
  name?: string;
}

export interface CommandSource {
  id: string;
  name: string;
  enabled: boolean;
  command: string;
  args?: string[];
  interval_seconds: number;
  timeout_seconds: number;
  format: SourceFormat | string;
  tier: Tier | string;
  tags?: AutomationTag[];
}

export interface WhitelistedScript {
  id: string;
  name: string;
  enabled: boolean;
  path: string;
  args?: string[];
  timeout_seconds: number;
}

export interface AutomationRule {
  id: string;
  name?: string;
  source: RuleSource | string;
  tag: TagKey | string;
  value: string;
  script_id: string;
}

export interface InboxAutomationConfig {
  enabled: boolean;
  sources: CommandSource[];
  scripts: WhitelistedScript[];
  rules: AutomationRule[];
}

export interface AuditEntry {
  id: string;
  at: string;
  kind: "source_run" | "script_run" | string;
  ref_id: string;
  ref_name?: string;
  item_id?: string;
  rule_id?: string;
  /** Presentation-only enrichment used by the prototype; the server ring keeps rule_id. */
  rule_name?: string;
  item_title?: string;
  ok: boolean;
  exit_code?: number;
  verdict?: Verdict | string;
  truncated?: boolean;
  timed_out?: boolean;
  duration_ms?: number;
  detail?: string;
}

export interface AuditLog {
  entries: AuditEntry[];
}

export function emptyConfig(): InboxAutomationConfig {
  return { enabled: false, sources: [], scripts: [], rules: [] };
}

/** Parse a raw settings value (object or JSON string) into the config shape. */
export function parseConfig(raw: unknown): InboxAutomationConfig {
  if (raw == null) return emptyConfig();
  let value = raw;
  if (typeof raw === "string") {
    const trimmed = raw.trim();
    if (!trimmed) return emptyConfig();
    try {
      value = JSON.parse(trimmed);
    } catch {
      return emptyConfig();
    }
  }
  if (typeof value !== "object" || value === null) return emptyConfig();
  const v = value as Record<string, unknown>;
  return {
    enabled: v.enabled === true,
    sources: Array.isArray(v.sources) ? (v.sources as CommandSource[]) : [],
    scripts: Array.isArray(v.scripts) ? (v.scripts as WhitelistedScript[]) : [],
    rules: Array.isArray(v.rules) ? (v.rules as AutomationRule[]) : [],
  };
}

export function parseAudit(raw: unknown): AuditEntry[] {
  if (raw == null) return [];
  let value = raw;
  if (typeof raw === "string") {
    const trimmed = raw.trim();
    if (!trimmed) return [];
    try {
      value = JSON.parse(trimmed);
    } catch {
      return [];
    }
  }
  if (Array.isArray(value)) return value as AuditEntry[];
  if (value && typeof value === "object" && Array.isArray((value as AuditLog).entries)) {
    return (value as AuditLog).entries;
  }
  return [];
}
