package persona.feature.settings

import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.lazy.LazyListScope
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.pluralStringResource
import androidx.compose.ui.res.stringResource
import kotlinx.coroutines.launch
import persona.core.contracts.generated.ModelSwitchBinding
import persona.core.contracts.generated.ModelSwitchSourceGroup
import persona.core.contracts.generated.ModelSwitchSourceHealth
import persona.core.designsystem.*

/**
 * The entry on Model configuration: one row under the defaults, and after a switch what it did with Undo. A failed
 * Undo is said here, where Undo is (#30107 review).
 */
internal fun LazyListScope.switchAllEntry(state: ModelSwitchAllState, onOpen: () -> Unit, onUndo: () -> Unit) {
    item("switch-all") {
        JGroupItem(GroupPosition.Single, Modifier.padding(top = Tokens.Space.s)) {
            JRow(stringResource(R.string.settings_switch_all_open), Modifier.testTag("switch-all-open"),
                subtitle = stringResource(R.string.settings_switch_all_hint), onClick = onOpen)
        }
    }
    val applied = state.applied
    when {
        applied != null -> item("switch-all-done") {
            JNotice(pluralStringResource(R.plurals.settings_switch_all_done, applied.changes.size, applied.changes.size),
                Modifier.padding(top = Tokens.Space.s).testTag("switch-all-done"), status = Status.Idle,
                actionLabel = applied.undoReceipt?.let { stringResource(R.string.settings_switch_all_undo) },
                onAction = applied.undoReceipt?.let { { onUndo() } }, inlineAction = true)
        }
        state.undone -> item("switch-all-undone") {
            JNotice(stringResource(R.string.settings_switch_all_undone), Modifier.padding(top = Tokens.Space.s), status = Status.Idle)
        }
    }
    state.undoError?.let { error ->
        item("switch-all-undo-error") {
            JNotice(error.text(), Modifier.padding(top = Tokens.Space.xs).testTag("switch-all-undo-error"), status = Status.Error)
        }
    }
}

