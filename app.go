package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/wailsapp/wails/v2/pkg/runtime"

	"github.com/slam0504/sdlc-workbench/internal/appcore"
	"github.com/slam0504/sdlc-workbench/internal/assist"
	"github.com/slam0504/sdlc-workbench/internal/audit"
	"github.com/slam0504/sdlc-workbench/internal/claude"
	"github.com/slam0504/sdlc-workbench/internal/codex"
	"github.com/slam0504/sdlc-workbench/internal/contract"
	"github.com/slam0504/sdlc-workbench/internal/escalation"
	"github.com/slam0504/sdlc-workbench/internal/evidence"
	"github.com/slam0504/sdlc-workbench/internal/forge"
	"github.com/slam0504/sdlc-workbench/internal/gate"
	"github.com/slam0504/sdlc-workbench/internal/journal"
	"github.com/slam0504/sdlc-workbench/internal/ports"
	"github.com/slam0504/sdlc-workbench/internal/replayindex"
	"github.com/slam0504/sdlc-workbench/internal/spec"
	"github.com/slam0504/sdlc-workbench/internal/taskrun"
	"github.com/slam0504/sdlc-workbench/internal/wirelog"
)

// App 是薄綁定層：workspace／CLI 解析、Wails 事件出口與 provider 接線。
// 序列化、coordinator、lifecycle 與錄流收尾全部在 internal/appcore。
type App struct {
	ctx          context.Context
	workspaceDir string
	stateDir     string
	workspaceSrc string
	// workspaceConfirm：B4 的 workspace 確認狀態（spec §5.2）。獨立欄位＋自己的 mutex，
	// 刻意不放進 startupState——那會動到 CLIInfo 的形狀與 startupInfo 的欄位枚舉守門。
	// 零值＝尚未解析＝fail closed（閘門拒絕），production 在 acquireStateLease 解析完
	// workspace 的當下寫入。
	workspaceConfirm workspaceConfirmation
	// startupMu 保護**啟動資訊這一組欄位**：startupErr／startupBlockers／
	// toolsDirPath／toolsSource／nodePath（owner 2026-08-19）。
	//
	// 這不是理論上的競態：這五個欄位在 startup 的 goroutine 上發布，而 CLIInfo()
	// 是 Wails binding——UI 一開視窗就可能在**另一條 goroutine** 上讀它們，
	// startupAfterWriters 正在寫 toolsDirPath／nodePath 的同一刻。
	//
	// 規約：
	//   - 一律經本檔的存取器讀寫，不直接碰欄位（測試的單執行緒前置除外）。
	//   - **鎖內只複製字串，不做 I/O**——node --version／CLI version probe 都要
	//     先取快照、放鎖之後才 exec（見 startupSnapshot 的呼叫端）。
	//   - 鎖序：auditMu → startupMu（noteAuditInvariantBrokenLocked 持 auditMu
	//     時會呼叫 appendStartup）。所以持有 startupMu 期間**不得**呼叫 a.audit()
	//     或任何會取 auditMu 的東西，否則就是反向鎖序。
	// startupData：啟動資訊的**唯一**持有處（見 startupState）。startupInfo 的
	// 全部欄位（枚舉見測試 startupInfoFields，新增欄位會被它擋下）與那把鎖
	// 都封在裡面，App 上不再有散落的 startup 欄位——「有沒有持鎖」因此不再是控制
	// 流程分析的問題，而是型別可及性的問題（reviewer 2026-08-20）。
	startupData startupState
	// workspaceSnap／workspaceSrcSnap：workspaceDir／workspaceSrc 的**受鎖副本**。
	//
	// CLIInfo 是唯一容許在 startup 期間執行的 binding（啟動診斷），所以它讀到的
	// 每一個欄位都必須受同一把鎖保護。原生欄位 a.workspaceDir 由
	// acquireStateLease 在啟動途中寫入，其餘讀者都是已進交易閘的 binding——那條
	// 路徑有 shutMu 的 release/acquire 邊，安全；只有 CLIInfo 沒有，所以另外留
	// 一份快照給它（reviewer 2026-08-20）。
	// lease：開啟／持有 state writer 的 ownership capability。
	//
	// **nil ＝沒有 capability ＝一律拒絕**，不是「沒設就當作沒問題」。所有
	// writer 初始化入口都要求出示一份對得上 stateDir 的 lease（見 stateLease
	// 與 openStateWriters）。
	lease *stateLease
	// workspaceErr：resolveWorkspace 的錯誤，由 acquireStateLease 快取（它是
	// canonical state directory 的唯一解析點），startup 讀來 fail loud。
	workspaceErr error
	// startupBlockers：已經插到最前面的第一則 blocker（見 appendStartup）。
	// 只用來判斷「要不要再插一次」——若每一則 blocker 都前插，多則之間的順序會
	// 變成反向（後到的排最前）。
	//
	// **已知代價**：第二則之後的 blocker 會排在既有的良性 warning **後面**，
	// 也就是嚴重度排序對它們不成立。目前不可達（兩個 blocker 呼叫點在同一次
	// 啟動中互斥：registry 載入失敗會直接 return，走不到 backfill），所以刻意
	// 不為此加一份 blocker／warning 分開累積的資料結構。新增第三個 blocker
	// 呼叫點時要重新檢查這個前提。
	diagramPath string

	registry *claude.Registry
	manager  *appcore.Manager
	restore  *restoreStore

	// M3b §3.5：per-WSID turn 索引（Task 15-19 的 replayindex.Index）。nil 代
	// 表這次啟動沒有可用的 index——index 只是快取，缺它不影響 audit 權威性，
	// 但 §3.8 的視窗化載入與 §3.2.3 的 incomplete turn 偵測會一併停用（兩者
	// 都以 index 為唯一來源，不另做一份掃描實作）。
	replayIndex *replayindex.Index

	// indexUnverified：啟動期 index 未通過驗證的 latch——涵蓋兩種來源：
	// (a) VerifyOrRebuild 執行後失敗；(b) registry 載入失敗讓 restoreSessions
	// 提前 return，`index_verify` 根本沒跑到（見 restoreSessions 的 early return）。
	// 兩者留下的都是「index 從未與 audit 對齊」，後果相同。
	//
	// 為什麼「失敗就不能再信」而不是「失敗但還能用」：verifyOrRebuildLocked
	// 是**邊做邊改狀態**的——先清 checkpoint／turns、必要時 quarantine turn
	// files，最後才 rescanFromLocked。若它在 rescan 中途失敗，記憶體裡留下的是
	// 「掃到一半」的狀態；接著第一筆 live 事件進 Observe 就會把 checkpointOffset
	// 直接推到該筆的 receipt.EndOffset，**跳過中間那段沒掃到的 audit**——那段
	// 的 turn record 從此沒人會補（下次啟動的 rescanFrom 也是從新 checkpoint
	// 起掃），index 出現靜默且永久的缺口，而 LoadTurnsBefore 只會少回幾個
	// turn、不會回錯。
	//
	// 所以這裡 latch 成「不可信」，讓 LoadTurnsBefore fail loud 並提示重啟。
	// 刻意**不**排程 runtime 重建：RuntimeRebuild 的 bulkRebuild 永遠從
	// max(rebuildCursor, checkpointOffset) 起掃，而此刻那個值本身就是毒的，
	// 重建只會把缺口固化。需要的是「reset turn files ＋從 offset 0 全量」語意，
	// 那條路徑目前只有啟動期的 VerifyOrRebuild 有。
	//
	// atomic：寫在啟動序列（單執行緒），讀在 binding（Wails 另一條 goroutine）。
	indexUnverified atomic.Bool

	// eventSink：events.jsonl 的具體 sink。Manager 只需要 appcore.AuditSink，
	// 這裡另外留一份具體型別**只為了 End()**——replayindex 的 auditEndFunc 契
	// 約要求「不得取 emit mutex、且不持鎖時也能安全讀」，唯一滿足的來源就是
	// sink 內部那個 atomic offset（見 appcore.JSONLSink.End）。開檔失敗時為
	// nil，此時不接 index。
	eventSink *appcore.JSONLSink

	// M3b §3.1：workspace session 的 durable metadata store（Task 2 的
	// wsregistry.Store；由 Task 6 的 registry 載入流程接上）。介面而非具體型別，
	// 讓建立交易的補償路徑可以用 stub 注入 persist 失敗。
	wsReg sessionRegistry

	// createDegradedMu／createDegradedSet：per-provider create-degraded latch
	// （§3.1）——CommitCreate 與 registry 回滾雙雙失敗時，Manager 與 registry
	// 已無法證明一致，該 provider 自此拒絕新建，直到 app restart 由 registry
	// 為權威還原。刻意沒有 in-process 解除路徑；既有 session 完全不受影響。
	createDegradedMu  sync.Mutex
	createDegradedSet map[contract.Provider]bool

	// hookForceCommitCreateError：測試注入——讓 commitCreate 直接回這個錯誤，
	// 用來驅動「CommitCreate 失敗」的兩條補償路徑（真實 CommitCreate 只在
	// closed／stale token 時失敗，兩者都無法在不破壞 Manager 狀態下重現）。
	hookForceCommitCreateError error

	// crTokenMu／crTokens：Remove × New 共用的 provider-scoped ownership token
	// （§3.6.2）——CreateSession 與 RemoveSession 對同一 provider 互斥序列化，
	// 兩者的「持有期間」分別涵蓋各自整段編排（Reserve→Commit／deny_approvals→
	// decrement_count），而不只是其中一步，否則兩者仍可能交錯看到半完成狀態。
	//
	// 鎖序（凍結；避免 plan 階段抓到的那個 deadlock）：token 一律是兩條路徑
	// 最先取得的鎖，且在成功取得之前兩者都不持有任何其他 App 內部鎖
	// （a.mu／apprMu／manager 內部 mutex／createDegradedMu 皆不會在等 token 期間
	// 被持有）——因此不存在「A 等 B 持有的鎖、B 等 A 持有的鎖」的反向鎖序，
	// 兩條路徑只可能互相等待這一把鎖本身，不會死鎖。crTokenMu 只保護 map 本身
	// 的建立，不是要序列化的那把鎖，取得後立即釋放，不跨臨界區持有。
	//
	// 持有時間上界（review round-2 Minor #3）：RemoveSession 的 teardown
	// （claudeTeardown 的 CloseSequence）跑在 token 臨界區內，一次移除最長可能
	// 卡住同一 provider 的 CreateSession／另一個 RemoveSession 達 quiesce(5s)+
	// kill(10s) ≈ 15s。這是 §3.6.2「token 涵蓋整段編排」的必然代價，不是 bug；
	// token 不是輕量互斥，呼叫端（含未來新增的入口）不得假設它總是瞬間釋放。
	crTokenMu sync.Mutex
	crTokens  map[contract.Provider]*sync.Mutex

	// removeTokenHeld：測試專用——RemoveSession 目前是否持有 provider token
	// （TestRemoveXNewShareOwnershipToken 用來斷言 Create 不會在 Remove 持有
	// 期間搶到）。由 removeTokenHeldForTest 讀取；production 無讀者。
	removeTokenHeld atomic.Bool

	// hookRemoveStep：測試注入——RemoveSession §3.6.2 凍結順序的探針（同
	// startupStep／wireStep 慣例：步驟名代表「跑到了」，不代表每一步都做了新
	// 工作——lease_finalize 對 claude 是 teardown 內已完成的檢查點、對 codex
	// 無 session-scoped lease 故恆為 no-op）。production 恆為 nil。
	hookRemoveStep func(step string)

	// hookShutdownStep：測試注入——shutdown §3.6.5 凍結總序的探針。步驟名一律在
	// 該步的工作**完成之後**發出，兩個例外都寫在發出點旁邊：teardown_parallel
	// 標記「並行階段開始」（必須早於任何 per-host hook 才有確定性順序），
	// server_terminate_wait 標記「進入共用 app-server 收尾」——它與 wirelog_finalize
	// 夾住同一個 GenerationOwner.FinalizeWith 呼叫（terminate → wait → drain →
	// detach → finalize 是它內部的凍結順序，見 internal/codex/owner.go 與其
	// owner_test.go），App 層看得到的只有「進入」與「已完成」兩個邊界。
	// production 恆為 nil。
	hookShutdownStep func(step string)

	// hookTeardownEntered／hookTeardownDone：測試注入——每個 per-session teardown
	// goroutine 的進場／收斂點（Claude 與 Codex 共用）。並行性 barrier 用它而不是
	// CloseSequence 的 timer：Codex 四個 session 共用同一條 conn 與同一個 app-server，
	// 本就不會、也不該產生 per-host 的 CloseSequence timer。
	//
	// 這兩個 hook 由各自的 teardown goroutine 呼叫，與 hookShutdownStep（shutdown
	// 主 goroutine）不同 goroutine——同時記錄兩者的測試必須自行加鎖。production 恆為 nil。
	hookTeardownEntered func(w appcore.WSID)
	hookTeardownDone    func(w appcore.WSID)

	// hookRemoveHoldingToken：測試注入——RemoveSession 取得 provider token 之後
	// 呼叫，用來確定性地讓測試把 Remove 卡在「持有 token、尚未完成」的窗口。
	// hookCreateWaitingForToken／hookCreateAcquiredToken：CreateSession 對應的
	// 等待／取得探針。三者皆 production 恆為 nil。
	hookRemoveHoldingToken    func()
	hookCreateWaitingForToken func()
	hookCreateAcquiredToken   func()

	auditMu    sync.Mutex
	auditF     *os.File
	auditChain *audit.ChainWriter
	// auditState：稽核寫入器的生命週期（owner 2026-08-18）。不要只靠
	// `auditF != nil` 猜狀態——那個判斷把「還沒取得 lease，本來就不該寫」與
	// 「已經 ready 卻寫不出去」壓成同一件事，而後者是不變量破壞。
	//
	//	auditUnavailable → 尚未取得 lease／啟動被拒，**或**收尾已在釋放 lease 之前
	//	                   收掉 writer。兩者都不該寫 state audit，丟棄是正確行為；
	//	                   拒絕原因由 startupErr／stderr／UI 呈現，不在這裡重複。
	//	auditReady       → 已取得 lease 且 writer 開啟成功。此後 auditF 為 nil 是
	//	                   不變量破壞，必須 fail loud（見 audit）。
	//
	// 只有兩態，理由見 auditLifecycle 常數區塊。
	auditState auditLifecycle
	// auditBrokenNoted：不變量破壞的橫幅／stderr 已出過一次（去重，見
	// noteAuditInvariantBrokenLocked）。
	auditBrokenNoted bool
	// hookAudit：測試注入，在 audit 寫入之前於**呼叫端的 goroutine** 上同步執行。
	// 唯一用途是驗證「某筆稽核是同步寫的」——把 a.audit 換成 go a.audit 之後，hook
	// 會跑在別的 goroutine 上，stack 裡就不會有呼叫端。production 恆為 nil。
	hookAudit func(kind string)
	// hookAuditErrWrite／hookAuditErrSync：測試注入，僅供 auditErr() 在持有 auditMu
	// 時確定性地模擬「部分寫入失敗」與「Sync 失敗」後的截斷回滾路徑。production 恆為 nil。
	hookAuditErrWrite func(f *os.File, p []byte) error
	hookAuditErrSync  func(f *os.File) error
	// hookAuditWriterWrite：測試注入，僅供 auditWriter 在持有 auditMu 時模擬底層
	// 寫入錯誤或部分寫入（回傳寫入位元組數與 error）。production 恆為 nil。
	hookAuditWriterWrite func(f *os.File, p []byte) (int, error)

	// readyAckMu／readyAckRecorded：B3b-ready 的 exactly-once 寫入閘（review668）。
	// 鎖序：readyAckMu → auditMu。只有在單筆 frontend_ready 成功寫入＋sync 之後
	// 才把 readyAckRecorded 設為 true；audit 不可用或寫入失敗時保持 false，讓生命
	// 週期仍允許時可重試；首筆成功之後的重複／並行呼叫回傳 idempotent success。
	readyAckMu       sync.Mutex
	readyAckRecorded bool

	// mu：sessionHosts registry ＋ codex dispatcher 索引的互斥。
	//
	// **規約（§3.4.3 之後升級成 liveness 前提）：mu 底下不得做任何會阻塞的工作**
	// ——不等 channel、不做 I/O、不呼叫 codex（既有慣例是「取 mu 讀出 conn → 放鎖 →
	// 才 Call」，見 forcedShutdown 與 InterruptTurn）。理由從「避免長臨界區」變成
	// 「否則 codex readLoop 會停住」：frame 歸屬判定（resolveWireFrameWSID）是在
	// codex.Conn 的 readLoop goroutine 上取這把鎖的，鎖一卡住就沒有任何 s2c frame
	// 進得來，整條連線的所有 session 一起停。
	//
	// **這條規約目前只有這段註解，沒有守門測試**（review 掃過所有臨界區確認現況合規）。
	mu sync.Mutex

	// codexSingle 持有的是 generation ownership 單位（Task 12／13，§3.4.2）：
	// 「app-server instance ＋ 該 generation 的 always-on 錄流」綁在一起，死亡
	// reaper／受控 replacement／shutdown 三條路徑才都拿得到那份 wire log 去
	// finalize。所有發布一律經 codex.RunOwnedHandshake（唯一會回傳 epoch、因此
	// 唯一掛得上 WatchGeneration 的入口），不再用 Single.Ensure。
	codexSingle  codex.Single[*codex.GenerationOwner]
	codexConn    *codex.Conn // wireCodexConn 記錄；interrupt 用（fake wire 測試同路徑）
	codexLoginID string

	// codexServerMu 序列化「建立或替換 codex app-server generation」的三條路徑
	// （ensureAppServer／RestartCodexServerRecorded／RecoverCodexRecording）。
	// Single.mu 本身只保護單次 replacement 交易，擋不住 ensureAppServer 的
	// check-then-act（兩個併發呼叫都看到「沒有 server」就會各起一個 process，
	// 其中一個隨即被另一個的 RunOwnedHandshake 收掉，白白多一次 spawn 與一份
	// 空 generation）。鎖序凍結為 codexServerMu → Single.mu，反向一律禁止；
	// onCodexGenerationFinalized（watcher callback）因此不得取這把鎖。
	codexServerMu sync.Mutex

	// codexServerFactory：測試注入的 app-server 工廠（nil = production 的
	// codex.StartAppServer）。fake wire 因此能走完整的 RunOwnedHandshake 編排
	// （finalize 舊 generation → 新 wire_log_id → start → attach → handshake →
	// 發布），不必真的 spawn codex CLI。
	codexServerFactory func() (codex.ProbeTarget, error)

	// ---- Codex connection-wide wire log（§3.4.6-7；Task 13）----
	//
	// wireMu 保護以下三個欄位。wireGen 是目前 generation 的錄流 handle（供
	// checkWireRecorder 輪詢 latch 住的寫入錯誤）；wireErr 是 App 層的 recorder
	// error latch——非 nil 即拒絕新 Codex session，只有「新 generation 的
	// recorder 掛載、handshake 與發布全部成功」才清除（§3.4.6），不因時間或重試
	// 次數自動解除。wireSeq 讓同一秒內的多次 replacement 也能拿到唯一 wire_log_id。
	wireMu  sync.Mutex
	wireGen *wirelog.Generation
	wireErr error
	wireSeq int
	wireRun string // 本次 app 執行的 wire_log_id run token（見 newWireGeneration）

	// wireSegments（§3.4.4）：session 級錄流證據——每個 WSID 一份有序的
	// []SegmentRef，讓同一 WSID 在 B1 受控 restart、server 意外死亡或 **app
	// 重啟**之後仍能跨 generation 延續（單一 wire_log_id 涵蓋不了）。
	//
	// 只在 openWireSegments（startup）寫一次，之後只讀；型別自帶鎖，故不受
	// wireMu 保護。nil 代表開檔失敗（已 fail loud，見 openWireSegments）——此時
	// 不記段，其餘功能不受影響。
	//
	// 刻意獨立成 wire-logs/segments.jsonl 而不寫進 session registry：registry 是
	// mutable current-state ＋ 受 uncertain latch 約束（latch 期間一律不寫），而
	// SegmentRef 是「這個 WSID 曾擁有這段 frame range」的只增事實，被 latch 擋掉
	// 就是永久的證據缺口。形狀與 internal/evidence／internal/gate 的 journal 同款。
	wireSegments *wirelog.SegmentSet

	// wireReqMu／wireReqWSID（§3.4.3 frame-level 歸屬）：帶 request id 的 frame 的
	// 歸屬，供**方向相反的**那筆 response frame 繼承。key 是 "<request 的方向>:<id
	// 原文>"——c2s 與 s2c 各自獨立配發 request id，同一數值在兩個方向是完全不同的
	// RPC 交換（FrameKey 要求含 direction 是同一個理由）。
	//
	// 為什麼 response 不能靠 identity 判定：response frame 只有 {id, result|error}，
	// params 裡的 threadId／turnId 都不在裡面。completed-before-response 尤其明顯——
	// turn/start 的 response 抵達時該 turn 早已 unbind，identity 查回去必然落空。
	//
	// 生命週期：每配一個新 generation 就整個清掉（newWireGeneration）——request id
	// 由 codex.Conn 從 1 起算，換 conn 就換一套編號；沒有回應的請求（逾時、連線死亡）
	// 的殘留登記也在此一併釋放。
	wireReqMu   sync.Mutex
	wireReqWSID map[string]string

	// ---- §3.4.3 歷史歸屬展開的背景 worker（owner 2026-08-18 契約，見 wire_frames.go）----
	//
	// wireJobMu 保護佇列／journal handle／worker 的三條 channel 與 busy 旗標。
	// wireJobSig 非 nil 即代表 worker 已啟動（懶啟動，見 ensureWireFrameWorker）。
	wireJobMu    sync.Mutex
	wireJobJ     *journal.Journal
	wireJobQueue []wireFrameJob
	wireJobBusy  bool
	wireJobSig   chan struct{}
	wireJobStop  chan struct{}
	wireJobExit  chan struct{}
	// wireJobDrain：shutdown 的 bounded drain 窗口（nil＝production 預設）。測試設
	// 0 即「不等」——收尾時間因此與待辦數量無關，斷言不必靠牆鐘。
	wireJobDrain *time.Duration

	// wireIdxCache：wire_log_id → 該代的歸屬（或讀不出來的原因）。契約第 3 條的
	// 「一個 app run 最多重建一次、多個 session 共用」就是這一格。
	wireIdxMu    sync.Mutex
	wireIdxCache map[string]wireGenAttr

	// hookWireIndexLoad：測試注入的 barrier／計數點。production 恆為 nil。這是
	// **唯一**真的碰磁碟取歷史歸屬的地方，因此也是「一個 app run 只讀一次」的計數點。
	hookWireIndexLoad func(wireLogID string)

	// wireOpenSegs：wire_log_id → 目前在該 generation 上開著 segment 的 host。
	// 在 wireMu 下讀寫。只服務一件事——判定「這一段期間有沒有別的 session 也在
	// 同一代上活著」，好在證據出口標明 range 非排他（見 closeWireSegment）。
	wireOpenSegs map[string]map[appcore.WSID]*sessionHost

	// hookWireStep：測試注入——受控復原／replacement 的步驟順序探針（§3.4.7 的
	// 順序是凍結契約）。production 恆為 nil。
	hookWireStep func(step string)

	// hookAfterCodexPublish：測試注入——RunOwnedHandshake 已返回、
	// replaceCodexGeneration 讀 Single.Current() 之前的 barrier。用來確定性地
	// 重現「新 server 在發布之後、被讀取之前就死亡」——那個窗口內 owner 自己的
	// watcher 會以 CompareAndTakeEpoch 搶先取走它，Current() 因此回 ok=false 而
	// RunOwnedHandshake 卻回 nil。production 恆為 nil。
	hookAfterCodexPublish func()

	// sessionHosts（M3b Phase 2，§3.3）：per-WSID 的單例 ownership registry。
	// Task 8 遷入 Claude 側（broker／sess／sessionID／pumpDone／lease／teardownFn），
	// Task 9 遷入 Codex 側（runner／track／lease／threadID）——App 上已無任何
	// per-session 單例欄位。存取一律經 session_host.go 的 hostFor／putHost／
	// dropHost／takeHost／snapshotHosts／hostsOf，在 a.mu 下操作。
	sessionHosts map[appcore.WSID]*sessionHost

	// ---- Codex dispatcher（M3b §3.3；Task 9）----
	//
	// Codex 與 Claude 的根本差異：所有 session **共用同一條 codex.Conn**，因此
	// 隔離不是靠獨立行程，而是靠「共用連線上的每個 frame 都要被歸屬到正確的
	// WSID」。原本的 currentRunner()（路由到「當前那個」）在多 session 下必然
	// 串線，已刪除。三個索引都在 a.mu 下讀寫，查找順序見 codexWSIDFor。
	codexTurnWSID   map[string]appcore.WSID // turnId → WSID（turn/started 綁、turn/completed 解）
	codexThreadWSID map[string]appcore.WSID // threadId → WSID（EnsureThread 成功即綁、teardown 解）

	// codexPendingStarts：thread/start｜resume 送出到 response 抵達之間的登記。
	// 這段窗口內 server 可能先送 thread/started 之類帶著「client 還不知道的
	// threadId」的通知，光靠 codexThreadWSID 無法歸屬（見 codexWSIDFor）。
	codexPendingStarts map[uint64]appcore.WSID
	codexPendingSeq    uint64

	// codexStartMu：序列化 EnsureThread 那一段 RPC，使同一時間至多一筆 pending
	// start。理由見 codexWSIDFor——pending 窗口內的通知只帶 threadId，沒有任何
	// 欄位能把它對應回某一筆 in-flight 的 thread/start，兩筆並行 pending start 就
	// 是「原理上無法歸屬」。與其在正常併發下 fail loud，寧可讓第二個 start 等前
	// 一個的 response（EnsureThread 自帶 30s ctx，等待有界）。
	codexStartMu sync.Mutex

	// sockIndexOwner：approval socket 槽位的 free-list（index → 佔用它的 host）。
	// 在 a.mu 下讀寫，存取一律經 reserveSockIndex／releaseSockIndex。與
	// sessionHosts 分開是刻意的——host 要等欄位填妥才 publish，光靠掃描
	// sessionHosts 無法讓併發的 startClaude 原子地佔住槽位。
	sockIndexOwner map[int]*sessionHost

	apprMu      sync.Mutex
	apprPending map[string]*pendingApproval
	// apprOrder：apprPending 的登記順序（§3.6.4：多筆待核可 FIFO promotion）——
	// map 迭代順序不保證，promotionOrder 靠這份 slice 回答「該先顯示哪一筆」。
	// 在 apprMu 下與 apprPending 同步增刪（見 registerApproval／unregisterApproval）。
	apprOrder []string

	// apprFrozen：per-WSID approval 凍結旗標（B5 spec §4.2(2)——freeze latch
	// 的 apprMu 鎖域側；monotonic set-once）。寫入唯一路徑＝
	// freezeImplementationSession（持 workflowMu 的 freeze 序列，經
	// manager.FreezeTurns 的 during 回呼在雙鎖同持下設定）。
	// resolveApproval 對 allow=true 檢查；allow=false 永遠合法。
	apprFrozen map[appcore.WSID]bool

	// shutdown gate（第四輪 review P1）：shutdown 先拒新 StartSession、等已取得
	// start ownership 的交易 accept／abort 完成，才 snapshot／teardown／Close／Take——
	// 堵住「Take() 之後 Ensure() 重新回填 server」的窗口。
	shutMu sync.Mutex
	// phase：app 的 lifecycle 狀態（見 appPhase）。**與 inflight 計數共用
	// shutMu**，所以「檢查 phase ＋ 登記交易」是原子的——binding 不可能在
	// startup 尚未完成或已被判定 blocked 的情況下擠進來（reviewer 2026-08-19 P1：
	// Wails 在 macOS 會並行執行 OnStartup 與 bindings，先前的 latch 是另一把鎖，
	// 於是 binding 通過閘門之後 startup 才發現衝突，寫入照樣落地）。
	phase    appPhase
	inflight sync.WaitGroup
	// startupRunning／startupDone：startup 自己的 lifecycle ownership。
	//
	// 為什麼 startup 也要被管（reviewer 2026-08-19 P1）：phase 擋得住**新的
	// binding**，擋不住 startup 自己——實測「startup 停在 startupEvidence 之前 →
	// shutdown 完整跑完並釋放 lease → 放行 startup → startup 繼續建立
	// evidence/evidence.jsonl」，寫入落在 lease 之外，核心不變量因此不成立。
	//
	// 處理原則與背景 worker 一致：shutdown bounded 等它停；等不到就**不釋放
	// lease**，讓 process 帶著鎖結束（見 shutdown 第 13 步）。
	startupRunning bool
	startupDone    chan struct{}
	// startupStarted：**曾經**取得過 startup ownership。永久旗標，不隨結束重設
	// ——ownership 只發一次（reviewer 2026-08-20）：先前只看「目前是否 running」，
	// 於是 begin → end → begin 的第二次呼叫仍然成立，會重新開啟並覆寫 writers、
	// Manager 與 channel。startup 是一次性的啟動序列，不是可重入的操作。
	startupStarted bool
	// startupDrain：shutdown 等 startup 收斂的窗口（nil＝production 預設）。
	// 測試設短值即可確定性地量到「等不到就保留 lease」那條路徑。
	startupDrain *time.Duration
	// stateBlocked：state 操作被永久擋下的原因（空字串＝沒有）。**與 phase 同一
	// 把鎖**（shutMu）：兩者分開設會有一段時間窗，phase 已 blocked 但原因還沒
	// 寫進去，使用者拿到的是泛用的「尚未完成啟動」而不是真正的原因
	// （reviewer 2026-08-19）。
	stateBlocked string

	// ---- replay index 的 runtime 重建排程（§3.5.7；rebuild_orchestrator.go）----
	//
	// rebuildMu 保護以下六個欄位。single-flight 由 rebuildRunning 保證：
	// replayindex.RuntimeRebuild 自己也會對重入回 ErrRebuildInProgress，但
	// 「不得疊呼叫」的責任在排程這一側——ErrRebuildNotConverged 的 backoff 重
	// 試若每次 degraded 通知都另起一條，會直接疊出多條互相回錯的重試鏈。
	rebuildMu      sync.Mutex
	rebuildRunning bool
	rebuildClosed  bool // cancelRebuild 已執行：排程入口自此關閉（見 scheduleRebuild）
	rebuildCancel  context.CancelFunc
	rebuildDone    chan struct{}   // 本輪重試迴圈結束時關閉（shutdown 的等待點）
	rebuildStarts  int             // RuntimeRebuild 實際被呼叫的次數（測試斷言用）
	rebuildDelays  []time.Duration // 每次未收斂之後實際等待的 backoff（同上）

	// rebuildBackoffBase：backoff 首段長度（0 = defaultRebuildBackoffBase）。
	// 測試注入小值，production 不設。
	rebuildBackoffBase time.Duration

	// hookStartupStep／hookRebuildEntered／hookRebuildResult：測試注入。
	// hookStartupStep 是 §3.2.4 凍結啟動順序的探針；hookRebuildEntered 落在
	// 每次 RuntimeRebuild 呼叫之前；hookRebuildResult 非 nil 時**取代**真正的
	// RuntimeRebuild（參數是本輪第幾次嘗試，1-based），用來驅動未收斂→backoff
	// →成功這條時序而不必真的把 audit 灌到不收斂。production 恆為 nil。
	hookStartupStep    func(step string)
	hookRebuildEntered func()
	hookRebuildResult  func(attempt int) error

	// hookStartupPublish：測試注入——startupAfterWriters **正在發布啟動資訊的
	// 中途**（tools dir 已寫入、node path 還沒），用來把 CLIInfo() 的併發呼叫確定
	// 性地擠進那個窗口，證明讀寫走同一套同步機制（見 App.startupMu）。刻意不放在
	// 兩次發布的臨界區內部：那樣只會做出一個必然死鎖的 barrier，量不到任何東西。
	// production 恆為 nil。
	hookStartupPublish func()

	emitUI                  func(name string, data any) // 測試注入；nil = wails runtime
	hookAfterProviderStart  func()                      // 測試注入：provider 啟動與 Accept 之間的 barrier
	hookDuringReset         func()                      // 測試注入：NewSession 的 teardown 完成與 restore reset 之間
	hookBeforeProviderStart func()                      // 測試注入：start ownership 取得後、provider 啟動前
	hookInServerTxn         func()                      // 測試注入：server 交易已登記、Ensure 未開始
	codexHostOverride       codexHost                   // 測試注入：fake wire 走 production StartSession 分支

	// 以下三個 hook 只服務 claude 自然收尾 reaper／forcedShutdown 的 ErrEndInProgress
	// benign 裁定（review P2：TestShutdownForcedWaitsForBoth flaky）——讓測試能
	// deterministic 驅動兩個時序分支，不靠 time.Sleep 猜。
	hookClaudeTeardownBarrier          func() // 測試注入：任一 claudeTeardown 真正執行的進入點（OnceValue 與 fresh 閉包皆經此）
	hookClaudeReaperBeforeEndFlow      func() // 測試注入：reaper 的 <-done 解除之後、呼叫 EndSessionFlow 之前
	hookForcedShutdownClaudeBeforeFlow func() // 測試注入：forcedShutdown 的 sess.Terminate() 之後、呼叫 EndSessionFlow 之前
	hookForcedShutdownClaudeBenign     func() // 測試注入：forcedShutdown 判定 ErrEndInProgress 為 benign、等待收斂之前

	// afterFn：claudeTeardown 的 appcore.CloseSequence 等待來源，nil = appcore.RealAfter
	// （production）。測試覆寫成受控 timer，讓 shutdown quiesce/kill 逾時測試不必依賴牆鐘
	// （Task 21；為 Task 24 bounded-window barrier 鋪路）。
	afterFn appcore.After

	// Gate 1（M2 Stage A：spec §3.5／§5.4）——spec.GitRepo ＋ gate.Service，
	// ensureGate() 惰性初始化，journal 落在 **a.stateDir** 的 gate.jsonl
	// （gitignored app state）。綁 stateDir 而不是 workspaceDir/.workbench 的理由、
	// 以及舊路徑殘留的處置，見 ensureGate 與 migrateLegacyState 的 doc。
	specRepo            *spec.GitRepo
	gateSvc             *gate.Service
	gateJournal         *gate.Journal
	gateOnce            sync.Once
	gateInitErr         error
	gitIdentityOverride func() (name, email string, err error) // 測試注入：略過真實 git config 查詢

	// Plan workspace（Task 12：spec §7 Stage B）——planRepo 為 PlanScope 版
	// spec.GitRepo（plan/ 樹的 Preview/Confirm 兩階段 commit）；planGit／
	// planLoader 供 gate2 policy 與 SubmitPlanForApproval 的 committed-context
	// 讀取（git show／lineage），皆在 ensureGate() 內與 specRepo 同步惰性初始化。
	planRepo   *spec.GitRepo
	planGit    appGitRunner
	planLoader appPlanLoader

	// SpecAssist（Task 11：Stage A §5.1）——per-provider 至多一個 active 隔離
	// one-shot。assistActive 在 assistMu 下管理獨佔性；每個 generation 的 cancel
	// 供 shutdown reclaim，once 保證 result／abort／timeout／shutdown 任一先觸發
	// 即收一次（清 active flag＋endTxn＋close done）。
	assistMu     sync.Mutex
	assistActive map[string]*assistGen
	// procRootCtx／procRootCancel：所有 assist 執行的**根 context**，由
	// shutdown 在第 1 步 cancel（見 reclaimAssists）。
	//
	// 為什麼需要它（reviewer 2026-08-20）：assist 的實作原本自己開一筆交易，而且
	// 刻意排在 assistActive 登記**之後**——因為 shutdown 的 reclaim 掃的是那個
	// registry，若交易先登記、gen 還看不見，reclaim 會掃到空集合、cancel 不到，
	// inflight.Wait 卻要等到 assistTimeout（約 3 分鐘的 stall）。
	//
	// 改成薄包裝之後，交易在 binding 進場時就登記了，那個順序前提不再成立。與其
	// 讓內外兩層交易競逐（外層取得之後 phase 可能翻成 shuttingDown，內層隨即以
	// 「shutting down」拒絕，操作做到一半才失敗），不如把 liveness 從 registry
	// 掃描改成 context 樹：shutdown 一 cancel 根 context，**不論登記到哪一步**，
	// 進行中的 assist 都會立刻收斂。registry 掃描退為補強。
	procRootCtx         context.Context
	procRootCancel      context.CancelFunc
	assistRunnerFactory func(provider string) (assist.Runner, error) // 測試注入：換 fake Runner
	hookAssistBeforeTxn func()                                       // 測試注入：gen 已入 assistActive、beginTxn 未開始
	// hookAssistGateRejected：測試注入——Assist 被 B4 確認閘拒絕時，在 return 之前以**本次
	// 呼叫自己的 context** 呼叫（specAssist 在拒絕分支的 inline cancel() 之前、planAssist 在既有
	// defer cancel() 之前）。測試在呼叫返回後檢查該 context 已被取消。production 恆為 nil。
	hookAssistGateRejected func(ctx context.Context)

	// PlanAssist provider capability preflight（M3a.1 Task 7：spec §3.4）——
	// key=binPath+"|"+完整 binary SHA-256 hex（不截斷）；只快取 OK 結果
	// （失敗每次重驗，binary 換回 pin 版即恢復）。binary 內容變更 → digest
	// 變 → miss 重驗。
	preflightMu    sync.Mutex
	preflightCache map[string]assist.PreflightResult

	// spec/ watcher（Task 12：spec §4 通知層）——遞迴監看納管樹，debounce 後
	// 觸發 Reconcile()。specWatchStop／specWatchDone 在 a.mu 下管理，供
	// shutdown 收斂：close(specWatchStop) 通知 goroutine 退出，goroutine defer
	// 呼叫 watcher.Close() 後才 close(specWatchDone)，shutdown 等 done 保證
	// watcher 真的關閉、goroutine 真的結束（不留 orphan）。
	specWatchStop chan struct{}
	specWatchDone chan struct{}

	// plan/ watcher（Task 12：watchSpecTree 模式鏡射，見其上方 doc——差異僅
	// 監看根換成 plan/、變更事件為 "plan:changed"）。獨立的 stop／done 欄位：
	// 兩個 watcher 各自獨立 goroutine，可同時運行、各自被 shutdown 收斂。
	planWatchStop chan struct{}
	planWatchDone chan struct{}

	// Evidence run（Task 20：M3a §4-5）——evidenceMu 保護 active run registry
	// （evidence_id → cancel func，供 shutdown reclaim，鏡射 assistActive）；
	// finalize（journal append）與 registry 移除在 RunEvidence 內同一臨界區
	// 完成，這是「恰一次 finalize」保證的落點。evidenceJournal／
	// evidenceCASDir／evidenceRegistryPath 於 startup 建立於受 ownership lease
	// 保護的 <stateDir>/evidence/ 下（journal＝evidence.jsonl，worktree registry＝
	// worktrees.jsonl，同時做一次 CleanupOrphans／CleanOrphanTemps）。
	evidenceMu           sync.Mutex
	evidenceActive       map[string]context.CancelFunc
	evidenceJournal      *evidence.Journal
	evidenceCASDir       string
	evidenceRegistryPath string

	// evidenceContextLoaderOverride：測試注入，換掉 RunEvidence 傳給
	// evidence.Run 的 evidence.ContextLoader（production 用 a.planLoader）。
	// 唯一用途是讓測試能在 LoadAt／LoadOracleAt（ulid mint 之前執行）安插一個
	// barrier，重現「beginTxn 成功到 evidenceActive 登記之間」的 TOCTOU
	// 窗（task-20 review M1）。
	evidenceContextLoaderOverride evidence.ContextLoader

	// Escalation（Task 24：spec §3.8／§3.10）——workflowMu 是跨 journal 編排的
	// 唯一互斥：GateDecide 的凍結順序（reconcile→validator→stale 修復解除→
	// blocker→append）、escalation 收件匣的全部寫入、evidence finalize 的自動
	// 來源接線、watcher 觸發的 Reconcile 全部序列化在它底下。
	//
	// lock ordering：workflowMu → gate journal（gate.Service 內部 mu）→
	// escalation journal（escalation.Service 內部 mu）。evidenceMu 與 workflowMu
	// 不巢狀——RunEvidence 的 finalize 臨界區（evidenceMu）先完整結束，才另取
	// workflowMu 做 §3.8 (5)(6)(7) 接線（見 wireEvidenceEscalation）。
	//
	// 重入規約：public EscalationCreate／EscalationAck／EscalationResolve／
	// EscalationList 先取 workflowMu；已持有 workflowMu 的路徑（GateDecide 編排、
	// reconcileLocked、wireEvidenceEscalation）只准呼叫 esc*Locked 內部變體，
	// 否則同一 mutex 重入即死鎖。
	workflowMu sync.Mutex
	escSvc     *escalation.Service
	escJournal *escalation.Journal
	escOnce    sync.Once
	escInitErr error
	gateReg    gate.Registry // ensureGate 建好的 policy registry（§3.8 (2) 的 pre-validation 用）

	decideBarrierHook    func() // 測試注入：GateDecide blocker 檢查後、CommitDecision 前
	onWorkflowMuAttempt  func() // 測試注入：public EscalationCreate 於 workflowMu.Lock() 前
	onWorkflowMuAcquired func() // 測試注入：public EscalationCreate 取得 workflowMu 後、寫入前

	// runEvidenceCASHook（M3a.1 T8，§3.3.2）：測試注入，RunEvidence
	// beginTxn 成功後、workflowMu.Lock 前觸發——刻意早於 Lock（而非沿
	// decideBarrierHook 落在鎖內的位置），讓 hook 本體可以呼叫 GateDecide 之
	// 類同樣要取 workflowMu 的操作來模擬「按下與讀取之間換版」而不致死鎖，
	// 見 RunEvidence 函式 doc。
	runEvidenceCASHook func()

	// D4: configurable resource admission controller (per-provider session cap,
	// idle parking, context/log volume bounds, evidence concurrency), plus
	// App-owned lifecycle monitor, usage sampler, and warning deduplication.
	admissionMu                  sync.Mutex
	admission                    *appcore.AdmissionController
	admissionSampler             func() appcore.UsageReading
	admissionMonitorStop         chan struct{}
	admissionMonitorDone         chan struct{}
	admissionLastWarnSig         string
	admissionLogWarned           map[appcore.WSID]bool
	admissionTerminalAfterExceed map[appcore.WSID]bool
	pendingParkCleanup           map[appcore.WSID][]*sessionHost
	admissionPrevCPU             time.Duration
	admissionPrevWall            time.Time
	hookAfterIdleParkCheck       func(w appcore.WSID)
	hookBeforeIdleParkSuspend    func(w appcore.WSID) error
	hookIdleParkTeardown         func(w appcore.WSID, h *sessionHost) error
	hookClaudeWaitExit           func(h *sessionHost, ex ports.Exit) ports.Exit
	hookClaudeRetryCleanup       func(h *sessionHost) bool

	// C1a/C1b: TaskRun domain service, separate append-only journal (<stateDir>/taskruns.jsonl),
	// Forge adapter configuration/hooks, and workflowMu-scoped Gate 3 verify context.
	taskRunSvc             *taskrun.Service
	taskRunJournal         *taskrun.Journal
	taskRunOnce            sync.Once
	taskRunInitErr         error
	taskRunStartupRepaired bool

	forgeOverride        forge.Forge
	forgeBaseURLOverride string
	forgeTokenOverride   string
	forgeRepoOverride    *forge.RepoID
	activeGate3Ctx       *gate3VerifyContext
}

