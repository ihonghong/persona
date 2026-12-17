// Collapsible wrapper around ChatView's Composer.
// Active ONLY on mobile/narrow viewports, multi-pane split views, and side panels:
// normal desktop chat stays always expanded with zero extra chrome to preserve Persona's native UX.
// In collapsible modes, defaults to a slim single-line capsule, auto-collapses back after idle
// inactivity when empty, and protects drafts, quotes, attachments, pasted blocks, IME, dictation, and popovers.
import { useCallback, useEffect, useMemo, useRef, useState, type ReactNode } from "react";
import { EXPAND_COMPOSER_EVENT, type ExpandComposerEventDetail } from "../../core/ui-contracts";
import { t } from "../../i18n";
import {
  canAutoCollapseComposer,
  COMPOSER_IDLE_AUTO_COLLAPSE_MS,
  isComposerCollapsibleSurface,
  probeComposerDomGuard,
  shouldDefaultCollapseComposer,
  useComposerSurfaceMode,
} from "../../lib/composer-collapse";
import { storedValue } from "../../lib/compatibility";
import { useComposerFiles } from "../../lib/composer-files";
import { hasImageDraft } from "../../lib/composer-images-index";
import { useComposerImages, useComposerPreparingImages } from "../../lib/composer-images";
import { useComposerPasted } from "../../lib/composer-pasted";
import { COMPOSER_INPUT } from "../../lib/dock-focus";
import { onDraftEvent, useLeftDraft, useQuotes } from "../../lib/drafts";
import { draftText } from "../../lib/inline-mentions";
import { useContexts } from "../../lib/links";
import { NARROW, useMedia } from "../../lib/viewport";
import { Icon } from "../../ui/icons";

export interface CollapsibleComposerProps {
  draftKey: string;
  placeholder?: string;
  isEmptyWelcome: boolean;
  needsImmediateInput?: boolean;
  loadingDraft?: boolean;
  disabled?: boolean;
  idleTimeoutMs?: number;
  top?: ReactNode;
  hideTopWhenCollapsed?: boolean;
  /**
   * Compact active-model summary (#26163), rendered only inside the collapsed capsule (SidePanel / split / narrow).
   * The expanded composer keeps its full ModelPill, so the model is never shown twice. Omit for surfaces that do not
   * have a resolved model; the summary itself returns null when the model is unknown.
   */
  modelSummary?: ReactNode;
  collapsedAction?: ReactNode;
  children: (ctx: { collapsed: boolean; autoFocus: boolean; top: ReactNode }) => ReactNode;
}

