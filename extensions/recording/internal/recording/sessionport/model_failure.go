package sessionport

import "github.com/nwverse/persona/sdk/go/wire"

// ModelFailure is what a failed model call says about the next one with the same input: one of the values below.
type ModelFailure struct{ name string }

func (f ModelFailure) String() string { return f.name }

var (
	// ModelFailedOnTheWay: nothing about the input (the provider's error, no connection, the host's settings or
	// database out of reach).
	ModelFailedOnTheWay = ModelFailure{"failed on the way"}
	// ModelNone and ModelPaused: there is no model to call now, whatever the input (none set up, or none may be paid).
	ModelNone   = ModelFailure{"no model"}
	ModelPaused = ModelFailure{"paused"}
	// ModelRefused, ModelTimedOut and ModelNoJSON: a model read this input and failed on it.
	ModelRefused  = ModelFailure{"refused"}
	ModelTimedOut = ModelFailure{"out of time"}
	ModelNoJSON   = ModelFailure{"no JSON"}
)

// ModelFailureOf sorts the error of AssignedModel by the host's code, for every use of it alike. The words of a message
// are never read, and an error without a code (the host did not answer) says nothing about the input.
func ModelFailureOf(err error) ModelFailure {
	if se := AsError(err); se != nil && se.code != "" {
		switch se.code {
		case "unsupported", "spending_cap_exceeded", wire.ModelErrorCodeModelUnavailable:
			return ModelNone
		case wire.ModelErrorCodeModelPaused:
			return ModelPaused
		case wire.ModelErrorCodeModelRefused:
			return ModelRefused
		case wire.ModelErrorCodeTimeout:
			return ModelTimedOut
		case wire.ModelErrorCodeInvalidOutput:
			return ModelNoJSON
		}
		return ModelFailedOnTheWay
	}
	return ModelFailedOnTheWay
}
