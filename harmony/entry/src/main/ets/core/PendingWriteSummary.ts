/**
 * Helpers for releasing unconfirmed `result_unknown` local write blockers (#25822)
 * without altering `MutationStore.restore()` fail-closed restart semantics.
 */

export interface PendingWriteLike {
  readonly id: string;
  readonly state: string;
  readonly requiresReceipt: boolean;
  readonly confirmedPending?: boolean;
}

export function canReleaseUnconfirmedWriteFields(
  state: string,
  requiresReceipt: boolean,
  confirmedPending: boolean = false
): boolean {
  return state === 'unknown' && requiresReceipt === true && confirmedPending !== true;
}

export function canReleaseUnconfirmedReceipt(record: PendingWriteLike | null | undefined): boolean {
  return !!record && canReleaseUnconfirmedWriteFields(record.state, record.requiresReceipt, record.confirmedPending === true);
}

export function canAcknowledgeMissingReceiptFields(
  state: string,
  confirmedPending: boolean = false
): boolean {
  return state === 'unknown' && confirmedPending !== true;
}

export function pickDismissibleUnknownWrite<T extends PendingWriteLike>(records: readonly T[]): T | undefined {
  for (let i = 0; i < records.length; i += 1) {
    const item = records[i];
    if (item.state === 'unknown' && !item.requiresReceipt) {
      return item;
    }
  }
  return undefined;
}
