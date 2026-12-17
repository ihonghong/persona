package persona.feature.settings

import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.async
import kotlinx.coroutines.test.runTest
import org.junit.Assert.*
import org.junit.Test
import persona.core.contracts.JsonCodec
import persona.core.contracts.api.ModelRestoreOutcome
import persona.core.contracts.generated.*

class ModelSwitchAllModelTest {
    private fun model(hub: SwitchAllFakeHub): ModelSwitchAllModel {
        var revision = hub.revision
        return ModelSwitchAllModel(hub, { revision }, { revision = hub.catalog().overridesRevision ?: revision })
    }

    @Test fun previewThenApplySendTheSameChoiceWithEveryOptionOff() = runTest {
        val hub = SwitchAllFakeHub()
        val m = model(hub)
        m.loadSources()
        assertEquals(3, m.state.value.sources?.size)
        m.pickSource("launcher.claude")
        assertFalse(m.apply()) // nothing is written before a preview
        m.preview()
        assertNotNull(m.state.value.preview)
        assertTrue(m.state.value.canApply)
        assertTrue(m.apply())
        val (preview, apply) = hub.requests
        assertTrue(preview.dryRun)
        assertFalse(apply.dryRun)
        assertEquals("rev-1", apply.expectedRevision)
        assertEquals(false, apply.followDefaults)
        assertNull(apply.includeBackground)
        assertFalse(JsonCodec.encodeToString(ModelSwitchAllRequest.serializer(), apply).contains("include_background"))
        assertEquals(false, apply.includeOverrides)
        assertNull(apply.model)
        assertEquals(ModelOverrideUndoReceipt("receipt-1"), m.state.value.applied?.undoReceipt)
    }

    @Test fun aChangeToTheChoiceDropsThePreview() = runTest {
        val m = model(SwitchAllFakeHub())
        m.pickSource("launcher.claude")
        m.preview()
        m.choose { it.copy(followDefaults = true) }
        assertNull(m.state.value.preview)
        assertFalse(m.state.value.canApply)
    }

    // #30107 review, on the web: the hub checks the revision before a preview, so a stale one refused everything after.
    @Test fun aConflictReloadsTheCatalogAndTheNextPreviewUsesTheNewRevision() = runTest {
        val hub = SwitchAllFakeHub()
        val m = model(hub)
        m.pickSource("launcher.claude")
        hub.revision = "rev-2" // the models changed elsewhere
        m.preview()
        assertNull(m.state.value.preview)
        assertEquals(R.string.settings_switch_all_conflict, m.state.value.error?.id)
        assertTrue(hub.catalogReads > 0)
        m.preview()
        assertEquals("rev-2", hub.requests.last().expectedRevision)
        assertNotNull(m.state.value.preview)
        assertNull(m.state.value.error)
    }

    @Test fun undoRestoresWithTheReceipt() = runTest {
        val hub = SwitchAllFakeHub()
        val m = model(hub)
        m.pickSource("launcher.claude"); m.preview(); m.apply()
        m.undo()
        assertEquals(listOf(ModelOverrideUndoReceipt("receipt-1")), hub.restored)
        assertNull(m.state.value.applied)
        assertTrue(m.state.value.undone)
    }

    // #30107 review: a failed Undo is said where Undo is, and an expired or outdated receipt takes Undo away.
    @Test fun anExpiredOrOutdatedUndoIsSaidAndUndoGoes() = runTest {
        for ((outcome, text) in listOf(ModelRestoreOutcome.Expired to R.string.settings_switch_all_undo_expired,
            ModelRestoreOutcome.Conflict to R.string.settings_switch_all_undo_conflict)) {
            val hub = SwitchAllFakeHub().apply { restoreAnswer = outcome }
            val m = model(hub)
            m.pickSource("launcher.claude"); m.preview(); m.apply()
            m.undo()
            assertEquals(text, m.state.value.undoError?.id)
            assertNotNull(m.state.value.applied)
            assertNull(m.state.value.applied?.undoReceipt)
            m.undo() // nothing left to send
            assertEquals(1, hub.restored.size)
        }
    }

