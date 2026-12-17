package persona.feature.settings

import kotlinx.coroutines.CompletableDeferred
import persona.core.contracts.api.*
import persona.core.contracts.generated.*

/** A hub for Switch all models tests: the catalog's revision, and answers the test chooses. */
internal class SwitchAllFakeHub(var revision: String = "rev-1") : ModelConfiguration {
    val requests = mutableListOf<ModelSwitchAllRequest>()
    val restored = mutableListOf<ModelOverrideUndoReceipt>()
    var catalogReads = 0
    var switchAnswer: (ModelSwitchAllRequest) -> ModelSwitchAllOutcome = { request ->
        if (request.expectedRevision != revision) ModelSwitchAllOutcome.Conflict
        else ModelSwitchAllOutcome.Done(switchResult(request.dryRun))
    }
    var switchStarted: CompletableDeferred<Unit>? = null
    var switchGate: CompletableDeferred<Unit>? = null
    var restoreAnswer: ModelRestoreOutcome = ModelRestoreOutcome.Restored
    /** Null: an older hub without direction pins or conversation picks (Unsupported). */
    var pins: MutableList<ModelDirectionPin>? = null
    /** Every direction lead; null as an older hub leaves the list out. */
    var leads: List<ModelDirectionLead>? = null
    var picks: List<ModelConversationPick>? = null
    val pinCalls = mutableListOf<String>()
    /** Every PUT body, as sent. */
    val pinRequests = mutableListOf<ModelDirectionPinRequest>()
    /**
     * Each pin read waits two frames first, as a network call does, so a screen recomposes in the middle of a save.
     * Only for calls made from a composition's scope, which has the frame clock.
     */
    var framesOnPinRead = false
    /** assistant.follow_defaults_across_agents; null: a hub without it. */
    var across: ModelFollowAcrossAgents? = null
    var acrossFails = false
    val acrossSaves = mutableListOf<Boolean>()

    override suspend fun followAcrossAgents() = across
    override suspend fun setFollowAcrossAgents(on: Boolean): ModelFollowAcrossAgents {
        acrossSaves += on
        if (acrossFails) throw java.io.IOException("offline")
        return (across ?: throw ModelConfigurationUnsupported()).copy(on = on).also { across = it }
    }

    override suspend fun directionPins(): ModelDirectionPins {
        if (framesOnPinRead) repeat(2) { androidx.compose.runtime.withFrameNanos { } }
        return ModelDirectionPins(pins?.toList() ?: throw ModelConfigurationUnsupported(), leads = leads)
    }
    override suspend fun putDirectionPin(direction: String, request: ModelDirectionPinRequest): ModelDirectionPin {
        pinCalls += "PUT $direction ${request.provider} ${request.model}"
        pinRequests += request
        val pin = ModelDirectionPin(SessionID(direction), request.provider, request.model, request.effort)
        val list = pins ?: throw ModelConfigurationUnsupported()
        list.removeAll { it.directionId.raw == direction }
        list += pin
        return pin
    }
    override suspend fun deleteDirectionPin(direction: String) {
        pinCalls += "DELETE $direction"
        pins?.removeAll { it.directionId.raw == direction }
    }
    override suspend fun conversationPicks(): ModelConversationPicks =
        ModelConversationPicks(picks ?: throw ModelConfigurationUnsupported(), emptyList())

    override suspend fun catalog(): ModelCatalog {
        catalogReads++
        return ModelCatalog(listOf(ModelPurpose("assistant", "Persona chat default", effective = ModelBinding(model = "api-model"))),
            overridesRevision = revision, switchAll = true)
    }
    override suspend fun purpose(id: String): ModelPurposeDetail = throw ModelPurposeNotFound(id)
    override suspend fun save(purpose: ModelPurpose, draft: ModelConfigurationDraft) = ModelPurposeSave.Conflict
    override suspend fun providerModels(provider: String, refresh: Boolean, machine: String?): ProviderModels? = null
    var balancedSourcesSupported: Boolean = true
    var backgroundOptInSupported: Boolean? = true
    override suspend fun switchSources() = switchSourcesFixture.copy(
        balanced = balancedSourcesSupported,
        backgroundOptIn = backgroundOptInSupported,
    )
    override suspend fun switchAll(request: ModelSwitchAllRequest): ModelSwitchAllOutcome {
        requests += request
        switchStarted?.complete(Unit)
        switchGate?.await()
        return switchAnswer(request)
    }
    override suspend fun restoreOverrides(receipt: ModelOverrideUndoReceipt): ModelRestoreOutcome {
        restored += receipt
        return restoreAnswer
    }
}

