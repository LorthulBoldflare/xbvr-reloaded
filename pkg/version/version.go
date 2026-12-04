// Package version holds the build identity of the xbvr and xbvr-transcoder
// binaries. Defaults apply to `go run` / `go test`; .mise-tasks/build and
// goreleaser overwrite them with -X ldflags.
package version

var (
	Version = "CURRENT"
	Commit  = "HEAD"
	Branch  = "master"
	Date    = "moment ago"
)
