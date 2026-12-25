package persona.spacepro.state

import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineDispatcher
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.CoroutineStart
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.NonCancellable
import kotlinx.coroutines.awaitCancellation
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.delay
import kotlinx.coroutines.ensureActive
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.isActive
import kotlinx.coroutines.launch
import kotlinx.coroutines.suspendCancellableCoroutine
import kotlinx.coroutines.withContext
import kotlin.coroutines.resume
import kotlin.coroutines.resumeWithException
import kotlinx.serialization.ExperimentalSerializationApi
import kotlinx.serialization.SerializationException
import kotlinx.serialization.builtins.ListSerializer
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.booleanOrNull
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.contentOrNull
import kotlinx.serialization.json.decodeFromStream
import kotlinx.serialization.json.put
import kotlinx.serialization.json.putJsonObject
import okhttp3.Call
import okhttp3.Callback
import okhttp3.HttpUrl
import okhttp3.HttpUrl.Companion.toHttpUrl
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.Request
import okhttp3.RequestBody
import okhttp3.RequestBody.Companion.toRequestBody
import okhttp3.Response
import okhttp3.ResponseBody
import okio.Buffer
import persona.core.contracts.JsonCodec
import persona.core.contracts.Machine
import persona.core.contracts.api.ComputerCode
import persona.core.contracts.api.ComputerOs
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.MachineTrustFeature
import persona.core.contracts.api.MachinesAddFeature
import persona.core.contracts.api.ManagerRoster
import persona.core.contracts.api.ManagersUnsupported
import persona.core.contracts.api.hubCodedFailure
import persona.core.hub.HubError
import persona.core.hub.HubFailure
import persona.core.hub.HubRoute
import persona.core.hub.HttpDeviceSettings
import persona.core.hub.HttpHubManagers
import persona.core.hub.OkHttpHubConnection
import persona.core.hub.hubUrl
import java.io.IOException
import java.util.Locale
import java.util.concurrent.atomic.AtomicBoolean

internal interface SpatialComputerPairingWire {
    suspend fun add(name: String, os: ComputerOs, manager: String?): ComputerCode
    suspend fun again(machineId: String): ComputerCode
    suspend fun machines(): List<Machine>
    suspend fun confirm(machineId: String)
    suspend fun reject(machineId: String)
    suspend fun roster(): ManagerRoster = throw ManagersUnsupported()
}

internal class LiveSpatialComputerPairingWire internal constructor(
    private val expectedRoute: HubRoute?,
    private val requestFn: suspend (
        path: String,
        method: String,
        body: RequestBody?,
        buffered: Boolean,
        expectedRoute: HubRoute?,
    ) -> Response,
    private val rosterFn: suspend () -> ManagerRoster,
    private val cancelDispatcher: CoroutineDispatcher = Dispatchers.IO,
    private val machinesCallFn: (() -> MachinesCallHandle?)? = null,
) : SpatialComputerPairingWire {
    /**
     * Pairs an OkHttp [Call] for `/api/v1/machines` with connection-owned terminal failure handling
     * (`P1-02(R16)`, `P1-01/P1-02(R18)`) so streaming cancellation retains `Call.cancel()` ownership
     * while single-owner active-authority `401` / `app_too_old` / `hub_too_old` failures terminate cleanly.
     */
    internal data class MachinesCallHandle(
        val call: Call,
        val onTerminalFailure: (HubFailure) -> Unit = {},
    )

    internal sealed interface MachinesTerminalAction {
        data object Ignore : MachinesTerminalAction
        data object Revoke : MachinesTerminalAction
        data class MarkIncompatible(val compat: persona.core.contracts.api.HubCompat) : MachinesTerminalAction
    }

    constructor(
        connection: OkHttpHubConnection,
        expectedRoute: HubRoute? = connection.route.value,
        expectedSocketGen: Long? = connection.currentHello.value?.generation,
        verifiedSingleOwner: Boolean = false,
        onTerminalIncompatible: ((HubRoute, Long, persona.core.contracts.api.HubCompat) -> Unit)? = null,
    ) : this(
        expectedRoute = expectedRoute,
        requestFn = { path, method, body, buffered, route ->
            connection.request(
                path = path,
                method = method,
                body = body,
                buffered = buffered,
                expectedRoute = route,
            )
        },
        rosterFn = { HttpHubManagers(connection).roster() },
        machinesCallFn = {
            buildSingleOwnerMachinesCall(
                connection = connection,
                expectedRoute = expectedRoute,
                expectedSocketGen = expectedSocketGen,
                verifiedSingleOwner = verifiedSingleOwner,
                onTerminalIncompatible = onTerminalIncompatible,
            )
        },
    )

    override suspend fun add(name: String, os: ComputerOs, manager: String?): ComputerCode =
        code(
            buildJsonObject {
                putJsonObject("add") {
                    put("name", name.trim())
                    put("os", os.wire)
                    manager?.takeIf { it.isNotBlank() }?.let { put("manager", it) }
                }
            },
        )

    override suspend fun again(machineId: String): ComputerCode =
        code(buildJsonObject { put("machine", machineId) })

    // P1-03, P2-04, P1-07(R14), P1-02(R15) & P1-01/P1-02(R18): Production `/api/v1/machines` ALWAYS
    // executes through `executeCancellableMachinesCall` (retaining `Call.cancel()` across headers, stalled
    // non-2xx error bodies, and bounded 16 MiB 2xx streams) and rejects multi-member group connections
    // fail-closed rather than falling back to an uncancellable `checkedResponse()` path!
    override suspend fun machines(): List<Machine> {
        val callFactory = machinesCallFn
        if (callFactory != null) {
            val handle = callFactory()
                ?: throw UnsupportedOperationException("Multi-member hub groups are not supported by SpacePro single-hub machines stream")
            return executeCancellableMachinesCall(handle)
        }
        val response = requestFn("/api/v1/machines", "GET", null, false, expectedRoute)
        return decodeStrictMachinesResponseCancellable(response, cancelDispatcher)
    }

    // P1-04: Validate documented positive `{"ok": true}` acknowledgement from hub trust endpoints
    // (`server/internal/hub/machine_trust.go:544,566`) before applying local trust mutations!
    override suspend fun confirm(machineId: String) {
        requireOkAck(callText(machineActionPath(machineId, "confirm"), "POST", "{}".toRequestBody(JSON_MEDIA_TYPE)))
    }

    override suspend fun reject(machineId: String) {
        requireOkAck(callText(machineActionPath(machineId, "reject"), "POST", "{}".toRequestBody(JSON_MEDIA_TYPE)))
    }

    private fun requireOkAck(raw: String) {
        val data = try {
            JsonCodec.parseToJsonElement(raw) as? JsonObject
        } catch (err: Exception) {
            throw HubFailure(HubError.Protocol, retryable = false, cause = err)
        } ?: throw HubFailure(HubError.Protocol, retryable = false)
        val ok = (data["ok"] as? JsonPrimitive)?.takeUnless { it.isString }?.booleanOrNull
        if (ok != true) {
            throw HubFailure(HubError.Protocol, retryable = false)
        }
    }

    override suspend fun roster(): ManagerRoster = rosterFn()

    private suspend fun code(body: JsonObject): ComputerCode {
        val raw = callText("/api/v1/auth/pair-codes", "POST", body.toString().toRequestBody(JSON_MEDIA_TYPE))
        val data = try {
            JsonCodec.parseToJsonElement(raw) as? JsonObject
        } catch (err: Exception) {
            throw HubFailure(HubError.Protocol, retryable = false, cause = err)
        } ?: throw HubFailure(HubError.Protocol, retryable = false)
        val machine = data.nonBlankText("machine") ?: throw HubFailure(HubError.Protocol, retryable = false)
        val pairUrl = data.nonBlankText("pair_url") ?: throw HubFailure(HubError.Protocol, retryable = false)
        return ComputerCode(
            machine = machine,
            name = data.nonBlankText("name") ?: machine,
            pairUrl = pairUrl,
            expiresAt = HttpDeviceSettings.wireMillis(data.nonBlankText("expires_at")),
            trust = data.nonBlankText("trust") ?: "pending",
            added = (data["added"] as? JsonPrimitive)?.booleanOrNull == true,
            command = data.nonBlankText("command"),
            linuxInstall = (data["install"] as? JsonObject)?.nonBlankText("linux"),
            manager = data.nonBlankText("manager"),
        )
    }

    private suspend fun callText(path: String, method: String, body: RequestBody?): String =
        requestFn(path, method, body, true, expectedRoute).use { response ->
            if (!response.isSuccessful) throw HubFailure.from(response)
            response.body?.string().orEmpty()
        }

    private fun machineActionPath(machineId: String, action: String): String {
        require(machineId.isNotBlank())
        return HttpUrl.Builder()
            .scheme("https")
            .host("example.com")
            .addPathSegments("api/v1/machines")
            .addPathSegment(machineId)
            .addPathSegment(action)
            .build()
            .encodedPath
    }

    private fun JsonObject.nonBlankText(key: String): String? =
        (this[key] as? JsonPrimitive)?.contentOrNull?.takeIf { it.isNotBlank() }

    companion object {
        internal const val MAX_MACHINES_SNAPSHOT_BYTES = 16L * 1024L * 1024L
        private const val STREAM_CHUNK_BYTES = 64L * 1024L
        private val JSON_MEDIA_TYPE = "application/json; charset=utf-8".toMediaType()

        /**
         * True when [connection] represents a multi-member hub group whose routes may belong to
         * distinct owners/tokens (`P1-01(R17)`). Multi-member connections MUST route through
         * `OkHttpHubConnection.request(...)` so `OkHttpHubConnection.lock` binds `(call, owner)`
         * atomically rather than resolving `ownerOf(_route.value)` outside the connection's lock.
         */
        internal fun hasGroupMembers(connection: OkHttpHubConnection): Boolean {
            if (connection.onMember() || connection.memberEndpoints.value.isNotEmpty()) return true
            if (connection.allCandidates().size > connection.candidates().size) return true
            val distinctHubs = connection.routeCandidates().mapNotNullTo(HashSet()) { it.hub }
            return distinctHubs.size > 1
        }

        /**
         * Builds a route- and authenticated-socket-fenced OkHttp [Call] for `GET /api/v1/machines`
         * for single-owner SpacePro connections (`P1-02(R15/R16)`, `P1-01/P1-02(R18)`).
         * Fails closed with [UnsupportedOperationException] on multi-member group connections rather than
         * falling back to an uncancellable `checkedResponse()` error-body read or misattributing `revoke()`.
         * Rejects missing/unauthenticated socket generation (`startSocketGen == null`) fail-closed!
         */
        internal fun buildSingleOwnerMachinesCall(
            connection: OkHttpHubConnection,
            expectedRoute: HubRoute?,
            expectedSocketGen: Long? = connection.currentHello.value?.generation,
            verifiedSingleOwner: Boolean = false,
            onTerminalIncompatible: ((HubRoute, Long, persona.core.contracts.api.HubCompat) -> Unit)? = null,
        ): MachinesCallHandle {
            // P2-07(R19): Require BOTH explicit SpacePro single-owner creation provenance (`members = emptyList()`)
            // AND zero observed group members; fail closed for unknown connection provenance!
            if (!verifiedSingleOwner || hasGroupMembers(connection)) {
                throw UnsupportedOperationException("Single-owner provenance is required for SpacePro machines stream")
            }
            if (connection.state.value == ConnectionState.Revoked) {
                throw HubFailure(HubError.PairingExpired, retryable = false)
            }
            val selected = connection.route.value ?: throw HubFailure(HubError.NoNetwork)
            if (expectedRoute != null && selected !== expectedRoute) {
                throw HubFailure(HubError.NoNetwork)
            }
            val liveSocketGen = connection.currentHello.value?.generation
            val startSocketGen = expectedSocketGen ?: liveSocketGen ?: throw HubFailure(HubError.NoNetwork)
            if (liveSocketGen == null || liveSocketGen != startSocketGen) {
                throw HubFailure(HubError.NoNetwork)
            }
            val startToken = connection.token
            val base = try {
                selected.endpoint.url.toHttpUrl().also {
                    require(it.username.isEmpty() && it.password.isEmpty() && it.query == null && it.fragment == null)
                }
            } catch (error: IllegalArgumentException) {
                throw HubFailure(HubError.Protocol, retryable = false, cause = error)
            }
            val url = base.hubUrl("/api/v1/machines")
            val request = Request.Builder()
                .url(url)
                .header("Authorization", "Bearer $startToken")
                .get()
                .build()
            return MachinesCallHandle(
                call = connection.http.client.newCall(request),
                onTerminalFailure = { failure ->
                    reportMachinesTerminalFailure(
                        connection = connection,
                        expectedRoute = selected,
                        startToken = startToken,
                        startSocketGen = startSocketGen,
                        failure = failure,
                        onTerminalIncompatible = onTerminalIncompatible,
                    )
                },
            )
        }

        internal fun decideMachinesTerminalAction(
            connectionState: ConnectionState,
            currentRoute: HubRoute?,
            expectedRoute: HubRoute,
            currentToken: String,
            startToken: String,
            currentSocketGen: Long?,
            startSocketGen: Long?,
            failure: HubFailure,
            hasGroupMembers: Boolean = false,
        ): MachinesTerminalAction {
            // P1-01(R17/R18) & P1-02(R18): Never act on multi-member group connections or missing/superseded socket authority;
            // route recognized incompatibility to terminal `MarkIncompatible` (NEVER `reconnect()`, which resets HubCompat.Ok!).
            if (hasGroupMembers) return MachinesTerminalAction.Ignore
            if (connectionState == ConnectionState.Revoked) return MachinesTerminalAction.Ignore
            if (currentRoute !== expectedRoute) return MachinesTerminalAction.Ignore
            if (currentToken != startToken) return MachinesTerminalAction.Ignore
            if (startSocketGen == null || currentSocketGen == null || currentSocketGen != startSocketGen) {
                return MachinesTerminalAction.Ignore
            }
            if (failure.kind == HubError.PairingExpired) {
                return MachinesTerminalAction.Revoke
            }
            if (failure.kind == HubError.Incompatible) {
                val compat = persona.core.contracts.api.HubCompat.fromErrorCode(failure.code)
                if (compat != null) {
                    return MachinesTerminalAction.MarkIncompatible(compat)
                }
            }
            return MachinesTerminalAction.Ignore
        }

        /**
         * Authority-validated terminal HTTP failure hook for single-owner connections (`P1-02(R16)`, `P1-01/P1-02(R18)`):
         * refuses multi-member group connections and missing/superseded `(route, token, socketGen)` authority.
         * - `PairingExpired`: calls `connection.revoke()` (unconditionally revokes the sole home hub when `members.isEmpty()`).
         * - `Incompatible` (`app_too_old` / `hub_too_old`): routes directly to [onTerminalIncompatible] (publishing
         *   `AppTooOld`/`HubTooOld` and halting the connection via `close()`), NEVER calling `reconnect()`.
         */
        internal fun reportMachinesTerminalFailure(
            connection: OkHttpHubConnection,
            expectedRoute: HubRoute,
            startToken: String,
            startSocketGen: Long?,
            failure: HubFailure,
            onTerminalIncompatible: ((HubRoute, Long, persona.core.contracts.api.HubCompat) -> Unit)? = null,
        ) {
            when (
                val action = decideMachinesTerminalAction(
                    connectionState = connection.state.value,
                    currentRoute = connection.route.value,
                    expectedRoute = expectedRoute,
                    currentToken = connection.token,
                    startToken = startToken,
                    currentSocketGen = connection.currentHello.value?.generation,
                    startSocketGen = startSocketGen,
                    failure = failure,
                    hasGroupMembers = hasGroupMembers(connection),
                )
            ) {
                MachinesTerminalAction.Revoke -> connection.revoke()
                is MachinesTerminalAction.MarkIncompatible -> {
                    val sockGen = startSocketGen ?: return
                    if (onTerminalIncompatible != null) {
                        onTerminalIncompatible(expectedRoute, sockGen, action.compat)
                    } else {
                        connection.close()
                    }
                }
                MachinesTerminalAction.Ignore -> Unit
            }
        }

        /**
         * Executes an OkHttp [Call] for `/api/v1/machines` while keeping `continuation.invokeOnCancellation { call.cancel() }`
         * active throughout headers, unsuccessful response error-body consumption (`HubFailure.from(..., requireReadableBody = true)`),
         * AND bounded 16 MiB 2xx JSON streaming (`P1-02(R15/R16)`), reporting uncancelled terminal failures
         * to [MachinesCallHandle.onTerminalFailure] before resuming with exception.
         */
        internal suspend fun executeCancellableMachinesCall(handle: MachinesCallHandle): List<Machine> =
            suspendCancellableCoroutine { continuation ->
                val call = handle.call
                continuation.invokeOnCancellation { call.cancel() }
                call.enqueue(object : Callback {
                    override fun onFailure(call: Call, e: IOException) {
                        if (!continuation.isCancelled) {
                            continuation.resumeWithException(HubFailure.from(e))
                        }
                    }

                    override fun onResponse(call: Call, response: Response) {
                        try {
                            val result = response.use { res ->
                                if (continuation.isCancelled) return
                                if (!res.isSuccessful) {
                                    throw HubFailure.from(res, requireReadableBody = true)
                                }
                                val body = res.body ?: throw HubFailure(HubError.Protocol, retryable = false)
                                decodeStrictMachinesBody(body) {
                                    if (continuation.isCancelled) throw CancellationException()
                                }
                            }
                            if (!continuation.isCancelled) {
                                continuation.resume(result)
                            }
                        } catch (_: CancellationException) {
                            // Cancellation already owns continuation state.
                        } catch (failure: Exception) {
                            if (!continuation.isCancelled) {
                                val hubFailure = if (failure is IOException) HubFailure.from(failure) else failure
                                if (hubFailure is HubFailure && !call.isCanceled()) {
                                    handle.onTerminalFailure(hubFailure)
                                }
                                continuation.resumeWithException(hubFailure)
                            }
                        }
                    }
                })
            }

        /**
         * Consumes a streaming `/api/v1/machines` [response] while keeping coroutine cancellation
         * connected to `response.close()` (which triggers OkHttp's `cancelCallOnConcurrentClose` ->
         * `call.cancel()` off the main thread!) throughout the entire body read and JSON decode (`P1-07`).
         */
        internal suspend fun decodeStrictMachinesResponseCancellable(
            response: Response,
            cancelDispatcher: CoroutineDispatcher = Dispatchers.IO,
        ): List<Machine> = coroutineScope {
            val ctx = coroutineContext
            val finished = AtomicBoolean(false)
            val cancelWatcher = launch(cancelDispatcher, start = CoroutineStart.UNDISPATCHED) {
                try {
                    awaitCancellation()
                } finally {
                    if (finished.compareAndSet(false, true)) {
                        val _ = runCatching { response.close() }
                    }
                }
            }
            try {
                response.use { res ->
                    ctx.ensureActive()
                    if (!res.isSuccessful) throw HubFailure.from(res)
                    val body = res.body ?: throw HubFailure(HubError.Protocol, retryable = false)
                    decodeStrictMachinesBody(body) { ctx.ensureActive() }
                }
            } catch (cancelled: CancellationException) {
                throw cancelled
            } catch (t: Throwable) {
                ctx.ensureActive()
                if (t is IOException) throw HubFailure.from(t)
                throw t
            } finally {
                finished.set(true)
                cancelWatcher.cancel()
            }
        }

        @OptIn(ExperimentalSerializationApi::class)
        internal fun decodeStrictMachinesBody(
            body: ResponseBody,
            checkActive: (() -> Unit)? = null,
        ): List<Machine> {
            checkActive?.invoke()
            if (body.contentLength() > MAX_MACHINES_SNAPSHOT_BYTES) {
                throw HubFailure(HubError.Protocol, code = "page_too_large", retryable = false)
            }
            val source = body.source()
            val buffered = Buffer()
            var total = 0L
            while (true) {
                checkActive?.invoke()
                val read = source.read(buffered, STREAM_CHUNK_BYTES)
                if (read == -1L) break
                total += read
                if (total > MAX_MACHINES_SNAPSHOT_BYTES) {
                    throw HubFailure(HubError.Protocol, code = "page_too_large", retryable = false)
                }
            }
            checkActive?.invoke()
            val root = try {
                JsonCodec.decodeFromStream<JsonElement>(buffered.inputStream())
            } catch (err: SerializationException) {
                throw HubFailure(HubError.Protocol, retryable = false, cause = err)
            } catch (err: IllegalArgumentException) {
                throw HubFailure(HubError.Protocol, retryable = false, cause = err)
            }
            val obj = root as? JsonObject
                ?: throw HubFailure(HubError.Protocol, retryable = false)
            val listEl = obj["machines"] as? JsonArray
                ?: throw HubFailure(HubError.Protocol, retryable = false)
            return try {
                JsonCodec.decodeFromJsonElement(ListSerializer(Machine.serializer()), listEl)
            } catch (err: Exception) {
                throw HubFailure(HubError.Protocol, retryable = false, cause = err)
            }
        }
    }
}

/**
 * Coordinates Wave 46 Native Computer Pairing (`Add computer` and `Confirm computer`) strictly
 * under [SpatialHubRuntime.hubStorageLock] with hub-generation, live-connection authority,
 * roster-authority, capability (`machines_add` / `machine_trust`), roster-sequence, session-token,
 * and unified per-machine operation-ID fencing.
 */
