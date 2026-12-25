package persona.spacepro

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.spacepro.remote.ScreenPageScripts
import persona.spacepro.remote.ScreenPhase
import persona.spacepro.state.ClipboardPrepareResult
import persona.spacepro.state.RemoteScreenClipboardNote
import persona.spacepro.state.RemoteScreenClipboardSanitizer
import persona.spacepro.state.RemoteScreenDiagnosticsFormat
import persona.spacepro.state.RemoteScreenDisplayInfo
import persona.spacepro.state.RemoteScreenEvalIdentity
import persona.spacepro.state.RemoteScreenEvalOutcome
import persona.spacepro.state.RemoteScreenEvalReducer
import persona.spacepro.state.RemoteScreenEvalSnapshot
import persona.spacepro.state.RemoteScreenTransportSecurity
import persona.spacepro.state.RemoteScreenTransportSecurityResolver
import persona.spacepro.state.RemoteScreenViewportPolicy
import persona.spacepro.state.RemoteScreenViewportState
import persona.spacepro.state.SanitizedRemoteClipboard
import persona.spacepro.ui.RemoteScreenZoom
import kotlin.math.abs
import kotlin.random.Random

class SpaceProWave48RemoteScreenV2Test {

    @Test
    fun zoomPolicyExtendsTo300PercentWithFiniteClamping() {
        assertEquals(1.0f, RemoteScreenZoom.MIN)
        assertEquals(3.0f, RemoteScreenZoom.MAX)
        assertEquals(0.25f, RemoteScreenZoom.STEP)
        assertEquals(listOf(1.0f, 1.25f, 1.5f, 2.0f, 3.0f), RemoteScreenViewportPolicy.ZOOM_PRESETS_V2)

        assertEquals(1.0f, RemoteScreenViewportPolicy.clampZoom(Float.NaN))
        assertEquals(1.0f, RemoteScreenViewportPolicy.clampZoom(Float.NEGATIVE_INFINITY))
        assertEquals(1.0f, RemoteScreenViewportPolicy.clampZoom(Float.POSITIVE_INFINITY))
        assertEquals(1.0f, RemoteScreenViewportPolicy.clampZoom(0.2f))
        assertEquals(3.0f, RemoteScreenViewportPolicy.clampZoom(9.0f))

        var z = RemoteScreenViewportPolicy.MIN_ZOOM
        repeat(20) { z = RemoteScreenViewportPolicy.zoomIn(z) }
        assertEquals(3.0f, z)
        repeat(20) { z = RemoteScreenViewportPolicy.zoomOut(z) }
        assertEquals(1.0f, z)
    }

    @Test
    fun panBoundsPinchAndViewportResizeStayCenteredWithoutEdgeGaps() {
        val unzoomed = RemoteScreenViewportState(viewportWidthPx = 1000f, viewportHeightPx = 600f)
            .applyPanDelta(200f, -150f)
            .setPanMode(true)
        assertEquals(0f, unzoomed.panX)
        assertEquals(0f, unzoomed.panY)
        assertFalse(unzoomed.panModeEnabled)

        val zoomed = unzoomed.setZoom(2.0f).setPanMode(true).applyPanDelta(999f, -999f)
        assertEquals(500f, zoomed.panX)
        assertEquals(-300f, zoomed.panY)
        assertTrue(zoomed.panModeEnabled)

        val badPinch = zoomed.applyPinch(Float.NaN, Float.POSITIVE_INFINITY, -50f)
        assertEquals(2.0f, badPinch.zoom)
        assertEquals(500f, badPinch.panX)
        assertEquals(-300f, badPinch.panY)

        val zeroPinch = zoomed.applyPinch(0f, 0f, 0f)
        assertEquals(2.0f, zeroPinch.zoom)

        val shrunk = zoomed.setViewportSize(400f, 200f)
        assertEquals(200f, shrunk.panX)
        assertEquals(-100f, shrunk.panY)

        val backToOne = zoomed.applyPinch(0.1f, 50f, 50f)
        assertEquals(1.0f, backToOne.zoom)
        assertEquals(0f, backToOne.panX)
        assertEquals(0f, backToOne.panY)
        assertFalse(backToOne.panModeEnabled)
    }

