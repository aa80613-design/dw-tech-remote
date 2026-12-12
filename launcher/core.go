package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

// 서버 주소는 빌드할 때 -ldflags "-X main.serverBase=..." 로 넣는다.
var serverBase = "http://127.0.0.1"

// fallbackBase 는 serverBase(HTTPS 도메인)에 접속하지 못할 때 쓰는 예비 주소다.
// 오래된 Windows 처럼 인증서를 확인하지 못하는 PC 를 위한 것. -X main.fallbackBase=... 로 넣는다.
var fallbackBase = ""

// switchToFallback 은 예비 주소로 바꿀 수 있으면 바꾸고 true 를 돌려준다.
func switchToFallback() bool {
	if fallbackBase == "" || serverBase == fallbackBase {
		return false
	}
	serverBase = fallbackBase
	return true
}

const version = "1.2.0"

// 화면(GUI 또는 콘솔)이 구현하는 인터페이스
type ui interface {
	progress(step int, pct int, detail string) // step: 0~5
	ready(code string)
	fail(title, msg string)
	askCode(errMsg string) (string, bool) // false: 취소
	askID() (string, bool)
	ended()
}

// 진행 단계 (디자인 초안의 6단계)
var stepLabels = []string{
	"접속 코드 확인",
	"연결 설정 받기",
	"원격 프로그램 준비",
	"원격 프로그램 실행",
	"이 PC의 원격 ID 확인",
	"담당자에게 연결 준비 알림",
}

type launcherConfig struct {
	Host      string `json:"host"`
	Key       string `json:"key"`
	ClientURL string `json:"clientUrl"`
	ClientLen int64  `json:"clientSize"`
}

type session struct {
	ui      ui
	code    string
	mu      sync.Mutex
	cmd     *exec.Cmd
	started bool // 이 프로그램이 RustDesk 를 띄웠는지
	restore func()
	readyOK bool
	stopped bool
}

type apiErr struct {
	status int
	msg    string
}

func (e *apiErr) Error() string { return e.msg }

var httpClient = &http.Client{Timeout: 30 * time.Second}

// run 은 연결 준비를 처음부터 끝까지 진행한다. 준비가 끝나면 바로 돌아오고,
// RustDesk 가 닫히면 ui.ended() 가 따로 불린다.
func (s *session) run() {
	if err := s.prepare(); err != nil {
		s.cleanup()
		if err == errCancelled {
			return
		}
		title := "연결을 준비하지 못했습니다"
		if strings.Contains(err.Error(), "서버에 연결하지 못했습니다") {
			title = "서버에 연결하지 못했습니다"
		}
		s.ui.fail(title, err.Error())
	}
}

var errCancelled = errors.New("cancelled")

