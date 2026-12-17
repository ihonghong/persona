package persona.spacepro.ui

import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.defaultMinSize
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.remember
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import com.pico.spatial.ui.design.Button
import com.pico.spatial.ui.design.ButtonDefaults
import com.pico.spatial.ui.design.PicoTheme
import com.pico.spatial.ui.design.Text
import com.pico.spatial.ui.foundation.hover.spatialHoverEffect
import persona.core.contracts.SessionKey
import persona.core.contracts.api.SessionGitFile
import persona.spacepro.R
import persona.spacepro.state.SpatialKnowledgeFilesModel
import persona.spacepro.state.SpatialSessionFilesState

/**
 * Read-only Cloud Crystal Git Changes & Unified Diff inspector inside the Agent inspector subwindow (Wave 7).
 * Uses atomic `retry` and `toggleExpanded` actions for strict Core UI Governance compliance and renders
 * diffs via `SpatialMarkdownText` (inheriting credential-redacted clipboard Copy and syntax coloring).
 */
@OptIn(ExperimentalLayoutApi::class)
@Composable
internal fun SpatialSessionFilesPane(
    sessionKey: SessionKey,
    filesState: SpatialSessionFilesState?,
    onRefresh: () -> Unit,
    onToggleDiff: (path: String, staged: Boolean) -> Unit,
    modifier: Modifier = Modifier,
) {
    val palette = LocalSpatialPalette.current
    LaunchedEffect(sessionKey) {
        if (filesState == null || (filesState.status == null && !filesState.loading && filesState.error == null)) {
            onRefresh()
        }
    }

    val status = filesState?.status
    val sortedFiles = remember(status?.files) {
        SpatialKnowledgeFilesModel.sortChangedFiles(status?.files.orEmpty())
    }
    val commits = filesState?.commits.orEmpty()

    Column(
        modifier = modifier
            .fillMaxSize()
            .padding(horizontal = 20.dp, vertical = 10.dp),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
    ) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
        ) {
            FlowRow(
                modifier = Modifier.weight(1f),
                horizontalArrangement = Arrangement.spacedBy(8.dp),
                verticalArrangement = Arrangement.spacedBy(6.dp),
            ) {
                val branch = status?.branch?.takeIf(String::isNotBlank)
                if (branch != null) {
                    WorkbenchTag(label = branch, accent = palette.accent)
                }
                if (status != null && status.isRepo) {
                    if (status.ahead > 0) {
                        WorkbenchTag(label = "↑${status.ahead}", accent = palette.unreadText)
                    }
                    if (status.behind > 0) {
                        WorkbenchTag(label = "↓${status.behind}", accent = palette.workingText)
                    }
                    WorkbenchTag(
                        label = stringResource(R.string.spacepro_files_changed_count, sortedFiles.size),
                        accent = PicoTheme.colorScheme.labelSecondary,
                    )
                }
            }
            val retry: () -> Unit = onRefresh
            Button(
                onClick = retry,
                enabled = filesState?.loading != true,
                size = ButtonDefaults.Regular,
                modifier = Modifier.spatialCompactHitTarget(),
                colors = ButtonDefaults.buttonColors(
                    containerColor = palette.controlFill,
                    contentColor = palette.primaryInk,
                ),
            ) {
                Text(
                    text = stringResource(R.string.spacepro_workbench_refresh),
                    style = spatialMetaStyle(),
                    maxLines = 1,
                )
            }
        }

        if (filesState?.loading == true && status == null) {
            WorkbenchEmptyCard(message = stringResource(R.string.spacepro_files_loading))
            return
        }

        val err = filesState?.error
        if (!err.isNullOrBlank()) {
            WorkbenchEmptyCard(message = err)
            return
        }

        if (status == null || !status.isRepo) {
            WorkbenchEmptyCard(message = stringResource(R.string.spacepro_files_not_repo))
            return
        }

        LazyColumn(
            modifier = Modifier.weight(1f).fillMaxWidth(),
            verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
            contentPadding = PaddingValues(bottom = 72.dp),
        ) {
            if (sortedFiles.isEmpty()) {
                item(key = "git_clean") {
                    WorkbenchEmptyCard(message = stringResource(R.string.spacepro_files_working_tree_clean))
                }
            } else {
                items(sortedFiles, key = { it.path }) { file ->
                    val expanded = filesState.selectedDiffPath == file.path
                    val currentStaged = if (expanded) filesState.selectedDiffStaged else (file.staged && !file.unstaged)
                    val toggleExpanded: () -> Unit = {
                        onToggleDiff(file.path, currentStaged)
                    }
                    GitChangedFileCard(
                        file = file,
                        expanded = expanded,
                        stagedSelected = currentStaged,
                        diffLoading = expanded && filesState.diffLoading,
                        diffText = if (expanded) filesState.selectedDiff?.diff else null,
                        truncated = expanded && filesState.selectedDiff?.truncated == true,
                        onToggleExpanded = toggleExpanded,
                        onSelectStagedSide = { staged -> onToggleDiff(file.path, staged) },
                    )
                }
            }

            if (commits.isNotEmpty()) {
                item(key = "git_commits_header") {
                    Text(
                        text = stringResource(R.string.spacepro_files_recent_commits),
                        style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                        color = PicoTheme.colorScheme.labelSecondary,
                        modifier = Modifier.padding(top = 6.dp),
                    )
                }
                items(commits.take(8), key = { "commit:${it.hash}" }) { commit ->
                    Row(
                        modifier = Modifier
                            .fillMaxWidth()
                            .readingSurface(fill = palette.readingInset)
                            .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.CardRadius))
                            .padding(horizontal = 16.dp, vertical = 12.dp),
                        verticalAlignment = Alignment.CenterVertically,
                        horizontalArrangement = Arrangement.spacedBy(12.dp),
                    ) {
                        Text(
                            text = commit.short.ifBlank { commit.hash.take(8) },
                            style = spatialMetaStyle().copy(fontFamily = FontFamily.Monospace, fontWeight = FontWeight.SemiBold),
                            color = palette.accent,
                            maxLines = 1,
                        )
                        Column(
                            modifier = Modifier.weight(1f),
                            verticalArrangement = Arrangement.spacedBy(2.dp),
                        ) {
                            Text(
                                text = commit.subject.ifBlank { commit.hash },
                                style = spatialBodyStyle(),
                                color = PicoTheme.colorScheme.labelPrimary,
                                maxLines = 1,
                                overflow = TextOverflow.Ellipsis,
                            )
                            val meta = listOfNotNull(
                                commit.author.takeIf(String::isNotBlank),
                                commit.date?.take(10)?.takeIf(String::isNotBlank),
                            ).joinToString(" · ")
                            if (meta.isNotEmpty()) {
                                Text(
                                    text = meta,
                                    style = spatialMetaStyle(),
                                    color = PicoTheme.colorScheme.labelTertiary,
                                    maxLines = 1,
                                )
                            }
                        }
                    }
                }
            }
        }
    }
}

