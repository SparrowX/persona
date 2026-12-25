//go:build !windows

package nodeproto

func init() { Announced = append(Announced, ScheduledScript) }
