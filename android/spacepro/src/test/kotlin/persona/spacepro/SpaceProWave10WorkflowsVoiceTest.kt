package persona.spacepro

import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.test.StandardTestDispatcher
import kotlinx.coroutines.test.TestScope
import kotlinx.coroutines.test.advanceUntilIdle
import kotlinx.coroutines.test.runTest
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.buildJsonArray
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.HubScope
import persona.core.contracts.Machine
import persona.core.contracts.SecondOpinionKind
import persona.core.contracts.SecondOpinionOutcome
import persona.core.contracts.SecondOpinionRequest
import persona.core.contracts.SecondOpinionResponse
import persona.core.contracts.SecondOpinionStatus
import persona.core.contracts.Session
import persona.core.contracts.SessionReviewRequest
import persona.core.contracts.SessionReviewStartResponse
import persona.core.contracts.SessionReviewStateResponse
import persona.core.contracts.FeedItem
import persona.core.contracts.FeedResponse
import persona.core.contracts.TaskPlan
import persona.core.contracts.Todo
import persona.core.contracts.TodoAsk
import persona.core.contracts.TodoDue
import persona.core.contracts.generated.TodoDecisionOption
import persona.core.contracts.api.AskAnswer
import persona.core.contracts.api.InboxAssistantTransport
import persona.core.contracts.api.KnowledgeKind
import persona.core.contracts.api.MessageRequest
import persona.core.contracts.api.MessageTransport
import persona.core.contracts.api.MessageTransportResult
import persona.core.contracts.api.ReviewApi
import persona.core.contracts.api.TaskAnswerDelivery
import persona.core.contracts.api.TaskAnswerOutcome
import persona.core.contracts.api.TasksApi
import persona.core.contracts.api.UsageAgentShare
import persona.core.contracts.api.UsageDay
import persona.core.contracts.api.UsageHours
import persona.core.contracts.api.UsageProject
import persona.core.contracts.api.UsageProjectRange
import persona.core.contracts.api.UsageProjects
import persona.core.contracts.api.UsageTokens
import persona.spacepro.state.HubParitySnapshot
import persona.spacepro.state.InboxItemSummary
import persona.spacepro.state.SpatialAppController
import persona.spacepro.state.SpatialKnowledgeFilesModel
import persona.spacepro.state.SpatialParityCodecs
import persona.spacepro.state.TokenUsageSummary
import persona.spacepro.state.buildAgentTree
import persona.spacepro.ui.SpatialAgentsGrouping
import persona.spacepro.ui.SpatialUsageExtensionsModel
import persona.spacepro.ui.UsageWorkbenchRange
import android.content.Context
import android.content.ContextWrapper
import persona.spacepro.voice.SpaceProVoiceEngine
import persona.spacepro.voice.VoiceAudioFocusBridge
import persona.spacepro.voice.VoiceAudioRouteDiagnostics

@OptIn(ExperimentalCoroutinesApi::class)
class SpaceProWave10WorkflowsVoiceTest {

    // -------------------------------------------------------------------------
    // 1. Wave 6 Review Hardening (Usage Math, Period KPIs, Special Kinds)
    // -------------------------------------------------------------------------

