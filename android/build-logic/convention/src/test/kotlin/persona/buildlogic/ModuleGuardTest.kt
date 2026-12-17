package persona.buildlogic

import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

class ModuleGuardTest {
    @Test fun aCoreOrFeatureProjectOnAModuleFails() {
        for (from in listOf(":core:data", ":core:moduleapi", ":feature:assistant", ":platform:notify", ":module:other")) {
            val violations = ModuleGuard.violations(listOf(from to ":module:voice"), emptyMap())
            assertEquals(listOf("$from -> :module:voice"), violations)
            assertEquals(listOf("new violation: $from -> :module:voice"), ModuleGuard.check(violations, emptySet()))
        }
    }

    @Test fun theAppMayDependOnAModuleButNameItsCodeOnlyInModulesKt() {
        assertNull(ModuleGuard.rule(":app", ":module:voice"))
        val sources = mapOf(
            ":app/src/main/java/persona/android/Modules.kt" to "import persona.module.voice.VoiceModule",
            ":app/src/main/java/persona/android/ui/Root.kt" to "persona.module.voice.rememberVoiceExtension()",
            ":app/src/main/java/persona/android/ui/Shell.kt" to "import persona.core.moduleapi.PersonaModule",
        )
        assertEquals(listOf(":app/src/main/java/persona/android/ui/Root.kt -> persona.module"),
            ModuleGuard.violations(listOf(":app" to ":module:voice"), sources))
    }

    @Test fun coreStaysBelowFeaturesPlatformAndTheApp() {
        assertEquals(listOf(":core:data -> :app", ":core:data -> :feature:inbox", ":core:data -> :platform:notify"),
            ModuleGuard.violations(listOf(":core:data" to ":feature:inbox", ":core:data" to ":platform:notify",
                ":core:data" to ":app", ":core:data" to ":core:hub", ":feature:chat" to ":feature:files",
                ":module:voice" to ":core:moduleapi"), emptyMap()))
    }

    @Test fun onlyTheAppWiresSettingsToChat() {
        val edges = listOf(":app" to ":feature:settings", ":app" to ":feature:chat",
            ":feature:settings" to ":core:contracts", ":feature:settings" to ":feature:chat")
        assertEquals(listOf(":feature:settings -> :feature:chat"), ModuleGuard.violations(edges, emptyMap()))
    }

    @Test fun onlyHomeFeaturesMayEmbedChatAndNoPageOwnsTheAppShell() {
        for (from in listOf(":module:voice", ":feature:files", ":feature:settings", ":feature:new")) {
            for (host in listOf(":app", ":feature:assistant", ":feature:agents", ":feature:chat")) {
                val violations = ModuleGuard.violations(listOf(from to host), emptyMap())
                assertEquals(listOf("new violation: $from -> $host"), ModuleGuard.check(violations, emptySet()))
            }
            assertNull(ModuleGuard.rule(from, ":core:contracts"))
            assertNull(ModuleGuard.rule(from, ":core:moduleapi"))
        }
        assertNull(ModuleGuard.rule(":feature:assistant", ":feature:chat"))
        assertNull(ModuleGuard.rule(":feature:agents", ":feature:chat"))
    }

    @Test fun transitiveImportsAndQualifiedCallsCannotReachShellHosts() {
        val module = ":module:voice/src/main/java/Entry.java"
        val page = ":feature:files/src/debug/kotlin/Page.kt"
        val home = ":feature:agents/src/main/kotlin/Page.kt"
        val sources = mapOf(
            module to "import static persona.android.ui.ShellChatKt.ShellChat;",
            page to "import persona.feature.chat.*\nimport persona.android.ui.ShellHost as Host\n" +
                "fun render() = persona.feature. /* shared */ assistant.AssistantDrawer()",
            home to "import persona.feature.chat.ChatScreen as Page\nfun menu() = persona.feature.chat.MessageMenuSheet()",
        )
        assertEquals(listOf(
            "$home -> persona.feature.chat.ChatScreen", "$home -> persona.feature.chat.MessageMenuSheet",
            "$page -> persona.android.ui.ShellHost", "$page -> persona.feature.assistant.AssistantDrawer",
            "$page -> persona.feature.chat.*", "$module -> persona.android.ui.ShellChatKt",
        ), ModuleGuard.violations(emptyList(), emptyMap(), sources))
    }

    @Test fun contractsStyleAndCopyDoNotIntroduceShellEdges() {
        val sources = mapOf(
            ":module:voice/src/main/kotlin/Entry.kt" to "import persona.core.moduleapi.ModuleNavContext",
            ":feature:files/src/main/kotlin/Page.kt" to """
                import persona.core.contracts.SessionKey
                /* import persona.feature.chat.ChatScreen */
                // persona.android.ui.ShellChat()
                fun label() = Text("persona.android.ui.ShellHost", color = PersonaTheme.palette.ink)
            """,
            ":feature:assistant/src/main/kotlin/AssistantScreen.kt" to "import persona.feature.chat.LargeWindowComposer",
            ":feature:agents/src/main/kotlin/AgentsOverlays.kt" to "persona.feature.chat.ChatDestination(route, navigator)",
        )
        assertTrue(ModuleGuard.violations(emptyList(), emptyMap(), sources).isEmpty())
    }

    @Test fun theBaselineOnlyShrinks() {
        val baseline = ModuleGuard.baseline("# known\n\n:core:data -> :feature:inbox\n")
        assertEquals(setOf(":core:data -> :feature:inbox"), baseline)
        assertTrue(ModuleGuard.check(listOf(":core:data -> :feature:inbox"), baseline).isEmpty())
        // Fixed: the line has to go, so it cannot come back unnoticed.
        assertEquals(listOf("fixed, delete it from the baseline: :core:data -> :feature:inbox"), ModuleGuard.check(emptyList(), baseline))
    }
}
