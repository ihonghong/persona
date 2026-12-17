package persona.platform.phonetools.control.shell

import android.annotation.SuppressLint
import android.app.ActivityOptions
import android.content.ComponentName
import android.content.Context
import android.content.Intent
import android.hardware.display.DisplayManager
import android.hardware.display.VirtualDisplay
import android.os.Binder
import android.os.Build
import android.os.IBinder
import android.os.Parcel
import android.os.Process
import android.os.SystemClock
import android.util.Log
import android.view.Display
import android.view.InputDevice
import android.view.InputEvent
import android.view.KeyCharacterMap
import android.view.KeyEvent
import android.view.MotionEvent
import android.view.Surface
import java.lang.reflect.Method
import java.util.concurrent.Executors
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicInteger
import java.util.concurrent.atomic.AtomicReference
import kotlin.system.exitProcess

internal data class CreatedDisplayHandle(
    val displayId: Int,
    val release: () -> Unit,
)

/**
 * System-service operations backing [PhoneControlShellService]. Abstracted so unit tests can verify
 * caller-UID isolation, display ownership checks, validation, fallback, and cleanup deterministically.
 */
internal interface ShellDisplayBackend {
    fun createVirtualDisplay(
        label: String,
        width: Int,
        height: Int,
        dpi: Int,
        surface: Surface,
        flags: Int,
    ): CreatedDisplayHandle

    fun configureDisplay(displayId: Int, flags: Int)
    fun stopKeepAwake(displayId: Int)
    fun stopAllKeepAwake()
    fun isInUseOnMainScreen(packageName: String): Boolean
    fun startAppOnDisplay(displayId: Int, packageName: String): Int
    fun topTaskId(displayId: Int): Int
    fun topTaskPackage(displayId: Int): String?
    fun injectTap(displayId: Int, x: Int, y: Int): Boolean
    fun injectStroke(displayId: Int, xs: IntArray, ys: IntArray, times: LongArray): Boolean
    fun injectKey(displayId: Int, keyCode: Int): Boolean
    fun injectText(displayId: Int, text: String): Boolean
    fun moveTaskToDefaultDisplay(taskId: Int): Boolean
}

/**
 * Resident uid-2000 privileged shell service hosting background virtual display lifecycle,
 * targeted app launch, and scoped input injection strictly bound to displays owned by this service.
 */
