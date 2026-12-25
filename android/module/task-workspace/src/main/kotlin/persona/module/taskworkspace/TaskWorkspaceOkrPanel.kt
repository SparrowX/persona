package persona.module.taskworkspace

import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.horizontalScroll
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.rememberScrollState
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.remember
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.LiveRegionMode
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.heading
import androidx.compose.ui.semantics.liveRegion
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.semantics.stateDescription
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import persona.core.designsystem.JButton
import persona.core.designsystem.JButtonKind
import persona.core.designsystem.JButtonSize
import persona.core.designsystem.JCard
import persona.core.designsystem.JChip
import persona.core.designsystem.JIcon
import persona.core.designsystem.JIconButton
import persona.core.designsystem.JLoading
import persona.core.designsystem.JNotice
import persona.core.designsystem.JTag
import persona.core.designsystem.LocalViewBlocks
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Status
import persona.core.designsystem.Tokens
import persona.core.designsystem.Tone
import persona.core.designsystem.icons.PersonaIcons

/**
 * Read-only Direction OKR board embedded in the Task Workspace Direction perspective
 * (`okr-android-host`, Refs #41219).
 *
 * - Default request omits `presentation=view` and renders authoritative server scalars, cycle info,
 *   and freshness state first.
 * - Custom presentation details start collapsed by default (progressive disclosure) and only fetch
 *   `presentation=view&page=1` when explicitly expanded.
 * - Reuses `LocalViewBlocks.current` for read-only view rendering with whole-view atomic degradation
 *   to `fallback` plain-text summary / native scalar header whenever unsupported or unavailable.
 */
