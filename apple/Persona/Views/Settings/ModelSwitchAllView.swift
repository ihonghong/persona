import PersonaWire
import SwiftUI

/// Native Switch all models and direction lead pin management page (`model-switch-all`, `model-pick-pin`),
/// reached from Settings › Model configuration when the selected Manager advertises `switch_all`.
struct ModelSwitchAllView: View {
    @Environment(AppModel.self) private var app
    @Environment(\.dismiss) private var dismiss
    var model: ModelSwitchAllModel
    @State private var conversationsExpanded = false
    @State private var skippedExpanded = false

    var body: some View {
        SettingsForm {
            introSection
            if model.loadingSources && model.sources == nil {
                Section {
                    HStack(spacing: Theme.Space.s) {
                        ProgressView().controlSize(.small)
                        Text("Loading model sources… [Switch All]")
                            .font(Theme.Font.secondary)
                            .foregroundStyle(.secondary)
                    }
                    .frame(maxWidth: .infinity, alignment: .center)
                    .padding(.vertical, Theme.Space.m)
                }
            }
            if model.sources != nil {
                modeAndSourcesSection
                if !model.isBalanced && model.selectedSource != nil {
                    singleSourceDetailSection
                }
                optionsSection
            }
            if let across = model.across {
                acrossAgentsSection(across)
            }
            if model.pins?.leads != nil {
                directionPinsSection
            }
            if let error = model.error {
                Section {
                    NoticeBanner(text: error, tone: .danger, lineLimit: nil)
                        .listRowInsets(EdgeInsets())
                        .listRowBackground(Color.clear)
                        .accessibilityIdentifier("switch-all-error")
                }
            }
            if let preview = model.preview {
                previewSection(preview)
            }
            actionsSection
        }
        .themedPage()
        .detailTitle(String(localized: "Switch all models [Switch All]"))
        .navigationBarTitleDisplayMode(.inline)
        .task {
            await model.loadAll()
        }
        .onDisappear {
            model.close()
        }
        .sheet(isPresented: pinDraftPresented) {
            if let draft = model.pinDraft {
                DirectionPinEditorSheet(model: model, draft: draft)
            }
        }
    }

    private var pinDraftPresented: Binding<Bool> {
        Binding(
            get: { model.pinDraft != nil },
            set: { shown in if !shown { model.cancelPinEdit() } }
        )
    }

    private var introSection: some View {
        Section {
            NoticeBanner(
                text: String(localized: "Changes the defaults only. Conversations keep the model they run unless you choose otherwise below. Preview first; you can undo for 10 minutes. [Switch All]"),
                tone: .neutral,
                lineLimit: nil
            )
            .listRowInsets(EdgeInsets())
            .listRowBackground(Color.clear)
            .accessibilityIdentifier("switch-all-intro")
        }
    }

    @ViewBuilder private var modeAndSourcesSection: some View {
        if model.balancedSupported {
            Section {
                Picker(String(localized: "Switch mode [Switch All]"), selection: Binding(
                    get: { model.mode },
                    set: { model.pickMode($0) }
                )) {
                    Text("Single source [Switch All]").tag(ModelSwitchAllModel.Mode.single)
                    Text("Balanced pool [Switch All]").tag(ModelSwitchAllModel.Mode.balanced)
                }
                .pickerStyle(.segmented)
                .accessibilityIdentifier("switch-all-mode")
                if model.isBalanced {
                    Text("Choose 2–3 sources (at least 2 Agent launchers or managed sources) to pace work across them by remaining quota. If no model profile is active, one is created and removed if you undo. [Switch All]")
                        .font(Theme.Font.caption)
                        .foregroundStyle(.secondary)
                        .accessibilityIdentifier("switch-all-balanced-intro")
                }
            }
        }
        ForEach(model.groupedSources) { group in
            Section(group.title) {
                ForEach(group.items) { item in
                    sourceRow(item)
                }
            }
        }
        if model.isBalanced && !model.canPreview {
            Section {
                NoticeBanner(
                    text: String(localized: "Choose 2–3 sources, including at least 2 launcher or managed sources. [Switch All]"),
                    tone: .neutral,
                    lineLimit: nil
                )
                .listRowInsets(EdgeInsets())
                .listRowBackground(Color.clear)
                .accessibilityIdentifier("switch-all-balanced-hint")
            }
        }
    }

