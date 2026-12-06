package claude

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/slam0504/sdlc-workbench/internal/contract"
	"github.com/slam0504/sdlc-workbench/internal/ports"
	"github.com/slam0504/sdlc-workbench/internal/proc"
)

type Config struct {
	Binary               string // 必填：managed CLI 路徑
	CWD                  string // canonical cwd：resume 必須與首次相同
	Prompt               string
	Resume               string
	MCPConfigPath        string
	PermissionPromptTool string
	SettingsJSON         string // --settings inline JSON（probe ask rule 用）
	Env                  []string
	TermGrace            time.Duration // 預設 5s
	MaxLineBytes         int           // scanner 行上限，預設 16MB；超過 → KindStreamError
	MultiTurn            bool          // true：stdin 保持開啟（Send 逐輪送 user message）
}

func (c Config) args() []string {
	a := []string{"-p", "--input-format", "stream-json", "--output-format", "stream-json",
		"--verbose", "--include-partial-messages"}
	if c.SettingsJSON != "" {
		a = append(a, "--settings", c.SettingsJSON)
	}
	if c.PermissionPromptTool != "" {
		a = append(a, "--permission-prompt-tool", c.PermissionPromptTool,
			"--mcp-config", c.MCPConfigPath, "--strict-mcp-config")
	}
	if c.Resume != "" {
		a = append(a, "--resume", c.Resume)
	}
	return a
}

func NormalizeCWD(p string) (string, error) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(abs)
}

type Session struct {
	p      *proc.Proc
	argv   []string
	events chan contract.Event

	stdinMu sync.Mutex
	stdin   io.WriteCloser // MultiTurn 時保留；nil = 已關
}

func Start(ctx context.Context, cfg Config) (*Session, error) {
	cwd, err := NormalizeCWD(cfg.CWD)
	if err != nil {
		return nil, err
	}
	p, err := proc.Start(ctx, proc.Config{Binary: cfg.Binary, Args: cfg.args(),
		Dir: cwd, Env: cfg.Env, TermGrace: cfg.TermGrace})
	if err != nil { // binary 不存在等啟動失敗在這裡浮現
		return nil, err
	}
	msg, _ := json.Marshal(map[string]any{"type": "user",
		"message": map[string]any{"role": "user", "content": []map[string]string{{"type": "text", "text": cfg.Prompt}}}})
	if _, err := fmt.Fprintf(p.Stdin, "%s\n", msg); err != nil {
		_ = p.SignalGroup(syscall.SIGKILL) // v1.5：stdin 失敗也殺整組，不是只殺直接子程序
		p.Wait()
		return nil, err
	}

	maxLine := cfg.MaxLineBytes
	if maxLine == 0 {
		maxLine = 16 * 1024 * 1024
	}
	s := &Session{p: p, argv: append([]string{cfg.Binary}, cfg.args()...),
		events: make(chan contract.Event, 64)}
	if cfg.MultiTurn { // M1 多輪：stdin 保持開啟，Send 逐輪送 user message
		s.stdin = p.Stdin
	} else {
		_ = p.Stdin.Close() // M0 單回合：送完 prompt 即關
	}
	go func() {
		defer close(s.events)
		pump(p.Stdout, maxLine, s.events, func() { _ = p.Terminate() }) // stream 已不可信，收掉整組
	}()
	return s, nil
}

