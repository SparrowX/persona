package agy_test

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"pgregory.net/rapid"
)

type rapidWatch struct {
	consumed atomic.Bool
}

func (w *rapidWatch) Consumed() bool { return w.consumed.Load() }

type rapidHost struct {
	mu    sync.Mutex
	lines map[string][]string
}

func (h *rapidHost) ReadQueuedLines(_ context.Context, pane string) ([]string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.lines[pane]), nil
}

func (h *rapidHost) OpenWatch(_, _, _ string, _ time.Time) agy.QueueWatch { return nil }
func (h *rapidHost) Notify()                                              {}

// TestRapidQueueBookStateInvariants verifies the core state-machine invariants of
// QueueBook across randomized sequences of Record, ItemsFor, watch consumption,
// conversation binds/switches, Clear, and Forget.
func TestRapidQueueBookStateInvariants(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		var book agy.QueueBook
		book.SetPollEvery(time.Hour)
		now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
		book.SetClock(func() time.Time { return now })

		type modelItem struct {
			text  string
			watch *rapidWatch
		}
		type modelPane struct {
			session      string
			conversation string
			tracked      []*modelItem
			screen       []string
		}
		model := map[string]*modelPane{}

		matchesConv := func(p *modelPane, conv string) bool {
			return p != nil && (conv == "" || p.conversation == "" || p.conversation == conv)
		}
		paneOf := func(pane, id, conv string) *modelPane {
			p := model[pane]
			if p == nil || !matchesConv(p, conv) {
				p = &modelPane{session: id, conversation: conv}
				model[pane] = p
				return p
			}
			p.session = id
			if conv != "" {
				p.conversation = conv
			}
			return p
		}
		modelCombined := func(p *modelPane) []string {
			if p == nil {
				return nil
			}
			texts := make([]string, len(p.tracked))
			for i, it := range p.tracked {
				texts[i] = it.text
			}
			return agy.CombineQueued(texts, p.screen)
		}
		modelHas := func(id, pane, conv string) bool {
			if pane != "" {
				if p := model[pane]; p != nil && (id == "" || p.session == "" || p.session == id) &&
					matchesConv(p, conv) && (len(p.tracked) > 0 || len(p.screen) > 0) {
					return true
				}
			}
			if id != "" {
				for _, p := range model {
					if p.session == id && matchesConv(p, conv) && (len(p.tracked) > 0 || len(p.screen) > 0) {
						return true
					}
				}
			}
			return false
		}

		panes := []string{"%p1", "%p2", "%p3"}
		sessions := []string{"", "s1", "s2"}
		convs := []string{"", "conv-a", "conv-b"}
		prompts := []string{
			"Run the linter carefully",
			"Check the diff before commit",
			"Fix failing unit tests now",
		}
		previews := []string{
			"Run the linter...",
			"Check the diff...",
			"Fix failing...",
			"Typed locally...",
		}

		var allWatches []*rapidWatch
		steps := rapid.IntRange(5, 35).Draw(t, "steps")
		for range steps {
			op := rapid.SampledFrom([]string{"record", "items", "consume", "clear", "forget", "has"}).Draw(t, "op")
			pane := rapid.SampledFrom(panes).Draw(t, "pane")
			id := rapid.SampledFrom(sessions).Draw(t, "id")
			conv := rapid.SampledFrom(convs).Draw(t, "conv")

			switch op {
			case "record":
				prompt := rapid.SampledFrom(prompts).Draw(t, "prompt")
				var screen []string
				if rapid.Bool().Draw(t, "withScreen") {
					nPrev := rapid.IntRange(0, 3).Draw(t, "nPrev")
					screen = make([]string, nPrev)
					for i := range nPrev {
						screen[i] = rapid.SampledFrom(previews).Draw(t, "prev")
					}
				}
				w := &rapidWatch{}
				allWatches = append(allWatches, w)
				book.Record(pane, id, conv, prompt, w, screen)

				p := paneOf(pane, id, conv)
				p.tracked = append(p.tracked, &modelItem{text: prompt, watch: w})
				if screen != nil {
					p.screen = slices.Clone(screen)
				}

			case "items":
				got := book.ItemsFor(nil, pane, id, conv)

				p := paneOf(pane, id, conv)
				var kept []*modelItem
				var removed []*modelItem
				for _, it := range p.tracked {
					if it.watch.Consumed() {
						removed = append(removed, it)
					} else {
						kept = append(kept, it)
					}
				}
				p.tracked = kept
				for _, it := range removed {
					for i, prev := range p.screen {
						if agy.PreviewMatchesText(prev, it.text) {
							p.screen = slices.Delete(p.screen, i, i+1)
							break
						}
					}
				}
				want := modelCombined(p)
				if !slices.Equal(got, want) {
					t.Fatalf("ItemsFor(%q, %q, %q) = %q, want %q", pane, id, conv, got, want)
				}

			case "consume":
				if len(allWatches) == 0 {
					continue
				}
				idx := rapid.IntRange(0, len(allWatches)-1).Draw(t, "watchIdx")
				allWatches[idx].consumed.Store(true)

			case "clear":
				clearPane := rapid.SampledFrom([]string{"", "%p1", "%p2", "%p3"}).Draw(t, "clearPane")
				clearID := rapid.SampledFrom([]string{"", "s1", "s2"}).Draw(t, "clearID")
				book.Clear(clearID, clearPane)

				if clearPane != "" {
					delete(model, clearPane)
				}
				if clearID != "" {
					for k, p := range model {
						if p.session == clearID {
							delete(model, k)
						}
					}
				}

			case "forget":
				live := map[string]bool{}
				for _, pn := range panes {
					if rapid.Bool().Draw(t, "live_"+pn) {
						live[pn] = true
					}
				}
				book.Forget(live)
				for k := range model {
					if !live[k] {
						delete(model, k)
					}
				}

			case "has":
				qPane := rapid.SampledFrom([]string{"", "%p1", "%p2", "%p3", "%other"}).Draw(t, "qPane")
				if got, want := book.Has(id, qPane, conv), modelHas(id, qPane, conv); got != want {
					t.Fatalf("Has(%q, %q, %q) = %v, want %v", id, qPane, conv, got, want)
				}
			}

			// Global cross-check: Has matches the reference model for every pane/session/conv triple.
			for _, pn := range panes {
				for _, sid := range sessions {
					for _, cv := range convs {
						if got, want := book.Has(sid, pn, cv), modelHas(sid, pn, cv); got != want {
							t.Fatalf("post-step Has(%q, %q, %q) = %v, want %v", sid, pn, cv, got, want)
						}
					}
				}
			}
		}
	})
}

