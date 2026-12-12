//go:build windows

package main

import (
	"context"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// getIDOutput 은 "rustdesk.exe --get-id" 를 창 없이 실행해 출력을 돌려준다.
// RustDesk 는 출력이 파이프로 연결돼 있을 때만 결과를 쓰므로 Output() 으로 받는다.
func getIDOutput(exe string, timeout time.Duration) string {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "--get-id")
	cmd.Dir = filepath.Dir(exe)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	out, _ := cmd.Output()
	return string(out)
}

// setupConsole 은 콘솔 출력을 UTF-8 로 바꿔 한글이 깨지지 않게 한다.
func setupConsole() {
	k := syscall.NewLazyDLL("kernel32.dll")
	k.NewProc("SetConsoleOutputCP").Call(65001)
	k.NewProc("SetConsoleCP").Call(65001)
}

// running 은 RustDesk 가 이미 실행 중인지 확인한다.
func running() bool {
	cmd := exec.Command("tasklist", "/FO", "CSV", "/NH")
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	out, err := cmd.Output()
	if err != nil {
		return false
	}
	for _, line := range strings.Split(strings.ToLower(string(out)), "\n") {
		if strings.HasPrefix(line, "\"rustdesk") {
			return true
		}
	}
	return false
}