func (s *session) prepare() error {
	if s.code == "" {
		s.code = codeFromFilename()
	}
	errMsg := ""
	for {
		if s.code == "" {
			c, ok := s.ui.askCode(errMsg)
			if !ok {
				return errCancelled
			}
			s.code = c
		}
		s.ui.progress(0, 2, "진행 중")
		err := postJSON("/api/code/verify", map[string]string{"code": s.code}, nil)
		if err == nil {
			break
		}
		var ae *apiErr
		if errors.As(err, &ae) && (ae.status == 404 || ae.status == 400) {
			// 코드가 틀리거나 만료됨 → 새 코드를 입력받는다
			s.code = ""
			errMsg = ae.msg
			continue
		}
		return err
	}
	s.ui.progress(1, 9, "진행 중")
	var cfg launcherConfig
	if err := getJSON("/api/launcher/config", &cfg); err != nil {
		return err
	}
	if cfg.Host == "" || cfg.Key == "" || cfg.ClientURL == "" {
		return errors.New("서버 설정이 올바르지 않습니다. 담당자에게 연락해 주세요.")
	}

	if running() {
		return errors.New("RustDesk 가 이미 실행 중입니다. 열려 있는 RustDesk 를 모두 닫고 다시 시도해 주세요.")
	}

	s.ui.progress(2, 15, "")
	exe, err := ensureClient(cfg, func(got, total int64) {
		pct := 15
		if total > 0 {
			pct = 15 + int(55*got/total)
		}
		s.ui.progress(2, pct, fmt.Sprintf("%.1f / %.1fMB", float64(got)/1048576, float64(total)/1048576))
	})
	if err != nil {
		return err
	}

	restore, err := writeConfig(cfg)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.restore = restore
	s.mu.Unlock()

	s.ui.progress(3, 72, "진행 중")
	s.mu.Lock()
	stopped := s.stopped
	s.mu.Unlock()
	if stopped { // 창이 이미 닫혔으면 원격 프로그램을 켜지 않는다
		return errCancelled
	}
	cmd := exec.Command(exe)
	cmd.Dir = filepath.Dir(exe)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("원격 프로그램을 실행하지 못했습니다: %v", err)
	}
	s.mu.Lock()
	s.cmd = cmd
	s.started = true
	s.mu.Unlock()
	// 휴대용 RustDesk 는 실제 프로그램을 따로 띄우고 처음 프로세스는 바로 끝날 수 있다.
	// 그래서 종료 여부는 이 프로세스가 아니라 RustDesk 프로세스 목록으로 판단한다 (watch).
	go func() {
		cmd.Wait()
		s.mu.Lock()
		if s.cmd == cmd {
			s.cmd = nil
		}
		s.mu.Unlock()
	}()

	s.ui.progress(4, 80, "진행 중")
	id := autoID(exe, 45*time.Second, func(p int) { s.ui.progress(4, p, "진행 중") })
	if id == "" {
		var ok bool
		if id, ok = s.ui.askID(); !ok {
			return errCancelled
		}
	}

	s.ui.progress(5, 94, "진행 중")
	if err := postJSON("/api/code/launcher", map[string]string{"code": s.code, "rdId": id}, nil); err != nil {
		return err
	}
	s.mu.Lock()
	s.readyOK = true
	s.mu.Unlock()
	s.ui.progress(5, 100, "완료")
	s.ui.ready(s.code)
	go s.watch()
	return nil
}

// watch 는 준비가 끝난 뒤 RustDesk 가 모두 닫혔는지 지켜본다.
// 고객이 RustDesk 창을 직접 닫으면 원격이 끝난 것으로 보고 정리한다.
func (s *session) watch() {
	gone := 0
	for {
		time.Sleep(2 * time.Second)
		s.mu.Lock()
		stopped := s.stopped
		s.mu.Unlock()
		if stopped {
			return
		}
		if running() {
			gone = 0
			continue
		}
		if gone++; gone >= 2 { // 두 번 연속 없으면 종료로 본다
			s.mu.Lock()
			s.stopped = true
			s.mu.Unlock()
			s.cleanup()
			s.ui.ended()
			return
		}
	}
}

// stop 은 원격 프로그램을 끄고 설정을 되돌린다 (연결 끊기 / 창 닫기).
func (s *session) stop() {
	s.mu.Lock()
	s.stopped = true
	s.mu.Unlock()
	s.cleanup()
}

func (s *session) cleanup() {
	s.mu.Lock()
	cmd, restore, started := s.cmd, s.restore, s.started
	s.cmd, s.restore, s.started = nil, nil, false
	s.mu.Unlock()
	if cmd != nil && cmd.Process != nil {
		killTree(cmd.Process.Pid)
		cmd.Process.Kill()
	}
	if started {
		// 처음 프로세스가 이미 끝났어도 RustDesk 가 띄운 프로세스(화면 공유·연결 관리)가
		// 남아 원격이 계속되므로, RustDesk 관련 프로세스를 모두 끈다.
		// (시작할 때 다른 RustDesk 가 없음을 확인했으므로 모두 이 프로그램이 띄운 것)
		for i := 0; i < 5 && running(); i++ {
			killAllRustdesk()
			time.Sleep(400 * time.Millisecond)
		}
		if running() {
			killElevated() // 관리자 권한으로 실행된 RustDesk 가 남은 경우
		}
	}
	if restore != nil {
		restore()
	}
}

