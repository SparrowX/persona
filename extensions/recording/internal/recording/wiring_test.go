package recordingext

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/audioport"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/docwriter"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/kbport"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/materialalgo"
	matwire "github.com/nwverse/persona-extensions/extensions/recording/internal/recording/materialalgo/wire"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/transcribeport"
	"github.com/nwverse/persona/sdk/go/kbdoc"
)

// bridgeFake is the host behind the bridge socket as far as an all-day recording needs it: one record, its files, the
// owner's settings and a model that quotes the first line it is given. notesRefused is a host from before the notes.
type bridgeFake struct {
	mu           sync.Mutex
	rev          int64
	parts        map[kbdoc.DocKind][]byte
	files        map[string][]byte
	asked        []string
	told         []string
	notesRefused bool
}

const wiredDay = "0f8fad5b-d9cb-469f-a165-70867728950e"

func (h *bridgeFake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	defer h.mu.Unlock()
	answer := func(v any) { _ = json.NewEncoder(w).Encode(v) }
	refuse := func(status int, code kbdoc.ErrorCode) {
		w.WriteHeader(status)
		answer(map[string]any{"error": code, "field": "file", "message": "no"})
	}
	snapshot := func() kbdoc.Snapshot {
		s := kbdoc.Snapshot{DomainID: wiredDay, Revision: h.rev}
		for kind, raw := range h.parts {
			s.Parts = append(s.Parts, kbdoc.DocPart{Kind: kind, Content: raw})
		}
		return s
	}
	var in struct {
		File        string        `json:"file"`
		Kind        kbdoc.DocKind `json:"kind"`
		Data        []byte        `json:"data"`
		ExpectedSHA string        `json:"expected_sha256"`
		Input       struct {
			System   string `json:"system"`
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
		} `json:"input"`
	}
	var body json.RawMessage
	_ = json.NewDecoder(r.Body).Decode(&body)
	_ = json.Unmarshal(body, &in)
	switch strings.TrimPrefix(r.URL.Path, "/recording/kbdoc") {
	case "/session/policy-snapshot":
		answer(map[string]any{"owner": map[string]string{"zone": "Asia/Tokyo", "name": "Ada", "language": "en", "evening": "20:15"}})
	case "/session/assigned-model":
		h.asked = append(h.asked, in.Input.System+"\n"+in.Input.Messages[0].Content)
		entry := `[{"from_line":1,"to_line":1,"kind":"outside","title":"The secret plan","points":[{"text":"The secret plan","line":1}]}]`
		answer(map[string]any{"json": json.RawMessage(`{"summary":"The secret plan.","entries":` + entry + `,"timeline":` + entry + `,"actions":[]}`)})
	case "/session/deliver":
		var d struct {
			Key          string   `json:"occurrence_key"`
			Destinations []string `json:"destinations"`
		}
		_ = json.Unmarshal(body, &d)
		h.told = append(h.told, d.Key)
		results := []map[string]string{}
		for _, to := range d.Destinations {
			results = append(results, map[string]string{"destination": to, "state": "sent"})
		}
		answer(map[string]any{"accepted": true, "results": results})
	case "/list":
		if h.rev == 0 {
			answer(kbdoc.ListPage{})
			return
		}
		answer(kbdoc.ListPage{Items: []kbdoc.Snapshot{{DomainID: wiredDay, Revision: h.rev}}})
	case "/read-snapshot":
		if h.rev == 0 {
			refuse(http.StatusNotFound, kbdoc.CodeNotFound)
			return
		}
		answer(snapshot())
	case "/read-part":
		if h.parts[in.Kind] == nil {
			refuse(http.StatusNotFound, kbdoc.CodeNotFound)
			return
		}
		answer(kbdoc.DocPart{Kind: in.Kind, Content: h.parts[in.Kind]})
	case "/commit":
		var c kbdoc.Commit
		_ = json.Unmarshal(body, &c)
		if c.BaseRevision != h.rev {
			refuse(http.StatusConflict, kbdoc.CodeConflict)
			return
		}
		h.rev++
		for _, p := range c.Docs {
			h.parts[p.Kind] = p.Content
		}
		for _, k := range c.DeleteDocs {
			delete(h.parts, k)
		}
		answer(kbdoc.CommitReceipt{DomainID: wiredDay, Revision: h.rev})
	case "/aux/read", "/aux/write":
		if in.File == "recap_notes.json" && h.notesRefused {
			refuse(http.StatusBadRequest, kbdoc.CodeInvalidParams)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/write") {
			h.files[in.File] = in.Data
		}
		data, found := h.files[in.File]
		answer(map[string]any{"found": found, "data": data, "sha256": fmt.Sprintf("%x", sha256.Sum256(data)), "bytes": len(data)})
	default:
		refuse(http.StatusNotFound, kbdoc.CodeNotFound)
	}
}

