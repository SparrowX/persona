package transcript

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Going back to any point of a headless Claude conversation, not only to one of the user's own messages: a turn a
// supervision message, another conversation or a schedule started, one reply, or one tool step.
//
// Claude Code resumes print mode at any line of the latest chain after the last compaction (--resume-session-at), but not every
// line leaves a history the model can go on from. Measured on 2.1.353 against a local stand-in for the model API:
//   - a tool call whose result comes later: the CLI invents "[Tool result missing due to internal error]";
//   - a line inside a model message that also calls tools (its text, before the calls): the resume itself is right, but
//     the next plain --resume joins the lines of that message by its id again, and the calls and results that were gone
//     back over return to the context;
//   - the synthetic reply of a refused turn: the refused message is still in the context;
//   - a line before the last compact_boundary: refused, "No message found with message.uuid".
//
// So the conversation is cut only where a model message starts, after a user line whose tool results are complete. A
// target that is not such a place moves to the nearest earlier one, and the plan says so (Moved).

// stepLine is what one transcript line says about the model message or tool step it belongs to.
type stepLine struct {
	message string   // the model message's id: a message is written one line per content block
	calls   []string // the tool calls it makes
	results []string // the tool calls it answers
	refusal bool     // it records that the model's safeguards refused the turn
	source  string   // a message taken in midway: the id it was sent with, which its line does not have
}

// readSteps reads the lines of the transcript at path that belong to a model message or answer a tool call.
func readSteps(path string) (map[string]stepLine, error) {
	fh, err := openTranscript(path)
	if err != nil {
		return nil, err
	}
	defer fh.Close()
	out := map[string]stepLine{}
	r := bufio.NewReaderSize(fh, 256<<10)
	for {
		line, err := r.ReadBytes('\n')
		if uuid, s, ok := parseStep(line); ok {
			out[uuid] = s
		}
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return nil, err
		}
	}
}

func parseStep(line []byte) (uuid string, s stepLine, ok bool) {
	if !bytes.Contains(line, []byte(`"assistant"`)) && !bytes.Contains(line, []byte(`"tool_result"`)) && !bytes.Contains(line, []byte(`"model_refusal_no_fallback"`)) &&
		!bytes.Contains(line, []byte(`"queued_command"`)) {
		return "", s, false
	}
	var e struct {
		Type      string `json:"type"`
		Subtype   string `json:"subtype"`
		UUID      string `json:"uuid"`
		Sidechain bool   `json:"isSidechain"`
		Message   struct {
			ID          string `json:"id"`
			Model       string `json:"model"`
			StopReason  string `json:"stop_reason"`
			StopDetails struct {
				Type string `json:"type"`
			} `json:"stop_details"`
			Content json.RawMessage `json:"content"`
		} `json:"message"`
		Attachment struct {
			Type   string `json:"type"`
			Source string `json:"source_uuid"`
		} `json:"attachment"`
	}
	if json.Unmarshal(line, &e) != nil || e.UUID == "" || e.Sidechain {
		return "", s, false
	}
	switch e.Type {
	case "system":
		s.refusal = e.Subtype == "model_refusal_no_fallback"
		return e.UUID, s, s.refusal
	case "assistant":
		s.message = e.Message.ID
		// Whoever is named as its writer: a refusal with words is under the model's own name, and only the last line, which
		// says that the turn failed, under "<synthetic>" (testdata/rewind/refusal-text.jsonl).
		s.refusal = e.Message.StopReason == "refusal" || e.Message.StopDetails.Type == "refusal"
	case "attachment":
		s.source = e.Attachment.Source
		return e.UUID, s, e.Attachment.Type == "queued_command" && s.source != ""
	case "user":
	default:
		return "", s, false
	}
	var blocks []struct {
		Type      string `json:"type"`
		ID        string `json:"id"`
		ToolUseID string `json:"tool_use_id"`
	}
	_ = json.Unmarshal(e.Message.Content, &blocks) // a plain string has no blocks
	for _, b := range blocks {
		switch b.Type {
		case "tool_use":
			s.calls = append(s.calls, b.ID)
		case "tool_result":
			s.results = append(s.results, b.ToolUseID)
		}
	}
	return e.UUID, s, e.Type == "assistant" || len(s.results) > 0
}