    @Test
    fun zeroFilledUsageHistoryIsDetectedAsEmptyAndCacheHitUsesPromptTokenDenominator() {
        val zeroDays = (1..30).map { day ->
            UsageDay(date = "2026-12-${day.toString().padStart(2, '0')}")
        }
        val emptySummary = SpatialParityCodecs.summarizeTokenUsage(zeroDays)
        val vm = SpatialUsageExtensionsModel.summarizeUsage(emptySummary, UsageWorkbenchRange.Days7)
        assertFalse(vm.hasData)
        assertNull(vm.cacheHitPercentOrNull)
        assertNull(vm.cacheHitPercent7d)

        // Cache hit = cacheRead / (input + cacheWrite + cacheRead), strictly independent of output tokens
        assertEquals(60, SpatialUsageExtensionsModel.computeCacheHitPercent(input = 200, cacheWrite = 200, cacheRead = 600))
        assertNull(SpatialUsageExtensionsModel.computeCacheHitPercent(input = 0, cacheWrite = 0, cacheRead = 0))

        // KPI metadata remains anchored to fixed 7d / 30d windows across filter switches,
        // and displayedPeakDayTokens reflects strictly the displayed 14-day bars.
        val days30 = (1..30).map { d ->
            UsageDay(
                date = "2026-11-${d.toString().padStart(2, '0')}",
                input = if (d <= 10) 10_000L else 1_000L,
                cacheWrite = 0L,
                cacheRead = if (d >= 24) 3_000L else 0L, // 75% cache hit in last 7 days
                output = 5_000L,
                requests = 10,
            )
        }
        val summary = SpatialParityCodecs.summarizeTokenUsage(days30).copy(
            hourlyUsage = UsageHours(
                agents = listOf(UsageAgentShare(agent = "", input = 500L, requests = 2)),
            ),
            projectUsage = UsageProjects(
                ranges = listOf(
                    UsageProjectRange(
                        days = 7,
                        total = UsageTokens(input = 500L, cacheRead = 500L, output = 100L, requests = 4),
                        projects = listOf(
                            UsageProject(key = "home", kind = "home", name = "", tokens = UsageTokens(input = 500L)),
                            UsageProject(key = "assistant", kind = "assistant", name = "", tokens = UsageTokens(input = 500L)),
                        ),
                    ),
                ),
            ),
        )
        val vm7 = SpatialUsageExtensionsModel.summarizeUsage(summary, UsageWorkbenchRange.Days7)
        val vm30 = SpatialUsageExtensionsModel.summarizeUsage(summary, UsageWorkbenchRange.Days30)
        val vmProj = SpatialUsageExtensionsModel.summarizeUsage(summary, UsageWorkbenchRange.Projects)

        assertTrue(vm7.hasData)
        assertEquals(75, vm7.cacheHitPercent7d)
        assertEquals(75, vm30.cacheHitPercent7d)
        assertEquals(300, vm7.requests30d)
        assertEquals(300, vm30.requests30d)
        // Day 1..10 had 15,000 total (outside latest 14 bars), latest 14 bars max is 9,000
        assertEquals(15_000L, vm30.peakDayTokens)
        assertEquals(9_000L, vm30.displayedPeakDayTokens)
        // Projects view aligns totals with selected project range (7 days, 1,100 tokens)
        assertEquals(7, vmProj.projectWindowDays)
        assertEquals(1_100L, vmProj.totalTokens)
        assertEquals(4, vmProj.totalRequests)
        // Historical agent & special project kinds carry localized kind hints
        assertEquals(SpatialUsageExtensionsModel.AGENT_HISTORICAL_KIND, vm7.agentShares.first().specialKind)
        assertEquals("home", vmProj.projectShares[0].specialKind)
        assertEquals("assistant", vmProj.projectShares[1].specialKind)
    }

    // -------------------------------------------------------------------------
    // 2. Wave 7 & Wave 9 Review Hardening (KnowledgeHit IDs & Branch Keys)
    // -------------------------------------------------------------------------

    @Test
    fun knowledgeHitParserMatchesContractAndAgentTreeKeysStayUniqueAcrossBranches() {
        assertEquals(KnowledgeKind.Docs to "design-42", SpatialKnowledgeFilesModel.parseHitTarget("docs/design-42.json"))
        assertEquals(KnowledgeKind.Projects to "notes.md", SpatialKnowledgeFilesModel.parseHitTarget("projects/notes.md/summary.md"))
        assertNull(SpatialKnowledgeFilesModel.parseHitTarget("projects/../secret/summary.md"))

        val m1 = Machine(id = "m1", name = "Studio", online = true)
        val sameCwdDifferentBranches = listOf(
            Session(machineId = "m1", sessionId = "s1", title = "A", cwd = "/code/persona", branch = "main", status = "working"),
            Session(machineId = "m1", sessionId = "s2", title = "B", cwd = "/code/persona", branch = "feat/wave10", status = "idle"),
        )
        val sections = SpatialAgentsGrouping.buildSections(buildAgentTree(listOf(m1), sameCwdDifferentBranches))
        assertEquals(2, sections.size)
        assertNotEquals(sections[0].groupKey, sections[1].groupKey)
    }

    // -------------------------------------------------------------------------
    // 3. Wave 10 Voice Audio Route Diagnostics
    // -------------------------------------------------------------------------

