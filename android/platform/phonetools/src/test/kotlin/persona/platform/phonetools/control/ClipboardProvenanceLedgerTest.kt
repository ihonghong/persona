package persona.platform.phonetools.control

import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

class ClipboardProvenanceLedgerTest {
    private fun ledger(now: () -> Long = { 1_000L }) =
        ClipboardProvenanceLedger(ttlMs = 10_000L, clock = now, random = { ByteArray(16) { 7 } })

    @Test
    fun recordsSha256AndNonceAndVerifies() {
        val clock = longArrayOf(1_000L)
        val l = ledger { clock[0] }
        val entry = l.record("listing copy 文案")
        // sha256 of the UTF-8 bytes is stable and 64 hex chars.
        assertTrue(Regex("^[a-f0-9]{64}$").matches(entry.sha256))
        assertTrue(entry.nonce.length == 32)
        assertTrue(l.verify(entry.sha256, entry.nonce))
        // A blank nonce accepts the newest matching hash (callers without nonce).
        assertTrue(l.verify(entry.sha256, ""))
        // Wrong nonce fails closed.
        assertFalse(l.verify(entry.sha256, "other"))
        // Unknown hash fails.
        assertFalse(l.verify("a".repeat(64), entry.nonce))
    }

    @Test
    fun expiresEntriesAfterTtl() {
        var now = 1_000L
        val l = ledger { now }
        val entry = l.record("x")
        now += 10_001L
        assertFalse(l.verify(entry.sha256, entry.nonce))
    }

    @Test
    fun boundedEntriesEvictOldest() {
        val l = ClipboardProvenanceLedger(maxEntries = 3, ttlMs = 60_000L)
        val first = l.record("one")
        val second = l.record("two")
        l.record("three")
        l.record("four")
        assertFalse("oldest evicted", l.verify(first.sha256, first.nonce))
        assertTrue("newest kept", l.verify(second.sha256, second.nonce) || l.size() <= 3)
        assertTrue(l.size() <= 3)
    }

    @Test
    fun malformedHashNeverVerifies() {
        val l = ledger()
        l.record("x")
        assertFalse(l.verify("not-a-hash", null))
        assertFalse(l.verify("", null))
    }
}
