package persona.module.taskworkspace

import android.graphics.Bitmap
import androidx.activity.ComponentActivity
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.width
import androidx.compose.material3.Text
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.asAndroidBitmap
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.semantics.LiveRegionMode
import androidx.compose.ui.semantics.SemanticsProperties
import androidx.compose.ui.test.SemanticsMatcher
import androidx.compose.ui.test.assert
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.assertTextEquals
import androidx.compose.ui.test.captureToImage
import androidx.compose.ui.test.hasAnyAncestor
import androidx.compose.ui.test.hasSetTextAction
import androidx.compose.ui.test.hasTestTag
import androidx.compose.ui.test.junit4.createAndroidComposeRule
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.performTextInput
import androidx.compose.ui.unit.Density
import androidx.compose.ui.unit.dp
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.serialization.json.JsonObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.generated.ConversationID
import persona.core.contracts.generated.CoreTaskPhase
import persona.core.contracts.generated.TaskID
import persona.core.contracts.generated.TaskManagerID
import persona.core.contracts.generated.TaskSummary
import persona.core.contracts.generated.TaskTitle
import persona.core.contracts.generated.TodoBoardCounts
import persona.core.contracts.generated.TodoBoardDirectionCounts
import persona.core.contracts.generated.TodoBoardDirectionGroup
import persona.core.contracts.generated.TodoBoardEntry
import persona.core.contracts.generated.TodoBoardProjectCounts
import persona.core.contracts.generated.TodoBoardProjectGroup
import persona.core.contracts.generated.TodoBoardProjection
import persona.core.contracts.generated.TodoBoardRepository
import persona.core.contracts.generated.TodoBoardSectionKey
import persona.core.contracts.generated.TodoBoardStatusGroup
import persona.core.contracts.generated.TodoChildSummary
import persona.core.contracts.generated.TodoDecisionAsk
import persona.core.contracts.generated.TodoDecisionCauseKind
import persona.core.contracts.generated.TodoDecisionOption
import persona.core.contracts.generated.TodoID
import persona.core.contracts.generated.TodoRepositoryID
import persona.core.designsystem.AppStyle
import persona.core.designsystem.InWindowLayerHost
import persona.core.designsystem.InWindowLayers
import persona.core.designsystem.LocalInWindowLayers
import persona.core.designsystem.LocalViewBlocks
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.ViewBlocks
import java.io.File

/**
 * Robolectric + Compose 360dp UI tests and visual screenshot captures for `:module:task-workspace`
 * across light/dark, Glass/Brief/Board styles, and en/zh/ja locales.
 */
@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
class TaskWorkspaceUiAndShotsTest {
    @get:Rule
    val rule = createAndroidComposeRule<ComponentActivity>()

    private fun outDir(): File =
        File(System.getProperty("persona.shots") ?: "build/task-workspace-shots").also { it.mkdirs() }

