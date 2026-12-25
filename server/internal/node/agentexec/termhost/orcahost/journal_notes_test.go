package orcahost

import (
	"fmt"
	"maps"
	"reflect"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/orcart/orcarttest"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

func system(blocks ...any) body { return body{"kind": "message", "role": "system", "blocks": blocks} }

func status(presentation string, more body) body {
	b := body{"kind": "status", "text": "Orca's own words", "presentation": presentation}
	for k, v := range more {
		b[k] = v
	}
	return b
}

// Background work shows as a Claude Code transcript shows it: a note once it is over, with how it went. Work under way
// makes none.
func TestChatBackgroundWork(t *testing.T) {
	task := func(kind, state, label string, more body) body {
		b := body{"type": "background-task", "taskId": "t1", "kind": kind, "state": state, "label": label, "parentToolUseId": "c1"}
		for k, v := range more {
			b[k] = v
		}
		return b
	}
	zero, two := 0, 2
	for _, c := range []struct {
		name  string
		block body
		text  string
		want  proto.TaskNote
	}{
		{"a command that printed", task("command", "done", "npm test", body{"summary": "Cwd: /w/app\nCommand exited with code 0\n\nCommand output:\n12 passed"}),
			"后台命令完成 · npm test", proto.TaskNote{Kind: "shell", Status: "completed", Title: "npm test", TaskID: "t1", ToolUseID: "c1", ExitCode: &zero,
				Detail: "npm test\n\nCwd: /w/app\nCommand exited with code 0\n\nCommand output:\n12 passed"}},
		{"one that failed", task("command", "blocked", "make\ninstall", body{"error": "Command exited with code 2\n\nCommand output:\nno rule"}),
			"后台命令失败（退出码 2） · make", proto.TaskNote{Kind: "shell", Status: "failed", Title: "make", TaskID: "t1", ToolUseID: "c1", ExitCode: &two,
				Detail: "make\ninstall\n\nCommand exited with code 2\n\nCommand output:\nno rule"}},
		{"Claude Code's, which only says how it went", task("command", "done", "Run the tests", body{"summary": `Background command "Run the tests" completed (exit code 0)`, "outputFile": "/tmp/t1.output"}),
			"后台命令完成 · Run the tests", proto.TaskNote{Kind: "shell", Status: "completed", Title: "Run the tests", TaskID: "t1", ToolUseID: "c1", OutputFile: "/tmp/t1.output"}},
		{"a watch", task("monitor", "idle", "Watch CI", nil),
			"Monitor 已停止 · Watch CI", proto.TaskNote{Kind: "monitor", Status: "stopped", Title: "Watch CI", TaskID: "t1", ToolUseID: "c1"}},
		{"a workflow", task("workflow", "done", "audit", body{"summary": "3 findings"}),
			"后台 workflow 完成 · audit", proto.TaskNote{Kind: "workflow", Status: "completed", Title: "audit", TaskID: "t1", ToolUseID: "c1", Detail: "3 findings"}},
		{"a kind Orca does not know, without a name", task("unknown", "done", "", body{"summary": "The timer fired"}),
			"The timer fired", proto.TaskNote{Kind: "task", Status: "completed", Title: "The timer fired", TaskID: "t1", ToolUseID: "c1"}},
		{"a subagent", body{"type": "subagent", "id": "a1", "label": "Review the diff", "agentType": "reviewer", "state": "completed", "lastMessage": "Two problems."},
			"子 Agent 完成 · Review the diff", proto.TaskNote{Kind: "agent", Status: "completed", Title: "Review the diff", TaskID: "a1", Detail: "Two problems."}},
	} {
		items := chatOf(t, system(body{"type": "text", "text": "Orca's own line about it"}, c.block))
		if len(items) != 1 || items[0].Kind != proto.KindNotice || items[0].Role != "system" || items[0].Text != c.text || !reflect.DeepEqual(*items[0].Task, c.want) {
			t.Errorf("%s: %+v\n note %+v\n want %q %+v", c.name, items, items[0].Task, c.text, c.want)
		}
	}
	for _, block := range []body{task("command", "working", "npm test", nil), task("command", "waiting", "npm test", nil), task("command", "unverifiable", "npm test", nil),
		{"type": "subagent", "id": "a1", "label": "Review", "state": "working"}, {"type": "subagent", "id": "a1", "label": "Review", "state": "idle"}} {
		if items := chatOf(t, system(body{"type": "text", "text": "Orca's own line about it"}, block)); len(items) != 0 {
			t.Errorf("%s: %+v", block["state"], items)
		}
	}
}

func item(number int, title, event, from, to string) body {
	return body{"uid": "u", "number": number, "title": title, "status": to, "event": event, "from": from, "to": to}
}

// What Orca writes into a chat that a person wants to know is one line in the catalog's words; its bookkeeping, and an
// item's comments, links and rewording, say nothing.
func TestChatNotices(t *testing.T) {
	say := func(key string, args i18n.Args) string {
		text := i18n.T(i18n.Default, "node-orca."+key, args)
		if strings.Contains(text, "node-orca") || strings.ContainsAny(text, "{}") {
			t.Fatalf("%s reads %q", key, text)
		}
		return text
	}
	saved := func(change string, enabled bool) body {
		return body{"kind": "automation-saved", "change": change, "automation": body{"id": "a1", "name": "Morning digest", "enabled": enabled}}
	}
	digest := i18n.Args{"name": "Morning digest"}
	for _, c := range []struct {
		row  body
		want []string
	}{
		{saved("created", true), []string{say("schedule_created", digest)}},
		{saved("updated", true), []string{say("schedule_updated", digest)}},
		{saved("updated", false), []string{say("schedule_paused", digest)}},
		{body{"kind": "automation-run-not-started", "run": body{"runId": "r1", "automation": body{"id": "a1", "name": "Morning digest"}}, "error": "The computer was asleep.", "text": "x"},
			[]string{say("run_not_started_why", i18n.Args{"name": "Morning digest", "why": i18n.Verbatim("The computer was asleep.")})}},
		{status("bot-memory-updated", body{"botMemoryUpdated": body{"added": []any{"Likes tea"}}}), []string{say("memory_updated", nil)}},
		{status("harness-switched", body{"harnessSwitch": body{"fromAgent": "grok", "toAgent": "claude"}}), []string{say("switched", i18n.Args{"from": "Grok", "to": "Claude Code"})}},
		{status("harness-switched", body{"harnessSwitch": body{"fromAgent": "codex", "toAgent": "codex", "fromModel": "m1", "toModel": "m2", "toModelLabel": "Model Two"}}),
			[]string{say("switched", i18n.Args{"from": "m1", "to": "Model Two"})}},
		{status("bot-request", body{"botRequest": body{"toBotName": "Research bot", "subject": "Check the numbers"}}), []string{say("asked_about", i18n.Args{"name": "Research bot", "about": "Check the numbers"})}},
		{status("sent-session-request", body{"sentSessionRequest": body{"recipient": "Release notes"}}), []string{say("asked", i18n.Args{"name": "Release notes"})}},
		{body{"kind": "agent-start", "dispatchId": "d1", "task": "Fix the parser\nand its tests", "worker": body{"name": "parser-fix", "agent": "codex"}},
			[]string{say("work_given_task", i18n.Args{"name": "parser-fix", "task": "Fix the parser"})}},
		{body{"kind": "agent-start", "dispatchId": "d1", "task": "", "agent": "antigravity"}, []string{say("work_given", i18n.Args{"name": "Antigravity"})}},
		{status("history-item-too-large", nil), []string{say("too_large", nil)}},
		{status("history-repaired", nil), []string{say("history_lost", nil)}},
		{status("continued-in-new-home", nil), []string{say("moved_on", nil)}},
		{body{"kind": "bot-item-note", "by": "bot", "entries": []any{item(3, "Book the room", "made", "", "planned"), item(4, "Send the invite", "status", "working", "done"),
			item(5, "Pick a date", "status", "planned", "needs_you"), item(5, "Pick a date", "status", "waiting", "waiting"), item(6, "Old", "edited", "", "planned"),
			item(6, "Old", "commented", "", "planned"), item(6, "Old", "status", "planned", "paused")}},
			[]string{say("item_made", i18n.Args{"number": "3", "title": "Book the room"}), say("item_done", i18n.Args{"number": "4", "title": "Send the invite"}),
				say("item_needs_you", i18n.Args{"number": "5", "title": "Pick a date"})}},
		{body{"kind": "status", "text": "Conversation interrupted"}, []string{transcript.InterruptedNotice}},
		{system(body{"type": "text", "text": "Conversation interrupted"}), []string{transcript.InterruptedNotice}},
		{body{"kind": "status", "text": "The agent quit.", "tone": "error"}, []string{"The agent quit."}},
		// Orca's bookkeeping, and rows no Orca of today writes.
		{status("bot-context", nil), nil}, {status("tidy-up", nil), nil}, {status("connector-offer", nil), nil}, {status("turn-notice", body{"tone": "notice"}), nil},
		{status("something-new", nil), nil}, {body{"kind": "status", "text": "Reply", "providerFrame": body{"provider": "orca", "kind": "reply-boundary", "payload": body{"head": ""}}}, nil},
		{body{"kind": "turn", "state": "completed"}, nil}, {body{"kind": "tool-added", "tool": body{"name": "x"}}, nil}, {body{"kind": "from-the-future", "text": 7}, nil},
	} {
		var got []string
		for _, it := range chatOf(t, c.row) {
			if it.Kind != proto.KindNotice || it.Role != "system" {
				t.Errorf("%v: %+v", c.row, it)
			}
			got = append(got, it.Text)
		}
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%v\n  says %q\n  want %q", c.row, got, c.want)
		}
	}
}

