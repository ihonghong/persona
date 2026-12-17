package persona.spacepro.state

import android.content.Context
import androidx.core.content.edit
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.booleanOrNull
import kotlinx.serialization.json.buildJsonArray
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.contentOrNull
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.put
import persona.core.contracts.JsonCodec
import persona.core.contracts.SessionKey

/**
 * Persisted spatial desk layout for a PICO Space Pro hub: remembers companion windows (detached Agents,
 * Remote Screen computer, Overview glance) and per-hub cockpit desk preferences (sidebar collapsed,
 * active assistant chat, machine/agent filter) for 1-pinch restore.
 */
data class SpatialWorkspaceSnapshot(
    val detachedAgentKey: SessionKey? = null,
    val remoteScreenMachineId: String? = null,
    val overviewOpen: Boolean = false,
    val detachedAgentKeys: List<SessionKey> = detachedAgentKey?.let(::listOf).orEmpty(),
    val sidebarCollapsed: Boolean? = null,
    val activeAssistantSessionKey: SessionKey? = null,
    val selectedMachineId: String? = null,
    val agentFilter: AgentQuickFilter? = null,
) {
    /** Normalized distinct detached agent list bounded to [MAX_DETACHED_AGENTS]. */
    val normalizedDetachedKeys: List<SessionKey>
        get() = buildList {
            detachedAgentKey?.let { if (it.machineId.isNotBlank() && it.sessionId.isNotBlank()) add(it) }
            detachedAgentKeys.forEach { k ->
                if (k.machineId.isNotBlank() && k.sessionId.isNotBlank() && k !in this) add(k)
            }
        }.take(MAX_DETACHED_AGENTS)

    val hasCompanionTarget: Boolean
        get() = normalizedDetachedKeys.isNotEmpty() || !remoteScreenMachineId.isNullOrBlank() || overviewOpen

    val hasAnyPreference: Boolean
        get() = hasCompanionTarget ||
            sidebarCollapsed != null ||
            activeAssistantSessionKey != null ||
            !selectedMachineId.isNullOrBlank() ||
            agentFilter != null

    companion object {
        const val MAX_DETACHED_AGENTS = 4
    }
}

/** Pure Kotlin per-hub JSON codec + SharedPreferences wrapper resilient to corrupted/partial stored data. */
object SpatialWorkspacePrefs {
    private const val PREFS_NAME = "persona_spacepro_workspace"
    private const val KEY_SNAPSHOT_LEGACY = "spatial_workspace_snapshot_v1"
    private const val KEY_SNAPSHOT_HUB_PREFIX = "spatial_workspace_snapshot_v2_"

    /** Derives a safe per-hub SharedPreferences key; null/blank hubId uses the legacy key. */
    fun storageKeyForHub(hubId: String?): String {
        val clean = hubId?.trim()?.takeIf(String::isNotEmpty) ?: return KEY_SNAPSHOT_LEGACY
        val safe = clean.replace(Regex("[^A-Za-z0-9._-]"), "_").take(96)
        return if (safe.isEmpty()) KEY_SNAPSHOT_LEGACY else "$KEY_SNAPSHOT_HUB_PREFIX$safe"
    }

    fun encode(snapshot: SpatialWorkspaceSnapshot): String = buildJsonObject {
        val detached = snapshot.normalizedDetachedKeys
        detached.firstOrNull()?.let { key ->
            put("agent_machine_id", key.machineId)
            put("agent_session_id", key.sessionId)
        }
        if (detached.isNotEmpty()) {
            put(
                "detached_agents",
                buildJsonArray {
                    detached.forEach { key ->
                        add(
                            buildJsonObject {
                                put("machine_id", key.machineId)
                                put("session_id", key.sessionId)
                            },
                        )
                    }
                },
            )
        }
        snapshot.remoteScreenMachineId?.trim()?.takeIf(String::isNotEmpty)?.let { machineId ->
            put("screen_machine_id", machineId)
        }
        put("overview_open", snapshot.overviewOpen)
        snapshot.sidebarCollapsed?.let { put("sidebar_collapsed", it) }
        snapshot.activeAssistantSessionKey?.let { key ->
            if (key.machineId.isNotBlank() && key.sessionId.isNotBlank()) {
                put("assistant_machine_id", key.machineId)
                put("assistant_session_id", key.sessionId)
            }
        }
        snapshot.selectedMachineId?.trim()?.takeIf(String::isNotEmpty)?.let { put("selected_machine_id", it) }
        snapshot.agentFilter?.let { put("agent_filter", it.name) }
    }.toString()

