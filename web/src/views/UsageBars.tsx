// Sidebar bottom circular quota strip (#2432, #19559, #20073, #21634, docs/server/usage-windows.md).
// Stays single-row when items fit and wraps cleanly onto aligned rows on narrow sidebars or with many pinned items.
// Clicking opens a compact sidebar-flush upward popover (`UsagePopover` in the lazy chunk), keeping chat unobstructed.
import { Fragment, useRef, useState, type ReactNode } from "react";
import { t as tr } from "../i18n";
import { markId } from "../lib/agent-kind";
import { useSidebarUsageMode, useUsageAlertAt } from "../lib/sidebar-usage";
import { canonicalUsageProvider, isBalanceAccount, isHistoricalCodexReading, liveAccounts, protectReserve, remainingPercent, remainingTone, selectSidebarUsageItems, sidebarUsageNeedsAttention, sidebarWindowTitle, sourceNames, tightestRemaining, usedPercent, usePinnedUsageAccounts, useUsagePercentScale, useUsageWindows, type RemainingTone, type UnconnectedProvider, type UsageAccount, type UsageWindow } from "../lib/usage-windows";
import { AgentMark } from "../ui/AgentMark";
import { cx } from "../ui/atoms";
import { Icon } from "../ui/icons";
import { useEscapeClose } from "../ui/overlay";
import { lazyDialog } from "./LazyOverlay";
import type { RootOverlayProps } from "./shell/root-overlays";
import type { SidebarUsageVariant } from "./sidebar-placements";
import { UsageUnconnectedLoader } from "./UsageUnconnectedLoader";

const UsagePopover = lazyDialog<RootOverlayProps<"core/shell.usage-popover"> & { open: boolean; onClose: () => void }>(
  () => import("./UsagePopover").then((m) => m.UsagePopover),
);

const clamp = (p: number) => Math.min(100, Math.max(0, p));
const shown = (p: number) => `${Math.round(p)}%`;
const RING_MASK = "radial-gradient(farthest-side, transparent calc(100% - 2.3px), #000 calc(100% - 1.9px))";
export const TONE_BG: Record<RemainingTone, string> = { green: "bg-green", orange: "bg-orange", red: "bg-red" };
export const TONE_TEXT: Record<RemainingTone, string> = { green: "text-green", orange: "text-orange", red: "text-red" };
const ITEM_NAME = "min-w-0 flex-1 truncate text-submeta text-ink-2";
const ITEM_VALUE = "shrink-0 whitespace-nowrap text-submeta tabular-nums";

/** Resolve the brand/model mark shown inside a sidebar ring: model-specific marks distinguish multi-model windows. */
function stripMarkAgent(provider: string, model?: string): string {
  const m = model?.trim().toLowerCase();
  if (m) {
    if (m.includes("gemini")) return "gemini";
    if (m.includes("claude")) return "claude";
    if (m.includes("codex") || m.includes("gpt")) return "codex";
  }
  return canonicalUsageProvider(provider);
}

/** Short distinguishing token when multiple dense-mode items share the same brand icon (e.g. multiple Codex seats). */
function collisionLabel(account: UsageAccount, w?: UsageWindow): string {
  if (w?.label) return w.label;
  const raw = account.name.trim();
  const at = raw.indexOf("@");
  if (at > 0) return raw.slice(0, Math.min(at, 4));
  const prov = canonicalUsageProvider(account.provider);
  const stripped = raw.replace(new RegExp(`^${prov}\\s*[-·]?\\s*`, "i"), "").trim();
  return (stripped || raw).slice(0, 4);
}

