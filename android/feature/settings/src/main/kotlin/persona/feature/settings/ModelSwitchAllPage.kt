package persona.feature.settings

import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.lazy.LazyListScope
import androidx.compose.runtime.Composable
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.pluralStringResource
import androidx.compose.ui.res.stringResource
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.launch
import androidx.compose.foundation.layout.Column
import androidx.compose.ui.Alignment
import persona.core.contracts.generated.ModelConversationPick
import persona.core.contracts.generated.ModelConversationRole
import persona.core.contracts.generated.ModelDirectionLead
import persona.core.contracts.generated.ModelPickSource
import persona.core.contracts.generated.ModelSwitchBinding
import persona.core.contracts.generated.ModelSwitchSkipCode
import persona.core.contracts.generated.ModelSwitchSourceGroup
import persona.core.contracts.generated.ModelSwitchSourceHealth
import persona.core.contracts.generated.ModelSwitchTargetKind
import persona.core.designsystem.*
import persona.core.domain.models.ModelVariantGroups

/**
 * The entry on Model configuration: one row under the defaults, and after a switch what it did with Undo. A failed
 * Undo is said here, where Undo is (#30107 review).
 */
internal fun LazyListScope.switchAllEntry(state: ModelSwitchAllState, onOpen: () -> Unit, onUndo: () -> Unit) {
    item("switch-all") {
        JGroupItem(GroupPosition.Single, Modifier.padding(top = Tokens.Space.s)) {
            // How many a switch leaves alone, under the hint.
            val pinned = pinnedText(state.pinnedDirections, state.pinnedConversations,
                R.plurals.settings_switch_all_pinned_directions, R.plurals.settings_switch_all_pinned_conversations)
            JRow(stringResource(R.string.settings_switch_all_open), Modifier.testTag("switch-all-open"),
                subtitle = listOfNotNull(stringResource(R.string.settings_switch_all_hint), pinned).joinToString("\n"),
                subtitleLines = 3, onClick = onOpen)
        }
    }
    val applied = state.applied
    when {
        applied != null -> item("switch-all-done") {
            JNotice(pluralStringResource(R.plurals.settings_switch_all_done, applied.changes.size, applied.changes.size),
                Modifier.padding(top = Tokens.Space.s).testTag("switch-all-done"), status = Status.Idle,
                actionLabel = applied.undoReceipt?.let { stringResource(R.string.settings_switch_all_undo) },
                onAction = applied.undoReceipt?.let { { onUndo() } }, inlineAction = true)
        }
        state.undone -> item("switch-all-undone") {
            JNotice(stringResource(R.string.settings_switch_all_undone), Modifier.padding(top = Tokens.Space.s), status = Status.Idle)
        }
    }
    state.undoError?.let { error ->
        item("switch-all-undo-error") {
            JNotice(error.text(), Modifier.padding(top = Tokens.Space.xs).testTag("switch-all-undo-error"), status = Status.Error)
        }
    }
}

