package persona.spacepro.state

import persona.core.contracts.Machine
import persona.core.contracts.api.ComputerCode
import persona.core.contracts.api.ComputerOs
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.HubManager
import persona.core.contracts.api.MachineTrustFeature
import persona.core.contracts.api.MachinesAddFeature
import persona.core.contracts.api.ManagerRoster
import persona.core.contracts.api.hubCodedFailure
import persona.core.hub.HubError
import persona.core.hub.HubFailure
import java.util.Locale

enum class SpatialComputerPairingMode {
    Add,
    ConfirmOnly,
}

enum class SpatialComputerPairingStage {
    Form,
    Waiting,
    Expired,
    Joined,
    Connected,
    Gone,
    Unavailable,
    Offline,
}

enum class SpatialComputerPairOutcome {
    Confirmed,
    Rejected,
}

enum class SpatialRosterLoadState {
    Unloaded,
    Loading,
    Ready,
    LegacyUnsupported,
    Failed,
}

enum class SpatialComputerPairingErrorKind {
    NoManager,
    Installing,
    SelectedAssistantInstalling,
    SelectedAssistantOffline,
    AssistantOffline,
    OwnersUnknown,
    TlsRequired,
    MeshMember,
    TooManyPending,
    Forbidden,
    InvalidName,
    Offline,
    Unsupported,
    Failed,
}

data class SpatialInlinePairingError(
    val kind: SpatialComputerPairingErrorKind,
    val detail: String? = null,
) {
    /** Redacts raw hub error text from diagnostic dumps (`P2-07(R21)`). */
    override fun toString(): String = "SpatialInlinePairingError(kind=$kind, detail=<redacted>)"
}

/**
 * Request-owned failure notice for a blocking-list removal whose row may be transiently absent
 * or superseded by a newer blocking-list removal (`P1-03`), ensuring failures are never silently dropped.
 */
data class SpatialBlockingRemovalFailure(
    val opId: Long,
    val machineId: String,
    val machineName: String,
    val kind: SpatialComputerPairingErrorKind,
    val detail: String? = null,
) {
    /** Redacts computer name and hub error detail from diagnostic dumps (`P2-07(R21)`). */
    override fun toString(): String =
        "SpatialBlockingRemovalFailure(opId=$opId, machineId=<redacted>, machineName=<redacted>, kind=$kind, detail=<redacted>)"
}

sealed interface SpatialComputerNameValidation {
    data class Valid(val trimmed: String) : SpatialComputerNameValidation {
        override fun toString(): String = "SpatialComputerNameValidation.Valid(length=${trimmed.length})"
    }
    data object Empty : SpatialComputerNameValidation
    data object Invalid : SpatialComputerNameValidation
}

/**
 * Redacted wrapper around [ComputerCode] so one-time pairing links and commands never leak
 * into logs or state dumps via `toString()`.
 */
data class SpatialComputerPairingCode(
    val machine: String,
    val name: String,
    val pairUrl: String,
    val expiresAtMs: Long,
    val trust: String = "pending",
    val added: Boolean = false,
    val command: String? = null,
    val linuxInstall: String? = null,
    val manager: String? = null,
) {
    override fun toString(): String =
        "SpatialComputerPairingCode(machine=<redacted>, name=<redacted>, expiresAtMs=$expiresAtMs, " +
            "trust=$trust, added=$added, manager=<redacted>, pairUrl=<redacted>, command=<redacted>)"

    companion object {
        fun from(code: ComputerCode, localExpiresAtMs: Long): SpatialComputerPairingCode =
            SpatialComputerPairingCode(
                machine = code.machine,
                name = code.name,
                pairUrl = code.pairUrl,
                expiresAtMs = localExpiresAtMs,
                trust = code.trust,
                added = code.added,
                command = code.command,
                linuxInstall = code.linuxInstall,
                manager = code.manager,
            )
    }
}

/**
 * Precomputed immutable projection over a [ManagerRoster] (`P1-08(R18)`, `R4`) built once on arrival
 * so Add-form recompositions, name-draft keystrokes, and submission validation perform strict O(1)
 * lookups without repeatedly filtering/sorting `ManagerRoster.installed`.
 */
