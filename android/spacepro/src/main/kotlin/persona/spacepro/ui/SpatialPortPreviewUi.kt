package persona.spacepro.ui

import android.annotation.SuppressLint
import android.content.ClipData
import android.content.ClipboardManager
import android.graphics.Bitmap
import android.net.http.SslError
import android.webkit.SslErrorHandler
import android.webkit.WebChromeClient
import android.webkit.WebResourceError
import android.webkit.WebResourceRequest
import android.webkit.WebResourceResponse
import android.webkit.WebSettings
import android.webkit.WebView
import android.webkit.WebViewClient
import androidx.webkit.ProfileStore
import androidx.webkit.WebViewCompat
import androidx.webkit.WebViewFeature
import java.io.ByteArrayInputStream
import java.util.UUID
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.defaultMinSize
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.lazy.LazyRow
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.BasicTextField
import androidx.compose.foundation.text.KeyboardActions
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.runtime.Composable
import androidx.compose.runtime.Immutable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.key
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableLongStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberUpdatedState
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.alpha
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.SolidColor
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.semantics.stateDescription
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.text.input.ImeAction
import androidx.compose.ui.text.input.KeyboardType
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.viewinterop.AndroidView
import com.pico.spatial.ui.design.Button
import com.pico.spatial.ui.design.ButtonDefaults
import com.pico.spatial.ui.design.LinearProgressIndicator
import com.pico.spatial.ui.design.PicoTheme
import com.pico.spatial.ui.design.Text
import kotlinx.coroutines.delay
import persona.core.contracts.ListeningPort
import persona.core.contracts.Machine
import persona.spacepro.R
import persona.spacepro.state.SpatialActivePortPreview
import persona.spacepro.state.SpatialDemoPreviewStrings
import persona.spacepro.state.SpatialPortPreviewErrorKind
import persona.spacepro.state.SpatialPortPreviewModel
import persona.spacepro.state.SpatialPortUiStatus
import persona.spacepro.state.SpatialUiState

/** Callbacks for Wave 46 Native Dev-Server Port Forwarding Preview inside the relaxed Machines workbench. */
@Immutable
data class PortPreviewCallbacks(
    val onOpenPort: (machineId: String, port: Int, path: String, secure: Boolean, listed: Boolean, title: String?, expectedConfigEpoch: Long) -> Unit =
        { _, _, _, _, _, _, _ -> },
    val onProbePort: (machineId: String, port: Int, expectedConfigEpoch: Long) -> Unit = { _, _, _ -> },
    val onUpdateCustomPort: (machineId: String, rawPort: String, expectedConfigEpoch: Long) -> Unit = { _, _, _ -> },
    val onUpdateCustomPath: (machineId: String, rawPath: String, expectedConfigEpoch: Long) -> Unit = { _, _, _ -> },
    val onSetCustomSecure: (machineId: String, secure: Boolean, expectedConfigEpoch: Long) -> Unit = { _, _, _ -> },
    val onProbeCustomPort: (machineId: String, expectedConfigEpoch: Long) -> Unit = { _, _ -> },
    val onOpenCustomPort: (machineId: String, expectedConfigEpoch: Long) -> Unit = { _, _ -> },
    val onReloadPreview: (expectedPreviewToken: Long) -> Unit = {},
    val onClosePreview: (expectedPreviewToken: Long) -> Unit = {},
    val onWebError: (previewToken: Long, detail: String?) -> Unit = { _, _ -> },
    val onIsolationUnsupported: (previewToken: Long) -> Unit = {},
)

/**
 * Spatial Dev-Server Preview Deck mounted at the top of [SpatialMachinesWorkbench] whenever
 * a forwarded loopback preview (or Demo preview) is active.
 */
