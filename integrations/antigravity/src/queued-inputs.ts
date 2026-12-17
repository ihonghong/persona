import { createQueueJournal, type Input, type QueueState, type Receipt } from "../../runtime-sdk/lib/queue-journal.js";
import { createHash } from "node:crypto";
import { lstatSync, statSync } from "node:fs";
import { isAbsolute, join } from "node:path";
import { isImageReference, localMediaPath, readMediaImageResult, type MediaReference } from "./media.js";
import { cleanUserText, readTranscriptAsync } from "./map.js";
import { atOrAfter, comparableInput, comparablePromptText } from "./prompt-session.js";
import { sessionFile, type SessionIdentity } from "./session-state.js";
import { explicitInput, type TurnStep } from "./turn-lifecycle.js";

interface Dispatch {
  ordinal: number;
  after: number;
  at: number;
}

interface Echo {
  ordinal: number;
  digest: string;
  digests?: string[];
  textDigest?: string;
  mediaDigests?: string[];
  paired?: boolean;
}

interface CompanionCheck {
  path: string;
  sig: string;
  lstat?: boolean;
  seqs?: number[];
  forReceipt?: boolean;
}

interface CheckedEntry {
  steps: WeakRef<readonly NativeStep[]>;
  companions?: CompanionCheck[];
  retryAt?: number;
}

interface MediaDep {
  path: string;
  sig: string;
  seqs?: number[];
}

interface WatchedDeps {
  companions: CompanionCheck[];
  media: MediaDep[];
  retryAt?: number;
  receiptRetryAt?: number;
}

interface TransientRetryEntry {
  attempts: number;
  nextAt: number;
}

export interface TrackedFilesStatus {
  staleMedia: boolean;
  needsReconcile: boolean;
  changedSeqs: number[];
}

type VerifiedMediaRef =
  | { kind: "file"; uri: string; path: string; sig: string; mime: string }
  | { kind: "inline"; mime: string; data: string };

interface VerifiedMediaEntry {
  brain: string;
  digests: string[] | null;
  refs: VerifiedMediaRef[];
}

interface VerifyStepMediaResult {
  entry: VerifiedMediaEntry;
  raced: boolean;
  transient: boolean;
}

type ResolvedStepMedia =
  | { kind: "ok"; entry: VerifiedMediaEntry; digests: string[] }
  | { kind: "invalid"; entry: VerifiedMediaEntry; missing: boolean }
  | { kind: "raced"; refs: VerifiedMediaRef[] }
  | { kind: "transient"; refs: VerifiedMediaRef[]; retryAt?: number; exhausted: boolean };

type MediaCheckResult =
  | { kind: "match"; entry?: VerifiedMediaEntry }
  | { kind: "mismatch"; refs: VerifiedMediaRef[] }
  | { kind: "invalid"; refs: VerifiedMediaRef[]; missing: boolean }
  | { kind: "raced"; refs: VerifiedMediaRef[] }
  | { kind: "transient"; refs: VerifiedMediaRef[]; retryAt?: number; exhausted: boolean };

export interface QueuedInputsOptions {
  onMediaChanged?: (rawId: string, changedSeqs?: readonly number[]) => void;
}

type QueuedInput = Input<Dispatch>;
type State = QueueState<Dispatch, Echo>;

const ECHO_DIGEST_RE = /^[0-9a-f]{64}$/;
const MAX_EXTRA_DIGESTS = 2;
const MAX_MEDIA_DIGESTS = 16;
const MAX_VERIFIED_MEDIA_CACHE = 256;
const TRANSIENT_RETRY_DELAYS_MS = [0, 50, 150, 400, 1000] as const;
const MAX_TRANSIENT_MEDIA_RETRIES = TRANSIENT_RETRY_DELAYS_MS.length;
const FUSED_LABEL_MARKER = "Content of persona-context://";
const TRUNCATION_RE = /(\n?)<truncated (\d+) bytes>(\n?)/g;

function digest(value: string) {
  return createHash("sha256").update(value).digest("hex");
}

function imageDigest(mime: string, data: string): string {
  return digest(`${mime}\0${data}`);
}

type NativeStep = TurnStep & { client_msg_id?: string; native_step_index?: number; media?: unknown[] };

function mediaImages(step: NativeStep): MediaReference[] {
  return Array.isArray(step.media) ? step.media.filter(isImageReference) : [];
}

function inputMediaDigests(images: readonly { mime: string; data: string }[], stepImageCount: number): string[] | undefined {
  if (images.length > MAX_MEDIA_DIGESTS) return undefined;
  if (!images.length) return stepImageCount > 0 ? [] : undefined;
  return images.map(img => imageDigest(img.mime, img.data));
}

function companionSig(filePath: string): string {
  try {
    const s = statSync(filePath, { bigint: true });
    return `${s.mtimeNs}:${s.ctimeNs}:${s.size}:${s.ino}`;
  } catch (err) {
    const code = (err as NodeJS.ErrnoException)?.code;
    if (code === "ENOENT" || code === "ENOTDIR") return "missing";
    return `err:${code ?? "unknown"}`;
  }
}

function mediaFileSig(filePath: string): string {
  try {
    const s = lstatSync(filePath, { bigint: true });
    return `${s.mtimeNs}:${s.ctimeNs}:${s.size}:${s.ino}:${s.dev}:${s.mode}`;
  } catch (err) {
    const code = (err as NodeJS.ErrnoException)?.code;
    if (code === "ENOENT" || code === "ENOTDIR") return "missing";
    return `err:${code ?? "unknown"}`;
  }
}

function snapshotMediaRefs(step: NativeStep, brain: string): VerifiedMediaRef[] {
  return mediaImages(step).map(ref => {
    if (ref.uri) {
      const local = localMediaPath(ref.uri);
      const resolved = local ? (isAbsolute(local) ? local : join(brain, local)) : "";
      return {
        kind: "file",
        uri: ref.uri,
        path: resolved,
        sig: resolved ? mediaFileSig(resolved) : "invalid",
        mime: ref.mime_type,
      };
    }
    return { kind: "inline", mime: ref.mime_type, data: ref.data ?? "" };
  });
}

function mediaRefsKey(brain: string, refs: readonly VerifiedMediaRef[]): string {
  let out = brain;
  for (const ref of refs) {
    if (ref.kind === "file") out += `\0f\0${ref.mime}\0${ref.uri}\0${ref.path}\0${ref.sig}`;
    else out += `\0i\0${ref.mime}\0${digest(ref.data)}`;
  }
  return out;
}

function isMediaCacheFresh(entry: VerifiedMediaEntry | undefined, step: NativeStep, brain: string): boolean {
  if (!entry || entry.brain !== brain) return false;
  const imgs = mediaImages(step);
  if (imgs.length !== entry.refs.length) return false;
  for (let i = 0; i < imgs.length; i++) {
    const ref = imgs[i];
    const prev = entry.refs[i];
    if (!ref || !prev || ref.mime_type !== prev.mime) return false;
    if (prev.kind === "file") {
      if (ref.uri !== prev.uri) return false;
      if (prev.path && mediaFileSig(prev.path) !== prev.sig) return false;
    } else {
      if (ref.uri || (ref.data ?? "") !== prev.data) return false;
    }
  }
  return true;
}

function refsUnchanged(refs: readonly VerifiedMediaRef[]): boolean {
  return refs.every(r => r.kind !== "file" || !r.path || mediaFileSig(r.path) === r.sig);
}

function stepNativeSeq(step: NativeStep): number | undefined {
  const idx = step.native_step_index ?? step.step_index;
  return Number.isSafeInteger(idx) ? (idx as number) + 1 : undefined;
}

function needsLegacyMediaBackfill(receipt: Receipt<Echo>, step: NativeStep): boolean {
  const imgs = mediaImages(step);
  return !receipt.echo?.textDigest && receipt.echo?.mediaDigests === undefined &&
    imgs.length > 0 && imgs.length <= MAX_MEDIA_DIGESTS;
}

function mediaDigestsEqual(actual: string[] | null, expected: readonly string[]): boolean {
  return !!actual && actual.length === expected.length && actual.every((d, i) => d === expected[i]);
}

function mergeSeqList(target: number[] | undefined, seqs: readonly number[] | undefined): number[] | undefined {
  if (!seqs?.length) return target;
  const out = target ? target.slice() : [];
  for (const seq of seqs) {
    if (Number.isSafeInteger(seq) && seq > 0 && !out.includes(seq)) out.push(seq);
  }
  return out.length ? out : undefined;
}

function addCompanionCheck(target: CompanionCheck[], item: CompanionCheck): boolean {
  const existing = target.find(c => c.path === item.path && !!c.lstat === !!item.lstat);
  if (existing) {
    const conflict = existing.sig !== item.sig;
    const seqs = mergeSeqList(existing.seqs, item.seqs);
    if (seqs) existing.seqs = seqs;
    if (item.forReceipt) existing.forReceipt = true;
    return conflict;
  }
  target.push({
    path: item.path,
    sig: item.sig,
    ...(item.lstat ? { lstat: true } : {}),
    ...(item.seqs?.length ? { seqs: item.seqs.slice() } : {}),
    ...(item.forReceipt ? { forReceipt: true } : {}),
  });
  return false;
}

function addMediaDep(target: MediaDep[], path: string, sig: string, seq?: number): boolean {
  const existing = target.find(m => m.path === path);
  const incoming = seq !== undefined ? [seq] : undefined;
  if (existing) {
    const conflict = existing.sig !== sig;
    const seqs = mergeSeqList(existing.seqs, incoming);
    if (seqs) existing.seqs = seqs;
    return conflict;
  }
  const seqs = mergeSeqList(undefined, incoming);
  target.push({ path, sig, ...(seqs ? { seqs } : {}) });
  return false;
}