internal class SpatialComputerPairingCoordinator(
    private val runtime: SpatialHubRuntime,
    private val state: MutableStateFlow<SpatialUiState>,
    private val ioDispatcher: CoroutineDispatcher = Dispatchers.IO,
    private val onTerminalIncompatible: (
        hubGen: Long,
        connection: OkHttpHubConnection,
        route: HubRoute,
        socketGen: Long,
        compat: persona.core.contracts.api.HubCompat,
    ) -> Unit = { _, _, _, _, _ -> },
    private val onRequestLiveRefresh: (expectedHubGen: Long) -> Unit = {},
    private val onPrepareLocalMachinesReconcileLocked: ((curState: SpatialUiState, nextMachines: List<Machine>) -> (SpatialUiState) -> SpatialUiState)? = null,
    private val onPrepareLocalMachinesReconcileWithIndexLocked: ((curState: SpatialUiState, nextMachines: List<Machine>, prebuiltIndex: SpatialMachineIndexHolder) -> (SpatialUiState) -> SpatialUiState)? = null,
    private val onLocalMachinesMutatedLocked: (List<Machine>) -> Unit = {},
    private val onAuthoritativePollMachinesLocked: ((hubGen: Long, machines: List<Machine>, sourceSocketGen: Long?, startRosterSeq: Long) -> Unit)? = null,
    private val onAuthoritativePollMachinesWithIndexLocked: ((hubGen: Long, machines: List<Machine>, sourceSocketGen: Long?, startRosterSeq: Long, prebuiltIndex: SpatialMachineIndexHolder) -> Unit)? = null,
    private val isExternalMachineMutationActiveLocked: (machineId: String) -> Boolean = { false },
    private val isExternalMachineNameReservedLocked: (normalizedName: String) -> Boolean = { false },
    private val externalReservedCanonicalNamesLocked: () -> Set<String> = { emptySet() },
) {
    @Volatile
    internal var wireOverride: SpatialComputerPairingWire? = null

    @Volatile
    internal var liveSocketGenerationOverrideForTest: (() -> Long?)? = null

    @Volatile
    internal var liveRouteOverrideForTest: (() -> HubRoute?)? = null

    @Volatile
    internal var clock: () -> Long = System::currentTimeMillis

    @Volatile
    internal var autoLoopEnabled: Boolean = true

    @Volatile
    internal var tickIntervalMs: Long = 1_000L

    private enum class DecisionSource { Panel, BlockingList, InlineCard }

    private enum class MachineOpKind { Confirm, Reject, Relink }

    private class TargetContinuitySnapshot(
        val name: String,
        val kind: String,
        val hostname: String?,
        val os: String?,
        val manager: String?,
        val wasNeverConnected: Boolean,
    ) {
        fun matches(machine: Machine): Boolean {
            if (machine.name != name || machine.kind != kind || machine.manager != manager) return false
            if (hostname != null && machine.hostname != null && machine.hostname != hostname) return false
            if (os != null && machine.os != null && machine.os != os) return false
            if (!wasNeverConnected && machine.errorCode == "never_connected") return false
            return true
        }

        fun copyWithManager(newManager: String?): TargetContinuitySnapshot =
            TargetContinuitySnapshot(
                name = name,
                kind = kind,
                hostname = hostname,
                os = os,
                manager = newManager,
                wasNeverConnected = wasNeverConnected,
            )

        fun mergeSnapshot(other: TargetContinuitySnapshot): TargetContinuitySnapshot =
            TargetContinuitySnapshot(
                name = name,
                kind = kind,
                hostname = hostname ?: other.hostname,
                os = os ?: other.os,
                manager = manager,
                // P1-02(R35): Match `merge(machine)` conjunction so retiring never_connected is monotonic!
                wasNeverConnected = wasNeverConnected && other.wasNeverConnected,
            )

        /**
         * Monotonic continuity enrichment (`P1-05(R22)`): retains previously established non-null
         * hostname/OS across partial roster updates, enriches previously unknown fields, and
         * monotonically retires `wasNeverConnected` once the computer connects.
         */
        fun merge(machine: Machine): TargetContinuitySnapshot = TargetContinuitySnapshot(
            name = name,
            kind = kind,
            hostname = hostname ?: machine.hostname,
            os = os ?: machine.os,
            manager = manager,
            wasNeverConnected = wasNeverConnected && SpatialComputerPairingModel.isPendingNeverConnected(machine),
        )

        override fun toString(): String =
            "TargetContinuitySnapshot(kind=$kind, hasHostname=${hostname != null}, os=$os, hasManager=${manager != null}, wasNeverConnected=$wasNeverConnected)"

        companion object {
            fun of(machine: Machine): TargetContinuitySnapshot = TargetContinuitySnapshot(
                name = machine.name,
                kind = machine.kind,
                hostname = machine.hostname,
                os = machine.os,
                manager = machine.manager,
                wasNeverConnected = SpatialComputerPairingModel.isPendingNeverConnected(machine),
            )
        }
    }

    private class ActiveMachineOp(
        val opId: Long,
        val machineId: String,
        val kind: MachineOpKind,
        val source: DecisionSource?,
        val sessionToken: Long?,
        var job: Job? = null,
        var dispatchedOnWire: Boolean = false,
        val normalizedNames: MutableSet<String> = HashSet(),
        var targetContinuity: TargetContinuitySnapshot? = null,
        val targetIncarnation: Long? = null,
        var disappearedInAuthoritativeRoster: Boolean = false,
        var continuityAmbiguous: Boolean = false,
    ) {
        override fun toString(): String =
            "ActiveMachineOp(opId=$opId, kind=$kind, source=$source, dispatched=$dispatchedOnWire, machineId=<redacted>)"
    }

    private class DispatchedMachineReservation(
        val opId: Long,
        val machineId: String,
        val kind: MachineOpKind,
        val normalizedNames: MutableSet<String>,
    ) {
        override fun toString(): String =
            "DispatchedMachineReservation(opId=$opId, kind=$kind, nameCount=${normalizedNames.size}, machineId=<redacted>)"
    }

    private class AddObservationOverflowFlag(var overflowed: Boolean = false)

    private class ActiveCodeRequest(
        val reqSeq: Long,
        val sessionToken: Long,
        val relinkMachineId: String?,
        val relinkOpId: Long?,
        val job: Job,
        val addName: String? = null,
        val sameNamePendingIds: MutableSet<String> = HashSet(),
        val observedRostersAfterStart: MutableList<Map<String, Machine>> = ArrayList(),
        val observationOverflow: AddObservationOverflowFlag = AddObservationOverflowFlag(),
        var dispatchedOnWire: Boolean = false,
    ) {
        override fun toString(): String =
            "ActiveCodeRequest(reqSeq=$reqSeq, sessionToken=$sessionToken, isRelink=${relinkMachineId != null}, dispatched=$dispatchedOnWire)"
    }

    private class ActiveAddReservation(
        val reqSeq: Long,
        val addName: String,
        val pendingIds: MutableSet<String> = HashSet(),
        val canonicalNames: MutableSet<String> = HashSet(),
        var dispatchedOnWire: Boolean = false,
    ) {
        override fun toString(): String =
            "ActiveAddReservation(reqSeq=$reqSeq, pendingCount=${pendingIds.size}, names=${canonicalNames.size}, dispatched=$dispatchedOnWire)"
    }

    /** Synchronous pending reservation for oversized (>64) Demo Add workers (`P2-02(R20)`, `P2-03(R23)`, `P2-02(R25)`, `P2-05(R26)`). */
    private class PendingDemoAddReservation(
        val token: Long,
        val machineId: String,
        val canonicalName: String,
        val machine: Machine,
        val isExistingReuse: Boolean,
        var everObservedInRoster: Boolean = isExistingReuse,
        val expectedIncarnation: Long? = null,
        val expectedContinuity: TargetContinuitySnapshot? = null,
    ) {
        override fun toString(): String =
            "PendingDemoAddReservation(token=$token, isExistingReuse=$isExistingReuse, everObserved=$everObservedInRoster, machineId=<redacted>)"
    }

    /** Authoritative pending-computer incarnation binding UI consent to exact targets (`P1-01(R21)`). */
    private class MachineIncarnationEntry(
        val token: Long,
        var snapshot: TargetContinuitySnapshot,
    ) {
        override fun toString(): String = "MachineIncarnationEntry(token=$token)"
    }

    private var codeRequestSeq: Long = 0L
    private var rosterRequestSeq: Long = 0L
    private var rosterAuthoritySocketGen: Long? = null
    private var freshMachineRosterSocketGen: Long? = null
    private var lastAuthenticatedSocketGen: Long? = null
    private var machineRosterInvalidated: Boolean = false
    private var socketAuthorityEpoch: Long = 0L
    private var machineOpSeq: Long = 0L
    private var pollOpSeq: Long = 0L
    private var incarnationSeq: Long = 0L
    private var panelBoundIncarnation: Long? = null
    private var panelBoundContinuity: TargetContinuitySnapshot? = null
    private var panelTargetDisappeared: Boolean = false
    /** Expected manager owner when a same-name Add explicitly moved a pending computer (`P2-02(R23)`). */
    private var panelPendingExpectedManager: String? = null
    private var panelPendingPreMoveManager: String? = null
    /** Machine ID retained across `openConfirmPanel(null)` while manager-transition deferral is active (`P1-01(R26)`). */
    private var panelDeferredMachineId: String? = null
    /**
     * Per-machine unresolved manager transitions retained independently of panel closure or replacement
     * (`P1-01(R27)`): retired ONLY when an authoritative roster delivers the expected manager or on teardown.
     */
    private class UnresolvedManagerTransition(
        val expectedManager: String,
        val preMoveManager: String?,
        val canonicalNames: Set<String> = emptySet(),
        /** Monotonic identity snapshot retained across manager-move deferral (`P1-02(R33)`). */
        val continuitySnapshot: TargetContinuitySnapshot? = null,
        /** True when confirmation was observed before/during deferred move (`P1-02(R36)`). */
        val sawNonPending: Boolean = false,
    ) {
        override fun toString(): String = "UnresolvedManagerTransition(hasPreMove=${preMoveManager != null}, names=${canonicalNames.size}, hasSnap=${continuitySnapshot != null}, sawConfirmed=$sawNonPending)"
    }
    private val unresolvedManagerTransitionsById = LinkedHashMap<String, UnresolvedManagerTransition>()
    /** O(1) canonical-name index over [unresolvedManagerTransitionsById] surviving roster omissions (`P1-01(R29)`). */
    private val unresolvedTransitionNamesByCanonicalKey = HashMap<String, MutableSet<String>>()

    private fun canonicalNamesForTransition(
        row: Machine?,
        vararg extraNames: String?,
    ): Set<String> {
        val out = HashSet<String>()
        for (raw in extraNames) {
            val key = raw?.let(SpatialComputerPairingModel::canonicalNameKey).orEmpty()
            if (key.isNotEmpty()) out.add(key)
        }
        row?.name?.let(SpatialComputerPairingModel::canonicalNameKey)?.takeIf(String::isNotEmpty)?.let(out::add)
        row?.displayName?.let(SpatialComputerPairingModel::canonicalNameKey)?.takeIf(String::isNotEmpty)?.let(out::add)
        return out
    }

    private fun putUnresolvedTransitionLocked(machineId: String, transition: UnresolvedManagerTransition) {
        removeUnresolvedTransitionLocked(machineId)
        unresolvedManagerTransitionsById[machineId] = transition
        for (canon in transition.canonicalNames) {
            unresolvedTransitionNamesByCanonicalKey.getOrPut(canon) { HashSet() }.add(machineId)
        }
    }

    private fun removeUnresolvedTransitionLocked(machineId: String) {
        val prev = unresolvedManagerTransitionsById.remove(machineId) ?: return
        for (canon in prev.canonicalNames) {
            val ids = unresolvedTransitionNamesByCanonicalKey[canon] ?: continue
            ids.remove(machineId)
            if (ids.isEmpty()) unresolvedTransitionNamesByCanonicalKey.remove(canon)
        }
    }

    private fun clearUnresolvedTransitionsLocked() {
        unresolvedManagerTransitionsById.clear()
        unresolvedTransitionNamesByCanonicalKey.clear()
    }

    private fun absorbUnresolvedTransitionNamesLocked(machineId: String, row: Machine) {
        val existing = unresolvedManagerTransitionsById[machineId] ?: return
        val nextSawNonPending = existing.sawNonPending || !row.pending
        val added = canonicalNamesForTransition(row)
        val namesChanged = added.isNotEmpty() && !existing.canonicalNames.containsAll(added)
        if (!namesChanged && nextSawNonPending == existing.sawNonPending) return
        putUnresolvedTransitionLocked(
            machineId = machineId,
            transition = UnresolvedManagerTransition(
                expectedManager = existing.expectedManager,
                preMoveManager = existing.preMoveManager,
                canonicalNames = if (namesChanged) existing.canonicalNames + added else existing.canonicalNames,
                continuitySnapshot = existing.continuitySnapshot,
                sawNonPending = nextSawNonPending,
            ),
        )
    }

    private fun activeAddReservedCanonicalNamesLocked(): Set<String> {
        if (activeAddReservations.isEmpty() && pendingDemoAddReservations.isEmpty()) return emptySet()
        val out = HashSet<String>(activeAddReservations.size * 2 + pendingDemoAddReservations.size)
        for (res in activeAddReservations.values) {
            out.addAll(res.canonicalNames)
            val canon = SpatialComputerPairingModel.canonicalNameKey(res.addName)
            if (canon.isNotEmpty()) out.add(canon)
        }
        for (res in pendingDemoAddReservations.values) {
            if (res.canonicalName.isNotEmpty()) out.add(res.canonicalName)
        }
        return if (out.isEmpty()) emptySet() else java.util.Collections.unmodifiableSet(out)
    }

    /** Retires an oversized Demo Add reservation and republishes `activeAddReservedCanonicalNames` (`P2-06(R31)`). */
    private fun retireDemoAddReservationAndPublishLocked(demoId: String) {
        if (pendingDemoAddReservations.remove(demoId) == null) return
        val nextReserved = activeAddReservedCanonicalNamesLocked()
        state.update { st ->
            st.copy(
                computerPairing = st.computerPairing.copy(
                    activeAddReservedCanonicalNames = nextReserved,
                ),
            )
        }
    }

    /**
     * Common manager-transition registration for ALL authorized Add completions (detached or attached,
     * including attached branches that suppress obsolete pairing codes) (`P1-01(R30)`, `P1-02(R31)`,
     * `P2-01(R31)`, `P2-02(R31)`).
     */
    private class AddContinuityEval(
        val targetSnap: TargetContinuitySnapshot?,
        val replacementOrDiverged: Boolean,
        val sawNonPending: Boolean,
        val overflowed: Boolean,
    )

    private fun evaluateAddTargetContinuityLocked(
        wireCode: ComputerCode,
        dispatch: CodeRequestDispatch,
        alreadyListed: Machine?,
    ): AddContinuityEval {
        val targetId = wireCode.machine
        val expectedMoveMgr = SpatialMachineManagementModel.normalizeManagerOwner(wireCode.manager)
        var seenTarget = targetId in dispatch.observedMachineIdsAtStart
        var sawAbsenceAfterSeen = false
        var sawNonPending = false
        var targetSnap: TargetContinuitySnapshot? =
            dispatch.initialIncarnationSnapshotsById[targetId]
                ?: dispatch.initialPendingRowsById[targetId]?.let(TargetContinuitySnapshot::of)
        var replacementOrDiverged = false
        for (snapMap in dispatch.observedRostersAfterStart) {
            val row = snapMap[targetId]
            if (row == null) {
                if (seenTarget) sawAbsenceAfterSeen = true
            } else {
                // P1-01(R38): Record confirmation independently of early divergence detection so
                // an intermediate confirmation is never discarded before transition registration!
                if (!row.pending) sawNonPending = true
                if (replacementOrDiverged) continue
                if (sawAbsenceAfterSeen || (sawNonPending && row.pending)) {
                    replacementOrDiverged = true
                    continue
                }
                seenTarget = true
                val isValidatedMove = expectedMoveMgr != null &&
                    targetSnap != null &&
                    SpatialMachineManagementModel.normalizeManagerOwner(row.manager) == expectedMoveMgr &&
                    targetSnap.copyWithManager(row.manager).matches(row)
                if (targetSnap == null) {
                    targetSnap = TargetContinuitySnapshot.of(row)
                } else if (isValidatedMove) {
                    targetSnap = targetSnap.copyWithManager(row.manager).merge(row)
                } else if (!targetSnap.matches(row)) {
                    replacementOrDiverged = true
                } else {
                    targetSnap = targetSnap.merge(row)
                }
            }
        }
        if (!replacementOrDiverged && alreadyListed != null &&
            (sawAbsenceAfterSeen || (sawNonPending && alreadyListed.pending))
        ) {
            replacementOrDiverged = true
        }
        if (!replacementOrDiverged && alreadyListed != null && targetSnap != null) {
            val finalValidatedMove = expectedMoveMgr != null &&
                SpatialMachineManagementModel.normalizeManagerOwner(alreadyListed.manager) == expectedMoveMgr &&
                targetSnap.copyWithManager(alreadyListed.manager).matches(alreadyListed)
            if (!finalValidatedMove && !targetSnap.matches(alreadyListed)) {
                replacementOrDiverged = true
            } else if (finalValidatedMove) {
                targetSnap = targetSnap.copyWithManager(alreadyListed.manager).merge(alreadyListed)
            } else {
                targetSnap = targetSnap.merge(alreadyListed)
            }
        }
        return AddContinuityEval(
            targetSnap = targetSnap,
            replacementOrDiverged = replacementOrDiverged,
            // P1-01(R39): Fail closed when observed rosters overflow the 64-entry retention cap so
            // an intermediate confirmation cannot drop out of transition history or snapshot exclusion!
            sawNonPending = sawNonPending || alreadyListed?.pending == false || dispatch.observationOverflow.overflowed,
            overflowed = dispatch.observationOverflow.overflowed,
        )
    }

    private fun registerUnresolvedManagerTransitionIfNeededLocked(
        wireCode: ComputerCode,
        dispatch: CodeRequestDispatch,
        listedRow: Machine?,
        affectsDisplayedPanel: Boolean,
        enrichedSnapshot: TargetContinuitySnapshot? = null,
        sawNonPending: Boolean = false,
    ): Boolean {
        val expectedCodeMgr = SpatialMachineManagementModel.normalizeManagerOwner(wireCode.manager)
            ?: return false
        val observedBefore = dispatch.observedRostersAfterStart
            .asReversed()
            .firstNotNullOfOrNull { it[wireCode.machine] }
        // P2-01(R31): Fall back to the initial dispatch-time candidate row when omission precedes completion
        // so `preMoveManager` stays intact and a stale old-owner row never triggers `panelContinuityLost`!
        val initialRow = dispatch.initialPendingRowsById[wireCode.machine]
        val effectiveRow = listedRow ?: observedBefore ?: initialRow
        val listedMgr = effectiveRow?.let { SpatialMachineManagementModel.normalizeManagerOwner(it.manager) }
        // P2-02(R31): Require returned-machine-specific evidence when absent (`sameNamePendingIds` containing
        // another computer X must NOT falsely mark newly created `added=true` computer Y as moving!).
        val targetWasCandidate = wireCode.machine in dispatch.sameNamePendingIds ||
            wireCode.machine in dispatch.initialPendingRowsById ||
            effectiveRow?.pending == true
        val shouldDefer = listedMgr != expectedCodeMgr && (
            (listedRow != null && listedRow.pending) ||
                (listedRow == null && (!wireCode.added || targetWasCandidate))
            )
        if (!shouldDefer) return false
        val transferredNames = HashSet<String>(
            canonicalNamesForTransition(
                row = effectiveRow,
                dispatch.addName,
                wireCode.name,
            ),
        )
        // P1-02(R31): Transfer all canonical aliases accumulated on the active/detached Add reservation!
        activeAddReservations[dispatch.reqSeq]?.canonicalNames?.let(transferredNames::addAll)
        initialRow?.let { transferredNames.addAll(canonicalNamesForTransition(it)) }
        observedBefore?.let { transferredNames.addAll(canonicalNamesForTransition(it)) }
        // P1-02(R34) & P1-01(R36): Preserve monotonically enriched identity snapshot (including
        // pre-dispatch incarnation cache metadata — never downgrade to partial row!).
        val mergedSnap = listOfNotNull(
            dispatch.initialIncarnationSnapshotsById[wireCode.machine],
            initialRow?.let(TargetContinuitySnapshot::of),
            observedBefore?.let(TargetContinuitySnapshot::of),
            enrichedSnapshot,
            listedRow?.let(TargetContinuitySnapshot::of),
        ).fold<TargetContinuitySnapshot, TargetContinuitySnapshot?>(null) { acc, next ->
            if (acc == null) next else if (acc.copyWithManager(next.manager).matches(
                    Machine(
                        id = wireCode.machine,
                        name = next.name,
                        kind = next.kind,
                        online = false,
                        hostname = next.hostname,
                        os = next.os,
                        manager = next.manager,
                        errorCode = if (next.wasNeverConnected) "never_connected" else null,
                    ),
                )
            ) acc.mergeSnapshot(next) else acc
        }
        val priorConfirmed = (affectsDisplayedPanel && panelObservedConfirmed) || sawNonPending
        putUnresolvedTransitionLocked(
            machineId = wireCode.machine,
            transition = UnresolvedManagerTransition(
                expectedManager = expectedCodeMgr,
                preMoveManager = listedMgr,
                canonicalNames = transferredNames,
                continuitySnapshot = mergedSnap ?: effectiveRow?.let(TargetContinuitySnapshot::of),
                sawNonPending = priorConfirmed || unresolvedManagerTransitionsById[wireCode.machine]?.sawNonPending == true,
            ),
        )
        if (affectsDisplayedPanel) {
            // P1-03(R35) & P1-02(R36): Preserve previously observed confirmation across detached transition deferral!
            resetPanelIncarnationBindingLocked()
            panelObservedConfirmed = priorConfirmed
            panelPendingExpectedManager = expectedCodeMgr
            panelPendingPreMoveManager = listedMgr
            panelDeferredMachineId = wireCode.machine
        }
        return true
    }

    private fun unresolvedTransitionCanonicalNamesLocked(): Set<String> =
        if (unresolvedTransitionNamesByCanonicalKey.isEmpty()) {
            emptySet()
        } else {
            java.util.Collections.unmodifiableSet(HashSet(unresolvedTransitionNamesByCanonicalKey.keys))
        }

    private fun unresolvedTransitionExpectedMapLocked(): Map<String, String> =
        if (unresolvedManagerTransitionsById.isEmpty()) {
            emptyMap()
        } else {
            val out = HashMap<String, String>(unresolvedManagerTransitionsById.size)
            for ((id, tr) in unresolvedManagerTransitionsById) {
                out[id] = tr.expectedManager
            }
            java.util.Collections.unmodifiableMap(out)
        }
    private val pendingIncarnationById = HashMap<String, MachineIncarnationEntry>()
    private var cachedPendingIncarnationTokens: Map<String, Long> = emptyMap()
    private var appForeground: Boolean = true
    private var wasPollingVisible: Boolean = false
    private var activeCodeRequest: ActiveCodeRequest? = null
    // P1-02(R17): Already-dispatched Add/Relink code requests detached on panel close/replace keep
    // running to completion so their HTTP mutation & reservations are NEVER cancelled mid-flight!
    private val detachedDispatchedCodeRequests = LinkedHashMap<Long, ActiveCodeRequest>()
    private var rosterJob: Job? = null
    private var waitingLoopJob: Job? = null
    private var pollJob: Job? = null
    private val activeMachineOps = HashMap<String, ActiveMachineOp>()
    // P1-1 & P1-2: Request-ID-owned dispatched reservations for EVERY dispatched Confirm, Reject, or Relink
    // survive temporary roster omission / panel close / reconciliation until the owning coroutine exits `finally`!
    private val dispatchedMachineReservations = LinkedHashMap<Long, DispatchedMachineReservation>()
    // P1-01: Mutable request-owned Add reservations survive panel close/replace until the wire call exits!
    private val activeAddReservations = LinkedHashMap<Long, ActiveAddReservation>()
    private val trackedJobsLock = Any()
    private val trackedJobsForTest = LinkedHashSet<Job>()
    private val locallyRejectedRosterSeqByMachine = LinkedHashMap<String, Long>()
    // P1-03: Retain observed online-join history per machine across panel close/reopen within a hub lifecycle
    // so reopening confirmation never re-enables credential-revoking relink on a computer that already joined!
    private val everJoinedOnlineMachineIds = LinkedHashSet<String>()
    private var tooManyPendingBaselineIds: Set<String>? = null
    private var tooManyPendingBaselineCount: Int? = null
    // P2-02: Request-specific ownership of `removingBlockingId` so an older blocking-list
    // rejection cannot clear a newer removal's busy marker or clobber its cap baseline!
    private var activeBlockingListOpId: Long? = null
    private var demoMachineSeq: Int = 0
    private var demoAddReservationSeq: Long = 0L
    private val pendingDemoAddReservations = LinkedHashMap<String, PendingDemoAddReservation>()

    private fun currentLiveRouteLocked(connection: OkHttpHubConnection?): HubRoute? =
        liveRouteOverrideForTest?.invoke() ?: connection?.route?.value

    private fun captureExpectedRouteLocked(connection: OkHttpHubConnection?): HubRoute? =
        if (wireOverride == null || liveRouteOverrideForTest != null) {
            currentLiveRouteLocked(connection)
        } else {
            null
        }

    private fun isExpectedRouteActiveLocked(
        connection: OkHttpHubConnection?,
        expectedRoute: HubRoute?,
    ): Boolean = expectedRoute == null || currentLiveRouteLocked(connection) === expectedRoute

    private fun CoroutineScope.createLazyTrackedJob(
        block: suspend CoroutineScope.() -> Unit,
    ): Job = synchronized(trackedJobsLock) {
        val created = launch(start = CoroutineStart.LAZY, block = block)
        trackedJobsForTest.add(created)
        created.invokeOnCompletion {
            synchronized(trackedJobsLock) { trackedJobsForTest.remove(created) }
        }
        created
    }

    private fun normalizedNamesForMachine(machine: Machine?): MutableSet<String> {
        val out = HashSet<String>()
        machine?.name?.trim()?.takeIf(String::isNotEmpty)?.let(out::add)
        machine?.displayName?.trim()?.takeIf(String::isNotEmpty)?.let(out::add)
        return out
    }

    private fun isMachineReservedForMutationLocked(
        machineId: String,
        excludeOpId: Long? = null,
        excludeAddReqSeq: Long? = null,
    ): Boolean =
        activeMachineOps[machineId]?.let { excludeOpId == null || it.opId != excludeOpId } == true ||
            dispatchedMachineReservations.values.any { it.machineId == machineId && (excludeOpId == null || it.opId != excludeOpId) } ||
            isPendingMachineReservedByActiveAddLocked(machineId, excludeReqSeq = excludeAddReqSeq) ||
            machineId in unresolvedManagerTransitionsById ||
            isExternalMachineMutationActiveLocked(machineId)

    /**
     * P1-2 & P2-01: Checks whether [validName] matches ANY active/dispatched pairing mutation or Wave 45 DELETE
     * reservation independently of whether the computer is currently present in the visible roster, using the
     * single canonical [SpatialComputerPairingModel.namesEquivalent] comparator!
     */
    private fun hasConflictingMachineOpForNameLocked(validName: String): Boolean {
        val trimmed = validName.trim()
        if (trimmed.isEmpty()) return false
        val canon = SpatialComputerPairingModel.canonicalNameKey(trimmed)
        return activeMachineOps.values.any { op ->
            op.normalizedNames.any { SpatialComputerPairingModel.namesEquivalent(it, trimmed) }
        } ||
            dispatchedMachineReservations.values.any { res ->
                res.normalizedNames.any { SpatialComputerPairingModel.namesEquivalent(it, trimmed) }
            } ||
            (canon.isNotEmpty() && canon in unresolvedTransitionNamesByCanonicalKey) ||
            state.value.pendingIdsForEquivalentName(trimmed).any { it in unresolvedManagerTransitionsById } ||
            isExternalMachineNameReservedLocked(trimmed)
    }

    /** Shared per-machine destructive exclusion query for Wave 45 machine management (`P1-02`, `P2-03`, `P1-1`, `P2-03(R23)`, `P1-01(R27)`). */
    internal fun isMachineOpActiveLocked(machineId: String): Boolean =
        machineId in activeMachineOps ||
            dispatchedMachineReservations.values.any { it.machineId == machineId } ||
            isPendingMachineReservedByActiveAddLocked(machineId) ||
            machineId in pendingDemoAddReservations ||
            machineId in unresolvedManagerTransitionsById

    /** Shared canonical-name reservation query for Wave 45 rename exclusion (`P1-02(R32)`). */
    internal fun isNameReservedByPairingLocked(name: String): Boolean {
        val canon = SpatialComputerPairingModel.canonicalNameKey(name)
        if (canon.isEmpty()) return false
        return canon in unresolvedTransitionNamesByCanonicalKey ||
            activeAddReservations.values.any { res ->
                canon in res.canonicalNames || SpatialComputerPairingModel.namesEquivalent(res.addName, name)
            } ||
            pendingDemoAddReservations.values.any { res -> res.canonicalName == canon }
    }

    /** Republishes live external rename/remove canonical reservations onto [SpatialComputerPairingState] (`P2-04(R32)`). */
    internal fun publishExternalReservationsLocked() {
        val nextExternal = externalReservedCanonicalNamesLocked()
        if (nextExternal == state.value.computerPairing.externalReservedCanonicalNames) return
        state.update { st ->
            st.copy(
                computerPairing = st.computerPairing.copy(
                    externalReservedCanonicalNames = nextExternal,
                ),
            )
        }
    }

    /** Invalidates any oversized Demo Add reservation and marks local rejection tombstone when Wave 45 removes a machine (`P2-03(R23)`). */
    internal fun onExternalMachineRemovedLocked(machineId: String) {
        pendingDemoAddReservations.remove(machineId)
        everJoinedOnlineMachineIds.remove(machineId)
        recordLocallyRejectedMachineLocked(machineId, runtime.machinesRosterAuthoritySeq + 1L)
    }

    /** Ensures and returns the authoritative pending incarnation token for [machineId] under `hubStorageLock` (`P1-02(R23)`). */
    internal fun ensureAndGetPendingIncarnationLocked(machineId: String): Long? {
        val existing = pendingIncarnationById[machineId]?.token
        if (existing != null) return existing
        val row = state.value.machineById[machineId]?.takeIf { it.pending } ?: return null
        ensureSinglePendingIncarnationLocked(row)
        return pendingIncarnationById[machineId]?.token
    }

    private fun sameNamePendingIdsForLocked(ui: SpatialUiState, validName: String): MutableSet<String> {
        // P1-04(R17): O(1) indexed lookup via MachineIndex.pendingIdsByCanonicalName (zero full pending scan).
        val candidates = ui.pendingIdsForEquivalentName(validName)
        if (candidates.isEmpty()) return HashSet()
        val out = HashSet<String>(candidates.size)
        val byId = ui.machineById
        for (id in candidates) {
            val m = byId[id] ?: continue
            if (m.pending && (
                    SpatialComputerPairingModel.namesEquivalent(m.name, validName) ||
                        SpatialComputerPairingModel.namesEquivalent(m.displayName, validName)
                    )
            ) {
                out.add(id)
            }
        }
        return out
    }

    private fun isPendingMachineReservedByActiveAddLocked(
        machineId: String,
        excludeReqSeq: Long? = null,
    ): Boolean {
        val m = state.value.machineById[machineId]
        val mCanonName = m?.name?.let(SpatialComputerPairingModel::canonicalNameKey).orEmpty()
        val mCanonDisplay = m?.displayName?.let(SpatialComputerPairingModel::canonicalNameKey).orEmpty()
        for (res in activeAddReservations.values) {
            if (excludeReqSeq != null && res.reqSeq == excludeReqSeq) continue
            if (machineId in res.pendingIds) return true
            if (m != null && m.pending && (
                    (mCanonName.isNotEmpty() && mCanonName in res.canonicalNames) ||
                        (mCanonDisplay.isNotEmpty() && mCanonDisplay in res.canonicalNames) ||
                        SpatialComputerPairingModel.namesEquivalent(m.name, res.addName) ||
                        SpatialComputerPairingModel.namesEquivalent(m.displayName, res.addName)
                    )
            ) {
                return true
            }
        }
        return false
    }

    private fun hasConflictingAddReservationForNameLocked(
        validName: String,
        sameNamePendingIds: Set<String>,
        excludeReqSeq: Long? = null,
    ): Boolean {
        val canon = SpatialComputerPairingModel.canonicalNameKey(validName)
        for (res in activeAddReservations.values) {
            if (excludeReqSeq != null && res.reqSeq == excludeReqSeq) continue
            if (canon.isNotEmpty() && canon in res.canonicalNames) return true
            if (SpatialComputerPairingModel.namesEquivalent(res.addName, validName)) return true
            if (sameNamePendingIds.any { it in res.pendingIds }) return true
        }
        return false
    }

    private fun isRowDeferredByManagerTransitionLocked(machine: Machine): Boolean {
        val cp = state.value.computerPairing
        val rowMgr = SpatialMachineManagementModel.normalizeManagerOwner(machine.manager)
        unresolvedManagerTransitionsById[machine.id]?.let { tr ->
            return rowMgr != tr.expectedManager
        }
        cp.unresolvedTransitionExpectedById[machine.id]?.let { expected ->
            return rowMgr != expected
        }
        val expectedMoveMgr = panelPendingExpectedManager ?: cp.panelPendingExpectedManager ?: return false
        val targetId = panelDeferredMachineId ?: cp.machineId ?: return false
        if (machine.id != targetId) return false
        return rowMgr != expectedMoveMgr
    }

    /**
     * O(everJoined + pending) update of online-join history using the prebuilt `MachineIndex`
     * so 10,000 confirmed computers are NEVER scanned under `hubStorageLock` (`P2-07(R22)`, `P2-08(R22)`).
     */
    private fun recordObservedJoinedOnlineIndexedLocked(
        byId: Map<String, Machine>,
        pendingMachines: List<Machine>,
    ) {
        if (everJoinedOnlineMachineIds.isNotEmpty()) {
            val iter = everJoinedOnlineMachineIds.iterator()
            while (iter.hasNext()) {
                val id = iter.next()
                val row = byId[id]
                if (row != null && !row.pending) {
                    iter.remove()
                }
            }
        }
        recordObservedJoinedOnlineLocked(pendingMachines)
    }

    private fun recordObservedJoinedOnlineLocked(machines: List<Machine>) {
        for (m in machines) {
            if (!m.pending) {
                everJoinedOnlineMachineIds.remove(m.id)
            } else if (m.online) {
                everJoinedOnlineMachineIds.remove(m.id)
                everJoinedOnlineMachineIds.add(m.id)
                while (everJoinedOnlineMachineIds.size > MAX_JOINED_ONLINE_HISTORY) {
                    val iter = everJoinedOnlineMachineIds.iterator()
                    if (iter.hasNext()) {
                        val _ = iter.next()
                        iter.remove()
                    } else {
                        break
                    }
                }
            }
        }
    }

    private fun recordLocallyRejectedMachineLocked(machineId: String, rosterSeq: Long) {
        locallyRejectedRosterSeqByMachine.remove(machineId)
        locallyRejectedRosterSeqByMachine[machineId] = rosterSeq
        val iter = locallyRejectedRosterSeqByMachine.entries.iterator()
        while (locallyRejectedRosterSeqByMachine.size > MAX_RECENT_REJECTED_MACHINES && iter.hasNext()) {
            val _ = iter.next()
            iter.remove()
        }
    }

    private fun nextSessionTokenLocked(): Long = state.value.computerPairing.sessionToken + 1L

    private fun currentLiveSocketGenerationLocked(
        expectedConnection: OkHttpHubConnection?,
        allowTemporaryDegradation: Boolean = false,
    ): Long? {
        liveSocketGenerationOverrideForTest?.let { return it() }
        if (wireOverride != null) {
            val mode = state.value.workspaceMode
            val valid = if (allowTemporaryDegradation) {
                mode is WorkspaceMode.Live &&
                    mode.connectionState != ConnectionState.Revoked &&
                    mode.connectionState != ConnectionState.AppTooOld &&
                    mode.connectionState != ConnectionState.HubTooOld
            } else {
                SpatialComputerPairingModel.isLiveOnline(mode)
            }
            return if (valid) 1L else null
        }
        val conn = expectedConnection ?: runtime.activeLiveConnection ?: return null
        if (runtime.activeLiveConnection !== conn) return null
        return conn.currentHello.value?.generation
    }

    /**
     * P1-R5-02: Requires fresh machine-roster authority bound to the current authenticated socket
     * generation before permitting relink (`again`) or trust decisions (`confirm` / `reject`).
     * Production live connections strictly require `freshMachineRosterSocketGen == liveSocketGen`;
     * test wire overrides require fresh roster authority after any socket drop, reconnect, or
     * socket-generation transition.
     */
    /**
     * Synchronizes pending-computer incarnation tokens in O(pending) BEFORE management reconciliation
     * so removal/rename consent checks always see the incoming roster's fresh tokens (`P2-01(R36)`).
     * Caller MUST hold [runtime.hubStorageLock].
     */
    internal fun syncPendingIncarnationsForMachinesLocked(
        machines: List<Machine>,
        prebuiltIndex: SpatialMachineIndexHolder? = null,
    ) {
        val matchedIndex = prebuiltIndex?.matchOrNull(machines)
        val pendingNow = matchedIndex?.pendingMachines
            ?: machines.filter { it.pending }
        if (pendingNow.size <= SpatialPortPreviewModel.SYNC_INDEX_FALLBACK_SESSION_LIMIT) {
            syncPendingIncarnationsLocked(pendingNow)
        } else {
            syncPendingIncarnationsLocked(pendingNow.take(SpatialPortPreviewModel.SYNC_INDEX_FALLBACK_SESSION_LIMIT))
        }
    }

    internal fun freshMachineRosterSocketGenForTestLocked(): Long? = freshMachineRosterSocketGen

    private fun hasFreshMachineRosterAuthorityLocked(
        expectedConnection: OkHttpHubConnection?,
        expectedSocketGen: Long? = null,
        allowTemporaryDegradation: Boolean = false,
    ): Boolean {
        val ui = state.value
        if (ui.workspaceMode == WorkspaceMode.Demo && wireOverride == null) return true
        val nowSockGen = currentLiveSocketGenerationLocked(
            expectedConnection = expectedConnection,
            allowTemporaryDegradation = allowTemporaryDegradation,
        ) ?: return false
        if (expectedSocketGen != null && nowSockGen != expectedSocketGen) return false
        if (wireOverride == null) {
            return freshMachineRosterSocketGen == nowSockGen
        }
        if (freshMachineRosterSocketGen != null) {
            return freshMachineRosterSocketGen == nowSockGen
        }
        if (machineRosterInvalidated) return false
        val seenGen = lastAuthenticatedSocketGen
        if (seenGen == null) {
            lastAuthenticatedSocketGen = nowSockGen
            return true
        }
        if (seenGen != nowSockGen) {
            machineRosterInvalidated = true
            return false
        }
        return true
    }

    /**
     * Synchronizes authoritative pending-computer incarnation tokens in strict O(pending) (`P1-01(R21)`,
     * `P1-05(R22)`, `P2-07(R22)`):
     * - Iterates ONLY [pendingMachines] (never scanning confirmed computers in the full roster!).
     * - Removes absent or non-pending IDs so any later reappearance allocates a brand-new token.
     * - Allocates a brand-new token whenever an existing pending computer's monotonic continuity diverges.
     * - Monotonically merges metadata on valid updates so partial rosters never erase established identity.
     * - Reuses [cachedPendingIncarnationTokens] in O(1) when token assignments did not change.
     * Caller MUST hold [runtime.hubStorageLock].
     */
    private fun syncPendingIncarnationsLocked(pendingMachines: List<Machine>): Map<String, Long> {
        val pendingById = HashMap<String, Machine>(pendingMachines.size)
        for (row in pendingMachines) {
            if (row.pending) pendingById.putIfAbsent(row.id, row)
        }
        var tokensChanged = false
        val iter = pendingIncarnationById.entries.iterator()
        while (iter.hasNext()) {
            val entry = iter.next()
            if (entry.key !in pendingById) {
                iter.remove()
                tokensChanged = true
            }
        }
        for (row in pendingById.values) {
            val existing = pendingIncarnationById[row.id]
            if (existing == null || !existing.snapshot.matches(row)) {
                pendingIncarnationById[row.id] = MachineIncarnationEntry(
                    token = ++incarnationSeq,
                    snapshot = TargetContinuitySnapshot.of(row),
                )
                tokensChanged = true
            } else {
                existing.snapshot = existing.snapshot.merge(row)
            }
        }
        if (tokensChanged) {
            cachedPendingIncarnationTokens = buildPendingIncarnationTokensLocked()
        }
        return cachedPendingIncarnationTokens
    }

    /**
     * O(pending) incarnation snapshot for panel entry (`P2-07(R22)`): reads the prebuilt immutable
     * `pendingMachines` projection without ever traversing confirmed computers under `hubStorageLock`.
     */
    private fun ensurePendingIncarnationsForUiLocked(ui: SpatialUiState): Map<String, Long> {
        val indexed = ui.machineIndexHolder.matchOrNull(ui.machines)
        val pending = when {
            indexed != null -> indexed.pendingMachines
            ui.machines.size <= SpatialPortPreviewModel.SYNC_INDEX_FALLBACK_SESSION_LIMIT -> ui.pendingMachines
            else -> return cachedPendingIncarnationTokens
        }
        return syncPendingIncarnationsLocked(pending)
    }

    /** O(1) single-machine incarnation ensure for direct decision/relink entry (`P2-07(R22)`). */
    private fun ensureSinglePendingIncarnationLocked(machine: Machine) {
        if (!machine.pending) return
        val existing = pendingIncarnationById[machine.id]
        if (existing == null || !existing.snapshot.matches(machine)) {
            pendingIncarnationById[machine.id] = MachineIncarnationEntry(
                token = ++incarnationSeq,
                snapshot = TargetContinuitySnapshot.of(machine),
            )
            cachedPendingIncarnationTokens = buildPendingIncarnationTokensLocked()
        } else {
            existing.snapshot = existing.snapshot.merge(machine)
        }
    }

    private fun buildPendingIncarnationTokensLocked(): Map<String, Long> =
        if (pendingIncarnationById.isEmpty()) {
            emptyMap()
        } else {
            val out = HashMap<String, Long>(pendingIncarnationById.size)
            for ((k, v) in pendingIncarnationById) {
                out[k] = v.token
            }
            java.util.Collections.unmodifiableMap(out)
        }

    private fun pendingIncarnationTokensLocked(): Map<String, Long> = cachedPendingIncarnationTokens

    private var panelObservedConfirmed: Boolean = false

    private fun resetPanelIncarnationBindingLocked() {
        panelBoundIncarnation = null
        panelBoundContinuity = null
        panelTargetDisappeared = false
        panelObservedConfirmed = false
        panelPendingExpectedManager = null
        panelPendingPreMoveManager = null
        panelDeferredMachineId = null
    }

    private fun bindPanelIncarnationLocked(machine: Machine?) {
        resetPanelIncarnationBindingLocked()
        if (machine != null && machine.pending) {
            ensureSinglePendingIncarnationLocked(machine)
            val entry = pendingIncarnationById[machine.id]!!
            panelBoundIncarnation = entry.token
            panelBoundContinuity = entry.snapshot
        }
    }

    /**
     * P2-02(R21): Cancels ONLY queued (pre-wire) Add / Relink requests during temporary connection
     * degradation (`Connecting` / `WaitingForNetwork`), preserving already-dispatched requests under
     * their route/socketGen/epoch authority fences so slow pings never discard server-created codes!
     */
    private fun cancelPreWireCodeRequestLocked(): Boolean {
        val prevReq = activeCodeRequest ?: return false
        if (prevReq.dispatchedOnWire) return false
        return cancelActiveCodeRequestLocked()
    }

    private fun cancelActiveCodeRequestLocked(): Boolean {
        val prevReq = activeCodeRequest ?: return false
        codeRequestSeq += 1L
        activeCodeRequest = null
        // P1-01 & P2-04: Only release relink/Add reservations synchronously if NOT yet dispatched on the wire;
        // already-dispatched requests hold exclusion until `prepareCodeRequestLocked`'s finally block runs!
        if (prevReq.relinkMachineId != null && prevReq.relinkOpId != null &&
            !prevReq.dispatchedOnWire &&
            activeMachineOps[prevReq.relinkMachineId]?.opId == prevReq.relinkOpId
        ) {
            activeMachineOps.remove(prevReq.relinkMachineId)
        }
        if (prevReq.relinkMachineId == null && !prevReq.dispatchedOnWire) {
            if (activeAddReservations.remove(prevReq.reqSeq) != null) {
                val nextReserved = activeAddReservedCanonicalNamesLocked()
                state.update { st ->
                    st.copy(
                        computerPairing = st.computerPairing.copy(
                            activeAddReservedCanonicalNames = nextReserved,
                        ),
                    )
                }
            }
        }
        prevReq.job.cancel()
        return true
    }

    /**
     * P1-01: Cancels every queued (pre-wire) trust decision so a decision that has not yet entered
     * its HTTP call can never cross a socket-generation drop or replacement. Already-dispatched
     * decisions remain in [activeMachineOps] until completion.
     */
    private fun cancelPreWireDecisionsLocked(): Boolean {
        val preWireIds = activeMachineOps.entries
            .filter { (_, op) ->
                (op.kind == MachineOpKind.Confirm || op.kind == MachineOpKind.Reject) && !op.dispatchedOnWire
            }
            .map { it.key }
        if (preWireIds.isEmpty()) return false
        val cur = state.value.computerPairing
        var clearedPanel = false
        var clearedBlocking = false
        for (mid in preWireIds) {
            val op = activeMachineOps.remove(mid) ?: continue
            op.job?.cancel()
            if (op.source == DecisionSource.Panel && op.sessionToken == cur.sessionToken) {
                clearedPanel = true
            }
            if (op.source == DecisionSource.BlockingList && op.sessionToken == cur.sessionToken) {
                clearedBlocking = true
            }
        }
        val nextDecisionMap = decisionMapSnapshotLocked()
        state.update { st ->
            val cp = st.computerPairing
            st.copy(
                computerPairing = cp.copy(
                    answering = if (clearedPanel) null else cp.answering,
                    removingBlockingId = if (clearedBlocking) null else cp.removingBlockingId,
                    activeDecisionByMachine = nextDecisionMap,
                ),
            )
        }
        return true
    }

    private fun invalidateSocketAuthorityLocked(
        hubGen: Long,
        nextSocketGen: Long?,
        refreshOpenForm: Boolean,
    ) {
        socketAuthorityEpoch += 1L
        pollOpSeq += 1L
        pollJob?.cancel()
        pollJob = null
        rosterAuthoritySocketGen = null
        freshMachineRosterSocketGen = null
        machineRosterInvalidated = true
        lastAuthenticatedSocketGen = nextSocketGen
        cancelPreWireDecisionsLocked()
        val cancelledCode = cancelActiveCodeRequestLocked()
        if (cancelledCode) {
            val nextRelinking = relinkingMachineIdSnapshotLocked()
            state.update { st ->
                st.copy(
                    computerPairing = st.computerPairing.copy(
                        busy = false,
                        relinkingMachineId = nextRelinking,
                    ),
                )
            }
        }
        if (refreshOpenForm) {
            onManagersChangedLocked(expectedHubGen = hubGen)
        }
    }

    private fun isLiveAuthorityValidLocked(
        hubGen: Long,
        expectedConnection: OkHttpHubConnection?,
        requireAddFeature: Boolean = false,
        requireTrustFeature: Boolean = false,
    ): Boolean {
        if (runtime.lifecycleGen != hubGen) return false
        if (wireOverride != null) {
            val ui = state.value
            if (!SpatialComputerPairingModel.isLiveOnline(ui.workspaceMode)) return false
            if (liveSocketGenerationOverrideForTest != null && liveSocketGenerationOverrideForTest?.invoke() == null) {
                return false
            }
            if (requireAddFeature && MachinesAddFeature !in ui.hubFeatures) return false
            if (requireTrustFeature && MachineTrustFeature !in ui.hubFeatures) return false
            return true
        }
        val conn = expectedConnection ?: return false
        if (runtime.activeLiveConnection !== conn) return false
        if (runtime.terminalHttpIncompatible) return false
        if (conn.state.value != ConnectionState.Online) return false
        // P1-R4-01 & P1-01: Require an active authenticated socket hello AND bound HubRoute.
        if (conn.currentHello.value?.generation == null) return false
        if (conn.route.value == null) return false
        val features = conn.serverFeatures.value
        if (requireAddFeature && MachinesAddFeature !in features) return false
        if (requireTrustFeature && MachineTrustFeature !in features) return false
        return true
    }

    /**
     * Completion authority check for ALREADY-DISPATCHED Add / Relink requests (`P1-03(R22)`):
     * separates new-operation admission (requiring `Online`) from completion acceptance so temporary
     * ping degradation (`Connecting` / `Reconnecting` / `WaitingForNetwork`) on the exact same
     * authenticated socket, route, authority epoch, and feature set NEVER discards a server-created
     * pairing code, while terminal states (`Revoked`, `AppTooOld`, `HubTooOld`, `terminalHttpIncompatible`)
     * remain strictly rejected!
     */
    private fun isLiveDispatchedCompletionValidLocked(
        hubGen: Long,
        expectedConnection: OkHttpHubConnection?,
        requireAddFeature: Boolean = false,
        requireTrustFeature: Boolean = false,
    ): Boolean {
        if (runtime.lifecycleGen != hubGen) return false
        if (runtime.terminalHttpIncompatible) return false
        if (wireOverride != null) {
            val liveMode = state.value.workspaceMode as? WorkspaceMode.Live ?: return false
            if (liveMode.connectionState == ConnectionState.Revoked ||
                liveMode.connectionState == ConnectionState.AppTooOld ||
                liveMode.connectionState == ConnectionState.HubTooOld
            ) {
                return false
            }
            if (liveSocketGenerationOverrideForTest != null && liveSocketGenerationOverrideForTest?.invoke() == null) {
                return false
            }
            if (requireAddFeature && MachinesAddFeature !in state.value.hubFeatures) return false
            if (requireTrustFeature && MachineTrustFeature !in state.value.hubFeatures) return false
            return true
        }
        val conn = expectedConnection ?: return false
        if (runtime.activeLiveConnection !== conn) return false
        val connState = conn.state.value
        if (connState == ConnectionState.Revoked ||
            connState == ConnectionState.AppTooOld ||
            connState == ConnectionState.HubTooOld
        ) {
            return false
        }
        if (conn.currentHello.value?.generation == null) return false
        if (conn.route.value == null) return false
        val features = conn.serverFeatures.value
        if (requireAddFeature && MachinesAddFeature !in features) return false
        if (requireTrustFeature && MachineTrustFeature !in features) return false
        return true
    }

    private fun canAddLiveNowLocked(): Boolean {
        val ui = state.value
        if (ui.workspaceMode == WorkspaceMode.Demo && wireOverride == null) return true
        if (wireOverride != null) {
            return SpatialComputerPairingModel.isLiveOnline(ui.workspaceMode) &&
                currentLiveSocketGenerationLocked(null) != null &&
                MachinesAddFeature in ui.hubFeatures
        }
        val conn = runtime.activeLiveConnection ?: return false
        if (runtime.terminalHttpIncompatible) return false
        return conn.state.value == ConnectionState.Online &&
            conn.currentHello.value?.generation != null &&
            conn.route.value != null &&
            MachinesAddFeature in conn.serverFeatures.value
    }

    private fun canDecideTrustLiveNowLocked(): Boolean {
        val ui = state.value
        if (ui.workspaceMode == WorkspaceMode.Demo && wireOverride == null) return true
        if (wireOverride != null) {
            return SpatialComputerPairingModel.isLiveOnline(ui.workspaceMode) &&
                currentLiveSocketGenerationLocked(null) != null &&
                MachineTrustFeature in ui.hubFeatures
        }
        val conn = runtime.activeLiveConnection ?: return false
        if (runtime.terminalHttpIncompatible) return false
        return conn.state.value == ConnectionState.Online &&
            conn.currentHello.value?.generation != null &&
            conn.route.value != null &&
            MachineTrustFeature in conn.serverFeatures.value
    }

    /** True only when the Machines workbench is mounted, visible, and the app is in the foreground. */
    internal fun isPollingVisibleLocked(): Boolean {
        if (!appForeground) return false
        if (runtime.attachedMachinesWorkbenches.isEmpty()) return false
        val ui = state.value
        return ui.activeWebDestination == HubWebDestination.Machines &&
            !ui.settingsOpen &&
            !ui.forceWebParity
    }

    internal fun isWaitingLoopActiveForTest(): Boolean = synchronized(runtime.hubStorageLock) {
        waitingLoopJob?.isActive == true
    }

    private fun decisionMapSnapshotLocked(
        machinesById: Map<String, Machine> = state.value.machineById,
    ): Map<String, SpatialComputerPairOutcome> =
        buildMap {
            // P2-04: Project outstanding dispatched Confirm/Reject reservations for any pending or
            // transiently omitted computer (never for an already-confirmed computer!) so a computer
            // that reappears pending while its wire mutation still runs keeps visible busy state!
            for (res in dispatchedMachineReservations.values) {
                val live = machinesById[res.machineId]
                if (live != null && !live.pending) continue
                when (res.kind) {
                    MachineOpKind.Confirm -> put(res.machineId, SpatialComputerPairOutcome.Confirmed)
                    MachineOpKind.Reject -> put(res.machineId, SpatialComputerPairOutcome.Rejected)
                    MachineOpKind.Relink -> Unit
                }
            }
            for ((mid, op) in activeMachineOps) {
                when (op.kind) {
                    MachineOpKind.Confirm -> put(mid, SpatialComputerPairOutcome.Confirmed)
                    MachineOpKind.Reject -> put(mid, SpatialComputerPairOutcome.Rejected)
                    MachineOpKind.Relink -> Unit
                }
            }
        }

    private fun relinkingMachineIdSnapshotLocked(): String? =
        activeMachineOps.values.firstOrNull { it.kind == MachineOpKind.Relink }?.machineId
            ?: dispatchedMachineReservations.values.firstOrNull { it.kind == MachineOpKind.Relink }?.machineId

    /**
     * Cancels ONLY panel-view jobs (undispatched code request, roster load, countdown loop, machine poll)
     * when closing or replacing a panel (`P1-03`, `P1-R3-02`, `P1-02(R17)`).
     * Already-dispatched confirm/reject AND already-dispatched Add/Relink mutations stay alive and retain
     * their reservations until completion so closing a panel NEVER cancels an in-flight server mutation
     * (only `clearLocked()` on hub teardown passes `cancelDispatched = true`!).
     */
    private fun cancelPanelViewJobsLocked(cancelDispatched: Boolean = false) {
        codeRequestSeq += 1L
        rosterRequestSeq += 1L
        pollOpSeq += 1L
        val prevReq = activeCodeRequest
        activeCodeRequest = null
        if (prevReq != null) {
            if (!prevReq.dispatchedOnWire || cancelDispatched) {
                if (prevReq.relinkMachineId != null && prevReq.relinkOpId != null &&
                    !prevReq.dispatchedOnWire &&
                    activeMachineOps[prevReq.relinkMachineId]?.opId == prevReq.relinkOpId
                ) {
                    activeMachineOps.remove(prevReq.relinkMachineId)
                }
                if (prevReq.relinkMachineId == null && !prevReq.dispatchedOnWire) {
                    activeAddReservations.remove(prevReq.reqSeq)
                }
                prevReq.job.cancel()
            } else {
                // P1-02(R17): Detach already-dispatched Add/Relink from panel presentation while
                // letting the wire call complete and hold its reservation cleanly!
                detachedDispatchedCodeRequests[prevReq.reqSeq] = prevReq
            }
        }
        if (cancelDispatched) {
            detachedDispatchedCodeRequests.values.forEach { it.job.cancel() }
            detachedDispatchedCodeRequests.clear()
        }
        // P1-03(R18): Cancel and remove undispatched Panel / BlockingList decisions belonging to the
        // closing panel session so replacing/closing a panel before `ioDispatcher` entry NEVER later
        // dispatches a stale Confirm/Reject! Preserve already-dispatched ops & independent InlineCard ops.
        val closingSessionToken = state.value.computerPairing.sessionToken
        val undispatchedPanelOpIds = activeMachineOps.entries
            .filter { (_, op) ->
                (op.source == DecisionSource.Panel || op.source == DecisionSource.BlockingList) &&
                    op.sessionToken == closingSessionToken &&
                    (!op.dispatchedOnWire || cancelDispatched)
            }
            .map { it.key }
        for (mid in undispatchedPanelOpIds) {
            val removed = activeMachineOps.remove(mid)
            if (removed != null) {
                if (activeBlockingListOpId == removed.opId) {
                    activeBlockingListOpId = null
                }
                removed.job?.cancel()
            }
        }
        rosterJob?.cancel()
        rosterJob = null
        waitingLoopJob?.cancel()
        waitingLoopJob = null
        pollJob?.cancel()
        pollJob = null
    }

    /** Clears all pairing jobs and scrubs one-time codes from memory. Caller MUST hold [runtime.hubStorageLock]. */
    fun clearLocked() {
        cancelPanelViewJobsLocked(cancelDispatched = true)
        activeMachineOps.values.forEach { it.job?.cancel() }
        activeMachineOps.clear()
        dispatchedMachineReservations.clear()
        activeAddReservations.clear()
        pendingDemoAddReservations.clear()
        pendingIncarnationById.clear()
        cachedPendingIncarnationTokens = emptyMap()
        clearUnresolvedTransitionsLocked()
        resetPanelIncarnationBindingLocked()
        locallyRejectedRosterSeqByMachine.clear()
        everJoinedOnlineMachineIds.clear()
        tooManyPendingBaselineIds = null
        tooManyPendingBaselineCount = null
        activeBlockingListOpId = null
        rosterAuthoritySocketGen = null
        freshMachineRosterSocketGen = null
        lastAuthenticatedSocketGen = null
        machineRosterInvalidated = false
        socketAuthorityEpoch += 1L
        wasPollingVisible = false
        val nextToken = nextSessionTokenLocked()
        val hubGen = runtime.lifecycleGen
        state.update {
            it.copy(
                computerPairing = SpatialComputerPairingState(
                    hubGeneration = hubGen,
                    sessionToken = nextToken,
                    nowMs = clock(),
                ),
            )
        }
    }

    /** Caller MUST hold [runtime.hubStorageLock]. */
    fun invalidateOnLiveRevocationLocked() {
        clearLocked()
    }

    /**
     * Invalidates cached multi-assistant roster authority when `ManagersEvent` arrives or after a
     * socket reconnect (`P1-01`, `P1-R3-01`, `P2-02`). Cancels queued (pre-wire) Add requests while
     * preserving already-dispatched Add calls so routine assistant count notifications never discard
     * a server-created one-time code.
     * Caller MUST hold [runtime.hubStorageLock].
     */
    fun onManagersChangedLocked(expectedHubGen: Long? = null) {
        val hubGen = runtime.lifecycleGen
        if (expectedHubGen != null && expectedHubGen != hubGen) return
        val ui = state.value
        if (ui.workspaceMode == WorkspaceMode.Demo && wireOverride == null) return
        rosterAuthoritySocketGen = null
        rosterRequestSeq += 1L
        rosterJob?.cancel()
        rosterJob = null
        // P1-R5-01 & P2-02: Cancel queued (pre-wire) Add requests on manager changes, but do NOT
        // discard an Add request already dispatched on the wire (routine ManagersEvent count updates).
        val curReq = activeCodeRequest
        val cancelledAdd = if (curReq != null && curReq.relinkMachineId == null && !curReq.dispatchedOnWire) {
            cancelActiveCodeRequestLocked()
        } else {
            false
        }
        val cur = ui.computerPairing
        val isOpenForm = cur.panelOpen && cur.mode == SpatialComputerPairingMode.Add && cur.code == null
        val isOnline = isLiveAuthorityValidLocked(hubGen, runtime.activeLiveConnection, requireAddFeature = false)
        val nextRosterState = when {
            isOpenForm && isOnline -> SpatialRosterLoadState.Loading
            isOpenForm -> SpatialRosterLoadState.Failed
            else -> SpatialRosterLoadState.Unloaded
        }
        state.update { st ->
            st.copy(
                computerPairing = st.computerPairing.copy(
                    busy = if (cancelledAdd) false else st.computerPairing.busy,
                    rosterLoadState = nextRosterState,
                    rosterErrorKind = if (nextRosterState == SpatialRosterLoadState.Failed) {
                        SpatialComputerPairingErrorKind.Offline
                    } else {
                        null
                    },
                    rosterErrorDetail = null,
                    managerRoster = null,
                ),
            )
        }
        if (isOpenForm && isOnline) {
            refreshRosterLocked(hubGen = hubGen, sessionToken = cur.sessionToken)
        }
    }

    /**
     * Reconciles authenticated WebSocket hello drop or replacement (`P1-R4-01`, `P1-R4-03`, `P1-R5-01`,
     * `P1-R5-02`, `P2-R5-03`):
     * - Immediately invalidates cached manager-roster and machine-roster authority, cancels pre-disconnect
     *   machine polls and queued code requests, and advances [socketAuthorityEpoch].
     * - Keeps [waitingLoopJob] running locally while visible so pairing-code countdown expiry continues
     *   independently of network polling during socket outages (`P2-R5-03`).
     * Caller MUST hold [runtime.hubStorageLock].
     */
    fun onSocketHelloChangedLocked(
        hubGen: Long,
        connection: OkHttpHubConnection?,
        socketGen: Long?,
    ) {
        if (runtime.lifecycleGen != hubGen) return
        if (connection != null && wireOverride == null && runtime.activeLiveConnection !== connection) return
        if (socketGen != null && socketGen == lastAuthenticatedSocketGen) return
        invalidateSocketAuthorityLocked(
            hubGen = hubGen,
            nextSocketGen = socketGen,
            refreshOpenForm = true,
        )
        if (socketGen != null) {
            reconcilePollingVisibilityLocked()
        }
    }

    /**
     * Reconciles live socket connection state transitions (`P1-R3-01`, `P1-R4-03`):
     * - On disconnect (`connState != Online`): cancels polls and invalidates cached roster authority.
     * - On reconnect (`connState == Online`): cancels stale polls and refreshes an open Add form.
     * Caller MUST hold [runtime.hubStorageLock].
     */
    fun onConnectionStateChangedLocked(hubGen: Long, connState: ConnectionState) {
        if (runtime.lifecycleGen != hubGen) return
        if (connState == ConnectionState.Revoked) {
            invalidateOnLiveRevocationLocked()
            return
        }
        pollOpSeq += 1L
        pollJob?.cancel()
        pollJob = null
        if (connState != ConnectionState.Online) {
            cancelPreWireDecisionsLocked()
            // P2-02(R21): Cancel only queued (pre-wire) Add/Relink on temporary degradation (`Connecting` /
            // `WaitingForNetwork`); retain already-dispatched requests under their existing authority fences!
            val cancelled = cancelPreWireCodeRequestLocked()
            if (cancelled) {
                val nextRelinking = relinkingMachineIdSnapshotLocked()
                state.update { st ->
                    st.copy(
                        computerPairing = st.computerPairing.copy(
                            busy = false,
                            relinkingMachineId = nextRelinking,
                        ),
                    )
                }
            }
        }
        onManagersChangedLocked(expectedHubGen = hubGen)
    }

    /** Caller MUST hold [runtime.hubStorageLock]. */
    fun onSocketReconnectedLocked(hubGen: Long, readySockGen: Long? = null) {
        if (runtime.lifecycleGen != hubGen) return
        val effectiveSockGen = readySockGen ?: currentLiveSocketGenerationLocked(runtime.activeLiveConnection)
        invalidateSocketAuthorityLocked(
            hubGen = hubGen,
            nextSocketGen = effectiveSockGen,
            refreshOpenForm = true,
        )
    }

    /**
     * Suspends polling whenever Machines workbench is detached/hidden or the app is backgrounded,
     * preserving panel state; when visible again, catches up countdown, performs ONE immediate
     * catch-up poll (`P2-01`), and resumes periodic polling cleanly.
     * Caller MUST hold [runtime.hubStorageLock].
     */
    fun reconcilePollingVisibilityLocked(foreground: Boolean? = null) {
        if (foreground != null) {
            appForeground = foreground
        }
        val hubGen = runtime.lifecycleGen
        val cur = state.value.computerPairing
        val nowVisible = isPollingVisibleLocked()
        val becameVisible = !wasPollingVisible && nowVisible
        wasPollingVisible = nowVisible
        if (!nowVisible) {
            waitingLoopJob?.cancel()
            waitingLoopJob = null
            pollOpSeq += 1L
            pollJob?.cancel()
            pollJob = null
            return
        }
        if (cur.panelOpen && cur.outcome == null && cur.machineId != null) {
            tickOnceLocked()
            val uiAfter = state.value
            val updated = uiAfter.computerPairing
            val stg = SpatialComputerPairingModel.stageForResolvedMachine(
                updated,
                SpatialComputerPairingModel.resolveMachineIndexed(updated, uiAfter.machineById),
            )
            if (isStagePollingActive(stg)) {
                if (waitingLoopJob?.isActive != true) {
                    ensureWaitingLoopLocked(hubGen = hubGen, sessionToken = updated.sessionToken)
                }
                if (becameVisible) {
                    launchPollLocked(hubGen)
                }
            }
        }
    }

    /**
     * Prepares machine-roster reconciliation for active pairing state (`P2-R5-01`):
     * updates socket-bound machine roster authority, cancels resolved ops/polls/loops under
     * [runtime.hubStorageLock], and returns a pure [SpatialUiState] transform so callers commit
     * `machines`, management, telemetry, pairing, and port preview in ONE atomic `state.update`.
     * Caller MUST hold [runtime.hubStorageLock].
     */
    internal fun prepareMachinesReconcileLocked(
        machines: List<Machine>,
        sourceSocketGen: Long? = null,
        prebuiltIndex: SpatialMachineIndexHolder? = null,
        preserveLiveAuthority: Boolean = false,
    ): (SpatialUiState) -> SpatialUiState {
        val ui = state.value
        val isLive = !(ui.workspaceMode == WorkspaceMode.Demo && wireOverride == null)
        // P2-05(R31): Optimistic local mutations preserve existing pairing roster authority without
        // granting fresh authority or invalidating an already-fresh live socket roster!
        if (isLive && !preserveLiveAuthority) {
            val liveSockGen = currentLiveSocketGenerationLocked(runtime.activeLiveConnection)
            val resolvedSourceGen = sourceSocketGen ?: if (wireOverride != null) liveSockGen else null
            if (resolvedSourceGen != null && liveSockGen != null && resolvedSourceGen == liveSockGen) {
                freshMachineRosterSocketGen = resolvedSourceGen
                lastAuthenticatedSocketGen = resolvedSourceGen
                machineRosterInvalidated = false
            } else if (wireOverride == null) {
                freshMachineRosterSocketGen = null
                machineRosterInvalidated = true
            }
        }
        val current = ui.computerPairing
        // P1-R4-05, P2-07(R22) & P2-08(R22): Reuse shared prebuilt MachineIndex (built off-lock on IO worker)
        // so reconciliation NEVER scans 10,000 confirmed machines under `hubStorageLock`!
        val matchedIndex = prebuiltIndex?.matchOrNull(machines)
        val byId = matchedIndex?.byId ?: SpatialComputerPairingModel.indexMachinesFirstById(machines)
        val pendingNow = matchedIndex?.pendingMachines ?: byId.values.filter { it.pending }
        val currentPendingIds = matchedIndex?.pendingMachineIds
            ?: pendingNow.mapTo(HashSet(pendingNow.size)) { it.id }
        // P1-01(R21) & P2-07(R22): Synchronize pending-computer incarnation tokens in strict O(pending)!
        val nextIncarnationMap = if (pendingNow.size <= SpatialPortPreviewModel.SYNC_INDEX_FALLBACK_SESSION_LIMIT) {
            syncPendingIncarnationsLocked(pendingNow)
        } else {
            // P2-09(R24): Cap synchronous pending-incarnation synchronization under lock to <= 64 entries.
            syncPendingIncarnationsLocked(pendingNow.take(SpatialPortPreviewModel.SYNC_INDEX_FALLBACK_SESSION_LIMIT))
        }
        // P1-03, P2-07(R22) & P1-01(R25): Update online-join history in O(everJoined + pending),
        // excluding any stale pre-move owner row deferred during a manager transition!
        // P1-01(R27): Retire any unresolved per-machine manager transition ONLY when an authoritative
        // roster delivers the expected manager owner (never on panel closure or replacement!).
        val resolvedTransitionsInPass = HashMap<String, UnresolvedManagerTransition>()
        if (unresolvedManagerTransitionsById.isNotEmpty()) {
            val resolvedIds = ArrayList<String>()
            val observedUnresolved = ArrayList<Pair<String, Machine>>()
            for ((trId, tr) in unresolvedManagerTransitionsById) {
                val row = byId[trId] ?: continue
                if (SpatialMachineManagementModel.normalizeManagerOwner(row.manager) == tr.expectedManager) {
                    resolvedIds.add(trId)
                    resolvedTransitionsInPass[trId] = tr
                    // P1-03(R37) & P2-01(R38): Preserve enriched pre-move continuity metadata even when
                    // the panel is closed, excluding transitions with established prior confirmation!
                    if (row.pending && !tr.sawNonPending) {
                        val trSnap = tr.continuitySnapshot
                        if (trSnap != null && trSnap.copyWithManager(row.manager).matches(row)) {
                            val enrichedSnap = trSnap.copyWithManager(row.manager).merge(row)
                            pendingIncarnationById[trId]?.let { entry ->
                                pendingIncarnationById[trId] = MachineIncarnationEntry(
                                    token = entry.token,
                                    snapshot = entry.snapshot.mergeSnapshot(enrichedSnap),
                                )
                            }
                        }
                    }
                } else {
                    observedUnresolved.add(trId to row)
                }
            }
            for (resolvedId in resolvedIds) {
                removeUnresolvedTransitionLocked(resolvedId)
            }
            // P1-02(R30): Accumulate canonical names from every observed unresolved row so renamed
            // aliases remain excluded even after a subsequent temporary roster omission!
            for ((trId, row) in observedUnresolved) {
                absorbUnresolvedTransitionNamesLocked(trId, row)
            }
        }
        val historyEligiblePending = if (unresolvedManagerTransitionsById.isEmpty() &&
            (panelPendingExpectedManager ?: current.panelPendingExpectedManager) == null
        ) {
            pendingNow
        } else {
            pendingNow.filterNot(::isRowDeferredByManagerTransitionLocked)
        }
        recordObservedJoinedOnlineIndexedLocked(byId, historyEligiblePending)
        // P1-01, P2-01, P2-03, P1-03(R16), P2-08(R22) & P2-03(R31): Record an O(1) immutable map reference
        // for each roster seen while an Add request is in flight, marking overflow fail-closed once capped!
        activeCodeRequest?.takeIf { it.relinkMachineId == null }?.let { req ->
            if (req.observedRostersAfterStart.size < MAX_OBSERVED_ROSTERS_PER_ADD) {
                req.observedRostersAfterStart.add(byId)
            } else {
                req.observationOverflow.overflowed = true
            }
        }
        for (detached in detachedDispatchedCodeRequests.values) {
            if (detached.relinkMachineId == null) {
                if (detached.observedRostersAfterStart.size < MAX_OBSERVED_ROSTERS_PER_ADD) {
                    detached.observedRostersAfterStart.add(byId)
                } else {
                    detached.observationOverflow.overflowed = true
                }
            }
        }
        // P1-02(R31): Accumulate canonical aliases for BOTH reserved IDs (surviving rename before omission!)
        // and newly matching pending rows throughout active/detached Add lifetimes!
        if (activeAddReservations.isNotEmpty()) {
            for (res in activeAddReservations.values) {
                for (pid in res.pendingIds) {
                    byId[pid]?.let { row ->
                        res.canonicalNames.addAll(canonicalNamesForTransition(row))
                    }
                }
                for (m in pendingNow) {
                    val mAliases = canonicalNamesForTransition(m)
                    val matchesId = m.id in res.pendingIds
                    val matchesAlias = mAliases.any { it in res.canonicalNames } ||
                        SpatialComputerPairingModel.namesEquivalent(m.name, res.addName) ||
                        SpatialComputerPairingModel.namesEquivalent(m.displayName, res.addName)
                    if (matchesId || matchesAlias) {
                        res.pendingIds.add(m.id)
                        res.canonicalNames.addAll(mAliases)
                    }
                }
            }
        }
        // P2-03(R23), P2-02(R25) & P2-05(R26): Promote reservations to observed upon first appearance in
        // the roster, and retire only when a previously observed machine has subsequently been removed!
        if (pendingDemoAddReservations.isNotEmpty()) {
            val resIter = pendingDemoAddReservations.entries.iterator()
            while (resIter.hasNext()) {
                val res = resIter.next().value
                if (res.machineId in byId) {
                    res.everObservedInRoster = true
                } else if (res.everObservedInRoster) {
                    resIter.remove()
                }
            }
        }
        // P1-2, P1-03(R19), P1-01(R20), P2-03(R20), P1-05(R22) & P1-01(R23): Refresh normalized names and track
        // target-machine monotonic incarnation continuity AND token identity across authoritative rosters!
        for ((mid, op) in activeMachineOps) {
            val row = byId[mid]
            row?.let { op.normalizedNames.addAll(normalizedNamesForMachine(it)) }
            val snap = op.targetContinuity
            if (snap != null) {
                if (row == null) {
                    op.disappearedInAuthoritativeRoster = true
                } else {
                    val replacedAfterAbsence = op.disappearedInAuthoritativeRoster
                    val mismatch = !snap.matches(row)
                    val rejectSawNonPending = op.kind == MachineOpKind.Reject && !row.pending
                    val liveIncarnation = if (row.pending) pendingIncarnationById[mid]?.token else null
                    val incarnationRotated = row.pending &&
                        op.targetIncarnation != null &&
                        liveIncarnation != null &&
                        liveIncarnation != op.targetIncarnation
                    if (replacedAfterAbsence || mismatch || rejectSawNonPending || incarnationRotated) {
                        op.continuityAmbiguous = true
                    } else {
                        op.targetContinuity = snap.merge(row)
                    }
                }
            }
        }
        for (res in dispatchedMachineReservations.values) {
            byId[res.machineId]?.let { res.normalizedNames.addAll(normalizedNamesForMachine(it)) }
        }
        val resolvedOpIds = activeMachineOps.entries
            .filter { (mid, op) ->
                val m = byId[mid]
                val queuedIdentityChanged = !op.dispatchedOnWire && op.continuityAmbiguous
                when (op.kind) {
                    // P1-01 & P1-01(R20): Cancel queued Confirm on disappearance or incarnation mismatch;
                    // keep already-dispatched Confirm owned across omission so completion converges authoritatively!
                    MachineOpKind.Confirm ->
                        queuedIdentityChanged || (!op.dispatchedOnWire && m == null) || (m != null && !m.pending)
                    MachineOpKind.Reject ->
                        queuedIdentityChanged || m == null
                    // P1-02, P1-03, P1-01(R14), P2-01(R19) & P2-03(R20): Cancel queued Relink on omission or
                    // incarnation change; scope panel-derived `joinedOnline` strictly to `current.machineId == mid`
                    // and preserve dispatched Relink reservations across transient omission!
                    MachineOpKind.Relink ->
                        queuedIdentityChanged ||
                            (!op.dispatchedOnWire && m == null) ||
                            (m != null && (!m.pending || m.online || m.errorCode != "never_connected")) ||
                            (current.panelOpen && current.machineId == mid && current.joinedOnline) ||
                            mid in everJoinedOnlineMachineIds
                }
            }
            .map { it.key }

        var removedPanelDecision = false
        var removedBlockingOp = false
        var invalidatedPanelRelink = false
        for (mid in resolvedOpIds) {
            val op = activeMachineOps[mid] ?: continue
            val m = byId[mid]
            // P2-04, P1-02 & P2-01(R19):
            // - Keep an already-dispatched relink's exclusion entry until its wire call exits
            //   whenever the machine is omitted (`m == null`) or still pending so Confirm/Reject cannot race it.
            // - Keep an already-dispatched reject alive and reserved until its HTTP ack returns so we ONLY
            //   retire `everJoinedOnlineMachineIds` upon affirmative hub confirmation (`ok == true`), NEVER on
            //   an ambiguous roster omission or cancellation of an undispatched rejection!
            val holdDispatchedRelink = op.kind == MachineOpKind.Relink && op.dispatchedOnWire && (m == null || m.pending)
            val holdDispatchedReject = op.kind == MachineOpKind.Reject && op.dispatchedOnWire
            if (!holdDispatchedRelink && !holdDispatchedReject) {
                activeMachineOps.remove(mid)
            }
            if (!holdDispatchedReject && !holdDispatchedRelink) {
                op.job?.cancel()
            }
            when (op.kind) {
                MachineOpKind.Relink -> {
                    // P1-R3-02 & P1-02(R17): Only invalidate activeCodeRequest when its relinkOpId matches this op;
                    // if already dispatched on the wire (`holdDispatchedRelink`), detach it so hub teardown tracks it!
                    val curReq = activeCodeRequest
                    if (curReq != null && curReq.relinkOpId == op.opId) {
                        codeRequestSeq += 1L
                        activeCodeRequest = null
                        if (holdDispatchedRelink) {
                            detachedDispatchedCodeRequests[curReq.reqSeq] = curReq
                        }
                        if (curReq.sessionToken == current.sessionToken) {
                            invalidatedPanelRelink = true
                        }
                    }
                }
                MachineOpKind.Confirm, MachineOpKind.Reject -> {
                    if (op.source == DecisionSource.Panel && op.sessionToken == current.sessionToken) {
                        removedPanelDecision = true
                    }
                    // P2-02: Clear `removingBlockingId` ONLY when this exact operation still owns the blocking marker!
                    if (op.source == DecisionSource.BlockingList &&
                        op.sessionToken == current.sessionToken &&
                        activeBlockingListOpId == op.opId &&
                        current.removingBlockingId == op.machineId
                    ) {
                        activeBlockingListOpId = null
                        removedBlockingOp = true
                    }
                }
            }
        }

        // P1-03(R15): Preserve unacknowledged inline failures across transient roster omissions (`m == null`);
        // prune ONLY once a computer is authoritatively confirmed (`!m.pending`)!
        val prunedErrors = current.inlineCardErrorByMachine.filterKeys { mid ->
            val live = byId[mid]
            live == null || live.pending
        }
        val prunedDetachedFailures = current.blockingRemovalFailures.filterNot { failure ->
            val live = byId[failure.machineId]
            live != null && !live.pending
        }
        // P2-06, P2-02 & P2-03: Hub enforces its 3-pending cap across ALL pending computers, including unlisted ones
        // under offline managers. Derive pending IDs strictly from the deduplicated first-occurrence roster and
        // require a genuine net reduction in visible pending cardinality below the observed baseline count!
        val clearTooMany = evaluateAndUpdateTooManyBaselineLocked(
            currentlyBlocked = current.tooManyPending,
            currentPendingIds = currentPendingIds,
            removedBlockingOp = removedBlockingOp,
        )

        val trackedId = current.machineId
        if (trackedId == null) {
            val nextDecisionMap = decisionMapSnapshotLocked(byId)
            val nextRelinkingId = relinkingMachineIdSnapshotLocked()
            val finalTransitionsMap = unresolvedTransitionExpectedMapLocked()
            val finalTransitionNames = unresolvedTransitionCanonicalNamesLocked()
            val finalAddReservedNames = activeAddReservedCanonicalNamesLocked()
            val finalExternalReservedNames = externalReservedCanonicalNamesLocked()
            if (prunedErrors == current.inlineCardErrorByMachine &&
                prunedDetachedFailures == current.blockingRemovalFailures &&
                nextDecisionMap == current.activeDecisionByMachine &&
                nextRelinkingId == current.relinkingMachineId &&
                nextIncarnationMap == current.pendingIncarnationById &&
                finalTransitionsMap == current.unresolvedTransitionExpectedById &&
                finalTransitionNames == current.unresolvedTransitionCanonicalNames &&
                finalAddReservedNames == current.activeAddReservedCanonicalNames &&
                finalExternalReservedNames == current.externalReservedCanonicalNames &&
                !removedPanelDecision &&
                !removedBlockingOp &&
                !clearTooMany &&
                !invalidatedPanelRelink &&
                current.polledMachines == null
            ) {
                return { it }
            }
            return { st ->
                val cp = st.computerPairing
                // P1-02: Clear ONLY cap-related errors when the pending cap lifts; never erase unrelated failures.
                val clearTooManyErr = clearTooMany && cp.errorKind == SpatialComputerPairingErrorKind.TooManyPending
                st.copy(
                    computerPairing = cp.copy(
                        polledMachines = null,
                        busy = if (invalidatedPanelRelink) false else cp.busy,
                        answering = if (removedPanelDecision) null else cp.answering,
                        removingBlockingId = if (removedBlockingOp) null else cp.removingBlockingId,
                        tooManyPending = if (clearTooMany) false else cp.tooManyPending,
                        errorKind = if (clearTooManyErr) null else cp.errorKind,
                        errorDetail = if (clearTooManyErr) null else cp.errorDetail,
                        relinkingMachineId = nextRelinkingId,
                        activeDecisionByMachine = nextDecisionMap,
                        inlineCardErrorByMachine = prunedErrors,
                        blockingRemovalFailures = prunedDetachedFailures,
                        pendingIncarnationById = nextIncarnationMap,
                        unresolvedTransitionExpectedById = finalTransitionsMap,
                        unresolvedTransitionCanonicalNames = finalTransitionNames,
                        activeAddReservedCanonicalNames = finalAddReservedNames,
                        externalReservedCanonicalNames = finalExternalReservedNames,
                    ),
                )
            }
        }

        val matched = byId[trackedId]
        // P1-01(R21), P1-05(R22), P2-03(R22), P2-01(R23) & P2-02(R23): Track open-panel monotonic incarnation
        // continuity across authoritative rosters while outcome is unsettled, evaluating disappearance AND
        // identity divergence BEFORE branching on `matched.pending` so even an already-confirmed replacement B
        // sharing the same ID NEVER shows Connected on A's panel!
        var nextPanelContinuityLost = current.panelContinuityLost
        var deferOldManagerRow = false
        // P2-02(R26): Restore hydrated transition fields BEFORE branching on row presence so an omitted
        // roster row never erases published deferral expectations!
        val expectedMoveMgr = panelPendingExpectedManager ?: current.panelPendingExpectedManager
        val preMoveMgr = panelPendingPreMoveManager ?: current.panelPendingPreMoveManager
        if (expectedMoveMgr != null && panelPendingExpectedManager == null) {
            panelPendingExpectedManager = expectedMoveMgr
            panelPendingPreMoveManager = preMoveMgr
            if (panelDeferredMachineId == null) panelDeferredMachineId = trackedId
        }
        if (!nextPanelContinuityLost && current.outcome == null) {
            val boundToken = panelBoundIncarnation
            if (boundToken == null) {
                if (matched == null) {
                    // P2-01(R30): Do NOT flag target disappearance while awaiting an expected manager move!
                    if (current.seenInList && expectedMoveMgr == null) {
                        panelTargetDisappeared = true
                    }
                } else if (expectedMoveMgr != null) {
                    val rowMgr = SpatialMachineManagementModel.normalizeManagerOwner(matched.manager)
                    if (rowMgr == expectedMoveMgr) {
                        val trObj = unresolvedManagerTransitionsById[trackedId] ?: resolvedTransitionsInPass[trackedId]
                        val trSnap = trObj?.continuitySnapshot
                        val trSawConfirmed = trObj?.sawNonPending == true
                        val moveIdentityValid = trSnap == null || trSnap.copyWithManager(matched.manager).matches(matched)
                        panelPendingExpectedManager = null
                        panelPendingPreMoveManager = null
                        panelDeferredMachineId = null
                        panelTargetDisappeared = false
                        removeUnresolvedTransitionLocked(trackedId)
                        // P1-02(R33), P1-02(R34), P1-03(R35) & P1-02(R36): Reject diverged replacements AND prior
                        // confirmation (including reconstructed persistent transitions!) before accepting pending B!
                        if (!moveIdentityValid) {
                            nextPanelContinuityLost = true
                        } else if (matched.pending) {
                            if (panelObservedConfirmed || trSawConfirmed) {
                                nextPanelContinuityLost = true
                            } else {
                                val mergedSnap = trSnap?.copyWithManager(matched.manager)?.merge(matched)
                                    ?: TargetContinuitySnapshot.of(matched)
                                bindPanelIncarnationLocked(matched)
                                panelBoundContinuity = mergedSnap
                                pendingIncarnationById[matched.id]?.let { entry ->
                                    pendingIncarnationById[matched.id] = MachineIncarnationEntry(
                                        token = entry.token,
                                        snapshot = mergedSnap,
                                    )
                                }
                            }
                        } else {
                            panelObservedConfirmed = true
                        }
                    } else if (rowMgr == preMoveMgr && matched.pending) {
                        // P2-02(R23): Pre-move stale roster row under the old manager; defer binding until
                        // the authoritative manager transition arrives!
                        panelPendingExpectedManager = expectedMoveMgr
                        panelPendingPreMoveManager = preMoveMgr
                        panelDeferredMachineId = trackedId
                        deferOldManagerRow = true
                    } else {
                        nextPanelContinuityLost = true
                    }
                } else if (panelTargetDisappeared) {
                    nextPanelContinuityLost = true
                } else if (matched.pending) {
                    // P1-03(R34): Once confirmation was observed on this panel session (including before
                    // Add completion), a later pending row under the same ID is a reincarnation -> lose continuity!
                    if (panelObservedConfirmed) {
                        nextPanelContinuityLost = true
                    } else {
                        bindPanelIncarnationLocked(matched)
                    }
                } else {
                    panelObservedConfirmed = true
                }
            } else {
                if (matched == null) {
                    panelTargetDisappeared = true
                } else if (panelTargetDisappeared || panelBoundContinuity?.matches(matched) == false) {
                    // P2-01(R23): Evaluate disappearance AND immutable identity divergence BEFORE
                    // checking `matched.pending` so confirmed replacement rows cannot bypass continuity loss!
                    nextPanelContinuityLost = true
                } else if (matched.pending) {
                    val curToken = pendingIncarnationById[trackedId]?.token
                    if (curToken != boundToken) {
                        nextPanelContinuityLost = true
                    } else {
                        panelBoundContinuity = panelBoundContinuity?.merge(matched) ?: TargetContinuitySnapshot.of(matched)
                    }
                }
            }
        }
        val nextPanelIncarnation = if (nextPanelContinuityLost) null else panelBoundIncarnation
        val nextSeen = current.seenInList || (matched != null && !deferOldManagerRow)
        // P1-R5-03 & P1-03: Record every observed online join for the tracked computer, persisted across panel reopen.
        val nextJoined = if (nextPanelContinuityLost) {
            current.joinedOnline
        } else {
            current.joinedOnline || (!deferOldManagerRow && matched?.online == true) || (trackedId in everJoinedOnlineMachineIds)
        }
        val now = clock()
        val clearCandidateTooManyErr = clearTooMany && current.errorKind == SpatialComputerPairingErrorKind.TooManyPending
        val candidate = current.copy(
            polledMachines = null,
            seenInList = nextSeen,
            joinedOnline = nextJoined,
            nowMs = now,
            busy = if (invalidatedPanelRelink) false else current.busy,
            answering = if (removedPanelDecision) null else current.answering,
            removingBlockingId = if (removedBlockingOp) null else current.removingBlockingId,
            tooManyPending = if (clearTooMany) false else current.tooManyPending,
            errorKind = if (clearCandidateTooManyErr) null else current.errorKind,
            panelPendingExpectedManager = panelPendingExpectedManager,
            panelPendingPreMoveManager = panelPendingPreMoveManager,
            errorDetail = if (clearCandidateTooManyErr) null else current.errorDetail,
            inlineCardErrorByMachine = prunedErrors,
            pendingIncarnationById = nextIncarnationMap,
            panelTargetIncarnation = nextPanelIncarnation,
            panelContinuityLost = nextPanelContinuityLost,
        )
        val stg = SpatialComputerPairingModel.stageForResolvedMachine(
            candidate,
            if (deferOldManagerRow) null else matched,
        )
        if (nextPanelContinuityLost || stg == SpatialComputerPairingStage.Connected || stg == SpatialComputerPairingStage.Gone) {
            pollOpSeq += 1L
            pollJob?.cancel()
            pollJob = null
            waitingLoopJob?.cancel()
            waitingLoopJob = null
            val trackedRelink = activeMachineOps[trackedId]?.takeIf { it.kind == MachineOpKind.Relink }
            if (trackedRelink != null && !trackedRelink.dispatchedOnWire) {
                activeMachineOps.remove(trackedId)?.job?.cancel()
                val curReq = activeCodeRequest
                if (curReq != null && curReq.relinkOpId == trackedRelink.opId) {
                    codeRequestSeq += 1L
                    activeCodeRequest = null
                    if (curReq.sessionToken == current.sessionToken) {
                        invalidatedPanelRelink = true
                    }
                }
            }
        } else if (!isStagePollingActive(stg)) {
            pollOpSeq += 1L
            pollJob?.cancel()
            pollJob = null
            waitingLoopJob?.cancel()
            waitingLoopJob = null
        } else if (current.panelOpen &&
            current.outcome == null &&
            isStagePollingActive(stg) &&
            isPollingVisibleLocked() &&
            waitingLoopJob?.isActive != true
        ) {
            // P2-03 & P1-02(R14): Keep/restart the countdown & recovery polling loop across active
            // stages (including live `Unavailable` transient omissions) while the panel is open and visible!
            ensureWaitingLoopLocked(hubGen = runtime.lifecycleGen, sessionToken = current.sessionToken)
        }
        val finalDecisionMap = decisionMapSnapshotLocked(byId)
        val finalRelinkingId = relinkingMachineIdSnapshotLocked()
        val finalTransitionsMap = unresolvedTransitionExpectedMapLocked()
        val finalTransitionNames = unresolvedTransitionCanonicalNamesLocked()
        val finalAddReservedNames = activeAddReservedCanonicalNamesLocked()
        val finalExternalReservedNames = externalReservedCanonicalNamesLocked()
        return { st ->
            val cp = st.computerPairing
            // P1-05(R18): Clear stale panel action errors once the tracked computer reaches Connected!
            val clearPanelErr = (clearTooMany && cp.errorKind == SpatialComputerPairingErrorKind.TooManyPending) ||
                stg == SpatialComputerPairingStage.Connected
            st.copy(
                computerPairing = cp.copy(
                    // P1-R3-04: Authoritative global roster supersedes any older poll snapshot.
                    polledMachines = null,
                    seenInList = nextSeen,
                    joinedOnline = nextJoined,
                    nowMs = now,
                    busy = if (invalidatedPanelRelink) false else cp.busy,
                    answering = if (removedPanelDecision) null else cp.answering,
                    removingBlockingId = if (removedBlockingOp) null else cp.removingBlockingId,
                    tooManyPending = if (clearTooMany) false else cp.tooManyPending,
                    errorKind = if (clearPanelErr) null else cp.errorKind,
                    errorDetail = if (clearPanelErr) null else cp.errorDetail,
                    relinkingMachineId = finalRelinkingId,
                    activeDecisionByMachine = finalDecisionMap,
                    inlineCardErrorByMachine = prunedErrors,
                    blockingRemovalFailures = prunedDetachedFailures,
                    pendingIncarnationById = nextIncarnationMap,
                    panelTargetIncarnation = nextPanelIncarnation,
                    panelContinuityLost = nextPanelContinuityLost,
                    panelPendingExpectedManager = panelPendingExpectedManager,
                    panelPendingPreMoveManager = panelPendingPreMoveManager,
                    unresolvedTransitionExpectedById = finalTransitionsMap,
                    unresolvedTransitionCanonicalNames = finalTransitionNames,
                    activeAddReservedCanonicalNames = finalAddReservedNames,
                    externalReservedCanonicalNames = finalExternalReservedNames,
                ),
            )
        }
    }

    /**
     * Reconciles fresh machine rosters (from WebSocket `MachinesEvent` or HTTP snapshots) into
     * active pairing state. Caller MUST hold [runtime.hubStorageLock].
     */
    fun onMachinesUpdatedLocked(machines: List<Machine>, sourceSocketGen: Long? = null) {
        val apply = prepareMachinesReconcileLocked(machines, sourceSocketGen)
        state.update(apply)
    }

    fun toggleAddPanel(expectedHubGen: Long? = null) {
        synchronized(runtime.hubStorageLock) {
            if (expectedHubGen != null && expectedHubGen != runtime.lifecycleGen) return
            val cur = state.value.computerPairing
            if (cur.panelOpen && cur.mode == SpatialComputerPairingMode.Add) {
                closePanelLocked()
            } else {
                openAddPanelLocked()
            }
        }
    }

    fun openAddPanel(expectedHubGen: Long? = null) {
        synchronized(runtime.hubStorageLock) {
            if (expectedHubGen != null && expectedHubGen != runtime.lifecycleGen) return
            openAddPanelLocked()
        }
    }

    /**
     * Shared pending-cap baseline cardinality evaluator reused by both roster reconciliation and
     * local decision completion (`P2-02`, `P2-03`). Caller MUST hold [runtime.hubStorageLock].
     */
    private fun evaluateAndUpdateTooManyBaselineLocked(
        currentlyBlocked: Boolean,
        currentPendingIds: Set<String>,
        removedBlockingOp: Boolean = false,
        allowUnbaselinedClear: Boolean = false,
    ): Boolean {
        // P1-02: Never report a cap lift when no pending-cap condition is active!
        if (!currentlyBlocked) {
            tooManyPendingBaselineIds = null
            tooManyPendingBaselineCount = null
            return false
        }
        val atVisibleCap = currentPendingIds.size >= SpatialComputerPairingModel.MAX_PENDING_COMPUTERS
        val baseline = tooManyPendingBaselineIds
        val baselineCount = tooManyPendingBaselineCount
        val netPendingReduced = baseline != null &&
            baselineCount != null &&
            currentPendingIds.size < baselineCount &&
            baseline.any { it !in currentPendingIds }
        val legacyBaselineFree = baseline == null && (allowUnbaselinedClear || removedBlockingOp || currentPendingIds.isEmpty())
        val clearTooMany = !atVisibleCap && (netPendingReduced || legacyBaselineFree)
        if (clearTooMany) {
            tooManyPendingBaselineIds = null
            tooManyPendingBaselineCount = null
            return true
        }
        if (currentlyBlocked) {
            when {
                atVisibleCap -> {
                    tooManyPendingBaselineIds = currentPendingIds
                    tooManyPendingBaselineCount = currentPendingIds.size
                }
                baseline != null && baselineCount != null -> {
                    tooManyPendingBaselineIds = if (currentPendingIds.size >= baselineCount) {
                        currentPendingIds
                    } else {
                        baseline + currentPendingIds
                    }
                    tooManyPendingBaselineCount = maxOf(baselineCount, currentPendingIds.size)
                }
                else -> {
                    tooManyPendingBaselineIds = currentPendingIds
                    tooManyPendingBaselineCount = currentPendingIds.size
                }
            }
        }
        return false
    }

    private fun openAddPanelLocked() {
        cancelPanelViewJobsLocked()
        resetPanelIncarnationBindingLocked()
        tooManyPendingBaselineIds = null
        tooManyPendingBaselineCount = null
        activeBlockingListOpId = null
        val nextToken = nextSessionTokenLocked()
        val now = clock()
        val hubGen = runtime.lifecycleGen
        val ui = state.value
        val prev = ui.computerPairing
        val incarnationMap = ensurePendingIncarnationsForUiLocked(ui)
        val isDemoOnly = ui.workspaceMode == WorkspaceMode.Demo && wireOverride == null
        val initialRosterState = if (isDemoOnly) {
            SpatialRosterLoadState.LegacyUnsupported
        } else {
            SpatialRosterLoadState.Loading
        }
        state.update { st ->
            st.copy(
                computerPairing = SpatialComputerPairingState(
                    hubGeneration = hubGen,
                    panelOpen = true,
                    mode = SpatialComputerPairingMode.Add,
                    os = prev.os,
                    nowMs = now,
                    rosterLoadState = initialRosterState,
                    managerRoster = null,
                    selectedManagerId = prev.selectedManagerId,
                    sessionToken = nextToken,
                    relinkingMachineId = relinkingMachineIdSnapshotLocked(),
                    activeDecisionByMachine = decisionMapSnapshotLocked(),
                    inlineCardErrorByMachine = prev.inlineCardErrorByMachine,
                    blockingRemovalFailures = prev.blockingRemovalFailures,
                    pendingIncarnationById = incarnationMap,
                    unresolvedTransitionExpectedById = unresolvedTransitionExpectedMapLocked(),
                    unresolvedTransitionCanonicalNames = unresolvedTransitionCanonicalNamesLocked(),
                    activeAddReservedCanonicalNames = activeAddReservedCanonicalNamesLocked(),
                    externalReservedCanonicalNames = externalReservedCanonicalNamesLocked(),
                ),
            )
        }
        if (!isDemoOnly) {
            refreshRosterLocked(hubGen = hubGen, sessionToken = nextToken)
        }
    }

    fun retryLoadRoster(expectedHubGen: Long? = null) {
        synchronized(runtime.hubStorageLock) {
            val hubGen = runtime.lifecycleGen
            if (expectedHubGen != null && expectedHubGen != hubGen) return
            val cur = state.value.computerPairing
            if (!cur.panelOpen || cur.mode != SpatialComputerPairingMode.Add || cur.code != null) return
            if (state.value.workspaceMode == WorkspaceMode.Demo && wireOverride == null) return
            state.update { st ->
                st.copy(
                    computerPairing = st.computerPairing.copy(
                        rosterLoadState = SpatialRosterLoadState.Loading,
                        rosterErrorKind = null,
                        rosterErrorDetail = null,
                    ),
                )
            }
            refreshRosterLocked(hubGen = hubGen, sessionToken = cur.sessionToken)
        }
    }

    private fun refreshRosterLocked(hubGen: Long, sessionToken: Long) {
        val ui = state.value
        if (ui.workspaceMode == WorkspaceMode.Demo && wireOverride == null) return
        val conn = runtime.activeLiveConnection
        val startSocketGen = currentLiveSocketGenerationLocked(conn)
        if (startSocketGen == null || !isLiveAuthorityValidLocked(hubGen, conn, requireAddFeature = false)) {
            rosterAuthoritySocketGen = null
            state.update { st ->
                if (st.computerPairing.sessionToken != sessionToken) return@update st
                st.copy(
                    computerPairing = st.computerPairing.copy(
                        rosterLoadState = SpatialRosterLoadState.Failed,
                        rosterErrorKind = SpatialComputerPairingErrorKind.Offline,
                        rosterErrorDetail = null,
                    ),
                )
            }
            return
        }
        val wire = resolveWireLocked(conn) ?: return
        val scope = runtime.hubCoroutineScope ?: return
        val reqSeq = ++rosterRequestSeq
        rosterJob?.cancel()
        val job = scope.createLazyTrackedJob {
            val outcome = try {
                // P1-08(R18): Precompute immutable SpatialManagerRosterHolder off-main-thread on `ioDispatcher`!
                withContext(ioDispatcher) {
                    val fetched = wire.roster()
                    RosterFetchOutcome.Loaded(fetched, SpatialManagerRosterHolder.of(fetched))
                }
            } catch (cancelled: CancellationException) {
                throw cancelled
            } catch (_: ManagersUnsupported) {
                RosterFetchOutcome.LegacyUnsupported
            } catch (err: HubFailure) {
                // P1-R3-01: Match upstream HttpHubManagers.kt:36 strictly (only ManagersUnsupported or uncoded 404).
                if (err.status == 404 && err.code == null) {
                    RosterFetchOutcome.LegacyUnsupported
                } else {
                    RosterFetchOutcome.Failed(err)
                }
            } catch (err: Throwable) {
                RosterFetchOutcome.Failed(err)
            }
            synchronized(runtime.hubStorageLock) {
                if (runtime.lifecycleGen != hubGen || rosterRequestSeq != reqSeq) return@createLazyTrackedJob
                val cur = state.value.computerPairing
                if (!cur.panelOpen ||
                    cur.sessionToken != sessionToken ||
                    cur.mode != SpatialComputerPairingMode.Add ||
                    cur.code != null
                ) {
                    return@createLazyTrackedJob
                }
                // P1-R3-01 & P1-R4-01: Require unchanged live socket generation (including hello presence);
                // if dropped/replaced while in flight, fail cleanly instead of leaving Loading stuck or publishing stale Ready!
                val nowSocketGen = currentLiveSocketGenerationLocked(conn)
                if (nowSocketGen != startSocketGen || !isLiveAuthorityValidLocked(hubGen, conn, requireAddFeature = false)) {
                    rosterAuthoritySocketGen = null
                    state.update { st ->
                        st.copy(
                            computerPairing = st.computerPairing.copy(
                                rosterLoadState = SpatialRosterLoadState.Failed,
                                rosterErrorKind = SpatialComputerPairingErrorKind.Offline,
                                rosterErrorDetail = null,
                                managerRoster = null,
                            ),
                        )
                    }
                    return@createLazyTrackedJob
                }
                when (outcome) {
                    is RosterFetchOutcome.Loaded -> {
                        val fetched = outcome.roster
                        val projection = outcome.holder.projection!!
                        // P2-02, P2-05 & P1-08(R18): Validate using precomputed O(1) projection!
                        if (projection.validInstalledCount == 0 && projection.firstInstalling == null) {
                            rosterAuthoritySocketGen = null
                            state.update { st ->
                                st.copy(
                                    computerPairing = st.computerPairing.copy(
                                        rosterLoadState = SpatialRosterLoadState.Failed,
                                        rosterErrorKind = SpatialComputerPairingErrorKind.Failed,
                                        rosterErrorDetail = null,
                                        managerRoster = null,
                                        managerRosterHolder = SpatialManagerRosterHolder.Empty,
                                    ),
                                )
                            }
                            return@createLazyTrackedJob
                        }
                        // P2-R5-05, P2-05, P1-04 & P1-08(R18): O(1) indexed selection over selectable assistants!
                        val keepSelected = cur.selectedManagerId?.takeIf { it in projection.selectableById }
                            ?: projection.defaultSelectable?.id
                            ?: projection.selectableInstalled.firstOrNull()?.id
                        rosterAuthoritySocketGen = startSocketGen
                        if (lastAuthenticatedSocketGen == null && !machineRosterInvalidated) {
                            lastAuthenticatedSocketGen = startSocketGen
                        }
                        state.update { st ->
                            st.copy(
                                computerPairing = st.computerPairing.copy(
                                    rosterLoadState = SpatialRosterLoadState.Ready,
                                    rosterErrorKind = null,
                                    rosterErrorDetail = null,
                                    managerRoster = fetched,
                                    managerRosterHolder = outcome.holder,
                                    selectedManagerId = keepSelected,
                                ),
                            )
                        }
                    }
                    RosterFetchOutcome.LegacyUnsupported -> {
                        rosterAuthoritySocketGen = startSocketGen
                        state.update { st ->
                            st.copy(
                                computerPairing = st.computerPairing.copy(
                                    rosterLoadState = SpatialRosterLoadState.LegacyUnsupported,
                                    rosterErrorKind = null,
                                    rosterErrorDetail = null,
                                    managerRoster = null,
                                    selectedManagerId = null,
                                ),
                            )
                        }
                    }
                    is RosterFetchOutcome.Failed -> {
                        rosterAuthoritySocketGen = null
                        val (kind, detail) = SpatialComputerPairingModel.classifyError(outcome.error)
                        state.update { st ->
                            st.copy(
                                computerPairing = st.computerPairing.copy(
                                    rosterLoadState = SpatialRosterLoadState.Failed,
                                    rosterErrorKind = kind,
                                    rosterErrorDetail = detail,
                                    managerRoster = null,
                                ),
                            )
                        }
                    }
                }
            }
        }
        rosterJob = job
        job.start()
    }

    fun selectManager(managerId: String, expectedHubGen: Long? = null) {
        synchronized(runtime.hubStorageLock) {
            if (expectedHubGen != null && expectedHubGen != runtime.lifecycleGen) return
            val clean = managerId.trim()
            if (clean.isEmpty()) return
            // P2-04(R19): Validate manager selection in O(1) via precomputed `managerRosterProjection.selectableById`!
            val projection = state.value.computerPairing.managerRosterProjection ?: return
            if (clean !in projection.selectableById) return
            state.update { st ->
                st.copy(
                    computerPairing = st.computerPairing.copy(
                        selectedManagerId = clean,
                        errorKind = null,
                        errorDetail = null,
                    ),
                )
            }
        }
    }

    fun openConfirmPanel(machineId: String?, expectedHubGen: Long? = null) {
        synchronized(runtime.hubStorageLock) {
            if (expectedHubGen != null && expectedHubGen != runtime.lifecycleGen) return
            cancelPanelViewJobsLocked()
            if (lastAuthenticatedSocketGen == null && !machineRosterInvalidated) {
                lastAuthenticatedSocketGen = currentLiveSocketGenerationLocked(runtime.activeLiveConnection)
            }
            val nextToken = nextSessionTokenLocked()
            val now = clock()
            val ui = state.value
            val incarnationMap = ensurePendingIncarnationsForUiLocked(ui)
            // P1-03(R16) & P1-04(R17): Strictly O(1) lookup via cached machineById / firstPendingConfirmMachine!
            val preferred = machineId?.trim()?.takeIf(String::isNotEmpty)
            // P1-01(R26) & P2-01(R28): Preserve deferred machine identity across `openConfirmPanel(null)`
            // AND reconstruct panel deferral from the persistent per-machine transition map!
            val deferredId = preferred?.takeIf { it in unresolvedManagerTransitionsById }
                ?: panelDeferredMachineId
                ?: ui.computerPairing.machineId?.takeIf {
                    (panelPendingExpectedManager ?: ui.computerPairing.panelPendingExpectedManager) != null
                }
                ?: unresolvedManagerTransitionsById.keys.firstOrNull()
            val rawTarget = if (preferred != null) {
                ui.machineById[preferred]?.takeIf { it.pending }
            } else {
                ui.firstPendingConfirmMachine?.takeUnless(::isRowDeferredByManagerTransitionLocked)
                    ?: ui.pendingMachines.firstOrNull { !isRowDeferredByManagerTransitionLocked(it) }
            }
            val persistentTr = (preferred ?: if (rawTarget == null) deferredId else null)
                ?.let { unresolvedManagerTransitionsById[it] }
            val preservesDeferral = (rawTarget != null && isRowDeferredByManagerTransitionLocked(rawTarget)) ||
                (preferred != null && rawTarget == null && persistentTr != null) ||
                (preferred == null && rawTarget == null && deferredId != null && (
                    persistentTr != null ||
                        (panelPendingExpectedManager ?: ui.computerPairing.panelPendingExpectedManager) != null
                    ))
            val target = if (preservesDeferral) null else rawTarget
            if (target != null && target.online) {
                recordObservedJoinedOnlineLocked(listOf(target))
            }
            if (preservesDeferral) {
                val restoredId = preferred ?: deferredId
                val restoredExpected = persistentTr?.expectedManager
                    ?: panelPendingExpectedManager
                    ?: ui.computerPairing.panelPendingExpectedManager
                val restoredPreMove = persistentTr?.preMoveManager
                    ?: panelPendingPreMoveManager
                    ?: ui.computerPairing.panelPendingPreMoveManager
                val restoredSawConfirmed = persistentTr?.sawNonPending == true ||
                    (restoredId != null && restoredId == ui.computerPairing.machineId && panelObservedConfirmed)
                // P2-01(R29) & P1-02(R36): Always reset any previous panel's incarnation/continuity/disappearance
                // before restoring deferral while preserving persisted confirmation history!
                resetPanelIncarnationBindingLocked()
                if (restoredExpected != null && restoredId != null) {
                    panelObservedConfirmed = restoredSawConfirmed
                    panelPendingExpectedManager = restoredExpected
                    panelPendingPreMoveManager = restoredPreMove
                    panelDeferredMachineId = restoredId
                }
            } else {
                bindPanelIncarnationLocked(target)
            }
            val confirmingId = target?.id ?: preferred ?: if (preservesDeferral) deferredId else null
            val inferredOs = ComputerOs.of(target?.os ?: target?.system?.os) ?: ui.computerPairing.os
            val hubGen = runtime.lifecycleGen
            val prev = ui.computerPairing
            val previouslyJoined = target?.online == true ||
                (confirmingId != null && confirmingId in everJoinedOnlineMachineIds)
            state.update { st ->
                st.copy(
                    computerPairing = SpatialComputerPairingState(
                        hubGeneration = hubGen,
                        panelOpen = true,
                        mode = SpatialComputerPairingMode.ConfirmOnly,
                        os = inferredOs,
                        confirmingMachineId = confirmingId,
                        seenInList = target != null,
                        joinedOnline = previouslyJoined,
                        nowMs = now,
                        rosterLoadState = prev.rosterLoadState,
                        managerRoster = prev.managerRoster,
                        selectedManagerId = prev.selectedManagerId,
                        sessionToken = nextToken,
                        relinkingMachineId = relinkingMachineIdSnapshotLocked(),
                        activeDecisionByMachine = decisionMapSnapshotLocked(),
                        inlineCardErrorByMachine = prev.inlineCardErrorByMachine,
                        blockingRemovalFailures = prev.blockingRemovalFailures,
                        pendingIncarnationById = incarnationMap,
                        panelTargetIncarnation = panelBoundIncarnation,
                        panelContinuityLost = false,
                        panelPendingExpectedManager = panelPendingExpectedManager,
                        panelPendingPreMoveManager = panelPendingPreMoveManager,
                        unresolvedTransitionExpectedById = unresolvedTransitionExpectedMapLocked(),
                        unresolvedTransitionCanonicalNames = unresolvedTransitionCanonicalNamesLocked(),
                        activeAddReservedCanonicalNames = activeAddReservedCanonicalNamesLocked(),
                        externalReservedCanonicalNames = externalReservedCanonicalNamesLocked(),
                    ),
                )
            }
            val visibleNow = isPollingVisibleLocked()
            wasPollingVisible = visibleNow
            val openStage = SpatialComputerPairingModel.stageForResolvedMachine(state.value.computerPairing, target)
            if (visibleNow && isStagePollingActive(openStage)) {
                ensureWaitingLoopLocked(hubGen = hubGen, sessionToken = nextToken)
            }
        }
    }

    /** Manually triggers an authoritative status check while the pairing panel is open (e.g. `Unavailable`, `P1-02`). */
    fun refreshStatus(expectedHubGen: Long? = null) {
        val (hubGen, pollToStart) = synchronized(runtime.hubStorageLock) {
            val gen = runtime.lifecycleGen
            if (expectedHubGen != null && expectedHubGen != gen) return
            val cur = state.value.computerPairing
            if (!cur.panelOpen) return
            gen to preparePollLocked(gen)
        }
        pollToStart?.start()
        onRequestLiveRefresh(hubGen)
    }

    /** Dismisses a specific request-owned blocking-list failure notice once acknowledged by the user (`P1-03`). */
    fun dismissBlockingRemovalFailure(opId: Long, expectedHubGen: Long? = null) {
        synchronized(runtime.hubStorageLock) {
            if (expectedHubGen != null && expectedHubGen != runtime.lifecycleGen) return
            state.update { st ->
                val cp = st.computerPairing
                val next = cp.blockingRemovalFailures.filterNot { it.opId == opId }
                if (next.size == cp.blockingRemovalFailures.size) {
                    st
                } else {
                    st.copy(computerPairing = cp.copy(blockingRemovalFailures = next))
                }
            }
        }
    }

    fun closePanel(expectedHubGen: Long? = null) {
        synchronized(runtime.hubStorageLock) {
            if (expectedHubGen != null && expectedHubGen != runtime.lifecycleGen) return
            closePanelLocked()
        }
    }

    private fun closePanelLocked() {
        cancelPanelViewJobsLocked()
        resetPanelIncarnationBindingLocked()
        tooManyPendingBaselineIds = null
        tooManyPendingBaselineCount = null
        activeBlockingListOpId = null
        val nextToken = nextSessionTokenLocked()
        val prev = state.value.computerPairing
        val incarnationMap = pendingIncarnationTokensLocked()
        state.update { st ->
            st.copy(
                computerPairing = SpatialComputerPairingState(
                    hubGeneration = runtime.lifecycleGen,
                    panelOpen = false,
                    os = prev.os,
                    nowMs = clock(),
                    rosterLoadState = prev.rosterLoadState,
                    managerRoster = prev.managerRoster,
                    selectedManagerId = prev.selectedManagerId,
                    sessionToken = nextToken,
                    relinkingMachineId = relinkingMachineIdSnapshotLocked(),
                    activeDecisionByMachine = decisionMapSnapshotLocked(),
                    inlineCardErrorByMachine = prev.inlineCardErrorByMachine,
                    blockingRemovalFailures = prev.blockingRemovalFailures,
                    pendingIncarnationById = incarnationMap,
                    unresolvedTransitionExpectedById = unresolvedTransitionExpectedMapLocked(),
                    unresolvedTransitionCanonicalNames = unresolvedTransitionCanonicalNamesLocked(),
                    activeAddReservedCanonicalNames = activeAddReservedCanonicalNamesLocked(),
                ),
            )
        }
    }

    fun setOs(os: ComputerOs, expectedHubGen: Long? = null) {
        synchronized(runtime.hubStorageLock) {
            if (expectedHubGen != null && expectedHubGen != runtime.lifecycleGen) return
            state.update { st ->
                st.copy(computerPairing = st.computerPairing.copy(os = os))
            }
        }
    }

    fun updateNameDraft(rawName: String, expectedHubGen: Long? = null) {
        synchronized(runtime.hubStorageLock) {
            if (expectedHubGen != null && expectedHubGen != runtime.lifecycleGen) return
            val clamped = SpatialComputerPairingModel.clampNameInput(rawName)
            state.update { st ->
                st.copy(
                    computerPairing = st.computerPairing.copy(
                        nameDraft = clamped,
                        errorKind = null,
                        errorDetail = null,
                    ),
                )
            }
        }
    }

    fun submitAdd(expectedSessionToken: Long? = null, expectedHubGen: Long? = null) {
        val jobToStart: Job? = synchronized(runtime.hubStorageLock) {
            val hubGen = runtime.lifecycleGen
            if (expectedHubGen != null && expectedHubGen != hubGen) return
            val ui = state.value
            val cur = ui.computerPairing
            if (!cur.panelOpen || cur.busy || cur.removingBlockingId != null) return
            if (expectedSessionToken != null && cur.sessionToken != expectedSessionToken) return
            // P1-R3-05 & P1-03(R16): Require Add mode, Form stage (O(1) indexed), and no already-issued code.
            if (cur.mode != SpatialComputerPairingMode.Add || cur.code != null) return
            if (SpatialComputerPairingModel.stageForResolvedMachine(
                    cur,
                    SpatialComputerPairingModel.resolveMachineIndexed(cur, ui.machineById),
                ) != SpatialComputerPairingStage.Form
            ) {
                return
            }
            val validName = when (val v = SpatialComputerPairingModel.validateName(cur.nameDraft)) {
                is SpatialComputerNameValidation.Valid -> v.trimmed
                SpatialComputerNameValidation.Empty -> return
                SpatialComputerNameValidation.Invalid -> {
                    state.update {
                        it.copy(
                            computerPairing = it.computerPairing.copy(
                                errorKind = SpatialComputerPairingErrorKind.InvalidName,
                                errorDetail = null,
                            ),
                        )
                    }
                    return
                }
            }
            if (!canAddLiveNowLocked()) {
                val isOffline = ui.workspaceMode is WorkspaceMode.Live &&
                    !SpatialComputerPairingModel.isLiveOnline(ui.workspaceMode)
                state.update {
                    it.copy(
                        computerPairing = it.computerPairing.copy(
                            errorKind = if (isOffline) {
                                SpatialComputerPairingErrorKind.Offline
                            } else {
                                SpatialComputerPairingErrorKind.Unsupported
                            },
                            errorDetail = null,
                        ),
                    )
                }
                return
            }

            // P1-01 & P1-R4-01: Never bypass socket-bound roster resolution in live mode.
            val isDemoOnly = ui.workspaceMode == WorkspaceMode.Demo && wireOverride == null
            val currentSocketGen = currentLiveSocketGenerationLocked(runtime.activeLiveConnection)
            if (!isDemoOnly &&
                (!SpatialComputerPairingModel.isRosterResolvedForAdd(cur.rosterLoadState) ||
                    currentSocketGen == null ||
                    rosterAuthoritySocketGen != currentSocketGen)
            ) {
                return
            }

            // P2-R5-05 & P1-08(R18): O(1) indexed installing & offline assistant checks via precomputed projection!
            val rosterProj = cur.managerRosterProjection
            val installingMgr = SpatialComputerPairingModel.installingAssistantForAddingIndexed(
                projection = rosterProj,
                selectedManagerId = cur.selectedManagerId,
                observedDefaultManagerId = ui.observedDefaultManagerId,
            )
            if (installingMgr != null) {
                state.update {
                    it.copy(
                        computerPairing = it.computerPairing.copy(
                            errorKind = SpatialComputerPairingErrorKind.SelectedAssistantInstalling,
                            errorDetail = SpatialComputerPairingModel.managerDisplayName(installingMgr),
                        ),
                    )
                }
                return
            }

            // Multi-assistant offline guard (matching canonical AddComputerModel.kt:217).
            val offlineMgr = SpatialComputerPairingModel.offlineAssistantForAddingIndexed(
                projection = rosterProj,
                selectedManagerId = cur.selectedManagerId,
                observedDefaultManagerId = ui.observedDefaultManagerId,
            )
            if (offlineMgr != null) {
                state.update {
                    it.copy(
                        computerPairing = it.computerPairing.copy(
                            errorKind = SpatialComputerPairingErrorKind.SelectedAssistantOffline,
                            errorDetail = SpatialComputerPairingModel.managerDisplayName(offlineMgr),
                        ),
                    )
                }
                return
            }
            val askedManager = SpatialComputerPairingModel.resolveAddManagerIdIndexed(
                projection = rosterProj,
                selectedManagerId = cur.selectedManagerId,
                observedDefaultManagerId = ui.observedDefaultManagerId,
            )
            // P2-02 & P2-05: A Ready modern roster MUST resolve to a concrete nonblank installed manager ID.
            if (!isDemoOnly && cur.rosterLoadState == SpatialRosterLoadState.Ready && askedManager.isNullOrBlank()) {
                state.update {
                    it.copy(
                        computerPairing = it.computerPairing.copy(
                            errorKind = SpatialComputerPairingErrorKind.Failed,
                            errorDetail = null,
                        ),
                    )
                }
                return
            }
            val askedRoster = cur.managerRoster
            val askedRosterHolder = cur.managerRosterHolder
            // P1-01, P2-03 & P1-2: Serialize same-name Add reuse candidates with any active/dispatched trust/relink/remove
            // mutation (including unlisted computers whose reservations carry normalized names!) AND any prior Add!
            val sameNamePending = sameNamePendingIdsForLocked(ui, validName)
            if (hasConflictingAddReservationForNameLocked(validName, sameNamePending) ||
                hasConflictingMachineOpForNameLocked(validName) ||
                sameNamePending.any { id -> isMachineReservedForMutationLocked(id) }
            ) {
                return
            }

            if (isDemoOnly) {
                // P2-03(R19) & P2-02(R20): Per `docs/protocol/protocol.md:654-655, 684`, check same-name
                // reuse across BOTH listed machines AND synchronously reserved oversized Demo Adds BEFORE
                // enforcing the 3-pending cap, and reserve machine ID + capacity atomically under hubStorageLock!
                val canonicalValidName = SpatialComputerPairingModel.canonicalNameKey(validName)
                val reusableListed = sameNamePending.asSequence()
                    .mapNotNull { ui.machineById[it] }
                    .firstOrNull { m ->
                        m.pending &&
                            !m.online &&
                            m.errorCode == "never_connected" &&
                            m.id !in everJoinedOnlineMachineIds
                    }
                val reusableReserved = if (reusableListed == null) {
                    pendingDemoAddReservations.values.firstOrNull { res ->
                        res.canonicalName == canonicalValidName &&
                            res.machineId !in everJoinedOnlineMachineIds
                    }
                } else {
                    null
                }
                val reusableDemo = reusableListed ?: reusableReserved?.machine
                val effectiveDemoPendingIds = if (pendingDemoAddReservations.isEmpty()) {
                    ui.pendingMachineIds
                } else {
                    ui.pendingMachineIds + pendingDemoAddReservations.keys
                }
                if (reusableDemo == null && effectiveDemoPendingIds.size >= SpatialComputerPairingModel.MAX_PENDING_COMPUTERS) {
                    tooManyPendingBaselineIds = effectiveDemoPendingIds
                    tooManyPendingBaselineCount = effectiveDemoPendingIds.size
                    state.update { st ->
                        st.copy(
                            computerPairing = st.computerPairing.copy(
                                busy = false,
                                tooManyPending = true,
                                errorKind = SpatialComputerPairingErrorKind.TooManyPending,
                                errorDetail = null,
                            ),
                        )
                    }
                    return
                }
                val now = clock()
                val demoId = reusableDemo?.id ?: "demo-pair-${++demoMachineSeq}"
                val isAdded = reusableDemo == null
                val slug = validName.lowercase(Locale.ROOT)
                    .replace(Regex("[^a-z0-9]+"), "-")
                    .trim('-')
                    .ifEmpty { "computer" }
                val osWire = when (cur.os) {
                    ComputerOs.Mac -> "darwin"
                    ComputerOs.Linux -> "linux"
                    ComputerOs.Windows -> "windows"
                }
                val effectiveDemoManager = askedManager ?: reusableDemo?.manager
                val pendingDemoMachine = if (reusableDemo != null) {
                    reusableDemo.copy(
                        name = validName,
                        manager = effectiveDemoManager,
                    )
                } else {
                    Machine(
                        id = demoId,
                        name = validName,
                        kind = "link",
                        online = false,
                        hostname = "$slug.local",
                        os = osWire,
                        trust = "pending",
                        errorCode = "never_connected",
                        lastSeen = null,
                        manager = effectiveDemoManager,
                    )
                }
                val demoUrl = "https://demo.persona.local/pair/$demoId-${++demoMachineSeq}"
                val code = SpatialComputerPairingCode(
                    machine = demoId,
                    name = validName,
                    pairUrl = demoUrl,
                    expiresAtMs = now + SpatialComputerPairingModel.COMPUTER_CODE_LIFE_MS,
                    trust = "pending",
                    added = isAdded,
                    command = "persona-link pair '$demoUrl'",
                    linuxInstall = "curl -fsSL https://demo.persona.local/install.sh | sh -s -- --pair '$demoUrl'",
                    manager = effectiveDemoManager,
                )
                // P2-08(R23): Base synchronous admission on RESULTING roster size (so 64 -> 65 uses off-lock worker!).
                val resultingDemoSize = if (ui.machineById[demoId] != null) ui.machines.size else ui.machines.size + 1
                val demoAddJob: Job? = if (resultingDemoSize <= SpatialPortPreviewModel.SYNC_INDEX_FALLBACK_SESSION_LIMIT) {
                    pendingDemoAddReservations.remove(demoId)
                    val nextReservedAfterSyncDemo = activeAddReservedCanonicalNamesLocked()
                    val nextDemoMachines = if (ui.machineById[demoId] != null) {
                        ui.machines.map { m -> if (m.id == demoId) pendingDemoMachine else m }
                    } else {
                        ui.machines.filterNot { it.id == demoId } + pendingDemoMachine
                    }
                    val nextHolder = SpatialMachineIndexHolder.of(nextDemoMachines)
                    val demoIncarnationMap = syncPendingIncarnationsLocked(nextHolder.index!!.pendingMachines)
                    bindPanelIncarnationLocked(pendingDemoMachine)
                    state.update { st ->
                        st.copy(
                            machinesMutationSeq = st.machinesMutationSeq + 1L,
                            machines = nextDemoMachines,
                            machineIndexHolder = nextHolder,
                            computerPairing = st.computerPairing.copy(
                                code = code,
                                busy = false,
                                errorKind = null,
                                errorDetail = null,
                                tooManyPending = false,
                                polledMachines = null,
                                seenInList = true,
                                joinedOnline = false,
                                outcome = null,
                                nowMs = now,
                                askedManagerId = askedManager,
                                askedRoster = askedRoster,
                                askedRosterHolder = askedRosterHolder,
                                pendingIncarnationById = demoIncarnationMap,
                                panelTargetIncarnation = panelBoundIncarnation,
                                panelContinuityLost = false,
                                panelPendingExpectedManager = null,
                                panelPendingPreMoveManager = null,
                                activeAddReservedCanonicalNames = nextReservedAfterSyncDemo,
                            ),
                        )
                    }
                    null
                } else {
                    val demoScope = runtime.hubCoroutineScope
                    val demoSessionToken = cur.sessionToken
                    val reservationToken = ++demoAddReservationSeq
                    // P2-03(R30): Bind existing-row oversized Demo reuse reservations to their observed
                    // incarnation/continuity so a newer rename can never be overwritten on retry!
                    val reuseIncarnation = if (reusableListed != null) {
                        ensureSinglePendingIncarnationLocked(reusableListed)
                        pendingIncarnationById[demoId]?.token
                    } else {
                        reusableReserved?.expectedIncarnation
                    }
                    val reuseContinuity = if (reusableListed != null) {
                        TargetContinuitySnapshot.of(reusableListed)
                    } else {
                        reusableReserved?.expectedContinuity
                    }
                    resetPanelIncarnationBindingLocked()
                    pendingDemoAddReservations[demoId] = PendingDemoAddReservation(
                        token = reservationToken,
                        machineId = demoId,
                        canonicalName = canonicalValidName,
                        machine = pendingDemoMachine,
                        isExistingReuse = reusableDemo != null,
                        everObservedInRoster = reusableListed != null || reusableReserved?.everObservedInRoster == true,
                        expectedIncarnation = reuseIncarnation,
                        expectedContinuity = reuseContinuity,
                    )
                    val demoReservedNames = activeAddReservedCanonicalNamesLocked()
                    state.update { st ->
                        st.copy(
                            computerPairing = st.computerPairing.copy(
                                code = code,
                                busy = false,
                                errorKind = null,
                                errorDetail = null,
                                tooManyPending = false,
                                polledMachines = null,
                                seenInList = false,
                                joinedOnline = false,
                                outcome = null,
                                nowMs = now,
                                askedManagerId = askedManager,
                                askedRoster = askedRoster,
                                askedRosterHolder = askedRosterHolder,
                                panelTargetIncarnation = null,
                                panelContinuityLost = false,
                                panelPendingExpectedManager = null,
                                panelPendingPreMoveManager = null,
                                activeAddReservedCanonicalNames = demoReservedNames,
                            ),
                        )
                    }
                    demoScope?.createLazyTrackedJob {
                        try {
                            while (true) {
                                val snapMachines = synchronized(runtime.hubStorageLock) {
                                    if (runtime.lifecycleGen != hubGen) return@createLazyTrackedJob
                                    val activeRes = pendingDemoAddReservations[demoId]?.takeIf { it.token == reservationToken }
                                        ?: return@createLazyTrackedJob
                                    val latest = state.value
                                    if (latest.workspaceMode != WorkspaceMode.Demo) return@createLazyTrackedJob
                                    // P2-02(R20), P2-03(R30) & P2-06(R31): Fail closed when a bound reuse incarnation
                                    // is missing or rotated, and always republish reserved names on retirement!
                                    val existingRow = latest.machineById[demoId]
                                    val reuseDiverged = activeRes.isExistingReuse && existingRow != null && (
                                        activeRes.expectedContinuity?.matches(existingRow) == false ||
                                            (activeRes.expectedIncarnation != null &&
                                                pendingIncarnationById[demoId]?.token != activeRes.expectedIncarnation)
                                        )
                                    if ((existingRow != null && (existingRow.online || !existingRow.pending)) ||
                                        reuseDiverged ||
                                        demoId in everJoinedOnlineMachineIds ||
                                        demoId in locallyRejectedRosterSeqByMachine
                                    ) {
                                        retireDemoAddReservationAndPublishLocked(demoId)
                                        return@createLazyTrackedJob
                                    }
                                    latest.machines
                                }
                                val (nextMachines, nextHolder) = withContext(ioDispatcher) {
                                    val updated = if (snapMachines.any { it.id == demoId }) {
                                        snapMachines.map { m -> if (m.id == demoId) pendingDemoMachine else m }
                                    } else {
                                        snapMachines + pendingDemoMachine
                                    }
                                    updated to SpatialMachineIndexHolder.of(updated)
                                }
                                val done = synchronized(runtime.hubStorageLock) {
                                    if (runtime.lifecycleGen != hubGen) return@createLazyTrackedJob
                                    val activeRes = pendingDemoAddReservations[demoId]?.takeIf { it.token == reservationToken }
                                        ?: return@createLazyTrackedJob
                                    val latest = state.value
                                    if (latest.workspaceMode != WorkspaceMode.Demo) return@createLazyTrackedJob
                                    val existingRow = latest.machineById[demoId]
                                    val reuseDiverged = activeRes.isExistingReuse && existingRow != null && (
                                        activeRes.expectedContinuity?.matches(existingRow) == false ||
                                            (activeRes.expectedIncarnation != null &&
                                                pendingIncarnationById[demoId]?.token != activeRes.expectedIncarnation)
                                        )
                                    if ((existingRow != null && (existingRow.online || !existingRow.pending)) ||
                                        reuseDiverged ||
                                        demoId in everJoinedOnlineMachineIds ||
                                        demoId in locallyRejectedRosterSeqByMachine
                                    ) {
                                        retireDemoAddReservationAndPublishLocked(demoId)
                                        return@createLazyTrackedJob
                                    }
                                    if (latest.machines !== snapMachines) {
                                        false
                                    } else {
                                        pendingDemoAddReservations.remove(demoId)
                                        val nextReservedNames = activeAddReservedCanonicalNamesLocked()
                                        val workerIncarnations = syncPendingIncarnationsLocked(nextHolder.index!!.pendingMachines)
                                        val isSamePanelNow = state.value.computerPairing.sessionToken == demoSessionToken &&
                                            state.value.computerPairing.code?.machine == demoId
                                        if (isSamePanelNow && panelBoundIncarnation == null) {
                                            bindPanelIncarnationLocked(pendingDemoMachine)
                                        }
                                        state.update { st ->
                                            val samePanel = st.computerPairing.sessionToken == demoSessionToken &&
                                                st.computerPairing.code?.machine == demoId
                                            st.copy(
                                                machinesMutationSeq = st.machinesMutationSeq + 1L,
                                                machines = nextMachines,
                                                machineIndexHolder = nextHolder,
                                                computerPairing = if (samePanel) {
                                                    st.computerPairing.copy(
                                                        seenInList = true,
                                                        pendingIncarnationById = workerIncarnations,
                                                        panelTargetIncarnation = panelBoundIncarnation,
                                                        activeAddReservedCanonicalNames = nextReservedNames,
                                                    )
                                                } else {
                                                    st.computerPairing.copy(
                                                        pendingIncarnationById = workerIncarnations,
                                                        activeAddReservedCanonicalNames = nextReservedNames,
                                                    )
                                                },
                                            )
                                        }
                                        true
                                    }
                                }
                                if (done) break
                            }
                        } finally {
                            withContext(NonCancellable) {
                                synchronized(runtime.hubStorageLock) {
                                    if (runtime.lifecycleGen == hubGen &&
                                        pendingDemoAddReservations[demoId]?.token == reservationToken
                                    ) {
                                        retireDemoAddReservationAndPublishLocked(demoId)
                                    }
                                }
                            }
                        }
                    }
                }
                val visibleNow = isPollingVisibleLocked()
                wasPollingVisible = visibleNow
                if (visibleNow) {
                    ensureWaitingLoopLocked(hubGen = hubGen, sessionToken = cur.sessionToken)
                }
                return@synchronized demoAddJob
            }

            val conn = runtime.activeLiveConnection
            val startSocketGen = currentLiveSocketGenerationLocked(conn)
            val expectedRoute = captureExpectedRouteLocked(conn)
            if (startSocketGen == null || !isLiveAuthorityValidLocked(hubGen, conn, requireAddFeature = true)) {
                state.update {
                    it.copy(
                        computerPairing = it.computerPairing.copy(
                            errorKind = SpatialComputerPairingErrorKind.Offline,
                            errorDetail = null,
                        ),
                    )
                }
                return
            }
            val wire = resolveWireLocked(conn, expectedRoute = expectedRoute) ?: return
            val scope = runtime.hubCoroutineScope ?: return
            val reqSeq = ++codeRequestSeq
            val sessionToken = cur.sessionToken
            val startEpoch = socketAuthorityEpoch
            val startRosterSeq = runtime.machinesRosterAuthoritySeq
            // P1-03(R16): Capture O(1) immutable cached key/pending sets from MachineIndex — zero full-roster copy on UI thread!
            val observedAtStart = ui.machineById.keys
            val observedRostersAfterStart = ArrayList<Map<String, Machine>>()
            val observationOverflow = AddObservationOverflowFlag()
            val pendingAtStart = ui.pendingMachineIds
            // P2-01(R31), P1-02(R31) & P1-01(R36): Snapshot initial candidate rows, pre-dispatch enriched
            // incarnation snapshots, & seed all initial canonical names!
            val initialPendingRowsById = HashMap<String, Machine>(sameNamePending.size)
            val initialIncarnationSnapshotsById = HashMap<String, TargetContinuitySnapshot>(sameNamePending.size)
            val initialCanonicalNames = HashSet<String>()
            SpatialComputerPairingModel.canonicalNameKey(validName).takeIf(String::isNotEmpty)?.let(initialCanonicalNames::add)
            for (pid in sameNamePending) {
                ui.machineById[pid]?.let { row ->
                    initialPendingRowsById[pid] = row
                    initialCanonicalNames.addAll(canonicalNamesForTransition(row))
                    pendingIncarnationById[pid]?.snapshot?.let { snap ->
                        initialIncarnationSnapshotsById[pid] = snap
                    }
                }
            }
            val addReservation = ActiveAddReservation(
                reqSeq = reqSeq,
                addName = validName,
                pendingIds = sameNamePending.toMutableSet(),
                canonicalNames = initialCanonicalNames,
            )
            activeAddReservations[reqSeq] = addReservation
            tooManyPendingBaselineIds = null
            tooManyPendingBaselineCount = null
            val nextReservedNames = activeAddReservedCanonicalNamesLocked()
            state.update { st ->
                st.copy(
                    computerPairing = st.computerPairing.copy(
                        busy = true,
                        errorKind = null,
                        errorDetail = null,
                        tooManyPending = false,
                        activeAddReservedCanonicalNames = nextReservedNames,
                    ),
                )
            }
            prepareCodeRequestLocked(
                CodeRequestDispatch(
                    scope = scope,
                    hubGen = hubGen,
                    connection = conn,
                    expectedRoute = expectedRoute,
                    startSocketGen = startSocketGen,
                    startSocketAuthorityEpoch = startEpoch,
                    startRosterSeq = startRosterSeq,
                    addName = validName,
                    sameNamePendingIds = sameNamePending,
                    pendingIdsAtStart = pendingAtStart,
                    observedMachineIdsAtStart = observedAtStart,
                    observedRostersAfterStart = observedRostersAfterStart,
                    observationOverflow = observationOverflow,
                    initialPendingRowsById = initialPendingRowsById,
                    initialIncarnationSnapshotsById = initialIncarnationSnapshotsById,
                    sessionToken = sessionToken,
                    reqSeq = reqSeq,
                    relinkMachineId = null,
                    relinkOpId = null,
                    askedManager = askedManager,
                    askedRoster = askedRoster,
                    askedRosterHolder = askedRosterHolder,
                    call = { wire.add(validName, cur.os, askedManager) },
                ),
            )
        }
        jobToStart?.start()
    }

    fun requestNewLink(
        expectedMachineId: String? = null,
        expectedSessionToken: Long? = null,
        expectedHubGen: Long? = null,
        expectedIncarnation: Long? = null,
    ) {
        val jobToStart = synchronized(runtime.hubStorageLock) {
            val hubGen = runtime.lifecycleGen
            if (expectedHubGen != null && expectedHubGen != hubGen) return
            val ui = state.value
            val cur = ui.computerPairing
            val id = cur.machineId ?: return
            if (expectedMachineId != null && id != expectedMachineId) return
            if (expectedSessionToken != null && cur.sessionToken != expectedSessionToken) return
            if (!cur.panelOpen ||
                cur.panelContinuityLost ||
                cur.busy ||
                isMachineReservedForMutationLocked(id)
            ) {
                return
            }
            val existingForConsent = SpatialComputerPairingModel.resolveMachineIndexed(cur, ui.machineById)
            if (existingForConsent != null && existingForConsent.pending && id !in pendingIncarnationById) {
                ensureSinglePendingIncarnationLocked(existingForConsent)
            }
            val currentIncarnation = pendingIncarnationById[id]?.token
            // P1-01(R21): Reject Relink when rendered incarnation or panel-bound incarnation no longer matches!
            if (expectedIncarnation != null && currentIncarnation != expectedIncarnation) return
            if (panelBoundIncarnation != null && currentIncarnation != null && currentIncarnation != panelBoundIncarnation) return
            if (existingForConsent != null && panelBoundContinuity != null && !panelBoundContinuity!!.matches(existingForConsent)) return
            // P1-03: Permanently refuse relink if this computer was ever observed online in this hub lifecycle.
            if (id in everJoinedOnlineMachineIds) return
            // P2-04: Both Expired and Offline relink paths MUST enforce live MachinesAddFeature!
            if (!canAddLiveNowLocked()) {
                val isOffline = ui.workspaceMode is WorkspaceMode.Live &&
                    !SpatialComputerPairingModel.isLiveOnline(ui.workspaceMode)
                state.update {
                    it.copy(
                        computerPairing = it.computerPairing.copy(
                            errorKind = if (isOffline) {
                                SpatialComputerPairingErrorKind.Offline
                            } else {
                                SpatialComputerPairingErrorKind.Unsupported
                            },
                            errorDetail = null,
                        ),
                    )
                }
                return
            }
            val existingMachine = SpatialComputerPairingModel.resolveMachineIndexed(cur, ui.machineById)
            val currentStage = SpatialComputerPairingModel.stageForResolvedMachine(cur, existingMachine)
            // P1-R4-02: Enforce centralized relink eligibility (including errorCode == "never_connected" for listed machines).
            if (!SpatialComputerPairingModel.canRelinkTarget(
                    workspaceMode = ui.workspaceMode,
                    hubFeatures = ui.hubFeatures,
                    state = cur,
                    machine = existingMachine,
                    stage = currentStage,
                )
            ) {
                return
            }

            if (ui.workspaceMode == WorkspaceMode.Demo && wireOverride == null) {
                val now = clock()
                val demoUrl = "https://demo.persona.local/pair/$id-relink-${++demoMachineSeq}"
                val shown = cur.shownName(existingMachine)
                val code = SpatialComputerPairingCode(
                    machine = id,
                    name = shown,
                    pairUrl = demoUrl,
                    expiresAtMs = now + SpatialComputerPairingModel.COMPUTER_CODE_LIFE_MS,
                    trust = "pending",
                    added = false,
                    command = "persona-link pair '$demoUrl'",
                    linuxInstall = "curl -fsSL https://demo.persona.local/install.sh | sh -s -- --pair '$demoUrl'",
                    manager = cur.askedManagerId,
                )
                state.update { st ->
                    st.copy(
                        computerPairing = st.computerPairing.copy(
                            code = code,
                            busy = false,
                            errorKind = null,
                            errorDetail = null,
                            tooManyPending = false,
                            polledMachines = null,
                            seenInList = existingMachine != null,
                            joinedOnline = false,
                            outcome = null,
                            nowMs = now,
                        ),
                    )
                }
                val visibleNow = isPollingVisibleLocked()
                wasPollingVisible = visibleNow
                if (visibleNow) {
                    ensureWaitingLoopLocked(hubGen = hubGen, sessionToken = cur.sessionToken)
                }
                return
            }
            val conn = runtime.activeLiveConnection
            val startSocketGen = currentLiveSocketGenerationLocked(conn)
            val expectedRoute = captureExpectedRouteLocked(conn)
            // P1-R5-02: Require socket-bound fresh machine-roster authority before relinking!
            if (startSocketGen == null ||
                !isLiveAuthorityValidLocked(hubGen, conn, requireAddFeature = true) ||
                !hasFreshMachineRosterAuthorityLocked(conn, expectedSocketGen = startSocketGen)
            ) {
                state.update {
                    it.copy(
                        computerPairing = it.computerPairing.copy(
                            errorKind = SpatialComputerPairingErrorKind.Offline,
                            errorDetail = null,
                        ),
                    )
                }
                return
            }
            val wire = resolveWireLocked(conn, expectedRoute = expectedRoute) ?: return
            val scope = runtime.hubCoroutineScope ?: return
            val reqSeq = ++codeRequestSeq
            val relinkOpId = ++machineOpSeq
            val sessionToken = cur.sessionToken
            val askedManager = cur.askedManagerId
            val askedRoster = cur.askedRoster ?: cur.managerRoster
            val askedRosterHolder = if (cur.askedRoster != null) cur.askedRosterHolder else cur.managerRosterHolder
            val startEpoch = socketAuthorityEpoch
            val relinkOp = ActiveMachineOp(
                opId = relinkOpId,
                machineId = id,
                kind = MachineOpKind.Relink,
                source = DecisionSource.Panel,
                sessionToken = sessionToken,
                normalizedNames = normalizedNamesForMachine(existingMachine),
                // P2-03(R20) & P1-01(R23): Initialize continuity from enriched incarnation entry AND bind exact token!
                targetContinuity = existingMachine?.let { m ->
                    pendingIncarnationById[id]?.snapshot?.merge(m) ?: TargetContinuitySnapshot.of(m)
                },
                targetIncarnation = currentIncarnation,
            )
            activeMachineOps[id] = relinkOp
            state.update { st ->
                st.copy(
                    computerPairing = st.computerPairing.copy(
                        busy = true,
                        errorKind = null,
                        errorDetail = null,
                        tooManyPending = false,
                        relinkingMachineId = id,
                    ),
                )
            }
            prepareCodeRequestLocked(
                CodeRequestDispatch(
                    scope = scope,
                    hubGen = hubGen,
                    connection = conn,
                    expectedRoute = expectedRoute,
                    startSocketGen = startSocketGen,
                    startSocketAuthorityEpoch = startEpoch,
                    startRosterSeq = runtime.machinesRosterAuthoritySeq,
                    addName = null,
                    sameNamePendingIds = HashSet(),
                    pendingIdsAtStart = emptySet(),
                    observedMachineIdsAtStart = emptySet(),
                    observedRostersAfterStart = ArrayList(),
                    sessionToken = sessionToken,
                    reqSeq = reqSeq,
                    relinkMachineId = id,
                    relinkOpId = relinkOpId,
                    askedManager = askedManager,
                    askedRoster = askedRoster,
                    askedRosterHolder = askedRosterHolder,
                    call = { wire.again(id) },
                ),
                relinkOp = relinkOp,
            )
        }
        jobToStart.start()
    }

    private fun prepareCodeRequestLocked(
        dispatch: CodeRequestDispatch,
        relinkOp: ActiveMachineOp? = null,
    ): Job {
        val job = dispatch.scope.createLazyTrackedJob {
            var shouldRefreshAfterCodeFailure = false
            try {
                // P1-01, P2-02 & P2-04: Enter `ioDispatcher` FIRST, then revalidate authority and
                // atomically mark `dispatchedOnWire = true` under `hubStorageLock` immediately before
                // the HTTP call with zero suspension points in between.
                val result: Result<ComputerCode>? = try {
                    withContext(ioDispatcher) {
                        val stillAuthorized = synchronized(runtime.hubStorageLock) {
                            val uiNow = state.value
                            val cur = uiNow.computerPairing
                            val nowSockGen = currentLiveSocketGenerationLocked(dispatch.connection)
                            val req = activeCodeRequest?.takeIf { it.reqSeq == dispatch.reqSeq }
                            val routeOk = isExpectedRouteActiveLocked(dispatch.connection, dispatch.expectedRoute)
                            val baseOk = req != null &&
                                routeOk &&
                                isLiveAuthorityValidLocked(dispatch.hubGen, dispatch.connection, requireAddFeature = true) &&
                                nowSockGen != null &&
                                nowSockGen == dispatch.startSocketGen &&
                                socketAuthorityEpoch == dispatch.startSocketAuthorityEpoch &&
                                cur.panelOpen &&
                                cur.sessionToken == dispatch.sessionToken &&
                                codeRequestSeq == dispatch.reqSeq &&
                                cur.outcome == null
                            val ok = if (!baseOk) {
                                false
                            } else if (dispatch.relinkMachineId != null) {
                                // P1-02, P1-03 & P1-R5-02: Revalidate socket-bound machine authority,
                                // persistent join history, shared destructive exclusion, & strict relink eligibility!
                                val m = SpatialComputerPairingModel.resolveMachineIndexed(cur, uiNow.machineById)
                                val stg = SpatialComputerPairingModel.stageForResolvedMachine(cur, m)
                                val currentRelinkOp = activeMachineOps[dispatch.relinkMachineId]?.takeIf { it.opId == dispatch.relinkOpId }
                                // P2-03(R20): Verify original enqueue-time incarnation continuity before wire dispatch!
                                val relinkContinuityOk = currentRelinkOp != null &&
                                    !currentRelinkOp.continuityAmbiguous &&
                                    !currentRelinkOp.disappearedInAuthoritativeRoster &&
                                    (currentRelinkOp.targetContinuity == null ||
                                        (m != null && currentRelinkOp.targetContinuity!!.matches(m)))
                                relinkContinuityOk &&
                                    dispatch.relinkMachineId !in everJoinedOnlineMachineIds &&
                                    !isMachineReservedForMutationLocked(dispatch.relinkMachineId, excludeOpId = dispatch.relinkOpId) &&
                                    hasFreshMachineRosterAuthorityLocked(
                                        dispatch.connection,
                                        expectedSocketGen = dispatch.startSocketGen,
                                    ) &&
                                    SpatialComputerPairingModel.canRelinkTarget(
                                        workspaceMode = uiNow.workspaceMode,
                                        hubFeatures = uiNow.hubFeatures,
                                        state = cur,
                                        machine = m,
                                        stage = stg,
                                    )
                            } else {
                                // P1-R3-05, P1-R4-01, P1-R5-01, P2-02, P2-03 & P2-R5-05: Revalidate originating
                                // socket gen, modern roster manager resolution, non-installing/online status,
                                // exact manager identity, AND absence of conflicting same-name pending mutations!
                                val currentSameNamePending = dispatch.addName?.let {
                                    sameNamePendingIdsForLocked(uiNow, it)
                                } ?: emptySet()
                                val sameNameBusy = currentSameNamePending.any { mid ->
                                    isMachineReservedForMutationLocked(mid, excludeAddReqSeq = dispatch.reqSeq)
                                } || (dispatch.addName != null && (
                                    hasConflictingMachineOpForNameLocked(dispatch.addName) ||
                                        hasConflictingAddReservationForNameLocked(
                                            validName = dispatch.addName,
                                            sameNamePendingIds = currentSameNamePending,
                                            excludeReqSeq = dispatch.reqSeq,
                                        )
                                    ))
                                val modernManagerOk = cur.rosterLoadState != SpatialRosterLoadState.Ready ||
                                    !dispatch.askedManager.isNullOrBlank()
                                val stageNow = SpatialComputerPairingModel.stageForResolvedMachine(
                                    cur,
                                    SpatialComputerPairingModel.resolveMachineIndexed(cur, uiNow.machineById),
                                )
                                val projNow = cur.managerRosterProjection
                                cur.mode == SpatialComputerPairingMode.Add &&
                                    cur.code == null &&
                                    modernManagerOk &&
                                    !sameNameBusy &&
                                    stageNow == SpatialComputerPairingStage.Form &&
                                    SpatialComputerPairingModel.isRosterResolvedForAdd(cur.rosterLoadState) &&
                                    rosterAuthoritySocketGen == dispatch.startSocketGen &&
                                    SpatialComputerPairingModel.installingAssistantForAddingIndexed(
                                        projection = projNow,
                                        selectedManagerId = cur.selectedManagerId,
                                        observedDefaultManagerId = uiNow.observedDefaultManagerId,
                                    ) == null &&
                                    SpatialComputerPairingModel.offlineAssistantForAddingIndexed(
                                        projection = projNow,
                                        selectedManagerId = cur.selectedManagerId,
                                        observedDefaultManagerId = uiNow.observedDefaultManagerId,
                                    ) == null &&
                                    SpatialComputerPairingModel.resolveAddManagerIdIndexed(
                                        projection = projNow,
                                        selectedManagerId = cur.selectedManagerId,
                                        observedDefaultManagerId = uiNow.observedDefaultManagerId,
                                    ) == dispatch.askedManager
                            }
                            if (ok && req != null) {
                                if (dispatch.addName != null) {
                                    val ids = sameNamePendingIdsForLocked(state.value, dispatch.addName)
                                    req.sameNamePendingIds.addAll(ids)
                                    activeAddReservations[dispatch.reqSeq]?.let { res ->
                                        res.pendingIds.addAll(ids)
                                        res.dispatchedOnWire = true
                                    }
                                }
                                req.dispatchedOnWire = true
                                if (dispatch.relinkMachineId != null && dispatch.relinkOpId != null) {
                                    val opEntry = activeMachineOps[dispatch.relinkMachineId]
                                        ?.takeIf { it.opId == dispatch.relinkOpId }
                                    opEntry?.dispatchedOnWire = true
                                    val names = normalizedNamesForMachine(state.value.machineById[dispatch.relinkMachineId]).apply {
                                        opEntry?.normalizedNames?.let(::addAll)
                                    }
                                    dispatchedMachineReservations[dispatch.relinkOpId] = DispatchedMachineReservation(
                                        opId = dispatch.relinkOpId,
                                        machineId = dispatch.relinkMachineId,
                                        kind = MachineOpKind.Relink,
                                        normalizedNames = names,
                                    )
                                }
                            } else if (runtime.lifecycleGen == dispatch.hubGen &&
                                cur.sessionToken == dispatch.sessionToken &&
                                codeRequestSeq == dispatch.reqSeq
                            ) {
                                state.update { st -> st.copy(computerPairing = st.computerPairing.copy(busy = false)) }
                            }
                            ok
                        }
                        if (!stillAuthorized) {
                            null
                        } else {
                            Result.success(dispatch.call())
                        }
                    }
                } catch (cancelled: CancellationException) {
                    throw cancelled
                } catch (t: Throwable) {
                    Result.failure(t)
                }
                if (result == null) return@createLazyTrackedJob
                synchronized(runtime.hubStorageLock) {
                    if (runtime.lifecycleGen != dispatch.hubGen) {
                        return@createLazyTrackedJob
                    }
                    val cur = state.value.computerPairing
                    val stillOwnsPanel = cur.panelOpen &&
                        cur.sessionToken == dispatch.sessionToken &&
                        codeRequestSeq == dispatch.reqSeq &&
                        cur.outcome == null
                    // P1-02, P2-01 & P1-03(R22): Revalidate live connection identity, originating route,
                    // originating socket generation, authority epoch, and MachinesAddFeature using the
                    // dispatched-completion check so temporary ping degradation (`Connecting`) on the SAME
                    // authenticated socket/route/epoch NEVER discards a server-created pairing code!
                    val nowSockGen = currentLiveSocketGenerationLocked(
                        expectedConnection = dispatch.connection,
                        allowTemporaryDegradation = true,
                    )
                    val completionAuthorized = isExpectedRouteActiveLocked(dispatch.connection, dispatch.expectedRoute) &&
                        isLiveDispatchedCompletionValidLocked(
                            dispatch.hubGen,
                            dispatch.connection,
                            requireAddFeature = true,
                        ) &&
                        nowSockGen != null &&
                        nowSockGen == dispatch.startSocketGen &&
                        socketAuthorityEpoch == dispatch.startSocketAuthorityEpoch
                    if (!stillOwnsPanel) {
                        // P1-02(R17), P1-04(R18) & P1-01(R28): Dispatched Add/Relink finished after panel
                        // close/replace; suppress stale presentation updates, ALWAYS register & publish any
                        // explicit manager move BEFORE releasing the Add reservation, and request refresh!
                        result.onSuccess { wireCode ->
                            if (completionAuthorized && dispatch.relinkMachineId == null) {
                                if (wireCode.added) {
                                    everJoinedOnlineMachineIds.remove(wireCode.machine)
                                }
                                val listedRow = state.value.machineById[wireCode.machine]
                                // P1-01(R34): Share continuity evaluation across detached and attached paths;
                                // NEVER clear an established `panelContinuityLost` or rebind an ambiguous detached Add!
                                val eval = evaluateAddTargetContinuityLocked(wireCode, dispatch, listedRow)
                                val affectsDisplayedPanel = cur.panelOpen &&
                                    cur.outcome == null &&
                                    cur.machineId == wireCode.machine &&
                                    !cur.panelContinuityLost &&
                                    !eval.replacementOrDiverged &&
                                    !eval.overflowed
                                if (registerUnresolvedManagerTransitionIfNeededLocked(
                                        wireCode = wireCode,
                                        dispatch = dispatch,
                                        listedRow = listedRow,
                                        affectsDisplayedPanel = affectsDisplayedPanel,
                                        enrichedSnapshot = eval.targetSnap,
                                        sawNonPending = eval.sawNonPending,
                                    )
                                ) {
                                    val nextTransitions = unresolvedTransitionExpectedMapLocked()
                                    val nextTransitionNames = unresolvedTransitionCanonicalNamesLocked()
                                    val expectedCodeMgr = panelPendingExpectedManager
                                    val listedMgr = panelPendingPreMoveManager
                                    state.update { st ->
                                        val cpNow = st.computerPairing
                                        st.copy(
                                            computerPairing = cpNow.copy(
                                                unresolvedTransitionExpectedById = nextTransitions,
                                                unresolvedTransitionCanonicalNames = nextTransitionNames,
                                                seenInList = if (affectsDisplayedPanel && !cpNow.panelContinuityLost) false else cpNow.seenInList,
                                                panelTargetIncarnation = if (affectsDisplayedPanel && !cpNow.panelContinuityLost) null else cpNow.panelTargetIncarnation,
                                                panelPendingExpectedManager = if (affectsDisplayedPanel && !cpNow.panelContinuityLost) expectedCodeMgr else cpNow.panelPendingExpectedManager,
                                                panelPendingPreMoveManager = if (affectsDisplayedPanel && !cpNow.panelContinuityLost) listedMgr else cpNow.panelPendingPreMoveManager,
                                            ),
                                        )
                                    }
                                }
                            }
                        }
                        shouldRefreshAfterCodeFailure = true
                        return@synchronized
                    }
                    if (!completionAuthorized) {
                        shouldRefreshAfterCodeFailure = true
                        state.update { st -> st.copy(computerPairing = st.computerPairing.copy(busy = false)) }
                        return@synchronized
                    }
                    val uiNow = state.value
                    if (dispatch.relinkMachineId != null) {
                        val relinkOpNow = activeMachineOps[dispatch.relinkMachineId]?.takeIf { it.opId == dispatch.relinkOpId }
                            ?: return@synchronized
                        val target = SpatialComputerPairingModel.resolveMachineIndexed(cur, uiNow.machineById)
                        val stgNow = SpatialComputerPairingModel.stageForResolvedMachine(cur, target)
                        // P2-03(R20): Detect ambiguous incarnation continuity for Relink (disappeared and
                        // replaced by another computer with the same ID, or identity fields diverged): suppress
                        // BOTH stale success code publication AND stale `409 not_pending -> Confirmed` outcome,
                        // and trigger authoritative reconciliation instead!
                        val relinkContinuityAmbiguous = relinkOpNow.continuityAmbiguous ||
                            (relinkOpNow.disappearedInAuthoritativeRoster && target != null) ||
                            (target != null && relinkOpNow.targetContinuity?.matches(target) == false)
                        if (relinkContinuityAmbiguous) {
                            shouldRefreshAfterCodeFailure = true
                            state.update { st -> st.copy(computerPairing = st.computerPairing.copy(busy = false)) }
                            return@synchronized
                        }
                        if (target == null) {
                            // P1-01(R14): Target remains absent when dispatched Relink finished; never expose a
                            // one-time code for an unverified/potentially removed computer, and trigger authoritative refresh!
                            shouldRefreshAfterCodeFailure = true
                            state.update { st -> st.copy(computerPairing = st.computerPairing.copy(busy = false)) }
                            return@synchronized
                        }
                        if (dispatch.relinkMachineId in everJoinedOnlineMachineIds ||
                            !hasFreshMachineRosterAuthorityLocked(
                                dispatch.connection,
                                expectedSocketGen = dispatch.startSocketGen,
                                allowTemporaryDegradation = true,
                            ) ||
                            !SpatialComputerPairingModel.canRelinkTarget(
                                workspaceMode = uiNow.workspaceMode,
                                hubFeatures = uiNow.hubFeatures,
                                state = cur,
                                machine = target,
                                stage = stgNow,
                                allowTemporaryDegradation = true,
                            )
                        ) {
                            state.update { st -> st.copy(computerPairing = st.computerPairing.copy(busy = false)) }
                            return@synchronized
                        }
                    } else {
                        // P2-02: Add was already dispatched on this exact live socket; do NOT discard
                        // the server's one-time code just because a routine ManagersEvent invalidated
                        // `rosterAuthoritySocketGen` while the HTTP response was in flight!
                        // P1-01(R30): Register any unresolved manager transition BEFORE early-returning on
                        // panel mode/code changes so Add exclusion NEVER drops during roster omission!
                        if (cur.mode != SpatialComputerPairingMode.Add || cur.code != null) {
                            result.onSuccess { wireCode ->
                                val listedRow = uiNow.machineById[wireCode.machine]
                                val eval = evaluateAddTargetContinuityLocked(wireCode, dispatch, listedRow)
                                val affectsDisplayedPanel = cur.outcome == null &&
                                    cur.machineId == wireCode.machine &&
                                    !cur.panelContinuityLost &&
                                    !eval.replacementOrDiverged &&
                                    !eval.overflowed
                                val registered = registerUnresolvedManagerTransitionIfNeededLocked(
                                    wireCode = wireCode,
                                    dispatch = dispatch,
                                    listedRow = listedRow,
                                    affectsDisplayedPanel = affectsDisplayedPanel,
                                    enrichedSnapshot = eval.targetSnap,
                                    sawNonPending = eval.sawNonPending,
                                )
                                if (registered) {
                                    val nextTransitions = unresolvedTransitionExpectedMapLocked()
                                    val nextTransitionNames = unresolvedTransitionCanonicalNamesLocked()
                                    val expectedCodeMgr = panelPendingExpectedManager
                                    val listedMgr = panelPendingPreMoveManager
                                    state.update { st ->
                                        val cpNow = st.computerPairing
                                        st.copy(
                                            computerPairing = cpNow.copy(
                                                busy = false,
                                                unresolvedTransitionExpectedById = nextTransitions,
                                                unresolvedTransitionCanonicalNames = nextTransitionNames,
                                                seenInList = if (affectsDisplayedPanel && !cpNow.panelContinuityLost) false else cpNow.seenInList,
                                                panelTargetIncarnation = if (affectsDisplayedPanel && !cpNow.panelContinuityLost) null else cpNow.panelTargetIncarnation,
                                                panelPendingExpectedManager = if (affectsDisplayedPanel && !cpNow.panelContinuityLost) expectedCodeMgr else cpNow.panelPendingExpectedManager,
                                                panelPendingPreMoveManager = if (affectsDisplayedPanel && !cpNow.panelContinuityLost) listedMgr else cpNow.panelPendingPreMoveManager,
                                            ),
                                        )
                                    }
                                    return@createLazyTrackedJob
                                }
                            }
                            state.update { st -> st.copy(computerPairing = st.computerPairing.copy(busy = false)) }
                            return@createLazyTrackedJob
                        }
                    }
                    result.fold(
                        onSuccess = { wireCode ->
                            // P1-R3-03: Verify returned wireCode.machine matches requested relink target before publishing.
                            if (dispatch.relinkMachineId != null && wireCode.machine != dispatch.relinkMachineId) {
                                state.update { st ->
                                    st.copy(
                                        computerPairing = st.computerPairing.copy(
                                            busy = false,
                                            errorKind = SpatialComputerPairingErrorKind.Failed,
                                            errorDetail = null,
                                        ),
                                    )
                                }
                                return@fold
                            }
                            val alreadyListed = uiNow.machineById[wireCode.machine]
                            // P2-01: Refuse publishing a code if the target computer is undergoing a decision/relink,
                            // was locally rejected after dispatch, was observed in ANY roster at or after Add start
                            // and subsequently disappeared (even when `added == true`!), or was a reused computer
                            // (`!added`) absent after a newer roster!
                            if (dispatch.relinkMachineId == null) {
                                val targetId = wireCode.machine
                                val rejectedAfterStart =
                                    (locallyRejectedRosterSeqByMachine[targetId] ?: -1L) > dispatch.startRosterSeq
                                val eval = evaluateAddTargetContinuityLocked(wireCode, dispatch, alreadyListed)
                                val observedAndRemoved =
                                    (targetId in dispatch.observedMachineIdsAtStart ||
                                        dispatch.observedRostersAfterStart.any { targetId in it }) &&
                                        alreadyListed == null
                                val reusedAndRemoved =
                                    !wireCode.added &&
                                        runtime.machinesRosterAuthoritySeq > dispatch.startRosterSeq &&
                                        alreadyListed == null
                                val suppressedByGuard = targetId in activeMachineOps ||
                                    dispatchedMachineReservations.values.any { it.machineId == targetId } ||
                                    isExternalMachineMutationActiveLocked(targetId) ||
                                    rejectedAfterStart ||
                                    observedAndRemoved ||
                                    eval.replacementOrDiverged ||
                                    eval.overflowed ||
                                    reusedAndRemoved
                                if (suppressedByGuard) {
                                    val registeredBeforeSuppress = registerUnresolvedManagerTransitionIfNeededLocked(
                                        wireCode = wireCode,
                                        dispatch = dispatch,
                                        listedRow = alreadyListed,
                                        affectsDisplayedPanel = false,
                                        enrichedSnapshot = eval.targetSnap,
                                        sawNonPending = eval.sawNonPending,
                                    )
                                    shouldRefreshAfterCodeFailure = true
                                    val nextTransitions = if (registeredBeforeSuppress) {
                                        unresolvedTransitionExpectedMapLocked()
                                    } else {
                                        null
                                    }
                                    val nextTransitionNames = if (registeredBeforeSuppress) {
                                        unresolvedTransitionCanonicalNamesLocked()
                                    } else {
                                        null
                                    }
                                    state.update { st ->
                                        val cpNow = st.computerPairing
                                        st.copy(
                                            computerPairing = cpNow.copy(
                                                busy = false,
                                                errorKind = SpatialComputerPairingErrorKind.Failed,
                                                errorDetail = null,
                                                unresolvedTransitionExpectedById = nextTransitions ?: cpNow.unresolvedTransitionExpectedById,
                                                unresolvedTransitionCanonicalNames = nextTransitionNames ?: cpNow.unresolvedTransitionCanonicalNames,
                                            ),
                                        )
                                    }
                                    return@fold
                                }
                            }
                            // P2-04 & P2-01(R26): Determine manager-transition deferral BEFORE recording
                            // online-join history so a pre-move online old-owner row never taints `joinedOnline`!
                            if (dispatch.relinkMachineId == null && wireCode.added) {
                                everJoinedOnlineMachineIds.remove(wireCode.machine)
                            }
                            val liveIncarnationMap = ensurePendingIncarnationsForUiLocked(uiNow)
                            var deferredMoveBinding = false
                            if (dispatch.relinkMachineId == null) {
                                // P1-01(R35): Retain full Add continuity evaluation across registration AND direct
                                // binding so intermediate-only metadata (e.g. hostname) is never discarded!
                                val attachEval = evaluateAddTargetContinuityLocked(wireCode, dispatch, alreadyListed)
                                if (registerUnresolvedManagerTransitionIfNeededLocked(
                                        wireCode = wireCode,
                                        dispatch = dispatch,
                                        listedRow = alreadyListed,
                                        affectsDisplayedPanel = true,
                                        enrichedSnapshot = attachEval.targetSnap,
                                        sawNonPending = attachEval.sawNonPending,
                                    )
                                ) {
                                    deferredMoveBinding = true
                                } else if (alreadyListed != null && alreadyListed.pending) {
                                    bindPanelIncarnationLocked(alreadyListed)
                                    val preExistingSnap = pendingIncarnationById[alreadyListed.id]?.snapshot
                                    val candidateSnap = attachEval.targetSnap?.copyWithManager(alreadyListed.manager)?.merge(alreadyListed)
                                    val enrichedDirect = when {
                                        preExistingSnap != null && candidateSnap != null &&
                                            preExistingSnap.copyWithManager(alreadyListed.manager).matches(alreadyListed) ->
                                            preExistingSnap.mergeSnapshot(candidateSnap)
                                        preExistingSnap != null &&
                                            preExistingSnap.copyWithManager(alreadyListed.manager).matches(alreadyListed) ->
                                            preExistingSnap
                                        else -> candidateSnap
                                    }
                                    if (enrichedDirect != null) {
                                        panelBoundContinuity = enrichedDirect
                                        pendingIncarnationById[alreadyListed.id]?.let { entry ->
                                            pendingIncarnationById[alreadyListed.id] = MachineIncarnationEntry(
                                                token = entry.token,
                                                snapshot = enrichedDirect,
                                            )
                                        }
                                    }
                                } else {
                                    val confirmedAtComplete = alreadyListed != null && !alreadyListed.pending
                                    resetPanelIncarnationBindingLocked()
                                    if (confirmedAtComplete || attachEval.sawNonPending) {
                                        panelObservedConfirmed = true
                                    }
                                }
                            }
                            if (!deferredMoveBinding && alreadyListed != null && alreadyListed.pending && alreadyListed.online) {
                                recordObservedJoinedOnlineLocked(listOf(alreadyListed))
                            }
                            val now = clock()
                            val localExpires = SpatialComputerPairingModel.localExpiry(wireCode.expiresAt, now)
                            val wrapped = SpatialComputerPairingCode.from(wireCode, localExpires)
                            tooManyPendingBaselineIds = null
                            tooManyPendingBaselineCount = null
                            state.update { st ->
                                st.copy(
                                    computerPairing = st.computerPairing.copy(
                                        code = wrapped,
                                        busy = false,
                                        errorKind = null,
                                        errorDetail = null,
                                        tooManyPending = false,
                                        // P1-01(R16): Preserve unrelated detached failures across Add/Relink success;
                                        // only clear a failure notice belonging to this exact paired computer!
                                        blockingRemovalFailures = st.computerPairing.blockingRemovalFailures.filterNot {
                                            it.machineId == wireCode.machine
                                        },
                                        polledMachines = null,
                                        seenInList = alreadyListed != null && !deferredMoveBinding,
                                        joinedOnline = !deferredMoveBinding && (
                                            alreadyListed?.online == true ||
                                                wireCode.machine in everJoinedOnlineMachineIds
                                            ),
                                        outcome = null,
                                        nowMs = now,
                                        askedManagerId = dispatch.askedManager,
                                        askedRoster = dispatch.askedRoster,
                                        askedRosterHolder = dispatch.askedRosterHolder,
                                        pendingIncarnationById = liveIncarnationMap,
                                        panelTargetIncarnation = panelBoundIncarnation,
                                        panelContinuityLost = st.computerPairing.panelContinuityLost,
                                        panelPendingExpectedManager = panelPendingExpectedManager,
                                        panelPendingPreMoveManager = panelPendingPreMoveManager,
                                        unresolvedTransitionExpectedById = unresolvedTransitionExpectedMapLocked(),
                    unresolvedTransitionCanonicalNames = unresolvedTransitionCanonicalNamesLocked(),
                                    ),
                                )
                            }
                            val visibleNow = isPollingVisibleLocked()
                            wasPollingVisible = visibleNow
                            if (visibleNow) {
                                ensureWaitingLoopLocked(hubGen = dispatch.hubGen, sessionToken = dispatch.sessionToken)
                            }
                        },
                        onFailure = { err ->
                            val (kind, detail) = SpatialComputerPairingModel.classifyError(err)
                            val codedCode = hubCodedFailure(err)?.code?.trim()?.lowercase(Locale.ROOT)
                            // P2-02(R19): Per `docs/protocol/protocol.md:660, 685`, `409 not_pending` on Relink
                            // means another client already confirmed this computer; suppress stale retryable error,
                            // retire stale relink eligibility immediately, and request authoritative reconciliation!
                            val isRelinkNotPending = dispatch.relinkMachineId != null && codedCode == "not_pending"
                            if (isRelinkNotPending) {
                                tooManyPendingBaselineIds = null
                                tooManyPendingBaselineCount = null
                                shouldRefreshAfterCodeFailure = true
                                pollOpSeq += 1L
                                pollJob?.cancel()
                                pollJob = null
                                waitingLoopJob?.cancel()
                                waitingLoopJob = null
                                state.update { st ->
                                    val cp = st.computerPairing
                                    val tracksRelink = !cp.panelContinuityLost && cp.machineId == dispatch.relinkMachineId
                                    st.copy(
                                        computerPairing = cp.copy(
                                            busy = false,
                                            errorKind = null,
                                            errorDetail = null,
                                            tooManyPending = false,
                                            outcome = if (tracksRelink) SpatialComputerPairOutcome.Confirmed else cp.outcome,
                                        ),
                                    )
                                }
                                return@fold
                            }
                            if (codedCode == "not_pending") {
                                shouldRefreshAfterCodeFailure = true
                            }
                            val isTooMany = kind == SpatialComputerPairingErrorKind.TooManyPending
                            val currentPendingIds = uiNow.pendingMachineIds
                            val atVisibleCap = currentPendingIds.size >= SpatialComputerPairingModel.MAX_PENDING_COMPUTERS
                            // P2-06, P2-09 & P2-02: Only suppress a delayed 429 when capacity was genuinely freed
                            // (roster is below the cap, visible pending count strictly decreased below start count,
                            // AND a baseline pending ID left pending); never mistake replacement ([A,B] -> [B,C]
                            // with a hidden pending computer or [A,B,C] -> [B,C,D]) for available capacity!
                            val slotAlreadyFreedDuringAdd = isTooMany &&
                                !atVisibleCap &&
                                currentPendingIds.size < dispatch.pendingIdsAtStart.size &&
                                dispatch.pendingIdsAtStart.any { it !in currentPendingIds }
                            if (slotAlreadyFreedDuringAdd) {
                                tooManyPendingBaselineIds = null
                                tooManyPendingBaselineCount = null
                                shouldRefreshAfterCodeFailure = true
                                state.update { st ->
                                    st.copy(
                                        computerPairing = st.computerPairing.copy(
                                            busy = false,
                                            errorKind = SpatialComputerPairingErrorKind.Failed,
                                            errorDetail = null,
                                            tooManyPending = false,
                                        ),
                                    )
                                }
                            } else {
                                if (isTooMany) {
                                    tooManyPendingBaselineIds = if (atVisibleCap ||
                                        currentPendingIds.size >= dispatch.pendingIdsAtStart.size
                                    ) {
                                        currentPendingIds
                                    } else {
                                        dispatch.pendingIdsAtStart + currentPendingIds
                                    }
                                    tooManyPendingBaselineCount = maxOf(
                                        dispatch.pendingIdsAtStart.size,
                                        currentPendingIds.size,
                                    )
                                } else {
                                    tooManyPendingBaselineIds = null
                                    tooManyPendingBaselineCount = null
                                }
                                state.update { st ->
                                    st.copy(
                                        computerPairing = st.computerPairing.copy(
                                            busy = false,
                                            errorKind = kind,
                                            errorDetail = detail,
                                            tooManyPending = isTooMany,
                                        ),
                                    )
                                }
                            }
                        },
                    )
                }
            } finally {
                withContext(NonCancellable) {
                    synchronized(runtime.hubStorageLock) {
                        val removedDispatchedRelink = dispatch.relinkOpId?.let { dispatchedMachineReservations.remove(it) } != null
                        if (runtime.lifecycleGen == dispatch.hubGen) {
                            val removedAddRes = activeAddReservations.remove(dispatch.reqSeq) != null
                            detachedDispatchedCodeRequests.remove(dispatch.reqSeq)
                            if (activeCodeRequest?.reqSeq == dispatch.reqSeq) {
                                activeCodeRequest = null
                            }
                            val removedActiveRelink = dispatch.relinkMachineId != null && dispatch.relinkOpId != null &&
                                activeMachineOps[dispatch.relinkMachineId]?.opId == dispatch.relinkOpId
                            if (removedActiveRelink) {
                                activeMachineOps.remove(dispatch.relinkMachineId)
                            }
                            if (removedActiveRelink || removedDispatchedRelink || removedAddRes) {
                                val nextRelink = relinkingMachineIdSnapshotLocked()
                                val nextReservedNames = if (removedAddRes) {
                                    activeAddReservedCanonicalNamesLocked()
                                } else {
                                    null
                                }
                                state.update { st ->
                                    val cp = st.computerPairing
                                    st.copy(
                                        computerPairing = cp.copy(
                                            busy = if (removedActiveRelink && cp.sessionToken == dispatch.sessionToken) false else cp.busy,
                                            relinkingMachineId = nextRelink,
                                            activeAddReservedCanonicalNames = nextReservedNames ?: cp.activeAddReservedCanonicalNames,
                                        ),
                                    )
                                }
                            }
                        }
                    }
                }
            }
            if (shouldRefreshAfterCodeFailure) {
                onRequestLiveRefresh(dispatch.hubGen)
            }
        }
        activeCodeRequest = ActiveCodeRequest(
            reqSeq = dispatch.reqSeq,
            sessionToken = dispatch.sessionToken,
            relinkMachineId = dispatch.relinkMachineId,
            relinkOpId = dispatch.relinkOpId,
            job = job,
            addName = dispatch.addName,
            sameNamePendingIds = dispatch.sameNamePendingIds,
            observedRostersAfterStart = dispatch.observedRostersAfterStart,
            observationOverflow = dispatch.observationOverflow,
        )
        if (relinkOp != null) {
            relinkOp.job = job
        }
        return job
    }

    /** Demo-only helper that simulates the paired computer coming online in `pending` state. */
    fun simulateDemoComputerJoined(expectedHubGen: Long? = null) {
        val jobToStart: Job? = synchronized(runtime.hubStorageLock) {
            val hubGen = runtime.lifecycleGen
            if (expectedHubGen != null && expectedHubGen != hubGen) return
            val ui = state.value
            if (ui.workspaceMode != WorkspaceMode.Demo) return
            val cur = ui.computerPairing
            val code = cur.code ?: return
            if (cur.outcome != null) return
            val slug = code.name.lowercase(Locale.ROOT)
                .replace(Regex("[^a-z0-9]+"), "-")
                .trim('-')
                .ifEmpty { "computer" }
            val osWire = when (cur.os) {
                ComputerOs.Mac -> "darwin"
                ComputerOs.Linux -> "linux"
                ComputerOs.Windows -> "windows"
            }
            // P2-04(R22): Keep simulated Demo machine identity (`os`, `hostname`, `kind`, `manager`)
            // consistent with the existing Demo pending row instead of mutating it when the user switches
            // install-instruction OS tabs after reusing a computer name!
            val existingRes = pendingDemoAddReservations[code.machine]
            val existingRow = ui.machineById[code.machine]
            val existingDemo = existingRow ?: existingRes?.machine
            val demoMachine = Machine(
                id = code.machine,
                name = existingDemo?.name ?: code.name,
                kind = existingDemo?.kind ?: "link",
                online = true,
                hostname = existingDemo?.hostname ?: "$slug.local",
                os = existingDemo?.os ?: osWire,
                trust = "pending",
                errorCode = null,
                lastSeen = java.time.Instant.ofEpochMilli(clock()).toString(),
                manager = existingDemo?.manager ?: code.manager,
            )
            // P2-03(R25): Capture unified admission guards shared across BOTH sync and oversized branches!
            val capturedReservationToken = existingRes?.token
            val capturedIncarnation = pendingIncarnationById[demoMachine.id]?.token
            val wasObservedAtStart = existingRow != null
            val capturedRejectedSeq = locallyRejectedRosterSeqByMachine[demoMachine.id]
            val capturedContinuity = existingDemo?.let(TargetContinuitySnapshot::of)
            fun isSimulatedJoinAllowedLocked(latest: SpatialUiState): Boolean {
                val latestRejectedSeq = locallyRejectedRosterSeqByMachine[demoMachine.id]
                if (latestRejectedSeq != null && latestRejectedSeq != capturedRejectedSeq) return false
                val resTokenNow = pendingDemoAddReservations[demoMachine.id]?.token
                if (capturedReservationToken != null && resTokenNow != null && resTokenNow != capturedReservationToken) return false
                val liveRow = latest.machineById[demoMachine.id]
                if (liveRow == null && (wasObservedAtStart || resTokenNow == null || (capturedReservationToken != null && resTokenNow != capturedReservationToken))) {
                    return false
                }
                if (liveRow != null && !liveRow.pending) return false
                if (capturedIncarnation != null && liveRow != null && pendingIncarnationById[demoMachine.id]?.token != capturedIncarnation) return false
                if (capturedReservationToken != null && capturedIncarnation == null && resTokenNow != capturedReservationToken) {
                    if (liveRow == null || !liveRow.pending || capturedContinuity?.matches(liveRow) != true) return false
                }
                if (liveRow != null && capturedContinuity != null && !capturedContinuity.matches(liveRow)) return false
                if (isMachineReservedForMutationLocked(demoMachine.id)) return false
                return true
            }
            if (!isSimulatedJoinAllowedLocked(ui)) return
            // P1-04(R17) & P2-08(R23): Base sync admission on RESULTING roster size (<= 64),
            // offloading oversized Demo roster transformations onto `ioDispatcher`!
            val resultingJoinedSize = if (existingRow != null) ui.machines.size else ui.machines.size + 1
            if (resultingJoinedSize <= SpatialPortPreviewModel.SYNC_INDEX_FALLBACK_SESSION_LIMIT) {
                pendingDemoAddReservations.remove(demoMachine.id)
                val nextReservedAfterJoin = activeAddReservedCanonicalNamesLocked()
                val nextMachines = ui.machines.filterNot { it.id == demoMachine.id } + demoMachine
                val holder = SpatialMachineIndexHolder.of(nextMachines)
                recordObservedJoinedOnlineLocked(listOf(demoMachine))
                val joinedIncarnations = syncPendingIncarnationsLocked(holder.index!!.pendingMachines)
                if (panelBoundIncarnation == null) {
                    bindPanelIncarnationLocked(demoMachine)
                } else if (panelBoundIncarnation == joinedIncarnations[demoMachine.id]) {
                    panelBoundContinuity = panelBoundContinuity?.merge(demoMachine) ?: TargetContinuitySnapshot.of(demoMachine)
                }
                state.update { st ->
                    st.copy(
                        machinesMutationSeq = st.machinesMutationSeq + 1L,
                        machines = nextMachines,
                        machineIndexHolder = holder,
                        computerPairing = st.computerPairing.copy(
                            polledMachines = null,
                            seenInList = true,
                            joinedOnline = true,
                            nowMs = clock(),
                            pendingIncarnationById = joinedIncarnations,
                            panelTargetIncarnation = panelBoundIncarnation,
                            activeAddReservedCanonicalNames = nextReservedAfterJoin,
                        ),
                    )
                }
                null
            } else {
                val scope = runtime.hubCoroutineScope ?: return
                val sessionToken = cur.sessionToken
                scope.createLazyTrackedJob {
                    while (true) {
                        val snapshotMachines = synchronized(runtime.hubStorageLock) {
                            if (runtime.lifecycleGen != hubGen) return@createLazyTrackedJob
                            val latest = state.value
                            if (latest.workspaceMode != WorkspaceMode.Demo) return@createLazyTrackedJob
                            val latestCp = latest.computerPairing
                            if (latestCp.sessionToken != sessionToken || latestCp.code?.machine != demoMachine.id || latestCp.outcome != null) {
                                return@createLazyTrackedJob
                            }
                            if (!isSimulatedJoinAllowedLocked(latest)) {
                                return@createLazyTrackedJob
                            }
                            latest.machines
                        }
                        val (nextMachines, holder) = withContext(ioDispatcher) {
                            val updated = snapshotMachines.filterNot { it.id == demoMachine.id } + demoMachine
                            updated to SpatialMachineIndexHolder.of(updated)
                        }
                        val committed = synchronized(runtime.hubStorageLock) {
                            if (runtime.lifecycleGen != hubGen) return@createLazyTrackedJob
                            val latest = state.value
                            if (latest.workspaceMode != WorkspaceMode.Demo) return@createLazyTrackedJob
                            val latestCp = latest.computerPairing
                            if (latestCp.sessionToken != sessionToken || latestCp.code?.machine != demoMachine.id || latestCp.outcome != null) {
                                return@createLazyTrackedJob
                            }
                            if (!isSimulatedJoinAllowedLocked(latest)) {
                                return@createLazyTrackedJob
                            }
                            if (latest.machines !== snapshotMachines) {
                                false
                            } else {
                                // P2-02(R20): Retire any delayed oversized Demo Add reservation for this ID
                                // atomically when committing the newer joined online row!
                                pendingDemoAddReservations.remove(demoMachine.id)
                                val nextReservedAfterJoin = activeAddReservedCanonicalNamesLocked()
                                recordObservedJoinedOnlineLocked(listOf(demoMachine))
                                val joinedIncarnations = syncPendingIncarnationsLocked(holder.index!!.pendingMachines)
                                if (panelBoundIncarnation == null) {
                                    bindPanelIncarnationLocked(demoMachine)
                                } else if (panelBoundIncarnation == joinedIncarnations[demoMachine.id]) {
                                    panelBoundContinuity = panelBoundContinuity?.merge(demoMachine) ?: TargetContinuitySnapshot.of(demoMachine)
                                }
                                state.update { st ->
                                    st.copy(
                                        machinesMutationSeq = st.machinesMutationSeq + 1L,
                                        machines = nextMachines,
                                        machineIndexHolder = holder,
                                        computerPairing = st.computerPairing.copy(
                                            polledMachines = null,
                                            seenInList = true,
                                            joinedOnline = true,
                                            nowMs = clock(),
                                            pendingIncarnationById = joinedIncarnations,
                                            panelTargetIncarnation = panelBoundIncarnation,
                                            activeAddReservedCanonicalNames = nextReservedAfterJoin,
                                        ),
                                    )
                                }
                                true
                            }
                        }
                        if (committed) break
                    }
                }
            }
        }
        jobToStart?.start()
    }

    fun answerPanel(
        confirm: Boolean,
        expectedMachineId: String? = null,
        expectedSessionToken: Long? = null,
        expectedHubGen: Long? = null,
        expectedIncarnation: Long? = null,
    ) {
        val outcome = if (confirm) SpatialComputerPairOutcome.Confirmed else SpatialComputerPairOutcome.Rejected
        dispatchDecision(
            machineId = expectedMachineId,
            expectedSessionToken = expectedSessionToken,
            confirm = confirm,
            outcome = outcome,
            source = DecisionSource.Panel,
            expectedHubGen = expectedHubGen,
            expectedIncarnation = expectedIncarnation,
        )
    }

    /** Removes a pending blocking computer shown when the hub returns `too_many_pending`. */
    fun removeBlockingPending(
        machineId: String,
        expectedSessionToken: Long? = null,
        expectedHubGen: Long? = null,
        expectedIncarnation: Long? = null,
    ) {
        if (machineId.isBlank()) return
        dispatchDecision(
            machineId = machineId,
            expectedSessionToken = expectedSessionToken,
            confirm = false,
            outcome = SpatialComputerPairOutcome.Rejected,
            source = DecisionSource.BlockingList,
            expectedHubGen = expectedHubGen,
            expectedIncarnation = expectedIncarnation,
        )
    }

    /** Confirms or rejects a pending computer directly from its machine card in `SpatialMachinesWorkbench`. */
    fun answerInlinePending(
        machineId: String,
        confirm: Boolean,
        expectedHubGen: Long? = null,
        expectedIncarnation: Long? = null,
    ) {
        if (machineId.isBlank()) return
        val outcome = if (confirm) SpatialComputerPairOutcome.Confirmed else SpatialComputerPairOutcome.Rejected
        dispatchDecision(
            machineId = machineId,
            expectedSessionToken = null,
            confirm = confirm,
            outcome = outcome,
            source = DecisionSource.InlineCard,
            expectedHubGen = expectedHubGen,
            expectedIncarnation = expectedIncarnation,
        )
    }

    private fun resolveTargetPendingMachineLocked(
        ui: SpatialUiState,
        source: DecisionSource,
        targetId: String,
    ): Machine? {
        val row = when (source) {
            DecisionSource.Panel -> SpatialComputerPairingModel.resolveMachineIndexed(
                ui.computerPairing,
                ui.machineById,
            )?.takeIf { it.id == targetId }
            DecisionSource.BlockingList, DecisionSource.InlineCard ->
                ui.machineById[targetId]
        } ?: return null
        // P1-01(R25): Exclude stale pre-move owner rows across ALL decision sources during deferral!
        if (isRowDeferredByManagerTransitionLocked(row)) return null
        return row
    }

    /**
     * Unified per-machine decision dispatcher shared across panel, blocking-list, and inline card controls
     * (`P1-02`, `P1-03`, `P1-04`):
     * - Serializes all decisions and relinks per `machineId` in [activeMachineOps].
     * - Validates `machine_trust` capability, pending status, and online status (for confirm) at both
     *   dispatch AND execution across all three entry points.
     * - Keeps dispatched HTTP mutations alive and exclusive across panel close/replace so conflicting
     *   decisions can never race while the original HTTP mutation is still in flight.
     */
    private fun dispatchDecision(
        machineId: String?,
        expectedSessionToken: Long?,
        confirm: Boolean,
        outcome: SpatialComputerPairOutcome,
        source: DecisionSource,
        expectedHubGen: Long?,
        expectedIncarnation: Long? = null,
    ) {
        val jobToStart: Job? = synchronized(runtime.hubStorageLock) {
            val hubGen = runtime.lifecycleGen
            if (expectedHubGen != null && expectedHubGen != hubGen) return
            val ui = state.value
            val cur = ui.computerPairing
            val targetId = when (source) {
                DecisionSource.Panel -> {
                    if (!cur.panelOpen || cur.panelContinuityLost || cur.answering != null || cur.busy) return
                    if (expectedSessionToken != null && cur.sessionToken != expectedSessionToken) return
                    val currentId = cur.machineId ?: return
                    if (machineId != null && machineId != currentId) return
                    currentId
                }
                DecisionSource.BlockingList -> {
                    if (!cur.panelOpen || cur.removingBlockingId != null) return
                    if (expectedSessionToken != null && cur.sessionToken != expectedSessionToken) return
                    machineId
                }
                DecisionSource.InlineCard -> machineId
            }?.trim()?.takeIf(String::isNotEmpty) ?: return

            if (isMachineReservedForMutationLocked(targetId)) {
                return
            }

            // P1-04: Validate target pending status & confirmation eligibility across ALL 3 entry points.
            val targetMachine = resolveTargetPendingMachineLocked(ui, source, targetId) ?: return
            if (!targetMachine.pending) return
            if (confirm && !targetMachine.online) return

            // P1-01(R21) & P2-07(R22): O(1) single-machine incarnation validation under hubStorageLock!
            if (targetId !in pendingIncarnationById) {
                ensureSinglePendingIncarnationLocked(targetMachine)
            }
            val currentIncarnation = pendingIncarnationById[targetId]?.token
            if (expectedIncarnation != null && currentIncarnation != expectedIncarnation) return
            if (source == DecisionSource.Panel) {
                if (panelTargetDisappeared) return
                if (panelBoundIncarnation != null && currentIncarnation != panelBoundIncarnation) return
                if (panelBoundContinuity != null && !panelBoundContinuity!!.matches(targetMachine)) return
            }

            if (ui.workspaceMode == WorkspaceMode.Demo && wireOverride == null) {
                if (source == DecisionSource.Panel || (cur.panelOpen && cur.machineId == targetId)) {
                    pollOpSeq += 1L
                    pollJob?.cancel()
                    pollJob = null
                    waitingLoopJob?.cancel()
                    waitingLoopJob = null
                }
                // P1-04(R17): Keep bounded <= 64 Demo rosters synchronous with immutable MachineIndexHolder;
                // offload oversized (> 64) Demo roster transformations & index construction onto `ioDispatcher`!
                if (ui.machines.size <= SpatialPortPreviewModel.SYNC_INDEX_FALLBACK_SESSION_LIMIT) {
                    val nextDemoMachines = if (confirm) {
                        ui.machines.map { m -> if (m.id == targetId) m.copy(trust = null, online = true) else m }
                    } else {
                        ui.machines.filterNot { it.id == targetId }
                    }
                    val nextHolder = SpatialMachineIndexHolder.of(nextDemoMachines)
                    val nextPendingIds = nextHolder.index!!.pendingMachineIds
                    val clearTooMany = evaluateAndUpdateTooManyBaselineLocked(
                        currentlyBlocked = cur.tooManyPending,
                        currentPendingIds = nextPendingIds,
                        allowUnbaselinedClear = true,
                    )
                    everJoinedOnlineMachineIds.remove(targetId)
                    if (!confirm) {
                        recordLocallyRejectedMachineLocked(targetId, runtime.machinesRosterAuthoritySeq + 1L)
                    }
                    applyLocalMachinesMutationLocked(
                        nextMachines = nextDemoMachines,
                        prebuiltIndex = nextHolder,
                    ) { st ->
                        val cp = st.computerPairing
                        val panelMatchesTarget = !cp.panelContinuityLost &&
                            !panelTargetDisappeared &&
                            cp.panelOpen &&
                            cp.machineId == targetId &&
                            (panelBoundIncarnation == null || currentIncarnation == panelBoundIncarnation)
                        val affectsPanel = (source == DecisionSource.Panel && !cp.panelContinuityLost) || panelMatchesTarget
                        st.copy(
                            computerPairing = cp.copy(
                                answering = if (source == DecisionSource.Panel) null else cp.answering,
                                removingBlockingId = if (source == DecisionSource.BlockingList) null else cp.removingBlockingId,
                                tooManyPending = if (clearTooMany) false else cp.tooManyPending,
                                outcome = if (affectsPanel) outcome else cp.outcome,
                                errorKind = null,
                                errorDetail = null,
                                inlineCardErrorByMachine = cp.inlineCardErrorByMachine - targetId,
                                blockingRemovalFailures = cp.blockingRemovalFailures.filterNot { it.machineId == targetId },
                            ),
                        )
                    }
                    return@synchronized null
                }
                val demoScope = runtime.hubCoroutineScope ?: return
                val opId = ++machineOpSeq
                val sessionToken = if (source == DecisionSource.InlineCard) null else cur.sessionToken
                val opKind = if (confirm) MachineOpKind.Confirm else MachineOpKind.Reject
                val op = ActiveMachineOp(
                    opId = opId,
                    machineId = targetId,
                    kind = opKind,
                    source = source,
                    sessionToken = sessionToken,
                    normalizedNames = normalizedNamesForMachine(targetMachine),
                    // P2-03(R24): Initialize oversized Demo operations with enriched continuity AND exact
                    // incarnation token so worker retries/commits abort on any intervening replacement!
                    targetContinuity = pendingIncarnationById[targetId]?.snapshot?.merge(targetMachine)
                        ?: TargetContinuitySnapshot.of(targetMachine),
                    targetIncarnation = currentIncarnation,
                )
                activeMachineOps[targetId] = op
                if (source == DecisionSource.BlockingList) {
                    activeBlockingListOpId = opId
                }
                state.update { st ->
                    val cp = st.computerPairing
                    st.copy(
                        computerPairing = cp.copy(
                            answering = if (source == DecisionSource.Panel) outcome else cp.answering,
                            removingBlockingId = if (source == DecisionSource.BlockingList) targetId else cp.removingBlockingId,
                            activeDecisionByMachine = decisionMapSnapshotLocked(),
                        ),
                    )
                }
                val demoJob = demoScope.createLazyTrackedJob {
                    try {
                        // P1-06(R18): Fence oversized Demo decision commits by roster reference identity
                        // and recompute off-main-thread on concurrent roster changes so parallel Confirm/Reject
                        // operations NEVER overwrite each other!
                        while (true) {
                            val snapshotMachines = synchronized(runtime.hubStorageLock) {
                                if (runtime.lifecycleGen != hubGen) return@createLazyTrackedJob
                                val activeOp = activeMachineOps[targetId]?.takeIf { it.opId == opId }
                                    ?: return@createLazyTrackedJob
                                val latestTarget = state.value.machineById[targetId]
                                val latestIncarnation = if (latestTarget != null && latestTarget.pending) {
                                    pendingIncarnationById[targetId]?.token
                                } else {
                                    null
                                }
                                val continuityInvalid = activeOp.continuityAmbiguous ||
                                    activeOp.disappearedInAuthoritativeRoster ||
                                    (latestTarget != null && activeOp.targetContinuity?.matches(latestTarget) == false) ||
                                    (activeOp.targetIncarnation != null && latestIncarnation != activeOp.targetIncarnation)
                                if (latestTarget == null || !latestTarget.pending || (confirm && !latestTarget.online) || continuityInvalid) {
                                    activeMachineOps.remove(targetId)
                                    val ownsBlocking = source == DecisionSource.BlockingList && activeBlockingListOpId == opId
                                    if (ownsBlocking) activeBlockingListOpId = null
                                    val nextDecisionMap = decisionMapSnapshotLocked()
                                    state.update { st ->
                                        val cp = st.computerPairing
                                        st.copy(
                                            computerPairing = cp.copy(
                                                answering = if (source == DecisionSource.Panel && cp.sessionToken == sessionToken) null else cp.answering,
                                                removingBlockingId = if (ownsBlocking) null else cp.removingBlockingId,
                                                activeDecisionByMachine = nextDecisionMap,
                                            ),
                                        )
                                    }
                                    return@createLazyTrackedJob
                                }
                                state.value.machines
                            }
                            val (nextDemoMachines, nextHolder) = withContext(ioDispatcher) {
                                val transformed = if (confirm) {
                                    snapshotMachines.map { m -> if (m.id == targetId) m.copy(trust = null, online = true) else m }
                                } else {
                                    snapshotMachines.filterNot { it.id == targetId }
                                }
                                transformed to SpatialMachineIndexHolder.of(transformed)
                            }
                            val committed = synchronized(runtime.hubStorageLock) {
                                if (runtime.lifecycleGen != hubGen) return@createLazyTrackedJob
                                val activeOp = activeMachineOps[targetId]?.takeIf { it.opId == opId }
                                    ?: return@createLazyTrackedJob
                                val latestTarget = state.value.machineById[targetId]
                                val latestIncarnation = if (latestTarget != null && latestTarget.pending) {
                                    pendingIncarnationById[targetId]?.token
                                } else {
                                    null
                                }
                                val continuityInvalid = activeOp.continuityAmbiguous ||
                                    activeOp.disappearedInAuthoritativeRoster ||
                                    (latestTarget != null && activeOp.targetContinuity?.matches(latestTarget) == false) ||
                                    (activeOp.targetIncarnation != null && latestIncarnation != activeOp.targetIncarnation)
                                if (latestTarget == null || !latestTarget.pending || (confirm && !latestTarget.online) || continuityInvalid) {
                                    activeMachineOps.remove(targetId)
                                    val ownsBlocking = source == DecisionSource.BlockingList && activeBlockingListOpId == opId
                                    if (ownsBlocking) activeBlockingListOpId = null
                                    val nextDecisionMap = decisionMapSnapshotLocked()
                                    state.update { st ->
                                        val cp = st.computerPairing
                                        st.copy(
                                            computerPairing = cp.copy(
                                                answering = if (source == DecisionSource.Panel && cp.sessionToken == sessionToken) null else cp.answering,
                                                removingBlockingId = if (ownsBlocking) null else cp.removingBlockingId,
                                                activeDecisionByMachine = nextDecisionMap,
                                            ),
                                        )
                                    }
                                    return@createLazyTrackedJob
                                }
                                if (state.value.machines !== snapshotMachines) {
                                    false
                                } else {
                                    activeMachineOps.remove(targetId)
                                    val ownsBlockingMarker = source == DecisionSource.BlockingList &&
                                        activeBlockingListOpId == opId
                                    if (ownsBlockingMarker) activeBlockingListOpId = null
                                    val nextPendingIds = nextHolder.index!!.pendingMachineIds
                                    val clearTooMany = evaluateAndUpdateTooManyBaselineLocked(
                                        currentlyBlocked = state.value.computerPairing.tooManyPending,
                                        currentPendingIds = nextPendingIds,
                                        allowUnbaselinedClear = true,
                                    )
                                    everJoinedOnlineMachineIds.remove(targetId)
                                    if (!confirm) {
                                        recordLocallyRejectedMachineLocked(targetId, runtime.machinesRosterAuthoritySeq + 1L)
                                    }
                                    val nextDecisionMap = decisionMapSnapshotLocked()
                                    applyLocalMachinesMutationLocked(
                                        nextMachines = nextDemoMachines,
                                        prebuiltIndex = nextHolder,
                                    ) { st ->
                                        val cp = st.computerPairing
                                        val panelMatchesTarget = !cp.panelContinuityLost &&
                                            !panelTargetDisappeared &&
                                            cp.panelOpen &&
                                            cp.machineId == targetId &&
                                            (panelBoundIncarnation == null || currentIncarnation == panelBoundIncarnation)
                                        val affectsPanel = (source == DecisionSource.Panel && cp.sessionToken == sessionToken && !cp.panelContinuityLost) ||
                                            panelMatchesTarget
                                        val clearTooManyErr = clearTooMany &&
                                            cp.errorKind == SpatialComputerPairingErrorKind.TooManyPending
                                        val clearPanelErr = affectsPanel ||
                                            (ownsBlockingMarker && clearTooMany) ||
                                            clearTooManyErr
                                        st.copy(
                                            computerPairing = cp.copy(
                                                answering = if (source == DecisionSource.Panel && cp.sessionToken == sessionToken) null else cp.answering,
                                                removingBlockingId = if (ownsBlockingMarker) null else cp.removingBlockingId,
                                                tooManyPending = if (clearTooMany) false else cp.tooManyPending,
                                                outcome = if (affectsPanel) outcome else cp.outcome,
                                                errorKind = if (clearPanelErr) null else cp.errorKind,
                                                errorDetail = if (clearPanelErr) null else cp.errorDetail,
                                                activeDecisionByMachine = nextDecisionMap,
                                                inlineCardErrorByMachine = cp.inlineCardErrorByMachine - targetId,
                                                blockingRemovalFailures = cp.blockingRemovalFailures.filterNot { it.machineId == targetId },
                                            ),
                                        )
                                    }
                                    true
                                }
                            }
                            if (committed) break
                        }
                    } finally {
                        withContext(NonCancellable) {
                            synchronized(runtime.hubStorageLock) {
                                if (runtime.lifecycleGen == hubGen && activeMachineOps[targetId]?.opId == opId) {
                                    activeMachineOps.remove(targetId)
                                    val ownsBlocking = source == DecisionSource.BlockingList && activeBlockingListOpId == opId
                                    if (ownsBlocking) activeBlockingListOpId = null
                                    val nextDecisionMap = decisionMapSnapshotLocked()
                                    state.update { st ->
                                        val cp = st.computerPairing
                                        st.copy(
                                            computerPairing = cp.copy(
                                                answering = if (source == DecisionSource.Panel && cp.sessionToken == sessionToken) null else cp.answering,
                                                removingBlockingId = if (ownsBlocking) null else cp.removingBlockingId,
                                                activeDecisionByMachine = nextDecisionMap,
                                            ),
                                        )
                                    }
                                }
                            }
                        }
                    }
                }
                op.job = demoJob
                return@synchronized demoJob
            }

            // P1-04 & P1-R5-02: Enforce live MachineTrustFeature & socket-bound fresh machine-roster authority!
            val conn = runtime.activeLiveConnection
            val startSocketGen = currentLiveSocketGenerationLocked(conn)
            val expectedRoute = captureExpectedRouteLocked(conn)
            val trustFeatureAllowed = canDecideTrustLiveNowLocked() &&
                isLiveAuthorityValidLocked(hubGen, conn, requireAddFeature = false, requireTrustFeature = true)
            val freshRosterAllowed = startSocketGen != null &&
                hasFreshMachineRosterAuthorityLocked(conn, expectedSocketGen = startSocketGen)
            if (!trustFeatureAllowed || !freshRosterAllowed) {
                val isOffline = !freshRosterAllowed ||
                    (ui.workspaceMode is WorkspaceMode.Live && !SpatialComputerPairingModel.isLiveOnline(ui.workspaceMode))
                val errKind = if (isOffline) {
                    SpatialComputerPairingErrorKind.Offline
                } else {
                    SpatialComputerPairingErrorKind.Unsupported
                }
                state.update { st ->
                    val cp = st.computerPairing
                    st.copy(
                        computerPairing = if (source == DecisionSource.InlineCard) {
                            cp.copy(
                                inlineCardErrorByMachine = cp.inlineCardErrorByMachine +
                                    (targetId to SpatialInlinePairingError(errKind, null)),
                            )
                        } else {
                            cp.copy(errorKind = errKind, errorDetail = null)
                        },
                    )
                }
                return@synchronized null
            }
            val wire = resolveWireLocked(conn, expectedRoute = expectedRoute) ?: return
            val scope = runtime.hubCoroutineScope ?: return
            val opId = ++machineOpSeq
            val sessionToken = if (source == DecisionSource.InlineCard) null else cur.sessionToken
            val startEpoch = socketAuthorityEpoch
            val opKind = if (confirm) MachineOpKind.Confirm else MachineOpKind.Reject
            val op = ActiveMachineOp(
                opId = opId,
                machineId = targetId,
                kind = opKind,
                source = source,
                sessionToken = sessionToken,
                normalizedNames = normalizedNamesForMachine(targetMachine),
                // P1-01(R20) & P1-01(R23): Initialize continuity from enriched incarnation entry (preserving
                // metadata across partial null rosters!) AND capture exact bound incarnation token!
                targetContinuity = pendingIncarnationById[targetId]?.snapshot?.merge(targetMachine)
                    ?: TargetContinuitySnapshot.of(targetMachine),
                targetIncarnation = currentIncarnation,
            )
            activeMachineOps[targetId] = op
            if (source == DecisionSource.BlockingList) {
                activeBlockingListOpId = opId
            }
            state.update { st ->
                val cp = st.computerPairing
                val clearStaleBlockingFailure = source == DecisionSource.BlockingList &&
                    cp.errorKind != SpatialComputerPairingErrorKind.TooManyPending
                val nextBlockingFailures = if (source == DecisionSource.BlockingList) {
                    cp.blockingRemovalFailures.filterNot { it.machineId == targetId }
                } else {
                    cp.blockingRemovalFailures
                }
                st.copy(
                    computerPairing = cp.copy(
                        answering = if (source == DecisionSource.Panel) outcome else cp.answering,
                        removingBlockingId = if (source == DecisionSource.BlockingList) targetId else cp.removingBlockingId,
                        errorKind = if (source == DecisionSource.Panel || clearStaleBlockingFailure) null else cp.errorKind,
                        errorDetail = if (source == DecisionSource.Panel || clearStaleBlockingFailure) null else cp.errorDetail,
                        activeDecisionByMachine = decisionMapSnapshotLocked(),
                        inlineCardErrorByMachine = cp.inlineCardErrorByMachine - targetId,
                        blockingRemovalFailures = nextBlockingFailures,
                    ),
                )
            }
            val dispatch = DecisionDispatch(
                scope = scope,
                hubGen = hubGen,
                connection = conn,
                expectedRoute = expectedRoute,
                startSocketGen = startSocketGen,
                startSocketAuthorityEpoch = startEpoch,
                opId = opId,
                sessionToken = sessionToken,
                wire = wire,
                machineId = targetId,
                machineName = targetMachine.displayName.takeIf(String::isNotBlank) ?: targetId,
                targetIncarnation = currentIncarnation,
                confirm = confirm,
                outcome = outcome,
                source = source,
            )
            val job = prepareDecisionJobLocked(dispatch)
            op.job = job
            job
        }
        jobToStart?.start()
    }

    private fun prepareDecisionJobLocked(dispatch: DecisionDispatch): Job =
        dispatch.scope.createLazyTrackedJob {
            var shouldRefresh = false
            try {
                // P1-01, P1-04 & P1-R5-02: Enter `ioDispatcher` FIRST, then revalidate live authority,
                // socket generation, route binding, fresh machine roster, MachineTrustFeature, and
                // target machine immediately before the HTTP call with zero suspension points in between,
                // atomically marking `dispatchedOnWire = true` and recording the request-owned reservation!
                val result: Result<Unit>? = try {
                    withContext(ioDispatcher) {
                        val stillValid = synchronized(runtime.hubStorageLock) {
                            val nowSockGen = currentLiveSocketGenerationLocked(dispatch.connection)
                            val op = activeMachineOps[dispatch.machineId]?.takeIf { it.opId == dispatch.opId }
                            val routeOk = isExpectedRouteActiveLocked(dispatch.connection, dispatch.expectedRoute)
                            // P1-03(R18): Require originating panel session to still be current before
                            // dispatching queued Panel or BlockingList Confirm/Reject on the wire!
                            val panelSessionStillCurrent = when (dispatch.source) {
                                DecisionSource.InlineCard -> true
                                DecisionSource.Panel, DecisionSource.BlockingList -> {
                                    val cpNow = state.value.computerPairing
                                    cpNow.panelOpen && cpNow.sessionToken == dispatch.sessionToken
                                }
                            }
                            val ok = op != null &&
                                panelSessionStillCurrent &&
                                routeOk &&
                                !isMachineReservedForMutationLocked(dispatch.machineId, excludeOpId = dispatch.opId) &&
                                isLiveAuthorityValidLocked(
                                    dispatch.hubGen,
                                    dispatch.connection,
                                    requireAddFeature = false,
                                    requireTrustFeature = true,
                                ) &&
                                nowSockGen != null &&
                                nowSockGen == dispatch.startSocketGen &&
                                socketAuthorityEpoch == dispatch.startSocketAuthorityEpoch &&
                                hasFreshMachineRosterAuthorityLocked(
                                    dispatch.connection,
                                    expectedSocketGen = dispatch.startSocketGen,
                                ) &&
                                run {
                                    val ui = state.value
                                    val target = resolveTargetPendingMachineLocked(ui, dispatch.source, dispatch.machineId)
                                    // P1-01(R20), P1-01(R23) & P1-01(R26): Revalidate original enriched continuity
                                    // AND exact incarnation token immediately before wire dispatch (never falling back
                                    // to unfiltered `ui.machineById` when deferral rejected the target!).
                                    val liveIncarnation = pendingIncarnationById[dispatch.machineId]?.token
                                    target != null &&
                                        target.pending &&
                                        (!dispatch.confirm || target.online) &&
                                        !op.continuityAmbiguous &&
                                        !op.disappearedInAuthoritativeRoster &&
                                        (dispatch.targetIncarnation == null || liveIncarnation == dispatch.targetIncarnation) &&
                                        op.targetContinuity?.matches(target) != false
                                }
                            if (ok) {
                                op.dispatchedOnWire = true
                                val dispatchedRow = state.value.machineById[dispatch.machineId]
                                val names = normalizedNamesForMachine(dispatchedRow).apply {
                                    addAll(op.normalizedNames)
                                }
                                dispatchedMachineReservations[dispatch.opId] = DispatchedMachineReservation(
                                    opId = dispatch.opId,
                                    machineId = dispatch.machineId,
                                    kind = op.kind,
                                    normalizedNames = names,
                                )
                            }
                            ok
                        }
                        if (!stillValid) {
                            null
                        } else {
                            if (dispatch.confirm) {
                                dispatch.wire.confirm(dispatch.machineId)
                            } else {
                                dispatch.wire.reject(dispatch.machineId)
                            }
                            Result.success(Unit)
                        }
                    }
                } catch (cancelled: CancellationException) {
                    throw cancelled
                } catch (t: Throwable) {
                    Result.failure(t)
                }
                if (result == null) return@createLazyTrackedJob

                var deferredOversizedLiveDecisionSnapshot: List<Machine>? = null
                synchronized(runtime.hubStorageLock) {
                    if (runtime.lifecycleGen != dispatch.hubGen) return@createLazyTrackedJob
                    val completedOp = activeMachineOps[dispatch.machineId]?.takeIf { it.opId == dispatch.opId }
                        ?: return@createLazyTrackedJob
                    val releaseOwnershipNow = !(result.isSuccess &&
                        state.value.machines.size > SpatialPortPreviewModel.SYNC_INDEX_FALLBACK_SESSION_LIMIT)
                    if (releaseOwnershipNow) {
                        activeMachineOps.remove(dispatch.machineId)
                        dispatchedMachineReservations.remove(dispatch.opId)
                    }
                    val nextDecisionMap = decisionMapSnapshotLocked()
                    val curPanel = state.value.computerPairing
                    val samePanelSession = dispatch.sessionToken != null &&
                        curPanel.panelOpen &&
                        curPanel.sessionToken == dispatch.sessionToken
                    // P2-02: Only clear `removingBlockingId` when this exact opId still owns the UI marker!
                    val ownsBlockingMarker = dispatch.source == DecisionSource.BlockingList &&
                        samePanelSession &&
                        activeBlockingListOpId == dispatch.opId &&
                        curPanel.removingBlockingId == dispatch.machineId
                    // P1-3: Validate originating route, socket generation, and authority epoch BEFORE modifying
                    // join history, rejection tombstones, blocking-list cap state, or publishing errors!
                    val sameSocketAuthority =
                        isExpectedRouteActiveLocked(dispatch.connection, dispatch.expectedRoute) &&
                            currentLiveSocketGenerationLocked(dispatch.connection) == dispatch.startSocketGen &&
                            socketAuthorityEpoch == dispatch.startSocketAuthorityEpoch
                    // P1-03(R19) & P2-01(R21): Handle ambiguous machine-incarnation continuity BEFORE
                    // `result.fold(...)` alongside socket-authority loss so BOTH delayed successes AND
                    // delayed failures (including `409 not_pending`) release ONLY request-owned busy markers,
                    // request authoritative refresh, and NEVER publish or clear feedback on a replacement computer!
                    val liveRowNow = state.value.machineById[dispatch.machineId]
                    val liveIncarnationNow = if (liveRowNow != null && liveRowNow.pending) {
                        pendingIncarnationById[dispatch.machineId]?.token
                    } else {
                        null
                    }
                    val incarnationChangedOnPresentPending = liveRowNow != null &&
                        liveRowNow.pending &&
                        dispatch.targetIncarnation != null &&
                        liveIncarnationNow != dispatch.targetIncarnation
                    val continuityAmbiguous = completedOp.continuityAmbiguous ||
                        incarnationChangedOnPresentPending ||
                        (completedOp.disappearedInAuthoritativeRoster && liveRowNow != null) ||
                        (liveRowNow != null && completedOp.targetContinuity?.matches(liveRowNow) == false)
                    if (!sameSocketAuthority || continuityAmbiguous) {
                        if (!releaseOwnershipNow) {
                            activeMachineOps.remove(dispatch.machineId)
                            dispatchedMachineReservations.remove(dispatch.opId)
                        }
                        val releasedDecisionMap = decisionMapSnapshotLocked()
                        if (ownsBlockingMarker) {
                            activeBlockingListOpId = null
                        }
                        state.update { st ->
                            val cp = st.computerPairing
                            st.copy(
                                computerPairing = cp.copy(
                                    answering = if (dispatch.source == DecisionSource.Panel && samePanelSession) null else cp.answering,
                                    removingBlockingId = if (ownsBlockingMarker) null else cp.removingBlockingId,
                                    activeDecisionByMachine = releasedDecisionMap,
                                ),
                            )
                        }
                        shouldRefresh = true
                    } else {
                        result.fold(
                            onSuccess = {
                                if (ownsBlockingMarker && releaseOwnershipNow) {
                                    activeBlockingListOpId = null
                                }
                                // P2-03(R22): Require intact panel continuity AND matching incarnation before
                                // letting another surface's decision outcome overwrite an open panel!
                                val panelMatchesIncarnation = !curPanel.panelContinuityLost &&
                                    !panelTargetDisappeared &&
                                    curPanel.panelOpen &&
                                    curPanel.machineId == dispatch.machineId &&
                                    (panelBoundIncarnation == null || dispatch.targetIncarnation == panelBoundIncarnation)
                                val affectsPanel = (dispatch.source == DecisionSource.Panel && samePanelSession && !curPanel.panelContinuityLost) ||
                                    panelMatchesIncarnation
                                if (releaseOwnershipNow) {
                                    // P1-02 & P1-3: Affirmative hub `ok=true` under current originating authority
                                    // retires online-join history and records local rejection tombstone cleanly.
                                    everJoinedOnlineMachineIds.remove(dispatch.machineId)
                                    if (!dispatch.confirm) {
                                        recordLocallyRejectedMachineLocked(
                                            dispatch.machineId,
                                            runtime.machinesRosterAuthoritySeq + 1L,
                                        )
                                    }
                                    if (affectsPanel) {
                                        pollOpSeq += 1L
                                        pollJob?.cancel()
                                        pollJob = null
                                        waitingLoopJob?.cancel()
                                        waitingLoopJob = null
                                    }
                                }
                                // P2-06, P2-02, P2-1, P2-03, P2-07(R22), P2-08(R23) & P2-02(R27): Keep bounded <= 64
                                // local roster transforms and cap-baseline evaluation synchronous; defer oversized (> 64)
                                // transforms AND cap-baseline updates exclusively to the final validated commit!
                                if (state.value.machines.size <= SpatialPortPreviewModel.SYNC_INDEX_FALLBACK_SESSION_LIMIT) {
                                    val nextPendingIds = state.value.pendingMachineIds - dispatch.machineId
                                    val clearTooMany = evaluateAndUpdateTooManyBaselineLocked(
                                        currentlyBlocked = curPanel.tooManyPending,
                                        currentPendingIds = nextPendingIds,
                                        allowUnbaselinedClear = true,
                                    )
                                    val applyDecisionPairingState: (SpatialUiState) -> SpatialUiState = { st ->
                                        val cp = st.computerPairing
                                        val clearTooManyErr = clearTooMany &&
                                            cp.errorKind == SpatialComputerPairingErrorKind.TooManyPending
                                        st.copy(
                                            computerPairing = cp.copy(
                                                answering = if (dispatch.source == DecisionSource.Panel && samePanelSession) null else cp.answering,
                                                removingBlockingId = if (ownsBlockingMarker) null else cp.removingBlockingId,
                                                tooManyPending = if (clearTooMany) false else cp.tooManyPending,
                                                outcome = if (affectsPanel) dispatch.outcome else cp.outcome,
                                                errorKind = if ((dispatch.source == DecisionSource.Panel && samePanelSession) ||
                                                    (ownsBlockingMarker && clearTooMany) ||
                                                    clearTooManyErr
                                                ) {
                                                    null
                                                } else {
                                                    cp.errorKind
                                                },
                                                errorDetail = if ((dispatch.source == DecisionSource.Panel && samePanelSession) ||
                                                    (ownsBlockingMarker && clearTooMany) ||
                                                    clearTooManyErr
                                                ) {
                                                    null
                                                } else {
                                                    cp.errorDetail
                                                },
                                                activeDecisionByMachine = nextDecisionMap,
                                                inlineCardErrorByMachine = cp.inlineCardErrorByMachine - dispatch.machineId,
                                                blockingRemovalFailures = cp.blockingRemovalFailures.filterNot {
                                                    it.machineId == dispatch.machineId
                                                },
                                            ),
                                        )
                                    }
                                    val nextMachines = if (dispatch.confirm) {
                                        state.value.machines.map { m ->
                                            if (m.id == dispatch.machineId) m.copy(trust = null) else m
                                        }
                                    } else {
                                        state.value.machines.filterNot { it.id == dispatch.machineId }
                                    }
                                    applyLocalMachinesMutationLocked(
                                        nextMachines = nextMachines,
                                        applyPairing = applyDecisionPairingState,
                                    )
                                } else {
                                    // P2-02(R24) & P1-03(R25): Retain activeMachineOps + dispatchedMachineReservations
                                    // until the off-lock roster transformation finishes, then REVALIDATE socket authority,
                                    // continuity, and panel ownership fresh under lock (never applying a stale closure!).
                                    deferredOversizedLiveDecisionSnapshot = state.value.machines
                                }
                                shouldRefresh = true
                            },
                            onFailure = { err ->
                                if (!releaseOwnershipNow) {
                                    activeMachineOps.remove(dispatch.machineId)
                                    dispatchedMachineReservations.remove(dispatch.opId)
                                }
                                val failureDecisionMap = decisionMapSnapshotLocked()
                                val (kind, detail) = SpatialComputerPairingModel.classifyError(err)
                                val codedCode = hubCodedFailure(err)?.code?.trim()?.lowercase(Locale.ROOT)
                                // P1-05(R18): Per `docs/protocol/protocol.md:2884`, Reject `409 not_pending` signals
                                // that another client already confirmed/resolved this computer; suppress stale action
                                // errors and trigger authoritative reconciliation regardless of roster delivery order!
                                val isRejectNotPending = !dispatch.confirm && codedCode == "not_pending"
                                // P1-04, P1-01 & P1-05(R18): Malformed/protocol responses, typed `not_pending` on
                                // Reject, or failures arriving while the target is absent trigger immediate refresh!
                                if (isRejectNotPending ||
                                    (err is HubFailure && err.kind == HubError.Protocol) ||
                                    state.value.machineById[dispatch.machineId] == null
                                ) {
                                    shouldRefresh = true
                                }
                                if (ownsBlockingMarker) {
                                    activeBlockingListOpId = null
                                }
                                state.update { st ->
                                    val cp = st.computerPairing
                                    val liveTarget = st.machineById[dispatch.machineId]
                                    val targetPresentNow = liveTarget != null
                                    // P2-01(R17) & P1-05(R18): If the computer is already confirmed locally OR Reject
                                    // returned typed `not_pending`, clear busy markers and keep errors pruned instead
                                    // of recreating stale pending errors!
                                    if (isRejectNotPending || (liveTarget != null && !liveTarget.pending)) {
                                        return@update st.copy(
                                            computerPairing = cp.copy(
                                                answering = if (dispatch.source == DecisionSource.Panel && samePanelSession) null else cp.answering,
                                                removingBlockingId = if (ownsBlockingMarker) null else cp.removingBlockingId,
                                                activeDecisionByMachine = failureDecisionMap,
                                                inlineCardErrorByMachine = cp.inlineCardErrorByMachine - dispatch.machineId,
                                                blockingRemovalFailures = cp.blockingRemovalFailures.filterNot {
                                                    it.machineId == dispatch.machineId
                                                },
                                            ),
                                        )
                                    }
                                    val detachedNotice = SpatialBlockingRemovalFailure(
                                        opId = dispatch.opId,
                                        machineId = dispatch.machineId,
                                        machineName = dispatch.machineName,
                                        kind = kind,
                                        detail = detail,
                                    )
                                    fun appendDetachedFailure(existing: List<SpatialBlockingRemovalFailure>): List<SpatialBlockingRemovalFailure> =
                                        (existing.filterNot { it.machineId == dispatch.machineId } + detachedNotice)
                                            .takeLast(MAX_BLOCKING_REMOVAL_FAILURES)
                                    fun putBoundedInlineError(existing: Map<String, SpatialInlinePairingError>): Map<String, SpatialInlinePairingError> {
                                        val next = LinkedHashMap<String, SpatialInlinePairingError>(existing.size + 1)
                                        for ((k, v) in existing) {
                                            if (k != dispatch.machineId) next[k] = v
                                        }
                                        next[dispatch.machineId] = SpatialInlinePairingError(kind, detail)
                                        val iter = next.entries.iterator()
                                        while (next.size > MAX_INLINE_PAIRING_ERRORS && iter.hasNext()) {
                                            val _ = iter.next()
                                            iter.remove()
                                        }
                                        return next
                                    }
                                    st.copy(
                                        computerPairing = when {
                                            dispatch.source == DecisionSource.Panel && samePanelSession -> cp.copy(
                                                answering = null,
                                                errorKind = kind,
                                                errorDetail = detail,
                                                activeDecisionByMachine = failureDecisionMap,
                                                blockingRemovalFailures = cp.blockingRemovalFailures.filterNot {
                                                    it.machineId == dispatch.machineId
                                                },
                                            )
                                            // P2-02 & P1-03(R14/R15): Preserve the active cap baseline and blocking list when a
                                            // blocking-list removal fails! If THIS op still owns `removingBlockingId`, render
                                            // via panel `errorKind`; if superseded by a newer blocking op, panel closed/replaced,
                                            // OR an inline failure arrives for an omitted computer, retain a request-owned visible
                                            // notice in `blockingRemovalFailures` (rendered on the pairing card) AND preserve
                                            // `inlineCardErrorByMachine` without disturbing any replacement panel!
                                            ownsBlockingMarker -> cp.copy(
                                                removingBlockingId = null,
                                                errorKind = kind,
                                                errorDetail = detail,
                                                activeDecisionByMachine = failureDecisionMap,
                                                blockingRemovalFailures = cp.blockingRemovalFailures.filterNot {
                                                    it.machineId == dispatch.machineId
                                                },
                                            )
                                            dispatch.source == DecisionSource.BlockingList -> cp.copy(
                                                activeDecisionByMachine = failureDecisionMap,
                                                inlineCardErrorByMachine = putBoundedInlineError(cp.inlineCardErrorByMachine),
                                                blockingRemovalFailures = appendDetachedFailure(cp.blockingRemovalFailures),
                                            )
                                            dispatch.source == DecisionSource.Panel -> cp.copy(
                                                activeDecisionByMachine = failureDecisionMap,
                                                inlineCardErrorByMachine = putBoundedInlineError(cp.inlineCardErrorByMachine),
                                                blockingRemovalFailures = appendDetachedFailure(cp.blockingRemovalFailures),
                                            )
                                            dispatch.source == DecisionSource.InlineCard -> cp.copy(
                                                activeDecisionByMachine = failureDecisionMap,
                                                inlineCardErrorByMachine = putBoundedInlineError(cp.inlineCardErrorByMachine),
                                                blockingRemovalFailures = if (!targetPresentNow) {
                                                    appendDetachedFailure(cp.blockingRemovalFailures)
                                                } else {
                                                    cp.blockingRemovalFailures
                                                },
                                            )
                                            else -> cp.copy(
                                                activeDecisionByMachine = failureDecisionMap,
                                                blockingRemovalFailures = appendDetachedFailure(cp.blockingRemovalFailures),
                                            )
                                        },
                                    )
                                }
                            },
                        )
                    }
                }
                // P2-08(R23), P2-02(R24) & P1-03(R25): Transform & index oversized (> 64) live decision rosters
                // OFF-LOCK, then REVALIDATE op ownership, socket authority, target continuity, and panel identity
                // FRESH inside the final locked section before committing or releasing op-owned markers!
                val snapForOversizedDecision = deferredOversizedLiveDecisionSnapshot
                if (snapForOversizedDecision != null) {
                    val (transformed, builtHolder) = withContext(ioDispatcher) {
                        val next = if (dispatch.confirm) {
                            snapForOversizedDecision.map { m ->
                                if (m.id == dispatch.machineId) m.copy(trust = null) else m
                            }
                        } else {
                            snapForOversizedDecision.filterNot { it.id == dispatch.machineId }
                        }
                        next to SpatialMachineIndexHolder.of(next)
                    }
                    synchronized(runtime.hubStorageLock) {
                        if (runtime.lifecycleGen == dispatch.hubGen) {
                            val activeOp = activeMachineOps[dispatch.machineId]?.takeIf { it.opId == dispatch.opId }
                                ?: return@createLazyTrackedJob
                            if (activeMachineOps[dispatch.machineId]?.opId == dispatch.opId) {
                                activeMachineOps.remove(dispatch.machineId)
                            }
                            dispatchedMachineReservations.remove(dispatch.opId)
                            val releasedDecisionMap = decisionMapSnapshotLocked()
                            val curPanel = state.value.computerPairing
                            val samePanelSessionNow = dispatch.sessionToken != null &&
                                curPanel.panelOpen &&
                                curPanel.sessionToken == dispatch.sessionToken
                            val ownsBlockingNow = dispatch.source == DecisionSource.BlockingList &&
                                samePanelSessionNow &&
                                activeBlockingListOpId == dispatch.opId &&
                                curPanel.removingBlockingId == dispatch.machineId
                            if (ownsBlockingNow) {
                                activeBlockingListOpId = null
                            }
                            val sameSocketNow = isExpectedRouteActiveLocked(dispatch.connection, dispatch.expectedRoute) &&
                                currentLiveSocketGenerationLocked(dispatch.connection) == dispatch.startSocketGen &&
                                socketAuthorityEpoch == dispatch.startSocketAuthorityEpoch
                            val liveRowNow = state.value.machineById[dispatch.machineId]
                            val liveIncNow = if (liveRowNow != null && liveRowNow.pending) {
                                pendingIncarnationById[dispatch.machineId]?.token
                            } else {
                                null
                            }
                            val continuityAmbiguousNow = activeOp.continuityAmbiguous ||
                                (liveRowNow != null && liveRowNow.pending && dispatch.targetIncarnation != null && liveIncNow != dispatch.targetIncarnation) ||
                                (activeOp.disappearedInAuthoritativeRoster && liveRowNow != null) ||
                                (liveRowNow != null && activeOp.targetContinuity?.matches(liveRowNow) == false)
                            if (!sameSocketNow || continuityAmbiguousNow || state.value.machines !== snapForOversizedDecision) {
                                state.update { st ->
                                    val cp = st.computerPairing
                                    st.copy(
                                        computerPairing = cp.copy(
                                            answering = if (dispatch.source == DecisionSource.Panel && samePanelSessionNow) null else cp.answering,
                                            removingBlockingId = if (ownsBlockingNow) null else cp.removingBlockingId,
                                            activeDecisionByMachine = releasedDecisionMap,
                                        ),
                                    )
                                }
                                shouldRefresh = true
                            } else {
                                val panelMatchesIncNow = !curPanel.panelContinuityLost &&
                                    !panelTargetDisappeared &&
                                    curPanel.panelOpen &&
                                    curPanel.machineId == dispatch.machineId &&
                                    (panelBoundIncarnation == null || dispatch.targetIncarnation == panelBoundIncarnation)
                                val affectsPanelNow = (dispatch.source == DecisionSource.Panel && samePanelSessionNow && !curPanel.panelContinuityLost) ||
                                    panelMatchesIncNow
                                everJoinedOnlineMachineIds.remove(dispatch.machineId)
                                if (!dispatch.confirm) {
                                    recordLocallyRejectedMachineLocked(
                                        dispatch.machineId,
                                        runtime.machinesRosterAuthoritySeq + 1L,
                                    )
                                }
                                if (affectsPanelNow) {
                                    pollOpSeq += 1L
                                    pollJob?.cancel()
                                    pollJob = null
                                    waitingLoopJob?.cancel()
                                    waitingLoopJob = null
                                }
                                val nextPendingIds = builtHolder.index!!.pendingMachineIds
                                val clearTooManyNow = evaluateAndUpdateTooManyBaselineLocked(
                                    currentlyBlocked = curPanel.tooManyPending,
                                    currentPendingIds = nextPendingIds,
                                    allowUnbaselinedClear = true,
                                )
                                applyLocalMachinesMutationLocked(
                                    nextMachines = transformed,
                                    prebuiltIndex = builtHolder,
                                ) { st ->
                                    val cp = st.computerPairing
                                    val clearTooManyErr = clearTooManyNow &&
                                        cp.errorKind == SpatialComputerPairingErrorKind.TooManyPending
                                    val clearErr = (dispatch.source == DecisionSource.Panel && samePanelSessionNow) ||
                                        (ownsBlockingNow && clearTooManyNow) ||
                                        clearTooManyErr
                                    st.copy(
                                        computerPairing = cp.copy(
                                            answering = if (dispatch.source == DecisionSource.Panel && samePanelSessionNow) null else cp.answering,
                                            removingBlockingId = if (ownsBlockingNow) null else cp.removingBlockingId,
                                            tooManyPending = if (clearTooManyNow) false else cp.tooManyPending,
                                            outcome = if (affectsPanelNow) dispatch.outcome else cp.outcome,
                                            errorKind = if (clearErr) null else cp.errorKind,
                                            errorDetail = if (clearErr) null else cp.errorDetail,
                                            activeDecisionByMachine = releasedDecisionMap,
                                            inlineCardErrorByMachine = cp.inlineCardErrorByMachine - dispatch.machineId,
                                            blockingRemovalFailures = cp.blockingRemovalFailures.filterNot {
                                                it.machineId == dispatch.machineId
                                            },
                                        ),
                                    )
                                }
                            }
                        }
                    }
                }
            } finally {
                withContext(NonCancellable) {
                    synchronized(runtime.hubStorageLock) {
                        val removedDispatched = dispatchedMachineReservations.remove(dispatch.opId) != null
                        val removedActive = runtime.lifecycleGen == dispatch.hubGen &&
                            activeMachineOps[dispatch.machineId]?.opId == dispatch.opId
                        if (removedActive) {
                            activeMachineOps.remove(dispatch.machineId)
                        }
                        // P2-04 & P2-02: Republish decisionMapSnapshotLocked even when `activeMachineOps` was
                        // already cleared during a temporary omission, and only clear `removingBlockingId` if
                        // this opId still owns the blocking marker!
                        if (runtime.lifecycleGen == dispatch.hubGen && (removedActive || removedDispatched)) {
                            val nextDecisionMap = decisionMapSnapshotLocked()
                            val curPanel = state.value.computerPairing
                            val samePanelSession = dispatch.sessionToken != null &&
                                curPanel.panelOpen &&
                                curPanel.sessionToken == dispatch.sessionToken
                            val ownsBlocking = dispatch.source == DecisionSource.BlockingList &&
                                samePanelSession &&
                                activeBlockingListOpId == dispatch.opId &&
                                curPanel.removingBlockingId == dispatch.machineId
                            if (ownsBlocking) {
                                activeBlockingListOpId = null
                            }
                            state.update { st ->
                                val cp = st.computerPairing
                                st.copy(
                                    computerPairing = cp.copy(
                                        answering = if (removedActive && dispatch.source == DecisionSource.Panel && samePanelSession) null else cp.answering,
                                        removingBlockingId = if (ownsBlocking) null else cp.removingBlockingId,
                                        activeDecisionByMachine = nextDecisionMap,
                                    ),
                                )
                            }
                        }
                    }
                }
            }
            if (shouldRefresh) {
                onRequestLiveRefresh(dispatch.hubGen)
            }
        }

    /** Advances local countdown clock once (safe for deterministic unit tests and periodic timer). */
    fun tickOnce(expectedHubGen: Long? = null) {
        synchronized(runtime.hubStorageLock) {
            if (expectedHubGen != null && expectedHubGen != runtime.lifecycleGen) return
            tickOnceLocked()
        }
    }

    private fun tickOnceLocked() {
        val ui = state.value
        val cur = ui.computerPairing
        if (!cur.panelOpen) return
        val next = if (cur.mode == SpatialComputerPairingMode.ConfirmOnly && cur.confirmingMachineId == null) {
            val found = ui.firstPendingConfirmMachine ?: return
            cur.copy(
                confirmingMachineId = found.id,
                os = ComputerOs.of(found.os ?: found.system?.os) ?: cur.os,
            )
        } else {
            cur
        }
        val machine = SpatialComputerPairingModel.resolveMachineIndexed(next, ui.machineById)
        if (machine != null && machine.pending && machine.online) {
            recordObservedJoinedOnlineLocked(listOf(machine))
        }
        state.update { st ->
            st.copy(
                computerPairing = next.copy(
                    nowMs = clock(),
                    seenInList = next.seenInList || machine != null,
                    // P1-R5-03 & P1-03: Record observed online joins for confirm-only sessions too.
                    joinedOnline = next.joinedOnline ||
                        (machine?.online == true) ||
                        (next.machineId != null && next.machineId in everJoinedOnlineMachineIds),
                ),
            )
        }
    }

    /**
     * Polls `GET /api/v1/machines` once while waiting for a pairing code or confirmation,
     * fenced strictly by visibility (`P2-02`), active polling stage, `machinesRosterAuthoritySeq`,
     * and `codeRequestSeq` (`P2-02`) so a slow poll can NEVER overwrite a newer authoritative roster
     * or start after visibility loss.
     */
    fun pollMachinesOnce(expectedHubGen: Long? = null) {
        val jobToStart = synchronized(runtime.hubStorageLock) {
            val hubGen = runtime.lifecycleGen
            if (expectedHubGen != null && expectedHubGen != hubGen) return
            preparePollLocked(hubGen)
        }
        jobToStart?.start()
    }

    private fun launchPollLocked(hubGen: Long) {
        preparePollLocked(hubGen)?.start()
    }

    private fun preparePollLocked(hubGen: Long): Job? {
        if (!isPollingVisibleLocked()) return null
        val ui = state.value
        val cur = ui.computerPairing
        val trackedId = cur.machineId ?: return null
        if (!cur.panelOpen || cur.outcome != null) return null
        val stg = SpatialComputerPairingModel.stageForResolvedMachine(
            cur,
            SpatialComputerPairingModel.resolveMachineIndexed(cur, ui.machineById),
        )
        if (!isStagePollingActive(stg)) return null
        if (ui.workspaceMode == WorkspaceMode.Demo && wireOverride == null) return null
        val conn = runtime.activeLiveConnection
        val startSocketGen = currentLiveSocketGenerationLocked(conn) ?: return null
        val expectedRoute = captureExpectedRouteLocked(conn)
        if (!isLiveAuthorityValidLocked(hubGen, conn, requireAddFeature = false)) return null
        val wire = resolveWireLocked(conn, expectedRoute = expectedRoute) ?: return null
        val scope = runtime.hubCoroutineScope ?: return null
        if (pollJob?.isActive == true) return null
        val dispatch = PollDispatch(
            scope = scope,
            hubGen = hubGen,
            connection = conn,
            expectedRoute = expectedRoute,
            startSocketGen = startSocketGen,
            sessionToken = cur.sessionToken,
            trackedId = trackedId,
            startRosterSeq = runtime.machinesRosterAuthoritySeq,
            startCodeReqSeq = codeRequestSeq,
            pollOpId = ++pollOpSeq,
            wire = wire,
        )
        val job = dispatch.scope.createLazyTrackedJob {
            val stillValid = synchronized(runtime.hubStorageLock) {
                val uiNow = state.value
                isPollingVisibleLocked() &&
                    isExpectedRouteActiveLocked(dispatch.connection, dispatch.expectedRoute) &&
                    isLiveAuthorityValidLocked(dispatch.hubGen, dispatch.connection, requireAddFeature = false) &&
                    currentLiveSocketGenerationLocked(dispatch.connection) == dispatch.startSocketGen &&
                    pollOpSeq == dispatch.pollOpId &&
                    runtime.machinesRosterAuthoritySeq == dispatch.startRosterSeq &&
                    codeRequestSeq == dispatch.startCodeReqSeq &&
                    uiNow.computerPairing.let { cp ->
                        cp.panelOpen &&
                            cp.outcome == null &&
                            cp.sessionToken == dispatch.sessionToken &&
                            cp.machineId == dispatch.trackedId &&
                            isStagePollingActive(
                                SpatialComputerPairingModel.stageForResolvedMachine(
                                    cp,
                                    SpatialComputerPairingModel.resolveMachineIndexed(cp, uiNow.machineById),
                                ),
                            )
                    }
            }
            if (!stillValid) return@createLazyTrackedJob
            val fetchedResult = try {
                // P2-08(R22): Prebuild immutable MachineIndex OFF-LOCK on `ioDispatcher` before entering `hubStorageLock`!
                withContext(ioDispatcher) {
                    val fetched = dispatch.wire.machines()
                    fetched to SpatialMachineIndexHolder.of(fetched)
                }
            } catch (cancelled: CancellationException) {
                throw cancelled
            } catch (_: Throwable) {
                null
            } ?: return@createLazyTrackedJob
            val (fetched, fetchedIndex) = fetchedResult
            synchronized(runtime.hubStorageLock) {
                // P1-R4-03 & P2-01: Revalidate live authority, originating route, AND socket generation before committing!
                if (runtime.lifecycleGen != dispatch.hubGen) return@createLazyTrackedJob
                if (!isExpectedRouteActiveLocked(dispatch.connection, dispatch.expectedRoute)) return@createLazyTrackedJob
                if (!isLiveAuthorityValidLocked(dispatch.hubGen, dispatch.connection, requireAddFeature = false)) return@createLazyTrackedJob
                if (currentLiveSocketGenerationLocked(dispatch.connection) != dispatch.startSocketGen) return@createLazyTrackedJob
                if (!isPollingVisibleLocked()) return@createLazyTrackedJob
                if (pollOpSeq != dispatch.pollOpId) return@createLazyTrackedJob
                if (runtime.machinesRosterAuthoritySeq != dispatch.startRosterSeq) return@createLazyTrackedJob
                if (codeRequestSeq != dispatch.startCodeReqSeq) return@createLazyTrackedJob
                val uiNow = state.value
                val current = uiNow.computerPairing
                if (!current.panelOpen || current.outcome != null) return@createLazyTrackedJob
                if (current.sessionToken != dispatch.sessionToken || current.machineId != dispatch.trackedId) return@createLazyTrackedJob
                if (!isStagePollingActive(
                        SpatialComputerPairingModel.stageForResolvedMachine(
                            current,
                            SpatialComputerPairingModel.resolveMachineIndexed(current, uiNow.machineById),
                        ),
                    )
                ) {
                    return@createLazyTrackedJob
                }
                // P1-R4-04 & P2-08(R22): Route accepted poll with its off-lock prebuilt index through the
                // shared authoritative machine-commit pipeline so every coordinator reconciles in O(1) index reuse!
                val commitHookWithIndex = onAuthoritativePollMachinesWithIndexLocked
                val commitHook = onAuthoritativePollMachinesLocked
                if (commitHookWithIndex != null) {
                    commitHookWithIndex(dispatch.hubGen, fetched, dispatch.startSocketGen, dispatch.startRosterSeq, fetchedIndex)
                } else if (commitHook != null) {
                    commitHook(dispatch.hubGen, fetched, dispatch.startSocketGen, dispatch.startRosterSeq)
                } else {
                    val pairingApply = prepareMachinesReconcileLocked(
                        machines = fetched,
                        sourceSocketGen = dispatch.startSocketGen,
                        prebuiltIndex = fetchedIndex,
                    )
                    applyLocalMachinesMutationLocked(
                        nextMachines = fetched,
                        prebuiltIndex = fetchedIndex,
                    ) { st -> pairingApply(st) }
                }
            }
        }
        pollJob = job
        return job
    }

    private fun isStagePollingActive(
        stage: SpatialComputerPairingStage,
        workspaceMode: WorkspaceMode = state.value.workspaceMode,
    ): Boolean =
        stage == SpatialComputerPairingStage.Waiting ||
            stage == SpatialComputerPairingStage.Expired ||
            stage == SpatialComputerPairingStage.Joined ||
            stage == SpatialComputerPairingStage.Offline ||
            (stage == SpatialComputerPairingStage.Unavailable && workspaceMode is WorkspaceMode.Live)

    private fun ensureWaitingLoopLocked(hubGen: Long, sessionToken: Long) {
        waitingLoopJob?.cancel()
        waitingLoopJob = null
        if (!autoLoopEnabled || !isPollingVisibleLocked()) return
        val scope = runtime.hubCoroutineScope ?: return
        waitingLoopJob = scope.launch {
            var tickCount = 0
            while (isActive) {
                delay(tickIntervalMs)
                val pollToStart = synchronized(runtime.hubStorageLock) {
                    if (runtime.lifecycleGen != hubGen || !isPollingVisibleLocked()) return@launch
                    val ui = state.value
                    val cur = ui.computerPairing
                    if (!cur.panelOpen || cur.sessionToken != sessionToken || cur.outcome != null) return@launch
                    val machine = SpatialComputerPairingModel.resolveMachineIndexed(cur, ui.machineById)
                    if (machine != null && machine.pending && machine.online) {
                        recordObservedJoinedOnlineLocked(listOf(machine))
                    }
                    val updated = cur.copy(
                        nowMs = clock(),
                        seenInList = cur.seenInList || machine != null,
                        // P1-R5-03 & P1-03: Record observed online joins for confirm-only sessions too.
                        joinedOnline = cur.joinedOnline ||
                            (machine?.online == true) ||
                            (cur.machineId != null && cur.machineId in everJoinedOnlineMachineIds),
                    )
                    state.update { st -> st.copy(computerPairing = updated) }
                    val stg = SpatialComputerPairingModel.stageForResolvedMachine(updated, machine)
                    if (!isStagePollingActive(stg)) return@launch
                    if ((++tickCount % SpatialComputerPairingModel.POLL_INTERVAL_TICKS) == 0) {
                        preparePollLocked(hubGen)
                    } else {
                        null
                    }
                }
                pollToStart?.start()
            }
        }
    }

    /**
     * Atomically applies a local machine mutation (confirm, reject, or fallback poll) with full
     * Remote Screen, selected-machine filter, management, metrics, and port-preview reconciliation
     * in ONE single `state.update` (`P2-R5-04`). Caller MUST hold [runtime.hubStorageLock].
     */
    private fun applyLocalMachinesMutationLocked(
        nextMachines: List<Machine>,
        prebuiltIndex: SpatialMachineIndexHolder? = null,
        applyPairing: (SpatialUiState) -> SpatialUiState,
    ) {
        runtime.machinesRosterAuthoritySeq += 1L
        val holder = prebuiltIndex?.takeIf { it.matchOrNull(nextMachines) != null }
            ?: SpatialMachineIndexHolder.of(nextMachines)
        val activeIds = holder.index!!.byId.keys
        val localIncarnationMap = syncPendingIncarnationsLocked(holder.index.pendingMachines)
        val extraReconcile = onPrepareLocalMachinesReconcileWithIndexLocked?.invoke(state.value, nextMachines, holder)
            ?: onPrepareLocalMachinesReconcileLocked?.invoke(state.value, nextMachines)
        state.update { st ->
            val remoteReconciled = runtime.reconcileMachinesForRemoteScreenLocked(st, nextMachines, holder)
            val clearFilter = remoteReconciled.selectedMachineFilterId != null &&
                remoteReconciled.selectedMachineFilterId !in activeIds
            val withFilter = if (clearFilter) {
                remoteReconciled.copy(selectedMachineFilterId = null)
            } else {
                remoteReconciled
            }
            val withExtra = if (extraReconcile != null) extraReconcile(withFilter) else withFilter
            val applied = applyPairing(withExtra)
            if (applied.computerPairing.pendingIncarnationById == localIncarnationMap) {
                applied
            } else {
                applied.copy(
                    computerPairing = applied.computerPairing.copy(
                        pendingIncarnationById = localIncarnationMap,
                    ),
                )
            }
        }
        if (extraReconcile == null) {
            onLocalMachinesMutatedLocked(nextMachines)
        }
    }

    private fun resolveWireLocked(
        connection: OkHttpHubConnection?,
        expectedRoute: HubRoute? = connection?.route?.value,
    ): SpatialComputerPairingWire? {
        wireOverride?.let { return it }
        val conn = connection ?: runtime.activeLiveConnection ?: return null
        val hubGen = runtime.lifecycleGen
        return LiveSpatialComputerPairingWire(
            connection = conn,
            expectedRoute = expectedRoute,
            expectedSocketGen = currentLiveSocketGenerationLocked(conn),
            verifiedSingleOwner = runtime.verifiedSingleOwnerConnection === conn,
            onTerminalIncompatible = { route, sockGen, compat ->
                onTerminalIncompatible(hubGen, conn, route, sockGen, compat)
            },
        )
    }

    internal suspend fun awaitActiveJobsForTest() {
        while (true) {
            val jobs = synchronized(trackedJobsLock) { trackedJobsForTest.toList() }
            if (jobs.isEmpty()) break
            jobs.forEach { it.join() }
        }
    }

    private sealed interface RosterFetchOutcome {
        /** Summary-only diagnostic carrier redacting manager names and host metadata (`P2-11(R23)`). */
        class Loaded(
            val roster: ManagerRoster,
            val holder: SpatialManagerRosterHolder,
        ) : RosterFetchOutcome {
            override fun toString(): String = "RosterFetchOutcome.Loaded(managerCount=${roster.managers.size})"
        }
        data object LegacyUnsupported : RosterFetchOutcome
        /** Summary-only diagnostic carrier redacting raw exception messages (`P2-11(R23)`). */
        class Failed(val error: Throwable) : RosterFetchOutcome {
            override fun toString(): String = "RosterFetchOutcome.Failed(errorType=${error::class.simpleName})"
        }
    }

    private class CodeRequestDispatch(
        val scope: CoroutineScope,
        val hubGen: Long,
        val connection: OkHttpHubConnection?,
        val expectedRoute: HubRoute?,
        val startSocketGen: Long,
        val startSocketAuthorityEpoch: Long,
        val startRosterSeq: Long,
        val addName: String?,
        val sameNamePendingIds: MutableSet<String>,
        val pendingIdsAtStart: Set<String>,
        val observedMachineIdsAtStart: Set<String>,
        val observedRostersAfterStart: MutableList<Map<String, Machine>>,
        val observationOverflow: AddObservationOverflowFlag = AddObservationOverflowFlag(),
        val initialPendingRowsById: Map<String, Machine> = emptyMap(),
        val initialIncarnationSnapshotsById: Map<String, TargetContinuitySnapshot> = emptyMap(),
        val sessionToken: Long,
        val reqSeq: Long,
        val relinkMachineId: String?,
        val relinkOpId: Long?,
        val askedManager: String?,
        val askedRoster: ManagerRoster?,
        val askedRosterHolder: SpatialManagerRosterHolder = SpatialManagerRosterHolder.Empty,
        val call: suspend () -> ComputerCode,
    ) {
        /** Summary-only diagnostic string redacting computer name, route, and roster (`P2-10(R22)`). */
        override fun toString(): String =
            "CodeRequestDispatch(hubGen=$hubGen, reqSeq=$reqSeq, sessionToken=$sessionToken, isRelink=${relinkMachineId != null}, hasName=${addName != null})"
    }

    private class DecisionDispatch(
        val scope: CoroutineScope,
        val hubGen: Long,
        val connection: OkHttpHubConnection?,
        val expectedRoute: HubRoute?,
        val startSocketGen: Long,
        val startSocketAuthorityEpoch: Long,
        val opId: Long,
        val sessionToken: Long?,
        val wire: SpatialComputerPairingWire,
        val machineId: String,
        val machineName: String,
        val targetIncarnation: Long?,
        val confirm: Boolean,
        val outcome: SpatialComputerPairOutcome,
        val source: DecisionSource,
    ) {
        /** Summary-only diagnostic string redacting computer name and route (`P2-10(R22)`). */
        override fun toString(): String =
            "DecisionDispatch(hubGen=$hubGen, opId=$opId, confirm=$confirm, source=$source, machineId=<redacted>, machineName=<redacted>)"
    }

    private class PollDispatch(
        val scope: CoroutineScope,
        val hubGen: Long,
        val connection: OkHttpHubConnection?,
        val expectedRoute: HubRoute?,
        val startSocketGen: Long,
        val sessionToken: Long,
        val trackedId: String,
        val startRosterSeq: Long,
        val startCodeReqSeq: Long,
        val pollOpId: Long,
        val wire: SpatialComputerPairingWire,
    ) {
        /** Summary-only diagnostic string redacting route details (`P2-10(R22)`). */
        override fun toString(): String =
            "PollDispatch(hubGen=$hubGen, pollOpId=$pollOpId, sessionToken=$sessionToken, trackedId=<redacted>)"
    }

    private companion object {
        const val MAX_RECENT_REJECTED_MACHINES = 64
        const val MAX_JOINED_ONLINE_HISTORY = 64
        const val MAX_BLOCKING_REMOVAL_FAILURES = 5
        const val MAX_INLINE_PAIRING_ERRORS = 16
        const val MAX_OBSERVED_ROSTERS_PER_ADD = 64
    }
}