@OptIn(ExperimentalLayoutApi::class)
@Composable
internal fun SpatialActivePortPreviewDeck(
    preview: SpatialActivePortPreview?,
    callbacks: PortPreviewCallbacks,
    hubGeneration: Long = 0L,
    modifier: Modifier = Modifier,
) {
    if (preview == null) return
    val palette = LocalSpatialPalette.current
    val context = LocalContext.current
    val confirmHaptic = rememberSpatialConfirmHaptic()
    var canGoBack by remember(preview.previewToken) { mutableStateOf(false) }
    var loadProgress by remember(preview.previewToken, preview.reloadNonce) { mutableIntStateOf(0) }
    var webViewRef by remember(preview.previewToken) { mutableStateOf<WebView?>(null) }
    var copied by remember(preview.previewToken) { mutableStateOf(false) }

    LaunchedEffect(copied) {
        if (copied) {
            delay(1_800L)
            copied = false
        }
    }

    val statusColor = when {
        preview.errorKind != null -> palette.dangerAccent
        preview.loading -> palette.workingDot
        else -> palette.positiveText
    }
    val demoStrings = SpatialDemoPreviewStrings(
        badge = stringResource(R.string.spacepro_ports_demo_badge),
        descriptionFmt = stringResource(R.string.spacepro_ports_demo_desc_fmt),
        statusOk = stringResource(R.string.spacepro_ports_demo_status_ok),
        hmrReady = stringResource(R.string.spacepro_ports_demo_hmr_ready),
        defaultTitleFmt = stringResource(R.string.spacepro_ports_preview_title_fmt),
    )

    Column(
        modifier = modifier
            .fillMaxWidth()
            .readingSurface(fill = palette.cardSurface)
            .padding(horizontal = SpatialTokens.PanelPaddingHorizontal, vertical = SpatialTokens.PanelPaddingVertical),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
    ) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
        ) {
            StatusDot(color = statusColor, size = SpatialTokens.StatusDotSize)
            Column(modifier = Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(SpatialTokens.MicroGap)) {
                Text(
                    text = preview.title?.takeIf(String::isNotBlank)
                        ?: stringResource(R.string.spacepro_ports_preview_title_fmt, preview.remotePort),
                    style = spatialSubtitleStyle(),
                    color = PicoTheme.colorScheme.labelPrimary,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
                Text(
                    text = "${preview.machineName} · ${preview.displayUrl}",
                    style = spatialMetaStyle().copy(fontFamily = FontFamily.Monospace),
                    color = PicoTheme.colorScheme.labelSecondary,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
            }
        }

        FlowRow(
            modifier = Modifier.fillMaxWidth(),
            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
            verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
        ) {
            if (canGoBack) {
                Button(
                    onClick = { webViewRef?.goBack() },
                    size = ButtonDefaults.Regular,
                    modifier = Modifier.spatialCompactHitTarget(),
                    colors = ButtonDefaults.buttonColors(
                        containerColor = palette.controlFill,
                        contentColor = palette.primaryInk,
                    ),
                ) {
                    Text(
                        text = stringResource(R.string.spacepro_web_back),
                        style = spatialMetaStyle(),
                        color = palette.primaryInk,
                        maxLines = 1,
                    )
                }
            }
            Button(
                onClick = { callbacks.onReloadPreview(preview.previewToken) },
                size = ButtonDefaults.Regular,
                modifier = Modifier.spatialCompactHitTarget(),
                colors = ButtonDefaults.buttonColors(
                    containerColor = palette.controlFill,
                    contentColor = palette.primaryInk,
                ),
            ) {
                Text(
                    text = stringResource(R.string.spacepro_web_reload),
                    style = spatialMetaStyle(),
                    color = palette.primaryInk,
                    maxLines = 1,
                )
            }
            Button(
                onClick = {
                    context.getSystemService(ClipboardManager::class.java)
                        ?.setPrimaryClip(ClipData.newPlainText("dev-server-url", preview.displayUrl))
                    confirmHaptic()
                    copied = true
                },
                size = ButtonDefaults.Regular,
                modifier = Modifier.spatialCompactHitTarget(),
                colors = ButtonDefaults.buttonColors(
                    containerColor = palette.controlFill,
                    contentColor = palette.primaryInk,
                ),
            ) {
                Text(
                    text = stringResource(
                        if (copied) R.string.spacepro_ports_url_copied else R.string.spacepro_ports_copy_url,
                    ),
                    style = spatialMetaStyle(),
                    color = if (copied) palette.positiveText else palette.primaryInk,
                    maxLines = 1,
                )
            }
            Button(
                onClick = { callbacks.onClosePreview(preview.previewToken) },
                size = ButtonDefaults.Regular,
                modifier = Modifier.spatialCompactHitTarget(),
                colors = ButtonDefaults.buttonColors(
                    containerColor = palette.controlFill,
                    contentColor = palette.primaryInk,
                ),
            ) {
                Text(
                    text = stringResource(R.string.spacepro_close),
                    style = spatialMetaStyle(),
                    color = palette.primaryInk,
                    maxLines = 1,
                )
            }
        }

        if (loadProgress in 1..99 && preview.errorKind == null) {
            LinearProgressIndicator(
                progress = { loadProgress / 100f },
                modifier = Modifier
                    .fillMaxWidth()
                    .height(SpatialTokens.ProgressTrackHeight)
                    .clip(RoundedCornerShape(SpatialTokens.PillRadius)),
            )
        }

        val viewportHeight = if (preview.isDemoPreview && preview.errorKind == null) {
            SpatialTokens.PreviewViewportCompactHeight
        } else {
            SpatialTokens.PreviewViewportHeight
        }
        Box(
            modifier = Modifier
                .fillMaxWidth()
                .height(viewportHeight)
                .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                .background(palette.readingInset)
                .border(SpatialTokens.Hairline, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius)),
            contentAlignment = Alignment.Center,
        ) {
            when {
                preview.loading -> {
                    Text(
                        text = stringResource(R.string.spacepro_ports_opening_fmt, preview.remotePort),
                        style = spatialBodyStyle(),
                        color = palette.secondaryInk,
                    )
                }
                preview.errorKind != null -> {
                    Column(
                        modifier = Modifier.padding(SpatialTokens.WindowContentInset),
                        horizontalAlignment = Alignment.CenterHorizontally,
                        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                    ) {
                        Text(
                            text = portPreviewErrorText(preview.errorKind, preview.remotePort, preview.errorDetail),
                            style = spatialBodyStyle(),
                            color = palette.dangerAccent,
                        )
                        if (preview.errorKind != SpatialPortPreviewErrorKind.Unsupported) {
                            Button(
                                onClick = { callbacks.onReloadPreview(preview.previewToken) },
                                size = ButtonDefaults.Regular,
                                modifier = Modifier.spatialCompactHitTarget(),
                                colors = ButtonDefaults.buttonColors(
                                    containerColor = palette.accentFill,
                                    contentColor = palette.onAccent,
                                ),
                            ) {
                                Text(
                                    text = stringResource(R.string.spacepro_retry),
                                    style = spatialMetaStyle(),
                                    color = palette.onAccent,
                                    maxLines = 1,
                                )
                            }
                        }
                    }
                }
                preview.isDemoPreview -> {
                    val html = remember(
                        preview.machineName,
                        preview.remotePort,
                        preview.path,
                        preview.title,
                        palette.isDark,
                        demoStrings,
                    ) {
                        SpatialPortPreviewModel.buildDemoPreviewHtml(
                            machineName = preview.machineName,
                            port = preview.remotePort,
                            path = preview.path,
                            title = preview.title,
                            darkTheme = palette.isDark,
                            strings = demoStrings,
                        )
                    }
                    key(hubGeneration, preview.previewToken, preview.isolationProfileId) {
                        LoopbackLockedPreviewWebView(
                            hubGeneration = hubGeneration,
                            previewToken = preview.previewToken,
                            isolationProfileId = preview.isolationProfileId,
                            localUrl = null,
                            expectedLocalPort = null,
                            demoHtml = html,
                            demoBaseUrl = "http://localhost:${preview.remotePort}/",
                            reloadNonce = preview.reloadNonce,
                            onProgressChanged = { loadProgress = it },
                            onNavigationChanged = { view, back ->
                                webViewRef = view
                                canGoBack = back
                            },
                            onReleased = {
                                webViewRef = null
                                canGoBack = false
                                loadProgress = 0
                            },
                            onWebError = callbacks.onWebError,
                            onIsolationUnsupported = callbacks.onIsolationUnsupported,
                            modifier = Modifier.fillMaxSize(),
                        )
                    }
                }
                preview.localUrl != null && preview.localPort != null -> {
                    val liveIsolationSupported = remember(hubGeneration, preview.previewToken, preview.isolationProfileId) {
                        SpatialPortPreviewWebViewIsolation.isLiveMultiProfileSupported()
                    }
                    if (!liveIsolationSupported) {
                        LaunchedEffect(hubGeneration, preview.previewToken) {
                            callbacks.onIsolationUnsupported(preview.previewToken)
                        }
                        Text(
                            text = stringResource(R.string.spacepro_ports_err_unsupported),
                            style = spatialBodyStyle(),
                            color = palette.dangerAccent,
                            modifier = Modifier.padding(SpatialTokens.WindowContentInset),
                        )
                    } else {
                        key(hubGeneration, preview.previewToken, preview.isolationProfileId) {
                            LoopbackLockedPreviewWebView(
                                hubGeneration = hubGeneration,
                                previewToken = preview.previewToken,
                                isolationProfileId = preview.isolationProfileId,
                                localUrl = preview.localUrl,
                                expectedLocalPort = preview.localPort,
                                demoHtml = null,
                                demoBaseUrl = null,
                                reloadNonce = preview.reloadNonce,
                                onProgressChanged = { loadProgress = it },
                                onNavigationChanged = { view, back ->
                                    webViewRef = view
                                    canGoBack = back
                                },
                                onReleased = {
                                    webViewRef = null
                                    canGoBack = false
                                    loadProgress = 0
                                },
                                onWebError = callbacks.onWebError,
                                onIsolationUnsupported = callbacks.onIsolationUnsupported,
                                modifier = Modifier.fillMaxSize(),
                            )
                        }
                    }
                }
                else -> {
                    Text(
                        text = stringResource(R.string.spacepro_ports_err_failed),
                        style = spatialBodyStyle(),
                        color = palette.secondaryInk,
                    )
                }
            }
        }
    }
}

