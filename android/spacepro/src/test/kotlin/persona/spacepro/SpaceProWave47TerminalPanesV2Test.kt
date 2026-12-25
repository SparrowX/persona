package persona.spacepro

import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.emptyFlow
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.test.StandardTestDispatcher
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertSame
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.Machine
import persona.core.contracts.ServerEvent
import persona.core.contracts.SessionKey
import persona.core.contracts.TerminalControlEvent
import persona.core.contracts.TerminalEvent
import persona.core.contracts.api.AgentLauncher
import persona.core.contracts.api.ConnectionState
import persona.core.hub.HubError
import persona.core.hub.HubFailure
import persona.core.contracts.api.NewPaneTab
import persona.core.contracts.api.PaneAbilities
import persona.core.contracts.api.PaneAgentResult
import persona.core.contracts.api.PaneGitOp
import persona.core.contracts.api.PaneGitResult
import persona.core.contracts.api.PaneHost
import persona.core.contracts.api.PaneItem
import persona.core.contracts.api.PaneSpace
import persona.core.contracts.api.PaneTab
import persona.core.contracts.api.PanesResponse
import persona.core.contracts.api.TerminalPanes
import persona.core.contracts.api.TerminalScreen
import persona.core.contracts.api.TerminalSize
import persona.core.contracts.api.TerminalTransport
import persona.core.domain.engines.HostAbilitiesSnapshot
import persona.spacepro.state.SpatialAgentModesState
import persona.spacepro.state.SpatialHubRuntime
import persona.spacepro.state.SpatialTerminalControlState
import persona.spacepro.state.SpatialTerminalCoordinator
import persona.spacepro.state.SpatialTerminalPanesCoordinator
import persona.spacepro.state.SpatialTerminalPanesModel
import persona.spacepro.state.SpatialTerminalPanesState
import persona.spacepro.state.SpatialTerminalV2Model
import persona.spacepro.state.SpatialUiState
import persona.spacepro.state.TerminalGeometry
import persona.spacepro.state.TerminalPanelRole
import persona.spacepro.state.WorkspaceMode

class SpaceProWave47TerminalPanesV2Test {

    private data class RecordedGitRequest(
        val machineId: String,
        val op: PaneGitOp,
        val pane: String?,
        val workspaceId: String?,
        val kind: String?,
    )

    private class FakeTransport(
        featuresInit: Set<String> = emptySet(),
        var screenText: String = "hello from orca",
    ) : TerminalTransport {
        override val connection: StateFlow<ConnectionState> = MutableStateFlow(ConnectionState.Online)
        override val features: StateFlow<Set<String>> = MutableStateFlow(featuresInit)
        override val events: Flow<ServerEvent> = emptyFlow()
        var subscribeCount = 0
        var subscribeFitCount = 0
        var lastFitSize: TerminalSize? = null
        var lastTakeover: Boolean = false
        var inputCalls = 0
        var screenCalls = 0

        override fun subscribe(
            key: SessionKey,
            epoch: String?,
            after: Int,
            size: TerminalSize?,
            takeover: Boolean,
        ): Boolean {
            subscribeCount += 1
            lastTakeover = takeover
            return true
        }

        override fun subscribeFit(
            key: SessionKey,
            epoch: String?,
            after: Int,
            size: TerminalSize,
            takeover: Boolean,
        ): Boolean {
            subscribeFitCount += 1
            lastFitSize = size
            lastTakeover = takeover
            return true
        }

        override fun unsubscribe(key: SessionKey) = Unit
        override fun input(
            key: SessionKey,
            text: String,
            size: TerminalSize?,
            scroll: Int,
            at: persona.core.contracts.api.TerminalCellPosition?,
            click: persona.core.contracts.api.TerminalCellPosition?,
        ): Boolean {
            inputCalls += 1
            return true
        }

        override suspend fun screen(key: SessionKey): TerminalScreen {
            screenCalls += 1
            return TerminalScreen(text = screenText)
        }
    }

    private class FakePanesApi(
        var writable: Boolean = true,
        var gitHandler: suspend (String, PaneGitOp, String?, String?, String?) -> PaneGitResult = { _, op, _, _, _ ->
            PaneGitResult(op = op.wire, outcome = PaneGitResult.OUTCOME_FETCHED, message = "ok")
        },
        var agentHandler: suspend (String, String, String) -> PaneAgentResult = { _, _, _ ->
            PaneAgentResult(sessionId = "sess-47")
        },
        var panesHandler: suspend (String) -> PanesResponse = { PanesResponse() },
    ) : TerminalPanes {
        override val available: Flow<Boolean> = MutableStateFlow(true)
        override fun canWrite(machineId: String): Boolean = writable
        val gitRequests = mutableListOf<RecordedGitRequest>()
        val agentRequests = mutableListOf<Triple<String, String, String>>()
        override suspend fun panes(machineId: String): PanesResponse = panesHandler(machineId)
        override suspend fun newTab(machineId: String, workspaceId: String, kind: String?, cwd: String?): NewPaneTab =
            error("unused")
        override suspend fun gitPaneAction(
            machineId: String,
            op: PaneGitOp,
            pane: String?,
            workspaceId: String?,
            kind: String?,
        ): PaneGitResult {
            gitRequests.add(RecordedGitRequest(machineId, op, pane, workspaceId, kind))
            return gitHandler(machineId, op, pane, workspaceId, kind)
        }
        override suspend fun runAgentInPane(machineId: String, pane: String, launcher: String): PaneAgentResult {
            agentRequests.add(Triple(machineId, pane, launcher))
            return agentHandler(machineId, pane, launcher)
        }
    }

    private fun testHost(
        git: Boolean = true,
        runHere: Boolean = true,
    ): PaneHost = PaneHost(
        kind = "herdr",
        stream = true,
        control = true,
        newTab = true,
        abilities = PaneAbilities(rename = true, closePane = true, split = true, closeTab = true, git = git, runHere = runHere),
        workspaces = listOf(PaneSpace(id = "ws-1", label = "persona", cwd = "/work/persona", branch = "main")),
        tabs = listOf(PaneTab(id = "tab-1", workspaceId = "ws-1", label = "shell")),
        panes = listOf(
            PaneItem(pane = "w1:p1", terminal = "pane:w1:p1", tabId = "tab-1", workspaceId = "ws-1", title = "zsh", foreground = "zsh"),
            PaneItem(
                pane = "w1:p2",
                terminal = "pane:w1:p2",
                tabId = "tab-1",
                workspaceId = "ws-1",
                title = "Claude Code",
                agent = "claude",
                sessionId = "sess-existing",
            ),
        ),
    )

    @Test
    fun fontZoomClampStepPercentAndRowGeometry() {
        assertEquals(SpatialTerminalV2Model.MIN_FONT_ZOOM, SpatialTerminalV2Model.clampFontZoom(0.1f), 0.0001f)
        assertEquals(SpatialTerminalV2Model.MAX_FONT_ZOOM, SpatialTerminalV2Model.clampFontZoom(4.0f), 0.0001f)
        assertEquals(SpatialTerminalV2Model.DEFAULT_FONT_ZOOM, SpatialTerminalV2Model.clampFontZoom(Float.NaN), 0.0001f)
        assertEquals(1.125f, SpatialTerminalV2Model.stepFontZoom(1.0f, +1), 0.0001f)
        assertEquals(0.875f, SpatialTerminalV2Model.stepFontZoom(1.0f, -1), 0.0001f)
        assertEquals("100%", SpatialTerminalV2Model.formatFontZoomPercent(1.0f))
        assertEquals("175%", SpatialTerminalV2Model.formatFontZoomPercent(2.5f))

        val fontSp = 12f * 1.75f
        val lineSpacingDp = 2f
        val cell = TerminalGeometry.estimateCell(fontSp = fontSp, lineSpacingDp = lineSpacingDp, fontScale = 1f)
        val fitted = TerminalGeometry.fit(widthDp = 500f, heightDp = 400f, cell = cell)
        assertTrue(fitted.rows * (fontSp * 1.2f + lineSpacingDp) <= 400f + 0.01f)
    }

    @Test
    fun scrollbackSearchIsCaseInsensitiveBoundedAndWrapsNavigation() {
        val lines = listOf("Error: failed", "ok", "ERROR again error")
        assertTrue(SpatialTerminalV2Model.findScrollbackMatches(lines, "   ").isEmpty())
        val hits = SpatialTerminalV2Model.findScrollbackMatches(lines, "error")
        assertEquals(3, hits.size)
        assertEquals(0, hits[0].lineIndex)
        assertEquals(2, hits[1].lineIndex)
        assertEquals(2, hits[2].lineIndex)
        assertEquals(1, SpatialTerminalV2Model.stepMatchIndex(0, hits.size, +1))
        assertEquals(2, SpatialTerminalV2Model.stepMatchIndex(0, hits.size, -1))
        assertEquals(0, SpatialTerminalV2Model.stepMatchIndex(2, hits.size, +1))
        assertEquals(-1, SpatialTerminalV2Model.stepMatchIndex(0, 0, +1))

        val huge = List(100) { "err err err err err err err err" }
        val capped = SpatialTerminalV2Model.findScrollbackMatches(huge, "err", maxMatches = 12)
        assertEquals(12, capped.size)
    }

    @Test
    fun launcherAllowlistOutcomeAllowlistAndControlDeckKeys() {
        assertTrue(SpatialTerminalV2Model.isValidLauncher("claude"))
        assertTrue(SpatialTerminalV2Model.isValidLauncher("codex"))
        assertFalse(SpatialTerminalV2Model.isValidLauncher(""))
        assertFalse(SpatialTerminalV2Model.isValidLauncher("claude --yolo"))
        assertFalse(SpatialTerminalV2Model.isValidLauncher("claude\nwhoami"))
        assertFalse(SpatialTerminalV2Model.isValidLauncher("a".repeat(65)))

        val launchers = listOf(
            AgentLauncher(name = "claude", displayName = "Claude", agentType = "claude", runHere = true),
            AgentLauncher(name = "codex", displayName = "Codex", agentType = "codex", runHere = false),
        )
        assertTrue(SpatialTerminalV2Model.isLauncherAllowed("claude", launchers))
        assertFalse(SpatialTerminalV2Model.isLauncherAllowed("codex", launchers))
        assertFalse(SpatialTerminalV2Model.isLauncherAllowed("mystery", launchers))

        assertEquals("", SpatialTerminalV2Model.normalizeOutcome(PaneGitOp.Push, PaneGitResult(outcome = "", message = "No commits")))
        assertEquals("", SpatialTerminalV2Model.normalizeOutcome(PaneGitOp.Pull, PaneGitResult(outcome = "secret_token=abc")))
        assertEquals(
            PaneGitResult.OUTCOME_NOTHING_TO_PUSH,
            SpatialTerminalV2Model.normalizeOutcome(PaneGitOp.Push, PaneGitResult(outcome = PaneGitResult.OUTCOME_NOTHING_TO_PUSH)),
        )

        // P2-01(R6/R7): Authoritative mid-line editing and Unicode surrogate-pair safety.
        val r1 = persona.spacepro.state.DemoTerminalInput.apply("", emptyList(), "abc", 0)
        val r2 = persona.spacepro.state.DemoTerminalInput.apply(r1.line, listOf("left"), "", r1.cursorCol)
        val r3 = persona.spacepro.state.DemoTerminalInput.apply(r2.line, listOf("backspace"), "", r2.cursorCol)
        val r4 = persona.spacepro.state.DemoTerminalInput.apply(r3.line, listOf("ctrl+l"), "", r3.cursorCol)
        assertEquals("ac", r4.line)
        assertEquals(1, r4.cursorCol)
        assertTrue(r4.bytes.endsWith("$ ac"))

        // Surrogate-pair emoji safety (`A😀B` + Left + Left + `X` => `AX😀B`; `😀` + Backspace => `""`).
        val e1 = persona.spacepro.state.DemoTerminalInput.apply("", emptyList(), "A😀B", 0)
        val e2 = persona.spacepro.state.DemoTerminalInput.apply(e1.line, listOf("left", "left"), "", e1.cursorCol)
        val e3 = persona.spacepro.state.DemoTerminalInput.apply(e2.line, emptyList(), "X", e2.cursorCol)
        assertEquals("AX😀B", e3.line)
        val eDel1 = persona.spacepro.state.DemoTerminalInput.apply("", emptyList(), "😀", 0)
        val eDel2 = persona.spacepro.state.DemoTerminalInput.apply(eDel1.line, listOf("backspace"), "", eDel1.cursorCol)
        assertEquals("", eDel2.line)
        assertEquals(0, eDel2.cursorCol)

        // P2-02(R7): Mid-line insert + Right + append stays synchronized (`abc` -> Left -> `X` -> Right -> `d` => `abXcd`).
        val m1 = persona.spacepro.state.DemoTerminalInput.apply("", emptyList(), "abc", 0)
        val m2 = persona.spacepro.state.DemoTerminalInput.apply(m1.line, listOf("left"), "", m1.cursorCol)
        val m3 = persona.spacepro.state.DemoTerminalInput.apply(m2.line, emptyList(), "X", m2.cursorCol)
        val m4 = persona.spacepro.state.DemoTerminalInput.apply(m3.line, listOf("right"), "", m3.cursorCol)
        val m5 = persona.spacepro.state.DemoTerminalInput.apply(m4.line, emptyList(), "d", m4.cursorCol)
        assertEquals("abXcd", m5.line)
        assertEquals(5, m5.cursorCol)

        // P2-05(R3): Every single enabled control-deck key produces non-empty output in Demo mode!
        val keys = SpatialTerminalV2Model.controlKeyDeck.map { it.wireKey }.toSet()
        assertTrue(keys.containsAll(listOf("enter", "tab", "esc", "ctrl+c", "ctrl+d", "ctrl+l", "ctrl+z", "up", "down", "left", "right")))
        for (deckKey in SpatialTerminalV2Model.controlKeyDeck) {
            val startCursor = if (deckKey.wireKey == "right") 0 else "echo hi".length
            val res = persona.spacepro.state.DemoTerminalInput.apply("echo hi", listOf(deckKey.wireKey), "", startCursor)
            assertTrue("Demo key '${deckKey.wireKey}' must produce output", res.bytes.isNotEmpty())
        }
    }

    @Test
    fun subscribeFitFittedInputResetAndDemoResizePreservesScrollbackAndCursor() = runBlocking {
        val rt = SpatialHubRuntime()
        val gridsLock = Any()
        val key = SessionKey("m-1", "pane:w1:p1")
        val state = MutableStateFlow(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("https://hub.example.test", "hub-1", ConnectionState.Online),
            ),
        )
        val tracked = mutableSetOf(key)
        val termScope = CoroutineScope(SupervisorJob() + Dispatchers.Unconfined)
        val fitTransport = FakeTransport(featuresInit = setOf(SpatialTerminalV2Model.TERMINAL_FIT_FEATURE))
        val termCoord = SpatialTerminalCoordinator(
            hubStorageLock = rt.hubStorageLock,
            terminalGridsLock = gridsLock,
            state = state,
            defaultScope = termScope,
            currentGenLocked = { 1L },
            activeScopeLocked = { termScope },
            activeHubScopeLocked = { null },
            activeTerminalTransportLocked = { fitTransport },
            isTerminalInUseLocked = { _, _ -> true },
            isTerminalTrackedLocked = { it in tracked },
            markTerminalTrackedLocked = { tracked.add(it) },
            subscribeTerminalIfStillTracked = { _, _, _ -> false },
        )
        termCoord.setTerminalViewport(key, TerminalPanelRole.Inspector, TerminalSize(96, 30), expectedHubGen = 1L)

        val plain = FakeTransport(featuresInit = emptySet())
        assertTrue(termCoord.subscribeAtCurrentSize(plain, key, takeover = true))
        assertEquals(1, plain.subscribeCount)
        assertEquals(0, plain.subscribeFitCount)

        assertTrue(termCoord.subscribeAtCurrentSize(fitTransport, key, takeover = true))
        assertEquals(0, fitTransport.subscribeCount)
        assertEquals(1, fitTransport.subscribeFitCount)
        assertEquals(TerminalSize(96, 30), fitTransport.lastFitSize)
        assertTrue(fitTransport.lastTakeover)

        // P1-02(R3) & P1-03(R2) & P2-03(R3): Standalone "fitted" stays live for viewing, REJECTS terminal.input,
        // resets on stream-end and disconnect!
        termCoord.applyTerminalControlEvent(
            TerminalControlEvent(machineId = "m-1", sessionId = "pane:w1:p1", state = "fitted"),
            expectedHubGen = 1L,
        )
        assertEquals(SpatialTerminalControlState.Fitted, state.value.terminalSnapshots[key]?.controlState)
        assertEquals(true, state.value.terminalSnapshots[key]?.isLive)
        assertFalse(
            "P1-02(R3): Standalone fitted pane MUST reject terminal.input (node discards it)",
            termCoord.sendTerminalKeys(key, listOf("enter"), "ls", expectedHubGen = 1L),
        )
        assertEquals(0, fitTransport.inputCalls)

        // Stream-end error triggers one recovery attempt (Starting), and after recovery is exhausted on the same
        // socket generation it clears Fitted to Unknown with isLive=false AND rejects late Fitted grants (P2-03(R4))!
        termCoord.applyTerminalEvent(
            TerminalEvent(machineId = "m-1", sessionId = "pane:w1:p1", error = "stream closed", unsupported = false),
            expectedHubGen = 1L,
        )
        assertEquals(SpatialTerminalControlState.Starting, state.value.terminalSnapshots[key]?.controlState)
        assertEquals(false, state.value.terminalSnapshots[key]?.isLive)
        termCoord.applyTerminalControlEvent(
            TerminalControlEvent(machineId = "m-1", sessionId = "pane:w1:p1", state = "fitted", cols = 120, rows = 40),
            expectedHubGen = 1L,
        )
        assertEquals(SpatialTerminalControlState.Fitted, state.value.terminalSnapshots[key]?.controlState)
        assertEquals(120, state.value.terminalSnapshots[key]?.cols)
        assertEquals(40, state.value.terminalSnapshots[key]?.rows)
        termCoord.applyTerminalEvent(
            TerminalEvent(machineId = "m-1", sessionId = "pane:w1:p1", error = "stream closed again", unsupported = false),
            expectedHubGen = 1L,
        )
        assertEquals(SpatialTerminalControlState.Unknown, state.value.terminalSnapshots[key]?.controlState)
        assertEquals(false, state.value.terminalSnapshots[key]?.isLive)
        // Late `fitted` after exhausted recovery on the same socket generation MUST be ignored!
        termCoord.applyTerminalControlEvent(
            TerminalControlEvent(machineId = "m-1", sessionId = "pane:w1:p1", state = "fitted", cols = 100, rows = 30),
            expectedHubGen = 1L,
        )
        assertEquals(SpatialTerminalControlState.Unknown, state.value.terminalSnapshots[key]?.controlState)
        assertEquals(false, state.value.terminalSnapshots[key]?.isLive)

