import Foundation
import PersonaWire
import Testing
@testable import Persona

@MainActor
struct AssistantModelPanelModelTests {
    private final class Recorder {
        var launcherRefreshes: [Bool] = []
        var modelRefreshes: [String: [Bool]] = [:]
        var kept: ModelPick?
        var dropped = false
        var keepSucceeded = true
        /// A refusal PUT …/model answers with; nil answers `keepSucceeded`.
        var keepError: APIError?
        /// The `canSwitch` each keep was sent with, and the errors shown to the user (as `AppModel.show` would).
        var keepCanSwitch: [Bool] = []
        var shownErrors: [String] = []
        var dropSucceeded = true
        var launcherError: APIError?
        var launcherResponse: APIClient.LaunchersResponse?
        var modelLists: [String: LauncherModels] = [:]
        var modelErrors: [String: APIError] = [:]
        var catalog: ExecutionCatalog?
        var canPin = false
        var pinCalls: [Bool] = []
        var pinSucceeded = true
        var canSwitch = false
        var switchState = APIClient.ConversationSwitchState(enabled: true, epoch: 8, supervisionRequired: nil)
        var switchStateHandler: (() async throws -> APIClient.ConversationSwitchState)?
        var segmentError: APIError?
        var statusError = APIError(status: 404, message: "operation not found")
        var operationStatus: APIClient.ConversationSwitchReceipt?
        var operationEvents: [String] = []
        var onPost: (() -> Void)?
        var onSegments: (() -> Void)?
        var accountIsCurrent = true
        var switchError: APIError?
        var switchPhase = "preparing"
        var segmentReads = 0
        var switchRequests: [APIClient.ConversationSwitchRequest] = []
        var pillRefreshes = 0
    }

    private let key = SessionKey(machineID: "box", sessionID: "main")
    private let machine = MachineRef(id: "box")
    private let response = APIClient.LaunchersResponse(
        launchers: [
            Launcher(name: "claude", model: "claude-opus-5-5"),
            Launcher(name: "team-api", model: "claude-sonnet-5-5", agent: "codex"),
            Launcher(name: "agy", model: "gemini", agent: "antigravity", assistant: true, source: "agy"),
            Launcher(name: "agy-capable", model: "gemini", agent: "antigravity", assistant: true,
                     supervisionPolicy: true, source: "agy"),
            Launcher(name: "managed-agy", model: "gemini", agent: "antigravity", assistant: true,
                     supervisionPolicy: true, source: "persona")
        ],
        default: nil,
        unavailable: nil
    )

    private func deps(_ recorder: Recorder) -> AssistantModelPanelModel.Deps {
        .init(
            launchers: { _, refresh in
                recorder.launcherRefreshes.append(refresh)
                if let error = recorder.launcherError { throw error }
                return recorder.launcherResponse ?? response
            },
            models: { _, launcher, refresh in
                recorder.modelRefreshes[launcher, default: []].append(refresh)
                if let error = recorder.modelErrors[launcher] { throw error }
                if let custom = recorder.modelLists[launcher] { return custom }
                return LauncherModels(agent: launcher == "claude" ? "claude" : "codex",
                                      models: [], locked: nil, machine: nil)
            },
            executionCatalog: { _ in recorder.catalog },
            keep: { _, pick, canSwitch in
                recorder.kept = pick
                recorder.keepCanSwitch.append(canSwitch)
                if let error = recorder.keepError {
                    // As AppModel.keepConversationModel: the hub's words are shown unless the refusal hands off.
                    let outcome = ConversationModelKeep.refused(error, canSwitch: canSwitch)
                    if outcome == .failed { recorder.shownErrors.append(error.message) }
                    return outcome
                }
                if !recorder.keepSucceeded { recorder.shownErrors.append("refused") }
                return recorder.keepSucceeded ? .saved : .failed
            },
            drop: { _ in
                recorder.dropped = true
                return recorder.dropSucceeded
            },
            canPin: { _ in recorder.canPin },
            pin: { _, pinned in
                recorder.pinCalls.append(pinned)
                return recorder.pinSucceeded
            },
            canSwitch: { _ in recorder.canSwitch },
            segments: { _ in
                recorder.segmentReads += 1
                recorder.operationEvents.append("segments")
                recorder.onSegments?()
                if let error = recorder.segmentError { throw error }
                if let handler = recorder.switchStateHandler {
                    return try await handler()
                }
                return recorder.switchState
            },
            switchStatus: { _, operationID in
                recorder.operationEvents.append("status:\(operationID)")
                if let receipt = recorder.operationStatus { return receipt }
                throw recorder.statusError
            },
            switchConversation: { _, request in
                recorder.operationEvents.append("post")
                recorder.switchRequests.append(request)
                recorder.onPost?()
                if let error = recorder.switchError { throw error }
                return .init(operationID: request.operationID, phase: recorder.switchPhase)
            },
            refreshAssistant: { _ in recorder.pillRefreshes += 1 }
        )
    }

    @Test func pullToRefreshRefreshesTheLauncherAndEveryModelCatalog() async throws {
        let recorder = Recorder()
        let panel = AssistantModelPanelModel(key: key, machine: machine, deps: deps(recorder))

        await panel.load(refresh: true)

        #expect(recorder.launcherRefreshes == [true])
        #expect(recorder.modelRefreshes["claude"] == [true])
        #expect(recorder.modelRefreshes["team-api"] == [true])
        #expect(panel.loading == false)
        #expect(panel.loadError == nil)
    }

    @Test func a404BecomesAnEmptyCatalogInsteadOfLoadingForever() async throws {
        let recorder = Recorder()
        recorder.modelErrors["team-api"] = APIError(status: 404, message: "no models")
        let panel = AssistantModelPanelModel(key: key, machine: machine, deps: deps(recorder))

        await panel.load()

        #expect(panel.list("team-api")?.models == [])
        #expect(panel.error("team-api") == nil)
        #expect(panel.list("claude")?.models == [])
    }

    @Test func aTemporaryRefreshErrorKeepsTheLastGoodCatalogAndShowsRetry() async throws {
        let recorder = Recorder()
        let panel = AssistantModelPanelModel(key: key, machine: machine, deps: deps(recorder))
        await panel.load()
        #expect(panel.list("claude") != nil)

        recorder.modelErrors["claude"] = APIError(status: 502, message: "hub down")
        await panel.load(refresh: true)

        #expect(panel.list("claude") != nil)
        #expect(panel.error("claude") == "hub down")
        #expect(recorder.modelRefreshes["claude"] == [false, true])
    }

    @Test func aLauncherRefreshErrorKeepsTheResponseAndShowsRetry() async throws {
        let recorder = Recorder()
        let panel = AssistantModelPanelModel(key: key, machine: machine, deps: deps(recorder))
        await panel.load()
        #expect(panel.response != nil)

        recorder.launcherError = APIError(status: 502, message: "launcher hub down")
        await panel.load(refresh: true)

        #expect(panel.response != nil)
        #expect(panel.loadError == "launcher hub down")
    }

    @Test func aProviderMissingFromBothListsNeedsRecovery() async throws {
        let recorder = Recorder()
        let panel = AssistantModelPanelModel(key: key, machine: machine, deps: deps(recorder))

        await panel.load()

        #expect(panel.isMissing("old-gw"))
        #expect(!panel.isMissing("claude"))
        #expect(!panel.isMissing("team-api"))
    }

    @Test func chooseAndFollowDefaultCallTheConversationModelEndpoints() async throws {
        let recorder = Recorder()
        let panel = AssistantModelPanelModel(key: key, machine: machine, deps: deps(recorder))
        let session = try session()

        let changed = await panel.choose(launcher: "claude", model: "haiku", session: session)
        let reset = await panel.followDefault()

        #expect(changed)
        #expect(recorder.kept == ModelPick(launcher: "claude", model: "haiku", effort: "high"))
        #expect(reset)
        #expect(recorder.dropped)
    }