    // The entry and the page say how many pins a switch leaves alone; an older hub says nothing.
    @Test fun countsPinnedDirectionsAndConversations() = runTest {
        val hub = SwitchAllFakeHub().apply {
            pins = mutableListOf(ModelDirectionPin(SessionID("lead-1"), "launcher.claude", "claude-default"))
            leads = listOf(ModelDirectionLead(SessionID("lead-1"), "Release lead", pinned = true), ModelDirectionLead(SessionID("lead-2"), "Docs lead"))
            picks = listOf(conversationPick("lead-1", "Release lead", true, ModelConversationRole.Supervisor),
                conversationPick("c1", "Trip plan", true), conversationPick("c2", "Notes", false))
        }
        val m = model(hub)
        m.loadPins()
        assertEquals(1, m.state.value.pinnedDirections)
        assertEquals(1, m.state.value.pinnedConversations) // the lead counts once, as a direction
        val old = model(SwitchAllFakeHub())
        old.loadPins()
        assertEquals(0, old.state.value.pinnedDirections + old.state.value.pinnedConversations)
        assertNull(old.state.value.pins)
    }

    @Test fun pinsAndUnpinsADirectionAndSaysSo() = runTest {
        val hub = SwitchAllFakeHub().apply {
            pins = mutableListOf()
            leads = listOf(ModelDirectionLead(SessionID("lead-2"), "Docs lead"))
            picks = emptyList()
        }
        val m = model(hub)
        m.loadSources(); m.loadPins()
        m.editPin(ModelPinDraft("lead-2", "Docs lead", "launcher.claude", "claude-default"))
        val saved = m.savePin { if (it == "launcher.claude") "Claude Code" else it }
        assertEquals(R.string.settings_switch_all_direction_pin_saved, saved?.id)
        assertEquals(listOf("Docs lead", "Claude Code · claude-default"), saved?.args)
        assertNull(m.state.value.pinDraft)
        assertEquals(1, m.state.value.pinnedDirections)
        val cleared = m.clearPin(ModelDirectionLead(SessionID("lead-2"), "Docs lead", pinned = true))
        assertEquals(R.string.settings_switch_all_direction_pin_cleared, cleared?.id)
        assertEquals(listOf("Docs lead"), cleared?.args)
        assertEquals(0, m.state.value.pinnedDirections)
        assertEquals(listOf("PUT lead-2 launcher.claude claude-default", "DELETE lead-2"), hub.pinCalls)
    }

    // The hub replaces a whole pin on PUT, so editing one keeps the effort it was pinned with (#30537 review).
    @Test fun editingAPinKeepsItsEffort() = runTest {
        val hub = SwitchAllFakeHub().apply {
            pins = mutableListOf(ModelDirectionPin(SessionID("lead-1"), "launcher.claude", "claude-default", "high"))
            leads = listOf(ModelDirectionLead(SessionID("lead-1"), "Release lead", pinned = true))
            picks = emptyList()
        }
        val m = model(hub)
        m.loadSources(); m.loadPins()
        m.editPin(ModelPinDraft("lead-1", "Release lead", "launcher.claude", "claude-small", effort = "high"))
        val saved = m.savePin { if (it == "launcher.claude") "Claude Code" else it }
        assertEquals(listOf(ModelDirectionPinRequest("launcher.claude", "claude-small", "high")), hub.pinRequests)
        assertEquals(listOf("Release lead", "Claude Code · claude-small · high"), saved?.args)
        assertEquals("high", m.state.value.pins?.pins?.single()?.effort)
    }

    // The hub keeps a former lead's pin but skips only current leads, so only theirs count (#30537 review); a
    // former lead's own pinned pick counts as a conversation, and an older hub without leads counts every pin.
    @Test fun countsOnlyCurrentLeadsPins() = runTest {
        val hub = SwitchAllFakeHub().apply {
            pins = mutableListOf(ModelDirectionPin(SessionID("lead-1"), "launcher.claude"), ModelDirectionPin(SessionID("former"), "launcher.claude"))
            leads = listOf(ModelDirectionLead(SessionID("lead-1"), "Release lead", pinned = true))
            picks = listOf(conversationPick("former", "Old direction", true), conversationPick("lead-1", "Release lead", true, ModelConversationRole.Supervisor))
        }
        val m = model(hub)
        m.loadPins()
        assertEquals(1, m.state.value.pinnedDirections)
        assertEquals(1, m.state.value.pinnedConversations)
        hub.leads = null
        m.loadPins()
        assertEquals(2, m.state.value.pinnedDirections)
        assertEquals(0, m.state.value.pinnedConversations)
    }