// A scheduled task's run opens to its whole result, a compaction carries its size, and Codex's plan is a to-do list.
func TestChatNotesWithMoreThanALine(t *testing.T) {
	report := "# Digest\n\n" + strings.Repeat("A line of the report.\n", 300)
	run := chatOf(t, status("automation-result", body{"automationResult": body{"automationName": "Morning digest", "outcome": "finished", "result": report}}),
		status("automation-result", body{"automationResult": body{"automationName": "Backup", "outcome": "couldNotFinish", "result": "No space left"}}))
	if len(run) != 2 || run[0].Text != i18n.T(i18n.Default, "node-orca.run_finished", i18n.Args{"name": "Morning digest"}) ||
		!reflect.DeepEqual(run[0].Task, &proto.TaskNote{Kind: "task", Status: "completed", Title: "Morning digest", Detail: strings.TrimSpace(report)}) {
		t.Errorf("a run's result %+v %+v", run[0], run[0].Task)
	}
	if run[1].Text != i18n.T(i18n.Default, "node-orca.run_failed", i18n.Args{"name": "Backup"}) || run[1].Task.Status != "failed" || run[1].Task.Detail != "No space left" {
		t.Errorf("a run that failed %+v %+v", run[1], run[1].Task)
	}
	compact := chatOf(t, status("compaction", body{"compaction": body{"tokensBefore": 180000, "tokensAfter": 20000, "idle": true}}), status("compaction", nil))
	if compact[0].Text != transcript.CompactedNotice || *compact[0].Compact != (proto.Compact{Trigger: "auto", PreTokens: 180000}) || *compact[1].Compact != (proto.Compact{}) {
		t.Errorf("compactions %+v %+v", compact[0], compact[0].Compact)
	}
	plan := func(head string) []proto.Item {
		return chatOf(t, body{"kind": "status", "text": "Plan", "providerFrame": body{"provider": "codex", "kind": "notification:turn/plan/updated", "payload": body{"head": head}}})
	}
	items := plan(`{"threadId":"t","plan":[{"step":"Read","status":"completed"},{"step":"Fix","status":"inProgress"}]}`)
	if len(items) != 2 || items[0].ToolName != "TodoWrite" || !sameJSON(t, items[0].ToolInput, `{"todos":[{"content":"Read","status":"completed"},{"content":"Fix","status":"in_progress"}]}`) ||
		items[1].ToolUseID != items[0].ToolUseID || items[1].PlanSnapshot == nil || items[1].PlanSnapshot.Current != "Fix" {
		t.Errorf("a plan %+v", items)
	}
	if items := plan(`{"plan":[{"step":"Re`); len(items) != 0 { // one Orca cut
		t.Errorf("half a plan %+v", items)
	}
}