data class SpatialManagerRosterProjection(
    val roster: ManagerRoster,
    val validInstalled: List<HubManager>,
    val selectableInstalled: List<HubManager>,
    val byId: Map<String, HubManager>,
    val selectableById: Map<String, HubManager>,
    val validInstalledCount: Int,
    val hasMultipleSelectable: Boolean,
    val defaultManager: HubManager?,
    val defaultSelectable: HubManager?,
    val firstInstalling: HubManager?,
) {
    /** Summary-only diagnostic representation redacting manager names and host metadata (`P2-11(R23)`). */
    override fun toString(): String =
        "SpatialManagerRosterProjection(validInstalled=$validInstalledCount, selectable=${selectableInstalled.size}, " +
            "hasMultipleSelectable=$hasMultipleSelectable, hasDefault=${defaultManager != null}, hasInstalling=${firstInstalling != null})"

    companion object {
        fun of(roster: ManagerRoster): SpatialManagerRosterProjection {
            // P2-04(R19): Capture `defaultManagerId` ONCE and partition default-first in strict O(N) linear
            // time instead of invoking `roster.installed` (whose `sortedBy` re-scans `defaultManagerId`
            // on every element when `defaultId` is blank -> O(N^2)!).
            val defaultId = roster.defaultManagerId
            val n = roster.managers.size
            val defaultValid = ArrayList<HubManager>(1)
            val otherValid = ArrayList<HubManager>(n)
            val defaultSelectable = ArrayList<HubManager>(1)
            val otherSelectable = ArrayList<HubManager>(n)
            val byId = HashMap<String, HubManager>(n)
            val selectableById = HashMap<String, HubManager>(n)
            var firstInstalling: HubManager? = null
            for (m in roster.managers) {
                val validId = m.id.isNotBlank()
                if (validId) {
                    byId.putIfAbsent(m.id, m)
                }
                if (m.isInstalling) {
                    if (firstInstalling == null) {
                        firstInstalling = m
                    }
                    continue
                }
                if (validId) {
                    val isDefault = m.id == defaultId
                    if (isDefault) {
                        defaultValid.add(m)
                    } else {
                        otherValid.add(m)
                    }
                    if (!m.hidden) {
                        if (isDefault) {
                            defaultSelectable.add(m)
                        } else {
                            otherSelectable.add(m)
                        }
                        selectableById.putIfAbsent(m.id, m)
                    }
                }
            }
            val valid = if (defaultValid.isEmpty()) {
                otherValid
            } else {
                ArrayList<HubManager>(defaultValid.size + otherValid.size).apply {
                    addAll(defaultValid)
                    addAll(otherValid)
                }
            }
            val selectable = if (defaultSelectable.isEmpty()) {
                otherSelectable
            } else {
                ArrayList<HubManager>(defaultSelectable.size + otherSelectable.size).apply {
                    addAll(defaultSelectable)
                    addAll(otherSelectable)
                }
            }
            return SpatialManagerRosterProjection(
                roster = roster,
                validInstalled = java.util.Collections.unmodifiableList(valid),
                selectableInstalled = java.util.Collections.unmodifiableList(selectable),
                byId = if (byId.isEmpty()) emptyMap() else java.util.Collections.unmodifiableMap(byId),
                selectableById = if (selectableById.isEmpty()) emptyMap() else java.util.Collections.unmodifiableMap(selectableById),
                validInstalledCount = valid.size,
                hasMultipleSelectable = selectable.size > 1,
                defaultManager = byId[defaultId],
                defaultSelectable = selectableById[defaultId],
                firstInstalling = firstInstalling,
            )
        }
    }
}

/**
 * Value-transparent immutable holder preserving a worker-built [SpatialManagerRosterProjection]
 * across high-frequency `SpatialComputerPairingState.copy(...)` updates such as `nameDraft` keystrokes
 * and 1s countdown ticks (`P1-08(R18)`, `R4`).
 */
class SpatialManagerRosterHolder internal constructor(
    internal val projection: SpatialManagerRosterProjection?,
) {
    internal fun matchOrNull(roster: ManagerRoster?): SpatialManagerRosterProjection? {
        if (roster == null) return null
        val p = projection ?: return null
        return if (p.roster === roster) p else null
    }

    override fun equals(other: Any?): Boolean = other is SpatialManagerRosterHolder
    override fun hashCode(): Int = 0
    override fun toString(): String = "SpatialManagerRosterHolder"

    companion object {
        val Empty = SpatialManagerRosterHolder(null)

        fun of(roster: ManagerRoster?): SpatialManagerRosterHolder =
            if (roster == null) Empty else SpatialManagerRosterHolder(SpatialManagerRosterProjection.of(roster))
    }
}

