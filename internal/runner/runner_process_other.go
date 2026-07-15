//go:build !darwin && !linux

package runner

import "os/exec"

func configureProcessGroup(*exec.Cmd) {}