// reset 은 "다시 시도" 전에 상태를 초기화한다 (코드는 유지).
func (s *session) reset() {
	s.cleanup()
	s.mu.Lock()
	s.readyOK, s.stopped = false, false
	s.mu.Unlock()
}

// ---------------------------------------------------------------------------

var codeRe = regexp.MustCompile(`(?:^|[^0-9])([0-9]{6})(?:[^0-9]|$)`)
var sixDigits = regexp.MustCompile(`^[0-9]{6}$`)
var idDigits = regexp.MustCompile(`^[0-9]{6,12}$`)

func codeFromFilename() string {
	name := filepath.Base(os.Args[0])
	if m := codeRe.FindStringSubmatch(name); m != nil {
		return m[1]
	}
	return ""
}

func decodeResp(resp *http.Response, out any) error {
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 300 {
		var e struct {
			Error string `json:"error"`
		}
		msg := fmt.Sprintf("서버 응답 오류 (%d)", resp.StatusCode)
		if json.Unmarshal(body, &e) == nil && e.Error != "" {
			msg = e.Error
		}
		return &apiErr{status: resp.StatusCode, msg: msg}
	}
	if out != nil {
		return json.Unmarshal(body, out)
	}
	return nil
}

var errNetwork = errors.New("서버에 연결하지 못했습니다. 인터넷 연결을 확인해 주세요.")

func getJSON(path string, out any) error {
	resp, err := httpClient.Get(serverBase + path)
	if err != nil && switchToFallback() {
		resp, err = httpClient.Get(serverBase + path)
	}
	if err != nil {
		return errNetwork
	}
	return decodeResp(resp, out)
}

func postJSON(path string, in any, out any) error {
	b, _ := json.Marshal(in)
	resp, err := httpClient.Post(serverBase+path, "application/json", bytes.NewReader(b))
	if err != nil && switchToFallback() {
		resp, err = httpClient.Post(serverBase+path, "application/json", bytes.NewReader(b))
	}
	if err != nil {
		return errNetwork
	}
	return decodeResp(resp, out)
}

// ensureClient 는 서버의 RustDesk 를 %LOCALAPPDATA%\DWTech 에 받아 둔다.
// 파일 이름에 서버 주소와 키를 넣어 RustDesk 가 DW Tech 서버를 쓰게 한다.
func ensureClient(cfg launcherConfig, onProgress func(got, total int64)) (string, error) {
	dir := filepath.Join(os.Getenv("LOCALAPPDATA"), "DWTech")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("폴더를 만들지 못했습니다: %v", err)
	}
	name := fmt.Sprintf("rustdesk-host=%s,key=%s,.exe", cfg.Host, cfg.Key)
	path := filepath.Join(dir, name)
	if st, err := os.Stat(path); err == nil && (cfg.ClientLen == 0 || st.Size() == cfg.ClientLen) {
		onProgress(cfg.ClientLen, cfg.ClientLen)
		return path, nil
	}
	old, _ := filepath.Glob(filepath.Join(dir, "rustdesk-host=*.exe"))
	for _, f := range old {
		os.Remove(f)
	}

	dl := &http.Client{Timeout: 10 * time.Minute}
	resp, err := dl.Get(serverBase + cfg.ClientURL)
	if err != nil {
		return "", errors.New("원격 프로그램을 내려받지 못했습니다. 인터넷 연결을 확인해 주세요.")
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return "", fmt.Errorf("원격 프로그램을 내려받지 못했습니다 (%d).", resp.StatusCode)
	}
	total := cfg.ClientLen
	if total == 0 {
		total = resp.ContentLength
	}
	tmp := path + ".part"
	f, err := os.Create(tmp)
	if err != nil {
		return "", fmt.Errorf("파일을 저장하지 못했습니다: %v", err)
	}
	var got int64
	buf := make([]byte, 256*1024)
	last := time.Time{}
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			if _, werr := f.Write(buf[:n]); werr != nil {
				f.Close()
				os.Remove(tmp)
				return "", fmt.Errorf("파일을 저장하지 못했습니다: %v", werr)
			}
			got += int64(n)
			if time.Since(last) > 150*time.Millisecond {
				onProgress(got, total)
				last = time.Now()
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			f.Close()
			os.Remove(tmp)
			return "", errors.New("내려받기가 중간에 끊겼습니다. 다시 시도해 주세요.")
		}
	}
	f.Close()
	if total > 0 && got != total {
		os.Remove(tmp)
		return "", errors.New("내려받기가 중간에 끊겼습니다. 다시 시도해 주세요.")
	}
	onProgress(got, got)
	if err := os.Rename(tmp, path); err != nil {
		return "", fmt.Errorf("파일을 저장하지 못했습니다: %v", err)
	}
	return path, nil
}

