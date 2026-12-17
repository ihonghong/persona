package persona.spacepro.ui

import android.annotation.SuppressLint
import android.graphics.Color as AndroidColor
import android.os.Handler
import android.os.Looper
import android.webkit.JavascriptInterface
import android.webkit.WebView
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.defaultMinSize
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.KeyboardActions
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableFloatStateOf
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberUpdatedState
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.graphicsLayer
import androidx.compose.ui.input.key.KeyEventType
import androidx.compose.ui.input.key.onPreviewKeyEvent
import androidx.compose.ui.input.key.type
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.input.ImeAction
import androidx.compose.ui.unit.dp
import androidx.compose.ui.viewinterop.AndroidView
import com.pico.spatial.ui.design.Button
import com.pico.spatial.ui.design.ButtonDefaults
import com.pico.spatial.ui.design.PicoTheme
import com.pico.spatial.ui.design.Text
import com.pico.spatial.ui.design.TextField
import com.pico.spatial.ui.design.TitleBar
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.flow.distinctUntilChanged
import kotlinx.coroutines.flow.map
import kotlinx.coroutines.withContext
import persona.spacepro.R
import persona.spacepro.remote.HubScreenPage
import persona.spacepro.remote.ScreenKeysyms
import persona.spacepro.remote.ScreenPageEvent
import persona.spacepro.remote.ScreenPageEvents
import persona.spacepro.remote.ScreenPageScripts
import persona.spacepro.remote.ScreenPhase
import persona.spacepro.state.RemoteScreenShortcutAction
import persona.spacepro.state.RemoteScreenTarget
import persona.spacepro.state.SpatialAppController
import persona.spacepro.state.SpatialKeyboardShortcuts
import persona.spacepro.state.toRemoteScreenWindowSlice

/** Pure clamped zoom policy for comfortable 1.75 m spatial Remote Screen inspection. */
object RemoteScreenZoom {
    const val MIN = 1.0f
    const val MAX = 2.0f
    const val STEP = 0.25f

    fun clamp(value: Float): Float = if (value.isFinite()) value.coerceIn(MIN, MAX) else MIN
    fun zoomIn(current: Float): Float = clamp(current + STEP)
    fun zoomOut(current: Float): Float = clamp(current - STEP)
}

/**
 * Independent floating spatial Remote Screen / VNC WindowContainer (`persona_remote_screen_window`).
 * Renders live hub-relayed `/screen/<machine>` streams via the shared [PinnedHubTlsGate]
 * or a clearly scoped offline Demo spatial display preview.
 */
