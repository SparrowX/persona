package sandbox

import "github.com/nwverse/persona/server/internal/osproc/sandboxinit"

const DefaultOOMScoreAdj = sandboxinit.DefaultOOMScoreAdj
const MaxOOMScoreAdj = sandboxinit.MaxOOMScoreAdj

var ErrOOMUnsupported = sandboxinit.ErrOOMUnsupported

func ClampOOMScoreAdj(score int) int       { return sandboxinit.ClampOOMScoreAdj(score) }
func ApplySelfOOMScoreAdj(score int) error { return sandboxinit.ApplySelfOOMScoreAdj(score) }
