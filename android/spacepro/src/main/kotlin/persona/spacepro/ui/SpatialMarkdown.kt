package persona.spacepro.ui

import android.content.ClipData
import android.content.ClipboardManager
import android.content.Context
import persona.core.domain.ShareRedact
import android.content.Intent
import android.net.Uri
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.horizontalScroll
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.IntrinsicSize
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.layout.widthIn
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.platform.LocalUriHandler
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.heading
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.AnnotatedString
import androidx.compose.ui.text.SpanStyle
import androidx.compose.ui.text.buildAnnotatedString
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.text.font.FontStyle
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.text.style.TextDecoration
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import com.pico.spatial.ui.design.Button
import com.pico.spatial.ui.design.ButtonDefaults
import com.pico.spatial.ui.design.PicoTheme
import com.pico.spatial.ui.design.Text
import kotlinx.coroutines.delay
import persona.spacepro.R
import java.net.URI

enum class SpatialTableAlignment { Left, Center, Right }

data class SpatialMarkdownLink(
    val label: String,
    val url: String,
    val host: String,
)

data class SpatialTaskListItem(
    val checked: Boolean,
    val text: String,
    val indentLevel: Int = 0,
)

enum class SpatialDiffLineKind { FileHeader, Hunk, Added, Removed, Context }

/** Parsed block elements for calm, scannable spatial typography in PICO OS 6 chat timelines. */
sealed interface SpatialMarkdownBlock {
    data class Heading(val level: Int, val text: String) : SpatialMarkdownBlock
    data class Paragraph(val text: String) : SpatialMarkdownBlock
    data class BulletList(
        val items: List<String>,
        val indents: List<Int> = emptyList(),
    ) : SpatialMarkdownBlock
    data class TaskList(val items: List<SpatialTaskListItem>) : SpatialMarkdownBlock
    data class OrderedList(
        val items: List<Pair<String, String>>,
        val indents: List<Int> = emptyList(),
    ) : SpatialMarkdownBlock
    data class BlockQuote(val text: String) : SpatialMarkdownBlock
    data class CodeBlock(val language: String, val code: String) : SpatialMarkdownBlock
    data object HorizontalRule : SpatialMarkdownBlock
    data class Table(
        val headers: List<String>,
        val alignments: List<SpatialTableAlignment>,
        val rows: List<List<String>>,
    ) : SpatialMarkdownBlock
}

/**
 * Strictly validates external Markdown link URLs so untrusted agent/tool output can never dispatch
 * `javascript:`, `file:`, `intent:`, `content:`, `data:`, or control-character URIs.
 */
object SpatialLinkSanitizer {
    private const val TRAILING_PUNCT = ".,;:!?'\"<>]"

    fun sanitizeExternalUrl(raw: String): String? {
        val candidate = raw.trim()
        if (candidate.isEmpty() || candidate.length > 2048) return null
        if (candidate.any { it.isISOControl() || it.isWhitespace() }) return null
        val uri = runCatching { URI(candidate) }.getOrNull() ?: return null
        val scheme = uri.scheme?.lowercase() ?: return null
        if (scheme != "http" && scheme != "https") return null
        val host = uri.host?.trim().orEmpty()
        if (host.isEmpty()) return null
        return candidate
    }

    fun hostOf(url: String): String =
        runCatching { URI(url).host?.removePrefix("www.").orEmpty() }.getOrDefault("")

    internal fun startsWithHttpScheme(text: String, index: Int): Boolean =
        text.startsWith("https://", startIndex = index) || text.startsWith("http://", startIndex = index)

    internal fun isBareUrlStart(text: String, index: Int): Boolean {
        if (!startsWithHttpScheme(text, index)) return false
        return index == 0 || !text[index - 1].isLetterOrDigit()
    }

    /** Finds the exclusive end index of a bare `http(s)://` URL while trimming trailing prose punctuation. */
    internal fun findBareUrlEnd(text: String, start: Int): Int {
        var end = start
        val n = text.length
        while (end < n) {
            val ch = text[end]
            if (ch.isWhitespace() || ch.isISOControl() || ch == '<' || ch == '>' || ch == '"' || ch == '\'' || ch == '`') {
                break
            }
            end++
        }
        while (end > start) {
            val last = text[end - 1]
            if (last in TRAILING_PUNCT) {
                end--
            } else if (last == ')') {
                val slice = text.substring(start, end)
                val opens = slice.count { it == '(' }
                val closes = slice.count { it == ')' }
                if (closes > opens) end-- else break
            } else {
                break
            }
        }
        return end
    }

    /** Extracts unique safe `[label](url)` and bare `http(s)://` links in document order for 1-pinch link chips. */
    fun extractLinks(text: String): List<SpatialMarkdownLink> {
        if (!text.contains("](") && !text.contains("http://") && !text.contains("https://")) {
            return emptyList()
        }
        val seen = LinkedHashSet<String>()
        val result = mutableListOf<SpatialMarkdownLink>()
        var i = 0
        val n = text.length
        while (i < n) {
            if (text[i] == '\\' && i + 1 < n) {
                i += 2
                continue
            }
            if (text[i] == '`') {
                val closeTick = text.indexOf('`', startIndex = i + 1)
                if (closeTick > i) {
                    i = closeTick + 1
                    continue
                }
            }
            if (text[i] == '[') {
                val closeBracket = text.indexOf(']', startIndex = i + 1)
                val closeParen = if (closeBracket > i + 1 && closeBracket + 1 < n && text[closeBracket + 1] == '(') {
                    text.indexOf(')', startIndex = closeBracket + 2)
                } else {
                    -1
                }
                if (closeParen > closeBracket + 2) {
                    val label = text.substring(i + 1, closeBracket).trim()
                    val rawUrl = text.substring(closeBracket + 2, closeParen)
                    val safeUrl = sanitizeExternalUrl(rawUrl)
                    if (safeUrl != null && seen.add(safeUrl)) {
                        val host = hostOf(safeUrl)
                        result += SpatialMarkdownLink(
                            label = label.ifEmpty { host.ifEmpty { safeUrl } },
                            url = safeUrl,
                            host = host,
                        )
                    }
                    i = closeParen + 1
                    continue
                }
            }
            if (isBareUrlStart(text, i)) {
                val urlEnd = findBareUrlEnd(text, i)
                if (urlEnd > i) {
                    val rawUrl = text.substring(i, urlEnd)
                    val safeUrl = sanitizeExternalUrl(rawUrl)
                    if (safeUrl != null && seen.add(safeUrl)) {
                        val host = hostOf(safeUrl)
                        result += SpatialMarkdownLink(
                            label = host.ifEmpty { safeUrl },
                            url = safeUrl,
                            host = host,
                        )
                    }
                    i = urlEnd
                    continue
                }
            }
            i++
        }
        return result
    }
}

