package persona.module.taskworkspace

import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.test.runTest
import okhttp3.OkHttpClient
import okhttp3.mockwebserver.MockResponse
import okhttp3.mockwebserver.MockWebServer
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import persona.core.contracts.generated.TodoBoardSectionKey
import persona.core.contracts.generated.TodoDecisionCauseKind

class HttpTaskWorkspaceApiTest {
    private lateinit var server: MockWebServer
    private lateinit var api: HttpTaskWorkspaceApi

    @Before
    fun setUp() {
        server = MockWebServer()
        server.start()
        api = HttpTaskWorkspaceApi(
            baseUrl = server.url("/").toString(),
            token = "tok_test",
            client = OkHttpClient(),
        )
    }

    @After
    fun tearDown() {
        server.shutdown()
    }

    @Test
    fun getBoardEncodesQueryParamsAndManagerHeader() = runTest {
        server.enqueue(
            MockResponse().setBody(
                """
                {
                  "status_groups": [
                    {
                      "key": "needs_you",
                      "total_count": 1,
                      "visible_count": 1,
                      "entries": [{"todo_id": "t1", "parent_title": "Parent", "part_of": "p1"}]
                    },
                    {
                      "key": "future_bucket",
                      "total_count": 1,
                      "visible_count": 1,
                      "entries": [{"todo_id": "t2"}]
                    }
                  ],
                  "direction_groups": [
                    {
                      "direction_id": "dir_1",
                      "label": "Release",
                      "counts": {"needs_you": 1, "in_progress": 0, "pending_review": 0, "waiting": 0, "done": 2, "total": 3},
                      "todo_ids": ["t1"]
                    }
                  ],
                  "counts": {"needs_you": 1, "open_total": 2, "done": 2}
                }
                """.trimIndent(),
            ),
        )

        val board = api.getBoard(
            query = WorkspaceBoardQuery(
                direction = "dir_1",
                repositories = listOf("repo_a", "repo_b", "repo_a"),
                includeOpenChildren = true,
                stale = true,
                staleHours = 48.0,
            ),
            manager = "work",
        )

        val req = server.takeRequest()
        assertEquals("GET", req.method)
        assertEquals("Bearer tok_test", req.getHeader("Authorization"))
        assertEquals("work", req.getHeader("X-Persona-Manager"))
        val url = requireNotNull(req.requestUrl)
        assertEquals("/api/v1/modules/task-workspace/board", url.encodedPath)
        assertEquals("dir_1", url.queryParameter("direction"))
        assertEquals(listOf("repo_a", "repo_b"), url.queryParameterValues("repository"))
        assertEquals("true", url.queryParameter("include_open_children"))
        assertEquals("true", url.queryParameter("stale"))
        assertEquals("48", url.queryParameter("stale_hours"))

        assertEquals(2, board.statusGroups.size)
        assertEquals(TodoBoardSectionKey.NeedsYou, board.statusGroups[0].key)
        assertEquals(TodoBoardSectionKey.Unknown("future_bucket"), board.statusGroups[1].key)
        assertEquals("dir_1", board.directionGroups[0].directionId.raw)
        assertEquals(2, board.counts.openTotal)
    }

