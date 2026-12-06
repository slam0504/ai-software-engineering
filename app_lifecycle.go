package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/slam0504/sdlc-workbench/internal/appcore"
	"github.com/slam0504/sdlc-workbench/internal/audit"
	"github.com/slam0504/sdlc-workbench/internal/claude"
	"github.com/slam0504/sdlc-workbench/internal/codex"
	"github.com/slam0504/sdlc-workbench/internal/contract"
	"github.com/slam0504/sdlc-workbench/internal/evidence"
	"github.com/slam0504/sdlc-workbench/internal/replayindex"
	"github.com/slam0504/sdlc-workbench/internal/singleinstance"
)

// noteStartupWarning／noteStartupBlocker：把啟動期訊息接到既有 startupErr
// 通道（UI 經 CLIInfo().startupError 讀得到）。
//
// **累積、不是只填第一則**（Task 2a rev2 review I1）：原本的 first-wins 會把
// 後到的訊息靜默丟掉，而啟動序列裡最嚴重的那則正好排在後面——
// `loadSessionRegistry` 先寫「跳過 N 筆無法還原的 entry」，之後才呼叫
// `backfillResumeFromLegacy`，所以 registry 在 backfill 落盤時進了 uncertain
// latch 的話，**啟動成功、registry 已停止寫入，而使用者一則相關訊息都看不到**。
// 被丟掉的訊息等於沒有 fail loud。
//
// **排序是嚴重度優先，不是時序**（rev3 review I1）：`.meta` 那一行是
// `white-space: nowrap; text-overflow: ellipsis` 的單行版面，第一則含完整絕對
// 路徑（>100 字元）時，串在後面的第二句在一般視窗寬度下會被裁掉、只有 hover
// title 看得到。所以 blocker（registry 停止寫入／載入失敗這類「不處理就一直
// 壞下去」的）一律排到最前面，warning（降級但還能用的）往後接。刻意不去重做
// `.meta` 的版面——那超出這張票。
func (a *App) noteStartupWarning(msg string) { a.appendStartup(msg, false) }

// noteStartupBlocker：嚴重度較高、必須先被讀到的那類（registry 寫入已停止、
// registry 載入失敗）。同嚴重度之間仍照時序。
func (a *App) noteStartupBlocker(msg string) { a.appendStartup(msg, true) }

func (a *App) appendStartup(msg string, blocker bool) { a.startupData.appendMessage(msg, blocker) }

// ---- 啟動資訊（見 App.startupData）----

// startupInfo：啟動資訊的一份快照。CLIInfo 與所有會 exec 外部指令的路徑一律
// 「取一次快照 → 之後只用快照」，不讓短暫的資料保護變成跨行程呼叫的長臨界區。
type startupInfo struct {
	startupErr  string
	blockers    string
	toolsDir    string
	toolsSource string
	nodePath    string
	workspace   string
	workspaceSr string
	// ready：唯一 startup owner 對快照的寫入已全部完成（owner 函式主體已返回）。
	// 只保證 meta 欄位定案；startupErr 在 ready 後仍可能被 fail-loud 路徑追加
	// （被拒的 startup 橫幅、audit invariant 橫幅——見 spec
	// 2026-08-25-cliinfo-late-connect-design.md §2）。
	ready bool
}

// startupState：startupInfo ＋ 保護它的那把鎖，封成一個型別。
//
// # 為什麼封成型別，而不是繼續驗控制流程（reviewer 2026-08-20）
//
// 先前六個欄位散在 App 上，「有沒有在鎖內存取」只能靠測試做語彙層級的判斷，於是
// 這些寫法一律通得過：鎖另一個 App instance 的 mutex、提早 Unlock 之後才讀、
// writer 在 closure 內 Lock／Unlock 而真正的寫入落在 closure 之外、持鎖執行外部
// 指令。要把這些全部擋住得寫一個真正的逃逸與別名分析——那不會比它要守的東西可靠。
//
// 封裝之後這些問題消失在型別層：info 是 unexported、只有下面幾個方法碰得到；每個
// 方法都是「Lock → defer Unlock → 純欄位運算」的固定形狀，鎖的範圍與方法的範圍
// 一致，receiver 就是被鎖的那一個。剩下要驗的只有「這幾個方法的形狀」與「沒有別
// 的地方碰得到 info」，兩者都能逐字比對（見 TestStartupStateIsTheOnlyAccessPath）。
type startupState struct {
	mu   sync.Mutex
	info startupInfo
}

// snapshot：整份複製。**唯一**的讀取出口。
func (s *startupState) snapshot() startupInfo {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.info
}

// appendMessage：啟動訊息累加（第一則 blocker 插到最前面，見 noteStartupWarning）。
func (s *startupState) appendMessage(msg string, blocker bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.info.startupErr == "":
		s.info.startupErr = msg
	case blocker && s.info.blockers == "":
		s.info.startupErr = msg + "；" + s.info.startupErr
	default:
		s.info.startupErr += "；" + msg
	}
	if blocker && s.info.blockers == "" {
		s.info.blockers = msg
	}
}

// setErrOnce：只記第一則啟動錯誤。
func (s *startupState) setErrOnce(msg string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.info.startupErr == "" {
		s.info.startupErr = msg
	}
}

func (s *startupState) publishTools(dir, source string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.info.toolsDir, s.info.toolsSource = dir, source
}

func (s *startupState) publishNode(path string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.info.nodePath = path
}

func (s *startupState) publishWorkspace(dir, src string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.info.workspace, s.info.workspaceSr = dir, src
}

func (s *startupState) publishReady() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.info.ready = true
}

// ---- App 這一側只是轉呼叫（既有呼叫端不必全部改寫）----

func (a *App) startupSnapshot() startupInfo { return a.startupData.snapshot() }

// startupErrText：目前的啟動訊息（UI 橫幅與稽核用）。
func (a *App) startupErrText() string { return a.startupData.snapshot().startupErr }

// setStartupErrOnce：只記第一則啟動錯誤——沿用 repo 既有的
// `if a.startupErr == "" { ... }` 慣例。要**累加**語意的請走
// noteStartupWarning／noteStartupBlocker。
func (a *App) setStartupErrOnce(msg string) { a.startupData.setErrOnce(msg) }

// publishToolsDir／publishNodePath：startupAfterWriters 的欄位發布點。刻意分成
// 兩個呼叫——兩者的解析各自獨立，中間正是 CLIInfo 可能插進來的窗口，測試用
// hookStartupPublish 停在那裡驗證讀寫走同一套同步機制。
func (a *App) publishToolsDir(dir, source string) { a.startupData.publishTools(dir, source) }

func (a *App) publishNodePath(p string) { a.startupData.publishNode(p) }

// publishWorkspace：把 workspace 解析結果複製進受鎖的快照——CLIInfo 是唯一容許在
// startup 期間執行的 binding，它讀到的每個欄位都必須受同一把鎖保護。
func (a *App) publishWorkspace(dir, src string) { a.startupData.publishWorkspace(dir, src) }

// blockStateBindings：把 app 切到「不得開放任何 state 操作」——**原因與 phase 在
// 同一個臨界區內一起設定**（見 stateBlocked 欄位 doc）。設定後不再解除：解除的
// 正確方式是人工處理完衝突再重新啟動。
func (a *App) blockStateBindings(reason string) {
	a.shutMu.Lock()
	defer a.shutMu.Unlock()
	if a.stateBlocked == "" {
		a.stateBlocked = reason
	}
	if a.phase != phaseShuttingDown {
		a.phase = phaseBlocked
	}
}

// stateBlockedReasonLocked：被擋下的原因文字（呼叫端必須持有 shutMu）。
func (a *App) stateBlockedReasonLocked() string {
	if a.stateBlocked == "" {
		return "app 啟動未完成，暫不受理 state 操作"
	}
	return a.stateBlocked
}

