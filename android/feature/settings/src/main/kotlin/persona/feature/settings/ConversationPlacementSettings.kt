package persona.feature.settings

import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.height
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.key
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.LiveRegionMode
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.clearAndSetSemantics
import androidx.compose.ui.semantics.liveRegion
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.semantics.stateDescription
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import kotlinx.coroutines.launch
import persona.core.contracts.UIPlacementAccess
import persona.core.contracts.UIPlacementBatchEdit
import persona.core.contracts.UIPlacementEdit
import persona.core.contracts.UIPlacementEditResult
import persona.core.contracts.UIPlacementEditor
import persona.core.contracts.UIPlacementEditorState
import persona.core.contracts.api.SidebarNavigationStore
import persona.core.contracts.generated.UIPlacementID
import persona.core.contracts.generated.UIPlacementVisibility
import persona.core.designsystem.GroupPosition
import persona.core.designsystem.JAction
import persona.core.designsystem.JActionSheet
import persona.core.designsystem.JGroupItem
import persona.core.designsystem.JIcon
import persona.core.designsystem.JIconButton
import persona.core.designsystem.JListPage
import persona.core.designsystem.JModelPill
import persona.core.designsystem.JNotice
import persona.core.designsystem.JRadio
import persona.core.designsystem.JRow
import persona.core.designsystem.JSectionHeader
import persona.core.designsystem.JToastHost
import persona.core.designsystem.LocalWindowLayout
import persona.core.designsystem.ModelPillContent
import persona.core.designsystem.ModelPillWidth
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Status
import persona.core.designsystem.Tokens
import persona.core.designsystem.icons.PersonaIcons
import persona.core.designsystem.rememberToastState
import persona.core.moduleapi.SecondaryPlacement
import persona.core.moduleapi.SecondaryPlacementRegion
import persona.core.moduleapi.secondaryPlacementSnapshot
import persona.core.moduleapi.UIPlacementEntryVariantTarget
import persona.core.moduleapi.UIPlacementFormFactor
import persona.core.moduleapi.UIPlacementRegion
import persona.core.moduleapi.UIPlacementVisibilityTarget
import persona.core.moduleapi.entryVariantTarget
import persona.core.moduleapi.moveBefore
import persona.core.moduleapi.restoreRegion
import persona.core.moduleapi.visibilityTarget
import persona.feature.chat.ChatActionPlacement
import persona.feature.chat.ComposerModelVariant
import persona.feature.chat.ComposerTool
import persona.feature.chat.ConversationHeaderAction
import persona.feature.chat.ConversationHeaderPlacement
import persona.feature.chat.LocalSavedPromptPlacements
import persona.feature.chat.LocalSavedPrompts
import persona.feature.chat.MessageFooterAction
import persona.feature.chat.SavedPromptPlacement
import persona.feature.chat.chatActionsSnapshot

@Composable
internal fun SettingsServices.hasInterfaceLayout() =
    uiPlacements != null || sidebarNavigation != null || LocalSavedPromptPlacements.current != null

@Composable
internal fun InterfaceLayoutSettingsPage(
    editor: UIPlacementEditor?,
    assistantName: String,
    sidebar: SidebarNavigationStore?,
    pages: List<SidebarOrganizerPage>,
    onBack: () -> Unit,
    onSidebar: () -> Unit,
) {
    val toast = rememberToastState()
    val visibility = sidebar?.let { store ->
        LaunchedEffect(store) { store.refresh() }
        val state by key(store) { store.state.collectAsStateWithLifecycle() }
        rememberSidebarVisibility(store, state, pages, toast)
    }
    val hasPrompts = LocalSavedPromptPlacements.current != null
    Box(Modifier.fillMaxSize()) {
        JListPage(title = stringResource(R.string.settings_layout_title), onBack = onBack) {
            if (editor != null || hasPrompts) {
                item("chat") { LayoutSectionHeading(R.string.settings_layout_chat) }
                if (editor != null) {
                    item("composer-tools-placement") { ComposerPlacementSettings(editor) }
                    item("conversation-header-placement") { ConversationHeaderPlacementSettings(editor, collapsible = true) }
                    item("message-footer-placement") { MessagePlacementSettings(editor) }
                }
                if (hasPrompts) item("saved-prompt-placement") { SavedPromptPlacementSettings(assistantName, collapsible = true) }
            }
            if (visibility != null) {
                item("sidebar") {
                    JSectionHeader(stringResource(R.string.settings_layout_sidebar))
                    if (visibility.editable) {
                        Text(stringResource(R.string.settings_sidebar_pages_synced_footer),
                            style = PersonaTheme.type.callout, color = PersonaTheme.palette.ink2)
                        Spacer(Modifier.height(Tokens.Space.s))
                    }
                    JGroupItem(GroupPosition.Single) {
                        JRow(stringResource(R.string.settings_sidebar_pages_title), titleLines = 2,
                            subtitle = stringResource(R.string.settings_sidebar_pages_detail), subtitleLines = Int.MAX_VALUE,
                            leadingIcon = PersonaIcons.sidebar, onClick = onSidebar)
                    }
                }
                hiddenSidebarEntries(visibility)
            }
            if (editor != null) {
                item("other") { LayoutSectionHeading(R.string.settings_layout_other) }
                secondaryPlacementGroups.forEach { group ->
                    item(key = group.title) { SecondaryPagePlacementSettings(editor, group) }
                }
            }
        }
        JToastHost(toast, Modifier.align(Alignment.TopCenter))
    }
}

