import { createHash } from "node:crypto";
import { completedReply, modelWork } from "./map.js";

export const BG_WAIT_GRACE_MS = 5_000;
export const TURN_COMPLETION = ".persona-turn-completion";

export interface TurnStep {
  step_index?: number;
  type?: string;
  status?: string;
  source?: string;
  created_at?: string;
  content?: string;
  tool_calls?: readonly unknown[];
  truncated_fields?: readonly string[];
}

interface ExportedTurn {
  history: string;
  branch: string;
  steps: readonly TurnStep[];
}

interface TurnActivity {
  exportedBaseMax?: number;
  lastBgReplyIndex?: number;
  wakeCheckedMax?: number;
  bgSettledIndex?: number;
  foregroundAt: number;
  streamingText: string;
  activeThoughtStep: TurnStep | null;
  pendingThought: string;
  liveSteps: readonly TurnStep[];
  failed?: boolean;
  cancelled?: boolean;
  pendingDetach?: boolean;
  compaction?: unknown;
  latestPromptEndedAt?: number;
}

export function explicitInput(step: TurnStep | null | undefined): boolean {
  return step?.type === "USER_INPUT" && (!step.source || step.source === "USER_EXPLICIT");
}

const inputCounts = new WeakMap<readonly TurnStep[], number>();

function inputCount(steps: readonly TurnStep[]): number {
  let count = inputCounts.get(steps);
  if (count === undefined) inputCounts.set(steps, count = explicitInputs(steps));
  return count;
}

export function explicitInputs(steps: readonly TurnStep[]): number {
  return steps.filter(explicitInput).length;
}

export function captureTurnInputCursor(base: ExportedTurn, pending: readonly TurnStep[], exported: ExportedTurn, max: number) {
  return {
    exportedBaseMax: max,
    exportBranch: exported.branch,
    wakeCheckedMax: max,
    inputCount: explicitInputs(base.steps) + explicitInputs(pending) + 1,
    exportBaseInputs: explicitInputs(exported.steps),
  };
}

export function isRelevantTurnStep(step: TurnStep | undefined): boolean {
  const type = step?.type;
  return type === "USER_INPUT" || type === "PLANNER_RESPONSE" || type === "GENERIC" || type === "ERROR_MESSAGE";
}

export function lastRelevantStep(steps: readonly TurnStep[], after = -Infinity): TurnStep | undefined {
  for (let i = steps.length - 1; i >= 0; i--) {
    const step = steps[i];
    if ((step?.step_index ?? i) <= after) break;
    if (isRelevantTurnStep(step)) return step;
  }
  return undefined;
}

function truncatedReply(step: TurnStep, content: string, displayOnly = false) {
  if (!step.truncated_fields?.includes("content")) return;
  // agy wraps the marker in one newline on each side. Any further newlines belong to the reply.
  const [head = "", , omitted, tail, extra] = content.split(/(\n?)<truncated (\d+) bytes>\1/);
  if (tail === undefined || extra !== undefined) return;
  if (displayOnly) return { head, tail };
  if (head.trim().length < 8 || tail.trim().length < 8) return;
  return { bytes: Buffer.byteLength(head) + Number(omitted) + Buffer.byteLength(tail), head, tail };
}

export function replyMatchesStep(step: TurnStep, reply: string, displayOnly = false): boolean {
  const raw = String(step.content ?? "");
  const content = raw.trim();
  if (content === reply) return true;
  const truncated = truncatedReply(step, displayOnly ? raw : content, displayOnly);
  if (!truncated) return false;
  const { bytes, head, tail } = truncated;
  // Compact exports can omit a longer display span than their marker says. This match is only used to replace an overlay.
  return (displayOnly || bytes === Buffer.byteLength(reply)) && reply.startsWith(head) && reply.endsWith(tail);
}

function normalizeStepStatus(status: string | undefined): string {
  return typeof status === "string" ? status.trim().toUpperCase().replace(/^CORTEX_STEP_STATUS_/, "") : "";
}

