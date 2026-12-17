package persona.feature.chat

import androidx.annotation.StringRes
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.RowScope
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.runtime.Composable
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.SideEffect
import androidx.compose.runtime.key
import androidx.compose.runtime.staticCompositionLocalOf
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalResources
import androidx.compose.ui.res.stringResource
import persona.core.contracts.ImageLimits
import persona.core.contracts.SessionKey
import persona.core.contracts.api.ExtensionQuickPrompt
import persona.core.contracts.api.ChatComposerService
import persona.core.contracts.generated.UIPlacementEntryVariantID
import persona.core.contracts.generated.UIPlacementVisibility
import persona.core.designsystem.ComposerModelPillSlot
import persona.core.designsystem.ModelPillWidth
import persona.core.designsystem.JAction
import persona.core.designsystem.JIconButton
import persona.core.designsystem.Tokens
import persona.core.designsystem.icons.PersonaIcons
import persona.core.designsystem.icons.dismissKeyboard
import persona.core.moduleapi.ConversationMenuSlots
import persona.core.moduleapi.asMenuActions

internal enum class ComposerToolsMenu { All, AttachLocal }

internal enum class ComposerReference(@StringRes val label: Int) {
    All(R.string.chat_mention),
    File(R.string.chat_layout_reference_file),
    Session(R.string.chat_layout_reference_session),
    Other(R.string.chat_layout_other_references),
}

internal fun ComposerMentions.forReference(reference: ComposerReference): ComposerMentions = when (reference) {
    ComposerReference.All -> this
    ComposerReference.File -> copy(sessions = emptyList(), directions = emptyList(), roles = null, tasks = null, skills = null)
    ComposerReference.Session -> copy(files = emptyList(), folders = null, directions = emptyList(), roles = null, tasks = null, skills = null)
    ComposerReference.Other -> copy(files = emptyList(), folders = null, sessions = emptyList())
}

enum class ComposerModelVariant(val id: UIPlacementEntryVariantID) {
    Full(UIPlacementEntryVariantID("full")),
    Compact(UIPlacementEntryVariantID("compact"));

    fun width(native: ModelPillWidth) = when (this) {
        Full -> if (native == ModelPillWidth.Compact) ModelPillWidth.AgentComposer else native
        Compact -> ModelPillWidth.Compact
    }
}

internal data class ComposerModelAccess(val show: Boolean, val openRequested: Boolean, val onOpenHandled: () -> Unit)
internal val LocalComposerModelAccess = staticCompositionLocalOf<ComposerModelAccess?> { null }

internal fun ChatActionPlacement.referenceShortcut(hasMentions: Boolean, otherReferences: Boolean): ComposerReference? {
    if (!hasMentions) return null
    val file = choice(ComposerTool.ReferenceFile) == UIPlacementVisibility.More
    val session = choice(ComposerTool.ReferenceSession) == UIPlacementVisibility.More
    return when {
        file && session -> ComposerReference.All
        otherReferences -> ComposerReference.Other
        file -> ComposerReference.File
        session -> ComposerReference.Session
        else -> null
    }
}

internal fun ChatActionPlacement.hasOverflow(
    hasMentions: Boolean, otherReferences: Boolean, dictation: Boolean, expand: Boolean, model: Boolean,
): Boolean = otherReferences || ComposerTool.entries.any { tool ->
    choice(tool) == UIPlacementVisibility.More && when (tool) {
        ComposerTool.Attachments -> false
        ComposerTool.LocalAttachment -> true
        ComposerTool.ReferenceFile, ComposerTool.ReferenceSession -> hasMentions
        ComposerTool.Expand -> expand
        ComposerTool.Model -> model
        ComposerTool.Dictation -> dictation
    }
}