// stateBlockedErr：state 操作是否被擋下（nil ＝ 沒有）。惰性初始化路徑
// （ensureGate／ensureEscalation）用它擋內部呼叫者；exported binding 走
// beginTxn 的 lifecycle 判定。
func (a *App) stateBlockedErr() error {
	a.shutMu.Lock()
	defer a.shutMu.Unlock()
	if a.stateBlocked == "" {
		return nil
	}
	return errors.New(a.stateBlocked)
}

// beginStartupLifecycle：startup 進場登記。回 false ＝ 不得進場，**一個 writer
// 都不能開**。兩種情形：
//
//	已在收尾    → shutdown 已經開始，這次 startup 什麼都不該做。
//	已有 owner  → 已經有人取得過 ownership（不論是否已結束）。**明確拒絕**
//	              （reviewer 2026-08-19）：先前每次進場都重建 startupDone，兩個
//	              並行時先結束的那個會關掉 channel、把 startupRunning 設回 false，
//	              於是 shutdown 誤判「startup 都停了」而釋放 lease——但另一個可能
//	              還在開 writer。改用永久旗標之後，連「第一次已經結束、再呼叫一次」
//	              也一併拒絕：那會重新開啟並覆寫 writers 與 Manager。
func (a *App) beginStartupLifecycle() bool {
	a.shutMu.Lock()
	defer a.shutMu.Unlock()
	if a.phase == phaseShuttingDown || a.startupStarted {
		return false
	}
	a.startupStarted = true
	a.startupRunning = true
	a.startupDone = make(chan struct{})
	return true
}

// endStartupLifecycle：startup owner 離場（不論成功、被擋或中途失敗）。只有真正
// 取得 ownership 的那一次才會呼叫到——被拒的 startup 直接 return，不進這裡。
func (a *App) endStartupLifecycle() {
	a.shutMu.Lock()
	done := a.startupDone
	a.startupRunning = false
	a.startupDone = nil
	a.shutMu.Unlock()
	if done != nil {
		close(done)
	}
}

// awaitStartupStopped：bounded 等 startup 收斂。回 false ＝ 仍在跑，呼叫端**不得
// 釋放 lease**（處理原則同背景 frame worker）。
func (a *App) awaitStartupStopped(window time.Duration) bool {
	a.shutMu.Lock()
	running, done := a.startupRunning, a.startupDone
	a.shutMu.Unlock()
	if !running || done == nil {
		return true
	}
	select {
	case <-done:
		return true
	case <-time.After(window):
		return false
	}
}

// startupDrainWindow：見 startupDrain 欄位（測試設 0 即「不等」）。
func (a *App) startupDrainWindow() time.Duration {
	if a.startupDrain != nil {
		return *a.startupDrain
	}
	return 2 * time.Second
}

// appPhase：app 的 lifecycle 狀態（見 App.phase）。
//
//	initializing → startup 尚未完成（或已失敗）。state binding 一律拒絕：這一刻
//	               遷移可能還沒跑、writer 可能還沒開，放行等於在未知狀態上寫。
//	ready        → startup 全部完成。唯一開放 state 操作的狀態。
//	blocked      → 啟動期發現無法自行判定的資料衝突（目前是舊路徑遷移）。終態，
//	               只能由人工處理後重新啟動解除。
//	shuttingDown → 收尾中。
type appPhase int

const (
	phaseInitializing appPhase = iota
	phaseReady
	phaseBlocked
	phaseShuttingDown
)

// setPhase：lifecycle 轉換（規則寫在這裡，不散在呼叫端）。
//
//	→ shuttingDown：永遠允許（收尾優先於一切）。
//	→ blocked：除非已在收尾。
//	→ ready：**只能從 initializing 來**——blocked 是終態，不得被後續的
//	  「啟動成功了」蓋掉。
func (a *App) setPhase(p appPhase) {
	a.shutMu.Lock()
	defer a.shutMu.Unlock()
	switch {
	case p == phaseShuttingDown:
	case a.phase == phaseShuttingDown:
		return
	case p == phaseReady && a.phase != phaseInitializing:
		return
	}
	a.phase = p
}

// phaseNow：目前的 lifecycle 狀態（診斷／損害控制用；不要拿它做「檢查後再動作」
// 的判斷——那種判斷必須在 shutMu 內一次完成，見 beginTxn）。
func (a *App) phaseNow() appPhase {
	a.shutMu.Lock()
	defer a.shutMu.Unlock()
	return a.phase
}

// toolsDir／nodePathValue：單一欄位的讀取器（CLI 路徑組裝、childEnv 用）。
func (a *App) toolsDir() string { return a.startupData.snapshot().toolsDir }

func (a *App) nodePathValue() string { return a.startupData.snapshot().nodePath }

// openUIAndProviders：§3.2.4 的最後一步——修復序列全部跑完才開放。
//
// 目前的「開放」形式：發一則 workspace 級 UI 訊號。它不是門閂，門閂在結構
// 上——startup() 是同步的，而 provider 相關入口（CreateSession → StartSession）
// 全部要求 a.wsReg 已接線，那是本序列成功走完才發生的事。這裡刻意不另外加
// 一道 beginTxn 級的 ready 閘：那會改變所有既有入口的行為，遠超本 task 的
// 範圍，且在同步啟動下買不到額外保證。
func (a *App) openUIAndProviders() {
	a.startupStep("open_ui")
	a.emit("workbench:ready", map[string]any{
		"replay_index":  a.replayIndex != nil,
		"startup_error": a.startupErrText(),
	})
}

// stateLease：開啟任何 state writer 所需的 ownership capability。
//
// 為什麼是 capability 而不是一個 bool 檢查：single-instance 保護的是**資料正
// 確性**——JSONLSink 的 offset 是本機累加值、registry 與 replay index
// checkpoint 走 temp write + rename，全部以「同一時間只有一個 writer」為前提。
// 這種保證不能靠編排慣例（「呼叫端記得先取鎖」），因為換一種入口寫法就會漏
// 掉。所以 writer 初始化的入口一律要求出示一份對得上 a.stateDir 的 lease。
//
// **不可偽造**：兩個授權來源都是 unexported 且只有各自的產生點設得起來——
//   - lock：`singleinstance.Lock` 的欄位全 unexported，`&Lock{}` 這種零值的
//     Held() 為 false；只有 Acquire 拿得到真的 flock。
//   - testOnly：唯一設定點是 app_test.go 的 newTestStateLease，**production
//     binary 裡不存在那個函式**。
//
// 零值（以及 nil）一律無效，刻意沒有「沒設就跳過檢查」這種語意。
type stateLease struct {
	stateDir string
	lock     *singleinstance.Lock
	testOnly bool
}

// ownsStateDir：這份 lease 是否授權寫入 dir。nil／零值／目錄對不上／已釋放
// 一律 false。
func (l *stateLease) ownsStateDir(dir string) bool {
	if l == nil || dir == "" || l.stateDir != dir {
		return false
	}
	if l.testOnly {
		return true
	}
	return l.lock.Held() && l.lock.StateDir() == dir
}

func (l *stateLease) release() error {
	if l == nil {
		return nil
	}
	return l.lock.Release() // nil lock（test lease）也安全
}