    @Test func crossEngineCancelSendsNoPickOrSwitchAndClearsUnverifiedEffort() async throws {
        let recorder = Recorder()
        recorder.canSwitch = true
        let panel = AssistantModelPanelModel(key: key, machine: machine, deps: deps(recorder))
        await panel.load()
        #expect(recorder.segmentReads == 1) // Preloaded once when opening the panel.

        let changed = await panel.choose(launcher: "team-api", model: "gpt-standard", session: try session())

        #expect(!changed)
        // Cross-engine switch with no advertised target efforts never leaks the old engine's effort.
        #expect(panel.switchPick == ModelPick(launcher: "team-api", model: "gpt-standard", effort: nil))
        #expect(panel.switchDestination == "team-api")
        #expect(recorder.kept == nil && recorder.segmentReads == 1 && recorder.switchRequests.isEmpty)
        #expect(panel.switchConfirmationPresented)
        panel.switchConfirmationPresented = false
        #expect(recorder.segmentReads == 1 && recorder.switchRequests.isEmpty)
        panel.cancelSwitch()
        #expect(panel.switchPick == nil && panel.switchDestination.isEmpty && !panel.switchUncertain && panel.switchError == nil)
        #expect(recorder.kept == nil && recorder.segmentReads == 1 && recorder.switchRequests.isEmpty)
    }

    @Test(arguments: [false, true])
    func confirmationTapSubmitsOnceRegardlessOfTheSystemDismissalOrder(dismissesFirst: Bool) async throws {
        let recorder = Recorder()
        recorder.canSwitch = true
        recorder.modelLists["team-api"] = LauncherModels(
            agent: "codex",
            models: [AgentModel(id: "gpt-standard", name: "GPT Standard", efforts: ["low", "medium", "high"])],
            locked: nil, machine: nil
        )
        let panel = AssistantModelPanelModel(key: key, machine: machine, deps: deps(recorder))
        let session = try session()
        await panel.load()
        _ = await panel.choose(launcher: "team-api", model: "gpt-standard", session: session)
        #expect(panel.switchConfirmationPresented)

        // Both of the system presentations set this binding to false on a tap.
        if dismissesFirst { panel.switchConfirmationPresented = false }
        let operation = try #require(panel.confirmSwitch(session: session))
        if !dismissesFirst { panel.switchConfirmationPresented = false }
        #expect(panel.switching)
        #expect(panel.confirmSwitch(session: session) == nil)
        #expect(await operation.value == .pending)

        let request = try #require(recorder.switchRequests.first)
        #expect(recorder.switchRequests.count == 1 && recorder.segmentReads == 2)
        #expect(request.launcher == "team-api" && request.model == "gpt-standard" && request.effort == "high")
        #expect(request.permissionMode == "acceptEdits" && request.expectedEpoch == 8)
        #expect(recorder.kept == nil && recorder.pillRefreshes == 1)
        #expect(!panel.switching && panel.switchPick == nil && panel.switchError == nil)
    }

    @Test func claudeToAgyConfirmSwitchesAndRefreshesTheFinalPill() async throws {
        let recorder = Recorder()
        recorder.canSwitch = true
        let panel = AssistantModelPanelModel(key: key, machine: machine, deps: deps(recorder))
        await panel.load()

        let staged = await panel.choose(launcher: "agy", model: "gemini", session: try session())
        #expect(!staged && recorder.kept == nil && recorder.segmentReads == 1 && recorder.switchRequests.isEmpty)

        let changed = (await panel.confirmSwitch(session: try session())?.value) == .pending
        #expect(changed && panel.switchPick == nil && panel.switchError == nil)
        #expect(recorder.segmentReads == 2 && recorder.switchRequests.count == 1)
        #expect(recorder.switchRequests.first?.launcher == "agy" && recorder.switchRequests.first?.model == "gemini")
        #expect(recorder.switchRequests.first?.effort == nil)
        #expect(recorder.pillRefreshes == 1 && recorder.kept == nil)
        #expect(recorder.launcherRefreshes == [false])
    }

    @Test func supervisedAgyToNativeClaudeKeepsTheExistingSwitchBehavior() async throws {
        let recorder = Recorder()
        recorder.canSwitch = true
        recorder.switchState.supervisionRequired = true
        let panel = AssistantModelPanelModel(key: key, machine: machine, deps: deps(recorder))
        await panel.load()
        #expect(panel.supervisionRequired)
        let agySession = try session(launcher: "agy", agent: "antigravity")

        let staged = await panel.choose(launcher: "claude", model: "claude-opus-5-5", session: agySession)
        #expect(!staged && recorder.switchRequests.isEmpty)
        let changed = (await panel.confirmSwitch(session: agySession)?.value) == .pending

        #expect(changed && panel.switchError == nil)
        #expect(recorder.switchRequests.first?.launcher == "claude")
        #expect(recorder.segmentReads == 2 && recorder.pillRefreshes == 1 && recorder.kept == nil)
        #expect(recorder.launcherRefreshes == [false, true])
    }

    @Test func upfrontSupervisionPreloadBlocksIncapableTargetsAndExemptsCurrentConnection() async throws {
        let recorder = Recorder()
        recorder.canSwitch = true
        recorder.switchState.supervisionRequired = true
        let panel = AssistantModelPanelModel(key: key, machine: machine, deps: deps(recorder))
        await panel.load()
        #expect(panel.supervisionRequired)

        // From Claude, incapable `agy` is blocked upfront without staging a confirmation dialog.
        let blocked = await panel.choose(launcher: "agy", model: "gemini", session: try session())
        #expect(!blocked && panel.switchPick == nil && recorder.kept == nil && recorder.switchRequests.isEmpty)

        // From `agy` itself (current active connection), picking another model on `agy` stays allowed (exempt).
        let agySession = try session(launcher: "agy", agent: "antigravity")
        let keptCurrent = await panel.choose(launcher: "agy", model: "gemini-3-flash", session: agySession)
        #expect(keptCurrent && panel.switchPick == nil && recorder.kept?.launcher == "agy" && recorder.kept?.model == "gemini-3-flash")
    }

    @Test func supervisionPrecheckAllowsManagedAgyWithExplicitCapability() async throws {
        let recorder = Recorder()
        recorder.canSwitch = true
        recorder.switchState.supervisionRequired = true
        let panel = AssistantModelPanelModel(key: key, machine: machine, deps: deps(recorder))
        await panel.load()
        #expect(panel.supervisionRequired)

        let staged = await panel.choose(launcher: "managed-agy", model: "gemini", session: try session())
        #expect(!staged && panel.switchPick?.launcher == "managed-agy")

        let changed = (await panel.confirmSwitch(session: try session())?.value) == .pending
        #expect(changed && panel.switchError == nil)
        #expect(recorder.switchRequests.first?.launcher == "managed-agy")
        #expect(recorder.segmentReads == 2 && recorder.pillRefreshes == 1 && recorder.kept == nil)
        #expect(recorder.launcherRefreshes == [false, true])
    }

    @Test func supervisionPrecheckBlocksAnIncapableAgyTargetBeforeTheSwitchWrite() async throws {
        let recorder = Recorder()
        recorder.canSwitch = true
        // Suppose supervision became required after panel load (or preload failed): confirmSwitch still refuses safely.
        recorder.switchState.supervisionRequired = false
        let panel = AssistantModelPanelModel(key: key, machine: machine, deps: deps(recorder))
        await panel.load()
        #expect(!panel.supervisionRequired)
        _ = await panel.choose(launcher: "agy", model: "gemini", session: try session())
        recorder.switchState.supervisionRequired = true

        let changed = (await panel.confirmSwitch(session: try session())?.value) == .pending

        #expect(!changed && !panel.switchUncertain && panel.switchPick == nil)
        #expect(panel.switchError == String(localized: "This connection cannot receive separate task follow-up instructions."))
        #expect(recorder.segmentReads == 2 && recorder.switchRequests.isEmpty)
        #expect(recorder.pillRefreshes == 0 && recorder.kept == nil)
        #expect(recorder.launcherRefreshes == [false, true])

        panel.cancelSwitch()
        #expect(panel.switchPick == nil && panel.switchError == nil)
        #expect(recorder.segmentReads == 2 && recorder.switchRequests.isEmpty && recorder.pillRefreshes == 0)
    }

    @Test func supervisionPrecheckAllowsAnAgyTargetWithTheExplicitCapability() async throws {
        let recorder = Recorder()
        recorder.canSwitch = true
        recorder.switchState.supervisionRequired = true
        let panel = AssistantModelPanelModel(key: key, machine: machine, deps: deps(recorder))
        await panel.load()
        _ = await panel.choose(launcher: "agy-capable", model: "gemini", session: try session())

        let changed = (await panel.confirmSwitch(session: try session())?.value) == .pending

        #expect(changed && panel.switchError == nil)
        #expect(recorder.switchRequests.first?.launcher == "agy-capable")
        #expect(recorder.segmentReads == 2 && recorder.pillRefreshes == 1 && recorder.kept == nil)
        #expect(recorder.launcherRefreshes == [false, true])
    }