    @Test
    fun getHistoryAndConfigEndpointsDecodeCleanly() = runTest {
        server.enqueue(
            MockResponse().setBody(
                """
                {
                  "items": [
                    {
                      "id": "t_done",
                      "title": "Ship release",
                      "phase": "cancelled",
                      "updated_at": "2026-12-15T08:00:00Z",
                      "direction_id": "dir_1",
                      "direction_label": "Release",
                      "part_of": "",
                      "parent_title": ""
                    }
                  ],
                  "total_count": 5,
                  "next_cursor": "cur_2"
                }
                """.trimIndent(),
            ),
        )
        server.enqueue(
            MockResponse().setBody(
                """{"manager":"assistant","directions":[{"id":"dir_1","name":"Release","project":"persona"}]}""",
            ),
        )
        server.enqueue(
            MockResponse().setBody(
                """{"manager":"assistant","workspace_rules":{"base_directory":"/work"},"effective_workspace_rules":{},"system_defaults":{},"workspace_naming_version":"v1","task_workspace_preference":"isolated"}""",
            ),
        )

        val page = api.getHistory(
            WorkspaceHistoryQuery(
                status = WorkspaceHistoryStatus.Cancelled,
                direction = "dir_1",
                repositories = listOf("repo_a"),
                search = "release",
                limit = 10,
                cursor = "cur_1",
            ),
            manager = null,
        )
        val historyReq = server.takeRequest()
        val historyUrl = requireNotNull(historyReq.requestUrl)
        assertEquals("/api/v1/modules/task-workspace/history", historyUrl.encodedPath)
        assertEquals("cancelled", historyUrl.queryParameter("status"))
        assertEquals("dir_1", historyUrl.queryParameter("direction"))
        assertEquals(listOf("repo_a"), historyUrl.queryParameterValues("repository"))
        assertEquals("release", historyUrl.queryParameter("q"))
        assertEquals("10", historyUrl.queryParameter("limit"))
        assertEquals("cur_1", historyUrl.queryParameter("cursor"))
        assertNull(historyReq.getHeader("X-Persona-Manager"))
        assertEquals(WorkspaceHistoryStatus.Cancelled, page.items.single().phase)
        assertEquals("cur_2", page.nextCursor)

        val dirs = api.getDirections("mgr_2")
        val dirReq = server.takeRequest()
        assertEquals("/api/v1/modules/task-workspace/directions", dirReq.requestUrl?.encodedPath)
        assertEquals("mgr_2", dirReq.getHeader("X-Persona-Manager"))
        assertEquals("Release", dirs.directions.single().displayName)

        val profile = api.getWorkspaceProfile("mgr_2")
        val profileReq = server.takeRequest()
        assertEquals("/api/v1/modules/task-workspace/workspace-profiles", profileReq.requestUrl?.encodedPath)
        assertEquals("isolated", profile.preference)
    }

    @Test
    fun reorganizeEncodesClearDirectionAndOmitsNullPartOf() = runTest {
        server.enqueue(
            MockResponse().setBody(
                """{"updated":[{"id":"t1","title":"Task 1","part_of":"","direction_id":""}],"transferred_ids":[]}""",
            ),
        )

        val res = api.reorganize(
            WorkspaceReorganizeRequest(
                ids = listOf("t1"),
                partOf = null,
                directionId = "",
                includeChildren = true,
            ),
            manager = "work",
        )

        val req = server.takeRequest()
        assertEquals("POST", req.method)
        assertEquals("/api/v1/modules/task-workspace/reorganize", req.requestUrl?.encodedPath)
        val body = req.body.readUtf8()
        assertTrue("Clearing direction must send explicit empty string: $body", "\"direction_id\":\"\"" in body)
        assertFalse("Omitted part_of must not be serialized: $body", "part_of" in body)
        assertTrue("\"include_children\":true" in body)
        assertEquals("t1", res.updated.single().id)
    }

