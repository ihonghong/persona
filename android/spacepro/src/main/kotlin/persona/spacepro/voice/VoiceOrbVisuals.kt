package persona.spacepro.voice

import androidx.compose.ui.graphics.toArgb
import persona.spacepro.ui.SpatialAccents

/** sRGB colour with 0..1 channels, kept SDK-agnostic so JVM tests never load PICO engine classes. */
data class OrbColor(val r: Float, val g: Float, val b: Float, val a: Float = 1f) {
    /** Same hue with every colour channel multiplied by [factor] (alpha untouched), clamped to 0..1. */
    fun scaled(factor: Float): OrbColor =
        OrbColor((r * factor).coerceIn(0f, 1f), (g * factor).coerceIn(0f, 1f), (b * factor).coerceIn(0f, 1f), a)

    companion object {
        /** Opaque colour from a 0xRRGGBB value (an ARGB value's alpha is ignored). */
        fun rgb(hex: Int): OrbColor = OrbColor(
            r = ((hex shr 16) and 0xFF) / 255f,
            g = ((hex shr 8) and 0xFF) / 255f,
            b = (hex and 0xFF) / 255f,
        )

        val Black = OrbColor(0f, 0f, 0f)
    }
}

/** What a tween animates: the orb's uniform scale, the shell's emissive colour or the shell's opacity. */
enum class OrbTargetKind { Scale, EmissiveColor, Opacity }

enum class OrbRepeat { None, Restart, Reverse }

/**
 * One GPU tween the scene plays. Scalars are uniform scale factors or opacities (0..1); colours are for
 * [OrbTargetKind.EmissiveColor]. [repeatCount] is [INFINITE] or a finite number of extra cycles; it is ignored when
 * [repeat] is [OrbRepeat.None].
 */
data class OrbTween(
    val kind: OrbTargetKind,
    val fromScalar: Float? = null,
    val toScalar: Float? = null,
    val fromColor: OrbColor? = null,
    val toColor: OrbColor? = null,
    val durationSeconds: Float,
    val repeat: OrbRepeat,
    val repeatCount: Int = INFINITE,
    val easeInOut: Boolean = true,
) {
    val isInfinite: Boolean get() = repeat != OrbRepeat.None && repeatCount == INFINITE

    companion object {
        /** Same value as the engine's `SpatialAnimation.INFINITE`. */
        const val INFINITE = -1
    }
}

/** The entity an animation plays on: transform tweens and the spin drive the root, material tweens the shell. */
enum class OrbPart { Root, Shell }

/** One animation track the scene plays: a [OrbTween] or the root's endless spin. */
sealed interface OrbTrack {
    val part: OrbPart

    data class Tween(val tween: OrbTween) : OrbTrack {
        override val part: OrbPart get() = if (tween.kind == OrbTargetKind.Scale) OrbPart.Root else OrbPart.Shell
    }

    data class Spin(val degreesPerSecond: Float) : OrbTrack {
        override val part: OrbPart get() = OrbPart.Root
    }
}

/** Everything the 3D orb needs to draw one [VoiceOrbState]; equal states give equal visuals. */
data class OrbVisual(
    val coreRadiusMeters: Float,
    val shellRadiusMeters: Float,
    val coreColor: OrbColor,
    val shellColor: OrbColor,
    val shellEmissive: OrbColor,
    val shellOpacity: Float,
    val rootOpacity: Float,
    val lightColor: OrbColor,
    val lightIntensity: Float,
    val spinDegreesPerSecond: Float,
    val tweens: List<OrbTween>,
)

/**
 * The look of the volumetric voice orb per state, as plain data. `VoiceOrbScene` turns it into engine entities on
 * the headset; keeping the table here lets the JVM tests pin it. Colours come from `SpatialAccents`, drawn opaque. Sizes are metres
 * inside the `SpatialView` and still need tuning on a headset.
 */
object VoiceOrbVisuals {
    const val CORE_RADIUS_M = 0.045f
    const val SHELL_RADIUS_M = 0.075f

    /** Share of half the volume's smallest side the shell may fill, leaving room for the breathing scale. */
    private const val STAGE_FILL = 0.8f

    private val Blue = OrbColor.rgb(SpatialAccents.UnreadBlue.toArgb())
    private val DeepBlue = OrbColor.rgb(SpatialAccents.UserBlue.toArgb())
    private val Amber = OrbColor.rgb(SpatialAccents.AttentionAmber.toArgb())
    private val BrightAmber = OrbColor.rgb(SpatialAccents.HighlightAmber.toArgb())
    private val Green = OrbColor.rgb(SpatialAccents.WorkingGreen.toArgb())
    private val Red = OrbColor.rgb(SpatialAccents.DangerRed.toArgb())
    private val Grey = OrbColor.rgb(SpatialAccents.UnavailableGrey.toArgb())
    private val AmberGrey = OrbColor.rgb(SpatialAccents.UnavailableAmber.toArgb())

    /** Shell radius that fits a volume whose smallest side is [volumeMinSideMeters] (metres in, metres out). */
    fun shellRadius(volumeMinSideMeters: Float): Float =
        minOf(SHELL_RADIUS_M, volumeMinSideMeters.coerceAtLeast(0f) * 0.5f * STAGE_FILL)

    /**
     * How far the point light sits from the orb's centre on each of the up and forward axes. It must be outside the
     * shell at its largest breath: the shell culls back faces, so a light inside it lights nothing, and an off-axis
     * light is what makes the dispatch spin visible as a moving highlight.
     */
    fun lightOffsetMeters(shellRadiusMeters: Float): Float = shellRadiusMeters * LIGHT_OFFSET_FACTOR

