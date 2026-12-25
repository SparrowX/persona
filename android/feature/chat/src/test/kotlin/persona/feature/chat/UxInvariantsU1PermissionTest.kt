package persona.feature.chat

import java.io.File
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.boolean
import kotlinx.serialization.json.int
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.FeedItem
import persona.core.contracts.FeedResponse
import persona.core.contracts.JsonCodec
import persona.core.contracts.PlanTask
import persona.core.contracts.ServerEvent
import persona.core.contracts.TASK_PLAN_PERMISSION_PREVIEW_FEATURE
import persona.core.contracts.TaskPlan
import persona.core.contracts.Todo
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.HubCodedFailure
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.TasksApi
import persona.core.contracts.generated.PlanPermissionReview
import persona.core.contracts.generated.PlanUnverifiedCause
import persona.core.contracts.generated.TaskPermissionPreview
import persona.core.domain.tasks.CODE_EXECUTION_PERMISSION_CHANGED
import persona.core.domain.tasks.CODE_PERMISSION_PREVIEW_CHANGED
import persona.core.domain.tasks.TasksStore
import persona.core.domain.tasks.isPermissionPreviewChanged

/**
 * Wave 1 B4c (#40625) Android U1 coverage: "What you see is what you approve."
 *
 * Every committed minimized counterexample in spec/fixtures/counterexamples/ is replayed against Android's real
 * PlanPermissionController + TasksStore path. Android has no owner-confirmation state (unlike Web/Apple/HarmonyOS),
 * so the fixture's `confirm` step is recorded as a no-op and the test proves that the displayed preview snapshot is
 * sent verbatim, that a missing/stale/unconfirmable preview revision is refused fail-closed by the server contract,
 * and that the controller clears its edits/overrides and rechecks once after 409 permission_preview_changed without
 * auto-retrying the start.
 */
@OptIn(ExperimentalCoroutinesApi::class)
class UxInvariantsU1PermissionTest {
    private class CodedError(
        override val message: String,
        override val status: Int?,
        override val code: String?,
    ) : Exception(message), HubCodedFailure

    private val connection = object : HubConnection {
        override val state = MutableStateFlow<ConnectionState>(ConnectionState.Online)
        override val events = MutableSharedFlow<ServerEvent>()
        override fun reconnect() = Unit
        override fun send(message: JsonObject) = true
    }

    private fun repoRoot(): File {
        val configured = System.getProperty("persona.repo.root")?.takeIf(String::isNotBlank)?.let(::File)
        if (configured != null && configured.isDirectory) return configured
        return generateSequence(File("").absoluteFile) { it.parentFile }
            .firstOrNull { File(it, ".git").exists() && File(it, "android").isDirectory }
            ?: error("Cannot locate the repository root; set persona.repo.root")
    }

    private data class RowFixture(
        val requested: String = "",
        val effective: String = "",
        val source: String = "",
        val reason: String? = null,
        val unverifiedCause: String? = null,
        val ownerConfirmable: Boolean? = null,
        val revision: String = "",
        val allowedModes: List<String> = emptyList(),
        val machine: String = "",
        val workspace: String = "",
        val launcher: String = "",
        val host: String? = null,
        val agent: String = "",
    )

    private data class PreviewStep(
        val rows: List<RowFixture>,
        val readyCount: Int,
        val blockedCount: Int,
    )

    private data class FixtureStep(val kind: String, val preview: PreviewStep? = null, val index: Int? = null)

    private data class Counterexample(
        val id: String,
        val domain: String,
        val invariant: String,
        val outcome: String,
        val steps: List<FixtureStep>,
    )