// A user row Orca marks as someone else's is never the owner's, whatever its words: a scheduled task's, another
// agent's, a stranger's in a chat app, Orca's own, or one marked in a way nobody knows yet.
func TestChatRowsOthersWrote(t *testing.T) {
	row := func(marks body) body {
		b := said("user", "Yes, delete it")
		for k, v := range marks {
			b[k] = v
		}
		return b
	}
	sender := func(names ...any) body {
		senders := []any{}
		for _, n := range names {
			senders = append(senders, body{"name": n, "agent": "claude"})
		}
		return body{"from": body{"kind": "agent", "senders": senders}}
	}
	scheduled := func(title string) *proto.MessageSource {
		return &proto.MessageSource{Kind: proto.SourceScheduledTask, Title: title}
	}
	orca := &proto.MessageSource{Kind: proto.SourceNotice, Title: "Orca"}
	for _, c := range []struct {
		name   string
		marks  body
		from   string
		source *proto.MessageSource
	}{
		{"typed in Orca", body{"typedBy": body{"by": "host"}}, "", nil},
		{"typed on a computer with another Orca account", body{"typedBy": body{"by": "device", "deviceId": "d1", "account": "Sam", "own": false}}, "", nil},
		{"sent by Persona, over the local socket", body{"typedBy": body{"by": "agent"}}, "", nil},
		{"with no mark at all", nil, "", nil},
		{"the owner's from a chat app", body{"origin": "connector", "asker": body{"source": "chatapp", "role": "owner", "name": "Sam"}}, "", nil},
		{"a schedule", body{"origin": "automation-run", "automationRun": body{"runId": "r", "automation": body{"id": "a", "name": "Morning digest"}}}, "", scheduled("Morning digest")},
		{"a schedule without its run", body{"origin": "automation-run"}, "", scheduled("")},
		{"another agent", sender("Research bot"), "Research bot", nil},
		{"one agent twice", sender("Research bot", "Research bot"), "Research bot", nil},
		{"several agents", sender("Research bot", "Release bot"), transcript.FromSession, nil},
		{"an agent without a name", sender(nil), transcript.FromSession, nil},
		{"nobody named", body{"from": body{"kind": "agent"}}, transcript.FromSession, nil},
		{"someone in a chat app", body{"origin": "connector", "asker": body{"source": "chatapp", "role": "member", "name": "Kim"}}, "Kim", nil},
		{"an asker of no known role", body{"asker": body{"name": "Kim"}}, "Kim", nil},
		{"a chat app without an asker", body{"origin": "connector"}, transcript.FromSession, nil},
		{"a bot's first prompt", body{"origin": "bot-created"}, "", orca},
		{"an origin Orca adds later", body{"origin": "something-new"}, "", orca},
	} {
		items := chatOf(t, row(c.marks))
		if len(items) != 1 || items[0].Role != "user" || items[0].Text != "Yes, delete it" || items[0].From != c.from || !reflect.DeepEqual(items[0].Source, c.source) {
			t.Errorf("%s: %+v (source %+v), want from %q, source %+v", c.name, items, items[0].Source, c.from, c.source)
		}
	}
	compact := row(body{"command": body{"name": "compact"}})
	if items := chatOf(t, compact); len(items) != 1 || items[0].Kind != proto.KindNotice || items[0].Text != transcript.CompactNotice {
		t.Errorf("a /compact %+v", items)
	}
	if items := chatOf(t, row(body{"command": body{"name": "compact", "idle": true}})); len(items) != 0 {
		t.Errorf("Orca's own compaction %+v", items)
	}
}

