package persona.spacepro.ui

import android.content.ClipData
import android.content.ClipDescription
import android.content.ClipboardManager
import android.content.Context
import android.content.Intent
import android.os.Build
import android.os.PersistableBundle
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.defaultMinSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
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
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.SolidColor
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.platform.LocalUriHandler
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.semantics.stateDescription
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.input.ImeAction
import androidx.compose.ui.text.style.TextOverflow
import com.pico.spatial.ui.design.Button
import com.pico.spatial.ui.design.ButtonDefaults
import com.pico.spatial.ui.design.PicoTheme
import com.pico.spatial.ui.design.Text
import kotlinx.coroutines.delay
import persona.core.contracts.Machine
import persona.core.contracts.api.ComputerOs
import persona.spacepro.R
import persona.spacepro.state.SpatialComputerPairOutcome
import persona.spacepro.state.SpatialComputerPairingCode
import persona.spacepro.state.SpatialComputerPairingErrorKind
import persona.spacepro.state.SpatialComputerPairingMode
import persona.spacepro.state.SpatialComputerPairingModel
import persona.spacepro.state.SpatialComputerPairingStage
import persona.spacepro.state.SpatialComputerPairingState
import persona.spacepro.state.SpatialInlinePairingError
import persona.spacepro.state.SpatialRosterLoadState
import persona.spacepro.state.SpatialUiState
import persona.spacepro.state.WorkspaceMode

/** Callbacks for Wave 46 Native Computer Pairing inside the relaxed SpacePro Machines workbench. */
@Immutable
data class ComputerPairingCallbacks(
    val onToggleAddPanel: () -> Unit = {},
    val onOpenConfirmPanel: (machineId: String?) -> Unit = {},
    val onClosePanel: () -> Unit = {},
    val onSetOs: (ComputerOs) -> Unit = {},
    val onSelectManager: (managerId: String) -> Unit = {},
    val onRetryLoadRoster: () -> Unit = {},
    val onUpdateName: (String) -> Unit = {},
    val onSubmitAdd: (sessionToken: Long) -> Unit = {},
    val onRequestNewLink: (machineId: String, sessionToken: Long, expectedIncarnation: Long?) -> Unit = { _, _, _ -> },
    val onAnswerPanel: (machineId: String, sessionToken: Long, confirm: Boolean, expectedIncarnation: Long?) -> Unit = { _, _, _, _ -> },
    val onRemoveBlockingPending: (machineId: String, sessionToken: Long, expectedIncarnation: Long?) -> Unit = { _, _, _ -> },
    val onAnswerInlinePending: (machineId: String, confirm: Boolean, expectedIncarnation: Long?) -> Unit = { _, _, _ -> },
    val onSimulateDemoJoined: () -> Unit = {},
    val onRefreshPairingStatus: () -> Unit = {},
    val onDismissBlockingFailure: (opId: Long) -> Unit = {},
)

/**
 * Collapsible top card in [SpatialMachinesWorkbench] hosting native Add Computer & Confirm Computer flows.
 */
