//go:build !windows

package main

import (
	"context"
	"os/exec"
	"time"
)

// 개발·테스트용 (Windows 가 아닌 환경)
func main() { runConsole() }

func running() bool { return false }

func killTree(pid int) {}
func killAllRustdesk() {}

func getIDOutput(exe string, timeout time.Duration) string {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	out, _ := exec.CommandContext(ctx, exe, "--get-id").Output()
	return string(out)
}