function isDoneStepStatus(status: string | undefined): boolean {
  const norm = normalizeStepStatus(status);
  return norm === "DONE" || norm === "FINISHED";
}

function hasForegroundWork(turn: Pick<TurnActivity, "activeThoughtStep" | "pendingThought" | "liveSteps">): boolean {
  return turn.activeThoughtStep != null || !!turn.pendingThought.trim() ||
    turn.liveSteps.some((step) => normalizeStepStatus(step.status) === "RUNNING" && !!step.tool_calls?.length);
}

function canSettle(turn: TurnActivity): boolean {
  return turn.bgSettledIndex === undefined && !turn.failed && !turn.cancelled && !turn.pendingDetach && !turn.compaction;
}

export function completionDue(turn: TurnActivity, elapsed: number, grace: number, quiet: number) {
  return canSettle(turn) &&
    (turn.latestPromptEndedAt !== undefined || quiet > 0 && elapsed >= quiet || elapsed >= grace && !!turn.streamingText.trim()) &&
    !hasForegroundWork(turn);
}

interface BackgroundTasks {
  runningAll: readonly { started_at?: string }[];
}

interface CompletionCursor {
  baseMaxIndex: number;
  inputCount: number;
  branch: string;
}

function alignedStep(last: TurnStep | undefined, exported: ExportedTurn, cursor: CompletionCursor): last is TurnStep & { step_index: number } {
  return last?.step_index !== undefined && Number.isInteger(last.step_index) && last.step_index > cursor.baseMaxIndex &&
    exported.branch === cursor.branch && inputCount(exported.steps) === cursor.inputCount;
}

interface ForegroundCompletion {
  cursor: CompletionCursor;
  history: string;
  index: number;
  replyText: string;
}

export function selectForegroundCompletion(turn: TurnActivity & { inputCount: number; exportBranch: string }, exported: ExportedTurn, options: {
  now?: number;
  graceMs: number;
  quietMs: number;
  forceAfter?: number;
  since: number;
  tasks: () => BackgroundTasks;
  nativeIdle?: (stepIndex: number) => boolean;
}): ForegroundCompletion | undefined {
  const { now = Date.now(), graceMs, quietMs, since } = options;
  const base = turn.exportedBaseMax;
  if (base === undefined || !canSettle(turn)) return undefined;
  const stream = turn.streamingText.trim();
  const silence = now - turn.foregroundAt;
  const latestEnded = turn.latestPromptEndedAt !== undefined;
  const fastDue = !!stream && silence >= graceMs;
  const quietDue = options.forceAfter !== undefined || quietMs > 0 && silence >= quietMs;
  if (!latestEnded && !fastDue && !quietDue) return undefined;

  const cursor = {
    baseMaxIndex: Math.max(base, turn.wakeCheckedMax ?? base, turn.lastBgReplyIndex ?? base),
    inputCount: turn.inputCount,
    branch: turn.exportBranch,
  };
  const last = lastRelevantStep(exported.steps);
  if (!last || !completedReply(last) ||
      hasForegroundWork(turn) && !(Date.parse(last.created_at ?? "") > (options.forceAfter ?? Infinity)) ||
      !alignedStep(last, exported, cursor)) return undefined;

  const streamMatches = !!stream && replyMatchesStep(last, stream);
  if (!quietDue && !latestEnded) {
    if (!streamMatches) return undefined;
    if (!options.tasks().runningAll.some(task => Date.parse(task.started_at ?? "") >= since) &&
        !options.nativeIdle?.(last.step_index)) return undefined;
  }

  // Keep a complete stream that the truncated export proves. A complete export already has the authoritative text.
  const replyText = streamMatches && last.truncated_fields?.includes("content") ? stream : last.content.trim();
  return { cursor, history: exported.history, index: last.step_index, replyText };
}

interface LiveWake {
  reply: TurnStep | null;
  sys?: TurnStep;
  idx?: number;
  hasWork?: boolean;
  steer?: TurnStep;
}

