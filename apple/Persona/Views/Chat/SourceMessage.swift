import SwiftUI
import MarkdownUI

/// A relay or automated update in the existing single conversation. Only the first row of a source run names it;
/// no avatars, participant lists, or group-chat chrome. iOS and macOS use exactly the same provenance component.
struct SourceMessage: View, Equatable {
    var item: Item
    var source: MessageSource
    var showsSource = true
    /// A scheduled task's or a follow-up's prompt stays hidden: only its one-line notice shows (`ChatLines.hidesPrompt`).
    var hidesPrompt = false
    /// A visible background source on the main timeline starts as its heading, with its contents on demand.
    var compactLabel: String? = nil
    @State private var open = false
    @State private var loadedText: (key: String, text: String)?
    private var renderKey: String { RowMemo.renderKey(memoScope, item) }
    private var fullText: String? { loadedText?.key == renderKey ? loadedText?.text : nil }
    @State private var loadError: String?
    @Environment(\.loadFullText) private var loadFullText
    @Environment(\.rowMemoScope) private var memoScope
    @Environment(\.chatPin) private var pin

    nonisolated static func == (a: Self, b: Self) -> Bool {
        a.item == b.item && a.source == b.source && a.showsSource == b.showsSource && a.hidesPrompt == b.hidesPrompt &&
            a.compactLabel == b.compactLabel
    }

    private var pinKey: String { "source-" + item.id }
    private var omitsPrompt: Bool { hidesPrompt && compactLabel == nil }
    private var rawText: String {
        if omitsPrompt { return Injected.of(item)?.line ?? "" }
        guard let fullText else { return MessageSource.body(item) }
        var whole = item
        whole.text = fullText
        whole.fullSize = nil
        whole.injected = nil
        return MessageSource.body(whole)
    }
    private var text: String { ContextRef.parse(rawText).rest }
    private var folds: Bool {
        guard !omitsPrompt else { return false }
        return item.fullSize != nil || text.count > Theme.MessageSource.foldCharacters || text.split(separator: "\n").count > Theme.MessageSource.previewLines
    }

    var body: some View {
        content
            .frame(maxWidth: .infinity, alignment: .leading)
            .padding(.trailing, Theme.Space.xxl)
            .chatPinned(pinKey)
            .messageActionBar(id: item.id, text: text, isUser: false, date: item.ts, from: source.displayLabel, starItem: item)
            .accessibilityElement(children: .contain)
            .accessibilityIdentifier("message-source-" + item.id)
            .task(id: open ? renderKey : nil) {
                guard open, item.fullSize != nil, fullText == nil, let loadFullText else { return }
                do {
                    let loaded = try await loadFullText(item.id)
                    guard !Task.isCancelled, open else { return }
                    toggleInPlace(pin, pinKey, animation: Theme.Motion.state) { loadedText = (renderKey, loaded); loadError = nil }
                } catch {
                    guard !Task.isCancelled, open else { return }
                    loadError = error.shown
                }
            }
    }

    private var content: some View {
        Group {
            if let compactLabel {
                VStack(alignment: .leading, spacing: 0) {
                    // A closure, not `set: setOpen`: Xcode 26.0 crashes emitting that method reference's thunk (#34060).
                    DisclosureSection(isExpanded: Binding(get: { open }, set: { setOpen($0) })) {
                        VStack(alignment: .leading, spacing: Theme.Space.s) { details }
                            .padding(.bottom, Theme.Space.m)
                    } label: {
                        Text(verbatim: compactLabel)
                            .font(Theme.Font.captionStrong)
                            .foregroundStyle(.secondary)
                            .lineLimit(1)
                            .frame(minHeight: Theme.Size.tapTarget)
                    }
                    .inConversation()
                    .accessibilityIdentifier("message-source-toggle-" + item.id)
                }
                .padding(.horizontal, Theme.Space.m)
            } else {
                regularContent
            }
        }
        .background(Theme.Fill.well, in: .rect(cornerRadius: Theme.Radius.card, style: .continuous))
    }

    private var regularContent: some View {
        VStack(alignment: .leading, spacing: Theme.Space.s) {
            if showsSource {
                Text(verbatim: source.displayLabel)
                    .font(Theme.Font.captionStrong)
                    .foregroundStyle(source.isCollaborationRole ? Theme.accent : .secondary)
                    .lineLimit(1)
                    .truncationMode(.middle)
                    .accessibilityHint(source.origin ?? "")
                    .accessibilityIdentifier("message-source-label")
            }
            details
            if folds {
                DisclosureButton(kind: .full, open: open, identifier: "message-source-toggle-" + item.id) {
                    setOpen(!open)
                }
            }
        }
        .padding(Theme.Space.m)
    }

    @ViewBuilder private var details: some View {
        let refs = ContextRef.parse(rawText).refs
        if !refs.isEmpty { ContextGroup(refs: refs, key: pinKey, alignment: .leading) }
        if folds && !open {
            Text(text)
                .font(source.automated ? Theme.Font.secondary : Theme.Font.body)
                .foregroundStyle(.primary)
                .lineLimit(Theme.MessageSource.previewLines)
                .frame(maxWidth: .infinity, alignment: .leading)
                .accessibilityIdentifier("message-source-preview")
        } else if !omitsPrompt || !text.isEmpty {
            let words = text
            let key = RowMemo.key(memoScope, pinKey) + "\u{2}" + String(words.hashValue)
            let d = RowMemo.assistant(key) { _ in AssistantRowText(words) }
            Markdown(d.markdown)
                .markdownSoftBreakMode(.lineBreak)
                .markdownTheme(.persona)
                .readingContent()
                .frame(maxWidth: .infinity, alignment: .leading)
                .accessibilityIdentifier("message-source-body")
        }
        if open, item.fullSize != nil, fullText == nil {
            if let loadError {
                Text(loadError).font(Theme.Font.caption).foregroundStyle(Theme.danger)
            } else if loadFullText != nil {
                ProgressView().controlSize(.small)
            }
        }
    }

    private func setOpen(_ value: Bool) {
        toggleInPlace(pin, pinKey, animation: Theme.Motion.state, closing: !value) { open = value }
    }
}
