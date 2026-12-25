package persona.spacepro

import android.net.Uri
import android.net.http.SslCertificate
import android.net.http.SslError
import android.webkit.TestWebKitStubs
import android.webkit.WebResourceRequest
import android.webkit.WebView
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.annotation.Config
import persona.core.contracts.Machine
import persona.core.contracts.api.ConnectionState
import persona.spacepro.state.RemoteScreenCredentials
import persona.spacepro.state.RemoteScreenTargets
import persona.spacepro.state.SpatialAppController
import persona.spacepro.state.WorkspaceMode
import persona.spacepro.ui.LoopbackLockedPreviewWebViewClient

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [35], application = android.app.Application::class)
class SpaceProWave46WebViewPolicyTest {

    private fun fakeRequest(
        url: String,
        mainFrame: Boolean = true,
        method: String = "GET",
    ): WebResourceRequest = object : WebResourceRequest {
        override fun getUrl(): Uri = Uri.parse(url)
        override fun isForMainFrame(): Boolean = mainFrame
        override fun isRedirect(): Boolean = false
        override fun hasGesture(): Boolean = false
        override fun getMethod(): String = method
        override fun getRequestHeaders(): MutableMap<String, String> = mutableMapOf()
    }

    private fun fakeError(code: Int, desc: String): TestWebKitStubs.StubWebResourceError =
        TestWebKitStubs.StubWebResourceError(code, desc)

