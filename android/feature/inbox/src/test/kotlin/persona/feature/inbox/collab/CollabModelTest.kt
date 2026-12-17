package persona.feature.inbox.collab

import androidx.lifecycle.SavedStateHandle
import androidx.lifecycle.viewModelScope
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.Job
import kotlinx.coroutines.cancel
import kotlinx.coroutines.cancelAndJoin
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.launch
import kotlinx.coroutines.test.StandardTestDispatcher
import kotlinx.coroutines.test.TestScope
import kotlinx.coroutines.test.advanceTimeBy
import kotlinx.coroutines.test.resetMain
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import kotlinx.coroutines.test.setMain
import org.junit.After
import org.junit.Assert.*
import org.junit.Before
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.Hello
import persona.core.contracts.HubScope
import persona.core.contracts.api.DraftKey
import persona.core.contracts.api.DraftRepository
import persona.core.contracts.api.DraftSnapshot
import persona.core.contracts.api.HubCompat
import persona.core.contracts.MessagingEvent
import persona.core.contracts.ServerEvent
import persona.core.contracts.api.CollabCandidate
import persona.core.contracts.api.CollabCandidates
import persona.core.contracts.api.CollabCreate
import persona.core.contracts.api.CollabDetail
import persona.core.contracts.api.CollabMemberInput
import persona.core.contracts.api.CollabSettings
import persona.core.contracts.api.CollabTransport
import persona.core.contracts.generated.*
import persona.core.hub.HubError
import persona.core.hub.HubFailure

/** The test dispatcher controls both the page's observation and its independently owned writes. */
@OptIn(ExperimentalCoroutinesApi::class)
@RunWith(AndroidJUnit4::class)
@Config(sdk = [35])
class CollabModelTest {
    private val room = GroupID("room")
    private val owner = GroupMember(room, ParticipantID("owner"), "Owner", kind = ParticipantKind.Human,
        role = GroupMemberRole.Owner, binding = ParticipantBinding(BindingEndpointKind.HumanDevice))
    private val chair = GroupMember(room, ParticipantID("architect"), "Architect", kind = ParticipantKind.PersonaAgent,
        role = GroupMemberRole.Chair, binding = ParticipantBinding(BindingEndpointKind.PersonaConversation, ConversationID("chat")))
    private val speaker = GroupMember(room, ParticipantID("reviewer"), "Reviewer", kind = ParticipantKind.CodingAgent,
        role = GroupMemberRole.Reviewer, binding = ParticipantBinding(BindingEndpointKind.CodingA2a,
            agentRef = AgentRef(MachineID("computer"), SessionID("session"))))
    private val detail = CollabDetail(CollabGroup(room, "Planning"), listOf(owner, chair, speaker), emptyList())
    private val input = CollabCreate("Planning", members = listOf(chair, speaker).map {
        CollabMemberInput(it.participantId, it.displayName, it.kind, it.role, it.binding)
    })
    private val source = ExtensionMessagingSource(
        extension = "collab", id = "collab", name = "Groups", capabilities = listOf("send", "read", "mentions"),
    )
    private val feedback = GroupRun(GroupRunID("round"), room, status = GroupRunStatus.Running,
        roundtablePhase = RoundtablePhase.FeedbackWindow, policy = RunPolicy(RunPolicyMode.Roundtable))
    private val events = MutableSharedFlow<ServerEvent>()
    private val compatibility = MutableStateFlow(HubCompat.Ok)
    private var current = true
    private val models = mutableListOf<CollabModel>()
    private val hub = FakeHub()

    @Before fun setMain() = Dispatchers.setMain(StandardTestDispatcher())

    @After fun resetMain() {
        models.forEach { it.viewModelScope.cancel() }
        Dispatchers.resetMain()
    }

    private fun model(group: GroupID? = room, saved: SavedStateHandle = SavedStateHandle(), drafts: DraftRepository? = null): CollabModel {
        val workspace = CollabWorkspace(HubScope("test", "one"), "work", 1L, hub, hub, events, compatibility, drafts) { current }
        return CollabModel(workspace, group, saved).also { models += it }
    }

    private fun TestScope.observe(page: CollabModel): Job =
        backgroundScope.launch { page.observe() }.also { runCurrent() }

    /** Advance virtual time beyond the coalescing interval without waiting on an intentionally held reply. */
    private fun TestScope.flush() {
        advanceTimeBy(1_000)
        runCurrent()
    }

    private fun changed(
        manager: String? = "work", source: String = "collab", groups: List<String> = listOf(room.raw), settings: Boolean = false,
    ) = MessagingEvent(ExtensionMessagingChanged(source, groups, settingsChanged = settings), manager)

    private fun echo(id: String, position: Long = 1L) = GroupMessage(
        id = GroupMessageID("message-$position"), groupId = room, position = position, senderId = owner.participantId,
        senderKind = ParticipantKind.Human, kind = GroupMessageKind.Statement, clientId = ClientMsgID(id),
    )