    private fun sampleState(
        tab: WorkspaceTab = WorkspaceTab.Board,
        grouping: WorkspaceGrouping = WorkspaceGrouping.Direction,
        selectedDecisionIds: Set<String> = emptySet(),
        conflict: String? = null,
        emptyGovernance: Boolean = false,
        historyExpanded: Boolean = false,
    ): TaskWorkspaceUiState {
        val board = TodoBoardProjection(
            statusGroups = listOf(
                TodoBoardStatusGroup(
                    key = TodoBoardSectionKey.NeedsYou,
                    totalCount = 1,
                    visibleCount = 1,
                    entries = listOf(
                        TodoBoardEntry(
                            todoId = TodoID("t_decision"),
                            partOf = TodoID("t_epic"),
                            parentTitle = "Android Task Workspace module",
                        ),
                    ),
                ),
                TodoBoardStatusGroup(
                    key = TodoBoardSectionKey.InProgress,
                    totalCount = 2,
                    visibleCount = 2,
                    entries = listOf(
                        TodoBoardEntry(
                            todoId = TodoID("t_epic"),
                            childSummary = TodoChildSummary(total = 4, open = 1, needsYou = 1, working = 1, done = 2),
                        ),
                        TodoBoardEntry(todoId = TodoID("t_triage")),
                    ),
                ),
            ),
            directionGroups = listOf(
                TodoBoardDirectionGroup(
                    directionId = ConversationID("dir_mobile"),
                    label = "Mobile Clients",
                    counts = TodoBoardDirectionCounts(needsYou = 1, inProgress = 1, done = 2, total = 4),
                    todoIds = listOf(TodoID("t_epic"), TodoID("t_decision")),
                ),
                TodoBoardDirectionGroup(
                    directionId = ConversationID(""),
                    label = "",
                    counts = TodoBoardDirectionCounts(inProgress = 1, total = 1),
                    todoIds = listOf(TodoID("t_triage")),
                ),
            ),
            projectGroups = listOf(
                TodoBoardProjectGroup(
                    key = "proj_android",
                    directionId = ConversationID("dir_mobile"),
                    project = "persona",
                    label = "Persona Android",
                    repositories = listOf(TodoBoardRepository(TodoRepositoryID("repo_persona"), "nwverse/persona")),
                    todoIds = listOf(TodoID("t_epic"), TodoID("t_decision")),
                    counts = TodoBoardProjectCounts(total = 2, open = 2, needsYou = 1),
                ),
            ),
            counts = TodoBoardCounts(needsYou = 1, inProgress = 2, done = 2, cancelled = 1, openTotal = 3),
        )
        val summaries = mapOf(
            "t_epic" to TaskSummary(
                TaskID("t_epic"), TaskManagerID("assistant"), TaskTitle("Android Task Workspace module"),
                CoreTaskPhase.Working, "2026-12-15T08:00:00Z",
            ),
            "t_decision" to TaskSummary(
                TaskID("t_decision"), TaskManagerID("assistant"), TaskTitle("Approve merge strategy for PR #412"),
                CoreTaskPhase.NeedsYou, "2026-12-15T08:05:00Z",
            ),
            "t_triage" to TaskSummary(
                TaskID("t_triage"), TaskManagerID("assistant"), TaskTitle("Audit stale background tasks"),
                CoreTaskPhase.Working, "2026-12-15T07:50:00Z",
            ),
        )
        val decisions = WorkspaceDecisionGroups(
            groups = listOf(
                WorkspaceDecisionGroup(
                    key = "pr_412",
                    causeKind = TodoDecisionCauseKind.SharedPr,
                    label = "Pull Request #412",
                    count = 2,
                    items = listOf(
                        WorkspacePendingDecision(
                            taskId = "t_decision",
                            askId = "ask_1",
                            askedAt = "2026-12-15T08:05:00Z",
                            ask = TodoDecisionAsk(
                                verdict = "approve",
                                headline = "Ready to squash-merge after CI passes?",
                                options = listOf(
                                    TodoDecisionOption(label = "Approve"),
                                    TodoDecisionOption(label = "Hold"),
                                ),
                            ),
                        ),
                        WorkspacePendingDecision(
                            taskId = "t_epic",
                            askId = "ask_2",
                            askedAt = "2026-12-15T08:06:00Z",
                            ask = TodoDecisionAsk(
                                verdict = "approve",
                                headline = "Enable optional module flag on staging?",
                                options = listOf(
                                    TodoDecisionOption(label = "Approve"),
                                    TodoDecisionOption(label = "Defer"),
                                ),
                            ),
                        ),
                    ),
                ),
            ),
            totalPending = 2,
        )
        val conflicts = if (emptyGovernance) {
            WorkspaceWriteConflicts()
        } else {
            WorkspaceWriteConflicts(
                conflicts = listOf(
                    WorkspaceWriteConflict(
                        taskA = "t_epic",
                        taskB = "t_triage",
                        repoKey = "nwverse/persona",
                        rawLayer = "both",
                        rawAction = "serialize",
                        staticOverlaps = listOf("android/settings.gradle.kts"),
                        runtimeFiles = listOf("android/app/src/main/java/persona/android/Modules.kt"),
                    ),
                ),
            )
        }
        val train = if (emptyGovernance) {
            WorkspaceMergeTrainSnapshot()
        } else {
            WorkspaceMergeTrainSnapshot(
                repos = listOf(
                    WorkspaceMergeTrainRepoQueue(
                        repoKey = "nwverse/persona",
                        head = WorkspaceMergeTrainItem(
                            todoId = "t_epic",
                            prNumber = 412,
                            rawState = "active",
                            rawPolicy = "human_review_required",
                            approved = true,
                            position = 1,
                            conflicts = false,
                        ),
                        queue = listOf(
                            WorkspaceMergeTrainItem(
                                todoId = "t_decision",
                                prNumber = 415,
                                rawState = "awaiting_approval",
                                rawPolicy = "human_review_required",
                                approved = false,
                                position = 2,
                                conflicts = true,
                            ),
                        ),
                    ),
                ),
            )
        }
        return TaskWorkspaceUiState(
            tab = tab,
            grouping = grouping,
            boardLoading = false,
            boardOutcome = TaskWorkspaceOutcome.Loaded(board),
            lastBoard = board,
            directions = listOf(
                WorkspaceDirectionItem(id = "dir_mobile", name = "Mobile Clients"),
                WorkspaceDirectionItem(id = "dir_server", name = "Hub Core"),
            ),
            repositories = listOf(
                WorkspaceRepositoryItem(id = "repo_persona", name = "nwverse/persona"),
            ),
            taskSummaries = summaries,
            historyExpanded = historyExpanded,
            historyItems = if (historyExpanded) {
                listOf(
                    WorkspaceHistoryItem(
                        id = "t_old",
                        title = "Ship weekly review module",
                        rawPhase = "done",
                        directionId = "dir_mobile",
                        directionLabel = "Mobile Clients",
                    ),
                )
            } else {
                emptyList()
            },
            historyTotalCount = 3,
            historyNextCursor = "next_page_token",
            decisionsOutcome = TaskWorkspaceOutcome.Loaded(decisions),
            selectedDecisionTaskIds = selectedDecisionIds,
            conflictsOutcome = TaskWorkspaceOutcome.Loaded(conflicts),
            mergeTrainOutcome = TaskWorkspaceOutcome.Loaded(train),
            mutationConflict = conflict,
        )
    }

