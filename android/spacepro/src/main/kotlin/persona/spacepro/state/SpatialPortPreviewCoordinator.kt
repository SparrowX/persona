package persona.spacepro.state

import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineDispatcher
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.CoroutineStart
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.NonCancellable
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.booleanOrNull
import kotlinx.serialization.json.intOrNull
import persona.core.contracts.JsonCodec
import persona.core.contracts.Machine
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.PortProbe
import persona.core.hub.HubError
import persona.core.hub.HubFailure
import persona.core.hub.HubPortOpener
import persona.core.hub.OkHttpHubConnection
import java.io.Closeable
import java.net.URLEncoder
import java.util.concurrent.ExecutorService
import java.util.concurrent.Executors

internal interface SpatialPortPreviewWire : Closeable {
    suspend fun open(machineId: String, port: Int, path: String, secure: Boolean, listed: Boolean): String
    suspend fun probe(machineId: String, port: Int): PortProbe
}

internal class LiveSpatialPortPreviewWire(
    private val opener: HubPortOpener,
) : SpatialPortPreviewWire {
    override suspend fun open(machineId: String, port: Int, path: String, secure: Boolean, listed: Boolean): String =
        opener.open(machineId = machineId, port = port, path = path, secure = secure, listed = listed)

    override suspend fun probe(machineId: String, port: Int): PortProbe =
        opener.probe(machineId = machineId, port = port)

    override fun close() = opener.close()
}

/**
 * Lightweight stateless port-probe wire (`P2-07`): queries `GET /api/v1/machines/{id}/ports/{port}`
 * without allocating a [persona.core.hub.PortForwarder], server sockets, or accept threads.
 */
internal class LiveSpatialPortProbeWire(
    private val connection: OkHttpHubConnection,
) {
    suspend fun probe(machineId: String, port: Int): PortProbe {
        val encoded = URLEncoder.encode(machineId, "UTF-8").replace("+", "%20")
        return connection.request("/api/v1/machines/$encoded/ports/$port").use { response ->
            if (!response.isSuccessful) throw HubFailure.from(response)
            val rawBody = response.body?.string().orEmpty()
            val o = runCatching {
                JsonCodec.parseToJsonElement(rawBody) as? JsonObject
                    ?: throw IllegalArgumentException("Expected JSON object")
            }.getOrElse {
                throw HubFailure(HubError.Protocol, retryable = false)
            }
            // P2-08(R21) & P2-05(R22): Per `docs/protocol/protocol.md:3297`, strictly validate
            // non-string JSON integer `port` and non-string JSON Boolean `listening` (and optional
            // string/null `title`) so quoted primitives or invalid shapes fail cleanly as HubError.Protocol!
            val portPrimitive = o["port"] as? JsonPrimitive
            val listeningPrimitive = o["listening"] as? JsonPrimitive
            val returnedPort = portPrimitive?.takeIf { !it.isString }?.intOrNull
            val listening = listeningPrimitive?.takeIf { !it.isString }?.booleanOrNull
            if (returnedPort != port || listening == null) {
                throw HubFailure(HubError.Protocol, retryable = false)
            }
            val titleElement = o["title"]
            val title = when (titleElement) {
                null, JsonNull -> null
                is JsonPrimitive -> if (titleElement.isString) {
                    titleElement.content.takeIf(String::isNotBlank)
                } else {
                    throw HubFailure(HubError.Protocol, retryable = false)
                }
                else -> throw HubFailure(HubError.Protocol, retryable = false)
            }
            PortProbe(
                listening = listening,
                title = title,
            )
        }
    }
}

/**
 * Space Pro-owned opener lifecycle wrapper (`P1-01`) guaranteeing that:
 * 1. Retirement happens synchronously under [SpatialHubRuntime.hubStorageLock] (via leaf [lock]).
 * 2. No new `open` or `probe` allocations can ever enter a retired opener.
 * 3. In-flight operations are tracked and drained cleanly so `wire.close()` runs ONCE strictly AFTER
 *    every outstanding allocation completes — always OFF-LOCK on an independent executor!
 */
internal class ManagedPortOpenerHandle(
    private val wire: SpatialPortPreviewWire,
    private val closeOffLock: (Closeable) -> Unit,
) {
    private val lock = Any()
    private var retired: Boolean = false
    private var closed: Boolean = false
    private var activeOps: Int = 0
    val closeDone = CompletableDeferred<Unit>()

    private val trackedCloseable = Closeable {
        try {
            wire.close()
        } finally {
            closeDone.complete(Unit)
        }
    }

    fun tryAcquire(): Boolean = synchronized(lock) {
        if (retired) return false
        activeOps += 1
        true
    }

    private fun releaseAndMaybeClose() {
        val shouldClose = synchronized(lock) {
            activeOps = (activeOps - 1).coerceAtLeast(0)
            if (retired && activeOps == 0 && !closed) {
                closed = true
                true
            } else {
                false
            }
        }
        if (shouldClose) {
            closeOffLock(trackedCloseable)
        }
    }

    /**
     * Marks this handle permanently retired. If no operations are active right now, marks closed and returns
     * a tracked [Closeable] (which signals [closeDone] strictly AFTER `wire.close()` finishes) for the caller
     * to close OFF-LOCK; otherwise returns `null` and the last draining operation invokes [closeOffLock] once done.
     */
    fun retireAndTakeImmediateCloseable(): Closeable? = synchronized(lock) {
        retired = true
        if (activeOps == 0 && !closed) {
            closed = true
            trackedCloseable
        } else {
            null
        }
    }

    suspend fun open(machineId: String, port: Int, path: String, secure: Boolean, listed: Boolean): String {
        if (!tryAcquire()) throw CancellationException("Port opener retired")
        return try {
            wire.open(machineId = machineId, port = port, path = path, secure = secure, listed = listed)
        } finally {
            releaseAndMaybeClose()
        }
    }

    suspend fun probe(machineId: String, port: Int): PortProbe {
        if (!tryAcquire()) throw CancellationException("Port opener retired")
        return try {
            wire.probe(machineId = machineId, port = port)
        } finally {
            releaseAndMaybeClose()
        }
    }
}

/**
 * Coordinates Wave 46 Native Dev-Server Port Forwarding Preview using canonical [HubPortOpener]
 * (`PortForwarder` loopback 127.0.0.1 / ::1 tunnels) with drained off-lock teardown (`P1-01`),
 * atomic job registration & authoritative op-registry retirement (`P1-06`), idempotent offline
 * invalidation with explicit scroll focus signaling (`P2-06`), documented listed-port forced recheck
 * (`P2-10`), and bounded LRU + TTL per-port sequenced presence caching (`P2-08`).
 */
