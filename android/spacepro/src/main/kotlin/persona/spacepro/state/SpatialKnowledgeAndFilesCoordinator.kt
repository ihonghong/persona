package persona.spacepro.state

import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.async
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch
import persona.core.contracts.HubScope
import persona.core.contracts.SessionKey
import persona.core.contracts.api.KnowledgeDetail
import persona.core.contracts.api.KnowledgeDetailResponse
import persona.core.contracts.api.KnowledgeEntry
import persona.core.contracts.api.KnowledgeHit
import persona.core.contracts.api.KnowledgeKind
import persona.core.contracts.api.MinutesAction
import persona.core.contracts.api.MinutesItem
import persona.core.contracts.api.RecordingMinutes
import persona.core.contracts.api.SessionGitCommit
import persona.core.contracts.api.SessionGitDiff
import persona.core.contracts.api.SessionGitFile
import persona.core.contracts.api.SessionGitStatus
import persona.core.contracts.api.TopicPoint
import persona.core.demo.DemoHub
import persona.core.domain.ShareRedact
import persona.core.hub.HttpKnowledgeRepository
import persona.core.hub.HubSessionFiles
import persona.core.hub.OkHttpHubConnection

/**
 * Pure Kotlin helpers and Demo parity fixtures for the Wave 7 native Knowledge workbench
 * and read-only Session Files / Git Diff inspector.
 */
object SpatialKnowledgeFilesModel {
    /** Primary Knowledge kinds displayed in the spatial filter strip. */
    val PrimaryKinds: List<KnowledgeKind> = listOf(
        KnowledgeKind.Projects,
        KnowledgeKind.People,
        KnowledgeKind.Topics,
        KnowledgeKind.Docs,
        KnowledgeKind.Recordings,
    )

    /** Builds credential-redacted plain text suitable for 1-pinch clipboard copy from a Knowledge detail view. */
    fun formatKnowledgeCopyText(response: KnowledgeDetailResponse): String {
        val d = response.detail
        val sections = mutableListOf<String>()
        sections += "${d.kind}/${d.id}"
        d.summary?.trim()?.takeIf(String::isNotEmpty)?.let { sections += it }
        d.minutes?.markdown?.trim()?.takeIf(String::isNotEmpty)?.let { sections += it }
        d.points?.takeIf { it.isNotEmpty() }?.let { pts ->
            sections += pts.joinToString("\n") { pt ->
                val prefix = pt.kind.takeIf(String::isNotBlank)?.let { "[$it] " }.orEmpty()
                "- $prefix${pt.text}"
            }
        }
        return ShareRedact.stripHubCredentialsInText(sections.joinToString("\n\n"))
    }

    /** Parses a search hit path mirroring `KnowledgeHit.reference()` (strips `.json` only on 2-part paths). */
    fun parseHitTarget(path: String): Pair<KnowledgeKind, String>? {
        val parts = path.trim().removePrefix("/").split('/').filter(String::isNotBlank)
        if (parts.size < 2 || parts.any { it == "." || it == ".." }) return null
        val kind = KnowledgeKind.fromWire(parts[0]) ?: return null
        val rawId = if (parts.size == 2 && parts[1].endsWith(".json")) {
            parts[1].removeSuffix(".json")
        } else {
            parts[1]
        }
        if (rawId.isBlank()) return null
        return kind to rawId
    }

    /** Sorts changed git files with conflicts first, then modified/staged, then untracked/deleted. */
    fun sortChangedFiles(files: List<SessionGitFile>): List<SessionGitFile> =
        files.sortedWith(
            compareBy<SessionGitFile>(
                { gitFileRank(it) },
                { it.path.lowercase() },
            ),
        )

    private fun gitFileRank(file: SessionGitFile): Int = when {
        file.conflicted -> 0
        file.staged -> 1
        file.letter == "M" -> 2
        file.untracked -> 3
        file.letter == "D" -> 4
        else -> 5
    }