    @Test
    fun voiceAudioRouteDiagnosticsClassifiesHeadsetAndExternalMicTypes() {
        assertEquals("built_in_mic", VoiceAudioRouteDiagnostics.classifyInputDeviceType(VoiceAudioRouteDiagnostics.TYPE_BUILTIN_MIC))
        assertEquals("bluetooth_headset", VoiceAudioRouteDiagnostics.classifyInputDeviceType(VoiceAudioRouteDiagnostics.TYPE_BLUETOOTH_SCO))
        assertEquals("bluetooth_headset", VoiceAudioRouteDiagnostics.classifyInputDeviceType(VoiceAudioRouteDiagnostics.TYPE_BLE_HEADSET))
        assertEquals("usb_headset", VoiceAudioRouteDiagnostics.classifyInputDeviceType(VoiceAudioRouteDiagnostics.TYPE_USB_HEADSET))
        assertEquals("wired_headset", VoiceAudioRouteDiagnostics.classifyInputDeviceType(VoiceAudioRouteDiagnostics.TYPE_WIRED_HEADSET))
        assertEquals(
            "bluetooth_headset (PICO Air)",
            VoiceAudioRouteDiagnostics.formatRouteLabel(VoiceAudioRouteDiagnostics.TYPE_BLE_HEADSET, "PICO Air"),
        )
    }

    @Test
    fun voiceEngineAbandonsAudioFocusExactlyOnceOnStopAndCancel() = runTest {
        val abandonedTokens = mutableListOf<Any>()
        val fakeBridge = object : VoiceAudioFocusBridge {
            override fun requestExclusiveVoiceFocus(context: Context, onFocusLost: () -> Unit): Any = "tok"
            override fun abandonFocus(context: Context, token: Any) {
                abandonedTokens += token
            }
            override fun detectPrimaryInputRoute(context: Context): String = "built_in_mic"
        }
        var latestState = persona.spacepro.state.VoiceOrbState()
        val engine = SpaceProVoiceEngine(
            scope = this,
            onStateChanged = { latestState = it },
            onAutoSendTranscript = {},
            audioFocusBridge = fakeBridge,
        )
        val dummyContext = ContextWrapper(null)

        engine.seedListeningStateForTest(
            state = persona.spacepro.state.VoiceOrbState(
                status = persona.spacepro.state.VoiceCaptureStatus.Listening,
                isListening = true,
                inputRouteLabel = "bluetooth_headset (PICO Air)",
            ),
            focusContext = dummyContext,
            focusToken = "focus-token-1",
        )
        engine.stop(autoSend = false)
        assertEquals(listOf<Any>("focus-token-1"), abandonedTokens)
        assertEquals("", latestState.inputRouteLabel)

        // Repeated stop/cancel must not double-abandon focus.
        engine.cancel()
        assertEquals(listOf<Any>("focus-token-1"), abandonedTokens)

        // Cancel also abandons active focus cleanly.
        engine.seedListeningStateForTest(
            state = persona.spacepro.state.VoiceOrbState(
                status = persona.spacepro.state.VoiceCaptureStatus.Listening,
                isListening = true,
                inputRouteLabel = "built_in_mic",
            ),
            focusContext = dummyContext,
            focusToken = "focus-token-2",
        )
        engine.cancel()
        assertEquals(listOf<Any>("focus-token-1", "focus-token-2"), abandonedTokens)
        assertEquals("", latestState.inputRouteLabel)
    }

    // -------------------------------------------------------------------------
    // 4. Wave 10 Second Opinion & Inbox/To-do Deep Workflows
    // -------------------------------------------------------------------------