// acquireStateLease：production 唯一的 ownership lease 取得入口。
//
// canonical state directory 的解析是它的一部分、不由 caller 傳入——鎖必須綁在
// **實際會被寫入的那個目錄**上，否則「鎖對了但寫到別處」這種走鐘沒人擋得住。
//
// 冪等：同一個 App 重複呼叫回同一份 lease。runWailsUI 會在開視窗**之前**先呼
// 叫一次（讓第二個實例連視窗都不開），App.startup 進場再呼叫一次自行驗證；
// 兩者拿到同一把鎖，不會自我排斥。
func (a *App) acquireStateLease() (*stateLease, error) {
	if a.lease != nil {
		return a.lease, nil
	}
	if a.stateDir == "" {
		r := resolveWorkspace()
		a.workspaceDir, a.stateDir, a.workspaceSrc, a.workspaceErr = r.Workspace, r.State, r.Source, r.Err
		a.workspaceConfirm.resolve(r) // B4：與 workspace 一起決定，閘門與 status binding 都讀這一份
	}
	a.publishWorkspace(a.workspaceDir, a.workspaceSrc)
	// **建立空的 state directory 是取鎖之前唯一允許的冪等初始化**（owner
	// 2026-08-19）。singleinstance.Acquire 只 open <stateDir>/instance.lock，
	// **它不會建目錄**——全新 workspace（`.workbench` 尚未存在）於是連鎖都取不到，
	// 而那條路徑會被當成「環境有問題」拒絕啟動。
	//
	// 這一步不違反「取鎖之前不得動任何 state」：MkdirAll 對已存在的目錄是 no-op
	// （不改 mtime、不建任何檔案），被擋下的第二個實例因此仍然零磁碟異動；建出
	// 來的也只是一個空目錄，不含任何 session 狀態。除此之外的任何初始化都必須
	// 排在取得 lease 之後。
	if merr := os.MkdirAll(a.stateDir, 0o755); merr != nil {
		return nil, fmt.Errorf("建立 state directory %s 失敗：%w", a.stateDir, merr)
	}
	lock, err := singleinstance.Acquire(a.stateDir)
	if err != nil {
		return nil, err
	}
	a.lease = &stateLease{stateDir: a.stateDir, lock: lock}
	return a.lease, nil
}

// instanceLeaseBlocker：取不到 lease 時 UI 橫幅要看到的內容。
func instanceLeaseBlocker(stateDir string, err error) string {
	if errors.Is(err, singleinstance.ErrAlreadyRunning) {
		return "Workbench 已在執行中（" + stateDir + "）：另一個實例正持有這個 workspace 的" +
			"單一實例鎖，本次啟動沒有開啟任何 session 狀態。請切換到已經開著的視窗。"
	}
	return "無法取得 workspace 的單一實例鎖（" + stateDir + "）：" + err.Error() +
		"；為了不讓兩個實例同時寫同一份稽核與 registry，取不到鎖一律拒絕開啟 session 狀態。"
}

func (a *App) startup(ctx context.Context) {
	// startup 自己也在 lifecycle 之內：收尾已經開始就一個 writer 都不開，而且
	// shutdown 會等這一段收斂才決定要不要釋放 lease（見 startupRunning 欄位）。
	if !a.beginStartupLifecycle() {
		// 被拒：收尾已開始，或已經有另一個 startup owner。兩種都不得開任何
		// writer；被跳過的步驟不能無聲，所以留一則橫幅（audit 此刻不一定開著）。
		a.noteStartupBlocker("拒絕啟動：收尾已開始，或這個實例已經啟動過一次——" +
			"啟動序列只執行一次，本次不開啟任何 session 狀態。")
		return
	}
	// 單一 finalizer，順序是契約（spec §2 rev3 凍結）：①同鎖落 ready 旗標 →
	// ②emit → ③endStartupLifecycle。不得拆成兩個 defer（LIFO 會反轉順序）。
	// end 放最後：shutdown 等的是 startup lifecycle 收斂，emit 先於收斂訊號，
	// teardown 就不可能與 ready 發布交錯。
	defer func() {
		a.startupData.publishReady()
		a.emit("workbench:cli-ready", nil)
		a.endStartupLifecycle()
	}()
	a.ctx = ctx
	// canonical state directory 解析完成後的**第一件事**：取得 ownership lease。
	//
	// 這裡自行取得／驗證而不是相信 caller：startup 是可以被直接呼叫的
	// （`runWailsUI(NewApp())` 就是這個形狀），保護資料正確性的東西不能放在
	// 呼叫端的編排慣例裡。acquireStateLease 冪等，所以 runWailsUI 先取過也不
	// 會在這裡自我排斥。
	lease, lerr := a.acquireStateLease()
	if a.workspaceErr != nil { // fail loud：UI 與 audit 都要看得到
		a.setStartupErrOnce("workspace init failed: " + a.workspaceErr.Error())
	}
	if lerr != nil {
		// **fail closed**：registry／audit／events sink／replay index／wire log
		// ／SegmentSet／migration 一個都不開，一個 byte 的 state 都不寫。
		// a.lease 維持 nil，所以 shutdown 也不會去釋放別人的鎖。
		a.noteStartupBlocker(instanceLeaseBlocker(a.stateDir, lerr))
		return
	}
	if !a.openStateWriters(lease) {
		return
	}
	a.startupAfterWriters()
}

