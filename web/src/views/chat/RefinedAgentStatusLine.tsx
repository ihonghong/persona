// Refined one-line chat status bar (Settings › Labs: session-insights, #30151).
// Loaded lazily from AgentStatusLine only when the browser-local lab toggle is on,
// keeping session-insights and status-line preference code off the cold path when off.
import { Fragment, useCallback, useEffect, useId, useLayoutEffect, useMemo, useRef, useState, type CSSProperties, type ReactNode, type RefObject } from "react";
import { createPortal } from "react-dom";
import { t } from "../../i18n";
import { currentContextTokens } from "../../lib/context-usage";
import { sourceSubtitle } from "../../lib/format";
import { agentLabel } from "../../lib/mentions";
import { togglePanel } from "../../lib/panel";
import { summarizeSessionPerformance } from "../../lib/session-insights";
import {
  isDefaultStatusLinePrefs,
  moveStatusLineItem,
  resetStatusLinePrefs,
  toggleStatusLineItem,
  useStatusLinePrefs,
  writeStatusLinePrefs,
  type StatusLineItemId,
  type StatusLinePrefs,
} from "../../lib/status-line-prefs";
import { formatRate, useLatestRate } from "../../lib/token-rate";
import type { Item, Session } from "../../lib/types";
import { countdown, resetLabel, useUsageWindows, windowKey } from "../../lib/usage-windows";
import { cx, EASE, Switch, useNow } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { placeMenu, useEscapeClose, useModalFocus } from "../../ui/overlay";
import { gitPanelCwd, sessionQuota, useStatusControls, workingLocation, type AgentStatusLineProps } from "./AgentStatusLine";
import { meterVariant } from "./composer-layout/resolve";
import {
  COMPOSER_STATUS_QUOTA,
  COMPOSER_STATUS_SOURCE,
  COMPOSER_STATUS_WORKSPACE,
} from "./composer-status-bar-placements";
import { ContextMeter, hasSessionTokenUsage } from "./ContextMeter";

const EMPTY_ITEMS: readonly Item[] = [];
const MENU_WIDTH = 272;
const MENU_MAX_HEIGHT = "min(70vh, 360px)";

interface RuntimeDisplay {
  label: string;
  title: string;
  icon: "terminal" | "appWindow" | "agent";
}

function conciseRuntime(session: Session, isAssistant: boolean, showSource?: boolean): RuntimeDisplay | null {
  const fullSource = showSource ? sourceSubtitle(session) : "";
  if (isAssistant) {
    if (!fullSource) return null;
    // Strip any " · detail" suffix so the inline label stays concise and dot-free.
    const label = fullSource.split(" · ")[0]!.trim();
    return label ? { label, title: fullSource, icon: "agent" } : null;
  }
  if (session.source_kind === "identity_conflict") {
    const label = t("lib-format.source_identity_conflict");
    return { label, title: fullSource || label, icon: "agent" };
  }
  const raw = session.agent_label || session.agent || session.source_kind;
  if (!raw) return null;
  const label = agentLabel(session);
  if (!label) return null;
  const icon = session.source_kind === "claude_desktop" ? "appWindow" : session.source_kind === "runtime" ? "agent" : "terminal";
  return { label, title: fullSource || label, icon };
}

function itemLabel(id: StatusLineItemId): string {
  return t(`chat-agent-status.item_${id}`);
}

interface StatusLineMenuProps {
  anchor: RefObject<HTMLElement | null>;
  prefs: StatusLinePrefs;
  applicableItems: readonly StatusLineItemId[];
  hasSpeedData: boolean;
  quotaAllowed: boolean;
  quotaSummary: string | null;
  onClose: () => void;
}