data class SpatialComputerPairingState(
    val hubGeneration: Long = 0L,
    val panelOpen: Boolean = false,
    val mode: SpatialComputerPairingMode = SpatialComputerPairingMode.Add,
    val os: ComputerOs = ComputerOs.Mac,
    val nameDraft: String = "",
    val code: SpatialComputerPairingCode? = null,
    val confirmingMachineId: String? = null,
    val busy: Boolean = false,
    val answering: SpatialComputerPairOutcome? = null,
    val outcome: SpatialComputerPairOutcome? = null,
    val errorKind: SpatialComputerPairingErrorKind? = null,
    val errorDetail: String? = null,
    val tooManyPending: Boolean = false,
    val removingBlockingId: String? = null,
    val nowMs: Long = 0L,
    val polledMachines: List<Machine>? = null,
    val seenInList: Boolean = false,
    val joinedOnline: Boolean = false,
    /** Manager roster authority load state for multi-assistant target selection (`P1-01`). */
    val rosterLoadState: SpatialRosterLoadState = SpatialRosterLoadState.Unloaded,
    val rosterErrorKind: SpatialComputerPairingErrorKind? = null,
    val rosterErrorDetail: String? = null,
    /** Manager roster snapshot captured for multi-assistant target selection & placement notices. */
    val managerRoster: ManagerRoster? = null,
    /** Explicit assistant manager selected for the Add form (defaults to roster default). */
    val selectedManagerId: String? = null,
    /** Exact `add.manager` ID sent to the hub when issuing [code]; null if none was sent. */
    val askedManagerId: String? = null,
    /** Roster snapshot frozen at the moment [code] was issued. */
    val askedRoster: ManagerRoster? = null,
    val sessionToken: Long = 0L,
    /** Machine currently undergoing an in-flight relink request (`again()`), serialized with decisions. */
    val relinkingMachineId: String? = null,
    /** Unified per-machine decision busy map shared across panel, inline card, and blocking list. */
    val activeDecisionByMachine: Map<String, SpatialComputerPairOutcome> = emptyMap(),
    val inlineCardErrorByMachine: Map<String, SpatialInlinePairingError> = emptyMap(),
    /** Request-owned visible failure notices for superseded or omitted blocking-list removals (`P1-03`). */
    val blockingRemovalFailures: List<SpatialBlockingRemovalFailure> = emptyList(),
    /** Worker-built immutable manager projection preserved across keystroke/tick copies (`P1-08(R18)`). */
    val managerRosterHolder: SpatialManagerRosterHolder = SpatialManagerRosterHolder.Empty,
    /** Worker-built immutable asked-roster projection preserved across copies (`P1-08(R18)`). */
    val askedRosterHolder: SpatialManagerRosterHolder = SpatialManagerRosterHolder.Empty,
    /** Authoritative incarnation tokens per pending machine ID binding UI consent to exact targets (`P1-01(R21)`). */
    val pendingIncarnationById: Map<String, Long> = emptyMap(),
    /** Incarnation token bound to the currently open panel target once observed (`P1-01(R21)`). */
    val panelTargetIncarnation: Long? = null,
    /** True when the open panel's target disappeared and was replaced or diverged, invalidating prior consent (`P1-01(R21)`). */
    val panelContinuityLost: Boolean = false,
    /** Expected manager owner while awaiting a same-name Add manager-transition roster (`P2-01(R24)`). */
    val panelPendingExpectedManager: String? = null,
    /** Pre-move manager owner whose stale row must remain excluded during transition deferral (`P2-01(R24)`). */
    val panelPendingPreMoveManager: String? = null,
    /** Per-machine unresolved manager transitions retained independently of panel closure/replacement (`P1-01(R27)`). */
    val unresolvedTransitionExpectedById: Map<String, String> = emptyMap(),
    /** Canonical names reserved by unresolved manager transitions independently of roster membership (`P1-01(R29)`, `P2-03(R29)`). */
    val unresolvedTransitionCanonicalNames: Set<String> = emptySet(),
    /** Canonical names reserved by in-flight Add requests detached or running on the wire (`P2-04(R30)`). */
    val activeAddReservedCanonicalNames: Set<String> = emptySet(),
    /** Canonical names reserved by external machine mutations (e.g. live rename/remove) (`P2-04(R32)`). */
    val externalReservedCanonicalNames: Set<String> = emptySet(),
) {
    /** Summary-only diagnostic representation redacting drafts, errors, identifiers, and codes (`P2-07(R21)`, `P2-12(R24)`). */
    override fun toString(): String =
        "SpatialComputerPairingState(hubGeneration=$hubGeneration, panelOpen=$panelOpen, mode=$mode, " +
            "hasConfirmingMachine=${confirmingMachineId != null}, busy=$busy, answering=$answering, outcome=$outcome, " +
            "errorKind=$errorKind, errorDetail=<redacted>, nameDraft=<redacted>, rosterLoadState=$rosterLoadState, " +
            "tooManyPending=$tooManyPending, sessionToken=$sessionToken, panelContinuityLost=$panelContinuityLost, " +
            "code=${code != null}, activeDecisions=${activeDecisionByMachine.size}, " +
            "inlineErrors=${inlineCardErrorByMachine.size}, blockingFailures=${blockingRemovalFailures.size})"
    /** Lazy O(1) index over [polledMachines] so repeated recompositions/ticks never linearly rescan (`P1-04(R17)`). */
    internal val polledMachineById: Map<String, Machine>? by lazy(LazyThreadSafetyMode.PUBLICATION) {
        polledMachines?.let(SpatialComputerPairingModel::indexMachinesFirstById)
    }

    @Volatile
    private var localManagerProjection: SpatialManagerRosterProjection? = null

    @Volatile
    private var localAskedProjection: SpatialManagerRosterProjection? = null

    /** O(1) precomputed manager roster projection preserved across `copy(...)` keystrokes (`P1-08(R18)`). */
    internal val managerRosterProjection: SpatialManagerRosterProjection?
        get() {
            val r = managerRoster ?: return null
            managerRosterHolder.matchOrNull(r)?.let { return it }
            localManagerProjection?.takeIf { it.roster === r }?.let { return it }
            return SpatialManagerRosterProjection.of(r).also { localManagerProjection = it }
        }

    /** O(1) precomputed asked-roster projection preserved across `copy(...)` updates (`P1-08(R18)`). */
    internal val askedRosterProjection: SpatialManagerRosterProjection?
        get() {
            val r = askedRoster ?: return null
            askedRosterHolder.matchOrNull(r)?.let { return it }
            localAskedProjection?.takeIf { it.roster === r }?.let { return it }
            return SpatialManagerRosterProjection.of(r).also { localAskedProjection = it }
        }

    val machineId: String? get() = code?.machine ?: confirmingMachineId

    val secondsLeft: Int
        get() = code?.let { c ->
            if (c.expiresAtMs <= 0L) 0 else maxOf(0L, (c.expiresAtMs - nowMs + 999L) / 1000L).toInt()
        } ?: 0

    fun shownName(machine: Machine?): String =
        if (panelContinuityLost) {
            confirmingMachineId ?: code?.machine ?: ""
        } else {
            code?.name?.takeIf(String::isNotBlank)
                ?: machine?.displayName?.takeIf(String::isNotBlank)
                ?: confirmingMachineId
                ?: nameDraft.trim()
        }
}

/**
 * Pure domain state machine and validation helpers for Wave 46 Native Computer Pairing
 * (`POST /api/v1/auth/pair-codes`, `GET /api/v1/machines`, `POST /api/v1/machines/{id}/confirm|reject`).
 */
object SpatialComputerPairingModel {
    const val COMPUTER_NAME_MAX_CODE_POINTS = 40
    const val COMPUTER_CODE_LIFE_MS = 10 * 60_000L
    const val MAX_PENDING_COMPUTERS = 3
    const val POLL_INTERVAL_TICKS = 3
    const val ADD_COMPUTER_PANEL_LIST_KEY = "spacepro_add_computer_panel"
    const val PERSONA_LINK_INSTALL_DOC =
        "https://github.com/nwverse/persona/blob/main/docs/operations/persona-link-install.md"
    const val LINK_LINUX_DOC =
        "https://github.com/nwverse/persona/blob/main/docs/operations/link.md#linux-headless"