/**
 * Enforces strict WebView browsing-profile isolation across machines, ports, pairings, and app
 * restarts (`P1-05(R19)`, `P1-03(R20)`, `P1-04(R20)`):
 * - Every preview allocates a process-independent random identifier (`UUID`) in its profile name so
 *   a relaunched process can NEVER collide with a lingering profile from a crashed session.
 * - Live forwarded previews STRICTLY require Chromium multi-profile isolation (`WebViewFeature.MULTI_PROFILE`
 *   + `WebViewCompat.setProfile` succeeding). If unavailable, live content is NEVER loaded in the shared
 *   default profile, default-profile cookies/storage are NEVER touched, and the UI surfaces the localized
 *   unsupported-device state (`R.string.spacepro_ports_err_unsupported`).
 * - Best-effort orphan profile deletion on release / next open is kept strictly separate from the
 *   fresh-UUID uniqueness guarantee.
 */
internal object SpatialPortPreviewWebViewIsolation {
    internal const val PROFILE_PREFIX = "spacepro-preview-"

    internal data class AppliedIsolation(
        val profileName: String?,
        val isolatedProfileActive: Boolean,
        val liveBlockedUnsupported: Boolean = false,
    )

    internal interface Backend {
        fun isMultiProfileSupported(): Boolean
        fun setProfile(webView: WebView, profileName: String)
        fun deleteProfile(profileName: String)
        fun listProfileNames(): List<String> = emptyList()
    }

    internal val defaultBackend: Backend = object : Backend {
        override fun isMultiProfileSupported(): Boolean =
            runCatching { WebViewFeature.isFeatureSupported(WebViewFeature.MULTI_PROFILE) }.getOrDefault(false)

        override fun setProfile(webView: WebView, profileName: String) {
            WebViewCompat.setProfile(webView, profileName)
        }

        override fun deleteProfile(profileName: String) {
            val _ = runCatching { ProfileStore.getInstance().deleteProfile(profileName) }
        }

        override fun listProfileNames(): List<String> =
            runCatching { ProfileStore.getInstance().allProfileNames }.getOrDefault(emptyList())
    }

    @Volatile
    internal var backendForTest: Backend? = null

    private fun backend(): Backend = backendForTest ?: defaultBackend

    internal fun isLiveMultiProfileSupported(): Boolean = backend().isMultiProfileSupported()

    internal fun buildProfileName(
        hubGeneration: Long,
        previewToken: Long,
        allocationId: String = UUID.randomUUID().toString().replace("-", ""),
    ): String {
        val cleanId = allocationId.filter { it.isLetterOrDigit() }.ifEmpty {
            UUID.randomUUID().toString().replace("-", "")
        }
        return "${PROFILE_PREFIX}g${hubGeneration}-t${previewToken}-$cleanId"
    }