function StatusLineMenu({
  anchor,
  prefs,
  applicableItems,
  hasSpeedData,
  quotaAllowed,
  quotaSummary,
  onClose,
}: StatusLineMenuProps) {
  const panelRef = useRef<HTMLDivElement>(null);
  const titleId = useId();
  const [place, setPlace] = useState<{ left: number; top: number; width: number } | null>(null);

  useEscapeClose(true, onClose);
  useModalFocus(panelRef, true);

  useEffect(() => {
    const onPointerDown = (e: PointerEvent) => {
      const target = e.target as Node | null;
      if (!target) return;
      if (panelRef.current?.contains(target) || anchor.current?.contains(target)) return;
      onClose();
    };
    document.addEventListener("pointerdown", onPointerDown, true);
    return () => document.removeEventListener("pointerdown", onPointerDown, true);
  }, [anchor, onClose]);

  useLayoutEffect(() => {
    const panel = panelRef.current;
    const trigger = anchor.current;
    if (!panel || !trigger) return;
    const measure = () => {
      const rect = trigger.getBoundingClientRect();
      const at = placeMenu(rect, panel.offsetHeight || 240, {
        width: MENU_WIDTH,
        align: "right",
        side: "top",
        screenW: innerWidth,
        screenH: innerHeight,
        gap: 8,
      });
      setPlace((prev) => (
        prev && prev.left === at.left && prev.top === at.top && prev.width === at.width
          ? prev
          : { left: at.left, top: at.top, width: at.width }
      ));
    };
    measure();
    const observer = typeof ResizeObserver === "undefined" ? null : new ResizeObserver(measure);
    observer?.observe(panel);
    addEventListener("resize", measure);
    addEventListener("scroll", measure, { capture: true, passive: true });
    return () => {
      observer?.disconnect();
      removeEventListener("resize", measure);
      removeEventListener("scroll", measure, { capture: true });
    };
  }, [anchor, applicableItems.length, quotaAllowed, quotaSummary]);

  const isDefault = isDefaultStatusLinePrefs(prefs);
  const style: CSSProperties = place
    ? {
        left: place.left,
        top: place.top,
        width: place.width,
        maxHeight: MENU_MAX_HEIGHT,
        animation: `pop-in 140ms ${EASE} both`,
        transformOrigin: "bottom right",
      }
    : { left: 0, top: 0, width: MENU_WIDTH, maxHeight: MENU_MAX_HEIGHT, visibility: "hidden" };

  return createPortal(
    <div
      ref={panelRef}
      role="dialog"
      aria-labelledby={titleId}
      tabIndex={-1}
      data-status-line-menu
      className="fixed z-50 flex flex-col overflow-hidden rounded-xl border border-line bg-surface text-label text-ink shadow-overlay outline-none"
      style={style}
    >
      <div className="flex shrink-0 items-center justify-between gap-2 border-b border-line px-3 py-2">
        <h2 id={titleId} className="text-meta font-semibold text-ink">
          {t("chat-agent-status.status_line_title")}
        </h2>
        <button
          type="button"
          disabled={isDefault}
          onClick={() => void resetStatusLinePrefs()}
          data-status-line-reset
          className="rounded-md px-1.5 py-0.5 text-submeta font-medium text-ink-2 transition-colors hover:bg-hover hover:text-ink disabled:pointer-events-none disabled:opacity-40 focus-visible:outline focus-visible:outline-2 focus-visible:outline-accent"
        >
          {t("chat-agent-status.reset_defaults")}
        </button>
      </div>

      <div className="flex min-h-0 flex-1 flex-col gap-0.5 overflow-y-auto p-1.5">
        {applicableItems.map((id, index) => {
          const label = itemLabel(id);
          const visible = prefs.visible[id];
          const first = index === 0;
          const last = index === applicableItems.length - 1;
          const hint = id === "speed" && !hasSpeedData ? t("chat-agent-status.speed_no_data") : null;
          return (
            <div
              key={id}
              data-status-line-pref={id}
              className="flex items-center justify-between gap-2 rounded-lg px-2 py-1.5 transition-colors hover:bg-hover/60"
            >
              <div className="flex min-w-0 flex-1 items-center gap-2">
                <Switch
                  on={visible}
                  onChange={() => void writeStatusLinePrefs(toggleStatusLineItem(prefs, id))}
                  label={label}
                />
                <div className="min-w-0 flex-1">
                  <div className={cx("truncate text-label", visible ? "text-ink" : "text-ink-3")}>{label}</div>
                  {hint && <div className="truncate text-submeta text-ink-3">{hint}</div>}
                </div>
              </div>
              <div className="flex shrink-0 items-center gap-0.5">
                <button
                  type="button"
                  disabled={first}
                  onClick={() => void writeStatusLinePrefs(moveStatusLineItem(prefs, id, "up", applicableItems))}
                  aria-label={t("chat-agent-status.move_up", { item: label })}
                  title={t("chat-agent-status.move_up", { item: label })}
                  data-status-line-move-up={id}
                  className="touch-hit inline-flex size-6 items-center justify-center rounded-md text-ink-3 transition-colors hover:bg-hover hover:text-ink disabled:pointer-events-none disabled:opacity-30 focus-visible:outline focus-visible:outline-2 focus-visible:outline-accent"
                >
                  <Icon name="arrowUp" size={12} />
                </button>
                <button
                  type="button"
                  disabled={last}
                  onClick={() => void writeStatusLinePrefs(moveStatusLineItem(prefs, id, "down", applicableItems))}
                  aria-label={t("chat-agent-status.move_down", { item: label })}
                  title={t("chat-agent-status.move_down", { item: label })}
                  data-status-line-move-down={id}
                  className="touch-hit inline-flex size-6 items-center justify-center rounded-md text-ink-3 transition-colors hover:bg-hover hover:text-ink disabled:pointer-events-none disabled:opacity-30 focus-visible:outline focus-visible:outline-2 focus-visible:outline-accent"
                >
                  <Icon name="arrowDown" size={12} />
                </button>
              </div>
            </div>
          );
        })}
      </div>

      {quotaAllowed && (
        <div className="shrink-0 border-t border-line p-1.5">
          <a
            href="/admin/usage"
            data-status-line-quota-link
            onClick={onClose}
            className="flex items-center justify-between gap-2 rounded-lg px-2 py-1.5 text-label text-ink-2 transition-colors hover:bg-hover hover:text-ink focus-visible:outline focus-visible:outline-2 focus-visible:outline-accent"
          >
            <span className="min-w-0 truncate">{t("chat-agent-status.quota_details")}</span>
            <span className="flex shrink-0 items-center gap-1.5 text-submeta text-ink-3 tabular-nums">
              {quotaSummary && <span>{quotaSummary}</span>}
              <Icon name="arrowUpRight" size={12} className="shrink-0" />
            </span>
          </a>
        </div>
      )}
    </div>,
    document.body,
  );
}