    fun canAddComputer(workspaceMode: WorkspaceMode, hubFeatures: Set<String>): Boolean = when (workspaceMode) {
        WorkspaceMode.Demo -> true
        is WorkspaceMode.Live -> MachinesAddFeature in hubFeatures
        WorkspaceMode.Unpaired -> false
    }

    fun canDecideMachineTrust(workspaceMode: WorkspaceMode, hubFeatures: Set<String>): Boolean = when (workspaceMode) {
        WorkspaceMode.Demo -> true
        is WorkspaceMode.Live -> MachineTrustFeature in hubFeatures
        WorkspaceMode.Unpaired -> false
    }

    fun isRosterResolvedForAdd(rosterLoadState: SpatialRosterLoadState): Boolean =
        rosterLoadState == SpatialRosterLoadState.Ready ||
            rosterLoadState == SpatialRosterLoadState.LegacyUnsupported

    fun isLiveOnline(workspaceMode: WorkspaceMode): Boolean =
        workspaceMode is WorkspaceMode.Live && workspaceMode.connectionState == ConnectionState.Online

    fun isActionAvailable(workspaceMode: WorkspaceMode): Boolean =
        workspaceMode == WorkspaceMode.Demo || isLiveOnline(workspaceMode)

    fun validateName(raw: String): SpatialComputerNameValidation {
        if (raw.any { isDisallowedLineBreak(it) || it.isISOControl() }) {
            return SpatialComputerNameValidation.Invalid
        }
        val trimmed = raw.trim()
        if (trimmed.isEmpty()) return SpatialComputerNameValidation.Empty
        if (trimmed.codePointCount(0, trimmed.length) > COMPUTER_NAME_MAX_CODE_POINTS) {
            return SpatialComputerNameValidation.Invalid
        }
        return SpatialComputerNameValidation.Valid(trimmed)
    }

    fun clampNameInput(raw: String): String {
        val cleaned = buildString(raw.length) {
            for (ch in raw) {
                if (!isDisallowedLineBreak(ch) && !ch.isISOControl()) append(ch)
            }
        }
        if (cleaned.codePointCount(0, cleaned.length) <= COMPUTER_NAME_MAX_CODE_POINTS) return cleaned
        val endOffset = cleaned.offsetByCodePoints(0, COMPUTER_NAME_MAX_CODE_POINTS)
        return cleaned.substring(0, endOffset)
    }

    fun codePointLength(raw: String): Int =
        raw.trim().let { if (it.isEmpty()) 0 else it.codePointCount(0, it.length) }

    private fun isDisallowedLineBreak(ch: Char): Boolean =
        ch == '\n' || ch == '\r' || ch == '\u0085' || ch == '\u2028' || ch == '\u2029' ||
            Character.getType(ch).let {
                it == Character.LINE_SEPARATOR.toInt() || it == Character.PARAGRAPH_SEPARATOR.toInt()
            }

    /**
     * Bounds hub-provided expiry against local clock skew, matching canonical `AddComputerModel.localExpiry`.
     */
    fun localExpiry(expiresAtMs: Long, nowMs: Long): Long =
        if (expiresAtMs <= nowMs || expiresAtMs - nowMs > COMPUTER_CODE_LIFE_MS) {
            nowMs + COMPUTER_CODE_LIFE_MS
        } else {
            expiresAtMs
        }

    fun resolveMachine(state: SpatialComputerPairingState, listed: List<Machine>): Machine? {
        val id = state.machineId ?: return null
        // P1-R3-04: When an accepted poll snapshot is present, it is strictly newer than `listed`
        // (older polls are rejected by `machinesRosterAuthoritySeq` and newer global rosters clear
        // `polledMachines`), so negative observations (offline, confirmed, or absent) take precedence!
        val polled = state.polledMachines
        val row = if (polled != null) {
            polled.firstOrNull { it.id == id }
        } else {
            listed.firstOrNull { it.id == id }
        } ?: return null
        val expectedMoveMgr = state.unresolvedTransitionExpectedById[id]
            ?: state.panelPendingExpectedManager
            ?: return row
        val rowMgr = SpatialMachineManagementModel.normalizeManagerOwner(row.manager)
        return if (rowMgr == expectedMoveMgr) row else null
    }

    /**
     * O(1) indexed variant of [resolveMachine] (`P1-05(R15)`, `R4`) reusing [SpatialUiState.machineById]
     * while preserving exact precedence of authoritative [SpatialComputerPairingState.polledMachines].
     */
    fun resolveMachineIndexed(
        state: SpatialComputerPairingState,
        machinesById: Map<String, Machine>,
    ): Machine? {
        val id = state.machineId ?: return null
        val polledById = state.polledMachineById
        val row = if (polledById != null) {
            polledById[id]
        } else {
            machinesById[id]
        } ?: return null
        val expectedMoveMgr = state.unresolvedTransitionExpectedById[id]
            ?: state.panelPendingExpectedManager
            ?: return row
        val rowMgr = SpatialMachineManagementModel.normalizeManagerOwner(row.manager)
        if (rowMgr == expectedMoveMgr) return row
        // P2-01(R24): Exclude stale pre-move owner rows from panel observation, ticking, stage, and decisions.
        return null
    }

