package persona.spacepro.state

import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineDispatcher
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.CoroutineStart
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch
import persona.core.contracts.Machine
import persona.core.contracts.SessionKey
import persona.core.contracts.api.FinishedPane
import persona.core.contracts.api.FinishedPanes
import persona.core.contracts.api.HomeShellFailureKind
import persona.core.contracts.api.MAX_TAB_LABEL_LENGTH
import persona.core.contracts.api.NewPaneTab
import persona.core.contracts.api.PANE_CWD_FEATURE
import persona.core.contracts.api.PANE_HOME_SPACE_FEATURE
import persona.core.contracts.api.PaneAbilities
import persona.core.contracts.api.PaneGitOp
import persona.core.contracts.api.PaneGitResult
import persona.core.contracts.api.PaneHost
import persona.core.contracts.api.PaneItem
import persona.core.contracts.api.PaneSpace
import persona.core.contracts.api.PaneSpaceRole
import persona.core.contracts.api.PaneSplitDirection
import persona.core.contracts.api.PaneTab
import persona.core.contracts.api.PanesResponse
import persona.core.contracts.api.TerminalAddress
import persona.core.contracts.api.TerminalPanes
import persona.core.contracts.api.normalizeTabLabel
import persona.core.demo.DemoHub
import persona.core.domain.engines.HostAbilities
import persona.core.domain.engines.HostAbilitiesSnapshot
import persona.core.hub.HttpTerminalPanes
import persona.core.hub.OkHttpHubConnection

/** Last confirmed terminal-pane operation receipt for one computer. */
data class SpatialTerminalPaneFeedback(
    val code: String,
    val count: Int = 0,
    val seq: Long,
)

/** Redacted receipt from a Wave 47 `POST /api/v1/machines/{mid}/panes/git` operation. */
data class SpatialTerminalGitReceipt(
    val op: PaneGitOp,
    val outcome: String,
    val message: String,
    val outputPreview: String,
    val seq: Long,
) {
    override fun toString(): String =
        "SpatialTerminalGitReceipt(op=$op, outcome=$outcome, seq=$seq, hasMessage=${message.isNotEmpty()}, hasOutput=${outputPreview.isNotEmpty()})"
}

/** One tab bucket with all panes belonging to it (including synthetic buckets for unlisted tab IDs). */
data class GroupedTerminalTab(
    val tab: PaneTab,
    val panes: List<PaneItem>,
)

/** One workspace bucket with all tabs and panes belonging to it (including unlisted workspaces/tabs). */
data class GroupedTerminalSpace(
    val space: PaneSpace,
    val tabs: List<GroupedTerminalTab>,
    val isSyntheticEmpty: Boolean = false,
)

/** Shared Wave 47 per-pane terminal display preferences and off-UI-thread search projection. */
data class SpatialTerminalViewPrefs(
    val fontZoom: Float = SpatialTerminalV2Model.DEFAULT_FONT_ZOOM,
    val searchOpen: Boolean = false,
    val searchQuery: String = "",
    val activeMatchIndex: Int = -1,
    val matches: List<TerminalSearchMatch> = emptyList(),
    val matchesByLine: Map<Int, List<TerminalSearchMatch>> = emptyMap(),
    val matchedSnapshotLinesRef: List<String>? = null,
    // P2-04(R17): Monotonic sequence bumped only on explicit user search navigation (query change / Next / Prev).
    val searchNavigationSeq: Long = 0L,
) {
    val activeMatch: TerminalSearchMatch?
        get() = matches.getOrNull(activeMatchIndex)
}

/**
 * Spatial state for Wave 16 native standalone terminal panes browser & Home Shell:
 * per-computer pane inventory, reported [HostAbilitiesSnapshot], in-flight load/mutation fences,
 * 2-step Close Finished preview candidates, and scoped error/feedback notices.
 */
data class SpatialTerminalPanesState(
    val available: Boolean = false,
    val homeSpaceAvailable: Boolean = false,
    val openInFolderAvailable: Boolean = false,
    val newSpaceAvailable: Boolean = true,
    val canWrite: Boolean = true,
    val panesByMachine: Map<String, PanesResponse> = emptyMap(),
    val hostAbilities: HostAbilitiesSnapshot = HostAbilitiesSnapshot.EMPTY,
    val loadingMachines: Set<String> = emptySet(),
    val busyMachines: Set<String> = emptySet(),
    val errorsByMachine: Map<String, String> = emptyMap(),
    val feedbackByMachine: Map<String, SpatialTerminalPaneFeedback> = emptyMap(),
    val gitReceiptByMachine: Map<String, SpatialTerminalGitReceipt> = emptyMap(),
    val finishedPreviewByMachine: Map<String, FinishedPanes> = emptyMap(),
    // P2-05(R19): Mirror coordinator pending-launch pane IDs so UI disables/hides Run Agent until reconciled.
    val pendingLaunchPanesByMachine: Map<String, Set<String>> = emptyMap(),
    val viewPrefsByPane: Map<SessionKey, SpatialTerminalViewPrefs> = emptyMap(),
    val feedbackCounter: Long = 0L,
) {
    fun viewPrefsFor(key: SessionKey): SpatialTerminalViewPrefs =
        viewPrefsByPane[key] ?: SpatialTerminalViewPrefs()
    fun isLoading(machineId: String): Boolean = machineId in loadingMachines

    fun isBusy(machineId: String): Boolean = machineId in busyMachines

    fun responseFor(machineId: String): PanesResponse? = panesByMachine[machineId]

    fun errorFor(machineId: String): String? = errorsByMachine[machineId]

    fun feedbackFor(machineId: String): SpatialTerminalPaneFeedback? = feedbackByMachine[machineId]

    fun gitReceiptFor(machineId: String): SpatialTerminalGitReceipt? = gitReceiptByMachine[machineId]

    fun finishedPreviewFor(machineId: String): FinishedPanes? = finishedPreviewByMachine[machineId]

    fun withMachineFeedback(machineId: String, code: String, count: Int = 0): SpatialTerminalPanesState {
        val nextSeq = feedbackCounter + 1L
        return copy(
            feedbackCounter = nextSeq,
            feedbackByMachine = feedbackByMachine + (machineId to SpatialTerminalPaneFeedback(code = code, count = count, seq = nextSeq)),
            errorsByMachine = errorsByMachine - machineId,
        )
    }

    fun withMachineError(machineId: String, message: String): SpatialTerminalPanesState =
        copy(errorsByMachine = errorsByMachine + (machineId to message))
}

/** Pure domain rules & display helpers for Wave 16 standalone terminal panes & Home Shell. */
object SpatialTerminalPanesModel {
    const val FEEDBACK_HOME_SHELL_OPENED = "home_shell_opened"
    const val FEEDBACK_TAB_OPENED = "tab_opened"
    const val FEEDBACK_PANE_SPLIT = "pane_split"
    const val FEEDBACK_TAB_RENAMED = "tab_renamed"
    const val FEEDBACK_PANE_CLOSED = "pane_closed"
    const val FEEDBACK_TAB_CLOSED = "tab_closed"
    const val FEEDBACK_FINISHED_CLOSED = "finished_closed"
    const val FEEDBACK_NO_FINISHED = "no_finished"
    const val FEEDBACK_GIT_OK = "git_ok"
    const val FEEDBACK_AGENT_STARTED = "agent_started"

    const val ERROR_HOME_NODE_OUTDATED = "__terminal_home_node_outdated__"
    const val ERROR_HOME_FORBIDDEN = "__terminal_home_forbidden__"
    const val ERROR_INVALID_TAB_LABEL = "__terminal_invalid_tab_label__"
    const val ERROR_INVALID_LAUNCHER = "__terminal_invalid_launcher__"
    const val ERROR_LAUNCHER_UNSUPPORTED = "__terminal_launcher_unsupported__"
    const val ERROR_PUSH_TARGET_CHANGED = "__terminal_push_target_changed__"
    const val ERROR_GIT_TARGET_CHANGED = "__terminal_git_target_changed__"
    const val ERROR_GIT_UNAVAILABLE = "__terminal_git_unavailable__"
    const val ERROR_READ_ONLY = "__terminal_read_only__"

    /** Whether a computer can browse standalone terminal panes on the active Persona server. */
    fun canBrowseMachine(machine: Machine?, state: SpatialTerminalPanesState): Boolean =
        state.available && machine != null && machine.online && machine.engineHosts?.isEmpty() != true

    /** Whether a computer can open or reuse its personal Home Shell (`pane_home_space` + writable + host capability). */
    fun canOpenHomeShell(
        machine: Machine?,
        state: SpatialTerminalPanesState,
        hostKind: String? = null,
    ): Boolean {
        if (!canBrowseMachine(machine, state) || !state.homeSpaceAvailable || !state.canWrite) return false
        val mid = machine!!.id
        val loaded = state.panesByMachine[mid] ?: return false
        if (loaded.hosts.isEmpty()) return false
        if (hostKind != null) {
            val host = loaded.hosts.firstOrNull { it.kind.equals(hostKind, ignoreCase = true) } ?: return false
            return HostAbilities.of(host).homeSpace
        }
        return loaded.hosts.any { HostAbilities.of(it).homeSpace }
    }

    fun abilitiesForHost(host: PaneHost): HostAbilities = HostAbilities.of(host)

    fun paneDisplayTitle(pane: PaneItem): String =
        pane.title?.trim()?.takeIf(String::isNotEmpty)
            ?: pane.foreground?.trim()?.takeIf(String::isNotEmpty)
            ?: pane.agent?.trim()?.takeIf(String::isNotEmpty)
            ?: pane.pane

    fun paneSubtitle(pane: PaneItem): String {
        val parts = buildList {
            pane.agent?.trim()?.takeIf(String::isNotEmpty)?.let(::add)
            val status = pane.status?.trim()?.takeIf(String::isNotEmpty)
            val fg = pane.foreground?.trim()?.takeIf(String::isNotEmpty)
            (status ?: fg)?.let { if (it != paneDisplayTitle(pane)) add(it) }
            pane.cwd?.trim()?.takeIf(String::isNotEmpty)?.let { add(shortenPath(it)) }
        }
        return parts.joinToString(" · ")
    }

    fun tabDisplayLabel(tab: PaneTab): String =
        tab.label.trim().takeIf(String::isNotEmpty)
            ?: tab.number?.let { "#$it" }
            ?: tab.id

    fun workspaceDisplayLabel(space: PaneSpace): String =
        space.label.trim().takeIf(String::isNotEmpty)
            ?: space.cwd?.trim()?.substringAfterLast('/')?.takeIf(String::isNotEmpty)
            ?: space.id

    /**
     * Resolves the [SessionKey] to open for [pane]:
     * - When an Agent session is running in [pane], returns its session key (opens Agent Inspector -> Terminal).
     * - Otherwise returns its standalone `pane:<id>` [TerminalAddress] key.
     */
    fun targetKeyForPane(machineId: String, pane: PaneItem): SessionKey {
        val sid = pane.sessionId?.trim().orEmpty()
        if (sid.isNotEmpty()) return SessionKey(machineId, sid)
        val rawTerminal = pane.terminal.trim().ifEmpty { pane.pane.trim() }
        return TerminalAddress.key(machineId, rawTerminal)
    }

    fun isValidTabLabel(label: String): Boolean {
        val normalized = normalizeTabLabel(label)
        return normalized.isNotEmpty() && normalized.codePointCount(0, normalized.length) <= MAX_TAB_LABEL_LENGTH
    }

    fun shortenPath(path: String): String {
        val clean = path.trim()
        val parts = clean.split('/').filter(String::isNotEmpty)
        return if (parts.size <= 2) clean else "…/${parts.takeLast(2).joinToString("/")}"
    }

    fun formatHomeShellError(err: Throwable, languageTag: String): String = when (HomeShellFailureKind.from(err)) {
        HomeShellFailureKind.NodeOutdated -> ERROR_HOME_NODE_OUTDATED
        HomeShellFailureKind.Forbidden -> ERROR_HOME_FORBIDDEN
        HomeShellFailureKind.Other -> SpatialErrorFormatting.formatUserFacingError(err, languageTag)
    }

    /**
     * Groups [host]'s workspaces, tabs, and panes while preserving EVERY pane whose workspace or tab
     * was not explicitly listed by the host (aligned with `TerminalPanesTree.kt` and `web/src/lib/terminals.ts`).
     */
    fun groupHostSpacesAndTabs(host: PaneHost): List<GroupedTerminalSpace> {
        val listedSpaceIds = host.workspaces.map { it.id }.toSet()
        val orphanWorkspaceIds = buildList {
            for (tab in host.tabs) {
                if (tab.workspaceId !in listedSpaceIds && tab.workspaceId !in this) add(tab.workspaceId)
            }
            for (pane in host.panes) {
                if (pane.workspaceId !in listedSpaceIds && pane.workspaceId !in this) add(pane.workspaceId)
            }
        }
        val spaces: List<Pair<PaneSpace, Boolean>> = when {
            host.workspaces.isEmpty() && orphanWorkspaceIds.isEmpty() -> listOf(
                PaneSpace(id = "", label = host.kind.ifBlank { "Terminal" }) to true,
            )
            else -> host.workspaces.map { it to false } + orphanWorkspaceIds.map { wsId ->
                PaneSpace(id = wsId, label = wsId.ifBlank { host.kind.ifBlank { "Terminal" } }) to false
            }
        }
        return spaces.map { (space, isSyntheticEmpty) ->
            val spaceTabs = host.tabs.filter { it.workspaceId == space.id }
            val spacePanes = host.panes.filter { it.workspaceId == space.id }
            val listedTabIds = spaceTabs.map { it.id }.toSet()
            val orphanTabIds = buildList {
                for (pane in spacePanes) {
                    if (pane.tabId !in listedTabIds && pane.tabId !in this) add(pane.tabId)
                }
            }
            val tabs = spaceTabs.map { tab ->
                GroupedTerminalTab(tab = tab, panes = spacePanes.filter { it.tabId == tab.id })
            } + orphanTabIds.map { tabId ->
                GroupedTerminalTab(
                    tab = PaneTab(id = tabId, workspaceId = space.id, label = ""),
                    panes = spacePanes.filter { it.tabId == tabId },
                )
            }
            GroupedTerminalSpace(space = space, tabs = tabs, isSyntheticEmpty = isSyntheticEmpty)
        }
    }

    /**
     * Selects the newest eligible plain Home shell pane matching `server/internal/node/panes_home.go:newestHomeShell`:
     * the tab in [homeSpaceId] with the highest `tab.number` (tie-broken by `tab.id` descending) whose EVERY pane
     * is a plain shell (no active or stopped agent), and returns its FIRST pane.
     */
    fun selectNewestPlainHomePane(host: PaneHost, homeSpaceId: String): PaneItem? {
        val byTab = LinkedHashMap<String, MutableList<PaneItem>>()
        val allPlainByTab = HashMap<String, Boolean>()
        for (pane in host.panes) {
            if (pane.pane.isBlank() || pane.workspaceId != homeSpaceId || pane.tabId.isBlank()) continue
            val isPlain = pane.agent.isNullOrBlank() && pane.sessionId.isNullOrBlank() && pane.agentSession.isNullOrBlank()
            allPlainByTab[pane.tabId] = (allPlainByTab[pane.tabId] ?: true) && isPlain
            byTab.getOrPut(pane.tabId) { mutableListOf() }.add(pane)
        }
        val tabNumbers = host.tabs.associate { it.id to (it.number ?: 0) }
        var winningTabId: String? = null
        var winningNum = Int.MIN_VALUE
        for (tabId in byTab.keys.sorted()) {
            if (allPlainByTab[tabId] != true) continue
            val num = tabNumbers[tabId] ?: 0
            if (winningTabId == null || num > winningNum || (num == winningNum && tabId > winningTabId)) {
                winningTabId = tabId
                winningNum = num
            }
        }
        return winningTabId?.let { byTab[it]?.firstOrNull() }
    }

