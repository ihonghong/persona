import { t } from "../../../i18n";
import { cx, Switch } from "../../../ui/atoms";
import { Icon, type IconName } from "../../../ui/icons";
import type { AuditEntry, InboxAutomationConfig } from "./types";

function GuardChip({ icon, children }: { icon: IconName; children: React.ReactNode }) {
  return (
    <span className="inline-flex items-center gap-1.5 rounded-chip bg-inset px-2 py-1 text-submeta font-medium text-ink-2">
      <Icon name={icon} size={12} stroke={2} className="shrink-0 text-accent-ink" />
      {children}
    </span>
  );
}

function PipelineNode({
  step,
  title,
  sub,
  badge,
  onClick,
  active,
}: {
  step: string;
  title: string;
  sub: React.ReactNode;
  badge?: React.ReactNode;
  onClick?: () => void;
  active?: boolean;
}) {
  const inner = (
    <div
      className={cx(
        "flex min-w-0 flex-1 flex-col gap-1 rounded-control border p-2.5 text-left transition-colors",
        onClick ? "cursor-pointer hover:bg-hover" : "cursor-default",
        active ? "border-accent/60 bg-accent-tint/40" : "border-line bg-field/60",
      )}
    >
      <div className="flex items-center justify-between gap-1">
        <span className="truncate text-submeta font-semibold text-ink-2">{step}</span>
        {badge}
      </div>
      <div className="truncate text-meta font-semibold text-ink">{title}</div>
      <div className="line-clamp-2 text-submeta leading-snug text-ink-3">{sub}</div>
    </div>
  );
  return onClick
    ? <button type="button" onClick={onClick} className="min-w-0 flex-1 text-left">{inner}</button>
    : inner;
}