// beginTxn：**唯一**的交易閘。所有會改動 durable state 的 Wails binding 都從這裡
// 進場，成功時呼叫端必須 defer endTxn()。
//
// 為什麼只有一個閘（reviewer 2026-08-20）：先前分成 beginTxn（只擋
// shuttingDown）與 beginTxn（擋非 ready），於是
//
//   - `NewApp().StartSession()` 在 startup 之前通過 beginTxn，接著因 Manager
//     尚未初始化而 panic；
//   - SendMessage／ResolveApproval 這類「不碰 gate 欄位、但會經 Manager 寫
//     events.jsonl 與 replay index」的操作根本沒有閘，收尾後仍寫得進去。
//
// 兩個閘就是兩套判準，而要守的不變量只有一個：**lease 之外不得有 durable
// 寫入**。所以收斂成一個，phase 判定也只有一份。
//
// 「檢查 lifecycle ＋ 登記 in-flight 交易」在同一個 shutMu 臨界區內完成：
//
//	(1) 交易登記 → shutdown 的 inflight.Wait() 會等這一筆做完才往下走。
//	(2) lifecycle → 只有 ready 放行。Wails 在 macOS 會**並行**執行 OnStartup 與
//	    bindings，用另一把鎖上的 latch 擋不住「binding 先過閘、startup 隨後才發現
//	    衝突」這個順序。
//
// **只掛在 exported binding 上**，內部呼叫走各自的 unexported 版本——巢狀的
// begin/end 雖然計數上安全，但 phase 可能在內外兩次之間翻成 shuttingDown，於是
// 操作做到一半才失敗，那是新造出來的失敗模式。
//
// 涵蓋範圍不靠手寫清單維護：見 app_binding_surface_test.go 的結構守門。
func (a *App) beginTxn() error {
	a.shutMu.Lock()
	defer a.shutMu.Unlock()
	switch a.phase {
	case phaseReady:
		a.inflight.Add(1)
		return nil
	case phaseBlocked:
		return errors.New(a.stateBlockedReasonLocked())
	case phaseShuttingDown:
		return errors.New("app shutting down")
	default:
		return errors.New("app 尚未完成啟動：在啟動序列完成之前不受理任何會改動狀態的操作")
	}
}

