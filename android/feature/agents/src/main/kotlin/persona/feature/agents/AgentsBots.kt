package persona.feature.agents

import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.lazy.LazyListScope
import androidx.compose.foundation.lazy.itemsIndexed
import androidx.compose.runtime.Composable
import androidx.compose.runtime.remember
import androidx.compose.ui.Modifier
import androidx.compose.ui.res.pluralStringResource
import androidx.compose.ui.res.stringResource
import androidx.navigation3.runtime.NavKey
import java.time.Instant
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.collectLatest
import kotlinx.coroutines.flow.combine
import kotlinx.coroutines.flow.onStart
import kotlinx.coroutines.flow.update
import persona.core.contracts.SessionKey
import persona.core.contracts.api.AgentBot
import persona.core.contracts.api.AgentBotStatus
import persona.core.contracts.api.AgentBots
import persona.core.designsystem.AgentBotRow
import persona.core.designsystem.AgentTreeHeader
import persona.core.designsystem.GroupPosition
import persona.core.designsystem.Status
import persona.core.designsystem.Tokens
import persona.core.designsystem.agentMark
import persona.core.designsystem.icons.PersonaIcons
import persona.core.domain.sort.AgentBotLine
import persona.core.domain.sort.AgentQuickFilter
import persona.core.domain.sort.activeAt
import persona.core.domain.sort.agentBotRows
import persona.core.domain.sort.asSession
import persona.core.domain.sort.line
import persona.core.domain.sort.waitsForYou
import persona.core.designsystem.R as Ds

// The Bots section at the top of the Agents list (docs/android/android.md "Bots").

/** What the section draws: the user's bots in the hub's order, and whether it is folded. A page without one has no bot to show. */
internal data class AgentBotsSection(
    val rows: List<AgentBot>, val folded: Boolean = false,
    /** The chat last opened from its bot's row, not from its own row in the list. */
    val opened: SessionKey? = null,
) {
    /** One row is lit beside an open chat, the one it was opened from: here its bot's. */
    fun lights(detail: NavKey?): Boolean = opened != null && !folded && isSessionSelected(detail, opened) && rows.any { it.chat == opened }
}

/**
 * The page with the section on it: the paired hubs' [bots] under the page's own search, filters, assistant and hub group.
 * None in History, which lists what has ended.
 */
internal fun AgentsPageState.withBots(
    bots: List<AgentBot>, folded: Boolean = false, opened: SessionKey? = null, now: Instant = Instant.now(),
): AgentsPageState {
    val leftOut = botsLeftOut ?: return this
    if (bots.isEmpty()) return this
    val rows = agentBotRows(bots.filter { it.machineId !in leftOut }, settings.copy(now = now)) { id -> machines.firstOrNull { it.id == id }?.displayName }
    return if (rows.isEmpty()) this else copy(bots = AgentBotsSection(rows, folded, opened))
}

/** The section while the list holds still under a scroll: only what begins or stops needing the user lands, in its place. */
internal fun AgentBotsSection.landCritical(latest: AgentBotsSection?): AgentBotsSection {
    val now = latest?.rows.orEmpty().associateBy(AgentBot::itemKey)
    val landed = rows.map { held -> now[held.itemKey]?.takeIf { it.waitsForYou != held.waitsForYou || it.needsYou != held.needsYou } ?: held }
    return if (landed == rows) this else copy(rows = landed)
}

/** The bots answer the search or the filter by themselves: the list says nothing of finding no session. */
internal val AgentsPageState.botsAnswer: Boolean
    get() = bots != null && (settings.query.isNotBlank() || settings.quick != AgentQuickFilter.All)

/** The paired hubs' bots for the Agents list, and the section's fold: kept on this phone, forgotten with a search that made it. */
internal class AgentBotsState(private val service: AgentBots, private val preferences: AgentsPreferences) {
    /** The section's last taps: its fold, ahead of its save or for the search it was made in, with the page build that shows it; the chat opened. */
    private data class Tap(val kept: Boolean? = null, val inSearch: String? = null, val epoch: Int = 0, val opened: SessionKey? = null)
    private val tap = MutableStateFlow(Tap())

    /** Adds the section to each page as it is built, and to the last one when only the bots change. The list never waits for them. */
    fun joinTo(pages: Flow<AgentsPageState>): Flow<AgentsPageState> {
        val inputs = combine<_, _, _, Triple<List<AgentBot>, Boolean, Tap>?>(service.bots, preferences.botsFolded, tap, ::Triple).onStart { emit(null) }
        return combine(pages, inputs) { page, input ->
            val (bots, kept, tapped) = input ?: return@combine page
            val query = page.settings.query
            // A search opens every section while it runs, as the list's own folds do.
            val folded = if (query.isEmpty()) tapped.kept ?: kept else tapped.inSearch == query
            page.withBots(bots, folded, tapped.opened).copy(tapEpoch = maxOf(page.tapEpoch, tapped.epoch))
        }
    }

