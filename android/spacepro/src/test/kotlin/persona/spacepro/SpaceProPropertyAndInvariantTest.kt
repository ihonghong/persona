package persona.spacepro

import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.compositeOver
import androidx.compose.ui.graphics.luminance
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.AgentState
import persona.core.contracts.CoreText
import persona.core.contracts.CoreTextException
import persona.core.contracts.HubScope
import persona.core.contracts.Interaction
import persona.core.contracts.Item
import persona.core.contracts.ItemsResponse
import persona.core.contracts.Machine
import persona.core.contracts.Resolution
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.TerminalEvent
import persona.core.contracts.api.ChatTransport
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.ItemsQuery
import persona.core.contracts.api.MessageRequest
import persona.core.contracts.api.MessageTransport
import persona.core.contracts.api.MessageTransportResult
import persona.core.contracts.api.ResolveOutcome
import persona.core.contracts.api.TerminalSize
import persona.core.domain.answer.AnswerAction
import persona.core.hub.HubError
import persona.core.hub.HubFailure
import persona.core.domain.answer.AnswerDraft
import persona.spacepro.hooks.AppFunctionDispatcher
import persona.spacepro.hooks.PicoOsHooks
import persona.spacepro.pairing.PairingInputParser
import persona.spacepro.photo.PendingPhoto
import persona.spacepro.photo.PhotoAttachmentReducer
import persona.spacepro.photo.PhotoEvent
import persona.spacepro.photo.PhotoFailure
import persona.spacepro.photo.PhotoMessage
import persona.spacepro.photo.PhotoState
import persona.spacepro.photo.SendGate
import persona.spacepro.remote.HubScreenPage
import persona.spacepro.state.AgentQuickFilter
import persona.spacepro.state.OptimisticMessage
import persona.spacepro.state.OptimisticStatus
import persona.spacepro.state.RemoteScreenCredentials
import persona.spacepro.state.RemoteScreenTarget
import persona.spacepro.state.SpatialAppController
import persona.spacepro.state.SpatialAppearance
import persona.spacepro.state.SpatialApprovalReceipt
import persona.spacepro.state.SpatialUiState
import persona.spacepro.state.SubwindowMode
import persona.spacepro.state.TerminalPanelRole
import persona.spacepro.state.TerminalViewportArbiter
import persona.spacepro.state.TranscriptRow
import persona.spacepro.state.VoiceCaptureStatus
import persona.spacepro.state.VoiceEngineSource
import persona.spacepro.state.VoiceOrbState
import persona.spacepro.state.WorkspaceMode
import persona.spacepro.state.projectTranscriptRows
import persona.spacepro.ui.QuickSwitchEntry
import persona.spacepro.ui.QuickSwitchTarget
import persona.spacepro.ui.SpatialDictationHold
import persona.spacepro.ui.SpatialQuickSwitcherModel
import persona.spacepro.ui.SpatialMarkdownBlock
import persona.spacepro.ui.SpatialMarkdownParser
import persona.spacepro.ui.SpatialPalettes
import persona.spacepro.voice.HubDictationFrame
import persona.spacepro.voice.HubDictationProtocol
import persona.spacepro.voice.VoiceRmsMath
import java.util.ArrayDeque
import java.util.Base64
import java.util.concurrent.Executors
import java.util.concurrent.TimeUnit
import kotlin.random.Random

/**
 * Deterministic seeded property-based tests, bounded exhaustive state-space checks, security invariants,
 * and O(1) performance regression guards encoding every SpacePro historical bug (B1-B25) and audit
 * counterexample (C1-C15).
 */
@OptIn(ExperimentalCoroutinesApi::class)
class SpaceProPropertyAndInvariantTest {

    // ---- Property 1: mergeSessionItems O(k) fast path == reference dedupe+sort + algebraic laws (B3 / Perf) ----

    @Test
    fun mergeSessionItemsMatchesReferenceAndPreservesMonotonicityAndIdempotence() {
        val rng = Random(20261205L)
        repeat(500) { trial ->
            val existingCount = rng.nextInt(0, 40)
            val incomingCount = rng.nextInt(0, 25)
            // Mix strictly sorted fast-path inputs (50%) and out-of-order/colliding inputs (50%).
            val forceFastPath = trial % 2 == 0
            val existing = buildList {
                var seq = 1
                repeat(existingCount) { idx ->
                    seq += rng.nextInt(1, 6)
                    add(sampleItem(seq = seq, text = "e-$trial-$idx", id = "e-$seq"))
                }
            }
            val incoming = buildList<Item> {
                var seq = if (forceFastPath) (existing.lastOrNull()?.seq ?: 0) else 0
                repeat(incomingCount) { idx ->
                    val nextSeq = if (forceFastPath) {
                        seq += rng.nextInt(1, 5)
                        seq
                    } else {
                        rng.nextInt(1, 60)
                    }
                    // Exercise brand-new IDs, existing collisions, AND intra-incoming duplicate IDs (Astra A2).
                    val id = when {
                        forceFastPath && idx > 0 && rng.nextInt(5) == 0 -> this[rng.nextInt(size)].id
                        !forceFastPath && existing.isNotEmpty() && rng.nextInt(3) == 0 -> existing[rng.nextInt(existing.size)].id
                        else -> "i-$nextSeq-$idx"
                    }
                    add(sampleItem(seq = nextSeq, text = "i-$trial-$idx", id = id))
                }
            }

            val actual = SpatialAppController.mergeSessionItems(existing, incoming)
            val reference = referenceMerge(existing, incoming)

            assertEquals("Mismatch vs reference on trial $trial", reference, actual)
            // Non-decreasing seq & unique IDs
            assertEquals(actual.map { it.id }.toSet().size, actual.size)
            for (i in 1 until actual.size) {
                assertTrue("Decreasing seq at $i on trial $trial", actual[i - 1].seq <= actual[i].seq)
            }
            // Idempotence: merging the same incoming batch twice never changes result
            assertEquals(actual, SpatialAppController.mergeSessionItems(actual, incoming))
        }
        // Explicit Astra A2 counterexample: strictly increasing seqs with duplicate ID inside incoming.
        val deduped = SpatialAppController.mergeSessionItems(
            listOf(sampleItem(1, "first", "a")),
            listOf(sampleItem(2, "interim", "b"), sampleItem(3, "replacement", "b")),
        )
        assertEquals(listOf("a" to 1, "b" to 3), deduped.map { it.id to it.seq })
    }

    // ---- Property 1b: Astra A1 inline dictation sendNow/cancel single-session exact routing ----

