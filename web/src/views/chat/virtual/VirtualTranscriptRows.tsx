// Bidirectional deterministic DOM virtualization for the chat transcript. Uses @tanstack/react-virtual for the
// visible range (with our own measured-height cache and pin rules), renders only the rows in range plus pinned rows,
// and positions them absolutely inside a single reserved-height container so the DOM stays bounded while scrolling a
// long conversation down and back up on desktop and touch alike. Offscreen rows are genuinely unmounted: their
// previous measured height (or estimate) reserves their slot through the virtualizer's total size.
import { useVirtualizer, type Range as VirtualRange, type VirtualItem } from "@tanstack/react-virtual";
import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState, type RefObject } from "react";
import { segmentFoldState } from "./fold-state";
import { getMeasuredHeight, heightCacheKey, setMeasuredHeight } from "./height-cache";
import { DEFAULT_VIRTUAL_VIEW as DEFAULT_VIEW, observeViewport, observeOffset } from "./scroll-observer";
import { isPinnedRow, observePinChanges } from "./pins";
import type { VirtualTranscriptController, VirtualTranscriptRow } from "./types";
import { exchangeSteps, segmentIdentity, type Segment } from "../../../lib/turns";
import { workBlocks } from "../../../lib/work-groups";
import { estimateTurnToolViews } from "../../../lib/turn-tool-view-estimate";
import { legacyEngineSwitch } from "../../../lib/engine-switch";
import { segmentHeight } from "./estimate";

/** A cheap height estimate for a segment row the virtualizer has not measured yet. It mirrors the main blocks of
 *  SegmentView (bubble, work, reply, dividers) without running any of the heavy child renderers. */
function estimateSegmentHeight(seg: Segment, collaborationRoles?: boolean): number {
  const own = exchangeSteps(seg);
  const nodes = workBlocks(own, {
    live: false,
    turnStart: seg.user?.ts ?? seg.start,
    streaming: false,
    identity: segmentIdentity(seg),
    interrupted: seg.cut,
    collaborationRoles,
    isOpen: () => false,
  });
  const divided = Boolean(seg.modelChange?.refusal);
  const engineSwitch = collaborationRoles ? seg.engineSwitch : legacyEngineSwitch(seg.engineSwitch);
  const toolViews = estimateTurnToolViews(own);
  return segmentHeight(seg.user, nodes, divided, Boolean(engineSwitch), toolViews);
}

/** The transcript's flex gap (`gap-3.5` = 0.875rem = 14px). */
export const TRANSCRIPT_ROW_GAP = 14;
export interface VirtualRowSizeChange {
  el: HTMLElement;
  index: number;
  lineId?: string;
  was: number;
  now: number;
}

interface Props {
  rows: readonly VirtualTranscriptRow[];
  scroller: HTMLElement | null;
  /** May already be active when the lazy window first mounts. */
  revealLineId?: string;
  getReading?: () => { line: string; contentTop: number } | null;
  controllerRef?: RefObject<VirtualTranscriptController | null>;
  /** Called when a mounted row's height changes from the height its slot had (mount or resize). ChatView turns this
   *  into scroll compensation (`shiftAbove`). */
  onRowSizeChange?: (change: VirtualRowSizeChange) => void;
  /** Writes scrollTop through ChatView's scroll writer when revealing an unmounted line. */
  scrollToOffset?: (top: number) => void;
  measurements: { sessionKey: string; widthBucket: number; scope?: string; heights?: ReadonlyMap<string, number> };
  /** Called after each commit of the window (layout effect, before paint): ChatView refreshes its reading anchor from
   *  the now-current rows rather than from a scroll event's intermediate DOM. */
  onRowsCommitted?: () => void;
  /** Rows of virtual content kept mounted before/after the visible range. */
  overscan?: number;
  className?: string;
}

function rowHeightKey(row: VirtualTranscriptRow, { sessionKey, widthBucket, scope }: Props["measurements"]) {
  const segment = row.segment;
  return heightCacheKey({
    sessionKey, widthBucket,
    segmentIdentity: segment?.identity ?? `row:${row.key}`,
    foldState: segment ? segmentFoldState(scope ?? `${sessionKey}:`, segment.seg, segment.identity) : "",
  });
}