@Composable
fun RemoteScreenWindow(
    controller: SpatialAppController,
    boundMachineId: String? = null,
    modifier: Modifier = Modifier,
) {
    val initialSlice = remember(controller, boundMachineId) {
        controller.state.value.toRemoteScreenWindowSlice(boundMachineId)
    }
    val sliceFlow = remember(controller, boundMachineId) {
        controller.state.map { it.toRemoteScreenWindowSlice(boundMachineId) }.distinctUntilChanged()
    }
    val slice by sliceFlow.collectAsState(initial = initialSlice)
    val palette = LocalSpatialPalette.current
    // Keep boundMachineId strict so switching hubs never retargets machine A's window to machine B.
    val target = slice.target
    var reloadNonce by remember { mutableIntStateOf(0) }
    var zoom by remember(boundMachineId) { mutableFloatStateOf(RemoteScreenZoom.MIN) }
    val page = remember { ScreenPageHandle() }
    var typing by remember { mutableStateOf(false) }
    var typed by remember { mutableStateOf("") }
    var keysNote by remember { mutableStateOf<ScreenPageScripts.KeysNote?>(null) }

    val screenPhase = target?.phase
    LaunchedEffect(screenPhase) {
        if (screenPhase != null) keysNote = ScreenPageScripts.keysNoteAfterPhase(keysNote, screenPhase)
    }

    val canType = target != null && !target.demoMode && !target.viewOnly
    val keysReachPage = target != null && target.phase.takesKeys
    val sendTyped: () -> Unit = {
        val text = typed
        if (text.isNotEmpty() && keysReachPage) {
            page.evaluate(ScreenPageScripts.sendKeys(ScreenKeysyms.ofText(text, enter = true))) { result ->
                val outcome = ScreenPageScripts.keysResult(result)
                keysNote = ScreenPageScripts.keysNote(outcome, typedText = true)
                if (outcome == ScreenPageScripts.KeysResult.Sent) typed = ""
            }
        }
    }
    val pressChord: (Int) -> Unit = { keysym ->
        val modifiers = if (ScreenKeysyms.isStandaloneKey(keysym)) {
            IntArray(0)
        } else {
            intArrayOf(ScreenKeysyms.shortcutModifier(target?.os))
        }
        page.evaluate(ScreenPageScripts.pressKey(keysym, modifiers)) { result ->
            keysNote = ScreenPageScripts.keysNote(ScreenPageScripts.keysResult(result), typedText = false)
        }
    }

    Column(
        modifier = modifier
            .fillMaxSize()
            .adaptiveGlassSurface(fill = palette.windowGlass, rim = palette.rimLight, radius = SpatialTokens.WindowRadius)
            .onPreviewKeyEvent { event ->
                if (event.type != KeyEventType.KeyDown) return@onPreviewKeyEvent false
                val native = event.nativeKeyEvent
                val action = SpatialKeyboardShortcuts.resolveRemoteScreen(
                    keyCode = native.keyCode,
                    metaPressed = native.isMetaPressed,
                    ctrlPressed = native.isCtrlPressed,
                    altPressed = native.isAltPressed,
                    typingBarOpen = typing,
                ) ?: return@onPreviewKeyEvent false
                when (action) {
                    RemoteScreenShortcutAction.ZoomIn -> zoom = RemoteScreenZoom.zoomIn(zoom)
                    RemoteScreenShortcutAction.ZoomOut -> zoom = RemoteScreenZoom.zoomOut(zoom)
                    RemoteScreenShortcutAction.ZoomReset -> zoom = RemoteScreenZoom.MIN
                    RemoteScreenShortcutAction.Reload -> reloadNonce++
                    RemoteScreenShortcutAction.DismissTopLayer -> typing = false
                }
                true
            },
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
    ) {
        TitleBar(
            title = {
                Text(
                    text = if (target != null) {
                        stringResource(R.string.spacepro_remote_screen_title, target.machineName)
                    } else {
                        stringResource(R.string.spacepro_open_remote_screen)
                    },
                    style = spatialTitleStyle(),
                    maxLines = 1,
                )
            },
            trailingActions = {
                if (target != null) {
                    Row(
                        horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                        verticalAlignment = Alignment.CenterVertically,
                    ) {
                        val phaseWords = if (target.demoMode) null else phaseWordsRes(target.phase)
                        if (phaseWords != null) {
                            Text(
                                text = stringResource(phaseWords),
                                style = spatialMetaStyle(),
                                color = PicoTheme.colorScheme.labelSecondary,
                                maxLines = 1,
                            )
                        }
                        val secondaryColors = ButtonDefaults.buttonColors(
                            containerColor = palette.controlFill,
                            contentColor = palette.primaryInk,
                        )
                        if (!target.demoMode) {
                            Button(
                                onClick = { zoom = RemoteScreenZoom.zoomOut(zoom) },
                                enabled = zoom > RemoteScreenZoom.MIN,
                                size = ButtonDefaults.Regular,
                                modifier = Modifier.spatialCompactHitTarget(),
                                colors = secondaryColors,
                            ) { Text(text = "−", style = spatialBodyStyle(), maxLines = 1) }
                            Button(
                                onClick = { zoom = RemoteScreenZoom.MIN },
                                enabled = zoom != RemoteScreenZoom.MIN,
                                size = ButtonDefaults.Regular,
                                modifier = Modifier.spatialCompactHitTarget(),
                                colors = secondaryColors,
                            ) { Text(text = "${(zoom * 100).toInt()}%", style = spatialMetaStyle(), maxLines = 1) }
                            Button(
                                onClick = { zoom = RemoteScreenZoom.zoomIn(zoom) },
                                enabled = zoom < RemoteScreenZoom.MAX,
                                size = ButtonDefaults.Regular,
                                modifier = Modifier.spatialCompactHitTarget(),
                                colors = secondaryColors,
                            ) { Text(text = "+", style = spatialBodyStyle(), maxLines = 1) }
                        }
                        Button(
                            onClick = { controller.focusComputerAgents(target.machineId) },
                            size = ButtonDefaults.Regular,
                            modifier = Modifier.spatialCompactHitTarget(),
                            colors = secondaryColors,
                            leadingIcon = { SpatialLeadingIcon(R.drawable.ic_spacepro_agents) },
                        ) {
                            Text(text = stringResource(R.string.spacepro_remote_screen_sessions), style = spatialMetaStyle(), maxLines = 1)
                        }
                        if (canType) {
                            Button(
                                onClick = {
                                    typing = !typing
                                    if (!typing) page.refocus()
                                },
                                size = ButtonDefaults.Regular,
                                modifier = Modifier.spatialHitTarget(),
                                leadingIcon = { SpatialLeadingIcon(R.drawable.ic_spacepro_keyboard) },
                            ) {
                                Text(text = stringResource(R.string.spacepro_remote_screen_type), style = spatialBodyStyle(), maxLines = 1)
                            }
                        }
                        Button(
                            onClick = { controller.toggleRemoteScreenViewOnly(target.machineId) },
                            size = ButtonDefaults.Regular,
                            modifier = Modifier.spatialHitTarget(),
                            colors = ButtonDefaults.buttonColors(
                                containerColor = if (target.viewOnly) PicoTheme.colorScheme.fillSecondary else PicoTheme.colorScheme.fillPrimary,
                                contentColor = if (target.viewOnly) PicoTheme.colorScheme.labelPrimary else PicoTheme.colorScheme.labelPrimaryLight,
                            ),
                        ) {
                            Text(
                                text = stringResource(
                                    if (target.viewOnly) R.string.spacepro_remote_screen_view_only
                                    else R.string.spacepro_remote_screen_control,
                                ),
                                style = spatialBodyStyle(),
                                maxLines = 1,
                            )
                        }
                        if (!target.demoMode && target.phase.offersReconnect) {
                            Button(
                                onClick = {
                                    keysNote = null
                                    controller.setRemoteScreenPhase(target.machineId, ScreenPhase.Unknown)
                                    reloadNonce++
                                },
                                size = ButtonDefaults.Regular,
                                modifier = Modifier.spatialHitTarget(),
                                leadingIcon = { SpatialLeadingIcon(R.drawable.ic_spacepro_refresh) },
                            ) {
                                Text(text = stringResource(R.string.spacepro_remote_screen_reconnect), style = spatialBodyStyle(), maxLines = 1)
                            }
                        }
                    }
                }
            },
        )

        if (target == null) {
            Box(modifier = Modifier.weight(1f).fillMaxWidth().padding(32.dp), contentAlignment = Alignment.Center) {
                Text(
                    text = stringResource(
                        when {
                            boundMachineId == null || !slice.hasCredentials -> R.string.spacepro_remote_screen_empty
                            slice.machinesEmpty -> R.string.spacepro_remote_screen_waiting_machine
                            else -> R.string.spacepro_remote_screen_unknown_machine
                        },
                    ),
                    style = spatialBodyStyle(),
                    color = PicoTheme.colorScheme.labelSecondary,
                )
            }
            return
        }

        if (canType && typing) {
            RemoteScreenTypeBar(
                typed = typed,
                keysNote = keysNote,
                keysReachPage = keysReachPage,
                onTypedChange = { typed = it },
                onSend = sendTyped,
                onChord = pressChord,
                usesCtrl = ScreenKeysyms.shortcutModifier(target.os) == ScreenKeysyms.CONTROL_L,
                modifier = Modifier.fillMaxWidth().padding(horizontal = SpatialTokens.WindowContentInset),
            )
        }

        Box(
            modifier = Modifier
                .weight(1f)
                .fillMaxWidth()
                .padding(
                    start = SpatialTokens.WindowContentInset,
                    end = SpatialTokens.WindowContentInset,
                    bottom = SpatialTokens.WindowContentInset,
                )
                .clip(RoundedCornerShape(SpatialTokens.CardRadius)),
        ) {
            val hubUrl = target.hubUrl
            val bearer = target.bearerToken
            if (!target.demoMode && !hubUrl.isNullOrBlank() && !bearer.isNullOrBlank()) {
                PinnedHubTlsGate(
                    hubUrl = hubUrl,
                    hubFingerprint = target.hubFingerprint,
                    systemTrusted = target.systemTrusted,
                    reloadNonce = reloadNonce,
                    checkingTextRes = R.string.spacepro_connecting_badge,
                    modifier = Modifier.fillMaxSize(),
                ) { expectedPin ->
                    val streamUrl = remember(hubUrl, target.machineId, target.machineName, reloadNonce) {
                        HubScreenPage.url(
                            hubBaseUrl = hubUrl,
                            machineId = target.machineId,
                            machineName = target.machineName,
                            reload = reloadNonce,
                        )
                    }
                    var handoff by remember(hubUrl, bearer, streamUrl, reloadNonce) {
                        mutableStateOf<WebViewBootstrapHandoff?>(null)
                    }
                    var handoffFailed by remember(hubUrl, bearer, streamUrl, reloadNonce) {
                        mutableStateOf(false)
                    }
                    LaunchedEffect(hubUrl, bearer, streamUrl, reloadNonce) {
                        handoff = null
                        handoffFailed = false
                        val session = withContext(Dispatchers.IO) {
                            controller.prepareWebViewSession(
                                hubUrl = hubUrl,
                                fallbackToken = bearer,
                                forceRefresh = reloadNonce > 0,
                            )
                        }
                        val created = session?.let { WebViewBootstrapHandoff.create(hubUrl, streamUrl, it) }
                        if (created == null) {
                            handoffFailed = true
                        } else {
                            handoff = created
                        }
                    }
                    val activeHandoff = handoff
                    when {
                        handoffFailed -> Box(
                            modifier = Modifier
                                .fillMaxSize()
                                .readingSurface(fill = palette.canvasSurface)
                                .padding(24.dp),
                            contentAlignment = Alignment.Center,
                        ) {
                            Text(
                                text = stringResource(R.string.spacepro_remote_screen_pin_failed),
                                style = spatialBodyStyle(),
                                color = palette.dangerAccent,
                            )
                        }
                        activeHandoff == null -> Box(
                            modifier = Modifier
                                .fillMaxSize()
                                .readingSurface(fill = palette.canvasSurface)
                                .padding(24.dp),
                            contentAlignment = Alignment.Center,
                        ) {
                            Text(
                                text = stringResource(R.string.spacepro_connecting_badge),
                                style = spatialBodyStyle(),
                                color = PicoTheme.colorScheme.labelSecondary,
                            )
                        }
                        else -> HubRemoteScreenWebView(
                            allowedHubUrl = hubUrl,
                            bootstrap = activeHandoff,
                            viewOnly = target.viewOnly,
                            hubFingerprint = expectedPin,
                            reloadNonce = reloadNonce,
                            page = page,
                            onPhase = { phase -> controller.setRemoteScreenPhase(target.machineId, phase) },
                            modifier = Modifier
                                .fillMaxSize()
                                .graphicsLayer(scaleX = zoom, scaleY = zoom),
                        )
                    }
                }
            } else {
                DemoRemoteScreenCanvas(target = target)
            }
        }
    }
}

