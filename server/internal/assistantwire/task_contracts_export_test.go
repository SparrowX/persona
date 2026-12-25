package assistantwire

// Test-only access to generated constructors lets the contract test also import the production projector.
var TaskContractDefinitions = map[string]map[string]func() any{
	"task-core": taskCoreDefs, "task-wait": taskWaitDefs, "task-external-run": taskExternalRunDefs, "todo-view": todoViewDefs,
}