    fun demoPanesFor(machine: Machine, sessions: List<SessionKey> = emptyList()): PanesResponse {
        val mid = machine.id
        val firstAgentSid = sessions.firstOrNull { it.machineId == mid }?.sessionId
        val fullAbilities = PaneAbilities(
            rename = true,
            closePane = true,
            split = true,
            closeTab = true,
            git = true,
            runHere = true,
            homeSpace = true,
        )
        return PanesResponse(
            hosts = listOf(
                PaneHost(
                    kind = "herdr",
                    stream = true,
                    control = true,
                    newTab = true,
                    worktree = true,
                    abilities = fullAbilities,
                    workspaces = listOf(
                        PaneSpace(
                            id = "ws-home-$mid",
                            label = "Home",
                            number = 0,
                            cwd = "~",
                            role = PaneSpaceRole.WIRE_HOME,
                        ),
                        PaneSpace(
                            id = "ws-persona-$mid",
                            label = "persona",
                            number = 1,
                            cwd = "/Users/alex/Projects/persona",
                            branch = "main",
                        ),
                    ),
                    tabs = listOf(
                        PaneTab(id = "tab-home-$mid", workspaceId = "ws-home-$mid", label = "shell", number = 1),
                        PaneTab(id = "tab-main-$mid", workspaceId = "ws-persona-$mid", label = "build", number = 1),
                        PaneTab(id = "tab-done-$mid", workspaceId = "ws-persona-$mid", label = "logs", number = 2),
                    ),
                    panes = listOf(
                        PaneItem(
                            pane = "w0:p1",
                            terminal = "pane:w0:p1",
                            tabId = "tab-home-$mid",
                            workspaceId = "ws-home-$mid",
                            title = "zsh",
                            cwd = "~",
                            foreground = "zsh",
                        ),
                        PaneItem(
                            pane = "w1:p1",
                            terminal = "pane:w1:p1",
                            tabId = "tab-main-$mid",
                            workspaceId = "ws-persona-$mid",
                            agent = if (firstAgentSid != null) "claude" else null,
                            status = if (firstAgentSid != null) "working" else null,
                            title = if (firstAgentSid != null) "Claude Code" else "gradle watch",
                            cwd = "/Users/alex/Projects/persona",
                            sessionId = firstAgentSid,
                            foreground = if (firstAgentSid == null) "zsh" else null,
                        ),
                        PaneItem(
                            pane = "w1:p2",
                            terminal = "pane:w1:p2",
                            tabId = "tab-done-$mid",
                            workspaceId = "ws-persona-$mid",
                            title = "Finished build shell",
                            cwd = "/Users/alex/Projects/persona",
                            foreground = "zsh",
                            agentSession = "stopped-agent-1",
                        ),
                    ),
                ),
            ),
        )
    }
}

/**
 * Native standalone terminal panes & Home Shell coordinator for PICO Space Pro (Wave 16).
 * Reuses Persona Core [HttpTerminalPanes] and [HostAbilitiesSnapshot], with strict `hubGen` + per-machine
 * sequence fencing, 2-step Close Finished preview/confirm, standalone `pane:` terminal opening, and Demo parity.
 */