    @Test fun disabledRequiresExplicitOptInAndReadOnlyCannotCreateOrChangeTheSetting() = runTest {
        hub.setting = CollabSettings(enabled = false, writable = true)
        val page = model(null)
        observe(page)
        assertEquals(hub.setting, page.state.value.settings)
        assertTrue(hub.switches.isEmpty())
        assertEquals(0, hub.discoveries)
        assertTrue(hub.pages.isEmpty())
        page.setEnabled(true)
        flush()
        assertEquals(listOf(true), hub.switches)
        assertTrue(page.state.value.ready)
        assertEquals(listOf(room.raw), page.state.value.groups.map { it.id })
        hub.setting = hub.setting.copy(writable = false)
        events.emit(changed(settings = true))
        flush()
        assertFalse(page.state.value.writable)
        page.setEnabled(false)
        page.create(input)
        flush()
        assertEquals(listOf(true), hub.switches)
        assertTrue(hub.creations.isEmpty())
    }

    @Test fun protocolRefusalsDoNotSuggestAThreadConflict() {
        fun refusal(code: String?) = HubFailure(HubError.Server, status = 409, code = code).collabProblem()
        assertEquals(CollabProblem.Conflict, refusal(null))
        assertEquals(CollabProblem.Limit, refusal("guardrail"))
        assertEquals(CollabProblem.AppTooOld, refusal(HubCompat.CodeAppTooOld))
        assertEquals(CollabProblem.HubTooOld, refusal(HubCompat.CodeHubTooOld))
    }

    @Test fun admissionStopsObservationAndRestoresTheDraftOnlyOnRecovery() = runTest {
        compatibility.value = HubCompat.AppTooOld
        val page = model()
        observe(page)
        assertEquals(CollabProblem.AppTooOld, page.state.value.problem)
        assertEquals(0, hub.discoveries)
        compatibility.value = HubCompat.Ok
        flush()
        assertTrue(page.state.value.canSend)
        page.edit("Unsaved question", listOf(speaker.participantId))
        compatibility.value = HubCompat.HubTooOld
        page.send() // Before the UI has collected the new verdict.
        flush()
        assertEquals(CollabProblem.HubTooOld, page.state.value.problem)
        assertNull(page.state.value.detail)
        assertFalse(page.state.value.canSend)
        val before = hub.detailReads
        events.emit(changed())
        page.refresh()
        page.read(4)
        flush()
        assertEquals(before, hub.detailReads)
        assertTrue(hub.sent.isEmpty() && hub.reads.isEmpty())
        compatibility.value = HubCompat.Ok
        flush()
        assertEquals("Unsaved question", page.state.value.draft)
        assertEquals(listOf(speaker.participantId), page.state.value.selected)
        assertTrue(page.state.value.canSend)
        assertTrue(hub.sent.isEmpty())
    }

    @Test fun anOldHubARefusalAndAShadowingExtensionNeverExposeGroups() = runTest {
        hub.settingsError = HubFailure(HubError.Server, status = 404)
        val page = model(null)
        observe(page)
        assertEquals(CollabProblem.Unsupported, page.state.value.problem)
        hub.settingsError = HubFailure(HubError.Server, status = 403, code = "forbidden")
        page.refresh()
        flush()
        assertEquals(CollabProblem.NoAccess, page.state.value.problem)
        hub.settingsError = null
        hub.providers = listOf(source.copy(extension = "another"))
        page.refresh()
        flush()
        assertEquals(CollabProblem.WrongSource, page.state.value.problem)
        assertFalse(page.state.value.ready)
        page.create(input)
        flush()
        assertTrue(hub.pages.isEmpty() && hub.creations.isEmpty())
    }

    @Test fun listPagesKeepServerOrderDropDuplicatesAndEndARepeatedCursor() = runTest {
        hub.page = ExtensionMessagingConversationPage(
            conversations = listOf(ExtensionMessagingConversation("first")), nextCursor = "cursor",
        )
        val page = model(null)
        observe(page)
        hub.page = hub.page.copy(conversations = listOf(ExtensionMessagingConversation("first"), ExtensionMessagingConversation("second")))
        page.more()
        page.more()
        flush()
        assertEquals(listOf(null, "cursor"), hub.pages)
        assertEquals(listOf("first", "second"), page.state.value.groups.map { it.id })
        assertNull(page.state.value.nextCursor)
    }

    @Test fun aHintRefreshesTheWholeLoadedWindow() = runTest {
        val first = ExtensionMessagingConversationPage(conversations = listOf(ExtensionMessagingConversation("first")), nextCursor = "next")
        val second = ExtensionMessagingConversationPage(conversations = listOf(ExtensionMessagingConversation("second")))
        hub.page = first
        hub.next = second
        val page = model(null)
        observe(page)
        page.more()
        flush()
        events.emit(changed())
        flush()
        assertEquals(listOf(null, "next", null, "next"), hub.pages)
        assertEquals(listOf("first", "second"), page.state.value.groups.map { it.id })
    }