    @ViewBuilder private func sourceRow(_ item: ModelSwitchAllModel.SourceDisplayRow) -> some View {
        if model.isBalanced {
            let picked = model.balancedPicks.first { $0.provider == item.source.provider }
            let checked = picked != nil
            let canSelect = !item.isDown && (checked || model.balancedPicks.count < 3)
            VStack(alignment: .leading, spacing: Theme.Space.xs) {
                Button {
                    Haptics.tap()
                    model.toggleBalancedSource(item.source.provider)
                } label: {
                    HStack(alignment: .center, spacing: Theme.Space.s) {
                        ThemedIcon(checked ? Theme.Icon.checkedBox : Theme.Icon.uncheckedBox)
                            .foregroundStyle(checked ? Theme.accent : .secondary)
                        VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                            Text(item.source.name)
                                .font(Theme.Font.body)
                                .foregroundStyle(canSelect ? .primary : .secondary)
                            if let status = item.status {
                                Text(status)
                                    .font(Theme.Font.caption)
                                    .foregroundStyle(item.source.health == .ok ? Color.secondary : Theme.cautionText)
                            }
                        }
                        Spacer(minLength: Theme.Space.s)
                    }
                    .contentShape(.rect)
                }
                .buttonStyle(.plain)
                .disabled(!canSelect)
                .accessibilityIdentifier("switch-all-balanced-source-\(item.source.provider)")

                if let picked, !item.modelOptions.isEmpty {
                    Picker(String(localized: "Model [Switch All]"), selection: Binding(
                        get: { picked.model },
                        set: { model.pickBalancedModel(provider: item.source.provider, model: $0) }
                    )) {
                        Text("Source's default model [Switch All]").tag("")
                        ForEach(item.modelOptions, id: \.id) { opt in
                            Text(opt.label).tag(opt.id)
                        }
                    }
                    .font(Theme.Font.secondary)
                    .accessibilityIdentifier("switch-all-balanced-model-\(item.source.provider)")
                }
            }
            .padding(.vertical, Theme.Space.xxs)
        } else {
            let selected = model.provider == item.source.provider
            Button {
                Haptics.tap()
                model.pickSource(item.source.provider)
            } label: {
                HStack(alignment: .center, spacing: Theme.Space.s) {
                    VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                        Text(item.source.name)
                            .font(Theme.Font.body)
                            .foregroundStyle(item.isDown ? .secondary : .primary)
                        if let status = item.status {
                            Text(status)
                                .font(Theme.Font.caption)
                                .foregroundStyle(item.source.health == .ok ? Color.secondary : Theme.cautionText)
                        }
                    }
                    Spacer(minLength: Theme.Space.s)
                    if selected {
                        ThemedIcon(Theme.Icon.done)
                            .foregroundStyle(Theme.accent)
                            .fontWeight(.semibold)
                    }
                }
                .contentShape(.rect)
            }
            .buttonStyle(.plain)
            .disabled(item.isDown)
            .padding(.vertical, Theme.Space.xxs)
            .accessibilityIdentifier("switch-all-source-\(item.source.provider)")
        }
    }

    private var singleSourceDetailSection: some View {
        Section {
            Picker(String(localized: "Model [Switch All]"), selection: Binding(
                get: { model.model },
                set: { model.pickModel($0) }
            )) {
                Text("Source's default model [Switch All]").tag("")
                ForEach(model.availableModelOptions, id: \.id) { opt in
                    Text(opt.label).tag(opt.id)
                }
            }
            .accessibilityIdentifier("switch-all-model")

            Picker(String(localized: "Thinking level [Switch All]"), selection: Binding(
                get: { model.effort },
                set: { model.pickEffort($0) }
            )) {
                Text("Keep each one's level [Switch All]").tag("")
                ForEach(model.availableEfforts, id: \.self) { level in
                    Text(ModelConfigurationModel.resolvedEffortDisplay(level) ?? level).tag(level)
                }
            }
            .accessibilityIdentifier("switch-all-effort")
        }
    }

    private func optionRow(
        _ title: String,
        subtitle: String? = nil,
        get: @escaping () -> Bool,
        set: @escaping (Bool) -> Void = { _ in },
        disabled: Bool = false,
        indented: Bool = false,
        id: String
    ) -> some View {
        Toggle(isOn: Binding(get: { get() }, set: { set($0) })) {
            VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                Text(title).font(Theme.Font.body)
                if let subtitle {
                    Text(subtitle)
                        .font(Theme.Font.caption)
                        .foregroundStyle(.secondary)
                }
            }
        }
        .disabled(disabled)
        .padding(.leading, indented ? Theme.Space.m : 0)
        .accessibilityIdentifier(id)
    }

    private var optionsSection: some View {
        Section(String(localized: "Options [Switch All]")) {
            if model.backgroundOptInSupported {
                optionRow(
                    String(localized: "Also switch background processing models [Switch All]"),
                    subtitle: String(localized: "Off by default: background processing calls run frequently, and switching them to a sign-in subscription launcher can trigger rate limits or risk controls. [Switch All]"),
                    get: { model.includeBackground },
                    set: { model.setIncludeBackground($0) },
                    id: "switch-all-includeBackground"
                )
            } else if model.needsLegacyBackgroundConfirmation {
                NoticeBanner(
                    text: String(localized: "This older version cannot keep background processing models unchanged. Applying will switch them too. [Switch All]"),
                    tone: .caution,
                    lineLimit: nil
                )
                .listRowInsets(EdgeInsets())
                .listRowBackground(Color.clear)
                .accessibilityIdentifier("switch-all-legacy-background-warning")

                optionRow(
                    String(localized: "I understand and want to switch background processing models too. [Switch All]"),
                    get: { model.legacyBackgroundConfirmed },
                    set: { model.confirmLegacyBackgroundSwitch($0) },
                    id: "switch-all-legacy-background-confirm"
                )
            }

            optionRow(
                String(localized: "Also switch uses that set their own model [Switch All]"),
                get: { model.includeOverrides },
                set: { model.setIncludeOverrides($0) },
                id: "switch-all-includeOverrides"
            )

            if model.isBalanced {
                optionRow(
                    String(localized: "Also switch the active profile's Agent presets [Switch All]"),
                    subtitle: String(localized: "Always included in Balanced pool mode. [Switch All]"),
                    get: { true },
                    disabled: true,
                    id: "switch-all-includeTiers"
                )
            } else {
                optionRow(
                    String(localized: "Also switch the active profile's Agent presets [Switch All]"),
                    get: { model.includeTiers },
                    set: { model.setIncludeTiers($0) },
                    id: "switch-all-includeTiers"
                )

                optionRow(
                    String(localized: "Also replace balanced pools [Switch All]"),
                    subtitle: String(localized: "Off by default; balanced presets stay as they are. On replaces them with the chosen model too (undo restores them). [Switch All]"),
                    get: { model.includeTiers && model.replaceBalancedTiers },
                    set: { model.setReplaceBalancedTiers($0) },
                    disabled: !model.includeTiers,
                    indented: true,
                    id: "switch-all-replaceBalancedTiers"
                )
            }

            optionRow(
                String(localized: "Make scheduled tasks with their own model follow the defaults [Switch All]"),
                get: { model.clearRoutines },
                set: { model.setClearRoutines($0) },
                id: "switch-all-clearRoutines"
            )

            optionRow(
                String(localized: "Make all current conversations follow the defaults [Switch All]"),
                subtitle: String(localized: "Off by default. Undo does not give conversations their old model back. [Switch All]"),
                get: { model.followDefaults },
                set: { model.setFollowDefaults($0) },
                id: "switch-all-followDefaults"
            )
        }
    }

    private func acrossAgentsSection(_ across: ModelSwitchAllModel.FollowAcrossAgents) -> some View {
        Section {
            Toggle(isOn: Binding(
                get: { across.on },
                set: { next in
                    Task {
                        let ok = await model.setAcross(next)
                        if ok {
                            Haptics.success()
                        } else if let err = model.acrossError {
                            Haptics.error()
                            app.toast = Toast(err, style: .error)
                        }
                    }
                }
            )) {
                VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                    Text("Follow the defaults to another kind of agent [Switch All]")
                        .font(Theme.Font.body)
                    Text("When the defaults move to another kind of agent (Claude Code to Codex, say), the main conversation and the supervisors that follow them are handed off on their next message. Off: they stay on their agent. [Switch All]")
                        .font(Theme.Font.caption)
                        .foregroundStyle(.secondary)
                }
            }
            .disabled(model.acrossBusy)
            .accessibilityIdentifier("switch-all-across")

            if across.on && !across.segments {
                NoticeBanner(
                    text: String(localized: "Needs conversation segments, which are off on this server. Until they are on, conversations stay on their agent. [Switch All]"),
                    tone: .caution,
                    lineLimit: nil
                )
                .listRowInsets(EdgeInsets())
                .listRowBackground(Color.clear)
                .accessibilityIdentifier("switch-all-across-needs-segments")
            }
        }
    }

    private var directionPinsSection: some View {
        Section {
            if model.directionLeadRows.isEmpty {
                Text("No direction leads yet. [Switch All]")
                    .font(Theme.Font.secondary)
                    .foregroundStyle(.secondary)
                    .accessibilityIdentifier("direction-pins-empty")
            } else {
                ForEach(model.directionLeadRows) { row in
                    VStack(alignment: .leading, spacing: Theme.Space.xs) {
                        Text(row.title)
                            .font(Theme.Font.body)
                            .accessibilityIdentifier("direction-pin-title-\(row.id)")
                        Text(row.statusText)
                            .font(Theme.Font.caption)
                            .foregroundStyle(.secondary)
                            .accessibilityIdentifier("direction-pin-status-\(row.id)")
                        StackingButtonRow(spacing: Theme.Space.s, packed: true) {
                            Button {
                                Haptics.tap()
                                model.startPinEdit(for: row.lead)
                            } label: {
                                Text(row.pin != nil
                                    ? String(localized: "Edit [Switch All]")
                                    : String(localized: "Pin [Switch All]"))
                                    .buttonLabelLine()
                            }
                            .buttonStyle(.borderless)
                            .font(Theme.Font.labelStrong)
                            .disabled(model.pinBusyID != nil || model.pinSources.isEmpty)
                            .accessibilityIdentifier("direction-pin-\(row.id)")

                            if row.pin != nil {
                                Button {
                                    Haptics.tap()
                                    Task {
                                        if let notice = await model.clearPin(for: row.lead) {
                                            Haptics.success()
                                            app.toast = Toast(notice, style: .success)
                                        } else if let err = model.pinError {
                                            Haptics.error()
                                            app.toast = Toast(err, style: .error)
                                        }
                                    }
                                } label: {
                                    Text("Follow the defaults [Switch All]").buttonLabelLine()
                                }
                                .buttonStyle(.borderless)
                                .font(Theme.Font.label)
                                .disabled(model.pinBusyID != nil)
                                .accessibilityIdentifier("direction-unpin-\(row.id)")
                            }
                        }
                    }
                    .padding(.vertical, Theme.Space.xxs)
                    .accessibilityIdentifier("direction-pin-row-\(row.id)")
                }
            }
        } header: {
            Text("Direction leads [Switch All]")
                .accessibilityIdentifier("direction-pins-section")
        } footer: {
            Text("A pinned direction keeps its model for the lead and the Agents it starts. Switch all models skips it. [Switch All]")
        }
    }

    @ViewBuilder private func previewSection(_ preview: ModelSwitchAllResult) -> some View {
        Section {
            if preview.willCreateProfile == true {
                let name = preview.activeProfileName ?? preview.activeProfileId?.rawValue ?? ""
                NoticeBanner(
                    text: String(localized: "Will create and activate the “\(name)” profile (removed if you undo). [Switch All]"),
                    tone: .neutral,
                    lineLimit: nil
                )
                .listRowInsets(EdgeInsets())
                .listRowBackground(Color.clear)
                .accessibilityIdentifier("switch-all-will-create-profile")
            }
            if model.showsReplaceBalancedPreview {
                NoticeBanner(
                    text: String(localized: "Replacing balanced pools: any balanced-pool presets in the active profile will be replaced with the single model (undo restores them within 10 minutes). [Switch All]"),
                    tone: .caution,
                    lineLimit: nil
                )
                .listRowInsets(EdgeInsets())
                .listRowBackground(Color.clear)
                .accessibilityIdentifier("switch-all-replace-balanced-notice")
            }
            if model.previewChangeRows.isEmpty {
                Text("Nothing to change: everything already uses this model. [Switch All]")
                    .font(Theme.Font.secondary)
                    .foregroundStyle(.secondary)
                    .accessibilityIdentifier("switch-all-nothing")
            } else {
                ForEach(model.previewChangeRows) { row in
                    VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                        HStack(spacing: Theme.Space.xs) {
                            Text(row.name).font(Theme.Font.body)
                            if row.balanced {
                                Chip(text: String(localized: "Balanced pool [Switch All]"), look: .tint(Theme.accent), compact: true)
                                    .accessibilityIdentifier("switch-all-balanced-badge-\(row.targetID)")
                            }
                        }
                        Text(row.detail)
                            .font(Theme.Font.caption)
                            .foregroundStyle(.secondary)
                    }
                    .padding(.vertical, Theme.Space.xxs)
                    .accessibilityIdentifier("switch-all-change-\(row.targetID)")
                }
            }
            if !model.previewConversationRows.isEmpty {
                DisclosureSection(isExpanded: $conversationsExpanded) {
                    VStack(alignment: .leading, spacing: Theme.Space.s) {
                        ForEach(model.previewConversationRows) { row in
                            VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                                HStack(spacing: Theme.Space.xs) {
                                    Text(row.title).font(Theme.Font.body)
                                    if let role = row.role {
                                        Chip(text: role, look: .neutral, compact: true)
                                    }
                                }
                                Text(row.detail)
                                    .font(Theme.Font.caption)
                                    .foregroundStyle(.secondary)
                                if let badge = row.badge {
                                    Chip(
                                        text: badge,
                                        look: row.badgeIsHandoff ? .tint(Theme.caution, text: Theme.cautionText) : .neutral,
                                        compact: true
                                    )
                                }
                            }
                            .padding(.vertical, Theme.Space.xxs)
                            .accessibilityIdentifier("switch-all-conversation-\(row.sessionID)")
                        }
                    }
                } label: {
                    Text("Conversations that will follow the defaults (\(model.previewConversationRows.count)) [Switch All]")
                        .font(Theme.Font.secondaryStrong)
                        .accessibilityIdentifier("switch-all-conversations-toggle")
                }
            }
        } header: {
            Text(model.previewChangeRows.isEmpty
                ? String(localized: "Preview [Switch All]")
                : String(localized: "\(model.previewChangeRows.count) to change [Switch All]"))
                .accessibilityIdentifier("switch-all-preview-list")
        }

        if !model.previewBackgroundSkips.isEmpty {
            Section {
                ForEach(model.previewBackgroundSkips) { skip in
                    VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                        HStack(alignment: .center, spacing: Theme.Space.s) {
                            Text(skip.name).font(Theme.Font.body)
                            Spacer(minLength: Theme.Space.s)
                            Chip(
                                text: String(localized: "Kept by default [Switch All]"),
                                look: .neutral,
                                compact: true
                            )
                        }
                        if !skip.reason.isEmpty {
                            Text(skip.reason)
                                .font(Theme.Font.caption)
                                .foregroundStyle(.secondary)
                        }
                    }
                    .padding(.vertical, Theme.Space.xxs)
                    .accessibilityIdentifier("switch-all-background-skip-\(skip.targetID)")
                }
            } header: {
                Text("Background processing kept unchanged (\(model.previewBackgroundSkips.count)) [Switch All]")
                    .accessibilityIdentifier("switch-all-background-skipped")
            }
        }

        if !model.previewPinnedSkips.isEmpty {
            Section {
                ForEach(model.previewPinnedSkips) { skip in
                    HStack(alignment: .center, spacing: Theme.Space.s) {
                        VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                            Text(skip.name).font(Theme.Font.body)
                            if !skip.reason.isEmpty {
                                Text(skip.reason).font(Theme.Font.caption).foregroundStyle(.secondary)
                            }
                        }
                        Spacer(minLength: Theme.Space.s)
                        Chip(
                            text: skip.code == .pinnedDirection
                                ? String(localized: "Pinned direction [Switch All]")
                                : String(localized: "Pinned conversation [Switch All]"),
                            look: .tint(Theme.accent),
                            compact: true
                        )
                    }
                    .accessibilityIdentifier("switch-all-pinned-skip-\(skip.targetID)")
                }
            } header: {
                Text("Pinned, skipped (\(model.previewPinnedSkips.count)) [Switch All]")
                    .accessibilityIdentifier("switch-all-pinned-skipped")
            }
        }

        if !model.previewOtherSkips.isEmpty {
            Section {
                DisclosureSection(isExpanded: $skippedExpanded) {
                    VStack(alignment: .leading, spacing: Theme.Space.s) {
                        ForEach(model.previewOtherSkips) { skip in
                            VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                                Text(skip.name).font(Theme.Font.labelStrong)
                                Text(skip.reason).font(Theme.Font.caption).foregroundStyle(.secondary)
                            }
                        }
                    }
                } label: {
                    Text("\(model.previewOtherSkips.count) left as they are [Switch All]")
                        .font(Theme.Font.secondary)
                        .foregroundStyle(.secondary)
                        .accessibilityIdentifier("switch-all-skipped")
                }
            }
        }
    }

    private var actionsSection: some View {
        Section {
            StackingButtonRow(spacing: Theme.Space.s) {
                Button {
                    Haptics.tap()
                    conversationsExpanded = false
                    skippedExpanded = false
                    Task { _ = await model.runPreview() }
                } label: {
                    if model.busy == .preview {
                        ProgressView().controlSize(.small)
                    } else {
                        Text("Preview [Switch All]").buttonLabelLine()
                    }
                }
                .themedButton(prominent: false)
                .disabled(!model.canPreview || model.busy != nil)
                .accessibilityIdentifier("switch-all-preview")

                Button {
                    Haptics.tap()
                    Task {
                        if await model.runApply() {
                            Haptics.success()
                            dismiss()
                        } else {
                            Haptics.error()
                        }
                    }
                } label: {
                    if model.busy == .apply {
                        ProgressView().controlSize(.small)
                    } else {
                        let count = model.preview?.changes.count ?? 0
                        Text(count > 0
                            ? String(localized: "Apply (\(count)) [Switch All]")
                            : String(localized: "Apply [Switch All]"))
                            .buttonLabelLine()
                    }
                }
                .themedButton(prominent: true)
                .disabled(!model.canApply)
                .accessibilityIdentifier("switch-all-apply")
            }
            .listRowBackground(Color.clear)
            .listRowInsets(EdgeInsets())
        } header: {
            if let willSkip = model.willSkipText {
                Text(willSkip)
                    .textCase(nil)
                    .accessibilityIdentifier("switch-all-will-skip")
            }
        }
    }
}