internal class ComposerToolLayout(
    val placement: ChatActionPlacement,
    val pinned: List<ComposerTool>,
    val useToolRow: Boolean,
    val otherReferences: Boolean,
    val referenceShortcut: ComposerReference?,
    val showOverflow: Boolean,
    val micVisible: Boolean,
    val showModel: Boolean,
    val keepModelInToolbar: Boolean,
) {
    val showNativePlus get() = !useToolRow && ComposerTool.Attachments in pinned
    val expandInField get() = !useToolRow && ComposerTool.Expand in pinned
    val micInTrailingSlot get() = micVisible && (!useToolRow || ComposerTool.Dictation !in pinned)
}

@Composable
internal fun composerToolLayout(
    session: SessionKey, enabled: Boolean, compactShell: Boolean, mentions: ComposerMentions?,
    dictation: DictationControl?, expand: Boolean, canAttach: Boolean, hasModel: Boolean, showModel: Boolean, hasCommands: Boolean,
): ComposerToolLayout {
    val placement = currentConversationShell().composer
    val modelChoice = placement.choice(ComposerTool.Model)
    val otherReferences = mentions?.let { it.roles != null || it.tasks != null || it.skills != null || it.directions.isNotEmpty() } == true
    val nativeTools = ComposerTool.entries.filter { tool ->
        placement.choice(tool) == UIPlacementVisibility.Pinned && when (tool) {
            ComposerTool.Attachments -> !compactShell || enabled
            ComposerTool.LocalAttachment -> enabled && canAttach
            ComposerTool.ReferenceFile, ComposerTool.ReferenceSession -> enabled && mentions != null
            ComposerTool.Expand -> expand
            ComposerTool.Model -> hasModel && showModel
            ComposerTool.Dictation -> dictation != null
        }
    }
    val pinnedTools = placement.order(nativeTools) { it.id }
    val toolRow = pinnedTools != nativeTools || pinnedTools.any { it.defaultVisibility == UIPlacementVisibility.More }
    val overflow = ComposerTool.Attachments !in pinnedTools && (!compactShell || enabled) && (
        placement.hasOverflow(mentions != null, otherReferences, dictation != null, expand, hasModel) || hasCommands ||
            ConversationMenuSlots.composerActions(session).isNotEmpty()
        )
    return ComposerToolLayout(
        placement, pinnedTools, toolRow, otherReferences, placement.referenceShortcut(mentions != null, otherReferences), overflow,
        dictation != null && (ComposerTool.Dictation in pinnedTools || dictation.active),
        showModel = modelChoice == UIPlacementVisibility.Pinned,
        keepModelInToolbar = hasModel && ((!toolRow && showModel) || modelChoice == UIPlacementVisibility.More),
    )
}

@Composable
internal fun PlacedComposerModel(
    composerDp: Float, compactShell: Boolean, show: Boolean, openRequested: Boolean,
    variant: ComposerModelVariant?, content: @Composable (ModelPillWidth) -> Unit, onOpenHandled: () -> Unit,
) {
    CompositionLocalProvider(LocalComposerModelAccess provides ComposerModelAccess(show, openRequested, onOpenHandled)) {
        if (show) ComposerModelPillSlot(composerDp, compactShell) { content(variant?.width(it) ?: it) }
        else content(ModelPillWidth.Compact)
    }
}

@Composable
internal fun RowScope.ComposerLeadingTools(
    tools: ComposerToolLayout, enabled: Boolean, sending: Boolean, compactShell: Boolean,
    focused: Boolean, expanded: Boolean, mentionLabel: String?, onAdd: () -> Unit, onHideKeyboard: () -> Unit,
    onReference: (ComposerReference) -> Unit, leading: (@Composable RowScope.() -> Unit)?,
) {
    if (tools.showNativePlus) {
        JIconButton(PersonaIcons.add, stringResource(R.string.chat_composer_add), onAdd, enabled = !sending && enabled)
    } else if (tools.showOverflow) {
        JIconButton(PersonaIcons.more, stringResource(R.string.chat_layout_more_tools), onAdd, enabled = !sending && enabled)
    }
    if (compactShell && focused) {
        JIconButton(PersonaIcons.dismissKeyboard, stringResource(R.string.chat_composer_hide_keyboard), onHideKeyboard, raised = false)
    }
    if (expanded) {
        val reference = tools.referenceShortcut
        // Keep the direct picker shortcut on layouts that used it while the + sheet is disabled by sending.
        if (reference != null && (!compactShell || sending)) {
            val label = if (reference == ComposerReference.All) requireNotNull(mentionLabel) else stringResource(reference.label)
            JIconButton(PersonaIcons.mention, label, { onReference(reference) }, enabled = enabled)
        }
        leading?.invoke(this)
    }
}