    /** Wraps unified diff text in a fenced `diff` block using a fence longer than any backtick run inside. */
    fun wrapDiffAsMarkdownFence(rawDiff: String): String {
        val redacted = ShareRedact.stripHubCredentialsInText(rawDiff).trimEnd()
        var fenceLen = 3
        while (redacted.contains("`".repeat(fenceLen))) fenceLen++
        val fence = "`".repeat(fenceLen)
        return "${fence}diff\n$redacted\n$fence"
    }

    fun demoEntries(kind: KnowledgeKind): List<KnowledgeEntry> = when (kind) {
        KnowledgeKind.Projects -> listOf(
            KnowledgeEntry(
                kind = "projects",
                id = "pico-space-pro",
                name = "PICO Space Pro",
                oneLine = "Cloud Crystal spatial client for PICO OS 6 with multi-window agents and live VT terminals",
                importance = "high",
                tags = listOf("spatial", "android", "pico"),
                updated = "2026-12-17",
            ),
            KnowledgeEntry(
                kind = "projects",
                id = "persona-core",
                name = "Persona Server Core",
                oneLine = "Self-hosted SuperAgent hub, real-time WS protocol, and cross-device pairing",
                importance = "high",
                tags = listOf("hub", "protocol"),
                updated = "2026-12-16",
            ),
        )
        KnowledgeKind.People -> listOf(
            KnowledgeEntry(
                kind = "people",
                id = "alex-chen",
                name = "Alex Chen",
                oneLine = "Spatial Systems Lead · PICO OS 6 compositor & ergonomics reviewer",
                tags = listOf("spatial", "design"),
                updated = "2026-12-15",
            ),
        )
        KnowledgeKind.Topics -> listOf(
            KnowledgeEntry(
                kind = "topics",
                id = "cloud-crystal-ergonomics",
                name = "Cloud Crystal Ergonomics",
                oneLine = "Single-layer glass, >= 60 dp gaze-pinch targets, and zero autoFocus rules",
                tags = listOf("design-system", "accessibility"),
                updated = "2026-12-17",
            ),
        )
        KnowledgeKind.Docs -> listOf(
            KnowledgeEntry(
                kind = "docs",
                id = "release-preflight",
                name = "16 KB ELF & Store Preflight Guide",
                oneLine = "Checklist for arm64-v8a packaging, ELF alignment, and trilingual copy parity",
                tags = listOf("release", "qa"),
                updated = "2026-12-14",
            ),
        )
        KnowledgeKind.Recordings -> listOf(
            KnowledgeEntry(
                kind = "recordings",
                id = "weekly-spatial-sync",
                name = "Weekly Spatial UX Sync",
                oneLine = "Reviewed native workbenches, ANSI terminal scrollback, and Reduce Motion rollout",
                tags = listOf("meeting", "spatial"),
                updated = "2026-12-16",
            ),
        )
        else -> emptyList()
    }