    fun decode(raw: String?): SpatialWorkspaceSnapshot? {
        val text = raw?.trim()?.takeIf(String::isNotEmpty) ?: return null
        val obj = runCatching { JsonCodec.parseToJsonElement(text).jsonObject }.getOrNull() ?: return null
        val primaryMachine = obj.stringField("agent_machine_id")
        val primarySession = obj.stringField("agent_session_id")
        val primaryKey = if (primaryMachine != null && primarySession != null) {
            SessionKey(primaryMachine, primarySession)
        } else {
            null
        }
        val listKeys = buildList {
            primaryKey?.let(::add)
            (obj["detached_agents"] as? JsonArray)?.forEach { elem ->
                val item = elem as? JsonObject ?: return@forEach
                val m = item.stringField("machine_id")
                val s = item.stringField("session_id")
                if (m != null && s != null) {
                    val key = SessionKey(m, s)
                    if (key !in this) add(key)
                }
            }
        }.take(SpatialWorkspaceSnapshot.MAX_DETACHED_AGENTS)

        val screenMachineId = obj.stringField("screen_machine_id")
        val overview = (obj["overview_open"] as? JsonPrimitive)?.booleanOrNull ?: false
        val sidebarCollapsed = (obj["sidebar_collapsed"] as? JsonPrimitive)?.booleanOrNull
        val asstMachine = obj.stringField("assistant_machine_id")
        val asstSession = obj.stringField("assistant_session_id")
        val activeAssistant = if (asstMachine != null && asstSession != null) {
            SessionKey(asstMachine, asstSession)
        } else {
            null
        }
        val selectedMachineId = obj.stringField("selected_machine_id")
        val agentFilter = obj.stringField("agent_filter")?.let { name ->
            AgentQuickFilter.entries.firstOrNull { it.name.equals(name, ignoreCase = true) }
        }
        val snapshot = SpatialWorkspaceSnapshot(
            detachedAgentKey = listKeys.firstOrNull(),
            remoteScreenMachineId = screenMachineId,
            overviewOpen = overview,
            detachedAgentKeys = listKeys,
            sidebarCollapsed = sidebarCollapsed,
            activeAssistantSessionKey = activeAssistant,
            selectedMachineId = selectedMachineId,
            agentFilter = agentFilter,
        )
        return snapshot.takeIf { it.hasAnyPreference }
    }

    /** Filters [snapshot] strictly against live [state] so stale or foreign-hub targets are never reopened. */
    fun resolveAvailable(snapshot: SpatialWorkspaceSnapshot?, state: SpatialUiState): SpatialWorkspaceSnapshot? {
        if (snapshot == null || state.workspaceMode == WorkspaceMode.Unpaired) return null
        val validDetached = snapshot.normalizedDetachedKeys.filter { key ->
            state.sessions.any { !it.assistant && it.key == key }
        }
        val validScreen = snapshot.remoteScreenMachineId?.takeIf { id ->
            state.machines.any { it.id == id && it.online }
        }
        val validOverview = snapshot.overviewOpen
        val validAssistant = snapshot.activeAssistantSessionKey?.takeIf { key ->
            state.sessions.any { it.assistant && it.key == key }
        }
        val validMachine = snapshot.selectedMachineId?.takeIf { id ->
            state.machines.any { it.id == id }
        }
        val resolved = SpatialWorkspaceSnapshot(
            detachedAgentKey = validDetached.firstOrNull(),
            remoteScreenMachineId = validScreen,
            overviewOpen = validOverview,
            detachedAgentKeys = validDetached,
            sidebarCollapsed = snapshot.sidebarCollapsed,
            activeAssistantSessionKey = validAssistant,
            selectedMachineId = validMachine,
            agentFilter = snapshot.agentFilter,
        )
        return resolved.takeIf { it.hasCompanionTarget }
    }

    fun load(context: Context, hubId: String? = null): SpatialWorkspaceSnapshot? = runCatching {
        val prefs = context.applicationContext.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
        val key = storageKeyForHub(hubId)
        val raw = prefs.getString(key, null)
        decode(raw)
    }.getOrNull()

    fun save(context: Context, snapshot: SpatialWorkspaceSnapshot, hubId: String? = null) {
        val _ = runCatching {
            val key = storageKeyForHub(hubId)
            context.applicationContext
                .getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
                .edit {
                    if (snapshot.hasAnyPreference) {
                        putString(key, encode(snapshot))
                    } else {
                        remove(key)
                    }
                }
        }
    }

    private fun JsonObject.stringField(key: String): String? =
        (this[key] as? JsonPrimitive)?.takeIf(JsonPrimitive::isString)?.contentOrNull?.trim()?.takeIf(String::isNotEmpty)
}
