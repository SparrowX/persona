package persona.feature.settings

import androidx.annotation.StringRes
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.padding
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalResources
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.launch
import persona.core.designsystem.GroupPosition
import persona.core.designsystem.JGroupItem
import persona.core.designsystem.JNotice
import persona.core.designsystem.JRow
import persona.core.designsystem.JSwitch
import persona.core.designsystem.Status
import persona.core.designsystem.Tokens
import persona.core.designsystem.operationFeedback
import persona.core.domain.sort.AgentListDisplaySettings

@Composable
private fun AgentDisplaySwitchSetting(
    flow: Flow<Boolean?>, @StringRes title: Int, @StringRes subtitle: Int, subtitleLines: Int,
    @StringRes savingText: Int, tag: String, refresh: (suspend () -> Unit)? = null, onSave: suspend (Boolean) -> Unit,
) {
    val enabled by flow.collectAsState(null)
    val scope = rememberCoroutineScope()
    val res = LocalResources.current
    var saving by remember { mutableStateOf(false) }
    var pending by remember { mutableStateOf<Boolean?>(null) }
    var error by remember { mutableStateOf<String?>(null) }
    if (refresh != null) LaunchedEffect(flow) { refresh() }
    val current = enabled ?: return
    fun save(next: Boolean) {
        if (saving) return
        saving = true; pending = next; error = null
        scope.launch {
            try { onSave(next); pending = null }
            catch (cancelled: CancellationException) { throw cancelled }
            catch (failure: Exception) { error = operationFeedback(failure).text.resolve(res) }
            finally { saving = false }
        }
    }
    Column(Modifier.padding(top = Tokens.Space.l)) {
        JGroupItem(GroupPosition.Single) {
            JRow(
                stringResource(title), subtitle = stringResource(subtitle), subtitleLines = subtitleLines,
                onClick = { save(!current) }, chevron = false, role = Role.Switch, enabled = !saving,
                modifier = Modifier.testTag(tag), trailing = { JSwitch(current, null, enabled = !saving) },
            )
        }
        if (saving) SettingsCaption(stringResource(savingText), Modifier.padding(top = Tokens.Space.xs))
        error?.let { message ->
            JNotice(
                message, Modifier.padding(top = Tokens.Space.xs), status = Status.NeedsYou,
                actionLabel = stringResource(R.string.settings_herdr_tab_name_retry),
                onAction = { pending?.let(::save) },
            )
        }
    }
}

/** Settings › Agent › "Use the herdr tab name as the session name" (#13899). */
@Composable
internal fun AgentHerdrTabNameSetting(settings: AgentListDisplaySettings) = AgentDisplaySwitchSetting(
    settings.useHerdrTabName, R.string.settings_use_herdr_tab_name, R.string.settings_use_herdr_tab_name_hint, 3,
    R.string.settings_herdr_tab_name_saving, "settings-use-herdr-tab-name",
    refresh = { settings.refreshHerdrTabName() }, onSave = { settings.setUseHerdrTabName(it) },
)

/** Settings › Agent › "Show dispatched Agents only under their conversations" (#40686). */
@Composable
internal fun AgentHideDispatchedAgentsSetting(settings: AgentListDisplaySettings) = AgentDisplaySwitchSetting(
    settings.hideDispatchedAgents, R.string.settings_hide_dispatched_agents, R.string.settings_hide_dispatched_agents_hint, 4,
    R.string.settings_hide_dispatched_agents_saving, "settings-hide-dispatched-agents",
    onSave = { settings.setHideDispatchedAgents(it) },
)

/** Settings › Agent › "Quiet Agent-introduced sessions" (#19545). */
@Composable
internal fun AgentQuietIntroducedUnreadSetting(settings: AgentListDisplaySettings) = AgentDisplaySwitchSetting(
    settings.hideAgentIntroducedUnread, R.string.settings_hide_agent_introduced_unread, R.string.settings_hide_agent_introduced_unread_hint, 4,
    R.string.settings_hide_agent_introduced_unread_saving, "settings-hide-agent-introduced-unread",
    onSave = { settings.setHideAgentIntroducedUnread(it) },
)
