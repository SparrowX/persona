package persona.feature.settings

import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.update
import persona.core.contracts.api.ModelConfiguration
import persona.core.contracts.api.ModelRestoreOutcome
import persona.core.contracts.api.ModelSwitchAllOutcome
import persona.core.contracts.generated.ModelSwitchAllRequest
import persona.core.contracts.generated.ModelSwitchAllResult
import persona.core.contracts.generated.ModelSwitchSource
import persona.core.designsystem.failureReasonText

/**
 * Switch all models (docs/assistant/model-config.md "Switch all models"): the choice, the hub's preview, the switch and
 * its Undo. The hub plans and writes everything; this only gathers the choice and keeps what the hub answered.
 *
 * [revision] is the catalog's overrides_revision as it is now and [reload] reads the catalog again. The hub checks the
 * revision before a preview too, so a 409 reloads the catalog for the new one and asks for a new preview (#30107 review).
 */
internal class ModelSwitchAllModel(
    private val api: ModelConfiguration,
    private val revision: () -> String?,
    private val reload: suspend () -> Unit,
) {
    private val mutable = MutableStateFlow(ModelSwitchAllState())
    val state = mutable.asStateFlow()

    suspend fun loadSources() {
        if (state.value.sources != null) return
        try {
            val sources = api.switchSources().sources
            mutable.update { it.copy(sources = sources, error = null) }
        } catch (cancelled: CancellationException) { throw cancelled }
        catch (error: Exception) { mutable.update { it.copy(error = ResText.of(R.string.settings_src_read_failed, failureReasonText(error))) } }
    }

    /** A change to the choice: the preview no longer answers it. */
    fun choose(change: (ModelSwitchAllChoice) -> ModelSwitchAllChoice) =
        mutable.update { it.copy(choice = change(it.choice), preview = null, error = null) }

    fun pickSource(provider: String) = choose { it.copy(provider = provider, model = "", effort = "") }
    fun pickModel(model: String) = choose { it.copy(model = model, effort = "") }
    fun pickEffort(effort: String) = choose { it.copy(effort = effort) }

    suspend fun preview() { val _ = send(dryRun = true) }

    /** True when the switch was written. */
    suspend fun apply(): Boolean = send(dryRun = false)

    private suspend fun send(dryRun: Boolean): Boolean {
        val now = state.value
        val rev = revision()
        if (now.busy != null || now.choice.provider.isBlank() || rev.isNullOrBlank() || (!dryRun && now.preview == null)) return false
        mutable.update { it.copy(busy = if (dryRun) ModelSwitchAllBusy.Preview else ModelSwitchAllBusy.Apply, error = null, undoError = null) }
        return try {
            when (val outcome = api.switchAll(now.choice.request(dryRun, rev))) {
                is ModelSwitchAllOutcome.Done ->
                    if (dryRun) { mutable.update { it.copy(preview = outcome.result) }; false }
                    else {
                        mutable.update { it.copy(preview = null, applied = outcome.result, undone = false, busy = null) }
                        reload()
                        true
                    }
                ModelSwitchAllOutcome.Conflict -> {
                    mutable.update { it.copy(preview = null, error = ResText.of(R.string.settings_switch_all_conflict)) }
                    reload()
                    false
                }
            }
        } catch (cancelled: CancellationException) { throw cancelled }
        catch (error: Exception) { mutable.update { it.copy(error = ResText.of(R.string.settings_src_read_failed, failureReasonText(error))) }; false }
        finally { mutable.update { it.copy(busy = null) } }
    }

    /** Undo with the switch's receipt. A failure is said where Undo is; an expired or outdated receipt takes Undo away. */
    suspend fun undo() {
        val receipt = state.value.applied?.undoReceipt ?: return
        if (state.value.busy != null) return
        mutable.update { it.copy(busy = ModelSwitchAllBusy.Undo, undoError = null) }
        try {
            when (api.restoreOverrides(receipt)) {
                ModelRestoreOutcome.Restored -> {
                    mutable.update { it.copy(applied = null, undone = true) }
                    reload()
                }
                ModelRestoreOutcome.Expired -> mutable.update {
                    it.copy(applied = it.applied?.copy(undoReceipt = null), undoError = ResText.of(R.string.settings_switch_all_undo_expired))
                }
                ModelRestoreOutcome.Conflict -> {
                    mutable.update {
                        it.copy(applied = it.applied?.copy(undoReceipt = null), undoError = ResText.of(R.string.settings_switch_all_undo_conflict))
                    }
                    reload()
                }
            }
        } catch (cancelled: CancellationException) { throw cancelled }
        catch (error: Exception) { mutable.update { it.copy(undoError = ResText.of(R.string.settings_src_read_failed, failureReasonText(error))) } }
        finally { mutable.update { it.copy(busy = null) } }
    }
}

internal enum class ModelSwitchAllBusy { Preview, Apply, Undo }

/** What the person chose; every option is off until they turn it on. */
internal data class ModelSwitchAllChoice(
    val provider: String = "",
    val model: String = "",
    val effort: String = "",
    val includeOverrides: Boolean = false,
    val includeTiers: Boolean = false,
    val clearRoutines: Boolean = false,
    val followDefaults: Boolean = false,
) {
    fun request(dryRun: Boolean, revision: String) = ModelSwitchAllRequest(
        provider = provider, model = model.ifBlank { null }, effort = effort.ifBlank { null },
        includeOverrides = includeOverrides, includeTiers = includeTiers, followDefaults = followDefaults,
        clearRoutineOverrides = clearRoutines, dryRun = dryRun, expectedRevision = revision,
    )
}

internal data class ModelSwitchAllState(
    val sources: List<ModelSwitchSource>? = null,
    val choice: ModelSwitchAllChoice = ModelSwitchAllChoice(),
    val preview: ModelSwitchAllResult? = null,
    val applied: ModelSwitchAllResult? = null,
    val undone: Boolean = false,
    val busy: ModelSwitchAllBusy? = null,
    /** Said on the switch page. */
    val error: ResText? = null,
    /** Said on the banner, where Undo is. */
    val undoError: ResText? = null,
) {
    val source: ModelSwitchSource? get() = sources?.firstOrNull { it.provider == choice.provider }
    val efforts: List<String> get() = source?.models?.firstOrNull { it.id == choice.model }?.efforts.orEmpty()
    val canApply: Boolean get() = busy == null && preview != null && (preview.changes.isNotEmpty() || preview.conversations.isNotEmpty())
}
