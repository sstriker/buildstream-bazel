//go:build !linux

package sandbox

import "errors"

// Available returns whether Run works.
func Available() bool { return false }

// Run runs a command in a sandbox.
func Run(Command) error { return errors.New("namespaces are specific to Linux") }