func (a *App) endTxn() { a.inflight.Done() }

// knownProviders：可建立／可還原 session 的 provider 白名單（同 CreateSession
// 的 guard）。與 legacyProviders 語意不同——後者是「legacy 遷移的來源」，只在
// restore.json 轉接時走訪。per-provider 限額檢查一律走這份，未來加第三個
// provider 時只改這裡即可；若讓兩份清單各自硬編，新 provider 的超限檢查會
// 靜默漏掉、然後在 Pass 2 撞 ErrSessionLimit 造成半還原。
var knownProviders = []string{"claude", "codex"}

func knownProvider(p string) bool { return slices.Contains(knownProviders, p) }

// emit：UI 事件唯一出口（wails EventsEmit 的可注入包裝）。
func (a *App) emit(name string, data any) {
	if a.emitUI != nil {
		a.emitUI(name, data)
		return
	}
	runtime.EventsEmit(a.ctx, name, data)
}

// NewApp creates a new App application struct
func NewApp() *App {
	a := &App{
		apprPending:        map[string]*pendingApproval{},
		apprFrozen:         map[appcore.WSID]bool{},
		assistActive:       map[string]*assistGen{},
		preflightCache:     map[string]assist.PreflightResult{},
		evidenceActive:     map[string]context.CancelFunc{},
		admissionLogWarned: map[appcore.WSID]bool{},
	}
	a.admission = appcore.NewAdmissionController(a.withDefaultAdmissionHooks(appcore.DefaultAdmissionConfig()))
	return a
}

