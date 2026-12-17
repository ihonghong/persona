package persona.spacepro.state

import persona.core.contracts.Machine
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.Todo
import persona.core.contracts.TodoState
import persona.core.contracts.parseTime
import persona.core.contracts.state
import java.time.Instant
import java.time.LocalDate
import java.time.ZoneId
import java.time.temporal.ChronoUnit
import kotlin.math.roundToInt

/** Where a follow-up's due day stands against today, as the web Overview's `dueOf` (web/src/lib/morning.ts). */
enum class GlanceDue { Overdue, Today, Soon, Later }

data class GlanceDone(val id: String, val title: String, val at: Instant?)

data class GlanceFollow(val id: String, val title: String, val due: GlanceDue?, val dueDay: LocalDate?, val waiting: Boolean)

/** One computer: online, and its latest CPU and memory in percent (null until the hub reports a sample). */
data class GlanceComputer(val id: String, val name: String, val online: Boolean, val cpuPercent: Int?, val memoryPercent: Int?)

/**
 * The Overview glance window's content (#21529): the web Overview's morning glance in a compact form. Done yesterday,
 * what to follow up (overdue marked), the computers with their load, today's and yesterday's tokens, and how many
 * things need the user now. Everything is read from what the hub already sends; nothing here changes anything.
 */
