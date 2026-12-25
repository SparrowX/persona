package node

// Read-only disk transcript reader for stopped omp sessions. The JSONL-to-proto-item mapping, the mtime/size cache
// and the session.items paging contract live in server/internal/node/agentexec/light (transcript.go and page.go); this
// file keeps the node's cache field and the Node lookup wiring.

import (
	"encoding/json"
	"fmt"

	light "github.com/nwverse/persona/server/internal/node/agentexec/light"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func (n *Node) ompTranscriptCache() *light.TranscriptCache {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.ompTranscripts == nil {
		n.ompTranscripts = light.NewTranscriptCache()
	}
	return n.ompTranscripts
}

func (n *Node) ompDiskItemsPage(id string, raw json.RawMessage) (map[string]any, error) {
	s, ok := n.ompDiskAny(id)
	if !ok {
		return nil, &rpc.Error{Code: codeNotFound, Message: "omp session not found"}
	}
	items, lines, _, err := n.ompTranscriptCache().Read(s.Path)
	if err != nil {
		return nil, err
	}
	return light.DiskItemsPage(items, lines, "omp-disk:"+id, raw), nil
}

// ompDiskItem returns one positional item ("<line>#<index>") whole.
func (n *Node) ompDiskItem(id, itemID string) (proto.Item, error) {
	s, ok := n.ompDiskAny(id)
	if !ok {
		return proto.Item{}, &rpc.Error{Code: codeNotFound, Message: "omp session not found"}
	}
	items, _, _, err := n.ompTranscriptCache().Read(s.Path)
	if err != nil {
		return proto.Item{}, err
	}
	for _, it := range items {
		if it.ID == itemID {
			return it, nil
		}
	}
	return proto.Item{}, fmt.Errorf("no item %s", itemID)
}
