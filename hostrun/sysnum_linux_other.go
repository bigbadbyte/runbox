//go:build linux && !amd64 && !arm64

package hostrun

// sysSetns: unknown here; the helper refuses to join a namespace.
const sysSetns = -1
