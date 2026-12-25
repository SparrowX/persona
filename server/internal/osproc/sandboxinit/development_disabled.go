//go:build !persona_dev_resources || !linux

package sandboxinit

import "io"

const DevelopmentResourcesBuilt = false

func RunDevelopmentExec([]string, io.Writer) int          { return 2 }
func runDevelopmentChild([]string, string, io.Writer) int { return 2 }