// startsTurnItems says the items of one line are what a turn started with, whoever sent it: a message or a picture that went
// to the model as input, or the notification it was woken with. Not a tool result, and not a message taken in midway.
func startsTurnItems(items []proto.Item) bool {
	for _, it := range items {
		if it.Queued || it.Withdrawn || it.ToolUseID != "" {
			continue
		}
		if it.Wake || it.Role == "user" && (it.Kind == proto.KindText || it.Kind == proto.KindImage) {
			return true
		}
	}
	return false
}

// ownersWords says no item of a line says it came from elsewhere: a relayed message is a user line in the transcript, and
// authoredUserLine takes it for one of the owner's. Older clients count those lines too (PlanRewind by words), so the
// difference is made only where a line is named by its id.
func ownersWords(items []proto.Item) bool {
	return !slices.ContainsFunc(items, func(it proto.Item) bool { return prompts.ItemSource(it) != nil })
}

// deliveredFrom says a line is a message Persona delivered, which is not sent again when its turn is cut: a task supervision
// message (proto.SourceSupervision) or one relayed from another conversation or Agent (proto.SourceConversation). Else "".
func deliveredFrom(items []proto.Item) string {
	for _, it := range items {
		if it.SupervisionUser || prompts.IsSuperviseRound(it.Text) {
			return proto.SourceSupervision
		}
		if src := prompts.ItemSource(it); src != nil {
			switch src.Kind {
			case proto.SourceSupervision:
				return proto.SourceSupervision
			case proto.SourceConversation, proto.SourceSideConversation:
				return proto.SourceConversation
			}
		}
		if it.From != "" {
			return proto.SourceConversation
		}
	}
	return ""
}

// rewindSteps is the conversation as PlanRewindPoint walks it: the visible lines in file order (positions are indexes
// into the tree's records). Callers hold File.mu.
type rewindSteps struct {
	tree     *branchTree
	steps    map[string]stepLine
	items    map[string][]proto.Item
	first    map[string]int // a model message → its first line
	caller   map[string]int // a tool call → the line that makes it
	answered map[string]int // a tool call → the line that answers it
	compact  int            // the last compact_boundary, -1 for none
}

func (f *File) rewindStepsLocked(steps map[string]stepLine) *rewindSteps {
	s := &rewindSteps{tree: f.tree, steps: steps, items: map[string][]proto.Item{}, first: map[string]int{}, caller: map[string]int{}, answered: map[string]int{}, compact: -1}
	for _, it := range f.items {
		u := uuidOf(it.ID)
		s.items[u] = append(s.items[u], it)
	}
	for i, r := range f.tree.recs {
		if !s.visible(i) {
			continue
		}
		if r.compact {
			s.compact = i
		}
		line := steps[r.uuid]
		if _, seen := s.first[line.message]; !seen && line.message != "" {
			s.first[line.message] = i
		}
		for _, id := range line.calls {
			s.caller[id] = i
		}
		for _, id := range line.results {
			s.answered[id] = i
		}
	}
	return s
}

func (s *rewindSteps) uuid(i int) string { return s.tree.recs[i].uuid }

// visible: line i is in the conversation, and is not a second copy of an earlier line.
func (s *rewindSteps) visible(i int) bool {
	u := s.uuid(i)
	return !s.tree.hidden[u] && s.tree.index[u] == i
}

func (s *rewindSteps) startsTurn(i int) bool {
	return s.visible(i) && startsTurnItems(s.items[s.uuid(i)])
}

// turnOf is where the turn line i belongs to starts.
func (s *rewindSteps) turnOf(i int) int {
	for j := i; j > s.compact; j-- {
		if s.startsTurn(j) {
			return j
		}
	}
	return i
}