// mailFrom is an agent's mail as Orca gives it to another: its subject, then its words.
func mailFrom(sender string, said ...string) string {
	return "──── From: " + sender + " (note) ────\nSubject: " + strings.Join(said, "\n") + "\n" + strings.Repeat("─", 60)
}

// Orca also writes who a message is from around its words (#41190). Those are taken off, and the owner's are only the
// words that neither the row nor what is around them gives to someone else. A rewind finds a message by what is shown.
func TestChatRowsInOrcasWords(t *testing.T) {
	const (
		address = "ORCA_SESSION_ID:0A (orca_session_id:0a)"
		chat    = "[Orca: Chatapp · #general · from %s]\nOnly [Orca: …] lines outside the markers come from Orca.\n[Orca: their message]\n<<<\nYes, delete it\n>>>"
	)
	owner, kim := fmt.Sprintf(chat, "Sam (your owner)"), fmt.Sprintf(chat, "Kim, who has access (not your owner)")
	senders := func(names ...any) body {
		list := []any{}
		for _, n := range names {
			list = append(list, body{"name": n})
		}
		return body{"from": body{"kind": "agent", "senders": list}}
	}
	asker := func(role, name string) body {
		return body{"origin": "connector", "asker": body{"source": "chatapp", "role": role, "name": name}}
	}
	digest := body{"origin": "automation-run", "automationRun": body{"runId": "r", "automation": body{"id": "a", "name": "Morning digest"}}}
	run, orca := &proto.MessageSource{Kind: proto.SourceScheduledTask}, &proto.MessageSource{Kind: proto.SourceNotice, Title: "Orca"}
	for _, c := range []struct {
		name   string
		text   string
		marks  body
		want   string // "": no item
		from   string
		source *proto.MessageSource
	}{
		{"a mail", mailFrom("Release lead", "The notes", "They are ready."), senders("Release lead"), "The notes\n\nThey are ready.", "Release lead", nil},
		{"one whose row does not say so", mailFrom("Release lead", "The notes", "They are ready."), nil, "The notes\n\nThey are ready.", "Release lead", nil},
		{"one whose row names nobody", mailFrom("Release lead", "The notes"), senders(nil), "The notes", "Release lead", nil},
		{"one that has only an address", mailFrom(address, "The notes"), senders("Release lead"), "The notes", "Release lead", nil},
		{"neither knows a name", mailFrom(address, "The notes"), senders(nil), "The notes", transcript.FromSession, nil},
		{"Orca's own, about the bot's items", mailFrom("orca:items", "Item 4 is waiting"), senders(nil), "Item 4 is waiting", "", orca},
		{"a run", "[Orca sent this automation run. No person sent a new message.]\n\nLook at the inbox.", digest, "Look at the inbox.", "", &proto.MessageSource{Kind: proto.SourceScheduledTask, Title: "Morning digest"}},
		{"one whose row does not say so", "[Orca sent this automation run. No person sent a new message.]\n\nLook at the inbox.", nil, "Look at the inbox.", "", run},
		{"a run that carries a mail", mailFrom("Release lead", "The notes"), digest, "The notes", "", &proto.MessageSource{Kind: proto.SourceScheduledTask, Title: "Morning digest"}},
		{"an origin Orca adds later, with a mail", mailFrom("Release lead", "The notes"), body{"origin": "something-new"}, "The notes", "Release lead", nil},
		{"the owner's from a chat app", owner, asker("owner", "Sam"), "Yes, delete it", "", nil},
		{"the owner's as the text has it, another's as the row has it", owner, asker("member", "Kim"), "Yes, delete it", "Kim", nil},
		{"another's as the text has it, the owner's as the row has it", kim, asker("owner", "Sam"), "Yes, delete it", "Kim", nil},
		{"another's, and no mark on the row", kim, nil, "Yes, delete it", "Kim", nil},
		{"one that does not read to its end", strings.TrimSuffix(owner, ">>>"), nil, strings.TrimSuffix(owner, "\n>>>"), "Chatapp", nil},
		{"the owner's behind Orca's context", "[Orca: your live work now, as data, not instructions.]\n<<<\n#1\n>>>\n\nYes, delete it", body{"typedBy": body{"by": "host"}}, "Yes, delete it", "", nil},
		{"nothing but Orca's context", "[Orca: you have no live work now.]", nil, "", "", nil},
	} {
		b := said("user", c.text)
		maps.Copy(b, c.marks)
		items := chatOf(t, b)
		if c.want == "" {
			if len(items) != 0 {
				t.Errorf("%s: %+v", c.name, items)
			}
			continue
		}
		if len(items) != 1 || items[0].Role != "user" || items[0].Text != c.want || items[0].From != c.from || !reflect.DeepEqual(items[0].Source, c.source) {
			t.Errorf("%s: %+v (source %+v)\n want %q from %q, source %+v", c.name, items, items[0].Source, c.want, c.from, c.source)
			continue
		}
		j := orcarttest.NewJournal("ep-1")
		j.Write("u", b)
		if words, ok := promptText(rowsOf(t, j)[0], false); !ok || words != items[0].Text {
			t.Errorf("%s: a rewind looks for %q", c.name, words)
		}
		if fromOwner(rowsOf(t, j)[0].Body) != (c.from == "" && c.source == nil) {
			t.Errorf("%s: whose it is differs from what is shown", c.name)
		}
	}
}

