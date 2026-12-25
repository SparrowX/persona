// Package assistant is the Wave 12-1 split of the node root package's resident
// assistant device-plane domain. This first batch holds the assistant modules
// that carry no Node or assistantProc state: extension-guide installation,
// instruction-file rendering and remainder joining, track SPACE.md preparation
// and guarding, the CLI MCP flag allowlists, the instruction-freshness digest
// and stale predicate, shared atomic writes, and the pure synthetic-segment id
// and epoch helpers. The assistant TUI submit bridge (internal/node/assistant/
// tuisubmit) was folded into this coarse domain as the Wave 10 group-count rule
// requires.
//
// The node root package keeps the concrete Node and assistantProc state and
// thin one-line adapters over this package. The package never imports the node
// root, keeping the dependency direction one-way (node -> node/assistant).
// Node-bound orchestration for config directories, compaction, segments, the
// queue, the write boundary and interruption moves in later waves behind narrow
// Deps ports.
//
//persona:layer library
package assistant