    @Test func supervisionPrecheckReadsTheLatestTargetCapabilityBeforeTheFirstSwitch() async throws {
        let recorder = Recorder()
        recorder.canSwitch = true
        recorder.switchState.supervisionRequired = false
        let panel = AssistantModelPanelModel(key: key, machine: machine, deps: deps(recorder))
        await panel.load()
        _ = await panel.choose(launcher: "agy", model: "gemini", session: try session())
        recorder.switchState.supervisionRequired = true
        recorder.launcherResponse = APIClient.LaunchersResponse(
            launchers: [Launcher(name: "agy", model: "gemini", agent: "antigravity", assistant: true,
                                 supervisionPolicy: true, source: "agy")],
            default: nil, unavailable: nil)

        let changed = (await panel.confirmSwitch(session: try session())?.value) == .pending

        #expect(changed && panel.switchError == nil)
        #expect(recorder.switchRequests.first?.launcher == "agy")
        #expect(recorder.launcherRefreshes == [false, true])
        #expect(recorder.segmentReads == 2 && recorder.pillRefreshes == 1 && recorder.kept == nil)
    }

    @Test func supervisionCapabilityRefreshFailureDoesNotSubmitTheSwitch() async throws {
        let recorder = Recorder()
        recorder.canSwitch = true
        recorder.switchState.supervisionRequired = true
        let panel = AssistantModelPanelModel(key: key, machine: machine, deps: deps(recorder))
        await panel.load()
        _ = await panel.choose(launcher: "agy-capable", model: "gemini", session: try session())
        recorder.launcherError = APIError(status: 502, message: "capability refresh failed")

        let changed = (await panel.confirmSwitch(session: try session())?.value) == .pending

        #expect(!changed && !panel.switchUncertain && panel.switchPick == nil)
        #expect(panel.switchError == "capability refresh failed")
        #expect(recorder.launcherRefreshes == [false, true])
        #expect(recorder.segmentReads == 2 && recorder.switchRequests.isEmpty && recorder.pillRefreshes == 0)
    }

    @Test func uncertainSwitchRetryKeepsTheExactOperation() async throws {
        let recorder = Recorder()
        recorder.canSwitch = true
        recorder.modelLists["team-api"] = LauncherModels(
            agent: "codex",
            models: [AgentModel(id: "gpt-standard", name: "GPT Standard", efforts: ["low", "medium", "high"])],
            locked: nil, machine: nil
        )
        recorder.switchState.supervisionRequired = true // Native Codex remains eligible without a runtime policy capability.
        recorder.switchError = APIError(status: 502, message: "response unconfirmed", fields: ["delivered": "unknown"])
        let panel = AssistantModelPanelModel(key: key, machine: machine, deps: deps(recorder))
        await panel.load()
        _ = await panel.choose(launcher: "team-api", model: "gpt-standard", session: try session())

        let first = (await panel.confirmSwitch(session: try session())?.value) == .pending
        #expect(!first && panel.switchUncertain && panel.switchPick != nil)
        #expect(panel.switchError?.contains("response unconfirmed") == true)
        #expect(panel.switchError?.contains("Optional(") == false)
        #expect(recorder.kept == nil && recorder.segmentReads == 2 && recorder.switchRequests.count == 1)
        #expect(recorder.pillRefreshes == 0)
        #expect(recorder.launcherRefreshes == [false, true])
        let request = try #require(recorder.switchRequests.first)
        #expect(request.expectedEpoch == 8 && request.sourceMachineID == "box" && request.machineID == "box")
        #expect(request.launcher == "team-api" && request.model == "gpt-standard" && request.effort == "high")
        #expect(request.permissionMode == "acceptEdits")

        panel.switchConfirmationPresented = false
        let replaced = await panel.choose(launcher: "agy", model: "gemini", session: try session())
        #expect(!replaced && panel.switchPick?.launcher == "team-api")
        recorder.switchError = nil
        let second = (await panel.confirmSwitch(session: try session())?.value) == .pending
        #expect(second && panel.switchPick == nil && !panel.switchUncertain)
        #expect(recorder.switchRequests == [request, request])
        #expect(recorder.segmentReads == 3 && recorder.kept == nil && recorder.pillRefreshes == 1)
        #expect(recorder.operationEvents.suffix(3) == ["segments", "status:\(request.operationID)", "post"])
        #expect(recorder.launcherRefreshes == [false, true])
    }

    @Test func aReplayCanReportRejectionEvenWithAnHTTPSuccessStatus() async throws {
        let recorder = Recorder()
        recorder.canSwitch = true
        recorder.switchPhase = "in_doubt"
        let panel = AssistantModelPanelModel(key: key, machine: machine, deps: deps(recorder))
        let session = try session()
        await panel.load()
        _ = await panel.choose(launcher: "team-api", model: "gpt-standard", session: session)

        #expect(await panel.confirmSwitch(session: session)?.value == nil)
        #expect(panel.switchUncertain && panel.switchError != nil && recorder.pillRefreshes == 0)
        let request = try #require(recorder.switchRequests.first)

        recorder.switchPhase = "rejected"
        #expect(await panel.confirmSwitch(session: session)?.value == nil)
        #expect(!panel.switchUncertain && panel.switchError != nil && recorder.pillRefreshes == 1)
        #expect(recorder.switchRequests == [request, request])
        #expect(panel.confirmSwitch(session: session) == nil)

        _ = await panel.choose(launcher: "team-api", model: "new-model", session: session)
        #expect(panel.switchConfirmationPresented && recorder.switchRequests.count == 2)
        recorder.switchPhase = "accepted"
        recorder.onPost = { recorder.switchState.epoch = request.expectedEpoch + 1 }
        #expect(await panel.confirmSwitch(session: session)?.value == .applied)
        #expect(recorder.switchRequests.count == 3 && recorder.switchRequests.last?.operationID != request.operationID)
        #expect(recorder.pillRefreshes == 2)
    }

    @Test func aDefinitelyUndeliveredSwitchReportsTheRefusalWithoutUncertainty() async throws {
        let recorder = Recorder()
        recorder.canSwitch = true
        recorder.switchError = APIError(status: 409, message: "conversation changed", fields: ["delivered": "none"])
        let panel = AssistantModelPanelModel(key: key, machine: machine, deps: deps(recorder))
        await panel.load()
        _ = await panel.choose(launcher: "team-api", model: "gpt-standard", session: try session())

        let changed = (await panel.confirmSwitch(session: try session())?.value) == .pending
        #expect(!changed && !panel.switchUncertain && panel.switchError == "conversation changed")
        #expect(recorder.switchRequests.count == 1 && recorder.kept == nil)
        #expect(recorder.launcherRefreshes == [false])
        panel.cancelSwitch()
        #expect(panel.switchPick == nil && panel.switchError == nil)
    }

    @Test(arguments: [nil, 409, 502] as [Int?])
    func staleUnknownSwitchRequiresASelectionAndFreshConfirmation(replayStatus: Int?) async throws {
        let recorder = Recorder()
        recorder.canSwitch = true
        let panel = AssistantModelPanelModel(key: key, machine: machine, deps: deps(recorder))
        let session = try session()
        await panel.load()
        _ = await panel.choose(launcher: "team-api", model: "gpt-standard", session: session)
        recorder.switchError = APIError(status: 504, message: "timeout", fields: ["delivered": "unknown"])

        #expect(await panel.confirmSwitch(session: session)?.value == nil)
        let original = try #require(recorder.switchRequests.first)
        #expect(panel.switchUncertain)
        let advancesDuringReplay = replayStatus != nil
        if !advancesDuringReplay { recorder.switchState.epoch = 9 }

        // Reopening the same panel and refreshing the catalogue cannot discard a pending operation.
        await panel.load(refresh: true)
        panel.cancelSwitch()
        #expect(panel.switchUncertain && panel.switchPick?.launcher == "team-api")
        let blocked = await panel.choose(launcher: "agy", model: "gemini", session: session)
        #expect(!blocked && panel.switchPick?.launcher == "team-api")
        #expect(recorder.switchRequests == [original])

        recorder.operationEvents = []
        recorder.onPost = { recorder.switchState.epoch = 9 }
        recorder.switchError = APIError(status: replayStatus ?? 409, message: "epoch changed",
                                        fields: replayStatus == 502 ? [:] : ["delivered": "none"])
        #expect(await panel.confirmSwitch(session: session)?.value == nil)
        let check = ["segments", "status:\(original.operationID)"]
        #expect(recorder.operationEvents == (advancesDuringReplay ? check + ["post"] + check : check))
        #expect(recorder.switchRequests == (advancesDuringReplay ? [original, original] : [original]))
        #expect(!panel.switchUncertain && panel.switchPick == nil && !panel.switchConfirmationPresented)
        #expect(panel.switchError == String(localized: "This conversation changed. Choose a connection again."))
        #expect(recorder.pillRefreshes == 1)
        #expect(panel.confirmSwitch(session: session) == nil)

        recorder.onPost = nil
        recorder.switchError = nil
        _ = await panel.choose(launcher: "agy", model: "gemini", session: session)
        #expect(panel.switchConfirmationPresented && panel.switchPick?.launcher == "agy")
        #expect(recorder.switchRequests.count == (advancesDuringReplay ? 2 : 1))
        #expect(await panel.confirmSwitch(session: session)?.value == .pending)
        let fresh = try #require(recorder.switchRequests.last)
        #expect(fresh.operationID != original.operationID && fresh.expectedEpoch == 9)
        #expect(fresh.launcher == "agy" && fresh.model == "gemini" && fresh.permissionMode == original.permissionMode)
    }

