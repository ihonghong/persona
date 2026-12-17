/**
 * Pure TypeScript call-first start & new-conversation dialing coordinator
 * (`#31273`, `#31254`, `#31271`, `#31328`, `#32173`).
 *
 * Implements:
 * - Opening an idle conversation with `{ prompt: "" }` before binding protocol-2 voice
 * - Shared one-start-at-a-time gate (`AssistantStartGate`) between typed first sends and call starts
 * - Probe key including `requiresProtocol2` so main-to-side starter switches invalidate stale protocol-1 probes
 * - 20 s "Still opening…" threshold, 120 s open limit, and 30 s fresh bind take window once open
 * - Hang-up during opening showing "Hanging up…" while still holding the start gate until settled
 * - 1 s starter-leave grace window (surviving layout rebuilds, immediate hang-up when backgrounded)
 * - Resilience against transient `canStart` connectivity flicker while opening
 *
 * Zero ArkUI / `@kit.*` imports so host `node --test` executes directly.
 */

export const STARTER_CALL_STILL_OPENING_MS: number = 20000;
export const STARTER_CALL_OPEN_LIMIT_MS: number = 120000;
export const STARTER_CALL_TAKE_MS: number = 30000;
export const STARTER_CALL_LEAVE_GRACE_MS: number = 1000;

export type StarterCallPhase =
  | 'idle'
  | 'opening'
  | 'still_opening'
  | 'hanging_up'
  | 'binding'
  | 'live'
  | 'timed_out'
  | 'failed'
  | 'cancelled'
  | 'refused_busy';

export type StarterVoiceAvailabilityKind =
  | 'available'
  | 'offline'
  | 'busy_starting'
  | 'busy_other_call'
  | 'busy_urgent_call'
  | 'setup_gate'
  | 'needs_setup'
  | 'requires_protocol_2'
  | 'unavailable';

export interface StarterVoiceAvailabilityInput {
  readonly hubConnected: boolean;
  readonly demo: boolean;
  readonly starting: boolean;
  readonly hasSetupGate: boolean;
  readonly activeVoiceLabel: string;
  readonly activeUrgentCall: boolean;
  readonly requiresProtocol2: boolean;
  readonly extensionId: string;
  readonly protocol: number;
  readonly voiceStatus: string;
  readonly callsOfferPresent: boolean;
}

export interface StarterVoiceAvailability {
  readonly kind: StarterVoiceAvailabilityKind;
  readonly canStart: boolean;
  readonly openSpeechSetup: boolean;
  readonly busyLabel: string;
}

export interface CallFirstStartOptions {
  readonly main?: boolean;
  readonly machineId?: string;
  readonly launcher?: string;
  readonly model?: string;
  readonly effort?: string;
  readonly serviceTier?: string;
  readonly deferStartId?: string;
}

export interface StarterCallPendingBind {
  readonly attemptId: number;
  readonly machineId: string;
  readonly sessionId: string;
  readonly label: string;
  readonly openedAtMs: number;
  readonly expiresAtMs: number;
}

export interface StarterCallSnapshot {
  readonly attemptId: number;
  readonly phase: StarterCallPhase;
  readonly scopeKey: string;
  readonly label: string;
  readonly isMain: boolean;
  readonly pageKey: string;
  readonly machineId: string;
  readonly sessionId: string;
  readonly busyLabel: string;
  readonly errorCode: string;
  readonly startedAtMs: number;
}

export interface StarterCallTimerHost {
  readonly now: () => number;
  readonly setTimer: (fn: () => void, ms: number) => number;
  readonly clearTimer: (handle: number) => void;
}

const STARTABLE_VOICE_STATUSES: readonly string[] = [
  'voice_ready',
  'voice_idle',
  'voice_microphone_denied',
  'voice_microphone_unavailable',
  'voice_audio_unavailable',
  'voice_connection_failed',
  'voice_timeout',
  'voice_disconnected',
  'voice_target_unavailable',
  'voice_main_only'
];

const DEFAULT_TIMER_HOST: StarterCallTimerHost = {
  now: (): number => Date.now(),
  setTimer: (fn: () => void, ms: number): number => setTimeout(fn, ms) as number,
  clearTimer: (handle: number): void => {
    if (handle >= 0) clearTimeout(handle);
  }
};

function encodeSegment(value: string): string {
  return encodeURIComponent(value.trim());
}