    fun stage(state: SpatialComputerPairingState, listed: List<Machine>): SpatialComputerPairingStage =
        stageForResolvedMachine(state, resolveMachine(state, listed))

    /** Computes the pairing stage directly from an already-resolved [machine] without re-scanning the roster (`P1-05(R15)`). */
    fun stageForResolvedMachine(state: SpatialComputerPairingState, machine: Machine?): SpatialComputerPairingStage {
        // P1-01(R21) & P2-03(R22): If the panel target's incarnation continuity was lost (disappeared and
        // replaced under the same derived ID or identity diverged), continuity loss takes strict precedence
        // so prior or foreign-incarnation outcomes can NEVER override Unavailable!
        if (state.panelContinuityLost) return SpatialComputerPairingStage.Unavailable
        if (state.outcome == SpatialComputerPairOutcome.Confirmed) return SpatialComputerPairingStage.Connected
        if (state.outcome == SpatialComputerPairOutcome.Rejected) return SpatialComputerPairingStage.Gone
        if (state.code == null) {
            if (state.confirmingMachineId == null) {
                return if (state.mode == SpatialComputerPairingMode.ConfirmOnly) {
                    SpatialComputerPairingStage.Gone
                } else {
                    SpatialComputerPairingStage.Form
                }
            }
            return when {
                machine == null -> SpatialComputerPairingStage.Unavailable
                !machine.pending -> SpatialComputerPairingStage.Connected
                machine.online -> SpatialComputerPairingStage.Joined
                else -> SpatialComputerPairingStage.Offline
            }
        }
        if (machine == null && state.seenInList) return SpatialComputerPairingStage.Unavailable
        // P2-R4-02: Once present and confirmed (!pending), pairing is complete even if the computer is offline.
        if (machine != null && !machine.pending) return SpatialComputerPairingStage.Connected
        // Joined or encountered a hub error other than never_connected: never offer a new link that revokes a live pairing.
        if (machine != null && !machine.online &&
            (state.joinedOnline || (machine.errorCode != null && machine.errorCode != "never_connected"))
        ) {
            return SpatialComputerPairingStage.Offline
        }
        if (machine == null || !machine.online) {
            return if (state.secondsLeft > 0) SpatialComputerPairingStage.Waiting else SpatialComputerPairingStage.Expired
        }
        return SpatialComputerPairingStage.Joined
    }

    /**
     * Canonical relink eligibility (`docs/protocol/protocol.md:659-662`, `docs/assistant/onboarding.md:534`,
     * `P1-R4-02`, `P1-02`): reissuing a code revokes existing Persona Link credentials, and an unlisted
     * computer (e.g. under an offline manager) may have already redeemed its code. Relinking is therefore
     * ONLY permitted when the computer is present in the roster, pending, offline, has never joined online,
     * AND explicitly reports `errorCode == "never_connected"`.
     */
    fun canRelinkTarget(
        workspaceMode: WorkspaceMode,
        hubFeatures: Set<String>,
        state: SpatialComputerPairingState,
        machine: Machine?,
        stage: SpatialComputerPairingStage,
        allowTemporaryDegradation: Boolean = false,
    ): Boolean {
        val addAllowed = if (allowTemporaryDegradation) {
            when (workspaceMode) {
                WorkspaceMode.Demo -> true
                is WorkspaceMode.Live ->
                    workspaceMode.connectionState != ConnectionState.Revoked &&
                        workspaceMode.connectionState != ConnectionState.AppTooOld &&
                        workspaceMode.connectionState != ConnectionState.HubTooOld &&
                        MachinesAddFeature in hubFeatures
                else -> false
            }
        } else {
            canAddComputer(workspaceMode, hubFeatures)
        }
        if (!addAllowed) return false
        if (state.outcome != null || state.joinedOnline) return false
        if (machine == null) return false
        if (!machine.pending || machine.online) return false
        if (machine.errorCode != "never_connected") return false
        return stage == SpatialComputerPairingStage.Expired || stage == SpatialComputerPairingStage.Offline
    }

    fun canRelinkOffline(
        workspaceMode: WorkspaceMode,
        hubFeatures: Set<String>,
        machine: Machine?,
    ): Boolean = canAddComputer(workspaceMode, hubFeatures) &&
        machine != null &&
        machine.pending &&
        !machine.online &&
        machine.errorCode == "never_connected"

    /** First-occurrence index matching `SpatialUiState.deduplicatedMachines` (`P1-R4-05`). */
    fun indexMachinesFirstById(machines: List<Machine>): Map<String, Machine> {
        if (machines.isEmpty()) return emptyMap()
        val out = LinkedHashMap<String, Machine>(machines.size)
        for (m in machines) {
            if (m.id !in out) out[m.id] = m
        }
        return out
    }

    /**
     * Canonical "never connected" display predicate for pending computers (`docs/assistant/onboarding.md:333`,
     * `P2-02(R18)`): recognizes both explicit `errorCode == "never_connected"` AND the documented fallback
     * of an offline pending computer with no `last_seen` timestamp so newly created computers are never
     * misdescribed as offline!
     */
    fun isPendingNeverConnected(machine: Machine): Boolean =
        machine.pending && !machine.online && (machine.errorCode == "never_connected" || machine.lastSeen.isNullOrBlank())

    fun pendingMachines(machines: List<Machine>): List<Machine> =
        machines.filter { it.pending }

