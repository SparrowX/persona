//go:build persona_dev_resources && linux

package sandboxinit

// Production binaries do not contain the development resource implementation.
const DevelopmentResourcesBuilt = true
