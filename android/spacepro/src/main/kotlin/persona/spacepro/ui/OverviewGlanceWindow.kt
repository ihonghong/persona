package persona.spacepro.ui

import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.verticalScroll
import androidx.compose.runtime.Composable
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.res.painterResource
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.heading
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import com.pico.spatial.ui.design.Button
import com.pico.spatial.ui.design.ButtonDefaults
import com.pico.spatial.ui.design.Icon
import com.pico.spatial.ui.design.PicoTheme
import com.pico.spatial.ui.design.Text
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.distinctUntilChanged
import kotlinx.coroutines.flow.map
import persona.spacepro.R
import persona.spacepro.state.GlanceComputer
import persona.spacepro.state.GlanceDue
import persona.spacepro.state.GlanceFollow
import persona.spacepro.state.GlanceLoad
import persona.spacepro.state.OverviewGlance
import persona.spacepro.state.SpatialAppController
import persona.spacepro.state.SpatialUiState
import persona.spacepro.state.toOverviewWindowSlice
import java.time.Instant
import java.time.format.DateTimeFormatter
import java.time.format.FormatStyle

/** How often an open Overview window reads the hub again (the web Overview reads metrics every 5 minutes). */
private const val OVERVIEW_REFRESH_MS = 60_000L

/**
 * The Overview glance window (`persona_overview_window`, #21529): compact Cloud Crystal morning glance.
 */
@Composable
fun OverviewGlanceWindow(
    controller: SpatialAppController,
    modifier: Modifier = Modifier,
) {
    val initialSlice = remember(controller) { controller.state.value.toOverviewWindowSlice() }
    val sliceFlow = remember(controller) {
        controller.state.map(SpatialUiState::toOverviewWindowSlice).distinctUntilChanged()
    }
    val slice by sliceFlow.collectAsState(initial = initialSlice)
    val palette = LocalSpatialPalette.current
    var now by remember { mutableStateOf(Instant.now()) }

    DisposableEffect(controller) {
        controller.setOverviewWindowOpen(true)
        onDispose { controller.setOverviewWindowOpen(false) }
    }
    LaunchedEffect(controller) {
        while (true) {
            now = Instant.now()
            controller.refreshHubParity()
            delay(OVERVIEW_REFRESH_MS)
        }
    }

    val glance = remember(slice, now) { OverviewGlance.from(slice, now) }

    Column(
        modifier = modifier.fillMaxSize()
            .adaptiveGlassSurface(fill = palette.windowGlass, rim = palette.rimLight, radius = SpatialTokens.WindowRadius)
            .padding(SpatialTokens.CardInset),
        verticalArrangement = Arrangement.spacedBy(10.dp),
    ) {
        OverviewHeader(
            glance = glance,
            loading = slice.loading,
            onRefresh = controller::refreshHubParity,
        )
        if (!glance.connected) {
            Text(
                text = stringResource(R.string.spacepro_overview_unpaired),
                style = spatialBodyStyle(),
                color = PicoTheme.colorScheme.labelSecondary,
                modifier = Modifier.fillMaxWidth().readingSurface(fill = palette.cardSurface).padding(16.dp),
            )
            return
        }
        NeedsYouCard(count = glance.needsYouCount, onReview = controller::reviewNextNeedsYou)
        Column(
            modifier = Modifier.weight(1f).fillMaxWidth().verticalScroll(rememberScrollState()),
            verticalArrangement = Arrangement.spacedBy(10.dp),
        ) {
            FollowUpCard(glance)
            DoneYesterdayCard(glance)
            ComputersCard(glance)
            TokensCard(glance)
        }
    }
}

@Composable
private fun OverviewHeader(glance: OverviewGlance, loading: Boolean, onRefresh: () -> Unit) {
    Row(
        modifier = Modifier.fillMaxWidth().padding(start = 8.dp),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        Text(
            text = stringResource(R.string.spacepro_overview_title),
            style = spatialTitleStyle(),
            color = PicoTheme.colorScheme.labelPrimary,
            maxLines = 1,
            modifier = Modifier.weight(1f).semantics { heading() },
        )
        if (glance.connected) {
            SpatialSecondaryIconButton(onClick = { if (!loading) onRefresh() }, modifier = Modifier.spatialIconTarget()) {
                Icon(
                    painter = painterResource(R.drawable.ic_spacepro_refresh),
                    contentDescription = stringResource(R.string.spacepro_overview_refresh),
                    modifier = Modifier.size(20.dp),
                )
            }
        }
    }
}