    @Test
    fun displaySwitcherIsHonestForLivePromotesPrimaryAndResetsPan() {
        val liveDisplays = RemoteScreenViewportPolicy.displaysForTarget(demoMode = false, machineName = "Studio")
        assertEquals(1, liveDisplays.size)
        assertEquals(RemoteScreenViewportPolicy.DEFAULT_PRIMARY_DISPLAY_ID, liveDisplays.first().id)
        assertTrue(liveDisplays.first().isPrimary)

        val demoDisplays = RemoteScreenViewportPolicy.displaysForTarget(demoMode = true, machineName = "Studio")
        assertEquals(2, demoDisplays.size)
        assertTrue(demoDisplays.first().isPrimary)
        assertFalse(demoDisplays.last().isPrimary)

        val zoomed = RemoteScreenViewportState(viewportWidthPx = 1000f, viewportHeightPx = 600f)
            .withDisplays(demoDisplays)
            .setZoom(2.0f)
            .applyPanDelta(120f, 80f)
            .withClipboardNote(RemoteScreenClipboardNote.HandedOff)

        val unchanged = zoomed.selectDisplay("does-not-exist")
        assertEquals(zoomed.selectedDisplayId, unchanged.selectedDisplayId)
        assertEquals(120f, unchanged.panX)

        val switched = zoomed.selectDisplay(RemoteScreenViewportPolicy.DEMO_SECONDARY_DISPLAY_ID)
        assertEquals(RemoteScreenViewportPolicy.DEMO_SECONDARY_DISPLAY_ID, switched.selectedDisplayId)
        assertEquals(0f, switched.panX)
        assertEquals(0f, switched.panY)
        assertNull(switched.clipboardNote)

        val removed = switched
            .applyPanDelta(50f, 50f)
            .withClipboardNote(RemoteScreenClipboardNote.HandedOff)
            .withDisplays(liveDisplays)
        assertEquals(RemoteScreenViewportPolicy.DEFAULT_PRIMARY_DISPLAY_ID, removed.selectedDisplayId)
        assertEquals(0f, removed.panX)
        assertEquals(0f, removed.panY)
        assertNull(removed.clipboardNote)

        // Duplicate/no-primary input promotes first retained display to primary (P2 #1 invariant).
        val normalized = RemoteScreenViewportPolicy.normalizeDisplays(
            listOf(
                RemoteScreenDisplayInfo(id = "   ", label = "Blank"),
                RemoteScreenDisplayInfo(id = "d1", label = "", widthPx = -10, heightPx = 720, isPrimary = false),
                RemoteScreenDisplayInfo(id = "d1", label = "Dup", isPrimary = true),
            ),
        )
        assertEquals(1, normalized.size)
        assertEquals("d1", normalized.first().id)
        assertEquals("d1", normalized.first().label)
        assertEquals(0, normalized.first().widthPx)
        assertEquals(720, normalized.first().heightPx)
        assertTrue("Expected promoted primary display", normalized.first().isPrimary)
    }