func rustdeskConfigDir() string {
	return filepath.Join(os.Getenv("APPDATA"), "RustDesk", "config")
}

// writeConfig 는 RustDesk 설정(RustDesk2.toml)을 DW Tech 서버 + 수락 클릭 방식으로 바꾼다.
// 기존 설정이 있으면 기억해 두었다가 끝나면 되돌린다.
func writeConfig(cfg launcherConfig) (func(), error) {
	dir := rustdeskConfigDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("설정 폴더를 만들지 못했습니다: %v", err)
	}
	path := filepath.Join(dir, "RustDesk2.toml")
	original, readErr := os.ReadFile(path)
	hadOriginal := readErr == nil

	q := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "") + "'" }
	content := strings.Join([]string{
		"rendezvous_server = " + q(cfg.Host+":21116"),
		"nat_type = 1",
		"serial = 0",
		"",
		"[options]",
		"custom-rendezvous-server = " + q(cfg.Host),
		"relay-server = " + q(cfg.Host),
		"key = " + q(cfg.Key),
		"approve-mode = 'click'",
		"",
	}, "\r\n")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		return nil, fmt.Errorf("설정을 저장하지 못했습니다: %v", err)
	}
	return func() {
		if hadOriginal {
			os.WriteFile(path, original, 0o644)
		}
	}, nil
}

var idFileRe = regexp.MustCompile(`(?m)^\s*id\s*=\s*['"]([0-9]{6,12})['"]`)
var idOutRe = regexp.MustCompile(`([0-9]{6,12})`)

// 예전 버전처럼 설정 파일에 ID 가 그대로 있을 때만 쓴다 (최신 버전은 enc_id 로 암호화).
func readIDFile() string {
	b, err := os.ReadFile(filepath.Join(rustdeskConfigDir(), "RustDesk.toml"))
	if err != nil {
		return ""
	}
	if m := idFileRe.FindSubmatch(b); m != nil {
		return string(m[1])
	}
	return ""
}

// autoID 는 "rustdesk.exe --get-id" 로 ID 를 묻는다. 못 읽으면 "".
func autoID(exe string, limit time.Duration, onProgress func(int)) string {
	start := time.Now()
	deadline := start.Add(limit)
	time.Sleep(3 * time.Second)
	for time.Now().Before(deadline) {
		onProgress(80 + int(12*time.Since(start)/limit))
		out := strings.Join(strings.Fields(getIDOutput(exe, 15*time.Second)), "")
		if m := idOutRe.FindString(out); m != "" {
			return m
		}
		if id := readIDFile(); id != "" {
			return id
		}
		time.Sleep(2 * time.Second)
	}
	return ""
}

func cleanID(s string) string { return strings.Join(strings.Fields(s), "") }