function collectRefsMediaDeps(
  refs: readonly VerifiedMediaRef[],
  mediaTarget: MediaDep[],
  companionTarget?: CompanionCheck[],
  seq?: number,
  forReceipt?: boolean,
): boolean {
  const seqs = seq !== undefined ? [seq] : undefined;
  let conflict = false;
  for (const ref of refs) {
    if (ref.kind === "file" && ref.path) {
      if (addMediaDep(mediaTarget, ref.path, ref.sig, seq)) conflict = true;
      if (companionTarget && addCompanionCheck(companionTarget, {
        path: ref.path,
        sig: ref.sig,
        lstat: true,
        ...(seqs ? { seqs } : {}),
        ...(forReceipt ? { forReceipt: true } : {}),
      })) {
        conflict = true;
      }
    }
  }
  return conflict;
}

async function verifyStepMedia(
  step: NativeStep,
  brain: string,
  preRefs?: VerifiedMediaRef[],
): Promise<VerifyStepMediaResult> {
  const imgs = mediaImages(step);
  const refs = preRefs ?? snapshotMediaRefs(step, brain);
  if (!imgs.length) return { entry: { brain, digests: [], refs }, raced: false, transient: false };
  if (imgs.length !== refs.length) return { entry: { brain, digests: null, refs }, raced: true, transient: false };
  const digests: string[] = [];
  for (let i = 0; i < imgs.length; i++) {
    const ref = imgs[i];
    const snap = refs[i];
    if (!ref || !snap) return { entry: { brain, digests: null, refs }, raced: false, transient: false };
    const res = await readMediaImageResult(ref, brain);
    if (res.kind !== "ok") {
      const raced = !refsUnchanged(refs);
      return { entry: { brain, digests: null, refs }, raced, transient: !raced && res.kind === "transient" };
    }
    // Detect any file swap/truncation across the entire step while any image read was in flight.
    if (!refsUnchanged(refs)) {
      return { entry: { brain, digests: null, refs }, raced: true, transient: false };
    }
    digests.push(imageDigest(res.image.mime, res.image.data));
  }
  return { entry: { brain, digests, refs }, raced: false, transient: false };
}

function echoDigest(index: number | undefined, text: string, createdAt?: string) {
  // A rewind can replace a prompt with identical text at the same ordinal and step.
  return digest(JSON.stringify([index, comparableInput(text), createdAt]));
}

function hasEchoDigest(echo: Echo | undefined, target: string): boolean {
  return !!echo && (echo.digest === target || !!echo.digests?.includes(target));
}

function updateEcho(
  echo: Echo,
  extras: readonly string[],
  opts?: { textDigest?: string; mediaDigests?: string[]; paired?: boolean },
): Echo | undefined {
  const nextDigests = echo.digests ? echo.digests.slice() : [];
  for (const d of extras) {
    if (d !== echo.digest && !nextDigests.includes(d) && nextDigests.length < MAX_EXTRA_DIGESTS) nextDigests.push(d);
  }
  const nextTextDigest = echo.textDigest ?? opts?.textDigest;
  const nextMediaDigests = echo.mediaDigests !== undefined ? echo.mediaDigests : opts?.mediaDigests;
  const nextPaired = echo.paired || !!opts?.paired;
  const changed =
    nextDigests.length !== (echo.digests?.length ?? 0) ||
    nextTextDigest !== echo.textDigest ||
    nextMediaDigests !== echo.mediaDigests ||
    nextPaired !== !!echo.paired;
  if (!changed) return undefined;
  const next: Echo = { ordinal: echo.ordinal, digest: echo.digest };
  if (nextDigests.length) next.digests = nextDigests;
  if (nextTextDigest) next.textDigest = nextTextDigest;
  if (nextMediaDigests !== undefined) next.mediaDigests = nextMediaDigests.slice();
  if (nextPaired) next.paired = true;
  return next;
}

function queuedText(text: unknown) {
  return comparablePromptText(text);
}

function hasTruncatedField(step: NativeStep): boolean {
  return !!step.truncated_fields?.includes("content");
}

function countTruncationMarkers(content: unknown): number {
  if (typeof content !== "string") return 0;
  TRUNCATION_RE.lastIndex = 0;
  let count = 0;
  while (TRUNCATION_RE.exec(content)) count++;
  return count;
}

function isTruncatedStep(step: NativeStep): boolean {
  return hasTruncatedField(step) || countTruncationMarkers(step.content) > 0;
}

function matchesCursor(input: QueuedInput, step: NativeStep): boolean {
  // agy normally omits the client ID. A previous identical prompt, a synthetic echo or a
  // photo placeholder cannot establish delivery. Only use the native export at the captured cursor.
  const d = input.dispatch!;
  if (step.client_msg_id && step.client_msg_id !== input.clientMsgId) return false;
  if (step.status !== "DONE" || !Number.isSafeInteger(step.step_index) ||
      !(step.step_index! > d.after) || !atOrAfter(Date.parse(step.created_at!), d.at)) return false;
  const text = queuedText(input.text);
  return (!!text || !!input.images.length) && queuedText(step.content) === text &&
    (step.media == null ? !input.images.length : Array.isArray(step.media) && step.media.length === input.images.length);
}

// Mirror server/internal/node/agyfulltext.go: verify both retained ends and the exact omitted
// UTF-8 byte count before trusting a full-transcript record as the counterpart of a compact step.
function matchingTruncatedContent(preview: string, full: string): boolean {
  if (preview === full) return true;
  const fullBytes = Buffer.byteLength(full, "utf8");
  TRUNCATION_RE.lastIndex = 0;
  for (let m: RegExpExecArray | null; (m = TRUNCATION_RE.exec(preview)); ) {
    const omitted = Number(m[2]);
    if (!Number.isSafeInteger(omitted) || omitted <= 0) continue;
    const lead = m[1] ?? "";
    const trail = m[3] ?? "";
    const matchStart = m.index;
    const matchEnd = matchStart + m[0].length;
    const markerStart = matchStart + lead.length;
    const markerEnd = matchEnd - trail.length;
    const p1 = preview.slice(0, markerStart);
    const s1 = preview.slice(markerEnd);
    if (full.startsWith(p1) && full.endsWith(s1) &&
        fullBytes - Buffer.byteLength(p1, "utf8") - Buffer.byteLength(s1, "utf8") === omitted) {
      return true;
    }
    if (lead && (trail || matchEnd === preview.length)) {
      const p2 = preview.slice(0, matchStart);
      const s2 = preview.slice(matchEnd);
      if (full.startsWith(p2) && full.endsWith(s2) &&
          fullBytes - Buffer.byteLength(p2, "utf8") - Buffer.byteLength(s2, "utf8") === omitted) {
        return true;
      }
    }
  }
  return false;
}

function compatibleFullRecord(
  compactStep: NativeStep,
  fullCandidate: NativeStep,
  expectedClientMsgId?: string,
): boolean {
  if (typeof compactStep.content !== "string" || typeof fullCandidate.content !== "string") return false;
  if (fullCandidate.truncated_fields?.includes("content")) return false;
  if (fullCandidate.step_index !== compactStep.step_index) return false;
  if (!compactStep.created_at || fullCandidate.created_at !== compactStep.created_at) return false;
  if (fullCandidate.type !== "USER_INPUT" || (compactStep.type && fullCandidate.type !== compactStep.type)) return false;
  if (!explicitInput(fullCandidate)) return false;
  const fullStatus = fullCandidate.status?.replace(/^CORTEX_STEP_STATUS_/, "");
  if (fullStatus === "CANCELLED" || fullStatus === "CANCELED") return false;
  if (compactStep.status && fullCandidate.status !== compactStep.status) return false;
  if (compactStep.source && fullCandidate.source && fullCandidate.source !== compactStep.source) return false;
  if (compactStep.client_msg_id && compactStep.client_msg_id !== expectedClientMsgId) return false;
  if (fullCandidate.client_msg_id && fullCandidate.client_msg_id !== expectedClientMsgId) return false;
  const compactImgs = mediaImages(compactStep);
  const fullImgs = mediaImages(fullCandidate);
  if (compactImgs.length !== fullImgs.length) return false;
  for (let i = 0; i < compactImgs.length; i++) {
    const a = compactImgs[i];
    const b = fullImgs[i];
    if (!a || !b || a.mime_type !== b.mime_type) return false;
  }
  return matchingTruncatedContent(compactStep.content, fullCandidate.content);
}

function legacyDigestIfMatched(
  stepIdx: number | undefined,
  content: unknown,
  cleanText: string,
  createdAt: string | undefined,
  echo: Echo,
): boolean {
  // Only pre-fix receipts (which predate textDigest) may migrate via legacyCompat.
  if (echo.textDigest) return false;
  if (typeof content !== "string") return false;
  if (
    !content.includes("-context") &&
    !/view-errors/i.test(content) &&
    !content.includes(FUSED_LABEL_MARKER) &&
    !content.includes("<truncated ")
  ) {
    return false;
  }
  const legacyText = cleanUserText(content, { legacyCompat: true });
  return legacyText !== cleanText && echoDigest(stepIdx, legacyText, createdAt) === echo.digest;
}

