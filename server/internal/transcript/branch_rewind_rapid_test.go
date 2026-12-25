package transcript

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"unicode"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

// rapidBRNode is one generated transcript line for the branch-tree model.
type rapidBRNode struct {
	uuid   string
	parent string
	kind   string
}

func (n rapidBRNode) rec(seq int) treeRec {
	switch n.kind {
	case "prompt":
		return treeRec{seq: seq, uuid: n.uuid, parent: n.parent, prompt: true, user: true}
	case "reply":
		return treeRec{seq: seq, uuid: n.uuid, parent: n.parent, reply: true}
	case "user":
		return treeRec{seq: seq, uuid: n.uuid, parent: n.parent, user: true}
	case "system":
		return treeRec{seq: seq, uuid: n.uuid, parent: n.parent, system: true}
	case "turnEnd":
		return treeRec{seq: seq, uuid: n.uuid, parent: n.parent, system: true, turnEnd: true}
	case "compact":
		return treeRec{seq: seq, uuid: n.uuid, parent: n.parent, system: true, compact: true}
	default: // attachment: a line with no message flags
		return treeRec{seq: seq, uuid: n.uuid, parent: n.parent}
	}
}

// rapidBRModel is a comparison model for branchTree.add that restates the documented branch and
// withdrawal contract in branch.go: an answered earlier sibling prompt (or system line beside an
// answered, ended prompt) is abandoned together with its subtree; an unanswered sibling prompt
// means the earlier message was taken back (withdrawn); a line whose parent is abandoned is
// dropped; a later line Claude writes under a withdrawn message takes the mark back.
type rapidBRModel struct {
	recs      []rapidBRNode
	kids      map[string][]string
	up        map[string]string
	hidden    map[string]bool
	roots     map[string]bool
	withdrawn map[string]bool
	prompts   map[string]bool
	replies   map[string]bool
	users     map[string]bool
	systems   map[string]bool
	ends      map[string]bool
	compacts  map[string]bool
	last      map[string]string
	lastRoot  string
}

func newRapidBRModel() *rapidBRModel {
	return &rapidBRModel{
		kids: map[string][]string{}, up: map[string]string{},
		hidden: map[string]bool{}, roots: map[string]bool{}, withdrawn: map[string]bool{},
		prompts: map[string]bool{}, replies: map[string]bool{}, users: map[string]bool{},
		systems: map[string]bool{}, ends: map[string]bool{}, compacts: map[string]bool{},
		last: map[string]string{},
	}
}

func (m *rapidBRModel) under(uuid, root string) bool {
	seen := map[string]bool{}
	for u := uuid; u != "" && !seen[u]; u = m.up[u] {
		if u == root {
			return true
		}
		seen[u] = true
	}
	return false
}

func (m *rapidBRModel) subtree(uuid string) []string {
	var out []string
	seen := map[string]bool{}
	todo := []string{uuid}
	for len(todo) > 0 {
		u := todo[len(todo)-1]
		todo = todo[:len(todo)-1]
		if seen[u] {
			continue
		}
		seen[u] = true
		out = append(out, u)
		todo = append(todo, m.kids[u]...)
	}
	return out
}

func (m *rapidBRModel) bare(uuid string) bool {
	for _, u := range m.subtree(uuid) {
		if u == uuid {
			continue
		}
		if m.replies[u] || m.users[u] || m.systems[u] || m.ends[u] || m.compacts[u] || m.prompts[u] {
			return false
		}
	}
	return true
}

func (m *rapidBRModel) takenBack(prev string) bool {
	if !m.prompts[prev] || !m.bare(prev) {
		return false
	}
	for i := len(m.recs) - 2; i >= 0; i-- {
		u := m.recs[i].uuid
		if u == prev {
			return true
		}
		if !m.under(u, prev) {
			return false
		}
	}
	return false
}

func (m *rapidBRModel) withdraw(uuid string) { m.withdrawn[uuid] = true }

