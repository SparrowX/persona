package persona.spacepro.ui

import androidx.compose.animation.AnimatedVisibility
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.defaultMinSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.verticalScroll
import androidx.compose.foundation.lazy.LazyRow
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.BasicTextField
import androidx.compose.foundation.text.KeyboardActions
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableLongStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.SolidColor
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.semantics.stateDescription
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.input.ImeAction
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import com.pico.spatial.ui.design.Button
import com.pico.spatial.ui.design.ButtonDefaults
import com.pico.spatial.ui.design.PicoTheme
import com.pico.spatial.ui.design.Text
import com.pico.spatial.ui.design.TextField
import com.pico.spatial.ui.foundation.hover.spatialHoverEffect
import persona.core.contracts.Machine
import persona.core.contracts.SessionKey
import persona.core.contracts.api.PaneGitOp
import persona.core.contracts.api.PaneHost
import persona.core.contracts.api.PaneItem
import persona.core.contracts.api.PaneSplitDirection
import persona.core.contracts.api.PaneTab
import persona.core.domain.engines.HostAbilities
import persona.spacepro.R
import persona.spacepro.state.SpatialAgentModesModel
import persona.spacepro.state.SpatialTerminalControlState
import persona.spacepro.state.SpatialTerminalGitReceipt
import persona.spacepro.state.SpatialTerminalPaneFeedback
import persona.spacepro.state.SpatialTerminalPanesModel
import persona.spacepro.state.SpatialTerminalV2Model
import persona.spacepro.state.SpatialUiState
import persona.spacepro.state.SubwindowMode
import persona.spacepro.state.WorkspaceMode

/** Callbacks for Wave 16 standalone terminal panes & Home Shell interactions. */
data class TerminalPaneCallbacks(
    val onRefreshPanes: (machineId: String) -> Unit = {},
    val onOpenHomeShell: (machineId: String) -> Unit = {},
    val onOpenPane: (machineId: String, pane: PaneItem, hostKind: String?) -> Unit = { _, _, _ -> },
    val onOpenNewTab: (machineId: String, workspaceId: String, hostKind: String?) -> Unit = { _, _, _ -> },
    val onSplitPane: (machineId: String, pane: String, direction: PaneSplitDirection, hostKind: String?) -> Unit = { _, _, _, _ -> },
    val onRenameTab: (machineId: String, tabId: String, label: String, hostKind: String?) -> Unit = { _, _, _, _ -> },
    val onClosePane: (machineId: String, pane: String, terminal: String?, hostKind: String?) -> Unit = { _, _, _, _ -> },
    val onCloseTab: (machineId: String, tabId: String, hostKind: String?, paneTerminals: List<String>) -> Unit = { _, _, _, _ -> },
    val onPreviewCloseFinished: (machineId: String) -> Unit = {},
    val onConfirmCloseFinished: (machineId: String, paneIds: List<String>) -> Unit = { _, _ -> },
    val onDismissFinishedPreview: (machineId: String) -> Unit = {},
    val onDismissError: (machineId: String) -> Unit = {},
    val onDismissGitReceipt: (machineId: String) -> Unit = {},
    val onGitAction: (
        machineId: String,
        op: PaneGitOp,
        pane: String?,
        workspaceId: String?,
        hostKind: String?,
        expectedBranch: String?,
        expectedCwd: String?,
    ) -> Unit = { _, _, _, _, _, _, _ -> },
    val onRunAgentInPane: (machineId: String, pane: String, launcher: String, hostKind: String?) -> Unit =
        { _, _, _, _ -> },
    val onUpdateFontZoom: (SessionKey, Float) -> Unit = { _, _ -> },
    val onToggleSearch: (SessionKey) -> Unit = {},
    val onSearchQueryChange: (SessionKey, String) -> Unit = { _, _ -> },
    val onStepSearchMatch: (SessionKey, Int) -> Unit = { _, _ -> },
    val onSendTerminalKeys: (SessionKey, List<String>, String) -> Boolean = { _, _, _ -> false },
    val onTakeOverTerminal: (SessionKey) -> Unit = {},
)

private sealed interface PendingDestructiveTarget {
    data class ClosePane(val pane: PaneItem, val hostKind: String) : PendingDestructiveTarget
    data class CloseTab(val tab: PaneTab, val hostKind: String, val paneTerminals: List<String>) : PendingDestructiveTarget
}

/**
 * Self-contained standalone terminal controls section (Home Shell launch + Terminals drawer toggle +
 * expandable panes hierarchy) mounted inside each online computer card in the Computers workbench.
 */
@OptIn(ExperimentalLayoutApi::class)
@Composable
fun SpatialMachineTerminalPanesSection(
    machine: Machine,
    expanded: Boolean,
    onToggleExpanded: () -> Unit,
    state: SpatialUiState,
    callbacks: TerminalPaneCallbacks,
    actionsEnabled: Boolean = true,
    modifier: Modifier = Modifier,
) {
    val palette = LocalSpatialPalette.current
    val canBrowsePanes = remember(machine, state.terminalPanes) {
        SpatialTerminalPanesModel.canBrowseMachine(machine, state.terminalPanes)
    }
    if (!canBrowsePanes) return
    val mid = machine.id
    val tp = state.terminalPanes
    val response = tp.responseFor(mid)
    val loading = tp.isLoading(mid)
    val errorRaw = tp.errorFor(mid)
    LaunchedEffect(mid, canBrowsePanes, actionsEnabled) {
        if (actionsEnabled && canBrowsePanes && response == null && !loading && errorRaw == null) {
            callbacks.onRefreshPanes(mid)
        }
    }
    val canOpenHome = remember(machine, tp) {
        SpatialTerminalPanesModel.canOpenHomeShell(machine, tp)
    }
    val secondaryColors = ButtonDefaults.buttonColors(
        containerColor = palette.controlFill,
        contentColor = palette.primaryInk,
    )
    Column(
        modifier = modifier.fillMaxWidth(),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
    ) {
        FlowRow(
            modifier = Modifier.fillMaxWidth(),
            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
            verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
        ) {
            if (canOpenHome) {
                val openHome: () -> Unit = { callbacks.onOpenHomeShell(mid) }
                Button(
                    onClick = openHome,
                    enabled = actionsEnabled && !tp.isBusy(mid),
                    size = ButtonDefaults.Regular,
                    modifier = Modifier.spatialCompactHitTarget(),
                    colors = secondaryColors,
                ) {
                    Text(stringResource(R.string.spacepro_terminals_home_shell), style = spatialMetaStyle(), maxLines = 1)
                }
            }
            TerminalDrawerToggleButton(
                expanded = expanded,
                actionsEnabled = actionsEnabled,
                onToggle = onToggleExpanded,
            )
        }
        // Keep machine-level errors (including Home Shell failures) visible even when the drawer is collapsed.
        if (!expanded && !errorRaw.isNullOrBlank()) {
            TerminalScopedErrorBanner(
                errorRaw = errorRaw,
                actionsEnabled = actionsEnabled,
                onDismiss = { callbacks.onDismissError(mid) },
            )
        }
        SpatialMachineTerminalPanesDrawer(
            machine = machine,
            expanded = expanded,
            state = state,
            callbacks = callbacks,
            actionsEnabled = actionsEnabled,
        )
    }
}

@Composable
private fun TerminalScopedErrorBanner(
    errorRaw: String,
    onDismiss: () -> Unit,
    actionsEnabled: Boolean = true,
) {
    val palette = LocalSpatialPalette.current
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
            .background(palette.dangerContainer)
            .padding(horizontal = SpatialTokens.GapMin, vertical = SpatialTokens.GapCozy),
        horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        Text(
            text = formatTerminalError(errorRaw),
            style = spatialMetaStyle(),
            color = palette.dangerAccent,
            modifier = Modifier.weight(1f),
            maxLines = 3,
        )
        val dismissErr: () -> Unit = onDismiss
        Button(
            onClick = dismissErr,
            enabled = actionsEnabled,
            size = ButtonDefaults.Regular,
            modifier = Modifier.spatialCompactHitTarget(),
            colors = ButtonDefaults.buttonColors(
                containerColor = palette.controlFill,
                contentColor = palette.primaryInk,
            ),
        ) {
            Text(stringResource(R.string.spacepro_close), style = spatialMetaStyle(), maxLines = 1)
        }
    }
}

/**
 * Expandable single-layer Cloud Crystal standalone terminal panes browser rendered inside an online
 * computer card in the Computers workbench (Wave 16).
 */