internal class SpatialPortPreviewCoordinator(
    private val runtime: SpatialHubRuntime,
    private val state: MutableStateFlow<SpatialUiState>,
    private val ioDispatcher: CoroutineDispatcher = Dispatchers.IO,
    private val demoStringsProvider: () -> SpatialDemoPreviewStrings = {
        SpatialDemoPreviewStrings(
            badge = "",
            descriptionFmt = "%1\$s",
            statusOk = "200",
            hmrReady = "HMR",
            defaultTitleFmt = ":%1\$d",
        )
    },
    private val demoDefaultAppTitleProvider: () -> String = { "" },
    private val liveIsolationSupportedProvider: () -> Boolean = {
        persona.spacepro.ui.SpatialPortPreviewWebViewIsolation.isLiveMultiProfileSupported()
    },
) {
    @Volatile
    internal var wireOverride: SpatialPortPreviewWire? = null

    @Volatile
    internal var openerFactoryForTest: (() -> SpatialPortPreviewWire)? = null

    @Volatile
    internal var clock: () -> Long = System::currentTimeMillis

    @Volatile
    internal var liveIsolationSupportedOverrideForTest: (() -> Boolean)? = null

    private fun isLiveIsolationSupported(): Boolean =
        liveIsolationSupportedOverrideForTest?.invoke() ?: liveIsolationSupportedProvider()

    @Volatile
    internal var closeDispatcherForTest: ((Closeable) -> Unit)? = null

    private var previewTokenSeq: Long = 0L
    private var probeOpSeq: Long = 0L
    // P2-05: Monotonic request-dispatch sequence independent of committed cache versions, so
    // newer requests (e.g. an unlisted Open returning PortGone) ALWAYS supersede older probes
    // regardless of which response completes first, while older responses never overwrite newer ones!
    private var observationOrderSeq: Long = 0L
    private var feedbackSeq: Long = 0L
    private var openJob: Job? = null
    private val probeJobsByKey = LinkedHashMap<String, Job>()
    private val activeProbeOpByKey = LinkedHashMap<String, Long>()
    private val latestCommittedOrderByKey = LinkedHashMap<String, Long>()
    private val latestFeedbackSeqByMachine = HashMap<String, Long>()
    private var customConfigEpochSeq: Long = 0L
    private var customConfigEpochFloor: Long = 0L
    // Insertion-ordered so the oldest entry always carries the smallest monotonic epoch on eviction.
    private val customConfigEpochByMachine = LinkedHashMap<String, Long>(16, 0.75f, false)
    /** Active feedback-producing probe op IDs per machine so `latestFeedbackSeqByMachine` stays bounded (`P2-04(R20)`, `P2-09(R22)`). */
    private val activeFeedbackProbeOpsByMachine = HashMap<String, MutableSet<Long>>()
    /** Enforces at most ONE active feedback-producing probe per machine, bound to exact `(key, opId)` ownership (`P2-09(R22)`, `P2-05(R23)`). */
    private val activeFeedbackProbeByMachine = LinkedHashMap<String, Pair<String, Long>>()
    private var activeOpenerHubGen: Long = -1L
    private var activeOpenerConnection: OkHttpHubConnection? = null
    private var activeOpenerWireIdentity: SpatialPortPreviewWire? = null
    private var activeOpenerTarget: Pair<String, Int>? = null
    private var activeOpenerHandle: ManagedPortOpenerHandle? = null
    private val pendingRetiredCloseDones = ArrayDeque<CompletableDeferred<Unit>>()

    /** Records retirement of [handle] so replacement opens strictly await its `wire.close()` completion (`P2-07`). */
    private fun retireHandleLocked(handle: ManagedPortOpenerHandle?): Closeable? {
        if (handle == null) return null
        pendingRetiredCloseDones.removeAll { it.isCompleted }
        pendingRetiredCloseDones.addLast(handle.closeDone)
        return handle.retireAndTakeImmediateCloseable()
    }

    private fun snapshotPendingCloseDonesLocked(): List<CompletableDeferred<Unit>> {
        pendingRetiredCloseDones.removeAll { it.isCompleted }
        return pendingRetiredCloseDones.toList()
    }

    /** Retires the active preview opener handle and returns any immediately closeable wire (close OFF-LOCK!). */
    private fun retireActiveOpenerLocked(): Closeable? {
        val detached = retireHandleLocked(activeOpenerHandle)
        activeOpenerHandle = null
        activeOpenerConnection = null
        activeOpenerWireIdentity = null
        activeOpenerTarget = null
        activeOpenerHubGen = -1L
        return detached
    }

    /** Retires the active preview opener ONLY if it still matches [expectedHandle] (`P1-04(R22)`). */
    private fun retireOpenerIfMatchingLocked(expectedHandle: ManagedPortOpenerHandle): Closeable? =
        if (activeOpenerHandle === expectedHandle) retireActiveOpenerLocked() else null

    /**
     * Bounds [presenceVersionByKey] alongside [SpatialPortPreviewState.presenceByKey] (`P2-R3-01`)
     * while preserving version guards for any currently active probe or open preview.
     * Caller MUST hold [runtime.hubStorageLock].
     */
    private fun prunePresenceVersionsLocked(retainedPresenceKeys: Set<String>) {
        val activeOpenKey = state.value.portPreview.activePreview?.let {
            SpatialPortPreviewModel.portKey(it.machineId, it.remotePort)
        }
        val iter = latestCommittedOrderByKey.entries.iterator()
        while (iter.hasNext()) {
            val key = iter.next().key
            if (key !in retainedPresenceKeys && key !in activeProbeOpByKey && key != activeOpenKey) {
                iter.remove()
            }
        }
    }

    internal fun presenceVersionCountForTest(): Int = synchronized(runtime.hubStorageLock) {
        latestCommittedOrderByKey.size
    }

    internal fun feedbackSeqCountForTest(): Int = synchronized(runtime.hubStorageLock) {
        latestFeedbackSeqByMachine.size
    }

    internal fun activeProbeCountForTest(): Int = synchronized(runtime.hubStorageLock) {
        activeProbeOpByKey.size
    }

    private fun registerActiveFeedbackProbeLocked(machineId: String, key: String, opId: Long) {
        activeFeedbackProbeOpsByMachine.getOrPut(machineId) { HashSet() }.add(opId)
        activeFeedbackProbeByMachine.remove(machineId)
        activeFeedbackProbeByMachine[machineId] = key to opId
    }

    private fun unregisterActiveFeedbackProbeLocked(machineId: String, key: String, opId: Long) {
        val set = activeFeedbackProbeOpsByMachine[machineId]
        if (set != null) {
            set.remove(opId)
            if (set.isEmpty()) {
                activeFeedbackProbeOpsByMachine.remove(machineId)
            }
        }
        // P2-05(R23): Only clear the machine's active feedback registration when BOTH key AND opId match
        // (or no active feedback ops remain for this machine), so an obsolete probe's delayed finally
        // can NEVER clear a newer feedback probe started on the same key!
        val currentOwner = activeFeedbackProbeByMachine[machineId]
        if ((currentOwner != null && currentOwner.first == key && currentOwner.second == opId) ||
            activeFeedbackProbeOpsByMachine[machineId].isNullOrEmpty()
        ) {
            activeFeedbackProbeByMachine.remove(machineId)
        }
    }

    private fun evictActiveProbeKeyLocked(targetKey: String) {
        val removedOp = activeProbeOpByKey.remove(targetKey)
        probeJobsByKey.remove(targetKey)?.cancel()
        val sep = targetKey.lastIndexOf(':')
        if (removedOp != null && sep > 0) {
            unregisterActiveFeedbackProbeLocked(targetKey.substring(0, sep), targetKey, removedOp)
        }
    }

    /**
     * Enforces an absolute `MAX_ACTIVE_PROBES` (64) global admission cap AND a single active
     * feedback-producing probe per machine (`P2-09(R22)`, `P2-05(R23)`), returning all superseded/evicted keys
     * to prune atomically from `SpatialPortPreviewState.probingKeys`. Caller MUST hold [runtime.hubStorageLock].
     */
    private fun enforceProbeAdmissionBudgetLocked(
        machineId: String,
        incomingKey: String,
        recordMachineFeedback: Boolean,
    ): Set<String> {
        var evicted: MutableSet<String>? = null
        if (recordMachineFeedback) {
            val prevFbKey = activeFeedbackProbeByMachine[machineId]?.first
            if (prevFbKey != null && prevFbKey != incomingKey) {
                evictActiveProbeKeyLocked(prevFbKey)
                evicted = HashSet<String>().apply { add(prevFbKey) }
            }
        }
        while (activeProbeOpByKey.size >= MAX_ACTIVE_PROBES && incomingKey !in activeProbeOpByKey) {
            val activeFbKeys = activeFeedbackProbeByMachine.values.mapTo(HashSet()) { it.first }
            val victim = activeProbeOpByKey.keys.firstOrNull { it !in activeFbKeys }
                ?: activeProbeOpByKey.keys.firstOrNull()
                ?: break
            evictActiveProbeKeyLocked(victim)
            if (evicted == null) evicted = HashSet()
            evicted.add(victim)
        }
        if (evicted != null) {
            pruneFeedbackSeqsLocked()
        }
        return evicted ?: emptySet()
    }

    private fun bumpActiveFeedbackSeqLocked(machineId: String) {
        if (activeFeedbackProbeOpsByMachine[machineId]?.isNotEmpty() == true) {
            latestFeedbackSeqByMachine[machineId] = ++feedbackSeq
        }
    }

    /**
     * Strictly bounds [latestFeedbackSeqByMachine] (`P2-04(R20)`) exclusively to machines that
     * currently have an active feedback-producing probe. Because [feedbackSeq] is strictly monotonic,
     * removing idle entries prevents unbounded growth without cross-machine interference or any risk
     * of stale probes publishing out of order! Caller MUST hold [runtime.hubStorageLock].
     */
    private fun pruneFeedbackSeqsLocked() {
        val iter = latestFeedbackSeqByMachine.entries.iterator()
        while (iter.hasNext()) {
            val mid = iter.next().key
            if (activeFeedbackProbeOpsByMachine[mid].isNullOrEmpty()) {
                iter.remove()
            }
        }
    }

    internal fun currentCustomConfigEpochFloorLocked(): Long = customConfigEpochFloor

    private fun effectiveCustomConfigEpochLocked(machineId: String): Long =
        maxOf(customConfigEpochByMachine[machineId] ?: customConfigEpochFloor, customConfigEpochFloor)

    private fun advanceCustomConfigEpochFloorLocked() {
        val bumpedFloor = ++customConfigEpochSeq
        if (bumpedFloor > customConfigEpochFloor) {
            customConfigEpochFloor = bumpedFloor
        }
        // P1-03(R38): Evict explicit per-machine entries superseded by the newly advanced floor.
        val iter = customConfigEpochByMachine.entries.iterator()
        while (iter.hasNext()) {
            if (iter.next().value <= customConfigEpochFloor) {
                iter.remove()
            }
        }
    }

    private fun invalidateCustomConfigEpochLocked(machineId: String) {
        val next = ++customConfigEpochSeq
        customConfigEpochByMachine.remove(machineId)
        customConfigEpochByMachine[machineId] = next
        while (customConfigEpochByMachine.size > SpatialPortPreviewModel.PRESENCE_CACHE_MAX_ENTRIES) {
            val iter = customConfigEpochByMachine.entries.iterator()
            if (!iter.hasNext()) break
            val oldest = iter.next()
            iter.remove()
            if (oldest.value > customConfigEpochFloor) {
                customConfigEpochFloor = oldest.value
            }
        }
    }

    private fun canCommitFeedbackSeqLocked(machineId: String, fbSeq: Long?): Boolean =
        fbSeq != null && latestFeedbackSeqByMachine[machineId] == fbSeq

    /**
     * Retires and detaches the active loopback [ManagedPortOpenerHandle] under [runtime.hubStorageLock].
     * Caller MUST invoke `closeAsync(returned)` OFF-LOCK (never inside `hubStorageLock` or on main thread).
     * Any in-flight `open`/`probe` is drained and automatically closes the underlying wire off-lock when done.
     */
    fun takeCloseableForTeardownLocked(): Closeable? {
        previewTokenSeq += 1L
        probeOpSeq += 1L
        observationOrderSeq += 1L
        feedbackSeq += 1L
        openJob?.cancel()
        openJob = null
        probeJobsByKey.values.forEach { it.cancel() }
        probeJobsByKey.clear()
        activeProbeOpByKey.clear()
        latestCommittedOrderByKey.clear()
        latestFeedbackSeqByMachine.clear()
        activeFeedbackProbeOpsByMachine.clear()
        activeFeedbackProbeByMachine.clear()
        customConfigEpochByMachine.clear()
        customConfigEpochFloor = ++customConfigEpochSeq
        val nextEpochFloor = customConfigEpochFloor
        val detached = retireActiveOpenerLocked()
        val hubGen = runtime.lifecycleGen
        state.update { st ->
            st.copy(
                portPreview = SpatialPortPreviewState(
                    hubGeneration = hubGen,
                    customConfigEpochFloor = nextEpochFloor,
                ),
            )
        }
        return detached
    }

    /** Caller MUST hold [runtime.hubStorageLock]; close returned [Closeable] off-lock via [closeAsync]! */
    fun invalidateOnLiveRevocationLocked(): Closeable? = takeCloseableForTeardownLocked()

    /**
     * Prepares machine-roster reconciliation for active preview and per-machine caches (`P2-R5-01`):
     * performs all job/registry cancellations under [runtime.hubStorageLock] and returns a pure
     * [SpatialUiState] transform so callers can commit `machines`, management, telemetry, pairing,
     * and port preview in ONE atomic `state.update`.
     * Caller MUST hold [runtime.hubStorageLock].
     */
    internal fun prepareMachinesReconcileLocked(
        machines: List<Machine>,
        prebuiltIndex: SpatialMachineIndexHolder? = null,
    ): (SpatialUiState) -> SpatialUiState {
        // P1-R4-05 & P2-08(R22): Reuse prebuilt immutable MachineIndex when available (zero full-roster scan under lock!).
        val byId = prebuiltIndex?.matchOrNull(machines)?.byId
            ?: SpatialComputerPairingModel.indexMachinesFirstById(machines)
        val cur = state.value.portPreview
        val active = cur.activePreview
        var staleOpenerToClose: Closeable? = null
        val nextActive = when {
            active == null -> null
            active.machineId !in byId || byId[active.machineId]?.pending == true -> {
                previewTokenSeq += 1L
                openJob?.cancel()
                openJob = null
                staleOpenerToClose = retireActiveOpenerLocked()
                null
            }
            else -> {
                val m = byId.getValue(active.machineId)
                if (!m.online) {
                    val alreadyOffline = active.errorKind == SpatialPortPreviewErrorKind.MachineOffline &&
                        !active.loading &&
                        active.localUrl == null
                    if (alreadyOffline) {
                        active.copy(machineName = m.displayName)
                    } else {
                        previewTokenSeq += 1L
                        openJob?.cancel()
                        openJob = null
                        staleOpenerToClose = retireActiveOpenerLocked()
                        active.copy(
                            previewToken = previewTokenSeq,
                            machineName = m.displayName,
                            loading = false,
                            localUrl = null,
                            localPort = null,
                            errorKind = SpatialPortPreviewErrorKind.MachineOffline,
                            errorDetail = null,
                        )
                    }
                } else {
                    active.copy(machineName = m.displayName)
                }
            }
        }
        if (staleOpenerToClose != null) {
            closeAsyncOffLock(staleOpenerToClose)
        }
        // P1-06, P2-06 & P1-01: Retire active probes when the target computer disappears, goes offline, OR becomes pending!
        val retiredProbeKeys = (activeProbeOpByKey.keys + probeJobsByKey.keys).filter { key ->
            val sep = key.lastIndexOf(':')
            if (sep <= 0) {
                true
            } else {
                val mid = key.substring(0, sep)
                !SpatialPortPreviewModel.isMachineEligibleForPreview(byId[mid])
            }
        }
        for (rk in retiredProbeKeys) {
            val retiredOp = activeProbeOpByKey.remove(rk)
            probeJobsByKey.remove(rk)?.cancel()
            val sep = rk.lastIndexOf(':')
            if (retiredOp != null && sep > 0) {
                unregisterActiveFeedbackProbeLocked(rk.substring(0, sep), rk, retiredOp)
            }
        }
        val removedPresenceVersions = latestCommittedOrderByKey.keys.filter { key ->
            val sep = key.lastIndexOf(':')
            sep <= 0 || key.substring(0, sep) !in byId
        }
        for (vk in removedPresenceVersions) {
            latestCommittedOrderByKey.remove(vk)
        }
        val prunedProbing = cur.probingKeys.filterTo(LinkedHashSet()) { key ->
            val sep = key.lastIndexOf(':')
            if (sep <= 0) {
                false
            } else {
                SpatialPortPreviewModel.isMachineEligibleForPreview(byId[key.substring(0, sep)])
            }
        }
        // P2-03(R36): Require online eligibility for committed presence/feedback so reconnecting after
        // an offline cycle never shows stale listening results as current!
        val prunedPresence = cur.presenceByKey.filterKeys { key ->
            val sep = key.lastIndexOf(':')
            sep > 0 && SpatialPortPreviewModel.isMachineEligibleForPreview(byId[key.substring(0, sep)])
        }
        val prunedConfirmedGoneExpiries = SpatialPortPreviewModel.buildConfirmedGoneExpiriesByMachine(
            presenceByKey = prunedPresence,
            nowMs = clock(),
        )
        // P1-05(R36): Drop custom preview drafts across pending/trust-boundary transitions so a private
        // path can never transfer to a replacement machine sharing the same derived ID!
        val prunedCustomPorts = cur.customPortDraftByMachine.filterKeys { byId[it]?.pending == false }
        val prunedCustomPaths = cur.customPathDraftByMachine.filterKeys { byId[it]?.pending == false }
        val prunedCustomSecure = cur.customSecureByMachine.filterKeys { byId[it]?.pending == false }
        val prunedCustomErrors = cur.customErrorByMachine.filterKeys { SpatialPortPreviewModel.isMachineEligibleForPreview(byId[it]) }
        val prunedFeedback = cur.probeFeedbackByMachine.filterKeys { SpatialPortPreviewModel.isMachineEligibleForPreview(byId[it]) }
        // P1-04(R37): Advance per-machine custom-config epochs whenever a confirmed machine becomes
        // pending or disappears so retained UI callbacks cannot repopulate a replacement's settings!
        val prevById = state.value.machineById
        val pendingNow = prebuiltIndex?.matchOrNull(machines)?.pendingMachines
            ?: if (machines.size <= SpatialPortPreviewModel.SYNC_INDEX_FALLBACK_SESSION_LIMIT) {
                machines.filter { it.pending }
            } else {
                null
            }
        val idsToInvalidate = HashSet<String>()
        for (id in cur.customPortDraftByMachine.keys) if (byId[id]?.pending != false) idsToInvalidate.add(id)
        for (id in cur.customPathDraftByMachine.keys) if (byId[id]?.pending != false) idsToInvalidate.add(id)
        for (id in cur.customSecureByMachine.keys) if (byId[id]?.pending != false) idsToInvalidate.add(id)
        for (id in cur.customErrorByMachine.keys) if (byId[id]?.pending != false) idsToInvalidate.add(id)
        for (id in cur.probeFeedbackByMachine.keys) if (byId[id]?.pending != false) idsToInvalidate.add(id)
        cur.activePreview?.machineId?.let { if (byId[it]?.pending != false) idsToInvalidate.add(it) }
        for (key in cur.presenceByKey.keys) {
            val sep = key.lastIndexOf(':')
            if (sep > 0) {
                val mid = key.substring(0, sep)
                if (byId[mid]?.pending != false) idsToInvalidate.add(mid)
            }
        }
        if (pendingNow != null && pendingNow.size <= SpatialPortPreviewModel.SYNC_INDEX_FALLBACK_SESSION_LIMIT) {
            for (row in pendingNow) {
                if (prevById[row.id]?.pending == false) idsToInvalidate.add(row.id)
            }
        }
        if (prevById.size <= SpatialPortPreviewModel.SYNC_INDEX_FALLBACK_SESSION_LIMIT) {
            for (m in prevById.values) {
                if (!m.pending && byId[m.id]?.pending != false) idsToInvalidate.add(m.id)
            }
        } else if (byId !== prevById && (
                machines !== state.value.machines ||
                    byId.size != prevById.size ||
                    pendingNow == null ||
                    pendingNow.size > SpatialPortPreviewModel.SYNC_INDEX_FALLBACK_SESSION_LIMIT
                )
        ) {
            // P1-02(R38): Conservatively advance the floor on oversized-roster updates (including
            // equal-size X -> Y -> X replacements) in O(1) without scanning all confirmed entries!
            advanceCustomConfigEpochFloorLocked()
        }
        for (id in idsToInvalidate) {
            invalidateCustomConfigEpochLocked(id)
        }
        val nextEpochFloor = customConfigEpochFloor
        val floorAdvanced = nextEpochFloor != cur.customConfigEpochFloor
        val nextEpochMap = if (idsToInvalidate.isNotEmpty() || floorAdvanced) {
            if (customConfigEpochByMachine.isEmpty()) {
                emptyMap()
            } else {
                java.util.Collections.unmodifiableMap(LinkedHashMap(customConfigEpochByMachine))
            }
        } else {
            cur.customConfigEpochByMachine
        }
        pruneFeedbackSeqsLocked()
        if (nextActive == active &&
            prunedProbing == cur.probingKeys &&
            prunedPresence == cur.presenceByKey &&
            prunedConfirmedGoneExpiries == cur.confirmedGoneExpiriesByMachine &&
            prunedCustomPorts == cur.customPortDraftByMachine &&
            prunedCustomPaths == cur.customPathDraftByMachine &&
            prunedCustomSecure == cur.customSecureByMachine &&
            prunedCustomErrors == cur.customErrorByMachine &&
            prunedFeedback == cur.probeFeedbackByMachine &&
            nextEpochFloor == cur.customConfigEpochFloor &&
            nextEpochMap == cur.customConfigEpochByMachine
        ) {
            return { it }
        }
        return { st ->
            st.copy(
                portPreview = st.portPreview.copy(
                    activePreview = nextActive,
                    probingKeys = prunedProbing,
                    presenceByKey = prunedPresence,
                    confirmedGoneExpiriesByMachine = prunedConfirmedGoneExpiries,
                    customPortDraftByMachine = prunedCustomPorts,
                    customPathDraftByMachine = prunedCustomPaths,
                    customSecureByMachine = prunedCustomSecure,
                    customErrorByMachine = prunedCustomErrors,
                    probeFeedbackByMachine = prunedFeedback,
                    customConfigEpochFloor = nextEpochFloor,
                    customConfigEpochByMachine = nextEpochMap,
                ),
            )
        }
    }

    /**
     * Reconciles active preview and per-machine caches when the computer roster changes.
     * Caller MUST hold [runtime.hubStorageLock].
     */
    fun onMachinesUpdatedLocked(machines: List<Machine>) {
        val apply = prepareMachinesReconcileLocked(machines)
        state.update(apply)
    }

    fun updateCustomPortDraft(
        machineId: String,
        rawPort: String,
        expectedHubGen: Long? = null,
        expectedConfigEpoch: Long? = null,
    ) {
        synchronized(runtime.hubStorageLock) {
            if (expectedHubGen != null && expectedHubGen != runtime.lifecycleGen) return
            if (machineId.isBlank()) return
            // P1-05(R36) & P1-04(R37): Reject edits targeting missing, pending, or superseded machines.
            val targetMachine = state.value.machineById[machineId]
            if (targetMachine == null || targetMachine.pending) return
            if (expectedConfigEpoch != null && expectedConfigEpoch != effectiveCustomConfigEpochLocked(machineId)) return
            val sanitized = SpatialPortPreviewModel.sanitizePortDigits(rawPort)
            val prevDraft = state.value.portPreview.customPortDraftByMachine[machineId]
            if (sanitized != prevDraft) {
                // P2-R5-06, P2-09 & P2-04(R20): Advance machine-level feedback sequence ONLY while a
                // feedback-producing probe is active (otherwise clearing committed feedback is sufficient,
                // keeping `latestFeedbackSeqByMachine` strictly bounded!).
                bumpActiveFeedbackSeqLocked(machineId)
            }
            var evictedIds: Set<String> = emptySet()
            state.update { st ->
                val pp = st.portPreview
                // P1-09(R18): Keep custom per-machine draft maps strictly bounded (<= 16 entries, LRU)!
                val (nextPorts, evicted) = if (sanitized.isEmpty()) {
                    (pp.customPortDraftByMachine - machineId) to emptySet()
                } else {
                    SpatialPortPreviewModel.putBoundedMachineEntry(pp.customPortDraftByMachine, machineId, sanitized)
                }
                evictedIds = evicted
                val nextFeedback = if (sanitized != prevDraft) {
                    (pp.probeFeedbackByMachine - machineId) - evicted
                } else if (evicted.isEmpty()) {
                    pp.probeFeedbackByMachine
                } else {
                    pp.probeFeedbackByMachine - evicted
                }
                st.copy(
                    portPreview = pp.copy(
                        customPortDraftByMachine = nextPorts,
                        customPathDraftByMachine = if (evicted.isEmpty()) pp.customPathDraftByMachine else pp.customPathDraftByMachine - evicted,
                        customSecureByMachine = if (evicted.isEmpty()) pp.customSecureByMachine else pp.customSecureByMachine - evicted,
                        customErrorByMachine = (pp.customErrorByMachine - machineId) - evicted,
                        probeFeedbackByMachine = nextFeedback,
                    ),
                )
            }
            evictedIds.forEach(::bumpActiveFeedbackSeqLocked)
            pruneFeedbackSeqsLocked()
        }
    }

    fun updateCustomPathDraft(
        machineId: String,
        rawPath: String,
        expectedHubGen: Long? = null,
        expectedConfigEpoch: Long? = null,
    ) {
        synchronized(runtime.hubStorageLock) {
            if (expectedHubGen != null && expectedHubGen != runtime.lifecycleGen) return
            if (machineId.isBlank()) return
            val targetMachine = state.value.machineById[machineId]
            if (targetMachine == null || targetMachine.pending) return
            if (expectedConfigEpoch != null && expectedConfigEpoch != effectiveCustomConfigEpochLocked(machineId)) return
            // P2-07(R23): Retain up to `MAX_PATH_LENGTH + 1` characters so overlong paths are rejected
            // by `normalizePreviewPath` as InvalidPath instead of silently truncating query parameters!
            val capped = rawPath.take(SpatialPortPreviewModel.MAX_PATH_LENGTH + 1)
            var evictedIds: Set<String> = emptySet()
            state.update { st ->
                val pp = st.portPreview
                val (nextPaths, evicted) = if (capped.isEmpty()) {
                    (pp.customPathDraftByMachine - machineId) to emptySet()
                } else {
                    SpatialPortPreviewModel.putBoundedMachineEntry(pp.customPathDraftByMachine, machineId, capped)
                }
                evictedIds = evicted
                st.copy(
                    portPreview = pp.copy(
                        customPortDraftByMachine = if (evicted.isEmpty()) pp.customPortDraftByMachine else pp.customPortDraftByMachine - evicted,
                        customPathDraftByMachine = nextPaths,
                        customSecureByMachine = if (evicted.isEmpty()) pp.customSecureByMachine else pp.customSecureByMachine - evicted,
                        customErrorByMachine = (pp.customErrorByMachine - machineId) - evicted,
                        probeFeedbackByMachine = if (evicted.isEmpty()) pp.probeFeedbackByMachine else pp.probeFeedbackByMachine - evicted,
                    ),
                )
            }
            if (evictedIds.isNotEmpty()) {
                evictedIds.forEach(::bumpActiveFeedbackSeqLocked)
                pruneFeedbackSeqsLocked()
            }
        }
    }

    fun setCustomSecure(
        machineId: String,
        secure: Boolean,
        expectedHubGen: Long? = null,
        expectedConfigEpoch: Long? = null,
    ) {
        synchronized(runtime.hubStorageLock) {
            if (expectedHubGen != null && expectedHubGen != runtime.lifecycleGen) return
            if (machineId.isBlank()) return
            val targetMachine = state.value.machineById[machineId]
            if (targetMachine == null || targetMachine.pending) return
            if (expectedConfigEpoch != null && expectedConfigEpoch != effectiveCustomConfigEpochLocked(machineId)) return
            var evictedIds: Set<String> = emptySet()
            state.update { st ->
                val pp = st.portPreview
                val (nextSecure, evicted) = if (!secure) {
                    (pp.customSecureByMachine - machineId) to emptySet()
                } else {
                    SpatialPortPreviewModel.putBoundedMachineEntry(pp.customSecureByMachine, machineId, true)
                }
                evictedIds = evicted
                st.copy(
                    portPreview = pp.copy(
                        customPortDraftByMachine = if (evicted.isEmpty()) pp.customPortDraftByMachine else pp.customPortDraftByMachine - evicted,
                        customPathDraftByMachine = if (evicted.isEmpty()) pp.customPathDraftByMachine else pp.customPathDraftByMachine - evicted,
                        customSecureByMachine = nextSecure,
                        customErrorByMachine = (pp.customErrorByMachine - machineId) - evicted,
                        probeFeedbackByMachine = if (evicted.isEmpty()) pp.probeFeedbackByMachine else pp.probeFeedbackByMachine - evicted,
                    ),
                )
            }
            if (evictedIds.isNotEmpty()) {
                evictedIds.forEach(::bumpActiveFeedbackSeqLocked)
                pruneFeedbackSeqsLocked()
            }
        }
    }

    fun probeCustomPort(
        machineId: String,
        expectedHubGen: Long? = null,
        expectedConfigEpoch: Long? = null,
    ) {
        val (port, capturedEpoch) = synchronized(runtime.hubStorageLock) {
            if (expectedHubGen != null && expectedHubGen != runtime.lifecycleGen) return
            val targetMachine = state.value.machineById[machineId]
            // P2-02(R37): Reject offline/pending/missing targets so stale offline errors never linger after reconnect!
            if (!SpatialPortPreviewModel.isMachineEligibleForPreview(targetMachine)) return
            // P2-01(R39): Reject retained custom-probe callbacks bound to a superseded config epoch!
            val currentEpoch = effectiveCustomConfigEpochLocked(machineId)
            if (expectedConfigEpoch != null && expectedConfigEpoch != currentEpoch) return
            val pp = state.value.portPreview
            val parsed = SpatialPortPreviewModel.parsePort(pp.customPortDraftByMachine[machineId].orEmpty())
            if (parsed == null) {
                state.update { st ->
                    st.copy(
                        portPreview = st.portPreview.copy(
                            customErrorByMachine = SpatialPortPreviewModel.putBoundedMachineEntry(
                                st.portPreview.customErrorByMachine,
                                machineId,
                                SpatialPortPreviewErrorKind.InvalidPort,
                            ).first,
                        ),
                    )
                }
                return
            }
            parsed to currentEpoch
        }
        probePort(
            machineId = machineId,
            port = port,
            force = true,
            recordMachineFeedback = true,
            expectedHubGen = expectedHubGen,
            allowOfflineFeedback = false,
            expectedConfigEpoch = capturedEpoch,
        )
    }

    private data class CustomPortOpenRequest(
        val port: Int,
        val path: String,
        val secure: Boolean,
        val configEpoch: Long,
    )

    fun openCustomPort(
        machineId: String,
        expectedHubGen: Long? = null,
        expectedConfigEpoch: Long? = null,
    ) {
        val req = synchronized(runtime.hubStorageLock) {
            if (expectedHubGen != null && expectedHubGen != runtime.lifecycleGen) return
            val targetMachine = state.value.machineById[machineId]
            if (targetMachine == null || targetMachine.pending) return
            // P2-01(R39): Reject retained custom-open callbacks bound to a superseded config epoch!
            val currentEpoch = effectiveCustomConfigEpochLocked(machineId)
            if (expectedConfigEpoch != null && expectedConfigEpoch != currentEpoch) return
            val pp = state.value.portPreview
            val parsedPort = SpatialPortPreviewModel.parsePort(pp.customPortDraftByMachine[machineId].orEmpty())
            if (parsedPort == null) {
                state.update { st ->
                    st.copy(
                        portPreview = st.portPreview.copy(
                            customErrorByMachine = SpatialPortPreviewModel.putBoundedMachineEntry(
                                st.portPreview.customErrorByMachine,
                                machineId,
                                SpatialPortPreviewErrorKind.InvalidPort,
                            ).first,
                        ),
                    )
                }
                return
            }
            val parsedPath = SpatialPortPreviewModel.normalizePreviewPath(pp.customPathDraftByMachine[machineId])
            if (parsedPath == null) {
                state.update { st ->
                    st.copy(
                        portPreview = st.portPreview.copy(
                            customErrorByMachine = SpatialPortPreviewModel.putBoundedMachineEntry(
                                st.portPreview.customErrorByMachine,
                                machineId,
                                SpatialPortPreviewErrorKind.InvalidPath,
                            ).first,
                        ),
                    )
                }
                return
            }
            CustomPortOpenRequest(
                port = parsedPort,
                path = parsedPath,
                secure = pp.customSecureByMachine[machineId] == true,
                configEpoch = currentEpoch,
            )
        }
        // P1-03 & P1-04(R38): Delegate listed-port resolution directly to openPortPreview while fencing on captured epoch.
        openPortPreview(
            machineId = machineId,
            port = req.port,
            path = req.path,
            secure = req.secure,
            listed = false,
            title = null,
            requestFocusScroll = true,
            expectedHubGen = expectedHubGen,
            expectedConfigEpoch = req.configEpoch,
        )
    }

    fun openPortPreview(
        machineId: String,
        port: Int,
        path: String = "/",
        secure: Boolean = false,
        listed: Boolean = false,
        title: String? = null,
        forceOpen: Boolean = false,
        forcedRecheckAttempted: Boolean = false,
        requestFocusScroll: Boolean = true,
        expectedHubGen: Long? = null,
        expectedPreviewToken: Long? = null,
        expectedConfigEpoch: Long? = null,
    ) {
        var staleToClose: Closeable? = null
        val jobToStart: Job? = synchronized(runtime.hubStorageLock) {
            val hubGen = runtime.lifecycleGen
            if (expectedHubGen != null && expectedHubGen != hubGen) return
            // P1-04(R38): Reject custom open if the target machine rotated across separate lock acquisitions!
            if (expectedConfigEpoch != null && expectedConfigEpoch != effectiveCustomConfigEpochLocked(machineId)) return
            // P2-12(R25): Fence reload/error-driven retries against a superseded or closed preview token atomically!
            if (expectedPreviewToken != null && state.value.portPreview.activePreview?.previewToken != expectedPreviewToken) return
            if (machineId.isBlank() || port !in 1..65535) return
            val normalizedPath = SpatialPortPreviewModel.normalizePreviewPath(path) ?: return
            val ui = state.value
            // P1-06, P1-01 & P1-03(R16): O(1) indexed authoritative non-pending machine lookup before opening any tunnel.
            val machine = ui.machineById[machineId] ?: return
            if (machine.pending) return
            val machineName = machine.displayName.takeIf(String::isNotBlank) ?: machineId
            // P1-03 & P1-05: Use O(1) exact-hit peek from the worker-built index on the UI thread.
            // If an unseeded large session list (>64) misses cache, publish loading immediately and
            // build the index inside `ioDispatcher` BEFORE wire dispatch so UI never does unbounded scans!
            val peekedListedMap = ui.peekListedPortMapForMachine(machineId)
            val listedMap = when {
                peekedListedMap != null -> peekedListedMap
                SpatialPortPreviewModel.isWithinSyncIndexBudget(ui.sessions) ->
                    ui.listedPortMapByMachine[machineId].orEmpty()
                else -> null
            }
            val key = SpatialPortPreviewModel.portKey(machineId, port)
            val now = clock()
            val cachedEntry = ui.portPreview.presenceByKey[key]
                ?.takeIf { SpatialPortPreviewModel.isPresenceFresh(it, now) }
            // P2-10, P2-05 & P2-05(R21): Derive `listed` exclusively from the authoritative current
            // snapshot index (never allowing a stale caller `listed=true` to override a negative lookup!).
            val isFreshConfirmedGone = cachedEntry != null && !cachedEntry.listening && cachedEntry.confirmedGone
            val effectiveListed = if (forceOpen || isFreshConfirmedGone || listedMap == null) {
                false
            } else {
                port in listedMap
            }
            val effectiveTitle = title?.takeIf(String::isNotBlank)
                ?: listedMap?.get(port)
                ?: cachedEntry?.title

            openJob?.cancel()
            openJob = null
            val token = ++previewTokenSeq

            val basePreview = SpatialActivePortPreview(
                previewToken = token,
                machineId = machineId,
                machineName = machineName,
                remotePort = port,
                path = normalizedPath,
                secure = secure,
                listed = effectiveListed,
                title = effectiveTitle,
                loading = true,
                forcedRecheckAttempted = forcedRecheckAttempted,
            )

            // P2-08 & P2-09: Clear stale custom-port probe feedback for this exact port when opening it
            // WITHOUT bumping machine-wide `latestFeedbackSeqByMachine` (so a concurrent custom probe on
            // another port like 8000 is never suppressed by opening port 3000!).
            fun applyPreviewState(st: SpatialUiState, preview: SpatialActivePortPreview): SpatialUiState =
                st.copy(
                    portPreview = st.portPreview.copy(
                        focusRequestSeq = if (requestFocusScroll) {
                            st.portPreview.focusRequestSeq + 1L
                        } else {
                            st.portPreview.focusRequestSeq
                        },
                        activePreview = preview,
                        customErrorByMachine = st.portPreview.customErrorByMachine - machineId,
                        probeFeedbackByMachine = if (st.portPreview.probeFeedbackByMachine[machineId]?.port == port) {
                            st.portPreview.probeFeedbackByMachine - machineId
                        } else {
                            st.portPreview.probeFeedbackByMachine
                        },
                    ),
                )

            if (!machine.online) {
                staleToClose = retireActiveOpenerLocked()
                state.update { st ->
                    applyPreviewState(
                        st,
                        basePreview.copy(
                            loading = false,
                            errorKind = SpatialPortPreviewErrorKind.MachineOffline,
                        ),
                    )
                }
                return@synchronized null
            }

            if (ui.workspaceMode == WorkspaceMode.Demo && wireOverride == null && openerFactoryForTest == null) {
                staleToClose = retireActiveOpenerLocked()
                val demoHtml = SpatialPortPreviewModel.buildDemoPreviewHtml(
                    machineName = machineName,
                    port = port,
                    path = normalizedPath,
                    title = effectiveTitle,
                    darkTheme = ui.spatialAppearance == SpatialAppearance.Dark,
                    strings = demoStringsProvider(),
                )
                latestCommittedOrderByKey.remove(key)
                latestCommittedOrderByKey[key] = ++observationOrderSeq
                var boundedPresence: Map<String, SpatialPortPresenceEntry> = emptyMap()
                state.update { st ->
                    val updated = applyPreviewState(
                        st,
                        basePreview.copy(
                            loading = false,
                            isDemoPreview = true,
                            demoHtml = demoHtml,
                            errorKind = null,
                        ),
                    )
                    boundedPresence = SpatialPortPreviewModel.putBoundedPresence(
                        existing = updated.portPreview.presenceByKey,
                        key = key,
                        entry = SpatialPortPresenceEntry(
                            listening = true,
                            title = effectiveTitle,
                            checkedAtMs = now,
                            confirmedGone = false,
                        ),
                        nowMs = now,
                    )
                    updated.copy(
                        portPreview = updated.portPreview.copy(
                            presenceByKey = boundedPresence,
                            confirmedGoneExpiriesByMachine = SpatialPortPreviewModel.buildConfirmedGoneExpiriesByMachine(
                                presenceByKey = boundedPresence,
                                nowMs = now,
                            ),
                        ),
                    )
                }
                prunePresenceVersionsLocked(boundedPresence.keys)
                return@synchronized null
            }

            if (!SpatialPortPreviewModel.isPreviewAvailable(ui.workspaceMode)) {
                staleToClose = retireActiveOpenerLocked()
                state.update { st ->
                    applyPreviewState(
                        st,
                        basePreview.copy(
                            loading = false,
                            errorKind = SpatialPortPreviewErrorKind.HubOffline,
                        ),
                    )
                }
                return@synchronized null
            }

            // P2-03(R21): Verify isolated WebView multi-profile support BEFORE invoking HubPortOpener.open()
            // so unsupported devices never trigger 24h port authorization or allocate a local loopback listener!
            if (!isLiveIsolationSupported()) {
                staleToClose = retireActiveOpenerLocked()
                state.update { st ->
                    applyPreviewState(
                        st,
                        basePreview.copy(
                            loading = false,
                            localUrl = null,
                            localPort = null,
                            errorKind = SpatialPortPreviewErrorKind.Unsupported,
                            errorDetail = null,
                        ),
                    )
                }
                return@synchronized null
            }

            val (handle, retiredClose) = resolveOrCreatePreviewHandleLocked(
                hubGen = hubGen,
                target = machineId to port,
            )
            staleToClose = retiredClose
            val scope = runtime.hubCoroutineScope
            if (handle == null || scope == null) {
                state.update { st ->
                    applyPreviewState(
                        st,
                        basePreview.copy(
                            loading = false,
                            errorKind = SpatialPortPreviewErrorKind.HubOffline,
                        ),
                    )
                }
                return@synchronized null
            }

            state.update { st -> applyPreviewState(st, basePreview) }
            val observationOrder = ++observationOrderSeq
            val waitForPriorCloses = snapshotPendingCloseDonesLocked()
            val dispatch = OpenDispatch(
                scope = scope,
                hubGen = hubGen,
                token = token,
                observationOrder = observationOrder,
                waitForPriorCloses = waitForPriorCloses,
                handle = handle,
                machineId = machineId,
                port = port,
                path = normalizedPath,
                secure = secure,
                listed = effectiveListed,
                title = effectiveTitle,
                needsWorkerIndex = listedMap == null,
                forceOpen = forceOpen,
                isFreshConfirmedGone = isFreshConfirmedGone,
                explicitListed = listed,
                explicitTitle = title?.takeIf(String::isNotBlank),
                cachedEntryTitle = cachedEntry?.title,
                capturedSessionsRef = ui.sessions,
                capturedRemovalsRef = ui.agentLifecycle.pendingRemovals,
            )
            val job = prepareOpenJobLocked(dispatch)
            openJob = job
            job
        }

        if (staleToClose != null) {
            closeAsync(staleToClose)
        }
        jobToStart?.start()
    }

    private fun prepareOpenJobLocked(dispatch: OpenDispatch): Job =
        dispatch.scope.launch(start = CoroutineStart.LAZY) {
            // P2-07: Strictly await completion of every previously retired opener's `wire.close()`
            // BEFORE entering `handle.open(...)`, mathematically enforcing `<= 1` bound forwarder!
            for (priorCloseDone in dispatch.waitForPriorCloses) {
                priorCloseDone.await()
            }
            // P2-06(R23): Revalidate BOTH machine eligibility AND `(sessions, pendingRemovals)` identity
            // AFTER the close barrier and immediately before `handle.open(...)` — recomputing `listed`
            // off-lock on any change so stale `listed=true` NEVER bypasses remote open verification!
            var resolvedListed = dispatch.listed
            var resolvedTitle = dispatch.title
            var needsRecompute = dispatch.needsWorkerIndex
            while (true) {
                var readyNow = false
                val snapToIndex = synchronized(runtime.hubStorageLock) {
                    if (runtime.lifecycleGen != dispatch.hubGen) return@launch
                    if (state.value.portPreview.activePreview?.previewToken != dispatch.token) return@launch
                    if (!SpatialPortPreviewModel.isMachineEligibleForPreview(
                            state.value.machineById[dispatch.machineId],
                        )
                    ) {
                        return@launch
                    }
                    val latest = state.value
                    val sessionsChanged = latest.sessions !== dispatch.capturedSessionsRef ||
                        latest.agentLifecycle.pendingRemovals !== dispatch.capturedRemovalsRef
                    if (!needsRecompute && !sessionsChanged) {
                        readyNow = true
                        null
                    } else {
                        Triple(latest.sessions, latest.agentLifecycle.pendingRemovals, latest.peekDiscoveredPortsIndex())
                    }
                }
                if (readyNow) break
                val (snapSessions, snapRemovals, peekedIndex) = snapToIndex ?: return@launch
                val resolvedIndex = peekedIndex ?: withContext(ioDispatcher) {
                    SpatialUiProjectionMemo.buildDiscoveredPortsIndex(snapSessions, snapRemovals)
                }
                val workerListedMap = resolvedIndex.listedPortMapByMachine[dispatch.machineId].orEmpty()
                val recomputedListed = if (dispatch.forceOpen || dispatch.isFreshConfirmedGone) {
                    false
                } else {
                    dispatch.port in workerListedMap
                }
                val recomputedTitle = dispatch.explicitTitle
                    ?: workerListedMap[dispatch.port]
                    ?: dispatch.cachedEntryTitle
                val committed = synchronized(runtime.hubStorageLock) {
                    if (runtime.lifecycleGen != dispatch.hubGen) return@launch
                    if (state.value.portPreview.activePreview?.previewToken != dispatch.token) return@launch
                    if (!SpatialPortPreviewModel.isMachineEligibleForPreview(
                            state.value.machineById[dispatch.machineId],
                        )
                    ) {
                        return@launch
                    }
                    val latest = state.value
                    if (latest.sessions === snapSessions && latest.agentLifecycle.pendingRemovals === snapRemovals) {
                        if (peekedIndex == null) {
                            latest.attachDiscoveredPortsIndex(SpatialDiscoveredPortsHolder(resolvedIndex))
                        }
                        resolvedListed = recomputedListed
                        resolvedTitle = recomputedTitle
                        true
                    } else {
                        false
                    }
                }
                if (committed) break
                needsRecompute = true
            }
            val result = try {
                val url = withContext(ioDispatcher) {
                    dispatch.handle.open(
                        machineId = dispatch.machineId,
                        port = dispatch.port,
                        path = dispatch.path,
                        secure = dispatch.secure,
                        listed = resolvedListed,
                    )
                }
                Result.success(url)
            } catch (cancelled: CancellationException) {
                throw cancelled
            } catch (t: Throwable) {
                Result.failure(t)
            }

            synchronized(runtime.hubStorageLock) {
                if (runtime.lifecycleGen != dispatch.hubGen) return@launch
                val currentActive = state.value.portPreview.activePreview ?: return@launch
                if (currentActive.previewToken != dispatch.token) return@launch
                // P1-06, P2-08, P1-01 & P1-03(R16): O(1) indexed membership, non-pending trust, AND online check before publishing localUrl.
                val latestMachine = state.value.machineById[dispatch.machineId]
                if (latestMachine == null || latestMachine.pending) {
                    val retired = retireOpenerIfMatchingLocked(dispatch.handle)
                    if (retired != null) {
                        closeAsyncOffLock(retired)
                    }
                    state.update { st -> st.copy(portPreview = st.portPreview.copy(activePreview = null)) }
                    return@launch
                }
                if (!latestMachine.online) {
                    // P2-04(R21) & P1-04(R22): Retire ONLY this exact preview's forwarding handle on terminal failure!
                    val retired = retireOpenerIfMatchingLocked(dispatch.handle)
                    if (retired != null) {
                        closeAsyncOffLock(retired)
                    }
                    state.update { st ->
                        st.copy(
                            portPreview = st.portPreview.copy(
                                activePreview = currentActive.copy(
                                    loading = false,
                                    localUrl = null,
                                    localPort = null,
                                    errorKind = SpatialPortPreviewErrorKind.MachineOffline,
                                    errorDetail = null,
                                ),
                            ),
                        )
                    }
                    return@launch
                }
                val key = SpatialPortPreviewModel.portKey(dispatch.machineId, dispatch.port)
                val now = clock()
                // P2-05 & P2-08: Compare request-dispatch order against latest committed order for this port!
                // A newer unlisted Open supersedes any older probe even if the older probe finished first,
                // while an older Open completing after a newer probe never overwrites the newer probe!
                val canUpdatePresence =
                    dispatch.observationOrder > (latestCommittedOrderByKey[key] ?: 0L)
                result.fold(
                    onSuccess = { rawLocalUrl ->
                        // P1-11(R18): Pin validated forwarded loopback URL strictly to `127.0.0.1:<localPort>`
                        // (the guaranteed-bound IPv4 forwarder listener) so WebView can never hit an unowned `[::1]` listener!
                        val pinned = SpatialPortPreviewModel.pinForwardedLoopbackToIpv4(rawLocalUrl)
                        if (pinned == null) {
                            // P2-04(R21) & P1-04(R22): Retire ONLY this exact preview's handle when URL validation fails!
                            val retired = retireOpenerIfMatchingLocked(dispatch.handle)
                            if (retired != null) {
                                closeAsyncOffLock(retired)
                            }
                            state.update { st ->
                                st.copy(
                                    portPreview = st.portPreview.copy(
                                        activePreview = currentActive.copy(
                                            loading = false,
                                            localUrl = null,
                                            localPort = null,
                                            errorKind = SpatialPortPreviewErrorKind.Failed,
                                            errorDetail = null,
                                        ),
                                    ),
                                )
                            }
                            return@fold
                        }
                        val (localUrl, localPort) = pinned
                        // P2-05 & P2-08: Only an unlisted/forced open (`!resolvedListed`) performed a remote
                        // `POST .../open` check, AND only commit presence if newer than the latest committed order!
                        if (!resolvedListed && canUpdatePresence) {
                            latestCommittedOrderByKey.remove(key)
                            latestCommittedOrderByKey[key] = dispatch.observationOrder
                            var boundedPresence: Map<String, SpatialPortPresenceEntry> = emptyMap()
                            state.update { st ->
                                boundedPresence = SpatialPortPreviewModel.putBoundedPresence(
                                    existing = st.portPreview.presenceByKey,
                                    key = key,
                                    entry = SpatialPortPresenceEntry(
                                        listening = true,
                                        title = resolvedTitle,
                                        checkedAtMs = now,
                                        confirmedGone = false,
                                    ),
                                    nowMs = now,
                                )
                                // P2-08: Clear contradicting custom probe feedback for THIS exact port (e.g. earlier
                                // negative probe(3000) finished before this newer successful open(3000)) without
                                // disturbing feedback for any other port on this machine!
                                val nextFeedback = if (st.portPreview.probeFeedbackByMachine[dispatch.machineId]?.port == dispatch.port) {
                                    st.portPreview.probeFeedbackByMachine - dispatch.machineId
                                } else {
                                    st.portPreview.probeFeedbackByMachine
                                }
                                st.copy(
                                    portPreview = st.portPreview.copy(
                                        activePreview = currentActive.copy(
                                            listed = resolvedListed,
                                            title = resolvedTitle ?: currentActive.title,
                                            localUrl = localUrl,
                                            localPort = localPort,
                                            loading = false,
                                            errorKind = null,
                                            errorDetail = null,
                                        ),
                                        presenceByKey = boundedPresence,
                                        confirmedGoneExpiriesByMachine = SpatialPortPreviewModel.buildConfirmedGoneExpiriesByMachine(
                                            presenceByKey = boundedPresence,
                                            nowMs = now,
                                        ),
                                        probeFeedbackByMachine = nextFeedback,
                                    ),
                                )
                            }
                            prunePresenceVersionsLocked(boundedPresence.keys)
                        } else {
                            state.update { st ->
                                st.copy(
                                    portPreview = st.portPreview.copy(
                                        activePreview = currentActive.copy(
                                            listed = resolvedListed,
                                            title = resolvedTitle ?: currentActive.title,
                                            localUrl = localUrl,
                                            localPort = localPort,
                                            loading = false,
                                            errorKind = null,
                                            errorDetail = null,
                                        ),
                                    ),
                                )
                            }
                        }
                    },
                    onFailure = { err ->
                        // P2-04(R21) & P1-04(R22): Retire ONLY this exact preview's forwarding handle on terminal failure!
                        val retired = retireOpenerIfMatchingLocked(dispatch.handle)
                        if (retired != null) {
                            closeAsyncOffLock(retired)
                        }
                        val (kind, detail) = SpatialPortPreviewModel.classifyOpenError(err)
                        val recordGone = kind == SpatialPortPreviewErrorKind.PortGone && canUpdatePresence
                        if (recordGone) {
                            latestCommittedOrderByKey.remove(key)
                            latestCommittedOrderByKey[key] = dispatch.observationOrder
                        }
                        var boundedPresence: Map<String, SpatialPortPresenceEntry>? = null
                        state.update { st ->
                            val nextPresence = if (recordGone) {
                                SpatialPortPreviewModel.putBoundedPresence(
                                    existing = st.portPreview.presenceByKey,
                                    key = key,
                                    entry = SpatialPortPresenceEntry(
                                        listening = false,
                                        title = null,
                                        checkedAtMs = now,
                                        confirmedGone = true,
                                    ),
                                    nowMs = now,
                                ).also { boundedPresence = it }
                            } else {
                                st.portPreview.presenceByKey
                            }
                            // P2-05 & P2-09: Drop contradicting custom probe feedback for the same port on definitive PortGone.
                            val nextFeedback = if (recordGone &&
                                st.portPreview.probeFeedbackByMachine[dispatch.machineId]?.port == dispatch.port
                            ) {
                                st.portPreview.probeFeedbackByMachine - dispatch.machineId
                            } else {
                                st.portPreview.probeFeedbackByMachine
                            }
                            st.copy(
                                portPreview = st.portPreview.copy(
                                    activePreview = currentActive.copy(
                                        loading = false,
                                        localUrl = null,
                                        localPort = null,
                                        errorKind = kind,
                                        errorDetail = detail,
                                    ),
                                    presenceByKey = nextPresence,
                                    confirmedGoneExpiriesByMachine = if (recordGone) {
                                        SpatialPortPreviewModel.buildConfirmedGoneExpiriesByMachine(
                                            presenceByKey = nextPresence,
                                            nowMs = now,
                                        )
                                    } else {
                                        st.portPreview.confirmedGoneExpiriesByMachine
                                    },
                                    probeFeedbackByMachine = nextFeedback,
                                ),
                            )
                        }
                        boundedPresence?.let { prunePresenceVersionsLocked(it.keys) }
                    },
                )
            }
        }

    fun reloadActivePreview(expectedHubGen: Long? = null, expectedPreviewToken: Long? = null) {
        val retryTarget = synchronized(runtime.hubStorageLock) {
            if (expectedHubGen != null && expectedHubGen != runtime.lifecycleGen) return
            val active = state.value.portPreview.activePreview ?: return
            // P2-08(R26): Validate rendered preview token in the very first synchronized block so a
            // delayed reload/retry callback from preview A can never touch replacement preview B!
            if (expectedPreviewToken != null && active.previewToken != expectedPreviewToken) return
            // P1-06, P2-08, P1-01 & P1-03(R16): O(1) indexed lookup before reloading active preview.
            val machine = state.value.machineById[active.machineId]
            if (machine == null || machine.pending) {
                val retired = retireActiveOpenerLocked()
                if (retired != null) {
                    closeAsyncOffLock(retired)
                }
                state.update { st -> st.copy(portPreview = st.portPreview.copy(activePreview = null)) }
                return
            }
            if (!machine.online) {
                val retired = retireActiveOpenerLocked()
                if (retired != null) {
                    closeAsyncOffLock(retired)
                }
                state.update { st ->
                    val cur = st.portPreview.activePreview ?: return@update st
                    st.copy(
                        portPreview = st.portPreview.copy(
                            activePreview = cur.copy(
                                loading = false,
                                localUrl = null,
                                localPort = null,
                                errorKind = SpatialPortPreviewErrorKind.MachineOffline,
                                errorDetail = null,
                            ),
                        ),
                    )
                }
                return
            }
            if (active.errorKind != null || (active.localUrl == null && !active.isDemoPreview)) {
                active
            } else {
                state.update { st ->
                    val cur = st.portPreview.activePreview ?: return@update st
                    st.copy(
                        portPreview = st.portPreview.copy(
                            activePreview = cur.copy(
                                reloadNonce = cur.reloadNonce + 1,
                                errorKind = null,
                                errorDetail = null,
                            ),
                        ),
                    )
                }
                null
            }
        }
        if (retryTarget != null) {
            openPortPreview(
                machineId = retryTarget.machineId,
                port = retryTarget.remotePort,
                path = retryTarget.path,
                secure = retryTarget.secure,
                listed = false,
                title = retryTarget.title,
                forceOpen = true,
                forcedRecheckAttempted = true,
                requestFocusScroll = false,
                expectedHubGen = expectedHubGen,
                expectedPreviewToken = retryTarget.previewToken,
            )
        }
    }

    fun closeActivePreview(expectedHubGen: Long? = null, expectedPreviewToken: Long? = null) {
        val staleToClose = synchronized(runtime.hubStorageLock) {
            val hubGen = runtime.lifecycleGen
            if (expectedHubGen != null && expectedHubGen != hubGen) return
            // P2-07(R27): Validate rendered preview token before mutating `previewTokenSeq` or closing!
            if (expectedPreviewToken != null && state.value.portPreview.activePreview?.previewToken != expectedPreviewToken) return
            previewTokenSeq += 1L
            openJob?.cancel()
            openJob = null
            // P2-07: Retire the active PortForwarder listeners/acceptors when closing the preview
            // so sockets and threads stay strictly bounded to <= 1 active preview!
            val detached = retireActiveOpenerLocked()
            if (state.value.portPreview.activePreview != null) {
                state.update { st ->
                    st.copy(portPreview = st.portPreview.copy(activePreview = null))
                }
            }
            detached
        }
        if (staleToClose != null) {
            closeAsync(staleToClose)
        }
    }

    fun probePort(
        machineId: String,
        port: Int,
        force: Boolean = false,
        recordMachineFeedback: Boolean = false,
        expectedHubGen: Long? = null,
        allowOfflineFeedback: Boolean = true,
        expectedConfigEpoch: Long? = null,
    ) {
        val jobToStart: Job? = synchronized(runtime.hubStorageLock) {
            val hubGen = runtime.lifecycleGen
            if (expectedHubGen != null && expectedHubGen != hubGen) return
            // P1-04(R38): Reject custom probe if the target machine rotated across separate lock acquisitions!
            if (expectedConfigEpoch != null && expectedConfigEpoch != effectiveCustomConfigEpochLocked(machineId)) return
            if (machineId.isBlank() || port !in 1..65535) return
            val ui = state.value
            val key = SpatialPortPreviewModel.portKey(machineId, port)
            if (key in ui.portPreview.probingKeys) return
            val existing = ui.portPreview.presenceByKey[key]
            val now = clock()
            if (!force && existing != null && SpatialPortPreviewModel.isPresenceFresh(existing, now)) return

            // P1-06, P1-01 & P1-03(R16): O(1) indexed authoritative non-pending machine lookup before probing.
            val machine = ui.machineById[machineId] ?: return
            if (machine.pending) return
            if (!machine.online) {
                if (recordMachineFeedback && allowOfflineFeedback) {
                    bumpActiveFeedbackSeqLocked(machineId)
                    state.update { st ->
                        st.copy(
                            portPreview = st.portPreview.copy(
                                probeFeedbackByMachine = SpatialPortPreviewModel.putBoundedMachineEntry(
                                    st.portPreview.probeFeedbackByMachine,
                                    machineId,
                                    SpatialPortProbeFeedback(
                                        port = port,
                                        listening = false,
                                        errorKind = SpatialPortPreviewErrorKind.MachineOffline,
                                    ),
                                ).first,
                            ),
                        )
                    }
                }
                return
            }

            if (ui.workspaceMode == WorkspaceMode.Demo && wireOverride == null && openerFactoryForTest == null) {
                // P1-04(R17): Enforce the exact same O(1) exact-hit peek & dual 64-session/64-port sync
                // budget in Demo mode so a cold oversized session snapshot warms off-main-thread on `ioDispatcher`!
                val peeked = ui.peekListedPortMapForMachine(machineId)
                val syncListedMap = when {
                    peeked != null -> peeked
                    SpatialPortPreviewModel.isWithinSyncIndexBudget(ui.sessions) ->
                        ui.listedPortMapByMachine[machineId].orEmpty()
                    else -> null
                }
                if (syncListedMap != null) {
                    val isListening = port in syncListedMap || port == 3000
                    val title = syncListedMap[port]
                        ?: if (port == 3000) demoDefaultAppTitleProvider().takeIf(String::isNotBlank) else null
                    if (recordMachineFeedback) {
                        bumpActiveFeedbackSeqLocked(machineId)
                    }
                    latestCommittedOrderByKey.remove(key)
                    latestCommittedOrderByKey[key] = ++observationOrderSeq
                    var boundedPresence: Map<String, SpatialPortPresenceEntry> = emptyMap()
                    state.update { st ->
                        val prevEntry = st.portPreview.presenceByKey[key]
                        val keepConfirmedGone = !isListening &&
                            prevEntry != null &&
                            prevEntry.confirmedGone &&
                            SpatialPortPreviewModel.isPresenceFresh(prevEntry, now)
                        val nextFeedback = if (recordMachineFeedback) {
                            SpatialPortPreviewModel.putBoundedMachineEntry(
                                st.portPreview.probeFeedbackByMachine,
                                machineId,
                                SpatialPortProbeFeedback(
                                    port = port,
                                    listening = isListening,
                                    title = title,
                                ),
                            ).first
                        } else {
                            st.portPreview.probeFeedbackByMachine
                        }
                        boundedPresence = SpatialPortPreviewModel.putBoundedPresence(
                            existing = st.portPreview.presenceByKey,
                            key = key,
                            entry = SpatialPortPresenceEntry(
                                listening = isListening,
                                title = title,
                                checkedAtMs = now,
                                confirmedGone = keepConfirmedGone,
                            ),
                            nowMs = now,
                        )
                        st.copy(
                            portPreview = st.portPreview.copy(
                                presenceByKey = boundedPresence,
                                confirmedGoneExpiriesByMachine = SpatialPortPreviewModel.buildConfirmedGoneExpiriesByMachine(
                                    presenceByKey = boundedPresence,
                                    nowMs = now,
                                ),
                                probeFeedbackByMachine = nextFeedback,
                            ),
                        )
                    }
                    prunePresenceVersionsLocked(boundedPresence.keys)
                    return@synchronized null
                }
                val demoScope = runtime.hubCoroutineScope ?: return
                val evictedDemoProbeKeys = enforceProbeAdmissionBudgetLocked(
                    machineId = machineId,
                    incomingKey = key,
                    recordMachineFeedback = recordMachineFeedback,
                )
                val opId = ++probeOpSeq
                val observationOrder = ++observationOrderSeq
                val fbSeq = if (recordMachineFeedback) {
                    val next = ++feedbackSeq
                    latestFeedbackSeqByMachine[machineId] = next
                    registerActiveFeedbackProbeLocked(machineId, key, opId)
                    next
                } else {
                    null
                }
                activeProbeOpByKey[key] = opId
                state.update { st ->
                    st.copy(
                        portPreview = st.portPreview.copy(
                            probingKeys = (st.portPreview.probingKeys - evictedDemoProbeKeys) + key,
                        ),
                    )
                }
                val job = demoScope.launch(start = CoroutineStart.LAZY) {
                    try {
                        // P1-07(R18): Fence oversized Demo probe by `(sessions, pendingRemovals)` identity and
                        // recompute off-main-thread on concurrent change so observations from superseded sessions
                        // are NEVER published!
                        while (true) {
                            val (curSessions, curRemovals) = synchronized(runtime.hubStorageLock) {
                                if (runtime.lifecycleGen != hubGen || activeProbeOpByKey[key] != opId) return@launch
                                state.value.sessions to state.value.agentLifecycle.pendingRemovals
                            }
                            val builtHolder = withContext(ioDispatcher) {
                                SpatialDiscoveredPortsHolder.of(curSessions, curRemovals)
                            }
                            val done = synchronized(runtime.hubStorageLock) {
                                if (runtime.lifecycleGen != hubGen) return@launch
                                if (activeProbeOpByKey[key] != opId) return@launch
                                val latest = state.value
                                if (latest.sessions !== curSessions ||
                                    latest.agentLifecycle.pendingRemovals !== curRemovals
                                ) {
                                    false
                                } else {
                                    activeProbeOpByKey.remove(key)
                                    probeJobsByKey.remove(key)
                                    if (fbSeq != null) unregisterActiveFeedbackProbeLocked(machineId, key, opId)
                                    val latestMachine = latest.machineById[machineId]
                                    if (!SpatialPortPreviewModel.isMachineEligibleForPreview(latestMachine)) {
                                        state.update { st ->
                                            st.copy(portPreview = st.portPreview.copy(probingKeys = st.portPreview.probingKeys - key))
                                        }
                                        pruneFeedbackSeqsLocked()
                                        return@launch
                                    }
                                    if (observationOrder <= (latestCommittedOrderByKey[key] ?: 0L)) {
                                        state.update { st ->
                                            st.copy(portPreview = st.portPreview.copy(probingKeys = st.portPreview.probingKeys - key))
                                        }
                                        pruneFeedbackSeqsLocked()
                                        return@launch
                                    }
                                    val workerListedMap = builtHolder.index?.listedPortMapByMachine?.get(machineId).orEmpty()
                                    val isListening = port in workerListedMap || port == 3000
                                    val title = workerListedMap[port]
                                        ?: if (port == 3000) demoDefaultAppTitleProvider().takeIf(String::isNotBlank) else null
                                    val commitNow = clock()
                                    latestCommittedOrderByKey.remove(key)
                                    latestCommittedOrderByKey[key] = observationOrder
                                    val canWriteFeedback = recordMachineFeedback &&
                                        canCommitFeedbackSeqLocked(machineId, fbSeq)
                                    var boundedPresence: Map<String, SpatialPortPresenceEntry> = emptyMap()
                                    state.update { st ->
                                        val prevEntry = st.portPreview.presenceByKey[key]
                                        val keepConfirmedGone = !isListening &&
                                            prevEntry != null &&
                                            prevEntry.confirmedGone &&
                                            SpatialPortPreviewModel.isPresenceFresh(prevEntry, commitNow)
                                        val nextFeedback = if (canWriteFeedback) {
                                            SpatialPortPreviewModel.putBoundedMachineEntry(
                                                existing = st.portPreview.probeFeedbackByMachine,
                                                machineId = machineId,
                                                value = SpatialPortProbeFeedback(
                                                    port = port,
                                                    listening = isListening,
                                                    title = title,
                                                ),
                                            ).first
                                        } else {
                                            st.portPreview.probeFeedbackByMachine
                                        }
                                        boundedPresence = SpatialPortPreviewModel.putBoundedPresence(
                                            existing = st.portPreview.presenceByKey,
                                            key = key,
                                            entry = SpatialPortPresenceEntry(
                                                listening = isListening,
                                                title = title,
                                                checkedAtMs = commitNow,
                                                confirmedGone = keepConfirmedGone,
                                            ),
                                            nowMs = commitNow,
                                        )
                                        st.copy(
                                            discoveredPortsHolder = builtHolder,
                                            portPreview = st.portPreview.copy(
                                                probingKeys = st.portPreview.probingKeys - key,
                                                presenceByKey = boundedPresence,
                                                confirmedGoneExpiriesByMachine = SpatialPortPreviewModel.buildConfirmedGoneExpiriesByMachine(
                                                    presenceByKey = boundedPresence,
                                                    nowMs = commitNow,
                                                ),
                                                probeFeedbackByMachine = nextFeedback,
                                            ),
                                        )
                                    }
                                    prunePresenceVersionsLocked(boundedPresence.keys)
                                    pruneFeedbackSeqsLocked()
                                    true
                                }
                            }
                            if (done) break
                        }
                    } finally {
                        withContext(NonCancellable) {
                            synchronized(runtime.hubStorageLock) {
                                if (runtime.lifecycleGen == hubGen) {
                                    if (fbSeq != null) unregisterActiveFeedbackProbeLocked(machineId, key, opId)
                                    if (activeProbeOpByKey[key] == opId) {
                                        activeProbeOpByKey.remove(key)
                                        probeJobsByKey.remove(key)
                                        state.update { st ->
                                            st.copy(portPreview = st.portPreview.copy(probingKeys = st.portPreview.probingKeys - key))
                                        }
                                    }
                                    pruneFeedbackSeqsLocked()
                                }
                            }
                        }
                    }
                }
                probeJobsByKey[key]?.cancel()
                probeJobsByKey[key] = job
                return@synchronized job
            }

            if (!SpatialPortPreviewModel.isPreviewAvailable(ui.workspaceMode)) return
            val probeCall = resolveProbeInvokerLocked(hubGen) ?: return
            val scope = runtime.hubCoroutineScope ?: return
            val evictedLiveProbeKeys = enforceProbeAdmissionBudgetLocked(
                machineId = machineId,
                incomingKey = key,
                recordMachineFeedback = recordMachineFeedback,
            )
            val opId = ++probeOpSeq
            val observationOrder = ++observationOrderSeq
            val fbSeq = if (recordMachineFeedback) {
                val next = ++feedbackSeq
                latestFeedbackSeqByMachine[machineId] = next
                registerActiveFeedbackProbeLocked(machineId, key, opId)
                next
            } else {
                null
            }
            activeProbeOpByKey[key] = opId
            state.update { st ->
                st.copy(
                    portPreview = st.portPreview.copy(
                        probingKeys = (st.portPreview.probingKeys - evictedLiveProbeKeys) + key,
                    ),
                )
            }
            val dispatch = ProbeDispatch(
                scope = scope,
                hubGen = hubGen,
                opId = opId,
                observationOrder = observationOrder,
                feedbackSeq = fbSeq,
                probeCall = probeCall,
                machineId = machineId,
                port = port,
                key = key,
                recordMachineFeedback = recordMachineFeedback,
            )
            val job = prepareProbeJobLocked(dispatch)
            probeJobsByKey[key]?.cancel()
            probeJobsByKey[key] = job
            job
        }

        jobToStart?.start()
    }

    private fun prepareProbeJobLocked(dispatch: ProbeDispatch): Job =
        dispatch.scope.launch(start = CoroutineStart.LAZY) {
            try {
            val preWireEligible = synchronized(runtime.hubStorageLock) {
                runtime.lifecycleGen == dispatch.hubGen &&
                    activeProbeOpByKey[dispatch.key] == dispatch.opId &&
                    SpatialPortPreviewModel.isMachineEligibleForPreview(
                        state.value.machineById[dispatch.machineId],
                    )
            }
            if (!preWireEligible) {
                synchronized(runtime.hubStorageLock) {
                    if (runtime.lifecycleGen == dispatch.hubGen && activeProbeOpByKey[dispatch.key] == dispatch.opId) {
                        activeProbeOpByKey.remove(dispatch.key)
                        probeJobsByKey.remove(dispatch.key)
                        if (dispatch.feedbackSeq != null) unregisterActiveFeedbackProbeLocked(dispatch.machineId, dispatch.key, dispatch.opId)
                        state.update { st ->
                            st.copy(portPreview = st.portPreview.copy(probingKeys = st.portPreview.probingKeys - dispatch.key))
                        }
                        pruneFeedbackSeqsLocked()
                    }
                }
                return@launch
            }
            val result = try {
                Result.success(withContext(ioDispatcher) { dispatch.probeCall(dispatch.machineId, dispatch.port) })
            } catch (cancelled: CancellationException) {
                throw cancelled
            } catch (t: Throwable) {
                Result.failure(t)
            }
            synchronized(runtime.hubStorageLock) {
                if (runtime.lifecycleGen != dispatch.hubGen) return@launch
                if (activeProbeOpByKey[dispatch.key] != dispatch.opId) return@launch
                activeProbeOpByKey.remove(dispatch.key)
                probeJobsByKey.remove(dispatch.key)
                if (dispatch.feedbackSeq != null) unregisterActiveFeedbackProbeLocked(dispatch.machineId, dispatch.key, dispatch.opId)
                // P1-06, P2-09, P2-06, P1-01 & P1-03(R16): O(1) indexed lookup before committing probe result.
                val latestMachine = state.value.machineById[dispatch.machineId]
                if (!SpatialPortPreviewModel.isMachineEligibleForPreview(latestMachine)) {
                    state.update { st ->
                        st.copy(portPreview = st.portPreview.copy(probingKeys = st.portPreview.probingKeys - dispatch.key))
                    }
                    pruneFeedbackSeqsLocked()
                    return@launch
                }
                val now = clock()
                // P2-05, P2-08 & P2-R3-01: If a newer open or probe already committed for this port,
                // suppress BOTH presenceByKey AND probeFeedbackByMachine (for both success and failure).
                val supersededByNewerObservation =
                    dispatch.observationOrder <= (latestCommittedOrderByKey[dispatch.key] ?: 0L)
                if (supersededByNewerObservation) {
                    state.update { st ->
                        st.copy(portPreview = st.portPreview.copy(probingKeys = st.portPreview.probingKeys - dispatch.key))
                    }
                    prunePresenceVersionsLocked(state.value.portPreview.presenceByKey.keys)
                    pruneFeedbackSeqsLocked()
                    return@launch
                }
                val canWriteFeedback = dispatch.recordMachineFeedback &&
                    canCommitFeedbackSeqLocked(dispatch.machineId, dispatch.feedbackSeq)
                result.fold(
                    onSuccess = { probe ->
                        latestCommittedOrderByKey.remove(dispatch.key)
                        latestCommittedOrderByKey[dispatch.key] = dispatch.observationOrder
                        var boundedPresence: Map<String, SpatialPortPresenceEntry> = emptyMap()
                        state.update { st ->
                            // P2-R5-07: Preserve a fresh confirmedGone indication when a subsequent probe
                            // confirms the port is still not listening.
                            val prevEntry = st.portPreview.presenceByKey[dispatch.key]
                            val keepConfirmedGone = !probe.listening &&
                                prevEntry != null &&
                                prevEntry.confirmedGone &&
                                SpatialPortPreviewModel.isPresenceFresh(prevEntry, now)
                            val nextFeedback = if (canWriteFeedback) {
                                SpatialPortPreviewModel.putBoundedMachineEntry(
                                    st.portPreview.probeFeedbackByMachine,
                                    dispatch.machineId,
                                    SpatialPortProbeFeedback(
                                        port = dispatch.port,
                                        listening = probe.listening,
                                        title = probe.title,
                                    ),
                                ).first
                            } else {
                                st.portPreview.probeFeedbackByMachine
                            }
                            boundedPresence = SpatialPortPreviewModel.putBoundedPresence(
                                existing = st.portPreview.presenceByKey,
                                key = dispatch.key,
                                entry = SpatialPortPresenceEntry(
                                    listening = probe.listening,
                                    title = probe.title,
                                    checkedAtMs = now,
                                    confirmedGone = keepConfirmedGone,
                                ),
                                nowMs = now,
                            )
                            st.copy(
                                portPreview = st.portPreview.copy(
                                    probingKeys = st.portPreview.probingKeys - dispatch.key,
                                    presenceByKey = boundedPresence,
                                    confirmedGoneExpiriesByMachine = SpatialPortPreviewModel.buildConfirmedGoneExpiriesByMachine(
                                        presenceByKey = boundedPresence,
                                        nowMs = now,
                                    ),
                                    probeFeedbackByMachine = nextFeedback,
                                ),
                            )
                        }
                        prunePresenceVersionsLocked(boundedPresence.keys)
                        pruneFeedbackSeqsLocked()
                    },
                    onFailure = { err ->
                        // P1-04(R22): Independent port probes MUST NEVER retire the active preview opener!
                        val (kind, detail) = SpatialPortPreviewModel.classifyOpenError(err)
                        state.update { st ->
                            val nextFeedback = if (canWriteFeedback) {
                                SpatialPortPreviewModel.putBoundedMachineEntry(
                                    st.portPreview.probeFeedbackByMachine,
                                    dispatch.machineId,
                                    SpatialPortProbeFeedback(
                                        port = dispatch.port,
                                        listening = false,
                                        errorKind = kind,
                                        errorDetail = detail,
                                    ),
                                ).first
                            } else {
                                st.portPreview.probeFeedbackByMachine
                            }
                            st.copy(
                                portPreview = st.portPreview.copy(
                                    probingKeys = st.portPreview.probingKeys - dispatch.key,
                                    probeFeedbackByMachine = nextFeedback,
                                ),
                            )
                        }
                        prunePresenceVersionsLocked(state.value.portPreview.presenceByKey.keys)
                        pruneFeedbackSeqsLocked()
                    },
                )
            }
            } finally {
                withContext(NonCancellable) {
                    synchronized(runtime.hubStorageLock) {
                        if (runtime.lifecycleGen == dispatch.hubGen) {
                            if (dispatch.feedbackSeq != null) unregisterActiveFeedbackProbeLocked(dispatch.machineId, dispatch.key, dispatch.opId)
                            if (activeProbeOpByKey[dispatch.key] == dispatch.opId) {
                                activeProbeOpByKey.remove(dispatch.key)
                                probeJobsByKey.remove(dispatch.key)
                                state.update { st ->
                                    st.copy(portPreview = st.portPreview.copy(probingKeys = st.portPreview.probingKeys - dispatch.key))
                                }
                            }
                            pruneFeedbackSeqsLocked()
                        }
                    }
                }
            }
        }

    /**
     * Retires the active live preview opener and surfaces [SpatialPortPreviewErrorKind.Unsupported]
     * when the headset WebView cannot provide an isolated browsing profile (`P1-03(R20)`).
     */
    fun reportActivePreviewIsolationUnsupported(previewToken: Long, expectedHubGen: Long? = null) {
        val staleToClose: Closeable? = synchronized(runtime.hubStorageLock) {
            if (expectedHubGen != null && expectedHubGen != runtime.lifecycleGen) return
            val active = state.value.portPreview.activePreview ?: return
            if (active.previewToken != previewToken || active.isDemoPreview) return
            openJob?.cancel()
            openJob = null
            val detached = retireActiveOpenerLocked()
            state.update { st ->
                st.copy(
                    portPreview = st.portPreview.copy(
                        activePreview = active.copy(
                            loading = false,
                            localUrl = null,
                            localPort = null,
                            errorKind = SpatialPortPreviewErrorKind.Unsupported,
                            errorDetail = null,
                        ),
                    ),
                )
            }
            detached
        }
        if (staleToClose != null) {
            closeAsync(staleToClose)
        }
    }

    /**
     * Reports a WebView load error on an active forwarded preview (`P2-10`):
     * - If the port was opened as a listed port and has not yet been force-rechecked, automatically runs
     *   ONE forced `POST .../open` recheck per `docs/operations/ports.md` (propagating `PortGone` if 404).
     * - Otherwise clears `localUrl` and surfaces the error so Retry performs a fresh forced open.
     */
    fun reportActivePreviewWebError(previewToken: Long, detail: String?, expectedHubGen: Long? = null) {
        var staleToClose: Closeable? = null
        val recheckTarget: SpatialActivePortPreview? = synchronized(runtime.hubStorageLock) {
            if (expectedHubGen != null && expectedHubGen != runtime.lifecycleGen) return
            val active = state.value.portPreview.activePreview ?: return
            if (active.previewToken != previewToken) return
            if (!active.isDemoPreview && active.listed && !active.forcedRecheckAttempted) {
                active
            } else {
                // P2-04(R21): Retire forwarding resources when terminal WebView error clears localUrl!
                staleToClose = retireActiveOpenerLocked()
                state.update { st ->
                    st.copy(
                        portPreview = st.portPreview.copy(
                            activePreview = active.copy(
                                loading = false,
                                localUrl = null,
                                localPort = null,
                                errorKind = SpatialPortPreviewErrorKind.Failed,
                                errorDetail = SpatialPortPreviewModel.sanitizeWebErrorDetail(detail),
                            ),
                        ),
                    )
                }
                null
            }
        }
        if (staleToClose != null) {
            closeAsync(staleToClose)
        }
        if (recheckTarget != null) {
            openPortPreview(
                machineId = recheckTarget.machineId,
                port = recheckTarget.remotePort,
                path = recheckTarget.path,
                secure = recheckTarget.secure,
                listed = false,
                title = recheckTarget.title,
                forceOpen = true,
                forcedRecheckAttempted = true,
                requestFocusScroll = false,
                expectedHubGen = expectedHubGen,
                expectedPreviewToken = recheckTarget.previewToken,
            )
        }
    }

    /**
     * Resolves or creates a per-preview [ManagedPortOpenerHandle] (`P2-07`):
     * - Reuses the active handle ONLY when targeting the exact same `(machineId, port)` on the same hub/connection.
     * - Retires any prior handle for a different `(machineId, port)` and returns its immediate closeable
     *   for the caller to close OFF-LOCK via [closeAsync], bounding live sockets/acceptors to `<= 1`!
     */
    private fun resolveOrCreatePreviewHandleLocked(
        hubGen: Long,
        target: Pair<String, Int>,
    ): Pair<ManagedPortOpenerHandle?, Closeable?> {
        val factory = openerFactoryForTest
        if (factory != null) {
            val existing = activeOpenerHandle
            if (existing != null && activeOpenerHubGen == hubGen && activeOpenerTarget == target) {
                return existing to null
            }
            val staleClose = retireHandleLocked(existing)
            val wire = factory()
            val created = ManagedPortOpenerHandle(wire, ::closeAsync)
            activeOpenerHandle = created
            activeOpenerWireIdentity = wire
            activeOpenerConnection = null
            activeOpenerTarget = target
            activeOpenerHubGen = hubGen
            return created to staleClose
        }
        val overrideWire = wireOverride
        if (overrideWire != null) {
            val existing = activeOpenerHandle
            if (existing != null &&
                activeOpenerHubGen == hubGen &&
                activeOpenerWireIdentity === overrideWire
            ) {
                activeOpenerTarget = target
                return existing to null
            }
            val staleClose = retireHandleLocked(existing)
            val created = ManagedPortOpenerHandle(overrideWire, ::closeAsync)
            activeOpenerHandle = created
            activeOpenerWireIdentity = overrideWire
            activeOpenerConnection = null
            activeOpenerTarget = target
            activeOpenerHubGen = hubGen
            return created to staleClose
        }
        if (runtime.terminalHttpIncompatible) return null to null
        val connection = runtime.activeLiveConnection ?: return null to null
        val existing = activeOpenerHandle
        if (existing != null &&
            activeOpenerHubGen == hubGen &&
            activeOpenerConnection === connection &&
            activeOpenerTarget == target
        ) {
            return existing to null
        }
        val staleClose = retireHandleLocked(existing)
        val liveWire = LiveSpatialPortPreviewWire(HubPortOpener(connection))
        val created = ManagedPortOpenerHandle(liveWire, ::closeAsync)
        activeOpenerHandle = created
        activeOpenerConnection = connection
        activeOpenerWireIdentity = liveWire
        activeOpenerTarget = target
        activeOpenerHubGen = hubGen
        return created to staleClose
    }

    /**
     * Resolves a lightweight probe invoker (`P2-07`):
     * - Production live connections use stateless [LiveSpatialPortProbeWire] without creating a [PortForwarder].
     * - Single-fake tests (`wireOverride`) share [activeOpenerHandle] so concurrent open+probe teardown drains cleanly.
     */
    private fun resolveProbeInvokerLocked(hubGen: Long): (suspend (String, Int) -> PortProbe)? {
        val overrideWire = wireOverride
        if (overrideWire != null) {
            val existing = activeOpenerHandle
            val handle = if (existing != null && activeOpenerHubGen == hubGen && activeOpenerWireIdentity === overrideWire) {
                existing
            } else {
                val staleClose = retireHandleLocked(existing)
                val created = ManagedPortOpenerHandle(overrideWire, ::closeAsync)
                activeOpenerHandle = created
                activeOpenerWireIdentity = overrideWire
                activeOpenerConnection = null
                activeOpenerTarget = null
                activeOpenerHubGen = hubGen
                if (staleClose != null) closeAsyncOffLock(staleClose)
                created
            }
            return { mid, port -> handle.probe(mid, port) }
        }
        val factory = openerFactoryForTest
        if (factory != null) {
            val existing = activeOpenerHandle
            if (existing != null && activeOpenerHubGen == hubGen) {
                return { mid, port -> existing.probe(mid, port) }
            }
            val probeWire = factory()
            return { mid, port ->
                try {
                    probeWire.probe(mid, port)
                } finally {
                    closeAsyncOffLock(probeWire)
                }
            }
        }
        if (runtime.terminalHttpIncompatible) return null
        val connection = runtime.activeLiveConnection ?: return null
        val probeClient = LiveSpatialPortProbeWire(connection)
        return { mid, port -> probeClient.probe(mid, port) }
    }

    private fun closeAsyncOffLock(closeable: Closeable?) {
        if (closeable == null) return
        if (Thread.holdsLock(runtime.hubStorageLock)) {
            closeExecutor.execute { closeAsync(closeable) }
        } else {
            closeAsync(closeable)
        }
    }

    internal fun closeAsync(closeable: Closeable?) {
        if (closeable == null) return
        val testCloser = closeDispatcherForTest
        if (testCloser != null) {
            testCloser(closeable)
            return
        }
        closeExecutor.execute { val _ = runCatching { closeable.close() } }
    }

    internal suspend fun awaitPendingClosesForTest() {
        val pending = synchronized(runtime.hubStorageLock) { snapshotPendingCloseDonesLocked() }
        for (done in pending) {
            done.await()
        }
    }

    internal suspend fun awaitActiveJobsForTest() {
        val jobs = synchronized(runtime.hubStorageLock) {
            buildList {
                openJob?.let(::add)
                addAll(probeJobsByKey.values)
            }
        }
        jobs.forEach { it.join() }
    }

    /** Internal dispatch holders kept as ordinary private classes with redacted diagnostic representation (`P2-05(R20)`). */
    private class OpenDispatch(
        val scope: CoroutineScope,
        val hubGen: Long,
        val token: Long,
        val observationOrder: Long,
        val waitForPriorCloses: List<CompletableDeferred<Unit>>,
        val handle: ManagedPortOpenerHandle,
        val machineId: String,
        val port: Int,
        val path: String,
        val secure: Boolean,
        val listed: Boolean,
        val title: String?,
        val needsWorkerIndex: Boolean = false,
        val forceOpen: Boolean = false,
        val isFreshConfirmedGone: Boolean = false,
        val explicitListed: Boolean = false,
        val explicitTitle: String? = null,
        val cachedEntryTitle: String? = null,
        val capturedSessionsRef: List<Session> = emptyList(),
        val capturedRemovalsRef: Set<SessionKey> = emptySet(),
    ) {
        override fun toString(): String =
            "OpenDispatch(hubGen=$hubGen, token=$token, port=$port, secure=$secure, machineId=<redacted>, path=<redacted>, title=<redacted>)"
    }

    private class ProbeDispatch(
        val scope: CoroutineScope,
        val hubGen: Long,
        val opId: Long,
        val observationOrder: Long,
        val feedbackSeq: Long?,
        val probeCall: suspend (String, Int) -> PortProbe,
        val machineId: String,
        val port: Int,
        val key: String,
        val recordMachineFeedback: Boolean,
    ) {
        override fun toString(): String =
            "ProbeDispatch(hubGen=$hubGen, opId=$opId, port=$port, recordFeedback=$recordMachineFeedback, machineId=<redacted>)"
    }

    private companion object {
        const val MAX_ACTIVE_PROBES = SpatialPortPreviewModel.PRESENCE_CACHE_MAX_ENTRIES

        // P2-07: Single dedicated daemon executor bounds opener-teardown threads to <= 1 even under rapid replacement.
        val closeExecutor: ExecutorService = Executors.newSingleThreadExecutor { runnable ->
            Thread(runnable, "spacepro-port-forwarder-close").apply { isDaemon = true }
        }
    }
}