private fun phaseWordsRes(phase: ScreenPhase): Int? = when (phase) {
    ScreenPhase.Checking, ScreenPhase.Connecting -> R.string.spacepro_remote_screen_phase_connecting
    ScreenPhase.SignIn -> R.string.spacepro_remote_screen_phase_signin
    ScreenPhase.Live -> R.string.spacepro_remote_screen_phase_live
    ScreenPhase.Closed -> R.string.spacepro_remote_screen_phase_closed
    ScreenPhase.Blocked -> R.string.spacepro_remote_screen_phase_blocked
    ScreenPhase.Unknown -> null
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun RemoteScreenTypeBar(
    typed: String,
    keysNote: ScreenPageScripts.KeysNote?,
    keysReachPage: Boolean,
    onTypedChange: (String) -> Unit,
    onSend: () -> Unit,
    onChord: (Int) -> Unit,
    usesCtrl: Boolean,
    modifier: Modifier = Modifier,
) {
    val palette = LocalSpatialPalette.current
    Column(modifier = modifier, verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin)) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
        ) {
            TextField(
                value = typed,
                onValueChange = onTypedChange,
                modifier = Modifier.weight(1f).defaultMinSize(minHeight = SpatialTokens.HitMin),
                placeholder = { Text(text = stringResource(R.string.spacepro_remote_screen_type_hint), style = spatialMetaStyle()) },
                singleLine = true,
                keyboardOptions = KeyboardOptions(imeAction = ImeAction.Send),
                keyboardActions = KeyboardActions(onSend = { onSend() }),
            )
            Button(
                onClick = onSend,
                enabled = typed.isNotEmpty() && keysReachPage,
                size = ButtonDefaults.Regular,
                modifier = Modifier.spatialHitTarget(),
                colors = ButtonDefaults.buttonColors(
                    containerColor = PicoTheme.colorScheme.fillPrimary,
                    contentColor = PicoTheme.colorScheme.labelPrimaryLight,
                ),
                leadingIcon = { SpatialLeadingIcon(R.drawable.ic_spacepro_send) },
            ) {
                Text(text = stringResource(R.string.spacepro_remote_screen_send), style = spatialBodyStyle(), maxLines = 1)
            }
        }
        FlowRow(
            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
            verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
        ) {
            val copyLabel = if (usesCtrl) R.string.spacepro_remote_screen_key_ctrl_c else R.string.spacepro_remote_screen_key_cmd_c
            val pasteLabel = if (usesCtrl) R.string.spacepro_remote_screen_key_ctrl_v else R.string.spacepro_remote_screen_key_cmd_v
            val undoLabel = if (usesCtrl) R.string.spacepro_remote_screen_key_ctrl_z else R.string.spacepro_remote_screen_key_cmd_z
            ChordButton(copyLabel, keysReachPage) { onChord('c'.code) }
            ChordButton(pasteLabel, keysReachPage) { onChord('v'.code) }
            ChordButton(undoLabel, keysReachPage) { onChord('z'.code) }
            ChordButton(R.string.spacepro_key_esc, keysReachPage) { onChord(ScreenKeysyms.ESCAPE) }
            ChordButton(R.string.spacepro_key_tab, keysReachPage) { onChord(ScreenKeysyms.TAB) }
            ChordButton(R.string.spacepro_remote_screen_key_left, keysReachPage) { onChord(ScreenKeysyms.LEFT) }
            ChordButton(R.string.spacepro_remote_screen_key_up, keysReachPage) { onChord(ScreenKeysyms.UP) }
            ChordButton(R.string.spacepro_remote_screen_key_down, keysReachPage) { onChord(ScreenKeysyms.DOWN) }
            ChordButton(R.string.spacepro_remote_screen_key_right, keysReachPage) { onChord(ScreenKeysyms.RIGHT) }
            if (keysNote != null) {
                Text(
                    text = stringResource(
                        when (keysNote) {
                            ScreenPageScripts.KeysNote.HubTooOld -> R.string.spacepro_remote_screen_hub_too_old
                            ScreenPageScripts.KeysNote.TextKept -> R.string.spacepro_remote_screen_type_not_ready
                            ScreenPageScripts.KeysNote.TryAgain -> R.string.spacepro_remote_screen_keys_not_ready
                        },
                    ),
                    style = spatialMetaStyle(),
                    color = palette.cautionText,
                )
            }
        }
    }
}

