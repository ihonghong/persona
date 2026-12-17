import PersonaModuleAPI
import PersonaWire
import SwiftUI

/// Pure selection and submission rules for the unified 3-state Direction membership sheet (#32533).
nonisolated enum DirectionMembershipLogic {
    /// The three mutually exclusive organization states for a non-direction chat.
    enum Mode: Hashable, Sendable {
        case standalone
        case filed
        case direction
    }

    /// Initial radio selection when opening the sheet for a non-direction chat.
    static func initialMode(currentFiledID: String?) -> Mode {
        guard let currentFiledID, !currentFiledID.isEmpty else { return .standalone }
        return .filed
    }

    /// Filters active direction choices by `query`, case/width/diacritic insensitively.
    static func filteredChoices(_ choices: [DirectionFilings.Choice], query: String) -> [DirectionFilings.Choice] {
        let trimmed = query.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty else { return choices }
        return choices.filter { $0.name.localizedStandardContains(trimmed) }
    }

    /// Resolves which direction choice is highlighted under `File under a direction`:
    /// explicit selection if still present, else current filed direction if present, else the first choice.
    static func effectiveSelectedDirectionID(
        selected: String?,
        currentFiledID: String?,
        choices: [DirectionFilings.Choice]
    ) -> String? {
        if let selected, choices.contains(where: { $0.id == selected }) { return selected }
        if let currentFiledID, choices.contains(where: { $0.id == currentFiledID }) { return currentFiledID }
        return choices.first?.id
    }

    /// Whether tapping Save / Make Direction performs an actual change.
    static func canSubmit(
        mode: Mode,
        currentFiledID: String?,
        selectedDirectionID: String?,
        canFile: Bool
    ) -> Bool {
        switch mode {
        case .standalone:
            return currentFiledID != nil && canFile
        case .filed:
            guard canFile, let selectedDirectionID, !selectedDirectionID.isEmpty else { return false }
            return selectedDirectionID != currentFiledID
        case .direction:
            return true
        }
    }
}

/// Restrained direction badge rendered inline on direction rows in orthogonal mode (`Pinned`, `Recent`, and `All Chats`).
struct DirectionRowIndicator: View {
    /// visionOS has no native Interface Layout settings page and shares the regular-width `.mac` placement scope,
    /// so it keeps showing orthogonal direction badges by default instead of gating them behind a hidden default.
    static var usesPlacementGate: Bool {
        #if os(visionOS)
        false
        #else
        true
        #endif
    }

    static func isVisible(
        isDirection: Bool,
        orthogonal: Bool,
        projection: UIPlacementProjection?,
        usesPlacementGate: Bool = usesPlacementGate
    ) -> Bool {
        guard isDirection, orthogonal else { return false }
        guard usesPlacementGate else { return true }
        return SidebarConversationPlacement.directionBadge.shows(in: projection)
    }

    static func isVisible(in model: AppModel, isDirection: Bool) -> Bool {
        isVisible(
            isDirection: isDirection,
            orthogonal: model.conversationPinsOrthogonal,
            projection: model.hub?.sidebarShellPlacements.sidebar
        )
    }

    /// Spoken role for orthogonal direction rows mixed into Pinned, Recent, and All Chats lists.
    /// Remains independent of the visual badge visibility so VoiceOver keeps structural identity when the badge is hidden.
    static func accessibilityRoleLabel(isDirection: Bool, orthogonal: Bool) -> String? {
        guard isDirection, orthogonal else { return nil }
        return String(localized: "Direction [Direction Membership]")
    }

    static func accessibilityRoleLabel(in model: AppModel, isDirection: Bool) -> String? {
        accessibilityRoleLabel(isDirection: isDirection, orthogonal: model.conversationPinsOrthogonal)
    }

    var tinted: Bool = false

    var body: some View {
        ThemedIcon(Theme.Icon.directions)
            .font(Theme.Font.label)
            .foregroundStyle(tinted ? Theme.accent : Color.secondary)
            .accessibilityHidden(true)
            .accessibilityIdentifier("sidebar-direction-indicator")
    }
}

/// Unified 3-state Direction membership sheet for orthogonal pins mode (#32533):
/// - Active direction: shows direction status, quick link to Direction details, and inline-confirmed End direction.
/// - Non-direction chat: presents three mutually exclusive states:
///   1. Standalone chat
///   2. File under a direction (searchable when 4+ active directions exist, with concise helper copy)
///   3. Standalone direction (with inline supervision confirmation copy).
struct DirectionMembershipSheet: View {
    @Environment(AppModel.self) private var model
    @Environment(\.dismiss) private var dismiss
    @Environment(\.accessibilityReduceMotion) private var reduceMotion
    let session: Session

