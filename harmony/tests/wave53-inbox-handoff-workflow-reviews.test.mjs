import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import {
  assistantTurnReceiptPath,
  buildInboxHandoffQueueRequest,
  evaluateAgentHandoffDestination,
  formatStoredHandoffTarget,
  handoffOffersPermitAgent,
  handoffUnavailableLabelKey,
  INBOX_HANDOFF_MEMORY_LIMIT,
  inboxHandoffPagePath,
  inboxHandoffQueuePath,
  inboxHandoffReceiptMatches,
  InboxHandoffPendingRetryTracker,
  inboxHandoffSourceKey,
  listInboxHandoffDestinations,
  orderInboxHandoffDestinations,
  parseHandoffMemoryEntries,
  parseInboxHandoffOffers,
  parseInboxHandoffReceipt,
  parseStoredHandoffTarget,
  recallHandoffMemory,
  rememberHandoffMemory,
  resolveHandoffOwner,
  resolveRememberedHandoffTarget,
  serializeInboxHandoffQueueRequest
} from '../entry/src/main/ets/core/InboxHandoffDestinations.ts';
import {
  buildRolePipelineWorkflowRows,
  canShowPipelineStageDone,
  computeParallelGroupProgress,
  computeRolePipelineProgress,
  matchingRolePipelineSummary,
  parseRolePipelineDocument,
  parseRolePipelineSummary,
  projectRolePipelineRowDetail,
  rolePipelinePath,
  rolePipelineReceiptVerdictKey,
  rolePipelineStopState
} from '../entry/src/main/ets/core/RolePipelineWorkflow.ts';
import {
  buildCoreTaskPipelineRequest,
  parseCoreTaskDetailResponse,
  parseCoreTasksListResponse
} from '../entry/src/main/ets/core/TasksKernel.ts';
import {
  aggregateConsecutiveInternalCardReviews,
  distinctReviewSources,
  evaluateInternalCardReviewClosure,
  isNoopReviewReceipt,
  parseInternalCardReviewText,
  summarizeInternalReviewGroup
} from '../entry/src/main/ets/core/InternalCardReview.ts';
import { splitBackgroundRounds } from '../entry/src/main/ets/core/BackgroundActivity.ts';

function readRepoFile(relPath) {
  return readFileSync(new URL('../' + relPath, import.meta.url), 'utf8');
}

// ---------------------------------------------------------------------------
// Pillar A: Inbox Hand-off to Existing Conversations (#26925, #33496, #34051)
// ---------------------------------------------------------------------------

test('Wave 53 Pillar A: inbox handoff paths, offers decoding, and older manager compatibility', () => {
  assert.equal(
    inboxHandoffPagePath('item 1', 'mgr-a'),
    '/api/v1/inbox/item%201?manager=mgr-a&handoff_conversations=all&handoff_resume=1'
  );
  assert.equal(
    inboxHandoffPagePath('item-2'),
    '/api/v1/inbox/item-2?handoff_conversations=all&handoff_resume=1'
  );
  assert.equal(inboxHandoffQueuePath('item-2', 'mgr-a'), '/api/v1/inbox/item-2/handoff/queue?manager=mgr-a');
  assert.equal(assistantTurnReceiptPath('op-9', 'mgr-a'), '/api/v1/assistant/turns/op-9?manager=mgr-a');

  // Older managers omitting conversations / handoff_unavailable retain Agent offers cleanly.
  const olderOffers = parseInboxHandoffOffers({
    id: 'item-1',
    handoff: {
      targets: [{ machine_id: 'm1', session_id: 'a1' }],
      more: 0
    }
  });
  assert.equal(olderOffers.targets.length, 1);
  assert.equal(olderOffers.conversations.length, 0);
  assert.equal(olderOffers.unavailable.length, 0);
  assert.equal(handoffOffersPermitAgent(olderOffers, 'm1', 'a1'), true);
  assert.equal(handoffOffersPermitAgent(olderOffers, 'm1', 'a2'), false);

  // Full offers + unavailable rows
  const fullOffers = parseInboxHandoffOffers({
    item: {
      id: 'item-2',
      handoff: {
        targets: [{ machine_id: 'm1', session_id: 'a1' }],
        more: 3,
        conversations: [
          { machine_id: 'm1', session_id: 'chat-7', title: 'Topic 7', active_at: '2026-12-17T10:00:00Z' }
        ],
        more_conversations: 2
      },
      handoff_unavailable: [
        { machine_id: 'm1', session_id: 'chat-8', title: 'Old chat', reason: 'archived' },
        { machine_id: 'm1', session_id: 'chat-9', title: 'Stopped chat' }
      ]
    }
  });
  assert.equal(fullOffers.conversations.length, 1);
  assert.equal(fullOffers.unavailable.length, 2);
  assert.equal(fullOffers.unavailable[0].reason, 'archived');
  assert.equal(fullOffers.unavailable[1].reason, 'unknown');
  assert.equal(handoffUnavailableLabelKey('archived'), 'inbox_handoff_reason_archived');
  assert.equal(handoffUnavailableLabelKey('stopped'), 'inbox_handoff_reason_stopped');
  assert.equal(handoffUnavailableLabelKey('read_only'), 'inbox_handoff_reason_read_only');
  assert.equal(handoffUnavailableLabelKey('unknown'), 'inbox_handoff_reason_unavailable');
});

