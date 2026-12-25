package herdr

import (
	"strings"
	"testing"
)

// piResume are the build's answers for a Pi whose session is resumed.
type piResume struct{ BuildDeps }

func (piResume) Bin() string                                  { return "/opt/persona/personad" }
func (piResume) RuntimeIDMatch(string) bool                   { return true }
func (piResume) WorkAgent(string) (string, string, bool)      { return "pi", "pi", true }
func (piResume) WithHerdrAgent(agent, command string) string  { return command }
func (piResume) PaneShell() string                            { return "/bin/bash" }
func (piResume) WorkAgentResume(_, command, id string) string { return command + " --session " + id }
func (piResume) WorkAgentCommand(launcher, program, _, _, _ string) string {
	if launcher != "pi" {
		return launcher + " --approve"
	}
	return program + " --approve"
}
func (piResume) VisitorCommand(session, command, _ string, _ func(string) string) string {
	return "as " + session + ": " + command
}
func (piResume) Home() string                      { return "/home/me" }
func (piResume) RestoreShells(string) []string     { return []string{"/bin/bash"} }
func (piResume) PSPane(...string) bool             { return false }
func (piResume) TakesAssign(...string) bool        { return true }
func (piResume) HerdrAgentName(kind string) string { return kind }
func (piResume) AgentCommand(command string, _ func(string) string, _ ...string) string {
	return command
}

// A visitor's Pi that herdr starts again in its pane runs behind the parent for what leaves it, as its first start did.
func TestAVisitorsPiIsResumedAsItWasStarted(t *testing.T) {
	const id = "01a10000-0000-7000-8000-0000000000e1"
	command := func(launch Launch) string {
		argv, ok := AgentResumeArgv(piResume{}, launch, id)
		if !ok {
			t.Fatal("it is not resumed")
		}
		return strings.Join(argv, " ")
	}
	if got := command(Launch{Agent: "pi", Launcher: "pi"}); strings.Contains(got, "as ") {
		t.Errorf("the owner's Pi: %s", got)
	}
	if got := command(Launch{Agent: "pi", Launcher: "pi", Visitor: true}); !strings.Contains(got, "as "+id+": pi --approve --session "+id) {
		t.Errorf("a visitor's Pi: %s", got)
	}
}
