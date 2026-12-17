import { Fragment, lazy, Suspense, useContext, type ReactNode } from "react";
import { t } from "../../i18n";
import { shortPath, sourceSubtitle } from "../../lib/format";
import { currentContextTokens } from "../../lib/context-usage";
import { useSessionInsightsLab } from "../../lib/session-insights-lab";
import { togglePanel } from "../../lib/panel";
import { countdown, liveAccounts, resetLabel, useUsageWindows, windowKey, type UsageAccount } from "../../lib/usage-windows";
import type { Item, Session } from "../../lib/types";
import { copyText, IconButton, Menu, useMenu, useNow, type MenuItem } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { ComposerLayout, StandaloneLayout } from "./composer-layout/host";
import { meterVariant, type ComposerEntry, type ComposerEntryID } from "./composer-layout/resolve";
import {
  COMPOSER_STATUS_QUOTA,
  COMPOSER_STATUS_SOURCE,
  COMPOSER_STATUS_WORKSPACE,
} from "./composer-status-bar-placements";
import { ContextMeter, hasSessionTokenUsage } from "./ContextMeter";

const RefinedAgentStatusLine = lazy(() =>
  import("./RefinedAgentStatusLine").then((m) => ({ default: m.RefinedAgentStatusLine })),
);

export interface AgentStatusLineProps {
  session: Session;
  entry?: ComposerEntry;
  leading?: ReactNode;
  trailing?: ReactNode;
  showSource?: boolean;
  assistant?: boolean;
  items?: readonly Item[];
  onCompact?: () => boolean | void | Promise<boolean | void | unknown>;
  compactBlocked?: boolean;
  onJumpToItem?: (id: string) => void;
}

function pathParts(path: string | undefined): string[] {
  return path?.replaceAll("\\", "/").split("/").filter(Boolean) ?? [];
}

export function workingLocation(session: Session) {
  const folder = session.workspace_cwd || session.cwd;
  const repo = session.repo_root || session.worktree;
  // The branch follows the agent's current directory (#26986); the repo/folder name stays anchored to the start
  // place so the project identity and #2368 grouping do not move when the agent cd's into a linked worktree. When a
  // current place is reported it is authoritative even for a detached HEAD (current_branch omitted/empty): falling
  // back to the start branch there would show the wrong branch. Only a node with no current_* fields keeps the
  // start branch.
  const hasCurrentPlace = Boolean(session.current_worktree || session.current_cwd);
  // An explicit current_branch wins (including "" for a detached HEAD sent as such); when the key is absent a reported
  // current place means detached/unknown there (never fall back to the start branch), and only an old node without
  // current fields keeps session.branch.
  const branch = session.current_branch !== undefined
    ? session.current_branch
    : hasCurrentPlace ? "" : (session.branch ?? "");
  if (!repo) {
    const name = pathParts(folder).at(-1) ?? folder;
    return name ? { name, subfolder: "", branch, folder } : null;
  }
  const root = pathParts(session.worktree || repo);
  const cwd = pathParts(folder);
  return {
    name: pathParts(repo).at(-1) ?? repo,
    subfolder: root.every((part, index) => cwd[index] === part) ? cwd.slice(root.length).join("/") : "",
    branch,
    folder,
  };
}

/** The directory the Git panel should inspect: where the agent works now, else the start directory (#26986). */
export function gitPanelCwd(session: Session): string {
  return session.current_cwd || session.current_worktree || session.cwd || "";
}

export function sessionQuota(accounts: UsageAccount[], session: Session, now: number) {
  // The feed identifies its provider, but not which account a launcher uses. Do not guess between accounts.
  const matches = liveAccounts(accounts, now).filter((account) => account.provider === session.agent && !account.stale);
  const account = matches.length === 1 ? matches[0] : undefined;
  const windows = account?.windows.filter((window) => !window.model) ?? [];
  return windows.length ? { account, windows } : null;
}

export function AgentStatusLine(props: AgentStatusLineProps) {
  const plan = useContext(ComposerLayout);
  const refinedLab = useSessionInsightsLab();
  const line = refinedLab && !props.entry ? (
    <Suspense fallback={null}>
      <RefinedAgentStatusLine {...props} />
    </Suspense>
  ) : <LegacyAgentStatusLine {...props} />;
  return plan ? line : <StandaloneLayout scene={props.assistant || props.session.assistant ? "assistant" : "agent"}>{line}</StandaloneLayout>;
}