    @Test
    fun hierarchySplitMergeEndpointsMatchServerContract() = runTest {
        server.enqueue(MockResponse().setBody("""{"task_id":"t1","part_of":"p1","children":["c1"]}"""))
        server.enqueue(MockResponse().setBody("""{"task_id":"t1","part_of":"p2"}"""))
        server.enqueue(MockResponse().setBody("""{"task_id":"t1","part_of":""}"""))
        server.enqueue(MockResponse().setBody("""{"source_id":"t1","children":[{"id":"s1","title":"Step 1"}],"moved_blockers":1}"""))
        server.enqueue(MockResponse().setBody("""{"target_id":"t1","source_id":"t2","reparented_children":["c2"],"transferred_blockers":1,"transferred_links":2}"""))

        val h = api.getHierarchy("t1", "work")
        assertEquals("p1", h.partOf)
        assertEquals(listOf("c1"), h.children)
        assertEquals("GET", server.takeRequest().method)

        val linked = api.setParent("t1", "p2", "work")
        val putReq = server.takeRequest()
        assertEquals("PUT", putReq.method)
        assertEquals("/api/v1/modules/task-workspace/hierarchy/t1", putReq.requestUrl?.encodedPath)
        assertEquals("""{"part_of":"p2"}""", putReq.body.readUtf8())
        assertEquals("p2", linked.partOf)

        val detached = api.detachParent("t1", "work")
        val delReq = server.takeRequest()
        assertEquals("DELETE", delReq.method)
        assertEquals("/api/v1/modules/task-workspace/hierarchy/t1", delReq.requestUrl?.encodedPath)
        assertEquals("", detached.partOf)

        val split = api.splitTask(
            "t1",
            WorkspaceSplitRequest(listOf(WorkspaceSplitChild(title = "Step 1", priority = "high", copyRepoLinks = true))),
            "work",
        )
        val splitReq = server.takeRequest()
        assertEquals("POST", splitReq.method)
        assertEquals("/api/v1/modules/task-workspace/tasks/t1/split", splitReq.requestUrl?.encodedPath)
        assertEquals(1, split.children.size)

        val merged = api.mergeTasks("t1", WorkspaceMergeRequest(sourceId = "t2", forceWithActiveAgent = true), "work")
        val mergeReq = server.takeRequest()
        assertEquals("POST", mergeReq.method)
        assertEquals("/api/v1/modules/task-workspace/tasks/t1/merge", mergeReq.requestUrl?.encodedPath)
        assertEquals(2, merged.transferredLinks)
    }

    @Test
    fun decisionsWriteConflictsAndMergeTrainDecodeIncludingUnknownEnums() = runTest {
        server.enqueue(
            MockResponse().setBody(
                """
                {
                  "groups": [
                    {
                      "key": "g1",
                      "cause_kind": "shared_pr",
                      "label": "PR #42",
                      "count": 1,
                      "items": [
                        {
                          "task_id": "t1",
                          "ask_id": "ask_1",
                          "asked_at": "2026-12-15T07:00:00Z",
                          "ask": {"verdict": "approve", "headline": "Ship PR #42?", "asked_at": "2026-12-15T07:00:00Z", "options": [{"label": "Approve"}]}
                        }
                      ]
                    }
                  ],
                  "total_pending": 1
                }
                """.trimIndent(),
            ),
        )
        server.enqueue(
            MockResponse().setBody(
                """
                {
                  "results": [
                    {"task_id": "t1", "ok": false, "error": {"status": 409, "code": "ask_stale", "message": "Ask updated"}}
                  ],
                  "succeeded": 0,
                  "failed": 1
                }
                """.trimIndent(),
            ),
        )
        server.enqueue(
            MockResponse().setBody(
                """
                {
                  "conflicts": [
                    {
                      "task_a": "t1",
                      "task_b": "t2",
                      "repo_key": "org/repo",
                      "layer": "future_layer",
                      "action": "serialize",
                      "static_overlaps": ["src/a.kt"],
                      "runtime_files": ["src/b.kt"]
                    }
                  ]
                }
                """.trimIndent(),
            ),
        )
        server.enqueue(
            MockResponse().setBody(
                """
                {
                  "repos": [
                    {
                      "repo_key": "org/repo",
                      "head": {"todo_id": "t1", "pr_number": 42, "state": "active", "policy": "human_review_required", "approved": true, "position": 1, "conflicts": false},
                      "queue": [{"todo_id": "t2", "pr_number": 43, "state": "future_state", "policy": "auto_merge", "approved": false, "position": 2, "conflicts": true}]
                    }
                  ],
                  "by_todo": {"t1": {"repo_key": "org/repo", "position": 1, "state": "active"}}
                }
                """.trimIndent(),
            ),
        )

        val groups = api.getDecisionGroups("work")
        assertEquals(TodoDecisionCauseKind.SharedPr, groups.groups.single().causeKind)
        assertEquals("/api/v1/modules/task-workspace/decisions/groups", server.takeRequest().requestUrl?.encodedPath)

        val receipt = api.submitDecisionBatch(
            WorkspaceDecisionBatch(
                listOf(WorkspaceDecisionAnswer("t1", "ask_1", "2026-12-15T07:00:00Z", option = "Approve")),
            ),
            "work",
        )
        assertEquals(1, receipt.failed)
        assertEquals(WorkspaceDecisionErrorCode.AskStale, receipt.results.single().error?.code)
        assertEquals("/api/v1/modules/task-workspace/decisions/batch", server.takeRequest().requestUrl?.encodedPath)

        val conflicts = api.getWriteConflicts(taskId = "t1", manager = "work")
        val conflictReq = server.takeRequest()
        assertEquals("/api/v1/modules/task-workspace/write-conflicts", conflictReq.requestUrl?.encodedPath)
        assertEquals("t1", conflictReq.requestUrl?.queryParameter("task_id"))
        assertEquals(WorkspaceConflictLayer.Unknown, conflicts.conflicts.single().layer)
        assertEquals(WorkspaceConflictAction.Serialize, conflicts.conflicts.single().action)

        val train = api.getMergeTrain("work")
        assertEquals("/api/v1/modules/task-workspace/mergetrain", server.takeRequest().requestUrl?.encodedPath)
        assertEquals(WorkspaceMergeTrainState.Active, train.repos.single().head?.state)
        assertEquals(WorkspaceMergeTrainState.Unknown, train.repos.single().queue.single().state)
        assertEquals(WorkspaceMergeTrainReviewPolicy.AutoMerge, train.repos.single().queue.single().policy)
    }

