package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/slam0504/sdlc-workbench/internal/appcore"
	"github.com/slam0504/sdlc-workbench/internal/approval"
	"github.com/slam0504/sdlc-workbench/internal/claude"
	"github.com/slam0504/sdlc-workbench/internal/contract"
	"github.com/slam0504/sdlc-workbench/internal/ports"
	"github.com/slam0504/sdlc-workbench/internal/recorder"
)

// ---- Claude 線 ----

func approvalTimeout() time.Duration { return approval.BrokerTimeout() }

// startClaude 啟動 provider 並回傳 commit callback：呼叫端於 AcceptSubmit 成敗後
// 以 commit(accepted) 通知自然結束 goroutine——快速退出（auth／參數錯誤）時
// goroutine 會等 start 交易 commit/abort 才收尾，不會在 phase=starting 空轉。
//
// M3b §3.3：所有 ownership 收在 w 的 sessionHost 上——approval socket 與 MCP
// config 都帶 WSID（原本固定是 `<stateDir>/approval.sock`／`mcp.json`，第二個
// session 啟動會直接覆寫第一個的檔案，這是多 session 不可能成立的根本原因）。
//
// host 一律「填滿才 publish」（見 sessionHost doc 的併發規約）：sess／broker／
// lease／teardownFn 全部就緒才 putHost，因此 registry 裡不會出現半成品，讀者
// 可以在鎖外安全讀取這些欄位。這條規約靠「publish 之前啟動的兩條 pump goroutine
// 都拿不到 host 指標」維持——它們只收窄值與兩個在 a.mu 下操作的 closure。
// start 失敗時 host 從未進 registry，rollback 只需關 broker ＋ 歸還 socket 槽位。
type claudePrealloc struct {
	host *sessionHost
}

func (p *claudePrealloc) cleanup(a *App) {
	if p == nil || p.host == nil {
		return
	}
	if p.host.broker != nil {
		_ = p.host.broker.Close()
	}
	a.releaseSockIndex(p.host)
	if p.host.mcpPath != "" {
		_ = os.Remove(p.host.mcpPath)
	}
}

func (a *App) allocateClaudeResources(w appcore.WSID, taskRunID string) (*claudePrealloc, error) {
	host := &sessionHost{
		wsid: w, provider: contract.ProviderClaude, sockIndex: -1,
		mcpPath: filepath.Join(a.stateDir, "mcp-"+string(w)+".json"),
	}
	idx, err := a.reserveSockIndex(host)
	if err != nil {
		return nil, err
	}
	host.sockIndex, host.sockPath = idx, approvalSockPath(a.stateDir, idx)
	_ = os.Remove(host.sockPath)
	br, err := approval.NewBroker(host.sockPath, approvalTimeout(), a.auditWriterFor())
	if err != nil {
		a.releaseSockIndex(host)
		return nil, err
	}
	host.broker = br

	self, _ := os.Executable()
	if o := os.Getenv("WORKBENCH_MCP_COMMAND_OVERRIDE"); o != "" {
		self = o
	}
	serverCfg := map[string]any{
		"type":    "stdio",
		"command": self,
		"args":    []string{"mcp-approval", "--socket", host.sockPath},
	}
	if taskRunID != "" {
		serverCfg["env"] = map[string]string{"TASK_RUN_ID": taskRunID}
	}
	mcpBytes, merr := json.Marshal(map[string]any{
		"mcpServers": map[string]any{"workbench": serverCfg},
	})
	if merr != nil {
		_ = br.Close()
		a.releaseSockIndex(host)
		return nil, merr
	}
	if err := os.WriteFile(host.mcpPath, mcpBytes, 0o644); err != nil {
		_ = br.Close()
		a.releaseSockIndex(host)
		return nil, err
	}
	return &claudePrealloc{host: host}, nil
}

func (a *App) startClaude(w appcore.WSID, prompt, resume, recordCase string) (func(accepted bool), error) {
	return a.startClaudeWithOptions(w, prompt, resume, recordCase, "", "", nil)
}