// openStateWriters：啟動期 state writer 的開啟點（registry／audit／events
// sink／replay index／wire log／SegmentSet／Manager／restore store）。
//
// **不是全部的 writer**：evidence journal／CAS／worktree registry（startupEvidence）
// 與 gate／escalation journal 走各自的惰性初始化，只是路徑同樣綁在受 lease 保護的
// a.stateDir 底下（見 ensureGate 的 doc）。這裡不宣稱唯一——先前的 doc 這樣寫，
// 但它不是真的。
//
// 必須出示對得上 a.stateDir 的 lease，否則一個檔案都不開、直接回 false
// （fail closed）。這是「沒有 lease 就無法呼叫 writer initializer」那條契約的
// 落點：拿掉 lease 參數或改成從 a 自己讀，capability 就退化成註解。
func (a *App) openStateWriters(lease *stateLease) bool {
	if !lease.ownsStateDir(a.stateDir) {
		a.noteStartupBlocker("拒絕開啟 session 狀態：沒有這個 state directory 的 ownership lease（" +
			a.stateDir + "）")
		return false
	}
	// 目錄骨架排在 lease 檢查之後、任何 writer 之前（見 resolveWorkspace 的
	// doc：取鎖之前只允許建出空的 state directory）。建不出來一律 fail closed
	// ——recordings/ 不存在時錄流會在每個 session 啟動時才失敗，那是更難診斷的
	// 晚期失效。
	for _, d := range stateSubdirs {
		if merr := os.MkdirAll(filepath.Join(a.stateDir, d), 0o755); merr != nil {
			a.noteStartupBlocker("拒絕開啟 session 狀態：建立 " + d + " 目錄失敗（" +
				filepath.Join(a.stateDir, d) + "）：" + merr.Error())
			return false
		}
	}
	// audit **排在所有 writer 之前**：它開不起來就要 return false，排在後面的話
	// 前面已經開的 handle（registry）沒有人關——那個 fd 與它建出來的
	// sessions.json 會一路活到 process 結束（review 🟡6）。
	//
	// 開啟失敗**阻擋 startup**（owner 2026-08-18）：lease 已經在手、已經進入
	// writer initialization，此時寫不出稽核就不是「這次不記錄」而是後續每一步都
	// 失去可稽核性。這裡是 unavailable → ready 的唯一轉換點。
	auditPath := filepath.Join(a.stateDir, "audit.jsonl")
	f, ferr := os.OpenFile(auditPath,
		os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if ferr != nil {
		a.noteStartupBlocker("拒絕開啟 session 狀態：稽核寫入器開啟失敗（" +
			auditPath + "）：" + ferr.Error())
		return false
	}
	cw, _, cerr := audit.ResumeChainFromFile(auditPath)
	if cerr != nil {
		_ = f.Close()
		a.noteStartupBlocker("拒絕開啟 session 狀態：稽核雜湊鏈驗證失敗（" +
			auditPath + "）：" + cerr.Error())
		return false
	}
	a.auditMu.Lock()
	a.auditF = f
	a.auditChain = cw
	a.auditState = auditReady
	a.auditMu.Unlock()
	if r, rerr := claude.OpenRegistry(filepath.Join(a.stateDir, "sessions.json")); rerr == nil {
		a.registry = r
	} else {
		a.setStartupErrOnce("registry init failed: " + rerr.Error())
	}
	sink, serr := appcore.NewJSONLSink(filepath.Join(a.stateDir, "events.jsonl"))
	if serr != nil {
		a.setStartupErrOnce("event sink init failed: " + serr.Error())
		sink = nil
	}
	var auditSink appcore.AuditSink = sink
	if sink == nil { // manager 必須存在；sink 失敗已 fail loud 於 startupErr
		auditSink = failedSink{reason: serr}
	}
	a.eventSink = sink
	// replay index（§3.5）：必須在 Manager 之前開，才能一併接進 Config.Index。
	// 開檔／checkpoint 解析失敗**不阻擋啟動**——index 是快取，audit 權威不受
	// 影響；但要 fail loud（audit ＋ 啟動警告），因為此後 §3.8 視窗化載入與
	// incomplete turn 偵測都會停用。sink 失敗時一併不接：沒有可信的 receipt
	// 來源，index 只會累積錯的 offset。
	if sink != nil {
		idx, ierr := replayindex.OpenWith(filepath.Join(a.stateDir, "replay-index"),
			replayindex.Config{Notify: a.onIndexDegraded})
		if ierr == nil {
			a.replayIndex = idx
		} else {
			a.audit("replay_index_open_error", map[string]any{"error": ierr.Error()})
			a.noteStartupWarning("replay index 開啟失敗（視窗化載入停用，稽核不受影響）：" + ierr.Error())
		}
	}
	// §3.4.4 session 級錄流證據：必須在任何 codex session 起得來之前開，且它自己
	// 就是跨 app 重啟的載入點（磁碟上前幾次執行的 segment 在這裡 replay 回來）。
	a.openWireSegments(lease)
	a.manager = appcore.New(appcore.Config{
		Sink: a.newAdmissionSink(auditSink),
		Emit: func(env contract.Envelope) { a.emit("workbench:event", env) },
		// Task 4 live probe VERDICT=per-turn（turn2 output 9 << turn1 642）→ 累加制
		ClaudeUsageCumulative: false,
		Index:                 indexOrNil(a.replayIndex),
	})
	hw, scanned, werr := auditHighWatermark(a.eventsPath())
	if werr != nil || !scanned { // §4：讀不到／未能確認高水位——留稽核軌跡＋警告，
		// 不擋啟動；hw 此時恆為 ""（auditHighWatermark 契約），交給
		// openRestoreStore 的既有 fallback 消費。
		errText := ""
		if werr != nil {
			errText = werr.Error()
		} else { // NotExist：函式層回報「未能確認」而非錯誤，這裡補一句可操作的說明
			errText = "找不到 " + a.eventsPath() + "（events.jsonl 尚未建立，高水位視為未知）"
		}
		a.audit("restore_watermark_unavailable", map[string]any{
			"path": a.eventsPath(), "error": errText})
		a.noteStartupWarning("稽核高水位掃描失敗（view 起點回退為空字串，不影響本次啟動）：" + errText)
	}
	rs, rserr := openRestoreStore(filepath.Join(a.stateDir, "restore.json"), hw)
	a.restore = rs
	if rserr != nil { // malformed 重建等一律 fail loud（不無聲）
		a.audit("restore_store_warning", map[string]any{"error": rserr.Error()})
	}
	return true
}

// startupAfterWriters：writer 全部開好之後的啟動序列（migration／還原／
// watcher／evidence）。只有 openStateWriters 回 true 才會走到——契約要求
// migration 也在「取得 lease 之後」。
func (a *App) startupAfterWriters() {
	// 舊路徑遷移排在**所有惰性 journal 開啟之前**（見 migrateLegacyState）。
	// 失敗一律中止啟動：a.wsReg 維持 nil，CreateSession 早退（§3.2.6）。
	if !a.migrateLegacyState() {
		return
	}
	// M3b §3.2.4 完整凍結序列：載入／遷移 registry → 還原 dormant slots →
	// 驗證／重建 replay index → 偵測 incomplete turn → emit stream_error →
	// 才開放 UI 與 provider 啟動。必須在 restore store 開啟之後（legacy 遷移
	// 的來源）與 manager 建立之後。失敗一律 fail loud：a.wsReg 維持 nil，
	// CreateSession 早退，不以猜測的狀態繼續（§3.2.6）。
	if _, lerr := a.restoreSessions(); lerr != nil {
		_ = a.noteRegistryUncertainErr("registry_load", "", lerr) // 只補稽核，錯誤處置不變
		a.audit("session_registry_error", map[string]any{"error": lerr.Error()})
		a.noteStartupBlocker("session registry load failed: " + lerr.Error())
	}
	toolsDir, toolsSource := resolveToolsDir(a.workspaceDir)
	a.publishToolsDir(toolsDir, toolsSource)
	if h := a.hookStartupPublish; h != nil { // 測試 barrier：欄位發布期間（見欄位 doc）
		h()
	}
	a.publishNodePath(resolveNodePath())
	si := a.startupSnapshot() // 稽核用同一份快照，不逐欄位各取一次鎖
	a.audit("startup", map[string]any{"workspace": a.workspaceDir, "workspace_source": a.workspaceSrc,
		"startup_error": si.startupErr, "node_path": si.nodePath,
		"tools_dir": si.toolsDir, "tools_source": si.toolsSource, "node": nodeVersionOf(si.nodePath)})
	a.diagramPath = filepath.Join(a.workspaceDir, "docs", "sample.mmd")
	a.watchDiagram(a.diagramPath)
	a.watchSpecTree() // spec §4 通知層：spec/ 遞迴監看，變更 debounce 後觸發 Reconcile()
	a.watchPlanTree() // Task 12：plan/ 遞迴監看，鏡射 watchSpecTree（同一 Reconcile()，涵蓋 gate1／gate2）
	a.startupEvidence()
	// Task 24（§3.8 啟動補建）：依權威狀態掃描——已 stale 的核可、degraded
	// journal 若無對應未 resolved escalation 項即補建、journal 重開成功即系統
	// 解除 journal-degraded 項。只在 gate journal 已存在（workspace 曾用過
	// gate）時觸發：全新／非 git workspace 不強迫 ensureGate 的 git 依賴在
	// startup 就 fail loud。
	// **ready 設在 reconcile 之前**：reconcileGate1NotifyOnly 自己就要開 gate
	// journal，而惰性初始化只認 blocked latch、不認 phase（內部呼叫者不走
	// beginTxn）。先進 ready 讓兩者的判準一致：走到這裡代表遷移已完成、
	// writer 已開，state 操作可以放行。
	a.setPhase(phaseReady)
	a.startAdmissionMonitor(defaultAdmissionSweepInterval)
	if _, statErr := os.Stat(filepath.Join(a.stateDir, "gate.jsonl")); statErr == nil {
		a.reconcileGate1NotifyOnly()
	}
	if _, statErr := os.Stat(filepath.Join(a.stateDir, "taskruns.jsonl")); statErr == nil {
		a.startupRepairTaskRuns()
	}
}

// legacyStateNames：M3b 之前落在 workspaceDir/.workbench、本次改綁 a.stateDir 的
// app state。三者都會改變核可結果，所以都要遷移而不是各自重新開一份空的：
//
//	gate.jsonl       → 已核可／已 stale 的 gate 記錄。
//	escalation.jsonl → 阻擋事項收件匣。**未解除的系統管控項目在這裡**——漏掉它
//	                   等於把原本擋著的核可默默放行。
//	evidence/        → evidence journal／CAS／worktree registry。TCA policy 直接
//	                   讀 CAS，看不到就等於證據不存在。
var legacyStateNames = []string{"gate.jsonl", "escalation.jsonl", "evidence"}

// migrateLegacyState：把舊路徑（workspaceDir/.workbench）上的 app state 搬到受
// ownership lease 保護的 a.stateDir。回傳 false ＝**啟動必須中止**。
//
// 為什麼一定要遷移而不是忽略（owner 2026-08-19）：舊 escalation journal 裡若還有
// 未解除的系統管控項目，忽略它就是「這一版之後那些阻擋全部消失」，核可結果因此
// 改變——這不是相容性問題，是資料正確性問題。
//
// 位置：**取得 lease 之後、任何新 journal 開啟之前**。前者是因為搬檔本身就是
// state mutation，沒有 ownership 不得進行；後者是因為 ensureGate／ensureEscalation
// ／startupEvidence 一旦先開過，目的地就會憑空多出一份空的，遷移從此永遠撞上
// 「來源與目的地同時存在」。
//
// 兩種失敗都中止啟動、都說明原因，**不自行選一份**：
//
//	來源與目的地同時存在 → 兩份都可能有唯一的記錄，合併語意（哪一份的 stale
//	                       marker 有效、同一個 escalation id 以誰為準）沒有定義。
//	                       猜錯的後果是核可判定用了錯的證據，而且沒有人會發現。
//	rename 失敗          → 搬到一半的狀態無法自證，繼續啟動只會在錯的資料上跑。
//
// 常態（stateDir ＝ workspaceDir/.workbench）直接跳過：同一個路徑沒有東西要搬。
// 兩者不同值只發生在 resolveWorkspace 的 tmp fallback 與測試自訂 stateDir。
func (a *App) migrateLegacyState() bool {
	legacyDir := filepath.Join(a.workspaceDir, ".workbench")
	if legacyDir == a.stateDir || a.workspaceDir == "" {
		return true
	}
	for _, name := range legacyStateNames {
		src := filepath.Join(legacyDir, name)
		if _, serr := os.Lstat(src); serr != nil {
			if os.IsNotExist(serr) {
				continue
			}
			return a.blockLegacyMigration(name, "無法讀取舊路徑（"+src+"）："+serr.Error())
		}
		dst := filepath.Join(a.stateDir, name)
		if _, derr := os.Lstat(dst); derr == nil {
			return a.blockLegacyMigration(name, "舊路徑（"+src+"）與新路徑（"+dst+
				"）同時存在，無法判斷哪一份是權威；請人工確認後保留一份再重新啟動")
		} else if !os.IsNotExist(derr) {
			return a.blockLegacyMigration(name, "無法讀取新路徑（"+dst+"）："+derr.Error())
		}
		if rerr := os.Rename(src, dst); rerr != nil {
			return a.blockLegacyMigration(name, "從 "+src+" 搬到 "+dst+" 失敗："+rerr.Error())
		}
		a.audit("legacy_state_migrated", map[string]any{"name": name, "from": src, "to": dst})
	}
	return true
}

// blockLegacyMigration：遷移失敗的唯一出口——稽核 ＋ UI 橫幅，回 false 讓
// startupAfterWriters 原地中止。
func (a *App) blockLegacyMigration(name, why string) bool {
	msg := "拒絕啟動：" + name + " 的舊路徑遷移未完成——" + why +
		"。在遷移完成之前不開放 session，也不開放核可與阻擋事項操作，" +
		"以免用不完整的記錄繼續執行。"
	// **latch 與 phase 先設，audit 與橫幅後發**：兩者都要取鎖、寫檔，中間的每
	// 一微秒都是「binding 還進得來」的窗口（reviewer 2026-08-19）。光是中止啟動
	// 序列也不夠：Wails binding 仍掛著，UI 一按就會經惰性初始化把新路徑的
	// journal 開起來（見 stateBlocked 欄位 doc）。
	a.blockStateBindings(msg) // 原因與 phase 在同一個臨界區內一起設
	a.audit("legacy_state_migration_blocked", map[string]any{"name": name, "reason": why})
	a.noteStartupBlocker(msg)
	return false
}

// startupEvidence（Task 20）：惰性 gate/plan 之外少數在 startup 就建立的狀態——
// evidence journal／CAS／worktree registry 路徑都落在 <stateDir>/evidence/
// 下，且 CleanupOrphans／CleanOrphanTemps 必須在任何 RunEvidence 呼叫之前跑
// 過一次，才能收乾淨上次程序異常結束留下的 worktree／temp 殘留（brief 凍結：
// 下次啟動兜底逾時 forcedShutdown 未清乾淨的窗口）。liveIDs 傳空 map：啟動當下
// 不可能有任何 in-flight run，registry 裡的每個 active 項目都是孤兒。這幾步
// 全是檔案操作＋（僅在真有孤兒殘留時）git worktree 指令；一個尚未 git init 的
// 全新 workspace（registry 檔不存在或是空檔）不會觸發任何 git 呼叫，因此可以
// 安全地在 ensureGate() 惰性初始化之前無條件執行。
func (a *App) startupEvidence() {
	// 收尾已經開始就不要再建 writer。這是**減少損害**，不是不變量本身——真正
	// 保住不變量的是「startup 沒停就不釋放 lease」（見 shutdown 第 1a／13 步）。
	if a.phaseNow() == phaseShuttingDown {
		return
	}
	// 綁 a.stateDir（受 ownership lease 保護），不是 workspaceDir/.workbench
	// ——理由見 ensureGate 的 doc（tmp fallback 下兩者不同值）。舊路徑上的殘留由
	// migrateLegacyState 在啟動更早的一步處置，這裡不再讀 workspaceDir。
	dir := filepath.Join(a.stateDir, "evidence")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		a.setStartupErrOnce("evidence dir init failed: " + err.Error())
		return
	}
	a.evidenceCASDir = filepath.Join(dir, "cas")
	a.evidenceRegistryPath = filepath.Join(dir, "worktrees.jsonl")
	if j, jerr := evidence.OpenJournal(filepath.Join(dir, "evidence.jsonl")); jerr != nil {
		a.setStartupErrOnce("evidence journal init failed: " + jerr.Error())
	} else {
		a.evidenceJournal = j
	}
	if oerr := evidence.CleanupOrphans(a.workspaceDir, a.evidenceRegistryPath, map[string]bool{}); oerr != nil {
		a.setStartupErrOnce("evidence orphan worktree cleanup failed: " + oerr.Error())
	}
	if _, terr := evidence.CleanOrphanTemps(a.evidenceCASDir); terr != nil {
		a.setStartupErrOnce("evidence orphan temp cleanup failed: " + terr.Error())
	}
}