// pump 掃描 stdout 逐行解碼並送進 events；scanner 回傳錯誤（傳輸層錯誤，不可
// 吞）時送一則 KindStreamError 事件、再呼叫 onStreamErr。抽成套件內函式（D5(b)）
// 讓 fake reader 能單測這條錯誤路徑，不必啟真實 process；production 呼叫端
// 傳入 p.Terminate（若行程已退出即為既有的 no-op）。
func pump(r io.Reader, maxLine int, events chan<- contract.Event, onStreamErr func()) {
	sc := bufio.NewScanner(r)
	// bufio.Scanner 的 max token = max(maxLine, cap(buf))：初始 cap 必須
	// 不大於 maxLine，否則小的 MaxLineBytes 會被 64KB 初始容量蓋掉。
	initCap := 64 * 1024
	if maxLine < initCap {
		initCap = maxLine
	}
	sc.Buffer(make([]byte, 0, initCap), maxLine)
	for sc.Scan() {
		events <- Decode(sc.Bytes())
	}
	if err := sc.Err(); err != nil { // 傳輸層錯誤是驗收證據，不可吞
		events <- contract.Event{Provider: contract.ProviderClaude, Kind: contract.KindStreamError,
			Raw: []byte(err.Error()), Err: err}
		onStreamErr()
	}
}

func (s *Session) Events() <-chan contract.Event { return s.events }
func (s *Session) Argv() []string                { return append([]string(nil), s.argv...) }
func (s *Session) Terminate() error              { return s.p.Terminate() }
func (s *Session) PGID() int                     { return s.p.PGID() }

// Wait 回傳 supervisor 快取的收尾值（任意時點可呼叫）；Session 由 supervisor
// 回收後才返回，故恆為 Exited=true。
func (s *Session) Wait() ports.Exit {
	return toPortsExit(s.p.Wait())
}

// RetryCleanup probes and retries process-group cleanup after a
// CleanupIncomplete exit. It returns true once the group is confirmed gone.
func (s *Session) RetryCleanup() bool {
	if s == nil || s.p == nil {
		return true
	}
	return s.p.RetryGroupCleanup()
}

// toPortsExit 把 proc.Exit 映射為 ports 的 provider 中立收尾值（D5(a)）；恆為
// Exited=true（呼叫端只在 supervisor 已回收後才拿得到 proc.Exit）。
func toPortsExit(ex proc.Exit) ports.Exit {
	return ports.Exit{Exited: true, Code: ex.Code, StderrTail: ex.StderrTail, CleanupIncomplete: ex.CleanupIncomplete}
}

// Send 寫入一則 user message（stream-json 格式同首輪）；stdin 已關或寫入失敗
// （→ Terminate 整組）回 error。
func (s *Session) Send(prompt string) error {
	s.stdinMu.Lock()
	defer s.stdinMu.Unlock()
	if s.stdin == nil {
		return errors.New("claude: session stdin closed")
	}
	msg, _ := json.Marshal(map[string]any{"type": "user",
		"message": map[string]any{"role": "user", "content": []map[string]string{{"type": "text", "text": prompt}}}})
	if _, err := fmt.Fprintf(s.stdin, "%s\n", msg); err != nil {
		_ = s.p.Terminate() // 寫入失敗＝process 不可信，整組收掉
		return err
	}
	return nil
}

// Close 冪等關閉 stdin（「不再有輸入」）；CLI 隨後自然收尾。
//
// 冪等性涵蓋比 s.stdin == nil 更廣的情況：Terminate 若先於 Close 執行（例如
// forced shutdown 與自然收尾 reaper 對同一個已死行程賽跑——見 app.go
// forcedShutdown／claudeTeardown doc 的 ErrEndInProgress benign 裁定），
// process 可能已經整組死亡，Go 的 os/exec 會在自己的 cmd.Wait() 偵測到行程
// 結束時自動關掉 stdin pipe（不管呼叫端是否已經呼叫過 Close）。這種情況下
// s.stdin 在本次呼叫仍是非 nil（Session 自己不知道 pipe 已被外部關閉），
// stdin.Close() 會回 os.ErrClosed——目的（「不再接受輸入」）其實已經達成，
// 視為成功，不應該被上游（appcore.CloseSequence／EndSessionFlow）當成真正
// 的 teardown 失敗浮出。
func (s *Session) Close() error {
	s.stdinMu.Lock()
	defer s.stdinMu.Unlock()
	if s.stdin == nil {
		return nil
	}
	err := s.stdin.Close()
	s.stdin = nil
	if errors.Is(err, os.ErrClosed) {
		return nil
	}
	return err
}