@Composable
private fun LayoutSectionHeading(title: Int) {
    JSectionHeader(stringResource(title))
    Text(windowScope(placementForm()), style = PersonaTheme.type.callout, color = PersonaTheme.palette.ink2)
    Spacer(Modifier.height(Tokens.Space.s))
}

@Composable
private fun placementForm() =
    if (LocalWindowLayout.current.regular) UIPlacementFormFactor.Regular else UIPlacementFormFactor.Compact

@Composable
private fun windowScope(form: UIPlacementFormFactor) = stringResource(
    if (form == UIPlacementFormFactor.Regular) R.string.settings_layout_regular else R.string.settings_layout_compact,
)

@Composable
internal fun ConversationHeaderPlacementSettings(editor: UIPlacementEditor, collapsible: Boolean = false) {
    val state = key(editor) { editor.state.collectAsStateWithLifecycle().value }
    val form = placementForm()
    val layout = remember(state.snapshot, form) { ConversationHeaderPlacement(state.snapshot, form) }
    val rows = ConversationHeaderAction.entries.map { action ->
        PlacementRow(action.id, stringResource(action.label), layout.choice(action), layout.target(action))
    }
    key(form) {
        val overflow = stringResource(R.string.settings_layout_overflow)
        val scopeHint = if (collapsible) overflow else "${windowScope(form)}\n$overflow"
        PlacementSettingsSection(
            editor, state, stringResource(R.string.settings_layout_conversation_header), scopeHint, rows,
            collapsible = collapsible, restore = layout.restore(),
        )
    }
}

@Composable
internal fun SavedPromptPlacementSettings(assistantName: String, collapsible: Boolean = false) {
    val source = LocalSavedPromptPlacements.current ?: return
    val form = placementForm()
    val current = source.editor.state.collectAsStateWithLifecycle().value
    val state = if (current.assistant == source.assistant) current else UIPlacementEditorState(access = UIPlacementAccess.Loading)
    val snapshot = source.snapshot(state)
    val prompts = LocalSavedPrompts.current
    val layout = remember(snapshot, form, prompts) { SavedPromptPlacement(snapshot, form, prompts) }
    val rows = prompts.map { prompt ->
        PlacementRow(SavedPromptPlacement.id(prompt.id), prompt.name, layout.choice(prompt.id), layout.target(prompt.id))
    }
    val ownerHint = stringResource(R.string.settings_layout_prompt_hint, assistantName)
    key(source, form) {
        PlacementSettingsSection(source.editor, state.copy(snapshot = snapshot),
            stringResource(R.string.settings_layout_prompt_title), if (collapsible) ownerHint else "$ownerHint\n${windowScope(form)}", rows,
            privatePrompts = true, collapsible = collapsible, restore = layout.restore())
    }
}

@Composable
internal fun MessagePlacementSettings(editor: UIPlacementEditor, collapsible: Boolean = true) {
    ChatToolPlacementSettings(editor, MessageFooterAction.region, stringResource(R.string.settings_layout_message_actions), collapsible) { layout ->
        MessageFooterAction.entries.map { PlacementRow(it.id, stringResource(it.label), layout.choice(it)) }
    }
}

@Composable
internal fun ComposerPlacementSettings(editor: UIPlacementEditor, collapsible: Boolean = true) {
    ChatToolPlacementSettings(editor, ComposerTool.region, stringResource(R.string.settings_layout_composer_tools), collapsible) { layout ->
        ComposerTool.entries.map { PlacementRow(it.id, stringResource(it.label), layout.choice(it)) }
    }
}