internal val switchSourcesFixture = ModelSwitchSources(listOf(
    ModelSwitchSource("launcher.claude", "Claude Code", ModelSwitchSourceGroup.Launcher, agent = "claude",
        health = ModelSwitchSourceHealth.Ok, quotaLeftPercent = 62, defaultModel = "claude-default",
        models = listOf(ModelSwitchSourceModel(ModelSwitchModelID("claude-default"), "Claude default", efforts = listOf("low", "medium", "high")))),
    ModelSwitchSource("launcher.codex", "Codex", ModelSwitchSourceGroup.Launcher, agent = "codex",
        health = ModelSwitchSourceHealth.Limited, healthNote = "Quota 12% left", models = listOf(ModelSwitchSourceModel(ModelSwitchModelID("codex-model")))),
    ModelSwitchSource("api.fixture", "Fixture API", ModelSwitchSourceGroup.API, health = ModelSwitchSourceHealth.Down,
        models = listOf(ModelSwitchSourceModel(ModelSwitchModelID("api-model")))),
), balanced = true, backgroundOptIn = true)

internal fun switchResult(dryRun: Boolean) = ModelSwitchAllResult(
    dryRun = dryRun, applied = !dryRun, revision = "rev-after",
    target = ModelSwitchBinding("launcher.claude", "Claude Code"),
    changes = listOf(
        ModelSwitchChange(ModelSwitchTargetKind.Default, ModelSwitchTargetID("assistant"), "Persona chat default",
            ModelSwitchBinding("api.fixture", "Fixture API", "api-model"), ModelSwitchBinding("launcher.claude", "Claude Code", "claude-default")),
        ModelSwitchChange(ModelSwitchTargetKind.Default, ModelSwitchTargetID("agent.new"), "Coding and execution Agent default",
            ModelSwitchBinding("launcher.codex", "Codex", "codex-model", "xhigh"), ModelSwitchBinding("launcher.claude", "Claude Code", "claude-default", "high")),
    ),
    skipped = listOf(ModelSwitchSkipped(ModelSwitchTargetKind.Default, ModelSwitchTargetID("kb"), "Lightweight background processing default",
        ModelSwitchSkipCode.BackgroundKept, "Kept unchanged by default: frequent background processing calls can trigger rate limits or risk controls on sign-in subscription launchers. Turn on \"Also switch background processing models\" to include it.")),
    conversations = emptyList(),
    undoReceipt = if (dryRun) null else ModelOverrideUndoReceipt("receipt-1"),
)


/** The conversations a preview with follow_defaults lists: the main one, a supervisor handed off, one on a new launcher. */
internal val followingPicks = listOf(
    ModelConversationPick(SessionID("main-1"), MachineID("pro"), "Persona", ModelSwitchBinding("launcher.claude", "Claude Code", "claude-small"),
        ModelConversationRole.Main, source = ModelPickSource.App, pickedAt = "2026-12-01T08:00:00Z"),
    ModelConversationPick(SessionID("lead-1"), MachineID("pro"), "Release lead", ModelSwitchBinding("launcher.codex", "Codex", "codex-model"),
        ModelConversationRole.Supervisor, source = ModelPickSource.Tier, otherEngine = true),
    ModelConversationPick(SessionID("chat-1"), MachineID("pro"), "Notes", ModelSwitchBinding("launcher.claude-work", "Claude Code (work)", "claude-small"),
        ModelConversationRole.Other, pickedAt = "2026-12-01T09:00:00Z", launcherChange = true),
)

internal fun conversationPick(id: String, title: String, pinned: Boolean, role: ModelConversationRole = ModelConversationRole.Other) =
    ModelConversationPick(SessionID(id), MachineID("pro"), title, ModelSwitchBinding("launcher.codex", "Codex", "codex-model"), role, pinned = pinned)