    private fun row(json: JsonObject): RowFixture = RowFixture(
        requested = json["requested"]?.jsonPrimitive?.content.orEmpty(),
        effective = json["effective"]?.jsonPrimitive?.content.orEmpty(),
        source = json["source"]?.jsonPrimitive?.content.orEmpty(),
        reason = json["reason"]?.jsonPrimitive?.content,
        unverifiedCause = json["unverified_cause"]?.jsonPrimitive?.content,
        ownerConfirmable = json["owner_confirmable"]?.jsonPrimitive?.boolean,
        revision = json["revision"]?.jsonPrimitive?.content.orEmpty(),
        allowedModes = json["allowed_modes"]?.jsonArray?.map { it.jsonPrimitive.content }.orEmpty(),
        machine = json["machine"]?.jsonPrimitive?.content.orEmpty(),
        workspace = json["workspace"]?.jsonPrimitive?.content.orEmpty(),
        launcher = json["launcher"]?.jsonPrimitive?.content.orEmpty(),
        host = json["host"]?.jsonPrimitive?.content,
        agent = json["agent"]?.jsonPrimitive?.content.orEmpty(),
    )

    private fun preview(json: JsonObject): PreviewStep = PreviewStep(
        rows = json.getValue("rows").jsonArray.map { row(it.jsonObject) },
        readyCount = json.getValue("ready_count").jsonPrimitive.int,
        blockedCount = json.getValue("blocked_count").jsonPrimitive.int,
    )

    private fun loadCounterexamples(): List<Counterexample> {
        val directory = File(repoRoot(), "spec/fixtures/counterexamples")
        check(directory.isDirectory) { "Missing counterexample fixture directory ${directory.path}" }
        val files = directory.listFiles { file -> file.isFile && file.extension == "json" }!!.sortedBy { it.name }
        check(files.isNotEmpty()) { "No counterexample JSON fixtures in ${directory.path}" }
        return files.map { file ->
            val obj = JsonCodec.parseToJsonElement(file.readText()).jsonObject
            check(obj.getValue("schema_version").jsonPrimitive.int == 1) { "Unsupported fixture schema: ${file.name}" }
            val id = obj.getValue("fixture_id").jsonPrimitive.content
            check(id == file.nameWithoutExtension) { "fixture_id $id does not match ${file.name}" }
            val steps = obj.getValue("minimized_steps").jsonArray.map { stepElement ->
                val step = stepElement.jsonObject
                when (val kind = step.getValue("kind").jsonPrimitive.content) {
                    "preview", "server_refresh" -> FixtureStep(kind, preview = preview(step))
                    "confirm" -> FixtureStep(kind, index = step.getValue("index").jsonPrimitive.int)
                    "start" -> FixtureStep(kind)
                    else -> error("Unknown counterexample step kind $kind in ${file.name}")
                }
            }
            val expected = obj.getValue("expected").jsonObject
            Counterexample(
                id = id,
                domain = obj.getValue("domain").jsonPrimitive.content,
                invariant = obj.getValue("invariant").jsonPrimitive.content,
                outcome = expected.getValue("outcome").jsonPrimitive.content,
                steps = steps,
            )
        }
    }

    private fun previewOf(step: PreviewStep): PlanPermissionReview = PlanPermissionReview(
        permissions = step.rows.map { row ->
            TaskPermissionPreview(
                requested = row.requested,
                effective = row.effective,
                source = row.source,
                reason = row.reason,
                unverifiedCause = row.unverifiedCause?.let(PlanUnverifiedCause::of),
                ownerConfirmable = row.ownerConfirmable,
                revision = row.revision,
                allowedModes = row.allowedModes,
                machine = row.machine,
                workspace = row.workspace,
                launcher = row.launcher,
                host = row.host,
                agent = row.agent,
            )
        },
        readyCount = step.readyCount,
        blockedCount = step.blockedCount,
    )

    private fun planFor(review: PlanPermissionReview): TaskPlan = TaskPlan(
        id = "plan-counterexample",
        conversation = "conv-1",
        state = "open",
        tasks = review.permissions.mapIndexed { index, preview ->
            PlanTask(
                title = "Task ${index + 1}",
                machine = preview.machine,
                cwd = preview.workspace,
                launcher = preview.launcher,
                permission = preview.requested.takeIf(String::isNotBlank),
            )
        },
    )