    @Test
    fun clipboardSanitizerRejectsControlsOversizeAndRedactsStandalonePairingCreds() {
        assertEquals(ClipboardPrepareResult.Rejected(RemoteScreenClipboardNote.Empty), RemoteScreenClipboardSanitizer.prepare(null))
        assertEquals(ClipboardPrepareResult.Rejected(RemoteScreenClipboardNote.Empty), RemoteScreenClipboardSanitizer.prepare(""))
        assertEquals(ClipboardPrepareResult.Rejected(RemoteScreenClipboardNote.Empty), RemoteScreenClipboardSanitizer.prepare("   "))

        // Reject LF, CRLF, TAB, NUL, and DEL so clipboard text cannot submit commands or change focus.
        assertEquals(ClipboardPrepareResult.Rejected(RemoteScreenClipboardNote.ContainsControlChars), RemoteScreenClipboardSanitizer.prepare("ls\n"))
        assertEquals(ClipboardPrepareResult.Rejected(RemoteScreenClipboardNote.ContainsControlChars), RemoteScreenClipboardSanitizer.prepare("a\r\nb"))
        assertEquals(ClipboardPrepareResult.Rejected(RemoteScreenClipboardNote.ContainsControlChars), RemoteScreenClipboardSanitizer.prepare("a\tb"))
        assertEquals(ClipboardPrepareResult.Rejected(RemoteScreenClipboardNote.ContainsControlChars), RemoteScreenClipboardSanitizer.prepare("\n\t"))
        assertEquals(ClipboardPrepareResult.Rejected(RemoteScreenClipboardNote.ContainsControlChars), RemoteScreenClipboardSanitizer.prepare("ok\u0000x"))
        assertEquals(ClipboardPrepareResult.Rejected(RemoteScreenClipboardNote.ContainsControlChars), RemoteScreenClipboardSanitizer.prepare("ok\u007f"))
        assertEquals(ClipboardPrepareResult.Rejected(RemoteScreenClipboardNote.ContainsControlChars), RemoteScreenClipboardSanitizer.prepare("a\u0085b"))
        assertEquals(ClipboardPrepareResult.Rejected(RemoteScreenClipboardNote.ContainsControlChars), RemoteScreenClipboardSanitizer.prepare("a\u009bb"))
        assertEquals(ClipboardPrepareResult.Rejected(RemoteScreenClipboardNote.ContainsControlChars), RemoteScreenClipboardSanitizer.prepare("a\u2028b"))
        assertEquals(ClipboardPrepareResult.Rejected(RemoteScreenClipboardNote.ContainsControlChars), RemoteScreenClipboardSanitizer.prepare("a\u2029b"))

        // Oversized input rejected before regex/truncation so secrets across boundaries never leak.
        assertEquals(
            ClipboardPrepareResult.Rejected(RemoteScreenClipboardNote.TooLarge),
            RemoteScreenClipboardSanitizer.prepare("a".repeat(20), maxSendChars = 10, maxAcquireChars = 15),
        )

        // Single-line JSON pairing API response containing BOTH standalone JSON credential and pair_url.
        val syntheticHex = "0123456789abcdef0123456789abcdef"
        val syntheticPair = "jp_$syntheticHex"
        val pairingJson = """{"token":"$syntheticPair","pair_url":"persona://pair?url=https://hub.example.test&token=$syntheticPair"}"""
        val redactedPairResult = RemoteScreenClipboardSanitizer.prepare(pairingJson) as ClipboardPrepareResult.Ready
        assertTrue(redactedPairResult.payload.redacted)
        assertFalse("Standalone JSON credential must not survive", redactedPairResult.payload.text.contains(syntheticPair))
        assertFalse("Hex value must not survive", redactedPairResult.payload.text.contains(syntheticHex))

        // Nested JSON-encoded string, object-valued field, and numeric credential field.
        val nestedJson = """{"payload":"{\"token\":\"$syntheticPair\",\"secret\":{\"k\":\"nestedVal\"},\"password\":123456}"}"""
        val nestedResult = RemoteScreenClipboardSanitizer.prepare(nestedJson) as ClipboardPrepareResult.Ready
        assertTrue(nestedResult.payload.redacted)
        assertFalse(nestedResult.payload.text.contains(syntheticPair))
        assertFalse(nestedResult.payload.text.contains("nestedVal"))
        assertFalse(nestedResult.payload.text.contains("123456"))

        // Double-quoted KV credential and short Basic header value.
        val quotedKv = RemoteScreenClipboardSanitizer.prepare("""api_key="DEMO_QUOTED_99" Basic abc""") as ClipboardPrepareResult.Ready
        assertTrue(quotedKv.payload.redacted)
        assertFalse(quotedKv.payload.text.contains("DEMO_QUOTED_99"))
        assertFalse(quotedKv.payload.text.contains("Basic abc"))

        // Escaped KV inside a decoded JSON string value + multi-value Cookie/Set-Cookie headers.
        val embeddedKvJson = """{"note":"api_key=\"ESCAPED_KV_555\" Cookie: a=1; session=SECRET_COOKIE_77; theme=dark"}"""
        val embeddedKvResult = RemoteScreenClipboardSanitizer.prepare(embeddedKvJson) as ClipboardPrepareResult.Ready
        assertTrue(embeddedKvResult.payload.redacted)
        assertFalse(embeddedKvResult.payload.text.contains("ESCAPED_KV_555"))
        assertFalse(embeddedKvResult.payload.text.contains("SECRET_COOKIE_77"))

        // Top-level JSON string primitive with escaped KV credentials.
        val topLevelJsonString = "\"api_key=\\\"TOP_ESCAPED_777\\\"\""
        val topLevelResult = RemoteScreenClipboardSanitizer.prepare(topLevelJsonString) as ClipboardPrepareResult.Ready
        assertTrue(topLevelResult.payload.redacted)
        assertFalse(topLevelResult.payload.text.contains("TOP_ESCAPED_777"))

        val setCookie = RemoteScreenClipboardSanitizer.prepare("Set-Cookie: sid=COOKIE_VAL_88; HttpOnly; Secure") as ClipboardPrepareResult.Ready
        assertTrue(setCookie.payload.redacted)
        assertFalse(setCookie.payload.text.contains("COOKIE_VAL_88"))

        // Bare standalone temporary pairing token (no JSON wrapper, no URL).
        val barePairResult = RemoteScreenClipboardSanitizer.prepare("code $syntheticPair ready") as ClipboardPrepareResult.Ready
        assertTrue(barePairResult.payload.redacted)
        assertFalse(barePairResult.payload.text.contains(syntheticPair))

        // Key-value field credential & Auth header.
        val kvResult = RemoteScreenClipboardSanitizer.prepare("api_key=DEMO_SAMPLE_KEY_987654") as ClipboardPrepareResult.Ready
        assertTrue(kvResult.payload.redacted)
        assertFalse(kvResult.payload.text.contains("DEMO_SAMPLE_KEY_987654"))

        // UTF-16 surrogate pair boundary preservation.
        val emojiTail = "a".repeat(9) + "\uD83D\uDE00"
        val capped = RemoteScreenClipboardSanitizer.prepare(emojiTail, maxSendChars = 10, maxAcquireChars = 50) as ClipboardPrepareResult.Ready
        assertTrue(capped.payload.truncated)
        assertEquals(9, capped.payload.text.length)
        assertFalse(Character.isHighSurrogate(capped.payload.text.last()))

        val plain = RemoteScreenClipboardSanitizer.prepare("hello world") as ClipboardPrepareResult.Ready
        assertEquals(RemoteScreenClipboardNote.HandedOff, RemoteScreenClipboardSanitizer.noteFor(plain.payload, ScreenPageScripts.KeysResult.Sent))
        assertEquals(RemoteScreenClipboardNote.HandedOffRedacted, RemoteScreenClipboardSanitizer.noteFor(redactedPairResult.payload, ScreenPageScripts.KeysResult.Sent))
        assertEquals(RemoteScreenClipboardNote.HandedOffTruncated, RemoteScreenClipboardSanitizer.noteFor(capped.payload, ScreenPageScripts.KeysResult.Sent))
        assertEquals(
            RemoteScreenClipboardNote.HandedOffRedactedAndTruncated,
            RemoteScreenClipboardSanitizer.noteFor(redactedPairResult.payload.copy(truncated = true), ScreenPageScripts.KeysResult.Sent),
        )
        assertEquals(RemoteScreenClipboardNote.HubTooOld, RemoteScreenClipboardSanitizer.noteFor(plain.payload, ScreenPageScripts.KeysResult.Missing))
        assertEquals(RemoteScreenClipboardNote.NotReady, RemoteScreenClipboardSanitizer.noteFor(plain.payload, ScreenPageScripts.KeysResult.NotReady))
    }