    /**
     * Panel-level error visibility predicate (`P1-02`): suppresses ONLY the duplicate
     * [SpatialComputerPairingErrorKind.TooManyPending] summary line while the blocking pending list
     * already explains the cap, so recoverable removal/authorization/timeout failures remain visible!
     */
    fun shouldShowPanelError(
        state: SpatialComputerPairingState,
        pendingMachines: List<Machine>,
    ): Boolean {
        val kind = state.errorKind ?: return false
        val suppressDuplicateCapError =
            kind == SpatialComputerPairingErrorKind.TooManyPending &&
                state.tooManyPending &&
                pendingMachines.isNotEmpty()
        return !suppressDuplicateCapError
    }

    /**
     * Pending computer IDs derived from the canonical first-occurrence machine projection (`P2-03`),
     * ensuring shadowed duplicate machine entries are never miscounted as active pending slots!
     */
    fun pendingMachineIds(machines: List<Machine>): Set<String> =
        indexMachinesFirstById(machines).values
            .asSequence()
            .filter { it.pending }
            .mapTo(HashSet()) { it.id }

    /**
     * Canonical case-folded computer-name key matching Kotlin/JVM `String.equals(ignoreCase = true)`
     * (`Character.toLowerCase(Character.toUpperCase(ch))`, `P1-04(R17)`), enabling O(1) hash lookup
     * of same-name pending computers inside [SpatialUiProjectionMemo.MachineIndex].
     */
    fun canonicalNameKey(raw: String?): String {
        val trimmed = raw?.trim().orEmpty()
        if (trimmed.isEmpty()) return ""
        return buildString(trimmed.length) {
            for (ch in trimmed) {
                append(Character.toLowerCase(Character.toUpperCase(ch)))
            }
        }
    }

    /**
     * Single canonical case-insensitive computer-name equivalence shared across visible candidates,
     * Add reservations, pairing ops, and Wave 45 DELETE reservations (`P2-01`):
     * uses Kotlin `equals(ignoreCase = true)` consistently so Unicode pairs like `Σ` and `ς` match
     * identically whether the computer is listed or temporarily omitted!
     */
    fun namesEquivalent(a: String?, b: String?): Boolean {
        val left = a?.trim().orEmpty()
        val right = b?.trim().orEmpty()
        return left.isNotEmpty() && right.isNotEmpty() && left.equals(right, ignoreCase = true)
    }

    fun pendingToConfirm(machines: List<Machine>, preferredId: String?): Machine? {
        val waiting = pendingMachines(machines)
        val explicitId = preferredId?.trim()?.takeIf(String::isNotEmpty)
        if (explicitId != null) {
            return waiting.firstOrNull { it.id == explicitId }
        }
        return waiting.firstOrNull { it.online }
            ?: waiting.firstOrNull()
    }

    /**
     * P2-05, P2-08 & P1-04 (`docs/assistant/managers.md:957,962`):
     * - [validInstalledManagers] accounts for ALL nonblank installed assistants (including hidden ones)
     *   for hub-level installed-manager accounting (`isMulti`, placement attribution, all-assistant caps).
     * - [selectableInstalledManagers] excludes `HubManager.hidden` assistants so hidden assistants
     *   are NEVER presented in the picker or retained as a selectable `add.manager` target!
     */
    fun validInstalledManagers(roster: ManagerRoster): List<HubManager> =
        SpatialManagerRosterProjection.of(roster).validInstalled

    /** Selectable installed assistants exposed in the Add-computer picker (`!hidden`, non-blank ID). */
    fun selectableInstalledManagers(roster: ManagerRoster): List<HubManager> =
        SpatialManagerRosterProjection.of(roster).selectableInstalled

    /** True iff [roster] exposes at least two visible selectable installed assistants (`P2-08`, `P1-04`). */
    fun hasMultipleSelectableManagers(roster: ManagerRoster?): Boolean =
        roster != null && selectableInstalledManagers(roster).size > 1

    /**
     * Resolves the currently selected selectable installed assistant manager from [roster] (matching
     * canonical `AddComputerModel` and `ManagerRoster.switcherRows`). Never returns an installing,
     * hidden, or blank-ID assistant.
     */
    fun selectedManager(
        roster: ManagerRoster?,
        selectedManagerId: String?,
        observedDefaultManagerId: String?,
    ): HubManager? {
        val r = roster ?: return null
        val selectable = selectableInstalledManagers(r)
        if (selectable.isEmpty()) return null
        val picked = selectedManagerId?.trim()?.takeIf(String::isNotEmpty)
            ?: observedDefaultManagerId?.trim()?.takeIf(String::isNotEmpty)
            ?: r.defaultManagerId.takeIf(String::isNotBlank)
        return picked?.let { id -> selectable.firstOrNull { it.id == id } }
            ?: selectable.firstOrNull { it.id == r.defaultManagerId }
            ?: selectable.firstOrNull()
    }

    /**
     * Installing-assistant guard matching `server/internal/hub/machines_add.go:193-205` (`P2-R5-05`):
     * returns the blocking installing assistant whenever the explicitly selected assistant is still
     * installing OR when no installed assistant is available yet on the hub.
     */
    fun installingAssistantForAdding(
        roster: ManagerRoster?,
        selectedManagerId: String?,
        observedDefaultManagerId: String?,
    ): HubManager? {
        val r = roster ?: return null
        val explicit = selectedManagerId?.trim()?.takeIf(String::isNotEmpty)
        if (explicit != null) {
            val chosen = r.manager(explicit)
            if (chosen != null && chosen.isInstalling) return chosen
        }
        if (validInstalledManagers(r).isEmpty()) {
            val observed = observedDefaultManagerId?.trim()?.takeIf(String::isNotEmpty)?.let { r.manager(it) }
            return observed?.takeIf { it.isInstalling }
                ?: r.manager(r.defaultManagerId)?.takeIf { it.isInstalling }
                ?: r.managers.firstOrNull { it.isInstalling }
        }
        return null
    }