/** The switch itself: choose, preview, apply. Nothing is written before a preview. */
@Composable
internal fun ModelSwitchAllPage(model: ModelSwitchAllModel, onBack: () -> Unit) {
    val state by model.state.collectAsState()
    val scope = rememberCoroutineScope()
    LaunchedEffect(model) { model.loadSources() }
    val choice = state.choice
    val sourceDefault = stringResource(R.string.settings_switch_all_source_default)
    val keepEffort = stringResource(R.string.settings_switch_all_keep_effort)
    JListPage(title = stringResource(R.string.settings_switch_all_title), onBack = onBack) {
        item("intro") { JNotice(stringResource(R.string.settings_switch_all_intro), Modifier.padding(top = Tokens.Space.s)) }
        val sources = state.sources
        if (sources == null && state.error == null) item("loading") { JLoading() }
        if (sources != null) {
            listOf(ModelSwitchSourceGroup.Launcher, ModelSwitchSourceGroup.Managed, ModelSwitchSourceGroup.API).forEach { group ->
                val list = sources.filter { it.group == group }
                if (list.isEmpty()) return@forEach
                item("group-${group.raw}") { JSectionHeader(stringResource(groupTitle(group))) }
                list.forEachIndexed { index, source ->
                    item("source-${source.provider}") {
                        val down = source.health == ModelSwitchSourceHealth.Down
                        val note = source.healthNote ?: healthText(source.health)?.let { stringResource(it) }
                        JGroupItem(GroupPosition.of(index, list.size)) {
                            JRow(source.name, Modifier.testTag("switch-all-source-${source.provider}"), subtitle = note,
                                enabled = !down, chevron = false,
                                trailing = { JRadio(source.provider == choice.provider, null, enabled = !down) },
                                onClick = { model.pickSource(source.provider) })
                        }
                    }
                }
            }
            state.source?.let { source ->
                item("model-header") { JSectionHeader(stringResource(R.string.settings_switch_all_model)) }
                val models = listOf("" to sourceDefault) +
                    source.models.map { it.id to (it.name ?: it.id) }
                models.forEachIndexed { index, (id, name) ->
                    item("model-$id") {
                        JGroupItem(GroupPosition.of(index, models.size)) {
                            JRow(name, chevron = false,
                                trailing = { JRadio(id == choice.model, null) }, onClick = { model.pickModel(id) })
                        }
                    }
                }
                val efforts = listOf("" to keepEffort) + state.efforts.map { it to it }
                item("effort-header") { JSectionHeader(stringResource(R.string.settings_switch_all_effort)) }
                efforts.forEachIndexed { index, (id, name) ->
                    item("effort-$id") {
                        JGroupItem(GroupPosition.of(index, efforts.size)) {
                            JRow(name, chevron = false,
                                trailing = { JRadio(id == choice.effort, null) }, onClick = { model.pickEffort(id) })
                        }
                    }
                }
            }
        }
        item("options-header") { JSectionHeader(stringResource(R.string.settings_switch_all_options)) }
        val options = listOf(
            Triple(R.string.settings_switch_all_include_overrides, choice.includeOverrides) { on: Boolean -> model.choose { it.copy(includeOverrides = on) } },
            Triple(R.string.settings_switch_all_include_tiers, choice.includeTiers) { on: Boolean -> model.choose { it.copy(includeTiers = on) } },
            Triple(R.string.settings_switch_all_clear_routines, choice.clearRoutines) { on: Boolean -> model.choose { it.copy(clearRoutines = on) } },
            Triple(R.string.settings_switch_all_follow, choice.followDefaults) { on: Boolean -> model.choose { it.copy(followDefaults = on) } },
        )
        options.forEachIndexed { index, (title, on, set) ->
            item("option-$title") {
                JGroupItem(GroupPosition.of(index, options.size)) {
                    JSwitchRow(stringResource(title), on, set, Modifier.testTag("switch-all-option-$index"), titleLines = 2,
                        subtitle = if (title == R.string.settings_switch_all_follow) stringResource(R.string.settings_switch_all_follow_hint) else null)
                }
            }
        }
        state.error?.let { error ->
            item("error") {
                JNotice(error.text(), Modifier.padding(top = Tokens.Space.m).testTag("switch-all-error"), status = Status.NeedsYou)
            }
        }
        state.preview?.let { preview ->
            item("preview-header") {
                JSectionHeader(if (preview.changes.isEmpty()) stringResource(R.string.settings_switch_all_nothing)
                    else pluralStringResource(R.plurals.settings_switch_all_changes, preview.changes.size, preview.changes.size))
            }
            preview.changes.forEachIndexed { index, change ->
                item("change-${change.kind.raw}-${change.id}") {
                    JGroupItem(GroupPosition.of(index, preview.changes.size)) {
                        JRow(change.name, subtitle = "${bindingText(change.before)} → ${bindingText(change.after)}", subtitleLines = 3)
                    }
                }
            }
            if (preview.conversations.isNotEmpty()) item("conversations") {
                JNotice(pluralStringResource(R.plurals.settings_switch_all_conversations, preview.conversations.size, preview.conversations.size),
                    Modifier.padding(top = Tokens.Space.s))
            }
            if (preview.skipped.isNotEmpty()) {
                item("skipped-header") {
                    JSectionHeader(pluralStringResource(R.plurals.settings_switch_all_skipped, preview.skipped.size, preview.skipped.size))
                }
                preview.skipped.forEachIndexed { index, skip ->
                    item("skip-${skip.kind.raw}-${skip.id}") {
                        JGroupItem(GroupPosition.of(index, preview.skipped.size)) { JRow(skip.name, subtitle = skip.reason, subtitleLines = 3) }
                    }
                }
            }
        }
        item("actions") {
            Row(Modifier.fillMaxWidth().padding(vertical = Tokens.Space.m), horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s, androidx.compose.ui.Alignment.End)) {
                JButton(stringResource(R.string.settings_switch_all_preview), { scope.launch { model.preview() } },
                    Modifier.testTag("switch-all-preview"), kind = JButtonKind.Secondary, size = JButtonSize.Small,
                    enabled = choice.provider.isNotBlank() && state.busy == null, loading = state.busy == ModelSwitchAllBusy.Preview)
                JButton(stringResource(R.string.settings_switch_all_apply, state.preview?.changes?.size ?: 0), { scope.launch { if (model.apply()) onBack() } },
                    Modifier.testTag("switch-all-apply"), size = JButtonSize.Small,
                    enabled = state.canApply, loading = state.busy == ModelSwitchAllBusy.Apply)
            }
        }
    }
}

@Composable
private fun bindingText(binding: ModelSwitchBinding): String =
    listOfNotNull(binding.providerName ?: binding.provider, binding.model ?: stringResource(R.string.settings_switch_all_source_default),
        binding.effort).filter(String::isNotBlank).joinToString(" · ")

private fun groupTitle(group: ModelSwitchSourceGroup): Int = when (group) {
    ModelSwitchSourceGroup.Managed -> R.string.settings_switch_all_group_managed
    ModelSwitchSourceGroup.API -> R.string.settings_switch_all_group_api
    else -> R.string.settings_switch_all_group_launcher
}

private fun healthText(health: ModelSwitchSourceHealth): Int? = when (health) {
    ModelSwitchSourceHealth.Limited -> R.string.settings_switch_all_health_limited
    ModelSwitchSourceHealth.Down -> R.string.settings_switch_all_health_down
    ModelSwitchSourceHealth.UnknownValue -> R.string.settings_switch_all_health_unknown
    else -> null
}