    /**
     * Best-effort cleanup of stale `"spacepro-preview-*"` profiles left behind by process termination;
     * strictly separate from the fresh-UUID uniqueness guarantee (`P1-04(R20)`).
     */
    internal fun sweepOrphanedProfilesBestEffort(keepProfileName: String? = null) {
        val activeBackend = backend()
        if (!activeBackend.isMultiProfileSupported()) return
        for (name in activeBackend.listProfileNames()) {
            if (name.startsWith(PROFILE_PREFIX) && name != keepProfileName) {
                activeBackend.deleteProfile(name)
            }
        }
    }

    internal fun configurePreviewWebView(
        webView: WebView,
        hubGeneration: Long,
        previewToken: Long,
        allocationId: String,
        isDemo: Boolean,
    ): AppliedIsolation {
        val activeBackend = backend()
        val profileName = buildProfileName(hubGeneration, previewToken, allocationId)
        if (activeBackend.isMultiProfileSupported()) {
            sweepOrphanedProfilesBestEffort(keepProfileName = profileName)
            val attached = runCatching {
                activeBackend.setProfile(webView, profileName)
                true
            }.getOrDefault(false)
            if (attached) {
                webView.settings.domStorageEnabled = true
                return AppliedIsolation(profileName = profileName, isolatedProfileActive = true)
            }
        }
        // P1-03(R20): NEVER load live forwarded content in the shared default profile and NEVER mutate
        // shared default-profile cookies/storage! Self-contained synthetic Demo HTML (zero network) runs
        // without persistent DOM storage; live previews fail closed to `Unsupported`.
        webView.settings.domStorageEnabled = false
        return AppliedIsolation(
            profileName = null,
            isolatedProfileActive = false,
            liveBlockedUnsupported = !isDemo,
        )
    }

    internal fun releasePreviewIsolation(applied: AppliedIsolation) {
        val activeBackend = backend()
        if (applied.isolatedProfileActive && applied.profileName != null) {
            activeBackend.deleteProfile(applied.profileName)
        }
    }
}

@SuppressLint("SetJavaScriptEnabled")
@Composable
private fun LoopbackLockedPreviewWebView(
    hubGeneration: Long,
    previewToken: Long,
    isolationProfileId: String,
    localUrl: String?,
    expectedLocalPort: Int?,
    demoHtml: String?,
    demoBaseUrl: String?,
    reloadNonce: Int,
    onProgressChanged: (Int) -> Unit,
    onNavigationChanged: (WebView, Boolean) -> Unit,
    onReleased: () -> Unit,
    onWebError: (Long, String?) -> Unit,
    onIsolationUnsupported: (Long) -> Unit,
    modifier: Modifier = Modifier,
) {
    val palette = LocalSpatialPalette.current
    val currentOnProgress by rememberUpdatedState(onProgressChanged)
    val currentOnNav by rememberUpdatedState(onNavigationChanged)
    val currentOnReleased by rememberUpdatedState(onReleased)
    val currentOnError by rememberUpdatedState(onWebError)
    val currentOnIsolationUnsupported by rememberUpdatedState(onIsolationUnsupported)
    val currentExpectedPort by rememberUpdatedState(expectedLocalPort)
    val currentIsDemo by rememberUpdatedState(demoHtml != null)
    val currentDemoBaseUrl by rememberUpdatedState(demoBaseUrl)
    // P1-R4-06, P1-03(R20) & P1-04(R20): Bound to a keyed WebView instance & process-independent
    // isolated profile per `(hubGeneration, previewToken, isolationProfileId)` so delayed callbacks or
    // browser storage can NEVER cross machines, ports, hub pairings, or process restarts!
    val immutableHubGen = hubGeneration
    val immutableToken = previewToken
    val immutableAllocationId = isolationProfileId
    val immutableIsDemo = demoHtml != null
    var appliedIsolation by remember(immutableHubGen, immutableToken, immutableAllocationId) {
        mutableStateOf(SpatialPortPreviewWebViewIsolation.AppliedIsolation(null, false))
    }
    val bgArgb = palette.webViewBackgroundArgb
    val loadKey = "$immutableHubGen::$immutableToken::$immutableAllocationId::$localUrl::${demoHtml?.hashCode() ?: 0}::$reloadNonce"

    LaunchedEffect(appliedIsolation.liveBlockedUnsupported, immutableHubGen, immutableToken) {
        if (appliedIsolation.liveBlockedUnsupported) {
            currentOnIsolationUnsupported(immutableToken)
        }
    }

    AndroidView(
        modifier = modifier,
        factory = { context ->
            SpatialVisibleWebView(context).apply {
                setBackgroundColor(bgArgb)
                settings.javaScriptEnabled = true
                settings.cacheMode = WebSettings.LOAD_NO_CACHE
                settings.allowFileAccess = false
                settings.allowContentAccess = false
                settings.setSupportMultipleWindows(false)
                settings.javaScriptCanOpenWindowsAutomatically = false
                @Suppress("DEPRECATION")
                settings.allowFileAccessFromFileURLs = false
                @Suppress("DEPRECATION")
                settings.allowUniversalAccessFromFileURLs = false
                appliedIsolation = SpatialPortPreviewWebViewIsolation.configurePreviewWebView(
                    webView = this,
                    hubGeneration = immutableHubGen,
                    previewToken = immutableToken,
                    allocationId = immutableAllocationId,
                    isDemo = immutableIsDemo,
                )
                webChromeClient = object : WebChromeClient() {
                    override fun onProgressChanged(view: WebView?, newProgress: Int) {
                        currentOnProgress(newProgress)
                    }
                }
                webViewClient = LoopbackLockedPreviewWebViewClient(
                    previewToken = immutableToken,
                    expectedLocalPortProvider = { currentExpectedPort },
                    isDemoProvider = { currentIsDemo },
                    demoBaseUrlProvider = { currentDemoBaseUrl },
                    initialMainFrameUrl = if (appliedIsolation.liveBlockedUnsupported) null else localUrl,
                    onNavChanged = { view, back -> currentOnNav(view, back) },
                    onError = { token, detail -> currentOnError(token, detail) },
                )
            }
        },
        update = { webView ->
            webView.setBackgroundColor(bgArgb)
            if (appliedIsolation.liveBlockedUnsupported) {
                return@AndroidView
            }
            if (webView.tag != loadKey) {
                webView.tag = loadKey
                when {
                    demoHtml != null -> {
                        (webView.webViewClient as? LoopbackLockedPreviewWebViewClient)?.trackMainFrameNavigation(null)
                        webView.loadDataWithBaseURL(
                            demoBaseUrl ?: "http://localhost/",
                            demoHtml,
                            "text/html",
                            "utf-8",
                            null,
                        )
                    }
                    localUrl != null &&
                        appliedIsolation.isolatedProfileActive &&
                        SpatialPortPreviewModel.isAllowedForwardedLoopbackUrl(localUrl, expectedLocalPort) -> {
                        (webView.webViewClient as? LoopbackLockedPreviewWebViewClient)?.trackMainFrameNavigation(localUrl)
                        webView.loadUrl(localUrl)
                    }
                }
            }
        },
        onRelease = { webView ->
            currentOnReleased()
            webView.stopLoading()
            webView.loadUrl("about:blank")
            webView.destroy()
            SpatialPortPreviewWebViewIsolation.releasePreviewIsolation(appliedIsolation)
        },
    )
}