    @Test fun onlyLauncherSourcesThatAreUpCanBePinned() = runTest {
        val m = model(SwitchAllFakeHub())
        m.loadSources()
        assertEquals(listOf("launcher.claude", "launcher.codex"), m.state.value.pinSources.map { it.provider })
    }

    // Audit A11: the cross-agent setting is saved at once and drops the preview; a failure puts it back.
    @Test fun followingToAnotherKindOfAgentIsSavedAtOnceAndDropsThePreview() = runTest {
        val hub = SwitchAllFakeHub().apply { across = persona.core.contracts.api.ModelFollowAcrossAgents(on = false, segments = false) }
        val m = model(hub)
        m.loadAcross()
        assertEquals(false, m.state.value.across?.on)
        m.pickSource("launcher.claude")
        m.preview()
        assertNotNull(m.state.value.preview)
        assertNull(m.setAcross(true))
        assertEquals(listOf(true), hub.acrossSaves)
        assertEquals(persona.core.contracts.api.ModelFollowAcrossAgents(on = true, segments = false), m.state.value.across)
        assertNull(m.state.value.preview)
        assertFalse(m.state.value.acrossBusy)
        // The switch request itself never carries it.
        m.preview()
        assertEquals(hub.requests.first(), hub.requests.last())

        hub.acrossFails = true
        assertEquals(R.string.settings_switch_all_across_save_failed, m.setAcross(false)?.id)
        assertEquals(true, m.state.value.across?.on)
    }

    @Test fun aHubWithoutTheCrossAgentSettingShowsNoSwitch() = runTest {
        val m = model(SwitchAllFakeHub())
        m.loadAcross()
        assertNull(m.state.value.across)
        assertNull(m.setAcross(true))
    }

    // Audit A15: the list of conversations that will follow is folded until asked for.
    @Test fun theConversationsThatWillFollowAreFoldedUntilOpened() = runTest {
        val m = model(SwitchAllFakeHub())
        assertFalse(m.state.value.conversationsOpen)
        m.toggleConversations()
        assertTrue(m.state.value.conversationsOpen)
    }

    // Audit A8: balanced pool mode requires 2-3 sources (at least 2 launcher/managed), sends sources[], and hides on older hubs.
    @Test fun balancedModeRequiresTwoLaunchersSendsSourcesAndHidesOnOlderHub() = runTest {
        val oldHub = SwitchAllFakeHub().apply { balancedSourcesSupported = false }
        val oldModel = model(oldHub)
        oldModel.loadSources()
        assertFalse(oldModel.state.value.balancedSupported)
        assertFalse(oldModel.state.value.isBalanced)

        val hub = SwitchAllFakeHub().apply {
            switchAnswer = { req ->
                persona.core.contracts.api.ModelSwitchAllOutcome.Done(
                    switchResult(req.dryRun).copy(willCreateProfile = true, activeProfileId = ModelSwitchProfileID("balanced"), activeProfileName = "Balanced"),
                )
            }
        }
        val m = model(hub)
        m.loadSources()
        assertTrue(m.state.value.balancedSupported)
        // Default mode stays Single.
        assertEquals(ModelSwitchAllMode.Single, m.state.value.choice.mode)
        m.pickMode(ModelSwitchAllMode.Balanced)
        assertTrue(m.state.value.isBalanced)
        assertFalse(m.state.value.canPreview)
        m.toggleBalancedSource("launcher.claude")
        assertFalse(m.state.value.canPreview)
        m.toggleBalancedSource("launcher.codex")
        m.pickBalancedModel("launcher.claude", "claude-default")
        assertTrue(m.state.value.canPreview)

        m.preview()
        val req = hub.requests.last()
        assertEquals("launcher.claude", req.provider)
        assertEquals(true, req.includeTiers)
        assertEquals(listOf(
            ModelSwitchSourceTarget("launcher.claude", model = "claude-default"),
            ModelSwitchSourceTarget("launcher.codex"),
        ), req.sources)
        assertTrue(m.state.value.canApply)
        assertTrue(m.apply())
        assertEquals(listOf(
            ModelSwitchSourceTarget("launcher.claude", model = "claude-default"),
            ModelSwitchSourceTarget("launcher.codex"),
        ), hub.requests.last().sources)
        m.undo()
        assertEquals(listOf(ModelOverrideUndoReceipt("receipt-1")), hub.restored)
    }

