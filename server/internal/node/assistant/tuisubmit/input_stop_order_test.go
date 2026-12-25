//go:build unix

package tuisubmit_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/node/assistant/tuisubmit"
	"github.com/nwverse/persona/server/internal/node/assistant/tuisubmit/tuisubmittest"
)

func TestTUIStopOrderWhileWaitingForOutput(t *testing.T) {
	checkWaitingStop(t, false)
}

func TestTUIMixedStopsWhileWaiting(t *testing.T) {
	checkWaitingStop(t, true)
}

func checkWaitingStop(t *testing.T, mixed bool) {
	synctest.Test(t, func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "inputs.json")
		j, err := tuisubmit.OpenInputJournal(path)
		if err != nil {
			t.Fatal(err)
		}
		defer j.Close()
		tr := tuisubmit.NewTranslator()
		typed := 0
		s := outputSubmitter(j, tr, func(_ context.Context, text string) error {
			typed++
			row, _ := json.Marshal(map[string]any{"type": "user", "uuid": "read", "message": map[string]any{"content": text}})
			j.Observe(row)
			tr.Row(row)
			return nil
		})
		if err := s.Submit(t.Context(), tuisubmittest.Line("one"), 1, false); err != nil {
			t.Fatal(err)
		}
		hub := time.Now().Add(5 * time.Second)
		second, _ := json.Marshal(map[string]any{"type": "user", "uuid": "second", "client_msg_id": "two", "sent_at": time.Now(),
			"hub_input_at": hub.Add(-time.Second), "message": map[string]any{"content": "two"}})
		if err := tuisubmit.AcceptInput(path, second); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- s.Submit(t.Context(), second, 2, true) }()
		synctest.Wait()
		select {
		case <-done:
			t.Fatal("did not wait for output")
		default:
		}
		// Stop reached the node before the second write. Its marker becomes visible while the prompt waits.
		if err := tuisubmit.StopInputsAtHub(path, time.Now().Add(-time.Second), hub); err != nil {
			t.Fatal(err)
		}
		if mixed {
			if err := tuisubmit.StopInputs(path, time.Now().Add(-time.Millisecond)); err != nil {
				t.Fatal(err)
			}
		}
		tr.Row([]byte(firstTextRow))
		if err := <-done; err != tuisubmit.ErrInputStopped || typed != 1 {
			t.Fatalf("typed %d, error %v", typed, err)
		}
	})
}
