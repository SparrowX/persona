package closeout

// Hot-path benchmarks for closeout parsing, stripping and pending-approval marker detection.
// Inputs are built once outside the loop; only package-level sinks receive results.

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

var (
	rapidCloseoutSink       proto.Closeout
	rapidCloseoutArtifacts  []proto.WorkArtifact
	rapidCloseoutOK         bool
	rapidCloseoutMarkerSink string
	rapidCloseoutLineSink   string
	rapidCloseoutStripSink  string
)

const rapidCloseoutBenchReply = "Fixed the retry and added a regression test.\n\n" +
	"<closeout status=\"done\" merged=\"no\" deployed=\"n/a\">\n" +
	"did: The retry now backs off instead of looping.\n" +
	"- did: Added a test for the cap.\n" +
	"artifact: pr https://example.com/acme/app/pull/12\n" +
	"artifact: commit abc1234\n" +
	"delivery: pr\n" +
	"verified: go test ./retry, 14 passed\n" +
	"missing: none\n" +
	"</closeout>\n\nThanks."

const rapidCloseoutBenchDoc = "# Release plan\n\n" +
	"```md\nstatus: awaiting approval (example only)\n```\n\n" +
	"status: pending approval\n\n" +
	"| owner | review |\n| --- | --- |\n| **pending approval** | needed |\n"

func BenchmarkRapidCloseoutParse(b *testing.B) {
	rapidCloseoutSink, rapidCloseoutArtifacts, rapidCloseoutOK = Parse(rapidCloseoutBenchReply) // warm up
	b.ReportAllocs()
	for b.Loop() {
		rapidCloseoutSink, rapidCloseoutArtifacts, rapidCloseoutOK = Parse(rapidCloseoutBenchReply)
	}
	if !rapidCloseoutOK || rapidCloseoutSink.Status != proto.CloseoutDone {
		b.Fatalf("Parse returned %+v ok=%t", rapidCloseoutSink, rapidCloseoutOK)
	}
}

func BenchmarkRapidCloseoutStrip(b *testing.B) {
	rapidCloseoutStripSink = Strip(rapidCloseoutBenchReply) // warm up
	b.ReportAllocs()
	for b.Loop() {
		rapidCloseoutStripSink = Strip(rapidCloseoutBenchReply)
	}
	if rapidCloseoutStripSink == "" {
		b.Fatal("Strip returned empty")
	}
}

func BenchmarkRapidCloseoutDetectPendingApprovalMarker(b *testing.B) {
	rapidCloseoutMarkerSink, rapidCloseoutLineSink, rapidCloseoutOK = DetectPendingApprovalMarker(rapidCloseoutBenchDoc) // warm up
	b.ReportAllocs()
	for b.Loop() {
		rapidCloseoutMarkerSink, rapidCloseoutLineSink, rapidCloseoutOK = DetectPendingApprovalMarker(rapidCloseoutBenchDoc)
	}
	if !rapidCloseoutOK || rapidCloseoutMarkerSink == "" {
		b.Fatalf("DetectPendingApprovalMarker = %q %q %t", rapidCloseoutMarkerSink, rapidCloseoutLineSink, rapidCloseoutOK)
	}
}
