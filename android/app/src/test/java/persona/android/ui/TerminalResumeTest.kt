package persona.android.ui

import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.async
import kotlinx.coroutines.awaitAll
import kotlinx.coroutines.test.runTest
import persona.core.contracts.CoreText
import persona.core.contracts.Machine
import persona.core.contracts.Session
import persona.core.contracts.SessionCapabilities
import persona.core.contracts.api.AgentCreationService
import persona.core.contracts.api.AgentDirectories
import persona.core.contracts.api.AgentLauncher
import persona.core.contracts.api.AgentStartRequest
import persona.core.contracts.api.AgentStartResult
import persona.core.domain.sort.StoppedAgentResumeCoordinator
import persona.feature.terminal.TerminalResumeFailed
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Assert.fail
import org.junit.Test
import java.util.concurrent.atomic.AtomicInteger

/** What the terminal page's Resume can bring back (#4345 / #5565) and shared single-flight resume coordination. */
class TerminalResumeTest {
    @Test fun stoppedAgentAndClaudeWithoutSource() {
        val stopped = Session(
            machineId = "m",
            sessionId = "s",
            cwd = "/tmp/p",
            status = "offline",
            agent = "claude",
            capabilities = SessionCapabilities(read = true, terminal = true),
        )
        assertTrue(resumableInTerminal(stopped))
        assertTrue(resumableInTerminal(stopped.copy(agent = "codex", sourceKind = "codex_history")))
        // As iOS TerminalPanel.canResume: Claude without a source is resumable when the terminal shows NoTerminal.
        assertTrue(resumableInTerminal(Session(machineId = "m", sessionId = "s", cwd = "/tmp/p", status = "offline")))
        assertTrue(resumableInTerminal(stopped.copy(status = "idle", capabilities = null)))
        assertFalse(resumableInTerminal(stopped.copy(assistant = true)))
        assertFalse(resumableInTerminal(stopped.copy(starting = true)))
        assertFalse(resumableInTerminal(Session(machineId = "m", sessionId = "s", cwd = "", status = "offline")))
        assertFalse(resumableInTerminal(stopped.copy(sourceKind = "claude_cli", capabilities = SessionCapabilities(read = true, send = true))))
    }

    @Test fun sessionTerminalResumerSharesSingleFlightCoordinatorAndMapsRejections() = runTest {
        val stopped = Session(
            machineId = "m",
            sessionId = "s",
            cwd = "/tmp/p",
            status = "offline",
            agent = "claude",
            launcher = "claude",
            permissionMode = "bypassPermissions",
            pendingPermissionMode = "default",
            capabilities = SessionCapabilities(read = true, terminal = true),
        )
        val live = stopped.copy(status = "idle", permissionMode = "default", pendingPermissionMode = null, capabilities = SessionCapabilities(read = true, send = true, terminal = true))
        val gate = CompletableDeferred<AgentStartResult>()
        val starts = AtomicInteger(0)
        var capturedRequest: AgentStartRequest? = null
        val creation = object : AgentCreationService {
            override val scope = "test"
            override suspend fun launchers(machineId: String) = emptyList<AgentLauncher>()
            override suspend fun directories(machineId: String, path: String) = AgentDirectories(path = path)
            override suspend fun start(request: AgentStartRequest, operationId: String): AgentStartResult {
                starts.incrementAndGet()
                capturedRequest = request
                return gate.await()
            }
            override suspend fun operation(operationId: String) = AgentStartResult.Unknown
        }
        val coordinator = StoppedAgentResumeCoordinator({ creation })
        val resumer = SessionTerminalResumer(
            sessions = { listOf(stopped) },
            creation = { creation },
            machines = { listOf(Machine("m", "Workstation", online = true, engineHosts = listOf("herdr"))) },
            coordinator = coordinator,
        )
        assertTrue(resumer.canResume(stopped.key))
        val chatResume = async { coordinator.resume(stopped) }
        val terminalResume = async { resumer.resume(stopped.key) }
        testScheduler.advanceUntilIdle()
        assertEquals(1, starts.get())
        assertEquals("default", capturedRequest?.permissionMode)
        gate.complete(AgentStartResult.Created(live))
        awaitAll(chatResume, terminalResume)
        assertEquals(1, starts.get())

        val rejectedCreation = object : AgentCreationService {
            override val scope = "test"
            override suspend fun launchers(machineId: String) = emptyList<AgentLauncher>()
            override suspend fun directories(machineId: String, path: String) = AgentDirectories(path = path)
            override suspend fun start(request: AgentStartRequest, operationId: String) =
                AgentStartResult.Rejected(CoreText.plain("no such directory"))
            override suspend fun operation(operationId: String) = AgentStartResult.Unknown
        }
        val rejecting = SessionTerminalResumer(
            sessions = { listOf(stopped) },
            creation = { rejectedCreation },
        )
        try {
            rejecting.resume(stopped.key)
            fail("Expected TerminalResumeFailed")
        } catch (error: TerminalResumeFailed) {
            assertEquals("no such directory", error.message)
        }
    }
}
