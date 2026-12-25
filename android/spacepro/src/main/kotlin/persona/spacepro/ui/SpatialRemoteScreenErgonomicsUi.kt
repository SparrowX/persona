package persona.spacepro.ui

import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.gestures.awaitEachGesture
import androidx.compose.foundation.selection.selectable
import androidx.compose.foundation.selection.selectableGroup
import androidx.compose.foundation.selection.toggleable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.widthIn
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.input.pointer.PointerEventPass
import androidx.compose.ui.input.pointer.pointerInput
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.text.style.TextOverflow
import com.pico.spatial.ui.design.PicoTheme
import com.pico.spatial.ui.design.Text
import persona.spacepro.R
import persona.spacepro.remote.ScreenKeysyms
import persona.spacepro.remote.ScreenPhase
import persona.spacepro.state.RemoteScreenClipboardNote
import persona.spacepro.state.RemoteScreenDiagnosticsFormat
import persona.spacepro.state.RemoteScreenDisplayInfo
import persona.spacepro.state.RemoteScreenTarget
import persona.spacepro.state.RemoteScreenTransportSecurity
import persona.spacepro.state.RemoteScreenViewportPolicy
import persona.spacepro.state.RemoteScreenViewportState
import kotlin.math.abs

/** Honest input safety classification for Remote Screen matching [ScreenPhase.takesKeys] and WebView control. */
enum class RemoteScreenInputState {
    /** Explicitly locked to view-only inspection. */
    ViewOnly,
    /** Non-demo interactive session confirmed live by the screen page. */
    LiveActive,
    /** Non-demo interactive session in [ScreenPhase.Unknown] where keys may reach older/loading hubs. */
    Unconfirmed,
    /** Demo preview or non-interactive phase (`Checking`, `Connecting`, `SignIn`, `Blocked`, `Closed`). */
    Paused,
}

/** Pure ergonomic zoom preset catalog for PICO OS 6 1.75 m spatial Remote Screen viewing. */
object SpatialRemoteScreenErgonomics {
    val ZOOM_PRESETS: List<Float> = listOf(1.0f, 1.25f, 1.5f, 2.0f)

    fun isNearPreset(current: Float, preset: Float): Boolean = abs(current - preset) < 0.01f

    fun labelForZoom(preset: Float): String = "${(preset * 100f).toInt()}%"

    fun inputState(target: RemoteScreenTarget): RemoteScreenInputState = when {
        target.viewOnly -> RemoteScreenInputState.ViewOnly
        target.demoMode -> RemoteScreenInputState.Paused
        target.phase == ScreenPhase.Live -> RemoteScreenInputState.LiveActive
        target.phase == ScreenPhase.Unknown -> RemoteScreenInputState.Unconfirmed
        else -> RemoteScreenInputState.Paused
    }

    /** True only when live interactive keyboard/pointer input is confirmed live on a non-Demo remote host. */
    fun isLiveInputActive(target: RemoteScreenTarget): Boolean =
        inputState(target) == RemoteScreenInputState.LiveActive
}

/**
 * Standalone relaxed ergonomics bar for `RemoteScreenWindow`:
 * surfaces view-only vs interactive safety state, OS shortcut modifier badge, 1-pinch zoom presets,
 * and a collapsible spatial keyboard shortcut cheat-sheet without adding raw controls to the governed window host.
 */