// stepOf is where the step line i belongs to starts: the model message it is part of, the one whose call it answers,
// or, for the record of a refusal, the refused turn (what was refused stays in the context otherwise).
func (s *rewindSteps) stepOf(i int) int {
	line := s.steps[s.uuid(i)]
	if line.refusal {
		return s.turnOf(i)
	}
	if at, ok := s.first[line.message]; ok {
		return min(at, i)
	}
	for _, id := range line.results {
		if at, ok := s.caller[id]; ok && at < i {
			return s.stepOf(at)
		}
	}
	return i
}

// anchorBefore is the line the conversation goes on from when everything from line i on is cut: its nearest message
// upwards, else (a line that says no parent) the nearest message before it in the file. "" when nothing comes before.
func (s *rewindSteps) anchorBefore(i int) string {
	if a := s.tree.conversationAnchor(s.uuid(i)); a != "" && !s.tree.hidden[a] {
		return a
	}
	for j := i - 1; j >= 0 && j >= s.compact; j-- {
		if r := s.tree.recs[j]; s.visible(j) && (r.reply || r.user || r.compact) {
			return r.uuid
		}
	}
	return ""
}

// unfinished says whether going on from anchor, with the lines from cut on gone, leaves a tool call without its result or
// a refused turn in the context, and where the step that does starts.
func (s *rewindSteps) unfinished(anchor string, cut int) (step int, bad bool) {
	at, ok := s.tree.index[anchor]
	if !ok {
		return 0, false
	}
	line := s.steps[anchor]
	if line.refusal {
		return s.turnOf(at), true
	}
	start := s.stepOf(at)
	message := s.steps[s.uuid(start)].message
	if message == "" {
		return 0, false
	}
	for i := start; i < len(s.tree.recs); i++ {
		if !s.visible(i) || s.steps[s.uuid(i)].message != message {
			continue
		}
		for _, id := range s.steps[s.uuid(i)].calls {
			if done, ok := s.answered[id]; !ok || done >= cut {
				return start, true
			}
		}
	}
	return 0, false
}

