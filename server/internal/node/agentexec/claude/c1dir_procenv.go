package claude

// IsLauncher reports whether a scanned process carries launcher evidence: an API endpoint, model,
// config directory, --settings path, disabled fast mode, or a Vertex provider. A plain claude run
// with none of those is not attributed to a Persona launcher. The node scan used to inline this
// boolean; the predicate now lives with the ProcEnv record.
func (e psProcEnv) IsLauncher() bool {
	return e.BaseURL != "" || e.Model != "" || e.ConfigDir != "" || e.Settings != "" ||
		e.FastUnavailable || e.Vertex
}