test('Wave 53 Pillar A: agent availability stops, resumable idle, owner isolation, pin order & blocked-duplicate wins', () => {
  const offers = parseInboxHandoffOffers({
    handoff: { targets: [{ machine_id: 'm1', session_id: 's-ok' }], more: 0 }
  });
  const m1 = { id: 'm1', title: 'Mac Studio', manager: 'mgr-1', online: true };

  // Resumable idle-retired session stays eligible (capabilities_terminal false, no stop_cause)
  const resumable = evaluateAgentHandoffDestination(
    { machine_id: 'm1', session_id: 's-ok', manager: 'mgr-1', title: 'Worker 1', stopped: true, capabilities_terminal: false, capabilities_read: true, capabilities_send: true, updated_at: '2026-12-17T08:00:00Z' },
    m1, 'mgr-1', 'mgr-1', offers
  );
  assert.ok(resumable);
  assert.equal(resumable.reason, '');

  // Explicit stop_cause makes row visible (if readable) with stopped explanation
  const stoppedCause = evaluateAgentHandoffDestination(
    { machine_id: 'm1', session_id: 's-stop', manager: 'mgr-1', title: 'Stopped', capabilities_stop_cause: 'resume_failed', capabilities_read: true, capabilities_send: true },
    m1, 'mgr-1', 'mgr-1', offers
  );
  assert.equal(stoppedCause?.reason, 'stopped');

  // Unreadable or other-assistant targets are excluded completely
  assert.equal(
    evaluateAgentHandoffDestination(
      { machine_id: 'm1', session_id: 's-unreadable', manager: 'mgr-1', capabilities_read: false },
      m1, 'mgr-1', 'mgr-1', offers
    ),
    null
  );
  assert.equal(
    evaluateAgentHandoffDestination(
      { machine_id: 'm1', session_id: 's-other', manager: 'mgr-2', capabilities_read: true, capabilities_send: true },
      m1, 'mgr-1', 'mgr-1', offers
    ),
    null
  );
  assert.equal(resolveHandoffOwner('', 'mgr-default'), 'mgr-default');
  assert.equal(resolveHandoffOwner('mgr-explicit', 'mgr-default'), 'mgr-explicit');

  // Ordering: blocked duplicate ALWAYS wins over writable duplicate; pins lead in pin order; 5-row preview + More + offered-only search
  const ordered = orderInboxHandoffDestinations(
    [
      { kind: 'conversation', machine_id: 'm1', session_id: 'c1', title: 'Chat 1', active_at: '2026-12-17T09:00:00Z', reason: '', pinned: false, machine_title: '', hit_snippet: '' },
      { kind: 'conversation', machine_id: 'm1', session_id: 'c2', title: 'Chat 2 (archived)', active_at: '2026-12-17T09:05:00Z', reason: 'archived', pinned: false, machine_title: '', hit_snippet: '' },
      { kind: 'conversation', machine_id: 'm1', session_id: 'c2', title: 'Chat 2', active_at: '2026-12-17T10:00:00Z', reason: '', pinned: false, machine_title: '', hit_snippet: '' },
      { kind: 'conversation', machine_id: 'm1', session_id: 'c3', title: 'Chat 3', active_at: '2026-12-17T07:00:00Z', reason: '', pinned: false, machine_title: '', hit_snippet: '' },
      { kind: 'conversation', machine_id: 'm1', session_id: 'c4', title: 'Chat 4', active_at: '2026-12-17T06:00:00Z', reason: '', pinned: false, machine_title: '', hit_snippet: '' },
      { kind: 'conversation', machine_id: 'm1', session_id: 'c5', title: 'Chat 5', active_at: '2026-12-17T05:00:00Z', reason: '', pinned: false, machine_title: '', hit_snippet: '' },
      { kind: 'conversation', machine_id: 'm1', session_id: 'c6', title: 'Chat 6', active_at: '2026-12-17T04:00:00Z', reason: '', pinned: false, machine_title: '', hit_snippet: '' },
      { kind: 'conversation', machine_id: 'm1', session_id: 'c7', title: 'Topic 7', active_at: '2026-12-17T03:00:00Z', reason: '', pinned: false, machine_title: '', hit_snippet: '' }
    ],
    ['c7', 'c2'],
    (d) => d.session_id
  );
  // c7 is pinned first, c2 is pinned second AND keeps blocked reason='archived'!
  assert.equal(ordered[0].session_id, 'c7');
  assert.equal(ordered[1].session_id, 'c2');
  assert.equal(ordered[1].reason, 'archived');

  const preview5 = listInboxHandoffDestinations(ordered, false);
  assert.equal(preview5.length, 5);
  assert.deepEqual(preview5.map((r) => r.session_id), ['c7', 'c2', 'c1', 'c3', 'c4']);

  const moreRest = listInboxHandoffDestinations(ordered, true);
  assert.deepEqual(moreRest.map((r) => r.session_id), ['c5', 'c6']);

  // Search hit NEVER grants access to an unoffered conversation (Topic 8 excluded; Topic 7 matched with hit snippet)
  const searchMatched = listInboxHandoffDestinations(ordered, true, 'topic', [
    { machine_id: 'm1', session_id: 'c7', snippet: '...found in Topic 7...', archived: false },
    { machine_id: 'm1', session_id: 'c8-unoffered', snippet: '...Topic 8 leak...', archived: false }
  ]);
  assert.equal(searchMatched.length, 1);
  assert.equal(searchMatched[0].session_id, 'c7');
  assert.equal(searchMatched[0].hit_snippet, '...found in Topic 7...');
});

