package node

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	rq "github.com/nwverse/persona/server/internal/resourcequeue"
)

func init() {
	nodeRPC("resource.queue", (*Node).resourceQueue)
	nodeRPC("resource.result", (*Node).resourceResult)
	nodeRPC("resource.process", (*Node).resourceProcess)
}

func (n *Node) resourceQueue(ctx context.Context, raw json.RawMessage) (any, error) {
	return n.resourceRead(ctx, "resource.queue", raw)
}

func (n *Node) resourceResult(ctx context.Context, raw json.RawMessage) (any, error) {
	return n.resourceRead(ctx, "resource.result", raw)
}

func (n *Node) resourceRead(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	var in struct {
		Mirror  rq.Mirror `json:"mirror"`
		Project string    `json:"project"`
		Commit  string    `json:"commit"`
		Groups  []string  `json:"groups"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if method == "resource.queue" {
		snap, _ := rq.ReadQueue(ctx, in.Mirror)
		return snap, nil
	}
	return rq.ReadResult(ctx, in.Mirror, in.Project, in.Commit, in.Groups)
}

// resourceProcess binds a lane only to a live process of the verified Agent.
// The second read closes the PID-reuse window during lineage resolution.
func (n *Node) resourceProcess(ctx context.Context, raw json.RawMessage) (any, error) {
	var in struct {
		Session string `json:"session_id"`
		PID     int    `json:"pid"`
		Start   string `json:"start"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, err
	}
	if in.PID < 2 || in.Session == "" {
		return nil, errors.New("process and session required")
	}
	start := procStartMark(in.PID)
	if in.Start != "" {
		if procGone(in.PID, in.Start) || start != "" && start != in.Start {
			return map[string]bool{"gone": true}, nil
		}
		return map[string]string{"start": start}, nil
	}
	if start == "" || n.a2aAgentCallerCtx(ctx, in.PID, parentPID, sockRequest{}, "") != in.Session ||
		procStartMark(in.PID) != start || procGone(in.PID, start) {
		return nil, errors.New("process is not owned by this Agent session")
	}
	return map[string]string{"start": start}, nil
}