    /**
     * Multi-assistant offline guard matching canonical `AddComputerModel.kt:98-100` & `docs/assistant/managers.md:957,962` (`P1-01(R15)`):
     * uses ALL valid installed managers (including hidden ones!) to determine whether the hub is
     * multi-assistant so a hidden built-in assistant + offline visible default STILL blocks offline Add!
     */
    fun offlineAssistantForAdding(
        roster: ManagerRoster?,
        selectedManagerId: String?,
        observedDefaultManagerId: String?,
    ): HubManager? {
        val r = roster?.takeIf { validInstalledManagers(it).size > 1 } ?: return null
        if (installingAssistantForAdding(r, selectedManagerId, observedDefaultManagerId) != null) return null
        val mgr = selectedManager(r, selectedManagerId, observedDefaultManagerId) ?: return null
        return mgr.takeIf { !it.online }
    }

    /**
     * Resolves the `add.manager` wire ID matching canonical `AddComputerModel.kt:217-220`:
     * when a roster is known, always send the chosen manager's actual roster ID (including `"assistant"`!).
     * Before a roster is read, only send an explicit non-built-in manager ID (or `null` when unknown).
     */
    fun resolveAddManagerId(
        roster: ManagerRoster?,
        selectedManagerId: String?,
        observedDefaultManagerId: String?,
    ): String? {
        if (roster != null) {
            return selectedManager(roster, selectedManagerId, observedDefaultManagerId)?.id
        }
        val explicit = selectedManagerId?.trim()?.takeIf(String::isNotEmpty)
        if (explicit != null) return explicit
        return observedDefaultManagerId?.trim()
            ?.takeIf { it.isNotEmpty() && it != ManagerRoster.ASSISTANT_MANAGER }
    }

    /** O(1) indexed assistant selection using precomputed [SpatialManagerRosterProjection] (`P1-08(R18)`). */
    fun selectedManagerIndexed(
        projection: SpatialManagerRosterProjection?,
        selectedManagerId: String?,
        observedDefaultManagerId: String?,
    ): HubManager? {
        val p = projection ?: return null
        if (p.selectableInstalled.isEmpty()) return null
        val explicit = selectedManagerId?.trim()?.takeIf(String::isNotEmpty)
        if (explicit != null) {
            p.selectableById[explicit]?.let { return it }
        }
        val observed = observedDefaultManagerId?.trim()?.takeIf(String::isNotEmpty)
        if (observed != null) {
            p.selectableById[observed]?.let { return it }
        }
        return p.defaultSelectable ?: p.selectableInstalled.firstOrNull()
    }

    /** O(1) indexed installing-assistant guard using [SpatialManagerRosterProjection] (`P1-08(R18)`). */
    fun installingAssistantForAddingIndexed(
        projection: SpatialManagerRosterProjection?,
        selectedManagerId: String?,
        observedDefaultManagerId: String?,
    ): HubManager? {
        val p = projection ?: return null
        val explicit = selectedManagerId?.trim()?.takeIf(String::isNotEmpty)
        if (explicit != null) {
            p.byId[explicit]?.takeIf { it.isInstalling }?.let { return it }
        }
        if (p.selectableInstalled.isEmpty()) {
            val observed = observedDefaultManagerId?.trim()?.takeIf(String::isNotEmpty)
            return observed?.let { p.byId[it]?.takeIf { m -> m.isInstalling } }
                ?: p.defaultManager?.takeIf { it.isInstalling }
                ?: p.firstInstalling
        }
        return null
    }

    /** O(1) indexed multi-assistant offline guard using [SpatialManagerRosterProjection] (`P1-08(R18)`). */
    fun offlineAssistantForAddingIndexed(
        projection: SpatialManagerRosterProjection?,
        selectedManagerId: String?,
        observedDefaultManagerId: String?,
    ): HubManager? {
        val p = projection?.takeIf { it.validInstalledCount > 1 } ?: return null
        if (installingAssistantForAddingIndexed(p, selectedManagerId, observedDefaultManagerId) != null) return null
        val mgr = selectedManagerIndexed(p, selectedManagerId, observedDefaultManagerId) ?: return null
        return mgr.takeIf { !it.online }
    }

    /** O(1) indexed `add.manager` wire-ID resolution using [SpatialManagerRosterProjection] (`P1-08(R18)`). */
    fun resolveAddManagerIdIndexed(
        projection: SpatialManagerRosterProjection?,
        selectedManagerId: String?,
        observedDefaultManagerId: String?,
    ): String? {
        if (projection != null) {
            return selectedManagerIndexed(projection, selectedManagerId, observedDefaultManagerId)?.id
        }
        val explicit = selectedManagerId?.trim()?.takeIf(String::isNotEmpty)
        if (explicit != null) return explicit
        return observedDefaultManagerId?.trim()
            ?.takeIf { it.isNotEmpty() && it != ManagerRoster.ASSISTANT_MANAGER }
    }

    fun managerDisplayName(manager: HubManager): String =
        manager.name.trim().ifEmpty { manager.id }