// PlanRewindPoint resolves going back to before the line of targetItemID, whoever wrote it. See the top of this file for
// where the conversation can be cut. Editing one's own message and the older clients' addressing by words stay with
// PlanRewind.
func (f *File) PlanRewindPoint(targetItemID string) (RewindPlan, error) {
	steps, err := readSteps(f.Where())
	if err != nil {
		return RewindPlan{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for f.base > 0 {
		if f.loadOlder() == 0 {
			break
		}
	}
	plan := RewindPlan{history: f.history()}
	target := uuidOf(strings.TrimSpace(targetItemID))
	if f.tree == nil || target == "" {
		return plan, nil
	}
	at, ok := f.tree.index[target]
	if !ok || f.tree.hidden[target] {
		return plan, nil
	}
	s := f.rewindStepsLocked(steps)
	plan.found, plan.targetUUID, plan.targetItemID = true, target, s.itemID(at, targetItemID)
	if at <= s.compact {
		plan.beforeCompact = true
		return plan, nil
	}
	cut := s.stepOf(at)
	anchor := s.anchorBefore(cut)
	for {
		step, bad := s.unfinished(anchor, cut)
		if !bad || step >= cut || step <= s.compact {
			break
		}
		cut = step
		anchor = s.anchorBefore(cut)
	}
	if cut <= s.compact { // the refused turn began before a compaction in the middle of it: the summary is what is left
		cut = s.compact + 1
		for cut < at && (s.tree.recs[cut].user && !s.startsTurn(cut) || !s.visible(cut)) {
			cut++
		}
		anchor = s.anchorBefore(cut)
	}
	plan.targetUUID = s.uuid(cut)
	plan.targetItemID = s.itemID(cut, targetItemID)
	plan.tail = s.tail(cut)
	plan.lastUUID = plan.tail[len(plan.tail)-1].uuid
	plan.anchorUUID, plan.firstMessage = anchor, anchor == ""
	plan.midTurn = !s.startsTurn(cut)
	for i := cut; i < len(s.tree.recs); i++ {
		if s.startsTurn(i) {
			plan.turns++
			switch deliveredFrom(s.items[s.uuid(i)]) {
			case proto.SourceSupervision:
				plan.supervision++
			case proto.SourceConversation:
				plan.relayed++
			}
		}
		if i < at && slices.ContainsFunc(s.items[s.uuid(i)], func(it proto.Item) bool { return it.Kind != proto.KindThinking }) {
			plan.moved = true // more goes than the point asked for
		}
	}
	if raw, authored, _ := authoredUserLine(s.items[plan.targetUUID]); authored && cut == at && ownersWords(s.items[plan.targetUUID]) {
		plan.prompt, plan.authored = raw, true
	}
	plan.keepCut = !s.inferred(cut)
	return plan, nil
}

// itemID names line i by its first shown item: the message's own words on a user line. fallback is for a line that shows none.
func (s *rewindSteps) itemID(i int, fallback string) string {
	for ; i < len(s.tree.recs); i++ {
		if list := s.items[s.uuid(i)]; s.visible(i) && len(list) > 0 {
			return primaryPromptItemID(list)
		}
	}
	return fallback
}

// tailLine is one line of what a plan leaves out. sent is the id a message was sent with, for one that started a turn or was
// taken into one midway; spoken says it is a line of the conversation, not a record beside it.
type tailLine struct {
	uuid, sent string
	spoken     bool
}

// tail is every line from line i on. A line repeated later in the file (a resume copies lines) is where it was first.
func (s *rewindSteps) tail(i int) []tailLine {
	var out []tailLine
	for ; i < len(s.tree.recs); i++ {
		r := s.tree.recs[i]
		if s.tree.index[r.uuid] != i {
			continue
		}
		line := tailLine{uuid: r.uuid}
		if s.visible(i) {
			line.spoken = r.reply || r.user
			midway := slices.ContainsFunc(s.items[r.uuid], func(it proto.Item) bool { return it.Queued && it.Role == "user" })
			if s.startsTurn(i) || midway {
				line.sent = cmp.Or(s.steps[r.uuid].source, r.uuid)
			}
		}
		out = append(out, line)
	}
	return out
}

// Removes says whether the message sent with this id is among what the plan leaves out.
func (p RewindPlan) Removes(sent string) bool {
	return slices.ContainsFunc(p.tail, func(l tailLine) bool { return l.sent != "" && l.sent == sent })
}

// Since is what the plan leaves out beyond boundary, the last line an earlier plan went to (Preview): the messages that arrived
// after it, each by the id it was sent with, and whether anything else was said. ok is false when the plan does not reach
// from boundary on, so nothing can be said about it.
func (p RewindPlan) Since(boundary string) (arrived []string, spoken, ok bool) {
	at := slices.IndexFunc(p.tail, func(l tailLine) bool { return l.uuid == boundary })
	if at < 0 {
		return nil, false, false
	}
	for _, l := range p.tail[at+1:] {
		if l.sent != "" {
			arrived = append(arrived, l.sent)
		}
		spoken = spoken || l.spoken
	}
	return arrived, spoken, true
}

// Refusal is why the plan is not carried out, with the code and the words a client shows, or nil. With a boundary (Preview) it is
// refused when more came than was confirmed: a message, but for those in again, which are sent again after the rewind, or,
// unless a running turn is stopped for it (stop), anything else that was said.
func (p RewindPlan) Refusal(boundary string, stop bool, again []string) error {
	switch {
	case !p.found:
		return &rpc.Error{Code: "rewind_mismatch", Message: "The selected message was not found in the active conversation."}
	case p.nonUser:
		return &rpc.Error{Code: "rewind_unsupported", Message: "Only your own messages can be edited."}
	case p.beforeCompact:
		return &rpc.Error{Code: proto.CodeRewindBeforeCompact, Message: "Messages before a context compaction cannot be rewound. You can branch to a new chat from there instead."}
	case boundary == "":
		return nil
	}
	arrived, spoken, ok := p.Since(boundary)
	arrived = slices.DeleteFunc(arrived, func(sent string) bool { return slices.Contains(again, sent) })
	if !ok || len(arrived) > 0 || spoken && !stop {
		return &rpc.Error{Code: "rewind_mismatch", Message: "The conversation changed before rewinding. Reload and try again."}
	}
	return nil
}

// inferred says a later reader of the file alone leaves out exactly what is cut from line i on (branchTree.add), once the next
// message is written: one of the user's own messages, answered, with everything after it grown from it.
func (s *rewindSteps) inferred(i int) bool {
	r := s.tree.recs[i]
	if !r.prompt || r.round {
		return false
	}
	if answered, _ := s.tree.answered(r.uuid); !answered {
		return false
	}
	// A line that is already left out counts too: an earlier rewind took it, and a reader of the file does not know of that.
	grown := setOf(s.tree.subtree(r.uuid))
	for _, l := range s.tail(i) {
		if !grown[l.uuid] {
			return false
		}
	}
	return true
}

// RewoundFrom leaves out every line from the line from to the line last, whatever each hangs from: supervision rounds
// hang beside each other, and a line of a turn that began elsewhere need not hang from where the cut is. What grew from
// them goes too. It says whether the file has from, and where the transcript stands now.
func (f *File) RewoundFrom(from, last string) (Span, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.tree == nil || from == "" || f.tree.hidden[from] {
		return Span{}, false
	}
	for !f.tree.hasRec(from) && f.base > 0 {
		if f.loadOlder() == 0 {
			break
		}
	}
	if !f.tree.hasRec(from) {
		return Span{}, false
	}
	f.tree.keepCut(from, last)
	f.items = withoutLines(f.items, setOf(f.tree.settleCuts()))
	return Span{History: f.history(), From: f.lines, To: f.lines}, true
}

// RestoreRewinds applies the rewinds a node remembers to f, just read: the kept ones, then the one that still waits for its next
// message. pendingUUID names that one's first line and is all a node from before cuts had a last line wrote. It says whether
// anything was left out.
func (f *File) RestoreRewinds(kept []assistantwire.RewindCut, pending *assistantwire.RewindCut, pendingUUID string) bool {
	applied := len(kept) > 0 && f.RestoreCuts(kept)
	if pendingUUID == "" {
		return applied
	}
	var ok bool
	if pending != nil {
		_, ok = f.RewoundFrom(pending.From, pending.Last)
	} else {
		_, ok = f.RewoundAt(pendingUUID)
	}
	return ok || applied
}

// Preview is what the plan leaves out; whether a turn runs and what waits is the caller's to add.
func (p RewindPlan) Preview() assistantwire.RewindPreview {
	return assistantwire.RewindPreview{TargetItemID: proto.ItemID(p.targetItemID), Moved: p.moved, MidTurn: p.midTurn, Turns: p.turns, FirstMessage: p.firstMessage,
		Supervision: p.supervision, Relayed: p.relayed, Boundary: p.lastUUID}
}

// RestoreCuts tells a file just opened of the cuts RewoundFrom made in an earlier life of the node (each its first and
// last line). Lines not read yet are left out as they are read: nothing older is loaded for this. A cut Claude went on
// from after all is not restored.
func (f *File) RestoreCuts(cuts []assistantwire.RewindCut) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.tree == nil {
		f.tree = &branchTree{}
	}
	for _, c := range cuts {
		from, last := c.From, c.Last
		if from == "" || f.tree.wentOnFrom(from, last) {
			continue
		}
		f.tree.keepCut(from, last)
	}
	f.tree.endCuts(f.tree.recs)
	gone := f.tree.settleCuts()
	f.items = withoutLines(f.items, setOf(gone))
	return len(gone) > 0
}

// keepCut registers a cut from line from to line last as a manual root.
func (t *branchTree) keepCut(from, last string) {
	t.init()
	if t.manual == nil {
		t.manual = map[string]bool{}
	}
	if t.marked == nil {
		t.marked = map[string]bool{}
	}
	if t.cuts == nil {
		t.cuts = map[string]string{}
	}
	t.manual[from], t.cuts[from] = true, last
}

// endCuts ends every cut that starts in recs, lines up to the end of the file, and does not end in them: the file was cut short
// since (a refused turn is taken off its end). What grew from the cut's first line is what is left of it. Waiting for its last
// line would leave out everything after.
func (t *branchTree) endCuts(recs []treeRec) {
	if len(t.cuts) == 0 {
		return
	}
	in := make(map[string]bool, len(recs))
	for _, r := range recs {
		in[r.uuid] = true
	}
	for from, last := range t.cuts {
		if in[from] && !in[last] {
			t.cuts[from] = from
		}
	}
}

// cutLines are the lines read so far that lie in the cut starting at from, and what grew from them. A cut whose first line is
// not read yet starts with the first line that is, once its last one is known.
func (t *branchTree) cutLines(from string) []string {
	last, cut := t.cuts[from]
	if !cut {
		return t.subtree(from)
	}
	start, ok := t.index[from]
	end, known := t.index[last]
	if !ok {
		if !known {
			return nil
		}
		start = 0
	}
	if !known || end < start {
		end = start
	}
	seen := map[string]bool{}
	var out []string
	for i := start; i <= end; i++ {
		for todo := []string{t.recs[i].uuid}; len(todo) > 0; {
			u := todo[len(todo)-1]
			todo = todo[:len(todo)-1]
			if !seen[u] {
				seen[u] = true
				out = append(out, u)
				todo = append(todo, t.kids[u]...)
			}
		}
	}
	return out
}

// settleCuts leaves out the lines of every cut read so far and returns the ones that were not yet.
func (t *branchTree) settleCuts() []string {
	var newly []string
	for from := range t.cuts {
		if !t.manual[from] {
			continue
		}
		if t.hasRec(from) {
			t.roots[from] = true
		}
		for _, u := range t.cutLines(from) {
			t.marked[u] = true
			if !t.hidden[u] {
				t.hidden[u] = true
				newly = append(newly, u)
			}
		}
	}
	return newly
}

// wentOnFrom says a message or a reply was written after the line last, under a line of the cut from..last.
func (t *branchTree) wentOnFrom(from, last string) bool {
	start, ok := t.index[from]
	end, known := t.index[last]
	if !ok || !known {
		return false
	}
	in := map[string]bool{}
	for i := start; i <= end; i++ {
		in[t.recs[i].uuid] = true
	}
	for _, r := range t.recs[end+1:] {
		if !in[r.parent] {
			continue
		}
		if r.prompt || r.reply {
			return true
		}
		in[r.uuid] = true
	}
	return false
}

// WasSent says whether the transcript at path has the message that was sent with this id: one that started a turn, or one that was
// taken into a running one.
func WasSent(path, id string) bool {
	if path == "" || id == "" {
		return false
	}
	fh, err := openTranscript(path)
	if err != nil {
		return false
	}
	defer fh.Close()
	r := bufio.NewReaderSize(fh, 64<<10)
	for {
		line, err := r.ReadBytes('\n')
		if bytes.Contains(line, []byte(id)) {
			var e struct {
				Type       string `json:"type"`
				UUID       string `json:"uuid"`
				Attachment struct {
					Source string `json:"source_uuid"`
				} `json:"attachment"`
			}
			if json.Unmarshal(line, &e) == nil && (e.Type == "user" && e.UUID == id || e.Attachment.Source == id) {
				return true
			}
		}
		if err != nil {
			return false
		}
	}
}

// Shown is the items the conversation shows, as far as f has read them (a rewind plan reads all).
func (f *File) Shown() []proto.Item {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.items)
}