// ---- helpers ----

// resolveWorkspace：env WORKBENCH_WORKSPACE → 可寫的 cwd（Finder 啟動時 cwd 是 "/"，
// 不可寫）→ home。第一個能建出 `.workbench` 的候選勝出。
//
// **只建那個空目錄，不建 recordings/ 與 probe/**（reviewer 2026-08-19 P1）：這個
// 函式跑在取得 ownership lease **之前**（acquireStateLease 要先知道鎖要綁在哪
// 裡），所以它建出來的每一個東西都是「取鎖前的 state mutation」。空的 state
// directory 是唯一允許的例外（見 acquireStateLease）；recordings/ 與 probe/ 是
// session 狀態的落點，改由 openStateWriters 在**出示 lease 之後**建立。
//
// 可寫性的候選判準因此從「建得出 recordings」變成「建得出 .workbench」——同樣
// 是一次真的 MkdirAll，擋得住唯讀候選，但不留下多餘的目錄。
func resolveWorkspace() workspaceResolution {
	return resolveWorkspaceWith(productionWorkspaceEnv())
}

// workspaceEnv：resolveWorkspace 的環境輸入 seam（B4 spec §5.1）。production 用
// productionWorkspaceEnv() 的真實實作；測試注入隔離目錄與故障，不碰真實的家目錄、
// 也不依賴 chmod。Stat 必須回傳 os.Stat 的真實 FileInfo（os.SameFile 只認得真實
// 檔案系統的 FileInfo，自製假物件只會回 false）。
type workspaceEnv struct {
	Getenv    func(key string) string
	Getwd     func() (string, error)
	HomeDir   func() (string, error)
	TempDir   func() string
	Normalize func(dir string) (string, error)
	MkdirAll  func(path string, perm os.FileMode) error
	Stat      func(path string) (os.FileInfo, error)
}

