//go:build windows

package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	webview2 "github.com/jchv/go-webview2"
)

//go:embed ui.html
var uiHTML string

func main() {
	if !runGUI() {
		// WebView2 를 쓸 수 없는 PC: 글자 창으로 대신 진행
		attachConsole()
		runConsole()
	}
}

// guiUI 는 WebView2 창 화면이다. 질문(코드·ID 입력)은 화면에서 답이 올 때까지 기다린다.
type guiUI struct {
	w        webview2.WebView
	mu       sync.Mutex
	codeCh   chan string
	idCh     chan string
	closed   chan struct{}
	lastPush time.Time
}

func (g *guiUI) call(fn string, args ...any) {
	parts := make([]string, len(args))
	for i, a := range args {
		b, _ := json.Marshal(a)
		parts[i] = string(b)
	}
	js := fmt.Sprintf("window.ui && ui.%s(%s)", fn, strings.Join(parts, ","))
	g.w.Dispatch(func() { g.w.Eval(js) })
}

func (g *guiUI) progress(step, pct int, detail string) {
	// 내려받는 중에는 너무 자주 그리지 않도록 조절
	g.mu.Lock()
	if step == 2 && pct < 70 && time.Since(g.lastPush) < 100*time.Millisecond {
		g.mu.Unlock()
		return
	}
	g.lastPush = time.Now()
	g.mu.Unlock()
	g.call("progress", step, pct, detail)
}

func (g *guiUI) ready(code string)      { g.call("ready", code) }
func (g *guiUI) fail(title, msg string) { g.call("fail", title, msg) }

func (g *guiUI) askCode(errMsg string) (string, bool) {
	g.call("askCode", errMsg)
	select {
	case c := <-g.codeCh:
		return c, true
	case <-g.closed:
		return "", false
	}
}

func (g *guiUI) askID() (string, bool) {
	g.call("askID")
	select {
	case id := <-g.idCh:
		return id, true
	case <-g.closed:
		return "", false
	}
}

func (g *guiUI) ended() {
	g.call("ended")
	go func() {
		time.Sleep(3 * time.Second)
		g.w.Dispatch(func() { g.w.Terminate() })
	}()
}

func runGUI() bool {
	dataDir := filepath.Join(os.Getenv("LOCALAPPDATA"), "DWTech", "webview")
	os.MkdirAll(dataDir, 0o755)
	w := webview2.NewWithOptions(webview2.WebViewOptions{
		Debug:     false,
		AutoFocus: true,
		DataPath:  dataDir,
		WindowOptions: webview2.WindowOptions{
			Title:  "DW Tech 원격지원",
			Width:  540,
			Height: 470,
			Center: true,
			IconId: 32512, // 실행 파일에 넣은 아이콘 (rsrc_windows_amd64.syso)
		},
	})
	if w == nil {
		return false
	}
	defer w.Destroy()
	w.SetSize(540, 470, webview2.HintFixed)
	setWindowIcon(uintptr(w.Window()))

	g := &guiUI{w: w, codeCh: make(chan string, 1), idCh: make(chan string, 1), closed: make(chan struct{})}
	s := &session{ui: g}
	var startOnce sync.Once
	busy := false
	var busyMu sync.Mutex
	start := func() {
		busyMu.Lock()
		if busy {
			busyMu.Unlock()
			return
		}
		busy = true
		busyMu.Unlock()
		go func() {
			if c := s.code; c != "" || codeFromFilename() != "" {
				if c == "" {
					c = codeFromFilename()
				}
				g.call("setCode", c)
			}
			s.run()
			busyMu.Lock()
			busy = false
			busyMu.Unlock()
		}()
	}

	w.Bind("dwStart", func() { startOnce.Do(start) })
	w.Bind("dwSubmitCode", func(code string) {
		code = cleanID(code)
		if sixDigits.MatchString(code) {
			g.call("setCode", code)
			select {
			case g.codeCh <- code:
			default:
			}
		}
	})
	w.Bind("dwSubmitID", func(id string) {
		id = cleanID(id)
		if idDigits.MatchString(id) {
			select {
			case g.idCh <- id:
			default:
			}
		}
	})
	w.Bind("dwRetry", func() {
		go func() {
			s.reset()
			start()
		}()
	})
	w.Bind("dwDisconnect", func() {
		go func() {
			s.stop()
			g.ended()
		}()
	})
	w.Bind("dwClose", func() { w.Dispatch(func() { w.Terminate() }) })

	w.SetHtml(uiHTML)
	w.Run()

	// 창이 닫히면 원격도 끝낸다
	close(g.closed)
	s.stop()
	return true
}

