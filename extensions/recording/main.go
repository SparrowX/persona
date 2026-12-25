// Command recording runs the official Meeting recording extension over the Persona
// stdio RPC protocol and local HTTP socket.
//
//persona:layer application
package main

import (
	recordingext "github.com/nwverse/persona-extensions/extensions/recording/internal/recording"
	"github.com/nwverse/persona/sdk/go/ext"
)

func main() { ext.Main(recordingext.ProgramWithManifest(manifest)) }