test('Wave 53 Pillar A: per-assistant source memory (limit 200), failed restore explicit choice, and queue/receipt/retry', () => {
  const mutes = [
    { tag: 'sender', value: 'alice@example.test' },
    { tag: 'repo', value: 'nwverse/persona' }
  ];
  assert.equal(inboxHandoffSourceKey('github', mutes, ''), 'github|repo:nwverse/persona');
  assert.equal(inboxHandoffSourceKey('github', mutes, 'work'), 'work\u0000github|repo:nwverse/persona');

  const convTarget = { kind: 'conversation', machine_id: 'm1', session_id: 'chat-7', title: 'Topic 7' };
  const storedConv = formatStoredHandoffTarget(convTarget);
  assert.equal(storedConv, 'conversation:m1/chat-7');
  assert.deepEqual(parseStoredHandoffTarget(storedConv), { kind: 'conversation', machine_id: 'm1', session_id: 'chat-7', title: '' });

  // Memory limit capped at 200 with newest first
  let mem = [];
  for (let i = 0; i < 205; i++) {
    mem = rememberHandoffMemory(mem, 'github|repo:r' + i, 'conversation:m1/c' + i);
  }
  assert.equal(mem.length, INBOX_HANDOFF_MEMORY_LIMIT);
  assert.equal(mem[0].source, 'github|repo:r204');

  // Legacy bare key readable ONLY by default assistant
  const legacyMem = [{ source: 'github|repo:nwverse/persona', target: 'conversation:m1/chat-7' }];
  assert.equal(recallHandoffMemory(legacyMem, 'github', mutes, '', true), 'conversation:m1/chat-7');
  assert.equal(recallHandoffMemory(legacyMem, 'github', mutes, 'other', false), null);

  // Damaged memory refuses silent default & asks explicit choice
  assert.equal(parseHandoffMemoryEntries('{bad json').ok, false);
  const damagedResolution = resolveRememberedHandoffTarget(null, true, [], []);
  assert.equal(damagedResolution.target, null);
  assert.equal(damagedResolution.requiresExplicitChoice, true);

  // Gone remembered conversation MUST NOT silently fall back to Main chat
  const goneConvRes = resolveRememberedHandoffTarget('conversation:m1/missing', false, [], []);
  assert.equal(goneConvRes.target, null);
  assert.equal(goneConvRes.gone, true);
  assert.equal(goneConvRes.requiresExplicitChoice, true);

  // Blocked remembered conversation explains why & requires explicit choice
  const archivedRes = resolveRememberedHandoffTarget(
    'conversation:m1/c-arch',
    false,
    [],
    [],
    [{ kind: 'conversation', machine_id: 'm1', session_id: 'c-arch', title: 'Arch', active_at: '', reason: 'archived', pinned: false, machine_title: '', hit_snippet: '' }]
  );
  assert.equal(archivedRes.target, null);
  assert.equal(archivedRes.requiresExplicitChoice, true);
  assert.equal(archivedRes.reasonKey, 'inbox_handoff_reason_archived');

  // Sticky client ID & mismatched receipt rejection
  const tracker = new InboxHandoffPendingRetryTracker();
  let seq = 1;
  const nextId = () => 'id-' + (seq++);
  const id1 = tracker.clientIdFor('item-1', 'Check this', convTarget, 'Full msg', 'v1', nextId);
  tracker.markUncertain(id1);
  assert.equal(tracker.isUncertain('item-1', 'Check this', convTarget), true);
  // Exact same retry keeps id1
  assert.equal(tracker.clientIdFor('item-1', 'Check this', convTarget, 'Full msg', 'v1', nextId), id1);
  // Switching destination mints a fresh ID
  const id2 = tracker.clientIdFor('item-1', 'Check this', { kind: 'main', machine_id: '', session_id: '', title: '' }, 'Full msg', 'v1', nextId);
  assert.notEqual(id2, id1);

  const qReq = buildInboxHandoffQueueRequest({ target: convTarget, text: 'Run checks', version: 'v2', markDone: true, clientId: 'cid-1' });
  const wire = serializeInboxHandoffQueueRequest(qReq);
  assert.equal(wire['mark_done'], true);
  assert.deepEqual(wire['session'], { machine_id: 'm1', session_id: 'chat-7' });

  const goodReceipt = parseInboxHandoffReceipt({
    operation_id: 'cid-1',
    state: 'done',
    session: { machine_id: 'm1', session_id: 'chat-7' },
    target: { machine_id: 'm1', session_id: 'chat-7' }
  });
  assert.ok(goodReceipt);
  assert.equal(inboxHandoffReceiptMatches(goodReceipt, qReq), true);

  const mismatchReceipt = parseInboxHandoffReceipt({
    operation_id: 'cid-1',
    state: 'done',
    session: { machine_id: 'm1', session_id: 'wrong-chat' }
  });
  assert.equal(inboxHandoffReceiptMatches(mismatchReceipt, qReq), false);
});

