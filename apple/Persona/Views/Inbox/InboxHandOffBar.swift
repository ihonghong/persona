import SwiftUI

/// What Hand to AI can be asked in one tap: the chip's short title and the ask it sends after the item.
enum InboxAsk: CaseIterable {
    case summarize, background, handle

    var title: String {
        switch self {
        case .summarize: String(localized: "Summarize & Suggest Reply")
        case .background: String(localized: "Look Into It")
        case .handle: String(localized: "Handle It")
        }
    }

    var ask: String {
        switch self {
        case .summarize: String(localized: "Summarize it, tell me what to do, and suggest a reply")
        case .background: String(localized: "Look into the background, then tell me")
        case .handle: String(localized: "Handle it for me, but ask before replying")
        }
    }

    var symbol: String {
        switch self {
        case .summarize: Theme.Icon.ai
        case .background: Theme.Icon.search
        case .handle: Theme.Icon.handToAI
        }
    }
}

/// Hand to AI along the bottom of an opened item, iMessage's bar (docs/assistant/inbox.md "Item actions"): one row of
/// one-tap asks, then [target ▾] [Hand to AI…] [↑]. A chip or a send goes to the target at once, behind a toast with Undo
/// and View for `InboxHandOffModel.undoWindow`. On iPhone the target opens the destination drawer. The page's
/// content gets the bar's height as its bottom inset
/// (`safeAreaInset`), and the bar rides up with the keyboard.
struct InboxHandOffBar: View {
    @Environment(AppModel.self) private var model
    @Environment(\.pushInboxChat) private var pushChat
    let item: InboxItem
    /// The Draft Reply chip (AI Draft Reply's sheet); nil where the item can't be answered from here.
    var draft: (() -> Void)?
    var draftTitle = String(localized: "Draft Reply [Inbox Chip]")
    let showsHandOff: Bool
    @State private var handOff: InboxHandOffModel
    #if !os(iOS)
    @StoredValue(InboxHandOffModel.lastTargetKey) private var stored = InboxHandOffModel.Target.main.stored
    #endif
    @State private var text = ""
    /// The queued ask was typed: Undo puts it back in the field.
    @State private var typed: String?
    /// The send just went: "Sent to …" with View, for a moment.
    @State private var justSent = false
    #if !os(iOS)
    /// The target is the one this item's source went to last time (#2121): marked Last time until another is chosen.
    @State private var lastTime = false
    /// The Agent this source went to last time is gone: the main chat stands in, and the toast line says so once.
    @State private var lastGone = false
    #endif
    /// New Agent… (#5933): New Agent's page, prefilled with the item and the ask.
    @State private var newAgent: InboxHandOffModel.NewAgentPrefill?
    @FocusState private var focused: Bool
    #if os(iOS)
    @State private var pickingDestination = false

    private func expand() {
        focused = false
        pickingDestination = true
    }
    #endif

    init(item: InboxItem, draft: (() -> Void)?, draftTitle: String? = nil, showsHandOff: Bool) {
        self.item = item
        self.draft = draft
        if let draftTitle { self.draftTitle = draftTitle }
        self.showsHandOff = showsHandOff
        _handOff = State(initialValue: InboxHandOffModel.live(item, model: .shared))
    }

    #if !os(iOS)
    /// The Agents the menu offers, latest first: three in the menu, the rest under More…. Read unwatched
    /// (`sessionsNow`): the bar is always on screen and must not be drawn again by every push about any agent.
    private var agents: [Session] {
        InboxHandOffModel.agents(model.sessionsNow, limit: Self.listed) { model.machine($0)?.online == true }
    }
    static let inMenu = 3
    static let listed = 12

    #endif
    private var trimmed: String { text.trimmingCharacters(in: .whitespacesAndNewlines) }

    var body: some View {
        // A layout update can tuck away the entry while the person is writing or a hand-off is in progress.
        if showsHandOff || focused || !trimmed.isEmpty || handOff.sending || toast != nil || newAgent != nil {
            handOffControls
        } else if let draft {
            Button(action: draft) { Label(draftTitle, systemImage: Theme.Icon.draftReply) }
                .themedButton()
                .padding(Theme.Space.s)
        }
    }