/** The switch itself: choose, preview, apply. Nothing is written before a preview. */
@Composable
internal fun ModelSwitchAllPage(model: ModelSwitchAllModel, onBack: () -> Unit) {
    val state by model.state.collectAsState()
    val scope = rememberCoroutineScope()
    val feedback = LocalAppFeedback.current
    val res = androidx.compose.ui.platform.LocalContext.current.resources
    DisposableEffect(model) {
        onDispose { model.close() }
    }
    LaunchedEffect(model) {
        model.loadSources()
        model.loadPins()
        model.loadAcross()
    }
    val sourceName = { provider: String -> state.sources?.firstOrNull { it.provider == provider }?.name ?: provider.removePrefix("launcher.") }
    val choice = state.choice
    val sourceDefault = stringResource(R.string.settings_switch_all_source_default)
    val keepEffort = stringResource(R.string.settings_switch_all_keep_effort)
    JListPage(title = stringResource(R.string.settings_switch_all_title), onBack = onBack) {
        item("intro") { JNotice(stringResource(R.string.settings_switch_all_intro), Modifier.padding(top = Tokens.Space.s)) }
        val sources = state.sources
        if (sources == null && state.error == null) item("loading") { JLoading() }
        if (sources != null) {
            if (state.balancedSupported) {
                item("mode") {
                    JSegmented(
                        options = listOf(
                            JSegment(stringResource(R.string.settings_switch_all_mode_single)),
                            JSegment(stringResource(R.string.settings_switch_all_mode_balanced)),
                        ),
                        selected = if (state.isBalanced) 1 else 0,
                        onSelect = { idx -> model.pickMode(if (idx == 1) ModelSwitchAllMode.Balanced else ModelSwitchAllMode.Single) },
                        modifier = Modifier.padding(top = Tokens.Space.s).testTag("switch-all-mode"),
                    )
                }
            }
            if (state.isBalanced) {
                item("balanced-intro") {
                    JNotice(stringResource(R.string.settings_switch_all_balanced_intro),
                        Modifier.padding(top = Tokens.Space.s).testTag("switch-all-balanced-intro"))
                }
            }
            listOf(ModelSwitchSourceGroup.Launcher, ModelSwitchSourceGroup.Managed, ModelSwitchSourceGroup.API).forEach { group ->
                val list = sources.filter { it.group == group }
                if (list.isEmpty()) return@forEach
                item("group-${group.raw}") { JSectionHeader(stringResource(groupTitle(group))) }
                list.forEachIndexed { index, source ->
                    item("source-${source.provider}") {
                        val down = source.health == ModelSwitchSourceHealth.Down
                        val note = sourceStatus(source)
                        if (state.isBalanced) {
                            val picked = choice.balancedSources.firstOrNull { it.provider == source.provider }
                            val checked = picked != null
                            val canSelect = !down && (checked || choice.balancedSources.size < 3)
                            JGroupItem(GroupPosition.of(index, list.size)) {
                                JRow(source.name, Modifier.testTag("switch-all-balanced-source-${source.provider}"), subtitle = note,
                                    enabled = canSelect, chevron = false,
                                    trailing = { JCheckbox(checked, null, enabled = canSelect) },
                                    onClick = { model.toggleBalancedSource(source.provider) })
                            }
                        } else {
                            JGroupItem(GroupPosition.of(index, list.size)) {
                                JRow(source.name, Modifier.testTag("switch-all-source-${source.provider}"), subtitle = note,
                                    enabled = !down, chevron = false,
                                    trailing = { JRadio(source.provider == choice.provider, null, enabled = !down) },
                                    onClick = { model.pickSource(source.provider) })
                            }
                        }
                    }
                    if (state.isBalanced) {
                        val picked = choice.balancedSources.firstOrNull { it.provider == source.provider }
                        if (picked != null && source.models.isNotEmpty()) {
                            val models = listOf("" to sourceDefault) + source.models.map { it.id.raw to (it.name ?: it.id.raw) }
                            item("balanced-model-header-${source.provider}") {
                                JSectionHeader("${source.name} · ${stringResource(R.string.settings_switch_all_model)}")
                            }
                            models.forEachIndexed { mIdx, (id, name) ->
                                item("balanced-model-${source.provider}-$id") {
                                    JGroupItem(GroupPosition.of(mIdx, models.size)) {
                                        JRow(name, Modifier.testTag("switch-all-balanced-model-${source.provider}-$id"), chevron = false,
                                            trailing = { JRadio(id == picked.model, null) },
                                            onClick = { model.pickBalancedModel(source.provider, id) })
                                    }
                                }
                            }
                        }
                    }
                }
            }
            if (state.isBalanced && !state.canPreview) {
                item("balanced-hint") {
                    JNotice(stringResource(R.string.settings_switch_all_balanced_min_hint),
                        Modifier.padding(top = Tokens.Space.s).testTag("switch-all-balanced-hint"))
                }
            }
            if (!state.isBalanced) state.source?.let { _ ->
                item("model-header") { JSectionHeader(stringResource(R.string.settings_switch_all_model)) }
                val folded = state.foldedModels
                val totalModels = 1 + folded.size
                item("model-") {
                    JGroupItem(GroupPosition.of(0, totalModels)) {
                        JRow(sourceDefault, chevron = false,
                            trailing = { JRadio(choice.model.isEmpty(), null) }, onClick = { model.pickModel("") })
                    }
                }
                folded.forEachIndexed { index, entry ->
                    val keyId = entry.baseId ?: entry.id
                    val checked = entry.matchesModel(choice.model)
                    item("model-$keyId") {
                        JGroupItem(GroupPosition.of(index + 1, totalModels)) {
                            JRow(entry.name, chevron = false,
                                trailing = { JRadio(checked, null) }, onClick = { if (!checked) model.pickModel(entry.baseId ?: entry.id) })
                        }
                    }
                }
                val selectedEffort = state.selectedEffort
                val foldedEffort = state.selectedFoldedModel?.variants?.isNotEmpty() == true
                val efforts = if (foldedEffort) {
                    state.efforts.map { it to it }
                } else {
                    listOf("" to keepEffort) + state.efforts.map { it to it }
                }
                item("effort-header") { JSectionHeader(stringResource(R.string.settings_switch_all_effort)) }
                efforts.forEachIndexed { index, (id, name) ->
                    item("effort-$id") {
                        JGroupItem(GroupPosition.of(index, efforts.size)) {
                            JRow(name, chevron = false,
                                trailing = { JRadio(id == selectedEffort, null) }, onClick = { model.pickEffort(id) })
                        }
                    }
                }
            }
        }
        switchAllOptions(state, model)
        state.across?.let { across ->
            item("across") {
                JGroupItem(GroupPosition.Single, Modifier.padding(top = Tokens.Space.s)) {
                    JSwitchRow(stringResource(R.string.settings_switch_all_across_title), across.on,
                        { on -> scope.launch { model.setAcross(on)?.let { feedback?.notice(it.resolve(res)) } } },
                        Modifier.testTag("switch-all-across"), enabled = !state.acrossBusy, titleLines = 2,
                        subtitle = stringResource(R.string.settings_switch_all_across_hint), subtitleLines = Int.MAX_VALUE)
                }
            }
            if (across.on && !across.segments) item("across-needs-segments") {
                JNotice(stringResource(R.string.settings_switch_all_across_needs_segments),
                    Modifier.padding(top = Tokens.Space.xs).testTag("switch-all-across-needs-segments"), status = Status.NeedsYou)
            }
        }
        state.pins?.leads?.let { leads -> directionPins(leads, state, model, sourceName, sourceDefault, scope) { text -> feedback?.notice(text.resolve(res)) } }
        state.error?.let { error ->
            item("error") {
                JNotice(error.text(), Modifier.padding(top = Tokens.Space.m).testTag("switch-all-error"), status = Status.NeedsYou)
            }
        }
        state.preview?.let { preview ->
            item("preview-header") {
                JSectionHeader(if (preview.changes.isEmpty()) stringResource(R.string.settings_switch_all_nothing)
                    else pluralStringResource(R.plurals.settings_switch_all_changes, preview.changes.size, preview.changes.size))
            }
            if (preview.willCreateProfile == true) {
                item("will-create-profile") {
                    JNotice(
                        stringResource(R.string.settings_switch_all_will_create_profile, preview.activeProfileName ?: preview.activeProfileId?.raw.orEmpty()),
                        Modifier.padding(bottom = Tokens.Space.s).testTag("switch-all-will-create-profile"),
                    )
                }
            }
            if (state.showsReplaceBalancedPreview) {
                item("replace-balanced-notice") {
                    JNotice(
                        stringResource(R.string.settings_switch_all_replace_balanced_preview),
                        Modifier.padding(bottom = Tokens.Space.s).testTag("switch-all-replace-balanced-notice"),
                        status = Status.NeedsYou,
                    )
                }
            }
            preview.changes.forEachIndexed { index, change ->
                item("change-${change.kind.raw}-${change.id}") {
                    val afterBinding = change.afterCandidates?.takeIf { it.isNotEmpty() }?.map { bindingText(it) }?.joinToString(" + ")
                        ?: bindingText(change.after)
                    val afterText = if (change.kind == ModelSwitchTargetKind.Routine) {
                        stringResource(R.string.settings_switch_all_routine_follows, afterBinding)
                    } else {
                        afterBinding
                    }
                    JGroupItem(GroupPosition.of(index, preview.changes.size)) {
                        JRow(change.name, Modifier.testTag("switch-all-change-${change.id}"),
                            subtitle = "${bindingText(change.before)} → $afterText", subtitleLines = 4, chevron = false,
                            titleAccessory = if (change.balanced == true) {
                                { JTag(stringResource(R.string.settings_switch_all_balanced_pool_badge), Modifier.testTag("switch-all-balanced-badge-${change.id}")) }
                            } else null)
                    }
                }
            }
            if (preview.conversations.isNotEmpty()) {
                // Folded: the count first, each conversation on a tap (its role, model, when it was set, its next turn).
                item("conversations") {
                    val title = pluralStringResource(R.plurals.settings_switch_all_conversations, preview.conversations.size, preview.conversations.size)
                    val open = state.conversationsOpen
                    JGroupItem(GroupPosition.of(0, if (open) preview.conversations.size + 1 else 1), Modifier.padding(top = Tokens.Space.s)) {
                        JRow(title, Modifier.testTag("switch-all-conversations"), chevron = false, onClick = model::toggleConversations, titleLines = 2,
                            trailing = { JDisclosureButton(open, model::toggleConversations, title) })
                    }
                }
                if (state.conversationsOpen) preview.conversations.forEachIndexed { index, pick ->
                    item("conversation-${pick.machineId.raw}-${pick.sessionId.raw}") {
                        JGroupItem(GroupPosition.of(index + 1, preview.conversations.size + 1)) { conversationRow(pick) }
                    }
                }
            }
            val pinnedSkips = preview.skipped.filter(::isPinnedSkip)
            val nonPinnedSkips = preview.skipped.filterNot(::isPinnedSkip)
            val backgroundSkips = nonPinnedSkips.filter(::isBackgroundKeptSkip)
            val otherSkips = nonPinnedSkips.filterNot(::isBackgroundKeptSkip)
            if (backgroundSkips.isNotEmpty()) {
                item("background-skipped-header") {
                    JSectionHeader(pluralStringResource(R.plurals.settings_switch_all_background_skipped, backgroundSkips.size, backgroundSkips.size))
                }
                backgroundSkips.forEachIndexed { index, skip ->
                    item("background-skip-${skip.kind.raw}-${skip.id}") {
                        JGroupItem(GroupPosition.of(index, backgroundSkips.size)) {
                            JRow(
                                skip.name,
                                Modifier.testTag("switch-all-background-skip-${skip.id}"),
                                titleLines = 2,
                                subtitle = skip.reason,
                                subtitleLines = Int.MAX_VALUE,
                                chevron = false,
                                titleAccessory = { JTag(stringResource(R.string.settings_switch_all_background_kept_badge)) },
                            )
                        }
                    }
                }
            }
            if (pinnedSkips.isNotEmpty()) {
                item("pinned-skipped-header") {
                    JSectionHeader(pluralStringResource(R.plurals.settings_switch_all_pinned_skipped, pinnedSkips.size, pinnedSkips.size))
                }
                pinnedSkips.forEachIndexed { index, skip ->
                    item("pinned-skip-${skip.kind.raw}-${skip.id}") {
                        JGroupItem(GroupPosition.of(index, pinnedSkips.size)) {
                            JRow(skip.name, Modifier.testTag("switch-all-pinned-skip-${skip.id}"), chevron = false,
                                value = stringResource(R.string.settings_switch_all_pinned_badge))
                        }
                    }
                }
            }
            if (otherSkips.isNotEmpty()) {
                item("skipped-header") {
                    JSectionHeader(pluralStringResource(R.plurals.settings_switch_all_skipped, otherSkips.size, otherSkips.size))
                }
                otherSkips.forEachIndexed { index, skip ->
                    item("skip-${skip.kind.raw}-${skip.id}") {
                        JGroupItem(GroupPosition.of(index, otherSkips.size)) { JRow(skip.name, subtitle = skip.reason, subtitleLines = Int.MAX_VALUE) }
                    }
                }
            }
        }
        item("will-skip") {
            val directions = state.pinnedDirections
            val conversations = if (choice.followDefaults) state.pinnedConversations else 0
            // Both: one sentence, not the verb twice.
            (if (directions > 0 && conversations > 0) stringResource(R.string.settings_switch_all_will_skip_both, directions, conversations)
            else pinnedText(directions, conversations,
                R.plurals.settings_switch_all_will_skip_directions, R.plurals.settings_switch_all_will_skip_conversations))?.let {
                JNotice(it, Modifier.padding(top = Tokens.Space.s).testTag("switch-all-will-skip"))
            }
        }
        item("actions") {
            Row(Modifier.fillMaxWidth().padding(vertical = Tokens.Space.m), horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s, androidx.compose.ui.Alignment.End)) {
                JButton(stringResource(R.string.settings_switch_all_preview), { scope.launch { model.preview() } },
                    Modifier.testTag("switch-all-preview"), kind = JButtonKind.Secondary, size = JButtonSize.Small,
                    enabled = state.canPreview && state.busy == null, loading = state.busy == ModelSwitchAllBusy.Preview)
                val changeCount = state.preview?.changes?.size ?: 0
                val applyLabel = if (changeCount > 0) {
                    stringResource(R.string.settings_switch_all_apply, changeCount)
                } else {
                    stringResource(R.string.settings_switch_all_apply_idle)
                }
                JButton(applyLabel, { scope.launch { if (model.apply()) onBack() } },
                    Modifier.testTag("switch-all-apply"), size = JButtonSize.Small,
                    enabled = state.canApply, loading = state.busy == ModelSwitchAllBusy.Apply)
            }
        }
    }
}

