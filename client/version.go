package client

import (
	"slices"

	mcp "github.com/reusserdesign/laravel-go-mcp"
)

// SupportedProtocolVersions are the protocol versions the client speaks,
// newest first: the stateless 2026-07-28, which servers describe through
// server/discover, and the earlier 2025-11-25 and 2025-06-18, which connect
// through initialize.
var SupportedProtocolVersions = []string{mcp.LatestProtocolVersion, "2025-11-25", "2025-06-18"}

// legacyFallbackVersion is the version the client offers through initialize
// when a server doesn't implement server/discover.
const legacyFallbackVersion = "2025-11-25"

// The _meta keys of the stateless protocol.
const (
	metaProtocolVersion    = "io.modelcontextprotocol/protocolVersion"
	metaClientCapabilities = "io.modelcontextprotocol/clientCapabilities"
	metaClientInfo         = "io.modelcontextprotocol/clientInfo"
	metaServerInfo         = "io.modelcontextprotocol/serverInfo"
)

// supported reports whether the client speaks version.
func supported(version string) bool {
	return slices.Contains(SupportedProtocolVersions, version)
}

// modern reports whether version is stateless, connecting through
// server/discover and sending its version in every request, rather than
// through initialize.
func modern(version string) bool {
	return slices.Contains(mcp.ModernProtocolVersions, version)
}

// preferredFrom is the newest version the client speaks of versions.
func preferredFrom(versions []string) (string, bool) {
	for _, version := range SupportedProtocolVersions {
		if slices.Contains(versions, version) {
			return version, true
		}
	}

	return "", false
}
