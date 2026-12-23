// Package version identifies builds and the agent protocol.
package version

// Version is set at build time with -ldflags -X.
var Version = "0.0.0-dev"

// The agent protocol. A different major version is refused. The Control Plane
// supports the current and previous minor version.
const (
	ProtocolMajor = 1
	ProtocolMinor = 0
)
