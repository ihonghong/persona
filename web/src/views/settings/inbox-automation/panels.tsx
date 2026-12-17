import { useState } from "react";
import { t } from "../../../i18n";
import { cx, Switch } from "../../../ui/atoms";
import { Icon } from "../../../ui/icons";
import { RowConfirm } from "../../../views/settings/SettingsParts";
import { referencedScriptIds } from "./validation";
import type { AutomationRule, CommandSource, WhitelistedScript } from "./types";

function Pill({ tone, children, mono }: { tone?: "green" | "orange" | "accent" | "ai" | "neutral"; children: React.ReactNode; mono?: boolean }) {
  const tones: Record<string, string> = {
    green: "bg-green-tint text-green",
    orange: "bg-orange-tint text-orange",
    accent: "bg-accent-tint text-accent-ink",
    ai: "bg-ai-tint text-ai",
    neutral: "bg-inset text-ink-2",
  };
  return (
    <span className={cx("inline-flex min-h-5 items-center rounded-chip px-1.5 py-0.5 text-submeta font-medium whitespace-nowrap", tones[tone ?? "neutral"], mono && "font-mono")}>
      {children}
    </span>
  );
}

function Card({ children, dimmed }: { children: React.ReactNode; dimmed?: boolean }) {
  return (
    <li className={cx("px-3.5 py-3", dimmed && "opacity-60")}>
      {children}
    </li>
  );
}

function Actions({
  onEdit,
  onAskDelete,
  confirmOpen,
  onCancelDelete,
  onConfirmDelete,
  deleteLabel,
}: {
  onEdit: () => void;
  onAskDelete: () => void;
  confirmOpen: boolean;
  onCancelDelete: () => void;
  onConfirmDelete: () => void;
  deleteLabel: string;
}) {
  return (
    <div className="flex shrink-0 items-center gap-1.5">
      {confirmOpen ? (
        <RowConfirm
          open
          trigger={null}
          confirm={deleteLabel}
          onCancel={onCancelDelete}
          onConfirm={onConfirmDelete}
        />
      ) : (
        <>
          <button type="button" onClick={onEdit} className="rounded-control bg-field px-2.5 py-1.5 text-submeta font-medium text-ink-2 hover:bg-hover">
            {t("settings-inbox-automation.edit")}
          </button>
          <button type="button" onClick={onAskDelete} className="rounded-control px-2 py-1.5 text-submeta font-medium text-ink-3 hover:bg-hover hover:text-red">
            {t("settings-inbox-automation.remove")}
          </button>
        </>
      )}
    </div>
  );
}

function Toggle({ on, onChange, label }: { on: boolean; onChange: (v: boolean) => void; label: string }) {
  return <Switch on={on} onChange={onChange} label={label} />;
}

// ── Rules ────────────────────────────────────────────────────────────────────

