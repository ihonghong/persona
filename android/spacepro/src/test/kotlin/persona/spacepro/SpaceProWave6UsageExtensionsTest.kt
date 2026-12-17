package persona.spacepro

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.api.HubExtension
import persona.core.contracts.api.UsageDay
import persona.spacepro.state.HubWebDestination
import persona.spacepro.state.SpatialParityCodecs
import persona.spacepro.state.TokenUsageSummary
import persona.spacepro.ui.ExtensionStatusTone
import persona.spacepro.ui.ExtensionsWorkbenchFilter
import persona.spacepro.ui.NativeSpatialWorkbenchDestinations
import persona.spacepro.ui.SpatialUsageExtensionsModel
import persona.spacepro.ui.UsageWorkbenchRange
import java.time.LocalDate
import kotlin.random.Random

class SpaceProWave6UsageExtensionsTest {

    @Test
    fun nativeSpatialWorkbenchesIncludeTokenUsageAndExtensions() {
        assertTrue(HubWebDestination.TokenUsage in NativeSpatialWorkbenchDestinations)
        assertTrue(HubWebDestination.Extensions in NativeSpatialWorkbenchDestinations)
        assertTrue(HubWebDestination.Inbox in NativeSpatialWorkbenchDestinations)
        assertTrue(HubWebDestination.Todos in NativeSpatialWorkbenchDestinations)
        assertTrue(HubWebDestination.Machines in NativeSpatialWorkbenchDestinations)
    }

    @Test
    fun summarizeUsageComputesBoundedMetricsAndSharesAcrossAllRanges() {
        val demo = SpatialParityCodecs.demoTokenUsage(LocalDate.of(2026, 12, 17))
        assertEquals(14, demo.recentDays.size)
        assertTrue(demo.todayTokens > 0L)
        assertTrue(demo.last7DaysTokens >= demo.todayTokens)
        assertTrue(demo.last30DaysTokens >= demo.last7DaysTokens)

        val vm7 = SpatialUsageExtensionsModel.summarizeUsage(demo, UsageWorkbenchRange.Days7)
        assertEquals(7, vm7.dailyBars.size)
        assertEquals(demo.last7DaysTokens, vm7.totalTokens)
        assertTrue(vm7.cacheHitPercent in 0..100)
        assertTrue(vm7.dailyBars.all { it.fraction in 0f..1f })
        assertTrue(vm7.dailyBars.any { it.fraction == 1f })
        assertEquals(2, vm7.machineShares.size)
        assertEquals(2, vm7.agentShares.size)
        assertTrue(vm7.machineShares[0].totalTokens >= vm7.machineShares[1].totalTokens)

        val vm30 = SpatialUsageExtensionsModel.summarizeUsage(demo, UsageWorkbenchRange.Days30)
        assertEquals(14, vm30.dailyBars.size)
        assertEquals(demo.last30DaysTokens, vm30.totalTokens)

        val vmProj = SpatialUsageExtensionsModel.summarizeUsage(demo, UsageWorkbenchRange.Projects)
        assertEquals(2, vmProj.projectShares.size)
        assertEquals("nwverse/persona", vmProj.projectShares[0].label)
        assertEquals(64, vmProj.projectShares[0].percent)
    }

    @Test
    fun summarizeUsageHandlesEmptyAndNegativeCorruptValuesWithoutNaNOrDivisionByZero() {
        val empty = SpatialUsageExtensionsModel.summarizeUsage(TokenUsageSummary(), UsageWorkbenchRange.Days7)
        assertEquals(0L, empty.totalTokens)
        assertEquals(0, empty.cacheHitPercent)
        assertTrue(empty.dailyBars.isEmpty())

        val rng = Random(2026121706L)
        repeat(60) {
            val days = List(rng.nextInt(0, 35)) { idx ->
                UsageDay(
                    date = "2026-12-${(idx % 28) + 1}",
                    input = rng.nextLong(-50L, 100_000L),
                    cacheWrite = rng.nextLong(-50L, 50_000L),
                    cacheRead = rng.nextLong(-50L, 200_000L),
                    output = rng.nextLong(-50L, 40_000L),
                    requests = rng.nextInt(-5, 200),
                )
            }
            val summary = SpatialParityCodecs.summarizeTokenUsage(days)
            UsageWorkbenchRange.entries.forEach { range ->
                val vm = SpatialUsageExtensionsModel.summarizeUsage(summary, range)
                assertTrue(vm.totalTokens >= 0L)
                assertTrue(vm.totalRequests >= 0)
                assertTrue(vm.cacheHitPercent in 0..100)
                assertTrue(vm.dailyBars.all { it.fraction.isFinite() && it.fraction in 0f..1f })
            }
        }
    }

    @Test
    fun filterExtensionsOrdersBySeverityAndFiltersActiveVsInactive() {
        val exts = listOf(
            HubExtension(id = "z-disabled", name = "Zebra", status = "disabled", enabled = false),
            HubExtension(id = "a-running", name = "Alpha", status = "running", enabled = true),
            HubExtension(id = "b-setup", name = "Beta", status = "needs_setup", enabled = true),
            HubExtension(id = "c-error", name = "Gamma", status = "error", enabled = true),
            HubExtension(id = "d-stopped", name = "Delta", status = "stopped", enabled = false),
        )

        val all = SpatialUsageExtensionsModel.filterExtensions(exts, ExtensionsWorkbenchFilter.All)
        assertEquals(listOf("c-error", "b-setup", "a-running", "d-stopped", "z-disabled"), all.map { it.id })

        val active = SpatialUsageExtensionsModel.filterExtensions(exts, ExtensionsWorkbenchFilter.Active)
        assertEquals(listOf("a-running"), active.map { it.id })

        val inactive = SpatialUsageExtensionsModel.filterExtensions(exts, ExtensionsWorkbenchFilter.Inactive)
        assertEquals(listOf("c-error", "b-setup", "d-stopped", "z-disabled"), inactive.map { it.id })

        assertEquals(ExtensionStatusTone.Healthy, SpatialUsageExtensionsModel.extensionStatusTone("running"))
        assertEquals(ExtensionStatusTone.Warning, SpatialUsageExtensionsModel.extensionStatusTone("needs_setup"))
        assertEquals(ExtensionStatusTone.Danger, SpatialUsageExtensionsModel.extensionStatusTone("error"))
        assertEquals(ExtensionStatusTone.Muted, SpatialUsageExtensionsModel.extensionStatusTone("disabled"))
        assertFalse(SpatialUsageExtensionsModel.isExtensionActive(HubExtension(id = "x", status = "error", enabled = true)))

        val demoExts = SpatialParityCodecs.demoExtensions()
        val demoSubs = SpatialParityCodecs.demoSubscriptions()
        assertEquals(4, demoExts.size)
        assertEquals(2, demoSubs.size)
    }
}