@Composable
internal fun DirectionOkrBoardCard(
    okr: DirectionOkrUiState,
    onRefresh: () -> Unit,
    onSelectMetric: (String) -> Unit,
    onTogglePresentation: () -> Unit,
    onGoToPage: (Int) -> Unit,
    onReloadLatestPresentation: () -> Unit,
    modifier: Modifier = Modifier,
) {
    val outcome = okr.boardOutcome
    val board = okr.effectiveBoard

    // Gracefully hide when the hub/module does not serve OKR or the direction hid UI visibility.
    if (outcome is TaskWorkspaceOutcome.Unavailable && board == null) return
    if (board != null && !board.controls.uiVisible) return

    if (okr.loading && board == null) {
        JCard(modifier = modifier.testTag("task-workspace-okr-loading")) {
            JLoading(text = stringResource(R.string.task_workspace_okr_loading))
        }
        return
    }

    if (board == null) {
        OkrBoardErrorNotice(
            outcome = outcome,
            onRetry = onRefresh,
            modifier = modifier,
        )
        return
    }

    JCard(
        modifier = modifier
            .fillMaxWidth()
            .testTag("task-workspace-okr-panel"),
    ) {
        Column(
            modifier = Modifier.fillMaxWidth(),
            verticalArrangement = Arrangement.spacedBy(Tokens.Space.s),
        ) {
            OkrBoardHeader(
                board = board,
                series = okr.activeSeries,
                refreshing = okr.refreshing,
                onRefresh = onRefresh,
            )

            if (outcome != null && outcome !is TaskWorkspaceOutcome.Loaded) {
                OkrBoardSoftErrorBanner(outcome = outcome, onRetry = onRefresh)
            }

            if (board.metrics.size > 1) {
                OkrMetricSelectorStrip(
                    metrics = board.metrics,
                    selectedMetricId = okr.activeMetricBoard?.metric?.id,
                    onSelectMetric = onSelectMetric,
                )
            }

            val metricBoard = okr.activeMetricBoard
            if (metricBoard != null) {
                OkrScalarMetricSummary(
                    metricBoard = metricBoard,
                    series = okr.activeSeries,
                )
            } else {
                Text(
                    text = stringResource(R.string.task_workspace_okr_no_metrics),
                    style = PersonaTheme.type.callout,
                    color = PersonaTheme.palette.ink3,
                    modifier = Modifier.testTag("task-workspace-okr-empty-metrics"),
                )
            }

            OkrPresentationDisclosureSection(
                okr = okr,
                onToggle = onTogglePresentation,
                onGoToPage = onGoToPage,
                onReloadLatest = onReloadLatestPresentation,
            )
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun OkrBoardHeader(
    board: OkrBoardWire,
    series: OkrSeriesStateWire?,
    refreshing: Boolean,
    onRefresh: () -> Unit,
) {
    val palette = PersonaTheme.palette
    val type = PersonaTheme.type
    val cycle = board.cycle?.cycle
    val periodRange = remember(cycle?.periodStart, cycle?.periodEnd) {
        cycle?.let { TaskWorkspaceOkrProjection.formatPeriodRange(it.periodStart, it.periodEnd) }
    }
    val cycleSubtitle = remember(cycle?.title, periodRange) {
        listOfNotNull(
            cycle?.title?.trim()?.takeIf { it.isNotEmpty() },
            periodRange,
        ).joinToString(" · ").takeIf { it.isNotEmpty() }
    }

    Column(
        modifier = Modifier.fillMaxWidth(),
        verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
    ) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
        ) {
            JIcon(
                icon = PersonaIcons.goal,
                contentDescription = null,
                size = Tokens.Size.iconXS,
                tint = palette.accent,
                decorative = true,
            )
            Column(
                modifier = Modifier.weight(1f),
                verticalArrangement = Arrangement.spacedBy(Tokens.Space.xxs),
            ) {
                Text(
                    text = stringResource(R.string.task_workspace_okr_heading),
                    style = type.headline,
                    color = palette.ink,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                    modifier = Modifier.semantics { heading() },
                )
                if (cycleSubtitle != null) {
                    Text(
                        text = cycleSubtitle,
                        style = type.caption,
                        color = palette.ink3,
                        maxLines = 2,
                        overflow = TextOverflow.Ellipsis,
                        modifier = Modifier.testTag("task-workspace-okr-cycle"),
                    )
                }
            }
            JIconButton(
                icon = PersonaIcons.retry,
                contentDescription = stringResource(R.string.task_workspace_okr_refresh),
                onClick = onRefresh,
                enabled = !refreshing,
                modifier = Modifier.testTag("task-workspace-okr-refresh"),
            )
        }

        FlowRow(
            horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
            verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
            modifier = Modifier.testTag("task-workspace-okr-status-pills"),
        ) {
            if (cycle != null) {
                JTag(
                    text = stringResource(cycleStateLabelRes(cycle.phase, cycle.status)),
                    tone = cycleStateTone(cycle.status),
                )
            }
            val freshness = series?.freshnessState
                ?.takeIf { it != OkrFreshnessState.Unknown }
                ?: if (series?.measurementTrust == OkrMeasurementTrust.Missing) {
                    OkrFreshnessState.Missing
                } else {
                    board.presentation?.freshnessState?.takeIf { it != OkrFreshnessState.Unknown }
                }
            if (freshness != null) {
                JTag(
                    text = stringResource(freshnessLabelRes(freshness)),
                    tone = freshnessTone(freshness),
                    modifier = Modifier.testTag("task-workspace-okr-freshness"),
                )
            }
            val collection = series?.collectionState
            if (collection == OkrCollectionState.Unauthorized || collection == OkrCollectionState.Offline) {
                JTag(
                    text = stringResource(collectionLabelRes(collection)),
                    tone = Tone.Caution,
                )
            }
        }
    }
}

@Composable
private fun OkrMetricSelectorStrip(
    metrics: List<OkrMetricBoardWire>,
    selectedMetricId: String?,
    onSelectMetric: (String) -> Unit,
) {
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .horizontalScroll(rememberScrollState())
            .testTag("task-workspace-okr-metric-selector"),
        horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
    ) {
        for (metricBoard in metrics) {
            val id = metricBoard.metric.id
            val label = metricBoard.metric.title.trim().ifEmpty { id }
            JChip(
                text = label,
                selected = id == selectedMetricId,
                onClick = { onSelectMetric(id) },
                modifier = Modifier.testTag("task-workspace-okr-metric-chip-$id"),
            )
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun OkrScalarMetricSummary(
    metricBoard: OkrMetricBoardWire,
    series: OkrSeriesStateWire?,
) {
    val palette = PersonaTheme.palette
    val type = PersonaTheme.type
    val shape = PersonaTheme.shapes.controlShape
    val metric = metricBoard.metric
    val unit = metric.unit

    Column(
        modifier = Modifier
            .fillMaxWidth()
            .clip(shape)
            .background(palette.sunken)
            .border(Tokens.Size.line, palette.line, shape)
            .padding(horizontal = Tokens.Space.m, vertical = Tokens.Space.s)
            .semantics(mergeDescendants = true) {}
            .testTag("task-workspace-okr-scalar-header"),
        verticalArrangement = Arrangement.spacedBy(Tokens.Space.s),
    ) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
        ) {
            Text(
                text = metric.title.trim().ifEmpty { metric.id },
                style = type.bodyStrong,
                color = palette.ink,
                maxLines = 2,
                overflow = TextOverflow.Ellipsis,
                modifier = Modifier.weight(1f),
            )
            if (series != null && series.targetStatus != OkrTargetStatus.NotConfigured &&
                series.targetStatus != OkrTargetStatus.Unknown
            ) {
                JTag(
                    text = stringResource(targetStatusLabelRes(series.targetStatus)),
                    tone = targetStatusTone(series.targetStatus),
                )
            }
        }

        if (series != null) {
            val hasCurrent = remember(series) {
                TaskWorkspaceOkrProjection.hasCurrentMeasurement(series)
            }
            val currentText = remember(series, unit) {
                TaskWorkspaceOkrProjection.formatCurrentValue(series, unit)
            }
            val targetText = remember(metric.target, unit) {
                metric.target?.let { TaskWorkspaceOkrProjection.formatValue(it, unit) }
            }
            val baselineText = remember(metric, series, unit) {
                TaskWorkspaceOkrProjection.formatBaselineValue(metric, series, unit)
            }
            val deltaText = remember(metric, series, unit) {
                TaskWorkspaceOkrProjection.formatNetChange(metric, series, unit)
            }
            val progressText = remember(hasCurrent, series.progressRatio) {
                if (hasCurrent) {
                    TaskWorkspaceOkrProjection.formatServerProgressPercent(series.progressRatio)
                } else {
                    null
                }
            }

            FlowRow(
                horizontalArrangement = Arrangement.spacedBy(Tokens.Space.l),
                verticalArrangement = Arrangement.spacedBy(Tokens.Space.s),
                modifier = Modifier.fillMaxWidth(),
            ) {
                OkrScalarReadout(
                    label = stringResource(R.string.task_workspace_okr_metric_current),
                    value = currentText,
                    emphasized = true,
                    valueTag = "task-workspace-okr-current-value",
                )
                if (targetText != null) {
                    OkrScalarReadout(
                        label = stringResource(R.string.task_workspace_okr_metric_target),
                        value = targetText,
                    )
                }
                OkrScalarReadout(
                    label = stringResource(R.string.task_workspace_okr_metric_baseline),
                    value = baselineText,
                    valueTag = "task-workspace-okr-baseline-value",
                )
                OkrScalarReadout(
                    label = stringResource(R.string.task_workspace_okr_metric_delta),
                    value = deltaText,
                    valueTag = "task-workspace-okr-delta-value",
                )
                if (progressText != null) {
                    OkrScalarReadout(
                        label = stringResource(R.string.task_workspace_okr_metric_progress),
                        value = progressText,
                    )
                }
            }

            val measuredAt = remember(series.lastMeasuredAt) {
                TaskWorkspaceOkrProjection.shortIsoTimestamp(series.lastMeasuredAt)
            }
            FlowRow(
                horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
                verticalArrangement = Arrangement.spacedBy(Tokens.Space.xxs),
                modifier = Modifier.fillMaxWidth(),
            ) {
                if (measuredAt != null) {
                    Text(
                        text = stringResource(R.string.task_workspace_okr_last_measured, measuredAt),
                        style = type.micro,
                        color = palette.ink3,
                    )
                }
                if (series.budgetStatus == OkrBudgetStatus.Within || series.budgetStatus == OkrBudgetStatus.Exceeded) {
                    JTag(
                        text = stringResource(
                            if (series.budgetStatus == OkrBudgetStatus.Exceeded) {
                                R.string.task_workspace_okr_budget_exceeded
                            } else {
                                R.string.task_workspace_okr_budget_within
                            },
                        ),
                        tone = if (series.budgetStatus == OkrBudgetStatus.Exceeded) Tone.Danger else Tone.Positive,
                    )
                }
            }
        } else {
            Text(
                text = stringResource(R.string.task_workspace_okr_no_measurement),
                style = type.callout,
                color = palette.ink3,
            )
        }
    }
}

@Composable
private fun OkrScalarReadout(
    label: String,
    value: String,
    emphasized: Boolean = false,
    valueTag: String? = null,
) {
    val palette = PersonaTheme.palette
    val type = PersonaTheme.type
    Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.xxs)) {
        Text(
            text = label,
            style = type.micro,
            color = palette.ink3,
            maxLines = 1,
            overflow = TextOverflow.Ellipsis,
        )
        Text(
            text = value,
            style = if (emphasized) type.headline else type.bodyStrong,
            color = palette.ink,
            maxLines = 1,
            overflow = TextOverflow.Ellipsis,
            modifier = if (valueTag != null) Modifier.testTag(valueTag) else Modifier,
        )
    }
}