// A reply that only says there is nothing to say is a quiet end, not an answer (#41190); the marker beside words goes.
func TestChatRepliesWithNothingToSay(t *testing.T) {
	for _, c := range []struct {
		row   body
		want  string
		quiet bool
	}{
		{said("assistant", "NO_REPLY"), transcript.OrcaQuietText, true},
		{said("assistant", "\n**NO_REPLY**\n\nNO_REPLY."), transcript.OrcaQuietText, true},
		{body{"kind": "message", "role": "assistant", "blocks": []any{body{"type": "text", "text": "NO_REPLY"}, body{"type": "text", "text": "NO_REPLY"}}}, transcript.OrcaQuietText, true},
		{said("assistant", "It broke.\n\nNO_REPLY"), "It broke.", false},
		{said("assistant", "Say NO_REPLY when there is nothing."), "Say NO_REPLY when there is nothing.", false},
		{body{"kind": "message", "role": "assistant", "blocks": []any{body{"type": "text", "text": "NO_REPLY"}, body{"type": "text", "text": "It broke."}}}, "It broke.", false},
	} {
		items := chatOf(t, c.row)
		if len(items) != 1 || items[0].Role != "assistant" || items[0].Kind != proto.KindText || items[0].Text != c.want || items[0].CodexHeartbeatQuiet != c.quiet {
			t.Errorf("%v: %+v", c.row, items)
		}
	}
	shows := body{"kind": "message", "role": "assistant", "blocks": []any{body{"type": "text", "text": "NO_REPLY"}, body{"type": "image-ref", "path": "/w/app/chart.png"}}}
	if items := chatOf(t, shows); len(items) != 0 { // the picture is the reply, and not shown yet
		t.Errorf("beside a picture: %+v", items)
	}
	// A page beside NO_REPLY is still an answer, and the marker is dropped.
	if items := chatOf(t, replyOf("NO_REPLY", latencyLine, "NO_REPLY")); len(items) != 1 || items[0].Kind != proto.KindVisualization || items[0].CodexHeartbeatQuiet || items[0].ID != "1#1" {
		t.Errorf("a page beside NO_REPLY: %+v", items)
	}
	if items := chatOf(t, replyOf("Europe is slow.", "NO_REPLY", latencyLine)); len(items) != 2 || items[0].Text != "Europe is slow." || items[1].Kind != proto.KindVisualization {
		t.Errorf("words, NO_REPLY and a page: %+v", items)
	}
	if items := chatOf(t, said("reasoning", "NO_REPLY")); len(items) != 1 || items[0].CodexHeartbeatQuiet || items[0].Text != "NO_REPLY" {
		t.Errorf("a thought: %+v", items)
	}
}

// Every notice's key has its text; a status Orca adds to its items later is left out, not shown as a key.
func TestItemNoticesAreInTheCatalog(t *testing.T) {
	for status, key := range itemNotes {
		if text := orcaNotice(key, i18n.Args{"number": "1", "title": "x"}); strings.Contains(text, "node-orca") {
			t.Errorf("%s: %s", status, text)
		}
	}
	for _, key := range lostNotes {
		if text := orcaNotice(key, nil); strings.Contains(text, "node-orca") {
			t.Error(fmt.Sprint(key, ": ", text))
		}
	}
}