func (m *rapidBRModel) goesOnFrom(r rapidBRNode) {
	if len(m.withdrawn) == 0 || r.parent == "" {
		return
	}
	starts := r.kind == "prompt" || r.kind == "reply" || r.kind == "user" || r.kind == "system" || r.kind == "turnEnd" || r.kind == "compact"
	if !starts {
		return
	}
	for u := r.parent; u != ""; u = m.up[u] {
		if m.withdrawn[u] {
			delete(m.withdrawn, u)
		}
	}
}

func (m *rapidBRModel) answered(uuid string) (answered, ended bool) {
	for _, u := range m.subtree(uuid) {
		answered = answered || m.replies[u]
		ended = ended || m.ends[u]
	}
	return answered, ended
}

func (m *rapidBRModel) earlierPromptUnder(parent, exclude string) string {
	found := ""
	seen := map[string]bool{parent: true, exclude: true}
	queue := append([]string(nil), m.kids[parent]...)
	for len(queue) > 0 {
		u := queue[0]
		queue = queue[1:]
		if seen[u] || m.hidden[u] {
			continue
		}
		seen[u] = true
		if m.prompts[u] {
			found = u
			continue
		}
		if m.replies[u] || m.users[u] || m.compacts[u] {
			continue
		}
		queue = append(queue, m.kids[u]...)
	}
	return found
}

func (m *rapidBRModel) hideFrom(uuid string) []string {
	var newly []string
	for _, u := range m.subtree(uuid) {
		if !m.hidden[u] {
			m.hidden[u] = true
			newly = append(newly, u)
		}
	}
	return newly
}

func (m *rapidBRModel) add(n rapidBRNode) (drop bool, newly []string) {
	m.recs = append(m.recs, n)
	isPrompt := n.kind == "prompt"
	isReply := n.kind == "reply"
	isUser := n.kind == "prompt" || n.kind == "user"
	isSystem := n.kind == "system" || n.kind == "turnEnd" || n.kind == "compact"
	isTurnEnd := n.kind == "turnEnd"
	isCompact := n.kind == "compact"
	m.kids[n.parent] = append(m.kids[n.parent], n.uuid)
	if _, ok := m.up[n.uuid]; !ok {
		m.up[n.uuid] = n.parent
	}
	if isReply {
		m.replies[n.uuid] = true
	}
	if isUser {
		m.users[n.uuid] = true
	}
	if isPrompt {
		m.prompts[n.uuid] = true
	}
	if isCompact {
		m.compacts[n.uuid] = true
	}
	if isTurnEnd {
		m.ends[n.uuid] = true
	}
	if isSystem {
		m.systems[n.uuid] = true
	}
	if m.hidden[n.uuid] {
		return true, nil
	}
	m.goesOnFrom(n)
	if n.parent != "" && m.hidden[n.parent] {
		m.hidden[n.uuid] = true
		return true, nil
	}
	if isPrompt && n.parent == "" {
		if prev := m.lastRoot; prev != "" && prev != n.uuid && !m.hidden[prev] && m.takenBack(prev) {
			m.withdraw(prev)
		}
		m.lastRoot = n.uuid
	}
	if !(isPrompt || isSystem) || n.parent == "" {
		return false, nil
	}
	prev := m.last[n.parent]
	if prev == "" && isPrompt {
		prev = m.earlierPromptUnder(n.parent, n.uuid)
	}
	if isPrompt {
		m.last[n.parent] = n.uuid
	}
	if prev == "" || prev == n.uuid || m.hidden[prev] {
		return false, nil
	}
	if isPrompt && m.takenBack(prev) {
		m.withdraw(prev)
		return false, nil
	}
	answered, ended := m.answered(prev)
	if !answered || (!isPrompt && !ended) {
		return false, nil
	}
	m.roots[prev] = true
	return false, m.hideFrom(prev)
}