// ---------------------------------------------------------------------------
// Pillar B: Task Stage Evidence & Parallel Review Outcomes (#33956)
// ---------------------------------------------------------------------------

test('Wave 53 Pillar B: workflow stages, parallel seat evidence, rework matching & TasksKernel wire', () => {
  assert.equal(rolePipelinePath('todo 1'), '/api/v1/todos/todo%201/pipeline');
  assert.equal(buildCoreTaskPipelineRequest('todo-1', 'mgr-a').path, '/api/v1/todos/todo-1/pipeline');

  const rawPipeline = {
    pipeline: {
      todo_id: 'todo-1',
      title: 'Harden inbox handoff',
      max_rework_rounds: 3,
      state: 'rework',
      current: 2,
      rework_rounds: 1,
      stages: [
        { id: 's0', kind: 'investigate', role: '@architect', readonly: true },
        { id: 's1', kind: 'implement', role: '@developer', worktree: true },
        {
          id: 's2',
          kind: 'review',
          role: '@security-reviewer',
          parallel_roles: ['@security-reviewer', '@quality-reviewer'],
          verify_seats: [
            { role: '@security-reviewer', state: 'passed', head: 'deadbeef1234', summary: 'Auth OK' },
            { role: '@quality-reviewer', state: 'changes', head: 'deadbeef1234', summary: 'Add edge test', findings: ['Missing null memory test'] }
          ]
        }
      ],
      attempts: [
        { stage_index: 0, role: '@architect', kind: 'receipt', round: 1, head: 'deadbeef1234', summary: 'Mapped files', accepted: true, at: '2026-12-17T08:00:00Z' },
        { stage_index: 1, role: '@developer', kind: 'receipt', round: 1, head: '111111', artifact_ref: 'docs/plan.md', verdict: 'pass', summary: 'Round 1 impl', accepted: true, at: '2026-12-17T08:10:00Z' },
        { stage_index: 1, role: '@developer', kind: 'receipt', round: 2, head: 'deadbeef1234', artifact_ref: 'docs/plan.md', verdict: 'pass', summary: 'Round 2 impl', accepted: true, at: '2026-12-17T08:20:00Z' }
      ],
      reworks: [
        { from_stage: 2, to_stage: 1, round: 1, head: '111111', summary: 'Sent back to implement', findings: ['Missing unit test'], at: '2026-12-17T08:15:00Z' }
      ],
      stage_heads: ['deadbeef1234', 'deadbeef1234'],
      stage_sessions: [{ stage_index: 2, machine_id: 'm1', session_id: 'rev-sess-1' }],
      updated_at: '2026-12-17T08:25:00Z',
      created_at: '2026-12-17T07:55:00Z',
      revision: 4
    }
  };

  const doc = parseRolePipelineDocument(rawPipeline);
  assert.ok(doc);
  assert.equal(doc.stages.length, 3);

  const summary = parseRolePipelineSummary({
    state: 'rework',
    current: 2,
    total: 3,
    rework_rounds: 1,
    max_rework_rounds: 3,
    updated_at: '2026-12-17T08:25:00Z',
    stages: [
      { id: 's0', kind: 'investigate', role: '@architect', done: true, current: false, sent_back: false },
      { id: 's1', kind: 'implement', role: '@developer', done: true, current: false, sent_back: false },
      {
        id: 's2',
        kind: 'review',
        role: '@security-reviewer',
        done: false,
        current: true,
        sent_back: false,
        verify_seats: [
          { role: '@security-reviewer', state: 'passed' },
          { role: '@quality-reviewer', state: 'changes' }
        ]
      }
    ]
  });
  assert.ok(summary);
  assert.ok(matchingRolePipelineSummary(doc, summary));
  assert.equal(canShowPipelineStageDone(summary, 0), true);
  assert.equal(canShowPipelineStageDone(summary, 2), false);
  assert.deepEqual(computeRolePipelineProgress(doc, summary), { done: 2, total: 3 });

  // Stale/mismatched snapshot must never mix
  const mismatchedSummary = parseRolePipelineSummary({ ...summary, updated_at: '2026-12-17T00:00:00Z' });
  assert.equal(matchingRolePipelineSummary(doc, mismatchedSummary), undefined);

  const grp = computeParallelGroupProgress(doc.stages[2]);
  assert.deepEqual(grp, { ended: 2, total: 2, head: 'deadbeef1234', shortHead: 'deadbeef12' });

  const stop = rolePipelineStopState('running', 'interrupted');
  assert.equal(stop, 'interrupted');
  assert.equal(rolePipelineStopState('completed', 'interrupted'), undefined);

  const rows = buildRolePipelineWorkflowRows(doc, summary, undefined);
  // s0 (1 row), s1 (1 row), s2 has 2 parallel seats + 1 summary row => 5 rows total
  assert.equal(rows.length, 5);
  assert.equal(rows[2].roleTitle, '@security-reviewer');
  assert.equal(rows[3].roleTitle, '@quality-reviewer');
  assert.equal(rows[4].titleKey, 'workflow_review_summary');

  const implDetail = projectRolePipelineRowDetail(rows[1], doc);
  assert.equal(implDetail.latestAttempt?.round, 2);
  assert.equal(implDetail.latestAttempt?.summary, 'Round 2 impl');
  assert.equal(implDetail.priorAttempts.length, 1);
  assert.equal(implDetail.priorAttempts[0].round, 1);

  const parallelSummaryDetail = projectRolePipelineRowDetail(rows[4], doc);
  assert.equal(parallelSummaryDetail.reworkPackets.length, 1);
  assert.equal(parallelSummaryDetail.reworkPackets[0].findings[0], 'Missing unit test');

  assert.equal(rolePipelineReceiptVerdictKey(doc.attempts[1]), 'workflow_receipt_pass');
  assert.equal(rolePipelineReceiptVerdictKey({ ...doc.attempts[1], accepted: false }), 'workflow_receipt_refused');

  // Verify TasksKernel parses role_pipeline on summary and detail
  const parsedList = parseCoreTasksListResponse({
    tasks: [{ id: 'todo-1', manager: 'mgr-a', title: 'Harden', phase: 'working', updated_at: '2026-12-17T08:25:00Z', role_pipeline: { state: 'rework', current: 2, total: 3, stages: [], updated_at: '2026-12-17T08:25:00Z' } }],
    counts: { open: 1, closed: 0, needs_you: 0 }
  });
  assert.equal(parsedList.tasks[0].role_pipeline?.total, 3);

  const parsedDetail = parseCoreTaskDetailResponse({
    task: {
      id: 'todo-1',
      manager: 'mgr-a',
      title: 'Harden',
      phase: 'working',
      role_pipeline: { state: 'rework', current: 2, total: 3, stages: [], updated_at: '2026-12-17T08:25:00Z' }
    }
  });
  assert.equal(parsedDetail?.task.role_pipeline?.state, 'rework');
});