/**
 * Cache key for probing the starter voice extension. Includes `requiresProtocol2`
 * so switching from the no-main-chat starter (`false`) to a new side starter (`true`)
 * clears any cached protocol-1 extension before the new probe finishes (`#32173`).
 */
export function starterVoiceProbeKey(
  scopeKey: string,
  extensionId: string,
  extensionManager: string,
  requiresProtocol2: boolean
): string {
  return JSON.stringify([scopeKey.trim(), extensionId.trim(), extensionManager.trim(), requiresProtocol2 ? 2 : 1]);
}

/**
 * Evaluates whether the new-conversation / empty-main page can offer a call-first start.
 */
export function evaluateStarterVoiceAvailability(input: StarterVoiceAvailabilityInput): StarterVoiceAvailability {
  const cleanActiveVoice = (input.activeVoiceLabel || '').trim();
  if (cleanActiveVoice) {
    return {
      kind: 'busy_other_call',
      canStart: false,
      openSpeechSetup: false,
      busyLabel: cleanActiveVoice
    };
  }
  if (input.activeUrgentCall) {
    return {
      kind: 'busy_urgent_call',
      canStart: false,
      openSpeechSetup: false,
      busyLabel: ''
    };
  }
  if (input.starting) {
    return {
      kind: 'busy_starting',
      canStart: false,
      openSpeechSetup: false,
      busyLabel: ''
    };
  }
  if (input.hasSetupGate) {
    return {
      kind: 'setup_gate',
      canStart: false,
      openSpeechSetup: false,
      busyLabel: ''
    };
  }
  if (input.demo) {
    return {
      kind: 'available',
      canStart: true,
      openSpeechSetup: false,
      busyLabel: ''
    };
  }
  if (!input.hubConnected) {
    return {
      kind: 'offline',
      canStart: false,
      openSpeechSetup: false,
      busyLabel: ''
    };
  }
  if (input.callsOfferPresent && (!input.extensionId.trim() || input.voiceStatus === 'voice_needs_setup')) {
    return {
      kind: 'needs_setup',
      canStart: true,
      openSpeechSetup: true,
      busyLabel: ''
    };
  }
  if (!input.extensionId.trim()) {
    return {
      kind: 'unavailable',
      canStart: false,
      openSpeechSetup: false,
      busyLabel: ''
    };
  }
  if (input.voiceStatus === 'voice_needs_setup') {
    return {
      kind: 'needs_setup',
      canStart: false,
      openSpeechSetup: false,
      busyLabel: ''
    };
  }
  if (input.requiresProtocol2 && input.protocol < 2) {
    return {
      kind: 'requires_protocol_2',
      canStart: false,
      openSpeechSetup: false,
      busyLabel: ''
    };
  }
  if (!STARTABLE_VOICE_STATUSES.includes(input.voiceStatus)) {
    return {
      kind: 'unavailable',
      canStart: false,
      openSpeechSetup: false,
      busyLabel: ''
    };
  }
  return {
    kind: 'available',
    canStart: true,
    openSpeechSetup: false,
    busyLabel: ''
  };
}

/**
 * Serializes `POST /api/v1/assistant/conversations` for call-first start (`prompt: ""`)
 * carrying all optional starter picks.
 */
export function buildCallFirstStartBody(options: CallFirstStartOptions = {}): Record<string, Object> {
  const payload: Record<string, Object> = {};
  payload['main'] = options.main === true;
  payload['prompt'] = '';
  const cleanMachine = (options.machineId || '').trim();
  if (cleanMachine) payload['machine_id'] = cleanMachine;
  const cleanLauncher = (options.launcher || '').trim();
  if (cleanLauncher) payload['launcher'] = cleanLauncher;
  const cleanModel = (options.model || '').trim();
  if (cleanModel) payload['model'] = cleanModel;
  const cleanEffort = (options.effort || '').trim();
  if (cleanEffort) payload['effort'] = cleanEffort;
  const cleanTier = (options.serviceTier || '').trim();
  if (cleanTier) payload['service_tier'] = cleanTier;
  return payload;
}

/**
 * Builds the assistant conversation creation endpoint path, supporting optional `?defer_start=`.
 */