interface WakeScan {
  steps: WeakRef<readonly TurnStep[]>;
  isPrompt: boolean;
  checked: number;
  baseInputs: number;
  deferred: number;
  inputCount: number;
  exportedInputs: number;
  wakes: LiveWake[];
}

export function scanLiveWakes(turn: {
  exportedBaseMax: number;
  wakeCheckedMax: number;
  inputCount: number;
  priorPending: readonly TurnStep[];
  deferredSteers?: readonly { ordinal: number }[];
  wakeScan?: WakeScan;
}, steps: readonly TurnStep[], isPrompt: boolean, baseInputs = 0): LiveWake[] {
  const cached = turn.wakeScan;
  const deferred = turn.deferredSteers?.length || 0;
  if (cached?.steps.deref() === steps && cached.isPrompt === isPrompt && cached.checked === turn.wakeCheckedMax &&
      cached.baseInputs === baseInputs && cached.deferred === deferred && cached.inputCount === turn.inputCount) return cached.wakes;
  let steerAt = 0;
  const wakes: LiveWake[] = [];
  let inputs = baseInputs;
  let delivered: TurnStep | null = null;
  let lastWake: LiveWake | null = null;
  for (let i = 0; i < steps.length; i++) {
    const step = steps[i]!;
    const index = step.step_index ?? i;
    if (explicitInput(step)) {
      inputs++;
      if (!isPrompt && index > turn.exportedBaseMax) break;
      if (index > turn.exportedBaseMax && inputs === turn.deferredSteers?.[steerAt]?.ordinal) {
        wakes.push({ reply: delivered, steer: step });
        steerAt++;
        delivered = null;
      }
    }
    if (index <= turn.exportedBaseMax) continue;
    if (isPrompt && inputs > turn.inputCount) break;
    if (isPrompt && turn.priorPending.length && inputs !== turn.inputCount) continue;
    if (step.type === "SYSTEM_MESSAGE" || step.type === "CORTEX_STEP_TYPE_SYSTEM_MESSAGE") {
      if (delivered && index > turn.wakeCheckedMax) {
        lastWake = { reply: delivered, sys: step, idx: index, hasWork: false };
        wakes.push(lastWake);
        delivered = null;
      }
    } else if (modelWork(step)) {
      if (lastWake) lastWake.hasWork = true;
      delivered = completedReply(step) ? step : null;
    }
  }
  turn.wakeScan = { steps: new WeakRef(steps), isPrompt, checked: turn.wakeCheckedMax, baseInputs, deferred, inputCount: turn.inputCount, exportedInputs: inputs, wakes };
  return wakes;
}

function textHash(text: string): string {
  return createHash("sha256").update(text).digest("hex");
}

function replyHash(history: string, index: number | undefined, reply: string): string {
  return textHash([history, index, reply].join("|"));
}

function edgeHash(history: string, index: number | undefined, bytes: number, prefix: string, suffix: string): string {
  return textHash([history, index, "edges", bytes, prefix.slice(0, 8), suffix.slice(-8)].join("|"));
}

function idleHash(history: string, step: TurnStep): string {
  const content = typeof step.content === "string" ? step.content.trim() : "";
  return textHash([history, step.step_index, "GENERIC", step.created_at || "", content].join("|"));
}

type CompletionEvidence = { idle: string; full?: never; edges?: never } | { idle?: never; full: string; edges?: string };

export function turnCompletionEvidence(history: string, last: TurnStep | undefined): CompletionEvidence | null {
  if (!last) return null;
  const index = last.step_index;
  if (last.type === "GENERIC" && isDoneStepStatus(last.status) && Number.isInteger(index)) {
    return { idle: idleHash(history, last) };
  }
  if (!completedReply(last)) return null;
  const text = last.content.trim();
  const full = replyHash(history, index, text);
  const truncated = truncatedReply(last, text);
  return truncated?.bytes !== undefined
    ? { full, edges: edgeHash(history, index, truncated.bytes, truncated.head, truncated.tail) }
    : { full };
}