@Composable
private fun ChordButton(label: Int, enabled: Boolean, onClick: () -> Unit) {
    Button(
        onClick = onClick,
        enabled = enabled,
        size = ButtonDefaults.Regular,
        modifier = Modifier.spatialHitTarget(),
    ) { Text(text = stringResource(label), style = spatialMetaStyle(), maxLines = 1) }
}

private class ScreenPageHandle {
    var webView: WebView? = null
        private set
    private var control: Boolean? = null

    fun attach(view: WebView) {
        webView = view
        control = null
    }

    fun reloaded() {
        control = null
    }

    fun detach(view: WebView) {
        if (webView === view) webView = null
    }

    /** Sends JS `setControl` and updates Android focus only when [on] actually changes (zero per-recomposition JS churn). */
    fun applyControl(view: WebView, on: Boolean, sendJs: Boolean = true) {
        if (control == on) return
        control = on
        if (sendJs) {
            view.evaluateJavascript(ScreenPageScripts.setControl(on), null)
        }
        if (on) {
            view.evaluateJavascript(ScreenPageScripts.focus(), null)
            view.requestFocus()
        } else {
            view.clearFocus()
        }
    }

    fun refocus() {
        val view = webView ?: return
        if (control != true) return
        view.evaluateJavascript(ScreenPageScripts.focus(), null)
        view.requestFocus()
    }