export function callFirstStartPath(deferStartId?: string): string {
  const cleanDefer = (deferStartId || '').trim();
  if (!cleanDefer) return '/api/v1/assistant/conversations';
  return '/api/v1/assistant/conversations?defer_start=' + encodeSegment(cleanDefer);
}

interface StartGateLease {
  readonly token: number;
  readonly kind: 'typed' | 'call';
}

export interface StartGateLock {
  tryAcquire(scopeKey: string, kind: 'typed' | 'call'): number;
  release(scopeKey: string, token: number): void;
  isLocked(scopeKey: string): boolean;
}

/**
 * Shared per-hub/per-scope one-start-at-a-time gate (`AssistantStarts`): prevents a typed first message
 * and a call-first start from racing on the same hub or empty main conversation.
 */
export class AssistantStartGate implements StartGateLock {
  private leases: Map<string, StartGateLease> = new Map();
  private nextToken: number = 1;

  tryAcquire(scopeKey: string, kind: 'typed' | 'call'): number {
    const key = scopeKey.trim() || 'default';
    if (this.leases.has(key)) return 0;
    const token = this.nextToken++;
    this.leases.set(key, { token, kind });
    return token;
  }

  release(scopeKey: string, token: number): void {
    const key = scopeKey.trim() || 'default';
    const current = this.leases.get(key);
    if (current && current.token === token) {
      this.leases.delete(key);
    }
  }

  isLocked(scopeKey: string): boolean {
    const key = scopeKey.trim() || 'default';
    return this.leases.has(key);
  }

  activeKind(scopeKey: string): '' | 'typed' | 'call' {
    const key = scopeKey.trim() || 'default';
    const current = this.leases.get(key);
    return current ? current.kind : '';
  }

  clearScope(scopeKey: string): void {
    const key = scopeKey.trim() || 'default';
    this.leases.delete(key);
  }
}

function emptyStarterSnapshot(): StarterCallSnapshot {
  return {
    attemptId: 0,
    phase: 'idle',
    scopeKey: '',
    label: '',
    isMain: false,
    pageKey: '',
    machineId: '',
    sessionId: '',
    busyLabel: '',
    errorCode: '',
    startedAtMs: 0
  };
}

/**
 * Stateful coordinator for dialing from a new-conversation starter page.
 * Survives starter unmount / transient `canStart` flicker, enforces one-start-at-a-time via
 * `AssistantStartGate`, handles hang-up while opening, and grants a full 30 s bind window once opened.
 */
export class StarterCallCoordinator {
  private readonly timers: StarterCallTimerHost;
  private onChange: ((snap: StarterCallSnapshot) => void) | undefined;
  private current: StarterCallSnapshot = emptyStarterSnapshot();
  private pendingBind: StarterCallPendingBind | undefined = undefined;
  private nextAttempt: number = 1;
  private gateToken: number = 0;
  private stillOpeningHandle: number = -1;
  private openLimitHandle: number = -1;
  private takeDeadlineHandle: number = -1;
  private leaveGraceHandle: number = -1;

  constructor(timers: StarterCallTimerHost = DEFAULT_TIMER_HOST, onChange?: (snap: StarterCallSnapshot) => void) {
    this.timers = timers;
    this.onChange = onChange;
  }

  setChangeListener(listener: ((snap: StarterCallSnapshot) => void) | undefined): void {
    this.onChange = listener;
  }

  snapshot(): StarterCallSnapshot {
    return this.current;
  }

  private publish(next: StarterCallSnapshot): void {
    this.current = next;
    this.onChange?.(next);
  }

  private clearOpeningTimers(): void {
    if (this.stillOpeningHandle >= 0) {
      this.timers.clearTimer(this.stillOpeningHandle);
      this.stillOpeningHandle = -1;
    }
    if (this.openLimitHandle >= 0) {
      this.timers.clearTimer(this.openLimitHandle);
      this.openLimitHandle = -1;
    }
  }

  private clearTakeTimer(): void {
    if (this.takeDeadlineHandle >= 0) {
      this.timers.clearTimer(this.takeDeadlineHandle);
      this.takeDeadlineHandle = -1;
    }
  }

  private clearLeaveTimer(): void {
    if (this.leaveGraceHandle >= 0) {
      this.timers.clearTimer(this.leaveGraceHandle);
      this.leaveGraceHandle = -1;
    }
  }

  private clearAllTimers(): void {
    this.clearOpeningTimers();
    this.clearTakeTimer();
    this.clearLeaveTimer();
  }

