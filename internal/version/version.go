// Package version holds the build version, set at release time with
//
//	-ldflags "-X github.com/actindo/actindo-cli/internal/version.Version=1.2.3"
package version

// Version is the CLI version; "dev" for local builds.
var Version = "dev"

// Commit is the git commit of the build.
var Commit = ""
