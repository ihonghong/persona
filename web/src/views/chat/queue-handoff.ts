// Pure state transitions keeping queued local sends visible across dequeue -> transcript echo handoff (#22388).
import type { Session } from "../../lib/types";
import { matchesQueuedEntry, type QueueEntry } from "./queue-entries";

export interface HandoffTrackable extends QueueEntry {
  waits?: boolean;
  posting?: boolean;
  queueing?: boolean;
  queued?: boolean;
  /** Claimed by a server row in Session.queued; kept until dequeued, withdrawn, or echoed so clearing the queue causes no blackout. */
  queueAccepted?: boolean;
  /** Marked while QueuePanel runs an explicit user Delete/Pull-back on this row so an interleaved push cannot flash a bubble. */
  removing?: boolean;
  /** Dequeued from Session.queued before live.items echoed client_msg_id; rendered in shownPending with Processing feedback. */
  handoff?: boolean;
  at: number;
  acceptedAt?: number;
}

export function ownQueuedSlice(session?: Pick<Session, "queued" | "queued_relayed">): string[] {
  const queued = session?.queued;
  if (!queued?.length) return [];
  const count = queued.length;
  const own = count - Math.min(Math.max(session?.queued_relayed ?? 0, 0), count);
  return queued.slice(0, own);
}

/** Matches `queueAccepted` entries against `ownQueued` 1-to-1 (newest entries own the tail after FIFO dequeue). */
function claimedInOwnQueue<T extends Pick<HandoffTrackable, "id" | "raw" | "images" | "queueAccepted" | "removing">>(
  pending: readonly T[],
  ownQueued: readonly string[],
): Set<string> {
  const claimed = new Set<string>();
  if (!ownQueued.length) return claimed;
  const remaining = ownQueued.slice();
  for (let i = pending.length - 1; i >= 0; i--) {
    const p = pending[i];
    if (!p.queueAccepted || p.removing) continue;
    const exact = remaining.findIndex((raw) => raw === p.raw && (raw || p.images?.length));
    const idx = exact !== -1 ? exact : remaining.findIndex((raw) => matchesQueuedEntry(raw, p));
    if (idx !== -1) {
      remaining.splice(idx, 1);
      claimed.add(p.id);
    }
  }
  return claimed;
}

/** Mark entries accepted by QueuePanel into `Session.queued` without discarding local continuity tracking. */
export function acceptQueuedIds<T extends HandoffTrackable>(pending: readonly T[], ids: readonly string[]): T[] {
  if (!ids.length) return pending as T[];
  const set = new Set(ids);
  let changed = false;
  const next = pending.map((p) => {
    if (!set.has(p.id) || (p.queueAccepted && !p.handoff && !p.removing)) return p;
    changed = true;
    return { ...p, queueAccepted: true, handoff: false };
  });
  return changed ? next : (pending as T[]);
}

/** Track in-flight user removal (Delete / Pull-back) so an interleaved queue-clear push does not flash a handoff bubble. */
export function setQueuedRemoving<T extends HandoffTrackable>(pending: readonly T[], id: string, active: boolean): T[] {
  let changed = false;
  const next = pending.map((p) => {
    if (p.id !== id || Boolean(p.removing) === active) return p;
    changed = true;
    return { ...p, removing: active };
  });
  return changed ? next : (pending as T[]);
}

function withdrawnIdSet(ids?: readonly string[]): Set<string> | null {
  if (!ids?.length) return null;
  const set = new Set<string>();
  for (const raw of ids) {
    const norm = raw.trim().toLowerCase();
    if (norm) set.add(norm);
  }
  return set.size ? set : null;
}

/** Permanently drop entries explicitly removed (Delete / Pull-back) or withdrawn from a native queue (#32509). */
export function removeWithdrawnQueuedIds<T extends Pick<HandoffTrackable, "id">>(pending: readonly T[], ids: readonly string[]): T[] {
  const set = withdrawnIdSet(ids);
  if (!set) return pending as T[];
  const next = pending.filter((p) => !set.has(p.id.toLowerCase()));
  return next.length === pending.length ? (pending as T[]) : next;
}

/** Promote `queueAccepted` entries that have left `ownQueued` (and are not mid-removal or withdrawn) to local `handoff` bubbles. */
export function promoteDequeuedToHandoff<T extends HandoffTrackable>(
  pending: readonly T[],
  ownQueued: readonly string[],
  now: number,
  withdrawnIds?: readonly string[],
): { nextPending: T[]; promotedIds: string[] } {
  const withdrawn = withdrawnIdSet(withdrawnIds);
  if (!pending.some((p) => p.queueAccepted && !p.removing && !withdrawn?.has(p.id.toLowerCase()))) {
    return { nextPending: pending as T[], promotedIds: [] };
  }
  const claimed = claimedInOwnQueue(pending, ownQueued);
  const promotedIds: string[] = [];
  let changed = false;
  const nextPending = pending.map((p) => {
    if (!p.queueAccepted || p.removing || withdrawn?.has(p.id.toLowerCase()) || claimed.has(p.id)) return p;
    changed = true;
    promotedIds.push(p.id);
    return {
      ...p,
      queueAccepted: false,
      queueing: false,
      queued: false,
      handoff: true,
      acceptedAt: now,
    };
  });
  return changed ? { nextPending, promotedIds } : { nextPending: pending as T[], promotedIds };
}

/** Pure render-time partition guaranteeing zero blackout frame between `Session.queued` clearing and state promotion. */
export function partitionPendingForRender<T extends HandoffTrackable>(
  pending: readonly T[],
  ownQueued: readonly string[],
  state: string,
  withdrawnIds?: readonly string[],
): {
  optimisticQueue: T[];
  shownPending: T[];
  inQueueIds: Set<string>;
  expiringPending: T[];
} {
  const withdrawn = withdrawnIdSet(withdrawnIds);
  const claimed = claimedInOwnQueue(pending, ownQueued);
  const optimisticQueue: T[] = [];
  const expiringPending: T[] = [];
  const inQueueIds = new Set<string>();
  const working = state === "working";
  for (const p of pending) {
    if (p.removing || withdrawn?.has(p.id.toLowerCase())) {
      inQueueIds.add(p.id);
      continue;
    }
    if (p.queueAccepted) {
      if (claimed.has(p.id)) inQueueIds.add(p.id);
      continue;
    }
    // An HTTP queue receipt keeps the row visible through the normal grace. Only queue ownership
    // confirmed by QueuePanel can keep it past that deadline in a quiet session.
    if (!working && !p.posting && !p.waits) expiringPending.push(p);
    if (p.queueing && !p.waits && (p.posting || working || p.queued)) {
      optimisticQueue.push(p);
      inQueueIds.add(p.id);
    }
  }
  const shownPending = inQueueIds.size ? pending.filter((p) => !inQueueIds.has(p.id)) : [...pending];
  return { optimisticQueue, shownPending, inQueueIds, expiringPending };
}