    fun evaluate(script: String, onResult: (String?) -> Unit) {
        webView?.evaluateJavascript(script) { result -> onResult(result) }
    }
}

private class ScreenPageBridge(private val onEvent: (ScreenPageEvent) -> Unit) {
    private val main = Handler(Looper.getMainLooper())

    @JavascriptInterface
    fun postMessage(json: String?) {
        val event = ScreenPageEvents.parse(json) ?: return
        main.post { onEvent(event) }
    }

    companion object {
        const val NAME = "personaScreenAndroid"
    }
}

@SuppressLint("SetJavaScriptEnabled", "JavascriptInterface")
@Composable
private fun HubRemoteScreenWebView(
    allowedHubUrl: String,
    bootstrap: WebViewBootstrapHandoff,
    viewOnly: Boolean,
    hubFingerprint: String?,
    reloadNonce: Int,
    page: ScreenPageHandle,
    onPhase: (ScreenPhase) -> Unit,
    modifier: Modifier = Modifier,
) {
    val loadKey = "${bootstrap.bootstrapUrl}::${bootstrap.targetUrl}::$reloadNonce::$allowedHubUrl::${hubFingerprint.orEmpty()}"
    val currentOnPhase by rememberUpdatedState(onPhase)
    val currentViewOnly by rememberUpdatedState(viewOnly)
    LaunchedEffect(loadKey) { currentOnPhase(ScreenPhase.Unknown) }
    Box(modifier = modifier.clip(RoundedCornerShape(SpatialTokens.CardRadius))) {
        AndroidView(
            modifier = Modifier.fillMaxSize(),
            factory = { context ->
                val cornerRadiusPx = SpatialTokens.CardRadius.value * context.resources.displayMetrics.density
                SpatialVisibleWebView(context).apply {
                    setBackgroundColor(AndroidColor.parseColor("#090D16"))
                    applyRoundedOutline(cornerRadiusPx)
                    isFocusable = true
                    isFocusableInTouchMode = true
                    settings.javaScriptEnabled = true
                    settings.domStorageEnabled = true
                    settings.mediaPlaybackRequiresUserGesture = false
                    settings.setSupportZoom(false)
                    val view = this
                    addJavascriptInterface(
                        ScreenPageBridge { event ->
                            when (event) {
                                is ScreenPageEvent.Phase -> {
                                    if (page.webView === view) {
                                        view.evaluateJavascript(ScreenPageScripts.setControl(!currentViewOnly), null)
                                        if (!currentViewOnly) view.evaluateJavascript(ScreenPageScripts.focus(), null)
                                    }
                                    currentOnPhase(event.kind)
                                }
                                ScreenPageEvent.CredentialsWanted -> if (page.webView === view) {
                                    view.evaluateJavascript(ScreenPageScripts.signInWithForm(), null)
                                }
                                ScreenPageEvent.Unlock, ScreenPageEvent.Forget, is ScreenPageEvent.CredentialsWorked -> Unit
                            }
                        },
                        ScreenPageBridge.NAME,
                    )
                    webViewClient = createPinnedHubWebViewClient(
                        allowedHubUrl = allowedHubUrl,
                        hubFingerprint = hubFingerprint,
                        bootstrap = bootstrap,
                        onPageFinishedCallback = { v, _ ->
                            val interactive = !currentViewOnly
                            v.evaluateJavascript(ScreenPageScripts.setControl(interactive), null)
                            if (interactive) v.evaluateJavascript(ScreenPageScripts.focus(), null)
                        },
                    )
                    page.attach(this)
                    tag = loadKey
                    loadUrl(bootstrap.bootstrapUrl)
                    onResume()
                    resumeTimers()
                }
            },
            update = { webView ->
                val reloading = webView.tag != loadKey
                if (reloading) {
                    webView.webViewClient = createPinnedHubWebViewClient(
                        allowedHubUrl = allowedHubUrl,
                        hubFingerprint = hubFingerprint,
                        bootstrap = bootstrap,
                        onPageFinishedCallback = { v, _ ->
                            val interactive = !currentViewOnly
                            v.evaluateJavascript(ScreenPageScripts.setControl(interactive), null)
                            if (interactive) v.evaluateJavascript(ScreenPageScripts.focus(), null)
                        },
                    )
                    webView.tag = loadKey
                    page.reloaded()
                    webView.loadUrl(bootstrap.bootstrapUrl)
                }
                page.applyControl(webView, on = !viewOnly, sendJs = !reloading)
            },
            onRelease = { webView ->
                page.detach(webView)
                webView.onPause()
                webView.removeJavascriptInterface(ScreenPageBridge.NAME)
                webView.stopLoading()
                webView.loadUrl("about:blank")
                webView.destroy()
            },
        )
    }
}

@Composable
private fun DemoRemoteScreenCanvas(
    target: RemoteScreenTarget,
) {
    val palette = LocalSpatialPalette.current
    Column(
        modifier = Modifier
            .fillMaxSize()
            .readingSurface(fill = palette.terminalSurface, radius = SpatialTokens.WindowRadius)
            .padding(SpatialTokens.CardInset),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
    ) {
        Column(
            modifier = Modifier
                .weight(1f)
                .fillMaxWidth()
                .readingSurface(fill = palette.canvasSurface)
                .padding(20.dp),
            verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
        ) {
            Text(
                text = target.machineName,
                style = spatialSubtitleStyle(),
                color = palette.terminalPrompt,
            )
            Text(
                text = stringResource(R.string.spacepro_remote_screen_demo_note),
                style = spatialBodyStyle(),
                color = palette.terminalText,
            )
            Text(
                text = stringResource(
                    if (target.viewOnly) R.string.spacepro_remote_screen_view_only
                    else R.string.spacepro_remote_screen_control,
                ),
                style = spatialMetaStyle(),
                color = palette.needsYouText,
            )
        }
    }
}