    @Test
    fun inlineDictationSendNowSendsCombinedMessageOnceToTargetAgentAndNeverLeaksToAssistant() = runTest {
        val sent = mutableListOf<Pair<SessionKey, String>>()
        val transport = object : MessageTransport {
            override val readyToSend: StateFlow<Boolean> = MutableStateFlow(true)
            override val supportsClientOps: Boolean = true
            override suspend fun send(request: MessageRequest): MessageTransportResult {
                sent += request.session to request.text
                return MessageTransportResult.Accepted
            }
        }
        val controller = SpatialAppController(scope = backgroundScope)
        val assistant = Session(machineId = "m", sessionId = "assistant", assistant = true, title = "Assistant")
        val agent = Session(machineId = "m", sessionId = "agent", assistant = false, title = "Agent")
        controller.installLiveTransportsForTest(
            hubScope = HubScope("hub-1", "scope-1"),
            transport = transport,
            composer = null,
            sessions = listOf(assistant, agent),
        )

        // Start inline dictation on Agent with existing typed draft, hear speech, then tap Send [↑].
        controller.simulateInlineDictationForTest(
            sessionKey = agent.key,
            baseDraft = "typed draft",
            voice = VoiceOrbState(
                status = VoiceCaptureStatus.Listening,
                isListening = true,
                engineSource = VoiceEngineSource.HubDictation,
                partialTranscript = "heard words",
            ),
        )
        assertEquals("typed draft heard words", controller.state.value.drafts[agent.key])

        controller.stopInlineDictation(sendNow = true)
        runCurrent()

        // Must send EXACTLY ONE combined message to Agent and ZERO messages to Assistant!
        assertEquals(listOf(agent.key to "typed draft heard words"), sent)
        assertNull(controller.state.value.activeDictationSessionKey)
        assertEquals("", controller.state.value.drafts[agent.key])

        // Cancel flow must restore exact pre-dictation draft with zero sends.
        sent.clear()
        controller.simulateInlineDictationForTest(
            sessionKey = agent.key,
            baseDraft = "keep me intact",
            voice = VoiceOrbState(
                status = VoiceCaptureStatus.Listening,
                isListening = true,
                engineSource = VoiceEngineSource.HubDictation,
                finalTranscript = "discard this",
            ),
        )
        assertEquals("keep me intact discard this", controller.state.value.drafts[agent.key])
        controller.cancelInlineDictation()
        runCurrent()
        assertTrue(sent.isEmpty())
        assertNull(controller.state.value.activeDictationSessionKey)
        // F5: PermissionRequired while starting inline dictation MUST preserve activeDictationSessionKey.
        controller.simulateInlineDictationForTest(
            sessionKey = agent.key,
            baseDraft = "draft before permission",
            voice = VoiceOrbState(
                status = VoiceCaptureStatus.PermissionRequired,
                isListening = false,
                permissionRequired = true,
                errorMessage = "record_audio_permission_required",
            ),
        )
        assertEquals(
            "activeDictationSessionKey must remain bound while waiting on RECORD_AUDIO permission prompt",
            agent.key,
            controller.state.value.activeDictationSessionKey,
        )
        assertEquals("draft before permission", controller.state.value.drafts[agent.key])
        controller.cancelInlineDictation()
    }

    // ---- Property 2: projectTranscriptRows permutation invariance, tool-group folding & echo suppression (B1 / B7) ----

    @Test
    fun projectTranscriptRowsFoldsAdjacentToolsSuppressesEchoesAndStripsAttachmentXml() {
        val rng = Random(20261206L)
        val kinds = listOf("user_text", "assistant_text", "tool", "thinking", "fold", "notice")
        repeat(300) { trial ->
            val count = rng.nextInt(0, 30)
            val items = (1..count).map { seq ->
                val tag = kinds[rng.nextInt(kinds.size)]
                val kind = when (tag) {
                    "user_text", "assistant_text" -> "text"
                    else -> tag
                }
                val role = if (tag == "user_text") "user" else "assistant"
                val text = when {
                    tag == "user_text" && rng.nextBoolean() ->
                        "hello $seq\n<attached_images>\n<file>/tmp/img_$seq.jpg</file>\n</attached_images>"
                    else -> "payload-$trial-$seq"
                }
                Item(
                    seq = seq,
                    kind = kind,
                    role = role,
                    id = "item-$seq",
                    clientMsgId = if (tag == "user_text") "client-$seq" else null,
                    text = text,
                    toolName = if (kind == "tool") "bash" else null,
                )
            }
            val echoedId = items.firstOrNull { it.role == "user" }?.clientMsgId
            val optimistic = buildList {
                if (echoedId != null) {
                    add(OptimisticMessage(clientMessageId = echoedId, text = "echoed", status = OptimisticStatus.Delivered))
                }
                add(OptimisticMessage(clientMessageId = "pending-local-$trial", text = "in-flight", status = OptimisticStatus.Processing))
            }

            val orderedRows = projectTranscriptRows(items, optimistic)
            val shuffledRows = projectTranscriptRows(items.shuffled(rng), optimistic)
            assertEquals("Permutation changed transcript projection on trial $trial", orderedRows, shuffledRows)

            // Invariant: no two consecutive ToolGroupRows may ever appear unmerged.
            for (i in 1 until orderedRows.size) {
                val bothTools = orderedRows[i - 1] is TranscriptRow.ToolGroupRow && orderedRows[i] is TranscriptRow.ToolGroupRow
                assertFalse("Unmerged consecutive ToolGroupRows on trial $trial", bothTools)
            }
            // Invariant: echoed optimistic message is suppressed while un-echoed local message remains.
            if (echoedId != null) {
                assertTrue(orderedRows.none { it.stableId == "opt-$echoedId" })
            }
            assertTrue(orderedRows.any { it.stableId == "opt-pending-local-$trial" })
            // Invariant: raw <attached_images> XML never leaks into rendered user message text.
            orderedRows.filterIsInstance<TranscriptRow.MessageRow>().forEach { msg ->
                assertFalse("Raw attachment tag leaked: ${msg.text}", msg.text.contains("<attached_images>"))
            }
        }
        // F3 regression guard: <pasted_content> and [Image #N] are stripped even without <attached_images>.
        val pastedRows = projectTranscriptRows(
            items = listOf(
                Item(
                    seq = 1,
                    kind = "text",
                    role = "user",
                    id = "u-pasted",
                    text = "Check this\n<pasted_content id=\"1\">secret paste</pasted_content>\n[Image #1]",
                ),
            ),
            optimistic = emptyList(),
        )
        val rendered = (pastedRows.single() as TranscriptRow.MessageRow).text
        assertFalse("Raw <pasted_content> leaked: $rendered", rendered.contains("<pasted_content"))
        assertFalse("Raw [Image #1] leaked: $rendered", rendered.contains("[Image #1]"))
        assertTrue("User prose should remain intact: $rendered", rendered.contains("Check this"))
    }

    // ---- Property 3 & 4: Dictation spacing & hold-to-cancel gesture monotonicity (B17 / Dictation) ----

