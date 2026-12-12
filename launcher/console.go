package main

import (
	"bufio"
	"fmt"
	"os"
	"sync"
	"time"
)

// consoleUI 는 글자 창용 화면이다. WebView2 를 쓸 수 없는 PC 에서 대신 쓰고,
// 개발 환경 테스트에도 쓴다.
type consoleUI struct {
	reader   *bufio.Reader
	lastStep int
	done     chan struct{}
	once     sync.Once
}

func newConsoleUI() *consoleUI {
	return &consoleUI{reader: bufio.NewReader(os.Stdin), lastStep: -1, done: make(chan struct{})}
}

func (c *consoleUI) progress(step, pct int, detail string) {
	if step != c.lastStep {
		c.lastStep = step
		fmt.Printf(" ▶ [%3d%%] %s...\n", pct, stepLabels[step])
	}
}

func (c *consoleUI) ready(code string) {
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
}

func (c *consoleUI) fail(title, msg string) {
	fmt.Println()
	fmt.Println("[오류] " + title)
	fmt.Println("  " + msg)
	fmt.Println()
	fmt.Println("계속 안 되면 카카오톡 aa8061 로 연락 주세요.")
	fmt.Print("Enter 키를 누르면 창이 닫힙니다.")
	c.reader.ReadString('\n')
	c.finish()
}

func (c *consoleUI) ask(prompt string, valid func(string) bool, again string) (string, bool) {
	for i := 0; i < 10; i++ {
		fmt.Print(prompt)
		line, err := c.reader.ReadString('\n')
		v := cleanID(line)
		if valid(v) {
			return v, true
		}
		if err != nil {
			return "", false
		}
		fmt.Println("  " + again)
	}
	return "", false
}

func (c *consoleUI) askCode(errMsg string) (string, bool) {
	if errMsg != "" {
		fmt.Println("  " + errMsg)
	}
	v, ok := c.ask("담당자에게 받은 6자리 접속 코드를 입력하고 Enter: ", sixDigits.MatchString, "숫자 6자리를 입력해 주세요.")
	if !ok {
		fmt.Println("[오류] 접속 코드를 입력받지 못했습니다.")
		c.finish()
	}
	return v, ok
}

func (c *consoleUI) askID() (string, bool) {
	fmt.Println()
	fmt.Println(" 원격 ID 를 자동으로 확인하지 못했습니다.")
	fmt.Println(" RustDesk 창 왼쪽 위에 보이는 'ID' 숫자를 입력해 주세요.")
	v, ok := c.ask(" ID 입력 후 Enter: ", idDigits.MatchString, "숫자만 입력해 주세요 (띄어쓰기는 괜찮습니다).")
	if !ok {
		fmt.Println("[오류] 원격 ID 를 확인하지 못했습니다. 홈페이지에서 '직접 입력하기'로 진행해 주세요.")
		c.finish()
	}
	return v, ok
}

func (c *consoleUI) ended() {
	fmt.Println()
	fmt.Println("원격지원이 종료되었습니다. 이 창은 닫으셔도 됩니다.")
	time.Sleep(2 * time.Second)
	c.finish()
}

func (c *consoleUI) finish() { c.once.Do(func() { close(c.done) }) }

func runConsole() {
	fmt.Println("==============================================")
	fmt.Println("   DW Tech 원격지원 프로그램  (v" + version + ")")
	fmt.Println("==============================================")
	fmt.Println()
	c := newConsoleUI()
	s := &session{ui: c}
	go s.run()
	<-c.done
	s.stop()
}
