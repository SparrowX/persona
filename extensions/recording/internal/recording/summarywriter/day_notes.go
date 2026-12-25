package summarywriter

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/recapalgo"
	"github.com/nwverse/persona/sdk/go/kbdoc"
)

// recapNotesFile holds the notes of an all-day recording's hours, in the form both writers share: whoever writes the
// recap, a restart or a change of writer costs no hour again.
const recapNotesFile = "recap_notes.json"

type notesDoc struct {
	Base         int64          `json:"base"`
	SpeakersHash string         `json:"speakers_hash,omitempty"`
	Chunks       []chunkNoteDoc `json:"chunks"`
}

type chunkNoteDoc struct {
	Hash     string         `json:"hash"`
	FromN    int            `json:"from_n"`
	ToN      int            `json:"to_n"`
	Noted    bool           `json:"noted,omitempty"`
	Summary  string         `json:"summary,omitempty"`
	Entries  []noteEntryDoc `json:"entries,omitempty"`
	Actions  []noteItemDoc  `json:"actions,omitempty"`
	Base     int64          `json:"base,omitempty"`
	Fails    int            `json:"fails,omitempty"`
	Timeouts int            `json:"timeouts,omitempty"`
	RetryAt  time.Time      `json:"retry_at,omitzero"`
}

type noteEntryDoc struct {
	FromLine int           `json:"from_line"`
	ToLine   int           `json:"to_line"`
	Kind     string        `json:"kind"`
	Title    string        `json:"title"`
	Points   []noteItemDoc `json:"points"`
}

type noteItemDoc struct {
	Line    int    `json:"line"`
	Text    string `json:"text"`
	Who     string `json:"who,omitempty"`
	By      string `json:"by,omitempty"`
	DueDate string `json:"due_date,omitempty"`
	Speaker string `json:"speaker,omitempty"`
}

func notesFromDoc(d notesDoc) recapalgo.Notes {
	n := recapalgo.Notes{Base: d.Base, SpeakersHash: d.SpeakersHash}
	for _, c := range d.Chunks {
		out := recapalgo.ChunkNote{Hash: c.Hash, FromN: c.FromN, ToN: c.ToN, Noted: c.Noted, Summary: c.Summary, Base: c.Base, Fails: c.Fails, Timeouts: c.Timeouts, RetryAt: c.RetryAt}
		for _, e := range c.Entries {
			en := recapalgo.NoteEntry{FromLine: e.FromLine, ToLine: e.ToLine, Kind: recapalgo.EntryKind(e.Kind), Title: e.Title}
			for _, p := range e.Points {
				en.Points = append(en.Points, recapalgo.NoteItem(p))
			}
			out.Entries = append(out.Entries, en)
		}
		for _, a := range c.Actions {
			out.Actions = append(out.Actions, recapalgo.NoteItem(a))
		}
		n.Chunks = append(n.Chunks, out)
	}
	return n
}

func notesToDoc(n recapalgo.Notes) notesDoc {
	d := notesDoc{Base: n.Base, SpeakersHash: n.SpeakersHash, Chunks: []chunkNoteDoc{}}
	for _, c := range n.Chunks {
		out := chunkNoteDoc{Hash: c.Hash, FromN: c.FromN, ToN: c.ToN, Noted: c.Noted, Summary: c.Summary, Base: c.Base, Fails: c.Fails, Timeouts: c.Timeouts, RetryAt: c.RetryAt}
		for _, e := range c.Entries {
			en := noteEntryDoc{FromLine: e.FromLine, ToLine: e.ToLine, Kind: string(e.Kind), Title: e.Title, Points: []noteItemDoc{}}
			for _, p := range e.Points {
				en.Points = append(en.Points, noteItemDoc(p))
			}
			out.Entries = append(out.Entries, en)
		}
		for _, a := range c.Actions {
			out.Actions = append(out.Actions, noteItemDoc(a))
		}
		d.Chunks = append(d.Chunks, out)
	}
	return d
}

// notesStore is the part of the host's port that holds the notes.
type notesStore interface {
	AuxRead(ctx context.Context, id, file string) (bool, []byte, string, error)
	AuxWrite(ctx context.Context, id, file string, data []byte, expectedSHA string, createOnly bool) (string, int, error)
}

// heldNotes are the notes of the recordings whose host keeps no such file (an older one): they last as long as the
// process, so every hour is still read once. The zero value is ready to use.
type heldNotes struct {
	mu    sync.Mutex
	notes map[kbdoc.DomainID]recapalgo.Notes
}

