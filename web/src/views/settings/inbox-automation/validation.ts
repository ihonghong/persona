// Client-side validation mirroring server/internal/assistant/inboxrun/config.go.
// The server remains the authoritative boundary; these checks give instant,
// precise feedback before a change enters the phone-confirmation draft.
import {
  LIMITS,
  TAG_KEYS,
  TIERS,
  type AutomationRule,
  type CommandSource,
  type InboxAutomationConfig,
  type WhitelistedScript,
} from "./types";

export type FieldErrors = Record<string, string>;

/** Shell metacharacters are never interpreted (argv exec), but a path carrying
 *  them is rejected up front so the registration cannot read as a shell command. */
const SHELL_META = /[;&|`$<>\\\n\r]/;

export function validateAbsPath(value: string, what: "command" | "script path"): string {
  const p = value.trim();
  if (!p) return what === "command" ? "path_required" : "path_required";
  if (p.length > LIMITS.maxPathLength) return "path_too_long";
  if (!p.startsWith("/")) return "path_must_be_absolute";
  if (p.includes("\0")) return "path_invalid_char";
  if (SHELL_META.test(p)) return "path_shell_meta";
  return "";
}

export function validateInterval(value: number): string {
  if (!Number.isInteger(value) || value < LIMITS.minIntervalSeconds || value > LIMITS.maxIntervalSeconds) {
    return "interval_range";
  }
  return "";
}

export function validateTimeout(value: number): string {
  if (!Number.isInteger(value) || value < LIMITS.minTimeoutSeconds || value > LIMITS.maxTimeoutSeconds) {
    return "timeout_range";
  }
  return "";
}

export function validateArgs(args: string[]): string {
  if (args.length > LIMITS.maxCommandArgs) return "args_max";
  for (const a of args) {
    if (a.length > LIMITS.maxArgLength || a.includes("\0")) return "arg_invalid";
  }
  return "";
}

export function validateId(id: string): string {
  const v = id.trim();
  if (!v) return "id_required";
  if (!/^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$/.test(v)) return "id_pattern";
  return "";
}

export function validateSource(source: CommandSource): FieldErrors {
  const errors: FieldErrors = {};
  const idErr = validateId(source.id);
  if (idErr) errors.id = idErr;
  const pathErr = validateAbsPath(source.command, "command");
  if (pathErr) errors.command = pathErr;
  const intervalErr = validateInterval(source.interval_seconds);
  if (intervalErr) errors.interval_seconds = intervalErr;
  const timeoutErr = validateTimeout(source.timeout_seconds);
  if (timeoutErr) errors.timeout_seconds = timeoutErr;
  if (!["jsonl", "lines"].includes(source.format)) errors.format = "format_invalid";
  if (!TIERS.includes(source.tier as (typeof TIERS)[number])) errors.tier = "tier_invalid";
  const argsErr = validateArgs(source.args ?? []);
  if (argsErr) errors.args = argsErr;
  for (const [i, tag] of (source.tags ?? []).entries()) {
    if (!TAG_KEYS.includes(tag.key as (typeof TAG_KEYS)[number]) || !tag.value.trim()) {
      errors[`tags.${i}`] = "tag_invalid";
    }
  }
  return errors;
}

export function validateScript(script: WhitelistedScript): FieldErrors {
  const errors: FieldErrors = {};
  const idErr = validateId(script.id);
  if (idErr) errors.id = idErr;
  const pathErr = validateAbsPath(script.path, "script path");
  if (pathErr) errors.path = pathErr;
  const timeoutErr = validateTimeout(script.timeout_seconds);
  if (timeoutErr) errors.timeout_seconds = timeoutErr;
  const argsErr = validateArgs(script.args ?? []);
  if (argsErr) errors.args = argsErr;
  return errors;
}

export function validateRule(rule: AutomationRule, scriptIds: Set<string>): FieldErrors {
  const errors: FieldErrors = {};
  const idErr = validateId(rule.id);
  if (idErr) errors.id = idErr;
  if (!rule.source.trim()) errors.source = "source_required";
  if (!TAG_KEYS.includes(rule.tag as (typeof TAG_KEYS)[number])) errors.tag = "tag_invalid";
  if (!rule.value.trim()) errors.value = "value_required";
  if (!scriptIds.has(rule.script_id)) errors.script_id = "script_unknown";
  return errors;
}

/** Whole-document validation mirroring ValidateConfig; returns the first error
 *  key plus an optional indexed location for display. */
export function validateConfig(config: InboxAutomationConfig): string[] {
  const problems: string[] = [];
  if (config.sources.length > LIMITS.maxSources) problems.push("too_many_sources");
  if (config.scripts.length > LIMITS.maxScripts) problems.push("too_many_scripts");
  if (config.rules.length > LIMITS.maxRules) problems.push("too_many_rules");

  const sourceIds = new Set<string>();
  for (const s of config.sources) {
    if (!s.id.trim()) return [`sources:${s.id || "?"}:id_required`];
    if (sourceIds.has(s.id)) return [`source_duplicate:${s.id}`];
    sourceIds.add(s.id);
    const errs = validateSource(s);
    const first = Object.keys(errs)[0];
    if (first) return [`source:${s.id}:${errs[first]}`];
  }

  const scriptIds = new Set<string>();
  for (const sc of config.scripts) {
    if (!sc.id.trim()) return [`scripts:${sc.id || "?"}:id_required`];
    if (scriptIds.has(sc.id)) return [`script_duplicate:${sc.id}`];
    scriptIds.add(sc.id);
    const errs = validateScript(sc);
    const first = Object.keys(errs)[0];
    if (first) return [`script:${sc.id}:${errs[first]}`];
  }

  for (const r of config.rules) {
    const errs = validateRule(r, scriptIds);
    const first = Object.keys(errs)[0];
    if (first) return [`rule:${r.id || "?"}:${errs[first]}`];
  }
  return problems;
}

/** IDs referenced by rules: deleting such a script must be blocked. */
export function referencedScriptIds(rules: AutomationRule[]): Map<string, number> {
  const counts = new Map<string, number>();
  for (const r of rules) {
    counts.set(r.script_id, (counts.get(r.script_id) ?? 0) + 1);
  }
  return counts;
}

export function slugifyId(value: string, prefix: string): string {
  const slug = value
    .trim()
    .toLowerCase()
    .replace(/[^a-z0-9]+/g, "-")
    .replace(/^-+|-+$/g, "")
    .slice(0, 48);
  return `${prefix}-${slug || Math.random().toString(36).slice(2, 8)}`;
}