// CutItems is what a rewind really left out: its items, in order, and the item the conversation goes on after ("" for none). The zero
// CutItems is no record.
type CutItems struct {
	items []proto.Item
	after string
}

// CutOf compares what was shown before a rewind with what is after it.
func CutOf(before, now []proto.Item) (out CutItems) {
	left := make(map[string]bool, len(now))
	for _, it := range now {
		left[it.ID] = true
	}
	for _, it := range before {
		switch {
		case it.ID == "":
		case !left[it.ID]:
			out.items = append(out.items, it)
		case len(out.items) == 0:
			out.after = it.ID
		}
	}
	return out
}

// maxReport bounds the items of an answer, in bytes: a computer's answer that is too large (60 MiB) is not passed on at all.
const maxReport = 32 << 20

// Report puts c into the answer to a rewind that asked for it. Like any page it has no picture data. It has at most MaxBranchItems and
// maxReport whole, the first and the last ones. finish adds to them what the transcript does not have (nil: nothing).
func (c CutItems) Report(asked bool, finish func([]proto.Item), answer map[string]any) map[string]any {
	if !asked || len(c.items) == 0 {
		return answer
	}
	if finish != nil {
		finish(c.items)
	}
	items := proto.WithoutImageData(c.items)
	head, tail := 0, len(items) // one from each end in turn
	for room := maxReport; head < tail && head+len(items)-tail < MaxBranchItems; {
		at := head
		if head > len(items)-tail {
			at = tail - 1
		}
		raw, _ := json.Marshal(items[at])
		if room -= len(raw); room < 0 && head > 0 {
			break
		}
		if at == head {
			head++
		} else {
			tail--
		}
	}
	out := assistantwire.RewindReport{Items: slices.Concat(items[:head], items[tail:]), After: proto.ItemID(c.after)}
	for _, it := range items[head:tail] {
		out.Omitted = append(out.Omitted, proto.ItemID(it.ID))
	}
	answer["cut"] = out
	return answer
}