    @Config(sdk = [35], qualifiers = "en-w360dp-h780dp-xhdpi")
    @Test
    fun interactiveBoardDecisionsGovernanceAndUnavailableFlows() {
        var state by mutableStateOf(sampleState())
        var active by mutableStateOf(true)
        val openedTasks = mutableListOf<String>()
        var submittedBatch: Pair<String?, String?>? = null
        var movedTo: Pair<String, String>? = null

        rule.setContent {
            val layers = remember { InWindowLayers() }
            PersonaTheme(darkTheme = false, reduceMotion = true) {
                CompositionLocalProvider(LocalInWindowLayers provides layers) {
                Box(Modifier.width(360.dp).height(780.dp).background(PersonaTheme.palette.background)) {
                    TaskWorkspaceContent(
                        state = state,
                        active = active,
                        onBack = {},
                        onRefresh = {},
                        onSelectTab = { state = state.copy(tab = it) },
                        onSelectGrouping = { state = state.copy(grouping = it) },
                        onUpdateSearch = { state = state.copy(searchQuery = it) },
                        onSelectDirection = { state = state.copy(selectedDirectionId = it) },
                        onToggleRepository = {},
                        onSetStaleOnly = { state = state.copy(staleOnly = it) },
                        onClearFilters = { state = state.copy(searchQuery = "", selectedDirectionId = null, staleOnly = false) },
                        onToggleHistory = { state = state.copy(historyExpanded = !state.historyExpanded) },
                        onSelectHistoryStatus = {},
                        onLoadMoreHistory = {},
                        onRetryHistory = {},
                        onOpenTask = { openedTasks += it },
                        onLoadHierarchy = {},
                        onReorganizeTask = { taskId, dirId, _, done ->
                            movedTo = taskId to dirId
                            done()
                        },
                        onSetParent = { _, _, done -> done() },
                        onDetachParent = { _, done -> done() },
                        onSplitTask = { _, _, done -> done() },
                        onMergeTask = { _, _, done -> done() },
                        onDismissMutationFeedback = { state = state.copy(mutationConflict = null, mutationError = null) },
                        onToggleDecisionItem = { id ->
                            val next = if (id in state.selectedDecisionTaskIds) {
                                state.selectedDecisionTaskIds - id
                            } else {
                                state.selectedDecisionTaskIds + id
                            }
                            state = state.copy(selectedDecisionTaskIds = next)
                        },
                        onToggleDecisionGroup = { ids ->
                            val all = ids.all { it in state.selectedDecisionTaskIds }
                            val next = if (all) state.selectedDecisionTaskIds - ids.toSet() else state.selectedDecisionTaskIds + ids
                            state = state.copy(selectedDecisionTaskIds = next)
                        },
                        onSubmitDecisionBatch = { opt, reply -> submittedBatch = opt to reply },
                        onQuickDecisionOption = { _, _ -> },
                        onDismissDecisionReceipt = {},
                    )
                    InWindowLayerHost(layers)
                }
                }
            }
        }

        // Board renders tasks and opens detail on tap.
        rule.onNodeWithTag("task-workspace-task-t_epic").assertIsDisplayed().performClick()
        assertEquals(listOf("t_epic"), openedTasks)

        // Organize button opens sheet and submits direction move.
        rule.onNodeWithTag("task-workspace-organize-t_triage").performClick()
        rule.onNodeWithTag("task-workspace-organize-sheet").assertIsDisplayed()
        rule.onNodeWithTag("task-workspace-move-dir-dir_mobile").performClick()
        rule.onNodeWithTag("task-workspace-move-submit").performClick()
        assertEquals("t_triage" to "dir_mobile", movedTo)

        // Switch to Decisions tab, select group, enter reply, and submit batch.
        state = state.copy(tab = WorkspaceTab.Decisions)
        rule.waitForIdle()
        rule.onNodeWithTag("task-workspace-decision-group-toggle-pr_412").performClick()
        rule.onNodeWithTag("task-workspace-batch-composer").assertIsDisplayed()
        rule.onNode(hasSetTextAction() and hasAnyAncestor(hasTestTag("task-workspace-batch-reply")))
            .performTextInput("Proceed with release")
        rule.onNodeWithTag("task-workspace-batch-submit").performClick()
        assertEquals(null to "Proceed with release", submittedBatch)

        // Switch to Governance tab: conflicts and merge train render.
        state = state.copy(tab = WorkspaceTab.Governance)
        rule.waitForIdle()
        rule.onNodeWithTag("task-workspace-conflict-row-t_epic-t_triage").assertIsDisplayed()
        rule.onNodeWithTag("task-workspace-mergetrain-row-t_epic").assertIsDisplayed()

        // Empty governance renders clean empty states.
        state = sampleState(tab = WorkspaceTab.Governance, emptyGovernance = true)
        rule.waitForIdle()
        rule.onNodeWithTag("task-workspace-conflicts-empty").assertIsDisplayed()
        rule.onNodeWithTag("task-workspace-mergetrain-empty").assertIsDisplayed()

        // Inactive module renders unavailable empty state.
        active = false
        rule.waitForIdle()
        rule.onNodeWithTag("task-workspace-unavailable").assertIsDisplayed()
        assertTrue(openedTasks.isNotEmpty())
    }

    @Config(sdk = [35], qualifiers = "en-w360dp-h780dp-xhdpi")
    @Test
    fun captureEnglishAllStylesLightAndDark() {
        captureLocaleSuite(localeTag = "en")
    }

    @Config(sdk = [35], qualifiers = "zh-rCN-w360dp-h780dp-xhdpi")
    @Test
    fun captureChineseSamples() {
        captureSingleLocaleSamples(localeTag = "zh")
    }

    @Config(sdk = [35], qualifiers = "ja-w360dp-h780dp-xhdpi")
    @Test
    fun captureJapaneseSamples() {
        captureSingleLocaleSamples(localeTag = "ja")
    }

