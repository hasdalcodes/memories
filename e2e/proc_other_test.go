//go:build !linux && !freebsd

package e2e

import "os/exec"

func killWithParent(*exec.Cmd) {}
