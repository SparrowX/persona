package persona.feature.chat

import android.content.res.Resources
import androidx.compose.foundation.layout.padding
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.Stable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberUpdatedState
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.launch
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.SessionsRepository
import persona.core.designsystem.InlineTone
import persona.core.designsystem.JInlineStatus
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Tokens
import persona.core.designsystem.resolve
import persona.core.domain.sort.StoppedAgentResumeCoordinator
import persona.core.domain.sort.StoppedAgentResumeException
import persona.core.domain.sort.StoppedResumeFailureKind
import persona.core.domain.sort.isStoppedAgent

/**
 * Optimistic local overlay after a stopped Agent resumes transparently on send (#40706), holding the live
 * session until the authoritative row moves past [base].
 */
internal data class ReconciledResume(
    val key: SessionKey,
    val base: Session,
    val resumed: Session,
) {
    fun matchesBase(session: Session): Boolean =
        session.key == key &&
            session.isStoppedAgent &&
            session.rev == base.rev &&
            session.updatedAt == base.updatedAt &&
            session.status == base.status

    fun over(session: Session): Session =
        if (matchesBase(session)) mergedResumedSession(session, resumed) else session
}

/**
 * Merges a minimal start/resume receipt onto the stopped row so title, model, mode, and queue state
 * (`undelivered`, `queued`/`queuedRelayed`, `withdrawnQueuedIds`) stay intact before authoritative list refresh.
 */
internal fun mergedResumedSession(base: Session, resumed: Session): Session {
    val queuedSource = if (resumed.queued != null) resumed else base
    return resumed.copy(
        machineId = resumed.machineId.ifBlank { base.machineId },
        sessionId = resumed.sessionId.ifBlank { base.sessionId },
        title = resumed.title.ifBlank { base.title },
        cwd = resumed.cwd.ifBlank { base.cwd },
        agent = resumed.agent ?: base.agent,
        launcher = resumed.launcher ?: base.launcher,
        model = resumed.model ?: base.model,
        requestedModel = resumed.requestedModel ?: base.requestedModel,
        effort = resumed.effort ?: base.effort,
        permissionMode = resumed.permissionMode ?: base.permissionMode,
        paneId = resumed.paneId ?: base.paneId,
        tabId = resumed.tabId ?: base.tabId,
        workspaceId = resumed.workspaceId ?: base.workspaceId,
        spaceId = resumed.spaceId ?: base.spaceId,
        spaceName = resumed.spaceName ?: base.spaceName,
        slotName = resumed.slotName ?: base.slotName,
        queued = queuedSource.queued,
        queuedRelayed = queuedSource.queuedRelayed,
        withdrawnQueuedIds = resumed.withdrawnQueuedIds ?: base.withdrawnQueuedIds,
        undelivered = resumed.undelivered?.takeIf { it.isNotEmpty() } ?: base.undelivered,
        status = resumed.status.takeUnless { it == "unknown" || it == "offline" || it == "interrupted" } ?: "idle",
        capabilities = resumed.capabilities?.let { caps ->
            if (caps.send) caps else caps.copy(read = true, send = true)
        } ?: base.capabilities?.copy(read = true, send = true),
    )
}

@Stable
internal class ChatStoppedResumeBridge(
    val resume: suspend (Session) -> Session,
)

@Composable
internal fun ChatStoppedResumeBridgeState(
    key: SessionKey,
    chrome: ChatChromeBindings,
    sessions: SessionsRepository,
    rawSession: Session?,
    onReconcileResumed: (base: Session, resumed: Session) -> Unit,
    refreshDetail: suspend () -> Unit,
    scope: CoroutineScope,
): ChatStoppedResumeBridge {
    val latestRaw by rememberUpdatedState(rawSession)
    val latestRefresh by rememberUpdatedState(refreshDetail)
    val latestReconcile by rememberUpdatedState(onReconcileResumed)
    val latestWorktrees by rememberUpdatedState(chrome.worktrees)
    val coordinator = remember(key, chrome.stoppedResume) {
        chrome.stoppedResume ?: StoppedAgentResumeCoordinator(creation = { latestWorktrees?.invoke() })
    }
    return remember(key, coordinator, sessions, scope) {
        ChatStoppedResumeBridge { target ->
            val resumed = coordinator.resume(target)
            val base = latestRaw ?: target
            val live = mergedResumedSession(base, resumed)
            if (live.key == key) {
                latestReconcile(base, resumed)
            }
            sessions.adopt(live)
            scope.launch {
                try { sessions.refresh() } catch (cancelled: CancellationException) { throw cancelled } catch (_: Exception) { }
                try { latestRefresh() } catch (cancelled: CancellationException) { throw cancelled } catch (_: Exception) { }
            }
            live
        }
    }
}

/** Resolves a [StoppedAgentResumeException] into clear user-facing copy while preserving the composer draft. */
internal fun stoppedResumeErrorMessage(error: StoppedAgentResumeException, resources: Resources): String =
    when (error.kind) {
        StoppedResumeFailureKind.Rejected -> error.hubMessage?.resolve(resources)?.takeIf(String::isNotBlank)
            ?: resources.getString(R.string.chat_stopped_resume_failed)
        StoppedResumeFailureKind.Unavailable -> resources.getString(R.string.chat_stopped_resume_unavailable)
        StoppedResumeFailureKind.Pending -> resources.getString(R.string.chat_stopped_resume_pending)
        StoppedResumeFailureKind.Uncertain -> resources.getString(R.string.chat_stopped_resume_uncertain)
    }

/**
 * Quiet status line above the standard composer for a stopped resumable Agent (#40706): surfaces background
 * resume progress, preserves failure copy above the retained draft, and stays non-intrusive at rest.
 */
@Composable
internal fun ChatStoppedResumeStatus(
    stoppedAutoResume: Boolean,
    resuming: Boolean,
    error: String?,
    modifier: Modifier = Modifier,
) {
    when {
        !error.isNullOrBlank() -> JInlineStatus(
            error,
            modifier
                .padding(horizontal = Tokens.Space.m, vertical = Tokens.Space.xs)
                .testTag("chat-stopped-resume-error"),
            tone = InlineTone.Failed,
        )
        resuming -> JInlineStatus(
            stringResource(R.string.chat_stopped_resuming),
            modifier
                .padding(horizontal = Tokens.Space.m, vertical = Tokens.Space.xs)
                .testTag("chat-stopped-resuming"),
            tone = InlineTone.Busy,
        )
        stoppedAutoResume -> Text(
            stringResource(R.string.chat_stopped_auto_resume_hint),
            modifier
                .padding(horizontal = Tokens.Space.m, vertical = Tokens.Space.xs)
                .testTag("chat-stopped-auto-resume-hint"),
            style = PersonaTheme.type.micro,
            color = PersonaTheme.palette.ink3,
        )
    }
}