/** Inline circular ring with embedded provider/model mark for the single-row sidebar strip (#19559, #20073). */
function StripRing({
  value,
  tone,
  stale,
  label,
  agent,
  markLabel,
  compact,
}: {
  value?: number;
  tone?: RemainingTone;
  stale?: boolean;
  label?: string;
  agent?: string;
  markLabel?: string;
  compact?: boolean;
}) {
  if (value === undefined || !tone) {
    return <span className="inline-block h-4 w-4 shrink-0 rounded-full border border-dashed border-ink-3" aria-hidden="true" />;
  }
  const v = clamp(value);
  const size = compact ? 18 : 22;
  const track = v === 0 && tone === "red" && !stale ? "color-mix(in srgb, var(--red) 35%, transparent)" : "var(--line-strong)";
  return (
    <span
      role="progressbar"
      aria-label={label}
      aria-valuemin={0}
      aria-valuemax={100}
      aria-valuenow={Math.round(v)}
      data-usage-ring
      data-tone={tone}
      className={cx("relative inline-flex shrink-0 items-center justify-center", stale && "opacity-60")}
      style={{ width: size, height: size }}
    >
      <span
        aria-hidden="true"
        className={cx("pointer-events-none absolute inset-0 rounded-full", stale ? "text-ink-3" : TONE_TEXT[tone])}
        style={{ background: `conic-gradient(currentColor ${v}%, ${track} 0)`, WebkitMaskImage: RING_MASK, maskImage: RING_MASK }}
      />
      <AgentMark agent={agent} label={markLabel} size={compact ? 9 : 11} decorative className="text-ink" />
    </span>
  );
}

const EMPTY_UNCONNECTED: readonly UnconnectedProvider[] = [];