func productionWorkspaceEnv() workspaceEnv {
	return workspaceEnv{
		Getenv: os.Getenv, Getwd: os.Getwd, HomeDir: os.UserHomeDir, TempDir: os.TempDir,
		Normalize: claude.NormalizeCWD, MkdirAll: os.MkdirAll, Stat: os.Stat,
	}
}

// resolveWorkspaceWith：resolveWorkspace 的本體。候選順序、判準與回傳的 workspace／
// state／source／err 與 B4 之前逐字相同（成功候選不回傳先前候選的錯誤；tmp fallback
// 的 workspace 仍是 TempDir 本身），新增的只有 provenance——而且 provenance 的判定只做
// Stat，不新增任何寫入。
func resolveWorkspaceWith(e workspaceEnv) workspaceResolution {
	type cand struct{ dir, src string }
	var cands []cand
	var prov workspaceProvenance
	if d := e.Getenv("WORKBENCH_WORKSPACE"); d != "" {
		prov.EnvSet = true
		cands = append(cands, cand{d, "env"})
	}
	if cwd, cerr := e.Getwd(); cerr == nil && cwd != "/" {
		cands = append(cands, cand{cwd, "cwd"})
	}
	if home, herr := e.HomeDir(); herr == nil {
		cands = append(cands, cand{home, "home"})
	}
	var lastErr error
	for _, c := range cands {
		n, nerr := e.Normalize(c.dir)
		if nerr != nil {
			lastErr = nerr
			prov.noteRejected(c.src, envRejectNormalizeFailed)
			continue
		}
		st := filepath.Join(n, ".workbench")
		if merr := e.MkdirAll(st, 0o755); merr != nil {
			lastErr = merr
			prov.noteRejected(c.src, envRejectMkdirFailed)
			continue
		}
		prov.IsHome, prov.HomeIdentityKnown = workspaceIsHome(e, n)
		return workspaceResolution{Workspace: n, State: st, Source: c.src, Provenance: prov}
	}
	tmp := e.TempDir()
	st := filepath.Join(tmp, "sdlc-workbench", ".workbench")
	prov.IsHome, prov.HomeIdentityKnown = workspaceIsHome(e, tmp)
	if merr := e.MkdirAll(st, 0o755); merr != nil {
		return workspaceResolution{Workspace: tmp, State: st, Source: "tmp",
			Err: errors.Join(lastErr, merr), Provenance: prov}
	}
	return workspaceResolution{Workspace: tmp, State: st, Source: "tmp", Err: lastErr, Provenance: prov}
}