@OptIn(ExperimentalLayoutApi::class)
@Composable
internal fun SpatialMachineTerminalPanesDrawer(
    machine: Machine,
    expanded: Boolean,
    state: SpatialUiState,
    callbacks: TerminalPaneCallbacks,
    actionsEnabled: Boolean = true,
    modifier: Modifier = Modifier,
) {
    val palette = LocalSpatialPalette.current
    val reduceMotion = LocalSpatialReduceMotion.current
    val confirmHaptic = rememberSpatialConfirmHaptic()
    val playSound = rememberSpatialAudioFeedback()
    val tp = state.terminalPanes
    val mid = machine.id
    val loading = tp.isLoading(mid)
    val busy = tp.isBusy(mid)
    val response = tp.responseFor(mid)
    val errorRaw = tp.errorFor(mid)
    val feedback = tp.feedbackFor(mid)
    val finishedPreview = tp.finishedPreviewFor(mid)

    var renamingTabId by remember(mid) { mutableStateOf<String?>(null) }
    var renameDraft by remember(mid) { mutableStateOf("") }
    var pendingDestructive by remember(mid) { mutableStateOf<PendingDestructiveTarget?>(null) }
    val feedbackSeq = feedback?.seq ?: 0L
    var lastFeedbackSeq by remember(mid) { mutableLongStateOf(feedbackSeq) }

    LaunchedEffect(expanded, mid, actionsEnabled) {
        if (expanded && actionsEnabled && response == null && !loading && errorRaw == null) {
            callbacks.onRefreshPanes(mid)
        } else if (!expanded) {
            renamingTabId = null
            pendingDestructive = null
        }
    }

    LaunchedEffect(mid, feedbackSeq) {
        if (feedbackSeq > lastFeedbackSeq) {
            lastFeedbackSeq = feedbackSeq
            renamingTabId = null
            pendingDestructive = null
            playSound(SpatialSoundCue.Success)
        } else if (feedbackSeq < lastFeedbackSeq) {
            lastFeedbackSeq = feedbackSeq
            renamingTabId = null
            pendingDestructive = null
        }
    }

    AnimatedVisibility(
        visible = expanded,
        enter = SpatialMotion.revealEnter(reduceMotion),
        exit = SpatialMotion.revealExit(reduceMotion),
        modifier = modifier,
    ) {
        Column(
            modifier = Modifier
                .fillMaxWidth()
                .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                .background(palette.readingInset)
                .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
                .padding(SpatialTokens.GapMin),
            verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
        ) {
            // Drawer header: title + Refresh + Close finished (preview -> confirm)
            FlowRow(
                modifier = Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
                verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
            ) {
                Column(
                    modifier = Modifier.weight(1f),
                    verticalArrangement = Arrangement.spacedBy(2.dp),
                ) {
                    Text(
                        text = stringResource(R.string.spacepro_terminals_title),
                        style = spatialSubtitleStyle(),
                        color = PicoTheme.colorScheme.labelPrimary,
                        maxLines = 1,
                    )
                    if (feedback != null && errorRaw == null) {
                        Text(
                            text = formatTerminalFeedback(feedback),
                            style = spatialMetaStyle(),
                            color = palette.positiveText,
                            maxLines = 1,
                        )
                    } else if (!tp.canWrite) {
                        Text(
                            text = stringResource(R.string.spacepro_terminals_read_only_hint),
                            style = spatialMetaStyle(),
                            color = palette.cautionText,
                            maxLines = 1,
                        )
                    }
                }
                val secondaryColors = ButtonDefaults.buttonColors(
                    containerColor = palette.controlFill,
                    contentColor = palette.primaryInk,
                )
                val doRefresh: () -> Unit = { callbacks.onRefreshPanes(mid) }
                Button(
                    onClick = doRefresh,
                    enabled = actionsEnabled && !loading && !busy,
                    size = ButtonDefaults.Regular,
                    modifier = Modifier.spatialCompactHitTarget(),
                    colors = secondaryColors,
                ) {
                    Text(
                        text = stringResource(
                            if (loading) R.string.spacepro_terminals_loading_short else R.string.spacepro_workbench_refresh,
                        ),
                        style = spatialMetaStyle(),
                        maxLines = 1,
                    )
                }
                if (tp.canWrite) {
                    val doPreviewFinished: () -> Unit = { callbacks.onPreviewCloseFinished(mid) }
                    Button(
                        onClick = doPreviewFinished,
                        enabled = actionsEnabled && !loading && !busy,
                        size = ButtonDefaults.Regular,
                        modifier = Modifier.spatialCompactHitTarget(),
                        colors = secondaryColors,
                    ) {
                        Text(
                            text = stringResource(R.string.spacepro_terminals_close_finished),
                            style = spatialMetaStyle(),
                            maxLines = 1,
                        )
                    }
                }
            }

            // Scoped error banner
            if (!errorRaw.isNullOrBlank()) {
                TerminalScopedErrorBanner(
                    errorRaw = errorRaw,
                    actionsEnabled = actionsEnabled && !busy,
                    onDismiss = {
                        if (actionsEnabled && !busy) callbacks.onDismissError(mid)
                    },
                )
            }

            // Wave 47 redacted Git receipt banner
            val gitReceipt = tp.gitReceiptFor(mid)
            if (gitReceipt != null) {
                TerminalGitReceiptBanner(
                    receipt = gitReceipt,
                    actionsEnabled = actionsEnabled,
                    onDismiss = { callbacks.onDismissGitReceipt(mid) },
                )
            }

            // 2-step Close Finished preview confirmation with explicit >= 24 dp dead-zone
            if (finishedPreview != null && finishedPreview.closed.isNotEmpty()) {
                val candidateIds = remember(finishedPreview) { finishedPreview.closed.map { it.pane } }
                Spacer(modifier = Modifier.height(SpatialTokens.DestructiveGap - SpatialTokens.GapCozy))
                Column(
                    modifier = Modifier
                        .fillMaxWidth()
                        .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                        .background(palette.dangerContainer)
                        .border(1.dp, palette.dangerAccent.copy(alpha = 0.45f), RoundedCornerShape(SpatialTokens.ControlRadius))
                        .padding(SpatialTokens.GapMin),
                    verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
                ) {
                    Text(
                        text = stringResource(R.string.spacepro_terminals_close_finished_confirm_prompt, candidateIds.size),
                        style = spatialMetaStyle().copy(fontWeight = FontWeight.Medium),
                        color = palette.dangerAccent,
                        maxLines = 2,
                    )
                    Row(
                        horizontalArrangement = Arrangement.spacedBy(SpatialTokens.DestructiveGap),
                        verticalAlignment = Alignment.CenterVertically,
                    ) {
                        val confirmCloseAll: () -> Unit = {
                            confirmHaptic()
                            callbacks.onConfirmCloseFinished(mid, candidateIds)
                        }
                        Button(
                            onClick = confirmCloseAll,
                            enabled = actionsEnabled && !busy,
                            size = ButtonDefaults.Regular,
                            modifier = Modifier.spatialCompactHitTarget(),
                            colors = ButtonDefaults.buttonColors(
                                containerColor = palette.dangerAccent,
                                contentColor = palette.onDangerAccent,
                            ),
                        ) {
                            Text(
                                text = stringResource(R.string.spacepro_terminals_close_finished_confirm_action, candidateIds.size),
                                style = spatialMetaStyle(),
                                maxLines = 1,
                            )
                        }
                        val cancelPreview: () -> Unit = { callbacks.onDismissFinishedPreview(mid) }
                        Button(
                            onClick = cancelPreview,
                            enabled = actionsEnabled && !busy,
                            size = ButtonDefaults.Regular,
                            modifier = Modifier.spatialCompactHitTarget(),
                            colors = ButtonDefaults.buttonColors(
                                containerColor = palette.controlFill,
                                contentColor = palette.primaryInk,
                            ),
                        ) {
                            Text(stringResource(R.string.spacepro_cancel), style = spatialMetaStyle(), maxLines = 1)
                        }
                    }
                }
            }

            // 2-step Close Pane / Close Tab confirmation with explicit >= 24 dp vertical dead-zone
            val activeDestructive = pendingDestructive
            if (activeDestructive != null) {
                Spacer(modifier = Modifier.height(SpatialTokens.DestructiveGap - SpatialTokens.GapCozy))
                Column(
                    modifier = Modifier
                        .fillMaxWidth()
                        .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                        .background(palette.dangerContainer)
                        .border(1.dp, palette.dangerAccent.copy(alpha = 0.45f), RoundedCornerShape(SpatialTokens.ControlRadius))
                        .padding(SpatialTokens.GapMin),
                    verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
                ) {
                    val promptText = when (activeDestructive) {
                        is PendingDestructiveTarget.ClosePane -> stringResource(
                            R.string.spacepro_terminals_close_pane_prompt,
                            SpatialTerminalPanesModel.paneDisplayTitle(activeDestructive.pane),
                        )
                        is PendingDestructiveTarget.CloseTab -> stringResource(
                            R.string.spacepro_terminals_close_tab_prompt,
                            SpatialTerminalPanesModel.tabDisplayLabel(activeDestructive.tab),
                        )
                    }
                    Text(
                        text = promptText,
                        style = spatialMetaStyle().copy(fontWeight = FontWeight.Medium),
                        color = palette.dangerAccent,
                        maxLines = 2,
                    )
                    Row(
                        horizontalArrangement = Arrangement.spacedBy(SpatialTokens.DestructiveGap),
                        verticalAlignment = Alignment.CenterVertically,
                    ) {
                        val confirmDestructive: () -> Unit = {
                            confirmHaptic()
                            when (activeDestructive) {
                                is PendingDestructiveTarget.ClosePane -> callbacks.onClosePane(
                                    mid,
                                    activeDestructive.pane.pane,
                                    activeDestructive.pane.terminal,
                                    activeDestructive.hostKind,
                                )
                                is PendingDestructiveTarget.CloseTab -> callbacks.onCloseTab(
                                    mid,
                                    activeDestructive.tab.id,
                                    activeDestructive.hostKind,
                                    activeDestructive.paneTerminals,
                                )
                            }
                            pendingDestructive = null
                        }
                        Button(
                            onClick = confirmDestructive,
                            enabled = actionsEnabled && !busy,
                            size = ButtonDefaults.Regular,
                            modifier = Modifier.spatialCompactHitTarget(),
                            colors = ButtonDefaults.buttonColors(
                                containerColor = palette.dangerAccent,
                                contentColor = palette.onDangerAccent,
                            ),
                        ) {
                            Text(
                                text = stringResource(
                                    when (activeDestructive) {
                                        is PendingDestructiveTarget.ClosePane -> R.string.spacepro_terminals_close_pane_confirm
                                        is PendingDestructiveTarget.CloseTab -> R.string.spacepro_terminals_close_tab_confirm
                                    },
                                ),
                                style = spatialMetaStyle(),
                                maxLines = 1,
                            )
                        }
                        val cancelDestructive: () -> Unit = { pendingDestructive = null }
                        Button(
                            onClick = cancelDestructive,
                            enabled = actionsEnabled && !busy,
                            size = ButtonDefaults.Regular,
                            modifier = Modifier.spatialCompactHitTarget(),
                            colors = ButtonDefaults.buttonColors(
                                containerColor = palette.controlFill,
                                contentColor = palette.primaryInk,
                            ),
                        ) {
                            Text(stringResource(R.string.spacepro_cancel), style = spatialMetaStyle(), maxLines = 1)
                        }
                    }
                }
            }

            // Host -> Workspace -> Tab -> Pane hierarchy
            val renderableHosts = remember(response, tp.canWrite, tp.newSpaceAvailable) {
                response?.hosts.orEmpty().filter { host ->
                    host.workspaces.isNotEmpty() ||
                        host.panes.isNotEmpty() ||
                        (tp.canWrite && host.newTab && tp.newSpaceAvailable)
                }
            }
            when {
                loading && response == null -> {
                    Text(
                        text = stringResource(R.string.spacepro_terminals_loading),
                        style = spatialMetaStyle(),
                        color = PicoTheme.colorScheme.labelSecondary,
                    )
                }
                renderableHosts.isEmpty() -> {
                    Text(
                        text = stringResource(R.string.spacepro_terminals_empty),
                        style = spatialMetaStyle(),
                        color = PicoTheme.colorScheme.labelSecondary,
                    )
                }
                else -> {
                    // P2-02(R19): Derive multi-host status from the complete inventory, matching coordinator validation.
                    val isMultiHost = response?.hosts.orEmpty().size > 1
                    val pendingLaunchPanes = tp.pendingLaunchPanesByMachine[mid].orEmpty()
                    val launcherError = state.agentModes.launchersErrorByMachine[
                        SpatialAgentModesModel.machineCatalogKey(mid, null)
                    ] ?: renderableHosts.firstNotNullOfOrNull { h ->
                        h.kind.trim().takeIf(String::isNotEmpty)?.let { kind ->
                            state.agentModes.launchersErrorByMachine[SpatialAgentModesModel.machineCatalogKey(mid, kind)]
                        }
                    }
                    if (!launcherError.isNullOrBlank()) {
                        // P2-04(R15): Surface launcher catalog retrieval failures with retry instead of hiding Run Agent silently.
                        Row(
                            modifier = Modifier.fillMaxWidth(),
                            verticalAlignment = Alignment.CenterVertically,
                            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                        ) {
                            Text(
                                text = localizedNotice(launcherError),
                                style = spatialMetaStyle(),
                                color = PicoTheme.colorScheme.labelSecondary,
                                maxLines = 2,
                                overflow = TextOverflow.Ellipsis,
                                modifier = Modifier.weight(1f),
                            )
                            TerminalCompactChip(
                                label = stringResource(R.string.spacepro_workbench_refresh),
                                enabled = actionsEnabled && !busy,
                                danger = false,
                                onTrigger = { callbacks.onRefreshPanes(mid) },
                            )
                        }
                    }
                    renderableHosts.forEach { host ->
                        val allowedLaunchers = remember(state.agentModes, state.workspaceMode, mid, host.kind, isMultiHost) {
                            val raw = if (isMultiHost) {
                                host.kind.trim().takeIf(String::isNotEmpty)?.let { kind ->
                                    state.agentModes.launchersFor(mid, kind)
                                } ?: if (state.workspaceMode == WorkspaceMode.Demo) SpatialAgentModesModel.demoLaunchers() else null
                            } else {
                                state.agentModes.launchersFor(mid, host.kind)
                                    ?: state.agentModes.launchersFor(mid, null)
                                    ?: if (state.workspaceMode == WorkspaceMode.Demo) SpatialAgentModesModel.demoLaunchers() else null
                            }
                            raw.orEmpty()
                                .filter { it.canRunHere && SpatialTerminalV2Model.isValidLauncher(it.name) }
                                .map { it.name }
                        }
                        TerminalHostSection(
                            machineId = mid,
                            host = host,
                            canWrite = tp.canWrite,
                            newSpaceAvailable = tp.newSpaceAvailable,
                            busy = busy,
                            allowedLaunchers = allowedLaunchers,
                            pendingLaunchPanes = pendingLaunchPanes,
                            renamingTabId = renamingTabId,
                            renameDraft = renameDraft,
                            onStartRenameTab = { tab ->
                                if (actionsEnabled) {
                                    pendingDestructive = null
                                    renamingTabId = tab.id
                                    renameDraft = tab.label
                                }
                            },
                            onRenameDraftChange = { renameDraft = it },
                            onSubmitRenameTab = { tab ->
                                if (actionsEnabled) {
                                    callbacks.onRenameTab(mid, tab.id, renameDraft, host.kind)
                                }
                            },
                            onCancelRenameTab = { if (actionsEnabled) renamingTabId = null },
                            onRequestClosePane = { pane ->
                                if (actionsEnabled) {
                                    renamingTabId = null
                                    pendingDestructive = PendingDestructiveTarget.ClosePane(pane, host.kind)
                                }
                            },
                            onRequestCloseTab = { tab, paneTerminals ->
                                if (actionsEnabled) {
                                    renamingTabId = null
                                    pendingDestructive = PendingDestructiveTarget.CloseTab(tab, host.kind, paneTerminals)
                                }
                            },
                            callbacks = callbacks,
                            actionsEnabled = actionsEnabled,
                        )
                    }
                }
            }
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun TerminalHostSection(
    machineId: String,
    host: PaneHost,
    canWrite: Boolean,
    newSpaceAvailable: Boolean,
    busy: Boolean,
    allowedLaunchers: List<String> = emptyList(),
    pendingLaunchPanes: Set<String> = emptySet(),
    renamingTabId: String?,
    renameDraft: String,
    onStartRenameTab: (PaneTab) -> Unit,
    onRenameDraftChange: (String) -> Unit,
    onSubmitRenameTab: (PaneTab) -> Unit,
    onCancelRenameTab: () -> Unit,
    onRequestClosePane: (PaneItem) -> Unit,
    onRequestCloseTab: (PaneTab, List<String>) -> Unit,
    callbacks: TerminalPaneCallbacks,
    actionsEnabled: Boolean = true,
) {
    val palette = LocalSpatialPalette.current
    val abilities = remember(host) { SpatialTerminalPanesModel.abilitiesForHost(host) }
    val groupedSpaces = remember(host) { SpatialTerminalPanesModel.groupHostSpacesAndTabs(host) }

    Column(
        modifier = Modifier.fillMaxWidth(),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
    ) {
        if (host.kind.isNotBlank()) {
            Text(
                text = host.kind.uppercase(),
                style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                color = PicoTheme.colorScheme.labelTertiary,
                maxLines = 1,
            )
        }

        groupedSpaces.forEach { groupedSpace ->
            val space = groupedSpace.space
            val groupedTabs = groupedSpace.tabs
            val hasAnyPanes = groupedTabs.any { it.panes.isNotEmpty() }

            Column(
                modifier = Modifier
                    .fillMaxWidth()
                    .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                    .background(palette.cardSurface)
                    .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
                    .padding(SpatialTokens.GapCozy),
                verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
            ) {
                Row(
                    modifier = Modifier.fillMaxWidth(),
                    horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
                    verticalAlignment = Alignment.CenterVertically,
                ) {
                    Column(
                        modifier = Modifier.weight(1f),
                        verticalArrangement = Arrangement.spacedBy(2.dp),
                    ) {
                        Row(
                            horizontalArrangement = Arrangement.spacedBy(8.dp),
                            verticalAlignment = Alignment.CenterVertically,
                        ) {
                            Text(
                                text = if (space.isHome) {
                                    stringResource(R.string.spacepro_terminals_home_space_label)
                                } else {
                                    SpatialTerminalPanesModel.workspaceDisplayLabel(space)
                                },
                                style = spatialBodyStyle().copy(fontWeight = FontWeight.SemiBold),
                                color = PicoTheme.colorScheme.labelPrimary,
                                maxLines = 1,
                                overflow = TextOverflow.Ellipsis,
                            )
                            if (space.isHome) {
                                WorkbenchTag(
                                    label = stringResource(R.string.spacepro_terminals_home_badge),
                                    accent = palette.needsYouText,
                                )
                            }
                            space.branch?.takeIf(String::isNotBlank)?.let { branch ->
                                WorkbenchTag(label = branch, accent = palette.secondaryInk)
                            }
                        }
                        space.cwd?.takeIf(String::isNotBlank)?.let { cwd ->
                            Text(
                                text = SpatialTerminalPanesModel.shortenPath(cwd),
                                style = spatialMetaStyle(),
                                color = PicoTheme.colorScheme.labelTertiary,
                                maxLines = 1,
                                overflow = TextOverflow.Ellipsis,
                            )
                        }
                    }
                    if (canWrite && host.newTab && (space.id.isNotBlank() || newSpaceAvailable)) {
                        val openTab: () -> Unit = { callbacks.onOpenNewTab(machineId, space.id, host.kind) }
                        Button(
                            onClick = openTab,
                            enabled = actionsEnabled && !busy,
                            size = ButtonDefaults.Regular,
                            modifier = Modifier.spatialCompactHitTarget(),
                            colors = ButtonDefaults.buttonColors(
                                containerColor = palette.controlFill,
                                contentColor = palette.primaryInk,
                            ),
                        ) {
                            Text(stringResource(R.string.spacepro_terminals_new_tab), style = spatialMetaStyle(), maxLines = 1)
                        }
                    }
                }

                // P2-02(R24): Gate workspace Git actions on membership in the authoritative workspace list.
                if (canWrite && abilities.git && space.id.isNotBlank() && host.workspaces.any { it.id == space.id }) {
                    // P1-02(R4): Key push confirmation by branch and cwd so external branch/repo switches invalidate it.
                    var confirmPush by remember(machineId, host.kind, space.id, space.branch, space.cwd) { mutableStateOf(false) }
                    FlowRow(
                        modifier = Modifier.fillMaxWidth(),
                        horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                    ) {
                        TerminalCompactChip(
                            label = stringResource(R.string.spacepro_terminals_git_fetch),
                            enabled = actionsEnabled && !busy,
                            danger = false,
                            onTrigger = {
                                confirmPush = false
                                callbacks.onGitAction(machineId, PaneGitOp.Fetch, null, space.id, host.kind, null, null)
                            },
                        )
                        TerminalCompactChip(
                            label = stringResource(R.string.spacepro_terminals_git_pull),
                            enabled = actionsEnabled && !busy,
                            danger = false,
                            onTrigger = {
                                confirmPush = false
                                callbacks.onGitAction(machineId, PaneGitOp.Pull, null, space.id, host.kind, null, null)
                            },
                        )
                        Spacer(modifier = Modifier.width(SpatialTokens.DestructiveGap - SpatialTokens.GapMin))
                        // P1-01(R6): Only enable Push when both authoritative branch and cwd are known for confirmation.
                        val pushTargetKnown = !space.branch.isNullOrBlank() && !space.cwd.isNullOrBlank()
                        TerminalCompactChip(
                            label = stringResource(R.string.spacepro_terminals_git_push),
                            enabled = actionsEnabled && !busy && pushTargetKnown,
                            danger = true,
                            onTrigger = { confirmPush = !confirmPush },
                        )
                    }
                    // P1-01(R1): Mandatory 2-step confirmation before pushing commits to the upstream remote!
                    if (confirmPush) {
                        val confirmHaptic = rememberSpatialConfirmHaptic()
                        Spacer(modifier = Modifier.height(SpatialTokens.DestructiveGap - SpatialTokens.GapCozy))
                        Column(
                            modifier = Modifier
                                .fillMaxWidth()
                                .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                                .background(palette.dangerContainer)
                                .border(SpatialTokens.Hairline, palette.dangerAccent.copy(alpha = 0.45f), RoundedCornerShape(SpatialTokens.ControlRadius))
                                .padding(SpatialTokens.GapMin),
                            verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
                        ) {
                            Text(
                                text = stringResource(
                                    R.string.spacepro_terminals_git_push_prompt,
                                    SpatialTerminalPanesModel.workspaceDisplayLabel(space),
                                ),
                                style = spatialMetaStyle().copy(fontWeight = FontWeight.Medium),
                                color = palette.dangerAccent,
                                maxLines = 2,
                            )
                            Row(
                                horizontalArrangement = Arrangement.spacedBy(SpatialTokens.DestructiveGap),
                                verticalAlignment = Alignment.CenterVertically,
                            ) {
                                Button(
                                    onClick = {
                                        confirmHaptic()
                                        confirmPush = false
                                        callbacks.onGitAction(
                                            machineId,
                                            PaneGitOp.Push,
                                            null,
                                            space.id,
                                            host.kind,
                                            space.branch,
                                            space.cwd,
                                        )
                                    },
                                    enabled = actionsEnabled && !busy,
                                    size = ButtonDefaults.Regular,
                                    modifier = Modifier.spatialCompactHitTarget(),
                                    colors = ButtonDefaults.buttonColors(
                                        containerColor = palette.dangerAccent,
                                        contentColor = palette.onDangerAccent,
                                    ),
                                ) {
                                    Text(
                                        text = stringResource(R.string.spacepro_terminals_git_push_confirm),
                                        style = spatialMetaStyle(),
                                        maxLines = 1,
                                    )
                                }
                                Button(
                                    onClick = { confirmPush = false },
                                    enabled = actionsEnabled && !busy,
                                    size = ButtonDefaults.Regular,
                                    modifier = Modifier.spatialCompactHitTarget(),
                                    colors = ButtonDefaults.buttonColors(
                                        containerColor = palette.controlFill,
                                        contentColor = palette.primaryInk,
                                    ),
                                ) {
                                    Text(stringResource(R.string.spacepro_cancel), style = spatialMetaStyle(), maxLines = 1)
                                }
                            }
                        }
                    }
                }

                if (groupedTabs.isEmpty() && !hasAnyPanes) {
                    Text(
                        text = stringResource(R.string.spacepro_terminals_empty),
                        style = spatialMetaStyle(),
                        color = PicoTheme.colorScheme.labelSecondary,
                    )
                }

                groupedTabs.forEach { groupedTab ->
                    val tab = groupedTab.tab
                    val tabPanes = groupedTab.panes
                    val tabTerminals = remember(tabPanes) {
                        tabPanes.map { it.terminal.ifBlank { it.pane } }
                    }
                    Column(
                        modifier = Modifier.fillMaxWidth(),
                        verticalArrangement = Arrangement.spacedBy(6.dp),
                    ) {
                        if (tab.id.isNotBlank()) {
                            FlowRow(
                                modifier = Modifier.fillMaxWidth(),
                                horizontalArrangement = Arrangement.spacedBy(8.dp),
                                verticalArrangement = Arrangement.spacedBy(6.dp),
                            ) {
                                Text(
                                    text = stringResource(
                                        R.string.spacepro_terminals_tab_prefix,
                                        SpatialTerminalPanesModel.tabDisplayLabel(tab),
                                    ),
                                    style = spatialMetaStyle().copy(fontWeight = FontWeight.Medium),
                                    color = PicoTheme.colorScheme.labelSecondary,
                                    modifier = Modifier
                                        .align(Alignment.CenterVertically)
                                        .weight(1f),
                                    maxLines = 1,
                                    overflow = TextOverflow.Ellipsis,
                                )
                                if (canWrite && abilities.rename) {
                                    val toggleRename: () -> Unit = {
                                        if (renamingTabId == tab.id) onCancelRenameTab() else onStartRenameTab(tab)
                                    }
                                    TerminalCompactChip(
                                        label = stringResource(R.string.spacepro_agent_rename),
                                        enabled = actionsEnabled && !busy,
                                        danger = false,
                                        onTrigger = toggleRename,
                                    )
                                }
                                if (canWrite && abilities.closeTab) {
                                    Spacer(modifier = Modifier.width(SpatialTokens.DestructiveGap - 8.dp))
                                    val askCloseTab: () -> Unit = { onRequestCloseTab(tab, tabTerminals) }
                                    TerminalCompactChip(
                                        label = stringResource(R.string.spacepro_terminals_close_tab),
                                        enabled = actionsEnabled && !busy,
                                        danger = true,
                                        onTrigger = askCloseTab,
                                    )
                                }
                            }

                            if (renamingTabId == tab.id) {
                                Row(
                                    modifier = Modifier.fillMaxWidth(),
                                    horizontalArrangement = Arrangement.spacedBy(8.dp),
                                    verticalAlignment = Alignment.CenterVertically,
                                ) {
                                    Box(
                                        modifier = Modifier
                                            .weight(1f)
                                            .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                                            .background(palette.readingInset)
                                            .border(1.dp, palette.strongAccentInk, RoundedCornerShape(SpatialTokens.ControlRadius))
                                            .padding(horizontal = 12.dp, vertical = 10.dp),
                                        contentAlignment = Alignment.CenterStart,
                                    ) {
                                        if (renameDraft.isEmpty()) {
                                            Text(
                                                text = stringResource(R.string.spacepro_terminals_rename_tab_placeholder),
                                                style = spatialMetaStyle(),
                                                color = PicoTheme.colorScheme.labelTertiary,
                                                maxLines = 1,
                                            )
                                        }
                                        BasicTextField(
                                            value = renameDraft,
                                            onValueChange = onRenameDraftChange,
                                            enabled = actionsEnabled && !busy,
                                            singleLine = true,
                                            textStyle = spatialMetaStyle().copy(color = palette.primaryInk),
                                            cursorBrush = SolidColor(palette.strongAccentInk),
                                            keyboardOptions = KeyboardOptions(imeAction = ImeAction.Done),
                                            keyboardActions = KeyboardActions(
                                                onDone = {
                                                    if (actionsEnabled && !busy && SpatialTerminalPanesModel.isValidTabLabel(renameDraft)) {
                                                        onSubmitRenameTab(tab)
                                                    }
                                                },
                                            ),
                                            modifier = Modifier.fillMaxWidth(),
                                        )
                                    }
                                    val saveRename: () -> Unit = { onSubmitRenameTab(tab) }
                                    Button(
                                        onClick = saveRename,
                                        enabled = actionsEnabled && !busy && SpatialTerminalPanesModel.isValidTabLabel(renameDraft),
                                        size = ButtonDefaults.Regular,
                                        modifier = Modifier.spatialCompactHitTarget(),
                                        colors = ButtonDefaults.buttonColors(
                                            containerColor = palette.accentFill,
                                            contentColor = palette.onAccent,
                                        ),
                                    ) {
                                        Text(stringResource(R.string.spacepro_agent_rename_save), style = spatialMetaStyle(), maxLines = 1)
                                    }
                                }
                            }
                        }

                        tabPanes.forEach { pane ->
                            TerminalPaneRow(
                                pane = pane,
                                abilities = abilities,
                                canWrite = canWrite,
                                busy = busy,
                                actionsEnabled = actionsEnabled,
                                allowedLaunchers = allowedLaunchers,
                                isPendingLaunch = pane.pane in pendingLaunchPanes,
                                onOpen = { callbacks.onOpenPane(machineId, pane, host.kind) },
                                onSplit = { dir -> callbacks.onSplitPane(machineId, pane.pane, dir, host.kind) },
                                onRunAgent = { launcher -> callbacks.onRunAgentInPane(machineId, pane.pane, launcher, host.kind) },
                                onRequestClose = { onRequestClosePane(pane) },
                            )
                        }
                    }
                }
            }
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun TerminalPaneRow(
    pane: PaneItem,
    abilities: HostAbilities,
    canWrite: Boolean,
    busy: Boolean,
    actionsEnabled: Boolean = true,
    allowedLaunchers: List<String> = emptyList(),
    isPendingLaunch: Boolean = false,
    onOpen: () -> Unit,
    onSplit: (PaneSplitDirection) -> Unit,
    onRunAgent: (String) -> Unit = {},
    onRequestClose: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    val shape = RoundedCornerShape(SpatialTokens.ControlRadius)
    val title = remember(pane) { SpatialTerminalPanesModel.paneDisplayTitle(pane) }
    val subtitle = remember(pane) { SpatialTerminalPanesModel.paneSubtitle(pane) }
    // P2-08(R8): Treat panes with an active `agent` field (including Demo Run Agent with sessionId = null) as Agent rows!
    val isAgentPane = !pane.sessionId.isNullOrBlank() || !pane.agent.isNullOrBlank()
    val canRunAgentHere = canWrite && abilities.runHere && !isAgentPane && !isPendingLaunch && pane.agent.isNullOrBlank() && allowedLaunchers.isNotEmpty()
    var runAgentOpen by remember(pane.pane) { mutableStateOf(false) }
    // P2-04(R9): Preserve user's selected launcher across catalog updates that retain it; fall back only if removed.
    var launcherDraft by remember(pane.pane) {
        mutableStateOf(allowedLaunchers.firstOrNull().orEmpty())
    }
    LaunchedEffect(allowedLaunchers) {
        if (launcherDraft !in allowedLaunchers) {
            launcherDraft = allowedLaunchers.firstOrNull().orEmpty()
        }
    }
    val openTrigger: () -> Unit = onOpen

    Column(
        modifier = Modifier
            .fillMaxWidth()
            .clip(shape)
            .background(palette.selectedSurface)
            .border(1.dp, palette.subtleBorder, shape)
            .then(if (palette.isDark) Modifier else Modifier.spatialHoverEffect())
            .clickable(enabled = actionsEnabled && !busy, role = Role.Button, onClick = openTrigger)
            .padding(horizontal = 14.dp, vertical = 10.dp),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
    ) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            horizontalArrangement = Arrangement.spacedBy(10.dp),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            StatusDot(
                color = if (isAgentPane) palette.workingDot else palette.unreadDot,
                size = 9.dp,
            )
            Column(modifier = Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(2.dp)) {
                Text(
                    text = title,
                    style = spatialBodyStyle().copy(fontWeight = FontWeight.Medium),
                    color = PicoTheme.colorScheme.labelPrimary,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
                if (subtitle.isNotBlank()) {
                    Text(
                        text = subtitle,
                        style = spatialMetaStyle(),
                        color = PicoTheme.colorScheme.labelSecondary,
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
                    )
                }
            }
            WorkbenchTag(
                label = stringResource(
                    if (isAgentPane) R.string.spacepro_terminals_pane_agent_badge
                    else R.string.spacepro_terminals_pane_shell_badge,
                ),
                accent = if (isAgentPane) palette.workingText else palette.unreadText,
            )
        }

        if (canWrite && (abilities.split || canRunAgentHere || abilities.closePane)) {
            FlowRow(
                modifier = Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
            ) {
                if (abilities.split) {
                    val splitRight: () -> Unit = { onSplit(PaneSplitDirection.Right) }
                    val splitDown: () -> Unit = { onSplit(PaneSplitDirection.Down) }
                    TerminalCompactChip(
                        label = stringResource(R.string.spacepro_terminals_split_right),
                        enabled = actionsEnabled && !busy,
                        danger = false,
                        onTrigger = splitRight,
                    )
                    TerminalCompactChip(
                        label = stringResource(R.string.spacepro_terminals_split_down),
                        enabled = actionsEnabled && !busy,
                        danger = false,
                        onTrigger = splitDown,
                    )
                }
                if (canRunAgentHere) {
                    TerminalCompactChip(
                        label = stringResource(R.string.spacepro_terminals_run_agent),
                        enabled = actionsEnabled && !busy,
                        danger = false,
                        onTrigger = { runAgentOpen = !runAgentOpen },
                    )
                }
                if (abilities.closePane) {
                    if (abilities.split || canRunAgentHere) {
                        Spacer(modifier = Modifier.width(SpatialTokens.DestructiveGap - 8.dp))
                    }
                    val askClose: () -> Unit = onRequestClose
                    TerminalCompactChip(
                        label = stringResource(R.string.spacepro_terminals_close_pane),
                        enabled = actionsEnabled && !busy,
                        danger = true,
                        onTrigger = askClose,
                    )
                }
            }
            if (canRunAgentHere && runAgentOpen) {
                Column(
                    modifier = Modifier.fillMaxWidth(),
                    verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                ) {
                    FlowRow(
                        modifier = Modifier.fillMaxWidth(),
                        horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                    ) {
                        allowedLaunchers.forEach { preset ->
                            TerminalCompactChip(
                                label = preset,
                                enabled = actionsEnabled && !busy,
                                danger = false,
                                onTrigger = { launcherDraft = preset },
                            )
                        }
                    }
                    Row(
                        modifier = Modifier.fillMaxWidth(),
                        horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                        verticalAlignment = Alignment.CenterVertically,
                    ) {
                        Box(
                            modifier = Modifier
                                .weight(1f)
                                .defaultMinSize(minHeight = SpatialTokens.CompactHitMin)
                                .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                                .background(palette.readingInset)
                                .border(SpatialTokens.Hairline, palette.strongAccentInk, RoundedCornerShape(SpatialTokens.ControlRadius))
                                .padding(horizontal = SpatialTokens.FieldPaddingHorizontal, vertical = SpatialTokens.FieldPaddingVertical),
                            contentAlignment = Alignment.CenterStart,
                        ) {
                            if (launcherDraft.isEmpty()) {
                                Text(
                                    text = stringResource(R.string.spacepro_terminals_run_agent_placeholder),
                                    style = spatialMetaStyle(),
                                    color = PicoTheme.colorScheme.labelTertiary,
                                    maxLines = 1,
                                )
                            }
                            BasicTextField(
                                value = launcherDraft,
                                onValueChange = { launcherDraft = it },
                                enabled = actionsEnabled && !busy,
                                singleLine = true,
                                textStyle = spatialMetaStyle().copy(color = palette.primaryInk),
                                cursorBrush = SolidColor(palette.strongAccentInk),
                                keyboardOptions = KeyboardOptions(imeAction = ImeAction.Go),
                                keyboardActions = KeyboardActions(
                                    onGo = {
                                        val candidate = launcherDraft.trim()
                                        if (actionsEnabled && !busy && candidate in allowedLaunchers && SpatialTerminalV2Model.isValidLauncher(candidate)) {
                                            onRunAgent(candidate)
                                            runAgentOpen = false
                                        }
                                    },
                                ),
                                modifier = Modifier.fillMaxWidth(),
                            )
                        }
                        Button(
                            onClick = {
                                val candidate = launcherDraft.trim()
                                if (candidate in allowedLaunchers && SpatialTerminalV2Model.isValidLauncher(candidate)) {
                                    onRunAgent(candidate)
                                    runAgentOpen = false
                                }
                            },
                            enabled = actionsEnabled && !busy && launcherDraft.trim() in allowedLaunchers && SpatialTerminalV2Model.isValidLauncher(launcherDraft),
                            size = ButtonDefaults.Regular,
                            modifier = Modifier.spatialCompactHitTarget(),
                            colors = ButtonDefaults.buttonColors(
                                containerColor = palette.accentFill,
                                contentColor = palette.onAccent,
                            ),
                        ) {
                            Text(
                                text = stringResource(R.string.spacepro_terminals_run_agent_start),
                                style = spatialMetaStyle(),
                                maxLines = 1,
                            )
                        }
                        Button(
                            onClick = { runAgentOpen = false },
                            enabled = actionsEnabled && !busy,
                            size = ButtonDefaults.Regular,
                            modifier = Modifier.spatialCompactHitTarget(),
                            colors = ButtonDefaults.buttonColors(
                                containerColor = palette.controlFill,
                                contentColor = palette.primaryInk,
                            ),
                        ) {
                            Text(stringResource(R.string.spacepro_cancel), style = spatialMetaStyle(), maxLines = 1)
                        }
                    }
                }
            }
        }
    }
}

/**
 * Toolbar displayed above [LiveTerminalPanel] when inspecting a standalone `pane:` terminal
 * (`SubwindowMode.TerminalPane`), exposing Split Right/Down and 2-step confirmed Close Pane.
 */
@OptIn(ExperimentalLayoutApi::class)
@Composable
internal fun SpatialStandaloneTerminalToolbar(
    mode: SubwindowMode.TerminalPane,
    state: SpatialUiState,
    callbacks: TerminalPaneCallbacks,
    modifier: Modifier = Modifier,
) {
    val palette = LocalSpatialPalette.current
    val confirmHaptic = rememberSpatialConfirmHaptic()
    val tp = state.terminalPanes
    val machineId = mode.paneKey.machineId
    val abilities = remember(tp.hostAbilities, machineId, mode.hostKind) {
        tp.hostAbilities.forHost(machineId, mode.hostKind)
    }
    val busy = tp.isBusy(machineId)
    val errorRaw = tp.errorFor(machineId)
    // P2-03(R26): Keep Split disabled until cached inventory confirms the newly opened pane exists.
    val paneConfirmed = remember(tp.panesByMachine, machineId, mode.hostKind, mode.paneId) {
        tp.responseFor(machineId)?.hosts
            ?.any { h -> (mode.hostKind == null || h.kind == mode.hostKind) && h.panes.any { it.pane == mode.paneId } }
            ?: false
    }
    val paneDisplayTitle = if (mode.isHomeSpace && mode.title.isBlank()) {
        stringResource(R.string.spacepro_terminals_home_shell)
    } else {
        mode.title.ifBlank { mode.paneId }
    }
    var confirmClose by remember(mode.paneKey) { mutableStateOf(false) }
    val toolbarScrollState = rememberScrollState()

    Column(
        modifier = modifier
            .fillMaxWidth()
            .verticalScroll(toolbarScrollState)
            .padding(horizontal = 20.dp),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
    ) {
        if (tp.canWrite && (abilities.split || abilities.closePane)) {
            FlowRow(
                modifier = Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
            ) {
                if (abilities.split) {
                    val splitRight: () -> Unit = {
                        confirmClose = false
                        callbacks.onSplitPane(machineId, mode.paneId, PaneSplitDirection.Right, mode.hostKind)
                    }
                    val splitDown: () -> Unit = {
                        confirmClose = false
                        callbacks.onSplitPane(machineId, mode.paneId, PaneSplitDirection.Down, mode.hostKind)
                    }
                    TerminalCompactChip(
                        label = stringResource(R.string.spacepro_terminals_split_right),
                        enabled = !busy && paneConfirmed,
                        danger = false,
                        onTrigger = splitRight,
                    )
                    TerminalCompactChip(
                        label = stringResource(R.string.spacepro_terminals_split_down),
                        enabled = !busy && paneConfirmed,
                        danger = false,
                        onTrigger = splitDown,
                    )
                }
                if (abilities.closePane) {
                    if (abilities.split) {
                        Spacer(modifier = Modifier.width(SpatialTokens.DestructiveGap - SpatialTokens.GapCozy))
                    }
                    val toggleConfirmClose: () -> Unit = { confirmClose = !confirmClose }
                    TerminalCompactChip(
                        label = stringResource(R.string.spacepro_terminals_close_pane),
                        enabled = !busy,
                        danger = true,
                        onTrigger = toggleConfirmClose,
                    )
                }
            }
        }

        if (confirmClose && tp.canWrite && abilities.closePane) {
            Spacer(modifier = Modifier.height(SpatialTokens.DestructiveGap - SpatialTokens.GapCozy))
            Column(
                modifier = Modifier
                    .fillMaxWidth()
                    .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                    .background(palette.dangerContainer)
                    .border(1.dp, palette.dangerAccent.copy(alpha = 0.45f), RoundedCornerShape(SpatialTokens.ControlRadius))
                    .padding(horizontal = SpatialTokens.GapMin, vertical = SpatialTokens.GapCozy),
                verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
            ) {
                Text(
                    text = stringResource(R.string.spacepro_terminals_close_pane_prompt, paneDisplayTitle),
                    style = spatialMetaStyle().copy(fontWeight = FontWeight.Medium),
                    color = palette.dangerAccent,
                    maxLines = 2,
                )
                Row(
                    horizontalArrangement = Arrangement.spacedBy(SpatialTokens.DestructiveGap),
                    verticalAlignment = Alignment.CenterVertically,
                ) {
                    val doClose: () -> Unit = {
                        confirmHaptic()
                        confirmClose = false
                        callbacks.onClosePane(machineId, mode.paneId, mode.paneKey.sessionId, mode.hostKind)
                    }
                    Button(
                        onClick = doClose,
                        enabled = !busy,
                        size = ButtonDefaults.Regular,
                        modifier = Modifier.spatialCompactHitTarget(),
                        colors = ButtonDefaults.buttonColors(
                            containerColor = palette.dangerAccent,
                            contentColor = palette.onDangerAccent,
                        ),
                    ) {
                        Text(stringResource(R.string.spacepro_terminals_close_pane_confirm), style = spatialMetaStyle(), maxLines = 1)
                    }
                    val cancel: () -> Unit = { confirmClose = false }
                    Button(
                        onClick = cancel,
                        size = ButtonDefaults.Regular,
                        modifier = Modifier.spatialCompactHitTarget(),
                        colors = ButtonDefaults.buttonColors(
                            containerColor = palette.controlFill,
                            contentColor = palette.primaryInk,
                        ),
                    ) {
                        Text(stringResource(R.string.spacepro_cancel), style = spatialMetaStyle(), maxLines = 1)
                    }
                }
            }
        }

        if (!errorRaw.isNullOrBlank()) {
            TerminalScopedErrorBanner(
                errorRaw = errorRaw,
                onDismiss = { callbacks.onDismissError(machineId) },
            )
        }

        // Wave 47 optional standalone terminal tools (Zoom, Find, Search bar, and 11-key Control Deck)
        // start hidden by default behind an atomic expand toggle (`P1-01(R13)` progressive disclosure).
        val viewPrefs = tp.viewPrefsFor(mode.paneKey)
        var toolsExpanded by remember(mode.paneKey) { mutableStateOf(false) }
        val showTools = toolsExpanded || viewPrefs.searchOpen
        val paneSnapshot = state.terminalSnapshots[mode.paneKey]
        val hasLines = paneSnapshot?.styledLines?.isNotEmpty() == true || paneSnapshot?.lines?.isNotEmpty() == true
        val paneCanType = when {
            state.workspaceMode == WorkspaceMode.Demo -> true
            // P1-02(R3): Standalone `pane:` streams only accept `terminal.input` while Active (never Fitted).
            else -> paneSnapshot?.isLive == true && paneSnapshot.controlState == SpatialTerminalControlState.Active
        }
        // P2-03(R14) / P2-02(R15): Always visibly expand/collapse and auto-scroll newly opened tools/Find into view.
        LaunchedEffect(showTools, viewPrefs.searchOpen) {
            if (showTools) {
                toolbarScrollState.animateScrollTo(toolbarScrollState.maxValue)
            }
        }
        val onToggleTools: () -> Unit = {
            if (showTools) {
                toolsExpanded = false
                if (viewPrefs.searchOpen) {
                    callbacks.onToggleSearch(mode.paneKey)
                }
            } else {
                toolsExpanded = true
            }
        }
        val toolsToggleLabel = stringResource(R.string.spacepro_terminal_tools_toggle) + if (showTools) " ▾" else " ▸"
        Row(
            modifier = Modifier.fillMaxWidth(),
            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            TerminalCompactChip(
                label = toolsToggleLabel,
                enabled = true,
                danger = false,
                onTrigger = onToggleTools,
            )
        }
        if (showTools) {
            FlowRow(
                modifier = Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
            ) {
                SpatialTerminalZoomAndFindControls(
                    fontZoom = viewPrefs.fontZoom,
                    showFindToggle = hasLines,
                    searchOpen = viewPrefs.searchOpen,
                    onZoomChange = { callbacks.onUpdateFontZoom(mode.paneKey, it) },
                    onToggleSearch = { callbacks.onToggleSearch(mode.paneKey) },
                )
            }
            if (viewPrefs.searchOpen) {
                SpatialTerminalSearchBar(
                    query = viewPrefs.searchQuery,
                    activeMatchIndex = viewPrefs.activeMatchIndex,
                    matchCount = viewPrefs.matches.size,
                    onQueryChange = { callbacks.onSearchQueryChange(mode.paneKey, it) },
                    onStepMatch = { delta -> callbacks.onStepSearchMatch(mode.paneKey, delta) },
                    onClose = { callbacks.onToggleSearch(mode.paneKey) },
                )
            }
            SpatialTerminalControlKeyDeck(
                enabled = paneCanType,
                onSendKey = { wireKey -> val _ = callbacks.onSendTerminalKeys(mode.paneKey, listOf(wireKey), "") },
            )
        }
    }
}

/**
 * Shared Take Over recovery chip rendered inside [LiveTerminalPanel] (for Agent inspectors,
 * detached Agent windows, and standalone terminal panes) whenever control is `Busy` or `TakenOver`.
 */
@Composable
internal fun SpatialTerminalControlTakeOverAction(
    sessionKey: SessionKey,
    controlState: SpatialTerminalControlState,
    onTakeOverTerminal: ((SessionKey) -> Unit)?,
) {
    val canTakeOver = onTakeOverTerminal != null &&
        (controlState == SpatialTerminalControlState.Busy || controlState == SpatialTerminalControlState.TakenOver)
    if (!canTakeOver) return
    val takeOver: () -> Unit = { onTakeOverTerminal(sessionKey) }
    TerminalCompactChip(
        label = stringResource(R.string.spacepro_terminal_take_over),
        enabled = true,
        danger = false,
        onTrigger = takeOver,
    )
}

/**
 * Shared Wave 47 font zoom and scrollback search toggle controls rendered inside [LiveTerminalPanel]
 * alongside [SpatialTerminalControlTakeOverAction].
 */
@Composable
internal fun SpatialTerminalZoomAndFindControls(
    fontZoom: Float,
    showFindToggle: Boolean,
    searchOpen: Boolean,
    onZoomChange: (Float) -> Unit,
    onToggleSearch: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    val metaStyle = spatialMetaStyle()
    val zoomControlColors = ButtonDefaults.buttonColors(
        containerColor = palette.controlFill,
        contentColor = palette.primaryInk,
    )
    val zoomResetDesc = stringResource(R.string.spacepro_terminal_zoom_reset)
    Button(
        onClick = { onZoomChange(SpatialTerminalV2Model.stepFontZoom(fontZoom, -1)) },
        enabled = fontZoom > SpatialTerminalV2Model.MIN_FONT_ZOOM,
        size = ButtonDefaults.Regular,
        modifier = Modifier.spatialCompactHitTarget(),
        colors = zoomControlColors,
    ) {
        Text(text = stringResource(R.string.spacepro_terminal_zoom_out), style = metaStyle, maxLines = 1)
    }
    Button(
        onClick = { onZoomChange(SpatialTerminalV2Model.DEFAULT_FONT_ZOOM) },
        size = ButtonDefaults.Regular,
        modifier = Modifier
            .spatialCompactHitTarget()
            .semantics { contentDescription = zoomResetDesc },
        colors = zoomControlColors,
    ) {
        Text(
            text = SpatialTerminalV2Model.formatFontZoomPercent(fontZoom),
            style = metaStyle,
            maxLines = 1,
        )
    }
    Button(
        onClick = { onZoomChange(SpatialTerminalV2Model.stepFontZoom(fontZoom, +1)) },
        enabled = fontZoom < SpatialTerminalV2Model.MAX_FONT_ZOOM,
        size = ButtonDefaults.Regular,
        modifier = Modifier.spatialCompactHitTarget(),
        colors = zoomControlColors,
    ) {
        Text(text = stringResource(R.string.spacepro_terminal_zoom_in), style = metaStyle, maxLines = 1)
    }
    if (showFindToggle) {
        Button(
            onClick = onToggleSearch,
            size = ButtonDefaults.Regular,
            modifier = Modifier.spatialCompactHitTarget(),
            colors = ButtonDefaults.buttonColors(
                containerColor = if (searchOpen) palette.accentFill else palette.controlFill,
                contentColor = if (searchOpen) palette.onAccent else palette.primaryInk,
            ),
        ) {
            Text(text = stringResource(R.string.spacepro_terminal_find), style = metaStyle, maxLines = 1)
        }
    }
}

/** Shared Wave 47 bounded scrollback search bar rendered inside [LiveTerminalPanel]. */
@Composable
internal fun SpatialTerminalSearchBar(
    query: String,
    activeMatchIndex: Int,
    matchCount: Int,
    onQueryChange: (String) -> Unit,
    onStepMatch: (Int) -> Unit,
    onClose: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    val metaStyle = spatialMetaStyle()
    val searchColors = ButtonDefaults.buttonColors(
        containerColor = palette.controlFill,
        contentColor = palette.primaryInk,
    )
    Row(
        modifier = Modifier.fillMaxWidth(),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
    ) {
        TextField(
            value = query,
            onValueChange = onQueryChange,
            modifier = Modifier.weight(1f).defaultMinSize(minHeight = SpatialTokens.CompactHitMin),
            placeholder = { Text(text = stringResource(R.string.spacepro_terminal_find_placeholder), style = metaStyle) },
            singleLine = true,
        )
        Text(
            text = stringResource(
                R.string.spacepro_terminal_find_count,
                if (matchCount == 0) 0 else activeMatchIndex + 1,
                matchCount,
            ),
            style = metaStyle,
            color = palette.secondaryInk,
            maxLines = 1,
        )
        Button(
            onClick = { onStepMatch(-1) },
            enabled = matchCount > 0,
            size = ButtonDefaults.Regular,
            modifier = Modifier.spatialCompactHitTarget(),
            colors = searchColors,
        ) {
            Text(text = stringResource(R.string.spacepro_terminal_find_prev), style = metaStyle, maxLines = 1)
        }
        Button(
            onClick = { onStepMatch(+1) },
            enabled = matchCount > 0,
            size = ButtonDefaults.Regular,
            modifier = Modifier.spatialCompactHitTarget(),
            colors = searchColors,
        ) {
            Text(text = stringResource(R.string.spacepro_terminal_find_next), style = metaStyle, maxLines = 1)
        }
        Button(
            onClick = onClose,
            size = ButtonDefaults.Regular,
            modifier = Modifier.spatialCompactHitTarget(),
            colors = searchColors,
        ) {
            Text(text = stringResource(R.string.spacepro_close), style = metaStyle, maxLines = 1)
        }
    }
}

/** Shared Wave 47 horizontally scrollable 11-key control deck rendered inside [LiveTerminalPanel]. */
@Composable
internal fun SpatialTerminalControlKeyDeck(
    enabled: Boolean,
    onSendKey: (String) -> Unit,
) {
    val palette = LocalSpatialPalette.current
    val metaStyle = spatialMetaStyle()
    val keyColors = ButtonDefaults.buttonColors(
        containerColor = palette.controlFill,
        contentColor = palette.primaryInk,
    )
    LazyRow(
        modifier = Modifier.fillMaxWidth(),
        horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
    ) {
        items(items = SpatialTerminalV2Model.controlKeyDeck, key = { it.wireKey }) { deckKey ->
            Button(
                onClick = { onSendKey(deckKey.wireKey) },
                enabled = enabled,
                size = ButtonDefaults.Regular,
                modifier = Modifier.spatialCompactHitTarget(),
                colors = keyColors,
            ) {
                Text(text = stringResource(deckKey.labelRes), style = metaStyle, maxLines = 1)
            }
        }
    }
}

@Composable
private fun TerminalCompactChip(
    label: String,
    enabled: Boolean,
    danger: Boolean,
    onTrigger: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    val shape = RoundedCornerShape(SpatialTokens.PillRadius)
    val bg = if (danger) palette.dangerContainer else palette.controlFill
    val fg = if (danger) palette.dangerAccent else palette.primaryInk
    val borderColor = if (danger) palette.dangerAccent.copy(alpha = 0.45f) else palette.subtleBorder
    val trigger: () -> Unit = onTrigger
    Box(
        modifier = Modifier
            .defaultMinSize(minWidth = SpatialTokens.CompactHitMin, minHeight = SpatialTokens.CompactHitMin)
            .clip(shape)
            .background(if (enabled) bg else bg.copy(alpha = 0.55f))
            .border(1.dp, borderColor, shape)
            .then(if (palette.isDark) Modifier else Modifier.spatialHoverEffect())
            .clickable(enabled = enabled, role = Role.Button, onClick = trigger)
            .padding(horizontal = 14.dp, vertical = 8.dp),
        contentAlignment = Alignment.Center,
    ) {
        Text(
            text = label,
            style = spatialMetaStyle().copy(fontWeight = FontWeight.Medium),
            color = fg,
            maxLines = 1,
            overflow = TextOverflow.Ellipsis,
        )
    }
}

@Composable
internal fun TerminalDrawerToggleButton(
    expanded: Boolean,
    onToggle: () -> Unit,
    actionsEnabled: Boolean = true,
) {
    val palette = LocalSpatialPalette.current
    val expandedDesc = stringResource(R.string.spacepro_state_expanded)
    val collapsedDesc = stringResource(R.string.spacepro_state_collapsed)
    val toggle: () -> Unit = onToggle
    Button(
        onClick = toggle,
        enabled = actionsEnabled,
        size = ButtonDefaults.Regular,
        modifier = Modifier
            .spatialCompactHitTarget()
            .semantics { stateDescription = if (expanded) expandedDesc else collapsedDesc },
        colors = ButtonDefaults.buttonColors(
            containerColor = if (expanded) palette.accentFill else palette.controlFill,
            contentColor = if (expanded) Color.White else palette.primaryInk,
        ),
    ) {
        Text(
            text = stringResource(R.string.spacepro_terminals_button),
            style = spatialMetaStyle(),
            maxLines = 1,
        )
    }
}

@Composable
private fun localizedGitOutcome(outcome: String): String = when (outcome) {
    persona.core.contracts.api.PaneGitResult.OUTCOME_FETCHED -> stringResource(R.string.spacepro_terminals_git_outcome_fetched)
    persona.core.contracts.api.PaneGitResult.OUTCOME_UP_TO_DATE -> stringResource(R.string.spacepro_terminals_git_outcome_up_to_date)
    persona.core.contracts.api.PaneGitResult.OUTCOME_PULLED -> stringResource(R.string.spacepro_terminals_git_outcome_pulled)
    persona.core.contracts.api.PaneGitResult.OUTCOME_NOTHING_TO_PUSH -> stringResource(R.string.spacepro_terminals_git_outcome_nothing_to_push)
    persona.core.contracts.api.PaneGitResult.OUTCOME_PUSHED -> stringResource(R.string.spacepro_terminals_git_outcome_pushed)
    else -> ""
}

@Composable
private fun TerminalGitReceiptBanner(
    receipt: SpatialTerminalGitReceipt,
    actionsEnabled: Boolean,
    onDismiss: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    val shape = RoundedCornerShape(SpatialTokens.ControlRadius)
    val outcomeLabel = localizedGitOutcome(receipt.outcome)
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .clip(shape)
            .background(palette.readingInset)
            .border(SpatialTokens.Hairline, palette.subtleBorder, shape)
            .padding(SpatialTokens.GapMin),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
    ) {
        // P2-09(R4): Localize Git operation name and show English compatibility message only when outcome is unknown.
        val opLabel = stringResource(
            when (receipt.op) {
                PaneGitOp.Fetch -> R.string.spacepro_terminals_git_fetch
                PaneGitOp.Pull -> R.string.spacepro_terminals_git_pull
                PaneGitOp.Push -> R.string.spacepro_terminals_git_push
            },
        )
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
        ) {
            Text(
                text = if (outcomeLabel.isNotEmpty()) {
                    stringResource(
                        R.string.spacepro_terminals_git_receipt_title,
                        opLabel,
                        outcomeLabel,
                    )
                } else {
                    stringResource(
                        R.string.spacepro_terminals_git_receipt_op_only,
                        opLabel,
                    )
                },
                style = spatialMetaStyle().copy(fontWeight = FontWeight.Medium),
                color = palette.primaryInk,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
                modifier = Modifier.weight(1f),
            )
            Button(
                onClick = onDismiss,
                enabled = actionsEnabled,
                size = ButtonDefaults.Regular,
                modifier = Modifier.spatialCompactHitTarget(),
                colors = ButtonDefaults.buttonColors(
                    containerColor = palette.controlFill,
                    contentColor = palette.primaryInk,
                ),
            ) {
                Text(stringResource(R.string.spacepro_close), style = spatialMetaStyle(), maxLines = 1)
            }
        }
        if (outcomeLabel.isEmpty() && receipt.message.isNotEmpty()) {
            Text(
                text = receipt.message,
                style = spatialMetaStyle(),
                color = palette.secondaryInk,
                maxLines = 3,
                overflow = TextOverflow.Ellipsis,
            )
        }
        if (receipt.outputPreview.isNotEmpty()) {
            Text(
                text = receipt.outputPreview,
                style = spatialMetaStyle(),
                color = palette.tertiaryInk,
                maxLines = 6,
                overflow = TextOverflow.Ellipsis,
            )
        }
    }
}

@Composable
private fun formatTerminalError(raw: String): String = when (raw) {
    SpatialTerminalPanesModel.ERROR_HOME_NODE_OUTDATED -> stringResource(R.string.spacepro_terminals_err_home_outdated)
    SpatialTerminalPanesModel.ERROR_HOME_FORBIDDEN -> stringResource(R.string.spacepro_terminals_err_home_forbidden)
    SpatialTerminalPanesModel.ERROR_INVALID_TAB_LABEL -> stringResource(R.string.spacepro_terminals_err_invalid_tab_label)
    SpatialTerminalPanesModel.ERROR_INVALID_LAUNCHER -> stringResource(R.string.spacepro_terminals_err_invalid_launcher)
    SpatialTerminalPanesModel.ERROR_LAUNCHER_UNSUPPORTED -> stringResource(R.string.spacepro_terminals_err_launcher_unsupported)
    SpatialTerminalPanesModel.ERROR_PUSH_TARGET_CHANGED -> stringResource(R.string.spacepro_terminals_git_push_target_changed)
    SpatialTerminalPanesModel.ERROR_GIT_TARGET_CHANGED -> stringResource(R.string.spacepro_terminals_git_target_changed)
    SpatialTerminalPanesModel.ERROR_GIT_UNAVAILABLE -> stringResource(R.string.spacepro_terminals_git_unavailable)
    SpatialTerminalPanesModel.ERROR_READ_ONLY -> stringResource(R.string.spacepro_terminals_read_only_hint)
    else -> localizedNotice(raw)
}

@Composable
private fun formatTerminalFeedback(feedback: SpatialTerminalPaneFeedback): String = when (feedback.code) {
    SpatialTerminalPanesModel.FEEDBACK_HOME_SHELL_OPENED -> stringResource(R.string.spacepro_terminals_fb_home_opened)
    SpatialTerminalPanesModel.FEEDBACK_TAB_OPENED -> stringResource(R.string.spacepro_terminals_fb_tab_opened)
    SpatialTerminalPanesModel.FEEDBACK_PANE_SPLIT -> stringResource(R.string.spacepro_terminals_fb_pane_split)
    SpatialTerminalPanesModel.FEEDBACK_TAB_RENAMED -> stringResource(R.string.spacepro_terminals_fb_tab_renamed)
    SpatialTerminalPanesModel.FEEDBACK_PANE_CLOSED -> stringResource(R.string.spacepro_terminals_fb_pane_closed)
    SpatialTerminalPanesModel.FEEDBACK_TAB_CLOSED -> stringResource(R.string.spacepro_terminals_fb_tab_closed)
    SpatialTerminalPanesModel.FEEDBACK_FINISHED_CLOSED -> stringResource(R.string.spacepro_terminals_fb_finished_closed, feedback.count)
    SpatialTerminalPanesModel.FEEDBACK_NO_FINISHED -> stringResource(R.string.spacepro_terminals_fb_no_finished)
    SpatialTerminalPanesModel.FEEDBACK_GIT_OK -> stringResource(R.string.spacepro_terminals_fb_git_ok)
    SpatialTerminalPanesModel.FEEDBACK_AGENT_STARTED -> stringResource(R.string.spacepro_terminals_fb_agent_started)
    else -> stringResource(R.string.spacepro_terminals_fb_tab_opened)
}