/** Adaptive bottom usage strip (#19559, #20073, #21634); unconnected items render only when no live, notice, or historical rows exist. */
export function UsageBars({ accounts, unconnected = EMPTY_UNCONNECTED, now = Date.now(), attentionOnly = false, variant = "summary" }: { accounts: UsageAccount[]; unconnected?: readonly UnconnectedProvider[]; now?: number; attentionOnly?: boolean; variant?: SidebarUsageVariant }) {
  const [open, setOpen] = useState(false);
  const triggerRef = useRef<HTMLButtonElement>(null);
  useEscapeClose(open, () => setOpen(false));
  const pinnedIds = usePinnedUsageAccounts();
  const percentScale = useUsagePercentScale();
  const live = liveAccounts(accounts, now);
  const { items } = selectSidebarUsageItems(live, pinnedIds, attentionOnly);
  const notices = live.filter((a) => !isBalanceAccount(a) && a.windows.length === 0 && Boolean(a.notice?.trim() || a.headline?.trim())).slice(0, 2);

  const showHistorical = !items.length && live.some(isHistoricalCodexReading);
  const showUnconnected = !items.length && !notices.length && !showHistorical && unconnected.length > 0;
  if (!items.length && !notices.length && !showUnconnected && !showHistorical) return null;

  // The unconnected strip names what it is and where the click goes (UX review D13): the provider list lives in the
  // popover, while the strip stays one readable line with a chevron instead of a truncated "Claude C… +1".
  const unconnectedTip = showUnconnected
    ? tr("usage.sidebar_unconnected_tip", { names: unconnected.map((p) => p.title).join(", ") })
    : undefined;

  const totalCount = items.length + notices.length;
  const dense = totalCount >= 3;
  const compact = totalCount >= 4;

  // Count resolved mark IDs across items so identical icons in dense mode receive a compact disambiguating tag.
  const markCounts = new Map<string, number>();
  const resolvedAgents = items.map((item) => {
    const agent = stripMarkAgent(item.account.provider, item.kind === "window" ? item.window.model : undefined);
    const id = markId(agent, item.account.name);
    markCounts.set(id, (markCounts.get(id) ?? 0) + 1);
    return { agent, id };
  });

  const entries: [string, ReactNode][] = items.map((item, idx) => {
    const { agent, id } = resolvedAgents[idx];
    if (item.kind === "balance") {
      const a = item.account;
      const amount = a.balance ? `${a.balance.currency} ${a.balance.amount}`.trim() : "—";
      return [
        item.key,
        <span
          data-usage-item="balance"
          className={cx(
            "flex max-w-full items-center overflow-hidden",
            compact ? "gap-0.5" : "gap-1",
            dense ? "shrink-0" : "min-w-0 flex-1",
          )}
          title={`${a.name} · ${amount}`}
        >
          <AgentMark agent={agent} label={a.name} size={compact ? 12 : 13} decorative className={cx("text-ink", a.stale && "opacity-60")} />
          <span className={dense ? "sr-only" : ITEM_NAME}>{a.name}</span>
          <span className={cx(ITEM_VALUE, !a.stale && (!a.balance || Number(a.balance.amount) === 0) ? "text-orange" : "text-ink-2")}>{amount}</span>
        </span>,
      ];
    }
    const a = item.account;
    const w = item.kind === "window" ? item.window : undefined;
    const { remaining, reserve } = w ? { remaining: remainingPercent(w.used_percent), reserve: protectReserve(w.protect_percent) ?? 0 } : tightestRemaining(a);
    const used = w ? usedPercent(w.used_percent) : usedPercent(100 - remaining);
    const displayValue = percentScale === "used" ? used : remaining;
    const tone = remainingTone(remaining, reserve);
    const name = w ? sidebarWindowTitle(a, w) : a.name;
    const fullName = w ? `${name} ${w.label}` : a.name;
    const from = sourceNames(a);
    const metricText = percentScale === "used" ? tr("usage.used_short", { percent: shown(used) }) : tr("usage.left_short", { percent: shown(remaining) });
    const ringLabel = percentScale === "used" ? tr("usage.used_label", { name: fullName, percent: shown(used) }) : tr("usage.remaining_label", { name: fullName, percent: shown(remaining) });
    const title = [fullName, metricText, from.length ? tr("usage.sources_title", { sources: from.join(" · ") }) : "", a.stale ? tr("usage.stale_title") : ""].filter(Boolean).join(" · ");
    const subtag = dense && !compact && (markCounts.get(id) ?? 0) > 1 ? collisionLabel(a, w) : "";
    return [
      item.key,
      <span
        data-usage-item="quota"
        data-usage-window={w ? item.key : undefined}
        className={cx(
          "flex max-w-full items-center overflow-hidden",
          compact ? "gap-0.5" : "gap-1",
          dense ? "shrink-0" : "min-w-0 flex-1",
        )}
        title={title}
      >
        <StripRing
          value={displayValue}
          tone={tone}
          stale={a.stale}
          label={ringLabel}
          agent={agent}
          markLabel={a.name}
          compact={compact}
        />
        <span className={dense ? "sr-only" : ITEM_NAME}>{name}</span>
        {w && <span className={dense ? "sr-only" : "shrink-0 whitespace-nowrap text-submeta text-ink-3"}>{w.label}</span>}
        {subtag && <span data-usage-subtag className="min-w-0 truncate whitespace-nowrap text-submeta text-ink-3">{subtag}</span>}
        <span className={cx(ITEM_VALUE, "font-medium", a.stale ? "text-ink-2" : TONE_TEXT[tone])}>{shown(displayValue)}</span>
      </span>,
    ];
  });

  for (const a of notices) {
    const text = a.notice?.trim() || a.headline?.trim() || "";
    entries.push([
      `n:${a.id}`,
      <span
        data-usage-notice-strip={a.id}
        className={cx("flex min-w-0 items-center gap-1.5 overflow-hidden", dense ? "basis-full" : "flex-1")}
        title={`${a.name} · ${text}`}
      >
        <span className={cx("h-2 w-2 shrink-0 rounded-full bg-orange", a.stale && "opacity-60")} aria-hidden="true" />
        <span className="min-w-0 truncate text-submeta text-ink-2">{a.name}</span>
        <span className="min-w-0 flex-1 truncate text-submeta text-ink-3">{text}</span>
      </span>,
    ]);
  }

  if (variant === "compact" || variant === "icon") {
    const primary = items[0];
    const primaryNotice = !primary ? notices[0] : undefined;
    let triggerLabel = unconnectedTip ?? tr("usage.title");
    let compactBody: ReactNode;
    let iconBody: ReactNode;

    if (primary) {
      const { agent } = resolvedAgents[0];
      if (primary.kind === "balance") {
        const a = primary.account;
        const amount = a.balance ? `${a.balance.currency} ${a.balance.amount}`.trim() : "—";
        const warn = !a.balance || Number(a.balance.amount) === 0;
        triggerLabel = `${tr("usage.title")} · ${a.name} · ${amount}`;
        compactBody = (
          <span data-usage-item="balance" className="flex min-w-0 flex-1 items-center gap-1.5 overflow-hidden">
            <AgentMark agent={agent} label={a.name} size={12} decorative className={cx("text-ink", a.stale && "opacity-60")} />
            <span className={cx(ITEM_VALUE, "font-medium", warn && !a.stale ? "text-orange" : "text-ink-2")}>{amount}</span>
            {warn && <Icon name="warning" size={11} stroke={2.1} className={cx("shrink-0 text-orange", a.stale && "opacity-60")} aria-hidden="true" />}
          </span>
        );
        iconBody = (
          <span className="relative inline-flex items-center justify-center">
            <AgentMark agent={agent} label={a.name} size={14} decorative className={cx("text-ink", a.stale && "opacity-60")} />
            {warn && !a.stale && <span aria-hidden="true" data-usage-alert="orange" className="absolute -top-1 -right-1 size-1.5 rounded-full bg-orange ring-1 ring-surface" />}
          </span>
        );
      } else {
        const a = primary.account;
        const w = primary.kind === "window" ? primary.window : undefined;
        const tightestWin = w ?? (a.windows.length > 0
          ? a.windows.reduce((best, cur) => {
              const curHeadroom = remainingPercent(cur.used_percent) - (protectReserve(cur.protect_percent) ?? 0);
              const bestHeadroom = remainingPercent(best.used_percent) - (protectReserve(best.protect_percent) ?? 0);
              return curHeadroom < bestHeadroom ? cur : best;
            })
          : undefined);
        const { remaining, reserve } = w ? { remaining: remainingPercent(w.used_percent), reserve: protectReserve(w.protect_percent) ?? 0 } : tightestRemaining(a);
        const used = w ? usedPercent(w.used_percent) : usedPercent(100 - remaining);
        const displayValue = percentScale === "used" ? used : remaining;
        const tone = remainingTone(remaining, reserve);
        const name = w ? sidebarWindowTitle(a, w) : a.name;
        const fullName = w ? `${name} ${w.label}` : tightestWin ? `${a.name} ${tightestWin.label}` : a.name;
        const metricText = percentScale === "used" ? tr("usage.used_short", { percent: shown(used) }) : tr("usage.left_short", { percent: shown(remaining) });
        const ringLabel = percentScale === "used" ? tr("usage.used_label", { name: fullName, percent: shown(used) }) : tr("usage.remaining_label", { name: fullName, percent: shown(remaining) });
        const alertTone = !a.stale && (tone === "red" || tone === "orange") ? tone : undefined;
        triggerLabel = [tr("usage.title"), fullName, metricText, a.stale ? tr("usage.stale_title") : ""].filter(Boolean).join(" · ");
        compactBody = (
          <span data-usage-item="quota" data-usage-window={w ? primary.key : undefined} className="flex min-w-0 flex-1 items-center gap-1.5 overflow-hidden">
            <StripRing value={displayValue} tone={tone} stale={a.stale} label={ringLabel} agent={agent} markLabel={a.name} compact />
            {tightestWin?.label && <span className="shrink-0 whitespace-nowrap text-submeta text-ink-3">{tightestWin.label}</span>}
            <span className={cx(ITEM_VALUE, "font-medium", a.stale ? "text-ink-2" : TONE_TEXT[tone])}>{shown(displayValue)}</span>
            {alertTone && (
              <span aria-hidden="true" data-usage-alert={alertTone} className={cx("inline-flex shrink-0", TONE_TEXT[alertTone])}>
                <Icon name={alertTone === "red" ? "alertCircle" : "warning"} size={11} stroke={2.1} />
              </span>
            )}
          </span>
        );
        iconBody = (
          <span className="relative inline-flex items-center justify-center">
            <StripRing value={displayValue} tone={tone} stale={a.stale} label={ringLabel} agent={agent} markLabel={a.name} compact />
            {alertTone && (
              <span
                aria-hidden="true"
                data-usage-alert={alertTone}
                className={cx("absolute -top-0.5 -right-0.5 size-1.5 rounded-full ring-1 ring-surface", TONE_BG[alertTone])}
              />
            )}
          </span>
        );
      }
    } else if (primaryNotice) {
      const text = primaryNotice.notice?.trim() || primaryNotice.headline?.trim() || "";
      triggerLabel = `${tr("usage.title")} · ${primaryNotice.name} · ${text}`;
      compactBody = (
        <span data-usage-notice-strip={primaryNotice.id} className="flex min-w-0 flex-1 items-center gap-1.5 overflow-hidden">
          <Icon name="warning" size={12} stroke={2.1} className={cx("shrink-0 text-orange", primaryNotice.stale && "opacity-60")} aria-hidden="true" />
          <span className="min-w-0 truncate text-submeta text-ink-2">{primaryNotice.name}</span>
        </span>
      );
      iconBody = <Icon name="warning" size={14} stroke={2} className={cx("text-orange", primaryNotice.stale && "opacity-60")} aria-hidden="true" />;
    } else if (showHistorical) {
      triggerLabel = `${tr("usage.title")} · ${tr("usage.codex_local_reading")}`;
      compactBody = (
        <span className="flex min-w-0 flex-1 items-center gap-1.5 overflow-hidden">
          <StripRing />
          <span className={ITEM_NAME}>{tr("usage.codex_local_reading")}</span>
        </span>
      );
      iconBody = <Icon name="gauge" size={14} stroke={1.8} className="text-ink-2" aria-hidden="true" />;
    } else {
      compactBody = (
        <span className="flex min-w-0 flex-1 items-center gap-1.5 overflow-hidden">
          <StripRing />
          <span data-usage-unconnected={unconnected[0]?.id} className={ITEM_NAME}>{tr("usage.sidebar_unconnected")}</span>
        </span>
      );
      iconBody = <Icon name="gauge" size={14} stroke={1.8} className="text-ink-2" aria-hidden="true" />;
    }

    const extraCount = totalCount > 1 ? totalCount - 1 : 0;
    return (
      <div
        className={cx("relative shrink-0 px-2.5 pb-2 pt-1", variant === "icon" && "flex items-center")}
        data-usage-bars
        data-usage-variant={variant}
        data-ui-placement="core/navigation.sidebar-usage"
      >
        <UsagePopover open={open} accounts={live} unconnected={unconnected} anchor={triggerRef.current} fitAnchor onClose={() => setOpen(false)} />
        <button
          ref={triggerRef}
          type="button"
          onClick={() => setOpen((o) => !o)}
          aria-haspopup="dialog"
          aria-expanded={open}
          aria-label={triggerLabel}
          title={triggerLabel}
          className={cx(
            "touch-hit flex items-center rounded-control shadow-hairline transition-colors hover:bg-hover",
            variant === "icon"
              ? "size-7 shrink-0 justify-center"
              : "w-full flex-nowrap gap-1.5 overflow-hidden whitespace-nowrap px-2 py-1 text-left",
            open ? "bg-hover/80 ring-1 ring-accent" : "bg-surface",
          )}
        >
          {variant === "icon" ? (
            iconBody
          ) : (
            <>
              {compactBody}
              {extraCount > 0 && <span className="shrink-0 text-submeta text-ink-3 tabular-nums">+{extraCount}</span>}
            </>
          )}
        </button>
      </div>
    );
  }

  return (
    <div className="relative shrink-0 px-2.5 pb-2 pt-1" data-usage-bars data-ui-placement="core/navigation.sidebar-usage">
      <UsagePopover open={open} accounts={live} unconnected={unconnected} anchor={triggerRef.current} fitAnchor onClose={() => setOpen(false)} />
      <button
        ref={triggerRef}
        type="button"
        onClick={() => setOpen((o) => !o)}
        aria-haspopup="dialog"
        aria-expanded={open}
        // Only override the accessible name for the unconnected strip; a connected button keeps the name built
        // from its visible provider names, percentages and warnings (review finding 4).
        aria-label={unconnectedTip}
        title={unconnectedTip ?? tr("usage.title")}
        className={cx(
          "touch-hit flex w-full items-center rounded-control text-left shadow-hairline transition-colors hover:bg-hover",
          dense
            ? cx("flex-wrap gap-x-2 gap-y-1", compact ? "px-1.5 py-1.5" : "px-2 py-1")
            : "gap-1.5 px-2 py-1",
          open ? "bg-hover/80 ring-1 ring-accent" : "bg-surface",
        )}
      >
        {entries.map(([key, node], i) => (
          <Fragment key={key}>
            {i > 0 && !dense && <span className="h-3 w-px shrink-0 bg-line" aria-hidden="true" />}
            {node}
          </Fragment>
        ))}
        {showHistorical && (
          <span className="flex min-w-0 flex-1 items-center gap-1.5">
            <StripRing />
            <span className={ITEM_NAME}>{tr("usage.codex_local_reading")}</span>
          </span>
        )}
        {showUnconnected && (
          <span className="flex min-w-0 flex-1 items-center gap-1.5 text-submeta">
            <StripRing />
            <span
              data-usage-unconnected={unconnected[0]?.id}
              className="min-w-0 flex-1 truncate text-left font-medium text-ink-2"
            >
              {tr("usage.sidebar_unconnected")}
            </span>
            <Icon name="chevronRight" size={12} stroke={2.2} className="shrink-0 text-ink-3" aria-hidden="true" />
          </span>
        )}
      </button>
    </div>
  );
}