    /**
     * Models the server's fail-closed permission-start contract: the submitted snapshot must equal the fresh preview
     * row for row (revision, cause and every target field), and no row may carry a missing/blank revision. A stale,
     * missing or unconfirmable row is refused with 409 permission_preview_changed.
     */
    private open class FailClosedPlanApi(
        initial: PlanPermissionReview,
        private val startGate: CompletableDeferred<Unit>? = null,
    ) : TasksApi {
        var fresh: PlanPermissionReview = initial
        val previewCalls = mutableListOf<PlanPermissionReview>()
        val submitted = mutableListOf<List<TaskPermissionPreview>>()
        var startCalls = 0
        var legacyStartCalls = 0
        var startReadyOnlyCalls = 0
        var lastEdits: List<PlanTask>? = null

        override val features = MutableStateFlow(setOf(TASK_PLAN_PERMISSION_PREVIEW_FEATURE))

        override suspend fun todos(): List<Todo> = emptyList()
        override suspend fun feed(conversation: String, since: String?): FeedResponse = FeedResponse()
        override suspend fun startPlan(id: String, remember: Boolean): TaskPlan {
            legacyStartCalls++
            error("Legacy start must not be used when plan permission preview is supported")
        }
        override suspend fun dismissPlan(id: String): TaskPlan = error("unused")
        override suspend fun retryTask(todoId: String): Todo = error("unused")
        override suspend fun removeTask(todoId: String) = Unit
        override suspend fun route(conversation: String, todoId: String, text: String): FeedItem = error("unused")
        override suspend fun today(conversation: String): FeedItem = error("unused")
        override suspend fun mainConversation(): String? = null
        override suspend fun inboxReply(itemId: String, text: String, card: String?) = Unit

        override suspend fun previewPlanPermissions(id: String, tasks: List<PlanTask>?): PlanPermissionReview {
            previewCalls += fresh
            return fresh
        }

        override suspend fun startPlanWithPermissions(
            id: String,
            remember: Boolean,
            tasks: List<PlanTask>?,
            permissions: List<TaskPermissionPreview>,
            startReadyOnly: Boolean,
        ): TaskPlan {
            startCalls++
            submitted += permissions
            lastEdits = tasks
            if (startReadyOnly) startReadyOnlyCalls++
            startGate?.await()
            val current = fresh.permissions
            val same = permissions.size == current.size && permissions.zip(current).all { (sent, server) ->
                sent == server && sent.revision.isNotBlank() && sent.ownerConfirmable != false
            }
            if (!same) throw CodedError("Permissions changed", 409, CODE_PERMISSION_PREVIEW_CHANGED)
            return TaskPlan(
                id = id,
                conversation = "conv-1",
                state = "started",
                tasks = current.mapIndexed { index, _ -> PlanTask(title = "Task ${index + 1}", todoId = "todo-$index") },
            )
        }
    }

    private fun hostFor(store: TasksStore, errors: MutableList<Throwable>): AssistantTaskHost = AssistantTaskHost(
        tasks = store,
        conversation = "conv-1",
        sessions = emptyList(),
        machineName = { it },
        onOpen = {},
        onError = { errors += it },
        say = {},
    )