    @Test fun creationTimeoutBlocksAnotherPostUntilTheUserHasCheckedARefreshedList() = runTest {
        val saved = SavedStateHandle()
        hub.page = ExtensionMessagingConversationPage()
        val page = model(null, saved)
        val observer = observe(page)
        hub.createError = HubFailure(HubError.Timeout)
        val listReply = CompletableDeferred<Unit>()
        hub.listGate = listReply
        page.create(input)
        page.create(input)
        assertEquals(CollabAction.Create, page.state.value.action)
        runCurrent()
        assertEquals(CollabProblem.CreateUnknown, page.state.value.actionProblem)
        // During the coalescing delay and while the request is outstanding, there is nothing new to acknowledge.
        page.acknowledgeCreation()
        page.create(input)
        flush()
        page.acknowledgeCreation()
        assertEquals(CollabProblem.CreateUnknown, page.state.value.actionProblem)
        assertEquals(listOf(input), hub.creations)
        listReply.complete(Unit)
        runCurrent()
        assertFalse(page.state.value.loading)
        assertEquals(2, hub.pages.size)
        observer.cancelAndJoin()

        val restored = model(null, saved)
        observe(restored)
        restored.create(input)
        runCurrent()
        assertEquals(CollabProblem.CreateUnknown, restored.state.value.actionProblem)
        assertEquals(1, hub.creations.size)
        hub.createError = null
        restored.acknowledgeCreation()
        restored.create(input)
        runCurrent()
        assertEquals(2, hub.creations.size)
        assertEquals(room, restored.state.value.created)
        restored.opened()
        assertNull(model(null, saved).state.value.created)
    }

    @Test fun disabledAfterCreateTimeoutCanReenableWithoutLosingTheDuplicateGuard() = runTest {
        hub.createError = HubFailure(HubError.Timeout)
        val page = model(null)
        observe(page)
        page.create(input)
        runCurrent()
        hub.setting = hub.setting.copy(enabled = false)
        flush()
        page.acknowledgeCreation()
        page.setEnabled(true)
        flush()
        assertTrue(page.state.value.ready)
        assertEquals(CollabProblem.CreateUnknown, page.state.value.actionProblem)
        page.create(input)
        runCurrent()
        assertEquals(1, hub.creations.size)
    }

    @Test fun ordinaryMessageHasNoRecipientsAndAReceiptDoesNotInventAnAgentReply() = runTest {
        val page = model()
        observe(page)
        page.edit("  Keep this note  ")
        page.toggle(owner.participantId)
        page.send()
        page.send()
        assertEquals(CollabAction.Send, page.state.value.action)
        runCurrent()
        val message = hub.sent.single()
        assertEquals("Keep this note", message.text)
        assertTrue(message.mentions.isNullOrEmpty())
        assertTrue(message.clientId.isNotBlank())
        assertEquals("", page.state.value.draft)
        assertTrue(page.state.value.stored)
        assertTrue(page.state.value.detail!!.messages.isEmpty())
    }

    @Test fun ambiguousSendRestoresTheSameEnvelopeAndClearsOnlyOnItsOwnEcho() = runTest {
        val saved = SavedStateHandle()
        val page = model(saved = saved)
        val observer = observe(page)
        hub.sendError = HubFailure(HubError.Timeout)
        val selected = listOf(speaker.participantId, chair.participantId)
        page.edit("Check the plan", selected + speaker.participantId)
        page.send()
        runCurrent()
        val first = hub.sent.single()
        assertEquals("@reviewer @architect Check the plan", first.text)
        assertEquals(selected.map { it.raw }, first.mentions.orEmpty().map { it.userId })
        assertEquals(listOf("Reviewer", "Architect"), first.mentions.orEmpty().map { it.name })
        assertEquals("Check the plan", page.state.value.draft)
        assertEquals(selected, page.state.value.selected)
        page.topic("Unrelated action")
        assertEquals(CollabProblem.SendUnknown, page.state.value.actionProblem)
        page.send()
        runCurrent()
        assertEquals(1, hub.sent.size)
        observer.cancelAndJoin()

        hub.snapshot = detail.copy(messages = listOf(echo("different")))
        val restored = model(saved = saved)
        observe(restored)
        assertEquals(CollabProblem.SendUnknown, restored.state.value.actionProblem)
        assertEquals(selected, restored.state.value.selected)
        assertEquals("Check the plan", restored.state.value.draft)
        assertEquals(1, hub.sent.size)
        restored.send()
        runCurrent()
        assertEquals(listOf(first, first), hub.sent)
        hub.snapshot = detail.copy(messages = listOf(echo(first.clientId)))
        flush()
        assertEquals("", restored.state.value.draft)
        assertTrue(restored.state.value.selected.isEmpty())
        assertNull(restored.state.value.actionProblem)
        assertEquals(2, hub.sent.size)
    }

    @Test fun leavingAndReopeningTheThreadRecoversTheOriginalRecipientAndClientId() = runTest {
        val drafts = object : DraftRepository {
            val entries = mutableMapOf<DraftKey, DraftSnapshot>()
            override fun observe(key: DraftKey) = kotlinx.coroutines.flow.emptyFlow<DraftSnapshot>()
            override suspend fun read(key: DraftKey) = entries[key] ?: DraftSnapshot(HubScope("test", "one"), key)
            override suspend fun save(key: DraftKey, text: String, expectedVersion: Long): DraftSnapshot {
                val old = read(key)
                assertEquals(old.version, expectedVersion)
                return old.copy(text = text, version = expectedVersion + 1).also { entries[key] = it }
            }
        }
        val first = model(drafts = drafts)
        val visit = observe(first)
        hub.sendError = HubFailure(HubError.Timeout)
        first.edit("Resume", listOf(speaker.participantId))
        first.send()
        flush()
        visit.cancelAndJoin()
        first.viewModelScope.cancel()
        val second = model(drafts = drafts)
        observe(second)
        assertEquals("Resume", second.state.value.draft)
        assertEquals(listOf(speaker.participantId), second.state.value.selected)
        assertEquals(1, hub.sent.size)
        hub.sendError = null
        second.send()
        flush()
        assertEquals(2, hub.sent.size)
        assertEquals(hub.sent.first(), hub.sent.last())
        assertEquals("", drafts.entries.values.single().text)
    }