    fun demoDetail(kind: KnowledgeKind, id: String): KnowledgeDetailResponse {
        val entry = demoEntries(kind).firstOrNull { it.id == id }
        val detail = when (kind) {
            KnowledgeKind.Topics -> KnowledgeDetail(
                kind = kind.wire,
                id = id,
                path = "${kind.wire}/$id.md",
                summary = "## ${entry?.name ?: id}\n\n${entry?.oneLine.orEmpty()}\n\n- Keep primary hit targets **>= 60 dp** and compact targets **>= 56 dp**.\n- Preserve canonical status hues across Light and Dark Cloud Crystal surfaces.",
                points = listOf(
                    TopicPoint(
                        id = "pt-1",
                        kind = "practice",
                        text = "Prefer native Cloud Crystal panes over embedded WebViews for high-frequency daily views.",
                        confirmed = "2026-12-17",
                    ),
                    TopicPoint(
                        id = "pt-2",
                        kind = "pitfall",
                        text = "Never call autoFocus on spatial text fields; hardware keyboards and gaze pinch should initiate focus explicitly.",
                        confirmed = "2026-12-16",
                    ),
                ),
            )
            KnowledgeKind.Recordings -> KnowledgeDetail(
                kind = kind.wire,
                id = id,
                path = "${kind.wire}/$id.md",
                summary = "## ${entry?.name ?: id}\n\nSummary of the spatial design review session.",
                minutes = RecordingMinutes(
                    title = entry?.name ?: "Weekly Spatial UX Sync",
                    time = "2026-12-16 14:00-14:45",
                    attendees = listOf("Tony", "Alex"),
                    points = listOf(
                        MinutesItem(text = "Native Token Usage and Extensions panes cut cold-open latency vs WebView.", who = "Tony"),
                        MinutesItem(text = "ANSI 256-color terminal scrollback verified in both Light and Dark modes.", who = "Alex"),
                    ),
                    decisions = listOf(
                        MinutesItem(text = "Retire embedded WebView as default for Knowledge while keeping the 1-pinch Web View escape hatch."),
                    ),
                    actions = listOf(
                        MinutesAction(id = "act-1", who = "Tony", what = "Verify read-only git diff viewer in Agent inspector", by = "Friday"),
                    ),
                    markdown = "# Weekly Spatial UX Sync\n\n- Native workbenches verified in Light and Dark Cloud Crystal.",
                ),
            )
            else -> KnowledgeDetail(
                kind = kind.wire,
                id = id,
                path = "${kind.wire}/$id.md",
                summary = "## ${entry?.name ?: id}\n\n${entry?.oneLine.orEmpty()}\n\n### Highlights\n- Native Cloud Crystal spatial workbenches with 1-pinch Web View escape hatch.\n- Real-time ServerEvent updates and per-window slice isolation.",
                links = demoEntries(KnowledgeKind.Topics),
            )
        }
        return KnowledgeDetailResponse(detail = detail)
    }

    fun demoSearch(query: String): List<KnowledgeHit> {
        val q = query.trim().lowercase()
        if (q.isEmpty()) return emptyList()
        return PrimaryKinds.flatMap { demoEntries(it) }
            .filter { entry ->
                entry.name.lowercase().contains(q) ||
                    entry.oneLine.orEmpty().lowercase().contains(q) ||
                    entry.tags.orEmpty().any { it.lowercase().contains(q) }
            }
            .map { entry ->
                val hitPath = when (KnowledgeKind.fromWire(entry.kind)) {
                    KnowledgeKind.Docs, KnowledgeKind.Recordings -> "${entry.kind}/${entry.id}.json"
                    else -> "${entry.kind}/${entry.id}/summary.md"
                }
                KnowledgeHit(
                    path = hitPath,
                    line = "${entry.name} — ${entry.oneLine.orEmpty()}",
                )
            }
    }

    fun demoSessionFiles(sessionKey: SessionKey): SpatialSessionFilesState {
        val files = listOf(
            SessionGitFile(
                path = "android/spacepro/src/main/kotlin/persona/spacepro/ui/SpatialMarkdown.kt",
                index = "M",
                worktree = ".",
                added = 42,
                deleted = 8,
            ),
            SessionGitFile(
                path = "android/spacepro/src/main/kotlin/persona/spacepro/ui/SpatialThemeTokens.kt",
                index = ".",
                worktree = "M",
                added = 29,
                deleted = 4,
            ),
            SessionGitFile(
                path = "android/spacepro/src/test/kotlin/persona/spacepro/SpaceProWave7KnowledgeFilesTest.kt",
                index = "?",
                worktree = "?",
                added = 118,
                deleted = 0,
            ),
        )
        val commits = listOf(
            SessionGitCommit(
                hash = "d5906761b92a44bcfe402724cf2861fa806f41c3",
                short = "d5906761",
                subject = "feat(spacepro): real-time ServerEvent parity and slice isolation",
                author = "Tony",
                date = "2026-12-17",
            ),
            SessionGitCommit(
                hash = "eede0e6a0ac28894c460247b7ea833c10bd3372d",
                short = "eede0e6a",
                subject = "feat(spacepro): ANSI terminal scrollback and lightbox drag-pan",
                author = "Tony",
                date = "2026-12-17",
            ),
        )
        return SpatialSessionFilesState(
            status = SessionGitStatus(
                isRepo = true,
                branch = "feat/${sessionKey.sessionId.take(12)}",
                ahead = 2,
                behind = 0,
                files = files,
                commits = commits,
            ),
            commits = commits,
        )
    }

