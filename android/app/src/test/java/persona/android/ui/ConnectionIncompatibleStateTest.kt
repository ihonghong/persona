package persona.android.ui

import androidx.compose.ui.test.junit4.createComposeRule
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.rules.RuleChain
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.android.di.shouldCancelReconciliation
import persona.core.contracts.api.ConnectionState
import persona.core.designsystem.Ambience

@RunWith(AndroidJUnit4::class)
@Config(application = android.app.Application::class, sdk = [35], qualifiers = "zh")
class ConnectionIncompatibleStateTest {
    private val rule = createComposeRule()
    @get:Rule val host = RuleChain.outerRule(ComponentActivityHostRule()).around(rule)

    @Test
    fun incompatibleConnectionStatesRenderDistinctTitlesWithoutConnecting() {
        var appTooOldTitle: String? = null
        var hubTooOldTitle: String? = null
        var connectingTitle: String? = null
        rule.setContent {
            appTooOldTitle = ConnectionState.AppTooOld.title()
            hubTooOldTitle = ConnectionState.HubTooOld.title()
            connectingTitle = ConnectionState.Connecting.title()
        }
        rule.waitForIdle()
        assertEquals("需要更新 App", appTooOldTitle)
        assertEquals("需要更新服务器", hubTooOldTitle)
        assertTrue(connectingTitle != appTooOldTitle && connectingTitle != hubTooOldTitle)
    }

    @Test
    fun incompatibleConnectionStatesTriggerAlertAmbienceAndCancelReconciliation() {
        assertEquals(Ambience.Alert, shellAmbience(ConnectionState.AppTooOld, needsYouCount = 0, working = false))
        assertEquals(Ambience.Alert, shellAmbience(ConnectionState.HubTooOld, needsYouCount = 0, working = false))
        assertEquals(Ambience.Calm, shellAmbience(ConnectionState.Connecting, needsYouCount = 0, working = false))
        assertEquals(Ambience.Calm, shellAmbience(ConnectionState.Online, needsYouCount = 0, working = false))

        assertTrue(shouldCancelReconciliation(ConnectionState.AppTooOld))
        assertTrue(shouldCancelReconciliation(ConnectionState.HubTooOld))
        assertFalse(shouldCancelReconciliation(ConnectionState.Online))
        assertFalse(shouldCancelReconciliation(ConnectionState.Connecting))
        assertFalse(shouldCancelReconciliation(ConnectionState.Updating))
    }
}