    @Test
    fun errorStatusMappingSeparatesUnavailableOfflineConflictAndFailed() = runTest {
        server.enqueue(MockResponse().setResponseCode(404).setBody("""{"error":"not found"}"""))
        val unavailable404 = runWorkspaceCall { api.getBoard() }
        assertTrue(unavailable404 is TaskWorkspaceOutcome.Unavailable)

        server.enqueue(MockResponse().setResponseCode(501).setBody("""{"error":"not implemented"}"""))
        val unavailable501 = runWorkspaceCall { api.getBoard() }
        assertTrue(unavailable501 is TaskWorkspaceOutcome.Unavailable)

        server.enqueue(MockResponse().setResponseCode(503).setBody("""{"code":"unavailable","error":"module off"}"""))
        val unavailable503 = runWorkspaceCall { api.getBoard() }
        assertTrue(unavailable503 is TaskWorkspaceOutcome.Unavailable)

        server.enqueue(MockResponse().setResponseCode(503).setBody("""{"code":"assistant_offline","error":"assistant offline"}"""))
        val offline503 = runWorkspaceCall { api.getBoard() }
        assertTrue(offline503 is TaskWorkspaceOutcome.Offline)

        server.enqueue(MockResponse().setResponseCode(409).setBody("""{"code":"conflict","error":"stale revision"}"""))
        val conflict409 = runWorkspaceCall {
            api.reorganize(WorkspaceReorganizeRequest(ids = listOf("t1"), directionId = "dir_1"))
        }
        assertTrue(conflict409 is TaskWorkspaceOutcome.Conflict)

        server.enqueue(MockResponse().setResponseCode(500).setBody("""{"error":"internal error"}"""))
        val failed500 = runWorkspaceCall { api.getBoard() }
        assertTrue(failed500 is TaskWorkspaceOutcome.Failed)
    }

    @Test
    fun pairingChangeFenceThrowsCancellationException() = runTest {
        var current = false
        val scopedApi = HttpTaskWorkspaceApi(
            baseUrl = server.url("/").toString(),
            token = "tok_test",
            client = OkHttpClient(),
            isCurrent = { current },
        )
        var cancelled = false
        try {
            runWorkspaceCall { scopedApi.getBoard() }
        } catch (_: CancellationException) {
            cancelled = true
        }
        assertTrue("CancellationException must never be swallowed", cancelled)
    }

