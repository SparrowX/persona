package persona.core.domain.sort

import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.async
import kotlinx.coroutines.awaitAll
import kotlinx.coroutines.test.runTest
import persona.core.contracts.CodexTakeoverCapability
import persona.core.contracts.CoreText
import persona.core.contracts.JsonCodec
import persona.core.contracts.Machine
import persona.core.contracts.PendingSwitch
import persona.core.contracts.Session
import persona.core.contracts.SessionCapabilities
import persona.core.contracts.api.AgentCreationService
import persona.core.contracts.api.AgentDirectories
import persona.core.contracts.api.AgentLauncher
import persona.core.contracts.api.AgentStartRequest
import persona.core.contracts.api.AgentStartResult
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Assert.fail
import org.junit.Test
import java.util.concurrent.atomic.AtomicInteger

/**
 * Resume in Terminal (#5565): what the chat's ⋯ offers for an Agent that isn't running, the same cases as iOS
 * `TerminalResumeTests` and web `agent-resume.test.ts`.
 */
class TerminalResumeTest {
    private val stoppedCaps = SessionCapabilities(read = true, terminal = true)

    private fun session(
        status: String = "offline",
        agent: String? = "claude",
        surface: String? = "cli",
        sourceKind: String? = null,
        capabilities: SessionCapabilities? = null,
        readOnlyReason: String? = null,
        assistant: Boolean = false,
        starting: Boolean = false,
    ) = Session(
        machineId = "m",
        sessionId = "s1",
        title = "Tidy the notes",
        cwd = "/tmp/p",
        status = status,
        agent = agent,
        agentSurface = surface,
        sourceKind = sourceKind,
        capabilities = capabilities,
        readOnlyReason = readOnlyReason,
        assistant = assistant,
        starting = starting,
    )

    private fun machine(hosts: List<String>?): Machine =
        JsonCodec.decodeFromString(
            buildString {
                append("""{"id":"m","name":"Mac mini","kind":"ssh","online":true""")
                if (hosts != null) append(""","engine_hosts":${hosts.joinToString(",", "[", "]") { "\"$it\"" }}""")
                append("}")
            },
        )

    private fun stopped(
        status: String = "offline",
        agent: String? = "claude",
        sourceKind: String? = null,
        starting: Boolean = false,
        assistant: Boolean = false,
        surface: String? = "cli",
    ) = session(
        status = status,
        agent = agent,
        surface = surface,
        sourceKind = sourceKind,
        capabilities = stoppedCaps,
        readOnlyReason = "stopped",
        starting = starting,
        assistant = assistant,
    )

    @Test fun aStoppedAgentIsOffered() {
        val herdr = machine(listOf("herdr"))
        assertEquals(TerminalResume.Available, terminalResume(stopped(), herdr))
        assertEquals(TerminalResume.Available, terminalResume(stopped(status = "interrupted"), herdr))
        val codex = stopped(agent = "codex", sourceKind = "codex_history")
        assertTrue("a Codex thread nothing has open is a stopped Agent too", codex.isStoppedAgent)
        assertEquals(TerminalResume.Available, terminalResume(codex, herdr))
        assertEquals(
            "a hub before engine sets: the node's word holds",
            TerminalResume.Available,
            terminalResume(stopped(), machine(null)),
        )
        assertEquals(TerminalResume.Available, terminalResume(stopped(), null))
    }

    @Test fun unknownStatusIsHidden() {
        val herdr = machine(listOf("herdr"))
        assertEquals(TerminalResume.Hidden, terminalResume(stopped(status = "unknown"), herdr))
        assertFalse(stopped(status = "unknown").isStoppedAgent)
    }