internal class LoopbackLockedPreviewWebViewClient(
    private val previewToken: Long,
    private val expectedLocalPortProvider: () -> Int?,
    private val isDemoProvider: () -> Boolean,
    private val demoBaseUrlProvider: () -> String?,
    initialMainFrameUrl: String? = null,
    private val onNavChanged: (WebView, Boolean) -> Unit,
    private val onError: (Long, String?) -> Unit,
) : WebViewClient() {
    @Volatile
    private var trackedMainFrameUrl: String? = initialMainFrameUrl

    internal fun trackMainFrameNavigation(url: String?) {
        trackedMainFrameUrl = url?.takeIf { !it.isBlank() && !it.equals("about:blank", ignoreCase = true) }
    }

    private fun enforceCommittedBoundary(view: WebView, url: String?) {
        if (url.isNullOrBlank() || url.equals("about:blank", ignoreCase = true)) {
            trackedMainFrameUrl = null
            return
        }
        if (SpatialPortPreviewModel.shouldBlockPreviewWebRequest(
                url = url,
                expectedLocalPort = expectedLocalPortProvider(),
                isDemo = isDemoProvider(),
                demoBaseUrl = demoBaseUrlProvider(),
                isForMainFrame = true,
            )
        ) {
            trackedMainFrameUrl = null
            view.stopLoading()
            view.loadUrl("about:blank")
            onError(previewToken, null)
        } else {
            trackedMainFrameUrl = url
        }
    }

    // P2-09: Respect `request.isForMainFrame` and update main-document tracking EXCLUSIVELY on main-frame navigations!
    override fun shouldOverrideUrlLoading(view: WebView, request: WebResourceRequest): Boolean {
        val targetUrl = request.url?.toString()
        val blocked = SpatialPortPreviewModel.shouldBlockPreviewWebRequest(
            url = targetUrl,
            expectedLocalPort = expectedLocalPortProvider(),
            isDemo = isDemoProvider(),
            demoBaseUrl = demoBaseUrlProvider(),
            isForMainFrame = request.isForMainFrame,
        )
        if (!blocked && request.isForMainFrame) {
            trackMainFrameNavigation(targetUrl)
        }
        return blocked
    }

    // P1-03: Enforce loopback-only boundary on ALL main-frame request paths (including POST form
    // submissions and redirects where shouldOverrideUrlLoading is not invoked) plus file/content loads.
    override fun shouldInterceptRequest(
        view: WebView,
        request: WebResourceRequest,
    ): WebResourceResponse? {
        val blocked = SpatialPortPreviewModel.shouldBlockPreviewWebRequest(
            url = request.url?.toString(),
            expectedLocalPort = expectedLocalPortProvider(),
            isDemo = isDemoProvider(),
            demoBaseUrl = demoBaseUrlProvider(),
            isForMainFrame = request.isForMainFrame,
        )
        if (blocked) {
            return WebResourceResponse(
                "text/plain",
                "utf-8",
                403,
                "Forbidden",
                emptyMap(),
                ByteArrayInputStream(ByteArray(0)),
            )
        }
        return super.shouldInterceptRequest(view, request)
    }

    override fun onPageStarted(view: WebView, url: String?, favicon: Bitmap?) {
        super.onPageStarted(view, url, favicon)
        enforceCommittedBoundary(view, url)
    }

    override fun doUpdateVisitedHistory(view: WebView, url: String?, isReload: Boolean) {
        super.doUpdateVisitedHistory(view, url, isReload)
        enforceCommittedBoundary(view, url)
    }

    override fun onPageFinished(view: WebView, url: String?) {
        super.onPageFinished(view, url)
        enforceCommittedBoundary(view, url)
        onNavChanged(view, view.canGoBack())
    }

    override fun onReceivedError(
        view: WebView,
        request: WebResourceRequest,
        error: WebResourceError,
    ) {
        if (request.isForMainFrame) {
            onError(previewToken, SpatialPortPreviewModel.sanitizeWebErrorDetail(error.description?.toString()))
        }
    }

    // P2-06 & P2-08: Always reject invalid certificates fail-closed, while only destroying the
    // active preview when the TLS failure belongs to the tracked main-frame document URL (not a subresource).
    override fun onReceivedSslError(view: WebView, handler: SslErrorHandler, error: SslError) {
        handler.cancel()
        if (SpatialPortPreviewModel.isMainFrameSslError(
                errorUrl = error.url,
                pageUrl = view.url,
                expectedLocalPort = expectedLocalPortProvider(),
                trackedMainFrameUrl = trackedMainFrameUrl,
            )
        ) {
            onError(previewToken, null)
        }
    }
}

