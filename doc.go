// Package sandbox runs processes in isolated sandboxes on one host.
//
// The core package holds the backend-neutral model: Backend, Sandbox and
// Process; Spec and ProcessSpec; isolation Properties and Presets; Features
// a backend honours; a Registry; and Select, which picks the first allowed
// backend that provides every required property and refuses otherwise
// (never downgrading). Drivers live in sub-packages (oci/runc, host) and the
// test fakes and driver contract suite in sandboxtest.
//
// The module imports nothing from its users (wisp, gha-scaleset). Design:
// wisp RFC 057 (module) and RFC 056 (isolation properties).
package sandbox