        // P1-01(R4): `Busy` / `TakenOver` followed by unsupported screen fallback preserves ownership state & Take Over!
        termCoord.subscribeAtCurrentSize(fitTransport, key, takeover = true)
        termCoord.applyTerminalControlEvent(
            TerminalControlEvent(machineId = "m-1", sessionId = "pane:w1:p1", state = "busy"),
            expectedHubGen = 1L,
        )
        assertEquals(SpatialTerminalControlState.Busy, state.value.terminalSnapshots[key]?.controlState)
        termCoord.applyTerminalEvent(
            TerminalEvent(machineId = "m-1", sessionId = "pane:w1:p1", error = "screen fallback", unsupported = true),
            expectedHubGen = 1L,
        )
        assertEquals(SpatialTerminalControlState.Busy, state.value.terminalSnapshots[key]?.controlState)
        assertTrue(termCoord.takeOverTerminal(key, expectedHubGen = 1L))
        assertEquals(SpatialTerminalControlState.Starting, state.value.terminalSnapshots[key]?.controlState)

        // P2-03(R4): Disconnecting WHILE currently Fitted resets to Unknown / isLive = false!
        termCoord.applyTerminalControlEvent(
            TerminalControlEvent(machineId = "m-1", sessionId = "pane:w1:p1", state = "fitted", cols = 96, rows = 30),
            expectedHubGen = 1L,
        )
        assertEquals(SpatialTerminalControlState.Fitted, state.value.terminalSnapshots[key]?.controlState)
        assertEquals(true, state.value.terminalSnapshots[key]?.isLive)
        // P2-05(R5): Invalid fitted dims (9x3 < 10x4) MUST NOT throw inside the shared event collector!
        termCoord.applyTerminalControlEvent(
            TerminalControlEvent(machineId = "m-1", sessionId = "pane:w1:p1", state = "fitted", cols = 9, rows = 3),
            expectedHubGen = 1L,
        )
        assertEquals(96, state.value.terminalSnapshots[key]?.cols)
        assertEquals(30, state.value.terminalSnapshots[key]?.rows)

        // P2-04(R6) / P2-06(R7): Seed a 1-row HTTP preview first, subscribe at distinct 74x19, then send invalid 9x3 grant!
        val badKey = SessionKey("m-1", "pane:w9:p9")
        tracked.add(badKey)
        state.value = state.value.copy(
            terminalSnapshots = state.value.terminalSnapshots + (
                badKey to persona.spacepro.state.TerminalSnapshot(cols = 88, rows = 1, lines = listOf("hi"), isLive = false)
                ),
        )
        termCoord.setTerminalViewport(badKey, TerminalPanelRole.Inspector, TerminalSize(74, 19), expectedHubGen = 1L)
        termCoord.subscribeAtCurrentSize(fitTransport, badKey, takeover = false)
        termCoord.applyTerminalControlEvent(
            TerminalControlEvent(machineId = "m-1", sessionId = "pane:w9:p9", state = "fitted", cols = 9, rows = 3),
            expectedHubGen = 1L,
        )
        assertEquals(74, state.value.terminalSnapshots[badKey]?.cols)
        assertEquals(19, state.value.terminalSnapshots[badKey]?.rows)

        // P2-03(R6): Non-pane session entering Fitted at default 88x26 before viewport measurement re-fits once!
        val sessKey = SessionKey("m-1", "sess-fit-1")
        tracked.add(sessKey)
        val fitsBefore = fitTransport.subscribeFitCount
        termCoord.subscribeAtCurrentSize(fitTransport, sessKey, takeover = false)
        termCoord.applyTerminalControlEvent(
            TerminalControlEvent(machineId = "m-1", sessionId = "sess-fit-1", state = "fitted", cols = 88, rows = 26),
            expectedHubGen = 1L,
        )
        termCoord.setTerminalViewport(sessKey, TerminalPanelRole.Inspector, TerminalSize(102, 34), expectedHubGen = 1L)
        assertEquals(fitsBefore + 2, fitTransport.subscribeFitCount)
        assertEquals(TerminalSize(102, 34), fitTransport.lastFitSize)

        // P2-03(R9): Genuinely measured 88x26 viewport MUST NOT trigger default-fallback re-fit on later resize!
        val measured88Key = SessionKey("m-1", "pane:w8:p8")
        tracked.add(measured88Key)
        termCoord.setTerminalViewport(measured88Key, TerminalPanelRole.Inspector, TerminalSize(88, 26), expectedHubGen = 1L)
        val fitsAtMeasured = fitTransport.subscribeFitCount
        termCoord.subscribeAtCurrentSize(fitTransport, measured88Key, takeover = false)
        termCoord.applyTerminalControlEvent(
            TerminalControlEvent(machineId = "m-1", sessionId = "pane:w8:p8", state = "fitted", cols = 88, rows = 26),
            expectedHubGen = 1L,
        )
        termCoord.setTerminalViewport(measured88Key, TerminalPanelRole.Inspector, TerminalSize(110, 32), expectedHubGen = 1L)
        assertEquals("Measured 88x26 must not renegotiate subscribeFit", fitsAtMeasured + 1, fitTransport.subscribeFitCount)

        // P2-01(R10): Fallback subscription followed by genuine 88x26 measurement clears fallback flag!
        val fallback88Key = SessionKey("m-1", "pane:w7:p7")
        tracked.add(fallback88Key)
        val fitsAtFallback88 = fitTransport.subscribeFitCount
        termCoord.subscribeAtCurrentSize(fitTransport, fallback88Key, takeover = false)
        termCoord.applyTerminalControlEvent(
            TerminalControlEvent(machineId = "m-1", sessionId = "pane:w7:p7", state = "fitted", cols = 88, rows = 26),
            expectedHubGen = 1L,
        )
        termCoord.setTerminalViewport(fallback88Key, TerminalPanelRole.Inspector, TerminalSize(88, 26), expectedHubGen = 1L)
        termCoord.setTerminalViewport(fallback88Key, TerminalPanelRole.Inspector, TerminalSize(110, 32), expectedHubGen = 1L)
        assertEquals("Genuine 88x26 after fallback must not renegotiate subscribeFit", fitsAtFallback88 + 1, fitTransport.subscribeFitCount)

        // P2-02(R10): Releasing the last panel clears cached viewport so reopening uses fresh measurement!
        val reopenKey = SessionKey("m-1", "pane:w6:p6")
        tracked.add(reopenKey)
        termCoord.setTerminalViewport(reopenKey, TerminalPanelRole.Inspector, TerminalSize(96, 30), expectedHubGen = 1L)
        termCoord.releaseTerminalViewport(reopenKey, TerminalPanelRole.Inspector, expectedHubGen = 1L)
        val fitsAtReopen = fitTransport.subscribeFitCount
        termCoord.subscribeAtCurrentSize(fitTransport, reopenKey, takeover = false)
        termCoord.applyTerminalControlEvent(
            TerminalControlEvent(machineId = "m-1", sessionId = "pane:w6:p6", state = "fitted", cols = 88, rows = 26),
            expectedHubGen = 1L,
        )
        termCoord.setTerminalViewport(reopenKey, TerminalPanelRole.Inspector, TerminalSize(70, 18), expectedHubGen = 1L)
        assertEquals("Reopened terminal must reconcile after releasing previous panel", fitsAtReopen + 2, fitTransport.subscribeFitCount)
        assertEquals(TerminalSize(70, 18), fitTransport.lastFitSize)

        termCoord.onSocketReconnectReset(expectedHubGen = 1L)
        assertEquals(SpatialTerminalControlState.Unknown, state.value.terminalSnapshots[key]?.controlState)
        assertEquals(false, state.value.terminalSnapshots[key]?.isLive)

        // P2-01(R4) / P2-08(R4): Resizing Demo terminal preserves repeated identical prompts, wrapped long prompts,
        // ANSI styles, exact cursor coordinates, and bounded scrollback!
        val demoState = MutableStateFlow(SpatialUiState(workspaceMode = WorkspaceMode.Demo))
        val demoKey = SessionKey("demo-m", "pane:w0:p1")
        val demoTracked = mutableSetOf(demoKey)
        val demoCoord = SpatialTerminalCoordinator(
            hubStorageLock = rt.hubStorageLock,
            terminalGridsLock = gridsLock,
            state = demoState,
            defaultScope = termScope,
            currentGenLocked = { 2L },
            activeScopeLocked = { termScope },
            activeHubScopeLocked = { null },
            activeTerminalTransportLocked = { null },
            isTerminalInUseLocked = { _, _ -> true },
            isTerminalTrackedLocked = { it in demoTracked },
            markTerminalTrackedLocked = { demoTracked.add(it) },
            subscribeTerminalIfStillTracked = { _, _, _ -> false },
        )
        demoCoord.ensureTerminalPreview(demoKey, expectedHubGen = 2L)
        // 15 repeated identical empty prompts MUST be kept in scrollback!
        for (i in 1..15) {
            demoCoord.sendTerminalKeys(demoKey, listOf("enter"), "", expectedHubGen = 2L)
        }
        val longTail = "Z".repeat(45)
        demoCoord.sendTerminalKeys(demoKey, emptyList(), "ab", expectedHubGen = 2L)
        demoCoord.setTerminalViewport(demoKey, TerminalPanelRole.Inspector, TerminalSize(30, 8), expectedHubGen = 2L)
        demoCoord.sendTerminalKeys(demoKey, emptyList(), "cd$longTail", expectedHubGen = 2L)
        val snapAfter = demoState.value.terminalSnapshots[demoKey]!!
        assertTrue("Demo resize must preserve repeated identical scrollback rows", snapAfter.scrollbackCount >= 10)
        assertEquals(30, snapAfter.cols)
        assertEquals(8, snapAfter.rows)
        val afterText = snapAfter.lines.joinToString("")
        assertTrue("Demo resize must wrap without clipping long pending prompt", afterText.contains("abcd$longTail"))
        assertTrue("Demo resize must preserve ANSI styled spans", snapAfter.styledLines.any { it.spans.isNotEmpty() })
        assertNotNull("Demo resize must preserve cursor row", snapAfter.cursorRow)
        assertNotNull("Demo resize must preserve cursor col", snapAfter.cursorCol)

        // P2-01(R5): Left arrow moves cursor left by 1 col; Ctrl+L clears stale scrollback rows!
        val colBeforeLeft = demoState.value.terminalSnapshots[demoKey]!!.cursorCol!!
        demoCoord.sendTerminalKeys(demoKey, listOf("left"), "", expectedHubGen = 2L)
        val colAfterLeft = demoState.value.terminalSnapshots[demoKey]!!.cursorCol!!
        assertEquals("Left arrow must step cursor left by 1", (colBeforeLeft - 1).coerceAtLeast(0), colAfterLeft)
        // P2-02(R6) / P2-03(R7) / P2-05(R8): Rendered pending line stays <= 4,096 UTF-8 bytes (+ prompt) for both CJK and ASCII!
        demoCoord.sendTerminalKeys(demoKey, listOf("ctrl+c"), "", expectedHubGen = 2L)
        demoCoord.sendTerminalKeys(demoKey, listOf("ctrl+l"), "", expectedHubGen = 2L)
        demoCoord.sendTerminalKeys(demoKey, emptyList(), "中".repeat(2000), expectedHubGen = 2L)
        val cjkSnap = demoState.value.terminalSnapshots[demoKey]!!
        val cjkBytes = cjkSnap.lines.joinToString("").trimEnd().toByteArray(Charsets.UTF_8).size
        assertTrue("Rendered pending CJK line must be <= 4096 + prompt bytes, got $cjkBytes", cjkBytes <= 4098)

        demoCoord.sendTerminalKeys(demoKey, listOf("ctrl+c"), "", expectedHubGen = 2L)
        demoCoord.sendTerminalKeys(demoKey, listOf("ctrl+l"), "", expectedHubGen = 2L)
        demoCoord.sendTerminalKeys(demoKey, emptyList(), "a".repeat(4097), expectedHubGen = 2L)
        val asciiSnap = demoState.value.terminalSnapshots[demoKey]!!
        val asciiBytes = asciiSnap.lines.joinToString("").trimEnd().toByteArray(Charsets.UTF_8).size
        assertEquals("Rendered ASCII pending line must be capped to 4096 + 2 prompt bytes", 4098, asciiBytes)

        // P2-01(R8): Separate coordinator calls `abc`, Left, `X`, Right, `d` render `$ abXcd`!
        demoCoord.sendTerminalKeys(demoKey, listOf("ctrl+c"), "", expectedHubGen = 2L)
        demoCoord.sendTerminalKeys(demoKey, listOf("ctrl+l"), "", expectedHubGen = 2L)
        demoCoord.sendTerminalKeys(demoKey, emptyList(), "abc", expectedHubGen = 2L)
        demoCoord.sendTerminalKeys(demoKey, listOf("left"), "", expectedHubGen = 2L)
        demoCoord.sendTerminalKeys(demoKey, emptyList(), "X", expectedHubGen = 2L)
        demoCoord.sendTerminalKeys(demoKey, listOf("right"), "", expectedHubGen = 2L)
        demoCoord.sendTerminalKeys(demoKey, emptyList(), "d", expectedHubGen = 2L)
        val syncedText = demoState.value.terminalSnapshots[demoKey]!!.lines.joinToString("")
        assertTrue("Rendered snapshot must stay synchronized ($syncedText)", syncedText.trimEnd() == "$ abXcd")

        // P2-02(R8): Mid-line edit combined with Enter/Send commits the edited command & queued ack!
        demoCoord.sendTerminalKeys(demoKey, listOf("ctrl+c"), "", expectedHubGen = 2L)
        demoCoord.sendTerminalKeys(demoKey, listOf("ctrl+l"), "", expectedHubGen = 2L)
        demoCoord.sendTerminalKeys(demoKey, emptyList(), "abc", expectedHubGen = 2L)
        demoCoord.sendTerminalKeys(demoKey, listOf("left"), "", expectedHubGen = 2L)
        demoCoord.sendTerminalKeys(demoKey, listOf("enter"), "X", expectedHubGen = 2L)
        val submittedLines = demoState.value.terminalSnapshots[demoKey]!!.lines.map(String::trimEnd)
        assertTrue("Submitted mid-line edit must appear ($submittedLines)", submittedLines.contains("$ abXc"))
        assertTrue(
            "Queued ack must appear ($submittedLines)",
            submittedLines.joinToString("").contains(persona.spacepro.state.DemoTerminalInput.QUEUED),
        )

        // P2-03(R8): Initial standalone prompt cursor sits at end of `<machine>:~ $ `, NOT col 2!
        val freshKey = SessionKey("demo-m", "pane:w9:p1")
        demoTracked.add(freshKey)
        demoCoord.ensureTerminalPreview(freshKey, expectedHubGen = 2L)
        val freshSnap = demoState.value.terminalSnapshots[freshKey]!!
        assertEquals("demo-m:~ $ ".length, freshSnap.cursorCol)

        // P2-04(R8) / P2-05(R11) / P2-02(R12): Up recalls previous command, Down restores unfinished draft AND cursor, Esc clears draft!
        val beforeUp = demoState.value.terminalSnapshots[demoKey]!!.lines.dropLast(1)
        demoCoord.sendTerminalKeys(demoKey, emptyList(), "echo draft", expectedHubGen = 2L)
        demoCoord.sendTerminalKeys(demoKey, listOf("left", "left"), "", expectedHubGen = 2L)
        val draftCursorBeforeUp = demoState.value.terminalSnapshots[demoKey]!!.cursorCol
        demoCoord.sendTerminalKeys(demoKey, listOf("up"), "", expectedHubGen = 2L)
        assertEquals("$ abXc", demoState.value.terminalSnapshots[demoKey]!!.lines.last().trimEnd())
        demoCoord.sendTerminalKeys(demoKey, listOf("down"), "", expectedHubGen = 2L)
        assertEquals("$ echo draft", demoState.value.terminalSnapshots[demoKey]!!.lines.last().trimEnd())
        assertEquals("Restored draft must keep mid-line cursor col", draftCursorBeforeUp, demoState.value.terminalSnapshots[demoKey]!!.cursorCol)
        demoCoord.sendTerminalKeys(demoKey, listOf("esc"), "", expectedHubGen = 2L)
        assertEquals("$", demoState.value.terminalSnapshots[demoKey]!!.lines.last().trimEnd())
        val afterUp = demoState.value.terminalSnapshots[demoKey]!!.lines.dropLast(1)
        assertEquals("Up/Down/Esc must never corrupt committed Demo output", beforeUp, afterUp)

        // P2-02(R13): Send (text + Enter) trims oversized command BEFORE inserting into committed output or history!
        demoCoord.sendTerminalKeys(demoKey, listOf("ctrl+l"), "", expectedHubGen = 2L)
        demoCoord.sendTerminalKeys(demoKey, listOf("enter"), "z".repeat(5000), expectedHubGen = 2L)
        val committedOversized = demoState.value.terminalSnapshots[demoKey]!!.lines
            .joinToString("")
            .substringBefore(persona.spacepro.state.DemoTerminalInput.QUEUED)
        assertEquals(4098, committedOversized.toByteArray(Charsets.UTF_8).size)
        demoCoord.sendTerminalKeys(demoKey, listOf("ctrl+l"), "", expectedHubGen = 2L)
        demoCoord.sendTerminalKeys(demoKey, listOf("up"), "", expectedHubGen = 2L)
        val recalledOversized = demoState.value.terminalSnapshots[demoKey]!!.lines.joinToString("").trimEnd()
        assertEquals(4098, recalledOversized.toByteArray(Charsets.UTF_8).size)

        // P2-04(R7): Wide glyph Left places cursor on leading cell (2), not continuation cell (3).
        demoCoord.sendTerminalKeys(demoKey, listOf("ctrl+c"), "", expectedHubGen = 2L)
        demoCoord.sendTerminalKeys(demoKey, listOf("ctrl+l"), "", expectedHubGen = 2L)
        demoCoord.sendTerminalKeys(demoKey, emptyList(), "中", expectedHubGen = 2L)
        demoCoord.sendTerminalKeys(demoKey, listOf("left"), "", expectedHubGen = 2L)
        assertEquals(2, demoState.value.terminalSnapshots[demoKey]!!.cursorCol)

        // Exact-width boundary: 10-col viewport + 8 ASCII chars after `$ ` stays on row 0 col 9 (never wraps to col 0).
        demoCoord.setTerminalViewport(demoKey, TerminalPanelRole.Inspector, TerminalSize(10, 8), expectedHubGen = 2L)
        demoCoord.sendTerminalKeys(demoKey, listOf("ctrl+c"), "", expectedHubGen = 2L)
        demoCoord.sendTerminalKeys(demoKey, listOf("ctrl+l"), "", expectedHubGen = 2L)
        demoCoord.sendTerminalKeys(demoKey, emptyList(), "12345678", expectedHubGen = 2L)
        assertEquals(9, demoState.value.terminalSnapshots[demoKey]!!.cursorCol)
        assertEquals(0, demoState.value.terminalSnapshots[demoKey]!!.scrollbackCount)

