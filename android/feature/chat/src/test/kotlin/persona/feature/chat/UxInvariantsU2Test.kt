package persona.feature.chat

import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import kotlinx.serialization.json.JsonObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.DialogOption
import persona.core.contracts.Interaction
import persona.core.contracts.InteractionEvent
import persona.core.contracts.Item
import persona.core.contracts.ItemsResponse
import persona.core.contracts.Machine
import persona.core.contracts.Resolution
import persona.core.contracts.ScreenDialog
import persona.core.contracts.ServerEvent
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.ChatTransport
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.ItemsQuery
import persona.core.contracts.api.ResolveOutcome
import persona.core.data.HubInteractionCenter
import persona.core.domain.tasks.indexPendingCards
import persona.core.domain.tasks.ownerPendingCards

/**
 * Wave 1 B4c (#40625) Android U2 coverage: "Native approval cards and terminal screen cards are mutually exclusive;
 * a settled card never resurrects."
 *
 * Drives the real HubInteractionCenter state machine and the real card-projection/classification helpers:
 * - a card settled here never comes back from a stale snapshot, a replay frame or a reconnect refresh;
 * - display mirrors and supervisor-held cards never enter owner-actionable aggregates;
 * - a terminal `screen` dialog carrying a command prompt is classified as the single native permission card, not
 *   also as a terminal skip card; a plain screen dialog is terminal-only; other kinds keep their own surface.
 */
@OptIn(ExperimentalCoroutinesApi::class)
class UxInvariantsU2Test {
    private val card = Interaction(
        id = "ix-u2-settled",
        machineId = "mac",
        sessionId = "s1",
        kind = "permission",
        createdAt = "2026-12-25T01:00:00Z",
    )

    private class Connection : HubConnection {
        override val state = MutableStateFlow<ConnectionState>(ConnectionState.Online)
        override val events = MutableSharedFlow<ServerEvent>()
        override fun reconnect() = Unit
        override fun send(message: JsonObject) = true
    }

    private class Transport(var pending: List<Interaction> = emptyList()) : ChatTransport {
        var resolveCalls = 0
        var interactionsCalls = 0
        var outcome = ResolveOutcome(status = "resolved", resolution = Resolution(allow = true))
        override suspend fun machines() = listOf(Machine("mac", online = true))
        override suspend fun sessions() = emptyList<Session>()
        override suspend fun items(session: SessionKey, query: ItemsQuery): ItemsResponse = error("unexpected items request")
        override suspend fun interactions(): List<Interaction> {
            interactionsCalls++
            return pending
        }
        override suspend fun resolve(id: String, resolution: Resolution) {
            resolveCalls++
        }
        override suspend fun resolveOutcome(id: String, resolution: Resolution): ResolveOutcome {
            resolveCalls++
            return outcome
        }
        override suspend fun image(session: SessionKey, itemId: String) = byteArrayOf()
        override suspend fun fullItem(session: SessionKey, itemId: String) = Item(itemId)
    }

    @Test fun aSettledCardNeverResurrectsFromStaleSnapshotsReplayFramesOrReconnectRefresh() = runTest {
        val connection = Connection()
        val transport = Transport(listOf(card))
        val center = HubInteractionCenter(transport, connection, backgroundScope)
        center.refresh()
        assertEquals(listOf(card), center.pending.value)

        val outcome = center.resolveOutcome(card.id, Resolution(allow = true))
        assertEquals("resolved", outcome.status)
        assertTrue("the answered card leaves the pending set", center.pending.value.isEmpty())

        // A stale list served before the hub caught up still lists the card: it must not come back.
        transport.pending = listOf(card)
        center.refresh()
        assertTrue("stale snapshot cannot resurrect a settled card", center.pending.value.isEmpty())

        // A reconnect that refetches (non-resumed socket) also cannot bring it back from the stale list.
        val callsBeforeReconnect = transport.interactionsCalls
        connection.state.value = ConnectionState.Connecting
        runCurrent()
        connection.state.value = ConnectionState.Online
        runCurrent()
        assertTrue(
            "reconnect triggers a real interactions refresh (before=$callsBeforeReconnect, after=${transport.interactionsCalls})",
            transport.interactionsCalls > callsBeforeReconnect,
        )
        assertTrue("reconnect refresh cannot resurrect a settled card", center.pending.value.isEmpty())

        // The snapshot after a resumed hello replays the same card as an interaction frame (#2767): still gone.
        connection.events.emit(InteractionEvent(card))
        runCurrent()
        assertTrue("replayed interaction frame cannot resurrect a settled card", center.pending.value.isEmpty())

        // A strictly later occurrence with the same id is a new request and may appear; an older replay may not.
        val replacement = card.copy(createdAt = "2026-12-25T01:00:01Z")
        connection.events.emit(InteractionEvent(replacement))
        runCurrent()
        assertEquals(listOf(replacement), center.pending.value)
        connection.events.emit(InteractionEvent(card))
        runCurrent()
        assertEquals(listOf(replacement), center.pending.value)
    }