    @Test(arguments: ["preparing", "accepted", "rejected", "in_doubt", "superseded"])
    func recordedSwitchOutcomeCanBeRecoveredWithoutReplaying(phase: String) async throws {
        let recorder = Recorder()
        recorder.canSwitch = true
        let panel = AssistantModelPanelModel(key: key, machine: machine, deps: deps(recorder))
        let session = try session()
        await panel.load()
        _ = await panel.choose(launcher: "team-api", model: "gpt-standard", session: session)
        recorder.switchError = APIError(status: 504, message: "reply lost", fields: ["delivered": "unknown"])
        #expect(await panel.confirmSwitch(session: session)?.value == nil)
        let original = try #require(recorder.switchRequests.first)
        recorder.operationStatus = .init(operationID: original.operationID,
                                         phase: phase == "superseded" ? "accepted" : phase,
                                         expectedEpoch: original.expectedEpoch)
        if phase == "accepted" { recorder.switchState.epoch = 9 }
        if phase == "superseded" { recorder.switchState.epoch = 10 }

        let result = await panel.confirmSwitch(session: session)?.value
        #expect(recorder.switchRequests == [original])
        switch phase {
        case "preparing", "accepted":
            #expect(result == (phase == "preparing" ? .pending : .applied))
            #expect(!panel.switchUncertain && panel.switchError == nil && panel.switchPick == nil)
        case "rejected":
            #expect(result == nil && !panel.switchUncertain)
            #expect(panel.switchError == String(localized: "The connection switch was rejected."))
        case "superseded":
            #expect(result == nil && !panel.switchUncertain && panel.switchPick == nil)
            #expect(panel.switchError == String(localized: "This conversation changed. Choose a connection again."))
        default:
            #expect(result == nil && panel.switchUncertain && panel.switchPick != nil)
            #expect(panel.switchError != nil)
        }
    }

    @Test(arguments: ["state", "status", "contradiction", "wrongReceipt"])
    func incompleteEvidenceNeverReleasesUnknownOperation(missing: String) async throws {
        let recorder = Recorder()
        recorder.canSwitch = true
        let panel = AssistantModelPanelModel(key: key, machine: machine, deps: deps(recorder))
        let session = try session()
        await panel.load()
        _ = await panel.choose(launcher: "team-api", model: "gpt-standard", session: session)
        recorder.switchError = APIError(status: 504, message: "reply lost", fields: ["delivered": "unknown"])
        #expect(await panel.confirmSwitch(session: session)?.value == nil)
        let original = try #require(recorder.switchRequests.first)
        recorder.switchState.epoch = 9
        switch missing {
        case "state":
            recorder.segmentError = APIError(status: 504, message: "epoch unavailable")
        case "status":
            recorder.statusError = APIError(status: 504, message: "ledger unavailable")
        case "contradiction":
            recorder.switchState.activeSwitch = .init(operationID: original.operationID, phase: "active")
        default:
            recorder.operationStatus = .init(operationID: original.operationID, phase: "accepted", expectedEpoch: 3)
        }

        recorder.switchError = APIError(status: 409, message: "epoch changed", fields: ["delivered": "none"])
        #expect(await panel.confirmSwitch(session: session)?.value == nil)
        panel.cancelSwitch()
        #expect(panel.switchUncertain && panel.switchPick?.launcher == "team-api" && panel.switchError != nil)
        #expect(recorder.switchRequests == [original, original] && recorder.pillRefreshes == 0)
    }

    @Test func bothPickerEntrancesHoldOneUnverifiedOperationWithinTheHubAndConversation() async throws {
        let recorder = Recorder()
        recorder.canSwitch = true
        let store = AssistantModelPanelStore()
        func open(_ key: SessionKey, in hub: AssistantModelPanelStore) -> AssistantModelPanelModel {
            hub.panel(for: key) { AssistantModelPanelModel(key: key, machine: machine, deps: deps(recorder)) }
        }
        let session = try session()
        var composer: AssistantModelPanelModel? = open(key, in: store)
        await composer?.load()
        _ = await composer?.choose(launcher: "team-api", model: "gpt-standard", session: session)
        let topBar = open(key, in: store)
        #expect(topBar === composer)
        recorder.switchError = APIError(status: 504, message: "reply lost", fields: ["delivered": "unknown"])
        let first = try #require(composer?.confirmSwitch(session: session))
        #expect(topBar.confirmSwitch(session: session) == nil)
        #expect(await first.value == nil)
        let original = try #require(recorder.switchRequests.first)

        topBar.cancelSwitch()
        composer = nil
        let reopened = open(key, in: store)
        #expect(reopened.switchUncertain)
        #expect(!(await reopened.choose(launcher: "agy", model: "different", session: session)))
        #expect(!(await reopened.followDefault()))
        #expect(reopened.switchPick?.model == "gpt-standard")
        #expect(recorder.switchRequests == [original] && recorder.kept == nil && !recorder.dropped)

        let otherKey = SessionKey(machineID: key.machineID, sessionID: "other-chat")
        for other in [open(otherKey, in: store), open(key, in: AssistantModelPanelStore())] {
            await other.load()
            _ = await other.choose(launcher: "agy", model: "different", session: session)
            #expect(other.switchConfirmationPresented && !other.switchUncertain)
            other.cancelSwitch()
        }
        recorder.switchError = nil
        #expect(await reopened.confirmSwitch(session: session)?.value == .pending)
        #expect(recorder.switchRequests == [original, original])
    }

    @Test func closedPanelsStayAliveOnlyWhileTheirSwitchNeedsAnAnswer() async throws {
        let recorder = Recorder()
        recorder.canSwitch = true
        let store = AssistantModelPanelStore()
        func open() -> AssistantModelPanelModel {
            store.panel(for: key) { AssistantModelPanelModel(key: key, machine: machine, deps: deps(recorder)) }
        }
        let session = try session()
        weak var closed: AssistantModelPanelModel?
        do {
            let panel = open()
            closed = panel
            await panel.load()
            _ = await panel.choose(launcher: "team-api", model: "gpt-standard", session: session)
            recorder.switchError = APIError(status: 504, message: "reply lost", fields: ["delivered": "unknown"])
            #expect(await panel.confirmSwitch(session: session)?.value == nil)
        }
        #expect(closed != nil)
        do {
            let reopened = open()
            #expect(reopened === closed && reopened.switchUncertain)
            let original = try #require(recorder.switchRequests.first)
            recorder.operationStatus = .init(operationID: original.operationID, phase: "rejected",
                                             expectedEpoch: original.expectedEpoch)
            #expect(await reopened.confirmSwitch(session: session)?.value == nil)
            #expect(!reopened.switchUncertain)
        }
        #expect(closed == nil)
    }

    @Test func replacingTheHubAccountDuringPreflightPreventsTheOldPanelFromWriting() async throws {
        let recorder = Recorder()
        recorder.canSwitch = true
        let panel = AssistantModelPanelModel(key: key, machine: machine,
                                             isCurrent: { recorder.accountIsCurrent }, deps: deps(recorder))
        let session = try session()
        await panel.load()
        _ = await panel.choose(launcher: "team-api", model: "gpt-standard", session: session)
        recorder.onSegments = { [weak recorder] in recorder?.accountIsCurrent = false }
        #expect(await panel.confirmSwitch(session: session)?.value == nil)
        #expect(!panel.isCurrent && recorder.switchRequests.isEmpty)
        #expect(panel.confirmSwitch(session: session) == nil)
    }