// workspaceIsHome：實際 workspace 是否就是家目錄（B4 spec §5.1）。對家目錄與 workspace
// 各做一次 Stat（會跟隨 symlink），再用 os.SameFile 比目錄身分——不比路徑字串，所以家目錄
// 底下的子目錄不會因為字串前綴相同被誤判。任何一步失敗都回 known=false（R1 (d)）。
func workspaceIsHome(e workspaceEnv, workspace string) (isHome, known bool) {
	home, herr := e.HomeDir()
	if herr != nil || home == "" {
		return false, false
	}
	homeInfo, serr := e.Stat(home)
	if serr != nil {
		return false, false
	}
	wsInfo, serr := e.Stat(workspace)
	if serr != nil {
		return false, false
	}
	return os.SameFile(homeInfo, wsInfo), true
}

// stateSubdirs：session 狀態的目錄骨架。**必須在出示 lease 之後才建立**——
// 見 resolveWorkspace 的 doc。
//
//	recordings/ → 錄流檔（recorder.New 的落點）
//	probe/      → A2/A3 探針落點
var stateSubdirs = []string{"recordings", "probe"}

// resolveToolsDir：env WORKBENCH_TOOLS_DIR → bundle Resources/tools → repo tools/（dev fallback）。
func resolveToolsDir(workspace string) (string, string) {
	if d := os.Getenv("WORKBENCH_TOOLS_DIR"); d != "" {
		return d, "env"
	}
	if exe, err := os.Executable(); err == nil {
		bundle := filepath.Join(filepath.Dir(exe), "..", "Resources", "tools")
		if st, err := os.Stat(bundle); err == nil && st.IsDir() {
			return bundle, "bundle"
		}
	}
	return filepath.Join(workspace, "tools"), "dev-repo"
}