func rapidBRParent(rt *rapid.T, i int, branchy bool) string {
	if i == 0 || !branchy {
		return ""
	}
	if rapid.IntRange(0, 4).Draw(rt, fmt.Sprintf("rootPick%d", i)) == 0 {
		return ""
	}
	// Bias toward the latest nodes so sibling prompts and abandoned branches form often.
	if rapid.Bool().Draw(rt, fmt.Sprintf("recent%d", i)) {
		return fmt.Sprintf("n%d", rapid.IntRange(max(0, i-4), i-1).Draw(rt, fmt.Sprintf("parent%d", i)))
	}
	return fmt.Sprintf("n%d", rapid.IntRange(0, i-1).Draw(rt, fmt.Sprintf("parent%d", i)))
}

// TestRapidTranscriptBranchTreeModel compares branchTree.add with the comparison model on
// generated trees. Every iteration seeds sibling-conflict, take-back, headless-resume and root
// patterns before adding randomized lines, so abandonment, withdrawal and revocation branches
// are exercised at high frequency.
func TestRapidTranscriptBranchTreeModel(t *testing.T) {
	kinds := []string{"prompt", "prompt", "prompt", "reply", "reply", "user", "system", "turnEnd", "compact", "attachment"}
	rapid.Check(t, func(rt *rapid.T) {
		tree := &branchTree{}
		model := newRapidBRModel()
		seq := 0
		var allIDs []string
		var promptParents []string
		feed := func(uuid, parent, kind string) {
			node := rapidBRNode{uuid: uuid, parent: parent, kind: kind}
			gotDrop, gotNewly := tree.add(node.rec(seq))
			wantDrop, wantNewly := model.add(node)
			if gotDrop != wantDrop {
				rt.Fatalf("line %s (%s parent=%s): drop = %v, want %v", uuid, kind, parent, gotDrop, wantDrop)
			}
			if !sameRapidBRSet(gotNewly, wantNewly) {
				rt.Fatalf("line %s (%s parent=%s): newly hidden = %v, want %v", uuid, kind, parent, gotNewly, wantNewly)
			}
			if !sameRapidBRMap(tree.hidden, model.hidden) {
				rt.Fatalf("line %s (%s parent=%s): hidden = %v, want %v", uuid, kind, parent, tree.hidden, model.hidden)
			}
			if !sameRapidBRMap(tree.roots, model.roots) {
				rt.Fatalf("line %s (%s parent=%s): roots = %v, want %v", uuid, kind, parent, tree.roots, model.roots)
			}
			if !sameRapidBRMap(tree.withdrawn, model.withdrawn) {
				rt.Fatalf("line %s (%s parent=%s): withdrawn = %v, want %v", uuid, kind, parent, tree.withdrawn, model.withdrawn)
			}
			if !sameRapidBRStringMap(tree.last, model.last) {
				rt.Fatalf("line %s (%s parent=%s): last = %v, want %v", uuid, kind, parent, tree.last, model.last)
			}
			seq++
			allIDs = append(allIDs, uuid)
			if kind == "prompt" && parent != "" {
				promptParents = append(promptParents, parent)
			}
		}

		// Seed a sibling conflict: an answered prompt is abandoned when a later sibling arrives.
		feed("b0", "", "prompt")
		feed("b1", "b0", "reply")
		feed("p1", "b1", "prompt")
		feed("r1", "p1", "reply")
		feed("e1", "r1", "turnEnd")
		if rapid.Bool().Draw(rt, "siblingIsPrompt") {
			feed("p2", "b1", "prompt")
		} else {
			feed("p2", "b1", "system")
		}

		// Seed headless-resume traversal: a prompt under a metadata line below a reply is found
		// through earlierPromptUnder when a later sibling prompt attaches directly to the reply.
		feed("h0", "b0", "reply")
		feed("h1", "h0", "attachment")
		feed("h2", "h1", "prompt")
		feed("h3", "h2", "reply")
		feed("h4", "h0", "prompt")

		// Seed root and parented take-back: two bare sibling prompts withdraw the earlier one.
		if rapid.Bool().Draw(rt, "rootPair") {
			feed("w1", "", "prompt")
			feed("w2", "", "prompt")
		}
		feed("r2", "p2", "reply")
		feed("a1", "r2", "prompt")
		feed("a2", "r2", "prompt")

		n := rapid.IntRange(0, 10).Draw(rt, "tailN")
		for i := range n {
			uuid := fmt.Sprintf("t%d", i)
			kind := rapid.SampledFrom(kinds).Draw(rt, fmt.Sprintf("kind%d", i))
			var parent string
			switch {
			case kind == "prompt" && len(promptParents) > 0 && rapid.IntRange(0, 4).Draw(rt, fmt.Sprintf("sibling%d", i)) != 0:
				parent = promptParents[rapid.IntRange(0, len(promptParents)-1).Draw(rt, fmt.Sprintf("siblingParent%d", i))]
			case rapid.IntRange(0, 5).Draw(rt, fmt.Sprintf("rootPick%d", i)) == 0:
				parent = ""
			default:
				parent = allIDs[rapid.IntRange(0, len(allIDs)-1).Draw(rt, fmt.Sprintf("parent%d", i))]
			}
			feed(uuid, parent, kind)
		}
		// Structural invariants: hidden is downward closed, roots are hidden, visible lines have visible ancestry.
		for _, uuid := range allIDs {
			if tree.hidden[uuid] && !tree.roots[uuid] {
				parent := tree.up[uuid]
				if parent == "" || !tree.hidden[parent] {
					rt.Fatalf("hidden non-root %q has visible parent %q", uuid, parent)
				}
			}
			if tree.roots[uuid] && !tree.hidden[uuid] {
				rt.Fatalf("root %q is not hidden", uuid)
			}
			for _, desc := range tree.subtree(uuid) {
				if tree.hidden[uuid] && !tree.hidden[desc] {
					rt.Fatalf("hidden %q has visible descendant %q", uuid, desc)
				}
			}
		}
	})
}

