package persona.spacepro.ui

import android.content.ClipData
import android.content.ClipboardManager
import android.content.Context
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.defaultMinSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.lazy.itemsIndexed
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.BasicTextField
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.SolidColor
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.input.ImeAction
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import com.pico.spatial.ui.design.Button
import com.pico.spatial.ui.design.ButtonDefaults
import com.pico.spatial.ui.design.PicoTheme
import com.pico.spatial.ui.design.Text
import com.pico.spatial.ui.foundation.hover.spatialHoverEffect
import kotlinx.coroutines.delay
import persona.core.contracts.api.KnowledgeDetailResponse
import persona.core.contracts.api.KnowledgeEntry
import persona.core.contracts.api.KnowledgeKind
import persona.spacepro.R
import persona.spacepro.state.SpatialKnowledgeFilesModel
import persona.spacepro.state.SpatialKnowledgeState

@OptIn(ExperimentalLayoutApi::class)
@Composable
internal fun SpatialKnowledgeWorkbench(
    knowledge: SpatialKnowledgeState,
    badge: String?,
    canOpenWeb: Boolean,
    onSelectKind: (KnowledgeKind) -> Unit,
    onRefresh: () -> Unit,
    onSearchQueryChange: (String) -> Unit,
    onOpenEntry: (KnowledgeKind, String) -> Unit,
    onCloseEntry: () -> Unit,
    onOpenWebView: () -> Unit,
    modifier: Modifier = Modifier,
) {
    val palette = LocalSpatialPalette.current
    val kinds = SpatialKnowledgeFilesModel.PrimaryKinds
    val selectedDetail = knowledge.selectedDetail

    Column(
        modifier = modifier,
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
    ) {
        WorkbenchActionToolbar(
            badge = badge,
            loading = knowledge.loading || knowledge.detailLoading,
            canOpenWeb = canOpenWeb,
            onRefresh = onRefresh,
            onOpenWebView = onOpenWebView,
        ) {
            WorkbenchFilterRow(
                labels = kinds.map { kind ->
                    knowledgeKindLabel(kind) to (knowledge.selectedKind == kind && knowledge.selectedEntryKey == null)
                },
                onSelectIndex = { idx ->
                    kinds.getOrNull(idx)?.let(onSelectKind)
                },
            )
        }

        if (knowledge.selectedEntryKey != null) {
            SpatialKnowledgeDetailPane(
                entryKey = knowledge.selectedEntryKey,
                detailResponse = selectedDetail,
                loading = knowledge.detailLoading,
                error = knowledge.error,
                onBack = onCloseEntry,
                onOpenLinked = onOpenEntry,
                modifier = Modifier.weight(1f).fillMaxWidth(),
            )
            return
        }

        // Spatial search input (zero autoFocus) with atomic dismiss button.
        Row(
            modifier = Modifier
                .fillMaxWidth()
                .defaultMinSize(minHeight = SpatialTokens.CompactHitMin)
                .readingSurface(fill = palette.readingInset)
                .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.CardRadius))
                .padding(horizontal = 16.dp, vertical = 10.dp),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
        ) {
            Box(modifier = Modifier.weight(1f)) {
                if (knowledge.searchQuery.isEmpty()) {
                    Text(
                        text = stringResource(R.string.spacepro_knowledge_search_placeholder),
                        style = spatialBodyStyle(),
                        color = PicoTheme.colorScheme.labelTertiary,
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
                    )
                }
                BasicTextField(
                    value = knowledge.searchQuery,
                    onValueChange = onSearchQueryChange,
                    singleLine = true,
                    textStyle = spatialBodyStyle().copy(color = PicoTheme.colorScheme.labelPrimary),
                    cursorBrush = SolidColor(palette.accent),
                    keyboardOptions = KeyboardOptions(imeAction = ImeAction.Search),
                    modifier = Modifier.fillMaxWidth(),
                )
            }
            if (knowledge.searchQuery.isNotEmpty()) {
                val dismiss: () -> Unit = { onSearchQueryChange("") }
                Button(
                    onClick = dismiss,
                    size = ButtonDefaults.Regular,
                    modifier = Modifier.spatialCompactHitTarget(),
                    colors = ButtonDefaults.buttonColors(
                        containerColor = palette.controlFill,
                        contentColor = palette.primaryInk,
                    ),
                ) {
                    Text(
                        text = stringResource(R.string.spacepro_close),
                        style = spatialMetaStyle(),
                        maxLines = 1,
                    )
                }
            }
        }

        val err = knowledge.error
        if (!err.isNullOrBlank()) {
            Row(
                modifier = Modifier
                    .fillMaxWidth()
                    .readingSurface(fill = palette.dangerContainer)
                    .padding(horizontal = 18.dp, vertical = 12.dp),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(12.dp),
            ) {
                Text(
                    text = err,
                    style = spatialMetaStyle(),
                    color = palette.dangerAccent,
                    modifier = Modifier.weight(1f),
                )
                val retry: () -> Unit = onRefresh
                Button(
                    onClick = retry,
                    size = ButtonDefaults.Regular,
                    modifier = Modifier.spatialCompactHitTarget(),
                    colors = ButtonDefaults.buttonColors(
                        containerColor = palette.controlFill,
                        contentColor = palette.primaryInk,
                    ),
                ) {
                    Text(stringResource(R.string.spacepro_retry), style = spatialMetaStyle(), maxLines = 1)
                }
            }
        }

        val searching = knowledge.searchQuery.trim().isNotEmpty()
        if (searching) {
            val searchErr = knowledge.searchError
            if (knowledge.searching) {
                WorkbenchEmptyCard(message = stringResource(R.string.spacepro_knowledge_searching))
            } else if (!searchErr.isNullOrBlank()) {
                Row(
                    modifier = Modifier
                        .fillMaxWidth()
                        .readingSurface(fill = palette.dangerContainer)
                        .padding(horizontal = 18.dp, vertical = 12.dp),
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(12.dp),
                ) {
                    Text(
                        text = searchErr,
                        style = spatialMetaStyle(),
                        color = palette.dangerAccent,
                        modifier = Modifier.weight(1f),
                    )
                    val retry: () -> Unit = { onSearchQueryChange(knowledge.searchQuery) }
                    Button(
                        onClick = retry,
                        size = ButtonDefaults.Regular,
                        modifier = Modifier.spatialCompactHitTarget(),
                        colors = ButtonDefaults.buttonColors(
                            containerColor = palette.controlFill,
                            contentColor = palette.primaryInk,
                        ),
                    ) {
                        Text(stringResource(R.string.spacepro_retry), style = spatialMetaStyle(), maxLines = 1)
                    }
                }
            } else if (knowledge.searchHits.isEmpty()) {
                WorkbenchEmptyCard(message = stringResource(R.string.spacepro_knowledge_search_empty))
            } else {
                LazyColumn(
                    modifier = Modifier.weight(1f).fillMaxWidth(),
                    verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
                    contentPadding = PaddingValues(bottom = 72.dp),
                ) {
                    itemsIndexed(knowledge.searchHits, key = { idx, hit -> "hit:$idx:${hit.path}" }) { _, hit ->
                        val target = remember(hit.path) { SpatialKnowledgeFilesModel.parseHitTarget(hit.path) }
                        val expand: () -> Unit = {
                            if (target != null) onOpenEntry(target.first, target.second)
                        }
                        Column(
                            modifier = Modifier
                                .fillMaxWidth()
                                .defaultMinSize(minHeight = SpatialTokens.HitMin)
                                .readingSurface(fill = palette.readingInset)
                                .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.CardRadius))
                                .spatialControlFocus(SpatialTokens.CardRadius)
                                .spatialHoverEffect()
                                .then(
                                    if (target != null) Modifier.clickable(role = Role.Button, onClick = expand)
                                    else Modifier,
                                )
                                .padding(horizontal = 20.dp, vertical = 16.dp),
                            verticalArrangement = Arrangement.spacedBy(6.dp),
                        ) {
                            Text(
                                text = hit.path,
                                style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                                color = palette.accent,
                                maxLines = 1,
                                overflow = TextOverflow.Ellipsis,
                            )
                            Text(
                                text = hit.line,
                                style = spatialBodyStyle(),
                                color = PicoTheme.colorScheme.labelPrimary,
                                maxLines = 3,
                                overflow = TextOverflow.Ellipsis,
                            )
                        }
                    }
                }
            }
        } else if (knowledge.loading && knowledge.entries.isEmpty()) {
            WorkbenchEmptyCard(message = stringResource(R.string.spacepro_knowledge_loading))
        } else if (knowledge.entries.isEmpty()) {
            WorkbenchEmptyCard(message = stringResource(R.string.spacepro_knowledge_empty))
        } else {
            LazyColumn(
                modifier = Modifier.weight(1f).fillMaxWidth(),
                verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
                contentPadding = PaddingValues(bottom = 72.dp),
            ) {
                items(knowledge.entries, key = { it.key }) { entry ->
                    KnowledgeEntryCard(
                        entry = entry,
                        onOpen = {
                            val resolvedKind = KnowledgeKind.fromWire(entry.kind) ?: knowledge.selectedKind
                            onOpenEntry(resolvedKind, entry.id)
                        },
                    )
                }
            }
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun KnowledgeEntryCard(
    entry: KnowledgeEntry,
    onOpen: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    val expand: () -> Unit = onOpen
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .defaultMinSize(minHeight = SpatialTokens.HitMin)
            .readingSurface(fill = palette.readingInset)
            .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.CardRadius))
            .spatialControlFocus(SpatialTokens.CardRadius)
            .spatialHoverEffect()
            .clickable(role = Role.Button, onClick = expand)
            .padding(horizontal = 20.dp, vertical = 16.dp),
        verticalArrangement = Arrangement.spacedBy(8.dp),
    ) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(10.dp),
        ) {
            Text(
                text = entry.name.ifBlank { entry.id },
                style = spatialSubtitleStyle(),
                color = PicoTheme.colorScheme.labelPrimary,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
                modifier = Modifier.weight(1f),
            )
            if (!entry.updated.isNullOrBlank()) {
                Text(
                    text = entry.updated!!.take(10),
                    style = spatialMetaStyle(),
                    color = PicoTheme.colorScheme.labelTertiary,
                    maxLines = 1,
                )
            }
        }
        if (!entry.oneLine.isNullOrBlank()) {
            Text(
                text = entry.oneLine!!,
                style = spatialBodyStyle(),
                color = PicoTheme.colorScheme.labelSecondary,
                maxLines = 2,
                overflow = TextOverflow.Ellipsis,
            )
        }
        val tags = entry.tags.orEmpty().filter(String::isNotBlank)
        if (tags.isNotEmpty() || !entry.source.isNullOrBlank()) {
            FlowRow(
                horizontalArrangement = Arrangement.spacedBy(8.dp),
                verticalArrangement = Arrangement.spacedBy(6.dp),
            ) {
                entry.source?.takeIf(String::isNotBlank)?.let { src ->
                    WorkbenchTag(label = src, accent = palette.unreadText)
                }
                tags.take(4).forEach { tag ->
                    WorkbenchTag(label = "#$tag", accent = palette.accent)
                }
            }
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun SpatialKnowledgeDetailPane(
    entryKey: String,
    detailResponse: KnowledgeDetailResponse?,
    loading: Boolean,
    error: String?,
    onBack: () -> Unit,
    onOpenLinked: (KnowledgeKind, String) -> Unit,
    modifier: Modifier = Modifier,
) {
    val palette = LocalSpatialPalette.current
    val context = LocalContext.current
    val confirmHaptic = rememberSpatialConfirmHaptic()
    val playSound = rememberSpatialAudioFeedback()
    var copied by remember(entryKey) { mutableStateOf(false) }

    LaunchedEffect(copied) {
        if (copied) {
            delay(1_600L)
            copied = false
        }
    }

    Column(
        modifier = modifier,
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
    ) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
        ) {
            val back: () -> Unit = onBack
            Button(
                onClick = back,
                size = ButtonDefaults.Regular,
                modifier = Modifier.spatialCompactHitTarget(),
                colors = ButtonDefaults.buttonColors(
                    containerColor = palette.controlFill,
                    contentColor = palette.primaryInk,
                ),
            ) {
                Text(stringResource(R.string.spacepro_web_back), style = spatialMetaStyle(), maxLines = 1)
            }
            Text(
                text = detailResponse?.detail?.path?.ifBlank { entryKey } ?: entryKey,
                style = spatialMetaStyle(),
                color = PicoTheme.colorScheme.labelSecondary,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
                modifier = Modifier.weight(1f),
            )
            if (detailResponse != null) {
                val copyText: () -> Unit = {
                    val plain = SpatialKnowledgeFilesModel.formatKnowledgeCopyText(detailResponse)
                    val clipboard = context.getSystemService(Context.CLIPBOARD_SERVICE) as? ClipboardManager
                    clipboard?.setPrimaryClip(ClipData.newPlainText("knowledge", plain))
                    confirmHaptic()
                    playSound(SpatialSoundCue.Success)
                    copied = true
                }
                Button(
                    onClick = copyText,
                    size = ButtonDefaults.Regular,
                    modifier = Modifier.spatialCompactHitTarget(),
                    colors = ButtonDefaults.buttonColors(
                        containerColor = palette.controlFill,
                        contentColor = palette.primaryInk,
                    ),
                ) {
                    Text(
                        text = stringResource(if (copied) R.string.spacepro_code_copied else R.string.spacepro_code_copy),
                        style = spatialMetaStyle(),
                        maxLines = 1,
                    )
                }
            }
        }

        if (loading) {
            WorkbenchEmptyCard(message = stringResource(R.string.spacepro_knowledge_loading))
            return
        }
        if (detailResponse == null) {
            WorkbenchEmptyCard(message = error ?: stringResource(R.string.spacepro_knowledge_empty))
            return
        }

        val detail = detailResponse.detail
        LazyColumn(
            modifier = Modifier.weight(1f).fillMaxWidth(),
            verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
            contentPadding = PaddingValues(bottom = 72.dp),
        ) {
            detail.summary?.trim()?.takeIf(String::isNotEmpty)?.let { summaryMd ->
                item(key = "kb_summary") {
                    Box(
                        modifier = Modifier
                            .fillMaxWidth()
                            .readingSurface(fill = palette.readingInset)
                            .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.CardRadius))
                            .padding(20.dp),
                    ) {
                        SpatialMarkdownText(markdown = summaryMd)
                    }
                }
            }

            detail.minutes?.takeIf { !it.isEmpty }?.let { minutes ->
                item(key = "kb_minutes") {
                    Column(
                        modifier = Modifier
                            .fillMaxWidth()
                            .readingSurface(fill = palette.readingInset)
                            .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.CardRadius))
                            .padding(20.dp),
                        verticalArrangement = Arrangement.spacedBy(10.dp),
                    ) {
                        Text(
                            text = minutes.title?.ifBlank { null }
                                ?: stringResource(R.string.spacepro_knowledge_minutes_title),
                            style = spatialSubtitleStyle(),
                            color = PicoTheme.colorScheme.labelPrimary,
                        )
                        if (minutes.attendees.isNotEmpty()) {
                            Text(
                                text = minutes.attendees.joinToString(", "),
                                style = spatialMetaStyle(),
                                color = PicoTheme.colorScheme.labelSecondary,
                            )
                        }
                        if (minutes.points.isNotEmpty()) {
                            Text(
                                text = stringResource(R.string.spacepro_knowledge_minutes_points),
                                style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                                color = palette.accent,
                            )
                            minutes.points.forEach { item ->
                                val prefix = item.who?.takeIf(String::isNotBlank)?.let { "$it: " }.orEmpty()
                                Text(
                                    text = "• $prefix${item.text}",
                                    style = spatialBodyStyle(),
                                    color = PicoTheme.colorScheme.labelPrimary,
                                )
                            }
                        }
                        if (minutes.decisions.isNotEmpty()) {
                            Text(
                                text = stringResource(R.string.spacepro_knowledge_minutes_decisions),
                                style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                                color = palette.unreadText,
                            )
                            minutes.decisions.forEach { item ->
                                Text(
                                    text = "✓ ${item.text}",
                                    style = spatialBodyStyle(),
                                    color = PicoTheme.colorScheme.labelPrimary,
                                )
                            }
                        }
                        if (minutes.actions.isNotEmpty()) {
                            Text(
                                text = stringResource(R.string.spacepro_knowledge_minutes_actions),
                                style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                                color = palette.workingText,
                            )
                            minutes.actions.forEach { act ->
                                val meta = listOfNotNull(act.who, act.by).filter(String::isNotBlank).joinToString(" · ")
                                Text(
                                    text = if (meta.isNotEmpty()) "• ${act.what} ($meta)" else "• ${act.what}",
                                    style = spatialBodyStyle(),
                                    color = PicoTheme.colorScheme.labelPrimary,
                                )
                            }
                        }
                    }
                }
            }

            detail.points?.takeIf { it.isNotEmpty() }?.let { topicPoints ->
                item(key = "kb_topic_points") {
                    Column(
                        modifier = Modifier
                            .fillMaxWidth()
                            .readingSurface(fill = palette.readingInset)
                            .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.CardRadius))
                            .padding(20.dp),
                        verticalArrangement = Arrangement.spacedBy(10.dp),
                    ) {
                        Text(
                            text = stringResource(R.string.spacepro_knowledge_topic_points),
                            style = spatialSubtitleStyle(),
                            color = PicoTheme.colorScheme.labelPrimary,
                        )
                        topicPoints.forEach { pt ->
                            Column(verticalArrangement = Arrangement.spacedBy(4.dp)) {
                                FlowRow(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                                    if (pt.kind.isNotBlank()) {
                                        WorkbenchTag(label = pt.kind, accent = palette.accent)
                                    }
                                    pt.confirmed?.takeIf(String::isNotBlank)?.let { day ->
                                        WorkbenchTag(label = day, accent = PicoTheme.colorScheme.labelTertiary)
                                    }
                                }
                                Text(
                                    text = pt.text,
                                    style = spatialBodyStyle(),
                                    color = PicoTheme.colorScheme.labelPrimary,
                                )
                            }
                        }
                    }
                }
            }

            detail.links?.takeIf { it.isNotEmpty() }?.let { linked ->
                item(key = "kb_links_header") {
                    Text(
                        text = stringResource(R.string.spacepro_knowledge_related),
                        style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                        color = PicoTheme.colorScheme.labelSecondary,
                    )
                }
                items(linked.take(8), key = { "link:${it.key}" }) { linkEntry ->
                    KnowledgeEntryCard(
                        entry = linkEntry,
                        onOpen = {
                            KnowledgeKind.fromWire(linkEntry.kind)?.let { k ->
                                onOpenLinked(k, linkEntry.id)
                            }
                        },
                    )
                }
            }
        }
    }
}

@Composable
private fun knowledgeKindLabel(kind: KnowledgeKind): String = stringResource(
    when (kind) {
        KnowledgeKind.Projects -> R.string.spacepro_knowledge_kind_projects
        KnowledgeKind.People -> R.string.spacepro_knowledge_kind_people
        KnowledgeKind.Topics -> R.string.spacepro_knowledge_kind_topics
        KnowledgeKind.Docs -> R.string.spacepro_knowledge_kind_docs
        KnowledgeKind.Recordings -> R.string.spacepro_knowledge_kind_recordings
        else -> R.string.spacepro_nav_knowledge
    },
)