@Composable
private fun GlanceCard(title: String, count: String? = null, content: @Composable () -> Unit) {
    val palette = LocalSpatialPalette.current
    Column(
        modifier = Modifier.fillMaxWidth().readingSurface(fill = palette.cardSurface).padding(horizontal = 16.dp, vertical = 12.dp),
        verticalArrangement = Arrangement.spacedBy(6.dp),
    ) {
        Row(verticalAlignment = Alignment.CenterVertically) {
            Text(
                text = title,
                style = spatialSubtitleStyle(),
                color = PicoTheme.colorScheme.labelPrimary,
                maxLines = 1,
                modifier = Modifier.weight(1f).semantics { heading() },
            )
            if (count != null) Text(text = count, style = spatialMetaStyle(), color = PicoTheme.colorScheme.labelTertiary, maxLines = 1)
        }
        content()
    }
}

@Composable
private fun QuietLine(text: String) {
    Text(text = text, style = spatialMetaStyle(), color = PicoTheme.colorScheme.labelTertiary, maxLines = 1)
}

@Composable
private fun NeedsYouCard(count: Int, onReview: () -> Unit) {
    val palette = LocalSpatialPalette.current
    val accent = if (count > 0) palette.needsYouText else palette.unreadDot
    Row(
        modifier = Modifier.fillMaxWidth()
            .adaptiveGlassSurface(fill = palette.floatingGlass, rim = palette.rimLight, elevation = 3.dp)
            .padding(start = 16.dp, end = 8.dp, top = 8.dp, bottom = 8.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(12.dp),
    ) {
        Icon(
            painter = painterResource(R.drawable.ic_spacepro_bell),
            contentDescription = null,
            modifier = Modifier.size(20.dp),
            tint = accent,
        )
        Text(
            text = stringResource(if (count > 0) R.string.spacepro_overview_needs_you else R.string.spacepro_overview_needs_you_none),
            style = spatialSubtitleStyle(),
            color = PicoTheme.colorScheme.labelPrimary,
            maxLines = 1,
            modifier = Modifier.weight(1f),
        )
        if (count > 0) {
            Text(text = count.toString(), style = spatialTitleStyle(), color = accent, maxLines = 1)
            Button(
                onClick = onReview,
                size = ButtonDefaults.Regular,
                modifier = Modifier.spatialCompactHitTarget(),
                colors = ButtonDefaults.buttonColors(
                    containerColor = palette.accent,
                    contentColor = Color.White,
                ),
            ) {
                Text(text = stringResource(R.string.spacepro_overview_review), style = spatialBodyStyle(), maxLines = 1)
            }
        } else {
            Spacer(Modifier.size(SpatialTokens.CompactHitMin))
        }
    }
}

@Composable
private fun FollowUpCard(glance: OverviewGlance) {
    val palette = LocalSpatialPalette.current
    GlanceCard(title = stringResource(R.string.spacepro_overview_follow_up)) {
        if (glance.followUps.isEmpty() && glance.moreOverdueCount == 0) {
            QuietLine(stringResource(R.string.spacepro_overview_follow_none))
        }
        glance.followUps.forEach { FollowLine(it) }
        if (glance.moreOverdueCount > 0) {
            Text(
                text = stringResource(R.string.spacepro_overview_more_overdue, glance.moreOverdueCount),
                style = spatialMetaStyle(),
                color = palette.dangerAccent,
                maxLines = 1,
            )
        }
    }
}

@Composable
private fun FollowLine(row: GlanceFollow) {
    val palette = LocalSpatialPalette.current
    val dueText = when (row.due) {
        GlanceDue.Overdue -> stringResource(R.string.spacepro_overview_overdue)
        GlanceDue.Today -> stringResource(R.string.spacepro_overview_due_today)
        GlanceDue.Soon, GlanceDue.Later -> row.dueDay?.let { day ->
            stringResource(R.string.spacepro_overview_due_soon, day.format(DateTimeFormatter.ofLocalizedDate(FormatStyle.SHORT)))
        }
        null -> if (row.waiting) stringResource(R.string.spacepro_overview_waiting) else null
    }
    val tone = when (row.due) {
        GlanceDue.Overdue -> palette.dangerAccent
        GlanceDue.Today -> palette.cautionText
        else -> PicoTheme.colorScheme.labelTertiary
    }
    Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(10.dp)) {
        StatusDot(color = tone, size = 8.dp)
        Text(
            text = row.title,
            style = spatialBodyStyle(),
            color = PicoTheme.colorScheme.labelPrimary,
            maxLines = 1,
            overflow = TextOverflow.Ellipsis,
            modifier = Modifier.weight(1f),
        )
        if (dueText != null) {
            Text(
                text = dueText,
                style = spatialMetaStyle(),
                color = tone,
                maxLines = 1,
                modifier = if (row.due == GlanceDue.Overdue) {
                    Modifier.clip(RoundedCornerShape(SpatialTokens.PillRadius))
                        .background(palette.dangerContainer)
                        .padding(horizontal = 8.dp, vertical = 2.dp)
                } else Modifier,
            )
        }
    }
}

