// Plain-language watch rule types and helpers for GET/POST/DELETE /api/v1/assistant/watches (#21594).
// Imported only inside the lazy Routines chunk so FIRST_SCREEN_BUDGET stays untouched.
import { formatList, t } from "../i18n";
import { momentLabel, parseTime } from "./routines";

export type ExternalWatchStatus = "active" | "paused" | "completed";
export type ExternalWatchAction = "notify" | "wake";

export interface ExternalWatchView {
  id: string;
  title: string;
  source: string;
  source_label?: string;
  source_detail?: string;
  senders?: string[];
  keywords?: string[];
  mentions?: string[];
  kinds?: string[];
  match_summary?: string;
  on_match: ExternalWatchAction;
  on_match_label?: string;
  instruction?: string;
  one_shot: boolean;
  lifecycle_label?: string;
  status: ExternalWatchStatus;
  status_label?: string;
  trigger_count: number;
  last_triggered_at?: string;
  created_at: string;
  updated_at: string;
  space?: string;
  space_label?: string;
}

export interface ExternalWatchCounts {
  active: number;
  paused: number;
  completed: number;
  total: number;
}

export interface ExternalWatchListResponse {
  watches: ExternalWatchView[];
  counts?: ExternalWatchCounts;
}

export function watchSourceLabel(watch: ExternalWatchView): string {
  const fromServer = watch.source_label?.trim();
  if (fromServer) return fromServer;
  switch (watch.source) {
    case "mail":
      return t("assistant-watches.source_mail");
    case "lark":
      return t("assistant-watches.source_lark");
    case "github":
      return t("assistant-watches.source_github");
    case "subscription":
      return t("assistant-watches.source_subscription");
    default:
      return watch.source;
  }
}

export function watchStatusLabel(watch: ExternalWatchView): string {
  if (watch.status === "paused") return t("assistant-watches.status_paused");
  if (watch.status === "completed") return t("assistant-watches.status_completed");
  return t("assistant-watches.status_active");
}

export function watchActionLabel(watch: ExternalWatchView): string {
  return watch.on_match === "wake"
    ? t("assistant-watches.action_wake")
    : t("assistant-watches.action_notify");
}

export function watchLifecycleLabel(watch: ExternalWatchView): string {
  return watch.one_shot
    ? t("assistant-watches.lifecycle_once")
    : t("assistant-watches.lifecycle_standing");
}

export function watchMatchLine(watch: ExternalWatchView): string {
  const parts: string[] = [watchSourceLabel(watch)];
  const kinds = (watch.kinds ?? []).map((k) => k.trim()).filter(Boolean);
  const senders = (watch.senders ?? []).map((s) => s.trim()).filter(Boolean);
  const keywords = (watch.keywords ?? []).map((k) => k.trim()).filter(Boolean);
  const mentions = (watch.mentions ?? []).map((m) => m.trim()).filter(Boolean);
  if (kinds.length > 0) parts.push(t("assistant-watches.match_kinds", { value: formatList(kinds) }));
  if (senders.length > 0) parts.push(t("assistant-watches.match_from", { value: formatList(senders) }));
  if (keywords.length > 0) parts.push(t("assistant-watches.match_keywords", { value: formatList(keywords) }));
  if (mentions.length > 0) parts.push(t("assistant-watches.match_mentions", { value: formatList(mentions) }));
  if (parts.length === 1) {
    if (watch.match_summary?.trim()) return watch.match_summary.trim();
    parts.push(t("assistant-watches.match_any"));
  }
  return parts.join(" · ");
}

export function watchLastMatchedLine(watch: ExternalWatchView, now: Date): string {
  const at = parseTime(watch.last_triggered_at);
  if (!at) return t("assistant-watches.never_matched");
  const when = t("assistant-watches.last_matched", { when: momentLabel(at, now) });
  if (watch.trigger_count > 1) {
    return `${when} · ${t("assistant-watches.match_count", { count: watch.trigger_count })}`;
  }
  return when;
}

export function computeWatchCounts(watches: readonly ExternalWatchView[], server?: ExternalWatchCounts): ExternalWatchCounts {
  if (server && typeof server.total === "number" && typeof server.active === "number") return server;
  let active = 0;
  let paused = 0;
  let completed = 0;
  for (const w of watches) {
    if (w.status === "paused") paused++;
    else if (w.status === "completed") completed++;
    else active++;
  }
  return { active, paused, completed, total: watches.length };
}