// The program as production builds it: its background round goes by the owner the host names, reads every hour of an
// all-day recording once, also with a host that keeps no notes, and what the owner takes out of the recording leaves
// its recap in the same save.
func TestTheProgramWritesAnAllDayRecap(t *testing.T) {
	for _, older := range []bool{false, true} {
		t.Run(fmt.Sprintf("a host without notes %t", older), func(t *testing.T) {
			dir, err := os.MkdirTemp("", "rec") // a socket's path must be short
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.RemoveAll(dir) })
			host := &bridgeFake{parts: map[kbdoc.DocKind][]byte{}, files: map[string][]byte{}, notesRefused: older}
			socket := filepath.Join(dir, "s")
			ln, err := net.Listen("unix", socket)
			if err != nil {
				t.Fatal(err)
			}
			srv := &http.Server{Handler: host}
			go func() { _ = srv.Serve(ln) }()
			t.Cleanup(func() { _ = srv.Close() })
			for _, env := range [][2]string{{kbport.EnvSocket, kbport.EnvToken}, {audioport.EnvSocket, audioport.EnvToken}, {transcribeport.EnvSocket, transcribeport.EnvToken}} {
				t.Setenv(env[0], socket)
				t.Setenv(env[1], "grant")
			}
			app, err := newRuntimeApp(nil, "token")
			if err != nil {
				t.Fatal(err)
			}
			start := time.Now().Add(-6 * time.Hour).Truncate(time.Hour)
			put := func(revision int64, hours ...int) {
				u := materialalgo.Upload{Revision: revision, StartedAt: start, Device: "phone", Kind: materialalgo.KindDay, Language: "en-US",
					Day: start.UTC().Format(time.DateOnly), Part: 1, Coverage: &matwire.Coverage{To: 4 * 3600}}
				for _, h := range hours {
					u.Segments = append(u.Segments, materialalgo.Segment{Start: float64(h * 3600), End: float64(h*3600 + 30), Text: fmt.Sprintf("The secret plan, part %d", h)})
				}
				if _, err := app.docs.PutRecording(t.Context(), docwriter.PutRecordingRequest{ID: wiredDay, Upload: u, Duration: 4 * 3600, Complete: true}); err != nil {
					t.Fatal(err)
				}
			}
			recap := func() string {
				host.mu.Lock()
				defer host.mu.Unlock()
				return string(host.parts[kbdoc.DocRecap])
			}
			put(1, 0, 1, 2)
			for range 3 {
				app.background.run(t.Context())
			}
			if len(host.asked) != 4 || !strings.Contains(recap(), "The secret plan") {
				t.Fatalf("%d questions, want one for each of three hours and one for the day; recap %q", len(host.asked), recap())
			}
			if want := "day_recap_" + start.UTC().Format(time.DateOnly); len(host.told) != 1 || host.told[0] != want {
				t.Errorf("notices %q, want one, %s", host.told, want)
			}
			tokyo, _ := time.LoadLocation("Asia/Tokyo")
			if q := host.asked[0]; !strings.Contains(q, "Ada") || !strings.Contains(q, start.In(tokyo).Format("15:04")) {
				t.Errorf("the owner's name and clock are not in the question:\n%s", q)
			}
			put(2, 1, 2) // the first hour was erased
			if strings.Contains(recap(), "The secret plan") {
				t.Errorf("the recap still says what was erased: %s", recap())
			}
			if text, clock := string(host.parts[kbdoc.DocTranscript]), start.Add(time.Hour).In(tokyo).Format("15:04"); !strings.Contains(text, clock) {
				t.Errorf("the transcript is not in the owner's time (%s):\n%s", clock, text)
			}
		})
	}
}
