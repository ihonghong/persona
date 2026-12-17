import { t } from "../../../i18n";
import { Button, cx, Dialog } from "../../../ui/atoms";
import { Icon } from "../../../ui/icons";
import type { ConfigDiff } from "./diff";

const ENABLED_LABEL_KEYS: Record<string, string> = {
  enabled_on: "settings-inbox-automation.diff_enabled_on",
  enabled_off: "settings-inbox-automation.diff_enabled_off",
};

const ENTITY_LABEL_KEYS: Record<string, string> = {
  source: "settings-inbox-automation.diff_source_label",
  script: "settings-inbox-automation.diff_script_label",
  rule: "settings-inbox-automation.diff_rule_label",
};

const DETAIL_KEYS: Record<string, string> = {
  enabled_on_detail: "settings-inbox-automation.diff_enabled_on_detail",
  enabled_off_detail: "settings-inbox-automation.diff_enabled_off_detail",
  source_detail: "settings-inbox-automation.diff_source_detail",
  script_detail: "settings-inbox-automation.diff_script_detail",
  rule_detail: "settings-inbox-automation.diff_rule_detail",
};

function diffLabel(d: ConfigDiff): string {
  if (d.entity === "enabled") return t(ENABLED_LABEL_KEYS[d.label] ?? "settings-inbox-automation.diff_enabled_on");
  return t(ENTITY_LABEL_KEYS[d.entity] ?? "settings-inbox-automation.diff_rule_label", { label: d.label });
}

function diffDetail(d: ConfigDiff): string {
  if (!d.detailKey) return "";
  return t(DETAIL_KEYS[d.detailKey] ?? "settings-inbox-automation.diff_rule_detail");
}

/**
 * Phone-confirmation presentation. In production the write is submitted through
 * the owner-settings approval channel and the Persona phone app renders the
 * DecisionInPerson card; this dialog previews the same diff before sending.
 */
export function ApprovalDialog({
  open,
  diffs,
  submitting,
  onClose,
  onSubmit,
}: {
  open: boolean;
  diffs: ConfigDiff[];
  submitting: boolean;
  onClose: () => void;
  onSubmit: () => void;
}) {
  return (
    <Dialog
      open={open}
      onClose={onClose}
      title={t("settings-inbox-automation.approval_title")}
      width={520}
      footer={<>
        <Button tone="quiet" onClick={onClose} disabled={submitting}>{t("settings-inbox-automation.approval_later")}</Button>
        <Button tone="accent" onClick={onSubmit} busy={submitting}>{t("settings-inbox-automation.send_card")}</Button>
      </>}
    >
      <div className="flex flex-col gap-3">
        <div className="rounded-card border border-line bg-inset p-3">
          <div className="mb-2 flex items-center justify-between gap-2">
            <span className="inline-flex items-center gap-1.5 text-meta font-semibold text-ink">
              <Icon name="smartphone" size={15} className="text-accent-ink" />
              {t("settings-inbox-automation.approval_pushed")}
            </span>
            <span className="rounded-chip bg-orange-tint px-1.5 py-0.5 font-mono text-submeta text-orange">DecisionInPerson</span>
          </div>
          <p className="text-submeta leading-relaxed text-ink-2">{t("settings-inbox-automation.approval_body")}</p>
          <ul className="mt-2.5 flex max-h-56 flex-col gap-1.5 overflow-y-auto">
            {diffs.map((d, i) => (
              <li key={`${d.entity}-${d.id ?? "enabled"}-${i}`} className="flex items-start gap-2 rounded-control bg-surface px-2.5 py-2 shadow-hairline">
                <span className={cx(
                  "mt-0.5 inline-flex shrink-0 rounded-chip px-1.5 py-0.5 text-submeta font-semibold",
                  d.kind === "add" && "bg-green-tint text-green",
                  d.kind === "remove" && "bg-red-tint text-red",
                  d.kind === "modify" && "bg-accent-tint text-accent-ink",
                )}>
                  {d.kind === "add" ? `+ ${t("settings-inbox-automation.diff_add")}` : d.kind === "remove" ? `− ${t("settings-inbox-automation.diff_remove")}` : `~ ${t("settings-inbox-automation.diff_modify")}`}
                </span>
                <div className="min-w-0 flex-1">
                  <div className="break-words text-meta font-medium text-ink">{diffLabel(d)}</div>
                  {diffDetail(d) && <div className="mt-0.5 text-submeta leading-snug text-ink-3">{diffDetail(d)}</div>}
                </div>
              </li>
            ))}
          </ul>
        </div>
        <p className="text-submeta leading-relaxed text-ink-3">{t("settings-inbox-automation.approval_safety")}</p>
        <p className="rounded-control bg-inset px-2.5 py-2 text-submeta leading-relaxed text-ink-3">{t("settings-inbox-automation.approval_real_note")}</p>
      </div>
    </Dialog>
  );
}

export function PendingBar({
  count,
  onDiscard,
  onOpenApproval,
}: {
  count: number;
  onDiscard: () => void;
  onOpenApproval: () => void;
}) {
  if (count === 0) return null;
  return (
    <div
      role="region"
      aria-label={t("settings-inbox-automation.pending_title_count", { count })}
      data-inbox-pending-bar
      className="sticky bottom-3 z-30 mx-auto flex w-full max-w-3xl flex-wrap items-center gap-3 rounded-card border border-line-strong bg-surface/95 px-4 py-3 shadow-overlay backdrop-blur"
    >
      <span className="flex h-8 w-8 shrink-0 items-center justify-center rounded-control bg-orange-tint text-orange">
        <Icon name="smartphone" size={16} />
      </span>
      <div className="min-w-0 flex-1">
        <div className="text-meta font-semibold text-ink">{t("settings-inbox-automation.pending_title_count", { count })}</div>
        <div className="text-submeta text-ink-3">{t("settings-inbox-automation.pending_sub")}</div>
      </div>
      <div className="flex shrink-0 items-center gap-2">
        <Button tone="quiet" size="sm" onClick={onDiscard}>{t("settings-inbox-automation.discard_draft")}</Button>
        <Button tone="accent" size="sm" onClick={onOpenApproval}>{t("settings-inbox-automation.send_card")}</Button>
      </div>
    </div>
  );
}
