package persona.android.ui

import android.app.Application
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Rule
import org.junit.Test
import org.junit.rules.RuleChain
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.api.ExtensionUiPlace
import persona.core.designsystem.JHue
import persona.core.designsystem.PersonaTheme
import persona.core.navigation.ExtensionUiRoute
import persona.core.navigation.LarkMessagesRoute
import persona.core.navigation.MachinesRoute

@RunWith(AndroidJUnit4::class)
@Config(application = Application::class, sdk = [35])
class ShellSidebarIconColorTest {
    private val rule = createComposeRule()
    @get:Rule val host = RuleChain.outerRule(ComponentActivityHostRule()).around(rule)

    @Test fun shellTopNavigationPagesPropagatesExtensionIconColorAndIgnoresInvalidValues() {
        var result: List<ShellSidebarPage> = emptyList()
        val places = listOf(
            ExtensionUiPlace("example-garden", "garden", "Garden", "nav_page", icon = "calendar", iconColor = "green"),
            ExtensionUiPlace("example-alert", "alert", "Alert", "nav_page", icon = "bell", iconColor = "RED"),
            ExtensionUiPlace("example-notes", "notes", "Notes", "nav_page", icon = "list"),
            ExtensionUiPlace("example-odd", "odd", "Odd", "nav_page", icon = "chart", iconColor = "brown"),
        )
        rule.setContent {
            PersonaTheme(reduceMotion = true) {
                result = ShellTopNavigationPages(
                    starredState = null,
                    showLarkMessages = true,
                    merged = false,
                    hasMetrics = true,
                    extensionPages = places,
                )
            }
        }
        rule.waitForIdle()
        assertEquals(listOf(LarkMessagesRoute, MachinesRoute) + places.map { ExtensionUiRoute(it.extension, it.id, it.title) },
            result.map { it.destination })
        val byKey = result.associate { it.item.key to it.item }
        assertNull(byKey.getValue("messages").iconHue)
        assertNull(byKey.getValue("machines").iconHue)
        assertEquals(JHue.Green, byKey.getValue("extension:example-garden/garden").iconHue)
        assertEquals(JHue.Red, byKey.getValue("extension:example-alert/alert").iconHue)
        assertNull(byKey.getValue("extension:example-notes/notes").iconHue)
        assertNull(byKey.getValue("extension:example-odd/odd").iconHue)
    }
}
