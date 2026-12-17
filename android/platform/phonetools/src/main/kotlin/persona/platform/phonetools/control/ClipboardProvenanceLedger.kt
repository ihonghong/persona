package persona.platform.phonetools.control

import java.security.MessageDigest
import java.security.SecureRandom
import java.util.concurrent.ConcurrentLinkedDeque

/**
 * Process-local record of the plain-text clips Persona itself wrote through
 * `phone_clipboard_set`. Hash equality alone proves the caller knows the text;
 * the ledger additionally proves the clip was written by Persona for this
 * device/app session and has not been replaced by another app afterwards.
 *
 * Entries are bounded and time-bounded: a queue is enough because paste checks
 * happen immediately after the assistant writes the clip. Nothing here stores
 * the plaintext, only its SHA-256 and a random nonce.
 */
class ClipboardProvenanceLedger(
    private val maxEntries: Int = MAX_ENTRIES,
    private val ttlMs: Long = DEFAULT_TTL_MS,
    private val clock: () -> Long = { System.currentTimeMillis() },
    private val random: () -> ByteArray = {
        ByteArray(NONCE_BYTES).also { SecureRandom().nextBytes(it) }
    },
) {
    data class Entry(
        val sha256: String,
        val nonce: String,
        val writtenAtMs: Long,
    )

    private val entries = ConcurrentLinkedDeque<Entry>()

    /** Records a Persona clipboard write and returns its proof pair. */
    fun record(text: String): Entry {
        val proof = Entry(
            sha256 = sha256Hex(text.toByteArray(Charsets.UTF_8)),
            nonce = encodeHex(random()),
            writtenAtMs = clock(),
        )
        entries.addFirst(proof)
        pruneLocked()
        return proof
    }

    /**
     * Validates a paste against the ledger. When [expectedNonce] is blank the
     * newest matching unexpired hash entry is accepted (older clipboard
     * writers predate nonces); a non-empty nonce must match exactly.
     */
    fun verify(expectedSha256: String, expectedNonce: String?): Boolean {
        val now = clock()
        pruneLocked(now)
        val hash = expectedSha256.trim().lowercase()
        if (!HASH_RE.matches(hash)) return false
        val nonce = expectedNonce?.trim().orEmpty()
        return entries.any { e ->
            e.sha256 == hash &&
                (nonce.isEmpty() || e.nonce == nonce) &&
                now - e.writtenAtMs <= ttlMs
        }
    }

    /** Test/debug helper: current live entry count after pruning. */
    fun size(): Int {
        pruneLocked()
        return entries.size
    }

    fun clear() = entries.clear()

    private fun pruneLocked(now: Long = clock()) {
        while (true) {
            val oldest = entries.peekLast() ?: break
            if (now - oldest.writtenAtMs > ttlMs) entries.pollLast() else break
        }
        while (entries.size > maxEntries) entries.pollLast()
    }

    companion object {
        const val MAX_ENTRIES = 16
        const val DEFAULT_TTL_MS = 30L * 60L * 1000L
        private const val NONCE_BYTES = 16
        private val HASH_RE = Regex("^[a-f0-9]{64}$")

        /** Shared process-wide ledger used by both clipboard tools and phone_control. */
        val shared: ClipboardProvenanceLedger = ClipboardProvenanceLedger()

        fun sha256Hex(bytes: ByteArray): String {
            val digest = MessageDigest.getInstance("SHA-256").digest(bytes)
            return encodeHex(digest)
        }

        fun encodeHex(bytes: ByteArray): String {
            val sb = StringBuilder(bytes.size * 2)
            for (b in bytes) {
                val v = b.toInt() and 0xFF
                sb.append(HEX[v ushr 4])
                sb.append(HEX[v and 0x0F])
            }
            return sb.toString()
        }

        private val HEX = "0123456789abcdef".toCharArray()
    }
}
