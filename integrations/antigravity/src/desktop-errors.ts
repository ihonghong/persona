import { nativeErrorStep, type NativeErrorStepInput, type TurnErrorInfo } from "./errors.js";

interface ExportedStep {
  type?: string;
  status?: string;
  step_index?: number;
  created_at?: string;
}

interface DesktopTail {
  stepCount?: number | string;
  trajectoryId?: string;
  lastModifiedTime?: string;
  lastUserInputStepIndex?: number;
  status?: string;
}

interface Probe {
  version: string;
  error?: TurnErrorInfo;
  retryAt: number;
}

// A single unexported step immediately after an input can be a native failure.
// Keep only the step identity in the list cache, never its prompt or attachments.
export function desktopInputTail(step?: ExportedStep) {
  if (step?.type !== "USER_INPUT" || (step.status && step.status !== "DONE" && step.status !== "CORTEX_STEP_STATUS_DONE")) return;
  const index = step.step_index;
  if (index === undefined || !Number.isSafeInteger(index) || index < 0) return;
  return { index, at: Date.parse(step.created_at ?? "") };
}

type InputTail = ReturnType<typeof desktopInputTail>;
type NativeStep = NativeErrorStepInput & { stepIndex?: number };

function errorAtTail(steps: unknown, index: number, after: number) {
  if (!Array.isArray(steps) || steps.length !== 1) return;
  const step: NativeStep | undefined = steps[0];
  if (!step || (step.stepIndex !== undefined && step.stepIndex !== index)) return;
  if (step.status !== "CORTEX_STEP_STATUS_DONE" && step.status !== "DONE") return;
  const at = step.metadata?.createdAt;
  if (typeof at === "string" && Date.parse(at) < after) return;
  return nativeErrorStep(step, index)?.turn_error;
}

// Never hold up a session list on a Desktop call. A completion requests another
// list, which rechecks the transcript, branch and native state before publishing.
export function desktopErrorReader(changed: () => void) {
  const entries = new Map<string, Probe>();
  let inflight = 0;
  return {
    clear() {
      entries.clear();
    },
    read(
      id: string, idle: boolean, tail: InputTail, transcript: string, trajectory: DesktopTail | undefined,
      fetch: (stepOffset: number) => Promise<unknown>,
    ): TurnErrorInfo | undefined {
      const count = Number(trajectory?.stepCount);
      const lastInput = trajectory?.lastUserInputStepIndex;
      if (!idle || !tail || trajectory?.status !== "CASCADE_RUN_STATUS_IDLE" || count !== tail.index + 2 ||
          (lastInput !== undefined && lastInput >= 0 && lastInput !== tail.index)) {
        entries.delete(id);
        return;
      }
      const version = JSON.stringify([transcript, trajectory.trajectoryId, trajectory.lastModifiedTime, count]);
      const prior = entries.get(id);
      if (prior?.version === version && (prior.error || Date.now() < prior.retryAt)) return prior.error;
      entries.delete(id);
      if (inflight >= 2) return;
      const probe: Probe = { version, retryAt: Infinity };
      if (entries.size >= 128) entries.delete(entries.keys().next().value!);
      entries.set(id, probe);
      inflight++;
      void (async () => {
        try {
          const steps = await fetch(count - 1);
          if (entries.get(id) !== probe) return;
          probe.error = errorAtTail(steps, count - 1, tail.at);
          if (probe.error) changed();
        } catch {
          // Unsupported or unavailable native history is not a turn failure.
        } finally {
          inflight--;
          probe.retryAt = Date.now() + 30_000;
        }
      })();
      return;
    },
  };
}