    @Test
    fun inboxThreadParsingAndSecondOpinionAndTodoWorkflowsWorkEndToEnd() = runTest {
        val inboxPayload = buildJsonObject {
            put(
                "items",
                buildJsonArray {
                    add(
                        buildJsonObject {
                            put("id", "inb-1")
                            put("title", "Release Check")
                            put("summary", "Ready for Wave 10?")
                            put("source", "feishu")
                            put("lark", buildJsonObject { put("feed_id", "feed-42") })
                        },
                    )
                    add(
                        buildJsonObject {
                            put("id", "inb-1")
                            put("manager", "ops-mgr")
                            put("title", "Ops Release Check")
                            put("summary", "Second manager copy")
                            put("source", "mail")
                            put(
                                "mail",
                                buildJsonObject {
                                    put("reply_target", buildJsonObject { put("uid", 99L); put("version", "v7") })
                                },
                            )
                        },
                    )
                },
            )
        }
        val parsedItems = SpatialParityCodecs.parseInboxItems(inboxPayload)
        assertEquals(2, parsedItems.size)
        assertEquals("feed-42", parsedItems[0].feedId)
        assertEquals("inb-1", parsedItems[0].id)
        assertEquals("inb-1", parsedItems[1].hubId)
        assertEquals("ops-mgr", parsedItems[1].manager)
        assertNotEquals(parsedItems[0].id, parsedItems[1].id)
        assertEquals(99L, parsedItems[1].mailReplyTarget?.uid)
        assertEquals("v7", parsedItems[1].mailReplyTarget?.version)

        val contextPayload = buildJsonObject {
            put("item", buildJsonObject { put("id", "inb-ctx"); put("context", "Full email thread context") })
        }
        val ctxMsgs = SpatialParityCodecs.parseInboxThreadMessages(contextPayload)
        assertEquals(1, ctxMsgs.size)
        assertEquals("Full email thread context", ctxMsgs.first().text)

        val threadPayload = buildJsonObject {
            put(
                "messages",
                buildJsonArray {
                    add(buildJsonObject { put("id", "m1"); put("sender", "Alex"); put("text", "Ship it today?") })
                    add(buildJsonObject { put("id", "m2"); put("sender", "Me"); put("text", "Running final tests.") })
                },
            )
        }
        val msgs = SpatialParityCodecs.parseInboxThreadMessages(threadPayload)
        assertEquals(2, msgs.size)
        assertEquals("Alex", msgs[0].sender)
        assertEquals("Running final tests.", msgs[1].text)

        val scope = TestScope(StandardTestDispatcher(testScheduler))
        val controller = SpatialAppController(scope)
        val noOpMsg = object : MessageTransport {
            override val readyToSend: StateFlow<Boolean> = MutableStateFlow(true)
            override val supportsClientOps: Boolean = true
            override suspend fun send(request: MessageRequest) = MessageTransportResult.Accepted
        }
        var repliedItemId: String? = null
        var repliedFeedId: String? = "sentinel"
        var repliedText: String? = null
        var repliedMailTarget: persona.core.contracts.api.MailReplyTarget? = null
        var setDoneHubId: String? = null
        var failNextReply = false
        val fakeInbox = object : InboxAssistantTransport by FakeEmptyInboxTransport() {
            override suspend fun messages(feedId: String, around: Long?, before: String?, after: String?): JsonObject = threadPayload
            override suspend fun reply(itemId: String?, feedId: String?, text: String, clientId: String): JsonObject {
                if (failNextReply) {
                    failNextReply = false
                    throw java.io.IOException("transient failure")
                }
                // Enforce HttpInboxAssistantTransport.reply contract: strictly one of itemId or feedId.
                assertTrue((itemId == null) != (feedId == null))
                repliedItemId = itemId
                repliedFeedId = feedId
                repliedText = text
                return buildJsonObject {
                    put("id", itemId ?: "")
                    put("title", "Release Check")
                    put("summary", "Ready for Wave 10?")
                    put("source", "feishu")
                    put("done", true)
                }
            }
            override suspend fun replyMail(
                itemId: String,
                text: String,
                clientId: String,
                target: persona.core.contracts.api.MailReplyTarget,
            ): JsonObject {
                repliedItemId = itemId
                repliedText = text
                repliedMailTarget = target
                return JsonObject(emptyMap())
            }
            override suspend fun setDone(itemId: String, done: Boolean): JsonObject {
                setDoneHubId = itemId
                return JsonObject(emptyMap())
            }
            override suspend fun doneHistory(manager: String?, before: String?, beforeId: String?, limit: Int): JsonObject =
                buildJsonObject {
                    put(
                        "items",
                        buildJsonArray {
                            add(buildJsonObject { put("id", "hist-1"); put("title", "Archived Thread"); put("source", "feishu") })
                        },
                    )
                }
        }
        var answeredOption: String? = null
        var startedPlanId: String? = null
        var acceptedTodoId: String? = null
        val fakeTasks = object : TasksApi by FakeEmptyTasksApi() {
            override suspend fun answerTaskWithOutcome(todoId: String, askedAt: String, answer: AskAnswer): TaskAnswerOutcome {
                answeredOption = (answer as? AskAnswer.Option)?.label
                return TaskAnswerOutcome(delivery = TaskAnswerDelivery.Delivered)
            }
            override suspend fun startPlan(id: String, remember: Boolean): TaskPlan {
                startedPlanId = id
                return TaskPlan(id = id, state = "started")
            }
            override suspend fun dismissPlan(id: String): TaskPlan = TaskPlan(id = id, state = "started")
            override suspend fun acceptTaskWithDelivery(todoId: String, askedAt: String): TaskAnswerOutcome {
                acceptedTodoId = todoId
                return TaskAnswerOutcome(delivery = TaskAnswerDelivery.Delivered)
            }
        }
        controller.reviewApiOverride = object : ReviewApi {
            override suspend fun getSessionReviewState(machine: String, session: String) = SessionReviewStateResponse()
            override suspend fun startSessionReview(machine: String, session: String, request: SessionReviewRequest) =
                SessionReviewStartResponse(running = true)
            override suspend fun getSecondOpinionStatus(manager: String?) = SecondOpinionStatus(
                configured = true,
                provider = "openai",
                model = "gpt-6.3-astra",
                dailyLimit = 20,
            )
            override suspend fun requestSecondOpinion(request: SecondOpinionRequest, manager: String?): SecondOpinionResponse {
                // Server forbids sending both planId and todoId.
                if (request.kind == SecondOpinionKind.Plan) {
                    assertNotNull(request.planId)
                    assertNull(request.todoId)
                }
                return SecondOpinionResponse(
                    opinionId = "op-1",
                    kind = request.kind,
                    planId = request.planId,
                    todoId = request.todoId,
                    outcome = SecondOpinionOutcome.NoBlockingFound,
                    summary = "All invariants verified.",
                    model = "gpt-6.3-astra",
                    advisoryOnly = true,
                )
            }
        }

        val todoWithAskAndPlan = Todo(
            id = "todo-1",
            title = "Ship Wave 10",
            planId = "plan-10",
            stage = "plan",
            ask = TodoAsk(
                askedAt = "2026-12-17T01:00:00Z",
                question = "Proceed with release?",
                options = listOf(TodoDecisionOption(label = "Proceed")),
            ),
        )
        val todoWithBriefAsk = Todo(
            id = "todo-2",
            title = "Verify Wave 10 Build",
            stage = "verify",
            ask = TodoAsk(askedAt = "2026-12-17T01:05:00Z", outcome = "brief"),
        )
        controller.installLiveTransportsForTest(
            hubScope = HubScope("hub-1", "gen-1"),
            transport = noOpMsg,
            composer = null,
            inboxTransport = fakeInbox,
            tasksApi = fakeTasks,
            hubParity = HubParitySnapshot(
                inboxItems = parsedItems,
                todos = listOf(todoWithAskAndPlan, todoWithBriefAsk),
            ),
        )

        // Inbox thread + failed reply preserves draft + successful reply passes ONLY itemId & updates item done status
        controller.loadInboxThread("inb-1", "feed-42")
        scope.advanceUntilIdle()
        assertEquals(2, controller.state.value.inboxThreads["inb-1"]?.messages?.size)

        failNextReply = true
        controller.replyToInboxItem("inb-1", "feed-42", "Keep my draft!")
        scope.advanceUntilIdle()
        assertEquals("Keep my draft!", controller.state.value.inboxThreads["inb-1"]?.failedReplyText)
        assertNotNull(controller.state.value.inboxThreads["inb-1"]?.replyError)
        assertEquals(2, controller.state.value.inboxThreads["inb-1"]?.messages?.size)

        controller.replyToInboxItem("inb-1", "feed-42", "Looks great!")
        scope.advanceUntilIdle()
        assertEquals("inb-1", repliedItemId)
        assertNull(repliedFeedId)
        assertEquals("Looks great!", repliedText)
        assertNull(controller.state.value.inboxThreads["inb-1"]?.failedReplyText)
        assertEquals(3, controller.state.value.inboxThreads["inb-1"]?.messages?.size)
        assertTrue(controller.state.value.hubParity.inboxItems.first { it.id == "inb-1" }.done)

        // Mail item uses checked replyMail with MailReplyTarget and strips manager key when sending hubId
        val mailAppId = parsedItems[1].id
        controller.replyToInboxItem(mailAppId, null, "Checked mail reply")
        scope.advanceUntilIdle()
        assertEquals("inb-1", repliedItemId)
        assertEquals(99L, repliedMailTarget?.uid)
        assertEquals("v7", repliedMailTarget?.version)

        // Done history loads & history-only item can be reopened
        controller.loadInboxDoneHistory()
        scope.advanceUntilIdle()
        assertEquals(1, controller.state.value.inboxDoneHistory.size)
        assertTrue(controller.state.value.inboxDoneHistory.first().done)
        controller.setInboxItemDone("hist-1", done = false)
        scope.advanceUntilIdle()
        assertEquals("hist-1", setDoneHubId)
        assertTrue(controller.state.value.hubParity.inboxItems.any { it.id == "hist-1" && !it.done })

        // Second opinion status + review run concurrently without stranding busy flags
        controller.refreshSecondOpinionStatus("todo-1")
        controller.requestSecondOpinion(
            "todo-1",
            SecondOpinionRequest(kind = SecondOpinionKind.Plan, planId = "plan-10"),
        )
        scope.advanceUntilIdle()
        val opState = controller.state.value.secondOpinions["todo-1"]
        assertEquals(true, opState?.status?.configured)
        assertEquals(false, opState?.loading)
        assertEquals(false, opState?.requesting)
        assertEquals(SecondOpinionOutcome.NoBlockingFound, opState?.response?.outcome)
        assertTrue(opState?.response?.advisoryOnly == true)

        // To-do ask answer (checks askedAt), start plan, and brief delivery acceptance
        controller.answerTodoAsk("todo-1", "wrong-asked-at", "Proceed")
        scope.advanceUntilIdle()
        assertNotNull(controller.state.value.hubParity.todos.first { it.id == "todo-1" }.ask)

        controller.answerTodoAsk("todo-1", "2026-12-17T01:00:00Z", "Proceed")
        scope.advanceUntilIdle()
        assertEquals("Proceed", answeredOption)
        assertNull(controller.state.value.hubParity.todos.first { it.id == "todo-1" }.ask)

        controller.startTodoPlan("plan-10", "todo-1")
        scope.advanceUntilIdle()
        assertEquals("plan-10", startedPlanId)
        assertNull(controller.state.value.hubParity.todos.first { it.id == "todo-1" }.planId)

        controller.acceptTodoDelivery("todo-2", "2026-12-17T01:05:00Z")
        scope.advanceUntilIdle()
        assertEquals("todo-2", acceptedTodoId)
        assertNull(controller.state.value.hubParity.todos.first { it.id == "todo-2" }.ask)
    }