func sameRapidBRSet(a []string, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	as, bs := slices.Clone(a), slices.Clone(b)
	slices.Sort(as)
	slices.Sort(bs)
	return slices.Equal(as, bs)
}

func sameRapidBRMap(a, b map[string]bool) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

func sameRapidBRStringMap(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if bv, ok := b[k]; !ok || bv != v {
			return false
		}
	}
	return true
}

// rapidBRWords mirrors the app's whitespace-free comparison form.
func rapidBRWords(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return -1
		}
		return r
	}, s)
}

type rapidBRPromptModel struct {
	uuid   string
	raw    string
	words  string
	listed bool
}

// TestRapidTranscriptRewindPromptRoundTrip checks ResolveRewindItem and AsListed against a prompt
// comparison model: occurrence and prompts-after counts include unlisted prompts, AsListed
// requires the target prompt to be listed and reports listedOccurrence/listedAfter over listed
// prompts only, and listed prompts round-trip to their listed position.
func TestRapidTranscriptRewindPromptRoundTrip(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(0, 8).Draw(rt, "n")
		var items []proto.Item
		var prompts []rapidBRPromptModel
		knownUUIDs := []string{}
		for k := range n {
			uuid := fmt.Sprintf("u%d", k)
			knownUUIDs = append(knownUUIDs, uuid)
			text := rapid.SampledFrom([]string{"alpha", "beta", "alpha beta", "beta  gamma", "gamma"}).Draw(rt, fmt.Sprintf("text%d", k))
			mode := rapid.SampledFrom([]string{"listed", "listed", "listed", "queued", "from", "wake", "withdrawn", "imageOnly", "assistant"}).Draw(rt, fmt.Sprintf("mode%d", k))
			switch mode {
			case "listed":
				text2 := ""
				if rapid.Bool().Draw(rt, fmt.Sprintf("secondPart%d", k)) {
					text2 = rapid.SampledFrom([]string{"more", "alpha", "beta"}).Draw(rt, fmt.Sprintf("text2_%d", k))
				}
				items = append(items, proto.Item{ID: uuid + "#0", Role: "user", Kind: proto.KindText, Text: text})
				raw := text
				if text2 != "" {
					items = append(items, proto.Item{ID: uuid + "#1", Role: "user", Kind: proto.KindText, Text: text2})
					raw = text + "\n" + text2
				}
				if rapid.Bool().Draw(rt, fmt.Sprintf("imagePart%d", k)) {
					items = append(items, proto.Item{ID: uuid + "#img", Role: "user", Kind: proto.KindImage})
				}
				prompts = append(prompts, rapidBRPromptModel{uuid: uuid, raw: raw, words: rapidBRWords(raw), listed: true})
			case "imageOnly":
				items = append(items, proto.Item{ID: uuid + "#0", Role: "user", Kind: proto.KindImage})
				prompts = append(prompts, rapidBRPromptModel{uuid: uuid, raw: "", words: "", listed: true})
			case "queued":
				items = append(items, proto.Item{ID: uuid + "#0", Role: "user", Kind: proto.KindText, Text: text, Queued: true})
			case "from":
				items = append(items, proto.Item{ID: uuid + "#0", Role: "user", Kind: proto.KindText, Text: text, From: "peer"})
				prompts = append(prompts, rapidBRPromptModel{uuid: uuid, raw: text, words: rapidBRWords(text), listed: false})
			case "wake":
				items = append(items, proto.Item{ID: uuid + "#0", Role: "user", Kind: proto.KindText, Text: text, Wake: true})
				prompts = append(prompts, rapidBRPromptModel{uuid: uuid, raw: text, words: rapidBRWords(text), listed: false})
			case "withdrawn":
				items = append(items, proto.Item{ID: uuid + "#0", Role: "user", Kind: proto.KindText, Text: text, Withdrawn: true})
				prompts = append(prompts, rapidBRPromptModel{uuid: uuid, raw: text, words: rapidBRWords(text), listed: false})
			default: // assistant item does not enter the prompt list
				items = append(items, proto.Item{ID: uuid + "#0", Role: "assistant", Kind: proto.KindText, Text: text})
			}
		}
		file := &File{items: items}

		resolveWanted := func(wantUUID string) (string, int, int, string, bool, bool) {
			at := -1
			for i := len(prompts) - 1; i >= 0; i-- {
				if prompts[i].uuid == wantUUID {
					at = i
					break
				}
			}
			if at < 0 {
				found := false
				for _, it := range items {
					if uuidOf(it.ID) == wantUUID {
						found = true
						break
					}
				}
				return "", 0, 0, "", false, found
			}
			p := prompts[at]
			if !p.listed || p.words == "" {
				return "", 0, 0, p.uuid, false, true
			}
			occ := 1
			for _, later := range prompts[at+1:] {
				if later.words == p.words {
					occ++
				}
			}
			return p.raw, occ, len(prompts) - 1 - at, p.uuid, true, true
		}
		asListedWanted := func(prompt string, occurrence, after int) (int, int, bool) {
			want := rapidBRWords(prompt)
			if want == "" || occurrence < 1 || after < 0 {
				return 0, 0, false
			}
			at, seen := -1, 0
			for i := len(prompts) - 1; i >= 0; i-- {
				if prompts[i].words != want {
					continue
				}
				seen++
				if seen == occurrence {
					at = i
					break
				}
			}
			if at < 0 || len(prompts)-1-at != after || !prompts[at].listed {
				return 0, 0, false
			}
			listedOcc, listedAfter := 1, 0
			for _, later := range prompts[at+1:] {
				if !later.listed {
					continue
				}
				listedAfter++
				if later.words == want {
					listedOcc++
				}
			}
			return listedOcc, listedAfter, true
		}

		// Resolve every known uuid plus a missing one.
		targets := append(append([]string(nil), knownUUIDs...), "missing")
		for _, uuid := range targets {
			targetID := uuid + "#0"
			if rapid.Bool().Draw(rt, fmt.Sprintf("spaceID%s", uuid)) {
				targetID = "  " + targetID + "  "
			}
			gotPrompt, gotOcc, gotAfter, gotUUID, gotListed, gotFound := file.ResolveRewindItem(targetID)
			wantPrompt, wantOcc, wantAfter, wantUUID, wantListed, wantFound := resolveWanted(uuid)
			if gotPrompt != wantPrompt || gotOcc != wantOcc || gotAfter != wantAfter ||
				gotUUID != wantUUID || gotListed != wantListed || gotFound != wantFound {
				rt.Fatalf("ResolveRewindItem(%q) = (%q,%d,%d,%q,%v,%v), want (%q,%d,%d,%q,%v,%v)",
					targetID, gotPrompt, gotOcc, gotAfter, gotUUID, gotListed, gotFound,
					wantPrompt, wantOcc, wantAfter, wantUUID, wantListed, wantFound)
			}
		}

		// AsListed over listed, unlisted and random inputs.
		inputs := len(prompts) + 3
		for i := range inputs {
			var prompt string
			occ := rapid.IntRange(0, 3).Draw(rt, fmt.Sprintf("asOcc%d", i))
			after := rapid.IntRange(-1, len(prompts)+1).Draw(rt, fmt.Sprintf("asAfter%d", i))
			if i < len(prompts) {
				prompt = prompts[i].raw
				if rapid.Bool().Draw(rt, fmt.Sprintf("useRealOcc%d", i)) {
					occurrence, trailing := 1, len(prompts)-1-i
					for _, later := range prompts[i+1:] {
						if later.words == prompts[i].words {
							occurrence++
						}
					}
					occ, after = occurrence, trailing
				}
			} else {
				prompt = rapid.SampledFrom([]string{"", "   ", "alpha", "unknown words"}).Draw(rt, fmt.Sprintf("asPrompt%d", i))
			}
			gotOcc, gotAfter, gotOK := file.AsListed(prompt, occ, after)
			wantOcc, wantAfter, wantOK := asListedWanted(prompt, occ, after)
			if gotOK != wantOK || (wantOK && (gotOcc != wantOcc || gotAfter != wantAfter)) {
				rt.Fatalf("AsListed(%q,%d,%d) = (%d,%d,%v), want (%d,%d,%v)",
					prompt, occ, after, gotOcc, gotAfter, gotOK, wantOcc, wantAfter, wantOK)
			}
		}

		// Listed prompts with words round-trip through Resolve then AsListed.
		for i, p := range prompts {
			if !p.listed || p.words == "" {
				continue
			}
			itemID := p.uuid + "#0"
			prompt, occ, after, _, listed, found := file.ResolveRewindItem(itemID)
			if !found || !listed {
				rt.Fatalf("prompt %d (%s) did not resolve as listed: found=%v listed=%v", i, p.uuid, found, listed)
			}
			gotOcc, gotAfter, ok := file.AsListed(prompt, occ, after)
			wantOcc, wantAfter, wantOK := asListedWanted(prompt, occ, after)
			if ok != wantOK || (wantOK && (gotOcc != wantOcc || gotAfter != wantAfter)) {
				rt.Fatalf("round trip %q: AsListed = (%d,%d,%v), want (%d,%d,%v)", prompt, gotOcc, gotAfter, ok, wantOcc, wantAfter, wantOK)
			}
		}
	})
}