@Composable
private fun OkrPresentationDisclosureSection(
    okr: DirectionOkrUiState,
    onToggle: () -> Unit,
    onGoToPage: (Int) -> Unit,
    onReloadLatest: () -> Unit,
) {
    val palette = PersonaTheme.palette
    val type = PersonaTheme.type
    val shape = PersonaTheme.shapes.controlShape
    val open = okr.presentationExpanded
    val stateDesc = stringResource(
        if (open) R.string.task_workspace_okr_presentation_state_expanded
        else R.string.task_workspace_okr_presentation_state_collapsed,
    )

    Column(
        modifier = Modifier.fillMaxWidth(),
        verticalArrangement = Arrangement.spacedBy(Tokens.Space.s),
    ) {
        Row(
            modifier = Modifier
                .fillMaxWidth()
                .heightIn(min = Tokens.MinTouch.android)
                .clip(shape)
                .background(palette.sunken)
                .border(Tokens.Size.line, palette.line, shape)
                .semantics { stateDescription = stateDesc }
                .clickable(
                    role = Role.Button,
                    onClick = onToggle,
                )
                .padding(horizontal = Tokens.Space.m, vertical = Tokens.Space.xs)
                .testTag("task-workspace-okr-presentation-toggle"),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
        ) {
            JIcon(
                icon = if (open) PersonaIcons.expand else PersonaIcons.disclosure,
                contentDescription = null,
                size = Tokens.Size.markS,
                tint = palette.ink3,
                decorative = true,
            )
            JIcon(
                icon = PersonaIcons.pluginChart,
                contentDescription = null,
                size = Tokens.Size.markS,
                tint = palette.ink3,
                decorative = true,
            )
            Text(
                text = stringResource(R.string.task_workspace_okr_presentation_disclosure),
                style = type.callout.copy(fontWeight = FontWeight.Medium),
                color = palette.ink,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
                modifier = Modifier.weight(1f),
            )
        }

        if (open) {
            OkrPresentationPanelBody(
                okr = okr,
                onGoToPage = onGoToPage,
                onReloadLatest = onReloadLatest,
            )
        }
    }
}