@Composable
internal fun PlacedComposerToolbar(
    tools: List<ComposerTool>, enabled: Boolean, sending: Boolean, dictation: DictationControl?,
    onAdd: () -> Unit, onLocalAttachment: () -> Unit, onReference: (ComposerReference) -> Unit,
    onExpand: () -> Unit, model: @Composable () -> Unit,
) {
    FlowRow(Modifier.fillMaxWidth(), horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs)) {
        for (tool in tools) key(tool) {
            val label = stringResource(tool.label)
            when (tool) {
                ComposerTool.Attachments -> JIconButton(PersonaIcons.add, label, onAdd, enabled = enabled && !sending)
                ComposerTool.LocalAttachment -> JIconButton(PersonaIcons.attachment, label, onLocalAttachment, enabled = enabled && !sending)
                ComposerTool.ReferenceFile -> JIconButton(PersonaIcons.folder, label, { onReference(ComposerReference.File) }, enabled = enabled)
                ComposerTool.ReferenceSession -> JIconButton(PersonaIcons.conversation, label, { onReference(ComposerReference.Session) }, enabled = enabled)
                ComposerTool.Expand -> JIconButton(PersonaIcons.expandMessage, label, onExpand, enabled = enabled)
                ComposerTool.Model -> model()
                ComposerTool.Dictation -> dictation?.let { DictationMic(it, label, enabled = !sending) }
            }
        }
    }
}

@Composable
internal fun placedComposerMenuActions(
    layout: ChatActionPlacement, attachments: List<JAction>, mentionLabel: String?, otherReferences: Boolean,
    model: Boolean, dictation: DictationControl?, expand: Boolean, onReference: (ComposerReference) -> Unit,
    onModel: () -> Unit, onExpand: () -> Unit,
): List<JAction> {
    val tools = layout.order(ComposerTool.entries.filter { layout.choice(it) == UIPlacementVisibility.More }) { it.id }
    // The pre-existing picker combines files, sessions and, where available, roles and tasks.
    val combineReferences = ComposerTool.ReferenceFile in tools && ComposerTool.ReferenceSession in tools &&
        !layout.orders(ComposerTool.ReferenceFile.id) && !layout.orders(ComposerTool.ReferenceSession.id)
    return buildList {
        for (tool in tools) {
            when (tool) {
                ComposerTool.Attachments -> Unit // The native + / More button opens this menu.
                ComposerTool.LocalAttachment -> addAll(attachments)
                ComposerTool.ReferenceFile -> if (mentionLabel != null) {
                    if (combineReferences) add(JAction(mentionLabel) { onReference(ComposerReference.All) })
                    else add(JAction(stringResource(tool.label)) { onReference(ComposerReference.File) })
                }
                ComposerTool.ReferenceSession -> if (mentionLabel != null && !combineReferences) {
                    add(JAction(stringResource(tool.label)) { onReference(ComposerReference.Session) })
                }
                ComposerTool.Model -> if (model) add(JAction(stringResource(tool.label), onClick = onModel))
                ComposerTool.Dictation -> if (dictation != null && !dictation.active) {
                    add(JAction(stringResource(tool.label), onClick = dictation::tap))
                }
                ComposerTool.Expand -> if (expand) add(JAction(stringResource(tool.label), onClick = onExpand))
            }
        }
        if (otherReferences && !combineReferences) {
            add(JAction(stringResource(ComposerReference.Other.label)) { onReference(ComposerReference.Other) })
        }
    }
}

