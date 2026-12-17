import { useMemo } from "react";
import { t } from "../../i18n";
import { agyBindings } from "../../lib/agy-account-group";
import type { AgyProfileView } from "../../lib/agy-profiles";
import type { PanelProvider, PanelRow } from "../../lib/model-panel";
import { usePublicUIPlacements } from "../../lib/ui-placements-client";
import { NARROW_QUERY, useMedia } from "../overlay";
import { cx } from "../atoms";
import { AgyProfileBadge } from "./AgyProfileBadge";
import { AGY_MANAGE_ACCOUNTS, projectAgyAccountPlacements } from "../../views/chat/agy-account-placements";

interface AccountProps {
  accounts: PanelProvider[];
  profiles: readonly AgyProfileView[];
  onRetry?: () => void;
  selected?: string;
  model?: string;
  frozen?: boolean;
  onSelect: (provider: PanelProvider) => void;
  onManage?: () => void;
  rows?: PanelRow[];
}

function usage(profile?: AgyProfileView) {
  const reading = (value?: number) => value == null ? t("agy-profiles.usage_unknown") : `${Math.round(value)}%`;
  const value = profile?.gemini_5h == null && profile?.claude_gpt_5h == null
    ? t("agy-profiles.usage_unknown")
    : `Gemini ${reading(profile.gemini_5h)} · Claude/GPT ${reading(profile.claude_gpt_5h)}`;
  return t("agy-profiles.used", { value });
}

export function AgyAccountStrip({ accounts, profiles, onRetry, selected, model, frozen, onSelect, onManage, rows }: AccountProps) {
  const bindings = agyBindings(profiles);
  const publicPlacements = usePublicUIPlacements();
  const narrow = useMedia(NARROW_QUERY);
  const agyPlacement = useMemo(
    () => projectAgyAccountPlacements(publicPlacements, narrow ? "compact" : "regular"),
    [publicPlacements, narrow],
  );
  return (
    <div role="group" aria-label={t("agy-profiles.accounts")} data-agy-accounts="" className="flex flex-wrap items-center gap-1.5 border-b border-line px-2 py-2">
      {accounts.map(provider => {
        const profile = profiles.find(item => item.launcher === provider.id);
        const related = bindings.related(provider.id);
        const target = model ? provider.models?.find(item => item.id === model)
          ?? provider.models?.find(item => item.resolved === model)
          : rows?.find(row => row.provider.id === provider.id)?.model;
        const reason = provider.unavailable || provider.locked || provider.error;
        const modelReason = target?.unavailable || (model && model !== "default" && provider.models?.length && !target ? t("agy-profiles.unsupported") : "");
        const signed = profile?.signed_in;
        const label = signed === undefined ? provider.status || t("agy-profiles.unknown") : signed ? t("agy-profiles.signed_in") : t("agy-profiles.signed_out");
        const content = <>
          <span className="flex min-w-0 items-center gap-1">
            <span aria-hidden className={cx("size-1.5 shrink-0 rounded-full", reason || modelReason || signed === false ? "bg-orange" : signed ? "bg-green" : "bg-ink-3")} />
            <AgyProfileBadge id={provider.id} />
            <span className="truncate">{profile?.display_name || label}</span>
            {profile?.display_name && <span className="shrink-0">{label}</span>}
          </span>
          <span className="break-words tabular-nums text-ink-2">{usage(profile)}</span>
          {reason && <span className="break-words text-orange">{reason}</span>}
          {modelReason && modelReason !== reason && <span className="break-words text-orange">{modelReason}</span>}
          {related.length > 0 && <span data-duplicate-binding="" className="break-words text-orange">
            {t("agy-profiles.duplicate_of", { launcher: related.join(", ") })}
          </span>}
        </>;
        const style = "flex min-w-0 max-w-full flex-col gap-1 text-left text-submeta text-ink";
        return accounts.length === 1 && !rows
          ? <div key={provider.id} className={style}>{content}</div>
          : <button key={provider.id} type="button" data-agy-account={provider.id} aria-pressed={provider.id === selected}
              disabled={frozen || Boolean(rows && (reason || modelReason || !target || signed === false || profile?.enabled === false))}
              onClick={() => onSelect(provider)}
              className={cx(style, "min-h-11 rounded-control border px-2 py-1 hover:bg-hover disabled:cursor-not-allowed",
                selected === provider.id ? "border-accent bg-accent-tint" : "border-line bg-surface")}>{content}</button>;
      })}
      {onRetry && <button type="button" disabled={frozen} onClick={onRetry}
        className="min-h-11 whitespace-nowrap text-meta text-accent-ink hover:underline">{t("agy-profiles.retry")}</button>}
      {onManage && agyPlacement.showManageAccounts && (
        <button type="button" disabled={frozen} data-ui-placement={AGY_MANAGE_ACCOUNTS} onClick={onManage}
          className="min-h-11 whitespace-nowrap text-meta text-accent-ink hover:underline">{t("agy-profiles.manage")}</button>
      )}
    </div>
  );
}