@Composable
private fun OkrPresentationPanelBody(
    okr: DirectionOkrUiState,
    onGoToPage: (Int) -> Unit,
    onReloadLatest: () -> Unit,
) {
    val presentation = okr.presentation
    val errorOutcome = okr.presentationErrorOutcome

    Column(
        modifier = Modifier
            .fillMaxWidth()
            .testTag("task-workspace-okr-presentation-panel"),
        verticalArrangement = Arrangement.spacedBy(Tokens.Space.s),
    ) {
        if (okr.presentationLoading && presentation == null) {
            JLoading(
                text = stringResource(R.string.task_workspace_okr_presentation_loading),
                modifier = Modifier.testTag("task-workspace-okr-presentation-loading"),
            )
            return
        }

        if (errorOutcome != null && !okr.presentationLoading) {
            OkrPresentationErrorNotice(
                outcome = errorOutcome,
                onRetry = onReloadLatest,
            )
            return
        }

        if (okr.presentationLoaded && !okr.presentationLoading &&
            (presentation == null || presentation.status == OkrPresentationStatus.Unconfigured)
        ) {
            JNotice(
                text = stringResource(R.string.task_workspace_okr_presentation_unconfigured),
                status = Status.Idle,
                icon = PersonaIcons.info,
                modifier = Modifier.testTag("task-workspace-okr-presentation-unconfigured"),
            )
            return
        }

        if (presentation == null) return

        when (presentation.status) {
            OkrPresentationStatus.NoFacts -> {
                JNotice(
                    text = stringResource(R.string.task_workspace_okr_presentation_no_facts),
                    status = Status.Idle,
                    icon = PersonaIcons.info,
                    actionLabel = stringResource(R.string.task_workspace_refresh),
                    onAction = onReloadLatest,
                    inlineAction = true,
                    modifier = Modifier.testTag("task-workspace-okr-presentation-no-facts"),
                )
            }
            OkrPresentationStatus.ViewTooLarge -> {
                JNotice(
                    title = stringResource(R.string.task_workspace_okr_presentation_too_large_title),
                    text = stringResource(R.string.task_workspace_okr_presentation_too_large_desc),
                    status = Status.NeedsYou,
                    icon = PersonaIcons.info,
                    modifier = Modifier.testTag("task-workspace-okr-presentation-too-large"),
                )
            }
            OkrPresentationStatus.ContractChanged -> {
                JNotice(
                    title = stringResource(R.string.task_workspace_okr_presentation_contract_changed_title),
                    text = stringResource(R.string.task_workspace_okr_presentation_contract_changed_desc),
                    status = Status.NeedsYou,
                    icon = PersonaIcons.error,
                    modifier = Modifier.testTag("task-workspace-okr-presentation-contract-changed"),
                )
            }
            OkrPresentationStatus.CoherenceConflict -> {
                JNotice(
                    title = stringResource(R.string.task_workspace_okr_presentation_snapshot_changed_title),
                    text = stringResource(R.string.task_workspace_okr_presentation_snapshot_changed_desc),
                    status = Status.NeedsYou,
                    icon = PersonaIcons.error,
                    actionLabel = stringResource(R.string.task_workspace_okr_presentation_reload_latest),
                    onAction = onReloadLatest,
                    modifier = Modifier.testTag("task-workspace-okr-presentation-coherence-conflict"),
                )
            }
            OkrPresentationStatus.Active -> {
                OkrActivePresentationContent(
                    presentation = presentation,
                    loading = okr.presentationLoading,
                    drift = okr.presentationDrift,
                    onGoToPage = onGoToPage,
                    onReloadLatest = onReloadLatest,
                )
            }
            OkrPresentationStatus.Unconfigured, OkrPresentationStatus.Unknown -> Unit
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun OkrActivePresentationContent(
    presentation: OkrPresentationViewWire,
    loading: Boolean,
    drift: OkrPresentationDriftKind?,
    onGoToPage: (Int) -> Unit,
    onReloadLatest: () -> Unit,
) {
    val pageRange = remember(presentation) {
        TaskWorkspaceOkrProjection.computePageRange(presentation)
    }

    Row(
        modifier = Modifier
            .fillMaxWidth()
            .testTag("task-workspace-okr-presentation-meta"),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
    ) {
        FlowRow(
            modifier = Modifier.weight(1f),
            horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
            verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
        ) {
            JTag(
                text = stringResource(presentationKindLabelRes(presentation.kind)),
                modifier = Modifier.testTag("task-workspace-okr-presentation-kind"),
            )
            if (pageRange.totalRows > 0) {
                JTag(
                    text = if (pageRange.isCompleteScope) {
                        stringResource(R.string.task_workspace_okr_presentation_scope_complete, pageRange.totalRows)
                    } else {
                        stringResource(
                            R.string.task_workspace_okr_presentation_scope_paged,
                            pageRange.startRow,
                            pageRange.endRow,
                            pageRange.totalRows,
                        )
                    },
                    tone = if (pageRange.isCompleteScope) Tone.Positive else Tone.Neutral,
                    modifier = Modifier.testTag("task-workspace-okr-presentation-scope"),
                )
            }
            presentation.freshnessState?.takeIf { it != OkrFreshnessState.Unknown }?.let { state ->
                JTag(
                    text = stringResource(freshnessLabelRes(state)),
                    tone = freshnessTone(state),
                )
            }
            presentation.layoutRevision?.takeIf { it > 0L }?.let { rev ->
                JTag(
                    text = stringResource(R.string.task_workspace_okr_presentation_layout_version, rev),
                )
            }
        }
        JIconButton(
            icon = PersonaIcons.retry,
            contentDescription = stringResource(R.string.task_workspace_okr_presentation_refresh),
            onClick = onReloadLatest,
            enabled = !loading,
            modifier = Modifier.testTag("task-workspace-okr-presentation-refresh"),
        )
    }

    if (drift != null) {
        val isLayoutDrift = drift == OkrPresentationDriftKind.LayoutChanged
        JNotice(
            title = stringResource(
                if (isLayoutDrift) R.string.task_workspace_okr_presentation_layout_changed_title
                else R.string.task_workspace_okr_presentation_snapshot_changed_title,
            ),
            text = stringResource(
                if (isLayoutDrift) R.string.task_workspace_okr_presentation_layout_changed_desc
                else R.string.task_workspace_okr_presentation_snapshot_changed_desc,
            ),
            status = Status.NeedsYou,
            icon = PersonaIcons.error,
            actionLabel = stringResource(R.string.task_workspace_okr_presentation_reload_latest),
            onAction = onReloadLatest,
            modifier = Modifier.testTag("task-workspace-okr-presentation-drift"),
        )
    }

    OkrPresentationVisualBlock(presentation = presentation)

    if (pageRange.totalPages > 1 || pageRange.hasPrev || pageRange.hasNext) {
        OkrPresentationPager(
            pageRange = pageRange,
            loading = loading,
            onGoToPage = onGoToPage,
        )
    }
}

@Composable
private fun OkrPresentationVisualBlock(
    presentation: OkrPresentationViewWire,
) {
    val palette = PersonaTheme.palette
    val type = PersonaTheme.type
    val shape = PersonaTheme.shapes.controlShape
    val viewBlocks = LocalViewBlocks.current
    val validated = remember(presentation.view) {
        TaskWorkspaceOkrProjection.validatePresentationView(presentation.view)
    }
    val contextRenderer = viewBlocks?.contextView
    val parsedBlock = remember(viewBlocks, contextRenderer, validated.sanitizedJson) {
        if (viewBlocks != null && contextRenderer == null && validated.sanitizedJson != null) {
            runCatching { viewBlocks.parse("persona-view", validated.sanitizedJson) }.getOrNull()
        } else {
            null
        }
    }

    val validatedView = validated.view
    val canRenderVisual = validatedView != null &&
        viewBlocks != null &&
        (contextRenderer != null || parsedBlock != null)

    if (canRenderVisual) {
        Box(
            modifier = Modifier
                .fillMaxWidth()
                .clip(shape)
                .background(palette.sunken)
                .border(Tokens.Size.line, palette.line, shape)
                .padding(Tokens.Space.s)
                .testTag("task-workspace-okr-presentation-view"),
        ) {
            if (contextRenderer != null) {
                contextRenderer.invoke(
                    validatedView,
                    validated.fallback.orEmpty(),
                    Modifier.fillMaxWidth(),
                )
            } else if (parsedBlock != null) {
                viewBlocks.draw(parsedBlock)
            }
        }
    } else {
        Column(
            modifier = Modifier.fillMaxWidth(),
            verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
        ) {
            JNotice(
                text = stringResource(
                    if (validated.fallback != null) {
                        R.string.task_workspace_okr_presentation_degraded_text
                    } else {
                        R.string.task_workspace_okr_presentation_degraded_native
                    },
                ),
                status = Status.Idle,
                icon = PersonaIcons.info,
                modifier = Modifier.testTag("task-workspace-okr-presentation-degraded"),
            )
            if (validated.fallback != null) {
                Box(
                    modifier = Modifier
                        .fillMaxWidth()
                        .clip(shape)
                        .background(palette.sunken)
                        .border(Tokens.Size.line, palette.line, shape)
                        .padding(horizontal = Tokens.Space.m, vertical = Tokens.Space.s)
                        .testTag("task-workspace-okr-presentation-fallback"),
                ) {
                    Text(
                        text = validated.fallback,
                        style = type.callout,
                        color = palette.ink2,
                    )
                }
            }
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun OkrPresentationPager(
    pageRange: OkrPresentationPageRange,
    loading: Boolean,
    onGoToPage: (Int) -> Unit,
) {
    val palette = PersonaTheme.palette
    val type = PersonaTheme.type

    FlowRow(
        modifier = Modifier
            .fillMaxWidth()
            .testTag("task-workspace-okr-presentation-pager"),
        horizontalArrangement = Arrangement.SpaceBetween,
        verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
    ) {
        Text(
            text = stringResource(
                R.string.task_workspace_okr_presentation_page_status,
                pageRange.page,
                pageRange.totalPages,
                pageRange.totalRows,
            ),
            style = type.caption,
            color = palette.ink3,
            modifier = Modifier
                .align(Alignment.CenterVertically)
                .semantics { liveRegion = LiveRegionMode.Polite }
                .testTag("task-workspace-okr-presentation-page-info"),
        )
        Row(
            horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            JButton(
                text = stringResource(R.string.task_workspace_okr_presentation_prev_page),
                onClick = { onGoToPage(pageRange.page - 1) },
                kind = JButtonKind.Secondary,
                size = JButtonSize.Small,
                enabled = pageRange.hasPrev && !loading,
                modifier = Modifier.testTag("task-workspace-okr-presentation-prev"),
            )
            JButton(
                text = stringResource(R.string.task_workspace_okr_presentation_next_page),
                onClick = { onGoToPage(pageRange.page + 1) },
                kind = JButtonKind.Secondary,
                size = JButtonSize.Small,
                enabled = pageRange.hasNext && !loading,
                modifier = Modifier.testTag("task-workspace-okr-presentation-next"),
            )
        }
    }
}

@Composable
private fun OkrBoardErrorNotice(
    outcome: TaskWorkspaceOutcome<OkrBoardWire>?,
    onRetry: () -> Unit,
    modifier: Modifier = Modifier,
) {
    when (outcome) {
        is TaskWorkspaceOutcome.Offline -> JNotice(
            title = stringResource(R.string.task_workspace_offline_title),
            text = stringResource(R.string.task_workspace_okr_offline_body),
            status = Status.Offline,
            icon = PersonaIcons.offline,
            actionLabel = stringResource(R.string.task_workspace_retry),
            onAction = onRetry,
            modifier = modifier.testTag("task-workspace-okr-error"),
        )
        is TaskWorkspaceOutcome.Conflict -> JNotice(
            title = stringResource(R.string.task_workspace_conflict_title),
            text = stringResource(R.string.task_workspace_okr_conflict_body),
            status = Status.NeedsYou,
            icon = PersonaIcons.error,
            actionLabel = stringResource(R.string.task_workspace_refresh),
            onAction = onRetry,
            modifier = modifier.testTag("task-workspace-okr-error"),
        )
        is TaskWorkspaceOutcome.Failed -> JNotice(
            title = stringResource(R.string.task_workspace_okr_load_error_title),
            text = outcome.message?.takeIf { it.isNotBlank() }
                ?: stringResource(R.string.task_workspace_load_error_body),
            status = Status.Error,
            icon = PersonaIcons.error,
            actionLabel = stringResource(R.string.task_workspace_retry),
            onAction = onRetry,
            modifier = modifier.testTag("task-workspace-okr-error"),
        )
        else -> Unit
    }
}

@Composable
private fun OkrBoardSoftErrorBanner(
    outcome: TaskWorkspaceOutcome<OkrBoardWire>,
    onRetry: () -> Unit,
) {
    val textRes = when (outcome) {
        is TaskWorkspaceOutcome.Offline -> R.string.task_workspace_okr_offline_body
        is TaskWorkspaceOutcome.Conflict -> R.string.task_workspace_okr_conflict_body
        else -> R.string.task_workspace_okr_refresh_failed
    }
    JNotice(
        text = stringResource(textRes),
        status = Status.NeedsYou,
        icon = PersonaIcons.error,
        actionLabel = stringResource(R.string.task_workspace_retry),
        onAction = onRetry,
        inlineAction = true,
        modifier = Modifier.testTag("task-workspace-okr-soft-error"),
    )
}

@Composable
private fun OkrPresentationErrorNotice(
    outcome: TaskWorkspaceOutcome<Nothing>,
    onRetry: () -> Unit,
) {
    val textRes = when (outcome) {
        is TaskWorkspaceOutcome.Loaded -> return
        is TaskWorkspaceOutcome.Unavailable -> R.string.task_workspace_okr_presentation_unconfigured
        is TaskWorkspaceOutcome.Offline -> R.string.task_workspace_okr_offline_body
        is TaskWorkspaceOutcome.Conflict -> R.string.task_workspace_okr_presentation_snapshot_changed_desc
        is TaskWorkspaceOutcome.Failed -> R.string.task_workspace_okr_presentation_load_error
    }
    JNotice(
        text = stringResource(textRes),
        status = if (outcome is TaskWorkspaceOutcome.Unavailable) Status.Idle else Status.NeedsYou,
        icon = if (outcome is TaskWorkspaceOutcome.Unavailable) PersonaIcons.info else PersonaIcons.error,
        actionLabel = if (outcome is TaskWorkspaceOutcome.Unavailable) null else stringResource(R.string.task_workspace_retry),
        onAction = if (outcome is TaskWorkspaceOutcome.Unavailable) null else onRetry,
        inlineAction = true,
        modifier = Modifier.testTag("task-workspace-okr-presentation-error"),
    )
}

private fun cycleStateLabelRes(phase: OkrCyclePhase, status: OkrCycleStatus): Int = when (status) {
    OkrCycleStatus.Paused -> R.string.task_workspace_okr_status_paused
    OkrCycleStatus.Completed -> R.string.task_workspace_okr_status_completed
    OkrCycleStatus.Archived -> R.string.task_workspace_okr_status_archived
    OkrCycleStatus.Draft -> R.string.task_workspace_okr_status_draft
    else -> when (phase) {
        OkrCyclePhase.Planning -> R.string.task_workspace_okr_phase_planning
        OkrCyclePhase.Review -> R.string.task_workspace_okr_phase_review
        OkrCyclePhase.Closed -> R.string.task_workspace_okr_phase_closed
        else -> R.string.task_workspace_okr_phase_tracking
    }
}

private fun cycleStateTone(status: OkrCycleStatus): Tone = when (status) {
    OkrCycleStatus.Active, OkrCycleStatus.Completed -> Tone.Positive
    OkrCycleStatus.Paused -> Tone.Caution
    else -> Tone.Neutral
}

private fun freshnessLabelRes(state: OkrFreshnessState): Int = when (state) {
    OkrFreshnessState.Fresh -> R.string.task_workspace_okr_freshness_fresh
    OkrFreshnessState.Stale -> R.string.task_workspace_okr_freshness_stale
    OkrFreshnessState.Missing -> R.string.task_workspace_okr_freshness_missing
    OkrFreshnessState.Unknown -> R.string.task_workspace_okr_freshness_missing
}

private fun freshnessTone(state: OkrFreshnessState): Tone = when (state) {
    OkrFreshnessState.Fresh -> Tone.Positive
    OkrFreshnessState.Stale -> Tone.Caution
    OkrFreshnessState.Missing, OkrFreshnessState.Unknown -> Tone.Danger
}

private fun collectionLabelRes(state: OkrCollectionState): Int = when (state) {
    OkrCollectionState.Unauthorized -> R.string.task_workspace_okr_collection_unauthorized
    OkrCollectionState.Offline -> R.string.task_workspace_okr_collection_offline
    else -> R.string.task_workspace_okr_collection_unconfigured
}

private fun targetStatusLabelRes(status: OkrTargetStatus): Int = when (status) {
    OkrTargetStatus.Achieved -> R.string.task_workspace_okr_target_achieved
    OkrTargetStatus.NotAchieved -> R.string.task_workspace_okr_target_in_progress
    OkrTargetStatus.Incomparable -> R.string.task_workspace_okr_target_incomparable
    OkrTargetStatus.NoBaseline -> R.string.task_workspace_okr_target_no_baseline
    OkrTargetStatus.NoMeasurement -> R.string.task_workspace_okr_target_no_measurement
    OkrTargetStatus.NotConfigured, OkrTargetStatus.Unknown -> R.string.task_workspace_okr_target_in_progress
}

private fun targetStatusTone(status: OkrTargetStatus): Tone = when (status) {
    OkrTargetStatus.Achieved -> Tone.Positive
    OkrTargetStatus.Incomparable, OkrTargetStatus.NoBaseline, OkrTargetStatus.NoMeasurement -> Tone.Caution
    else -> Tone.Neutral
}

private fun presentationKindLabelRes(kind: OkrPresentationKind?): Int = when (kind) {
    OkrPresentationKind.MatrixGrid -> R.string.task_workspace_okr_presentation_kind_matrix
    OkrPresentationKind.Chart -> R.string.task_workspace_okr_presentation_kind_chart
    else -> R.string.task_workspace_okr_presentation_kind_table
}