// ---------------------------------------------------------------------------
// Pillar C: Aggregate Consecutive Internal Card Reviews (#33817, #33514)
// ---------------------------------------------------------------------------

test('Wave 53 Pillar C: internal card review parsing, positive closure, noop receipt & aggregation', () => {
  assert.deepEqual(
    parseInternalCardReviewText('@reviewer Card (GitHub) routed to you for a decision. Please approve.'),
    { source: 'GitHub' }
  );
  assert.deepEqual(
    parseInternalCardReviewText('请审核这张内部卡片（飞书审批）\n细节如下'),
    { source: '飞书审批' }
  );
  assert.deepEqual(
    parseInternalCardReviewText('この内部カード（メール）を審査してください'),
    { source: 'メール' }
  );
  assert.equal(parseInternalCardReviewText('Regular user question'), null);

  assert.equal(isNoopReviewReceipt({ id: 'r1', role: 'tool', kind: 'tool_result', text: '{"ok":true,"noop":true}' }), true);
  assert.equal(isNoopReviewReceipt({ id: 'r2', role: 'tool', kind: 'tool_result', text: '{"visibility":"silent"}' }), false);

  // Unresolved terminal tool (noop receipt) with earlier narration text -> must NOT close positively
  const unresolvedResults = new Map([
    ['t1', { id: 'tr1', role: 'tool', kind: 'tool_result', tool_use_id: 't1', seq: 12, text: '{"ok":true,"noop":true}' }]
  ]);
  assert.equal(
    evaluateInternalCardReviewClosure({
      live: false,
      turnContinues: false,
      emptyResponse: false,
      cut: false,
      hasAdjacentError: false,
      items: [
        { id: 'n1', role: 'assistant', kind: 'text', seq: 10, narration: true, text: 'Checking...' },
        { id: 'u1', role: 'assistant', kind: 'tool_use', seq: 11, tool_use_id: 't1', tool_name: 'supervision_finish' }
      ],
      resultsByToolId: unresolvedResults
    }),
    false
  );

  // Real answer strictly after global max seq of unresolved tool closes positively
  assert.equal(
    evaluateInternalCardReviewClosure({
      live: false,
      turnContinues: false,
      emptyResponse: false,
      cut: false,
      hasAdjacentError: false,
      items: [
        { id: 'u1', role: 'assistant', kind: 'tool_use', seq: 11, tool_use_id: 't1', tool_name: 'supervision_finish' },
        { id: 'a1', role: 'assistant', kind: 'text', seq: 15, text: 'Approved and posted summary.' }
      ],
      resultsByToolId: unresolvedResults
    }),
    true
  );

  // BackgroundActivity.splitBackgroundRounds rejects noop supervision_finish as silent closure
  const noopProj = splitBackgroundRounds([
    { id: 'm1', role: 'user', kind: 'text', ts: '2026-12-17T09:00:00Z', source: { kind: 'patrol', title: 'Review' }, text: 'Card (GitHub) routed to you for a decision.' },
    { id: 'u1', role: 'assistant', kind: 'tool_use', tool_use_id: 't1', tool_name: 'supervision_finish' },
    { id: 'r1', role: 'tool', kind: 'tool_result', tool_use_id: 't1', text: '{"ok":true,"noop":true}' }
  ], false, false);
  assert.equal(noopProj.rounds.length, 0);

  // Real silent supervision_finish populates internalCardReviewSource
  const okProj = splitBackgroundRounds([
    { id: 'm1', role: 'user', kind: 'text', ts: '2026-12-17T09:00:00Z', source: { kind: 'patrol', title: 'Review' }, text: 'Card (GitHub) routed to you for a decision.' },
    { id: 'u1', role: 'assistant', kind: 'tool_use', tool_use_id: 't1', tool_name: 'supervision_finish' },
    { id: 'r1', role: 'tool', kind: 'tool_result', tool_use_id: 't1', text: '{"visibility":"silent","summary":"Done"}' }
  ], false, false);
  assert.equal(okProj.rounds.length, 1);
  assert.equal(okProj.rounds[0].internalCardReviewSource, 'GitHub');

  // Aggregation: singleton stays standalone; >=2 consecutive clean reviews group; mixed vs same source summaries
  assert.deepEqual(distinctReviewSources([{ source: 'GitHub' }, { source: 'GitHub' }, { source: 'Feishu' }]), ['GitHub', 'Feishu']);
  assert.deepEqual(summarizeInternalReviewGroup(['GitHub', 'GitHub'], 3), { key: 'chat_review_group_same', count: 3, source: 'GitHub' });
  assert.deepEqual(summarizeInternalReviewGroup(['GitHub', 'Feishu'], 2), { key: 'chat_review_group_mixed', count: 2, source: '' });

  const grouped = aggregateConsecutiveInternalCardReviews(
    [
      { id: 's1', source: 'GitHub', completedClean: true },
      { id: 's2', source: 'GitHub', completedClean: true },
      { id: 's3', source: 'Feishu', completedClean: false },
      { id: 's4', source: 'Feishu', completedClean: true }
    ],
    new Set([1, 2])
  );
  // s1+s2 grouped, day 2 emitted AFTER group because next element s3 is not grouped, s3 standalone, s4 singleton standalone
  assert.equal(grouped.length, 4);
  assert.equal(grouped[0].kind, 'group');
  assert.equal(grouped[0].summary?.key, 'chat_review_group_same');
  assert.equal(grouped[1].kind, 'day');
  assert.equal(grouped[2].kind, 'single');
  assert.equal(grouped[3].kind, 'single');
});