    private class SharedDrafts : DraftRepository {
        val entries = mutableMapOf<DraftKey, DraftSnapshot>()
        var beforeSave: suspend (String) -> Unit = {}
        override fun observe(key: DraftKey) = kotlinx.coroutines.flow.emptyFlow<DraftSnapshot>()
        override suspend fun read(key: DraftKey) = entries[key] ?: DraftSnapshot(HubScope("test", "one"), key)
        override suspend fun save(key: DraftKey, text: String, expectedVersion: Long): DraftSnapshot {
            beforeSave(text)
            val old = read(key)
            check(old.version == expectedVersion)
            return old.copy(text = text, version = expectedVersion + 1).also { entries[key] = it }
        }
    }

    @Test fun aConcurrentEditorCannotPostAnObsoleteRetryOrOverwriteTheNewDraft() = runTest {
        val drafts = SharedDrafts()
        val first = model(drafts = drafts)
        observe(first)
        hub.sendError = HubFailure(HubError.Timeout)
        first.edit("First")
        first.send()
        flush()
        assertEquals(1, hub.sent.size)

        val second = model(drafts = drafts)
        observe(second)
        assertEquals(CollabProblem.SendUnknown, second.state.value.actionProblem)
        first.edit("New draft")
        flush()
        second.send()
        flush()
        assertEquals(1, hub.sent.size)
        assertEquals(CollabProblem.DraftChanged, second.state.value.draftError)
        assertEquals("First", second.state.value.draft)
        second.edit("Keep local until I choose")
        flush()
        assertEquals(CollabProblem.DraftChanged, second.state.value.draftError)
        second.useSavedDraft()
        flush()
        assertEquals("New draft", second.state.value.draft)
        assertNull(second.state.value.draftError)
        assertTrue(second.state.value.canSend)
        assertEquals(1, hub.sent.size)
    }

    @Test fun concurrentCreationMustClaimTheLatestRevisionBeforePosting() = runTest {
        val drafts = SharedDrafts()
        val a = model(null, drafts = drafts)
        val b = model(null, drafts = drafts)
        observe(a)
        observe(b)
        hub.createError = HubFailure(HubError.Timeout)
        a.create(input)
        flush()
        b.create(input)
        flush()
        assertEquals(1, hub.creations.size)
        assertEquals(CollabProblem.DraftChanged, b.state.value.draftError)
        b.useSavedDraft()
        flush()
        assertEquals(CollabProblem.CreateUnknown, b.state.value.actionProblem)
        b.create(input)
        flush()
        assertEquals(1, hub.creations.size)
    }

    @Test fun revokingAccessDuringAnEchoSaveNeverRestoresAnOldProvider() = runTest {
        val drafts = SharedDrafts()
        val page = model(drafts = drafts)
        observe(page)
        hub.sendError = HubFailure(HubError.Timeout)
        page.edit("Review")
        page.send()
        flush()
        val save = CompletableDeferred<Unit>()
        val saving = CompletableDeferred<Unit>()
        drafts.beforeSave = { if (it.isEmpty()) { saving.complete(Unit); save.await() } }
        hub.snapshot = detail.copy(messages = listOf(echo(hub.sent.single().clientId)))
        events.emit(changed())
        flush()
        assertTrue(saving.isCompleted)
        val rediscovery = CompletableDeferred<Unit>()
        hub.discoveryGate = rediscovery
        hub.providers = emptyList()
        events.emit(changed(settings = true))
        runCurrent()
        assertNull(page.state.value.source)
        save.complete(Unit)
        flush()
        assertNull(page.state.value.source)
        assertFalse(page.state.value.writable)
        rediscovery.complete(Unit)
        flush()
        assertEquals(CollabProblem.WrongSource, page.state.value.problem)
    }

    @Test fun pastedRecipientsAndDeselectedMentionsRequireReview() = runTest {
        val page = model()
        observe(page)
        page.edit("@architect, review with @Reviewer!", listOf(chair.participantId))
        page.toggle(chair.participantId)
        page.send()
        flush()
        assertTrue(hub.sent.isEmpty())
        assertEquals(listOf(chair, speaker), page.state.value.extraMentions)
        page.reviewRecipients(false)
        assertTrue(page.state.value.selected.isEmpty())
        page.send()
        flush()
        page.reviewRecipients(true)
        assertEquals(listOf(chair.participantId, speaker.participantId), page.state.value.selected)
        page.send()
        flush()
        assertEquals(listOf("architect", "reviewer"), hub.sent.single().mentions.orEmpty().map { it.userId })
    }