/**
 * Splits long parsed Markdown replies into bounded chunks so `LazyColumn` virtualizes long agent
 * reports across multiple list items without stalling a frame during scroll.
 */
object SpatialMarkdownChunker {
    const val DEFAULT_MAX_BLOCKS = 8
    const val DEFAULT_MAX_CHARS = 2_400

    fun estimateBlockChars(block: SpatialMarkdownBlock): Int = when (block) {
        is SpatialMarkdownBlock.Heading -> block.text.length + 16
        is SpatialMarkdownBlock.Paragraph -> block.text.length
        is SpatialMarkdownBlock.BulletList -> block.items.sumOf { it.length + 4 }
        is SpatialMarkdownBlock.TaskList -> block.items.sumOf { it.text.length + 8 }
        is SpatialMarkdownBlock.OrderedList -> block.items.sumOf { it.first.length + it.second.length + 4 }
        is SpatialMarkdownBlock.BlockQuote -> block.text.length + 16
        is SpatialMarkdownBlock.CodeBlock -> block.code.length + 48
        SpatialMarkdownBlock.HorizontalRule -> 16
        is SpatialMarkdownBlock.Table -> {
            block.headers.sumOf { it.length + 4 } +
                block.rows.sumOf { row -> row.sumOf { it.length + 4 } } + 64
        }
    }

    fun chunk(
        blocks: List<SpatialMarkdownBlock>,
        maxBlocksPerChunk: Int = DEFAULT_MAX_BLOCKS,
        maxCharsPerChunk: Int = DEFAULT_MAX_CHARS,
    ): List<List<SpatialMarkdownBlock>> {
        if (blocks.isEmpty()) return emptyList()
        val blockCap = maxBlocksPerChunk.coerceAtLeast(1)
        val charCap = maxCharsPerChunk.coerceAtLeast(1)
        val chunks = mutableListOf<List<SpatialMarkdownBlock>>()
        var current = mutableListOf<SpatialMarkdownBlock>()
        var currentChars = 0
        for (block in blocks) {
            val weight = estimateBlockChars(block)
            if (current.isNotEmpty() && (current.size >= blockCap || currentChars + weight > charCap)) {
                chunks += current
                current = mutableListOf()
                currentChars = 0
            }
            current += block
            currentChars += weight
        }
        if (current.isNotEmpty()) chunks += current
        return chunks
    }
}

/** Pure Kotlin Markdown parser (no Android/Compose dependencies) with finalized/streaming LRU isolation. */
object SpatialMarkdownParser {
    private val headingRegex = Regex("^(#{1,6})\\s+(.+)$")
    private val taskRegex = Regex("^([ \\t]*)[-*+•]\\s+\\[([ xX])]\\s+(.+)$")
    private val bulletRegex = Regex("^([ \\t]*)[-*+•]\\s+(.+)$")
    private val orderedRegex = Regex("^([ \\t]*)(\\d+[.)])\\s+(.+)$")
    private val fenceRegex = Regex("^(`{3,}|~{3,})([A-Za-z0-9_+.#-]*).*$")
    private val hrRegex = Regex("^([-*_])(?:\\s*\\1){2,}$")
    private val tableAlignCellRegex = Regex("^:?-{3,}:?$")

    private val parsedCache = BoundedMemoryLru<String, List<SpatialMarkdownBlock>>(
        maxEntries = 256,
        maxBytes = 4L * 1024L * 1024L,
    )

    // Tiny dedicated streaming-tail memo so rapid per-token updates never evict finalized chat history.
    private val streamingCache = BoundedMemoryLru<String, List<SpatialMarkdownBlock>>(
        maxEntries = 4,
        maxBytes = 256L * 1024L,
    )

    fun parseCached(raw: String): List<SpatialMarkdownBlock> {
        if (raw.isBlank()) return emptyList()
        parsedCache.get(raw)?.let { return it }
        val parsed = parse(raw)
        parsedCache.put(raw, parsed, (raw.length.toLong() * 2L).coerceAtLeast(32L))
        return parsed
    }

    /** Routes active streaming tails away from the finalized 256-entry LRU cache. */
    fun parseForDisplay(raw: String, streaming: Boolean): List<SpatialMarkdownBlock> {
        if (!streaming) return parseCached(raw)
        if (raw.isBlank()) return emptyList()
        streamingCache.get(raw)?.let { return it }
        val parsed = parse(raw)
        streamingCache.put(raw, parsed, (raw.length.toLong() * 2L).coerceAtLeast(32L))
        return parsed
    }

    internal fun isFinalizedCachedForTest(raw: String): Boolean = parsedCache.get(raw) != null

    internal fun finalizedCacheSizeForTest(): Int = parsedCache.size()

    internal fun clearCachesForTest() {
        parsedCache.clear()
        streamingCache.clear()
    }

