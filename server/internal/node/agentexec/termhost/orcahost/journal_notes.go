package orcahost

import (
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/orcart/journalwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// What happened in a chat beside its words and tool calls: background work that ended, and what Orca itself wrote into
// it. Of Orca's lines a chat shows the ones a person wants to know about, as one-line notices: the node words them in
// the catalog's Chinese (node-orca), which the hub puts in the reader's language (hub/transcripttext). The rest is
// Orca's bookkeeping and makes no item, so it does not part the agent's steps either.

func orcaNotice(key string, args i18n.Args) string {
	return i18n.T(i18n.Default, "node-orca."+key, args)
}

// orcaInterrupted is Orca's line for a turn the user stopped: nothing but its words tells it from Orca's other lines.
const orcaInterrupted = "Conversation interrupted"

// said writes a line that has only words: an interruption as transcripts say it, a warning or an error as Orca says it.
func (w *itemWriter) said(text, tone string) {
	switch text = strings.TrimSpace(text); {
	case text == orcaInterrupted:
		w.notice(transcript.InterruptedNotice)
	case text != "" && (tone == "warning" || tone == "error" || tone == "failure"):
		w.notice(text)
	}
}

// note writes a row that is no message, call or change.
func (w *itemWriter) note(body orcart.JournalBody) {
	switch body.Kind {
	case journalwire.KindStatus:
		w.status(body)
	case journalwire.KindSchedule:
		if a := body.Automation; a != nil {
			name := i18n.Args{"name": i18n.Verbatim(a.Name)}
			switch {
			case body.Change == "created":
				w.notice(orcaNotice("schedule_created", name))
			case body.Change == "updated" && a.Enabled:
				w.notice(orcaNotice("schedule_updated", name))
			case body.Change == "updated":
				w.notice(orcaNotice("schedule_paused", name))
			}
		}
	case journalwire.KindRunFailed:
		if run := body.Run; run != nil {
			w.notice(noticeWith("run_not_started", i18n.Args{"name": i18n.Verbatim(run.Automation.Name)}, "why", body.Reason))
		}
	case journalwire.KindItemNote:
		for _, e := range body.Entries {
			key := itemNotes[e.To]
			if e.Event == journalwire.ItemMade {
				key = "item_made"
			}
			if key != "" && (e.Event == journalwire.ItemMade || e.Event == journalwire.ItemStatus && e.From != e.To) {
				w.notice(orcaNotice(key, i18n.Args{"number": strconv.Itoa(e.Number), "title": i18n.Verbatim(firstLine(e.Title))}))
			}
		}
	case journalwire.KindAgent:
		name := orcaAgentName(body.Agent)
		if to := body.Worker; to != nil {
			name = firstOf(to.Name, orcaAgentName(to.Agent), name)
		}
		if name != "" {
			w.notice(noticeWith("work_given", i18n.Args{"name": i18n.Verbatim(name)}, "task", body.Task))
		}
	}
}

// itemNotes are the notices of a bot's item by the status it changed to. One Orca adds later has no words yet.
var itemNotes = map[string]string{"planned": "item_planned", "working": "item_working", "waiting": "item_waiting",
	"needs_you": "item_needs_you", "done": "item_done", "canceled": "item_canceled"}

// lostNotes stand where Orca could not show a part of the chat, or where the chat ended for a new one.
var lostNotes = map[string]string{journalwire.NoteTooLarge: "too_large", journalwire.NoteRepaired: "history_lost",
	journalwire.NoteNewHome: "moved_on"}

// noticeWith is the notice key, or key_<more> with the first line of what more there is to say.
func noticeWith(key string, args i18n.Args, more, text string) string {
	if text = firstLine(text); text != "" {
		key, args[more] = key+"_"+more, i18n.Verbatim(text)
	}
	return orcaNotice(key, args)
}

// orcaAgentName is what people call one of Orca's providers.
func orcaAgentName(id string) string {
	switch id {
	case "claude":
		return "Claude Code"
	case "codex":
		return "Codex"
	}
	return firstOf(orcaAgentNames[id], id)
}

// status writes one of Orca's status lines.
func (w *itemWriter) status(body orcart.JournalBody) {
	if f := body.Frame; f != nil && f.Event == journalwire.FramePlan {
		w.plan(f.Payload)
		return
	}
	switch body.Presentation {
	case journalwire.NoteCompaction:
		it := proto.Item{Role: "system", Kind: proto.KindNotice, Text: transcript.CompactedNotice, Compact: &proto.Compact{}}
		if c := body.Compaction; c != nil {
			it.Compact.PreTokens = c.TokensBefore
			if c.Idle {
				it.Compact.Trigger = "auto"
			}
		}
		w.add(it)
	case journalwire.NoteRunResult:
		if r := body.RunResult; r != nil {
			w.runResult(*r)
		}
	case journalwire.NoteMemory:
		w.notice(orcaNotice("memory_updated", nil))
	case journalwire.NoteAgentSwitch:
		if s := body.AgentSwitch; s != nil {
			from, to := orcaAgentName(s.FromAgent), orcaAgentName(s.ToAgent)
			if from == to {
				from, to = firstOf(s.FromModelLabel, s.FromModel), firstOf(s.ToModelLabel, s.ToModel)
			}
			if from != "" && to != "" {
				w.notice(orcaNotice("switched", i18n.Args{"from": i18n.Verbatim(from), "to": i18n.Verbatim(to)}))
			}
		}
	case journalwire.NoteBotRequest, journalwire.NoteSentRequest:
		for _, r := range []*journalwire.JournalRequest{body.BotRequest, body.SentRequest} {
			if r != nil && firstOf(r.ToBotName, r.Recipient) != "" {
				w.notice(noticeWith("asked", i18n.Args{"name": i18n.Verbatim(firstOf(r.ToBotName, r.Recipient))}, "about", r.Subject))
			}
		}
	case journalwire.NoteTooLarge, journalwire.NoteRepaired, journalwire.NoteNewHome:
		w.notice(orcaNotice(lostNotes[body.Presentation], nil))
	default:
		w.said(body.Text, body.Tone)
	}
}

// runResult writes what a scheduled task's run came to: the notice, which opens to the whole result.
func (w *itemWriter) runResult(r journalwire.JournalRunResult) {
	key, status := "run_failed", "failed"
	if r.Outcome == journalwire.RunFinished {
		key, status = "run_finished", "completed"
	}
	it := transcript.TaskNotice(proto.TaskNote{Kind: "task", Status: status, Title: r.AutomationName, Detail: strings.TrimSpace(r.Result)})
	it.Text = orcaNotice(key, i18n.Args{"name": i18n.Verbatim(r.AutomationName)})
	w.add(it)
}

// plan writes Codex's plan as the to-do list the other agents' chats have: a call and its result.
func (w *itemWriter) plan(payload journalwire.JournalText) {
	tool, in, ok := readTodos(inputOf(journalwire.CallInput(payload.Head)))
	if !ok {
		return
	}
	w.add(proto.Item{Role: "assistant", Kind: proto.KindToolUse, ToolName: tool, ToolUseID: w.row.ItemID, ToolInput: in.wire()})
	w.add(proto.Item{Role: "user", Kind: proto.KindToolResult, ToolUseID: w.row.ItemID,
		Outcome: &proto.ToolOutcome{Status: proto.OutcomeOK}, PlanSnapshot: todoPlan(in)})
}

// The states background work ends in, in a task note's words. Work still going, or only quiet, makes no item: a chat
// tells of background work once it is over, as a Claude Code transcript does. Orca also leaves a row "working" for good
// when the chat closed under the work.
var (
	taskEnds  = map[string]string{journalwire.TaskDone: "completed", journalwire.TaskBlocked: "failed", journalwire.TaskIdle: "stopped"}
	agentEnds = map[string]string{journalwire.AgentCompleted: "completed", journalwire.AgentFailed: "failed", journalwire.AgentStopped: "stopped"}
	taskKinds = map[journalwire.TaskKind]string{journalwire.TaskCommand: "shell", journalwire.TaskMonitor: "monitor",
		journalwire.TaskAgent: "agent", journalwire.TaskWorkflow: "workflow"}
)

// task writes background work that ended: a command, a watch or a workflow, or a subagent with its last words.
func (w *itemWriter) task(block orcart.JournalBlock) {
	if block.Type == journalwire.BlockSubagent {
		if status := agentEnds[block.State]; status != "" {
			w.add(transcript.TaskNotice(proto.TaskNote{Kind: "agent", Status: status, TaskID: string(block.Subagent),
				ToolUseID: string(block.StartedBy), Title: block.Label, Detail: strings.TrimSpace(block.LastMessage)}))
		}
		return
	}
	came := strings.TrimSpace(firstOf(block.Summary, block.Failure))
	n := proto.TaskNote{Kind: firstOf(taskKinds[block.TaskKind], "task"), Status: taskEnds[block.State], TaskID: string(block.TaskID),
		ToolUseID: string(block.StartedBy), OutputFile: block.OutputFile, Title: firstOf(block.Label, came)}
	switch {
	case n.Status == "":
		return
	case came == n.Title, claudeTaskLineRe.MatchString(came): // says no more than the note does
	case n.Kind == "shell":
		// The one place with what a background command printed: Antigravity's call had nothing yet when it returned.
		if m := exitedRe.FindStringSubmatch(came); m != nil {
			if code, err := strconv.Atoi(m[1]); err == nil {
				if n.ExitCode = &code; code != 0 {
					n.Status = "failed"
				}
			}
		}
		n.Detail = strings.TrimSpace(n.Title) + "\n\n" + came
	default:
		n.Detail = came
	}
	w.add(transcript.TaskNotice(n))
}

var (
	// exitedRe is Antigravity's line above what a command printed (as its own runtime's notices are read,
	// integrations/antigravity).
	exitedRe = lazyre.New(`(?m)^Command exited with code (-?\d+)`)
	// claudeTaskLineRe is Claude Code's line about a background task that ended: its description and how it went.
	claudeTaskLineRe = lazyre.New(`^(?:Background command|Monitor|Agent|Dynamic workflow) "`)
)