func (a *App) startClaudeWithOptions(w appcore.WSID, prompt, resume, recordCase, settingsJSON, taskRunID string, pre *claudePrealloc) (func(accepted bool), error) {
	cwd, err := claude.NormalizeCWD(a.workspaceDir)
	if err != nil {
		pre.cleanup(a)
		return nil, err
	}
	if a.registry == nil {
		pre.cleanup(a)
		return nil, fmt.Errorf("session registry unavailable (startup error: %s)", a.startupErrText())
	}
	if resume != "" { // resume mismatch 拒絕：cwd ＋ WSID **兩者都要相符**（§3.3 D1）
		boundCWD, boundWSID, ok := a.registry.Lookup(resume)
		if !ok || boundCWD != cwd {
			pre.cleanup(a)
			return nil, fmt.Errorf("resume refused: session %s bound to %q, current %q", resume, boundCWD, cwd)
		}
		// 只比 cwd 擋得住「resume 到別的工作目錄」，擋不住「resume 到同一個
		// workspace 裡別人的 session」——後者正是多 session 之後才第一次可達的
		// 錯接形狀（使用者手動貼一個 id、或 backfill 判準出錯）。fail loud。
		if boundWSID != "" && boundWSID != string(w) {
			pre.cleanup(a)
			return nil, fmt.Errorf("resume refused: session %s belongs to workspace session %s, current %s",
				resume, boundWSID, w)
		}
		if boundWSID == "" {
			// 本 build 之前綁定的舊記錄沒有 wsid 欄位。「不知道」不等於「不符」：
			// 一律拒絕會讓升級後所有既有對話失去續聊（正是 D2 backfill 要保住的
			// 東西）。放行並留稽核軌跡；下一次 init 的 Bind 會補齊欄位，此後這條
			// 分支對該 id 永不再走到。
			a.audit("claude_resume_legacy_binding", map[string]any{
				"wsid": string(w), "resume": resume, "cwd": cwd})
		}
	}
	if pre == nil {
		pre, err = a.allocateClaudeResources(w, taskRunID)
		if err != nil {
			return nil, err
		}
	}
	host := pre.host
	br := host.broker
	committed := false // 未 commit ownership 的 rollback：後續任何失敗都回收 broker
	defer func() {
		if committed {
			return
		}
		_ = br.Close() // host 尚未 putHost（只在最後一步 publish），無需自 registry 撤回
		a.releaseSockIndex(host)
	}()

	// 以下兩條 goroutine 在 host publish 之前就啟動，因此刻意只給窄值與 closure、
	// 不給 host 指標（見 sessionHost 併發規約）：sessionID／noteSessionID 內部一律
	// 走 a.mu 下的存取器，goroutine 本體碰不到尚未寫入的 sess／pumpDone／lease。
	sessionID := func() string { return a.hostSessionID(host) }
	noteSessionID := func(id string) {
		a.setHostSessionID(host, id)
		a.commitClaudeResume(host, id) // accepted generation 才寫（late init guard）
	}
	br.SetTimeoutHook(func(id string) { // 逾時 deny 後收掉 UI 的過期彈窗
		a.apprMu.Lock()
		delete(a.apprPending, id)
		a.removeApprOrderLocked(id)
		a.apprMu.Unlock()
		a.noteWSEmitError("approval_decision", w,
			a.manager.EmitApprovalDecision(w, id, sessionID(), "timeout", ""))
		a.emit("approval:dismiss", map[string]any{"id": id, "wsid": string(w), "cause": "timeout"})
	})
	go a.pumpApprovals(w, contract.ProviderClaude, br, sessionID)

	mcpCfg := host.mcpPath

	var rec *recorder.Recorder
	var lease *appcore.RecordingLease
	if recordCase != "" {
		rec, err = recorder.New(filepath.Join(a.stateDir, "recordings"), recordCase, ".ndjson")
		if err != nil { // Recorder 初始化失敗 = 可見的 session 失敗，不無聲降級
			return nil, err
		}
	}

	effectiveSettings := settingsJSON
	if effectiveSettings == "" {
		// Backward-compatible fallback for non-TaskRun casual sessions.
		effectiveSettings = `{"permissions":{"defaultMode":"default","ask":["Bash(touch *)"]}}`
	}
	env := a.childEnv()
	if taskRunID != "" {
		env = append(env, "TASK_RUN_ID="+taskRunID, "WORKBENCH_TASK_RUN_ID="+taskRunID)
	}

	sess, err := claude.Start(a.ctx, claude.Config{
		Binary: a.claudeCLIPath(), CWD: cwd, Prompt: prompt, Resume: resume,
		MCPConfigPath: mcpCfg, PermissionPromptTool: "mcp__workbench__approval_prompt",
		SettingsJSON: effectiveSettings,
		Env:          env,
		MultiTurn:    true, // M1：stdin 保持開啟，SendMessage 逐輪送 user message
	})
	if err != nil {
		if rec != nil {
			_ = rec.CloseWith(recorder.Meta{Provider: "claude", RecordedAt: time.Now().UTC().Format(time.RFC3339)})
		}
		return nil, err
	}
	if rec != nil {
		lease = appcore.NewRecordingLease(rec, func() error { return nil },
			func(ex ports.Exit) recorder.Meta {
				m := recorder.Meta{Provider: "claude", CLIVersion: a.cliVersion("claude"),
					Argv: sess.Argv(), CWD: cwd,
					RecordedAt: time.Now().UTC().Format(time.RFC3339), StderrTail: ex.StderrTail,
					CleanupIncomplete: ex.CleanupIncomplete}
				if ex.Exited { // 未知結局不偽裝 exit code（meta ExitCode 維持 nil）
					code := ex.Code
					m.ExitCode = &code
				}
				return m
			})
	}

	// pump：錄流 tap ＋ init 綁定 registry → 一律經 Manager.Emit（該 WSID slot）
	done := appcore.Pump(sess.Events(), func(ev contract.Event) {
		if rec != nil {
			predicted := int64(len(ev.Raw) + 1)
			if a.tryObserveSessionLogBytes(w, predicted) {
				if lerr := rec.Line(ev.Raw); lerr != nil {
					a.noteWSEmitError("emit", w, a.manager.Emit(w, contract.Event{
						Provider: contract.ProviderClaude,
						Kind:     contract.KindStreamError, Raw: []byte(lerr.Error()), Err: lerr}))
				}
			}
		}
		if info := claude.ParseInit(ev); info != nil {
			// §3.3 D1：綁定帶 WSID。回傳值不得丟棄——收尾之後遲到的 init 會拿到
			// claude.ErrRegistryClosed，那正是「pump 還活著」的證據，必須留下
			// 稽核而不是靜默通過（owner 2026-08-19）。其餘寫入失敗（磁碟滿、
			// 權限）同樣要看得到：綁定沒寫成，下次 resume 就對不到這個 WSID。
			if berr := a.registry.Bind(info.SessionID, cwd, string(w)); berr != nil {
				a.audit("claude_registry_bind_error", map[string]any{
					"wsid": string(w), "sessionId": info.SessionID, "error": berr.Error(),
					"closed": errors.Is(berr, claude.ErrRegistryClosed)})
			}
			noteSessionID(info.SessionID)
		}
		a.noteWSEmitError("emit", w, a.manager.Emit(w, ev))
	})

	// teardownFn：shared sync.OnceValue（review P2）——這個 goroutine 下方的
	// 自然收尾 reaper 與 forcedShutdown（見其 doc）都可能對同一個 session
	// 呼叫 teardown；用同一份 memoized 執行保證 CloseSequence 對 sess/lease
	// 全程恰好真正跑一次，另一方呼叫只是阻塞等收斂，不會 double-Close／
	// double-Terminate／double-Finalize。遷入 host 之後保證不變：這份 OnceValue
	// 只掛在 host.teardownFn，兩條路徑都由該 host 取得同一個閉包。
	teardownFn := sync.OnceValue(a.claudeTeardown(host))
	host.sess, host.pumpDone, host.lease, host.teardownFn = sess, done, lease, teardownFn
	a.putHost(host) // 全部欄位就緒才 publish（見 sessionHost 併發規約）

	commitCh := make(chan bool, 1)
	go func() { // reaper：先等 start 交易結果，再決定收尾路徑
		accepted := <-commitCh
		if !accepted {
			// 交易 abort：MultiTurn CLI 可能仍在等下一輪輸入（done 不會自己關），
			// 不能等 EOF——立即 teardown（CloseSequence 關 stdin → 界限內收乾）。
			if err := teardownFn(); err != nil {
				a.audit("claude_aborted_start_cleanup_error", map[string]any{"error": err.Error()})
			}
			return
		}
		<-done                    // committed：等自然結束／崩潰（pump 收乾）再走同一收尾編排
		if a.hostFor(w) != host { // EndSession 已接手（或該 WSID 已換上新 host）
			return
		}
		if h := a.hookClaudeReaperBeforeEndFlow; h != nil { // 測試 barrier：見 App 欄位 doc
			h()
		}
		if err := appcore.EndSessionFlow(a.manager, w, nil, teardownFn); err != nil {
			a.audit("claude_natural_end_error", map[string]any{"error": err.Error()})
		}
	}()
	committed = true
	return func(accepted bool) { commitCh <- accepted }, nil
}