    fun demoDiffFor(path: String): SessionGitDiff = SessionGitDiff(
        path = path,
        diff = """
            diff --git a/$path b/$path
            --- a/$path
            +++ b/$path
            @@ -12,5 +12,7 @@
             fun renderSpatialSurface() {
            -    val alpha = 0.85f
            +    val alpha = 0.92f
            +    val reduceMotion = LocalSpatialReduceMotion.current
                 applyCloudCrystal(alpha)
             }
        """.trimIndent(),
        truncated = false,
    )
}

/**
 * Coordinates Knowledge Base browsing/search/detail reads (`HttpKnowledgeRepository`) and
 * read-only Agent Session Files / Git Diff inspection (`HubSessionFiles`), guarded by [hubStorageLock]
 * and monotonic hub lifecycle generations.
 */
internal class SpatialKnowledgeAndFilesCoordinator(
    private val hubStorageLock: Any,
    private val state: MutableStateFlow<SpatialUiState>,
    private val defaultScope: CoroutineScope,
    private val currentGenLocked: () -> Long,
    private val activeScopeLocked: () -> CoroutineScope?,
    private val activeLiveConnectionLocked: () -> OkHttpHubConnection?,
    private val activeDemoHubLocked: () -> DemoHub?,
    private val activeHubScopeLocked: () -> HubScope?,
    private val activeTokenLocked: () -> String?,
    private val activeHubUrlLocked: () -> String?,
    private val isCurrentLiveConnection: (Long, OkHttpHubConnection) -> Boolean,
) {
    private var knowledgeListJob: Job? = null
    private var knowledgeSearchJob: Job? = null
    private var knowledgeDetailJob: Job? = null
    private val sessionFilesJobs = mutableMapOf<SessionKey, Job>()
    private val sessionDiffJobs = mutableMapOf<SessionKey, Job>()
    private val sessionDiffSeq = mutableMapOf<SessionKey, Long>()

    /** Cancels all in-flight jobs on hub teardown; caller MUST hold [hubStorageLock]. */
    fun clearLocked() {
        knowledgeListJob?.cancel()
        knowledgeListJob = null
        knowledgeSearchJob?.cancel()
        knowledgeSearchJob = null
        knowledgeDetailJob?.cancel()
        knowledgeDetailJob = null
        sessionFilesJobs.values.forEach { it.cancel() }
        sessionFilesJobs.clear()
        sessionDiffJobs.values.forEach { it.cancel() }
        sessionDiffJobs.clear()
        sessionDiffSeq.clear()
    }

    fun selectKnowledgeKind(kind: KnowledgeKind) {
        synchronized(hubStorageLock) {
            knowledgeDetailJob?.cancel()
            knowledgeDetailJob = null
            knowledgeListJob?.cancel()
            knowledgeListJob = null
            knowledgeSearchJob?.cancel()
            knowledgeSearchJob = null
            state.update {
                it.copy(
                    knowledge = it.knowledge.copy(
                        selectedKind = kind,
                        entries = emptyList(),
                        searchQuery = "",
                        searchHits = emptyList(),
                        searching = false,
                        searchError = null,
                        selectedEntryKey = null,
                        selectedDetail = null,
                        detailLoading = false,
                        error = null,
                    ),
                )
            }
        }
        refreshKnowledge(kind)
    }

    fun refreshKnowledge(kind: KnowledgeKind = state.value.knowledge.selectedKind) {
        val hubGen: Long
        val connection: OkHttpHubConnection?
        val demo: DemoHub?
        val scope: CoroutineScope
        val hubScope: HubScope?
        val token: String?
        val baseUrl: String?
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            connection = activeLiveConnectionLocked()
            demo = activeDemoHubLocked()
            scope = activeScopeLocked() ?: defaultScope
            hubScope = activeHubScopeLocked()
            token = activeTokenLocked()
            baseUrl = connection?.route?.value?.endpoint?.url ?: activeHubUrlLocked()
            knowledgeListJob?.cancel()
            state.update {
                it.copy(knowledge = it.knowledge.copy(selectedKind = kind, loading = true, error = null))
            }
        }

        if (demo != null && connection == null) {
            state.update {
                it.copy(
                    knowledge = it.knowledge.copy(
                        selectedKind = kind,
                        entries = SpatialKnowledgeFilesModel.demoEntries(kind),
                        loading = false,
                        error = null,
                    ),
                )
            }
            return
        }

        if (connection == null || hubScope == null || token == null || baseUrl == null) {
            state.update { it.copy(knowledge = it.knowledge.copy(loading = false)) }
            return
        }

        val job = scope.launch(Dispatchers.IO) {
            val result = runCatching {
                val repo = HttpKnowledgeRepository(
                    scope = hubScope,
                    baseUrl = baseUrl,
                    token = token,
                    client = connection.http.client,
                    isCurrent = { isCurrentLiveConnection(hubGen, connection) },
                )
                repo.list(kind).items
            }
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection) return@launch
                result.onSuccess { entries ->
                    state.update { current ->
                        if (current.knowledge.selectedKind != kind) return@update current
                        current.copy(
                            knowledge = current.knowledge.copy(
                                entries = entries,
                                loading = false,
                                error = null,
                            ),
                        )
                    }
                }.onFailure { err ->
                    if (err is CancellationException) throw err
                    state.update { current ->
                        current.copy(
                            knowledge = current.knowledge.copy(
                                loading = false,
                                error = SpatialErrorFormatting.formatUserFacingError(err, current.selectedLanguageTag),
                            ),
                        )
                    }
                }
            }
        }
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection) {
                knowledgeListJob = job
            } else {
                job.cancel()
            }
        }
    }

    fun updateKnowledgeSearch(query: String) {
        val trimmed = query.trim()
        val hubGen: Long
        val connection: OkHttpHubConnection?
        val demo: DemoHub?
        val scope: CoroutineScope
        val hubScope: HubScope?
        val token: String?
        val baseUrl: String?
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            connection = activeLiveConnectionLocked()
            demo = activeDemoHubLocked()
            scope = activeScopeLocked() ?: defaultScope
            hubScope = activeHubScopeLocked()
            token = activeTokenLocked()
            baseUrl = connection?.route?.value?.endpoint?.url ?: activeHubUrlLocked()
            knowledgeSearchJob?.cancel()
            state.update {
                it.copy(
                    knowledge = it.knowledge.copy(
                        searchQuery = query,
                        searchHits = emptyList(),
                        searching = trimmed.isNotEmpty() && connection != null,
                        searchError = null,
                    ),
                )
            }
        }
        if (trimmed.isEmpty()) return

        if (demo != null && connection == null) {
            state.update {
                it.copy(
                    knowledge = it.knowledge.copy(
                        searchHits = SpatialKnowledgeFilesModel.demoSearch(trimmed),
                        searching = false,
                        searchError = null,
                    ),
                )
            }
            return
        }

        if (connection == null || hubScope == null || token == null || baseUrl == null) {
            state.update { it.copy(knowledge = it.knowledge.copy(searching = false, searchError = null)) }
            return
        }

        val job = scope.launch(Dispatchers.IO) {
            delay(SEARCH_DEBOUNCE_MS)
            val result = runCatching {
                val repo = HttpKnowledgeRepository(
                    scope = hubScope,
                    baseUrl = baseUrl,
                    token = token,
                    client = connection.http.client,
                    isCurrent = { isCurrentLiveConnection(hubGen, connection) },
                )
                repo.search(trimmed)
            }
            val err = result.exceptionOrNull()
            if (err is CancellationException) throw err
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection) return@launch
                state.update { current ->
                    if (current.knowledge.searchQuery.trim() != trimmed) return@update current
                    if (result.isSuccess) {
                        current.copy(
                            knowledge = current.knowledge.copy(
                                searchHits = result.getOrThrow(),
                                searching = false,
                                searchError = null,
                            ),
                        )
                    } else {
                        current.copy(
                            knowledge = current.knowledge.copy(
                                searchHits = emptyList(),
                                searching = false,
                                searchError = SpatialErrorFormatting.formatUserFacingError(
                                    err!!,
                                    current.selectedLanguageTag,
                                ),
                            ),
                        )
                    }
                }
            }
        }
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection) {
                knowledgeSearchJob = job
            } else {
                job.cancel()
            }
        }
    }

    fun openKnowledgeEntry(kind: KnowledgeKind, id: String) {
        if (id.isBlank()) return
        val key = "${kind.wire}/$id"
        val hubGen: Long
        val connection: OkHttpHubConnection?
        val demo: DemoHub?
        val scope: CoroutineScope
        val hubScope: HubScope?
        val token: String?
        val baseUrl: String?
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            connection = activeLiveConnectionLocked()
            demo = activeDemoHubLocked()
            scope = activeScopeLocked() ?: defaultScope
            hubScope = activeHubScopeLocked()
            token = activeTokenLocked()
            baseUrl = connection?.route?.value?.endpoint?.url ?: activeHubUrlLocked()
            knowledgeDetailJob?.cancel()
            state.update {
                it.copy(
                    knowledge = it.knowledge.copy(
                        selectedEntryKey = key,
                        selectedDetail = null,
                        detailLoading = true,
                        error = null,
                    ),
                )
            }
        }

        if (demo != null && connection == null) {
            state.update {
                it.copy(
                    knowledge = it.knowledge.copy(
                        selectedEntryKey = key,
                        selectedDetail = SpatialKnowledgeFilesModel.demoDetail(kind, id),
                        detailLoading = false,
                        error = null,
                    ),
                )
            }
            return
        }

        if (connection == null || hubScope == null || token == null || baseUrl == null) {
            state.update { it.copy(knowledge = it.knowledge.copy(detailLoading = false)) }
            return
        }

        val job = scope.launch(Dispatchers.IO) {
            val result = runCatching {
                val repo = HttpKnowledgeRepository(
                    scope = hubScope,
                    baseUrl = baseUrl,
                    token = token,
                    client = connection.http.client,
                    isCurrent = { isCurrentLiveConnection(hubGen, connection) },
                )
                repo.entry(kind, id)
            }
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection) return@launch
                result.onSuccess { detail ->
                    state.update { current ->
                        if (current.knowledge.selectedEntryKey != key) return@update current
                        current.copy(
                            knowledge = current.knowledge.copy(
                                selectedDetail = detail,
                                detailLoading = false,
                                error = null,
                            ),
                        )
                    }
                }.onFailure { err ->
                    if (err is CancellationException) throw err
                    state.update { current ->
                        current.copy(
                            knowledge = current.knowledge.copy(
                                detailLoading = false,
                                error = SpatialErrorFormatting.formatUserFacingError(err, current.selectedLanguageTag),
                            ),
                        )
                    }
                }
            }
        }
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection) {
                knowledgeDetailJob = job
            } else {
                job.cancel()
            }
        }
    }

    fun closeKnowledgeEntry() {
        synchronized(hubStorageLock) {
            knowledgeDetailJob?.cancel()
            knowledgeDetailJob = null
        }
        state.update {
            it.copy(
                knowledge = it.knowledge.copy(
                    selectedEntryKey = null,
                    selectedDetail = null,
                    detailLoading = false,
                ),
            )
        }
    }

    fun refreshSessionFiles(sessionKey: SessionKey) {
        val hubGen: Long
        val connection: OkHttpHubConnection?
        val demo: DemoHub?
        val scope: CoroutineScope
        val cwd: String
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            connection = activeLiveConnectionLocked()
            demo = activeDemoHubLocked()
            scope = activeScopeLocked() ?: defaultScope
            cwd = state.value.sessions.firstOrNull { it.key == sessionKey }?.cwd.orEmpty()
            sessionFilesJobs.remove(sessionKey)?.cancel()
            state.update { current ->
                val prev = current.sessionFilesBySession[sessionKey] ?: SpatialSessionFilesState()
                current.copy(
                    sessionFilesBySession = current.sessionFilesBySession +
                        (sessionKey to prev.copy(loading = true, error = null)),
                )
            }
        }

        if (demo != null && connection == null) {
            state.update { current ->
                current.copy(
                    sessionFilesBySession = current.sessionFilesBySession +
                        (sessionKey to SpatialKnowledgeFilesModel.demoSessionFiles(sessionKey)),
                )
            }
            return
        }

        if (connection == null || cwd.isBlank()) {
            state.update { current ->
                val prev = current.sessionFilesBySession[sessionKey] ?: SpatialSessionFilesState()
                current.copy(
                    sessionFilesBySession = current.sessionFilesBySession +
                        (sessionKey to prev.copy(loading = false)),
                )
            }
            return
        }

        val job = scope.launch(Dispatchers.IO) {
            val result = runCatching {
                val filesApi = HubSessionFiles(connection)
                coroutineScope {
                    val statusReq = async { filesApi.status(sessionKey.machineId, cwd) }
                    val logReq = async { runCatching { filesApi.log(sessionKey.machineId, cwd, skip = 0, limit = 15).commits }.getOrNull() }
                    val status = statusReq.await()
                    val commits = logReq.await()?.takeIf { it.isNotEmpty() } ?: status.commits
                    status to commits
                }
            }
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection) return@launch
                result.onSuccess { (status, commits) ->
                    state.update { current ->
                        val prev = current.sessionFilesBySession[sessionKey] ?: SpatialSessionFilesState()
                        val stillPresent = prev.selectedDiffPath?.takeIf { path ->
                            status.files.any { it.path == path }
                        }
                        current.copy(
                            sessionFilesBySession = current.sessionFilesBySession + (
                                sessionKey to prev.copy(
                                    status = status,
                                    commits = commits,
                                    selectedDiffPath = stillPresent,
                                    selectedDiff = if (stillPresent != null) prev.selectedDiff else null,
                                    loading = false,
                                    error = null,
                                )
                            ),
                        )
                    }
                }.onFailure { err ->
                    if (err is CancellationException) throw err
                    state.update { current ->
                        val prev = current.sessionFilesBySession[sessionKey] ?: SpatialSessionFilesState()
                        current.copy(
                            sessionFilesBySession = current.sessionFilesBySession + (
                                sessionKey to prev.copy(
                                    loading = false,
                                    error = SpatialErrorFormatting.formatUserFacingError(err, current.selectedLanguageTag),
                                )
                            ),
                        )
                    }
                }
            }
        }
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection) {
                sessionFilesJobs[sessionKey] = job
            } else {
                job.cancel()
            }
        }
    }

    fun toggleSessionFileDiff(sessionKey: SessionKey, path: String, staged: Boolean) {
        if (path.isBlank()) return
        val existing = state.value.sessionFilesBySession[sessionKey]
        if (existing?.selectedDiffPath == path && existing.selectedDiffStaged == staged) {
            synchronized(hubStorageLock) {
                sessionDiffJobs.remove(sessionKey)?.cancel()
                sessionDiffSeq[sessionKey] = (sessionDiffSeq[sessionKey] ?: 0L) + 1L
                state.update { current ->
                    val prev = current.sessionFilesBySession[sessionKey] ?: return@update current
                    current.copy(
                        sessionFilesBySession = current.sessionFilesBySession + (
                            sessionKey to prev.copy(
                                selectedDiffPath = null,
                                selectedDiffStaged = false,
                                selectedDiff = null,
                                diffLoading = false,
                            )
                        ),
                    )
                }
            }
            return
        }

        val hubGen: Long
        val connection: OkHttpHubConnection?
        val demo: DemoHub?
        val scope: CoroutineScope
        val cwd: String
        val diffSeq: Long
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            connection = activeLiveConnectionLocked()
            demo = activeDemoHubLocked()
            scope = activeScopeLocked() ?: defaultScope
            cwd = state.value.sessions.firstOrNull { it.key == sessionKey }?.cwd.orEmpty()
            sessionDiffJobs.remove(sessionKey)?.cancel()
            diffSeq = (sessionDiffSeq[sessionKey] ?: 0L) + 1L
            sessionDiffSeq[sessionKey] = diffSeq
            state.update { current ->
                val prev = current.sessionFilesBySession[sessionKey] ?: SpatialSessionFilesState()
                current.copy(
                    sessionFilesBySession = current.sessionFilesBySession + (
                        sessionKey to prev.copy(
                            selectedDiffPath = path,
                            selectedDiffStaged = staged,
                            selectedDiff = null,
                            diffLoading = true,
                        )
                    ),
                )
            }
        }

        if (demo != null && connection == null) {
            state.update { current ->
                val prev = current.sessionFilesBySession[sessionKey] ?: SpatialSessionFilesState()
                current.copy(
                    sessionFilesBySession = current.sessionFilesBySession + (
                        sessionKey to prev.copy(
                            selectedDiffPath = path,
                            selectedDiffStaged = staged,
                            selectedDiff = SpatialKnowledgeFilesModel.demoDiffFor(path),
                            diffLoading = false,
                        )
                    ),
                )
            }
            return
        }

        if (connection == null || cwd.isBlank()) {
            state.update { current ->
                val prev = current.sessionFilesBySession[sessionKey] ?: SpatialSessionFilesState()
                current.copy(
                    sessionFilesBySession = current.sessionFilesBySession + (
                        sessionKey to prev.copy(diffLoading = false)
                    ),
                )
            }
            return
        }

        val job = scope.launch(Dispatchers.IO) {
            val result = runCatching {
                HubSessionFiles(connection).diff(sessionKey.machineId, cwd, path, staged)
            }
            val err = result.exceptionOrNull()
            if (err is CancellationException) throw err
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection) return@launch
                if (sessionDiffSeq[sessionKey] != diffSeq) return@launch
                state.update { current ->
                    val prev = current.sessionFilesBySession[sessionKey] ?: return@update current
                    if (prev.selectedDiffPath != path || prev.selectedDiffStaged != staged) return@update current
                    current.copy(
                        sessionFilesBySession = current.sessionFilesBySession + (
                            sessionKey to prev.copy(
                                selectedDiff = result.getOrNull(),
                                diffLoading = false,
                                error = err?.let {
                                    SpatialErrorFormatting.formatUserFacingError(it, current.selectedLanguageTag)
                                },
                            )
                        ),
                    )
                }
            }
        }
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && sessionDiffSeq[sessionKey] == diffSeq) {
                sessionDiffJobs[sessionKey] = job
            } else {
                job.cancel()
            }
        }
    }

    companion object {
        private const val SEARCH_DEBOUNCE_MS = 250L
    }
}