    /**
     * The animation tracks of [visual], grouped by the entity they play on. The scene plays each group as one
     * resource (`AnimationResource.group`): a second `playAnimation` on the same entity would replace the first, so
     * Dispatching's one-shot shrink would be lost under its spin.
     */
    fun tracksByPart(visual: OrbVisual): Map<OrbPart, List<OrbTrack>> {
        val tracks = visual.tweens.map { OrbTrack.Tween(it) } +
            listOfNotNull(visual.spinDegreesPerSecond.takeIf { it > 0f }?.let { OrbTrack.Spin(it) })
        return tracks.groupBy { it.part }
    }

    /** Visual for [state]; [level] (0..1) widens the listening breath and is reserved for a live microphone level. */
    fun of(state: VoiceOrbState, level: Float = 0f): OrbVisual = when (state) {
        VoiceOrbState.Idle -> visual(
            core = Blue,
            shell = DeepBlue,
            emissive = Blue.scaled(0.3f),
            shellOpacity = 0.25f,
            lightIntensity = 0.6f,
            tweens = listOf(breathe(low = 0.97f, high = 1.03f, seconds = 2.4f)),
        )
        VoiceOrbState.Starting -> visual(
            core = Amber,
            shell = Amber,
            emissive = Amber.scaled(0.5f),
            shellOpacity = 0.45f,
            lightIntensity = 0.9f,
            tweens = listOf(breathe(low = 1.0f, high = 1.08f, seconds = 0.5f)),
        )
        is VoiceOrbState.Listening -> {
            val amplitude = 0.075f + 0.05f * level.coerceIn(0f, 1f)
            val breath = breathe(low = 1.025f - amplitude, high = 1.025f + amplitude, seconds = 0.9f)
            val ack = OrbTween(
                kind = OrbTargetKind.EmissiveColor,
                fromColor = Amber,
                toColor = BrightAmber,
                durationSeconds = 0.6f,
                repeat = OrbRepeat.Reverse,
            )
            visual(
                core = Amber,
                shell = Amber,
                emissive = Amber,
                shellOpacity = 0.55f,
                lightIntensity = 1.0f,
                tweens = if (state.partial.isBlank()) listOf(breath) else listOf(breath, ack),
            )
        }
        is VoiceOrbState.Dispatching -> visual(
            core = Green,
            shell = Green,
            emissive = Green.scaled(0.4f),
            shellOpacity = 0.5f,
            lightIntensity = 0.8f,
            spin = DISPATCH_SPIN_DPS,
            tweens = listOf(
                OrbTween(
                    kind = OrbTargetKind.Scale,
                    fromScalar = 1.0f,
                    toScalar = 0.9f,
                    durationSeconds = 0.3f,
                    repeat = OrbRepeat.None,
                    repeatCount = 0,
                ),
            ),
        )
        is VoiceOrbState.Unavailable -> visual(
            core = if (state.reason == VoiceOrbState.Reason.NotConnected) Grey else AmberGrey,
            shell = Grey,
            emissive = OrbColor.Black,
            shellOpacity = 0.15f,
            rootOpacity = 0.7f,
            lightIntensity = 0.2f,
            tweens = emptyList(),
        )
        is VoiceOrbState.Error -> visual(
            core = Red,
            shell = Red,
            emissive = Red.scaled(0.4f),
            shellOpacity = 0.35f,
            lightIntensity = 0.7f,
            tweens = listOf(
                OrbTween(
                    kind = OrbTargetKind.Scale,
                    fromScalar = 1.0f,
                    toScalar = 1.06f,
                    durationSeconds = 0.12f,
                    repeat = OrbRepeat.Reverse,
                    repeatCount = 2,
                ),
            ),
        )
    }

    /** Rotation in degrees (0 until 360) after [elapsedSeconds] at [degreesPerSecond]. */
    fun spinAngle(degreesPerSecond: Float, elapsedSeconds: Float): Float {
        val angle = (degreesPerSecond * elapsedSeconds) % FULL_TURN
        return if (angle < 0f) angle + FULL_TURN else angle
    }

    private const val FULL_TURN = 360f
    private const val DISPATCH_SPIN_DPS = 90f

    /** Per axis; with two axes the light is about 2.1 shell radii out, past the largest breath (about 1.15). */
    /** Strips continuous GPU spin and tween tracks while preserving static state colors for Reduce Motion. */
    fun withoutMotion(visual: OrbVisual): OrbVisual = visual.copy(
        spinDegreesPerSecond = 0f,
        tweens = emptyList(),
    )

    private const val LIGHT_OFFSET_FACTOR = 1.5f

    private fun breathe(low: Float, high: Float, seconds: Float) = OrbTween(
        kind = OrbTargetKind.Scale,
        fromScalar = low,
        toScalar = high,
        durationSeconds = seconds,
        repeat = OrbRepeat.Reverse,
    )

    private fun visual(
        core: OrbColor,
        shell: OrbColor,
        emissive: OrbColor,
        shellOpacity: Float,
        lightIntensity: Float,
        tweens: List<OrbTween>,
        rootOpacity: Float = 1f,
        spin: Float = 0f,
    ) = OrbVisual(
        coreRadiusMeters = CORE_RADIUS_M,
        shellRadiusMeters = SHELL_RADIUS_M,
        coreColor = core,
        shellColor = shell,
        shellEmissive = emissive,
        shellOpacity = shellOpacity,
        rootOpacity = rootOpacity,
        lightColor = core,
        lightIntensity = lightIntensity,
        spinDegreesPerSecond = spin,
        tweens = tweens,
    )
}
