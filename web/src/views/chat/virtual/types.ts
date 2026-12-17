import type { ReactNode } from "react";
import type { Segment } from "../../../lib/turns";

/** A segment row the virtualizer can mount/unmount and cache by identity. */
export interface VirtualRowSegment {
  identity: string;
  seg: Segment;
  live: boolean;
  collaborationRoles?: boolean;
}

/** One top-level transcript row (an exchange, a day divider, a feed notice, …). */
export interface VirtualTranscriptRow {
  /** Stable React/virtualizer key (the original line/row key). */
  key: string;
  node: ReactNode;
  /** Line id (`ChatLineView`'s `[data-line]`), when the row is a line. */
  lineId?: string;
  /** A collapsed group owns each of its chat lines, even before their DOM exists. */
  members?: readonly { id: string; live?: boolean }[];
  /** Optional height estimate. Unmeasured exchanges otherwise use their message content. */
  estimate?: number;
  /** Present for exchange rows (segment virtualization + height cache). */
  segment?: VirtualRowSegment;
  /** Approximate number of heavy DOM nodes the row mounts (diagnostics/tests). */
  kind?: string;
}

/** Imperative bridge from ChatView's navigation/anchor code to the mounted virtual window. */
export interface VirtualTranscriptController {
  indexOfLine(lineId: string): number | undefined;
  /** Content-coordinate top of a row (px from the scroll container's content start), even while unmounted. */
  offsetOfLine(lineId: string): number | undefined;
  /** Pin a line so it never unmounts until unpinned (active jump target, reveal, landing). */
  pinLine(lineId: string): void;
  unpinLine(lineId: string): void;
  /** Pins and asks the scroller to bring an unmounted line into view. Returns whether it was already mounted. */
  revealLine(lineId: string, opts?: { center?: boolean }): boolean;
  isMounted(lineId: string): boolean;
  mountedElement(lineId: string): HTMLElement | undefined;
}