    private fun computeIndentLevel(leadingWhitespace: String): Int {
        if (leadingWhitespace.isEmpty()) return 0
        var spaces = 0
        for (ch in leadingWhitespace) {
            spaces += if (ch == '\t') 2 else 1
        }
        return (spaces / 2).coerceIn(0, 3)
    }

    private fun isClosingFence(trimmedLine: String, fenceChar: Char, minLength: Int): Boolean {
        if (trimmedLine.length < minLength) return false
        var count = 0
        while (count < trimmedLine.length && trimmedLine[count] == fenceChar) count++
        if (count < minLength) return false
        for (idx in count until trimmedLine.length) {
            if (!trimmedLine[idx].isWhitespace()) return false
        }
        return true
    }

    fun parse(raw: String): List<SpatialMarkdownBlock> {
        if (raw.isBlank()) return emptyList()
        val lines = raw.replace("\r\n", "\n").split('\n')
        val blocks = mutableListOf<SpatialMarkdownBlock>()
        var i = 0

        while (i < lines.size) {
            val line = lines[i]
            val trimmed = line.trim()
            if (trimmed.isEmpty()) {
                i++
                continue
            }

            val fence = fenceRegex.matchEntire(trimmed)
            if (fence != null) {
                val fenceMarker = fence.groupValues[1]
                val fenceChar = fenceMarker[0]
                val fenceLen = fenceMarker.length
                val lang = fence.groupValues[2].trim()
                val codeLines = mutableListOf<String>()
                i++
                while (i < lines.size && !isClosingFence(lines[i].trim(), fenceChar, fenceLen)) {
                    codeLines += lines[i]
                    i++
                }
                if (i < lines.size) i++ // skip closing fence
                blocks += SpatialMarkdownBlock.CodeBlock(lang, codeLines.joinToString("\n"))
                continue
            }

            if (hrRegex.matches(trimmed)) {
                blocks += SpatialMarkdownBlock.HorizontalRule
                i++
                continue
            }

            if (i + 1 < lines.size && isTableStart(trimmed, lines[i + 1].trim())) {
                val headers = splitTableRow(trimmed)
                val alignments = parseTableAlignments(lines[i + 1].trim(), headers.size)
                i += 2
                val rows = mutableListOf<List<String>>()
                while (i < lines.size) {
                    val rowTrimmed = lines[i].trim()
                    if (rowTrimmed.isEmpty() || !rowTrimmed.contains('|') || fenceRegex.matches(rowTrimmed)) break
                    val rawCells = splitTableRow(rowTrimmed)
                    if (rawCells.isEmpty()) break
                    val normalized = List(headers.size) { col -> rawCells.getOrNull(col).orEmpty() }
                    rows += normalized
                    i++
                }
                blocks += SpatialMarkdownBlock.Table(headers, alignments, rows)
                continue
            }

            val heading = headingRegex.matchEntire(trimmed)
            if (heading != null) {
                blocks += SpatialMarkdownBlock.Heading(
                    level = heading.groupValues[1].length,
                    text = heading.groupValues[2].trim(),
                )
                i++
                continue
            }

            if (trimmed.startsWith(">")) {
                val quoteLines = mutableListOf<String>()
                while (i < lines.size && lines[i].trim().startsWith(">")) {
                    val cleaned = lines[i].trim().removePrefix(">").trim()
                    if (cleaned.isNotEmpty()) quoteLines += cleaned
                    i++
                }
                if (quoteLines.isNotEmpty()) {
                    blocks += SpatialMarkdownBlock.BlockQuote(quoteLines.joinToString("\n"))
                }
                continue
            }

            if (taskRegex.matches(line)) {
                val items = mutableListOf<SpatialTaskListItem>()
                while (i < lines.size) {
                    val m = taskRegex.matchEntire(lines[i]) ?: break
                    items += SpatialTaskListItem(
                        checked = m.groupValues[2].equals("x", ignoreCase = true),
                        text = m.groupValues[3].trim(),
                        indentLevel = computeIndentLevel(m.groupValues[1]),
                    )
                    i++
                }
                blocks += SpatialMarkdownBlock.TaskList(items)
                continue
            }

            if (bulletRegex.matches(line)) {
                val items = mutableListOf<String>()
                val indents = mutableListOf<Int>()
                while (i < lines.size) {
                    val curLine = lines[i]
                    if (hrRegex.matches(curLine.trim()) || taskRegex.matches(curLine)) break
                    val m = bulletRegex.matchEntire(curLine) ?: break
                    indents += computeIndentLevel(m.groupValues[1])
                    items += m.groupValues[2].trim()
                    i++
                }
                val normalizedIndents = if (indents.any { it > 0 }) indents else emptyList()
                blocks += SpatialMarkdownBlock.BulletList(items, normalizedIndents)
                continue
            }

            if (orderedRegex.matches(line)) {
                val items = mutableListOf<Pair<String, String>>()
                val indents = mutableListOf<Int>()
                while (i < lines.size) {
                    val m = orderedRegex.matchEntire(lines[i]) ?: break
                    indents += computeIndentLevel(m.groupValues[1])
                    items += m.groupValues[2] to m.groupValues[3].trim()
                    i++
                }
                val normalizedIndents = if (indents.any { it > 0 }) indents else emptyList()
                blocks += SpatialMarkdownBlock.OrderedList(items, normalizedIndents)
                continue
            }

            val paraLines = mutableListOf<String>()
            while (i < lines.size) {
                val curLine = lines[i]
                val cur = curLine.trim()
                if (
                    cur.isEmpty() ||
                    fenceRegex.matches(cur) ||
                    hrRegex.matches(cur) ||
                    headingRegex.matches(cur) ||
                    cur.startsWith(">") ||
                    taskRegex.matches(curLine) ||
                    bulletRegex.matches(curLine) ||
                    orderedRegex.matches(curLine) ||
                    (i + 1 < lines.size && isTableStart(cur, lines[i + 1].trim()))
                ) {
                    break
                }
                paraLines += curLine
                i++
            }
            if (paraLines.isNotEmpty()) {
                blocks += SpatialMarkdownBlock.Paragraph(paraLines.joinToString("\n"))
            }
        }
        return blocks
    }