@OptIn(ExperimentalLayoutApi::class)
@Composable
internal fun SpatialComputerPairingCard(
    state: SpatialUiState,
    callbacks: ComputerPairingCallbacks,
    modifier: Modifier = Modifier,
) {
    val palette = LocalSpatialPalette.current
    val cp = state.computerPairing
    // P1-05(R15) & P1-03(R16) (R4): O(1) indexed pending roster & tracked-machine lookup across 1s countdown ticks!
    val pendingMachines = state.pendingMachines
    val canAdd = SpatialComputerPairingModel.canAddComputer(state.workspaceMode, state.hubFeatures)
    val canTrust = SpatialComputerPairingModel.canDecideMachineTrust(state.workspaceMode, state.hubFeatures)
    val actionsEnabled = SpatialComputerPairingModel.isActionAvailable(state.workspaceMode)
    val expandedLabel = stringResource(
        if (cp.panelOpen) R.string.spacepro_state_expanded else R.string.spacepro_state_collapsed,
    )
    val machine = SpatialComputerPairingModel.resolveMachineIndexed(cp, state.machineById)
    val stage = SpatialComputerPairingModel.stageForResolvedMachine(cp, machine)
    val shownName = cp.shownName(machine)
    val confirmTabActive = cp.panelOpen &&
        (cp.mode == SpatialComputerPairingMode.ConfirmOnly || stage == SpatialComputerPairingStage.Joined)
    val addTabActive = cp.panelOpen && cp.mode == SpatialComputerPairingMode.Add && !confirmTabActive

    Column(
        modifier = modifier
            .fillMaxWidth()
            .readingSurface(fill = palette.cardSurface)
            .padding(horizontal = SpatialTokens.PanelPaddingHorizontal, vertical = SpatialTokens.PanelPaddingVertical),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
    ) {
        FlowRow(
            modifier = Modifier.fillMaxWidth(),
            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
            verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
        ) {
            val addBtnEnabled = state.workspaceMode != WorkspaceMode.Unpaired
            Button(
                onClick = callbacks.onToggleAddPanel,
                enabled = addBtnEnabled,
                size = ButtonDefaults.Regular,
                modifier = Modifier
                    .spatialCompactHitTarget()
                    .semantics { stateDescription = expandedLabel },
                colors = ButtonDefaults.buttonColors(
                    containerColor = when {
                        !addBtnEnabled -> palette.selectedSurface
                        addTabActive -> palette.accentFill
                        else -> palette.controlFill
                    },
                    contentColor = when {
                        !addBtnEnabled -> palette.primaryInk
                        addTabActive -> palette.onAccent
                        else -> palette.primaryInk
                    },
                ),
            ) {
                Text(
                    text = stringResource(R.string.spacepro_pair_computer_add_action),
                    style = spatialMetaStyle(),
                    color = when {
                        !addBtnEnabled -> palette.primaryInk
                        addTabActive -> palette.onAccent
                        else -> palette.primaryInk
                    },
                    maxLines = 1,
                )
            }
            if (pendingMachines.isNotEmpty()) {
                Button(
                    onClick = { callbacks.onOpenConfirmPanel(null) },
                    enabled = actionsEnabled,
                    size = ButtonDefaults.Regular,
                    modifier = Modifier.spatialCompactHitTarget(),
                    colors = ButtonDefaults.buttonColors(
                        containerColor = when {
                            !actionsEnabled -> palette.selectedSurface
                            confirmTabActive -> palette.accentFill
                            else -> palette.readingInset
                        },
                        contentColor = when {
                            !actionsEnabled -> palette.primaryInk
                            confirmTabActive -> palette.onAccent
                            else -> palette.needsYouText
                        },
                    ),
                ) {
                    Text(
                        text = stringResource(R.string.spacepro_pair_computer_pending_count_fmt, pendingMachines.size),
                        style = spatialMetaStyle(),
                        color = when {
                            !actionsEnabled -> palette.primaryInk
                            confirmTabActive -> palette.onAccent
                            else -> palette.needsYouText
                        },
                        maxLines = 1,
                    )
                }
            }
            if (cp.panelOpen) {
                Button(
                    onClick = callbacks.onClosePanel,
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
        }

        // P1-03(R14/R15): Always surface request-owned detached decision failures (from superseded
        // blocking-list removals, closed/replaced panels, or omitted inline targets) directly on the
        // pairing card independently of panel open state or row visibility!
        cp.blockingRemovalFailures.forEach { failure ->
            Row(
                modifier = Modifier.fillMaxWidth(),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
            ) {
                Text(
                    text = "${failure.machineName}: ${computerPairingErrorMessage(failure.kind, failure.detail)}",
                    style = spatialMetaStyle(),
                    color = palette.dangerAccent,
                    modifier = Modifier.weight(1f),
                )
                Button(
                    onClick = { callbacks.onDismissBlockingFailure(failure.opId) },
                    size = ButtonDefaults.Regular,
                    modifier = Modifier.spatialCompactHitTarget(),
                    colors = ButtonDefaults.buttonColors(
                        containerColor = palette.controlFill,
                        contentColor = palette.primaryInk,
                    ),
                ) {
                    Text(
                        text = stringResource(R.string.spacepro_pair_computer_dismiss_error),
                        style = spatialMetaStyle(),
                        color = palette.primaryInk,
                        maxLines = 1,
                    )
                }
            }
        }

        if (!cp.panelOpen) return

        val trackedId = cp.machineId
        val trackedMachineBusy = trackedId != null &&
            (trackedId in cp.activeDecisionByMachine || trackedId == cp.relinkingMachineId)
        val placedUnder = SpatialComputerPairingModel.placedUnderManagerIndexed(
            state = cp,
            machinesById = state.machineById,
            currentRoster = cp.managerRoster,
        )

        when (stage) {
            SpatialComputerPairingStage.Form -> {
                if (!canAdd) {
                    SpatialPairingNoticeCard(
                        title = stringResource(R.string.spacepro_pair_computer_older_hub_title),
                        body = stringResource(R.string.spacepro_pair_computer_older_hub_body),
                        accent = palette.secondaryInk,
                    )
                } else {
                    SpatialComputerPairingForm(
                        state = cp,
                        observedDefaultManagerId = state.observedDefaultManagerId,
                        actionsEnabled = actionsEnabled,
                        callbacks = callbacks,
                    )
                    if (cp.tooManyPending && pendingMachines.isNotEmpty()) {
                        SpatialBlockingPendingList(
                            pending = pendingMachines,
                            canTrust = canTrust && actionsEnabled,
                            sessionToken = cp.sessionToken,
                            relinkingMachineId = cp.relinkingMachineId,
                            activeDecisions = cp.activeDecisionByMachine,
                            removingId = cp.removingBlockingId,
                            inlineErrors = cp.inlineCardErrorByMachine,
                            incarnationsById = cp.pendingIncarnationById,
                            deferredTransitionIds = cp.unresolvedTransitionExpectedById.keys,
                            onRemove = callbacks.onRemoveBlockingPending,
                        )
                    }
                }
            }

            SpatialComputerPairingStage.Waiting -> {
                val code = cp.code
                if (code != null) {
                    SpatialComputerPairingWaiting(
                        state = cp,
                        code = code,
                        shownName = shownName,
                        isDemo = state.workspaceMode == WorkspaceMode.Demo,
                        allowOsSwitch = cp.mode == SpatialComputerPairingMode.ConfirmOnly || !code.added,
                        placedUnder = placedUnder,
                        callbacks = callbacks,
                    )
                }
            }

            SpatialComputerPairingStage.Expired -> {
                val canRelink = SpatialComputerPairingModel.canRelinkTarget(
                    workspaceMode = state.workspaceMode,
                    hubFeatures = state.hubFeatures,
                    state = cp,
                    machine = machine,
                    stage = stage,
                )
                SpatialPairingNoticeCard(
                    title = stringResource(R.string.spacepro_pair_computer_expired_title),
                    body = stringResource(
                        if (canRelink) R.string.spacepro_pair_computer_expired_body
                        else if (!canAdd) R.string.spacepro_pair_computer_older_hub_body
                        else R.string.spacepro_pair_computer_offline_sleep_hint,
                    ),
                    accent = palette.needsYouText,
                )
                val relinkIncarnation = cp.panelTargetIncarnation ?: trackedId?.let { cp.pendingIncarnationById[it] }
                if (canRelink) {
                    val relinkEnabled = actionsEnabled && !cp.busy && !trackedMachineBusy && trackedId != null && relinkIncarnation != null
                    Button(
                        onClick = { trackedId?.let { callbacks.onRequestNewLink(it, cp.sessionToken, relinkIncarnation) } },
                        enabled = relinkEnabled,
                        size = ButtonDefaults.Regular,
                        modifier = Modifier.spatialHitTarget(),
                        colors = ButtonDefaults.buttonColors(
                            containerColor = if (relinkEnabled) palette.accentFill else palette.selectedSurface,
                            contentColor = if (relinkEnabled) palette.onAccent else palette.primaryInk,
                        ),
                    ) {
                        Text(
                            text = stringResource(
                                if (cp.busy) R.string.spacepro_pair_computer_creating
                                else R.string.spacepro_pair_computer_new_link,
                            ),
                            style = spatialBodyStyle(),
                            color = if (relinkEnabled) palette.onAccent else palette.primaryInk,
                            maxLines = 1,
                        )
                    }
                } else {
                    Button(
                        onClick = callbacks.onClosePanel,
                        size = ButtonDefaults.Regular,
                        modifier = Modifier.spatialHitTarget(),
                        colors = ButtonDefaults.buttonColors(
                            containerColor = palette.controlFill,
                            contentColor = palette.primaryInk,
                        ),
                    ) {
                        Text(
                            text = stringResource(R.string.spacepro_pair_computer_done),
                            style = spatialBodyStyle(),
                            color = palette.primaryInk,
                            maxLines = 1,
                        )
                    }
                }
            }

            SpatialComputerPairingStage.Joined -> {
                val about = listOfNotNull(
                    machine?.system?.name?.takeIf(String::isNotBlank) ?: machine?.os?.takeIf(String::isNotBlank),
                    machine?.hostname?.takeIf(String::isNotBlank),
                ).joinToString(" · ")
                val body = listOf(about, stringResource(R.string.spacepro_pair_computer_joined_hint))
                    .filter(String::isNotBlank)
                    .joinToString("\n")
                SpatialPairingNoticeCard(
                    title = stringResource(R.string.spacepro_pair_computer_joined_title_fmt, shownName),
                    body = body,
                    accent = palette.accent,
                )
                if (placedUnder != null) {
                    Text(
                        text = stringResource(R.string.spacepro_pair_computer_placed_under_fmt, placedUnder),
                        style = spatialMetaStyle(),
                        color = palette.secondaryInk,
                    )
                }
                if (!canTrust) {
                    Text(
                        text = stringResource(R.string.spacepro_pair_computer_trust_unsupported),
                        style = spatialMetaStyle(),
                        color = palette.secondaryInk,
                    )
                }
                val answerIncarnation = cp.panelTargetIncarnation ?: trackedId?.let { cp.pendingIncarnationById[it] }
                val answerEnabled = canTrust && actionsEnabled && cp.answering == null && !trackedMachineBusy && trackedId != null && answerIncarnation != null
                Row(
                    modifier = Modifier.fillMaxWidth(),
                    horizontalArrangement = Arrangement.spacedBy(SpatialTokens.DestructiveGap),
                    verticalAlignment = Alignment.CenterVertically,
                ) {
                    Button(
                        onClick = { trackedId?.let { callbacks.onAnswerPanel(it, cp.sessionToken, false, answerIncarnation) } },
                        enabled = answerEnabled,
                        size = ButtonDefaults.Regular,
                        modifier = Modifier.spatialHitTarget(),
                        colors = ButtonDefaults.buttonColors(
                            containerColor = if (answerEnabled) palette.dangerContainer else palette.selectedSurface,
                            contentColor = if (answerEnabled) palette.dangerAccent else palette.primaryInk,
                        ),
                    ) {
                        Text(
                            text = stringResource(
                                if (cp.answering == SpatialComputerPairOutcome.Rejected ||
                                    trackedId?.let { cp.activeDecisionByMachine[it] } == SpatialComputerPairOutcome.Rejected
                                ) {
                                    R.string.spacepro_pair_computer_removing
                                } else {
                                    R.string.spacepro_pair_computer_reject
                                },
                            ),
                            style = spatialBodyStyle(),
                            color = if (answerEnabled) palette.dangerAccent else palette.primaryInk,
                            maxLines = 1,
                        )
                    }
                    Button(
                        onClick = { trackedId?.let { callbacks.onAnswerPanel(it, cp.sessionToken, true, answerIncarnation) } },
                        enabled = answerEnabled,
                        size = ButtonDefaults.Regular,
                        modifier = Modifier.spatialHitTarget(),
                        colors = ButtonDefaults.buttonColors(
                            containerColor = if (answerEnabled) palette.accentFill else palette.selectedSurface,
                            contentColor = if (answerEnabled) palette.onAccent else palette.primaryInk,
                        ),
                    ) {
                        Text(
                            text = stringResource(
                                if (cp.answering == SpatialComputerPairOutcome.Confirmed ||
                                    trackedId?.let { cp.activeDecisionByMachine[it] } == SpatialComputerPairOutcome.Confirmed
                                ) {
                                    R.string.spacepro_pair_computer_confirming
                                } else {
                                    R.string.spacepro_pair_computer_confirm
                                },
                            ),
                            style = spatialBodyStyle(),
                            color = if (answerEnabled) palette.onAccent else palette.primaryInk,
                            maxLines = 1,
                        )
                    }
                }
            }

            SpatialComputerPairingStage.Offline -> {
                // P2-05(R19): Distinguish newly created / never-connected pending computers from genuinely offline ones (`onboarding.md:333`),
                // while keeping `canRelinkTarget` strict (`errorCode == "never_connected"`).
                val neverConnected = machine != null && SpatialComputerPairingModel.isPendingNeverConnected(machine)
                val reason = computerErrorCodeText(machine?.errorCode)
                    ?: if (neverConnected) stringResource(R.string.spacepro_pair_computer_code_never_connected) else null
                val canRelink = SpatialComputerPairingModel.canRelinkTarget(
                    workspaceMode = state.workspaceMode,
                    hubFeatures = state.hubFeatures,
                    state = cp,
                    machine = machine,
                    stage = stage,
                )
                val hint = stringResource(
                    if (canRelink) R.string.spacepro_pair_computer_offline_relink_hint
                    else R.string.spacepro_pair_computer_offline_sleep_hint,
                )
                val noticeTitle = if (neverConnected) {
                    "$shownName · ${stringResource(R.string.spacepro_pair_computer_status_never_connected)}"
                } else {
                    stringResource(R.string.spacepro_pair_computer_offline_title_fmt, shownName)
                }
                SpatialPairingNoticeCard(
                    title = noticeTitle,
                    body = listOfNotNull(reason, hint).joinToString("\n"),
                    accent = palette.secondaryInk,
                )
                if (!canTrust) {
                    Text(
                        text = stringResource(R.string.spacepro_pair_computer_trust_unsupported),
                        style = spatialMetaStyle(),
                        color = palette.secondaryInk,
                    )
                }
                val offlineIncarnation = cp.panelTargetIncarnation ?: trackedId?.let { cp.pendingIncarnationById[it] }
                val offlineBaseEnabled = actionsEnabled && cp.answering == null && !cp.busy && !trackedMachineBusy && trackedId != null && offlineIncarnation != null
                val removeEnabled = canTrust && offlineBaseEnabled
                Row(
                    modifier = Modifier.fillMaxWidth(),
                    horizontalArrangement = Arrangement.spacedBy(SpatialTokens.DestructiveGap),
                    verticalAlignment = Alignment.CenterVertically,
                ) {
                    Button(
                        onClick = { trackedId?.let { callbacks.onAnswerPanel(it, cp.sessionToken, false, offlineIncarnation) } },
                        enabled = removeEnabled,
                        size = ButtonDefaults.Regular,
                        modifier = Modifier.spatialHitTarget(),
                        colors = ButtonDefaults.buttonColors(
                            containerColor = if (removeEnabled) palette.dangerContainer else palette.selectedSurface,
                            contentColor = if (removeEnabled) palette.dangerAccent else palette.primaryInk,
                        ),
                    ) {
                        Text(
                            text = stringResource(
                                if (cp.answering == SpatialComputerPairOutcome.Rejected) {
                                    R.string.spacepro_pair_computer_removing
                                } else {
                                    R.string.spacepro_pair_computer_remove_action
                                },
                            ),
                            style = spatialBodyStyle(),
                            color = if (removeEnabled) palette.dangerAccent else palette.primaryInk,
                            maxLines = 1,
                        )
                    }
                    if (canRelink) {
                        Button(
                            onClick = { trackedId?.let { callbacks.onRequestNewLink(it, cp.sessionToken, offlineIncarnation) } },
                            enabled = offlineBaseEnabled,
                            size = ButtonDefaults.Regular,
                            modifier = Modifier.spatialHitTarget(),
                            colors = ButtonDefaults.buttonColors(
                                containerColor = if (offlineBaseEnabled) palette.accentFill else palette.selectedSurface,
                                contentColor = if (offlineBaseEnabled) palette.onAccent else palette.primaryInk,
                            ),
                        ) {
                            Text(
                                text = stringResource(R.string.spacepro_pair_computer_new_link),
                                style = spatialBodyStyle(),
                                color = if (offlineBaseEnabled) palette.onAccent else palette.primaryInk,
                                maxLines = 1,
                            )
                        }
                    }
                }
            }

            SpatialComputerPairingStage.Connected -> {
                SpatialPairingNoticeCard(
                    title = stringResource(R.string.spacepro_pair_computer_confirmed_title_fmt, shownName),
                    body = stringResource(R.string.spacepro_pair_computer_confirmed_body),
                    accent = palette.positiveText,
                )
                Button(
                    onClick = callbacks.onClosePanel,
                    size = ButtonDefaults.Regular,
                    modifier = Modifier.spatialCompactHitTarget(),
                    colors = ButtonDefaults.buttonColors(
                        containerColor = palette.accentFill,
                        contentColor = palette.onAccent,
                    ),
                ) {
                    Text(
                        text = stringResource(R.string.spacepro_pair_computer_done),
                        style = spatialMetaStyle(),
                        color = palette.onAccent,
                        maxLines = 1,
                    )
                }
            }

            SpatialComputerPairingStage.Gone -> {
                val (title, body) = if (cp.outcome == SpatialComputerPairOutcome.Rejected && cp.machineId != null) {
                    stringResource(R.string.spacepro_pair_computer_rejected_title_fmt, shownName) to
                        stringResource(R.string.spacepro_pair_computer_rejected_body)
                } else {
                    stringResource(R.string.spacepro_pair_computer_none_waiting_title) to
                        stringResource(R.string.spacepro_pair_computer_none_waiting_body)
                }
                SpatialPairingNoticeCard(
                    title = title,
                    body = body,
                    accent = palette.secondaryInk,
                )
                Button(
                    onClick = callbacks.onClosePanel,
                    size = ButtonDefaults.Regular,
                    modifier = Modifier.spatialCompactHitTarget(),
                    colors = ButtonDefaults.buttonColors(
                        containerColor = palette.controlFill,
                        contentColor = palette.primaryInk,
                    ),
                ) {
                    Text(
                        text = stringResource(R.string.spacepro_pair_computer_done),
                        style = spatialMetaStyle(),
                        color = palette.primaryInk,
                        maxLines = 1,
                    )
                }
            }

            SpatialComputerPairingStage.Unavailable -> {
                val pendingWireOp = cp.machineId != null && (
                    cp.machineId in cp.activeDecisionByMachine ||
                        cp.relinkingMachineId == cp.machineId
                    )
                SpatialPairingNoticeCard(
                    title = stringResource(R.string.spacepro_pair_computer_unavailable_title_fmt, shownName),
                    body = stringResource(
                        if (pendingWireOp) {
                            R.string.spacepro_pair_computer_pending_action_body
                        } else {
                            R.string.spacepro_pair_computer_unavailable_body
                        },
                    ),
                    accent = palette.secondaryInk,
                )
                FlowRow(
                    horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                    verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                ) {
                    if (actionsEnabled) {
                        Button(
                            onClick = callbacks.onRefreshPairingStatus,
                            enabled = !pendingWireOp,
                            size = ButtonDefaults.Regular,
                            modifier = Modifier.spatialCompactHitTarget(),
                            colors = ButtonDefaults.buttonColors(
                                containerColor = if (pendingWireOp) palette.selectedSurface else palette.accentFill,
                                contentColor = if (pendingWireOp) palette.primaryInk else palette.onAccent,
                            ),
                        ) {
                            Text(
                                text = stringResource(R.string.spacepro_pair_computer_refresh_status),
                                style = spatialMetaStyle(),
                                color = if (pendingWireOp) palette.primaryInk else palette.onAccent,
                                maxLines = 1,
                            )
                        }
                    }
                    Button(
                        onClick = callbacks.onClosePanel,
                        size = ButtonDefaults.Regular,
                        modifier = Modifier.spatialCompactHitTarget(),
                        colors = ButtonDefaults.buttonColors(
                            containerColor = palette.controlFill,
                            contentColor = palette.primaryInk,
                        ),
                    ) {
                        Text(
                            text = stringResource(R.string.spacepro_pair_computer_done),
                            style = spatialMetaStyle(),
                            color = palette.primaryInk,
                            maxLines = 1,
                        )
                    }
                }
            }
        }

        val panelErrorKind = cp.errorKind
        if (panelErrorKind != null && SpatialComputerPairingModel.shouldShowPanelError(cp, pendingMachines)) {
            val errorText = computerPairingErrorMessage(panelErrorKind, cp.errorDetail)
            Text(
                text = errorText,
                style = spatialMetaStyle(),
                color = palette.dangerAccent,
            )
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun SpatialComputerOsSelector(
    selectedOs: ComputerOs,
    enabled: Boolean,
    onSelectOs: (ComputerOs) -> Unit,
) {
    val palette = LocalSpatialPalette.current
    FlowRow(
        horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
    ) {
        ComputerOs.entries.forEach { os ->
            val selected = selectedOs == os
            Button(
                onClick = { onSelectOs(os) },
                enabled = enabled,
                size = ButtonDefaults.Regular,
                modifier = Modifier.spatialCompactHitTarget(),
                colors = ButtonDefaults.buttonColors(
                    containerColor = when {
                        !enabled -> palette.selectedSurface
                        selected -> palette.accentFill
                        else -> palette.controlFill
                    },
                    contentColor = when {
                        !enabled -> palette.primaryInk
                        selected -> palette.onAccent
                        else -> palette.primaryInk
                    },
                ),
            ) {
                Text(
                    text = stringResource(
                        when (os) {
                            ComputerOs.Mac -> R.string.spacepro_pair_computer_os_mac
                            ComputerOs.Linux -> R.string.spacepro_pair_computer_os_linux
                            ComputerOs.Windows -> R.string.spacepro_pair_computer_os_windows
                        },
                    ),
                    style = spatialMetaStyle(),
                    color = when {
                        !enabled -> palette.primaryInk
                        selected -> palette.onAccent
                        else -> palette.primaryInk
                    },
                    maxLines = 1,
                )
            }
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun SpatialComputerPairingForm(
    state: SpatialComputerPairingState,
    observedDefaultManagerId: String?,
    actionsEnabled: Boolean,
    callbacks: ComputerPairingCallbacks,
) {
    val palette = LocalSpatialPalette.current
    val namePlaceholder = stringResource(
        when (state.os) {
            ComputerOs.Mac -> R.string.spacepro_pair_computer_name_hint_mac
            ComputerOs.Linux -> R.string.spacepro_pair_computer_name_hint_linux
            ComputerOs.Windows -> R.string.spacepro_pair_computer_name_hint_windows
        },
    )
    // P1-08(R18): Use O(1) precomputed manager roster projection instead of filtering/sorting on every keystroke!
    val rosterProjection = state.managerRosterProjection
    val installingAssistant = SpatialComputerPairingModel.installingAssistantForAddingIndexed(
        projection = rosterProjection,
        selectedManagerId = state.selectedManagerId,
        observedDefaultManagerId = observedDefaultManagerId,
    )
    val offlineAssistant = SpatialComputerPairingModel.offlineAssistantForAddingIndexed(
        projection = rosterProjection,
        selectedManagerId = state.selectedManagerId,
        observedDefaultManagerId = observedDefaultManagerId,
    )
    val assistantBlocked = installingAssistant != null || offlineAssistant != null
    val rosterResolved = SpatialComputerPairingModel.isRosterResolvedForAdd(state.rosterLoadState)
    val charCount = SpatialComputerPairingModel.codePointLength(state.nameDraft)
    // P2-03(R29), P2-04(R30) & P2-04(R32): Disable Submit and explain why when the entered name matches
    // an unresolved manager transition, an in-flight/detached Add, or a live rename/remove reservation!
    val nameCanonical = SpatialComputerPairingModel.canonicalNameKey(state.nameDraft)
    val nameTransitionReserved = nameCanonical.isNotEmpty() && (
        nameCanonical in state.unresolvedTransitionCanonicalNames ||
            nameCanonical in state.activeAddReservedCanonicalNames ||
            nameCanonical in state.externalReservedCanonicalNames
        )
    val canSubmit = actionsEnabled &&
        rosterResolved &&
        !assistantBlocked &&
        !nameTransitionReserved &&
        !state.busy &&
        state.removingBlockingId == null &&
        state.nameDraft.isNotBlank()

    Column(verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin)) {
        when (state.rosterLoadState) {
            SpatialRosterLoadState.Loading -> {
                Text(
                    text = stringResource(R.string.spacepro_pair_computer_roster_loading),
                    style = spatialMetaStyle(),
                    color = palette.secondaryInk,
                )
            }
            SpatialRosterLoadState.Failed -> {
                Row(
                    modifier = Modifier
                        .fillMaxWidth()
                        .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                        .background(palette.readingInset)
                        .padding(horizontal = SpatialTokens.FieldPaddingHorizontal, vertical = SpatialTokens.GapCozy),
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                ) {
                    Text(
                        text = state.rosterErrorKind?.let {
                            computerPairingErrorMessage(it, state.rosterErrorDetail)
                        } ?: stringResource(R.string.spacepro_pair_computer_roster_load_failed),
                        style = spatialMetaStyle(),
                        color = palette.dangerAccent,
                        modifier = Modifier.weight(1f),
                    )
                    Button(
                        onClick = callbacks.onRetryLoadRoster,
                        enabled = actionsEnabled,
                        size = ButtonDefaults.Regular,
                        modifier = Modifier.spatialCompactHitTarget(),
                        colors = ButtonDefaults.buttonColors(
                            containerColor = palette.controlFill,
                            contentColor = palette.primaryInk,
                        ),
                    ) {
                        Text(
                            text = stringResource(R.string.spacepro_retry),
                            style = spatialMetaStyle(),
                            color = palette.primaryInk,
                            maxLines = 1,
                        )
                    }
                }
            }
            else -> Unit
        }
        val selectableInstalled = rosterProjection?.selectableInstalled.orEmpty()
        if (rosterProjection != null && rosterProjection.hasMultipleSelectable) {
            val activeMgr = SpatialComputerPairingModel.selectedManagerIndexed(
                projection = rosterProjection,
                selectedManagerId = state.selectedManagerId,
                observedDefaultManagerId = observedDefaultManagerId,
            )
            Text(
                text = stringResource(R.string.spacepro_pair_computer_assistant_label),
                style = spatialMetaStyle(),
                color = palette.secondaryInk,
            )
            // P1-08(R18): Virtualize assistant picker with a keyed LazyRow so large rosters never eagerly compose!
            LazyRow(
                modifier = Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
            ) {
                // P2-R5-05, P2-08 & P1-04: Render only visible (non-hidden) nonblank installed assistants!
                items(items = selectableInstalled, key = { it.id }) { mgr ->
                    val selected = activeMgr?.id == mgr.id
                    val label = SpatialComputerPairingModel.managerDisplayName(mgr)
                    Button(
                        onClick = { callbacks.onSelectManager(mgr.id) },
                        enabled = !state.busy,
                        size = ButtonDefaults.Regular,
                        modifier = Modifier.spatialCompactHitTarget(),
                        colors = ButtonDefaults.buttonColors(
                            containerColor = when {
                                state.busy -> palette.selectedSurface
                                selected -> palette.accentFill
                                else -> palette.controlFill
                            },
                            contentColor = when {
                                state.busy -> palette.primaryInk
                                selected -> palette.onAccent
                                else -> palette.primaryInk
                            },
                        ),
                    ) {
                        Text(
                            text = label,
                            style = spatialMetaStyle(),
                            color = when {
                                state.busy -> palette.primaryInk
                                selected -> palette.onAccent
                                else -> palette.primaryInk
                            },
                            maxLines = 1,
                        )
                    }
                }
            }
        }
        if (offlineAssistant != null) {
            SpatialPairingNoticeCard(
                title = SpatialComputerPairingModel.managerDisplayName(offlineAssistant),
                body = stringResource(
                    R.string.spacepro_pair_computer_assistant_offline_fmt,
                    SpatialComputerPairingModel.managerDisplayName(offlineAssistant),
                ),
                accent = palette.needsYouText,
            )
        }
        if (installingAssistant != null) {
            SpatialPairingNoticeCard(
                title = SpatialComputerPairingModel.managerDisplayName(installingAssistant),
                body = stringResource(
                    R.string.spacepro_pair_computer_assistant_installing_fmt,
                    SpatialComputerPairingModel.managerDisplayName(installingAssistant),
                ),
                accent = palette.needsYouText,
            )
        }

        Text(
            text = stringResource(R.string.spacepro_pair_computer_os_label),
            style = spatialMetaStyle(),
            color = palette.secondaryInk,
        )
        SpatialComputerOsSelector(
            selectedOs = state.os,
            enabled = !state.busy && !assistantBlocked,
            onSelectOs = callbacks.onSetOs,
        )

        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.SpaceBetween,
        ) {
            Text(
                text = stringResource(R.string.spacepro_pair_computer_name_label),
                style = spatialMetaStyle(),
                color = palette.secondaryInk,
            )
            Text(
                text = "$charCount/${SpatialComputerPairingModel.COMPUTER_NAME_MAX_CODE_POINTS}",
                style = spatialMetaStyle(),
                color = palette.tertiaryInk,
            )
        }

        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
        ) {
            val fieldShape = RoundedCornerShape(SpatialTokens.ControlRadius)
            BasicTextField(
                value = state.nameDraft,
                onValueChange = callbacks.onUpdateName,
                enabled = !state.busy && !assistantBlocked,
                singleLine = true,
                textStyle = spatialBodyStyle().copy(color = palette.primaryInk),
                cursorBrush = SolidColor(palette.accent),
                keyboardOptions = KeyboardOptions(imeAction = ImeAction.Done),
                keyboardActions = KeyboardActions(onDone = { if (canSubmit) callbacks.onSubmitAdd(state.sessionToken) }),
                modifier = Modifier
                    .weight(1f)
                    .defaultMinSize(minHeight = SpatialTokens.CompactHitMin),
                decorationBox = { inner ->
                    Box(
                        modifier = Modifier
                            .fillMaxWidth()
                            .defaultMinSize(minHeight = SpatialTokens.CompactHitMin)
                            .clip(fieldShape)
                            .background(palette.readingInset)
                            .border(SpatialTokens.Hairline, palette.subtleBorder, fieldShape)
                            .padding(horizontal = SpatialTokens.GapMin, vertical = SpatialTokens.FieldPaddingVertical),
                        contentAlignment = Alignment.CenterStart,
                    ) {
                        if (state.nameDraft.isEmpty()) {
                            Text(
                                text = namePlaceholder,
                                style = spatialBodyStyle(),
                                color = palette.tertiaryInk,
                                maxLines = 1,
                                overflow = TextOverflow.Ellipsis,
                            )
                        }
                        inner()
                    }
                },
            )
            if (nameTransitionReserved) {
                Text(
                    text = stringResource(R.string.spacepro_pair_computer_pending_action_body),
                    style = spatialMetaStyle(),
                    color = palette.needsYouText,
                )
            }
            Button(
                onClick = { callbacks.onSubmitAdd(state.sessionToken) },
                enabled = canSubmit,
                size = ButtonDefaults.Regular,
                modifier = Modifier
                    .spatialHitTarget()
                    .then(
                        if (!canSubmit) {
                            Modifier.border(SpatialTokens.Hairline, palette.subtleBorder, RoundedCornerShape(SpatialTokens.PillRadius))
                        } else {
                            Modifier
                        },
                    ),
                colors = ButtonDefaults.buttonColors(
                    containerColor = if (canSubmit) palette.accentFill else palette.selectedSurface,
                    contentColor = if (canSubmit) palette.onAccent else palette.primaryInk,
                ),
            ) {
                Text(
                    text = stringResource(
                        if (state.busy) R.string.spacepro_pair_computer_creating
                        else R.string.spacepro_pair_computer_create_link,
                    ),
                    style = spatialBodyStyle(),
                    color = if (canSubmit) palette.onAccent else palette.primaryInk,
                    maxLines = 1,
                )
            }
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun SpatialComputerPairingWaiting(
    state: SpatialComputerPairingState,
    code: SpatialComputerPairingCode,
    shownName: String,
    isDemo: Boolean,
    allowOsSwitch: Boolean,
    placedUnder: String?,
    callbacks: ComputerPairingCallbacks,
) {
    val palette = LocalSpatialPalette.current
    val context = LocalContext.current
    val uriHandler = LocalUriHandler.current
    val confirmHaptic = rememberSpatialConfirmHaptic()
    var copiedNotice by remember(code.pairUrl) { mutableStateOf(false) }

    LaunchedEffect(copiedNotice) {
        if (copiedNotice) {
            delay(2_000L)
            copiedNotice = false
        }
    }

    val copyLabel = stringResource(R.string.spacepro_pair_computer_copy_command)
    val linkLabel = stringResource(R.string.spacepro_pair_computer_copy_link)
    val shareTitle = stringResource(R.string.spacepro_pair_computer_share_link)
    val countdown = SpatialComputerPairingModel.formatCountdown(state.secondsLeft)

    Column(verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin)) {
        // P2-07: Relinking a never-connected computer lets the user switch OS instructions locally.
        if (allowOsSwitch) {
            SpatialComputerOsSelector(
                selectedOs = state.os,
                enabled = true,
                onSelectOs = callbacks.onSetOs,
            )
        }

        Row(
            modifier = Modifier
                .fillMaxWidth()
                .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                .background(palette.readingInset)
                .padding(horizontal = SpatialTokens.FieldPaddingHorizontal, vertical = SpatialTokens.InlineBannerPaddingVertical),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
        ) {
            StatusDot(color = palette.workingDot, size = SpatialTokens.StatusDotSize)
            Text(
                text = stringResource(R.string.spacepro_pair_computer_waiting_fmt, shownName, countdown),
                style = spatialMetaStyle().copy(fontWeight = FontWeight.Medium),
                color = palette.primaryInk,
                modifier = Modifier.weight(1f),
            )
            if (copiedNotice) {
                Text(
                    text = stringResource(R.string.spacepro_pair_computer_copied),
                    style = spatialMetaStyle(),
                    color = palette.positiveText,
                    maxLines = 1,
                )
            }
        }

        if (placedUnder != null) {
            Text(
                text = stringResource(R.string.spacepro_pair_computer_placed_under_fmt, placedUnder),
                style = spatialMetaStyle(),
                color = palette.secondaryInk,
            )
        }

        when (state.os) {
            ComputerOs.Mac -> {
                Text(
                    text = stringResource(R.string.spacepro_pair_computer_mac_steps),
                    style = spatialBodyStyle(),
                    color = palette.primaryInk,
                )
                SpatialPairingCodeBlock(text = code.pairUrl)
                FlowRow(
                    horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                    verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                ) {
                    Button(
                        onClick = {
                            copySensitiveText(context, linkLabel, code.pairUrl)
                            confirmHaptic()
                            copiedNotice = true
                        },
                        size = ButtonDefaults.Regular,
                        modifier = Modifier.spatialCompactHitTarget(),
                        colors = ButtonDefaults.buttonColors(
                            containerColor = palette.accentFill,
                            contentColor = palette.onAccent,
                        ),
                    ) {
                        Text(text = linkLabel, style = spatialMetaStyle(), color = palette.onAccent, maxLines = 1)
                    }
                    Button(
                        onClick = {
                            sharePairingLink(context, shareTitle, code.pairUrl)
                            confirmHaptic()
                        },
                        size = ButtonDefaults.Regular,
                        modifier = Modifier.spatialCompactHitTarget(),
                        colors = ButtonDefaults.buttonColors(
                            containerColor = palette.controlFill,
                            contentColor = palette.primaryInk,
                        ),
                    ) {
                        Text(text = shareTitle, style = spatialMetaStyle(), color = palette.primaryInk, maxLines = 1)
                    }
                    Button(
                        onClick = {
                            val _ = runCatching { uriHandler.openUri(SpatialComputerPairingModel.PERSONA_LINK_INSTALL_DOC) }
                        },
                        size = ButtonDefaults.Regular,
                        modifier = Modifier.spatialCompactHitTarget(),
                        colors = ButtonDefaults.buttonColors(
                            containerColor = palette.controlFill,
                            contentColor = palette.primaryInk,
                        ),
                    ) {
                        Text(
                            text = stringResource(R.string.spacepro_pair_computer_install_guide),
                            style = spatialMetaStyle(),
                            color = palette.primaryInk,
                            maxLines = 1,
                        )
                    }
                }
            }

            ComputerOs.Linux -> {
                val cmd = code.linuxInstall ?: SpatialComputerPairingModel.pairCommand(code)
                Text(
                    text = stringResource(
                        if (code.linuxInstall != null) R.string.spacepro_pair_computer_linux_steps_install
                        else R.string.spacepro_pair_computer_linux_steps_pair,
                    ),
                    style = spatialBodyStyle(),
                    color = palette.primaryInk,
                )
                SpatialPairingCodeBlock(text = cmd)
                FlowRow(
                    horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                    verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                ) {
                    Button(
                        onClick = {
                            copySensitiveText(context, copyLabel, cmd)
                            confirmHaptic()
                            copiedNotice = true
                        },
                        size = ButtonDefaults.Regular,
                        modifier = Modifier.spatialCompactHitTarget(),
                        colors = ButtonDefaults.buttonColors(
                            containerColor = palette.accentFill,
                            contentColor = palette.onAccent,
                        ),
                    ) {
                        Text(text = copyLabel, style = spatialMetaStyle(), color = palette.onAccent, maxLines = 1)
                    }
                    if (code.linuxInstall == null) {
                        Button(
                            onClick = {
                                val _ = runCatching { uriHandler.openUri(SpatialComputerPairingModel.LINK_LINUX_DOC) }
                            },
                            size = ButtonDefaults.Regular,
                            modifier = Modifier.spatialCompactHitTarget(),
                            colors = ButtonDefaults.buttonColors(
                                containerColor = palette.controlFill,
                                contentColor = palette.primaryInk,
                            ),
                        ) {
                            Text(
                                text = stringResource(R.string.spacepro_pair_computer_install_guide),
                                style = spatialMetaStyle(),
                                color = palette.primaryInk,
                                maxLines = 1,
                            )
                        }
                    }
                }
            }

            ComputerOs.Windows -> {
                val cmd = SpatialComputerPairingModel.windowsCommand(code.pairUrl)
                Text(
                    text = stringResource(R.string.spacepro_pair_computer_windows_steps),
                    style = spatialBodyStyle(),
                    color = palette.primaryInk,
                )
                SpatialPairingCodeBlock(text = cmd)
                Button(
                    onClick = {
                        copySensitiveText(context, copyLabel, cmd)
                        confirmHaptic()
                        copiedNotice = true
                    },
                    size = ButtonDefaults.Regular,
                    modifier = Modifier.spatialCompactHitTarget(),
                    colors = ButtonDefaults.buttonColors(
                        containerColor = palette.accentFill,
                        contentColor = palette.onAccent,
                    ),
                ) {
                    Text(text = copyLabel, style = spatialMetaStyle(), color = palette.onAccent, maxLines = 1)
                }
            }
        }

        if (isDemo) {
            Button(
                onClick = callbacks.onSimulateDemoJoined,
                size = ButtonDefaults.Regular,
                modifier = Modifier
                    .spatialCompactHitTarget()
                    .border(SpatialTokens.Hairline, palette.subtleBorder, RoundedCornerShape(SpatialTokens.PillRadius)),
                colors = ButtonDefaults.buttonColors(
                    containerColor = palette.controlFill,
                    contentColor = palette.primaryInk,
                ),
            ) {
                Text(
                    text = stringResource(R.string.spacepro_pair_computer_demo_simulate_joined),
                    style = spatialMetaStyle(),
                    color = palette.primaryInk,
                    maxLines = 1,
                )
            }
        }
    }
}

@Composable
private fun SpatialPairingCodeBlock(text: String) {
    val palette = LocalSpatialPalette.current
    val shape = RoundedCornerShape(SpatialTokens.ControlRadius)
    Box(
        modifier = Modifier
            .fillMaxWidth()
            .clip(shape)
            .background(palette.codeCardBg)
            .border(SpatialTokens.Hairline, palette.subtleBorder, shape)
            .padding(horizontal = SpatialTokens.FieldPaddingHorizontal, vertical = SpatialTokens.GapCozy),
    ) {
        Text(
            text = text,
            style = spatialMetaStyle().copy(fontFamily = FontFamily.Monospace),
            color = palette.codeInk,
            maxLines = 3,
            overflow = TextOverflow.Ellipsis,
        )
    }
}

@Composable
private fun SpatialBlockingPendingList(
    pending: List<Machine>,
    canTrust: Boolean,
    sessionToken: Long,
    relinkingMachineId: String?,
    activeDecisions: Map<String, SpatialComputerPairOutcome>,
    removingId: String?,
    inlineErrors: Map<String, SpatialInlinePairingError>,
    incarnationsById: Map<String, Long>,
    deferredTransitionIds: Set<String> = emptySet(),
    onRemove: (String, Long, Long?) -> Unit,
) {
    val palette = LocalSpatialPalette.current
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
            .background(palette.readingInset)
            .padding(SpatialTokens.GapMin),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.DestructiveGap),
    ) {
        Text(
            text = stringResource(R.string.spacepro_pair_computer_too_many_blocking_hint, pending.size),
            style = spatialMetaStyle(),
            color = palette.needsYouText,
        )
        pending.forEach { m ->
            // P2-02(R18) & P2-04(R30): Recognize never-connected pending computers and surface localized
            // waiting feedback whenever a row is deferred or lacks an incarnation token!
            val isDeferred = m.id in deferredTransitionIds
            val missingIncarnation = incarnationsById[m.id] == null
            val statusLabel = when {
                isDeferred || missingIncarnation -> stringResource(R.string.spacepro_pair_computer_pending_action_body)
                SpatialComputerPairingModel.isPendingNeverConnected(m) -> stringResource(R.string.spacepro_pair_computer_status_never_connected)
                m.online -> stringResource(R.string.spacepro_pair_computer_status_waiting_confirm)
                else -> stringResource(R.string.spacepro_computer_offline)
            }
            val rowBusy = removingId == m.id || m.id in activeDecisions || relinkingMachineId == m.id
            val rowEnabled = canTrust &&
                !isDeferred &&
                !missingIncarnation &&
                removingId == null &&
                m.id !in activeDecisions &&
                relinkingMachineId != m.id
            val rowError = inlineErrors[m.id]
            Column(
                modifier = Modifier.fillMaxWidth(),
                verticalArrangement = Arrangement.spacedBy(SpatialTokens.TightGap),
            ) {
                Row(
                    modifier = Modifier.fillMaxWidth(),
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                ) {
                    Column(modifier = Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(SpatialTokens.MicroGap)) {
                        Text(
                            text = m.displayName,
                            style = spatialBodyStyle(),
                            color = palette.primaryInk,
                            maxLines = 1,
                            overflow = TextOverflow.Ellipsis,
                        )
                        Text(
                            text = statusLabel,
                            style = spatialMetaStyle(),
                            color = if (isDeferred || missingIncarnation) palette.needsYouText else palette.secondaryInk,
                            maxLines = if (isDeferred || missingIncarnation) 3 else 1,
                        )
                    }
                    Button(
                        onClick = { onRemove(m.id, sessionToken, incarnationsById[m.id]) },
                        enabled = rowEnabled,
                        size = ButtonDefaults.Regular,
                        modifier = Modifier.spatialCompactHitTarget(),
                        colors = ButtonDefaults.buttonColors(
                            containerColor = if (rowEnabled) palette.dangerContainer else palette.selectedSurface,
                            contentColor = if (rowEnabled) palette.dangerAccent else palette.primaryInk,
                        ),
                    ) {
                        Text(
                            text = stringResource(
                                if (rowBusy) R.string.spacepro_pair_computer_removing
                                else R.string.spacepro_pair_computer_remove_action,
                            ),
                            style = spatialMetaStyle(),
                            color = if (rowEnabled) palette.dangerAccent else palette.primaryInk,
                            maxLines = 1,
                        )
                    }
                }
                if (rowError != null) {
                    Text(
                        text = computerPairingErrorMessage(rowError.kind, rowError.detail),
                        style = spatialMetaStyle(),
                        color = palette.dangerAccent,
                    )
                }
            }
        }
    }
}

/**
 * Inline trust confirmation banner mounted directly on any `machine.pending == true` computer card
 * inside [SpatialMachinesWorkbench].
 */
@Composable
internal fun SpatialPendingComputerConfirmBanner(
    machine: Machine,
    state: SpatialUiState,
    callbacks: ComputerPairingCallbacks,
    modifier: Modifier = Modifier,
    actionsFresh: Boolean = true,
) {
    if (!machine.pending) return
    val palette = LocalSpatialPalette.current
    val cp = state.computerPairing
    val busyAction = cp.activeDecisionByMachine[machine.id]
    val relinking = cp.relinkingMachineId == machine.id
    val inlineError = cp.inlineCardErrorByMachine[machine.id]
    val canTrust = SpatialComputerPairingModel.canDecideMachineTrust(state.workspaceMode, state.hubFeatures)
    // P1-01(R24), P1-01(R25), P2-09(R25) & P1-01(R27): Disable pending-card actions when stale, while
    // the row belongs to a pre-move owner during any unresolved manager transition (even if the panel
    // was closed or switched!), or when no incarnation token is rendered for consent binding!
    val deferredExpectedMgr = cp.unresolvedTransitionExpectedById[machine.id]
        ?: if (machine.id == cp.machineId) cp.panelPendingExpectedManager else null
    val deferredPreMove = deferredExpectedMgr != null &&
        persona.spacepro.state.SpatialMachineManagementModel.normalizeManagerOwner(machine.manager) != deferredExpectedMgr
    val inlineIncarnation = if (actionsFresh && !deferredPreMove) cp.pendingIncarnationById[machine.id] else null
    val actionsEnabled = actionsFresh &&
        !deferredPreMove &&
        inlineIncarnation != null &&
        canTrust &&
        SpatialComputerPairingModel.isActionAvailable(state.workspaceMode) &&
        busyAction == null &&
        !relinking
    val reviewEnabled = actionsFresh &&
        !deferredPreMove &&
        SpatialComputerPairingModel.isActionAvailable(state.workspaceMode) &&
        busyAction == null &&
        !relinking
    val shape = RoundedCornerShape(SpatialTokens.ControlRadius)

    Column(
        modifier = modifier
            .fillMaxWidth()
            .clip(shape)
            .background(palette.readingInset)
            .border(SpatialTokens.Hairline, palette.needsYouText.copy(alpha = 0.45f), shape)
            .padding(horizontal = SpatialTokens.GapMin, vertical = SpatialTokens.PanelPaddingVertical),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
    ) {
        // P2-02(R18): Never misdescribe a newly created / never-connected pending computer as offline (`onboarding.md:333`).
        Text(
            text = stringResource(
                when {
                    machine.online -> R.string.spacepro_pair_computer_card_pending_online
                    SpatialComputerPairingModel.isPendingNeverConnected(machine) ->
                        R.string.spacepro_pair_computer_code_never_connected
                    else -> R.string.spacepro_pair_computer_card_pending_offline
                },
            ),
            style = spatialMetaStyle().copy(fontWeight = FontWeight.Medium),
            color = palette.needsYouText,
        )
        Row(
            modifier = Modifier.fillMaxWidth(),
            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.DestructiveGap),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            Button(
                onClick = { callbacks.onAnswerInlinePending(machine.id, false, inlineIncarnation) },
                enabled = actionsEnabled,
                size = ButtonDefaults.Regular,
                modifier = Modifier.spatialCompactHitTarget(),
                colors = ButtonDefaults.buttonColors(
                    containerColor = if (actionsEnabled) palette.dangerContainer else palette.selectedSurface,
                    contentColor = if (actionsEnabled) palette.dangerAccent else palette.primaryInk,
                ),
            ) {
                Text(
                    text = stringResource(
                        if (busyAction == SpatialComputerPairOutcome.Rejected) R.string.spacepro_pair_computer_removing
                        else R.string.spacepro_pair_computer_reject,
                    ),
                    style = spatialMetaStyle(),
                    color = if (actionsEnabled) palette.dangerAccent else palette.primaryInk,
                    maxLines = 1,
                )
            }
            if (machine.online) {
                Button(
                    onClick = { callbacks.onAnswerInlinePending(machine.id, true, inlineIncarnation) },
                    enabled = actionsEnabled,
                    size = ButtonDefaults.Regular,
                    modifier = Modifier.spatialCompactHitTarget(),
                    colors = ButtonDefaults.buttonColors(
                        containerColor = if (actionsEnabled) palette.accentFill else palette.selectedSurface,
                        contentColor = if (actionsEnabled) palette.onAccent else palette.primaryInk,
                    ),
                ) {
                    Text(
                        text = stringResource(
                            if (busyAction == SpatialComputerPairOutcome.Confirmed) R.string.spacepro_pair_computer_confirming
                            else R.string.spacepro_pair_computer_confirm,
                        ),
                        style = spatialMetaStyle(),
                        color = if (actionsEnabled) palette.onAccent else palette.primaryInk,
                        maxLines = 1,
                    )
                }
            } else {
                Button(
                    onClick = { callbacks.onOpenConfirmPanel(machine.id) },
                    enabled = reviewEnabled,
                    size = ButtonDefaults.Regular,
                    modifier = Modifier.spatialCompactHitTarget(),
                    colors = ButtonDefaults.buttonColors(
                        containerColor = if (reviewEnabled) palette.controlFill else palette.selectedSurface,
                        contentColor = palette.primaryInk,
                    ),
                ) {
                    Text(
                        text = stringResource(R.string.spacepro_pair_computer_review_details),
                        style = spatialMetaStyle(),
                        color = palette.primaryInk,
                        maxLines = 1,
                    )
                }
            }
        }
        if (!canTrust) {
            Text(
                text = stringResource(R.string.spacepro_pair_computer_trust_unsupported),
                style = spatialMetaStyle(),
                color = palette.secondaryInk,
            )
        } else if (deferredPreMove || (actionsFresh && inlineIncarnation == null && busyAction == null)) {
            Text(
                text = stringResource(R.string.spacepro_pair_computer_pending_action_body),
                style = spatialMetaStyle(),
                color = palette.needsYouText,
            )
        }
        if (inlineError != null) {
            Text(
                text = computerPairingErrorMessage(inlineError.kind, inlineError.detail),
                style = spatialMetaStyle(),
                color = palette.dangerAccent,
            )
        }
    }
}

@Composable
private fun SpatialPairingNoticeCard(
    title: String,
    body: String,
    accent: androidx.compose.ui.graphics.Color,
) {
    val palette = LocalSpatialPalette.current
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
            .background(palette.readingInset)
            .padding(horizontal = SpatialTokens.GapMin, vertical = SpatialTokens.PanelPaddingVertical),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.CompactGap),
    ) {
        Text(
            text = title,
            style = spatialSubtitleStyle(),
            color = accent,
        )
        Text(
            text = body,
            style = spatialBodyStyle(),
            color = PicoTheme.colorScheme.labelSecondary,
        )
    }
}

@Composable
private fun computerErrorCodeText(code: String?): String? = when (code) {
    "node_service_down" -> stringResource(R.string.spacepro_pair_computer_code_node_service_down)
    "link_offline" -> stringResource(R.string.spacepro_pair_computer_code_link_offline)
    "never_connected" -> stringResource(R.string.spacepro_pair_computer_code_never_connected)
    "node_outdated" -> stringResource(R.string.spacepro_pair_computer_code_node_outdated)
    else -> null
}

@Composable
private fun computerPairingErrorMessage(
    kind: SpatialComputerPairingErrorKind,
    detail: String?,
): String = when (kind) {
    SpatialComputerPairingErrorKind.NoManager,
    SpatialComputerPairingErrorKind.OwnersUnknown,
    -> detail?.takeIf(String::isNotBlank) ?: stringResource(R.string.spacepro_pair_computer_err_failed)
    SpatialComputerPairingErrorKind.Installing -> detail?.takeIf(String::isNotBlank)
        ?: stringResource(R.string.spacepro_pair_computer_err_assistant_installing)
    SpatialComputerPairingErrorKind.SelectedAssistantInstalling -> detail?.takeIf(String::isNotBlank)?.let {
        stringResource(R.string.spacepro_pair_computer_assistant_installing_fmt, it)
    } ?: stringResource(R.string.spacepro_pair_computer_err_assistant_installing)
    SpatialComputerPairingErrorKind.SelectedAssistantOffline -> detail?.takeIf(String::isNotBlank)?.let {
        stringResource(R.string.spacepro_pair_computer_assistant_offline_fmt, it)
    } ?: stringResource(R.string.spacepro_pair_computer_err_assistant_offline)
    SpatialComputerPairingErrorKind.AssistantOffline -> detail?.takeIf(String::isNotBlank)
        ?: stringResource(R.string.spacepro_pair_computer_err_assistant_offline)
    SpatialComputerPairingErrorKind.TlsRequired -> stringResource(R.string.spacepro_pair_computer_err_tls_required)
    SpatialComputerPairingErrorKind.MeshMember -> stringResource(R.string.spacepro_pair_computer_err_mesh_member)
    SpatialComputerPairingErrorKind.TooManyPending -> stringResource(R.string.spacepro_pair_computer_err_too_many_pending)
    SpatialComputerPairingErrorKind.Forbidden -> stringResource(R.string.spacepro_pair_computer_err_forbidden)
    SpatialComputerPairingErrorKind.InvalidName -> stringResource(R.string.spacepro_pair_computer_err_invalid_name)
    SpatialComputerPairingErrorKind.Offline -> stringResource(R.string.spacepro_pair_computer_err_offline)
    SpatialComputerPairingErrorKind.Unsupported -> stringResource(R.string.spacepro_pair_computer_older_hub_body)
    SpatialComputerPairingErrorKind.Failed -> detail?.takeIf(String::isNotBlank)
        ?: stringResource(R.string.spacepro_pair_computer_err_failed)
}

/** Copies a one-time pairing secret with Android 13+ `EXTRA_IS_SENSITIVE` clipboard redaction. */
private fun copySensitiveText(context: Context, label: String, secret: String) {
    val clip = ClipData.newPlainText(label, secret)
    if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU) {
        clip.description.extras = PersistableBundle().apply {
            putBoolean(ClipDescription.EXTRA_IS_SENSITIVE, true)
        }
    }
    context.getSystemService(ClipboardManager::class.java)?.setPrimaryClip(clip)
}

private fun sharePairingLink(context: Context, title: String, link: String) {
    val send = Intent(Intent.ACTION_SEND)
        .setType("text/plain")
        .putExtra(Intent.EXTRA_TEXT, link)
        .putExtra(Intent.EXTRA_TITLE, title)
    val _ = runCatching {
        context.startActivity(Intent.createChooser(send, title).addFlags(Intent.FLAG_ACTIVITY_NEW_TASK))
    }
}