export function RulesPanel({
  rules,
  scripts,
  onAdd,
  onEdit,
  onDelete,
  onGoScripts,
  blockedMessage,
}: {
  rules: AutomationRule[];
  scripts: WhitelistedScript[];
  onAdd: () => void;
  onEdit: (r: AutomationRule) => void;
  onDelete: (id: string) => void;
  onGoScripts: () => void;
  blockedMessage?: string;
}) {
  const [confirmId, setConfirmId] = useState<string | null>(null);
  const scriptById = new Map(scripts.map((s) => [s.id, s]));

  return (
    <div className="flex flex-col gap-3" data-inbox-rules>
      <div className="flex flex-wrap items-center justify-between gap-2 px-1">
        <p className="min-w-0 flex-1 text-submeta leading-relaxed text-ink-3">{t("settings-inbox-automation.rule_section_hint")}</p>
        <button type="button" onClick={onAdd} disabled={scripts.length === 0}
          title={scripts.length === 0 ? t("settings-inbox-automation.add_rule_disabled") : undefined}
          className="inline-flex min-h-8 shrink-0 items-center gap-1 rounded-control bg-accent px-3 text-meta font-semibold text-white hover:opacity-90 disabled:opacity-45">
          <Icon name="plus" size={13} stroke={2.4} />{t("settings-inbox-automation.add_rule")}
        </button>
      </div>

      {blockedMessage && <p role="alert" className="rounded-control bg-red-tint px-3 py-2 text-submeta text-red">{blockedMessage}</p>}

      <section className="overflow-hidden rounded-card bg-surface shadow-card">
        {rules.length === 0 ? (
          <EmptyState title={t("settings-inbox-automation.empty_rules_title")} desc={t("settings-inbox-automation.empty_rules_desc")}>
            {scripts.length ? (
              <button type="button" onClick={onAdd} className="rounded-control bg-accent px-3 py-2 text-meta font-semibold text-white">{t("settings-inbox-automation.add_rule")}</button>
            ) : (
              <button type="button" onClick={onGoScripts} className="rounded-control bg-accent px-3 py-2 text-meta font-semibold text-white">{t("settings-inbox-automation.go_scripts")}</button>
            )}
          </EmptyState>
        ) : (
          <ul className="divide-y divide-line">
            {rules.map((r) => {
              const sc = scriptById.get(r.script_id);
              return (
                <Card key={r.id} dimmed={sc && !sc.enabled}>
                  <div className="flex items-start justify-between gap-2">
                    <div className="flex min-w-0 flex-wrap items-center gap-1.5">
                      <span className="truncate text-meta font-semibold text-ink">{r.name || r.id}</span>
                      <span className="font-mono text-submeta text-ink-3">{r.id}</span>
                      {r.source === "command"
                        ? <Pill tone="green">{t("settings-inbox-automation.zero_token_badge")}</Pill>
                        : <Pill tone="ai">{t("settings-inbox-automation.non_command_badge")}</Pill>}
                      {sc && !sc.enabled && <Pill tone="orange">{t("settings-inbox-automation.target_script_disabled")}</Pill>}
                    </div>
                    <Actions
                      onEdit={() => onEdit(r)}
                      onAskDelete={() => setConfirmId(r.id)}
                      confirmOpen={confirmId === r.id}
                      onCancelDelete={() => setConfirmId(null)}
                      onConfirmDelete={() => { onDelete(r.id); setConfirmId(null); }}
                      deleteLabel={t("settings-inbox-automation.confirm_delete")}
                    />
                  </div>
                  <div className="mt-2 flex flex-wrap items-center gap-1.5">
                    <Pill mono>source = {r.source}</Pill>
                    <span className="text-submeta text-ink-3">{t("settings-inbox-automation.and")}</span>
                    <Pill mono>{r.tag} = {r.value}</Pill>
                    <Icon name="arrow-right" size={13} className="text-ink-3" />
                    <Pill tone="accent">{t("settings-inbox-automation.route_script", { name: sc?.name ?? r.script_id })}</Pill>
                    {sc && <Pill mono>{t("settings-inbox-automation.timeout_seconds")}{sc.timeout_seconds}s</Pill>}
                  </div>
                  <div className="mt-1.5 flex flex-wrap gap-x-4 gap-y-1 text-submeta text-ink-3">
                    <span className="min-w-0">{t("settings-inbox-automation.script_path")}{t("settings-inbox-automation.colon")}<strong className="break-all font-mono font-medium text-ink-2">{sc?.path ?? t("settings-inbox-automation.not_found")}</strong></span>
                  </div>
                </Card>
              );
            })}
          </ul>
        )}
      </section>

      <section className="rounded-card bg-surface p-3.5 shadow-card">
        <div className="mb-2.5 flex flex-wrap items-center gap-2">
          <h3 className="text-card-title font-semibold text-ink">{t("settings-inbox-automation.verdict_section_title")}</h3>
          <Pill>{t("settings-inbox-automation.verdict_contract_badge")}</Pill>
        </div>
        <div className="grid gap-2 sm:grid-cols-3">
          <VerdictCell tone="green" title={t("settings-inbox-automation.verdict_done_title")} desc={t("settings-inbox-automation.verdict_done_desc")} />
          <VerdictCell tone="accent" title={t("settings-inbox-automation.verdict_fyi_title")} desc={t("settings-inbox-automation.verdict_fyi_desc")} />
          <VerdictCell tone="orange" title={t("settings-inbox-automation.verdict_escalate_title")} desc={t("settings-inbox-automation.verdict_escalate_desc")} />
        </div>
      </section>
    </div>
  );
}

function VerdictCell({ tone, title, desc }: { tone: "green" | "accent" | "orange"; title: string; desc: string }) {
  const cls = tone === "green" ? "text-green" : tone === "accent" ? "text-accent-ink" : "text-orange";
  return (
    <div className="rounded-control bg-inset p-3">
      <div className={cx("text-meta font-semibold", cls)}>{title}</div>
      <p className="mt-1 text-submeta leading-relaxed text-ink-2">{desc}</p>
    </div>
  );
}

// ── Sources ──────────────────────────────────────────────────────────────────

