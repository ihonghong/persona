// Lazy-loaded side-by-side reading panel for pinned or referenced conversation messages (#25420, #27755).
// Consumes the active conversation's ChatActions bridge so selecting text reuses CommentMarks +
// CommentBarOverlay (keeping highlights, numbered pins, inline notes, images, translation, side
// questions, and selection sharing synced with the left transcript), while read-only or unmounted
// conversations degrade gracefully to lightweight copy and share-image selection controls.
import { useCallback, useEffect, useMemo, useRef, useState, type CSSProperties } from "react";
import { createPortal } from "react-dom";
import { t } from "../../i18n";
import { errorText } from "../../lib/api";
import { feedCacheScope, readMemoryPage } from "../../lib/feed-cache";
import { clock } from "../../lib/format";
import type { ForwardChat, ForwardPick } from "../../lib/forward";
import {
  jumpToConversationMessage,
  makePinExcerpt,
  toggleMessagePin,
  useHasPinJumper,
  useMessagePins,
  type MessagePin,
  type MessagePinRole,
} from "../../lib/message-pins";
import { openPanel, type Panel } from "../../lib/panel";
import { exactTime } from "../../lib/relative-time";
import type { ShareSelectionInput } from "../../lib/share-image";
import { starrable, type StarOrigin } from "../../lib/starred-rows";
import { getSession, getState, useStore } from "../../lib/store";
import { useMessageActions } from "./message-action-model";
import { mediaMatches, NARROW, PHONE, useMedia } from "../../lib/viewport";
import { cx, Menu, toast, type MenuItem } from "../../ui/atoms";
import { copySelection } from "../../lib/selection-snapshot";
import { CardConversation, CardItem } from "../../ui/AssistantCard";
import { BlockShareContext, type BlockShareHandler } from "../../ui/block-share";
import { Icon } from "../../ui/icons";
import { Markdown } from "../../ui/Markdown";
import { PanelHeader } from "../../ui/PanelHeader";
import { ChatActionsContext, useLiveChatActions, type ChatActions } from "./chat-actions";
import { CommentMarks } from "./CommentMarks";
import { LatestReplyId } from "./latest-message-time";
import { LazyReplyFiles } from "./LazyFileCards";
import { LazyReplyPorts } from "./LazyTurnExtras";
import { MessageActions } from "./MessageActions";
import { replyTranslationId } from "../../lib/reply-translation-memory";
import { resolveSelectionToolbarPlacements } from "./selection-toolbar-placements";

export type MessagePanel = Extract<Panel, { kind: "message" }>;

export interface PinnedMessagePanelProps {
  panel: MessagePanel;
  onClose: () => void;
}

interface SelectionPopover {
  text: string;
  range: Range;
  left: number;
  top: number;
  above: boolean;
}

const SELECTION_EDGE_PAD = 12;
const SELECTION_GAP = 8;
const SELECTION_ESTIMATED_HALF_W = 56;
const SELECTION_BAR_HEIGHT = 36;

function measureSelectionPopover(range: Range, container: HTMLElement): Omit<SelectionPopover, "text" | "range"> | null {
  const bounds = container.getBoundingClientRect();
  // Synthetic test environments (e.g. jsdom without layout) report zero-sized rects.
  if (bounds.width === 0 && bounds.height === 0) {
    return { left: SELECTION_EDGE_PAD, top: SELECTION_EDGE_PAD, above: false };
  }
  const rects = typeof range.getClientRects === "function" ? range.getClientRects() : [];
  const fallbackRect = typeof range.getBoundingClientRect === "function" ? range.getBoundingClientRect() : null;
  const first = rects.length > 0 ? rects[0] : fallbackRect;
  const last = rects.length > 0 ? rects[rects.length - 1] : fallbackRect;
  if (!first || !last || (first.width === 0 && first.height === 0 && last.width === 0 && last.height === 0)) {
    return null;
  }
  // Hide when selection has scrolled completely out of the panel body viewport.
  if (last.bottom < bounds.top + 4 || first.top > bounds.bottom - 4) return null;

  const anchorMidX = (first.left + first.right + last.left + last.right) / 4;
  const minX = bounds.left + SELECTION_EDGE_PAD + SELECTION_ESTIMATED_HALF_W;
  const maxX = Math.max(minX, bounds.right - SELECTION_EDGE_PAD - SELECTION_ESTIMATED_HALF_W);
  const left = Math.min(Math.max(anchorMidX, minX), maxX);

  const spaceAbove = first.top - bounds.top;
  const above = spaceAbove >= SELECTION_BAR_HEIGHT + SELECTION_GAP + 4;
  const top = above
    ? Math.max(bounds.top + SELECTION_GAP, first.top - SELECTION_GAP)
    : Math.min(bounds.bottom - SELECTION_BAR_HEIGHT - SELECTION_GAP, last.bottom + SELECTION_GAP);

  return { left, top, above };
}