    @Test fun noTerminalEngineDisablesItSayingWhy() {
        val none = machine(emptyList())
        assertEquals(
            "listed there without capabilities, as the node does",
            TerminalResume.NoEngine,
            terminalResume(session(), none),
        )
        assertEquals(
            TerminalResume.NoEngine,
            terminalResume(
                session(agent = "codex", sourceKind = "codex_history", capabilities = SessionCapabilities(read = true)),
                none,
            ),
        )
        assertEquals(
            "engines turned off since the row was listed",
            TerminalResume.NoEngine,
            terminalResume(stopped(), none),
        )
    }

    @Test fun notWhileItRuns() {
        val herdr = machine(listOf("herdr"))
        val none = machine(emptyList())
        assertEquals(TerminalResume.Hidden, terminalResume(session(status = "idle"), herdr))
        val elsewhere = session(
            status = "idle",
            sourceKind = "claude_cli",
            capabilities = SessionCapabilities(read = true, send = true),
        )
        assertEquals(
            "a second claude would write the same transcript",
            TerminalResume.Hidden,
            terminalResume(elsewhere, herdr),
        )
        assertEquals(TerminalResume.Hidden, terminalResume(elsewhere, none))
        assertEquals(TerminalResume.Hidden, terminalResume(stopped(starting = true), herdr))
    }

    @Test fun leftOutRows() {
        val herdr = machine(listOf("herdr"))
        val none = machine(emptyList())
        assertEquals(TerminalResume.Hidden, terminalResume(stopped(assistant = true), herdr))
        assertEquals(TerminalResume.Hidden, terminalResume(session(assistant = true), none))
        assertEquals(
            "a message reopens it in the app",
            TerminalResume.Hidden,
            terminalResume(session(surface = "desktop"), none),
        )
        assertEquals(
            TerminalResume.Hidden,
            terminalResume(
                session(agent = "dsh", sourceKind = "runtime", capabilities = SessionCapabilities(read = true)),
                none,
            ),
        )
        assertEquals(
            "an older node's row does not say it can",
            TerminalResume.Hidden,
            terminalResume(session(), herdr),
        )
        val appThread = session(agent = "codex", sourceKind = "codex_history", capabilities = SessionCapabilities(read = true))
        assertFalse("a Codex App thread has no terminal", appThread.isStoppedAgent)
        assertEquals(TerminalResume.Hidden, terminalResume(appThread, herdr))
        assertEquals(TerminalResume.Hidden, terminalResume(null, herdr))
    }

    @Test fun stoppedAgentMatchesCapabilities() {
        val stopped = stopped()
        assertTrue(stopped.isStoppedAgent)
        assertFalse(stopped.copy(status = "idle").isStoppedAgent)
        assertFalse(stopped.copy(capabilities = SessionCapabilities(read = true, terminal = true, send = true)).isStoppedAgent)
        assertFalse(stopped.copy(capabilities = SessionCapabilities(read = true)).isStoppedAgent)
        assertFalse(stopped.copy(sourceKind = "claude_cli").isStoppedAgent)
        assertTrue(stopped.copy(agent = "codex", sourceKind = "codex_history").isStoppedAgent)
        assertFalse(stopped.copy(assistant = true).isStoppedAgent)
    }

    @Test fun stoppedAgentsKeepReadingAndTerminalButTakeNoMessagesOrAnswers() {
        for (status in listOf("offline", "interrupted")) {
            val session = stopped(status = status)
            assertTrue(session.canRead)
            assertTrue(session.canTerminal)
            assertFalse(session.canSend)
            assertFalse(session.canApprove)
            assertFalse(session.canInterrupt)
            assertFalse(session.canChangeModes)
        }
        assertTrue("older nodes without capabilities keep their behavior", session().canSend)
        assertTrue(stopped().copy(status = "idle", capabilities = stoppedCaps.copy(send = true)).canSend)
        assertTrue("assistant conversations can be reopened by messaging", stopped(assistant = true).canSend)
    }