    // Audit A4: tiers_mode sub-option defaults off, requires include_tiers in single-source mode, omits in balanced
    // mode, and flags the preview when balanced pools will be replaced.
    @Test fun tiersModeSubOptionRequiresIncludeTiersAndSurfacesReplaceBalancedPreview() = runTest {
        val hub = SwitchAllFakeHub().apply {
            switchAnswer = { req ->
                val base = switchResult(req.dryRun)
                val changes = if (req.tiersMode == ModelSwitchTiersMode.All) {
                    base.changes + ModelSwitchChange(
                        ModelSwitchTargetKind.Preset, ModelSwitchTargetID("economy"), "economy",
                        ModelSwitchBinding("launcher.codex", "Codex", "codex-model", "low"),
                        ModelSwitchBinding("launcher.claude", "Claude Code", "claude-default", "low"),
                    )
                } else {
                    base.changes
                }
                persona.core.contracts.api.ModelSwitchAllOutcome.Done(base.copy(changes = changes))
            }
        }
        val m = model(hub)
        m.loadSources()
        m.pickSource("launcher.claude")

        // Cannot turn on replaceBalancedTiers while includeTiers is off; request omits tiersMode.
        assertFalse(m.state.value.choice.replaceBalancedTiers)
        m.setReplaceBalancedTiers(true)
        assertFalse(m.state.value.choice.replaceBalancedTiers)
        m.preview()
        assertNull(hub.requests.last().tiersMode)
        assertFalse(m.state.value.showsReplaceBalancedPreview)

        // Enabling includeTiers keeps replaceBalancedTiers off by default -> KeepBalanced.
        m.setIncludeTiers(true)
        assertFalse(m.state.value.choice.replaceBalancedTiers)
        m.preview()
        assertEquals(true, hub.requests.last().includeTiers)
        assertEquals(ModelSwitchTiersMode.KeepBalanced, hub.requests.last().tiersMode)
        assertFalse(m.state.value.showsReplaceBalancedPreview)

        // Enabling replaceBalancedTiers sends All and sets showsReplaceBalancedPreview when preset changes return.
        m.setReplaceBalancedTiers(true)
        assertTrue(m.state.value.choice.replaceBalancedTiers)
        m.preview()
        assertEquals(ModelSwitchTiersMode.All, hub.requests.last().tiersMode)
        assertTrue(m.state.value.showsReplaceBalancedPreview)

        // Switching to balanced mode drops the preview and omits tiersMode on request.
        m.pickMode(ModelSwitchAllMode.Balanced)
        assertFalse(m.state.value.showsReplaceBalancedPreview)
        m.toggleBalancedSource("launcher.claude")
        m.toggleBalancedSource("launcher.codex")
        m.preview()
        assertNull(hub.requests.last().tiersMode)
        assertFalse(m.state.value.showsReplaceBalancedPreview)

        // Switching back to single mode keeps the choice; turning includeTiers off clears replaceBalancedTiers.
        m.pickMode(ModelSwitchAllMode.Single)
        assertTrue(m.state.value.choice.replaceBalancedTiers)
        m.setIncludeTiers(false)
        assertFalse(m.state.value.choice.includeTiers)
        assertFalse(m.state.value.choice.replaceBalancedTiers)
    }