    private fun isTableStart(headerLine: String, separatorLine: String): Boolean {
        if (!headerLine.contains('|') || !separatorLine.contains('|')) return false
        val headers = splitTableRow(headerLine)
        val sepCells = splitTableRow(separatorLine)
        if (headers.size < 2 || sepCells.size != headers.size) return false
        return sepCells.all { tableAlignCellRegex.matches(it) }
    }

    private fun splitTableRow(line: String): List<String> {
        val stripped = line.trim().removePrefix("|").removeSuffix("|")
        if (stripped.isBlank()) return emptyList()
        return stripped.split('|').map { it.trim() }
    }

    private fun parseTableAlignments(separatorLine: String, count: Int): List<SpatialTableAlignment> {
        val cells = splitTableRow(separatorLine)
        return List(count) { idx ->
            val cell = cells.getOrNull(idx).orEmpty()
            val left = cell.startsWith(":")
            val right = cell.endsWith(":")
            when {
                left && right -> SpatialTableAlignment.Center
                right -> SpatialTableAlignment.Right
                else -> SpatialTableAlignment.Left
            }
        }
    }
}

private const val ESCAPABLE_MARKDOWN_CHARS = "\\`*_{}[]()#+-.!~|"

private fun isUnderscoreWordBoundary(text: String, index: Int): Boolean =
    index < 0 || index >= text.length || !text[index].isLetterOrDigit()

private fun findWordBoundaryUnderscoreClose(text: String, marker: String, startIndex: Int): Int {
    var search = startIndex
    while (search < text.length) {
        val candidate = text.indexOf(marker, startIndex = search)
        if (candidate < 0) return -1
        if (candidate > startIndex &&
            !text[candidate - 1].isWhitespace() &&
            isUnderscoreWordBoundary(text, candidate + marker.length)
        ) {
            return candidate
        }
        search = candidate + 1
    }
    return -1
}

/**
 * Formats inline Markdown (`***bold italic***`, `**bold**`, `__bold__`, `*italic*`, `_italic_`,
 * `~~strike~~`, `` `code` ``, backslash escapes, `[label](url)`, and bare `https://` links) into an [AnnotatedString].
 */
internal fun formatSpatialInlineMarkdown(
    text: String,
    codeBg: Color,
    codeInk: Color,
    linkInk: Color,
): AnnotatedString = buildAnnotatedString {
    var i = 0
    val n = text.length
    while (i < n) {
        when {
            text[i] == '\\' && i + 1 < n && text[i + 1] in ESCAPABLE_MARKDOWN_CHARS -> {
                append(text[i + 1])
                i += 2
            }
            text[i] == '`' -> {
                val end = text.indexOf('`', startIndex = i + 1)
                if (end > i + 1) {
                    val code = text.substring(i + 1, end)
                    val startIdx = length
                    append(" ")
                    append(code)
                    append(" ")
                    addStyle(
                        SpanStyle(
                            fontFamily = FontFamily.Monospace,
                            fontWeight = FontWeight.Medium,
                            color = codeInk,
                            background = codeBg,
                        ),
                        startIdx,
                        length,
                    )
                    i = end + 1
                } else {
                    append(text[i])
                    i++
                }
            }
            i + 2 < n && text[i] == '*' && text[i + 1] == '*' && text[i + 2] == '*' -> {
                val end = text.indexOf("***", startIndex = i + 3)
                if (end > i + 3) {
                    val inner = text.substring(i + 3, end)
                    val startIdx = length
                    append(inner)
                    addStyle(SpanStyle(fontWeight = FontWeight.Bold, fontStyle = FontStyle.Italic), startIdx, length)
                    i = end + 3
                } else {
                    append(text[i])
                    i++
                }
            }
            i + 2 < n && text[i] == '_' && text[i + 1] == '_' && text[i + 2] == '_' &&
                isUnderscoreWordBoundary(text, i - 1) -> {
                val end = findWordBoundaryUnderscoreClose(text, "___", i + 3)
                if (end > i + 3) {
                    val inner = text.substring(i + 3, end)
                    val startIdx = length
                    append(inner)
                    addStyle(SpanStyle(fontWeight = FontWeight.Bold, fontStyle = FontStyle.Italic), startIdx, length)
                    i = end + 3
                } else {
                    append(text[i])
                    i++
                }
            }
            i + 1 < n && text[i] == '*' && text[i + 1] == '*' -> {
                val end = text.indexOf("**", startIndex = i + 2)
                if (end > i + 2) {
                    val inner = text.substring(i + 2, end)
                    val startIdx = length
                    append(inner)
                    addStyle(SpanStyle(fontWeight = FontWeight.Bold), startIdx, length)
                    i = end + 2
                } else {
                    append(text[i])
                    i++
                }
            }
            i + 1 < n && text[i] == '_' && text[i + 1] == '_' && isUnderscoreWordBoundary(text, i - 1) -> {
                val end = findWordBoundaryUnderscoreClose(text, "__", i + 2)
                if (end > i + 2) {
                    val inner = text.substring(i + 2, end)
                    val startIdx = length
                    append(inner)
                    addStyle(SpanStyle(fontWeight = FontWeight.Bold), startIdx, length)
                    i = end + 2
                } else {
                    append(text[i])
                    i++
                }
            }
            i + 1 < n && text[i] == '~' && text[i + 1] == '~' -> {
                val end = text.indexOf("~~", startIndex = i + 2)
                if (end > i + 2) {
                    val inner = text.substring(i + 2, end)
                    val startIdx = length
                    append(inner)
                    addStyle(SpanStyle(textDecoration = TextDecoration.LineThrough), startIdx, length)
                    i = end + 2
                } else {
                    append(text[i])
                    i++
                }
            }
            text[i] == '*' && (i + 1 < n && text[i + 1] != ' ') -> {
                val end = text.indexOf('*', startIndex = i + 1)
                if (end > i + 1 && text[end - 1] != ' ') {
                    val inner = text.substring(i + 1, end)
                    val startIdx = length
                    append(inner)
                    addStyle(SpanStyle(fontStyle = FontStyle.Italic), startIdx, length)
                    i = end + 1
                } else {
                    append(text[i])
                    i++
                }
            }
            text[i] == '_' && (i + 1 < n && !text[i + 1].isWhitespace()) && isUnderscoreWordBoundary(text, i - 1) -> {
                val end = findWordBoundaryUnderscoreClose(text, "_", i + 1)
                if (end > i + 1) {
                    val inner = text.substring(i + 1, end)
                    val startIdx = length
                    append(inner)
                    addStyle(SpanStyle(fontStyle = FontStyle.Italic), startIdx, length)
                    i = end + 1
                } else {
                    append(text[i])
                    i++
                }
            }
            text[i] == '[' -> {
                val closeBracket = text.indexOf(']', startIndex = i + 1)
                val closeParen = if (closeBracket > i + 1 && closeBracket + 1 < n && text[closeBracket + 1] == '(') {
                    text.indexOf(')', startIndex = closeBracket + 2)
                } else {
                    -1
                }
                if (closeParen > closeBracket + 2) {
                    val label = text.substring(i + 1, closeBracket)
                    val safeUrl = SpatialLinkSanitizer.sanitizeExternalUrl(text.substring(closeBracket + 2, closeParen))
                    val startIdx = length
                    append(label)
                    if (safeUrl != null) {
                        addStyle(
                            SpanStyle(
                                color = linkInk,
                                fontWeight = FontWeight.SemiBold,
                                textDecoration = TextDecoration.Underline,
                            ),
                            startIdx,
                            length,
                        )
                    }
                    i = closeParen + 1
                } else {
                    append(text[i])
                    i++
                }
            }
            SpatialLinkSanitizer.isBareUrlStart(text, i) -> {
                val urlEnd = SpatialLinkSanitizer.findBareUrlEnd(text, i)
                val rawUrl = if (urlEnd > i) text.substring(i, urlEnd) else ""
                val safeUrl = SpatialLinkSanitizer.sanitizeExternalUrl(rawUrl)
                if (safeUrl != null) {
                    val startIdx = length
                    append(rawUrl)
                    addStyle(
                        SpanStyle(
                            color = linkInk,
                            fontWeight = FontWeight.SemiBold,
                            textDecoration = TextDecoration.Underline,
                        ),
                        startIdx,
                        length,
                    )
                    i = urlEnd
                } else {
                    append(text[i])
                    i++
                }
            }
            else -> {
                append(text[i])
                i++
            }
        }
    }
}

