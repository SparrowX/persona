package transcript

import (
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// readWhole parses path to its first line and returns its items and history.
func readWhole(t *testing.T, path string) (*File, []proto.Item, string) {
	t.Helper()
	f := NewFile(path)
	if _, err := f.Refresh(); err != nil {
		t.Fatal(err)
	}
	items, _, span := f.After(0, 1<<20)
	if f.coldBase() != 0 {
		t.Fatalf("base %d after a whole read", f.coldBase())
	}
	return f, items, span.History
}

// openCold reads only the end of path.
func openCold(t *testing.T, path string) (*File, string) {
	t.Helper()
	f := NewFile(path)
	if _, err := f.Refresh(); err != nil {
		t.Fatal(err)
	}
	if f.coldBase() == 0 {
		t.Fatal("not opened by its end")
	}
	return f, f.End().History
}

func appendText(t *testing.T, path, text string) {
	t.Helper()
	fh, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer fh.Close()
	if _, err := fh.WriteString(text); err != nil {
		t.Fatal(err)
	}
}

const branchRecordMore = `{"type":"user","uuid":"u-more","parentUuid":"a-059","message":{"role":"user","content":"More"}}` + "\n" +
	`{"type":"assistant","uuid":"a-more","parentUuid":"u-more","message":{"role":"assistant","content":[{"type":"text","text":"More reply."}]}}` + "\n"

// A rewind before the window changed the history token between a read of the file's end and a read of all of it, so a
// reader resuming by token started over each time the parsed file was dropped.
func TestColdOpenKeepsTheHistoryOfAWholeRead(t *testing.T) {
	useTempDiskIndex(t, 64<<20)
	smallColdWindow(t)
	path := coldScanFixture(t, t.TempDir()+"/s.jsonl", "one", 60)
	_, want, history := readWhole(t, path)
	if !strings.Contains(history, ".r1") {
		t.Fatalf("history %q does not name the branch", history)
	}
	f, cold := openCold(t, path)
	if cold != history {
		t.Fatalf("opened by its end: history %q, whole read %q", cold, history)
	}
	base := f.coldBase()
	items, more, span := f.After(f.LastSeq(), 500)
	if len(items) != 0 || more || span.History != history || f.coldBase() != base {
		t.Fatalf("nothing new: %d items, more %v, history %q, base %d -> %d", len(items), more, span.History, base, f.coldBase())
	}
	// A few lines more: the same history still, and only the new lines.
	seq := f.LastSeq()
	appendText(t, path, branchRecordMore)
	g, cold := openCold(t, path)
	if cold != history {
		t.Fatalf("grown: history %q, want %q", cold, history)
	}
	items, _, _ = g.After(seq, 500)
	if len(items) != 2 || items[0].Text != "More" || g.coldBase() == 0 {
		t.Fatalf("after the append: %+v (base %d)", items, g.coldBase())
	}
	// Read back to the first line, the items are those of a whole read.
	got, _, span := g.After(0, 1<<20)
	if len(got) != len(want)+2 || !reflect.DeepEqual(got[:len(want)], want) || span.History != history {
		t.Fatalf("read back: %d items, want %d; history %q", len(got), len(want)+2, span.History)
	}
	// The navigation index built over the restored branches is that of a file read without them.
	h, _ := openCold(t, path)
	idx, err := h.CompactUserInputs(t.Context(), 0)
	if err != nil {
		t.Fatal(err)
	}
	diskStore().DeleteRecord(branchRecordKind, path)
	sameIndex(t, "index over restored branches", idx, compactIndexOf(t, path, false))
}

// A navigation index reads the lines before the window too: what it learns of the branches is kept as well.
func TestColdOpenKeepsTheHistoryOfANavigationRead(t *testing.T) {
	useTempDiskIndex(t, 64<<20)
	smallColdWindow(t)
	path := coldScanFixture(t, t.TempDir()+"/s.jsonl", "nav", 60)
	idx := compactIndexOf(t, path, false)
	if _, cold := openCold(t, path); cold != idx.History {
		t.Fatalf("history %q, navigation %q", cold, idx.History)
	}
}

// Going back to a message from before the window hides what the window holds of the turn, on a cold open too.
func TestColdOpenHidesATurnRewoundAcrossTheWindow(t *testing.T) {
	useTempDiskIndex(t, 64<<20)
	smallColdWindow(t)
	path := coldScanFixture(t, t.TempDir()+"/s.jsonl", "rewind", 60)
	readWhole(t, path)
	appendText(t, path, `{"type":"user","uuid":"u-back","parentUuid":"a-009","message":{"role":"user","content":"Back"}}`+"\n")
	f, cold := openCold(t, path)
	for _, it := range f.items {
		if it.Text != "Back" {
			t.Fatalf("an abandoned turn is shown: %+v", it)
		}
	}
	_, items, history := readWhole(t, path)
	if cold != history || !strings.Contains(history, ".r2") {
		t.Fatalf("history %q, whole read %q", cold, history)
	}
	diskStore().DeleteRecord(branchRecordKind, path)
	if _, fresh, h := readWhole(t, path); !reflect.DeepEqual(items, fresh) || h != history {
		t.Fatalf("restored read differs from a fresh one (%q, %q)", history, h)
	}
}

// The branches kept are only for the file they were read from.
func TestBranchRecordIsDroppedForAnotherFile(t *testing.T) {
	smallColdWindow(t)
	noBranch := func(path string) string {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Replace(string(b), `"uuid":"u-keep","parentUuid":"a-root"`, `"uuid":"u-keep","parentUuid":"a-gone"`, 1)
	}
	cases := map[string]func(t *testing.T, path string){
		"rewritten in place": func(t *testing.T, path string) {
			if err := os.WriteFile(path, []byte(noBranch(path)+branchRecordMore), 0o600); err != nil {
				t.Fatal(err)
			}
		},
		"replaced": func(t *testing.T, path string) {
			body := noBranch(path)
			if err := os.Rename(path, path+".old"); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		},
		"compacted": func(t *testing.T, path string) {
			coldScanFixture(t, path, "short", 40)
		},
		"corrupt record": func(t *testing.T, path string) {
			corruptFirstRecord(t, diskStore().Dir(), branchRecordKind)
		},
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			useTempDiskIndex(t, 64<<20)
			path := coldScanFixture(t, t.TempDir()+"/s.jsonl", "one", 60)
			readWhole(t, path)
			change(t, path)
			_, got, history := readWhole(t, path)
			if store := diskStore(); store != nil {
				store.DeleteRecord(branchRecordKind, path)
				store.DeleteRecord("scan-index", path)
			}
			fresh := &File{Path: path}
			if _, _, err := fresh.RefreshExportSpan(); err != nil {
				t.Fatal(err)
			}
			want, _, span := fresh.After(0, 1<<20)
			if !reflect.DeepEqual(got, want) || history != span.History {
				t.Fatalf("got %d items %q, want %d items %q", len(got), history, len(want), span.History)
			}
		})
	}
}