    private var handOffControls: some View {
        VStack(spacing: Theme.Space.s) {
            if let toast {
                ToastCapsule(toast: toast)
                    .transition(.move(edge: .bottom).combined(with: .opacity))
                    .accessibilityElement(children: .contain)
                    .accessibilityIdentifier("handoff-toast")
            } else {
                chips.transition(.opacity)
            }
            #if !os(iOS)
            if lastGone {
                Label(String(localized: "The Agent this went to last time has ended, so it goes to Main Chat"), systemImage: Theme.Icon.info)
                    .font(Theme.Font.caption)
                    .foregroundStyle(Theme.cautionText)
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .accessibilityIdentifier("handoff-last-gone")
            }
            #endif
            bar
        }
        .padding(.horizontal, Theme.Space.page)
        .padding(.vertical, Theme.Space.s)
        .frame(maxWidth: Theme.Size.readable)
        .frame(maxWidth: .infinity)
        // What scrolls under it stays under it: the page's text never runs through the chips.
        .background(.bar, ignoresSafeAreaEdges: .bottom)
        .animation(Theme.Motion.standard, value: toastKey)
        #if !os(iOS)
        .onAppear(perform: preselect)
        #endif
        // However it went (the Undo window ran out, View, Retry): it says so, with View, and this source remembers it.
        .onChange(of: handOff.sending) { was, now in
            #if os(iOS)
            if was, !now, handOff.sent == nil, let typed, text.isEmpty { text = typed }
            #endif
            guard was, !now, let sent = handOff.sent else { return }
            Haptics.success()
            justSent = true
            #if os(iOS)
            handOff.route?.rememberSource(sent.target)
            typed = nil
            #else
            lastGone = false
            if let key = InboxHandOffMemory.key(item) { memory.remember(key, target: sent.target) }
            #endif
        }
        .task(id: justSent) {
            guard justSent else { return }
            try? await Task.sleep(for: InboxHandOffModel.undoWindow)
            justSent = false
        }
        #if os(iOS)
        .sheet(item: $newAgent) { p in
            NewChatView(initialPrompt: p.prompt, contextBlock: p.contextBlock, forwarded: [p.card], forwardedIcon: Theme.Icon.inbox,
                        nameHint: p.nameHint, onlyGroup: p.group, inboxMachine: handOff.route?.owns, onFirstMessage: { s, message in
                handOff.newAgentFirstMessage(message, for: s.key)
            }) { s in
                newAgent = nil
                started(s.key, prefill: p)
            }
        }
        #endif
    }

    // MARK: Chips

    private var chips: some View {
        SidewaysScroll {
            HStack(spacing: Theme.Space.s) {
                ForEach(InboxAsk.allCases, id: \.self) { a in
                    FilterChip(title: a.title, symbol: a.symbol, on: false) { queue(a.ask, typed: false) }
                        .accessibilityIdentifier("handoff-chip-\(a)")
                        #if os(iOS)
                        .disabled(!handOff.canSubmit)
                        #endif
                    if a == .summarize, let draft {
                        FilterChip(title: draftTitle, symbol: Theme.Icon.draftReply, on: false, action: draft)
                            .accessibilityIdentifier("handoff-chip-draft")
                    }
                }
            }
        }
        .disabled(handOff.sending)
    }

    // MARK: The bar

    private var bar: some View {
        HStack(spacing: Theme.Space.s) {
            #if os(iOS)
            Button(action: expand) { InboxTargetLabel(handOff: handOff, bar: true) }
                .modifier(InboxDestinationDrawer(handOff: handOff, bar: true, showing: $pickingDestination, newAgent: openNewAgent))
            #else
            targetMenu
            #endif
            TextField(String(localized: "Hand to AI…"), text: $text)
                .font(Theme.Font.body)
                .lineLimit(1)
                .focused($focused)
                .submitLabel(.send)
                .onSubmit(sendTyped)
                .accessibilityIdentifier("handoff-field")
            ComposerRoundButton(symbol: Theme.Icon.send, label: String(localized: "Send"), id: "handoff-send", action: sendTyped)
                #if os(iOS)
                .disabled(trimmed.isEmpty || !handOff.canSubmit)
                #else
                .disabled(trimmed.isEmpty || handOff.sending)
                #endif
                .opacity(trimmed.isEmpty ? 0.35 : 1)
        }
        .padding(.leading, Theme.Space.s)
        .padding(.trailing, Theme.Space.xxs)
        .padding(.vertical, Theme.Space.xxs)
        .modifier(ComposerSurface())
    }