    @Test fun includeBackgroundDefaultsOffOmitsFieldAndPropagatesToBothModesWhenOptedIn() = runTest {
        val hub = SwitchAllFakeHub()
        val m = model(hub)
        m.loadSources()
        assertTrue(m.state.value.backgroundOptInSupported)
        assertFalse(m.state.value.choice.includeBackground)

        m.pickSource("launcher.claude")
        m.preview()
        val defaultReq = hub.requests.last()
        assertNull(defaultReq.includeBackground)
        assertFalse(JsonCodec.encodeToString(ModelSwitchAllRequest.serializer(), defaultReq).contains("include_background"))
        assertEquals(ModelSwitchSkipCode.BackgroundKept, m.state.value.preview?.skipped?.single()?.code)

        // Balanced mode with includeBackground off also omits include_background in serialized JSON.
        m.pickMode(ModelSwitchAllMode.Balanced)
        m.toggleBalancedSource("launcher.claude")
        m.toggleBalancedSource("launcher.codex")
        m.preview()
        val defaultBalancedReq = hub.requests.last()
        assertNull(defaultBalancedReq.includeBackground)
        assertFalse(JsonCodec.encodeToString(ModelSwitchAllRequest.serializer(), defaultBalancedReq).contains("include_background"))

        // Opting in sends include_background: true in both single-source and balanced modes.
        m.pickMode(ModelSwitchAllMode.Single)
        m.setIncludeBackground(true)
        assertNull(m.state.value.preview)
        m.preview()
        val optedInSingle = hub.requests.last()
        assertEquals(true, optedInSingle.includeBackground)
        assertTrue(JsonCodec.encodeToString(ModelSwitchAllRequest.serializer(), optedInSingle).contains("\"include_background\":true"))

        m.pickMode(ModelSwitchAllMode.Balanced)
        m.preview()
        val optedInBalanced = hub.requests.last()
        assertEquals(true, optedInBalanced.includeBackground)
        assertTrue(JsonCodec.encodeToString(ModelSwitchAllRequest.serializer(), optedInBalanced).contains("\"include_background\":true"))

        // Turning it off again omits include_background once more.
        m.setIncludeBackground(false)
        m.preview()
        val optedOutReq = hub.requests.last()
        assertNull(optedOutReq.includeBackground)
        assertFalse(JsonCodec.encodeToString(ModelSwitchAllRequest.serializer(), optedOutReq).contains("include_background"))
    }

    @Test fun olderManagerWithoutBackgroundOptInBlocksToggleAndOmitsIncludeBackground() = runTest {
        val hub = SwitchAllFakeHub().apply { backgroundOptInSupported = null }
        val m = model(hub)
        m.loadSources()
        assertFalse(m.state.value.backgroundOptInSupported)

        // Attempt to turn on includeBackground is ignored when the Manager does not advertise background_opt_in.
        m.setIncludeBackground(true)
        assertFalse(m.state.value.choice.includeBackground)

        m.pickSource("launcher.claude")
        m.preview()
        val singleReq = hub.requests.last()
        assertNull(singleReq.includeBackground)
        assertFalse(JsonCodec.encodeToString(ModelSwitchAllRequest.serializer(), singleReq).contains("include_background"))
        assertFalse(m.state.value.canApply)
        assertFalse(m.apply())
        assertEquals(1, hub.requests.size)
        m.confirmLegacyBackgroundSwitch(true)
        assertTrue(m.state.value.legacyBackgroundConfirmed)
        assertFalse(m.state.value.canApply) // Confirmation invalidates the earlier preview.
        m.preview()
        assertTrue(m.state.value.canApply)
        assertTrue(m.apply())
        val applied = hub.requests.last()
        assertFalse(applied.dryRun)
        assertNull(applied.includeBackground)
        assertFalse(JsonCodec.encodeToString(ModelSwitchAllRequest.serializer(), applied).contains("include_background"))

        m.confirmLegacyBackgroundSwitch(true)
        m.close()
        assertFalse(m.state.value.legacyBackgroundConfirmed)
        assertNull(m.state.value.preview)
        assertFalse(m.state.value.canApply)
        m.confirmLegacyBackgroundSwitch(true)
        m.loadSources(force = true)
        assertFalse(m.state.value.legacyBackgroundConfirmed)
        assertNull(m.state.value.preview)

        m.pickMode(ModelSwitchAllMode.Balanced)
        m.toggleBalancedSource("launcher.claude")
        m.toggleBalancedSource("launcher.codex")
        m.preview()
        val balancedReq = hub.requests.last()
        assertNull(balancedReq.includeBackground)
        assertFalse(JsonCodec.encodeToString(ModelSwitchAllRequest.serializer(), balancedReq).contains("include_background"))
    }

    @Test fun closingWhilePreviewIsInFlightDiscardsItsResponse() = runTest {
        val started = CompletableDeferred<Unit>()
        val gate = CompletableDeferred<Unit>()
        val hub = SwitchAllFakeHub().apply {
            switchStarted = started
            switchGate = gate
        }
        val m = model(hub)
        m.loadSources()
        m.pickSource("launcher.claude")

        val pending = async { m.preview() }
        started.await()
        m.close()
        gate.complete(Unit)
        pending.await()

        assertNull(m.state.value.preview)
        assertNull(m.state.value.busy)
        assertNull(m.state.value.error)
        assertFalse(m.state.value.legacyBackgroundConfirmed)
    }
}
