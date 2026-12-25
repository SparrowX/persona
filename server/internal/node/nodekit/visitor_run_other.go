//go:build !linux

package nodekit

import "io"

const keepsVisitors = false

func keptVisitor(int) (string, int) { return "", 0 }

// RunVisitor runs nothing here: VisitorRunPrefix gives no such command on this system.
func RunVisitor([]string, io.Writer) int { return 2 }