    #if os(iOS)
    private func name(_ t: InboxHandOffModel.Target) -> String { handOff.name(t) }
    #else
    private var targetMenu: some View {
        Menu {
            Button { choose(.main) } label: { Label(String(localized: "Main Chat"), systemImage: Theme.Icon.persona) }
            Button { choose(.newChat) } label: { Label(String(localized: "New Chat [Inbox Hand-Off]"), systemImage: Theme.Icon.newConversation) }
            let all = agents
            if !all.isEmpty {
                Section(String(localized: "Agents")) { agentButtons(all) }
            }
        } label: {
            HStack(spacing: Theme.Space.xs) {
                ThemedIcon(symbol(handOff.target)).font(Theme.Font.label)
                Text(name(handOff.target)).lineLimit(1)
                if lastTime {
                    Chip(text: String(localized: "Last time [Inbox Hand-Off]"), look: .tint(Theme.accent), compact: true)
                        .fixedSize()
                        .accessibilityHidden(true)
                }
                ThemedIcon(Theme.Icon.choices).font(Theme.Font.label).foregroundStyle(.secondary)
            }
            .font(Theme.Font.secondaryStrong)
            .foregroundStyle(Theme.accent)
            .padding(.horizontal, Theme.Space.s)
            .padding(.vertical, Theme.Space.sm)
            .background(Theme.accent.opacity(0.12), in: .capsule)
            // Room for the Last time mark next to the name: at the usual width the name was squeezed to "…".
            .frame(maxWidth: lastTime ? Theme.Size.box200 : Theme.Size.box120, alignment: .leading)
            .fixedSize(horizontal: false, vertical: true)
        }
        .buttonStyle(.plain)
        .accessibilityLabel(String(localized: "Hand To"))
        .accessibilityValue(lastTime ? String(localized: "\(name(handOff.target)), last time") : name(handOff.target))
        .accessibilityIdentifier("handoff-target")
    }

    @ViewBuilder private func agentButtons(_ all: [Session]) -> some View {
        ForEach(all.prefix(Self.inMenu)) { agentButton($0) }
        if all.count > Self.inMenu {
            Menu {
                ForEach(all.dropFirst(Self.inMenu)) { agentButton($0) }
            } label: { Label(String(localized: "More…"), systemImage: Theme.Icon.more) }
        }
    }

    private func agentButton(_ s: Session) -> some View {
        Button { choose(.agent(s.key)) } label: {
            Label {
                Text(s.displayTitle)
                Text(model.machine(s.machineRef)?.title ?? s.machineID)
            } icon: { ThemedIcon(Theme.Icon.agents) }
        }
    }

    // MARK: Target

    /// The remembered target, if it is still there: an Agent no longer listed goes back to the main chat.
    private var remembered: InboxHandOffModel.Target {
        let t = InboxHandOffModel.Target(stored: stored)
        if case .agent(let key) = t, !agents.contains(where: { $0.key == key }) { return .main }
        return t
    }

    private var memory: InboxHandOffMemory { InboxHandOffMemory(group: model.hubGroup) }

    /// This source's last target when there is one (#2121), else the bar's last target.
    private func preselect() {
        if let r = memory.resolved(for: item, isListed: { InboxHandOffModel.takes($0, model: model) }) {
            handOff.target = r.target
            lastTime = r.lastTime
            lastGone = r.gone
        } else {
            handOff.target = remembered
        }
    }

    private func choose(_ t: InboxHandOffModel.Target) {
        handOff.target = t
        stored = t.stored
        lastTime = false
        lastGone = false
    }

    private func name(_ t: InboxHandOffModel.Target) -> String {
        switch t {
        case .main: String(localized: "Main Chat")
        case .newChat: String(localized: "New Chat [Inbox Hand-Off]")
        case .agent(let key): model.session(key)?.displayTitle ?? String(localized: "Agent")
        }
    }

    private func symbol(_ t: InboxHandOffModel.Target) -> String {
        switch t {
        case .main: Theme.Icon.persona
        case .newChat: Theme.Icon.newConversation
        case .agent: Theme.Icon.agents
        }
    }

    #endif
    // MARK: Sending

    private func sendTyped() {
        let ask = trimmed
        guard !ask.isEmpty, !handOff.sending else { return }
        #if os(iOS)
        guard handOff.canSubmit else { return }
        #endif
        text = ""
        focused = false
        queue(ask, typed: true)
    }