@OptIn(ExperimentalLayoutApi::class)
@Composable
fun RemoteScreenErgonomicsStrip(
    target: RemoteScreenTarget,
    zoom: Float,
    onSelectZoom: (Float) -> Unit,
    modifier: Modifier = Modifier,
    enableV2OptionalTools: Boolean = false,
    zoomPresets: List<Float> = if (enableV2OptionalTools) {
        RemoteScreenViewportPolicy.ZOOM_PRESETS_V2
    } else {
        SpatialRemoteScreenErgonomics.ZOOM_PRESETS
    },
    panModeEnabled: Boolean = false,
    onTogglePanMode: ((Boolean) -> Unit)? = null,
    hasPanOffset: Boolean = false,
    onResetView: (() -> Unit)? = null,
    displays: List<RemoteScreenDisplayInfo> = emptyList(),
    selectedDisplayId: String? = null,
    onSelectDisplay: ((String) -> Unit)? = null,
    onSendClipboard: (() -> Unit)? = null,
    canSendClipboard: Boolean = false,
    clipboardNote: RemoteScreenClipboardNote? = null,
    diagnosticsVisible: Boolean = false,
    onToggleDiagnostics: (() -> Unit)? = null,
) {
    val palette = LocalSpatialPalette.current
    var showShortcuts by rememberSaveable(target.machineId) { mutableStateOf(false) }
    val usesCtrl = ScreenKeysyms.shortcutModifier(target.os) == ScreenKeysyms.CONTROL_L
    val modifierBadge = if (usesCtrl) "Ctrl" else "⌘"
    val inputState = SpatialRemoteScreenErgonomics.inputState(target)
    val safetyTone = when (inputState) {
        RemoteScreenInputState.ViewOnly -> palette.cautionText
        RemoteScreenInputState.LiveActive -> palette.unreadDot
        RemoteScreenInputState.Unconfirmed -> palette.workingDot
        RemoteScreenInputState.Paused -> PicoTheme.colorScheme.labelSecondary
    }
    val safetyContainer = if (inputState == RemoteScreenInputState.ViewOnly) palette.cautionContainer else palette.controlFill
    val safetyLabelRes = when (inputState) {
        RemoteScreenInputState.ViewOnly -> R.string.spacepro_remote_ergo_safe_view_only
        RemoteScreenInputState.LiveActive -> R.string.spacepro_remote_ergo_live_control
        RemoteScreenInputState.Unconfirmed -> R.string.spacepro_remote_ergo_input_unconfirmed
        RemoteScreenInputState.Paused -> R.string.spacepro_remote_ergo_input_paused
    }
    val isZoomed = zoom > RemoteScreenZoom.MIN

    Column(
        modifier = modifier
            .fillMaxWidth()
            .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
            .background(palette.readingInset)
            .border(SpatialTokens.Hairline, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
            .padding(horizontal = SpatialTokens.GapCozy, vertical = SpatialTokens.ComposerInset),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.ComposerInset),
    ) {
        FlowRow(
            modifier = Modifier.fillMaxWidth(),
            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.ComposerInset),
            verticalArrangement = Arrangement.spacedBy(SpatialTokens.CompactGap),
            itemVerticalAlignment = Alignment.CenterVertically,
        ) {
            Row(
                modifier = Modifier
                    .clip(RoundedCornerShape(SpatialTokens.PillRadius))
                    .background(safetyContainer)
                    .padding(horizontal = SpatialTokens.InlineBannerPaddingVertical, vertical = SpatialTokens.TightGap),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(SpatialTokens.CompactGap),
            ) {
                StatusDot(color = safetyTone, size = SpatialTokens.CompactGap)
                Text(
                    text = stringResource(safetyLabelRes),
                    style = spatialMetaStyle(),
                    color = if (target.viewOnly) palette.cautionText else PicoTheme.colorScheme.labelPrimary,
                    maxLines = 1,
                )
            }

            Row(
                modifier = Modifier.selectableGroup(),
                horizontalArrangement = Arrangement.spacedBy(SpatialTokens.CompactGap),
                verticalAlignment = Alignment.CenterVertically,
            ) {
                zoomPresets.forEach { preset ->
                    val selected = SpatialRemoteScreenErgonomics.isNearPreset(zoom, preset)
                    val fill = if (selected) palette.accentFill else palette.controlFill
                    val ink = if (selected) palette.onAccent else palette.primaryInk
                    Box(
                        modifier = Modifier
                            .clip(RoundedCornerShape(SpatialTokens.PillRadius))
                            .background(fill)
                            .spatialCompactHitTarget()
                            .spatialAdaptiveHover(SpatialTokens.PillRadius)
                            .selectable(
                                selected = selected,
                                role = Role.RadioButton,
                                onClick = { onSelectZoom(RemoteScreenZoom.clamp(preset)) },
                            )
                            .padding(horizontal = SpatialTokens.InlineBannerPaddingVertical, vertical = SpatialTokens.TightGap),
                        contentAlignment = Alignment.Center,
                    ) {
                        Text(
                            text = SpatialRemoteScreenErgonomics.labelForZoom(preset),
                            style = spatialMetaStyle(),
                            color = ink,
                            maxLines = 1,
                        )
                    }
                }
            }

            if (enableV2OptionalTools && isZoomed && onTogglePanMode != null) {
                Box(
                    modifier = Modifier
                        .clip(RoundedCornerShape(SpatialTokens.PillRadius))
                        .background(if (panModeEnabled) palette.accentFill else palette.controlFill)
                        .spatialCompactHitTarget()
                        .spatialAdaptiveHover(SpatialTokens.PillRadius)
                        .toggleable(
                            value = panModeEnabled,
                            role = Role.Checkbox,
                            onValueChange = onTogglePanMode,
                        )
                        .padding(horizontal = SpatialTokens.InlineBannerPaddingVertical, vertical = SpatialTokens.TightGap),
                    contentAlignment = Alignment.Center,
                ) {
                    Text(
                        text = stringResource(R.string.spacepro_remote_v2_pan_mode),
                        style = spatialMetaStyle(),
                        color = if (panModeEnabled) palette.onAccent else palette.primaryInk,
                        maxLines = 1,
                    )
                }
            }

            if (enableV2OptionalTools && (isZoomed || hasPanOffset) && onResetView != null) {
                Box(
                    modifier = Modifier
                        .clip(RoundedCornerShape(SpatialTokens.PillRadius))
                        .background(palette.controlFill)
                        .spatialCompactHitTarget()
                        .spatialAdaptiveHover(SpatialTokens.PillRadius)
                        .clickable(
                            role = Role.Button,
                            onClick = onResetView,
                        )
                        .padding(horizontal = SpatialTokens.InlineBannerPaddingVertical, vertical = SpatialTokens.TightGap),
                    contentAlignment = Alignment.Center,
                ) {
                    Text(
                        text = stringResource(R.string.spacepro_remote_v2_reset_view),
                        style = spatialMetaStyle(),
                        color = palette.primaryInk,
                        maxLines = 1,
                    )
                }
            }

            if (enableV2OptionalTools && target.demoMode && displays.size > 1 && onSelectDisplay != null) {
                Row(
                    modifier = Modifier.selectableGroup(),
                    horizontalArrangement = Arrangement.spacedBy(SpatialTokens.CompactGap),
                    verticalAlignment = Alignment.CenterVertically,
                ) {
                    displays.forEach { display ->
                        val selected = display.id == selectedDisplayId
                        Box(
                            modifier = Modifier
                                .clip(RoundedCornerShape(SpatialTokens.PillRadius))
                                .background(if (selected) palette.accentFill else palette.controlFill)
                                .spatialCompactHitTarget()
                                .spatialAdaptiveHover(SpatialTokens.PillRadius)
                                .selectable(
                                    selected = selected,
                                    role = Role.RadioButton,
                                    onClick = { onSelectDisplay(display.id) },
                                )
                                .padding(horizontal = SpatialTokens.InlineBannerPaddingVertical, vertical = SpatialTokens.TightGap),
                            contentAlignment = Alignment.Center,
                        ) {
                            Text(
                                text = display.label,
                                style = spatialMetaStyle(),
                                color = if (selected) palette.onAccent else palette.primaryInk,
                                maxLines = 1,
                                overflow = TextOverflow.Ellipsis,
                            )
                        }
                    }
                }
            }

            if (enableV2OptionalTools && onSendClipboard != null) {
                Box(
                    modifier = Modifier
                        .clip(RoundedCornerShape(SpatialTokens.PillRadius))
                        .background(if (canSendClipboard) palette.controlFill else palette.readingInset)
                        .border(
                            SpatialTokens.Hairline,
                            if (canSendClipboard) palette.subtleBorder else Color.Transparent,
                            RoundedCornerShape(SpatialTokens.PillRadius),
                        )
                        .spatialCompactHitTarget()
                        .spatialAdaptiveHover(SpatialTokens.PillRadius)
                        .clickable(
                            enabled = canSendClipboard,
                            role = Role.Button,
                            onClick = onSendClipboard,
                        )
                        .padding(horizontal = SpatialTokens.InlineBannerPaddingVertical, vertical = SpatialTokens.TightGap),
                    contentAlignment = Alignment.Center,
                ) {
                    Text(
                        text = stringResource(R.string.spacepro_remote_v2_send_clipboard),
                        style = spatialMetaStyle(),
                        color = if (canSendClipboard) palette.primaryInk else palette.secondaryInk,
                        maxLines = 1,
                    )
                }
            }

            if (enableV2OptionalTools && onToggleDiagnostics != null) {
                Box(
                    modifier = Modifier
                        .clip(RoundedCornerShape(SpatialTokens.PillRadius))
                        .background(if (diagnosticsVisible) palette.accentFill else palette.controlFill)
                        .spatialCompactHitTarget()
                        .spatialAdaptiveHover(SpatialTokens.PillRadius)
                        .toggleable(
                            value = diagnosticsVisible,
                            role = Role.Checkbox,
                            onValueChange = { onToggleDiagnostics() },
                        )
                        .padding(horizontal = SpatialTokens.InlineBannerPaddingVertical, vertical = SpatialTokens.TightGap),
                    contentAlignment = Alignment.Center,
                ) {
                    Text(
                        text = stringResource(R.string.spacepro_remote_v2_diagnostics_toggle),
                        style = spatialMetaStyle(),
                        color = if (diagnosticsVisible) palette.onAccent else palette.primaryInk,
                        maxLines = 1,
                    )
                }
            }

            Box(
                modifier = Modifier
                    .clip(RoundedCornerShape(SpatialTokens.PillRadius))
                    .background(if (showShortcuts) palette.accentFill else palette.controlFill)
                    .spatialCompactHitTarget()
                    .spatialAdaptiveHover(SpatialTokens.PillRadius)
                    .toggleable(
                        value = showShortcuts,
                        role = Role.Checkbox,
                        onValueChange = { showShortcuts = it },
                    )
                    .padding(horizontal = SpatialTokens.InlineBannerPaddingVertical, vertical = SpatialTokens.TightGap),
                contentAlignment = Alignment.Center,
            ) {
                Text(
                    text = stringResource(R.string.spacepro_remote_ergo_shortcuts_toggle, modifierBadge),
                    style = spatialMetaStyle(),
                    color = if (showShortcuts) palette.onAccent else palette.primaryInk,
                    maxLines = 1,
                )
            }
        }

        if (enableV2OptionalTools && clipboardNote != null) {
            val isCaution = clipboardNote != RemoteScreenClipboardNote.HandedOff
            Text(
                text = stringResource(clipboardNoteRes(clipboardNote)),
                style = spatialMetaStyle(),
                color = if (isCaution) palette.cautionText else palette.secondaryInk,
                maxLines = 2,
                overflow = TextOverflow.Ellipsis,
            )
        }

        if (showShortcuts) {
            Text(
                text = stringResource(R.string.spacepro_remote_ergo_shortcuts_hint, modifierBadge),
                style = spatialMetaStyle(),
                color = PicoTheme.colorScheme.labelSecondary,
                maxLines = 2,
                overflow = TextOverflow.Ellipsis,
            )
        }
    }
}