    @Test fun anAutomaticPrefixNeverTargetsSomebodyWithTheSameDisplayName() = runTest {
        val other = speaker.copy(displayName = "Architect")
        hub.snapshot = detail.copy(members = listOf(owner, chair, other))
        val page = model()
        observe(page)
        page.edit("Review", listOf(chair.participantId))
        page.send()
        flush()
        assertEquals("Review", hub.sent.single().text)
        assertEquals("architect", hub.sent.single().mentions!!.single().userId)
        page.edit("@architect @architect! Check again", listOf(chair.participantId))
        page.send()
        flush()
        assertEquals(listOf(other), page.state.value.extraMentions)
        assertEquals(1, hub.sent.size)
    }

    @Test fun aGeneratedMentionIsRecheckedAgainstTheActualRoster() = runTest {
        val page = model()
        observe(page)
        page.edit("Review", listOf(chair.participantId))
        val other = speaker.copy(displayName = "architect")
        hub.snapshot = detail.copy(members = listOf(owner, chair, other))
        page.send()
        flush()
        assertTrue(hub.sent.isEmpty())
        assertEquals(listOf(other), page.state.value.extraMentions)
    }

    @Test fun confirmingASeatAfterItWasReboundDoesNotApproveItsNewTarget() = runTest {
        val page = model()
        observe(page)
        page.edit("@reviewer Check the design")
        page.send()
        flush()
        assertEquals(listOf(speaker), page.state.value.extraMentions)
        val replacement = speaker.copy(binding = speaker.binding.copy(agentRef = AgentRef(MachineID("other"), SessionID("session"))))
        hub.snapshot = detail.copy(members = listOf(owner, chair, replacement))
        events.emit(changed())
        flush()
        assertEquals(replacement, page.state.value.detail!!.members.last())
        page.reviewRecipients(true)
        assertTrue(page.state.value.selected.isEmpty())
        assertEquals(CollabProblem.MembershipChanged, page.state.value.actionProblem)
        assertEquals("@reviewer Check the design", page.state.value.draft)
        page.send()
        flush()
        assertTrue(hub.sent.isEmpty())
        assertEquals(listOf(replacement), page.state.value.extraMentions)
    }

    @Test fun editingAfterTimeoutUsesANewIdAndAnOlderEchoCannotEraseTheNewDraft() = runTest {
        val page = model()
        observe(page)
        hub.sendError = HubFailure(HubError.Timeout)
        page.edit("@architect, review", listOf(chair.participantId))
        page.send()
        runCurrent()
        val original = hub.sent.single()
        assertEquals("@architect, review", original.text)
        flush()
        page.edit("Revised draft")
        page.send()
        runCurrent()
        val revised = hub.sent.last()
        assertNotEquals(original.clientId, revised.clientId)
        assertEquals("@architect Revised draft", revised.text)
        hub.snapshot = detail.copy(messages = listOf(echo(original.clientId)))
        flush()
        assertEquals("Revised draft", page.state.value.draft)
        assertEquals(CollabProblem.SendUnknown, page.state.value.actionProblem)
        assertEquals(2, hub.sent.size)
    }

    @Test fun aMissingSeatCannotSilentlyTurnAnAddressedPromptIntoAnOrdinaryMessage() = runTest {
        val page = model()
        observe(page)
        page.edit("Review", listOf(speaker.participantId))
        hub.snapshot = detail.copy(members = listOf(owner, chair))
        events.emit(changed())
        flush()
        page.send()
        runCurrent()
        assertEquals(CollabProblem.MembershipChanged, page.state.value.actionProblem)
        assertEquals("Review", page.state.value.draft)
        assertTrue(hub.sent.isEmpty())
    }

    @Test fun silentlyReboundSeatRequiresAnExplicitNewSelection() = runTest {
        val page = model()
        observe(page)
        page.edit("Discuss", listOf(speaker.participantId))
        val changed = speaker.copy(binding = speaker.binding.copy(agentRef = AgentRef(MachineID("other"), SessionID("session"))))
        hub.snapshot = detail.copy(members = listOf(owner, chair, changed))
        page.send()
        flush()
        assertTrue(hub.sent.isEmpty())
        assertEquals("Discuss", page.state.value.draft)
        assertEquals(CollabProblem.MembershipChanged, page.state.value.actionProblem)
        page.toggle(speaker.participantId)
        page.toggle(speaker.participantId)
        page.send()
        flush()
        assertEquals(1, hub.sent.size)
    }

    @Test fun aDeviceRefusalKeepsTheDraftWithoutBecomingAnUncertainDeliveryOnRestore() = runTest {
        val saved = SavedStateHandle()
        val page = model(saved = saved)
        val observer = observe(page)
        hub.sendError = HubFailure(HubError.Server, status = 403, code = "messaging_write_needs_device")
        page.edit("Review", listOf(speaker.participantId))
        page.send()
        flush()
        assertEquals(CollabProblem.DeviceRequired, page.state.value.actionProblem)
        observer.cancelAndJoin()
        val restored = model(saved = saved)
        observe(restored)
        assertNotEquals(CollabProblem.SendUnknown, restored.state.value.actionProblem)
        assertEquals("Review", restored.state.value.draft)
        assertEquals(listOf(speaker.participantId), restored.state.value.selected)
        assertEquals(1, hub.sent.size)
    }