internal class PhoneControlShellService(
    private val allowedUid: Int,
    private val callingUidProvider: () -> Int = { Binder.getCallingUid() },
    private val myUidProvider: () -> Int = { Process.myUid() },
    private val myPidProvider: () -> Int = { Process.myPid() },
    private val sdkIntProvider: () -> Int = { Build.VERSION.SDK_INT },
    private val backendFactory: () -> ShellDisplayBackend = { AndroidShellDisplayBackend() },
    private val onDestroyProcess: () -> Unit = { exitProcess(0) },
) : IPhoneControlShell.Stub() {

    private data class OwnedDisplay(
        val id: Int,
        val label: String,
        val release: () -> Unit,
    )

    private val backend: ShellDisplayBackend by lazy(backendFactory)
    private val displays = HashMap<Int, OwnedDisplay>()
    private val labelSequence = AtomicInteger(0)
    private val launchLock = Any()

    private fun checkCaller() {
        val caller = callingUidProvider()
        if (caller != allowedUid && caller != myUidProvider() && caller != ShellHandoff.SHELL_UID && caller != 0) {
            throw SecurityException("caller $caller is not allowed")
        }
    }

    public override fun onTransact(code: Int, data: Parcel, reply: Parcel?, flags: Int): Boolean {
        if (code >= FIRST_CALL_TRANSACTION && code <= LAST_CALL_TRANSACTION) {
            checkCaller()
        }
        return super.onTransact(code, data, reply, flags)
    }

    override fun identity(): IntArray {
        checkCaller()
        return intArrayOf(myUidProvider(), myPidProvider())
    }

    override fun capabilities(): String {
        checkCaller()
        val uid = myUidProvider()
        return listOf(
            CAPABILITY_SHELL_CHANNEL,
            CAPABILITY_VIRTUAL_DISPLAY,
            CAPABILITY_DISPLAY_INPUT,
            CAPABILITY_TASK_HANDOFF,
            "uid_$uid",
        ).joinToString(",")
    }

    override fun createDisplay(surface: Surface?, width: Int, height: Int, dpi: Int, label: String?): Int {
        checkCaller()
        if (surface == null || width <= 0 || height <= 0 || dpi <= 0) return -1
        val safeW = width.coerceIn(MIN_DISPLAY_EDGE, MAX_DISPLAY_WIDTH)
        val safeH = height.coerceIn(MIN_DISPLAY_EDGE, MAX_DISPLAY_HEIGHT)
        val safeDpi = dpi.coerceIn(MIN_DISPLAY_DPI, MAX_DISPLAY_DPI)
        val uniqueLabel = synchronized(displays) {
            sanitizeDisplayLabel(label, labelSequence.incrementAndGet(), displays.values.map { it.label }.toSet())
        }
        return try {
            createDisplayWithFlags(surface, safeW, safeH, safeDpi, uniqueLabel, trusted = true)
        } catch (t: Throwable) {
            if (!retryWithoutTrust(t)) {
                Log.e(TAG, "createDisplay failed", t)
                -1
            } else {
                Log.w(TAG, "createDisplay without trusted flags, retrying", t)
                try {
                    createDisplayWithFlags(surface, safeW, safeH, safeDpi, uniqueLabel, trusted = false)
                } catch (t2: Throwable) {
                    Log.e(TAG, "createDisplay fallback failed", t2)
                    -1
                }
            }
        }
    }

    private fun createDisplayWithFlags(
        surface: Surface,
        width: Int,
        height: Int,
        dpi: Int,
        label: String,
        trusted: Boolean,
    ): Int {
        val flags = displayFlags(sdkIntProvider(), trusted)
        val handle = backend.createVirtualDisplay(label, width, height, dpi, surface, flags)
        if (handle.displayId <= Display.DEFAULT_DISPLAY) {
            val _ = runCatching { handle.release() }
            return -1
        }
        val previous = synchronized(displays) {
            displays.put(handle.displayId, OwnedDisplay(handle.displayId, label, handle.release))
        }
        if (previous != null && previous.release !== handle.release) {
            val _ = runCatching { previous.release() }
        }
        val _ = runCatching { backend.configureDisplay(handle.displayId, flags) }
        return handle.displayId
    }

    override fun releaseDisplay(displayId: Int) {
        checkCaller()
        val removed = synchronized(displays) { displays.remove(displayId) } ?: return
        val _ = runCatching { backend.stopKeepAwake(displayId) }
        val _ = runCatching { removed.release() }
    }

    override fun startApp(displayId: Int, packageName: String?): Int {
        checkCaller()
        val pkg = packageName?.trim().orEmpty()
        if (pkg.isEmpty() || pkg.contains("://")) return START_ERROR
        return synchronized(launchLock) {
            if (!ownDisplay(displayId)) return@synchronized START_ERROR
            val inUseOnMain = runCatching { backend.isInUseOnMainScreen(pkg) }.getOrDefault(false)
            if (inUseOnMain) return@synchronized START_IN_USE_ON_MAIN
            runCatching { backend.startAppOnDisplay(displayId, pkg) }.getOrDefault(START_ERROR)
        }
    }

    override fun topTaskId(displayId: Int): Int {
        checkCaller()
        if (displayId != Display.DEFAULT_DISPLAY && !ownDisplay(displayId)) return -1
        return runCatching { backend.topTaskId(displayId) }.getOrDefault(-1)
    }

    override fun topTaskPackage(displayId: Int): String? {
        checkCaller()
        if (displayId != Display.DEFAULT_DISPLAY && !ownDisplay(displayId)) return null
        return runCatching { backend.topTaskPackage(displayId) }.getOrNull()
    }

    override fun injectTap(displayId: Int, x: Int, y: Int): Boolean {
        checkCaller()
        if (!ownDisplay(displayId) || x < 0 || y < 0) return false
        return runCatching { backend.injectTap(displayId, x, y) }.getOrDefault(false)
    }

    override fun injectStroke(displayId: Int, xs: IntArray?, ys: IntArray?, times: LongArray?): Boolean {
        checkCaller()
        if (!ownDisplay(displayId) || xs == null || ys == null || times == null) return false
        val n = times.size
        if (n < 2 || n > STROKE_MAX_POINTS || xs.size != n || ys.size != n || times[0] != 0L ||
            times.last() > STROKE_MAX_MS || (1 until n).any { times[it] < times[it - 1] }
        ) {
            return false
        }
        return runCatching { backend.injectStroke(displayId, xs, ys, times) }.getOrDefault(false)
    }

    override fun injectKey(displayId: Int, keyCode: Int): Boolean {
        checkCaller()
        // Owned virtual displays accept every allow-listed key. On the foreground default display
        // only KEYCODE_PASTE is accepted, and solely for the ledger-gated safe_paste path: it lets
        // a verified clip land in a self-drawn editor that exposes no accessibility node. All other
        // keys remain virtual-display-only.
        val displayAllowed = when {
            displayId == Display.DEFAULT_DISPLAY -> keyCode == KeyEvent.KEYCODE_PASTE
            else -> ownDisplay(displayId)
        }
        if (!displayAllowed || keyCode !in ALLOWED_KEYS) return false
        return runCatching { backend.injectKey(displayId, keyCode) }.getOrDefault(false)
    }

    override fun injectText(displayId: Int, text: String?): Boolean {
        checkCaller()
        if (!ownDisplay(displayId) || !isValidInjectText(text)) return false
        return runCatching { backend.injectText(displayId, text!!) }.getOrDefault(false)
    }

    override fun moveTaskToDefaultDisplay(displayId: Int): Boolean {
        checkCaller()
        if (!ownDisplay(displayId)) return false
        val taskId = runCatching { backend.topTaskId(displayId) }.getOrDefault(-1)
        if (taskId <= 0) return false
        return runCatching { backend.moveTaskToDefaultDisplay(taskId) }.getOrDefault(false)
    }

    override fun releaseAll() {
        checkCaller()
        val all = synchronized(displays) {
            displays.values.toList().also { displays.clear() }
        }
        if (all.isEmpty()) return
        val _ = runCatching { backend.stopAllKeepAwake() }
        all.forEach { entry ->
            val _ = runCatching { entry.release() }
        }
    }

    override fun destroy() {
        checkCaller()
        val _ = runCatching { releaseAll() }
        onDestroyProcess()
    }

    internal fun ownedDisplayCount(): Int = synchronized(displays) { displays.size }

    private fun ownDisplay(displayId: Int): Boolean =
        displayId > Display.DEFAULT_DISPLAY && synchronized(displays) { displayId in displays }

    companion object {
        private const val TAG = "PersonaShellSvc"
        const val CAPABILITY_SHELL_CHANNEL = "shell_channel"
        const val CAPABILITY_VIRTUAL_DISPLAY = "virtual_display"
        const val CAPABILITY_DISPLAY_INPUT = "display_input"
        const val CAPABILITY_TASK_HANDOFF = "task_handoff"

        const val START_OK = 0
        const val START_IN_USE_ON_MAIN = 1
        const val START_NOT_FOUND = 2
        const val START_ERROR = 3

        internal const val MIN_DISPLAY_EDGE = 320
        internal const val MAX_DISPLAY_WIDTH = 2160
        internal const val MAX_DISPLAY_HEIGHT = 3840
        internal const val MIN_DISPLAY_DPI = 120
        internal const val MAX_DISPLAY_DPI = 640
        internal const val STROKE_MAX_POINTS = 1_024
        internal const val STROKE_MAX_MS = 10_000L
        internal const val MAX_INJECT_TEXT_LENGTH = 512

        internal const val INJECT_MODE_ASYNC = 0
        internal const val INJECT_MODE_WAIT_FOR_RESULT = 1
        internal const val INJECT_MODE_WAIT_FOR_FINISH = 2

        internal const val FLAG_PUBLIC = 1 shl 0
        internal const val FLAG_OWN_CONTENT_ONLY = 1 shl 3
        internal const val FLAG_SUPPORTS_TOUCH = 1 shl 6
        internal const val FLAG_ROTATES_WITH_CONTENT = 1 shl 7
        internal const val FLAG_DESTROY_CONTENT_ON_REMOVAL = 1 shl 8
        internal const val FLAG_TRUSTED = 1 shl 10
        internal const val FLAG_OWN_DISPLAY_GROUP = 1 shl 11
        internal const val FLAG_ALWAYS_UNLOCKED = 1 shl 12
        internal const val FLAG_TOUCH_FEEDBACK_DISABLED = 1 shl 13
        internal const val FLAG_OWN_FOCUS = 1 shl 14
        internal const val FLAG_STEAL_TOP_FOCUS_DISABLED = 1 shl 16

        internal val ALLOWED_KEYS = setOf(
            KeyEvent.KEYCODE_BACK,
            KeyEvent.KEYCODE_ENTER,
            KeyEvent.KEYCODE_DEL,
            KeyEvent.KEYCODE_FORWARD_DEL,
            KeyEvent.KEYCODE_TAB,
            KeyEvent.KEYCODE_ESCAPE,
            KeyEvent.KEYCODE_SPACE,
            KeyEvent.KEYCODE_DPAD_UP,
            KeyEvent.KEYCODE_DPAD_DOWN,
            KeyEvent.KEYCODE_DPAD_LEFT,
            KeyEvent.KEYCODE_DPAD_RIGHT,
            KeyEvent.KEYCODE_DPAD_CENTER,
            // Used only by the ledger-gated safe_paste path (KEYCODE_PASTE on the focused field).
            KeyEvent.KEYCODE_PASTE,
        )

        fun parseCapabilities(raw: String?): Set<String> =
            raw.orEmpty()
                .split(',')
                .map(String::trim)
                .filter(String::isNotEmpty)
                .toSet()

        internal fun sanitizeDisplayLabel(raw: String?, sequence: Int, activeLabels: Set<String>): String {
            val cleaned = raw.orEmpty()
                .trim()
                .filter { it in 'a'..'z' || it in 'A'..'Z' || it in '0'..'9' || it == '-' || it == '_' }
                .take(40)
            val base = cleaned.ifEmpty { "persona-bg-vd-$sequence" }
            if (base !in activeLabels) return base
            return "$base-$sequence"
        }

        internal fun isValidInjectText(text: String?): Boolean {
            if (text.isNullOrEmpty() || text.length > MAX_INJECT_TEXT_LENGTH) return false
            return text.all { it in ' '..'~' }
        }

        internal fun escapeInputTextArg(text: String): String =
            text.replace(" ", "%s")

        internal fun displayFlags(sdk: Int, trusted: Boolean): Int {
            var flags = FLAG_PUBLIC or FLAG_OWN_CONTENT_ONLY or FLAG_SUPPORTS_TOUCH or
                FLAG_ROTATES_WITH_CONTENT or FLAG_DESTROY_CONTENT_ON_REMOVAL
            if (sdk >= Build.VERSION_CODES.TIRAMISU) {
                flags = flags or FLAG_TOUCH_FEEDBACK_DISABLED
                if (trusted) flags = flags or FLAG_TRUSTED or FLAG_OWN_DISPLAY_GROUP or FLAG_ALWAYS_UNLOCKED
            }
            if (sdk >= Build.VERSION_CODES.UPSIDE_DOWN_CAKE && trusted) {
                flags = flags or FLAG_OWN_FOCUS or FLAG_STEAL_TOP_FOCUS_DISABLED
            }
            return flags
        }

        internal fun injectMode(isKey: Boolean): Int =
            if (isKey) INJECT_MODE_WAIT_FOR_RESULT else INJECT_MODE_ASYNC

        internal fun retryWithoutTrust(t: Throwable): Boolean = t is SecurityException

        internal inline fun sendPair(down: () -> Boolean, up: () -> Boolean, fallback: () -> Boolean): Boolean {
            if (!down()) return fallback()
            return up() || up()
        }

        internal fun resolveTargetUid(
            sdkInt: Int,
            packageName: String?,
            userId: Int,
            uidLookup: (String, Int) -> Int,
        ): Int? = if (sdkInt < Build.VERSION_CODES.TIRAMISU || packageName == null) {
            null
        } else {
            uidLookup(packageName, userId).takeIf { it >= 0 }
        }
    }
}

