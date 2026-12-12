//go:build windows

package main

import (
	"os/exec"
	"strings"
	"syscall"
)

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