    private open class FakeEmptyInboxTransport : InboxAssistantTransport {
        override val scope: String = "hub-1"
        override suspend fun inbox(): JsonObject = JsonObject(emptyMap())
        override suspend fun setDone(itemId: String, done: Boolean): JsonObject = JsonObject(emptyMap())
        override suspend fun reply(itemId: String?, feedId: String?, text: String, clientId: String): JsonObject = JsonObject(emptyMap())
        override suspend fun messages(feedId: String, around: Long?, before: String?, after: String?): JsonObject = JsonObject(emptyMap())
        override suspend fun assistant(): JsonObject = JsonObject(emptyMap())
        override suspend fun createConversation(main: Boolean): JsonObject = JsonObject(emptyMap())
        override suspend fun pins(): JsonObject = JsonObject(emptyMap())
        override suspend fun mutes(): JsonObject = JsonObject(emptyMap())
        override suspend fun media(ref: String): ByteArray = ByteArray(0)
    }

    private open class FakeEmptyTasksApi : TasksApi {
        override suspend fun todos(): List<Todo> = emptyList()
        override suspend fun createTodo(title: String, notes: String, due: TodoDue?): Todo = Todo(id = "new", title = title, notes = notes)
        override suspend fun patchTodo(id: String, title: String?, notes: String?, done: Boolean?): Todo = Todo(id = id)
        override suspend fun retryTask(todoId: String): Todo = Todo(id = todoId)
        override suspend fun feed(conversation: String, since: String?): FeedResponse = FeedResponse()
        override suspend fun startPlan(id: String, remember: Boolean): TaskPlan = TaskPlan(id = id)
        override suspend fun dismissPlan(id: String): TaskPlan = TaskPlan(id = id)
        override suspend fun removeTask(todoId: String) = Unit
        override suspend fun route(conversation: String, todoId: String, text: String): FeedItem = FeedItem(id = "f1")
        override suspend fun today(conversation: String): FeedItem = FeedItem(id = "f2")
        override suspend fun mainConversation(): String? = null
        override suspend fun inboxReply(itemId: String, text: String, card: String?) = Unit
    }
}