        // P2-02(R9): Editing a command longer than viewport height keeps visible cursor span in scrollback row!
        demoCoord.setTerminalViewport(demoKey, TerminalPanelRole.Inspector, TerminalSize(10, 4), expectedHubGen = 2L)
        demoCoord.sendTerminalKeys(demoKey, listOf("ctrl+c"), "", expectedHubGen = 2L)
        demoCoord.sendTerminalKeys(demoKey, listOf("ctrl+l"), "", expectedHubGen = 2L)
        demoCoord.sendTerminalKeys(demoKey, emptyList(), "a".repeat(40), expectedHubGen = 2L)
        demoCoord.sendTerminalKeys(demoKey, List(33) { "left" }, "", expectedHubGen = 2L)
        val longEditSnap = demoState.value.terminalSnapshots[demoKey]!!
        assertTrue(
            "Cursor span must remain visible even when cursor moves into scrollback row",
            longEditSnap.styledLines.any { line -> line.spans.any { it.isCursor } },
        )
        termScope.cancel()
    }

    @Test
    fun gitPaneActionAndRunAgentEnforceNullHostCatalogLazyCancelRedactionFeedbackClearAndFullArgs() = runBlocking {
        val dispatcher = StandardTestDispatcher()
        val unconfinedScope = CoroutineScope(SupervisorJob() + Dispatchers.Unconfined)
        val rt = SpatialHubRuntime()
        val host = testHost(git = true, runHere = true)
        val response = PanesResponse(hosts = listOf(host))
        val machine = Machine(id = "m-47", name = "Dev", kind = "link", online = true, engineHosts = listOf("herdr"))
        val launchers = listOf(
            AgentLauncher(name = "claude", displayName = "Claude", agentType = "claude", runHere = true),
            AgentLauncher(name = "codex", displayName = "Codex", agentType = "codex", runHere = false),
        )
        // P1-01(R2): Seed under plain machineId (null host), matching production AgentModelPanel loader!
        val state = MutableStateFlow(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("https://hub.example.test", "hub-47", ConnectionState.Online),
                machines = listOf(machine),
                agentModes = SpatialAgentModesState(launchersByMachine = mapOf("m-47" to launchers)),
                terminalPanes = SpatialTerminalPanesState(
                    available = true,
                    canWrite = true,
                    panesByMachine = mapOf("m-47" to response),
                    hostAbilities = HostAbilitiesSnapshot.EMPTY.remember("m-47", response),
                ),
            ),
        )
        var navToken = 1L
        val openedAgents = mutableListOf<Pair<SessionKey, Long?>>()
        val launchGate = CompletableDeferred<PaneAgentResult>()
        val api = FakePanesApi(
            gitHandler = { _, op, _, _, _ ->
                when (op) {
                    PaneGitOp.Fetch -> throw HubFailure(
                        kind = HubError.Server,
                        status = 409,
                        code = "fetch_failed",
                        userMessage = "Git failed: Authorization: Bearer sk-fail-secret-99999",
                        message = "Authorization: Bearer sk-fail-secret-99999",
                    )
                    PaneGitOp.Push -> throw CancellationException("simulated cancel")
                    PaneGitOp.Pull -> PaneGitResult(
                        op = op.wire,
                        outcome = PaneGitResult.OUTCOME_PULLED,
                        message = "pulled ok",
                        output = "Authorization: Bearer sk-secret-token-1234567890",
                    )
                }
            },
            agentHandler = { _, _, _ -> launchGate.await() },
            panesHandler = { response },
        )
        var launcherLoadRequests = 0
        var lastLauncherForceRefresh = false
        val coord = SpatialTerminalPanesCoordinator(
            hubStorageLock = rt.hubStorageLock,
            state = state,
            defaultScope = CoroutineScope(dispatcher + SupervisorJob()),
            currentGenLocked = { 47L },
            activeScopeLocked = { CoroutineScope(dispatcher + SupervisorJob()) },
            activeLiveConnectionLocked = { null },
            activeDemoHubLocked = { null },
            isCurrentHubGen = { it == 47L },
            advanceNavTokenLocked = { ++navToken },
            onOpenAgentTerminal = { _, key, expectedNav -> openedAgents.add(key to expectedNav) },
            onOpenStandaloneTerminal = { _, _, _, _, _, _, _, _, _, _ -> },
            onCloseStandaloneTerminals = { _, _ -> },
            onEnsureLaunchersLoaded = { _, _, force ->
                launcherLoadRequests += 1
                lastLauncherForceRefresh = force
            },
            searchDispatcher = dispatcher,
        ).apply {
            terminalPanesOverride = api
        }

        // P1-01(R3) / P2-06(R4): refreshMachinePanes force-refreshes machine launcher catalog!
        coord.refreshMachinePanes("m-47", expectedHubGen = 47L)
        dispatcher.scheduler.advanceUntilIdle()
        assertEquals(1, launcherLoadRequests)
        assertTrue("refreshMachinePanes must request forceRefresh for launcher catalog", lastLauncherForceRefresh)

        // P1-02(R4) / P2-09(R5): Push confirmation rejected with localized error code when cached branch changed!
        val gitCountBefore = api.gitRequests.size
        coord.gitPaneAction(
            "m-47",
            PaneGitOp.Push,
            workspaceId = "ws-1",
            hostKind = "herdr",
            expectedBranch = "different-branch",
            expectedCwd = "/work/persona",
            expectedHubGen = 47L,
        )
        dispatcher.scheduler.advanceUntilIdle()
        assertEquals(gitCountBefore, api.gitRequests.size)
        assertEquals(SpatialTerminalPanesModel.ERROR_PUSH_TARGET_CHANGED, state.value.terminalPanes.errorFor("m-47"))
        coord.dismissMachineError("m-47", expectedHubGen = 47L)

        // P1-01(R5): Authoritative re-check detects external branch change before Push executes!
        val switchedResponse = response.copy(
            hosts = response.hosts.map { h ->
                h.copy(workspaces = h.workspaces.map { w -> w.copy(branch = "switched-branch") })
            },
        )
        coord.terminalPanesOverride = FakePanesApi(
            gitHandler = { _, _, _, _, _ -> error("Push MUST NOT execute when server branch changed!") },
            panesHandler = { switchedResponse },
        )
        coord.gitPaneAction(
            "m-47",
            PaneGitOp.Push,
            workspaceId = "ws-1",
            hostKind = "herdr",
            expectedBranch = "main",
            expectedCwd = "/work/persona",
            expectedHubGen = 47L,
        )
        dispatcher.scheduler.advanceUntilIdle()
        assertEquals(SpatialTerminalPanesModel.ERROR_PUSH_TARGET_CHANGED, state.value.terminalPanes.errorFor("m-47"))
        coord.dismissMachineError("m-47", expectedHubGen = 47L)
        // Restore original response & api for subsequent assertions in this test!
        coord.terminalPanesOverride = api
        state.value = state.value.copy(
            terminalPanes = state.value.terminalPanes.copy(
                panesByMachine = state.value.terminalPanes.panesByMachine + ("m-47" to response),
            ),
        )

        // Stale hubGen rejected with drained scheduler.
        coord.gitPaneAction("m-47", PaneGitOp.Pull, workspaceId = "ws-1", hostKind = "herdr", expectedHubGen = 999L)
        dispatcher.scheduler.advanceUntilIdle()
        assertTrue(api.gitRequests.isEmpty())

        // Live Git Pull records exact 5-field request, stores redacted receipt, sets FEEDBACK_GIT_OK.
        coord.gitPaneAction("m-47", PaneGitOp.Pull, workspaceId = "ws-1", hostKind = "herdr", expectedHubGen = 47L)
        dispatcher.scheduler.advanceUntilIdle()
        assertEquals(listOf(RecordedGitRequest("m-47", PaneGitOp.Pull, null, "ws-1", "herdr")), api.gitRequests)
        assertNotNull(state.value.terminalPanes.gitReceiptFor("m-47"))
        assertEquals(SpatialTerminalPanesModel.FEEDBACK_GIT_OK, state.value.terminalPanes.feedbackFor("m-47")?.code)
        assertFalse(state.value.terminalPanes.gitReceiptFor("m-47")!!.outputPreview.contains("sk-secret-token-1234567890"))

        // P2-09(R2) & P2-04(R3): Failing Git Fetch clears stale receipt AND FEEDBACK_GIT_OK AND redacts HubFailure message!
        coord.gitPaneAction("m-47", PaneGitOp.Fetch, workspaceId = "ws-1", hostKind = "herdr", expectedHubGen = 47L)
        dispatcher.scheduler.advanceUntilIdle()
        assertNull(state.value.terminalPanes.gitReceiptFor("m-47"))
        assertNull("Stale FEEDBACK_GIT_OK must be cleared on failure", state.value.terminalPanes.feedbackFor("m-47"))
        val gitErr = state.value.terminalPanes.errorFor("m-47").orEmpty()
        assertTrue("Git failure error must survive formatting to test redaction: $gitErr", gitErr.contains("Git failed"))
        assertFalse("Git failure error must not leak Bearer token", gitErr.contains("sk-fail-secret-99999"))
        coord.dismissMachineError("m-47", expectedHubGen = 47L)
        assertNull(state.value.terminalPanes.feedbackFor("m-47"))

        // P1-01(R6): Missing branch (branch = null) MUST be rejected before Push even when cwd matches!
        val nullBranchResponse = response.copy(
            hosts = response.hosts.map { h ->
                h.copy(workspaces = h.workspaces.map { w -> w.copy(branch = null) })
            },
        )
        state.value = state.value.copy(
            terminalPanes = state.value.terminalPanes.copy(
                panesByMachine = state.value.terminalPanes.panesByMachine + ("m-47" to nullBranchResponse),
            ),
        )
        coord.terminalPanesOverride = FakePanesApi(
            gitHandler = { _, _, _, _, _ -> error("Push MUST NOT execute when branch is null!") },
            panesHandler = { nullBranchResponse },
        )
        coord.gitPaneAction(
            "m-47",
            PaneGitOp.Push,
            workspaceId = "ws-1",
            hostKind = "herdr",
            expectedBranch = null,
            expectedCwd = "/work/persona",
            expectedHubGen = 47L,
        )
        dispatcher.scheduler.advanceUntilIdle()
        assertEquals(SpatialTerminalPanesModel.ERROR_PUSH_TARGET_CHANGED, state.value.terminalPanes.errorFor("m-47"))
        coord.dismissMachineError("m-47", expectedHubGen = 47L)
        // Restore original response & api for subsequent assertions in this test!
        coord.terminalPanesOverride = api
        state.value = state.value.copy(
            terminalPanes = state.value.terminalPanes.copy(
                panesByMachine = state.value.terminalPanes.panesByMachine + ("m-47" to response),
            ),
        )

        // P1-04(R2) & P2-07(R6): Immediate CancellationException under Dispatchers.Unconfined enters handler and clears busy!
        var pushHandlerEntered = false
        val cancelPushApi = FakePanesApi(
            gitHandler = { _, op, _, _, _ ->
                if (op == PaneGitOp.Push) {
                    pushHandlerEntered = true
                    throw CancellationException("simulated cancel")
                }
                error("unexpected op $op")
            },
            panesHandler = { response },
        )
        val uncCoord = SpatialTerminalPanesCoordinator(
            hubStorageLock = rt.hubStorageLock,
            state = state,
            defaultScope = unconfinedScope,
            currentGenLocked = { 47L },
            activeScopeLocked = { unconfinedScope },
            activeLiveConnectionLocked = { null },
            activeDemoHubLocked = { null },
            isCurrentHubGen = { it == 47L },
            onOpenAgentTerminal = { _, _, _ -> },
            onOpenStandaloneTerminal = { _, _, _, _, _, _, _, _, _, _ -> },
            onCloseStandaloneTerminals = { _, _ -> },
        ).apply {
            terminalPanesOverride = cancelPushApi
        }
        uncCoord.gitPaneAction(
            "m-47",
            PaneGitOp.Push,
            workspaceId = "ws-1",
            hostKind = "herdr",
            expectedBranch = "main",
            expectedCwd = "/work/persona",
            expectedHubGen = 47L,
        )
        assertTrue("Push cancellation test MUST enter the fake API handler", pushHandlerEntered)
        assertFalse("Unconfined CancellationException must not leave busyMachines stuck", state.value.terminalPanes.isBusy("m-47"))

        // Disallowed codex (run_here=false), invalid syntax, and occupied pane rejected.
        coord.runAgentInPane("m-47", "w1:p1", "claude --bad", hostKind = "herdr", expectedHubGen = 47L)
        dispatcher.scheduler.advanceUntilIdle()
        assertEquals(SpatialTerminalPanesModel.ERROR_INVALID_LAUNCHER, state.value.terminalPanes.errorFor("m-47"))

        coord.runAgentInPane("m-47", "w1:p1", "codex", hostKind = "herdr", expectedHubGen = 47L)
        dispatcher.scheduler.advanceUntilIdle()
        assertEquals(SpatialTerminalPanesModel.ERROR_LAUNCHER_UNSUPPORTED, state.value.terminalPanes.errorFor("m-47"))

        coord.runAgentInPane("m-47", "w1:p2", "claude", hostKind = "herdr", expectedHubGen = 47L)
        dispatcher.scheduler.advanceUntilIdle()
        assertTrue(api.agentRequests.isEmpty())

        // Valid runAgentInPane resolves from plain m-47 catalog and passes navToken.
        val navBefore = navToken
        coord.runAgentInPane("m-47", "w1:p1", "claude", hostKind = "herdr", expectedHubGen = 47L)
        dispatcher.scheduler.runCurrent()
        launchGate.complete(PaneAgentResult(sessionId = "sess-new-47"))
        dispatcher.scheduler.advanceUntilIdle()
        assertEquals(listOf(Triple("m-47", "w1:p1", "claude")), api.agentRequests)
        assertEquals(listOf(SessionKey("m-47", "sess-new-47") to (navBefore + 1L)), openedAgents)

        // Agent failure redaction using real HubFailure surviving formatUserFacingError (P2-04(R3)).
        val failAgentApi = FakePanesApi(
            agentHandler = { _, _, _ ->
                throw HubFailure(
                    kind = HubError.Server,
                    status = 409,
                    code = "agent_failed",
                    userMessage = "Launch failed: Authorization: Bearer sk-agent-fail-77777",
                    message = "Authorization: Bearer sk-agent-fail-77777",
                )
            },
        )
        uncCoord.terminalPanesOverride = failAgentApi
        uncCoord.runAgentInPane("m-47", "w1:p1", "claude", hostKind = "herdr", expectedHubGen = 47L)
        val agentErr = state.value.terminalPanes.errorFor("m-47").orEmpty()
        assertTrue("Agent failure error must survive formatting to test redaction: $agentErr", agentErr.contains("Launch failed"))
        assertFalse("Agent failure error must not leak Bearer token", agentErr.contains("sk-agent-fail-77777"))
        // P2-01(R14): Dismissing a failed Run Agent error MUST NOT restore stale FEEDBACK_AGENT_STARTED!
        uncCoord.dismissMachineError("m-47", expectedHubGen = 47L)
        assertNull("Stale FEEDBACK_AGENT_STARTED must be cleared on failed launch", state.value.terminalPanes.feedbackFor("m-47"))

        // P2-01(R15): Synchronous unsupported-launcher rejection after a successful launch ALSO clears stale success!
        state.value = state.value.copy(
            terminalPanes = state.value.terminalPanes.withMachineFeedback("m-47", SpatialTerminalPanesModel.FEEDBACK_AGENT_STARTED),
        )
        uncCoord.runAgentInPane("m-47", "w1:p1", "codex", hostKind = "herdr", expectedHubGen = 47L)
        assertEquals(SpatialTerminalPanesModel.ERROR_LAUNCHER_UNSUPPORTED, state.value.terminalPanes.errorFor("m-47"))
        uncCoord.dismissMachineError("m-47", expectedHubGen = 47L)
        assertNull("Synchronous rejection must clear stale FEEDBACK_AGENT_STARTED", state.value.terminalPanes.feedbackFor("m-47"))

        // P1-01(R15): Live SessionFiles.status() branch verification catches switches behind a stale 3s panes() cache!
        var liveBranchChecked = false
        val liveCheckCoord = SpatialTerminalPanesCoordinator(
            hubStorageLock = rt.hubStorageLock,
            state = state,
            defaultScope = unconfinedScope,
            currentGenLocked = { 47L },
            activeScopeLocked = { unconfinedScope },
            activeLiveConnectionLocked = { null },
            activeDemoHubLocked = { null },
            isCurrentHubGen = { it == 47L },
            onOpenAgentTerminal = { _, _, _ -> },
            onOpenStandaloneTerminal = { _, _, _, _, _, _, _, _, _, _ -> },
            onCloseStandaloneTerminals = { _, _ -> },
            verifyLiveGitBranch = { _, _, cwd ->
                liveBranchChecked = true
                assertEquals("/work/persona", cwd)
                "switched-live"
            },
        ).apply {
            terminalPanesOverride = FakePanesApi(
                gitHandler = { _, _, _, _, _ -> error("Push MUST abort when live repo branch differs from stale panes cache!") },
                panesHandler = { response }, // Still returns stale "main"!
            )
        }
        state.value = state.value.copy(
            terminalPanes = state.value.terminalPanes.copy(
                panesByMachine = state.value.terminalPanes.panesByMachine + ("m-47" to response),
                hostAbilities = HostAbilitiesSnapshot.EMPTY.remember("m-47", response),
            ),
        )
        liveCheckCoord.gitPaneAction(
            "m-47",
            PaneGitOp.Push,
            workspaceId = "ws-1",
            hostKind = "herdr",
            expectedBranch = "main",
            expectedCwd = "/work/persona",
            expectedHubGen = 47L,
        )
        assertTrue("Live SessionFiles.status() branch check must run", liveBranchChecked)
        assertEquals(SpatialTerminalPanesModel.ERROR_PUSH_TARGET_CHANGED, state.value.terminalPanes.errorFor("m-47"))
        liveCheckCoord.dismissMachineError("m-47", expectedHubGen = 47L)

        // P1-01(R16): Concurrent refresh changing ws-1 from /repo-A to /repo-B while verifyLiveGitBranch is suspended
        // MUST abort Push with ZERO gitPaneAction requests!
        val repoAGate = CompletableDeferred<String?>()
        val refreshRepoB = response.copy(
            hosts = response.hosts.map { h ->
                h.copy(workspaces = h.workspaces.map { w -> w.copy(cwd = "/work/repo-b") })
            },
        )
        var concurrentPushCalls = 0
        val raceCoord = SpatialTerminalPanesCoordinator(
            hubStorageLock = rt.hubStorageLock,
            state = state,
            defaultScope = CoroutineScope(dispatcher + SupervisorJob()),
            currentGenLocked = { 47L },
            activeScopeLocked = { CoroutineScope(dispatcher + SupervisorJob()) },
            activeLiveConnectionLocked = { null },
            activeDemoHubLocked = { null },
            isCurrentHubGen = { it == 47L },
            onOpenAgentTerminal = { _, _, _ -> },
            onOpenStandaloneTerminal = { _, _, _, _, _, _, _, _, _, _ -> },
            onCloseStandaloneTerminals = { _, _ -> },
            verifyLiveGitBranch = { _, _, _ -> repoAGate.await() },
        ).apply {
            terminalPanesOverride = FakePanesApi(
                gitHandler = { _, _, _, _, _ ->
                    concurrentPushCalls += 1
                    PaneGitResult(op = "push", outcome = PaneGitResult.OUTCOME_PUSHED)
                },
                panesHandler = { response },
            )
        }
        state.value = state.value.copy(
            terminalPanes = state.value.terminalPanes.copy(
                panesByMachine = state.value.terminalPanes.panesByMachine + ("m-47" to response),
                hostAbilities = HostAbilitiesSnapshot.EMPTY.remember("m-47", response),
            ),
        )
        raceCoord.gitPaneAction(
            "m-47",
            PaneGitOp.Push,
            workspaceId = "ws-1",
            hostKind = "herdr",
            expectedBranch = "main",
            expectedCwd = "/work/persona",
            expectedHubGen = 47L,
        )
        dispatcher.scheduler.runCurrent()
        // Concurrent refresh updates ws-1 to /work/repo-b while live branch lookup is suspended!
        state.value = state.value.copy(
            terminalPanes = state.value.terminalPanes.copy(
                panesByMachine = state.value.terminalPanes.panesByMachine + ("m-47" to refreshRepoB),
            ),
        )
        repoAGate.complete("main")
        dispatcher.scheduler.advanceUntilIdle()
        assertEquals("Push MUST NOT run after concurrent refresh invalidated workspace cwd", 0, concurrentPushCalls)
        assertEquals(SpatialTerminalPanesModel.ERROR_PUSH_TARGET_CHANGED, state.value.terminalPanes.errorFor("m-47"))
        raceCoord.dismissMachineError("m-47", expectedHubGen = 47L)

        // P2-02(R16): Synchronous stale Push rejection clears prior git receipt and FEEDBACK_GIT_OK!
        state.value = state.value.copy(
            terminalPanes = state.value.terminalPanes
                .withMachineFeedback("m-47", SpatialTerminalPanesModel.FEEDBACK_GIT_OK)
                .copy(
                    gitReceiptByMachine = mapOf(
                        "m-47" to persona.spacepro.state.SpatialTerminalGitReceipt(
                            op = PaneGitOp.Pull,
                            outcome = PaneGitResult.OUTCOME_UP_TO_DATE,
                            message = "",
                            outputPreview = "",
                            seq = 1L,
                        ),
                    ),
                ),
        )
        raceCoord.gitPaneAction(
            "m-47",
            PaneGitOp.Push,
            workspaceId = "ws-1",
            hostKind = "herdr",
            expectedBranch = "main",
            expectedCwd = "/work/persona", // Stale vs refreshRepoB's /work/repo-b!
            expectedHubGen = 47L,
        )
        assertEquals(SpatialTerminalPanesModel.ERROR_PUSH_TARGET_CHANGED, state.value.terminalPanes.errorFor("m-47"))
        assertNull(state.value.terminalPanes.gitReceiptFor("m-47"))
        raceCoord.dismissMachineError("m-47", expectedHubGen = 47L)
        assertNull(state.value.terminalPanes.feedbackFor("m-47"))

        // P2-01(R17): When verifyLiveGitBranch returns a mismatched branch (pushAbortCode != null) AFTER a
        // concurrent refresh already published /work/repo-b, Push MUST abort AND preserve /work/repo-b!
        val mismatchGate = CompletableDeferred<String?>()
        var mismatchPushCalls = 0
        val mismatchCoord = SpatialTerminalPanesCoordinator(
            hubStorageLock = rt.hubStorageLock,
            state = state,
            defaultScope = CoroutineScope(dispatcher + SupervisorJob()),
            currentGenLocked = { 47L },
            activeScopeLocked = { CoroutineScope(dispatcher + SupervisorJob()) },
            activeLiveConnectionLocked = { null },
            activeDemoHubLocked = { null },
            isCurrentHubGen = { it == 47L },
            onOpenAgentTerminal = { _, _, _ -> },
            onOpenStandaloneTerminal = { _, _, _, _, _, _, _, _, _, _ -> },
            onCloseStandaloneTerminals = { _, _ -> },
            verifyLiveGitBranch = { _, _, _ -> mismatchGate.await() },
        ).apply {
            terminalPanesOverride = FakePanesApi(
                gitHandler = { _, _, _, _, _ ->
                    mismatchPushCalls += 1
                    PaneGitResult(op = "push", outcome = PaneGitResult.OUTCOME_PUSHED)
                },
                panesHandler = { response },
            )
        }
        state.value = state.value.copy(
            terminalPanes = state.value.terminalPanes.copy(
                panesByMachine = state.value.terminalPanes.panesByMachine + ("m-47" to response),
                hostAbilities = HostAbilitiesSnapshot.EMPTY.remember("m-47", response),
            ),
        )
        mismatchCoord.gitPaneAction(
            "m-47",
            PaneGitOp.Push,
            workspaceId = "ws-1",
            hostKind = "herdr",
            expectedBranch = "main",
            expectedCwd = "/work/persona",
            expectedHubGen = 47L,
        )
        dispatcher.scheduler.runCurrent()
        // Concurrent refresh updates ws-1 to /work/repo-b AND sets loadingMachines while live branch verification is suspended.
        state.value = state.value.copy(
            terminalPanes = state.value.terminalPanes.copy(
                panesByMachine = state.value.terminalPanes.panesByMachine + ("m-47" to refreshRepoB),
                loadingMachines = state.value.terminalPanes.loadingMachines + "m-47",
            ),
        )
        mismatchGate.complete("other")
        dispatcher.scheduler.advanceUntilIdle()
        assertEquals(0, mismatchPushCalls)
        assertEquals(SpatialTerminalPanesModel.ERROR_PUSH_TARGET_CHANGED, state.value.terminalPanes.errorFor("m-47"))
        assertEquals(
            "Rejected Push MUST preserve newer cached workspace cwd",
            "/work/repo-b",
            state.value.terminalPanes.responseFor("m-47")?.hosts?.firstOrNull()?.workspaces?.firstOrNull()?.cwd,
        )
        // P2-02(R21): Rejected Push MUST preserve loadingMachines when a newer refresh retains ownership!
        assertTrue(
            "Rejected Push must preserve newer refresh loading marker",
            "m-47" in state.value.terminalPanes.loadingMachines,
        )
        state.value = state.value.copy(
            terminalPanes = state.value.terminalPanes.copy(
                loadingMachines = state.value.terminalPanes.loadingMachines - "m-47",
            ),
        )
        mismatchCoord.dismissMachineError("m-47", expectedHubGen = 47L)

        // P2-02(R17): Withdrawing write permission while verifyLiveGitBranch is suspended MUST reject Push with ERROR_READ_ONLY!
        val writeGate = CompletableDeferred<String?>()
        var readOnlyPushCalls = 0
        val mutableWriteApi = FakePanesApi(
            writable = true,
            gitHandler = { _, _, _, _, _ ->
                readOnlyPushCalls += 1
                PaneGitResult(op = "push", outcome = PaneGitResult.OUTCOME_PUSHED)
            },
            panesHandler = { response },
        )
        val writeCheckCoord = SpatialTerminalPanesCoordinator(
            hubStorageLock = rt.hubStorageLock,
            state = state,
            defaultScope = CoroutineScope(dispatcher + SupervisorJob()),
            currentGenLocked = { 47L },
            activeScopeLocked = { CoroutineScope(dispatcher + SupervisorJob()) },
            activeLiveConnectionLocked = { null },
            activeDemoHubLocked = { null },
            isCurrentHubGen = { it == 47L },
            onOpenAgentTerminal = { _, _, _ -> },
            onOpenStandaloneTerminal = { _, _, _, _, _, _, _, _, _, _ -> },
            onCloseStandaloneTerminals = { _, _ -> },
            verifyLiveGitBranch = { _, _, _ -> writeGate.await() },
        ).apply {
            terminalPanesOverride = mutableWriteApi
        }
        state.value = state.value.copy(
            terminalPanes = state.value.terminalPanes.copy(
                panesByMachine = state.value.terminalPanes.panesByMachine + ("m-47" to response),
                hostAbilities = HostAbilitiesSnapshot.EMPTY.remember("m-47", response),
            ),
        )
        writeCheckCoord.gitPaneAction(
            "m-47",
            PaneGitOp.Push,
            workspaceId = "ws-1",
            hostKind = "herdr",
            expectedBranch = "main",
            expectedCwd = "/work/persona",
            expectedHubGen = 47L,
        )
        dispatcher.scheduler.runCurrent()
        mutableWriteApi.writable = false
        writeGate.complete("main")
        dispatcher.scheduler.advanceUntilIdle()
        assertEquals("Push MUST NOT run after write permission is withdrawn", 0, readOnlyPushCalls)
        assertEquals(SpatialTerminalPanesModel.ERROR_READ_ONLY, state.value.terminalPanes.errorFor("m-47"))
        writeCheckCoord.dismissMachineError("m-47", expectedHubGen = 47L)

        // P2-03(R17): Short-lived launched agent keeps pane blocked on failed/stale refresh,
        // then clears once authoritative inventory reports that exact session stopped in `agentSession`.
        val shortLaunchState = MutableStateFlow(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("https://hub.example.test", "hub-47", ConnectionState.Online),
                machines = listOf(machine),
                agentModes = state.value.agentModes,
                terminalPanes = SpatialTerminalPanesState(
                    available = true,
                    canWrite = true,
                    panesByMachine = mapOf("m-47" to response),
                    hostAbilities = HostAbilitiesSnapshot.EMPTY.remember("m-47", response),
                ),
            ),
        )
        var shortInventoryResult: Result<PanesResponse> = Result.failure(RuntimeException("offline"))
        val shortLaunchApi = FakePanesApi(
            agentHandler = { _, _, _ -> PaneAgentResult(sessionId = "sess-short-47") },
            panesHandler = { shortInventoryResult.getOrThrow() },
        )
        val shortCoord = SpatialTerminalPanesCoordinator(
            hubStorageLock = rt.hubStorageLock,
            state = shortLaunchState,
            defaultScope = CoroutineScope(dispatcher + SupervisorJob()),
            currentGenLocked = { 47L },
            activeScopeLocked = { CoroutineScope(dispatcher + SupervisorJob()) },
            activeLiveConnectionLocked = { null },
            activeDemoHubLocked = { null },
            isCurrentHubGen = { it == 47L },
            onOpenAgentTerminal = { _, _, _ -> },
            onOpenStandaloneTerminal = { _, _, _, _, _, _, _, _, _, _ -> },
            onCloseStandaloneTerminals = { _, _ -> },
        ).apply {
            terminalPanesOverride = shortLaunchApi
        }
        shortCoord.runAgentInPane("m-47", "w1:p1", "claude", hostKind = "herdr", expectedHubGen = 47L)
        dispatcher.scheduler.advanceUntilIdle()
        assertEquals(1, shortLaunchApi.agentRequests.size)
        // Failed refresh preserves pending marker.
        shortCoord.refreshMachinePanes("m-47", expectedHubGen = 47L)
        dispatcher.scheduler.advanceUntilIdle()
        shortCoord.runAgentInPane("m-47", "w1:p1", "claude", hostKind = "herdr", expectedHubGen = 47L)
        dispatcher.scheduler.advanceUntilIdle()
        assertEquals("Failed refresh must keep pane blocked", 1, shortLaunchApi.agentRequests.size)
        // Stale unchanged inventory (no agent, no sessionId, no matching agentSession) preserves pending marker.
        shortInventoryResult = Result.success(response)
        shortCoord.refreshMachinePanes("m-47", expectedHubGen = 47L)
        dispatcher.scheduler.advanceUntilIdle()
        shortCoord.runAgentInPane("m-47", "w1:p1", "claude", hostKind = "herdr", expectedHubGen = 47L)
        dispatcher.scheduler.advanceUntilIdle()
        assertEquals("Stale unchanged inventory must keep pane blocked", 1, shortLaunchApi.agentRequests.size)
        // Authoritative stopped inventory carrying exact launched agentSession clears pending marker!
        val stoppedResp = response.copy(
            hosts = response.hosts.map { h ->
                h.copy(
                    panes = h.panes.map { p ->
                        if (p.pane == "w1:p1") p.copy(agent = null, sessionId = null, agentSession = "sess-short-47") else p
                    },
                )
            },
        )
        shortInventoryResult = Result.success(stoppedResp)
        shortCoord.refreshMachinePanes("m-47", expectedHubGen = 47L)
        dispatcher.scheduler.advanceUntilIdle()
        shortCoord.runAgentInPane("m-47", "w1:p1", "claude", hostKind = "herdr", expectedHubGen = 47L)
        dispatcher.scheduler.advanceUntilIdle()
        assertEquals("Stopped matching agentSession must allow pane reuse", 2, shortLaunchApi.agentRequests.size)

        // P2-02(R18) / P2-03(R19) / P2-04(R19) / P2-06(R19): Automatic post-launch refresh returns stale inventory,
        // then rejected Push preflight returns stoppedBranchResp (different branch, stopped agentSession, extra host).
        // Rejected Push MUST reconcile pendingLaunchedPanes, clear finishedPreview, AND hydrate discovered hosts!
        val staleFinishedPreview = persona.core.contracts.api.FinishedPanes(
            closed = listOf(
                persona.core.contracts.api.FinishedPane(
                    pane = "w1:p1",
                    sessionId = "old-sess",
                    tabId = "tab-1",
                    workspaceId = "ws-1",
                    why = "agent_stopped",
                ),
            ),
        )
        val pushReconcileState = MutableStateFlow(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("https://hub.example.test", "hub-47", ConnectionState.Online),
                machines = listOf(machine),
                agentModes = state.value.agentModes,
                terminalPanes = SpatialTerminalPanesState(
                    available = true,
                    canWrite = true,
                    panesByMachine = mapOf("m-47" to response),
                    hostAbilities = HostAbilitiesSnapshot.EMPTY.remember("m-47", response),
                    finishedPreviewByMachine = mapOf("m-47" to staleFinishedPreview),
                ),
            ),
        )
        val stoppedBranchResp = response.copy(
            hosts = response.hosts.map { h ->
                h.copy(
                    workspaces = h.workspaces.map { w -> w.copy(branch = "other-branch") },
                    panes = h.panes.map { p ->
                        if (p.pane == "w1:p1") p.copy(agent = null, sessionId = null, agentSession = "sess-push-reconcile") else p
                    },
                )
            } + testHost().copy(kind = "paseo", panes = emptyList()),
        )
        var pushReconcileInventoryCalls = 0
        val pushReconcileHydratedHosts = mutableListOf<String>()
        var pushReconcileApi = FakePanesApi(
            agentHandler = { _, _, _ -> PaneAgentResult(sessionId = "sess-push-reconcile") },
            panesHandler = {
                pushReconcileInventoryCalls += 1
                if (pushReconcileInventoryCalls == 1) response else stoppedBranchResp
            },
        )
        val pushReconcileCoord = SpatialTerminalPanesCoordinator(
            hubStorageLock = rt.hubStorageLock,
            state = pushReconcileState,
            defaultScope = CoroutineScope(dispatcher + SupervisorJob()),
            currentGenLocked = { 47L },
            activeScopeLocked = { CoroutineScope(dispatcher + SupervisorJob()) },
            activeLiveConnectionLocked = { null },
            activeDemoHubLocked = { null },
            isCurrentHubGen = { it == 47L },
            onOpenAgentTerminal = { _, _, _ -> },
            onOpenStandaloneTerminal = { _, _, _, _, _, _, _, _, _, _ -> },
            onCloseStandaloneTerminals = { _, _ -> },
            onEnsureHostLaunchersLoaded = { _, host, _, _ -> pushReconcileHydratedHosts.add(host) },
        ).apply {
            terminalPanesOverride = pushReconcileApi
        }
        pushReconcileCoord.runAgentInPane("m-47", "w1:p1", "claude", hostKind = "herdr", expectedHubGen = 47L)
        dispatcher.scheduler.advanceUntilIdle()
        assertEquals(1, pushReconcileApi.agentRequests.size)
        assertEquals(1, pushReconcileInventoryCalls)
        // P2-05(R19): Pending pane ID MUST be mirrored to UI state after stale post-launch refresh!
        assertEquals(setOf("w1:p1"), pushReconcileState.value.terminalPanes.pendingLaunchPanesByMachine["m-47"])
        // Restore stale preview so we prove rejected Push clears it (call #1 cleared it on stale refresh).
        pushReconcileState.value = pushReconcileState.value.copy(
            terminalPanes = pushReconcileState.value.terminalPanes.copy(
                finishedPreviewByMachine = mapOf("m-47" to staleFinishedPreview),
            ),
        )
        pushReconcileHydratedHosts.clear()
        // Rejected Push preflight executes call #2 and publishes stoppedBranchResp!
        pushReconcileCoord.gitPaneAction(
            "m-47",
            PaneGitOp.Push,
            workspaceId = "ws-1",
            hostKind = "herdr",
            expectedBranch = "main",
            expectedCwd = "/work/persona",
            expectedHubGen = 47L,
        )
        dispatcher.scheduler.advanceUntilIdle()
        assertEquals("Push preflight must actually fetch inventory call #2", 2, pushReconcileInventoryCalls)
        assertEquals(SpatialTerminalPanesModel.ERROR_PUSH_TARGET_CHANGED, pushReconcileState.value.terminalPanes.errorFor("m-47"))
        assertNull("Rejected Push must invalidate stale Close Finished preview", pushReconcileState.value.terminalPanes.finishedPreviewByMachine["m-47"])
        assertNull("Rejected Push must clear mirrored pending launch panes", pushReconcileState.value.terminalPanes.pendingLaunchPanesByMachine["m-47"])
        assertEquals("Rejected Push must hydrate newly discovered host catalogs", listOf("herdr", "paseo"), pushReconcileHydratedHosts)
        // Run Agent on w1:p1 now succeeds on herdr (note: hydrate paseo catalog for strict multi-host check!).
        pushReconcileState.value = pushReconcileState.value.copy(
            agentModes = pushReconcileState.value.agentModes.copy(
                launchersByMachine = pushReconcileState.value.agentModes.launchersByMachine + (
                    persona.spacepro.state.SpatialAgentModesModel.machineCatalogKey("m-47", "herdr") to listOf(
                        AgentLauncher(name = "claude", displayName = "Claude", agentType = "claude", runHere = true),
                    )
                    ),
            ),
        )
        pushReconcileCoord.runAgentInPane("m-47", "w1:p1", "claude", hostKind = "herdr", expectedHubGen = 47L)
        dispatcher.scheduler.advanceUntilIdle()
        assertEquals("Rejected Push publishing stopped agentSession must clear pending marker", 2, pushReconcileApi.agentRequests.size)

        // P2-01(R19): Synchronous read-only Push rejection clears stale receipt/feedback and sets ERROR_READ_ONLY!
        pushReconcileState.value = pushReconcileState.value.copy(
            terminalPanes = pushReconcileState.value.terminalPanes
                .copy(
                    canWrite = false,
                    gitReceiptByMachine = mapOf(
                        "m-47" to persona.spacepro.state.SpatialTerminalGitReceipt(
                            op = PaneGitOp.Pull,
                            outcome = PaneGitResult.OUTCOME_UP_TO_DATE,
                            message = "",
                            outputPreview = "",
                            seq = 9L,
                        ),
                    ),
                )
                .withMachineFeedback("m-47", SpatialTerminalPanesModel.FEEDBACK_GIT_OK),
        )
        pushReconcileCoord.gitPaneAction(
            "m-47",
            PaneGitOp.Push,
            workspaceId = "ws-1",
            hostKind = "herdr",
            expectedBranch = "other-branch",
            expectedCwd = "/work/persona",
            expectedHubGen = 47L,
        )
        assertEquals(SpatialTerminalPanesModel.ERROR_READ_ONLY, pushReconcileState.value.terminalPanes.errorFor("m-47"))
        assertNull(pushReconcileState.value.terminalPanes.gitReceiptFor("m-47"))
        pushReconcileCoord.dismissMachineError("m-47", expectedHubGen = 47L)
        assertNull(pushReconcileState.value.terminalPanes.feedbackFor("m-47"))
        pushReconcileState.value = pushReconcileState.value.copy(
            terminalPanes = pushReconcileState.value.terminalPanes.copy(canWrite = true),
        )

        // P2-01(R18): Pane-only live Push (workspaceId = null) is rejected synchronously and clears stale receipt/feedback.
        pushReconcileState.value = pushReconcileState.value.copy(
            terminalPanes = pushReconcileState.value.terminalPanes
                .withMachineFeedback("m-47", SpatialTerminalPanesModel.FEEDBACK_GIT_OK)
                .copy(
                    gitReceiptByMachine = mapOf(
                        "m-47" to persona.spacepro.state.SpatialTerminalGitReceipt(
                            op = PaneGitOp.Pull,
                            outcome = PaneGitResult.OUTCOME_UP_TO_DATE,
                            message = "",
                            outputPreview = "",
                            seq = 2L,
                        ),
                    ),
                ),
        )
        pushReconcileCoord.gitPaneAction(
            "m-47",
            PaneGitOp.Push,
            pane = "w1:p1",
            workspaceId = null,
            hostKind = "herdr",
            expectedHubGen = 47L,
        )
        assertEquals(SpatialTerminalPanesModel.ERROR_PUSH_TARGET_CHANGED, pushReconcileState.value.terminalPanes.errorFor("m-47"))
        assertNull(pushReconcileState.value.terminalPanes.gitReceiptFor("m-47"))
        assertTrue(pushReconcileApi.gitRequests.isEmpty())
        pushReconcileCoord.dismissMachineError("m-47", expectedHubGen = 47L)
        assertNull(pushReconcileState.value.terminalPanes.feedbackFor("m-47"))

        // P2-05(R18): Inventory refresh failure MUST redact Authorization credentials!
        pushReconcileApi.panesHandler = {
            throw HubFailure(
                kind = HubError.Server,
                status = 500,
                code = "panes_failed",
                userMessage = "Inventory failed: Authorization: Bearer sk-panes-refresh-88888",
                message = "Authorization: Bearer sk-panes-refresh-88888",
            )
        }
        pushReconcileCoord.refreshMachinePanes("m-47", expectedHubGen = 47L)
        dispatcher.scheduler.advanceUntilIdle()
        val refreshErr = pushReconcileState.value.terminalPanes.errorFor("m-47").orEmpty()
        assertTrue("Inventory error must survive formatting to test redaction: $refreshErr", refreshErr.contains("Inventory failed"))
        assertFalse("Inventory error must not leak Bearer token", refreshErr.contains("sk-panes-refresh-88888"))

        // P2-04(R18): Multi-host computers hydrate per-host launcher catalogs and never fall back to default engine!
        val multiHostResp = PanesResponse(
            hosts = listOf(
                testHost().copy(kind = "herdr", panes = listOf(PaneItem(pane = "h:p1", workspaceId = "ws-h"))),
                testHost().copy(kind = "paseo", panes = listOf(PaneItem(pane = "p:p1", workspaceId = "ws-p"))),
            ),
        )
        val hydratedHosts = mutableListOf<String>()
        val multiHostState = MutableStateFlow(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("https://hub.example.test", "hub-47", ConnectionState.Online),
                machines = listOf(machine),
                agentModes = persona.spacepro.state.SpatialAgentModesState(
                    launchersByMachine = mapOf(
                        persona.spacepro.state.SpatialAgentModesModel.machineCatalogKey("m-47", null) to listOf(
                            AgentLauncher(name = "claude", displayName = "Claude", agentType = "claude", runHere = true),
                        ),
                        persona.spacepro.state.SpatialAgentModesModel.machineCatalogKey("m-47", "paseo") to listOf(
                            AgentLauncher(name = "codex", displayName = "Codex", agentType = "codex", runHere = true),
                        ),
                    ),
                ),
                terminalPanes = SpatialTerminalPanesState(
                    available = true,
                    canWrite = true,
                    panesByMachine = mapOf("m-47" to multiHostResp),
                    hostAbilities = HostAbilitiesSnapshot.EMPTY.remember("m-47", multiHostResp),
                ),
            ),
        )
        val multiApi = FakePanesApi(panesHandler = { multiHostResp })
        val multiCoord = SpatialTerminalPanesCoordinator(
            hubStorageLock = rt.hubStorageLock,
            state = multiHostState,
            defaultScope = CoroutineScope(dispatcher + SupervisorJob()),
            currentGenLocked = { 47L },
            activeScopeLocked = { CoroutineScope(dispatcher + SupervisorJob()) },
            activeLiveConnectionLocked = { null },
            activeDemoHubLocked = { null },
            isCurrentHubGen = { it == 47L },
            onOpenAgentTerminal = { _, _, _ -> },
            onOpenStandaloneTerminal = { _, _, _, _, _, _, _, _, _, _ -> },
            onCloseStandaloneTerminals = { _, _ -> },
            onEnsureHostLaunchersLoaded = { _, host, _, _ -> hydratedHosts.add(host) },
        ).apply {
            terminalPanesOverride = multiApi
        }
        multiCoord.refreshMachinePanes("m-47", expectedHubGen = 47L)
        dispatcher.scheduler.advanceUntilIdle()
        assertEquals(listOf("herdr", "paseo"), hydratedHosts)
        // claude is only in default (null) catalog, NOT in paseo catalog -> must reject!
        multiCoord.runAgentInPane("m-47", "p:p1", "claude", hostKind = "paseo", expectedHubGen = 47L)
        dispatcher.scheduler.advanceUntilIdle()
        assertEquals(SpatialTerminalPanesModel.ERROR_LAUNCHER_UNSUPPORTED, multiHostState.value.terminalPanes.errorFor("m-47"))
        assertTrue(multiApi.agentRequests.isEmpty())
        // codex IS in paseo catalog -> allowed!
        multiCoord.runAgentInPane("m-47", "p:p1", "codex", hostKind = "paseo", expectedHubGen = 47L)
        dispatcher.scheduler.advanceUntilIdle()
        assertEquals(listOf(Triple("m-47", "p:p1", "codex")), multiApi.agentRequests)

        // P2-01(R20) / P2-03(R21): Omitted hostKind MUST resolve targetHost BEFORE checking runHere capability!
        // Use a fresh pane p:p2 that is NOT in pendingLaunchedPanes so the runHere guard is genuinely exercised.
        val runHereMismatchResp = PanesResponse(
            hosts = listOf(
                testHost(runHere = true).copy(kind = "herdr", panes = listOf(PaneItem(pane = "h:p1", workspaceId = "ws-h"))),
                testHost(runHere = false).copy(kind = "paseo", panes = listOf(PaneItem(pane = "p:p2", workspaceId = "ws-p"))),
            ),
        )
        multiHostState.value = multiHostState.value.copy(
            terminalPanes = multiHostState.value.terminalPanes.copy(
                panesByMachine = mapOf("m-47" to runHereMismatchResp),
                hostAbilities = HostAbilitiesSnapshot.EMPTY.remember("m-47", runHereMismatchResp),
            ),
        )
        assertFalse("p:p2 must not be pending before null-host test", "p:p2" in multiHostState.value.terminalPanes.pendingLaunchPanesByMachine["m-47"].orEmpty())
        multiCoord.runAgentInPane("m-47", "p:p2", "codex", hostKind = null, expectedHubGen = 47L)
        dispatcher.scheduler.advanceUntilIdle()
        assertEquals("runHere=false on target paseo host must block launch even if herdr allows it", 1, multiApi.agentRequests.size)

        // P2-01(R21): Queued Fetch and Run Agent MUST recheck write permission before dispatching!
        val queuedGitBefore = multiApi.gitRequests.size
        multiCoord.gitPaneAction("m-47", PaneGitOp.Fetch, workspaceId = "ws-h", hostKind = "herdr", expectedHubGen = 47L)
        multiApi.writable = false
        dispatcher.scheduler.advanceUntilIdle()
        assertEquals("Queued Fetch must not dispatch after writable becomes false", queuedGitBefore, multiApi.gitRequests.size)
        assertEquals(SpatialTerminalPanesModel.ERROR_READ_ONLY, multiHostState.value.terminalPanes.errorFor("m-47"))
        assertFalse("m-47" in multiHostState.value.terminalPanes.busyMachines)
        multiCoord.dismissMachineError("m-47", expectedHubGen = 47L)
        multiApi.writable = true

        val queuedAgentsBefore = multiApi.agentRequests.size
        multiHostState.value = multiHostState.value.copy(
            agentModes = multiHostState.value.agentModes.copy(
                launchersByMachine = multiHostState.value.agentModes.launchersByMachine + (
                    persona.spacepro.state.SpatialAgentModesModel.machineCatalogKey("m-47", "herdr") to listOf(
                        AgentLauncher(name = "claude", displayName = "Claude", agentType = "claude", runHere = true),
                    )
                    ),
            ),
        )
        multiCoord.runAgentInPane("m-47", "h:p1", "claude", hostKind = "herdr", expectedHubGen = 47L)
        multiApi.writable = false
        dispatcher.scheduler.advanceUntilIdle()
        assertEquals("Queued Run Agent must not dispatch after writable becomes false", queuedAgentsBefore, multiApi.agentRequests.size)
        assertEquals(SpatialTerminalPanesModel.ERROR_READ_ONLY, multiHostState.value.terminalPanes.errorFor("m-47"))
        assertFalse("m-47" in multiHostState.value.terminalPanes.busyMachines)
        multiCoord.dismissMachineError("m-47", expectedHubGen = 47L)
        multiApi.writable = true

        // P2-02(R20): Read-only rejection on Fetch, Pull, and Run Agent clears stale success feedback and sets ERROR_READ_ONLY!
        multiApi.writable = false
        multiHostState.value = multiHostState.value.copy(
            terminalPanes = multiHostState.value.terminalPanes
                .copy(
                    gitReceiptByMachine = mapOf(
                        "m-47" to persona.spacepro.state.SpatialTerminalGitReceipt(
                            op = PaneGitOp.Pull,
                            outcome = PaneGitResult.OUTCOME_UP_TO_DATE,
                            message = "",
                            outputPreview = "",
                            seq = 12L,
                        ),
                    ),
                )
                .withMachineFeedback("m-47", SpatialTerminalPanesModel.FEEDBACK_GIT_OK),
        )
        multiCoord.gitPaneAction("m-47", PaneGitOp.Fetch, workspaceId = "ws-h", hostKind = "herdr", expectedHubGen = 47L)
        assertEquals(SpatialTerminalPanesModel.ERROR_READ_ONLY, multiHostState.value.terminalPanes.errorFor("m-47"))
        assertNull(multiHostState.value.terminalPanes.gitReceiptFor("m-47"))
        multiCoord.dismissMachineError("m-47", expectedHubGen = 47L)
        assertNull(multiHostState.value.terminalPanes.feedbackFor("m-47"))

        multiHostState.value = multiHostState.value.copy(
            agentModes = multiHostState.value.agentModes.copy(
                launchersByMachine = multiHostState.value.agentModes.launchersByMachine + (
                    persona.spacepro.state.SpatialAgentModesModel.machineCatalogKey("m-47", "herdr") to listOf(
                        AgentLauncher(name = "claude", displayName = "Claude", agentType = "claude", runHere = true),
                    )
                    ),
            ),
            terminalPanes = multiHostState.value.terminalPanes
                .withMachineFeedback("m-47", SpatialTerminalPanesModel.FEEDBACK_AGENT_STARTED),
        )
        multiCoord.runAgentInPane("m-47", "h:p1", "claude", hostKind = "herdr", expectedHubGen = 47L)
        assertEquals(SpatialTerminalPanesModel.ERROR_READ_ONLY, multiHostState.value.terminalPanes.errorFor("m-47"))
        multiCoord.dismissMachineError("m-47", expectedHubGen = 47L)
        assertNull(multiHostState.value.terminalPanes.feedbackFor("m-47"))
        multiApi.writable = true

        // P2-03(R20) & P2-04(R20): Launch returning EMPTY sessionId atomically invalidates Close Finished preview
        // AND reconciles once a NEW stopped agentSession appears (different from pre-launch agentSession)!
        val emptyIdState = MutableStateFlow(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("https://hub.example.test", "hub-47", ConnectionState.Online),
                machines = listOf(machine),
                agentModes = state.value.agentModes,
                terminalPanes = SpatialTerminalPanesState(
                    available = true,
                    canWrite = true,
                    panesByMachine = mapOf(
                        "m-47" to response.copy(
                            hosts = response.hosts.map { h ->
                                h.copy(
                                    panes = h.panes.map { p ->
                                        if (p.pane == "w1:p1") p.copy(agentSession = "sess-old") else p
                                    },
                                )
                            },
                        ),
                    ),
                    hostAbilities = HostAbilitiesSnapshot.EMPTY.remember("m-47", response),
                    finishedPreviewByMachine = mapOf("m-47" to staleFinishedPreview),
                ),
            ),
        )
        var emptyIdInventory: Result<PanesResponse> = Result.failure(RuntimeException("offline"))
        val emptyIdApi = FakePanesApi(
            agentHandler = { _, _, _ -> PaneAgentResult(sessionId = "") },
            panesHandler = { emptyIdInventory.getOrThrow() },
        )
        val emptyIdCoord = SpatialTerminalPanesCoordinator(
            hubStorageLock = rt.hubStorageLock,
            state = emptyIdState,
            defaultScope = CoroutineScope(dispatcher + SupervisorJob()),
            currentGenLocked = { 47L },
            activeScopeLocked = { CoroutineScope(dispatcher + SupervisorJob()) },
            activeLiveConnectionLocked = { null },
            activeDemoHubLocked = { null },
            isCurrentHubGen = { it == 47L },
            onOpenAgentTerminal = { _, _, _ -> },
            onOpenStandaloneTerminal = { _, _, _, _, _, _, _, _, _, _ -> },
            onCloseStandaloneTerminals = { _, _ -> },
        ).apply {
            terminalPanesOverride = emptyIdApi
        }
        emptyIdCoord.runAgentInPane("m-47", "w1:p1", "claude", hostKind = "herdr", expectedHubGen = 47L)
        dispatcher.scheduler.advanceUntilIdle()
        assertEquals(1, emptyIdApi.agentRequests.size)
        assertNull("Successful launch must atomically clear Close Finished preview", emptyIdState.value.terminalPanes.finishedPreviewByMachine["m-47"])
        assertEquals(setOf("w1:p1"), emptyIdState.value.terminalPanes.pendingLaunchPanesByMachine["m-47"])
        // Refresh reporting same pre-launch agentSession ("sess-old") keeps pending marker intact:
        emptyIdInventory = Result.success(
            response.copy(
                hosts = response.hosts.map { h ->
                    h.copy(panes = h.panes.map { p -> if (p.pane == "w1:p1") p.copy(agentSession = "sess-old") else p })
                },
            ),
        )
        emptyIdCoord.refreshMachinePanes("m-47", expectedHubGen = 47L)
        dispatcher.scheduler.advanceUntilIdle()
        assertEquals(setOf("w1:p1"), emptyIdState.value.terminalPanes.pendingLaunchPanesByMachine["m-47"])
        // Refresh reporting a NEW stopped agentSession ("sess-new-stopped") clears pending marker!
        emptyIdInventory = Result.success(
            response.copy(
                hosts = response.hosts.map { h ->
                    h.copy(panes = h.panes.map { p -> if (p.pane == "w1:p1") p.copy(agentSession = "sess-new-stopped") else p })
                },
            ),
        )
        emptyIdCoord.refreshMachinePanes("m-47", expectedHubGen = 47L)
        dispatcher.scheduler.advanceUntilIdle()
        assertNull("New stopped agentSession must clear pending marker even when launch omitted sessionId", emptyIdState.value.terminalPanes.pendingLaunchPanesByMachine["m-47"])

        // Demo Close Finished preserves newly started agent in w1:p2.
        val demoResp = SpatialTerminalPanesModel.demoPanesFor(machine)
        val demoState = MutableStateFlow(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Demo,
                machines = listOf(machine),
                terminalPanes = SpatialTerminalPanesState(
                    available = true,
                    canWrite = true,
                    panesByMachine = mapOf("m-47" to demoResp),
                    hostAbilities = HostAbilitiesSnapshot.EMPTY.remember("m-47", demoResp),
                ),
            ),
        )
        val demoCoord = SpatialTerminalPanesCoordinator(
            hubStorageLock = rt.hubStorageLock,
            state = demoState,
            defaultScope = unconfinedScope,
            currentGenLocked = { 48L },
            activeScopeLocked = { unconfinedScope },
            activeLiveConnectionLocked = { null },
            activeDemoHubLocked = { null },
            isCurrentHubGen = { it == 48L },
            onOpenAgentTerminal = { _, _, _ -> },
            onOpenStandaloneTerminal = { _, _, _, _, _, _, _, _, _, _ -> },
            onCloseStandaloneTerminals = { _, _ -> },
        )
        demoCoord.runAgentInPane("m-47", "w1:p2", "claude", hostKind = "herdr", expectedHubGen = 48L)
        // P2-07(R4): Demo Run Agent keeps sessionId null so reopening targets the same `pane:` terminal!
        val updatedDemoPane = demoState.value.terminalPanes.responseFor("m-47")!!.hosts.first().panes.first { it.pane == "w1:p2" }
        assertNull("Demo pane sessionId must stay null for consistent reopen", updatedDemoPane.sessionId)
        assertEquals("claude", updatedDemoPane.agent)
        demoCoord.previewCloseFinished("m-47", expectedHubGen = 48L)
        assertNull(demoState.value.terminalPanes.finishedPreviewFor("m-47"))

        // P2-02(R3/R4): Structurally identical poll preserves active match index; replacement text clears & recomputes!
        val searchKey = SessionKey("m-47", "pane:w1:p1")
        val snap0Lines = listOf("err one err two err three")
        val snap0 = persona.spacepro.state.TerminalSnapshot(lines = snap0Lines, isLive = true)
        state.value = state.value.copy(
            terminalSnapshots = state.value.terminalSnapshots + (searchKey to snap0),
        )
        coord.updateTerminalSearchQuery(searchKey, "err", expectedHubGen = 47L)
        dispatcher.scheduler.advanceUntilIdle()
        coord.stepTerminalSearchMatch(searchKey, +2, expectedHubGen = 47L)
        assertEquals(2, state.value.terminalPanes.viewPrefsFor(searchKey).activeMatchIndex)
        val snap0PollLines = listOf("err one err two err three")
        val snap0Poll = persona.spacepro.state.TerminalSnapshot(lines = snap0PollLines, isLive = true)
        state.value = state.value.copy(
            terminalSnapshots = state.value.terminalSnapshots + (searchKey to snap0Poll),
        )
        coord.onTerminalSnapshotPublished(searchKey, snap0Poll)
        assertEquals(2, state.value.terminalPanes.viewPrefsFor(searchKey).activeMatchIndex)
        assertEquals(3, state.value.terminalPanes.viewPrefsFor(searchKey).matches.size)
        assertEquals(snap0PollLines, state.value.terminalPanes.viewPrefsFor(searchKey).matchedSnapshotLinesRef)

        val snap1Lines = listOf("hello alpha world")
        val snap1 = persona.spacepro.state.TerminalSnapshot(lines = snap1Lines, isLive = true)
        state.value = state.value.copy(
            terminalSnapshots = state.value.terminalSnapshots + (searchKey to snap1),
        )
        coord.updateTerminalSearchQuery(searchKey, "alpha", expectedHubGen = 47L)
        dispatcher.scheduler.advanceUntilIdle()
        val prefs1 = state.value.terminalPanes.viewPrefsFor(searchKey)
        assertEquals(1, prefs1.matches.size)
        assertSame(snap1Lines, prefs1.matchedSnapshotLinesRef)

        val snap2Lines = listOf("hello omega world")
        val snap2 = persona.spacepro.state.TerminalSnapshot(lines = snap2Lines, isLive = true)
        state.value = state.value.copy(
            terminalSnapshots = state.value.terminalSnapshots + (searchKey to snap2),
        )
        coord.onTerminalSnapshotPublished(searchKey, snap2)
        // Synchronously invalidated before recompute finishes:
        assertTrue(state.value.terminalPanes.viewPrefsFor(searchKey).matches.isEmpty())
        assertNull(state.value.terminalPanes.viewPrefsFor(searchKey).matchedSnapshotLinesRef)
        // Recomputed against replacement text with zero stale offsets:
        dispatcher.scheduler.advanceUntilIdle()
        val prefs2 = state.value.terminalPanes.viewPrefsFor(searchKey)
        assertEquals(0, prefs2.matches.size)
        assertSame(snap2Lines, prefs2.matchedSnapshotLinesRef)

        // P2-08(R5): Overlapping replacement snapshots retaining 3 matches preserve activeMatchIndex == 2!
        val overlap1 = persona.spacepro.state.TerminalSnapshot(lines = listOf("err a err b err c"), isLive = true)
        val overlap2 = persona.spacepro.state.TerminalSnapshot(lines = listOf("err x err y err z"), isLive = true)
        state.value = state.value.copy(terminalSnapshots = state.value.terminalSnapshots + (searchKey to overlap1))
        coord.updateTerminalSearchQuery(searchKey, "err", expectedHubGen = 47L)
        dispatcher.scheduler.advanceUntilIdle()
        coord.stepTerminalSearchMatch(searchKey, +2, expectedHubGen = 47L)
        assertEquals(2, state.value.terminalPanes.viewPrefsFor(searchKey).activeMatchIndex)
        state.value = state.value.copy(terminalSnapshots = state.value.terminalSnapshots + (searchKey to overlap2))
        coord.onTerminalSnapshotPublished(searchKey, overlap2)
        // Fire second replacement BEFORE the first async recomputation completes:
        val overlap3 = persona.spacepro.state.TerminalSnapshot(lines = listOf("err 1 err 2 err 3"), isLive = true)
        state.value = state.value.copy(terminalSnapshots = state.value.terminalSnapshots + (searchKey to overlap3))
        coord.onTerminalSnapshotPublished(searchKey, overlap3)
        dispatcher.scheduler.advanceUntilIdle()
        assertEquals("Overlapping replacements must preserve match index 2", 2, state.value.terminalPanes.viewPrefsFor(searchKey).activeMatchIndex)
        // P2-04(R17): Background snapshot recomputation MUST NOT bump searchNavigationSeq, while explicit Next/Prev does!
        val navSeqBeforeStep = state.value.terminalPanes.viewPrefsFor(searchKey).searchNavigationSeq
        coord.stepTerminalSearchMatch(searchKey, delta = -1, expectedHubGen = 47L)
        val navSeqAfterStep = state.value.terminalPanes.viewPrefsFor(searchKey).searchNavigationSeq
        assertEquals(navSeqBeforeStep + 1L, navSeqAfterStep)
        val bgPoll = persona.spacepro.state.TerminalSnapshot(lines = listOf("err 1 err 2 err 3", "tail line"), isLive = true)
        state.value = state.value.copy(terminalSnapshots = state.value.terminalSnapshots + (searchKey to bgPoll))
        coord.onTerminalSnapshotPublished(searchKey, bgPoll)
        dispatcher.scheduler.advanceUntilIdle()
        assertEquals(
            "Background live output MUST NOT trigger explicit search navigation scroll",
            navSeqAfterStep,
            state.value.terminalPanes.viewPrefsFor(searchKey).searchNavigationSeq,
        )
        // P2-03(R18): Explicit query interrupted by a background replacement before completing MUST still
        // bump searchNavigationSeq once the replacement publishes matching results!
        val navSeqBeforeInterrupted = state.value.terminalPanes.viewPrefsFor(searchKey).searchNavigationSeq
        coord.updateTerminalSearchQuery(searchKey, "err", expectedHubGen = 47L)
        // Immediately replace snapshot before dispatcher executes the explicit search job:
        val interruptSnap = persona.spacepro.state.TerminalSnapshot(lines = listOf("err 1 err 2", "interrupt line"), isLive = true)
        state.value = state.value.copy(terminalSnapshots = state.value.terminalSnapshots + (searchKey to interruptSnap))
        coord.onTerminalSnapshotPublished(searchKey, interruptSnap)
        dispatcher.scheduler.advanceUntilIdle()
        assertEquals(
            "Interrupted explicit search must still scroll once replacement publishes matches",
            navSeqBeforeInterrupted + 1L,
            state.value.terminalPanes.viewPrefsFor(searchKey).searchNavigationSeq,
        )
        // Subsequent background poll MUST NOT bump again:
        val afterInterruptPoll = persona.spacepro.state.TerminalSnapshot(lines = listOf("err 1 err 2", "more output"), isLive = true)
        state.value = state.value.copy(terminalSnapshots = state.value.terminalSnapshots + (searchKey to afterInterruptPoll))
        coord.onTerminalSnapshotPublished(searchKey, afterInterruptPoll)
        dispatcher.scheduler.advanceUntilIdle()
        assertEquals(
            navSeqBeforeInterrupted + 1L,
            state.value.terminalPanes.viewPrefsFor(searchKey).searchNavigationSeq,
        )

        // P2-05(R7): Older inventory refresh completing AFTER a newer Git Fetch failure MUST NOT erase the error!
        val refreshGate = CompletableDeferred<PanesResponse>()
        coord.terminalPanesOverride = FakePanesApi(
            gitHandler = { _, op, _, _, _ ->
                if (op == PaneGitOp.Fetch) {
                    throw HubFailure(
                        kind = HubError.Server,
                        status = 409,
                        code = "fetch_failed",
                        userMessage = "Fetch failed: Authorization: Bearer sk-race-secret-111",
                        message = "Fetch failed",
                    )
                }
                error("unexpected $op")
            },
            panesHandler = { refreshGate.await() },
        )
        coord.refreshMachinePanes("m-47", expectedHubGen = 47L)
        dispatcher.scheduler.runCurrent()
        coord.gitPaneAction("m-47", PaneGitOp.Fetch, workspaceId = "ws-1", hostKind = "herdr", expectedHubGen = 47L)
        dispatcher.scheduler.runCurrent()
        val fetchRaceErr = state.value.terminalPanes.errorFor("m-47").orEmpty()
        assertTrue("Fetch failure error must be published", fetchRaceErr.contains("Fetch failed"))
        refreshGate.complete(response)
        dispatcher.scheduler.advanceUntilIdle()
        assertEquals("Older refresh must NOT erase newer Git failure", fetchRaceErr, state.value.terminalPanes.errorFor("m-47"))
        coord.dismissMachineError("m-47", expectedHubGen = 47L)

        // P2-05(R7) / P2-07(R8): Older inventory refresh failing AFTER a newer Git Fetch failure MUST NOT overwrite the error!
        val failRefreshGate = CompletableDeferred<PanesResponse>()
        coord.terminalPanesOverride = FakePanesApi(
            gitHandler = { _, op, _, _, _ ->
                if (op == PaneGitOp.Fetch) {
                    throw HubFailure(
                        kind = HubError.Server,
                        status = 409,
                        code = "fetch_failed",
                        userMessage = "Fetch failed: Authorization: Bearer sk-race-secret-222",
                        message = "Fetch failed",
                    )
                }
                error("unexpected $op")
            },
            panesHandler = { failRefreshGate.await() },
        )
        coord.refreshMachinePanes("m-47", expectedHubGen = 47L)
        dispatcher.scheduler.runCurrent()
        coord.gitPaneAction("m-47", PaneGitOp.Fetch, workspaceId = "ws-1", hostKind = "herdr", expectedHubGen = 47L)
        dispatcher.scheduler.runCurrent()
        val fetchFailErr = state.value.terminalPanes.errorFor("m-47").orEmpty()
        assertTrue(fetchFailErr.contains("Fetch failed"))
        failRefreshGate.completeExceptionally(IllegalStateException("stale refresh failure"))
        dispatcher.scheduler.advanceUntilIdle()
        assertEquals("Older failed refresh must NOT overwrite newer Git failure", fetchFailErr, state.value.terminalPanes.errorFor("m-47"))
        coord.dismissMachineError("m-47", expectedHubGen = 47L)

        // P2-06(R8): Authoritative Push-target mismatch with a concurrent refresh clears loadingMachines!
        val mismatchRefreshGate = CompletableDeferred<PanesResponse>()
        val switchedForMismatch = response.copy(
            hosts = response.hosts.map { h -> h.copy(workspaces = h.workspaces.map { w -> w.copy(branch = "switched") }) },
        )
        var panesCall = 0
        coord.terminalPanesOverride = FakePanesApi(
            gitHandler = { _, _, _, _, _ -> error("Push must not run on mismatch") },
            panesHandler = {
                panesCall += 1
                if (panesCall == 1) mismatchRefreshGate.await() else switchedForMismatch
            },
        )
        coord.refreshMachinePanes("m-47", expectedHubGen = 47L)
        dispatcher.scheduler.runCurrent()
        assertTrue("m-47" in state.value.terminalPanes.loadingMachines)
        coord.gitPaneAction(
            "m-47",
            PaneGitOp.Push,
            workspaceId = "ws-1",
            hostKind = "herdr",
            expectedBranch = "main",
            expectedCwd = "/work/persona",
            expectedHubGen = 47L,
        )
        dispatcher.scheduler.advanceUntilIdle()
        assertEquals(SpatialTerminalPanesModel.ERROR_PUSH_TARGET_CHANGED, state.value.terminalPanes.errorFor("m-47"))
        assertFalse("Push mismatch must clear loadingMachines after cancelling superseded refresh", "m-47" in state.value.terminalPanes.loadingMachines)
        coord.dismissMachineError("m-47", expectedHubGen = 47L)

        // P2-05(R10) / P2-02(R11): Restore cached `response` FIRST so the fresh pre-Push inventory check ACTUALLY runs!
        state.value = state.value.copy(
            terminalPanes = state.value.terminalPanes.copy(
                panesByMachine = state.value.terminalPanes.panesByMachine + ("m-47" to response),
                hostAbilities = HostAbilitiesSnapshot.EMPTY.remember("m-47", response),
            ),
        )
        var noGitPanesCalls = 0
        val noGitResponse = response.copy(
            hosts = response.hosts.map { h -> h.copy(abilities = h.abilities?.copy(git = false)) },
        )
        coord.terminalPanesOverride = FakePanesApi(
            gitHandler = { _, _, _, _, _ -> error("Push MUST NOT run when fresh host withdrew abilities.git!") },
            panesHandler = {
                noGitPanesCalls += 1
                noGitResponse
            },
        )
        coord.gitPaneAction(
            "m-47",
            PaneGitOp.Push,
            workspaceId = "ws-1",
            hostKind = "herdr",
            expectedBranch = "main",
            expectedCwd = "/work/persona",
            expectedHubGen = 47L,
        )
        dispatcher.scheduler.advanceUntilIdle()
        assertEquals("Pre-Push fresh inventory check MUST be called once", 1, noGitPanesCalls)
        assertEquals(SpatialTerminalPanesModel.ERROR_GIT_UNAVAILABLE, state.value.terminalPanes.errorFor("m-47"))
        coord.dismissMachineError("m-47", expectedHubGen = 47L)

        // Restore original response & api for subsequent assertions.
        state.value = state.value.copy(
            terminalPanes = state.value.terminalPanes.copy(
                panesByMachine = state.value.terminalPanes.panesByMachine + ("m-47" to response),
                hostAbilities = HostAbilitiesSnapshot.EMPTY.remember("m-47", response),
            ),
        )

        // P2-04(R10): Synchronous invalid-launcher rejection during active refresh is preserved!
        val syncErrGate = CompletableDeferred<PanesResponse>()
        coord.terminalPanesOverride = FakePanesApi(panesHandler = { syncErrGate.await() })
        coord.refreshMachinePanes("m-47", expectedHubGen = 47L)
        dispatcher.scheduler.runCurrent()
        coord.runAgentInPane("m-47", "w1:p1", "claude --bad", hostKind = "herdr", expectedHubGen = 47L)
        assertEquals(SpatialTerminalPanesModel.ERROR_INVALID_LAUNCHER, state.value.terminalPanes.errorFor("m-47"))
        syncErrGate.complete(response)
        dispatcher.scheduler.advanceUntilIdle()
        assertEquals(
            "Older refresh must NOT erase synchronous launcher rejection",
            SpatialTerminalPanesModel.ERROR_INVALID_LAUNCHER,
            state.value.terminalPanes.errorFor("m-47"),
        )
        coord.dismissMachineError("m-47", expectedHubGen = 47L)

        // P2-05(R4) / P2-07(R6): Advance scheduler until mutation ACTUALLY enters handler before withdrawing capability!
        var gatedPullEntered = false
        val gate = CompletableDeferred<PaneGitResult>()
        val gatedApi = FakePanesApi(
            gitHandler = { _, _, _, _, _ ->
                gatedPullEntered = true
                gate.await()
            },
        )
        coord.terminalPanesOverride = gatedApi
        coord.gitPaneAction("m-47", PaneGitOp.Pull, workspaceId = "ws-1", hostKind = "herdr", expectedHubGen = 47L)
        dispatcher.scheduler.runCurrent()
        assertTrue("Capability withdrawal test must enter running API handler first", gatedPullEntered)
        coord.onHubFeaturesChanged(emptySet(), expectedHubGen = 47L)
        gate.complete(PaneGitResult(op = "pull", outcome = PaneGitResult.OUTCOME_UP_TO_DATE))
        dispatcher.scheduler.advanceUntilIdle()
        assertNull("Withdrawn capability must block stale mutation receipt publication", state.value.terminalPanes.gitReceiptFor("m-47"))

        unconfinedScope.cancel()
    }

    @Test
    fun ensureLaunchersForMachineHydratesFreshAndForceRefreshesEmptyCatalog() = runBlocking {
        val dispatcher = StandardTestDispatcher()
        val scope = CoroutineScope(dispatcher + SupervisorJob())
        val rt = SpatialHubRuntime()
        val state = MutableStateFlow(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("https://hub.example.test", "hub-47", ConnectionState.Online),
            ),
        )
        var calls = 0
        var nextLaunchers: List<AgentLauncher> = emptyList()
        var nextFailure: Throwable? = null
        val fakeService = object : persona.core.contracts.api.AgentCreationService {
            override val scope: String = "hub-47"
            override suspend fun launchers(machineId: String): List<AgentLauncher> {
                calls += 1
                nextFailure?.let { throw it }
                return nextLaunchers
            }
            override suspend fun launcherList(machineId: String): persona.core.contracts.api.AssistantLaunchers =
                persona.core.contracts.api.AssistantLaunchers(launchers(machineId))
            override suspend fun launcherList(machineId: String, host: String?): persona.core.contracts.api.AssistantLaunchers {
                assertNull("Machine-level catalog load must query host = null", host)
                return persona.core.contracts.api.AssistantLaunchers(launchers(machineId))
            }
            override suspend fun directories(machineId: String, path: String) =
                persona.core.contracts.api.AgentDirectories(path = path, entries = emptyList())
            override suspend fun start(
                request: persona.core.contracts.api.AgentStartRequest,
                operationId: String,
            ): persona.core.contracts.api.AgentStartResult = persona.core.contracts.api.AgentStartResult.Unknown
            override suspend fun operation(operationId: String): persona.core.contracts.api.AgentStartResult =
                persona.core.contracts.api.AgentStartResult.Unknown
            override suspend fun launcherModels(machineId: String, launcher: String, refresh: Boolean) = null
            override suspend fun launcherModels(machineId: String, launcher: String, refresh: Boolean, host: String?) = null
        }
        val modesCoord = persona.spacepro.state.SpatialAgentModesCoordinator(
            hubStorageLock = rt.hubStorageLock,
            state = state,
            defaultScope = scope,
            currentGenLocked = { 47L },
            activeScopeLocked = { scope },
            activeLiveConnectionLocked = { null },
            activeDemoHubLocked = { null },
            activeHubScopeLocked = { null },
            activeTokenLocked = { null },
            activeHubUrlLocked = { null },
            isCurrentHubGen = { it == 47L },
            onRequestSnapshotRefresh = { _, _ -> },
        ).apply {
            creationServiceOverride = fakeService
        }

        // Fresh empty catalog is loaded once and cached.
        modesCoord.ensureLaunchersForMachine("m-47", expectedHubGen = 47L, forceRefresh = false)
        dispatcher.scheduler.advanceUntilIdle()
        assertEquals(1, calls)
        assertEquals(emptyList<AgentLauncher>(), state.value.agentModes.launchersFor("m-47", null))

        // Non-forced call skips the cached empty catalog.
        nextLaunchers = listOf(AgentLauncher(name = "claude", displayName = "Claude", agentType = "claude", runHere = true))
        modesCoord.ensureLaunchersForMachine("m-47", expectedHubGen = 47L, forceRefresh = false)
        dispatcher.scheduler.advanceUntilIdle()
        assertEquals(1, calls)

        // Forced refresh (triggered by Computers -> Terminals refresh) loads newly enabled launcher!
        modesCoord.ensureLaunchersForMachine("m-47", expectedHubGen = 47L, forceRefresh = true)
        dispatcher.scheduler.advanceUntilIdle()
        assertEquals(2, calls)
        assertEquals(listOf("claude"), state.value.agentModes.launchersFor("m-47", null)?.map { it.name })

        // P2-05(R17): Launcher retrieval errors MUST redact Authorization credentials before publishing!
        nextFailure = HubFailure(
            kind = HubError.Server,
            status = 500,
            code = "launcher_list_failed",
            userMessage = "List failed: Authorization: Bearer sk-launcher-fail-99999",
            message = "Authorization: Bearer sk-launcher-fail-99999",
        )
        modesCoord.ensureLaunchersForMachine("m-47", expectedHubGen = 47L, forceRefresh = true)
        dispatcher.scheduler.advanceUntilIdle()
        val launcherErr = state.value.agentModes.launchersErrorByMachine[
            persona.spacepro.state.SpatialAgentModesModel.machineCatalogKey("m-47", null),
        ].orEmpty()
        assertTrue("Launcher failure must survive formatting to test redaction: $launcherErr", launcherErr.contains("List failed"))
        assertFalse("Launcher failure must not leak Bearer token", launcherErr.contains("sk-launcher-fail-99999"))
        scope.cancel()
    }

    @Test
    fun queuedPullAndCapabilityWithdrawalRejectBeforeDispatch() = runBlocking {
        val dispatcher = StandardTestDispatcher()
        val rt = SpatialHubRuntime()
        val machine = Machine(id = "m-47", name = "Studio", online = true)
        val response = PanesResponse(hosts = listOf(testHost(git = true, runHere = true)))
        val state = MutableStateFlow(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("https://hub.example.test", "hub-47", ConnectionState.Online),
                machines = listOf(machine),
                agentModes = persona.spacepro.state.SpatialAgentModesState(
                    launchersByMachine = mapOf(
                        persona.spacepro.state.SpatialAgentModesModel.machineCatalogKey("m-47", null) to listOf(
                            AgentLauncher(name = "claude", displayName = "Claude", agentType = "claude", runHere = true),
                        ),
                    ),
                ),
                terminalPanes = SpatialTerminalPanesState(
                    available = true,
                    canWrite = true,
                    panesByMachine = mapOf("m-47" to response),
                    hostAbilities = HostAbilitiesSnapshot.EMPTY.remember("m-47", response),
                ),
            ),
        )
        val api = FakePanesApi(panesHandler = { response })
        val coord = SpatialTerminalPanesCoordinator(
            hubStorageLock = rt.hubStorageLock,
            state = state,
            defaultScope = CoroutineScope(dispatcher + SupervisorJob()),
            currentGenLocked = { 47L },
            activeScopeLocked = { CoroutineScope(dispatcher + SupervisorJob()) },
            activeLiveConnectionLocked = { null },
            activeDemoHubLocked = { null },
            isCurrentHubGen = { it == 47L },
            onOpenAgentTerminal = { _, _, _ -> },
            onOpenStandaloneTerminal = { _, _, _, _, _, _, _, _, _, _ -> },
            onCloseStandaloneTerminals = { _, _ -> },
        ).apply {
            terminalPanesOverride = api
        }

        // Direct queued Pull rejection when writable becomes false before dispatch.
        coord.gitPaneAction("m-47", PaneGitOp.Pull, workspaceId = "ws-1", hostKind = "herdr", expectedHubGen = 47L)
        api.writable = false
        dispatcher.scheduler.advanceUntilIdle()
        assertTrue(api.gitRequests.isEmpty())
        assertEquals(SpatialTerminalPanesModel.ERROR_READ_ONLY, state.value.terminalPanes.errorFor("m-47"))
        assertFalse("m-47" in state.value.terminalPanes.busyMachines)
        coord.dismissMachineError("m-47", expectedHubGen = 47L)
        api.writable = true

        // Queued Fetch rejected when hostAbilities.git becomes false before dispatch.
        val noGitResp = PanesResponse(hosts = listOf(testHost(git = false, runHere = true)))
        coord.gitPaneAction("m-47", PaneGitOp.Fetch, workspaceId = "ws-1", hostKind = "herdr", expectedHubGen = 47L)
        state.value = state.value.copy(
            terminalPanes = state.value.terminalPanes.copy(
                panesByMachine = mapOf("m-47" to noGitResp),
                hostAbilities = HostAbilitiesSnapshot.EMPTY.remember("m-47", noGitResp),
            ),
        )
        dispatcher.scheduler.advanceUntilIdle()
        assertTrue(api.gitRequests.isEmpty())
        assertEquals(SpatialTerminalPanesModel.ERROR_GIT_UNAVAILABLE, state.value.terminalPanes.errorFor("m-47"))
        assertFalse("m-47" in state.value.terminalPanes.busyMachines)
        coord.dismissMachineError("m-47", expectedHubGen = 47L)

        // P2-02(R23): Queued Fetch/Pull MUST reject if the host is removed or workspace cwd changes before dispatch!
        state.value = state.value.copy(
            terminalPanes = state.value.terminalPanes.copy(
                panesByMachine = mapOf("m-47" to response),
                hostAbilities = HostAbilitiesSnapshot.EMPTY.remember("m-47", response),
            ),
        )
        coord.gitPaneAction("m-47", PaneGitOp.Pull, workspaceId = "ws-1", hostKind = "herdr", expectedHubGen = 47L)
        val removedHostResp = PanesResponse(hosts = emptyList())
        state.value = state.value.copy(
            terminalPanes = state.value.terminalPanes.copy(
                panesByMachine = mapOf("m-47" to removedHostResp),
            ),
        )
        dispatcher.scheduler.advanceUntilIdle()
        assertTrue("Queued Pull must not dispatch after host disappears", api.gitRequests.isEmpty())
        assertEquals(SpatialTerminalPanesModel.ERROR_GIT_UNAVAILABLE, state.value.terminalPanes.errorFor("m-47"))
        coord.dismissMachineError("m-47", expectedHubGen = 47L)

        state.value = state.value.copy(
            terminalPanes = state.value.terminalPanes.copy(
                panesByMachine = mapOf("m-47" to response),
                hostAbilities = HostAbilitiesSnapshot.EMPTY.remember("m-47", response),
            ),
        )
        coord.gitPaneAction("m-47", PaneGitOp.Pull, workspaceId = "ws-1", hostKind = "herdr", expectedHubGen = 47L)
        val repoReplacedResp = response.copy(
            hosts = response.hosts.map { h ->
                h.copy(workspaces = h.workspaces.map { w -> w.copy(cwd = "/work/other-repo") })
            },
        )
        state.value = state.value.copy(
            terminalPanes = state.value.terminalPanes.copy(
                panesByMachine = mapOf("m-47" to repoReplacedResp),
                hostAbilities = HostAbilitiesSnapshot.EMPTY.remember("m-47", repoReplacedResp),
            ),
        )
        dispatcher.scheduler.advanceUntilIdle()
        assertTrue("Queued Pull must not dispatch after workspace cwd changes", api.gitRequests.isEmpty())
        assertEquals(SpatialTerminalPanesModel.ERROR_GIT_TARGET_CHANGED, state.value.terminalPanes.errorFor("m-47"))
        coord.dismissMachineError("m-47", expectedHubGen = 47L)

        // P2-01(R25): Queued Pull MUST also reject a branch-only change under the same workspace ID & cwd!
        state.value = state.value.copy(
            terminalPanes = state.value.terminalPanes.copy(
                panesByMachine = mapOf("m-47" to response),
                hostAbilities = HostAbilitiesSnapshot.EMPTY.remember("m-47", response),
            ),
        )
        coord.gitPaneAction("m-47", PaneGitOp.Pull, workspaceId = "ws-1", hostKind = "herdr", expectedHubGen = 47L)
        val branchSwitchedResp = response.copy(
            hosts = response.hosts.map { h ->
                h.copy(workspaces = h.workspaces.map { w -> w.copy(branch = "feature/other") })
            },
        )
        state.value = state.value.copy(
            terminalPanes = state.value.terminalPanes.copy(
                panesByMachine = mapOf("m-47" to branchSwitchedResp),
                hostAbilities = HostAbilitiesSnapshot.EMPTY.remember("m-47", branchSwitchedResp),
            ),
        )
        dispatcher.scheduler.advanceUntilIdle()
        assertTrue("Queued Pull must not dispatch after branch switches", api.gitRequests.isEmpty())
        assertEquals(SpatialTerminalPanesModel.ERROR_GIT_TARGET_CHANGED, state.value.terminalPanes.errorFor("m-47"))
        coord.dismissMachineError("m-47", expectedHubGen = 47L)

        // P2-02(R25): Queued Split MUST NOT dispatch after write permission is withdrawn!
        var splitCalls = 0
        val splitApi = object : TerminalPanes {
            override val available: Flow<Boolean> = MutableStateFlow(true)
            var writable = true
            override fun canWrite(machineId: String): Boolean = writable
            override suspend fun panes(machineId: String): PanesResponse = response
            override suspend fun newTab(machineId: String, workspaceId: String, kind: String?, cwd: String?): NewPaneTab = error("unused")
            override suspend fun splitPane(
                machineId: String,
                pane: String,
                direction: persona.core.contracts.api.PaneSplitDirection,
            ): persona.core.contracts.api.PaneSplitResult {
                splitCalls += 1
                return persona.core.contracts.api.PaneSplitResult(pane = "w1:p9", terminal = "pane:w1:p9")
            }
        }
        coord.terminalPanesOverride = splitApi
        state.value = state.value.copy(
            terminalPanes = state.value.terminalPanes.copy(
                panesByMachine = mapOf("m-47" to response),
                hostAbilities = HostAbilitiesSnapshot.EMPTY.remember("m-47", response),
            ),
        )
        coord.splitPane("m-47", "w1:p1", persona.core.contracts.api.PaneSplitDirection.Right, hostKind = "herdr", expectedHubGen = 47L)
        splitApi.writable = false
        dispatcher.scheduler.advanceUntilIdle()
        assertEquals("Queued Split must not dispatch after writable becomes false", 0, splitCalls)
        assertEquals(SpatialTerminalPanesModel.ERROR_READ_ONLY, state.value.terminalPanes.errorFor("m-47"))
        assertFalse("m-47" in state.value.terminalPanes.busyMachines)
        coord.dismissMachineError("m-47", expectedHubGen = 47L)
        coord.terminalPanesOverride = api

        // Queued Run Agent rejected when hostAbilities.runHere becomes false before dispatch.
        val noRunResp = PanesResponse(hosts = listOf(testHost(git = true, runHere = false)))
        state.value = state.value.copy(
            terminalPanes = state.value.terminalPanes.copy(
                panesByMachine = mapOf("m-47" to response),
                hostAbilities = HostAbilitiesSnapshot.EMPTY.remember("m-47", response),
            ),
        )
        coord.runAgentInPane("m-47", "w1:p1", "claude", hostKind = "herdr", expectedHubGen = 47L)
        state.value = state.value.copy(
            terminalPanes = state.value.terminalPanes.copy(
                panesByMachine = mapOf("m-47" to noRunResp),
                hostAbilities = HostAbilitiesSnapshot.EMPTY.remember("m-47", noRunResp),
            ),
        )
        dispatcher.scheduler.advanceUntilIdle()
        assertTrue(api.agentRequests.isEmpty())
        assertEquals(SpatialTerminalPanesModel.ERROR_LAUNCHER_UNSUPPORTED, state.value.terminalPanes.errorFor("m-47"))
        assertFalse("m-47" in state.value.terminalPanes.busyMachines)
        coord.dismissMachineError("m-47", expectedHubGen = 47L)

        // Queued Run Agent silently aborts (clearing busy) if pane becomes occupied before dispatch.
        val occupiedResp = PanesResponse(
            hosts = listOf(
                testHost(git = true, runHere = true).let { h ->
                    h.copy(panes = h.panes.map { p -> if (p.pane == "w1:p1") p.copy(agent = "codex") else p })
                },
            ),
        )
        state.value = state.value.copy(
            terminalPanes = state.value.terminalPanes.copy(
                panesByMachine = mapOf("m-47" to response),
                hostAbilities = HostAbilitiesSnapshot.EMPTY.remember("m-47", response),
            ),
        )
        coord.runAgentInPane("m-47", "w1:p1", "claude", hostKind = "herdr", expectedHubGen = 47L)
        state.value = state.value.copy(
            terminalPanes = state.value.terminalPanes.copy(
                panesByMachine = mapOf("m-47" to occupiedResp),
                hostAbilities = HostAbilitiesSnapshot.EMPTY.remember("m-47", occupiedResp),
            ),
        )
        dispatcher.scheduler.advanceUntilIdle()
        assertTrue(api.agentRequests.isEmpty())
        assertFalse("m-47" in state.value.terminalPanes.busyMachines)

        // P2-03(R23): Queued Run Agent refreshes priorAgentSession from the dispatch-time pane (A -> B before dispatch)!
        val paneWithA = response.copy(
            hosts = response.hosts.map { h ->
                h.copy(panes = h.panes.map { p -> if (p.pane == "w1:p1") p.copy(agentSession = "sess-A") else p })
            },
        )
        val paneWithB = response.copy(
            hosts = response.hosts.map { h ->
                h.copy(panes = h.panes.map { p -> if (p.pane == "w1:p1") p.copy(agentSession = "sess-B") else p })
            },
        )
        api.agentHandler = { _, _, _ -> PaneAgentResult(sessionId = "") }
        api.panesHandler = { paneWithB }
        state.value = state.value.copy(
            terminalPanes = state.value.terminalPanes.copy(
                panesByMachine = mapOf("m-47" to paneWithA),
                hostAbilities = HostAbilitiesSnapshot.EMPTY.remember("m-47", paneWithA),
            ),
        )
        coord.runAgentInPane("m-47", "w1:p1", "claude", hostKind = "herdr", expectedHubGen = 47L)
        state.value = state.value.copy(
            terminalPanes = state.value.terminalPanes.copy(
                panesByMachine = mapOf("m-47" to paneWithB),
                hostAbilities = HostAbilitiesSnapshot.EMPTY.remember("m-47", paneWithB),
            ),
        )
        dispatcher.scheduler.advanceUntilIdle()
        assertEquals(1, api.agentRequests.size)
        assertEquals(
            "Dispatch-time sess-B must be captured as priorAgentSession so stale post-launch sess-B keeps pane pending",
            setOf("w1:p1"),
            state.value.terminalPanes.pendingLaunchPanesByMachine["m-47"],
        )
    }

    @Test
    fun fittedControlStateMachinePropertyInvariants() = runBlocking {
        val rng = java.util.Random(47_022L)
        val rt = SpatialHubRuntime()
        val gridsLock = Any()
        val key = SessionKey("m-sm", "pane:w1:p1")
        val state = MutableStateFlow(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("https://hub.example.test", "hub-sm", ConnectionState.Online),
            ),
        )
        val tracked = mutableSetOf(key)
        val termScope = CoroutineScope(SupervisorJob() + Dispatchers.Unconfined)
        val transport = FakeTransport(featuresInit = setOf(SpatialTerminalV2Model.TERMINAL_FIT_FEATURE))
        val coord = SpatialTerminalCoordinator(
            hubStorageLock = rt.hubStorageLock,
            terminalGridsLock = gridsLock,
            state = state,
            defaultScope = termScope,
            currentGenLocked = { 1L },
            activeScopeLocked = { termScope },
            activeHubScopeLocked = { null },
            activeTerminalTransportLocked = { transport },
            isTerminalInUseLocked = { _, _ -> true },
            isTerminalTrackedLocked = { it in tracked },
            markTerminalTrackedLocked = { tracked.add(it) },
            subscribeTerminalIfStillTracked = { _, _, _ -> false },
        )
        coord.setTerminalViewport(key, TerminalPanelRole.Inspector, TerminalSize(88, 26), expectedHubGen = 1L)
        assertTrue(coord.subscribeAtCurrentSize(transport, key, takeover = true))

        // 240 seeded state-machine transitions verifying Fitted safety, liveness, Busy/TakenOver preservation,
        // stream-end/disconnect resets, and viewport resize behavior.
        val ops = listOf(
            "subscribe_takeover",
            "grant_fitted",
            "grant_active",
            "grant_busy",
            "grant_taken",
            "grant_lost",
            "event_unsupported",
            "stream_end",
            "disconnect",
            "resize_small",
            "resize_large",
            "try_input",
        )
        val seenStates = mutableSetOf<SpatialTerminalControlState>()
        repeat(240) { step ->
            val before = state.value.terminalSnapshots[key]?.controlState ?: SpatialTerminalControlState.Unknown
            seenStates.add(before)
            val op = ops[rng.nextInt(ops.size)]
            val inputsBefore = transport.inputCalls
            when (op) {
                "subscribe_takeover" -> coord.subscribeAtCurrentSize(transport, key, takeover = true)
                "grant_fitted" -> coord.applyTerminalControlEvent(
                    TerminalControlEvent(machineId = "m-sm", sessionId = "pane:w1:p1", state = "fitted"),
                    expectedHubGen = 1L,
                )
                "grant_active" -> coord.applyTerminalControlEvent(
                    TerminalControlEvent(machineId = "m-sm", sessionId = "pane:w1:p1", state = "active"),
                    expectedHubGen = 1L,
                )
                "grant_busy" -> coord.applyTerminalControlEvent(
                    TerminalControlEvent(machineId = "m-sm", sessionId = "pane:w1:p1", state = "busy"),
                    expectedHubGen = 1L,
                )
                "grant_taken" -> coord.applyTerminalControlEvent(
                    TerminalControlEvent(machineId = "m-sm", sessionId = "pane:w1:p1", state = "taken"),
                    expectedHubGen = 1L,
                )
                "grant_lost" -> coord.applyTerminalControlEvent(
                    TerminalControlEvent(machineId = "m-sm", sessionId = "pane:w1:p1", state = "lost"),
                    expectedHubGen = 1L,
                )
                "event_unsupported" -> {
                    transport.screenText = "screen-$step"
                    coord.applyTerminalEvent(
                        TerminalEvent(machineId = "m-sm", sessionId = "pane:w1:p1", error = "screen fallback", unsupported = true),
                        expectedHubGen = 1L,
                    )
                    val after = state.value.terminalSnapshots[key]?.controlState
                    if (before == SpatialTerminalControlState.Busy || before == SpatialTerminalControlState.TakenOver) {
                        assertEquals("step=$step: $before must survive event.unsupported", before, after)
                    }
                }
                "stream_end" -> {
                    coord.applyTerminalEvent(
                        TerminalEvent(machineId = "m-sm", sessionId = "pane:w1:p1", error = "stream closed", unsupported = false),
                        expectedHubGen = 1L,
                    )
                    val afterState = state.value.terminalSnapshots[key]?.controlState
                    val afterLive = state.value.terminalSnapshots[key]?.isLive
                    if (before == SpatialTerminalControlState.Fitted) {
                        assertTrue(
                            "step=$step: stream end must leave Fitted (Starting recovery or Unknown), got $afterState",
                            afterState == SpatialTerminalControlState.Starting || afterState == SpatialTerminalControlState.Unknown,
                        )
                        assertEquals("step=$step: stream end must clear isLive", false, afterLive)
                    }
                }
                "disconnect" -> {
                    coord.onSocketReconnectReset(expectedHubGen = 1L)
                    val snap = state.value.terminalSnapshots[key]
                    if (before == SpatialTerminalControlState.Fitted) {
                        assertEquals("step=$step: disconnect must clear Fitted", SpatialTerminalControlState.Unknown, snap?.controlState)
                        assertEquals("step=$step: disconnect must clear isLive", false, snap?.isLive)
                    }
                    coord.subscribeAtCurrentSize(transport, key, takeover = false, isReconnect = true)
                }
                "resize_small" -> coord.setTerminalViewport(key, TerminalPanelRole.Inspector, TerminalSize(60, 20), expectedHubGen = 1L)
                "resize_large" -> coord.setTerminalViewport(key, TerminalPanelRole.Inspector, TerminalSize(120, 36), expectedHubGen = 1L)
                "try_input" -> {
                    val accepted = coord.sendTerminalKeys(key, listOf("enter"), "echo $step", expectedHubGen = 1L)
                    if (before == SpatialTerminalControlState.Fitted) {
                        assertFalse("step=$step: Fitted standalone pane must reject terminal.input", accepted)
                        assertEquals("step=$step: Fitted standalone pane must send zero input frames", inputsBefore, transport.inputCalls)
                    }
                }
            }
            // Global invariant: Fitted standalone pane never advertises writable Active state simultaneously.
            val current = state.value.terminalSnapshots[key]
            if (current?.controlState == SpatialTerminalControlState.Fitted) {
                assertFalse(
                    "step=$step: Fitted pane must remain read-only for sendTerminalKeys",
                    coord.sendTerminalKeys(key, listOf("enter"), "probe", expectedHubGen = 1L),
                )
            }
            seenStates.add(current?.controlState ?: SpatialTerminalControlState.Unknown)
        }
        // P2-01(R23): Prove every required control state was actually exercised during the seeded run!
        val required = setOf(
            SpatialTerminalControlState.Fitted,
            SpatialTerminalControlState.Active,
            SpatialTerminalControlState.Busy,
            SpatialTerminalControlState.TakenOver,
            SpatialTerminalControlState.Unknown,
        )
        assertTrue(
            "Seeded state-machine test must reach all required states $required, saw $seenStates",
            seenStates.containsAll(required),
        )

        // P2-01(R24): Transitioning Fitted -> TakenOver must preserve screen-polling eligibility while blocking input!
        val takeKey = SessionKey("m-sm", "pane:w2:p1")
        tracked.add(takeKey)
        coord.setTerminalViewport(takeKey, TerminalPanelRole.Inspector, TerminalSize(88, 26), expectedHubGen = 1L)
        assertTrue(coord.subscribeAtCurrentSize(transport, takeKey, takeover = false))
        coord.applyTerminalControlEvent(
            TerminalControlEvent(machineId = "m-sm", sessionId = "pane:w2:p1", state = "fitted"),
            expectedHubGen = 1L,
        )
        assertEquals(SpatialTerminalControlState.Fitted, state.value.terminalSnapshots[takeKey]?.controlState)
        coord.applyTerminalControlEvent(
            TerminalControlEvent(machineId = "m-sm", sessionId = "pane:w2:p1", state = "taken"),
            expectedHubGen = 1L,
        )
        assertEquals(SpatialTerminalControlState.TakenOver, state.value.terminalSnapshots[takeKey]?.controlState)
        assertTrue("TakenOver from Fitted must preserve screenFallbackSessions", coord.isScreenFallbackSessionForTest(takeKey))
        assertFalse(coord.sendTerminalKeys(takeKey, listOf("enter"), "blocked", expectedHubGen = 1L))

        // P2-03(R25): At 24 cols, wrapping splits URL query parameters visually, but copyableText() MUST redact
        // against unwrapped logical copyLines so credentials never survive clipboard export!
        val wrapKey = SessionKey("m-sm", "demo:wrap-redact")
        val demoState = MutableStateFlow(SpatialUiState(workspaceMode = WorkspaceMode.Demo))
        val demoCoord = SpatialTerminalCoordinator(
            hubStorageLock = rt.hubStorageLock,
            terminalGridsLock = gridsLock,
            state = demoState,
            defaultScope = termScope,
            currentGenLocked = { 1L },
            activeScopeLocked = { termScope },
            activeHubScopeLocked = { null },
            activeTerminalTransportLocked = { null },
            isTerminalInUseLocked = { _, _ -> true },
            isTerminalTrackedLocked = { true },
            markTerminalTrackedLocked = {},
            subscribeTerminalIfStillTracked = { _, _, _ -> false },
        )
        demoCoord.setTerminalViewport(wrapKey, TerminalPanelRole.Inspector, TerminalSize(24, 10), expectedHubGen = 1L)
        assertTrue(
            demoCoord.sendTerminalKeys(
                wrapKey,
                emptyList(),
                "https://example.test/x?token=secret-wrap-999",
                expectedHubGen = 1L,
            ),
        )
        val wrappedSnap = demoState.value.terminalSnapshots[wrapKey]
        assertTrue("Expected visual wrapping at 24 cols", (wrappedSnap?.lines?.size ?: 0) >= 2)
        val copied = persona.spacepro.state.SpatialTerminalFormatter.copyableText(wrappedSnap)
        assertFalse("Wrapped URL credential must be redacted on copy: $copied", copied.contains("secret-wrap-999"))

        // P2-01(R26): Live snapshot without copyLines MUST also rejoin full-width soft-wrapped rows before redacting!
        val liveWrappedSnap = persona.spacepro.state.TerminalSnapshot(
            cols = 24,
            rows = 10,
            lines = listOf(
                "https://example.test/xx?",
                "token=live-secret-123",
                "done",
            ),
            isLive = true,
        )
        val liveCopied = persona.spacepro.state.SpatialTerminalFormatter.copyableText(liveWrappedSnap)
        assertFalse("Live wrapped URL credential must be redacted on copy: $liveCopied", liveCopied.contains("live-secret-123"))
        assertTrue("Normal newline boundary must stay preserved", liveCopied.contains("\ndone"))

        // P2-02(R26): Demo SGR-8 hidden text MUST NOT be exported on clipboard copy!
        val hiddenKey = SessionKey("m-sm", "demo:hidden-redact")
        demoCoord.setTerminalViewport(hiddenKey, TerminalPanelRole.Inspector, TerminalSize(40, 10), expectedHubGen = 1L)
        assertTrue(
            demoCoord.sendTerminalKeys(
                hiddenKey,
                emptyList(),
                "\u001b[8mtopsecret-sgr8\u001b[0m visible",
                expectedHubGen = 1L,
            ),
        )
        val hiddenCopied = persona.spacepro.state.SpatialTerminalFormatter.copyableText(demoState.value.terminalSnapshots[hiddenKey])
        assertFalse("Concealed SGR-8 text must never appear on clipboard copy: $hiddenCopied", hiddenCopied.contains("topsecret-sgr8"))

        // P2-01(R27): Wide glyph line filling 24 terminal cells (UTF-16 length 23) still wraps & redacts!
        val wideWrapSnap = persona.spacepro.state.TerminalSnapshot(
            cols = 24,
            rows = 10,
            lines = listOf(
                "中 https://example.co/x?",
                "token=wide-secret-456",
            ),
            isLive = true,
        )
        val wideCopied = persona.spacepro.state.SpatialTerminalFormatter.copyableText(wideWrapSnap)
        assertFalse("Wide-char wrapped URL credential must be redacted on copy: $wideCopied", wideCopied.contains("wide-secret-456"))

        // P2-02(R27): Full-width row followed by a hard newline and a relative URL keeps hard break & redacts!
        val hardBreakSnap = persona.spacepro.state.TerminalSnapshot(
            cols = 24,
            rows = 10,
            lines = listOf(
                "x".repeat(24),
                "/file?token=hard-secret-789",
            ),
            isLive = true,
        )
        val hardCopied = persona.spacepro.state.SpatialTerminalFormatter.copyableText(hardBreakSnap)
        assertFalse("Hard-break relative URL credential must be redacted on copy: $hardCopied", hardCopied.contains("hard-secret-789"))
        assertTrue("Hard break after full-width non-URL row must stay preserved: $hardCopied", hardCopied.contains("\n"))

        // P2-03(R27): Demo clipboard MUST NOT export scrollback discarded by projectTallGrid (500 + viewportRows)!
        val floodKey = SessionKey("m-sm", "demo:scroll-flood")
        demoCoord.setTerminalViewport(floodKey, TerminalPanelRole.Inspector, TerminalSize(24, 10), expectedHubGen = 1L)
        assertTrue(demoCoord.sendTerminalKeys(floodKey, listOf("ctrl+l"), "", expectedHubGen = 1L))
        assertTrue(demoCoord.sendTerminalKeys(floodKey, listOf("enter"), "MARKER_FIRST_DISCARDED_" + "a".repeat(3950), expectedHubGen = 1L))
        repeat(3) { idx ->
            assertTrue(demoCoord.sendTerminalKeys(floodKey, listOf("enter"), "FILLER_${idx}_" + "b".repeat(3950), expectedHubGen = 1L))
        }
        val floodSnap = demoState.value.terminalSnapshots[floodKey]
        val floodCopied = persona.spacepro.state.SpatialTerminalFormatter.copyableText(floodSnap)
        assertFalse(
            "Discarded scrollback beyond projectTallGrid retention limit must not be copyable",
            floodCopied.contains("MARKER_FIRST_DISCARDED_"),
        )

        // P1-01(R28): Wrap immediately after `?token=` MUST still redact `SAMPLE` on the next row!
        val splitAfterEq = persona.spacepro.state.TerminalSnapshot(
            cols = 24,
            rows = 10,
            lines = listOf(
                "https://demo.test?token=",
                "SAMPLE_AFTER_EQ",
            ),
            isLive = true,
        )
        val splitAfterEqCopied = persona.spacepro.state.SpatialTerminalFormatter.copyableText(splitAfterEq)
        assertFalse("Credential wrapped immediately after '=' must be redacted: $splitAfterEqCopied", splitAfterEqCopied.contains("SAMPLE_AFTER_EQ"))

        // P2-01(R28): Emoji double-width cells filling 24 terminal cells MUST trigger wrap-boundary redaction!
        val emojiWrap = persona.spacepro.state.TerminalSnapshot(
            cols = 24,
            rows = 10,
            lines = listOf(
                "😀😀 https://abc.test/x?",
                "token=EMOJI_SECRET_321",
            ),
            isLive = true,
        )
        val emojiCopied = persona.spacepro.state.SpatialTerminalFormatter.copyableText(emojiWrap)
        assertFalse("Emoji-wrapped URL credential must be redacted: $emojiCopied", emojiCopied.contains("EMOJI_SECRET_321"))

        // P2-02(R28): Full-width non-URL heading before wrapped URL keeps its hard newline while redacting URL!
        val headingPlusWrap = persona.spacepro.state.TerminalSnapshot(
            cols = 24,
            rows = 10,
            lines = listOf(
                "=".repeat(24),
                "https://example.test/xx?",
                "token=HEADING_SECRET",
            ),
            isLive = true,
        )
        val headingCopied = persona.spacepro.state.SpatialTerminalFormatter.copyableText(headingPlusWrap)
        assertFalse("Wrapped credential after heading must be redacted: $headingCopied", headingCopied.contains("HEADING_SECRET"))
        assertTrue("Hard newline after full-width heading must stay preserved: $headingCopied", headingCopied.startsWith("=".repeat(24) + "\n"))

        // P2-03(R28): Demo retention dropping URL prefix MUST NOT expose remaining credential suffix!
        val partialKey = SessionKey("m-sm", "demo:partial-drop")
        demoCoord.setTerminalViewport(partialKey, TerminalPanelRole.Inspector, TerminalSize(24, 10), expectedHubGen = 1L)
        assertTrue(demoCoord.sendTerminalKeys(partialKey, listOf("ctrl+l"), "", expectedHubGen = 1L))
        assertTrue(demoCoord.sendTerminalKeys(partialKey, listOf("enter"), "https://ex.test?token=PARTIAL_SECRET_XYZ", expectedHubGen = 1L))
        repeat(3) { idx ->
            assertTrue(demoCoord.sendTerminalKeys(partialKey, listOf("enter"), "FILLER_${idx}_" + "b".repeat(3950), expectedHubGen = 1L))
        }
        repeat(2) {
            assertTrue(demoCoord.sendTerminalKeys(partialKey, listOf("enter"), "", expectedHubGen = 1L))
        }
        val partialCopied = persona.spacepro.state.SpatialTerminalFormatter.copyableText(demoState.value.terminalSnapshots[partialKey])
        assertFalse("Truncated URL prefix at Demo retention boundary must not leak secret suffix: $partialCopied", partialCopied.contains("PARTIAL_SECRET_XYZ"))

        // R29: Relative URL after a full-width non-URL row that wraps after `=` MUST still redact its value,
        // and a line starting with leading whitespace MUST preserve its hard break from a preceding full-width URL.
        val relWrapAfterEq = persona.spacepro.state.TerminalSnapshot(
            cols = 24,
            rows = 10,
            lines = listOf(
                "x".repeat(24),
                "/file/12345678901?token=",
                "REL_WRAP_SECRET",
            ),
            isLive = true,
        )
        val relWrapCopied = persona.spacepro.state.SpatialTerminalFormatter.copyableText(relWrapAfterEq)
        assertFalse("Relative wrapped value after '=' must be redacted: $relWrapCopied", relWrapCopied.contains("REL_WRAP_SECRET"))
        assertTrue("Leading full-width non-URL row must keep its hard break: $relWrapCopied", relWrapCopied.startsWith("x".repeat(24) + "\n"))

        val spacedNextUrl = persona.spacepro.state.TerminalSnapshot(
            cols = 24,
            rows = 10,
            lines = listOf(
                "docs https://a.test/path",
                " https://example.test/x?",
                "token=SPACED_SECRET",
            ),
            isLive = true,
        )
        val spacedCopied = persona.spacepro.state.SpatialTerminalFormatter.copyableText(spacedNextUrl)
        assertFalse("Wrapped URL after spaced row must be redacted: $spacedCopied", spacedCopied.contains("SPACED_SECRET"))
        assertTrue("Leading URL row must keep newline before space-prefixed URL row: $spacedCopied", spacedCopied.startsWith("docs https://a.test/path\n"))

        // P1-1(R30): Adjacent URLs across a 24-col boundary redact BOTH credentials.
        val adjUrls = persona.spacepro.state.TerminalSnapshot(
            cols = 24,
            rows = 10,
            lines = listOf(
                "https://a.test?sig=X&n=1",
                "/file?token=SECOND_ADJ",
            ),
            isLive = true,
        )
        val adjCopied = persona.spacepro.state.SpatialTerminalFormatter.copyableText(adjUrls)
        assertFalse("First credential must be redacted: $adjCopied", adjCopied.contains("sig=X"))
        assertFalse("Second adjacent URL credential must be redacted: $adjCopied", adjCopied.contains("SECOND_ADJ"))

        // P1-2(R30): Second wrapped URL starting on an intermediate row with whitespace redacts BOTH credentials.
        val midRowUrl = persona.spacepro.state.TerminalSnapshot(
            cols = 24,
            rows = 10,
            lines = listOf(
                "https://demo.test?token=",
                "FIRST https://demo.test?",
                "token=SECOND_MID",
            ),
            isLive = true,
        )
        val midCopied = persona.spacepro.state.SpatialTerminalFormatter.copyableText(midRowUrl)
        assertFalse("First wrapped credential must be redacted: $midCopied", midCopied.contains("FIRST"))
        assertFalse("Second wrapped credential on intermediate row must be redacted: $midCopied", midCopied.contains("SECOND_MID"))

        // P1-3(R30): Relative URL wrapping immediately before `?` redacts query credential.
        val relBeforeQuery = persona.spacepro.state.TerminalSnapshot(
            cols = 24,
            rows = 10,
            lines = listOf(
                "/file/123456789012345678",
                "?token=REL_BEFORE_Q",
            ),
            isLive = true,
        )
        val relQCopied = persona.spacepro.state.SpatialTerminalFormatter.copyableText(relBeforeQuery)
        assertFalse("Relative URL wrapped before '?' must be redacted: $relQCopied", relQCopied.contains("REL_BEFORE_Q"))

        // P1-4(R30): projectRows() padded to 88 cols still redacts syntactic `?token=\nVALUE` wrap.
        val projectedWrap = persona.spacepro.state.SpatialTerminalFormatter.projectRows(
            persona.core.terminal.TerminalGrid.rows("https://demo.test?token=\nPROJ_WRAP_SECRET"),
            isLive = false,
            controlState = SpatialTerminalControlState.Unsupported,
        )
        val projCopied = persona.spacepro.state.SpatialTerminalFormatter.copyableText(projectedWrap)
        assertFalse("projectRows wrapped credential must be redacted: $projCopied", projCopied.contains("PROJ_WRAP_SECRET"))

        // P2-5(R30): Demo 4 KiB UTF-8 suffix cap redacts URL credentials BEFORE dropping prefix!
        val overKey = SessionKey("m-sm", "demo:over-4k-cred")
        demoCoord.setTerminalViewport(overKey, TerminalPanelRole.Inspector, TerminalSize(88, 26), expectedHubGen = 1L)
        assertTrue(
            demoCoord.sendTerminalKeys(
                overKey,
                listOf("enter"),
                "https://demo.test?token=OVER_4K_SECRET " + "z".repeat(4089),
                expectedHubGen = 1L,
            ),
        )
        val overCopied = persona.spacepro.state.SpatialTerminalFormatter.copyableText(demoState.value.terminalSnapshots[overKey])
        assertFalse("Demo 4 KiB truncation must not leak credential prefix suffix: $overCopied", overCopied.contains("OVER_4K_SECRET"))

        // P2-6(R30): 23-cell ASCII row at 24 cols MUST preserve hard break and trailing `DONE`!
        val shortRowHardBreak = persona.spacepro.state.TerminalSnapshot(
            cols = 24,
            rows = 10,
            lines = listOf(
                "https://demo.test?sig=X",
                "DONE",
            ),
            isLive = true,
        )
        val shortCopied = persona.spacepro.state.SpatialTerminalFormatter.copyableText(shortRowHardBreak)
        assertFalse("sig=X must be redacted: $shortCopied", shortCopied.contains("sig=X"))
        assertTrue("23-cell ASCII row must preserve DONE on next line: $shortCopied", shortCopied.endsWith("\nDONE"))

        // R31 P1: Nested URL query value wrapped immediately after `=` redacts trailing credential.
        val nestedUrlWrap = persona.spacepro.state.TerminalSnapshot(
            cols = 28,
            rows = 10,
            lines = listOf(
                "https://a.test?token=A&next=",
                "https://b.test&sig=NESTED_S",
            ),
            isLive = true,
        )
        val nestedCopied = persona.spacepro.state.SpatialTerminalFormatter.copyableText(nestedUrlWrap)
        assertFalse("Nested wrapped URL credential must be redacted: $nestedCopied", nestedCopied.contains("NESTED_S"))

        // R31 P2: VS16 emoji grapheme cluster (`⚠️`) at row start triggers cols-1 wrap detection!
        val vs16Wrap = persona.spacepro.state.TerminalSnapshot(
            cols = 24,
            rows = 10,
            lines = listOf(
                "https://demo.test?k=123",
                "⚠️&token=VS16_SECRET",
            ),
            isLive = true,
        )
        val vs16Copied = persona.spacepro.state.SpatialTerminalFormatter.copyableText(vs16Wrap)
        assertFalse("VS16-emoji wrapped credential must be redacted: $vs16Copied", vs16Copied.contains("VS16_SECRET"))

        // R31 P2: Non-URL hard breaks (`&&`, `? for help`, `& background`) stay preserved!
        val shellBreaks = persona.spacepro.state.TerminalSnapshot(
            cols = 40,
            rows = 10,
            lines = listOf("cd /tmp", "&& ./deploy.sh", "Run tests", "? for help", "foo=bar", "& background"),
            isLive = true,
        )
        assertEquals(
            "cd /tmp\n&& ./deploy.sh\nRun tests\n? for help\nfoo=bar\n& background",
            persona.spacepro.state.SpatialTerminalFormatter.copyableText(shellBreaks),
        )

        // R31 P2: Intermediate wrapped row preserves single space without injecting spurious newline.
        val midNoSpuriousNl = persona.spacepro.state.TerminalSnapshot(
            cols = 24,
            rows = 10,
            lines = listOf("https://demo.test?a=1111", "2222 https://demo.test?b", "=3333"),
            isLive = true,
        )
        val midNoNlCopied = persona.spacepro.state.SpatialTerminalFormatter.copyableText(midNoSpuriousNl)
        assertFalse("Intermediate wrapped row must not inject spurious newline: $midNoNlCopied", midNoNlCopied.contains("\n"))

        // P2-04(R28): 500 ordinary full-width 88-col rows stay preserved line-for-line in O(n).
        val manyFull = persona.spacepro.state.TerminalSnapshot(
            cols = 88,
            rows = 26,
            lines = List(500) { "r${it.toString().padStart(3, '0')}-" + "z".repeat(83) },
            isLive = true,
        )
        val manyCopied = persona.spacepro.state.SpatialTerminalFormatter.copyableText(manyFull)
        assertEquals(500, manyCopied.split('\n').size)
        termScope.cancel()
    }
}
