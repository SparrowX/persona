package devices

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestAgentTransferPropagatesBoundaryAndRefusesLegacyReceiver(t *testing.T) {
	payload := []byte("hello bounded transfer")
	bc := &proto.BoundaryConstraints{WritableRoots: []string{"docs"}}

	// 1. Legacy receiving node that does not echo boundary_constraints=true is aborted and refused fail-closed.
	src1, legacyDst := newAgentSource(proto.FilePackFile, "out.txt", payload), &agentTarget{}
	d1, _, _, _, _ := agentTransferDevices(t, src1, legacyDst)
	_, err := d1.AgentTransfer(context.Background(), AgentTransfer{
		From: "a", To: "b", Path: "~/proj/out.txt", Dest: "/home/you/repo/docs/out.txt",
		CallerMachine: "b", CallerSession: "sess-1", Direction: "fetch",
		BoundaryConstraints: bc, SessionCwd: "/home/you/repo",
	})
	if code := transferCode(err); code != proto.CodeNodeOutdated {
		t.Fatalf("legacy receiver error code = %q (%v), want %q", code, err, proto.CodeNodeOutdated)
	}
	begins, _, ended, aborted := legacyDst.state()
	if len(begins) != 1 || ended || !aborted {
		t.Fatalf("legacy receiver state: begins=%d ended=%v aborted=%v", len(begins), ended, aborted)
	}
	if begins[0]["session_id"] != "sess-1" || begins[0]["cwd"] != "/home/you/repo" || begins[0][proto.ParamBoundaryConstraints] == nil {
		t.Fatalf("file.upload.begin missing boundary fields: %+v", begins[0])
	}

	// 2. Capable receiving node echoing boundary_constraints=true completes the transfer.
	src2, innerDst := newAgentSource(proto.FilePackFile, "out.txt", payload), &agentTarget{}
	capableHandler := func(ctx context.Context, method string, params json.RawMessage) (any, error) {
		res, herr := innerDst.handle(ctx, method, params)
		if herr == nil && method == "file.upload.begin" {
			if m, ok := res.(map[string]any); ok {
				m[proto.ParamBoundaryConstraints] = true
			}
		}
		return res, herr
	}
	d2 := newTestDevices(t)
	d2.opts.Store = &auditStore{memStore: d2.opts.Store.(*memStore)}
	_, _ = fakeMachine(t, d2, "a", "Laptop", src2.handle)
	_, _ = fakeMachineWith(t, d2, MachineConfig{ID: "b", Name: "Desktop", Kind: "ssh", InboxDir: "~/Downloads/Persona"}, capableHandler)
	res, err := d2.AgentTransfer(context.Background(), AgentTransfer{
		From: "a", To: "b", Path: "~/proj/out.txt", Dest: "/home/you/repo/docs/out.txt",
		CallerMachine: "b", CallerSession: "sess-1", Direction: "fetch",
		BoundaryConstraints: bc, SessionCwd: "/home/you/repo",
	})
	if err != nil {
		t.Fatalf("capable receiver transfer failed: %v", err)
	}
	_, gotData, ended2, aborted2 := innerDst.state()
	if !ended2 || aborted2 || string(gotData) != string(payload) || res.Size != int64(len(payload)) {
		t.Fatalf("capable receiver state: ended=%v aborted=%v data=%q size=%d", ended2, aborted2, gotData, res.Size)
	}

	// 3. Defense-in-depth: no_file_writes and empty dest under writable_roots fail closed before file.upload.begin.
	src3, dst3 := newAgentSource(proto.FilePackFile, "out.txt", payload), &agentTarget{}
	d3, _, _, _, _ := agentTransferDevices(t, src3, dst3)
	for _, tc := range []AgentTransfer{
		{From: "a", To: "b", Path: "~/proj/out.txt", Dest: "/home/you/repo/docs/out.txt", Direction: "fetch", BoundaryConstraints: &proto.BoundaryConstraints{NoFileWrites: true}},
		{From: "a", To: "b", Path: "~/proj/out.txt", Dest: "", Direction: "fetch", BoundaryConstraints: bc},
	} {
		if _, err := d3.AgentTransfer(context.Background(), tc); transferCode(err) != proto.CodeReadOnly {
			t.Fatalf("expected CodeReadOnly for %+v, got %v", tc, err)
		}
	}
	if b3, _, _, _ := dst3.state(); len(b3) != 0 {
		t.Fatalf("refused transfers must not call file.upload.begin, got %d", len(b3))
	}
}