function itemKeyFor(row: VirtualTranscriptRow | undefined, heightKey: string | undefined): string {
  return row ? `${row.key}\u001f${heightKey}` : "row";
}

export function VirtualTranscriptRows({
  rows,
  scroller,
  controllerRef,
  revealLineId,
  getReading,
  onRowSizeChange,
  scrollToOffset,
  measurements,
  onRowsCommitted,
  overscan = 2,
  className,
}: Props) {
  // A Suspense preview can replace the reading anchor while this module loads. Read the
  // latest content coordinate at handoff, including scroll events since the parent rendered.
  const [transfer] = useState(() => {
    const reading = getReading?.();
    if (!reading || !scroller) return null;
    const top = scroller.scrollTop;
    return { line: reading.line, offset: reading.contentTop - top, top, active: true };
  });
  const rowsRef = useRef(rows);
  rowsRef.current = rows;
  const scrollerRef = useRef(scroller);
  scrollerRef.current = scroller;
  const onSizeRef = useRef(onRowSizeChange);
  onSizeRef.current = onRowSizeChange;
  const scrollToRef = useRef(scrollToOffset);
  scrollToRef.current = scrollToOffset;
  // Resolve keys once per row list. A fold can change locally before the next parent render,
  // so a resize must read its live fold state again before saving the new measurement.
  const keys = useMemo(() => rows.map((row) => rowHeightKey(row, measurements)), [rows, measurements]);
  const keysRef = useRef(keys);
  keysRef.current = keys;
  const measurementRef = useRef(measurements);
  measurementRef.current = measurements;
  const [preview] = useState(() => new Map(measurements.heights));
  const onCommitRef = useRef(onRowsCommitted);
  onCommitRef.current = onRowsCommitted;

  const containerRef = useRef<HTMLDivElement>(null);
  const elementsRef = useRef(new Map<number, HTMLElement>());
  const explicitPinsRef = useRef(new Set<string>());
  const pinCountsRef = useRef(new Map<string, number>());
  const [pinVersion, setPinVersion] = useState(0);
  const lastHeightRef = useRef(new WeakMap<Element, number>());
  const measuredKeyRef = useRef(new WeakMap<Element, string>());
  const observerRef = useRef<ResizeObserver | null>(null);
  const [scrollMargin, setScrollMargin] = useState(0);
  const virtualizerRef = useRef<ReturnType<typeof useVirtualizer<HTMLElement, HTMLDivElement>> | null>(null);

  const lineIndex = useMemo(() => {
    const map = new Map<string, number>();
    rows.forEach((row, index) => {
      if (row.lineId) map.set(row.lineId, index);
      if (row.members) for (const member of row.members) map.set(member.id, index);
    });
    return map;
  }, [rows]);
  const committedLines = useRef(lineIndex);
  const lineIndexRef = useRef(lineIndex);
  lineIndexRef.current = lineIndex;
  const mountedLine = (lineId: string): HTMLElement | undefined => {
    const index = lineIndexRef.current.get(lineId);
    if (index === undefined) return undefined;
    const el = elementsRef.current.get(index);
    return el?.isConnected ? el : undefined;
  };

  // Re-evaluate pins on selection/focus/menu/form changes outside React's render.
  useEffect(() => {
    const root = containerRef.current?.closest("[data-chat-scroll]") ?? containerRef.current ?? document;
    return observePinChanges(root, () => setPinVersion((n) => n + 1));
  }, []);

  // Rows that must stay mounted even when their estimated range moves away.
  const rowIndexes = useMemo(() => new Map(rows.map((row, i) => [row.key, i])), [rows]);
  const pinnedIndexes = useMemo(() => {
    const set = new Set<number>();
    rows.forEach((row, index) => {
      if (row.segment?.live || row.members?.some((member) => member.live)) set.add(index);
    });
    // Independent pins can share one slot. Resolve them against the current grouping after every prepend.
    const include = (id: string) => {
      const index = lineIndex.get(id) ?? rowIndexes.get(id);
      if (index !== undefined) set.add(index);
    };
    if (revealLineId) include(revealLineId);
    explicitPinsRef.current.forEach(include);
    return set;
  }, [rows, pinVersion, lineIndex, rowIndexes, revealLineId]);

  const extractRange = useCallback((range: VirtualRange) => {
    const start = Math.max(range.startIndex - range.overscan, 0);
    const end = Math.min(range.endIndex + range.overscan, range.count - 1);
    const out = new Set(pinnedIndexes);
    for (let i = start; i <= end; i++) out.add(i);
    // Read the mounted nodes at eviction time. A focus or selection change can precede its event,
    // and a prepend can move a pinned node to a different index in this very commit.
    for (const el of elementsRef.current.values()) {
      const index = rowIndexes.get(el.dataset.virtualKey!);
      if (index !== undefined && !out.has(index) && el.isConnected && isPinnedRow(el)) out.add(index);
    }
    return [...out].sort((a, b) => a - b);
  }, [pinnedIndexes, rowIndexes]);

  const estimateSize = useCallback((index: number) => {
    const row = rowsRef.current[index];
    if (!row) return 0;
    const cached = preview.get(row.key) ?? getMeasuredHeight(keysRef.current[index]!);
    if (cached !== undefined) return cached;
    if (row.segment) {
      // Short chats and measured rows never need to rebuild a segment's work groups for an estimate.
      return Math.max(1, row.estimate ?? estimateSegmentHeight(row.segment.seg, row.segment.collaborationRoles));
    }
    return Math.max(1, row.estimate ?? 40);
  }, [preview]);

  const getItemKey = useCallback((index: number) => itemKeyFor(rows[index], keys[index]), [rows, keys]);

  const refreshOffset = useRef<(() => void) | undefined>(undefined);
  const trackOffset = useCallback((instance: Parameters<typeof observeOffset>[0], cb: Parameters<typeof observeOffset>[1]) =>
    observeOffset(instance, cb, (read) => { refreshOffset.current = read; }), []);
  const virtualizer = useVirtualizer<HTMLElement, HTMLDivElement>({
    count: rows.length,
    getScrollElement: () => scrollerRef.current,
    estimateSize,
    getItemKey,
    overscan,
    gap: TRANSCRIPT_ROW_GAP,
    scrollMargin,
    rangeExtractor: extractRange,
    observeElementRect: observeViewport as never,
    observeElementOffset: trackOffset,
    initialRect: DEFAULT_VIEW,
    initialOffset: () => scrollerRef.current?.scrollTop ?? 0,
    useFlushSync: false,
  });
  // ChatView owns scroll anchoring (readingAnchor / landing / shiftAbove); the virtualizer must not write scrollTop
  // behind its back.
  virtualizer.shouldAdjustScrollPositionOnItemSizeChange = () => false;
  virtualizerRef.current = virtualizer;

  // Measure the list's offset inside the scroll content (for range math) without writing layout in render.
  useLayoutEffect(() => {
    const container = containerRef.current;
    const sc = scrollerRef.current;
    if (!container || !sc) return;
    const measure = () => {
      const cr = container.getBoundingClientRect();
      // jsdom has zero layout: keep the offset at 0 rather than folding scrollTop into it.
      if (cr.width === 0 && cr.height === 0) return;
      const sr = sc.getBoundingClientRect();
      const next = cr.top - sr.top + sc.scrollTop;
      if (!Number.isFinite(next)) return;
      setScrollMargin((prev) => (Math.abs(prev - next) >= 0.5 ? next : prev));
    };
    measure();
    const win = container.ownerDocument?.defaultView;
    if (win && typeof win.ResizeObserver !== "undefined") {
      const ro = new win.ResizeObserver(measure);
      const content = container.parentElement;
      if (content) ro.observe(content);
      ro.observe(sc);
      return () => ro.disconnect();
    }
    return undefined;
  }, [scroller, rows.length]);

  const applyRowHeight = useCallback((index: number, el: HTMLElement, height: number, key: string, report = true) => {
    if (!(height > 0) || !Number.isFinite(height)) return;
    const row = rowsRef.current[index];
    const previousSlot = lastHeightRef.current.get(el);
    lastHeightRef.current.set(el, height);
    measuredKeyRef.current.set(el, key);
    if (row) setMeasuredHeight(rowHeightKey(row, measurementRef.current), height);
    let was: number | undefined;
    if (previousSlot === undefined) {
      // First measurement after a mount: compare with the slot size the virtualizer reserved for this row.
      const current = virtualizerRef.current;
      if (current) current.getTotalSize();
      was = current?.measurementsCache[index]?.size;
      if (was !== undefined && Math.abs(was - height) < 0.5) was = undefined;
    } else if (Math.abs(previousSlot - height) >= 0.5) {
      was = previousSlot;
    }
    // Update the virtualizer's slot cache first: ChatView's compensation reads unmounted rows' offsets
    // (`offsetOfLine`) for semantic anchors, and those must already include this row's new height. The virtualizer
    // reserves the new size while ChatView alone compensates for the change.
    virtualizerRef.current?.resizeItem(index, height);
    if (report && was !== undefined && !transfer?.active) onSizeRef.current?.({ el, index, lineId: row?.lineId, was, now: height });
  }, [transfer]);

  const observeElement = useCallback((index: number, el: HTMLElement | null) => {
    const win = typeof window !== "undefined" ? window : undefined;
    if (!observerRef.current && win && typeof win.ResizeObserver !== "undefined") {
      observerRef.current = new win.ResizeObserver((entries) => {
        for (const entry of entries) {
          const target = entry.target as HTMLElement;
          for (const [i, node] of elementsRef.current) {
            if (node !== target) continue;
            const key = itemKeyFor(rowsRef.current[i], keysRef.current[i]);
            const height = entry.borderBoxSize?.[0]?.blockSize ?? entry.contentRect?.height ?? target.getBoundingClientRect().height;
            applyRowHeight(i, target, height, key);
            break;
          }
        }
      });
    }
    if (el) {
      elementsRef.current.set(index, el);
      const key = itemKeyFor(rowsRef.current[index], keysRef.current[index]);
      observerRef.current?.observe(el);
      // Initial/baseline measurement runs in the layout effect below, after this commit.
      if (lastHeightRef.current.has(el) && measuredKeyRef.current.get(el) !== key) lastHeightRef.current.delete(el);
    } else {
      const old = elementsRef.current.get(index);
      if (old) observerRef.current?.unobserve(old);
      elementsRef.current.delete(index);
    }
  }, [applyRowHeight]);

  // Imperative bridge for ChatView navigation/reveal/anchor code.
  const controller = useMemo<VirtualTranscriptController>(() => {
    const pin = (lineId: string) => {
      const next = (pinCountsRef.current.get(lineId) ?? 0) + 1;
      pinCountsRef.current.set(lineId, next);
      if (next !== 1) return;
      explicitPinsRef.current.add(lineId);
      setPinVersion((n) => n + 1);
    };
    const unpin = (lineId: string) => {
      const count = pinCountsRef.current.get(lineId);
      if (!count) return;
      if (count > 1) {
        pinCountsRef.current.set(lineId, count - 1);
        return;
      }
      pinCountsRef.current.delete(lineId);
      explicitPinsRef.current.delete(lineId);
      setPinVersion((n) => n + 1);
    };
    const reveal = (lineId: string, opts?: { center?: boolean }) => {
      pin(lineId);
      const mounted = mountedLine(lineId);
      if (mounted) return true;
      const sc = scrollerRef.current;
      const index = lineIndexRef.current.get(lineId);
      const v = virtualizerRef.current;
      if (!sc || index === undefined || !v) return false;
      v.getTotalSize();
      const item = v.measurementsCache[index];
      if (!item) return false;
      const view = sc.clientHeight || DEFAULT_VIEW.height;
      const top = Math.max(0, item.start - (opts?.center ? Math.max(0, view / 2 - item.size / 2) : 0));
      if (scrollToRef.current) scrollToRef.current(top);
      else sc.scrollTop = top;
      return false;
    };
    return {
      indexOfLine: (lineId) => lineIndexRef.current.get(lineId),
      offsetOfLine: (lineId) => {
        const index = lineIndexRef.current.get(lineId);
        if (index === undefined) return undefined;
        const v = virtualizerRef.current;
        if (!v) return undefined;
        v.getTotalSize();
        return v.measurementsCache[index]?.start;
      },
      pinLine: pin,
      unpinLine: unpin,
      revealLine: reveal,
      isMounted: (lineId) => Boolean(mountedLine(lineId)),
      mountedElement: mountedLine,
    };
  }, []);
  useLayoutEffect(() => {
    if (!controllerRef) return;
    controllerRef.current = controller;
    return () => { controllerRef.current = null; };
  }, [controller, controllerRef]);

  // Initial measurement for newly mounted rows and after cache keys change (width bucket / fold state).
  useLayoutEffect(() => {
    // Observe order is retained across renders; elementsRef holds the current DOM nodes.
    const containers = containerRef.current;
    if (!containers) return;
    // Seed once, before mounted measurements supersede the preview. Never carry a preview
    // estimate to another session, width or fold state.
    if (preview.size) {
      rows.forEach((row, index) => {
        const height = preview.get(row.key);
        if (height !== undefined) setMeasuredHeight(keys[index]!, height);
      });
      preview.clear();
    }
    // Refresh ChatView's reading anchor from this commit's rows before measurements below move the slots: the DOM and
    // the virtualizer cache agree at this point (the rows were rendered from these measurements).
    // A prepend moves the old viewport off the mounted range. Preserve its anchor until
    // ChatView's layout effect places it from the newly measured slots in one write.
    const previous = committedLines.current;
    committedLines.current = lineIndex;
    const reading = getReading?.();
    const shifted = reading && previous.has(reading.line) && previous.get(reading.line) !== lineIndex.get(reading.line);
    if (!shifted && !transfer?.active) onCommitRef.current?.();
    for (const [index, el] of elementsRef.current) {
      if (!el.isConnected) continue;
      const key = itemKeyFor(rowsRef.current[index], keysRef.current[index]);
      if (measuredKeyRef.current.get(el) === key) continue;
      const height = el.getBoundingClientRect().height;
      if (height > 0) applyRowHeight(index, el, height, key, !shifted);
    }
    if (transfer?.active && scroller) {
      const slot = controller.offsetOfLine(transfer.line);
      if (slot !== undefined) {
        transfer.offset -= scroller.scrollTop - transfer.top;
        scrollToRef.current?.(slot - transfer.offset);
        transfer.top = scroller.scrollTop;
      }
      onCommitRef.current?.();
    }
    // A compensated scroll can precede or coalesce with the browser event.
    refreshOffset.current?.();
  });

  useLayoutEffect(() => {
    if (!transfer || !scroller) return;
    const done = () => { transfer.active = false; };
    const frame = requestAnimationFrame(() => {
      done();
      onCommitRef.current?.();
    });
    scroller.addEventListener("touchstart", done, { passive: true });
    return () => {
      cancelAnimationFrame(frame);
      scroller.removeEventListener("touchstart", done);
    };
  }, [transfer, scroller]);

  useEffect(() => () => {
    observerRef.current?.disconnect();
    observerRef.current = null;
    elementsRef.current.clear();
  }, []);

  if (!rows.length) return null;
  const items = virtualizer.getVirtualItems();
  const totalHeight = virtualizer.getTotalSize();

  return (
    <div
      ref={containerRef}
      data-virtual-transcript=""
      data-virtual-count={rows.length}
      data-virtual-mounted={items.length}
      className={className}
      style={{ position: "relative", height: totalHeight }}
    >
      {items.map((item: VirtualItem) => {
        const row = rows[item.index];
        if (!row) return null;
        return (
          <div
            key={row.key}
            ref={(el) => observeElement(item.index, el)}
            data-virtual-row=""
            data-virtual-index={item.index}
            data-virtual-key={row.key}
            data-line={row.lineId}
            data-segment-identity={row.segment?.identity}
            style={{ position: "absolute", top: 0, left: 0, right: 0, transform: `translateY(${item.start - scrollMargin}px)` }}
          >
            {row.node}
          </div>
        );
      })}
    </div>
  );
}
