package store

import (
	"encoding/json"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

// TestEvidencePointReadsConvergeWithTailAppend verifies under -race:
// point reads keep working while a writer appends a tail record; the new
// reader uses the persistent fd and incremental scan, and no deadlock occurs.
func TestEvidencePointReadsConvergeWithTailAppend(t *testing.T) {
	dir, ents := buildEvidenceHeavySplitStore(t, 30)
	st := openLazyServe(t, dir)
	es := st.S.evSidecar
	if _, _, err := es.lookup(ents[0].ID); err != nil {
		t.Fatal(err)
	}

	stop := make(chan struct{})
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; ; i++ {
				select {
				case <-stop:
					return
				default:
				}
				id := ents[(g+i)%len(ents)].ID
				if _, ok, err := es.lookup(id); err != nil {
					t.Errorf("concurrent lookup %s: %v", id, err)
					return
				} else if !ok {
					t.Errorf("concurrent lookup %s missing", id)
					return
				}
			}
		}(g)
	}

	// Append several tail records while readers run.
	for k := 0; k < 5; k++ {
		newID := "synth-convoy-tail-" + itoa(k)
		rec := evidenceRecord{ID: newID, Ev: []entry.Evidence{{
			Source: entry.SrcChat, Ref: "chats/convoy-" + itoa(k), Day: "2026-12-25", N: 1,
			Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfStatement, Quote: "q",
		}}}
		line, _ := json.Marshal(rec)
		line = append(line, '\n')
		es.ioMu.Lock()
		f, err := os.OpenFile(evidenceGenPath(dir, es.gen), os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			es.ioMu.Unlock()
			t.Fatal(err)
		}
		if _, err := f.Write(line); err != nil {
			_ = f.Close()
			es.ioMu.Unlock()
			t.Fatal(err)
		}
		_ = f.Sync()
		_ = f.Close()
		es.size += int64(len(line))
		es.records++
		es.ioMu.Unlock()
		time.Sleep(2 * time.Millisecond)
	}

	close(stop)
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("point readers did not converge with writer appends")
	}

	for k := 0; k < 5; k++ {
		if _, ok, err := es.lookup("synth-convoy-tail-" + itoa(k)); err != nil || !ok {
			t.Fatalf("appended tail record %d missing: ok=%v err=%v", k, ok, err)
		}
	}
}
