//go:build windows

package aws

import (
	"context"
	"errors"
	"os/exec"
	"syscall"
)

const (
	wsaeconnrefused = syscall.Errno(10061)
	wsaehostunreach = syscall.Errno(10065)
	wsaenetunreach  = syscall.Errno(10051)
)

func isNoMetadataService(err error) bool {
	return errors.Is(err, syscall.ECONNREFUSED) ||
		errors.Is(err, syscall.EHOSTUNREACH) ||
		errors.Is(err, syscall.ENETUNREACH) ||
		errors.Is(err, wsaeconnrefused) ||
		errors.Is(err, wsaehostunreach) ||
		errors.Is(err, wsaenetunreach)
}

func shellCommand(ctx context.Context, command string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "cmd.exe")
	cmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: `cmd.exe /S /C "` + command + `"`}

	return cmd
}