private fun clipboardNoteRes(note: RemoteScreenClipboardNote): Int = when (note) {
    RemoteScreenClipboardNote.HandedOff -> R.string.spacepro_remote_v2_clip_sent
    RemoteScreenClipboardNote.HandedOffRedacted -> R.string.spacepro_remote_v2_clip_sent_redacted
    RemoteScreenClipboardNote.HandedOffTruncated -> R.string.spacepro_remote_v2_clip_sent_truncated
    RemoteScreenClipboardNote.HandedOffRedactedAndTruncated -> R.string.spacepro_remote_v2_clip_sent_redacted_truncated
    RemoteScreenClipboardNote.Empty -> R.string.spacepro_remote_v2_clip_empty
    RemoteScreenClipboardNote.ContainsControlChars -> R.string.spacepro_remote_v2_clip_controls_rejected
    RemoteScreenClipboardNote.UnsupportedType -> R.string.spacepro_remote_v2_clip_unsupported
    RemoteScreenClipboardNote.TooLarge -> R.string.spacepro_remote_v2_clip_too_large
    RemoteScreenClipboardNote.BlockedNotLive -> R.string.spacepro_remote_v2_clip_not_live
    RemoteScreenClipboardNote.HubTooOld -> R.string.spacepro_remote_screen_hub_too_old
    RemoteScreenClipboardNote.NotReady -> R.string.spacepro_remote_screen_keys_not_ready
    RemoteScreenClipboardNote.ReadFailed -> R.string.spacepro_remote_v2_clip_read_failed
}