// Both status styles consume the same ordered controls. A moved control renders alone in its new slot.
export function useStatusControls(entry?: ComposerEntry) {
  const { bottomBar, variants } = useContext(ComposerLayout)!;
  const entries = entry ? [entry] : bottomBar;
  const wants = (id: ComposerEntryID) => entries.some((item) => item.id === id);
  return { entries, variants, wants };
}

function LegacyAgentStatusLine({ session, showSource, assistant, items, onCompact, compactBlocked, onJumpToItem, entry, leading, trailing }: AgentStatusLineProps) {
  const { entries, variants, wants } = useStatusControls(entry);
  const isAssistant = Boolean(assistant || session.assistant);
  const source = wants(COMPOSER_STATUS_SOURCE) && showSource && sourceSubtitle(session)
    ? <ComposerSource session={session} assistant variant={variants[COMPOSER_STATUS_SOURCE]} /> : null;
  const place = wants(COMPOSER_STATUS_WORKSPACE) && !isAssistant ? workingLocation(session) : null;
  const hasContext = wants("core/composer.context-meter") && (currentContextTokens(session) > 0 || hasSessionTokenUsage(items));
  const needQuota = !isAssistant && wants(COMPOSER_STATUS_QUOTA);
  const accounts = useUsageWindows(needQuota);
  const now = useNow(30_000, needQuota && accounts.length > 0);
  const quota = needQuota ? sessionQuota(accounts, session, now) : null;
  const externalTrigger = !entry && Boolean(session.botmux_external_trigger);
  const placeVariant = variants[COMPOSER_STATUS_WORKSPACE];
  const quotaVariant = variants[COMPOSER_STATUS_QUOTA];
  const placeLabel = place && [place.folder || place.name, place.branch].filter(Boolean).join(" · ");
  const placeContent = place && (
    <>
      <Icon name={place.branch ? "git" : "folder"} size={12} className="shrink-0" />
      {placeVariant !== "compact" && (placeVariant !== "branch" || !place.branch) && <span className="min-w-0 truncate">
        {place.name}
        {place.subfolder && <span className="hidden @min-[28rem]/agent-status:inline">/{place.subfolder}</span>}
      </span>}
      {placeVariant !== "compact" && place.branch && <span className="min-w-0 truncate">{place.branch}</span>}
    </>
  );
  const placeClass = "flex min-w-0 items-center gap-1 whitespace-nowrap text-submeta text-ink-3";
  const placeNode = place && (session.repo_root || session.worktree || session.current_worktree || session.current_cwd ? (
    <button
      type="button"
      data-composer-source
      data-ui-placement={COMPOSER_STATUS_WORKSPACE}
      className={`touch-hit ${placeClass}`}
      title={placeLabel || undefined}
      aria-label={`${t("chat-agent-status.agent_status_repository")}: ${placeLabel}`}
      onClick={() => togglePanel({ kind: "git", mid: session.machine_id, sid: session.session_id, cwd: gitPanelCwd(session) })}
    >
      {placeContent}
    </button>
  ) : (
    <span data-composer-source data-ui-placement={COMPOSER_STATUS_WORKSPACE} className={placeClass} title={placeLabel || undefined}>{placeContent}</span>
  ));
  const quotaNode = quota && (
    <a
      href="/admin/usage"
      data-ui-placement={COMPOSER_STATUS_QUOTA}
      className={`touch-hit min-w-0 items-center gap-2 whitespace-nowrap text-submeta text-ink-3 ${entry || quotaVariant ? "flex" : "hidden @min-[36rem]/agent-status:flex"}`}
      aria-label={t("usage.title")}
      title={quota.windows.map((window) => [window.label, `${Math.round(window.used_percent)}%`, resetLabel(window.resets_at, now)].filter(Boolean).join(" ")).join(" · ")}
    >
      {quota.windows.slice(0, 2).map((window) => (
        <span key={windowKey(window)} className="tabular-nums">
          {quotaVariant !== "percent" && `${window.label} `}{Math.round(window.used_percent)}%
          {quotaVariant !== "percent" && window.resets_at && ` ↻${countdown(window.resets_at, now)}`}
        </span>
      ))}
    </a>
  );
  const contextNode = hasContext ? (
    <ContextMeter session={session} items={items} assistant={isAssistant} onCompact={onCompact} compactBlocked={compactBlocked}
      menuLabel={entry?.visibility === "more" ? t("chat-agent-status.item_context") : undefined}
      onJumpToItem={onJumpToItem} variant={meterVariant(variants["core/composer.context-meter"])} />
  ) : null;
  const controls: Partial<Record<ComposerEntryID, ReactNode>> = {
    [COMPOSER_STATUS_WORKSPACE]: placeNode,
    [COMPOSER_STATUS_SOURCE]: source,
    [COMPOSER_STATUS_QUOTA]: quotaNode,
    "core/composer.context-meter": contextNode,
    "core/composer.permission-mode": leading,
    "core/composer.model": trailing,
  };
  if (entry) return controls[entry.id];
  const visible = entries.filter(({ id }) => controls[id]);
  if (!visible.length && !externalTrigger) return null;
  return (
    <div data-composer-usage className="@container/agent-status min-w-0 px-2 pt-0.5">
      {visible.length > 0 && (
        <div className="flex min-w-0 flex-wrap items-center gap-x-3 gap-y-1">
          {visible.map(({ id }) => <Fragment key={id}>{controls[id]}</Fragment>)}
        </div>
      )}
      {externalTrigger && (
        <div role="status" data-testid="botmux-external-trigger-note" className="truncate pt-0.5 text-submeta text-ink-3">
          {t(session.botmux_external_trigger_reason === "owner_unset" ? "chat-botmux.owner_unset_notice" : "chat-botmux.external_trigger_notice")}
        </div>
      )}
    </div>
  );
}