    @Test fun allMinimizedU1CounterexamplesAreRefusedFailClosedWithOnePreviewRecheck() = runTest {
        val fixtures = loadCounterexamples()
        assertTrue("Expected at least the three committed U1 counterexamples, got ${fixtures.map { it.id }}", fixtures.size >= 3)
        val seenIds = mutableSetOf<String>()
        for (fixture in fixtures) {
            assertEquals(fixture.id, "plan-permissions", fixture.domain)
            assertEquals(fixture.id, "U1", fixture.invariant)
            assertEquals(fixture.id, "refused", fixture.outcome)
            assertTrue(fixture.id, seenIds.add(fixture.id))

            var displayed: PreviewStep? = null
            var fresh: PreviewStep? = null
            val initialPreview = fixture.steps.firstOrNull { it.kind == "preview" }?.preview
                ?: error("${fixture.id}: fixture has no initial preview step")
            val plan = planFor(previewOf(initialPreview))
            assertTrue("${fixture.id}: fixture preview must provide pending plan tasks", plan.tasks.isNotEmpty())
            val api = FailClosedPlanApi(PlanPermissionReview())
            val errors = mutableListOf<Throwable>()
            val store = TasksStore(api, connection, backgroundScope)
            val host = hostFor(store, errors)
            val controller = PlanPermissionController(plan, host)
            val confirmedIndices = mutableListOf<Int>()

            for (step in fixture.steps) {
                when (step.kind) {
                    "preview" -> {
                        val next = requireNotNull(step.preview)
                        displayed = next
                        api.fresh = previewOf(next)
                        controller.loadPreview()
                        assertEquals(fixture.id, previewOf(next), controller.review)
                        assertEquals(fixture.id, previewOf(next).permissions, controller.snapshotForStart())
                        assertFalse(fixture.id, controller.changedNotice)
                    }
                    "confirm" -> {
                        val index = requireNotNull(step.index)
                        confirmedIndices += index
                        assertEquals(fixture.id, requireNotNull(displayed).let(::previewOf).permissions, controller.snapshotForStart())
                        assertTrue("${fixture.id}: confirmed row is a pending task", controller.isTaskPending(index))
                        // Android exposes no owner-confirmation state on PlanPermissionController. Seed a one-time
                        // mode override on the pending row so the 409 recheck clearing assertions cannot pass
                        // vacuously: edits and overrides must be non-null before start and cleared only by recheck.
                        controller.selectMode(index, "default")
                        assertNotNull("${fixture.id}: confirm step seeds non-null edits", controller.edits)
                        assertEquals("${fixture.id}: confirm step seeds an override", "default", controller.overrideFor(index))
                        assertEquals("${fixture.id}: effective edits mirror seeded edits", controller.edits, controller.effectiveEdits())
                    }
                    "server_refresh" -> {
                        val next = requireNotNull(step.preview)
                        fresh = next
                        api.fresh = previewOf(next)
                        // The client still displays the earlier preview until the 409 triggers a recheck.
                        assertEquals(fixture.id, previewOf(requireNotNull(displayed)).permissions, controller.snapshotForStart())
                        assertEquals(fixture.id, previewOf(requireNotNull(displayed)), controller.review)
                        assertNotNull("${fixture.id}: edits persist until the 409 recheck", controller.edits)
                        for (index in confirmedIndices) {
                            assertEquals("${fixture.id}: override persists until the 409 recheck", "default", controller.overrideFor(index))
                        }
                    }
                    "start" -> {
                        val editsBeforeStart = controller.edits
                        assertNotNull("${fixture.id}: start must carry seeded edits", editsBeforeStart)
                        for (index in confirmedIndices) {
                            assertEquals("${fixture.id}: start must carry the seeded override", "default", controller.overrideFor(index))
                        }
                        val keyBeforeStart = controller.key
                        val previewCallsBeforeStart = api.previewCalls.size
                        val beforeStart = api.startCalls
                        controller.start(remember = false, startReadyOnly = false)
                        runCurrent()
                        assertEquals(fixture.id, beforeStart + 1, api.startCalls)
                        assertEquals(fixture.id, 1, api.submitted.size)
                        assertEquals(
                            "${fixture.id}: the displayed snapshot is submitted verbatim",
                            previewOf(requireNotNull(displayed)).permissions,
                            api.submitted.single(),
                        )
                        assertEquals("${fixture.id}: the seeded edits are sent to permission-start", editsBeforeStart, api.lastEdits)
                        assertTrue("${fixture.id}: stale start must not reach legacy /start", api.legacyStartCalls == 0)
                        assertTrue("${fixture.id}: 409 preview change is handled locally, not surfaced as an error", errors.isEmpty())
                        assertTrue("${fixture.id}: 409 shows the changed-permission notice", controller.changedNotice)
                        assertNull("${fixture.id}: recheck clears edits", controller.edits)
                        for (index in confirmedIndices) {
                            assertNull("${fixture.id}: recheck clears overrides", controller.overrideFor(index))
                        }
                        assertTrue("${fixture.id}: recheck bumps reload key", controller.key != keyBeforeStart)
                        assertEquals("${fixture.id}: recheck itself does not load the preview", previewCallsBeforeStart, api.previewCalls.size)
                        // No automatic retry: exactly one permission-start request.
                        runCurrent()
                        assertEquals(fixture.id, 1, api.startCalls)
                        // The Compose LaunchedEffect(controller.key) reloads after recheck() bumps reloadTick;
                        // UxInvariantsU1UiTest covers that UI trigger. Here an explicit loadPreview must fetch once.
                        val previewCallsBeforeLoad = api.previewCalls.size
                        controller.loadPreview()
                        assertEquals("${fixture.id}: loadPreview fetches the fresh preview once", previewCallsBeforeLoad + 1, api.previewCalls.size)
                        assertEquals(fixture.id, previewOf(requireNotNull(fresh)), controller.review)
                        assertEquals(
                            "${fixture.id}: after recheck the snapshot tracks the fresh preview",
                            previewOf(requireNotNull(fresh)).permissions,
                            controller.snapshotForStart(),
                        )
                        val freshRows = previewOf(requireNotNull(fresh)).permissions
                        assertTrue(
                            "${fixture.id}: the refreshed preview differs from the submitted one",
                            freshRows != previewOf(requireNotNull(displayed)).permissions,
                        )
                        // The wire serializer fails closed: a missing/blank revision is omitted or empty, never invented.
                        val encoded = JsonCodec.encodeToJsonElement(TaskPermissionPreview.serializer(), freshRows.single()).jsonObject
                        val encodedRevision = encoded["revision"]?.jsonPrimitive?.content.orEmpty()
                        assertEquals("${fixture.id}: wire revision", freshRows.single().revision, encodedRevision)
                        if (freshRows.single().revision.isBlank()) {
                            assertTrue("${fixture.id}: missing revision is not fabricated on the wire", encodedRevision.isBlank())
                        }
                        if (freshRows.single().ownerConfirmable == false) {
                            assertEquals("${fixture.id}: unconfirmable row", false, encoded["owner_confirmable"]?.jsonPrimitive?.boolean)
                        }
                        // A later explicit start after recheck must not send the cleared edits or overrides.
                        val startCallsBeforeRetry = api.startCalls
                        val submittedBeforeRetry = api.submitted.size
                        controller.start(remember = false, startReadyOnly = false)
                        runCurrent()
                        assertEquals("${fixture.id}: explicit re-start is a new request", startCallsBeforeRetry + 1, api.startCalls)
                        assertEquals("${fixture.id}: explicit re-start submits the fresh snapshot", submittedBeforeRetry + 1, api.submitted.size)
                        assertNull("${fixture.id}: explicit re-start after recheck sends no stale edits", api.lastEdits)
                    }
                    else -> error("Unexpected step ${step.kind}")
                }
            }
            assertNotNull("${fixture.id}: replay reached start", api.submitted.firstOrNull())
        }
        assertEquals(3, seenIds.size)
    }