function countGenericAfter(steps: readonly TurnStep[], floor: number): number {
  let count = 0;
  for (let i = 0; i < steps.length; i++) {
    const step = steps[i]!;
    if (step.type === "GENERIC" && (step.step_index ?? i) > floor) count++;
  }
  return count;
}

type SettledTurn = CompletionCursor & { persistedKey: string } &
  ({ kind: "idle"; toolResults: number } | { kind: "done"; replyText: string; index?: number } |
  // A turn the person stopped: it left no reply to prove, but its cursor is still the boundary that says the turn
  // whose summary lags behind is over rather than unknown.
  { kind: "cancelled" });
type CompletionStatus = "done" | "idle" | "";

interface MarkerAccess {
  read(rawId: string): string | undefined;
  write(rawId: string, value: string): void;
}

export function createTurnCompletions(markers: MarkerAccess) {
  const settledTurns = new Map<string, SettledTurn>();

  function writeSettledMarker(rawId: string, history: string, index: number, reply: string) {
    const full = replyHash(history, index, reply);
    const edges = edgeHash(history, index, Buffer.byteLength(reply), reply, reply);
    markers.write(rawId, `${full}:${edges}`);
  }

  function readTurnCompletion(rawId: string, evidence: () => CompletionEvidence | null): CompletionStatus {
    const value = markers.read(rawId);
    if (!value) return "";
    const match = evidence();
    if (!match) return "";
    if (value.startsWith("idle:")) return match.idle === value.slice(5) ? "idle" : "";
    const [full, edges] = value.split(":");
    return match.full === full || (edges && match.edges === edges) ? "done" : "";
  }

  function rememberSettledTurn(rawId: string, turn: {
    base: ExportedTurn;
    streamingText: string;
    activeThoughtStep: TurnStep | null;
    pendingThought: string;
    bgSettledIndex?: number;
    exportedBaseMax: number;
    inputCount: number;
    toolActivity?: boolean;
    liveSteps: readonly TurnStep[];
    liveToolsById: ReadonlyMap<string, unknown>;
  }, exported: ExportedTurn | null, index?: number) {
    // The native prompt can return after foreground settlement. Its stream has already been recorded.
    if (turn.bgSettledIndex !== undefined) return;
    const receipt = {
      baseMaxIndex: turn.exportedBaseMax,
      inputCount: turn.inputCount,
      branch: exported?.branch ?? turn.base.branch ?? "",
      persistedKey: "",
    };
    const last = exported && lastRelevantStep(exported.steps);
    const exportedReply = !hasForegroundWork(turn) &&
      exported && last && completedReply(last) && alignedStep(last, exported, receipt) ? last : undefined;
    const replyText = turn.streamingText.trim() || exportedReply?.content.trim() || "";
    if (replyText) {
      const history = exported?.history ?? turn.base.history;
      const replyIndex = index !== undefined && Number.isInteger(index) ? index : exportedReply?.step_index;
      if (replyIndex !== undefined && Number.isInteger(replyIndex)) {
        writeSettledMarker(rawId, history, replyIndex, replyText);
        if (exported) receipt.persistedKey = `${history}|${replyIndex}`;
      }
      settledTurns.set(rawId, { ...receipt, kind: "done", replyText });
      return;
    }
    if (!turn.toolActivity) return;
    const toolResults = turn.liveSteps.filter((step) => step.type === "GENERIC" && isDoneStepStatus(step.status)).length;
    if (toolResults === 0 || toolResults < turn.liveToolsById.size) return;
    if (exported && last?.type === "GENERIC" && isDoneStepStatus(last.status) && alignedStep(last, exported, receipt) &&
        countGenericAfter(exported.steps, receipt.baseMaxIndex) === toolResults) {
      markers.write(rawId, `idle:${idleHash(exported.history, last)}`);
      receipt.persistedKey = `${exported.history}|${last.step_index}`;
    }
    settledTurns.set(rawId, { ...receipt, kind: "idle", toolResults });
  }

  function rememberForeground(rawId: string, completion: ForegroundCompletion) {
    const { cursor, index, history, replyText } = completion;
    writeSettledMarker(rawId, history, index, replyText);
    settledTurns.set(rawId, { ...cursor, kind: "done", index, replyText, persistedKey: `${history}|${index}` });
  }

  function rememberCancelledTurn(rawId: string, turn: {
    base: ExportedTurn;
    exportBranch?: string;
    exportedBaseMax: number;
    inputCount: number;
  }, exported: ExportedTurn | null) {
    settledTurns.set(rawId, {
      baseMaxIndex: turn.exportedBaseMax,
      inputCount: turn.inputCount,
      branch: turn.exportBranch || exported?.branch || turn.base.branch || "",
      persistedKey: "",
      kind: "cancelled",
    });
  }

  function matchesSettledTurn(rawId: string, transcript: ExportedTurn): CompletionStatus {
    const settled = settledTurns.get(rawId);
    if (!settled) {
      return readTurnCompletion(rawId, () => turnCompletionEvidence(transcript.history, lastRelevantStep(transcript.steps)));
    }
    const last = lastRelevantStep(transcript.steps);
    if (alignedStep(last, transcript, settled)) {
      const key = `${transcript.history}|${last.step_index}`;
      if (settled.kind === "cancelled") return "idle";
      if (settled.kind === "done" && (settled.index === undefined || settled.index === last.step_index) &&
          completedReply(last) && replyMatchesStep(last, settled.replyText)) {
        if (settled.persistedKey !== key) {
          writeSettledMarker(rawId, transcript.history, last.step_index, settled.replyText);
          settled.persistedKey = key;
        }
        return "done";
      }
      if (settled.kind === "idle" && last.type === "GENERIC" && isDoneStepStatus(last.status) &&
          countGenericAfter(transcript.steps, settled.baseMaxIndex) === settled.toolResults &&
          (!settled.persistedKey || settled.persistedKey === key)) {
        if (!settled.persistedKey) {
          markers.write(rawId, `idle:${idleHash(transcript.history, last)}`);
          settled.persistedKey = key;
        }
        return "idle";
      }
    }
    return readTurnCompletion(rawId, () => turnCompletionEvidence(transcript.history, last));
  }

  function matchesSettledMeta(rawId: string, meta: {
    history: string;
    branch: string;
    lastRelevant: TurnStep | undefined;
    explicitInputCount: number;
    genericAfterBase?: (baseMaxIndex: number) => number | undefined;
  }): CompletionStatus {
    const settled = settledTurns.get(rawId);
    const last = meta.lastRelevant;
    if (settled && last?.step_index !== undefined && Number.isInteger(last.step_index) &&
        last.step_index > settled.baseMaxIndex && meta.branch === settled.branch &&
        meta.explicitInputCount === settled.inputCount) {
      const key = `${meta.history}|${last.step_index}`;
      if (settled.kind === "cancelled") return "idle";
      if (settled.kind === "done" && (settled.index === undefined || settled.index === last.step_index) &&
          completedReply(last) && replyMatchesStep(last, settled.replyText)) {
        if (settled.persistedKey !== key) {
          writeSettledMarker(rawId, meta.history, last.step_index, settled.replyText);
          settled.persistedKey = key;
        }
        return "done";
      }
      if (settled.kind === "idle" && last.type === "GENERIC" && isDoneStepStatus(last.status) &&
          meta.genericAfterBase?.(settled.baseMaxIndex) === settled.toolResults &&
          (!settled.persistedKey || settled.persistedKey === key)) {
        if (!settled.persistedKey) {
          markers.write(rawId, `idle:${idleHash(meta.history, last)}`);
          settled.persistedKey = key;
        }
        return "idle";
      }
    }
    return readTurnCompletion(rawId, () => turnCompletionEvidence(meta.history, last));
  }

  return { settledTurns, readTurnCompletion, rememberSettledTurn, rememberForeground, rememberCancelledTurn, matchesSettledTurn, matchesSettledMeta };
}