@Composable
internal fun composerAttachmentActions(
    state: ChatComposerState, service: ChatComposerService?, limits: ImageLimits,
    onPhotos: (Int) -> Unit, onCamera: () -> Unit, onFiles: () -> Unit,
): List<JAction> {
    // The same local pickers and media room checks are used from the toolbar and from More.
    val room = composerMediaPickerRoom(state.attachments, limits, canSpill = service != null)
    val photoRoom = composerCanAddPhoto(state.attachments, limits, canSpill = service != null)
    return listOf(
        JAction(stringResource(R.string.chat_composer_photos), enabled = service != null && room > 0) { onPhotos(room) },
        JAction(stringResource(R.string.chat_composer_take_photo), enabled = service != null && photoRoom, onClick = onCamera),
        JAction(stringResource(R.string.chat_composer_files), enabled = service != null, onClick = onFiles),
    )
}

@Composable
internal fun ChatComposerToolMenu(
    open: ComposerToolsMenu, tools: ComposerToolLayout, session: SessionKey, state: ChatComposerState, service: ChatComposerService?,
    working: Boolean, canClear: Boolean, useMainCommands: Boolean, limits: ImageLimits, mentionLabel: String?,
    model: Boolean, dictation: DictationControl?, expand: Boolean, extensionPrompts: List<ExtensionQuickPrompt>,
    onCommand: (String) -> Unit, onPhotos: (Int) -> Unit, onCamera: () -> Unit, onFiles: () -> Unit,
    onReference: (ComposerReference) -> Unit, onModel: () -> Unit, onExpand: () -> Unit, onClear: () -> Unit, onDismiss: () -> Unit,
) {
    val placement = tools.placement
    val attachments = if (open == ComposerToolsMenu.AttachLocal || placement.choice(ComposerTool.LocalAttachment) == UIPlacementVisibility.More) {
        composerAttachmentActions(state, service, limits, onPhotos, onCamera, onFiles)
    } else emptyList()
    val actions = if (open == ComposerToolsMenu.AttachLocal) attachments else composerMenuActions(
        session, state, working, canClear, useMainCommands, extensionPrompts, onCommand, onClear,
        tools = placedComposerMenuActions(placement, attachments, mentionLabel, tools.otherReferences, model,
            dictation, expand, onReference, onModel, onExpand),
    )
    val title = if (open == ComposerToolsMenu.AttachLocal) R.string.chat_layout_attach_local else R.string.chat_composer_menu_title
    if (actions.isNotEmpty()) ChatActionsSheet(actions, onDismiss, title = stringResource(title))
    else SideEffect(onDismiss)
}

@Composable
private fun composerMenuActions(
    session: SessionKey,
    state: ChatComposerState,
    working: Boolean,
    canClear: Boolean,
    useMainCommands: Boolean,
    extensionPrompts: List<persona.core.contracts.api.ExtensionQuickPrompt>,
    onCommand: (String) -> Unit,
    onClear: () -> Unit,
    tools: List<JAction>,
): List<JAction> {
    // The modules' composer actions (#13847), asked only while the menu is open.
    val moduleActions = ConversationMenuSlots.composerActions(session)
    val resources = LocalResources.current
    return buildList {
        addAll(tools)
        // An Agent's quick messages go out at once and /clear asks first. The main sheet offers neither /clear nor its
        // quick messages: the command stays in the "/" list and the title menu (#18013).
        extensionPrompts.forEach { prompt -> add(JAction(prompt.title) { state.fillQuickPrompt(prompt) }) }
        if (!useMainCommands) {
            SlashCommand.all(resources).forEach { command -> add(JAction(command.title) { onCommand(command.text) }) }
            if (canClear && !working) add(JAction(SlashCommand.clearCommand(resources).title, destructive = true, onClick = onClear))
        }
        addAll(moduleActions.asMenuActions {})
    }
}