// failedSink：events.jsonl 開檔失敗時的替身——每次寫入回同一錯誤，
// Manager 會 latch 並以 stream_error fail loud（不無聲丟稽核）。
type failedSink struct{ reason error }

func (s failedSink) Write(contract.Envelope) (appcore.AppendReceipt, error) {
	return appcore.AppendReceipt{}, s.reason
}
func (s failedSink) Close() error { return nil }

// shutdown：§3.6.5 的凍結總序。每一步跑完發一次 shutdownStep（測試注入的
// hookShutdownStep 是唯一讀者，見 TestShutdownFollowsFrozenOrder）——順序本身是
// 契約，不是實作細節。
//
// **與 spec 的一處對齊（M3b Task 24）**：Codex wire log 的 finalize 原本排在
// Manager.Close **之後**，現改為之前。理由是 finalize 那一步會先 terminate 共用
// app-server，所以它是**事件生產者**，必須排在 sink 關閉之前——這也正是原本註解
// 寫的「全部 finalize 之後才關 sink」的本意。
//
// 修掉的**不是** wire log 本身（§3.4.2「關閉期間最後的 frame 不得漏錄」在兩種順序
// 下都成立：完整性由 FinalizeWith 內部的 drain→detach→finalize 自己保證，與
// Manager.Close 的相對位置無關），而是**由那批 frame 導出的 events.jsonl 稽核事件**：
// Manager 關閉後 emitCodexBroadcast／emitCodexUnknownBroadcast／Manager.Emit 一律走
// emitClosedDroppedLocked——只發一則 UI stream_error、不寫 sink。（歸屬失敗那一類另有
// failLoudCodexDispatch 自己的 a.audit，走獨立的 audit.jsonl，不受影響。）
//
// 新順序有 happens-before 保證、不只是「比較合理」：Conn.readLoop 把 notification
// handler **同步**跑在 readLoop goroutine 上，而 FinalizeWith 的 drainStdout 等的正是
// Conn.Done()（readLoop 讀到 EOF 才關）——所以 FinalizeWith 返回時，末段 frame 的
// dispatcher 回呼都已經返回，那些事件必然落在 Manager.Close() 之前。
//
// （已知殘留：OnServerRequest 走 `go c.handleServerRequest(...)`，那條 approval
// goroutine 仍可能在 Manager.Close() 之後 emit。修它要動 internal/codex，不在本 task
// 範圍。）
//
// 反向依賴不存在：FinalizeWith 只寫自己的 wire log 檔與 meta，不經過 Manager。
//
// 收斂上界（**不隨 session 數放大**）：
//   - interrupt／terminate ≤ 5s：Claude 的 proc.Terminate 非阻塞（SIGTERM 後由
//     背景 goroutine 做 grace→SIGKILL 升級）；Codex 的 turn/interrupt RPC 自帶
//     5s ctx，8 個 session 全部並行。
//   - per-session teardown ≤ 15s：CloseSequence 的 quiesce 5s ＋ kill 10s，逐 host
//     並行——4 個卡死的 Claude 仍是**單一** 15s 窗口，不乘以 session 數。Codex 側的
//     teardown 沒有等待（共用 conn，不關 server）。
//   - 共用 app-server 收尾 ≤ 10s：FinalizeWith 內的 Terminate→Wait（proc grace 5s
//     後 SIGKILL）＋ 等 stdout 汲取的 wireDrainTimeout 5s。**只有一份**——4 個 Codex
//     session 共用同一條 codex.Conn 與同一個 app-server，不是每個 session 各一份。
//   - Manager.Close／index flush／registry Sync：純檔案 I/O，無等待。
//
// 合計約 30s 上界，與 session 數無關（§5.4：「8 session 含一個卡死 Claude →
// shutdown 總時間仍為單一 bounded window」）。
func (a *App) shutdown(ctx context.Context) {
	a.shutMu.Lock()
	a.phase = phaseShuttingDown // 1) 拒新 StartSession／ensureAppServer／SpecAssist／EndSession／NewSession（review P1）
	a.shutMu.Unlock()
	// 立刻 cancel assist 根 context：**排在 reclaimAssists 之前**，因為 reclaim
	// 掃的 registry 可能還沒收到剛進場那一筆（見 procRootCtx 的 doc）。
	a.cancelProcRoot()
	a.shutdownStep("reject_new_txn")

	// 1a) 等 startup 收斂。startup 不是 binding，phase 擋不住它——它可能正停在
	// 半途，稍後繼續建立 evidence journal 之類的 writer。等不到就記下來，第 13
	// 步據此**不釋放 lease**（處理原則同背景 frame worker）。
	// **等不到就直接進 retained 結局，不再往下收任何資源**（reviewer 2026-08-19）：
	// 先前只是記下來繼續跑，於是 watcher 被停、manager／wire 被關，晚到的 startup
	// 隨後又把 spec／plan watcher 重新建起來——資源狀態比不收更糟。retained 路徑
	// 的原則是「保留所有 startup 仍可能用到的東西，交由 process exit 一起回收」。
	if !a.awaitStartupStopped(a.startupDrainWindow()) {
		a.audit("instance_lease_retained", map[string]any{
			"startupStopped": false,
			"reason":         "startup 未在收尾窗口內結束",
			"note": "lease、session registry、audit writer 與所有 startup 仍可能使用的資源" +
				"一併留到 process 結束，由作業系統回收"})
		a.shutdownStep("instance_lease_retained")
		return
	}

	a.stopSpecWatch() // 2) 停 spec/ watcher：先收斂，避免與後續 manager.Close() 競態
	a.stopPlanWatch() // 2a) 停 plan/ watcher，同上理由
	a.stopAdmissionMonitor()
	a.reclaimAssists()      // 2b) cancel 每個 in-flight SpecAssist（bounded：runner 界限內退出）
	a.reclaimEvidenceRuns() // 2c) cancel 每個 in-flight RunEvidence（task-20：同上理由，必須早於 inflight.Wait）
	a.cancelRebuild()       // 2d) 取消 replay index 重建重試迴圈並等它收斂（見其 doc；必須早於 inflight.Wait）
	a.inflight.Wait()       // 2e) 等已取得 ownership 的交易（含 assist teardown 的 endTxn）完成
	a.shutdownStep("stop_watchers")

	// 3) snapshot：host 與 pending approval 各取一份快照，之後的每一步都用這兩份。
	//
	// 兩份快照的完整性保證**不同，不要混為一談**：
	//   - host：先拒新交易（reject_new_txn）再快照，之後不可能有新的 host 進來
	//     ——建立 host 的入口一律經 beginTxn。
	//   - approval：**沒有這個保證**。registerApproval 的兩條來源（Claude 的
	//     pumpApprovals、Codex 的 OnServerRequest → codexApproval）都不經
	//     shuttingDown 閘門，快照之後仍可能登記新的 approval，那些不會拿到下一步
	//     的顯式 deny。它們仍是 fail-closed，但兜底的是各自的 broker／RPC timeout
	//     與子行程退出，不是這裡的 deny。
	hosts := a.snapshotHosts()
	apprIDs := a.pendingApprovalIDs(nil)
	a.shutdownStep("snapshot")

	// 4) 全部 approval fail-closed deny（§3.6.5）。單筆失敗不中斷其餘筆，也不中斷
	// 後續收尾——與 §3.6.3 的移除路徑同一裁決（「deny 部分失敗時仍 terminate provider」）。
	if err := a.denyApprovals(apprIDs, "shutdown"); err != nil {
		a.audit("shutdown_deny_approvals_error", map[string]any{"error": err.Error()})
	}
	a.shutdownStep("deny_approvals")

	// 5-7) interrupt／terminate → 並行 teardown → 全部 host 收乾（步驟名由 forcedShutdown 發出）。
	// pumpsStopped 與 err 是兩種狀態，分開處置（見 forcedShutdown 的 doc 與第 13 步）。
	pumpsStopped, ferr := a.forcedShutdown(hosts)
	if ferr != nil {
		a.audit("shutdown_forced_error", map[string]any{"error": ferr.Error()})
	}

	// 8-9) 共用 app-server：terminate → wait（Conn.Done）→ finalize wire log。
	// §3.4.2 的收尾總序（terminate → wait → stdout 汲取完成 → detach → finalize
	// wire log）全在 FinalizeWith 內，與死亡 reaper／受控 replacement 共用同一份
	// 實作；冪等，watcher 已收過就直接回原結果。Take 取出即清空 ownership，無後續
	// 回填（shuttingDown 已擋掉所有會重建 server 的交易）。
	a.shutdownStep("server_terminate_wait")
	if o, ok := a.codexSingle.Take(); ok {
		if err := o.FinalizeWith(nil); err != nil {
			a.audit("shutdown_wire_log_finalize_error", map[string]any{"error": err.Error()})
		}
	}
	a.shutdownStep("wirelog_finalize")

	// §3.4.4：segment journal 的 handle 收尾。排在 wirelog_finalize 之後、
	// manager_close 之前——最後一批 Append 發生在步驟 5-7 的 codexTeardown 裡，
	// 這時已經全部收斂。刻意不另立 shutdownStep：關一個 append-only handle 沒有
	// 順序契約要守，加一個步驟名只會讓既有的總序斷言多一個無意義的節點。
	// §3.4.3：歷史歸屬展開的 bounded drain（owner 契約第 6 條）。**排在
	// wireSegments.Close 之前**——drain 期間 worker 不碰 SegmentSet（job 自帶
	// segments 快照），但把 handle 關在還可能有 append 的東西之前就是找麻煩。
	// 未完成的工作留在 job journal，下次啟動補完；但 worker 有沒有真的退出要往
	// 下傳——它還活著時**不得釋放 lease**（見 drainWireFrameJobs 的 doc 與第 13 步）。
	workerStopped := a.drainWireFrameJobs()
	a.closeWireFrameJobs()
	if a.wireSegments != nil {
		if err := a.wireSegments.Close(); err != nil {
			a.audit("wire_segments_close_error", map[string]any{"error": err.Error()})
		}
	}

	// 10) 全部事件生產者都已停止，才關 sink（pending queue abort+flush 兜底）
	if a.manager != nil {
		_ = a.manager.Close()
	}
	a.shutdownStep("manager_close")

	// 11) replay index flush／checkpoint（§3.6.5 總序：**在 Manager.Close 之後**）。
	// Manager.Close 會 flush pending queue，那些事件仍要進 index，所以 index
	// 不得在它之前停止接收。
	//
	// 為什麼正常關閉需要這一步：checkpoint 落盤被節流到 turn boundary（見
	// replayindex.Observe），關閉當下若有 WSID 的 turn 還開著，磁碟 checkpoint
	// 會停在上一個 boundary——效果跟 crash 一樣，得靠下次啟動的補掃修復。正常
	// 關閉不該依賴 crash 修復機制。Index 沒有 Close：turn 檔逐次開關、checkpoint
	// 以 atomic rename 落盤，Flush 之後沒有待關閉的 handle。
	//
	// index 處於 unverified latch 時 Flush 是 no-op（見 replayindex 的欄位
	// doc：沒對過帳的 checkpoint 落盤只會把缺口固化）。被跳過的步驟不能無
	// 聲，這裡照樣留一筆稽核。
	if a.replayIndex != nil {
		if a.replayIndex.Unverified() {
			a.audit("replay_index_flush_skipped", map[string]any{
				"reason": "index 未通過啟動驗證，checkpoint 留給下次啟動對帳"})
		} else if err := a.replayIndex.Flush(); err != nil {
			a.audit("replay_index_flush_error", map[string]any{"error": err.Error()})
		}
	}
	a.shutdownStep("index_flush_close")

	// 12) session registry Sync：tombstone／entry 的最後一次落盤（§3.6.5 末步）。
	// uncertain latch 期間刻意跳過、只留稽核（同上方 index_flush 的處置形狀）：
	// 記憶體現況本身已經不知道是不是磁碟上那一份，再寫一次只會把未知固化。
	if a.wsReg != nil {
		if a.registryUncertain() {
			a.audit("shutdown_registry_sync_skipped", map[string]any{
				"reason": "registry commit 結果不確定，最終落盤交給下次啟動以磁碟內容為準"})
		} else if err := a.noteRegistryUncertainErr("shutdown_sync", "", a.wsReg.Sync()); err != nil {
			a.audit("shutdown_registry_sync_error", map[string]any{"error": err.Error()})
		}
	}
	a.shutdownStep("registry_sync")

	// 殘留 host 的 broker：teardown 成功的 host 已把自己從 registry 取出並關掉
	// broker，留在這裡的是 teardown 失敗／從未進入收尾的那些。**這是 best effort、
	// 不是完整收尾**——只關 broker（釋放 socket），不 Terminate sess、不 finalize
	// lease：走到這一步代表 forcedShutdown 的 CloseSequence 已經失敗過一次，同樣
	// 的操作在此重試沒有新的成功理由，而 app 即將退出、OS 會回收子行程。錄流
	// meta 缺失是已知後果（CloseSequence 失敗時 finalize 本來就沒跑成）。行為與
	// 遷移前的單例版同構。
	for _, h := range a.snapshotHosts() {
		if h.broker != nil {
			_ = h.broker.Close()
		}
	}

	// 13) 關 audit writer → 釋放 single-instance ownership lease：**總序的最後兩步**。
	//
	// 排在這裡不是美觀問題：manager（events sink）／replay index checkpoint／
	// session registry／wire segments 的最後一次落盤全部在上面幾步，任何提早
	// 釋放都會讓第二個 process 在我們還在寫的時候進來，AppendReceipt 的 offset
	// 與 registry 的 temp/rename 前提就破了。
	//
	// **要守的不變量是「lease 釋放之後不得再有任何 state mutation」**，不是 fd
	// 的開關狀態（owner 2026-08-19）。所以釋放 lease 的前提是**兩個背景 writer
	// 都確定停了**，不是其中一個：
	//
	//	workerStopped → 背景 frame 展開 worker（寫 audit.jsonl、覆寫 sidecar）
	//	pumpsStopped  → 每個 Claude host 的 pump goroutine（寫 events sink、
	//	                經 init 綁定改寫 sessions.json）
	//
	// startup 本身也是一種背景 writer，但它在第 1a 步就處理掉了——等不到就直接
	// 早退，連下面這些收尾都不做。
	//
	// 任一為 false 就走保留路徑：**一律不手動釋放**，process 在仍持鎖的狀態下
	// 結束，OS 同時回收 kernel lock 與 fd，殘留寫入因此永遠落在「我們仍持有
	// lease」的期間內。這條路徑刻意**不關 registry、也不關 audit writer**——把
	// 它們關掉只會讓還沒退出的 writer 從「合法寫入」變成「靜默消失」或多一筆
	// 沒人處理的錯誤，而磁碟事實的正確性靠的是鎖還在，不是 handle 關了。
	//
	// contract §5：不得為了滿足 shutdown timeout 而提早釋放 lease。
	if !workerStopped || !pumpsStopped {
		a.audit("instance_lease_retained", map[string]any{
			"workerStopped": workerStopped, "pumpsStopped": pumpsStopped,
			"reason": "背景 writer 未在收尾窗口內退出（frame 展開 worker／Claude pump）",
			"note":   "lease、session registry 與 audit writer 一併留到 process 結束，由作業系統回收"})
		a.shutdownStep("instance_lease_retained")
		return
	}
	// 正常收尾順序（owner 2026-08-19）：確認背景工作已結束 → 關 session
	// registry → 關 audit writer → 釋放 lease。registry 排在 audit 之前，遲到的
	// Bind 才有地方留下 ErrRegistryClosed 那筆稽核。
	a.closeSessionRegistry()
	a.closeTaskRunJournal()
	a.closeAuditWriter()
	// 釋放之後把 a.lease 設 nil：lease 是 capability，收掉之後任何 writer
	// 初始化都必須重新取得（Lock.Held() 在 Release 之後為 false，這裡再補一層
	// 讓重複 shutdown 也安全）。startup 取鎖失敗那條路徑 a.lease 本來就是 nil，
	// 所以不會誤放別人的鎖。
	//
	// 釋放失敗只能走 stderr：audit writer 已經關了，而這一刻再開回去寫就是我們
	// 正要禁止的那件事（lease 邊界之後的 state mutation）。
	if err := a.lease.release(); err != nil {
		fmt.Fprintln(os.Stderr, "sdlc-workbench: 釋放 single-instance lease 失敗："+err.Error())
	}
	a.lease = nil
	a.shutdownStep("instance_lease_release")
}