    @Test fun losingMentionSupportRequiresAnExplicitChoiceBeforeSendingWithoutRecipients() = runTest {
        val page = model()
        observe(page)
        page.edit("Review", listOf(chair.participantId))
        hub.providers = listOf(source.copy(capabilities = listOf("send", "read")))
        events.emit(changed(settings = true))
        flush()
        page.send()
        runCurrent()
        assertTrue(hub.sent.isEmpty())
        assertEquals(listOf(chair.participantId), page.state.value.selected)
        page.toggle(chair.participantId)
        page.send()
        runCurrent()
        assertTrue(hub.sent.single().mentions.isNullOrEmpty())
        assertEquals("Review", hub.sent.single().text)
    }

    @Test fun onlyMatchingInvalidationsRefreshAndAnUnresumedHelloRediscoversAccess() = runTest {
        val page = model()
        observe(page)
        events.emit(changed(manager = "other"))
        events.emit(changed(manager = null))
        events.emit(changed(source = "elsewhere"))
        events.emit(changed(groups = listOf("another")))
        events.emit(Hello(resumed = true))
        flush()
        assertEquals(1, hub.detailReads)
        assertEquals(1, hub.discoveries)
        events.emit(changed(groups = emptyList()))
        flush()
        assertEquals(2, hub.detailReads)
        assertEquals(1, hub.discoveries)
        events.emit(Hello(resumed = false))
        flush()
        assertEquals(3, hub.detailReads)
        assertEquals(2, hub.discoveries)
        hub.setting = hub.setting.copy(enabled = false)
        events.emit(changed(groups = listOf("another"), settings = true))
        flush()
        assertFalse(page.state.value.ready)
        assertNull(page.state.value.detail)
        assertEquals(3, hub.detailReads)
    }

    @Test fun ordinarySendRechecksSourceEvenWithoutAPush() = runTest {
        val page = model()
        observe(page)
        hub.providers = listOf(source.copy(extension = "other"))
        page.edit("Private draft")
        page.send()
        flush()
        assertTrue(hub.sent.isEmpty())
        assertEquals("Private draft", page.state.value.draft)
        assertEquals(CollabProblem.WrongSource, page.state.value.actionProblem)
    }

    @Test fun sourceReplacementSuspendsAllMessagingWritesBeforeDiscoveryFinishes() = runTest {
        val page = model()
        observe(page)
        val hold = CompletableDeferred<Unit>()
        hub.discoveryGate = hold
        hub.providers = listOf(source.copy(extension = "other"))
        events.emit(changed(settings = true))
        flush()
        page.edit("Retain this")
        page.send()
        page.read(5)
        runCurrent()
        assertTrue(hub.sent.isEmpty() && hub.reads.isEmpty())
        hold.complete(Unit)
        flush()
        assertEquals(CollabProblem.WrongSource, page.state.value.problem)
        assertEquals("Retain this", page.state.value.draft)
    }

    @Test fun switchDuringARequestDiscardsTheReplyAndPreventsFurtherWrites() = runTest {
        val page = model()
        observe(page)
        val hold = CompletableDeferred<Unit>()
        hub.detailGate = hold
        hub.snapshot = detail.copy(group = detail.group.copy(name = "Stale"))
        page.refresh()
        flush()
        assertTrue(page.state.value.loading)
        current = false
        hold.complete(Unit)
        runCurrent()
        assertEquals("Planning", page.state.value.detail?.group?.name)
        page.edit("Do not send")
        page.send()
        runCurrent()
        assertTrue(hub.sent.isEmpty())
    }

    @Test fun readReportsCoalesceToTheHighestPositionAndRetryOnlyAfterFailure() = runTest {
        hub.snapshot = detail.copy(messages = listOf(10L, 17L, 22L, 23L).map { echo("id-$it", it) })
        val page = model()
        val observer = observe(page)
        val hold = CompletableDeferred<Unit>()
        hub.beforeRead = { position ->
            if (position == 10L) hold.await() else throw HubFailure(HubError.Timeout)
        }
        page.read(10)
        runCurrent()
        page.read(22)
        page.read(17)
        hold.complete(Unit)
        runCurrent()
        assertEquals(listOf(10L, 22L), hub.reads)
        assertTrue(page.state.value.readFailed)
        hub.beforeRead = {}
        page.refresh()
        flush()
        assertFalse(page.state.value.readFailed)
        page.read(17)
        page.read(22)
        runCurrent()
        observer.cancelAndJoin()
        page.read(23)
        flush()
        assertEquals(listOf(10L, 22L, 22L), hub.reads)
    }

    @Test fun aRoundtableNeedsAChairAndAnotherEligibleAutonomousSpeaker() {
        assertTrue(detail.canStartRoundtable())
        assertFalse(detail.copy(members = listOf(owner, speaker)).canStartRoundtable())
        assertFalse(detail.copy(members = listOf(owner, chair)).canStartRoundtable())
        assertFalse(detail.copy(activeRun = feedback).canStartRoundtable())
        assertFalse(detail.copy(group = detail.group.copy(activeRunId = feedback.id)).canStartRoundtable())
        assertFalse(detail.copy(group = detail.group.copy(defaultPolicy =
            RunPolicy(chairId = ParticipantID("missing")))).canStartRoundtable())
        fun eligible(other: GroupMember) = detail.copy(members = listOf(owner, chair, other)).canStartRoundtable()
        assertFalse(eligible(speaker.copy(role = GroupMemberRole.Observer)))
        assertFalse(eligible(speaker.copy(binding = speaker.binding.copy(capabilities = listOf(BindingCapability.DraftRelayOnly)))))
        val relay = ParticipantBinding(BindingEndpointKind.EnsembleRelay, capabilities = listOf(BindingCapability.StructuredReply))
        val personal = speaker.copy(kind = ParticipantKind.PersonalAgent, binding = relay)
        assertFalse(eligible(personal))
        assertTrue(eligible(personal.copy(binding = relay.copy(capabilities = listOf(
            BindingCapability.StructuredReply, BindingCapability.NonImpersonatingSend,
        )))))
    }