@Composable
private fun ChatToolPlacementSettings(
    editor: UIPlacementEditor, region: UIPlacementRegion, title: String, collapsible: Boolean,
    actions: @Composable (ChatActionPlacement) -> List<PlacementRow>,
) {
    val state = key(editor) { editor.state.collectAsStateWithLifecycle().value }
    val form = placementForm()
    val preview = state.chatActionsSnapshot()
    val layout = remember(preview, form, region) { ChatActionPlacement(preview, form, region) }
    val rows = layout.order(actions(layout)) { it.id }.map { row ->
        val display = if (row.id == ComposerTool.Model.id) preview?.entryVariantTarget(region, form, row.id) else null
        row.copy(target = preview?.visibilityTarget(region, form, row.id), modelDisplay = display?.let { ModelDisplay(it, layout.modelVariant) })
    }
    key(form) {
        PlacementSettingsSection(
            editor, state, title, if (collapsible) null else windowScope(form), rows,
            pinLabel = R.string.settings_layout_toolbar, collapsible = collapsible, restore = preview?.restoreRegion(region, form),
            moveBefore = { id, before, order -> preview?.moveBefore(region, form, id, before, order) },
        )
    }
}

@Composable
internal fun SecondaryPagePlacementSettings(editor: UIPlacementEditor, group: SecondaryPlacementGroup) {
    val state = key(editor) { editor.state.collectAsStateWithLifecycle().value }
    val form = placementForm()
    val sections = group.sections
    val preview = state.secondaryPlacementSnapshot()
    val title = stringResource(group.title)
    if (sections.size > 1 && !PlacementDisclosure(title)) return
    if (sections.size > 1 && preview != null) {
        val resets = sections.flatMap { (surface, _) ->
            preview.restoreRegion(surface.region, form)?.patch(preview)?.operations.orEmpty()
        }
        if (resets.isNotEmpty()) key(form) {
            // The placement endpoint accepts at most 64 operations per revision.
            PlacementSettingsSection(editor, state, title, scopeHint = null, rows = emptyList(),
                groupReset = resets.chunked(64).map(::UIPlacementBatchEdit))
        }
    }
    for ((surface, label) in sections) key(form, surface) {
        val layout = remember(preview, form, surface) { SecondaryPlacement(preview, form, surface) }
        val region = surface.region
        val rows = layout.order(surface.actions).map { action ->
            PlacementRow(action.id, stringResource(action.layoutLabel), layout.choice(action),
                preview?.visibilityTarget(region, form, action.id))
        }
        PlacementSettingsSection(
            editor, state, stringResource(label), null, rows,
            pinLabel = R.string.settings_layout_show,
            moreLabel = R.string.settings_layout_move_to_more,
            collapsible = true,
            restore = preview?.restoreRegion(region, form),
            moveBefore = { id, before, order -> preview?.moveBefore(region, form, id, before, order) },
            sharedMenu = surface in ContextMenuRegions,
        )
    }
}

private val ContextMenuRegions = setOf(
    SecondaryPlacementRegion.AgentRow, SecondaryPlacementRegion.AgentWorktree,
    SecondaryPlacementRegion.FilePreview, SecondaryPlacementRegion.FileBrowser, SecondaryPlacementRegion.LinkPreview,
)

private data class PlacementRow(
    val id: UIPlacementID,
    val title: String,
    val choice: UIPlacementVisibility,
    val target: UIPlacementVisibilityTarget? = null,
    val modelDisplay: ModelDisplay? = null,
)

private data class ModelDisplay(val target: UIPlacementEntryVariantTarget, val current: ComposerModelVariant?)

private data class PlacementMoves(val up: (() -> Unit)?, val down: (() -> Unit)?)