    @Test(arguments: [false, true])
    func registeredRejectionRequiresANewChoiceEvenIfEpochAdvancesAfterTheLookup(advanceBeforeLookup: Bool) async throws {
        let recorder = Recorder()
        recorder.canSwitch = true
        recorder.switchState.epoch = 5
        let panel = AssistantModelPanelModel(key: key, machine: machine, deps: deps(recorder))
        let session = try session()
        await panel.load()
        _ = await panel.choose(launcher: "team-api", model: "old-model", session: session)
        recorder.switchError = APIError(status: 504, message: "reply lost", fields: ["delivered": "unknown"])
        #expect(await panel.confirmSwitch(session: session)?.value == nil)
        let original = try #require(recorder.switchRequests.first)
        if advanceBeforeLookup { recorder.switchState.epoch = 7 }
        // Older receipt shape omits the epoch, but its ID still names the scoped operation.
        recorder.operationStatus = .init(operationID: original.operationID, phase: "rejected",
                                         expectedEpoch: advanceBeforeLookup ? original.expectedEpoch : nil)
        #expect(await panel.confirmSwitch(session: session)?.value == nil)
        #expect(!panel.switchUncertain && panel.switchPick == nil && !panel.switchConfirmationPresented)
        #expect(recorder.pillRefreshes == 1)
        #expect(panel.switchError == (advanceBeforeLookup
            ? String(localized: "This conversation changed. Choose a connection again.")
            : String(localized: "The connection switch was rejected.")))

        recorder.switchState.epoch = 7
        #expect(panel.confirmSwitch(session: session) == nil && recorder.switchRequests == [original])
        _ = await panel.choose(launcher: "agy", model: "replacement", session: session)
        #expect(panel.switchConfirmationPresented && recorder.switchRequests == [original])
        recorder.switchError = nil
        #expect(await panel.confirmSwitch(session: session)?.value == .pending)
        #expect(recorder.switchRequests.map(\.expectedEpoch) == [5, 7])
        #expect(recorder.switchRequests.last?.operationID != original.operationID)
        #expect(recorder.switchRequests.last?.model == "replacement")
    }

    @Test(arguments: [false, true])
    func acceptedReceiptWithUnavailableSegmentsAllowsOnlyReadOnlyVerification(superseded: Bool) async throws {
        let recorder = Recorder()
        recorder.canSwitch = true
        let panel = AssistantModelPanelModel(key: key, machine: machine, deps: deps(recorder))
        let session = try session()
        await panel.load()
        _ = await panel.choose(launcher: "team-api", model: "gpt-standard", session: session)
        recorder.switchError = APIError(status: 504, message: "reply lost", fields: ["delivered": "unknown"])
        #expect(await panel.confirmSwitch(session: session)?.value == nil)
        let original = try #require(recorder.switchRequests.first)
        recorder.operationStatus = .init(operationID: original.operationID, phase: "accepted",
                                         expectedEpoch: original.expectedEpoch)
        recorder.segmentError = APIError(status: 504, message: "segments unavailable")
        #expect(await panel.confirmSwitch(session: session)?.value == nil)
        #expect(panel.switchCheckOnly && panel.switchUncertain && recorder.pillRefreshes == 0)
        #expect(panel.switchError == String(localized: "The switch was accepted. Check which connection is now in use."))
        #expect(!(await panel.choose(launcher: "claude", model: "another", session: session)))
        panel.cancelSwitch()
        recorder.operationEvents = []
        recorder.operationStatus = nil
        #expect(await panel.confirmSwitch(session: nil)?.value == nil)
        #expect(recorder.operationEvents == ["segments"] && panel.switchCheckOnly)

        recorder.segmentError = nil
        recorder.switchState.epoch = original.expectedEpoch + (superseded ? 2 : 1)
        #expect(await panel.confirmSwitch(session: nil)?.value == (superseded ? nil : .applied))
        #expect(recorder.operationEvents == ["segments", "segments"] && recorder.switchRequests == [original])
        #expect(!panel.switchCheckOnly && !panel.switchUncertain && panel.switchPick == nil)
        #expect(recorder.pillRefreshes == 1)
    }

    @Test func directlyAcceptedReceiptUsesTheCurrentSegmentsRatherThanThePreflightRead() async throws {
        let recorder = Recorder()
        recorder.canSwitch = true
        recorder.switchPhase = "accepted"
        recorder.onPost = { recorder.segmentError = APIError(status: 502, message: "segments unavailable") }
        let panel = AssistantModelPanelModel(key: key, machine: machine, deps: deps(recorder))
        let session = try session()
        await panel.load()
        _ = await panel.choose(launcher: "team-api", model: "gpt-standard", session: session)
        #expect(await panel.confirmSwitch(session: session)?.value == nil)
        #expect(panel.switchCheckOnly && recorder.switchRequests.count == 1 && recorder.pillRefreshes == 0)
        #expect(await panel.confirmSwitch(session: session)?.value == nil)
        #expect(recorder.switchRequests.count == 1)
    }

    @Test(arguments: ["launcher", "route", "default"])
    func aNewPickOrDefaultClearsThePreviousRefusalEvenIfTheNewWriteFails(next: String) async throws {
        let recorder = Recorder()
        recorder.canSwitch = true
        recorder.keepSucceeded = false
        recorder.dropSucceeded = false
        let panel = AssistantModelPanelModel(key: key, machine: machine, deps: deps(recorder))
        let session = try session()
        await panel.load()
        _ = await panel.choose(launcher: "team-api", model: "gpt-standard", session: session)
        recorder.switchError = APIError(status: 409, message: "Codex was refused", fields: ["delivered": "none"])
        #expect(await panel.confirmSwitch(session: session)?.value == nil)
        #expect(panel.switchError == "Codex was refused" && !panel.switchUncertain)
        #expect(panel.confirmSwitch(session: session) == nil && recorder.switchRequests.count == 1)
        if next == "default" {
            #expect(!(await panel.followDefault()) && recorder.dropped)
        } else if next == "route" {
            let route = AssistantModelChoice.ExecutionRoute(id: "execution:gw:claude", channel: "gw",
                                                             runtime: "claude", title: "Gateway", models: [])
            #expect(!(await panel.chooseRoute(route, model: "another-claude", session: session)))
            #expect(recorder.kept?.channel == "gw")
        } else {
            #expect(!(await panel.choose(launcher: "claude", model: "another-claude", session: session)))
            #expect(recorder.kept?.model == "another-claude")
        }
        #expect(panel.switchError == nil && panel.switchPick == nil && !panel.switchConfirmationPresented)
        #expect(panel.confirmSwitch(session: session) == nil && recorder.switchRequests.count == 1)
    }

    @Test func switchEndpointsCarryMachineEpochAndTheExactRequestBody() async throws {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/assistant/conversations/chat/segments", json: #"{"enabled":true,"epoch":8}"#)
        hub.on("POST", "/api/v1/assistant/conversations/chat/switch",
               json: #"{"operation_id":"3fa85f64-5717-4562-b3fc-2c963f66afa6","phase":"preparing"}"#)
        let statusPath = "/api/v1/assistant/conversations/chat/switch/3fa85f64-5717-4562-b3fc-2c963f66afa6"
        hub.on("GET", statusPath,
               json: #"{"operation_id":"3fa85f64-5717-4562-b3fc-2c963f66afa6","phase":"prepared","expected_epoch":8}"#)
        let state = try await hub.client.conversationSwitchState(machine: "box", conversation: "chat")
        let request = APIClient.ConversationSwitchRequest(
            operationID: "3fa85f64-5717-4562-b3fc-2c963f66afa6", expectedEpoch: state.epoch,
            sourceMachineID: "box", machineID: "box", launcher: "agy", model: nil, effort: nil,
            permissionMode: "acceptEdits")
        let receipt = try await hub.client.switchConversation(machine: "box", conversation: "chat", request: request)

        #expect(receipt.operationID == request.operationID && receipt.phase == "preparing")

        let status = try await hub.client.conversationSwitchStatus(machine: "box", conversation: "chat", operationID: request.operationID)
        #expect(status.operationID == request.operationID && status.expectedEpoch == 8 && status.phase == "prepared")
        #expect(hub.sent("GET", statusPath).first?.query["machine_id"] == "box")
        #expect(state.enabled && state.epoch == 8)
        #expect(hub.sent("GET", "/api/v1/assistant/conversations/chat/segments").first?.query["machine_id"] == "box")
        let sent = try #require(hub.sent("POST", "/api/v1/assistant/conversations/chat/switch").first?.body)
        let body = try #require(JSONSerialization.jsonObject(with: sent) as? [String: Any])
        #expect(body["operation_id"] as? String == request.operationID)
        #expect(body["expected_epoch"] as? Int == 8 && body["source_machine_id"] as? String == "box")
        #expect(body["machine_id"] as? String == "box" && body["launcher"] as? String == "agy")
        #expect(body["permission_mode"] as? String == "acceptEdits")
    }

    @Test func agyToClaudeStagesSwitchEvenWhenMainDefaultIsClaudeAndBlocksPutModelWhenCanSwitchIsFalse() async throws {
        let recorder = Recorder()
        recorder.canSwitch = true
        recorder.launcherResponse = APIClient.LaunchersResponse(
            launchers: response.launchers,
            default: LauncherDefault(provider: "launcher.claude", model: "claude-opus-5-5", effort: "high", runtime: nil),
            unavailable: nil
        )
        let panel = AssistantModelPanelModel(key: key, machine: machine, deps: deps(recorder))
        await panel.load()
        let agySession = try session(launcher: "agy", agent: "agy")

        // Tapping Claude's configured Main default model on an AGY session must stage POST /switch, never no-op or PUT /model.
        let staged = await panel.choose(launcher: "claude", model: "claude-opus-5-5", session: agySession)
        #expect(!staged)
        #expect(panel.switchPick == ModelPick(launcher: "claude", model: "claude-opus-5-5", effort: nil))
        #expect(panel.switchDestination == "Claude Code")
        #expect(recorder.kept == nil && recorder.switchRequests.isEmpty)

        let confirmed = (await panel.confirmSwitch(session: agySession)?.value) == .pending
        #expect(confirmed)
        #expect(recorder.switchRequests.count == 1)
        #expect(recorder.switchRequests.first?.launcher == "claude")
        #expect(recorder.switchRequests.first?.model == "claude-opus-5-5")
        #expect(recorder.switchRequests.first?.effort == nil)
        #expect(recorder.kept == nil)

        // When canSwitch is false, choosing another known engine (agy -> claude or claude -> agy) never sends PUT /model.
        recorder.canSwitch = false
        let blockedFromAgy = await panel.choose(launcher: "claude", model: "claude-opus-5-5", session: agySession)
        #expect(!blockedFromAgy && panel.switchPick == nil && recorder.kept == nil)
        let blockedToAgy = await panel.choose(launcher: "agy", model: "gemini", session: try session())
        #expect(!blockedToAgy && panel.switchPick == nil && recorder.kept == nil)

        // When hub features arrive after init/load, choose refreshes canSwitch and stages the explicit switch cleanly.
        recorder.canSwitch = true
        let stagedAfterHello = await panel.choose(launcher: "team-api", model: "gpt-standard", session: agySession)
        #expect(!stagedAfterHello)
        #expect(panel.switchPick == ModelPick(launcher: "team-api", model: "gpt-standard", effort: nil))
        #expect(recorder.kept == nil)
    }

    @Test func agyAccountsShareOneProductButSwitchThroughConfirmedHandoff() async throws {
        let recorder = Recorder()
        recorder.canSwitch = true
        var catalog = response
        catalog.launchers.append(Launcher(name: "agy@work", agent: "agy", assistant: true, source: "agy"))
        recorder.launcherResponse = catalog
        let panel = AssistantModelPanelModel(key: key, machine: machine, deps: deps(recorder))
        await panel.load()
        let products = panel.products
        #expect(products.filter { AgyAccountChoice.matches($0.name) }.map(\.name) == ["agy"])
        #expect(panel.agyProfiles.hasLaunchers && panel.agyProfiles.availableCount == nil)
        let choice = AgyAccountChoice(machine: machine, launcher: "agy@work")
        #expect(panel.acceptsAccount(choice, launcher: "agy@work", excluding: "agy"))
        #expect(!panel.acceptsAccount(choice, launcher: "agy", excluding: nil))
        #expect(!panel.acceptsAccount(nil, launcher: "agy@work", excluding: nil))
        let source = try session(launcher: "agy", agent: "agy")
        let staged = await panel.choose(launcher: "agy@work", model: "gemini", session: source)
        #expect(!staged && panel.switchConfirmationPresented && recorder.kept == nil)
        #expect(recorder.switchRequests.isEmpty)
        var moved = source
        moved.executionMachineID = "other"
        #expect(panel.confirmSwitch(session: moved) == nil)
        #expect(await panel.confirmSwitch(session: source)?.value == .pending)
        #expect(recorder.switchRequests.first?.launcher == "agy@work")
        #expect(recorder.switchRequests.first?.machineID == machine.id)
        #expect(recorder.kept == nil)
    }

    @Test func agyRefusesOldComputerAndDoesNotFallBackToAnInPlaceChange() async throws {
        let recorder = Recorder()
        var catalog = response
        catalog.launchers.append(Launcher(name: "agy@work", agent: "agy", assistant: true, source: "agy"))
        recorder.launcherResponse = catalog
        let store = AssistantModelPanelStore()
        let panel = store.panel(for: key, machine: machine) {
            AssistantModelPanelModel(key: key, machine: machine, deps: deps(recorder))
        }
        await panel.load()
        var source = try session(launcher: "agy", agent: "agy")
        let unsupported = await panel.choose(launcher: "agy@work", model: "gemini", session: source)
        #expect(!unsupported && recorder.kept == nil && panel.switchPick == nil)
        recorder.canSwitch = true
        source.executionMachineID = "other"
        let stale = await panel.choose(launcher: "agy@work", model: "gemini", session: source)
        #expect(!stale && panel.switchPick == nil && recorder.kept == nil)
        let target = source.executionMachineRef
        let reopened = store.panel(for: key, machine: target) {
            AssistantModelPanelModel(key: key, machine: target, deps: deps(recorder))
        }
        #expect(reopened !== panel && reopened.machine == target)
        await reopened.load()
        let oldChoice = AgyAccountChoice(machine: machine, launcher: "agy@work")
        #expect(!reopened.acceptsAccount(oldChoice, launcher: "agy@work", excluding: nil))
        let newChoice = AgyAccountChoice(machine: target, launcher: "agy@work")
        #expect(reopened.acceptsAccount(newChoice, launcher: "agy@work", excluding: nil))
    }

    @Test func unresolvedAgyHandoffCannotBeReusedOnAnotherComputer() async throws {
        let recorder = Recorder()
        recorder.canSwitch = true
        let store = AssistantModelPanelStore()
        let original = store.panel(for: key, machine: machine) {
            AssistantModelPanelModel(key: key, machine: machine, deps: deps(recorder))
        }
        await original.load()
        let source = try session()
        _ = await original.choose(launcher: "agy", model: "gemini", session: source)
        recorder.switchError = APIError(status: 504, message: "reply lost", fields: ["delivered": "unknown"])
        _ = await original.confirmSwitch(session: source)?.value
        #expect(original.switchUncertain)
        let target = MachineRef(id: "other")
        let replacement = store.panel(for: key, machine: target) {
            AssistantModelPanelModel(key: key, machine: target, deps: deps(recorder))
        }
        #expect(replacement.machine == target && replacement.switchPick == nil)
        #expect(replacement.confirmSwitch(session: source) == nil)
        #expect(recorder.switchRequests.count == 1)
    }

    @Test func agySameEngineWithAntigravityAliasUsesInPlacePickWithoutSwitch() async throws {
        let recorder = Recorder()
        recorder.canSwitch = true
        let panel = AssistantModelPanelModel(key: key, machine: machine, deps: deps(recorder))
        await panel.load()
        let agyNameless = try JSON.decoder.decode(Session.self, from: Data(
            #"{"machine_id":"box","session_id":"main","agent":"agy","source_kind":"runtime","source_instance_id":"agy","model":"gemini-3-pro","effort":"high"}"#.utf8))

        let kept = await panel.choose(launcher: "agy", model: "gemini-3-flash", session: agyNameless)
        #expect(kept)
        #expect(panel.switchPick == nil && recorder.switchRequests.isEmpty)
        #expect(recorder.kept == ModelPick(launcher: "agy", model: "gemini-3-flash", effort: "high"))
    }

    @Test func executionCatalogRoutesSupportSupervisedPickingSwitchingAndEffortSanitization() async throws {
        let recorder = Recorder()
        recorder.canSwitch = true
        recorder.switchState.supervisionRequired = true
        recorder.catalog = ExecutionCatalog(
            runtimes: [
                ExecutionRuntimeCapability(runtime: "claude", protocols: ["messages"], efforts: ["low", "medium", "high", "max"], managed: true),
                ExecutionRuntimeCapability(runtime: "codex", protocols: ["responses"], efforts: ["low", "medium", "high"], managed: true),
                ExecutionRuntimeCapability(runtime: "agy", protocols: ["gemini"], managed: true),
            ],
            channels: [
                ExecutionChannelSupply(
                    name: "gw", displayName: "Gateway", kind: "managed",
                    runtimes: ["claude", "codex", "agy"],
                    models: [
                        ExecutionChannelModel(canonical: "claude-sonnet-5-5", name: "Sonnet 5.5", efforts: ["low", "high"]),
                        ExecutionChannelModel(canonical: "gpt-5", name: "GPT-5", efforts: ["low", "medium", "high"]),
                    ],
                    modelPolicy: ExecutionModelPolicy(mode: "passthrough")
                )
            ],
            machines: [
                ExecutionMachineReadiness(machine: "box", online: true, known: true, runtimes: ["claude", "codex", "agy"], channels: ["gw"])
            ],
            verdicts: nil
        )
        let panel = AssistantModelPanelModel(key: key, machine: machine, deps: deps(recorder))
        await panel.load()
        #expect(panel.supervisionRequired)
        #expect(panel.executionRoutes.count == 3)

        let claudeRoute = try #require(panel.executionRoutes.first { $0.runtime == "claude" })
        let codexRoute = try #require(panel.executionRoutes.first { $0.runtime == "codex" })
        let agyRoute = try #require(panel.executionRoutes.first { $0.runtime == "agy" })

        // Supervised conversation blocks passthrough AGY route upfront.
        let claudeMaxSession = try session(launcher: "claude", agent: "claude", effort: "max")
        #expect(await !panel.chooseRoute(agyRoute, model: "gemini", session: claudeMaxSession))
        #expect(panel.switchPick == nil && recorder.kept == nil)

        // Same-engine passthrough Claude route keeps pick in-place and clears unsupported "max" effort.
        #expect(await panel.chooseRoute(claudeRoute, model: "claude-sonnet-5-5", session: claudeMaxSession))
        #expect(recorder.kept == ModelPick(launcher: "", model: "claude-sonnet-5-5", effort: nil, runtime: "claude", channel: "gw"))

        // Cross-engine passthrough Codex route stages & confirms switch with runtime/channel and cleared incompatible effort.
        #expect(await !panel.chooseRoute(codexRoute, model: "gpt-5", session: claudeMaxSession))
        #expect(panel.switchPick == ModelPick(launcher: "", model: "gpt-5", effort: nil, runtime: "codex", channel: "gw"))
        #expect(await panel.confirmSwitch(session: claudeMaxSession)?.value == .pending)
        let sent = try #require(recorder.switchRequests.last)
        #expect(sent.launcher == "" && sent.runtime == "codex" && sent.channel == "gw" && sent.model == "gpt-5" && sent.effort == nil)
    }

    @Test func confirmSwitchTargetsExecutionMachineWhileKeepingLogicalSourceMachine() async throws {
        let recorder = Recorder()
        recorder.canSwitch = true
        recorder.modelLists["team-api"] = LauncherModels(
            agent: "codex",
            models: [AgentModel(id: "gpt-5", name: "GPT-5", efforts: ["low", "medium", "high"])],
            locked: nil, machine: nil
        )
        let execMachine = MachineRef(id: "node-b")
        let panel = AssistantModelPanelModel(key: key, machine: execMachine, deps: deps(recorder))
        await panel.load()
        let switchedSession = try JSON.decoder.decode(Session.self, from: Data(
            #"{"machine_id":"box","execution_machine_id":"node-b","session_id":"main","launcher":"claude","agent":"claude","model":"opus","effort":"max","permission_mode":"acceptEdits"}"#.utf8))

        // Effort "max" is unsupported by Codex `gpt-5` -> cleared; switch targets `node-b` with source `box`.
        _ = await panel.choose(launcher: "team-api", model: "gpt-5", session: switchedSession)
        #expect(panel.switchPick == ModelPick(launcher: "team-api", model: "gpt-5", effort: nil))
        #expect(await panel.confirmSwitch(session: switchedSession)?.value == .pending)
        let req = try #require(recorder.switchRequests.last)
        #expect(req.sourceMachineID == "box")
        #expect(req.machineID == "node-b")
        #expect(req.effort == nil)
    }

    @Test func supersededSegmentsPreloadCannotOverwriteNewerRefreshState() async throws {
        let recorder = Recorder()
        recorder.canSwitch = true
        var call = 0
        var resumeFirst: CheckedContinuation<APIClient.ConversationSwitchState, Never>?
        recorder.switchStateHandler = {
            call += 1
            if call == 1 {
                return await withCheckedContinuation { resumeFirst = $0 }
            }
            return APIClient.ConversationSwitchState(enabled: true, epoch: 9, supervisionRequired: false)
        }
        let panel = AssistantModelPanelModel(key: key, machine: machine, deps: deps(recorder))
        let firstLoad = Task { await panel.load() }
        while resumeFirst == nil { await Task.yield() }

        // A newer refresh completes with supervisionRequired = false before the stale first preload resolves with true.
        await panel.load(refresh: true)
        #expect(!panel.supervisionRequired)

        resumeFirst?.resume(returning: APIClient.ConversationSwitchState(enabled: true, epoch: 8, supervisionRequired: true))
        await firstLoad.value
        #expect(!panel.supervisionRequired)
    }

    @Test func pinToggleRequiresCapabilityAndCallsPinDepWithoutModelWrite() async {
        let recorder = Recorder()
        let panelOff = AssistantModelPanelModel(key: key, machine: machine, deps: deps(recorder))
        #expect(!panelOff.canPin)
        #expect(await panelOff.setPinned(true) == false)
        #expect(recorder.pinCalls.isEmpty)

        recorder.canPin = true
        let panelOn = AssistantModelPanelModel(key: key, machine: machine, deps: deps(recorder))
        #expect(panelOn.canPin)
        #expect(await panelOn.setPinned(true) == true)

        // Hiding the control while the sheet is open does not clear a pin or let a stale tap change it.
        recorder.canPin = false
        #expect(!panelOn.canPin)
        #expect(await panelOn.setPinned(false) == false)
        #expect(recorder.pinCalls == [true])
        recorder.canPin = true
        #expect(await panelOn.setPinned(false) == true)
        #expect(recorder.pinCalls == [true, false])
        #expect(recorder.kept == nil)
        #expect(recorder.dropped == false)
    }

    @Test func missingMainLauncherCanFollowRuntimeDefaultDirectlyAndRuntimeDefaultRowStagesSwitch() async throws {
        let recorder = Recorder()
        recorder.canSwitch = true
        let runtime = Launcher(name: "runtime", model: "默认", agent: "claude", assistant: true, source: "runtime")
        let codex = Launcher(name: "codex-gw", model: "gpt-5.5", agent: "codex", source: "persona")
        let teamAPI = Launcher(name: "team-api", model: "claude-sonnet-4-5", agent: "claude", source: "persona")
        recorder.launcherResponse = APIClient.LaunchersResponse(
            launchers: [runtime, codex, teamAPI],
            default: LauncherDefault(provider: "launcher.runtime", model: nil, effort: nil, runtime: nil),
            unavailable: nil
        )
        recorder.modelLists["runtime"] = LauncherModels(agent: "claude", models: [], locked: nil, machine: nil)
        recorder.modelLists["codex-gw"] = LauncherModels(agent: "codex", models: [], locked: nil, machine: nil)
        recorder.modelLists["team-api"] = LauncherModels(agent: "claude", models: [], locked: nil, machine: nil)

        let panel = AssistantModelPanelModel(key: key, machine: machine, deps: deps(recorder))
        let claudeSession = try session(launcher: "claude", agent: "claude", effort: "high")
        await panel.load()

        let effective = AssistantModelChoice.effective(session: claudeSession, response: panel.response, rule: .main)
        #expect(effective == AssistantModelChoice.Effective(launcher: "claude", model: "opus", effort: "high", source: .own))
        #expect(!effective.picked)
        #expect(panel.isMissing(effective))
        #expect(panel.reachableDefaultLauncher(session: claudeSession, effective: effective) == runtime)
        #expect(AssistantModelChoice.showsDefaultRow(
            runtime,
            models: panel.models("runtime"),
            configured: AssistantModelChoice.configuredFallback(runtime, models: panel.models("runtime"), locked: panel.list("runtime")?.locked),
            listLoaded: panel.list("runtime") != nil,
            selected: AssistantModelChoice.selectedModel(effective, launcher: "runtime")
        ))

        // Tapping the synthesized Default row on the runtime launcher stages an explicit connection switch.
        let pickedDefaultRow = await panel.choose(launcher: "runtime", model: nil, session: claudeSession)
        #expect(!pickedDefaultRow)
        #expect(panel.switchConfirmationPresented)
        #expect(panel.switchPick == ModelPick(launcher: "runtime", model: nil, effort: "high"))
        #expect(panel.switchDestination == "runtime")
        panel.cancelSwitch()

        // Tapping Follow default on the missing-launcher card follows the Main Chat default even with effective.picked == false.
        let followed = await panel.followDefault(session: claudeSession)
        #expect(!followed)
        #expect(panel.switchConfirmationPresented)
        #expect(panel.switchPick == ModelPick(launcher: "runtime", model: nil, effort: "high"))
        #expect(panel.switchDestination == "runtime")
        #expect(await panel.confirmSwitch(session: claudeSession)?.value == .pending)
        let req = try #require(recorder.switchRequests.last)
        #expect(req.launcher == "runtime" && req.model == nil && req.effort == "high")
        #expect(!recorder.dropped && recorder.kept == nil)

        // When switching is unavailable on a same-engine runtime, followDefault(session:) saves the pick directly.
        recorder.canSwitch = false
        #expect(await panel.followDefault(session: claudeSession))
        #expect(recorder.kept == ModelPick(launcher: "runtime", model: nil, effort: "high"))
        #expect(!recorder.dropped)

        // When the conversation already has a saved pick, followDefault(session:) still drops that pick.
        let pickedSession = try JSON.decoder.decode(Session.self, from: Data(
            #"{"machine_id":"box","session_id":"main","launcher":"claude","agent":"claude","model":"opus","effort":"high","model_pick":{"launcher":"old-gw","model":"opus"}}"#.utf8))
        #expect(await panel.followDefault(session: pickedSession))
        #expect(recorder.dropped)
    }

    // MARK: - Handoff the hub asks for (explicit_switch_required)

    private func switchRequired(delivered: String? = "none", reason: String? = "explicit_switch_required") -> APIError {
        var fields: [String: String] = [:]
        fields["reason"] = reason
        fields["delivered"] = delivered
        return APIError(status: 409, message: "Switch required", fields: fields)
    }

    private var claudeRouteCatalog: ExecutionCatalog {
        ExecutionCatalog(
            runtimes: [ExecutionRuntimeCapability(runtime: "claude", protocols: ["messages"], efforts: ["low", "high"], managed: true)],
            channels: [
                ExecutionChannelSupply(
                    name: "gw", displayName: "Gateway", kind: "managed", runtimes: ["claude"],
                    models: [ExecutionChannelModel(canonical: "claude-sonnet-5-5", name: "Sonnet 5.5", efforts: ["low", "high"])],
                    modelPolicy: ExecutionModelPolicy(mode: "passthrough")
                )
            ],
            machines: [ExecutionMachineReadiness(machine: "box", online: true, known: true, runtimes: ["claude"], channels: ["gw"])],
            verdicts: nil
        )
    }

    /// Picks the same engine in place (no local switch needed) through the launcher row or the passthrough route row.
    private func pickInPlace(_ entrance: String, panel: AssistantModelPanelModel, session: Session) async throws -> Bool {
        if entrance == "launcher" { return await panel.choose(launcher: "claude", model: "haiku", session: session) }
        let route = try #require(panel.executionRoutes.first { $0.runtime == "claude" })
        return await panel.chooseRoute(route, model: "claude-sonnet-5-5", session: session)
    }

    @Test func onlyADeliveredNoneExplicitSwitchRefusalOnASwitchableConversationHandsOff() {
        #expect(ConversationModelKeep.refused(switchRequired(), canSwitch: true) == .handoffRequired)
        #expect(ConversationModelKeep.refused(switchRequired(), canSwitch: false) == .failed)
        #expect(ConversationModelKeep.refused(switchRequired(delivered: "unknown"), canSwitch: true) == .failed)
        #expect(ConversationModelKeep.refused(switchRequired(delivered: nil), canSwitch: true) == .failed)
        #expect(ConversationModelKeep.refused(switchRequired(reason: "launcher_other_kind"), canSwitch: true) == .failed)
        #expect(ConversationModelKeep.refused(URLError(.notConnectedToInternet), canSwitch: true) == .failed)
    }

    @Test(arguments: ["launcher", "route"])
    func anExplicitSwitchRefusalOpensTheSwitchConfirmationWithoutAnError(entrance: String) async throws {
        let recorder = Recorder()
        recorder.canSwitch = true
        recorder.catalog = claudeRouteCatalog
        recorder.keepError = switchRequired()
        let panel = AssistantModelPanelModel(key: key, machine: machine, deps: deps(recorder))
        await panel.load()
        let session = try session()

        let changed = try await pickInPlace(entrance, panel: panel, session: session)

        // The in-place pick went to the hub first: the client can't predict this refusal.
        let expected = entrance == "launcher"
            ? ModelPick(launcher: "claude", model: "haiku", effort: "high")
            : ModelPick(launcher: "", model: "claude-sonnet-5-5", effort: "high", runtime: "claude", channel: "gw")
        #expect(!changed && recorder.kept == expected && recorder.keepCanSwitch == [true])
        #expect(recorder.shownErrors.isEmpty)
        #expect(panel.switchConfirmationPresented && panel.switchPick == expected && panel.busyLauncher == nil)
        let route = panel.executionRoutes.first { $0.runtime == "claude" }
        let claude = response.launchers.first { $0.name == "claude" }
        #expect(panel.switchDestination == (entrance == "launcher" ? claude?.title : route?.title))
        #expect(panel.switchError == nil && recorder.switchRequests.isEmpty)

        // Confirming hands off through the switch endpoint with the same pick.
        panel.switchConfirmationPresented = false
        #expect(await panel.confirmSwitch(session: session)?.value == .pending)
        let request = try #require(recorder.switchRequests.first)
        #expect(recorder.switchRequests.count == 1)
        #expect(request.launcher == expected.launcher && request.model == expected.model && request.effort == expected.effort)
        #expect(request.runtime == expected.runtime && request.channel == expected.channel)
        #expect(recorder.shownErrors.isEmpty && panel.switchError == nil)
    }

    @Test(arguments: [
        ["code": "busy", "delivered": "none"],
        ["reason": "launcher_other_kind", "delivered": "none"],
        ["reason": "explicit_switch_required", "delivered": "unknown"],
        ["reason": "explicit_switch_required"],
    ])
    func anyOtherConflictStillShowsTheErrorAndOpensNoConfirmation(fields: [String: String]) async throws {
        for entrance in ["launcher", "route"] {
            let recorder = Recorder()
            recorder.canSwitch = true
            recorder.catalog = claudeRouteCatalog
            recorder.keepError = APIError(status: 409, message: "Refused", fields: fields)
            let panel = AssistantModelPanelModel(key: key, machine: machine, deps: deps(recorder))
            await panel.load()

            let changed = try await pickInPlace(entrance, panel: panel, session: try session())

            #expect(!changed && recorder.kept != nil && recorder.keepCanSwitch == [true])
            #expect(recorder.shownErrors == ["Refused"])
            #expect(!panel.switchConfirmationPresented && panel.switchPick == nil && panel.switchDestination.isEmpty)
            #expect(recorder.switchRequests.isEmpty && recorder.segmentReads == 1)
        }
    }

    @Test(arguments: ["launcher", "route"])
    func aConversationThatCannotSwitchKeepsTheError(entrance: String) async throws {
        let recorder = Recorder()
        recorder.canSwitch = false
        recorder.catalog = claudeRouteCatalog
        recorder.keepError = switchRequired()
        let panel = AssistantModelPanelModel(key: key, machine: machine, deps: deps(recorder))
        await panel.load()

        let changed = try await pickInPlace(entrance, panel: panel, session: try session())

        #expect(!changed && recorder.kept != nil && recorder.keepCanSwitch == [false])
        #expect(recorder.shownErrors == ["Switch required"])
        #expect(!panel.switchConfirmationPresented && panel.switchPick == nil)
        #expect(recorder.switchRequests.isEmpty && recorder.segmentReads == 0)
    }

    private func session(launcher: String = "claude", agent: String = "claude", effort: String = "high") throws -> Session {
        let json = #"{"machine_id":"box","session_id":"main","launcher":"\#(launcher)","agent":"\#(agent)","model":"opus","effort":"\#(effort)","permission_mode":"acceptEdits"}"#
        return try JSON.decoder.decode(Session.self, from: Data(json.utf8))
    }
}
