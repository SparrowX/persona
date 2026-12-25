package hostmodule

// HostToolID is the host-stable name of a host-owned tool. It is a named string so contract data never carries a
// bare identifier primitive.
type HostToolID string

// HostToolDecl is a host-owned tool whose execution the composition routes to an extension runtime. The assistant
// owns the tool name and its definition; the extension runtime implements the call. Access is the SDK wire access
// class encoded as a string (wire.MCPToolAccessRead for a read-only tool; any other value marks a write tool).
type HostToolDecl struct {
	ID     HostToolID
	Access string
}