/** The sidebar mounts. */
export function SidebarUsage({ variant, synced }: { variant?: SidebarUsageVariant; synced?: boolean }) {
  // Off in Settings (lib/sidebar-usage.ts): nothing mounts, so the usage windows are not even read.
  const mode = useSidebarUsageMode(synced ? true : undefined);
  return mode === "off" ? null : <SidebarUsageShown always={mode === "always"} variant={variant} />;
}

/** `always`: the card shows the tightest accounts whenever there is a reading, not only once one needs attention. */
function SidebarUsageShown({ always, variant }: { always: boolean; variant?: SidebarUsageVariant }) {
  useUsageAlertAt(); // draws again when the alert level changes: it decides the tones and whether the card shows
  const accounts = useUsageWindows();
  const pinned = usePinnedUsageAccounts();
  const [unconnected, setUnconnected] = useState(EMPTY_UNCONNECTED);
  const hasLiveAccounts = liveAccounts(accounts).length > 0;
  const shown = (always && hasLiveAccounts) || sidebarUsageNeedsAttention(accounts, pinned) || (!hasLiveAccounts && unconnected.length > 0);
  return (
    <>
      <UsageUnconnectedLoader accounts={accounts} onChange={setUnconnected} />
      {shown && <UsageBars accounts={accounts} unconnected={unconnected} attentionOnly={!always} variant={variant} />}
    </>
  );
}
