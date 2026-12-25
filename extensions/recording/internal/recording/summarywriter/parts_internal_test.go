package summarywriter

import (
	"crypto/sha256"
	"testing"

	"github.com/nwverse/persona/sdk/go/kbdoc"
)

// The parts held are those of the recordings tried last, and none of one that is gone.
func TestKeptPartsAreFewAndOfRecordingsThatAreThere(t *testing.T) {
	var kept keptParts
	asked := sha256.Sum256([]byte("a part"))
	ids := []kbdoc.DomainID{"a", "b", "c", "d", "e", "f", "g", "h", "i"} // one more than partsKeptFor
	for _, id := range ids {
		kept.put(id, asked, []byte(id))
		kept.put("b", asked, []byte("b")) // in use all the time
	}
	held := func() (got string) {
		for _, id := range ids {
			got += string(kept.get(id, asked))
		}
		return got
	}
	if got := held(); got != "bcdefghi" {
		t.Errorf("held %q, want bcdefghi: the one used longest ago goes", got)
	}
	kept.only([]kbdoc.DomainID{"b", "d", "x"})
	if got := held(); got != "bd" {
		t.Errorf("held %q after the others were deleted, want bd", got)
	}
	kept.drop("b")
	if got := held(); got != "d" || len(kept.latest) != 1 || len(kept.parts) != 1 {
		t.Errorf("held %q, %d recordings, want d alone", got, len(kept.parts))
	}
}
