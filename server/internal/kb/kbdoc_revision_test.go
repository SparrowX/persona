package kb

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/sdk/go/kbdoc"
)

// saveKBDoc commits docs on the recording's present number. change edits its meta first (nil: no meta is sent).
func saveKBDoc(t interface {
	Helper()
	Fatalf(string, ...any)
}, e *Engine, change func(*Recording), docs ...kbdoc.DocPart) kbdoc.CommitReceipt {
	t.Helper()
	snap, err := e.KBDoc().ReadSnapshot(context.Background(), recID, kbdoc.DocMeta)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if change != nil {
		var r Recording
		if err := json.Unmarshal(snap.Parts[0].Content, &r); err != nil {
			t.Fatalf("meta: %v", err)
		}
		change(&r)
		raw, _ := json.Marshal(&r)
		docs = append(docs, kbdoc.DocPart{Kind: kbdoc.DocMeta, Content: raw})
	}
	receipt, err := e.KBDoc().CommitDomain(context.Background(), kbdoc.Commit{DomainID: recID, BaseRevision: snap.Revision, Docs: docs})
	if err != nil {
		t.Fatalf("commit: %v", err)
	}
	return receipt
}

// A save that changes nothing of the content leaves the content revision as it is, so what was made from it stays
// made, while the number callers swap by still moves with every save.
func TestKBDocSavesLeaveTheContentRevision(t *testing.T) {
	e := kbdocTestEngine(t)
	c2aSeed(t, e)
	rename := func(r *Recording) { r.Name += "." }
	text := kbdoc.DocPart{Kind: kbdoc.DocSegments, Content: kbdocSegmentsJSON("another line")}
	for _, tc := range []struct {
		name     string
		change   func(*Recording)
		docs     []kbdoc.DocPart
		revision int64 // the content's, after it
	}{
		{"a name", rename, nil, 1},
		{"minutes made from revision 1", func(r *Recording) { r.MinutesRev = r.Revision }, nil, 1},
		{"a meta that says no revision", func(r *Recording) { r.Revision = 0 }, nil, 1},
		{"the phone's upload 4", func(r *Recording) { r.Revision = 4 }, []kbdoc.DocPart{text}, 4},
		{"the same upload again", func(*Recording) {}, []kbdoc.DocPart{text}, 4},
		{"an older number", func(r *Recording) { r.Revision = 2 }, nil, 4},
		{"text nobody numbered", nil, []kbdoc.DocPart{text}, 5},
	} {
		before, _ := e.Store.Recording(recID)
		number := kbdocToken(before)
		receipt := saveKBDoc(t, e, tc.change, tc.docs...)
		after, _ := e.Store.Recording(recID)
		if after.Revision != tc.revision {
			t.Errorf("%s: content revision %d, want %d", tc.name, after.Revision, tc.revision)
		}
		if receipt.Revision <= number || receipt.Revision != kbdocToken(after) {
			t.Errorf("%s: receipt %d after %d, record %d", tc.name, receipt.Revision, number, kbdocToken(after))
		}
		if _, err := e.KBDoc().CommitDomain(t.Context(), kbdoc.Commit{DomainID: recID, BaseRevision: number, Docs: []kbdoc.DocPart{text}}); kbdoc.ErrorCodeOf(err) != kbdoc.CodeConflict {
			t.Errorf("%s: a caller that did not see it: %v, want a conflict", tc.name, err)
		}
	}
}

// Any run of saves and uploads: the number callers swap by only goes up, a save based on an older one is refused, and
// the content revision is the newest one a writer gave it, one more for each text without a number.
func TestKBDocNumbersProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		e := kbdocTestEngine(t)
		c2aSeed(t, e)
		content, last := int64(1), int64(1)
		text := func() kbdoc.DocPart {
			return kbdoc.DocPart{Kind: kbdoc.DocSegments, Content: kbdocSegmentsJSON(rapid.StringMatching(`[a-z]{3,12}`).Draw(rt, "text"))}
		}
		for range rapid.IntRange(1, 14).Draw(rt, "steps") {
			switch rapid.SampledFrom([]string{"save", "upload", "unnumbered", "legacy upload"}).Draw(rt, "step") {
			case "save":
				saveKBDoc(rt, e, func(r *Recording) { r.Name += "." })
			case "upload":
				n := rapid.Int64Range(1, content+4).Draw(rt, "number")
				saveKBDoc(rt, e, func(r *Recording) { r.Revision = n }, text())
				content = max(content, n)
			case "unnumbered":
				saveKBDoc(rt, e, nil, text())
				content++
			case "legacy upload":
				n := content + rapid.Int64Range(1, 3).Draw(rt, "ahead")
				if _, err := e.PutRecording(recID, recUpload(n, c2aTime().Add(-time.Minute), true, "one", "two"), c2aTime()); err != nil {
					rt.Fatalf("legacy upload: %v", err)
				}
				content = n
			}
			r, _ := e.Store.Recording(recID)
			if r.Revision != content {
				rt.Fatalf("content revision %d, want %d", r.Revision, content)
			}
			now := kbdocToken(r)
			if now <= last {
				rt.Fatalf("number %d after %d", now, last)
			}
			if _, err := e.KBDoc().CommitDomain(context.Background(), kbdoc.Commit{DomainID: recID, BaseRevision: last, Docs: []kbdoc.DocPart{text()}}); kbdoc.ErrorCodeOf(err) != kbdoc.CodeConflict {
				rt.Fatalf("a save based on %d, now %d: %v, want a conflict", last, now, err)
			}
			last = now
		}
	})
}