@SuppressLint("PrivateApi")
private class AndroidShellDisplayBackend : ShellDisplayBackend {
    private val context: Context = ShellContext.create()

    @SuppressLint("PrivateApi")
    private val displayManager: DisplayManager =
        DisplayManager::class.java.getDeclaredConstructor(Context::class.java)
            .apply { isAccessible = true }
            .newInstance(context)

    private val taskManager: Any by lazy {
        Class.forName("android.app.ActivityTaskManager").getMethod("getService").invoke(null)!!
    }

    private val awake: DisplayAwake by lazy {
        val timer = Executors.newSingleThreadScheduledExecutor {
            Thread(it, "persona-vd-awake").apply { isDaemon = true }
        }
        DisplayAwake(::pokeDisplay) { r ->
            val future = timer.scheduleWithFixedDelay(r, 0, DisplayAwake.PERIOD_MS, TimeUnit.MILLISECONDS)
            return@DisplayAwake { val _ = future.cancel(false) }
        }
    }

    @get:SuppressLint("PrivateApi")
    private val userActivity: Pair<Any, Method>? by lazy {
        runCatching {
            val binder = Class.forName("android.os.ServiceManager").getMethod("getService", String::class.java)
                .invoke(null, "power") as IBinder
            val power = Class.forName("android.os.IPowerManager\$Stub")
                .getMethod("asInterface", IBinder::class.java)
                .invoke(null, binder)!!
            power to (DisplayAwake.userActivityMethod(power.javaClass) ?: error("no per-display userActivity"))
        }.onFailure { Log.w(TAG, "display keep-awake unavailable: ${it.message}") }.getOrNull()
    }