    private fun captureLocaleSuite(localeTag: String) {
        var dark by mutableStateOf(false)
        var style by mutableStateOf(AppStyle.Glass)
        var screen by mutableStateOf("board")

        val baseState = sampleState()
        val sampleTask = WorkspaceTaskCard(
            id = "t_epic",
            title = "Android Task Workspace module",
            hasResolvedTitle = true,
            bucket = TodoBoardSectionKey.InProgress,
            directionId = "dir_mobile",
            directionLabel = "Mobile Clients",
            hasChildren = true,
            childDone = 2,
            childTotal = 4,
        )

        rule.setContent {
            val layers = remember { InWindowLayers() }
            PersonaTheme(style = style, darkTheme = dark, reduceMotion = true) {
                CompositionLocalProvider(LocalInWindowLayers provides layers) {
                Box(
                    Modifier
                        .testTag("shot")
                        .width(360.dp)
                        .height(780.dp)
                        .background(PersonaTheme.palette.background),
                ) {
                    val active = screen != "unavailable"
                    val uiState = when (screen) {
                        "decisions" -> sampleState(
                            tab = WorkspaceTab.Decisions,
                            selectedDecisionIds = setOf("t_decision", "t_epic"),
                        )
                        "governance" -> sampleState(tab = WorkspaceTab.Governance)
                        "organize-split" -> baseState.copy(mutationConflict = "Task updated on another device")
                        "unavailable" -> sampleState()
                        else -> sampleState(tab = WorkspaceTab.Board, historyExpanded = true)
                    }
                    TaskWorkspaceContent(
                        state = uiState,
                        active = active,
                        onBack = {},
                        onRefresh = {},
                        onSelectTab = {},
                        onSelectGrouping = {},
                        onUpdateSearch = {},
                        onSelectDirection = {},
                        onToggleRepository = {},
                        onSetStaleOnly = {},
                        onClearFilters = {},
                        onToggleHistory = {},
                        onSelectHistoryStatus = {},
                        onLoadMoreHistory = {},
                        onRetryHistory = {},
                        onOpenTask = {},
                        onLoadHierarchy = {},
                        onReorganizeTask = { _, _, _, _ -> },
                        onSetParent = { _, _, _ -> },
                        onDetachParent = { _, _ -> },
                        onSplitTask = { _, _, _ -> },
                        onMergeTask = { _, _, _ -> },
                        onDismissMutationFeedback = {},
                        onToggleDecisionItem = {},
                        onToggleDecisionGroup = {},
                        onSubmitDecisionBatch = { _, _ -> },
                        onQuickDecisionOption = { _, _ -> },
                        onDismissDecisionReceipt = {},
                        initialOrganizingTask = if (screen == "organize-split") sampleTask else null,
                        initialOrganizeTool = OrganizeTool.Split,
                    )
                    InWindowLayerHost(layers)
                }
                }
            }
        }

        // Capture Glass/Brief/Board x Light/Dark for Board, plus Glass Light/Dark for Decisions, Governance, Organize/Split, Unavailable.
        for (appStyle in listOf(AppStyle.Glass, AppStyle.Brief, AppStyle.Board)) {
            style = appStyle
            screen = "board"
            for (isDark in listOf(false, true)) {
                dark = isDark
                saveShot("tw-$localeTag-board-${appStyle.name.lowercase()}-${if (isDark) "dark" else "light"}.png")
            }
        }
        style = AppStyle.Glass
        for (target in listOf("decisions", "governance", "organize-split", "unavailable")) {
            screen = target
            for (isDark in listOf(false, true)) {
                dark = isDark
                saveShot("tw-$localeTag-$target-glass-${if (isDark) "dark" else "light"}.png")
            }
        }
    }

    private fun captureSingleLocaleSamples(localeTag: String) {
        var dark by mutableStateOf(false)
        var style by mutableStateOf(AppStyle.Glass)
        var screen by mutableStateOf("board")

        rule.setContent {
            PersonaTheme(style = style, darkTheme = dark, reduceMotion = true) {
                Box(
                    Modifier
                        .testTag("shot")
                        .width(360.dp)
                        .height(780.dp)
                        .background(PersonaTheme.palette.background),
                ) {
                    val uiState = when (screen) {
                        "decisions" -> sampleState(
                            tab = WorkspaceTab.Decisions,
                            selectedDecisionIds = setOf("t_decision", "t_epic"),
                        )
                        "governance" -> sampleState(tab = WorkspaceTab.Governance)
                        else -> sampleState(tab = WorkspaceTab.Board)
                    }
                    TaskWorkspaceContent(
                        state = uiState,
                        active = true,
                        onBack = {},
                        onRefresh = {},
                        onSelectTab = {},
                        onSelectGrouping = {},
                        onUpdateSearch = {},
                        onSelectDirection = {},
                        onToggleRepository = {},
                        onSetStaleOnly = {},
                        onClearFilters = {},
                        onToggleHistory = {},
                        onSelectHistoryStatus = {},
                        onLoadMoreHistory = {},
                        onRetryHistory = {},
                        onOpenTask = {},
                        onLoadHierarchy = {},
                        onReorganizeTask = { _, _, _, _ -> },
                        onSetParent = { _, _, _ -> },
                        onDetachParent = { _, _ -> },
                        onSplitTask = { _, _, _ -> },
                        onMergeTask = { _, _, _ -> },
                        onDismissMutationFeedback = {},
                        onToggleDecisionItem = {},
                        onToggleDecisionGroup = {},
                        onSubmitDecisionBatch = { _, _ -> },
                        onQuickDecisionOption = { _, _ -> },
                        onDismissDecisionReceipt = {},
                    )
                }
            }
        }

        style = AppStyle.Brief
        screen = "board"
        dark = false
        saveShot("tw-$localeTag-board-brief-light.png")

        style = AppStyle.Board
        screen = "decisions"
        dark = true
        saveShot("tw-$localeTag-decisions-board-dark.png")

        style = AppStyle.Glass
        screen = "governance"
        dark = false
        saveShot("tw-$localeTag-governance-glass-light.png")
    }

