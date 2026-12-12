// DW Tech 원격지원 실행 프로그램 (Windows)
//
// 하는 일:
//  1. 파일 이름에 들어 있는 6자리 접속 코드를 읽는다 (없으면 직접 입력받음)
//  2. 서버에서 코드가 유효한지 확인한다
//  3. RustDesk 를 내려받아 DW Tech 서버와 "수락 클릭" 방식으로 설정한 뒤 실행한다
//  4. RustDesk ID 를 읽어 서버로 보낸다 → 담당자 관리 화면에 "연결 준비됨" 표시
//  5. 고객은 담당자가 접속할 때 RustDesk 창의 "수락"만 누르면 된다
//
// 빌드: GOOS=windows GOARCH=amd64 go build -ldflags "-X main.serverBase=http://서버주소" -o DWTech-Remote.exe
package main

import (
	"bufio"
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
	"time"
)

var serverBase = "http://127.0.0.1"

const version = "1.0.1"

type launcherConfig struct {
	Host      string `json:"host"`
	Key       string `json:"key"`
	ClientURL string `json:"clientUrl"`
	ClientLen int64  `json:"clientSize"`
}

var httpClient = &http.Client{Timeout: 30 * time.Second}

func main() {
	setupConsole()
	fmt.Println("==============================================")
	fmt.Println("   DW Tech 원격지원 프로그램  (v" + version + ")")
	fmt.Println("==============================================")
	fmt.Println()

	if err := run(); err != nil {
		fmt.Println()
		fmt.Println("[오류] " + err.Error())
		fmt.Println()
		fmt.Println("문제가 계속되면 홈페이지의 안내에 따라 담당자에게 연락해 주세요.")
		waitEnter()
		os.Exit(1)
	}
}

func run() error {
	code := codeFromFilename()
	if code == "" {
		var err error
		if code, err = askCode(); err != nil {
			return err
		}
	}

	step("접속 코드 확인 중... (" + code + ")")
	if err := postJSON("/api/code/verify", map[string]string{"code": code}, nil); err != nil {
		return err
	}

	step("연결 설정을 가져오는 중...")
	var cfg launcherConfig
	if err := getJSON("/api/launcher/config", &cfg); err != nil {
		return err
	}
	if cfg.Host == "" || cfg.Key == "" || cfg.ClientURL == "" {
		return errors.New("서버 설정이 올바르지 않습니다.")
	}

	if running() {
		return errors.New("RustDesk 가 이미 실행 중입니다. 열려 있는 RustDesk 를 모두 닫고 이 프로그램을 다시 실행해 주세요.")
	}

	exe, err := ensureClient(cfg)
	if err != nil {
		return err
	}

	restore, err := writeConfig(cfg)
	if err != nil {
		return err
	}
	defer restore()

	step("원격 프로그램 실행 중...")
	cmd := exec.Command(exe)
	cmd.Dir = filepath.Dir(exe)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("원격 프로그램을 실행하지 못했습니다: %v", err)
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()

	step("이 PC의 원격 ID 확인 중...")
	id, err := waitForID(exe, 45*time.Second)
	if err != nil {
		return err
	}

	step("담당자에게 연결 준비 알림 보내는 중...")
	if err := postJSON("/api/code/launcher", map[string]string{"code": code, "rdId": id}, nil); err != nil {
		return err
	}

	fmt.Println()
	fmt.Println("----------------------------------------------")
	fmt.Println(" 연결 준비가 끝났습니다.")
	fmt.Println()
	fmt.Println(" 담당자가 곧 접속합니다. RustDesk 창에")
	fmt.Println(" 연결 요청이 뜨면  [수락]  을 눌러 주세요.")
	fmt.Println()
	fmt.Println(" 원격을 끝내려면 RustDesk 창을 닫으세요.")
	fmt.Println(" (이 창은 그대로 두세요)")
	fmt.Println("----------------------------------------------")

	<-exited
	fmt.Println()
	fmt.Println("원격지원이 종료되었습니다. 이 창은 닫으셔도 됩니다.")
	time.Sleep(3 * time.Second)
	return nil
}