    @Test fun roundtableFailurePreservesTopicAndStopWorksInTheFeedbackWindow() = runTest {
        val page = model()
        observe(page)
        hub.roundtableError = HubFailure(HubError.Server, status = 409, code = "guardrail")
        page.topic("  Next steps  ")
        page.roundtable()
        flush()
        assertEquals("  Next steps  ", page.state.value.topic)
        assertEquals(CollabProblem.Limit, page.state.value.actionProblem)
        assertNull(page.state.value.detail?.activeRun)
        hub.roundtableError = null
        page.roundtable()
        page.roundtable()
        flush()
        assertEquals(listOf("Next steps", "Next steps"), hub.topics)
        assertNull(page.state.value.topic)
        assertEquals(feedback, page.state.value.detail?.activeRun)
        page.stop(GroupRunID("previous"))
        flush()
        assertTrue(hub.stops.isEmpty())
        page.stop()
        page.stop()
        flush()
        assertEquals(listOf(room to feedback.id), hub.stops)
        assertTrue(page.state.value.detail!!.canStartRoundtable())
    }

    @Test fun changingASeatCannotSilentlyRedirectANewRoundtable() = runTest {
        val page = model()
        observe(page)
        page.topic("Work plan")
        val replacement = speaker.copy(binding = speaker.binding.copy(agentRef = AgentRef(MachineID("other"), SessionID("session"))))
        hub.snapshot = detail.copy(members = listOf(owner, chair, replacement))
        page.roundtable()
        flush()
        assertTrue(hub.topics.isEmpty())
        assertEquals(CollabProblem.MembershipChanged, page.state.value.actionProblem)
        assertEquals("Work plan", page.state.value.topic)
    }

    @Test fun interruptedDeliveryKeepsTheRetryWarningButAnOwnerDenialDoesNot() {
        fun unanswered(reason: RunStopReason): Set<GroupRunID> {
            val run = feedback.copy(status = GroupRunStatus.Stopped, stopReason = reason, activeTurn = null)
            return detail.copy(runs = listOf(run), messages = emptyList()).stoppedWithoutVisibleReply()
        }
        assertEquals(setOf(feedback.id), unanswered(RunStopReason.DispatchFailed))
        assertEquals(setOf(feedback.id), unanswered(RunStopReason.DispatchInterrupted))
        assertTrue(unanswered(RunStopReason.DispatchDenied).isEmpty())
    }

    @Test fun aHandoffIsAReplyButALateReturnOrAnOwnerMessageIsNot() {
        val run = feedback.copy(status = GroupRunStatus.Stopped, stopReason = RunStopReason.Completed)
        val handoff = echo("handoff").copy(kind = GroupMessageKind.Handoff, runId = run.id,
            turnId = GroupTurnID("turn"), senderId = speaker.participantId, senderKind = speaker.kind)
        fun unanswered(row: GroupMessage) = detail.copy(runs = listOf(run), messages = listOf(row)).stoppedWithoutVisibleReply()
        assertTrue(unanswered(handoff).isEmpty())
        assertEquals(setOf(run.id), unanswered(handoff.copy(returnedAfterTakeover = true)))
        assertEquals(setOf(run.id), unanswered(handoff.copy(senderKind = ParticipantKind.Human)))
        assertEquals(setOf(run.id), unanswered(handoff.copy(turnId = null)))
    }

    @Test fun anInterruptedTopicNeverHidesAnUnconfirmedMessageOrItsRetry() = runTest {
        val drafts = SharedDrafts()
        val original = model(drafts = drafts)
        val observer = observe(original)
        original.openTopic()
        original.topic("Remember this topic")
        hub.snapshot = detail.copy(activeRun = feedback)
        events.emit(changed())
        flush()
        assertEquals(feedback, original.state.value.detail?.activeRun)
        hub.sendError = HubFailure(HubError.Timeout)
        original.edit("Keep the envelope")
        original.send()
        flush()
        assertTrue(original.state.value.awaitingReceipt)
        hub.snapshot = detail
        events.emit(changed())
        flush()
        assertNull(original.state.value.topic)
        observer.cancelAndJoin()
        val restored = model(drafts = drafts)
        observe(restored)
        restored.openTopic()
        restored.roundtable()
        flush()
        assertTrue(hub.topics.isEmpty())
        assertNull(restored.state.value.topic)
        assertEquals("Keep the envelope", restored.state.value.draft)
        hub.sendError = null
        restored.send()
        flush()
        assertEquals(2, hub.sent.size)
        assertEquals(hub.sent.first(), hub.sent.last())
        assertFalse(restored.state.value.awaitingReceipt)
        restored.openTopic()
        assertEquals("Remember this topic", restored.state.value.topic)
        restored.topic(null)
        assertNull(restored.state.value.topic)
    }