// ---------------------------------------------------------------------------
// Static Checks: 4-Locale Parity, Missing Keys, ArkTS Strictness & Wiring
// ---------------------------------------------------------------------------

test('Wave 53 static checks: 4-locale parity, zero missing keys, ArkTS strictness, zero CJK comments & wiring', () => {
  const locales = ['base', 'en_US', 'zh_CN', 'ja_JP'];
  const stringJsonKeys = new Set(
    JSON.parse(readRepoFile('entry/src/main/resources/base/element/string.json')).string.map((e) => e.name)
  );
  const byLocale = {};
  for (const loc of locales) {
    const parsed = JSON.parse(readRepoFile(`entry/src/main/resources/${loc}/element/wave53_inbox_handoff_workflow_reviews.json`));
    byLocale[loc] = new Map(parsed.string.map((e) => [e.name, e.value]));
  }
  const baseKeys = Array.from(byLocale.base.keys()).sort();
  assert.ok(baseKeys.length >= 60);
  for (const loc of locales) {
    assert.deepEqual(Array.from(byLocale[loc].keys()).sort(), baseKeys, `Key mismatch in ${loc}`);
    for (const [k, v] of byLocale[loc]) {
      assert.ok(typeof v === 'string' && v.trim().length > 0, `Empty translation for ${loc}:${k}`);
    }
  }

  // Verify every new tr(...) / key literal in Wave 53 files exists in either Wave 53 JSON or base string.json
  const wave53KeyFiles = [
    'entry/src/main/ets/core/InboxHandoffDestinations.ts',
    'entry/src/main/ets/core/RolePipelineWorkflow.ts',
    'entry/src/main/ets/core/InternalCardReview.ts',
    'entry/src/main/ets/components/RolePipelineWorkflowCard.ets',
    'entry/src/main/ets/components/InboxHandoffDestinationPicker.ets',
    'entry/src/main/ets/components/InboxWorkspacePage.ets',
    'entry/src/main/ets/models/InboxWorkspace.ets'
  ];
  for (const file of wave53KeyFiles) {
    const text = readRepoFile(file);
    const matches = text.match(/'(?:inbox_handoff_[a-z0-9_]+|workflow_[a-z0-9_]+|chat_review_group_[a-z0-9_]+)'/g) || [];
    for (const raw of matches) {
      const k = raw.slice(1, -1);
      assert.ok(byLocale.base.has(k) || stringJsonKeys.has(k), `Missing i18n resource for ${k} in ${file}`);
    }
  }

  // Pure core TypeScript files must stay @kit-free and free of : any / : unknown
  for (const coreFile of [
    'entry/src/main/ets/core/InboxHandoffDestinations.ts',
    'entry/src/main/ets/core/RolePipelineWorkflow.ts',
    'entry/src/main/ets/core/InternalCardReview.ts'
  ]) {
    const src = readRepoFile(coreFile);
    assert.equal(/from\s+['"]@kit\./.test(src), false, `Forbidden @kit import in ${coreFile}`);
    assert.equal(/:\s*(any|unknown)\s*(?=[=,;)>|&\r\n])/.test(src), false, `Forbidden any/unknown in ${coreFile}`);
    assert.equal(/\bdelete\s+\w/.test(src), false, `Forbidden delete operator in ${coreFile}`);
  }

  // Zero CJK characters inside comments across all modified/added ArkTS files
  const allTouched = [
    ...wave53KeyFiles,
    'entry/src/main/ets/core/InboxActions.ts',
    'entry/src/main/ets/core/TasksKernel.ts',
    'entry/src/main/ets/core/BackgroundActivity.ts',
    'entry/src/main/ets/components/CoreTasksView.ets',
    'entry/src/main/ets/components/PhoneBackgroundActivity.ets',
    'entry/src/main/ets/models/DemoRepository.ets'
  ];
  for (const file of allTouched) {
    const src = readRepoFile(file);
    const lineComments = src.match(/\/\/[^\n]*/g) || [];
    for (const comment of lineComments) {
      if (comment.includes('i18n-ignore:')) continue;
      assert.equal(/[\u4e00-\u9fff\u3040-\u30ff]/.test(comment), false, `CJK comment in ${file}: ${comment}`);
    }
  }

  // Wiring assertions
  const demoSrc = readRepoFile('entry/src/main/ets/models/DemoRepository.ets');
  assert.ok(demoSrc.includes("query['handoff_conversations'] === 'all'"));
  assert.ok(demoSrc.includes('queueHandoffInbox'));
  assert.ok(demoSrc.includes("parts[1] === 'turns'"));
  assert.ok(demoSrc.includes("parts[2] === 'pipeline'"));

  const tasksViewSrc = readRepoFile('entry/src/main/ets/components/CoreTasksView.ets');
  assert.ok(tasksViewSrc.includes('RolePipelineWorkflowCard'));
  assert.ok(tasksViewSrc.includes('loadRolePipeline'));

  const bgSrc = readRepoFile('entry/src/main/ets/components/PhoneBackgroundActivity.ets');
  assert.ok(bgSrc.includes('summarizeInternalReviewGroup'));
  assert.ok(bgSrc.includes('reviewGroupRecord'));
});