export function SourcesPanel({
  sources,
  onAdd,
  onEdit,
  onDelete,
  onToggle,
}: {
  sources: CommandSource[];
  onAdd: () => void;
  onEdit: (s: CommandSource) => void;
  onDelete: (id: string) => void;
  onToggle: (id: string, enabled: boolean) => void;
}) {
  const [confirmId, setConfirmId] = useState<string | null>(null);
  return (
    <div className="flex flex-col gap-3" data-inbox-sources>
      <div className="flex flex-wrap items-center justify-between gap-2 px-1">
        <p className="min-w-0 flex-1 text-submeta leading-relaxed text-ink-3">{t("settings-inbox-automation.source_section_hint")}</p>
        <button type="button" onClick={onAdd} className="inline-flex min-h-8 shrink-0 items-center gap-1 rounded-control bg-accent px-3 text-meta font-semibold text-white hover:opacity-90">
          <Icon name="plus" size={13} stroke={2.4} />{t("settings-inbox-automation.add_source")}
        </button>
      </div>
      <section className="overflow-hidden rounded-card bg-surface shadow-card">
        {sources.length === 0 ? (
          <EmptyState title={t("settings-inbox-automation.empty_sources_title")} desc={t("settings-inbox-automation.empty_sources_desc")}>
            <button type="button" onClick={onAdd} className="rounded-control bg-accent px-3 py-2 text-meta font-semibold text-white">{t("settings-inbox-automation.add_source")}</button>
          </EmptyState>
        ) : (
          <ul className="divide-y divide-line">
            {sources.map((s) => (
              <Card key={s.id} dimmed={!s.enabled}>
                <div className="flex items-start justify-between gap-2">
                  <div className="flex min-w-0 flex-wrap items-center gap-1.5">
                    <span className="truncate text-meta font-semibold text-ink">{s.name}</span>
                    <span className="font-mono text-submeta text-ink-3">{s.id}</span>
                    <Pill tone="green">{t("settings-inbox-automation.source_zero_badge")}</Pill>
                    {!s.enabled && <Pill>{t("settings-inbox-automation.paused")}</Pill>}
                  </div>
                  <div className="flex shrink-0 items-center gap-2">
                    <Toggle on={s.enabled} onChange={(v) => onToggle(s.id, v)} label={s.name} />
                    <Actions onEdit={() => onEdit(s)} onAskDelete={() => setConfirmId(s.id)}
                      confirmOpen={confirmId === s.id} onCancelDelete={() => setConfirmId(null)}
                      onConfirmDelete={() => { onDelete(s.id); setConfirmId(null); }} deleteLabel={t("settings-inbox-automation.confirm_remove")} />
                  </div>
                </div>
                <div className="mt-2 flex flex-wrap items-center gap-1 rounded-control bg-inset px-2 py-1.5">
                  <code className="break-all font-mono text-submeta text-ink-2">{s.command}</code>
                  {(s.args ?? []).map((a, i) => <span key={i} className="rounded-chip bg-field px-1.5 py-0.5 font-mono text-submeta text-accent-ink">{a}</span>)}
                </div>
                <div className="mt-1.5 flex flex-wrap items-center gap-x-4 gap-y-1 text-submeta text-ink-3">
                  <span>{t("settings-inbox-automation.interval_label")}{t("settings-inbox-automation.colon")}<strong className="tabular-nums text-ink-2">{s.interval_seconds}s</strong></span>
                  <span>{t("settings-inbox-automation.timeout_label")}{t("settings-inbox-automation.colon")}<strong className="tabular-nums text-ink-2">{s.timeout_seconds}s</strong></span>
                  <span>{t("settings-inbox-automation.format_label")}{t("settings-inbox-automation.colon")}<strong className="font-mono text-ink-2">{s.format}</strong></span>
                  <span>{t("settings-inbox-automation.tier_label")}{t("settings-inbox-automation.colon")}<strong className="font-mono text-ink-2">{s.tier}</strong></span>
                  {(s.tags ?? []).map((tag, i) => <Pill key={i} mono>{tag.key}={tag.value}</Pill>)}
                </div>
              </Card>
            ))}
          </ul>
        )}
      </section>
      <p className="px-1 text-submeta leading-relaxed text-ink-3">{t("settings-inbox-automation.source_footer")}</p>
    </div>
  );
}

// ── Scripts ───────────────────────────────────────────────────────────────────