    @Test
    fun transportSecurityAndDiagnosticsFormattingAreHonest() {
        assertEquals(
            RemoteScreenTransportSecurity.LoopbackHttp,
            RemoteScreenTransportSecurityResolver.resolve("http://localhost:18660", null, systemTrusted = true, verificationPhase = "Verified"),
        )
        assertEquals(
            RemoteScreenTransportSecurity.Verifying,
            RemoteScreenTransportSecurityResolver.resolve("https://hub.example.test", "pin-abc", systemTrusted = false, verificationPhase = "Checking"),
        )
        assertEquals(
            RemoteScreenTransportSecurity.Failed,
            RemoteScreenTransportSecurityResolver.resolve("https://hub.example.test", "pin-abc", systemTrusted = false, verificationPhase = "Failed"),
        )
        assertEquals(
            RemoteScreenTransportSecurity.VerifiedPin,
            RemoteScreenTransportSecurityResolver.resolve("https://hub.example.test", "pin-abc", systemTrusted = false, verificationPhase = "Verified"),
        )
        assertEquals(
            RemoteScreenTransportSecurity.Unknown,
            RemoteScreenTransportSecurityResolver.resolve("https://hub.example.test", null, systemTrusted = true, verificationPhase = "Verified", httpsLoadSucceeded = false),
        )
        assertEquals(
            RemoteScreenTransportSecurity.VerifiedSystemCa,
            RemoteScreenTransportSecurityResolver.resolve("https://hub.example.test", null, systemTrusted = true, verificationPhase = "Verified", httpsLoadSucceeded = true),
        )
        assertEquals(
            RemoteScreenTransportSecurity.Unknown,
            RemoteScreenTransportSecurityResolver.resolve("https://hub.example.test", null, systemTrusted = true, verificationPhase = "Verified", httpsLoadSucceeded = true, mainFrameError = true),
        )
        assertEquals(
            RemoteScreenTransportSecurity.VerifiedPin,
            RemoteScreenTransportSecurityResolver.resolve("https://hub.example.test", "pin-abc", systemTrusted = true, verificationPhase = "Verified", httpsLoadSucceeded = true, sslPinOverride = true),
        )
        assertEquals(
            RemoteScreenTransportSecurity.Failed,
            RemoteScreenTransportSecurityResolver.resolve("https://hub.example.test", null, systemTrusted = true, verificationPhase = "Verified", httpsLoadSucceeded = true, sslFailed = true),
        )
        assertEquals(
            RemoteScreenTransportSecurity.Unknown,
            RemoteScreenTransportSecurityResolver.resolve("https://hub.example.test", "pin-abc", systemTrusted = false, verificationPhase = null),
        )

        assertEquals("100%", RemoteScreenDiagnosticsFormat.zoomPercent(Float.NaN))
        assertEquals("300%", RemoteScreenDiagnosticsFormat.zoomPercent(5.0f))
        assertEquals("(0, 0)", RemoteScreenDiagnosticsFormat.panOffset(-0.0f, Float.NaN))
        assertEquals("(12, -8)", RemoteScreenDiagnosticsFormat.panOffset(12.4f, -7.6f))
        assertNull(RemoteScreenDiagnosticsFormat.viewportSize(0f, 720f))
        assertNull(RemoteScreenDiagnosticsFormat.viewportSize(Float.NaN, 720f))
        assertEquals("1280×720", RemoteScreenDiagnosticsFormat.viewportSize(1280f, 720f))
        assertNull(RemoteScreenDiagnosticsFormat.bridgeRttMs(null))
        assertNull(RemoteScreenDiagnosticsFormat.bridgeRttMs(-1L))
        assertEquals("18 ms", RemoteScreenDiagnosticsFormat.bridgeRttMs(18L))

        val probe = ScreenPageScripts.probeBridge()
        assertTrue(probe.contains("window.personaScreen"))
        assertTrue(probe.contains(ScreenPageScripts.OK))
        assertTrue(probe.contains(ScreenPageScripts.LOADING))
    }