// forcedShutdown：shutdown 專用並行收尾（正常 EndSessionFlow 會被 busy／pending
// submit 擋住，無法保證 E8）。每個 active provider：先 interrupt／terminate active
// turn → 走收尾；EndSessionFlow 被 lifecycle 狀態拒絕時直接 teardown 兜底（lease
// 冪等）。兩邊都被等待、錯誤 errors.Join 保留、一邊失敗不跳過另一邊。
//
// claude 側 ErrEndInProgress 裁定（review P2，TestShutdownForcedWaitsForBoth
// flaky 的根因）：sess.Terminate() 會讓 process 死掉，喚醒 startClaude 內建的
// 自然收尾 reaper（見其 doc）——它與這裡幾乎同時嘗試 BeginEndSession，輸家收到
// ErrEndInProgress。這個 session 本就在收尾中，teardown 的目的（結束 session、
// finalize 錄流）正被贏家那條路徑達成，不是 forced shutdown 真的失敗，故裁定
// 為 benign、不計入 shutdown 錯誤——但仍要確認 teardown 真的收斂才能返回（見
// switch 內對應分支）。host.teardownFn 是 startClaude 建的 sync.OnceValue：
// 兩條路徑共用同一份，任一方呼叫它都只會執行一次真正的 CloseSequence，另一方
// 只是阻塞等它做完（收斂上限即 CloseSequence 自身 quiesce/kill timeout），不會
// double-Close／double-Terminate／double-Finalize。
//
// M3b §3.3：claude 側改為逐 sessionHost 並行收尾——每個 host 有自己的子行程、
// broker、lease 與 WSID slot，彼此獨立；一個收尾失敗不跳過其他，錯誤全部
// errors.Join 保留。
//
// M3b §3.6.5（Task 24）：拆成兩段，對齊凍結總序「全部 session 先 interrupt／
// terminate → per-session teardown 並行」。兩段各自並行、各自等收斂：第一段只發
// 訊號（Claude 的 proc.Terminate 非阻塞、Codex 的 interrupt RPC 自帶 5s ctx），
// 第二段才是會等 quiesce／kill 的 CloseSequence。hosts 由呼叫端在 snapshot 那一步
// 取得（同一份快照貫穿整段 shutdown），不在這裡重新掃 registry。
//
// # 兩個回傳值是**兩種不同的狀態**，不可互相代替（owner 2026-08-19）
//
//	pumpsStopped → 每個 Claude host 的 pump goroutine 是否都確實結束。
//	err          → 收尾途中的錯誤（CloseSequence／lease finalize／錄流 meta…）。
//
// 檔案收尾失敗與「goroutine 還活著」是兩件事：前者代表這次收尾留下不完整的
// 證據，後者代表**還有一個 writer 在跑**，lease 因此不得釋放（見 shutdown 第
// 13 步）。把 err != nil 當成「pump 還活著」會讓每一次 meta 寫入失敗都白白保住
// lease；反過來拿 err == nil 當成「pump 都停了」則會在真的有殘留 goroutine 時
// 放行——那正是這次要堵的洞。所以兩者分開回報。
func (a *App) forcedShutdown(hosts []*sessionHost) (pumpsStopped bool, err error) {
	var claudeHosts, codexHosts []*sessionHost
	for _, h := range hosts {
		switch h.provider {
		case contract.ProviderClaude:
			if h.sess == nil || h.teardownFn == nil { // 未完成 publish 的 host 不可能存在（見 sessionHost doc）
				continue
			}
			claudeHosts = append(claudeHosts, h)
		case contract.ProviderCodex:
			codexHosts = append(codexHosts, h)
		}
	}

	// 第一段：全部 session 先 interrupt／terminate（並行；不做任何收尾動作）。
	var iwg sync.WaitGroup
	for _, ch := range claudeHosts {
		iwg.Add(1)
		go func() {
			defer iwg.Done()
			_ = ch.sess.Terminate() // 加速後續 CloseSequence 的 quiesce
		}()
	}
	// codex 側：所有 session 共用同一條 conn 與長駐 server，因此這裡不 Terminate
	// server（shutdown() 在全部 host 收乾之後才 Take＋Terminate），只 interrupt
	// 各自的 active turn（best effort，逾時不影響收尾）。
	for _, ch := range codexHosts {
		iwg.Add(1)
		go func() {
			defer iwg.Done()
			if ch.runner == nil || ch.runner.ActiveTurnID() == "" {
				return
			}
			a.mu.Lock()
			conn := a.codexConn
			a.mu.Unlock()
			if params, perr := ch.track.InterruptParams(); perr == nil && conn != nil {
				ictx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				_, _ = conn.Call(ictx, codex.MethodTurnInterrupt, params)
				cancel()
			}
		}()
	}
	iwg.Wait()
	a.shutdownStep("interrupt_terminate")

	// 第二段：per-session teardown 並行（goroutine＋WaitGroup 收斂；不得逐 session
	// 串行——4 個卡死的 Claude 必須共用單一 bounded window）。步驟名在 goroutine
	// 啟動**之前**發出，才與 per-host 的 hookTeardownEntered 有確定性順序。
	var wg sync.WaitGroup
	errs := make([]error, len(claudeHosts)+len(codexHosts))
	a.shutdownStep("teardown_parallel")
	for i, ch := range claudeHosts {
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer a.teardownHook(a.hookTeardownDone, ch.wsid)
			a.teardownHook(a.hookTeardownEntered, ch.wsid)
			if h := a.hookForcedShutdownClaudeBeforeFlow; h != nil { // 測試 barrier：見 App 欄位 doc
				h()
			}
			err := appcore.EndSessionFlow(a.manager, ch.wsid, nil, ch.teardownFn)
			switch {
			case err == nil:
				// forced shutdown 自己贏得 BeginEndSession、teardown 已完成。
			case errors.Is(err, appcore.ErrEndInProgress):
				if h := a.hookForcedShutdownClaudeBenign; h != nil { // 測試 barrier：見上方 doc
					h()
				}
				if terr := ch.teardownFn(); terr != nil { // 只等收斂；ErrEndInProgress 本身不計入錯誤
					errs[i] = terr
				}
			default:
				terr := ch.teardownFn() // 其餘 lifecycle 擋住：直接收尾兜底（OnceValue 保證冪等）
				errs[i] = errors.Join(err, terr)
			}
		}()
	}
	for i, ch := range codexHosts {
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer a.teardownHook(a.hookTeardownDone, ch.wsid)
			a.teardownHook(a.hookTeardownEntered, ch.wsid)
			if err := appcore.EndSessionFlow(a.manager, ch.wsid, nil, func() error {
				return a.codexTeardown(ch.wsid, ch)
			}); err != nil {
				terr := a.codexTeardown(ch.wsid, ch) // lifecycle 擋住：直接收（lease.Finalize 冪等）
				errs[len(claudeHosts)+i] = errors.Join(err, terr)
			}
		}()
	}
	wg.Wait() // 每一邊都必須被等待
	// 步驟名是 §3.6.5 的凍結字串（第 7 步「全部 Codex session host 收完」），但這裡
	// **實際等的是全部 host、含 Claude**——單一 WaitGroup，Codex 收乾必然涵蓋其中。
	// 刻意不拆成兩個 WaitGroup 只為讓 Claude 與共用 app-server 收尾重疊那幾秒：多一
	// 份狀態、換不到 bounded window 的改善（Manager.Close 本來就得等全部 host）。
	a.shutdownStep("codex_hosts_done")
	return a.claudePumpsStopped(claudeHosts), errors.Join(errs...)
}