export function ScriptsPanel({
  scripts,
  rules,
  onAdd,
  onEdit,
  onDelete,
  onToggle,
}: {
  scripts: WhitelistedScript[];
  rules: AutomationRule[];
  onAdd: () => void;
  onEdit: (s: WhitelistedScript) => void;
  onDelete: (id: string) => void;
  onToggle: (id: string, enabled: boolean) => void;
}) {
  const [confirmId, setConfirmId] = useState<string | null>(null);
  const [blocked, setBlocked] = useState<AutomationRule[] | null>(null);
  const counts = referencedScriptIds(rules);
  const blockedMessage = blocked
    ? t("settings-inbox-automation.remove_script_blocked_body", { rules: blocked.map((r) => r.name || r.id).join(t("settings-inbox-automation.list_sep")) })
    : undefined;
  return (
    <div className="flex flex-col gap-3" data-inbox-scripts>
      {blockedMessage && (
        <p role="alert" className="rounded-control bg-red-tint px-3 py-2 text-submeta text-red" data-script-blocked>
          {t("settings-inbox-automation.remove_script_blocked_title")}{t("settings-inbox-automation.colon")}{blockedMessage}
        </p>
      )}
      <div className="flex flex-wrap items-center justify-between gap-2 px-1">
        <p className="min-w-0 flex-1 text-submeta leading-relaxed text-ink-3">{t("settings-inbox-automation.script_section_hint")}</p>
        <button type="button" onClick={onAdd} className="inline-flex min-h-8 shrink-0 items-center gap-1 rounded-control bg-accent px-3 text-meta font-semibold text-white hover:opacity-90">
          <Icon name="plus" size={13} stroke={2.4} />{t("settings-inbox-automation.add_script")}
        </button>
      </div>
      <section className="overflow-hidden rounded-card bg-surface shadow-card">
        {scripts.length === 0 ? (
          <EmptyState title={t("settings-inbox-automation.empty_scripts_title")} desc={t("settings-inbox-automation.empty_scripts_desc")}>
            <button type="button" onClick={onAdd} className="rounded-control bg-accent px-3 py-2 text-meta font-semibold text-white">{t("settings-inbox-automation.add_script")}</button>
          </EmptyState>
        ) : (
          <ul className="divide-y divide-line">
            {scripts.map((sc) => {
              const refs = counts.get(sc.id) ?? 0;
              return (
                <Card key={sc.id} dimmed={!sc.enabled}>
                  <div className="flex items-start justify-between gap-2">
                    <div className="flex min-w-0 flex-wrap items-center gap-1.5">
                      <span className="truncate text-meta font-semibold text-ink">{sc.name}</span>
                      <span className="font-mono text-submeta text-ink-3">{sc.id}</span>
                      <Pill tone={refs > 0 ? "accent" : "neutral"}>{t("settings-inbox-automation.referenced_count", { count: refs })}</Pill>
                      {!sc.enabled && <Pill tone="orange">{t("settings-inbox-automation.paused")}</Pill>}
                    </div>
                    <div className="flex shrink-0 items-center gap-2">
                      <Toggle on={sc.enabled} onChange={(v) => onToggle(sc.id, v)} label={sc.name} />
                      <Actions onEdit={() => onEdit(sc)}
                        onAskDelete={() => {
                          if (refs > 0) {
                            setBlocked(rules.filter((r) => r.script_id === sc.id));
                            return;
                          }
                          setBlocked(null);
                          setConfirmId(sc.id);
                        }}
                        confirmOpen={confirmId === sc.id} onCancelDelete={() => setConfirmId(null)}
                        onConfirmDelete={() => { onDelete(sc.id); setConfirmId(null); }} deleteLabel={t("settings-inbox-automation.confirm_remove")} />
                    </div>
                  </div>
                  <div className="mt-2 flex flex-wrap items-center gap-1 rounded-control bg-inset px-2 py-1.5">
                    <code className="break-all font-mono text-submeta text-ink-2">{sc.path}</code>
                    {(sc.args ?? []).map((a, i) => <span key={i} className="rounded-chip bg-field px-1.5 py-0.5 font-mono text-submeta text-accent-ink">{a}</span>)}
                  </div>
                  <div className="mt-1.5 flex flex-wrap gap-x-4 gap-y-1 text-submeta text-ink-3">
                    <span>{t("settings-inbox-automation.timeout_label")}{t("settings-inbox-automation.colon")}<strong className="tabular-nums text-ink-2">{sc.timeout_seconds}s{t("settings-inbox-automation.timeout_bounds_hint")}</strong></span>
                    <span>{t("settings-inbox-automation.exec_mode")}</span>
                  </div>
                </Card>
              );
            })}
          </ul>
        )}
      </section>
      <p className="px-1 text-submeta leading-relaxed text-ink-3">{t("settings-inbox-automation.script_footer")}</p>
    </div>
  );
}

function EmptyState({ title, desc, children }: { title: string; desc: string; children?: React.ReactNode }) {
  return (
    <div className="flex flex-col items-center gap-1.5 px-4 py-10 text-center">
      <div className="text-meta font-semibold text-ink">{title}</div>
      <div className="max-w-md text-submeta leading-relaxed text-ink-3">{desc}</div>
      {children && <div className="mt-2 flex flex-wrap justify-center gap-2">{children}</div>}
    </div>
  );
}