    @Test
    fun evalReducerFencesStaleIdentityAndInvalidResponses() {
        val id1 = RemoteScreenEvalIdentity(1L, "mac-1", routeEpoch = 1L, reloadNonce = 0, attachedWindowId = 10L, webViewToken = 100L)
        val snap = RemoteScreenEvalSnapshot(
            identity = id1,
            phase = ScreenPhase.Live,
            viewOnly = false,
            demoMode = false,
            draftText = "hello",
            draftEditNonce = 3,
        )
        val prep = SanitizedRemoteClipboard("clip", truncated = false, redacted = false)

        // Exact JSON "\"ok\"" RTT requirement enforced across ALL 4 reducer paths, including preserving an existing RTT.
        val seededRttSnap = snap.copy(viewport = snap.viewport.recordBridgeRtt(37L, live = true))
        listOf("ok", " \"ok\" ", "\"missing\"", "\"loading\"", null).forEach { nonExact ->
            assertEquals(37L, RemoteScreenEvalReducer.apply(seededRttSnap, RemoteScreenEvalOutcome.BridgeProbe(id1, nonExact, 42L)).viewport.lastBridgeRttMs)
            assertEquals(37L, RemoteScreenEvalReducer.apply(seededRttSnap, RemoteScreenEvalOutcome.Typed(id1, 3, "hello", nonExact, 42L)).viewport.lastBridgeRttMs)
            assertEquals(37L, RemoteScreenEvalReducer.apply(seededRttSnap, RemoteScreenEvalOutcome.Chord(id1, nonExact, 42L)).viewport.lastBridgeRttMs)
            assertEquals(37L, RemoteScreenEvalReducer.apply(seededRttSnap, RemoteScreenEvalOutcome.Clipboard(id1, prep, nonExact, 42L)).viewport.lastBridgeRttMs)
        }
        val okProbe = RemoteScreenEvalReducer.apply(snap, RemoteScreenEvalOutcome.BridgeProbe(id1, "\"ok\"", 19L))
        assertEquals(19L, okProbe.viewport.lastBridgeRttMs)
        assertEquals(23L, RemoteScreenEvalReducer.apply(snap, RemoteScreenEvalOutcome.Chord(id1, "\"ok\"", 23L)).viewport.lastBridgeRttMs)
        val okClip = RemoteScreenEvalReducer.apply(snap, RemoteScreenEvalOutcome.Clipboard(id1, prep, "\"ok\"", 29L))
        assertEquals(29L, okClip.viewport.lastBridgeRttMs)
        assertEquals(RemoteScreenClipboardNote.HandedOff, okClip.viewport.clipboardNote)

        // Newer draft edited after dispatch must be preserved even when the sent callback returns exact "\"ok\"".
        val editedSnap = snap.copy(draftText = "hello newer", draftEditNonce = 4)
        val afterEditedTyped = RemoteScreenEvalReducer.apply(editedSnap, RemoteScreenEvalOutcome.Typed(id1, 3, "hello", "\"ok\"", 12L))
        assertEquals("hello newer", afterEditedTyped.draftText)
        assertEquals(12L, afterEditedTyped.viewport.lastBridgeRttMs)

        // Demo mode blocks all live eval callbacks.
        val demoSnap = snap.copy(demoMode = true)
        assertEquals(demoSnap, RemoteScreenEvalReducer.apply(demoSnap, RemoteScreenEvalOutcome.Typed(id1, 3, "hello", "\"ok\"", 10L)))
        assertEquals(demoSnap, RemoteScreenEvalReducer.apply(demoSnap, RemoteScreenEvalOutcome.Chord(id1, "\"ok\"", 10L)))
        assertEquals(demoSnap, RemoteScreenEvalReducer.apply(demoSnap, RemoteScreenEvalOutcome.Clipboard(id1, prep, "\"ok\"", 10L)))
        assertEquals(demoSnap, RemoteScreenEvalReducer.apply(demoSnap, RemoteScreenEvalOutcome.BridgeProbe(id1, "\"ok\"", 10L)))

        // Attachment ID, WebView token, or synchronous reload invalidation (webViewToken = 0) rejects late callbacks.
        val invalidated = snap.copy(identity = id1.copy(webViewToken = 0L))
        assertEquals(invalidated, RemoteScreenEvalReducer.apply(invalidated, RemoteScreenEvalOutcome.Typed(id1, 3, "hello", "\"ok\"", 10L)))
        assertEquals(invalidated, RemoteScreenEvalReducer.apply(invalidated, RemoteScreenEvalOutcome.Clipboard(id1, prep, "\"ok\"", 10L)))

        val reattached = snap.copy(identity = id1.copy(attachedWindowId = 11L))
        val staleAttach = RemoteScreenEvalReducer.apply(reattached, RemoteScreenEvalOutcome.Clipboard(id1, prep, "\"ok\"", 10L))
        assertNull(staleAttach.viewport.clipboardNote)
        assertNull(staleAttach.viewport.lastBridgeRttMs)

        val replacedWebView = snap.copy(identity = id1.copy(webViewToken = 101L))
        val staleDraftClear = RemoteScreenEvalReducer.apply(replacedWebView, RemoteScreenEvalOutcome.Typed(id1, 3, "hello", "\"ok\"", 10L))
        assertEquals("hello", staleDraftClear.draftText)
        assertNull(staleDraftClear.viewport.lastBridgeRttMs)

        // Revoked control (viewOnly, Closed, optionalToolsEnabled = false, or true->false->true epoch bump)
        // rejects late clipboard completions.
        val toolsDisabled = snap.copy(optionalToolsEnabled = false)
        assertEquals(toolsDisabled, RemoteScreenEvalReducer.apply(toolsDisabled, RemoteScreenEvalOutcome.Clipboard(id1, prep, "\"ok\"", 10L)))
        val toolsReenabled = snap.copy(optionalToolsEnabled = true, clipboardEpoch = 1L)
        assertEquals(
            toolsReenabled,
            RemoteScreenEvalReducer.apply(
                toolsReenabled,
                RemoteScreenEvalOutcome.Clipboard(id1, prep, "\"ok\"", 10L, capturedClipboardEpoch = 0L),
            ),
        )
        assertNull(
            snap.viewport.withClipboardNote(RemoteScreenClipboardNote.HandedOff)
                .clearTelemetryAndFeedbackForPhase(ScreenPhase.Live, viewOnly = false, demoMode = false, optionalToolsEnabled = false)
                .clipboardNote,
        )
        val revokedViewOnly = snap.copy(viewOnly = true)
        assertEquals(revokedViewOnly, RemoteScreenEvalReducer.apply(revokedViewOnly, RemoteScreenEvalOutcome.Typed(id1, 3, "hello", "\"ok\"", 10L)))
        assertEquals(revokedViewOnly, RemoteScreenEvalReducer.apply(revokedViewOnly, RemoteScreenEvalOutcome.Chord(id1, "\"ok\"", 10L)))
        assertEquals(revokedViewOnly, RemoteScreenEvalReducer.apply(revokedViewOnly, RemoteScreenEvalOutcome.Clipboard(id1, prep, "\"ok\"", 10L)))
        val closed = snap.copy(phase = ScreenPhase.Closed)
        assertEquals(closed, RemoteScreenEvalReducer.apply(closed, RemoteScreenEvalOutcome.Typed(id1, 3, "hello", "\"ok\"", 10L)))
        assertEquals(closed, RemoteScreenEvalReducer.apply(closed, RemoteScreenEvalOutcome.Chord(id1, "\"ok\"", 10L)))
        assertEquals(closed, RemoteScreenEvalReducer.apply(closed, RemoteScreenEvalOutcome.Clipboard(id1, prep, "\"ok\"", 10L)))
    }