/** Pure JVM classifier for unified `diff` / `patch` lines (shared with Wave 7 session diff inspector). */
internal fun classifySpatialDiffLine(line: String): SpatialDiffLineKind = when {
    line.startsWith("diff --git ") ||
        line.startsWith("index ") ||
        line.startsWith("+++ ") ||
        line.startsWith("--- ") ||
        line.startsWith("new file mode ") ||
        line.startsWith("deleted file mode ") ||
        line.startsWith("rename from ") ||
        line.startsWith("rename to ") -> SpatialDiffLineKind.FileHeader
    line.startsWith("@@") -> SpatialDiffLineKind.Hunk
    line.startsWith("+") -> SpatialDiffLineKind.Added
    line.startsWith("-") -> SpatialDiffLineKind.Removed
    else -> SpatialDiffLineKind.Context
}

/** Formats unified diff / patch code blocks with canonical Cloud Crystal semantic add/remove/hunk hues. */
internal fun formatSpatialDiffCode(code: String, palette: SpatialPalette): AnnotatedString = buildAnnotatedString {
    val lines = code.replace("\r\n", "\n").split('\n')
    val addBg = palette.positiveText.copy(alpha = if (palette.isDark) 0.16f else 0.11f)
    val delBg = palette.dangerAccent.copy(alpha = if (palette.isDark) 0.16f else 0.10f)
    lines.forEachIndexed { idx, line ->
        val startIdx = length
        append(line)
        val style = when (classifySpatialDiffLine(line)) {
            SpatialDiffLineKind.Added -> SpanStyle(color = palette.positiveText, background = addBg)
            SpatialDiffLineKind.Removed -> SpanStyle(color = palette.dangerAccent, background = delBg)
            SpatialDiffLineKind.Hunk -> SpanStyle(color = palette.accent, fontWeight = FontWeight.SemiBold)
            SpatialDiffLineKind.FileHeader -> SpanStyle(color = palette.codeHeaderInk, fontWeight = FontWeight.SemiBold)
            SpatialDiffLineKind.Context -> SpanStyle(color = palette.codeInk)
        }
        if (length > startIdx) {
            addStyle(style, startIdx, length)
        }
        if (idx < lines.lastIndex) append('\n')
    }
}

private data class FormattedTaskItem(
    val checked: Boolean,
    val text: AnnotatedString,
    val indentLevel: Int,
)

