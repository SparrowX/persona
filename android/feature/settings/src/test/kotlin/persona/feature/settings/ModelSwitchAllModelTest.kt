package persona.feature.settings

import kotlinx.coroutines.test.runTest
import org.junit.Assert.*
import org.junit.Test
import persona.core.contracts.api.ModelRestoreOutcome
import persona.core.contracts.generated.ModelOverrideUndoReceipt

class ModelSwitchAllModelTest {
    private fun model(hub: SwitchAllFakeHub): ModelSwitchAllModel {
        var revision = hub.revision
        return ModelSwitchAllModel(hub, { revision }, { revision = hub.catalog().overridesRevision ?: revision })
    }

    @Test fun previewThenApplySendTheSameChoiceWithEveryOptionOff() = runTest {
        val hub = SwitchAllFakeHub()
        val m = model(hub)
        m.loadSources()
        assertEquals(3, m.state.value.sources?.size)
        m.pickSource("launcher.claude")
        assertFalse(m.apply()) // nothing is written before a preview
        m.preview()
        assertNotNull(m.state.value.preview)
        assertTrue(m.state.value.canApply)
        assertTrue(m.apply())
        val (preview, apply) = hub.requests
        assertTrue(preview.dryRun)
        assertFalse(apply.dryRun)
        assertEquals("rev-1", apply.expectedRevision)
        assertEquals(false, apply.followDefaults)
        assertEquals(false, apply.includeOverrides)
        assertNull(apply.model)
        assertEquals(ModelOverrideUndoReceipt("receipt-1"), m.state.value.applied?.undoReceipt)
    }

    @Test fun aChangeToTheChoiceDropsThePreview() = runTest {
        val m = model(SwitchAllFakeHub())
        m.pickSource("launcher.claude")
        m.preview()
        m.choose { it.copy(followDefaults = true) }
        assertNull(m.state.value.preview)
        assertFalse(m.state.value.canApply)
    }

    // #30107 review, on the web: the hub checks the revision before a preview, so a stale one refused everything after.
    @Test fun aConflictReloadsTheCatalogAndTheNextPreviewUsesTheNewRevision() = runTest {
        val hub = SwitchAllFakeHub()
        val m = model(hub)
        m.pickSource("launcher.claude")
        hub.revision = "rev-2" // the models changed elsewhere
        m.preview()
        assertNull(m.state.value.preview)
        assertEquals(R.string.settings_switch_all_conflict, m.state.value.error?.id)
        assertTrue(hub.catalogReads > 0)
        m.preview()
        assertEquals("rev-2", hub.requests.last().expectedRevision)
        assertNotNull(m.state.value.preview)
        assertNull(m.state.value.error)
    }

    @Test fun undoRestoresWithTheReceipt() = runTest {
        val hub = SwitchAllFakeHub()
        val m = model(hub)
        m.pickSource("launcher.claude"); m.preview(); m.apply()
        m.undo()
        assertEquals(listOf(ModelOverrideUndoReceipt("receipt-1")), hub.restored)
        assertNull(m.state.value.applied)
        assertTrue(m.state.value.undone)
    }

    // #30107 review: a failed Undo is said where Undo is, and an expired or outdated receipt takes Undo away.
    @Test fun anExpiredOrOutdatedUndoIsSaidAndUndoGoes() = runTest {
        for ((outcome, text) in listOf(ModelRestoreOutcome.Expired to R.string.settings_switch_all_undo_expired,
            ModelRestoreOutcome.Conflict to R.string.settings_switch_all_undo_conflict)) {
            val hub = SwitchAllFakeHub().apply { restoreAnswer = outcome }
            val m = model(hub)
            m.pickSource("launcher.claude"); m.preview(); m.apply()
            m.undo()
            assertEquals(text, m.state.value.undoError?.id)
            assertNotNull(m.state.value.applied)
            assertNull(m.state.value.applied?.undoReceipt)
            m.undo() // nothing left to send
            assertEquals(1, hub.restored.size)
        }
    }
}