// ResetPath is where the transcript at path is kept once a rewind to its first message has a new one started in its place.
func ResetPath(path string) string { return path + ".rewound.bak" }

// wasReset says whether f was started in place of another. That is settled before its first line is written. Callers hold f.mu.
func (f *File) wasReset() bool {
	if f.reset == nil {
		_, err := os.Stat(ResetPath(f.Path))
		f.reset = new(bool)
		*f.reset = err == nil
	}
	return *f.reset
}

// beforeReset is the transcript f was started in place of, with all of it left out as one branch from the line root on, or nil. It is
// read once, when the branches are asked for.
func (f *File) beforeReset() (old *File, root string) {
	f.mu.Lock()
	reset, path := f.wasReset(), ResetPath(f.Path)
	old, root = f.old, f.oldRoot
	f.mu.Unlock()
	if !reset || old != nil {
		return old, root
	}
	old = NewFile(path)
	if _, _, err := old.RefreshSpan(); err != nil {
		return nil, ""
	}
	old.mu.Lock()
	for old.base > 0 && old.loadOlder() > 0 {
	}
	last := ""
	if old.tree != nil {
		for i, s := 0, old.rewindStepsLocked(nil); i < len(old.tree.recs) && root == ""; i++ { // the first message, as anchorBefore goes by
			if r := old.tree.recs[i]; s.visible(i) && len(s.items[r.uuid]) > 0 && (r.user || r.reply || s.startsTurn(i)) {
				root, last = r.uuid, old.tree.recs[len(old.tree.recs)-1].uuid
			}
		}
	}
	old.mu.Unlock()
	if _, ok := old.RewoundFrom(root, last); !ok {
		return nil, ""
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.old, f.oldRoot = old, root
	return old, root
}

// Branches is BranchPoints with the branch a rewind to the first message left in a transcript of its own.
func (f *File) Branches() []proto.BranchPoint {
	out := f.BranchPoints()
	old, root := f.beforeReset()
	if old == nil {
		return out
	}
	for _, p := range old.BranchPoints() {
		if string(p.RootUUID) == root {
			p.SupersededUUID = f.firstPrompt()
			return append([]proto.BranchPoint{p}, out...)
		}
	}
	return out
}

// firstPrompt is the message the conversation begins with, "" before there is one and while f has not been read back to it: then no
// page has it either.
func (f *File) firstPrompt() proto.LineUUID {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.tree != nil && f.base == 0 {
		for _, r := range f.tree.recs {
			if r.prompt && !f.tree.hidden[r.uuid] {
				return proto.LineUUID(r.uuid)
			}
		}
	}
	return ""
}

// Branch is BranchSubtree for any of Branches.
func (f *File) Branch(rootUUID string, foldWork bool) (items []proto.Item, partial bool, err error) {
	if items, partial, err = f.BranchSubtree(rootUUID, foldWork); err == nil {
		return items, partial, nil
	}
	if old, root := f.beforeReset(); old != nil && root == rootUUID {
		return old.BranchSubtree(rootUUID, foldWork)
	}
	return nil, false, err
}