/**
 * Optional, default-hidden Cloud Crystal diagnostics HUD rendered over the Remote Screen viewport.
 * Absorbs all pointer input on the HUD surface so taps never leak to the obscured remote desktop.
 */
@Composable
fun RemoteScreenDiagnosticsOverlay(
    target: RemoteScreenTarget,
    viewport: RemoteScreenViewportState,
    transportSecurity: RemoteScreenTransportSecurity,
    onProbeBridgeRtt: (() -> Unit)?,
    modifier: Modifier = Modifier,
) {
    val palette = LocalSpatialPalette.current
    val inputState = SpatialRemoteScreenErgonomics.inputState(target)
    val inputLabel = when (inputState) {
        RemoteScreenInputState.ViewOnly -> R.string.spacepro_remote_ergo_safe_view_only
        RemoteScreenInputState.LiveActive -> R.string.spacepro_remote_ergo_live_control
        RemoteScreenInputState.Unconfirmed -> R.string.spacepro_remote_ergo_input_unconfirmed
        RemoteScreenInputState.Paused -> R.string.spacepro_remote_ergo_input_paused
    }
    val viewportText = RemoteScreenDiagnosticsFormat.viewportSize(viewport.viewportWidthPx, viewport.viewportHeightPx)
    val rttText = RemoteScreenDiagnosticsFormat.bridgeRttMs(viewport.lastBridgeRttMs)
    val showLiveTransport = !target.demoMode
    val canProbe = !target.demoMode && target.phase == ScreenPhase.Live && onProbeBridgeRtt != null

    Column(
        modifier = modifier
            .widthIn(max = SpatialTokens.PreviewViewportCompactHeight)
            .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
            .background(palette.readingInset)
            .border(SpatialTokens.Hairline, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
            .pointerInput(Unit) {
                awaitEachGesture {
                    while (true) {
                        val event = awaitPointerEvent(PointerEventPass.Main)
                        event.changes.forEach { it.consume() }
                        if (event.changes.none { it.pressed }) break
                    }
                }
            }
            .padding(horizontal = SpatialTokens.GapCozy, vertical = SpatialTokens.InlineBannerPaddingVertical),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.TightGap),
    ) {
        Text(
            text = stringResource(R.string.spacepro_remote_v2_diagnostics_title),
            style = spatialMetaStyle(),
            color = palette.primaryInk,
            maxLines = 1,
        )
        Text(
            text = if (target.demoMode) {
                stringResource(R.string.spacepro_remote_v2_diagnostics_demo)
            } else {
                stringResource(inputLabel)
            },
            style = spatialMetaStyle(),
            color = palette.secondaryInk,
            maxLines = 1,
        )
        Text(
            text = stringResource(
                R.string.spacepro_remote_v2_diagnostics_zoom_pan,
                RemoteScreenDiagnosticsFormat.zoomPercent(viewport.zoom),
                RemoteScreenDiagnosticsFormat.panOffset(viewport.panX, viewport.panY),
            ),
            style = spatialMetaStyle(),
            color = palette.primaryInk,
            maxLines = 1,
        )
        if (viewportText != null) {
            Text(
                text = stringResource(R.string.spacepro_remote_v2_diagnostics_viewport, viewportText),
                style = spatialMetaStyle(),
                color = palette.secondaryInk,
                maxLines = 1,
            )
        }
        if (target.demoMode && viewport.displays.size > 1) {
            Text(
                text = stringResource(R.string.spacepro_remote_v2_diagnostics_display, viewport.activeDisplay.label),
                style = spatialMetaStyle(),
                color = palette.secondaryInk,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
            )
        }
        if (showLiveTransport) {
            Text(
                text = stringResource(transportSecurityRes(transportSecurity)),
                style = spatialMetaStyle(),
                color = if (transportSecurity == RemoteScreenTransportSecurity.Failed) {
                    palette.cautionText
                } else {
                    palette.secondaryInk
                },
                maxLines = 1,
            )
            Text(
                text = if (rttText != null) {
                    stringResource(R.string.spacepro_remote_v2_diagnostics_rtt_value, rttText)
                } else {
                    stringResource(R.string.spacepro_remote_v2_diagnostics_rtt_empty)
                },
                style = spatialMetaStyle(),
                color = palette.primaryInk,
                maxLines = 1,
            )
            if (canProbe) {
                Box(
                    modifier = Modifier
                        .clip(RoundedCornerShape(SpatialTokens.PillRadius))
                        .background(palette.controlFill)
                        .spatialCompactHitTarget()
                        .spatialAdaptiveHover(SpatialTokens.PillRadius)
                        .clickable(
                            role = Role.Button,
                            onClick = onProbeBridgeRtt,
                        )
                        .padding(horizontal = SpatialTokens.InlineBannerPaddingVertical, vertical = SpatialTokens.TightGap),
                    contentAlignment = Alignment.Center,
                ) {
                    Text(
                        text = stringResource(R.string.spacepro_remote_v2_diagnostics_probe),
                        style = spatialMetaStyle(),
                        color = palette.primaryInk,
                        maxLines = 1,
                    )
                }
            }
        }
    }
}

private fun transportSecurityRes(state: RemoteScreenTransportSecurity): Int = when (state) {
    RemoteScreenTransportSecurity.LoopbackHttp -> R.string.spacepro_remote_v2_diagnostics_tls_loopback
    RemoteScreenTransportSecurity.Verifying -> R.string.spacepro_remote_v2_diagnostics_tls_verifying
    RemoteScreenTransportSecurity.VerifiedSystemCa -> R.string.spacepro_remote_v2_diagnostics_tls_system
    RemoteScreenTransportSecurity.VerifiedPin -> R.string.spacepro_remote_v2_diagnostics_tls_pinned
    RemoteScreenTransportSecurity.Failed -> R.string.spacepro_remote_v2_diagnostics_tls_failed
    RemoteScreenTransportSecurity.Unknown -> R.string.spacepro_remote_v2_diagnostics_tls_unknown
}