// attachConsole 은 GUI 프로그램에 글자 창을 붙인다 (WebView2 가 없을 때).
func attachConsole() {
	k := syscall.NewLazyDLL("kernel32.dll")
	k.NewProc("AllocConsole").Call()
	k.NewProc("SetConsoleOutputCP").Call(65001)
	k.NewProc("SetConsoleCP").Call(65001)
	if f, err := os.OpenFile("CONOUT$", os.O_RDWR, 0); err == nil {
		os.Stdout, os.Stderr = f, f
	}
	if f, err := os.OpenFile("CONIN$", os.O_RDWR, 0); err == nil {
		os.Stdin = f
	}
}

// rustdeskPIDs 는 실행 중인 RustDesk 관련 프로세스 번호를 모두 찾는다.
// (이름이 rustdesk 로 시작: rustdesk.exe, 서버 정보가 들어간 rustdesk-host=...exe 등)
func rustdeskPIDs() []string {
	cmd := exec.Command("tasklist", "/FO", "CSV", "/NH")
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	out, err := cmd.Output()
	if err != nil {
		return nil
	}
	var pids []string
	for _, line := range strings.Split(string(out), "\n") {
		cols := strings.Split(strings.TrimSpace(line), "\",\"")
		if len(cols) < 2 {
			continue
		}
		name := strings.ToLower(strings.TrimPrefix(cols[0], "\""))
		if strings.HasPrefix(name, "rustdesk") {
			pids = append(pids, strings.Trim(cols[1], "\""))
		}
	}
	return pids
}

// running 은 RustDesk 가 이미 실행 중인지 확인한다.
func running() bool { return len(rustdeskPIDs()) > 0 }

func taskkill(args ...string) {
	cmd := exec.Command("taskkill", append(args, "/T", "/F")...)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	cmd.Run()
}

// killTree 는 프로세스와 그 자식 프로세스를 모두 끈다.
func killTree(pid int) { taskkill("/PID", fmt.Sprint(pid)) }

// setWindowIcon 은 제목 표시줄(작은 아이콘)과 작업 표시줄(큰 아이콘)에 앱 아이콘을 넣는다.
func setWindowIcon(hwnd uintptr) {
	if hwnd == 0 {
		return
	}
	user32 := syscall.NewLazyDLL("user32.dll")
	kernel32 := syscall.NewLazyDLL("kernel32.dll")
	loadImage := user32.NewProc("LoadImageW")
	sendMessage := user32.NewProc("SendMessageW")
	getMetrics := user32.NewProc("GetSystemMetrics")
	hinst, _, _ := kernel32.NewProc("GetModuleHandleW").Call(0)
	const (
		imageIcon   = 1
		lrShared    = 0x8000
		wmSetIcon   = 0x0080
		iconSmall   = 0
		iconBig     = 1
		smCxSmIcon  = 49
		smCySmIcon  = 50
		smCxIcon    = 11
		smCyIcon    = 12
		iconGroupID = 32512
	)
	sx, _, _ := getMetrics.Call(smCxSmIcon)
	sy, _, _ := getMetrics.Call(smCySmIcon)
	bx, _, _ := getMetrics.Call(smCxIcon)
	by, _, _ := getMetrics.Call(smCyIcon)
	if small, _, _ := loadImage.Call(hinst, iconGroupID, imageIcon, sx, sy, lrShared); small != 0 {
		sendMessage.Call(hwnd, wmSetIcon, iconSmall, small)
	}
	if big, _, _ := loadImage.Call(hinst, iconGroupID, imageIcon, bx, by, lrShared); big != 0 {
		sendMessage.Call(hwnd, wmSetIcon, iconBig, big)
	}
}

// killElevated 는 관리자 권한으로 실행된 RustDesk(수락 및 권한 상승)까지 끄기 위해
// Windows 에 권한을 요청해 taskkill 을 실행한다. (일반 종료가 실패했을 때만 사용)
func killElevated() {
	verb, _ := syscall.UTF16PtrFromString("runas")
	file, _ := syscall.UTF16PtrFromString("taskkill.exe")
	params, _ := syscall.UTF16PtrFromString(`/F /T /FI "IMAGENAME eq rustdesk*"`)
	shell := syscall.NewLazyDLL("shell32.dll").NewProc("ShellExecuteW")
	shell.Call(0, uintptr(unsafe.Pointer(verb)), uintptr(unsafe.Pointer(file)), uintptr(unsafe.Pointer(params)), 0, 0)
}

// killAllRustdesk 는 RustDesk 관련 프로세스를 모두 끈다.
// 시작할 때 RustDesk 가 하나도 없음을 확인했으므로, 이때 남은 것은 모두 이 프로그램이 띄운 것이다.
func killAllRustdesk() {
	for _, pid := range rustdeskPIDs() {
		taskkill("/PID", pid)
	}
}

// getIDOutput 은 "rustdesk.exe --get-id" 를 창 없이 실행해 출력을 돌려준다.
func getIDOutput(exe string, timeout time.Duration) string {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "--get-id")
	cmd.Dir = filepath.Dir(exe)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	out, _ := cmd.Output()
	return string(out)
}
