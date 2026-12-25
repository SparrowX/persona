package persona.spacepro

import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.NonCancellable
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.launch
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.test.StandardTestDispatcher
import kotlinx.coroutines.withContext
import kotlinx.coroutines.withTimeout
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.Protocol
import okhttp3.Request
import okhttp3.Response
import okhttp3.ResponseBody
import okhttp3.ResponseBody.Companion.toResponseBody
import okio.Buffer
import okio.BufferedSource
import okio.Source
import okio.Timeout
import okio.buffer
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertSame
import org.junit.Assert.assertTrue
import org.junit.Assert.fail
import org.junit.Before
import org.junit.Test
import persona.core.contracts.Endpoint
import persona.core.contracts.Health
import persona.core.contracts.ListeningPort
import persona.core.contracts.Machine
import persona.core.contracts.MachinesEvent
import persona.core.contracts.Session
import persona.core.contracts.api.AgentDirectories
import persona.core.contracts.api.AgentStartRequest
import persona.core.contracts.api.AgentStartResult
import persona.core.contracts.api.AssistantLaunchers
import persona.core.contracts.api.ComputerCode
import persona.core.contracts.api.ComputerOs
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.HubManager
import persona.core.contracts.api.MachineTrustFeature
import persona.core.contracts.api.MachinesAddFeature
import persona.core.contracts.api.ManagerRoster
import persona.core.contracts.api.ManagersUnsupported
import persona.core.contracts.api.PortGone
import persona.core.contracts.api.PortProbe
import persona.core.hub.HubConnectionConfig
import persona.core.hub.HubError
import persona.core.hub.HubFailure
import persona.core.hub.HubNetwork
import persona.core.hub.HubRoute
import persona.core.hub.OkHttpHubConnection
import persona.spacepro.state.HubWebDestination
import persona.spacepro.state.LiveSpatialComputerPairingWire
import persona.spacepro.state.RemoteScreenCredentials
import persona.spacepro.state.RemoteScreenTarget
import persona.spacepro.state.RemoteScreenTargets
import persona.spacepro.state.SpatialAppController
import persona.spacepro.state.SpatialComputerNameValidation
import persona.spacepro.state.SpatialComputerPairOutcome
import persona.spacepro.state.SpatialComputerPairingCode
import persona.spacepro.state.SpatialComputerPairingCoordinator
import persona.spacepro.state.SpatialComputerPairingErrorKind
import persona.spacepro.state.SpatialComputerPairingModel
import persona.spacepro.state.SpatialComputerPairingStage
import persona.spacepro.state.SpatialComputerPairingState
import persona.spacepro.state.SpatialComputerPairingWire
import persona.spacepro.state.SpatialDemoPreviewStrings
import persona.spacepro.state.SpatialHubRuntime
import persona.spacepro.state.SpatialMachineManagementCoordinator
import persona.spacepro.state.SpatialMachineManagementModel
import persona.spacepro.state.SpatialMachineManagementWire
import persona.spacepro.state.SpatialMessageSendCoordinator
import persona.spacepro.state.SpatialPortPresenceEntry
import persona.spacepro.state.SpatialPortPreviewCoordinator
import persona.spacepro.state.SpatialPortPreviewErrorKind
import persona.spacepro.state.SpatialPortPreviewModel
import persona.spacepro.state.SpatialPortPreviewWire
import persona.spacepro.state.SpatialPortUiStatus
import persona.spacepro.state.SpatialRosterLoadState
import persona.spacepro.state.SpatialUiState
import persona.spacepro.state.WorkspaceMode
import java.io.Closeable
import java.util.concurrent.atomic.AtomicInteger
import java.util.concurrent.atomic.AtomicLong

class SpaceProWave46PairingAndPortsTest {

    @Before
    fun setUpDefaultMultiProfileBackend() {
        persona.spacepro.ui.SpatialPortPreviewWebViewIsolation.backendForTest =
            object : persona.spacepro.ui.SpatialPortPreviewWebViewIsolation.Backend {
                override fun isMultiProfileSupported(): Boolean = true
                override fun setProfile(webView: android.webkit.WebView, profileName: String) = Unit
                override fun deleteProfile(profileName: String) = Unit
            }
    }

    @After
    fun tearDownMultiProfileBackend() {
        persona.spacepro.ui.SpatialPortPreviewWebViewIsolation.backendForTest = null
    }

    private fun testMachine(
        id: String,
        name: String = id,
        kind: String = "link",
        online: Boolean = true,
        trust: String? = null,
        errorCode: String? = null,
        hostname: String? = null,
        canDeploy: Boolean? = null,
        manager: String? = null,
    ): Machine = Machine(
        id = id,
        name = name,
        kind = kind,
        online = online,
        hostname = hostname,
        trust = trust,
        errorCode = errorCode,
        canDeploy = canDeploy,
        manager = manager,
    )

    private fun testDemoStrings(): SpatialDemoPreviewStrings = SpatialDemoPreviewStrings(
        badge = "Demo Tunnel",
        descriptionFmt = "Preview from %1\$s",
        statusOk = "HTTP 200",
        hmrReady = "HMR Ready",
        defaultTitleFmt = "Dev :%1\$d",
    )

    private class FakePairingWire : SpatialComputerPairingWire {
        val addCalls = java.util.Collections.synchronizedList(mutableListOf<Triple<String, ComputerOs, String?>>())
        val againCalls = java.util.Collections.synchronizedList(mutableListOf<String>())
        val confirmCalls = java.util.Collections.synchronizedList(mutableListOf<String>())
        val rejectCalls = java.util.Collections.synchronizedList(mutableListOf<String>())
        val machinesCalls = AtomicInteger(0)
        val rosterCalls = AtomicInteger(0)

        var addHandler: suspend (String, ComputerOs, String?) -> ComputerCode = { name, _, mgr ->
            ComputerCode(
                machine = "m-new",
                name = name,
                pairUrl = "https://hub.example.test/pair/secret-token-123",
                expiresAt = 1_000_000L + SpatialComputerPairingModel.COMPUTER_CODE_LIFE_MS,
                added = true,
                manager = mgr,
            )
        }
        var againHandler: suspend (String) -> ComputerCode = { id ->
            ComputerCode(
                machine = id,
                name = "Relinked",
                pairUrl = "https://hub.example.test/pair/relink-secret-456",
                expiresAt = 1_000_000L + SpatialComputerPairingModel.COMPUTER_CODE_LIFE_MS,
                added = false,
            )
        }
        var machinesHandler: suspend () -> List<Machine> = { emptyList() }
        var confirmHandler: suspend (String) -> Unit = {}
        var rejectHandler: suspend (String) -> Unit = {}
        var rosterHandler: suspend () -> ManagerRoster = { throw ManagersUnsupported() }

        override suspend fun add(name: String, os: ComputerOs, manager: String?): ComputerCode {
            addCalls += Triple(name, os, manager)
            return addHandler(name, os, manager)
        }

        override suspend fun again(machineId: String): ComputerCode {
            againCalls += machineId
            return againHandler(machineId)
        }

        override suspend fun machines(): List<Machine> {
            machinesCalls.incrementAndGet()
            return machinesHandler()
        }

        override suspend fun confirm(machineId: String) {
            confirmCalls += machineId
            confirmHandler(machineId)
        }

        override suspend fun reject(machineId: String) {
            rejectCalls += machineId
            rejectHandler(machineId)
        }

        override suspend fun roster(): ManagerRoster {
            rosterCalls.incrementAndGet()
            return rosterHandler()
        }
    }

    private class FakePortWire : SpatialPortPreviewWire {
        val openCalls = mutableListOf<OpenCall>()
        val probeCalls = mutableListOf<Pair<String, Int>>()
        val closeCount = AtomicInteger(0)
        var openHandler: suspend (OpenCall) -> String = { call ->
            "http://127.0.0.1:${40000 + (call.port % 1000)}${call.path}"
        }
        var probeHandler: suspend (String, Int) -> PortProbe = { _, _ ->
            PortProbe(listening = true, title = "Vite App")
        }

        data class OpenCall(
            val machineId: String,
            val port: Int,
            val path: String,
            val secure: Boolean,
            val listed: Boolean,
        )

        override suspend fun open(
            machineId: String,
            port: Int,
            path: String,
            secure: Boolean,
            listed: Boolean,
        ): String {
            val call = OpenCall(machineId, port, path, secure, listed)
            openCalls += call
            return openHandler(call)
        }

        override suspend fun probe(machineId: String, port: Int): PortProbe {
            probeCalls += machineId to port
            return probeHandler(machineId, port)
        }

        override fun close() {
            closeCount.incrementAndGet()
        }
    }

    // ---- Wave 45 Follow-up: Legacy can_deploy == null fallback ----

    @Test
    fun legacyCanDeployFallbackExcludesLocalLinkAndService() {
        assertTrue(SpatialMachineManagementModel.isDeploySupported(testMachine("ssh-1", kind = "ssh", canDeploy = null)))
        assertFalse(SpatialMachineManagementModel.isDeploySupported(testMachine("loc-1", kind = "local", canDeploy = null)))
        assertFalse(SpatialMachineManagementModel.isDeploySupported(testMachine("lnk-1", kind = "link", canDeploy = null)))
        assertFalse(SpatialMachineManagementModel.isDeploySupported(testMachine("svc-1", kind = "service", canDeploy = null)))
        assertTrue(SpatialMachineManagementModel.isDeploySupported(testMachine("lnk-2", kind = "link", canDeploy = true)))
        assertFalse(SpatialMachineManagementModel.isDeploySupported(testMachine("ssh-2", kind = "ssh", canDeploy = false)))
        assertFalse(
            SpatialMachineManagementModel.canTriggerDeploy(
                machine = testMachine("loc-1", kind = "local", canDeploy = null),
                localDeploying = false,
            ),
        )
        assertTrue(
            SpatialMachineManagementModel.canTriggerDeploy(
                machine = testMachine("ssh-1", kind = "ssh", canDeploy = null),
                localDeploying = false,
            ),
        )
    }

    // ---- Computer Pairing Domain & Validation ----

    @Test
    fun computerNameValidationAndClampingRespectCodePointsAndRejectControlChars() {
        assertEquals(SpatialComputerNameValidation.Empty, SpatialComputerPairingModel.validateName("   "))
        assertEquals(SpatialComputerNameValidation.Invalid, SpatialComputerPairingModel.validateName("Mac\nStudio"))
        assertEquals(SpatialComputerNameValidation.Invalid, SpatialComputerPairingModel.validateName("Mac\u2028Studio"))
        assertEquals(SpatialComputerNameValidation.Invalid, SpatialComputerPairingModel.validateName("Mac\u0007Studio"))
        assertEquals(
            SpatialComputerNameValidation.Valid("Studio Mac"),
            SpatialComputerPairingModel.validateName("  Studio Mac  "),
        )
        val fortyEmoji = "\uD83D\uDE80".repeat(40)
        val fortyOneEmoji = "\uD83D\uDE80".repeat(41)
        assertEquals(SpatialComputerNameValidation.Valid(fortyEmoji), SpatialComputerPairingModel.validateName(fortyEmoji))
        assertEquals(SpatialComputerNameValidation.Invalid, SpatialComputerPairingModel.validateName(fortyOneEmoji))
        assertEquals(40, SpatialComputerPairingModel.codePointLength(SpatialComputerPairingModel.clampNameInput(fortyOneEmoji)))
        assertEquals("ab", SpatialComputerPairingModel.clampNameInput("a\n\rb\u0000"))
    }

    @Test
    fun computerPairingCodeRedactsSecretsInToStringAndFormatsCommands() {
        val code = SpatialComputerPairingCode(
            machine = "m-1",
            name = "Studio Mac",
            pairUrl = "https://hub.example.test/pair/one-time-secret-xyz",
            expiresAtMs = 999_999L,
            command = null,
            linuxInstall = null,
        )
        val dumped = code.toString()
        assertFalse(dumped.contains("one-time-secret-xyz"))
        assertTrue(dumped.contains("pairUrl=<redacted>"))
        assertEquals(
            "persona-link pair 'https://hub.example.test/pair/one-time-secret-xyz'",
            SpatialComputerPairingModel.pairCommand(code),
        )
        assertEquals(
            ".\\persona-link.exe install --personad .\\personad.exe --pair 'https://hub.example.test/pair/a%27b'",
            SpatialComputerPairingModel.windowsCommand("https://hub.example.test/pair/a'b"),
        )
    }

    @Test
    fun rosterLoadingFailureLegacyAndManagersEventInvalidationGateSubmission(): Unit = runBlocking {
        val dispatcher = StandardTestDispatcher()
        val runtime = SpatialHubRuntime()
        synchronized(runtime.hubStorageLock) {
            runtime.lifecycleGen = 5L
            runtime.hubCoroutineScope = CoroutineScope(SupervisorJob() + dispatcher)
        }
        val builtIn = HubManager(id = ManagerRoster.ASSISTANT_MANAGER, name = "Main Assistant", online = true, isDefault = false)
        val workOnline = HubManager(id = "mgr-work", name = "Work Assistant", online = true, isDefault = true)
        val workOffline = HubManager(id = "mgr-work", name = "Work Assistant", online = false, isDefault = true)
        val roster1 = ManagerRoster(managers = listOf(builtIn, workOnline), defaultId = "mgr-work")
        val roster2 = ManagerRoster(managers = listOf(builtIn, workOffline), defaultId = "mgr-work")

        val state = MutableStateFlow(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("https://hub.example.test", "hub-1", ConnectionState.Online),
                hubFeatures = setOf(MachinesAddFeature, MachineTrustFeature),
                observedDefaultManagerId = "mgr-work",
            ),
        )
        val rosterGate = CompletableDeferred<Unit>()
        var phase = 0
        val wire = FakePairingWire().apply {
            rosterHandler = {
                when (phase) {
                    0 -> {
                        rosterGate.await()
                        throw HubFailure(HubError.Timeout, detail = "temporary")
                    }
                    1 -> roster1
                    2 -> roster2
                    else -> throw ManagersUnsupported()
                }
            }
            addHandler = { name, _, _ ->
                ComputerCode(
                    machine = "m-placed",
                    name = name,
                    pairUrl = "https://hub.example.test/pair/placed-1",
                    expiresAt = 500_000L + SpatialComputerPairingModel.COMPUTER_CODE_LIFE_MS,
                    added = true,
                    manager = null,
                )
            }
        }
        val coordinator = SpatialComputerPairingCoordinator(runtime, state, ioDispatcher = dispatcher).apply {
            wireOverride = wire
            autoLoopEnabled = false
        }

        // 1. While roster is Loading, submitAdd is blocked and never hits wire.add.
        coordinator.openAddPanel(expectedHubGen = 5L)
        assertEquals(SpatialRosterLoadState.Loading, state.value.computerPairing.rosterLoadState)
        coordinator.updateNameDraft("Early Box", expectedHubGen = 5L)
        coordinator.submitAdd(expectedSessionToken = state.value.computerPairing.sessionToken, expectedHubGen = 5L)
        dispatcher.scheduler.runCurrent()
        assertTrue(wire.addCalls.isEmpty())

        // 2. Transient roster failure transitions to Failed (distinct from LegacyUnsupported) and still blocks submitAdd.
        rosterGate.complete(Unit)
        dispatcher.scheduler.advanceUntilIdle()
        assertEquals(SpatialRosterLoadState.Failed, state.value.computerPairing.rosterLoadState)
        coordinator.submitAdd(expectedSessionToken = state.value.computerPairing.sessionToken, expectedHubGen = 5L)
        dispatcher.scheduler.advanceUntilIdle()
        assertTrue(wire.addCalls.isEmpty())

        // 3. Retry succeeds -> Ready; ManagersEvent invalidates stale online assistant -> reloads roster2 -> offline!
        phase = 1
        coordinator.retryLoadRoster(expectedHubGen = 5L)
        dispatcher.scheduler.advanceUntilIdle()
        assertEquals(SpatialRosterLoadState.Ready, state.value.computerPairing.rosterLoadState)
        assertEquals("mgr-work", state.value.computerPairing.selectedManagerId)

        phase = 2
        synchronized(runtime.hubStorageLock) {
            coordinator.onManagersChangedLocked(expectedHubGen = 5L)
        }
        assertEquals(SpatialRosterLoadState.Loading, state.value.computerPairing.rosterLoadState)
        dispatcher.scheduler.advanceUntilIdle()
        assertEquals(SpatialRosterLoadState.Ready, state.value.computerPairing.rosterLoadState)

        // Work Assistant is now offline -> blocked with SelectedAssistantOffline carrying ONLY manager name.
        coordinator.submitAdd(expectedSessionToken = state.value.computerPairing.sessionToken, expectedHubGen = 5L)
        dispatcher.scheduler.advanceUntilIdle()
        assertEquals(SpatialComputerPairingErrorKind.SelectedAssistantOffline, state.value.computerPairing.errorKind)
        assertEquals("Work Assistant", state.value.computerPairing.errorDetail)
        assertTrue(wire.addCalls.isEmpty())

        // Hub-coded assistant_offline stays distinct as AssistantOffline (not interpolated as assistant name).
        val hubErr = HubFailure(HubError.Protocol, status = 409, code = "assistant_offline", detail = "Assistant offline")
        assertEquals(
            SpatialComputerPairingErrorKind.AssistantOffline to "Assistant offline",
            SpatialComputerPairingModel.classifyError(hubErr),
        )
        // Raw JVM exception messages are not leaked to UI (null detail -> localized fallback).
        assertEquals(
            SpatialComputerPairingErrorKind.Failed to null,
            SpatialComputerPairingModel.classifyError(IllegalStateException("raw english boom")),
        )

        // 4. Selecting explicit built-in "assistant" sends "assistant" (not null) and resolves placedUnderManager.
        coordinator.selectManager(ManagerRoster.ASSISTANT_MANAGER, expectedHubGen = 5L)
        coordinator.updateNameDraft("BuiltIn Box", expectedHubGen = 5L)
        coordinator.submitAdd(expectedSessionToken = state.value.computerPairing.sessionToken, expectedHubGen = 5L)
        dispatcher.scheduler.advanceUntilIdle()
        assertEquals(1, wire.addCalls.size)
        assertEquals(ManagerRoster.ASSISTANT_MANAGER, wire.addCalls.single().third)
        assertNull(SpatialComputerPairingModel.placedUnderManager(state.value.computerPairing, emptyList()))

        val crossPlaced = state.value.computerPairing.copy(askedManagerId = "mgr-work")
        assertEquals("Main Assistant", SpatialComputerPairingModel.placedUnderManager(crossPlaced, emptyList()))

        // 5. Legacy hub (404 / ManagersUnsupported) transitions cleanly to LegacyUnsupported and allows submit.
        phase = 3
        coordinator.openAddPanel(expectedHubGen = 5L)
        dispatcher.scheduler.advanceUntilIdle()
        assertEquals(SpatialRosterLoadState.LegacyUnsupported, state.value.computerPairing.rosterLoadState)
        val legacySessionToken = state.value.computerPairing.sessionToken
        coordinator.updateNameDraft("Legacy Box", expectedHubGen = 5L)
        coordinator.submitAdd(expectedSessionToken = legacySessionToken, expectedHubGen = 5L)
        dispatcher.scheduler.advanceUntilIdle()
        assertEquals(2, wire.addCalls.size)

        // P1-R3-05: Duplicate submitAdd with the SAME sessionToken after code was already issued MUST be rejected!
        coordinator.submitAdd(expectedSessionToken = legacySessionToken, expectedHubGen = 5L)
        dispatcher.scheduler.advanceUntilIdle()
        assertEquals(2, wire.addCalls.size)

        // P1-R3-01: HTTP 405/501 and HubError.Incompatible are treated as Failed (NOT LegacyUnsupported).
        wire.rosterHandler = { throw HubFailure(HubError.Incompatible, status = 501, detail = "not implemented") }
        coordinator.openAddPanel(expectedHubGen = 5L)
        dispatcher.scheduler.advanceUntilIdle()
        assertEquals(SpatialRosterLoadState.Failed, state.value.computerPairing.rosterLoadState)

        // P1-R3-01: Roster completing while disconnected transitions Loading -> Failed(Offline) (never stuck Loading),
        // and reconnect invalidates & refreshes an open Add form.
        val disconnectRosterGate = CompletableDeferred<Unit>()
        wire.rosterHandler = {
            withContext(NonCancellable) { disconnectRosterGate.await() }
            roster1
        }
        coordinator.openAddPanel(expectedHubGen = 5L)
        dispatcher.scheduler.runCurrent()
        assertEquals(SpatialRosterLoadState.Loading, state.value.computerPairing.rosterLoadState)
        state.value = state.value.copy(
            workspaceMode = WorkspaceMode.Live("https://hub.example.test", "hub-1", ConnectionState.WaitingForNetwork),
        )
        disconnectRosterGate.complete(Unit)
        dispatcher.scheduler.advanceUntilIdle()
        assertEquals(SpatialRosterLoadState.Failed, state.value.computerPairing.rosterLoadState)
        assertEquals(SpatialComputerPairingErrorKind.Offline, state.value.computerPairing.rosterErrorKind)

        // Socket reconnect brings hub online with updated roster2 (work assistant now offline!) -> open Add form refreshes!
        wire.rosterHandler = { roster2 }
        state.value = state.value.copy(
            workspaceMode = WorkspaceMode.Live("https://hub.example.test", "hub-1", ConnectionState.Online),
        )
        synchronized(runtime.hubStorageLock) {
            coordinator.onConnectionStateChangedLocked(hubGen = 5L, connState = ConnectionState.Online)
        }
        dispatcher.scheduler.advanceUntilIdle()
        assertEquals(SpatialRosterLoadState.Ready, state.value.computerPairing.rosterLoadState)
        assertNotNull(
            SpatialComputerPairingModel.offlineAssistantForAdding(
                roster = state.value.computerPairing.managerRoster,
                selectedManagerId = state.value.computerPairing.selectedManagerId,
                observedDefaultManagerId = state.value.observedDefaultManagerId,
            ),
        )

        runtime.hubCoroutineScope?.cancel()
    }

    @Test
    fun computerPairingStageTransitionsAndLocalExpiryBounds() {
        val now = 1_000_000L
        assertEquals(
            now + SpatialComputerPairingModel.COMPUTER_CODE_LIFE_MS,
            SpatialComputerPairingModel.localExpiry(now - 5_000L, now),
        )
        assertEquals(
            now + SpatialComputerPairingModel.COMPUTER_CODE_LIFE_MS,
            SpatialComputerPairingModel.localExpiry(now + SpatialComputerPairingModel.COMPUTER_CODE_LIFE_MS + 60_000L, now),
        )
        assertEquals(now + 120_000L, SpatialComputerPairingModel.localExpiry(now + 120_000L, now))

        val code = SpatialComputerPairingCode(
            machine = "m-join",
            name = "Linux Box",
            pairUrl = "https://hub.example.test/pair/abc",
            expiresAtMs = now + 60_000L,
        )
        val base = SpatialComputerPairingState(panelOpen = true, code = code, nowMs = now)
        assertEquals(SpatialComputerPairingStage.Waiting, SpatialComputerPairingModel.stage(base, emptyList()))
        assertEquals(
            SpatialComputerPairingStage.Expired,
            SpatialComputerPairingModel.stage(base.copy(nowMs = now + 61_000L), emptyList()),
        )
        assertEquals(
            SpatialComputerPairingStage.Unavailable,
            SpatialComputerPairingModel.stage(base.copy(seenInList = true), emptyList()),
        )
        assertEquals(
            SpatialComputerPairingStage.Gone,
            SpatialComputerPairingModel.stage(base.copy(outcome = SpatialComputerPairOutcome.Rejected), emptyList()),
        )
        val pendingOnline = testMachine("m-join", online = true, trust = "pending")
        assertEquals(
            SpatialComputerPairingStage.Joined,
            SpatialComputerPairingModel.stage(base, listOf(pendingOnline)),
        )
        val pendingOfflineNever = testMachine("m-join", online = false, trust = "pending", errorCode = "never_connected")
        assertEquals(
            SpatialComputerPairingStage.Waiting,
            SpatialComputerPairingModel.stage(base, listOf(pendingOfflineNever)),
        )
        val pendingOfflineAfterJoin = testMachine("m-join", online = false, trust = "pending", errorCode = "link_offline")
        assertEquals(
            SpatialComputerPairingStage.Offline,
            SpatialComputerPairingModel.stage(base.copy(joinedOnline = true), listOf(pendingOfflineAfterJoin)),
        )
        assertFalse(
            SpatialComputerPairingModel.canRelinkOffline(
                WorkspaceMode.Live("https://hub.example.test", "h1", ConnectionState.Online),
                setOf(MachinesAddFeature),
                pendingOfflineAfterJoin,
            ),
        )
        assertTrue(
            SpatialComputerPairingModel.canRelinkOffline(
                WorkspaceMode.Live("https://hub.example.test", "h1", ConnectionState.Online),
                setOf(MachinesAddFeature),
                pendingOfflineNever,
            ),
        )
    }

    @Test
    fun demoComputerPairingEndToEndConfirmAndRejectLifecycle() {
        val runtime = SpatialHubRuntime()
        val state = MutableStateFlow(SpatialUiState(workspaceMode = WorkspaceMode.Demo))
        var now = 2_000_000L
        val coordinator = SpatialComputerPairingCoordinator(runtime, state).apply {
            clock = { now }
            autoLoopEnabled = false
        }

        coordinator.openAddPanel()
        assertEquals(SpatialRosterLoadState.LegacyUnsupported, state.value.computerPairing.rosterLoadState)
        coordinator.setOs(ComputerOs.Linux)
        coordinator.updateNameDraft("Build Server")
        coordinator.submitAdd(expectedSessionToken = state.value.computerPairing.sessionToken)
        assertEquals(
            SpatialComputerPairingStage.Waiting,
            SpatialComputerPairingModel.stage(state.value.computerPairing, state.value.machines),
        )

        coordinator.simulateDemoComputerJoined()
        val createdId = state.value.computerPairing.machineId!!
        assertEquals(
            SpatialComputerPairingStage.Joined,
            SpatialComputerPairingModel.stage(state.value.computerPairing, state.value.machines),
        )
        assertTrue(state.value.machines.any { it.id == createdId && it.pending && it.online })

        coordinator.answerPanel(
            confirm = true,
            expectedMachineId = createdId,
            expectedSessionToken = state.value.computerPairing.sessionToken,
        )
        assertEquals(
            SpatialComputerPairingStage.Connected,
            SpatialComputerPairingModel.stage(state.value.computerPairing, state.value.machines),
        )
        assertTrue(state.value.machines.any { it.id == createdId && !it.pending })

        // Reject second demo computer and verify removal + Gone stage.
        coordinator.openAddPanel()
        coordinator.updateNameDraft("Temp Laptop")
        coordinator.submitAdd(expectedSessionToken = state.value.computerPairing.sessionToken)
        coordinator.simulateDemoComputerJoined()
        val secondId = state.value.computerPairing.machineId!!
        coordinator.answerPanel(
            confirm = false,
            expectedMachineId = secondId,
            expectedSessionToken = state.value.computerPairing.sessionToken,
        )
        assertEquals(
            SpatialComputerPairingStage.Gone,
            SpatialComputerPairingModel.stage(state.value.computerPairing, state.value.machines),
        )
        assertFalse(state.value.machines.any { it.id == secondId })
    }

    @Test
    fun liveAddLateResponseAfterCloseRevocationAndTooManyPendingRecovery(): Unit = runBlocking {
        val dispatcher = StandardTestDispatcher()
        val runtime = SpatialHubRuntime()
        synchronized(runtime.hubStorageLock) {
            runtime.lifecycleGen = 9L
            runtime.hubCoroutineScope = CoroutineScope(SupervisorJob() + dispatcher)
        }
        val b1 = testMachine("m-block-1", name = "Block 1", online = false, trust = "pending", errorCode = "never_connected")
        val b2 = testMachine("m-block-2", name = "Block 2", online = false, trust = "pending", errorCode = "never_connected")
        val state = MutableStateFlow(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("https://hub.example.test", "hub-1", ConnectionState.Online),
                hubFeatures = setOf(MachinesAddFeature, MachineTrustFeature),
                machines = listOf(b1, b2),
            ),
        )
        val lateAddGate = CompletableDeferred<Unit>()
        var addAttempt = 0
        val wire = FakePairingWire().apply {
            addHandler = { name, _, _ ->
                when (++addAttempt) {
                    1 -> {
                        withContext(NonCancellable) { lateAddGate.await() }
                        ComputerCode(
                            machine = "m-late",
                            name = name,
                            pairUrl = "https://hub.example.test/pair/late-secret",
                            expiresAt = 2_000_000L,
                        )
                    }
                    2 -> throw HubFailure(HubError.Protocol, status = 409, code = "too_many_pending", detail = "limit")
                    else -> ComputerCode(
                        machine = "m-ok",
                        name = name,
                        pairUrl = "https://hub.example.test/pair/ok-secret",
                        expiresAt = 2_000_000L,
                        added = true,
                    )
                }
            }
        }
        val coordinator = SpatialComputerPairingCoordinator(runtime, state, ioDispatcher = dispatcher).apply {
            wireOverride = wire
            autoLoopEnabled = false
            clock = { 1_000_000L }
        }

        // 1. Late add response after closing panel is dropped (restored P1-08 #1).
        coordinator.openAddPanel(expectedHubGen = 9L)
        dispatcher.scheduler.advanceUntilIdle()
        coordinator.updateNameDraft("Closed Box", expectedHubGen = 9L)
        coordinator.submitAdd(expectedSessionToken = state.value.computerPairing.sessionToken, expectedHubGen = 9L)
        dispatcher.scheduler.runCurrent()
        coordinator.closePanel(expectedHubGen = 9L)
        lateAddGate.complete(Unit)
        dispatcher.scheduler.advanceUntilIdle()
        assertFalse(state.value.computerPairing.panelOpen)
        assertNull(state.value.computerPairing.code)

        // 2. Successful too_many_pending recovery via removeBlockingPending (restored P1-08 #3).
        coordinator.openAddPanel(expectedHubGen = 9L)
        dispatcher.scheduler.advanceUntilIdle()
        coordinator.updateNameDraft("Recovery Box", expectedHubGen = 9L)
        coordinator.submitAdd(expectedSessionToken = state.value.computerPairing.sessionToken, expectedHubGen = 9L)
        dispatcher.scheduler.advanceUntilIdle()
        assertTrue(state.value.computerPairing.tooManyPending)
        assertEquals(SpatialComputerPairingErrorKind.TooManyPending, state.value.computerPairing.errorKind)

        coordinator.removeBlockingPending(
            machineId = "m-block-1",
            expectedSessionToken = state.value.computerPairing.sessionToken,
            expectedHubGen = 9L,
        )
        dispatcher.scheduler.advanceUntilIdle()
        assertFalse(state.value.computerPairing.tooManyPending)
        assertNull(state.value.computerPairing.removingBlockingId)
        assertFalse(state.value.machines.any { it.id == "m-block-1" })

        // Re-submit succeeds after clearing space!
        coordinator.submitAdd(expectedSessionToken = state.value.computerPairing.sessionToken, expectedHubGen = 9L)
        dispatcher.scheduler.advanceUntilIdle()
        assertEquals("m-ok", state.value.computerPairing.code?.machine)

        // 3. Roster-race removal clears tooManyPending immediately (P2-03).
        val rejectGate = CompletableDeferred<Unit>()
        wire.rejectHandler = { withContext(NonCancellable) { rejectGate.await() } }
        coordinator.openAddPanel(expectedHubGen = 9L)
        dispatcher.scheduler.advanceUntilIdle()
        state.value = state.value.copy(
            computerPairing = state.value.computerPairing.copy(
                tooManyPending = true,
                errorKind = SpatialComputerPairingErrorKind.TooManyPending,
            ),
        )
        coordinator.removeBlockingPending(
            machineId = "m-block-2",
            expectedSessionToken = state.value.computerPairing.sessionToken,
            expectedHubGen = 9L,
        )
        dispatcher.scheduler.runCurrent()
        // Authoritative WS roster removes m-block-2 before HTTP reject returns.
        synchronized(runtime.hubStorageLock) {
            coordinator.onMachinesUpdatedLocked(emptyList())
        }
        assertFalse(state.value.computerPairing.tooManyPending)
        assertNull(state.value.computerPairing.removingBlockingId)
        assertNull(state.value.computerPairing.errorKind)
        rejectGate.complete(Unit)
        dispatcher.scheduler.advanceUntilIdle()

        // 4. Revocation clears code and advances sessionToken (restored P1-08 #2).
        coordinator.openAddPanel(expectedHubGen = 9L)
        dispatcher.scheduler.advanceUntilIdle()
        coordinator.updateNameDraft("Revoke Box", expectedHubGen = 9L)
        coordinator.submitAdd(expectedSessionToken = state.value.computerPairing.sessionToken, expectedHubGen = 9L)
        dispatcher.scheduler.advanceUntilIdle()
        assertNotNull(state.value.computerPairing.code)
        val tokenBeforeRevoke = state.value.computerPairing.sessionToken
        synchronized(runtime.hubStorageLock) {
            coordinator.invalidateOnLiveRevocationLocked()
        }
        assertNull(state.value.computerPairing.code)
        assertFalse(state.value.computerPairing.panelOpen)
        assertTrue(state.value.computerPairing.sessionToken > tokenBeforeRevoke)

        runtime.hubCoroutineScope?.cancel()
    }

    @Test
    fun relinkAndInlineDecisionSerializationPreventsResurrectingRemovedComputer(): Unit = runBlocking {
        val dispatcher = StandardTestDispatcher()
        val runtime = SpatialHubRuntime()
        synchronized(runtime.hubStorageLock) {
            runtime.lifecycleGen = 12L
            runtime.hubCoroutineScope = CoroutineScope(SupervisorJob() + dispatcher)
        }
        val pendingNever = testMachine(
            id = "m-rel",
            name = "Never Box",
            online = false,
            trust = "pending",
            errorCode = "never_connected",
        )
        val state = MutableStateFlow(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("https://hub.example.test", "hub-1", ConnectionState.Online),
                hubFeatures = setOf(MachinesAddFeature, MachineTrustFeature),
                machines = listOf(pendingNever),
            ),
        )
        val againGate = CompletableDeferred<Unit>()
        val wire = FakePairingWire().apply {
            againHandler = { id ->
                withContext(NonCancellable) { againGate.await() }
                ComputerCode(
                    machine = id,
                    name = "Never Box",
                    pairUrl = "https://hub.example.test/pair/relink-late",
                    expiresAt = 2_000_000L,
                    added = false,
                )
            }
        }
        val coordinator = SpatialComputerPairingCoordinator(runtime, state, ioDispatcher = dispatcher).apply {
            wireOverride = wire
            autoLoopEnabled = false
            clock = { 1_000_000L }
        }

        coordinator.openConfirmPanel("m-rel", expectedHubGen = 12L)
        val token = state.value.computerPairing.sessionToken
        coordinator.requestNewLink(expectedMachineId = "m-rel", expectedSessionToken = token, expectedHubGen = 12L)
        dispatcher.scheduler.runCurrent()
        assertEquals("m-rel", state.value.computerPairing.relinkingMachineId)

        // While relink is in flight, conflicting inline reject on m-rel is serialized/blocked!
        coordinator.answerInlinePending("m-rel", confirm = false, expectedHubGen = 12L)
        dispatcher.scheduler.runCurrent()
        assertTrue(wire.rejectCalls.isEmpty())

        // Authoritative roster removal arrives while relink is still in flight -> invalidates relink!
        state.value = state.value.copy(machines = emptyList())
        synchronized(runtime.hubStorageLock) {
            coordinator.onMachinesUpdatedLocked(emptyList())
        }
        againGate.complete(Unit)
        dispatcher.scheduler.advanceUntilIdle()

        // Late relink completion while still omitted MUST NOT resurrect m-rel into Waiting,
        // and unverified absence reports Unavailable (NOT revoked Gone)!
        assertNull(state.value.computerPairing.code)
        assertNull(state.value.computerPairing.relinkingMachineId)
        assertEquals(
            SpatialComputerPairingStage.Unavailable,
            SpatialComputerPairingModel.stage(state.value.computerPairing, state.value.machines),
        )

        runtime.hubCoroutineScope?.cancel()
    }

    @Test
    fun panelCloseDoesNotReleaseInFlightDecisionExclusionOrClobberReplacementPanel(): Unit = runBlocking {
        val dispatcher = StandardTestDispatcher()
        val runtime = SpatialHubRuntime()
        synchronized(runtime.hubStorageLock) {
            runtime.lifecycleGen = 14L
            runtime.hubCoroutineScope = CoroutineScope(SupervisorJob() + dispatcher)
        }
        val m1 = testMachine("m-1", name = "Studio 1", online = true, trust = "pending")
        val m2 = testMachine("m-2", name = "Studio 2", online = true, trust = "pending")
        val state = MutableStateFlow(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("https://hub.example.test", "hub-1", ConnectionState.Online),
                hubFeatures = setOf(MachinesAddFeature, MachineTrustFeature),
                machines = listOf(m1, m2),
            ),
        )
        val confirmGate = CompletableDeferred<Unit>()
        val wire = FakePairingWire().apply {
            confirmHandler = { confirmGate.await() }
        }
        val coordinator = SpatialComputerPairingCoordinator(runtime, state, ioDispatcher = dispatcher).apply {
            wireOverride = wire
            autoLoopEnabled = false
        }

        coordinator.openConfirmPanel("m-1", expectedHubGen = 14L)
        val m1Token = state.value.computerPairing.sessionToken
        coordinator.answerPanel(confirm = true, expectedMachineId = "m-1", expectedSessionToken = m1Token, expectedHubGen = 14L)
        dispatcher.scheduler.runCurrent()
        assertEquals(SpatialComputerPairOutcome.Confirmed, state.value.computerPairing.activeDecisionByMachine["m-1"])

        // Closing panel mid-flight MUST NOT release m-1 exclusion!
        coordinator.closePanel(expectedHubGen = 14L)
        assertEquals(SpatialComputerPairOutcome.Confirmed, state.value.computerPairing.activeDecisionByMachine["m-1"])

        // Conflicting inline reject on m-1 while panel confirm is still in flight MUST be rejected!
        coordinator.answerInlinePending("m-1", confirm = false, expectedHubGen = 14L)
        dispatcher.scheduler.runCurrent()
        assertTrue(wire.rejectCalls.isEmpty())

        // Opening a replacement panel for m-2 MUST NOT be clobbered when m-1's confirm completes!
        coordinator.openConfirmPanel("m-2", expectedHubGen = 14L)
        confirmGate.complete(Unit)
        dispatcher.scheduler.advanceUntilIdle()

        assertTrue(state.value.machines.first { it.id == "m-1" }.pending.not())
        assertTrue(state.value.computerPairing.activeDecisionByMachine.isEmpty())
        assertEquals("m-2", state.value.computerPairing.confirmingMachineId)
        assertNull(state.value.computerPairing.outcome)

        runtime.hubCoroutineScope?.cancel()
    }

    @Test
    fun decisionPathsEnforceMachineTrustFeaturePendingValidationAndBoundPanelCallbacks(): Unit = runBlocking {
        val dispatcher = StandardTestDispatcher()
        val runtime = SpatialHubRuntime()
        synchronized(runtime.hubStorageLock) {
            runtime.lifecycleGen = 15L
            runtime.hubCoroutineScope = CoroutineScope(SupervisorJob() + dispatcher)
        }
        val mPending = testMachine("m-p", name = "Pending", online = true, trust = "pending")
        val mOffline = testMachine("m-off", name = "Offline", online = false, trust = "pending")
        val mTrusted = testMachine("m-ok", name = "Trusted", online = true, trust = null)
        val state = MutableStateFlow(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("https://hub.example.test", "hub-1", ConnectionState.Online),
                hubFeatures = setOf(MachinesAddFeature), // Missing MachineTrustFeature!
                machines = listOf(mPending, mOffline, mTrusted),
            ),
        )
        val wire = FakePairingWire()
        val coordinator = SpatialComputerPairingCoordinator(runtime, state, ioDispatcher = dispatcher).apply {
            wireOverride = wire
            autoLoopEnabled = false
        }

        // Missing MachineTrustFeature blocks panel, blocking-list, and inline decisions (P1-04 & P1-R3-07).
        coordinator.openConfirmPanel("m-p", expectedHubGen = 15L)
        val tokenP = state.value.computerPairing.sessionToken
        coordinator.answerPanel(confirm = true, expectedMachineId = "m-p", expectedSessionToken = tokenP, expectedHubGen = 15L)
        coordinator.removeBlockingPending(machineId = "m-p", expectedSessionToken = tokenP, expectedHubGen = 15L)
        coordinator.answerInlinePending("m-p", confirm = true, expectedHubGen = 15L)
        dispatcher.scheduler.advanceUntilIdle()
        assertTrue(wire.confirmCalls.isEmpty())
        assertTrue(wire.rejectCalls.isEmpty())
        assertEquals(SpatialComputerPairingErrorKind.Unsupported, state.value.computerPairing.errorKind)
        assertEquals(
            SpatialComputerPairingErrorKind.Unsupported,
            state.value.computerPairing.inlineCardErrorByMachine["m-p"]?.kind,
        )

        // Grant MachineTrustFeature: non-pending and offline-confirm targets still rejected.
        state.value = state.value.copy(hubFeatures = setOf(MachinesAddFeature, MachineTrustFeature))
        coordinator.answerInlinePending("m-ok", confirm = true, expectedHubGen = 15L)
        coordinator.answerInlinePending("m-off", confirm = true, expectedHubGen = 15L)
        dispatcher.scheduler.advanceUntilIdle()
        assertTrue(wire.confirmCalls.isEmpty())

        // Stale panel callback bound to old (machineId, sessionToken) cannot act on replacement panel!
        coordinator.openConfirmPanel("m-off", expectedHubGen = 15L)
        coordinator.answerPanel(confirm = false, expectedMachineId = "m-p", expectedSessionToken = tokenP, expectedHubGen = 15L)
        dispatcher.scheduler.advanceUntilIdle()
        assertTrue(wire.rejectCalls.isEmpty())

        runtime.hubCoroutineScope?.cancel()
    }

    @Test
    fun nonTerminalNewerRosterRejectsCompletingDelayedPollAndExpiredRelinkChecksCapability(): Unit = runBlocking {
        val dispatcher = StandardTestDispatcher()
        val runtime = SpatialHubRuntime()
        synchronized(runtime.hubStorageLock) {
            runtime.lifecycleGen = 7L
            runtime.hubCoroutineScope = CoroutineScope(SupervisorJob() + dispatcher)
            runtime.attachedMachinesWorkbenches.add(1L)
        }
        val pendingOffline = testMachine("m-1", name = "Lab", online = false, trust = "pending", errorCode = "never_connected")
        val state = MutableStateFlow(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("https://hub.example.test", "hub-1", ConnectionState.Online),
                activeWebDestination = HubWebDestination.Machines,
                hubFeatures = setOf(MachinesAddFeature, MachineTrustFeature),
                machines = listOf(pendingOffline),
            ),
        )
        var now = 1_000_000L
        val pollGate = CompletableDeferred<Unit>()
        val wire = FakePairingWire().apply {
            addHandler = { name, _, _ ->
                ComputerCode(
                    machine = "m-1",
                    name = name,
                    pairUrl = "https://hub.example.test/pair/first",
                    expiresAt = now + 10_000L,
                    added = true,
                )
            }
            machinesHandler = {
                pollGate.await()
                // Stale pre-update snapshot claiming m-1 was online!
                listOf(testMachine("m-1", name = "Lab", online = true, trust = "pending"))
            }
        }
        val coordinator = SpatialComputerPairingCoordinator(runtime, state, ioDispatcher = dispatcher).apply {
            wireOverride = wire
            autoLoopEnabled = false
            clock = { now }
        }

        coordinator.openAddPanel(expectedHubGen = 7L)
        dispatcher.scheduler.advanceUntilIdle()
        coordinator.updateNameDraft("Lab", expectedHubGen = 7L)
        coordinator.submitAdd(expectedSessionToken = state.value.computerPairing.sessionToken, expectedHubGen = 7L)
        dispatcher.scheduler.advanceUntilIdle()

        // Start a poll, then deliver a NON-TERMINAL newer authoritative roster (m-1 still pending offline + another box).
        // Because m-1 is NOT removed or terminal, the poll is NOT cancelled and runs to completion;
        // ONLY machinesRosterAuthoritySeq rejects its stale online snapshot!
        coordinator.pollMachinesOnce(expectedHubGen = 7L)
        dispatcher.scheduler.runCurrent()

        val newerNonTerminalRoster = listOf(
            pendingOffline,
            testMachine("m-other", name = "Other Box", online = true),
        )
        synchronized(runtime.hubStorageLock) {
            runtime.machinesRosterAuthoritySeq += 1L
            state.value = state.value.copy(machines = newerNonTerminalRoster)
            coordinator.onMachinesUpdatedLocked(newerNonTerminalRoster)
        }

        pollGate.complete(Unit)
        dispatcher.scheduler.advanceUntilIdle()
        assertEquals(1, wire.machinesCalls.get())
        // Stale online poll MUST NOT flip joinedOnline or overwrite polledMachines!
        assertFalse(state.value.computerPairing.joinedOnline)
        assertEquals(SpatialComputerPairingStage.Waiting, SpatialComputerPairingModel.stage(state.value.computerPairing, state.value.machines))

        // Expire code and strip MachinesAddFeature -> Expired relink MUST be rejected with Unsupported.
        now += 20_000L
        coordinator.tickOnce(expectedHubGen = 7L)
        assertEquals(SpatialComputerPairingStage.Expired, SpatialComputerPairingModel.stage(state.value.computerPairing, state.value.machines))
        state.value = state.value.copy(hubFeatures = setOf(MachineTrustFeature))
        coordinator.requestNewLink(
            expectedMachineId = "m-1",
            expectedSessionToken = state.value.computerPairing.sessionToken,
            expectedHubGen = 7L,
        )
        dispatcher.scheduler.advanceUntilIdle()
        assertTrue(wire.againCalls.isEmpty())
        assertEquals(SpatialComputerPairingErrorKind.Unsupported, state.value.computerPairing.errorKind)

        runtime.hubCoroutineScope?.cancel()
    }

    @Test
    fun pairingPollingVisibilityPauseCatchUpPollAndHiddenDispatchFencing(): Unit = runBlocking {
        val dispatcher = StandardTestDispatcher()
        val runtime = SpatialHubRuntime()
        synchronized(runtime.hubStorageLock) {
            runtime.lifecycleGen = 11L
            runtime.hubCoroutineScope = CoroutineScope(SupervisorJob() + dispatcher)
            runtime.attachedMachinesWorkbenches.add(1L)
        }
        var now = 1_000_000L
        val state = MutableStateFlow(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("https://hub.example.test", "hub-1", ConnectionState.Online),
                activeWebDestination = HubWebDestination.Machines,
                hubFeatures = setOf(MachinesAddFeature, MachineTrustFeature),
            ),
        )
        val wire = FakePairingWire().apply {
            addHandler = { name, _, _ ->
                ComputerCode(
                    machine = "m-vis",
                    name = name,
                    pairUrl = "https://hub.example.test/pair/vis-1",
                    expiresAt = now + 60_000L,
                    added = true,
                )
            }
        }
        val coordinator = SpatialComputerPairingCoordinator(runtime, state, ioDispatcher = dispatcher).apply {
            wireOverride = wire
            clock = { now }
            autoLoopEnabled = true
            tickIntervalMs = 1_000L
        }

        coordinator.openAddPanel(expectedHubGen = 11L)
        dispatcher.scheduler.advanceUntilIdle()
        coordinator.updateNameDraft("Vis Box", expectedHubGen = 11L)
        coordinator.submitAdd(expectedSessionToken = state.value.computerPairing.sessionToken, expectedHubGen = 11L)
        dispatcher.scheduler.runCurrent()
        assertTrue(coordinator.isWaitingLoopActiveForTest())
        // Newly created code waits the normal 3-tick initial delay (0 immediate polls).
        assertEquals(0, wire.machinesCalls.get())

        // Backgrounding pauses polling AND fences direct pollMachinesOnce while hidden (P2-02).
        synchronized(runtime.hubStorageLock) {
            coordinator.reconcilePollingVisibilityLocked(foreground = false)
        }
        assertFalse(coordinator.isWaitingLoopActiveForTest())
        assertTrue(state.value.computerPairing.panelOpen)
        coordinator.pollMachinesOnce(expectedHubGen = 11L)
        dispatcher.scheduler.runCurrent()
        assertEquals(0, wire.machinesCalls.get())

        // Returning to foreground catches up countdown, resumes loop, AND runs ONE immediate catch-up poll (P2-01).
        now += 15_000L
        synchronized(runtime.hubStorageLock) {
            coordinator.reconcilePollingVisibilityLocked(foreground = true)
        }
        dispatcher.scheduler.runCurrent()
        assertTrue(coordinator.isWaitingLoopActiveForTest())
        assertEquals(45, state.value.computerPairing.secondsLeft)
        assertEquals(1, wire.machinesCalls.get())

        // Switching away from Machines destination suspends polling again.
        state.value = state.value.copy(activeWebDestination = HubWebDestination.Inbox)
        synchronized(runtime.hubStorageLock) {
            coordinator.reconcilePollingVisibilityLocked()
        }
        assertFalse(coordinator.isWaitingLoopActiveForTest())

        runtime.hubCoroutineScope?.cancel()
    }

    // ---- Dev-Server Port Forwarding Preview ----

    @Test
    fun portPreviewValidationMachineAwareHubPageBoundedPresenceAndStatusProjection() {
        assertEquals(5173, SpatialPortPreviewModel.parsePort("5173"))
        assertNull(SpatialPortPreviewModel.parsePort("0"))
        assertNull(SpatialPortPreviewModel.parsePort("65536"))
        assertEquals("/", SpatialPortPreviewModel.normalizePreviewPath(""))
        assertEquals("/app", SpatialPortPreviewModel.normalizePreviewPath("app"))
        assertEquals("/callback?next=https://example.com/done", SpatialPortPreviewModel.normalizePreviewPath("/callback?next=https://example.com/done"))
        assertNull(SpatialPortPreviewModel.normalizePreviewPath("javascript:alert(1)"))
        assertNull(SpatialPortPreviewModel.normalizePreviewPath("data:text/html,<h1>x</h1>"))
        assertNull(SpatialPortPreviewModel.normalizePreviewPath("file:///etc/passwd"))
        assertNull(SpatialPortPreviewModel.normalizePreviewPath("vbscript:msgbox(1)"))
        assertNull(SpatialPortPreviewModel.normalizePreviewPath("\\evil\\path"))
        assertNull(SpatialPortPreviewModel.normalizePreviewPath("/path with spaces"))
        assertNull(SpatialPortPreviewModel.normalizePreviewPath("/path\u0007bell"))
        assertNull(SpatialPortPreviewModel.normalizePreviewPath("/" + "a".repeat(600)))
        assertNull(SpatialPortPreviewModel.normalizePreviewPath("//evil.test/x"))
        assertNull(SpatialPortPreviewModel.normalizePreviewPath("http://evil.test/x"))

        // HTML escaping in Demo preview HTML (restored P1-R3-07).
        val escapedHtml = SpatialPortPreviewModel.buildDemoPreviewHtml(
            machineName = "<b>Studio & \"Lab\"</b>",
            port = 5173,
            path = "/a?x=<script>alert('1')</script>",
            title = "App <img src=x>",
            darkTheme = true,
            strings = testDemoStrings(),
        )
        assertFalse(escapedHtml.contains("<script>"))
        assertFalse(escapedHtml.contains("<img src=x>"))
        assertTrue(escapedHtml.contains("&lt;b&gt;Studio &amp; &quot;Lab&quot;&lt;/b&gt;"))
        assertTrue(escapedHtml.contains("&lt;script&gt;alert(&#39;1&#39;)&lt;/script&gt;"))

        assertTrue(SpatialPortPreviewModel.isAllowedForwardedLoopbackUrl("http://127.0.0.1:41234/app", 41234))
        assertFalse(
            "P1-11(R18): WebView allowlist restricts strictly to bound IPv4 127.0.0.1, rejecting localhost/::1",
            SpatialPortPreviewModel.isAllowedForwardedLoopbackUrl("http://localhost:41234/app", 41234),
        )
        assertFalse(SpatialPortPreviewModel.isAllowedForwardedLoopbackUrl("http://[::1]:41234/app", 41234))
        assertFalse(SpatialPortPreviewModel.isAllowedForwardedLoopbackUrl("http://127.0.0.1:9999/app", 41234))
        assertFalse(SpatialPortPreviewModel.isAllowedForwardedLoopbackUrl("https://evil.example.test:41234/", 41234))

        // Shared status projection + TTL expiry for confirmedGone.
        val listed = mapOf(5173 to "Vite")
        val staleProbeGone = mapOf("m-1:5173" to SpatialPortPresenceEntry(listening = false, checkedAtMs = 1_000L, confirmedGone = false))
        assertEquals(SpatialPortUiStatus.Live("Vite"), SpatialPortPreviewModel.resolvePortUiStatus("m-1", 5173, listed, staleProbeGone))
        val confirmedGone = mapOf("m-1:5173" to SpatialPortPresenceEntry(listening = false, checkedAtMs = 1_000L, confirmedGone = true))
        assertEquals(
            SpatialPortUiStatus.Gone,
            SpatialPortPreviewModel.resolvePortUiStatus("m-1", 5173, listed, confirmedGone, nowMs = 10_000L),
        )
        assertEquals(
            SpatialPortUiStatus.Live("Vite"),
            SpatialPortPreviewModel.resolvePortUiStatus("m-1", 5173, listed, confirmedGone, nowMs = 40_000L),
        )

        // Bounded LRU presence cache respects maxEntries & prunes expired entries (P2-08).
        var cache = emptyMap<String, SpatialPortPresenceEntry>()
        for (i in 1..600) {
            cache = SpatialPortPreviewModel.putBoundedPresence(
                existing = cache,
                key = "m-1:$i",
                entry = SpatialPortPresenceEntry(listening = true, checkedAtMs = 100_000L + i),
                nowMs = 100_600L,
                maxEntries = SpatialPortPreviewModel.PRESENCE_CACHE_MAX_ENTRIES,
            )
        }
        assertEquals(SpatialPortPreviewModel.PRESENCE_CACHE_MAX_ENTRIES, cache.size)
        assertFalse("m-1:1" in cache)
        assertTrue("m-1:600" in cache)
    }

    @Test
    fun discoveredPortsDeduplicatePreferTitleAndSkipArchivedSessions() {
        val activeNoTitle = Session(
            sessionId = "s-1",
            machineId = "m-1",
            title = "A1",
            ports = listOf(ListeningPort(port = 5173, title = null), ListeningPort(port = 8000, title = "API")),
        )
        val activeTitled = Session(
            sessionId = "s-2",
            machineId = "m-1",
            title = "A2",
            ports = listOf(ListeningPort(port = 5173, title = "Dashboard")),
        )
        val archived = Session(
            sessionId = "s-3",
            machineId = "m-1",
            title = "A3",
            archived = true,
            ports = listOf(ListeningPort(port = 9999, title = "Old")),
        )
        val discovered = SpatialPortPreviewModel.discoveredPortsForMachine("m-1", listOf(activeNoTitle, activeTitled, archived))
        assertEquals(listOf(5173, 8000), discovered.map { it.port })
        assertEquals("Dashboard", discovered.first { it.port == 5173 }.title)

        // Single-pass grouped projection matches per-machine discovery and skips archived sessions (P1-R3-08).
        val m2Session = Session(
            sessionId = "s-4",
            machineId = "m-2",
            title = "M2",
            ports = listOf(ListeningPort(port = 3000, title = "Web")),
        )
        val grouped = SpatialPortPreviewModel.discoveredPortsByMachine(listOf(activeNoTitle, activeTitled, archived, m2Session))
        assertEquals(setOf("m-1", "m-2"), grouped.keys)
        assertEquals(listOf(5173, 8000), grouped["m-1"]?.map { it.port })
        assertEquals("Dashboard", grouped["m-1"]?.first { it.port == 5173 }?.title)
        assertEquals(listOf(3000), grouped["m-2"]?.map { it.port })
    }

    @Test
    fun concurrentOpenAndProbeDuringTeardownDrainsBothAndClosesOnceOffLock(): Unit = runBlocking {
        val dispatcher = StandardTestDispatcher()
        val runtime = SpatialHubRuntime()
        synchronized(runtime.hubStorageLock) {
            runtime.lifecycleGen = 4L
            runtime.hubCoroutineScope = CoroutineScope(SupervisorJob() + dispatcher)
        }
        val state = MutableStateFlow(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("https://hub.example.test", "hub-1", ConnectionState.Online),
                machines = listOf(testMachine("m-1", name = "Mac Studio", online = true)),
            ),
        )
        val openEntered = CompletableDeferred<Unit>()
        val openRelease = CompletableDeferred<Unit>()
        val probeEntered = CompletableDeferred<Unit>()
        val probeRelease = CompletableDeferred<Unit>()
        val closeDispatched = AtomicInteger(0)
        val wire = FakePortWire().apply {
            openHandler = {
                openEntered.complete(Unit)
                withContext(NonCancellable) { openRelease.await() }
                "http://127.0.0.1:44444/"
            }
            probeHandler = { _, _ ->
                probeEntered.complete(Unit)
                withContext(NonCancellable) { probeRelease.await() }
                PortProbe(listening = true, title = "Ready")
            }
        }
        val coordinator = SpatialPortPreviewCoordinator(
            runtime = runtime,
            state = state,
            ioDispatcher = dispatcher,
            demoStringsProvider = ::testDemoStrings,
        ).apply {
            wireOverride = wire
            closeDispatcherForTest = { closeable ->
                assertFalse("closeAsync must run off hubStorageLock", Thread.holdsLock(runtime.hubStorageLock))
                closeDispatched.incrementAndGet()
                closeable.close()
            }
        }

        // Launch BOTH open() and probe() simultaneously before tearing down!
        coordinator.openPortPreview("m-1", 5173, expectedHubGen = 4L)
        coordinator.probePort("m-1", 8000, force = true, expectedHubGen = 4L)
        dispatcher.scheduler.runCurrent()
        openEntered.await()
        probeEntered.await()

        val immediate = synchronized(runtime.hubStorageLock) {
            coordinator.takeCloseableForTeardownLocked()
        }
        assertNull(immediate)
        assertEquals(0, wire.closeCount.get())

        // Finishing open() alone MUST NOT close wire while probe() is still active!
        openRelease.complete(Unit)
        dispatcher.scheduler.runCurrent()
        assertEquals(0, wire.closeCount.get())

        // Finishing probe() drains activeOps to 0 and closes wire ONCE off-lock!
        probeRelease.complete(Unit)
        dispatcher.scheduler.advanceUntilIdle()
        assertEquals(1, closeDispatched.get())
        assertEquals(1, wire.closeCount.get())
        assertNull(state.value.portPreview.activePreview)

        // Immediate idle teardown returns non-null Closeable and closes once off-lock (restored P1-R3-07).
        val idleWire = FakePortWire()
        coordinator.wireOverride = idleWire
        coordinator.openPortPreview("m-1", 3000, expectedHubGen = 4L)
        dispatcher.scheduler.advanceUntilIdle()
        val idleCloseable = synchronized(runtime.hubStorageLock) {
            coordinator.takeCloseableForTeardownLocked()
        }
        assertNotNull(idleCloseable)
        assertEquals(0, idleWire.closeCount.get())
        coordinator.closeAsync(idleCloseable)
        assertEquals(1, idleWire.closeCount.get())

        runtime.hubCoroutineScope?.cancel()
    }

    @Test
    fun rapidPreviewReplacementInvalidLocalUrlProbeTtlAndPresenceOrdering(): Unit = runBlocking {
        val dispatcher = StandardTestDispatcher()
        val runtime = SpatialHubRuntime()
        synchronized(runtime.hubStorageLock) {
            runtime.lifecycleGen = 6L
            runtime.hubCoroutineScope = CoroutineScope(SupervisorJob() + dispatcher)
        }
        var now = 500_000L
        val state = MutableStateFlow(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("https://hub.example.test", "hub-1", ConnectionState.Online),
                machines = listOf(testMachine("m-1", name = "Mac Studio", online = true)),
            ),
        )
        val firstOpenGate = CompletableDeferred<Unit>()
        val slowProbeGate = CompletableDeferred<Unit>()
        val wire = FakePortWire().apply {
            openHandler = { call ->
                when (call.port) {
                    3000 -> {
                        firstOpenGate.await()
                        "http://127.0.0.1:43000/"
                    }
                    4000 -> "https://evil.example.test:44000/" // Invalid non-loopback URL!
                    5173 -> throw PortGone(5173)
                    else -> "http://127.0.0.1:45000/"
                }
            }
            probeHandler = { _, port ->
                if (port == 5173) {
                    slowProbeGate.await()
                    PortProbe(listening = true, title = "Stale Live")
                } else {
                    PortProbe(listening = true, title = "API")
                }
            }
        }
        val coordinator = SpatialPortPreviewCoordinator(
            runtime = runtime,
            state = state,
            ioDispatcher = dispatcher,
            demoStringsProvider = ::testDemoStrings,
        ).apply {
            wireOverride = wire
            clock = { now }
            closeDispatcherForTest = { it.close() }
        }

        // 1. Rapid replacement of an in-flight preview drops first open (restored P1-08 #4).
        coordinator.openPortPreview("m-1", 3000, expectedHubGen = 6L)
        dispatcher.scheduler.runCurrent()
        coordinator.openPortPreview("m-1", 8080, expectedHubGen = 6L)
        firstOpenGate.complete(Unit)
        dispatcher.scheduler.advanceUntilIdle()
        assertEquals(8080, state.value.portPreview.activePreview?.remotePort)
        assertEquals("http://127.0.0.1:45000/", state.value.portPreview.activePreview?.localUrl)

        // 2. Invalid non-loopback returned URL is rejected fail-closed (restored P1-08 #5).
        coordinator.openPortPreview("m-1", 4000, expectedHubGen = 6L)
        dispatcher.scheduler.advanceUntilIdle()
        assertNull(state.value.portPreview.activePreview?.localUrl)
        assertEquals(SpatialPortPreviewErrorKind.Failed, state.value.portPreview.activePreview?.errorKind)

        // 3. Probe TTL caches fresh result and force=true bypasses TTL (restored P1-08 #6).
        coordinator.probePort("m-1", 9000, force = false, expectedHubGen = 6L)
        dispatcher.scheduler.advanceUntilIdle()
        assertEquals(1, wire.probeCalls.count { it.second == 9000 })
        coordinator.probePort("m-1", 9000, force = false, expectedHubGen = 6L)
        dispatcher.scheduler.advanceUntilIdle()
        assertEquals(1, wire.probeCalls.count { it.second == 9000 })
        coordinator.probePort("m-1", 9000, force = true, expectedHubGen = 6L)
        dispatcher.scheduler.advanceUntilIdle()
        assertEquals(2, wire.probeCalls.count { it.second == 9000 })
        now += SpatialPortPreviewModel.PRESENCE_LIVE_TTL_MS + 1_000L
        coordinator.probePort("m-1", 9000, force = false, expectedHubGen = 6L)
        dispatcher.scheduler.advanceUntilIdle()
        assertEquals(3, wire.probeCalls.count { it.second == 9000 })

        // 4. Slower earlier probe CANNOT overwrite a later confirmedGone open result OR publish stale feedback (P2-08, P2-R3-01)!
        coordinator.probePort("m-1", 5173, force = true, recordMachineFeedback = true, expectedHubGen = 6L)
        dispatcher.scheduler.runCurrent()
        coordinator.openPortPreview("m-1", 5173, forceOpen = true, expectedHubGen = 6L)
        dispatcher.scheduler.advanceUntilIdle()
        assertTrue(state.value.portPreview.presenceByKey["m-1:5173"]?.confirmedGone == true)

        slowProbeGate.complete(Unit)
        dispatcher.scheduler.advanceUntilIdle()
        val finalPresence = state.value.portPreview.presenceByKey["m-1:5173"]
        assertNotNull(finalPresence)
        assertFalse(finalPresence!!.listening)
        assertTrue(finalPresence.confirmedGone)
        assertNull(state.value.portPreview.probeFeedbackByMachine["m-1"])

        // 5. presenceVersionByKey stays strictly bounded when >500 distinct ports are probed (P2-R3-01).
        for (p in 10001..10550) {
            coordinator.probePort("m-1", p, force = true, expectedHubGen = 6L)
            dispatcher.scheduler.advanceUntilIdle()
        }
        assertTrue(state.value.portPreview.presenceByKey.size <= SpatialPortPreviewModel.PRESENCE_CACHE_MAX_ENTRIES)
        assertTrue(coordinator.presenceVersionCountForTest() <= SpatialPortPreviewModel.PRESENCE_CACHE_MAX_ENTRIES + 2)

        runtime.hubCoroutineScope?.cancel()
    }

    @Test
    fun offlineSnapshotsIdempotentMissingMachineRejectedLocalRejectCleansPreviewAndForcedRecheck(): Unit = runBlocking {
        val dispatcher = StandardTestDispatcher()
        val runtime = SpatialHubRuntime()
        synchronized(runtime.hubStorageLock) {
            runtime.lifecycleGen = 8L
            runtime.hubCoroutineScope = CoroutineScope(SupervisorJob() + dispatcher)
        }
        val m1Online = testMachine("m-1", name = "Mac Studio", online = true)
        val m1Offline = testMachine("m-1", name = "Mac Studio", online = false)
        val mPending = testMachine("m-pend", name = "Pending Box", online = true, trust = "pending")
        val state = MutableStateFlow(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("https://hub.example.test", "hub-1", ConnectionState.Online),
                hubFeatures = setOf(MachinesAddFeature, MachineTrustFeature),
                machines = listOf(m1Online, mPending),
                sessions = listOf(
                    Session(
                        sessionId = "s-1",
                        machineId = "m-1",
                        title = "Dev",
                        ports = listOf(ListeningPort(port = 5173, title = "Vite")),
                    ),
                ),
            ),
        )
        val portWire = FakePortWire().apply {
            openHandler = { call ->
                if (!call.listed) throw PortGone(call.port)
                "http://127.0.0.1:45173${call.path}"
            }
        }
        val portCoordinator = SpatialPortPreviewCoordinator(
            runtime = runtime,
            state = state,
            ioDispatcher = dispatcher,
            demoStringsProvider = ::testDemoStrings,
        ).apply {
            wireOverride = portWire
            closeDispatcherForTest = { it.close() }
        }
        val pairingWire = FakePairingWire()
        val pairingCoordinator = SpatialComputerPairingCoordinator(
            runtime = runtime,
            state = state,
            ioDispatcher = dispatcher,
            onLocalMachinesMutatedLocked = { nextMachines ->
                portCoordinator.onMachinesUpdatedLocked(nextMachines)
            },
        ).apply {
            wireOverride = pairingWire
            autoLoopEnabled = false
        }

        // 1. Missing machine is rejected cleanly by open and probe (P1-06).
        portCoordinator.openPortPreview("m-missing", 3000, expectedHubGen = 8L)
        portCoordinator.probePort("m-missing", 3000, force = true, expectedHubGen = 8L)
        dispatcher.scheduler.advanceUntilIdle()
        assertNull(state.value.portPreview.activePreview)
        assertTrue(portWire.openCalls.isEmpty())
        assertTrue(portWire.probeCalls.isEmpty())

        // 2. Listed-port WebView error triggers ONE forced open (listed=false) -> PortGone + confirmedGone (P2-10).
        portCoordinator.openPortPreview("m-1", 5173, path = "/dash", listed = true, expectedHubGen = 8L)
        dispatcher.scheduler.advanceUntilIdle()
        val focusSeqAfterOpen = state.value.portPreview.focusRequestSeq
        val token = state.value.portPreview.activePreview!!.previewToken
        portCoordinator.reportActivePreviewWebError(token, "ERR_CONNECTION_REFUSED", expectedHubGen = 8L)
        dispatcher.scheduler.advanceUntilIdle()
        assertEquals(2, portWire.openCalls.size)
        assertFalse(portWire.openCalls.last().listed)
        assertEquals(SpatialPortPreviewErrorKind.PortGone, state.value.portPreview.activePreview?.errorKind)
        assertTrue(state.value.portPreview.presenceByKey["m-1:5173"]?.confirmedGone == true)
        assertEquals(focusSeqAfterOpen, state.value.portPreview.focusRequestSeq)

        // 3. Repeated offline snapshots transition ONCE without re-bumping previewToken or focusRequestSeq (P2-06).
        state.value = state.value.copy(machines = listOf(m1Offline, mPending))
        synchronized(runtime.hubStorageLock) {
            portCoordinator.onMachinesUpdatedLocked(listOf(m1Offline, mPending))
        }
        val tokenAfterOffline = state.value.portPreview.activePreview!!.previewToken
        assertEquals(SpatialPortPreviewErrorKind.MachineOffline, state.value.portPreview.activePreview?.errorKind)
        assertEquals(focusSeqAfterOpen, state.value.portPreview.focusRequestSeq)
        synchronized(runtime.hubStorageLock) {
            portCoordinator.onMachinesUpdatedLocked(listOf(m1Offline, mPending))
            portCoordinator.onMachinesUpdatedLocked(listOf(m1Offline, mPending))
        }
        assertEquals(tokenAfterOffline, state.value.portPreview.activePreview!!.previewToken)
        assertEquals(focusSeqAfterOpen, state.value.portPreview.focusRequestSeq)
        // Reload while offline refuses to clear MachineOffline.
        portCoordinator.reloadActivePreview(expectedHubGen = 8L)
        dispatcher.scheduler.advanceUntilIdle()
        assertEquals(SpatialPortPreviewErrorKind.MachineOffline, state.value.portPreview.activePreview?.errorKind)

        // 4. P1-01 & P1-06: Online pending computers refuse new opens/probes with zero wire calls, AND
        // local machine rejection funnels through onLocalMachinesMutatedLocked to clear any pre-existing preview!
        portWire.openCalls.clear()
        portWire.probeCalls.clear()
        portCoordinator.openPortPreview("m-pend", 6000, listed = true, expectedHubGen = 8L)
        portCoordinator.probePort("m-pend", 6000, force = true, expectedHubGen = 8L)
        dispatcher.scheduler.advanceUntilIdle()
        assertTrue("P1-01: Online pending computer must produce zero open wire calls", portWire.openCalls.isEmpty())
        assertTrue("P1-01: Online pending computer must produce zero probe wire calls", portWire.probeCalls.isEmpty())
        // Seed a pre-existing preview explicitly on m-pend (e.g. before trust transition) to verify rejection cleanup!
        state.value = state.value.copy(
            portPreview = state.value.portPreview.copy(
                activePreview = persona.spacepro.state.SpatialActivePortPreview(
                    previewToken = 99L,
                    machineId = "m-pend",
                    machineName = "Pending",
                    remotePort = 6000,
                    path = "/",
                    localUrl = "http://127.0.0.1:46000/",
                    localPort = 46000,
                ),
            ),
        )
        assertEquals("m-pend", state.value.portPreview.activePreview?.machineId)

        pairingCoordinator.answerInlinePending("m-pend", confirm = false, expectedHubGen = 8L)
        dispatcher.scheduler.advanceUntilIdle()
        assertNull(state.value.portPreview.activePreview)

        // 5. P2-08 & P1-R3-07: Deterministically drain prior closes and require openEntered BEFORE going offline!
        withTimeout(5_000L) { portCoordinator.awaitPendingClosesForTest() }
        val m2Online = testMachine("m-2", name = "Dev Box", online = true)
        val m2Offline = testMachine("m-2", name = "Dev Box", online = false)
        state.value = state.value.copy(machines = listOf(m2Online))
        val inFlightOpenEntered = CompletableDeferred<Unit>()
        val inFlightOpenGate = CompletableDeferred<Unit>()
        val inFlightProbeGate = CompletableDeferred<Unit>()
        portWire.openHandler = {
            inFlightOpenEntered.complete(Unit)
            withContext(NonCancellable) { inFlightOpenGate.await() }
            "http://127.0.0.1:47000/"
        }
        portWire.probeHandler = { _, _ ->
            withContext(NonCancellable) { inFlightProbeGate.await() }
            PortProbe(listening = true, title = "Late Probe")
        }
        portCoordinator.openPortPreview("m-2", 7000, expectedHubGen = 8L)
        dispatcher.scheduler.runCurrent()
        withTimeout(5_000L) { inFlightOpenEntered.await() }
        assertTrue(state.value.portPreview.activePreview?.loading == true)
        state.value = state.value.copy(machines = listOf(m2Offline))
        synchronized(runtime.hubStorageLock) {
            portCoordinator.onMachinesUpdatedLocked(listOf(m2Offline))
        }
        assertEquals(SpatialPortPreviewErrorKind.MachineOffline, state.value.portPreview.activePreview?.errorKind)
        inFlightOpenGate.complete(Unit)
        dispatcher.scheduler.advanceUntilIdle()
        assertNull(state.value.portPreview.activePreview?.localUrl)
        assertEquals(SpatialPortPreviewErrorKind.MachineOffline, state.value.portPreview.activePreview?.errorKind)

        // 6. Machine removed DURING an outstanding probe clears probingKeys & drops late presence (restored P1-R3-07).
        state.value = state.value.copy(machines = listOf(m2Online))
        portCoordinator.probePort("m-2", 7001, force = true, expectedHubGen = 8L)
        dispatcher.scheduler.runCurrent()
        assertTrue("m-2:7001" in state.value.portPreview.probingKeys)
        state.value = state.value.copy(machines = emptyList())
        synchronized(runtime.hubStorageLock) {
            portCoordinator.onMachinesUpdatedLocked(emptyList())
        }
        assertFalse("m-2:7001" in state.value.portPreview.probingKeys)
        inFlightProbeGate.complete(Unit)
        dispatcher.scheduler.advanceUntilIdle()
        assertNull(state.value.portPreview.presenceByKey["m-2:7001"])

        runtime.hubCoroutineScope?.cancel()
    }

    @Test
    fun queuedRelinkCancelOnlineJoinMismatchAndPollNegativeSupersessionAndDemoManagementRemove(): Unit = runBlocking {
        val dispatcher = StandardTestDispatcher()
        val runtime = SpatialHubRuntime()
        synchronized(runtime.hubStorageLock) {
            runtime.lifecycleGen = 21L
            runtime.hubCoroutineScope = CoroutineScope(SupervisorJob() + dispatcher)
            runtime.attachedMachinesWorkbenches.add(1L)
        }
        val mA = testMachine("m-a", name = "Box A", online = false, trust = "pending", errorCode = "never_connected")
        val mB = testMachine("m-b", name = "Box B", online = false, trust = "pending", errorCode = "never_connected")
        val state = MutableStateFlow(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("https://hub.example.test", "hub-1", ConnectionState.Online),
                activeWebDestination = HubWebDestination.Machines,
                hubFeatures = setOf(MachinesAddFeature, MachineTrustFeature),
                machines = listOf(mA, mB),
            ),
        )
        val bGate = CompletableDeferred<Unit>()
        val wire = FakePairingWire().apply {
            againHandler = { id ->
                if (id == "m-b") {
                    withContext(NonCancellable) { bGate.await() }
                }
                ComputerCode(
                    machine = id,
                    name = id,
                    pairUrl = "https://hub.example.test/pair/$id",
                    expiresAt = 2_000_000L,
                    added = false,
                )
            }
        }
        val pairingCoordinator = SpatialComputerPairingCoordinator(runtime, state, ioDispatcher = dispatcher).apply {
            wireOverride = wire
            autoLoopEnabled = false
            clock = { 1_000_000L }
        }

        // 1. P1-R3-02 & P1-R4-07: Queue relink A (do NOT runCurrent yet!) and immediately replace panel with B ->
        // A MUST be unlocked immediately (proved by admitting and executing a subsequent reject on A!),
        // and removing A MUST NOT cancel B's request!
        pairingCoordinator.openConfirmPanel("m-a", expectedHubGen = 21L)
        pairingCoordinator.requestNewLink("m-a", state.value.computerPairing.sessionToken, expectedHubGen = 21L)
        pairingCoordinator.openConfirmPanel("m-b", expectedHubGen = 21L)
        assertNull(state.value.computerPairing.relinkingMachineId)
        // Prove m-a is genuinely unlocked by admitting an inline reject on m-a!
        pairingCoordinator.answerInlinePending("m-a", confirm = false, expectedHubGen = 21L)
        dispatcher.scheduler.runCurrent()
        assertTrue("m-a" in wire.rejectCalls)

        // Re-seed m-a alongside m-b and verify removing m-a does NOT cancel B's in-flight relink!
        state.value = state.value.copy(machines = listOf(mA, mB))
        pairingCoordinator.requestNewLink("m-b", state.value.computerPairing.sessionToken, expectedHubGen = 21L)
        dispatcher.scheduler.runCurrent()
        state.value = state.value.copy(machines = listOf(mB))
        synchronized(runtime.hubStorageLock) {
            pairingCoordinator.onMachinesUpdatedLocked(listOf(mB))
        }
        bGate.complete(Unit)
        dispatcher.scheduler.advanceUntilIdle()
        assertEquals("m-b", state.value.computerPairing.code?.machine)

        // 2. P1-R4-02 & P1-R4-07: Isolated execution-time relink revalidation WITHOUT calling onMachinesUpdatedLocked
        // (so the lazy coroutine is NOT cancelled by reconciliation; execution-time check itself aborts again()!).
        val mC = testMachine("m-c", name = "Box C", online = false, trust = "pending", errorCode = "never_connected")
        state.value = state.value.copy(machines = listOf(mC))
        pairingCoordinator.openConfirmPanel("m-c", expectedHubGen = 21L)
        val againCountBeforeExecOnline = wire.againCalls.size
        pairingCoordinator.requestNewLink("m-c", state.value.computerPairing.sessionToken, expectedHubGen = 21L)
        // Mutate state directly without calling onMachinesUpdatedLocked -> coroutine runs and execution guard aborts!
        val mCOnline = mC.copy(online = true, errorCode = null)
        state.value = state.value.copy(machines = listOf(mCOnline))
        dispatcher.scheduler.advanceUntilIdle()
        assertEquals(againCountBeforeExecOnline, wire.againCalls.size)

        // P1-R4-02: Transition from errorCode="never_connected" to errorCode=null cancels in-flight relink AND
        // blocks Expired relink on a listed machine!
        val mCNullErr = mC.copy(errorCode = null)
        val nullErrAgainGate = CompletableDeferred<Unit>()
        wire.againHandler = { id ->
            withContext(NonCancellable) { nullErrAgainGate.await() }
            ComputerCode(
                machine = id,
                name = "Box C",
                pairUrl = "https://hub.example.test/pair/c-late",
                expiresAt = 2_000_000L,
                added = false,
            )
        }
        state.value = state.value.copy(machines = listOf(mC))
        pairingCoordinator.openConfirmPanel("m-c", expectedHubGen = 21L)
        pairingCoordinator.requestNewLink("m-c", state.value.computerPairing.sessionToken, expectedHubGen = 21L)
        dispatcher.scheduler.runCurrent()
        state.value = state.value.copy(machines = listOf(mCNullErr))
        synchronized(runtime.hubStorageLock) {
            pairingCoordinator.onMachinesUpdatedLocked(listOf(mCNullErr))
        }
        nullErrAgainGate.complete(Unit)
        dispatcher.scheduler.advanceUntilIdle()
        assertNull(state.value.computerPairing.code)
        assertNull(state.value.computerPairing.relinkingMachineId)
        assertFalse(
            SpatialComputerPairingModel.canRelinkTarget(
                workspaceMode = state.value.workspaceMode,
                hubFeatures = state.value.hubFeatures,
                state = state.value.computerPairing,
                machine = mCNullErr,
                stage = SpatialComputerPairingStage.Expired,
            ),
        )

        // 3. P1-R3-03: Mismatched wireCode.machine from again() is rejected fail-closed!
        state.value = state.value.copy(machines = listOf(mC))
        wire.againHandler = {
            ComputerCode(
                machine = "m-wrong-id",
                name = "Wrong",
                pairUrl = "https://hub.example.test/pair/wrong",
                expiresAt = 2_000_000L,
                added = false,
            )
        }
        pairingCoordinator.openConfirmPanel("m-c", expectedHubGen = 21L)
        pairingCoordinator.requestNewLink("m-c", state.value.computerPairing.sessionToken, expectedHubGen = 21L)
        dispatcher.scheduler.advanceUntilIdle()
        assertNull(state.value.computerPairing.code)
        assertEquals(SpatialComputerPairingErrorKind.Failed, state.value.computerPairing.errorKind)

        // 4. P1-R3-04: Newer accepted poll reporting offline supersedes older global online row across panel & inline!
        state.value = state.value.copy(machines = listOf(mCOnline))
        pairingCoordinator.openConfirmPanel("m-c", expectedHubGen = 21L)
        wire.machinesHandler = { listOf(mCOnline.copy(online = false)) }
        pairingCoordinator.pollMachinesOnce(expectedHubGen = 21L)
        dispatcher.scheduler.advanceUntilIdle()
        assertFalse(state.value.machines.first { it.id == "m-c" }.online)
        assertEquals(
            SpatialComputerPairingStage.Offline,
            SpatialComputerPairingModel.stage(state.value.computerPairing, state.value.machines),
        )
        pairingCoordinator.answerPanel(
            confirm = true,
            expectedMachineId = "m-c",
            expectedSessionToken = state.value.computerPairing.sessionToken,
            expectedHubGen = 21L,
        )
        pairingCoordinator.answerInlinePending("m-c", confirm = true, expectedHubGen = 21L)
        dispatcher.scheduler.advanceUntilIdle()
        assertTrue(wire.confirmCalls.isEmpty())

        // Pure model resolveMachine honors negative polledMachines observation over older listed online row.
        val negState = SpatialComputerPairingState(
            panelOpen = true,
            confirmingMachineId = "m-c",
            polledMachines = listOf(mCOnline.copy(online = false)),
        )
        assertFalse(SpatialComputerPairingModel.resolveMachine(negState, listOf(mCOnline))!!.online)

        // 5. P1-R3-06, P1-R4-07 & P2-R5-08: Ordinary Machine Management Demo Remove clears active port preview,
        // selectedMachineFilterId, AND active pairing waiting loop + inline card error (proving pairing reconciliation
        // actually ran rather than relying on empty-roster stage derivation!).
        val demoRuntime = SpatialHubRuntime().apply {
            synchronized(hubStorageLock) {
                hubCoroutineScope = CoroutineScope(SupervisorJob() + dispatcher)
                attachedMachinesWorkbenches.add(1L)
            }
        }
        val demoBox1 = testMachine("demo-keep", name = "Keep Studio", online = true)
        val demoBox2 = testMachine("demo-rm", name = "Removable Laptop", online = true, trust = "pending")
        val demoState = MutableStateFlow(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Demo,
                activeWebDestination = HubWebDestination.Machines,
                selectedMachineFilterId = "demo-rm",
                machines = listOf(demoBox1, demoBox2),
            ),
        )
        val demoPortCoord = SpatialPortPreviewCoordinator(
            runtime = demoRuntime,
            state = demoState,
            demoStringsProvider = ::testDemoStrings,
        )
        val demoPairCoord = SpatialComputerPairingCoordinator(
            runtime = demoRuntime,
            state = demoState,
            ioDispatcher = dispatcher,
            onPrepareLocalMachinesReconcileLocked = { _, nextMachines ->
                demoPortCoord.prepareMachinesReconcileLocked(nextMachines)
            },
        ).apply { autoLoopEnabled = true }
        val demoMgmtCoord = SpatialMachineManagementCoordinator(
            hubStorageLock = demoRuntime.hubStorageLock,
            state = demoState,
            defaultScope = CoroutineScope(SupervisorJob() + dispatcher),
            currentGenLocked = { demoRuntime.lifecycleGen },
            activeScopeLocked = { null },
            activeLiveConnectionLocked = { null },
            activeDemoHubLocked = { null },
            onReconcileMachinesLocked = demoRuntime::reconcileMachinesForRemoteScreenLocked,
            onPrepareLocalMachinesReconcileLocked = { _, nextMachines ->
                val pairApply = demoPairCoord.prepareMachinesReconcileLocked(nextMachines)
                val portApply = demoPortCoord.prepareMachinesReconcileLocked(nextMachines)
                val combined: (SpatialUiState) -> SpatialUiState = { st -> portApply(pairApply(st)) }
                combined
            },
        )
        // Seed a pre-existing preview on demo-rm to verify Demo removal tears down both preview and pairing loop!
        demoState.value = demoState.value.copy(
            portPreview = demoState.value.portPreview.copy(
                activePreview = persona.spacepro.state.SpatialActivePortPreview(
                    previewToken = 55L,
                    machineId = "demo-rm",
                    machineName = "Demo Remove",
                    remotePort = 5173,
                    path = "/",
                    isDemoPreview = true,
                ),
            ),
        )
        demoPairCoord.openConfirmPanel("demo-rm")
        assertEquals("demo-rm", demoState.value.portPreview.activePreview?.machineId)
        assertTrue(
            "Waiting loop must be active before Demo removal so cancellation proves pairing reconcile ran",
            demoPairCoord.isWaitingLoopActiveForTest(),
        )
        assertEquals(
            SpatialComputerPairingStage.Joined,
            SpatialComputerPairingModel.stage(demoState.value.computerPairing, demoState.value.machines),
        )
        demoMgmtCoord.openRemoveConfirm("demo-rm")
        val confirmToken = demoState.value.machineManagement.removePrompt!!.confirmToken
        demoMgmtCoord.confirmRemove(machineId = "demo-rm", expectedConfirmToken = confirmToken)
        assertFalse(demoState.value.machines.any { it.id == "demo-rm" })
        assertNull(demoState.value.selectedMachineFilterId)
        assertNull(demoState.value.portPreview.activePreview)
        assertFalse(
            "Demo removal must stop the pairing waiting loop via pairing reconciliation",
            demoPairCoord.isWaitingLoopActiveForTest(),
        )
        assertEquals(
            SpatialComputerPairingStage.Unavailable,
            SpatialComputerPairingModel.stage(demoState.value.computerPairing, demoState.value.machines),
        )
        demoRuntime.hubCoroutineScope?.cancel()

        runtime.hubCoroutineScope?.cancel()
    }

    @Test
    fun socketHelloDropFencesRosterAndPollsAuthoritativeCommitHookDuplicateIdsAndConfirmedOfflineStage(): Unit = runBlocking {
        val dispatcher = StandardTestDispatcher()
        val runtime = SpatialHubRuntime()
        synchronized(runtime.hubStorageLock) {
            runtime.lifecycleGen = 30L
            runtime.hubCoroutineScope = CoroutineScope(SupervisorJob() + dispatcher)
            runtime.attachedMachinesWorkbenches.add(1L)
        }
        var currentSocketGen: Long? = 1L
        val m1 = testMachine("m-1", name = "Studio", online = false, trust = "pending", errorCode = "never_connected")
        val state = MutableStateFlow(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("https://hub.example.test", "hub-1", ConnectionState.Online),
                activeWebDestination = HubWebDestination.Machines,
                hubFeatures = setOf(MachinesAddFeature, MachineTrustFeature),
                machines = listOf(m1),
            ),
        )
        val builtIn = HubManager(id = ManagerRoster.ASSISTANT_MANAGER, name = "Main", online = true, isDefault = true)
        val roster = ManagerRoster(managers = listOf(builtIn), defaultId = ManagerRoster.ASSISTANT_MANAGER)
        val pollGate = CompletableDeferred<Unit>()
        val pollCommits = mutableListOf<Triple<Long, Long?, Long>>()
        val wire = FakePairingWire().apply {
            rosterHandler = { roster }
            machinesHandler = {
                withContext(NonCancellable) { pollGate.await() }
                listOf(m1.copy(online = false, trust = null, errorCode = null))
            }
        }
        val pairingCoordinator = SpatialComputerPairingCoordinator(
            runtime = runtime,
            state = state,
            ioDispatcher = dispatcher,
            onAuthoritativePollMachinesLocked = { hubGen, machines, sourceSocketGen, startRosterSeq ->
                pollCommits += Triple(hubGen, sourceSocketGen, startRosterSeq)
                runtime.machinesRosterAuthoritySeq += 1L
                val pairApply = synchronized(runtime.hubStorageLock) {
                    // Atomically reconcile machines + Remote Screen + pairing in a single update.
                    { st: SpatialUiState -> runtime.reconcileMachinesForRemoteScreenLocked(st, machines) }
                }
                state.value = pairApply(state.value)
            },
        ).apply {
            wireOverride = wire
            liveSocketGenerationOverrideForTest = { currentSocketGen }
            autoLoopEnabled = false
            clock = { 1_000_000L }
        }
        val portCoordinator = SpatialPortPreviewCoordinator(
            runtime = runtime,
            state = state,
            ioDispatcher = dispatcher,
            demoStringsProvider = ::testDemoStrings,
        ).apply {
            wireOverride = FakePortWire()
            closeDispatcherForTest = { it.close() }
        }

        // 1. P1-R4-01: Roster loads on socket gen 1 -> hello drops during grace period (workspaceMode STILL Online!) ->
        // roster authority invalidated immediately and submitAdd MUST be blocked!
        pairingCoordinator.openAddPanel(expectedHubGen = 30L)
        dispatcher.scheduler.advanceUntilIdle()
        assertEquals(SpatialRosterLoadState.Ready, state.value.computerPairing.rosterLoadState)
        currentSocketGen = null
        synchronized(runtime.hubStorageLock) {
            pairingCoordinator.onSocketHelloChangedLocked(hubGen = 30L, connection = null, socketGen = null)
        }
        assertEquals(SpatialRosterLoadState.Failed, state.value.computerPairing.rosterLoadState)
        pairingCoordinator.updateNameDraft("Grace Box", expectedHubGen = 30L)
        pairingCoordinator.submitAdd(expectedSessionToken = state.value.computerPairing.sessionToken, expectedHubGen = 30L)
        dispatcher.scheduler.advanceUntilIdle()
        assertTrue(wire.addCalls.isEmpty())

        // 2. P1-R4-03: Pre-disconnect poll from socket gen 2 is rejected after socket replacement to gen 3!
        currentSocketGen = 2L
        synchronized(runtime.hubStorageLock) {
            pairingCoordinator.onSocketHelloChangedLocked(hubGen = 30L, connection = null, socketGen = 2L)
        }
        dispatcher.scheduler.advanceUntilIdle()
        pairingCoordinator.openConfirmPanel("m-1", expectedHubGen = 30L)
        pairingCoordinator.pollMachinesOnce(expectedHubGen = 30L)
        dispatcher.scheduler.runCurrent()

        currentSocketGen = 3L
        synchronized(runtime.hubStorageLock) {
            pairingCoordinator.onSocketHelloChangedLocked(hubGen = 30L, connection = null, socketGen = 3L)
        }
        pollGate.complete(Unit)
        dispatcher.scheduler.advanceUntilIdle()
        assertTrue("Pre-disconnect poll must not commit after socket replacement", pollCommits.isEmpty())

        // 3. P1-R4-04 & P2-R4-02: Accepted poll on socket gen 3 routes through authoritative commit hook
        // and a confirmed-offline machine with issued code resolves to terminal Connected!
        wire.machinesHandler = { listOf(m1.copy(online = false, trust = null, errorCode = null)) }
        pairingCoordinator.pollMachinesOnce(expectedHubGen = 30L)
        dispatcher.scheduler.advanceUntilIdle()
        assertEquals(1, pollCommits.size)
        assertEquals(3L, pollCommits.single().second)

        val code = SpatialComputerPairingCode(
            machine = "m-1",
            name = "Studio",
            pairUrl = "https://hub.example.test/pair/done",
            expiresAtMs = 1_060_000L,
        )
        val confirmedOffline = testMachine("m-1", name = "Studio", online = false, trust = null)
        val withCode = SpatialComputerPairingState(panelOpen = true, code = code, nowMs = 1_000_000L)
        assertEquals(
            SpatialComputerPairingStage.Connected,
            SpatialComputerPairingModel.stage(withCode, listOf(confirmedOffline)),
        )
        // Even if code expired, a present confirmed-offline machine resolves to Connected (not Expired/Offline).
        assertEquals(
            SpatialComputerPairingStage.Connected,
            SpatialComputerPairingModel.stage(withCode.copy(nowMs = 2_000_000L), listOf(confirmedOffline)),
        )

        // 4. P1-R4-05 & P2-R5-08: Duplicate machine IDs retain FIRST occurrence in BOTH port preview
        // AND live pairing coordinator op reconciliation (not merely the static helper!).
        val dupPendingOnlineFirst = testMachine("m-dup", name = "Dup", online = true, trust = "pending")
        val dupConfirmedOnlineSecond = testMachine("m-dup", name = "Dup", online = true, trust = null)
        val dupOfflineFirst = testMachine("m-dup", name = "Dup", online = false, trust = null)
        val dupOnlineSecond = testMachine("m-dup", name = "Dup", online = true, trust = null)
        state.value = state.value.copy(machines = listOf(dupOnlineSecond))
        portCoordinator.openPortPreview("m-dup", 5173, expectedHubGen = 30L)
        dispatcher.scheduler.advanceUntilIdle()
        assertNotNull(state.value.portPreview.activePreview?.localUrl)
        synchronized(runtime.hubStorageLock) {
            portCoordinator.onMachinesUpdatedLocked(listOf(dupOfflineFirst, dupOnlineSecond))
        }
        assertEquals(SpatialPortPreviewErrorKind.MachineOffline, state.value.portPreview.activePreview?.errorKind)
        assertNull(state.value.portPreview.activePreview?.localUrl)

        // Exercise pairingCoordinator.onMachinesUpdatedLocked with an active gated confirm op on "m-dup":
        val dupConfirmGate = CompletableDeferred<Unit>()
        wire.confirmHandler = { withContext(NonCancellable) { dupConfirmGate.await() } }
        state.value = state.value.copy(machines = listOf(dupPendingOnlineFirst))
        synchronized(runtime.hubStorageLock) {
            pairingCoordinator.onMachinesUpdatedLocked(listOf(dupPendingOnlineFirst), sourceSocketGen = 3L)
        }
        pairingCoordinator.answerInlinePending("m-dup", confirm = true, expectedHubGen = 30L)
        dispatcher.scheduler.runCurrent()
        assertTrue("m-dup" in state.value.computerPairing.activeDecisionByMachine)
        // Deliver [pending, confirmed] -> first occurrence is STILL pending, so confirm op MUST stay active!
        synchronized(runtime.hubStorageLock) {
            pairingCoordinator.onMachinesUpdatedLocked(
                listOf(dupPendingOnlineFirst, dupConfirmedOnlineSecond),
                sourceSocketGen = 3L,
            )
        }
        assertTrue(
            "First-occurrence pending row must keep active confirm op alive despite shadowed confirmed duplicate",
            "m-dup" in state.value.computerPairing.activeDecisionByMachine,
        )
        // Deliver [confirmed, pending] -> first occurrence is now confirmed, so confirm op MUST retire!
        synchronized(runtime.hubStorageLock) {
            pairingCoordinator.onMachinesUpdatedLocked(
                listOf(dupConfirmedOnlineSecond, dupPendingOnlineFirst),
                sourceSocketGen = 3L,
            )
        }
        assertFalse(
            "First-occurrence confirmed row must retire active confirm op despite shadowed pending duplicate",
            "m-dup" in state.value.computerPairing.activeDecisionByMachine,
        )
        dupConfirmGate.complete(Unit)
        dispatcher.scheduler.advanceUntilIdle()

        runtime.hubCoroutineScope?.cancel()
    }

    @OptIn(kotlinx.coroutines.ExperimentalCoroutinesApi::class)
    @Test
    fun round5SocketAuthorityRelinkHistoryInstallingGuardAndPortFeedbackInvariants(): Unit = runBlocking {
        val dispatcher = StandardTestDispatcher()
        val runtime = SpatialHubRuntime()
        synchronized(runtime.hubStorageLock) {
            runtime.lifecycleGen = 40L
            runtime.hubCoroutineScope = CoroutineScope(SupervisorJob() + dispatcher)
            runtime.attachedMachinesWorkbenches.add(1L)
        }
        var currentSocketGen: Long? = 1L
        var nowMs = 1_000_000L
        val mgrA = HubManager(id = "mgr-a", name = "Alpha", online = true, isDefault = true)
        val mgrB = HubManager(id = "mgr-b", name = "Beta", online = true, isDefault = false)
        val mgrInstalling = HubManager(id = "mgr-inst", name = "Gamma", online = false, installing = "preparing")
        val state = MutableStateFlow(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("https://hub.example.test", "hub-1", ConnectionState.Online),
                activeWebDestination = HubWebDestination.Machines,
                hubFeatures = setOf(MachinesAddFeature, MachineTrustFeature),
                machines = emptyList(),
            ),
        )
        val wire = FakePairingWire().apply {
            rosterHandler = { ManagerRoster(managers = listOf(mgrA, mgrB, mgrInstalling), defaultId = "mgr-a") }
        }
        val pairingCoordinator = SpatialComputerPairingCoordinator(
            runtime = runtime,
            state = state,
            ioDispatcher = dispatcher,
        ).apply {
            wireOverride = wire
            liveSocketGenerationOverrideForTest = { currentSocketGen }
            autoLoopEnabled = false
            tickIntervalMs = 1_000L
            clock = { nowMs }
        }

        // 1. P2-R5-05: Installing assistant cannot be selected and is blocked from Add submission!
        pairingCoordinator.openAddPanel(expectedHubGen = 40L)
        dispatcher.scheduler.advanceUntilIdle()
        assertEquals("mgr-a", state.value.computerPairing.selectedManagerId)
        pairingCoordinator.selectManager("mgr-inst", expectedHubGen = 40L)
        assertEquals(
            "selectManager must refuse installing assistant",
            "mgr-a",
            state.value.computerPairing.selectedManagerId,
        )
        // Even if state directly holds an installing assistant ID, submitAdd MUST block with SelectedAssistantInstalling!
        state.value = state.value.copy(
            computerPairing = state.value.computerPairing.copy(selectedManagerId = "mgr-inst"),
        )
        pairingCoordinator.updateNameDraft("Install Guard Box", expectedHubGen = 40L)
        pairingCoordinator.submitAdd(expectedSessionToken = state.value.computerPairing.sessionToken, expectedHubGen = 40L)
        dispatcher.scheduler.advanceUntilIdle()
        assertTrue(wire.addCalls.isEmpty())
        assertEquals(SpatialComputerPairingErrorKind.SelectedAssistantInstalling, state.value.computerPairing.errorKind)

        // 2. P1-R5-01: Queued Add targeting mgr-b on socket gen 1 MUST NOT execute after socket replacement
        // to gen 2 with roster containing only mgr-a!
        pairingCoordinator.selectManager("mgr-b", expectedHubGen = 40L)
        assertEquals("mgr-b", state.value.computerPairing.selectedManagerId)
        pairingCoordinator.submitAdd(expectedSessionToken = state.value.computerPairing.sessionToken, expectedHubGen = 40L)
        // Do NOT advance yet: Add(mgr-b) is queued on gen 1. Replace socket 1 -> null -> 2 with roster [mgrA] only.
        wire.rosterHandler = { ManagerRoster(managers = listOf(mgrA), defaultId = "mgr-a") }
        currentSocketGen = null
        synchronized(runtime.hubStorageLock) {
            pairingCoordinator.onSocketHelloChangedLocked(hubGen = 40L, connection = null, socketGen = null)
        }
        currentSocketGen = 2L
        synchronized(runtime.hubStorageLock) {
            pairingCoordinator.onSocketHelloChangedLocked(hubGen = 40L, connection = null, socketGen = 2L)
        }
        dispatcher.scheduler.advanceUntilIdle()
        assertTrue("Queued Add(mgr-b) from socket gen 1 must never execute on gen 2", wire.addCalls.isEmpty())
        assertEquals("mgr-a", state.value.computerPairing.selectedManagerId)
        assertFalse(state.value.computerPairing.busy)

        // 3. P2-R5-03: Socket loss during online grace period MUST NOT freeze local pairing expiry!
        pairingCoordinator.autoLoopEnabled = true
        wire.addHandler = { name, _, mgr ->
            ComputerCode(
                machine = "m-exp",
                name = name,
                pairUrl = "https://hub.example.test/pair/exp",
                expiresAt = nowMs + 3_000L,
                added = true,
                manager = mgr,
            )
        }
        pairingCoordinator.updateNameDraft("Expire Grace Box", expectedHubGen = 40L)
        pairingCoordinator.submitAdd(expectedSessionToken = state.value.computerPairing.sessionToken, expectedHubGen = 40L)
        dispatcher.scheduler.runCurrent()
        assertEquals(
            SpatialComputerPairingStage.Waiting,
            SpatialComputerPairingModel.stage(state.value.computerPairing, state.value.machines),
        )
        assertTrue(pairingCoordinator.isWaitingLoopActiveForTest())
        val pollsBeforeDrop = wire.machinesCalls.get()
        // Drop socket hello (gen 2 -> null) while workspaceMode stays Online (grace period).
        currentSocketGen = null
        synchronized(runtime.hubStorageLock) {
            pairingCoordinator.onSocketHelloChangedLocked(hubGen = 40L, connection = null, socketGen = null)
        }
        assertTrue("Waiting countdown loop must keep running locally across socket drop", pairingCoordinator.isWaitingLoopActiveForTest())
        // Advance >= 4 full 1s ticks (strictly past POLL_INTERVAL_TICKS = 3) to prove BOTH local expiry
        // AND that socket-loss polling guard actually suppresses the 3rd-tick network poll!
        nowMs += 4_000L
        dispatcher.scheduler.advanceTimeBy(4_500L)
        dispatcher.scheduler.runCurrent()
        assertEquals(0, state.value.computerPairing.secondsLeft)
        assertEquals(
            SpatialComputerPairingStage.Expired,
            SpatialComputerPairingModel.stage(state.value.computerPairing, state.value.machines),
        )
        assertEquals("No network poll should execute across >=3 ticks while socket hello is null", pollsBeforeDrop, wire.machinesCalls.get())
        // Disable auto-loop for subsequent advanceUntilIdle() steps (step 4 relink spawns a new Waiting code).
        pairingCoordinator.autoLoopEnabled = false
        synchronized(runtime.hubStorageLock) {
            // Re-toggle visibility off/on to stop the active loop from step 3 cleanly without altering panel state.
            pairingCoordinator.reconcilePollingVisibilityLocked(foreground = false)
            pairingCoordinator.reconcilePollingVisibilityLocked(foreground = true)
        }
        assertFalse(pairingCoordinator.isWaitingLoopActiveForTest())

        // 4. P1-02 (canonical protocol.md:659-662 & onboarding.md:534): An unlisted expired computer MUST NOT
        // permit regeneration (it may belong to an offline manager and have already redeemed its code).
        // Once listed as pending, offline, with errorCode == "never_connected", relink IS permitted and
        // survives unchanged listed roster refreshes while in flight!
        currentSocketGen = 3L
        synchronized(runtime.hubStorageLock) {
            pairingCoordinator.onSocketHelloChangedLocked(hubGen = 40L, connection = null, socketGen = 3L)
            pairingCoordinator.onMachinesUpdatedLocked(emptyList(), sourceSocketGen = 3L)
        }
        assertFalse(
            "P1-02: Unlisted expired computer must NOT allow regeneration",
            SpatialComputerPairingModel.canRelinkTarget(
                workspaceMode = state.value.workspaceMode,
                hubFeatures = state.value.hubFeatures,
                state = state.value.computerPairing,
                machine = null,
                stage = SpatialComputerPairingStage.Expired,
            ),
        )
        pairingCoordinator.requestNewLink("m-exp", state.value.computerPairing.sessionToken, expectedHubGen = 40L)
        dispatcher.scheduler.advanceUntilIdle()
        assertTrue("P1-02: requestNewLink must refuse unlisted expired computer", wire.againCalls.isEmpty())

        // Now m-exp appears in the roster as pending + offline + errorCode == "never_connected" -> relink allowed!
        val mExpListed = testMachine("m-exp", name = "Expire Grace Box", online = false, trust = "pending", errorCode = "never_connected")
        state.value = state.value.copy(machines = listOf(mExpListed))
        synchronized(runtime.hubStorageLock) {
            pairingCoordinator.onMachinesUpdatedLocked(listOf(mExpListed), sourceSocketGen = 3L)
        }
        val relinkEntered = CompletableDeferred<Unit>()
        val relinkGate = CompletableDeferred<Unit>()
        wire.againHandler = { mid ->
            relinkEntered.complete(Unit)
            withContext(NonCancellable) { relinkGate.await() }
            ComputerCode(
                machine = mid,
                name = "Expire Grace Box",
                pairUrl = "https://hub.example.test/pair/relinked",
                expiresAt = nowMs + 60_000L,
            )
        }
        pairingCoordinator.requestNewLink("m-exp", state.value.computerPairing.sessionToken, expectedHubGen = 40L)
        dispatcher.scheduler.runCurrent()
        relinkEntered.await()
        assertEquals("Relink must actually be in flight before unchanged roster arrives", listOf("m-exp"), wire.againCalls)
        synchronized(runtime.hubStorageLock) {
            pairingCoordinator.onMachinesUpdatedLocked(listOf(mExpListed), sourceSocketGen = 3L)
        }
        relinkGate.complete(Unit)
        dispatcher.scheduler.advanceUntilIdle()
        assertEquals(listOf("m-exp"), wire.againCalls)
        assertEquals("https://hub.example.test/pair/relinked", state.value.computerPairing.code?.pairUrl)
        assertEquals(
            SpatialComputerPairingStage.Waiting,
            SpatialComputerPairingModel.stage(state.value.computerPairing, state.value.machines),
        )

        // 5. P1-R5-02: Queued AND fresh again(), confirm(), and reject() MUST NOT cross socket gen 3 -> null -> 4
        // without a fresh machine roster on gen 4!
        val mRelink = testMachine("m-rel", name = "RelinkBox", online = false, trust = "pending", errorCode = "never_connected")
        val mConfirm = testMachine("m-cnf", name = "ConfirmBox", online = true, trust = "pending")
        val mReject = testMachine("m-rej", name = "RejectBox", online = true, trust = "pending")
        state.value = state.value.copy(machines = listOf(mRelink, mConfirm, mReject))
        synchronized(runtime.hubStorageLock) {
            pairingCoordinator.onMachinesUpdatedLocked(listOf(mRelink, mConfirm, mReject), sourceSocketGen = 3L)
        }
        wire.againCalls.clear()
        wire.confirmCalls.clear()
        wire.rejectCalls.clear()
        wire.againHandler = { id ->
            ComputerCode(
                machine = id,
                name = "Relinked",
                pairUrl = "https://hub.example.test/pair/relinked-2",
                expiresAt = nowMs + 60_000L,
            )
        }
        pairingCoordinator.openConfirmPanel("m-rel", expectedHubGen = 40L)
        // Queue all three mutations on socket gen 3 (do NOT advance yet).
        pairingCoordinator.requestNewLink("m-rel", state.value.computerPairing.sessionToken, expectedHubGen = 40L)
        pairingCoordinator.answerInlinePending("m-cnf", confirm = true, expectedHubGen = 40L)
        pairingCoordinator.answerInlinePending("m-rej", confirm = false, expectedHubGen = 40L)
        // Transition socket 3 -> null -> 4 WITHOUT delivering a fresh machine roster on gen 4!
        currentSocketGen = null
        synchronized(runtime.hubStorageLock) {
            pairingCoordinator.onSocketHelloChangedLocked(hubGen = 40L, connection = null, socketGen = null)
        }
        currentSocketGen = 4L
        synchronized(runtime.hubStorageLock) {
            pairingCoordinator.onSocketHelloChangedLocked(hubGen = 40L, connection = null, socketGen = 4L)
        }
        dispatcher.scheduler.advanceUntilIdle()
        assertTrue("Queued again() from gen 3 must not execute on gen 4", wire.againCalls.isEmpty())
        assertTrue("Queued confirm() from gen 3 must not execute on gen 4", wire.confirmCalls.isEmpty())
        assertTrue("Queued reject() from gen 3 must not execute on gen 4", wire.rejectCalls.isEmpty())

        // Fresh attempts on gen 4 BEFORE a gen-4 machine roster arrives must ALSO be refused!
        pairingCoordinator.requestNewLink("m-rel", state.value.computerPairing.sessionToken, expectedHubGen = 40L)
        pairingCoordinator.answerInlinePending("m-cnf", confirm = true, expectedHubGen = 40L)
        pairingCoordinator.answerInlinePending("m-rej", confirm = false, expectedHubGen = 40L)
        dispatcher.scheduler.advanceUntilIdle()
        assertTrue("Fresh again() on gen 4 without gen-4 roster must be blocked", wire.againCalls.isEmpty())
        assertTrue("Fresh confirm() on gen 4 without gen-4 roster must be blocked", wire.confirmCalls.isEmpty())
        assertTrue("Fresh reject() on gen 4 without gen-4 roster must be blocked", wire.rejectCalls.isEmpty())

        // Delivering a fresh gen-4 machine roster re-authorizes gen-4 mutations cleanly!
        synchronized(runtime.hubStorageLock) {
            pairingCoordinator.onMachinesUpdatedLocked(listOf(mRelink, mConfirm, mReject), sourceSocketGen = 4L)
        }
        pairingCoordinator.answerInlinePending("m-cnf", confirm = true, expectedHubGen = 40L)
        dispatcher.scheduler.advanceUntilIdle()
        assertEquals(listOf("m-cnf"), wire.confirmCalls)

        // 6. P2-R5-06 & P2-R5-07: Port probe feedback ordering across custom ports AND confirmedGone preservation!
        val portMachine = testMachine("m-port", name = "DevBox", online = true)
        state.value = state.value.copy(
            machines = listOf(portMachine),
            sessions = listOf(
                Session(
                    sessionId = "s-p",
                    machineId = "m-port",
                    title = "Agent",
                    ports = listOf(ListeningPort(port = 5173, title = "Vite")),
                ),
            ),
        )
        val probe3000Gate = CompletableDeferred<Unit>()
        val portWire = FakePortWire().apply {
            // Mirror real HubPortOpener: listed=true allocates locally without probing remotely;
            // ONLY unlisted/forced open (!call.listed) performs POST .../open and throws PortGone!
            openHandler = { call ->
                if (call.port == 5173 && !call.listed) throw PortGone(call.port)
                "http://127.0.0.1:41234/"
            }
            probeHandler = { _, port ->
                when (port) {
                    3000 -> {
                        withContext(NonCancellable) { probe3000Gate.await() }
                        PortProbe(listening = false, title = null)
                    }
                    8000 -> PortProbe(listening = true, title = "FastAPI")
                    else -> PortProbe(listening = false, title = null)
                }
            }
        }
        val portCoord = SpatialPortPreviewCoordinator(
            runtime = runtime,
            state = state,
            ioDispatcher = dispatcher,
            demoStringsProvider = ::testDemoStrings,
        ).apply {
            wireOverride = portWire
            clock = { nowMs }
            closeDispatcherForTest = { it.close() }
        }

        // P2-R5-06: Probe 3000 starts first (slow), user changes draft to 8000 and probes 8000 (fast),
        // then slow 3000 finishes last -> machine feedback MUST remain 8000!
        portCoord.updateCustomPortDraft("m-port", "3000", expectedHubGen = 40L)
        portCoord.probeCustomPort("m-port", expectedHubGen = 40L)
        dispatcher.scheduler.runCurrent()
        portCoord.updateCustomPortDraft("m-port", "8000", expectedHubGen = 40L)
        portCoord.probeCustomPort("m-port", expectedHubGen = 40L)
        dispatcher.scheduler.advanceUntilIdle()
        assertEquals(8000, state.value.portPreview.probeFeedbackByMachine["m-port"]?.port)
        assertTrue(state.value.portPreview.probeFeedbackByMachine["m-port"]?.listening == true)
        probe3000Gate.complete(Unit)
        dispatcher.scheduler.advanceUntilIdle()
        assertEquals(
            "Older port 3000 probe must not overwrite newer port 8000 feedback",
            8000,
            state.value.portPreview.probeFeedbackByMachine["m-port"]?.port,
        )
        assertEquals("FastAPI", state.value.portPreview.probeFeedbackByMachine["m-port"]?.title)

        // P2-05 & P2-R5-07: Listed open allocates locally -> WebView fails -> forced recheck (!listed) returns PortGone
        // -> chip becomes Stopped (confirmedGone=true) -> tapping the Stopped chip forces !listed (stays Gone!)
        // -> negative probe preserves confirmedGone=true -> positive probe restores Live!
        portCoord.openPortPreview("m-port", 5173, listed = true, expectedHubGen = 40L)
        dispatcher.scheduler.advanceUntilIdle()
        val listedToken = state.value.portPreview.activePreview!!.previewToken
        portCoord.reportActivePreviewWebError(listedToken, "ERR_CONNECTION_REFUSED", expectedHubGen = 40L)
        dispatcher.scheduler.advanceUntilIdle()
        val key5173 = SpatialPortPreviewModel.portKey("m-port", 5173)
        assertTrue(state.value.portPreview.presenceByKey[key5173]?.confirmedGone == true)
        assertEquals(
            SpatialPortUiStatus.Gone,
            SpatialPortPreviewModel.resolvePortUiStatus(
                machineId = "m-port",
                port = 5173,
                listedPorts = mapOf(5173 to "Vite"),
                presenceByKey = state.value.portPreview.presenceByKey,
                nowMs = nowMs,
            ),
        )
        // P2-05: Tapping the Stopped discovered chip again (listed=true) MUST force listed=false and keep Gone!
        portWire.openCalls.clear()
        portCoord.openPortPreview("m-port", 5173, listed = true, expectedHubGen = 40L)
        dispatcher.scheduler.advanceUntilIdle()
        assertFalse("Tapping a confirmedGone chip must force remote check (listed=false)", portWire.openCalls.last().listed)
        assertTrue(state.value.portPreview.presenceByKey[key5173]?.confirmedGone == true)
        assertEquals(
            SpatialPortUiStatus.Gone,
            SpatialPortPreviewModel.resolvePortUiStatus(
                machineId = "m-port",
                port = 5173,
                listedPorts = mapOf(5173 to "Vite"),
                presenceByKey = state.value.portPreview.presenceByKey,
                nowMs = nowMs,
            ),
        )
        portCoord.probePort("m-port", 5173, force = true, recordMachineFeedback = true, expectedHubGen = 40L)
        dispatcher.scheduler.advanceUntilIdle()
        assertTrue(
            "Negative probe after PortGone must preserve confirmedGone=true",
            state.value.portPreview.presenceByKey[key5173]?.confirmedGone == true,
        )
        assertEquals(
            SpatialPortUiStatus.Gone,
            SpatialPortPreviewModel.resolvePortUiStatus(
                machineId = "m-port",
                port = 5173,
                listedPorts = mapOf(5173 to "Vite"),
                presenceByKey = state.value.portPreview.presenceByKey,
                nowMs = nowMs,
            ),
        )
        // A later positive probe restores Live cleanly.
        portWire.probeHandler = { _, _ -> PortProbe(listening = true, title = "Vite") }
        portCoord.probePort("m-port", 5173, force = true, expectedHubGen = 40L)
        dispatcher.scheduler.advanceUntilIdle()
        assertFalse(state.value.portPreview.presenceByKey[key5173]?.confirmedGone == true)
        assertEquals(
            SpatialPortUiStatus.Live("Vite"),
            SpatialPortPreviewModel.resolvePortUiStatus(
                machineId = "m-port",
                port = 5173,
                listedPorts = mapOf(5173 to "Vite"),
                presenceByKey = state.value.portPreview.presenceByKey,
                nowMs = nowMs,
            ),
        )

        runtime.hubCoroutineScope?.cancel()
    }

    @Test
    fun productionControllerAtomicPollConfirmOnlyOnlineHistoryAndLocalRejectionReconciliation(): Unit = runBlocking {
        val controllerScope = CoroutineScope(SupervisorJob() + Dispatchers.Unconfined)
        val controller = SpatialAppController(controllerScope)
        val pairingCoord = controller.computerPairingCoordinatorForTest()
        val portCoord = controller.portPreviewCoordinatorForTest()
        val runtime = controller.runtimeForTest()

        // 1. P2-R5-01 & P2-R5-08: Real SpatialAppController atomic poll reconciliation emits Waiting -> Joined
        // with ZERO intermediate Gone stage, while atomically clearing removed management prompt & Remote Screen target!
        val hubGen = 51L
        val mWaiting = testMachine("m-join", name = "New Mac", online = true, trust = "pending")
        val mOld = testMachine("m-old", name = "Departed Mac", online = true)
        val wire = FakePairingWire().apply {
            rosterHandler = {
                ManagerRoster(
                    managers = listOf(HubManager(id = ManagerRoster.ASSISTANT_MANAGER, name = "Main", online = true, isDefault = true)),
                    defaultId = ManagerRoster.ASSISTANT_MANAGER,
                )
            }
            addHandler = { name, _, mgr ->
                ComputerCode(
                    machine = "m-join",
                    name = name,
                    pairUrl = "https://hub.example.test/pair/atomic",
                    expiresAt = 2_000_000L,
                    added = true,
                    manager = mgr,
                )
            }
            machinesHandler = { listOf(mWaiting) }
        }
        pairingCoord.wireOverride = wire
        pairingCoord.liveSocketGenerationOverrideForTest = { 1L }
        pairingCoord.autoLoopEnabled = false
        pairingCoord.clock = { 1_000_000L }
        portCoord.wireOverride = FakePortWire()
        portCoord.closeDispatcherForTest = { it.close() }
        controller.setLiveStateForTest(hubGen) { st ->
            st.copy(
                workspaceMode = WorkspaceMode.Live("https://hub.example.test", "hub-1", ConnectionState.Online),
                activeWebDestination = HubWebDestination.Machines,
                hubFeatures = setOf(
                    MachinesAddFeature,
                    MachineTrustFeature,
                    SpatialMachineManagementModel.FEATURE_MACHINE_REMOVE,
                    SpatialMachineManagementModel.FEATURE_MACHINE_RENAME,
                ),
                machines = listOf(mOld),
                remoteScreenTargets = mapOf("m-old" to RemoteScreenTarget("m-old", "Departed Mac", "darwin")),
                activeRemoteScreenMachineId = "m-old",
            )
        }
        synchronized(runtime.hubStorageLock) {
            runtime.hubCoroutineScope = controllerScope
            runtime.attachedMachinesWorkbenches.add(1L)
        }
        // Seed a real machineManagement rename draft on "m-old" so we verify atomic management reconciliation!
        controller.openRenameMachine("m-old", expectedHubGen = hubGen)
        assertEquals("m-old", controller.state.value.machineManagement.renameDraft?.machineId)

        pairingCoord.openAddPanel(expectedHubGen = hubGen)
        pairingCoord.awaitActiveJobsForTest()
        pairingCoord.updateNameDraft("New Mac", expectedHubGen = hubGen)
        pairingCoord.submitAdd(expectedSessionToken = controller.state.value.computerPairing.sessionToken, expectedHubGen = hubGen)
        pairingCoord.awaitActiveJobsForTest()
        assertEquals(
            SpatialComputerPairingStage.Waiting,
            SpatialComputerPairingModel.stage(controller.state.value.computerPairing, controller.state.value.deduplicatedMachines),
        )

        data class PollSnapshot(
            val stage: SpatialComputerPairingStage,
            val hasOldMachine: Boolean,
            val hasOldRenameDraft: Boolean,
            val hasOldRemoteTarget: Boolean,
        )
        val observedSnapshots = java.util.Collections.synchronizedList(mutableListOf<PollSnapshot>())
        val joinedObserved = CompletableDeferred<Unit>()
        val collectorJob = controllerScope.launch(Dispatchers.Unconfined) {
            controller.state.collect { st ->
                val snap = PollSnapshot(
                    stage = SpatialComputerPairingModel.stage(st.computerPairing, st.deduplicatedMachines),
                    hasOldMachine = st.machines.any { it.id == "m-old" },
                    hasOldRenameDraft = st.machineManagement.renameDraft?.machineId == "m-old",
                    hasOldRemoteTarget = "m-old" in st.remoteScreenTargets,
                )
                observedSnapshots += snap
                if (snap.stage == SpatialComputerPairingStage.Joined) {
                    joinedObserved.complete(Unit)
                }
            }
        }
        try {
            pairingCoord.pollMachinesOnce(expectedHubGen = hubGen)
            pairingCoord.awaitActiveJobsForTest()
            withTimeout(5_000L) { joinedObserved.await() }
        } finally {
            collectorJob.cancel()
        }
        assertFalse(
            "Atomic poll commit must never emit intermediate Gone stage between Waiting and Joined: $observedSnapshots",
            observedSnapshots.any { it.stage == SpatialComputerPairingStage.Gone },
        )
        assertTrue(
            "Atomic poll commit must never expose machines without reconciled management/remote state: $observedSnapshots",
            observedSnapshots.none { !it.hasOldMachine && (it.hasOldRenameDraft || it.hasOldRemoteTarget) },
        )
        assertEquals(SpatialComputerPairingStage.Joined, observedSnapshots.last().stage)
        assertNull("Departed machine rename draft must clear atomically", controller.state.value.machineManagement.renameDraft)
        assertFalse("Departed Remote Screen target must reconcile atomically on accepted poll", "m-old" in controller.state.value.remoteScreenTargets)
        assertNull(controller.state.value.activeRemoteScreenMachineId)

        // 2. P1-R5-03: Confirm-only flow permanently records an observed online join through production
        // reconcileLiveSnapshotForTest and blocks subsequent again() even if errorCode returns never_connected!
        val mConfirmOnlyOffline = testMachine(
            "m-co",
            name = "ConfirmOnlyBox",
            online = false,
            trust = "pending",
            errorCode = "never_connected",
        )
        controller.reconcileLiveSnapshotForTest(
            machines = listOf(mConfirmOnlyOffline),
            sourceSocketGen = 1L,
        )
        pairingCoord.openConfirmPanel("m-co", expectedHubGen = hubGen)
        assertFalse(controller.state.value.computerPairing.joinedOnline)
        assertEquals(
            SpatialComputerPairingStage.Offline,
            SpatialComputerPairingModel.stage(controller.state.value.computerPairing, controller.state.value.deduplicatedMachines),
        )
        // Computer comes online in pending state -> Joined and joinedOnline MUST become true!
        controller.reconcileLiveSnapshotForTest(
            machines = listOf(mConfirmOnlyOffline.copy(online = true, errorCode = null)),
            sourceSocketGen = 1L,
        )
        assertEquals(
            SpatialComputerPairingStage.Joined,
            SpatialComputerPairingModel.stage(controller.state.value.computerPairing, controller.state.value.deduplicatedMachines),
        )
        assertTrue("Confirm-only session must record observed online join", controller.state.value.computerPairing.joinedOnline)
        // Computer goes offline again with never_connected -> MUST NOT allow again()!
        controller.reconcileLiveSnapshotForTest(
            machines = listOf(mConfirmOnlyOffline),
            sourceSocketGen = 1L,
        )
        wire.againCalls.clear()
        pairingCoord.requestNewLink(
            expectedMachineId = "m-co",
            expectedSessionToken = controller.state.value.computerPairing.sessionToken,
            expectedHubGen = hubGen,
        )
        pairingCoord.awaitActiveJobsForTest()
        assertTrue("Confirm-only computer that joined online once must never execute again()", wire.againCalls.isEmpty())

        // 3. P2-R5-04: Local pairing rejection in Demo mode atomically clears selectedMachineFilterId,
        // Remote Screen target, active port preview, AND machine management removePrompt in ONE emission!
        pairingCoord.wireOverride = null
        portCoord.wireOverride = null
        val demoPending = testMachine("demo-rej", name = "Reject Demo", online = true, trust = "pending")
        controller.setLiveStateForTest(hubGen + 1L) { st ->
            st.copy(
                workspaceMode = WorkspaceMode.Demo,
                activeWebDestination = HubWebDestination.Machines,
                machines = listOf(demoPending),
                selectedMachineFilterId = "demo-rej",
                remoteScreenTargets = mapOf("demo-rej" to RemoteScreenTarget("demo-rej", "Reject Demo", "darwin")),
                activeRemoteScreenMachineId = "demo-rej",
            )
        }
        // P1-01: Opening a new preview directly on a pending computer MUST be refused!
        portCoord.openPortPreview("demo-rej", 5173, expectedHubGen = hubGen + 1L)
        assertNull("P1-01: Pending demo computer must refuse new port preview", controller.state.value.portPreview.activePreview)
        // Seed a pre-existing preview explicitly so we test atomic Demo rejection teardown across all 4 slices!
        controller.setLiveStateForTest(hubGen + 1L) { st ->
            st.copy(
                portPreview = st.portPreview.copy(
                    activePreview = persona.spacepro.state.SpatialActivePortPreview(
                        previewToken = 77L,
                        machineId = "demo-rej",
                        machineName = "Reject Demo",
                        remotePort = 5173,
                        path = "/",
                        isDemoPreview = true,
                    ),
                ),
            )
        }
        controller.openRemoveMachineConfirm("demo-rej", expectedHubGen = hubGen + 1L)
        assertEquals("demo-rej", controller.state.value.portPreview.activePreview?.machineId)
        assertEquals("demo-rej", controller.state.value.machineManagement.removePrompt?.machineId)

        data class RejectSnapshot(
            val hasMachine: Boolean,
            val hasFilter: Boolean,
            val hasRemote: Boolean,
            val hasPreview: Boolean,
            val hasMgmtPrompt: Boolean,
        )
        val rejectEmissions = java.util.Collections.synchronizedList(mutableListOf<RejectSnapshot>())
        val rejectCollector = controllerScope.launch(Dispatchers.Unconfined) {
            controller.state.collect { st ->
                rejectEmissions += RejectSnapshot(
                    hasMachine = st.machines.any { it.id == "demo-rej" },
                    hasFilter = st.selectedMachineFilterId != null,
                    hasRemote = st.remoteScreenTargets.isNotEmpty() || st.activeRemoteScreenMachineId != null,
                    hasPreview = st.portPreview.activePreview != null,
                    hasMgmtPrompt = st.machineManagement.removePrompt != null,
                )
            }
        }
        try {
            pairingCoord.answerInlinePending("demo-rej", confirm = false, expectedHubGen = hubGen + 1L)
        } finally {
            rejectCollector.cancel()
        }
        assertEquals(
            "Local rejection must transition atomically from all-present to all-cleared in one update: $rejectEmissions",
            listOf(
                RejectSnapshot(hasMachine = true, hasFilter = true, hasRemote = true, hasPreview = true, hasMgmtPrompt = true),
                RejectSnapshot(hasMachine = false, hasFilter = false, hasRemote = false, hasPreview = false, hasMgmtPrompt = false),
            ),
            rejectEmissions,
        )

        controllerScope.cancel()
    }

    @Test
    fun round6DestructiveAuthorityFenceCodeCompletionWebViewPolicyOpenerBoundsAndCrossFeatureInvariants(): Unit = runBlocking {
        // 1. P1-01: Stale gen-1 trust confirmation completing AFTER socket reconnect to gen 2 MUST NOT
        // authorize destructive machine removal on gen 2 or overwrite gen-2 machine state!
        val dispatcher = StandardTestDispatcher()
        val ctrlScope = CoroutineScope(SupervisorJob() + Dispatchers.Unconfined)
        val controller = SpatialAppController(ctrlScope)
        val runtime = controller.runtimeForTest()
        val pairingCoord = controller.computerPairingCoordinatorForTest()
        val mgmtCoord = controller.machineManagementCoordinatorForTest()
        val portCoord = controller.portPreviewCoordinatorForTest()
        val liveConn = OkHttpHubConnection(
            config = HubConnectionConfig(
                hubId = "hub-r6",
                fingerprint = null,
                token = "tok",
                endpoints = emptyList(),
                version = "test",
            ),
            initialNetwork = HubNetwork(id = "test"),
            connectOnCreation = false,
        )
        try {
            var currentSockGen: Long? = 1L
            val hubGen = 60L
            val mA = testMachine("m-a", name = "Pending A", online = true, trust = "pending")
            val mB = testMachine("m-b", name = "Unrelated B", online = true)
            val confirmEntered = CompletableDeferred<Unit>()
            val confirmGate = CompletableDeferred<Unit>()
            val wire = FakePairingWire().apply {
                confirmHandler = {
                    confirmEntered.complete(Unit)
                    withContext(NonCancellable) { confirmGate.await() }
                }
            }
            pairingCoord.wireOverride = wire
            pairingCoord.liveSocketGenerationOverrideForTest = { currentSockGen }
            pairingCoord.autoLoopEnabled = false
            mgmtCoord.liveSocketGenerationOverrideForTest = { currentSockGen }

            controller.setLiveStateForTest(hubGen) { st ->
                st.copy(
                    workspaceMode = WorkspaceMode.Live("https://hub.example.test", "hub-r6", ConnectionState.Online),
                    activeWebDestination = HubWebDestination.Machines,
                    hubFeatures = setOf(
                        MachinesAddFeature,
                        MachineTrustFeature,
                        SpatialMachineManagementModel.FEATURE_MACHINE_REMOVE,
                    ),
                    machines = listOf(mA, mB),
                )
            }
            synchronized(runtime.hubStorageLock) {
                runtime.hubCoroutineScope = ctrlScope
                runtime.activeLiveConnection = null
                mgmtCoord.onSocketReconnectedLocked(hubGen, null, readySockGen = 1L)
                mgmtCoord.markSocketReadyLocked(hubGen, null, readySockGen = 1L)
            }
            controller.reconcileLiveSnapshotForTest(machines = listOf(mA, mB), sourceSocketGen = 1L)
            assertTrue(controller.state.value.machineManagement.liveRemovalAuthorized)

            // Start confirming mA on gen 1 and suspend inside HTTP confirm().
            pairingCoord.answerInlinePending("m-a", confirm = true, expectedHubGen = hubGen)
            withTimeout(3_000L) { confirmEntered.await() }

            // Reconnect on gen 2 and mark gen 2 ready WITHOUT delivering a gen-2 machine snapshot!
            currentSockGen = 2L
            synchronized(runtime.hubStorageLock) {
                mgmtCoord.onSocketReconnectedLocked(hubGen, null, readySockGen = 2L)
                mgmtCoord.markSocketReadyLocked(hubGen, null, readySockGen = 2L)
                pairingCoord.onSocketHelloChangedLocked(hubGen, null, socketGen = 2L)
            }
            assertFalse(
                "Before gen-2 snapshot arrives, destructive removal MUST be unauthorized",
                controller.state.value.machineManagement.liveRemovalAuthorized,
            )

            // Complete mA's stale gen-1 confirm HTTP call!
            confirmGate.complete(Unit)
            withTimeout(3_000L) { pairingCoord.awaitActiveJobsForTest() }
            assertFalse(
                "P1-01: Stale gen-1 trust completion must NEVER promote liveRemovalAuthorized on gen 2!",
                controller.state.value.machineManagement.liveRemovalAuthorized,
            )
            // Destructive removal on unrelated mB MUST still be refused!
            controller.openRemoveMachineConfirm("m-b", expectedHubGen = hubGen)
            assertNull(controller.state.value.machineManagement.removePrompt)
            // Stale gen-1 completion must also NOT overwrite machines on gen 2 (m-a stays pending until gen-2 snapshot).
            assertTrue(controller.state.value.machines.first { it.id == "m-a" }.pending)

            // Production authority parity (wireOverride == null on disconnected OkHttpHubConnection):
            // without a live hello / fresh roster, production confirm MUST refuse!
            synchronized(runtime.hubStorageLock) {
                runtime.activeLiveConnection = liveConn
            }
            pairingCoord.wireOverride = null
            pairingCoord.liveSocketGenerationOverrideForTest = null
            pairingCoord.answerInlinePending("m-a", confirm = true, expectedHubGen = hubGen)
            pairingCoord.awaitActiveJobsForTest()
            assertEquals(
                SpatialComputerPairingErrorKind.Offline,
                controller.state.value.computerPairing.inlineCardErrorByMachine["m-a"]?.kind,
            )
        } finally {
            synchronized(runtime.hubStorageLock) {
                runtime.activeLiveConnection = null
            }
            liveConn.close()
        }

        // 2. P1-02: Pairing-code HTTP response completing AFTER socket hello drops (before hello collector runs!)
        // or after MachinesAddFeature disappears MUST NEVER publish a code!
        val r6Runtime = SpatialHubRuntime()
        synchronized(r6Runtime.hubStorageLock) {
            r6Runtime.lifecycleGen = 61L
            r6Runtime.hubCoroutineScope = CoroutineScope(SupervisorJob() + dispatcher)
            r6Runtime.attachedMachinesWorkbenches.add(1L)
        }
        var sockGen: Long? = 1L
        val r6State = MutableStateFlow(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("https://hub.example.test", "hub-r6", ConnectionState.Online),
                activeWebDestination = HubWebDestination.Machines,
                hubFeatures = setOf(MachinesAddFeature, MachineTrustFeature),
                machines = emptyList(),
            ),
        )
        val addEntered = CompletableDeferred<Unit>()
        val addGate = CompletableDeferred<Unit>()
        val r6Wire = FakePairingWire().apply {
            rosterHandler = {
                ManagerRoster(
                    managers = listOf(HubManager(id = ManagerRoster.ASSISTANT_MANAGER, name = "Main", online = true, isDefault = true)),
                    defaultId = ManagerRoster.ASSISTANT_MANAGER,
                )
            }
            addHandler = { name, _, mgr ->
                addEntered.complete(Unit)
                withContext(NonCancellable) { addGate.await() }
                ComputerCode(
                    machine = "m-raced",
                    name = name,
                    pairUrl = "https://hub.example.test/pair/raced-secret",
                    expiresAt = 2_000_000L,
                    added = true,
                    manager = mgr,
                )
            }
        }
        val r6Pairing = SpatialComputerPairingCoordinator(
            runtime = r6Runtime,
            state = r6State,
            ioDispatcher = dispatcher,
        ).apply {
            wireOverride = r6Wire
            liveSocketGenerationOverrideForTest = { sockGen }
            autoLoopEnabled = false
            clock = { 1_000_000L }
        }
        r6Pairing.openAddPanel(expectedHubGen = 61L)
        dispatcher.scheduler.advanceUntilIdle()
        r6Pairing.updateNameDraft("Raced Mac", expectedHubGen = 61L)
        r6Pairing.submitAdd(expectedSessionToken = r6State.value.computerPairing.sessionToken, expectedHubGen = 61L)
        dispatcher.scheduler.runCurrent()
        withTimeout(3_000L) { addEntered.await() }
        // Drop live socket hello WITHOUT invoking onSocketHelloChangedLocked (HTTP completion beats hello collector!).
        sockGen = null
        addGate.complete(Unit)
        dispatcher.scheduler.advanceUntilIdle()
        assertNull("P1-02: Code response after socket drop must NEVER be published", r6State.value.computerPairing.code)
        assertFalse(r6State.value.computerPairing.busy)

        // 3. P2-01 & P2-03: Same-name Add serializes with local inline rejection in BOTH orderings, AND
        // cross-device removal of m-reuse while Add("LabBox") is in flight still refuses publishing revoked code!
        sockGen = 2L
        val mReuse = testMachine("m-reuse", name = "LabBox", online = false, trust = "pending", errorCode = "never_connected")
        r6State.value = r6State.value.copy(machines = listOf(mReuse))
        synchronized(r6Runtime.hubStorageLock) {
            r6Pairing.onSocketHelloChangedLocked(hubGen = 61L, connection = null, socketGen = 2L)
            r6Pairing.onMachinesUpdatedLocked(listOf(mReuse), sourceSocketGen = 2L)
        }
        dispatcher.scheduler.advanceUntilIdle()
        val sameNameEntered = CompletableDeferred<Unit>()
        val sameNameGate = CompletableDeferred<Unit>()
        r6Wire.addHandler = { name, _, mgr ->
            sameNameEntered.complete(Unit)
            withContext(NonCancellable) { sameNameGate.await() }
            ComputerCode(
                machine = "m-reuse",
                name = name,
                pairUrl = "https://hub.example.test/pair/revoked-code",
                expiresAt = 2_000_000L,
                added = false,
                manager = mgr,
            )
        }
        r6Pairing.updateNameDraft("LabBox", expectedHubGen = 61L)
        r6Pairing.submitAdd(expectedSessionToken = r6State.value.computerPairing.sessionToken, expectedHubGen = 61L)
        dispatcher.scheduler.runCurrent()
        withTimeout(3_000L) { sameNameEntered.await() }
        // P2-03 (Ordering 2): Local inline rejection of m-reuse MUST be blocked while same-name Add("LabBox") is in flight!
        r6Wire.rejectCalls.clear()
        r6Pairing.answerInlinePending("m-reuse", confirm = false, expectedHubGen = 61L)
        dispatcher.scheduler.runCurrent()
        assertTrue("P2-03: Local reject must be serialized behind active same-name Add", r6Wire.rejectCalls.isEmpty())
        // P2-01: Another device removes m-reuse while Add("LabBox") is still in flight!
        r6State.value = r6State.value.copy(machines = emptyList())
        synchronized(r6Runtime.hubStorageLock) {
            r6Pairing.onMachinesUpdatedLocked(emptyList(), sourceSocketGen = 2L)
        }
        // Now deliver the delayed same-name Add response carrying m-reuse!
        sameNameGate.complete(Unit)
        dispatcher.scheduler.advanceUntilIdle()
        assertNull("P2-01: Delayed same-name Add must not publish a code for an already-removed computer", r6State.value.computerPairing.code)
        assertFalse(r6State.value.computerPairing.busy)

        // 4. P2-02: `too_many_pending` clears when pending count drops 3 -> 2 (not only when empty)!
        val p1 = testMachine("p-1", name = "P1", online = true, trust = "pending")
        val p2 = testMachine("p-2", name = "P2", online = true, trust = "pending")
        val p3 = testMachine("p-3", name = "P3", online = true, trust = "pending")
        r6State.value = r6State.value.copy(machines = listOf(p1, p2, p3))
        synchronized(r6Runtime.hubStorageLock) {
            r6Pairing.onMachinesUpdatedLocked(listOf(p1, p2, p3), sourceSocketGen = 2L)
        }
        r6Wire.addHandler = { _, _, _ ->
            throw HubFailure(HubError.RateLimited, status = 429, code = "too_many_pending")
        }
        r6Pairing.updateNameDraft("Fourth Box", expectedHubGen = 61L)
        r6Pairing.submitAdd(expectedSessionToken = r6State.value.computerPairing.sessionToken, expectedHubGen = 61L)
        dispatcher.scheduler.advanceUntilIdle()
        assertTrue(r6State.value.computerPairing.tooManyPending)
        // Another device confirms p1 -> pending count drops 3 -> 2 -> tooManyPending MUST clear immediately!
        synchronized(r6Runtime.hubStorageLock) {
            r6Pairing.onMachinesUpdatedLocked(listOf(p1.copy(trust = null), p2, p3), sourceSocketGen = 2L)
        }
        assertFalse("P2-02: tooManyPending must clear when pending drops from 3 to 2", r6State.value.computerPairing.tooManyPending)
        assertNull(r6State.value.computerPairing.errorKind)

        // 5. P2-04: Strict bounded `/api/v1/machines` decoder rejects malformed/non-array/oversized responses!
        val jsonType = "application/json; charset=utf-8".toMediaType()
        for (bad in listOf("""{"machines":{}}""", """{}""", """not-json""", """[]""")) {
            try {
                LiveSpatialComputerPairingWire.decodeStrictMachinesBody(bad.toResponseBody(jsonType))
                fail("Expected Protocol failure for payload: $bad")
            } catch (err: HubFailure) {
                assertEquals(HubError.Protocol, err.kind)
            }
        }
        val oversizedBody = object : okhttp3.ResponseBody() {
            override fun contentType() = jsonType
            override fun contentLength(): Long = LiveSpatialComputerPairingWire.MAX_MACHINES_SNAPSHOT_BYTES + 1L
            override fun source(): BufferedSource = Buffer()
        }
        try {
            LiveSpatialComputerPairingWire.decodeStrictMachinesBody(oversizedBody)
            fail("Expected page_too_large Protocol failure")
        } catch (err: HubFailure) {
            assertEquals(HubError.Protocol, err.kind)
            assertEquals("page_too_large", err.code)
        }
        val validDecoded = LiveSpatialComputerPairingWire.decodeStrictMachinesBody(
            """{"machines":[{"id":"m-ok","name":"Studio","online":true}]}""".toResponseBody(jsonType),
        )
        assertEquals(listOf("m-ok"), validDecoded.map { it.id })

        // 6. P2-03: Pending online computers are excluded from firstOnlineMachine and New Agent targeting!
        val pendingOnly = testMachine("m-pend", name = "Unconfirmed", online = true, trust = "pending")
        val trustedOnline = testMachine("m-ready", name = "Trusted Mac", online = true, trust = null)
        val pendingState = SpatialUiState(
            workspaceMode = WorkspaceMode.Live("https://hub.example.test", "hub-r6", ConnectionState.Online),
            machines = listOf(pendingOnly),
        )
        assertNull("Pending online machine must not be selected as firstOnlineMachine", pendingState.firstOnlineMachine)
        val mixedState = pendingState.copy(machines = listOf(pendingOnly, trustedOnline))
        assertEquals("m-ready", mixedState.firstOnlineMachine?.id)
        val agentConn = OkHttpHubConnection(
            config = HubConnectionConfig(
                hubId = "hub-r6",
                fingerprint = null,
                token = "tok",
                endpoints = emptyList(),
                version = "test",
            ),
            initialNetwork = HubNetwork(id = "test"),
            connectOnCreation = false,
        )
        try {
            controller.setLiveStateForTest(61L) { st ->
                st.copy(
                    workspaceMode = WorkspaceMode.Live("https://hub.example.test", "hub-r6", ConnectionState.Online),
                    machines = listOf(pendingOnly),
                    startingQuickAgent = false,
                )
            }
            synchronized(runtime.hubStorageLock) {
                runtime.activeLiveConnection = agentConn
                runtime.activeHubId = "hub-r6"
                runtime.activeToken = "tok"
                runtime.activeHubUrl = "https://hub.example.test"
            }
            controller.startQuickAgentSession(machineId = "m-pend", expectedHubGen = 61L)
            assertFalse("startQuickAgentSession must refuse explicit pending machine", controller.state.value.startingQuickAgent)
            controller.startQuickAgentSession(machineId = null, expectedHubGen = 61L)
            assertFalse("startQuickAgentSession auto-target must not pick pending machine", controller.state.value.startingQuickAgent)
        } finally {
            synchronized(runtime.hubStorageLock) {
                runtime.activeLiveConnection = null
            }
            agentConn.close()
        }

        // 7. P1-03, P2-08 & P1-11(R18): WebView IPv4-bound loopback containment policy & subresource TLS error isolation!
        assertFalse(
            SpatialPortPreviewModel.shouldBlockPreviewWebRequest(
                url = "http://127.0.0.1:45173/dashboard?x=1",
                expectedLocalPort = 45173,
                isDemo = false,
                demoBaseUrl = null,
                isForMainFrame = true,
            ),
        )
        assertTrue(
            "External POST/GET main-frame navigation must be blocked",
            SpatialPortPreviewModel.shouldBlockPreviewWebRequest(
                url = "https://evil.example/form-submit",
                expectedLocalPort = 45173,
                isDemo = false,
                demoBaseUrl = null,
                isForMainFrame = true,
            ),
        )
        assertTrue(
            "Wrong loopback port main-frame navigation must be blocked",
            SpatialPortPreviewModel.shouldBlockPreviewWebRequest(
                url = "http://127.0.0.1:9999/",
                expectedLocalPort = 45173,
                isDemo = false,
                demoBaseUrl = null,
                isForMainFrame = true,
            ),
        )
        assertTrue(
            "file:// subresource must be blocked",
            SpatialPortPreviewModel.shouldBlockPreviewWebRequest(
                url = "file:///etc/hosts",
                expectedLocalPort = 45173,
                isDemo = false,
                demoBaseUrl = null,
                isForMainFrame = false,
            ),
        )
        assertFalse(
            "P2-08: External HTTPS subresource SSL error must NOT destroy main HTTP preview",
            SpatialPortPreviewModel.isMainFrameSslError(
                errorUrl = "https://bad-cert-cdn.example/font.woff2",
                pageUrl = "http://127.0.0.1:45173/",
                expectedLocalPort = 45173,
            ),
        )
        assertTrue(
            "P2-08: Main IPv4 loopback HTTPS preview SSL error MUST fail closed",
            SpatialPortPreviewModel.isMainFrameSslError(
                errorUrl = "https://127.0.0.1:45173/",
                pageUrl = "https://127.0.0.1:45173/",
                expectedLocalPort = 45173,
            ),
        )

        // 8. P2-06 & P2-07: Offline probe suppression AND bounded <=1 live opener across 12 distinct previews!
        val mBound = testMachine("m-bound", name = "DevBox", online = true, hostname = "devbox.local")
        r6State.value = r6State.value.copy(machines = listOf(mBound))
        val liveOpeners = AtomicInteger(0)
        val boundListeners = AtomicInteger(0)
        var maxBoundListeners = 0
        val createdOpeners = AtomicInteger(0)
        val r6PortCoord = SpatialPortPreviewCoordinator(
            runtime = r6Runtime,
            state = r6State,
            ioDispatcher = dispatcher,
            demoStringsProvider = ::testDemoStrings,
        ).apply {
            openerFactoryForTest = {
                liveOpeners.incrementAndGet()
                createdOpeners.incrementAndGet()
                val boundFlag = java.util.concurrent.atomic.AtomicBoolean(false)
                val closedFlag = java.util.concurrent.atomic.AtomicBoolean(false)
                object : SpatialPortPreviewWire {
                    override suspend fun open(
                        machineId: String,
                        port: Int,
                        path: String,
                        secure: Boolean,
                        listed: Boolean,
                    ): String {
                        if (boundFlag.compareAndSet(false, true)) {
                            val cur = boundListeners.incrementAndGet()
                            if (cur > maxBoundListeners) maxBoundListeners = cur
                        }
                        return "${if (secure) "https" else "http"}://127.0.0.1:${41000 + (port % 1000)}$path"
                    }

                    override suspend fun probe(machineId: String, port: Int): PortProbe =
                        PortProbe(listening = true, title = "App")

                    override fun close() {
                        if (closedFlag.compareAndSet(false, true)) {
                            liveOpeners.decrementAndGet()
                            if (boundFlag.compareAndSet(true, false)) {
                                boundListeners.decrementAndGet()
                            }
                        }
                    }
                }
            }
            closeDispatcherForTest = { it.close() }
        }
        for (port in 3001..3012) {
            r6PortCoord.openPortPreview("m-bound", port, expectedHubGen = 61L)
            dispatcher.scheduler.advanceUntilIdle()
            assertEquals("P2-07: Live openers must remain bounded to 1", 1, liveOpeners.get())
            assertEquals("P2-07: Bound listeners must remain bounded to 1", 1, boundListeners.get())
        }
        assertEquals(12, createdOpeners.get())
        assertEquals(1, maxBoundListeners)
        assertEquals(1, liveOpeners.get())
        r6PortCoord.closeActivePreview(expectedHubGen = 61L)
        assertEquals("P2-07: Closing preview must release active opener to 0", 0, liveOpeners.get())
        assertEquals("P2-07: Closing preview must release bound listeners to 0", 0, boundListeners.get())

        // P2-06: Slow probe on online machine that transitions offline MUST NOT commit positive presence/feedback!
        val offProbeEntered = CompletableDeferred<Unit>()
        val offProbeGate = CompletableDeferred<Unit>()
        r6PortCoord.openerFactoryForTest = null
        r6PortCoord.wireOverride = FakePortWire().apply {
            probeHandler = { _, _ ->
                offProbeEntered.complete(Unit)
                withContext(NonCancellable) { offProbeGate.await() }
                PortProbe(listening = true, title = "Stale Positive")
            }
        }
        r6PortCoord.probePort("m-bound", 4040, force = true, recordMachineFeedback = true, expectedHubGen = 61L)
        dispatcher.scheduler.runCurrent()
        withTimeout(3_000L) { offProbeEntered.await() }
        // Machine transitions offline while probe is in flight!
        val mBoundOffline = mBound.copy(online = false)
        r6State.value = r6State.value.copy(machines = listOf(mBoundOffline))
        synchronized(r6Runtime.hubStorageLock) {
            r6PortCoord.onMachinesUpdatedLocked(listOf(mBoundOffline))
        }
        offProbeGate.complete(Unit)
        dispatcher.scheduler.advanceUntilIdle()
        assertNull("P2-06: Offline machine must not receive late positive probe presence", r6State.value.portPreview.presenceByKey["m-bound:4040"])
        assertNull("P2-06: Offline machine must not receive late probe feedback", r6State.value.portPreview.probeFeedbackByMachine["m-bound"])

        // 9. P2-09: HTTPS custom preview AND machine-aware reply link forwarding!
        val httpsWire = FakePortWire()
        portCoord.wireOverride = httpsWire
        portCoord.closeDispatcherForTest = { it.close() }
        controller.setLiveStateForTest(62L) { st ->
            st.copy(
                workspaceMode = WorkspaceMode.Live("https://hub.example.test", "hub-r6", ConnectionState.Online),
                activeWebDestination = null,
                machines = listOf(mBound),
            )
        }
        synchronized(runtime.hubStorageLock) {
            runtime.hubCoroutineScope = ctrlScope
        }
        controller.updateCustomPortDraft("m-bound", "8443", expectedHubGen = 62L)
        controller.updateCustomPathDraft("m-bound", "/secure-ui", expectedHubGen = 62L)
        controller.setCustomPortSecure("m-bound", true, expectedHubGen = 62L)
        controller.openCustomPort("m-bound", expectedHubGen = 62L)
        portCoord.awaitActiveJobsForTest()
        assertTrue("P2-09: Custom HTTPS preview must send secure=true", httpsWire.openCalls.last().secure)
        assertEquals("https://localhost:8443/secure-ui", controller.state.value.portPreview.activePreview?.displayUrl)

        r6Runtime.hubCoroutineScope?.cancel()
        ctrlScope.cancel()
    }

    @Test
    fun round7AuthorityRouteStreamingRelinkConcurrencyAndPreviewInvariants(): Unit = runBlocking {
        val ioDispatcher = StandardTestDispatcher()
        val ctrlScope = CoroutineScope(SupervisorJob() + Dispatchers.Unconfined)
        val controller = SpatialAppController(ctrlScope)
        val runtime = controller.runtimeForTest()
        val pairingCoord = controller.computerPairingCoordinatorForTest()
        val mgmtCoord = controller.machineManagementCoordinatorForTest()
        val portCoord = controller.portPreviewCoordinatorForTest()

        // 1. P1-03 & P1-01 wire contract: LiveSpatialComputerPairingWire streams `/api/v1/machines` with
        // `buffered = false`, forwards `expectedRoute` on ALL calls, and stops reading chunked >16 MiB streams early!
        val pinnedRoute = HubRoute(Endpoint("https://hub.example.test"), Health(ok = true, hubId = "hub-r7"))
        val recordedCalls = mutableListOf<Triple<String, Boolean, HubRoute?>>()
        val jsonType = "application/json; charset=utf-8".toMediaType()
        val wireContract = LiveSpatialComputerPairingWire(
            expectedRoute = pinnedRoute,
            requestFn = { path, method, _, buffered, route ->
                recordedCalls += Triple("$method $path", buffered, route)
                val bodyText = when {
                    path == "/api/v1/machines" -> """{"machines":[{"id":"m-1","name":"Mac","online":true}]}"""
                    path == "/api/v1/auth/pair-codes" -> """{"machine":"m-new","name":"Mac","pair_url":"https://hub.example.test/pair/abc","expires_at":"2026-12-30T00:00:00Z","added":true}"""
                    else -> """{"ok":true}"""
                }
                Response.Builder()
                    .request(Request.Builder().url("https://hub.example.test$path").build())
                    .protocol(Protocol.HTTP_1_1)
                    .code(200)
                    .message("OK")
                    .body(bodyText.toResponseBody(jsonType))
                    .build()
            },
            rosterFn = { throw ManagersUnsupported() },
        )
        assertEquals(listOf("m-1"), wireContract.machines().map { it.id })
        wireContract.add("Mac", ComputerOs.Mac, null)
        wireContract.again("m-1")
        wireContract.confirm("m-1")
        wireContract.reject("m-1")
        assertEquals(Triple("GET /api/v1/machines", false, pinnedRoute), recordedCalls[0])
        assertTrue("All LiveSpatialComputerPairingWire requests must forward pinned expectedRoute", recordedCalls.all { it.third === pinnedRoute })

        // Chunked (contentLength == -1L) 64 MiB stream must fail with page_too_large WITHOUT reading past ~16 MiB!
        val bytesRead = AtomicLong(0L)
        val hugeChunkedSource = object : Source {
            private val totalBytes = 64L * 1024L * 1024L
            override fun read(sink: Buffer, byteCount: Long): Long {
                val remaining = totalBytes - bytesRead.get()
                if (remaining <= 0L) return -1L
                val toWrite = minOf(byteCount, remaining, 8192L).toInt()
                sink.write(ByteArray(toWrite) { ' '.code.toByte() })
                bytesRead.addAndGet(toWrite.toLong())
                return toWrite.toLong()
            }
            override fun timeout(): Timeout = Timeout.NONE
            override fun close() = Unit
        }
        val chunkedBody = object : ResponseBody() {
            override fun contentType() = jsonType
            override fun contentLength(): Long = -1L
            override fun source(): BufferedSource = hugeChunkedSource.buffer()
        }
        try {
            LiveSpatialComputerPairingWire.decodeStrictMachinesBody(chunkedBody)
            fail("Expected page_too_large for chunked >16 MiB machines response")
        } catch (err: HubFailure) {
            assertEquals(HubError.Protocol, err.kind)
            assertEquals("page_too_large", err.code)
        }
        assertTrue(
            "Chunked oversized body must stop reading near 16 MiB (read=${bytesRead.get()})",
            bytesRead.get() <= LiveSpatialComputerPairingWire.MAX_MACHINES_SNAPSHOT_BYTES + 65_536L,
        )

        // 2. P1-01: Pre-wire decision cancellation on socket replacement AND pre-wire suspension race without collector!
        val r7Runtime = SpatialHubRuntime()
        synchronized(r7Runtime.hubStorageLock) {
            r7Runtime.lifecycleGen = 70L
            // Parent scope uses Unconfined while ioDispatcher is paused StandardTestDispatcher:
            // decision coroutine starts, suspends right at `withContext(ioDispatcher)` BEFORE validation/HTTP!
            r7Runtime.hubCoroutineScope = CoroutineScope(SupervisorJob() + Dispatchers.Unconfined)
            r7Runtime.attachedMachinesWorkbenches.add(1L)
        }
        var sockGen: Long? = 1L
        val mRej1 = testMachine("m-rej-1", name = "Rej 1", online = true, trust = "pending")
        val mRej2 = testMachine("m-rej-2", name = "Rej 2", online = true, trust = "pending")
        val r7State = MutableStateFlow(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("https://hub.example.test", "hub-r7", ConnectionState.Online),
                activeWebDestination = HubWebDestination.Machines,
                hubFeatures = setOf(MachinesAddFeature, MachineTrustFeature),
                machines = listOf(mRej1, mRej2),
            ),
        )
        val r7Wire = FakePairingWire().apply {
            rosterHandler = {
                ManagerRoster(
                    managers = listOf(HubManager(id = ManagerRoster.ASSISTANT_MANAGER, name = "Main", online = true, isDefault = true)),
                    defaultId = ManagerRoster.ASSISTANT_MANAGER,
                )
            }
        }
        val r7Pairing = SpatialComputerPairingCoordinator(
            runtime = r7Runtime,
            state = r7State,
            ioDispatcher = ioDispatcher,
        ).apply {
            wireOverride = r7Wire
            liveSocketGenerationOverrideForTest = { sockGen }
            autoLoopEnabled = false
            clock = { 1_000_000L }
        }
        synchronized(r7Runtime.hubStorageLock) {
            r7Pairing.onMachinesUpdatedLocked(listOf(mRej1, mRej2), sourceSocketGen = 1L)
        }
        // (a) Queue reject on gen 1 (suspended at withContext(ioDispatcher)), flip sockGen=2 WITHOUT collector!
        r7Pairing.answerInlinePending("m-rej-1", confirm = false, expectedHubGen = 70L)
        sockGen = 2L
        ioDispatcher.scheduler.advanceUntilIdle()
        assertTrue("P1-01: Pre-wire decision must abort inside ioDispatcher when socket gen flips 1 -> 2", r7Wire.rejectCalls.isEmpty())
        assertTrue(r7State.value.computerPairing.activeDecisionByMachine.isEmpty())

        // (b) Deliver gen-2 roster, queue reject on gen 2, then call onSocketHelloChangedLocked(gen=3) -> cancelled immediately!
        synchronized(r7Runtime.hubStorageLock) {
            r7Pairing.onSocketHelloChangedLocked(hubGen = 70L, connection = null, socketGen = 2L)
            r7Pairing.onMachinesUpdatedLocked(listOf(mRej1, mRej2), sourceSocketGen = 2L)
        }
        r7Pairing.answerInlinePending("m-rej-2", confirm = false, expectedHubGen = 70L)
        sockGen = 3L
        synchronized(r7Runtime.hubStorageLock) {
            r7Pairing.onSocketHelloChangedLocked(hubGen = 70L, connection = null, socketGen = 3L)
        }
        assertTrue("Pre-wire decision map must clear immediately on socket invalidation", r7State.value.computerPairing.activeDecisionByMachine.isEmpty())
        ioDispatcher.scheduler.advanceUntilIdle()
        assertTrue("P1-01: Cancelled pre-wire decision must never invoke reject()", r7Wire.rejectCalls.isEmpty())

        // 3. P2-01: Newly created (added=true) computer observed in intermediate roster then removed by another
        // device before delayed Add response arrives MUST NOT resurrect a revoked pairing code!
        synchronized(r7Runtime.hubStorageLock) {
            r7Pairing.onMachinesUpdatedLocked(emptyList(), sourceSocketGen = 3L)
        }
        r7State.value = r7State.value.copy(machines = emptyList())
        r7Pairing.openAddPanel(expectedHubGen = 70L)
        ioDispatcher.scheduler.advanceUntilIdle()
        val addNewEntered = CompletableDeferred<Unit>()
        val addNewGate = CompletableDeferred<Unit>()
        r7Wire.addHandler = { name, _, mgr ->
            addNewEntered.complete(Unit)
            withContext(NonCancellable) { addNewGate.await() }
            ComputerCode(
                machine = "m-brand-new",
                name = name,
                pairUrl = "https://hub.example.test/pair/brand-new-revoked",
                expiresAt = 2_000_000L,
                added = true,
                manager = mgr,
            )
        }
        r7Pairing.updateNameDraft("Brand New Mac", expectedHubGen = 70L)
        r7Pairing.submitAdd(expectedSessionToken = r7State.value.computerPairing.sessionToken, expectedHubGen = 70L)
        ioDispatcher.scheduler.runCurrent()
        addNewEntered.await()
        // Intermediate roster shows m-brand-new, then another device rejects it -> roster returns to empty!
        val mBrandNew = testMachine("m-brand-new", name = "Brand New Mac", online = false, trust = "pending", errorCode = "never_connected")
        r7State.value = r7State.value.copy(machines = listOf(mBrandNew))
        synchronized(r7Runtime.hubStorageLock) {
            r7Pairing.onMachinesUpdatedLocked(listOf(mBrandNew), sourceSocketGen = 3L)
        }
        r7State.value = r7State.value.copy(machines = emptyList())
        synchronized(r7Runtime.hubStorageLock) {
            r7Pairing.onMachinesUpdatedLocked(emptyList(), sourceSocketGen = 3L)
        }
        addNewGate.complete(Unit)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertNull("P2-01: Delayed added=true response after intermediate appearance & removal must not publish code", r7State.value.computerPairing.code)
        assertEquals(SpatialComputerPairingErrorKind.Failed, r7State.value.computerPairing.errorKind)

        // 4. P2-02: Routine ManagersEvent while Add is ALREADY on the wire MUST NOT discard the returned code!
        val mgrRaceEntered = CompletableDeferred<Unit>()
        val mgrRaceGate = CompletableDeferred<Unit>()
        r7Wire.addHandler = { name, _, mgr ->
            mgrRaceEntered.complete(Unit)
            withContext(NonCancellable) { mgrRaceGate.await() }
            ComputerCode(
                machine = "m-survived-mgr",
                name = name,
                pairUrl = "https://hub.example.test/pair/survived",
                expiresAt = 2_000_000L,
                added = true,
                manager = mgr,
            )
        }
        r7Pairing.updateNameDraft("Survived Mac", expectedHubGen = 70L)
        r7Pairing.submitAdd(expectedSessionToken = r7State.value.computerPairing.sessionToken, expectedHubGen = 70L)
        ioDispatcher.scheduler.runCurrent()
        mgrRaceEntered.await()
        // Routine ManagersEvent arrives while Add is already executing at the hub!
        synchronized(r7Runtime.hubStorageLock) {
            r7Pairing.onManagersChangedLocked(expectedHubGen = 70L)
        }
        mgrRaceGate.complete(Unit)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertEquals(
            "P2-02: Routine ManagersEvent must NOT discard an already-dispatched Add code",
            "https://hub.example.test/pair/survived",
            r7State.value.computerPairing.code?.pairUrl,
        )

        // 5. P2-03: Stale gen-1 trust completion on gen 2 MUST NOT stop gen 2's active waitingLoopJob!
        val loopDispatcher = StandardTestDispatcher()
        val loopRuntime = SpatialHubRuntime()
        synchronized(loopRuntime.hubStorageLock) {
            loopRuntime.lifecycleGen = 71L
            loopRuntime.hubCoroutineScope = CoroutineScope(SupervisorJob() + loopDispatcher)
            loopRuntime.attachedMachinesWorkbenches.add(1L)
        }
        var loopSockGen: Long? = 1L
        val mLoop = testMachine("m-loop", name = "Loop Box", online = true, trust = "pending")
        val loopState = MutableStateFlow(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("https://hub.example.test", "hub-r7", ConnectionState.Online),
                activeWebDestination = HubWebDestination.Machines,
                hubFeatures = setOf(MachinesAddFeature, MachineTrustFeature),
                machines = listOf(mLoop),
            ),
        )
        val loopConfirmEntered = CompletableDeferred<Unit>()
        val loopConfirmGate = CompletableDeferred<Unit>()
        val loopWire = FakePairingWire().apply {
            confirmHandler = {
                loopConfirmEntered.complete(Unit)
                withContext(NonCancellable) { loopConfirmGate.await() }
            }
        }
        val loopPairing = SpatialComputerPairingCoordinator(
            runtime = loopRuntime,
            state = loopState,
            ioDispatcher = loopDispatcher,
        ).apply {
            wireOverride = loopWire
            liveSocketGenerationOverrideForTest = { loopSockGen }
            autoLoopEnabled = true
            clock = { 1_000_000L }
        }
        synchronized(loopRuntime.hubStorageLock) {
            loopPairing.onMachinesUpdatedLocked(listOf(mLoop), sourceSocketGen = 1L)
        }
        loopPairing.openConfirmPanel("m-loop", expectedHubGen = 71L)
        assertTrue("Waiting loop should be active for open panel", loopPairing.isWaitingLoopActiveForTest())
        loopPairing.answerPanel(confirm = true, expectedMachineId = "m-loop", expectedSessionToken = loopState.value.computerPairing.sessionToken, expectedHubGen = 71L)
        loopDispatcher.scheduler.runCurrent()
        loopConfirmEntered.await()
        // Reconnect socket 1 -> 2 while panel still tracks m-loop and loop is active!
        loopSockGen = 2L
        synchronized(loopRuntime.hubStorageLock) {
            loopPairing.onSocketHelloChangedLocked(hubGen = 71L, connection = null, socketGen = 2L)
        }
        assertTrue("Waiting loop stays active across socket replacement", loopPairing.isWaitingLoopActiveForTest())
        loopConfirmGate.complete(Unit)
        loopDispatcher.scheduler.runCurrent()
        assertTrue(
            "P2-03: Stale gen-1 trust completion must NOT cancel gen-2 waitingLoopJob!",
            loopPairing.isWaitingLoopActiveForTest(),
        )
        loopRuntime.hubCoroutineScope?.cancel()

        // 6. P2-04: Closing panel while relink is ALREADY on the wire holds activeMachineOps exclusion until exit!
        val mRelinkHold = testMachine("m-rel-hold", name = "Relink Hold", online = false, trust = "pending", errorCode = "never_connected")
        r7State.value = r7State.value.copy(machines = listOf(mRelinkHold))
        synchronized(r7Runtime.hubStorageLock) {
            r7Pairing.onMachinesUpdatedLocked(listOf(mRelinkHold), sourceSocketGen = 3L)
        }
        val holdEntered = CompletableDeferred<Unit>()
        val holdGate = CompletableDeferred<Unit>()
        r7Wire.againHandler = { mid ->
            holdEntered.complete(Unit)
            withContext(NonCancellable) { holdGate.await() }
            ComputerCode(
                machine = mid,
                name = "Relink Hold",
                pairUrl = "https://hub.example.test/pair/late",
                expiresAt = 2_000_000L,
                added = false,
            )
        }
        r7Pairing.openConfirmPanel("m-rel-hold", expectedHubGen = 70L)
        r7Pairing.requestNewLink("m-rel-hold", r7State.value.computerPairing.sessionToken, expectedHubGen = 70L)
        ioDispatcher.scheduler.runCurrent()
        holdEntered.await()
        // Close the panel while wire.again() is STILL executing!
        r7Pairing.closePanel(expectedHubGen = 70L)
        assertEquals(
            "P2-04: Closing panel while relink is on the wire must retain relinkingMachineId exclusion",
            "m-rel-hold",
            r7State.value.computerPairing.relinkingMachineId,
        )
        r7Wire.rejectCalls.clear()
        r7Pairing.answerInlinePending("m-rel-hold", confirm = false, expectedHubGen = 70L)
        ioDispatcher.scheduler.runCurrent()
        assertTrue("P2-04: Conflicting reject must be blocked until in-flight relink wire call exits", r7Wire.rejectCalls.isEmpty())
        // Now let relink wire call finish -> exclusion releases and reject is admitted!
        holdGate.complete(Unit)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertNull(r7State.value.computerPairing.relinkingMachineId)
        r7Pairing.answerInlinePending("m-rel-hold", confirm = false, expectedHubGen = 70L)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertEquals(listOf("m-rel-hold"), r7Wire.rejectCalls)

        // 7. P2-06: 2 visible pending + 1 unlisted -> 429 too_many_pending -> unchanged 2-row refresh MUST NOT clear!
        val vis1 = testMachine("vis-1", name = "Vis 1", online = true, trust = "pending")
        val vis2 = testMachine("vis-2", name = "Vis 2", online = true, trust = "pending")
        r7State.value = r7State.value.copy(machines = listOf(vis1, vis2))
        synchronized(r7Runtime.hubStorageLock) {
            r7Pairing.onMachinesUpdatedLocked(listOf(vis1, vis2), sourceSocketGen = 3L)
        }
        r7Pairing.openAddPanel(expectedHubGen = 70L)
        ioDispatcher.scheduler.advanceUntilIdle()
        r7Wire.addHandler = { _, _, _ ->
            throw HubFailure(HubError.RateLimited, status = 429, code = "too_many_pending")
        }
        r7Pairing.updateNameDraft("Blocked Box", expectedHubGen = 70L)
        r7Pairing.submitAdd(expectedSessionToken = r7State.value.computerPairing.sessionToken, expectedHubGen = 70L)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertTrue(r7State.value.computerPairing.tooManyPending)
        // Unchanged 2-row refresh MUST KEEP tooManyPending = true!
        synchronized(r7Runtime.hubStorageLock) {
            r7Pairing.onMachinesUpdatedLocked(listOf(vis1, vis2), sourceSocketGen = 3L)
        }
        assertTrue(
            "P2-06: Unchanged 2-row visible refresh must NOT prematurely clear tooManyPending (unlisted pending may exist)",
            r7State.value.computerPairing.tooManyPending,
        )
        // Confirming vis-1 (so vis-1 leaves pending) DOES free capacity and clears tooManyPending!
        synchronized(r7Runtime.hubStorageLock) {
            r7Pairing.onMachinesUpdatedLocked(listOf(vis1.copy(trust = null), vis2), sourceSocketGen = 3L)
        }
        assertFalse("P2-06: Confirming a baseline pending machine clears tooManyPending", r7State.value.computerPairing.tooManyPending)

        // 8. P2-05 & P2-12: Pending-to-confirmed invalidates Wave 45 removePrompt, AND pending machines are
        // completely excluded from onlineMachines, onlineMachineIds, RemoteScreenTargets, and openRemoteScreenWindow!
        val mPendOnly = testMachine("m-p25", name = "Pending Only", online = true, trust = "pending")
        val pendOnlyUi = SpatialUiState(
            workspaceMode = WorkspaceMode.Live("https://hub.example.test", "hub-r7", ConnectionState.Online),
            machines = listOf(mPendOnly),
        )
        assertTrue("P2-12: onlineMachines must exclude pending machines", pendOnlyUi.onlineMachines.isEmpty())
        assertTrue("P2-12: onlineMachineIds must exclude pending machines", pendOnlyUi.onlineMachineIds.isEmpty())
        assertNull("P2-12: RemoteScreenTargets.defaultMachine must exclude pending machines", RemoteScreenTargets.defaultMachine(listOf(mPendOnly)))
        assertNull("P2-12: RemoteScreenTargets.machineForRequest(null) must exclude pending machines", RemoteScreenTargets.machineForRequest(pendOnlyUi, null))
        assertNull("P2-12: RemoteScreenTargets.machineForRequest(id) must exclude pending machines", RemoteScreenTargets.machineForRequest(pendOnlyUi, "m-p25"))

        val hubGen72 = 72L
        controller.setLiveStateForTest(hubGen72) { st ->
            st.copy(
                workspaceMode = WorkspaceMode.Live("https://hub.example.test", "hub-r7", ConnectionState.Online),
                activeWebDestination = HubWebDestination.Machines,
                hubFeatures = setOf(
                    MachinesAddFeature,
                    MachineTrustFeature,
                    SpatialMachineManagementModel.FEATURE_MACHINE_REMOVE,
                ),
                machines = listOf(mPendOnly),
            )
        }
        pairingCoord.wireOverride = FakePairingWire()
        pairingCoord.liveSocketGenerationOverrideForTest = { 1L }
        pairingCoord.autoLoopEnabled = false
        mgmtCoord.liveSocketGenerationOverrideForTest = { 1L }
        synchronized(runtime.hubStorageLock) {
            runtime.hubCoroutineScope = ctrlScope
            mgmtCoord.onSocketReconnectedLocked(hubGen72, null, readySockGen = 1L)
            mgmtCoord.markSocketReadyLocked(hubGen72, null, readySockGen = 1L)
        }
        controller.reconcileLiveSnapshotForTest(machines = listOf(mPendOnly), sourceSocketGen = 1L)
        // P2-12: Companion Remote Screen launch refuses pending computer!
        controller.openRemoteScreenWindow(context = null, machine = mPendOnly, expectedHubGen = hubGen72)
        assertTrue(controller.state.value.remoteScreenTargets.isEmpty())
        // P2-05: Open Wave 45 remove prompt on pending m-p25 -> confirm m-p25 -> prompt MUST invalidate!
        controller.openRemoveMachineConfirm("m-p25", expectedHubGen = hubGen72)
        assertNotNull(controller.state.value.machineManagement.removePrompt)
        assertTrue(controller.state.value.machineManagement.removePrompt!!.pending)
        pairingCoord.answerInlinePending("m-p25", confirm = true, expectedHubGen = hubGen72)
        pairingCoord.awaitActiveJobsForTest()
        assertFalse(controller.state.value.machines.first { it.id == "m-p25" }.pending)
        assertNull(
            "P2-05: Confirming a pending computer MUST invalidate its prior Wave 45 removal prompt!",
            controller.state.value.machineManagement.removePrompt,
        )

        // 9. P2-07: Asynchronous DELAYED closeDispatcherForTest proves <= 1 bound listener during rapid replacement!
        val mPort = testMachine("m-p7", name = "Port Box", online = true, hostname = "portbox.local")
        r7State.value = r7State.value.copy(machines = listOf(mPort))
        val pendingCloses = mutableListOf<Closeable>()
        val boundNow = AtomicInteger(0)
        var maxBound = 0
        val r7PortCoord = SpatialPortPreviewCoordinator(
            runtime = r7Runtime,
            state = r7State,
            ioDispatcher = ioDispatcher,
            demoStringsProvider = ::testDemoStrings,
        ).apply {
            openerFactoryForTest = {
                val bound = java.util.concurrent.atomic.AtomicBoolean(false)
                object : SpatialPortPreviewWire {
                    override suspend fun open(
                        machineId: String,
                        port: Int,
                        path: String,
                        secure: Boolean,
                        listed: Boolean,
                    ): String {
                        if (bound.compareAndSet(false, true)) {
                            val c = boundNow.incrementAndGet()
                            if (c > maxBound) maxBound = c
                        }
                        return "http://127.0.0.1:${42000 + (port % 1000)}$path"
                    }
                    override suspend fun probe(machineId: String, port: Int): PortProbe = PortProbe(true, "App")
                    override fun close() {
                        if (bound.compareAndSet(true, false)) {
                            boundNow.decrementAndGet()
                        }
                    }
                }
            }
            // Asynchronous delayed close: queue Closeable without executing close() yet!
            closeDispatcherForTest = { closeable -> pendingCloses += closeable }
        }
        // Open A (3001) -> binds listener #1.
        r7PortCoord.openPortPreview("m-p7", 3001, expectedHubGen = 70L)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertEquals(1, boundNow.get())
        assertEquals(1, maxBound)
        // Immediately replace with B (3002), then C (3003) BEFORE A's delayed close completes!
        r7PortCoord.openPortPreview("m-p7", 3002, expectedHubGen = 70L)
        ioDispatcher.scheduler.runCurrent()
        assertEquals("P2-07: B must wait for A's async close before binding", 1, boundNow.get())
        assertEquals(1, maxBound)
        r7PortCoord.openPortPreview("m-p7", 3003, expectedHubGen = 70L)
        ioDispatcher.scheduler.runCurrent()
        assertEquals("P2-07: C must wait for A and B closes before binding", 1, boundNow.get())
        assertEquals(1, maxBound)
        // Drain delayed closes -> C binds strictly AFTER A released -> maxBound stays 1!
        while (pendingCloses.isNotEmpty()) {
            pendingCloses.removeAt(0).close()
        }
        ioDispatcher.scheduler.advanceUntilIdle()
        assertEquals(1, boundNow.get())
        assertEquals("P2-07: Concurrent bound listeners must NEVER exceed 1 even under delayed async close", 1, maxBound)
        assertEquals(3003, r7State.value.portPreview.activePreview?.remotePort)

        // 10. P2-08 & P2-09: Symmetric presence versioning (older open cannot overwrite newer probe) AND
        // draft change / PortGone open clears stale committed custom-probe feedback!
        val open4001Entered = CompletableDeferred<Unit>()
        val open4001Gate = CompletableDeferred<Unit>()
        val open4002Entered = CompletableDeferred<Unit>()
        val open4002Gate = CompletableDeferred<Unit>()
        r7PortCoord.openerFactoryForTest = null
        r7PortCoord.closeDispatcherForTest = { it.close() }
        val r7PortWire = FakePortWire().apply {
            openHandler = { call ->
                when (call.port) {
                    4001 -> {
                        open4001Entered.complete(Unit)
                        withContext(NonCancellable) { open4001Gate.await() }
                        "http://127.0.0.1:44001/"
                    }
                    4002 -> {
                        open4002Entered.complete(Unit)
                        withContext(NonCancellable) { open4002Gate.await() }
                        throw PortGone(4002)
                    }
                    3000 -> throw PortGone(3000)
                    else -> "http://127.0.0.1:44099/"
                }
            }
            probeHandler = { _, port ->
                when (port) {
                    4001 -> PortProbe(listening = false, title = null)
                    4002 -> PortProbe(listening = true, title = "Fresh App")
                    3000 -> PortProbe(listening = true, title = "Old App")
                    else -> PortProbe(listening = false, title = null)
                }
            }
        }
        r7PortCoord.wireOverride = r7PortWire
        // (a) P2-08: Delayed older open(4001) finishes AFTER newer negative probe(4001) -> presence stays listening=false!
        r7PortCoord.openPortPreview("m-p7", 4001, listed = false, expectedHubGen = 70L)
        ioDispatcher.scheduler.runCurrent()
        open4001Entered.await()
        r7PortCoord.probePort("m-p7", 4001, force = true, expectedHubGen = 70L)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertFalse(r7State.value.portPreview.presenceByKey["m-p7:4001"]!!.listening)
        open4001Gate.complete(Unit)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertFalse(
            "P2-08: Older open success must NOT overwrite newer negative probe presence",
            r7State.value.portPreview.presenceByKey["m-p7:4001"]!!.listening,
        )
        // (b) P2-08: Delayed older PortGone open(4002) finishes AFTER newer positive probe(4002) -> presence stays listening=true!
        r7PortCoord.openPortPreview("m-p7", 4002, listed = false, expectedHubGen = 70L)
        ioDispatcher.scheduler.runCurrent()
        open4002Entered.await()
        r7PortCoord.probePort("m-p7", 4002, force = true, expectedHubGen = 70L)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertTrue(r7State.value.portPreview.presenceByKey["m-p7:4002"]!!.listening)
        open4002Gate.complete(Unit)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertTrue(
            "P2-08: Older PortGone open must NOT overwrite newer positive probe presence",
            r7State.value.portPreview.presenceByKey["m-p7:4002"]!!.listening,
        )
        assertFalse(r7State.value.portPreview.presenceByKey["m-p7:4002"]!!.confirmedGone)

        // (c) P2-09: Probe 3000 -> edit draft to 8000 clears committed feedback immediately!
        r7PortCoord.updateCustomPortDraft("m-p7", "3000", expectedHubGen = 70L)
        r7PortCoord.probeCustomPort("m-p7", expectedHubGen = 70L)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertEquals(3000, r7State.value.portPreview.probeFeedbackByMachine["m-p7"]?.port)
        r7PortCoord.updateCustomPortDraft("m-p7", "8000", expectedHubGen = 70L)
        assertNull(
            "P2-09: Editing custom port draft must immediately clear committed probe feedback",
            r7State.value.portPreview.probeFeedbackByMachine["m-p7"],
        )
        // Re-probe 3000 -> open 3000 returns PortGone -> stale positive feedback is cleared!
        r7PortCoord.updateCustomPortDraft("m-p7", "3000", expectedHubGen = 70L)
        r7PortCoord.probeCustomPort("m-p7", expectedHubGen = 70L)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertTrue(r7State.value.portPreview.probeFeedbackByMachine["m-p7"]?.listening == true)
        r7PortCoord.openCustomPort("m-p7", expectedHubGen = 70L)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertEquals(SpatialPortPreviewErrorKind.PortGone, r7State.value.portPreview.activePreview?.errorKind)
        assertNull(
            "P2-09: Opening port 3000 that fails with PortGone must not leave contradicting positive feedback",
            r7State.value.portPreview.probeFeedbackByMachine["m-p7"],
        )

        r7Runtime.hubCoroutineScope?.cancel()
        ctrlScope.cancel()
    }

    @Test
    fun round8MutualExclusionPersistentJoinHistoryTrustAckBoundedSnapshotsEventProvenanceAndPreviewOrder(): Unit = runBlocking {
        val ioDispatcher = StandardTestDispatcher()
        val ctrlScope = CoroutineScope(SupervisorJob() + Dispatchers.Unconfined)
        val controller = SpatialAppController(ctrlScope)
        val runtime = controller.runtimeForTest()
        val pairingCoord = controller.computerPairingCoordinatorForTest()
        val mgmtCoord = controller.machineManagementCoordinatorForTest()
        val portCoord = controller.portPreviewCoordinatorForTest()
        val sendCoord = controller.messageSendCoordinatorForTest()
        val jsonType = "application/json; charset=utf-8".toMediaType()

        // 1. P1-01: RemoteScreenTargets.resolve() refuses pending machines even with valid RemoteScreenCredentials
        // AND even when a cached target exists (restored window / cold-start fallback)!
        val mPendingScreen = testMachine("m-pend-rs", name = "Pending Screen", online = true, trust = "pending")
        val pendRsState = SpatialUiState(
            workspaceMode = WorkspaceMode.Live("https://hub.example.test", "hub-r8", ConnectionState.Online),
            machines = listOf(mPendingScreen),
            remoteScreenCredentials = RemoteScreenCredentials(hubUrl = "https://hub.example.test", bearerToken = "tok"),
            remoteScreenTargets = mapOf("m-pend-rs" to RemoteScreenTarget("m-pend-rs", "Pending Screen", "darwin")),
            activeRemoteScreenMachineId = "m-pend-rs",
        )
        assertNull(
            "P1-01: RemoteScreenTargets.resolve() must reject pending machine even with credentials & cached target",
            RemoteScreenTargets.resolve(pendRsState, "m-pend-rs"),
        )
        assertNull(
            "P1-01: RemoteScreenTargets.resolveUnbound() must reject pending machine",
            RemoteScreenTargets.resolveUnbound(pendRsState),
        )

        // 2. P1-02: Shared destructive exclusion between Wave 45 DELETE and Wave 46 confirm/reject/relink (BOTH orderings)!
        val hubGen = 80L
        val mRace = testMachine("m-race-r8", name = "Race Box", online = true, trust = "pending")
        val deleteEntered = CompletableDeferred<Unit>()
        val deleteGate = CompletableDeferred<Unit>()
        val mgmtWire = object : SpatialMachineManagementWire {
            val removeCalls = java.util.Collections.synchronizedList(mutableListOf<String>())
            override suspend fun remove(machineId: String): persona.core.contracts.api.MachineRemoveResult {
                removeCalls += machineId
                deleteEntered.complete(Unit)
                withContext(NonCancellable) { deleteGate.await() }
                return persona.core.contracts.api.MachineRemoveResult(restartRequired = false)
            }
            override suspend fun rename(machineId: String, name: String): String = name
            override suspend fun reconnect(machineId: String) = Unit
            override suspend fun deploy(machineId: String) = Unit
            override suspend fun herdr(machineId: String) = throw UnsupportedOperationException()
            override suspend fun startHerdr(machineId: String) = throw UnsupportedOperationException()
            override suspend fun gatewayQuotas() = throw UnsupportedOperationException()
            override suspend fun launchers(machineId: String) = throw UnsupportedOperationException()
            override suspend fun launcherQuota(machineId: String, name: String, refresh: Boolean) = throw UnsupportedOperationException()
        }
        val pairWire = FakePairingWire()
        mgmtCoord.wireOverride = mgmtWire
        mgmtCoord.liveSocketGenerationOverrideForTest = { 1L }
        pairingCoord.wireOverride = pairWire
        pairingCoord.liveSocketGenerationOverrideForTest = { 1L }
        pairingCoord.autoLoopEnabled = false
        controller.setLiveStateForTest(hubGen) { st ->
            st.copy(
                workspaceMode = WorkspaceMode.Live("https://hub.example.test", "hub-r8", ConnectionState.Online),
                activeWebDestination = HubWebDestination.Machines,
                hubFeatures = setOf(
                    MachinesAddFeature,
                    MachineTrustFeature,
                    SpatialMachineManagementModel.FEATURE_MACHINE_REMOVE,
                ),
                machines = listOf(mRace),
            )
        }
        synchronized(runtime.hubStorageLock) {
            runtime.hubCoroutineScope = ctrlScope
            mgmtCoord.onSocketReconnectedLocked(hubGen, null, readySockGen = 1L)
            mgmtCoord.markSocketReadyLocked(hubGen, null, readySockGen = 1L)
        }
        controller.reconcileLiveSnapshotForTest(machines = listOf(mRace), sourceSocketGen = 1L)
        // (a) Start Wave 45 DELETE and hold it on the wire -> Wave 46 confirm MUST be blocked!
        controller.openRemoveMachineConfirm("m-race-r8", expectedHubGen = hubGen)
        val confirmTok = controller.state.value.machineManagement.removePrompt!!.confirmToken
        controller.confirmRemoveMachine("m-race-r8", confirmTok, expectedHubGen = hubGen)
        withTimeout(5_000L) { deleteEntered.await() }
        pairingCoord.answerInlinePending("m-race-r8", confirm = true, expectedHubGen = hubGen)
        assertFalse(
            "P1-02 & P2-09: Wave 46 confirm must be rejected synchronously while Wave 45 DELETE is active",
            "m-race-r8" in controller.state.value.computerPairing.activeDecisionByMachine,
        )
        pairingCoord.awaitActiveJobsForTest()
        assertTrue("P1-02 & P2-09: Wave 46 confirm must never reach wire while Wave 45 DELETE is active", pairWire.confirmCalls.isEmpty())
        deleteGate.complete(Unit)
        controller.awaitMachineManagementJobsForTest()
        assertEquals(listOf("m-race-r8"), mgmtWire.removeCalls.toList())

        // (b) Reverse ordering: start Wave 46 confirm and hold it -> Wave 45 confirmRemove MUST be blocked!
        val mRace2 = testMachine("m-race-r8-2", name = "Race Box 2", online = true, trust = "pending")
        val cnfEntered = CompletableDeferred<Unit>()
        val cnfGate = CompletableDeferred<Unit>()
        pairWire.confirmHandler = {
            cnfEntered.complete(Unit)
            withContext(NonCancellable) { cnfGate.await() }
        }
        controller.reconcileLiveSnapshotForTest(machines = listOf(mRace2), sourceSocketGen = 1L)
        controller.openRemoveMachineConfirm("m-race-r8-2", expectedHubGen = hubGen)
        val confirmTok2 = controller.state.value.machineManagement.removePrompt!!.confirmToken
        pairingCoord.answerInlinePending("m-race-r8-2", confirm = true, expectedHubGen = hubGen)
        withTimeout(5_000L) { cnfEntered.await() }
        mgmtWire.removeCalls.clear()
        controller.confirmRemoveMachine("m-race-r8-2", confirmTok2, expectedHubGen = hubGen)
        assertFalse(
            "P1-02 & P2-09: Wave 45 DELETE must be rejected synchronously while Wave 46 confirm is active",
            controller.state.value.machineManagement.removePrompt?.removing == true,
        )
        controller.awaitMachineManagementJobsForTest()
        assertTrue("P1-02 & P2-09: Wave 45 DELETE must never reach wire while Wave 46 confirm is active", mgmtWire.removeCalls.isEmpty())
        cnfGate.complete(Unit)
        pairingCoord.awaitActiveJobsForTest()

        // 3. P1-03: Persistent join history survives closing and reopening the confirmation panel!
        val mJoinPersist = testMachine("m-jp", name = "Joined Once", online = false, trust = "pending", errorCode = "never_connected")
        controller.reconcileLiveSnapshotForTest(machines = listOf(mJoinPersist), sourceSocketGen = 1L)
        pairingCoord.openConfirmPanel("m-jp", expectedHubGen = hubGen)
        // Reconcile online roster containing m-jp, then offline roster again reporting never_connected!
        controller.reconcileLiveSnapshotForTest(machines = listOf(mJoinPersist.copy(online = true, errorCode = null)), sourceSocketGen = 1L)
        controller.reconcileLiveSnapshotForTest(machines = listOf(mJoinPersist), sourceSocketGen = 1L)
        assertTrue(controller.state.value.computerPairing.joinedOnline)
        // Close and reopen the confirmation panel -> joinedOnline MUST STILL be true and relink MUST remain blocked!
        pairingCoord.closePanel(expectedHubGen = hubGen)
        pairingCoord.openConfirmPanel("m-jp", expectedHubGen = hubGen)
        assertTrue(
            "P1-03: Reopening confirmation panel MUST preserve observed join history",
            controller.state.value.computerPairing.joinedOnline,
        )
        assertFalse(
            SpatialComputerPairingModel.canRelinkTarget(
                workspaceMode = controller.state.value.workspaceMode,
                hubFeatures = controller.state.value.hubFeatures,
                state = controller.state.value.computerPairing,
                machine = mJoinPersist,
                stage = SpatialComputerPairingStage.Offline,
            ),
        )
        pairWire.againCalls.clear()
        pairingCoord.requestNewLink("m-jp", controller.state.value.computerPairing.sessionToken, expectedHubGen = hubGen)
        pairingCoord.awaitActiveJobsForTest()
        assertTrue("P1-03: requestNewLink must refuse after close+reopen once online join was observed", pairWire.againCalls.isEmpty())

        // 4. P1-04: LiveSpatialComputerPairingWire confirm/reject reject invalid/missing `{"ok":true}` acknowledgements
        // and coordinator refuses local mutation while requesting authoritative refresh!
        for (badBody in listOf("""{"ok":false}""", """{"ok":"true"}""", "{}", "", "<html>502</html>")) {
            val badWire = LiveSpatialComputerPairingWire(
                expectedRoute = null,
                requestFn = { path, _, _, _, _ ->
                    Response.Builder()
                        .request(Request.Builder().url("https://hub.example.test$path").build())
                        .protocol(Protocol.HTTP_1_1)
                        .code(200)
                        .message("OK")
                        .body(badBody.toResponseBody(jsonType))
                        .build()
                },
                rosterFn = { throw ManagersUnsupported() },
            )
            try {
                badWire.confirm("m-ack")
                fail("P1-04: confirm must reject invalid ack body: $badBody")
            } catch (err: HubFailure) {
                assertEquals(HubError.Protocol, err.kind)
            }
            try {
                badWire.reject("m-ack")
                fail("P1-04: reject must reject invalid ack body: $badBody")
            } catch (err: HubFailure) {
                assertEquals(HubError.Protocol, err.kind)
            }
        }
        val mAck = testMachine("m-ack", name = "Ack Box", online = true, trust = "pending")
        val refreshRequests = AtomicInteger(0)
        val refreshTriggered = CompletableDeferred<Unit>()
        controller.snapshotRefreshOverrideForTest = { _, _ ->
            refreshRequests.incrementAndGet()
            refreshTriggered.complete(Unit)
        }
        controller.reconcileLiveSnapshotForTest(machines = listOf(mAck), sourceSocketGen = 1L)
        pairingCoord.wireOverride = LiveSpatialComputerPairingWire(
            expectedRoute = null,
            requestFn = { path, _, _, _, _ ->
                Response.Builder()
                    .request(Request.Builder().url("https://hub.example.test$path").build())
                    .protocol(Protocol.HTTP_1_1)
                    .code(200)
                    .message("OK")
                    .body("""{"ok":false}""".toResponseBody(jsonType))
                    .build()
            },
            rosterFn = { throw ManagersUnsupported() },
        )
        pairingCoord.openConfirmPanel("m-ack", expectedHubGen = hubGen)
        pairingCoord.answerPanel(
            confirm = true,
            expectedMachineId = "m-ack",
            expectedSessionToken = controller.state.value.computerPairing.sessionToken,
            expectedHubGen = hubGen,
        )
        pairingCoord.awaitActiveJobsForTest()
        withTimeout(5_000L) { refreshTriggered.await() }
        assertTrue("P1-04: Malformed trust ack must NOT confirm machine locally", controller.state.value.machines.first { it.id == "m-ack" }.pending)
        assertNull("P1-04: Malformed trust ack must NOT publish Confirmed outcome", controller.state.value.computerPairing.outcome)
        assertTrue("P1-04 & P2-5: Uncertain protocol trust error must request authoritative snapshot refresh", refreshRequests.get() >= 1)

        // 5. P1-05 & P2-01: Ordinary live snapshot GET rejects `{}` (missing machines) and preserves valid roster/preview!
        val liveConn = OkHttpHubConnection(
            config = HubConnectionConfig(
                hubId = "hub-r8",
                fingerprint = null,
                token = "tok",
                endpoints = emptyList(),
                version = "test",
            ),
            initialNetwork = HubNetwork(id = "test"),
            connectOnCreation = false,
        )
        try {
            val mKeep = testMachine("m-keep", name = "Keep Box", online = true)
            controller.setLiveStateForTest(hubGen) { st ->
                st.copy(
                    workspaceMode = WorkspaceMode.Live("https://hub.example.test", "hub-r8", ConnectionState.Online),
                    machines = listOf(mKeep),
                    remoteScreenTargets = mapOf("m-keep" to RemoteScreenTarget("m-keep", "Keep Box", "darwin")),
                )
            }
            portCoord.wireOverride = FakePortWire()
            portCoord.closeDispatcherForTest = { it.close() }
            portCoord.openPortPreview("m-keep", 5173, expectedHubGen = hubGen)
            portCoord.awaitActiveJobsForTest()
            assertEquals("m-keep", controller.state.value.portPreview.activePreview?.machineId)
            // P2-10: Give the snapshot integration test a stable authenticated socket generation AND
            // verify a valid-snapshot positive control first so `{}` rejection is genuinely exercised!
            controller.connectionCoordinatorForTest().liveSocketGenerationOverrideForTest = { 1L }
            synchronized(runtime.hubStorageLock) {
                runtime.activeLiveConnection = liveConn
            }
            val hubScope = persona.core.contracts.HubScope("hub-r8", "gen-1")
            val validEnvelopeWire = LiveSpatialComputerPairingWire(
                expectedRoute = null,
                requestFn = { path, _, _, buffered, _ ->
                    assertFalse("P1-05: Ordinary snapshot machine GET must pass buffered=false", buffered)
                    Response.Builder()
                        .request(Request.Builder().url("https://hub.example.test$path").build())
                        .protocol(Protocol.HTTP_1_1)
                        .code(200)
                        .message("OK")
                        .body("""{"machines":[{"id":"m-keep","name":"Keep Box Verified","kind":"link","online":true}]}""".toResponseBody(jsonType))
                        .build()
                },
                rosterFn = { throw ManagersUnsupported() },
            )
            controller.connectionCoordinatorForTest().machinesSnapshotFetcherForTest = { _, _ -> validEnvelopeWire.machines() }
            controller.connectionCoordinatorForTest().refreshLiveSnapshot(
                hubGen = hubGen,
                connection = liveConn,
                hubScope = hubScope,
                childScope = ctrlScope,
                chatTransport = persona.core.hub.HubChatTransport(liveConn),
                messageTransport = persona.core.hub.HttpMessageTransport(hubScope, liveConn, ctrlScope),
                terminalTransport = persona.core.hub.HubTerminalTransport(liveConn),
                inboxTransport = persona.core.hub.HttpInboxAssistantTransport("hub-r8", liveConn) { true },
            )
            assertEquals(
                "P2-10 positive control: Valid snapshot on authenticated socket gen 1 MUST commit",
                "Keep Box Verified",
                controller.state.value.machines.firstOrNull { it.id == "m-keep" }?.name,
            )

            val emptyEnvelopeWire = LiveSpatialComputerPairingWire(
                expectedRoute = null,
                requestFn = { path, _, _, buffered, _ ->
                    assertFalse("P1-05: Ordinary snapshot machine GET must pass buffered=false", buffered)
                    Response.Builder()
                        .request(Request.Builder().url("https://hub.example.test$path").build())
                        .protocol(Protocol.HTTP_1_1)
                        .code(200)
                        .message("OK")
                        .body("{}".toResponseBody(jsonType))
                        .build()
                },
                rosterFn = { throw ManagersUnsupported() },
            )
            controller.connectionCoordinatorForTest().machinesSnapshotFetcherForTest = { _, _ -> emptyEnvelopeWire.machines() }
            controller.connectionCoordinatorForTest().refreshLiveSnapshot(
                hubGen = hubGen,
                connection = liveConn,
                hubScope = hubScope,
                childScope = ctrlScope,
                chatTransport = persona.core.hub.HubChatTransport(liveConn),
                messageTransport = persona.core.hub.HttpMessageTransport(hubScope, liveConn, ctrlScope),
                terminalTransport = persona.core.hub.HubTerminalTransport(liveConn),
                inboxTransport = persona.core.hub.HttpInboxAssistantTransport("hub-r8", liveConn) { true },
            )
            assertEquals("P2-01 & P2-10: Malformed `{}` snapshot must preserve last valid machines", listOf("m-keep"), controller.state.value.machines.map { it.id })
            assertEquals("Keep Box Verified", controller.state.value.machines.first().name)
            assertEquals("P2-01 & P2-10: Malformed `{}` snapshot must preserve active port preview", "m-keep", controller.state.value.portPreview.activePreview?.machineId)
            assertTrue("P2-01 & P2-10: Malformed `{}` snapshot must preserve Remote Screen target", "m-keep" in controller.state.value.remoteScreenTargets)
            controller.connectionCoordinatorForTest().machinesSnapshotFetcherForTest = null
            controller.connectionCoordinatorForTest().liveSocketGenerationOverrideForTest = null

            // 6. P1-06: Event-stream MachinesEvent from socket A cannot be stamped with socket B's generation!
            var liveGen: Long? = 1L
            mgmtCoord.liveSocketGenerationOverrideForTest = { liveGen }
            pairingCoord.wireOverride = pairWire
            pairingCoord.liveSocketGenerationOverrideForTest = { liveGen }
            val mProv = testMachine("m-prov", name = "Prov Box", online = true, trust = "pending")
            controller.setLiveStateForTest(hubGen) { st -> st.copy(machines = listOf(mProv)) }
            synchronized(runtime.hubStorageLock) {
                mgmtCoord.onSocketReconnectedLocked(hubGen, liveConn, readySockGen = 1L)
                mgmtCoord.markSocketReadyLocked(hubGen, liveConn, readySockGen = 1L)
                mgmtCoord.onEventStreamHelloDeliveredLocked(hubGen, liveConn, socketGen = 1L)
                pairingCoord.onSocketHelloChangedLocked(hubGen, liveConn, socketGen = 1L)
            }
            // Rotate live socket from 1 -> 2 WITHOUT delivering socket 2's event-stream Hello!
            liveGen = 2L
            synchronized(runtime.hubStorageLock) {
                pairingCoord.onSocketHelloChangedLocked(hubGen, liveConn, socketGen = 2L)
            }
            // Deliver a delayed MachinesEvent from socket 1 -> dispatcher MUST reject it, NOT stamp gen 2!
            controller.eventDispatcherForTest().liveConnectionStateOverrideForTest = { ConnectionState.Online }
            controller.applyServerEventForTest(MachinesEvent(listOf(mProv)), expectedHubGen = hubGen)
            pairWire.confirmCalls.clear()
            pairingCoord.answerInlinePending("m-prov", confirm = true, expectedHubGen = hubGen)
            pairingCoord.awaitActiveJobsForTest()
            assertTrue(
                "P1-06: Delayed prior-socket MachinesEvent must NOT establish gen-2 pairing authority",
                pairWire.confirmCalls.isEmpty(),
            )

            // 7. P2-04: New Agent target becoming pending during suspended directory discovery MUST abort before start()!
            val mTrustToPend = testMachine("m-agent-pend", name = "Agent Box", online = true, trust = null)
            controller.setLiveStateForTest(hubGen) { st ->
                st.copy(
                    workspaceMode = WorkspaceMode.Live("https://hub.example.test", "hub-r8", ConnectionState.Online),
                    machines = listOf(mTrustToPend),
                    startingQuickAgent = false,
                )
            }
            synchronized(runtime.hubStorageLock) {
                runtime.activeHubId = "hub-r8"
                runtime.activeToken = "tok"
                runtime.activeHubUrl = "https://hub.example.test"
            }
            val dirEntered = CompletableDeferred<Unit>()
            val dirGate = CompletableDeferred<Unit>()
            val startCalls = AtomicInteger(0)
            sendCoord.quickAgentCreationOpsFactoryForTest = { _ ->
                object : SpatialMessageSendCoordinator.QuickAgentCreationOps {
                    override suspend fun launcherList(machineId: String, host: String?) = AssistantLaunchers(emptyList())
                    override suspend fun directories(machineId: String, path: String): AgentDirectories {
                        dirEntered.complete(Unit)
                        withContext(NonCancellable) { dirGate.await() }
                        return AgentDirectories(path = "/tmp", entries = emptyList(), recent = emptyList())
                    }
                    override suspend fun start(request: AgentStartRequest, operationId: String): AgentStartResult {
                        // P2-10: Count unconditionally at method entry so an accidental start() call is ALWAYS caught!
                        startCalls.incrementAndGet()
                        return AgentStartResult.Unknown
                    }
                }
            }
            controller.startQuickAgentSession(machineId = "m-agent-pend", expectedHubGen = hubGen)
            withTimeout(5_000L) { dirEntered.await() }
            // Machine becomes pending while directory discovery is suspended!
            controller.setLiveStateForTest(hubGen) { st ->
                st.copy(machines = listOf(mTrustToPend.copy(trust = "pending")))
            }
            val doneCleared = CompletableDeferred<Unit>()
            val watchJob = ctrlScope.launch(Dispatchers.Unconfined) {
                controller.state.collect { st ->
                    if (!st.startingQuickAgent) doneCleared.complete(Unit)
                }
            }
            try {
                dirGate.complete(Unit)
                withTimeout(5_000L) { doneCleared.await() }
            } finally {
                watchJob.cancel()
            }
            assertEquals("P2-04: creator.start() must NEVER run after target becomes pending mid-preparation", 0, startCalls.get())
            assertFalse(controller.state.value.startingQuickAgent)
            sendCoord.quickAgentCreationOpsFactoryForTest = null
        } finally {
            synchronized(runtime.hubStorageLock) {
                runtime.activeLiveConnection = null
            }
            liveConn.close()
        }

        // 8. P2-02, P2-03 (Ordering 1), & P2-09: Empty modern roster fails closed, same-name Add waits behind
        // active rejection, and delayed 429 after capacity release does NOT show obsolete blocking list!
        val r8Runtime = SpatialHubRuntime()
        synchronized(r8Runtime.hubStorageLock) {
            r8Runtime.lifecycleGen = 81L
            r8Runtime.hubCoroutineScope = CoroutineScope(SupervisorJob() + ioDispatcher)
            r8Runtime.attachedMachinesWorkbenches.add(1L)
        }
        val r8State = MutableStateFlow(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("https://hub.example.test", "hub-r8", ConnectionState.Online),
                activeWebDestination = HubWebDestination.Machines,
                hubFeatures = setOf(MachinesAddFeature, MachineTrustFeature),
                machines = emptyList(),
            ),
        )
        val r8Wire = FakePairingWire().apply {
            // Empty modern roster `{}` / `{"managers":[]}` (zero installed, zero installing)
            rosterHandler = { ManagerRoster(managers = emptyList(), defaultId = "") }
        }
        val r8Pairing = SpatialComputerPairingCoordinator(r8Runtime, r8State, ioDispatcher = ioDispatcher).apply {
            wireOverride = r8Wire
            liveSocketGenerationOverrideForTest = { 1L }
            autoLoopEnabled = false
            clock = { 1_000_000L }
        }
        r8Pairing.openAddPanel(expectedHubGen = 81L)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertEquals("P2-02: Empty modern roster must transition to Failed, not Ready", SpatialRosterLoadState.Failed, r8State.value.computerPairing.rosterLoadState)
        r8Pairing.updateNameDraft("Unscoped Box", expectedHubGen = 81L)
        r8Pairing.submitAdd(expectedSessionToken = r8State.value.computerPairing.sessionToken, expectedHubGen = 81L)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertTrue("P2-02: Empty modern roster must NEVER authorize unscoped Add", r8Wire.addCalls.isEmpty())

        // Restore valid roster for P2-03 Ordering 1 & P2-09!
        r8Wire.rosterHandler = {
            ManagerRoster(
                managers = listOf(HubManager(id = ManagerRoster.ASSISTANT_MANAGER, name = "Main", online = true, isDefault = true)),
                defaultId = ManagerRoster.ASSISTANT_MANAGER,
            )
        }
        r8Pairing.retryLoadRoster(expectedHubGen = 81L)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertEquals(SpatialRosterLoadState.Ready, r8State.value.computerPairing.rosterLoadState)

        // P2-03 Ordering 1: Inline rejection of LabBox in flight -> Add("LabBox") MUST be blocked before dispatch!
        val mLab = testMachine("m-lab", name = "LabBox", online = false, trust = "pending", errorCode = "never_connected")
        r8State.value = r8State.value.copy(machines = listOf(mLab))
        synchronized(r8Runtime.hubStorageLock) {
            r8Pairing.onMachinesUpdatedLocked(listOf(mLab), sourceSocketGen = 1L)
        }
        val rejEntered = CompletableDeferred<Unit>()
        val rejGate = CompletableDeferred<Unit>()
        r8Wire.rejectHandler = {
            rejEntered.complete(Unit)
            withContext(NonCancellable) { rejGate.await() }
        }
        r8Pairing.answerInlinePending("m-lab", confirm = false, expectedHubGen = 81L)
        ioDispatcher.scheduler.runCurrent()
        rejEntered.await()
        r8Wire.addCalls.clear()
        r8Pairing.updateNameDraft("LabBox", expectedHubGen = 81L)
        r8Pairing.submitAdd(expectedSessionToken = r8State.value.computerPairing.sessionToken, expectedHubGen = 81L)
        ioDispatcher.scheduler.runCurrent()
        assertTrue("P2-03: Same-name Add must be blocked while rejection on LabBox is active", r8Wire.addCalls.isEmpty())
        rejGate.complete(Unit)
        ioDispatcher.scheduler.advanceUntilIdle()

        // P2-09: Delayed 429 too_many_pending arriving AFTER another client confirmed A (3 -> 2) MUST NOT restore blocking list!
        val pA = testMachine("p-a", name = "A", online = true, trust = "pending")
        val pB = testMachine("p-b", name = "B", online = true, trust = "pending")
        val pC = testMachine("p-c", name = "C", online = true, trust = "pending")
        r8State.value = r8State.value.copy(machines = listOf(pA, pB, pC))
        synchronized(r8Runtime.hubStorageLock) {
            r8Pairing.onMachinesUpdatedLocked(listOf(pA, pB, pC), sourceSocketGen = 1L)
        }
        val late429Entered = CompletableDeferred<Unit>()
        val late429Gate = CompletableDeferred<Unit>()
        r8Wire.addHandler = { _, _, _ ->
            late429Entered.complete(Unit)
            withContext(NonCancellable) { late429Gate.await() }
            throw HubFailure(HubError.RateLimited, status = 429, code = "too_many_pending")
        }
        r8Pairing.updateNameDraft("Fourth", expectedHubGen = 81L)
        r8Pairing.submitAdd(expectedSessionToken = r8State.value.computerPairing.sessionToken, expectedHubGen = 81L)
        ioDispatcher.scheduler.runCurrent()
        late429Entered.await()
        // Another client confirms pA before the delayed 429 reaches us!
        val afterConfirmA = listOf(pA.copy(trust = null), pB, pC)
        r8State.value = r8State.value.copy(machines = afterConfirmA)
        synchronized(r8Runtime.hubStorageLock) {
            r8Pairing.onMachinesUpdatedLocked(afterConfirmA, sourceSocketGen = 1L)
        }
        late429Gate.complete(Unit)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertFalse(
            "P2-09: Delayed 429 after pending slot was already freed must NOT present obsolete blocking list",
            r8State.value.computerPairing.tooManyPending,
        )

        // 9. P2-05: Older custom probe(3000) finishes FIRST (listening=true), THEN newer unlisted open(3000) finishes
        // with PortGone -> PortGone MUST commit confirmedGone=true AND clear stale positive custom feedback!
        val mP5 = testMachine("m-p5", name = "Order Box", online = true)
        r8State.value = r8State.value.copy(machines = listOf(mP5))
        val probeOrderEntered = CompletableDeferred<Unit>()
        val probeOrderGate = CompletableDeferred<Unit>()
        val openOrderEntered = CompletableDeferred<Unit>()
        val openOrderGate = CompletableDeferred<Unit>()
        val orderPortWire = FakePortWire().apply {
            probeHandler = { _, _ ->
                probeOrderEntered.complete(Unit)
                withContext(NonCancellable) { probeOrderGate.await() }
                PortProbe(listening = true, title = "Stale Server")
            }
            openHandler = { call ->
                openOrderEntered.complete(Unit)
                withContext(NonCancellable) { openOrderGate.await() }
                throw PortGone(call.port)
            }
        }
        val r8PortCoord = SpatialPortPreviewCoordinator(
            runtime = r8Runtime,
            state = r8State,
            ioDispatcher = ioDispatcher,
            demoStringsProvider = ::testDemoStrings,
        ).apply {
            wireOverride = orderPortWire
            closeDispatcherForTest = { it.close() }
        }
        r8PortCoord.updateCustomPortDraft("m-p5", "3000", expectedHubGen = 81L)
        r8PortCoord.probeCustomPort("m-p5", expectedHubGen = 81L)
        ioDispatcher.scheduler.runCurrent()
        probeOrderEntered.await()
        r8PortCoord.openPortPreview("m-p5", 3000, listed = false, expectedHubGen = 81L)
        ioDispatcher.scheduler.runCurrent()
        openOrderEntered.await()
        // Complete OLDER probe FIRST -> publishes listening=true!
        probeOrderGate.complete(Unit)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertTrue(r8State.value.portPreview.presenceByKey["m-p5:3000"]!!.listening)
        assertTrue(r8State.value.portPreview.probeFeedbackByMachine["m-p5"]?.listening == true)
        // Complete NEWER open SECOND with PortGone -> MUST supersede older probe & clear contradicting feedback!
        openOrderGate.complete(Unit)
        ioDispatcher.scheduler.advanceUntilIdle()
        val p5Presence = r8State.value.portPreview.presenceByKey["m-p5:3000"]!!
        assertFalse("P2-05: Newer PortGone must supersede older probe that completed first", p5Presence.listening)
        assertTrue("P2-05: Newer PortGone must record confirmedGone=true", p5Presence.confirmedGone)
        assertNull(
            "P2-05: Newer PortGone must clear contradicting older positive feedback",
            r8State.value.portPreview.probeFeedbackByMachine["m-p5"],
        )

        r8Runtime.hubCoroutineScope?.cancel()
        ctrlScope.cancel()
    }

    @Test
    fun round9PostCloseAddReservationCancellationResetRetiredSnapshotJoinHistoryBlankManagerCapReplacementAndMarkdownTokens(): Unit = runBlocking {
        val ioDispatcher = StandardTestDispatcher()
        val ctrlScope = CoroutineScope(SupervisorJob() + Dispatchers.Unconfined)
        val controller = SpatialAppController(ctrlScope)
        val runtime = controller.runtimeForTest()
        val sendCoord = controller.messageSendCoordinatorForTest()
        val connCoord = controller.connectionCoordinatorForTest()

        // 1. P1-01: Closing Add panel while Add("LabBox") is in flight retains mutable request-owned reservation:
        // a newly introduced pending LabBox is STILL reserved against reject/remove/relink AND a reopened same-name Add!
        val r9Runtime = SpatialHubRuntime()
        synchronized(r9Runtime.hubStorageLock) {
            r9Runtime.lifecycleGen = 90L
            r9Runtime.hubCoroutineScope = CoroutineScope(SupervisorJob() + ioDispatcher)
            r9Runtime.attachedMachinesWorkbenches.add(1L)
        }
        val r9State = MutableStateFlow(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("https://hub.example.test", "hub-r9", ConnectionState.Online),
                activeWebDestination = HubWebDestination.Machines,
                hubFeatures = setOf(MachinesAddFeature, MachineTrustFeature),
                machines = emptyList(),
            ),
        )
        val add1Entered = CompletableDeferred<Unit>()
        val add1Gate = CompletableDeferred<Unit>()
        val r9Wire = FakePairingWire().apply {
            rosterHandler = {
                ManagerRoster(
                    managers = listOf(HubManager(id = ManagerRoster.ASSISTANT_MANAGER, name = "Main", online = true, isDefault = true)),
                    defaultId = ManagerRoster.ASSISTANT_MANAGER,
                )
            }
            addHandler = { name, _, mgr ->
                add1Entered.complete(Unit)
                withContext(NonCancellable) { add1Gate.await() }
                ComputerCode(
                    machine = "m-lab-new",
                    name = name,
                    pairUrl = "https://hub.example.test/pair/lab1",
                    expiresAt = 2_000_000L,
                    added = true,
                    manager = mgr,
                )
            }
        }
        val r9Pairing = SpatialComputerPairingCoordinator(r9Runtime, r9State, ioDispatcher = ioDispatcher).apply {
            wireOverride = r9Wire
            liveSocketGenerationOverrideForTest = { 1L }
            autoLoopEnabled = false
            clock = { 1_000_000L }
        }
        synchronized(r9Runtime.hubStorageLock) {
            r9Pairing.onMachinesUpdatedLocked(emptyList(), sourceSocketGen = 1L)
        }
        r9Pairing.openAddPanel(expectedHubGen = 90L)
        ioDispatcher.scheduler.advanceUntilIdle()
        r9Pairing.updateNameDraft("LabBox", expectedHubGen = 90L)
        r9Pairing.submitAdd(expectedSessionToken = r9State.value.computerPairing.sessionToken, expectedHubGen = 90L)
        ioDispatcher.scheduler.runCurrent()
        add1Entered.await()
        // Roster introduces pending m-lab-new ("LabBox"), THEN user closes the Add panel while add1 is STILL on the wire!
        val mLabNew = testMachine(
            "m-lab-new",
            name = "LabBox",
            online = false,
            trust = "pending",
            errorCode = "never_connected",
            manager = ManagerRoster.ASSISTANT_MANAGER,
        )
        r9State.value = r9State.value.copy(machines = listOf(mLabNew))
        synchronized(r9Runtime.hubStorageLock) {
            r9Pairing.onMachinesUpdatedLocked(listOf(mLabNew), sourceSocketGen = 1L)
        }
        r9Pairing.closePanel(expectedHubGen = 90L)
        // Rejecting m-lab-new MUST STILL be blocked!
        r9Wire.rejectCalls.clear()
        r9Pairing.answerInlinePending("m-lab-new", confirm = false, expectedHubGen = 90L)
        ioDispatcher.scheduler.runCurrent()
        assertTrue("P1-01: Closing Add panel must not release same-machine exclusion for reject", r9Wire.rejectCalls.isEmpty())
        // Reopening Add and submitting "LabBox" again MUST STILL be blocked!
        r9Pairing.openAddPanel(expectedHubGen = 90L)
        ioDispatcher.scheduler.advanceUntilIdle()
        r9Pairing.updateNameDraft("LabBox", expectedHubGen = 90L)
        r9Pairing.submitAdd(expectedSessionToken = r9State.value.computerPairing.sessionToken, expectedHubGen = 90L)
        ioDispatcher.scheduler.runCurrent()
        assertEquals("P1-01: Reopening Add while first Add('LabBox') is on wire must NOT dispatch second Add", 1, r9Wire.addCalls.size)
        // Release add1 -> reservation clears -> reject is now admitted!
        add1Gate.complete(Unit)
        ioDispatcher.scheduler.advanceUntilIdle()
        r9Pairing.answerInlinePending("m-lab-new", confirm = false, expectedHubGen = 90L)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertEquals(listOf("m-lab-new"), r9Wire.rejectCalls)

        // 2. P2-04: Rejection whose server removal broadcast arrives BEFORE HTTP ack clears join history,
        // AND fresh added=true creation clears any retired history so a newly added computer starts Waiting!
        val mReincarnate = testMachine("m-reinc", name = "Reincarnate", online = true, trust = "pending")
        r9State.value = r9State.value.copy(machines = listOf(mReincarnate))
        synchronized(r9Runtime.hubStorageLock) {
            r9Pairing.onMachinesUpdatedLocked(listOf(mReincarnate), sourceSocketGen = 1L)
        }
        val rejBroadcastEntered = CompletableDeferred<Unit>()
        val rejBroadcastGate = CompletableDeferred<Unit>()
        r9Wire.rejectHandler = {
            rejBroadcastEntered.complete(Unit)
            withContext(NonCancellable) { rejBroadcastGate.await() }
        }
        r9Pairing.answerInlinePending("m-reinc", confirm = false, expectedHubGen = 90L)
        ioDispatcher.scheduler.runCurrent()
        rejBroadcastEntered.await()
        // Server broadcasts removal BEFORE HTTP reject ack returns!
        r9State.value = r9State.value.copy(machines = emptyList())
        synchronized(r9Runtime.hubStorageLock) {
            r9Pairing.onMachinesUpdatedLocked(emptyList(), sourceSocketGen = 1L)
        }
        rejBroadcastGate.complete(Unit)
        ioDispatcher.scheduler.advanceUntilIdle()
        // Now Add a brand-new computer that happens to get id="m-reinc" with added=true!
        r9Wire.addHandler = { name, _, mgr ->
            ComputerCode(
                machine = "m-reinc",
                name = name,
                pairUrl = "https://hub.example.test/pair/fresh-reinc",
                expiresAt = 2_000_000L,
                added = true,
                manager = mgr,
            )
        }
        r9Pairing.openAddPanel(expectedHubGen = 90L)
        ioDispatcher.scheduler.advanceUntilIdle()
        r9Pairing.updateNameDraft("Reincarnate", expectedHubGen = 90L)
        r9Pairing.submitAdd(expectedSessionToken = r9State.value.computerPairing.sessionToken, expectedHubGen = 90L)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertFalse("P2-04: Freshly added computer after prior rejection must NOT inherit joinedOnline=true", r9State.value.computerPairing.joinedOnline)
        val mReincNeverConn = testMachine("m-reinc", name = "Reincarnate", online = false, trust = "pending", errorCode = "never_connected")
        r9State.value = r9State.value.copy(machines = listOf(mReincNeverConn))
        synchronized(r9Runtime.hubStorageLock) {
            r9Pairing.onMachinesUpdatedLocked(listOf(mReincNeverConn), sourceSocketGen = 1L)
        }
        assertEquals(
            "P2-04: Freshly added never_connected computer must stay in Waiting stage",
            SpatialComputerPairingStage.Waiting,
            SpatialComputerPairingModel.stage(r9State.value.computerPairing, r9State.value.machines),
        )

        // 3. P2-05: Modern roster containing ONLY a blank-ID manager (`{"managers":[{"id":"","online":true}]}`)
        // MUST transition to Failed (NOT Ready) and MUST refuse Add!
        r9Wire.rosterHandler = {
            ManagerRoster(
                managers = listOf(HubManager(id = "", name = "Broken", online = true, isDefault = true)),
                defaultId = "",
            )
        }
        r9Pairing.openAddPanel(expectedHubGen = 90L)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertEquals("P2-05: Blank-ID manager roster must fail closed", SpatialRosterLoadState.Failed, r9State.value.computerPairing.rosterLoadState)
        val addCallsBeforeBlank = r9Wire.addCalls.size
        r9Pairing.updateNameDraft("ShouldNotSend", expectedHubGen = 90L)
        r9Pairing.submitAdd(expectedSessionToken = r9State.value.computerPairing.sessionToken, expectedHubGen = 90L)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertEquals("P2-05: Blank-ID roster must never authorize unscoped Add", addCallsBeforeBlank, r9Wire.addCalls.size)

        // 4. P2-06: Replacement at the 3-pending cap ([A,B,C] -> [B,C,D]) MUST retain tooManyPending=true
        // both for delayed 429 AND for an already-displayed 429!
        r9Wire.rosterHandler = {
            ManagerRoster(
                managers = listOf(HubManager(id = ManagerRoster.ASSISTANT_MANAGER, name = "Main", online = true, isDefault = true)),
                defaultId = ManagerRoster.ASSISTANT_MANAGER,
            )
        }
        r9Pairing.retryLoadRoster(expectedHubGen = 90L)
        ioDispatcher.scheduler.advanceUntilIdle()
        val capA = testMachine("cap-a", name = "A", online = true, trust = "pending")
        val capB = testMachine("cap-b", name = "B", online = true, trust = "pending")
        val capC = testMachine("cap-c", name = "C", online = true, trust = "pending")
        val capD = testMachine("cap-d", name = "D", online = true, trust = "pending")
        r9State.value = r9State.value.copy(machines = listOf(capA, capB, capC))
        synchronized(r9Runtime.hubStorageLock) {
            r9Pairing.onMachinesUpdatedLocked(listOf(capA, capB, capC), sourceSocketGen = 1L)
        }
        val cap429Entered = CompletableDeferred<Unit>()
        val cap429Gate = CompletableDeferred<Unit>()
        r9Wire.addHandler = { _, _, _ ->
            cap429Entered.complete(Unit)
            withContext(NonCancellable) { cap429Gate.await() }
            throw HubFailure(HubError.RateLimited, status = 429, code = "too_many_pending")
        }
        r9Pairing.updateNameDraft("Fifth", expectedHubGen = 90L)
        r9Pairing.submitAdd(expectedSessionToken = r9State.value.computerPairing.sessionToken, expectedHubGen = 90L)
        ioDispatcher.scheduler.runCurrent()
        cap429Entered.await()
        // Another device confirms A AND adds D -> still 3 pending [B, C, D]!
        r9State.value = r9State.value.copy(machines = listOf(capA.copy(trust = null), capB, capC, capD))
        synchronized(r9Runtime.hubStorageLock) {
            r9Pairing.onMachinesUpdatedLocked(listOf(capA.copy(trust = null), capB, capC, capD), sourceSocketGen = 1L)
        }
        cap429Gate.complete(Unit)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertTrue("P2-06: Replacement [A,B,C] -> [B,C,D] while 429 in flight must KEEP tooManyPending=true", r9State.value.computerPairing.tooManyPending)
        // Another replacement [B,C,D] -> [C,D,E] while already displaying 429 must ALSO keep tooManyPending=true!
        val capE = testMachine("cap-e", name = "E", online = true, trust = "pending")
        r9State.value = r9State.value.copy(machines = listOf(capC, capD, capE))
        synchronized(r9Runtime.hubStorageLock) {
            r9Pairing.onMachinesUpdatedLocked(listOf(capC, capD, capE), sourceSocketGen = 1L)
        }
        assertTrue("P2-06: Replacement [B,C,D] -> [C,D,E] must KEEP tooManyPending=true", r9State.value.computerPairing.tooManyPending)

        // 5. P2-01 & P2-03: CancellationException during New Agent discovery clears startingQuickAgent, AND
        // ordinary HTTP snapshot from a retired/disconnected socket is rejected!
        val liveConn = OkHttpHubConnection(
            config = HubConnectionConfig(
                hubId = "hub-r9",
                fingerprint = null,
                token = "tok",
                endpoints = emptyList(),
                version = "test",
            ),
            initialNetwork = HubNetwork(id = "test"),
            connectOnCreation = false,
        )
        try {
            val hubGen91 = 91L
            val mCancelAgent = testMachine("m-canc-ag", name = "Cancel Agent Box", online = true, trust = null)
            controller.setLiveStateForTest(hubGen91) { st ->
                st.copy(
                    workspaceMode = WorkspaceMode.Live("https://hub.example.test", "hub-r9", ConnectionState.Online),
                    machines = listOf(mCancelAgent),
                    startingQuickAgent = false,
                )
            }
            synchronized(runtime.hubStorageLock) {
                runtime.hubCoroutineScope = ctrlScope
                runtime.activeLiveConnection = liveConn
                runtime.activeHubId = "hub-r9"
                runtime.activeToken = "tok"
                runtime.activeHubUrl = "https://hub.example.test"
            }
            val launchEntered = CompletableDeferred<Unit>()
            val launchGate = CompletableDeferred<Unit>()
            sendCoord.quickAgentCreationOpsFactoryForTest = { isCurrent ->
                object : SpatialMessageSendCoordinator.QuickAgentCreationOps {
                    override suspend fun launcherList(machineId: String, host: String?): AssistantLaunchers {
                        launchEntered.complete(Unit)
                        withContext(NonCancellable) { launchGate.await() }
                        if (!isCurrent()) throw kotlinx.coroutines.CancellationException("target invalidated")
                        return AssistantLaunchers(emptyList())
                    }
                    override suspend fun directories(machineId: String, path: String) = AgentDirectories(path = "/tmp")
                    override suspend fun start(request: AgentStartRequest, operationId: String) = AgentStartResult.Unknown
                }
            }
            controller.startQuickAgentSession(machineId = "m-canc-ag", expectedHubGen = hubGen91)
            launchEntered.await()
            assertTrue(controller.state.value.startingQuickAgent)
            controller.setLiveStateForTest(hubGen91) { st ->
                st.copy(machines = listOf(mCancelAgent.copy(trust = "pending")))
            }
            val clearedAfterCancel = CompletableDeferred<Unit>()
            val watchCancel = ctrlScope.launch(Dispatchers.Unconfined) {
                controller.state.collect { st ->
                    if (!st.startingQuickAgent) clearedAfterCancel.complete(Unit)
                }
            }
            try {
                launchGate.complete(Unit)
                withTimeout(5_000L) { clearedAfterCancel.await() }
            } finally {
                watchCancel.cancel()
            }
            assertFalse("P2-01: CancellationException in discovery MUST reset startingQuickAgent=false", controller.state.value.startingQuickAgent)
            sendCoord.quickAgentCreationOpsFactoryForTest = null

            // P2-03: Ordinary HTTP snapshot started on socket 1 completes AFTER socket 1 disconnects -> MUST NOT overwrite machines!
            var snapSockGen: Long? = 1L
            connCoord.liveSocketGenerationOverrideForTest = { snapSockGen }
            val snapEntered = CompletableDeferred<Unit>()
            val snapGate = CompletableDeferred<Unit>()
            connCoord.machinesSnapshotFetcherForTest = { _, _ ->
                snapEntered.complete(Unit)
                withContext(NonCancellable) { snapGate.await() }
                emptyList() // Stale empty list from retired socket 1!
            }
            val mKeptOnDisconnect = testMachine("m-stay", name = "Stay Box", online = true)
            controller.setLiveStateForTest(hubGen91) { st -> st.copy(machines = listOf(mKeptOnDisconnect)) }
            val hubScope = persona.core.contracts.HubScope("hub-r9", "gen-1")
            val snapJob = ctrlScope.launch {
                connCoord.refreshLiveSnapshot(
                    hubGen = hubGen91,
                    connection = liveConn,
                    hubScope = hubScope,
                    childScope = ctrlScope,
                    chatTransport = persona.core.hub.HubChatTransport(liveConn),
                    messageTransport = persona.core.hub.HttpMessageTransport(hubScope, liveConn, ctrlScope),
                    terminalTransport = persona.core.hub.HubTerminalTransport(liveConn),
                    inboxTransport = persona.core.hub.HttpInboxAssistantTransport("hub-r9", liveConn) { true },
                )
            }
            snapEntered.await()
            // Socket 1 disconnects (gen 1 -> null) before its HTTP machines response completes!
            snapSockGen = null
            snapGate.complete(Unit)
            snapJob.join()
            assertEquals(
                "P2-03: Delayed HTTP machines snapshot from retired socket must NOT overwrite displayed roster",
                listOf("m-stay"),
                controller.state.value.machines.map { it.id },
            )
            connCoord.machinesSnapshotFetcherForTest = null
            connCoord.liveSocketGenerationOverrideForTest = null
        } finally {
            synchronized(runtime.hubStorageLock) {
                runtime.activeLiveConnection = null
            }
            liveConn.close()
        }

        // 6. P2-08: Both remaining port feedback interleavings:
        // (a) probe(3000) finishes FIRST with listening=false, THEN newer open(3000) succeeds -> clears stale Stopped feedback!
        // (b) open(3000) starts, draft switches to 8000 & probe(8000) starts, older open(3000) fails PortGone -> probe(8000) feedback STILL commits!
        val mP8 = testMachine("m-p8", name = "Feedback Box", online = true)
        r9State.value = r9State.value.copy(machines = listOf(mP8))
        val p3000Entered = CompletableDeferred<Unit>()
        val p3000Gate = CompletableDeferred<Unit>()
        val o3000Entered = CompletableDeferred<Unit>()
        val o3000Gate = CompletableDeferred<Unit>()
        val o3000GoneEntered = CompletableDeferred<Unit>()
        val o3000GoneGate = CompletableDeferred<Unit>()
        val p8000Entered = CompletableDeferred<Unit>()
        val p8000Gate = CompletableDeferred<Unit>()
        var open3000ShouldFail = false
        val r9PortCoord = SpatialPortPreviewCoordinator(
            runtime = r9Runtime,
            state = r9State,
            ioDispatcher = ioDispatcher,
            demoStringsProvider = ::testDemoStrings,
        ).apply {
            wireOverride = FakePortWire().apply {
                probeHandler = { _, port ->
                    when (port) {
                        3000 -> {
                            p3000Entered.complete(Unit)
                            withContext(NonCancellable) { p3000Gate.await() }
                            PortProbe(listening = false, title = null)
                        }
                        8000 -> {
                            p8000Entered.complete(Unit)
                            withContext(NonCancellable) { p8000Gate.await() }
                            PortProbe(listening = true, title = "Port 8000 API")
                        }
                        else -> PortProbe(listening = false, title = null)
                    }
                }
                openHandler = { call ->
                    if (open3000ShouldFail) {
                        o3000GoneEntered.complete(Unit)
                        withContext(NonCancellable) { o3000GoneGate.await() }
                        throw PortGone(call.port)
                    } else {
                        o3000Entered.complete(Unit)
                        withContext(NonCancellable) { o3000Gate.await() }
                        "http://127.0.0.1:43000/"
                    }
                }
            }
            closeDispatcherForTest = { it.close() }
        }
        // (a) probe(3000)=false completes BEFORE newer open(3000) succeeds -> stale negative feedback MUST clear!
        r9PortCoord.updateCustomPortDraft("m-p8", "3000", expectedHubGen = 90L)
        r9PortCoord.probeCustomPort("m-p8", expectedHubGen = 90L)
        ioDispatcher.scheduler.runCurrent()
        p3000Entered.await()
        r9PortCoord.openPortPreview("m-p8", 3000, listed = false, expectedHubGen = 90L)
        ioDispatcher.scheduler.runCurrent()
        o3000Entered.await()
        p3000Gate.complete(Unit)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertEquals(3000, r9State.value.portPreview.probeFeedbackByMachine["m-p8"]?.port)
        assertFalse(r9State.value.portPreview.probeFeedbackByMachine["m-p8"]!!.listening)
        o3000Gate.complete(Unit)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertTrue(r9State.value.portPreview.presenceByKey["m-p8:3000"]!!.listening)
        assertNull(
            "P2-08: Newer successful open(3000) must clear contradicting older negative feedback for port 3000",
            r9State.value.portPreview.probeFeedbackByMachine["m-p8"],
        )

        // (b) open(3000) fails PortGone while newer probe(8000) is in flight -> probe(8000) feedback MUST NOT be suppressed!
        open3000ShouldFail = true
        r9PortCoord.openPortPreview("m-p8", 3000, listed = false, expectedHubGen = 90L)
        ioDispatcher.scheduler.runCurrent()
        o3000GoneEntered.await()
        r9PortCoord.updateCustomPortDraft("m-p8", "8000", expectedHubGen = 90L)
        r9PortCoord.probeCustomPort("m-p8", expectedHubGen = 90L)
        ioDispatcher.scheduler.runCurrent()
        p8000Entered.await()
        o3000GoneGate.complete(Unit)
        ioDispatcher.scheduler.advanceUntilIdle()
        p8000Gate.complete(Unit)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertEquals("P2-08: Older open(3000) PortGone must NOT suppress newer probe(8000) feedback", 8000, r9State.value.portPreview.probeFeedbackByMachine["m-p8"]?.port)
        assertEquals("Port 8000 API", r9State.value.portPreview.probeFeedbackByMachine["m-p8"]?.title)

        r9Runtime.hubCoroutineScope?.cancel()
        ctrlScope.cancel()
    }

    @Test
    fun round10DeleteReservationUndispatchedRejectRoutePinningHiddenCapReappearReviewAndLocalLinkGuards(): Unit = runBlocking {
        val ioDispatcher = StandardTestDispatcher()
        val ctrlScope = CoroutineScope(SupervisorJob() + Dispatchers.Unconfined)
        val controller = SpatialAppController(ctrlScope)
        val runtime = controller.runtimeForTest()
        val mgmtCoord = controller.machineManagementCoordinatorForTest()
        val pairingCoord = controller.computerPairingCoordinatorForTest()

        // 1. P1-01: Invalidating Wave 45 remove prompt/job while wire.remove() is STILL executing MUST retain
        // the request-ID-owned DELETE reservation until wire.remove() exits its finally block!
        val hubGen = 100L
        val mDel = testMachine("m-del-r10", name = "Old Name", online = true, trust = "pending")
        val delEntered = CompletableDeferred<Unit>()
        val delGate = CompletableDeferred<Unit>()
        val mgmtWire = object : SpatialMachineManagementWire {
            val removeCalls = java.util.Collections.synchronizedList(mutableListOf<String>())
            override suspend fun remove(machineId: String): persona.core.contracts.api.MachineRemoveResult {
                removeCalls += machineId
                delEntered.complete(Unit)
                withContext(NonCancellable) { delGate.await() }
                return persona.core.contracts.api.MachineRemoveResult(restartRequired = false)
            }
            override suspend fun rename(machineId: String, name: String): String = name
            override suspend fun reconnect(machineId: String) = Unit
            override suspend fun deploy(machineId: String) = Unit
            override suspend fun herdr(machineId: String) = throw UnsupportedOperationException()
            override suspend fun startHerdr(machineId: String) = throw UnsupportedOperationException()
            override suspend fun gatewayQuotas() = throw UnsupportedOperationException()
            override suspend fun launchers(machineId: String) = throw UnsupportedOperationException()
            override suspend fun launcherQuota(machineId: String, name: String, refresh: Boolean) = throw UnsupportedOperationException()
        }
        val pairWire = FakePairingWire()
        mgmtCoord.wireOverride = mgmtWire
        mgmtCoord.liveSocketGenerationOverrideForTest = { 1L }
        pairingCoord.wireOverride = pairWire
        pairingCoord.liveSocketGenerationOverrideForTest = { 1L }
        pairingCoord.autoLoopEnabled = false
        controller.setLiveStateForTest(hubGen) { st ->
            st.copy(
                workspaceMode = WorkspaceMode.Live("https://hub.example.test:7700", "hub-r10", ConnectionState.Online),
                activeWebDestination = HubWebDestination.Machines,
                hubFeatures = setOf(
                    MachinesAddFeature,
                    MachineTrustFeature,
                    SpatialMachineManagementModel.FEATURE_MACHINE_REMOVE,
                ),
                machines = listOf(mDel),
            )
        }
        synchronized(runtime.hubStorageLock) {
            runtime.hubCoroutineScope = ctrlScope
            runtime.activeHubUrl = "https://hub.example.test:7700"
            mgmtCoord.onSocketReconnectedLocked(hubGen, null, readySockGen = 1L)
            mgmtCoord.markSocketReadyLocked(hubGen, null, readySockGen = 1L)
        }
        controller.reconcileLiveSnapshotForTest(machines = listOf(mDel), sourceSocketGen = 1L)
        controller.openRemoveMachineConfirm("m-del-r10", expectedHubGen = hubGen)
        val delToken = controller.state.value.machineManagement.removePrompt!!.confirmToken
        controller.confirmRemoveMachine("m-del-r10", delToken, expectedHubGen = hubGen)
        withTimeout(5_000L) { delEntered.await() }
        // Fresh roster changes display name -> matchesRemoveTarget fails -> cancels removeJob & clears removePrompt!
        controller.reconcileLiveSnapshotForTest(machines = listOf(mDel.copy(name = "Renamed Pending")), sourceSocketGen = 1L)
        assertNull("Prompt invalidated by rename", controller.state.value.machineManagement.removePrompt)
        // Wave 46 inline Confirm MUST STILL BE BLOCKED because DELETE is still running on the wire!
        pairingCoord.answerInlinePending("m-del-r10", confirm = true, expectedHubGen = hubGen)
        assertFalse(
            "P1-01: Confirm must remain blocked after prompt invalidation while wire.remove is still in flight",
            "m-del-r10" in controller.state.value.computerPairing.activeDecisionByMachine,
        )
        pairingCoord.awaitActiveJobsForTest()
        assertTrue("P1-01: Confirm wire call must remain empty until DELETE exits finally", pairWire.confirmCalls.isEmpty())
        delGate.complete(Unit)
        controller.awaitMachineManagementJobsForTest()
        assertEquals("P1-01: Management bookkeeping must return to 0 after DELETE exits", 0, mgmtCoord.trackedBookkeepingSizeForTest())
        // Once DELETE exits finally, Confirm is now allowed!
        pairingCoord.answerInlinePending("m-del-r10", confirm = true, expectedHubGen = hubGen)
        pairingCoord.awaitActiveJobsForTest()
        assertEquals(listOf("m-del-r10"), pairWire.confirmCalls.toList())

        // 2. P1-02: Undispatched Reject cancelled by transient roster omission MUST NEVER wipe join history!
        val r10Runtime = SpatialHubRuntime()
        synchronized(r10Runtime.hubStorageLock) {
            r10Runtime.lifecycleGen = 101L
            r10Runtime.hubCoroutineScope = CoroutineScope(SupervisorJob() + ioDispatcher)
            r10Runtime.attachedMachinesWorkbenches.add(1L)
        }
        val r10State = MutableStateFlow(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("https://hub.example.test", "hub-r10b", ConnectionState.Online),
                activeWebDestination = HubWebDestination.Machines,
                hubFeatures = setOf(MachinesAddFeature, MachineTrustFeature),
                computerPairing = SpatialComputerPairingState(hubGeneration = 101L),
                portPreview = persona.spacepro.state.SpatialPortPreviewState(hubGeneration = 101L),
            ),
        )
        val r10Wire = FakePairingWire()
        val r10Pairing = SpatialComputerPairingCoordinator(
            runtime = r10Runtime,
            state = r10State,
            ioDispatcher = ioDispatcher,
        ).apply {
            wireOverride = r10Wire
            liveSocketGenerationOverrideForTest = { 1L }
            autoLoopEnabled = false
            clock = { 1_000_000L }
        }
        val mHistOnline = testMachine("m-hist-r10", name = "Hist Box", online = true, trust = "pending")
        val mHistOfflineNever = testMachine("m-hist-r10", name = "Hist Box", online = false, trust = "pending", errorCode = "never_connected")
        r10State.value = r10State.value.copy(machines = listOf(mHistOnline))
        synchronized(r10Runtime.hubStorageLock) {
            r10Pairing.onMachinesUpdatedLocked(listOf(mHistOnline), sourceSocketGen = 1L)
        }
        // Queue Reject WITHOUT advancing ioDispatcher (dispatchedOnWire == false)!
        r10Pairing.answerInlinePending("m-hist-r10", confirm = false, expectedHubGen = 101L)
        // Transient roster omission cancels the undispatched Reject!
        r10State.value = r10State.value.copy(machines = emptyList())
        synchronized(r10Runtime.hubStorageLock) {
            r10Pairing.onMachinesUpdatedLocked(emptyList(), sourceSocketGen = 1L)
        }
        ioDispatcher.scheduler.advanceUntilIdle()
        assertTrue("Undispatched reject never reached wire", r10Wire.rejectCalls.isEmpty())
        // Machine reappears pending offline never_connected -> close & reopen confirm panel -> MUST STAY JOINED!
        r10State.value = r10State.value.copy(machines = listOf(mHistOfflineNever))
        synchronized(r10Runtime.hubStorageLock) {
            r10Pairing.onMachinesUpdatedLocked(listOf(mHistOfflineNever), sourceSocketGen = 1L)
        }
        r10Pairing.openConfirmPanel("m-hist-r10", expectedHubGen = 101L)
        r10Pairing.closePanel(expectedHubGen = 101L)
        r10Pairing.openConfirmPanel("m-hist-r10", expectedHubGen = 101L)
        assertTrue("P1-02: Undispatched Reject cancellation must preserve join history", r10State.value.computerPairing.joinedOnline)
        r10Wire.againCalls.clear()
        r10Pairing.requestNewLink("m-hist-r10", r10State.value.computerPairing.sessionToken, expectedHubGen = 101L)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertTrue("P1-02: Relink must stay blocked after undispatched Reject was cancelled", r10Wire.againCalls.isEmpty())

        // Also verify dispatched Reject that FAILS on wire after transient omission preserves join history!
        val failRejEntered = CompletableDeferred<Unit>()
        val failRejGate = CompletableDeferred<Unit>()
        r10Wire.rejectHandler = {
            failRejEntered.complete(Unit)
            withContext(NonCancellable) { failRejGate.await() }
            throw HubFailure(HubError.Timeout, retryable = true)
        }
        r10Pairing.answerInlinePending("m-hist-r10", confirm = false, expectedHubGen = 101L)
        ioDispatcher.scheduler.runCurrent()
        withTimeout(5_000L) { failRejEntered.await() }
        // Transient omission while dispatched Reject is on wire, then Reject FAILS!
        r10State.value = r10State.value.copy(machines = emptyList())
        synchronized(r10Runtime.hubStorageLock) {
            r10Pairing.onMachinesUpdatedLocked(emptyList(), sourceSocketGen = 1L)
        }
        failRejGate.complete(Unit)
        ioDispatcher.scheduler.advanceUntilIdle()
        r10State.value = r10State.value.copy(machines = listOf(mHistOfflineNever))
        synchronized(r10Runtime.hubStorageLock) {
            r10Pairing.onMachinesUpdatedLocked(listOf(mHistOfflineNever), sourceSocketGen = 1L)
        }
        r10Pairing.openConfirmPanel("m-hist-r10", expectedHubGen = 101L)
        assertTrue("P1-02: Failed dispatched Reject after transient omission must preserve join history", r10State.value.computerPairing.joinedOnline)
        r10Wire.rejectHandler = {}

        // 3. P2-01: Route replacement (routeA -> routeB) with SAME socket generation rejects delayed poll AND delayed Add!
        val routeA = HubRoute(Endpoint("https://hub-a.example.test"), Health(ok = true))
        val routeB = HubRoute(Endpoint("https://hub-b.example.test"), Health(ok = true))
        var activeRoute: HubRoute? = routeA
        r10Pairing.liveRouteOverrideForTest = { activeRoute }
        val addRouteEntered = CompletableDeferred<Unit>()
        val addRouteGate = CompletableDeferred<Unit>()
        r10Wire.rosterHandler = {
            ManagerRoster(
                managers = listOf(HubManager(id = ManagerRoster.ASSISTANT_MANAGER, name = "Main", online = true, isDefault = true)),
                defaultId = ManagerRoster.ASSISTANT_MANAGER,
            )
        }
        r10Wire.addHandler = { name, _, mgr ->
            addRouteEntered.complete(Unit)
            withContext(NonCancellable) { addRouteGate.await() }
            ComputerCode(
                machine = "m-stale-route",
                name = name,
                pairUrl = "https://hub-a.example.test/pair/stale",
                expiresAt = 2_000_000L,
                added = true,
                manager = mgr,
            )
        }
        r10Pairing.openAddPanel(expectedHubGen = 101L)
        ioDispatcher.scheduler.advanceUntilIdle()
        r10Pairing.updateNameDraft("RouteBox", expectedHubGen = 101L)
        r10Pairing.submitAdd(expectedSessionToken = r10State.value.computerPairing.sessionToken, expectedHubGen = 101L)
        ioDispatcher.scheduler.runCurrent()
        withTimeout(5_000L) { addRouteEntered.await() }
        // Switch active route A -> B while keeping socket generation == 1L!
        activeRoute = routeB
        addRouteGate.complete(Unit)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertNull("P2-01: Delayed Add response from replaced route A must NOT publish code", r10State.value.computerPairing.code)
        assertFalse(r10State.value.computerPairing.busy)

        // Now test poll route validation on routeB -> routeA switch!
        val mPollKeep = testMachine("m-poll-keep", name = "Poll Keep", online = false, trust = "pending", errorCode = "never_connected")
        r10State.value = r10State.value.copy(machines = listOf(mPollKeep))
        synchronized(r10Runtime.hubStorageLock) {
            r10Pairing.onMachinesUpdatedLocked(listOf(mPollKeep), sourceSocketGen = 1L)
        }
        r10Pairing.openConfirmPanel("m-poll-keep", expectedHubGen = 101L)
        val pollEntered = CompletableDeferred<Unit>()
        val pollGate = CompletableDeferred<Unit>()
        r10Wire.machinesHandler = {
            pollEntered.complete(Unit)
            withContext(NonCancellable) { pollGate.await() }
            emptyList()
        }
        synchronized(r10Runtime.hubStorageLock) {
            r10Pairing.reconcilePollingVisibilityLocked(foreground = false)
            r10Pairing.reconcilePollingVisibilityLocked(foreground = true)
        }
        ioDispatcher.scheduler.runCurrent()
        withTimeout(5_000L) { pollEntered.await() }
        activeRoute = routeA
        pollGate.complete(Unit)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertEquals(
            "P2-01: Delayed poll from replaced route B must NOT commit empty roster",
            listOf("m-poll-keep"),
            r10State.value.machines.map { it.id },
        )
        r10Pairing.liveRouteOverrideForTest = null

        // 4. P2-02: Equal-cardinality replacement [A,B] -> [B,C] when a 3rd pending computer is hidden MUST keep tooManyPending=true!
        val hidA = testMachine("hid-a", name = "A", online = true, trust = "pending")
        val hidB = testMachine("hid-b", name = "B", online = true, trust = "pending")
        val hidC = testMachine("hid-c", name = "C", online = true, trust = "pending")
        r10State.value = r10State.value.copy(machines = listOf(hidA, hidB))
        synchronized(r10Runtime.hubStorageLock) {
            r10Pairing.onMachinesUpdatedLocked(listOf(hidA, hidB), sourceSocketGen = 1L)
        }
        val hid429Entered = CompletableDeferred<Unit>()
        val hid429Gate = CompletableDeferred<Unit>()
        r10Wire.addHandler = { _, _, _ ->
            hid429Entered.complete(Unit)
            withContext(NonCancellable) { hid429Gate.await() }
            throw HubFailure(HubError.RateLimited, status = 429, code = "too_many_pending")
        }
        r10Pairing.openAddPanel(expectedHubGen = 101L)
        ioDispatcher.scheduler.advanceUntilIdle()
        r10Pairing.updateNameDraft("HiddenCapBox", expectedHubGen = 101L)
        r10Pairing.submitAdd(expectedSessionToken = r10State.value.computerPairing.sessionToken, expectedHubGen = 101L)
        ioDispatcher.scheduler.runCurrent()
        withTimeout(5_000L) { hid429Entered.await() }
        // Equal-cardinality replacement [A, B] -> [B, C] while 429 is in flight (hidden X remains)!
        r10State.value = r10State.value.copy(machines = listOf(hidB, hidC))
        synchronized(r10Runtime.hubStorageLock) {
            r10Pairing.onMachinesUpdatedLocked(listOf(hidB, hidC), sourceSocketGen = 1L)
        }
        hid429Gate.complete(Unit)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertTrue("P2-02: Delayed 429 on [A,B] -> [B,C] replacement MUST keep tooManyPending=true", r10State.value.computerPairing.tooManyPending)
        // Subsequent equal-cardinality replacement [B, C] -> [C, D] while already showing 429 MUST ALSO keep tooManyPending=true!
        val hidD = testMachine("hid-d", name = "D", online = true, trust = "pending")
        r10State.value = r10State.value.copy(machines = listOf(hidC, hidD))
        synchronized(r10Runtime.hubStorageLock) {
            r10Pairing.onMachinesUpdatedLocked(listOf(hidC, hidD), sourceSocketGen = 1L)
        }
        assertTrue("P2-02: Replacement [B,C] -> [C,D] below visible cap MUST keep tooManyPending=true", r10State.value.computerPairing.tooManyPending)
        // Genuine net reduction [C, D] -> [D] (size 2 -> 1) MUST clear tooManyPending!
        r10State.value = r10State.value.copy(machines = listOf(hidD))
        synchronized(r10Runtime.hubStorageLock) {
            r10Pairing.onMachinesUpdatedLocked(listOf(hidD), sourceSocketGen = 1L)
        }
        assertFalse("P2-02: Net pending reduction [C,D] -> [D] MUST clear tooManyPending", r10State.value.computerPairing.tooManyPending)

        // 5. P2-03: Reappearing pairing target restarts Waiting countdown loop!
        r10Pairing.autoLoopEnabled = true
        r10Pairing.tickIntervalMs = 60_000L
        val mReappear = testMachine("m-reappear", name = "Reappear Box", online = false, trust = "pending", errorCode = "never_connected")
        r10Wire.addHandler = { name, _, mgr ->
            ComputerCode(
                machine = "m-reappear",
                name = name,
                pairUrl = "https://hub.example.test/pair/reappear",
                expiresAt = 2_000_000L,
                added = true,
                manager = mgr,
            )
        }
        r10Pairing.openAddPanel(expectedHubGen = 101L)
        ioDispatcher.scheduler.advanceUntilIdle()
        r10Pairing.updateNameDraft("Reappear Box", expectedHubGen = 101L)
        r10Pairing.submitAdd(expectedSessionToken = r10State.value.computerPairing.sessionToken, expectedHubGen = 101L)
        ioDispatcher.scheduler.runCurrent()
        // Listed -> Waiting (loop active)
        r10State.value = r10State.value.copy(machines = listOf(mReappear))
        synchronized(r10Runtime.hubStorageLock) {
            r10Pairing.onMachinesUpdatedLocked(listOf(mReappear), sourceSocketGen = 1L)
        }
        assertTrue(r10Pairing.isWaitingLoopActiveForTest())
        // Temporarily omitted -> Unavailable (keeps live polling recovery loop active instead of falsely claiming revoked!)
        r10State.value = r10State.value.copy(machines = emptyList())
        synchronized(r10Runtime.hubStorageLock) {
            r10Pairing.onMachinesUpdatedLocked(emptyList(), sourceSocketGen = 1L)
        }
        assertEquals(SpatialComputerPairingStage.Unavailable, SpatialComputerPairingModel.stage(r10State.value.computerPairing, r10State.value.machines))
        assertTrue("P1-02(R14): Live Unavailable omission keeps recovery polling loop active", r10Pairing.isWaitingLoopActiveForTest())
        // Reappears after authoritative disappearance -> P1-01(R21): panel continuity is invalidated
        // (`panelContinuityLost = true`, stage stays Unavailable) so prior consent can NEVER follow a
        // replacement computer sharing the same derived ID; reopening the panel binds cleanly to the new row!
        r10State.value = r10State.value.copy(machines = listOf(mReappear))
        synchronized(r10Runtime.hubStorageLock) {
            r10Pairing.onMachinesUpdatedLocked(listOf(mReappear), sourceSocketGen = 1L)
        }
        assertTrue("P1-01(R21): Disappearance + reappearance must invalidate open panel continuity", r10State.value.computerPairing.panelContinuityLost)
        assertEquals(SpatialComputerPairingStage.Unavailable, SpatialComputerPairingModel.stage(r10State.value.computerPairing, r10State.value.machines))
        r10Pairing.closePanel(expectedHubGen = 101L)
        // Reopening Confirm panel for the returning row restores active polling cleanly:
        r10Pairing.openConfirmPanel("m-reappear", expectedHubGen = 101L)
        assertFalse(r10State.value.computerPairing.panelContinuityLost)
        assertTrue("Reopened panel for returning computer resumes countdown/polling loop", r10Pairing.isWaitingLoopActiveForTest())
        r10Pairing.closePanel(expectedHubGen = 101L)

        // 6. P2-04: Explicit Review(machineId) NEVER silently falls back to another pending computer!
        val pendA = testMachine("pend-a", name = "A", online = false, trust = "pending", errorCode = "never_connected")
        val pendB = testMachine("pend-b", name = "B", online = true, trust = "pending")
        assertNull(
            "P2-04: pendingToConfirm with explicit missing preferredId must return null, NEVER another machine",
            SpatialComputerPairingModel.pendingToConfirm(listOf(pendB), preferredId = "pend-a"),
        )
        assertEquals(
            "Generic pendingToConfirm(preferredId=null) still picks online pending computer",
            "pend-b",
            SpatialComputerPairingModel.pendingToConfirm(listOf(pendA, pendB), preferredId = null)?.id,
        )
        r10State.value = r10State.value.copy(machines = listOf(pendB))
        r10Pairing.openConfirmPanel("pend-a", expectedHubGen = 101L)
        assertEquals("P2-04: Review(pend-a) must stay bound to pend-a (Unavailable), NOT silently switch to pend-b", "pend-a", r10State.value.computerPairing.confirmingMachineId)
        assertEquals(SpatialComputerPairingStage.Unavailable, SpatialComputerPairingModel.stage(r10State.value.computerPairing, r10State.value.machines))
        assertTrue("P1-02(R14): Live Unavailable Review target keeps recovery polling loop active", r10Pairing.isWaitingLoopActiveForTest())

        // 7. P2-06: WebView allowlist strictly excludes 0.0.0.0.
        assertFalse(
            "P2-06: WebView forwarded loopback allowlist must remain strictly exclusive of 0.0.0.0",
            SpatialPortPreviewModel.isAllowedForwardedLoopbackUrl("http://0.0.0.0:41234/app", 41234),
        )

        // 9. P2-08: Mixed-validity manager rosters exclude blank-ID assistants from selectable count and list!
        val mixedSingleValid = ManagerRoster(
            managers = listOf(
                HubManager(id = ManagerRoster.ASSISTANT_MANAGER, name = "Main", online = true, isDefault = true),
                HubManager(id = "   ", name = "Ghost Blank", online = true),
            ),
            defaultId = ManagerRoster.ASSISTANT_MANAGER,
        )
        assertEquals(listOf(ManagerRoster.ASSISTANT_MANAGER), SpatialComputerPairingModel.validInstalledManagers(mixedSingleValid).map { it.id })
        assertFalse(
            "P2-08: Mixed roster with 1 valid + 1 blank-ID assistant must NOT show multi-manager selector",
            SpatialComputerPairingModel.hasMultipleSelectableManagers(mixedSingleValid),
        )
        val mixedTwoValid = ManagerRoster(
            managers = listOf(
                HubManager(id = ManagerRoster.ASSISTANT_MANAGER, name = "Main", online = true, isDefault = true),
                HubManager(id = "work", name = "Work", online = true),
                HubManager(id = "", name = "Broken Blank", online = true),
            ),
            defaultId = ManagerRoster.ASSISTANT_MANAGER,
        )
        assertEquals(listOf(ManagerRoster.ASSISTANT_MANAGER, "work"), SpatialComputerPairingModel.validInstalledManagers(mixedTwoValid).map { it.id })
        assertTrue(SpatialComputerPairingModel.hasMultipleSelectableManagers(mixedTwoValid))

        r10Runtime.hubCoroutineScope?.cancel()
        ctrlScope.cancel()
    }

    @Test
    fun round11DispatchedReservationsUnlistedSameNameAddStaleRejectAuthorityHiddenCapAckIpv6LocalAndLoopbackHub(): Unit = runBlocking {
        val ioDispatcher = StandardTestDispatcher()
        val ctrlScope = CoroutineScope(SupervisorJob() + Dispatchers.Unconfined)
        val controller = SpatialAppController(ctrlScope)
        val runtime = controller.runtimeForTest()
        val mgmtCoord = controller.machineManagementCoordinatorForTest()
        val pairingCoord = controller.computerPairingCoordinatorForTest()

        // 1. P1-1: Dispatched Confirm & Relink MUST retain request-owned reservations across temporary roster omission!
        val r11Runtime = SpatialHubRuntime()
        synchronized(r11Runtime.hubStorageLock) {
            r11Runtime.lifecycleGen = 110L
            r11Runtime.hubCoroutineScope = CoroutineScope(SupervisorJob() + ioDispatcher)
            r11Runtime.attachedMachinesWorkbenches.add(1L)
        }
        val r11State = MutableStateFlow(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("https://hub.example.test", "hub-r11", ConnectionState.Online),
                activeWebDestination = HubWebDestination.Machines,
                hubFeatures = setOf(MachinesAddFeature, MachineTrustFeature),
                computerPairing = SpatialComputerPairingState(hubGeneration = 110L),
                portPreview = persona.spacepro.state.SpatialPortPreviewState(hubGeneration = 110L),
            ),
        )
        val r11Wire = FakePairingWire()
        var sockGen: Long? = 1L
        val r11Refreshes = AtomicInteger(0)
        val r11Pairing = SpatialComputerPairingCoordinator(
            runtime = r11Runtime,
            state = r11State,
            ioDispatcher = ioDispatcher,
            onRequestLiveRefresh = { r11Refreshes.incrementAndGet() },
        ).apply {
            wireOverride = r11Wire
            liveSocketGenerationOverrideForTest = { sockGen }
            autoLoopEnabled = false
            clock = { 1_000_000L }
        }
        val mConfOmit = testMachine("m-conf-omit", name = "ConfirmOmit", online = true, trust = "pending")
        r11State.value = r11State.value.copy(machines = listOf(mConfOmit))
        synchronized(r11Runtime.hubStorageLock) {
            r11Pairing.onMachinesUpdatedLocked(listOf(mConfOmit), sourceSocketGen = 1L)
        }
        val confEntered = CompletableDeferred<Unit>()
        val confGate = CompletableDeferred<Unit>()
        r11Wire.confirmHandler = {
            confEntered.complete(Unit)
            withContext(NonCancellable) { confGate.await() }
        }
        r11Pairing.answerInlinePending("m-conf-omit", confirm = true, expectedHubGen = 110L)
        ioDispatcher.scheduler.runCurrent()
        withTimeout(5_000L) { confEntered.await() }
        // Temporarily omit m-conf-omit, then re-add it while Confirm is STILL executing on the wire!
        r11State.value = r11State.value.copy(machines = emptyList())
        synchronized(r11Runtime.hubStorageLock) {
            r11Pairing.onMachinesUpdatedLocked(emptyList(), sourceSocketGen = 1L)
        }
        r11State.value = r11State.value.copy(machines = listOf(mConfOmit))
        synchronized(r11Runtime.hubStorageLock) {
            r11Pairing.onMachinesUpdatedLocked(listOf(mConfOmit), sourceSocketGen = 1L)
        }
        // Conflicting Reject MUST STILL be blocked by the dispatched Confirm reservation AND UI must stay busy (P2-04)!
        assertEquals(
            "P2-04: Reappearing machine must keep visible Confirmed busy state while dispatched Confirm runs",
            SpatialComputerPairOutcome.Confirmed,
            r11State.value.computerPairing.activeDecisionByMachine["m-conf-omit"],
        )
        r11Pairing.answerInlinePending("m-conf-omit", confirm = false, expectedHubGen = 110L)
        ioDispatcher.scheduler.runCurrent()
        assertTrue("P1-1: Dispatched Confirm reservation must block Reject after transient omission", r11Wire.rejectCalls.isEmpty())
        assertTrue("P1-1: Shared exclusion query must stay true until Confirm exits finally", synchronized(r11Runtime.hubStorageLock) { r11Pairing.isMachineOpActiveLocked("m-conf-omit") })
        confGate.complete(Unit)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertFalse(synchronized(r11Runtime.hubStorageLock) { r11Pairing.isMachineOpActiveLocked("m-conf-omit") })
        assertNull(
            "P2-04: Dispatched Confirm busy projection must clear immediately once wire coroutine exits finally",
            r11State.value.computerPairing.activeDecisionByMachine["m-conf-omit"],
        )
        assertTrue(
            "P1-03(R19): Disappearance + reappearance renders continuity ambiguous; must NOT optimistically clear trust before authoritative refresh",
            r11State.value.machineById["m-conf-omit"]?.pending == true,
        )
        assertTrue(
            "P1-01 & P1-03(R19): Dispatched Confirm surviving omission+reappearance must trigger authoritative live refresh",
            r11Refreshes.get() >= 1,
        )

        // Same check for dispatched Relink across temporary roster omission!
        val mRelOmit = testMachine("m-rel-omit", name = "RelinkOmit", online = false, trust = "pending", errorCode = "never_connected")
        r11State.value = r11State.value.copy(machines = listOf(mRelOmit))
        synchronized(r11Runtime.hubStorageLock) {
            r11Pairing.onMachinesUpdatedLocked(listOf(mRelOmit), sourceSocketGen = 1L)
        }
        val relEntered = CompletableDeferred<Unit>()
        val relGate = CompletableDeferred<Unit>()
        r11Wire.againHandler = { id ->
            relEntered.complete(Unit)
            withContext(NonCancellable) { relGate.await() }
            ComputerCode(machine = id, name = "RelinkOmit", pairUrl = "https://hub.example.test/pair/rel-omit", expiresAt = 2_000_000L, added = false)
        }
        r11Pairing.openConfirmPanel("m-rel-omit", expectedHubGen = 110L)
        r11Pairing.requestNewLink("m-rel-omit", r11State.value.computerPairing.sessionToken, expectedHubGen = 110L)
        ioDispatcher.scheduler.runCurrent()
        withTimeout(5_000L) { relEntered.await() }
        // Temporarily omit m-rel-omit, then reappear -> Reject MUST STILL BE BLOCKED until Relink exits finally!
        r11State.value = r11State.value.copy(machines = emptyList())
        synchronized(r11Runtime.hubStorageLock) { r11Pairing.onMachinesUpdatedLocked(emptyList(), sourceSocketGen = 1L) }
        r11State.value = r11State.value.copy(machines = listOf(mRelOmit))
        synchronized(r11Runtime.hubStorageLock) { r11Pairing.onMachinesUpdatedLocked(listOf(mRelOmit), sourceSocketGen = 1L) }
        r11Wire.rejectCalls.clear()
        r11Pairing.answerInlinePending("m-rel-omit", confirm = false, expectedHubGen = 110L)
        ioDispatcher.scheduler.runCurrent()
        assertTrue("P1-1: Dispatched Relink reservation must block Reject after transient omission", r11Wire.rejectCalls.isEmpty())
        val refreshesBeforeRelOmit = r11Refreshes.get()
        relGate.complete(Unit)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertNull(
            "P2-03(R20): Disappearance + reappearance renders Relink continuity ambiguous; must NOT expose potentially stale code",
            r11State.value.computerPairing.code,
        )
        assertTrue(
            "P2-03(R20): Ambiguous Relink continuity after omission+reappearance must trigger authoritative live refresh",
            r11Refreshes.get() > refreshesBeforeRelOmit,
        )
        assertFalse(r11State.value.computerPairing.busy)
        r11Pairing.closePanel(expectedHubGen = 110L)

        // 2. P1-2: Same-name Add("LabBox") MUST be blocked while an unlisted pending LabBox has an in-flight Reject OR Wave 45 DELETE!
        r11Wire.rosterHandler = {
            ManagerRoster(
                managers = listOf(HubManager(id = ManagerRoster.ASSISTANT_MANAGER, name = "Main", online = true, isDefault = true)),
                defaultId = ManagerRoster.ASSISTANT_MANAGER,
            )
        }
        val mLabUnlist = testMachine("m-lab-unlist", name = "LabBox", online = false, trust = "pending", errorCode = "never_connected")
        r11State.value = r11State.value.copy(machines = listOf(mLabUnlist))
        synchronized(r11Runtime.hubStorageLock) { r11Pairing.onMachinesUpdatedLocked(listOf(mLabUnlist), sourceSocketGen = 1L) }
        val labRejEntered = CompletableDeferred<Unit>()
        val labRejGate = CompletableDeferred<Unit>()
        r11Wire.rejectHandler = {
            labRejEntered.complete(Unit)
            withContext(NonCancellable) { labRejGate.await() }
        }
        r11Pairing.answerInlinePending("m-lab-unlist", confirm = false, expectedHubGen = 110L)
        ioDispatcher.scheduler.runCurrent()
        withTimeout(5_000L) { labRejEntered.await() }
        // Manager disconnects -> LabBox disappears from visible roster while Reject is still in flight!
        r11State.value = r11State.value.copy(machines = emptyList())
        synchronized(r11Runtime.hubStorageLock) { r11Pairing.onMachinesUpdatedLocked(emptyList(), sourceSocketGen = 1L) }
        r11Wire.addCalls.clear()
        r11Pairing.openAddPanel(expectedHubGen = 110L)
        ioDispatcher.scheduler.advanceUntilIdle()
        r11Pairing.updateNameDraft("labbox", expectedHubGen = 110L)
        r11Pairing.submitAdd(expectedSessionToken = r11State.value.computerPairing.sessionToken, expectedHubGen = 110L)
        ioDispatcher.scheduler.runCurrent()
        assertTrue("P1-2: Same-name Add must be blocked while unlisted LabBox has a dispatched Reject", r11Wire.addCalls.isEmpty())
        labRejGate.complete(Unit)
        ioDispatcher.scheduler.advanceUntilIdle()
        r11Wire.rejectHandler = {}

        // Also test Wave 45 DELETE on unlisted LabBox blocking Wave 46 same-name Add through production controller!
        val hubGen = 115L
        val mDelUnlist = testMachine("m-del-lab", name = "LabBox", online = false, trust = "pending", errorCode = "never_connected")
        val delLabEntered = CompletableDeferred<Unit>()
        val delLabGate = CompletableDeferred<Unit>()
        val mgmtWire = object : SpatialMachineManagementWire {
            override suspend fun remove(machineId: String): persona.core.contracts.api.MachineRemoveResult {
                delLabEntered.complete(Unit)
                withContext(NonCancellable) { delLabGate.await() }
                return persona.core.contracts.api.MachineRemoveResult(restartRequired = false)
            }
            override suspend fun rename(machineId: String, name: String): String = name
            override suspend fun reconnect(machineId: String) = Unit
            override suspend fun deploy(machineId: String) = Unit
            override suspend fun herdr(machineId: String) = throw UnsupportedOperationException()
            override suspend fun startHerdr(machineId: String) = throw UnsupportedOperationException()
            override suspend fun gatewayQuotas() = throw UnsupportedOperationException()
            override suspend fun launchers(machineId: String) = throw UnsupportedOperationException()
            override suspend fun launcherQuota(machineId: String, name: String, refresh: Boolean) = throw UnsupportedOperationException()
        }
        val prodPairWire = FakePairingWire().apply {
            rosterHandler = {
                ManagerRoster(
                    managers = listOf(HubManager(id = ManagerRoster.ASSISTANT_MANAGER, name = "Main", online = true, isDefault = true)),
                    defaultId = ManagerRoster.ASSISTANT_MANAGER,
                )
            }
        }
        mgmtCoord.wireOverride = mgmtWire
        mgmtCoord.liveSocketGenerationOverrideForTest = { 1L }
        pairingCoord.wireOverride = prodPairWire
        pairingCoord.liveSocketGenerationOverrideForTest = { 1L }
        pairingCoord.autoLoopEnabled = false
        controller.setLiveStateForTest(hubGen) { st ->
            st.copy(
                workspaceMode = WorkspaceMode.Live("http://127.0.0.1:18660", "hub-r11-ctrl", ConnectionState.Online),
                activeWebDestination = HubWebDestination.Machines,
                hubFeatures = setOf(MachinesAddFeature, MachineTrustFeature, SpatialMachineManagementModel.FEATURE_MACHINE_REMOVE),
                machines = listOf(mDelUnlist),
            )
        }
        synchronized(runtime.hubStorageLock) {
            runtime.hubCoroutineScope = ctrlScope
            runtime.activeHubUrl = "http://127.0.0.1:18660"
            mgmtCoord.onSocketReconnectedLocked(hubGen, null, readySockGen = 1L)
            mgmtCoord.markSocketReadyLocked(hubGen, null, readySockGen = 1L)
        }
        controller.reconcileLiveSnapshotForTest(machines = listOf(mDelUnlist), sourceSocketGen = 1L)
        controller.openRemoveMachineConfirm("m-del-lab", expectedHubGen = hubGen)
        controller.confirmRemoveMachine("m-del-lab", controller.state.value.machineManagement.removePrompt!!.confirmToken, expectedHubGen = hubGen)
        withTimeout(5_000L) { delLabEntered.await() }
        // Computer vanishes from visible roster while Wave 45 DELETE is still on the wire!
        controller.reconcileLiveSnapshotForTest(machines = emptyList(), sourceSocketGen = 1L)
        pairingCoord.openAddPanel(expectedHubGen = hubGen)
        pairingCoord.awaitActiveJobsForTest()
        pairingCoord.updateNameDraft("LabBox", expectedHubGen = hubGen)
        pairingCoord.submitAdd(expectedSessionToken = controller.state.value.computerPairing.sessionToken, expectedHubGen = hubGen)
        pairingCoord.awaitActiveJobsForTest()
        assertTrue("P1-2: Same-name Add must be blocked while unlisted LabBox has a dispatched Wave 45 DELETE", prodPairWire.addCalls.isEmpty())
        delLabGate.complete(Unit)
        controller.awaitMachineManagementJobsForTest()

        // 3. P1-3: Stale Reject ack from socket gen 1 MUST NOT erase newer socket gen 2 online-join history!
        val mStaleRej = testMachine("m-stale-rej", name = "StaleRej", online = false, trust = "pending", errorCode = "never_connected")
        sockGen = 1L
        r11State.value = r11State.value.copy(machines = listOf(mStaleRej))
        synchronized(r11Runtime.hubStorageLock) {
            r11Pairing.onSocketReconnectedLocked(110L, readySockGen = 1L)
            r11Pairing.onMachinesUpdatedLocked(listOf(mStaleRej), sourceSocketGen = 1L)
        }
        val staleRejEntered = CompletableDeferred<Unit>()
        val staleRejGate = CompletableDeferred<Unit>()
        r11Wire.rejectHandler = {
            staleRejEntered.complete(Unit)
            withContext(NonCancellable) { staleRejGate.await() }
        }
        r11Pairing.answerInlinePending("m-stale-rej", confirm = false, expectedHubGen = 110L)
        ioDispatcher.scheduler.runCurrent()
        withTimeout(5_000L) { staleRejEntered.await() }
        // Reconnect to socket gen 2 -> fresh roster observes m-stale-rej ONLINE, then offline never_connected!
        sockGen = 2L
        synchronized(r11Runtime.hubStorageLock) {
            r11Pairing.onSocketReconnectedLocked(110L, readySockGen = 2L)
            r11State.value = r11State.value.copy(machines = listOf(mStaleRej.copy(online = true, errorCode = null)))
            r11Pairing.onMachinesUpdatedLocked(listOf(mStaleRej.copy(online = true, errorCode = null)), sourceSocketGen = 2L)
            r11State.value = r11State.value.copy(machines = listOf(mStaleRej))
            r11Pairing.onMachinesUpdatedLocked(listOf(mStaleRej), sourceSocketGen = 2L)
        }
        // Now delayed gen-1 Reject ack returns ok=true!
        staleRejGate.complete(Unit)
        ioDispatcher.scheduler.advanceUntilIdle()
        // Close & reopen Review -> gen-2 join history MUST STILL BE INTACT (joinedOnline == true, relink blocked)!
        r11Pairing.openConfirmPanel("m-stale-rej", expectedHubGen = 110L)
        r11Pairing.closePanel(expectedHubGen = 110L)
        r11Pairing.openConfirmPanel("m-stale-rej", expectedHubGen = 110L)
        assertTrue("P1-3: Stale gen-1 Reject ack MUST NOT erase newer gen-2 join history", r11State.value.computerPairing.joinedOnline)
        r11Wire.againCalls.clear()
        r11Pairing.requestNewLink("m-stale-rej", r11State.value.computerPairing.sessionToken, expectedHubGen = 110L)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertTrue("P1-3: Relink must stay blocked after stale gen-1 Reject ack", r11Wire.againCalls.isEmpty())
        r11Wire.rejectHandler = {}

        // 4. P2-1: Delayed Reject A ack after equal-cardinality replacement [A,B] -> [B,C] (hidden X) MUST NOT clear tooManyPending!
        val capA = testMachine("r11-a", name = "A", online = true, trust = "pending")
        val capB = testMachine("r11-b", name = "B", online = true, trust = "pending")
        val capC = testMachine("r11-c", name = "C", online = true, trust = "pending")
        r11State.value = r11State.value.copy(machines = listOf(capA, capB))
        synchronized(r11Runtime.hubStorageLock) { r11Pairing.onMachinesUpdatedLocked(listOf(capA, capB), sourceSocketGen = 2L) }
        r11Wire.addHandler = { _, _, _ -> throw HubFailure(HubError.RateLimited, status = 429, code = "too_many_pending") }
        r11Pairing.openAddPanel(expectedHubGen = 110L)
        ioDispatcher.scheduler.advanceUntilIdle()
        r11Pairing.updateNameDraft("HiddenCapAck", expectedHubGen = 110L)
        r11Pairing.submitAdd(expectedSessionToken = r11State.value.computerPairing.sessionToken, expectedHubGen = 110L)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertTrue(r11State.value.computerPairing.tooManyPending)
        val capRejEntered = CompletableDeferred<Unit>()
        val capRejGate = CompletableDeferred<Unit>()
        r11Wire.rejectHandler = {
            capRejEntered.complete(Unit)
            withContext(NonCancellable) { capRejGate.await() }
        }
        r11Pairing.removeBlockingPending("r11-a", r11State.value.computerPairing.sessionToken, expectedHubGen = 110L)
        ioDispatcher.scheduler.runCurrent()
        withTimeout(5_000L) { capRejEntered.await() }
        // Roster replaces [A, B] -> [B, C] BEFORE Reject A ack arrives!
        r11State.value = r11State.value.copy(machines = listOf(capB, capC))
        synchronized(r11Runtime.hubStorageLock) { r11Pairing.onMachinesUpdatedLocked(listOf(capB, capC), sourceSocketGen = 2L) }
        assertTrue(r11State.value.computerPairing.tooManyPending)
        // Now Reject A ack arrives -> filtering A from [B, C] leaves 2 pending (no net reduction!) -> MUST STAY BLOCKED!
        capRejGate.complete(Unit)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertTrue(
            "P2-1: Delayed Reject A ack after [A,B] -> [B,C] replacement MUST keep tooManyPending=true",
            r11State.value.computerPairing.tooManyPending,
        )

        // 5. P2-2 & P1-04(R19): Canonical IPv6/non-standard loopback & unspecified hosts are blocked by
        //    WebView forwarded loopback allowlist AND non-main-frame subresource containment!
        for (blockedLocal in listOf(
            "http://[::]:41234/app",
            "http://[0:0:0:0:0:0:0:0]:41234/app",
            "http://[0:0:0:0:0:0:0:1]:41234/app",
            "http://[::ffff:127.0.0.1]:41234/app",
            "http://127.0.0.2:41234/app",
        )) {
            assertFalse(SpatialPortPreviewModel.isAllowedForwardedLoopbackUrl(blockedLocal, 41234))
            assertTrue(
                SpatialPortPreviewModel.shouldBlockPreviewWebRequest(
                    url = blockedLocal,
                    expectedLocalPort = 41234,
                    isDemo = false,
                    demoBaseUrl = null,
                    isForMainFrame = false,
                ),
            )
        }

        r11Runtime.hubCoroutineScope?.cancel()
        ctrlScope.cancel()
    }

    @Test
    fun round12PendingPortGateUnicodeNamesBlockingOwnershipDuplicateCapLocalHostFormsQueryLinksIdempotentPathAndTeardown(): Unit = runBlocking {
        val ioDispatcher = StandardTestDispatcher()
        val ctrlScope = CoroutineScope(SupervisorJob() + Dispatchers.Unconfined)
        val controller = SpatialAppController(ctrlScope)
        val runtime = controller.runtimeForTest()
        val mgmtCoord = controller.machineManagementCoordinatorForTest()
        val pairingCoord = controller.computerPairingCoordinatorForTest()
        val portCoord = controller.portPreviewCoordinatorForTest()

        // 1. P1-01: Online pending computers refuse open, probe, custom open/probe AND retire an existing preview
        // when a confirmed computer transitions to pending while staying online!
        val r12Runtime = SpatialHubRuntime()
        synchronized(r12Runtime.hubStorageLock) {
            r12Runtime.lifecycleGen = 120L
            r12Runtime.hubCoroutineScope = CoroutineScope(SupervisorJob() + ioDispatcher)
            r12Runtime.attachedMachinesWorkbenches.add(1L)
        }
        val mConfirmedOnline = testMachine("m-r12", name = "Studio", online = true, trust = null)
        val mPendingOnline = testMachine("m-r12", name = "Studio", online = true, trust = "pending")
        val r12State = MutableStateFlow(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("https://hub.example.test", "hub-r12", ConnectionState.Online),
                activeWebDestination = HubWebDestination.Machines,
                hubFeatures = setOf(MachinesAddFeature, MachineTrustFeature),
                machines = listOf(mConfirmedOnline),
                computerPairing = SpatialComputerPairingState(hubGeneration = 120L),
                portPreview = persona.spacepro.state.SpatialPortPreviewState(hubGeneration = 120L),
            ),
        )
        val r12PortWire = FakePortWire()
        val r12Port = SpatialPortPreviewCoordinator(
            runtime = r12Runtime,
            state = r12State,
            ioDispatcher = ioDispatcher,
            demoStringsProvider = ::testDemoStrings,
        ).apply {
            wireOverride = r12PortWire
            closeDispatcherForTest = { it.close() }
        }
        r12Port.openPortPreview("m-r12", 5173, expectedHubGen = 120L)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertEquals("m-r12", r12State.value.portPreview.activePreview?.machineId)
        assertTrue(SpatialPortPreviewModel.isMachineEligibleForPreview(mConfirmedOnline))
        assertFalse(SpatialPortPreviewModel.isMachineEligibleForPreview(mPendingOnline))
        // Authoritative transition confirmed -> pending while online MUST retire active preview and opener!
        r12State.value = r12State.value.copy(machines = listOf(mPendingOnline))
        synchronized(r12Runtime.hubStorageLock) { r12Port.onMachinesUpdatedLocked(listOf(mPendingOnline)) }
        withTimeout(5_000L) { r12Port.awaitPendingClosesForTest() }
        assertNull("P1-01: Transitioning to pending while online must retire active preview", r12State.value.portPreview.activePreview)
        // New opens & probes on online pending machine produce ZERO wire calls!
        r12PortWire.openCalls.clear()
        r12PortWire.probeCalls.clear()
        r12Port.updateCustomPortDraft("m-r12", "3000", expectedHubGen = 120L)
        r12Port.openPortPreview("m-r12", 5173, expectedHubGen = 120L)
        r12Port.openCustomPort("m-r12", expectedHubGen = 120L)
        r12Port.probePort("m-r12", 5173, force = true, expectedHubGen = 120L)
        r12Port.probeCustomPort("m-r12", expectedHubGen = 120L)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertTrue("P1-01: Pending computer must produce zero open wire calls", r12PortWire.openCalls.isEmpty())
        assertTrue("P1-01: Pending computer must produce zero probe wire calls", r12PortWire.probeCalls.isEmpty())

        // 2. P2-01: Unicode case-insensitive name equivalence (`Σ` vs `ς`) holds identically across temporary omission
        // for BOTH pairing Reject AND Wave 45 DELETE!
        assertTrue(SpatialComputerPairingModel.namesEquivalent("Σ", "ς"))
        val r12Wire = FakePairingWire().apply {
            rosterHandler = {
                ManagerRoster(
                    managers = listOf(HubManager(id = ManagerRoster.ASSISTANT_MANAGER, name = "Main", online = true, isDefault = true)),
                    defaultId = ManagerRoster.ASSISTANT_MANAGER,
                )
            }
        }
        val r12Pairing = SpatialComputerPairingCoordinator(
            runtime = r12Runtime,
            state = r12State,
            ioDispatcher = ioDispatcher,
        ).apply {
            wireOverride = r12Wire
            liveSocketGenerationOverrideForTest = { 1L }
            autoLoopEnabled = false
            clock = { 1_000_000L }
        }
        val mSigma = testMachine("m-sigma", name = "Σ", online = false, trust = "pending", errorCode = "never_connected")
        r12State.value = r12State.value.copy(machines = listOf(mSigma))
        synchronized(r12Runtime.hubStorageLock) { r12Pairing.onMachinesUpdatedLocked(listOf(mSigma), sourceSocketGen = 1L) }
        val sigmaRejEntered = CompletableDeferred<Unit>()
        val sigmaRejGate = CompletableDeferred<Unit>()
        r12Wire.rejectHandler = {
            sigmaRejEntered.complete(Unit)
            withContext(NonCancellable) { sigmaRejGate.await() }
        }
        r12Pairing.answerInlinePending("m-sigma", confirm = false, expectedHubGen = 120L)
        ioDispatcher.scheduler.runCurrent()
        withTimeout(5_000L) { sigmaRejEntered.await() }
        // Temporarily omit Σ -> Add with `ς` MUST STILL BE BLOCKED!
        r12State.value = r12State.value.copy(machines = emptyList())
        synchronized(r12Runtime.hubStorageLock) { r12Pairing.onMachinesUpdatedLocked(emptyList(), sourceSocketGen = 1L) }
        r12Wire.addCalls.clear()
        r12Pairing.openAddPanel(expectedHubGen = 120L)
        ioDispatcher.scheduler.advanceUntilIdle()
        r12Pairing.updateNameDraft("ς", expectedHubGen = 120L)
        r12Pairing.submitAdd(expectedSessionToken = r12State.value.computerPairing.sessionToken, expectedHubGen = 120L)
        ioDispatcher.scheduler.runCurrent()
        assertTrue("P2-01: Add('ς') must be blocked while unlisted 'Σ' has a dispatched Reject", r12Wire.addCalls.isEmpty())
        sigmaRejGate.complete(Unit)
        ioDispatcher.scheduler.advanceUntilIdle()
        r12Wire.rejectHandler = {}

        // Also test Wave 45 DELETE on unlisted 'Σ' blocking Add('ς')!
        val hubGen = 125L
        val delSigmaEntered = CompletableDeferred<Unit>()
        val delSigmaGate = CompletableDeferred<Unit>()
        val mgmtWire = object : SpatialMachineManagementWire {
            override suspend fun remove(machineId: String): persona.core.contracts.api.MachineRemoveResult {
                delSigmaEntered.complete(Unit)
                withContext(NonCancellable) { delSigmaGate.await() }
                return persona.core.contracts.api.MachineRemoveResult(restartRequired = false)
            }
            override suspend fun rename(machineId: String, name: String): String = name
            override suspend fun reconnect(machineId: String) = Unit
            override suspend fun deploy(machineId: String) = Unit
            override suspend fun herdr(machineId: String) = throw UnsupportedOperationException()
            override suspend fun startHerdr(machineId: String) = throw UnsupportedOperationException()
            override suspend fun gatewayQuotas() = throw UnsupportedOperationException()
            override suspend fun launchers(machineId: String) = throw UnsupportedOperationException()
            override suspend fun launcherQuota(machineId: String, name: String, refresh: Boolean) = throw UnsupportedOperationException()
        }
        val prodPairWire = FakePairingWire().apply {
            rosterHandler = {
                ManagerRoster(
                    managers = listOf(HubManager(id = ManagerRoster.ASSISTANT_MANAGER, name = "Main", online = true, isDefault = true)),
                    defaultId = ManagerRoster.ASSISTANT_MANAGER,
                )
            }
        }
        mgmtCoord.wireOverride = mgmtWire
        mgmtCoord.liveSocketGenerationOverrideForTest = { 1L }
        pairingCoord.wireOverride = prodPairWire
        pairingCoord.liveSocketGenerationOverrideForTest = { 1L }
        pairingCoord.autoLoopEnabled = false
        controller.setLiveStateForTest(hubGen) { st ->
            st.copy(
                workspaceMode = WorkspaceMode.Live("https://hub.example.test:7700", "hub-r12-ctrl", ConnectionState.Online),
                activeWebDestination = HubWebDestination.Machines,
                hubFeatures = setOf(MachinesAddFeature, MachineTrustFeature, SpatialMachineManagementModel.FEATURE_MACHINE_REMOVE),
                machines = listOf(mSigma),
            )
        }
        synchronized(runtime.hubStorageLock) {
            runtime.hubCoroutineScope = ctrlScope
            runtime.activeHubUrl = "https://hub.example.test:7700"
            mgmtCoord.onSocketReconnectedLocked(hubGen, null, readySockGen = 1L)
            mgmtCoord.markSocketReadyLocked(hubGen, null, readySockGen = 1L)
        }
        controller.reconcileLiveSnapshotForTest(machines = listOf(mSigma), sourceSocketGen = 1L)
        controller.openRemoveMachineConfirm("m-sigma", expectedHubGen = hubGen)
        controller.confirmRemoveMachine("m-sigma", controller.state.value.machineManagement.removePrompt!!.confirmToken, expectedHubGen = hubGen)
        withTimeout(5_000L) { delSigmaEntered.await() }
        controller.reconcileLiveSnapshotForTest(machines = emptyList(), sourceSocketGen = 1L)
        pairingCoord.openAddPanel(expectedHubGen = hubGen)
        pairingCoord.awaitActiveJobsForTest()
        pairingCoord.updateNameDraft("ς", expectedHubGen = hubGen)
        pairingCoord.submitAdd(expectedSessionToken = controller.state.value.computerPairing.sessionToken, expectedHubGen = hubGen)
        pairingCoord.awaitActiveJobsForTest()
        assertTrue("P2-01: Add('ς') must be blocked while unlisted 'Σ' has a dispatched Wave 45 DELETE", prodPairWire.addCalls.isEmpty())
        delSigmaGate.complete(Unit)
        controller.awaitMachineManagementJobsForTest()

        // 3. P2-02: Delayed blocking-list Reject A (both success AND failure!) MUST NOT clear newer Reject B's
        // removingBlockingId marker or clobber the active cap baseline!
        val blkA = testMachine("blk-a", name = "A", online = true, trust = "pending")
        val blkB = testMachine("blk-b", name = "B", online = true, trust = "pending")
        val blkC = testMachine("blk-c", name = "C", online = true, trust = "pending")
        r12State.value = r12State.value.copy(machines = listOf(blkA, blkB))
        synchronized(r12Runtime.hubStorageLock) { r12Pairing.onMachinesUpdatedLocked(listOf(blkA, blkB), sourceSocketGen = 1L) }
        r12Wire.addHandler = { _, _, _ -> throw HubFailure(HubError.RateLimited, status = 429, code = "too_many_pending") }
        r12Pairing.openAddPanel(expectedHubGen = 120L)
        ioDispatcher.scheduler.advanceUntilIdle()
        val blkTok = r12State.value.computerPairing.sessionToken
        r12Pairing.updateNameDraft("CapTest", expectedHubGen = 120L)
        r12Pairing.submitAdd(expectedSessionToken = blkTok, expectedHubGen = 120L)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertTrue(r12State.value.computerPairing.tooManyPending)

        // (a) A succeeds while B is still running!
        val rejAEntered = CompletableDeferred<Unit>()
        val rejAGate = CompletableDeferred<Unit>()
        val rejBEntered = CompletableDeferred<Unit>()
        val rejBGate = CompletableDeferred<Unit>()
        r12Wire.rejectHandler = { id ->
            if (id == "blk-a") {
                rejAEntered.complete(Unit)
                withContext(NonCancellable) { rejAGate.await() }
            } else {
                rejBEntered.complete(Unit)
                withContext(NonCancellable) { rejBGate.await() }
            }
        }
        r12Pairing.removeBlockingPending("blk-a", blkTok, expectedHubGen = 120L)
        ioDispatcher.scheduler.runCurrent()
        withTimeout(5_000L) { rejAEntered.await() }
        // Roster becomes [B, C] -> clears A's blocking marker while retaining cap!
        r12State.value = r12State.value.copy(machines = listOf(blkB, blkC))
        synchronized(r12Runtime.hubStorageLock) { r12Pairing.onMachinesUpdatedLocked(listOf(blkB, blkC), sourceSocketGen = 1L) }
        assertNull(r12State.value.computerPairing.removingBlockingId)
        assertTrue(r12State.value.computerPairing.tooManyPending)
        // User starts Reject B in the same panel session!
        r12Pairing.removeBlockingPending("blk-b", blkTok, expectedHubGen = 120L)
        ioDispatcher.scheduler.runCurrent()
        withTimeout(5_000L) { rejBEntered.await() }
        assertEquals("blk-b", r12State.value.computerPairing.removingBlockingId)
        // Subsequent roster reconciliation while A is STILL omitted MUST NOT clear B's removingBlockingId!
        synchronized(r12Runtime.hubStorageLock) { r12Pairing.onMachinesUpdatedLocked(listOf(blkB, blkC), sourceSocketGen = 1L) }
        assertEquals("P2-02: Reconciling roster with omitted A must NOT clear B's removingBlockingId", "blk-b", r12State.value.computerPairing.removingBlockingId)
        // Delayed A completion (success) MUST NOT clear B's removingBlockingId or cap!
        rejAGate.complete(Unit)
        ioDispatcher.scheduler.runCurrent()
        assertEquals("P2-02: Delayed A success must NOT clear B's removingBlockingId", "blk-b", r12State.value.computerPairing.removingBlockingId)
        assertTrue("P2-02: Delayed A success after replacement must preserve cap", r12State.value.computerPairing.tooManyPending)
        rejBGate.complete(Unit)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertNull(r12State.value.computerPairing.removingBlockingId)
        assertFalse("B's completion reduced [B, C] -> [C] and cleared cap", r12State.value.computerPairing.tooManyPending)

        // (b) Now verify delayed A FAILURE while B is still running preserves B's removingBlockingId AND cap!
        r12State.value = r12State.value.copy(machines = listOf(blkA, blkB))
        synchronized(r12Runtime.hubStorageLock) { r12Pairing.onMachinesUpdatedLocked(listOf(blkA, blkB), sourceSocketGen = 1L) }
        r12Pairing.submitAdd(expectedSessionToken = blkTok, expectedHubGen = 120L)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertTrue(r12State.value.computerPairing.tooManyPending)
        val failAEntered = CompletableDeferred<Unit>()
        val failAGate = CompletableDeferred<Unit>()
        val okBEntered = CompletableDeferred<Unit>()
        val okBGate = CompletableDeferred<Unit>()
        r12Wire.rejectHandler = { id ->
            if (id == "blk-a") {
                failAEntered.complete(Unit)
                withContext(NonCancellable) { failAGate.await() }
                throw HubFailure(HubError.Timeout, retryable = true)
            } else {
                okBEntered.complete(Unit)
                withContext(NonCancellable) { okBGate.await() }
            }
        }
        r12Pairing.removeBlockingPending("blk-a", blkTok, expectedHubGen = 120L)
        ioDispatcher.scheduler.runCurrent()
        withTimeout(5_000L) { failAEntered.await() }
        r12State.value = r12State.value.copy(machines = listOf(blkB, blkC))
        synchronized(r12Runtime.hubStorageLock) { r12Pairing.onMachinesUpdatedLocked(listOf(blkB, blkC), sourceSocketGen = 1L) }
        r12Pairing.removeBlockingPending("blk-b", blkTok, expectedHubGen = 120L)
        ioDispatcher.scheduler.runCurrent()
        withTimeout(5_000L) { okBEntered.await() }
        // Delayed A FAILS while B is still running!
        failAGate.complete(Unit)
        ioDispatcher.scheduler.runCurrent()
        assertEquals("P2-02: Delayed A failure must NOT clear B's removingBlockingId", "blk-b", r12State.value.computerPairing.removingBlockingId)
        assertTrue("P2-02: Delayed A failure must preserve tooManyPending blocking list & cap baseline", r12State.value.computerPairing.tooManyPending)
        assertEquals(
            "P1-03(R14): Superseded failure for omitted A must remain visible in blockingRemovalFailures",
            listOf("blk-a"),
            r12State.value.computerPairing.blockingRemovalFailures.map { it.machineId },
        )
        okBGate.complete(Unit)
        ioDispatcher.scheduler.advanceUntilIdle()
        r12Wire.rejectHandler = {}

        // 4. P2-03: Local decision completion deduplicates first-occurrence machines so shadowed duplicate pending entries
        // are NEVER miscounted as active pending slots!
        val dupA = testMachine("dup-a", name = "DupA", online = true, trust = "pending")
        val dupBConfirmed = testMachine("dup-b", name = "DupB", online = true, trust = null)
        val dupBShadowPending = testMachine("dup-b", name = "DupB", online = true, trust = "pending")
        val rawWithShadow = listOf(dupA, dupBConfirmed, dupBShadowPending)
        assertEquals(setOf("dup-a"), SpatialComputerPairingModel.pendingMachineIds(rawWithShadow))
        r12State.value = r12State.value.copy(machines = rawWithShadow)
        synchronized(r12Runtime.hubStorageLock) { r12Pairing.onMachinesUpdatedLocked(rawWithShadow, sourceSocketGen = 1L) }
        r12Pairing.submitAdd(expectedSessionToken = blkTok, expectedHubGen = 120L)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertTrue(r12State.value.computerPairing.tooManyPending)
        // Reject dup-a -> visible first-occurrence pending count drops 1 -> 0 (shadowed dup-b MUST NOT be counted)!
        r12Pairing.removeBlockingPending("dup-a", blkTok, expectedHubGen = 120L)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertFalse(
            "P2-03: Local decision completion must ignore shadowed duplicate pending entry and clear tooManyPending",
            r12State.value.computerPairing.tooManyPending,
        )

        // 5. P2-05 & P1-04(R19): Terminal DNS dots (`localhost.`, `dev.localhost.`) and browser numeric IPv4 forms
        //    (`0`, `2130706433`, `0x7f000001`, `0177.0.0.1`, `127.1`) are rejected on BOTH main-frame and subresources!
        for (localUrl in listOf(
            "http://localhost.:3000/app",
            "http://dev.localhost.:3000/app",
            "http://2130706433:3000/app",
            "http://0x7f000001:3000/app",
            "http://0177.0.0.1:3000/app",
            "http://127.1:3000/app",
            "http://0:3000/app",
            "http://0.0:3000/app",
        )) {
            assertFalse("P2-05: WebView allowlist must stay strict for $localUrl", SpatialPortPreviewModel.isAllowedForwardedLoopbackUrl(localUrl, 3000))
            assertTrue(
                "P1-04(R19): Subresource containment must block alternate loopback form $localUrl",
                SpatialPortPreviewModel.shouldBlockPreviewWebRequest(
                    url = localUrl,
                    expectedLocalPort = 3000,
                    isDemo = false,
                    demoBaseUrl = null,
                    isForMainFrame = false,
                ),
            )
        }

        // 7. P2-07: normalizePreviewPath enforces MAX_PATH_LENGTH AFTER prepending `/` (strictly idempotent)!
        val rel511 = "a".repeat(511)
        val rel512 = "a".repeat(512)
        val norm511 = SpatialPortPreviewModel.normalizePreviewPath(rel511)
        assertEquals("/$rel511", norm511)
        assertEquals(norm511, SpatialPortPreviewModel.normalizePreviewPath(norm511))
        assertNull("P2-07: 512-char relative path (513 with leading /) must reject cleanly", SpatialPortPreviewModel.normalizePreviewPath(rel512))
        // Opening custom port with 512-char relative path must surface InvalidPath (NOT silently drop)!
        r12State.value = r12State.value.copy(machines = listOf(mConfirmedOnline))
        r12Port.updateCustomPortDraft("m-r12", "3000", expectedHubGen = 120L)
        r12Port.updateCustomPathDraft("m-r12", rel512, expectedHubGen = 120L)
        r12Port.openCustomPort("m-r12", expectedHubGen = 120L)
        assertEquals(SpatialPortPreviewErrorKind.InvalidPath, r12State.value.portPreview.customErrorByMachine["m-r12"])

        // 8. P2-09: Controller open -> teardownActiveHubForTest() -> reactivate -> open closes prior opener cleanly!
        val teardownCloses = AtomicInteger(0)
        val teardownOpens = AtomicInteger(0)
        portCoord.wireOverride = null
        portCoord.openerFactoryForTest = {
            object : SpatialPortPreviewWire {
                override suspend fun open(
                    machineId: String,
                    port: Int,
                    path: String,
                    secure: Boolean,
                    listed: Boolean,
                ): String {
                    teardownOpens.incrementAndGet()
                    return "http://127.0.0.1:${43000 + (port % 1000)}$path"
                }
                override suspend fun probe(machineId: String, port: Int): PortProbe = PortProbe(listening = true, title = "App")
                override fun close() {
                    teardownCloses.incrementAndGet()
                }
            }
        }
        portCoord.closeDispatcherForTest = { it.close() }
        val mTd = testMachine("m-td", name = "Teardown Mac", online = true, trust = null)
        controller.setLiveStateForTest(hubGen) { st ->
            st.copy(
                workspaceMode = WorkspaceMode.Live("https://hub.example.test", "hub-r12-ctrl", ConnectionState.Online),
                machines = listOf(mTd),
            )
        }
        controller.openPortPreview("m-td", 3000, expectedHubGen = hubGen)
        withTimeout(5_000L) { portCoord.awaitActiveJobsForTest() }
        assertEquals(1, teardownOpens.get())
        assertEquals(0, teardownCloses.get())
        controller.teardownActiveHubForTest()
        assertEquals("P2-09: teardownActiveHubForTest must close retired portOpener exactly once", 1, teardownCloses.get())
        // Reactivate on next hubGen and open replacement preview — MUST NOT hang waiting on unclosed closeDone!
        val nextHubGen = synchronized(runtime.hubStorageLock) {
            runtime.hubCoroutineScope = ctrlScope
            runtime.lifecycleGen
        }
        controller.setLiveStateForTest(nextHubGen) { st ->
            st.copy(
                workspaceMode = WorkspaceMode.Live("https://hub.example.test", "hub-r12-next", ConnectionState.Online),
                machines = listOf(mTd),
            )
        }
        controller.openPortPreview("m-td", 5173, expectedHubGen = nextHubGen)
        withTimeout(5_000L) { portCoord.awaitActiveJobsForTest() }
        assertEquals("P2-09: Replacement preview after teardown must open cleanly", 2, teardownOpens.get())
        assertEquals(5173, controller.state.value.portPreview.activePreview?.remotePort)

        r12Runtime.hubCoroutineScope?.cancel()
        ctrlScope.cancel()
    }

    @Test
    fun round13AuthoritativeConfirmConvergenceErrorVisibilityIndexedPortsAndCanonicalIpv6(): Unit = runBlocking {
        val ioDispatcher = StandardTestDispatcher()
        val r13Runtime = SpatialHubRuntime()
        val r13Scope = CoroutineScope(SupervisorJob() + ioDispatcher)
        synchronized(r13Runtime.hubStorageLock) {
            r13Runtime.lifecycleGen = 130L
            r13Runtime.hubCoroutineScope = r13Scope
        }
        val r13State = MutableStateFlow(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("https://hub.example.test", "hub-r13", ConnectionState.Online),
                hubFeatures = setOf(MachinesAddFeature, MachineTrustFeature),
                computerPairing = SpatialComputerPairingState(hubGeneration = 130L),
            ),
        )
        val r13Wire = FakePairingWire().apply {
            rosterHandler = {
                ManagerRoster(
                    managers = listOf(HubManager(id = ManagerRoster.ASSISTANT_MANAGER, name = "Main", online = true, isDefault = true)),
                    defaultId = ManagerRoster.ASSISTANT_MANAGER,
                )
            }
        }
        var sockGen = 1L
        val refreshes = AtomicInteger(0)
        val r13Pairing = SpatialComputerPairingCoordinator(
            runtime = r13Runtime,
            state = r13State,
            ioDispatcher = ioDispatcher,
            onRequestLiveRefresh = { refreshes.incrementAndGet() },
        ).apply {
            wireOverride = r13Wire
            liveSocketGenerationOverrideForTest = { sockGen }
            autoLoopEnabled = false
            clock = { 1_000_000L }
        }

        // 1. P1-01: Transient roster omission during dispatched Confirm preserves convergence for:
        //    (a) reappeared machine + wire FAILURE -> surfaces actionable error, stays pending;
        //    (b) still-omitted machine + wire SUCCESS -> requests authoritative refresh;
        //    (c) socket authority change during omission -> refuses stale local mutation and requests refresh.
        val mFailOmit = testMachine("m-conf-fail", name = "ConfirmFailOmit", online = true, trust = "pending")
        r13State.value = r13State.value.copy(machines = listOf(mFailOmit))
        synchronized(r13Runtime.hubStorageLock) {
            r13Pairing.onMachinesUpdatedLocked(listOf(mFailOmit), sourceSocketGen = 1L)
        }
        val failEntered = CompletableDeferred<Unit>()
        val failGate = CompletableDeferred<Unit>()
        r13Wire.confirmHandler = {
            failEntered.complete(Unit)
            withContext(NonCancellable) { failGate.await() }
            throw HubFailure(HubError.Server, status = 403, code = "forbidden")
        }
        r13Pairing.answerInlinePending("m-conf-fail", confirm = true, expectedHubGen = 130L)
        ioDispatcher.scheduler.runCurrent()
        withTimeout(5_000L) { failEntered.await() }
        // Omit, then reappear pending while Confirm is still on wire.
        r13State.value = r13State.value.copy(machines = emptyList())
        synchronized(r13Runtime.hubStorageLock) { r13Pairing.onMachinesUpdatedLocked(emptyList(), sourceSocketGen = 1L) }
        r13State.value = r13State.value.copy(machines = listOf(mFailOmit))
        synchronized(r13Runtime.hubStorageLock) { r13Pairing.onMachinesUpdatedLocked(listOf(mFailOmit), sourceSocketGen = 1L) }
        val refreshesBeforeFailOmit = refreshes.get()
        failGate.complete(Unit)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertTrue("P1-01: Failed Confirm after omission+reappearance keeps machine pending", r13State.value.machineById["m-conf-fail"]?.pending == true)
        assertNull(
            "P2-01(R21): Failed Confirm after authoritative omission+reappearance must suppress stale inline error on potentially-replaced target",
            r13State.value.computerPairing.inlineCardErrorByMachine["m-conf-fail"],
        )
        assertTrue(
            "P2-01(R21): Ambiguous failed Confirm must request authoritative refresh",
            refreshes.get() > refreshesBeforeFailOmit,
        )
        assertNull(r13State.value.computerPairing.activeDecisionByMachine["m-conf-fail"])
        // Without omission/replacement, a genuine Confirm Forbidden failure still surfaces Forbidden on the inline card:
        r13Wire.confirmHandler = { throw HubFailure(HubError.Server, status = 403, code = "forbidden") }
        r13Pairing.answerInlinePending("m-conf-fail", confirm = true, expectedHubGen = 130L)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertEquals(
            "Uninterrupted Confirm Forbidden failure must surface Forbidden inline error",
            SpatialComputerPairingErrorKind.Forbidden,
            r13State.value.computerPairing.inlineCardErrorByMachine["m-conf-fail"]?.kind,
        )

        // (b) Confirm succeeds while machine is STILL omitted -> must trigger authoritative refresh.
        val mStillGone = testMachine("m-conf-gone", name = "StillGone", online = true, trust = "pending")
        r13State.value = r13State.value.copy(machines = listOf(mStillGone))
        synchronized(r13Runtime.hubStorageLock) { r13Pairing.onMachinesUpdatedLocked(listOf(mStillGone), sourceSocketGen = 1L) }
        val goneEntered = CompletableDeferred<Unit>()
        val goneGate = CompletableDeferred<Unit>()
        r13Wire.confirmHandler = {
            goneEntered.complete(Unit)
            withContext(NonCancellable) { goneGate.await() }
        }
        val refreshesBeforeGone = refreshes.get()
        r13Pairing.answerInlinePending("m-conf-gone", confirm = true, expectedHubGen = 130L)
        ioDispatcher.scheduler.runCurrent()
        withTimeout(5_000L) { goneEntered.await() }
        r13State.value = r13State.value.copy(machines = emptyList())
        synchronized(r13Runtime.hubStorageLock) { r13Pairing.onMachinesUpdatedLocked(emptyList(), sourceSocketGen = 1L) }
        goneGate.complete(Unit)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertTrue("P1-01: Confirm completing while omitted must request authoritative live refresh", refreshes.get() > refreshesBeforeGone)

        // (c) Confirm completes after socket authority rotates during omission -> must NOT apply stale trust mutation!
        val mAuthRot = testMachine("m-conf-rot", name = "AuthRot", online = true, trust = "pending")
        r13State.value = r13State.value.copy(machines = listOf(mAuthRot))
        synchronized(r13Runtime.hubStorageLock) { r13Pairing.onMachinesUpdatedLocked(listOf(mAuthRot), sourceSocketGen = 1L) }
        val rotEntered = CompletableDeferred<Unit>()
        val rotGate = CompletableDeferred<Unit>()
        r13Wire.confirmHandler = {
            rotEntered.complete(Unit)
            withContext(NonCancellable) { rotGate.await() }
        }
        val refreshesBeforeRot = refreshes.get()
        r13Pairing.answerInlinePending("m-conf-rot", confirm = true, expectedHubGen = 130L)
        ioDispatcher.scheduler.runCurrent()
        withTimeout(5_000L) { rotEntered.await() }
        r13State.value = r13State.value.copy(machines = emptyList())
        synchronized(r13Runtime.hubStorageLock) { r13Pairing.onMachinesUpdatedLocked(emptyList(), sourceSocketGen = 1L) }
        sockGen = 2L
        synchronized(r13Runtime.hubStorageLock) {
            r13Pairing.onSocketReconnectedLocked(130L, readySockGen = 2L)
        }
        r13State.value = r13State.value.copy(machines = listOf(mAuthRot))
        synchronized(r13Runtime.hubStorageLock) { r13Pairing.onMachinesUpdatedLocked(listOf(mAuthRot), sourceSocketGen = 2L) }
        rotGate.complete(Unit)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertTrue("P1-01: Stale-authority Confirm completion must NOT locally confirm machine", r13State.value.machineById["m-conf-rot"]?.pending == true)
        assertTrue("P1-01: Stale-authority Confirm completion must request authoritative refresh", refreshes.get() > refreshesBeforeRot)
        r13Wire.confirmHandler = {}

        // 2. P1-02 Trace A & Trace B:
        //    Trace A: Failed blocking-list removal stays visible alongside the blocking list!
        val cap1 = testMachine("cap-r13-1", name = "Cap1", online = false, trust = "pending")
        val cap2 = testMachine("cap-r13-2", name = "Cap2", online = false, trust = "pending")
        val cap3 = testMachine("cap-r13-3", name = "Cap3", online = false, trust = "pending")
        val capList = listOf(cap1, cap2, cap3)
        r13State.value = r13State.value.copy(machines = capList)
        synchronized(r13Runtime.hubStorageLock) { r13Pairing.onMachinesUpdatedLocked(capList, sourceSocketGen = 2L) }
        r13Wire.addHandler = { _, _, _ -> throw HubFailure(HubError.RateLimited, status = 429, code = "too_many_pending") }
        r13Pairing.openAddPanel(expectedHubGen = 130L)
        ioDispatcher.scheduler.advanceUntilIdle()
        r13Pairing.updateNameDraft("NewBox", expectedHubGen = 130L)
        val capTok = r13State.value.computerPairing.sessionToken
        r13Pairing.submitAdd(capTok, expectedHubGen = 130L)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertTrue(r13State.value.computerPairing.tooManyPending)
        assertEquals(SpatialComputerPairingErrorKind.TooManyPending, r13State.value.computerPairing.errorKind)
        assertFalse(
            "P1-02: Duplicate TooManyPending banner stays suppressed when blocking list is visible",
            SpatialComputerPairingModel.shouldShowPanelError(r13State.value.computerPairing, capList),
        )
        r13Wire.rejectHandler = { throw HubFailure(HubError.Server, status = 403, code = "forbidden") }
        r13Pairing.removeBlockingPending("cap-r13-1", capTok, expectedHubGen = 130L)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertTrue("P1-02 Trace A: Blocking list stays open after failed removal", r13State.value.computerPairing.tooManyPending)
        assertNull(r13State.value.computerPairing.removingBlockingId)
        assertEquals(SpatialComputerPairingErrorKind.Forbidden, r13State.value.computerPairing.errorKind)
        assertTrue(
            "P1-02 Trace A: Failed blocking-list removal MUST be visible alongside the blocking list",
            SpatialComputerPairingModel.shouldShowPanelError(r13State.value.computerPairing, capList),
        )
        // Even if another pending computer disappears lifting the cap, unrelated Forbidden error must NOT be wiped!
        r13State.value = r13State.value.copy(machines = listOf(cap1, cap2))
        synchronized(r13Runtime.hubStorageLock) { r13Pairing.onMachinesUpdatedLocked(listOf(cap1, cap2), sourceSocketGen = 2L) }
        assertFalse(r13State.value.computerPairing.tooManyPending)
        assertEquals(SpatialComputerPairingErrorKind.Forbidden, r13State.value.computerPairing.errorKind)
        r13Wire.rejectHandler = {}

        //    Trace B: Unrelated Add Forbidden/Failed error with 0 pending computers survives routine roster updates!
        val confirmedOnly = listOf(testMachine("m-ok-r13", name = "ReadyMac", online = true, trust = null))
        r13State.value = r13State.value.copy(machines = confirmedOnly)
        synchronized(r13Runtime.hubStorageLock) { r13Pairing.onMachinesUpdatedLocked(confirmedOnly, sourceSocketGen = 2L) }
        r13Pairing.closePanel(expectedHubGen = 130L)
        r13Pairing.openAddPanel(expectedHubGen = 130L)
        ioDispatcher.scheduler.advanceUntilIdle()
        r13Pairing.updateNameDraft("DeniedBox", expectedHubGen = 130L)
        r13Wire.addHandler = { _, _, _ -> throw HubFailure(HubError.Server, status = 403, code = "forbidden") }
        r13Pairing.submitAdd(r13State.value.computerPairing.sessionToken, expectedHubGen = 130L)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertFalse(r13State.value.computerPairing.tooManyPending)
        assertEquals(SpatialComputerPairingErrorKind.Forbidden, r13State.value.computerPairing.errorKind)
        // Routine roster update with ZERO pending computers arrives:
        synchronized(r13Runtime.hubStorageLock) { r13Pairing.onMachinesUpdatedLocked(confirmedOnly, sourceSocketGen = 2L) }
        assertEquals(
            "P1-02 Trace B: Routine 0-pending roster update must NOT erase unrelated Add error",
            SpatialComputerPairingErrorKind.Forbidden,
            r13State.value.computerPairing.errorKind,
        )
        assertTrue(SpatialComputerPairingModel.shouldShowPanelError(r13State.value.computerPairing, emptyList()))

        // 3. P1-03: Shared session-change-indexed discovered-ports projection reuses identical map instances in O(1)!
        val sActive1 = Session(
            sessionId = "s-p1",
            machineId = "m-idx",
            title = "Web App",
            ports = listOf(ListeningPort(port = 5173, title = "Vite"), ListeningPort(port = 3000, title = "API")),
        )
        val sArchived = Session(
            sessionId = "s-arch",
            machineId = "m-idx",
            title = "Archived",
            archived = true,
            ports = listOf(ListeningPort(port = 9999, title = "Old")),
        )
        val sAssistant = Session(
            sessionId = "s-asst",
            machineId = "m-idx",
            title = "Assistant",
            assistant = true,
            ports = listOf(ListeningPort(port = 8888, title = "Ignore")),
        )
        val sRemoved = Session(
            sessionId = "s-rem",
            machineId = "m-idx",
            title = "PendingRemoval",
            ports = listOf(ListeningPort(port = 7777, title = "Removing")),
        )
        val indexedState = SpatialUiState(
            sessions = listOf(sActive1, sArchived, sAssistant, sRemoved),
            agentLifecycle = persona.spacepro.state.SpatialAgentLifecycleState(pendingRemovals = setOf(sRemoved.key)),
        )
        indexedState.warmDiscoveredPortsIndex()
        val byMachine1 = indexedState.discoveredPortsByMachine
        val portMap1 = indexedState.listedPortMapByMachine
        assertEquals(listOf(3000, 5173), byMachine1["m-idx"]?.map { it.port })
        assertEquals(mapOf(3000 to "API", 5173 to "Vite"), portMap1["m-idx"])
        // Unrelated copy reuses exact same memoized maps without re-scanning sessions!
        val copiedState = indexedState.copy(drafts = mapOf(sActive1.key to "hello"))
        assertTrue("P1-03: Unrelated UI copy must reuse cached discoveredPortsByMachine map", byMachine1 === copiedState.discoveredPortsByMachine)
        assertTrue("P1-03: Unrelated UI copy must reuse cached listedPortMapByMachine map", portMap1 === copiedState.listedPortMapByMachine)
        // Session list replacement invalidates index cleanly.
        val updatedState = copiedState.copy(
            sessions = listOf(sActive1.copy(ports = listOf(ListeningPort(port = 4000, title = "Docs")))),
        )
        assertEquals(listOf(4000), updatedState.discoveredPortsByMachine["m-idx"]?.map { it.port })
        assertEquals(mapOf(4000 to "Docs"), updatedState.listedPortMapByMachine["m-idx"])

        // 5. P2-02: Non-loopback IPv6 literals are NOT permitted as forwarded WebView main-frame targets,
        //    while remaining allowed as ordinary remote subresources on valid ports!
        val ipv6ExpandedSettings = "https://[2001:db8:0:0:0:0:0:1]:7700/settings"
        assertFalse("P2-02: Forwarded WebView allowlist must stay strictly loopback-only", SpatialPortPreviewModel.isAllowedForwardedLoopbackUrl(ipv6ExpandedSettings, 7700))
        assertFalse(
            "Ordinary remote non-loopback IPv6 subresource on valid port remains permitted",
            SpatialPortPreviewModel.shouldBlockPreviewWebRequest(
                url = ipv6ExpandedSettings,
                expectedLocalPort = 45173,
                isDemo = false,
                demoBaseUrl = null,
                isForMainFrame = false,
            ),
        )

        r13Scope.cancel()
    }

    @Test
    fun round14RelinkOmissionUnavailableSupersededFailureHiddenManagersBoundedPortsCancellableStreamAndMarkdown(): Unit = runBlocking {
        val ioDispatcher = StandardTestDispatcher()
        val r14Runtime = SpatialHubRuntime()
        val r14Scope = CoroutineScope(SupervisorJob() + ioDispatcher)
        synchronized(r14Runtime.hubStorageLock) {
            r14Runtime.lifecycleGen = 140L
            r14Runtime.hubCoroutineScope = r14Scope
            r14Runtime.attachedMachinesWorkbenches.add(1L)
        }
        val r14State = MutableStateFlow(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("https://hub.example.test", "hub-r14", ConnectionState.Online),
                activeWebDestination = HubWebDestination.Machines,
                hubFeatures = setOf(MachinesAddFeature, MachineTrustFeature),
                computerPairing = SpatialComputerPairingState(hubGeneration = 140L),
                portPreview = persona.spacepro.state.SpatialPortPreviewState(hubGeneration = 140L),
            ),
        )
        val r14Wire = FakePairingWire().apply {
            rosterHandler = {
                ManagerRoster(
                    managers = listOf(HubManager(id = ManagerRoster.ASSISTANT_MANAGER, name = "Main", online = true, isDefault = true)),
                    defaultId = ManagerRoster.ASSISTANT_MANAGER,
                )
            }
        }
        val refreshes = AtomicInteger(0)
        val r14Pairing = SpatialComputerPairingCoordinator(
            runtime = r14Runtime,
            state = r14State,
            ioDispatcher = ioDispatcher,
            onRequestLiveRefresh = { refreshes.incrementAndGet() },
        ).apply {
            wireOverride = r14Wire
            liveSocketGenerationOverrideForTest = { 1L }
            autoLoopEnabled = true
            clock = { 1_000_000L }
        }

        // 1. P1-01(R14): Dispatched Relink across transient omission ->
        //    (a) reappears eligible + failure surfaces error;
        //    (b) remains absent on completion -> refuses to expose code AND triggers authoritative refresh!
        val mRelFail = testMachine("m-rel-fail", name = "RelinkFail", online = false, trust = "pending", errorCode = "never_connected")
        r14State.value = r14State.value.copy(machines = listOf(mRelFail))
        synchronized(r14Runtime.hubStorageLock) { r14Pairing.onMachinesUpdatedLocked(listOf(mRelFail), sourceSocketGen = 1L) }
        val rfEntered = CompletableDeferred<Unit>()
        val rfGate = CompletableDeferred<Unit>()
        r14Wire.againHandler = {
            rfEntered.complete(Unit)
            withContext(NonCancellable) { rfGate.await() }
            throw HubFailure(HubError.Server, status = 403, code = "forbidden")
        }
        r14Pairing.openConfirmPanel("m-rel-fail", expectedHubGen = 140L)
        r14Pairing.requestNewLink("m-rel-fail", r14State.value.computerPairing.sessionToken, expectedHubGen = 140L)
        ioDispatcher.scheduler.runCurrent()
        withTimeout(5_000L) { rfEntered.await() }
        // Omit, then reappear before wire failure returns.
        r14State.value = r14State.value.copy(machines = emptyList())
        synchronized(r14Runtime.hubStorageLock) { r14Pairing.onMachinesUpdatedLocked(emptyList(), sourceSocketGen = 1L) }
        assertEquals(SpatialComputerPairingStage.Unavailable, SpatialComputerPairingModel.stage(r14State.value.computerPairing, r14State.value.machines))
        r14State.value = r14State.value.copy(machines = listOf(mRelFail))
        synchronized(r14Runtime.hubStorageLock) { r14Pairing.onMachinesUpdatedLocked(listOf(mRelFail), sourceSocketGen = 1L) }
        val refreshesBeforeRelFail = refreshes.get()
        rfGate.complete(Unit)
        ioDispatcher.scheduler.runCurrent()
        assertFalse(r14State.value.computerPairing.busy)
        assertNull(
            "P2-03(R20): Disappearance + reappearance renders Relink continuity ambiguous; must suppress stale error and reconcile",
            r14State.value.computerPairing.errorKind,
        )
        assertTrue(
            "P2-03(R20): Ambiguous Relink failure after omission+reappearance must request authoritative refresh",
            refreshes.get() > refreshesBeforeRelFail,
        )
        // Reopen panel freshly (binding to the current row) and verify uninterrupted Forbidden still surfaces cleanly:
        r14Pairing.openConfirmPanel("m-rel-fail", expectedHubGen = 140L)
        r14Wire.againHandler = { throw HubFailure(HubError.Server, status = 403, code = "forbidden") }
        r14Pairing.requestNewLink("m-rel-fail", r14State.value.computerPairing.sessionToken, expectedHubGen = 140L)
        ioDispatcher.scheduler.runCurrent()
        assertEquals(
            "Uninterrupted Relink Forbidden failure must surface Forbidden error",
            SpatialComputerPairingErrorKind.Forbidden,
            r14State.value.computerPairing.errorKind,
        )
        r14Pairing.closePanel(expectedHubGen = 140L)

        // (b) Relink completes while target is STILL absent -> NEVER expose code AND call onRequestLiveRefresh!
        val mRelGone = testMachine("m-rel-gone", name = "RelinkGone", online = false, trust = "pending", errorCode = "never_connected")
        r14State.value = r14State.value.copy(machines = listOf(mRelGone))
        synchronized(r14Runtime.hubStorageLock) { r14Pairing.onMachinesUpdatedLocked(listOf(mRelGone), sourceSocketGen = 1L) }
        val rgEntered = CompletableDeferred<Unit>()
        val rgGate = CompletableDeferred<Unit>()
        r14Wire.againHandler = { id ->
            rgEntered.complete(Unit)
            withContext(NonCancellable) { rgGate.await() }
            ComputerCode(machine = id, name = "RelinkGone", pairUrl = "https://hub.example.test/pair/secret", expiresAt = 2_000_000L, added = false)
        }
        val refreshesBeforeRg = refreshes.get()
        r14Pairing.openConfirmPanel("m-rel-gone", expectedHubGen = 140L)
        r14Pairing.requestNewLink("m-rel-gone", r14State.value.computerPairing.sessionToken, expectedHubGen = 140L)
        ioDispatcher.scheduler.runCurrent()
        withTimeout(5_000L) { rgEntered.await() }
        r14State.value = r14State.value.copy(machines = emptyList())
        synchronized(r14Runtime.hubStorageLock) { r14Pairing.onMachinesUpdatedLocked(emptyList(), sourceSocketGen = 1L) }
        rgGate.complete(Unit)
        ioDispatcher.scheduler.runCurrent()
        assertNull("P1-01(R14): Still-absent Relink target must NEVER expose one-time code", r14State.value.computerPairing.code)
        assertFalse(r14State.value.computerPairing.busy)
        assertTrue("P1-01(R14): Still-absent Relink completion must request authoritative refresh", refreshes.get() > refreshesBeforeRg)

        // 2. P1-02(R14): Manual refreshStatus during Unavailable triggers poll + live refresh, while affirmative Reject -> Gone!
        val refreshesBeforeManual = refreshes.get()
        r14Pairing.refreshStatus(expectedHubGen = 140L)
        ioDispatcher.scheduler.runCurrent()
        assertTrue("P1-02(R14): Manual refreshStatus must request authoritative live refresh", refreshes.get() > refreshesBeforeManual)
        // Reappear -> old panel stays continuity-lost (P1-01(R21)); reopening binds freshly and Reject -> Gone!
        r14State.value = r14State.value.copy(machines = listOf(mRelGone))
        synchronized(r14Runtime.hubStorageLock) { r14Pairing.onMachinesUpdatedLocked(listOf(mRelGone), sourceSocketGen = 1L) }
        assertTrue(r14State.value.computerPairing.panelContinuityLost)
        r14Pairing.openConfirmPanel("m-rel-gone", expectedHubGen = 140L)
        r14Wire.rejectHandler = {}
        r14Pairing.answerPanel(
            confirm = false,
            expectedMachineId = "m-rel-gone",
            expectedSessionToken = r14State.value.computerPairing.sessionToken,
            expectedHubGen = 140L,
        )
        ioDispatcher.scheduler.runCurrent()
        assertEquals(SpatialComputerPairOutcome.Rejected, r14State.value.computerPairing.outcome)
        assertEquals(SpatialComputerPairingStage.Gone, SpatialComputerPairingModel.stage(r14State.value.computerPairing, r14State.value.machines))
        r14Pairing.closePanel(expectedHubGen = 140L)

        // 3. P1-03(R14): Superseded blocking-list failure for omitted A stays visible across subsequent
        //    omitting rosters AND dismisses cleanly on user acknowledgement!
        r14Pairing.autoLoopEnabled = false
        val blkA = testMachine("r14-a", name = "Alpha Box", online = false, trust = "pending")
        val blkB = testMachine("r14-b", name = "Beta Box", online = false, trust = "pending")
        val blkC = testMachine("r14-c", name = "Gamma Box", online = false, trust = "pending")
        r14State.value = r14State.value.copy(machines = listOf(blkA, blkB, blkC))
        synchronized(r14Runtime.hubStorageLock) { r14Pairing.onMachinesUpdatedLocked(listOf(blkA, blkB, blkC), sourceSocketGen = 1L) }
        r14Wire.addHandler = { _, _, _ -> throw HubFailure(HubError.RateLimited, status = 429, code = "too_many_pending") }
        r14Pairing.openAddPanel(expectedHubGen = 140L)
        ioDispatcher.scheduler.advanceUntilIdle()
        val blkTok = r14State.value.computerPairing.sessionToken
        r14Pairing.updateNameDraft("NewBox", expectedHubGen = 140L)
        r14Pairing.submitAdd(blkTok, expectedHubGen = 140L)
        ioDispatcher.scheduler.advanceUntilIdle()
        val failAEntered = CompletableDeferred<Unit>()
        val failAGate = CompletableDeferred<Unit>()
        val okBEntered = CompletableDeferred<Unit>()
        val okBGate = CompletableDeferred<Unit>()
        r14Wire.rejectHandler = { id ->
            if (id == "r14-a") {
                failAEntered.complete(Unit)
                withContext(NonCancellable) { failAGate.await() }
                throw HubFailure(HubError.Server, status = 403, code = "forbidden")
            } else {
                okBEntered.complete(Unit)
                withContext(NonCancellable) { okBGate.await() }
            }
        }
        r14Pairing.removeBlockingPending("r14-a", blkTok, expectedHubGen = 140L)
        ioDispatcher.scheduler.runCurrent()
        withTimeout(5_000L) { failAEntered.await() }
        // Omit A, start B, then fail A while A is still absent.
        r14State.value = r14State.value.copy(machines = listOf(blkB, blkC))
        synchronized(r14Runtime.hubStorageLock) { r14Pairing.onMachinesUpdatedLocked(listOf(blkB, blkC), sourceSocketGen = 1L) }
        r14Pairing.removeBlockingPending("r14-b", blkTok, expectedHubGen = 140L)
        ioDispatcher.scheduler.runCurrent()
        withTimeout(5_000L) { okBEntered.await() }
        failAGate.complete(Unit)
        ioDispatcher.scheduler.runCurrent()
        assertEquals("r14-b", r14State.value.computerPairing.removingBlockingId)
        val noticeA = r14State.value.computerPairing.blockingRemovalFailures.singleOrNull()
        assertNotNull("P1-03(R14): Omitted superseded failure for A must appear in blockingRemovalFailures", noticeA)
        assertEquals("r14-a", noticeA!!.machineId)
        assertEquals("Alpha Box", noticeA.machineName)
        assertEquals(SpatialComputerPairingErrorKind.Forbidden, noticeA.kind)
        // Subsequent roster update that STILL omits A MUST NOT prune A's visible failure notice!
        synchronized(r14Runtime.hubStorageLock) { r14Pairing.onMachinesUpdatedLocked(listOf(blkB, blkC), sourceSocketGen = 1L) }
        assertEquals(
            "P1-03(R14): Subsequent omitting roster must preserve visible blockingRemovalFailures",
            1,
            r14State.value.computerPairing.blockingRemovalFailures.size,
        )
        okBGate.complete(Unit)
        ioDispatcher.scheduler.advanceUntilIdle()
        // Dismissing by opId clears it cleanly.
        r14Pairing.dismissBlockingRemovalFailure(noticeA.opId, expectedHubGen = 140L)
        assertTrue(r14State.value.computerPairing.blockingRemovalFailures.isEmpty())
        r14Pairing.closePanel(expectedHubGen = 140L)

        // 4. P1-04(R14): Hidden assistants are excluded from selectable picker & selection, invalidated
        //    to visible default on refresh, while validInstalledManagers still accounts for ownership!
        val visibleDefault = HubManager(id = "main-mgr", name = "Main", online = true, isDefault = true, hidden = false)
        val hiddenBuiltin = HubManager(id = ManagerRoster.ASSISTANT_MANAGER, name = "Built-in", online = true, builtin = true, hidden = true)
        val secondVisible = HubManager(id = "work-mgr", name = "Work", online = true, hidden = false)
        val rosterWithHidden = ManagerRoster(managers = listOf(visibleDefault, hiddenBuiltin), defaultId = "main-mgr")
        assertEquals(listOf("main-mgr", ManagerRoster.ASSISTANT_MANAGER), SpatialComputerPairingModel.validInstalledManagers(rosterWithHidden).map { it.id })
        assertEquals(listOf("main-mgr"), SpatialComputerPairingModel.selectableInstalledManagers(rosterWithHidden).map { it.id })
        assertFalse("P1-04: 1 visible + 1 hidden manager must NOT render a multi-assistant picker", SpatialComputerPairingModel.hasMultipleSelectableManagers(rosterWithHidden))
        assertEquals("main-mgr", SpatialComputerPairingModel.selectedManager(rosterWithHidden, selectedManagerId = ManagerRoster.ASSISTANT_MANAGER, observedDefaultManagerId = null)?.id)

        // Load a roster where work-mgr is initially visible, select work-mgr, then refresh with work-mgr hidden!
        var hideWork = false
        r14Wire.rosterHandler = {
            ManagerRoster(
                managers = listOf(visibleDefault, secondVisible.copy(hidden = hideWork), hiddenBuiltin),
                defaultId = "main-mgr",
            )
        }
        r14Pairing.openAddPanel(expectedHubGen = 140L)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertTrue(SpatialComputerPairingModel.hasMultipleSelectableManagers(r14State.value.computerPairing.managerRoster))
        // Attempting to select hidden built-in manager is refused!
        r14Pairing.selectManager(ManagerRoster.ASSISTANT_MANAGER, expectedHubGen = 140L)
        assertEquals("main-mgr", r14State.value.computerPairing.selectedManagerId)
        // Selecting visible work-mgr succeeds!
        r14Pairing.selectManager("work-mgr", expectedHubGen = 140L)
        assertEquals("work-mgr", r14State.value.computerPairing.selectedManagerId)
        // Now work-mgr becomes hidden on roster refresh -> selection MUST invalidate to visible default!
        hideWork = true
        synchronized(r14Runtime.hubStorageLock) { r14Pairing.onManagersChangedLocked(140L) }
        ioDispatcher.scheduler.advanceUntilIdle()
        assertEquals(
            "P1-04: Selection that becomes hidden on roster refresh must fall back to visible default",
            "main-mgr",
            r14State.value.computerPairing.selectedManagerId,
        )
        r14Pairing.closePanel(expectedHubGen = 140L)

        // 5. P1-05(R14): Unseeded large session list (>64) misses O(1) peek, publishes loading without
        //    blocking UI thread, and resolves listed/title inside ioDispatcher before wire open;
        //    bounded confirmedGone expiry scans only presenceByKey (<= 64)!
        val mLarge = testMachine("m-large", name = "LargeMac", online = true, trust = null)
        val manySessions = (1..80).map { idx ->
            Session(
                sessionId = "s-big-$idx",
                machineId = "m-large",
                title = "Agent $idx",
                ports = if (idx == 80) listOf(ListeningPort(port = 5173, title = "Worker Indexed Vite")) else emptyList(),
            )
        }
        r14State.value = r14State.value.copy(
            machines = listOf(mLarge),
            sessions = manySessions,
            projectionMemo = persona.spacepro.state.SpatialUiProjectionMemo(),
        )
        assertNull("P1-05: Unseeded large session list must report cache miss on non-blocking O(1) peek", r14State.value.peekDiscoveredPortsIndex())
        val r14PortWire = FakePortWire()
        val r14Port = SpatialPortPreviewCoordinator(
            runtime = r14Runtime,
            state = r14State,
            ioDispatcher = ioDispatcher,
            demoStringsProvider = ::testDemoStrings,
        ).apply {
            wireOverride = r14PortWire
            closeDispatcherForTest = { it.close() }
        }
        r14Port.openPortPreview("m-large", 5173, expectedHubGen = 140L)
        // Before ioDispatcher runs, peek is STILL null (zero main-thread scan!) and loading preview is published!
        assertNull("P1-05: UI-thread openPortPreview must NOT synchronously scan >64 unseeded sessions", r14State.value.peekDiscoveredPortsIndex())
        assertTrue(r14State.value.portPreview.activePreview?.loading == true)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertNotNull("P1-05: Worker thread warms index during open", r14State.value.peekDiscoveredPortsIndex())
        assertTrue("P1-05: Worker-resolved open must pass listed=true to wire", r14PortWire.openCalls.single().listed)
        assertEquals("Worker Indexed Vite", r14State.value.portPreview.activePreview?.title)
        // Bounded confirmedGone expiry scans ONLY presenceByKey entries matching machineId!
        val nextExp = SpatialPortPreviewModel.nextConfirmedGoneExpiryMs(
            machineId = "m-large",
            presenceByKey = mapOf(
                "other:3000" to SpatialPortPresenceEntry(listening = false, checkedAtMs = 1_000L, confirmedGone = true),
                "m-large:5173" to SpatialPortPresenceEntry(listening = false, checkedAtMs = 5_000L, confirmedGone = true),
                "m-large:8000" to SpatialPortPresenceEntry(listening = false, checkedAtMs = 2_000L, confirmedGone = true),
            ),
            nowMs = 10_000L,
        )
        assertEquals(2_000L + SpatialPortPreviewModel.PRESENCE_GONE_TTL_MS, nextExp)

        // 6. P1-07(R14): Streaming `/api/v1/machines` body read stays wired to coroutine cancellation after headers!
        val readEntered = CompletableDeferred<Unit>()
        val closedLatch = java.util.concurrent.CountDownLatch(1)
        val blockingSource = object : okio.Source {
            override fun read(sink: okio.Buffer, byteCount: Long): Long {
                readEntered.complete(Unit)
                closedLatch.await()
                throw java.io.IOException("stream cancelled")
            }
            override fun timeout(): okio.Timeout = okio.Timeout.NONE
            override fun close() {
                closedLatch.countDown()
            }
        }
        val blockingBody = object : okhttp3.ResponseBody() {
            private val source = blockingSource.buffer()
            override fun contentType() = "application/json".toMediaType()
            override fun contentLength(): Long = -1L
            override fun source(): BufferedSource = source
            override fun close() {
                closedLatch.countDown()
            }
        }
        val streamingResponse = okhttp3.Response.Builder()
            .request(okhttp3.Request.Builder().url("https://hub.example.test/api/v1/machines").build())
            .protocol(okhttp3.Protocol.HTTP_1_1)
            .code(200)
            .message("OK")
            .body(blockingBody)
            .build()
        val streamJob = launch(Dispatchers.IO) {
            LiveSpatialComputerPairingWire.decodeStrictMachinesResponseCancellable(
                response = streamingResponse,
                cancelDispatcher = Dispatchers.IO,
            )
        }
        withTimeout(5_000L) { readEntered.await() }
        streamJob.cancel()
        withTimeout(5_000L) { streamJob.join() }
        assertTrue("P1-07(R14): Cancelling after headers must close streaming response and unblock read immediately", closedLatch.count == 0L)
        assertTrue(streamJob.isCancelled)

        r14Scope.cancel()
    }

    @Test
    fun round15HiddenOfflineGuardNon2xxCancelPanelReplaceFailurePortBudgetIndexedCountdownCanonicalForwardAndPrefixedHub(): Unit = runBlocking {
        val ioDispatcher = StandardTestDispatcher()
        val r15Runtime = SpatialHubRuntime()
        val r15Scope = CoroutineScope(SupervisorJob() + ioDispatcher)
        synchronized(r15Runtime.hubStorageLock) {
            r15Runtime.lifecycleGen = 150L
            r15Runtime.hubCoroutineScope = r15Scope
            r15Runtime.attachedMachinesWorkbenches.add(1L)
        }
        val r15State = MutableStateFlow(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("https://hub.example.test", "hub-r15", ConnectionState.Online),
                activeWebDestination = HubWebDestination.Machines,
                hubFeatures = setOf(MachinesAddFeature, MachineTrustFeature),
                computerPairing = SpatialComputerPairingState(hubGeneration = 150L),
                portPreview = persona.spacepro.state.SpatialPortPreviewState(hubGeneration = 150L),
            ),
        )
        val r15Wire = FakePairingWire()
        val r15Pairing = SpatialComputerPairingCoordinator(
            runtime = r15Runtime,
            state = r15State,
            ioDispatcher = ioDispatcher,
        ).apply {
            wireOverride = r15Wire
            liveSocketGenerationOverrideForTest = { 1L }
            autoLoopEnabled = false
            clock = { 1_000_000L }
        }

        // 1. P1-01(R15): Hidden built-in assistant + visible offline default MUST still trigger offline Add protection!
        val hiddenInstalled = HubManager(id = ManagerRoster.ASSISTANT_MANAGER, name = "Built-in", online = true, builtin = true, hidden = true)
        val offlineVisibleDefault = HubManager(id = "work-mgr", name = "Work Assistant", online = false, isDefault = true, hidden = false)
        val hiddenOfflineRoster = ManagerRoster(managers = listOf(offlineVisibleDefault, hiddenInstalled), defaultId = "work-mgr")
        assertFalse("Picker stays hidden with only 1 selectable assistant", SpatialComputerPairingModel.hasMultipleSelectableManagers(hiddenOfflineRoster))
        assertEquals(2, SpatialComputerPairingModel.validInstalledManagers(hiddenOfflineRoster).size)
        assertEquals(
            "P1-01(R15): Hidden installed manager + visible offline default must still block offline Add",
            "work-mgr",
            SpatialComputerPairingModel.offlineAssistantForAdding(hiddenOfflineRoster, null, null)?.id,
        )
        r15Wire.rosterHandler = { hiddenOfflineRoster }
        r15Pairing.openAddPanel(expectedHubGen = 150L)
        ioDispatcher.scheduler.advanceUntilIdle()
        r15Pairing.updateNameDraft("OfflineProtectedBox", expectedHubGen = 150L)
        r15Pairing.submitAdd(r15State.value.computerPairing.sessionToken, expectedHubGen = 150L)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertTrue("P1-01(R15): Offline visible default with hidden sibling must produce 0 add calls", r15Wire.addCalls.isEmpty())
        assertEquals(SpatialComputerPairingErrorKind.SelectedAssistantOffline, r15State.value.computerPairing.errorKind)
        r15Pairing.closePanel(expectedHubGen = 150L)

        // 2. P1-02(R15): Post-headers cancellation covers stalled NON-2XX response bodies through the production Call path!
        val server = java.net.ServerSocket(0, 1, java.net.InetAddress.getByName("127.0.0.1"))
        val headersSent = CompletableDeferred<Unit>()
        val clientDisconnected = java.util.concurrent.CountDownLatch(1)
        val serverThread = Thread {
            try {
                server.accept().use { sock ->
                    val reader = sock.getInputStream().bufferedReader()
                    while (true) {
                        val line = reader.readLine() ?: break
                        if (line.isEmpty()) break
                    }
                    val out = sock.getOutputStream()
                    out.write("HTTP/1.1 500 Internal Server Error\r\nContent-Type: application/json\r\nContent-Length: 4096\r\n\r\n{\"error\":\"stalled".toByteArray())
                    out.flush()
                    headersSent.complete(Unit)
                    // Wait until peer closes the TCP socket on call.cancel().
                    try {
                        while (sock.getInputStream().read() != -1) {
                            // drain
                        }
                    } catch (_: java.io.IOException) {
                        // expected on reset
                    } finally {
                        clientDisconnected.countDown()
                    }
                }
            } catch (_: Throwable) {
                clientDisconnected.countDown()
            }
        }.apply { isDaemon = true; start() }
        val okClient = okhttp3.OkHttpClient.Builder()
            .readTimeout(30, java.util.concurrent.TimeUnit.SECONDS)
            .build()
        try {
            val non2xxCall = okClient.newCall(
                okhttp3.Request.Builder()
                    .url("http://127.0.0.1:${server.localPort}/api/v1/machines")
                    .get()
                    .build(),
            )
            val wireViaCall = LiveSpatialComputerPairingWire(
                expectedRoute = null,
                requestFn = { _, _, _, _, _ -> throw AssertionError("Should use machinesCallFn") },
                rosterFn = { throw UnsupportedOperationException() },
                machinesCallFn = { LiveSpatialComputerPairingWire.MachinesCallHandle(non2xxCall) },
            )
            val non2xxJob = launch(Dispatchers.IO) { wireViaCall.machines() }
            withTimeout(5_000L) { headersSent.await() }
            non2xxJob.cancel()
            withTimeout(5_000L) { non2xxJob.join() }
            assertTrue("P1-02(R15): Cancelling during stalled non-2xx body must cancel underlying OkHttp Call", non2xxCall.isCanceled())
            assertTrue("P1-02(R15): Cancelling during stalled non-2xx body must tear down socket promptly", clientDisconnected.await(5, java.util.concurrent.TimeUnit.SECONDS))
        } finally {
            okClient.dispatcher.executorService.shutdown()
            okClient.connectionPool.evictAll()
            val _ = runCatching { server.close() }
            serverThread.join(2_000L)
        }

        // 3. P1-03(R15): Dispatched panel Confirm failure after panel replacement MUST NOT disappear,
        //    and inline failures on transiently omitted machines survive omitting rosters until confirmed!
        val mA = testMachine("r15-a", name = "Alpha Mac", online = true, trust = "pending")
        val mB = testMachine("r15-b", name = "Beta Mac", online = true, trust = "pending")
        r15State.value = r15State.value.copy(machines = listOf(mA, mB))
        synchronized(r15Runtime.hubStorageLock) { r15Pairing.onMachinesUpdatedLocked(listOf(mA, mB), sourceSocketGen = 1L) }
        val confAEntered = CompletableDeferred<Unit>()
        val confAGate = CompletableDeferred<Unit>()
        r15Wire.confirmHandler = {
            confAEntered.complete(Unit)
            withContext(NonCancellable) { confAGate.await() }
            throw HubFailure(HubError.Server, status = 403, code = "forbidden")
        }
        r15Pairing.openConfirmPanel("r15-a", expectedHubGen = 150L)
        val tokA = r15State.value.computerPairing.sessionToken
        r15Pairing.answerPanel(confirm = true, expectedMachineId = "r15-a", expectedSessionToken = tokA, expectedHubGen = 150L)
        ioDispatcher.scheduler.runCurrent()
        withTimeout(5_000L) { confAEntered.await() }
        // Close panel A and open replacement panel B while A is still dispatched!
        r15Pairing.openConfirmPanel("r15-b", expectedHubGen = 150L)
        confAGate.complete(Unit)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertEquals("r15-b", r15State.value.computerPairing.confirmingMachineId)
        assertNull("Replacement panel B errorKind must NOT be clobbered by A", r15State.value.computerPairing.errorKind)
        assertEquals(
            "P1-03(R15): Failed Confirm A after panel replacement must record inlineCardErrorByMachine[A]",
            SpatialComputerPairingErrorKind.Forbidden,
            r15State.value.computerPairing.inlineCardErrorByMachine["r15-a"]?.kind,
        )
        assertEquals(
            "P1-03(R15): Failed Confirm A after panel replacement must retain visible detached notice",
            listOf("r15-a"),
            r15State.value.computerPairing.blockingRemovalFailures.map { it.machineId },
        )
        // Transient roster omission of A MUST NOT prune A's unacknowledged error!
        r15State.value = r15State.value.copy(machines = listOf(mB))
        synchronized(r15Runtime.hubStorageLock) { r15Pairing.onMachinesUpdatedLocked(listOf(mB), sourceSocketGen = 1L) }
        assertEquals(
            "P1-03(R15): Omitting roster must NOT prune unacknowledged inline error for A",
            SpatialComputerPairingErrorKind.Forbidden,
            r15State.value.computerPairing.inlineCardErrorByMachine["r15-a"]?.kind,
        )
        assertEquals(1, r15State.value.computerPairing.blockingRemovalFailures.size)
        // Authoritative confirmation (!pending) clears A's error cleanly!
        val mAConfirmed = mA.copy(trust = null)
        r15State.value = r15State.value.copy(machines = listOf(mAConfirmed, mB))
        synchronized(r15Runtime.hubStorageLock) { r15Pairing.onMachinesUpdatedLocked(listOf(mAConfirmed, mB), sourceSocketGen = 1L) }
        assertNull(r15State.value.computerPairing.inlineCardErrorByMachine["r15-a"])
        assertTrue(r15State.value.computerPairing.blockingRemovalFailures.isEmpty())

        // 4. P1-04(R15): Single session with 200 ports exceeds fixed port budget and defers indexing to worker!
        val mManyPorts = testMachine("m-200p", name = "BusyDev", online = true, trust = null)
        val singleSession200Ports = listOf(
            Session(
                sessionId = "s-200p",
                machineId = "m-200p",
                title = "Monorepo",
                ports = (3000 until 3200).map { p -> ListeningPort(port = p, title = "Svc $p") },
            ),
        )
        assertFalse("P1-04(R15): 1 session with 200 ports must exceed fixed sync-index budget", SpatialPortPreviewModel.isWithinSyncIndexBudget(singleSession200Ports))
        r15State.value = r15State.value.copy(
            machines = listOf(mManyPorts),
            sessions = singleSession200Ports,
            projectionMemo = persona.spacepro.state.SpatialUiProjectionMemo(),
        )
        val r15PortWire = FakePortWire()
        val r15Port = SpatialPortPreviewCoordinator(
            runtime = r15Runtime,
            state = r15State,
            ioDispatcher = ioDispatcher,
            demoStringsProvider = ::testDemoStrings,
        ).apply {
            wireOverride = r15PortWire
            closeDispatcherForTest = { it.close() }
        }
        r15Port.openPortPreview("m-200p", 3150, expectedHubGen = 150L)
        assertNull("P1-04(R15): UI-thread openPortPreview must NOT synchronously index 200 ports", r15State.value.peekDiscoveredPortsIndex())
        assertTrue(r15State.value.portPreview.activePreview?.loading == true)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertTrue(r15PortWire.openCalls.single().listed)
        assertEquals("Svc 3150", r15State.value.portPreview.activePreview?.title)

        // 5. P1-05(R15): Indexed pendingMachines & resolveMachineIndexed reuse memoized structures across countdown ticks!
        val tickState0 = SpatialUiState(
            machines = listOf(mAConfirmed, mB),
            computerPairing = SpatialComputerPairingState(panelOpen = true, confirmingMachineId = "r15-b", nowMs = 1_000L),
        )
        val pendingRef0 = tickState0.pendingMachines
        assertEquals(listOf("r15-b"), pendingRef0.map { it.id })
        val tickState1 = tickState0.copy(computerPairing = tickState0.computerPairing.copy(nowMs = 2_000L))
        assertTrue("P1-05(R15): Countdown copy must reuse exact pendingMachines reference in O(1)", pendingRef0 === tickState1.pendingMachines)
        val resolvedIndexed = SpatialComputerPairingModel.resolveMachineIndexed(tickState1.computerPairing, tickState1.machineById)
        assertEquals("r15-b", resolvedIndexed?.id)
        assertEquals(
            SpatialComputerPairingStage.Joined,
            SpatialComputerPairingModel.stageForResolvedMachine(tickState1.computerPairing, resolvedIndexed),
        )

        // 6. P2-01(R15) & P1-04(R19): Alternate loopback forms remain strictly excluded from WebView allowlist!
        for (canonUrl in listOf(
            "http://localhost.:5173/app?tab=1#top",
            "http://[0:0:0:0:0:0:0:1]:5173/app?tab=1#top",
            "http://127.1:5173/app?tab=1#top",
        )) {
            assertFalse(
                "P2-01(R15): WebView allowlist remains independently strict for $canonUrl",
                SpatialPortPreviewModel.isAllowedForwardedLoopbackUrl(canonUrl, 5173),
            )
        }

        r15Scope.cancel()
    }

    @Test
    fun round16DetachedFailurePersistenceTerminalHttpFailureIndexedHotPathsBodyReadBarrierAndCaseSensitiveProxy(): Unit = runBlocking {
        val ioDispatcher = StandardTestDispatcher()
        val r16Runtime = SpatialHubRuntime()
        val r16Scope = CoroutineScope(SupervisorJob() + ioDispatcher)
        synchronized(r16Runtime.hubStorageLock) {
            r16Runtime.lifecycleGen = 160L
            r16Runtime.hubCoroutineScope = r16Scope
            r16Runtime.attachedMachinesWorkbenches.add(1L)
        }
        val r16State = MutableStateFlow(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("https://hub.example.test", "hub-r16", ConnectionState.Online),
                activeWebDestination = HubWebDestination.Machines,
                hubFeatures = setOf(MachinesAddFeature, MachineTrustFeature),
                computerPairing = SpatialComputerPairingState(hubGeneration = 160L),
                portPreview = persona.spacepro.state.SpatialPortPreviewState(hubGeneration = 160L),
            ),
        )
        val r16Wire = FakePairingWire()
        val r16Pairing = SpatialComputerPairingCoordinator(
            runtime = r16Runtime,
            state = r16State,
            ioDispatcher = ioDispatcher,
        ).apply {
            wireOverride = r16Wire
            liveSocketGenerationOverrideForTest = { 1L }
            autoLoopEnabled = false
            clock = { 2_000_000L }
        }

        // 1. P1-01(R16): Unrelated Add success MUST NOT clear detached failure notices for omitted computer A!
        val mA = testMachine("r16-a", name = "Alpha Mac", online = true, trust = "pending")
        val mB = testMachine("r16-b", name = "Beta Mac", online = true, trust = "pending")
        r16State.value = r16State.value.copy(machines = listOf(mA, mB))
        synchronized(r16Runtime.hubStorageLock) { r16Pairing.onMachinesUpdatedLocked(listOf(mA, mB), sourceSocketGen = 1L) }
        val confAEntered = CompletableDeferred<Unit>()
        val confAGate = CompletableDeferred<Unit>()
        r16Wire.confirmHandler = {
            confAEntered.complete(Unit)
            withContext(NonCancellable) { confAGate.await() }
            throw HubFailure(HubError.Server, status = 403, code = "forbidden")
        }
        r16Pairing.openConfirmPanel("r16-a", expectedHubGen = 160L)
        r16Pairing.answerPanel(
            confirm = true,
            expectedMachineId = "r16-a",
            expectedSessionToken = r16State.value.computerPairing.sessionToken,
            expectedHubGen = 160L,
        )
        ioDispatcher.scheduler.runCurrent()
        withTimeout(5_000L) { confAEntered.await() }
        // Replace panel with Add panel while A's confirmation is in flight.
        r16Wire.rosterHandler = { throw ManagersUnsupported() }
        r16Pairing.openAddPanel(expectedHubGen = 160L)
        ioDispatcher.scheduler.advanceUntilIdle()
        // Complete A's confirmation with failure, then omit A from the roster.
        confAGate.complete(Unit)
        ioDispatcher.scheduler.advanceUntilIdle()
        synchronized(r16Runtime.hubStorageLock) {
            r16State.value = r16State.value.copy(machines = listOf(mB))
            r16Pairing.onMachinesUpdatedLocked(listOf(mB), sourceSocketGen = 1L)
        }
        assertEquals(listOf("r16-a"), r16State.value.computerPairing.blockingRemovalFailures.map { it.machineId })
        // Now generate a pairing code for UNRELATED computer B -> A's detached failure MUST stay visible!
        r16Wire.addHandler = { name, _, _ ->
            ComputerCode(
                machine = "r16-new-b",
                name = name,
                pairUrl = "https://hub.example.test/pair/r16-new-b",
                expiresAt = 2_600_000L,
                trust = "pending",
                added = true,
            )
        }
        r16Pairing.updateNameDraft("New Gamma Box", expectedHubGen = 160L)
        r16Pairing.submitAdd(r16State.value.computerPairing.sessionToken, expectedHubGen = 160L)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertEquals("r16-new-b", r16State.value.computerPairing.code?.machine)
        assertEquals(
            "P1-01(R16): Unrelated Add success must preserve omitted computer A's detached failure notice",
            listOf("r16-a"),
            r16State.value.computerPairing.blockingRemovalFailures.map { it.machineId },
        )
        r16Pairing.closePanel(expectedHubGen = 160L)

        // 2. P1-02(R16): Production `/api/v1/machines` reports uncancelled active-authority 401 -> connection.revoke()
        //    even when snapshot/poll callers suppress exceptions, while rejecting rotated-authority / coded-403 / cancelled calls!
        val authConn = OkHttpHubConnection(
            config = HubConnectionConfig(
                hubId = "hub-r16-auth",
                fingerprint = null,
                token = "tok-active",
                endpoints = emptyList(),
                version = "test",
            ),
            initialNetwork = HubNetwork(id = "test"),
            connectOnCreation = false,
        )
        val routeA = HubRoute(Endpoint("https://hub-a.example.test"), Health(ok = true))
        val routeB = HubRoute(Endpoint("https://hub-b.example.test"), Health(ok = true))
        assertEquals(
            LiveSpatialComputerPairingWire.MachinesTerminalAction.Revoke,
            LiveSpatialComputerPairingWire.decideMachinesTerminalAction(
                connectionState = ConnectionState.Online,
                currentRoute = routeA,
                expectedRoute = routeA,
                currentToken = "tok-active",
                startToken = "tok-active",
                currentSocketGen = 7L,
                startSocketGen = 7L,
                failure = HubFailure(HubError.PairingExpired, status = 401, retryable = false),
            ),
        )
        assertEquals(
            LiveSpatialComputerPairingWire.MachinesTerminalAction.MarkIncompatible(
                persona.core.contracts.api.HubCompat.AppTooOld,
            ),
            LiveSpatialComputerPairingWire.decideMachinesTerminalAction(
                connectionState = ConnectionState.Online,
                currentRoute = routeA,
                expectedRoute = routeA,
                currentToken = "tok-active",
                startToken = "tok-active",
                currentSocketGen = 7L,
                startSocketGen = 7L,
                failure = HubFailure(HubError.Incompatible, status = 426, code = persona.core.contracts.api.HubCompat.CodeAppTooOld, retryable = false),
            ),
        )
        assertEquals(
            "Rotated route must NOT revoke",
            LiveSpatialComputerPairingWire.MachinesTerminalAction.Ignore,
            LiveSpatialComputerPairingWire.decideMachinesTerminalAction(
                connectionState = ConnectionState.Online,
                currentRoute = routeB,
                expectedRoute = routeA,
                currentToken = "tok-active",
                startToken = "tok-active",
                currentSocketGen = 7L,
                startSocketGen = 7L,
                failure = HubFailure(HubError.PairingExpired, status = 401, retryable = false),
            ),
        )
        assertEquals(
            "Rotated token must NOT revoke",
            LiveSpatialComputerPairingWire.MachinesTerminalAction.Ignore,
            LiveSpatialComputerPairingWire.decideMachinesTerminalAction(
                connectionState = ConnectionState.Online,
                currentRoute = routeA,
                expectedRoute = routeA,
                currentToken = "tok-new",
                startToken = "tok-active",
                currentSocketGen = 7L,
                startSocketGen = 7L,
                failure = HubFailure(HubError.PairingExpired, status = 401, retryable = false),
            ),
        )
        assertEquals(
            "Rotated socket generation must NOT revoke",
            LiveSpatialComputerPairingWire.MachinesTerminalAction.Ignore,
            LiveSpatialComputerPairingWire.decideMachinesTerminalAction(
                connectionState = ConnectionState.Online,
                currentRoute = routeA,
                expectedRoute = routeA,
                currentToken = "tok-active",
                startToken = "tok-active",
                currentSocketGen = 8L,
                startSocketGen = 7L,
                failure = HubFailure(HubError.PairingExpired, status = 401, retryable = false),
            ),
        )
        assertEquals(
            "Coded 403 (HubError.Server) must NOT revoke",
            LiveSpatialComputerPairingWire.MachinesTerminalAction.Ignore,
            LiveSpatialComputerPairingWire.decideMachinesTerminalAction(
                connectionState = ConnectionState.Online,
                currentRoute = routeA,
                expectedRoute = routeA,
                currentToken = "tok-active",
                startToken = "tok-active",
                currentSocketGen = 7L,
                startSocketGen = 7L,
                failure = HubFailure(HubError.Server, status = 403, code = "forbidden", retryable = false),
            ),
        )
        // Exercise real HTTP 401 + coded 403 over loopback through executeCancellableMachinesCall:
        val authServer = java.net.ServerSocket(0, 4, java.net.InetAddress.getByName("127.0.0.1"))
        val body403 = """{"error":"forbidden","code":"forbidden"}"""
        val body401 = """{"error":"unauthorized"}"""
        val authResponses = java.util.concurrent.ArrayBlockingQueue<String>(4).apply {
            add("HTTP/1.1 403 Forbidden\r\nContent-Type: application/json\r\nContent-Length: ${body403.toByteArray().size}\r\n\r\n$body403")
            add("HTTP/1.1 401 Unauthorized\r\nContent-Type: application/json\r\nContent-Length: ${body401.toByteArray().size}\r\n\r\n$body401")
        }
        val authServerThread = Thread {
            repeat(2) {
                try {
                    authServer.accept().use { sock ->
                        val reader = sock.getInputStream().bufferedReader()
                        while (true) {
                            val line = reader.readLine() ?: break
                            if (line.isEmpty()) break
                        }
                        val rawResp = authResponses.take()
                        sock.getOutputStream().apply {
                            write(rawResp.toByteArray())
                            flush()
                        }
                    }
                } catch (_: Throwable) {
                    // closed
                }
            }
        }.apply { isDaemon = true; start() }
        val authClient = okhttp3.OkHttpClient.Builder().build()
        try {
            val observedFailures = mutableListOf<HubFailure>()
            fun wireWithTerminalHook(): LiveSpatialComputerPairingWire = LiveSpatialComputerPairingWire(
                expectedRoute = routeA,
                requestFn = { _, _, _, _, _ -> throw AssertionError("Should use machinesCallFn") },
                rosterFn = { throw UnsupportedOperationException() },
                machinesCallFn = {
                    LiveSpatialComputerPairingWire.MachinesCallHandle(
                        call = authClient.newCall(
                            okhttp3.Request.Builder()
                                .url("http://127.0.0.1:${authServer.localPort}/api/v1/machines")
                                .get()
                                .build(),
                        ),
                        onTerminalFailure = { failure ->
                            observedFailures += failure
                            if (failure.kind == HubError.PairingExpired) {
                                authConn.revoke()
                            }
                        },
                    )
                },
            )
            // First: coded 403 -> suppressed by caller's getOrNull(), does NOT revoke authConn!
            val res403 = runCatching { wireWithTerminalHook().machines() }.getOrNull()
            assertNull(res403)
            assertEquals(HubError.Server, observedFailures.lastOrNull()?.kind)
            assertNotEquals(ConnectionState.Revoked, authConn.state.value)
            // Second: 401 -> even though caller suppresses with getOrNull(), executeCancellableMachinesCall
            // invokes onTerminalFailure -> authConn.revoke() transitions connection to Revoked!
            val res401 = runCatching { wireWithTerminalHook().machines() }.getOrNull()
            assertNull(res401)
            assertEquals(HubError.PairingExpired, observedFailures.lastOrNull()?.kind)
            assertEquals(
                "P1-02(R16): Uncancelled HTTP 401 from /api/v1/machines must revoke connection even when caller swallows exception",
                ConnectionState.Revoked,
                authConn.state.value,
            )
        } finally {
            authConn.close()
            authClient.dispatcher.executorService.shutdown()
            authClient.connectionPool.evictAll()
            val _ = runCatching { authServer.close() }
            authServerThread.join(2_000L)
        }

        // 3. P1-04(R16): Client-side response-body read barrier proving post-header cancellation ownership
        //    for BOTH stalled HTTP 500 AND stalled HTTP 200 through the production executeCancellableMachinesCall path!
        suspend fun verifyStalledProductionMachinesCancel(
            statusLine: String,
            bodyPrefix: String,
        ) {
            val srv = java.net.ServerSocket(0, 1, java.net.InetAddress.getByName("127.0.0.1"))
            val clientBodyReadBarrier = CompletableDeferred<Unit>()
            val clientDisconnected = java.util.concurrent.CountDownLatch(1)
            val srvThread = Thread {
                try {
                    srv.accept().use { sock ->
                        val reader = sock.getInputStream().bufferedReader()
                        while (true) {
                            val line = reader.readLine() ?: break
                            if (line.isEmpty()) break
                        }
                        val out = sock.getOutputStream()
                        out.write(
                            "$statusLine\r\nContent-Type: application/json\r\nContent-Length: 4096\r\n\r\n$bodyPrefix"
                                .toByteArray(),
                        )
                        out.flush()
                        try {
                            while (sock.getInputStream().read() != -1) {
                                // wait for peer socket close
                            }
                        } catch (_: java.io.IOException) {
                            // expected on reset
                        } finally {
                            clientDisconnected.countDown()
                        }
                    }
                } catch (_: Throwable) {
                    clientDisconnected.countDown()
                }
            }.apply { isDaemon = true; start() }
            val expectedPrefixBytes = bodyPrefix.toByteArray().size.toLong()
            val barrierClient = okhttp3.OkHttpClient.Builder()
                .readTimeout(30, java.util.concurrent.TimeUnit.SECONDS)
                .addInterceptor { chain ->
                    val resp = chain.proceed(chain.request())
                    val delegate = resp.body ?: return@addInterceptor resp
                    val wrapped = object : okhttp3.ResponseBody() {
                        private var totalRead = 0L
                        private val src = object : okio.ForwardingSource(delegate.source()) {
                            override fun read(sink: okio.Buffer, byteCount: Long): Long {
                                if (totalRead >= expectedPrefixBytes) {
                                    // Client has ALREADY consumed headers + initial body prefix and is now
                                    // entering the blocking body read inside HubFailure.from or decodeStrictMachinesBody!
                                    clientBodyReadBarrier.complete(Unit)
                                }
                                val n = super.read(sink, byteCount)
                                if (n > 0L) totalRead += n
                                return n
                            }
                        }.buffer()
                        override fun contentType() = delegate.contentType()
                        override fun contentLength() = delegate.contentLength()
                        override fun source(): BufferedSource = src
                        override fun close() = delegate.close()
                    }
                    resp.newBuilder().body(wrapped).build()
                }
                .build()
            try {
                val call = barrierClient.newCall(
                    okhttp3.Request.Builder()
                        .url("http://127.0.0.1:${srv.localPort}/api/v1/machines")
                        .get()
                        .build(),
                )
                val terminalCalls = mutableListOf<HubFailure>()
                val wire = LiveSpatialComputerPairingWire(
                    expectedRoute = null,
                    requestFn = { _, _, _, _, _ -> throw AssertionError("Should use machinesCallFn") },
                    rosterFn = { throw UnsupportedOperationException() },
                    machinesCallFn = {
                        LiveSpatialComputerPairingWire.MachinesCallHandle(
                            call = call,
                            onTerminalFailure = { terminalCalls += it },
                        )
                    },
                )
                val job = launch(Dispatchers.IO) { wire.machines() }
                withTimeout(5_000L) { clientBodyReadBarrier.await() }
                job.cancel()
                withTimeout(5_000L) { job.join() }
                assertTrue("P1-04(R16): $statusLine cancel after body-read barrier must cancel OkHttp Call", call.isCanceled())
                assertTrue("P1-04(R16): $statusLine cancel after body-read barrier must close socket", clientDisconnected.await(5, java.util.concurrent.TimeUnit.SECONDS))
                assertTrue("P1-04(R16): $statusLine job must be cancelled", job.isCancelled)
                assertTrue("P1-04(R16): Cancelled $statusLine call must NOT fire onTerminalFailure", terminalCalls.isEmpty())
            } finally {
                barrierClient.dispatcher.executorService.shutdown()
                barrierClient.connectionPool.evictAll()
                val _ = runCatching { srv.close() }
                srvThread.join(2_000L)
            }
        }
        verifyStalledProductionMachinesCancel("HTTP/1.1 500 Internal Server Error", "{\"error\":\"stalled")
        verifyStalledProductionMachinesCancel("HTTP/1.1 200 OK", "{\"machines\":[{\"id\":\"m1\"")

        // 4. P1-03(R16): Large 1,000-machine roster uses O(1) cached MachineIndex projections across
        //    confirm-open, Add submission, placedUnderManagerIndexed, and custom port preview/probe!
        val largeRoster = (0 until 998).map { idx ->
            testMachine("m-large-$idx", name = "Workstation $idx", online = true, trust = null, manager = "work-mgr")
        } + listOf(
            testMachine("m-large-998", name = "Pending Offline", online = false, trust = "pending", manager = "work-mgr"),
            testMachine("m-large-999", name = "Pending Online", online = true, trust = "pending", manager = "work-mgr"),
        )
        r16State.value = r16State.value.copy(machines = largeRoster).also { it.warmMachineIndex() }
        val keysRefBefore = r16State.value.machineById.keys
        val pendingIdsRefBefore = r16State.value.pendingMachineIds
        assertEquals("m-large-999", r16State.value.firstPendingConfirmMachine?.id)
        assertEquals(setOf("m-large-998", "m-large-999"), pendingIdsRefBefore)
        // Unrelated copy (e.g. countdown tick) preserves exact cached Map/Set identities!
        val copiedState = r16State.value.copy(computerPairing = r16State.value.computerPairing.copy(nowMs = 2_001_000L))
        assertSame(r16State.value.machineById, copiedState.machineById)
        assertSame(pendingIdsRefBefore, copiedState.pendingMachineIds)
        assertSame(r16State.value.firstPendingConfirmMachine, copiedState.firstPendingConfirmMachine)
        // placedUnderManagerIndexed matches placedUnderManager in O(1) for the last machine:
        val multiRoster = ManagerRoster(
            managers = listOf(
                HubManager(id = ManagerRoster.ASSISTANT_MANAGER, name = "Built-in", online = true, builtin = true),
                HubManager(id = "work-mgr", name = "Work Assistant", online = true),
            ),
            defaultId = ManagerRoster.ASSISTANT_MANAGER,
        )
        val reusedState = SpatialComputerPairingState(
            code = SpatialComputerPairingCode(
                machine = "m-large-999",
                name = "Pending Online",
                pairUrl = "https://hub.example.test/pair/m-large-999",
                expiresAtMs = 2_600_000L,
                added = false,
                manager = null,
            ),
            askedManagerId = ManagerRoster.ASSISTANT_MANAGER,
            askedRoster = multiRoster,
            managerRoster = multiRoster,
        )
        assertEquals(
            SpatialComputerPairingModel.placedUnderManager(reusedState, largeRoster, multiRoster),
            SpatialComputerPairingModel.placedUnderManagerIndexed(reusedState, r16State.value.machineById, multiRoster),
        )
        assertEquals(
            "Work Assistant",
            SpatialComputerPairingModel.placedUnderManagerIndexed(reusedState, r16State.value.machineById, multiRoster),
        )
        // Confirm-open picks online pending m-large-999 via cached O(1) firstPendingConfirmMachine,
        // and explicit preferred lookup picks m-large-998 via O(1) machineById:
        r16Pairing.openConfirmPanel(null, expectedHubGen = 160L)
        assertEquals("m-large-999", r16State.value.computerPairing.confirmingMachineId)
        r16Pairing.openConfirmPanel("m-large-998", expectedHubGen = 160L)
        assertEquals("m-large-998", r16State.value.computerPairing.confirmingMachineId)
        assertSame(keysRefBefore, r16State.value.machineById.keys)
        // Custom port probe/open on the last confirmed machine resolves cleanly via O(1) machineById:
        val r16PortWire = FakePortWire().apply {
            probeHandler = { mid, p ->
                assertEquals("m-large-997", mid)
                PortProbe(listening = true, title = "App $p")
            }
            openHandler = { call ->
                assertEquals("m-large-997", call.machineId)
                "http://127.0.0.1:45173${call.path}"
            }
        }
        val r16Port = SpatialPortPreviewCoordinator(
            runtime = r16Runtime,
            state = r16State,
            ioDispatcher = ioDispatcher,
            demoStringsProvider = ::testDemoStrings,
            demoDefaultAppTitleProvider = { "Demo Local App" },
        ).apply {
            wireOverride = r16PortWire
        }
        r16Port.updateCustomPortDraft("m-large-997", "5173", expectedHubGen = 160L)
        r16Port.probeCustomPort("m-large-997", expectedHubGen = 160L)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertTrue(r16State.value.portPreview.probeFeedbackByMachine["m-large-997"]?.listening == true)
        r16Port.openCustomPort("m-large-997", expectedHubGen = 160L)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertEquals("m-large-997", r16State.value.portPreview.activePreview?.machineId)
        assertEquals(45173, r16State.value.portPreview.activePreview?.localPort)

        r16Scope.cancel()
    }

    @Test
    fun round17SingleOwnerAuthorityDetachedCancellableMutationsInterleavedABIndicesDemoBudgetsConfirmedRejectAndOriginScheme(): Unit = runBlocking {
        val ioDispatcher = StandardTestDispatcher()
        val r17Runtime = SpatialHubRuntime()
        val r17Scope = CoroutineScope(SupervisorJob() + ioDispatcher)
        synchronized(r17Runtime.hubStorageLock) {
            r17Runtime.lifecycleGen = 170L
            r17Runtime.hubCoroutineScope = r17Scope
            r17Runtime.attachedMachinesWorkbenches.add(1L)
        }
        val r17State = MutableStateFlow(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("https://hub.example.test", "hub-r17", ConnectionState.Online),
                activeWebDestination = HubWebDestination.Machines,
                hubFeatures = setOf(MachinesAddFeature, MachineTrustFeature),
                computerPairing = SpatialComputerPairingState(hubGeneration = 170L),
                portPreview = persona.spacepro.state.SpatialPortPreviewState(hubGeneration = 170L),
            ),
        )
        val liveRefreshes = AtomicInteger(0)
        val r17Wire = FakePairingWire()
        val r17Pairing = SpatialComputerPairingCoordinator(
            runtime = r17Runtime,
            state = r17State,
            ioDispatcher = ioDispatcher,
            onRequestLiveRefresh = { liveRefreshes.incrementAndGet() },
        ).apply {
            wireOverride = r17Wire
            liveSocketGenerationOverrideForTest = { 1L }
            autoLoopEnabled = false
            clock = { 3_000_000L }
        }

        // 1. P1-01(R17): Require non-null authenticated socket generation AND refuse unowned direct revocation
        //    on multi-member group connections (routing group hubs through OkHttpHubConnection.request)!
        val routeA = HubRoute(Endpoint("https://hub-a.example.test"), Health(ok = true, hubId = "hub-home"))
        assertEquals(
            "P1-01(R17): Missing startSocketGen == null MUST be rejected fail-closed",
            LiveSpatialComputerPairingWire.MachinesTerminalAction.Ignore,
            LiveSpatialComputerPairingWire.decideMachinesTerminalAction(
                connectionState = ConnectionState.Online,
                currentRoute = routeA,
                expectedRoute = routeA,
                currentToken = "tok-home",
                startToken = "tok-home",
                currentSocketGen = 1L,
                startSocketGen = null,
                failure = HubFailure(HubError.PairingExpired, status = 401, retryable = false),
            ),
        )
        assertEquals(
            "P1-01(R17): Multi-member group connection MUST NEVER use unowned direct revoke()",
            LiveSpatialComputerPairingWire.MachinesTerminalAction.Ignore,
            LiveSpatialComputerPairingWire.decideMachinesTerminalAction(
                connectionState = ConnectionState.Online,
                currentRoute = routeA,
                expectedRoute = routeA,
                currentToken = "tok-home",
                startToken = "tok-home",
                currentSocketGen = 1L,
                startSocketGen = 1L,
                failure = HubFailure(HubError.PairingExpired, status = 401, retryable = false),
                hasGroupMembers = true,
            ),
        )
        val memberRevokedCalls = AtomicInteger(0)
        val singleConn = OkHttpHubConnection(
            config = HubConnectionConfig(
                hubId = "hub-home",
                fingerprint = null,
                token = "tok-home",
                endpoints = listOf(Endpoint("https://hub-home.example.test")),
                version = "test",
            ),
            initialNetwork = HubNetwork(id = "test"),
            connectOnCreation = false,
        )
        val groupConn = OkHttpHubConnection(
            config = HubConnectionConfig(
                hubId = "hub-home",
                fingerprint = null,
                token = "tok-home",
                endpoints = listOf(Endpoint("https://hub-home.example.test")),
                version = "test",
                members = listOf(
                    persona.core.hub.HubMember(
                        hubId = "hub-member-2",
                        fingerprint = null,
                        endpoints = listOf(Endpoint("https://hub-member-2.example.test")),
                        token = "tok-member-2",
                    ),
                ),
            ),
            initialNetwork = HubNetwork(id = "test"),
            onMemberRevoked = { _, _ -> memberRevokedCalls.incrementAndGet() },
            connectOnCreation = false,
        )
        try {
            assertFalse("Single-hub connection has no group members", LiveSpatialComputerPairingWire.hasGroupMembers(singleConn))
            assertTrue("Multi-member group connection must be detected", LiveSpatialComputerPairingWire.hasGroupMembers(groupConn))
            val groupErr = runCatching {
                LiveSpatialComputerPairingWire.buildSingleOwnerMachinesCall(
                    groupConn,
                    expectedRoute = null,
                    expectedSocketGen = 1L,
                    verifiedSingleOwner = true,
                )
            }.exceptionOrNull()
            assertTrue(
                "P1-01(R18): Group connection must fail closed with UnsupportedOperationException instead of uncancellable fallback",
                groupErr is UnsupportedOperationException,
            )
            // P2-07(R19): Unknown provenance (verifiedSingleOwner = false) MUST fail closed even on a single-hub connection!
            val unknownProvenanceErr = runCatching {
                LiveSpatialComputerPairingWire.buildSingleOwnerMachinesCall(
                    singleConn,
                    expectedRoute = null,
                    expectedSocketGen = 1L,
                    verifiedSingleOwner = false,
                )
            }.exceptionOrNull()
            assertTrue(
                "P2-07(R19): Unknown connection provenance must fail closed with UnsupportedOperationException",
                unknownProvenanceErr is UnsupportedOperationException,
            )
            // Unauthenticated single-owner connection (no route / no hello) rejects fail-closed:
            val unauthErr = runCatching {
                LiveSpatialComputerPairingWire.buildSingleOwnerMachinesCall(
                    singleConn,
                    expectedRoute = null,
                    expectedSocketGen = null,
                    verifiedSingleOwner = true,
                )
            }.exceptionOrNull()
            assertTrue("Unauthenticated single-owner call must throw HubFailure(NoNetwork)", (unauthErr as? HubFailure)?.kind == HubError.NoNetwork)
            // Calling reportMachinesTerminalFailure on groupConn refuses to revoke or attribute to any member:
            LiveSpatialComputerPairingWire.reportMachinesTerminalFailure(
                connection = groupConn,
                expectedRoute = routeA,
                startToken = "tok-home",
                startSocketGen = 1L,
                failure = HubFailure(HubError.PairingExpired, status = 401, retryable = false),
            )
            assertEquals(0, memberRevokedCalls.get())
            assertNotEquals(ConnectionState.Revoked, groupConn.state.value)
        } finally {
            singleConn.close()
            groupConn.close()
        }

        // 2. P1-02(R17): Closing a panel MUST NOT cancel an already-dispatched Add OR Relink (tested with
        //    genuinely CANCELLABLE wire awaits — NO NonCancellable!), keeping reservations active until wire exit!
        r17Wire.rosterHandler = { throw ManagersUnsupported() }
        val addEntered = CompletableDeferred<Unit>()
        val addGate = CompletableDeferred<Unit>()
        var addWasCancelled = false
        r17Wire.addHandler = { name, _, _ ->
            addEntered.complete(Unit)
            try {
                // Deliberately cancellable (NO NonCancellable!) to catch premature panel-close job.cancel()!
                addGate.await()
            } catch (c: kotlinx.coroutines.CancellationException) {
                addWasCancelled = true
                throw c
            }
            ComputerCode(
                machine = "r17-added",
                name = name,
                pairUrl = "https://hub.example.test/pair/r17-added",
                expiresAt = 3_600_000L,
                trust = "pending",
                added = true,
            )
        }
        r17Pairing.openAddPanel(expectedHubGen = 170L)
        ioDispatcher.scheduler.advanceUntilIdle()
        r17Pairing.updateNameDraft("DetachedBox", expectedHubGen = 170L)
        r17Pairing.submitAdd(r17State.value.computerPairing.sessionToken, expectedHubGen = 170L)
        ioDispatcher.scheduler.runCurrent()
        withTimeout(5_000L) { addEntered.await() }
        val refreshesBeforeClose = liveRefreshes.get()
        // Close panel while Add is already dispatched on wire!
        r17Pairing.closePanel(expectedHubGen = 170L)
        ioDispatcher.scheduler.runCurrent()
        assertFalse("P1-02(R17): Closing panel MUST NOT cancel already-dispatched Add coroutine", addWasCancelled)
        // Reopen Add panel and try submitting a competing same-name Add -> MUST be blocked by active reservation!
        r17Pairing.openAddPanel(expectedHubGen = 170L)
        ioDispatcher.scheduler.runCurrent()
        r17Pairing.updateNameDraft("detachedbox", expectedHubGen = 170L)
        r17Pairing.submitAdd(r17State.value.computerPairing.sessionToken, expectedHubGen = 170L)
        ioDispatcher.scheduler.runCurrent()
        assertEquals("Competing same-name Add must stay blocked until detached Add exits wire", 1, r17Wire.addCalls.size)
        // Now release the detached Add -> suppresses stale presentation in new panel AND triggers live refresh!
        addGate.complete(Unit)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertFalse(addWasCancelled)
        assertNull("Detached Add must not overwrite replacement panel's code", r17State.value.computerPairing.code)
        assertTrue("Detached Add success must request authoritative refresh", liveRefreshes.get() > refreshesBeforeClose)
        r17Pairing.closePanel(expectedHubGen = 170L)

        // Same cancellable proof for already-dispatched Relink across panel close:
        val relinkTarget = testMachine("r17-relink", name = "RelinkBox", online = false, trust = "pending", errorCode = "never_connected")
        r17State.value = r17State.value.withMachinesIndexed(listOf(relinkTarget))
        synchronized(r17Runtime.hubStorageLock) { r17Pairing.onMachinesUpdatedLocked(listOf(relinkTarget), sourceSocketGen = 1L) }
        val relinkEntered = CompletableDeferred<Unit>()
        val relinkGate = CompletableDeferred<Unit>()
        var relinkWasCancelled = false
        r17Wire.againHandler = { mid ->
            relinkEntered.complete(Unit)
            try {
                relinkGate.await()
            } catch (c: kotlinx.coroutines.CancellationException) {
                relinkWasCancelled = true
                throw c
            }
            ComputerCode(
                machine = mid,
                name = "RelinkBox",
                pairUrl = "https://hub.example.test/pair/$mid-2",
                expiresAt = 3_600_000L,
                trust = "pending",
                added = false,
            )
        }
        r17Pairing.openConfirmPanel("r17-relink", expectedHubGen = 170L)
        r17Pairing.requestNewLink(
            expectedMachineId = "r17-relink",
            expectedSessionToken = r17State.value.computerPairing.sessionToken,
            expectedHubGen = 170L,
        )
        ioDispatcher.scheduler.runCurrent()
        withTimeout(5_000L) { relinkEntered.await() }
        val refreshesBeforeRelinkClose = liveRefreshes.get()
        r17Pairing.closePanel(expectedHubGen = 170L)
        ioDispatcher.scheduler.runCurrent()
        assertFalse("P1-02(R17): Closing panel MUST NOT cancel already-dispatched Relink coroutine", relinkWasCancelled)
        // Competing inline Reject while detached Relink is on the wire MUST remain blocked!
        r17Pairing.answerInlinePending("r17-relink", confirm = false, expectedHubGen = 170L)
        ioDispatcher.scheduler.runCurrent()
        assertTrue("Competing Reject must stay blocked while detached Relink is in flight", r17Wire.rejectCalls.isEmpty())
        relinkGate.complete(Unit)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertFalse(relinkWasCancelled)
        assertNull(r17State.value.computerPairing.relinkingMachineId)
        assertTrue("Detached Relink success must request authoritative refresh", liveRefreshes.get() > refreshesBeforeRelinkClose)

        // 3. P1-03(R17): Interleaved A/B roster & session snapshots MUST NOT evict each other or synchronously
        //    re-enumerate on the UI thread (proven with element-counting lists)!
        class CountingList<T>(private val delegate: List<T>) : AbstractList<T>() {
            val elementReads = AtomicInteger(0)
            override val size: Int get() = delegate.size
            override fun get(index: Int): T {
                elementReads.incrementAndGet()
                return delegate[index]
            }
        }
        val listA = CountingList((0 until 200).map { i -> testMachine("a-$i", name = "A$i", online = true, trust = if (i == 199) "pending" else null) })
        val listB = CountingList((0 until 200).map { i -> testMachine("b-$i", name = "B$i", online = true, trust = if (i == 199) "pending" else null) })
        val stateA = SpatialUiState().withMachinesIndexed(listA)
        val readsAAfterBuild = listA.elementReads.get()
        assertEquals(200, readsAAfterBuild)
        // Worker builds overlapping snapshot B from stateA (sharing projectionMemo!):
        val stateB = stateA.withMachinesIndexed(listB)
        val readsBAfterBuild = listB.elementReads.get()
        assertEquals(200, readsBAfterBuild)
        // Now interleave reads on BOTH stateA, stateB, and copies of each -> ZERO re-enumerations!
        repeat(5) { tick ->
            val aCopy = stateA.copy(computerPairing = stateA.computerPairing.copy(nowMs = tick.toLong()))
            val bCopy = stateB.copy(computerPairing = stateB.computerPairing.copy(nowMs = tick.toLong()))
            assertEquals("a-199", aCopy.firstPendingConfirmMachine?.id)
            assertEquals("b-199", bCopy.firstPendingConfirmMachine?.id)
            assertEquals("a-150", aCopy.machineById["a-150"]?.id)
            assertEquals("b-150", bCopy.machineById["b-150"]?.id)
            assertEquals(setOf("a-199"), aCopy.pendingMachineIds)
            assertEquals(setOf("b-199"), bCopy.pendingMachineIds)
            assertEquals(setOf("a-199"), aCopy.pendingIdsForEquivalentName("A199"))
            assertEquals(setOf("b-199"), bCopy.pendingIdsForEquivalentName("b199"))
        }
        assertEquals("P1-03(R17): Interleaved reads of stateA must perform 0 re-enumerations", readsAAfterBuild, listA.elementReads.get())
        assertEquals("P1-03(R17): Interleaved reads of stateB must perform 0 re-enumerations", readsBAfterBuild, listB.elementReads.get())

        // 4. P1-04(R17): Demo pending cap, O(1) polledMachineById, AND bounded cold Demo port probe on >64 sessions!
        val polledCounting = CountingList((0 until 100).map { i -> testMachine("p-$i", name = "P$i", online = true, trust = "pending") })
        val cpPolled = SpatialComputerPairingState(confirmingMachineId = "p-99", polledMachines = polledCounting)
        repeat(20) {
            assertEquals("p-99", SpatialComputerPairingModel.resolveMachineIndexed(cpPolled, emptyMap())?.id)
        }
        assertEquals("P1-04(R17): polledMachineById lazy index must scan polledMachines at most once", 100, polledCounting.elementReads.get())

        val demoRuntime = SpatialHubRuntime()
        val demoScope = CoroutineScope(SupervisorJob() + ioDispatcher)
        synchronized(demoRuntime.hubStorageLock) {
            demoRuntime.lifecycleGen = 171L
            demoRuntime.hubCoroutineScope = demoScope
        }
        val coldDemoSessions = CountingList(
            (0 until 100).map { i ->
                Session(
                    sessionId = "ds-$i",
                    machineId = "demo-mac",
                    title = "Session $i",
                    ports = if (i == 99) listOf(ListeningPort(port = 5173, title = "Cold Vite")) else emptyList(),
                )
            },
        )
        val demoState = MutableStateFlow(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Demo,
                sessions = coldDemoSessions,
                computerPairing = SpatialComputerPairingState(hubGeneration = 171L),
                portPreview = persona.spacepro.state.SpatialPortPreviewState(hubGeneration = 171L),
            ).withMachinesIndexed(listOf(testMachine("demo-mac", name = "Demo Mac", online = true))),
        )
        val demoPortCoord = SpatialPortPreviewCoordinator(
            runtime = demoRuntime,
            state = demoState,
            ioDispatcher = ioDispatcher,
            demoStringsProvider = ::testDemoStrings,
            demoDefaultAppTitleProvider = { "Demo Local App" },
        )
        demoPortCoord.probePort("demo-mac", 5173, force = true, recordMachineFeedback = true, expectedHubGen = 171L)
        assertEquals(
            "P1-04(R17): Cold Demo probe on 100 sessions must perform 0 synchronous session enumerations on caller thread",
            0,
            coldDemoSessions.elementReads.get(),
        )
        assertTrue(
            "P1-04(R17): Oversized cold Demo probe must mark key as probing while warming on ioDispatcher",
            "demo-mac:5173" in demoState.value.portPreview.probingKeys,
        )
        ioDispatcher.scheduler.advanceUntilIdle()
        assertFalse("demo-mac:5173" in demoState.value.portPreview.probingKeys)
        assertEquals("Cold Vite", demoState.value.portPreview.probeFeedbackByMachine["demo-mac"]?.title)
        assertTrue(demoState.value.portPreview.probeFeedbackByMachine["demo-mac"]?.listening == true)
        demoScope.cancel()

        // 5. P2-01(R17): Late Reject failure (409 not_pending) after another client confirmed A MUST NOT
        //    recreate inline or detached pending errors!
        val mPendingA = testMachine("r17-conf-a", name = "AlreadyConfirmedBox", online = true, trust = "pending")
        val mConfirmedA = mPendingA.copy(trust = null)
        r17State.value = r17State.value.withMachinesIndexed(listOf(mPendingA))
        synchronized(r17Runtime.hubStorageLock) { r17Pairing.onMachinesUpdatedLocked(listOf(mPendingA), sourceSocketGen = 1L) }
        val rejEntered = CompletableDeferred<Unit>()
        val rejGate = CompletableDeferred<Unit>()
        r17Wire.rejectHandler = {
            rejEntered.complete(Unit)
            rejGate.await()
            throw HubFailure(HubError.Server, status = 409, code = "not_pending")
        }
        r17Pairing.answerInlinePending("r17-conf-a", confirm = false, expectedHubGen = 170L)
        ioDispatcher.scheduler.runCurrent()
        withTimeout(5_000L) { rejEntered.await() }
        // Another client confirms A -> incoming roster contains confirmed A (!pending):
        synchronized(r17Runtime.hubStorageLock) {
            r17State.value = r17State.value.withMachinesIndexed(listOf(mConfirmedA))
            r17Pairing.onMachinesUpdatedLocked(listOf(mConfirmedA), sourceSocketGen = 1L)
        }
        // Now Reject finishes with 409 not_pending -> MUST NOT recreate inline or detached error!
        rejGate.complete(Unit)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertNull(
            "P2-01(R17): Late Reject failure for already-confirmed computer must not recreate inline error",
            r17State.value.computerPairing.inlineCardErrorByMachine["r17-conf-a"],
        )
        assertTrue(
            "P2-01(R17): Late Reject failure for already-confirmed computer must not recreate detached notice",
            r17State.value.computerPairing.blockingRemovalFailures.none { it.machineId == "r17-conf-a" },
        )

        r17Scope.cancel()
    }

    @Test
    fun round18IncompatTerminalUndispatchedPanelDecisionDetachedFailureRefreshNotPendingOrderDemoConcurrencyManagerProjectionBoundedDraftsIpv4PinAndStrictOrigin(): Unit = runBlocking {
        val ioDispatcher = StandardTestDispatcher()
        val r18Runtime = SpatialHubRuntime()
        val r18Scope = CoroutineScope(SupervisorJob() + ioDispatcher)
        synchronized(r18Runtime.hubStorageLock) {
            r18Runtime.lifecycleGen = 180L
            r18Runtime.hubCoroutineScope = r18Scope
            r18Runtime.attachedMachinesWorkbenches.add(1L)
        }
        val r18State = MutableStateFlow(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("https://hub.example.test", "hub-r18", ConnectionState.Online),
                activeWebDestination = HubWebDestination.Machines,
                hubFeatures = setOf(MachinesAddFeature, MachineTrustFeature),
                computerPairing = SpatialComputerPairingState(hubGeneration = 180L),
                portPreview = persona.spacepro.state.SpatialPortPreviewState(hubGeneration = 180L),
            ),
        )
        val liveRefreshes = AtomicInteger(0)
        val r18Wire = FakePairingWire()
        val r18Pairing = SpatialComputerPairingCoordinator(
            runtime = r18Runtime,
            state = r18State,
            ioDispatcher = ioDispatcher,
            onRequestLiveRefresh = { liveRefreshes.incrementAndGet() },
        ).apply {
            wireOverride = r18Wire
            liveSocketGenerationOverrideForTest = { 1L }
            autoLoopEnabled = false
            clock = { 4_000_000L }
        }

        // 1. P1-02(R18): Single-owner incompatibility returns MarkIncompatible(AppTooOld / HubTooOld) (NEVER Reconnect!)
        val routeA = HubRoute(Endpoint("https://hub.example.test"), Health(ok = true, hubId = "hub-r18"))
        assertEquals(
            LiveSpatialComputerPairingWire.MachinesTerminalAction.MarkIncompatible(
                persona.core.contracts.api.HubCompat.HubTooOld,
            ),
            LiveSpatialComputerPairingWire.decideMachinesTerminalAction(
                connectionState = ConnectionState.Online,
                currentRoute = routeA,
                expectedRoute = routeA,
                currentToken = "tok-r18",
                startToken = "tok-r18",
                currentSocketGen = 3L,
                startSocketGen = 3L,
                failure = HubFailure(
                    HubError.Incompatible,
                    status = 409,
                    code = persona.core.contracts.api.HubCompat.CodeHubTooOld,
                    retryable = false,
                ),
            ),
        )

        // 2. P1-03(R18): Queued (UNDISPATCHED) panel Reject & panel Confirm MUST be cancelled when panel closes/replaces
        //    before entering ioDispatcher, while independent inline decisions stay intact!
        val mQueuedA = testMachine("r18-qa", name = "Queued A", online = true, trust = "pending")
        val mQueuedB = testMachine("r18-qb", name = "Queued B", online = true, trust = "pending")
        val mInlineC = testMachine("r18-ic", name = "Inline C", online = true, trust = "pending")
        r18State.value = r18State.value.withMachinesIndexed(listOf(mQueuedA, mQueuedB, mInlineC))
        synchronized(r18Runtime.hubStorageLock) {
            r18Pairing.onMachinesUpdatedLocked(listOf(mQueuedA, mQueuedB, mInlineC), sourceSocketGen = 1L)
        }
        r18Pairing.openConfirmPanel("r18-qa", expectedHubGen = 180L)
        // Queue panel Reject for A (do NOT run ioDispatcher yet -> dispatchedOnWire == false!).
        r18Pairing.answerPanel(
            confirm = false,
            expectedMachineId = "r18-qa",
            expectedSessionToken = r18State.value.computerPairing.sessionToken,
            expectedHubGen = 180L,
        )
        // Queue independent inline Confirm for C too.
        r18Pairing.answerInlinePending("r18-ic", confirm = true, expectedHubGen = 180L)
        // Replace panel with B BEFORE ioDispatcher runs!
        r18Pairing.openConfirmPanel("r18-qb", expectedHubGen = 180L)
        // Queue panel Confirm for B, then close panel BEFORE ioDispatcher runs!
        r18Pairing.answerPanel(
            confirm = true,
            expectedMachineId = "r18-qb",
            expectedSessionToken = r18State.value.computerPairing.sessionToken,
            expectedHubGen = 180L,
        )
        r18Pairing.closePanel(expectedHubGen = 180L)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertTrue("P1-03(R18): Undispatched panel Reject for A must NOT execute after panel replacement", r18Wire.rejectCalls.isEmpty())
        assertEquals(
            "P1-03(R18): Only independent inline Confirm for C may execute (undispatched panel Confirm for B cancelled)",
            listOf("r18-ic"),
            r18Wire.confirmCalls,
        )

        // 3. P1-04(R18): Detached dispatched Add AND Relink that fail with transport error after panel close MUST
        //    request authoritative reconciliation while suppressing stale presentation updates!
        r18Wire.rosterHandler = { throw ManagersUnsupported() }
        val failAddEntered = CompletableDeferred<Unit>()
        val failAddGate = CompletableDeferred<Unit>()
        r18Wire.addHandler = { _, _, _ ->
            failAddEntered.complete(Unit)
            failAddGate.await()
            throw HubFailure(HubError.Transport, retryable = true)
        }
        r18Pairing.openAddPanel(expectedHubGen = 180L)
        ioDispatcher.scheduler.advanceUntilIdle()
        r18Pairing.updateNameDraft("IndeterminateBox", expectedHubGen = 180L)
        r18Pairing.submitAdd(r18State.value.computerPairing.sessionToken, expectedHubGen = 180L)
        ioDispatcher.scheduler.runCurrent()
        withTimeout(5_000L) { failAddEntered.await() }
        val refreshesBeforeDetachedErr = liveRefreshes.get()
        r18Pairing.closePanel(expectedHubGen = 180L)
        failAddGate.complete(Unit)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertTrue(
            "P1-04(R18): Detached Add transport failure must request authoritative refresh",
            liveRefreshes.get() > refreshesBeforeDetachedErr,
        )
        assertNull("Detached failure must not leak stale error into closed panel", r18State.value.computerPairing.errorKind)

        // 4. P1-05(R18): Reject `409 not_pending` arriving BEFORE confirming roster suppresses stale errors AND
        //    triggers immediate authoritative refresh!
        val mNotPending = testMachine("r18-np", name = "RaceConfirmedBox", online = true, trust = "pending")
        r18State.value = r18State.value.withMachinesIndexed(listOf(mNotPending))
        synchronized(r18Runtime.hubStorageLock) {
            r18Pairing.onMachinesUpdatedLocked(listOf(mNotPending), sourceSocketGen = 1L)
        }
        r18Wire.rejectHandler = {
            throw HubFailure(HubError.Server, status = 409, code = "not_pending", retryable = false)
        }
        val refreshesBeforeNotPending = liveRefreshes.get()
        r18Pairing.openConfirmPanel("r18-np", expectedHubGen = 180L)
        r18Pairing.answerPanel(
            confirm = false,
            expectedMachineId = "r18-np",
            expectedSessionToken = r18State.value.computerPairing.sessionToken,
            expectedHubGen = 180L,
        )
        ioDispatcher.scheduler.advanceUntilIdle()
        assertTrue(
            "P1-05(R18): Reject 409 not_pending before confirming roster must request immediate live refresh",
            liveRefreshes.get() > refreshesBeforeNotPending,
        )
        assertNull("P1-05(R18): Reject 409 not_pending must suppress stale panel error", r18State.value.computerPairing.errorKind)
        assertNull("P1-05(R18): Reject 409 not_pending must suppress stale inline error", r18State.value.computerPairing.inlineCardErrorByMachine["r18-np"])
        assertTrue("P1-05(R18): Reject 409 not_pending must not create detached notice", r18State.value.computerPairing.blockingRemovalFailures.isEmpty())
        r18Pairing.closePanel(expectedHubGen = 180L)

        // 5. P1-06(R18): Concurrent Confirm A + Reject B on >64 Demo roster preserve BOTH mutations (no lost updates)!
        val demoRuntime = SpatialHubRuntime()
        val demoScope = CoroutineScope(SupervisorJob() + ioDispatcher)
        synchronized(demoRuntime.hubStorageLock) {
            demoRuntime.lifecycleGen = 181L
            demoRuntime.hubCoroutineScope = demoScope
        }
        val largeDemoMachines = (0 until 78).map { i ->
            testMachine("dm-$i", name = "Demo $i", online = true, trust = null)
        } + listOf(
            testMachine("dm-pend-a", name = "Demo Pend A", online = true, trust = "pending"),
            testMachine("dm-pend-b", name = "Demo Pend B", online = true, trust = "pending"),
        )
        val demoState = MutableStateFlow(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Demo,
                computerPairing = SpatialComputerPairingState(hubGeneration = 181L),
                portPreview = persona.spacepro.state.SpatialPortPreviewState(hubGeneration = 181L),
            ).withMachinesIndexed(largeDemoMachines),
        )
        val demoPairing = SpatialComputerPairingCoordinator(
            runtime = demoRuntime,
            state = demoState,
            ioDispatcher = ioDispatcher,
        ).apply {
            autoLoopEnabled = false
        }
        demoPairing.answerInlinePending("dm-pend-a", confirm = true, expectedHubGen = 181L)
        demoPairing.answerInlinePending("dm-pend-b", confirm = false, expectedHubGen = 181L)
        ioDispatcher.scheduler.advanceUntilIdle()
        val afterA = demoState.value.machineById["dm-pend-a"]
        assertNotNull("P1-06(R18): Confirmed A must remain present", afterA)
        assertFalse("P1-06(R18): Confirmed A must stay confirmed (!pending) even after concurrent Reject B", afterA!!.pending)
        assertNull("P1-06(R18): Rejected B must remain removed even after concurrent Confirm A", demoState.value.machineById["dm-pend-b"])

        // 6. P1-07(R18): Oversized Demo probe recomputes when sessions change mid-worker and NEVER publishes stale title!
        val initialSessionsRaw = (0 until 80).map { i ->
            Session(
                sessionId = "dp-$i",
                machineId = "dm-0",
                title = "Demo Session $i",
                ports = if (i == 79) listOf(ListeningPort(port = 5173, title = "Stale App")) else emptyList(),
            )
        }
        val withoutPortSessions = initialSessionsRaw.dropLast(1)
        val mutatedMidWorker = java.util.concurrent.atomic.AtomicBoolean(false)
        val midMutatingSessions = object : AbstractList<Session>() {
            override val size: Int get() = initialSessionsRaw.size
            override fun get(index: Int): Session {
                if (mutatedMidWorker.compareAndSet(false, true)) {
                    // Mutate state.sessions while ioDispatcher is halfway through building the initial index!
                    demoState.value = demoState.value.copy(sessions = withoutPortSessions)
                }
                return initialSessionsRaw[index]
            }
        }
        demoState.value = demoState.value.copy(sessions = midMutatingSessions)
        val demoPort = SpatialPortPreviewCoordinator(
            runtime = demoRuntime,
            state = demoState,
            ioDispatcher = ioDispatcher,
            demoStringsProvider = ::testDemoStrings,
            demoDefaultAppTitleProvider = { "Demo Local App" },
        )
        demoPort.probePort("dm-0", 5173, force = true, recordMachineFeedback = true, expectedHubGen = 181L)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertTrue("P1-07(R18): Mid-worker session mutation must have triggered conflict retry", mutatedMidWorker.get())
        val fbAfterRemove = demoState.value.portPreview.probeFeedbackByMachine["dm-0"]
        assertNotNull(fbAfterRemove)
        assertFalse("P1-07(R18): Superseded session port 5173 must NOT be published as listening", fbAfterRemove!!.listening)
        assertNull("P1-07(R18): Superseded session title must NOT be published", fbAfterRemove.title)

        // 7. P1-08(R18): Precomputed SpatialManagerRosterHolder preserves projection identity across keystrokes!
        val manyManagers = (0 until 50).map { i ->
            HubManager(id = "mgr-$i", name = "Assistant $i", online = i != 0, isDefault = i == 0)
        }
        val bigRoster = ManagerRoster(managers = manyManagers, defaultId = "mgr-0")
        val holder = persona.spacepro.state.SpatialManagerRosterHolder.of(bigRoster)
        val cp0 = SpatialComputerPairingState(
            managerRoster = bigRoster,
            managerRosterHolder = holder,
            selectedManagerId = "mgr-0",
        )
        val cp1 = cp0.copy(nameDraft = "M")
        val cp2 = cp1.copy(nameDraft = "Ma")
        assertSame("P1-08(R18): Manager projection must be reused across keystroke copies", cp0.managerRosterProjection, cp1.managerRosterProjection)
        assertSame(cp0.managerRosterProjection, cp2.managerRosterProjection)
        assertEquals("mgr-0", SpatialComputerPairingModel.offlineAssistantForAddingIndexed(cp2.managerRosterProjection, "mgr-0", null)?.id)

        // 8. P1-09(R18): Custom port/path/secure draft maps stay strictly bounded <= CUSTOM_DRAFT_MAX_ENTRIES (16)!
        for (i in 0 until 40) {
            demoPort.updateCustomPortDraft("dm-$i", "${3000 + i}", expectedHubGen = 181L)
            demoPort.updateCustomPathDraft("dm-$i", "/app-$i", expectedHubGen = 181L)
            demoPort.setCustomSecure("dm-$i", true, expectedHubGen = 181L)
        }
        val ppBounded = demoState.value.portPreview
        assertTrue(
            "P1-09(R18): customPortDraftByMachine must stay bounded <= ${SpatialPortPreviewModel.CUSTOM_DRAFT_MAX_ENTRIES}",
            ppBounded.customPortDraftByMachine.size <= SpatialPortPreviewModel.CUSTOM_DRAFT_MAX_ENTRIES,
        )
        assertTrue(
            "P1-09(R18): customPathDraftByMachine must stay bounded <= ${SpatialPortPreviewModel.CUSTOM_DRAFT_MAX_ENTRIES}",
            ppBounded.customPathDraftByMachine.size <= SpatialPortPreviewModel.CUSTOM_DRAFT_MAX_ENTRIES,
        )
        assertTrue(
            "P1-09(R18): customSecureByMachine must stay bounded <= ${SpatialPortPreviewModel.CUSTOM_DRAFT_MAX_ENTRIES}",
            ppBounded.customSecureByMachine.size <= SpatialPortPreviewModel.CUSTOM_DRAFT_MAX_ENTRIES,
        )
        assertEquals("3039", ppBounded.customPortDraftByMachine["dm-39"])
        assertNull("Oldest LRU machine draft dm-0 must be evicted", ppBounded.customPortDraftByMachine["dm-0"])

        // 9. P1-10(R18): Interleaved A/B session-only mutations WITHOUT explicit holders NEVER evict each other!
        class CountingSessionList(private val delegate: List<Session>) : AbstractList<Session>() {
            val reads = AtomicInteger(0)
            override val size: Int get() = delegate.size
            override fun get(index: Int): Session {
                reads.incrementAndGet()
                return delegate[index]
            }
        }
        val sessA = CountingSessionList((0 until 100).map { i -> Session(sessionId = "sa-$i", machineId = "dm-0", title = "A$i", ports = if (i == 99) listOf(ListeningPort(port = 4001, title = "A")) else emptyList()) })
        val sessB = CountingSessionList((0 until 100).map { i -> Session(sessionId = "sb-$i", machineId = "dm-0", title = "B$i", ports = if (i == 99) listOf(ListeningPort(port = 4002, title = "B")) else emptyList()) })
        val baseDemo = SpatialUiState(workspaceMode = WorkspaceMode.Demo)
        val snapA = baseDemo.copy(sessions = sessA)
        val snapB = snapA.copy(sessions = sessB)
        snapA.warmDiscoveredPortsIndex()
        val readsAAfterWarm = sessA.reads.get()
        snapB.warmDiscoveredPortsIndex()
        val readsBAfterWarm = sessB.reads.get()
        repeat(5) {
            assertEquals(listOf(4001), snapA.peekDiscoveredPortsIndex()?.byMachine?.get("dm-0")?.map { it.port })
            assertEquals(listOf(4002), snapB.peekDiscoveredPortsIndex()?.byMachine?.get("dm-0")?.map { it.port })
            assertEquals(listOf(4001), snapA.discoveredPortsByMachine["dm-0"]?.map { it.port })
            assertEquals(listOf(4002), snapB.discoveredPortsByMachine["dm-0"]?.map { it.port })
        }
        assertEquals("P1-10(R18): Interleaved reads of snapA must perform 0 re-enumerations", readsAAfterWarm, sessA.reads.get())
        assertEquals("P1-10(R18): Interleaved reads of snapB must perform 0 re-enumerations", readsBAfterWarm, sessB.reads.get())

        // 10. P1-11(R18): Forwarded loopback URLs are pinned strictly to 127.0.0.1:<localPort>, rejecting localhost and [::1]!
        assertEquals(
            "http://127.0.0.1:45173/app?a=1" to 45173,
            SpatialPortPreviewModel.pinForwardedLoopbackToIpv4("http://localhost:45173/app?a=1"),
        )
        assertTrue(SpatialPortPreviewModel.isAllowedForwardedLoopbackUrl("http://127.0.0.1:45173/app", 45173))
        assertFalse(SpatialPortPreviewModel.isAllowedForwardedLoopbackUrl("http://localhost:45173/app", 45173))
        assertFalse(SpatialPortPreviewModel.isAllowedForwardedLoopbackUrl("http://[::1]:45173/app", 45173))
        val pinWire = FakePortWire().apply {
            openHandler = { "http://localhost:45173/pin-test" }
        }
        val livePortCoord = SpatialPortPreviewCoordinator(
            runtime = r18Runtime,
            state = r18State,
            ioDispatcher = ioDispatcher,
            demoStringsProvider = ::testDemoStrings,
            demoDefaultAppTitleProvider = { "Demo Local App" },
        ).apply { wireOverride = pinWire }
        val mPin = testMachine("r18-pin", name = "PinBox", online = true, trust = null)
        r18State.value = r18State.value.withMachinesIndexed(listOf(mPin))
        livePortCoord.openPortPreview("r18-pin", 5173, "/pin-test", expectedHubGen = 180L)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertEquals(
            "P1-11(R18): Active preview localUrl must be pinned to bound IPv4 127.0.0.1",
            "http://127.0.0.1:45173/pin-test",
            r18State.value.portPreview.activePreview?.localUrl,
        )

        // 12. P2-02(R18): Never-connected pending predicate recognizes BOTH `errorCode == "never_connected"` AND null `lastSeen`!
        assertTrue(
            SpatialComputerPairingModel.isPendingNeverConnected(
                Machine(id = "nc-1", name = "Fresh", kind = "link", online = false, trust = "pending", errorCode = "never_connected", lastSeen = "2026-12-24T00:00:00Z"),
            ),
        )
        assertTrue(
            "P2-02(R18): Offline pending computer without lastSeen must be classified as never connected",
            SpatialComputerPairingModel.isPendingNeverConnected(
                Machine(id = "nc-2", name = "FreshNoLastSeen", kind = "link", online = false, trust = "pending", errorCode = null, lastSeen = null),
            ),
        )
        assertFalse(
            "Offline pending computer WITH lastSeen and no never_connected error is genuinely offline",
            SpatialComputerPairingModel.isPendingNeverConnected(
                Machine(id = "nc-3", name = "WasSeenBefore", kind = "link", online = false, trust = "pending", errorCode = null, lastSeen = "2026-12-24T00:00:00Z"),
            ),
        )
        assertFalse(
            "Online pending computer is waiting confirmation, not never connected",
            SpatialComputerPairingModel.isPendingNeverConnected(
                Machine(id = "nc-4", name = "OnlineNow", kind = "link", online = true, trust = "pending", errorCode = null, lastSeen = null),
            ),
        )

        demoScope.cancel()
        r18Scope.cancel()
    }

    @Test
    fun round19IncompatReconnectIncarnationContinuitySubresourceLoopbackRelinkNotPendingDemoReserveLinearRosterRedactionProvenanceAndPortZero(): Unit = runBlocking {
        val ioDispatcher = StandardTestDispatcher()

        // 1. P1-01(R19): Terminal HTTP incompatibility publishes `HubTooOld`, retires active preview, closes
        //    the old connection, AND user-initiated `reconnectHub()` recreates a fresh live connection +
        //    collectors preserving saved credentials (never deadlocked on closed connection)!
        val ctrlScope = CoroutineScope(SupervisorJob() + Dispatchers.Unconfined)
        val controller = SpatialAppController(ctrlScope)
        val ctrlRuntime = controller.runtimeForTest()
        val connCoord = controller.connectionCoordinatorForTest()
        val routeR19 = HubRoute(Endpoint("https://hub-r19.example.test"), Health(ok = true, hubId = "hub-r19"))
        val initialConn = OkHttpHubConnection(
            config = HubConnectionConfig(
                hubId = "hub-r19",
                fingerprint = null,
                token = "tok-r19",
                endpoints = listOf(Endpoint("https://hub-r19.example.test")),
                version = "test",
                deviceId = "dev-r19",
            ),
            initialNetwork = HubNetwork(id = "test"),
            connectOnCreation = false,
        )
        try {
            val genBefore = synchronized(ctrlRuntime.hubStorageLock) {
                ctrlRuntime.lifecycleGen = 190L
                ctrlRuntime.activeLiveConnection = initialConn
                ctrlRuntime.verifiedSingleOwnerConnection = initialConn
                ctrlRuntime.activeHubId = "hub-r19"
                ctrlRuntime.activeHubUrl = "https://hub-r19.example.test"
                ctrlRuntime.activeToken = "tok-r19"
                ctrlRuntime.activeFingerprint = null
                ctrlRuntime.activeDeviceId = "dev-r19"
                ctrlRuntime.activeCandidates = listOf("https://alt-r19.example.test")
                ctrlRuntime.lifecycleGen
            }
            controller.setLiveStateForTest(genBefore) { st ->
                st.copy(
                    workspaceMode = WorkspaceMode.Live("https://hub-r19.example.test", "hub-r19", ConnectionState.Online),
                    portPreview = persona.spacepro.state.SpatialPortPreviewState(
                        hubGeneration = genBefore,
                        activePreview = persona.spacepro.state.SpatialActivePortPreview(
                            previewToken = 1L,
                            machineId = "m-1",
                            machineName = "Box",
                            remotePort = 5173,
                            localUrl = "http://127.0.0.1:45173/",
                            localPort = 45173,
                        ),
                    ),
                )
            }
            connCoord.liveRouteOverrideForTest = { routeR19 }
            connCoord.liveSocketGenerationOverrideForTest = { 7L }
            connCoord.recordTerminalIncompatibleFromHttp(
                hubGen = genBefore,
                connection = initialConn,
                expectedRoute = routeR19,
                startSocketGen = 7L,
                compat = persona.core.contracts.api.HubCompat.HubTooOld,
            )
            val afterIncompatMode = controller.state.value.workspaceMode as? WorkspaceMode.Live
            assertEquals(
                "P1-01(R19): Terminal HTTP incompatibility must publish HubTooOld immediately",
                ConnectionState.HubTooOld,
                afterIncompatMode?.connectionState,
            )
            assertNull("Active preview must be retired on terminal incompatibility", controller.state.value.portPreview.activePreview)
            assertTrue("terminalHttpIncompatible flag must be armed", synchronized(ctrlRuntime.hubStorageLock) { ctrlRuntime.terminalHttpIncompatible })

            // Now user taps Reconnect after hub upgrade!
            connCoord.liveRouteOverrideForTest = null
            connCoord.liveSocketGenerationOverrideForTest = null
            controller.reconnectHub()
            var recreatedConn: OkHttpHubConnection? = null
            var verifiedConn: OkHttpHubConnection? = null
            var flagAfter = true
            var preservedHubId: String? = null
            var preservedToken: String? = null
            var preservedCandidates: List<String> = emptyList()
            synchronized(ctrlRuntime.hubStorageLock) {
                recreatedConn = ctrlRuntime.activeLiveConnection
                verifiedConn = ctrlRuntime.verifiedSingleOwnerConnection
                flagAfter = ctrlRuntime.terminalHttpIncompatible
                preservedHubId = ctrlRuntime.activeHubId
                preservedToken = ctrlRuntime.activeToken
                preservedCandidates = ctrlRuntime.activeCandidates
            }
            assertNotNull("P1-01(R19): reconnectHub() after terminal incompatibility must create a new live connection", recreatedConn)
            assertTrue("P1-01(R19): Recreated connection must be a brand-new instance, not the closed one", recreatedConn !== initialConn)
            assertSame("P2-07(R19): Recreated single-owner connection must carry explicit provenance", recreatedConn, verifiedConn)
            assertEquals(false, flagAfter)
            assertEquals("hub-r19", preservedHubId)
            assertEquals("tok-r19", preservedToken)
            assertEquals(listOf("https://alt-r19.example.test"), preservedCandidates)
            assertEquals(
                "P1-01(R19): Recreated workspace must transition back to Connecting",
                ConnectionState.Connecting,
                (controller.state.value.workspaceMode as? WorkspaceMode.Live)?.connectionState,
            )
        } finally {
            synchronized(ctrlRuntime.hubStorageLock) {
                ctrlRuntime.activeLiveConnection?.close()
            }
            initialConn.close()
            ctrlScope.cancel()
        }

        // 2. P1-03(R19): Delayed Reject AND Confirm acknowledgements MUST NOT overwrite a replacement pending
        //    incarnation sharing the same derived machine ID after disappearance on the same socket!
        val r19Runtime = SpatialHubRuntime()
        val r19Scope = CoroutineScope(SupervisorJob() + ioDispatcher)
        synchronized(r19Runtime.hubStorageLock) {
            r19Runtime.lifecycleGen = 191L
            r19Runtime.hubCoroutineScope = r19Scope
            r19Runtime.attachedMachinesWorkbenches.add(1L)
        }
        val r19State = MutableStateFlow(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("https://hub.example.test", "hub-r19-b", ConnectionState.Online),
                activeWebDestination = HubWebDestination.Machines,
                hubFeatures = setOf(MachinesAddFeature, MachineTrustFeature),
                computerPairing = SpatialComputerPairingState(hubGeneration = 191L),
            ),
        )
        val r19Refreshes = AtomicInteger(0)
        val r19Wire = FakePairingWire()
        val r19Pairing = SpatialComputerPairingCoordinator(
            runtime = r19Runtime,
            state = r19State,
            ioDispatcher = ioDispatcher,
            onRequestLiveRefresh = { r19Refreshes.incrementAndGet() },
        ).apply {
            wireOverride = r19Wire
            liveSocketGenerationOverrideForTest = { 1L }
            autoLoopEnabled = false
            clock = { 5_000_000L }
        }
        // 2a. Delayed Reject ack after A disappears and replacement A' (same ID!) appears:
        val origA = Machine(id = "macbook", name = "MacBook", kind = "link", online = true, hostname = "old.local", os = "darwin", trust = "pending", lastSeen = "2026-12-24T00:00:00Z")
        val replacementA = Machine(id = "macbook", name = "MacBook", kind = "link", online = false, hostname = "new.local", os = "darwin", trust = "pending", errorCode = "never_connected", lastSeen = null)
        r19State.value = r19State.value.withMachinesIndexed(listOf(origA))
        synchronized(r19Runtime.hubStorageLock) { r19Pairing.onMachinesUpdatedLocked(listOf(origA), sourceSocketGen = 1L) }
        val rej19Entered = CompletableDeferred<Unit>()
        val rej19Gate = CompletableDeferred<Unit>()
        r19Wire.rejectHandler = {
            rej19Entered.complete(Unit)
            rej19Gate.await()
        }
        r19Pairing.answerInlinePending("macbook", confirm = false, expectedHubGen = 191L)
        ioDispatcher.scheduler.runCurrent()
        withTimeout(5_000L) { rej19Entered.await() }
        // Hub removes origA, broadcasts disappearance, then another client adds replacementA with same ID:
        synchronized(r19Runtime.hubStorageLock) {
            r19Pairing.onMachinesUpdatedLocked(emptyList(), sourceSocketGen = 1L)
            r19State.value = r19State.value.withMachinesIndexed(listOf(replacementA))
            r19Pairing.onMachinesUpdatedLocked(listOf(replacementA), sourceSocketGen = 1L)
        }
        val refreshesBeforeRejAck = r19Refreshes.get()
        rej19Gate.complete(Unit)
        ioDispatcher.scheduler.advanceUntilIdle()
        val afterDelayedRej = r19State.value.machineById["macbook"]
        assertNotNull("P1-03(R19): Delayed Reject ack must NOT delete replacement machine incarnation!", afterDelayedRej)
        assertTrue("P1-03(R19): Replacement machine must remain pending", afterDelayedRej!!.pending)
        assertEquals("new.local", afterDelayedRej.hostname)
        assertTrue("P1-03(R19): Ambiguous continuity must request authoritative refresh", r19Refreshes.get() > refreshesBeforeRejAck)

        // 2b. Delayed Confirm ack after B disappears and replacement pending B' (same ID!) appears:
        val origB = Machine(id = "studio-box", name = "Studio", kind = "link", online = true, hostname = "studio-old.local", os = "darwin", trust = "pending", lastSeen = "2026-12-24T00:00:00Z")
        val replacementB = Machine(id = "studio-box", name = "Studio", kind = "link", online = true, hostname = "studio-new.local", os = "darwin", trust = "pending", lastSeen = "2026-12-24T01:00:00Z")
        r19State.value = r19State.value.withMachinesIndexed(listOf(origB))
        synchronized(r19Runtime.hubStorageLock) { r19Pairing.onMachinesUpdatedLocked(listOf(origB), sourceSocketGen = 1L) }
        val conf19Entered = CompletableDeferred<Unit>()
        val conf19Gate = CompletableDeferred<Unit>()
        r19Wire.confirmHandler = {
            conf19Entered.complete(Unit)
            conf19Gate.await()
        }
        r19Pairing.answerInlinePending("studio-box", confirm = true, expectedHubGen = 191L)
        ioDispatcher.scheduler.runCurrent()
        withTimeout(5_000L) { conf19Entered.await() }
        synchronized(r19Runtime.hubStorageLock) {
            r19Pairing.onMachinesUpdatedLocked(emptyList(), sourceSocketGen = 1L)
            r19State.value = r19State.value.withMachinesIndexed(listOf(replacementB))
            r19Pairing.onMachinesUpdatedLocked(listOf(replacementB), sourceSocketGen = 1L)
        }
        val refreshesBeforeConfAck = r19Refreshes.get()
        conf19Gate.complete(Unit)
        ioDispatcher.scheduler.advanceUntilIdle()
        val afterDelayedConf = r19State.value.machineById["studio-box"]
        assertNotNull(afterDelayedConf)
        assertTrue("P1-03(R19): Delayed Confirm ack must NOT clear trust on replacement pending machine!", afterDelayedConf!!.pending)
        assertTrue("P1-03(R19): Ambiguous Confirm continuity must request authoritative refresh", r19Refreshes.get() > refreshesBeforeConfAck)

        // 3. P2-01(R19): Unrelated online replacement panel B MUST NOT cancel a dispatched Relink for A when A is omitted!
        val relinkA = Machine(id = "relink-a", name = "RelinkA", kind = "link", online = false, trust = "pending", errorCode = "never_connected", lastSeen = null)
        val onlineB = Machine(id = "online-b", name = "OnlineB", kind = "link", online = true, trust = "pending", lastSeen = "2026-12-24T00:00:00Z")
        r19State.value = r19State.value.withMachinesIndexed(listOf(relinkA, onlineB))
        synchronized(r19Runtime.hubStorageLock) { r19Pairing.onMachinesUpdatedLocked(listOf(relinkA, onlineB), sourceSocketGen = 1L) }
        val relinkEntered = CompletableDeferred<Unit>()
        val relinkGate = CompletableDeferred<Unit>()
        val relinkCancelled = java.util.concurrent.atomic.AtomicBoolean(false)
        r19Wire.againHandler = { id ->
            relinkEntered.complete(Unit)
            try {
                relinkGate.await()
            } catch (c: kotlinx.coroutines.CancellationException) {
                relinkCancelled.set(true)
                throw c
            }
            ComputerCode(machine = id, name = "RelinkA", pairUrl = "https://hub/pair/new-a", expiresAt = 6_000_000L, trust = "pending", added = false)
        }
        r19Pairing.openConfirmPanel("relink-a", expectedHubGen = 191L)
        r19Pairing.requestNewLink("relink-a", r19State.value.computerPairing.sessionToken, expectedHubGen = 191L)
        ioDispatcher.scheduler.runCurrent()
        withTimeout(5_000L) { relinkEntered.await() }
        // Close panel A and open Confirm panel for onlineB (which sets current.joinedOnline = true for B!):
        r19Pairing.openConfirmPanel("online-b", expectedHubGen = 191L)
        assertTrue(r19State.value.computerPairing.joinedOnline)
        // Now a roster arrives omitting relink-a:
        synchronized(r19Runtime.hubStorageLock) {
            r19State.value = r19State.value.withMachinesIndexed(listOf(onlineB))
            r19Pairing.onMachinesUpdatedLocked(listOf(onlineB), sourceSocketGen = 1L)
        }
        ioDispatcher.scheduler.runCurrent()
        assertFalse("P2-01(R19): Unrelated online panel B must NOT cancel dispatched Relink A on omission", relinkCancelled.get())
        relinkGate.complete(Unit)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertFalse(relinkCancelled.get())

        // 4. P2-02(R19): Relink returning 409 `not_pending` suppresses stale error, retires relink eligibility,
        //    and triggers immediate authoritative reconciliation!
        val relinkConfirmed = Machine(id = "relink-np", name = "AlreadyConfirmed", kind = "link", online = false, trust = "pending", errorCode = "never_connected", lastSeen = null)
        r19State.value = r19State.value.withMachinesIndexed(listOf(relinkConfirmed))
        synchronized(r19Runtime.hubStorageLock) { r19Pairing.onMachinesUpdatedLocked(listOf(relinkConfirmed), sourceSocketGen = 1L) }
        r19Wire.againHandler = {
            throw HubFailure(HubError.Server, status = 409, code = "not_pending")
        }
        val refreshesBeforeNotPending = r19Refreshes.get()
        r19Pairing.openConfirmPanel("relink-np", expectedHubGen = 191L)
        r19Pairing.requestNewLink("relink-np", r19State.value.computerPairing.sessionToken, expectedHubGen = 191L)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertNull("P2-02(R19): Relink 409 not_pending must suppress stale errorKind", r19State.value.computerPairing.errorKind)
        assertEquals(
            "P2-02(R19): Relink 409 not_pending must retire stale relink eligibility immediately",
            SpatialComputerPairOutcome.Confirmed,
            r19State.value.computerPairing.outcome,
        )
        assertTrue("P2-02(R19): Relink 409 not_pending must trigger authoritative refresh", r19Refreshes.get() > refreshesBeforeNotPending)

        // 5. P2-03(R19): Demo Add immediately inserts offline `pending`/`never_connected` computer, enforces
        //    3-pending cap across closed panels, applies same-name reuse BEFORE the 3-pending cap, and
        //    supports Relink + simulated join updating the existing row!
        val demoRuntime = SpatialHubRuntime()
        val demoScope = CoroutineScope(SupervisorJob() + ioDispatcher)
        synchronized(demoRuntime.hubStorageLock) {
            demoRuntime.lifecycleGen = 192L
            demoRuntime.hubCoroutineScope = demoScope
            demoRuntime.attachedMachinesWorkbenches.add(1L)
        }
        val demoState = MutableStateFlow(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Demo,
                activeWebDestination = HubWebDestination.Machines,
                computerPairing = SpatialComputerPairingState(hubGeneration = 192L),
            ).withMachinesIndexed(listOf(testMachine("demo-confirmed", name = "Demo Main", online = true))),
        )
        val demoNow = java.util.concurrent.atomic.AtomicLong(10_000_000L)
        val demoPairing = SpatialComputerPairingCoordinator(
            runtime = demoRuntime,
            state = demoState,
            ioDispatcher = ioDispatcher,
        ).apply {
            autoLoopEnabled = false
            clock = { demoNow.get() }
        }
        for (idx in 1..3) {
            demoPairing.openAddPanel(expectedHubGen = 192L)
            demoPairing.updateNameDraft("Demo Box $idx", expectedHubGen = 192L)
            demoPairing.submitAdd(demoState.value.computerPairing.sessionToken, expectedHubGen = 192L)
            val issuedId = demoState.value.computerPairing.code?.machine
            assertNotNull(issuedId)
            val inserted = demoState.value.machineById[issuedId!!]
            assertNotNull("P2-03(R19): Demo Add must insert offline pending never_connected machine immediately", inserted)
            assertTrue(inserted!!.pending)
            assertFalse(inserted.online)
            assertEquals("never_connected", inserted.errorCode)
            assertTrue(SpatialComputerPairingModel.isPendingNeverConnected(inserted))
            demoPairing.closePanel(expectedHubGen = 192L)
        }
        assertEquals(3, demoState.value.pendingMachineIds.size)
        // Adding a 4th distinct name while 3 unjoined Demo links exist MUST hit TooManyPending!
        demoPairing.openAddPanel(expectedHubGen = 192L)
        demoPairing.updateNameDraft("Demo Box 4", expectedHubGen = 192L)
        demoPairing.submitAdd(demoState.value.computerPairing.sessionToken, expectedHubGen = 192L)
        assertTrue("P2-03(R19): 4th distinct Demo Add must enforce 3-pending cap", demoState.value.computerPairing.tooManyPending)
        assertEquals(SpatialComputerPairingErrorKind.TooManyPending, demoState.value.computerPairing.errorKind)
        assertEquals(3, demoState.value.pendingMachineIds.size)
        // Re-adding same name ("Demo Box 1") reuses the unjoined pending computer BEFORE the 3-pending limit!
        demoPairing.updateNameDraft("Demo Box 1", expectedHubGen = 192L)
        demoPairing.submitAdd(demoState.value.computerPairing.sessionToken, expectedHubGen = 192L)
        assertFalse("P2-03(R19): Same-name reuse must succeed even at 3-pending cap", demoState.value.computerPairing.tooManyPending)
        val reusedCode = demoState.value.computerPairing.code
        assertNotNull(reusedCode)
        assertFalse("Same-name reuse must report added=false", reusedCode!!.added)
        assertEquals(3, demoState.value.pendingMachineIds.size)
        // Simulated join updates that existing pending row to online without duplicating it!
        demoPairing.simulateDemoComputerJoined(expectedHubGen = 192L)
        val joinedDemo = demoState.value.machineById[reusedCode.machine]
        assertNotNull(joinedDemo)
        assertTrue(joinedDemo!!.online)
        assertNull(joinedDemo.errorCode)
        assertFalse(SpatialComputerPairingModel.isPendingNeverConnected(joinedDemo))
        assertEquals(3, demoState.value.pendingMachineIds.size)

        // 6. P2-04(R19): Manager roster projection with blank `defaultId` is strictly O(N) linear
        //    (NEVER quadratic via Core `roster.installed`) AND `selectManager` performs O(1) validation!
        class CountingManagerList(private val items: List<HubManager>) : AbstractList<HubManager>() {
            val reads = AtomicInteger(0)
            override val size: Int get() = items.size
            override fun get(index: Int): HubManager {
                reads.incrementAndGet()
                return items[index]
            }
        }
        val rawManagers = (0 until 1_000).map { i ->
            HubManager(id = "m-$i", name = "Mgr $i", online = true, isDefault = i == 999)
        }
        val countingManagers = CountingManagerList(rawManagers)
        val blankDefaultRoster = ManagerRoster(managers = countingManagers, defaultId = "")
        val linearProj = persona.spacepro.state.SpatialManagerRosterProjection.of(blankDefaultRoster)
        assertEquals("Default manager m-999 must be partitioned first", "m-999", linearProj.selectableInstalled.first().id)
        assertEquals(1_000, linearProj.selectableInstalled.size)
        assertTrue(
            "P2-04(R19): Blank-defaultId projection must stay strictly linear (<= 2500 reads for 1000 items, got ${countingManagers.reads.get()})",
            countingManagers.reads.get() <= 2_500,
        )
        // selectManager validates against precomputed projection in O(1) without touching countingManagers again!
        val readsBeforeSelect = countingManagers.reads.get()
        demoState.value = demoState.value.copy(
            computerPairing = demoState.value.computerPairing.copy(
                managerRoster = blankDefaultRoster,
                managerRosterHolder = persona.spacepro.state.SpatialManagerRosterHolder(linearProj),
            ),
        )
        demoPairing.selectManager("m-42", expectedHubGen = 192L)
        assertEquals("m-42", demoState.value.computerPairing.selectedManagerId)
        assertEquals(
            "P2-04(R19): selectManager must perform 0 roster enumerations when projection is populated",
            readsBeforeSelect,
            countingManagers.reads.get(),
        )

        // 7. P2-06(R19): Active preview, preview state, probe feedback, and nested SpatialUiState toString()
        //    redact URLs, paths, drafts, HTML, and credentials; WebView error detail is redacted too!
        val secretPreview = persona.spacepro.state.SpatialActivePortPreview(
            previewToken = 99L,
            machineId = "m-sec",
            machineName = "SecretMac",
            remotePort = 5173,
            path = "/callback?api_key=sk_live_secret_999",
            localUrl = "http://127.0.0.1:45173/callback?api_key=sk_live_secret_999",
            localPort = 45173,
            title = "Private App Title",
            demoHtml = "<html><body>secret-demo-body-token</body></html>",
            errorKind = SpatialPortPreviewErrorKind.Failed,
            errorDetail = "raw-err-secret-token",
        )
        val secretPreviewState = persona.spacepro.state.SpatialPortPreviewState(
            hubGeneration = 192L,
            activePreview = secretPreview,
            customPathDraftByMachine = mapOf("m-sec" to "/draft?token=draft_secret_xyz"),
            probeFeedbackByMachine = mapOf(
                "m-sec" to persona.spacepro.state.SpatialPortProbeFeedback(
                    port = 5173,
                    listening = false,
                    title = "SecretProbeTitle",
                    errorKind = SpatialPortPreviewErrorKind.Failed,
                    errorDetail = "probe-secret-detail",
                ),
            ),
        )
        val nestedDump = SpatialUiState(portPreview = secretPreviewState).toString()
        for (secret in listOf(
            "sk_live_secret_999",
            "127.0.0.1:45173",
            "secret-demo-body-token",
            "draft_secret_xyz",
            "SecretProbeTitle",
            "probe-secret-detail",
            "raw-err-secret-token",
        )) {
            assertFalse("P2-06(R19): Nested SpatialUiState.toString() must redact `$secret`", nestedDump.contains(secret))
        }
        val redactedWebErr = SpatialPortPreviewModel.sanitizeWebErrorDetail(
            "net::ERR_FAILED at https://127.0.0.1:45173/login?token=super_secret_abc",
        ).orEmpty()
        assertFalse("P2-06(R19): WebView error sanitizer must strip query credentials", redactedWebErr.contains("super_secret_abc"))
        assertFalse("P2-06(R19): WebView error sanitizer must strip raw URL", redactedWebErr.contains("127.0.0.1:45173"))

        // 8. P2-08(R19): strictAuthorityPort rejects explicit port 0 and malformed authorities while supplying defaults only when absent!
        assertNull("Explicit :0 must be rejected", SpatialPortPreviewModel.strictAuthorityPort(java.net.URI("https://hub.example.test:0/settings")))
        assertNull("Explicit :0 on IPv4 must be rejected", SpatialPortPreviewModel.strictAuthorityPort(java.net.URI("http://127.0.0.1:0/app")))
        assertNull("Explicit :70000 must be rejected", SpatialPortPreviewModel.strictAuthorityPort(java.net.URI("http://127.0.0.1:70000/app")))
        assertEquals(443, SpatialPortPreviewModel.strictAuthorityPort(java.net.URI("https://hub.example.test/settings")))
        assertEquals(80, SpatialPortPreviewModel.strictAuthorityPort(java.net.URI("http://hub.example.test/settings")))
        assertEquals(45173, SpatialPortPreviewModel.strictAuthorityPort(java.net.URI("http://127.0.0.1:45173/app")))
        assertNull("pinForwardedLoopbackToIpv4 must reject explicit port 0", SpatialPortPreviewModel.pinForwardedLoopbackToIpv4("http://127.0.0.1:0/app"))
        assertNull("pinForwardedLoopbackToIpv4 must reject userinfo", SpatialPortPreviewModel.pinForwardedLoopbackToIpv4("http://user:pass@127.0.0.1:45173/app"))

        demoScope.cancel()
        r19Scope.cancel()
    }

    @Test
    fun round20QueuedContinuityDraftRecoveryUnifiedIncompatOversizedDemoCapRelinkContinuityBoundedFeedbackSeqAndCompleteRedaction(): Unit = runBlocking {
        val ioDispatcher = StandardTestDispatcher()

        // 1. P1-01(R20): Queued Confirm decision captures TargetContinuitySnapshot at enqueue time;
        //    if an authoritative roster replaces pending A with pending B (same ID, different hostname)
        //    BEFORE the IO worker dispatches, the queued Confirm is invalidated and NEVER dispatched against B!
        val r20Runtime = SpatialHubRuntime()
        val r20Scope = CoroutineScope(SupervisorJob() + ioDispatcher)
        synchronized(r20Runtime.hubStorageLock) {
            r20Runtime.lifecycleGen = 200L
            r20Runtime.hubCoroutineScope = r20Scope
            r20Runtime.attachedMachinesWorkbenches.add(1L)
        }
        val r20State = MutableStateFlow(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("https://hub-r20.example.test", "hub-r20", ConnectionState.Online),
                activeWebDestination = HubWebDestination.Machines,
                hubFeatures = setOf(MachinesAddFeature, MachineTrustFeature),
                computerPairing = SpatialComputerPairingState(hubGeneration = 200L),
                portPreview = persona.spacepro.state.SpatialPortPreviewState(hubGeneration = 200L),
            ),
        )
        val r20Refreshes = AtomicInteger(0)
        val r20Wire = FakePairingWire()
        val r20Pairing = SpatialComputerPairingCoordinator(
            runtime = r20Runtime,
            state = r20State,
            ioDispatcher = ioDispatcher,
            onRequestLiveRefresh = { r20Refreshes.incrementAndGet() },
        ).apply {
            wireOverride = r20Wire
            liveSocketGenerationOverrideForTest = { 1L }
            autoLoopEnabled = false
            clock = { 6_000_000L }
        }
        val pendA = Machine(id = "mac-q", name = "Mac", kind = "link", online = true, hostname = "old-host.local", os = "darwin", trust = "pending", lastSeen = "2026-12-24T00:00:00Z")
        val pendB = Machine(id = "mac-q", name = "Mac", kind = "link", online = true, hostname = "replacement-host.local", os = "darwin", trust = "pending", lastSeen = "2026-12-24T01:00:00Z")
        r20State.value = r20State.value.withMachinesIndexed(listOf(pendA))
        synchronized(r20Runtime.hubStorageLock) { r20Pairing.onMachinesUpdatedLocked(listOf(pendA), sourceSocketGen = 1L) }
        // Enqueue Confirm for A (do NOT run ioDispatcher yet -> still queued!).
        r20Pairing.answerInlinePending("mac-q", confirm = true, expectedHubGen = 200L)
        // Before IO worker runs, authoritative roster replaces A with B (same ID, different hostname)!
        synchronized(r20Runtime.hubStorageLock) {
            r20State.value = r20State.value.withMachinesIndexed(listOf(pendB))
            r20Pairing.onMachinesUpdatedLocked(listOf(pendB), sourceSocketGen = 1L)
        }
        ioDispatcher.scheduler.advanceUntilIdle()
        assertTrue(
            "P1-01(R20): Queued Confirm for A must NEVER dispatch against replacement pending computer B",
            r20Wire.confirmCalls.isEmpty(),
        )
        assertTrue("Replacement computer B must remain pending", r20State.value.machineById["mac-q"]?.pending == true)

        // 2. P1-02(R20) & P2-01(R20): Same-hub incompatibility recovery preserves unsent composer drafts
        //    (while unpair/hub switch still clears drafts), AND Core connection-state transitions to
        //    `AppTooOld`/`HubTooOld` centralize Wave 46 cleanup identically to `Revoked`/HTTP incompatibility!
        val ctrlScope = CoroutineScope(SupervisorJob() + Dispatchers.Unconfined)
        val controller = SpatialAppController(ctrlScope)
        val ctrlRuntime = controller.runtimeForTest()
        val connCoord = controller.connectionCoordinatorForTest()
        val routeR20 = HubRoute(Endpoint("https://hub-r20.example.test"), Health(ok = true, hubId = "hub-r20"))
        val initialConn = OkHttpHubConnection(
            config = HubConnectionConfig(
                hubId = "hub-r20",
                fingerprint = null,
                token = "tok-r20",
                endpoints = listOf(Endpoint("https://hub-r20.example.test")),
                version = "test",
                deviceId = "dev-r20",
            ),
            initialNetwork = HubNetwork(id = "test"),
            connectOnCreation = false,
        )
        try {
            val genBefore = synchronized(ctrlRuntime.hubStorageLock) {
                ctrlRuntime.lifecycleGen = 201L
                ctrlRuntime.activeLiveConnection = initialConn
                ctrlRuntime.verifiedSingleOwnerConnection = initialConn
                ctrlRuntime.activeHubId = "hub-r20"
                ctrlRuntime.activeHubUrl = "https://hub-r20.example.test"
                ctrlRuntime.activeToken = "tok-r20"
                ctrlRuntime.activeFingerprint = null
                ctrlRuntime.activeDeviceId = "dev-r20"
                ctrlRuntime.lifecycleGen
            }
            val assistantKey = persona.core.contracts.SessionKey("hub-r20", "assistant-main")
            val agentKey = persona.core.contracts.SessionKey("m-1", "agent-1")
            controller.setLiveStateForTest(genBefore) { st ->
                st.copy(
                    workspaceMode = WorkspaceMode.Live("https://hub-r20.example.test", "hub-r20", ConnectionState.Online),
                    drafts = mapOf(
                        assistantKey to "Unsent assistant draft",
                        agentKey to "Unsent agent draft",
                    ),
                    portPreview = persona.spacepro.state.SpatialPortPreviewState(
                        hubGeneration = genBefore,
                        activePreview = persona.spacepro.state.SpatialActivePortPreview(
                            previewToken = 1L,
                            machineId = "m-1",
                            machineName = "Box",
                            remotePort = 5173,
                            localUrl = "http://127.0.0.1:45173/",
                            localPort = 45173,
                        ),
                    ),
                )
            }
            connCoord.liveRouteOverrideForTest = { routeR20 }
            connCoord.liveSocketGenerationOverrideForTest = { 9L }
            connCoord.recordTerminalIncompatibleFromHttp(
                hubGen = genBefore,
                connection = initialConn,
                expectedRoute = routeR20,
                startSocketGen = 9L,
                compat = persona.core.contracts.api.HubCompat.HubTooOld,
            )
            assertEquals("Unsent assistant draft", controller.state.value.drafts[assistantKey])
            assertEquals("Unsent agent draft", controller.state.value.drafts[agentKey])
            connCoord.liveRouteOverrideForTest = null
            connCoord.liveSocketGenerationOverrideForTest = null
            // Reconnecting to the EXACT SAME hub after incompatibility preserves unsent drafts!
            controller.reconnectHub()
            assertEquals(
                "P1-02(R20): Same-hub incompatibility recovery must preserve unsent Assistant draft",
                "Unsent assistant draft",
                controller.state.value.drafts[assistantKey],
            )
            assertEquals(
                "P1-02(R20): Same-hub incompatibility recovery must preserve unsent Agent draft",
                "Unsent agent draft",
                controller.state.value.drafts[agentKey],
            )
            // Teardown (unpair/disconnect/hub switch) MUST still clear drafts!
            synchronized(ctrlRuntime.hubStorageLock) {
                connCoord.teardownActiveHubLocked()
            }
            assertTrue("Unpairing/teardown must still clear drafts", controller.state.value.drafts.isEmpty())

            // P2-01(R20): Core `OkHttpHubConnection` publishing `HubTooOld` through `connection.state`
            // retires active port preview, closes its opener, and resets pairing state identically to
            // `Revoked` / machines-HTTP incompatibility!
            val incompatSrv = java.net.ServerSocket(0, 8, java.net.InetAddress.getByName("127.0.0.1"))
            val wsReleaseGate = java.util.concurrent.CountDownLatch(1)
            val incompatThread = Thread {
                try {
                    while (!incompatSrv.isClosed) {
                        val sock = try {
                            incompatSrv.accept()
                        } catch (_: Throwable) {
                            break
                        }
                        try {
                            sock.soTimeout = 5_000
                            val reader = sock.getInputStream().bufferedReader()
                            val reqLine = reader.readLine().orEmpty()
                            while (true) {
                                val h = reader.readLine()
                                if (h.isNullOrEmpty()) break
                            }
                            val resp = if (reqLine.contains("/api/v1/health")) {
                                val body = """{"ok":true,"hub_id":"hub-p201"}"""
                                "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: ${body.length}\r\nConnection: close\r\n\r\n$body"
                            } else {
                                wsReleaseGate.await(5, java.util.concurrent.TimeUnit.SECONDS)
                                val body = """{"code":"hub_too_old","error":"Hub too old"}"""
                                "HTTP/1.1 409 Conflict\r\nContent-Type: application/json\r\nContent-Length: ${body.length}\r\nConnection: close\r\n\r\n$body"
                            }
                            sock.getOutputStream().write(resp.toByteArray(Charsets.UTF_8))
                            sock.getOutputStream().flush()
                        } catch (_: Throwable) {
                            // Ignore closed client sockets during teardown.
                        } finally {
                            val _ = runCatching { sock.close() }
                        }
                    }
                } catch (_: Throwable) {
                    // Server closed.
                }
            }.apply { isDaemon = true; start() }
            try {
                val baseUrl = "http://127.0.0.1:${incompatSrv.localPort}"
                val p201Closed = AtomicInteger(0)
                val portCoordOnCtrl = controller.portPreviewCoordinatorForTest()
                portCoordOnCtrl.openerFactoryForTest = {
                    object : SpatialPortPreviewWire {
                        override suspend fun open(machineId: String, port: Int, path: String, secure: Boolean, listed: Boolean): String =
                            "http://127.0.0.1:45173$path"
                        override suspend fun probe(machineId: String, port: Int): PortProbe = PortProbe(listening = true)
                        override fun close() {
                            p201Closed.incrementAndGet()
                        }
                    }
                }
                synchronized(ctrlRuntime.hubStorageLock) {
                    ctrlRuntime.terminalHttpIncompatible = true
                    ctrlRuntime.activeHubId = "hub-p201"
                    ctrlRuntime.activeHubUrl = baseUrl
                    ctrlRuntime.activeToken = "tok-p201"
                    ctrlRuntime.activeFingerprint = null
                    ctrlRuntime.activeDeviceId = "dev-p201"
                    ctrlRuntime.activeCandidates = emptyList()
                }
                controller.reconnectHub()
                val p201Gen = synchronized(ctrlRuntime.hubStorageLock) { ctrlRuntime.lifecycleGen }
                // Seed an active preview + opener & open pairing panel before releasing Core /api/v1/ws 409 hub_too_old:
                controller.setLiveStateForTest(p201Gen) { st ->
                    st.copy(
                        workspaceMode = WorkspaceMode.Live(baseUrl, "hub-p201", ConnectionState.Online),
                        machines = listOf(testMachine("m-p201", name = "Box201", online = true)),
                        computerPairing = SpatialComputerPairingState(
                            hubGeneration = p201Gen,
                            panelOpen = true,
                            mode = persona.spacepro.state.SpatialComputerPairingMode.Add,
                            nameDraft = "StaleAdd",
                        ),
                    )
                }
                portCoordOnCtrl.openPortPreview("m-p201", 5173, expectedHubGen = p201Gen)
                withTimeout(5_000L) {
                    controller.state.first { st ->
                        st.portPreview.activePreview?.localPort == 45173
                    }
                }
                // Release /api/v1/ws 409 hub_too_old so Core OkHttpHubConnection publishes ConnectionState.HubTooOld:
                wsReleaseGate.countDown()
                withTimeout(5_000L) {
                    controller.state.first { st ->
                        (st.workspaceMode as? WorkspaceMode.Live)?.connectionState == ConnectionState.HubTooOld
                    }
                }
                withTimeout(5_000L) { portCoordOnCtrl.awaitPendingClosesForTest() }
                assertNull(
                    "P2-01(R20): Core HubTooOld collector must retire active port preview",
                    controller.state.value.portPreview.activePreview,
                )
                assertEquals(
                    "P2-01(R20): Core HubTooOld collector must close the active PortForwarder opener",
                    1,
                    p201Closed.get(),
                )
                assertFalse(
                    "P2-01(R20): Core HubTooOld collector must reset pairing panel state",
                    controller.state.value.computerPairing.panelOpen,
                )
                assertEquals(
                    "P2-01(R20): Core HubTooOld collector must NOT mark terminalHttpIncompatible (connection stays reusable)",
                    false,
                    synchronized(ctrlRuntime.hubStorageLock) { ctrlRuntime.terminalHttpIncompatible },
                )
                portCoordOnCtrl.openerFactoryForTest = null
            } finally {
                wsReleaseGate.countDown()
                val _ = runCatching { incompatSrv.close() }
                incompatThread.join(2_000L)
            }
        } finally {
            synchronized(ctrlRuntime.hubStorageLock) {
                ctrlRuntime.activeLiveConnection?.close()
            }
            initialConn.close()
            ctrlScope.cancel()
        }

        // 3. P1-03(R20): reportActivePreviewIsolationUnsupported retires active PortForwarder opener
        //    and transitions activePreview to Unsupported without loading in default profile!
        val closedOpeners = AtomicInteger(0)
        val unsupPortCoord = SpatialPortPreviewCoordinator(
            runtime = r20Runtime,
            state = r20State,
            ioDispatcher = ioDispatcher,
            demoStringsProvider = ::testDemoStrings,
            demoDefaultAppTitleProvider = { "Demo Local App" },
        ).apply {
            openerFactoryForTest = {
                object : SpatialPortPreviewWire {
                    override suspend fun open(
                        machineId: String,
                        port: Int,
                        path: String,
                        secure: Boolean,
                        listed: Boolean,
                    ): String = "http://127.0.0.1:45173$path"
                    override suspend fun probe(machineId: String, port: Int): PortProbe = PortProbe(listening = true)
                    override fun close() {
                        closedOpeners.incrementAndGet()
                    }
                }
            }
        }
        val mConfirmed = testMachine("m-unsup", name = "DevMac", online = true, trust = null)
        r20State.value = r20State.value.withMachinesIndexed(listOf(mConfirmed))
        unsupPortCoord.openPortPreview("m-unsup", 5173, expectedHubGen = 200L)
        ioDispatcher.scheduler.advanceUntilIdle()
        val openedToken = r20State.value.portPreview.activePreview!!.previewToken
        unsupPortCoord.reportActivePreviewIsolationUnsupported(openedToken, expectedHubGen = 200L)
        withTimeout(5_000L) { unsupPortCoord.awaitPendingClosesForTest() }
        val afterUnsup = r20State.value.portPreview.activePreview
        assertNotNull(afterUnsup)
        assertEquals(SpatialPortPreviewErrorKind.Unsupported, afterUnsup!!.errorKind)
        assertNull("P1-03(R20): localUrl must be cleared when isolation is unsupported", afterUnsup.localUrl)
        assertNull("P1-03(R20): localPort must be cleared when isolation is unsupported", afterUnsup.localPort)
        assertEquals("P1-03(R20): Active PortForwarder opener must be retired when unsupported", 1, closedOpeners.get())

        // 4. P2-02(R20): Oversized (>64) Demo Add synchronously reserves pending capacity under hubStorageLock,
        //    rejects a 4th concurrent Add before workers commit, reuses reserved same-name pending Adds, and
        //    never overwrites a newer simulated join!
        val demoRuntime = SpatialHubRuntime()
        val demoScope = CoroutineScope(SupervisorJob() + ioDispatcher)
        synchronized(demoRuntime.hubStorageLock) {
            demoRuntime.lifecycleGen = 202L
            demoRuntime.hubCoroutineScope = demoScope
            demoRuntime.attachedMachinesWorkbenches.add(1L)
        }
        val bigDemoBase = (0 until 70).map { i -> testMachine("dm-$i", name = "Demo $i", online = true, trust = null) } +
            listOf(
                testMachine("dm-p1", name = "Pending 1", online = false, trust = "pending", errorCode = "never_connected"),
                testMachine("dm-p2", name = "Pending 2", online = false, trust = "pending", errorCode = "never_connected"),
            )
        val demoState = MutableStateFlow(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Demo,
                activeWebDestination = HubWebDestination.Machines,
                computerPairing = SpatialComputerPairingState(hubGeneration = 202L),
                portPreview = persona.spacepro.state.SpatialPortPreviewState(hubGeneration = 202L),
            ).withMachinesIndexed(bigDemoBase),
        )
        val demoPairing = SpatialComputerPairingCoordinator(
            runtime = demoRuntime,
            state = demoState,
            ioDispatcher = ioDispatcher,
        ).apply { autoLoopEnabled = false }
        // Submit 3rd pending Add on >64 Demo roster (do NOT advance ioDispatcher yet -> worker not yet committed!).
        demoPairing.openAddPanel(expectedHubGen = 202L)
        demoPairing.updateNameDraft("Queued Demo 3", expectedHubGen = 202L)
        demoPairing.submitAdd(demoState.value.computerPairing.sessionToken, expectedHubGen = 202L)
        val thirdCode = demoState.value.computerPairing.code
        assertNotNull(thirdCode)
        assertTrue(thirdCode!!.added)
        demoPairing.closePanel(expectedHubGen = 202L)
        // Submit 4th distinct Add BEFORE 3rd worker commits -> MUST be rejected synchronously with TooManyPending!
        demoPairing.openAddPanel(expectedHubGen = 202L)
        demoPairing.updateNameDraft("Queued Demo 4", expectedHubGen = 202L)
        demoPairing.submitAdd(demoState.value.computerPairing.sessionToken, expectedHubGen = 202L)
        assertTrue("P2-02(R20): Concurrent 4th oversized Demo Add must be rejected synchronously", demoState.value.computerPairing.tooManyPending)
        assertEquals(SpatialComputerPairingErrorKind.TooManyPending, demoState.value.computerPairing.errorKind)
        // Re-adding same name ("Queued Demo 3") reuses the in-flight reserved Demo Add BEFORE the 3-pending cap!
        demoPairing.updateNameDraft("Queued Demo 3", expectedHubGen = 202L)
        demoPairing.submitAdd(demoState.value.computerPairing.sessionToken, expectedHubGen = 202L)
        assertFalse(demoState.value.computerPairing.tooManyPending)
        val reusedThird = demoState.value.computerPairing.code
        assertNotNull(reusedThird)
        assertFalse("P2-02(R20): Same-name oversized Demo reuse must report added=false", reusedThird!!.added)
        assertEquals(thirdCode.machine, reusedThird.machine)
        // Simulate computer joined BEFORE delayed Add workers run -> joined online row MUST NEVER be overwritten back to offline!
        demoPairing.simulateDemoComputerJoined(expectedHubGen = 202L)
        ioDispatcher.scheduler.advanceUntilIdle()
        val finalThird = demoState.value.machineById[thirdCode.machine]
        assertNotNull(finalThird)
        assertTrue("P2-02(R20): Delayed oversized Demo Add worker must NEVER overwrite newer simulated join!", finalThird!!.online)
        assertEquals("P2-02(R20): Total pending count must never exceed 3", 3, demoState.value.pendingMachineIds.size)

        // 5. P2-03(R20): Dispatched Relink targeting A whose incarnation is replaced by never-connected pending B
        //    (same ID, different hostname) MUST suppress BOTH delayed `409 not_pending -> Confirmed` AND delayed
        //    success code publication, while requesting authoritative refresh!
        val relinkOrig = Machine(id = "rel-inc", name = "IncBox", kind = "link", online = false, hostname = "inc-a.local", os = "darwin", trust = "pending", errorCode = "never_connected", lastSeen = null)
        val relinkRepl = Machine(id = "rel-inc", name = "IncBox", kind = "link", online = false, hostname = "inc-b.local", os = "darwin", trust = "pending", errorCode = "never_connected", lastSeen = null)
        r20State.value = r20State.value.withMachinesIndexed(listOf(relinkOrig))
        synchronized(r20Runtime.hubStorageLock) { r20Pairing.onMachinesUpdatedLocked(listOf(relinkOrig), sourceSocketGen = 1L) }
        val rel20Entered = CompletableDeferred<Unit>()
        val rel20Gate = CompletableDeferred<Unit>()
        r20Wire.againHandler = {
            rel20Entered.complete(Unit)
            rel20Gate.await()
            throw HubFailure(HubError.Server, status = 409, code = "not_pending")
        }
        r20Pairing.openConfirmPanel("rel-inc", expectedHubGen = 200L)
        r20Pairing.requestNewLink("rel-inc", r20State.value.computerPairing.sessionToken, expectedHubGen = 200L)
        ioDispatcher.scheduler.runCurrent()
        withTimeout(5_000L) { rel20Entered.await() }
        // A disappears, then replacement never-connected pending B appears under the same ID!
        synchronized(r20Runtime.hubStorageLock) {
            r20Pairing.onMachinesUpdatedLocked(emptyList(), sourceSocketGen = 1L)
            r20State.value = r20State.value.withMachinesIndexed(listOf(relinkRepl))
            r20Pairing.onMachinesUpdatedLocked(listOf(relinkRepl), sourceSocketGen = 1L)
        }
        val refreshesBeforeRelNotPending = r20Refreshes.get()
        rel20Gate.complete(Unit)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertNull(
            "P2-03(R20): Delayed 409 not_pending for A must NOT mark replacement computer B's panel Confirmed!",
            r20State.value.computerPairing.outcome,
        )
        assertNull("P2-03(R20): Must not leak stale errorKind either", r20State.value.computerPairing.errorKind)
        assertTrue("P2-03(R20): Ambiguous Relink continuity must request authoritative refresh", r20Refreshes.get() > refreshesBeforeRelNotPending)
        r20Pairing.closePanel(expectedHubGen = 200L)

        // Also prove delayed Relink SUCCESS for A is suppressed when B replaced A!
        r20State.value = r20State.value.withMachinesIndexed(listOf(relinkOrig))
        synchronized(r20Runtime.hubStorageLock) { r20Pairing.onMachinesUpdatedLocked(listOf(relinkOrig), sourceSocketGen = 1L) }
        val rel20OkEntered = CompletableDeferred<Unit>()
        val rel20OkGate = CompletableDeferred<Unit>()
        r20Wire.againHandler = { id ->
            rel20OkEntered.complete(Unit)
            rel20OkGate.await()
            ComputerCode(machine = id, name = "IncBox", pairUrl = "https://hub/pair/stale-a", expiresAt = 7_000_000L, trust = "pending", added = false)
        }
        r20Pairing.openConfirmPanel("rel-inc", expectedHubGen = 200L)
        r20Pairing.requestNewLink("rel-inc", r20State.value.computerPairing.sessionToken, expectedHubGen = 200L)
        ioDispatcher.scheduler.runCurrent()
        withTimeout(5_000L) { rel20OkEntered.await() }
        synchronized(r20Runtime.hubStorageLock) {
            r20Pairing.onMachinesUpdatedLocked(emptyList(), sourceSocketGen = 1L)
            r20State.value = r20State.value.withMachinesIndexed(listOf(relinkRepl))
            r20Pairing.onMachinesUpdatedLocked(listOf(relinkRepl), sourceSocketGen = 1L)
        }
        rel20OkGate.complete(Unit)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertNull(
            "P2-03(R20): Delayed Relink success code for A must NOT be published on replacement computer B's panel!",
            r20State.value.computerPairing.code,
        )

        // 6. P2-04(R20): Feedback sequence bookkeeping stays strictly bounded (0 when idle) across hundreds
        //    of draft edits & probes, with ZERO cross-machine interference when a fast machine completes
        //    and clears its draft while another machine's slow probe is still running!
        val probe20Wire = FakePortWire()
        val m1SlowEntered = CompletableDeferred<Unit>()
        val m1SlowGate = CompletableDeferred<Unit>()
        probe20Wire.probeHandler = { mid, _ ->
            if (mid == "dm-0") {
                m1SlowEntered.complete(Unit)
                m1SlowGate.await()
                PortProbe(listening = true, title = "Slow M1")
            } else {
                PortProbe(listening = true, title = "Fast $mid")
            }
        }
        val boundedPort = SpatialPortPreviewCoordinator(
            runtime = demoRuntime,
            state = demoState,
            ioDispatcher = ioDispatcher,
            demoStringsProvider = ::testDemoStrings,
            demoDefaultAppTitleProvider = { "Demo Local App" },
        ).apply { wireOverride = probe20Wire }
        // Edit custom port drafts on 60 machines while idle -> 0 sequence records created!
        for (i in 0 until 60) {
            boundedPort.updateCustomPortDraft("dm-$i", "${3000 + i}", expectedHubGen = 202L)
        }
        assertEquals("P2-04(R20): Idle draft edits must keep feedbackSeq bookkeeping at 0", 0, boundedPort.feedbackSeqCountForTest())
        // Start slow probe on dm-0 (fbSeq=1), then complete fast probes + draft edits on dm-1..dm-25!
        boundedPort.probePort("dm-0", 5173, force = true, recordMachineFeedback = true, expectedHubGen = 202L)
        ioDispatcher.scheduler.runCurrent()
        withTimeout(5_000L) { m1SlowEntered.await() }
        for (i in 1..25) {
            boundedPort.probePort("dm-$i", 4000 + i, force = true, recordMachineFeedback = true, expectedHubGen = 202L)
            ioDispatcher.scheduler.advanceUntilIdle()
            boundedPort.updateCustomPortDraft("dm-$i", "${5000 + i}", expectedHubGen = 202L)
        }
        assertEquals(
            "P2-04(R20): Only the single machine with an active probe (dm-0) should hold a feedbackSeq record",
            1,
            boundedPort.feedbackSeqCountForTest(),
        )
        // Now release slow dm-0 probe -> MUST STILL COMMIT (no cross-machine false rejection!), and then drop to 0!
        m1SlowGate.complete(Unit)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertEquals("Slow M1", demoState.value.portPreview.probeFeedbackByMachine["dm-0"]?.title)
        assertEquals("P2-04(R20): After all probes finish, feedbackSeq bookkeeping must drop to 0", 0, boundedPort.feedbackSeqCountForTest())

        // 7. P2-05(R20): Individual preview model objects redact titles/metadata in toString()!
        val presenceEntry = persona.spacepro.state.SpatialPortPresenceEntry(listening = true, title = "SecretEntryTitle", checkedAtMs = 1L)
        val liveStatus = persona.spacepro.state.SpatialPortUiStatus.Live(title = "SecretLiveTitle")
        val projection = SpatialPortPreviewModel.DiscoveredPortsProjection(
            byMachine = mapOf("m-1" to listOf(ListeningPort(port = 5173, title = "SecretProjTitle"))),
            listedPortMapByMachine = mapOf("m-1" to mapOf(5173 to "SecretProjTitle")),
        )
        assertFalse("P2-05(R20): SpatialPortPresenceEntry.toString() must redact title", presenceEntry.toString().contains("SecretEntryTitle"))
        assertFalse("P2-05(R20): SpatialPortUiStatus.Live.toString() must redact title", liveStatus.toString().contains("SecretLiveTitle"))
        assertFalse("P2-05(R20): DiscoveredPortsProjection.toString() must redact titles", projection.toString().contains("SecretProjTitle"))

        demoScope.cancel()
        r20Scope.cancel()
    }

    @Test
    fun round21ConsentIncarnationFullRecoveryCollectorFenceDecisionFailureAmbiguityTempDegradePreOpenIsolationOpenerRetirementStaleListedBudget64RedactionAndStrictProbe(): Unit = runBlocking {
        val ioDispatcher = StandardTestDispatcher()

        // 1. P1-01(R21): Panel AND inline/blocking consent are strictly bound to pending incarnation tokens!
        //    When computer A disappears and computer B appears under the same derived ID, the panel's
        //    prior consent is invalidated (`panelContinuityLost = true`, stage = Unavailable, A's name
        //    is not shown for B), AND stale panel/inline/blocking clicks carrying A's incarnation (or null
        //    on the continuity-lost panel) are REJECTED with 0 wire calls!
        val r21Runtime = SpatialHubRuntime()
        val r21Scope = CoroutineScope(SupervisorJob() + ioDispatcher)
        synchronized(r21Runtime.hubStorageLock) {
            r21Runtime.lifecycleGen = 210L
            r21Runtime.hubCoroutineScope = r21Scope
            r21Runtime.attachedMachinesWorkbenches.add(1L)
        }
        val r21State = MutableStateFlow(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("https://hub-r21.example.test", "hub-r21", ConnectionState.Online),
                activeWebDestination = HubWebDestination.Machines,
                hubFeatures = setOf(MachinesAddFeature, MachineTrustFeature),
                computerPairing = SpatialComputerPairingState(hubGeneration = 210L),
                portPreview = persona.spacepro.state.SpatialPortPreviewState(hubGeneration = 210L),
            ),
        )
        val r21Refreshes = AtomicInteger(0)
        val r21Wire = FakePairingWire()
        val r21Pairing = SpatialComputerPairingCoordinator(
            runtime = r21Runtime,
            state = r21State,
            ioDispatcher = ioDispatcher,
            onRequestLiveRefresh = { r21Refreshes.incrementAndGet() },
        ).apply {
            wireOverride = r21Wire
            liveSocketGenerationOverrideForTest = { 1L }
            autoLoopEnabled = false
            clock = { 7_000_000L }
        }
        val incA = Machine(id = "mac-inc", name = "Old Mac A", kind = "link", online = true, hostname = "old-a.local", os = "darwin", trust = "pending", lastSeen = "2026-12-24T00:00:00Z")
        val incB = Machine(id = "mac-inc", name = "New Mac B", kind = "link", online = true, hostname = "new-b.local", os = "darwin", trust = "pending", lastSeen = "2026-12-24T01:00:00Z")
        r21State.value = r21State.value.withMachinesIndexed(listOf(incA))
        synchronized(r21Runtime.hubStorageLock) { r21Pairing.onMachinesUpdatedLocked(listOf(incA), sourceSocketGen = 1L) }
        val tokenA = r21State.value.computerPairing.pendingIncarnationById["mac-inc"]
        assertNotNull("P1-01(R21): Pending machine A must receive an incarnation token", tokenA)
        r21Pairing.openConfirmPanel("mac-inc", expectedHubGen = 210L)
        assertEquals(tokenA, r21State.value.computerPairing.panelTargetIncarnation)
        assertFalse(r21State.value.computerPairing.panelContinuityLost)
        val panelSession = r21State.value.computerPairing.sessionToken
        // A disappears, then B appears under the same derived ID `mac-inc`:
        synchronized(r21Runtime.hubStorageLock) {
            r21State.value = r21State.value.withMachinesIndexed(emptyList())
            r21Pairing.onMachinesUpdatedLocked(emptyList(), sourceSocketGen = 1L)
            r21State.value = r21State.value.withMachinesIndexed(listOf(incB))
            r21Pairing.onMachinesUpdatedLocked(listOf(incB), sourceSocketGen = 1L)
        }
        val tokenB = r21State.value.computerPairing.pendingIncarnationById["mac-inc"]
        assertNotNull(tokenB)
        assertNotEquals("P1-01(R21): Replacement computer B must get a fresh incarnation token", tokenA, tokenB)
        assertTrue("P1-01(R21): Open panel continuity must be invalidated after disappearance+replacement", r21State.value.computerPairing.panelContinuityLost)
        assertEquals(
            "P1-01(R21): Continuity-lost panel must resolve to Unavailable",
            SpatialComputerPairingStage.Unavailable,
            SpatialComputerPairingModel.stageForResolvedMachine(r21State.value.computerPairing, incB),
        )
        assertFalse(
            "P1-01(R21): Continuity-lost panel must NOT present A's name for B",
            r21State.value.computerPairing.shownName(incB).contains("Old Mac A"),
        )
        // Stale panel Confirm (even with null incarnation!) AND stale inline Confirm carrying tokenA MUST BE REJECTED!
        r21Pairing.answerPanel(confirm = true, expectedMachineId = "mac-inc", expectedSessionToken = panelSession, expectedHubGen = 210L)
        r21Pairing.answerInlinePending("mac-inc", confirm = true, expectedHubGen = 210L, expectedIncarnation = tokenA)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertTrue("P1-01(R21): Stale panel/inline consent for A must produce 0 confirm calls against B", r21Wire.confirmCalls.isEmpty())
        // Fresh inline consent explicitly bound to tokenB succeeds cleanly!
        r21Pairing.answerInlinePending("mac-inc", confirm = true, expectedHubGen = 210L, expectedIncarnation = tokenB)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertEquals("Fresh inline consent bound to B's incarnation must succeed", listOf("mac-inc"), r21Wire.confirmCalls)
        r21Pairing.closePanel(expectedHubGen = 210L)

        // 2. P2-01(R21): Dispatched Confirm/Reject FAILURE & `409 not_pending` MUST ALSO check continuityAmbiguous
        //    BEFORE `result.fold`, suppressing stale inline/panel/detached errors AND preserving B's existing feedback!
        val failOrig = Machine(id = "fail-inc", name = "Orig Fail", kind = "link", online = true, hostname = "orig-f.local", os = "darwin", trust = "pending", lastSeen = "2026-12-24T00:00:00Z")
        val failRepl = Machine(id = "fail-inc", name = "Repl Fail", kind = "link", online = true, hostname = "repl-f.local", os = "darwin", trust = "pending", lastSeen = "2026-12-24T01:00:00Z")
        r21State.value = r21State.value.withMachinesIndexed(listOf(failOrig))
        synchronized(r21Runtime.hubStorageLock) { r21Pairing.onMachinesUpdatedLocked(listOf(failOrig), sourceSocketGen = 1L) }
        val rejFailEntered = CompletableDeferred<Unit>()
        val rejFailGate = CompletableDeferred<Unit>()
        r21Wire.rejectHandler = {
            rejFailEntered.complete(Unit)
            rejFailGate.await()
            throw HubFailure(HubError.Transport, retryable = true)
        }
        r21Pairing.answerInlinePending("fail-inc", confirm = false, expectedHubGen = 210L)
        ioDispatcher.scheduler.runCurrent()
        withTimeout(5_000L) { rejFailEntered.await() }
        // Orig disappears and Repl appears under the same ID while Reject is in flight!
        synchronized(r21Runtime.hubStorageLock) {
            r21Pairing.onMachinesUpdatedLocked(emptyList(), sourceSocketGen = 1L)
            r21State.value = r21State.value.withMachinesIndexed(listOf(failRepl))
            r21Pairing.onMachinesUpdatedLocked(listOf(failRepl), sourceSocketGen = 1L)
        }
        val refreshesBeforeAmbigFail = r21Refreshes.get()
        rejFailGate.complete(Unit)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertNull("P2-01(R21): Ambiguous Reject failure for A must NOT publish inline error on replacement B", r21State.value.computerPairing.inlineCardErrorByMachine["fail-inc"])
        assertTrue("P2-01(R21): Ambiguous Reject failure for A must NOT append detached failure notice", r21State.value.computerPairing.blockingRemovalFailures.none { it.machineId == "fail-inc" })
        assertTrue("P2-01(R21): Ambiguous Reject failure must request authoritative refresh", r21Refreshes.get() > refreshesBeforeAmbigFail)

        // 3. P2-02(R21): Temporary connection degradation (`Connecting` on slow ping) cancels QUEUED Add
        //    immediately, while RETAINING an ALREADY-DISPATCHED Add on the wire so the issued pairing code
        //    still lands when Online returns on the same authenticated socket!
        r21Wire.rosterHandler = { throw ManagersUnsupported() }
        // 3a. Queued (pre-wire) Add is cancelled on temporary Connecting:
        r21Pairing.openAddPanel(expectedHubGen = 210L)
        ioDispatcher.scheduler.advanceUntilIdle()
        r21Pairing.updateNameDraft("QueuedAdd", expectedHubGen = 210L)
        r21Pairing.submitAdd(r21State.value.computerPairing.sessionToken, expectedHubGen = 210L)
        synchronized(r21Runtime.hubStorageLock) {
            r21Pairing.onConnectionStateChangedLocked(210L, ConnectionState.Connecting)
        }
        ioDispatcher.scheduler.advanceUntilIdle()
        assertTrue("P2-02(R21): Queued pre-wire Add must be cancelled on temporary Connecting", r21Wire.addCalls.isEmpty())
        assertFalse(r21State.value.computerPairing.busy)
        r21Pairing.closePanel(expectedHubGen = 210L)
        // 3b. Already-dispatched Add survives temporary Connecting and delivers its code once Online returns!
        val dispAddEntered = CompletableDeferred<Unit>()
        val dispAddGate = CompletableDeferred<Unit>()
        val dispAddCancelled = java.util.concurrent.atomic.AtomicBoolean(false)
        r21Wire.addHandler = { name, _, _ ->
            dispAddEntered.complete(Unit)
            try {
                dispAddGate.await()
            } catch (c: kotlinx.coroutines.CancellationException) {
                dispAddCancelled.set(true)
                throw c
            }
            ComputerCode(machine = "disp-21", name = name, pairUrl = "https://hub-r21.example.test/pair/disp-21", expiresAt = 8_000_000L, trust = "pending", added = true)
        }
        r21Pairing.openAddPanel(expectedHubGen = 210L)
        ioDispatcher.scheduler.advanceUntilIdle()
        r21Pairing.updateNameDraft("DispatchedAdd", expectedHubGen = 210L)
        r21Pairing.submitAdd(r21State.value.computerPairing.sessionToken, expectedHubGen = 210L)
        ioDispatcher.scheduler.runCurrent()
        withTimeout(5_000L) { dispAddEntered.await() }
        synchronized(r21Runtime.hubStorageLock) {
            r21State.value = r21State.value.copy(
                workspaceMode = WorkspaceMode.Live("https://hub-r21.example.test", "hub-r21", ConnectionState.Connecting),
            )
            r21Pairing.onConnectionStateChangedLocked(210L, ConnectionState.Connecting)
        }
        ioDispatcher.scheduler.runCurrent()
        assertFalse("P2-02(R21): Temporary Connecting must NOT cancel an already-dispatched Add coroutine!", dispAddCancelled.get())
        // Connection recovers to Online on the exact same authenticated socket generation (1L):
        synchronized(r21Runtime.hubStorageLock) {
            r21State.value = r21State.value.copy(
                workspaceMode = WorkspaceMode.Live("https://hub-r21.example.test", "hub-r21", ConnectionState.Online),
            )
        }
        dispAddGate.complete(Unit)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertFalse(dispAddCancelled.get())
        assertEquals(
            "P2-02(R21): Dispatched Add surviving temporary ping degradation must still deliver its pairing code",
            "https://hub-r21.example.test/pair/disp-21",
            r21State.value.computerPairing.code?.pairUrl,
        )
        r21Pairing.closePanel(expectedHubGen = 210L)

        // 4. P1-02(R21) & P1-03(R21): Same-hub incompatibility recovery preserves photo-only drafts,
        //    local photo files on disk, deferred failed-message restores, AND untouched NoReceipt retry
        //    clientMsgId deduplication; AND terminalHttpIncompatible fences `isCurrentLiveConnection`!
        val ctrlScope = CoroutineScope(SupervisorJob() + Dispatchers.Unconfined)
        val controller = SpatialAppController(ctrlScope)
        val ctrlRuntime = controller.runtimeForTest()
        val connCoord = controller.connectionCoordinatorForTest()
        val sendCoord = controller.messageSendCoordinatorForTest()
        val routeR21 = HubRoute(Endpoint("https://hub-r21.example.test"), Health(ok = true, hubId = "hub-r21"))
        val initConn = OkHttpHubConnection(
            config = HubConnectionConfig(
                hubId = "hub-r21",
                fingerprint = null,
                token = "tok-r21",
                endpoints = listOf(Endpoint("https://hub-r21.example.test")),
                version = "test",
                deviceId = "dev-r21",
            ),
            initialNetwork = HubNetwork(id = "test"),
            connectOnCreation = false,
        )
        val stagedPhotoFile = java.io.File.createTempFile("r21-staged-", ".jpg").apply { writeText("photo-bytes") }
        val deferredPhotoFile = java.io.File.createTempFile("r21-deferred-", ".jpg").apply { writeText("deferred-bytes") }
        try {
            val genBefore = synchronized(ctrlRuntime.hubStorageLock) {
                ctrlRuntime.lifecycleGen = 211L
                ctrlRuntime.activeLiveConnection = initConn
                ctrlRuntime.verifiedSingleOwnerConnection = initConn
                ctrlRuntime.activeHubScope = persona.core.contracts.HubScope("hub-r21", "scope-r21")
                ctrlRuntime.activeHubId = "hub-r21"
                ctrlRuntime.activeHubUrl = "https://hub-r21.example.test"
                ctrlRuntime.activeToken = "tok-r21"
                ctrlRuntime.activeDeviceId = "dev-r21"
                ctrlRuntime.lifecycleGen
            }
            val photoOnlySession = persona.core.contracts.SessionKey("m-1", "photo-only")
            val retrySession = persona.core.contracts.SessionKey("m-1", "retry-idemp")
            val stagedPhoto = persona.spacepro.photo.PendingPhoto(
                id = "photo-staged-1",
                localPath = stagedPhotoFile.absolutePath,
                name = "staged.jpg",
                state = persona.spacepro.photo.PhotoState.Ready("/remote/staged.jpg"),
            )
            val deferredPhoto = persona.spacepro.photo.PendingPhoto(
                id = "photo-deferred-1",
                localPath = deferredPhotoFile.absolutePath,
                name = "deferred.jpg",
                state = persona.spacepro.photo.PhotoState.Ready("/remote/deferred.jpg"),
            )
            // Trigger a real NoReceipt send on `retrySession` so `activeRestoredEntryBySession` + `retryOpIds` are populated!
            val sentClientIds = mutableListOf<String>()
            val deferredSendGate = CompletableDeferred<persona.core.contracts.api.MessageTransportResult>()
            val fakeTransport = object : persona.core.contracts.api.MessageTransport {
                override val readyToSend: kotlinx.coroutines.flow.StateFlow<Boolean> = MutableStateFlow(true)
                override val supportsClientOps: Boolean = true
                override suspend fun send(request: persona.core.contracts.api.MessageRequest): persona.core.contracts.api.MessageTransportResult {
                    sentClientIds += request.clientMessageId
                    return if (request.session == photoOnlySession) {
                        deferredSendGate.await()
                    } else {
                        persona.core.contracts.api.MessageTransportResult.NoReceipt
                    }
                }
            }
            synchronized(ctrlRuntime.hubStorageLock) {
                ctrlRuntime.activeMessageTransport = fakeTransport
            }
            controller.setLiveStateForTest(genBefore) { st ->
                st.copy(
                    workspaceMode = WorkspaceMode.Live("https://hub-r21.example.test", "hub-r21", ConnectionState.Online),
                    drafts = mapOf(retrySession to "Idempotent retry text"),
                    pendingPhotos = mapOf(photoOnlySession to listOf(deferredPhoto)),
                )
            }
            sendCoord.submitMessage(retrySession, rawText = "Idempotent retry text", expectedHubGen = genBefore)
            assertEquals(1, sentClientIds.size)
            val originalRetryClientId = sentClientIds.single()
            assertEquals("Idempotent retry text", controller.state.value.drafts[retrySession])
            // Submit a photo-only message on `photoOnlySession`, then occupy the composer with `stagedPhoto`,
            // then fail the in-flight send with `NoReceipt` -> `deferredPhoto` lands in `deferredRestores`!
            sendCoord.submitMessage(photoOnlySession, rawText = "", expectedHubGen = genBefore)
            controller.setLiveStateForTest(genBefore) { st ->
                st.copy(pendingPhotos = st.pendingPhotos + (photoOnlySession to listOf(stagedPhoto)))
            }
            deferredSendGate.complete(persona.core.contracts.api.MessageTransportResult.NoReceipt)
            // Capture pre-incompat state & trigger terminal HTTP incompatibility!
            connCoord.liveRouteOverrideForTest = { routeR21 }
            connCoord.liveSocketGenerationOverrideForTest = { 12L }
            connCoord.recordTerminalIncompatibleFromHttp(
                hubGen = genBefore,
                connection = initConn,
                expectedRoute = routeR21,
                startSocketGen = 12L,
                compat = persona.core.contracts.api.HubCompat.HubTooOld,
            )
            // P1-03(R21): Terminal HTTP incompatibility must immediately fence `isCurrentLiveConnection`!
            assertFalse(
                "P1-03(R21): isCurrentLiveConnection must return false once terminalHttpIncompatible is armed",
                ctrlRuntime.isCurrentLiveConnection(genBefore, initConn),
            )
            // Now recover to the EXACT SAME hub via reconnectHub():
            connCoord.liveRouteOverrideForTest = null
            connCoord.liveSocketGenerationOverrideForTest = null
            controller.reconnectHub()
            assertTrue("P1-02(R21): Local staged photo file must NOT be deleted across same-hub incompatibility recovery", stagedPhotoFile.exists())
            assertTrue("P1-02(R21): Deferred restore photo file must NOT be deleted across same-hub incompatibility recovery", deferredPhotoFile.exists())
            assertEquals(
                "P1-02(R21): Photo-only draft attachment must be preserved across same-hub incompatibility recovery",
                listOf("photo-staged-1"),
                controller.state.value.pendingPhotos[photoOnlySession]?.map { it.id },
            )
            assertEquals(
                "P1-02(R21): Restored NoReceipt text draft must be preserved across recovery",
                "Idempotent retry text",
                controller.state.value.drafts[retrySession],
            )
            // Retrying the restored NoReceipt message on the recovered hub MUST reuse the EXACT SAME clientMessageId!
            val recoveredGen = synchronized(ctrlRuntime.hubStorageLock) {
                ctrlRuntime.activeMessageTransport = fakeTransport
                ctrlRuntime.lifecycleGen
            }
            sentClientIds.clear()
            sendCoord.submitMessage(retrySession, rawText = "Idempotent retry text", expectedHubGen = recoveredGen)
            assertEquals(
                "P1-02(R21): Retrying a restored NoReceipt message after same-hub recovery must reuse original clientMessageId!",
                listOf(originalRetryClientId),
                sentClientIds,
            )
            // Clearing the occupying staged photo on `photoOnlySession` promotes the recovered deferred photo restore!
            controller.removePendingPhoto(photoOnlySession, stagedPhoto.id, expectedHubGen = recoveredGen)
            assertEquals(
                "P1-02(R21): Deferred failed photo restore must survive recovery and promote when composer frees!",
                listOf("photo-deferred-1"),
                controller.state.value.pendingPhotos[photoOnlySession]?.map { it.id },
            )
            // Destructive teardown (unpair / hub switch) MUST still delete photos and clear recovery state!
            synchronized(ctrlRuntime.hubStorageLock) { connCoord.teardownActiveHubLocked() }
            assertFalse("Unpair/teardown must still delete deferred local photo file", deferredPhotoFile.exists())
            assertTrue(controller.state.value.pendingPhotos.isEmpty())
            assertTrue(controller.state.value.drafts.isEmpty())
        } finally {
            stagedPhotoFile.delete()
            deferredPhotoFile.delete()
            synchronized(ctrlRuntime.hubStorageLock) { ctrlRuntime.activeLiveConnection?.close() }
            initConn.close()
            ctrlScope.cancel()
        }

        // 5. P2-03(R21), P2-04(R21), P2-05(R21) & P2-06(R21): Pre-open isolation check (0 opener calls),
        //    malformed percent-escape rejection, terminal-failure opener retirement, authoritative-only `listed`,
        //    64-entry presence budget, O(1) `nextConfirmedGoneExpiryByMachine`, and O(1) `firstConfirmedMachine`!
        assertNull("P2-04(R21): Malformed percent escape must be rejected before opening", SpatialPortPreviewModel.normalizePreviewPath("/bad%ZZpath"))
        assertNull("P2-04(R21): Trailing percent must be rejected before opening", SpatialPortPreviewModel.normalizePreviewPath("/bad%"))
        assertEquals("/ok%20path", SpatialPortPreviewModel.normalizePreviewPath("/ok%20path"))
        assertEquals("P2-06(R21): Presence cache bound must match strict 64-entry UI budget", 64, SpatialPortPreviewModel.PRESENCE_CACHE_MAX_ENTRIES)

        val openerCreated = AtomicInteger(0)
        val openerClosed = AtomicInteger(0)
        var openBehavior: (SpatialPortPreviewWire, Int, Boolean) -> String = { _, _, _ -> "http://127.0.0.1:45173/" }
        val receivedListedFlags = mutableListOf<Boolean>()
        val port21Coord = SpatialPortPreviewCoordinator(
            runtime = r21Runtime,
            state = r21State,
            ioDispatcher = ioDispatcher,
            demoStringsProvider = ::testDemoStrings,
            demoDefaultAppTitleProvider = { "Demo Local App" },
        ).apply {
            openerFactoryForTest = {
                openerCreated.incrementAndGet()
                object : SpatialPortPreviewWire {
                    override suspend fun open(machineId: String, port: Int, path: String, secure: Boolean, listed: Boolean): String {
                        receivedListedFlags += listed
                        return openBehavior(this, port, listed)
                    }
                    override suspend fun probe(machineId: String, port: Int): PortProbe = PortProbe(listening = true)
                    override fun close() {
                        openerClosed.incrementAndGet()
                    }
                }
            }
        }
        val confirmedM = testMachine("m-p21", name = "Dev21", online = true, trust = null)
        r21State.value = r21State.value.withMachinesIndexed(listOf(confirmedM)).copy(
            workspaceMode = WorkspaceMode.Live("https://hub-r21.example.test", "hub-r21", ConnectionState.Online),
            sessions = emptyList(),
        )
        // P2-03(R21): Unsupported WebView isolation fails BEFORE creating any opener or invoking HubPortOpener.open()!
        port21Coord.liveIsolationSupportedOverrideForTest = { false }
        port21Coord.openPortPreview("m-p21", 5173, expectedHubGen = 210L)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertEquals("P2-03(R21): Unsupported device must publish Unsupported immediately", SpatialPortPreviewErrorKind.Unsupported, r21State.value.portPreview.activePreview?.errorKind)
        assertEquals("P2-03(R21): Unsupported device must NEVER allocate a HubPortOpener", 0, openerCreated.get())
        assertTrue("P2-03(R21): Unsupported device must NEVER call open()", receivedListedFlags.isEmpty())

        // P2-05(R21): Stale `listed = true` when port 5173 is NOT in current `state.sessions` MUST dispatch `listed = false`!
        port21Coord.liveIsolationSupportedOverrideForTest = { true }
        openBehavior = { _, _, _ -> "https://evil.example/hijack" } // fails loopback validation -> P2-04(R21) retires opener!
        port21Coord.openPortPreview("m-p21", 5173, listed = true, expectedHubGen = 210L)
        ioDispatcher.scheduler.advanceUntilIdle()
        withTimeout(5_000L) { port21Coord.awaitPendingClosesForTest() }
        assertEquals("P2-05(R21): Stale caller listed=true must NOT override negative snapshot index", listOf(false), receivedListedFlags)
        assertEquals("P2-04(R21): Validation failure after open must retire & close the active opener", 1, openerClosed.get())
        assertEquals(SpatialPortPreviewErrorKind.Failed, r21State.value.portPreview.activePreview?.errorKind)

        // P2-04(R21): Terminal open failure (PortGone) ALSO retires opener AND populates O(1) `confirmedGoneExpiriesByMachine`!
        openBehavior = { _, p, _ -> throw PortGone(p) }
        port21Coord.openPortPreview("m-p21", 5173, expectedHubGen = 210L)
        ioDispatcher.scheduler.advanceUntilIdle()
        withTimeout(5_000L) { port21Coord.awaitPendingClosesForTest() }
        assertEquals("P2-04(R21): PortGone failure must retire & close the active opener", 2, openerClosed.get())
        assertTrue(
            "P2-06(R22): ConfirmedGone expiries must be precomputed per machine for O(1) Compose lookup",
            r21State.value.portPreview.confirmedGoneExpiriesByMachine["m-p21"].orEmpty().isNotEmpty(),
        )

        // P2-04(R21): Terminal WebView error (when unlisted / forcedRecheckAttempted) retires active opener!
        openBehavior = { _, _, _ -> "http://127.0.0.1:45173/" }
        port21Coord.openPortPreview("m-p21", 5173, expectedHubGen = 210L)
        ioDispatcher.scheduler.advanceUntilIdle()
        val tokWebErr = r21State.value.portPreview.activePreview!!.previewToken
        port21Coord.reportActivePreviewWebError(tokWebErr, "net::ERR_FAILED", expectedHubGen = 210L)
        withTimeout(5_000L) { port21Coord.awaitPendingClosesForTest() }
        assertEquals("P2-04(R21): Terminal WebView error must retire & close the active opener", 3, openerClosed.get())

        // P2-06(R21): O(1) `firstConfirmedMachine` resolves offline confirmed fallback without scanning `deduplicatedMachines`!
        val offlineConfirmed = testMachine("m-off-conf", name = "OfflineConfirmed", online = false, trust = null)
        val pendingOnly = testMachine("m-pend-only", name = "PendOnly", online = true, trust = "pending")
        val idxState = SpatialUiState().withMachinesIndexed(listOf(pendingOnly, offlineConfirmed))
        assertEquals("m-off-conf", idxState.firstConfirmedMachine?.id)
        assertEquals("m-off-conf", RemoteScreenTargets.machineForRequest(idxState, requestedId = null)?.id)

        // 6. P2-07(R21): Complete diagnostic redaction on `SpatialUiState`, `SpatialComputerPairingState`,
        //    `SpatialInlinePairingError`, `SpatialBlockingRemovalFailure`, AND URL stripping on hub errors!
        val sensitiveSession = Session(
            sessionId = "s-sec",
            machineId = "m-p21",
            title = "SecretSessionTitle",
            ports = listOf(ListeningPort(port = 5173, title = "SuperSecretPortTitle")),
        )
        val fullUiDump = SpatialUiState(
            sessions = listOf(sensitiveSession),
            drafts = mapOf(sensitiveSession.key to "TopSecretDraftBody"),
            computerPairing = SpatialComputerPairingState(
                nameDraft = "SecretComputerName",
                errorDetail = "SecretPairingErrDetail",
                inlineCardErrorByMachine = mapOf("m-1" to persona.spacepro.state.SpatialInlinePairingError(SpatialComputerPairingErrorKind.Failed, "SecretInlineErr")),
                blockingRemovalFailures = listOf(
                    persona.spacepro.state.SpatialBlockingRemovalFailure(1L, "m-1", "SecretBlockingName", SpatialComputerPairingErrorKind.Failed, "SecretBlockingErr"),
                ),
            ),
        ).toString()
        for (secret in listOf(
            "SuperSecretPortTitle",
            "SecretSessionTitle",
            "TopSecretDraftBody",
            "SecretComputerName",
            "SecretPairingErrDetail",
            "SecretInlineErr",
            "SecretBlockingName",
            "SecretBlockingErr",
        )) {
            assertFalse("P2-07(R21): SpatialUiState.toString() must redact `$secret`", fullUiDump.contains(secret))
        }
        val hubUrlErr = HubFailure(HubError.Server, status = 500, detail = "proxy failed https://secret-internal.example/cb?token=tok_xyz_999")
        val (_, redactedPortDetail) = SpatialPortPreviewModel.classifyOpenError(hubUrlErr)
        val (_, redactedPairDetail) = SpatialComputerPairingModel.classifyError(hubUrlErr)
        assertFalse("P2-07(R21): Hub preview error must strip embedded URLs", redactedPortDetail.orEmpty().contains("tok_xyz_999"))
        assertFalse("P2-07(R21): Hub pairing error must strip embedded URLs", redactedPairDetail.orEmpty().contains("tok_xyz_999"))

        // 7. P2-08(R21): Malformed port-probe JSON responses (`{}`, non-boolean `listening`, mismatched `port`)
        //    throw `HubFailure(HubError.Protocol)` and NEVER become authoritative negative (`listening=false`) observations!
        val probePayloads = java.util.concurrent.ConcurrentLinkedQueue<String>(
            listOf(
                "{}",
                """{"port":5173,"listening":"yes"}""",
                """{"port":9999,"listening":true}""",
                """{"port":5173,"listening":true,"title":"Real Vite"}""",
            ),
        )
        val probeSrv = java.net.ServerSocket(0, 8, java.net.InetAddress.getByName("127.0.0.1"))
        val wsHoldGate = java.util.concurrent.CountDownLatch(1)
        val probeSrvThread = Thread {
            try {
                while (!probeSrv.isClosed) {
                    val sock = try { probeSrv.accept() } catch (_: Throwable) { break }
                    Thread {
                        try {
                            sock.soTimeout = 5_000
                            val reader = sock.getInputStream().bufferedReader()
                            val reqLine = reader.readLine().orEmpty()
                            while (true) {
                                val h = reader.readLine()
                                if (h.isNullOrEmpty()) break
                            }
                            if (reqLine.contains("/api/v1/ws")) {
                                // Keep WS handshake pending until test finishes so `probeConn.route` stays pinned!
                                wsHoldGate.await(5, java.util.concurrent.TimeUnit.SECONDS)
                                return@Thread
                            }
                            val body = if (reqLine.contains("/api/v1/health")) {
                                """{"ok":true,"hub_id":"hub-probe"}"""
                            } else {
                                probePayloads.poll() ?: "{}"
                            }
                            val resp = "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: ${body.length}\r\nConnection: close\r\n\r\n$body"
                            sock.getOutputStream().write(resp.toByteArray(Charsets.UTF_8))
                            sock.getOutputStream().flush()
                        } catch (_: Throwable) {
                            // Ignore during teardown.
                        } finally {
                            val _ = runCatching { sock.close() }
                        }
                    }.apply { isDaemon = true; start() }
                }
            } catch (_: Throwable) {
                // Server closed.
            }
        }.apply { isDaemon = true; start() }
        val probeConn = OkHttpHubConnection(
            config = HubConnectionConfig(
                hubId = "hub-probe",
                fingerprint = null,
                token = "tok-probe",
                endpoints = listOf(Endpoint("http://127.0.0.1:${probeSrv.localPort}", "lan")),
                version = "test",
            ),
            initialNetwork = HubNetwork("wifi", available = true),
            connectOnCreation = false,
        )
        try {
            val probeWire = persona.spacepro.state.LiveSpatialPortProbeWire(probeConn)
            probeConn.reconnect()
            withTimeout(5_000L) {
                probeConn.route.first { it != null }
            }
            repeat(3) { idx ->
                val err = runCatching { probeWire.probe("m-p21", 5173) }.exceptionOrNull()
                assertTrue(
                    "P2-08(R21): Malformed probe payload #$idx must fail as HubFailure(HubError.Protocol), got $err",
                    (err as? HubFailure)?.kind == HubError.Protocol,
                )
            }
            // Valid 4th payload succeeds cleanly:
            val validProbe = probeWire.probe("m-p21", 5173)
            assertTrue(validProbe.listening)
            assertEquals("Real Vite", validProbe.title)
        } finally {
            wsHoldGate.countDown()
            probeConn.close()
            val _ = runCatching { probeSrv.close() }
            probeSrvThread.join(2_000L)
        }

        r21Scope.cancel()
    }

    @Test
    fun demoPortPreviewOpensAndProbesWithoutNetwork() {
        val runtime = SpatialHubRuntime()
        val state = MutableStateFlow(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Demo,
                machines = listOf(testMachine("demo-mac", name = "Mac Studio", online = true)),
                sessions = listOf(
                    Session(
                        sessionId = "s-1",
                        machineId = "demo-mac",
                        title = "Demo Agent",
                        ports = listOf(ListeningPort(port = 5173, title = "Spatial Dashboard")),
                    ),
                ),
            ),
        )
        val coordinator = SpatialPortPreviewCoordinator(
            runtime = runtime,
            state = state,
            demoStringsProvider = ::testDemoStrings,
            demoDefaultAppTitleProvider = { "Demo Local App" },
        )

        coordinator.updateCustomPortDraft("demo-mac", "3000abc")
        assertEquals("3000", state.value.portPreview.customPortDraftByMachine["demo-mac"])
        coordinator.updateCustomPathDraft("demo-mac", "/preview")
        coordinator.probeCustomPort("demo-mac")
        assertTrue(state.value.portPreview.probeFeedbackByMachine["demo-mac"]?.listening == true)
        assertEquals("Demo Local App", state.value.portPreview.probeFeedbackByMachine["demo-mac"]?.title)

        coordinator.openCustomPort("demo-mac")
        val active = state.value.portPreview.activePreview
        assertNotNull(active)
        assertTrue(active!!.isDemoPreview)
        assertEquals(3000, active.remotePort)
        assertEquals("/preview", active.path)
        assertTrue(active.demoHtml!!.contains("http://localhost:3000/preview"))
        assertTrue(state.value.portPreview.focusRequestSeq > 0L)

        // Invalid custom port and path show validation errors.
        coordinator.updateCustomPortDraft("demo-mac", "99999")
        coordinator.openCustomPort("demo-mac")
        assertEquals(SpatialPortPreviewErrorKind.InvalidPort, state.value.portPreview.customErrorByMachine["demo-mac"])

        coordinator.updateCustomPortDraft("demo-mac", "3000")
        coordinator.updateCustomPathDraft("demo-mac", "//evil.test/x")
        coordinator.openCustomPort("demo-mac")
        assertEquals(SpatialPortPreviewErrorKind.InvalidPath, state.value.portPreview.customErrorByMachine["demo-mac"])

        val oldToken = active.previewToken
        coordinator.reloadActivePreview()
        assertEquals(1, state.value.portPreview.activePreview?.reloadNonce)
        assertEquals(oldToken, state.value.portPreview.activePreview?.previewToken)

        coordinator.closeActivePreview()
        assertNull(state.value.portPreview.activePreview)
        assertNotEquals(0L, state.value.portPreview.focusRequestSeq)
    }

    @Test
    fun round22ComposerRecoveryDegradationOpenerContinuityAndBudgetInvariants() = runBlocking {
        // 1. P1-01(R22), P1-02(R22), P2-01(R22) & P2-02(R22): Same-pairing incompatibility recovery:
        //    - Transfers ownership of Staging/Uploading photos before old-scope cancellation (files preserved, resumed, never stuck busy).
        //    - Normalizes Capturing to retryable Failed (never stuck busy).
        //    - Emits ZERO intermediate empty composer states to StateFlow collectors.
        //    - Flushes dictation-blocked deferred restores immediately upon recovery.
        //    - Preserves unresolved in-flight message+photo submissions with exact original clientMsgId AND reconciles late receipts!
        val ctrlScope = CoroutineScope(SupervisorJob() + Dispatchers.Unconfined)
        val controller = SpatialAppController(ctrlScope)
        val ctrlRuntime = controller.runtimeForTest()
        val connCoord = controller.connectionCoordinatorForTest()
        val sendCoord = controller.messageSendCoordinatorForTest()
        val photoCoord = controller.photoCoordinatorForTest()
        val routeR22 = HubRoute(Endpoint("https://hub-r22.example.test"), Health(ok = true, hubId = "hub-r22"))
        val initConn = OkHttpHubConnection(
            config = HubConnectionConfig(
                hubId = "hub-r22",
                fingerprint = null,
                token = "tok-r22",
                endpoints = listOf(Endpoint("https://hub-r22.example.test")),
                version = "test",
                deviceId = "dev-r22",
            ),
            initialNetwork = HubNetwork(id = "test"),
            connectOnCreation = false,
        )
        val captureFile = java.io.File.createTempFile("r22-capture-", ".jpg").apply { writeText("raw-capture") }
        val uploadingFile = java.io.File.createTempFile("r22-uploading-", ".jpg").apply { writeText("staged-upload") }
        val deferredPhotoFile = java.io.File.createTempFile("r22-deferred-", ".jpg").apply { writeText("deferred-bytes") }
        val inFlightPhotoFile = java.io.File.createTempFile("r22-inflight-", ".jpg").apply { writeText("inflight-bytes") }
        val stagedOutputFile = java.io.File(captureFile.parentFile, "upload-${captureFile.nameWithoutExtension}.jpg")
        val stagerCalls = java.util.concurrent.atomic.AtomicInteger(0)
        val firstStageEntered = CompletableDeferred<Unit>()
        val firstStageBlock = CompletableDeferred<Unit>()
        val inFlightSendEntered = CompletableDeferred<Unit>()
        val inFlightSendBlock = CompletableDeferred<Unit>()
        val sentMsgIds = mutableListOf<String>()
        try {
            val sA = persona.core.contracts.SessionKey("m-r22", "s-a")
            val sB = persona.core.contracts.SessionKey("m-r22", "s-b")
            val sC = persona.core.contracts.SessionKey("m-r22", "s-c")
            val fakeTransport = object : persona.core.contracts.api.MessageTransport {
                override val readyToSend: kotlinx.coroutines.flow.StateFlow<Boolean> = MutableStateFlow(true)
                override val supportsClientOps: Boolean = true
                override suspend fun send(request: persona.core.contracts.api.MessageRequest): persona.core.contracts.api.MessageTransportResult {
                    sentMsgIds.add(request.clientMessageId)
                    if (request.session == sC && sentMsgIds.size == 1) {
                        inFlightSendEntered.complete(Unit)
                        inFlightSendBlock.await()
                    }
                    return persona.core.contracts.api.MessageTransportResult.Accepted
                }
            }
            val fakeComposer = object : persona.core.contracts.api.ChatComposerService {
                override val deliveries: kotlinx.coroutines.flow.StateFlow<Map<String, persona.core.contracts.api.ComposerDelivery>> =
                    MutableStateFlow(emptyMap())
                override suspend fun upload(session: persona.core.contracts.SessionKey, name: String, file: java.io.File): String =
                    "/remote/$name"
                override suspend fun upload(
                    session: persona.core.contracts.SessionKey,
                    name: String,
                    file: java.io.File,
                    destination: String,
                ): String = "/remote/$name"
                override suspend fun interrupt(session: persona.core.contracts.SessionKey) = Unit
                override suspend fun retryRefused(
                    clientMessageId: String,
                    clearDraft: Boolean,
                ): persona.core.contracts.api.ComposerDelivery = error("unused")
            }
            photoCoord.photoStager = { src, _ ->
                val callNum = stagerCalls.incrementAndGet()
                if (callNum == 1) {
                    firstStageEntered.complete(Unit)
                    firstStageBlock.await()
                }
                stagedOutputFile.apply { writeText("staged-from-${src.name}") }
            }
            val oldHubScope = persona.core.contracts.HubScope("hub-r22", "old-22")
            synchronized(ctrlRuntime.hubStorageLock) {
                ctrlRuntime.lifecycleGen = 220L
                ctrlRuntime.createHubCoroutineScopeLocked(ctrlScope)
                ctrlRuntime.activeLiveConnection = initConn
                ctrlRuntime.activeHubScope = oldHubScope
                ctrlRuntime.activeMessageTransport = fakeTransport
                ctrlRuntime.activeComposerService = fakeComposer
                ctrlRuntime.activeHubId = "hub-r22"
                ctrlRuntime.activeHubUrl = "https://hub-r22.example.test"
                ctrlRuntime.activeToken = "tok-r22"
                ctrlRuntime.activeDeviceId = "dev-r22"
            }
            val observedDraftsA = java.util.Collections.synchronizedList(mutableListOf<String?>())
            val collectorJob = ctrlScope.launch {
                controller.state.collect { st ->
                    observedDraftsA.add(st.drafts[sA])
                }
            }
            val uploadingPhoto = persona.spacepro.photo.PendingPhoto(
                id = "p-uploading-r22",
                localPath = uploadingFile.absolutePath,
                name = "uploading.jpg",
                state = persona.spacepro.photo.PhotoState.Uploading,
            )
            val capturingPhoto = persona.spacepro.photo.PendingPhoto(
                id = "p-capturing-r22",
                localPath = "",
                name = "capturing.jpg",
                state = persona.spacepro.photo.PhotoState.Capturing,
            )
            val deferredPhoto = persona.spacepro.photo.PendingPhoto(
                id = "p-deferred-r22",
                localPath = deferredPhotoFile.absolutePath,
                name = "deferred.jpg",
                state = persona.spacepro.photo.PhotoState.Ready("/remote/deferred.jpg"),
            )
            val inFlightPhoto = persona.spacepro.photo.PendingPhoto(
                id = "p-inflight-r22",
                localPath = inFlightPhotoFile.absolutePath,
                name = "inflight.jpg",
                state = persona.spacepro.photo.PhotoState.Ready("/remote/inflight.jpg"),
            )
            val stagingPhotoId = photoCoord.beginPhotoCapture(sA, expectedHubGen = 220L)!!
            // Seed sA draft + uploading/capturing tiles, sB dictation-blocked deferred restore, and sC ready photo:
            controller.setLiveStateForTest(220L) { st ->
                st.copy(
                    workspaceMode = WorkspaceMode.Live("https://hub-r22.example.test", "hub-r22", ConnectionState.Online),
                    drafts = mapOf(sA to "Keep my draft", sC to "In-flight order"),
                    activeDictationSessionKey = sB,
                    pendingPhotos = mapOf(
                        sA to (st.pendingPhotos[sA].orEmpty() + uploadingPhoto + capturingPhoto),
                        sC to listOf(inFlightPhoto),
                    ),
                )
            }
            synchronized(ctrlRuntime.hubStorageLock) {
                val defField = SpatialMessageSendCoordinator::class.java.getDeclaredField("deferredRestores").apply { isAccessible = true }
                @Suppress("UNCHECKED_CAST")
                val defMap = defField.get(sendCoord) as MutableMap<persona.core.contracts.SessionKey, ArrayDeque<SpatialMessageSendCoordinator.DeferredUnsentRestore>>
                defMap[sB] = ArrayDeque(
                    listOf(
                        SpatialMessageSendCoordinator.DeferredUnsentRestore(
                            clientMessageId = "cmsg-dict-b",
                            composedText = "Dictation blocked msg",
                            words = "Dictation blocked msg",
                            photos = listOf(deferredPhoto),
                            reusableRetryOpId = true,
                        ),
                    ),
                )
            }
            // Start Staging on old scope (suspends inside photoStager):
            photoCoord.onPhotoCaptured(sA, stagingPhotoId, captureFile)
            withTimeout(5_000L) { firstStageEntered.await() }
            // Submit sC message+photo so it is genuinely in-flight on old scope:
            assertEquals(
                SpatialAppController.SubmitResult.Sent,
                sendCoord.submitMessage(sC, "In-flight order", withComposer = true, expectedHubGen = 220L),
            )
            withTimeout(5_000L) { inFlightSendEntered.await() }
            assertEquals("sC draft clears while in-flight", "", controller.state.value.drafts[sC])
            val origInFlightMsgId = sentMsgIds.single()

            observedDraftsA.clear()
            connCoord.liveRouteOverrideForTest = { routeR22 }
            connCoord.liveSocketGenerationOverrideForTest = { 1L }
            connCoord.recordTerminalIncompatibleFromHttp(
                hubGen = 220L,
                connection = initConn,
                expectedRoute = routeR22,
                startSocketGen = 1L,
                compat = persona.core.contracts.api.HubCompat.HubTooOld,
            )
            connCoord.liveRouteOverrideForTest = null
            connCoord.liveSocketGenerationOverrideForTest = null
            connCoord.reconnectHub()
            collectorJob.cancel()

            // P2-01(R22): ZERO intermediate empty draft observed for sA across teardown + reconnect!
            assertTrue(
                "P2-01(R22): Recovery must NEVER emit an intermediate empty composer state, saw=$observedDraftsA",
                observedDraftsA.all { it == "Keep my draft" },
            )
            assertEquals("Keep my draft", controller.state.value.drafts[sA])
            // P1-01(R22): Files survived old-scope cancellation, Staging resumed on new scope, Capturing normalized (not stuck busy)!
            assertTrue("P1-01(R22): Staged capture must survive old-scope cancellation", captureFile.exists() || stagedOutputFile.exists())
            assertTrue("P1-01(R22): Uploading file must survive old-scope cancellation", uploadingFile.exists())
            assertTrue("P1-01(R22): Staging must resume on replacement scope (stagerCalls >= 2)", stagerCalls.get() >= 2)
            val recoveredPhotosA = controller.state.value.pendingPhotos[sA].orEmpty()
            val recoveredCapturing = recoveredPhotosA.first { it.id == capturingPhoto.id }
            assertFalse("P1-01(R22): Capturing tile must NOT stay stuck busy after recovery", recoveredCapturing.busy)
            assertTrue(
                "P1-01(R22): Capturing tile must normalize to retryable Failed",
                (recoveredCapturing.state as? persona.spacepro.photo.PhotoState.Failed)?.retryable == true,
            )
            // P2-02(R22): Dictation-blocked deferred restore on sB promoted immediately into composer!
            assertEquals("Dictation blocked msg", controller.state.value.drafts[sB])
            assertTrue(deferredPhotoFile.exists())
            assertEquals(listOf(deferredPhoto.id), controller.state.value.pendingPhotos[sB].orEmpty().map { it.id })
            // P1-02(R22): In-flight submission on sC recovered with exact text + photo file + original clientMessageId!
            assertEquals("In-flight order", controller.state.value.drafts[sC])
            assertTrue("P1-02(R22): In-flight photo file must NOT be deleted on same-pairing recovery", inFlightPhotoFile.exists())
            assertEquals(listOf(inFlightPhoto.id), controller.state.value.pendingPhotos[sC].orEmpty().map { it.id })
            // Reconciling a late delivery receipt for the recovered in-flight submission clears it cleanly before retry:
            synchronized(ctrlRuntime.hubStorageLock) {
                sendCoord.onMessageDeliveredOrKeptLocked(sC, origInFlightMsgId)
            }
            assertEquals("", controller.state.value.drafts[sC])
            assertTrue(controller.state.value.pendingPhotos[sC].isNullOrEmpty())
        } finally {
            firstStageBlock.complete(Unit)
            inFlightSendBlock.complete(Unit)
            synchronized(ctrlRuntime.hubStorageLock) {
                connCoord.teardownActiveHubLocked()
            }
            ctrlScope.cancel()
            initConn.close()
            captureFile.delete()
            stagedOutputFile.delete()
            uploadingFile.delete()
            deferredPhotoFile.delete()
            inFlightPhotoFile.delete()
        }

        // 2. P1-03(R22), P1-05(R22), P2-03(R22) & P2-07(R22):
        //    - Dispatched Add AND Relink completing WHILE STILL in temporary Connecting deliver their codes!
        //    - Monotonic TargetContinuitySnapshot retains established hostname/OS across partial null rosters!
        //    - Inline decision on replacement computer NEVER overrides invalidated panel's Unavailable stage!
        //    - Opening Add/Confirm panel on 1,000-machine roster touches ONLY pending machines (O(pending))!
        val ioDispatcher = StandardTestDispatcher()
        val r22Scope = CoroutineScope(SupervisorJob() + ioDispatcher)
        val r22Runtime = SpatialHubRuntime()
        val r22State = MutableStateFlow(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("https://hub-r22.example.test", "hub-r22", ConnectionState.Online),
                hubFeatures = setOf(MachinesAddFeature, MachineTrustFeature),
            ),
        )
        synchronized(r22Runtime.hubStorageLock) {
            r22Runtime.lifecycleGen = 221L
            r22Runtime.createHubCoroutineScopeLocked(r22Scope)
        }
        val r22Wire = FakePairingWire()
        val r22Pairing = SpatialComputerPairingCoordinator(
            runtime = r22Runtime,
            state = r22State,
            ioDispatcher = ioDispatcher,
        ).apply {
            wireOverride = r22Wire
            autoLoopEnabled = false
            clock = { 2_000_000L }
        }
        // 2a. Dispatched Add completes WHILE STILL ConnectionState.Connecting:
        val addEntered = CompletableDeferred<Unit>()
        val addGate = CompletableDeferred<Unit>()
        r22Wire.addHandler = { name, _, _ ->
            addEntered.complete(Unit)
            addGate.await()
            ComputerCode(machine = "add-conn-22", name = name, pairUrl = "https://hub-r22.example.test/pair/add-conn-22", expiresAt = 9_000_000L, trust = "pending", added = true)
        }
        r22Pairing.openAddPanel(expectedHubGen = 221L)
        ioDispatcher.scheduler.advanceUntilIdle()
        r22Pairing.updateNameDraft("AddDuringPing", expectedHubGen = 221L)
        r22Pairing.submitAdd(r22State.value.computerPairing.sessionToken, expectedHubGen = 221L)
        ioDispatcher.scheduler.runCurrent()
        withTimeout(5_000L) { addEntered.await() }
        synchronized(r22Runtime.hubStorageLock) {
            r22State.value = r22State.value.copy(
                workspaceMode = WorkspaceMode.Live("https://hub-r22.example.test", "hub-r22", ConnectionState.Connecting),
            )
            r22Pairing.onConnectionStateChangedLocked(221L, ConnectionState.Connecting)
        }
        // Complete wire response WHILE STILL Connecting (do NOT restore Online first!):
        addGate.complete(Unit)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertEquals(
            "P1-03(R22): Dispatched Add completing while still Connecting on same socket/route/epoch must deliver code",
            "https://hub-r22.example.test/pair/add-conn-22",
            r22State.value.computerPairing.code?.pairUrl,
        )
        // Restore Online and verify dispatched Relink ALSO delivers its replacement code while still Connecting:
        val relinkTarget = Machine(
            id = "relink-22",
            name = "RelinkBox",
            kind = "link",
            online = false,
            trust = "pending",
            errorCode = "never_connected",
            lastSeen = null,
            hostname = "relink-a.local",
            os = "darwin",
        )
        synchronized(r22Runtime.hubStorageLock) {
            r22State.value = r22State.value.copy(
                workspaceMode = WorkspaceMode.Live("https://hub-r22.example.test", "hub-r22", ConnectionState.Online),
            ).withMachinesIndexed(listOf(relinkTarget))
            val apply = r22Pairing.prepareMachinesReconcileLocked(listOf(relinkTarget), sourceSocketGen = 1L)
            r22State.value = apply(r22State.value)
        }
        r22Pairing.openConfirmPanel("relink-22", expectedHubGen = 221L)
        val relinkEntered = CompletableDeferred<Unit>()
        val relinkGate = CompletableDeferred<Unit>()
        r22Wire.againHandler = { mid ->
            relinkEntered.complete(Unit)
            relinkGate.await()
            ComputerCode(machine = mid, name = "RelinkBox", pairUrl = "https://hub-r22.example.test/pair/relink-new", expiresAt = 9_500_000L, trust = "pending", added = false)
        }
        r22Pairing.requestNewLink(
            expectedMachineId = "relink-22",
            expectedSessionToken = r22State.value.computerPairing.sessionToken,
            expectedHubGen = 221L,
            expectedIncarnation = r22State.value.computerPairing.panelTargetIncarnation,
        )
        ioDispatcher.scheduler.runCurrent()
        withTimeout(5_000L) { relinkEntered.await() }
        synchronized(r22Runtime.hubStorageLock) {
            r22State.value = r22State.value.copy(
                workspaceMode = WorkspaceMode.Live("https://hub-r22.example.test", "hub-r22", ConnectionState.Connecting),
            )
            r22Pairing.onConnectionStateChangedLocked(221L, ConnectionState.Connecting)
        }
        relinkGate.complete(Unit)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertEquals(
            "P1-03(R22): Dispatched Relink completing while still Connecting must deliver replacement code",
            "https://hub-r22.example.test/pair/relink-new",
            r22State.value.computerPairing.code?.pairUrl,
        )
        r22Pairing.closePanel(expectedHubGen = 221L)

        // 2b. P1-05(R22) & P2-03(R22): Monotonic continuity retains established hostname/OS across partial null
        //     roster updates, rotates incarnation + invalidates panel on later divergence, AND inline decision
        //     on the replacement computer NEVER overrides the invalidated panel's Unavailable stage!
        val monoA = Machine(
            id = "m-mono",
            name = "MonoBox",
            kind = "link",
            online = true,
            trust = "pending",
            hostname = "host-alpha.local",
            os = "darwin",
        )
        val monoPartialNull = monoA.copy(hostname = null, os = null)
        val monoB = monoA.copy(hostname = "host-beta.local", os = "linux")
        synchronized(r22Runtime.hubStorageLock) {
            r22State.value = r22State.value.copy(
                workspaceMode = WorkspaceMode.Live("https://hub-r22.example.test", "hub-r22", ConnectionState.Online),
            ).withMachinesIndexed(listOf(monoA))
            r22State.value = r22Pairing.prepareMachinesReconcileLocked(listOf(monoA), sourceSocketGen = 1L)(r22State.value)
        }
        r22Pairing.openConfirmPanel("m-mono", expectedHubGen = 221L)
        val tokenA = r22State.value.computerPairing.panelTargetIncarnation!!
        // Partial null roster must preserve continuity & established metadata:
        synchronized(r22Runtime.hubStorageLock) {
            r22State.value = r22State.value.withMachinesIndexed(listOf(monoPartialNull))
            r22State.value = r22Pairing.prepareMachinesReconcileLocked(listOf(monoPartialNull), sourceSocketGen = 1L)(r22State.value)
        }
        assertEquals(tokenA, r22State.value.computerPairing.pendingIncarnationById["m-mono"])
        assertFalse(r22State.value.computerPairing.panelContinuityLost)
        // Later divergent hostname/OS must rotate incarnation & mark panelContinuityLost:
        synchronized(r22Runtime.hubStorageLock) {
            r22State.value = r22State.value.withMachinesIndexed(listOf(monoB))
            r22State.value = r22Pairing.prepareMachinesReconcileLocked(listOf(monoB), sourceSocketGen = 1L)(r22State.value)
        }
        val tokenB = r22State.value.computerPairing.pendingIncarnationById["m-mono"]!!
        assertNotEquals("P1-05(R22): Divergent hostname/OS after null intermediate must rotate incarnation token", tokenA, tokenB)
        assertTrue("P1-05(R22): Panel continuity must be marked lost", r22State.value.computerPairing.panelContinuityLost)
        // P2-03(R22): Inline Confirm on replacement computer B must NOT overwrite invalidated panel A's Unavailable stage!
        r22Wire.confirmHandler = { _ -> }
        r22Pairing.answerInlinePending("m-mono", confirm = true, expectedHubGen = 221L, expectedIncarnation = tokenB)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertNull("P2-03(R22): Foreign-incarnation inline decision must NOT write outcome into invalidated panel", r22State.value.computerPairing.outcome)
        assertEquals(
            "P2-03(R22): Invalidated panel stage must remain Unavailable",
            SpatialComputerPairingStage.Unavailable,
            SpatialComputerPairingModel.stageForResolvedMachine(r22State.value.computerPairing, r22State.value.machineById["m-mono"]),
        )
        r22Pairing.closePanel(expectedHubGen = 221L)

        // 2c. P2-07(R22): Panel entry on a 1,000-machine roster with 1 pending machine reuses O(pending) index!
        val bigRoster = (1..1000).map { idx ->
            testMachine("m-conf-$idx", name = "Confirmed $idx", online = true, trust = null)
        } + testMachine("m-pend-big", name = "SinglePending", online = true, trust = "pending")
        val bigHolder = persona.spacepro.state.SpatialMachineIndexHolder.of(bigRoster)
        synchronized(r22Runtime.hubStorageLock) {
            r22State.value = r22State.value.withMachinesIndexed(bigRoster, bigHolder)
            r22State.value = r22Pairing.prepareMachinesReconcileLocked(bigRoster, sourceSocketGen = 1L, prebuiltIndex = bigHolder)(r22State.value)
        }
        val mapBeforeOpen = r22State.value.computerPairing.pendingIncarnationById
        assertEquals(1, mapBeforeOpen.size)
        r22Pairing.openConfirmPanel("m-pend-big", expectedHubGen = 221L)
        assertSame(
            "P2-07(R22): Unchanged pending incarnation map must be reused without rebuilding across panel entry",
            mapBeforeOpen,
            r22State.value.computerPairing.pendingIncarnationById,
        )
        r22Pairing.closePanel(expectedHubGen = 221L)

        // 3. P2-04(R22): Demo same-name reuse with OS switch + simulated join keeps panel Confirm actionable!
        val demoRuntime = SpatialHubRuntime()
        val demoState = MutableStateFlow(SpatialUiState(workspaceMode = WorkspaceMode.Demo))
        synchronized(demoRuntime.hubStorageLock) {
            demoRuntime.lifecycleGen = 222L
            demoRuntime.createHubCoroutineScopeLocked(r22Scope)
        }
        val demoPairing = SpatialComputerPairingCoordinator(
            runtime = demoRuntime,
            state = demoState,
            ioDispatcher = ioDispatcher,
        ).apply {
            autoLoopEnabled = false
            clock = { 3_000_000L }
        }
        demoPairing.openAddPanel(expectedHubGen = 222L)
        demoPairing.setOs(ComputerOs.Mac, expectedHubGen = 222L)
        demoPairing.updateNameDraft("DemoMac", expectedHubGen = 222L)
        demoPairing.submitAdd(demoState.value.computerPairing.sessionToken, expectedHubGen = 222L)
        val demoCreatedId = demoState.value.computerPairing.code!!.machine
        demoPairing.closePanel(expectedHubGen = 222L)
        // Reopen Add, reuse same name, switch install-instruction OS to Windows, then simulate join:
        demoPairing.openAddPanel(expectedHubGen = 222L)
        demoPairing.setOs(ComputerOs.Windows, expectedHubGen = 222L)
        demoPairing.updateNameDraft("DemoMac", expectedHubGen = 222L)
        demoPairing.submitAdd(demoState.value.computerPairing.sessionToken, expectedHubGen = 222L)
        demoPairing.simulateDemoComputerJoined(expectedHubGen = 222L)
        assertFalse("P2-04(R22): Demo reuse + OS switch + simulated join must NOT lose panel continuity", demoState.value.computerPairing.panelContinuityLost)
        assertEquals(
            demoState.value.computerPairing.pendingIncarnationById[demoCreatedId],
            demoState.value.computerPairing.panelTargetIncarnation,
        )
        demoPairing.answerPanel(
            confirm = true,
            expectedMachineId = demoCreatedId,
            expectedSessionToken = demoState.value.computerPairing.sessionToken,
            expectedHubGen = 222L,
            expectedIncarnation = demoState.value.computerPairing.panelTargetIncarnation,
        )
        assertEquals(
            "P2-04(R22): Panel Confirm after Demo reuse + OS switch + join must succeed!",
            SpatialComputerPairOutcome.Confirmed,
            demoState.value.computerPairing.outcome,
        )

        // 4. P1-04(R22), P2-06(R22) & P2-09(R22):
        //    - Unrelated failed port probe on Machine B MUST NOT retire Machine A's active preview opener!
        //    - Multiple confirmedGone ports on same machine produce ALL sorted deadlines in `confirmedGoneExpiriesByMachine`!
        //    - Active probe & feedback registries stay strictly bounded `<= 64`, with single feedback probe per machine!
        var fakeClockMs = 4_000_000L
        val portOpenerClosed = java.util.concurrent.atomic.AtomicInteger(0)
        val probeBlockers = java.util.concurrent.ConcurrentHashMap<String, CompletableDeferred<PortProbe>>()
        val portMachines = (1..80).map { i -> testMachine("m-port-$i", name = "Host $i", online = true, trust = null) }
        val portState = MutableStateFlow(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("https://hub-r22.example.test", "hub-r22", ConnectionState.Online),
            ).withMachinesIndexed(portMachines),
        )
        val portRuntime = SpatialHubRuntime()
        synchronized(portRuntime.hubStorageLock) {
            portRuntime.lifecycleGen = 223L
            portRuntime.createHubCoroutineScopeLocked(r22Scope)
        }
        var openFn: suspend (String, Int, String) -> String = { _, _, _ -> "http://127.0.0.1:45173/" }
        var probeFn: suspend (String, Int) -> PortProbe = { mid, p ->
            probeBlockers["$mid:$p"]?.await() ?: throw HubFailure(HubError.Timeout, retryable = true)
        }
        val portCoord = SpatialPortPreviewCoordinator(
            runtime = portRuntime,
            state = portState,
            ioDispatcher = ioDispatcher,
            demoStringsProvider = ::testDemoStrings,
            demoDefaultAppTitleProvider = { "Demo" },
        ).apply {
            clock = { fakeClockMs }
            liveIsolationSupportedOverrideForTest = { true }
            closeDispatcherForTest = { c -> c.close() }
            openerFactoryForTest = {
                object : SpatialPortPreviewWire {
                    override suspend fun open(machineId: String, port: Int, path: String, secure: Boolean, listed: Boolean): String =
                        openFn(machineId, port, path)
                    override suspend fun probe(machineId: String, port: Int): PortProbe =
                        probeFn(machineId, port)
                    override fun close() {
                        portOpenerClosed.incrementAndGet()
                    }
                }
            }
        }
        // Open Machine 1 port 5173:
        portCoord.openPortPreview("m-port-1", 5173, expectedHubGen = 223L)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertEquals("http://127.0.0.1:45173/", portState.value.portPreview.activePreview?.localUrl)
        assertEquals(0, portOpenerClosed.get())
        // Probe Machine 2 port 8000 which FAILS with Timeout:
        portCoord.probePort("m-port-2", 8000, force = true, recordMachineFeedback = true, expectedHubGen = 223L)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertEquals(
            "P1-04(R22): Unrelated failed port probe on Machine B must NEVER retire Machine A's active opener!",
            0,
            portOpenerClosed.get(),
        )
        assertEquals("http://127.0.0.1:45173/", portState.value.portPreview.activePreview?.localUrl)

        // P2-06(R22): Two confirmedGone ports 10s apart on m-port-3 produce BOTH sorted expiry deadlines!
        openFn = { _, p, _ -> throw PortGone(p) }
        fakeClockMs = 5_000_000L
        portCoord.openPortPreview("m-port-3", 5173, expectedHubGen = 223L)
        ioDispatcher.scheduler.advanceUntilIdle()
        fakeClockMs = 5_010_000L
        portCoord.openPortPreview("m-port-3", 8080, expectedHubGen = 223L)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertEquals(
            "P2-06(R22): All future confirmedGone deadlines for a machine must be scheduled in ascending order",
            listOf(5_030_000L, 5_040_000L),
            portState.value.portPreview.confirmedGoneExpiriesByMachine["m-port-3"],
        )

        // P2-09(R22): Starting 75 concurrent suspended probes caps active probes & probingKeys strictly at <= 64,
        // and a second feedback probe on the same machine supersedes the first!
        val fb1 = CompletableDeferred<PortProbe>()
        val fb2 = CompletableDeferred<PortProbe>()
        probeBlockers["m-port-4:3001"] = fb1
        probeBlockers["m-port-4:3002"] = fb2
        portCoord.probePort("m-port-4", 3001, force = true, recordMachineFeedback = true, expectedHubGen = 223L)
        portCoord.probePort("m-port-4", 3002, force = true, recordMachineFeedback = true, expectedHubGen = 223L)
        assertFalse(
            "P2-09(R22): Second feedback probe on same machine must supersede first",
            "m-port-4:3001" in portState.value.portPreview.probingKeys,
        )
        assertTrue("m-port-4:3002" in portState.value.portPreview.probingKeys)
        for (i in 5..80) {
            probeBlockers["m-port-$i:4000"] = CompletableDeferred()
            portCoord.probePort("m-port-$i", 4000, force = true, recordMachineFeedback = true, expectedHubGen = 223L)
        }
        assertTrue("P2-09(R22): activeProbeCount must stay <= 64", portCoord.activeProbeCountForTest() <= 64)
        assertTrue("P2-09(R22): probingKeys must stay <= 64", portState.value.portPreview.probingKeys.size <= 64)
        assertTrue("P2-09(R22): feedbackSeqCount must stay <= 64", portCoord.feedbackSeqCountForTest() <= 64)
        synchronized(portRuntime.hubStorageLock) {
            portCoord.takeCloseableForTeardownLocked()?.close()
        }

        // 5. P2-05(R22): Port-probe JSON decoder rejects quoted primitives and non-primitive fields as HubError.Protocol!
        val probePayloads22 = java.util.concurrent.ConcurrentLinkedQueue<String>(
            listOf(
                """{"port":"5173","listening":false}""",
                """{"port":5173,"listening":"false"}""",
                """{"port":[5173],"listening":true}""",
                """{"port":5173,"listening":true,"title":{"nested":1}}""",
                """{"port":5173,"listening":false,"title":null}""",
            ),
        )
        val probeSrv22 = java.net.ServerSocket(0, 8, java.net.InetAddress.getByName("127.0.0.1"))
        val wsGate22 = java.util.concurrent.CountDownLatch(1)
        val srvThread22 = Thread {
            try {
                while (!probeSrv22.isClosed) {
                    val sock = try { probeSrv22.accept() } catch (_: Throwable) { break }
                    Thread {
                        try {
                            sock.soTimeout = 5_000
                            val reader = sock.getInputStream().bufferedReader()
                            val reqLine = reader.readLine().orEmpty()
                            while (true) {
                                val h = reader.readLine()
                                if (h.isNullOrEmpty()) break
                            }
                            if (reqLine.contains("/api/v1/ws")) {
                                wsGate22.await(5, java.util.concurrent.TimeUnit.SECONDS)
                                return@Thread
                            }
                            val body = if (reqLine.contains("/api/v1/health")) {
                                """{"ok":true,"hub_id":"hub-probe-22"}"""
                            } else {
                                probePayloads22.poll() ?: "{}"
                            }
                            val resp = "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: ${body.length}\r\nConnection: close\r\n\r\n$body"
                            sock.getOutputStream().write(resp.toByteArray(Charsets.UTF_8))
                            sock.getOutputStream().flush()
                        } catch (_: Throwable) {
                            // Teardown.
                        } finally {
                            val _ = runCatching { sock.close() }
                        }
                    }.apply { isDaemon = true; start() }
                }
            } catch (_: Throwable) {
                // Closed.
            }
        }.apply { isDaemon = true; start() }
        val probeConn22 = OkHttpHubConnection(
            config = HubConnectionConfig(
                hubId = "hub-probe-22",
                fingerprint = null,
                token = "tok-probe-22",
                endpoints = listOf(Endpoint("http://127.0.0.1:${probeSrv22.localPort}", "lan")),
                version = "test",
            ),
            initialNetwork = HubNetwork("wifi", available = true),
            connectOnCreation = false,
        )
        try {
            val probeWire22 = persona.spacepro.state.LiveSpatialPortProbeWire(probeConn22)
            probeConn22.reconnect()
            withTimeout(5_000L) { probeConn22.route.first { it != null } }
            repeat(4) { idx ->
                val err = runCatching { probeWire22.probe("m-port-1", 5173) }.exceptionOrNull()
                assertTrue(
                    "P2-05(R22): Quoted/non-primitive payload #$idx must throw HubFailure(HubError.Protocol), got $err",
                    (err as? HubFailure)?.kind == HubError.Protocol,
                )
            }
            val cleanFalse = probeWire22.probe("m-port-1", 5173)
            assertFalse(cleanFalse.listening)
            assertNull(cleanFalse.title)
        } finally {
            wsGate22.countDown()
            probeConn22.close()
            val _ = runCatching { probeSrv22.close() }
            srvThread22.join(2_000L)
        }

        // 6. P2-10(R22) & P2-11(R22): Nested data-class redaction AND escape-normalized URL removal!
        val codeDump = SpatialComputerPairingCode(
            machine = "m-secret",
            name = "MyPrivateWorkstation",
            pairUrl = "https://hub.example/pair/tok-secret",
            expiresAtMs = 9_999_999L,
        ).toString()
        assertFalse("P2-10(R22): PairingCode.toString() must redact computer name", codeDump.contains("MyPrivateWorkstation"))
        val validNameDump = SpatialComputerNameValidation.Valid("SecretHostName").toString()
        assertFalse("P2-10(R22): NameValidation.Valid.toString() must redact raw name", validNameDump.contains("SecretHostName"))
        val deferredDump = SpatialMessageSendCoordinator.DeferredUnsentRestore(
            clientMessageId = "c-1",
            composedText = "SecretComposedText",
            words = "SecretUserWords",
            photos = listOf(
                persona.spacepro.photo.PendingPhoto("p1", "/private/secret-path.jpg", "secret-name.jpg", persona.spacepro.photo.PhotoState.Ready("/remote/secret.jpg")),
            ),
        ).toString()
        assertFalse("P2-10(R22): DeferredUnsentRestore.toString() must redact composedText", deferredDump.contains("SecretComposedText"))
        assertFalse("P2-10(R22): DeferredUnsentRestore.toString() must redact words", deferredDump.contains("SecretUserWords"))
        assertFalse("P2-10(R22): DeferredUnsentRestore.toString() must redact photo paths", deferredDump.contains("secret-path"))

        val escapedSlashUrl = SpatialPortPreviewModel.sanitizeWebErrorDetail(
            """upstream failed at https:\/\/secret.example\/cb?token=leak_123""",
        ).orEmpty()
        assertFalse("P2-11(R22): Escaped-slash URL must be stripped", escapedSlashUrl.contains("secret.example"))
        assertFalse("P2-11(R22): Escaped-slash query token must be stripped", escapedSlashUrl.contains("leak_123"))
        val escapedUnicodeUrl = SpatialPortPreviewModel.sanitizeWebErrorDetail(
            """redirect to \u0068ttps://hidden-host.example/admin""",
        ).orEmpty()
        assertFalse("P2-11(R22): Unicode-escaped URL must be stripped", escapedUnicodeUrl.contains("hidden-host.example"))

        // 7. P2-08(R22): Oversized (> 64) SessionsEvent builds discovered-ports index OFF-LOCK and attaches cleanly!
        val bigSessions = (1..80).map { i ->
            Session(
                sessionId = "s-big-$i",
                machineId = "m-big",
                title = "Agent $i",
                ports = if (i == 80) listOf(ListeningPort(port = 5173, title = "Vite 80")) else emptyList(),
            )
        }
        val dispRuntime = SpatialHubRuntime()
        val dispState = MutableStateFlow(SpatialUiState())
        val dispatcher = persona.spacepro.state.SpatialServerEventDispatcher(
            runtime = dispRuntime,
            state = dispState,
            defaultScope = r22Scope,
            onApplyTerminalEvent = { _, _ -> },
            onApplyTerminalControlEvent = { _, _ -> },
            onEventStreamHello = { _, _ -> },
            onEventStreamPong = { _, _ -> },
            onEnsureTerminalPreview = { _, _, _ -> },
            onRefreshLiveSnapshot = { _, _, _, _, _, _, _, _ -> },
            onRefreshHubParity = { _, _, _ -> },
            onActiveAssistantChanged = {},
            onSavedPromptsEvent = { _, _ -> },
            onStarredMessagesEvent = { _, _ -> },
            onHubUpdateEvent = { _, _, _ -> },
            onReconcileSessionsLocked = { _, _, _ -> emptyList() },
            onVisibilityChanged = {},
            onLiveSessionActivity = {},
            onMessageDeliveredOrKeptLocked = { _, _ -> },
            onFindPromotedStubTerminalsLocked = { emptyList() },
            onCloseSubwindowIfInspecting = { _, _ -> },
            onCancelItemsAutoRetryLocked = {},
            onReconcileEchoedItemsLocked = { _, _ -> },
            onUpdatePendingInteraction = { _, _, _, _, _, _, _ -> },
        )
        dispatcher.applyServerEventForTest(persona.core.contracts.SessionsEvent(machineId = "m-big", sessions = bigSessions))
        assertNotNull(
            "P2-08(R22): Oversized SessionsEvent must attach off-lock built discoveredPortsHolder",
            dispState.value.peekListedPortMapForMachine("m-big"),
        )
        assertEquals("Vite 80", dispState.value.peekListedPortMapForMachine("m-big")?.get(5173))

        r22Scope.cancel()
    }

    @Test
    fun round23IncarnationDecisionsDeleteConsentPhotoSerializationProbeOwnershipAndRedaction() = runBlocking {
        val ioDispatcher = StandardTestDispatcher()
        val r23Scope = CoroutineScope(SupervisorJob() + ioDispatcher)

        // 1. P1-01(R23), P2-01(R23) & P2-02(R23):
        //    - Queued Confirm started during a partial-null roster MUST retain A's enriched hostname/os
        //      and incarnation token so replacement B (divergent hostname/os) can NEVER be confirmed!
        //    - Confirmed replacement B sharing A's ID after disappearance MUST still trigger panelContinuityLost!
        //    - Same-name Add returning a different manager than the pre-move stale roster defers binding
        //      until the authoritative post-move roster arrives instead of invalidating the new code's panel!
        val r23Runtime = SpatialHubRuntime()
        val r23State = MutableStateFlow(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("https://hub-r23.example.test", "hub-r23", ConnectionState.Online),
                hubFeatures = setOf(MachinesAddFeature, MachineTrustFeature),
            ),
        )
        synchronized(r23Runtime.hubStorageLock) {
            r23Runtime.lifecycleGen = 230L
            r23Runtime.createHubCoroutineScopeLocked(r23Scope)
        }
        val r23Wire = FakePairingWire()
        val r23Pairing = SpatialComputerPairingCoordinator(
            runtime = r23Runtime,
            state = r23State,
            ioDispatcher = ioDispatcher,
        ).apply {
            wireOverride = r23Wire
            autoLoopEnabled = false
            clock = { 10_000_000L }
        }
        val partialA = Machine(id = "m-part", name = "Box", kind = "link", online = true, hostname = "alpha.local", os = "darwin", trust = "pending")
        val partialNull = partialA.copy(hostname = null, os = null)
        val replB = partialA.copy(hostname = "beta.local", os = "linux")
        synchronized(r23Runtime.hubStorageLock) {
            r23State.value = r23State.value.withMachinesIndexed(listOf(partialA))
            r23State.value = r23Pairing.prepareMachinesReconcileLocked(listOf(partialA), sourceSocketGen = 1L)(r23State.value)
            r23State.value = r23State.value.withMachinesIndexed(listOf(partialNull))
            r23State.value = r23Pairing.prepareMachinesReconcileLocked(listOf(partialNull), sourceSocketGen = 1L)(r23State.value)
        }
        val tokPartA = r23State.value.computerPairing.pendingIncarnationById["m-part"]!!
        // Enqueue Confirm WHILE partial-null row is current, then replace with B before dispatch runs!
        r23Pairing.answerInlinePending("m-part", confirm = true, expectedHubGen = 230L, expectedIncarnation = tokPartA)
        synchronized(r23Runtime.hubStorageLock) {
            r23State.value = r23State.value.withMachinesIndexed(listOf(replB))
            r23State.value = r23Pairing.prepareMachinesReconcileLocked(listOf(replB), sourceSocketGen = 1L)(r23State.value)
        }
        ioDispatcher.scheduler.advanceUntilIdle()
        assertTrue(
            "P1-01(R23): Queued Confirm enqueued during partial-null roster must NOT confirm replacement B",
            r23Wire.confirmCalls.isEmpty(),
        )

        // P2-01(R23): Open panel bound to A, then replace A with ALREADY-CONFIRMED B (different hostname):
        val confReplB = partialA.copy(hostname = "other-confirmed.local", os = "linux", trust = null)
        synchronized(r23Runtime.hubStorageLock) {
            r23State.value = r23State.value.withMachinesIndexed(listOf(partialA))
            r23State.value = r23Pairing.prepareMachinesReconcileLocked(listOf(partialA), sourceSocketGen = 1L)(r23State.value)
        }
        r23Pairing.openConfirmPanel("m-part", expectedHubGen = 230L)
        synchronized(r23Runtime.hubStorageLock) {
            r23State.value = r23State.value.withMachinesIndexed(listOf(confReplB))
            r23State.value = r23Pairing.prepareMachinesReconcileLocked(listOf(confReplB), sourceSocketGen = 1L)(r23State.value)
        }
        assertTrue(
            "P2-01(R23): Confirmed replacement B with divergent identity must mark open panel continuity lost",
            r23State.value.computerPairing.panelContinuityLost,
        )
        assertEquals(
            SpatialComputerPairingStage.Unavailable,
            SpatialComputerPairingModel.stageForResolvedMachine(r23State.value.computerPairing, confReplB),
        )
        r23Pairing.closePanel(expectedHubGen = 230L)

        // P2-02(R23): Same-name Add moves pending computer from mgr-old to mgr-new; stale pre-move roster
        // must NOT invalidate the newly issued code's panel, and post-move roster binds cleanly!
        val preMove = Machine(
            id = "m-move",
            name = "MoveBox",
            kind = "link",
            online = false,
            trust = "pending",
            errorCode = "never_connected",
            manager = "mgr-old",
        )
        val postMove = preMove.copy(manager = "mgr-new")
        r23Wire.rosterHandler = {
            persona.core.contracts.api.ManagerRoster(
                defaultId = "mgr-new",
                managers = listOf(
                    persona.core.contracts.api.HubManager(id = "mgr-old", name = "Old", online = true, isDefault = false),
                    persona.core.contracts.api.HubManager(id = "mgr-new", name = "New", online = true, isDefault = true),
                ),
            )
        }
        r23Wire.addHandler = { name, _, mgr ->
            ComputerCode(
                machine = "m-move",
                name = name,
                pairUrl = "https://hub-r23.example.test/pair/moved",
                expiresAt = 20_000_000L,
                trust = "pending",
                added = false,
                manager = mgr,
            )
        }
        synchronized(r23Runtime.hubStorageLock) {
            r23State.value = r23State.value.withMachinesIndexed(listOf(preMove))
            r23State.value = r23Pairing.prepareMachinesReconcileLocked(listOf(preMove), sourceSocketGen = 1L)(r23State.value)
        }
        r23Pairing.openAddPanel(expectedHubGen = 230L)
        ioDispatcher.scheduler.advanceUntilIdle()
        r23Pairing.selectManager("mgr-new", expectedHubGen = 230L)
        r23Pairing.updateNameDraft("MoveBox", expectedHubGen = 230L)
        r23Pairing.submitAdd(r23State.value.computerPairing.sessionToken, expectedHubGen = 230L)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertEquals("m-move", r23State.value.computerPairing.code?.machine)
        assertFalse(r23State.value.computerPairing.panelContinuityLost)
        assertNull(r23State.value.computerPairing.panelTargetIncarnation)
        // Stale pre-move roster still reporting mgr-old must NOT lose continuity:
        synchronized(r23Runtime.hubStorageLock) {
            r23State.value = r23Pairing.prepareMachinesReconcileLocked(listOf(preMove), sourceSocketGen = 1L)(r23State.value)
        }
        assertFalse("P2-02(R23): Pre-move stale roster must not invalidate moved code panel", r23State.value.computerPairing.panelContinuityLost)
        // Authoritative post-move roster reporting mgr-new binds cleanly:
        synchronized(r23Runtime.hubStorageLock) {
            r23State.value = r23State.value.withMachinesIndexed(listOf(postMove))
            r23State.value = r23Pairing.prepareMachinesReconcileLocked(listOf(postMove), sourceSocketGen = 1L)(r23State.value)
        }
        assertFalse(r23State.value.computerPairing.panelContinuityLost)
        assertEquals(
            r23State.value.computerPairing.pendingIncarnationById["m-move"],
            r23State.value.computerPairing.panelTargetIncarnation,
        )
        r23Pairing.closePanel(expectedHubGen = 230L)

        // 2. P1-02(R23): Machine-management DELETE consent is invalidated when pending incarnation rotates!
        val removedIds = java.util.Collections.synchronizedList(mutableListOf<String>())
        val mgmtWire = object : SpatialMachineManagementWire {
            override suspend fun remove(machineId: String): persona.core.contracts.api.MachineRemoveResult {
                removedIds += machineId
                return persona.core.contracts.api.MachineRemoveResult(restartRequired = false)
            }
            override suspend fun rename(machineId: String, name: String): String = name
            override suspend fun reconnect(machineId: String) = Unit
            override suspend fun deploy(machineId: String) = Unit
            override suspend fun herdr(machineId: String) = throw UnsupportedOperationException()
            override suspend fun startHerdr(machineId: String) = throw UnsupportedOperationException()
            override suspend fun gatewayQuotas() = throw UnsupportedOperationException()
            override suspend fun launchers(machineId: String) = throw UnsupportedOperationException()
            override suspend fun launcherQuota(machineId: String, name: String, refresh: Boolean) = throw UnsupportedOperationException()
        }
        val mgmtState = MutableStateFlow(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("https://hub-r23.example.test", "hub-r23", ConnectionState.Online),
                hubFeatures = setOf(SpatialMachineManagementModel.FEATURE_MACHINE_REMOVE),
            ).withMachinesIndexed(listOf(partialA)),
        )
        val mgmtLock = Any()
        var curInc = 101L
        val mgmtCoord = SpatialMachineManagementCoordinator(
            hubStorageLock = mgmtLock,
            state = mgmtState,
            defaultScope = r23Scope,
            currentGenLocked = { 231L },
            activeScopeLocked = { r23Scope },
            activeLiveConnectionLocked = { null },
            activeDemoHubLocked = { null },
            liveConnectionStateLocked = { ConnectionState.Online },
            liveServerFeaturesLocked = { setOf(SpatialMachineManagementModel.FEATURE_MACHINE_REMOVE) },
            ioDispatcher = ioDispatcher,
            pendingIncarnationForMachineLocked = { if (it == "m-part") curInc else null },
        ).apply {
            wireOverride = mgmtWire
            liveSocketGenerationOverrideForTest = { 7L }
        }
        synchronized(mgmtLock) {
            mgmtCoord.markSocketReadyLocked(231L, null, 7L)
            val delta = mgmtCoord.prepareMachinesReconcileLocked(231L, mgmtState.value, listOf(partialA), sourceSocketGen = 7L)
            mgmtState.value = mgmtCoord.applyMachinesReconcileDelta(mgmtState.value, delta)
        }
        mgmtCoord.openRemoveConfirm("m-part", expectedManagerOwner = null, expectedHubGen = 231L)
        val rmPrompt = mgmtState.value.machineManagement.removePrompt!!
        assertEquals(101L, rmPrompt.pendingIncarnation)
        // Rotate pending incarnation with same ID/displayName/manager/pending:
        curInc = 202L
        val rotatedSameName = partialA.copy(hostname = "gamma.local", os = "windows")
        synchronized(mgmtLock) {
            mgmtState.value = mgmtState.value.withMachinesIndexed(listOf(rotatedSameName))
            val delta = mgmtCoord.prepareMachinesReconcileLocked(231L, mgmtState.value, listOf(rotatedSameName), sourceSocketGen = 7L)
            mgmtState.value = mgmtCoord.applyMachinesReconcileDelta(mgmtState.value, delta)
        }
        assertNull("P1-02(R23): DELETE prompt must be invalidated when pending incarnation rotates", mgmtState.value.machineManagement.removePrompt)
        mgmtCoord.confirmRemove("m-part", rmPrompt.confirmToken, expectedHubGen = 231L)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertTrue("P1-02(R23): Rotated incarnation must never receive stale DELETE", removedIds.isEmpty())

        // 3. P1-03(R23) & P2-04(R23): Staging serialization + missing upload file retryable CaptureFailed!
        val photoScope = CoroutineScope(SupervisorJob() + Dispatchers.Unconfined)
        val photoState = MutableStateFlow(SpatialUiState())
        val photoLock = Any()
        var photoGen = 1L
        var activePhotoHub: persona.core.contracts.HubScope? = persona.core.contracts.HubScope("h", "1")
        val concurrentWriters = java.util.concurrent.atomic.AtomicInteger(0)
        val maxConcurrentWriters = java.util.concurrent.atomic.AtomicInteger(0)
        val stage1In = CompletableDeferred<Unit>()
        val stage1Hold = CompletableDeferred<Unit>()
        val stageCalls = java.util.concurrent.atomic.AtomicInteger(0)
        val capFile23 = java.io.File.createTempFile("r23-cap-", ".jpg").apply { writeText("raw") }
        val stagedOut23 = java.io.File(capFile23.parentFile, "upload-${capFile23.nameWithoutExtension}.jpg")
        val photoCoord23 = persona.spacepro.state.SpatialPhotoCoordinator(
            state = photoState,
            defaultScope = photoScope,
            activeScopeProvider = { photoScope },
            activeHubScopeProvider = { activePhotoHub },
            activeComposerProvider = { null },
            activeImageLimitsProvider = { persona.core.contracts.ImageLimitsTable.Standard },
            hubStorageLock = photoLock,
            currentGenLocked = { photoGen },
        ).apply {
            photoStager = { _, _ ->
                val cur = concurrentWriters.incrementAndGet()
                maxConcurrentWriters.accumulateAndGet(cur, ::maxOf)
                val n = stageCalls.incrementAndGet()
                try {
                    if (n == 1) {
                        stage1In.complete(Unit)
                        stage1Hold.await()
                    }
                    stagedOut23.apply { writeText("done-$n") }
                } finally {
                    concurrentWriters.decrementAndGet()
                }
            }
        }
        try {
            val sKey23 = persona.core.contracts.SessionKey("m", "s")
            val missingUpload = persona.spacepro.photo.PendingPhoto(
                id = "p-missing",
                localPath = "/nonexistent/r23-missing.jpg",
                name = "missing.jpg",
                state = persona.spacepro.photo.PhotoState.Uploading,
            )
            val recoveryMissing = synchronized(photoLock) {
                photoCoord23.preparePhotoRecoveryLocked(mapOf(sKey23 to listOf(missingUpload)))
            }
            val normalizedMissing = recoveryMissing.normalizedPendingPhotos[sKey23]!!.single()
            assertEquals("P2-04(R23): Missing upload file must clear path", "", normalizedMissing.localPath)
            assertEquals(
                "P2-04(R23): Missing upload file must normalize to CaptureFailed so Retry reopens camera",
                persona.spacepro.photo.PhotoState.Failed(persona.spacepro.photo.PhotoFailure.CaptureFailed, retryable = true),
                normalizedMissing.state,
            )

            // Verify staging job serialization across same-pairing recovery:
            photoState.value = photoState.value.copy(
                pendingPhotos = mapOf(
                    sKey23 to listOf(
                        persona.spacepro.photo.PendingPhoto("p-ser", "", "ser.jpg", persona.spacepro.photo.PhotoState.Capturing),
                    ),
                ),
            )
            photoCoord23.onPhotoCaptured(sKey23, "p-ser", capFile23)
            withTimeout(5_000L) { stage1In.await() }
            synchronized(photoLock) {
                photoCoord23.markPhotosTransferredLocked(1L, setOf("p-ser"))
                photoGen = 2L
                val nextHub = persona.core.contracts.HubScope("h", "2")
                activePhotoHub = nextHub
                val rec = photoCoord23.preparePhotoRecoveryLocked(photoState.value.pendingPhotos)
                photoCoord23.resumeRecoveredPhotosLocked(rec, nextHub, photoScope)
            }
            stage1Hold.complete(Unit)
            assertEquals("P1-03(R23): Recovered stager MUST wait for predecessor — zero concurrent JPEG writers", 1, maxConcurrentWriters.get())
        } finally {
            stage1Hold.complete(Unit)
            photoScope.cancel()
            capFile23.delete()
            stagedOut23.delete()
        }

        // 4. P2-05(R23), P2-07(R23) & P2-12(R23):
        //    - Obsolete probe cleanup must NOT unregister a newer feedback probe on the same key!
        //    - Overflowing 6-digit port and 513-char path are REJECTED (never silently truncated)!
        //    - `persona:\/\/link?...` and `persona://pair/...` are stripped by `sanitizeWebErrorDetail`!
        assertEquals("123456", SpatialPortPreviewModel.sanitizePortDigits("123456789"))
        assertNull("P2-07(R23): 6-digit port must fail validation instead of truncating to 5 digits", SpatialPortPreviewModel.parsePort(SpatialPortPreviewModel.sanitizePortDigits("123456")))
        val longPath = "/" + "a".repeat(SpatialPortPreviewModel.MAX_PATH_LENGTH + 5)
        val cappedPath = longPath.take(SpatialPortPreviewModel.MAX_PATH_LENGTH + 1)
        assertNull("P2-07(R23): Overlong path must fail validation instead of truncating", SpatialPortPreviewModel.normalizePreviewPath(cappedPath))

        val strippedPersonaLink = SpatialPortPreviewModel.sanitizeWebErrorDetail(
            """bad redirect persona:\/\/link?machine=private-workstation&token=secret_tok""",
        ).orEmpty()
        assertFalse("P2-12(R23): persona://link URI must be stripped", strippedPersonaLink.contains("private-workstation"))
        assertFalse("P2-12(R23): persona://link token must be stripped", strippedPersonaLink.contains("secret_tok"))

        val p23Runtime = SpatialHubRuntime()
        val p23State = MutableStateFlow(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("https://hub-r23.example.test", "hub-r23", ConnectionState.Online),
            ).withMachinesIndexed(listOf(testMachine("m-own", name = "Own", online = true, trust = null))),
        )
        synchronized(p23Runtime.hubStorageLock) {
            p23Runtime.lifecycleGen = 232L
            p23Runtime.createHubCoroutineScopeLocked(r23Scope)
        }
        val probeGates = java.util.concurrent.ConcurrentHashMap<Int, CompletableDeferred<PortProbe>>()
        val p23Coord = SpatialPortPreviewCoordinator(
            runtime = p23Runtime,
            state = p23State,
            ioDispatcher = ioDispatcher,
        ).apply {
            openerFactoryForTest = {
                object : SpatialPortPreviewWire {
                    override suspend fun open(machineId: String, port: Int, path: String, secure: Boolean, listed: Boolean): String = "http://127.0.0.1:45173/"
                    override suspend fun probe(machineId: String, port: Int): PortProbe =
                        probeGates.getOrPut(port) { CompletableDeferred() }.await()
                    override fun close() = Unit
                }
            }
        }
        p23Coord.probePort("m-own", 3001, force = true, recordMachineFeedback = true, expectedHubGen = 232L)
        p23Coord.probePort("m-own", 3002, force = true, recordMachineFeedback = true, expectedHubGen = 232L)
        // Restart feedback probe on 3001, then let 3002's cleanup finish via advance:
        p23Coord.probePort("m-own", 3001, force = true, recordMachineFeedback = true, expectedHubGen = 232L)
        p23Coord.probePort("m-own", 3003, force = true, recordMachineFeedback = true, expectedHubGen = 232L)
        assertEquals(setOf("m-own:3003"), p23State.value.portPreview.probingKeys)
        synchronized(p23Runtime.hubStorageLock) {
            p23Coord.takeCloseableForTeardownLocked()?.close()
        }

        // 5. P2-11(R23): Summary-only `toString()` on newly added internal carriers!
        val rosterProjDump = persona.spacepro.state.SpatialManagerRosterProjection.of(
            persona.core.contracts.api.ManagerRoster(
                defaultId = "mgr-secret",
                managers = listOf(persona.core.contracts.api.HubManager(id = "mgr-secret", name = "SecretManagerName")),
            ),
        ).toString()
        assertFalse("P2-11(R23): SpatialManagerRosterProjection.toString() must redact names", rosterProjDump.contains("SecretManagerName"))
        val snapDump = persona.spacepro.state.SpatialConnectionCoordinator.SnapshotReconcileResult(
            newlySelectedAssistant = null,
            departedSubscriptions = null,
            reviewerChanged = false,
            nextReviewerKey = null,
            sessionsToSubscribe = emptyList(),
            terminalsToResubscribe = emptyList(),
            deferredPortsSessions = listOf(Session(sessionId = "s-sec", machineId = "m-sec", title = "SecretSessionRowTitle")),
        ).toString()
        assertFalse("P2-11(R23): SnapshotReconcileResult.toString() must redact deferred session titles", snapDump.contains("SecretSessionRowTitle"))
        val rmPromptDump = persona.spacepro.state.SpatialMachineRemovePrompt(
            machineId = "m-sec",
            displayName = "SecretRemoveDisplayName",
            confirmToken = 1L,
            errorDetail = "SecretRemoveErr",
        ).toString()
        assertFalse("P2-11(R23): SpatialMachineRemovePrompt.toString() must redact displayName", rmPromptDump.contains("SecretRemoveDisplayName"))
        assertFalse("P2-11(R23): SpatialMachineRemovePrompt.toString() must redact errorDetail", rmPromptDump.contains("SecretRemoveErr"))

        r23Scope.cancel()
    }

    @Test
    fun round24RecoveryDeferralOwnershipContinuityPathAndRedaction() = runBlocking {
        val ioDispatcher = StandardTestDispatcher()
        val r24Scope = CoroutineScope(SupervisorJob() + Dispatchers.Unconfined)

        // 1. P1-02(R24): Cancelled staging predecessor finishing JPEG work after recovery starts
        //    must STILL be joined off-lock and hand off its completed staged JPEG cleanly!
        val photoLock = Any()
        val sKey24 = persona.core.contracts.SessionKey("m-p24", "s-p24")
        val capFile24 = java.io.File.createTempFile("spacepro-r24-cap-", ".jpg")
        val stagedOut24 = java.io.File.createTempFile("spacepro-r24-out-", ".jpg")
        capFile24.writeBytes(byteArrayOf(1, 2, 3))
        val stageStarted = CompletableDeferred<Unit>()
        val allowFinishStage = CompletableDeferred<Unit>()
        val photoState = MutableStateFlow(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("https://hub-r24.example.test", "hub-r24", ConnectionState.Online),
                pendingPhotos = mapOf(
                    sKey24 to listOf(
                        persona.spacepro.photo.PendingPhoto(
                            id = "p-cancel-handoff",
                            localPath = capFile24.absolutePath,
                            name = "p-cancel-handoff.jpg",
                            state = persona.spacepro.photo.PhotoState.Capturing,
                        ),
                    ),
                ),
            ),
        )
        var photoGen = 1L
        var activePhotoHub: persona.core.contracts.HubScope? = persona.core.contracts.HubScope("h", "1")
        val uploadedPaths = java.util.Collections.synchronizedList(ArrayList<String>())
        val uploadDone = CompletableDeferred<Unit>()
        val fakeComposer = object : persona.core.contracts.api.ChatComposerService {
            override val deliveries = MutableStateFlow<Map<String, persona.core.contracts.api.ComposerDelivery>>(emptyMap())
            override suspend fun upload(session: persona.core.contracts.SessionKey, name: String, file: java.io.File): String {
                uploadedPaths.add(file.absolutePath)
                uploadDone.complete(Unit)
                return "att-24"
            }
            override suspend fun interrupt(session: persona.core.contracts.SessionKey) = Unit
            override suspend fun retryRefused(clientMessageId: String, clearDraft: Boolean): persona.core.contracts.api.ComposerDelivery =
                error("unused")
        }
        val oldHubJob = SupervisorJob()
        val oldHubScope = CoroutineScope(oldHubJob + Dispatchers.Default)
        val newHubScope = CoroutineScope(SupervisorJob() + Dispatchers.Default)
        var currentActiveScope: CoroutineScope = oldHubScope
        val photoCoord24 = persona.spacepro.state.SpatialPhotoCoordinator(
            state = photoState,
            defaultScope = r24Scope,
            activeScopeProvider = { currentActiveScope },
            activeHubScopeProvider = { activePhotoHub },
            activeComposerProvider = { fakeComposer },
            activeImageLimitsProvider = { persona.core.contracts.ImageLimitsTable.Standard },
            hubStorageLock = photoLock,
            currentGenLocked = { photoGen },
        )
        val stagerCalls = java.util.concurrent.atomic.AtomicInteger(0)
        photoCoord24.photoStager = { src, _ ->
            stagerCalls.incrementAndGet()
            stageStarted.complete(Unit)
            // Non-cancellable wait simulating synchronous JPEG write completing AFTER hubJob.cancel()!
            kotlinx.coroutines.withContext(kotlinx.coroutines.NonCancellable) {
                allowFinishStage.await()
            }
            src.delete()
            stagedOut24.writeBytes(byteArrayOf(9, 8, 7, 6))
            stagedOut24
        }
        try {
            photoCoord24.onPhotoCaptured(sKey24, "p-cancel-handoff", capFile24)
            withTimeout(5_000L) { stageStarted.await() }
            synchronized(photoLock) {
                photoCoord24.markPhotosTransferredLocked(1L, setOf("p-cancel-handoff"))
                oldHubJob.cancel()
                photoGen = 2L
                val nextHub = persona.core.contracts.HubScope("h", "2")
                activePhotoHub = nextHub
                currentActiveScope = newHubScope
                val rec = photoCoord24.preparePhotoRecoveryLocked(photoState.value.pendingPhotos)
                assertEquals(
                    "P1-02(R24): Recovery MUST schedule join-handoff even when predecessor job is cancelled",
                    1,
                    rec.stagingToResume.size,
                )
                photoCoord24.resumeRecoveredPhotosLocked(rec, nextHub, newHubScope)
            }
            allowFinishStage.complete(Unit)
            withTimeout(5_000L) { uploadDone.await() }
            assertEquals("P1-02(R24): Completed JPEG must be handed off without restaging", 1, stagerCalls.get())
            assertEquals(listOf(stagedOut24.absolutePath), uploadedPaths.toList())
        } finally {
            allowFinishStage.complete(Unit)
            oldHubJob.cancel()
            newHubScope.cancel()
            capFile24.delete()
            stagedOut24.delete()
        }

        // 2. P2-01(R24): Manager-transition deferral excludes stale pre-move owner row across
        //    resolveMachineIndexed AND tickOnce() so `seenInList` and `joinedOnline` stay clean!
        val deferState = SpatialComputerPairingState(
            panelOpen = true,
            mode = persona.spacepro.state.SpatialComputerPairingMode.Add,
            code = SpatialComputerPairingCode(
                machine = "m-move",
                name = "Moved Box",
                pairUrl = "https://hub.example.test/pair/move",
                expiresAtMs = 999_999L,
                manager = "mgr-new",
            ),
            panelPendingExpectedManager = "mgr-new",
            panelPendingPreMoveManager = "mgr-old",
        )
        val staleOldOwner = testMachine("m-move", name = "Moved Box", online = true, trust = "pending", manager = "mgr-old")
        val movedNewOwner = testMachine("m-move", name = "Moved Box", online = true, trust = "pending", manager = "mgr-new")
        assertNull(
            "P2-01(R24): Stale pre-move owner row must be hidden during manager-transition deferral",
            SpatialComputerPairingModel.resolveMachineIndexed(deferState, mapOf("m-move" to staleOldOwner)),
        )
        assertEquals(
            movedNewOwner,
            SpatialComputerPairingModel.resolveMachineIndexed(deferState, mapOf("m-move" to movedNewOwner)),
        )
        val rtDefer = SpatialHubRuntime()
        val stDefer = MutableStateFlow(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Demo,
                computerPairing = deferState,
            ).withMachinesIndexed(listOf(staleOldOwner)),
        )
        val cpDefer = SpatialComputerPairingCoordinator(rtDefer, stDefer, ioDispatcher = ioDispatcher).apply {
            autoLoopEnabled = false
        }
        cpDefer.tickOnce()
        assertFalse("P2-01(R24): tickOnce must NOT mark stale pre-move row as seen", stDefer.value.computerPairing.seenInList)
        assertFalse("P2-01(R24): tickOnce must NOT mark stale pre-move row as joined", stDefer.value.computerPairing.joinedOnline)

        // 3. P2-03(R24) & P2-04(R24): Oversized Demo decision revalidates incarnation continuity and
        //    oversized Demo simulated join cannot resurrect a removed machine!
        val bigDemoMachines = (1..70).map { i ->
            testMachine("m-big-$i", name = "Big $i", online = true, trust = null, hostname = "big-$i.local")
        } + testMachine("m-big-target", name = "Target A", online = true, trust = "pending", hostname = "target-a.local")
        val rtBig = SpatialHubRuntime()
        val stBig = MutableStateFlow(
            SpatialUiState(workspaceMode = WorkspaceMode.Demo).withMachinesIndexed(bigDemoMachines),
        )
        synchronized(rtBig.hubStorageLock) {
            rtBig.lifecycleGen = 240L
            rtBig.hubCoroutineScope = r24Scope
        }
        val cpBig = SpatialComputerPairingCoordinator(rtBig, stBig, ioDispatcher = ioDispatcher).apply {
            autoLoopEnabled = false
        }
        cpBig.openConfirmPanel("m-big-target", expectedHubGen = 240L)
        val tokenA = stBig.value.computerPairing.pendingIncarnationById["m-big-target"]
        assertNotNull(tokenA)
        cpBig.answerInlinePending("m-big-target", confirm = true, expectedHubGen = 240L, expectedIncarnation = tokenA)
        // Swap target identity under the same ID BEFORE the queued oversized worker runs!
        val replacementB = testMachine("m-big-target", name = "Replacement B", online = true, trust = "pending", hostname = "target-b.local")
        val swappedList = bigDemoMachines.dropLast(1) + replacementB
        synchronized(rtBig.hubStorageLock) {
            val apply = cpBig.prepareMachinesReconcileLocked(swappedList)
            stBig.value = apply(stBig.value.withMachinesIndexed(swappedList))
        }
        ioDispatcher.scheduler.advanceUntilIdle()
        cpBig.awaitActiveJobsForTest()
        assertTrue(
            "P2-03(R24): Oversized Demo decision must abort when pending target identity changes before commit",
            stBig.value.machineById["m-big-target"]?.pending == true &&
                stBig.value.machineById["m-big-target"]?.name == "Replacement B",
        )
        // P2-04(R24): Simulate join on oversized Demo roster, then remove externally before worker commits!
        cpBig.openAddPanel(expectedHubGen = 240L)
        cpBig.updateNameDraft("Ghost Demo", expectedHubGen = 240L)
        cpBig.submitAdd(expectedSessionToken = stBig.value.computerPairing.sessionToken, expectedHubGen = 240L)
        val ghostId = stBig.value.computerPairing.code!!.machine
        cpBig.simulateDemoComputerJoined(expectedHubGen = 240L)
        synchronized(rtBig.hubStorageLock) {
            cpBig.onExternalMachineRemovedLocked(ghostId)
            val withoutGhost = stBig.value.machines.filterNot { it.id == ghostId }
            val apply = cpBig.prepareMachinesReconcileLocked(withoutGhost)
            stBig.value = apply(stBig.value.withMachinesIndexed(withoutGhost))
        }
        ioDispatcher.scheduler.advanceUntilIdle()
        cpBig.awaitActiveJobsForTest()
        assertNull(
            "P2-04(R24): Delayed oversized Demo join MUST NOT resurrect an externally removed machine",
            stBig.value.machineById[ghostId],
        )

        // 4. P2-05(R24): Terminal HTTP incompatibility disables management availability and resets UI slice!
        assertFalse(
            SpatialMachineManagementModel.isManagementAvailable(
                WorkspaceMode.Live("https://hub.example.test", "hub", ConnectionState.AppTooOld),
            ),
        )
        assertFalse(
            SpatialMachineManagementModel.isManagementAvailable(
                WorkspaceMode.Live("https://hub.example.test", "hub", ConnectionState.HubTooOld),
            ),
        )
        val mmRt = SpatialHubRuntime()
        val mmState = MutableStateFlow(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("https://hub.example.test", "hub", ConnectionState.Online),
                machineManagement = persona.spacepro.state.SpatialMachineManagementState(
                    hubGeneration = 7L,
                    liveRemovalAuthorized = true,
                    removePrompt = persona.spacepro.state.SpatialMachineRemovePrompt(
                        machineId = "m-1",
                        displayName = "Box 1",
                        confirmToken = 3L,
                        removing = true,
                    ),
                    byMachine = mapOf(
                        "m-1" to persona.spacepro.state.SpatialMachineDetailManagementState(removing = true),
                    ),
                ),
            ),
        )
        mmRt.lifecycleGen = 7L
        val mmCoord = SpatialMachineManagementCoordinator(
            hubStorageLock = mmRt.hubStorageLock,
            state = mmState,
            defaultScope = r24Scope,
            currentGenLocked = { mmRt.lifecycleGen },
            activeScopeLocked = { r24Scope },
            activeLiveConnectionLocked = { null },
            activeDemoHubLocked = { null },
            liveConnectionStateLocked = { ConnectionState.AppTooOld },
            liveServerFeaturesLocked = { emptySet() },
            ioDispatcher = ioDispatcher,
        )
        synchronized(mmRt.hubStorageLock) {
            mmCoord.resetPublishedStateOnTerminalUnavailableLocked()
        }
        assertFalse(mmState.value.machineManagement.liveRemovalAuthorized)
        assertNull(mmState.value.machineManagement.removePrompt)
        assertFalse(mmState.value.machineManagement.forMachine("m-1").removing)

        // 5. P2-06(R24): 512 valid chars + trailing space (513 total) MUST be rejected BEFORE trimming!
        val path512PlusSpace = "/" + "a".repeat(SpatialPortPreviewModel.MAX_PATH_LENGTH - 1) + " "
        assertEquals(SpatialPortPreviewModel.MAX_PATH_LENGTH + 1, path512PlusSpace.length)
        assertNull(
            "P2-06(R24): Path overflow with trailing whitespace must fail validation before trim",
            SpatialPortPreviewModel.normalizePreviewPath(path512PlusSpace),
        )

        // 6. P2-12(R24): Full absolute URI stripping & nested management/pairing diagnostic redaction!
        val uriCases = listOf(
            "mailto:private@example.test",
            "file:/private/capture.jpg",
            "x://private-host/path",
            "a".repeat(40) + "://secret-long-scheme/path",
        )
        for (uri in uriCases) {
            val previewClean = SpatialPortPreviewModel.sanitizeWebErrorDetail("err $uri").orEmpty()
            val mgmtClean = SpatialMachineManagementModel.redactErrorText("err $uri").orEmpty()
            assertFalse("P2-12(R24): preview sanitizer must strip $uri", previewClean.contains("private") || previewClean.contains("secret-long-scheme"))
            assertFalse("P2-12(R24): mgmt redactor must strip $uri", mgmtClean.contains("private") || mgmtClean.contains("secret-long-scheme"))
        }
        val mgmtFeedbackDump = persona.spacepro.state.SpatialMachineFeedback(detail = "SensitiveDetail99").toString()
        assertFalse(mgmtFeedbackDump.contains("SensitiveDetail99"))
        val mgmtQuotaDump = persona.spacepro.state.SpatialLauncherQuotaState(error = "QuotaErrSecret").toString()
        assertFalse(mgmtQuotaDump.contains("QuotaErrSecret"))
        val mgmtDetailDump = persona.spacepro.state.SpatialMachineDetailManagementState(herdrError = "HerdrSecret").toString()
        assertFalse(mgmtDetailDump.contains("HerdrSecret"))
        val mgmtGatewayDump = persona.spacepro.state.SpatialGatewayQuotasState(error = "GatewaySecret").toString()
        assertFalse(mgmtGatewayDump.contains("GatewaySecret"))
        val pairCodeDump = SpatialComputerPairingCode(
            machine = "secret-machine-id",
            name = "secret-name",
            pairUrl = "https://hub.example.test/pair?t=secret",
            expiresAtMs = 1L,
            manager = "secret-mgr-id",
        ).toString()
        assertFalse(pairCodeDump.contains("secret-machine-id"))
        assertFalse(pairCodeDump.contains("secret-mgr-id"))

        // 7. P2-07(R24): Confirm `machinesMutationSeq` and `sessionsMutationSeq` short-circuit StateFlow equality!
        val base100 = SpatialUiState(
            machinesMutationSeq = 1L,
            sessionsMutationSeq = 1L,
            machines = bigDemoMachines,
        )
        val bumped100 = base100.copy(machinesMutationSeq = 2L)
        assertNotEquals(base100, bumped100)

        r24Scope.cancel()
    }

    @Test
    fun round25DurablePhotoBarrierTransitionConsentDemoReuseTokenizedRetryAndRedaction() = runBlocking {
        val ioDispatcher = StandardTestDispatcher()
        val r25Scope = CoroutineScope(SupervisorJob() + Dispatchers.Unconfined)

        // 1. P1-04(R25): Two consecutive same-pairing recoveries (A -> B cancelled -> C) must share
        //    the durable per-attempt staging barrier so C waits for A, never starts a second stager,
        //    and hands off the completed JPEG cleanly!
        val photoLock = Any()
        val sKey = persona.core.contracts.SessionKey("m-p25", "s-p25")
        val capFile = java.io.File.createTempFile("spacepro-r25-cap-", ".jpg").apply { writeBytes(byteArrayOf(1, 2, 3)) }
        val outFile = java.io.File.createTempFile("spacepro-r25-out-", ".jpg")
        val stageStarted = CompletableDeferred<Unit>()
        val allowFinishStage = CompletableDeferred<Unit>()
        val uploadedPaths = java.util.Collections.synchronizedList(ArrayList<String>())
        val uploadDone = CompletableDeferred<Unit>()
        val photoState = MutableStateFlow(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("https://hub-r25.example.test", "hub-r25", ConnectionState.Online),
                pendingPhotos = mapOf(
                    sKey to listOf(
                        persona.spacepro.photo.PendingPhoto(
                            id = "p-double-rec",
                            localPath = capFile.absolutePath,
                            name = "p-double-rec.jpg",
                            state = persona.spacepro.photo.PhotoState.Capturing,
                        ),
                    ),
                ),
            ),
        )
        val fakeComposer = object : persona.core.contracts.api.ChatComposerService {
            override val deliveries = MutableStateFlow<Map<String, persona.core.contracts.api.ComposerDelivery>>(emptyMap())
            override suspend fun upload(session: persona.core.contracts.SessionKey, name: String, file: java.io.File): String {
                uploadedPaths.add(file.absolutePath)
                uploadDone.complete(Unit)
                return "att-25"
            }
            override suspend fun interrupt(session: persona.core.contracts.SessionKey) = Unit
            override suspend fun retryRefused(clientMessageId: String, clearDraft: Boolean): persona.core.contracts.api.ComposerDelivery =
                error("unused")
        }
        var activeHub: persona.core.contracts.HubScope? = persona.core.contracts.HubScope("h", "1")
        var photoGen = 1L
        val scopeAJob = SupervisorJob()
        val scopeA = CoroutineScope(scopeAJob + Dispatchers.Default)
        val scopeBJob = SupervisorJob()
        val scopeB = CoroutineScope(scopeBJob + Dispatchers.Default)
        val scopeC = CoroutineScope(SupervisorJob() + Dispatchers.Default)
        var currentScope: CoroutineScope = scopeA
        val photoCoord = persona.spacepro.state.SpatialPhotoCoordinator(
            state = photoState,
            defaultScope = r25Scope,
            activeScopeProvider = { currentScope },
            activeHubScopeProvider = { activeHub },
            activeComposerProvider = { fakeComposer },
            activeImageLimitsProvider = { persona.core.contracts.ImageLimitsTable.Standard },
            hubStorageLock = photoLock,
            currentGenLocked = { photoGen },
        )
        val stagerCalls = java.util.concurrent.atomic.AtomicInteger(0)
        photoCoord.photoStager = { src, _ ->
            stagerCalls.incrementAndGet()
            stageStarted.complete(Unit)
            kotlinx.coroutines.withContext(kotlinx.coroutines.NonCancellable) {
                allowFinishStage.await()
            }
            src.delete()
            outFile.writeBytes(byteArrayOf(5, 6, 7, 8))
            outFile
        }
        try {
            photoCoord.onPhotoCaptured(sKey, "p-double-rec", capFile)
            withTimeout(5_000L) { stageStarted.await() }
            // Recovery 1: cancel A, start B
            synchronized(photoLock) {
                photoCoord.markPhotosTransferredLocked(1L, setOf("p-double-rec"))
                scopeAJob.cancel()
                photoGen = 2L
                val hubB = persona.core.contracts.HubScope("h", "2")
                activeHub = hubB
                currentScope = scopeB
                val rec1 = photoCoord.preparePhotoRecoveryLocked(photoState.value.pendingPhotos)
                assertEquals(1, rec1.stagingToResume.size)
                photoCoord.resumeRecoveredPhotosLocked(rec1, hubB, scopeB)
            }
            // Recovery 2: cancel B BEFORE A finishes, start C!
            synchronized(photoLock) {
                photoCoord.markPhotosTransferredLocked(2L, setOf("p-double-rec"))
                scopeBJob.cancel()
                photoGen = 3L
                val hubC = persona.core.contracts.HubScope("h", "3")
                activeHub = hubC
                currentScope = scopeC
                val rec2 = photoCoord.preparePhotoRecoveryLocked(photoState.value.pendingPhotos)
                assertEquals(1, rec2.stagingToResume.size)
                photoCoord.resumeRecoveredPhotosLocked(rec2, hubC, scopeC)
            }
            allowFinishStage.complete(Unit)
            withTimeout(5_000L) { uploadDone.await() }
            assertEquals("P1-04(R25): Double recovery must NOT start a second JPEG stager", 1, stagerCalls.get())
            assertEquals(listOf(outFile.absolutePath), uploadedPaths.toList())
        } finally {
            allowFinishStage.complete(Unit)
            scopeAJob.cancel()
            scopeBJob.cancel()
            scopeC.cancel()
            capFile.delete()
            outFile.delete()
        }

        // 2. P1-01(R25): Deferred stale pre-move owner row must be rejected by non-indexed resolver,
        //    reconciliation online history, AND inline decision admission!
        val staleOld = testMachine("m-tr", name = "Trans Box", online = true, trust = "pending", manager = "mgr-old")
        val deferCp = SpatialComputerPairingState(
            panelOpen = true,
            mode = persona.spacepro.state.SpatialComputerPairingMode.Add,
            code = SpatialComputerPairingCode(
                machine = "m-tr",
                name = "Trans Box",
                pairUrl = "https://hub.example.test/pair/tr",
                expiresAtMs = 999_999L,
                manager = "mgr-new",
            ),
            panelPendingExpectedManager = "mgr-new",
            panelPendingPreMoveManager = "mgr-old",
        )
        assertNull(
            "P1-01(R25): Non-indexed resolveMachine must hide stale pre-move owner",
            SpatialComputerPairingModel.resolveMachine(deferCp, listOf(staleOld)),
        )
        val rtTr = SpatialHubRuntime()
        val stTr = MutableStateFlow(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Demo,
                computerPairing = deferCp,
            ).withMachinesIndexed(listOf(staleOld)),
        )
        synchronized(rtTr.hubStorageLock) {
            rtTr.lifecycleGen = 250L
            rtTr.hubCoroutineScope = r25Scope
        }
        val cpTr = SpatialComputerPairingCoordinator(rtTr, stTr, ioDispatcher = ioDispatcher).apply {
            autoLoopEnabled = false
        }
        synchronized(rtTr.hubStorageLock) {
            val apply = cpTr.prepareMachinesReconcileLocked(listOf(staleOld))
            stTr.value = apply(stTr.value.withMachinesIndexed(listOf(staleOld)))
        }
        assertFalse(
            "P1-01(R25): Reconciliation must NOT mark deferred pre-move row as joinedOnline",
            stTr.value.computerPairing.joinedOnline,
        )
        cpTr.answerInlinePending("m-tr", confirm = true, expectedHubGen = 250L)
        assertTrue(
            "P1-01(R25): Inline confirm must reject deferred pre-move owner row",
            stTr.value.machineById["m-tr"]?.pending == true,
        )

        // 3. P2-02(R25): Same-name reuse of an uncommitted oversized Demo Add reservation survives
        //    an unrelated roster reconciliation!
        val bigDemo = (1..70).map { i -> testMachine("m-reuse-$i", name = "Box $i", online = true, trust = null) }
        val rtReuse = SpatialHubRuntime()
        val stReuse = MutableStateFlow(SpatialUiState(workspaceMode = WorkspaceMode.Demo).withMachinesIndexed(bigDemo))
        synchronized(rtReuse.hubStorageLock) {
            rtReuse.lifecycleGen = 251L
            rtReuse.hubCoroutineScope = r25Scope
        }
        val cpReuse = SpatialComputerPairingCoordinator(rtReuse, stReuse, ioDispatcher = ioDispatcher).apply {
            autoLoopEnabled = false
        }
        cpReuse.openAddPanel(expectedHubGen = 251L)
        cpReuse.updateNameDraft("Uncommitted X", expectedHubGen = 251L)
        cpReuse.submitAdd(expectedSessionToken = stReuse.value.computerPairing.sessionToken, expectedHubGen = 251L)
        val xId = stReuse.value.computerPairing.code!!.machine
        cpReuse.openAddPanel(expectedHubGen = 251L)
        cpReuse.updateNameDraft("Uncommitted X", expectedHubGen = 251L)
        cpReuse.submitAdd(expectedSessionToken = stReuse.value.computerPairing.sessionToken, expectedHubGen = 251L)
        // Reconcile an unrelated removal BEFORE X's worker commits!
        val trimmed = bigDemo.drop(1)
        synchronized(rtReuse.hubStorageLock) {
            val apply = cpReuse.prepareMachinesReconcileLocked(trimmed)
            stReuse.value = apply(stReuse.value.withMachinesIndexed(trimmed))
        }
        ioDispatcher.scheduler.advanceUntilIdle()
        cpReuse.awaitActiveJobsForTest()
        assertNotNull(
            "P2-02(R25): Reused uncommitted Demo Add reservation must survive unrelated reconciliation",
            stReuse.value.machineById[xId],
        )

        // 4. P2-12(R25): Token-fenced openPortPreview ignores stale preview token!
        val rtPort = SpatialHubRuntime()
        val stPort = MutableStateFlow(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("https://hub-p25.example.test", "hub-p25", ConnectionState.Online),
            ).withMachinesIndexed(listOf(testMachine("m-port", name = "Dev", online = true, trust = null))),
        )
        synchronized(rtPort.hubStorageLock) {
            rtPort.lifecycleGen = 252L
            rtPort.hubCoroutineScope = r25Scope
        }
        val cpPort = SpatialPortPreviewCoordinator(rtPort, stPort, ioDispatcher = ioDispatcher)
        cpPort.openPortPreview(
            machineId = "m-port",
            port = 5173,
            expectedHubGen = 252L,
            expectedPreviewToken = 9999L,
        )
        assertNull("P2-12(R25): Mismatched expectedPreviewToken must reject open", stPort.value.portPreview.activePreview)

        // 5. P2-13(R25) & P2-14(R25): Arbitrary non-authority schemes stripped; prose/ports spared;
        //    remaining 7 carriers redact raw identifiers & normalized names!
        val customPathUri = SpatialPortPreviewModel.sanitizeWebErrorDetail("err custom+v1:/private/document").orEmpty()
        assertFalse(customPathUri.contains("private/document"))
        val customOpaqueUri = SpatialMachineManagementModel.redactErrorText("err example.scheme:private-value").orEmpty()
        assertFalse(customOpaqueUri.contains("private-value"))
        val sparedProse = SpatialMachineManagementModel.redactErrorText("error: failed net::ERR_FAILED localhost:3000").orEmpty()
        assertTrue(sparedProse.contains("net::ERR_FAILED"))
        assertTrue(sparedProse.contains("localhost:3000"))

        assertFalse(
            persona.spacepro.state.SpatialBlockingRemovalFailure(
                opId = 1L,
                machineId = "sec-block-id",
                machineName = "sec-block-name",
                kind = SpatialComputerPairingErrorKind.Failed,
            ).toString().contains("sec-block-id"),
        )
        assertFalse(persona.spacepro.state.SpatialMachineRenameValidation.Valid("SecRenameVal").toString().contains("SecRenameVal"))
        assertFalse(
            persona.spacepro.state.SpatialActivePortPreview(
                previewToken = 1L,
                machineId = "sec-prev-id",
                machineName = "SecPrevName",
                remotePort = 3000,
                path = "/",
                secure = false,
                listed = false,
                isDemoPreview = false,
            ).toString().contains("sec-prev-id"),
        )

        r25Scope.cancel()
    }

    @Test
    fun round26DeferralNullOpenHeaderOrderOmittedHydrationTokenizedReloadAndRedaction() = runBlocking {
        val ioDispatcher = StandardTestDispatcher()
        val r26Scope = CoroutineScope(SupervisorJob() + Dispatchers.Unconfined)

        // 1. P1-02(R26): Sensitive headers and auth schemes MUST be masked BEFORE opaque URI stripping
        //    so `Authorization:Bearer <secret>` never loses its marker and leaks `<secret>`!
        val authRaw = "Authorization:Bearer secret_hdr_tok_99"
        val mgmtAuth = SpatialMachineManagementModel.redactErrorText(authRaw).orEmpty()
        val previewAuth = SpatialPortPreviewModel.sanitizeWebErrorDetail(authRaw).orEmpty()
        assertFalse("P1-02(R26): mgmt redactor must mask Authorization:Bearer secret", mgmtAuth.contains("secret_hdr_tok_99"))
        assertFalse("P1-02(R26): preview sanitizer must mask Authorization:Bearer secret", previewAuth.contains("secret_hdr_tok_99"))

        // 2. P2-11(R26): Narrowed host-port exception strips `example:123.private` while sparing `localhost:3000`
        val dottedOpaque = SpatialMachineManagementModel.redactErrorText("err example:123.private").orEmpty()
        assertFalse("P2-11(R26): opaque URI with dotted digits must be stripped", dottedOpaque.contains("private"))
        val sparedPort = SpatialMachineManagementModel.redactErrorText("connect localhost:3000").orEmpty()
        assertTrue("P2-11(R26): host:port token must remain intact", sparedPort.contains("localhost:3000"))
        val optDump = persona.spacepro.state.OptimisticMessage(
            clientMessageId = "sec-client-msg-26",
            text = "sec-msg-body-26",
            status = persona.spacepro.state.OptimisticStatus.Processing,
        ).toString()
        assertFalse(optDump.contains("sec-client-msg-26"))
        assertFalse(optDump.contains("sec-msg-body-26"))

        // 3. P1-01(R26) & P2-02(R26): `openConfirmPanel(null)` preserves deferred machine ID and excludes
        //    deferred old-manager rows; omitted roster row preserves hydrated deferral expectations!
        val staleOld = testMachine("m-def", name = "Moved Box", online = true, trust = "pending", manager = "mgr-old")
        val deferCp = SpatialComputerPairingState(
            panelOpen = true,
            mode = persona.spacepro.state.SpatialComputerPairingMode.Add,
            code = SpatialComputerPairingCode(
                machine = "m-def",
                name = "Moved Box",
                pairUrl = "https://hub.example.test/pair/def",
                expiresAtMs = 999_999L,
                manager = "mgr-new",
            ),
            panelPendingExpectedManager = "mgr-new",
            panelPendingPreMoveManager = "mgr-old",
        )
        val rt = SpatialHubRuntime()
        val st = MutableStateFlow(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Demo,
                computerPairing = deferCp,
            ).withMachinesIndexed(listOf(staleOld)),
        )
        synchronized(rt.hubStorageLock) {
            rt.lifecycleGen = 260L
            rt.hubCoroutineScope = r26Scope
        }
        val cp = SpatialComputerPairingCoordinator(rt, st, ioDispatcher = ioDispatcher).apply {
            autoLoopEnabled = false
        }
        // Omitted roster row must NOT erase hydrated deferral expectations!
        synchronized(rt.hubStorageLock) {
            val apply = cp.prepareMachinesReconcileLocked(emptyList())
            st.value = apply(st.value.withMachinesIndexed(emptyList()))
        }
        assertEquals("mgr-new", st.value.computerPairing.panelPendingExpectedManager)
        assertEquals("mgr-old", st.value.computerPairing.panelPendingPreMoveManager)
        // Re-introduce stale old row, call openConfirmPanel(null) -> must preserve deferred ID & NOT bind old row!
        synchronized(rt.hubStorageLock) {
            val apply = cp.prepareMachinesReconcileLocked(listOf(staleOld))
            st.value = apply(st.value.withMachinesIndexed(listOf(staleOld)))
        }
        cp.openConfirmPanel(null, expectedHubGen = 260L)
        assertEquals("m-def", st.value.computerPairing.machineId)
        assertEquals("mgr-new", st.value.computerPairing.panelPendingExpectedManager)
        assertNull(st.value.computerPairing.panelTargetIncarnation)

        // 4. P2-08(R26): `reloadActivePreview` ignores mismatched preview token!
        val rtP = SpatialHubRuntime()
        val stP = MutableStateFlow(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("https://hub-p26.example.test", "hub-p26", ConnectionState.Online),
                portPreview = persona.spacepro.state.SpatialPortPreviewState(
                    hubGeneration = 261L,
                    activePreview = persona.spacepro.state.SpatialActivePortPreview(
                        previewToken = 42L,
                        machineId = "m-p26",
                        machineName = "Dev",
                        remotePort = 3000,
                        path = "/",
                        secure = false,
                        listed = false,
                        isDemoPreview = true,
                        reloadNonce = 1,
                    ),
                ),
            ).withMachinesIndexed(listOf(testMachine("m-p26", name = "Dev", online = true, trust = null))),
        )
        synchronized(rtP.hubStorageLock) {
            rtP.lifecycleGen = 261L
            rtP.hubCoroutineScope = r26Scope
        }
        val cpP = SpatialPortPreviewCoordinator(rtP, stP, ioDispatcher = ioDispatcher)
        cpP.reloadActivePreview(expectedHubGen = 261L, expectedPreviewToken = 99L)
        assertEquals("P2-08(R26): Stale preview token must NOT increment reloadNonce", 1, stP.value.portPreview.activePreview?.reloadNonce)
        cpP.reloadActivePreview(expectedHubGen = 261L, expectedPreviewToken = 42L)
        assertEquals("P2-08(R26): Matching preview token reloads active preview", 2, stP.value.portPreview.activePreview?.reloadNonce)

        r26Scope.cancel()
    }

    @Test
    fun round27PersistentManagerTransitionCloseTokenAndEarlyDigitCap() = runBlocking {
        val ioDispatcher = StandardTestDispatcher()
        val r27Scope = CoroutineScope(SupervisorJob() + Dispatchers.Unconfined)

        // 1. P1-01(R27): Unresolved manager transition persists across panel closure & replacement,
        //    blocks Wave 45 removal (`isMachineOpActiveLocked`) and inline rejection against stale old owner,
        //    and retires ONLY when the authoritative expected manager arrives!
        val movedOld = testMachine("m-mv27", name = "Move27", online = false, trust = "pending", errorCode = "never_connected", manager = "mgr-a")
        val movedNew = movedOld.copy(manager = "mgr-b")
        val otherBox = testMachine("m-oth27", name = "Other27", online = true, trust = "pending", manager = "mgr-a")
        val rt = SpatialHubRuntime()
        val st = MutableStateFlow(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("https://hub-27.example.test", "hub-27", ConnectionState.Online),
                hubFeatures = setOf(MachinesAddFeature, MachineTrustFeature),
            ).withMachinesIndexed(listOf(movedOld, otherBox)),
        )
        synchronized(rt.hubStorageLock) {
            rt.lifecycleGen = 270L
            rt.hubCoroutineScope = r27Scope
            rt.attachedMachinesWorkbenches.add(1L)
        }
        val moveWire = object : SpatialComputerPairingWire {
            override suspend fun add(name: String, os: ComputerOs, manager: String?): ComputerCode =
                ComputerCode(
                    machine = "m-mv27",
                    name = "Move27",
                    pairUrl = "https://hub-27.example.test/pair/mv27",
                    expiresAt = System.currentTimeMillis() + 60_000L,
                    trust = "pending",
                    added = false,
                    manager = "mgr-b",
                )
            override suspend fun again(machineId: String): ComputerCode = error("unused")
            override suspend fun machines(): List<Machine> = listOf(movedOld, otherBox)
            override suspend fun confirm(machineId: String) = Unit
            override suspend fun reject(machineId: String) = error("must not reject stale owner")
            override suspend fun roster(): ManagerRoster = ManagerRoster(
                defaultId = "mgr-b",
                managers = listOf(
                    HubManager(id = "mgr-a", name = "A", online = true),
                    HubManager(id = "mgr-b", name = "B", online = true),
                ),
            )
        }
        val cp = SpatialComputerPairingCoordinator(rt, st, ioDispatcher = ioDispatcher).apply {
            wireOverride = moveWire
            liveSocketGenerationOverrideForTest = { 1L }
            autoLoopEnabled = false
        }
        cp.openAddPanel(expectedHubGen = 270L)
        ioDispatcher.scheduler.advanceUntilIdle()
        cp.updateNameDraft("Move27", expectedHubGen = 270L)
        cp.selectManager("mgr-b", expectedHubGen = 270L)
        cp.submitAdd(st.value.computerPairing.sessionToken, expectedHubGen = 270L)
        ioDispatcher.scheduler.advanceUntilIdle()
        cp.closePanel(expectedHubGen = 270L)
        cp.openConfirmPanel("m-oth27", expectedHubGen = 270L)
        assertEquals("mgr-b", st.value.computerPairing.unresolvedTransitionExpectedById["m-mv27"])
        assertTrue(
            "P1-01(R27): Unresolved manager transition must keep shared destructive exclusion active",
            synchronized(rt.hubStorageLock) { cp.isMachineOpActiveLocked("m-mv27") },
        )
        cp.answerInlinePending("m-mv27", confirm = false, expectedHubGen = 270L)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertNotNull("Stale old owner must remain untouched", st.value.machineById["m-mv27"])
        // Authoritative expected manager arrives -> transition retires cleanly!
        synchronized(rt.hubStorageLock) {
            val apply = cp.prepareMachinesReconcileLocked(listOf(movedNew, otherBox), sourceSocketGen = 1L)
            st.value = apply(st.value.withMachinesIndexed(listOf(movedNew, otherBox)))
        }
        assertNull(st.value.computerPairing.unresolvedTransitionExpectedById["m-mv27"])
        assertFalse(synchronized(rt.hubStorageLock) { cp.isMachineOpActiveLocked("m-mv27") })

        // 2. P2-07(R27): `closeActivePreview` ignores mismatched preview token!
        val rtP = SpatialHubRuntime()
        val stP = MutableStateFlow(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("https://hub-p27.example.test", "hub-p27", ConnectionState.Online),
                portPreview = persona.spacepro.state.SpatialPortPreviewState(
                    hubGeneration = 271L,
                    activePreview = persona.spacepro.state.SpatialActivePortPreview(
                        previewToken = 77L,
                        machineId = "m-p27",
                        machineName = "Dev",
                        remotePort = 5173,
                        path = "/",
                        secure = false,
                        listed = false,
                        isDemoPreview = true,
                    ),
                ),
            ).withMachinesIndexed(listOf(testMachine("m-p27", name = "Dev", online = true, trust = null))),
        )
        synchronized(rtP.hubStorageLock) {
            rtP.lifecycleGen = 271L
            rtP.hubCoroutineScope = r27Scope
        }
        val cpP = SpatialPortPreviewCoordinator(rtP, stP, ioDispatcher = ioDispatcher)
        cpP.closeActivePreview(expectedHubGen = 271L, expectedPreviewToken = 12L)
        assertNotNull("P2-07(R27): Stale close token must NOT dismiss replacement preview", stP.value.portPreview.activePreview)
        cpP.closeActivePreview(expectedHubGen = 271L, expectedPreviewToken = 77L)
        assertNull("P2-07(R27): Matching close token dismisses preview", stP.value.portPreview.activePreview)

        // 3. P2-11(R27): Early-terminating digit collection on huge paste!
        val hugePaste = "abc" + "123456789".repeat(12_000)
        assertEquals("123456", SpatialPortPreviewModel.sanitizePortDigits(hugePaste))
        assertNull(SpatialPortPreviewModel.parsePort(SpatialPortPreviewModel.sanitizePortDigits(hugePaste)))

        r27Scope.cancel()
    }

    @Test
    fun round28DetachedMoveTransitionAddExclusionNullBranchRetirementAndRecoveryGen() = runBlocking {
        val ioDispatcher = StandardTestDispatcher()
        val r28Scope = CoroutineScope(SupervisorJob() + Dispatchers.Unconfined)

        // 1. P1-01(R28), P1-02(R28) & P2-01(R28):
        val xOld = testMachine("m-x28", name = "Box28", online = false, trust = "pending", errorCode = "never_connected", manager = "mgr-a")
        val xNew = xOld.copy(manager = "mgr-b")
        val addGate = CompletableDeferred<ComputerCode>()
        val addCalls = java.util.concurrent.atomic.AtomicInteger(0)
        val wire = object : SpatialComputerPairingWire {
            override suspend fun add(name: String, os: ComputerOs, manager: String?): ComputerCode {
                addCalls.incrementAndGet()
                return addGate.await()
            }
            override suspend fun again(machineId: String): ComputerCode = error("unused")
            override suspend fun machines(): List<Machine> = listOf(xOld)
            override suspend fun confirm(machineId: String) = Unit
            override suspend fun reject(machineId: String) = Unit
            override suspend fun roster(): ManagerRoster = ManagerRoster(
                defaultId = "mgr-b",
                managers = listOf(
                    HubManager(id = "mgr-a", name = "A", online = true),
                    HubManager(id = "mgr-b", name = "B", online = true),
                ),
            )
        }
        val rt = SpatialHubRuntime()
        val st = MutableStateFlow(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("https://hub-28.example.test", "hub-28", ConnectionState.Online),
                hubFeatures = setOf(MachinesAddFeature, MachineTrustFeature),
            ).withMachinesIndexed(listOf(xOld)),
        )
        synchronized(rt.hubStorageLock) {
            rt.lifecycleGen = 280L
            rt.hubCoroutineScope = r28Scope
            rt.attachedMachinesWorkbenches.add(1L)
        }
        val cp = SpatialComputerPairingCoordinator(rt, st, ioDispatcher = ioDispatcher).apply {
            wireOverride = wire
            liveSocketGenerationOverrideForTest = { 1L }
            autoLoopEnabled = false
        }
        cp.openAddPanel(expectedHubGen = 280L)
        ioDispatcher.scheduler.advanceUntilIdle()
        cp.updateNameDraft("Box28", expectedHubGen = 280L)
        cp.selectManager("mgr-b", expectedHubGen = 280L)
        cp.submitAdd(st.value.computerPairing.sessionToken, expectedHubGen = 280L)
        ioDispatcher.scheduler.runCurrent()
        // Close panel BEFORE response arrives (detached completion)!
        cp.closePanel(expectedHubGen = 280L)
        addGate.complete(
            ComputerCode(
                machine = "m-x28",
                name = "Box28",
                pairUrl = "https://hub-28.example.test/pair/x28",
                expiresAt = System.currentTimeMillis() + 60_000L,
                trust = "pending",
                added = false,
                manager = "mgr-b",
            ),
        )
        ioDispatcher.scheduler.advanceUntilIdle()
        assertEquals(
            "P1-01(R28): Detached Add completion must register & publish manager transition",
            "mgr-b",
            st.value.computerPairing.unresolvedTransitionExpectedById["m-x28"],
        )
        // P1-02(R28): Second same-name Add targeting mgr-a must be blocked!
        cp.openAddPanel(expectedHubGen = 280L)
        ioDispatcher.scheduler.advanceUntilIdle()
        cp.updateNameDraft("Box28", expectedHubGen = 280L)
        cp.selectManager("mgr-a", expectedHubGen = 280L)
        cp.submitAdd(st.value.computerPairing.sessionToken, expectedHubGen = 280L)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertEquals("P1-02(R28): Same-name Add must be excluded during unresolved transition", 1, addCalls.get())
        // P2-01(R28): openConfirmPanel(null) with only deferred X restores X's deferred identity!
        cp.closePanel(expectedHubGen = 280L)
        cp.openConfirmPanel(null, expectedHubGen = 280L)
        assertEquals("m-x28", st.value.computerPairing.confirmingMachineId)
        assertEquals("mgr-b", st.value.computerPairing.panelPendingExpectedManager)
        // P2-01(R28): Null-tracked-machine reconciliation publishes retirement of resolved transition!
        cp.closePanel(expectedHubGen = 280L)
        synchronized(rt.hubStorageLock) {
            val apply = cp.prepareMachinesReconcileLocked(listOf(xNew), sourceSocketGen = 1L)
            st.value = apply(st.value.withMachinesIndexed(listOf(xNew)))
        }
        assertNull(
            "P2-01(R28): Null-tracked reconciliation must publish transition retirement",
            st.value.computerPairing.unresolvedTransitionExpectedById["m-x28"],
        )

        // 2. P2-02(R28): PreparedPhotoRecovery carries promotedGenerationIncrements!
        val sk28 = persona.core.contracts.SessionKey("m-28", "s-28")
        val recWithGen = persona.spacepro.state.SpatialPhotoCoordinator.PreparedPhotoRecovery(
            normalizedPendingPhotos = emptyMap(),
            stagingToResume = emptyList(),
            uploadsToResume = emptyList(),
            promotedGenerationIncrements = mapOf(sk28 to 1),
        )
        assertEquals(1, recWithGen.promotedGenerationIncrements[sk28])

        r28Scope.cancel()
    }

    @Test
    fun round29OmittedTransitionNameExclusionDetachedPanelResetAndEndToEndPhotoGen() = runBlocking {
        val ioDispatcher = StandardTestDispatcher()
        val r29Scope = CoroutineScope(SupervisorJob() + Dispatchers.Unconfined)

        // 1. P1-01(R29), P2-01(R29) & P2-03(R29):
        //    - Detached move response targeting a currently displayed confirmation panel clears stale
        //      incarnation & installs deferral without restoring the detached pairing code.
        //    - Temporary roster omission keeps canonical name reserved so a second same-name Add is blocked!
        val xOld = testMachine("m-x29", name = "Box29", online = false, trust = "pending", errorCode = "never_connected", manager = "mgr-a")
        val xNew = xOld.copy(manager = "mgr-b")
        val addGate = CompletableDeferred<ComputerCode>()
        val addCalls = java.util.concurrent.atomic.AtomicInteger(0)
        val wire = object : SpatialComputerPairingWire {
            override suspend fun add(name: String, os: ComputerOs, manager: String?): ComputerCode {
                addCalls.incrementAndGet()
                return addGate.await()
            }
            override suspend fun again(machineId: String): ComputerCode = error("unused")
            override suspend fun machines(): List<Machine> = listOf(xOld)
            override suspend fun confirm(machineId: String) = Unit
            override suspend fun reject(machineId: String) = Unit
            override suspend fun roster(): ManagerRoster = ManagerRoster(
                defaultId = "mgr-b",
                managers = listOf(
                    HubManager(id = "mgr-a", name = "A", online = true),
                    HubManager(id = "mgr-b", name = "B", online = true),
                ),
            )
        }
        val rt = SpatialHubRuntime()
        val st = MutableStateFlow(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("https://hub-29.example.test", "hub-29", ConnectionState.Online),
                hubFeatures = setOf(MachinesAddFeature, MachineTrustFeature),
            ).withMachinesIndexed(listOf(xOld)),
        )
        synchronized(rt.hubStorageLock) {
            rt.lifecycleGen = 290L
            rt.hubCoroutineScope = r29Scope
            rt.attachedMachinesWorkbenches.add(1L)
        }
        val cp = SpatialComputerPairingCoordinator(rt, st, ioDispatcher = ioDispatcher).apply {
            wireOverride = wire
            liveSocketGenerationOverrideForTest = { 1L }
            autoLoopEnabled = false
        }
        cp.openAddPanel(expectedHubGen = 290L)
        ioDispatcher.scheduler.advanceUntilIdle()
        cp.updateNameDraft("Box29", expectedHubGen = 290L)
        cp.selectManager("mgr-b", expectedHubGen = 290L)
        cp.submitAdd(st.value.computerPairing.sessionToken, expectedHubGen = 290L)
        ioDispatcher.scheduler.runCurrent()
        // Replace with confirmation panel for X under old mgr-a BEFORE detached response arrives!
        cp.openConfirmPanel("m-x29", expectedHubGen = 290L)
        assertNotNull(st.value.computerPairing.panelTargetIncarnation)
        addGate.complete(
            ComputerCode(
                machine = "m-x29",
                name = "Box29",
                pairUrl = "https://hub-29.example.test/pair/x29",
                expiresAt = System.currentTimeMillis() + 60_000L,
                trust = "pending",
                added = false,
                manager = "mgr-b",
            ),
        )
        ioDispatcher.scheduler.advanceUntilIdle()
        assertNull("P2-01(R29): Replacement panel must clear stale incarnation on detached move", st.value.computerPairing.panelTargetIncarnation)
        assertNull("P2-01(R29): Detached response must NOT restore pairing code", st.value.computerPairing.code)
        assertEquals("mgr-b", st.value.computerPairing.panelPendingExpectedManager)
        assertTrue(
            "P2-03(R29): Canonical reserved name must be published for UI disabling",
            SpatialComputerPairingModel.canonicalNameKey("Box29") in st.value.computerPairing.unresolvedTransitionCanonicalNames,
        )
        // Temporarily omit X from roster -> canonical name reservation MUST still block same-name Add!
        synchronized(rt.hubStorageLock) {
            val apply = cp.prepareMachinesReconcileLocked(emptyList(), sourceSocketGen = 1L)
            st.value = apply(st.value.withMachinesIndexed(emptyList()))
        }
        cp.openAddPanel(expectedHubGen = 290L)
        ioDispatcher.scheduler.advanceUntilIdle()
        cp.updateNameDraft("Box29", expectedHubGen = 290L)
        cp.selectManager("mgr-a", expectedHubGen = 290L)
        cp.submitAdd(st.value.computerPairing.sessionToken, expectedHubGen = 290L)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertEquals("P1-01(R29): Same-name Add must stay blocked even while X is omitted", 1, addCalls.get())
        // Authoritative expected manager arrives -> clears both ID map and canonical-name set!
        synchronized(rt.hubStorageLock) {
            val apply = cp.prepareMachinesReconcileLocked(listOf(xNew), sourceSocketGen = 1L)
            st.value = apply(st.value.withMachinesIndexed(listOf(xNew)))
        }
        assertTrue(st.value.computerPairing.unresolvedTransitionCanonicalNames.isEmpty())

        // 2. End-to-end P2-02(R28): Direct completed-barrier promotion through
        //    `SpatialMessageSendCoordinator.prepareAndRestoreComposerRecoveryLocked` MUST preserve
        //    its composer-generation increment in the returned `PreparedComposerRecovery`!
        val e2eLock = Any()
        val sk29 = persona.core.contracts.SessionKey("m-29", "s-29")
        val cap29 = java.io.File.createTempFile("spacepro-r29-cap-", ".jpg").apply { writeBytes(byteArrayOf(1, 2, 3)) }
        val out29 = java.io.File.createTempFile("spacepro-r29-out-", ".jpg")
        val stageEntered29 = CompletableDeferred<Unit>()
        val allowStageFinish29 = CompletableDeferred<Unit>()
        val sendRt = SpatialHubRuntime()
        val sendState = MutableStateFlow(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("https://hub-29.example.test", "hub-29", ConnectionState.Online),
                composerGenerations = mapOf(sk29 to 5L),
                pendingPhotos = mapOf(
                    sk29 to listOf(
                        persona.spacepro.photo.PendingPhoto(
                            id = "p-e2e-29",
                            localPath = cap29.absolutePath,
                            name = "p-e2e-29.jpg",
                            state = persona.spacepro.photo.PhotoState.Capturing,
                        ),
                    ),
                ),
            ),
        )
        var hubScope29: persona.core.contracts.HubScope? = persona.core.contracts.HubScope("h", "1")
        val photoCoord29 = persona.spacepro.state.SpatialPhotoCoordinator(
            state = sendState,
            defaultScope = r29Scope,
            activeScopeProvider = { r29Scope },
            activeHubScopeProvider = { hubScope29 },
            activeComposerProvider = { null },
            activeImageLimitsProvider = { persona.core.contracts.ImageLimitsTable.Standard },
            hubStorageLock = sendRt.hubStorageLock,
            currentGenLocked = { 1L },
        )
        photoCoord29.photoStager = { src, _ ->
            stageEntered29.complete(Unit)
            allowStageFinish29.await()
            src.delete()
            out29.writeBytes(byteArrayOf(7, 8, 9))
            out29
        }
        try {
            photoCoord29.onPhotoCaptured(sk29, "p-e2e-29", cap29)
            withTimeout(5_000L) { stageEntered29.await() }
            // Simulate ownership transfer before stager returns, then let stager complete (leaving barrier completed!).
            synchronized(sendRt.hubStorageLock) {
                photoCoord29.markPhotosTransferredLocked(1L, setOf("p-e2e-29"))
                hubScope29 = persona.core.contracts.HubScope("h", "2")
            }
            allowStageFinish29.complete(Unit)
            ioDispatcher.scheduler.advanceUntilIdle()
            val sendCoord29 = persona.spacepro.state.SpatialMessageSendCoordinator(
                runtime = sendRt,
                state = sendState,
                defaultScope = r29Scope,
                photoCoordinator = photoCoord29,
                onLoadSessionItemsFor = { _, _, _, _, _ -> },
                onOpenAgentInSubwindow = { _, _, _ -> },
                onSendTerminalKeys = { _, _, _, _ -> },
            )
            // Wait until barrier records completedStagedPath from stager finishing under Dispatchers.Unconfined:
            val recovered = synchronized(sendRt.hubStorageLock) {
                val snap = sendCoord29.captureComposerRecoveryLocked(sendState.value, 1L)
                sendCoord29.prepareAndRestoreComposerRecoveryLocked(snap)
            }
            assertEquals(
                "End-to-end P2-02(R28): Direct promotion MUST preserve composerGenerations increment",
                6L,
                recovered.composerGenerations[sk29],
            )
            assertEquals(
                persona.spacepro.photo.PhotoState.Uploading,
                recovered.pendingPhotos[sk29]?.single()?.state,
            )
        } finally {
            allowStageFinish29.complete(Unit)
            cap29.delete()
            out29.delete()
        }
        // Clean unused variable warning check (none!)
        val _ = e2eLock

        r29Scope.cancel()
    }

    @Test
    fun round30AttachedOmissionAliasAccumulationContinuityAndReservedNames() = runBlocking {
        val ioDispatcher = StandardTestDispatcher()
        val r30Scope = CoroutineScope(SupervisorJob() + Dispatchers.Unconfined)
        val xOld = testMachine("m-x30", name = "Box A", online = false, trust = "pending", errorCode = "never_connected", manager = "mgr-a")
        val xRenamed = xOld.copy(name = "Box-A")
        val xNew = xRenamed.copy(manager = "mgr-b")
        val roster = ManagerRoster(
            defaultId = "mgr-a",
            managers = listOf(
                HubManager(id = "mgr-a", name = "Mgr A", online = true),
                HubManager(id = "mgr-b", name = "Mgr B", online = true),
            ),
        )
        val rt = SpatialHubRuntime()
        val st = MutableStateFlow(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("https://hub-30.example.test", "hub-30", ConnectionState.Online),
                hubFeatures = setOf(
                    MachinesAddFeature,
                    MachineTrustFeature,
                    persona.spacepro.state.SpatialMachineManagementModel.FEATURE_MACHINE_RENAME,
                ),
            ).withMachinesIndexed(listOf(xOld)),
        )
        val addCalls = java.util.concurrent.atomic.AtomicInteger(0)
        val addGate = CompletableDeferred<ComputerCode>()
        val wire = object : SpatialComputerPairingWire {
            override suspend fun roster(): ManagerRoster = roster
            override suspend fun add(name: String, os: ComputerOs, manager: String?): ComputerCode {
                addCalls.incrementAndGet()
                return addGate.await()
            }
            override suspend fun again(machineId: String): ComputerCode = error("unexpected")
            override suspend fun machines(): List<Machine> = listOf(xOld)
            override suspend fun confirm(machineId: String) = Unit
            override suspend fun reject(machineId: String) = Unit
        }
        synchronized(rt.hubStorageLock) {
            rt.lifecycleGen = 300L
            rt.hubCoroutineScope = r30Scope
            rt.attachedMachinesWorkbenches.add(1L)
        }
        val cp = SpatialComputerPairingCoordinator(rt, st, ioDispatcher = ioDispatcher).apply {
            wireOverride = wire
            liveSocketGenerationOverrideForTest = { 1L }
            autoLoopEnabled = false
        }

        // 1. P1-01(R30) & P2-04(R30): Attached Add omitted mid-move MUST publish activeAddReservedCanonicalNames
        //    while in flight and STILL register unresolved transition before releasing Add reservation!
        cp.openAddPanel(expectedHubGen = 300L)
        ioDispatcher.scheduler.advanceUntilIdle()
        cp.updateNameDraft("Box A", expectedHubGen = 300L)
        cp.selectManager("mgr-b", expectedHubGen = 300L)
        cp.submitAdd(st.value.computerPairing.sessionToken, expectedHubGen = 300L)
        ioDispatcher.scheduler.runCurrent()
        assertTrue(
            "P2-04(R30): Active Add reservation must publish canonical name",
            SpatialComputerPairingModel.canonicalNameKey("Box A") in st.value.computerPairing.activeAddReservedCanonicalNames,
        )
        // Omit X while attached Add is still in flight.
        synchronized(rt.hubStorageLock) {
            val apply = cp.prepareMachinesReconcileLocked(emptyList(), sourceSocketGen = 1L)
            st.value = apply(st.value.withMachinesIndexed(emptyList()))
        }
        addGate.complete(
            ComputerCode(
                machine = "m-x30",
                name = "Box A",
                pairUrl = "https://hub-30.example.test/pair/x30",
                expiresAt = System.currentTimeMillis() + 60_000L,
                trust = "pending",
                added = false,
                manager = "mgr-b",
            ),
        )
        ioDispatcher.scheduler.advanceUntilIdle()
        assertEquals("mgr-b", st.value.computerPairing.unresolvedTransitionExpectedById["m-x30"])
        assertTrue(
            "P1-01(R30): Attached omitted Add must retain canonical name reservation",
            SpatialComputerPairingModel.canonicalNameKey("Box A") in st.value.computerPairing.unresolvedTransitionCanonicalNames,
        )
        assertTrue(
            "P2-04(R30): Active Add reservation must clear after completion",
            st.value.computerPairing.activeAddReservedCanonicalNames.isEmpty(),
        )

        // 2. P1-02(R30): Observing an unresolved row renamed to "Box-A" MUST accumulate that alias
        //    so a subsequent omission still blocks same-name Add for "Box-A"!
        synchronized(rt.hubStorageLock) {
            val applyRenamed = cp.prepareMachinesReconcileLocked(listOf(xRenamed), sourceSocketGen = 1L)
            st.value = applyRenamed(st.value.withMachinesIndexed(listOf(xRenamed)))
            val applyOmit = cp.prepareMachinesReconcileLocked(emptyList(), sourceSocketGen = 1L)
            st.value = applyOmit(st.value.withMachinesIndexed(emptyList()))
        }
        assertTrue(
            "P1-02(R30): Renamed alias must accumulate in unresolvedTransitionCanonicalNames",
            SpatialComputerPairingModel.canonicalNameKey("Box-A") in st.value.computerPairing.unresolvedTransitionCanonicalNames,
        )
        cp.openAddPanel(expectedHubGen = 300L)
        ioDispatcher.scheduler.advanceUntilIdle()
        cp.updateNameDraft("Box-A", expectedHubGen = 300L)
        cp.selectManager("mgr-a", expectedHubGen = 300L)
        cp.submitAdd(st.value.computerPairing.sessionToken, expectedHubGen = 300L)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertEquals("P1-02(R30): Same-name Add for renamed alias must stay blocked", 1, addCalls.get())

        // 3. P2-01(R30): Reopening confirm panel with explicit preferredId while omitted preserves deferral,
        //    and surviving empty roster -> same-identity mgr-b arrival does NOT trigger panelContinuityLost!
        val xArriveSameIdentity = xOld.copy(manager = "mgr-b")
        cp.openConfirmPanel("m-x30", expectedHubGen = 300L)
        assertEquals("mgr-b", st.value.computerPairing.panelPendingExpectedManager)
        synchronized(rt.hubStorageLock) {
            val applyOmit2 = cp.prepareMachinesReconcileLocked(emptyList(), sourceSocketGen = 1L)
            st.value = applyOmit2(st.value.withMachinesIndexed(emptyList()))
            val applyArrive = cp.prepareMachinesReconcileLocked(listOf(xArriveSameIdentity), sourceSocketGen = 1L)
            st.value = applyArrive(st.value.withMachinesIndexed(listOf(xArriveSameIdentity)))
        }
        assertFalse("P2-01(R30): Expected manager arrival after omission must NOT lose continuity", st.value.computerPairing.panelContinuityLost)
        assertNull(st.value.computerPairing.panelPendingExpectedManager)
        assertNotNull(st.value.computerPairing.panelTargetIncarnation)
        assertTrue(st.value.computerPairing.unresolvedTransitionCanonicalNames.isEmpty())

        // 4. P2-02(R30): Live optimistic rename MUST invoke shared local pairing reconciliation hook!
        var liveHookCalled = false
        val mmRt = SpatialHubRuntime()
        val mmSt = MutableStateFlow(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("https://hub-30.example.test", "hub-30", ConnectionState.Online),
                hubFeatures = setOf(persona.spacepro.state.SpatialMachineManagementModel.FEATURE_MACHINE_RENAME),
            ).withMachinesIndexed(listOf(xNew)),
        )
        val mm = persona.spacepro.state.SpatialMachineManagementCoordinator(
            hubStorageLock = mmRt.hubStorageLock,
            state = mmSt,
            defaultScope = r30Scope,
            currentGenLocked = { 300L },
            activeScopeLocked = { r30Scope },
            activeLiveConnectionLocked = { null },
            activeDemoHubLocked = { null },
            onPrepareLocalMachinesReconcileWithIndexLocked = { _, _, _ ->
                liveHookCalled = true
                { s -> s }
            },
            ioDispatcher = ioDispatcher,
        ).apply {
            wireOverride = object : persona.spacepro.state.SpatialMachineManagementWire {
                override suspend fun reconnect(machineId: String) = Unit
                override suspend fun deploy(machineId: String) = Unit
                override suspend fun rename(machineId: String, name: String): String = name
                override suspend fun remove(machineId: String) = error("unused")
                override suspend fun herdr(machineId: String) = error("unused")
                override suspend fun startHerdr(machineId: String) = error("unused")
                override suspend fun launchers(machineId: String) = error("unused")
                override suspend fun launcherQuota(machineId: String, name: String, refresh: Boolean) = error("unused")
                override suspend fun gatewayQuotas() = error("unused")
            }
        }
        mm.openRename("m-x30", expectedHubGen = 300L, expectedManagerOwner = "mgr-b")
        mm.submitRename("m-x30", overrideName = "Box-Final", expectedHubGen = 300L)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertTrue("P2-02(R30): Optimistic live rename must invoke shared reconciliation hook", liveHookCalled)
        assertEquals("Box-Final", mmSt.value.machineById["m-x30"]?.name)

        // 5. P2-01(R30) detached replacement panel with seenInList=true resets observation flags cleanly!
        val addGate2 = CompletableDeferred<ComputerCode>()
        val wire2 = object : SpatialComputerPairingWire {
            override suspend fun roster(): ManagerRoster = roster
            override suspend fun add(name: String, os: ComputerOs, manager: String?): ComputerCode = addGate2.await()
            override suspend fun again(machineId: String): ComputerCode = error("unexpected")
            override suspend fun machines(): List<Machine> = listOf(xOld)
            override suspend fun confirm(machineId: String) = Unit
            override suspend fun reject(machineId: String) = Unit
        }
        val rt2 = SpatialHubRuntime()
        val st2 = MutableStateFlow(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("https://hub-30.example.test", "hub-30", ConnectionState.Online),
                hubFeatures = setOf(MachinesAddFeature, MachineTrustFeature),
            ).withMachinesIndexed(listOf(xOld)),
        )
        synchronized(rt2.hubStorageLock) {
            rt2.lifecycleGen = 301L
            rt2.hubCoroutineScope = r30Scope
            rt2.attachedMachinesWorkbenches.add(1L)
        }
        val cp2 = SpatialComputerPairingCoordinator(rt2, st2, ioDispatcher = ioDispatcher).apply {
            wireOverride = wire2
            liveSocketGenerationOverrideForTest = { 1L }
            autoLoopEnabled = false
        }
        cp2.openAddPanel(expectedHubGen = 301L)
        ioDispatcher.scheduler.advanceUntilIdle()
        cp2.updateNameDraft("Box A", expectedHubGen = 301L)
        cp2.selectManager("mgr-b", expectedHubGen = 301L)
        cp2.submitAdd(st2.value.computerPairing.sessionToken, expectedHubGen = 301L)
        ioDispatcher.scheduler.runCurrent()
        cp2.openConfirmPanel("m-x30", expectedHubGen = 301L)
        assertTrue(st2.value.computerPairing.seenInList)
        addGate2.complete(
            ComputerCode(
                machine = "m-x30",
                name = "Box A",
                pairUrl = "https://hub-30.example.test/pair/x30-2",
                expiresAt = System.currentTimeMillis() + 60_000L,
                trust = "pending",
                added = false,
                manager = "mgr-b",
            ),
        )
        ioDispatcher.scheduler.advanceUntilIdle()
        assertFalse("P2-01(R30): Detached move on replacement panel must clear seenInList", st2.value.computerPairing.seenInList)
        synchronized(rt2.hubStorageLock) {
            val applyEmpty = cp2.prepareMachinesReconcileLocked(emptyList(), sourceSocketGen = 1L)
            st2.value = applyEmpty(st2.value.withMachinesIndexed(emptyList()))
            val applyMgrB = cp2.prepareMachinesReconcileLocked(listOf(xArriveSameIdentity), sourceSocketGen = 1L)
            st2.value = applyMgrB(st2.value.withMachinesIndexed(listOf(xArriveSameIdentity)))
        }
        assertFalse("P2-01(R30): Replacement panel must recover cleanly when mgr-b arrives after empty roster", st2.value.computerPairing.panelContinuityLost)
        assertNotNull(st2.value.computerPairing.panelTargetIncarnation)

        r30Scope.cancel()
    }

    @Test
    fun round31RenameReservationActiveAliasInitialPreMoveAddedTrueOverflowRefreshAuthorityAndDemoRetire() = runBlocking {
        val ioDispatcher = StandardTestDispatcher()
        val r31Scope = CoroutineScope(SupervisorJob() + Dispatchers.Unconfined)
        val xOld = testMachine("m-x31", name = "Box A", online = false, trust = "pending", errorCode = "never_connected", manager = "mgr-a")
        val xRenamed = xOld.copy(name = "Box-A")
        val xNew = xRenamed.copy(manager = "mgr-b")
        val roster = ManagerRoster(
            defaultId = "mgr-a",
            managers = listOf(
                HubManager(id = "mgr-a", name = "Mgr A", online = true),
                HubManager(id = "mgr-b", name = "Mgr B", online = true),
            ),
        )

        // 1. P1-01(R31): Dispatched live rename reservation blocks subsequent same-name Add for both old & new names!
        val renameEntered = CompletableDeferred<Unit>()
        val renameGate = CompletableDeferred<String>()
        val mmRt = SpatialHubRuntime()
        val mmSt = MutableStateFlow(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("https://hub-31.example.test", "hub-31", ConnectionState.Online),
                hubFeatures = setOf(
                    MachinesAddFeature,
                    MachineTrustFeature,
                    persona.spacepro.state.SpatialMachineManagementModel.FEATURE_MACHINE_RENAME,
                ),
            ).withMachinesIndexed(listOf(xOld)),
        )
        val mm = persona.spacepro.state.SpatialMachineManagementCoordinator(
            hubStorageLock = mmRt.hubStorageLock,
            state = mmSt,
            defaultScope = r31Scope,
            currentGenLocked = { 310L },
            activeScopeLocked = { r31Scope },
            activeLiveConnectionLocked = { null },
            activeDemoHubLocked = { null },
            ioDispatcher = ioDispatcher,
        ).apply {
            wireOverride = object : persona.spacepro.state.SpatialMachineManagementWire {
                override suspend fun reconnect(machineId: String) = Unit
                override suspend fun deploy(machineId: String) = Unit
                override suspend fun rename(machineId: String, name: String): String {
                    renameEntered.complete(Unit)
                    return renameGate.await()
                }
                override suspend fun remove(machineId: String) = error("unused")
                override suspend fun herdr(machineId: String) = error("unused")
                override suspend fun startHerdr(machineId: String) = error("unused")
                override suspend fun launchers(machineId: String) = error("unused")
                override suspend fun launcherQuota(machineId: String, name: String, refresh: Boolean) = error("unused")
                override suspend fun gatewayQuotas() = error("unused")
            }
        }
        mm.openRename("m-x31", expectedHubGen = 310L, expectedManagerOwner = "mgr-a")
        mm.submitRename("m-x31", overrideName = "Box-A", expectedHubGen = 310L)
        ioDispatcher.scheduler.runCurrent()
        renameEntered.await()
        synchronized(mmRt.hubStorageLock) {
            assertTrue(mm.isLiveRenameActiveForMachineLocked("m-x31"))
            assertTrue(mm.isLiveRenameActiveForNameLocked("Box A"))
            assertTrue(mm.isLiveRenameActiveForNameLocked("Box-A"))
        }
        renameGate.complete("Box-A")
        ioDispatcher.scheduler.advanceUntilIdle()
        synchronized(mmRt.hubStorageLock) {
            assertFalse(mm.isLiveRenameActiveForMachineLocked("m-x31"))
            assertFalse(mm.isLiveRenameActiveForNameLocked("Box-A"))
        }

        // 2. P1-02(R31) & P2-01(R31): Active Add accumulates renamed alias BEFORE completion and preserves
        //    initial preMoveManager ("mgr-a") across immediate omission -> stale mgr-a -> expected mgr-b!
        val addGate = CompletableDeferred<ComputerCode>()
        val addCalls = java.util.concurrent.atomic.AtomicInteger(0)
        val refreshCalls = java.util.concurrent.atomic.AtomicInteger(0)
        val rt = SpatialHubRuntime()
        val st = MutableStateFlow(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("https://hub-31.example.test", "hub-31", ConnectionState.Online),
                hubFeatures = setOf(MachinesAddFeature, MachineTrustFeature),
            ).withMachinesIndexed(listOf(xOld)),
        )
        synchronized(rt.hubStorageLock) {
            rt.lifecycleGen = 311L
            rt.hubCoroutineScope = r31Scope
            rt.attachedMachinesWorkbenches.add(1L)
        }
        val cp = SpatialComputerPairingCoordinator(
            rt,
            st,
            ioDispatcher = ioDispatcher,
            onRequestLiveRefresh = { refreshCalls.incrementAndGet() },
        ).apply {
            wireOverride = object : SpatialComputerPairingWire {
                override suspend fun roster(): ManagerRoster = roster
                override suspend fun add(name: String, os: ComputerOs, manager: String?): ComputerCode {
                    addCalls.incrementAndGet()
                    return addGate.await()
                }
                override suspend fun again(machineId: String): ComputerCode = error("unused")
                override suspend fun machines(): List<Machine> = listOf(xOld)
                override suspend fun confirm(machineId: String) = Unit
                override suspend fun reject(machineId: String) = Unit
            }
            liveSocketGenerationOverrideForTest = { 1L }
            autoLoopEnabled = false
        }
        cp.openAddPanel(expectedHubGen = 311L)
        ioDispatcher.scheduler.advanceUntilIdle()
        cp.updateNameDraft("Box A", expectedHubGen = 311L)
        cp.selectManager("mgr-b", expectedHubGen = 311L)
        cp.submitAdd(st.value.computerPairing.sessionToken, expectedHubGen = 311L)
        ioDispatcher.scheduler.runCurrent()
        // Rename X to Box-A, then omit X BEFORE Add completes!
        synchronized(rt.hubStorageLock) {
            val r1 = cp.prepareMachinesReconcileLocked(listOf(xRenamed), sourceSocketGen = 1L)
            st.value = r1(st.value.withMachinesIndexed(listOf(xRenamed)))
            val r2 = cp.prepareMachinesReconcileLocked(emptyList(), sourceSocketGen = 1L)
            st.value = r2(st.value.withMachinesIndexed(emptyList()))
        }
        assertTrue(
            "P1-02(R31): Active Add must keep renamed alias reserved even during omission before completion",
            SpatialComputerPairingModel.canonicalNameKey("Box-A") in st.value.computerPairing.activeAddReservedCanonicalNames,
        )
        // Open replacement confirmation panel for m-x31 while omitted, then complete detached Add.
        cp.openConfirmPanel("m-x31", expectedHubGen = 311L)
        addGate.complete(
            ComputerCode(
                machine = "m-x31",
                name = "Box A",
                pairUrl = "https://hub-31.example.test/pair/x31",
                expiresAt = System.currentTimeMillis() + 60_000L,
                trust = "pending",
                added = false,
                manager = "mgr-b",
            ),
        )
        ioDispatcher.scheduler.advanceUntilIdle()
        // P1-01(R34): Because the rename Box A -> Box-A diverged from dispatch identity, detached Add
        // must NOT take over the replacement panel, while STILL registering the unresolved transition
        // and transferring the renamed alias for Add exclusion!
        assertEquals("mgr-b", st.value.computerPairing.unresolvedTransitionExpectedById["m-x31"])
        assertTrue(
            "P1-02(R31): Renamed alias must transfer to unresolvedTransitionCanonicalNames",
            SpatialComputerPairingModel.canonicalNameKey("Box-A") in st.value.computerPairing.unresolvedTransitionCanonicalNames,
        )
        // Stale mgr-a reappears -> unresolved transition remains; mgr-b arrives -> clears transition!
        synchronized(rt.hubStorageLock) {
            val rStale = cp.prepareMachinesReconcileLocked(listOf(xRenamed), sourceSocketGen = 1L)
            st.value = rStale(st.value.withMachinesIndexed(listOf(xRenamed)))
        }
        assertEquals("mgr-b", st.value.computerPairing.unresolvedTransitionExpectedById["m-x31"])
        synchronized(rt.hubStorageLock) {
            val rNew = cp.prepareMachinesReconcileLocked(listOf(xNew), sourceSocketGen = 1L)
            st.value = rNew(st.value.withMachinesIndexed(listOf(xNew)))
        }
        assertTrue(st.value.computerPairing.unresolvedTransitionCanonicalNames.isEmpty())

        // 3. P2-02(R31): Distinct newly created added=true computer Y with existing same-name pending X
        //    must NOT falsely register an unresolved transition on Y!
        val addGateDistinct = CompletableDeferred<ComputerCode>()
        val cpDistinct = SpatialComputerPairingCoordinator(
            rt,
            st,
            ioDispatcher = ioDispatcher,
            onRequestLiveRefresh = { refreshCalls.incrementAndGet() },
        ).apply {
            wireOverride = object : SpatialComputerPairingWire {
                override suspend fun roster(): ManagerRoster = roster
                override suspend fun add(name: String, os: ComputerOs, manager: String?): ComputerCode = addGateDistinct.await()
                override suspend fun again(machineId: String): ComputerCode = error("unused")
                override suspend fun machines(): List<Machine> = listOf(xNew)
                override suspend fun confirm(machineId: String) = Unit
                override suspend fun reject(machineId: String) = Unit
            }
            liveSocketGenerationOverrideForTest = { 1L }
            autoLoopEnabled = false
        }
        val xConnected = xNew.copy(online = true, errorCode = null)
        synchronized(rt.hubStorageLock) {
            val r = cpDistinct.prepareMachinesReconcileLocked(listOf(xConnected), sourceSocketGen = 1L)
            st.value = r(st.value.withMachinesIndexed(listOf(xConnected)))
        }
        cpDistinct.openAddPanel(expectedHubGen = 311L)
        ioDispatcher.scheduler.advanceUntilIdle()
        cpDistinct.updateNameDraft("Box-A", expectedHubGen = 311L)
        cpDistinct.selectManager("mgr-b", expectedHubGen = 311L)
        cpDistinct.submitAdd(st.value.computerPairing.sessionToken, expectedHubGen = 311L)
        ioDispatcher.scheduler.runCurrent()
        addGateDistinct.complete(
            ComputerCode(
                machine = "m-y31",
                name = "Box-A",
                pairUrl = "https://hub-31.example.test/pair/y31",
                expiresAt = System.currentTimeMillis() + 60_000L,
                trust = "pending",
                added = true,
                manager = "mgr-b",
            ),
        )
        ioDispatcher.scheduler.advanceUntilIdle()
        assertNull("P2-02(R31): Distinct added=true Y must NOT receive a false transition", st.value.computerPairing.unresolvedTransitionExpectedById["m-y31"])

        // 4. P2-03(R31) & P2-04(R31): Overflow (>64 roster updates) fails closed on absent target and requests refresh!
        val addGateOverflow = CompletableDeferred<ComputerCode>()
        val refreshesBeforeOverflow = refreshCalls.get()
        val cpOverflow = SpatialComputerPairingCoordinator(
            rt,
            st,
            ioDispatcher = ioDispatcher,
            onRequestLiveRefresh = { refreshCalls.incrementAndGet() },
        ).apply {
            wireOverride = object : SpatialComputerPairingWire {
                override suspend fun roster(): ManagerRoster = roster
                override suspend fun add(name: String, os: ComputerOs, manager: String?): ComputerCode = addGateOverflow.await()
                override suspend fun again(machineId: String): ComputerCode = error("unused")
                override suspend fun machines(): List<Machine> = emptyList()
                override suspend fun confirm(machineId: String) = Unit
                override suspend fun reject(machineId: String) = Unit
            }
            liveSocketGenerationOverrideForTest = { 1L }
            autoLoopEnabled = false
        }
        cpOverflow.openAddPanel(expectedHubGen = 311L)
        ioDispatcher.scheduler.advanceUntilIdle()
        cpOverflow.updateNameDraft("OverflowBox", expectedHubGen = 311L)
        cpOverflow.selectManager("mgr-b", expectedHubGen = 311L)
        cpOverflow.submitAdd(st.value.computerPairing.sessionToken, expectedHubGen = 311L)
        ioDispatcher.scheduler.runCurrent()
        synchronized(rt.hubStorageLock) {
            repeat(70) {
                val r = cpOverflow.prepareMachinesReconcileLocked(emptyList(), sourceSocketGen = 1L)
                st.value = r(st.value.withMachinesIndexed(emptyList()))
            }
        }
        addGateOverflow.complete(
            ComputerCode(
                machine = "m-ovf31",
                name = "OverflowBox",
                pairUrl = "https://hub-31.example.test/pair/ovf31",
                expiresAt = System.currentTimeMillis() + 60_000L,
                trust = "pending",
                added = true,
                manager = "mgr-b",
            ),
        )
        ioDispatcher.scheduler.advanceUntilIdle()
        assertNull("P2-03(R31): Overflowed absent Add must fail closed and suppress code", st.value.computerPairing.code)
        assertTrue("P2-04(R31): Suppressed attached Add must request authoritative refresh", refreshCalls.get() > refreshesBeforeOverflow)

        // 5. P2-05(R31): preserveLiveAuthority = true retains existing fresh socket roster authority!
        synchronized(rt.hubStorageLock) {
            val rFresh = cpOverflow.prepareMachinesReconcileLocked(listOf(xNew), sourceSocketGen = 1L)
            st.value = rFresh(st.value.withMachinesIndexed(listOf(xNew)))
            val rLocal = cpOverflow.prepareMachinesReconcileLocked(
                listOf(xNew.copy(name = "Box-Local")),
                sourceSocketGen = null,
                preserveLiveAuthority = true,
            )
            st.value = rLocal(st.value.withMachinesIndexed(listOf(xNew.copy(name = "Box-Local"))))
        }
        val cpConfirmAfterLocal = SpatialComputerPairingCoordinator(rt, st, ioDispatcher = ioDispatcher).apply {
            liveSocketGenerationOverrideForTest = { 1L }
            autoLoopEnabled = false
        }
        synchronized(rt.hubStorageLock) {
            val rFresh2 = cpConfirmAfterLocal.prepareMachinesReconcileLocked(listOf(xNew), sourceSocketGen = 1L)
            st.value = rFresh2(st.value.withMachinesIndexed(listOf(xNew)))
            val rLocal2 = cpConfirmAfterLocal.prepareMachinesReconcileLocked(
                listOf(xNew.copy(name = "Box-Local-2")),
                preserveLiveAuthority = true,
            )
            st.value = rLocal2(st.value.withMachinesIndexed(listOf(xNew.copy(name = "Box-Local-2"))))
            assertEquals(
                "P2-05(R31): Local rename reconciliation must preserve fresh roster authority",
                1L,
                cpConfirmAfterLocal.freshMachineRosterSocketGenForTestLocked(),
            )
        }

        r31Scope.cancel()
    }

    @Test
    fun round32ResetToIdAndBidirectionalRenameAddExclusion() = runBlocking {
        val ioDispatcher = StandardTestDispatcher()
        val r32Scope = CoroutineScope(SupervisorJob() + Dispatchers.Unconfined)
        val xOld = testMachine("box-a", name = "Box A", online = false, trust = "pending", errorCode = "never_connected", manager = "mgr-a")
        val roster = ManagerRoster(
            defaultId = "mgr-a",
            managers = listOf(
                HubManager(id = "mgr-a", name = "Mgr A", online = true),
                HubManager(id = "mgr-b", name = "Mgr B", online = true),
            ),
        )
        val rt = SpatialHubRuntime()
        val st = MutableStateFlow(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("https://hub-32.example.test", "hub-32", ConnectionState.Online),
                hubFeatures = setOf(
                    MachinesAddFeature,
                    MachineTrustFeature,
                    persona.spacepro.state.SpatialMachineManagementModel.FEATURE_MACHINE_RENAME,
                ),
            ).withMachinesIndexed(listOf(xOld)),
        )
        synchronized(rt.hubStorageLock) {
            rt.lifecycleGen = 320L
            rt.hubCoroutineScope = r32Scope
            rt.attachedMachinesWorkbenches.add(1L)
        }
        val renameEntered = CompletableDeferred<Unit>()
        val renameGate = CompletableDeferred<String>()
        val addCalls = java.util.concurrent.atomic.AtomicInteger(0)
        val renameCalls = java.util.concurrent.atomic.AtomicInteger(0)
        lateinit var cp: SpatialComputerPairingCoordinator
        val mm = persona.spacepro.state.SpatialMachineManagementCoordinator(
            hubStorageLock = rt.hubStorageLock,
            state = st,
            defaultScope = r32Scope,
            currentGenLocked = { 320L },
            activeScopeLocked = { r32Scope },
            activeLiveConnectionLocked = { null },
            activeDemoHubLocked = { null },
            isExternalMachineMutationActiveLocked = { id -> cp.isMachineOpActiveLocked(id) },
            isExternalNameReservedLocked = { name -> cp.isNameReservedByPairingLocked(name) },
            onExternalReservationsChangedLocked = { cp.publishExternalReservationsLocked() },
            ioDispatcher = ioDispatcher,
        ).apply {
            wireOverride = object : persona.spacepro.state.SpatialMachineManagementWire {
                override suspend fun reconnect(machineId: String) = Unit
                override suspend fun deploy(machineId: String) = Unit
                override suspend fun rename(machineId: String, name: String): String {
                    renameCalls.incrementAndGet()
                    renameEntered.complete(Unit)
                    return renameGate.await()
                }
                override suspend fun remove(machineId: String) = error("unused")
                override suspend fun herdr(machineId: String) = error("unused")
                override suspend fun startHerdr(machineId: String) = error("unused")
                override suspend fun launchers(machineId: String) = error("unused")
                override suspend fun launcherQuota(machineId: String, name: String, refresh: Boolean) = error("unused")
                override suspend fun gatewayQuotas() = error("unused")
            }
        }
        val addGate = CompletableDeferred<ComputerCode>()
        cp = SpatialComputerPairingCoordinator(
            rt,
            st,
            ioDispatcher = ioDispatcher,
            isExternalMachineMutationActiveLocked = { id -> mm.isRemovalActiveForMachineLocked(id) || mm.isLiveRenameActiveForMachineLocked(id) },
            isExternalMachineNameReservedLocked = { name -> mm.isRemovalActiveForNameLocked(name) || mm.isLiveRenameActiveForNameLocked(name) },
            externalReservedCanonicalNamesLocked = { mm.reservedExternalCanonicalNamesLocked() },
        ).apply {
            wireOverride = object : SpatialComputerPairingWire {
                override suspend fun roster(): ManagerRoster = roster
                override suspend fun add(name: String, os: ComputerOs, manager: String?): ComputerCode {
                    addCalls.incrementAndGet()
                    return addGate.await()
                }
                override suspend fun again(machineId: String): ComputerCode = error("unused")
                override suspend fun machines(): List<Machine> = listOf(xOld)
                override suspend fun confirm(machineId: String) = Unit
                override suspend fun reject(machineId: String) = Unit
            }
            liveSocketGenerationOverrideForTest = { 1L }
            autoLoopEnabled = false
        }

        // P1-01(R32) & P2-04(R32): Reset-to-ID ("") reserves "box-a", publishes externalReservedCanonicalNames,
        // and genuinely blocks Add("box-a") via shared coordinator wiring!
        mm.openRename("box-a", expectedHubGen = 320L, expectedManagerOwner = "mgr-a")
        mm.submitRename("box-a", overrideName = "", expectedHubGen = 320L)
        ioDispatcher.scheduler.runCurrent()
        renameEntered.await()
        assertEquals(1, renameCalls.get())
        assertTrue(
            "P2-04(R32): Reset-to-ID must publish machine ID into externalReservedCanonicalNames",
            SpatialComputerPairingModel.canonicalNameKey("box-a") in st.value.computerPairing.externalReservedCanonicalNames,
        )
        cp.openAddPanel(expectedHubGen = 320L)
        ioDispatcher.scheduler.advanceUntilIdle()
        cp.updateNameDraft("box-a", expectedHubGen = 320L)
        cp.selectManager("mgr-b", expectedHubGen = 320L)
        cp.submitAdd(st.value.computerPairing.sessionToken, expectedHubGen = 320L)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertEquals("P1-01(R32): Reset-to-ID reservation must block conflicting Add on wire", 0, addCalls.get())

        renameGate.complete("box-a")
        ioDispatcher.scheduler.advanceUntilIdle()
        assertTrue(st.value.computerPairing.externalReservedCanonicalNames.isEmpty())

        // P1-02(R32): Active Add for "Box-Dest" blocks concurrent Rename of "box-a" to "Box-Dest"!
        cp.updateNameDraft("Box-Dest", expectedHubGen = 320L)
        cp.selectManager("mgr-b", expectedHubGen = 320L)
        cp.submitAdd(st.value.computerPairing.sessionToken, expectedHubGen = 320L)
        ioDispatcher.scheduler.runCurrent()
        assertEquals(1, addCalls.get())
        mm.openRename("box-a", expectedHubGen = 320L, expectedManagerOwner = "mgr-a")
        mm.submitRename("box-a", overrideName = "Box-Dest", expectedHubGen = 320L)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertEquals("P1-02(R32): Rename into reserved Add destination must stay blocked", 1, renameCalls.get())

        addGate.complete(
            ComputerCode(
                machine = "m-dest",
                name = "Box-Dest",
                pairUrl = "https://hub-32.example.test/pair/dest",
                expiresAt = System.currentTimeMillis() + 60_000L,
                trust = "pending",
                added = true,
                manager = "mgr-b",
            ),
        )
        ioDispatcher.scheduler.advanceUntilIdle()
        r32Scope.cancel()
    }

    @Test
    fun round32DelayedAddReplacementIncarnationAndInitialRowFallback() = runBlocking {
        val ioDispatcher = StandardTestDispatcher()
        val r32Scope = CoroutineScope(SupervisorJob() + Dispatchers.Unconfined)
        val xOld = testMachine("m-x32", name = "Box32", online = false, trust = "pending", errorCode = "never_connected", manager = "mgr-a")
        val roster = ManagerRoster(
            defaultId = "mgr-a",
            managers = listOf(
                HubManager(id = "mgr-a", name = "Mgr A", online = true),
                HubManager(id = "mgr-b", name = "Mgr B", online = true),
            ),
        )
        val rt = SpatialHubRuntime()
        val st = MutableStateFlow(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("https://hub-32.example.test", "hub-32", ConnectionState.Online),
                hubFeatures = setOf(MachinesAddFeature, MachineTrustFeature),
            ).withMachinesIndexed(listOf(xOld)),
        )
        synchronized(rt.hubStorageLock) {
            rt.lifecycleGen = 321L
            rt.hubCoroutineScope = r32Scope
            rt.attachedMachinesWorkbenches.add(1L)
        }
        val addGate1 = CompletableDeferred<ComputerCode>()
        val refreshCalls = java.util.concurrent.atomic.AtomicInteger(0)
        val cp = SpatialComputerPairingCoordinator(
            rt,
            st,
            ioDispatcher = ioDispatcher,
            onRequestLiveRefresh = { refreshCalls.incrementAndGet() },
        ).apply {
            wireOverride = object : SpatialComputerPairingWire {
                override suspend fun roster(): ManagerRoster = roster
                override suspend fun add(name: String, os: ComputerOs, manager: String?): ComputerCode = addGate1.await()
                override suspend fun again(machineId: String): ComputerCode = error("unused")
                override suspend fun machines(): List<Machine> = listOf(xOld)
                override suspend fun confirm(machineId: String) = Unit
                override suspend fun reject(machineId: String) = Unit
            }
            liveSocketGenerationOverrideForTest = { 1L }
            autoLoopEnabled = false
        }

        // 1. P2-01(R32): Omission as the VERY FIRST post-dispatch roster (no observedBefore!) still preserves mgr-a!
        cp.openAddPanel(expectedHubGen = 321L)
        ioDispatcher.scheduler.advanceUntilIdle()
        cp.updateNameDraft("Box32", expectedHubGen = 321L)
        cp.selectManager("mgr-b", expectedHubGen = 321L)
        cp.submitAdd(st.value.computerPairing.sessionToken, expectedHubGen = 321L)
        ioDispatcher.scheduler.runCurrent()
        synchronized(rt.hubStorageLock) {
            val rOmit = cp.prepareMachinesReconcileLocked(emptyList(), sourceSocketGen = 1L)
            st.value = rOmit(st.value.withMachinesIndexed(emptyList()))
        }
        cp.openConfirmPanel("m-x32", expectedHubGen = 321L)
        addGate1.complete(
            ComputerCode(
                machine = "m-x32",
                name = "Box32",
                pairUrl = "https://hub-32.example.test/pair/x32",
                expiresAt = System.currentTimeMillis() + 60_000L,
                trust = "pending",
                added = false,
                manager = "mgr-b",
            ),
        )
        ioDispatcher.scheduler.advanceUntilIdle()
        assertEquals("mgr-a", st.value.computerPairing.panelPendingPreMoveManager)

        // 2. P1-03(R32): Delayed Add A -> omitted -> replacement B sharing same derived ID suppresses code & refreshes!
        val addGate2 = CompletableDeferred<ComputerCode>()
        val cp2 = SpatialComputerPairingCoordinator(
            rt,
            st,
            ioDispatcher = ioDispatcher,
            onRequestLiveRefresh = { refreshCalls.incrementAndGet() },
        ).apply {
            wireOverride = object : SpatialComputerPairingWire {
                override suspend fun roster(): ManagerRoster = roster
                override suspend fun add(name: String, os: ComputerOs, manager: String?): ComputerCode = addGate2.await()
                override suspend fun again(machineId: String): ComputerCode = error("unused")
                override suspend fun machines(): List<Machine> = emptyList()
                override suspend fun confirm(machineId: String) = Unit
                override suspend fun reject(machineId: String) = Unit
            }
            liveSocketGenerationOverrideForTest = { 1L }
            autoLoopEnabled = false
        }
        val aRow = testMachine("m-rep32", name = "Rep32", online = false, trust = "pending", errorCode = "never_connected", manager = "mgr-b")
        val bReplacement = aRow.copy(hostname = "other-host.local", online = true, errorCode = null)
        synchronized(rt.hubStorageLock) {
            val rClear = cp2.prepareMachinesReconcileLocked(emptyList(), sourceSocketGen = 1L)
            st.value = rClear(st.value.withMachinesIndexed(emptyList()))
        }
        cp2.openAddPanel(expectedHubGen = 321L)
        ioDispatcher.scheduler.advanceUntilIdle()
        cp2.updateNameDraft("Rep32", expectedHubGen = 321L)
        cp2.selectManager("mgr-b", expectedHubGen = 321L)
        cp2.submitAdd(st.value.computerPairing.sessionToken, expectedHubGen = 321L)
        ioDispatcher.scheduler.runCurrent()
        val refreshesBefore = refreshCalls.get()
        synchronized(rt.hubStorageLock) {
            val r1 = cp2.prepareMachinesReconcileLocked(listOf(aRow), sourceSocketGen = 1L)
            st.value = r1(st.value.withMachinesIndexed(listOf(aRow)))
            val r2 = cp2.prepareMachinesReconcileLocked(emptyList(), sourceSocketGen = 1L)
            st.value = r2(st.value.withMachinesIndexed(emptyList()))
            val r3 = cp2.prepareMachinesReconcileLocked(listOf(bReplacement), sourceSocketGen = 1L)
            st.value = r3(st.value.withMachinesIndexed(listOf(bReplacement)))
        }
        addGate2.complete(
            ComputerCode(
                machine = "m-rep32",
                name = "Rep32",
                pairUrl = "https://hub-32.example.test/pair/rep32",
                expiresAt = System.currentTimeMillis() + 60_000L,
                trust = "pending",
                added = true,
                manager = "mgr-b",
            ),
        )
        ioDispatcher.scheduler.advanceUntilIdle()
        assertNull("P1-03(R32): Delayed Add must NOT bind replacement computer B after omission", st.value.computerPairing.code)
        assertTrue("P1-03(R32): Suppressed replacement completion must request refresh", refreshCalls.get() > refreshesBefore)
        r32Scope.cancel()
    }

    @Test
    fun round32DistinctAddedTruePublishesAndBracketedPreviewPathPinsCleanly() = runBlocking {
        val ioDispatcher = StandardTestDispatcher()
        val r32Scope = CoroutineScope(SupervisorJob() + Dispatchers.Unconfined)
        val xConnected = testMachine("m-x32c", name = "Dup32", online = true, trust = "pending", errorCode = null, manager = "mgr-a")
        val roster = ManagerRoster(
            defaultId = "mgr-a",
            managers = listOf(
                HubManager(id = "mgr-a", name = "Mgr A", online = true),
                HubManager(id = "mgr-b", name = "Mgr B", online = true),
            ),
        )
        val rt = SpatialHubRuntime()
        val st = MutableStateFlow(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("https://hub-32.example.test", "hub-32", ConnectionState.Online),
                hubFeatures = setOf(MachinesAddFeature, MachineTrustFeature),
            ).withMachinesIndexed(listOf(xConnected)),
        )
        synchronized(rt.hubStorageLock) {
            rt.lifecycleGen = 322L
            rt.hubCoroutineScope = r32Scope
            rt.attachedMachinesWorkbenches.add(1L)
        }
        val cp = SpatialComputerPairingCoordinator(rt, st, ioDispatcher = ioDispatcher).apply {
            wireOverride = object : SpatialComputerPairingWire {
                override suspend fun roster(): ManagerRoster = roster
                override suspend fun add(name: String, os: ComputerOs, manager: String?): ComputerCode =
                    ComputerCode(
                        machine = "m-y32",
                        name = "Dup32",
                        pairUrl = "https://hub-32.example.test/pair/y32",
                        expiresAt = System.currentTimeMillis() + 60_000L,
                        trust = "pending",
                        added = true,
                        manager = "mgr-b",
                    )
                override suspend fun again(machineId: String): ComputerCode = error("unused")
                override suspend fun machines(): List<Machine> = listOf(xConnected)
                override suspend fun confirm(machineId: String) = Unit
                override suspend fun reject(machineId: String) = Unit
            }
            liveSocketGenerationOverrideForTest = { 1L }
            autoLoopEnabled = false
        }
        cp.openAddPanel(expectedHubGen = 322L)
        ioDispatcher.scheduler.advanceUntilIdle()
        cp.updateNameDraft("Dup32", expectedHubGen = 322L)
        cp.selectManager("mgr-b", expectedHubGen = 322L)
        cp.submitAdd(st.value.computerPairing.sessionToken, expectedHubGen = 322L)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertEquals("m-y32", st.value.computerPairing.code?.machine)
        assertNull(st.value.computerPairing.unresolvedTransitionExpectedById["m-y32"])

        // P2-05(R32): Bracketed preview path admitted by normalizePreviewPath pins cleanly to 127.0.0.1!
        val norm = SpatialPortPreviewModel.normalizePreviewPath("/docs/[slug]")
        assertEquals("/docs/[slug]", norm)
        val pinned = SpatialPortPreviewModel.pinForwardedLoopbackToIpv4("http://localhost:45173$norm")
        assertNotNull("P2-05(R32): Bracketed path must pin cleanly without URI failure", pinned)
        assertEquals(45173, pinned!!.second)
        assertTrue(pinned.first.startsWith("http://127.0.0.1:45173/docs/"))
        assertTrue(SpatialPortPreviewModel.isAllowedForwardedLoopbackUrl(pinned.first, 45173))

        r32Scope.cancel()
    }

    @Test
    fun round32OversizedDemoRetireAndSimulatedJoinRepublishReservedNames() = runBlocking {
        // P2-05(R33): Hold ONLY the original Add worker's ioDispatcher block suspended via a tiny
        // delegating dispatcher so simulated join deterministically commits FIRST while Add is paused!
        val pendingAddRuns = java.util.ArrayDeque<Runnable>()
        var holdFirstDispatch = true
        val gatedIo = object : kotlinx.coroutines.CoroutineDispatcher() {
            override fun dispatch(context: kotlin.coroutines.CoroutineContext, block: Runnable) {
                if (holdFirstDispatch) {
                    holdFirstDispatch = false
                    pendingAddRuns.add(block)
                } else {
                    block.run()
                }
            }
        }
        val r32Scope = CoroutineScope(SupervisorJob() + Dispatchers.Unconfined)
        val initialMachines = (1..70).map { i ->
            testMachine("m-demo-$i", name = "Demo-$i", online = true, trust = "confirmed")
        }
        val rt = SpatialHubRuntime()
        val st = MutableStateFlow(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Demo,
                hubFeatures = setOf(MachinesAddFeature, MachineTrustFeature),
            ).withMachinesIndexed(initialMachines),
        )
        synchronized(rt.hubStorageLock) {
            rt.lifecycleGen = 323L
            rt.hubCoroutineScope = r32Scope
            rt.attachedMachinesWorkbenches.add(1L)
        }
        val cp = SpatialComputerPairingCoordinator(rt, st, ioDispatcher = gatedIo).apply {
            autoLoopEnabled = false
        }
        cp.openAddPanel(expectedHubGen = 323L)
        cp.updateNameDraft("NewDemo32", expectedHubGen = 323L)
        cp.submitAdd(st.value.computerPairing.sessionToken, expectedHubGen = 323L)
        val demoId = st.value.computerPairing.code!!.machine
        assertEquals("Original Add worker must be held before committing", 1, pendingAddRuns.size)
        assertTrue(
            "Oversized Demo Add must publish activeAddReservedCanonicalNames immediately",
            SpatialComputerPairingModel.canonicalNameKey("NewDemo32") in st.value.computerPairing.activeAddReservedCanonicalNames,
        )
        cp.simulateDemoComputerJoined(expectedHubGen = 323L)
        assertTrue("Simulated join must commit online row first", st.value.machineById[demoId]?.online == true)
        assertTrue("Simulated join must set joinedOnline = true", st.value.computerPairing.joinedOnline)
        assertTrue(
            "R31-8/P2-06(R31): Simulated join retiring oversized Demo reservation must republish empty set",
            st.value.computerPairing.activeAddReservedCanonicalNames.isEmpty(),
        )
        // Now release original delayed Add worker -> must NOT overwrite the joined online row!
        while (pendingAddRuns.isNotEmpty()) {
            pendingAddRuns.removeFirst().run()
        }
        assertTrue("Delayed Add worker must NOT overwrite joined online row", st.value.machineById[demoId]?.online == true)
        assertTrue(st.value.computerPairing.activeAddReservedCanonicalNames.isEmpty())
        r32Scope.cancel()
    }

    @Test
    fun round33OverflowListedDeferredIdentityReincarnationApostropheRedactionAndRenameFeedback() = runBlocking {
        val ioDispatcher = StandardTestDispatcher()
        val r33Scope = CoroutineScope(SupervisorJob() + Dispatchers.Unconfined)

        // 1. P1-04(R33): Apostrophe inside URI password must NEVER leak credential suffix!
        val redacted = SpatialMachineManagementModel.redactErrorText(
            "connect failed https://alice:s'ecretPass99@internal.example.test/api/v1/machines",
        )
        assertNotNull(redacted)
        assertFalse("P1-04(R33): Password prefix must be redacted", redacted!!.contains("s'ecret"))
        assertFalse("P1-04(R33): Password suffix after apostrophe must be redacted", redacted.contains("ecretPass99"))
        assertFalse("P1-04(R33): Internal host must be redacted", redacted.contains("internal.example.test"))

        val roster = ManagerRoster(
            defaultId = "mgr-a",
            managers = listOf(
                HubManager(id = "mgr-a", name = "Mgr A", online = true),
                HubManager(id = "mgr-b", name = "Mgr B", online = true),
            ),
        )
        val aOld = testMachine("m-r33", name = "Box33", online = false, trust = "pending", errorCode = "never_connected", hostname = "orig-host.local", manager = "mgr-a")
        val rt = SpatialHubRuntime()
        val st = MutableStateFlow(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("https://hub-33.example.test", "hub-33", ConnectionState.Online),
                hubFeatures = setOf(
                    MachinesAddFeature,
                    MachineTrustFeature,
                    SpatialMachineManagementModel.FEATURE_MACHINE_RENAME,
                ),
            ).withMachinesIndexed(listOf(aOld)),
        )
        synchronized(rt.hubStorageLock) {
            rt.lifecycleGen = 330L
            rt.hubCoroutineScope = r33Scope
            rt.attachedMachinesWorkbenches.add(1L)
        }
        val refreshCalls = java.util.concurrent.atomic.AtomicInteger(0)

        // 2. P1-01(R33): Overflowed Add MUST fail closed even when target is still listed!
        val addGateOvf = CompletableDeferred<ComputerCode>()
        val cpOvf = SpatialComputerPairingCoordinator(rt, st, ioDispatcher = ioDispatcher, onRequestLiveRefresh = { refreshCalls.incrementAndGet() }).apply {
            wireOverride = object : SpatialComputerPairingWire {
                override suspend fun roster(): ManagerRoster = roster
                override suspend fun add(name: String, os: ComputerOs, manager: String?): ComputerCode = addGateOvf.await()
                override suspend fun again(machineId: String): ComputerCode = error("unused")
                override suspend fun machines(): List<Machine> = listOf(aOld)
                override suspend fun confirm(machineId: String) = Unit
                override suspend fun reject(machineId: String) = Unit
            }
            liveSocketGenerationOverrideForTest = { 1L }
            autoLoopEnabled = false
        }
        cpOvf.openAddPanel(expectedHubGen = 330L)
        ioDispatcher.scheduler.advanceUntilIdle()
        cpOvf.updateNameDraft("Box33", expectedHubGen = 330L)
        cpOvf.selectManager("mgr-a", expectedHubGen = 330L)
        cpOvf.submitAdd(st.value.computerPairing.sessionToken, expectedHubGen = 330L)
        ioDispatcher.scheduler.runCurrent()
        val refBeforeOvf = refreshCalls.get()
        synchronized(rt.hubStorageLock) {
            repeat(70) {
                val r = cpOvf.prepareMachinesReconcileLocked(listOf(aOld), sourceSocketGen = 1L)
                st.value = r(st.value.withMachinesIndexed(listOf(aOld)))
            }
        }
        addGateOvf.complete(
            ComputerCode(
                machine = "m-r33",
                name = "Box33",
                pairUrl = "https://hub-33.example.test/pair/ovf",
                expiresAt = System.currentTimeMillis() + 60_000L,
                trust = "pending",
                added = false,
                manager = "mgr-a",
            ),
        )
        ioDispatcher.scheduler.advanceUntilIdle()
        assertNull("P1-01(R33): Overflowed listed Add must fail closed", st.value.computerPairing.code)
        assertTrue(refreshCalls.get() > refBeforeOvf)

        // 3. P1-02(R33): Deferred manager move rejects incompatible replacement under expected manager!
        val addGateMove = CompletableDeferred<ComputerCode>()
        val cpMove = SpatialComputerPairingCoordinator(rt, st, ioDispatcher = ioDispatcher).apply {
            wireOverride = object : SpatialComputerPairingWire {
                override suspend fun roster(): ManagerRoster = roster
                override suspend fun add(name: String, os: ComputerOs, manager: String?): ComputerCode = addGateMove.await()
                override suspend fun again(machineId: String): ComputerCode = error("unused")
                override suspend fun machines(): List<Machine> = listOf(aOld)
                override suspend fun confirm(machineId: String) = Unit
                override suspend fun reject(machineId: String) = Unit
            }
            liveSocketGenerationOverrideForTest = { 1L }
            autoLoopEnabled = false
        }
        cpMove.openAddPanel(expectedHubGen = 330L)
        ioDispatcher.scheduler.advanceUntilIdle()
        cpMove.updateNameDraft("Box33", expectedHubGen = 330L)
        cpMove.selectManager("mgr-b", expectedHubGen = 330L)
        cpMove.submitAdd(st.value.computerPairing.sessionToken, expectedHubGen = 330L)
        ioDispatcher.scheduler.runCurrent()
        addGateMove.complete(
            ComputerCode(
                machine = "m-r33",
                name = "Box33",
                pairUrl = "https://hub-33.example.test/pair/mv",
                expiresAt = System.currentTimeMillis() + 60_000L,
                trust = "pending",
                added = false,
                manager = "mgr-b",
            ),
        )
        ioDispatcher.scheduler.advanceUntilIdle()
        assertEquals("mgr-b", st.value.computerPairing.panelPendingExpectedManager)
        val divergedB = aOld.copy(manager = "mgr-b", hostname = "foreign-host.local", online = true, errorCode = null)
        synchronized(rt.hubStorageLock) {
            val rDiv = cpMove.prepareMachinesReconcileLocked(listOf(divergedB), sourceSocketGen = 1L)
            st.value = rDiv(st.value.withMachinesIndexed(listOf(divergedB)))
        }
        assertTrue("P1-02(R33): Incompatible replacement under expected manager must lose continuity", st.value.computerPairing.panelContinuityLost)

        // 4. P1-03(R33): pending -> confirmed -> pending reincarnation rejects delayed Add completion!
        val addGateInc = CompletableDeferred<ComputerCode>()
        val cpInc = SpatialComputerPairingCoordinator(rt, st, ioDispatcher = ioDispatcher, onRequestLiveRefresh = { refreshCalls.incrementAndGet() }).apply {
            wireOverride = object : SpatialComputerPairingWire {
                override suspend fun roster(): ManagerRoster = roster
                override suspend fun add(name: String, os: ComputerOs, manager: String?): ComputerCode = addGateInc.await()
                override suspend fun again(machineId: String): ComputerCode = error("unused")
                override suspend fun machines(): List<Machine> = listOf(aOld)
                override suspend fun confirm(machineId: String) = Unit
                override suspend fun reject(machineId: String) = Unit
            }
            liveSocketGenerationOverrideForTest = { 1L }
            autoLoopEnabled = false
        }
        synchronized(rt.hubStorageLock) {
            val rReset = cpInc.prepareMachinesReconcileLocked(listOf(aOld), sourceSocketGen = 1L)
            st.value = rReset(st.value.withMachinesIndexed(listOf(aOld)))
        }
        cpInc.openAddPanel(expectedHubGen = 330L)
        ioDispatcher.scheduler.advanceUntilIdle()
        cpInc.updateNameDraft("Box33", expectedHubGen = 330L)
        cpInc.selectManager("mgr-a", expectedHubGen = 330L)
        cpInc.submitAdd(st.value.computerPairing.sessionToken, expectedHubGen = 330L)
        ioDispatcher.scheduler.runCurrent()
        val aConfirmed = aOld.copy(trust = "confirmed", online = true, errorCode = null)
        val bPendingSame = aOld.copy(trust = "pending", online = true, errorCode = null)
        synchronized(rt.hubStorageLock) {
            val r1 = cpInc.prepareMachinesReconcileLocked(listOf(aConfirmed), sourceSocketGen = 1L)
            st.value = r1(st.value.withMachinesIndexed(listOf(aConfirmed)))
            val r2 = cpInc.prepareMachinesReconcileLocked(listOf(bPendingSame), sourceSocketGen = 1L)
            st.value = r2(st.value.withMachinesIndexed(listOf(bPendingSame)))
        }
        addGateInc.complete(
            ComputerCode(
                machine = "m-r33",
                name = "Box33",
                pairUrl = "https://hub-33.example.test/pair/inc",
                expiresAt = System.currentTimeMillis() + 60_000L,
                trust = "pending",
                added = false,
                manager = "mgr-a",
            ),
        )
        ioDispatcher.scheduler.advanceUntilIdle()
        assertNull("P1-03(R33): pending->confirmed->pending reincarnation must suppress delayed Add", st.value.computerPairing.code)

        // 5. P2-04(R33): Conflicting Rename sets destinationReserved = true while preserving draft!
        val mm = persona.spacepro.state.SpatialMachineManagementCoordinator(
            hubStorageLock = rt.hubStorageLock,
            state = st,
            defaultScope = r33Scope,
            currentGenLocked = { 330L },
            activeScopeLocked = { r33Scope },
            activeLiveConnectionLocked = { null },
            activeDemoHubLocked = { null },
            isExternalNameReservedLocked = { name -> name == "Reserved-Dest" },
            ioDispatcher = ioDispatcher,
        )
        mm.openRename("m-r33", expectedHubGen = 330L, expectedManagerOwner = "mgr-a")
        mm.submitRename("m-r33", overrideName = "Reserved-Dest", expectedHubGen = 330L)
        assertTrue(st.value.machineManagement.renameDraft?.destinationReserved == true)
        assertEquals("Box33", st.value.machineManagement.renameDraft?.draftName)

        r33Scope.cancel()
    }

    @Test
    fun round34DetachedLossMovePartialMetaPostCompleteReincarnationEncodedRedactionAndResetPreserve() = runBlocking {
        val ioDispatcher = StandardTestDispatcher()
        val r34Scope = CoroutineScope(SupervisorJob() + Dispatchers.Unconfined)

        // 1. P1-04(R34): Relative encoded signature param with apostrophe AND percent-encoded credential URI!
        val relRedacted = SpatialMachineManagementModel.redactErrorText(
            "failed GET /file?%73ig=abc'defSecret99&ok=1",
        )
        assertNotNull(relRedacted)
        assertFalse("P1-04(R34): Encoded relative sig suffix after apostrophe must not leak", relRedacted!!.contains("defSecret99"))
        assertFalse(relRedacted.contains("abc'def"))
        val encRedacted = SpatialMachineManagementModel.redactErrorText(
            "err https%3A%2F%2Falice%3AsuperPass88%40internal.example.test%2Fapi",
        )
        assertNotNull(encRedacted)
        assertFalse("P1-04(R34): Percent-encoded credential URI must not leak password", encRedacted!!.contains("superPass88"))
        val dblRedacted = SpatialMachineManagementModel.redactErrorText(
            "err https%253A%252F%252Fbob%253AdblPass77%2540internal.example.test%252Fapi",
        )
        assertNotNull(dblRedacted)
        assertFalse("P1-04(R34): Double-encoded credential URI must not leak password", dblRedacted!!.contains("dblPass77"))

        val roster = ManagerRoster(
            defaultId = "mgr-a",
            managers = listOf(
                HubManager(id = "mgr-a", name = "Mgr A", online = true),
                HubManager(id = "mgr-b", name = "Mgr B", online = true),
            ),
        )
        val xOrig = testMachine(
            "m-r34",
            name = "Box34",
            online = false,
            trust = "pending",
            errorCode = "never_connected",
            hostname = "original.local",
            manager = "mgr-a",
        )
        val rt = SpatialHubRuntime()
        val st = MutableStateFlow(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("https://hub-34.example.test", "hub-34", ConnectionState.Online),
                hubFeatures = setOf(
                    MachinesAddFeature,
                    MachineTrustFeature,
                    SpatialMachineManagementModel.FEATURE_MACHINE_RENAME,
                ),
            ).withMachinesIndexed(listOf(xOrig)),
        )
        synchronized(rt.hubStorageLock) {
            rt.lifecycleGen = 340L
            rt.hubCoroutineScope = r34Scope
            rt.attachedMachinesWorkbenches.add(1L)
        }

        // 2. P1-01(R34): Detached Add NEVER clears established panelContinuityLost on replacement panel!
        val addGate1 = CompletableDeferred<ComputerCode>()
        val cp1 = SpatialComputerPairingCoordinator(rt, st, ioDispatcher = ioDispatcher).apply {
            wireOverride = object : SpatialComputerPairingWire {
                override suspend fun roster(): ManagerRoster = roster
                override suspend fun add(name: String, os: ComputerOs, manager: String?): ComputerCode = addGate1.await()
                override suspend fun again(machineId: String): ComputerCode = error("unused")
                override suspend fun machines(): List<Machine> = listOf(xOrig)
                override suspend fun confirm(machineId: String) = Unit
                override suspend fun reject(machineId: String) = Unit
            }
            liveSocketGenerationOverrideForTest = { 1L }
            autoLoopEnabled = false
        }
        cp1.openAddPanel(expectedHubGen = 340L)
        ioDispatcher.scheduler.advanceUntilIdle()
        cp1.updateNameDraft("Box34", expectedHubGen = 340L)
        cp1.selectManager("mgr-b", expectedHubGen = 340L)
        cp1.submitAdd(st.value.computerPairing.sessionToken, expectedHubGen = 340L)
        ioDispatcher.scheduler.runCurrent()
        cp1.openConfirmPanel("m-r34", expectedHubGen = 340L)
        // Lose continuity on confirmation panel (disappear + reappear as replacement).
        val xReplacement = xOrig.copy(hostname = "replacement.local", online = true, errorCode = null)
        synchronized(rt.hubStorageLock) {
            val rOmit = cp1.prepareMachinesReconcileLocked(emptyList(), sourceSocketGen = 1L)
            st.value = rOmit(st.value.withMachinesIndexed(emptyList()))
            val rRep = cp1.prepareMachinesReconcileLocked(listOf(xReplacement), sourceSocketGen = 1L)
            st.value = rRep(st.value.withMachinesIndexed(listOf(xReplacement)))
        }
        assertTrue(st.value.computerPairing.panelContinuityLost)
        addGate1.complete(
            ComputerCode(
                machine = "m-r34",
                name = "Box34",
                pairUrl = "https://hub-34.example.test/pair/r34-1",
                expiresAt = System.currentTimeMillis() + 60_000L,
                trust = "pending",
                added = false,
                manager = "mgr-b",
            ),
        )
        ioDispatcher.scheduler.advanceUntilIdle()
        assertTrue("P1-01(R34): Detached Add completion must NOT clear established panelContinuityLost", st.value.computerPairing.panelContinuityLost)

        // 3. P1-02(R34): Partial mgr-b roster (hostname = null) preserves original.local so later replacement.local fails closed!
        val addGate2 = CompletableDeferred<ComputerCode>()
        val cp2 = SpatialComputerPairingCoordinator(rt, st, ioDispatcher = ioDispatcher).apply {
            wireOverride = object : SpatialComputerPairingWire {
                override suspend fun roster(): ManagerRoster = roster
                override suspend fun add(name: String, os: ComputerOs, manager: String?): ComputerCode = addGate2.await()
                override suspend fun again(machineId: String): ComputerCode = error("unused")
                override suspend fun machines(): List<Machine> = listOf(xOrig)
                override suspend fun confirm(machineId: String) = Unit
                override suspend fun reject(machineId: String) = Unit
            }
            liveSocketGenerationOverrideForTest = { 1L }
            autoLoopEnabled = false
        }
        synchronized(rt.hubStorageLock) {
            val rReset = cp2.prepareMachinesReconcileLocked(listOf(xOrig), sourceSocketGen = 1L)
            st.value = rReset(st.value.withMachinesIndexed(listOf(xOrig)))
        }
        cp2.openAddPanel(expectedHubGen = 340L)
        ioDispatcher.scheduler.advanceUntilIdle()
        cp2.updateNameDraft("Box34", expectedHubGen = 340L)
        cp2.selectManager("mgr-b", expectedHubGen = 340L)
        cp2.submitAdd(st.value.computerPairing.sessionToken, expectedHubGen = 340L)
        ioDispatcher.scheduler.runCurrent()
        addGate2.complete(
            ComputerCode(
                machine = "m-r34",
                name = "Box34",
                pairUrl = "https://hub-34.example.test/pair/r34-2",
                expiresAt = System.currentTimeMillis() + 60_000L,
                trust = "pending",
                added = false,
                manager = "mgr-b",
            ),
        )
        ioDispatcher.scheduler.advanceUntilIdle()
        val xPartialB = xOrig.copy(manager = "mgr-b", hostname = null)
        val xForeignB = xOrig.copy(manager = "mgr-b", hostname = "replacement.local", online = true, errorCode = null)
        synchronized(rt.hubStorageLock) {
            val rPartial = cp2.prepareMachinesReconcileLocked(listOf(xPartialB), sourceSocketGen = 1L)
            st.value = rPartial(st.value.withMachinesIndexed(listOf(xPartialB)))
            assertFalse(st.value.computerPairing.panelContinuityLost)
            val rForeign = cp2.prepareMachinesReconcileLocked(listOf(xForeignB), sourceSocketGen = 1L)
            st.value = rForeign(st.value.withMachinesIndexed(listOf(xForeignB)))
        }
        assertTrue("P1-02(R34): Retained hostname must reject replacement.local even after partial null-hostname roster", st.value.computerPairing.panelContinuityLost)

        // 4. P1-03(R34): Confirmed BEFORE Add completion -> later pending row under same ID loses continuity!
        val addGate3 = CompletableDeferred<ComputerCode>()
        val cp3 = SpatialComputerPairingCoordinator(rt, st, ioDispatcher = ioDispatcher).apply {
            wireOverride = object : SpatialComputerPairingWire {
                override suspend fun roster(): ManagerRoster = roster
                override suspend fun add(name: String, os: ComputerOs, manager: String?): ComputerCode = addGate3.await()
                override suspend fun again(machineId: String): ComputerCode = error("unused")
                override suspend fun machines(): List<Machine> = listOf(xOrig)
                override suspend fun confirm(machineId: String) = Unit
                override suspend fun reject(machineId: String) = Unit
            }
            liveSocketGenerationOverrideForTest = { 1L }
            autoLoopEnabled = false
        }
        val xConfirmed = xOrig.copy(trust = "confirmed", online = true, errorCode = null)
        synchronized(rt.hubStorageLock) {
            val rReset = cp3.prepareMachinesReconcileLocked(listOf(xOrig), sourceSocketGen = 1L)
            st.value = rReset(st.value.withMachinesIndexed(listOf(xOrig)))
        }
        cp3.openAddPanel(expectedHubGen = 340L)
        ioDispatcher.scheduler.advanceUntilIdle()
        cp3.updateNameDraft("Box34", expectedHubGen = 340L)
        cp3.selectManager("mgr-a", expectedHubGen = 340L)
        cp3.submitAdd(st.value.computerPairing.sessionToken, expectedHubGen = 340L)
        ioDispatcher.scheduler.runCurrent()
        // Complete while confirmed, then deliver a new pending row under the same ID!
        synchronized(rt.hubStorageLock) {
            val rConf = cp3.prepareMachinesReconcileLocked(listOf(xConfirmed), sourceSocketGen = 1L)
            st.value = rConf(st.value.withMachinesIndexed(listOf(xConfirmed)))
        }
        addGate3.complete(
            ComputerCode(
                machine = "m-r34",
                name = "Box34",
                pairUrl = "https://hub-34.example.test/pair/r34-3",
                expiresAt = System.currentTimeMillis() + 60_000L,
                trust = "pending",
                added = false,
                manager = "mgr-a",
            ),
        )
        ioDispatcher.scheduler.advanceUntilIdle()
        synchronized(rt.hubStorageLock) {
            val rReinc = cp3.prepareMachinesReconcileLocked(listOf(xOrig.copy(online = true, errorCode = null)), sourceSocketGen = 1L)
            st.value = rReinc(st.value.withMachinesIndexed(listOf(xOrig.copy(online = true, errorCode = null))))
        }
        assertTrue("P1-03(R34): Pending row after pre-completion confirmation must lose continuity", st.value.computerPairing.panelContinuityLost)

        // 5. P2-04(R34): Rejected Reset-to-ID ("") preserves existing typed draftName!
        val mm = persona.spacepro.state.SpatialMachineManagementCoordinator(
            hubStorageLock = rt.hubStorageLock,
            state = st,
            defaultScope = r34Scope,
            currentGenLocked = { 340L },
            activeScopeLocked = { r34Scope },
            activeLiveConnectionLocked = { null },
            activeDemoHubLocked = { null },
            isExternalNameReservedLocked = { name -> name == "m-r34" },
            ioDispatcher = ioDispatcher,
        )
        mm.openRename("m-r34", expectedHubGen = 340L, expectedManagerOwner = "mgr-a")
        mm.updateRenameDraft("m-r34", "KeepMyDraft")
        mm.submitRename("m-r34", overrideName = "", expectedHubGen = 340L)
        assertTrue(st.value.machineManagement.renameDraft?.destinationReserved == true)
        assertEquals("P2-04(R34): Rejected Reset-to-ID must NOT overwrite typed draftName", "KeepMyDraft", st.value.machineManagement.renameDraft?.draftName)

        r34Scope.cancel()
    }

    @Test
    fun round35EnrichedAttachMoveMonotonicNeverConnectedDetachedConfirmWhitespaceKeyTicketAndQueuedReset() = runBlocking {
        val ioDispatcher = StandardTestDispatcher()
        val r35Scope = CoroutineScope(SupervisorJob() + Dispatchers.Unconfined)

        // 1. P1-04(R35) & P1-05(R35): Preserve whitespace with `%` + `Bearer` AND redact `key`/`ticket` with apostrophe!
        val wsRedacted = SpatialMachineManagementModel.redactErrorText("ratio 50% failed Bearer topSecretToken99")
        assertNotNull(wsRedacted)
        assertFalse("P1-04(R35): Whitespace around Bearer must survive so secret is redacted", wsRedacted!!.contains("topSecretToken99"))
        assertTrue("P1-04(R35): Readability whitespace must survive", wsRedacted.contains("ratio 50% failed"))
        val keyRedacted = SpatialMachineManagementModel.redactErrorText("GET /ws?%6bey=foo'barSecretKey88&ok=1")
        assertNotNull(keyRedacted)
        assertFalse("P1-05(R35): Encoded key with apostrophe must not leak suffix", keyRedacted!!.contains("barSecretKey88"))
        val ticketRedacted = SpatialMachineManagementModel.redactErrorText("GET /open?ticket=t'ktSecret77&ok=1")
        assertNotNull(ticketRedacted)
        assertFalse("P1-05(R35): ticket with apostrophe must not leak suffix", ticketRedacted!!.contains("ktSecret77"))

        val roster = ManagerRoster(
            defaultId = "mgr-a",
            managers = listOf(
                HubManager(id = "mgr-a", name = "Mgr A", online = true),
                HubManager(id = "mgr-b", name = "Mgr B", online = true),
            ),
        )
        val xNoHost = testMachine("m-r35", name = "Box35", online = false, trust = "pending", errorCode = "never_connected", hostname = null, manager = "mgr-a")
        val xWithHost = xNoHost.copy(hostname = "real-35.local")
        val rt = SpatialHubRuntime()
        val st = MutableStateFlow(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("https://hub-35.example.test", "hub-35", ConnectionState.Online),
                hubFeatures = setOf(
                    MachinesAddFeature,
                    MachineTrustFeature,
                    SpatialMachineManagementModel.FEATURE_MACHINE_RENAME,
                ),
            ).withMachinesIndexed(listOf(xNoHost)),
        )
        synchronized(rt.hubStorageLock) {
            rt.lifecycleGen = 350L
            rt.hubCoroutineScope = r35Scope
            rt.attachedMachinesWorkbenches.add(1L)
        }

        // 2. P1-01(R35): Intermediate-only hostname survives attached Add completion + partial mgr-b roster!
        val addGate1 = CompletableDeferred<ComputerCode>()
        val cp1 = SpatialComputerPairingCoordinator(rt, st, ioDispatcher = ioDispatcher).apply {
            wireOverride = object : SpatialComputerPairingWire {
                override suspend fun roster(): ManagerRoster = roster
                override suspend fun add(name: String, os: ComputerOs, manager: String?): ComputerCode = addGate1.await()
                override suspend fun again(machineId: String): ComputerCode = error("unused")
                override suspend fun machines(): List<Machine> = listOf(xNoHost)
                override suspend fun confirm(machineId: String) = Unit
                override suspend fun reject(machineId: String) = Unit
            }
            liveSocketGenerationOverrideForTest = { 1L }
            autoLoopEnabled = false
        }
        cp1.openAddPanel(expectedHubGen = 350L)
        ioDispatcher.scheduler.advanceUntilIdle()
        cp1.updateNameDraft("Box35", expectedHubGen = 350L)
        cp1.selectManager("mgr-b", expectedHubGen = 350L)
        cp1.submitAdd(st.value.computerPairing.sessionToken, expectedHubGen = 350L)
        ioDispatcher.scheduler.runCurrent()
        // Establish hostname in intermediate roster, then downgrade back to null hostname before Add completes!
        synchronized(rt.hubStorageLock) {
            val r1 = cp1.prepareMachinesReconcileLocked(listOf(xWithHost), sourceSocketGen = 1L)
            st.value = r1(st.value.withMachinesIndexed(listOf(xWithHost)))
            val r2 = cp1.prepareMachinesReconcileLocked(listOf(xNoHost), sourceSocketGen = 1L)
            st.value = r2(st.value.withMachinesIndexed(listOf(xNoHost)))
        }
        addGate1.complete(
            ComputerCode(
                machine = "m-r35",
                name = "Box35",
                pairUrl = "https://hub-35.example.test/pair/r35-1",
                expiresAt = System.currentTimeMillis() + 60_000L,
                trust = "pending",
                added = false,
                manager = "mgr-b",
            ),
        )
        ioDispatcher.scheduler.advanceUntilIdle()
        val xPartialB = xNoHost.copy(manager = "mgr-b", hostname = null)
        val xForeignB = xNoHost.copy(manager = "mgr-b", hostname = "evil-35.local", online = true, errorCode = null)
        synchronized(rt.hubStorageLock) {
            val rB = cp1.prepareMachinesReconcileLocked(listOf(xPartialB), sourceSocketGen = 1L)
            st.value = rB(st.value.withMachinesIndexed(listOf(xPartialB)))
            assertFalse(st.value.computerPairing.panelContinuityLost)
            val rEvil = cp1.prepareMachinesReconcileLocked(listOf(xForeignB), sourceSocketGen = 1L)
            st.value = rEvil(st.value.withMachinesIndexed(listOf(xForeignB)))
        }
        assertTrue("P1-01(R35): Intermediate-only hostname must survive attached Add move registration", st.value.computerPairing.panelContinuityLost)

        // 3. P1-02(R35): Connected row retiring never_connected is monotonic across move registration!
        val addGate2 = CompletableDeferred<ComputerCode>()
        val cp2 = SpatialComputerPairingCoordinator(rt, st, ioDispatcher = ioDispatcher).apply {
            wireOverride = object : SpatialComputerPairingWire {
                override suspend fun roster(): ManagerRoster = roster
                override suspend fun add(name: String, os: ComputerOs, manager: String?): ComputerCode = addGate2.await()
                override suspend fun again(machineId: String): ComputerCode = error("unused")
                override suspend fun machines(): List<Machine> = listOf(xWithHost)
                override suspend fun confirm(machineId: String) = Unit
                override suspend fun reject(machineId: String) = Unit
            }
            liveSocketGenerationOverrideForTest = { 1L }
            autoLoopEnabled = false
        }
        synchronized(rt.hubStorageLock) {
            val r0 = cp2.prepareMachinesReconcileLocked(listOf(xWithHost), sourceSocketGen = 1L)
            st.value = r0(st.value.withMachinesIndexed(listOf(xWithHost)))
        }
        cp2.openAddPanel(expectedHubGen = 350L)
        ioDispatcher.scheduler.advanceUntilIdle()
        cp2.updateNameDraft("Box35", expectedHubGen = 350L)
        cp2.selectManager("mgr-b", expectedHubGen = 350L)
        cp2.submitAdd(st.value.computerPairing.sessionToken, expectedHubGen = 350L)
        ioDispatcher.scheduler.runCurrent()
        val xConnected = xWithHost.copy(online = true, errorCode = null)
        synchronized(rt.hubStorageLock) {
            val rConn = cp2.prepareMachinesReconcileLocked(listOf(xConnected), sourceSocketGen = 1L)
            st.value = rConn(st.value.withMachinesIndexed(listOf(xConnected)))
        }
        addGate2.complete(
            ComputerCode(
                machine = "m-r35",
                name = "Box35",
                pairUrl = "https://hub-35.example.test/pair/r35-2",
                expiresAt = System.currentTimeMillis() + 60_000L,
                trust = "pending",
                added = false,
                manager = "mgr-b",
            ),
        )
        ioDispatcher.scheduler.advanceUntilIdle()
        val xRegressedB = xWithHost.copy(manager = "mgr-b", online = false, errorCode = "never_connected")
        synchronized(rt.hubStorageLock) {
            val rReg = cp2.prepareMachinesReconcileLocked(listOf(xRegressedB), sourceSocketGen = 1L)
            st.value = rReg(st.value.withMachinesIndexed(listOf(xRegressedB)))
        }
        assertTrue("P1-02(R35): Regressing back to never_connected after connecting must lose continuity", st.value.computerPairing.panelContinuityLost)

        // 4. P1-03(R35): Detached confirmation preserved across deferred move arrival!
        val addGate3 = CompletableDeferred<ComputerCode>()
        val cp3 = SpatialComputerPairingCoordinator(rt, st, ioDispatcher = ioDispatcher).apply {
            wireOverride = object : SpatialComputerPairingWire {
                override suspend fun roster(): ManagerRoster = roster
                override suspend fun add(name: String, os: ComputerOs, manager: String?): ComputerCode = addGate3.await()
                override suspend fun again(machineId: String): ComputerCode = error("unused")
                override suspend fun machines(): List<Machine> = listOf(xWithHost)
                override suspend fun confirm(machineId: String) = Unit
                override suspend fun reject(machineId: String) = Unit
            }
            liveSocketGenerationOverrideForTest = { 1L }
            autoLoopEnabled = false
        }
        synchronized(rt.hubStorageLock) {
            val r0 = cp3.prepareMachinesReconcileLocked(listOf(xWithHost), sourceSocketGen = 1L)
            st.value = r0(st.value.withMachinesIndexed(listOf(xWithHost)))
        }
        cp3.openAddPanel(expectedHubGen = 350L)
        ioDispatcher.scheduler.advanceUntilIdle()
        cp3.updateNameDraft("Box35", expectedHubGen = 350L)
        cp3.selectManager("mgr-b", expectedHubGen = 350L)
        cp3.submitAdd(st.value.computerPairing.sessionToken, expectedHubGen = 350L)
        ioDispatcher.scheduler.runCurrent()
        cp3.openConfirmPanel("m-r35", expectedHubGen = 350L)
        val xConfirmed = xWithHost.copy(trust = "confirmed", online = true, errorCode = null)
        synchronized(rt.hubStorageLock) {
            val rConf = cp3.prepareMachinesReconcileLocked(listOf(xConfirmed), sourceSocketGen = 1L)
            st.value = rConf(st.value.withMachinesIndexed(listOf(xConfirmed)))
        }
        addGate3.complete(
            ComputerCode(
                machine = "m-r35",
                name = "Box35",
                pairUrl = "https://hub-35.example.test/pair/r35-3",
                expiresAt = System.currentTimeMillis() + 60_000L,
                trust = "pending",
                added = false,
                manager = "mgr-b",
            ),
        )
        ioDispatcher.scheduler.advanceUntilIdle()
        synchronized(rt.hubStorageLock) {
            val rPendingB = cp3.prepareMachinesReconcileLocked(listOf(xWithHost.copy(manager = "mgr-b")), sourceSocketGen = 1L)
            st.value = rPendingB(st.value.withMachinesIndexed(listOf(xWithHost.copy(manager = "mgr-b"))))
        }
        assertTrue("P1-03(R35): Pending row under expected manager after confirmed must lose continuity", st.value.computerPairing.panelContinuityLost)

        // 5. P2-01(R35): Queued Reset-to-ID rejected pre-wire preserves original typed draft!
        var reservedFlag = false
        val mm = persona.spacepro.state.SpatialMachineManagementCoordinator(
            hubStorageLock = rt.hubStorageLock,
            state = st,
            defaultScope = r35Scope,
            currentGenLocked = { 350L },
            activeScopeLocked = { r35Scope },
            activeLiveConnectionLocked = { null },
            activeDemoHubLocked = { null },
            isExternalNameReservedLocked = { name -> reservedFlag && name == "m-r35" },
            ioDispatcher = ioDispatcher,
        ).apply {
            wireOverride = object : persona.spacepro.state.SpatialMachineManagementWire {
                override suspend fun reconnect(machineId: String) = Unit
                override suspend fun deploy(machineId: String) = Unit
                override suspend fun rename(machineId: String, name: String): String = error("must not reach wire")
                override suspend fun remove(machineId: String) = error("unused")
                override suspend fun herdr(machineId: String) = error("unused")
                override suspend fun startHerdr(machineId: String) = error("unused")
                override suspend fun launchers(machineId: String) = error("unused")
                override suspend fun launcherQuota(machineId: String, name: String, refresh: Boolean) = error("unused")
                override suspend fun gatewayQuotas() = error("unused")
            }
        }
        synchronized(rt.hubStorageLock) {
            val r0 = cp3.prepareMachinesReconcileLocked(listOf(xWithHost), sourceSocketGen = 1L)
            st.value = r0(st.value.withMachinesIndexed(listOf(xWithHost)))
        }
        mm.openRename("m-r35", expectedHubGen = 350L, expectedManagerOwner = "mgr-a")
        mm.updateRenameDraft("m-r35", "KeepOnQueuedReset")
        mm.submitRename("m-r35", overrideName = "", expectedHubGen = 350L)
        // Reserve m-r35 BEFORE queued IO worker enters stillValid!
        reservedFlag = true
        ioDispatcher.scheduler.advanceUntilIdle()
        assertEquals("P2-01(R35): Queued Reset-to-ID rejection must keep original typed draft", "KeepOnQueuedReset", st.value.machineManagement.renameDraft?.draftName)
        assertTrue(st.value.machineManagement.renameDraft?.destinationReserved == true)

        r35Scope.cancel()
    }

    @Test
    fun round36PreDispatchSnapReopenedDeferredConfirmCookieHeaderRenameIncarnationPreviewTrustAndOfflineProbe() = runBlocking {
        val ioDispatcher = StandardTestDispatcher()
        val r36Scope = CoroutineScope(SupervisorJob() + Dispatchers.Unconfined)

        // 1. P1-03(R36): Partially percent-encoded Cookie header MUST redact the entire tail including sid!
        val cookieRedacted = SpatialMachineManagementModel.redactErrorText(
            "Cookie:session=a%2Fb; sid=opaqueTailSecret99",
        )
        assertNotNull(cookieRedacted)
        assertFalse("P1-03(R36): Cookie header tail sid must not leak", cookieRedacted!!.contains("opaqueTailSecret99"))
        assertFalse(cookieRedacted.contains("a%2Fb"))

        val roster = ManagerRoster(
            defaultId = "mgr-a",
            managers = listOf(
                HubManager(id = "mgr-a", name = "Mgr A", online = true),
                HubManager(id = "mgr-b", name = "Mgr B", online = true),
            ),
        )
        val xWithHost = testMachine("m-r36", name = "Box36", online = false, trust = "pending", errorCode = "never_connected", hostname = "pre-dispatch.local", manager = "mgr-a")
        val xNoHost = xWithHost.copy(hostname = null)
        val rt = SpatialHubRuntime()
        val st = MutableStateFlow(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("https://hub-36.example.test", "hub-36", ConnectionState.Online),
                hubFeatures = setOf(
                    MachinesAddFeature,
                    MachineTrustFeature,
                    SpatialMachineManagementModel.FEATURE_MACHINE_RENAME,
                ),
            ).withMachinesIndexed(listOf(xWithHost)),
        )
        synchronized(rt.hubStorageLock) {
            rt.lifecycleGen = 360L
            rt.hubCoroutineScope = r36Scope
            rt.attachedMachinesWorkbenches.add(1L)
        }

        // 2. P1-01(R36): Pre-dispatch incarnation hostname survives direct Add completion while row has null hostname!
        val cp1 = SpatialComputerPairingCoordinator(rt, st, ioDispatcher = ioDispatcher).apply {
            wireOverride = object : SpatialComputerPairingWire {
                override suspend fun roster(): ManagerRoster = roster
                override suspend fun add(name: String, os: ComputerOs, manager: String?): ComputerCode =
                    ComputerCode(
                        machine = "m-r36",
                        name = "Box36",
                        pairUrl = "https://hub-36.example.test/pair/r36-1",
                        expiresAt = System.currentTimeMillis() + 60_000L,
                        trust = "pending",
                        added = false,
                        manager = "mgr-a",
                    )
                override suspend fun again(machineId: String): ComputerCode = error("unused")
                override suspend fun machines(): List<Machine> = listOf(xNoHost)
                override suspend fun confirm(machineId: String) = Unit
                override suspend fun reject(machineId: String) = Unit
            }
            liveSocketGenerationOverrideForTest = { 1L }
            autoLoopEnabled = false
        }
        // Populate incarnation cache with hostname, then downgrade roster row to null hostname BEFORE submitAdd!
        synchronized(rt.hubStorageLock) {
            val rRich = cp1.prepareMachinesReconcileLocked(listOf(xWithHost), sourceSocketGen = 1L)
            st.value = rRich(st.value.withMachinesIndexed(listOf(xWithHost)))
            val rPartial = cp1.prepareMachinesReconcileLocked(listOf(xNoHost), sourceSocketGen = 1L)
            st.value = rPartial(st.value.withMachinesIndexed(listOf(xNoHost)))
        }
        cp1.openAddPanel(expectedHubGen = 360L)
        ioDispatcher.scheduler.advanceUntilIdle()
        cp1.updateNameDraft("Box36", expectedHubGen = 360L)
        cp1.selectManager("mgr-a", expectedHubGen = 360L)
        cp1.submitAdd(st.value.computerPairing.sessionToken, expectedHubGen = 360L)
        ioDispatcher.scheduler.advanceUntilIdle()
        // Replacement with different hostname must lose continuity because pre-dispatch.local was preserved!
        val xEvil = xNoHost.copy(hostname = "evil-36.local", online = true, errorCode = null)
        synchronized(rt.hubStorageLock) {
            val rEvil = cp1.prepareMachinesReconcileLocked(listOf(xEvil), sourceSocketGen = 1L)
            st.value = rEvil(st.value.withMachinesIndexed(listOf(xEvil)))
        }
        assertTrue("P1-01(R36): Pre-dispatch hostname must survive direct Add completion", st.value.computerPairing.panelContinuityLost)

        // 3. P1-02(R36): Detached confirmation persists across omission + panel close/reopen on deferred move!
        val addGate2 = CompletableDeferred<ComputerCode>()
        val cp2 = SpatialComputerPairingCoordinator(rt, st, ioDispatcher = ioDispatcher).apply {
            wireOverride = object : SpatialComputerPairingWire {
                override suspend fun roster(): ManagerRoster = roster
                override suspend fun add(name: String, os: ComputerOs, manager: String?): ComputerCode = addGate2.await()
                override suspend fun again(machineId: String): ComputerCode = error("unused")
                override suspend fun machines(): List<Machine> = listOf(xWithHost)
                override suspend fun confirm(machineId: String) = Unit
                override suspend fun reject(machineId: String) = Unit
            }
            liveSocketGenerationOverrideForTest = { 1L }
            autoLoopEnabled = false
        }
        synchronized(rt.hubStorageLock) {
            val r0 = cp2.prepareMachinesReconcileLocked(listOf(xWithHost), sourceSocketGen = 1L)
            st.value = r0(st.value.withMachinesIndexed(listOf(xWithHost)))
        }
        cp2.openAddPanel(expectedHubGen = 360L)
        ioDispatcher.scheduler.advanceUntilIdle()
        cp2.updateNameDraft("Box36", expectedHubGen = 360L)
        cp2.selectManager("mgr-b", expectedHubGen = 360L)
        cp2.submitAdd(st.value.computerPairing.sessionToken, expectedHubGen = 360L)
        ioDispatcher.scheduler.runCurrent()
        cp2.openConfirmPanel("m-r36", expectedHubGen = 360L)
        // Confirmed, then omitted BEFORE detached Add completes!
        val xConfirmed = xWithHost.copy(trust = "confirmed", online = true, errorCode = null)
        synchronized(rt.hubStorageLock) {
            val rConf = cp2.prepareMachinesReconcileLocked(listOf(xConfirmed), sourceSocketGen = 1L)
            st.value = rConf(st.value.withMachinesIndexed(listOf(xConfirmed)))
            val rOmit = cp2.prepareMachinesReconcileLocked(emptyList(), sourceSocketGen = 1L)
            st.value = rOmit(st.value.withMachinesIndexed(emptyList()))
        }
        addGate2.complete(
            ComputerCode(
                machine = "m-r36",
                name = "Box36",
                pairUrl = "https://hub-36.example.test/pair/r36-2",
                expiresAt = System.currentTimeMillis() + 60_000L,
                trust = "pending",
                added = false,
                manager = "mgr-b",
            ),
        )
        ioDispatcher.scheduler.advanceUntilIdle()
        assertEquals("mgr-b", st.value.computerPairing.unresolvedTransitionExpectedById["m-r36"])
        // Close and reopen confirm panel while stale pending A is visible, then deliver online pending B (NO never_connected regression)!
        synchronized(rt.hubStorageLock) {
            val rStaleA = cp2.prepareMachinesReconcileLocked(listOf(xWithHost.copy(online = true, errorCode = null)), sourceSocketGen = 1L)
            st.value = rStaleA(st.value.withMachinesIndexed(listOf(xWithHost.copy(online = true, errorCode = null))))
        }
        cp2.closePanel(expectedHubGen = 360L)
        cp2.openConfirmPanel("m-r36", expectedHubGen = 360L)
        val xOnlinePendingB = xWithHost.copy(manager = "mgr-b", online = true, errorCode = null)
        synchronized(rt.hubStorageLock) {
            val rB = cp2.prepareMachinesReconcileLocked(listOf(xOnlinePendingB), sourceSocketGen = 1L)
            st.value = rB(st.value.withMachinesIndexed(listOf(xOnlinePendingB)))
        }
        assertTrue("P1-02(R36): Reopened deferred panel must reject pending B after prior confirmation", st.value.computerPairing.panelContinuityLost)

        // 4. P1-04(R36): Queued rename aborts when pending incarnation rotates!
        var curInc = 10L
        val renameCalls = java.util.concurrent.atomic.AtomicInteger(0)
        val mm = persona.spacepro.state.SpatialMachineManagementCoordinator(
            hubStorageLock = rt.hubStorageLock,
            state = st,
            defaultScope = r36Scope,
            currentGenLocked = { 360L },
            activeScopeLocked = { r36Scope },
            activeLiveConnectionLocked = { null },
            activeDemoHubLocked = { null },
            pendingIncarnationForMachineLocked = { curInc },
            ioDispatcher = ioDispatcher,
        ).apply {
            wireOverride = object : persona.spacepro.state.SpatialMachineManagementWire {
                override suspend fun reconnect(machineId: String) = Unit
                override suspend fun deploy(machineId: String) = Unit
                override suspend fun rename(machineId: String, name: String): String {
                    renameCalls.incrementAndGet()
                    return name
                }
                override suspend fun remove(machineId: String) = error("unused")
                override suspend fun herdr(machineId: String) = error("unused")
                override suspend fun startHerdr(machineId: String) = error("unused")
                override suspend fun launchers(machineId: String) = error("unused")
                override suspend fun launcherQuota(machineId: String, name: String, refresh: Boolean) = error("unused")
                override suspend fun gatewayQuotas() = error("unused")
            }
        }
        synchronized(rt.hubStorageLock) {
            st.value = st.value.withMachinesIndexed(listOf(xWithHost))
        }
        mm.openRename("m-r36", expectedHubGen = 360L, expectedManagerOwner = "mgr-a")
        mm.submitRename("m-r36", overrideName = "ForAOnly", expectedHubGen = 360L)
        // Rotate pending incarnation BEFORE queued IO worker runs!
        curInc = 11L
        ioDispatcher.scheduler.advanceUntilIdle()
        assertEquals("P1-04(R36): Queued rename must NOT rename replacement incarnation B", 0, renameCalls.get())

        // 5. P1-05(R36) & P2-03(R36): Custom preview draft clears on confirmed->pending AND presence clears on offline!
        val confirmedM = testMachine("m-pv36", name = "Pv36", online = true, trust = "confirmed")
        val pRt = SpatialHubRuntime()
        val pSt = MutableStateFlow(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("https://hub-36.example.test", "hub-36", ConnectionState.Online),
            ).withMachinesIndexed(listOf(confirmedM)),
        )
        synchronized(pRt.hubStorageLock) {
            pRt.lifecycleGen = 361L
            pRt.hubCoroutineScope = r36Scope
        }
        val pp = SpatialPortPreviewCoordinator(pRt, pSt, ioDispatcher = ioDispatcher).apply {
            wireOverride = FakePortWire().apply {
                probeHandler = { _, _ -> PortProbe(listening = true, title = "Dev") }
            }
        }
        pp.updateCustomPortDraft("m-pv36", "3000", expectedHubGen = 361L)
        pp.updateCustomPathDraft("m-pv36", "/private?x=1", expectedHubGen = 361L)
        pp.setCustomSecure("m-pv36", true, expectedHubGen = 361L)
        pp.probePort("m-pv36", 3000, force = true, recordMachineFeedback = true, expectedHubGen = 361L)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertNotNull(pSt.value.portPreview.presenceByKey["m-pv36:3000"])
        assertNotNull(pSt.value.portPreview.probeFeedbackByMachine["m-pv36"])
        // Offline transition clears presence & feedback (P2-03).
        synchronized(pRt.hubStorageLock) {
            pp.onMachinesUpdatedLocked(listOf(confirmedM.copy(online = false)))
        }
        assertNull("P2-03(R36): Offline must clear committed presence", pSt.value.portPreview.presenceByKey["m-pv36:3000"])
        assertNull("P2-03(R36): Offline must clear committed probe feedback", pSt.value.portPreview.probeFeedbackByMachine["m-pv36"])
        // Confirmed -> pending clears custom preview config (P1-05).
        synchronized(pRt.hubStorageLock) {
            pp.onMachinesUpdatedLocked(listOf(confirmedM.copy(trust = "pending")))
        }
        assertNull("P1-05(R36): Pending transition must clear custom port draft", pSt.value.portPreview.customPortDraftByMachine["m-pv36"])
        assertNull("P1-05(R36): Pending transition must clear custom path draft", pSt.value.portPreview.customPathDraftByMachine["m-pv36"])
        assertNull("P1-05(R36): Pending transition must clear custom secure flag", pSt.value.portPreview.customSecureByMachine["m-pv36"])

        r36Scope.cancel()
    }

    @Test
    fun round37SuppressedConfirmDeferredConfirmClosedMoveSnapshotPreviewEpochDemoRenameAndOfflineCustomProbe() = runBlocking {
        val ioDispatcher = StandardTestDispatcher()
        val r37Scope = CoroutineScope(SupervisorJob() + Dispatchers.Unconfined)
        val roster = ManagerRoster(
            defaultId = "mgr-a",
            managers = listOf(
                HubManager(id = "mgr-a", name = "Manager A", online = true),
                HubManager(id = "mgr-b", name = "Manager B", online = true),
            ),
        )
        val liveMode = WorkspaceMode.Live("https://hub-37.example.test", "hub-37", ConnectionState.Online)
        val liveFeatures = setOf(
            MachinesAddFeature,
            MachineTrustFeature,
            SpatialMachineManagementModel.FEATURE_MACHINE_RENAME,
        )
        val xWithHost = testMachine(
            id = "m-r37",
            name = "Box37",
            online = false,
            trust = "pending",
            errorCode = "never_connected",
            hostname = "orig-37.local",
            manager = "mgr-a",
        ).copy(os = "darwin")
        val xNoHost = xWithHost.copy(hostname = null)

        // 1. P1-01(R37): Suppressed Add completion (observedAndRemoved while Add panel stays open) preserves sawNonPending!
        val rt1 = SpatialHubRuntime()
        synchronized(rt1.hubStorageLock) {
            rt1.lifecycleGen = 370L
            rt1.hubCoroutineScope = r37Scope
            rt1.attachedMachinesWorkbenches.add(1L)
        }
        val st1 = MutableStateFlow(
            SpatialUiState(
                workspaceMode = liveMode,
                hubFeatures = liveFeatures,
            ).withMachinesIndexed(listOf(xWithHost)),
        )
        val addGate1 = CompletableDeferred<ComputerCode>()
        val cp1 = SpatialComputerPairingCoordinator(rt1, st1, ioDispatcher = ioDispatcher).apply {
            wireOverride = object : SpatialComputerPairingWire {
                override suspend fun roster(): ManagerRoster = roster
                override suspend fun add(name: String, os: ComputerOs, manager: String?): ComputerCode = addGate1.await()
                override suspend fun again(machineId: String): ComputerCode = error("unused")
                override suspend fun machines(): List<Machine> = listOf(xWithHost)
                override suspend fun confirm(machineId: String) = Unit
                override suspend fun reject(machineId: String) = Unit
            }
            liveSocketGenerationOverrideForTest = { 1L }
            autoLoopEnabled = false
        }
        synchronized(rt1.hubStorageLock) {
            val r0 = cp1.prepareMachinesReconcileLocked(listOf(xWithHost), sourceSocketGen = 1L)
            st1.value = r0(st1.value.withMachinesIndexed(listOf(xWithHost)))
        }
        cp1.openAddPanel(expectedHubGen = 370L)
        ioDispatcher.scheduler.advanceUntilIdle()
        cp1.updateNameDraft("Box37", expectedHubGen = 370L)
        cp1.selectManager("mgr-b", expectedHubGen = 370L)
        cp1.submitAdd(st1.value.computerPairing.sessionToken, expectedHubGen = 370L)
        ioDispatcher.scheduler.runCurrent()
        // Keep Add panel open; observe confirmed A then empty roster before Add completes with added=false, mgr-b.
        val xConfirmed = xWithHost.copy(trust = "confirmed", online = true, errorCode = null)
        synchronized(rt1.hubStorageLock) {
            val rConf = cp1.prepareMachinesReconcileLocked(listOf(xConfirmed), sourceSocketGen = 1L)
            st1.value = rConf(st1.value.withMachinesIndexed(listOf(xConfirmed)))
            val rEmpty = cp1.prepareMachinesReconcileLocked(emptyList(), sourceSocketGen = 1L)
            st1.value = rEmpty(st1.value.withMachinesIndexed(emptyList()))
        }
        addGate1.complete(
            ComputerCode(
                machine = "m-r37",
                name = "Box37",
                pairUrl = "https://hub-37.example.test/pair/r37-1",
                expiresAt = System.currentTimeMillis() + 60_000L,
                trust = "pending",
                added = false,
                manager = "mgr-b",
            ),
        )
        ioDispatcher.scheduler.advanceUntilIdle()
        assertEquals("mgr-b", st1.value.computerPairing.unresolvedTransitionExpectedById["m-r37"])
        synchronized(rt1.hubStorageLock) {
            val rRestore = cp1.prepareMachinesReconcileLocked(listOf(xWithHost), sourceSocketGen = 1L)
            st1.value = rRestore(st1.value.withMachinesIndexed(listOf(xWithHost)))
        }
        cp1.closePanel(expectedHubGen = 370L)
        cp1.openConfirmPanel("m-r37", expectedHubGen = 370L)
        val xOnlinePendingB = xWithHost.copy(manager = "mgr-b", online = true, errorCode = null)
        synchronized(rt1.hubStorageLock) {
            val rB = cp1.prepareMachinesReconcileLocked(listOf(xOnlinePendingB), sourceSocketGen = 1L)
            st1.value = rB(st1.value.withMachinesIndexed(listOf(xOnlinePendingB)))
        }
        assertTrue(
            "P1-01(R37): Suppressed Add completion must retain sawNonPending across reopen",
            st1.value.computerPairing.panelContinuityLost,
        )

        // 2. P1-02(R37): Confirmation observed DURING an existing unresolved deferral persists across reopen!
        val rt2 = SpatialHubRuntime()
        synchronized(rt2.hubStorageLock) {
            rt2.lifecycleGen = 371L
            rt2.hubCoroutineScope = r37Scope
            rt2.attachedMachinesWorkbenches.add(1L)
        }
        val st2 = MutableStateFlow(
            SpatialUiState(
                workspaceMode = liveMode,
                hubFeatures = liveFeatures,
            ).withMachinesIndexed(listOf(xWithHost)),
        )
        val cp2 = SpatialComputerPairingCoordinator(rt2, st2, ioDispatcher = ioDispatcher).apply {
            wireOverride = object : SpatialComputerPairingWire {
                override suspend fun roster(): ManagerRoster = roster
                override suspend fun add(name: String, os: ComputerOs, manager: String?): ComputerCode =
                    ComputerCode(
                        machine = "m-r37",
                        name = "Box37",
                        pairUrl = "https://hub-37.example.test/pair/r37-2",
                        expiresAt = System.currentTimeMillis() + 60_000L,
                        trust = "pending",
                        added = false,
                        manager = "mgr-b",
                    )
                override suspend fun again(machineId: String): ComputerCode = error("unused")
                override suspend fun machines(): List<Machine> = listOf(xWithHost)
                override suspend fun confirm(machineId: String) = Unit
                override suspend fun reject(machineId: String) = Unit
            }
            liveSocketGenerationOverrideForTest = { 1L }
            autoLoopEnabled = false
        }
        synchronized(rt2.hubStorageLock) {
            val r0 = cp2.prepareMachinesReconcileLocked(listOf(xWithHost), sourceSocketGen = 1L)
            st2.value = r0(st2.value.withMachinesIndexed(listOf(xWithHost)))
        }
        cp2.openAddPanel(expectedHubGen = 371L)
        ioDispatcher.scheduler.advanceUntilIdle()
        cp2.updateNameDraft("Box37", expectedHubGen = 371L)
        cp2.selectManager("mgr-b", expectedHubGen = 371L)
        cp2.submitAdd(st2.value.computerPairing.sessionToken, expectedHubGen = 371L)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertEquals("mgr-b", st2.value.computerPairing.unresolvedTransitionExpectedById["m-r37"])
        synchronized(rt2.hubStorageLock) {
            val rConf = cp2.prepareMachinesReconcileLocked(listOf(xConfirmed), sourceSocketGen = 1L)
            st2.value = rConf(st2.value.withMachinesIndexed(listOf(xConfirmed)))
            val rPendAgain = cp2.prepareMachinesReconcileLocked(listOf(xWithHost), sourceSocketGen = 1L)
            st2.value = rPendAgain(st2.value.withMachinesIndexed(listOf(xWithHost)))
        }
        cp2.closePanel(expectedHubGen = 371L)
        cp2.openConfirmPanel("m-r37", expectedHubGen = 371L)
        synchronized(rt2.hubStorageLock) {
            val rB = cp2.prepareMachinesReconcileLocked(listOf(xOnlinePendingB), sourceSocketGen = 1L)
            st2.value = rB(st2.value.withMachinesIndexed(listOf(xOnlinePendingB)))
        }
        assertTrue(
            "P1-02(R37): Confirmation observed during existing deferral must persist across reopen",
            st2.value.computerPairing.panelContinuityLost,
        )

        // 3. P1-03(R37): Manager move resolved while panel is closed preserves enriched hostname!
        val rt3 = SpatialHubRuntime()
        synchronized(rt3.hubStorageLock) {
            rt3.lifecycleGen = 372L
            rt3.hubCoroutineScope = r37Scope
            rt3.attachedMachinesWorkbenches.add(1L)
        }
        val st3 = MutableStateFlow(
            SpatialUiState(
                workspaceMode = liveMode,
                hubFeatures = liveFeatures,
            ).withMachinesIndexed(listOf(xWithHost)),
        )
        val cp3 = SpatialComputerPairingCoordinator(rt3, st3, ioDispatcher = ioDispatcher).apply {
            wireOverride = object : SpatialComputerPairingWire {
                override suspend fun roster(): ManagerRoster = roster
                override suspend fun add(name: String, os: ComputerOs, manager: String?): ComputerCode =
                    ComputerCode(
                        machine = "m-r37",
                        name = "Box37",
                        pairUrl = "https://hub-37.example.test/pair/r37-3",
                        expiresAt = System.currentTimeMillis() + 60_000L,
                        trust = "pending",
                        added = false,
                        manager = "mgr-b",
                    )
                override suspend fun again(machineId: String): ComputerCode = error("unused")
                override suspend fun machines(): List<Machine> = listOf(xNoHost)
                override suspend fun confirm(machineId: String) = Unit
                override suspend fun reject(machineId: String) = Unit
            }
            liveSocketGenerationOverrideForTest = { 1L }
            autoLoopEnabled = false
        }
        synchronized(rt3.hubStorageLock) {
            val rRich = cp3.prepareMachinesReconcileLocked(listOf(xWithHost), sourceSocketGen = 1L)
            st3.value = rRich(st3.value.withMachinesIndexed(listOf(xWithHost)))
            val rNull = cp3.prepareMachinesReconcileLocked(listOf(xNoHost), sourceSocketGen = 1L)
            st3.value = rNull(st3.value.withMachinesIndexed(listOf(xNoHost)))
        }
        cp3.openAddPanel(expectedHubGen = 372L)
        ioDispatcher.scheduler.advanceUntilIdle()
        cp3.updateNameDraft("Box37", expectedHubGen = 372L)
        cp3.selectManager("mgr-b", expectedHubGen = 372L)
        cp3.submitAdd(st3.value.computerPairing.sessionToken, expectedHubGen = 372L)
        ioDispatcher.scheduler.advanceUntilIdle()
        cp3.closePanel(expectedHubGen = 372L)
        val xPendingBNoHost = xNoHost.copy(manager = "mgr-b")
        synchronized(rt3.hubStorageLock) {
            val rBNull = cp3.prepareMachinesReconcileLocked(listOf(xPendingBNoHost), sourceSocketGen = 1L)
            st3.value = rBNull(st3.value.withMachinesIndexed(listOf(xPendingBNoHost)))
        }
        val tokenBeforeReplace = st3.value.computerPairing.pendingIncarnationById["m-r37"]
        assertNotNull(tokenBeforeReplace)
        cp3.openConfirmPanel("m-r37", expectedHubGen = 372L)
        val xPendingBEvilHost = xPendingBNoHost.copy(hostname = "replacement-37.local")
        synchronized(rt3.hubStorageLock) {
            val rEvil = cp3.prepareMachinesReconcileLocked(listOf(xPendingBEvilHost), sourceSocketGen = 1L)
            st3.value = rEvil(st3.value.withMachinesIndexed(listOf(xPendingBEvilHost)))
        }
        assertTrue(
            "P1-03(R37): Closed-panel move resolution must preserve orig-37.local against replacement hostname",
            st3.value.computerPairing.panelContinuityLost,
        )

        // 4. P1-04(R37) & P2-02(R37): Preview config epoch rejects omitted/superseded callbacks & offline probeCustomPort drops feedback!
        val confirmedPv = testMachine(id = "m-pv37", name = "DevBox37", online = true, trust = "confirmed")
        val pRt = SpatialHubRuntime()
        synchronized(pRt.hubStorageLock) {
            pRt.lifecycleGen = 373L
            pRt.hubCoroutineScope = r37Scope
        }
        val pSt = MutableStateFlow(
            SpatialUiState(
                workspaceMode = liveMode,
            ).withMachinesIndexed(listOf(confirmedPv)),
        )
        val pp = SpatialPortPreviewCoordinator(pRt, pSt, ioDispatcher = ioDispatcher).apply {
            wireOverride = FakePortWire().apply {
                probeHandler = { _, _ -> PortProbe(listening = true, title = "Dev") }
            }
        }
        val initialEpoch = pSt.value.portPreview.customConfigEpochFor("m-pv37")
        pp.updateCustomPortDraft("m-pv37", "3000", expectedHubGen = 373L, expectedConfigEpoch = initialEpoch)
        // Omit X -> stale callback rejected even without epoch!
        synchronized(pRt.hubStorageLock) {
            val rOmit = pp.prepareMachinesReconcileLocked(emptyList())
            pSt.value = rOmit(pSt.value.withMachinesIndexed(emptyList()))
        }
        pp.updateCustomPathDraft("m-pv37", "/private?x=1", expectedHubGen = 373L)
        pp.updateCustomPortDraft("m-pv37", "4000", expectedHubGen = 373L)
        pp.setCustomSecure("m-pv37", true, expectedHubGen = 373L)
        assertNull(pSt.value.portPreview.customPathDraftByMachine["m-pv37"])
        assertNull(pSt.value.portPreview.customPortDraftByMachine["m-pv37"])
        assertNull(pSt.value.portPreview.customSecureByMachine["m-pv37"])
        // Confirmed replacement returns -> stale epoch callback rejected; fresh epoch accepted!
        synchronized(pRt.hubStorageLock) {
            val rBack = pp.prepareMachinesReconcileLocked(listOf(confirmedPv))
            pSt.value = rBack(pSt.value.withMachinesIndexed(listOf(confirmedPv)))
        }
        val epochAfterOmit = pSt.value.portPreview.customConfigEpochFor("m-pv37")
        assertTrue("Epoch must advance after omit", epochAfterOmit > initialEpoch)
        pp.updateCustomPathDraft("m-pv37", "/private?x=1", expectedHubGen = 373L, expectedConfigEpoch = initialEpoch)
        assertNull(pSt.value.portPreview.customPathDraftByMachine["m-pv37"])
        pp.updateCustomPortDraft("m-pv37", "5173", expectedHubGen = 373L, expectedConfigEpoch = epochAfterOmit)
        assertEquals("5173", pSt.value.portPreview.customPortDraftByMachine["m-pv37"])
        // Offline -> probeCustomPort rejected -> online retains NO stale MachineOffline feedback (P2-02)!
        synchronized(pRt.hubStorageLock) {
            val rOff = pp.prepareMachinesReconcileLocked(listOf(confirmedPv.copy(online = false)))
            pSt.value = rOff(pSt.value.withMachinesIndexed(listOf(confirmedPv.copy(online = false))))
        }
        pp.probeCustomPort("m-pv37", expectedHubGen = 373L)
        synchronized(pRt.hubStorageLock) {
            val rOn = pp.prepareMachinesReconcileLocked(listOf(confirmedPv))
            pSt.value = rOn(pSt.value.withMachinesIndexed(listOf(confirmedPv)))
        }
        assertNull("P2-02(R37): Offline probeCustomPort must not persist MachineOffline feedback after reconnect", pSt.value.portPreview.probeFeedbackByMachine["m-pv37"])
        // Confirmed -> pending -> confirmed bumps epoch and rejects retained epoch callback!
        synchronized(pRt.hubStorageLock) {
            val rPend = pp.prepareMachinesReconcileLocked(listOf(confirmedPv.copy(trust = "pending")))
            pSt.value = rPend(pSt.value.withMachinesIndexed(listOf(confirmedPv.copy(trust = "pending"))))
            val rConf2 = pp.prepareMachinesReconcileLocked(listOf(confirmedPv))
            pSt.value = rConf2(pSt.value.withMachinesIndexed(listOf(confirmedPv)))
        }
        val epochAfterPending = pSt.value.portPreview.customConfigEpochFor("m-pv37")
        assertTrue("Epoch must advance after pending->confirmed", epochAfterPending > epochAfterOmit)
        pp.updateCustomPathDraft("m-pv37", "/stale", expectedHubGen = 373L, expectedConfigEpoch = epochAfterOmit)
        assertNull(pSt.value.portPreview.customPathDraftByMachine["m-pv37"])

        // 5. P2-01(R37): Demo rename rejects draft bound to an obsolete pending incarnation after case-insensitive Demo Add reuse!
        val dRt = SpatialHubRuntime()
        synchronized(dRt.hubStorageLock) {
            dRt.lifecycleGen = 374L
            dRt.hubCoroutineScope = r37Scope
            dRt.attachedMachinesWorkbenches.add(1L)
        }
        val dSt = MutableStateFlow(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Demo,
            ),
        )
        val dCp = SpatialComputerPairingCoordinator(dRt, dSt, ioDispatcher = ioDispatcher).apply {
            autoLoopEnabled = false
        }
        val dMm = persona.spacepro.state.SpatialMachineManagementCoordinator(
            hubStorageLock = dRt.hubStorageLock,
            state = dSt,
            defaultScope = r37Scope,
            currentGenLocked = { 374L },
            activeScopeLocked = { r37Scope },
            activeLiveConnectionLocked = { null },
            activeDemoHubLocked = { null },
            pendingIncarnationForMachineLocked = { id -> dSt.value.computerPairing.pendingIncarnationById[id] },
            onReconcileMachinesLocked = { s, m -> s.withMachinesIndexed(m) },
            ioDispatcher = ioDispatcher,
        )
        dCp.openAddPanel(expectedHubGen = 374L)
        dCp.updateNameDraft("Box", expectedHubGen = 374L)
        dCp.submitAdd(dSt.value.computerPairing.sessionToken, expectedHubGen = 374L)
        val demoMachineId = dSt.value.computerPairing.code!!.machine
        dMm.openRename(demoMachineId, expectedHubGen = 374L)
        val draftToken = dSt.value.machineManagement.renameDraft!!.draftToken
        dMm.updateRenameDraft(demoMachineId, "My Renamed Box", expectedDraftToken = draftToken, expectedHubGen = 374L)
        // Second Demo Add with case-insensitively matching name "box" reuses the ID and rotates incarnation!
        dCp.openAddPanel(expectedHubGen = 374L)
        dCp.updateNameDraft("box", expectedHubGen = 374L)
        dCp.submitAdd(dSt.value.computerPairing.sessionToken, expectedHubGen = 374L)
        dMm.submitRename(demoMachineId, expectedDraftToken = draftToken, expectedHubGen = 374L)
        assertNull("P2-01(R37): Stale Demo rename draft must be cleared on incarnation rotation", dSt.value.machineManagement.renameDraft)
        assertEquals("box", dSt.value.machineById[demoMachineId]?.name)

        r37Scope.cancel()
    }

    @Test
    fun round38EarlyExitConfirmationOversizedEpochFloorExplicitEpochClampCustomOpenProbeFenceReincarnationAndTeardownFloor() = runBlocking {
        val ioDispatcher = StandardTestDispatcher()
        val r38Scope = CoroutineScope(SupervisorJob() + Dispatchers.Unconfined)
        val roster = ManagerRoster(
            defaultId = "mgr-a",
            managers = listOf(
                HubManager(id = "mgr-a", name = "Manager A", online = true),
                HubManager(id = "mgr-b", name = "Manager B", online = true),
            ),
        )
        val liveMode = WorkspaceMode.Live("https://hub-38.example.test", "hub-38", ConnectionState.Online)
        val liveFeatures = setOf(MachinesAddFeature, MachineTrustFeature)
        val xWithHost = testMachine(
            id = "m-r38",
            name = "Box38",
            online = false,
            trust = "pending",
            errorCode = "never_connected",
            hostname = "orig-38.local",
            manager = "mgr-a",
        ).copy(os = "darwin")
        val xConfirmed = xWithHost.copy(trust = "confirmed", online = true, errorCode = null)
        val xOnlinePendingB = xWithHost.copy(manager = "mgr-b", online = true, errorCode = null)

        // 1. P1-01(R38): empty -> confirmed -> empty before Add completion still preserves sawNonPending!
        val rt1 = SpatialHubRuntime()
        synchronized(rt1.hubStorageLock) {
            rt1.lifecycleGen = 380L
            rt1.hubCoroutineScope = r38Scope
            rt1.attachedMachinesWorkbenches.add(1L)
        }
        val st1 = MutableStateFlow(
            SpatialUiState(workspaceMode = liveMode, hubFeatures = liveFeatures).withMachinesIndexed(listOf(xWithHost)),
        )
        val addGate1 = CompletableDeferred<ComputerCode>()
        val cp1 = SpatialComputerPairingCoordinator(rt1, st1, ioDispatcher = ioDispatcher).apply {
            wireOverride = object : SpatialComputerPairingWire {
                override suspend fun roster(): ManagerRoster = roster
                override suspend fun add(name: String, os: ComputerOs, manager: String?): ComputerCode = addGate1.await()
                override suspend fun again(machineId: String): ComputerCode = error("unused")
                override suspend fun machines(): List<Machine> = listOf(xWithHost)
                override suspend fun confirm(machineId: String) = Unit
                override suspend fun reject(machineId: String) = Unit
            }
            liveSocketGenerationOverrideForTest = { 1L }
            autoLoopEnabled = false
        }
        synchronized(rt1.hubStorageLock) {
            val r0 = cp1.prepareMachinesReconcileLocked(listOf(xWithHost), sourceSocketGen = 1L)
            st1.value = r0(st1.value.withMachinesIndexed(listOf(xWithHost)))
        }
        cp1.openAddPanel(expectedHubGen = 380L)
        ioDispatcher.scheduler.advanceUntilIdle()
        cp1.updateNameDraft("Box38", expectedHubGen = 380L)
        cp1.selectManager("mgr-b", expectedHubGen = 380L)
        cp1.submitAdd(st1.value.computerPairing.sessionToken, expectedHubGen = 380L)
        ioDispatcher.scheduler.runCurrent()
        synchronized(rt1.hubStorageLock) {
            val rE1 = cp1.prepareMachinesReconcileLocked(emptyList(), sourceSocketGen = 1L)
            st1.value = rE1(st1.value.withMachinesIndexed(emptyList()))
            val rC = cp1.prepareMachinesReconcileLocked(listOf(xConfirmed), sourceSocketGen = 1L)
            st1.value = rC(st1.value.withMachinesIndexed(listOf(xConfirmed)))
            val rE2 = cp1.prepareMachinesReconcileLocked(emptyList(), sourceSocketGen = 1L)
            st1.value = rE2(st1.value.withMachinesIndexed(emptyList()))
        }
        addGate1.complete(
            ComputerCode(
                machine = "m-r38",
                name = "Box38",
                pairUrl = "https://hub-38.example.test/pair/r38-1",
                expiresAt = System.currentTimeMillis() + 60_000L,
                trust = "pending",
                added = false,
                manager = "mgr-b",
            ),
        )
        ioDispatcher.scheduler.advanceUntilIdle()
        synchronized(rt1.hubStorageLock) {
            val rRestore = cp1.prepareMachinesReconcileLocked(listOf(xWithHost), sourceSocketGen = 1L)
            st1.value = rRestore(st1.value.withMachinesIndexed(listOf(xWithHost)))
        }
        cp1.closePanel(expectedHubGen = 380L)
        cp1.openConfirmPanel("m-r38", expectedHubGen = 380L)
        synchronized(rt1.hubStorageLock) {
            val rB = cp1.prepareMachinesReconcileLocked(listOf(xOnlinePendingB), sourceSocketGen = 1L)
            st1.value = rB(st1.value.withMachinesIndexed(listOf(xOnlinePendingB)))
        }
        assertTrue(
            "P1-01(R38): Early divergence must not drop intermediate confirmation",
            st1.value.computerPairing.panelContinuityLost,
        )

        // 2. P2-01(R38): Closed-panel resolution with prior confirmation MUST NOT copy obsolete hostname A!
        val rt2 = SpatialHubRuntime()
        synchronized(rt2.hubStorageLock) {
            rt2.lifecycleGen = 381L
            rt2.hubCoroutineScope = r38Scope
            rt2.attachedMachinesWorkbenches.add(1L)
        }
        val st2 = MutableStateFlow(
            SpatialUiState(workspaceMode = liveMode, hubFeatures = liveFeatures).withMachinesIndexed(listOf(xWithHost)),
        )
        val cp2 = SpatialComputerPairingCoordinator(rt2, st2, ioDispatcher = ioDispatcher).apply {
            wireOverride = object : SpatialComputerPairingWire {
                override suspend fun roster(): ManagerRoster = roster
                override suspend fun add(name: String, os: ComputerOs, manager: String?): ComputerCode =
                    ComputerCode(
                        machine = "m-r38",
                        name = "Box38",
                        pairUrl = "https://hub-38.example.test/pair/r38-2",
                        expiresAt = System.currentTimeMillis() + 60_000L,
                        trust = "pending",
                        added = false,
                        manager = "mgr-b",
                    )
                override suspend fun again(machineId: String): ComputerCode = error("unused")
                override suspend fun machines(): List<Machine> = listOf(xWithHost)
                override suspend fun confirm(machineId: String) = Unit
                override suspend fun reject(machineId: String) = Unit
            }
            liveSocketGenerationOverrideForTest = { 1L }
            autoLoopEnabled = false
        }
        synchronized(rt2.hubStorageLock) {
            val r0 = cp2.prepareMachinesReconcileLocked(listOf(xWithHost), sourceSocketGen = 1L)
            st2.value = r0(st2.value.withMachinesIndexed(listOf(xWithHost)))
        }
        cp2.openAddPanel(expectedHubGen = 381L)
        ioDispatcher.scheduler.advanceUntilIdle()
        cp2.updateNameDraft("Box38", expectedHubGen = 381L)
        cp2.selectManager("mgr-b", expectedHubGen = 381L)
        cp2.submitAdd(st2.value.computerPairing.sessionToken, expectedHubGen = 381L)
        ioDispatcher.scheduler.advanceUntilIdle()
        synchronized(rt2.hubStorageLock) {
            val rC = cp2.prepareMachinesReconcileLocked(listOf(xConfirmed), sourceSocketGen = 1L)
            st2.value = rC(st2.value.withMachinesIndexed(listOf(xConfirmed)))
        }
        cp2.closePanel(expectedHubGen = 381L)
        val replNullHost = xOnlinePendingB.copy(hostname = null)
        val replActualHost = xOnlinePendingB.copy(hostname = "actual-repl-38.local")
        synchronized(rt2.hubStorageLock) {
            val rResolve = cp2.prepareMachinesReconcileLocked(listOf(replNullHost), sourceSocketGen = 1L)
            st2.value = rResolve(st2.value.withMachinesIndexed(listOf(replNullHost)))
        }
        cp2.openConfirmPanel("m-r38", expectedHubGen = 381L)
        synchronized(rt2.hubStorageLock) {
            val rHost = cp2.prepareMachinesReconcileLocked(listOf(replActualHost), sourceSocketGen = 1L)
            st2.value = rHost(st2.value.withMachinesIndexed(listOf(replActualHost)))
        }
        assertFalse(
            "P2-01(R38): Confirmed transition must not inherit old hostname onto replacement",
            st2.value.computerPairing.panelContinuityLost,
        )

        // 3. P1-02(R38), P1-03(R38), P1-04(R38) & P2-02(R38): Oversized equal-size replacement, floor clamp, fenced open/probe, teardown floor!
        val roster65 = (0 until 65).map { idx ->
            testMachine(id = "m-big-$idx", name = "Big$idx", online = true, trust = "confirmed")
        }
        val targetX = roster65[0]
        val extraY = testMachine(id = "m-big-extra", name = "Extra", online = true, trust = "confirmed")
        val pRt = SpatialHubRuntime()
        synchronized(pRt.hubStorageLock) {
            pRt.lifecycleGen = 382L
            pRt.hubCoroutineScope = r38Scope
        }
        val pSt = MutableStateFlow(
            SpatialUiState(workspaceMode = liveMode).withMachinesIndexed(roster65),
        )
        val probeCalls = java.util.concurrent.atomic.AtomicInteger(0)
        val openCalls = java.util.concurrent.atomic.AtomicInteger(0)
        val pp = SpatialPortPreviewCoordinator(pRt, pSt, ioDispatcher = ioDispatcher).apply {
            wireOverride = FakePortWire().apply {
                probeHandler = { _, _ ->
                    probeCalls.incrementAndGet()
                    PortProbe(listening = true, title = "Dev")
                }
                openHandler = { _ ->
                    openCalls.incrementAndGet()
                    error("unused")
                }
            }
        }
        val initialEpoch = pSt.value.portPreview.customConfigEpochFor("m-big-0")
        // Equal-size 65 -> 65 replacement (X -> Y -> X) must reject retained callback (P1-02).
        val roster65NoX = listOf(extraY) + roster65.drop(1)
        synchronized(pRt.hubStorageLock) {
            val idx1 = persona.spacepro.state.SpatialMachineIndexHolder.of(roster65NoX)
            val r1 = pp.prepareMachinesReconcileLocked(roster65NoX, idx1)
            pSt.value = r1(pSt.value.withMachinesIndexed(roster65NoX))
            val idx2 = persona.spacepro.state.SpatialMachineIndexHolder.of(roster65)
            val r2 = pp.prepareMachinesReconcileLocked(roster65, idx2)
            pSt.value = r2(pSt.value.withMachinesIndexed(roster65))
        }
        val epochAfter65Swap = pSt.value.portPreview.customConfigEpochFor("m-big-0")
        assertTrue("P1-02(R38): Equal-size 65-machine swap must advance floor", epochAfter65Swap > initialEpoch)
        pp.updateCustomPathDraft("m-big-0", "/stale", expectedHubGen = 382L, expectedConfigEpoch = initialEpoch)
        assertNull(pSt.value.portPreview.customPathDraftByMachine["m-big-0"])

        // Explicit epoch superseded by floor advancement must be clamped (P1-03).
        synchronized(pRt.hubStorageLock) {
            val rSmall = pp.prepareMachinesReconcileLocked(listOf(targetX))
            pSt.value = rSmall(pSt.value.withMachinesIndexed(listOf(targetX)))
            val rP = pp.prepareMachinesReconcileLocked(listOf(targetX.copy(trust = "pending")))
            pSt.value = rP(pSt.value.withMachinesIndexed(listOf(targetX.copy(trust = "pending"))))
            val rC = pp.prepareMachinesReconcileLocked(listOf(targetX))
            pSt.value = rC(pSt.value.withMachinesIndexed(listOf(targetX)))
        }
        val explicitEpoch = pSt.value.portPreview.customConfigEpochFor("m-big-0")
        synchronized(pRt.hubStorageLock) {
            val r65 = pp.prepareMachinesReconcileLocked(roster65, persona.spacepro.state.SpatialMachineIndexHolder.of(roster65))
            pSt.value = r65(pSt.value.withMachinesIndexed(roster65))
            val r64 = pp.prepareMachinesReconcileLocked(roster65.drop(1), persona.spacepro.state.SpatialMachineIndexHolder.of(roster65.drop(1)))
            pSt.value = r64(pSt.value.withMachinesIndexed(roster65.drop(1)))
            val rBack = pp.prepareMachinesReconcileLocked(roster65, persona.spacepro.state.SpatialMachineIndexHolder.of(roster65))
            pSt.value = rBack(pSt.value.withMachinesIndexed(roster65))
        }
        assertTrue(
            "P1-03(R38): Floor must clamp stale explicit epoch",
            pSt.value.portPreview.customConfigEpochFor("m-big-0") >= pSt.value.portPreview.customConfigEpochFloor &&
                pSt.value.portPreview.customConfigEpochFor("m-big-0") > explicitEpoch,
        )
        pp.updateCustomPathDraft("m-big-0", "/stale-explicit", expectedHubGen = 382L, expectedConfigEpoch = explicitEpoch)
        assertNull(pSt.value.portPreview.customPathDraftByMachine["m-big-0"])

        // Fenced openPortPreview/probePort reject stale captured epoch (P1-04).
        val staleOpenEpoch = explicitEpoch
        pp.openPortPreview("m-big-0", 3000, expectedHubGen = 382L, expectedConfigEpoch = staleOpenEpoch)
        pp.probePort("m-big-0", 3000, force = true, expectedHubGen = 382L, expectedConfigEpoch = staleOpenEpoch)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertEquals("P1-04(R38): Stale epoch open must be rejected", 0, openCalls.get())
        assertEquals("P1-04(R38): Stale epoch probe must be rejected", 0, probeCalls.get())

        // Teardown publishes matching internal epoch floor (P2-02).
        synchronized(pRt.hubStorageLock) {
            pp.takeCloseableForTeardownLocked()
            assertEquals(
                "P2-02(R38): Published floor must match coordinator floor after teardown",
                pp.currentCustomConfigEpochFloorLocked(),
                pSt.value.portPreview.customConfigEpochFloor,
            )
            assertTrue(pp.currentCustomConfigEpochFloorLocked() > 0L)
        }

        r38Scope.cancel()
    }

    @Test
    fun round39OverflowConfirmationFailClosedAndCustomActionCallbackEpoch() = runBlocking {
        val ioDispatcher = StandardTestDispatcher()
        val r39Scope = CoroutineScope(SupervisorJob() + Dispatchers.Unconfined)
        val roster = ManagerRoster(
            defaultId = "mgr-a",
            managers = listOf(
                HubManager(id = "mgr-a", name = "Manager A", online = true),
                HubManager(id = "mgr-b", name = "Manager B", online = true),
            ),
        )
        val liveMode = WorkspaceMode.Live("https://hub-39.example.test", "hub-39", ConnectionState.Online)
        val xWithHost = testMachine(
            id = "m-r39",
            name = "Box39",
            online = false,
            trust = "pending",
            errorCode = "never_connected",
            hostname = "orig-39.local",
            manager = "mgr-a",
        ).copy(os = "darwin")
        val xConfirmed = xWithHost.copy(trust = "confirmed", online = true, errorCode = null)
        val xOnlinePendingB = xWithHost.copy(manager = "mgr-b", online = true, errorCode = null)

        // 1. P1-01(R39): 64 empty rosters overflow history before confirmed -> empty -> Add completes; must fail closed!
        val rt1 = SpatialHubRuntime()
        synchronized(rt1.hubStorageLock) {
            rt1.lifecycleGen = 390L
            rt1.hubCoroutineScope = r39Scope
            rt1.attachedMachinesWorkbenches.add(1L)
        }
        val st1 = MutableStateFlow(
            SpatialUiState(
                workspaceMode = liveMode,
                hubFeatures = setOf(MachinesAddFeature, MachineTrustFeature),
            ).withMachinesIndexed(listOf(xWithHost)),
        )
        val addGate = CompletableDeferred<ComputerCode>()
        val cp1 = SpatialComputerPairingCoordinator(rt1, st1, ioDispatcher = ioDispatcher).apply {
            wireOverride = object : SpatialComputerPairingWire {
                override suspend fun roster(): ManagerRoster = roster
                override suspend fun add(name: String, os: ComputerOs, manager: String?): ComputerCode = addGate.await()
                override suspend fun again(machineId: String): ComputerCode = error("unused")
                override suspend fun machines(): List<Machine> = listOf(xWithHost)
                override suspend fun confirm(machineId: String) = Unit
                override suspend fun reject(machineId: String) = Unit
            }
            liveSocketGenerationOverrideForTest = { 1L }
            autoLoopEnabled = false
        }
        synchronized(rt1.hubStorageLock) {
            val r0 = cp1.prepareMachinesReconcileLocked(listOf(xWithHost), sourceSocketGen = 1L)
            st1.value = r0(st1.value.withMachinesIndexed(listOf(xWithHost)))
        }
        cp1.openAddPanel(expectedHubGen = 390L)
        ioDispatcher.scheduler.advanceUntilIdle()
        cp1.updateNameDraft("Box39", expectedHubGen = 390L)
        cp1.selectManager("mgr-b", expectedHubGen = 390L)
        cp1.submitAdd(st1.value.computerPairing.sessionToken, expectedHubGen = 390L)
        ioDispatcher.scheduler.runCurrent()
        synchronized(rt1.hubStorageLock) {
            repeat(64) {
                val rE = cp1.prepareMachinesReconcileLocked(emptyList(), sourceSocketGen = 1L)
                st1.value = rE(st1.value.withMachinesIndexed(emptyList()))
            }
            val rC = cp1.prepareMachinesReconcileLocked(listOf(xConfirmed), sourceSocketGen = 1L)
            st1.value = rC(st1.value.withMachinesIndexed(listOf(xConfirmed)))
            val rE2 = cp1.prepareMachinesReconcileLocked(emptyList(), sourceSocketGen = 1L)
            st1.value = rE2(st1.value.withMachinesIndexed(emptyList()))
        }
        addGate.complete(
            ComputerCode(
                machine = "m-r39",
                name = "Box39",
                pairUrl = "https://hub-39.example.test/pair/r39-1",
                expiresAt = System.currentTimeMillis() + 60_000L,
                trust = "pending",
                added = false,
                manager = "mgr-b",
            ),
        )
        ioDispatcher.scheduler.advanceUntilIdle()
        synchronized(rt1.hubStorageLock) {
            val rRestore = cp1.prepareMachinesReconcileLocked(listOf(xWithHost), sourceSocketGen = 1L)
            st1.value = rRestore(st1.value.withMachinesIndexed(listOf(xWithHost)))
        }
        cp1.closePanel(expectedHubGen = 390L)
        cp1.openConfirmPanel("m-r39", expectedHubGen = 390L)
        synchronized(rt1.hubStorageLock) {
            val rB = cp1.prepareMachinesReconcileLocked(listOf(xOnlinePendingB), sourceSocketGen = 1L)
            st1.value = rB(st1.value.withMachinesIndexed(listOf(xOnlinePendingB)))
        }
        assertTrue(
            "P1-01(R39): Overflowed Add observation must fail closed and reject pending replacement on reopen",
            st1.value.computerPairing.panelContinuityLost,
        )

        // 2. P2-01(R39): Retained custom Open/Probe callbacks carrying stale config epoch are rejected!
        val confirmedPv = testMachine(id = "m-pv39", name = "DevBox39", online = true, trust = "confirmed")
        val pRt = SpatialHubRuntime()
        synchronized(pRt.hubStorageLock) {
            pRt.lifecycleGen = 391L
            pRt.hubCoroutineScope = r39Scope
        }
        val pSt = MutableStateFlow(SpatialUiState(workspaceMode = liveMode).withMachinesIndexed(listOf(confirmedPv)))
        val probeCalls = java.util.concurrent.atomic.AtomicInteger(0)
        val openCalls = java.util.concurrent.atomic.AtomicInteger(0)
        val pp = SpatialPortPreviewCoordinator(pRt, pSt, ioDispatcher = ioDispatcher).apply {
            wireOverride = FakePortWire().apply {
                probeHandler = { _, _ ->
                    probeCalls.incrementAndGet()
                    PortProbe(listening = true, title = "Dev")
                }
                openHandler = { _ ->
                    openCalls.incrementAndGet()
                    error("unused")
                }
            }
        }
        val staleEpoch = pSt.value.portPreview.customConfigEpochFor("m-pv39")
        synchronized(pRt.hubStorageLock) {
            val rOmit = pp.prepareMachinesReconcileLocked(emptyList())
            pSt.value = rOmit(pSt.value.withMachinesIndexed(emptyList()))
            val rBack = pp.prepareMachinesReconcileLocked(listOf(confirmedPv))
            pSt.value = rBack(pSt.value.withMachinesIndexed(listOf(confirmedPv)))
        }
        val freshEpoch = pSt.value.portPreview.customConfigEpochFor("m-pv39")
        pp.updateCustomPortDraft("m-pv39", "5173", expectedHubGen = 391L, expectedConfigEpoch = freshEpoch)
        pp.probeCustomPort("m-pv39", expectedHubGen = 391L, expectedConfigEpoch = staleEpoch)
        pp.openCustomPort("m-pv39", expectedHubGen = 391L, expectedConfigEpoch = staleEpoch)
        // P2-01(R40): Retained discovered-port open/probe callbacks carrying stale config epoch are rejected!
        pp.openPortPreview("m-pv39", 5173, path = "/", secure = false, listed = true, title = "Dev", expectedHubGen = 391L, expectedConfigEpoch = staleEpoch)
        pp.probePort("m-pv39", 5173, expectedHubGen = 391L, expectedConfigEpoch = staleEpoch)
        ioDispatcher.scheduler.advanceUntilIdle()
        assertEquals("P2-01(R39): Stale probeCustomPort/probePort callback must be rejected", 0, probeCalls.get())
        assertEquals("P2-01(R39/R40): Stale openCustomPort/openPortPreview callback must be rejected", 0, openCalls.get())

        r39Scope.cancel()
    }
}
