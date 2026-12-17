import Foundation
import Observation
import PersonaWire

/// Client-side interaction state for the server's turn-scoped clear operation.
@MainActor @Observable
final class DirectionClearAction {
    static let feature = "assistant_direction_clear"

    nonisolated struct Confirmation: Equatable, Sendable {
        let turnID: String
        let expiresAt: Date
        fileprivate let token: String
    }

    private(set) var offered = false
    private(set) var working = false
    private(set) var canRetry = false
    private(set) var requestVersion = 0
    private(set) var confirmation: Confirmation?
    private(set) var refusal: DirectionClearRefusal?
    private(set) var failed = false
    private(set) var expiredLocally = false
    @ObservationIgnored private var attempt: DirectionClearRequest?
    private var queued = false
    var isBusy: Bool { queued || working }
    @ObservationIgnored private var capabilityRead = 0

    func refresh(key: SessionKey, api: APIClient?, features: Set<String>, isLeader: Bool) async {
        capabilityRead += 1
        let read = capabilityRead
        guard isLeader, features.contains(Self.feature), let api else {
            offered = false
            return
        }
        let segments = try? await api.conversationSwitchState(machine: key.machineID, conversation: key.sessionID)
        guard !Task.isCancelled, read == capabilityRead else { return }
        offered = segments?.directionClear == true && (segments?.epoch ?? 0) > 0
    }

    func start() {
        guard offered, !working, !queued, confirmation == nil, attempt == nil else { return }
        enqueue()
    }

    func retry() {
        guard canRetry, !working, !queued, attempt != nil else { return }
        enqueue()
    }

    func cancelConfirmation() {
        guard confirmation != nil else { return }
        confirmation = nil
        attempt = nil
    }

    func confirm(_ shown: Confirmation, now: Date = .now) {
        guard confirmation == shown, !working, !queued else { return }
        confirmation = nil
        let expired = shown.expiresAt <= now
        if expired { attempt = nil } else { attempt?.confirmationToken = shown.token }
        enqueue()
        expiredLocally = expired
    }

    func expire(_ shown: Confirmation, now: Date = .now) {
        guard shown == confirmation, shown.expiresAt <= now else { return }
        confirm(shown, now: now)
    }

    private func enqueue() {
        queued = true
        failed = false
        canRetry = false
        refusal = nil
        expiredLocally = false
        requestVersion += 1
    }

    func run(key: SessionKey, api: APIClient, features: Set<String>, isLeader: Bool,
             now: () -> Date = { .now }, sleep: () async throws -> Void = { try await Task.sleep(for: .seconds(1)) },
             accepted: (DirectionClearReceipt) async -> Void, refreshConversation: () async -> Void) async {
        guard queued, !working else { return }
        queued = false
        working = true
        defer { working = false }
        do {
            if expiredLocally {
                await refresh(key: key, api: api, features: features, isLeader: isLeader)
                await refreshConversation()
                return
            }
            if attempt == nil {
                guard isLeader, features.contains(Self.feature) else { return }
                let segments = try await api.conversationSwitchState(machine: key.machineID, conversation: key.sessionID)
                try Task.checkCancellation()
                offered = segments.directionClear == true && segments.epoch > 0
                guard offered else { failed = true; return }
                attempt = DirectionClearRequest(machineID: key.machineID, operationID: UUID().uuidString, expectedEpoch: segments.epoch)
            }
            guard let body = attempt else { return }
            for poll in 0..<15 {
                if poll > 0 { try await sleep() }
                try Task.checkCancellation()
                switch try await api.clearDirection(key, request: body) {
                case .receipt(let receipt):
                    guard receipt.operationID == body.operationID else { throw ClearResponseError.invalid }
                    switch receipt.phase {
                    case .accepted:
                        guard let history = receipt.history, !history.isEmpty,
                              let floor = receipt.clearFloorSeq, floor >= 0, receipt.clearFloorAt != nil else { throw ClearResponseError.invalid }
                        attempt = nil
                        await accepted(receipt)
                        return
                    case .preparing, .prepared, .active, .inDoubt: continue
                    case .rejected:
                        attempt = nil
                        failed = true
                        return
                    case .unknown: throw ClearResponseError.invalid
                    }
                case .refused(let answer):
                    if answer.code == .confirmationRequired, body.confirmationToken == nil,
                       let turnID = answer.state?.turnID, !turnID.isEmpty, let expires = answer.state?.expiresAt,
                       expires > now(), let token = answer.confirmationToken, !token.isEmpty, !Task.isCancelled {
                        confirmation = Confirmation(turnID: turnID, expiresAt: expires, token: token)
                        return
                    }
                    attempt = nil
                    refusal = answer
                    switch answer.code {
                    case .confirmationExpired, .turnChanged, .epochChanged, .interactionPending, .confirmationRequired:
                        await refresh(key: key, api: api, features: features, isLeader: isLeader)
                        await refreshConversation()
                    case .ineligible, .unsupported: offered = false
                    // Signing in (or picking a signed-in connection) and clearing again fixes it: keep Clear offered.
                    case .notLoggedIn, .unknown: break
                    }
                    return
                }
            }
            canRetry = true
        } catch {
            canRetry = attempt != nil
            failed = !Task.isCancelled
        }
    }

    func dismissNotice() {
        refusal = nil
        failed = false
        expiredLocally = false
    }

    nonisolated private enum ClearResponseError: Error { case invalid }
}