// TestRapidQueueBookStalePollFence verifies that any screen snapshot recorded
// while a background poll is in flight is never overwritten by the stale poll.
func TestRapidQueueBookStalePollFence(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		var book agy.QueueBook
		book.SetPollEvery(time.Hour)

		staleLines := rapid.SliceOfN(
			rapid.SampledFrom([]string{"Stale one...", "Stale two..."}),
			0, 2,
		).Draw(t, "staleLines")
		freshPrompt := rapid.SampledFrom([]string{
			"Fresh prompt alpha",
			"Fresh prompt beta",
		}).Draw(t, "freshPrompt")
		freshPreview := rapid.SampledFrom([]string{
			"Fresh prompt...",
			"Local typed...",
		}).Draw(t, "freshPreview")

		entered := make(chan struct{})
		release := make(chan struct{})
		host := &rapidHost{lines: map[string][]string{"%p1": staleLines}}
		blockingHost := &blockingRapidHost{
			inner:   host,
			entered: entered,
			release: release,
		}

		// Start poll #1 on empty pane.
		_ = book.ItemsFor(blockingHost, "%p1", "s1", "conv-a")
		<-entered

		// Fresh Record advances generation while poll #1 is blocked.
		book.Record("%p1", "s1", "conv-a", freshPrompt, &rapidWatch{}, []string{freshPreview})
		close(release)

		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := book.WaitIdle(ctx); err != nil {
			t.Fatalf("WaitIdle: %v", err)
		}

		got := book.ItemsFor(nil, "%p1", "s1", "conv-a")
		want := agy.CombineQueued([]string{freshPrompt}, []string{freshPreview})
		if !slices.Equal(got, want) {
			t.Fatalf("stale poll clobbered fresh record: got %q, want %q (stale=%q)", got, want, staleLines)
		}
	})
}

type blockingRapidHost struct {
	inner   *rapidHost
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (h *blockingRapidHost) ReadQueuedLines(ctx context.Context, pane string) ([]string, error) {
	h.once.Do(func() { close(h.entered) })
	<-h.release
	return h.inner.ReadQueuedLines(ctx, pane)
}

func (h *blockingRapidHost) OpenWatch(id, pane, text string, at time.Time) agy.QueueWatch {
	return h.inner.OpenWatch(id, pane, text, at)
}

func (h *blockingRapidHost) Notify() { h.inner.Notify() }