    @Test fun canResumeOnSendAndComposeRespectAllBoundaries() {
        val onlineHerdr = machine(listOf("herdr"))
        val noEngine = machine(emptyList())
        val offline = onlineHerdr.copy(online = false)
        val pendingTrust = onlineHerdr.copy(trust = "pending")
        val stoppedClaude = stopped()
        val stoppedInterrupted = stopped(status = "interrupted")
        val stoppedCodex = stopped(agent = "codex", sourceKind = "codex_history")
        val codexTakeover = stoppedCodex.copy(
            capabilities = stoppedCaps.copy(takeover = CodexTakeoverCapability(running = false, canResume = true)),
        )
        val codexReadOnly = session(
            agent = "codex",
            sourceKind = "codex_history",
            capabilities = SessionCapabilities(read = true, takeover = CodexTakeoverCapability(running = true, canResume = false)),
        )
        val live = stoppedClaude.copy(status = "idle", capabilities = stoppedCaps.copy(send = true))

        assertTrue(canResumeOnSend(stoppedClaude, onlineHerdr))
        assertTrue(canResumeOnSend(stoppedInterrupted, onlineHerdr))
        assertTrue(canResumeOnSend(stoppedCodex, onlineHerdr))
        assertTrue(canResumeOnSend(stoppedClaude, machine(null)))
        assertTrue(canResumeOnSend(stoppedClaude, null))

        assertFalse(canResumeOnSend(stoppedClaude, offline))
        assertFalse(canResumeOnSend(stoppedClaude, pendingTrust))
        assertFalse(canResumeOnSend(stoppedClaude, noEngine))
        assertFalse(canResumeOnSend(stoppedClaude, onlineHerdr, readOnly = true))
        assertFalse(canResumeOnSend(stoppedClaude, onlineHerdr, archived = true))
        assertFalse(canResumeOnSend(stoppedClaude, onlineHerdr, assistant = true))
        assertFalse(canResumeOnSend(stoppedClaude, onlineHerdr, subagent = true))
        assertFalse(canResumeOnSend(stoppedClaude.copy(archived = true), onlineHerdr))
        assertFalse(canResumeOnSend(stoppedClaude.copy(deleted = true), onlineHerdr))
        assertFalse(canResumeOnSend(stoppedClaude.copy(guest = true), onlineHerdr))
        assertFalse(canResumeOnSend(stoppedClaude.copy(isSubagent = true), onlineHerdr))
        assertFalse(canResumeOnSend(stoppedClaude.copy(starting = true), onlineHerdr))
        assertFalse(canResumeOnSend(codexTakeover, onlineHerdr))
        assertFalse(canResumeOnSend(codexReadOnly, onlineHerdr))
        assertFalse(canResumeOnSend(live, onlineHerdr))
        assertFalse(canResumeOnSend(null, onlineHerdr))

        assertTrue(canComposeSession(stoppedClaude, onlineHerdr))
        assertTrue(canComposeSession(stoppedCodex, onlineHerdr))
        assertTrue(canComposeSession(live, onlineHerdr))
        assertTrue(canComposeSession(null, onlineHerdr))
        assertFalse(canComposeSession(stoppedClaude, offline))
        assertFalse(canComposeSession(stoppedClaude, noEngine))
        assertFalse(canComposeSession(stoppedClaude, onlineHerdr, readOnly = true))
        assertFalse(canComposeSession(stoppedClaude.copy(archived = true), onlineHerdr))
        assertFalse(canComposeSession(codexTakeover, onlineHerdr))
        assertFalse(canComposeSession(codexReadOnly, onlineHerdr))
    }

