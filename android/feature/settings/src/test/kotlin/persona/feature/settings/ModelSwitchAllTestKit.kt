package persona.feature.settings

import persona.core.contracts.api.*
import persona.core.contracts.generated.*

/** A hub for Switch all models tests: the catalog's revision, and answers the test chooses. */
internal class SwitchAllFakeHub(var revision: String = "rev-1") : ModelConfiguration {
    val requests = mutableListOf<ModelSwitchAllRequest>()
    val restored = mutableListOf<ModelOverrideUndoReceipt>()
    var catalogReads = 0
    var switchAnswer: (ModelSwitchAllRequest) -> ModelSwitchAllOutcome = { request ->
        if (request.expectedRevision != revision) ModelSwitchAllOutcome.Conflict
        else ModelSwitchAllOutcome.Done(switchResult(request.dryRun))
    }
    var restoreAnswer: ModelRestoreOutcome = ModelRestoreOutcome.Restored

    override suspend fun catalog(): ModelCatalog {
        catalogReads++
        return ModelCatalog(listOf(ModelPurpose("assistant", "Persona chat default", effective = ModelBinding(model = "api-model"))),
            overridesRevision = revision, switchAll = true)
    }
    override suspend fun purpose(id: String): ModelPurposeDetail = throw ModelPurposeNotFound(id)
    override suspend fun save(purpose: ModelPurpose, draft: ModelConfigurationDraft) = ModelPurposeSave.Conflict
    override suspend fun providerModels(provider: String, refresh: Boolean, machine: String?): ProviderModels? = null
    override suspend fun switchSources() = switchSourcesFixture
    override suspend fun switchAll(request: ModelSwitchAllRequest): ModelSwitchAllOutcome {
        requests += request
        return switchAnswer(request)
    }
    override suspend fun restoreOverrides(receipt: ModelOverrideUndoReceipt): ModelRestoreOutcome {
        restored += receipt
        return restoreAnswer
    }
}

internal val switchSourcesFixture = ModelSwitchSources(listOf(
    ModelSwitchSource("launcher.claude", "Claude Code", ModelSwitchSourceGroup.Launcher, agent = "claude",
        health = ModelSwitchSourceHealth.Ok, defaultModel = "claude-default",
        models = listOf(ModelSwitchSourceModel("claude-default", "Claude default", efforts = listOf("low", "medium", "high")))),
    ModelSwitchSource("launcher.codex", "Codex", ModelSwitchSourceGroup.Launcher, agent = "codex",
        health = ModelSwitchSourceHealth.Limited, healthNote = "Quota 12% left", models = listOf(ModelSwitchSourceModel("codex-model"))),
    ModelSwitchSource("api.fixture", "Fixture API", ModelSwitchSourceGroup.API, health = ModelSwitchSourceHealth.Down,
        models = listOf(ModelSwitchSourceModel("api-model"))),
))

internal fun switchResult(dryRun: Boolean) = ModelSwitchAllResult(
    dryRun = dryRun, applied = !dryRun, revision = "rev-after",
    target = ModelSwitchBinding("launcher.claude", "Claude Code"),
    changes = listOf(
        ModelSwitchChange(ModelSwitchTargetKind.Default, "assistant", "Persona chat default",
            ModelSwitchBinding("api.fixture", "Fixture API", "api-model"), ModelSwitchBinding("launcher.claude", "Claude Code", "claude-default")),
        ModelSwitchChange(ModelSwitchTargetKind.Default, "agent.new", "Coding and execution Agent default",
            ModelSwitchBinding("launcher.codex", "Codex", "codex-model", "xhigh"), ModelSwitchBinding("launcher.claude", "Claude Code", "claude-default", "high")),
    ),
    skipped = listOf(ModelSwitchSkipped(ModelSwitchTargetKind.Default, "kb", "Lightweight background processing default",
        ModelSwitchSkipCode.AlreadyMatches, "Already uses this model.")),
    conversations = emptyList(),
    undoReceipt = if (dryRun) null else ModelOverrideUndoReceipt("receipt-1"),
)