func (h *heldNotes) get(id kbdoc.DomainID) recapalgo.Notes {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := h.notes[id]
	n.Chunks = slices.Clone(n.Chunks)
	return n
}

func (h *heldNotes) put(id kbdoc.DomainID, n recapalgo.Notes) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.notes == nil {
		h.notes = map[kbdoc.DomainID]recapalgo.Notes{}
	}
	n.Chunks = slices.Clone(n.Chunks)
	h.notes[id] = n
}

func (h *heldNotes) drop(id kbdoc.DomainID) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.notes, id)
}

func (h *heldNotes) only(there []kbdoc.DomainID) {
	h.mu.Lock()
	defer h.mu.Unlock()
	maps.DeleteFunc(h.notes, func(id kbdoc.DomainID, _ recapalgo.Notes) bool { return !slices.Contains(there, id) })
}

// readDayNotes are recording id's notes: empty without any, or when they cannot be understood (made again). sha says
// which file they came from, "" for none.
func (s *Service) readDayNotes(ctx context.Context, id kbdoc.DomainID) (n recapalgo.Notes, sha string, err error) {
	st, ok := s.store.(notesStore)
	if !ok {
		return s.notesHeld.get(id), "", nil
	}
	found, raw, sha, err := st.AuxRead(ctx, string(id), recapNotesFile)
	if err != nil {
		if kbdoc.ErrorCodeOf(err) == kbdoc.CodeInvalidParams { // an older host keeps no such file
			return s.notesHeld.get(id), "", nil
		}
		return recapalgo.Notes{}, "", err
	}
	if !found { // the host began to take the file while this process held them
		return s.notesHeld.get(id), sha, nil
	}
	var d notesDoc
	if json.Unmarshal(raw, &d) != nil || d.SpeakersHash != "" { // those of a named speaker's labels are not ours to read
		return recapalgo.Notes{}, sha, nil
	}
	return notesFromDoc(d), sha, nil
}

// changeDayNotes changes recording id's notes with fn and keeps those of the hours it has now, none when it has no text
// left, as long as the recording still has base.
func (s *Service) changeDayNotes(ctx context.Context, id kbdoc.DomainID, base int64, hours []recapalgo.Chunk, fn func(*recapalgo.Notes)) (recapalgo.Notes, error) {
	return s.rewriteDayNotes(ctx, id, base, func(n *recapalgo.Notes) {
		fn(n)
		n.Base = base
		n.Chunks = slices.DeleteFunc(n.Chunks, func(c recapalgo.ChunkNote) bool {
			return !slices.ContainsFunc(hours, func(h recapalgo.Chunk) bool { return h.Hash == c.Hash })
		})
	})
}

func (s *Service) rewriteDayNotes(ctx context.Context, id kbdoc.DomainID, base int64, fn func(*recapalgo.Notes)) (recapalgo.Notes, error) {
	var last error
	for range s.casAttempts {
		n, sha, err := s.readDayNotes(ctx, id)
		if err != nil {
			return n, err
		}
		before, _ := json.Marshal(notesToDoc(n))
		fn(&n)
		raw, err := json.Marshal(notesToDoc(n))
		if err != nil {
			return n, err
		}
		if string(before) == string(raw) {
			return n, nil
		}
		m, _, exists, err := s.loadMeta(ctx, id)
		if err != nil {
			return n, err
		}
		if !exists || m.Trimmed() || m.Base != base {
			return n, errDayChanged
		}
		st, ok := s.store.(notesStore)
		if ok {
			if _, _, last = st.AuxWrite(ctx, string(id), recapNotesFile, append(raw, '\n'), sha, sha == ""); last == nil {
				s.notesHeld.drop(id)
				return n, nil
			}
		}
		if !ok || kbdoc.ErrorCodeOf(last) == kbdoc.CodeInvalidParams {
			s.notesHeld.put(id, n)
			return n, nil
		}
		if kbdoc.ErrorCodeOf(last) != kbdoc.CodeConflict {
			return n, last
		}
	}
	return recapalgo.Notes{}, last
}

// retryDayNotes has the hours the model gave up on, or that wait, read afresh: the owner asked again.
func (s *Service) retryDayNotes(ctx context.Context, id kbdoc.DomainID, base int64) error {
	_, err := s.rewriteDayNotes(ctx, id, base, func(n *recapalgo.Notes) {
		n.Chunks = slices.DeleteFunc(n.Chunks, func(c recapalgo.ChunkNote) bool { return !c.Noted })
	})
	if errors.Is(err, errDayChanged) {
		return nil
	}
	return err
}