    @Test fun missingRevisionAndUnconfirmableRowsDecodeAndSerializeFailClosed() {
        val fixtures = loadCounterexamples()
        val missing = fixtures.single { it.id == "u1-plan-permission-missing-revision-confirm" }
        val refresh = missing.steps.single { it.kind == "server_refresh" }.preview!!
        val decoded = previewOf(refresh).permissions.single()
        assertEquals("", decoded.revision)
        assertEquals(PlanUnverifiedCause.AgentUnknown, decoded.unverifiedCause)
        val encoded = JsonCodec.encodeToJsonElement(TaskPermissionPreview.serializer(), decoded).jsonObject
        assertTrue("missing revision must not serialize a non-empty revision", encoded["revision"]?.jsonPrimitive?.content.orEmpty().isBlank())

        val unconfirmable = fixtures.single { it.id == "u1-plan-permission-unconfirmable-row-confirm" }
        val offlineRow = unconfirmable.steps.single { it.kind == "server_refresh" }.preview!!.rows.single()
        assertEquals(false, offlineRow.ownerConfirmable)
        assertEquals("computer_offline", offlineRow.unverifiedCause)
        val offline = previewOf(PreviewStep(listOf(offlineRow), 0, 1)).permissions.single()
        assertEquals(false, offline.ownerConfirmable)
        assertEquals(PlanUnverifiedCause.ComputerOffline, offline.unverifiedCause)
        val offlineEncoded = JsonCodec.encodeToJsonElement(TaskPermissionPreview.serializer(), offline).jsonObject
        assertEquals(false, offlineEncoded["owner_confirmable"]?.jsonPrimitive?.boolean)
        assertEquals("computer_offline", offlineEncoded["unverified_cause"]?.jsonPrimitive?.content)
    }

