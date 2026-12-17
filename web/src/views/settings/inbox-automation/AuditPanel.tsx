import { useMemo, useState } from "react";
import { t } from "../../../i18n";
import { cx } from "../../../ui/atoms";
import { Icon } from "../../../ui/icons";
import type { AuditEntry } from "./types";

type AuditFilter = "all" | "done" | "fyi" | "escalate" | "source_run" | "error";

function verdictTone(entry: AuditEntry): { cls: string; text: string } {
  if (entry.timed_out) return { cls: "text-red bg-red-tint", text: t("settings-inbox-automation.audit_timeout") };
  if (entry.truncated) return { cls: "text-red bg-red-tint", text: t("settings-inbox-automation.audit_truncated") };
  if (entry.verdict === "done") return { cls: "text-green bg-green-tint", text: t("settings-inbox-automation.audit_done") };
  if (entry.verdict === "fyi") return { cls: "text-accent-ink bg-accent-tint", text: t("settings-inbox-automation.audit_fyi") };
  if (entry.verdict === "escalate") return { cls: "text-orange bg-orange-tint", text: t("settings-inbox-automation.audit_escalate") };
  return { cls: "text-ink-2 bg-inset", text: t("settings-inbox-automation.audit_source_ok") };
}

function formatAt(at: string): string {
  // The hub stores RFC3339 UTC; render in the viewer's local zone without
  // pulling a date library into this feature.
  const d = new Date(at);
  if (Number.isNaN(d.getTime())) return at;
  const pad = (n: number) => String(n).padStart(2, "0");
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}`;
}

export function AuditPanel({ entries }: { entries: AuditEntry[] }) {
  const [filter, setFilter] = useState<AuditFilter>("all");
  const [expanded, setExpanded] = useState<Set<string>>(new Set());

  const counts = useMemo(() => {
    const done = entries.filter((e) => e.verdict === "done" && e.ok).length;
    const fyi = entries.filter((e) => e.verdict === "fyi" && e.ok).length;
    const escalate = entries.filter((e) => e.verdict === "escalate").length;
    const error = entries.filter((e) => !e.ok || e.timed_out || e.truncated).length;
    return { done, fyi, escalate, error };
  }, [entries]);

  const filtered = useMemo(() => {
    switch (filter) {
      case "done": return entries.filter((e) => e.verdict === "done");
      case "fyi": return entries.filter((e) => e.verdict === "fyi");
      case "escalate": return entries.filter((e) => e.verdict === "escalate");
      case "source_run": return entries.filter((e) => e.kind === "source_run");
      case "error": return entries.filter((e) => !e.ok || e.timed_out || e.truncated);
      default: return entries;
    }
  }, [entries, filter]);

  const filters: { id: AuditFilter; label: string }[] = [
    { id: "all", label: t("settings-inbox-automation.audit_filter_all", { count: entries.length }) },
    { id: "done", label: t("settings-inbox-automation.audit_filter_done", { count: counts.done }) },
    { id: "fyi", label: t("settings-inbox-automation.audit_filter_fyi", { count: counts.fyi }) },
    { id: "escalate", label: t("settings-inbox-automation.audit_filter_escalate", { count: counts.escalate }) },
    { id: "source_run", label: t("settings-inbox-automation.audit_filter_source") },
    { id: "error", label: t("settings-inbox-automation.audit_filter_error", { count: counts.error }) },
  ];

  const toggleExpand = (id: string) => {
    setExpanded((prev) => {
      const next = new Set(prev);
      if (next.has(id)) next.delete(id);
      else next.add(id);
      return next;
    });
  };

  return (
    <div className="flex flex-col gap-3" data-inbox-audit>
      <div className="flex items-center justify-between gap-2 px-1">
        <h2 className="text-label font-medium text-ink-3">{t("settings-inbox-automation.audit_ring_title")}</h2>
        <span className="rounded-chip bg-inset px-2 py-0.5 text-submeta tabular-nums text-ink-2">
          {t("settings-inbox-automation.audit_ring_count", { count: entries.length })}
        </span>
      </div>
      <section className="rounded-card bg-surface p-3.5 shadow-card">
        <div className="grid grid-cols-2 gap-2 max-sm:grid-cols-2 sm:grid-cols-4">
          <Stat label={t("settings-inbox-automation.audit_stat_done")} value={counts.done} tone="text-green" />
          <Stat label={t("settings-inbox-automation.audit_stat_fyi")} value={counts.fyi} tone="text-accent-ink" />
          <Stat label={t("settings-inbox-automation.audit_stat_escalate")} value={counts.escalate} tone="text-orange" />
          <Stat label={t("settings-inbox-automation.audit_stat_error")} value={counts.error} tone={counts.error ? "text-red" : "text-ink"} />
        </div>
      </section>

      <div className="flex flex-wrap gap-1.5" role="group" aria-label={t("settings-inbox-automation.audit_filter_label")}>
        {filters.map((f) => (
          <button
            key={f.id}
            type="button"
            aria-pressed={filter === f.id}
            onClick={() => setFilter(f.id)}
            className={cx(
              "min-h-7 rounded-chip px-2.5 text-submeta font-medium transition-colors",
              filter === f.id ? "bg-ink text-surface" : "bg-inset text-ink-2 hover:bg-hover",
            )}
          >
            {f.label}
          </button>
        ))}
      </div>

      <section className="overflow-hidden rounded-card bg-surface shadow-card">
        {filtered.length === 0 ? (
          <div className="px-4 py-10 text-center">
            <div className="text-meta font-medium text-ink">{t("settings-inbox-automation.audit_empty_title")}</div>
            <div className="mx-auto mt-1 max-w-sm text-submeta leading-relaxed text-ink-3">
              {t("settings-inbox-automation.audit_empty_desc")}
            </div>
          </div>
        ) : (
          <ul className="divide-y divide-line">
            {filtered.map((e) => {
              const open = expanded.has(e.id);
              const tone = verdictTone(e);
              const title = e.ref_name || e.ref_id;
              return (
                <li key={e.id}>
                  <button
                    type="button"
                    aria-expanded={open}
                    onClick={() => toggleExpand(e.id)}
                    className="flex w-full items-start gap-2.5 px-3.5 py-3 text-left hover:bg-hover"
                  >
                    <span className={cx("mt-0.5 inline-flex shrink-0 items-center rounded-chip px-1.5 py-0.5 text-submeta font-medium whitespace-nowrap", tone.cls)}>
                      {tone.text}
                    </span>
                    <span className="min-w-0 flex-1">
                      <span className="block truncate text-meta font-medium text-ink">{auditHeadline(e, title)}</span>
                      <span className="mt-0.5 flex flex-wrap items-center gap-x-2 gap-y-0.5 text-submeta text-ink-3">
                        <span className="tabular-nums">{formatAt(e.at)}</span>
                        <span>{e.kind === "source_run" ? t("settings-inbox-automation.audit_kind_source") : t("settings-inbox-automation.audit_kind_script")}{t("settings-inbox-automation.colon")}{title}</span>
                        {e.rule_id && <span>{t("settings-inbox-automation.audit_rule")}{t("settings-inbox-automation.colon")}{e.rule_name || e.rule_id}</span>}
                        {typeof e.duration_ms === "number" && <span className="ml-auto tabular-nums">{e.duration_ms} ms</span>}
                      </span>
                    </span>
                    <Icon name="chevron" size={13} stroke={2.2} className={cx("mt-1 shrink-0 text-ink-3 transition-transform", open && "rotate-180")} />
                  </button>
                  {open && (
                    <div className="border-t border-line bg-inset px-3.5 py-3">
                      {e.detail && <p className="text-meta leading-relaxed text-ink-2">{e.detail}</p>}
                      <dl className="mt-2 grid grid-cols-[auto_1fr] gap-x-3 gap-y-1 text-submeta">
                        <dt className="text-ink-3">{t("settings-inbox-automation.audit_field_kind")}</dt>
                        <dd className="font-mono text-ink-2">{e.kind} · {e.id}</dd>
                        {e.item_id && (<>
                          <dt className="text-ink-3">{t("settings-inbox-automation.audit_field_item")}</dt>
                          <dd className="break-all font-mono text-ink-2">{e.item_id}</dd>
                        </>)}
                        {e.rule_id && (<>
                          <dt className="text-ink-3">{t("settings-inbox-automation.audit_field_rule")}</dt>
                          <dd className="break-all font-mono text-ink-2">{e.rule_id}</dd>
                        </>)}
                        <dt className="text-ink-3">{t("settings-inbox-automation.audit_field_guard")}</dt>
                        <dd className="break-all font-mono text-ink-2">
                          exit_code={e.exit_code ?? 0} · timed_out={String(Boolean(e.timed_out))} · truncated={String(Boolean(e.truncated))} · 0 Token
                        </dd>
                      </dl>
                    </div>
                  )}
                </li>
              );
            })}
          </ul>
        )}
      </section>
      <p className="px-1 text-submeta leading-relaxed text-ink-3">{t("settings-inbox-automation.audit_footer")}</p>
    </div>
  );
}

function auditHeadline(e: AuditEntry, fallback: string): string {
  // The server ring keeps ids and detail but no free-form item title; surface
  // the item id when present so rows stay distinguishable.
  if (e.item_id) return `${fallback} · ${e.item_id}`;
  if (e.kind === "source_run") return t("settings-inbox-automation.audit_source_headline", { name: fallback });
  return fallback;
}

function Stat({ label, value, tone }: { label: string; value: number; tone: string }) {
  return (
    <div className="rounded-control bg-inset px-3 py-2">
      <div className="text-submeta text-ink-3">{label}</div>
      <div className={cx("mt-0.5 text-card-title font-semibold tabular-nums", tone)}>{value}</div>
    </div>
  );
}