// ---------------------------------------------------------------------------

var codeRe = regexp.MustCompile(`(?:^|[^0-9])([0-9]{6})(?:[^0-9]|$)`)

func codeFromFilename() string {
	name := filepath.Base(os.Args[0])
	if m := codeRe.FindStringSubmatch(name); m != nil {
		return m[1]
	}
	return ""
}

func askCode() (string, error) {
	reader := bufio.NewReader(os.Stdin)
	for i := 0; i < 10; i++ {
		fmt.Print("담당자에게 받은 6자리 접속 코드를 입력하고 Enter: ")
		line, err := reader.ReadString('\n')
		line = strings.TrimSpace(line)
		if regexp.MustCompile(`^[0-9]{6}$`).MatchString(line) {
			return line, nil
		}
		if err != nil {
			break
		}
		fmt.Println("  숫자 6자리를 입력해 주세요.")
	}
	return "", errors.New("접속 코드를 입력받지 못했습니다.")
}

func step(msg string) { fmt.Println(" ▶ " + msg) }

func waitEnter() {
	fmt.Print("Enter 키를 누르면 창이 닫힙니다.")
	bufio.NewReader(os.Stdin).ReadString('\n')
}

type apiError struct {
	Error string `json:"error"`
}

func decodeResp(resp *http.Response, out any) error {
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 300 {
		var e apiError
		if json.Unmarshal(body, &e) == nil && e.Error != "" {
			return errors.New(e.Error)
		}
		return fmt.Errorf("서버 응답 오류 (%d)", resp.StatusCode)
	}
	if out != nil {
		return json.Unmarshal(body, out)
	}
	return nil
}

func getJSON(path string, out any) error {
	resp, err := httpClient.Get(serverBase + path)
	if err != nil {
		return errors.New("서버에 연결하지 못했습니다. 인터넷 연결을 확인해 주세요.")
	}
	return decodeResp(resp, out)
}

func postJSON(path string, in any, out any) error {
	b, _ := json.Marshal(in)
	resp, err := httpClient.Post(serverBase+path, "application/json", bytes.NewReader(b))
	if err != nil {
		return errors.New("서버에 연결하지 못했습니다. 인터넷 연결을 확인해 주세요.")
	}
	return decodeResp(resp, out)
}

// ensureClient 는 서버의 RustDesk 를 %LOCALAPPDATA%\DWTech 에 받아 둔다.
// 파일 이름에 서버 주소와 키를 넣어 RustDesk 가 DW Tech 서버를 쓰게 한다.
func ensureClient(cfg launcherConfig) (string, error) {
	dir := filepath.Join(os.Getenv("LOCALAPPDATA"), "DWTech")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("폴더를 만들지 못했습니다: %v", err)
	}
	name := fmt.Sprintf("rustdesk-host=%s,key=%s,.exe", cfg.Host, cfg.Key)
	path := filepath.Join(dir, name)
	if st, err := os.Stat(path); err == nil && (cfg.ClientLen == 0 || st.Size() == cfg.ClientLen) {
		return path, nil
	}
	// 예전 버전 파일 정리
	old, _ := filepath.Glob(filepath.Join(dir, "rustdesk-host=*.exe"))
	for _, f := range old {
		os.Remove(f)
	}

	step("원격 프로그램 내려받는 중... (처음 한 번만, 약 25MB)")
	dl := &http.Client{Timeout: 10 * time.Minute}
	resp, err := dl.Get(serverBase + cfg.ClientURL)
	if err != nil {
		return "", errors.New("원격 프로그램을 내려받지 못했습니다. 인터넷 연결을 확인해 주세요.")
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return "", fmt.Errorf("원격 프로그램을 내려받지 못했습니다 (%d).", resp.StatusCode)
	}
	tmp := path + ".part"
	f, err := os.Create(tmp)
	if err != nil {
		return "", fmt.Errorf("파일을 저장하지 못했습니다: %v", err)
	}
	n, err := io.Copy(f, resp.Body)
	f.Close()
	if err != nil || (cfg.ClientLen > 0 && n != cfg.ClientLen) {
		os.Remove(tmp)
		return "", errors.New("내려받기가 중간에 끊겼습니다. 다시 실행해 주세요.")
	}
	if err := os.Rename(tmp, path); err != nil {
		return "", fmt.Errorf("파일을 저장하지 못했습니다: %v", err)
	}
	return path, nil
}