@Composable
private fun DoneYesterdayCard(glance: OverviewGlance) {
    val palette = LocalSpatialPalette.current
    GlanceCard(
        title = stringResource(R.string.spacepro_overview_done_yesterday),
        count = glance.doneYesterdayCount.takeIf { it > 0 }?.toString(),
    ) {
        if (glance.doneYesterday.isEmpty()) QuietLine(stringResource(R.string.spacepro_overview_done_none))
        glance.doneYesterday.forEach { done ->
            Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(10.dp)) {
                Icon(
                    painter = painterResource(R.drawable.ic_spacepro_check),
                    contentDescription = null,
                    modifier = Modifier.size(16.dp),
                    tint = palette.unreadDot,
                )
                Text(
                    text = done.title,
                    style = spatialBodyStyle(),
                    color = PicoTheme.colorScheme.labelSecondary,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
            }
        }
        val more = glance.doneYesterdayCount - glance.doneYesterday.size
        if (more > 0) QuietLine(stringResource(R.string.spacepro_overview_done_more, more))
    }
}

@Composable
private fun ComputersCard(glance: OverviewGlance) {
    GlanceCard(
        title = stringResource(R.string.spacepro_overview_computers),
        count = glance.computers.takeIf { it.isNotEmpty() }?.let {
            stringResource(R.string.spacepro_overview_computers_count, glance.onlineCount, it.size)
        },
    ) {
        if (glance.computers.isEmpty()) QuietLine(stringResource(R.string.spacepro_overview_computers_none))
        glance.computers.take(OverviewGlance.MAX_COMPUTER_ROWS).forEach { ComputerLine(it) }
    }
}

@Composable
private fun ComputerLine(computer: GlanceComputer) {
    val palette = LocalSpatialPalette.current
    Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(10.dp)) {
        StatusDot(color = if (computer.online) palette.unreadDot else palette.tertiaryInk, size = 8.dp)
        Text(
            text = computer.name,
            style = spatialBodyStyle(),
            color = if (computer.online) PicoTheme.colorScheme.labelPrimary else PicoTheme.colorScheme.labelTertiary,
            maxLines = 1,
            overflow = TextOverflow.Ellipsis,
            modifier = Modifier.weight(1f),
        )
        if (computer.online) {
            LoadValue(R.string.spacepro_overview_cpu, computer.cpuPercent)
            Spacer(Modifier.width(2.dp))
            LoadValue(R.string.spacepro_overview_memory, computer.memoryPercent)
        } else {
            QuietLine(stringResource(R.string.spacepro_overview_offline))
        }
    }
}

@Composable
private fun LoadValue(label: Int, percent: Int?) {
    val palette = LocalSpatialPalette.current
    val color: Color = when (GlanceLoad.of(percent)) {
        GlanceLoad.High -> palette.dangerAccent
        GlanceLoad.Raised -> palette.cautionText
        GlanceLoad.Normal -> PicoTheme.colorScheme.labelSecondary
    }
    Text(
        text = stringResource(label, percent?.let { "$it%" } ?: "–"),
        style = spatialMetaStyle(),
        color = color,
        maxLines = 1,
    )
}

@Composable
private fun TokensCard(glance: OverviewGlance) {
    GlanceCard(title = stringResource(R.string.spacepro_overview_tokens)) {
        Row(horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin)) {
            TokenFigure(stringResource(R.string.spacepro_overview_tokens_today), glance.tokensToday, Modifier.weight(1f))
            TokenFigure(stringResource(R.string.spacepro_overview_tokens_yesterday), glance.tokensYesterday, Modifier.weight(1f))
        }
    }
}

@Composable
private fun TokenFigure(label: String, tokens: Long, modifier: Modifier) {
    Column(modifier = modifier) {
        Text(text = label, style = spatialMetaStyle(), color = PicoTheme.colorScheme.labelTertiary, maxLines = 1)
        Text(text = formatCompactTokens(tokens), style = spatialTitleStyle(), color = PicoTheme.colorScheme.labelPrimary, maxLines = 1)
    }
}