export function CollapsibleComposer({
  draftKey,
  placeholder,
  isEmptyWelcome,
  needsImmediateInput = false,
  loadingDraft = false,
  disabled = false,
  idleTimeoutMs = COMPOSER_IDLE_AUTO_COLLAPSE_MS,
  top,
  hideTopWhenCollapsed,
  modelSummary,
  collapsedAction,
  children,
}: CollapsibleComposerProps) {
  const surfaceMode = useComposerSurfaceMode();
  const isNarrow = useMedia(NARROW);
  const collapsible = isComposerCollapsibleSurface(surfaceMode, isNarrow);
  const leftDraft = useLeftDraft(draftKey);
  const liveQuotes = useQuotes(draftKey);
  const liveContexts = useContexts(draftKey);
  const liveImages = useComposerImages(draftKey);
  const livePreparing = useComposerPreparingImages(draftKey);
  const liveFiles = useComposerFiles(draftKey);
  const livePasted = useComposerPasted(draftKey);
  const storedDraftText = draftText(storedValue(`draft:${draftKey}`) ?? "").trim();
  const hasDraftText = leftDraft.text.trim().length > 0 || storedDraftText.length > 0;
  const hasStagedDraft = liveImages.length > 0 || livePreparing.length > 0 || liveFiles.length > 0 || livePasted.length > 0 || hasImageDraft(draftKey);
  const hasQuotes = leftDraft.quoted || liveQuotes.list.length > 0 || liveContexts.length > 0 || hasStagedDraft;
  const hasDraftContent = hasDraftText || hasQuotes;

  const computeDefaultCollapsed = useCallback(
    () =>
      shouldDefaultCollapseComposer({
        surfaceMode,
        isNarrowViewport: isNarrow,
        isEmptyWelcome,
        hasDraftContent,
        needsImmediateInput: needsImmediateInput || loadingDraft,
      }),
    [hasDraftContent, isEmptyWelcome, isNarrow, loadingDraft, needsImmediateInput, surfaceMode],
  );

  // Keep Composer's autoFocus prop stable per draftKey so manual collapse/expand never triggers
  // Composer's draft-restore effect over unsaved text within the 250ms debounce window.
  // Never auto-focus on compact/mobile/split/side-panel surfaces so mobile keyboards don't pop up
  // or block initial collapsed state.
  // eslint-disable-next-line react-hooks/exhaustive-deps -- intentionally frozen per conversation key
  const stableAutoFocus = useMemo(() => !collapsible && !computeDefaultCollapsed(), [draftKey]);

  const [collapsed, setCollapsed] = useState<boolean>(() => computeDefaultCollapsed());
  const effectiveCollapsed = collapsible && collapsed;
  const editorRef = useRef<HTMLDivElement>(null);
  const isComposingRef = useRef(false);
  const idleTimerRef = useRef<number | null>(null);
  const prevKeyRef = useRef(draftKey);
  const prevCompactRef = useRef(collapsible);
  const prevEmptyRef = useRef(isEmptyWelcome);
  const userInteractedRef = useRef(false);
  const manualCollapsedRef = useRef(false);
  const prevHasDraftRef = useRef(hasDraftContent);

  const focusInnerInput = useCallback(() => {
    const focusNow = () => {
      const box = editorRef.current;
      if (!box) return;
      const target =
        box.querySelector<HTMLElement>(COMPOSER_INPUT) ??
        box.querySelector<HTMLTextAreaElement>("textarea:not(.xterm-helper-textarea)");
      if (target && !target.matches(":disabled,[aria-disabled=true]")) {
        target.focus();
      }
    };
    if (typeof requestAnimationFrame === "function") {
      requestAnimationFrame(focusNow);
    } else {
      focusNow();
    }
  }, []);

  const expand = useCallback(
    (shouldFocus = true) => {
      userInteractedRef.current = true;
      manualCollapsedRef.current = false;
      setCollapsed(false);
      if (shouldFocus) focusInnerInput();
    },
    [focusInnerInput],
  );

  // Re-evaluate default collapsed state when switching conversations, entering/leaving collapsible layout,
  // or when an existing session's transcript finishes loading on a narrow screen.
  useEffect(() => {
    const compactNow = collapsible;
    const keyChanged = prevKeyRef.current !== draftKey;
    const enteredCompact = !prevCompactRef.current && compactNow;
    const leftCompact = prevCompactRef.current && !compactNow;
    const transcriptLoaded = prevEmptyRef.current && !isEmptyWelcome;
    prevKeyRef.current = draftKey;
    prevCompactRef.current = compactNow;
    prevEmptyRef.current = isEmptyWelcome;

    if (leftCompact) {
      setCollapsed(false);
      return;
    }

    if (keyChanged) {
      userInteractedRef.current = false;
      manualCollapsedRef.current = false;
      setCollapsed(computeDefaultCollapsed());
    } else if (enteredCompact || (transcriptLoaded && compactNow && !userInteractedRef.current)) {
      const dom = probeComposerDomGuard(editorRef.current);
      const allowed = canAutoCollapseComposer({
        hasDraftText: hasDraftContent,
        hasAttachmentsOrQuotes: hasQuotes || dom.hasStagedContent,
        isSubmittingOrLoading: loadingDraft || needsImmediateInput,
        isComposing: isComposingRef.current,
        isDictating: dom.isDictating,
        hasOpenPopover: dom.hasOpenPopover,
        hasUnsyncedNativeValue: dom.hasUnsyncedNativeValue,
        isDomFocused: dom.isDomFocused,
        allowIdleEmptyFocus: false,
      });
      if (allowed && !isEmptyWelcome) {
        setCollapsed(true);
      }
    }
  }, [collapsible, computeDefaultCollapsed, draftKey, hasDraftContent, hasQuotes, isEmptyWelcome, loadingDraft, needsImmediateInput]);

  // Any draft, quote, edit-last, or immediate-input requirement expands the composer immediately.
  useEffect(() => {
    const gainedDraft = !prevHasDraftRef.current && hasDraftContent;
    prevHasDraftRef.current = hasDraftContent;
    if (gainedDraft) manualCollapsedRef.current = false;
    if (collapsed && ((!manualCollapsedRef.current && hasDraftContent) || needsImmediateInput || loadingDraft)) {
      setCollapsed(false);
    }
  }, [collapsed, hasDraftContent, loadingDraft, needsImmediateInput]);

  // External draft mutations (Quote, Edit, Append, Image) expand immediately when collapsible.
  // Background send-failure recovery ("unsent") expands so recovered text stays visible without stealing focus from another pane.
  useEffect(() => {
    return onDraftEvent(draftKey, (ev) => {
      if (collapsible) expand(ev.type !== "unsent");
    });
  }, [collapsible, draftKey, expand]);

  // Keyboard focus shortcut (⌘I) expands ONLY the targeted composer (never fan-out across all split panes).
  useEffect(() => {
    const onExpand = (ev: Event) => {
      if (!effectiveCollapsed) return;
      const el = editorRef.current;
      if (!el || el.closest("[hidden],[inert]")) return;
      const detail = ev instanceof CustomEvent ? (ev.detail as ExpandComposerEventDetail | undefined) : undefined;
      if (detail && "targetContainer" in detail) {
        if (!detail.targetContainer || !detail.targetContainer.contains(el)) return;
      } else if (surfaceMode === "split") {
        // Unscoped fallback event only targets the focused split pane.
        const paneEl = el.closest("[data-split-pane]");
        if (paneEl && paneEl.getAttribute("data-focused") !== "true") return;
      }
      expand(true);
    };
    window.addEventListener(EXPAND_COMPOSER_EVENT, onExpand);
    return () => window.removeEventListener(EXPAND_COMPOSER_EVENT, onExpand);
  }, [effectiveCollapsed, expand, surfaceMode]);

  // Idle auto-collapse timer (15s by default): resets on any typing, focus, paste, pointer, or IME event.
  const latestGuardsRef = useRef({
    hasDraftText,
    hasQuotes,
    loadingDraft,
    isEmptyWelcome,
    needsImmediateInput,
  });
  latestGuardsRef.current = {
    hasDraftText,
    hasQuotes,
    loadingDraft,
    isEmptyWelcome,
    needsImmediateInput,
  };

  useEffect(() => {
    const clearTimer = () => {
      if (idleTimerRef.current !== null) {
        window.clearTimeout(idleTimerRef.current);
        idleTimerRef.current = null;
      }
    };
    if (!collapsible || effectiveCollapsed || idleTimeoutMs <= 0) {
      clearTimer();
      return;
    }

    const schedule = () => {
      clearTimer();
      idleTimerRef.current = window.setTimeout(() => {
        idleTimerRef.current = null;
        const g = latestGuardsRef.current;
        if (g.isEmptyWelcome || g.needsImmediateInput) {
          schedule();
          return;
        }
        const dom = probeComposerDomGuard(editorRef.current);
        const allowed = canAutoCollapseComposer({
          hasDraftText: g.hasDraftText,
          hasAttachmentsOrQuotes: g.hasQuotes || dom.hasStagedContent,
          isSubmittingOrLoading: g.loadingDraft,
          isComposing: isComposingRef.current,
          isDictating: dom.isDictating,
          hasOpenPopover: dom.hasOpenPopover,
          hasUnsyncedNativeValue: dom.hasUnsyncedNativeValue,
          isDomFocused: dom.isDomFocused,
          allowIdleEmptyFocus: true,
        });
        if (!allowed) {
          schedule();
          return;
        }
        const active = document.activeElement;
        if (active instanceof HTMLElement && editorRef.current?.contains(active)) {
          active.blur();
        }
        setCollapsed(true);
      }, idleTimeoutMs);
    };

    const el = editorRef.current;
    const resetActivity = () => schedule();
    const onCompStart = () => {
      isComposingRef.current = true;
      schedule();
    };
    const onCompEnd = () => {
      isComposingRef.current = false;
      schedule();
    };

    schedule();
    if (el) {
      el.addEventListener("input", resetActivity, true);
      el.addEventListener("keydown", resetActivity, true);
      el.addEventListener("paste", resetActivity, true);
      el.addEventListener("pointerdown", resetActivity, true);
      el.addEventListener("focusin", resetActivity, true);
      el.addEventListener("compositionstart", onCompStart, true);
      el.addEventListener("compositionend", onCompEnd, true);
    }

    return () => {
      clearTimer();
      if (el) {
        el.removeEventListener("input", resetActivity, true);
        el.removeEventListener("keydown", resetActivity, true);
        el.removeEventListener("paste", resetActivity, true);
        el.removeEventListener("pointerdown", resetActivity, true);
        el.removeEventListener("focusin", resetActivity, true);
        el.removeEventListener("compositionstart", onCompStart, true);
        el.removeEventListener("compositionend", onCompEnd, true);
      }
    };
  }, [collapsible, effectiveCollapsed, idleTimeoutMs]);

  const hideTop = effectiveCollapsed && hideTopWhenCollapsed;
  const topSlot = useMemo(() => top && (
    <div
      data-composer-top={collapsible ? "collapsible" : true}
      hidden={hideTop}
      inert={collapsible && loadingDraft || undefined}
      className="mb-2 overflow-hidden rounded-card bg-surface/95 shadow-card backdrop-blur-md empty:hidden"
    >
      {top}
    </div>
  ), [collapsible, hideTop, loadingDraft, top]);

  return (
    <div
      data-collapsible-composer
      data-composer-collapsed={effectiveCollapsed ? "true" : "false"}
      data-composer-surface={surfaceMode}
      className="w-full"
    >
      {collapsible && !collapsed && !isEmptyWelcome && !needsImmediateInput && (
        <div className="mx-auto mb-1 flex w-full max-w-3xl justify-end">
          <button
            type="button"
            data-composer-collapse-btn
            onClick={() => {
              userInteractedRef.current = true;
              manualCollapsedRef.current = true;
              setCollapsed(true);
            }}
            aria-label={t("chat-composer.collapse_composer")}
            title={t("chat-composer.collapse_composer")}
            className="flex items-center gap-1 rounded-control px-1.5 py-0.5 text-xs text-ink-3 transition-colors hover:bg-hover hover:text-ink"
          >
            <Icon name="chevron" size={11} />
            <span>{t("chat-composer.collapse_composer")}</span>
          </button>
        </div>
      )}
      {collapsible && topSlot}
      {effectiveCollapsed && (
        <div className="mx-auto flex w-full max-w-3xl items-center gap-2 py-1">
          <button
            type="button"
            data-composer-collapsed-bar
            disabled={disabled}
            onClick={() => expand(true)}
            className="flex h-9 min-w-0 flex-1 items-center gap-2 rounded-card border border-line bg-surface px-3 text-left text-xs text-ink-3 shadow-hairline transition-colors hover:border-line-2 hover:bg-hover hover:text-ink disabled:opacity-60"
          >
            <Icon name="edit" size={13} className="shrink-0 text-ink-3" />
            <span className="min-w-0 flex-1 truncate">{placeholder?.trim() || t("chat-composer.expand_composer")}</span>
            {modelSummary}
            <Icon name="chevronUp" size={13} className="shrink-0 text-ink-3" />
          </button>
          {collapsedAction}
        </div>
      )}

      {/* Keep Composer mounted while collapsed so unsent drafts, attachments, and uploads are never lost. */}
      <div ref={editorRef} className={effectiveCollapsed ? "hidden" : "w-full"} aria-hidden={effectiveCollapsed || undefined}>
        {children({ collapsed: effectiveCollapsed, autoFocus: stableAutoFocus, top: collapsible ? undefined : topSlot })}
      </div>
    </div>
  );
}
