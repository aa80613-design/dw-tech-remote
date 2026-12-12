//go:build !windows

package main

import (
	"context"
	"os/exec"
	"time"
)

// 개발·테스트용 (Windows 가 아닌 환경)
func main() { runConsole() }

// 개발 환경 테스트용: 이름에 rustdesk-host= 가 들어간 프로세스를 RustDesk 로 본다.
func running() bool { return exec.Command("pgrep", "-f", "rustdesk-host=").Run() == nil }

func killTree(pid int) {}
func killAllRustdesk() { exec.Command("pkill", "-9", "-f", "rustdesk-host=").Run() }
func killElevated()    {}

func getIDOutput(exe string, timeout time.Duration) string {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	out, _ := exec.CommandContext(ctx, exe, "--get-id").Output()
	return string(out)
}