    private fun saveShot(name: String) {
        rule.waitForIdle()
        File(outDir(), name).outputStream().use { stream ->
            rule.onNodeWithTag("shot")
                .captureToImage()
                .asAndroidBitmap()
                .compress(Bitmap.CompressFormat.PNG, 100, stream)
        }
    }

    private fun sampleOkrBoard(
        directionId: String = "dir_mobile",
        presentation: OkrPresentationViewWire? = null,
    ): OkrBoardWire = OkrBoardWire(
        directionId = directionId,
        tenureId = "ten_1",
        controls = OkrControlsWire(uiVisible = true, targetAccepted = true, collectionAuthorized = true),
        controlsRevision = 2L,
        cycle = OkrCycleSnapshotWire(
            cycle = OkrCycleWire(
                id = "cyc_q4",
                directionId = directionId,
                tenureId = "ten_1",
                title = "Q4 Mobile Latency",
                rawPhase = "tracking",
                periodStart = "2026-10-01T00:00:00Z",
                periodEnd = "2026-12-31T00:00:00Z",
                rawStatus = "active",
            ),
            revision = 1L,
        ),
        metrics = listOf(
            OkrMetricBoardWire(
                metric = OkrMetricSpecWire(
                    id = "m_p95",
                    directionId = directionId,
                    title = "Cold start P95",
                    unit = "ms",
                    rawDirection = "lower_is_better",
                    baseline = 640.0,
                    target = 400.0,
                    budgetLimit = 500.0,
                    definitionVersion = "v1",
                ),
                primarySeriesId = "s_prod",
                series = listOf(
                    OkrSeriesStateWire(
                        series = OkrMetricSeriesWire(id = "s_prod", metricId = "m_p95", rawRole = "primary"),
                        baseline = 640.0,
                        current = 448.0,
                        netChange = -192.0,
                        progressRatio = 0.8,
                        rawMeasurementTrust = "trusted",
                        rawTargetStatus = "not_achieved",
                        rawBudgetStatus = "within",
                        lastMeasuredAt = "2026-12-25T10:30:00Z",
                        rawFreshnessState = "fresh",
                        rawCollectionState = "active",
                    ),
                ),
            ),
        ),
        presentation = presentation,
    )

    private fun sampleTablePresentation(
        page: Int = 1,
        unsupported: Boolean = false,
    ): OkrPresentationViewWire {
        val rawView = TaskWorkspaceJson.parseToJsonElement(
            if (unsupported) {
                """
                {
                  "title": "Latency breakdown",
                  "fallback": "Cold start breakdown: Home 410ms · Feed 448ms (rows 1-16 of 144)",
                  "sections": [
                    {"items": [{"type": "future_unsupported_widget", "text": "N/A"}]}
                  ]
                }
                """.trimIndent()
            } else {
                """
                {
                  "title": "Latency breakdown",
                  "fallback": "Cold start breakdown: Home 410ms · Feed 448ms (rows 1-16 of 144)",
                  "sections": [
                    {
                      "key": "facts",
                      "title": "Latency breakdown",
                      "items": [
                        {
                          "type": "table",
                          "columns": [{"title": "Screen"}, {"title": "P95 (ms)"}],
                          "rows": [["Home", "410"], ["Feed", "448"]]
                        }
                      ]
                    }
                  ]
                }
                """.trimIndent()
            },
        ) as JsonObject
        return OkrPresentationViewWire(
            status = OkrPresentationStatus.Active,
            layoutRevision = 3L,
            schemaVersion = "v1",
            contractFingerprint = "fp_1",
            observationId = "obs_42",
            factDigest = "dig_42",
            measuredAt = "2026-12-25T10:30:00Z",
            freshnessState = OkrFreshnessState.Fresh,
            kind = OkrPresentationKind.Table,
            page = page,
            pageSize = 16,
            totalRows = 144,
            hasMore = page < 9,
            view = rawView,
        )
    }

    private fun testViewBlocks(): ViewBlocks = ViewBlocks(
        parse = { _, _ -> null },
        draw = {},
        contextView = { view, _, _ ->
            Column(Modifier.testTag("stub-context-view-rendered")) {
                Text(view.title ?: "OKR View")
                Text("Sections: ${view.sections.size}")
            }
        },
    )