// claudeTeardown：CloseSequence（close → quiesce → 必要時 terminate → Wait →
// lease.Finalize(ex)），並發 session:done（Exit 為證據）。自然收尾 reaper／
// forcedShutdown 一律經 startClaude 建的 sync.OnceValue（host.teardownFn）
// 呼叫這個 factory 回傳的閉包，保證兩者對同一個 session 共用同一份真正執行
// ——見 startClaude／forcedShutdown 的 doc（review P2）。EndSession／
// NewSession 仍直接呼叫這個 factory 回傳的新閉包（各自持有排他的
// BeginEndSession token，不在 review P2 描述的競速對之內，刻意未改動，見
// review report concern 3）。
//
// host 為 nil（該 WSID 沒有 live session）回「no active claude session」——維持
// 遷移前 sess == nil 的同一形狀（NewSession 的 teardown 失敗路徑依賴它）。
func (a *App) claudeTeardown(host *sessionHost) func() error {
	return func() error {
		return a.runClaudeTeardown(host, false)
	}
}

func (a *App) claudeIdleParkTeardown(host *sessionHost) error {
	return a.runClaudeTeardown(host, true)
}

func (a *App) claudeRetryCleanup(host *sessionHost) bool {
	if h := a.hookClaudeRetryCleanup; h != nil {
		return h(host)
	}
	if host == nil || host.sess == nil {
		return true
	}
	return host.sess.RetryCleanup()
}