private data class SwitchOptionRow(
    val key: String,
    val tag: String,
    val titleRes: Int,
    val checked: Boolean,
    val enabled: Boolean = true,
    val subtitleRes: Int? = null,
    val indented: Boolean = false,
    val onToggle: (Boolean) -> Unit,
)

private fun LazyListScope.switchAllOptions(state: ModelSwitchAllState, model: ModelSwitchAllModel) {
    val choice = state.choice
    if (state.needsLegacyBackgroundConfirmation) {
        item("legacy-background-warning") {
            JNotice(
                stringResource(R.string.settings_switch_all_legacy_background_warning),
                Modifier.padding(top = Tokens.Space.s).testTag("switch-all-legacy-background-warning"),
                status = Status.NeedsYou,
            )
        }
    }
    item("options-header") { JSectionHeader(stringResource(R.string.settings_switch_all_options)) }
    val rows = buildList {
        if (state.backgroundOptInSupported) {
            add(SwitchOptionRow("background", "switch-all-include-background", R.string.settings_switch_all_include_background,
                choice.includeBackground, subtitleRes = R.string.settings_switch_all_include_background_hint,
                onToggle = model::setIncludeBackground))
        } else if (state.needsLegacyBackgroundConfirmation) {
            add(SwitchOptionRow("legacy-background-confirm", "switch-all-legacy-background-confirm",
                R.string.settings_switch_all_legacy_background_confirm, state.legacyBackgroundConfirmed,
                onToggle = model::confirmLegacyBackgroundSwitch))
        }
        add(SwitchOptionRow("overrides", "switch-all-option-0", R.string.settings_switch_all_include_overrides,
            choice.includeOverrides) { on -> model.choose { it.copy(includeOverrides = on) } })
        add(SwitchOptionRow("tiers", "switch-all-option-1", R.string.settings_switch_all_include_tiers,
            checked = if (state.isBalanced) true else choice.includeTiers,
            enabled = !state.isBalanced,
            subtitleRes = if (state.isBalanced) R.string.settings_switch_all_balanced_tiers_included else null,
            onToggle = model::setIncludeTiers))
        if (!state.isBalanced) {
            add(SwitchOptionRow("replace-balanced", "switch-all-replace-balanced-tiers", R.string.settings_switch_all_replace_balanced_tiers,
                checked = choice.includeTiers && choice.replaceBalancedTiers,
                enabled = choice.includeTiers,
                subtitleRes = R.string.settings_switch_all_replace_balanced_tiers_hint,
                indented = true,
                onToggle = model::setReplaceBalancedTiers))
        }
        add(SwitchOptionRow("routines", "switch-all-option-2", R.string.settings_switch_all_clear_routines,
            choice.clearRoutines) { on -> model.choose { it.copy(clearRoutines = on) } })
        add(SwitchOptionRow("follow", "switch-all-option-3", R.string.settings_switch_all_follow,
            choice.followDefaults, subtitleRes = R.string.settings_switch_all_follow_hint) { on -> model.choose { it.copy(followDefaults = on) } })
    }
    rows.forEachIndexed { index, row ->
        item("option-${row.key}") {
            JGroupItem(GroupPosition.of(index, rows.size)) {
                val mod = if (row.indented) Modifier.padding(start = Tokens.Space.l).testTag(row.tag) else Modifier.testTag(row.tag)
                JSwitchRow(
                    stringResource(row.titleRes), row.checked, row.onToggle, mod,
                    enabled = row.enabled, titleLines = 2,
                    subtitle = row.subtitleRes?.let { stringResource(it) },
                    subtitleLines = Int.MAX_VALUE,
                )
            }
        }
    }
}