    @State private var mode: DirectionMembershipLogic.Mode = .standalone
    @State private var selectedDirectionID: String?
    @State private var searchQuery = ""
    @State private var confirmingEnd = false
    @State private var initialized = false
    @State private var submitting = false

    private var isDirection: Bool {
        model.assistantLeaders.contains(session.sessionID)
    }

    private var sessionTitle: String {
        if let name = model.directionNames[session.sessionID], !name.isEmpty { return name }
        return session.title.isEmpty || session.title == "Claude Code"
            ? String(localized: "New Chat [Quick Actions ea4b29]") : session.title
    }

    var body: some View {
        let filings = DirectionFilings.shared
        let currentFiledID = filings.placed(session.key)
        let choices = filings.offers(session.key, in: model)
        let canFile = filings.shows(model) && !choices.isEmpty
        let effectiveSelectedID = DirectionMembershipLogic.effectiveSelectedDirectionID(
            selected: selectedDirectionID, currentFiledID: currentFiledID, choices: choices
        )
        let filteredChoices = DirectionMembershipLogic.filteredChoices(choices, query: searchQuery)
        let canSubmit = !submitting && DirectionMembershipLogic.canSubmit(
            mode: mode, currentFiledID: currentFiledID, selectedDirectionID: effectiveSelectedID, canFile: canFile
        )

        NavigationStack {
            ScrollView {
                VStack(alignment: .leading, spacing: Theme.Space.l) {
                    chatHeader
                    if isDirection {
                        activeDirectionContent()
                    } else {
                        nonDirectionContent(
                            choices: choices,
                            filteredChoices: filteredChoices,
                            canFile: canFile,
                            currentFiledID: currentFiledID,
                            effectiveSelectedID: effectiveSelectedID
                        )
                    }
                }
                .padding(.horizontal, Theme.Space.page)
                .padding(.vertical, Theme.Space.m)
            }
            .themedGroupedPage()
            .navigationTitle(String(localized: "Direction [Direction Membership]"))
            #if os(iOS) || os(visionOS)
            .navigationBarTitleDisplayMode(.inline)
            #endif
            .toolbar {
                SheetClose { dismiss() }
                if !isDirection {
                    ToolbarItem(placement: .confirmationAction) {
                        Button {
                            confirm(
                                choices: choices,
                                effectiveSelectedID: effectiveSelectedID,
                                currentFiledID: currentFiledID
                            )
                        } label: {
                            Text(mode == .direction
                                 ? String(localized: "Make Direction [Direction Membership]")
                                 : String(localized: "Save"))
                                .lineLimit(1)
                        }
                        .disabled(!canSubmit)
                        .accessibilityIdentifier("direction-membership-submit")
                    }
                }
            }
            .task(id: session.key) {
                guard !initialized else { return }
                initialized = true
                mode = DirectionMembershipLogic.initialMode(currentFiledID: currentFiledID)
                selectedDirectionID = currentFiledID ?? choices.first?.id
            }
        }
        .presentationDetents([.medium, .large])
        .presentationDragIndicator(.visible)
        .accessibilityIdentifier("direction-membership-sheet")
    }

    private var chatHeader: some View {
        HStack(spacing: Theme.Space.s) {
            ThemedIcon(isDirection ? Theme.Icon.directions : Theme.Icon.conversation)
                .font(Theme.Font.secondary)
                .foregroundStyle(isDirection ? Theme.accent : Color.secondary)
            Text(sessionTitle)
                .font(Theme.Font.bodyStrong)
                .foregroundStyle(Color.primary)
                .lineLimit(1)
        }
        .padding(.horizontal, Theme.Space.xs)
    }

    // MARK: - Active Direction State