    @Test
    fun asyncEvalLifecyclePropertyInvariantsHoldOver400SeededSteps() {
        val rng = Random(48_9001L)
        val phases = ScreenPhase.entries
        val results = arrayOf("\"ok\"", "ok", " \"ok\" ", "\"missing\"", "\"loading\"", null)
        val prep = SanitizedRemoteClipboard("sample", truncated = false, redacted = false)
        var state = RemoteScreenEvalSnapshot(
            identity = RemoteScreenEvalIdentity(1L, "m1", routeEpoch = 1L, reloadNonce = 0, attachedWindowId = 1L, webViewToken = 1L),
            phase = ScreenPhase.Live,
            viewOnly = false,
            demoMode = false,
            draftText = "draft-0",
            draftEditNonce = 0,
        )
        val inFlight = mutableListOf<RemoteScreenEvalOutcome>()

        repeat(400) { step ->
            when (rng.nextInt(14)) {
                0 -> inFlight += RemoteScreenEvalOutcome.Typed(state.identity, state.draftEditNonce, state.draftText, results[rng.nextInt(results.size)], rng.nextLong(0L, 500L))
                1 -> inFlight += RemoteScreenEvalOutcome.Chord(state.identity, results[rng.nextInt(results.size)], rng.nextLong(0L, 500L))
                2 -> inFlight += RemoteScreenEvalOutcome.Clipboard(state.identity, prep, results[rng.nextInt(results.size)], rng.nextLong(0L, 500L))
                3 -> inFlight += RemoteScreenEvalOutcome.BridgeProbe(state.identity, results[rng.nextInt(results.size)], rng.nextLong(0L, 500L))
                4 -> state = state.copy(draftText = "draft-$step", draftEditNonce = state.draftEditNonce + 1)
                5 -> state = state.copy(identity = state.identity.copy(attachedWindowId = (state.identity.attachedWindowId ?: 0L) + 1L, webViewToken = state.identity.webViewToken + 1L))
                6 -> state = state.copy(identity = state.identity.copy(reloadNonce = state.identity.reloadNonce + 1, webViewToken = state.identity.webViewToken + 1L))
                7 -> state = state.copy(identity = state.identity.copy(routeEpoch = state.identity.routeEpoch + 1L, webViewToken = state.identity.webViewToken + 1L))
                8 -> state = state.copy(identity = state.identity.copy(hubGeneration = (state.identity.hubGeneration ?: 0L) + 1L, webViewToken = state.identity.webViewToken + 1L))
                9 -> {
                    val nextPhase = phases[rng.nextInt(phases.size)]
                    state = state.copy(
                        phase = nextPhase,
                        viewport = state.viewport.clearTelemetryAndFeedbackForPhase(nextPhase, state.viewOnly, state.demoMode),
                    )
                }
                10 -> {
                    val nextViewOnly = rng.nextBoolean()
                    state = state.copy(
                        viewOnly = nextViewOnly,
                        viewport = state.viewport.clearTelemetryAndFeedbackForPhase(state.phase, nextViewOnly, state.demoMode),
                    )
                }
                11 -> {
                    val nextDemo = rng.nextBoolean()
                    state = state.copy(
                        demoMode = nextDemo,
                        viewport = state.viewport.clearTelemetryAndFeedbackForPhase(state.phase, state.viewOnly, nextDemo),
                    )
                }
                12 -> {
                    state = state.copy(
                        identity = state.identity.copy(reloadNonce = state.identity.reloadNonce + 1, webViewToken = 0L),
                        viewport = state.viewport.clearTelemetryAndFeedbackForPhase(ScreenPhase.Unknown, true, false),
                    )
                }
                else -> {
                    if (inFlight.isNotEmpty()) {
                        val idx = rng.nextInt(inFlight.size)
                        val outcome = inFlight.removeAt(idx)
                        val before = state
                        val after = RemoteScreenEvalReducer.apply(state, outcome)
                        val captured = when (outcome) {
                            is RemoteScreenEvalOutcome.Typed -> outcome.capturedIdentity
                            is RemoteScreenEvalOutcome.Chord -> outcome.capturedIdentity
                            is RemoteScreenEvalOutcome.Clipboard -> outcome.capturedIdentity
                            is RemoteScreenEvalOutcome.BridgeProbe -> outcome.capturedIdentity
                        }
                        if (!captured.matches(before.identity)) {
                            assertEquals("Step $step: stale callback mutated state!", before, after)
                        }
                        if (outcome is RemoteScreenEvalOutcome.Typed && !before.canSendKeys) {
                            assertEquals("Step $step: ineligible typed callback mutated state!", before, after)
                        }
                        if (outcome is RemoteScreenEvalOutcome.Typed &&
                            (before.draftEditNonce != outcome.capturedDraftNonce || before.draftText != outcome.sentText)
                        ) {
                            assertEquals("Step $step: typed callback clobbered newer draft!", before.draftText, after.draftText)
                        }
                        if (outcome is RemoteScreenEvalOutcome.Chord && !before.canSendKeys) {
                            assertEquals("Step $step: ineligible chord callback mutated state!", before, after)
                        }
                        if (outcome is RemoteScreenEvalOutcome.Clipboard && !before.canSendClipboard) {
                            assertEquals("Step $step: ineligible clipboard callback mutated state!", before, after)
                        }
                        if (outcome is RemoteScreenEvalOutcome.BridgeProbe && !before.isLiveTelemetryAllowed) {
                            assertEquals("Step $step: non-live probe mutated state!", before, after)
                        }
                        val rawOutcome = when (outcome) {
                            is RemoteScreenEvalOutcome.Typed -> outcome.rawResult
                            is RemoteScreenEvalOutcome.Chord -> outcome.rawResult
                            is RemoteScreenEvalOutcome.Clipboard -> outcome.rawResult
                            is RemoteScreenEvalOutcome.BridgeProbe -> outcome.rawResult
                        }
                        if (!ScreenPageScripts.isExactJsonOk(rawOutcome)) {
                            assertEquals("Step $step: non-exact ok outcome mutated RTT!", before.viewport.lastBridgeRttMs, after.viewport.lastBridgeRttMs)
                        }
                        state = after
                    }
                }
            }
            state.viewport.lastBridgeRttMs?.let { rtt ->
                assertTrue("Step $step: negative RTT", rtt >= 0L)
            }
            if (!state.isLiveTelemetryAllowed) {
                assertNull("Step $step: non-live state must not retain RTT", state.viewport.lastBridgeRttMs)
            }
            if (!state.canSendClipboard) {
                assertNull("Step $step: ineligible state must not retain clipboardNote", state.viewport.clipboardNote)
            }
        }
    }