private sealed interface FormattedMarkdownBlock {
    data class Heading(val level: Int, val text: AnnotatedString) : FormattedMarkdownBlock
    data class Paragraph(val text: AnnotatedString, val links: List<SpatialMarkdownLink>) : FormattedMarkdownBlock
    data class BulletList(
        val items: List<AnnotatedString>,
        val indents: List<Int>,
        val links: List<SpatialMarkdownLink>,
    ) : FormattedMarkdownBlock
    data class TaskList(
        val items: List<FormattedTaskItem>,
        val links: List<SpatialMarkdownLink>,
    ) : FormattedMarkdownBlock
    data class OrderedList(
        val items: List<Pair<String, AnnotatedString>>,
        val indents: List<Int>,
        val links: List<SpatialMarkdownLink>,
    ) : FormattedMarkdownBlock
    data class BlockQuote(val text: AnnotatedString, val links: List<SpatialMarkdownLink>) : FormattedMarkdownBlock
    data class CodeBlock(val language: String, val code: String) : FormattedMarkdownBlock
    data object HorizontalRule : FormattedMarkdownBlock
    data class Table(
        val headers: List<AnnotatedString>,
        val alignments: List<SpatialTableAlignment>,
        val rows: List<List<AnnotatedString>>,
    ) : FormattedMarkdownBlock
}

/**
 * Spatial Markdown renderer built natively for PICO Spatial Compose 6.3.4:
 * memoizes both block parsing and inline `AnnotatedString` styling per `(markdown, palette)`.
 */
@Composable
fun SpatialMarkdownText(
    markdown: String,
    modifier: Modifier = Modifier,
    textColor: Color = PicoTheme.colorScheme.labelPrimary,
    streaming: Boolean = false,
) {
    val blocks = remember(markdown, streaming) {
        SpatialMarkdownParser.parseForDisplay(markdown, streaming = streaming)
    }
    if (blocks.isEmpty()) {
        Text(text = markdown, style = spatialBodyStyle(), color = textColor, modifier = modifier)
        return
    }
    SpatialMarkdownBlocks(
        blocks = blocks,
        modifier = modifier,
        textColor = textColor,
    )
}

