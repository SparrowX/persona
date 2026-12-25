package signals

import (
	"fmt"
	"sort"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/hubapi"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// hit is one position the cheap screen flagged.
type hit struct {
	Signal string
	Ref    string   // the session's ref; "todos/<id>" or "asks/<day>" when there is no session to read
	sess   *session // nil: nothing to dig
	Seq    int
	What   string // what matched: a word, a count (never the content)
}

// signalOrder: when hits of one session are too many, these come first.
var signalOrder = []string{entry.SigCorrection, entry.SigExplicit, entry.SigAskInfra, entry.SigRepeat, entry.SigRetry,
	entry.SigStuck, entry.SigBlocked, entry.SigPraise, entry.SigRework}

const (
	hitsPerSession = 8
	hitGap         = 2 // hits closer than this many seqs are one place
	// sigRepeatMinConsecutive is the minimum error count in one fold before a
	// bare object mention re-fires SigRepeat. A single error only fires when it
	// matches an established contract fingerprint, stopping the SigRepeat
	// snowball that re-flagged every first failure touching a known tool.
	sigRepeatMinConsecutive = 2
)

// screen finds the day's friction without a model: the ledger's corrections; the user's approval and standing
// instructions; the AI's questions about machines, ports, accounts and tools; the agent saying it is stuck; notices of
// blocked actions; folds with errors (when the hub supplies fold metadata), or with errors touching a known ② object; permission cards;
// reopened to-dos and interrupted sessions. K17 "wide" loosens the fold and question conditions; it never reads more
// than the folded pages.
func screen(g *gathered, st *store.State, words map[string][]string, corrections []entry.Correction) []hit {
	wide := entry.Switch(st.Switches, entry.K17DigScope) == "wide"
	objects := knownObjects(st)
	// Contract fingerprints are established tool-pitfall anchors (a durable fix,
	// a recorded pitfall, or a user edit). A single first error that matches one
	// is still worth surfacing; a bare object mention is not enough.
	contracts := knownContractObjects(st)
	var out []hit
	for _, c := range corrections {
		if s := g.session(c.Ref); s != nil {
			out = append(out, hit{Signal: entry.SigCorrection, Ref: s.Ref, sess: s, Seq: c.Seq, What: "correction " + c.ID})
		}
	}
	for _, s := range g.Sessions {
		for _, it := range s.Items {
			if !s.inDay(it) {
				continue
			}
			add := func(sig, what string) {
				out = append(out, hit{Signal: sig, Ref: s.Ref, sess: s, Seq: it.Seq, What: what})
			}
			switch it.Kind {
			case kUser:
				if w := match(entry.SigExplicit, it.Text, words); w != "" {
					add(entry.SigExplicit, w)
				} else if w := match(entry.SigPraise, it.Text, words); w != "" {
					add(entry.SigPraise, w)
				}
			case kAgent:
				if w := match(entry.SigAskInfra, it.Text, words); w != "" && (wide || containsAny(it.Text, questionMarks)) {
					add(entry.SigAskInfra, w)
				} else if w := match(entry.SigStuck, it.Text, words); w != "" {
					add(entry.SigStuck, w)
				}
			case kNotice:
				if w := match(entry.SigBlocked, it.Text, words); w != "" {
					add(entry.SigBlocked, w)
				}
			case kFold:
				f := it.Fold
				if f == nil || !f.Known || f.Errors == 0 {
					continue // unknown is not "no errors"; it is counted (foldsUnknown), not guessed
				}
				obj := touches(f, objects)
				contract := touches(f, contracts)
				switch {
				case f.Errors >= sigRepeatMinConsecutive && obj != "":
					// Repeated failures (>=2) on a known object recover the repeat signal.
					add(entry.SigRepeat, fmt.Sprintf("%d errors, %s", f.Errors, obj))
				case contract != "":
					// A single first error matching an existing contract fingerprint
					// is expanded once; this is the precise antidote path.
					add(entry.SigRepeat, fmt.Sprintf("contract %s", contract))
				case f.Errors >= sigRepeatMinConsecutive:
					// Unknown object / no contract: repeated errors stay a retry
					// signal and must not be upgraded to SigRepeat (snowball guard).
					add(entry.SigRetry, fmt.Sprintf("%d errors in %d calls", f.Errors, f.Calls))
				case f.Calls >= 2 || wide:
					add(entry.SigRetry, fmt.Sprintf("%d errors in %d calls", f.Errors, f.Calls))
				}
			}
		}
		if (s.Ended == "interrupted" || s.Ended == "timeout") && len(s.Items) > 0 && s.Updated.Before(s.end) {
			last := s.Items[len(s.Items)-1]
			out = append(out, hit{Signal: entry.SigRework, Ref: s.Ref, sess: s, Seq: last.Seq, What: "session " + s.Ended})
		}
	}
	for _, c := range g.Cards {
		s := g.cardSession(c)
		h := hit{Ref: "asks/" + g.Day, sess: s, Seq: g.seqAt(s, c)}
		if s != nil {
			h.Ref = s.Ref
		}
		switch {
		case strings.Contains(strings.ToLower(c.Kind), "permission"):
			h.Signal, h.What = entry.SigBlocked, "permission card"
		case match(entry.SigAskInfra, c.Question, words) != "":
			h.Signal, h.What = entry.SigAskInfra, "card: "+match(entry.SigAskInfra, c.Question, words)
		default:
			continue
		}
		out = append(out, h)
	}
	for _, t := range g.Todos {
		if t.Reopened > 0 {
			out = append(out, hit{Signal: entry.SigRework, Ref: "todos/" + t.ID, What: fmt.Sprintf("reopened %d", t.Reopened)})
		}
	}
	return thin(out)
}

// thin keeps one hit per place and at most hitsPerSession per session, by signalOrder.
func thin(hits []hit) []hit {
	rank := map[string]int{}
	for i, s := range signalOrder {
		rank[s] = i
	}
	sort.SliceStable(hits, func(i, j int) bool {
		if hits[i].Ref != hits[j].Ref {
			return hits[i].Ref < hits[j].Ref
		}
		return rank[hits[i].Signal] < rank[hits[j].Signal]
	})
	var out []hit
	per := map[string]int{}
	for _, h := range hits {
		if h.sess != nil {
			dup := false
			for _, k := range out {
				if k.Ref == h.Ref && abs(k.Seq-h.Seq) <= hitGap {
					dup = true
					break
				}
			}
			if dup || per[h.Ref] >= hitsPerSession {
				continue
			}
			per[h.Ref]++
		}
		out = append(out, h)
	}
	return out
}

func abs(x int) int {
	if x < 0 {
		return -x
	}
	return x
}

// knownObjects are the machines and tools ② entries are about (lower case, ≥3 characters).
func knownObjects(st *store.State) []string {
	var out []string
	for _, e := range st.Entries {
		if e.Facet != entry.Tools || !e.Live() {
			continue
		}
		names := []string{e.Object}
		for _, sc := range e.Scopes {
			if sc.Kind == entry.ScopeObject {
				names = append(names, sc.Name)
			}
		}
		for _, n := range names {
			if n = strings.ToLower(strings.TrimSpace(n)); len(n) >= 3 {
				out = append(out, n)
			}
		}
	}
	return uniq(out)
}

// knownContractObjects returns the tool/host anchors that carry an established
// contract: a substantive fix, a user edit, or a pinned rule. A pitfall note
// alone is not a verified contract. A first error touching one of these is a
// precise contract-fingerprint hit rather than a speculative repeat.
func knownContractObjects(st *store.State) []string {
	var out []string
	for _, e := range st.Entries {
		if e.Facet != entry.Tools || !e.Live() {
			continue
		}
		// A contract fingerprint needs a substantive antidote or user
		// authority; a pitfall note alone is not a verified contract.
		if strings.TrimSpace(e.Fix) == "" && e.User == nil && !e.Pinned {
			continue
		}
		names := []string{e.Object}
		for _, sc := range e.Scopes {
			if sc.Kind == entry.ScopeObject {
				names = append(names, sc.Name)
			}
		}
		for _, n := range names {
			n = strings.ToLower(strings.TrimSpace(n))
			if len(n) < 3 {
				continue
			}
			// Persona's own MCP protocol/parameter errors are handled platform
			// side and must never act as a local contract fingerprint.
			if strings.Contains(n, "mcp:persona") || strings.Contains(n, "persona_tool") ||
				strings.Contains(n, "report_to_supervisor") {
				continue
			}
			out = append(out, n)
		}
	}
	return uniq(out)
}

// touches says which known object a fold's tool names or files name.
func touches(f *hubapi.Fold, objects []string) string {
	for _, o := range objects {
		for _, x := range append(append([]string(nil), f.Tools...), f.Files...) {
			if strings.Contains(strings.ToLower(x), o) {
				return o
			}
		}
	}
	return ""
}

// cardSession is the session a card was asked in, when it is among the day's.
func (g *gathered) cardSession(c hubapi.Interaction) *session {
	if c.Session == "" {
		return nil
	}
	for _, s := range g.Sessions {
		if s.ID == c.Session && (c.Machine == "" || s.Machine == c.Machine) {
			return s
		}
	}
	return nil
}

// seqAt is the seq of the last item of s at or before the card's time.
func (g *gathered) seqAt(s *session, c hubapi.Interaction) int {
	if s == nil {
		return 0
	}
	seq := 0
	for _, it := range s.Items {
		if it.At.After(c.At) {
			break
		}
		seq = it.Seq
	}
	return seq
}