/**
 * Collapsible Dev-Server Ports section mounted inside each computer card in [SpatialMachinesWorkbench].
 */
@OptIn(ExperimentalLayoutApi::class)
@Composable
internal fun SpatialMachinePortsSection(
    machine: Machine,
    discoveredPorts: List<ListeningPort>,
    listedPorts: Map<Int, String?> = emptyMap(),
    expanded: Boolean,
    onToggleExpanded: () -> Unit,
    state: SpatialUiState,
    callbacks: PortPreviewCallbacks,
    discoveredPortsInteractive: Boolean = true,
    actionsEnabled: Boolean = true,
    modifier: Modifier = Modifier,
) {
    val palette = LocalSpatialPalette.current
    val mid = machine.id
    val expandedLabel = stringResource(
        if (expanded) R.string.spacepro_state_expanded else R.string.spacepro_state_collapsed,
    )
    val toggleLabel = if (discoveredPorts.isNotEmpty()) {
        stringResource(R.string.spacepro_ports_section_count_fmt, discoveredPorts.size)
    } else {
        stringResource(R.string.spacepro_ports_section_title)
    }

    Column(
        modifier = modifier.fillMaxWidth(),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
    ) {
        val previewEligible = SpatialPortPreviewModel.isMachineEligibleForPreview(machine)
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
        ) {
            Button(
                onClick = onToggleExpanded,
                enabled = actionsEnabled && previewEligible,
                size = ButtonDefaults.Regular,
                modifier = Modifier
                    .spatialCompactHitTarget()
                    .semantics { stateDescription = expandedLabel },
                colors = ButtonDefaults.buttonColors(
                    containerColor = when {
                        !previewEligible -> palette.selectedSurface
                        expanded -> palette.accentFill
                        else -> palette.controlFill
                    },
                    contentColor = when {
                        !previewEligible -> palette.primaryInk
                        expanded -> palette.onAccent
                        else -> palette.primaryInk
                    },
                ),
            ) {
                Text(
                    text = toggleLabel,
                    style = spatialMetaStyle(),
                    color = when {
                        !previewEligible -> palette.primaryInk
                        expanded -> palette.onAccent
                        else -> palette.primaryInk
                    },
                    maxLines = 1,
                )
            }
        }

        if (!expanded || !previewEligible) return

        val pp = state.portPreview
        val active = pp.activePreview
        val isAvailable = previewEligible && SpatialPortPreviewModel.isPreviewAvailable(state.workspaceMode)
        val listedMap = listedPorts
        // P2-R4-01, P1-05(R4) & P2-06(R22): Read precomputed ascending per-machine `confirmedGone`
        // expiry deadlines in O(1) (zero UI-thread presence-map scan) and wake up for every stopped port!
        val scheduledGoneExpiries = pp.confirmedGoneExpiriesByMachine[mid].orEmpty()
        var presenceClockMs by remember { mutableLongStateOf(System.currentTimeMillis()) }
        LaunchedEffect(mid, scheduledGoneExpiries) {
            presenceClockMs = System.currentTimeMillis()
            for (deadline in scheduledGoneExpiries) {
                val remaining = deadline - System.currentTimeMillis()
                if (remaining > 0L) {
                    delay(remaining + 50L)
                }
                presenceClockMs = System.currentTimeMillis()
            }
        }

        val configEpoch = pp.customConfigEpochFor(mid)
        Column(
            modifier = Modifier
                .fillMaxWidth()
                .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                .background(palette.readingInset)
                .padding(SpatialTokens.GapMin),
            verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
        ) {
            if (discoveredPorts.isEmpty()) {
                Text(
                    text = stringResource(R.string.spacepro_ports_none_discovered),
                    style = spatialMetaStyle(),
                    color = palette.secondaryInk,
                )
            } else {
                Text(
                    text = stringResource(R.string.spacepro_ports_discovered_heading),
                    style = spatialMetaStyle(),
                    color = palette.secondaryInk,
                )
                // P1-05(R4): Virtualize discovered-port chips with a keyed LazyRow so presence
                // changes only recompose the small visible viewport instead of all discovered ports!
                LazyRow(
                    modifier = Modifier.fillMaxWidth(),
                    horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                ) {
                    items(items = discoveredPorts, key = { it.port }) { lp ->
                        val isOpen = active?.machineId == mid && active.remotePort == lp.port
                        val status = SpatialPortPreviewModel.resolvePortUiStatus(
                            machineId = mid,
                            port = lp.port,
                            listedPorts = listedMap,
                            presenceByKey = pp.presenceByKey,
                            nowMs = presenceClockMs,
                        )
                        val gone = status == SpatialPortUiStatus.Gone
                        val resolvedTitle = (status as? SpatialPortUiStatus.Live)?.title ?: lp.title
                        val label = SpatialPortPreviewModel.formatPortChipLabel(
                            port = lp.port,
                            title = resolvedTitle,
                            stoppedLabel = if (gone) stringResource(R.string.spacepro_ports_stopped) else null,
                        )
                        val chipEnabled = isAvailable && discoveredPortsInteractive
                        Button(
                            onClick = {
                                callbacks.onOpenPort(mid, lp.port, "/", false, true, resolvedTitle, configEpoch)
                            },
                            enabled = chipEnabled,
                            size = ButtonDefaults.Regular,
                            modifier = Modifier
                                .spatialCompactHitTarget()
                                .alpha(if (gone) 0.52f else 1f),
                            colors = ButtonDefaults.buttonColors(
                                containerColor = when {
                                    !chipEnabled -> palette.selectedSurface
                                    isOpen -> palette.accentFill
                                    else -> palette.controlFill
                                },
                                contentColor = when {
                                    !chipEnabled -> palette.primaryInk
                                    isOpen -> palette.onAccent
                                    else -> palette.primaryInk
                                },
                            ),
                        ) {
                            Text(
                                text = label,
                                style = spatialMetaStyle().copy(fontFamily = FontFamily.Monospace),
                                color = when {
                                    !isAvailable -> palette.primaryInk
                                    isOpen -> palette.onAccent
                                    else -> palette.primaryInk
                                },
                                maxLines = 1,
                                overflow = TextOverflow.Ellipsis,
                            )
                        }
                    }
                }
            }

            Text(
                text = stringResource(R.string.spacepro_ports_custom_heading),
                style = spatialMetaStyle(),
                color = palette.secondaryInk,
            )

            val portDraft = pp.customPortDraftByMachine[mid].orEmpty()
            val pathDraft = pp.customPathDraftByMachine[mid].orEmpty()
            val useHttps = pp.customSecureByMachine[mid] == true
            val fieldShape = RoundedCornerShape(SpatialTokens.ControlRadius)
            val parsedPort = SpatialPortPreviewModel.parsePort(portDraft)
            val probing = parsedPort != null && SpatialPortPreviewModel.portKey(mid, parsedPort) in pp.probingKeys
            val probeEnabled = isAvailable && actionsEnabled && portDraft.isNotBlank() && !probing
            val openEnabled = isAvailable && actionsEnabled && portDraft.isNotBlank()

            FlowRow(
                modifier = Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
            ) {
                Button(
                    onClick = { callbacks.onSetCustomSecure(mid, !useHttps, configEpoch) },
                    enabled = isAvailable,
                    size = ButtonDefaults.Regular,
                    modifier = Modifier.spatialCompactHitTarget(),
                    colors = ButtonDefaults.buttonColors(
                        containerColor = when {
                            !isAvailable -> palette.selectedSurface
                            useHttps -> palette.accentFill
                            else -> palette.controlFill
                        },
                        contentColor = when {
                            !isAvailable -> palette.primaryInk
                            useHttps -> palette.onAccent
                            else -> palette.primaryInk
                        },
                    ),
                ) {
                    Text(
                        text = stringResource(
                            if (useHttps) R.string.spacepro_ports_scheme_https else R.string.spacepro_ports_scheme_http,
                        ),
                        style = spatialMetaStyle().copy(fontFamily = FontFamily.Monospace),
                        color = when {
                            !isAvailable -> palette.primaryInk
                            useHttps -> palette.onAccent
                            else -> palette.primaryInk
                        },
                        maxLines = 1,
                    )
                }
                BasicTextField(
                    value = portDraft,
                    onValueChange = { callbacks.onUpdateCustomPort(mid, it, configEpoch) },
                    enabled = isAvailable,
                    singleLine = true,
                    textStyle = spatialBodyStyle().copy(color = palette.primaryInk, fontFamily = FontFamily.Monospace),
                    cursorBrush = SolidColor(palette.accent),
                    keyboardOptions = KeyboardOptions(keyboardType = KeyboardType.Number, imeAction = ImeAction.Next),
                    modifier = Modifier
                        .width(SpatialTokens.PreviewPortFieldWidth)
                        .defaultMinSize(minHeight = SpatialTokens.CompactHitMin),
                    decorationBox = { inner ->
                        Box(
                            modifier = Modifier
                                .fillMaxWidth()
                                .defaultMinSize(minHeight = SpatialTokens.CompactHitMin)
                                .clip(fieldShape)
                                .background(palette.cardSurface)
                                .border(SpatialTokens.Hairline, palette.subtleBorder, fieldShape)
                                .padding(horizontal = SpatialTokens.FieldPaddingHorizontal, vertical = SpatialTokens.FieldPaddingVertical),
                            contentAlignment = Alignment.CenterStart,
                        ) {
                            if (portDraft.isEmpty()) {
                                Text(
                                    text = stringResource(R.string.spacepro_ports_port_hint),
                                    style = spatialMetaStyle().copy(fontFamily = FontFamily.Monospace),
                                    color = palette.tertiaryInk,
                                    maxLines = 1,
                                )
                            }
                            inner()
                        }
                    },
                )
                BasicTextField(
                    value = pathDraft,
                    onValueChange = { callbacks.onUpdateCustomPath(mid, it, configEpoch) },
                    enabled = isAvailable,
                    singleLine = true,
                    textStyle = spatialBodyStyle().copy(color = palette.primaryInk, fontFamily = FontFamily.Monospace),
                    cursorBrush = SolidColor(palette.accent),
                    keyboardOptions = KeyboardOptions(imeAction = ImeAction.Go),
                    keyboardActions = KeyboardActions(onGo = { if (openEnabled) callbacks.onOpenCustomPort(mid, configEpoch) }),
                    modifier = Modifier
                        .width(SpatialTokens.PreviewPathFieldWidth)
                        .defaultMinSize(minHeight = SpatialTokens.CompactHitMin),
                    decorationBox = { inner ->
                        Box(
                            modifier = Modifier
                                .fillMaxWidth()
                                .defaultMinSize(minHeight = SpatialTokens.CompactHitMin)
                                .clip(fieldShape)
                                .background(palette.cardSurface)
                                .border(SpatialTokens.Hairline, palette.subtleBorder, fieldShape)
                                .padding(horizontal = SpatialTokens.FieldPaddingHorizontal, vertical = SpatialTokens.FieldPaddingVertical),
                            contentAlignment = Alignment.CenterStart,
                        ) {
                            if (pathDraft.isEmpty()) {
                                Text(
                                    text = stringResource(R.string.spacepro_ports_path_hint),
                                    style = spatialMetaStyle().copy(fontFamily = FontFamily.Monospace),
                                    color = palette.tertiaryInk,
                                    maxLines = 1,
                                )
                            }
                            inner()
                        }
                    },
                )
                Button(
                    onClick = { callbacks.onProbeCustomPort(mid, configEpoch) },
                    enabled = probeEnabled,
                    size = ButtonDefaults.Regular,
                    modifier = Modifier
                        .spatialCompactHitTarget()
                        .then(
                            if (!probeEnabled) {
                                Modifier.border(SpatialTokens.Hairline, palette.subtleBorder, RoundedCornerShape(SpatialTokens.PillRadius))
                            } else {
                                Modifier
                            },
                        ),
                    colors = ButtonDefaults.buttonColors(
                        containerColor = if (probeEnabled) palette.controlFill else palette.selectedSurface,
                        contentColor = palette.primaryInk,
                    ),
                ) {
                    Text(
                        text = stringResource(
                            if (probing) R.string.spacepro_ports_probing else R.string.spacepro_ports_probe_action,
                        ),
                        style = spatialMetaStyle(),
                        color = palette.primaryInk,
                        maxLines = 1,
                    )
                }
                Button(
                    onClick = { callbacks.onOpenCustomPort(mid, configEpoch) },
                    enabled = openEnabled,
                    size = ButtonDefaults.Regular,
                    modifier = Modifier
                        .spatialCompactHitTarget()
                        .then(
                            if (!openEnabled) {
                                Modifier.border(SpatialTokens.Hairline, palette.subtleBorder, RoundedCornerShape(SpatialTokens.PillRadius))
                            } else {
                                Modifier
                            },
                        ),
                    colors = ButtonDefaults.buttonColors(
                        containerColor = if (openEnabled) palette.accentFill else palette.selectedSurface,
                        contentColor = if (openEnabled) palette.onAccent else palette.primaryInk,
                    ),
                ) {
                    Text(
                        text = stringResource(R.string.spacepro_ports_open_action),
                        style = spatialMetaStyle(),
                        color = if (openEnabled) palette.onAccent else palette.primaryInk,
                        maxLines = 1,
                    )
                }
            }

            pp.customErrorByMachine[mid]?.let { err ->
                Text(
                    text = portPreviewErrorText(err, parsedPort ?: 0, null),
                    style = spatialMetaStyle(),
                    color = palette.dangerAccent,
                )
            }

            pp.probeFeedbackByMachine[mid]?.let { fb ->
                val text = when {
                    fb.errorKind != null -> portPreviewErrorText(fb.errorKind, fb.port, fb.errorDetail)
                    fb.listening -> if (!fb.title.isNullOrBlank()) {
                        stringResource(R.string.spacepro_ports_probe_live_titled_fmt, fb.port, fb.title)
                    } else {
                        stringResource(R.string.spacepro_ports_probe_live_fmt, fb.port)
                    }
                    else -> stringResource(R.string.spacepro_ports_probe_stopped_fmt, fb.port)
                }
                val color = when {
                    fb.errorKind != null -> palette.dangerAccent
                    fb.listening -> palette.positiveText
                    else -> palette.secondaryInk
                }
                Text(text = text, style = spatialMetaStyle(), color = color)
            }
        }
    }
}

@Composable
private fun portPreviewErrorText(
    kind: SpatialPortPreviewErrorKind,
    port: Int,
    detail: String?,
): String = when (kind) {
    SpatialPortPreviewErrorKind.PortGone -> stringResource(R.string.spacepro_ports_err_gone_fmt, port)
    SpatialPortPreviewErrorKind.MachineOffline -> stringResource(R.string.spacepro_ports_err_machine_offline)
    SpatialPortPreviewErrorKind.HubOffline -> stringResource(R.string.spacepro_ports_err_hub_offline)
    SpatialPortPreviewErrorKind.Forbidden -> stringResource(R.string.spacepro_ports_err_forbidden)
    SpatialPortPreviewErrorKind.InvalidPort -> stringResource(R.string.spacepro_ports_err_invalid_port)
    SpatialPortPreviewErrorKind.InvalidPath -> stringResource(R.string.spacepro_ports_err_invalid_path)
    SpatialPortPreviewErrorKind.Unsupported -> stringResource(R.string.spacepro_ports_err_unsupported)
    SpatialPortPreviewErrorKind.Failed -> SpatialPortPreviewModel.sanitizeWebErrorDetail(detail)
        ?: stringResource(R.string.spacepro_ports_err_failed)
}