    @Test
    fun webViewClientEnforcesLoopbackContainmentAndSubresourceTlsIsolation() {
        val context = RuntimeEnvironment.getApplication()
        val reportedErrors = mutableListOf<Pair<Long, String?>>()
        var navCalls = 0
        val webView = WebView(context)
        val client = LoopbackLockedPreviewWebViewClient(
            previewToken = 42L,
            expectedLocalPortProvider = { 45173 },
            isDemoProvider = { false },
            demoBaseUrlProvider = { null },
            onNavChanged = { _, _ -> navCalls += 1 },
            onError = { token, detail -> reportedErrors += token to detail },
        )

        // 1. shouldOverrideUrlLoading allows ONLY bound IPv4 127.0.0.1:<localPort> (P1-11(R18)) and blocks
        //    unowned loopback aliases (`localhost`, `[::1]`) as well as external/wrong-port URLs.
        assertFalse(client.shouldOverrideUrlLoading(webView, fakeRequest("http://127.0.0.1:45173/dashboard")))
        assertTrue(client.shouldOverrideUrlLoading(webView, fakeRequest("http://localhost:45173/dashboard")))
        assertTrue(client.shouldOverrideUrlLoading(webView, fakeRequest("http://[::1]:45173/dashboard")))
        assertTrue(client.shouldOverrideUrlLoading(webView, fakeRequest("https://evil.example/phish")))
        assertTrue(client.shouldOverrideUrlLoading(webView, fakeRequest("http://127.0.0.1:9999/other")))

        // 2. shouldInterceptRequest blocks external main-frame POSTs, file:// subresources, AND ANY
        //    non-bound loopback / wrong-port / port-zero subresources & subframes (`P1-04(R19)`, `P2-08(R19)`),
        //    while letting expected bound IPv4 loopback (`127.0.0.1:45173`) and safe external HTTPS subresources pass!
        val blockedPost = client.shouldInterceptRequest(
            webView,
            fakeRequest("https://evil.example/submit", mainFrame = true, method = "POST"),
        )
        assertNotNull(blockedPost)
        assertEquals(403, blockedPost!!.statusCode)

        val blockedFile = client.shouldInterceptRequest(
            webView,
            fakeRequest("file:///etc/hosts", mainFrame = false),
        )
        assertNotNull(blockedFile)
        assertEquals(403, blockedFile!!.statusCode)

        for (blockedSub in listOf(
            "http://localhost:45173/api/secret",
            "http://[::1]:45173/api/secret",
            "http://127.0.0.1:9999/other-service",
            "http://127.0.0.2:45173/other-loopback",
            "http://0.0.0.0:45173/unspecified",
            "http://sub.localhost:45173/subdomain",
            "http://localhost.:45173/dot",
            "http://[::ffff:127.0.0.1]:45173/v4mapped",
            "http://127.1:45173/short-ipv4",
            "http://2130706433:45173/int-ipv4",
            "http://127.0.0.1:0/port-zero",
            "https://cdn.example.org:0/bad-port.css",
        )) {
            val intercepted = client.shouldInterceptRequest(
                webView,
                fakeRequest(blockedSub, mainFrame = false),
            )
            assertNotNull("P1-04/P2-08(R19): Subresource $blockedSub must be blocked with 403", intercepted)
            assertEquals(403, intercepted!!.statusCode)
            assertTrue(
                "P1-04/P2-08(R19): Subframe navigation to $blockedSub must be overridden/blocked",
                client.shouldOverrideUrlLoading(webView, fakeRequest(blockedSub, mainFrame = false)),
            )
        }

        assertNull(
            client.shouldInterceptRequest(
                webView,
                fakeRequest("http://127.0.0.1:45173/api/data", mainFrame = true, method = "POST"),
            ),
        )
        assertNull(
            client.shouldInterceptRequest(
                webView,
                fakeRequest("http://127.0.0.1:45173/assets/app.js", mainFrame = false),
            ),
        )
        assertNull(
            client.shouldInterceptRequest(
                webView,
                fakeRequest("https://cdn.example.org/app.css", mainFrame = false),
            ),
        )

        // 3. Committed-URL boundary catches off-origin URLs (including unowned localhost) in
        //    onPageStarted / doUpdateVisitedHistory / onPageFinished.
        client.onPageStarted(webView, "http://127.0.0.1:45173/", null)
        assertTrue(reportedErrors.isEmpty())
        client.onPageStarted(webView, "https://evil.example/redirected", null)
        assertEquals(listOf(42L to null), reportedErrors)
        assertEquals("about:blank", webView.url)

        reportedErrors.clear()
        client.doUpdateVisitedHistory(webView, "http://127.0.0.1:9999/hijack", false)
        assertEquals(listOf(42L to null), reportedErrors)

        reportedErrors.clear()
        client.onPageFinished(webView, "http://127.0.0.1:45173/ready")
        assertTrue(reportedErrors.isEmpty())
        assertEquals(1, navCalls)

        // 4. onReceivedError ignores subresource errors, attributes main-frame errors to immutable previewToken,
        //    and redacts URL-bearing / credential-bearing WebView error descriptions (`P2-06(R19)`)!
        client.onReceivedError(webView, fakeRequest("https://cdn.example.org/x.png", mainFrame = false), fakeError(-2, "subresource"))
        assertTrue(reportedErrors.isEmpty())
        client.onReceivedError(
            webView,
            fakeRequest("http://127.0.0.1:45173/", mainFrame = true),
            fakeError(-6, "ERR_CONNECTION_REFUSED loading http://127.0.0.1:45173/auth?token=supersecret123"),
        )
        assertEquals(1, reportedErrors.size)
        assertEquals(42L, reportedErrors.single().first)
        val sanitizedErr = reportedErrors.single().second.orEmpty()
        assertFalse("P2-06(R19): WebView error must redact credential URLs", sanitizedErr.contains("supersecret123"))
        assertFalse("P2-06(R19): WebView error must redact raw loopback URLs", sanitizedErr.contains("127.0.0.1:45173"))
        assertTrue("Safe error code prefix preserved", sanitizedErr.contains("ERR_CONNECTION_REFUSED"))

        // 5. onReceivedSslError ALWAYS cancels handler; ignores external AND same-port loopback subresource
        // TLS failures (different host OR different path), while failing closed ONLY when the TLS failure
        // targets the tracked main-frame HTTPS loopback document URL (P2-06, P2-08)!
        reportedErrors.clear()
        client.trackMainFrameNavigation("http://127.0.0.1:45173/")
        webView.loadUrl("http://127.0.0.1:45173/")
        @Suppress("DEPRECATION")
        val cert = SslCertificate("CN=test", "CN=test", "2026-01-01", "2027-01-01")
        val handler = TestWebKitStubs.RecordingSslErrorHandler()
        client.onReceivedSslError(
            webView,
            handler,
            SslError(SslError.SSL_UNTRUSTED, cert, "https://bad-cert-cdn.example/font.woff2"),
        )
        assertEquals(1, handler.cancelCount)
        assertEquals(0, handler.proceedCount)
        assertTrue("External subresource SSL error must not destroy main HTTP preview", reportedErrors.isEmpty())

        client.trackMainFrameNavigation("https://127.0.0.1:45173/")
        webView.loadUrl("https://127.0.0.1:45173/")
        // P2-06: Same-port different-host loopback subresource must cancel handler without destroying valid preview!
        client.onReceivedSslError(
            webView,
            handler,
            SslError(SslError.SSL_UNTRUSTED, cert, "https://localhost:45173/font.woff2"),
        )
        assertEquals(2, handler.cancelCount)
        assertEquals(0, handler.proceedCount)
        assertTrue("P2-06: Same-port different-host loopback subresource SSL error must not be fatal", reportedErrors.isEmpty())

        // P2-06: Same-port same-host different-path loopback subresource must cancel handler without destroying valid preview!
        client.onReceivedSslError(
            webView,
            handler,
            SslError(SslError.SSL_UNTRUSTED, cert, "https://127.0.0.1:45173/assets/font.woff2"),
        )
        assertEquals(3, handler.cancelCount)
        assertEquals(0, handler.proceedCount)
        assertTrue("P2-06: Same-port different-path loopback subresource SSL error must not be fatal", reportedErrors.isEmpty())

        // Main HTTPS loopback document SSL error MUST fail closed!
        client.onReceivedSslError(
            webView,
            handler,
            SslError(SslError.SSL_UNTRUSTED, cert, "https://127.0.0.1:45173/"),
        )
        assertEquals(4, handler.cancelCount)
        assertEquals(0, handler.proceedCount)
        assertEquals("Main HTTPS loopback SSL error must fail closed", listOf(42L to null), reportedErrors)

        // 6. P2-09: Subframe navigation (`isForMainFrame = false`) MUST NOT overwrite tracked main-frame URL!
        reportedErrors.clear()
        client.trackMainFrameNavigation("https://127.0.0.1:45173/")
        webView.loadUrl("https://127.0.0.1:45173/")
        assertFalse(
            client.shouldOverrideUrlLoading(
                webView,
                fakeRequest("https://127.0.0.1:45173/frame", mainFrame = false),
            ),
        )
        // Certificate error on the subframe `/frame` must cancel handler WITHOUT destroying valid parent preview!
        client.onReceivedSslError(
            webView,
            handler,
            SslError(SslError.SSL_UNTRUSTED, cert, "https://127.0.0.1:45173/frame"),
        )
        assertEquals(5, handler.cancelCount)
        assertTrue("P2-09: Subframe SSL error must NOT destroy valid parent preview", reportedErrors.isEmpty())
        // Genuine parent main-document SSL error MUST still be recognized as fatal!
        client.onReceivedSslError(
            webView,
            handler,
            SslError(SslError.SSL_UNTRUSTED, cert, "https://127.0.0.1:45173/"),
        )
        assertEquals(6, handler.cancelCount)
        assertEquals(listOf(42L to null), reportedErrors)
    }