// claudePumpsStopped：每個 Claude host 的 pump goroutine 是否都**確實**已結束。
//
// 判準是 host.pumpDone 這個 channel 有沒有關（appcore.Pump 在 event channel 收
// 乾之後才關它），不是 teardown 的回傳值——CloseSequence 會在 quiesce／kill 逾時
// 之後仍以 Exit{Exited:false} 盡力 finalize 並回錯，那條路徑上 pump 可能仍卡在
// 一次 Emit 裡沒退出。
//
// 「無法確認」一律當成未結束（fail closed）：pumpDone 為 nil 代表這個 host 沒有
// 可查證的 pump 收斂訊號，此時宣稱它停了就是在猜。Codex host 不在判定範圍——
// 它們沒有 per-host pump goroutine（共用同一條 conn 與 dispatcher）。
func (a *App) claudePumpsStopped(claudeHosts []*sessionHost) bool {
	stopped := true
	for _, ch := range claudeHosts {
		if ch.pumpDone != nil {
			select {
			case <-ch.pumpDone:
				continue
			default:
			}
		}
		stopped = false
		a.audit("shutdown_claude_pump_still_running", map[string]any{
			"wsid":      string(ch.wsid),
			"confirmed": ch.pumpDone != nil,
			"note":      "pump goroutine 未在收尾窗口內結束；保留 ownership lease"})
	}
	return stopped
}

// shutdownStep：§3.6.5 凍結總序的探針（同 startupStep／removeStep 慣例）。
func (a *App) shutdownStep(step string) {
	if a.hookShutdownStep != nil {
		a.hookShutdownStep(step)
	}
}

// teardownHook：per-session teardown 的進場／收斂探針（見 hookTeardownEntered doc）。
func (a *App) teardownHook(h func(appcore.WSID), w appcore.WSID) {
	if h != nil {
		h(w)
	}
}