    override fun createVirtualDisplay(
        label: String,
        width: Int,
        height: Int,
        dpi: Int,
        surface: Surface,
        flags: Int,
    ): CreatedDisplayHandle {
        val vd: VirtualDisplay = displayManager.createVirtualDisplay(label, width, height, dpi, surface, flags)
        return CreatedDisplayHandle(displayId = vd.display.displayId, release = { vd.release() })
    }

    override fun configureDisplay(displayId: Int, flags: Int) {
        setFullscreenWindowingMode(displayId)
        setImePolicy(displayId)
        if (DisplayAwake.needed(flags, PhoneControlShellService.FLAG_OWN_DISPLAY_GROUP, displayGroup(displayId))) {
            awake.start(displayId)
        }
    }

    override fun stopKeepAwake(displayId: Int) {
        awake.stop(displayId)
    }

    override fun stopAllKeepAwake() {
        awake.stopAll()
    }

    override fun isInUseOnMainScreen(packageName: String): Boolean {
        val visibleField = runCatching { TASK_INFO.getField("isVisible") }.getOrNull()
        return tasksOn(Display.DEFAULT_DISPLAY).withIndex().any { (index, task) ->
            val pkgs = packagesOf(task)
            packageName in pkgs && (visibleField?.getBoolean(task) ?: (index == 0))
        }
    }