internal class SpatialTerminalPanesCoordinator(
    private val hubStorageLock: Any,
    private val state: MutableStateFlow<SpatialUiState>,
    private val defaultScope: CoroutineScope,
    private val currentGenLocked: () -> Long,
    private val activeScopeLocked: () -> CoroutineScope?,
    private val activeLiveConnectionLocked: () -> OkHttpHubConnection?,
    private val activeDemoHubLocked: () -> DemoHub?,
    private val isCurrentHubGen: (Long) -> Boolean,
    private val advanceNavTokenLocked: () -> Long = { 0L },
    private val onOpenAgentTerminal: (hubGen: Long, sessionKey: SessionKey, expectedNavigationToken: Long?) -> Unit,
    private val onOpenStandaloneTerminal: (
        hubGen: Long,
        paneKey: SessionKey,
        title: String,
        hostKind: String?,
        workspaceId: String?,
        tabId: String?,
        paneId: String,
        isHomeSpace: Boolean,
        onlyIfStillOnMachinesOrTerminal: Boolean,
        expectedNavigationToken: Long?,
    ) -> Unit,
    private val onCloseStandaloneTerminals: (hubGen: Long, paneKeys: Set<SessionKey>) -> Unit,
    private val onEnsureLaunchersLoaded: (machineId: String, hubGen: Long, forceRefresh: Boolean) -> Unit = { _, _, _ -> },
    private val onEnsureHostLaunchersLoaded: (machineId: String, host: String, hubGen: Long, forceRefresh: Boolean) -> Unit = { _, _, _, _ -> },
    private val searchDispatcher: CoroutineDispatcher = Dispatchers.Default,
    private val onOpenAgentTerminalIfValid: (
        hubGen: Long,
        sessionKey: SessionKey,
        expectedNavigationToken: Long?,
        canProceedLocked: () -> Boolean,
    ) -> Unit = { g, k, n, ok -> if (ok()) onOpenAgentTerminal(g, k, n) },
    private val onOpenStandaloneTerminalIfValid: (
        hubGen: Long,
        paneKey: SessionKey,
        title: String,
        hostKind: String?,
        workspaceId: String?,
        tabId: String?,
        paneId: String,
        isHomeSpace: Boolean,
        onlyIfStillOnMachinesOrTerminal: Boolean,
        expectedNavigationToken: Long?,
        canProceedLocked: () -> Boolean,
    ) -> Unit = { g, k, t, hk, ws, tab, p, home, only, n, ok ->
        if (ok()) onOpenStandaloneTerminal(g, k, t, hk, ws, tab, p, home, only, n)
    },
    private val verifyLiveGitBranch: (suspend (hubGen: Long, machineId: String, cwd: String) -> String?)? = null,
) {
    internal var terminalPanesOverride: TerminalPanes? = null

    private var cachedPanesGen: Long = -1L
    private var cachedPanesApi: TerminalPanes? = null
    // P2-05(R4): Monotonic epoch bumped whenever terminal_panes is invalidated or hub state resets.
    private var capabilityEpoch: Long = 0L
    private val loadSeqByMachine = HashMap<String, Long>()
    // P2-05(R7): Track machine error sequence so older inventory refreshes never erase newer Git/mutation errors.
    private val errorSeqByMachine = HashMap<String, Long>()
    private val loadJobsByMachine = HashMap<String, Job>()
    private val mutationJobsByMachine = HashMap<String, Job>()
    private val searchJobsByPane = HashMap<SessionKey, Job>()
    private val searchSeqByPane = HashMap<SessionKey, Long>()
    // P2-08(R5): Retain preferred match index across overlapping replacement snapshot recomputations.
    private val searchPreferredIndexByPane = HashMap<SessionKey, Int>()
    // P2-03(R18): Retain outstanding explicit user search navigation across background snapshot replacements.
    private val searchPendingExplicitNavByPane = HashSet<SessionKey>()
    // P2-04(R20): Track launched sessionId plus pre-launch stopped agentSession to handle omitted session IDs.
    private data class PendingLaunch(
        val sessionId: String,
        val priorAgentSession: String?,
    )
    // P2-04(R16) / P2-03(R17): Retain per-pane pending occupancy until authoritative inventory reconciles it.
    private val pendingLaunchedPanes = HashMap<Pair<String, String>, PendingLaunch>()
    private val demoPanesByMachine = HashMap<String, PanesResponse>()
    private var demoPaneCounter: Int = 10

    /** Cancels all in-flight pane requests and resets internal state. Caller MUST hold [hubStorageLock]. */
    fun clearLocked() {
        capabilityEpoch += 1L
        loadJobsByMachine.values.forEach { it.cancel() }
        loadJobsByMachine.clear()
        mutationJobsByMachine.values.forEach { it.cancel() }
        mutationJobsByMachine.clear()
        searchJobsByPane.values.forEach { it.cancel() }
        searchJobsByPane.clear()
        searchSeqByPane.clear()
        searchPreferredIndexByPane.clear()
        searchPendingExplicitNavByPane.clear()
        pendingLaunchedPanes.clear()
        loadSeqByMachine.clear()
        errorSeqByMachine.clear()
        demoPanesByMachine.clear()
        demoPaneCounter = 10
        cachedPanesGen = -1L
        cachedPanesApi = null
    }

    /** Synchronizes server feature flags & read-only status into [SpatialUiState.terminalPanes]. */
    fun onHubFeaturesChanged(features: Set<String>, expectedHubGen: Long) {
        synchronized(hubStorageLock) {
            if (!isCurrentHubGen(expectedHubGen)) return
            val conn = activeLiveConnectionLocked()
            val override = terminalPanesOverride
            val available = when {
                isDemoModeLocked() -> true
                override != null -> HttpTerminalPanes.TERMINAL_PANES in features
                else -> HttpTerminalPanes.TERMINAL_PANES in features
            }
            val homeAvailable = isDemoModeLocked() || PANE_HOME_SPACE_FEATURE in features
            val openInFolder = isDemoModeLocked() || PANE_CWD_FEATURE in features
            val newSpace = isDemoModeLocked() || HttpTerminalPanes.offersNewSpace(features)
            val writable = when {
                isDemoModeLocked() -> true
                override != null -> state.value.machines.firstOrNull()?.let { override.canWrite(it.id) } ?: true
                else -> conn?.currentHello?.value?.hello?.readOnly != true
            }
            if (!available) {
                capabilityEpoch += 1L
                loadJobsByMachine.values.forEach { it.cancel() }
                loadJobsByMachine.clear()
                mutationJobsByMachine.values.forEach { it.cancel() }
                mutationJobsByMachine.clear()
            }
            state.update { current ->
                current.copy(
                    terminalPanes = if (!available) {
                        SpatialTerminalPanesState(
                            available = false,
                            homeSpaceAvailable = false,
                            openInFolderAvailable = false,
                            newSpaceAvailable = false,
                            canWrite = writable,
                        )
                    } else {
                        current.terminalPanes.copy(
                            available = true,
                            homeSpaceAvailable = homeAvailable,
                            openInFolderAvailable = openInFolder,
                            newSpaceAvailable = newSpace,
                            canWrite = writable,
                        )
                    },
                )
            }
        }
    }

    private fun isDemoModeLocked(): Boolean =
        (activeDemoHubLocked() != null || state.value.workspaceMode == WorkspaceMode.Demo) &&
            activeLiveConnectionLocked() == null &&
            terminalPanesOverride == null

    private fun activePanesApiLocked(hubGen: Long): TerminalPanes? {
        terminalPanesOverride?.let { return it }
        if (cachedPanesGen == hubGen && cachedPanesApi != null) return cachedPanesApi
        val conn = activeLiveConnectionLocked() ?: return null
        val created = HttpTerminalPanes(conn)
        cachedPanesGen = hubGen
        cachedPanesApi = created
        return created
    }

    private fun ensureDemoPanesLocked(machineId: String): PanesResponse {
        demoPanesByMachine[machineId]?.let { return it }
        val machine = state.value.machines.firstOrNull { it.id == machineId }
            ?: Machine(id = machineId, name = machineId, online = true)
        val seeded = SpatialTerminalPanesModel.demoPanesFor(
            machine = machine,
            sessions = state.value.agentSessions.map { it.key },
        )
        demoPanesByMachine[machineId] = seeded
        return seeded
    }

    private fun publishDemoPanesLocked(machineId: String, updated: PanesResponse, feedbackCode: String? = null, count: Int = 0) {
        demoPanesByMachine[machineId] = updated
        state.update { current ->
            val tp = current.terminalPanes.copy(
                panesByMachine = current.terminalPanes.panesByMachine + (machineId to updated),
                hostAbilities = current.terminalPanes.hostAbilities.remember(machineId, updated),
                loadingMachines = current.terminalPanes.loadingMachines - machineId,
                busyMachines = current.terminalPanes.busyMachines - machineId,
                finishedPreviewByMachine = current.terminalPanes.finishedPreviewByMachine - machineId,
            )
            current.copy(
                terminalPanes = if (feedbackCode != null) tp.withMachineFeedback(machineId, feedbackCode, count) else tp,
            )
        }
    }

    /**
     * Reconciles pending launch markers against authoritative inventory and returns remaining pending pane IDs
     * for [machineId]. Caller MUST hold [hubStorageLock].
     */
    private fun reconcilePendingLaunchedPanesLocked(machineId: String, response: PanesResponse): Set<String> {
        val allPanes = response.hosts.flatMap { it.panes }.associateBy { it.pane }
        pendingLaunchedPanes.entries.removeAll { (key, launched) ->
            val (m, p) = key
            m == machineId && allPanes[p].let { item ->
                val observedStopped = item?.agentSession?.trim()?.takeIf(String::isNotEmpty)
                item == null ||
                    !item.agent.isNullOrBlank() ||
                    !item.sessionId.isNullOrBlank() ||
                    (launched.sessionId.isNotEmpty() && observedStopped == launched.sessionId) ||
                    (launched.sessionId.isEmpty() && observedStopped != null && observedStopped != launched.priorAgentSession)
            }
        }
        return pendingLaunchedPanes.keys.asSequence()
            .filter { it.first == machineId }
            .map { it.second }
            .toSet()
    }

    /** Clears stale agent launch success feedback and publishes a synchronous error. Caller MUST hold [hubStorageLock]. */
    private fun rejectAgentLaunchSynchronouslyLocked(machineId: String, errorCode: String) {
        errorSeqByMachine[machineId] = (errorSeqByMachine[machineId] ?: 0L) + 1L
        state.update { current ->
            val tp = current.terminalPanes
            val cleared = if (tp.feedbackByMachine[machineId]?.code == SpatialTerminalPanesModel.FEEDBACK_AGENT_STARTED) {
                tp.feedbackByMachine - machineId
            } else {
                tp.feedbackByMachine
            }
            current.copy(
                terminalPanes = tp.copy(feedbackByMachine = cleared).withMachineError(machineId, errorCode),
            )
        }
    }

    /** Clears stale Git success state and publishes a synchronous Push rejection. Caller MUST hold [hubStorageLock]. */
    private fun rejectPushSynchronouslyLocked(machineId: String, errorCode: String) {
        errorSeqByMachine[machineId] = (errorSeqByMachine[machineId] ?: 0L) + 1L
        state.update { current ->
            val tp = current.terminalPanes
            val clearedFeedback = if (tp.feedbackByMachine[machineId]?.code == SpatialTerminalPanesModel.FEEDBACK_GIT_OK) {
                tp.feedbackByMachine - machineId
            } else {
                tp.feedbackByMachine
            }
            current.copy(
                terminalPanes = tp.copy(
                    gitReceiptByMachine = tp.gitReceiptByMachine - machineId,
                    feedbackByMachine = clearedFeedback,
                ).withMachineError(machineId, errorCode),
            )
        }
    }

    fun refreshMachinePanes(machineId: String, expectedHubGen: Long? = null) {
        val cleanId = machineId.trim()
        if (cleanId.isEmpty()) return
        val hubGen: Long
        val myEpoch: Long
        val seq: Long
        val capturedErrorSeq: Long
        val api: TerminalPanes?
        val activeScope: CoroutineScope
        val capturedPanesRef: PanesResponse?
        val capturedLoadSeq: Long
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            hubGen = currentGenLocked()
            myEpoch = capabilityEpoch
            capturedErrorSeq = errorSeqByMachine[cleanId] ?: 0L
            val ui = state.value
            val machine = ui.machines.firstOrNull { it.id == cleanId }
            if (!SpatialTerminalPanesModel.canBrowseMachine(machine, ui.terminalPanes)) return
            if (isDemoModeLocked()) {
                val resp = ensureDemoPanesLocked(cleanId)
                publishDemoPanesLocked(cleanId, resp)
                return
            }
            api = activePanesApiLocked(hubGen) ?: return
            activeScope = activeScopeLocked() ?: defaultScope
            loadJobsByMachine.remove(cleanId)?.cancel()
            seq = (loadSeqByMachine[cleanId] ?: 0L) + 1L
            loadSeqByMachine[cleanId] = seq
            state.update { current ->
                current.copy(
                    terminalPanes = current.terminalPanes.copy(
                        loadingMachines = current.terminalPanes.loadingMachines + cleanId,
                        errorsByMachine = current.terminalPanes.errorsByMachine - cleanId,
                    ),
                )
            }
        }
        val liveApi = api ?: return
        // P1-01(R3) / P2-06(R4): Force-refresh machine launcher catalog when opening/refreshing Terminals.
        onEnsureLaunchersLoaded(cleanId, hubGen, true)
        val job = activeScope.launch {
            val result = runCatching { liveApi.panes(cleanId) }
            val err = result.exceptionOrNull()
            if (err is CancellationException) throw err
            var hostKindsToHydrate: List<String> = emptyList()
            synchronized(hubStorageLock) {
                if (!isCurrentHubGen(hubGen) || capabilityEpoch != myEpoch || loadSeqByMachine[cleanId] != seq) return@launch
                loadJobsByMachine.remove(cleanId)
                state.update { current ->
                    val tp = current.terminalPanes
                    if (result.isSuccess) {
                        val response = result.getOrThrow()
                        // P2-04(R16) / P2-03(R17) / P2-02(R18) / P2-05(R19): Shared authoritative pending-launch reconciliation.
                        val remainingPending = reconcilePendingLaunchedPanesLocked(cleanId, response)
                        val nextPendingMap = if (remainingPending.isEmpty()) {
                            tp.pendingLaunchPanesByMachine - cleanId
                        } else {
                            tp.pendingLaunchPanesByMachine + (cleanId to remainingPending)
                        }
                        hostKindsToHydrate = response.hosts.mapNotNull { h -> h.kind.trim().takeIf(String::isNotEmpty) }.distinct()
                        // P2-05(R7): Preserve any newer error written while this inventory refresh was in flight.
                        val preserveError = (errorSeqByMachine[cleanId] ?: 0L) != capturedErrorSeq
                        current.copy(
                            terminalPanes = tp.copy(
                                panesByMachine = tp.panesByMachine + (cleanId to response),
                                hostAbilities = tp.hostAbilities.remember(cleanId, response),
                                loadingMachines = tp.loadingMachines - cleanId,
                                errorsByMachine = if (preserveError) tp.errorsByMachine else tp.errorsByMachine - cleanId,
                                finishedPreviewByMachine = tp.finishedPreviewByMachine - cleanId,
                                pendingLaunchPanesByMachine = nextPendingMap,
                                canWrite = liveApi.canWrite(cleanId),
                            ),
                        )
                    } else {
                        // P2-07(R8) / P2-05(R18): Do not overwrite newer errors, and redact diagnostics on failure.
                        val preserveError = (errorSeqByMachine[cleanId] ?: 0L) != capturedErrorSeq
                        val clearedLoading = tp.copy(loadingMachines = tp.loadingMachines - cleanId)
                        current.copy(
                            terminalPanes = if (preserveError) {
                                clearedLoading
                            } else {
                                clearedLoading.withMachineError(
                                    cleanId,
                                    SpatialTerminalV2Model.sanitizeDiagnostic(
                                        SpatialErrorFormatting.formatUserFacingError(err!!, current.selectedLanguageTag),
                                        SpatialTerminalV2Model.MAX_GIT_MESSAGE_LENGTH,
                                    ),
                                )
                            },
                        )
                    }
                }
            }
            // P2-04(R18): Hydrate host-specific launcher catalogs for multi-host computers.
            hostKindsToHydrate.forEach { kind ->
                onEnsureHostLaunchersLoaded(cleanId, kind, hubGen, true)
            }
        }
        synchronized(hubStorageLock) {
            if (isCurrentHubGen(hubGen) && capabilityEpoch == myEpoch && loadSeqByMachine[cleanId] == seq && job.isActive) {
                loadJobsByMachine[cleanId] = job
            } else if (!isCurrentHubGen(hubGen) || capabilityEpoch != myEpoch || loadSeqByMachine[cleanId] != seq) {
                job.cancel()
            }
        }
    }

    /** Opens an existing pane from a computer's terminal tree (Agent terminal if running an Agent, else standalone `pane:`). */
    fun openPane(
        machineId: String,
        pane: PaneItem,
        hostKind: String? = null,
        expectedHubGen: Long? = null,
    ) {
        val cleanId = machineId.trim()
        if (cleanId.isEmpty()) return
        val (hubGen, inHomeSpace) = synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            val loaded = state.value.terminalPanes.panesByMachine[cleanId]
            val isHome = loaded?.hosts.orEmpty().any { h ->
                (hostKind == null || h.kind.equals(hostKind, ignoreCase = true)) &&
                    h.workspaces.any { it.id == pane.workspaceId && it.isHome }
            }
            currentGenLocked() to isHome
        }
        val target = SpatialTerminalPanesModel.targetKeyForPane(cleanId, pane)
        val sid = pane.sessionId?.trim().orEmpty()
        if (sid.isNotEmpty()) {
            onOpenAgentTerminal(hubGen, target, null)
        } else {
            onOpenStandaloneTerminal(
                hubGen,
                target,
                SpatialTerminalPanesModel.paneDisplayTitle(pane),
                hostKind,
                pane.workspaceId.takeIf(String::isNotBlank),
                pane.tabId.takeIf(String::isNotBlank),
                pane.pane,
                inHomeSpace,
                false,
                null,
            )
        }
    }

    fun openHomeShell(
        machineId: String,
        reuse: Boolean = true,
        kind: String? = null,
        expectedHubGen: Long? = null,
    ) {
        val cleanId = machineId.trim()
        if (cleanId.isEmpty()) return
        val hubGen: Long
        var startNavToken: Long? = null
        val api: TerminalPanes?
        val activeScope: CoroutineScope
        var demoOpened: Pair<SessionKey, String>? = null
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            hubGen = currentGenLocked()
            val ui = state.value
            val machine = ui.machines.firstOrNull { it.id == cleanId }
            if (!SpatialTerminalPanesModel.canOpenHomeShell(machine, ui.terminalPanes, kind)) {
                if (SpatialTerminalPanesModel.canBrowseMachine(machine, ui.terminalPanes) && !ui.terminalPanes.canWrite) {
                    errorSeqByMachine[cleanId] = (errorSeqByMachine[cleanId] ?: 0L) + 1L
                    state.update { it.copy(terminalPanes = it.terminalPanes.withMachineError(cleanId, SpatialTerminalPanesModel.ERROR_READ_ONLY)) }
                }
                return
            }
            if (cleanId in ui.terminalPanes.busyMachines) return
            if (isDemoModeLocked()) {
                val current = ensureDemoPanesLocked(cleanId)
                val host = current.hosts.firstOrNull {
                    (kind == null || it.kind.equals(kind, ignoreCase = true)) && HostAbilities.of(it).homeSpace
                } ?: return
                val homeSpace = host.workspaces.firstOrNull { it.isHome }
                // Reuse the highest-numbered plain Home tab's first pane (matching server/internal/node/panes_home.go).
                val existingHomePane = if (reuse && homeSpace != null) {
                    SpatialTerminalPanesModel.selectNewestPlainHomePane(host, homeSpace.id)
                } else null
                if (existingHomePane != null) {
                    publishDemoPanesLocked(cleanId, current, SpatialTerminalPanesModel.FEEDBACK_HOME_SHELL_OPENED)
                    demoOpened = TerminalAddress.key(cleanId, existingHomePane.terminal.ifBlank { existingHomePane.pane }) to existingHomePane.pane
                } else if (homeSpace != null) {
                    demoPaneCounter += 1
                    val newPaneId = "w0:p$demoPaneCounter"
                    val newTabId = "tab-home-$demoPaneCounter"
                    val nextNum = (host.tabs.filter { it.workspaceId == homeSpace.id }.maxOfOrNull { it.number ?: 0 } ?: 0) + 1
                    val newTab = PaneTab(id = newTabId, workspaceId = homeSpace.id, label = "shell-$demoPaneCounter", number = nextNum)
                    val newPane = PaneItem(
                        pane = newPaneId,
                        terminal = "pane:$newPaneId",
                        tabId = newTabId,
                        workspaceId = homeSpace.id,
                        title = "zsh",
                        cwd = "~",
                        foreground = "zsh",
                    )
                    val updatedHost = host.copy(tabs = host.tabs + newTab, panes = host.panes + newPane)
                    val updated = current.copy(hosts = current.hosts.map { if (it === host) updatedHost else it })
                    publishDemoPanesLocked(cleanId, updated, SpatialTerminalPanesModel.FEEDBACK_HOME_SHELL_OPENED)
                    demoOpened = TerminalAddress.key(cleanId, newPane.terminal) to newPaneId
                }
                api = null
                activeScope = defaultScope
            } else {
                val live = activePanesApiLocked(hubGen) ?: return
                if (!live.canWrite(cleanId) || !live.supportsHomeSpace(cleanId)) return
                api = live
                activeScope = activeScopeLocked() ?: defaultScope
                startNavToken = advanceNavTokenLocked()
                state.update { current ->
                    val tp = current.terminalPanes
                    // P2-01(R14): Clear stale FEEDBACK_AGENT_STARTED so dismissing a failed launch never restores it!
                    val clearedFeedback = if (tp.feedbackByMachine[cleanId]?.code == SpatialTerminalPanesModel.FEEDBACK_AGENT_STARTED) {
                        tp.feedbackByMachine - cleanId
                    } else {
                        tp.feedbackByMachine
                    }
                    current.copy(
                        terminalPanes = tp.copy(
                            busyMachines = tp.busyMachines + cleanId,
                            errorsByMachine = tp.errorsByMachine - cleanId,
                            feedbackByMachine = clearedFeedback,
                        ),
                    )
                }
            }
        }
        demoOpened?.let { (paneKey, paneId) ->
            onOpenStandaloneTerminal(hubGen, paneKey, "", kind ?: "herdr", "ws-home-$cleanId", null, paneId, true, false, null)
            return
        }
        val liveApi = api ?: return
        val expectedNavToken = startNavToken
        val job = activeScope.launch {
            val result = runCatching { liveApi.openHomeShell(cleanId, reuse = reuse, kind = kind) }
            val err = result.exceptionOrNull()
            if (err is CancellationException) throw err
            var openedToLaunch: NewPaneTab? = null
            synchronized(hubStorageLock) {
                if (!isCurrentHubGen(hubGen)) return@launch
                mutationJobsByMachine.remove(cleanId)
                state.update { current ->
                    val tp = current.terminalPanes.copy(busyMachines = current.terminalPanes.busyMachines - cleanId)
                    if (result.isSuccess) {
                        val opened = result.getOrThrow()
                        if (opened.terminal.isNotBlank() || opened.pane.isNotBlank()) {
                            openedToLaunch = opened
                        }
                        current.copy(terminalPanes = tp.withMachineFeedback(cleanId, SpatialTerminalPanesModel.FEEDBACK_HOME_SHELL_OPENED))
                    } else {
                        // P2-01(R12): Bump errorSeqByMachine on Home Shell failures so older refreshes cannot clear them.
                        errorSeqByMachine[cleanId] = (errorSeqByMachine[cleanId] ?: 0L) + 1L
                        current.copy(
                            terminalPanes = tp.withMachineError(
                                cleanId,
                                SpatialTerminalPanesModel.formatHomeShellError(err!!, current.selectedLanguageTag),
                            ),
                        )
                    }
                }
            }
            openedToLaunch?.let { opened ->
                val rawTerminal = opened.terminal.trim().ifEmpty { opened.pane.trim() }
                if (rawTerminal.isNotEmpty()) {
                    onOpenStandaloneTerminal(
                        hubGen,
                        TerminalAddress.key(cleanId, rawTerminal),
                        "",
                        kind,
                        null,
                        opened.tabId,
                        opened.pane.ifBlank { rawTerminal.removePrefix(TerminalAddress.PREFIX) },
                        true,
                        true,
                        expectedNavToken,
                    )
                }
                refreshMachinePanes(cleanId, expectedHubGen = hubGen)
            }
        }
        registerMutationJob(hubGen, cleanId, job)
    }

    fun openNewTab(
        machineId: String,
        workspaceId: String,
        kind: String? = null,
        cwd: String? = null,
        expectedHubGen: Long? = null,
    ) {
        val cleanId = machineId.trim()
        val cleanWs = workspaceId.trim()
        val cleanCwd = cwd?.trim()?.takeIf(String::isNotEmpty)
        if (cleanId.isEmpty()) return
        val hubGen: Long
        var startNavToken: Long? = null
        val api: TerminalPanes?
        val activeScope: CoroutineScope
        var effectiveCwd = cleanCwd
        var newSpaceAllowed = false
        var demoOpened: Triple<SessionKey, String, String?>? = null
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            hubGen = currentGenLocked()
            val ui = state.value
            val machine = ui.machines.firstOrNull { it.id == cleanId }
            if (!SpatialTerminalPanesModel.canBrowseMachine(machine, ui.terminalPanes) || !ui.terminalPanes.canWrite) return
            if (cleanId in ui.terminalPanes.busyMachines) return
            newSpaceAllowed = ui.terminalPanes.newSpaceAvailable
            val loaded = ui.terminalPanes.panesByMachine[cleanId]
            if (loaded != null) {
                val targetHost = when {
                    kind != null -> loaded.hosts.firstOrNull { it.kind.equals(kind, ignoreCase = true) }
                    cleanWs.isNotEmpty() -> loaded.hosts.firstOrNull { h -> h.workspaces.any { it.id == cleanWs } }
                        ?: loaded.hosts.firstOrNull { it.newTab }
                    else -> loaded.hosts.firstOrNull { it.newTab }
                }
                if (targetHost == null || !targetHost.newTab) return
            }
            if (cleanWs.isEmpty()) {
                if (effectiveCwd == null) {
                    if (!newSpaceAllowed) return
                    effectiveCwd = "~"
                } else if (!newSpaceAllowed && !ui.terminalPanes.openInFolderAvailable) {
                    return
                }
            }
            if (isDemoModeLocked()) {
                val current = ensureDemoPanesLocked(cleanId)
                val host = current.hosts.firstOrNull {
                    (kind == null || it.kind.equals(kind, ignoreCase = true)) && it.newTab
                } ?: return
                val wsId = cleanWs.ifEmpty { host.workspaces.firstOrNull()?.id ?: "ws-home-$cleanId" }
                val updatedWorkspaces = if (host.workspaces.any { it.id == wsId }) {
                    host.workspaces
                } else {
                    host.workspaces + PaneSpace(id = wsId, label = effectiveCwd ?: "~", cwd = effectiveCwd ?: "~")
                }
                demoPaneCounter += 1
                val paneId = "w1:p$demoPaneCounter"
                val tabId = "tab-$demoPaneCounter"
                val newTab = PaneTab(id = tabId, workspaceId = wsId, label = "tab-$demoPaneCounter", number = host.tabs.size + 1)
                val newPane = PaneItem(
                    pane = paneId,
                    terminal = "pane:$paneId",
                    tabId = tabId,
                    workspaceId = wsId,
                    title = "zsh",
                    cwd = effectiveCwd ?: host.workspaces.firstOrNull { it.id == wsId }?.cwd ?: "~",
                    foreground = "zsh",
                )
                val updatedHost = host.copy(
                    workspaces = updatedWorkspaces,
                    tabs = host.tabs + newTab,
                    panes = host.panes + newPane,
                )
                val updated = current.copy(hosts = current.hosts.map { if (it === host) updatedHost else it })
                publishDemoPanesLocked(cleanId, updated, SpatialTerminalPanesModel.FEEDBACK_TAB_OPENED)
                demoOpened = Triple(TerminalAddress.key(cleanId, newPane.terminal), paneId, tabId)
                api = null
                activeScope = defaultScope
            } else {
                val live = activePanesApiLocked(hubGen) ?: return
                if (!live.canWrite(cleanId)) return
                api = live
                activeScope = activeScopeLocked() ?: defaultScope
                startNavToken = advanceNavTokenLocked()
                state.update { current ->
                    val tp = current.terminalPanes
                    // P2-01(R14): Clear stale FEEDBACK_AGENT_STARTED so dismissing a failed launch never restores it!
                    val clearedFeedback = if (tp.feedbackByMachine[cleanId]?.code == SpatialTerminalPanesModel.FEEDBACK_AGENT_STARTED) {
                        tp.feedbackByMachine - cleanId
                    } else {
                        tp.feedbackByMachine
                    }
                    current.copy(
                        terminalPanes = tp.copy(
                            busyMachines = tp.busyMachines + cleanId,
                            errorsByMachine = tp.errorsByMachine - cleanId,
                            feedbackByMachine = clearedFeedback,
                        ),
                    )
                }
            }
        }
        demoOpened?.let { (paneKey, paneId, tabId) ->
            onOpenStandaloneTerminal(hubGen, paneKey, "zsh", kind ?: "herdr", cleanWs.takeIf(String::isNotBlank), tabId, paneId, false, false, null)
            return
        }
        val liveApi = api ?: return
        val expectedNavToken = startNavToken
        val requestCwd = effectiveCwd
        val job = activeScope.launch {
            val result = runCatching {
                if (cleanWs.isEmpty() && cleanCwd != null && !newSpaceAllowed && liveApi.opensInFolder(cleanId)) {
                    liveApi.openInFolder(cleanId, cleanCwd, null)
                } else {
                    liveApi.newTab(cleanId, cleanWs, kind = kind, cwd = requestCwd)
                }
            }
            val err = result.exceptionOrNull()
            if (err is CancellationException) throw err
            var openedToLaunch: NewPaneTab? = null
            synchronized(hubStorageLock) {
                if (!isCurrentHubGen(hubGen)) return@launch
                mutationJobsByMachine.remove(cleanId)
                state.update { current ->
                    val tp = current.terminalPanes.copy(busyMachines = current.terminalPanes.busyMachines - cleanId)
                    if (result.isSuccess) {
                        openedToLaunch = result.getOrThrow()
                        current.copy(terminalPanes = tp.withMachineFeedback(cleanId, SpatialTerminalPanesModel.FEEDBACK_TAB_OPENED))
                    } else {
                        errorSeqByMachine[cleanId] = (errorSeqByMachine[cleanId] ?: 0L) + 1L
                        current.copy(
                            terminalPanes = tp.withMachineError(
                                cleanId,
                                SpatialErrorFormatting.formatUserFacingError(err!!, current.selectedLanguageTag),
                            ),
                        )
                    }
                }
            }
            openedToLaunch?.let { opened ->
                val rawTerminal = opened.terminal.trim().ifEmpty { opened.pane.trim() }
                if (rawTerminal.isNotEmpty()) {
                    onOpenStandaloneTerminal(
                        hubGen,
                        TerminalAddress.key(cleanId, rawTerminal),
                        "zsh",
                        kind,
                        cleanWs.takeIf(String::isNotBlank),
                        opened.tabId,
                        opened.pane.ifBlank { rawTerminal.removePrefix(TerminalAddress.PREFIX) },
                        false,
                        true,
                        expectedNavToken,
                    )
                }
                refreshMachinePanes(cleanId, expectedHubGen = hubGen)
            }
        }
        registerMutationJob(hubGen, cleanId, job)
    }

    fun splitPane(
        machineId: String,
        pane: String,
        direction: PaneSplitDirection,
        hostKind: String? = null,
        expectedHubGen: Long? = null,
    ) {
        val cleanId = machineId.trim()
        val cleanPane = pane.trim()
        if (cleanId.isEmpty() || cleanPane.isEmpty()) return
        val hubGen: Long
        val myAgentEpoch: Long
        var startNavToken: Long? = null
        val api: TerminalPanes?
        val activeScope: CoroutineScope
        var demoOpened: Triple<SessionKey, String, PaneItem>? = null
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            hubGen = currentGenLocked()
            myAgentEpoch = capabilityEpoch
            val ui = state.value
            val machine = ui.machines.firstOrNull { it.id == cleanId }
            if (!SpatialTerminalPanesModel.canBrowseMachine(machine, ui.terminalPanes) || !ui.terminalPanes.canWrite) return
            if (!ui.terminalPanes.hostAbilities.forHost(cleanId, hostKind).split) return
            if (cleanId in ui.terminalPanes.busyMachines) return
            if (isDemoModeLocked()) {
                val current = ensureDemoPanesLocked(cleanId)
                val host = current.hosts.firstOrNull { h -> h.panes.any { it.pane == cleanPane } } ?: return
                val source = host.panes.first { it.pane == cleanPane }
                demoPaneCounter += 1
                val newPaneId = "w1:p$demoPaneCounter"
                val newPane = PaneItem(
                    pane = newPaneId,
                    terminal = "pane:$newPaneId",
                    tabId = source.tabId,
                    workspaceId = source.workspaceId,
                    title = "zsh (split)",
                    cwd = source.cwd,
                    foreground = "zsh",
                )
                val updatedHost = host.copy(panes = host.panes + newPane)
                val updated = current.copy(hosts = current.hosts.map { if (it === host) updatedHost else it })
                publishDemoPanesLocked(cleanId, updated, SpatialTerminalPanesModel.FEEDBACK_PANE_SPLIT)
                demoOpened = Triple(TerminalAddress.key(cleanId, newPane.terminal), host.kind, newPane)
                api = null
                activeScope = defaultScope
            } else {
                val live = activePanesApiLocked(hubGen) ?: return
                if (!live.canWrite(cleanId)) return
                api = live
                activeScope = activeScopeLocked() ?: defaultScope
                startNavToken = advanceNavTokenLocked()
                state.update { current ->
                    val tp = current.terminalPanes
                    // P2-01(R14): Clear stale FEEDBACK_AGENT_STARTED so dismissing a failed launch never restores it!
                    val clearedFeedback = if (tp.feedbackByMachine[cleanId]?.code == SpatialTerminalPanesModel.FEEDBACK_AGENT_STARTED) {
                        tp.feedbackByMachine - cleanId
                    } else {
                        tp.feedbackByMachine
                    }
                    current.copy(
                        terminalPanes = tp.copy(
                            busyMachines = tp.busyMachines + cleanId,
                            errorsByMachine = tp.errorsByMachine - cleanId,
                            feedbackByMachine = clearedFeedback,
                        ),
                    )
                }
            }
        }
        demoOpened?.let { (paneKey, kind, newPane) ->
            onOpenStandaloneTerminal(
                hubGen,
                paneKey,
                SpatialTerminalPanesModel.paneDisplayTitle(newPane),
                kind,
                newPane.workspaceId.takeIf(String::isNotBlank),
                newPane.tabId.takeIf(String::isNotBlank),
                newPane.pane,
                false,
                false,
                null,
            )
            return
        }
        val liveApi = api ?: return
        val expectedNavToken = startNavToken
        val job = activeScope.launch(start = CoroutineStart.LAZY) {
            val selfJob = currentCoroutineContext()[Job]
            var finishedCleanly = false
            var openedKey: SessionKey? = null
            var openedPaneId = ""
            try {
                // P2-02(R25): Revalidate write permission, current host split capability, and ownership before dispatch.
                val splitRejected = synchronized(hubStorageLock) {
                    if (!isCurrentHubGen(hubGen) || capabilityEpoch != myAgentEpoch || mutationJobsByMachine[cleanId] !== selfJob) {
                        return@launch
                    }
                    val latestUi = state.value
                    val latestResp = latestUi.terminalPanes.responseFor(cleanId)
                    val latestHost = latestResp?.hosts?.firstOrNull { h ->
                        (hostKind == null || h.kind == hostKind) && h.panes.any { it.pane == cleanPane }
                    }
                    val code: String? = when {
                        !latestUi.terminalPanes.canWrite || !liveApi.canWrite(cleanId) ->
                            SpatialTerminalPanesModel.ERROR_READ_ONLY
                        latestHost == null || !HostAbilities.of(latestHost).split ->
                            ""
                        else -> null
                    }
                    if (code != null) {
                        mutationJobsByMachine.remove(cleanId)
                        finishedCleanly = true
                        if (code.isNotEmpty()) {
                            errorSeqByMachine[cleanId] = (errorSeqByMachine[cleanId] ?: 0L) + 1L
                        }
                        state.update { current ->
                            val nextTp = current.terminalPanes.copy(
                                busyMachines = current.terminalPanes.busyMachines - cleanId,
                            )
                            current.copy(
                                terminalPanes = if (code.isNotEmpty()) nextTp.withMachineError(cleanId, code) else nextTp,
                            )
                        }
                        true
                    } else {
                        false
                    }
                }
                if (splitRejected) return@launch
                val result = runCatching { liveApi.splitPane(cleanId, cleanPane, direction) }
                val err = result.exceptionOrNull()
                if (err is CancellationException) throw err
                synchronized(hubStorageLock) {
                    if (!isCurrentHubGen(hubGen) || capabilityEpoch != myAgentEpoch || mutationJobsByMachine[cleanId] !== selfJob) {
                        return@launch
                    }
                    mutationJobsByMachine.remove(cleanId)
                    finishedCleanly = true
                    state.update { current ->
                        val tp = current.terminalPanes.copy(busyMachines = current.terminalPanes.busyMachines - cleanId)
                        if (result.isSuccess) {
                            val split = result.getOrThrow()
                            val raw = split.terminal.trim().ifEmpty { split.pane.trim() }
                            if (raw.isNotEmpty()) {
                                openedKey = TerminalAddress.key(cleanId, raw)
                                openedPaneId = split.pane.ifBlank { raw.removePrefix(TerminalAddress.PREFIX) }
                            }
                            current.copy(terminalPanes = tp.withMachineFeedback(cleanId, SpatialTerminalPanesModel.FEEDBACK_PANE_SPLIT))
                        } else {
                            current.copy(
                                terminalPanes = tp.withMachineError(
                                    cleanId,
                                    SpatialErrorFormatting.formatUserFacingError(err!!, current.selectedLanguageTag),
                                ).also { errorSeqByMachine[cleanId] = (errorSeqByMachine[cleanId] ?: 0L) + 1L },
                            )
                        }
                    }
                }
            } finally {
                if (!finishedCleanly) {
                    synchronized(hubStorageLock) {
                        if (isCurrentHubGen(hubGen) && capabilityEpoch == myAgentEpoch && mutationJobsByMachine[cleanId] === selfJob) {
                            mutationJobsByMachine.remove(cleanId)
                            state.update { current ->
                                current.copy(
                                    terminalPanes = current.terminalPanes.copy(
                                        busyMachines = current.terminalPanes.busyMachines - cleanId,
                                    ),
                                )
                            }
                        }
                    }
                }
            }
            openedKey?.let { key ->
                // P2-05(R6): Evaluate capabilityEpoch atomically inside the standalone navigation lock.
                onOpenStandaloneTerminalIfValid(hubGen, key, "zsh", hostKind, null, null, openedPaneId, false, true, expectedNavToken) {
                    isCurrentHubGen(hubGen) && capabilityEpoch == myAgentEpoch
                }
                val stillValid = synchronized(hubStorageLock) {
                    isCurrentHubGen(hubGen) && capabilityEpoch == myAgentEpoch
                }
                if (stillValid) {
                    refreshMachinePanes(cleanId, expectedHubGen = hubGen)
                }
            }
        }
        startTrackedMutationJob(hubGen, myAgentEpoch, cleanId, job)
    }

    fun renameTab(
        machineId: String,
        tabId: String,
        label: String,
        hostKind: String? = null,
        expectedHubGen: Long? = null,
    ) {
        val cleanId = machineId.trim()
        val cleanTab = tabId.trim()
        val normalized = normalizeTabLabel(label)
        if (cleanId.isEmpty() || cleanTab.isEmpty()) return
        if (!SpatialTerminalPanesModel.isValidTabLabel(normalized)) {
            synchronized(hubStorageLock) {
                if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
                errorSeqByMachine[cleanId] = (errorSeqByMachine[cleanId] ?: 0L) + 1L
                state.update { it.copy(terminalPanes = it.terminalPanes.withMachineError(cleanId, SpatialTerminalPanesModel.ERROR_INVALID_TAB_LABEL)) }
            }
            return
        }
        val hubGen: Long
        val api: TerminalPanes?
        val activeScope: CoroutineScope
        val capturedPanesRef: PanesResponse?
        val capturedLoadSeq: Long
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            hubGen = currentGenLocked()
            val ui = state.value
            val machine = ui.machines.firstOrNull { it.id == cleanId }
            if (!SpatialTerminalPanesModel.canBrowseMachine(machine, ui.terminalPanes) || !ui.terminalPanes.canWrite) return
            if (!ui.terminalPanes.hostAbilities.forHost(cleanId, hostKind).rename) return
            if (cleanId in ui.terminalPanes.busyMachines) return
            if (isDemoModeLocked()) {
                val current = ensureDemoPanesLocked(cleanId)
                val updated = current.copy(
                    hosts = current.hosts.map { host ->
                        host.copy(tabs = host.tabs.map { tab -> if (tab.id == cleanTab) tab.copy(label = normalized) else tab })
                    },
                )
                publishDemoPanesLocked(cleanId, updated, SpatialTerminalPanesModel.FEEDBACK_TAB_RENAMED)
                return
            }
            val live = activePanesApiLocked(hubGen) ?: return
            if (!live.canWrite(cleanId)) return
            api = live
            activeScope = activeScopeLocked() ?: defaultScope
            state.update { current ->
                current.copy(
                    terminalPanes = current.terminalPanes.copy(
                        busyMachines = current.terminalPanes.busyMachines + cleanId,
                        errorsByMachine = current.terminalPanes.errorsByMachine - cleanId,
                    ),
                )
            }
        }
        val liveApi = api ?: return
        val job = activeScope.launch {
            val result = runCatching { liveApi.renameTab(cleanId, cleanTab, normalized, hostKind) }
            val err = result.exceptionOrNull()
            if (err is CancellationException) throw err
            var succeeded = false
            synchronized(hubStorageLock) {
                if (!isCurrentHubGen(hubGen)) return@launch
                mutationJobsByMachine.remove(cleanId)
                state.update { current ->
                    val tp = current.terminalPanes.copy(busyMachines = current.terminalPanes.busyMachines - cleanId)
                    if (result.isSuccess) {
                        succeeded = true
                        current.copy(terminalPanes = tp.withMachineFeedback(cleanId, SpatialTerminalPanesModel.FEEDBACK_TAB_RENAMED))
                    } else {
                        errorSeqByMachine[cleanId] = (errorSeqByMachine[cleanId] ?: 0L) + 1L
                        current.copy(
                            terminalPanes = tp.withMachineError(
                                cleanId,
                                SpatialErrorFormatting.formatUserFacingError(err!!, current.selectedLanguageTag),
                            ),
                        )
                    }
                }
            }
            if (succeeded) refreshMachinePanes(cleanId, expectedHubGen = hubGen)
        }
        registerMutationJob(hubGen, cleanId, job)
    }

    fun closePane(
        machineId: String,
        pane: String,
        terminalAddress: String? = null,
        hostKind: String? = null,
        expectedHubGen: Long? = null,
    ) {
        val cleanId = machineId.trim()
        val cleanPane = pane.trim()
        if (cleanId.isEmpty() || cleanPane.isEmpty()) return
        val paneKey = TerminalAddress.key(cleanId, terminalAddress?.trim()?.takeIf(String::isNotEmpty) ?: cleanPane)
        val hubGen: Long
        val api: TerminalPanes?
        val activeScope: CoroutineScope
        var demoClosed = false
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            hubGen = currentGenLocked()
            val ui = state.value
            val machine = ui.machines.firstOrNull { it.id == cleanId }
            if (!SpatialTerminalPanesModel.canBrowseMachine(machine, ui.terminalPanes) || !ui.terminalPanes.canWrite) return
            if (!ui.terminalPanes.hostAbilities.forHost(cleanId, hostKind).closePane) return
            if (cleanId in ui.terminalPanes.busyMachines) return
            if (isDemoModeLocked()) {
                val current = ensureDemoPanesLocked(cleanId)
                val updated = current.copy(
                    hosts = current.hosts.map { host ->
                        val remainingPanes = host.panes.filterNot { it.pane == cleanPane }
                        val remainingTabIds = remainingPanes.map { it.tabId }.toSet()
                        host.copy(
                            panes = remainingPanes,
                            tabs = host.tabs.filter { it.id in remainingTabIds },
                        )
                    },
                )
                publishDemoPanesLocked(cleanId, updated, SpatialTerminalPanesModel.FEEDBACK_PANE_CLOSED)
                demoClosed = true
                api = null
                activeScope = defaultScope
            } else {
                val live = activePanesApiLocked(hubGen) ?: return
                if (!live.canWrite(cleanId)) return
                api = live
                activeScope = activeScopeLocked() ?: defaultScope
                state.update { current ->
                    current.copy(
                        terminalPanes = current.terminalPanes.copy(
                            busyMachines = current.terminalPanes.busyMachines + cleanId,
                            errorsByMachine = current.terminalPanes.errorsByMachine - cleanId,
                        ),
                    )
                }
            }
        }
        if (demoClosed) {
            onCloseStandaloneTerminals(hubGen, setOf(paneKey))
            return
        }
        val liveApi = api ?: return
        val job = activeScope.launch {
            val result = runCatching { liveApi.close(cleanId, cleanPane) }
            val err = result.exceptionOrNull()
            if (err is CancellationException) throw err
            var succeeded = false
            synchronized(hubStorageLock) {
                if (!isCurrentHubGen(hubGen)) return@launch
                mutationJobsByMachine.remove(cleanId)
                state.update { current ->
                    val tp = current.terminalPanes.copy(busyMachines = current.terminalPanes.busyMachines - cleanId)
                    if (result.isSuccess) {
                        succeeded = true
                        current.copy(terminalPanes = tp.withMachineFeedback(cleanId, SpatialTerminalPanesModel.FEEDBACK_PANE_CLOSED))
                    } else {
                        errorSeqByMachine[cleanId] = (errorSeqByMachine[cleanId] ?: 0L) + 1L
                        current.copy(
                            terminalPanes = tp.withMachineError(
                                cleanId,
                                SpatialErrorFormatting.formatUserFacingError(err!!, current.selectedLanguageTag),
                            ),
                        )
                    }
                }
            }
            if (succeeded) {
                onCloseStandaloneTerminals(hubGen, setOf(paneKey))
                refreshMachinePanes(cleanId, expectedHubGen = hubGen)
            }
        }
        registerMutationJob(hubGen, cleanId, job)
    }

    fun closeTab(
        machineId: String,
        tabId: String,
        hostKind: String? = null,
        paneTerminalsInTab: List<String> = emptyList(),
        expectedHubGen: Long? = null,
    ) {
        val cleanId = machineId.trim()
        val cleanTab = tabId.trim()
        if (cleanId.isEmpty() || cleanTab.isEmpty()) return
        val closedKeys = paneTerminalsInTab.mapNotNull { raw ->
            raw.trim().takeIf(String::isNotEmpty)?.let { TerminalAddress.key(cleanId, it) }
        }.toSet()
        val hubGen: Long
        val api: TerminalPanes?
        val activeScope: CoroutineScope
        var demoClosedKeys: Set<SessionKey>? = null
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            hubGen = currentGenLocked()
            val ui = state.value
            val machine = ui.machines.firstOrNull { it.id == cleanId }
            if (!SpatialTerminalPanesModel.canBrowseMachine(machine, ui.terminalPanes) || !ui.terminalPanes.canWrite) return
            if (!ui.terminalPanes.hostAbilities.forHost(cleanId, hostKind).closeTab) return
            if (cleanId in ui.terminalPanes.busyMachines) return
            if (isDemoModeLocked()) {
                val current = ensureDemoPanesLocked(cleanId)
                val removedKeys = current.hosts.flatMap { it.panes }
                    .filter { it.tabId == cleanTab }
                    .map { TerminalAddress.key(cleanId, it.terminal.ifBlank { it.pane }) }
                    .toSet()
                val updated = current.copy(
                    hosts = current.hosts.map { host ->
                        host.copy(
                            tabs = host.tabs.filterNot { it.id == cleanTab },
                            panes = host.panes.filterNot { it.tabId == cleanTab },
                        )
                    },
                )
                publishDemoPanesLocked(cleanId, updated, SpatialTerminalPanesModel.FEEDBACK_TAB_CLOSED)
                demoClosedKeys = closedKeys + removedKeys
                api = null
                activeScope = defaultScope
            } else {
                val live = activePanesApiLocked(hubGen) ?: return
                if (!live.canWrite(cleanId)) return
                api = live
                activeScope = activeScopeLocked() ?: defaultScope
                state.update { current ->
                    current.copy(
                        terminalPanes = current.terminalPanes.copy(
                            busyMachines = current.terminalPanes.busyMachines + cleanId,
                            errorsByMachine = current.terminalPanes.errorsByMachine - cleanId,
                        ),
                    )
                }
            }
        }
        demoClosedKeys?.let { keys ->
            if (keys.isNotEmpty()) onCloseStandaloneTerminals(hubGen, keys)
            return
        }
        val liveApi = api ?: return
        val job = activeScope.launch {
            val result = runCatching { liveApi.closeTab(cleanId, cleanTab, hostKind) }
            val err = result.exceptionOrNull()
            if (err is CancellationException) throw err
            var succeeded = false
            synchronized(hubStorageLock) {
                if (!isCurrentHubGen(hubGen)) return@launch
                mutationJobsByMachine.remove(cleanId)
                state.update { current ->
                    val tp = current.terminalPanes.copy(busyMachines = current.terminalPanes.busyMachines - cleanId)
                    if (result.isSuccess) {
                        succeeded = true
                        current.copy(terminalPanes = tp.withMachineFeedback(cleanId, SpatialTerminalPanesModel.FEEDBACK_TAB_CLOSED))
                    } else {
                        errorSeqByMachine[cleanId] = (errorSeqByMachine[cleanId] ?: 0L) + 1L
                        current.copy(
                            terminalPanes = tp.withMachineError(
                                cleanId,
                                SpatialErrorFormatting.formatUserFacingError(err!!, current.selectedLanguageTag),
                            ),
                        )
                    }
                }
            }
            if (succeeded) {
                if (closedKeys.isNotEmpty()) onCloseStandaloneTerminals(hubGen, closedKeys)
                refreshMachinePanes(cleanId, expectedHubGen = hubGen)
            }
        }
        registerMutationJob(hubGen, cleanId, job)
    }

    /** Step 1 of 2-step Close Finished: previews finished candidates without closing anything. */
    fun previewCloseFinished(machineId: String, expectedHubGen: Long? = null) {
        val cleanId = machineId.trim()
        if (cleanId.isEmpty()) return
        val hubGen: Long
        val api: TerminalPanes?
        val activeScope: CoroutineScope
        val capturedPanesRef: PanesResponse?
        val capturedLoadSeq: Long
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            hubGen = currentGenLocked()
            val ui = state.value
            val machine = ui.machines.firstOrNull { it.id == cleanId }
            if (!SpatialTerminalPanesModel.canBrowseMachine(machine, ui.terminalPanes) || !ui.terminalPanes.canWrite) return
            if (cleanId in ui.terminalPanes.busyMachines) return
            if (isDemoModeLocked()) {
                val current = ensureDemoPanesLocked(cleanId)
                val candidates = current.hosts.flatMap { it.panes }
                    .filter { !it.agentSession.isNullOrBlank() && it.sessionId.isNullOrBlank() }
                    .map {
                        FinishedPane(
                            pane = it.pane,
                            sessionId = it.agentSession.orEmpty(),
                            tabId = it.tabId,
                            workspaceId = it.workspaceId,
                            why = "agent_stopped",
                        )
                    }
                state.update { st ->
                    val tp = st.terminalPanes
                    if (candidates.isEmpty()) {
                        st.copy(
                            terminalPanes = tp.copy(finishedPreviewByMachine = tp.finishedPreviewByMachine - cleanId)
                                .withMachineFeedback(cleanId, SpatialTerminalPanesModel.FEEDBACK_NO_FINISHED),
                        )
                    } else {
                        st.copy(
                            terminalPanes = tp.copy(
                                finishedPreviewByMachine = tp.finishedPreviewByMachine + (cleanId to FinishedPanes(closed = candidates)),
                                errorsByMachine = tp.errorsByMachine - cleanId,
                            ),
                        )
                    }
                }
                return
            }
            val live = activePanesApiLocked(hubGen) ?: return
            if (!live.canWrite(cleanId)) return
            api = live
            activeScope = activeScopeLocked() ?: defaultScope
            state.update { current ->
                current.copy(
                    terminalPanes = current.terminalPanes.copy(
                        busyMachines = current.terminalPanes.busyMachines + cleanId,
                        errorsByMachine = current.terminalPanes.errorsByMachine - cleanId,
                    ),
                )
            }
        }
        val liveApi = api ?: return
        val job = activeScope.launch {
            val result = runCatching { liveApi.closeFinished(cleanId, preview = true) }
            val err = result.exceptionOrNull()
            if (err is CancellationException) throw err
            synchronized(hubStorageLock) {
                if (!isCurrentHubGen(hubGen)) return@launch
                mutationJobsByMachine.remove(cleanId)
                state.update { current ->
                    val tp = current.terminalPanes.copy(busyMachines = current.terminalPanes.busyMachines - cleanId)
                    if (result.isSuccess) {
                        val preview = result.getOrThrow()
                        if (preview.closed.isEmpty()) {
                            current.copy(
                                terminalPanes = tp.copy(finishedPreviewByMachine = tp.finishedPreviewByMachine - cleanId)
                                    .withMachineFeedback(cleanId, SpatialTerminalPanesModel.FEEDBACK_NO_FINISHED),
                            )
                        } else {
                            current.copy(
                                terminalPanes = tp.copy(
                                    finishedPreviewByMachine = tp.finishedPreviewByMachine + (cleanId to preview),
                                ),
                            )
                        }
                    } else {
                        errorSeqByMachine[cleanId] = (errorSeqByMachine[cleanId] ?: 0L) + 1L
                        current.copy(
                            terminalPanes = tp.withMachineError(
                                cleanId,
                                SpatialErrorFormatting.formatUserFacingError(err!!, current.selectedLanguageTag),
                            ),
                        )
                    }
                }
            }
        }
        registerMutationJob(hubGen, cleanId, job)
    }

    /** Step 2 of 2-step Close Finished: sends ONLY the exact pane IDs from the active machine preview. */
    fun confirmCloseFinished(machineId: String, paneIds: List<String>, expectedHubGen: Long? = null) {
        val cleanId = machineId.trim()
        val cleanPanes = paneIds.map(String::trim).filter(String::isNotEmpty).distinct()
        if (cleanId.isEmpty() || cleanPanes.isEmpty()) return
        val hubGen: Long
        val api: TerminalPanes?
        val activeScope: CoroutineScope
        val confirmedPanes: List<String>
        var demoClosedKeys: Set<SessionKey>? = null
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            hubGen = currentGenLocked()
            val ui = state.value
            val machine = ui.machines.firstOrNull { it.id == cleanId }
            if (!SpatialTerminalPanesModel.canBrowseMachine(machine, ui.terminalPanes) || !ui.terminalPanes.canWrite) return
            if (cleanId in ui.terminalPanes.busyMachines) return
            val preview = ui.terminalPanes.finishedPreviewByMachine[cleanId] ?: return
            val previewIds = preview.closed.map { it.pane.trim() }.filter(String::isNotEmpty).distinct()
            if (previewIds.isEmpty() || cleanPanes.toSet() != previewIds.toSet()) return
            confirmedPanes = previewIds
            if (isDemoModeLocked()) {
                val current = ensureDemoPanesLocked(cleanId)
                val targetSet = confirmedPanes.toSet()
                val eligibleSet = current.hosts.flatMap { it.panes }
                    .filter { it.pane in targetSet && !it.agentSession.isNullOrBlank() && it.sessionId.isNullOrBlank() }
                    .map { it.pane }
                    .toSet()
                val removedKeys = current.hosts.flatMap { it.panes }
                    .filter { it.pane in eligibleSet }
                    .map { TerminalAddress.key(cleanId, it.terminal.ifBlank { it.pane }) }
                    .toSet()
                val updated = current.copy(
                    hosts = current.hosts.map { host ->
                        val remaining = host.panes.filterNot { it.pane in eligibleSet }
                        val remainingTabs = remaining.map { it.tabId }.toSet()
                        host.copy(panes = remaining, tabs = host.tabs.filter { it.id in remainingTabs })
                    },
                )
                publishDemoPanesLocked(cleanId, updated, SpatialTerminalPanesModel.FEEDBACK_FINISHED_CLOSED, count = removedKeys.size)
                demoClosedKeys = removedKeys
                api = null
                activeScope = defaultScope
            } else {
                val live = activePanesApiLocked(hubGen) ?: return
                if (!live.canWrite(cleanId)) return
                api = live
                activeScope = activeScopeLocked() ?: defaultScope
                state.update { current ->
                    current.copy(
                        terminalPanes = current.terminalPanes.copy(
                            busyMachines = current.terminalPanes.busyMachines + cleanId,
                            errorsByMachine = current.terminalPanes.errorsByMachine - cleanId,
                        ),
                    )
                }
            }
        }
        demoClosedKeys?.let { keys ->
            if (keys.isNotEmpty()) onCloseStandaloneTerminals(hubGen, keys)
            return
        }
        val liveApi = api ?: return
        val job = activeScope.launch {
            val result = runCatching { liveApi.closeFinished(cleanId, preview = false, panes = confirmedPanes) }
            val err = result.exceptionOrNull()
            if (err is CancellationException) throw err
            var closedKeys: Set<SessionKey> = emptySet()
            var succeeded = false
            synchronized(hubStorageLock) {
                if (!isCurrentHubGen(hubGen)) return@launch
                mutationJobsByMachine.remove(cleanId)
                state.update { current ->
                    val tp = current.terminalPanes.copy(
                        busyMachines = current.terminalPanes.busyMachines - cleanId,
                        finishedPreviewByMachine = current.terminalPanes.finishedPreviewByMachine - cleanId,
                    )
                    if (result.isSuccess) {
                        succeeded = true
                        val outcome = result.getOrThrow()
                        closedKeys = outcome.closed.map { TerminalAddress.key(cleanId, it.pane) }.toSet()
                        current.copy(
                            terminalPanes = tp.withMachineFeedback(
                                cleanId,
                                SpatialTerminalPanesModel.FEEDBACK_FINISHED_CLOSED,
                                count = outcome.closed.size,
                            ),
                        )
                    } else {
                        errorSeqByMachine[cleanId] = (errorSeqByMachine[cleanId] ?: 0L) + 1L
                        current.copy(
                            terminalPanes = tp.withMachineError(
                                cleanId,
                                SpatialErrorFormatting.formatUserFacingError(err!!, current.selectedLanguageTag),
                            ),
                        )
                    }
                }
            }
            if (succeeded) {
                if (closedKeys.isNotEmpty()) onCloseStandaloneTerminals(hubGen, closedKeys)
                refreshMachinePanes(cleanId, expectedHubGen = hubGen)
            }
        }
        registerMutationJob(hubGen, cleanId, job)
    }

    fun dismissFinishedPreview(machineId: String, expectedHubGen: Long? = null) {
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            state.update { current ->
                current.copy(
                    terminalPanes = current.terminalPanes.copy(
                        finishedPreviewByMachine = current.terminalPanes.finishedPreviewByMachine - machineId,
                    ),
                )
            }
        }
    }

    fun dismissMachineError(machineId: String, expectedHubGen: Long? = null) {
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            state.update { current ->
                current.copy(
                    terminalPanes = current.terminalPanes.copy(
                        errorsByMachine = current.terminalPanes.errorsByMachine - machineId,
                    ),
                )
            }
        }
    }

    fun dismissGitReceipt(machineId: String, expectedHubGen: Long? = null) {
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            state.update { current ->
                current.copy(
                    terminalPanes = current.terminalPanes.copy(
                        gitReceiptByMachine = current.terminalPanes.gitReceiptByMachine - machineId,
                    ),
                )
            }
        }
    }

    /**
     * Runs `POST /api/v1/machines/{mid}/panes/git` (`fetch` / `pull` / `push`) gated by `abilities.git`,
     * `canWrite`, and per-machine busy serialization. Redacts all diagnostics before storing in state.
     */
    fun gitPaneAction(
        machineId: String,
        op: PaneGitOp,
        pane: String? = null,
        workspaceId: String? = null,
        hostKind: String? = null,
        expectedBranch: String? = null,
        expectedCwd: String? = null,
        expectedHubGen: Long? = null,
    ) {
        val cleanId = machineId.trim()
        val cleanPane = pane?.trim()?.takeIf(String::isNotEmpty)
        val cleanWorkspace = workspaceId?.trim()?.takeIf(String::isNotEmpty)
        if (cleanId.isEmpty() || (cleanPane == null && cleanWorkspace == null)) return
        val hubGen: Long
        val myEpoch: Long
        val api: TerminalPanes?
        val activeScope: CoroutineScope
        val capturedPanesRef: PanesResponse?
        val capturedLoadSeq: Long
        val capturedTargetCwd: String?
        val capturedTargetBranch: String?
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            hubGen = currentGenLocked()
            myEpoch = capabilityEpoch
            val ui = state.value
            val machine = ui.machines.firstOrNull { it.id == cleanId }
            if (!SpatialTerminalPanesModel.canBrowseMachine(machine, ui.terminalPanes)) return
            if (!ui.terminalPanes.canWrite) {
                // P2-01(R19) / P2-02(R20): Clear stale Git success and surface ERROR_READ_ONLY for Fetch, Pull, and Push.
                rejectPushSynchronouslyLocked(cleanId, SpatialTerminalPanesModel.ERROR_READ_ONLY)
                return
            }
            if (!ui.terminalPanes.hostAbilities.forHost(cleanId, hostKind).git) return
            if (cleanId in ui.terminalPanes.busyMachines) return
            // P1-01(R6) / P2-09(R5) / P2-01(R18): Require workspace target + non-blank branch & cwd for live Push.
            if (op == PaneGitOp.Push && !isDemoModeLocked()) {
                val space = cleanWorkspace?.let { wsId ->
                    ui.terminalPanes.responseFor(cleanId)
                        ?.hosts
                        ?.firstOrNull { h -> hostKind == null || h.kind == hostKind }
                        ?.workspaces
                        ?.firstOrNull { it.id == wsId }
                }
                val hasCompleteExpectation = cleanWorkspace != null &&
                    !expectedBranch.isNullOrBlank() && !expectedCwd.isNullOrBlank()
                if (!hasCompleteExpectation || space == null || space.branch != expectedBranch || space.cwd != expectedCwd) {
                    rejectPushSynchronouslyLocked(cleanId, SpatialTerminalPanesModel.ERROR_PUSH_TARGET_CHANGED)
                    return
                }
            }
            if (isDemoModeLocked()) {
                val outcome = when (op) {
                    PaneGitOp.Fetch -> PaneGitResult.OUTCOME_FETCHED
                    PaneGitOp.Pull -> PaneGitResult.OUTCOME_UP_TO_DATE
                    PaneGitOp.Push -> PaneGitResult.OUTCOME_NOTHING_TO_PUSH
                }
                state.update { current ->
                    val tp = current.terminalPanes.withMachineFeedback(cleanId, SpatialTerminalPanesModel.FEEDBACK_GIT_OK)
                    val receipt = SpatialTerminalGitReceipt(
                        op = op,
                        outcome = outcome,
                        message = "",
                        outputPreview = "",
                        seq = tp.feedbackCounter,
                    )
                    current.copy(
                        terminalPanes = tp.copy(
                            gitReceiptByMachine = tp.gitReceiptByMachine + (cleanId to receipt),
                        ),
                    )
                }
                return
            }
            val live = activePanesApiLocked(hubGen) ?: return
            if (!live.canWrite(cleanId)) {
                // P2-01(R19) / P2-02(R20): Clear stale Git success and surface ERROR_READ_ONLY for Fetch, Pull, and Push.
                rejectPushSynchronouslyLocked(cleanId, SpatialTerminalPanesModel.ERROR_READ_ONLY)
                return
            }
            api = live
            activeScope = activeScopeLocked() ?: defaultScope
            capturedPanesRef = state.value.terminalPanes.panesByMachine[cleanId]
            capturedLoadSeq = loadSeqByMachine[cleanId] ?: 0L
            // P2-02(R23) / P2-01(R25): Capture initial workspace cwd and branch so queued Fetch/Pull reject
            // target removal, repo replacement, or branch switches before dispatch.
            val capturedSpace = cleanWorkspace?.let { wsId ->
                capturedPanesRef?.hosts
                    ?.firstOrNull { h -> hostKind == null || h.kind == hostKind }
                    ?.workspaces
                    ?.firstOrNull { it.id == wsId }
            }
            capturedTargetCwd = capturedSpace?.cwd
            capturedTargetBranch = capturedSpace?.branch
            state.update { current ->
                val tp = current.terminalPanes
                // P2-09(R2): Clear stale FEEDBACK_GIT_OK alongside its receipt so dismissing an error never restores it!
                val clearedFeedback = if (tp.feedbackByMachine[cleanId]?.code == SpatialTerminalPanesModel.FEEDBACK_GIT_OK) {
                    tp.feedbackByMachine - cleanId
                } else {
                    tp.feedbackByMachine
                }
                current.copy(
                    terminalPanes = tp.copy(
                        busyMachines = tp.busyMachines + cleanId,
                        errorsByMachine = tp.errorsByMachine - cleanId,
                        gitReceiptByMachine = tp.gitReceiptByMachine - cleanId,
                        feedbackByMachine = clearedFeedback,
                    ),
                )
            }
        }
        val liveApi = api ?: return
        // P1-04(R2): Register LAZY job BEFORE starting so immediate CancellationException cannot race cleanup!
        val job = activeScope.launch(start = CoroutineStart.LAZY) {
            val selfJob = currentCoroutineContext()[Job]
            var finishedCleanly = false
            try {
                val result = runCatching {
                    // P1-01(R5) / P2-01(R18): Re-verify write permission and authoritative target for EVERY live Push.
                    if (op == PaneGitOp.Push) {
                        if (cleanWorkspace == null) {
                            synchronized(hubStorageLock) {
                                if (!isCurrentHubGen(hubGen) || capabilityEpoch != myEpoch || mutationJobsByMachine[cleanId] !== selfJob) {
                                    return@launch
                                }
                                mutationJobsByMachine.remove(cleanId)
                                finishedCleanly = true
                                errorSeqByMachine[cleanId] = (errorSeqByMachine[cleanId] ?: 0L) + 1L
                                val rejectCode = if (!state.value.terminalPanes.canWrite || !liveApi.canWrite(cleanId)) {
                                    SpatialTerminalPanesModel.ERROR_READ_ONLY
                                } else {
                                    SpatialTerminalPanesModel.ERROR_PUSH_TARGET_CHANGED
                                }
                                state.update { current ->
                                    val tp = current.terminalPanes
                                    val clearedFeedback = if (tp.feedbackByMachine[cleanId]?.code == SpatialTerminalPanesModel.FEEDBACK_GIT_OK) {
                                        tp.feedbackByMachine - cleanId
                                    } else {
                                        tp.feedbackByMachine
                                    }
                                    current.copy(
                                        terminalPanes = tp.copy(
                                            busyMachines = tp.busyMachines - cleanId,
                                            loadingMachines = tp.loadingMachines - cleanId,
                                            gitReceiptByMachine = tp.gitReceiptByMachine - cleanId,
                                            feedbackByMachine = clearedFeedback,
                                        ).withMachineError(cleanId, rejectCode),
                                    )
                                }
                            }
                            return@launch
                        }
                        val fresh = liveApi.panes(cleanId)
                        val freshHost = fresh.hosts
                            .firstOrNull { h -> hostKind == null || h.kind == hostKind }
                        val freshSpace = freshHost?.workspaces?.firstOrNull { it.id == cleanWorkspace }
                        // P2-05(R10) / P2-03(R11) / P2-05(R12) / P1-01(R15): Report capability withdrawal distinctly
                        // AND verify the live repo branch via SessionFiles.status() to bypass the node's 3s panes cache!
                        val freshGitAllowed = freshHost != null && HostAbilities.of(freshHost).git
                        var pushAbortCode = when {
                            !freshGitAllowed -> SpatialTerminalPanesModel.ERROR_GIT_UNAVAILABLE
                            freshSpace == null ||
                                freshSpace.branch.isNullOrBlank() ||
                                freshSpace.cwd.isNullOrBlank() ||
                                freshSpace.branch != expectedBranch ||
                                freshSpace.cwd != expectedCwd -> SpatialTerminalPanesModel.ERROR_PUSH_TARGET_CHANGED
                            else -> null
                        }
                        if (pushAbortCode == null && verifyLiveGitBranch != null && !expectedCwd.isNullOrBlank()) {
                            val liveBranch = verifyLiveGitBranch(hubGen, cleanId, expectedCwd)
                                ?.trim()
                                ?.takeIf(String::isNotEmpty)
                            if (liveBranch != expectedBranch) {
                                pushAbortCode = SpatialTerminalPanesModel.ERROR_PUSH_TARGET_CHANGED
                            }
                        }
                        // P1-01(R16) / P2-02(R17): Re-validate write permission, latest cached workspace, capabilities,
                        // and mutation ownership atomically under hubStorageLock immediately before dispatching Push!
                        val dispatchRejectedCode: String? = synchronized(hubStorageLock) {
                            if (!isCurrentHubGen(hubGen) || capabilityEpoch != myEpoch || mutationJobsByMachine[cleanId] !== selfJob) {
                                return@launch
                            }
                            val writeAllowed = state.value.terminalPanes.canWrite && liveApi.canWrite(cleanId)
                            when {
                                !writeAllowed -> SpatialTerminalPanesModel.ERROR_READ_ONLY
                                pushAbortCode != null -> pushAbortCode
                                else -> {
                                    val latestResp = state.value.terminalPanes.responseFor(cleanId)
                                    val latestHost = latestResp?.hosts?.firstOrNull { h -> hostKind == null || h.kind == hostKind }
                                    val latestSpace = latestHost?.workspaces?.firstOrNull { it.id == cleanWorkspace }
                                    val latestGitAllowed = latestHost != null && HostAbilities.of(latestHost).git
                                    when {
                                        !latestGitAllowed -> SpatialTerminalPanesModel.ERROR_GIT_UNAVAILABLE
                                        latestSpace == null ||
                                            latestSpace.branch.isNullOrBlank() ||
                                            latestSpace.cwd.isNullOrBlank() ||
                                            latestSpace.branch != expectedBranch ||
                                            latestSpace.cwd != expectedCwd -> SpatialTerminalPanesModel.ERROR_PUSH_TARGET_CHANGED
                                        else -> null
                                    }
                                }
                            }
                        }
                        if (dispatchRejectedCode != null) {
                            var hostKindsToHydrate: List<String> = emptyList()
                            synchronized(hubStorageLock) {
                                if (!isCurrentHubGen(hubGen) || capabilityEpoch != myEpoch || mutationJobsByMachine[cleanId] !== selfJob) {
                                    return@launch
                                }
                                mutationJobsByMachine.remove(cleanId)
                                finishedCleanly = true
                                // P2-01(R17): Fence preflight inventory publication against intervening refreshes.
                                val hasNewerInventory = (loadSeqByMachine[cleanId] ?: 0L) != capturedLoadSeq ||
                                    state.value.terminalPanes.panesByMachine[cleanId] !== capturedPanesRef
                                if (!hasNewerInventory) {
                                    loadSeqByMachine[cleanId] = (loadSeqByMachine[cleanId] ?: 0L) + 1L
                                    loadJobsByMachine.remove(cleanId)?.cancel()
                                }
                                errorSeqByMachine[cleanId] = (errorSeqByMachine[cleanId] ?: 0L) + 1L
                                state.update { current ->
                                    val tp = current.terminalPanes
                                    val clearedFeedback = if (tp.feedbackByMachine[cleanId]?.code == SpatialTerminalPanesModel.FEEDBACK_GIT_OK) {
                                        tp.feedbackByMachine - cleanId
                                    } else {
                                        tp.feedbackByMachine
                                    }
                                    val nextBase = if (pushAbortCode != null && !hasNewerInventory) {
                                        // P2-02(R18) / P2-03(R19) / P2-04(R19): Reconcile pending launches, invalidate
                                        // Close Finished preview, and hydrate discovered host launcher catalogs.
                                        val remainingPending = reconcilePendingLaunchedPanesLocked(cleanId, fresh)
                                        val nextPendingMap = if (remainingPending.isEmpty()) {
                                            tp.pendingLaunchPanesByMachine - cleanId
                                        } else {
                                            tp.pendingLaunchPanesByMachine + (cleanId to remainingPending)
                                        }
                                        hostKindsToHydrate = fresh.hosts
                                            .mapNotNull { h -> h.kind.trim().takeIf(String::isNotEmpty) }
                                            .distinct()
                                        tp.copy(
                                            panesByMachine = tp.panesByMachine + (cleanId to fresh),
                                            hostAbilities = tp.hostAbilities.remember(cleanId, fresh),
                                            finishedPreviewByMachine = tp.finishedPreviewByMachine - cleanId,
                                            pendingLaunchPanesByMachine = nextPendingMap,
                                        )
                                    } else {
                                        tp
                                    }
                                    current.copy(
                                        terminalPanes = nextBase.copy(
                                            busyMachines = nextBase.busyMachines - cleanId,
                                            // P2-02(R21): Preserve loading marker when a newer refresh retains ownership.
                                            loadingMachines = if (hasNewerInventory) nextBase.loadingMachines else nextBase.loadingMachines - cleanId,
                                            gitReceiptByMachine = nextBase.gitReceiptByMachine - cleanId,
                                            feedbackByMachine = clearedFeedback,
                                        ).withMachineError(cleanId, dispatchRejectedCode),
                                    )
                                }
                            }
                            hostKindsToHydrate.forEach { kind ->
                                onEnsureHostLaunchersLoaded(cleanId, kind, hubGen, true)
                            }
                            return@launch
                        }
                    }
                    // P2-01(R21) / P2-02(R22) / P2-02(R23): Revalidate write permission, target existence, Git capability,
                    // and workspace cwd (rejecting missing host/workspace and repo replacement) before queued Fetch/Pull.
                    if (op != PaneGitOp.Push) {
                        val rejectCode: String? = synchronized(hubStorageLock) {
                            if (!isCurrentHubGen(hubGen) || capabilityEpoch != myEpoch || mutationJobsByMachine[cleanId] !== selfJob) {
                                return@launch
                            }
                            val latestResp = state.value.terminalPanes.responseFor(cleanId)
                            val latestHost = latestResp?.hosts?.firstOrNull { h -> hostKind == null || h.kind == hostKind }
                            val latestSpace = cleanWorkspace?.let { wsId ->
                                latestHost?.workspaces?.firstOrNull { it.id == wsId }
                            }
                            val code = when {
                                !state.value.terminalPanes.canWrite || !liveApi.canWrite(cleanId) ->
                                    SpatialTerminalPanesModel.ERROR_READ_ONLY
                                latestHost == null || !HostAbilities.of(latestHost).git ->
                                    SpatialTerminalPanesModel.ERROR_GIT_UNAVAILABLE
                                cleanWorkspace != null && (latestSpace == null ||
                                    (!capturedTargetCwd.isNullOrBlank() && latestSpace.cwd != capturedTargetCwd) ||
                                    (!capturedTargetBranch.isNullOrBlank() && latestSpace.branch != capturedTargetBranch)) ->
                                    SpatialTerminalPanesModel.ERROR_GIT_TARGET_CHANGED
                                cleanPane != null && latestHost.panes.none { it.pane == cleanPane } ->
                                    SpatialTerminalPanesModel.ERROR_GIT_TARGET_CHANGED
                                else -> null
                            }
                            if (code != null) {
                                mutationJobsByMachine.remove(cleanId)
                                finishedCleanly = true
                                errorSeqByMachine[cleanId] = (errorSeqByMachine[cleanId] ?: 0L) + 1L
                                state.update { current ->
                                    val tp = current.terminalPanes
                                    val clearedFeedback = if (tp.feedbackByMachine[cleanId]?.code == SpatialTerminalPanesModel.FEEDBACK_GIT_OK) {
                                        tp.feedbackByMachine - cleanId
                                    } else {
                                        tp.feedbackByMachine
                                    }
                                    current.copy(
                                        terminalPanes = tp.copy(
                                            busyMachines = tp.busyMachines - cleanId,
                                            gitReceiptByMachine = tp.gitReceiptByMachine - cleanId,
                                            feedbackByMachine = clearedFeedback,
                                        ).withMachineError(cleanId, code),
                                    )
                                }
                            }
                            code
                        }
                        if (rejectCode != null) return@launch
                    }
                    liveApi.gitPaneAction(
                        machineId = cleanId,
                        op = op,
                        pane = cleanPane,
                        workspaceId = cleanWorkspace,
                        kind = hostKind?.trim()?.takeIf(String::isNotEmpty),
                    )
                }
                val err = result.exceptionOrNull()
                if (err is CancellationException) throw err
                synchronized(hubStorageLock) {
                    if (!isCurrentHubGen(hubGen) || capabilityEpoch != myEpoch || mutationJobsByMachine[cleanId] !== selfJob) {
                        return@launch
                    }
                    mutationJobsByMachine.remove(cleanId)
                    finishedCleanly = true
                    state.update { current ->
                        val tp = current.terminalPanes.copy(busyMachines = current.terminalPanes.busyMachines - cleanId)
                        if (result.isSuccess) {
                            val gitRes = result.getOrThrow()
                            val updatedTp = tp.withMachineFeedback(cleanId, SpatialTerminalPanesModel.FEEDBACK_GIT_OK)
                            val receipt = SpatialTerminalGitReceipt(
                                op = op,
                                outcome = SpatialTerminalV2Model.normalizeOutcome(op, gitRes),
                                message = SpatialTerminalV2Model.sanitizeDiagnostic(
                                    gitRes.message,
                                    SpatialTerminalV2Model.MAX_GIT_MESSAGE_LENGTH,
                                ),
                                outputPreview = SpatialTerminalV2Model.sanitizeDiagnostic(
                                    gitRes.output,
                                    SpatialTerminalV2Model.MAX_GIT_OUTPUT_PREVIEW_LENGTH,
                                ),
                                seq = updatedTp.feedbackCounter,
                            )
                            current.copy(
                                terminalPanes = updatedTp.copy(
                                    gitReceiptByMachine = updatedTp.gitReceiptByMachine + (cleanId to receipt),
                                ),
                            )
                        } else {
                            // P1-04(R1) & P2-01(R9): Mark newer error sequence and sanitize formatted failure diagnostics!
                            errorSeqByMachine[cleanId] = (errorSeqByMachine[cleanId] ?: 0L) + 1L
                            val sanitizedErr = SpatialTerminalV2Model.sanitizeDiagnostic(
                                SpatialErrorFormatting.formatUserFacingError(err!!, current.selectedLanguageTag),
                                SpatialTerminalV2Model.MAX_GIT_MESSAGE_LENGTH,
                            )
                            current.copy(
                                terminalPanes = tp.withMachineError(cleanId, sanitizedErr),
                            )
                        }
                    }
                }
            } finally {
                // P2-06(R1) & P1-04(R2) & P2-05(R4): Clear mutation job & busy lock only if still owner & epoch.
                if (!finishedCleanly) {
                    synchronized(hubStorageLock) {
                        if (isCurrentHubGen(hubGen) && capabilityEpoch == myEpoch && mutationJobsByMachine[cleanId] === selfJob) {
                            mutationJobsByMachine.remove(cleanId)
                            state.update { current ->
                                current.copy(
                                    terminalPanes = current.terminalPanes.copy(
                                        busyMachines = current.terminalPanes.busyMachines - cleanId,
                                    ),
                                )
                            }
                        }
                    }
                }
            }
        }
        startTrackedMutationJob(hubGen, myEpoch, cleanId, job)
    }

    /**
     * Runs `POST /api/v1/machines/{mid}/panes/agent` to start an agent inside an existing plain-shell pane,
     * gated by `abilities.runHere`, per-launcher `AgentLauncher.canRunHere`, `canWrite`, and plain-shell check.
     */
    fun runAgentInPane(
        machineId: String,
        pane: String,
        launcher: String,
        hostKind: String? = null,
        expectedHubGen: Long? = null,
    ) {
        val cleanId = machineId.trim()
        val cleanPane = pane.trim()
        val cleanLauncher = launcher.trim()
        if (cleanId.isEmpty() || cleanPane.isEmpty()) return
        val hubGen: Long
        val myAgentEpoch: Long
        var startNavToken: Long? = null
        val api: TerminalPanes?
        val activeScope: CoroutineScope
        var priorAgentSession: String?
        var demoOpened: Triple<SessionKey, String, PaneItem>? = null
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            hubGen = currentGenLocked()
            myAgentEpoch = capabilityEpoch
            val ui = state.value
            val machine = ui.machines.firstOrNull { it.id == cleanId }
            if (!SpatialTerminalPanesModel.canBrowseMachine(machine, ui.terminalPanes)) return
            if (!ui.terminalPanes.canWrite || (!isDemoModeLocked() && activePanesApiLocked(hubGen)?.canWrite(cleanId) == false)) {
                // P2-02(R20): Clear stale launch success and surface ERROR_READ_ONLY before target/launcher checks.
                rejectAgentLaunchSynchronouslyLocked(cleanId, SpatialTerminalPanesModel.ERROR_READ_ONLY)
                return
            }
            if (cleanId in ui.terminalPanes.busyMachines) return
            // P1-02(R1) / P1-01(R2) / P2-04(R18) / P2-02(R19) / P2-01(R20): Resolve target host from complete inventory
            // FIRST so runHere capability and launcher catalog checks always match the pane's actual host!
            val currentResponse = ui.terminalPanes.responseFor(cleanId)
            val targetHost = currentResponse?.hosts?.firstOrNull { h ->
                (hostKind == null || h.kind == hostKind) && h.panes.any { it.pane == cleanPane }
            } ?: return
            if (!HostAbilities.of(targetHost).runHere) return
            if (!SpatialTerminalV2Model.isValidLauncher(cleanLauncher)) {
                rejectAgentLaunchSynchronouslyLocked(cleanId, SpatialTerminalPanesModel.ERROR_INVALID_LAUNCHER)
                return
            }
            val resolvedHostKind = hostKind?.trim()?.takeIf(String::isNotEmpty)
                ?: targetHost.kind.trim().takeIf(String::isNotEmpty)
            val hostCount = currentResponse.hosts.size
            val advertisedLaunchers = if (hostCount > 1) {
                resolvedHostKind?.let { ui.agentModes.launchersFor(cleanId, it) }
                    ?: if (isDemoModeLocked()) SpatialAgentModesModel.demoLaunchers() else null
            } else {
                ui.agentModes.launchersFor(cleanId, resolvedHostKind)
                    ?: ui.agentModes.launchersFor(cleanId, null)
                    ?: if (isDemoModeLocked()) SpatialAgentModesModel.demoLaunchers() else null
            }
            if (!SpatialTerminalV2Model.isLauncherAllowed(cleanLauncher, advertisedLaunchers)) {
                // P2-01(R15): Clear stale FEEDBACK_AGENT_STARTED on synchronous rejection too!
                rejectAgentLaunchSynchronouslyLocked(cleanId, SpatialTerminalPanesModel.ERROR_LAUNCHER_UNSUPPORTED)
                return
            }
            val targetPane = targetHost.panes.firstOrNull { it.pane == cleanPane }
            if (targetPane == null ||
                !targetPane.agent.isNullOrBlank() ||
                !targetPane.sessionId.isNullOrBlank() ||
                (cleanId to cleanPane) in pendingLaunchedPanes
            ) {
                return
            }
            priorAgentSession = targetPane.agentSession?.trim()?.takeIf(String::isNotEmpty)
            if (isDemoModeLocked()) {
                val current = ensureDemoPanesLocked(cleanId)
                val host = current.hosts.firstOrNull { h ->
                    (hostKind == null || h.kind == hostKind) && h.panes.any { it.pane == cleanPane }
                } ?: return
                val source = host.panes.first { it.pane == cleanPane }
                demoPaneCounter += 1
                // P2-07(R4): Keep sessionId=null so reopening routes back to the exact same `pane:` terminal,
                // while clearing `agentSession` and setting `agent`/`status` so Close Finished preserves it.
                val updatedPane = source.copy(
                    agent = cleanLauncher,
                    status = "working",
                    title = cleanLauncher,
                    foreground = null,
                    agentSession = null,
                    sessionId = null,
                )
                val updatedHost = host.copy(
                    panes = host.panes.map { if (it.pane == cleanPane) updatedPane else it },
                )
                val updated = current.copy(hosts = current.hosts.map { if (it === host) updatedHost else it })
                publishDemoPanesLocked(cleanId, updated, SpatialTerminalPanesModel.FEEDBACK_AGENT_STARTED)
                demoOpened = Triple(TerminalAddress.key(cleanId, updatedPane.terminal.ifBlank { updatedPane.pane }), host.kind, updatedPane)
                api = null
                activeScope = defaultScope
            } else {
                val live = activePanesApiLocked(hubGen) ?: return
                if (!live.canWrite(cleanId)) {
                    // P2-02(R20): Clear stale launch success and surface ERROR_READ_ONLY.
                    rejectAgentLaunchSynchronouslyLocked(cleanId, SpatialTerminalPanesModel.ERROR_READ_ONLY)
                    return
                }
                api = live
                activeScope = activeScopeLocked() ?: defaultScope
                startNavToken = advanceNavTokenLocked()
                state.update { current ->
                    val tp = current.terminalPanes
                    // P2-01(R14): Clear stale FEEDBACK_AGENT_STARTED so dismissing a failed launch never restores it!
                    val clearedFeedback = if (tp.feedbackByMachine[cleanId]?.code == SpatialTerminalPanesModel.FEEDBACK_AGENT_STARTED) {
                        tp.feedbackByMachine - cleanId
                    } else {
                        tp.feedbackByMachine
                    }
                    current.copy(
                        terminalPanes = tp.copy(
                            busyMachines = tp.busyMachines + cleanId,
                            errorsByMachine = tp.errorsByMachine - cleanId,
                            feedbackByMachine = clearedFeedback,
                        ),
                    )
                }
            }
        }
        demoOpened?.let { (paneKey, kind, updatedPane) ->
            onOpenStandaloneTerminal(
                hubGen,
                paneKey,
                SpatialTerminalPanesModel.paneDisplayTitle(updatedPane),
                kind,
                updatedPane.workspaceId.takeIf(String::isNotBlank),
                updatedPane.tabId.takeIf(String::isNotBlank),
                updatedPane.pane,
                false,
                false,
                null,
            )
            return
        }
        val liveApi = api ?: return
        val expectedNavToken = startNavToken
        // P1-04(R2): Register LAZY job BEFORE starting so immediate CancellationException cannot race cleanup!
        val job = activeScope.launch(start = CoroutineStart.LAZY) {
            val selfJob = currentCoroutineContext()[Job]
            var finishedCleanly = false
            var startedSessionId = ""
            var succeeded = false
            try {
                // P2-01(R21) / P2-02(R22): Revalidate write permission, target host runHere capability, plain-shell
                // eligibility, and launcher catalog immediately before dispatching queued Run Agent.
                val preDispatchRejected = synchronized(hubStorageLock) {
                    if (!isCurrentHubGen(hubGen) || capabilityEpoch != myAgentEpoch || mutationJobsByMachine[cleanId] !== selfJob) {
                        return@launch
                    }
                    val latestUi = state.value
                    val latestResp = latestUi.terminalPanes.responseFor(cleanId)
                    val latestHost = latestResp?.hosts?.firstOrNull { h ->
                        (hostKind == null || h.kind == hostKind) && h.panes.any { it.pane == cleanPane }
                    }
                    val latestResolvedHostKind = hostKind?.trim()?.takeIf(String::isNotEmpty)
                        ?: latestHost?.kind?.trim()?.takeIf(String::isNotEmpty)
                    val latestHostCount = latestResp?.hosts?.size ?: 0
                    val latestLaunchers = if (latestHostCount > 1) {
                        latestResolvedHostKind?.let { latestUi.agentModes.launchersFor(cleanId, it) }
                    } else {
                        latestUi.agentModes.launchersFor(cleanId, latestResolvedHostKind)
                            ?: latestUi.agentModes.launchersFor(cleanId, null)
                    }
                    val latestPane = latestHost?.panes?.firstOrNull { it.pane == cleanPane }
                    val paneIneligible = latestPane == null ||
                        !latestPane.agent.isNullOrBlank() ||
                        !latestPane.sessionId.isNullOrBlank() ||
                        (cleanId to cleanPane) in pendingLaunchedPanes
                    val errorCode: String? = when {
                        !latestUi.terminalPanes.canWrite || !liveApi.canWrite(cleanId) ->
                            SpatialTerminalPanesModel.ERROR_READ_ONLY
                        latestHost == null || !HostAbilities.of(latestHost).runHere ->
                            SpatialTerminalPanesModel.ERROR_LAUNCHER_UNSUPPORTED
                        !SpatialTerminalV2Model.isLauncherAllowed(cleanLauncher, latestLaunchers) ->
                            SpatialTerminalPanesModel.ERROR_LAUNCHER_UNSUPPORTED
                        else -> null
                    }
                    if (errorCode != null || paneIneligible) {
                        mutationJobsByMachine.remove(cleanId)
                        finishedCleanly = true
                        if (errorCode != null) {
                            errorSeqByMachine[cleanId] = (errorSeqByMachine[cleanId] ?: 0L) + 1L
                        }
                        state.update { current ->
                            val tp = current.terminalPanes
                            val clearedFeedback = if (errorCode != null &&
                                tp.feedbackByMachine[cleanId]?.code == SpatialTerminalPanesModel.FEEDBACK_AGENT_STARTED
                            ) {
                                tp.feedbackByMachine - cleanId
                            } else {
                                tp.feedbackByMachine
                            }
                            val nextTp = tp.copy(
                                busyMachines = tp.busyMachines - cleanId,
                                feedbackByMachine = clearedFeedback,
                            )
                            current.copy(
                                terminalPanes = if (errorCode != null) nextTp.withMachineError(cleanId, errorCode) else nextTp,
                            )
                        }
                        true
                    } else {
                        // P2-03(R23): Refresh pre-launch stopped session identity from the validated dispatch-time pane!
                        priorAgentSession = latestPane.agentSession?.trim()?.takeIf(String::isNotEmpty)
                        false
                    }
                }
                if (preDispatchRejected) return@launch
                val result = runCatching { liveApi.runAgentInPane(cleanId, cleanPane, cleanLauncher) }
                val err = result.exceptionOrNull()
                if (err is CancellationException) throw err
                synchronized(hubStorageLock) {
                    if (!isCurrentHubGen(hubGen) || capabilityEpoch != myAgentEpoch || mutationJobsByMachine[cleanId] !== selfJob) {
                        return@launch
                    }
                    mutationJobsByMachine.remove(cleanId)
                    finishedCleanly = true
                    state.update { current ->
                        val tp = current.terminalPanes.copy(busyMachines = current.terminalPanes.busyMachines - cleanId)
                        if (result.isSuccess) {
                            succeeded = true
                            startedSessionId = result.getOrThrow().sessionId.trim()
                            pendingLaunchedPanes[cleanId to cleanPane] = PendingLaunch(
                                sessionId = startedSessionId,
                                priorAgentSession = priorAgentSession,
                            )
                            val pendingIds = pendingLaunchedPanes.keys.asSequence()
                                .filter { it.first == cleanId }
                                .map { it.second }
                                .toSet()
                            // P2-03(R20): Atomically invalidate any stale Close Finished preview on successful launch.
                            current.copy(
                                terminalPanes = tp.copy(
                                    pendingLaunchPanesByMachine = tp.pendingLaunchPanesByMachine + (cleanId to pendingIds),
                                    finishedPreviewByMachine = tp.finishedPreviewByMachine - cleanId,
                                ).withMachineFeedback(cleanId, SpatialTerminalPanesModel.FEEDBACK_AGENT_STARTED),
                            )
                        } else {
                            // P1-04(R1) & P2-01(R9): Mark newer error sequence and sanitize formatted failure diagnostics!
                            errorSeqByMachine[cleanId] = (errorSeqByMachine[cleanId] ?: 0L) + 1L
                            val sanitizedErr = SpatialTerminalV2Model.sanitizeDiagnostic(
                                SpatialErrorFormatting.formatUserFacingError(err!!, current.selectedLanguageTag),
                                SpatialTerminalV2Model.MAX_GIT_MESSAGE_LENGTH,
                            )
                            current.copy(
                                terminalPanes = tp.withMachineError(cleanId, sanitizedErr),
                            )
                        }
                    }
                }
            } finally {
                if (!finishedCleanly) {
                    synchronized(hubStorageLock) {
                        if (isCurrentHubGen(hubGen) && capabilityEpoch == myAgentEpoch && mutationJobsByMachine[cleanId] === selfJob) {
                            mutationJobsByMachine.remove(cleanId)
                            state.update { current ->
                                current.copy(
                                    terminalPanes = current.terminalPanes.copy(
                                        busyMachines = current.terminalPanes.busyMachines - cleanId,
                                    ),
                                )
                            }
                        }
                    }
                }
            }
            if (succeeded) {
                if (startedSessionId.isNotEmpty()) {
                    // P2-06(R5): Evaluate capabilityEpoch atomically inside the navigation lock.
                    onOpenAgentTerminalIfValid(hubGen, SessionKey(cleanId, startedSessionId), expectedNavToken) {
                        isCurrentHubGen(hubGen) && capabilityEpoch == myAgentEpoch
                    }
                }
                val stillValid = synchronized(hubStorageLock) {
                    isCurrentHubGen(hubGen) && capabilityEpoch == myAgentEpoch
                }
                if (stillValid) {
                    refreshMachinePanes(cleanId, expectedHubGen = hubGen)
                }
            }
        }
        startTrackedMutationJob(hubGen, myAgentEpoch, cleanId, job)
    }

    fun updateTerminalFontZoom(key: SessionKey, fontZoom: Float, expectedHubGen: Long? = null) {
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            val clamped = SpatialTerminalV2Model.clampFontZoom(fontZoom)
            state.update { current ->
                val prev = current.terminalPanes.viewPrefsFor(key)
                current.copy(
                    terminalPanes = current.terminalPanes.copy(
                        viewPrefsByPane = current.terminalPanes.viewPrefsByPane + (key to prev.copy(fontZoom = clamped)),
                    ),
                )
            }
        }
    }

    fun toggleTerminalSearch(key: SessionKey, expectedHubGen: Long? = null) {
        var shouldClear = false
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            state.update { current ->
                val prev = current.terminalPanes.viewPrefsFor(key)
                val nextOpen = !prev.searchOpen
                shouldClear = !nextOpen
                val next = if (nextOpen) {
                    prev.copy(searchOpen = true)
                } else {
                    prev.copy(
                        searchOpen = false,
                        searchQuery = "",
                        activeMatchIndex = -1,
                        matches = emptyList(),
                        matchesByLine = emptyMap(),
                        matchedSnapshotLinesRef = null,
                    )
                }
                current.copy(
                    terminalPanes = current.terminalPanes.copy(
                        viewPrefsByPane = current.terminalPanes.viewPrefsByPane + (key to next),
                    ),
                )
            }
            if (shouldClear) {
                searchSeqByPane[key] = (searchSeqByPane[key] ?: 0L) + 1L
                searchJobsByPane.remove(key)?.cancel()
                searchPendingExplicitNavByPane.remove(key)
            }
        }
    }

    /** Computes scrollback search matches off the UI thread once and publishes them for toolbar + renderer (`P1-06(R2)`). */
    fun updateTerminalSearchQuery(key: SessionKey, rawQuery: String, expectedHubGen: Long? = null) {
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            searchPreferredIndexByPane[key] = 0
            if (rawQuery.isBlank()) {
                searchPendingExplicitNavByPane.remove(key)
            } else {
                searchPendingExplicitNavByPane.add(key)
            }
        }
        updateTerminalSearchQueryInternal(
            key,
            rawQuery,
            expectedHubGen = expectedHubGen,
            preferredMatchIndex = 0,
            isExplicitNavigation = true,
        )
    }

    private fun updateTerminalSearchQueryInternal(
        key: SessionKey,
        rawQuery: String,
        expectedHubGen: Long?,
        preferredMatchIndex: Int,
        isExplicitNavigation: Boolean,
    ) {
        val hubGen: Long
        val seq: Long
        val snapshotLinesRef: List<String>
        val lines: List<String>
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            hubGen = currentGenLocked()
            seq = (searchSeqByPane[key] ?: 0L) + 1L
            searchSeqByPane[key] = seq
            searchJobsByPane.remove(key)?.cancel()
            val snapshot = state.value.terminalSnapshots[key]
            snapshotLinesRef = snapshot?.lines.orEmpty()
            lines = snapshot?.styledLines?.takeIf { it.isNotEmpty() }?.map { it.text }
                ?: snapshotLinesRef
            state.update { current ->
                val prev = current.terminalPanes.viewPrefsFor(key)
                current.copy(
                    terminalPanes = current.terminalPanes.copy(
                        viewPrefsByPane = current.terminalPanes.viewPrefsByPane + (
                            key to prev.copy(
                                searchOpen = true,
                                searchQuery = rawQuery,
                                activeMatchIndex = -1,
                                matches = emptyList(),
                                matchesByLine = emptyMap(),
                                matchedSnapshotLinesRef = null,
                            )
                            ),
                    ),
                )
            }
            if (rawQuery.isBlank()) return
        }
        val job = defaultScope.launch(searchDispatcher) {
            val hits = SpatialTerminalV2Model.findScrollbackMatches(lines, rawQuery)
            val grouped = hits.groupBy { it.lineIndex }
            synchronized(hubStorageLock) {
                if (!isCurrentHubGen(hubGen) || searchSeqByPane[key] != seq) return@launch
                searchJobsByPane.remove(key)
                val nextIndex = if (hits.isEmpty()) {
                    -1
                } else {
                    (searchPreferredIndexByPane[key] ?: preferredMatchIndex).coerceIn(0, hits.lastIndex)
                }
                if (nextIndex >= 0) {
                    searchPreferredIndexByPane[key] = nextIndex
                }
                // P2-03(R18): Preserve explicit navigation intent across background replacements until a matching result publishes.
                val shouldBumpNav = nextIndex >= 0 && (isExplicitNavigation || key in searchPendingExplicitNavByPane)
                if (shouldBumpNav || (isExplicitNavigation && hits.isEmpty())) {
                    searchPendingExplicitNavByPane.remove(key)
                }
                state.update { current ->
                    val prev = current.terminalPanes.viewPrefsFor(key)
                    if (!prev.searchOpen || prev.searchQuery != rawQuery) return@update current
                    current.copy(
                        terminalPanes = current.terminalPanes.copy(
                            viewPrefsByPane = current.terminalPanes.viewPrefsByPane + (
                                key to prev.copy(
                                    activeMatchIndex = nextIndex,
                                    matches = hits,
                                    matchesByLine = grouped,
                                    matchedSnapshotLinesRef = snapshotLinesRef,
                                    searchNavigationSeq = if (shouldBumpNav) {
                                        prev.searchNavigationSeq + 1L
                                    } else {
                                        prev.searchNavigationSeq
                                    },
                                )
                                ),
                        ),
                    )
                }
            }
        }
        synchronized(hubStorageLock) {
            if (isCurrentHubGen(hubGen) && searchSeqByPane[key] == seq && job.isActive) {
                searchJobsByPane[key] = job
            }
        }
    }

    /** Invalidates stale search offsets and recomputes matches when a searched pane publishes a new snapshot (`P2-02(R3/R4)`). */
    fun onTerminalSnapshotPublished(key: SessionKey, snapshot: TerminalSnapshot) {
        val activeQuery: String
        val preservedIndex: Int
        synchronized(hubStorageLock) {
            val prev = state.value.terminalPanes.viewPrefsByPane[key] ?: return
            if (!prev.searchOpen || prev.searchQuery.isBlank()) return
            if (prev.matchedSnapshotLinesRef === snapshot.lines) return
            // P2-02(R4): Structurally unchanged polls preserve active match navigation without resetting to 0!
            if (prev.matchedSnapshotLinesRef != null && prev.matchedSnapshotLinesRef == snapshot.lines) return
            activeQuery = prev.searchQuery
            // P2-08(R5): Keep last non-transient preferred index so overlapping replacements don't capture -1.
            preservedIndex = if (prev.activeMatchIndex >= 0) {
                prev.activeMatchIndex.also { searchPreferredIndexByPane[key] = it }
            } else {
                searchPreferredIndexByPane[key] ?: 0
            }
        }
        updateTerminalSearchQueryInternal(
            key,
            activeQuery,
            expectedHubGen = null,
            preferredMatchIndex = preservedIndex,
            isExplicitNavigation = false,
        )
    }

    fun stepTerminalSearchMatch(key: SessionKey, delta: Int, expectedHubGen: Long? = null) {
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            state.update { current ->
                val prev = current.terminalPanes.viewPrefsFor(key)
                val nextIdx = SpatialTerminalV2Model.stepMatchIndex(prev.activeMatchIndex, prev.matches.size, delta)
                if (nextIdx >= 0) {
                    searchPreferredIndexByPane[key] = nextIdx
                }
                current.copy(
                    terminalPanes = current.terminalPanes.copy(
                        viewPrefsByPane = current.terminalPanes.viewPrefsByPane + (
                            key to prev.copy(
                                activeMatchIndex = nextIdx,
                                searchNavigationSeq = if (nextIdx >= 0) {
                                    prev.searchNavigationSeq + 1L
                                } else {
                                    prev.searchNavigationSeq
                                },
                            )
                            ),
                    ),
                )
            }
        }
    }

    private fun startTrackedMutationJob(hubGen: Long, expectedEpoch: Long, machineId: String, job: Job) {
        val shouldStart = synchronized(hubStorageLock) {
            if (!isCurrentHubGen(hubGen) || capabilityEpoch != expectedEpoch) {
                job.cancel()
                false
            } else {
                mutationJobsByMachine[machineId] = job
                true
            }
        }
        if (shouldStart) {
            job.start()
        }
    }

    private fun registerMutationJob(hubGen: Long, machineId: String, job: Job) {
        synchronized(hubStorageLock) {
            if (!isCurrentHubGen(hubGen)) {
                job.cancel()
            } else if (job.isActive) {
                mutationJobsByMachine[machineId] = job
            }
        }
    }
}