@Composable
private fun PlacementSettingsSection(
    editor: UIPlacementEditor,
    state: UIPlacementEditorState,
    title: String,
    scopeHint: String?,
    rows: List<PlacementRow>,
    privatePrompts: Boolean = false,
    pinLabel: Int = R.string.settings_layout_pinned,
    moreLabel: Int = R.string.settings_layout_more,
    collapsible: Boolean = false,
    restore: UIPlacementEdit? = null,
    groupReset: List<UIPlacementEdit> = emptyList(),
    moveBefore: ((UIPlacementID, UIPlacementID, List<UIPlacementID>) -> UIPlacementEdit?)? = null,
    sharedMenu: Boolean = false,
) {
    if (collapsible && !PlacementDisclosure(title)) return
    val scope = rememberCoroutineScope()
    var editing by remember(editor) { mutableStateOf<UIPlacementID?>(null) }
    var saving by remember(editor) { mutableStateOf(false) }
    var result by remember(editor) { mutableStateOf<UIPlacementEditResult?>(null) }
    val preview = state.snapshot
    val ready = state.access == UIPlacementAccess.Ready && !saving
    val pinned = stringResource(if (privatePrompts) R.string.settings_layout_prompt_pinned else pinLabel)
    val more = stringResource(if (privatePrompts) R.string.settings_layout_prompt_more else moreLabel)
    val hidden = stringResource(R.string.settings_layout_hidden)
    val labels = mapOf(UIPlacementVisibility.Pinned to pinned, UIPlacementVisibility.More to more, UIPlacementVisibility.Hidden to hidden)
    val picked = rows.firstOrNull { it.id == editing }
    val target = picked?.target

    fun save(changes: List<UIPlacementEdit>) {
        if (!ready || saving || preview == null || changes.isEmpty()) return
        saving = true
        result = null
        scope.launch {
            try {
                var current = preview
                for (change in changes) {
                    val base = current ?: break
                    result = editor.edit(base, change)
                    if (result != UIPlacementEditResult.Saved) break
                    current = editor.state.value.snapshot?.takeIf { it.layout.owner == base.layout.owner }
                }
            } finally {
                saving = false
            }
        }
    }
    fun save(change: UIPlacementEdit?) = save(listOfNotNull(change))

    val movable = rows.filter { it.target != null && it.choice != UIPlacementVisibility.Hidden }
    fun moves(row: PlacementRow): PlacementMoves? {
        if (moveBefore == null || row !in movable) return null
        val peers = if (sharedMenu) movable else movable.filter { it.choice == row.choice }
        if (peers.size < 2) return null
        val order = peers.map { it.id }
        val index = order.indexOf(row.id)
        return PlacementMoves(
            up = order.getOrNull(index - 1)?.let { before -> { save(moveBefore(row.id, before, order)) } },
            down = order.getOrNull(index + 1)?.let { after -> { save(moveBefore(after, row.id, order)) } },
        )
    }

    Column {
        if (!collapsible && groupReset.isEmpty()) JSectionHeader(title)
        if (scopeHint != null) Text(scopeHint, style = PersonaTheme.type.callout, color = PersonaTheme.palette.ink2)
        val status = when {
            saving || state.access == UIPlacementAccess.Saving -> R.string.settings_layout_saving
            state.access == UIPlacementAccess.Loading -> R.string.settings_layout_loading
            state.access == UIPlacementAccess.Unsupported -> R.string.settings_layout_unsupported
            state.access == UIPlacementAccess.ReadOnly -> R.string.settings_layout_read_only
            state.access == UIPlacementAccess.Unavailable -> R.string.settings_layout_unavailable
            result == UIPlacementEditResult.Conflict -> R.string.settings_layout_conflict
            result == UIPlacementEditResult.Failed -> R.string.settings_layout_failed
            rows.isEmpty() && privatePrompts -> R.string.settings_layout_prompt_empty
            rows.isNotEmpty() && rows.all { it.target == null } -> R.string.settings_layout_unsupported
            else -> null
        }
        if (status != null) {
            Spacer(Modifier.height(Tokens.Space.s))
            val feedback = Modifier.semantics { liveRegion = LiveRegionMode.Polite }
            if (status == R.string.settings_layout_unavailable) {
                JNotice(stringResource(status), feedback, status = Status.Offline,
                    actionLabel = stringResource(R.string.settings_retry_read), onAction = editor::refresh)
            } else {
                Text(stringResource(status), feedback, style = PersonaTheme.type.callout, color = PersonaTheme.palette.ink2)
            }
        }
        if (rows.isNotEmpty()) Spacer(Modifier.height(Tokens.Space.s))
        val stacked = LocalDensity.current.fontScale >= 1.3f
        val groupSize = rows.size + if (restore != null || groupReset.isNotEmpty()) 1 else 0
        rows.forEachIndexed { index, row ->
            key(row.id) {
                JGroupItem(GroupPosition.of(index, groupSize)) {
                    val value = labels.getValue(row.choice)
                    val actions = moves(row)
                    val useSubtitle = stacked || actions != null
                    JRow(row.title, value = value.takeUnless { useSubtitle }, subtitle = value.takeIf { useSubtitle },
                        titleLines = Int.MAX_VALUE, enabled = ready && row.target != null, onClick = { editing = row.id },
                        trailing = actions?.let { { PlacementMoveButtons(row.title, it, ready) } })
                    row.modelDisplay?.let { ModelDisplayOptions(it, ready, ::save) }
                }
            }
        }
        if (restore != null || groupReset.isNotEmpty()) JGroupItem(GroupPosition.of(rows.size, groupSize)) {
            val resetLabel = if (groupReset.isEmpty()) stringResource(R.string.settings_layout_restore_section)
                else stringResource(R.string.settings_layout_restore_page, title)
            JRow(resetLabel, titleLines = 2, enabled = ready, chevron = false,
                onClick = { if (groupReset.isEmpty()) save(restore) else save(groupReset) })
        }
    }
    if (picked != null && target != null && ready) {
        val actions = moves(picked)
        JActionSheet(
            title = picked.title,
            onDismiss = { editing = null },
            multilineActions = true,
            actions = buildList {
                UIPlacementVisibility.ALL.forEach { choice ->
                    add(JAction(labels.getValue(choice), checked = picked.choice == choice,
                        enabled = picked.choice != choice || !target.hasOverride, onClick = { save(target.change(choice)) }))
                }
                actions?.up?.let {
                    add(JAction(stringResource(R.string.settings_layout_move_up), separatorBefore = true, onClick = it))
                }
                actions?.down?.let {
                    add(JAction(stringResource(R.string.settings_layout_move_down), separatorBefore = actions.up == null, onClick = it))
                }
                add(JAction(stringResource(R.string.settings_layout_restore),
                    enabled = target.hasOverride, separatorBefore = true, onClick = { save(target.change(null)) }))
            },
        )
    }
}