export function RefinedAgentStatusLine({
  session,
  leading,
  trailing,
  showSource,
  assistant,
  items,
  onCompact,
  compactBlocked,
  onJumpToItem,
}: AgentStatusLineProps) {
  const isAssistant = Boolean(assistant || session.assistant);
  const { entries, variants, wants } = useStatusControls();
  const placeVariant = variants[COMPOSER_STATUS_WORKSPACE];
  const percentOnly = variants[COMPOSER_STATUS_QUOTA] === "percent";
  const model = wants("core/composer.model") && trailing;
  const permission = wants("core/composer.permission-mode") && leading;

  const prefs = useStatusLinePrefs();
  const [menuOpen, setMenuOpen] = useState(false);
  const menuBtnRef = useRef<HTMLButtonElement>(null);
  const closeMenu = useCallback(() => setMenuOpen(false), []);

  const place = wants(COMPOSER_STATUS_WORKSPACE) && !isAssistant ? workingLocation(session) : null;
  const hasContext = currentContextTokens(session) > 0 || hasSessionTokenUsage(items);
  const showContextInline = hasContext && wants("core/composer.context-meter");
  const runtime = wants(COMPOSER_STATUS_SOURCE) ? conciseRuntime(session, isAssistant, showSource) : null;
  const quotaAllowed = !isAssistant && wants(COMPOSER_STATUS_QUOTA);
  const needQuota = quotaAllowed && (prefs.visible.quota || menuOpen);
  const accounts = useUsageWindows(needQuota);
  const now = useNow(30_000, needQuota && accounts.length > 0);
  const quota = quotaAllowed && needQuota ? sessionQuota(accounts, session, now) : null;

  const sessionKey = `${session.machine_id}/${session.session_id}`;
  const wantSpeed = prefs.visible.speed || menuOpen;
  const streamRate = useLatestRate(wantSpeed ? sessionKey : null);
  const needTurnRate = wantSpeed && streamRate === null;
  const turnRate = useMemo(
    () => needTurnRate ? summarizeSessionPerformance(items ?? EMPTY_ITEMS)?.latestTokPerSec : null,
    [needTurnRate, items],
  );
  const rate = streamRate ?? turnRate;
  const formattedSpeed = rate ? formatRate(rate) : "";
  const speedSource = streamRate !== null ? "stream" : turnRate ? "turn" : null;
  const hasSpeedData = Boolean(speedSource && formattedSpeed);

  const externalTrigger = Boolean(session.botmux_external_trigger);
  const hasBaseSurface = Boolean(place || showContextInline || hasSpeedData || runtime || quotaAllowed || model || permission);

  const applicableItems = useMemo(() => {
    if (!hasBaseSurface) return [] as StatusLineItemId[];
    return prefs.order.filter((id) => {
      if (id === "workspace") return Boolean(place);
      if (id === "context") return showContextInline;
      if (id === "speed") return true;
      if (id === "runtime") return Boolean(runtime);
      return quotaAllowed;
    });
  }, [hasBaseSurface, prefs.order, place, showContextInline, runtime, quotaAllowed]);

  useEffect(() => {
    if (!hasBaseSurface && menuOpen) setMenuOpen(false);
  }, [hasBaseSurface, menuOpen]);

  if (!hasBaseSurface && !externalTrigger) return null;

  const placeLabel = place && [place.folder || place.name, place.branch].filter(Boolean).join(" · ");
  const placeContent = place && (
    <>
      <Icon name={place.branch ? "git" : "folder"} size={12} className="shrink-0" />
      {placeVariant !== "compact" && (placeVariant !== "branch" || !place.branch) && <span className="min-w-0 truncate">
        {place.name}
        {place.subfolder && <span className="hidden @min-[28rem]/agent-status:inline">/{place.subfolder}</span>}
      </span>}
      {placeVariant !== "compact" && place.branch && <span className="min-w-0 truncate opacity-80">{place.branch}</span>}
    </>
  );
  const placeClass = "flex min-w-0 shrink items-center gap-1 whitespace-nowrap rounded-chip px-1 text-submeta text-ink-3 transition-colors";
  const placeNode = place && (session.repo_root || session.worktree || session.current_worktree || session.current_cwd ? (
    <button
      type="button"
      data-composer-source
      data-ui-placement={COMPOSER_STATUS_WORKSPACE}
      className={cx("touch-hit -mx-1 hover:bg-hover hover:text-ink focus-visible:outline focus-visible:outline-2 focus-visible:outline-accent", placeClass)}
      title={placeLabel || undefined}
      aria-label={`${t("chat-agent-status.agent_status_repository")}: ${placeLabel}`}
      onClick={() => togglePanel({ kind: "git", mid: session.machine_id, sid: session.session_id, cwd: gitPanelCwd(session) })}
    >
      {placeContent}
    </button>
  ) : (
    <span data-composer-source data-ui-placement={COMPOSER_STATUS_WORKSPACE} className={placeClass} title={placeLabel || undefined}>
      {placeContent}
    </span>
  ));

  const contextNode = showContextInline ? (
    <ContextMeter
      variant={meterVariant(variants["core/composer.context-meter"])}
      session={session}
      items={items}
      assistant={isAssistant}
      refined
      onCompact={onCompact}
      compactBlocked={compactBlocked}
      onJumpToItem={onJumpToItem}
    />
  ) : null;

  const speedNode = hasSpeedData && speedSource ? (
    <span
      data-status-line-speed
      data-speed-source={speedSource}
      title={t(
        speedSource === "stream" ? "chat-agent-status.speed_stream_title" : "chat-agent-status.speed_turn_title",
        { rate: formattedSpeed },
      )}
      className="inline-flex shrink-0 items-center gap-1 whitespace-nowrap text-submeta tabular-nums text-ink-3"
    >
      <Icon name="activity" size={12} className="shrink-0" />
      <span>
        {t(
          speedSource === "stream" ? "chat-agent-status.speed_stream" : "chat-agent-status.speed_turn",
          { rate: formattedSpeed },
        )}
      </span>
    </span>
  ) : null;

  const runtimeNode = runtime ? (
    <span
      data-composer-source
      data-ui-placement={COMPOSER_STATUS_SOURCE}
      data-status-line-runtime
      title={runtime.title}
      className="inline-flex min-w-0 shrink items-center gap-1 whitespace-nowrap text-submeta text-ink-3"
    >
      <Icon name={runtime.icon} size={12} className="shrink-0" />
      <span className={variants[COMPOSER_STATUS_SOURCE] === "icon" ? "sr-only" : "min-w-0 truncate"}>{runtime.label}</span>
    </span>
  ) : null;

  const quotaNode = quota ? (
    <a
      href="/admin/usage"
      data-ui-placement={COMPOSER_STATUS_QUOTA}
      className="touch-hit -mx-1 inline-flex shrink-0 items-center gap-1.5 whitespace-nowrap rounded-chip px-1 text-submeta tabular-nums text-ink-3 transition-colors hover:bg-hover hover:text-ink focus-visible:outline focus-visible:outline-2 focus-visible:outline-accent"
      aria-label={t("usage.title")}
      title={quota.windows.map((window) => [window.label, `${Math.round(window.used_percent)}%`, resetLabel(window.resets_at, now)].filter(Boolean).join(" ")).join(" · ")}
    >
      {quota.windows.slice(0, 2).map((window) => (
        <span key={windowKey(window)}>
          {!percentOnly && `${window.label} `}{Math.round(window.used_percent)}%
          {!percentOnly && window.resets_at && ` ↻${countdown(window.resets_at, now)}`}
        </span>
      ))}
    </a>
  ) : null;

  const quotaSummary = quota
    ? quota.windows.slice(0, 2).map((w) => `${w.label} ${Math.round(w.used_percent)}%`).join(" · ")
    : null;

  const renderedGroups: { id: string; node: ReactNode }[] = [];
  for (const id of applicableItems) {
    if (!prefs.visible[id]) continue;
    const node =
      id === "workspace" ? placeNode
        : id === "context" ? contextNode
          : id === "speed" ? speedNode
            : id === "runtime" ? runtimeNode
              : quotaNode;
    if (node) renderedGroups.push({ id, node });
  }
  if (model || permission) {
    const groupIds = new Map<string, string>([
      [COMPOSER_STATUS_WORKSPACE, "workspace"], [COMPOSER_STATUS_SOURCE, "runtime"],
      [COMPOSER_STATUS_QUOTA, "quota"], ["core/composer.context-meter", "context"],
    ]);
    for (const [index, { id }] of entries.entries()) {
      const node = id === "core/composer.model" ? model : id === "core/composer.permission-mode" ? permission : null;
      if (!node) continue;
      const next = entries.slice(index + 1).map((item) => groupIds.get(item.id));
      const before = renderedGroups.findIndex((group) => next.includes(group.id));
      renderedGroups.splice(before < 0 ? renderedGroups.length : before, 0, { id, node });
    }
  }

  return (
    <div data-composer-usage data-refined-status-line className="@container/agent-status min-w-0 px-2 pt-0.5">
      {hasBaseSurface ? (
        <div className="flex min-w-0 items-center gap-1.5 @min-[30rem]/agent-status:gap-2">
          <div className="flex min-w-0 flex-1 items-center gap-1.5 overflow-x-auto [scrollbar-width:none] [&::-webkit-scrollbar]:hidden @min-[30rem]/agent-status:gap-2">
            {renderedGroups.length > 0 ? (
              renderedGroups.map((group, index) => (
                <Fragment key={group.id}>
                  {index > 0 && <span aria-hidden="true" data-status-line-sep className="h-3 w-px shrink-0 bg-line" />}
                  {group.node}
                </Fragment>
              ))
            ) : (
              <span className="truncate text-submeta text-ink-3 opacity-70">
                {t("chat-agent-status.all_hidden_hint")}
              </span>
            )}
          </div>
          <button
            ref={menuBtnRef}
            type="button"
            onClick={() => setMenuOpen((open) => !open)}
            aria-haspopup="dialog"
            aria-expanded={menuOpen}
            aria-label={t("chat-agent-status.customize_status_line")}
            title={t("chat-agent-status.customize_status_line")}
            data-status-line-menu-trigger
            className={cx(
              "touch-hit inline-flex size-6 shrink-0 items-center justify-center rounded-md text-ink-3 transition-colors hover:bg-hover hover:text-ink focus-visible:outline focus-visible:outline-2 focus-visible:outline-accent",
              menuOpen && "bg-hover text-ink",
            )}
          >
            <Icon name="sliders" size={12} />
          </button>
          {menuOpen && (
            <StatusLineMenu
              anchor={menuBtnRef}
              prefs={prefs}
              applicableItems={applicableItems}
              hasSpeedData={hasSpeedData}
              quotaAllowed={quotaAllowed}
              quotaSummary={quotaSummary}
              onClose={closeMenu}
            />
          )}
        </div>
      ) : null}
      {externalTrigger && (
        <div role="status" data-testid="botmux-external-trigger-note" className="truncate pt-0.5 text-submeta text-ink-3">
          {t(session.botmux_external_trigger_reason === "owner_unset" ? "chat-botmux.owner_unset_notice" : "chat-botmux.external_trigger_notice")}
        </div>
      )}
    </div>
  );
}
