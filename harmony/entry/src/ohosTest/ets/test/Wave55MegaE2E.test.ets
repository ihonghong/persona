import { describe, expect, it } from '@ohos/hypium';
import {
  axisModel,
  isV17Chart,
  layoutBars,
  normalizeChartV17,
  parseHeaderThumbnail,
  usesRightAxis
} from '../../../main/ets/core/AssistantChartV17';
import {
  buildLandingGuardPayload,
  buildParkWatchAutoApprovePayload,
  isGovernanceGuardField,
  verifyLandingGuardEcho,
  verifyParkWatchAutoApproveEcho
} from '../../../main/ets/core/AutomationGovernanceGuards';
import {
  DEMO_V17_HEALTH_CHART_BLOCK
} from '../../../main/ets/core/DemoRichMediaFixtures';
import {
  parseExtensionUploadSpec,
  uploadFileExtension
} from '../../../main/ets/core/ExtensionPageUploads';
import {
  ExtensionSidePanelCoordinator,
  parseSidePanelPlaces,
  sidePanelPresentationMode
} from '../../../main/ets/core/ExtensionSidePanel';
import {
  evaluateStarterVoiceAvailability,
  buildCallFirstStartBody
} from '../../../main/ets/core/StarterCallCoordinator';
import {
  buildSwitchTokenSourcePayload,
  isLarkTokenSwitchAgain,
  parseLarkTokenSourceView
} from '../../../main/ets/core/LarkBotTokenSource';
import {
  indexReviewMarkdown,
  reviewParseFits
} from '../../../main/ets/core/ReviewMarkdownPages';
import { parseUrgentCallSettingsAnswer } from '../../../main/ets/core/UrgentCallSettings';
import {
  inboxHandoffPagePath,
  inboxHandoffQueuePath,
  parseInboxHandoffOffers
} from '../../../main/ets/core/InboxHandoffDestinations';
import {
  aggregateConsecutiveInternalCardReviews
} from '../../../main/ets/core/InternalCardReview';
import type { InternalCardReviewSegment } from '../../../main/ets/core/InternalCardReview';
import {
  buildRolePipelineWorkflowRows,
  parseRolePipelineDocument
} from '../../../main/ets/core/RolePipelineWorkflow';
import {
  findPRAuthReadFailure,
  githubAuthStatusFromConnector,
  parseCoreTaskDetailResponse
} from '../../../main/ets/core/TasksKernel';
import {
  buildCollabLarkChangePayload,
  parseCollabGroupList,
  parseCollabLarkSetting,
  parseCollabSetting
} from '../../../main/ets/core/CollabGroups';
import { parseMemoryDreamSource } from '../../../main/ets/core/MemoryDreaming';
import { DemoRepository } from '../../../main/ets/models/DemoRepository';
import {
  extractOwnerApprovalPhrase,
  interactionActionBatchView,
  interactionIsActionBatchExpired,
  interactionIsActionBatchProposal,
  interactionSessionAllowance
} from '../../../main/ets/models/InteractionDecision';
import { Decision, Wire } from '../../../main/ets/models/Wire';

