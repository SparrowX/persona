package prompts

// RenderTaskOutOfBounds follows a task's acceptance criteria: what its brief forbids, one entry per line.
func RenderTaskOutOfBounds(bounds []string) string {
	return render("assistant/task_out_of_bounds", struct{ Bounds []string }{bounds})
}