    @ViewBuilder
    private func activeDirectionContent() -> some View {
        let treeNode = model.directionTree?.leader(session.sessionID)
        VStack(alignment: .leading, spacing: Theme.Space.s) {
            HStack(spacing: Theme.Space.s) {
                ThemedIcon(Theme.Icon.directions)
                    .font(Theme.Font.body)
                    .foregroundStyle(Theme.accent)
                Text("Active direction [Direction Membership]")
                    .font(Theme.Font.bodyStrong)
                    .foregroundStyle(Color.primary)
            }
            Text("Supervises its own tasks and filed sessions. Pinning or unpinning never affects this direction. [Direction Membership]")
                .font(Theme.Font.caption)
                .foregroundStyle(.secondary)
                .fixedSize(horizontal: false, vertical: true)
            if let treeNode, !treeNode.tasks.isEmpty || !treeNode.sessions.isEmpty {
                HStack(spacing: Theme.Space.m) {
                    if !treeNode.tasks.isEmpty {
                        Label("\(treeNode.tasks.count)", systemImage: Theme.Icon.list)
                            .font(Theme.Font.caption)
                            .foregroundStyle(.secondary)
                    }
                    if !treeNode.sessions.isEmpty {
                        Label("\(treeNode.sessions.count)", systemImage: Theme.Icon.conversation)
                            .font(Theme.Font.caption)
                            .foregroundStyle(.secondary)
                    }
                }
                .padding(.top, Theme.Space.xxs)
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .padding(Theme.Space.l)
        .background(Theme.groupedCard, in: RoundedRectangle(cornerRadius: Theme.Radius.card, style: .continuous))
        .overlay(
            RoundedRectangle(cornerRadius: Theme.Radius.card, style: .continuous)
                .stroke(Theme.accent.opacity(0.35), lineWidth: Theme.Size.hairline)
        )
        .accessibilityIdentifier("direction-membership-active-card")

        if confirmingEnd {
            VStack(alignment: .leading, spacing: Theme.Space.m) {
                Text("End Direction? [Conversation Pins]")
                    .font(Theme.Font.bodyStrong)
                    .foregroundStyle(Color.primary)
                Text(UnpinWords.message(
                    String(localized: "This chat stops being a direction. Open tasks will try to return to the main chat's supervision; nothing is closed or deleted, and its current pin state stays unchanged. [Direction Membership]"),
                    model: model
                ))
                .font(Theme.Font.caption)
                .foregroundStyle(.secondary)
                .fixedSize(horizontal: false, vertical: true)

                HStack(spacing: Theme.Space.s) {
                    Button(role: .cancel) {
                        cancel()
                    } label: {
                        Text("Cancel").lineLimit(1).frame(maxWidth: .infinity)
                    }
                    .themedButton()
                    .disabled(submitting)

                    Button(role: .destructive) {
                        confirm()
                    } label: {
                        Text("End Direction [Conversation Pins]").lineLimit(1).frame(maxWidth: .infinity)
                    }
                    .themedButton(prominent: true)
                    .disabled(submitting)
                    .accessibilityIdentifier("direction-membership-end-confirm")
                }
            }
            .padding(Theme.Space.l)
            .background(Theme.groupedCard, in: RoundedRectangle(cornerRadius: Theme.Radius.card, style: .continuous))
            .overlay(
                RoundedRectangle(cornerRadius: Theme.Radius.card, style: .continuous)
                    .stroke(Theme.danger.opacity(0.35), lineWidth: Theme.Size.hairline)
            )
            .accessibilityIdentifier("direction-membership-end-panel")
        } else {
            Button(role: .destructive) {
                expand()
            } label: {
                HStack(spacing: Theme.Space.s) {
                    ThemedIcon(Theme.Icon.end)
                        .font(Theme.Font.secondary)
                    Text("End Direction… [Conversation Pins]")
                        .font(Theme.Font.body)
                        .lineLimit(1)
                    Spacer(minLength: Theme.Space.xs)
                }
                .foregroundStyle(Theme.danger)
                .padding(.horizontal, Theme.Space.l)
                .padding(.vertical, Theme.Space.m)
                .scaledFrame(minHeight: Theme.Size.tapTarget)
                .background(Theme.groupedCard, in: RoundedRectangle(cornerRadius: Theme.Radius.card, style: .continuous))
                .contentShape(.rect)
            }
            .buttonStyle(.plain)
            .disabled(submitting)
            .accessibilityIdentifier("direction-membership-end-button")
        }
    }

    // MARK: - Non-Direction 3-State Selection

    @ViewBuilder
    private func nonDirectionContent(
        choices: [DirectionFilings.Choice],
        filteredChoices: [DirectionFilings.Choice],
        canFile: Bool,
        currentFiledID: String?,
        effectiveSelectedID: String?
    ) -> some View {
        VStack(spacing: Theme.Space.m) {
            // 1. Standalone chat
            optionCard(
                optionMode: .standalone,
                title: String(localized: "Standalone chat [Direction Membership]"),
                detail: String(localized: "Keep this chat on its own, neither a direction nor filed under one. [Direction Membership]"),
                id: "direction-mode-standalone"
            ) { EmptyView() }

            // 2. File under a direction
            optionCard(
                optionMode: .filed,
                title: String(localized: "File under a direction [Direction Membership]"),
                detail: String(localized: "Organizes this chat under an existing direction and prevents auto-archiving. [Direction Membership]"),
                id: "direction-mode-filed"
            ) {
                if mode == .filed {
                    Divider()
                    VStack(alignment: .leading, spacing: Theme.Space.s) {
                        if !canFile {
                            Text("No active directions [Direction Membership]")
                                .font(Theme.Font.caption)
                                .foregroundStyle(.secondary)
                                .padding(.vertical, Theme.Space.xs)
                        } else {
                            if choices.count >= 4 {
                                HStack(spacing: Theme.Space.s) {
                                    ThemedIcon(Theme.Icon.search)
                                        .font(Theme.Font.caption)
                                        .foregroundStyle(.secondary)
                                    TextField(String(localized: "Filter directions [Direction Membership]"), text: $searchQuery)
                                        .font(Theme.Font.secondary)
                                        .textFieldStyle(.plain)
                                        .accessibilityIdentifier("direction-membership-search")
                                    if !searchQuery.isEmpty {
                                        Button(role: .cancel) {
                                            searchQuery = ""
                                        } label: {
                                            ThemedIcon(Theme.Icon.clear)
                                                .font(Theme.Font.caption)
                                                .foregroundStyle(.secondary)
                                        }
                                        .buttonStyle(.plain)
                                        .accessibilityLabel(String(localized: "Clear"))
                                    }
                                }
                                .padding(.horizontal, Theme.Space.m)
                                .padding(.vertical, Theme.Space.s)
                                .background(Theme.Fill.well, in: RoundedRectangle(cornerRadius: Theme.Radius.control, style: .continuous))
                            }
                            if filteredChoices.isEmpty {
                                Text("No Results for “\(searchQuery)”")
                                    .font(Theme.Font.caption)
                                    .foregroundStyle(.secondary)
                                    .frame(maxWidth: .infinity, alignment: .center)
                                    .padding(.vertical, Theme.Space.s)
                            } else {
                                VStack(spacing: Theme.Space.xxs) {
                                    ForEach(filteredChoices) { choice in
                                        let chosen = effectiveSelectedID == choice.id
                                        Button {
                                            confirm(choice: choice, currentFiledID: currentFiledID)
                                        } label: {
                                            HStack(spacing: Theme.Space.s) {
                                                ThemedIcon(Theme.Icon.directions)
                                                    .font(Theme.Font.caption)
                                                    .foregroundStyle(chosen ? Theme.accent : Color.secondary)
                                                Text(choice.name)
                                                    .font(chosen ? Theme.Font.secondaryStrong : Theme.Font.secondary)
                                                    .foregroundStyle(Color.primary)
                                                    .lineLimit(1)
                                                Spacer(minLength: Theme.Space.xs)
                                                if chosen {
                                                    ThemedIcon(Theme.Icon.done)
                                                        .font(Theme.Font.captionStrong)
                                                        .foregroundStyle(Theme.accent)
                                                }
                                            }
                                            .padding(.horizontal, Theme.Space.m)
                                            .padding(.vertical, Theme.Space.s)
                                            .scaledFrame(minHeight: Theme.Size.tapTarget)
                                            .background(
                                                chosen ? Theme.accent.opacity(0.12) : Color.clear,
                                                in: RoundedRectangle(cornerRadius: Theme.Radius.control, style: .continuous)
                                            )
                                            .contentShape(.rect)
                                        }
                                        .buttonStyle(.plain)
                                        .disabled(submitting)
                                        .accessibilityAddTraits(chosen ? .isSelected : [])
                                        .accessibilityIdentifier("direction-choice-\(choice.id)")
                                    }
                                }
                            }
                        }
                    }
                    .padding(.top, Theme.Space.xs)
                }
            }

            // 3. Standalone direction
            optionCard(
                optionMode: .direction,
                title: String(localized: "Standalone direction [Direction Membership]"),
                detail: String(localized: "Promote this chat to supervise its own tasks and filed sessions. [Direction Membership]"),
                id: "direction-mode-direction"
            ) {
                if mode == .direction {
                    Divider()
                    Text("As a direction, this chat tracks its own tasks and defaults to pinned. You can unpin it anytime without ending the direction. [Direction Membership]")
                        .font(Theme.Font.caption)
                        .foregroundStyle(.secondary)
                        .fixedSize(horizontal: false, vertical: true)
                        .padding(.top, Theme.Space.xs)
                        .accessibilityIdentifier("direction-mode-confirm-detail")
                }
            }
        }
    }

    private func optionCard<Extra: View>(
        optionMode: DirectionMembershipLogic.Mode,
        title: String,
        detail: String,
        id: String,
        @ViewBuilder extra: () -> Extra
    ) -> some View {
        let selected = mode == optionMode
        return VStack(alignment: .leading, spacing: Theme.Space.s) {
            Button {
                expand(optionMode)
            } label: {
                HStack(alignment: .top, spacing: Theme.Space.m) {
                    ThemedIcon(selected ? Theme.Icon.successFilled : Theme.Icon.unchecked)
                        .font(Theme.Font.body)
                        .foregroundStyle(selected ? Theme.accent : Color.secondary)
                        .padding(.top, Theme.Space.xxs)
                    VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                        Text(title)
                            .font(Theme.Font.bodyStrong)
                            .foregroundStyle(Color.primary)
                            .lineLimit(2)
                            .multilineTextAlignment(.leading)
                        Text(detail)
                            .font(Theme.Font.caption)
                            .foregroundStyle(.secondary)
                            .fixedSize(horizontal: false, vertical: true)
                            .multilineTextAlignment(.leading)
                    }
                    Spacer(minLength: 0)
                }
                .contentShape(.rect)
            }
            .buttonStyle(.plain)
            .accessibilityAddTraits(selected ? .isSelected : [])
            .accessibilityIdentifier(id)

            extra()
        }
        .padding(Theme.Space.l)
        .background(
            selected ? Theme.accent.opacity(0.06) : Theme.groupedCard,
            in: RoundedRectangle(cornerRadius: Theme.Radius.card, style: .continuous)
        )
        .overlay(
            RoundedRectangle(cornerRadius: Theme.Radius.card, style: .continuous)
                .stroke(selected ? Theme.accent : Theme.cardStroke, lineWidth: selected ? Theme.Size.hairline * 2 : Theme.Size.hairline)
        )
    }

    private func expand() {
        withAnimation(reduceMotion ? nil : Theme.Motion.state) { confirmingEnd = true }
    }

    private func expand(_ optionMode: DirectionMembershipLogic.Mode) {
        withAnimation(reduceMotion ? nil : Theme.Motion.state) { mode = optionMode }
        Haptics.tap()
    }

    private func cancel() {
        withAnimation(reduceMotion ? nil : Theme.Motion.state) { confirmingEnd = false }
    }

    private func confirm() {
        submitting = true
        Task {
            await model.setDirectionLead(session.sessionID, false)
            submitting = false
            dismiss()
        }
    }

    private func confirm(choice: DirectionFilings.Choice, currentFiledID: String?) {
        selectedDirectionID = choice.id
        Haptics.tap()
        guard choice.id != currentFiledID else {
            dismiss()
            return
        }
        submitting = true
        DirectionFilings.shared.move(
            session.key, title: sessionTitle, state: session.state, to: choice, from: currentFiledID
        )
        submitting = false
        dismiss()
    }

    private func confirm(
        choices: [DirectionFilings.Choice],
        effectiveSelectedID: String?,
        currentFiledID: String?
    ) {
        submitting = true
        switch mode {
        case .standalone:
            DirectionFilings.shared.move(
                session.key, title: sessionTitle, state: session.state, to: nil, from: currentFiledID
            )
            submitting = false
            dismiss()
        case .filed:
            guard let targetID = effectiveSelectedID,
                  let choice = choices.first(where: { $0.id == targetID }) else {
                submitting = false
                return
            }
            DirectionFilings.shared.move(
                session.key, title: sessionTitle, state: session.state, to: choice, from: currentFiledID
            )
            submitting = false
            dismiss()
        case .direction:
            Task {
                await model.setDirectionLead(session.sessionID, true)
                submitting = false
                dismiss()
            }
        }
    }
}
