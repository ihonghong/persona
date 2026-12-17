import Foundation

extension ChatStore {
    /// A restored sent outbox entry already has an acceptance receipt. Its creation time is a conservative bound.
    func restoreSendFeedbackIfNeeded(now: Date = .now) {
        guard sendFeedback == nil, let message = pending.last(where: { $0.state == .sent }),
              let at = message.createdAt, now.timeIntervalSince(at) < ChatSendFeedback.acceptanceWindow else { return }
        beginSendFeedback(message, now: at)
        settleSendFeedback(message.id, state: .sent, now: at)
    }

    func beginSendFeedback(_ message: PendingMessage, now: Date = .now) {
        guard sendFeedback?.id != message.id || sendFeedback?.phase != .sending else { return }
        sendFeedback = ChatSendFeedback(id: message.id, startedAt: now, afterSequence: items.last?.seq ?? 0)
    }

    /// Apply a trusted hub `message_send_state` receipt before the HTTP send response returns.
    func receiveSendReceipt(_ id: UUID, state: SendReceipt.State, now: Date = .now) {
        guard var feedback = sendFeedback, feedback.id == id else { return }
        feedback.receive(id, state: state, at: now)
        if feedback != sendFeedback { sendFeedback = feedback }
    }

    /// Update even after the pending bubble was replaced by its transcript echo.
    func settleSendFeedback(_ id: UUID, state: PendingMessage.State, now: Date = .now) {
        guard var feedback = sendFeedback, feedback.id == id else { return }
        if state == .sent { feedback.accept(id, at: now) }
        else if state == .failed || state == .waiting { feedback.finish(id) }
        if feedback != sendFeedback { sendFeedback = feedback }
    }

    /// Settles local pending bubbles and send feedback for Persona-sent messages removed from a native runtime queue
    /// before ever reaching the transcript (`withdrawn_queued_ids`, #32509). Does not restore into the composer or hide
    /// real transcript items. Returns whether any pending bubble was removed.
    @discardableResult func settleWithdrawnQueued(_ ids: [String]) -> Bool {
        let wanted = Set(ids.map { $0.trimmingCharacters(in: .whitespacesAndNewlines).lowercased() }.filter { !$0.isEmpty })
        guard !wanted.isEmpty else { return false }
        let before = pending.count
        pending.removeAll { wanted.contains($0.id.uuidString.lowercased()) }
        if var feedback = sendFeedback, feedback.phase != .finished,
           wanted.contains(feedback.id.uuidString.lowercased()) {
            feedback.finish(feedback.id)
            if feedback != sendFeedback { sendFeedback = feedback }
        }
        return pending.count != before
    }

    /// Only fresh session changes terminate a local attempt; an old idle/failure snapshot is not its result.
    func updateSendFeedback(_ session: Session, previous: Session?) {
        if var feedback = sendFeedback, feedback.phase != .finished,
           let withdrawn = session.withdrawnQueuedIDs,
           withdrawn.contains(where: { $0.trimmingCharacters(in: .whitespacesAndNewlines).caseInsensitiveCompare(feedback.id.uuidString) == .orderedSame }) {
            feedback.finish(feedback.id)
            sendFeedback = feedback
            return
        }
        // Runtime snapshots do not decide whether an in-flight request was accepted.
        guard var feedback = sendFeedback, feedback.phase == .processing else { return }
        let terminal = (session.status == .blocked || session.status == .offline) && session.status != previous?.status
        let failed = session.failureReason != nil &&
            (session.failureReason != previous?.failureReason || session.stateSince != previous?.stateSince)
        let ended = feedback.echoedSequence != nil && previous?.status.isActive == true && !session.status.isActive
        if terminal || failed || ended {
            feedback.finish(feedback.id)
            sendFeedback = feedback
        }
    }

    #if DEBUG
    func traceSendFeedback(_ phase: ChatSendFeedback.Phase) {
        guard let feedback = sendFeedback else { return }
        let source = feedback.acceptance.map { String(describing: $0) } ?? "local"
        let drawSeconds = Date.now.timeIntervalSince(feedback.startedAt)
        if phase == .processing, let receiptSeconds = feedback.processingLatency {
            print(String(format: "SEND_FEEDBACK_DRAW phase=%@ seconds=%.3f source=%@ accepted=%.3f",
                         String(describing: phase), drawSeconds, source, receiptSeconds))
        } else {
            print(String(format: "SEND_FEEDBACK_DRAW phase=%@ seconds=%.3f source=%@",
                         String(describing: phase), drawSeconds, source))
        }
    }
    #endif
}