    @Test fun stoppedResumeStartRequestCarriesPendingModesAndModel() {
        val base = stopped().copy(
            launcher = "claude-work",
            permissionMode = "plan",
            requestedModel = "sonnet",
            effort = "high",
        )
        val req = stoppedResumeStartRequest(base)
        assertEquals("m", req.machineId)
        assertEquals("/tmp/p", req.cwd)
        assertEquals("claude-work", req.launcher)
        assertEquals("s1", req.resumeSessionId)
        assertEquals("plan", req.permissionMode)
        assertEquals("sonnet", req.model)
        assertEquals("high", req.effort)

        val bypassAndSwitch = base.copy(
            bypassPending = true,
            pendingSwitch = PendingSwitch(launcher = "alt", model = "opus", effort = "max"),
        )
        val req2 = stoppedResumeStartRequest(bypassAndSwitch)
        assertEquals("bypassPermissions", req2.permissionMode)
        assertEquals("opus", req2.model)
        assertEquals("max", req2.effort)

        val defaultModel = base.copy(requestedModel = "", permissionMode = null, effort = null)
        val req3 = stoppedResumeStartRequest(defaultModel)
        assertNull(req3.model)
        assertNull(req3.permissionMode)
        assertNull(req3.effort)
    }

    @Test fun pendingPermissionModeDecodesFromWireAndTakesPriorityOnResume() {
        val decoded = JsonCodec.decodeFromString<Session>(
            """{"machine_id":"m","session_id":"s1","status":"offline","permission_mode":"bypassPermissions","pending_permission_mode":"default","capabilities":{"read":true,"terminal":true}}""",
        )
        assertEquals("bypassPermissions", decoded.permissionMode)
        assertEquals("default", decoded.pendingPermissionMode)
        assertEquals("default", stoppedResumeStartRequest(decoded).permissionMode)

        val omitted = JsonCodec.decodeFromString<Session>("""{"machine_id":"m","session_id":"s1"}""")
        assertNull(omitted.pendingPermissionMode)
        val explicitNull = JsonCodec.decodeFromString<Session>(
            """{"machine_id":"m","session_id":"s1","pending_permission_mode":null}""",
        )
        assertNull(explicitNull.pendingPermissionMode)

        // Explicit pending_permission_mode wins over both legacy bypassPending and stale effective permissionMode.
        val pendingDowngradeWithStaleBypass = stopped().copy(
            permissionMode = "bypassPermissions",
            pendingPermissionMode = "  plan  ",
            bypassPending = true,
        )
        assertEquals("plan", stoppedResumeStartRequest(pendingDowngradeWithStaleBypass).permissionMode)

        // Blank pending_permission_mode falls back to legacy bypassPending, then effective permissionMode.
        val blankPendingWithBypass = stopped().copy(
            permissionMode = "default",
            pendingPermissionMode = "   ",
            bypassPending = true,
        )
        assertEquals("bypassPermissions", stoppedResumeStartRequest(blankPendingWithBypass).permissionMode)

        val savedWithoutPending = stopped().copy(
            permissionMode = "acceptEdits",
            pendingPermissionMode = null,
            bypassPending = false,
        )
        assertEquals("acceptEdits", stoppedResumeStartRequest(savedWithoutPending).permissionMode)
    }