    @Config(sdk = [35], qualifiers = "en-w360dp-h780dp-xhdpi")
    @Test
    fun okrBoardDegradationRecompositionAccessibilityAndScopeSwitching() {
        val board = sampleOkrBoard()
        val pv = sampleTablePresentation(page = 1)
        var provideBlocks by mutableStateOf(true)
        var recomposeTick by mutableIntStateOf(0)
        var expandedCalls = 0
        var pagedTargets = mutableListOf<Int>()
        var reloadedLatest = 0
        var uiState by mutableStateOf(
            sampleState().copy(
                scopeKey = "acct_a\u0000mgr_1",
                selectedDirectionId = "dir_mobile",
                okr = DirectionOkrUiState(
                    directionId = "dir_mobile",
                    boardOutcome = TaskWorkspaceOutcome.Loaded(board),
                    lastBoard = board,
                    selectedMetricId = "m_p95",
                ),
            ),
        )

        rule.setContent {
            val tick = recomposeTick
            val blocks = if (provideBlocks) remember { testViewBlocks() } else null
            PersonaTheme(darkTheme = false, reduceMotion = true) {
                CompositionLocalProvider(LocalViewBlocks provides blocks) {
                    Box(
                        Modifier
                            .width(360.dp)
                            .height(780.dp)
                            .background(PersonaTheme.palette.background)
                            .testTag("okr-host-tick-$tick"),
                    ) {
                        TaskWorkspaceContent(
                            state = uiState,
                            active = true,
                            onBack = {},
                            onRefresh = {},
                            onSelectTab = {},
                            onSelectGrouping = {},
                            onUpdateSearch = {},
                            onSelectDirection = {},
                            onToggleRepository = {},
                            onSetStaleOnly = {},
                            onClearFilters = {},
                            onToggleHistory = {},
                            onSelectHistoryStatus = {},
                            onLoadMoreHistory = {},
                            onRetryHistory = {},
                            onOpenTask = {},
                            onLoadHierarchy = {},
                            onReorganizeTask = { _, _, _, _ -> },
                            onSetParent = { _, _, _ -> },
                            onDetachParent = { _, _ -> },
                            onSplitTask = { _, _, _ -> },
                            onMergeTask = { _, _, _ -> },
                            onDismissMutationFeedback = {},
                            onToggleDecisionItem = {},
                            onToggleDecisionGroup = {},
                            onSubmitDecisionBatch = { _, _ -> },
                            onQuickDecisionOption = { _, _ -> },
                            onDismissDecisionReceipt = {},
                            onToggleOkrPresentation = {
                                expandedCalls += 1
                                uiState = uiState.copy(
                                    okr = uiState.okr.copy(
                                        presentationExpanded = !uiState.okr.presentationExpanded,
                                        presentationLoaded = true,
                                        presentation = pv,
                                    ),
                                )
                            },
                            onGoToOkrPresentationPage = { target ->
                                pagedTargets += target
                                uiState = uiState.copy(
                                    okr = uiState.okr.copy(
                                        presentation = sampleTablePresentation(page = target),
                                    ),
                                )
                            },
                            onReloadLatestOkrPresentation = {
                                reloadedLatest += 1
                                uiState = uiState.copy(
                                    okr = uiState.okr.copy(
                                        presentationDrift = null,
                                        presentation = pv,
                                    ),
                                )
                            },
                        )
                    }
                }
            }
        }

        // Default collapsed: scalar header visible, custom presentation panel hidden.
        rule.onNodeWithTag("task-workspace-okr-panel").assertIsDisplayed()
        rule.onNodeWithTag("task-workspace-okr-scalar-header").assertIsDisplayed()
        rule.onNodeWithTag("task-workspace-okr-presentation-toggle")
            .assertIsDisplayed()
            .assert(SemanticsMatcher.expectValue(SemanticsProperties.StateDescription, "Collapsed"))
        rule.onNodeWithTag("task-workspace-okr-presentation-panel").assertDoesNotExist()

        // Explicit expand renders LocalViewBlocks read-only view and accessible pagination.
        rule.onNodeWithTag("task-workspace-okr-presentation-toggle").performClick()
        rule.onNodeWithTag("task-workspace-okr-presentation-toggle")
            .assert(SemanticsMatcher.expectValue(SemanticsProperties.StateDescription, "Expanded"))
        rule.onNodeWithTag("task-workspace-okr-presentation-view").assertIsDisplayed()
        rule.onNodeWithTag("stub-context-view-rendered").assertIsDisplayed()
        rule.onNodeWithTag("task-workspace-okr-presentation-page-info")
            .assert(SemanticsMatcher.expectValue(SemanticsProperties.LiveRegion, LiveRegionMode.Polite))
        assertEquals(1, expandedCalls)

        // Unrelated recomposition stays stable without resetting view or re-triggering expand.
        recomposeTick += 1
        rule.waitForIdle()
        rule.onNodeWithTag("stub-context-view-rendered").assertIsDisplayed()
        assertEquals(1, expandedCalls)

        // Paging button requests next page.
        rule.onNodeWithTag("task-workspace-okr-presentation-next").performClick()
        assertEquals(listOf(2), pagedTargets)

        // Drift banner renders with one-click reload latest.
        uiState = uiState.copy(okr = uiState.okr.copy(presentationDrift = OkrPresentationDriftKind.SnapshotChanged))
        rule.waitForIdle()
        rule.onNodeWithTag("task-workspace-okr-presentation-drift").assertIsDisplayed()
        rule.onNodeWithText("Load latest").performClick()
        assertEquals(1, reloadedLatest)

        // Missing LocalViewBlocks degrades atomically to fallback plain-text summary.
        provideBlocks = false
        rule.waitForIdle()
        rule.onNodeWithTag("task-workspace-okr-presentation-view").assertDoesNotExist()
        rule.onNodeWithTag("task-workspace-okr-presentation-degraded").assertIsDisplayed()
        rule.onNodeWithTag("task-workspace-okr-presentation-fallback").assertIsDisplayed()

        // Unsupported component degrades atomically even when LocalViewBlocks is provided.
        provideBlocks = true
        uiState = uiState.copy(okr = uiState.okr.copy(presentation = sampleTablePresentation(unsupported = true)))
        rule.waitForIdle()
        rule.onNodeWithTag("task-workspace-okr-presentation-view").assertDoesNotExist()
        rule.onNodeWithTag("task-workspace-okr-presentation-degraded").assertIsDisplayed()
        rule.onNodeWithTag("task-workspace-okr-presentation-fallback").assertIsDisplayed()

        // Switching account/direction clears stale OKR view so old direction never bleeds.
        uiState = uiState.copy(
            scopeKey = "acct_b\u0000mgr_2",
            selectedDirectionId = "dir_server",
            okr = DirectionOkrUiState(directionId = "dir_server"),
        )
        rule.waitForIdle()
        rule.onNodeWithTag("task-workspace-okr-presentation-panel").assertDoesNotExist()
        rule.onNodeWithTag("task-workspace-okr-scalar-header").assertDoesNotExist()
    }