    @Test
    fun getDirectionOkrBoardOmitsPresentationByDefaultAndPinsObservationOnOptInPaging() = runTest {
        server.enqueue(
            MockResponse().setBody(
                """
                {
                  "direction_id": "dir_1",
                  "tenure_id": "ten_1",
                  "controls": {"ui_visible": true, "target_accepted": true, "collection_authorized": true, "alerts_subscribed": false},
                  "controls_revision": 3,
                  "cycle": {
                    "cycle": {
                      "id": "cyc_1",
                      "direction_id": "dir_1",
                      "tenure_id": "ten_1",
                      "title": "Q4 Latency",
                      "phase": "tracking",
                      "period_start": "2026-10-01T00:00:00Z",
                      "period_end": "2026-12-31T00:00:00Z",
                      "status": "active"
                    },
                    "revision": 2,
                    "updated_at": "2026-12-15T08:00:00Z"
                  },
                  "metrics": [
                    {
                      "metric": {
                        "id": "m_p95",
                        "direction_id": "dir_1",
                        "title": "API P95",
                        "unit": "ms",
                        "direction": "lower_is_better",
                        "baseline": 240.0,
                        "target": 150.0,
                        "definition_version": "v1"
                      },
                      "primary_series_id": "s_1",
                      "series": [
                        {
                          "series": {"id": "s_1", "metric_id": "m_p95", "env_fingerprint": "prod", "role": "primary"},
                          "baseline": 240.0,
                          "current": 168.0,
                          "net_change": -72.0,
                          "progress_ratio": 0.8,
                          "measurement_trust": "trusted",
                          "target_status": "not_achieved",
                          "budget_status": "within",
                          "baseline_observation_id": "obs_base_1",
                          "current_observation_id": "obs_cur_2",
                          "freshness_state": "fresh",
                          "collection_state": "active",
                          "last_measured_at": "2026-12-15T08:00:00Z",
                          "updated_at": "2026-12-15T08:00:00Z"
                        }
                      ]
                    }
                  ]
                }
                """.trimIndent(),
            ),
        )
        server.enqueue(
            MockResponse().setBody(
                """
                {
                  "direction_id": "dir_1",
                  "tenure_id": "ten_1",
                  "controls": {"ui_visible": true},
                  "metrics": [],
                  "presentation": {
                    "status": "active",
                    "layout_revision": 4,
                    "schema_version": "v1",
                    "contract_fingerprint": "fp_1",
                    "observation_id": "obs_9",
                    "fact_digest": "dig_9",
                    "measured_at": "2026-12-15T08:00:00Z",
                    "freshness_state": "stale",
                    "kind": "matrix_grid",
                    "page": 2,
                    "page_size": 16,
                    "total_rows": 144,
                    "has_more": true,
                    "view": "{\"title\":\"Matrix\",\"fallback\":\"Rows 17-32 of 144\",\"sections\":[{\"items\":[{\"type\":\"text\",\"text\":\"ok\"}]}]}"
                  }
                }
                """.trimIndent(),
            ),
        )

        // Default read MUST NOT send presentation, page, or observation_id even if supplied.
        val defaultBoard = api.getDirectionOkrBoard(
            directionId = "dir_1",
            query = WorkspaceOkrBoardQuery(
                tenureId = "ten_1",
                presentation = false,
                page = 3,
                observationId = "obs_should_not_send",
            ),
            manager = "work",
        )
        val defaultReq = server.takeRequest()
        assertEquals("GET", defaultReq.method)
        assertEquals("work", defaultReq.getHeader("X-Persona-Manager"))
        val defaultUrl = requireNotNull(defaultReq.requestUrl)
        assertEquals("/api/v1/modules/task-workspace/okr/directions/dir_1", defaultUrl.encodedPath)
        assertEquals("ten_1", defaultUrl.queryParameter("tenure_id"))
        assertNull(defaultUrl.queryParameter("presentation"))
        assertNull(defaultUrl.queryParameter("page"))
        assertNull(defaultUrl.queryParameter("observation_id"))
        assertEquals("dir_1", defaultBoard.directionId)
        assertEquals(OkrCyclePhase.Tracking, defaultBoard.cycle?.cycle?.phase)
        assertEquals(OkrFreshnessState.Fresh, defaultBoard.metrics.single().series.single().freshnessState)
        assertEquals("obs_base_1", defaultBoard.metrics.single().series.single().baselineObservationId)
        assertEquals("obs_cur_2", defaultBoard.metrics.single().series.single().currentObservationId)
        assertEquals(0.8, defaultBoard.metrics.single().series.single().progressRatio ?: 0.0, 1e-6)
        assertNull(defaultBoard.presentation)

        // Opt-in presentation read forwards presentation=view, page, and pinned observation_id.
        val pagedBoard = api.getDirectionOkrBoard(
            directionId = "dir_1",
            query = WorkspaceOkrBoardQuery(
                tenureId = "ten_1",
                presentation = true,
                page = 2,
                observationId = "obs_9",
            ),
            manager = "work",
        )
        val pagedUrl = requireNotNull(server.takeRequest().requestUrl)
        assertEquals("view", pagedUrl.queryParameter("presentation"))
        assertEquals("2", pagedUrl.queryParameter("page"))
        assertEquals("obs_9", pagedUrl.queryParameter("observation_id"))
        val pv = requireNotNull(pagedBoard.presentation)
        assertEquals(OkrPresentationStatus.Active, pv.status)
        assertEquals(OkrPresentationKind.MatrixGrid, pv.kind)
        assertEquals(OkrFreshnessState.Stale, pv.freshnessState)
        assertEquals(4L, pv.layoutRevision)
        assertEquals(2, pv.page)
        assertEquals(16, pv.pageSize)
        assertEquals(144, pv.totalRows)
        assertTrue(pv.hasMore)
        assertEquals("Rows 17-32 of 144", TaskWorkspaceOkrProjection.extractFallback(pv.view))
    }