func rustdeskConfigDir() string {
	return filepath.Join(os.Getenv("APPDATA"), "RustDesk", "config")
}

// writeConfig 는 RustDesk 설정(RustDesk2.toml)을 DW Tech 서버 + 수락 클릭 방식으로 바꾼다.
// 기존 설정이 있으면 백업해 두었다가, 원격이 끝나면 되돌린다.
func writeConfig(cfg launcherConfig) (func(), error) {
	dir := rustdeskConfigDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return func() {}, fmt.Errorf("설정 폴더를 만들지 못했습니다: %v", err)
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
		return func() {}, fmt.Errorf("설정을 저장하지 못했습니다: %v", err)
	}
	return func() {
		if hadOriginal {
			os.WriteFile(path, original, 0o644)
		}
	}, nil
}

var idRe = regexp.MustCompile(`(?m)^\s*id\s*=\s*['"]([0-9]{6,12})['"]`)
var idOutRe = regexp.MustCompile(`([0-9]{6,12})`)

// readIDFile 은 예전 버전처럼 설정 파일에 ID 가 그대로 있을 때만 쓴다.
// (최신 RustDesk 는 enc_id 로 암호화해 저장하므로 보통 비어 있다)
func readIDFile() string {
	b, err := os.ReadFile(filepath.Join(rustdeskConfigDir(), "RustDesk.toml"))
	if err != nil {
		return ""
	}
	if m := idRe.FindSubmatch(b); m != nil {
		return string(m[1])
	}
	return ""
}

// readIDCommand 는 "rustdesk.exe --get-id" 로 RustDesk 에게 직접 ID 를 묻는다.
func readIDCommand(exe string) string {
	out := getIDOutput(exe, 15*time.Second)
	if m := idOutRe.FindString(strings.TrimSpace(out)); m != "" {
		return m
	}
	return ""
}

func waitForID(exe string, limit time.Duration) (string, error) {
	deadline := time.Now().Add(limit)
	time.Sleep(3 * time.Second) // RustDesk 가 처음 켜지며 ID 를 만들 시간
	for time.Now().Before(deadline) {
		if id := readIDCommand(exe); id != "" {
			return id, nil
		}
		if id := readIDFile(); id != "" {
			return id, nil
		}
		time.Sleep(2 * time.Second)
	}
	// 자동으로 못 읽으면 고객에게 화면의 ID 만 입력받는다
	fmt.Println()
	fmt.Println(" 원격 ID 를 자동으로 확인하지 못했습니다.")
	fmt.Println(" RustDesk 창 왼쪽 위에 보이는 'ID' 숫자를 입력해 주세요.")
	reader := bufio.NewReader(os.Stdin)
	for i := 0; i < 5; i++ {
		fmt.Print(" ID 입력 후 Enter: ")
		line, err := reader.ReadString('\n')
		id := strings.Join(strings.Fields(line), "")
		if regexp.MustCompile(`^[0-9]{6,12}$`).MatchString(id) {
			return id, nil
		}
		if err != nil {
			break
		}
		fmt.Println("  숫자만 입력해 주세요 (띄어쓰기는 괜찮습니다).")
	}
	return "", errors.New("원격 ID 를 확인하지 못했습니다. 홈페이지에서 '직접 입력하기'로 진행해 주세요.")
}