    /**
     * Matches canonical `AddComputerModel.placedUnder()` (`AddComputerModel.kt:85-96`):
     * returns the display name of the assistant the hub actually placed the computer under when it differs
     * from [SpatialComputerPairingState.askedManagerId] on a multi-assistant hub; null otherwise.
     */
    fun placedUnderManager(
        state: SpatialComputerPairingState,
        listed: List<Machine>,
        currentRoster: ManagerRoster? = null,
    ): String? {
        val code = state.code ?: return null
        val asked = state.askedManagerId?.trim()?.takeIf(String::isNotEmpty) ?: return null
        val roster = (currentRoster ?: state.askedRoster ?: state.managerRoster)?.takeIf { it.isMulti } ?: return null
        val owner = code.manager?.trim()?.takeIf(String::isNotEmpty)
            ?: if (code.added) {
                ManagerRoster.ASSISTANT_MANAGER
            } else {
                val listedRow = listed.firstOrNull { it.id == code.machine }
                val expectedMoveMgr = state.panelPendingExpectedManager
                val effectiveRow = if (expectedMoveMgr != null &&
                    listedRow != null &&
                    SpatialMachineManagementModel.normalizeManagerOwner(listedRow.manager) != expectedMoveMgr
                ) {
                    null
                } else {
                    listedRow
                }
                effectiveRow?.manager?.trim()?.takeIf(String::isNotEmpty)
                    ?: ManagerRoster.ASSISTANT_MANAGER
            }
        if (owner == asked) return null
        return roster.manager(owner)?.let(::managerDisplayName) ?: owner
    }

    /** O(1) indexed variant of [placedUnderManager] reusing [SpatialUiState.machineById] and precomputed roster projection (`P1-03(R16)`, `P1-08(R18)`). */
    fun placedUnderManagerIndexed(
        state: SpatialComputerPairingState,
        machinesById: Map<String, Machine>,
        currentRoster: ManagerRoster? = null,
    ): String? {
        val code = state.code ?: return null
        val asked = state.askedManagerId?.trim()?.takeIf(String::isNotEmpty) ?: return null
        val projection = when {
            currentRoster != null && currentRoster === state.managerRoster -> state.managerRosterProjection
            currentRoster != null && currentRoster === state.askedRoster -> state.askedRosterProjection
            currentRoster != null -> SpatialManagerRosterProjection.of(currentRoster)
            else -> state.askedRosterProjection ?: state.managerRosterProjection
        } ?: return null
        if (projection.validInstalledCount <= 1) return null
        val owner = code.manager?.trim()?.takeIf(String::isNotEmpty)
            ?: if (code.added) {
                ManagerRoster.ASSISTANT_MANAGER
            } else {
                val listedRow = machinesById[code.machine]
                val expectedMoveMgr = state.panelPendingExpectedManager
                val effectiveRow = if (expectedMoveMgr != null &&
                    listedRow != null &&
                    SpatialMachineManagementModel.normalizeManagerOwner(listedRow.manager) != expectedMoveMgr
                ) {
                    null
                } else {
                    listedRow
                }
                effectiveRow?.manager?.trim()?.takeIf(String::isNotEmpty)
                    ?: ManagerRoster.ASSISTANT_MANAGER
            }
        if (owner == asked) return null
        return projection.byId[owner]?.let(::managerDisplayName) ?: owner
    }

    fun pairCommand(code: SpatialComputerPairingCode): String =
        code.command?.takeIf(String::isNotBlank) ?: "persona-link pair ${shellQuoted(code.pairUrl)}"

    fun windowsCommand(pairUrl: String): String =
        ".\\persona-link.exe install --personad .\\personad.exe --pair ${shellQuoted(pairUrl)}"

    private fun shellQuoted(value: String): String = "'${value.replace("'", "%27")}'"

    fun formatCountdown(seconds: Int): String {
        val clamped = maxOf(0, seconds)
        val mins = clamped / 60
        val secs = clamped % 60
        return "$mins:${secs.toString().padStart(2, '0')}"
    }

    fun classifyError(error: Throwable): Pair<SpatialComputerPairingErrorKind, String?> {
        if (error is UnsupportedOperationException) {
            return SpatialComputerPairingErrorKind.Unsupported to null
        }
        val coded = hubCodedFailure(error)
        val hf = error as? HubFailure
        val rawDetail = hf?.userMessage?.takeIf(String::isNotBlank)
            ?: hf?.detail?.takeIf(String::isNotBlank)
            ?: hf?.message?.takeUnless { it == hf.kind.name }
        val safeDetail = SpatialPortPreviewModel.sanitizeWebErrorDetail(rawDetail)
        val kind = when (coded?.code?.trim()?.lowercase(Locale.ROOT)) {
            "no_manager" -> SpatialComputerPairingErrorKind.NoManager
            "installing" -> SpatialComputerPairingErrorKind.Installing
            "assistant_offline" -> SpatialComputerPairingErrorKind.AssistantOffline
            "owners_unknown" -> SpatialComputerPairingErrorKind.OwnersUnknown
            "tls_required" -> SpatialComputerPairingErrorKind.TlsRequired
            "mesh_member" -> SpatialComputerPairingErrorKind.MeshMember
            "too_many_pending" -> SpatialComputerPairingErrorKind.TooManyPending
            "forbidden" -> SpatialComputerPairingErrorKind.Forbidden
            "invalid_name" -> SpatialComputerPairingErrorKind.InvalidName
            else -> when {
                hf?.kind in setOf(
                    HubError.NoNetwork,
                    HubError.Unreachable,
                    HubError.ConnectionRefused,
                    HubError.Timeout,
                ) -> SpatialComputerPairingErrorKind.Offline
                hf?.kind == HubError.TlsRequired -> SpatialComputerPairingErrorKind.TlsRequired
                hf?.kind == HubError.Incompatible || hf?.status == 405 || hf?.status == 501 ->
                    SpatialComputerPairingErrorKind.Unsupported
                hf?.status == 401 || hf?.status == 403 -> SpatialComputerPairingErrorKind.Forbidden
                else -> SpatialComputerPairingErrorKind.Failed
            }
        }
        return kind to safeDetail
    }
}