  /**
   * Starts a call-first dial from the starter page. Returns `attemptId > 0` if accepted,
   * or `0` if blocked (`refused_busy` or gate locked).
   */
  startDial(
    scopeKey: string,
    label: string,
    isMain: boolean,
    pageKey: string,
    activeVoiceLabel: string,
    activeUrgentCall: boolean,
    gate: StartGateLock
  ): number {
    const cleanScope = scopeKey.trim() || 'default';
    const cleanVoice = (activeVoiceLabel || '').trim();
    if (cleanVoice || activeUrgentCall) {
      this.publish({
        attemptId: 0,
        phase: 'refused_busy',
        scopeKey: cleanScope,
        label: label,
        isMain: isMain,
        pageKey: pageKey,
        machineId: '',
        sessionId: '',
        busyLabel: cleanVoice,
        errorCode: cleanVoice ? 'voice_busy' : 'urgent_call_busy',
        startedAtMs: 0
      });
      return 0;
    }

    if (this.current.phase === 'opening' || this.current.phase === 'still_opening' ||
      this.current.phase === 'hanging_up' || this.current.phase === 'binding') {
      return 0;
    }

    const token = gate.tryAcquire(cleanScope, 'call');
    if (token === 0) {
      this.publish({
        attemptId: 0,
        phase: 'refused_busy',
        scopeKey: cleanScope,
        label: label,
        isMain: isMain,
        pageKey: pageKey,
        machineId: '',
        sessionId: '',
        busyLabel: '',
        errorCode: 'start_in_progress',
        startedAtMs: 0
      });
      return 0;
    }

    this.clearAllTimers();
    this.pendingBind = undefined;
    this.gateToken = token;
    const attemptId = this.nextAttempt++;
    const now = this.timers.now();

    this.publish({
      attemptId: attemptId,
      phase: 'opening',
      scopeKey: cleanScope,
      label: label,
      isMain: isMain,
      pageKey: pageKey,
      machineId: '',
      sessionId: '',
      busyLabel: '',
      errorCode: '',
      startedAtMs: now
    });

    this.stillOpeningHandle = this.timers.setTimer(() => {
      this.stillOpeningHandle = -1;
      if (this.current.attemptId === attemptId && this.current.phase === 'opening') {
        this.publish({
          attemptId: attemptId,
          phase: 'still_opening',
          scopeKey: this.current.scopeKey,
          label: this.current.label,
          isMain: this.current.isMain,
          pageKey: this.current.pageKey,
          machineId: '',
          sessionId: '',
          busyLabel: '',
          errorCode: '',
          startedAtMs: this.current.startedAtMs
        });
      }
    }, STARTER_CALL_STILL_OPENING_MS);

    this.openLimitHandle = this.timers.setTimer(() => {
      this.openLimitHandle = -1;
      if (this.current.attemptId === attemptId &&
        (this.current.phase === 'opening' || this.current.phase === 'still_opening')) {
        this.clearOpeningTimers();
        this.clearLeaveTimer();
        // Keep gate held only until open settles? If timed out client-side, release so user isn't permanently wedged.
        this.releaseGate(gate);
        this.publish({
          attemptId: attemptId,
          phase: 'timed_out',
          scopeKey: this.current.scopeKey,
          label: this.current.label,
          isMain: this.current.isMain,
          pageKey: this.current.pageKey,
          machineId: '',
          sessionId: '',
          busyLabel: '',
          errorCode: 'starter_open_timeout',
          startedAtMs: this.current.startedAtMs
        });
      }
    }, STARTER_CALL_OPEN_LIMIT_MS);

    return attemptId;
  }

  private releaseGate(gate: StartGateLock): void {
    if (this.gateToken > 0) {
      gate.release(this.current.scopeKey, this.gateToken);
      this.gateToken = 0;
    }
  }

  isWanted(attemptId: number): boolean {
    return attemptId > 0 &&
      this.current.attemptId === attemptId &&
      (this.current.phase === 'opening' || this.current.phase === 'still_opening');
  }