    @Config(sdk = [35], qualifiers = "en-w360dp-h780dp-xhdpi")
    @Test
    fun captureOkrBoardLightDarkDegradedAndLargeFontShots() {
        var dark by mutableStateOf(false)
        var fontScale by mutableStateOf(1.0f)
        var provideBlocks by mutableStateOf(true)
        var expanded by mutableStateOf(false)
        var drift by mutableStateOf<OkrPresentationDriftKind?>(null)

        val board = sampleOkrBoard()
        val pv = sampleTablePresentation(page = 1)

        rule.setContent {
            val baseDensity = LocalDensity.current
            val blocks = if (provideBlocks) remember { testViewBlocks() } else null
            PersonaTheme(style = AppStyle.Glass, darkTheme = dark, reduceMotion = true) {
                CompositionLocalProvider(
                    LocalDensity provides Density(baseDensity.density, fontScale),
                    LocalViewBlocks provides blocks,
                ) {
                    Box(
                        Modifier
                            .testTag("shot")
                            .width(360.dp)
                            .height(780.dp)
                            .background(PersonaTheme.palette.background),
                    ) {
                        val uiState = sampleState().copy(
                            selectedDirectionId = "dir_mobile",
                            okr = DirectionOkrUiState(
                                directionId = "dir_mobile",
                                boardOutcome = TaskWorkspaceOutcome.Loaded(board),
                                lastBoard = board,
                                selectedMetricId = "m_p95",
                                presentationExpanded = expanded,
                                presentationLoaded = expanded,
                                presentation = if (expanded) pv else null,
                                presentationDrift = drift,
                            ),
                        )
                        TaskWorkspaceContent(
                            state = uiState,
                            active = true,
                            onBack = {},
                            onRefresh = {},
                            onSelectTab = {},
                            onSelectGrouping = {},
                            onUpdateSearch = {},
                            onSelectDirection = {},
                            onToggleRepository = {},
                            onSetStaleOnly = {},
                            onClearFilters = {},
                            onToggleHistory = {},
                            onSelectHistoryStatus = {},
                            onLoadMoreHistory = {},
                            onRetryHistory = {},
                            onOpenTask = {},
                            onLoadHierarchy = {},
                            onReorganizeTask = { _, _, _, _ -> },
                            onSetParent = { _, _, _ -> },
                            onDetachParent = { _, _ -> },
                            onSplitTask = { _, _, _ -> },
                            onMergeTask = { _, _, _ -> },
                            onDismissMutationFeedback = {},
                            onToggleDecisionItem = {},
                            onToggleDecisionGroup = {},
                            onSubmitDecisionBatch = { _, _ -> },
                            onQuickDecisionOption = { _, _ -> },
                            onDismissDecisionReceipt = {},
                        )
                    }
                }
            }
        }

        // 1. Default collapsed OKR board in Light & Dark
        expanded = false
        dark = false
        saveShot("okr-en-collapsed-light.png")
        dark = true
        saveShot("okr-en-collapsed-dark.png")

        // 2. Expanded OKR presentation with LocalViewBlocks + drift banner in Light & Dark
        expanded = true
        provideBlocks = true
        drift = OkrPresentationDriftKind.SnapshotChanged
        dark = false
        saveShot("okr-en-expanded-drift-light.png")
        dark = true
        saveShot("okr-en-expanded-drift-dark.png")

        // 3. Degraded fallback (LocalViewBlocks missing)
        drift = null
        provideBlocks = false
        dark = false
        saveShot("okr-en-degraded-light.png")

        // 4. Large font accessibility (1.6x) on 360dp narrow screen
        provideBlocks = true
        fontScale = 1.6f
        dark = false
        saveShot("okr-en-largefont-light.png")
    }