    @Test
    fun webViewIsolationPartitionsMultiProfilePerTargetAndPairingWithSafeUnsupportedFallback() {
        val context = RuntimeEnvironment.getApplication()
        val assignedProfiles = mutableListOf<String>()
        val deletedProfiles = mutableListOf<String>()
        val existingProfiles = mutableListOf(
            "Default",
            "spacepro-preview-g1-t1-crashedorphan111",
            "other-feature-profile",
        )
        var multiSupported = true
        var failSetProfile = false
        persona.spacepro.ui.SpatialPortPreviewWebViewIsolation.backendForTest =
            object : persona.spacepro.ui.SpatialPortPreviewWebViewIsolation.Backend {
                override fun isMultiProfileSupported(): Boolean = multiSupported
                override fun setProfile(webView: WebView, profileName: String) {
                    if (failSetProfile) throw IllegalStateException("profile allocation failed")
                    assignedProfiles += profileName
                    existingProfiles += profileName
                }
                override fun deleteProfile(profileName: String) {
                    deletedProfiles += profileName
                    existingProfiles.remove(profileName)
                }
                override fun listProfileNames(): List<String> = existingProfiles.toList()
            }
        try {
            // 1. MULTI_PROFILE supported + P1-04(R20): Distinct targets, distinct pairings, AND identical
            //    (hubGeneration, previewToken) after a simulated process restart receive unique
            //    process-independent UUID-suffixed profiles; stale orphaned `spacepro-preview-*` profiles
            //    are swept best-effort while non-preview profiles (`Default`, `other-feature-profile`) stay untouched!
            val allocA = persona.spacepro.state.SpatialActivePortPreview(
                previewToken = 1L,
                machineId = "m-a",
                machineName = "A",
                remotePort = 5173,
            )
            val allocRestartSameCounters = persona.spacepro.state.SpatialActivePortPreview(
                previewToken = 1L,
                machineId = "m-b",
                machineName = "B",
                remotePort = 5173,
            )
            assertTrue(
                "P1-04(R20): Fresh preview allocations after restart must have distinct UUID allocation IDs",
                allocA.isolationProfileId != allocRestartSameCounters.isolationProfileId,
            )
            val wvA = WebView(context)
            val isoA = persona.spacepro.ui.SpatialPortPreviewWebViewIsolation.configurePreviewWebView(
                webView = wvA,
                hubGeneration = 10L,
                previewToken = 1L,
                allocationId = allocA.isolationProfileId,
                isDemo = false,
            )
            assertTrue(isoA.isolatedProfileActive)
            assertFalse(isoA.liveBlockedUnsupported)
            assertTrue(wvA.settings.domStorageEnabled)
            assertTrue(
                "P1-04(R20): Orphaned spacepro-preview-* profile from prior crash must be swept best-effort",
                "spacepro-preview-g1-t1-crashedorphan111" in deletedProfiles,
            )
            assertFalse("Non-preview Default profile must never be deleted", "Default" in deletedProfiles)
            assertFalse("Unrelated profile must never be deleted", "other-feature-profile" in deletedProfiles)

            val wvRestart = WebView(context)
            val isoRestart = persona.spacepro.ui.SpatialPortPreviewWebViewIsolation.configurePreviewWebView(
                webView = wvRestart,
                hubGeneration = 10L,
                previewToken = 1L,
                allocationId = allocRestartSameCounters.isolationProfileId,
                isDemo = false,
            )
            val wvPairing2 = WebView(context)
            val isoPairing2 = persona.spacepro.ui.SpatialPortPreviewWebViewIsolation.configurePreviewWebView(
                webView = wvPairing2,
                hubGeneration = 11L,
                previewToken = 1L,
                allocationId = persona.spacepro.state.SpatialActivePortPreview(
                    previewToken = 1L,
                    machineId = "m-c",
                    machineName = "C",
                    remotePort = 5173,
                ).isolationProfileId,
                isDemo = false,
            )
            assertEquals(
                "P1-04(R20): Every allocation (including identical hubGen/token after restart) must get a unique profile",
                3,
                assignedProfiles.toSet().size,
            )
            assertTrue(assignedProfiles.all { it.startsWith(persona.spacepro.ui.SpatialPortPreviewWebViewIsolation.PROFILE_PREFIX) })
            persona.spacepro.ui.SpatialPortPreviewWebViewIsolation.releasePreviewIsolation(isoA)
            persona.spacepro.ui.SpatialPortPreviewWebViewIsolation.releasePreviewIsolation(isoRestart)
            persona.spacepro.ui.SpatialPortPreviewWebViewIsolation.releasePreviewIsolation(isoPairing2)
            assertTrue(assignedProfiles.all { it in deletedProfiles })

            // 2. P1-03(R20): When MULTI_PROFILE is unavailable (or setProfile throws), live previews MUST
            //    fail closed (`liveBlockedUnsupported = true`, `isolatedProfileActive = false`) WITHOUT
            //    loading in default profile or touching default-profile cookies/storage!
            //    Self-contained synthetic Demo HTML (`isDemo = true`) runs with `domStorageEnabled = false`.
            val deletedCountBeforeUnsupported = deletedProfiles.size
            multiSupported = false
            val wvLiveUnsupported = WebView(context).apply { settings.domStorageEnabled = true }
            val isoLiveUnsupported = persona.spacepro.ui.SpatialPortPreviewWebViewIsolation.configurePreviewWebView(
                webView = wvLiveUnsupported,
                hubGeneration = 12L,
                previewToken = 3L,
                allocationId = "alloc-unsup-live",
                isDemo = false,
            )
            assertFalse(isoLiveUnsupported.isolatedProfileActive)
            assertNull(isoLiveUnsupported.profileName)
            assertTrue("P1-03(R20): Live preview without MULTI_PROFILE must fail closed as unsupported", isoLiveUnsupported.liveBlockedUnsupported)
            assertFalse(wvLiveUnsupported.settings.domStorageEnabled)
            persona.spacepro.ui.SpatialPortPreviewWebViewIsolation.releasePreviewIsolation(isoLiveUnsupported)
            assertEquals(deletedCountBeforeUnsupported, deletedProfiles.size)

            val wvDemoUnsupported = WebView(context).apply { settings.domStorageEnabled = true }
            val isoDemoUnsupported = persona.spacepro.ui.SpatialPortPreviewWebViewIsolation.configurePreviewWebView(
                webView = wvDemoUnsupported,
                hubGeneration = 12L,
                previewToken = 4L,
                allocationId = "alloc-unsup-demo",
                isDemo = true,
            )
            assertFalse(isoDemoUnsupported.isolatedProfileActive)
            assertFalse("Self-contained synthetic Demo HTML does not require live multi-profile", isoDemoUnsupported.liveBlockedUnsupported)
            assertFalse(wvDemoUnsupported.settings.domStorageEnabled)

            // Also fail closed for live preview when MULTI_PROFILE is advertised but setProfile throws!
            multiSupported = true
            failSetProfile = true
            val wvSetProfileFail = WebView(context).apply { settings.domStorageEnabled = true }
            val isoSetProfileFail = persona.spacepro.ui.SpatialPortPreviewWebViewIsolation.configurePreviewWebView(
                webView = wvSetProfileFail,
                hubGeneration = 13L,
                previewToken = 5L,
                allocationId = "alloc-throw",
                isDemo = false,
            )
            assertFalse(isoSetProfileFail.isolatedProfileActive)
            assertTrue("P1-03(R20): setProfile failure must fail closed as liveBlockedUnsupported", isoSetProfileFail.liveBlockedUnsupported)
            assertFalse(wvSetProfileFail.settings.domStorageEnabled)
        } finally {
            persona.spacepro.ui.SpatialPortPreviewWebViewIsolation.backendForTest = null
        }
    }