/// Focused sheet to pin or edit a direction lead's model (launcher sources only).
private struct DirectionPinEditorSheet: View {
    @Environment(AppModel.self) private var app
    var model: ModelSwitchAllModel
    var draft: ModelSwitchAllModel.PinDraft

    private var selectedSource: ModelSwitchSource? {
        model.pinSources.first { $0.provider == draft.provider }
    }

    var body: some View {
        NavigationStack {
            SettingsForm {
                Section {
                    Picker(String(localized: "Pin to source [Switch All]"), selection: Binding(
                        get: { model.pinDraft?.provider ?? draft.provider },
                        set: { next in
                            guard var updated = model.pinDraft else { return }
                            updated.provider = next
                            updated.model = ""
                            model.pinDraft = updated
                        }
                    )) {
                        ForEach(model.pinSources, id: \.provider) { src in
                            Text(src.name).tag(src.provider)
                        }
                    }
                    .accessibilityIdentifier("direction-pin-source")

                    Picker(String(localized: "Model [Switch All]"), selection: Binding(
                        get: { model.pinDraft?.model ?? draft.model },
                        set: { next in
                            guard var updated = model.pinDraft else { return }
                            updated.model = next
                            model.pinDraft = updated
                        }
                    )) {
                        Text("Source's default model [Switch All]").tag("")
                        ForEach(selectedSource?.models ?? [], id: \.id) { m in
                            Text(ModelSwitchAllLogic.modelOptionLabel(m)).tag(m.id.rawValue)
                        }
                        if !draft.model.isEmpty,
                           !(selectedSource?.models.contains { $0.id.rawValue == draft.model } ?? false) {
                            Text(ModelSwitchAllLogic.friendlyModelName(draft.model) ?? draft.model).tag(draft.model)
                        }
                    }
                    .disabled(selectedSource == nil)
                    .accessibilityIdentifier("direction-pin-model")
                } footer: {
                    Text("Only Agent launchers can be pinned to a direction. [Switch All]")
                }

                if let err = model.pinError {
                    Section {
                        NoticeBanner(text: err, tone: .danger, lineLimit: nil)
                            .listRowInsets(EdgeInsets())
                            .listRowBackground(Color.clear)
                    }
                }
            }
            .themedPage()
            .navigationTitle(draft.name)
            #if os(iOS) || os(visionOS)
            .navigationBarTitleDisplayMode(.inline)
            #endif
            .toolbar {
                SheetClose(disabled: model.pinBusyID != nil) { model.cancelPinEdit() }
                ToolbarItem(placement: .topBarTrailing) {
                    Button {
                        Haptics.tap()
                        Task {
                            if let notice = await model.savePin() {
                                Haptics.success()
                                app.toast = Toast(notice, style: .success)
                            } else {
                                Haptics.error()
                            }
                        }
                    } label: {
                        if model.pinBusyID != nil {
                            ProgressView().controlSize(.small)
                        } else {
                            Text("Save [Switch All]").lineLimit(1)
                        }
                    }
                    .disabled(draft.provider.isEmpty || model.pinBusyID != nil)
                    .accessibilityIdentifier("direction-pin-save")
                }
            }
        }
        .presentationDetents([.medium, .large])
        .presentationDragIndicator(.visible)
        .accessibilityIdentifier("direction-pin-editor")
    }
}