func (a *App) claudeCLIPath() string { return claudeCLIPathIn(a.toolsDir()) }

func (a *App) codexCLIPath() string { return codexCLIPathIn(a.toolsDir()) }

// *CLIPathIn：從一份**已經複製出來的** tools dir 組路徑（見 App.startupMu 的
// 規約：exec 一律在鎖外，用同一份快照）。
func claudeCLIPathIn(toolsDir string) string {
	return filepath.Join(toolsDir, "claude-cli", "node_modules", ".bin", "claude")
}

func codexCLIPathIn(toolsDir string) string {
	return filepath.Join(toolsDir, "codex-cli", "node_modules", ".bin", "codex")
}

// resolveNodePath：GUI app（Finder 啟動）不繼承 shell PATH，node 常在
// /usr/local/bin 或 /opt/homebrew/bin。codex CLI 是 node script（claude 為
// native binary），找不到 node 時 Codex 線必掛。
func resolveNodePath() string {
	if p, err := exec.LookPath("node"); err == nil {
		return p
	}
	for _, c := range []string{"/usr/local/bin/node", "/opt/homebrew/bin/node"} {
		if st, err := os.Stat(c); err == nil && !st.IsDir() {
			return c
		}
	}
	return ""
}

// childEnv：把 node 所在目錄前置到子程序 PATH（duplicate PATH 以後者為準）。
func (a *App) childEnv() []string { return childEnvFor(a.nodePathValue()) }

func childEnvFor(nodePath string) []string {
	if nodePath == "" {
		return nil
	}
	return []string{"PATH=" + filepath.Dir(nodePath) + ":" + os.Getenv("PATH")}
}

func (a *App) nodeVersion() string { return nodeVersionOf(a.nodePathValue()) }

// nodeVersionOf：`node --version`。**參數是路徑而不是 *App**——這個函式會 exec 一
// 個外部行程，不得在持有 startupMu 的情況下呼叫（見欄位 doc）。
func nodeVersionOf(nodePath string) string {
	if nodePath == "" {
		return "missing (not on app PATH; codex CLI needs node)"
	}
	out, err := exec.Command(nodePath, "--version").Output()
	if err != nil {
		return "error: " + err.Error()
	}
	return strings.TrimSpace(string(out))
}

func (a *App) cliVersion(provider string) string {
	return cliVersionFrom(a.startupSnapshot(), provider)
}