    @Test
    fun remoteScreenIntentFallbackRejectsKnownPendingComputerWhilePreservingColdStartFallback() {
        val context = RuntimeEnvironment.getApplication()
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.Unconfined)
        val controller = SpatialAppController(scope)
        val runtime = controller.runtimeForTest()
        try {
            val mPending = Machine(
                id = "m-pend-intent",
                name = "Pending Intent Box",
                kind = "link",
                online = true,
                hostname = "pending.local",
                os = "darwin",
                trust = "pending",
            )
            controller.setLiveStateForTest(90L) { st ->
                st.copy(
                    workspaceMode = WorkspaceMode.Live("https://hub.example.test", "hub-r8", ConnectionState.Online),
                    machines = listOf(mPending),
                    remoteScreenCredentials = RemoteScreenCredentials(hubUrl = "https://hub.example.test", bearerToken = "tok"),
                )
            }
            // P1-01: Explicit Remote Screen intent targeting a known pending machine must be rejected
            // before fallback launch and must NEVER record a pending launch or resolve a target!
            controller.companionWindowsCoordinatorForTest().handleOpenRemoteScreenIntent(
                context = context,
                requestedMachineId = "m-pend-intent",
            )
            assertTrue(controller.state.value.remoteScreenTargets.isEmpty())
            assertNull(RemoteScreenTargets.resolve(controller.state.value, "m-pend-intent"))
            val pendingLaunchRecorded = synchronized(runtime.hubStorageLock) {
                runtime.pendingRemoteScreenLaunches.containsKey("m-pend-intent")
            }
            assertFalse("P1-01: Known pending machine must not record a fallback Remote Screen launch", pendingLaunchRecorded)

            // P2-05: Demo activation initializes computerPairing & portPreview hubGeneration to actual hubGen
            // so first-use Review / Preview auto-scroll rememberSaveable keys never reset on first open!
            controller.enterDemo(context)
            val demoGen = synchronized(runtime.hubStorageLock) { runtime.lifecycleGen }
            assertTrue(demoGen > 0L)
            assertEquals("P2-05: Demo activation must initialize computerPairing.hubGeneration", demoGen, controller.state.value.computerPairing.hubGeneration)
            assertEquals("P2-05: Demo activation must initialize portPreview.hubGeneration", demoGen, controller.state.value.portPreview.hubGeneration)
        } finally {
            scope.cancel()
        }
    }
}
