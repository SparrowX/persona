package persona.feature.chat

import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.Injected
import persona.core.contracts.Item
import persona.core.contracts.ModelRefusal
import persona.core.domain.injectedOf
import persona.core.domain.isOwnMessage
import persona.core.domain.lines.ChatLine
import persona.core.domain.lines.LineItem
import persona.core.domain.lines.chatLines
import persona.core.domain.sourceOf
import persona.core.domain.tasks.AssistantConversation
import persona.core.domain.tasks.BackgroundFolding
import persona.core.domain.tasks.SupervisionActivity
import persona.core.domain.tasks.parseSupervisionPrompt

/**
 * Wave 1 B4c (#40625) Android U3 coverage: "Owner-visible text, refusals and supervision markers."
 *
 * Drives the real Android transcript/supervision projections:
 * - owner reply round stays visible when a supervision round is absorbed into it;
 * - a model refusal stays a system line and is never treated as an owner bubble;
 * - cross-locale Interrupted notices (en, zh-Hans, ja) map a supervision round to Stopped (`failed == true`), never
 *   Handled;
 * - PINNED PRE-EXISTING ANDROID DEFECT (U3, P2): when parseSupervisionPrompt refuses an older/malformed supervision
 *   frame, SupervisionActivityDetails (SupervisionActivity.kt:103-105) falls back to `messageModel(raw).plain`
 *   (ContentPresentation.kt:69-75), which keeps the literal `<persona-supervision ... />` marker line. Web
 *   `supervisionFallbackText` and Apple `SupervisionActivity.words` strip that marker; Android currently does not.
 *   Flip this pin when the follow-up production fix lands.
 */
class UxInvariantsU3Test {
    private fun lineItem(
        id: String,
        seq: Int,
        role: String = "assistant",
        kind: String = "text",
        text: String? = null,
        injected: Injected? = null,
        clientMsgId: String? = null,
        modelRefusal: ModelRefusal? = null,
        toolUseId: String? = null,
        toolName: String? = null,
        toolInput: kotlinx.serialization.json.JsonElement? = null,
    ) = LineItem(
        Item(
            id = id,
            seq = seq,
            role = role,
            kind = kind,
            text = text,
            injected = injected,
            clientMsgId = clientMsgId,
            modelRefusal = modelRefusal,
            toolUseId = toolUseId,
            toolName = toolName,
            toolInput = toolInput,
        ),
    )

    private fun supervisionRound(noticeText: String?): List<Item> = listOf(
        Item(
            id = "u1#0", seq = 1, role = "user", kind = "text", text = "Supervision check",
            injected = Injected(kind = "system", state = "supervise", line = "Supervision", level = "triage"),
        ),
        Item("a1#0", seq = 2, role = "assistant", kind = "text", text = "Partial reply before the interruption"),
        Item(
            id = "t1#0", seq = 3, role = "assistant", kind = "tool_use", toolUseId = "call-finish",
            toolName = "mcp__persona__supervision_finish",
            toolInput = buildJsonObject { put("visibility", "silent") },
        ),
        Item("r1#0", seq = 4, role = "user", kind = "tool_result", toolUseId = "call-finish", text = """{"visibility":"silent"}"""),
    ) + listOfNotNull(noticeText?.let { Item("n1#0", seq = 5, role = "system", kind = "notice", text = it) })

    private fun activityOf(items: List<Item>): SupervisionActivity {
        val lines = chatLines(items.map(::LineItem)).lines
        val projected = AssistantConversation.project(
            lines,
            items,
            folding = BackgroundFolding(rounds = true),
            collaborationRoles = true,
        )
        return projected.supervisionActivities.values.distinctBy { it.input.id }.singleOrNull()
            ?: error("Expected one supervision activity for $items, got ${projected.supervisionActivities}")
    }

    @Test fun crossLocaleInterruptedNoticesMapSupervisionRoundToStoppedNeverHandled() {
        // The hub's transcript notices in server/internal/i18n/locales/*/hub-transcript_text.json: en, zh-Hans, ja.
        // The CJK forms are written as Unicode escapes so this source stays ASCII-only.
        val interrupted = listOf("Interrupted", "\u5DF2\u4E2D\u65AD", "\u4E2D\u65AD\u3057\u307E\u3057\u305F")
        for (notice in interrupted) {
            val activity = activityOf(supervisionRound(notice))
            assertFalse("${notice}: a finished round is not live", activity.live)
            assertTrue("${notice}: Interrupted must map to Stopped (failed), never Handled", activity.failed)
            assertTrue("${notice}: an interrupted round stays fail-visible, not silently folded away", activity.promoted)
        }
        // A normal finished round without an interrupt notice stays Handled (failed == false), so the assertion is not vacuous.
        val done = activityOf(supervisionRound(null))
        assertFalse("a quiet completed round is Handled, not Stopped", done.failed)
    }