func (a *App) runClaudeTeardown(host *sessionHost, requireConfirmedRelease bool) error {
	if host == nil || host.sess == nil {
		return errors.New("no active claude session")
	}
	if h := a.hookClaudeTeardownBarrier; h != nil { // 測試 barrier：見 App 欄位 doc；任一呼叫端（OnceValue 或 fresh 閉包）真正執行的進入點
		h()
	}
	fin := func(ex ports.Exit) error {
		if requireConfirmedRelease && !ex.Exited {
			return nil
		}
		if host.lease != nil {
			return host.lease.Finalize(ex)
		}
		return nil
	}
	waitFn := host.sess.Wait
	if h := a.hookClaudeWaitExit; h != nil {
		origWait := waitFn
		waitFn = func() ports.Exit {
			return h(host, origWait())
		}
	}
	ex, err := appcore.CloseSequence(host.sess.Close, host.pumpDone, 5*time.Second, 10*time.Second,
		host.sess.Terminate, waitFn, fin, a.after())
	if requireConfirmedRelease && err == nil && ex.Exited && ex.CleanupIncomplete {
		if a.claudeRetryCleanup(host) {
			ex.CleanupIncomplete = false
		}
	}
	// Distinguish process exit (ex.Exited) from confirmed full resource release:
	// CleanupIncomplete=true means the supervisor could not confirm process-group
	// disappearance within its bounded window, so resources are not proven released.
	confirmedRelease := err == nil && ex.Exited && !ex.CleanupIncomplete
	if requireConfirmedRelease && !confirmedRelease {
		a.markPendingParkCleanup(host.wsid, host)
		switch {
		case err != nil:
			return err
		case !ex.Exited:
			return errors.New("claude session teardown did not confirm exit")
		default:
			return errors.New("claude session teardown cleanup incomplete")
		}
	}
	// take-then-dispose（見 dropHost doc）：先把 host 自 registry 取出——之後
	// 沒有新讀者能拿到它——才在鎖外處置。identity check 保證不會誤刪同一
	// WSID 上已換代的新 host；broker 與 socket 槽位都是本 host 自己的，無論
	// 是否仍在 registry 都由這裡負責回收（槽位歸還讓位給下一次 start）。
	a.takeHost(host)
	if confirmedRelease {
		a.clearPendingParkCleanup(host.wsid, host)
	} else {
		a.markPendingParkCleanup(host.wsid, host)
	}
	host.disposeOnce.Do(func() {
		if host.broker != nil {
			_ = host.broker.Close()
		}
		a.releaseSockIndex(host)
		var recErrText string
		if err != nil {
			recErrText = err.Error()
		}
		payload := map[string]any{"provider": "claude", "wsid": string(host.wsid),
			"stderrTail": ex.StderrTail, "recorderError": recErrText}
		if ex.Exited {
			payload["exitCode"] = ex.Code
		}
		if ex.CleanupIncomplete {
			payload["cleanupIncomplete"] = true
		}
		a.emit("session:done", payload)
	})
	return err
}