    @Test
    fun viewportStateMachinePropertyInvariantsHoldOver300SeededSteps() {
        val rng = Random(48_41542L)
        val adversarialFloats = floatArrayOf(
            Float.NaN,
            Float.POSITIVE_INFINITY,
            Float.NEGATIVE_INFINITY,
            -500f,
            -0.0f,
            0f,
            0.5f,
            1.0f,
            1.75f,
            3.0f,
            12.5f,
            9999f,
        )
        val displayPools = listOf(
            emptyList(),
            listOf(RemoteScreenDisplayInfo("", "Bad")),
            RemoteScreenViewportPolicy.displaysForTarget(demoMode = false, machineName = "Live"),
            RemoteScreenViewportPolicy.displaysForTarget(demoMode = true, machineName = "Demo"),
            listOf(
                RemoteScreenDisplayInfo("d1", "One", 1920, 1080, isPrimary = false),
                RemoteScreenDisplayInfo("d2", "Two", 1280, 720, isPrimary = false),
                RemoteScreenDisplayInfo("d2", "Dup", 800, 600, isPrimary = true),
                RemoteScreenDisplayInfo("d3", "Three", -1, 0, isPrimary = false),
            ),
        )
        val displayIds = listOf("primary", "demo-secondary", "d1", "d2", "d3", "missing", "")
        var state = RemoteScreenViewportState()

        repeat(300) { step ->
            state = when (rng.nextInt(12)) {
                0 -> state.setZoom(adversarialFloats[rng.nextInt(adversarialFloats.size)])
                1 -> state.zoomIn()
                2 -> state.zoomOut()
                3 -> state.applyPinch(
                    zoomChange = adversarialFloats[rng.nextInt(adversarialFloats.size)],
                    panDeltaX = adversarialFloats[rng.nextInt(adversarialFloats.size)],
                    panDeltaY = adversarialFloats[rng.nextInt(adversarialFloats.size)],
                )
                4 -> state.applyPanDelta(
                    dx = adversarialFloats[rng.nextInt(adversarialFloats.size)],
                    dy = adversarialFloats[rng.nextInt(adversarialFloats.size)],
                )
                5 -> state.setPanMode(rng.nextBoolean())
                6 -> state.setViewportSize(
                    widthPx = adversarialFloats[rng.nextInt(adversarialFloats.size)],
                    heightPx = adversarialFloats[rng.nextInt(adversarialFloats.size)],
                )
                7 -> state.withDisplays(displayPools[rng.nextInt(displayPools.size)])
                8 -> state.selectDisplay(displayIds[rng.nextInt(displayIds.size)])
                9 -> state.recordBridgeRtt(
                    rttMs = when (rng.nextInt(4)) {
                        0 -> null
                        1 -> -5L
                        else -> rng.nextLong(0L, 5000L)
                    },
                    live = rng.nextBoolean(),
                )
                10 -> state.resetView()
                else -> state.clearForSessionChange()
            }

            assertTrue("Step $step: zoom non-finite or out of bounds: ${state.zoom}", state.zoom.isFinite() && state.zoom in 1.0f..3.0f)
            assertTrue("Step $step: width invalid: ${state.viewportWidthPx}", state.viewportWidthPx.isFinite() && state.viewportWidthPx >= 0f)
            assertTrue("Step $step: height invalid: ${state.viewportHeightPx}", state.viewportHeightPx.isFinite() && state.viewportHeightPx >= 0f)

            val maxX = RemoteScreenViewportPolicy.maxPanOffset(state.zoom, state.viewportWidthPx)
            val maxY = RemoteScreenViewportPolicy.maxPanOffset(state.zoom, state.viewportHeightPx)
            assertTrue("Step $step: panX out of bounds: ${state.panX} vs +/-$maxX", state.panX.isFinite() && abs(state.panX) <= maxX + 1e-4f)
            assertTrue("Step $step: panY out of bounds: ${state.panY} vs +/-$maxY", state.panY.isFinite() && abs(state.panY) <= maxY + 1e-4f)

            if (state.zoom <= RemoteScreenViewportPolicy.MIN_ZOOM) {
                assertEquals("Step $step: panX must be 0 at 1.0x", 0f, state.panX)
                assertEquals("Step $step: panY must be 0 at 1.0x", 0f, state.panY)
                assertFalse("Step $step: panMode must be false at 1.0x", state.panModeEnabled)
            }

            assertTrue("Step $step: displays must be non-empty", state.displays.isNotEmpty())
            assertTrue("Step $step: at least one primary display required", state.displays.any { it.isPrimary })
            assertEquals("Step $step: display IDs must be unique", state.displays.size, state.displays.map { it.id }.toSet().size)
            assertTrue("Step $step: display IDs must be non-blank", state.displays.all { it.id.isNotBlank() })
            assertTrue("Step $step: selectedDisplayId must exist", state.displays.any { it.id == state.selectedDisplayId })

            state.lastBridgeRttMs?.let { rtt ->
                assertTrue("Step $step: negative RTT $rtt", rtt >= 0L)
            }
        }
    }
}
