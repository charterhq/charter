// Package runner is the runner of package scripts: it connects to the core, takes a call and runs the
// script in a sandbox (contracts of spec 014: one unprivileged user, no capabilities, a seccomp filter
// that leaves only unix sockets, limits, cleaning after every call). It works on Linux only.
package runner