    @Test fun coordinatorDeduplicatesConcurrentResumesAndAllowsRetryAfterFailure() = runTest {
        val calls = AtomicInteger(0)
        val gate = CompletableDeferred<AgentStartResult>()
        val target = stopped()
        val live = target.copy(status = "idle", capabilities = stoppedCaps.copy(send = true))
        val service = object : AgentCreationService {
            override val scope = "test"
            override suspend fun launchers(machineId: String) = emptyList<AgentLauncher>()
            override suspend fun directories(machineId: String, path: String) = AgentDirectories(path = path)
            override suspend fun start(request: AgentStartRequest, operationId: String): AgentStartResult {
                calls.incrementAndGet()
                return gate.await()
            }
            override suspend fun operation(operationId: String) = AgentStartResult.Unknown
        }
        val coordinator = StoppedAgentResumeCoordinator({ service })

        val first = async { coordinator.resume(target) }
        val second = async { coordinator.resume(target) }
        testScheduler.advanceUntilIdle()
        assertTrue(coordinator.isResuming(target.key))
        assertEquals(1, calls.get())

        gate.complete(AgentStartResult.Created(live))
        val results = awaitAll(first, second)
        assertEquals(listOf(live, live), results)
        assertEquals(1, calls.get())
        assertFalse(coordinator.isResuming(target.key))

        // Failure releases the in-flight slot so the next retry can start fresh.
        var failNext = true
        val retryCalls = AtomicInteger(0)
        val flakey = object : AgentCreationService {
            override val scope = "test"
            override suspend fun launchers(machineId: String) = emptyList<AgentLauncher>()
            override suspend fun directories(machineId: String, path: String) = AgentDirectories(path = path)
            override suspend fun start(request: AgentStartRequest, operationId: String): AgentStartResult {
                retryCalls.incrementAndGet()
                return if (failNext) AgentStartResult.Rejected(CoreText.plain("Directory missing"))
                else AgentStartResult.Created(live)
            }
            override suspend fun operation(operationId: String) = AgentStartResult.Unknown
        }
        val retryCoordinator = StoppedAgentResumeCoordinator({ flakey })
        try {
            retryCoordinator.resume(target)
            fail("Expected rejection")
        } catch (error: StoppedAgentResumeException) {
            assertEquals(StoppedResumeFailureKind.Rejected, error.kind)
            assertEquals("Directory missing", error.hubMessage?.shown)
        }
        assertFalse(retryCoordinator.isResuming(target.key))
        failNext = false
        assertEquals(live, retryCoordinator.resume(target))
        assertEquals(2, retryCalls.get())
    }

    @Test fun coordinatorHandsOverWhenOwningCallerCancels() = runTest {
        val firstStarted = CompletableDeferred<Unit>()
        val firstGate = CompletableDeferred<AgentStartResult>()
        val calls = AtomicInteger(0)
        val target = stopped()
        val live = target.copy(status = "idle", capabilities = stoppedCaps.copy(send = true))
        val service = object : AgentCreationService {
            override val scope = "test"
            override suspend fun launchers(machineId: String) = emptyList<AgentLauncher>()
            override suspend fun directories(machineId: String, path: String) = AgentDirectories(path = path)
            override suspend fun start(request: AgentStartRequest, operationId: String): AgentStartResult {
                return if (calls.incrementAndGet() == 1) {
                    firstStarted.complete(Unit)
                    firstGate.await()
                } else {
                    AgentStartResult.Created(live)
                }
            }
            override suspend fun operation(operationId: String) = AgentStartResult.Unknown
        }
        val coordinator = StoppedAgentResumeCoordinator({ service })

        val owner = async { coordinator.resume(target) }
        firstStarted.await()
        val follower = async { coordinator.resume(target) }
        testScheduler.advanceUntilIdle()
        assertEquals(1, calls.get())

        owner.cancel()
        assertEquals(live, follower.await())
        assertEquals(2, calls.get())
        assertFalse(coordinator.isResuming(target.key))
    }

    @Test fun coordinatorMapsUnavailablePendingAndUncertainResults() = runTest {
        val target = stopped()
        val unavailable = StoppedAgentResumeCoordinator({ null })
        try {
            unavailable.resume(target)
            fail("Expected Unavailable")
        } catch (error: StoppedAgentResumeException) {
            assertEquals(StoppedResumeFailureKind.Unavailable, error.kind)
        }

        for ((result, expected) in listOf(
            AgentStartResult.Pending to StoppedResumeFailureKind.Pending,
            AgentStartResult.Unknown to StoppedResumeFailureKind.Uncertain,
        )) {
            val stub = object : AgentCreationService {
                override val scope = "test"
                override suspend fun launchers(machineId: String) = emptyList<AgentLauncher>()
                override suspend fun directories(machineId: String, path: String) = AgentDirectories(path = path)
                override suspend fun start(request: AgentStartRequest, operationId: String) = result
                override suspend fun operation(operationId: String) = AgentStartResult.Unknown
            }
            try {
                StoppedAgentResumeCoordinator({ stub }).resume(target)
                fail("Expected $expected")
            } catch (error: StoppedAgentResumeException) {
                assertEquals(expected, error.kind)
            }
        }
    }
}