@Composable
private fun bindingText(binding: ModelSwitchBinding): String {
    val effort = binding.effort?.takeIf(String::isNotBlank)
    val model = binding.model?.takeIf(String::isNotBlank)?.let { m ->
        if (effort != null) ModelVariantGroups.withoutEffortQualifier(m) else m
    } ?: stringResource(R.string.settings_switch_all_source_default)
    return listOfNotNull(binding.providerName ?: binding.provider, model, effort)
        .filter(String::isNotBlank)
        .joinToString(" · ")
}

/** A source's health when not ok, and the quota it has left: "Quota is low. · 8% left". */
@Composable
private fun sourceStatus(source: persona.core.contracts.generated.ModelSwitchSource): String? =
    listOfNotNull(
        if (source.health != ModelSwitchSourceHealth.Ok) source.healthNote ?: healthText(source.health)?.let { stringResource(it) } else null,
        source.quotaLeftPercent?.let { stringResource(R.string.settings_switch_all_quota_left, it) },
    ).takeIf { it.isNotEmpty() }?.joinToString(" · ")

/** One conversation that will follow the defaults: its role, the model it has and when it was set, and its next turn. */
@Composable
private fun conversationRow(pick: ModelConversationPick) {
    val res = androidx.compose.ui.platform.LocalContext.current.resources
    val role = when (pick.role) {
        ModelConversationRole.Main -> stringResource(R.string.settings_switch_all_role_main)
        ModelConversationRole.Supervisor -> stringResource(R.string.settings_switch_all_role_supervisor)
        else -> null
    }
    val sourceLabel = pickSourceText(pick.source)?.let { stringResource(it) }
    val ago = pick.pickedAt?.let { runCatching { java.time.OffsetDateTime.parse(it).toInstant() }.getOrNull() }?.let { agoText(res, it) }
    val provenance = when {
        sourceLabel != null && ago != null -> "$sourceLabel · $ago"
        sourceLabel != null -> sourceLabel
        ago != null -> stringResource(R.string.settings_switch_all_picked_at, ago)
        else -> null
    }
    val next = when {
        pick.otherEngine == true -> stringResource(R.string.settings_switch_all_other_engine)
        pick.launcherChange == true -> stringResource(R.string.settings_switch_all_launcher_change)
        else -> null
    }
    // The role leads the subtitle, not the value column: at phone width a value squeezes the model and time into a
    // narrow column.
    JRow(pick.title, Modifier.testTag("switch-all-conversation-${pick.sessionId.raw}"), subtitleLines = 4,
        subtitle = listOfNotNull(listOfNotNull(role, bindingText(pick.current), provenance).joinToString(" · "), next).joinToString("\n"))
}