    private func queue(_ ask: String, typed: Bool) {
        self.typed = typed ? ask : nil
        justSent = false
        handOff.queue(ask: ask)
        Haptics.tap()
    }

    /// What the toast says: waiting for Undo, sending, sent, or why it failed.
    private var toast: Toast? {
        let to = name(handOff.target)
        if handOff.queued != nil {
            let words = handOff.markDone ? String(localized: "Handing to \(to)… · marking done") : String(localized: "Handing to \(to)…")
            return Toast(words, style: .info,
                         action: Toast.Action(title: String(localized: "View [Inbox Hand-Off]")) { view() },
                         secondary: Toast.Action(title: String(localized: "Undo")) { undo() })
        }
        if handOff.sending { return Toast(String(localized: "Handing to \(to)…"), style: .info) }
        if let error = handOff.error {
            return Toast(error, style: .error, action: handOff.lastAsk.map { ask in
                #if os(iOS)
                let original = handOff.target
                return Toast.Action(title: String(localized: "Retry")) {
                    Task {
                        guard handOff.target == original, handOff.lastAsk == ask else { return }
                        if typed == ask, trimmed == ask { text = "" }
                        _ = await handOff.send(ask: ask)
                    }
                }
                #else
                Toast.Action(title: String(localized: "Retry")) { Task { _ = await handOff.send(ask: ask) } }
                #endif
            })
        }
        if justSent, let sent = handOff.sent {
            let to = name(sent.target)
            let words = handOff.markDone ? String(localized: "Handed to \(to) · marked done") : String(localized: "Handed to \(to)")
            return Toast(words, style: .success,
                         action: Toast.Action(title: String(localized: "View [Inbox Hand-Off]")) { openSent() })
        }
        return nil
    }

    /// What the toast is showing, for its animation.
    private var toastKey: Int {
        if handOff.queued != nil { return 1 }
        if handOff.sending { return 2 }
        if handOff.error != nil { return 3 }
        return justSent ? 4 : 0
    }

    private func undo() {
        let back = handOff.undo()
        #if os(iOS)
        if let typed, back == typed, text.isEmpty { text = typed }
        #else
        if let typed, back == typed { text = typed }
        #endif
        typed = nil
    }

    /// View while it waits: sends now and opens where it went.
    private func view() {
        Task { if await handOff.sendQueued() { openSent() } }
    }

    private func openSent() {
        Self.open(sent: handOff.sent, item: item, model: model, push: pushChat, fallback: handOff.open)
    }

    /// View opens over the item wherever the Assistant stack offers its inbox route; other layouts keep the model's open.
    @MainActor static func open(sent: (target: InboxHandOffModel.Target, key: SessionKey)?, item: InboxItem, model: AppModel,
                                push: ((InboxChatRoute) -> Void)?, fallback: () -> Void) {
        if let push, let sent {
            push(InboxChatRoute(key: model.inHub(sent.key), manager: item.manager))
        } else {
            fallback()
        }
    }

    // MARK: New Agent… (#5933)

    /// New Agent's page with the item and what was typed (the first ask when nothing was): nothing is queued, so there is
    /// no Undo; Start there is the confirmation, and Cancel comes back here with the words still in the field.
    private func openNewAgent() {
        guard !handOff.sending, handOff.queued == nil else { return }
        focused = false
        let ask = trimmed.isEmpty ? InboxAsk.summarize.ask : trimmed
        Task { newAgent = await handOff.newAgent(ask: ask, group: model.hubGroup) }
    }

    /// The Agent New Agent's page started: the ask went with it, this source and the bar remember that Agent (not New
    /// Agent…), the item is filed when asked, and the Agent opens.
    private func started(_ key: SessionKey, prefill: InboxHandOffModel.NewAgentPrefill) {
        text = ""
        let target = InboxHandOffModel.Target.agent(key)
        #if os(iOS)
        handOff.choose(target, title: model.session(key)?.displayTitle, bar: true)
        handOff.route?.rememberSource(target)
        #else
        handOff.target = target
        stored = target.stored
        lastTime = false
        lastGone = false
        memory.rememberStarted(item, agent: key)
        #endif
        handOff.started(key, markDone: prefill.markDone)
        Haptics.success()
        openSent()
    }
}