    @Config(sdk = [35], qualifiers = "en-w360dp-h780dp-xhdpi")
    @Test
    fun okrScreenClearsStateOnAccountSwitchAndSupportsParseDrawFallback() {
        val boardA = sampleOkrBoard(directionId = "dir_mobile")
        val boardB = sampleOkrBoard(directionId = "dir_mobile").copy(
            cycle = OkrCycleSnapshotWire(
                cycle = OkrCycleWire(
                    id = "cyc_b",
                    directionId = "dir_mobile",
                    tenureId = "ten_b",
                    title = "Account B Q1",
                    rawPhase = "review",
                    periodStart = "2027-01-01T00:00:00Z",
                    periodEnd = "2027-03-31T00:00:00Z",
                    rawStatus = "active",
                ),
            ),
        )
        val pvA = sampleTablePresentation(page = 1)
        var currentAccount by mutableStateOf("acct_a")
        var parseReturnsBlock by mutableStateOf(true)
        val fakeApi = FakeTaskWorkspaceApi(board = sampleState().effectiveBoard!!).apply {
            okrHandler = { _, query, _ ->
                val base = if (currentAccount == "acct_a") boardA else boardB
                if (query.presentation) base.copy(presentation = pvA) else base
            }
        }

        rule.setContent {
            val allowParse = parseReturnsBlock
            val blocks = remember(allowParse) {
                ViewBlocks(
                    parse = { lang, code -> if (allowParse && lang == "persona-view" && code.isNotBlank()) code else null },
                    draw = {
                        Text("Parsed fallback renderer", modifier = Modifier.testTag("stub-parse-draw-rendered"))
                    },
                    contextView = null,
                )
            }
            PersonaTheme(darkTheme = false, reduceMotion = true) {
                CompositionLocalProvider(LocalViewBlocks provides blocks) {
                    Box(Modifier.width(360.dp).height(780.dp).background(PersonaTheme.palette.background)) {
                        TaskWorkspaceScreen(
                            api = fakeApi,
                            active = true,
                            accountScope = currentAccount,
                            manager = "work",
                            initialDirectionId = "dir_mobile",
                            onBack = {},
                            onOpenTask = {},
                        )
                    }
                }
            }
        }

        rule.waitForIdle()
        rule.onNodeWithTag("task-workspace-okr-panel").assertIsDisplayed()
        rule.onNodeWithText("Q4 Mobile Latency · 2026-10-01 – 2026-12-31").assertIsDisplayed()

        // Expand custom details: uses ViewBlocks.parse("persona-view", ...) + draw when contextView == null.
        rule.onNodeWithTag("task-workspace-okr-presentation-toggle").performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("stub-parse-draw-rendered").assertIsDisplayed()

        // When parse returns null, atomically degrades to fallback plain text.
        parseReturnsBlock = false
        rule.waitForIdle()
        rule.onNodeWithTag("stub-parse-draw-rendered").assertDoesNotExist()
        rule.onNodeWithTag("task-workspace-okr-presentation-fallback").assertIsDisplayed()

        // Switching accountScope clears expanded custom view and loads Account B cleanly.
        currentAccount = "acct_b"
        rule.waitForIdle()
        rule.onNodeWithTag("task-workspace-okr-presentation-panel").assertDoesNotExist()
        rule.onNodeWithText("Account B Q1 · 2027-01-01 – 2027-03-31").assertIsDisplayed()
    }

    @Config(sdk = [35], qualifiers = "en-w360dp-h780dp-xhdpi")
    @Test
    fun okrScalarHeaderHidesFallbackCurrentWhenMeasurementIsMissing() {
        val missingBoard = OkrBoardWire(
            directionId = "dir_mobile",
            tenureId = "ten_1",
            controls = OkrControlsWire(uiVisible = true, targetAccepted = true, collectionAuthorized = true),
            cycle = OkrCycleSnapshotWire(
                cycle = OkrCycleWire(
                    id = "cyc_q4",
                    directionId = "dir_mobile",
                    tenureId = "ten_1",
                    title = "Q4 Mobile Latency",
                    rawPhase = "tracking",
                    periodStart = "2026-10-01T00:00:00Z",
                    periodEnd = "2026-12-31T00:00:00Z",
                    rawStatus = "active",
                ),
            ),
            metrics = listOf(
                OkrMetricBoardWire(
                    metric = OkrMetricSpecWire(
                        id = "m_p95",
                        directionId = "dir_mobile",
                        title = "Cold start P95",
                        unit = "ms",
                        rawDirection = "lower_is_better",
                        baseline = 640.0,
                        target = 400.0,
                    ),
                    primarySeriesId = "s_prod",
                    series = listOf(
                        OkrSeriesStateWire(
                            series = OkrMetricSeriesWire(id = "s_prod", metricId = "m_p95", rawRole = "primary"),
                            baseline = 640.0,
                            current = 640.0,
                            netChange = 0.0,
                            rawMeasurementTrust = "missing",
                            rawTargetStatus = "no_measurement",
                            rawFreshnessState = "missing",
                            rawCollectionState = "unconfigured",
                        ),
                    ),
                ),
            ),
        )

        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true) {
                Box(Modifier.width(360.dp).height(780.dp).background(PersonaTheme.palette.background)) {
                    DirectionOkrBoardCard(
                        okr = DirectionOkrUiState(
                            directionId = "dir_mobile",
                            boardOutcome = TaskWorkspaceOutcome.Loaded(missingBoard),
                            lastBoard = missingBoard,
                            selectedMetricId = "m_p95",
                        ),
                        onRefresh = {},
                        onSelectMetric = {},
                        onTogglePresentation = {},
                        onGoToPage = {},
                        onReloadLatestPresentation = {},
                    )
                }
            }
        }

        rule.onNodeWithTag("task-workspace-okr-current-value", useUnmergedTree = true)
            .assertIsDisplayed()
            .assertTextEquals("—")
        rule.onNodeWithTag("task-workspace-okr-baseline-value", useUnmergedTree = true)
            .assertIsDisplayed()
            .assertTextEquals("640 ms")
        rule.onNodeWithTag("task-workspace-okr-delta-value", useUnmergedTree = true)
            .assertIsDisplayed()
            .assertTextEquals("—")
    }
}