    fun fold(folded: Boolean, query: String, epoch: Int) = tap.update {
        if (query.isEmpty()) it.copy(kept = folded, epoch = epoch) else it.copy(inSearch = query.takeIf { folded }, epoch = epoch)
    }

    /** The chat opened from its bot's row; null once a row of the list is opened instead. */
    fun opened(chat: SessionKey?) = tap.update { it.copy(opened = chat) }

    /** Keeps the bots current while a screen shows them; each [refresh] reads them again. */
    suspend fun follow(refresh: Flow<Int>) = refresh.collectLatest { service.follow() }
}

/** The section's heading and, while it is open, a row for each bot. */
internal fun LazyListScope.agentsBotsItems(
    section: AgentBotsSection?, now: Instant, detail: NavKey?, onFold: () -> Unit, onOpen: (AgentBot) -> Unit,
) {
    if (section == null) return
    val rows = section.rows
    // A step under the section, folded or open, before what the list goes on with.
    fun below(end: Boolean) = if (end) Modifier.padding(bottom = Tokens.Space.s) else Modifier
    item("bots", contentType = "section") {
        AgentTreeHeader(stringResource(R.string.agents_bots), section.folded, onFold, below(section.folded), first = true, icon = PersonaIcons.personalAgents,
            counts = listOf(Status.NeedsYou to rows.count(AgentBot::waitsForYou),
                Status.Working to rows.count { it.status == AgentBotStatus.Working && !it.waitsForYou }),
            count = rows.size, countLabel = pluralStringResource(R.plurals.agents_bots_count, rows.size, rows.size))
    }
    if (!section.folded) itemsIndexed(rows, key = { _, bot -> bot.itemKey }, contentType = { _, _ -> "bot" }) { index, bot ->
        val last = index == rows.lastIndex
        BotRow(bot, now, GroupPosition(first = index == 0, last = last), selected = bot.chat?.let { isSessionSelected(detail, it) } == true,
            onOpen = { onOpen(bot) }, modifier = below(last))
    }
}

/** Two paired hubs may each have a bot of one id, on computers of their own. */
private val AgentBot.itemKey: String get() = "bot:$machineId/$id"

@Composable
private fun BotRow(bot: AgentBot, now: Instant, position: GroupPosition, selected: Boolean, onOpen: () -> Unit, modifier: Modifier) {
    val line = bot.line
    val preview = (line as? AgentBotLine.Words)?.text
    val time = relativeTime(agentResources(), bot.activeAt, now)
    // Read as one: its name, its state, how much needs the user, then the words the row shows.
    val needsYou = stringResource(Ds.string.designsystem_status_needs_you)
    val spoken = listOfNotNull(
        bot.name,
        bot.status.words.takeUnless { bot.status == AgentBotStatus.NeedsYou && bot.needsYou > 0 },
        if (bot.needsYou > 0) stringResource(Ds.string.designsystem_count_spoken, needsYou, bot.needsYou) else null,
        preview,
        time.takeIf { bot.needsYou == 0 && it.isNotEmpty() },
    ).joinToString(stringResource(Ds.string.designsystem_separator))
    val mark = remember(bot) { if (bot.agent == null) null else bot.asSession.agentMark }
    AgentBotRow(bot.id, bot.name, bot.status.tone, spoken, onOpen, modifier, agentMark = mark,
        statusText = (line as? AgentBotLine.State)?.status?.words, preview = preview, waiting = bot.needsYou, time = time,
        position = position, selected = selected)
}

/** A bot's state in the list's colors: a paused one is as quiet as an idle one. */
private val AgentBotStatus.tone: Status get() = when (this) {
    AgentBotStatus.NeedsYou -> Status.NeedsYou
    AgentBotStatus.Working -> Status.Working
    AgentBotStatus.Paused, AgentBotStatus.Idle -> Status.Idle
    AgentBotStatus.Unavailable -> Status.Offline
}

/** A bot's state in words: the list's own, and the word for a computer that is offline for one out of reach. */
private val AgentBotStatus.words: String @Composable get() = stringResource(when (this) {
    AgentBotStatus.NeedsYou -> Ds.string.designsystem_status_needs_you
    AgentBotStatus.Working -> Ds.string.designsystem_status_working
    AgentBotStatus.Paused -> R.string.agents_bot_paused
    AgentBotStatus.Idle -> Ds.string.designsystem_core_phase_idle
    AgentBotStatus.Unavailable -> Ds.string.designsystem_offline
})