// TestRapidTranscriptManualRewindAndRevocation checks File.RewoundAt: a hidden target is refused,
// rewinding marks and hides the subtree and drops its items, rebuilding keeps the mark without
// revoking the root for already-marked lines, and a later prompt or reply under the hidden root
// revokes it while an attachment does not.
func TestRapidTranscriptManualRewindAndRevocation(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		type node struct{ uuid, parent, kind string }
		nodes := []node{
			{"b0", "", "prompt"}, {"b1", "b0", "reply"},
			{"a1", "b1", "prompt"}, {"ar1", "a1", "reply"}, {"ae1", "ar1", "turnEnd"},
			{"a2", "b1", "prompt"}, {"ar2", "a2", "reply"}, {"ae2", "ar2", "turnEnd"},
			{"a3", "b1", "prompt"}, {"ar3", "a3", "reply"},
		}
		tree := &branchTree{}
		var items []proto.Item
		for i, n := range nodes {
			rec := rapidBRNode{uuid: n.uuid, parent: n.parent, kind: n.kind}.rec(i)
			tree.add(rec)
			switch n.kind {
			case "prompt":
				items = append(items, proto.Item{ID: n.uuid + "#0", Seq: i + 1, Role: "user", Kind: proto.KindText, Text: "prompt " + n.uuid})
			case "reply":
				items = append(items, proto.Item{ID: n.uuid + "#0", Seq: i + 1, Role: "assistant", Kind: proto.KindText, Text: "reply " + n.uuid})
			}
		}
		file := &File{items: items, tree: tree, lines: len(nodes)}
		if _, ok := file.RewoundAt("a1"); ok {
			rt.Fatal("RewoundAt accepted an already hidden branch root")
		}
		if _, ok := file.RewoundAt("missing"); ok {
			rt.Fatal("RewoundAt accepted a missing uuid")
		}
		if _, ok := file.RewoundAt("a3"); !ok {
			rt.Fatal("RewoundAt(a3) failed for a visible prompt")
		}
		if !tree.manual["a3"] || !tree.marked["a3"] || !tree.marked["ar3"] {
			rt.Fatalf("manual/marked after rewind = %v / %v", tree.manual, tree.marked)
		}
		if !tree.hidden["a3"] || !tree.hidden["ar3"] || !tree.roots["a3"] {
			rt.Fatalf("hidden/roots after rewind = %v / %v", tree.hidden, tree.roots)
		}
		for _, it := range file.items {
			if uuidOf(it.ID) == "a3" || uuidOf(it.ID) == "ar3" {
				rt.Fatalf("rewound item %q was not removed", it.ID)
			}
		}
		if len(file.items) != len(items)-2 {
			rt.Fatalf("items len after rewind = %d, want %d", len(file.items), len(items)-2)
		}
		if _, ok := file.RewoundAt("a3"); ok {
			rt.Fatal("RewoundAt repeated on a hidden root")
		}

		// Rebuild: the manual root and marked lines stay hidden without revoking the root.
		rebuilt := tree.kept()
		for i, n := range nodes {
			rebuilt.add(rapidBRNode{uuid: n.uuid, parent: n.parent, kind: n.kind}.rec(i))
		}
		if len(rebuilt.revoked) != 0 {
			rt.Fatalf("rebuild revoked marked root: %v", rebuilt.revoked)
		}
		if !rebuilt.hidden["a3"] || !rebuilt.hidden["ar3"] || !rebuilt.roots["a3"] {
			rt.Fatalf("rebuilt hidden/roots = %v / %v", rebuilt.hidden, rebuilt.roots)
		}
		kind := rapid.SampledFrom([]string{"prompt", "reply", "attachment", "system"}).Draw(rt, "newKind")
		drop, _ := rebuilt.add(rapidBRNode{uuid: "new", parent: "ar3", kind: kind}.rec(len(nodes)))
		if !drop || !rebuilt.hidden["new"] {
			rt.Fatalf("line under hidden manual root: drop=%v hidden=%v", drop, rebuilt.hidden["new"])
		}
		wantRevoke := kind == "prompt" || kind == "reply"
		gotRevoke := slices.Contains(rebuilt.revoked, "a3")
		if gotRevoke != wantRevoke {
			rt.Fatalf("kind %s revoked=%v, want %v (revoked=%v)", kind, gotRevoke, wantRevoke, rebuilt.revoked)
		}
	})
}
