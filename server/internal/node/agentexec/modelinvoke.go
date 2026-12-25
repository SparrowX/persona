package agentexec

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

// ErrModelInvokerNotFound is the sentinel behind a typed miss from
// LookupModelInvoker. Callers can errors.Is it to distinguish an unknown
// family/protocol from a failure inside the adapter.
var ErrModelInvokerNotFound = errors.New("agentexec: no model invoker registered for adapter key")

// ModelInvokerNotFoundError names the exact key that had no ModelInvoker. It is
// returned rather than a silent default driver so an unregistered family fails
// closed.
type ModelInvokerNotFoundError struct {
	Key AdapterKey
}

func (e *ModelInvokerNotFoundError) Error() string {
	return fmt.Sprintf("%s: %q/%q", ErrModelInvokerNotFound, e.Key.Family, e.Key.Protocol)
}

func (e *ModelInvokerNotFoundError) Unwrap() error { return ErrModelInvokerNotFound }

// LookupModelInvoker resolves one typed model invoker. A miss is a
// *ModelInvokerNotFoundError wrapping ErrModelInvokerNotFound.
func LookupModelInvoker(r *Registry, key AdapterKey) (ModelInvoker, error) {
	if r == nil {
		return nil, &ModelInvokerNotFoundError{Key: key}
	}
	invoker, ok := r.ModelInvokers.Lookup(key)
	if !ok {
		return nil, &ModelInvokerNotFoundError{Key: key}
	}
	return invoker, nil
}

// LookupDynamicModelInvoker resolves a connected driver's live model.run
// capability. The descriptor and invoker must both be dynamic registrations at
// the same adapter key, and the descriptor must declare both model invocation
// and the model-run behavior. A selected runtime id is authoritative: it never
// falls back to a different runtime that merely shares the family. Family-only
// lookup is used when no runtime id is supplied.
func LookupDynamicModelInvoker(r *Registry, runtimeID, family string) (ModelInvoker, DriverDescriptor, AdapterKey, bool) {
	var zeroInvoker ModelInvoker
	var zeroDescriptor DriverDescriptor
	var zeroKey AdapterKey
	if r == nil {
		return zeroInvoker, zeroDescriptor, zeroKey, false
	}
	runtimeID = strings.TrimSpace(runtimeID)
	family = strings.TrimSpace(family)
	id, runtimeMatch := runtimeID, true
	if runtimeID == "" {
		id, runtimeMatch = family, false
	}
	if id == "" {
		return zeroInvoker, zeroDescriptor, zeroKey, false
	}
	for _, key := range r.Descriptors.Keys() {
		desc, ok := r.Descriptors.LookupDynamic(key)
		if !ok {
			continue
		}
		if runtimeMatch {
			if !matchesDynamicRuntimeID(key, desc, id) {
				continue
			}
		} else if !matchesDynamicFamily(key, desc, id) {
			continue
		}
		if !desc.Uses.ModelInvocation || !desc.Behaviors.ModelRun {
			continue
		}
		invoker, ok := r.ModelInvokers.LookupDynamic(key)
		if !ok || invoker == nil {
			continue
		}
		return invoker, desc, key, true
	}
	return zeroInvoker, zeroDescriptor, zeroKey, false
}

func matchesDynamicRuntimeID(key AdapterKey, desc DriverDescriptor, id string) bool {
	id = strings.TrimSpace(id)
	if id == "" {
		return false
	}
	return matchesRuntimeID(desc, id) ||
		strings.EqualFold(strings.TrimSpace(string(key.Family)), id) ||
		strings.EqualFold(strings.TrimSpace(string(desc.Identity.Family)), id)
}

func matchesDynamicFamily(key AdapterKey, desc DriverDescriptor, family string) bool {
	return desc.MatchesFamily(family) || matchesDynamicRuntimeID(key, desc, family)
}

// ValidateDynamicModelEffort applies the connected descriptor's own effort
// vocabulary. Empty effort means the driver chooses its default.
func ValidateDynamicModelEffort(desc DriverDescriptor, effort string) error {
	if effort == "" || desc.AcceptsEffort(effort) {
		return nil
	}
	return fmt.Errorf("effort %q is not supported by driver %q", effort, desc.Identity.Family)
}

// ModelRunHost is the node-side execution surface a ModelInvoker drives. The
// node package implements it with the existing per-family model.run
// implementations; this contract keeps agentexec free of any node import.
// dir is the fresh isolated working directory for claude/codex (empty for agy,
// which manages its own folders), and timeout is the typed deadline error the
// implementation returns when the run context wins.
type ModelRunHost interface {
	RunClaudeModel(ctx context.Context, params proto.ModelRunParams, dir string, timeout error) (proto.ModelRunAnswer, error)
	RunCodexModel(ctx context.Context, params proto.ModelRunParams, dir string, timeout error) (proto.ModelRunAnswer, error)
	RunAgyModel(ctx context.Context, params proto.ModelRunParams, agyBacked bool, timeout error) (proto.ModelRunAnswer, error)
}

// ModelInvokeRequest is the fully typed input for one isolated model.run. It
// carries no map[string]any: the protocol params are the wire type and the
// execution context is explicit. Host is the per-connection node bound by the
// caller, which is what lets one process-level Registry serve every connection
// without storing a node reference.
type ModelInvokeRequest struct {
	Plan      LaunchPlan
	Params    proto.ModelRunParams
	Timeout   error
	AgyBacked bool
	Host      ModelRunHost
}

// ModelInvoker answers one model.run for its AdapterKey. Implementations are
// stateless and safe for concurrent use; all per-connection state arrives on
// the request's Host.
type ModelInvoker interface {
	Invoke(context.Context, ModelInvokeRequest) (proto.ModelRunAnswer, error)
}
