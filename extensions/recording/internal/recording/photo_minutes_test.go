package recordingext

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/docwriter"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/kbport"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/materialalgo"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/summarywriter"
	"github.com/nwverse/persona/sdk/go/kbdoc"
)

// oneMetaStore holds the meta of one recording.
type oneMetaStore struct {
	kbport.Store
	meta     []byte
	revision int64
	book     kbdoc.BookPatch
}

func (s *oneMetaStore) ReadSnapshot(_ context.Context, id kbdoc.DomainID, _ ...kbdoc.DocKind) (kbdoc.Snapshot, error) {
	return kbdoc.Snapshot{DomainID: id, Revision: s.revision, Parts: []kbdoc.DocPart{{Kind: kbdoc.DocMeta, Content: s.meta}}}, nil
}

func (s *oneMetaStore) Commit(_ context.Context, c kbdoc.Commit) (kbdoc.CommitReceipt, error) {
	s.meta, s.revision = c.Docs[0].Content, s.revision+1
	return kbdoc.CommitReceipt{DomainID: c.DomainID, Revision: s.revision}, nil
}

func (s *oneMetaStore) ReadBook(_ context.Context, _ kbdoc.DomainID, book kbdoc.BookName) (kbdoc.BookPatch, error) {
	return kbdoc.BookPatch{Book: book, Revision: s.book.Revision, Data: s.book.Data}, nil
}

func (s *oneMetaStore) UpdateBook(_ context.Context, _ kbdoc.DomainID, p kbdoc.BookPatch) (int64, error) {
	s.book = kbdoc.BookPatch{Revision: p.Revision + 1, Data: p.Data}
	return s.book.Revision, nil
}

// finishedMeeting is a store whose meeting has its minutes.
func finishedMeeting() *oneMetaStore {
	return &oneMetaStore{revision: 4, meta: []byte(`{"id":"` + httpContractID + `","revision":4,"kind":"meeting","complete":true,"chars":12,"minutes_state":"ready","minutes_rev":4,"minutes_version":1}`)}
}

// A document shared with a meeting that has its minutes has them made again; the same one sent again does not.
func TestSharedDocumentHasTheMinutesMadeAgain(t *testing.T) {
	st := finishedMeeting()
	docs := captureDocs{docwriter.New(st), &runtimeApp{summaries: summarywriter.New(st, nil)}}
	for _, want := range []string{`"minutes_state": "pending"`, `"minutes_state":"ready"`} {
		st.meta = finishedMeeting().meta
		if _, err := docs.AddArtifact(t.Context(), httpContractID, docwriter.ArtifactInput{
			ID: "doc-1", Kind: materialalgo.ArtifactDoc, Source: materialalgo.ArtifactSourceChat, URL: "https://example.com/doc", Content: "the plan for spring",
		}); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(st.meta), want) {
			t.Errorf("%s, want %s", st.meta, want)
		}
	}
}

// A photo added to a meeting that has its minutes, or deleted from it, has them made again.
func TestPhotoRoutesHaveTheMinutesMadeAgain(t *testing.T) {
	var img bytes.Buffer
	if err := png.Encode(&img, image.NewRGBA(image.Rect(0, 0, 2, 3))); err != nil {
		t.Fatal(err)
	}
	photo, _ := json.Marshal(map[string]any{"id": httpContractID, "at": 1.5, "mime": "image/png", "data": base64.StdEncoding.EncodeToString(img.Bytes())})
	for _, tc := range []struct {
		name, method, path, body string
		docs                     *fakeRecordingDocs
		state                    string
	}{
		{"added", http.MethodPost, "/photos", string(photo), &fakeRecordingDocs{photoOut: &docwriter.PhotoOutcome{Created: true}}, "pending"},
		{"sent once more", http.MethodPost, "/photos", string(photo), &fakeRecordingDocs{photoOut: &docwriter.PhotoOutcome{}}, "ready"},
		{"deleted", http.MethodDelete, "/photos/1", "", &fakeRecordingDocs{deleteOut: &docwriter.DeleteOutcome{Deleted: true}}, "pending"},
		{"deleted before", http.MethodDelete, "/photos/1", "", &fakeRecordingDocs{deleteOut: &docwriter.DeleteOutcome{}}, "ready"},
	} {
		st := finishedMeeting()
		handler := newRecordingAPI(&runtimeApp{docs: tc.docs, summaries: summarywriter.New(st, nil)})
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(tc.method, recordingAPIPrefix+"/"+httpContractID+tc.path, strings.NewReader(tc.body)))
		var got struct {
			State string `json:"minutes_state"`
			Quiet int    `json:"minutes_quiet"`
		}
		if err := json.Unmarshal(st.meta, &got); err != nil || rec.Code != http.StatusOK || got.State != tc.state || (got.Quiet > 0) != (tc.state == "pending") {
			t.Errorf("%s: %d, minutes %q (quiet %d, %v), want %s", tc.name, rec.Code, got.State, got.Quiet, err, tc.state)
		}
	}
}

// The same revision may fail again after another request: that is told too.
func TestMinutesFailedKeyNamesTheRequest(t *testing.T) {
	ev := summarywriter.MinutesFailedEvent{ID: kbdoc.DomainID(httpContractID), Revision: 4, Asks: 1, Reason: "timeout"}
	again := ev
	again.Asks++
	if minutesFailedKey(ev) == minutesFailedKey(again) {
		t.Fatalf("one key for two failures: %s", minutesFailedKey(ev))
	}
}