private fun pickSourceText(source: ModelPickSource?): Int? = when (source) {
    ModelPickSource.App -> R.string.settings_switch_all_pick_source_app
    ModelPickSource.Start -> R.string.settings_switch_all_pick_source_start
    ModelPickSource.Tier -> R.string.settings_switch_all_pick_source_tier
    ModelPickSource.Switch -> R.string.settings_switch_all_pick_source_switch
    ModelPickSource.Chat -> R.string.settings_switch_all_pick_source_chat
    ModelPickSource.LastGood -> R.string.settings_switch_all_pick_source_last_good
    else -> null
}

private fun groupTitle(group: ModelSwitchSourceGroup): Int = when (group) {
    ModelSwitchSourceGroup.Managed -> R.string.settings_switch_all_group_managed
    ModelSwitchSourceGroup.API -> R.string.settings_switch_all_group_api
    else -> R.string.settings_switch_all_group_launcher
}

private fun healthText(health: ModelSwitchSourceHealth): Int? = when (health) {
    ModelSwitchSourceHealth.Limited -> R.string.settings_switch_all_health_limited
    ModelSwitchSourceHealth.Down -> R.string.settings_switch_all_health_down
    ModelSwitchSourceHealth.UnknownValue -> R.string.settings_switch_all_health_unknown
    else -> null
}