    @Test fun refreshWhileEditingARoundtableDoesNotApproveNewSeats() = runTest {
        val page = model()
        observe(page)
        page.topic("Next")
        val replacement = speaker.copy(binding = speaker.binding.copy(agentRef = AgentRef(MachineID("other"), SessionID("session"))))
        hub.snapshot = detail.copy(members = listOf(owner, chair, replacement))
        events.emit(changed())
        flush()
        assertEquals(replacement, page.state.value.detail!!.members.last())
        page.topic("Next task")
        page.roundtable()
        flush()
        assertEquals(CollabProblem.MembershipChanged, page.state.value.actionProblem)
        assertTrue(hub.topics.isEmpty())
        page.roundtable()
        flush()
        assertEquals(listOf("Next task"), hub.topics)
    }

    @Test fun readReportsDoNotFollowAShadowProviderEvenWithoutAPush() = runTest {
        val page = model()
        observe(page)
        hub.providers = listOf(source.copy(extension = "other"))
        page.read(7)
        flush()
        assertTrue(hub.reads.isEmpty())
        assertEquals(CollabProblem.WrongSource, page.state.value.problem)
    }

    @Test fun anOlderRefreshCannotClearTheRunJustStartedByTheOwner() = runTest {
        val page = model()
        observe(page)
        val hold = CompletableDeferred<Unit>()
        hub.detailGate = hold
        page.refresh()
        flush()
        assertTrue(page.state.value.loading)
        hub.detailGate = null // Only the older refresh is held. The start validates a fresh roster.
        page.topic("Discuss")
        page.roundtable()
        runCurrent()
        assertEquals(feedback.id, page.state.value.detail?.activeRun?.id)
        hold.complete(Unit)
        runCurrent()
        assertEquals(feedback.id, page.state.value.detail?.activeRun?.id)
        flush()
        assertEquals(feedback.id, page.state.value.detail?.group?.activeRunId)
    }

    private inner class FakeHub : CollabTransport, CollabCandidates {
        var setting = CollabSettings(enabled = true, writable = true)
        var providers = listOf(source)
        var snapshot = this@CollabModelTest.detail
        var page = ExtensionMessagingConversationPage(conversations = listOf(ExtensionMessagingConversation(room.raw)))
        var next: ExtensionMessagingConversationPage? = null
        var settingsError: HubFailure? = null
        var createError: HubFailure? = null
        var sendError: HubFailure? = null
        var roundtableError: HubFailure? = null
        var listGate: CompletableDeferred<Unit>? = null
        var discoveryGate: CompletableDeferred<Unit>? = null
        var detailGate: CompletableDeferred<Unit>? = null
        var beforeRead: suspend (Long) -> Unit = {}
        var discoveries = 0
        var detailReads = 0
        val switches = mutableListOf<Boolean>()
        val pages = mutableListOf<String?>()
        val creations = mutableListOf<CollabCreate>()
        val sent = mutableListOf<ExtensionMessagingOutgoing>()
        val reads = mutableListOf<Long>()
        val topics = mutableListOf<String>()
        val stops = mutableListOf<Pair<GroupID, GroupRunID>>()

        override suspend fun list(query: String): List<CollabCandidate> = error("Only the editor lists candidates")

        override suspend fun settings(): CollabSettings {
            settingsError?.let { throw it }
            return setting
        }

        override suspend fun setEnabled(enabled: Boolean): CollabSettings {
            switches += enabled
            setting = setting.copy(enabled = enabled)
            return setting
        }

        override suspend fun sources(): ExtensionMessagingSources {
            discoveries++
            discoveryGate?.await()
            return ExtensionMessagingSources(providers)
        }

        override suspend fun conversations(cursor: String?): ExtensionMessagingConversationPage {
            pages += cursor
            listGate?.await()
            return if (cursor == null) page else next ?: page
        }

        override suspend fun create(input: CollabCreate): CollabDetail {
            creations += input
            createError?.let { throw it }
            return snapshot
        }

        override suspend fun detail(group: GroupID): CollabDetail {
            assertEquals(room, group)
            detailReads++
            val captured = snapshot
            detailGate?.await()
            return captured
        }

        override suspend fun send(group: GroupID, message: ExtensionMessagingOutgoing): ExtensionMessagingSendReceipt {
            assertEquals(room, group)
            sent += message
            sendError?.let { throw it }
            return ExtensionMessagingSendReceipt("accepted")
        }

        override suspend fun markRead(group: GroupID, position: Long) {
            assertEquals(room, group)
            reads += position
            beforeRead(position)
        }

        override suspend fun roundtable(group: GroupID, topic: String): GroupRun {
            assertEquals(room, group)
            topics += topic
            roundtableError?.let { throw it }
            snapshot = snapshot.copy(group = snapshot.group.copy(activeRunId = feedback.id), activeRun = feedback)
            return feedback
        }

        override suspend fun stop(group: GroupID, run: GroupRunID): GroupRun {
            stops += group to run
            snapshot = snapshot.copy(group = snapshot.group.copy(activeRunId = null), activeRun = null)
            return feedback.copy(status = GroupRunStatus.Stopped)
        }
    }
}