function switchToPin(panel: MessagePanel, pin: MessagePin): void {
  openPanel(
    {
      kind: "message",
      mid: panel.mid,
      sid: panel.sid,
      id: pin.id,
      lineId: pin.lineId,
      role: pin.role,
      text: pin.text,
      excerpt: pin.excerpt,
      ts: pin.ts,
      speaker: pin.role === "assistant" ? panel.speaker : undefined,
    },
    { replace: true },
  );
}

export default function PinnedMessagePanel({ panel, onClose }: PinnedMessagePanelProps) {
  const { mid, sid, id } = panel;
  const pins = useMessagePins(mid, sid);
  const canLocate = useHasPinJumper(mid, sid);
  const live = useLiveChatActions(mid, sid);
  const session = useStore(() => getSession(mid, sid));
  const isAssistant = useStore(
    (s) =>
      live?.actions.assistant ??
      Boolean(
        s.assistant?.main === sid ||
          s.assistant?.conversations.some((c) => c.machine_id === mid && c.session_id === sid),
      ),
  );
  const livePin = useMemo(() => pins.find((p) => p.id === id), [pins, id]);

  // Preserve the last shown snapshot for this message id so unpinning in place does not blank the reading view.
  const cachedRef = useRef<{
    id: string;
    role: MessagePinRole;
    text: string;
    excerpt: string;
    ts?: string;
    lineId?: string;
  } | null>(null);

  if (livePin) {
    cachedRef.current = {
      id: livePin.id,
      role: livePin.role,
      text: livePin.text,
      excerpt: livePin.excerpt,
      ts: livePin.ts,
      lineId: livePin.lineId,
    };
  } else if (cachedRef.current && cachedRef.current.id !== id) {
    cachedRef.current = null;
  }

  const cached = cachedRef.current?.id === id ? cachedRef.current : null;
  const role: MessagePinRole = livePin?.role ?? panel.role ?? cached?.role ?? "assistant";
  const text = livePin?.text ?? panel.text ?? cached?.text ?? "";
  const ts = livePin?.ts ?? panel.ts ?? cached?.ts;
  const lineId = livePin?.lineId ?? panel.lineId ?? cached?.lineId;
  const isPinned = Boolean(livePin);

  const activePinIndex = useMemo(() => pins.findIndex((p) => p.id === id), [pins, id]);
  const cwd = session?.cwd;
  const sourceItem = useMemo(() => {
    if (!mid || !sid || !id) return undefined;
    return readMemoryPage(feedCacheScope(), mid, sid)?.items.find((it) => it.id === id);
  }, [mid, sid, id]);

  const starSource = useMemo<StarOrigin | undefined>(() => {
    if (!mid || !sid || !id) return undefined;
    const candidate: StarOrigin = {
      mid,
      sid,
      item: id,
      seq: sourceItem?.seq,
      fingerprint: sourceItem?.source_fingerprint,
    };
    return starrable(candidate) ? candidate : undefined;
  }, [mid, sid, id, sourceItem?.seq, sourceItem?.source_fingerprint]);

  const fallbackForwardChat = useCallback((): ForwardChat => {
    const liveSession = getSession(mid, sid);
    const state = getState();
    const assistant = Boolean(
      state.assistant?.main === sid ||
        state.assistant?.conversations.some((c) => c.machine_id === mid && c.session_id === sid),
    );
    const page = readMemoryPage(feedCacheScope(), mid, sid);
    return {
      mid,
      sid,
      assistant,
      title: liveSession?.title ?? "",
      items: page?.items ?? [],
      session: liveSession,
    };
  }, [mid, sid]);

  const fallbackShareMessage = useCallback(
    (pick: ForwardPick) => {
      void import("./share-image").then(
        ({ openShareMessage }) => openShareMessage(fallbackForwardChat(), pick),
        (err: unknown) => toast(errorText(err), "error"),
      );
    },
    [fallbackForwardChat],
  );

  const fallbackShareSelection = useCallback(
    (input: ShareSelectionInput) => {
      void import("./share-image").then(
        ({ openShareSelection }) => openShareSelection(fallbackForwardChat(), input),
        (err: unknown) => toast(errorText(err), "error"),
      );
    },
    [fallbackForwardChat],
  );

  const panelActions = useMemo<ChatActions>(() => {
    if (live) {
      // Never let left-pane multi-select picking mode replace the side reading panel with checkboxes.
      return { ...live.actions, pick: undefined };
    }
    return {
      draftKey: "",
      title: session?.title ?? "",
      sourceManager: session?.manager,
      canCompose: false,
      source: mid && sid ? { mid, sid } : undefined,
      speaker: panel.speaker?.trim() || t("chat-messagepins.role_assistant"),
      images: () => (readMemoryPage(feedCacheScope(), mid, sid)?.items ?? []).filter((i) => i.kind === "image"),
      shareImage: fallbackShareMessage,
      shareSelection: fallbackShareSelection,
      assistant: isAssistant,
    };
  }, [live, session?.title, session?.manager, mid, sid, panel.speaker, fallbackShareMessage, fallbackShareSelection, isAssistant]);

  const canComment = Boolean(panelActions.canCompose && panelActions.draftKey);

  const bodyRef = useRef<HTMLDivElement>(null);
  const contentRef = useRef<HTMLDivElement>(null);
  const draggingRef = useRef(false);
  const [switcherAnchor, setSwitcherAnchor] = useState<HTMLElement | null>(null);
  const [selection, setSelection] = useState<SelectionPopover | null>(null);
  const selectionRef = useRef<SelectionPopover | null>(null);
  selectionRef.current = selection;

  // Reset scroll position and transient overlays when switching to another message in the same conversation.
  useEffect(() => {
    setSwitcherAnchor(null);
    setSelection(null);
    if (bodyRef.current) bodyRef.current.scrollTop = 0;
  }, [id, mid, sid]);

  const readSelection = useCallback(() => {
    const body = bodyRef.current;
    if (!body || draggingRef.current) {
      setSelection((prev) => (prev ? null : prev));
      return;
    }
    const doc = body.ownerDocument;
    const sel = doc.getSelection();
    if (!sel || sel.isCollapsed || sel.rangeCount === 0) {
      setSelection((prev) => (prev ? null : prev));
      return;
    }
    const range = sel.getRangeAt(0);
    if (!body.contains(range.commonAncestorContainer)) {
      setSelection((prev) => (prev ? null : prev));
      return;
    }
    const selectedText = sel.toString().trim();
    if (!selectedText) {
      setSelection((prev) => (prev ? null : prev));
      return;
    }
    const pos = measureSelectionPopover(range, body);
    if (!pos) {
      setSelection((prev) => (prev ? null : prev));
      return;
    }
    const cloned = range.cloneRange();
    setSelection((prev) =>
      prev &&
      prev.text === selectedText &&
      prev.left === pos.left &&
      prev.top === pos.top &&
      prev.above === pos.above &&
      prev.range.startContainer === cloned.startContainer &&
      prev.range.startOffset === cloned.startOffset &&
      prev.range.endContainer === cloned.endContainer &&
      prev.range.endOffset === cloned.endOffset
        ? prev
        : { text: selectedText, range: cloned, ...pos },
    );
  }, []);

  // Read-only / unmounted fallback selection bar (Copy + Share as image). Writable sessions use CommentMarks.
  useEffect(() => {
    if (canComment) {
      setSelection(null);
      return;
    }
    const body = bodyRef.current;
    if (!body) return;
    const doc = body.ownerDocument;
    let raf = 0;
    const schedule = () => {
      cancelAnimationFrame(raf);
      raf = requestAnimationFrame(readSelection);
    };
    const onPointerDown = (e: PointerEvent) => {
      const target = e.target as Element | null;
      if (target?.closest?.("[data-pinned-selection-bar]")) return;
      if (target && body.contains(target)) {
        draggingRef.current = true;
        setSelection(null);
      } else {
        setSelection(null);
      }
    };
    const onPointerUp = () => {
      if (!draggingRef.current) return;
      draggingRef.current = false;
      schedule();
    };
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === "Escape" && selectionRef.current) {
        doc.getSelection()?.removeAllRanges();
        selectionRef.current = null;
        setSelection(null);
        e.preventDefault();
        e.stopPropagation();
      }
    };
    doc.addEventListener("selectionchange", schedule);
    doc.addEventListener("pointerdown", onPointerDown, true);
    doc.addEventListener("pointerup", onPointerUp, true);
    doc.addEventListener("pointercancel", onPointerUp, true);
    doc.addEventListener("keydown", onKeyDown, true);
    body.addEventListener("scroll", schedule, { passive: true });
    window.addEventListener("resize", schedule);
    return () => {
      cancelAnimationFrame(raf);
      doc.removeEventListener("selectionchange", schedule);
      doc.removeEventListener("pointerdown", onPointerDown, true);
      doc.removeEventListener("pointerup", onPointerUp, true);
      doc.removeEventListener("pointercancel", onPointerUp, true);
      doc.removeEventListener("keydown", onKeyDown, true);
      body.removeEventListener("scroll", schedule);
      window.removeEventListener("resize", schedule);
    };
  }, [canComment, readSelection]);

  const resolvedSpeaker = panel.speaker?.trim() || live?.actions.speaker || "";
  const speakerLabel = role === "user"
    ? t("chat-messageactions.me")
    : (resolvedSpeaker || t("chat-messagepins.role_assistant"));
  const timeShort = clock(ts);
  const subtitle = [speakerLabel, timeShort].filter(Boolean).join(" · ");

  const handleCopySelection = useCallback(() => {
    if (!selection) return;
    void copySelection(selection.text, selection.range);
    document.getSelection()?.removeAllRanges();
    setSelection(null);
  }, [selection]);

  const shareRangeAsImage = useCallback(
    (activeRange: Range) => {
      const boundary = contentRef.current ?? bodyRef.current;
      const shareSelection = panelActions.shareSelection;
      if (!boundary || !shareSelection) return;
      const speaker = role === "assistant" ? resolvedSpeaker || undefined : undefined;
      void import("../../lib/selection-snapshot").then(({ captureSelectionSnapshot }) => {
        if (!activeRange.startContainer.isConnected || !activeRange.endContainer.isConnected) return;
        const snapshot = captureSelectionSnapshot(activeRange, { boundary });
        if (!snapshot) return;
        shareSelection({ role, itemId: id, speaker, ts, snapshot });
      });
    },
    [panelActions.shareSelection, role, resolvedSpeaker, id, ts],
  );

  const handleShareSelectionImage = useCallback(() => {
    const body = bodyRef.current;
    if (!selection || !body) return;
    const doc = body.ownerDocument;
    const liveSel = doc.getSelection();
    const activeRange =
      liveSel && !liveSel.isCollapsed && liveSel.rangeCount > 0 && body.contains(liveSel.getRangeAt(0).commonAncestorContainer)
        ? liveSel.getRangeAt(0).cloneRange()
        : selection.range.cloneRange();
    doc.getSelection()?.removeAllRanges();
    setSelection(null);
    shareRangeAsImage(activeRange);
  }, [selection, shareRangeAsImage]);

  const handleShareBlock = useCallback<BlockShareHandler>(
    (element) => {
      if (!element.isConnected) return;
      const doc = element.ownerDocument;
      doc.getSelection()?.removeAllRanges();
      setSelection(null);
      const range = doc.createRange();
      range.selectNode(element);
      shareRangeAsImage(range);
    },
    [shareRangeAsImage],
  );

  const handleLocate = useCallback(() => {
    jumpToConversationMessage(mid, sid, { id, lineId });
    if (mediaMatches(NARROW)) onClose();
  }, [mid, sid, id, lineId, onClose]);

  const handleTogglePin = useCallback(() => {
    if (!text.trim()) return;
    const result = toggleMessagePin({ mid, sid, id, lineId, role, ts }, text);
    if (result.action === "limit") {
      toast(t("chat-messagepins.limit_reached", { max: result.max }), "info");
    }
  }, [mid, sid, id, lineId, role, ts, text]);

  const switcherItems = useMemo<MenuItem[]>(() => {
    if (pins.length === 0) return [];
    return pins.map((pin, idx) => ({
      key: pin.id,
      label: `${idx + 1}. ${pin.excerpt}`,
      icon: pin.id === id ? "check" : "pin",
      onSelect: () => {
        setSwitcherAnchor(null);
        switchToPin(panel, pin);
      },
    }));
  }, [pins, id, panel]);

  const showSwitcher = pins.length > 1 || (pins.length > 0 && !isPinned);
  const switcherCount = activePinIndex >= 0 ? `${activePinIndex + 1}/${pins.length}` : `${pins.length}`;
  const switcherLabel = activePinIndex >= 0
    ? t("chat-messagepins.switch_pin", { current: activePinIndex + 1, total: pins.length })
    : t("chat-messagepins.pinned_list", { count: pins.length });

  const pinLabel = t(isPinned ? "chat-messagepins.unpin" : "chat-messagepins.pin");
  const locateLabel = t("chat-messagepins.locate_original");

  const selectionStyle: CSSProperties | undefined = selection
    ? {
        position: "fixed",
        left: `${selection.left}px`,
        top: `${selection.top}px`,
        transform: selection.above ? "translate(-50%, -100%)" : "translate(-50%, 0)",
        zIndex: 45,
      }
    : undefined;

  return (
    <div className="flex h-full min-h-0 flex-col bg-page" data-pinned-message-panel={id}>
      <PanelHeader
        icon="pin"
        title={t("chat-messagepins.panel_title")}
        subtitle={subtitle ? <span title={exactTime(ts) || undefined}>{subtitle}</span> : undefined}
        onClose={onClose}
        actions={
          <div className="flex shrink-0 items-center gap-1">
            {showSwitcher && (
              // switches between messages in the pins panel
              <button
                type="button"
                data-pinned-panel-switcher
                aria-haspopup="menu"
                aria-expanded={Boolean(switcherAnchor)}
                aria-label={switcherLabel}
                title={switcherLabel}
                onClick={(e) => setSwitcherAnchor(switcherAnchor ? null : e.currentTarget)}
                className={cx(
                  "touch-hit inline-flex h-7 shrink-0 items-center gap-0.5 rounded-control px-2 text-xs font-medium whitespace-nowrap text-ink-2 tabular-nums transition-colors hover:bg-hover hover:text-ink motion-reduce:transition-none",
                  switcherAnchor && "bg-hover text-ink",
                )}
              >
                <span>{switcherCount}</span>
                <Icon name="chevron" size={11} stroke={2.1} className="text-ink-3" />
              </button>
            )}
            {canLocate && (
              // returns to the pinned message in the transcript
              <button
                type="button"
                data-pinned-panel-locate=""
                aria-label={locateLabel}
                title={locateLabel}
                onClick={handleLocate}
                className="touch-hit flex size-7 shrink-0 items-center justify-center rounded-control text-ink-3 transition-colors hover:bg-hover hover:text-ink motion-reduce:transition-none"
              >
                <Icon name="target" size={14} />
              </button>
            )}
            {text.trim() && (
              // unpins or pins the message open in this panel
              <button
                type="button"
                data-pinned-panel-pin
                aria-pressed={isPinned}
                aria-label={pinLabel}
                title={pinLabel}
                onClick={handleTogglePin}
                className={cx(
                  "touch-hit flex size-7 shrink-0 items-center justify-center rounded-control transition-colors motion-reduce:transition-none",
                  isPinned
                    ? "bg-accent-tint/70 text-accent-ink hover:bg-accent-tint"
                    : "text-ink-3 hover:bg-hover hover:text-ink",
                )}
              >
                <Icon name="pin" size={14} className={isPinned ? "fill-current" : undefined} />
              </button>
            )}
          </div>
        }
      />

      <ChatActionsContext.Provider value={panelActions}>
        <div
          ref={bodyRef}
          data-pinned-message-body
          className="relative min-h-0 flex-1 overflow-y-auto px-5 py-5 select-text"
        >
          <div className="min-w-0">
            {text.trim() ? (
              <LatestReplyId.Provider value={id || undefined}>
                <MessageActions
                  key={`${mid}/${sid}/${id}`}
                  text={text}
                  isUser={role === "user"}
                  copyAsMarkdown
                  ts={ts}
                  bar
                  itemId={role === "assistant" ? id : undefined}
                  messageId={role === "user" ? id : undefined}
                  starSource={starSource}
                  textLang={role === "assistant" ? sourceItem?.text_lang : undefined}
                  translationId={role === "assistant" && id ? replyTranslationId(mid, sid, id, sourceItem?.source_fingerprint) : undefined}
                >
                  <div
                    ref={contentRef}
                    data-items={id || undefined}
                    data-answer={role === "assistant" ? true : undefined}
                    data-user-bubble={role === "user" ? "" : undefined}
                    data-source-fingerprint={sourceItem?.source_fingerprint}
                    className="min-w-0 text-ink [overflow-wrap:anywhere]"
                  >
                    <BlockShareContext.Provider value={handleShareBlock}>
                      <CardConversation.Provider value={isAssistant ? sid : ""}>
                        <CardItem.Provider value={id ? { id, text } : null}>
                          <Markdown
                            text={text}
                            mid={mid}
                            cwd={cwd}
                            replyItem={role === "assistant" ? id : undefined}
                            lineBreaks
                            skipFade
                          />
                        </CardItem.Provider>
                      </CardConversation.Provider>
                    </BlockShareContext.Provider>
                  </div>
                  {role === "assistant" && mid && sid && <LazyReplyFiles text={text} mid={mid} cwd={cwd} />}
                  {role === "assistant" && mid && sid && <LazyReplyPorts text={text} mid={mid} sid={sid} cwd={cwd} />}
                </MessageActions>
              </LatestReplyId.Provider>
            ) : (
              <p data-pinned-message-empty className="text-sm text-ink-3">
                {panel.excerpt || makePinExcerpt(text) || t("chat-messagepins.panel_empty")}
              </p>
            )}
          </div>
          {text.trim() && <CommentMarks key={`${mid}/${sid}/${id}`} scroller={bodyRef} onAddImages={live?.onAddCommentImages} />}
        </div>
      </ChatActionsContext.Provider>

      {switcherAnchor && switcherItems.length > 0 && (
        // lists the messages in the pins panel
        <Menu anchor={switcherAnchor} onClose={() => setSwitcherAnchor(null)} items={switcherItems} width={280} />
      )}

      {!canComment && selection && typeof document !== "undefined" && (
        <PinnedSelectionToolbar
          style={selectionStyle}
          onCopy={handleCopySelection}
          onShareImage={panelActions.shareSelection ? handleShareSelectionImage : undefined}
        />
      )}
    </div>
  );
}