  /**
   * Cancels the in-flight starter call.
   * If the conversation open request is still in-flight, enters `'hanging_up'` while keeping the start gate
   * held until the hub call finishes so a second conversation isn't started concurrently.
   */
  hangUp(gate?: StartGateLock): void {
    const phase = this.current.phase;
    if (phase === 'idle' || phase === 'timed_out' || phase === 'failed' ||
      phase === 'cancelled' || phase === 'refused_busy' || phase === 'live') {
      return;
    }
    this.clearLeaveTimer();
    if (phase === 'opening' || phase === 'still_opening') {
      this.clearOpeningTimers();
      this.publish({
        attemptId: this.current.attemptId,
        phase: 'hanging_up',
        scopeKey: this.current.scopeKey,
        label: this.current.label,
        isMain: this.current.isMain,
        pageKey: this.current.pageKey,
        machineId: '',
        sessionId: '',
        busyLabel: '',
        errorCode: '',
        startedAtMs: this.current.startedAtMs
      });
      return;
    }
    if (phase === 'hanging_up') return;
    if (phase === 'binding') {
      this.clearTakeTimer();
      this.pendingBind = undefined;
      if (gate) this.releaseGate(gate);
      this.publish({
        attemptId: this.current.attemptId,
        phase: 'cancelled',
        scopeKey: this.current.scopeKey,
        label: this.current.label,
        isMain: this.current.isMain,
        pageKey: this.current.pageKey,
        machineId: '',
        sessionId: '',
        busyLabel: '',
        errorCode: '',
        startedAtMs: this.current.startedAtMs
      });
    }
  }

  /**
   * Called when `POST /api/v1/assistant/conversations` returns with a session.
   * Always releases the start gate. Returns `true` if still wanted and ready to bind, `false` otherwise.
   */
  markConversationOpened(
    attemptId: number,
    machineId: string,
    sessionId: string,
    gate: StartGateLock
  ): boolean {
    if (this.current.attemptId !== attemptId) {
      return false;
    }
    this.clearOpeningTimers();
    this.clearLeaveTimer();
    this.releaseGate(gate);

    const cleanMachine = machineId.trim();
    const cleanSession = sessionId.trim();
    if (!this.isWanted(attemptId) || !cleanMachine || !cleanSession) {
      this.pendingBind = undefined;
      this.publish({
        attemptId: attemptId,
        phase: this.current.phase === 'hanging_up' ? 'cancelled' : this.current.phase,
        scopeKey: this.current.scopeKey,
        label: this.current.label,
        isMain: this.current.isMain,
        pageKey: this.current.pageKey,
        machineId: '',
        sessionId: '',
        busyLabel: '',
        errorCode: '',
        startedAtMs: this.current.startedAtMs
      });
      return false;
    }

    const now = this.timers.now();
    this.pendingBind = {
      attemptId: attemptId,
      machineId: cleanMachine,
      sessionId: cleanSession,
      label: this.current.label,
      openedAtMs: now,
      expiresAtMs: now + STARTER_CALL_TAKE_MS
    };

    this.publish({
      attemptId: attemptId,
      phase: 'binding',
      scopeKey: this.current.scopeKey,
      label: this.current.label,
      isMain: this.current.isMain,
      pageKey: this.current.pageKey,
      machineId: cleanMachine,
      sessionId: cleanSession,
      busyLabel: '',
      errorCode: '',
      startedAtMs: this.current.startedAtMs
    });

    this.clearTakeTimer();
    this.takeDeadlineHandle = this.timers.setTimer(() => {
      this.takeDeadlineHandle = -1;
      if (this.current.attemptId === attemptId && this.current.phase === 'binding') {
        this.pendingBind = undefined;
        this.publish({
          attemptId: attemptId,
          phase: 'failed',
          scopeKey: this.current.scopeKey,
          label: this.current.label,
          isMain: this.current.isMain,
          pageKey: this.current.pageKey,
          machineId: '',
          sessionId: '',
          busyLabel: '',
          errorCode: 'dialing_failed',
          startedAtMs: this.current.startedAtMs
        });
      }
    }, STARTER_CALL_TAKE_MS);

    return true;
  }