    @Test fun ownerReplyRoundStaysVisibleWhenASupervisionRoundIsAbsorbedIntoIt() {
        val items = listOf(
            Item("u1#0", seq = 1, role = "user", kind = "text", text = "Please check the release", clientMsgId = "c1"),
            Item(
                id = "s1#0", seq = 2, role = "user", kind = "text", text = "Supervision check",
                injected = Injected(kind = "system", state = "supervise", line = "Supervision", level = "triage"),
            ),
            Item("a1#0", seq = 3, role = "assistant", kind = "text", text = "Release is ready."),
        )
        val lines = chatLines(items.map(::LineItem)).lines
        val projected = AssistantConversation.project(
            lines,
            items,
            folding = BackgroundFolding(rounds = true),
            supervisingConversation = true,
            collaborationRoles = true,
        )
        val foregroundIds = projected.foreground.flatMap { line ->
            when (line) {
                is ChatLine.Row -> listOfNotNull(line.row.item?.id)
                else -> listOf(line.id)
            }
        }
        assertTrue("owner input remains visible: $foregroundIds", "u1#0" in foregroundIds)
        assertTrue("owner reply round remains visible: $foregroundIds", "a1#0" in foregroundIds)
        assertFalse("owner reply is not swallowed into the background record", projected.background.any { it.id == "a1#0" || it.id == "w-a1#0" })
    }

    @Test fun policyRefusalStaysASystemLineAndNeverBecomesAnOwnerBubble() {
        val refusal = Item(
            id = "r1#0", seq = 2, role = "system", kind = "notice", text = "The model refused this request.",
            modelRefusal = ModelRefusal("model_refusal_fallback", "primary-model", "fallback-model", scope = "session", text = "refused"),
        )
        assertFalse("a policy refusal is never an owner bubble", isOwnMessage(refusal))
        assertNull("a system refusal carries no user message source", sourceOf(refusal))
        val items = listOf(
            Item("u1#0", seq = 1, role = "user", kind = "text", text = "Go"),
            refusal,
            Item("a1#0", seq = 3, role = "assistant", kind = "text", text = "Done."),
        )
        val lines = chatLines(items.map(::LineItem)).lines
        val projected = AssistantConversation.project(
            lines,
            items,
            folding = BackgroundFolding(rounds = true),
            collaborationRoles = true,
        )
        val row = projected.foreground.filterIsInstance<ChatLine.Row>().firstOrNull { it.row.item?.id == "r1#0" }
        assertNotNull("the refusal notice stays visible in the foreground", row)
        assertEquals("r1#0", row!!.row.item?.id)
        assertTrue("the refusal row is not an owner input", row.row.item?.item?.role == "system")
    }

    @Test fun supervisionFallbackBodyKeepsRawMarkerPin() {
        val raw = "Supervision from an older hub\n<persona-supervision level=\"triage\" />\nCheck the fictional task."
        assertNull("an older frame is not parsed as the structured supervision prompt", parseSupervisionPrompt(raw))
        val item = Item(
            "s1#0", 1, role = "user", kind = "text", text = raw,
            injected = Injected(kind = "system", state = "supervise", line = "Supervision", level = "triage"),
        )
        val injected = injectedOf(item)
        assertTrue("the older frame is still recognized as supervision", injected?.kind == "system" && injected.state == "supervise")
        // PIN: SupervisionActivityDetails renders messageModel(raw).plain as the fallback body; it keeps the marker.
        // SupervisionActivity.kt:103-105 builds the fallback from message.plain (ContentPresentation.kt:69-75).
        val fallback = messageModel(raw).plain
        assertTrue("PIN: raw supervision marker currently leaks into the fallback body: $fallback", "<persona-supervision" in fallback)
        assertTrue("PIN: the fallback body still shows the owner-relevant words", "Check the fictional task." in fallback)
    }

    @Test fun structuredSupervisionPromptStillStripsRoundMarkersFromSections() {
        val raw = listOf(
            "\uD83D\uDCCB \u7763\u529E\uFF1A\u4F60\u6D3E\u51FA\u53BB\u7684\u4EFB\u52A1\u6709 1 \u4E2A\u8981\u4F60\u5904\u7406",
            "\uFF08\u8FD9\u662F Persona \u7684\u7763\u529E\u6D88\u606F\uFF0C\u4E0D\u662F\u7528\u6237\u53D1\u7684\u3002\uFF09",
            "<persona-supervision level=\"triage\" />",
            "<persona-supervision-round />",
            "1. \u4EFB\u52A1\u300CExample\u300D\uFF08todo_1\uFF0Csignal=check\uFF09\uFF1Aprogress",
            "   \u5B83\u8BF4\uFF1A",
            "   <persona-supervision-round />",
            "   owner words",
        ).joinToString("\n")
        val parsed = requireNotNull(parseSupervisionPrompt(raw))
        assertEquals(1, parsed.size)
        val report = parsed.single().sections.single { it.kind == persona.core.domain.tasks.SupervisionTask.SectionKind.Report }
        assertFalse("round marker is stripped from section text", "<persona-supervision" in report.text)
        assertTrue(report.text.contains("owner words"))
    }
}