@Composable
private fun PlacementMoveButtons(title: String, moves: PlacementMoves, ready: Boolean) {
    Row {
        JIconButton(PersonaIcons.queueUp, stringResource(R.string.settings_sidebar_pages_move_up, title),
            onClick = { moves.up?.invoke() }, enabled = ready && moves.up != null, raised = false)
        JIconButton(PersonaIcons.down, stringResource(R.string.settings_sidebar_pages_move_down, title),
            onClick = { moves.down?.invoke() }, enabled = ready && moves.down != null, raised = false)
    }
}

@Composable
private fun ModelDisplayOptions(display: ModelDisplay, ready: Boolean, save: (UIPlacementEdit?) -> Unit) {
    val (target, current) = display
    val example = stringResource(R.string.settings_layout_model_example)
    val provider = stringResource(R.string.settings_layout_model_provider_example)
    for (variant in ComposerModelVariant.entries) {
        if (variant.id !in target.variants) continue
        val label = stringResource(when (variant) {
            ComposerModelVariant.Full -> R.string.settings_layout_model_full
            ComposerModelVariant.Compact -> R.string.settings_layout_model_compact
        })
        val selected = variant == (current ?: ComposerModelVariant.Full)
        val sample = when (variant) {
            ComposerModelVariant.Full -> stringResource(R.string.settings_layout_model_preview_full, example)
            ComposerModelVariant.Compact -> stringResource(R.string.settings_layout_model_preview_compact)
        }
        JRow(label, Modifier.semantics { stateDescription = sample }, titleLines = Int.MAX_VALUE, enabled = ready, role = Role.RadioButton,
            leading = { JRadio(selected, onClick = null) },
            trailing = {
                JModelPill(ModelPillContent(provider, example), label, onClick = null, modifier = Modifier.clearAndSetSemantics {},
                    width = variant.width(ModelPillWidth.AgentComposer))
            },
            onClick = { if (!selected || !target.hasOverride) save(target.change(variant.id)) })
    }
    if (target.hasOverride) {
        JRow(stringResource(R.string.settings_layout_model_restore), titleLines = Int.MAX_VALUE, enabled = ready,
            chevron = false, onClick = { save(target.change(null)) })
    }
}

@Composable
private fun PlacementDisclosure(title: String): Boolean {
    var open by rememberSaveable { mutableStateOf(false) }
    val description = stringResource(if (open) R.string.settings_src_quota_expanded else R.string.settings_src_quota_collapsed)
    JGroupItem(GroupPosition.Single) {
        JRow(title, Modifier.semantics { stateDescription = description }, titleLines = 2,
            onClick = { open = !open }, trailing = {
                JIcon(if (open) PersonaIcons.expand else PersonaIcons.disclosure, null, size = Tokens.Size.markS,
                    tint = PersonaTheme.palette.ink3, decorative = true)
            })
    }
    if (open) Spacer(Modifier.height(Tokens.Space.s))
    return open
}