// cliVersionFrom：同 nodeVersionOf——先拿快照、放鎖之後才 exec。
func cliVersionFrom(si startupInfo, provider string) string {
	bin := claudeCLIPathIn(si.toolsDir)
	if provider == "codex" {
		bin = codexCLIPathIn(si.toolsDir)
	}
	cmd := exec.Command(bin, "--version")
	cmd.Env = append(os.Environ(), childEnvFor(si.nodePath)...) // codex CLI 是 node script
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// auditLifecycle：見 App.auditState 的 doc。
type auditLifecycle int

const (
	auditUnavailable auditLifecycle = iota // 尚未取得 lease／啟動被拒；或收尾已把 writer 收掉
	auditReady                             // lease 在手且 writer 已開
)

// 刻意只有兩態（owner 2026-08-19）。曾經有第三個 auditClosed，但它與
// auditUnavailable 的**行為完全相同**——兩者都讓 audit() 靜默丟棄，沒有任何分流
// 讀得出差別。同名不同義的狀態只是把「湊完整」寫成程式碼。真正需要被分辨的是
// session registry 那一側：關閉之後 Bind() 從寫磁碟改成回 ErrRegistryClosed，
// 兩種狀態各自有可觀察的正式行為（見 claude.Registry.Close）。
//
// 這裡的取捨是：稽核在 lease 釋放前後都不該再寫，丟棄本來就是對的；registry 的
// 遲到寫入則必須被呼叫端看見。

// closeSessionRegistry：shutdown 總序的「關 registry」那一步——排在確認背景工作
// 已結束之後、關 audit writer 之前（見 shutdown 第 13 步）。
//
// Close 與 Bind 共用 registry 內部同一把 mutex，所以它回來時「正在寫 sessions.json
// 的那一筆」必然已經落盤，之後任何遲到的 pump callback 只會拿到 ErrRegistryClosed。
// a.registry 刻意**不設 nil**：設 nil 會讓遲到的呼叫端走到「registry 不存在」那條
// 早退路徑，錯誤就靜默了，而我們要的正好相反。
func (a *App) closeSessionRegistry() {
	if a.registry == nil {
		return
	}
	if err := a.registry.Close(); err != nil {
		a.audit("session_registry_close_error", map[string]any{"error": err.Error()})
	}
}

// closeAuditWriter：shutdown 總序倒數第二步（contract §5 第 4 步）。**只有在確定
// 沒有殘留 writer goroutine 時才會被呼叫**——見 shutdown 第 13 步。
//
// 回到 auditUnavailable：此後的 audit() 丟棄是正確行為，不能報成不變量破壞
// （lease 即將釋放，本來就不該再有稽核寫入）。
func (a *App) closeAuditWriter() {
	a.auditMu.Lock()
	defer a.auditMu.Unlock()
	if a.auditF == nil {
		return
	}
	if err := a.auditF.Close(); err != nil {
		fmt.Fprintln(os.Stderr, "sdlc-workbench: 關閉稽核寫入器失敗："+err.Error())
	}
	a.auditF = nil
	a.auditChain = nil
	a.auditState = auditUnavailable
}

// noteAuditInvariantBrokenLocked：ready 之後卻沒有 writer——這不是「沒開 audit」
// 而是不變量破壞，必須讓人看得到。稽核本身寫不出去，所以出口只能是 stderr 與
// 啟動橫幅；兩者都用，因為 UI 此刻可能已經關了。
//
// 橫幅走 appendStartup(msg, true)：與 repo 其他 blocker 一致，**既有訊息不會把它
// 吃掉**（owner 2026-08-19：先前直接賦值 startupErr 的寫法在已有任何啟動警告時
// 會讓這則整段消失，可觀察出口只剩桌面使用者看不到的 stderr）。
//
// once 是必要的 production 行為而不是測試便利：auditWriter 是 CLI stderr 的
// io.Writer，破掉之後每一行輸出都會走到這裡，不去重會把橫幅灌爆。
//
// 呼叫端必須持有 auditMu。
func (a *App) noteAuditInvariantBrokenLocked(kind string) {
	if a.auditBrokenNoted {
		return
	}
	a.auditBrokenNoted = true
	msg := "稽核寫入器在 ready 之後消失（kind=" + kind + "）：這是不變量破壞，" +
		"本次執行之後的稽核事件都不會被記錄"
	fmt.Fprintln(os.Stderr, "sdlc-workbench: "+msg)
	a.appendStartup(msg, true)
}

func (a *App) ensureAuditChainLocked() error {
	if a.auditChain != nil {
		return nil
	}
	cw, _, err := audit.ResumeChainFromFile(a.auditF.Name())
	if err != nil {
		return err
	}
	a.auditChain = cw
	return nil
}

func (a *App) audit(kind string, v any) {
	if h := a.hookAudit; h != nil {
		h(kind) // 測試注入：在**呼叫端的 goroutine 上**同步執行，用來證明某筆稽核是同步寫的
	}
	a.auditMu.Lock()
	defer a.auditMu.Unlock()
	if a.auditF == nil {
		// unavailable：沒有 lease 就不該寫 state audit（拒絕原因由 startupErr／
		// stderr／UI 呈現）；shutdown 收掉 writer 之後回到同一個狀態，兩者丟棄都
		// 是正確行為。
		// ready：writer 不該不見——fail loud（owner 2026-08-18）。
		if a.auditState == auditReady {
			a.noteAuditInvariantBrokenLocked(kind)
		}
		return
	}
	if err := a.ensureAuditChainLocked(); err != nil {
		a.noteAuditInvariantBrokenLocked(kind)
		return
	}
	if _, err := a.auditChain.AppendEventAt(a.auditF, time.Now().UTC(), kind, v); err != nil {
		a.noteAuditInvariantBrokenLocked(kind)
		return
	}
}

func writeAuditLineTx(f *os.File, line []byte, writeFn func(*os.File, []byte) error, syncFn func(*os.File) error) (int, error) {
	info, err := f.Stat()
	if err != nil {
		return 0, fmt.Errorf("audit stat: %w", err)
	}
	origSize := info.Size()

	if writeFn != nil {
		err = writeFn(f, line)
	} else {
		var n int
		n, err = f.Write(line)
		if err == nil && n != len(line) {
			err = io.ErrShortWrite
		}
	}
	if err == nil && syncFn != nil {
		err = syncFn(f)
	}
	if err != nil {
		var rollbackErrs []error
		if terr := f.Truncate(origSize); terr != nil {
			rollbackErrs = append(rollbackErrs, fmt.Errorf("audit truncate rollback: %w", terr))
		}
		if _, serr := f.Seek(origSize, io.SeekStart); serr != nil {
			rollbackErrs = append(rollbackErrs, fmt.Errorf("audit seek rollback: %w", serr))
		}
		if len(rollbackErrs) > 0 {
			return 0, errors.Join(append([]error{err}, rollbackErrs...)...)
		}
		return 0, err
	}
	return len(line), nil
}

// auditSyncTxWriter：將 auditChain 產生的單筆 framed JSONL 行以「Stat → Write →
// Sync → 失敗時 Truncate+Seek 回滾」寫入 a.auditF。只有在 Write 與 Sync 皆成功並
// 回傳 len(line) 時，ChainWriter.AppendJSON 才會推進 seq 與 lastHash；任何失敗都會
// 回滾檔案並保持 chain state 不變（D2a × B3b-ready 回歸防護）。
type auditSyncTxWriter struct{ a *App }

func (w auditSyncTxWriter) Write(line []byte) (int, error) {
	syncFn := w.a.hookAuditErrSync
	if syncFn == nil {
		syncFn = func(f *os.File) error { return f.Sync() }
	}
	return writeAuditLineTx(w.a.auditF, line, w.a.hookAuditErrWrite, syncFn)
}

type auditWriterTx struct{ a *App }

func (w auditWriterTx) Write(line []byte) (int, error) {
	var writeFn func(*os.File, []byte) error
	if h := w.a.hookAuditWriterWrite; h != nil {
		writeFn = func(f *os.File, p []byte) error {
			n, err := h(f, p)
			if err == nil && n != len(p) {
				return io.ErrShortWrite
			}
			return err
		}
	}
	return writeAuditLineTx(w.a.auditF, line, writeFn, nil)
}

// auditErr：回傳錯誤的稽核寫入入口（供 B3b-ready 的 frontend_ready 使用）。
// 與 audit() 共用 auditMu／auditState 契約，但寫入／sync 失敗或 writer 不可用時
// 明確回傳 error（不靜默丟棄），並在寫入或 Sync 失敗時將檔案截斷並 seek 回原長度且
// 不推進 auditChain 狀態，確保失敗不留下多餘或破損行，呼叫端據此決定是否推進 exactly-once 狀態。
func (a *App) auditErr(kind string, v any) error {
	if h := a.hookAudit; h != nil {
		h(kind)
	}
	a.auditMu.Lock()
	defer a.auditMu.Unlock()
	if a.auditState != auditReady || a.auditF == nil {
		if a.auditState == auditReady {
			a.noteAuditInvariantBrokenLocked(kind)
		}
		return errors.New("audit writer unavailable")
	}
	if err := a.ensureAuditChainLocked(); err != nil {
		return err
	}
	_, err := a.auditChain.AppendEventAt(auditSyncTxWriter{a: a}, time.Now().UTC(), kind, v)
	return err
}

type auditWriter struct{ a *App }

func (w auditWriter) Write(p []byte) (int, error) {
	w.a.auditMu.Lock()
	defer w.a.auditMu.Unlock()
	if w.a.auditF == nil {
		// 與 audit() 同一條判準：unavailable 丟棄是對的，ready 之後不見是不變量破壞。
		if w.a.auditState == auditReady {
			w.a.noteAuditInvariantBrokenLocked("cli-stream")
		}
		return len(p), nil
	}
	if err := w.a.ensureAuditChainLocked(); err != nil {
		w.a.noteAuditInvariantBrokenLocked("cli-stream")
		return 0, err
	}
	tx := auditWriterTx{a: w.a}
	for _, rawLine := range bytes.Split(p, []byte("\n")) {
		trimmed := bytes.TrimSpace(rawLine)
		if len(trimmed) == 0 {
			continue
		}
		// 僅在輸入本身非合法且無保留欄位的 JSON object 時才走 cli-stream 包裝；
		// 驗證通過後的寫入若發生任何底層 I/O 錯誤（含 partial write），不得進入
		// fallback，必須立即通報不變量破損並回傳錯誤。
		if audit.ValidateJSONPayload(trimmed) == nil {
			if _, err := w.a.auditChain.AppendJSON(tx, trimmed); err != nil {
				w.a.noteAuditInvariantBrokenLocked("cli-stream")
				return 0, err
			}
			continue
		}
		if _, err := w.a.auditChain.AppendEventAt(tx, time.Now().UTC(), "cli-stream", map[string]any{"raw": string(trimmed)}); err != nil {
			w.a.noteAuditInvariantBrokenLocked("cli-stream")
			return 0, err
		}
	}
	return len(p), nil
}

func (a *App) auditWriterFor() auditWriter { return auditWriter{a} }

func clientInfo() codex.ClientInfo {
	return codex.ClientInfo{Name: "sdlc-workbench", Version: "0.0.1"}
}

// CLIInfo 回報 CLI 解析路徑與版本（隔離 smoke 的證據面）。
//
// 這是 Wails binding：跑在 UI 的 goroutine 上，與 startup 發布這些欄位的那一刻
// 併發（owner 2026-08-19 判定為正式執行時可達的資料競爭）。所以**先取一份快照**
// ——五個欄位一次複製完、放掉 startupMu，之後的 CLI/node 版本探測都用快照裡的
// 路徑去 exec，不把跨行程呼叫留在臨界區內。
func (a *App) CLIInfo() map[string]string {
	si := a.startupSnapshot()
	return map[string]string{
		"toolsDir": si.toolsDir, "toolsSource": si.toolsSource,
		"claudeVersion": cliVersionFrom(si, "claude"), "codexVersion": cliVersionFrom(si, "codex"),
		"node": nodeVersionOf(si.nodePath), "workspace": si.workspace,
		"workspaceSource": si.workspaceSr, "startupError": si.startupErr,
		"ready": strconv.FormatBool(si.ready),
	}
}

// ReadyAck：B3b-ready 的前端就緒確認 binding。刻意**不**列入 startupSafeBindings：
// 必須經過 beginTxn 交易閘，只在 phaseReady 且後端 startupSnapshot().ready 為 true
// 時寫入單筆 frontend_ready 稽核（review668）。
func (a *App) ReadyAck() error {
	if err := a.beginTxn(); err != nil {
		return err
	}
	defer a.endTxn()
	return a.readyAck()
}

func (a *App) readyAck() error {
	if a.phaseNow() != phaseReady {
		return errors.New("app not ready")
	}
	si := a.startupSnapshot()
	if !si.ready {
		return errors.New("startup snapshot not ready")
	}
	a.readyAckMu.Lock()
	defer a.readyAckMu.Unlock()
	if a.readyAckRecorded {
		return nil
	}
	if err := a.auditErr("frontend_ready", map[string]any{
		"workspace":        si.workspace,
		"workspace_source": si.workspaceSr,
		"startup_error":    si.startupErr,
		"tools_dir":        si.toolsDir,
		"tools_source":     si.toolsSource,
	}); err != nil {
		return err
	}
	a.readyAckRecorded = true
	return nil
}

// WorkspaceConfirmationStatus：B4 的唯讀 binding（spec §5.3）——回報實際 workspace、
// 來源、是否需要確認與是否已確認。Wails binding 的固定形狀；刻意**不**列入
// startupSafeBindings（只在 ready 之後可呼叫，啟動期間被 beginTxn 拒絕），也不寫 audit。
func (a *App) WorkspaceConfirmationStatus() (WorkspaceConfirmationInfo, error) {
	if err := a.beginTxn(); err != nil {
		return WorkspaceConfirmationInfo{}, err
	}
	defer a.endTxn()
	return a.workspaceConfirmationStatus()
}

// ConfirmWorkspace：B4 的確認 binding（spec §5.3／R3）。expectedPath 必須是前端從
// WorkspaceConfirmationStatus 拿到的 workspace 原始字串；後端只接受完全相同的字串，
// 不接受縮短、`~` 改寫或 canonical 別名。Wails binding 的固定形狀。
func (a *App) ConfirmWorkspace(expectedPath string) error {
	if err := a.beginTxn(); err != nil {
		return err
	}
	defer a.endTxn()
	return a.confirmWorkspace(expectedPath)
}
