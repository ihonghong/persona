// Draft diff for the phone confirmation card. Structural equality ignores
// presentation-only meta fields; the wire document is the comparison unit.
import type { InboxAutomationConfig } from "./types";

export type DiffKind = "add" | "remove" | "modify";

export interface ConfigDiff {
  kind: DiffKind;
  /** i18n suffix key describing the entity, e.g. "source" / "script" / "rule" / "enabled". */
  entity: "enabled" | "source" | "script" | "rule";
  id?: string;
  label: string;
  detailKey?: string;
}

function stable(value: unknown): string {
  if (value && typeof value === "object") {
    if (Array.isArray(value)) return `[${value.map(stable).join(",")}]`;
    const keys = Object.keys(value as Record<string, unknown>).sort();
    return `{${keys.map((k) => `${k}:${stable((value as Record<string, unknown>)[k])}`).join(",")}}`;
  }
  return JSON.stringify(value);
}

function byId<T extends { id: string }>(items: T[]): Map<string, T> {
  return new Map(items.map((item) => [item.id, item]));
}

function arrayDiffs<T extends { id: string }>(
  entity: ConfigDiff["entity"],
  oldItems: T[],
  newItems: T[],
  labelOf: (item: T) => string,
  detailKey: string,
  out: ConfigDiff[],
): void {
  const oldMap = byId(oldItems);
  const newMap = byId(newItems);
  for (const item of newItems) {
    const before = oldMap.get(item.id);
    if (!before) {
      out.push({ kind: "add", entity, id: item.id, label: labelOf(item), detailKey });
    } else if (stable(before) !== stable(item)) {
      out.push({ kind: "modify", entity, id: item.id, label: labelOf(item), detailKey });
    }
  }
  for (const item of oldItems) {
    if (!newMap.has(item.id)) {
      out.push({ kind: "remove", entity, id: item.id, label: labelOf(item), detailKey });
    }
  }
}

export function computeDiffs(committed: InboxAutomationConfig, draft: InboxAutomationConfig): ConfigDiff[] {
  const diffs: ConfigDiff[] = [];
  if (committed.enabled !== draft.enabled) {
    diffs.push({
      kind: "modify",
      entity: "enabled",
      label: draft.enabled ? "enabled_on" : "enabled_off",
      detailKey: draft.enabled ? "enabled_on_detail" : "enabled_off_detail",
    });
  }
  arrayDiffs("source", committed.sources, draft.sources, (s) => s.name || s.id, "source_detail", diffs);
  arrayDiffs("script", committed.scripts, draft.scripts, (s) => s.name || s.id, "script_detail", diffs);
  arrayDiffs("rule", committed.rules, draft.rules, (r) => r.name || r.id, "rule_detail", diffs);
  return diffs;
}

export function hasChanges(committed: InboxAutomationConfig, draft: InboxAutomationConfig): boolean {
  return computeDiffs(committed, draft).length > 0;
}

/** Compact summary mirrored from inboxrun.CardSummary for the confirmation copy. */
export function cardSummary(cfg: InboxAutomationConfig): string {
  return `${cfg.sources.length} source(s), ${cfg.scripts.length} script(s), ${cfg.rules.length} rule(s)`;
}