    @Test
    fun getDirectionOkrBoardDecodesDefensivelyAndMapsErrorOutcomes() = runTest {
        server.enqueue(
            MockResponse().setBody(
                """
                {
                  "direction_id": "dir_future",
                  "controls": {"ui_visible": true},
                  "metrics": [
                    {
                      "metric": {"id": "m1", "direction": "future_dir", "title": "Future"},
                      "series": [
                        {
                          "series": {"id": "s1", "role": "future_role"},
                          "measurement_trust": "future_trust",
                          "target_status": "future_target",
                          "budget_status": "future_budget",
                          "freshness_state": "future_fresh",
                          "collection_state": "future_collect"
                        }
                      ]
                    }
                  ],
                  "presentation": {"status": "unknown_future_status", "view": [1, 2, 3]}
                }
                """.trimIndent(),
            ),
        )
        val decoded = api.getDirectionOkrBoard("dir_future")
        assertNull("Unknown presentation status should decode safely to null", decoded.presentation)
        val series = decoded.metrics.single().series.single()
        assertEquals(OkrFreshnessState.Unknown, series.freshnessState)
        assertEquals(OkrTargetStatus.Unknown, series.targetStatus)
        assertEquals(OkrBudgetStatus.Unknown, series.budgetStatus)
        assertEquals(OkrCollectionState.Unknown, series.collectionState)

        server.enqueue(MockResponse().setResponseCode(404).setBody("""{"error":"not found"}"""))
        assertTrue(runWorkspaceCall { api.getDirectionOkrBoard("dir_1") } is TaskWorkspaceOutcome.Unavailable)

        server.enqueue(MockResponse().setResponseCode(501).setBody("""{"error":"not implemented"}"""))
        assertTrue(runWorkspaceCall { api.getDirectionOkrBoard("dir_1") } is TaskWorkspaceOutcome.Unavailable)

        server.enqueue(MockResponse().setResponseCode(503).setBody("""{"code":"storage_unavailable","error":"disabled"}"""))
        assertTrue(runWorkspaceCall { api.getDirectionOkrBoard("dir_1") } is TaskWorkspaceOutcome.Unavailable)

        server.enqueue(MockResponse().setResponseCode(503).setBody("""{"code":"assistant_offline","error":"offline"}"""))
        assertTrue(runWorkspaceCall { api.getDirectionOkrBoard("dir_1") } is TaskWorkspaceOutcome.Offline)

        server.enqueue(MockResponse().setResponseCode(409).setBody("""{"code":"conflict","error":"stale"}"""))
        assertTrue(runWorkspaceCall { api.getDirectionOkrBoard("dir_1") } is TaskWorkspaceOutcome.Conflict)

        server.enqueue(MockResponse().setResponseCode(500).setBody("""{"error":"boom"}"""))
        assertTrue(runWorkspaceCall { api.getDirectionOkrBoard("dir_1") } is TaskWorkspaceOutcome.Failed)
    }
}