  /**
   * One-shot hand-off when the destination conversation binds voice.
   * Returns `undefined` if there is no matching pending bind or if the 30 s bind window elapsed.
   */
  takePendingBind(machineId: string, sessionId: string): StarterCallPendingBind | undefined {
    const pending = this.pendingBind;
    if (!pending || this.current.phase !== 'binding') return undefined;
    if (pending.machineId !== machineId.trim() || pending.sessionId !== sessionId.trim()) return undefined;
    this.clearTakeTimer();
    this.pendingBind = undefined;
    if (this.timers.now() > pending.expiresAtMs) {
      this.publish({
        attemptId: this.current.attemptId,
        phase: 'failed',
        scopeKey: this.current.scopeKey,
        label: this.current.label,
        isMain: this.current.isMain,
        pageKey: this.current.pageKey,
        machineId: '',
        sessionId: '',
        busyLabel: '',
        errorCode: 'dialing_failed',
        startedAtMs: this.current.startedAtMs
      });
      return undefined;
    }
    this.publish({
      attemptId: this.current.attemptId,
      phase: 'live',
      scopeKey: this.current.scopeKey,
      label: this.current.label,
      isMain: this.current.isMain,
      pageKey: this.current.pageKey,
      machineId: pending.machineId,
      sessionId: pending.sessionId,
      busyLabel: '',
      errorCode: '',
      startedAtMs: this.current.startedAtMs
    });
    return pending;
  }

  markLiveEnded(attemptId?: number): void {
    if (attemptId !== undefined && this.current.attemptId !== attemptId) return;
    if (this.current.phase === 'live' || this.current.phase === 'cancelled' ||
      this.current.phase === 'timed_out' || this.current.phase === 'failed' || this.current.phase === 'refused_busy') {
      this.publish(emptyStarterSnapshot());
    }
  }

  markOpenFailed(attemptId: number, errorCode: string, gate: StartGateLock): void {
    if (this.current.attemptId !== attemptId) return;
    this.clearAllTimers();
    this.pendingBind = undefined;
    this.releaseGate(gate);
    if (this.current.phase === 'hanging_up') {
      this.publish({
        attemptId: attemptId,
        phase: 'cancelled',
        scopeKey: this.current.scopeKey,
        label: this.current.label,
        isMain: this.current.isMain,
        pageKey: this.current.pageKey,
        machineId: '',
        sessionId: '',
        busyLabel: '',
        errorCode: '',
        startedAtMs: this.current.startedAtMs
      });
      return;
    }
    this.publish({
      attemptId: attemptId,
      phase: 'failed',
      scopeKey: this.current.scopeKey,
      label: this.current.label,
      isMain: this.current.isMain,
      pageKey: this.current.pageKey,
      machineId: '',
      sessionId: '',
      busyLabel: '',
      errorCode: errorCode || 'failed',
      startedAtMs: this.current.startedAtMs
    });
  }

  /**
   * Handles leaving/returning to the starter screen while opening.
   * Re-appearing with the same `pageKey` within 1 s cancels the grace timer (layout resize / Split View);
   * backgrounding cancels immediately.
   */
  onStarterVisibilityChanged(visible: boolean, pageKey: string, inBackground: boolean = false): void {
    const phase = this.current.phase;
    if (phase !== 'opening' && phase !== 'still_opening') return;
    if (visible) {
      if (!pageKey || pageKey === this.current.pageKey) {
        this.clearLeaveTimer();
      }
      return;
    }
    if (inBackground) {
      this.hangUp();
      return;
    }
    if (this.leaveGraceHandle >= 0) return;
    const expectedAttempt = this.current.attemptId;
    this.leaveGraceHandle = this.timers.setTimer(() => {
      this.leaveGraceHandle = -1;
      if (this.current.attemptId === expectedAttempt &&
        (this.current.phase === 'opening' || this.current.phase === 'still_opening')) {
        this.hangUp();
      }
    }, STARTER_CALL_LEAVE_GRACE_MS);
  }

  isHoldingComposer(scopeKey: string): boolean {
    const cleanScope = scopeKey.trim() || 'default';
    return this.current.scopeKey === cleanScope &&
      (this.current.phase === 'opening' || this.current.phase === 'still_opening' || this.current.phase === 'hanging_up');
  }

  isDialingAway(currentPageKey: string): boolean {
    const active = this.current.phase === 'opening' || this.current.phase === 'still_opening' || this.current.phase === 'binding';
    return active && (!currentPageKey || this.current.pageKey !== currentPageKey);
  }

  reset(gate?: StartGateLock): void {
    this.clearAllTimers();
    this.pendingBind = undefined;
    if (gate) this.releaseGate(gate);
    this.gateToken = 0;
    this.publish(emptyStarterSnapshot());
  }
}