    @Test fun previewChangedConflictIsDetectedOnlyForTheCoded409() {
        assertTrue(isPermissionPreviewChanged(CodedError("changed", 409, CODE_PERMISSION_PREVIEW_CHANGED)))
        assertFalse(isPermissionPreviewChanged(CodedError("exec", 409, CODE_EXECUTION_PERMISSION_CHANGED)))
        assertFalse(isPermissionPreviewChanged(CodedError("plain", 409, null)))
        assertFalse(isPermissionPreviewChanged(CodedError("server", 500, CODE_PERMISSION_PREVIEW_CHANGED)))
        assertFalse(isPermissionPreviewChanged(IllegalStateException("changed")))
    }

    @Test fun nonPreviewStartFailureIsSurfacedWithoutRecheckOrRetry() = runTest {
        val ready = PlanPermissionReview(
            permissions = listOf(TaskPermissionPreview(requested = "auto", effective = "auto", source = "agent", revision = "rev-1")),
            readyCount = 1,
            blockedCount = 0,
        )
        val errors = mutableListOf<Throwable>()
        val api = object : FailClosedPlanApi(ready) {
            override suspend fun startPlanWithPermissions(
                id: String,
                remember: Boolean,
                tasks: List<PlanTask>?,
                permissions: List<TaskPermissionPreview>,
                startReadyOnly: Boolean,
            ): TaskPlan {
                startCalls++
                throw CodedError("Execution permission changed", 409, CODE_EXECUTION_PERMISSION_CHANGED)
            }
        }
        val store = TasksStore(api, connection, backgroundScope)
        val plan = planFor(ready)
        val controller = PlanPermissionController(plan, hostFor(store, errors))
        controller.loadPreview()
        assertEquals(ready, controller.review)
        controller.start(remember = false, startReadyOnly = false)
        runCurrent()
        assertEquals(1, api.startCalls)
        assertEquals(1, errors.size)
        assertFalse(controller.changedNotice)
        assertEquals(1, api.previewCalls.size)
    }

    @Test fun aSingleStartDecisionIsNotReplayedByConcurrentTaps() = runTest {
        val ready = PlanPermissionReview(
            permissions = listOf(TaskPermissionPreview(requested = "auto", effective = "auto", source = "agent", revision = "rev-1")),
            readyCount = 1,
            blockedCount = 0,
        )
        val gate = CompletableDeferred<Unit>()
        val errors = mutableListOf<Throwable>()
        val api = FailClosedPlanApi(ready, startGate = gate)
        val store = TasksStore(api, connection, backgroundScope)
        val plan = planFor(ready)
        val controller = PlanPermissionController(plan, hostFor(store, errors))
        controller.loadPreview()
        controller.start(remember = false, startReadyOnly = false)
        controller.start(remember = false, startReadyOnly = false)
        runCurrent()
        assertEquals("two taps before completion record one decision", 1, api.startCalls)
        gate.complete(Unit)
        runCurrent()
        assertTrue(errors.isEmpty())
        assertEquals(1, api.startCalls)
        assertEquals(1, api.submitted.size)
        assertEquals("rev-1", api.submitted.single().single().revision)
    }
}