private fun isPinnedSkip(skip: persona.core.contracts.generated.ModelSwitchSkipped) =
    skip.code == ModelSwitchSkipCode.PinnedDirection || skip.code == ModelSwitchSkipCode.PinnedConversation

private fun isBackgroundKeptSkip(skip: persona.core.contracts.generated.ModelSwitchSkipped) =
    skip.code == ModelSwitchSkipCode.BackgroundKept

/** "2 pinned directions · 1 pinned conversation", or null when nothing is pinned. */
@Composable
private fun pinnedText(directions: Int, conversations: Int, directionsRes: Int, conversationsRes: Int): String? =
    listOfNotNull(
        if (directions > 0) pluralStringResource(directionsRes, directions, directions) else null,
        if (conversations > 0) pluralStringResource(conversationsRes, conversations, conversations) else null,
    ).takeIf { it.isNotEmpty() }?.joinToString(" · ")

/** Every direction lead with its pin or "Follows the defaults"; tapping one opens its pin, which can be saved or cleared. */
private fun LazyListScope.directionPins(
    leads: List<ModelDirectionLead>,
    state: ModelSwitchAllState,
    model: ModelSwitchAllModel,
    sourceName: (String) -> String,
    sourceDefault: String,
    // The page's scope, not an item's: saving closes the editor item, which would cancel its own scope before the
    // pins reload and the toast is shown.
    scope: CoroutineScope,
    say: (ResText) -> Unit,
) {
    item("pins-header") { JSectionHeader(stringResource(R.string.settings_switch_all_directions_title)) }
    item("pins-desc") {
        JNotice(stringResource(if (leads.isEmpty()) R.string.settings_switch_all_directions_empty else R.string.settings_switch_all_directions_desc),
            Modifier.testTag("direction-pins-section"))
    }
    leads.forEachIndexed { index, lead ->
        val id = lead.directionId.raw
        val title = directionLeadTitle(lead)
        val pin = state.pins?.pins.orEmpty().firstOrNull { it.directionId == lead.directionId }
        item("pin-$id") {
            JGroupItem(GroupPosition.of(index, leads.size), Modifier.padding(top = if (index == 0) Tokens.Space.s else Tokens.Space.flush)) {
                JRow(title, Modifier.testTag("direction-pin-row-$id"),
                    subtitle = pin?.let { pinText(it, sourceName) } ?: stringResource(R.string.settings_switch_all_direction_follows),
                    chevron = false, enabled = state.pinBusy == null,
                    trailing = {
                        Row(horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs)) {
                            if (pin != null) JTextButton(stringResource(R.string.settings_switch_all_direction_unpin),
                                { scope.launch { model.clearPin(lead)?.let(say) } }, Modifier.testTag("direction-unpin-$id"))
                            JTextButton(stringResource(if (pin != null) R.string.settings_switch_all_direction_edit else R.string.settings_switch_all_direction_pin),
                                { model.editPin(ModelPinDraft(id, title, pin?.provider ?: state.pinSources.firstOrNull()?.provider.orEmpty(), pin?.model.orEmpty(), pin?.effort.orEmpty())) },
                                Modifier.testTag("direction-pin-$id"))
                        }
                    })
            }
        }
        val draft = state.pinDraft?.takeIf { it.direction == id } ?: return@forEachIndexed
        item("pin-editor-$id") {
            Column(Modifier.fillMaxWidth().padding(vertical = Tokens.Space.s).testTag("direction-pin-editor")) {
                JSectionHeader(stringResource(R.string.settings_switch_all_direction_source))
                state.pinSources.forEachIndexed { i, source ->
                    JGroupItem(GroupPosition.of(i, state.pinSources.size)) {
                        JRow(source.name, Modifier.testTag("direction-pin-source-${source.provider}"), chevron = false,
                            trailing = { JRadio(source.provider == draft.provider, null) },
                            onClick = { model.editPin(draft.copy(provider = source.provider, model = "")) })
                    }
                }
                val models = listOf("" to sourceDefault) +
                    state.pinSources.firstOrNull { it.provider == draft.provider }?.models.orEmpty().map { it.id.raw to (it.name ?: it.id.raw) }
                JSectionHeader(stringResource(R.string.settings_switch_all_model))
                models.forEachIndexed { i, (modelId, name) ->
                    JGroupItem(GroupPosition.of(i, models.size)) {
                        JRow(name, Modifier.testTag("direction-pin-model-$modelId"), chevron = false,
                            trailing = { JRadio(modelId == draft.model, null) }, onClick = { model.editPin(draft.copy(model = modelId)) })
                    }
                }
                JNotice(stringResource(R.string.settings_switch_all_direction_launchers_only), Modifier.padding(top = Tokens.Space.s))
                Row(Modifier.fillMaxWidth().padding(top = Tokens.Space.s), horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s, Alignment.End)) {
                    JButton(stringResource(R.string.settings_switch_all_direction_cancel), { model.editPin(null) },
                        Modifier.testTag("direction-pin-cancel"), kind = JButtonKind.Secondary, size = JButtonSize.Small, enabled = state.pinBusy == null)
                    JButton(stringResource(R.string.settings_switch_all_direction_save), { scope.launch { model.savePin(sourceName)?.let(say) } },
                        Modifier.testTag("direction-pin-save"), size = JButtonSize.Small,
                        enabled = draft.provider.isNotBlank() && state.pinBusy == null, loading = state.pinBusy == id)
                }
            }
        }
    }
}