    override fun startAppOnDisplay(displayId: Int, packageName: String): Int {
        val intent = context.packageManager.getLaunchIntentForPackage(packageName)
            ?: return PhoneControlShellService.START_NOT_FOUND
        val _ = intent.addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)
        val options = ActivityOptions.makeBasic().setLaunchDisplayId(displayId).toBundle()
        val ok = try {
            val start = taskManager.javaClass.methods.first {
                it.name == "startActivityAsUser" && it.parameterTypes.size == 12
            }
            val result = start.invoke(
                taskManager,
                null,
                ShellContext.SHELL_PACKAGE,
                null,
                intent,
                null,
                null,
                null,
                0,
                0,
                null,
                options,
                USER_CURRENT,
            ) as Int
            if (result < 0) Log.w(TAG, "startActivityAsUser($packageName) -> $result")
            result >= 0
        } catch (t: Throwable) {
            Log.w(TAG, "startActivityAsUser unavailable, falling back to am start", t)
            val component = intent.component?.flattenToShortString()
                ?: return PhoneControlShellService.START_NOT_FOUND
            exec("am", "start", "--display", "$displayId", "-n", component) == 0
        }
        return if (ok) PhoneControlShellService.START_OK else PhoneControlShellService.START_ERROR
    }

    override fun topTaskId(displayId: Int): Int =
        tasksOn(displayId).firstOrNull()?.let { TASK_INFO.getField("taskId").getInt(it) } ?: -1

    override fun topTaskPackage(displayId: Int): String? =
        tasksOn(displayId).firstOrNull()?.let { task ->
            listOf("topActivity", "baseActivity").firstNotNullOfOrNull { field ->
                (TASK_INFO.getField(field).get(task) as? ComponentName)?.packageName
            }
        }

    override fun injectTap(displayId: Int, x: Int, y: Int): Boolean {
        val now = SystemClock.uptimeMillis()
        val down = MotionEvent.obtain(now, now, MotionEvent.ACTION_DOWN, x.toFloat(), y.toFloat(), 0)
        val up = MotionEvent.obtain(now, now + TAP_MS, MotionEvent.ACTION_UP, x.toFloat(), y.toFloat(), 0)
        return try {
            down.source = InputDevice.SOURCE_TOUCHSCREEN
            up.source = InputDevice.SOURCE_TOUCHSCREEN
            PhoneControlShellService.sendPair({ inject(down, displayId) }, { inject(up, displayId) }) {
                exec("input", "-d", "$displayId", "tap", "$x", "$y") == 0
            }
        } finally {
            down.recycle()
            up.recycle()
        }
    }

    override fun injectStroke(displayId: Int, xs: IntArray, ys: IntArray, times: LongArray): Boolean {
        val n = times.size
        val down = SystemClock.uptimeMillis()
        fun makeEvent(i: Int, action: Int): MotionEvent {
            val props = MotionEvent.PointerProperties().apply {
                id = 0
                toolType = MotionEvent.TOOL_TYPE_FINGER
            }
            val coords = MotionEvent.PointerCoords().apply {
                x = xs[i].toFloat()
                y = ys[i].toFloat()
                pressure = 1f
                size = 1f
            }
            return MotionEvent.obtain(
                down,
                down + times[i],
                action,
                1,
                arrayOf(props),
                arrayOf(coords),
                0,
                0,
                1f,
                1f,
                0,
                0,
                InputDevice.SOURCE_TOUCHSCREEN,
                0,
            )
        }
        fun send(i: Int, action: Int): Boolean {
            val wait = down + times[i] - SystemClock.uptimeMillis()
            if (wait > 0) SystemClock.sleep(wait)
            val event = makeEvent(i, action)
            return try {
                inject(event, displayId)
            } finally {
                event.recycle()
            }
        }
        if (!send(0, MotionEvent.ACTION_DOWN)) return false
        for (i in 1 until n) {
            val _ = send(i, MotionEvent.ACTION_MOVE)
        }
        return send(n - 1, MotionEvent.ACTION_UP) || send(n - 1, MotionEvent.ACTION_UP)
    }

    override fun injectKey(displayId: Int, keyCode: Int): Boolean {
        val now = SystemClock.uptimeMillis()
        val down = KeyEvent(
            now,
            now,
            KeyEvent.ACTION_DOWN,
            keyCode,
            0,
            0,
            VIRTUAL_KEYBOARD,
            0,
            0,
            InputDevice.SOURCE_KEYBOARD,
        )
        val up = KeyEvent.changeAction(down, KeyEvent.ACTION_UP)
        val uid = topTaskUid(displayId)
        return if (uid != null) {
            PhoneControlShellService.sendPair({ injectTo(down, displayId, uid) }, { injectTo(up, displayId, uid) }) {
                PhoneControlShellService.sendPair({ inject(down, displayId) }, { inject(up, displayId) }) {
                    exec("input", "-d", "$displayId", "keyevent", "$keyCode") == 0
                }
            }
        } else {
            PhoneControlShellService.sendPair({ inject(down, displayId) }, { inject(up, displayId) }) {
                exec("input", "-d", "$displayId", "keyevent", "$keyCode") == 0
            }
        }
    }

    override fun injectText(displayId: Int, text: String): Boolean {
        val keyMap = runCatching { KeyCharacterMap.load(KeyCharacterMap.VIRTUAL_KEYBOARD) }.getOrNull()
        val events = keyMap?.getEvents(text.toCharArray())
        if (events != null && events.isNotEmpty()) {
            val uid = topTaskUid(displayId)
            val injectedAll = events.all { ev ->
                val ok = if (uid != null) {
                    injectTo(ev, displayId, uid) || inject(ev, displayId)
                } else {
                    inject(ev, displayId)
                }
                ok
            }
            if (injectedAll) return true
        }
        return exec("input", "-d", "$displayId", "text", PhoneControlShellService.escapeInputTextArg(text)) == 0
    }

    override fun moveTaskToDefaultDisplay(taskId: Int): Boolean {
        if (taskId <= 0) return false
        val moved = try {
            val _ = taskManager.javaClass
                .getMethod("moveRootTaskToDisplay", Int::class.java, Int::class.java)
                .invoke(taskManager, taskId, Display.DEFAULT_DISPLAY)
            true
        } catch (t: Throwable) {
            Log.w(TAG, "moveRootTaskToDisplay unavailable, falling back to am", t)
            exec("am", "display", "move-stack", "$taskId", "${Display.DEFAULT_DISPLAY}") == 0
        }
        if (moved) {
            val _ = runCatching {
                val _ = taskManager.javaClass
                    .getMethod("moveTaskToFront", Int::class.java, Int::class.java)
                    .invoke(taskManager, taskId, 0)
            }
        }
        return moved
    }

    private fun pokeDisplay(displayId: Int): Boolean {
        val (power, method) = userActivity ?: return false
        return try {
            val _ = method.invoke(power, displayId, SystemClock.uptimeMillis(), DisplayAwake.EVENT_TOUCH, 0)
            true
        } catch (t: Throwable) {
            Log.w(TAG, "userActivity failed, display keep-awake off", t)
            false
        }
    }

    @SuppressLint("PrivateApi")
    private fun displayGroup(displayId: Int): Int? = runCatching {
        val global = Class.forName("android.hardware.display.DisplayManagerGlobal")
            .getMethod("getInstance")
            .invoke(null)!!
        val info = global.javaClass.getMethod("getDisplayInfo", Int::class.java).invoke(global, displayId)!!
        info.javaClass.getField("displayGroupId").getInt(info)
    }.getOrNull()

    @SuppressLint("PrivateApi")
    private fun setFullscreenWindowingMode(displayId: Int) {
        val _ = runCatching {
            val wm = Class.forName("android.view.WindowManagerGlobal")
                .getMethod("getWindowManagerService")
                .invoke(null)!!
            val _ = wm.javaClass.getMethod("setWindowingMode", Int::class.java, Int::class.java)
                .invoke(wm, displayId, 1)
        }.onFailure {
            Log.w(TAG, "setWindowingMode failed, falling back to wm", it)
            val _ = exec("wm", "set-display-windowing-mode", "-d", "$displayId", "1")
        }
    }

    @SuppressLint("PrivateApi")
    private fun setImePolicy(displayId: Int) {
        val _ = runCatching {
            val wm = Class.forName("android.view.WindowManagerGlobal")
                .getMethod("getWindowManagerService")
                .invoke(null)!!
            val _ = wm.javaClass.getMethod("setDisplayImePolicy", Int::class.java, Int::class.java)
                .invoke(wm, displayId, IME_POLICY_LOCAL)
        }.onFailure { Log.w(TAG, "setDisplayImePolicy failed", it) }
    }

    private fun packagesOf(task: Any): List<String> = listOf("topActivity", "baseActivity").mapNotNull { field ->
        runCatching { (TASK_INFO.getField(field).get(task) as? ComponentName)?.packageName }.getOrNull()
    }

    private fun tasksOn(displayId: Int): List<Any> {
        val methods = taskManager.javaClass.methods.filter { it.name == "getTasks" }
        val withDisplay = methods.firstOrNull { it.parameterTypes.size == 4 }
        val tasks = if (withDisplay != null) {
            withDisplay.invoke(taskManager, MAX_TASKS, false, false, displayId)
        } else {
            methods.first { it.parameterTypes.size == 3 }.invoke(taskManager, MAX_TASKS, false, false)
        } as List<*>
        val displayField = TASK_INFO.getField("displayId")
        return tasks.filterNotNull().filter { displayField.getInt(it) == displayId }
    }

    @SuppressLint("DiscouragedPrivateApi")
    private fun topTaskUid(displayId: Int): Int? = try {
        val task = tasksOn(displayId).firstOrNull() ?: return null
        val top = TASK_INFO.getField("topActivity").get(task) as? ComponentName
        val packageName = top?.packageName ?: return null
        val userId = TASK_INFO.getField("userId").getInt(task)
        PhoneControlShellService.resolveTargetUid(Build.VERSION.SDK_INT, packageName, userId) { pkg, user ->
            val pm = context.packageManager
            pm.javaClass.getMethod("getPackageUidAsUser", String::class.java, Int::class.java, Int::class.java)
                .invoke(pm, pkg, 0, user) as Int
        }
    } catch (t: Throwable) {
        Log.w(TAG, "topTaskUid failed on display $displayId", t)
        null
    }

    @SuppressLint("PrivateApi")
    private fun inject(event: InputEvent, displayId: Int): Boolean = try {
        val _ = event.javaClass.getMethod("setDisplayId", Int::class.java).invoke(event, displayId)
        val manager = inputManager()
        manager.javaClass.getMethod("injectInputEvent", InputEvent::class.java, Int::class.java)
            .invoke(manager, event, PhoneControlShellService.injectMode(event is KeyEvent)) as Boolean
    } catch (t: Throwable) {
        Log.w(TAG, "injectInputEvent failed", t)
        false
    }

    @SuppressLint("PrivateApi")
    private fun injectTo(event: InputEvent, displayId: Int, targetUid: Int): Boolean = try {
        val _ = event.javaClass.getMethod("setDisplayId", Int::class.java).invoke(event, displayId)
        val manager = inputManager()
        manager.javaClass.getMethod("injectInputEvent", InputEvent::class.java, Int::class.java, Int::class.java)
            .invoke(manager, event, PhoneControlShellService.INJECT_MODE_WAIT_FOR_FINISH, targetUid) as Boolean
    } catch (t: Throwable) {
        Log.w(TAG, "targeted injectInputEvent failed: ${(t.cause ?: t).javaClass.simpleName}")
        false
    }

    @SuppressLint("PrivateApi")
    private fun inputManager(): Any = runCatching {
        Class.forName("android.hardware.input.InputManagerGlobal").getMethod("getInstance").invoke(null)
    }.getOrNull() ?: Class.forName("android.hardware.input.InputManager").getMethod("getInstance").invoke(null)!!

    private fun exec(vararg cmd: String): Int {
        val p = try {
            ProcessBuilder(*cmd).redirectErrorStream(true).start()
        } catch (t: Throwable) {
            Log.w(TAG, "exec ${cmd.joinToString(" ")} failed", t)
            return -1
        }
        val out = AtomicReference("")
        val reader = Thread { out.set(runCatching { p.inputStream.bufferedReader().readText() }.getOrDefault("")) }
            .apply { isDaemon = true; start() }
        if (!p.waitFor(CMD_TIMEOUT_S, TimeUnit.SECONDS)) {
            val _ = p.destroyForcibly()
            return -1
        }
        reader.join(1_000L)
        return p.exitValue()
    }

    private companion object {
        const val TAG = "PersonaShellSvc"
        const val MAX_TASKS = 100
        const val TAP_MS = 50L
        const val CMD_TIMEOUT_S = 10L
        const val IME_POLICY_LOCAL = 0
        const val VIRTUAL_KEYBOARD = -1
        const val USER_CURRENT = -2
        val TASK_INFO: Class<*> by lazy { Class.forName("android.app.TaskInfo") }
    }
}