export function createQueuedInputs(agyDir: string, identity: SessionIdentity, options?: QueuedInputsOptions) {
  const owner = digest(JSON.stringify([identity.runtime, identity.launcher, identity.prefix]));
  const file = sessionFile(agyDir, `.persona-queue-${owner.slice(0, 16)}.json`);
  const journal = createQueueJournal<Dispatch, Echo>({
    owner,
    read: file.read,
    write: (id, json) => file.write(id, json, true),
    validMarker: d => Number.isSafeInteger(d?.ordinal) && d.ordinal > 0 &&
      Number.isSafeInteger(d.after) && Number.isSafeInteger(d.at) && d.at > 0,
    validEcho: echo => Number.isSafeInteger(echo?.ordinal) && echo.ordinal > 0 &&
      typeof echo.digest === "string" && ECHO_DIGEST_RE.test(echo.digest) &&
      (echo.digests === undefined || Array.isArray(echo.digests) && echo.digests.length <= MAX_EXTRA_DIGESTS &&
        echo.digests.every(d => typeof d === "string" && ECHO_DIGEST_RE.test(d))) &&
      (echo.textDigest === undefined || typeof echo.textDigest === "string" && ECHO_DIGEST_RE.test(echo.textDigest)) &&
      (echo.mediaDigests === undefined || Array.isArray(echo.mediaDigests) && echo.mediaDigests.length <= MAX_MEDIA_DIGESTS &&
        echo.mediaDigests.every(d => typeof d === "string" && ECHO_DIGEST_RE.test(d))) &&
      (echo.paired === undefined || typeof echo.paired === "boolean"),
  });
  const checked = new WeakMap<State, CheckedEntry>();
  const ordinalIndex = new WeakMap<State, Map<number, Receipt<Echo>>>();
  const verifiedMedia = new WeakMap<NativeStep, VerifiedMediaEntry>();
  const verifiedMediaByKey = new Map<string, string[] | null>();
  const transientMediaRetries = new Map<string, TransientRetryEntry>();
  const watchedDeps = new Map<string, WatchedDeps>();

  function getTransientRetryState(
    refs: readonly VerifiedMediaRef[],
    brain: string,
  ): { exhausted: boolean; nextAt: number } | undefined {
    if (!refs.length) return undefined;
    const entry = transientMediaRetries.get(mediaRefsKey(brain, refs));
    if (!entry) return undefined;
    return {
      exhausted: entry.attempts > MAX_TRANSIENT_MEDIA_RETRIES,
      nextAt: entry.nextAt,
    };
  }

  function recordTransientMediaFailure(refs: readonly VerifiedMediaRef[], brain: string): number | undefined {
    if (!refs.length) return undefined;
    const key = mediaRefsKey(brain, refs);
    const prev = transientMediaRetries.get(key);
    const attempts = (prev?.attempts ?? 0) + 1;
    const retryDelay = attempts <= MAX_TRANSIENT_MEDIA_RETRIES
      ? TRANSIENT_RETRY_DELAYS_MS[attempts - 1]!
      : Infinity;
    const nextAt = Number.isFinite(retryDelay) ? Date.now() + retryDelay : Infinity;
    transientMediaRetries.delete(key);
    transientMediaRetries.set(key, { attempts, nextAt });
    while (transientMediaRetries.size > MAX_VERIFIED_MEDIA_CACHE) {
      const oldest = transientMediaRetries.keys().next().value;
      if (oldest === undefined) break;
      transientMediaRetries.delete(oldest);
    }
    return Number.isFinite(nextAt) ? nextAt : undefined;
  }

  function clearTransientMediaFailure(refs: readonly VerifiedMediaRef[], brain: string) {
    if (!refs.length) return;
    transientMediaRetries.delete(mediaRefsKey(brain, refs));
  }

  function recordVerifiedMedia(step: NativeStep, entry: VerifiedMediaEntry, raced: boolean) {
    if (raced) {
      verifiedMedia.delete(step);
      return;
    }
    verifiedMedia.set(step, entry);
    if (!entry.refs.length) return;
    const key = mediaRefsKey(entry.brain, entry.refs);
    verifiedMediaByKey.delete(key);
    verifiedMediaByKey.set(key, entry.digests);
    while (verifiedMediaByKey.size > MAX_VERIFIED_MEDIA_CACHE) {
      const oldest = verifiedMediaByKey.keys().next().value;
      if (oldest === undefined) break;
      verifiedMediaByKey.delete(oldest);
    }
  }

  function lookupVerifiedMedia(step: NativeStep, brain: string): VerifiedMediaEntry | undefined {
    const cached = verifiedMedia.get(step);
    if (isMediaCacheFresh(cached, step, brain)) return cached;
    const refs = snapshotMediaRefs(step, brain);
    if (!refs.length) return undefined;
    const key = mediaRefsKey(brain, refs);
    if (!verifiedMediaByKey.has(key)) return undefined;
    const digests = verifiedMediaByKey.get(key) ?? null;
    verifiedMediaByKey.delete(key);
    verifiedMediaByKey.set(key, digests);
    const entry: VerifiedMediaEntry = { brain, digests, refs };
    verifiedMedia.set(step, entry);
    return entry;
  }

  async function resolveStepMedia(step: NativeStep, brain: string): Promise<ResolvedStepMedia> {
    const imgs = mediaImages(step);
    if (!imgs.length) {
      return { kind: "ok", entry: { brain, digests: [], refs: [] }, digests: [] };
    }
    const cached = lookupVerifiedMedia(step, brain);
    if (cached) {
      if (cached.digests) {
        return { kind: "ok", entry: cached, digests: cached.digests };
      }
      return {
        kind: "invalid",
        entry: cached,
        missing: cached.refs.some(r => r.kind === "file" && r.sig === "missing"),
      };
    }
    const refs = snapshotMediaRefs(step, brain);
    const retry = getTransientRetryState(refs, brain);
    if (retry && (retry.exhausted || Date.now() < retry.nextAt)) {
      return {
        kind: "transient",
        refs,
        ...(retry.exhausted ? {} : { retryAt: retry.nextAt }),
        exhausted: retry.exhausted,
      };
    }
    const verified = await verifyStepMedia(step, brain, refs);
    if (verified.raced) {
      verifiedMedia.delete(step);
      return { kind: "raced", refs };
    }
    if (verified.transient) {
      verifiedMedia.delete(step);
      const retryAt = recordTransientMediaFailure(refs, brain);
      const st = getTransientRetryState(refs, brain);
      return {
        kind: "transient",
        refs,
        ...(retryAt !== undefined ? { retryAt } : {}),
        exhausted: !!st?.exhausted,
      };
    }
    clearTransientMediaFailure(refs, brain);
    recordVerifiedMedia(step, verified.entry, false);
    if (!verified.entry.digests) {
      return {
        kind: "invalid",
        entry: verified.entry,
        missing: refs.some(r => r.kind === "file" && r.sig === "missing"),
      };
    }
    return { kind: "ok", entry: verified.entry, digests: verified.entry.digests };
  }

  async function matchesImages(input: QueuedInput, step: NativeStep, brain: string): Promise<MediaCheckResult> {
    const imgs = mediaImages(step);
    if (imgs.length !== input.images.length) return { kind: "mismatch", refs: [] };
    for (let i = 0; i < input.images.length; i++) {
      const img = input.images[i];
      const ref = imgs[i];
      if (!img || !ref || ref.mime_type !== img.mime) return { kind: "mismatch", refs: [] };
    }
    if (!input.images.length) return { kind: "match" };
    const res = await resolveStepMedia(step, brain);
    if (res.kind === "raced" || res.kind === "transient") return res;
    if (res.kind === "invalid") return { kind: "invalid", refs: res.entry.refs, missing: res.missing };
    if (!refsUnchanged(res.entry.refs)) return { kind: "raced", refs: res.entry.refs };
    const expected = input.images.map(img => imageDigest(img.mime, img.data));
    if (!mediaDigestsEqual(res.digests, expected)) {
      return { kind: "mismatch", refs: res.entry.refs };
    }
    return { kind: "match", entry: res.entry };
  }

  async function matchingMediaBytes(stepA: NativeStep, stepB: NativeStep, brain: string): Promise<MediaCheckResult> {
    const aImgs = mediaImages(stepA);
    const bImgs = mediaImages(stepB);
    if (!aImgs.length && !bImgs.length) return { kind: "match" };
    if (aImgs.length !== bImgs.length) return { kind: "mismatch", refs: [] };
    for (let i = 0; i < aImgs.length; i++) {
      const a = aImgs[i];
      const b = bImgs[i];
      if (!a || !b || a.mime_type !== b.mime_type) return { kind: "mismatch", refs: [] };
    }
    const resA = await resolveStepMedia(stepA, brain);
    if (resA.kind === "raced" || resA.kind === "transient") return resA;
    if (resA.kind === "invalid") return { kind: "invalid", refs: resA.entry.refs, missing: resA.missing };
    const resB = await resolveStepMedia(stepB, brain);
    if (resB.kind === "raced") return { kind: "raced", refs: [...resA.entry.refs, ...resB.refs] };
    if (!refsUnchanged(resA.entry.refs)) return { kind: "raced", refs: resA.entry.refs };
    if (resB.kind === "transient") {
      return {
        kind: "transient",
        refs: [...resA.entry.refs, ...resB.refs],
        ...(resB.retryAt !== undefined ? { retryAt: resB.retryAt } : {}),
        exhausted: resB.exhausted,
      };
    }
    if (resB.kind === "invalid") {
      return { kind: "invalid", refs: [...resA.entry.refs, ...resB.entry.refs], missing: resB.missing };
    }
    if (!refsUnchanged(resA.entry.refs) || !refsUnchanged(resB.entry.refs)) {
      return { kind: "raced", refs: [...resA.entry.refs, ...resB.entry.refs] };
    }
    if (!mediaDigestsEqual(resA.digests, resB.digests)) {
      return { kind: "mismatch", refs: [...resA.entry.refs, ...resB.entry.refs] };
    }
    return { kind: "match", entry: resB.entry };
  }

  async function mediaAuthorizedForReceipt(
    receipt: Receipt<Echo>,
    fullStep: NativeStep,
    brain: string,
    compactStep?: NativeStep,
  ): Promise<MediaCheckResult> {
    const expectedMedia = receipt.echo?.mediaDigests;
    const fullImgs = mediaImages(fullStep);
    if (expectedMedia !== undefined) {
      if (fullImgs.length !== expectedMedia.length) return { kind: "mismatch", refs: [] };
      if (!expectedMedia.length) return { kind: "match" };
      const res = await resolveStepMedia(fullStep, brain);
      if (res.kind === "raced" || res.kind === "transient") return res;
      if (res.kind === "invalid") return { kind: "invalid", refs: res.entry.refs, missing: res.missing };
      if (!refsUnchanged(res.entry.refs)) return { kind: "raced", refs: res.entry.refs };
      if (!mediaDigestsEqual(res.digests, expectedMedia)) {
        return { kind: "mismatch", refs: res.entry.refs };
      }
      return { kind: "match", entry: res.entry };
    }
    if (fullImgs.length > 0) {
      if (!compactStep) return { kind: "mismatch", refs: [] };
      return matchingMediaBytes(compactStep, fullStep, brain);
    }
    return { kind: "match" };
  }

  // Authorize attaching a full-transcript digest to an existing receipt only when the full record
  // proves identity via matching explicit client_msg_id or matching normalized prompt textDigest,
  // AND passes media digest/byte verification.
  async function fullAuthorizedForReceipt(
    receipt: Receipt<Echo>,
    fullStep: NativeStep,
    brain: string,
    compactStep?: NativeStep,
  ): Promise<MediaCheckResult> {
    const textOk = fullStep.client_msg_id
      ? fullStep.client_msg_id === receipt.clientMsgId
      : !!receipt.echo?.textDigest && digest(queuedText(fullStep.content)) === receipt.echo.textDigest;
    if (!textOk) return { kind: "mismatch", refs: [] };
    return mediaAuthorizedForReceipt(receipt, fullStep, brain, compactStep);
  }

  function updateWatchedDeps(
    rawId: string,
    media: MediaDep[],
    companions: CompanionCheck[],
    retryAt?: number,
    receiptRetryAt?: number,
  ) {
    if (!media.length && !companions.length && retryAt === undefined) {
      watchedDeps.delete(rawId);
      return;
    }
    watchedDeps.set(rawId, {
      media: media.map(m => ({ path: m.path, sig: m.sig, ...(m.seqs?.length ? { seqs: m.seqs.slice() } : {}) })),
      companions: companions.map(c => ({
        path: c.path,
        sig: c.sig,
        ...(c.lstat ? { lstat: true } : {}),
        ...(c.seqs?.length ? { seqs: c.seqs.slice() } : {}),
        ...(c.forReceipt ? { forReceipt: true } : {}),
      })),
      ...(retryAt !== undefined ? { retryAt } : {}),
      ...(receiptRetryAt !== undefined ? { receiptRetryAt } : {}),
    });
  }

  function checkTrackedFiles(rawId: string): TrackedFilesStatus {
    const deps = watchedDeps.get(rawId);
    if (!deps) return { staleMedia: false, needsReconcile: false, changedSeqs: [] };
    let staleMedia = false;
    let needs = false;
    const changed = new Set<number>();
    for (const m of deps.media) {
      const cur = mediaFileSig(m.path);
      if (cur !== m.sig) {
        m.sig = cur;
        staleMedia = true;
        needs = true;
        if (m.seqs) for (const seq of m.seqs) changed.add(seq);
      }
    }
    for (const c of deps.companions) {
      const cur = (c.lstat ? mediaFileSig : companionSig)(c.path);
      if (cur !== c.sig) {
        c.sig = cur;
        needs = true;
      }
    }
    const now = Date.now();
    if (deps.retryAt !== undefined && now >= deps.retryAt) {
      deps.retryAt = undefined;
      if (deps.receiptRetryAt !== undefined && now >= deps.receiptRetryAt) {
        deps.receiptRetryAt = undefined;
      }
      needs = true;
    }
    if (staleMedia || needs) {
      const state = journal.state(rawId);
      if (state) checked.delete(state);
    }
    return { staleMedia, needsReconcile: needs, changedSeqs: [...changed].sort((a, b) => a - b) };
  }

  function isCheckedFresh(state: State, steps: readonly NativeStep[]): boolean {
    const entry = checked.get(state);
    if (!entry || entry.steps.deref() !== steps) return false;
    if (entry.retryAt !== undefined && Date.now() >= entry.retryAt) return false;
    if (!entry.companions?.length) return true;
    return entry.companions.every(c => (c.lstat ? mediaFileSig : companionSig)(c.path) === c.sig);
  }

  function receiptsByOrdinal(state: State) {
    let byOrdinal = ordinalIndex.get(state);
    if (!byOrdinal) {
      byOrdinal = new Map();
      for (const r of state.receipts) if (r.echo) byOrdinal.set(r.echo.ordinal, r);
      ordinalIndex.set(state, byOrdinal);
    }
    return byOrdinal;
  }

  function needsReconcile(rawId: string, steps: readonly NativeStep[]) {
    const state = journal.state(rawId);
    if (!state) {
      watchedDeps.delete(rawId);
      return false;
    }
    if (isCheckedFresh(state, steps)) return false;
    if (state.inputs.some(input => input.dispatch)) return true;
    const byOrdinal = receiptsByOrdinal(state);
    if (!byOrdinal.size) {
      watchedDeps.delete(rawId);
      return false;
    }
    const brain = join(agyDir, "brain", rawId);
    const activeMediaDeps: MediaDep[] = [];
    const mediaCompanions: CompanionCheck[] = [];
    let minRetryAt: number | undefined;
    const noteRetryAt = (at: number) => {
      minRetryAt = minRetryAt === undefined ? at : Math.min(minRetryAt, at);
    };
    let ordinal = 0;
    for (const step of steps) {
      if (!explicitInput(step)) continue;
      ordinal++;
      const receipt = byOrdinal.get(ordinal);
      if (!receipt?.echo) continue;
      if (step.client_msg_id && step.client_msg_id !== receipt.clientMsgId) continue;
      const stepIdx = step.native_step_index ?? step.step_index;
      const seq = stepNativeSeq(step);
      const rawDigest = echoDigest(stepIdx, cleanUserText(step.content), step.created_at);
      if (!hasEchoDigest(receipt.echo, rawDigest)) {
        if ((receipt.echo.digests?.length ?? 0) < MAX_EXTRA_DIGESTS) return true;
        continue;
      }
      const expectedMedia = receipt.echo.mediaDigests;
      if (expectedMedia?.length && mediaImages(step).length === expectedMedia.length) {
        const prev = verifiedMedia.get(step);
        const entry = lookupVerifiedMedia(step, brain);
        if (!entry) {
          if (prev && mediaDigestsEqual(prev.digests, expectedMedia)) {
            verifiedMedia.delete(step);
            options?.onMediaChanged?.(rawId, seq !== undefined ? [seq] : undefined);
          }
          const refs = snapshotMediaRefs(step, brain);
          const retry = getTransientRetryState(refs, brain);
          if (retry && (retry.exhausted || Date.now() < retry.nextAt)) {
            if (!retry.exhausted) noteRetryAt(retry.nextAt);
            if (collectRefsMediaDeps(refs, activeMediaDeps, mediaCompanions, seq, true)) return true;
          } else {
            return true;
          }
        } else {
          if (collectRefsMediaDeps(entry.refs, activeMediaDeps, mediaCompanions, seq, true)) return true;
        }
      } else if (needsLegacyMediaBackfill(receipt, step)) {
        const entry = lookupVerifiedMedia(step, brain);
        if (!entry) {
          const refs = snapshotMediaRefs(step, brain);
          const retry = getTransientRetryState(refs, brain);
          if (retry && (retry.exhausted || Date.now() < retry.nextAt)) {
            if (!retry.exhausted) noteRetryAt(retry.nextAt);
            if (collectRefsMediaDeps(refs, activeMediaDeps, mediaCompanions, seq, true)) return true;
          } else {
            return true;
          }
        } else if (entry.digests) {
          return true;
        } else {
          if (collectRefsMediaDeps(entry.refs, activeMediaDeps, mediaCompanions, seq, true)) return true;
        }
      }
      if (!receipt.echo.paired && isTruncatedStep(step) && (receipt.echo.digests?.length ?? 0) < MAX_EXTRA_DIGESTS) {
        return true;
      }
    }
    updateWatchedDeps(rawId, activeMediaDeps, [], minRetryAt, minRetryAt);
    checked.set(state, {
      steps: new WeakRef(steps),
      ...(mediaCompanions.length ? { companions: mediaCompanions } : {}),
      ...(minRetryAt !== undefined ? { retryAt: minRetryAt } : {}),
    });
    return false;
  }

  async function reconcile(rawId: string, steps: readonly NativeStep[], stopped: () => boolean, readCtrl?: unknown) {
    const state = journal.state(rawId);
    if (!state || isCheckedFresh(state, steps)) return;
    const byId = new Map<string, QueuedInput>(), byOrdinal = new Map<number, QueuedInput | null>();
    for (const input of state.inputs) {
      if (!input.dispatch) continue;
      if (input.clientMsgId) byId.set(input.clientMsgId, input);
      const { ordinal } = input.dispatch;
      byOrdinal.set(ordinal, byOrdinal.has(ordinal) ? null : input);
    }
    const receiptsByOrd = receiptsByOrdinal(state);
    if (!byOrdinal.size && !receiptsByOrd.size) {
      watchedDeps.delete(rawId);
      return;
    }

    const brain = join(agyDir, "brain", rawId);
    const logsDir = join(brain, ".system_generated", "logs");
    const fullPath = join(logsDir, "transcript_full.jsonl");
    const compactPath = join(logsDir, "transcript.jsonl");
    let fullCache: readonly NativeStep[] | null | undefined;
    let compactCache: readonly NativeStep[] | null | undefined;
    let fullSig: string | undefined;
    let compactSig: string | undefined;
    let ordinal = 0, racedMedia = false, stepRaced = false, pendingFull = false, pendingFullReceipt = false;
    let pendingCompact = false, pendingCompactReceipt = false, mediaChanged = false;
    let minRetryAt: number | undefined;
    let minReceiptRetryAt: number | undefined;
    const activeMediaDeps: MediaDep[] = [];
    const mediaCompanions: CompanionCheck[] = [];
    const pendingMediaCompanions: CompanionCheck[] = [];
    const changedSeqs = new Set<number>();
    const observedPathSigs = new Map<string, { sig: string; forReceipt: boolean }>();

    const noteRetryAt = (at: number | undefined, forReceipt = false) => {
      if (at === undefined) return;
      minRetryAt = minRetryAt === undefined ? at : Math.min(minRetryAt, at);
      if (forReceipt) {
        minReceiptRetryAt = minReceiptRetryAt === undefined ? at : Math.min(minReceiptRetryAt, at);
      }
    };
    const observePathSig = (path: string, sig: string, lstat?: boolean, forReceipt?: boolean) => {
      const key = `${lstat ? "l" : "s"}:${path}`;
      const prev = observedPathSigs.get(key);
      if (!prev) {
        observedPathSigs.set(key, { sig, forReceipt: !!forReceipt });
        return;
      }
      if (forReceipt) prev.forReceipt = true;
      if (prev.sig !== sig) {
        racedMedia = true;
        noteRetryAt(Date.now(), prev.forReceipt);
      }
    };
    const recordCompanion = (target: CompanionCheck[], item: CompanionCheck) => {
      observePathSig(item.path, item.sig, item.lstat, item.forReceipt);
      if (addCompanionCheck(target, item)) {
        racedMedia = true;
        noteRetryAt(Date.now(), !!item.forReceipt);
      }
    };
    const recordRefsCompanions = (
      refs: readonly VerifiedMediaRef[],
      target: CompanionCheck[],
      seq?: number,
      forReceipt?: boolean,
    ) => {
      const seqs = seq !== undefined ? [seq] : undefined;
      for (const ref of refs) {
        if (ref.kind === "file" && ref.path) {
          recordCompanion(target, {
            path: ref.path,
            sig: ref.sig,
            lstat: true,
            ...(seqs ? { seqs } : {}),
            ...(forReceipt ? { forReceipt: true } : {}),
          });
        }
      }
    };
    const recordRefsMediaDeps = (
      refs: readonly VerifiedMediaRef[],
      companionTarget?: CompanionCheck[],
      seq?: number,
      forReceipt = true,
    ) => {
      const seqs = seq !== undefined ? [seq] : undefined;
      for (const ref of refs) {
        if (ref.kind === "file" && ref.path) {
          observePathSig(ref.path, ref.sig, true, forReceipt);
          if (addMediaDep(activeMediaDeps, ref.path, ref.sig, seq)) {
            racedMedia = true;
            noteRetryAt(Date.now(), forReceipt);
          }
          if (companionTarget) {
            recordCompanion(companionTarget, {
              path: ref.path,
              sig: ref.sig,
              lstat: true,
              ...(seqs ? { seqs } : {}),
              ...(forReceipt ? { forReceipt: true } : {}),
            });
          }
        }
      }
    };
    const recordMediaFailure = (
      res: Exclude<MediaCheckResult, { kind: "match" }>,
      seq: number | undefined,
      forReceipt = false,
    ) => {
      if (res.kind === "raced") {
        stepRaced = true;
        racedMedia = true;
        noteRetryAt(Date.now(), forReceipt);
        recordRefsCompanions(res.refs, pendingMediaCompanions, seq, forReceipt);
        return;
      }
      if (res.kind === "transient") {
        noteRetryAt(res.retryAt, forReceipt);
        recordRefsCompanions(res.refs, pendingMediaCompanions, seq, forReceipt);
        return;
      }
      recordRefsCompanions(res.refs, pendingMediaCompanions, seq, forReceipt);
    };
    const recordConfirmedStepMedia = async (
      targetStep: NativeStep,
      seq: number | undefined,
      verifiedEntry?: VerifiedMediaEntry,
    ) => {
      if (verifiedEntry && refsUnchanged(verifiedEntry.refs)) {
        recordRefsMediaDeps(verifiedEntry.refs, mediaCompanions, seq, true);
        return;
      }
      const res = await resolveStepMedia(targetStep, brain);
      if (res.kind === "raced") {
        stepRaced = true;
        racedMedia = true;
        noteRetryAt(Date.now(), true);
        recordRefsMediaDeps(res.refs, mediaCompanions, seq, true);
      } else if (res.kind === "transient") {
        noteRetryAt(res.retryAt, true);
        recordRefsMediaDeps(res.refs, mediaCompanions, seq, true);
      } else if (res.kind === "invalid") {
        recordRefsMediaDeps(res.entry.refs, mediaCompanions, seq, true);
      } else {
        recordRefsMediaDeps(res.entry.refs, mediaCompanions, seq, true);
      }
    };

    type LegacyBackfillResult =
      | { kind: "ok"; textDigest: string; mediaDigests?: string[] }
      | { kind: "defer" }
      | { kind: "skip_text_digest" };

    async function resolveLegacyBackfill(
      receipt: Receipt<Echo>,
      sourceStep: NativeStep,
      seq: number | undefined,
    ): Promise<LegacyBackfillResult> {
      if (receipt.echo?.textDigest) {
        return { kind: "ok", textDigest: receipt.echo.textDigest };
      }
      const textDigest = digest(queuedText(sourceStep.content));
      if (receipt.echo?.mediaDigests !== undefined) {
        return { kind: "ok", textDigest };
      }
      const imgs = mediaImages(sourceStep);
      if (!imgs.length) {
        return { kind: "ok", textDigest };
      }
      if (imgs.length > MAX_MEDIA_DIGESTS) {
        // Never mark a legacy receipt carrying > MAX_MEDIA_DIGESTS images as text-only.
        return { kind: "skip_text_digest" };
      }
      const res = await resolveStepMedia(sourceStep, brain);
      if (res.kind === "raced") {
        stepRaced = true;
        racedMedia = true;
        noteRetryAt(Date.now(), true);
        recordRefsMediaDeps(res.refs, pendingMediaCompanions, seq, true);
        return { kind: "defer" };
      }
      if (res.kind === "transient") {
        noteRetryAt(res.retryAt, true);
        recordRefsMediaDeps(res.refs, pendingMediaCompanions, seq, true);
        return { kind: "defer" };
      }
      if (res.kind === "invalid") {
        recordRefsMediaDeps(res.entry.refs, pendingMediaCompanions, seq, true);
        if (res.missing) return { kind: "defer" };
        // Permanently unreadable media on a legacy receipt: do not backfill textDigest without mediaDigests.
        return { kind: "skip_text_digest" };
      }
      if (!refsUnchanged(res.entry.refs)) {
        stepRaced = true;
        racedMedia = true;
        noteRetryAt(Date.now(), true);
        recordRefsMediaDeps(res.entry.refs, pendingMediaCompanions, seq, true);
        return { kind: "defer" };
      }
      recordRefsMediaDeps(res.entry.refs, mediaCompanions, seq, true);
      return { kind: "ok", textDigest, mediaDigests: res.digests };
    }

    async function resolveLegacyMediaOnlyBackfill(
      sourceStep: NativeStep,
      seq: number | undefined,
    ): Promise<string[] | undefined> {
      const imgs = mediaImages(sourceStep);
      if (!imgs.length || imgs.length > MAX_MEDIA_DIGESTS) return undefined;
      const res = await resolveStepMedia(sourceStep, brain);
      if (res.kind === "raced") {
        stepRaced = true;
        racedMedia = true;
        noteRetryAt(Date.now(), true);
        recordRefsMediaDeps(res.refs, pendingMediaCompanions, seq, true);
        return undefined;
      }
      if (res.kind === "transient") {
        noteRetryAt(res.retryAt, true);
        recordRefsMediaDeps(res.refs, pendingMediaCompanions, seq, true);
        return undefined;
      }
      if (res.kind === "invalid") {
        recordRefsMediaDeps(res.entry.refs, pendingMediaCompanions, seq, true);
        return undefined;
      }
      if (!refsUnchanged(res.entry.refs)) {
        stepRaced = true;
        racedMedia = true;
        noteRetryAt(Date.now(), true);
        recordRefsMediaDeps(res.entry.refs, pendingMediaCompanions, seq, true);
        return undefined;
      }
      recordRefsMediaDeps(res.entry.refs, mediaCompanions, seq, true);
      return res.digests;
    }

    async function loadFullSteps() {
      if (fullCache === undefined) {
        fullSig = companionSig(fullPath);
        const res = await readTranscriptAsync(brain, true, readCtrl ? { priority: "low", _parentCtrl: readCtrl } : { priority: "low" });
        fullCache = res.compact ? null : (res.steps as readonly NativeStep[]);
      }
      return fullCache;
    }
    async function loadCompactSteps() {
      if (compactCache === undefined) {
        compactSig = companionSig(compactPath);
        const res = await readTranscriptAsync(brain, false, readCtrl ? { priority: "low", _parentCtrl: readCtrl } : { priority: "low" });
        compactCache = res.steps.length ? (res.steps as readonly NativeStep[]) : null;
      }
      return compactCache;
    }
    async function findValidatedFull(
      compactStep: NativeStep,
      expectedClientMsgId: string | undefined,
      seq: number | undefined,
      forReceipt = false,
    ): Promise<{ step: NativeStep; full: NativeStep } | undefined> {
      const fullSteps = await loadFullSteps();
      if (!fullSteps) return undefined;
      for (const candidate of fullSteps) {
        if (!compatibleFullRecord(compactStep, candidate, expectedClientMsgId)) continue;
        const mediaOk = await matchingMediaBytes(compactStep, candidate, brain);
        if (mediaOk.kind === "raced" || mediaOk.kind === "transient") {
          recordMediaFailure(mediaOk, seq, forReceipt);
          return undefined;
        }
        if (mediaOk.kind !== "match") {
          recordMediaFailure(mediaOk, seq, forReceipt);
          continue;
        }
        const merged: NativeStep = {
          ...compactStep,
          content: candidate.content,
          media: candidate.media,
          ...(candidate.client_msg_id ? { client_msg_id: candidate.client_msg_id } : {}),
        };
        return { step: merged, full: candidate };
      }
      return undefined;
    }
    async function findValidatedCompact(
      fullStep: NativeStep,
      expectedClientMsgId: string | undefined,
      seq: number | undefined,
      forReceipt = false,
    ): Promise<NativeStep | undefined> {
      const compactSteps = await loadCompactSteps();
      if (!compactSteps) return undefined;
      for (const candidate of compactSteps) {
        if (!isTruncatedStep(candidate) || !compatibleFullRecord(candidate, fullStep, expectedClientMsgId)) continue;
        const mediaOk = await matchingMediaBytes(candidate, fullStep, brain);
        if (mediaOk.kind === "raced" || mediaOk.kind === "transient") {
          recordMediaFailure(mediaOk, seq, forReceipt);
          return undefined;
        }
        if (mediaOk.kind !== "match") {
          recordMediaFailure(mediaOk, seq, forReceipt);
          continue;
        }
        return candidate;
      }
      return undefined;
    }

    const confirmed = new Map<QueuedInput, Echo>();
    const amended = new Map<string, Echo>();
    for (const step of steps) {
      if (!explicitInput(step)) continue;
      ordinal++;
      stepRaced = false;
      const stepIdx = step.native_step_index ?? step.step_index;
      const seq = stepNativeSeq(step);
      const truncatedField = hasTruncatedField(step);
      const markerCount = countTruncationMarkers(step.content);
      const truncated = truncatedField || markerCount > 0;

      const input = step.client_msg_id ? byId.get(step.client_msg_id) : byOrdinal.get(ordinal);
      if (input && !confirmed.has(input)) {
        const textDigest = input.images.length <= MAX_MEDIA_DIGESTS ? digest(queuedText(input.text)) : undefined;
        const mDigests = inputMediaDigests(input.images, mediaImages(step).length);
        if (truncated) {
          const foundFull = await findValidatedFull(step, input.clientMsgId, seq, !!step.client_msg_id);
          if (!step.client_msg_id) {
            if (foundFull) {
              if (!matchesCursor(input, foundFull.step)) {
                pendingFull = true;
                continue;
              }
              let verifiedCompactEntry: VerifiedMediaEntry | undefined;
              if (input.images.length) {
                const fullMatch = await matchesImages(input, foundFull.full, brain);
                if (fullMatch.kind !== "match") {
                  recordMediaFailure(fullMatch, seq);
                  if (fullMatch.kind === "mismatch" || fullMatch.kind === "invalid") pendingFull = true;
                  continue;
                }
                const compactRes = await resolveStepMedia(step, brain);
                if (compactRes.kind === "raced" || compactRes.kind === "transient") {
                  recordMediaFailure(compactRes, seq);
                  continue;
                }
                if (compactRes.kind === "invalid") {
                  recordMediaFailure({ kind: "invalid", refs: compactRes.entry.refs, missing: compactRes.missing }, seq);
                  pendingFull = true;
                  continue;
                }
                if (!refsUnchanged(compactRes.entry.refs) || (fullMatch.entry && !refsUnchanged(fullMatch.entry.refs))) {
                  recordMediaFailure({
                    kind: "raced",
                    refs: [...compactRes.entry.refs, ...(fullMatch.entry?.refs ?? [])],
                  }, seq);
                  continue;
                }
                const expected = input.images.map(img => imageDigest(img.mime, img.data));
                if (!mediaDigestsEqual(compactRes.digests, expected)) {
                  recordMediaFailure({ kind: "mismatch", refs: compactRes.entry.refs }, seq);
                  pendingFull = true;
                  continue;
                }
                verifiedCompactEntry = compactRes.entry;
              }
              const rawDigest = echoDigest(stepIdx, cleanUserText(step.content), step.created_at);
              const fullDigest = echoDigest(stepIdx, cleanUserText(foundFull.full.content), step.created_at);
              const echo: Echo = { ordinal, digest: rawDigest, ...(textDigest ? { textDigest } : {}), paired: true };
              if (fullDigest !== rawDigest) echo.digests = [fullDigest];
              if (mDigests !== undefined) echo.mediaDigests = mDigests;
              if (mDigests?.length && verifiedCompactEntry) {
                recordRefsMediaDeps(verifiedCompactEntry.refs, mediaCompanions, seq, true);
              }
              confirmed.set(input, echo);
              if (seq !== undefined) changedSeqs.add(seq);
              continue;
            }
            pendingFull = true;
            // Never fall back to a genuinely truncated compact preview when full is missing or conflicting.
            if (stepRaced || truncatedField) continue;
            const fullSteps = await loadFullSteps();
            if (fullSteps?.some(c => c.step_index === step.step_index && c.created_at === step.created_at)) continue;
            // Allow confirming without full ONLY when every <truncated N bytes> marker survives full
            // normalization (not hidden inside compaction-recovery or <attached_images>) AND appears
            // verbatim in the queued input text itself.
            if (countTruncationMarkers(queuedText(step.content)) !== markerCount ||
                countTruncationMarkers(comparableInput(input.text)) !== markerCount) continue;
            if (!matchesCursor(input, step)) continue;
            let verifiedEntry: VerifiedMediaEntry | undefined;
            if (input.images.length) {
              const match = await matchesImages(input, step, brain);
              if (match.kind !== "match") {
                recordMediaFailure(match, seq);
                continue;
              }
              if (match.entry && !refsUnchanged(match.entry.refs)) {
                recordMediaFailure({ kind: "raced", refs: match.entry.refs }, seq);
                continue;
              }
              verifiedEntry = match.entry;
            }
            const rawDigest = echoDigest(stepIdx, cleanUserText(step.content), step.created_at);
            const echo: Echo = { ordinal, digest: rawDigest, ...(textDigest ? { textDigest } : {}) };
            if (mDigests !== undefined) echo.mediaDigests = mDigests;
            if (mDigests?.length && verifiedEntry) {
              recordRefsMediaDeps(verifiedEntry.refs, mediaCompanions, seq, true);
            }
            confirmed.set(input, echo);
            if (seq !== undefined) changedSeqs.add(seq);
          } else {
            // Explicit client_msg_id confirms the compact step itself, but attaching a second full-text
            // digest still requires verifying the full content and media match the expected prompt.
            const rawDigest = echoDigest(stepIdx, cleanUserText(step.content), step.created_at);
            let fullAuthorized = false;
            if (foundFull && matchesCursor(input, foundFull.step)) {
              if (!input.images.length) {
                fullAuthorized = true;
              } else {
                const match = await matchesImages(input, foundFull.full, brain);
                if (match.kind === "match" && (!match.entry || refsUnchanged(match.entry.refs))) {
                  fullAuthorized = true;
                } else {
                  const fail = match.kind === "match"
                    ? { kind: "raced" as const, refs: match.entry!.refs }
                    : match;
                  recordMediaFailure(fail, seq, true);
                  if (fail.kind === "mismatch" || fail.kind === "invalid") {
                    pendingFull = true;
                    pendingFullReceipt = true;
                  }
                }
              }
            } else {
              pendingFull = true;
              pendingFullReceipt = true;
            }
            const echo: Echo = { ordinal, digest: rawDigest, ...(textDigest ? { textDigest } : {}) };
            if (mDigests !== undefined) echo.mediaDigests = mDigests;
            if (fullAuthorized && foundFull) {
              const fullDigest = echoDigest(stepIdx, cleanUserText(foundFull.full.content), step.created_at);
              if (fullDigest !== rawDigest) echo.digests = [fullDigest];
              echo.paired = true;
            }
            if (mDigests?.length) {
              await recordConfirmedStepMedia(step, seq);
            }
            confirmed.set(input, echo);
            if (seq !== undefined) changedSeqs.add(seq);
          }
        } else {
          let imagesMatched = true;
          let verifiedEntry: VerifiedMediaEntry | undefined;
          if (!step.client_msg_id) {
            if (!matchesCursor(input, step)) continue;
            if (input.images.length) {
              const match = await matchesImages(input, step, brain);
              if (match.kind !== "match") {
                recordMediaFailure(match, seq);
                continue;
              }
              verifiedEntry = match.entry;
            }
          } else if (input.images.length) {
            const match = await matchesImages(input, step, brain);
            if (match.kind !== "match") {
              recordMediaFailure(match, seq, true);
              imagesMatched = false;
            } else {
              verifiedEntry = match.entry;
            }
          }
          const rawDigest = echoDigest(stepIdx, cleanUserText(step.content), step.created_at);
          const echo: Echo = { ordinal, digest: rawDigest, ...(textDigest ? { textDigest } : {}) };
          if (mDigests !== undefined) echo.mediaDigests = mDigests;
          if (imagesMatched) {
            const compactRec = await findValidatedCompact(step, input.clientMsgId, seq, true);
            if (compactRec) {
              const compactDigest = echoDigest(stepIdx, cleanUserText(compactRec.content), compactRec.created_at);
              if (compactDigest !== rawDigest) echo.digests = [compactDigest];
              echo.paired = true;
            }
          }
          if (!step.client_msg_id && verifiedEntry && !refsUnchanged(verifiedEntry.refs)) {
            recordMediaFailure({ kind: "raced", refs: verifiedEntry.refs }, seq);
            continue;
          }
          if (mDigests?.length) {
            if (!step.client_msg_id && verifiedEntry) {
              recordRefsMediaDeps(verifiedEntry.refs, mediaCompanions, seq, true);
            } else {
              await recordConfirmedStepMedia(step, seq, verifiedEntry);
            }
          }
          confirmed.set(input, echo);
          if (seq !== undefined) changedSeqs.add(seq);
        }
        continue;
      }

      const receipt = receiptsByOrd.get(ordinal);
      if (!receipt?.echo) continue;
      if (step.client_msg_id && step.client_msg_id !== receipt.clientMsgId) continue;
      const cleanText = cleanUserText(step.content);
      const rawDigest = echoDigest(stepIdx, cleanText, step.created_at);
      const matchesRaw = hasEchoDigest(receipt.echo, rawDigest);
      const expectedMedia = receipt.echo.mediaDigests;
      if (matchesRaw && expectedMedia?.length && mediaImages(step).length === expectedMedia.length) {
        const prev = verifiedMedia.get(step);
        const prevMatched = !!prev && mediaDigestsEqual(prev.digests, expectedMedia);
        const existing = lookupVerifiedMedia(step, brain);
        if (existing) {
          recordRefsMediaDeps(existing.refs, mediaCompanions, seq, true);
        } else {
          const res = await resolveStepMedia(step, brain);
          if (res.kind === "raced") {
            stepRaced = true;
            racedMedia = true;
            noteRetryAt(Date.now(), true);
            recordRefsMediaDeps(res.refs, mediaCompanions, seq, true);
            if (prevMatched) {
              mediaChanged = true;
              if (seq !== undefined) changedSeqs.add(seq);
            }
          } else if (res.kind === "transient") {
            noteRetryAt(res.retryAt, true);
            recordRefsMediaDeps(res.refs, mediaCompanions, seq, true);
            if (prevMatched) {
              mediaChanged = true;
              if (seq !== undefined) changedSeqs.add(seq);
            }
          } else if (res.kind === "invalid") {
            recordRefsMediaDeps(res.entry.refs, mediaCompanions, seq, true);
            if (prevMatched) {
              mediaChanged = true;
              if (seq !== undefined) changedSeqs.add(seq);
            }
          } else {
            recordRefsMediaDeps(res.entry.refs, mediaCompanions, seq, true);
            const nextMatched = mediaDigestsEqual(res.digests, expectedMedia);
            if (prevMatched !== nextMatched) {
              mediaChanged = true;
              if (seq !== undefined) changedSeqs.add(seq);
            }
          }
        }
      }
      const legacyMediaBackfill = matchesRaw && needsLegacyMediaBackfill(receipt, step);
      if (matchesRaw && receipt.echo.paired && !legacyMediaBackfill) continue;
      if (!matchesRaw && (receipt.echo.digests?.length ?? 0) >= MAX_EXTRA_DIGESTS) continue;

      const extras: string[] = [];
      let backfilledTextDigest: string | undefined;
      let backfilledMediaDigests: string[] | undefined;
      let markPaired = false;

      if (truncated) {
        if (matchesRaw) {
          let legacyBackfillAttempted = false;
          const foundFull = await findValidatedFull(step, receipt.clientMsgId, seq, true);
          if (foundFull) {
            const fullClean = cleanUserText(foundFull.full.content);
            const fullCleanDigest = echoDigest(stepIdx, fullClean, step.created_at);
            if (hasEchoDigest(receipt.echo, fullCleanDigest)) {
              const mediaOk = await mediaAuthorizedForReceipt(receipt, foundFull.full, brain, step);
              if (mediaOk.kind !== "match") {
                recordMediaFailure(mediaOk, seq, true);
                if (mediaOk.kind === "mismatch" || mediaOk.kind === "invalid") {
                  pendingFull = true;
                  pendingFullReceipt = true;
                }
              } else {
                legacyBackfillAttempted = true;
                const backfill = await resolveLegacyBackfill(receipt, foundFull.full, seq);
                if (backfill.kind !== "defer") {
                  if (backfill.kind === "ok") {
                    backfilledTextDigest = backfill.textDigest;
                    if (backfill.mediaDigests !== undefined) backfilledMediaDigests = backfill.mediaDigests;
                  }
                  markPaired = true;
                }
              }
            } else {
              const auth = await fullAuthorizedForReceipt(receipt, foundFull.full, brain, step);
              if (auth.kind !== "match") {
                recordMediaFailure(auth, seq, true);
                if (auth.kind === "mismatch" || auth.kind === "invalid") {
                  pendingFull = true;
                  pendingFullReceipt = true;
                }
              } else {
                legacyBackfillAttempted = true;
                const backfill = await resolveLegacyBackfill(receipt, foundFull.full, seq);
                if (backfill.kind !== "defer") {
                  extras.push(fullCleanDigest);
                  if (backfill.kind === "ok") {
                    backfilledTextDigest = backfill.textDigest;
                    if (backfill.mediaDigests !== undefined) backfilledMediaDigests = backfill.mediaDigests;
                  }
                  markPaired = true;
                }
              }
            }
          } else if (!receipt.echo.paired) {
            pendingFull = true;
            pendingFullReceipt = true;
          }
          if (legacyMediaBackfill && !legacyBackfillAttempted && !stepRaced && backfilledMediaDigests === undefined) {
            // Backfill mediaDigests from compact step without hashing truncated text into textDigest.
            const mediaOnly = await resolveLegacyMediaOnlyBackfill(step, seq);
            if (mediaOnly !== undefined) backfilledMediaDigests = mediaOnly;
          }
        } else {
          const legacyMatched = legacyDigestIfMatched(stepIdx, step.content, cleanText, step.created_at, receipt.echo);
          if (legacyMatched) extras.push(rawDigest);
          let legacyBackfillAttempted = false;
          const foundFull = await findValidatedFull(step, receipt.clientMsgId, seq, true);
          if (foundFull) {
            const fullClean = cleanUserText(foundFull.full.content);
            const fullCleanDigest = echoDigest(stepIdx, fullClean, step.created_at);
            if (hasEchoDigest(receipt.echo, fullCleanDigest)) {
              const mediaOk = await mediaAuthorizedForReceipt(receipt, foundFull.full, brain, step);
              if (mediaOk.kind !== "match") {
                recordMediaFailure(mediaOk, seq, true);
                if (mediaOk.kind === "mismatch" || mediaOk.kind === "invalid") {
                  pendingFull = true;
                  pendingFullReceipt = true;
                }
              } else {
                legacyBackfillAttempted = true;
                const backfill = await resolveLegacyBackfill(receipt, foundFull.full, seq);
                if (backfill.kind !== "defer") {
                  extras.push(rawDigest);
                  if (backfill.kind === "ok") {
                    backfilledTextDigest = backfill.textDigest;
                    if (backfill.mediaDigests !== undefined) backfilledMediaDigests = backfill.mediaDigests;
                  }
                  markPaired = true;
                }
              }
            } else if (legacyDigestIfMatched(stepIdx, foundFull.full.content, fullClean, step.created_at, receipt.echo)) {
              const mediaOk = await mediaAuthorizedForReceipt(receipt, foundFull.full, brain, step);
              if (mediaOk.kind !== "match") {
                recordMediaFailure(mediaOk, seq, true);
                if (mediaOk.kind === "mismatch" || mediaOk.kind === "invalid") {
                  pendingFull = true;
                  pendingFullReceipt = true;
                }
              } else {
                legacyBackfillAttempted = true;
                const backfill = await resolveLegacyBackfill(receipt, foundFull.full, seq);
                if (backfill.kind !== "defer") {
                  extras.push(rawDigest, fullCleanDigest);
                  if (backfill.kind === "ok") {
                    backfilledTextDigest = backfill.textDigest;
                    if (backfill.mediaDigests !== undefined) backfilledMediaDigests = backfill.mediaDigests;
                  }
                  markPaired = true;
                }
              }
            } else if (legacyMatched) {
              const auth = await fullAuthorizedForReceipt(receipt, foundFull.full, brain, step);
              if (auth.kind !== "match") {
                recordMediaFailure(auth, seq, true);
                if (auth.kind === "mismatch" || auth.kind === "invalid") {
                  pendingFull = true;
                  pendingFullReceipt = true;
                }
              } else {
                legacyBackfillAttempted = true;
                const backfill = await resolveLegacyBackfill(receipt, foundFull.full, seq);
                if (backfill.kind !== "defer") {
                  extras.push(fullCleanDigest);
                  if (backfill.kind === "ok") {
                    backfilledTextDigest = backfill.textDigest;
                    if (backfill.mediaDigests !== undefined) backfilledMediaDigests = backfill.mediaDigests;
                  }
                  markPaired = true;
                }
              }
            } else {
              pendingFull = true;
              pendingFullReceipt = true;
            }
          } else {
            pendingFull = true;
            pendingFullReceipt = true;
          }
          if (legacyMatched && needsLegacyMediaBackfill(receipt, step) &&
              !legacyBackfillAttempted && !stepRaced && backfilledMediaDigests === undefined) {
            const mediaOnly = await resolveLegacyMediaOnlyBackfill(step, seq);
            if (mediaOnly !== undefined) backfilledMediaDigests = mediaOnly;
          }
        }
      } else if (legacyMediaBackfill) {
        const backfill = await resolveLegacyBackfill(receipt, step, seq);
        if (backfill.kind === "ok") {
          backfilledTextDigest = backfill.textDigest;
          if (backfill.mediaDigests !== undefined) backfilledMediaDigests = backfill.mediaDigests;
        }
      } else if (!matchesRaw) {
        if (legacyDigestIfMatched(stepIdx, step.content, cleanText, step.created_at, receipt.echo)) {
          const backfill = await resolveLegacyBackfill(receipt, step, seq);
          if (backfill.kind !== "defer") {
            extras.push(rawDigest);
            if (backfill.kind === "ok") {
              backfilledTextDigest = backfill.textDigest;
              if (backfill.mediaDigests !== undefined) backfilledMediaDigests = backfill.mediaDigests;
            }
            const compactRec = await findValidatedCompact(step, receipt.clientMsgId, seq, true);
            if (compactRec) {
              const mediaOk = await mediaAuthorizedForReceipt(receipt, step, brain, compactRec);
              if (mediaOk.kind !== "match") {
                recordMediaFailure(mediaOk, seq, true);
              } else {
                extras.push(echoDigest(stepIdx, cleanUserText(compactRec.content), compactRec.created_at));
                markPaired = true;
              }
            }
          }
        } else {
          const compactRec = await findValidatedCompact(step, receipt.clientMsgId, seq, true);
          if (compactRec) {
            const compactClean = cleanUserText(compactRec.content);
            const compactCleanDigest = echoDigest(stepIdx, compactClean, compactRec.created_at);
            const matchesCompact = hasEchoDigest(receipt.echo, compactCleanDigest);
            const legacyCompact = !matchesCompact &&
              legacyDigestIfMatched(stepIdx, compactRec.content, compactClean, compactRec.created_at, receipt.echo);
            if (matchesCompact || legacyCompact) {
              const auth = await fullAuthorizedForReceipt(receipt, step, brain, compactRec);
              if (auth.kind !== "match") {
                if (legacyCompact && auth.kind === "mismatch") extras.push(compactCleanDigest);
                recordMediaFailure(auth, seq, true);
                if (auth.kind === "mismatch" || auth.kind === "invalid") {
                  pendingCompact = true;
                  pendingCompactReceipt = true;
                }
              } else {
                const backfill = await resolveLegacyBackfill(receipt, step, seq);
                if (backfill.kind !== "defer") {
                  if (legacyCompact) extras.push(compactCleanDigest);
                  extras.push(rawDigest);
                  if (backfill.kind === "ok") {
                    backfilledTextDigest = backfill.textDigest;
                    if (backfill.mediaDigests !== undefined) backfilledMediaDigests = backfill.mediaDigests;
                  }
                  markPaired = true;
                }
              }
            } else {
              pendingCompact = true;
              pendingCompactReceipt = true;
            }
          } else {
            pendingCompact = true;
            pendingCompactReceipt = true;
          }
        }
      }

      const nextEcho = updateEcho(receipt.echo, extras, {
        textDigest: backfilledTextDigest,
        mediaDigests: backfilledMediaDigests,
        paired: markPaired,
      });
      if (nextEcho) {
        let nextBound = hasEchoDigest(nextEcho, rawDigest);
        if (nextBound && nextEcho.mediaDigests?.length && mediaImages(step).length === nextEcho.mediaDigests.length) {
          const existing = lookupVerifiedMedia(step, brain);
          if (existing) {
            recordRefsMediaDeps(existing.refs, mediaCompanions, seq, true);
            nextBound = mediaDigestsEqual(existing.digests, nextEcho.mediaDigests);
          } else {
            const res = await resolveStepMedia(step, brain);
            if (res.kind === "raced") {
              stepRaced = true;
              racedMedia = true;
              noteRetryAt(Date.now(), true);
              recordRefsMediaDeps(res.refs, mediaCompanions, seq, true);
              nextBound = false;
            } else if (res.kind === "transient") {
              noteRetryAt(res.retryAt, true);
              recordRefsMediaDeps(res.refs, mediaCompanions, seq, true);
              nextBound = false;
            } else if (res.kind === "invalid") {
              recordRefsMediaDeps(res.entry.refs, mediaCompanions, seq, true);
              nextBound = false;
            } else {
              recordRefsMediaDeps(res.entry.refs, mediaCompanions, seq, true);
              nextBound = mediaDigestsEqual(res.digests, nextEcho.mediaDigests);
            }
          }
        }
        amended.set(receipt.clientMsgId, nextEcho);
        if ((!matchesRaw && nextBound) || (matchesRaw && !nextBound)) {
          if (seq !== undefined) changedSeqs.add(seq);
        }
      }
    }

    // A queue edit, another export or shutdown can race the asynchronous file read.
    if (stopped() || journal.state(rawId) !== state) return;
    const watchedCompanions: CompanionCheck[] = [];
    if (pendingFull) {
      recordCompanion(watchedCompanions, {
        path: fullPath,
        sig: fullSig ?? companionSig(fullPath),
        ...(pendingFullReceipt ? { forReceipt: true } : {}),
      });
    }
    if (pendingCompact) {
      recordCompanion(watchedCompanions, {
        path: compactPath,
        sig: compactSig ?? companionSig(compactPath),
        ...(pendingCompactReceipt ? { forReceipt: true } : {}),
      });
    }
    for (const c of pendingMediaCompanions) recordCompanion(watchedCompanions, c);
    if (!confirmed.size && !amended.size) {
      updateWatchedDeps(rawId, activeMediaDeps, watchedCompanions, minRetryAt, minReceiptRetryAt);
      if (!racedMedia) {
        const companions: CompanionCheck[] = watchedCompanions.map(c => ({
          ...c,
          ...(c.seqs ? { seqs: c.seqs.slice() } : {}),
        }));
        for (const mc of mediaCompanions) recordCompanion(companions, mc);
        if (!racedMedia) {
          checked.set(state, {
            steps: new WeakRef(steps),
            ...(companions.length ? { companions } : {}),
            ...(minRetryAt !== undefined ? { retryAt: minRetryAt } : {}),
          });
        }
      }
      if (mediaChanged) {
        options?.onMediaChanged?.(rawId, changedSeqs.size ? [...changedSeqs].sort((a, b) => a - b) : undefined);
      }
      return;
    }
    let result: QueuedInput[] | undefined;
    if (amended.size) result = journal.amend(rawId, amended);
    if (confirmed.size) result = journal.confirm(rawId, confirmed);
    updateWatchedDeps(rawId, activeMediaDeps, watchedCompanions, minRetryAt, minReceiptRetryAt);
    if (mediaChanged || changedSeqs.size) {
      options?.onMediaChanged?.(rawId, changedSeqs.size ? [...changedSeqs].sort((a, b) => a - b) : undefined);
    }
    return result;
  }

  return {
    ...journal,
    clear(rawId: string) {
      const prev = journal.state(rawId);
      journal.clear(rawId);
      if (prev) checked.delete(prev);
      const next = journal.state(rawId);
      if (next) checked.delete(next);
      if (!next?.receipts.some(r => r.echo)) {
        watchedDeps.delete(rawId);
        return;
      }
      const deps = watchedDeps.get(rawId);
      if (!deps) return;
      const media = deps.media.map(m => ({ ...m, ...(m.seqs ? { seqs: m.seqs.slice() } : {}) }));
      const companions = deps.companions
        .filter(c => c.forReceipt)
        .map(c => ({ ...c, ...(c.seqs ? { seqs: c.seqs.slice() } : {}) }));
      if (media.length || companions.length) {
        watchedDeps.set(rawId, {
          media,
          companions,
          ...(deps.receiptRetryAt !== undefined ? { retryAt: deps.receiptRetryAt, receiptRetryAt: deps.receiptRetryAt } : {}),
        });
      } else {
        watchedDeps.delete(rawId);
      }
    },
    reconcile,
    needsReconcile,
    checkTrackedFiles,
    dispatch(rawId: string, input: QueuedInput, ordinal: number, after: number) {
      journal.dispatch(rawId, input, { ordinal, after, at: Date.now() });
    },
    contains: (rawId: string, input: QueuedInput) => journal.state(rawId)?.inputs.includes(input),
    hasDispatch: (rawId: string) => journal.state(rawId)?.inputs.some(input => input.dispatch),
    clientMsgId(
      rawId: string,
      index: number,
      text: string,
      ordinal: number,
      createdAt?: string,
      liveId?: string,
      step?: NativeStep,
    ) {
      const state = journal.state(rawId);
      if (!state) return liveId;
      const receipt = receiptsByOrdinal(state).get(ordinal);
      if (liveId && liveId !== receipt?.clientMsgId) return liveId;
      if (!receipt?.echo || !hasEchoDigest(receipt.echo, echoDigest(index, text, createdAt))) return undefined;
      const expectedMedia = receipt.echo.mediaDigests;
      if (expectedMedia?.length) {
        if (!step || mediaImages(step).length !== expectedMedia.length) return undefined;
        const brain = join(agyDir, "brain", rawId);
        const verified = lookupVerifiedMedia(step, brain);
        return verified && mediaDigestsEqual(verified.digests, expectedMedia) ? receipt.clientMsgId : undefined;
      }
      if (receipt.echo.textDigest && step && mediaImages(step).length > 0) return undefined;
      return receipt.clientMsgId;
    },
  };
}

const notices = {
  unavailable: {
    en: "The saved queue is unavailable. Check storage on your computer and try again.",
    zh: "无法访问已保存的队列。请检查电脑的存储空间后重试。",
    ja: "保存したキューを開けません。コンピュータのストレージを確認して再試行してください。",
  },
  review: {
    en: "The conversation settings need to be refreshed. Move the queued messages back to the composer and send them again.",
    zh: "需要刷新对话设置。请将排队的消息取回输入框后重新发送。",
    ja: "会話の設定を更新する必要があります。キューのメッセージを入力欄に戻し、もう一度送信してください。",
  },
};

export function queueNotice(kind: keyof typeof notices, locale = process.env.PERSONA_LANG || Intl.DateTimeFormat().resolvedOptions().locale) {
  const messages: Record<string, string> = notices[kind];
  return messages[locale.slice(0, 2).toLowerCase()] ?? notices[kind].en;
}