    @Test fun displayMirrorAndSupervisorHeldCardsStayOffOwnerActionableSurfaces() {
        val original = Interaction("ix-original", "mac", "worker", kind = "permission", createdAt = "2026-12-25T01:00:00Z")
        val mirror = Interaction(
            id = "ix-mirror", machineId = "mac", sessionId = "main", kind = "permission",
            createdAt = "2026-12-25T01:00:00Z", mirrorOf = original.id,
        )
        val held = Interaction(
            id = "ix-held", machineId = "mac", sessionId = "worker", kind = "permission",
            createdAt = "2026-12-25T01:00:01Z", delegating = true,
        )
        val escalated = held.copy(id = "ix-escalated", delegating = false)
        val pending = listOf(original, mirror, held, escalated)

        // Aggregate owner-actionable surfaces count the authoritative request only.
        assertEquals(listOf(original, escalated), pending.ownerPendingCards())
        val indexed = indexPendingCards(pending)
        val indexedIds = indexed.values.flatten().map { it.id }
        assertFalse("display mirror is never indexed as an aggregate pending card", mirror.id in indexedIds)
        assertTrue("authoritative card is indexed", original.id in indexedIds)
        assertTrue("supervisor-held card is still known to the run state", held.id in indexedIds)

        // To Decide: supervisor-held cards never surface; a duplicate id appears once; own cards lead, then task cards.
        val own = Interaction("ix-own", "mac", "main", kind = "question", createdAt = "2026-12-25T01:00:02Z")
        val taskQuestion = Interaction("ix-task-q", "mac", "task-session", kind = "question", createdAt = "2026-12-25T01:00:00Z")
        val cards = toDecideCards(
            own = listOf(own, held, own),
            requests = listOf(taskQuestion, held, taskQuestion),
            taskKeys = setOf(SessionKey("mac", "task-session")),
            taskTitle = { "Example task" },
        )
        assertEquals(listOf("ix-own", "ix-task-q"), cards.map { it.id })
        assertEquals(listOf(false, true), cards.map { it.task })
        assertEquals("Example task", cards.last().title)
    }

    @Test fun terminalScreenCardAndNativePermissionCardAreMutuallyExclusive() {
        val commandDialog = ScreenDialog(
            question = "Do you want to proceed?",
            command = "rm -rf build",
            options = listOf(DialogOption("1", "Yes"), DialogOption("2", "No")),
        )
        val terminalScreen = Interaction("ix-screen", "mac", "s1", kind = "screen", dialog = ScreenDialog(question = "Pick one", options = listOf(DialogOption("1", "A"))))
        val commandScreen = Interaction("ix-command", "mac", "s1", kind = "screen", dialog = commandDialog)
        val permission = Interaction("ix-perm", "mac", "s1", kind = "permission", toolName = "Bash")
        val plan = Interaction("ix-plan", "mac", "s1", kind = "plan")
        val question = Interaction("ix-question", "mac", "s1", kind = "question")

        // A screen dialog with a command prompt is the native permission card (Allow/Deny), never a terminal skip card.
        assertEquals(ToDecideSkipReason.Permission, commandScreen.toDecideSkipReason())
        assertTrue("the command dialog exposes the native command ask", commandScreen.dialog?.commandAsk != null)
        // A plain screen dialog stays terminal-only; permission and plan keep their own native surfaces.
        assertEquals(ToDecideSkipReason.Terminal, terminalScreen.toDecideSkipReason())
        assertNull("a plain screen dialog is not promoted to a native permission card", terminalScreen.dialog?.commandAsk)
        assertEquals(ToDecideSkipReason.Permission, permission.toDecideSkipReason())
        assertEquals(ToDecideSkipReason.Plan, plan.toDecideSkipReason())
        assertNull(question.toDecideSkipReason())

        // The supervisor-held screen dialog is read-only and cannot be answered on either surface.
        val heldScreen = commandScreen.copy(id = "ix-held-screen", delegating = true)
        assertTrue(heldScreen.isSupervisorHeld)
        assertFalse(heldScreen in listOf(heldScreen).ownerPendingCards())
    }
}
