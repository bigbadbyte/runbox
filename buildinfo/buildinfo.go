// Package buildinfo holds the build's version, set at link time for every
// binary (scripts/build.sh, RFC 012):
//
//	-ldflags "-X github.com/bigbadbyte/runbox/buildinfo.Version=<v>"
package buildinfo

// Version is "dev" in builds without the flag.
var Version = "dev"