export function MasterControl({
  config,
  auditCount,
  errorCount,
  pending,
  onToggleEnabled,
  onJumpTab,
}: {
  config: InboxAutomationConfig;
  auditCount: number;
  errorCount: number;
  pending: boolean;
  onToggleEnabled: (next: boolean) => void;
  onJumpTab: (tab: "sources" | "rules" | "scripts" | "audit") => void;
}) {
  const enabledSources = config.sources.filter((s) => s.enabled).length;
  const enabledScripts = config.scripts.filter((s) => s.enabled).length;
  const badge = config.enabled
    ? pending
      ? t("settings-inbox-automation.badge_pending")
      : t("settings-inbox-automation.badge_running")
    : t("settings-inbox-automation.badge_off");
  const badgeCls = config.enabled
    ? pending ? "bg-orange-tint text-orange" : "bg-green-tint text-green"
    : "bg-orange-tint text-orange";

  return (
    <section className="flex flex-col gap-3" data-inbox-master>
      <div className="flex items-center justify-between gap-2 px-1">
        <h2 className="text-label font-medium text-ink-3">{t("settings-inbox-automation.pipeline_title")}</h2>
        <span className={cx("inline-flex items-center rounded-chip px-2 py-0.5 text-submeta font-semibold", badgeCls)}>{badge}</span>
      </div>

      <div className="rounded-card bg-surface p-3.5 shadow-card">
        <div className="flex items-center gap-3">
          <span className="flex h-8 w-8 shrink-0 items-center justify-center rounded-control bg-accent-tint text-accent-ink">
            <Icon name="zap" size={15} stroke={2} />
          </span>
          <div className="min-w-0 flex-1">
            <div className="flex flex-wrap items-center gap-2">
              <span className="text-meta font-semibold text-ink">{t("settings-inbox-automation.master_title")}</span>
              <span className="rounded-chip bg-inset px-1.5 py-0.5 text-submeta text-ink-3">{t("settings-inbox-automation.default_off_tag")}</span>
            </div>
            <p className="mt-0.5 text-submeta leading-relaxed text-ink-3">{t("settings-inbox-automation.master_hint")}</p>
          </div>
          <Switch on={config.enabled} onChange={onToggleEnabled} label={t("settings-inbox-automation.master_title")} />
        </div>

        {!config.enabled && (
          <div className="mt-3 flex items-start gap-2 rounded-control bg-orange-tint px-3 py-2.5">
            <Icon name="shield" size={15} stroke={2} className="mt-0.5 shrink-0 text-orange" />
            <div className="text-submeta leading-relaxed text-orange">
              <strong className="font-semibold">{t("settings-inbox-automation.off_banner_title")}</strong>
              {t("settings-inbox-automation.off_banner_body")}
            </div>
          </div>
        )}

        <div className="mt-3 grid grid-cols-1 gap-2 sm:grid-cols-2 xl:grid-cols-4">
          <PipelineNode
            step={t("settings-inbox-automation.pipe_1_step")}
            title={t("settings-inbox-automation.pipe_1_title")}
            badge={<span className="rounded-chip bg-inset px-1.5 py-0.5 text-submeta tabular-nums text-ink-2">{t("settings-inbox-automation.pipe_count_enabled", { enabled: enabledSources, total: config.sources.length })}</span>}
            sub={config.sources.length ? t("settings-inbox-automation.pipe_1_sub_configured") : t("settings-inbox-automation.pipe_1_sub_empty")}
            onClick={() => onJumpTab("sources")}
          />
          <PipelineNode
            step={t("settings-inbox-automation.pipe_2_step")}
            title={t("settings-inbox-automation.pipe_2_title")}
            badge={<span className="rounded-chip bg-green-tint px-1.5 py-0.5 text-submeta font-semibold text-green">0 Token</span>}
            sub={<code className="font-mono">{t("settings-inbox-automation.pipe_2_sub")}</code>}
          />
          <PipelineNode
            step={t("settings-inbox-automation.pipe_3_step")}
            title={t("settings-inbox-automation.pipe_3_title")}
            badge={<span className="rounded-chip bg-inset px-1.5 py-0.5 text-submeta tabular-nums text-ink-2">{t("settings-inbox-automation.pipe_count_rules", { count: config.rules.length })}</span>}
            sub={t("settings-inbox-automation.pipe_3_sub", { scripts: enabledScripts })}
            onClick={() => onJumpTab("rules")}
          />
          <PipelineNode
            step={t("settings-inbox-automation.pipe_4_step")}
            title={t("settings-inbox-automation.pipe_4_title")}
            badge={<span className="rounded-chip bg-inset px-1.5 py-0.5 text-submeta tabular-nums text-ink-2">{t("settings-inbox-automation.pipe_count_audit", { count: auditCount })}</span>}
            sub={errorCount > 0
              ? <span className="text-orange">{t("settings-inbox-automation.pipe_4_sub_errors", { count: errorCount })}</span>
              : t("settings-inbox-automation.pipe_4_sub_ok")}
            onClick={() => onJumpTab("audit")}
          />
        </div>

        <div className="mt-2.5 flex items-start gap-2 rounded-control bg-inset px-3 py-2.5">
          <Icon name="info" size={14} stroke={2} className="mt-0.5 shrink-0 text-accent-ink" />
          <p className="text-submeta leading-relaxed text-ink-2">
            <strong className="font-semibold text-ink">{t("settings-inbox-automation.bypass_title")}</strong>
            {t("settings-inbox-automation.bypass_body")}
          </p>
        </div>

        <div className="mt-2.5 flex flex-wrap gap-1.5">
          <GuardChip icon="shield">{t("settings-inbox-automation.guard_path")}</GuardChip>
          <GuardChip icon="clock">{t("settings-inbox-automation.guard_timeout")}</GuardChip>
          <GuardChip icon="alertTriangle">{t("settings-inbox-automation.guard_failclosed")}</GuardChip>
          <GuardChip icon="smartphone">{t("settings-inbox-automation.guard_confirm")}</GuardChip>
        </div>
      </div>
    </section>
  );
}

export function auditErrorCount(entries: AuditEntry[]): number {
  return entries.filter((e) => !e.ok || e.timed_out || e.truncated).length;
}