@Composable
private fun GitChangedFileCard(
    file: SessionGitFile,
    expanded: Boolean,
    stagedSelected: Boolean,
    diffLoading: Boolean,
    diffText: String?,
    truncated: Boolean,
    onToggleExpanded: () -> Unit,
    onSelectStagedSide: (Boolean) -> Unit,
) {
    val palette = LocalSpatialPalette.current
    val toggleExpanded: () -> Unit = onToggleExpanded
    val statusColor = when {
        file.conflicted -> palette.dangerAccent
        file.letter == "D" -> palette.dangerAccent
        file.untracked || file.letter == "A" -> palette.unreadText
        file.staged -> palette.accent
        else -> palette.workingText
    }
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .defaultMinSize(minHeight = SpatialTokens.CompactHitMin)
            .readingSurface(fill = palette.readingInset)
            .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.CardRadius))
            .spatialControlFocus(SpatialTokens.CardRadius)
            .spatialHoverEffect()
            .clickable(role = Role.Button, onClick = toggleExpanded)
            .padding(horizontal = 16.dp, vertical = 14.dp),
        verticalArrangement = Arrangement.spacedBy(10.dp),
    ) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(10.dp),
        ) {
            Text(
                text = file.letter,
                style = spatialMetaStyle().copy(fontFamily = FontFamily.Monospace, fontWeight = FontWeight.Bold),
                color = statusColor,
                modifier = Modifier
                    .clip(RoundedCornerShape(6.dp))
                    .background(palette.controlFill)
                    .padding(horizontal = 8.dp, vertical = 3.dp),
            )
            Text(
                text = file.path,
                style = spatialMetaStyle().copy(fontFamily = FontFamily.Monospace),
                color = PicoTheme.colorScheme.labelPrimary,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
                modifier = Modifier.weight(1f),
            )
            if (file.binary) {
                Text(
                    text = stringResource(R.string.spacepro_files_binary),
                    style = spatialMetaStyle(),
                    color = PicoTheme.colorScheme.labelTertiary,
                    maxLines = 1,
                )
            } else if (file.added > 0 || file.deleted > 0) {
                Row(horizontalArrangement = Arrangement.spacedBy(6.dp)) {
                    if (file.added > 0) {
                        Text(
                            text = "+${file.added}",
                            style = spatialMetaStyle().copy(fontFamily = FontFamily.Monospace, fontWeight = FontWeight.SemiBold),
                            color = palette.positiveText,
                            maxLines = 1,
                        )
                    }
                    if (file.deleted > 0) {
                        Text(
                            text = "-${file.deleted}",
                            style = spatialMetaStyle().copy(fontFamily = FontFamily.Monospace, fontWeight = FontWeight.SemiBold),
                            color = palette.dangerAccent,
                            maxLines = 1,
                        )
                    }
                }
            }
        }

        if (expanded) {
            if (file.staged && file.unstaged) {
                Row(
                    modifier = Modifier
                        .adaptiveGlassSurface(fill = palette.controlFill, rim = palette.rimLight, radius = SpatialTokens.PillRadius)
                        .padding(3.dp),
                    horizontalArrangement = Arrangement.spacedBy(4.dp),
                ) {
                    SpatialSegment(
                        label = stringResource(R.string.spacepro_files_diff_unstaged),
                        selected = !stagedSelected,
                        onClick = { if (stagedSelected) onSelectStagedSide(false) },
                    )
                    SpatialSegment(
                        label = stringResource(R.string.spacepro_files_diff_staged),
                        selected = stagedSelected,
                        onClick = { if (!stagedSelected) onSelectStagedSide(true) },
                    )
                }
            }
            when {
                diffLoading -> Text(
                    text = stringResource(R.string.spacepro_files_diff_loading),
                    style = spatialMetaStyle(),
                    color = PicoTheme.colorScheme.labelSecondary,
                )
                file.binary -> Text(
                    text = stringResource(R.string.spacepro_files_binary_preview_unavailable),
                    style = spatialMetaStyle(),
                    color = PicoTheme.colorScheme.labelSecondary,
                )
                diffText.isNullOrBlank() -> Text(
                    text = stringResource(R.string.spacepro_files_diff_empty),
                    style = spatialMetaStyle(),
                    color = PicoTheme.colorScheme.labelSecondary,
                )
                else -> {
                    val fenced = remember(diffText) {
                        SpatialKnowledgeFilesModel.wrapDiffAsMarkdownFence(diffText)
                    }
                    SpatialMarkdownText(markdown = fenced)
                    if (truncated) {
                        Text(
                            text = stringResource(R.string.spacepro_files_diff_truncated),
                            style = spatialMetaStyle(),
                            color = palette.workingText,
                        )
                    }
                }
            }
        }
    }
}