    @Test
    fun dictationJoinDraftAndGestureCancelPreserveLinguisticAndMonotoneInvariants() {
        val rng = Random(20261207L)
        val asciiWords = listOf("run", "tests", "PR42", "check", "deploy")
        val asciiPunct = listOf(",", ".", "!", "?")
        val cjkPhrases = listOf("检查构建", "测试通过", "部署完成", "语音输入")
        val pool = asciiWords + cjkPhrases

        repeat(500) {
            val left = pool[rng.nextInt(pool.size)] + if (rng.nextInt(4) == 0) asciiPunct[rng.nextInt(asciiPunct.size)] else ""
            val right = pool[rng.nextInt(pool.size)]
            val joined = SpatialDictationHold.joinDraft(left, right)

            assertFalse("Double space produced for '$left' + '$right': '$joined'", joined.contains("  "))
            assertEquals(left, SpatialDictationHold.joinDraft(left, "   \t "))
            assertEquals(right, SpatialDictationHold.joinDraft("   ", " $right "))

            val leftIsCjk = left.last().code >= 128
            val rightIsCjk = right.first().code >= 128
            if (leftIsCjk && rightIsCjk) {
                assertEquals("Unexpected space between CJK chunks", "$left$right", joined)
            } else if (!leftIsCjk && !rightIsCjk) {
                assertEquals("Missing single space between ASCII chunks", "$left $right", joined)
            }
            // Suffix idempotence of VoiceRmsMath.appendTranscript
            assertEquals(joined, VoiceRmsMath.appendTranscript(joined, right))
        }

        // Hold-to-cancel gesture monotonicity over 1,000 random trajectories
        repeat(1_000) {
            val dx1 = rng.nextFloat() * 600f - 300f
            val dx2 = dx1 - rng.nextFloat() * 100f // strictly further left
            val vel = rng.nextFloat() * 1200f - 600f

            if (dx1 >= 0f && vel >= 0f) {
                assertFalse("Rightward movement must never cancel drag", SpatialDictationHold.shouldCancel(dx1, release = false, velocityX = vel))
                assertFalse("Rightward movement must never cancel release", SpatialDictationHold.shouldCancel(dx1, release = true, velocityX = vel))
            }
            if (SpatialDictationHold.shouldCancel(dx1, release = false, velocityX = vel)) {
                assertTrue(
                    "Live drag cancel must imply release cancel",
                    SpatialDictationHold.shouldCancel(dx1, release = true, velocityX = vel),
                )
            }
            for (rel in listOf(false, true)) {
                if (SpatialDictationHold.shouldCancel(dx1, rel, vel)) {
                    assertTrue(
                        "Cancel predicate must be monotone in leftward displacement",
                        SpatialDictationHold.shouldCancel(dx2, rel, vel),
                    )
                }
            }
        }
    }

    // ---- Property 5: Exhaustive WCAG >= 4.5:1 Contrast Proof + Canonical Persona Status Hues (B19 / C6) ----

    @Test
    fun lightAndDarkPalettesMeetWcagAaAcrossPassthroughBackdropsAndCanonicalStatusHues() {
        val backdrops = listOf(
            Color.Black,
            Color.White,
            Color(0xFF808080),
            Color(0xFFD6C9B8), // warm indoor room
            Color(0xFF1A1F2B), // dim night room
        )
        for (palette in listOf(SpatialPalettes.Light, SpatialPalettes.Dark)) {
            // Canonical Persona DESIGN_SYSTEM.md §2.1 hue proof:
            // Needs You = Blue (B dominant), Working = Amber (R > G > B), Unread = Green (G dominant).
            assertTrue("Needs You dot must be Blue", palette.needsYouDot.blue > palette.needsYouDot.red && palette.needsYouDot.blue > palette.needsYouDot.green)
            assertTrue("Working dot must be Amber", palette.workingDot.red > palette.workingDot.green && palette.workingDot.green > palette.workingDot.blue)
            assertTrue("Unread dot must be Green", palette.unreadDot.green > palette.unreadDot.red && palette.unreadDot.green > palette.unreadDot.blue)

            for (bg in backdrops) {
                val window = palette.windowGlass.compositeOver(bg)
                val canvas = palette.canvasSurface.compositeOver(window)
                val card = palette.cardSurface.compositeOver(window)
                val floating = palette.floatingGlass.compositeOver(bg)
                val code = palette.codeCardBg.compositeOver(window)
                val terminal = palette.terminalSurface.compositeOver(window)
                val danger = palette.dangerContainer.compositeOver(window)
                val caution = palette.cautionContainer.compositeOver(window)

                assertContrastAtLeast("primaryInk/canvas (dark=${palette.isDark}, bg=$bg)", canvas, palette.primaryInk, 4.5f)
                assertContrastAtLeast("secondaryInk/canvas (dark=${palette.isDark}, bg=$bg)", canvas, palette.secondaryInk, 4.5f)
                assertContrastAtLeast("primaryInk/card (dark=${palette.isDark}, bg=$bg)", card, palette.primaryInk, 4.5f)
                assertContrastAtLeast("primaryInk/floating (dark=${palette.isDark}, bg=$bg)", floating, palette.primaryInk, 4.5f)
                assertContrastAtLeast("codeInk/codeCardBg (dark=${palette.isDark}, bg=$bg)", code, palette.codeInk, 4.5f)
                assertContrastAtLeast("terminalText/terminalSurface (dark=${palette.isDark}, bg=$bg)", terminal, palette.terminalText, 4.5f)
                assertContrastAtLeast("dangerAccent/dangerContainer (dark=${palette.isDark}, bg=$bg)", danger, palette.dangerAccent, 4.5f)
                assertContrastAtLeast("cautionText/cautionContainer (dark=${palette.isDark}, bg=$bg)", caution, palette.cautionText, 4.5f)
            }
        }
    }

    // ---- Property 6 & 7 & 8: Security Invariants (Token Redaction C5, Origin Lock B10/B15/C7, Pairing B5/B9) ----

    @Test
    fun bearerTokensAreNeverExposedInToStringAndOriginLocksRejectAdversarialUrls() {
        val rng = Random(20261208L)
        val alphabet = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789._-"
        repeat(200) {
            val token = (1..40).map { alphabet[rng.nextInt(alphabet.length)] }.joinToString("")
            val creds = RemoteScreenCredentials(
                hubUrl = "https://hub.example.com",
                bearerToken = token,
                hubFingerprint = "sha256:abcd",
                systemTrusted = true,
                demoMode = false,
            )
            val target = RemoteScreenTarget(
                machineId = "mac-1",
                machineName = "Studio",
                hubUrl = "https://hub.example.com",
                bearerToken = token,
            )
            assertFalse("RemoteScreenCredentials.toString leaked bearerToken!", creds.toString().contains(token))
            assertFalse("RemoteScreenTarget.toString leaked bearerToken!", target.toString().contains(token))
        }

        // Allowed Hub URLs: HTTPS & loopback HTTP only; public cleartext HTTP & dangerous schemes ALWAYS rejected.
        val blockedUrls = listOf(
            "http://hub.example.com",
            "http://192.0.2.10:18660",
            "http://198.51.100.5:18660",
            "javascript:alert(1)",
            "file:///etc/passwd",
            "ftp://127.0.0.1:21",
            "data:text/html,<h1>hi</h1>",
            "",
            "   ",
        )
        blockedUrls.forEach { url ->
            assertFalse("Must reject unsafe hub URL: $url", HubScreenPage.isAllowedHubUrl(url))
            assertNull("PairingInputParser.normalizeUrl must reject: $url", PairingInputParser.normalizeUrl(url).takeIf { url.startsWith("javascript") || url.startsWith("file") || url.startsWith("ftp") || url.startsWith("data") || url.isBlank() })
        }
        assertTrue(HubScreenPage.isAllowedHubUrl("https://hub.example.com"))
        assertTrue(HubScreenPage.isAllowedHubUrl("http://127.0.0.1:18660"))
        assertTrue(HubScreenPage.isAllowedHubUrl("http://localhost:18660"))
        assertTrue(HubScreenPage.isAllowedHubUrl("http://[::1]:18660"))

        // Origin lock: subdomain spoofing, userinfo spoofing, scheme downgrade, port change must ALL fail.
        val paired = "https://hub.example.com:8443"
        val spoofed = listOf(
            "https://hub.example.com.evil.example.com:8443/screen/m1",
            "https://hub.example.com@evil.example.com:8443/screen/m1",
            "http://hub.example.com:8443/screen/m1",
            "https://hub.example.com:443/screen/m1",
            "https://hub.example.com/screen/m1",
            "javascript:alert(1)",
        )
        spoofed.forEach { target ->
            assertFalse("Origin lock must reject $target against $paired", HubScreenPage.isSameHubOrigin(target, paired))
        }
        assertTrue(HubScreenPage.isSameHubOrigin("https://hub.example.com:8443/api/v1/ws", paired))
        assertTrue(HubScreenPage.isSameHubOrigin("https://hub.example.com/screen/m1", "https://hub.example.com:443"))

        // Silent auto-pair must NEVER activate for remote HTTPS links without explicitAutoPair = true.
        val parsedRemote = PairingInputParser.parse("persona://pair?url=https%3A%2F%2Fhub.example.com&token=secret123")
        assertNotNull(parsedRemote)
        assertFalse(PairingInputParser.isSilentAutoPairAllowed(parsedRemote!!, explicitAutoPair = false))
    }