/** What the line under the composer says: where the chat comes from and, for an Agent, its folder (a Persona conversation
 *  shows no folder). The launcher and model are the composer's model pill (#5032, #5033). */
function composerSource(session: Session, assistant?: boolean): string[] {
  return [sourceSubtitle(session), ...(assistant ? [] : [shortPath(session.cwd)])].filter((p): p is string => Boolean(p));
}

/** Under the composer at the left (#5324, as cindy's working-folder line): the source and folder in muted 12 px, truncating,
 *  with the full values on hover. At phone width (#3533) it would show a letter or two, so it is a button that lists them. */
export function ComposerSource({ session, assistant, variant }: { session: Session; assistant?: boolean; variant?: string }) {
  const parts = composerSource(session, assistant);
  const info = useMenu();
  if (!parts.length) return <span />;
  return (
    <span data-composer-source data-ui-placement={COMPOSER_STATUS_SOURCE} className="flex min-w-0 items-center gap-1 text-xs text-ink-3">
      {variant !== "icon" && <span className={`flex min-w-0 items-center gap-1 ${variant === "label" ? "" : "max-sm:hidden"}`} title={[sourceSubtitle(session), session.cwd].filter(Boolean).join(" · ")}>
        {!assistant && session.cwd && <Icon name="folder" size={12} className="shrink-0" />}
        <span className="min-w-0 truncate">{parts.join(" · ")}</span>
      </span>}
      {variant !== "label" && <IconButton icon="info" label={t("chat-chatview.session_info")} onClick={info.open} active={Boolean(info.anchor)} size={22} iconSize={13} className={variant === "icon" ? undefined : "sm:hidden"} />}
      {info.anchor && <Menu anchor={info.anchor} onClose={info.close} side="top" align="left" width={280} header={t("chat-chatview.session_info")} items={footerRows(session, assistant)} />}
    </span>
  );
}

/** The line under the composer as menu rows (#3533): the value in full (wrapped), what it is beside it; choosing one
 *  copies it, except the source, which is a sentence to read rather than a value to paste. The launcher and model are
 *  the model pill's (#5032). */
export function footerRows(session: Session, assistant?: boolean): MenuItem[] {
  const rows: [string, string, string | undefined][] = [
    ["source", t("chat-chatview.composer_source"), sourceSubtitle(session)],
    ...(assistant ? [] : ([["folder", t("chat-sessiondialogs.folder"), shortPath(session.cwd)]] as [string, string, string | undefined][])),
  ];
  return rows.filter(([, , v]) => v).map(([key, what, v]) => ({ key, label: v!, hint: what, wrap: true, onSelect: key === "source" ? () => {} : () => void copyText(key === "folder" ? session.cwd! : v!) }));
}