data class OverviewGlance(
    val connected: Boolean,
    val doneYesterday: List<GlanceDone>,
    val doneYesterdayCount: Int,
    val followUps: List<GlanceFollow>,
    /** Open overdue to-dos the list has no place for (beyond [MAX_OVERDUE], or overdue longer than [STALE_AFTER_DAYS]). */
    val moreOverdueCount: Int,
    val computers: List<GlanceComputer>,
    val tokensToday: Long,
    val tokensYesterday: Long,
    val needsYouCount: Int,
) {
    val onlineCount: Int get() = computers.count { it.online }
    val overdueCount: Int get() = followUps.count { it.due == GlanceDue.Overdue } + moreOverdueCount

    companion object {
        /** Overdue longer than this is a backlog, not this morning's follow-up (web `STALE_AFTER_DAYS`). */
        const val STALE_AFTER_DAYS = 7L
        /** At most this many follow-up rows go to overdue to-dos (web `MAX_OVERDUE`). */
        const val MAX_OVERDUE = 3
        /** A glance is short: fewer rows than the web page's six. */
        const val MAX_FOLLOW_ROWS = 4
        const val MAX_DONE_ROWS = 3
        const val MAX_COMPUTER_ROWS = 4

        fun from(state: SpatialUiState, now: Instant = Instant.now(), zone: ZoneId = ZoneId.systemDefault()): OverviewGlance =
            from(state.toOverviewWindowSlice(), now, zone)

        internal fun from(
            slice: OverviewWindowSlice,
            now: Instant = Instant.now(),
            zone: ZoneId = ZoneId.systemDefault(),
        ): OverviewGlance {
            val today = now.atZone(zone).toLocalDate()
            val sessionsByKey = slice.sessions.associateBy(Session::key)
            val done = doneYesterday(slice.todos, today, zone)
            val follow = followUps(slice.todos, today, zone) { key -> sessionsByKey[key] }
            return OverviewGlance(
                connected = slice.connected,
                doneYesterday = done.take(MAX_DONE_ROWS),
                doneYesterdayCount = done.size,
                followUps = follow.rows,
                moreOverdueCount = follow.moreOverdue,
                computers = computers(slice.machines, slice.machineLoads),
                tokensToday = slice.tokenUsage.recentDays.firstOrNull { it.date == today.toString() }?.total ?: 0L,
                tokensYesterday = slice.tokenUsage.recentDays.firstOrNull { it.date == today.minusDays(1).toString() }?.total ?: 0L,
                needsYouCount = slice.needsYouCount,
            )
        }

        /** To-dos closed yesterday in [zone], newest first; a cancelled one was not done. */
        fun doneYesterday(todos: List<Todo>, today: LocalDate, zone: ZoneId): List<GlanceDone> {
            val yesterday = today.minusDays(1)
            return todos.asSequence()
                .filter { !it.isCancelled }
                .mapNotNull { todo -> todo.done?.let { at -> todo to at } }
                .filter { (_, at) -> at.atZone(zone).toLocalDate() == yesterday }
                .sortedByDescending { (_, at) -> at }
                .map { (todo, at) -> GlanceDone(todo.id, todo.title, at) }
                .toList()
        }

        data class FollowList(val rows: List<GlanceFollow>, val moreOverdue: Int)

        /**
         * What to follow up, the most pressing first, as the web's `followRows`: overdue to-dos of the last week (the
         * latest first, at most [MAX_OVERDUE]), then those due today or in the next three days, then those handed back
         * or waiting on someone. A to-do overdue longer, or one more overdue than the list takes, is only counted.
         */
        fun followUps(
            todos: List<Todo>,
            today: LocalDate,
            zone: ZoneId,
            max: Int = MAX_FOLLOW_ROWS,
            sessionLookup: (SessionKey) -> Session?,
        ): FollowList {
            val overdue = mutableListOf<GlanceFollow>()
            val rest = mutableListOf<GlanceFollow>()
            var stale = 0
            for (todo in todos) {
                if (todo.isDone) continue
                val day = dueDay(todo, zone)
                val due = day?.let { dueOf(it, today) }
                val waiting = todo.wait != null
                val row = GlanceFollow(todo.id, todo.title, due, day, waiting)
                when {
                    due == GlanceDue.Overdue ->
                        if (ChronoUnit.DAYS.between(day, today) > STALE_AFTER_DAYS) stale++ else overdue += row
                    due != null && due != GlanceDue.Later -> rest += row
                    waiting || todo.state(sessionLookup) == TodoState.FollowUp -> rest += row
                }
            }
            overdue.sortByDescending { it.dueDay }
            rest.sortWith(compareBy<GlanceFollow>({ rank(it.due) }, { it.dueDay ?: LocalDate.MAX }))
            val rows = (overdue.take(MAX_OVERDUE) + rest).take(max)
            return FollowList(rows, (overdue.size - MAX_OVERDUE).coerceAtLeast(0) + stale)
        }

        private fun rank(due: GlanceDue?) = when (due) {
            GlanceDue.Today -> 0
            GlanceDue.Soon -> 1
            GlanceDue.Later -> 2
            else -> 3
        }

        /** The local day a to-do is due: its `due_at` moment's day in [zone], else its `due_date`. */
        fun dueDay(todo: Todo, zone: ZoneId): LocalDate? =
            parseTime(todo.dueAt)?.atZone(zone)?.toLocalDate() ?: todo.dueDay

        fun dueOf(day: LocalDate, today: LocalDate): GlanceDue {
            val days = ChronoUnit.DAYS.between(today, day)
            return when {
                days < 0 -> GlanceDue.Overdue
                days == 0L -> GlanceDue.Today
                days <= 3 -> GlanceDue.Soon
                else -> GlanceDue.Later
            }
        }

        /** Online computers first, by name; each with its latest CPU and memory. */
        fun computers(machines: List<Machine>, parity: HubParitySnapshot): List<GlanceComputer> =
            computers(machines, parity.machineLoads)

        internal fun computers(
            machines: List<Machine>,
            machineLoads: Map<String, persona.core.contracts.MetricSample>,
        ): List<GlanceComputer> = machines
            .sortedWith(compareBy<Machine>({ !it.online }, { it.displayName.lowercase() }))
            .map { m ->
                val sample = machineLoads[m.id]?.takeIf { m.online }
                GlanceComputer(
                    id = m.id,
                    name = m.displayName,
                    online = m.online,
                    cpuPercent = sample?.cpu?.roundToInt()?.coerceIn(0, 100),
                    memoryPercent = percent(sample?.memUsed, sample?.memTotal),
                )
            }

        private fun percent(used: Long?, total: Long?): Int? =
            if (used == null || total == null || total <= 0L) null else ((used * 100.0) / total).roundToInt().coerceIn(0, 100)
    }
}

/** Load colouring as the web Overview's `loadTone`: 90 % and over is high, 75 % and over is raised. */
enum class GlanceLoad { Normal, Raised, High;
    companion object {
        fun of(percent: Int?): GlanceLoad = when {
            percent == null -> Normal
            percent >= 90 -> High
            percent >= 75 -> Raised
            else -> Normal
        }
    }
}
