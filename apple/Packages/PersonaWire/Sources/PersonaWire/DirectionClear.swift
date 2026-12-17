import Foundation

/// The operation contract in assistantwire/direction_clear.go. Keep the body intact for retries and confirmation.
public nonisolated struct DirectionClearRequest: Encodable, Equatable, Sendable {
    public let machineID: String
    public let operationID: String
    public let expectedEpoch: Int
    public var confirmationToken: String?

    public init(machineID: String, operationID: String, expectedEpoch: Int) {
        self.machineID = machineID
        self.operationID = operationID
        self.expectedEpoch = expectedEpoch
    }

    enum CodingKeys: String, CodingKey {
        case machineID = "machine_id", operationID = "operation_id", expectedEpoch = "expected_epoch"
        case confirmationToken = "confirmation_token"
    }
}

public nonisolated struct DirectionClearReceipt: Decodable, Sendable {
    public enum Phase: String, Decodable, Sendable {
        case preparing, prepared, active, accepted, rejected, inDoubt = "in_doubt", unknown

        public init(from decoder: Decoder) throws {
            self = Self(rawValue: try decoder.singleValueContainer().decode(String.self)) ?? .unknown
        }
    }

    public let operationID: String
    public let epoch: Int
    public let phase: Phase
    public let history: String?
    public let clearFloorSeq: Int?
    public let clearFloorAt: Date?

    enum CodingKeys: String, CodingKey {
        case epoch, phase, history
        case operationID = "operation_id", clearFloorSeq = "clear_floor_seq", clearFloorAt = "clear_floor_at"
    }
}

public nonisolated struct DirectionClearRefusal: Decodable, Equatable, Sendable {
    public enum Code: String, Decodable, Sendable {
        case confirmationRequired = "segment_confirmation_required"
        case confirmationExpired = "segment_confirmation_expired"
        case turnChanged = "segment_turn_changed"
        case interactionPending = "segment_interaction_pending"
        case epochChanged = "segment_clear_epoch_changed"
        case unsupported = "segment_clear_unsupported"
        case ineligible = "segment_clear_ineligible"
        /// The new conversation's connection is not signed in on the conversation's computer; the hub's message names it.
        case notLoggedIn = "segment_clear_not_logged_in"
        case unknown

        public init(from decoder: Decoder) throws {
            self = Self(rawValue: try decoder.singleValueContainer().decode(String.self)) ?? .unknown
        }
    }

    public nonisolated struct Turn: Decodable, Equatable, Sendable {
        public let status: String
        public let turnID: String?
        public let expiresAt: Date?

        enum CodingKeys: String, CodingKey {
            case status, turnID = "turn_id", expiresAt = "expires_at"
        }
    }

    public let code: Code
    public let message: String
    public let state: Turn?
    public let confirmationToken: String?

    enum CodingKeys: String, CodingKey {
        case code, message, state, confirmationToken = "confirmation_token"
    }
}