export default function wave55MegaE2ETests(): void {
  describe('Wave55MegaE2E', (): void => {
    it('wave46_v17_dual_axis_chart_and_v16_header_thumbnail', 0, (): void => {
      const sections = Wire.rows(DEMO_V17_HEALTH_CHART_BLOCK, 'sections');
      expect(sections.length).assertEqual(1);
      const items = Wire.rows(sections[0], 'items');
      expect(items.length).assertEqual(2);

      const thumb = parseHeaderThumbnail(items[0]);
      expect(thumb !== undefined).assertTrue();
      expect(thumb!.path).assertEqual('/demo/ReleaseDesk/preview-card.png');
      expect(thumb!.aspect).assertEqual('wide');

      expect(isV17Chart(items[1])).assertTrue();
      const chart = normalizeChartV17(items[1]);
      expect(chart.series.length).assertEqual(2);
      expect(usesRightAxis(chart)).assertTrue();
      expect(axisModel(chart, 'left').ticks.length >= 2).assertTrue();
      expect(axisModel(chart, 'right').ticks.length >= 2).assertTrue();
      expect(layoutBars(chart).length).assertEqual(1);
    });

    it('wave47_automation_governance_guards', 0, (): void => {
      expect(isGovernanceGuardField('accept_goal_landing_check')).assertTrue();
      expect(isGovernanceGuardField('agent_tasks')).assertFalse();

      const watchPayload = buildParkWatchAutoApprovePayload(true);
      expect(watchPayload['park_watch_auto_approve'] === true).assertTrue();
      const watchEcho = Wire.payload(['park_watch_auto_approve', 'manager'], [true, 'demo']);
      expect(verifyParkWatchAutoApproveEcho(watchEcho, 'demo', true)).assertTrue();

      const landingPayload = buildLandingGuardPayload('handoff_requires_structure', true);
      expect(landingPayload['handoff_requires_structure'] === true).assertTrue();
      const landingEcho = Wire.payload(['handoff_requires_structure', 'manager'], [true, 'demo']);
      expect(verifyLandingGuardEcho(landingEcho, 'handoff_requires_structure', 'demo', true)).assertTrue();
    });

    it('wave48_extension_uploads_and_side_panel', 0, (): void => {
      const spec = parseExtensionUploadSpec({
        max_bytes: 5242880,
        accept: ['.png', '.pdf'],
        multiple: true
      });
      expect(spec !== undefined).assertTrue();
      expect(uploadFileExtension('report.PDF')).assertEqual('.pdf');
      expect(sidePanelPresentationMode(960)).assertEqual('split');
      expect(sidePanelPresentationMode(390)).assertEqual('sheet');

      const places = parseSidePanelPlaces(
        [{ id: 'panel-1', extension: 'ext-demo', placement: 'side_panel', title: 'Preview Panel' }],
        'owner-1'
      );
      expect(places.length).assertEqual(1);
      const coord = new ExtensionSidePanelCoordinator();
      coord.reconcilePlaces(places, 'owner-1');
      expect(coord.openPlace(places[0])).assertTrue();
    });

    it('wave49_52_starter_call_and_urgent_duplex_demo', 0, async (): Promise<void> => {
      const avail = evaluateStarterVoiceAvailability({
        hubConnected: true,
        demo: false,
        starting: false,
        hasSetupGate: false,
        activeVoiceLabel: '',
        activeUrgentCall: false,
        requiresProtocol2: true,
        extensionId: 'voice-ext',
        protocol: 2,
        voiceStatus: 'voice_ready',
        callsOfferPresent: true
      });
      expect(avail.kind).assertEqual('available');
      expect(avail.canStart).assertTrue();
      const body = buildCallFirstStartBody({ main: true, machineId: 'demo-mac' });
      expect(body['main'] === true).assertTrue();
      expect(body['machine_id']).assertEqual('demo-mac');
      expect(body['prompt']).assertEqual('');

      const repo = new DemoRepository();
      const urgentRaw = await repo.call('/api/v1/assistant/urgent-call', 'GET');
      const parsed = parseUrgentCallSettingsAnswer(urgentRaw);
      expect(parsed !== undefined).assertTrue();

      const callsRaw = await repo.call('/api/v1/assistant/calls?conversation=demo-agent-review', 'GET');
      expect(Array.isArray(callsRaw['calls'])).assertTrue();
    });

    it('wave50_51_lark_bot_token_source_and_review_markdown', 0, (): void => {
      const view = parseLarkTokenSourceView(Wire.payload(
        ['token_source', 'token_provider', 'token_providers'],
        ['extension', 'feishu-ext', [Wire.payload(['id', 'name', 'extension'], ['feishu-ext', 'Feishu Ext', 'feishu-ext'])]]
      ));
      expect(view.source).assertEqual('extension');
      expect(view.provider).assertEqual('feishu-ext');
      const payload = buildSwitchTokenSourcePayload('feishu-ext', 'cli_demo', 'feishu');
      expect(payload !== null).assertTrue();
      expect(payload!['provider']).assertEqual('feishu-ext');
      expect(payload!['app_id']).assertEqual('cli_demo');
      expect(isLarkTokenSwitchAgain(view, 'feishu-ext')).assertTrue();

      const md = '# Title\n\n- Alpha\n- Beta\n';
      expect(reviewParseFits(md)).assertTrue();
      expect(indexReviewMarkdown(md).length >= 1).assertTrue();
    });

    it('wave53_inbox_handoff_role_pipeline_and_internal_reviews', 0, async (): Promise<void> => {
      const repo = new DemoRepository();
      const offerRaw = await repo.call(inboxHandoffPagePath('demo-inbox-github'), 'GET');
      const offers = parseInboxHandoffOffers(offerRaw);
      expect(offers.conversations.length >= 1).assertTrue();

      const queued = await repo.call(
        inboxHandoffQueuePath('demo-inbox-github'),
        'POST',
        Wire.payload(
          ['text', 'session', 'client_id'],
          ['Follow up on CI check', Wire.payload(['machine_id', 'session_id'], ['demo-mac', 'demo-agent-review']), 'w55-e2e-1']
        )
      );
      expect(Wire.text(queued, 'state')).assertEqual('done');

      const detailRaw = await repo.call('/api/v1/tasks/demo-todo-release', 'GET');
      const parsedTask = parseCoreTaskDetailResponse(detailRaw);
      expect(parsedTask?.task.role_pipeline !== undefined).assertTrue();

      const pipeRaw = await repo.call('/api/v1/todos/demo-todo-release/pipeline', 'GET');
      const doc = parseRolePipelineDocument(pipeRaw);
      expect(doc !== undefined).assertTrue();
      const rows = buildRolePipelineWorkflowRows(doc!, parsedTask?.task.role_pipeline);
      expect(rows.length).assertEqual(5);

      const segs: InternalCardReviewSegment[] = [
        { id: 'r1', source: 'GitHub', completedClean: true },
        { id: 'r2', source: 'GitHub', completedClean: true }
      ];
      const grouped = aggregateConsecutiveInternalCardReviews(segs);
      expect(grouped.length).assertEqual(1);
      expect(grouped[0].kind).assertEqual('group');
    });

    it('wave54_delivery_verification_github_auth_and_collab_groups', 0, async (): Promise<void> => {
      const repo = new DemoRepository();
      const docsRaw = await repo.call('/api/v1/tasks/demo-todo-docs', 'GET');
      const parsedDocs = parseCoreTaskDetailResponse(docsRaw);
      expect(parsedDocs?.task.delivery_gate).assertEqual('merged');

      const failure = findPRAuthReadFailure({
        phase: parsedDocs?.task.phase,
        delivery_gate: parsedDocs?.task.delivery_gate,
        delivery_verification: parsedDocs?.task.delivery_verification
      });
      expect(failure !== null).assertTrue();
      expect(failure!.urls[0]).assertEqual('https://github.com/example/releasedesk/pull/142');

      const ghAuth = await repo.call('/api/v1/connectors/github/auth', 'GET');
      const ghStatus = githubAuthStatusFromConnector(ghAuth);
      expect(ghStatus?.state).assertEqual('missing');

      const collabSet = parseCollabSetting(await repo.call('/api/v1/settings/collab', 'GET'));
      expect(collabSet?.enabled).assertTrue();

      const approved = parseCollabLarkSetting(
        await repo.call('/api/v1/settings/collab/lark', 'PUT', buildCollabLarkChangePayload('approve_request', 'req-demo-1'))
      );
      expect(approved?.requests?.length).assertEqual(0);
      expect(approved?.bindings?.length).assertEqual(2);

      const groups = parseCollabGroupList(await repo.call('/api/v1/collab/groups', 'GET'));
      expect(groups.length).assertEqual(2);
    });

    it('wave54_action_batch_lark_approval_in_demo', 0, async (): Promise<void> => {
      const repo = new DemoRepository();
      const openResp = await repo.call('/api/v1/interactions?status=open', 'GET');
      const rows = Wire.rows(openResp, 'interactions');
      expect(rows.length >= 2).assertTrue();
      expect(Wire.text(rows[0], 'id')).assertEqual('demo-plan-review');

      const batchRow = rows.find((r: Record<string, Object>) => Wire.text(r, 'id') === 'demo-action-batch-lark-1');
      expect(batchRow !== undefined).assertTrue();
      const ixObj = Wire.object(batchRow!, 'interaction');
      expect(extractOwnerApprovalPhrase(ixObj)).assertEqual('');

      const dec = new Decision();
      dec.id = 'demo-action-batch-lark-1';
      dec.kind = 'permission';
      dec.session = 'demo-agent-changelog';
      dec.prompt = Wire.text(ixObj, 'summary');
      dec.raw = JSON.stringify(ixObj);

      expect(interactionIsActionBatchProposal(dec)).assertTrue();
      expect(interactionSessionAllowance(dec)).assertFalse();
      const view = interactionActionBatchView(dec, Date.now());
      expect(view !== undefined).assertTrue();
      expect(view!.itemCount).assertEqual(2);
      expect(interactionIsActionBatchExpired(dec, Date.now())).assertFalse();
      expect(interactionIsActionBatchExpired(dec, Date.parse('2099-01-01T00:00:00Z'))).assertTrue();
    });

    it('wave55_memory_dream_history_and_undo_in_demo', 0, async (): Promise<void> => {
      const repo = new DemoRepository();
      const dreams = await repo.call('/api/v1/assistant/memory/dreams', 'GET');
      const current = Wire.object(dreams, 'current');
      expect(Wire.text(current, 'state')).assertEqual('waiting');

      const last = Wire.object(dreams, 'last');
      expect(Wire.text(last, 'id')).assertEqual('dream-run-2');
      const change = Wire.object(last, 'change');
      const sources = Wire.rows(change, 'sources');
      expect(sources.length).assertEqual(1);

      const decodedSource = parseMemoryDreamSource(Wire.text(sources[0], 'href'));
      expect(decodedSource !== undefined).assertTrue();
      expect(decodedSource!.machine).assertEqual('demo-mac');

      const undone = await repo.call('/api/v1/assistant/memory/dreams/dream-run-2/undo', 'POST');
      const undoneLast = Wire.object(undone, 'last');
      expect(Wire.text(Wire.object(undoneLast, 'change'), 'undo')).assertEqual('undone');

      let conflictCaught = false;
      try {
        await repo.call('/api/v1/assistant/memory/dreams/dream-run-2/undo', 'POST');
      } catch (_) {
        conflictCaught = true;
      }
      expect(conflictCaught).assertTrue();
    });

    it('wave55_labeled_task_deliverables_and_main_v17_showcase', 0, async (): Promise<void> => {
      const repo = new DemoRepository();
      const releaseRaw = await repo.call('/api/v1/tasks/demo-todo-release', 'GET');
      const releaseParsed = parseCoreTaskDetailResponse(releaseRaw);
      expect(releaseParsed !== undefined).assertTrue();
      const deliverables = releaseParsed!.deliverableLinks || [];
      expect(deliverables.length).assertEqual(3);
      expect(deliverables[0].label).assertEqual('Release Desk Preview');
      expect(deliverables[1].label).assertEqual('Wave 54 Verification Report');
      expect(deliverables[2].label).assertEqual('HarmonyOS Parity Diff');

      const assistant = await repo.call('/api/v1/assistant', 'GET');
      const mainId = Wire.text(assistant, 'main');
      const itemsRaw = await repo.call('/api/v1/sessions/demo-mac/' + encodeURIComponent(mainId) + '/items', 'GET');
      const items = Wire.rows(itemsRaw, 'items');
      expect(items.length >= 4).assertTrue();
      expect(Wire.text(items[3], 'text').includes('Weekly Steps & Resting HR')).assertTrue();
    });
  });
}