function PinnedSelectionToolbar({
  style,
  onCopy,
  onShareImage,
}: {
  style: CSSProperties | undefined;
  onCopy: () => void;
  onShareImage?: () => void;
}) {
  const resolved = useMessageActions(resolveSelectionToolbarPlacements, useMedia(PHONE));
  const visible = resolved.visible.filter(
    (id) => id === "core/message.selection-copy" || (id === "core/message.selection-share" && Boolean(onShareImage)),
  );
  if (!visible.length) return null;
  return createPortal(
    <div
      role="toolbar"
      aria-label={t("chat-messagepins.selection_actions")}
      data-pinned-selection-bar=""
      data-side-panel=""
      style={style}
      onMouseDown={(e) => e.preventDefault()}
      onPointerDown={(e) => e.preventDefault()}
      className="flex items-center gap-1 rounded-control border border-line bg-surface p-1 shadow-overlay"
    >
      {visible.map((id) =>
        id === "core/message.selection-copy" ? (
          // projected copy action for pinned message selection
          <button
            key={id}
            type="button"
            data-ui-placement={id}
            data-pinned-selection-copy=""
            aria-label={t("chat-messageactions.copy")}
            title={t("chat-messageactions.copy")}
            onClick={onCopy}
            className="flex size-7 items-center justify-center rounded-chip text-ink-2 transition-colors hover:bg-hover hover:text-ink motion-reduce:transition-none"
          >
            <Icon name="copy" size={13} />
          </button>
        ) : (
          // projected share action for pinned message selection
          <button
            key={id}
            type="button"
            data-ui-placement={id}
            data-pinned-selection-share-image=""
            aria-label={t("chat-messagepins.share_image")}
            title={t("chat-messagepins.share_image")}
            onClick={onShareImage}
            className="flex size-7 items-center justify-center rounded-chip text-ink-2 transition-colors hover:bg-hover hover:text-ink motion-reduce:transition-none"
          >
            <Icon name="share" size={13} />
          </button>
        ),
      )}
    </div>,
    document.body,
  );
}