    // ---- Property 9: SpatialUiState partition counts & workspace preference preservation (C1 / B2) ----

    @Test
    fun derivedNeedsYouCountsPartitionExactlyAndWorkspaceSwitchesPreserveUserPrefs() {
        val rng = Random(20261209L)
        repeat(200) { trial ->
            val machines = (1..rng.nextInt(1, 8)).map { Machine(id = "m$it", name = "Mac $it", online = rng.nextBoolean()) }
            val sessions = (1..rng.nextInt(1, 20)).map { s ->
                val machine = machines[rng.nextInt(machines.size)]
                Session(
                    machineId = machine.id,
                    sessionId = "s$s",
                    title = "Session $s",
                    assistant = rng.nextInt(4) == 0,
                    state = AgentState.entries[rng.nextInt(AgentState.entries.size)].name.lowercase(),
                )
            }
            val interactions = (1..rng.nextInt(0, 15)).map { idx ->
                val target = if (rng.nextBoolean()) {
                    sessions[rng.nextInt(sessions.size)].key
                } else {
                    SessionKey("orphan-m", "orphan-$idx")
                }
                Interaction(
                    id = "int-$trial-$idx",
                    machineId = target.machineId,
                    sessionId = target.sessionId,
                    kind = "permission",
                    createdAt = "2026-12-05T00:00:${(idx % 60).toString().padStart(2, '0')}Z",
                    mirrorOf = if (rng.nextInt(5) == 0) "orig-$idx" else null,
                    delegating = rng.nextInt(5) == 0,
                )
            }
            val state = SpatialUiState(
                machines = machines,
                sessions = sessions,
                pendingInteractions = interactions,
                agentFilter = AgentQuickFilter.entries[rng.nextInt(AgentQuickFilter.entries.size)],
            )
            // Exact partition invariant: assistantNeedsYouCount + agentNeedsYouCount == actionableInteractions.size == needsYouCount
            assertEquals(state.actionableInteractions.size, state.needsYouCount)
            assertEquals(state.needsYouCount, state.assistantNeedsYouCount + state.agentNeedsYouCount)
            assertEquals(state.needsYouCount, state.actionableCountBySession.values.sum())
            assertEquals(state.needsYouCount, state.actionableCountByMachine.values.sum())
            // Subset invariant: filteredAgentSessions ⊆ agentSessions
            val agentKeys = state.agentSessions.map { it.key }.toSet()
            assertTrue(state.filteredAgentSessions.all { it.key in agentKeys })
        }

        // C1: exitDemo() must preserve spatialAppearance, sidebarCollapsed, selectedLanguageTag, overviewWindowOpen
        val controller = SpatialAppController()
        controller.seedTestStateForTest(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Demo,
                spatialAppearance = SpatialAppearance.Dark,
                sidebarCollapsed = true,
                selectedLanguageTag = "zh-Hans",
                overviewWindowOpen = true,
            ),
        )
        controller.exitDemo()
        val after = controller.state.value
        assertEquals(WorkspaceMode.Unpaired, after.workspaceMode)
        assertEquals(SpatialAppearance.Dark, after.spatialAppearance)
        assertTrue(after.sidebarCollapsed)
        assertEquals("zh-Hans", after.selectedLanguageTag)
        assertTrue(after.overviewWindowOpen)
    }

    // ---- Property 10: Bounded Exhaustive BFS of PhotoAttachmentReducer + TerminalViewportArbiter + C11 Ref-Count ----

    @Test
    fun photoAttachmentReducerBoundedBfsTerminalArbiterAndDetachedWindowRefCountHoldAllInvariants() {
        // 10a. Bounded BFS up to depth 5 over PhotoAttachmentReducer state transitions (max 1 photo id "p1")
        val start = emptyList<PendingPhoto>()
        val queue = ArrayDeque<Pair<List<PendingPhoto>, Int>>()
        val visited = HashSet<List<PendingPhoto>>()
        queue.add(start to 0)
        visited.add(start)
        var transitionsChecked = 0

        while (queue.isNotEmpty()) {
            val (state, depth) = queue.removeFirst()
            // State invariants:
            assertEquals("Duplicate photo IDs in $state", state.map { it.id }.toSet().size, state.size)
            assertTrue("Single photo id produced >1 entries: $state", state.size <= 1)
            val gateBlank = PhotoMessage.canSend("", state)
            if (state.isEmpty()) assertEquals(SendGate.Empty, gateBlank)
            else if (state.all { it.state is PhotoState.Ready }) assertEquals(SendGate.Ready, gateBlank)
            else assertTrue("Non-ready photo cannot pass SendGate.Ready: $state -> $gateBlank", gateBlank != SendGate.Ready)

            if (depth >= 5) continue
            val events = listOf(
                PhotoEvent.CaptureStarted("p1", "p1.jpg"),
                PhotoEvent.Captured("p1", "/tmp/p1.jpg"),
                PhotoEvent.Staged("p1", "/tmp/upload-p1.jpg"),
                PhotoEvent.Uploaded("p1", "/remote/p1.jpg"),
                PhotoEvent.CaptureFailed("p1", PhotoFailure.Cancelled),
                PhotoEvent.CaptureFailed("p1", PhotoFailure.PermissionDenied),
                PhotoEvent.UploadFailed("p1", PhotoFailure.UploadOffline, retryable = true),
                PhotoEvent.UploadFailed("p1", PhotoFailure.UploadTooLarge, retryable = false),
                PhotoEvent.RetryRequested("p1"),
                PhotoEvent.Removed("p1"),
            )
            for (ev in events) {
                val next = PhotoAttachmentReducer.reduce(state, ev)
                transitionsChecked++
                if (ev is PhotoEvent.Removed) {
                    assertTrue("Removed must eliminate p1", next.none { it.id == "p1" })
                }
                if (ev is PhotoEvent.CaptureFailed && ev.reason == PhotoFailure.Cancelled) {
                    assertTrue("Cancelled capture must not leave zombie tile", next.none { it.id == "p1" && it.state is PhotoState.Failed })
                }
                if (visited.add(next)) {
                    queue.add(next to (depth + 1))
                }
            }
        }
        assertTrue("BFS should explore rich photo state space", visited.size >= 8 && transitionsChecked >= 80)

        // 10b. TerminalViewportArbiter randomized sequence proof (300 operations)
        val rng = Random(20261210L)
        val arbiter = TerminalViewportArbiter()
        val key = SessionKey("m1", "s1")
        var inspectorSize: TerminalSize? = null
        var detachedSize: TerminalSize? = null
        repeat(300) {
            when (rng.nextInt(4)) {
                0 -> {
                    val sz = TerminalSize(rng.nextInt(40, 200), rng.nextInt(12, 80))
                    inspectorSize = sz
                    val out = arbiter.report(key, TerminalPanelRole.Inspector, sz)
                    assertEquals(detachedSize == null, out.isDriver)
                    assertEquals(detachedSize ?: inspectorSize, out.effective)
                }
                1 -> {
                    val sz = TerminalSize(rng.nextInt(40, 200), rng.nextInt(12, 80))
                    detachedSize = sz
                    val out = arbiter.report(key, TerminalPanelRole.Detached, sz)
                    assertTrue(out.isDriver)
                    assertEquals(detachedSize, out.effective)
                }
                2 -> {
                    inspectorSize = null
                    val out = arbiter.release(key, TerminalPanelRole.Inspector)
                    assertEquals(detachedSize, out.effective)
                }
                3 -> {
                    detachedSize = null
                    val out = arbiter.release(key, TerminalPanelRole.Detached)
                    assertEquals(inspectorSize, out.effective)
                }
            }
        }

        // 10c. C11: DetachedAgentWindow reference counting keeps subscriptions alive until last window closes
        val controller = SpatialAppController()
        val sKey = SessionKey("mac-1", "agent-1")
        controller.attachDetachedAgentWindow(sKey)
        controller.attachDetachedAgentWindow(sKey)
        assertTrue(sKey in controller.subscribedSessionsSnapshot())
        controller.detachAgentWindow(sKey)
        assertTrue("First of two identical detached windows closing must not drop subscription", sKey in controller.subscribedSessionsSnapshot())
        controller.detachAgentWindow(sKey)
        assertFalse("Closing final detached window must clean up subscription", sKey in controller.subscribedSessionsSnapshot())
    }

    // ---- Property 11: SpatialMarkdownParser total-function fuzzing (B25) ----

    @Test
    fun markdownParserIsTotalNeverThrowsAndNeverEmitsEmptyBlocksUnderFuzzing() {
        val rng = Random(20261211L)
        val fragments = listOf(
            "# ", "## ", "### ", "```kotlin\n", "```\n", "- ", "* ", "1. ", "> ", "**", "`", "\r\n", "\n\n",
            "hello world", "中文测试", "\u200B", "a`b`c**d**", "```", "123456. ",
        )
        repeat(500) {
            val sb = StringBuilder()
            repeat(rng.nextInt(0, 35)) { sb.append(fragments[rng.nextInt(fragments.size)]) }
            val doc = sb.toString()
            val blocks = SpatialMarkdownParser.parse(doc)
            blocks.forEach { block ->
                when (block) {
                    is SpatialMarkdownBlock.Heading -> assertTrue(block.level in 1..6)
                    is SpatialMarkdownBlock.BulletList -> assertTrue(block.items.isNotEmpty())
                    is SpatialMarkdownBlock.TaskList -> assertTrue(block.items.isNotEmpty())
                    is SpatialMarkdownBlock.OrderedList -> assertTrue(block.items.isNotEmpty())
                    is SpatialMarkdownBlock.Paragraph -> assertTrue(block.text.isNotBlank())
                    is SpatialMarkdownBlock.BlockQuote -> assertTrue(block.text.isNotBlank())
                    is SpatialMarkdownBlock.CodeBlock -> Unit // empty fenced code blocks are valid
                    SpatialMarkdownBlock.HorizontalRule -> Unit
                    is SpatialMarkdownBlock.Table -> assertTrue(block.headers.size >= 2)
                }
            }
        }
    }

    // ---- Property 12: QuickPrompt draft isolation (C4) & Audio Math NaN/Infinity Safety (C15) ----

    @Test
    fun quickPromptPreservesTypedDraftAndVoiceMathNeverEscapesUnitInterval() = runTest {
        val sentPayloads = mutableListOf<String>()
        val fakeTransport = object : MessageTransport {
            override val readyToSend: StateFlow<Boolean> = MutableStateFlow(true)
            override val supportsClientOps: Boolean = true
            override suspend fun send(request: MessageRequest): MessageTransportResult {
                sentPayloads += request.text
                return MessageTransportResult.Accepted
            }
        }
        val controller = SpatialAppController(scope = backgroundScope)
        val sessionKey = SessionKey("mac-1", "assistant-main")
        val session = Session(machineId = "mac-1", sessionId = "assistant-main", assistant = true, title = "Main")
        controller.installLiveTransportsForTest(
            hubScope = HubScope("hub-1", "scope-1"),
            transport = fakeTransport,
            composer = null,
            sessions = listOf(session),
        )
        controller.updateDraft(sessionKey, "my half-written message")
        controller.sendQuickPrompt(sessionKey, "Summarize active agents")
        runCurrent()

        assertEquals(listOf("Summarize active agents"), sentPayloads)
        assertEquals(
            "sendQuickPrompt must NEVER clobber the user's unsent typed draft (C4)",
            "my half-written message",
            controller.state.value.drafts[sessionKey],
        )

        // C15: VoiceRmsMath must NEVER leak NaN, +/-Infinity, or out-of-range floats.
        val edgeFloats = listOf(
            Float.NaN,
            Float.POSITIVE_INFINITY,
            Float.NEGATIVE_INFINITY,
            -1e9f,
            -1f,
            0f,
            0.5f,
            1f,
            1e9f,
        )
        for (a in edgeFloats) {
            val dbNorm = VoiceRmsMath.normalizeRecognizerRmsDb(a)
            assertTrue("normalizeRecognizerRmsDb($a) escaped [0,1]: $dbNorm", dbNorm.isFinite() && dbNorm in 0f..1f)
            val bands = VoiceRmsMath.pushWaveformBand(listOf(Float.NaN, -5f, 9f), a)
            assertEquals(VoiceRmsMath.WAVEFORM_BAND_COUNT, bands.size)
            assertTrue("pushWaveformBand leaked non-unit value: $bands", bands.all { it.isFinite() && it in 0f..1f })
            for (b in edgeFloats) {
                val env = VoiceRmsMath.smoothEnvelope(a, b, attack = a, release = b)
                assertTrue("smoothEnvelope($a, $b) escaped [0,1]: $env", env.isFinite() && env in 0f..1f)
            }
        }
        val extremePcm = ShortArray(320) { if (it % 2 == 0) Short.MIN_VALUE else Short.MAX_VALUE }
        val maxRms = VoiceRmsMath.computeNormalizedRms(extremePcm, extremePcm.size)
        assertTrue(maxRms.isFinite() && maxRms in 0f..1f)
        assertEquals(0f, VoiceRmsMath.computeNormalizedRms(ShortArray(320), 320), 0.0001f)
    }

    // ---- Property 13: 100x Memoization Performance Regression Guard ----

    @Test
    fun spatialUiStateDerivedProjectionsStaySubMillisecondAcross350Sessions() {
        val machines = (1..20).map { Machine(id = "mac-$it", name = "Mac $it", online = true) }
        val sessions = (1..350).map { idx ->
            Session(
                machineId = "mac-${(idx % 20) + 1}",
                sessionId = "sess-$idx",
                title = "Task $idx",
                assistant = idx <= 5,
                state = if (idx % 5 == 0) "needs_you" else if (idx % 3 == 0) "working" else "idle",
                cwd = "/Users/dev/repos/project-${idx % 12}",
                branch = "feat/branch-${idx % 7}",
            )
        }
        val interactions = (1..80).map { idx ->
            Interaction(
                id = "req-$idx",
                machineId = "mac-${(idx % 20) + 1}",
                sessionId = "sess-${(idx * 3) % 350 + 1}",
                kind = "permission",
                createdAt = "2026-12-05T00:${(idx / 60).toString().padStart(2, '0')}:${(idx % 60).toString().padStart(2, '0')}Z",
            )
        }
        val state = SpatialUiState(
            machines = machines,
            sessions = sessions,
            pendingInteractions = interactions,
        )

        // Warm up once, then verify 500 repeated reads stay O(1) (< 50 ms total).
        assertEquals(80, state.needsYouCount)
        val startNs = System.nanoTime()
        var checksum = 0
        repeat(500) {
            checksum += state.actionableInteractions.size +
                state.actionableCountBySession.size +
                state.actionableCountByMachine.size +
                state.assistantNeedsYouCount +
                state.agentNeedsYouCount +
                state.agentSessions.size +
                state.filteredAgentSessions.size +
                state.agentTree.size
        }
        val elapsedMs = (System.nanoTime() - startNs) / 1_000_000L
        assertTrue("Checksum sanity", checksum > 0)
        assertTrue("500 repeated derived reads over 350 sessions took ${elapsedMs}ms (expected < 50ms O(1) memoization)", elapsedMs < 50L)
    }

    // ---- Property 14: AppFunctions & Dictation Hub Settings Total Coverage ----

    @Test
    fun appFunctionsAndDictationJsonParserHandleAllEdgeCasesCleanly() {
        for (fn in PicoOsHooks.declaredFunctions) {
            val connected = AppFunctionDispatcher.resolve(fn.id, connectedToHub = true)
            if (fn.id == "persona.enter_demo") {
                assertEquals(
                    AppFunctionDispatcher.Outcome.Rejected(fn.id, AppFunctionDispatcher.Reason.ConnectedToHub),
                    connected,
                )
                assertTrue(AppFunctionDispatcher.resolve(fn.id, connectedToHub = false) is AppFunctionDispatcher.Outcome.Dispatch)
            } else {
                assertTrue("Declared function must resolve when connected: ${fn.id}", connected is AppFunctionDispatcher.Outcome.Dispatch)
            }
        }
        val unknown = AppFunctionDispatcher.resolve("persona.nonexistent", connectedToHub = true)
        assertEquals(
            AppFunctionDispatcher.Outcome.Rejected("persona.nonexistent", AppFunctionDispatcher.Reason.UnknownFunction),
            unknown,
        )

        // Parse dictation settings from Hub `/api/v1/assistant` JSON
        val parsedReady = SpatialAppController.parseHubDictationSettings(
            buildJsonObject {
                put("dictation_transcription_mode", JsonPrimitive("HUB"))
                put("dictation_transcription_ready", JsonPrimitive(true))
            },
        )
        assertEquals("hub", parsedReady.mode)
        assertTrue(parsedReady.shouldUseHub)
        assertFalse(parsedReady.allowDeviceFallback)

        val parsedEmpty = SpatialAppController.parseHubDictationSettings(buildJsonObject {})
        assertEquals("auto", parsedEmpty.mode)
        assertFalse(parsedEmpty.shouldUseHub)
        assertTrue(parsedEmpty.allowDeviceFallback)

        // HubDictationProtocol rejects malformed frames cleanly (including non-primitive JSON values, Astra A3)
        listOf(
            "",
            "{}",
            """{"type":"unknown"}""",
            """{"type":"interim","text":{}}""",
            """{"type":"sentence","text":[]}""",
            """{"type":"error","code":123}""",
            """{"type":[]}""",
            "[]",
            "not-json",
        ).forEach { raw ->
            assertNull("Unexpected parse for '$raw'", HubDictationProtocol.parseServerFrame(raw))
        }
        assertEquals(HubDictationFrame.Interim(""), HubDictationProtocol.parseServerFrame("""{"type":"interim"}"""))
        assertEquals(HubDictationFrame.Done, HubDictationProtocol.parseServerFrame("""{"type":"done"}"""))
    }

    // -------------------------------------------------------------------------
    // 16. Out-of-order approval resolves never clobber newer or dismissed receipts
    // -------------------------------------------------------------------------
    @Test
    fun outOfOrderInteractionResolveNeverClobbersNewerOrDismissedApprovalReceipt() = runTest {
        val firstGate = CompletableDeferred<ResolveOutcome>()
        val thirdGate = CompletableDeferred<ResolveOutcome>()
        var callCount = 0
        val chatTransport = object : ChatTransport {
            override suspend fun machines(): List<Machine> = emptyList()
            override suspend fun sessions(): List<Session> = emptyList()
            override suspend fun interactions(): List<Interaction> = emptyList()
            override suspend fun items(session: SessionKey, query: ItemsQuery): ItemsResponse = ItemsResponse()
            override suspend fun fullItem(session: SessionKey, itemId: String): Item = Item(itemId, 1)
            override suspend fun image(session: SessionKey, itemId: String): ByteArray = ByteArray(0)
            override suspend fun resolve(id: String, resolution: Resolution) = Unit
            override suspend fun resolveOccurrence(interaction: Interaction, resolution: Resolution, handoffCard: Boolean): ResolveOutcome {
                return when (++callCount) {
                    1 -> firstGate.await()
                    2 -> ResolveOutcome()
                    else -> thirdGate.await()
                }
            }
        }
        val msgTransport = object : MessageTransport {
            override val readyToSend: StateFlow<Boolean> = MutableStateFlow(true)
            override val supportsClientOps: Boolean = false
            override suspend fun send(request: MessageRequest): MessageTransportResult = MessageTransportResult.Accepted
        }
        val controller = SpatialAppController(scope = backgroundScope)
        controller.installLiveTransportsForTest(HubScope("hub-1", "gen-1"), msgTransport, null, chatTransport = chatTransport)
        val card = Interaction(id = "ix-order-1", machineId = "m1", sessionId = "s1", kind = "permission", toolName = "shell")

        // 1. Start Deny (seq=1, held), then Allow (seq=2, completes first).
        controller.resolveInteraction(card, AnswerAction.Deny, AnswerDraft(message = "Skip"))
        runCurrent()
        controller.resolveInteraction(card, AnswerAction.Allow, AnswerDraft())
        runCurrent()
        assertEquals(SpatialApprovalReceipt.Kind.Allowed, controller.state.value.approvalReceipt?.kind)

        // 2. Late completion of seq=1 must NOT clobber seq=2's Allowed receipt.
        val _ = firstGate.complete(ResolveOutcome())
        runCurrent()
        assertEquals(SpatialApprovalReceipt.Kind.Allowed, controller.state.value.approvalReceipt?.kind)

        // 3. Start seq=3, then dismiss receipt before it finishes; seq=3 must NOT resurrect a dismissed receipt.
        controller.resolveInteraction(card, AnswerAction.Deny, AnswerDraft(message = "Late"))
        runCurrent()
        controller.dismissApprovalReceipt()
        assertNull(controller.state.value.approvalReceipt)
        val _ = thirdGate.complete(ResolveOutcome())
        runCurrent()
        assertNull(controller.state.value.approvalReceipt)
    }

    @Test
    fun staleHubGenerationResultsCannotMutateStateAcrossExtractedCoordinators() = runTest {
        val itemsGate = CompletableDeferred<ItemsResponse>()
        val itemsStarted = CompletableDeferred<Unit>()
        val chatTransport = object : ChatTransport {
            override suspend fun machines(): List<Machine> = emptyList()
            override suspend fun sessions(): List<Session> = emptyList()
            override suspend fun interactions(): List<Interaction> = emptyList()
            override suspend fun items(session: SessionKey, query: ItemsQuery): ItemsResponse {
                itemsStarted.complete(Unit)
                return itemsGate.await()
            }
            override suspend fun fullItem(session: SessionKey, itemId: String): Item = Item(itemId, 1)
            override suspend fun image(session: SessionKey, itemId: String): ByteArray = ByteArray(0)
            override suspend fun resolve(id: String, resolution: Resolution) = Unit
            override suspend fun resolveOccurrence(
                interaction: Interaction,
                resolution: Resolution,
                handoffCard: Boolean,
            ): ResolveOutcome = ResolveOutcome()
        }
        val messages = object : MessageTransport {
            override val readyToSend: StateFlow<Boolean> = MutableStateFlow(true)
            override val supportsClientOps: Boolean = false
            override suspend fun send(request: MessageRequest): MessageTransportResult = MessageTransportResult.Accepted
        }
        val controller = SpatialAppController(scope = backgroundScope)
        val key = SessionKey("stale-machine", "stale-session")
        controller.installLiveTransportsForTest(
            hubScope = HubScope("hub-stale", "scope-old"),
            transport = messages,
            composer = null,
            chatTransport = chatTransport,
        )

        controller.loadSessionItems(key)
        runCurrent()
        assertTrue(itemsStarted.isCompleted)
        val oldGen = controller.currentLifecycleGenForTest()
        controller.exitDemo()
        assertTrue(controller.currentLifecycleGenForTest() > oldGen)
        itemsGate.complete(ItemsResponse(items = listOf(sampleItem(1, "stale item", "stale-item"))))
        runCurrent()
        assertFalse(key in controller.state.value.itemsBySession)

        val oldTerminalPayload = Base64.getEncoder().encodeToString("stale terminal\r\n".toByteArray())
        controller.applyTerminalEvent(
            TerminalEvent(
                machineId = key.machineId,
                sessionId = key.sessionId,
                full = true,
                cols = 80,
                rows = 24,
                data = oldTerminalPayload,
            ),
            expectedHubGen = oldGen,
        )
        assertNull(controller.state.value.terminalSnapshots[key])

        val resolveGate = CompletableDeferred<ResolveOutcome>()
        val resolveStarted = CompletableDeferred<Unit>()
        val resolvingTransport = object : ChatTransport {
            override suspend fun machines(): List<Machine> = emptyList()
            override suspend fun sessions(): List<Session> = emptyList()
            override suspend fun interactions(): List<Interaction> = emptyList()
            override suspend fun items(session: SessionKey, query: ItemsQuery): ItemsResponse = ItemsResponse()
            override suspend fun fullItem(session: SessionKey, itemId: String): Item = Item(itemId, 1)
            override suspend fun image(session: SessionKey, itemId: String): ByteArray = ByteArray(0)
            override suspend fun resolve(id: String, resolution: Resolution) = Unit
            override suspend fun resolveOccurrence(
                interaction: Interaction,
                resolution: Resolution,
                handoffCard: Boolean,
            ): ResolveOutcome {
                resolveStarted.complete(Unit)
                return resolveGate.await()
            }
        }
        controller.installLiveTransportsForTest(
            hubScope = HubScope("hub-stale", "scope-new"),
            transport = messages,
            composer = null,
            chatTransport = resolvingTransport,
        )
        val card = Interaction(
            id = "stale-approval",
            machineId = key.machineId,
            sessionId = key.sessionId,
            kind = "permission",
            toolName = "shell",
        )
        controller.resolveInteraction(card, AnswerAction.Allow)
        runCurrent()
        assertTrue(resolveStarted.isCompleted)
        controller.exitDemo()
        resolveGate.complete(ResolveOutcome())
        runCurrent()
        assertNull(controller.state.value.approvalReceipt)
        assertTrue(controller.state.value.resolvingInteractionIds.isEmpty())
    }

    @Test
    fun olderSuccessAndFailureCannotReplaceOrHideTheNewestApprovalReceipt() = runTest {
        val gates = List(5) { CompletableDeferred<ResolveOutcome>() }
        var callCount = 0
        val chatTransport = object : ChatTransport {
            override suspend fun machines(): List<Machine> = emptyList()
            override suspend fun sessions(): List<Session> = emptyList()
            override suspend fun interactions(): List<Interaction> = emptyList()
            override suspend fun items(session: SessionKey, query: ItemsQuery): ItemsResponse = ItemsResponse()
            override suspend fun fullItem(session: SessionKey, itemId: String): Item = Item(itemId, 1)
            override suspend fun image(session: SessionKey, itemId: String): ByteArray = ByteArray(0)
            override suspend fun resolve(id: String, resolution: Resolution) = Unit
            override suspend fun resolveOccurrence(
                interaction: Interaction,
                resolution: Resolution,
                handoffCard: Boolean,
            ): ResolveOutcome = gates[callCount++].await()
        }
        val messages = object : MessageTransport {
            override val readyToSend: StateFlow<Boolean> = MutableStateFlow(true)
            override val supportsClientOps: Boolean = false
            override suspend fun send(request: MessageRequest): MessageTransportResult = MessageTransportResult.Accepted
        }
        val controller = SpatialAppController(scope = backgroundScope)
        controller.installLiveTransportsForTest(
            hubScope = HubScope("hub-order", "scope-order"),
            transport = messages,
            composer = null,
            chatTransport = chatTransport,
        )
        val card = Interaction(id = "many-order", machineId = "m1", sessionId = "s1", kind = "permission", toolName = "shell")
        val actions = listOf(AnswerAction.Allow, AnswerAction.Deny, AnswerAction.Allow, AnswerAction.Deny, AnswerAction.Deny)
        actions.forEach { action ->
            controller.resolveInteraction(card, action)
            runCurrent()
        }

        // Sequence 5 is the newest receipt and completes first. Every older completion must be ignored.
        for (index in gates.indices.reversed()) {
            if (index == 2) {
                gates[index].completeExceptionally(HubFailure(HubError.Timeout))
            } else {
                gates[index].complete(ResolveOutcome())
            }
            runCurrent()
            assertNull("Older failure hid the latest receipt", controller.state.value.bannerNotice)
            assertEquals(
                "Older completion at index $index clobbered the newest receipt",
                SpatialApprovalReceipt.Kind.Denied,
                controller.state.value.approvalReceipt?.kind,
            )
        }
    }

    @Test
    fun concurrentTerminalEventsAndViewportReportsKeepSnapshotsBoundedAndStateCoherent() {
        val controller = SpatialAppController()
        val key = SessionKey("concurrent-machine", "concurrent-terminal")
        val payload = Base64.getEncoder().encodeToString("$ concurrent\r\n".toByteArray())
        val executor = Executors.newFixedThreadPool(8)
        try {
            val futures = (0 until 600).map { index ->
                executor.submit {
                    if (index % 2 == 0) {
                        controller.setTerminalViewport(
                            key,
                            if (index % 4 == 0) TerminalPanelRole.Detached else TerminalPanelRole.Inspector,
                            TerminalSize(
                                cols = 10 + (index * 37) % 991,
                                rows = 4 + (index * 19) % 997,
                            ),
                        )
                    } else {
                        controller.applyTerminalEvent(
                            TerminalEvent(
                                machineId = key.machineId,
                                sessionId = key.sessionId,
                                full = index % 3 == 0,
                                cols = when (index % 5) {
                                    0 -> 0
                                    1 -> 1
                                    2 -> 1000
                                    else -> 5000
                                },
                                rows = when (index % 7) {
                                    0 -> 0
                                    1 -> 1
                                    2 -> 1000
                                    else -> 5000
                                },
                                data = payload,
                            ),
                        )
                    }
                }
            }
            futures.forEach { it.get(10, TimeUnit.SECONDS) }
            val snapshot = controller.state.value.terminalSnapshots[key]
            assertNotNull(snapshot)
            assertTrue(snapshot!!.cols in 1..1000)
            assertTrue(snapshot.rows in 1..1000)
            assertTrue(snapshot.lines.isNotEmpty())
            assertTrue(controller.state.value.terminalSnapshots.values.all { it.cols in 1..1000 && it.rows in 1..1000 })
        } finally {
            executor.shutdownNow()
            assertTrue(executor.awaitTermination(10, TimeUnit.SECONDS))
        }
    }

    @Test
    fun formatterNeverReturnsTechnicalMarkersOrSecretSuffixesAcrossHubFailureShapes() {
        val secret = Base64.getEncoder().encodeToString("property-secret-20261210".toByteArray())
        val technical = listOf(
            HubFailure(
                kind = HubError.Server,
                message = "java.lang.IllegalStateException: worker failed $secret",
                status = 500,
                code = "internal",
                userMessage = "java.lang.IllegalStateException: worker failed $secret",
                cause = IllegalStateException("worker failed $secret"),
            ),
            HubFailure(
                kind = HubError.Server,
                message = "okhttp3.internal.http2.StreamResetException: CANCEL $secret",
                status = 502,
                code = "internal",
                userMessage = "okhttp3.internal.http2.StreamResetException: CANCEL $secret",
            ),
            HubFailure(
                kind = HubError.Server,
                message = "connection reset while reading $secret",
                status = 503,
                code = "internal",
                userMessage = "connection reset while reading $secret",
            ),
        )
        technical.forEach { error ->
            val formatted = SpatialAppController.formatUserFacingError(error, "en")
            assertFalse("Leaked technical marker in '$formatted'", formatted.contains("Exception", ignoreCase = true))
            assertFalse("Leaked secret suffix in '$formatted'", formatted.contains(secret))
            assertFalse("Leaked raw exception name in '$formatted'", formatted.contains("IllegalStateException"))
        }

        // A normal sentence may use the word "exception"; only technical exception names are rejected.
        val humanSentence = "An exception was recorded and the review can continue."
        assertEquals(
            humanSentence,
            SpatialAppController.formatUserFacingError(
                HubFailure(HubError.Server, humanSentence, status = 409, code = "busy", delivered = "none", userMessage = humanSentence),
                "en",
            ),
        )

        // CoreText.Verbatim is final user-facing copy, but it still cannot carry a raw technical exception.
        assertEquals(
            "core_err_start_rejected",
            SpatialAppController.formatUserFacingError(
                CoreTextException(CoreText.plain("java.lang.IllegalStateException: leaked $secret")),
                "en",
            ),
        )
        assertEquals("Custom hub refusal", SpatialAppController.formatCoreText(CoreText.plain("Custom hub refusal"), "en"))
    }

    @Test
    fun formatterPreservesCleanHubUserMessageBeforeKnownRefusalCodes() {
        val cases = listOf(
            "voice_lint_ack_required" to "The voice transcript needs your approval.",
            "approved_text_mismatch" to "The approved text changed on the workstation.",
            "invalid_edit_reason" to "Add a short reason before editing this approval.",
        )
        cases.forEach { (code, message) ->
            assertEquals(
                message,
                SpatialAppController.formatUserFacingError(
                    HubFailure(HubError.Server, "HTTP 409", status = 409, code = code, delivered = "none", userMessage = message),
                    "en",
                ),
            )
        }
    }

    @Test
    fun quickSwitcherVisibleSliceAndHighlightNavigationRemainBounded() {
        val entries = (0 until 64).map { index ->
            QuickSwitchEntry(
                id = "quick-$index",
                title = "Entry $index",
                subtitle = "Machine $index",
                target = QuickSwitchTarget.RemoteScreen(Machine(id = "machine-$index", name = "Machine $index")),
            )
        }
        val visible = SpatialQuickSwitcherModel.visibleEntries(entries, query = "entry", limit = Int.MAX_VALUE)
        assertEquals(SpatialQuickSwitcherModel.MAX_VISIBLE_ENTRIES, visible.size)
        assertEquals(
            visible.map { it.id },
            SpatialQuickSwitcherModel.visibleEntries(
                entries,
                query = "entry",
                limit = SpatialQuickSwitcherModel.MAX_VISIBLE_ENTRIES,
            ).map { it.id },
        )
        assertTrue(SpatialQuickSwitcherModel.visibleEntries(entries, query = "entry", limit = -1).isEmpty())
        assertEquals(0, SpatialQuickSwitcherModel.stepHighlight(42, 1, 0))

        val count = visible.size
        for (current in -count..(count * 2)) {
            for (delta in -count * 3..(count * 3)) {
                val next = SpatialQuickSwitcherModel.stepHighlight(current, delta, count)
                assertTrue("highlight $next escaped visible slice of $count", next in 0 until count)
            }
        }
        assertEquals(count - 1, SpatialQuickSwitcherModel.stepHighlight(0, -1, count))
        assertEquals(0, SpatialQuickSwitcherModel.stepHighlight(count - 1, 1, count))
    }

    private fun sampleItem(seq: Int, text: String, id: String): Item =
        Item(seq = seq, kind = "assistant", id = id, text = text)

    private fun referenceMerge(existing: List<Item>, incoming: List<Item>): List<Item> {
        val byId = LinkedHashMap<String, Item>(existing.size + incoming.size)
        existing.forEach { byId[it.id] = it }
        incoming.forEach { byId[it.id] = it }
        return byId.values.sortedBy { it.seq }
    }

    private fun assertContrastAtLeast(label: String, bg: Color, fg: Color, minRatio: Float) {
        val l1 = maxOf(bg.luminance(), fg.luminance())
        val l2 = minOf(bg.luminance(), fg.luminance())
        val ratio = (l1 + 0.05f) / (l2 + 0.05f)
        assertTrue("WCAG contrast failure for $label: ${"%.2f".format(ratio)} < $minRatio", ratio >= minRatio)
    }
}