/** Renders a pre-parsed slice of [SpatialMarkdownBlock]s (used directly by virtualized chunked chat rows). */
@Composable
fun SpatialMarkdownBlocks(
    blocks: List<SpatialMarkdownBlock>,
    modifier: Modifier = Modifier,
    textColor: Color = PicoTheme.colorScheme.labelPrimary,
) {
    val palette = LocalSpatialPalette.current
    val formatted = remember(blocks, palette.inlineCodeBg, palette.inlineCodeInk, palette.accent) {
        blocks.map { block ->
            fun inline(s: String) = formatSpatialInlineMarkdown(s, palette.inlineCodeBg, palette.inlineCodeInk, palette.accent)
            when (block) {
                is SpatialMarkdownBlock.Heading -> FormattedMarkdownBlock.Heading(block.level, inline(block.text))
                is SpatialMarkdownBlock.Paragraph -> FormattedMarkdownBlock.Paragraph(
                    text = inline(block.text),
                    links = SpatialLinkSanitizer.extractLinks(block.text),
                )
                is SpatialMarkdownBlock.BulletList -> FormattedMarkdownBlock.BulletList(
                    items = block.items.map(::inline),
                    indents = block.indents,
                    links = block.items.flatMap(SpatialLinkSanitizer::extractLinks).distinctBy(SpatialMarkdownLink::url),
                )
                is SpatialMarkdownBlock.TaskList -> FormattedMarkdownBlock.TaskList(
                    items = block.items.map { item ->
                        FormattedTaskItem(
                            checked = item.checked,
                            text = inline(item.text),
                            indentLevel = item.indentLevel,
                        )
                    },
                    links = block.items.flatMap { SpatialLinkSanitizer.extractLinks(it.text) }.distinctBy(SpatialMarkdownLink::url),
                )
                is SpatialMarkdownBlock.OrderedList -> FormattedMarkdownBlock.OrderedList(
                    items = block.items.map { it.first to inline(it.second) },
                    indents = block.indents,
                    links = block.items.flatMap { SpatialLinkSanitizer.extractLinks(it.second) }.distinctBy(SpatialMarkdownLink::url),
                )
                is SpatialMarkdownBlock.BlockQuote -> FormattedMarkdownBlock.BlockQuote(
                    text = inline(block.text),
                    links = SpatialLinkSanitizer.extractLinks(block.text),
                )
                is SpatialMarkdownBlock.CodeBlock -> FormattedMarkdownBlock.CodeBlock(block.language, block.code)
                SpatialMarkdownBlock.HorizontalRule -> FormattedMarkdownBlock.HorizontalRule
                is SpatialMarkdownBlock.Table -> FormattedMarkdownBlock.Table(
                    headers = block.headers.map(::inline),
                    alignments = block.alignments,
                    rows = block.rows.map { row -> row.map(::inline) },
                )
            }
        }
    }

    Column(
        modifier = modifier,
        verticalArrangement = Arrangement.spacedBy(10.dp),
    ) {
        formatted.forEach { block ->
            when (block) {
                is FormattedMarkdownBlock.Heading -> {
                    val style = when (block.level) {
                        1 -> spatialTitleStyle()
                        2 -> spatialSubtitleStyle().copy(fontSize = SpatialTokens.Heading2FontSize)
                        3 -> spatialSubtitleStyle()
                        4 -> spatialBodyStyle().copy(fontWeight = FontWeight.SemiBold)
                        else -> spatialMetaStyle().copy(
                            fontWeight = FontWeight.SemiBold,
                            fontSize = SpatialTokens.Heading5FontSize,
                        )
                    }
                    val color = if (block.level >= 5) PicoTheme.colorScheme.labelSecondary else textColor
                    Text(
                        text = block.text,
                        style = style,
                        color = color,
                        modifier = Modifier.semantics { heading() },
                    )
                }

                is FormattedMarkdownBlock.Paragraph -> {
                    Column(verticalArrangement = Arrangement.spacedBy(8.dp)) {
                        Text(text = block.text, style = spatialBodyStyle(), color = textColor)
                        if (block.links.isNotEmpty()) SpatialExternalLinkChips(block.links)
                    }
                }

                is FormattedMarkdownBlock.BulletList -> {
                    Column(verticalArrangement = Arrangement.spacedBy(6.dp)) {
                        block.items.forEachIndexed { idx, item ->
                            val indent = block.indents.getOrNull(idx) ?: 0
                            Row(
                                modifier = if (indent > 0) Modifier.padding(start = SpatialTokens.NestedListIndent * indent) else Modifier,
                                horizontalArrangement = Arrangement.spacedBy(10.dp),
                                verticalAlignment = Alignment.Top,
                            ) {
                                Text(text = if (indent > 0) "◦" else "•", style = spatialBodyStyle(), color = palette.accent)
                                Text(text = item, style = spatialBodyStyle(), color = textColor, modifier = Modifier.weight(1f))
                            }
                        }
                        if (block.links.isNotEmpty()) SpatialExternalLinkChips(block.links)
                    }
                }

                is FormattedMarkdownBlock.TaskList -> {
                    Column(verticalArrangement = Arrangement.spacedBy(6.dp)) {
                        block.items.forEach { item ->
                            val indent = item.indentLevel.coerceIn(0, 3)
                            val itemStyle = if (item.checked) {
                                spatialBodyStyle().copy(textDecoration = TextDecoration.LineThrough)
                            } else {
                                spatialBodyStyle()
                            }
                            Row(
                                modifier = if (indent > 0) Modifier.padding(start = SpatialTokens.NestedListIndent * indent) else Modifier,
                                horizontalArrangement = Arrangement.spacedBy(10.dp),
                                verticalAlignment = Alignment.Top,
                            ) {
                                Text(
                                    text = if (item.checked) "✓" else "○",
                                    style = spatialBodyStyle().copy(fontWeight = FontWeight.SemiBold),
                                    color = if (item.checked) palette.positiveText else palette.tertiaryInk,
                                )
                                Text(
                                    text = item.text,
                                    style = itemStyle,
                                    color = if (item.checked) PicoTheme.colorScheme.labelSecondary else textColor,
                                    modifier = Modifier.weight(1f),
                                )
                            }
                        }
                        if (block.links.isNotEmpty()) SpatialExternalLinkChips(block.links)
                    }
                }

                is FormattedMarkdownBlock.OrderedList -> {
                    Column(verticalArrangement = Arrangement.spacedBy(6.dp)) {
                        block.items.forEachIndexed { idx, (marker, item) ->
                            val indent = block.indents.getOrNull(idx) ?: 0
                            Row(
                                modifier = if (indent > 0) Modifier.padding(start = SpatialTokens.NestedListIndent * indent) else Modifier,
                                horizontalArrangement = Arrangement.spacedBy(10.dp),
                                verticalAlignment = Alignment.Top,
                            ) {
                                Text(text = marker, style = spatialBodyStyle().copy(fontWeight = FontWeight.SemiBold), color = palette.accent)
                                Text(text = item, style = spatialBodyStyle(), color = textColor, modifier = Modifier.weight(1f))
                            }
                        }
                        if (block.links.isNotEmpty()) SpatialExternalLinkChips(block.links)
                    }
                }

                is FormattedMarkdownBlock.BlockQuote -> {
                    Column(verticalArrangement = Arrangement.spacedBy(8.dp)) {
                        Row(
                            modifier = Modifier
                                .fillMaxWidth()
                                .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                                .background(palette.quoteBg)
                                .padding(horizontal = 14.dp, vertical = 10.dp),
                            verticalAlignment = Alignment.Top,
                        ) {
                            Box(
                                modifier = Modifier
                                    .width(3.dp)
                                    .height(24.dp)
                                    .clip(RoundedCornerShape(SpatialTokens.PillRadius))
                                    .background(palette.accent),
                            )
                            Spacer(modifier = Modifier.width(12.dp))
                            Text(text = block.text, style = spatialBodyStyle(), color = PicoTheme.colorScheme.labelSecondary, modifier = Modifier.weight(1f))
                        }
                        if (block.links.isNotEmpty()) SpatialExternalLinkChips(block.links)
                    }
                }

                is FormattedMarkdownBlock.CodeBlock -> {
                    SpatialCodeCard(language = block.language, code = block.code)
                }

                FormattedMarkdownBlock.HorizontalRule -> {
                    Box(
                        modifier = Modifier
                            .fillMaxWidth()
                            .padding(vertical = 4.dp)
                            .height(1.dp)
                            .background(palette.subtleBorder),
                    )
                }

                is FormattedMarkdownBlock.Table -> {
                    SpatialMarkdownTable(block = block, textColor = textColor)
                }
            }
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun SpatialExternalLinkChips(links: List<SpatialMarkdownLink>) {
    val palette = LocalSpatialPalette.current
    val context = LocalContext.current
    val uriHandler = LocalUriHandler.current
    val confirmHaptic = rememberSpatialConfirmHaptic()
    FlowRow(
        horizontalArrangement = Arrangement.spacedBy(8.dp),
        verticalArrangement = Arrangement.spacedBy(8.dp),
    ) {
        links.take(4).forEach { link ->
            val desc = stringResource(R.string.spacepro_open_link_desc, link.label)
            val chipLabel = if (link.host.isNotBlank() && !link.label.contains(link.host, ignoreCase = true)) {
                "${link.label} · ${link.host}"
            } else {
                link.label
            }
            Button(
                onClick = {
                    val safe = SpatialLinkSanitizer.sanitizeExternalUrl(link.url) ?: return@Button
                    confirmHaptic()
                    val opened = runCatching {
                        uriHandler.openUri(safe)
                        true
                    }.getOrDefault(false)
                    if (!opened) {
                        val _ = runCatching {
                            context.startActivity(
                                Intent(Intent.ACTION_VIEW, Uri.parse(safe)).addFlags(Intent.FLAG_ACTIVITY_NEW_TASK),
                            )
                        }
                    }
                },
                size = ButtonDefaults.Regular,
                modifier = Modifier
                    .spatialCompactHitTarget()
                    .semantics { contentDescription = desc },
                colors = ButtonDefaults.buttonColors(
                    containerColor = palette.controlFill,
                    contentColor = palette.accent,
                ),
            ) {
                Text(
                    text = chipLabel,
                    style = spatialMetaStyle().copy(fontWeight = FontWeight.Medium),
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
            }
        }
    }
}

@Composable
private fun SpatialMarkdownTable(
    block: FormattedMarkdownBlock.Table,
    textColor: Color,
) {
    val palette = LocalSpatialPalette.current
    val shape = RoundedCornerShape(SpatialTokens.ControlRadius)
    Box(
        modifier = Modifier
            .fillMaxWidth()
            .clip(shape)
            .background(palette.codeCardBg)
            .border(1.dp, palette.subtleBorder, shape)
            .horizontalScroll(rememberScrollState()),
    ) {
        Column(modifier = Modifier.width(IntrinsicSize.Max)) {
            Row(
                modifier = Modifier
                    .fillMaxWidth()
                    .background(palette.codeHeaderBg)
                    .padding(horizontal = 12.dp, vertical = 10.dp),
                horizontalArrangement = Arrangement.spacedBy(16.dp),
            ) {
                block.headers.forEachIndexed { idx, cell ->
                    Text(
                        text = cell,
                        style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                        color = palette.primaryInk,
                        textAlign = tableAlignToCompose(block.alignments.getOrNull(idx)),
                        modifier = Modifier.widthIn(min = 108.dp, max = 260.dp),
                    )
                }
            }
            block.rows.forEachIndexed { rowIdx, row ->
                Box(
                    modifier = Modifier
                        .fillMaxWidth()
                        .height(1.dp)
                        .background(palette.subtleBorder),
                )
                Row(
                    modifier = Modifier
                        .fillMaxWidth()
                        .background(if (rowIdx % 2 == 1) palette.readingInset else Color.Transparent)
                        .padding(horizontal = 12.dp, vertical = 10.dp),
                    horizontalArrangement = Arrangement.spacedBy(16.dp),
                ) {
                    row.forEachIndexed { colIdx, cell ->
                        Text(
                            text = cell,
                            style = spatialMetaStyle(),
                            color = textColor,
                            textAlign = tableAlignToCompose(block.alignments.getOrNull(colIdx)),
                            modifier = Modifier.widthIn(min = 108.dp, max = 260.dp),
                        )
                    }
                }
            }
        }
    }
}

private fun tableAlignToCompose(align: SpatialTableAlignment?): TextAlign = when (align) {
    SpatialTableAlignment.Center -> TextAlign.Center
    SpatialTableAlignment.Right -> TextAlign.End
    else -> TextAlign.Start
}

@Composable
private fun SpatialCodeCard(
    language: String,
    code: String,
) {
    val palette = LocalSpatialPalette.current
    val context = LocalContext.current
    val confirmHaptic = rememberSpatialConfirmHaptic()
    val playSound = rememberSpatialAudioFeedback()
    var copied by remember(code) { mutableStateOf(false) }

    LaunchedEffect(copied) {
        if (copied) {
            delay(1_800L)
            copied = false
        }
    }

    Column(
        modifier = Modifier
            .fillMaxWidth()
            .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
            .background(palette.codeCardBg)
            .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius)),
    ) {
        Row(
            modifier = Modifier
                .fillMaxWidth()
                .background(palette.codeHeaderBg)
                .padding(horizontal = 14.dp, vertical = 6.dp),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(12.dp),
        ) {
            Text(
                text = language.ifBlank { "code" },
                style = spatialMetaStyle().copy(fontFamily = FontFamily.Monospace),
                color = palette.codeHeaderInk,
                maxLines = 1,
                modifier = Modifier.weight(1f),
            )
            val copyText = {
                val clipboard = context.getSystemService(Context.CLIPBOARD_SERVICE) as? ClipboardManager
                clipboard?.setPrimaryClip(ClipData.newPlainText("code", ShareRedact.stripHubCredentialsInText(code)))
                confirmHaptic()
                playSound(SpatialSoundCue.Success)
                copied = true
            }
            Button(
                onClick = copyText,
                size = ButtonDefaults.Regular,
                modifier = Modifier.spatialCompactHitTarget(),
                colors = ButtonDefaults.buttonColors(
                    containerColor = palette.controlFill,
                    contentColor = palette.primaryInk,
                ),
            ) {
                Text(
                    text = stringResource(if (copied) R.string.spacepro_code_copied else R.string.spacepro_code_copy),
                    style = spatialMetaStyle(),
                    maxLines = 1,
                )
            }
        }
        val isDiff = language.equals("diff", ignoreCase = true) || language.equals("patch", ignoreCase = true)
        val styledDiff = remember(code, isDiff, palette.isDark) {
            if (isDiff) formatSpatialDiffCode(code, palette) else null
        }
        Box(
            modifier = Modifier
                .fillMaxWidth()
                .horizontalScroll(rememberScrollState())
                .padding(horizontal = 14.dp, vertical = 12.dp),
        ) {
            if (styledDiff != null) {
                Text(
                    text = styledDiff,
                    style = spatialMetaStyle().copy(
                        fontFamily = FontFamily.Monospace,
                        fontSize = 15.sp,
                        lineHeight = 22.sp,
                    ),
                )
            } else {
                Text(
                    text = code,
                    style = spatialMetaStyle().copy(
                        fontFamily = FontFamily.Monospace,
                        fontSize = 15.sp,
                        lineHeight = 22.sp,
                    ),
                    color = palette.codeInk,
                )
            }
        }
    }
}
