package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/slam0504/sdlc-workbench/internal/appcore"
	"github.com/slam0504/sdlc-workbench/internal/codex"
	"github.com/slam0504/sdlc-workbench/internal/contract"
	"github.com/slam0504/sdlc-workbench/internal/wsregistry"
)

// ---- workspace session 建立交易（M3b §3.1）----

// sessionRegistry：wsregistry.Store 的 App 側視角（*wsregistry.Store 直接滿足）。
// 抽成介面只為一個目的——建立交易的補償路徑必須能被測試逐條驅動，而 persist
// 失敗無法在真實 Store 上穩定重現。
type sessionRegistry interface {
	Put(e wsregistry.Entry) error
	DeleteUncommitted(wsid string) error
	Remove(wsid, reason string) error
	Get(wsid string) (wsregistry.Entry, bool)
	Live() []wsregistry.Entry
	Sync() error
	// per-WSID durable metadata writer（M3b spec §3.2.1 白名單的 resume
	// identity／task label／view boundary 三項）
	CommitResume(wsid, resumeSessionID, taskLabel string) error
	SetResume(wsid, resumeSessionID string) error
	ResetView(wsid, viewStartEventID string) error
	// ClearLegacyTranscript：§6a 窄寫入——只清 LegacyTranscript 旗標，不動
	// 其他欄位；冪等（flag 已 false 不落盤）。
	ClearLegacyTranscript(wsid string) error
	// pane pins／focused pane（§3.2.1 白名單的最後兩項，見 PaneLayout／SetPaneLayout）
	SetLayout(l wsregistry.Layout) error
	Layout() wsregistry.Layout
	// Uncertain：registry 的上一次 commit 結果是否不確定（見 registryUncertain）。
	Uncertain() bool
}

var _ sessionRegistry = (*wsregistry.Store)(nil)

// errCreateDegraded：該 provider 的建立路徑已進入 degraded latch。刻意沒有
// in-process 解除路徑——見 setCreateDegraded。
var errCreateDegraded = errors.New("app: session create degraded（需重啟 app 復原）")

// errNoSessionRegistry：registry 尚未載入就呼叫 CreateSession。理論上不會發生
// （啟動流程先載入 registry 才開放 UI），但 nil 介面直接呼叫會 panic 在
// ReserveSession 之後、名額已被佔走的位置——fail loud 早退比 panic 洩名額好。
var errNoSessionRegistry = errors.New("app: session registry not loaded")

// errRegistryUncertain：registry 的上一次寫入 commit 結果不確定
// （wsregistry.ErrRegistryUncertain：檔案已 rename、parent directory sync 失敗）。
//
// 與另外兩個 latch 的語意差異見 wsregistry.ErrRegistryUncertain 的 doc。這裡只
// 補 app 側的處置：**拒絕範圍是 mutation ＋ 會建立／銷毀 durable session 身分的
// lifecycle，讀取一律放行**。
//
// 為什麼讀取放行：uncertain 的是「上一次寫入有沒有 durable」，不是「記憶體內容
// 有沒有被破壞」。已載入的記憶體資料仍然是這個 process 一路看下來的狀態，擋掉
// 讀取只會讓 UI 在最需要說明現況的時候變成空白，使用者連「發生了什麼」都看不到。
//
// 為什麼 mutation／lifecycle 拒絕：這些操作的正確性建立在「registry 寫得進去」
// 之上——建立一個寫不進去的 session、移除一個 tombstone 可能沒落盤的 session、
// 或起一個續聊身分無法被記下來的對話，都會在重啟後變成使用者分辨不出來的錯誤
// 狀態（ghost session／復活的已移除 session／接回舊對話）。
//
// 單向，沒有 in-process 解除路徑：重啟時 Open 讀磁碟上實際的內容，那就是復原
// 路徑（新的 Store 不帶 latch）。
var errRegistryUncertain = fmt.Errorf(
	"app: session registry 上一次寫入的結果不確定，建立／移除／開始對話／開新對話已停用；請重啟 app（重啟後 registry 以磁碟上的 workspace-sessions.json 為準重新載入）：%w",
	wsregistry.ErrRegistryUncertain)

// registryUncertain：registry 是否已進入 uncertain latch。registry 未接線時回
// false——那是 errNoSessionRegistry 的範圍，兩個錯誤要能分辨。
func (a *App) registryUncertain() bool {
	return a.wsReg != nil && a.wsReg.Uncertain()
}

// noteRegistryUncertainErr：**任一** registry 寫入回 ErrRegistryUncertain 時的
// 統一稽核，原樣回傳 err 讓呼叫端直接 `return`／繼續既有錯誤處置。
//
// rev2 review I2：這個標籤原本只掛在 noteRegistryWriteResult（per-WSID writer）
// 上，但 latch 可能由**任何**寫入首次設下——CreateSession 的 Put、NewSession 的
// ResetView、RemoveSession 的 Remove、啟動期 backfill、shutdown 的 Sync。
// 少了那些呼叫點，post-mortem 讀 audit 時答不出「latch 是何時、被哪一次寫入
// 設下的」，只看得到之後一連串被拒絕的操作。
//
// 只記錄、不改變控制流：latch 之後的處置各入口不同（早退／回錯／跳過），
// 集中在這裡反而會把那些差異抹平。
func (a *App) noteRegistryUncertainErr(op, wsid string, err error) error {
	if errors.Is(err, wsregistry.ErrRegistryUncertain) {
		a.audit("session_registry_uncertain", map[string]any{
			"op": op, "wsid": wsid, "error": err.Error()})
	}
	return err
}

// createDegraded：該 provider 是否已進入 create-degraded latch。
func (a *App) createDegraded(p contract.Provider) bool {
	a.createDegradedMu.Lock()
	defer a.createDegradedMu.Unlock()
	return a.createDegradedSet[p]
}

// setCreateDegraded：把 provider 標成 create-degraded（單向；只有 app restart
// 能解除）。觸發點只有一個——CommitCreate 失敗且 registry 回滾也失敗：此時
// Manager 側的 slot 是否該存在、registry 磁碟上那筆 entry 是否該留，兩邊都
// 已無法互相證明。AbortCreate 會讓記憶體退回名額但磁碟仍有 entry（重啟即
// 復活成 ghost session）；逕自當成建立成功則 Manager 側沒有可信狀態可據。
// 保留名額 ＋ latch 是唯一能收斂的選擇：重啟後 registry 是權威，那筆 entry
// 會被還原成 dormant，名額自然歸位。
func (a *App) setCreateDegraded(p contract.Provider) {
	a.createDegradedMu.Lock()
	defer a.createDegradedMu.Unlock()
	if a.createDegradedSet == nil {
		a.createDegradedSet = map[contract.Provider]bool{}
	}
	a.createDegradedSet[p] = true
}

// commitCreate：manager.CommitCreate 的可注入包裝（見 hookForceCommitCreateError）。
func (a *App) commitCreate(tok appcore.CreateToken) error {
	if err := a.hookForceCommitCreateError; err != nil {
		return err
	}
	return a.manager.CommitCreate(tok)
}

// crToken：Remove × New 共用的 provider-scoped ownership token（見 crTokens
// 欄位 doc 的鎖序凍結）。惰性建立，crTokenMu 只保護 map 本身、不是要序列化的
// 那把鎖。
func (a *App) crToken(p contract.Provider) *sync.Mutex {
	a.crTokenMu.Lock()
	defer a.crTokenMu.Unlock()
	if a.crTokens == nil {
		a.crTokens = map[contract.Provider]*sync.Mutex{}
	}
	tok, ok := a.crTokens[p]
	if !ok {
		tok = &sync.Mutex{}
		a.crTokens[p] = tok
	}
	return tok
}

// removeTokenHeldForTest：測試專用（見 removeTokenHeld 欄位 doc）。
func (a *App) removeTokenHeldForTest() bool { return a.removeTokenHeld.Load() }

// CreateSession：Wails binding 的固定形狀——開交易 → defer 收尾 → 呼叫實作。
// 形狀由 app_binding_surface_test.go 逐項驗證；不得在此插入任何其他敘述
// （含參數驗證與 provider 分支），那會讓一部分分支落在交易之外。
func (a *App) CreateSession(provider, taskLabel string) (string, error) {
	if err := a.beginTxn(); err != nil {
		return "", err
	}
	defer a.endTxn()
	return a.createSession(provider, taskLabel)
}

// CreateSession 建立一個新的 workspace session，回傳其 WSID（純新增 binding；
// 既有 provider-keyed 的 StartSession／SendMessage／EndSession 不受影響）。
//
// 編排順序凍結（§3.1）：beginTxn → ReserveSession → wsReg.Put ＋ atomic
// persist → CommitCreate → endTxn。registry 先於 CommitCreate 落盤，因為
// 「磁碟有、記憶體無」可以在重啟時由 registry 權威還原成 dormant，反之
// 「記憶體有、磁碟無」重啟即整個 session 消失。
//
// 三條失敗路徑：
//  1. Put 失敗：AbortCreate 退回名額，errors.Join 回報。
//  2. CommitCreate 失敗、DeleteUncommitted 成功：AbortCreate 退回名額。回滾用
//     DeleteUncommitted 而非 Remove——建立失敗不該在 registry 留 tombstone，
//     那是「使用者明確移除」的語意。
//  3. CommitCreate 失敗、DeleteUncommitted 也失敗：**不** AbortCreate、保留
//     名額、該 provider 進 create-degraded latch（見 setCreateDegraded）。
func (a *App) createSession(provider, taskLabel string) (string, error) {
	return a.createSessionImpl(provider, taskLabel)
}

func (a *App) createSessionImpl(provider, taskLabel string) (string, error) {
	// provider 白名單（同 StartSession／SendMessage／EndSession 的既有 guard）：
	// 未知 provider 若放行，會被 Put 寫進 durable registry，重啟後 RestoreDormant
	// 拿到無人能接手的 provider，那筆 entry 永久卡住。
	if !knownProvider(provider) {
		return "", fmt.Errorf("unknown provider %q", provider)
	}
	p := contract.Provider(provider)
	if a.createDegraded(p) {
		return "", errCreateDegraded
	}
	if p == contract.ProviderCodex { // §3.4.6：錄流 latch 期間拒絕新 Codex session
		if err := a.codexWireGate(); err != nil {
			return "", err
		}
	}
	if a.wsReg == nil { // 名額尚未被佔用，直接早退
		return "", errNoSessionRegistry
	}
	// registry uncertain：在 ReserveSession 之前早退。放行的話 Put 會被 store
	// 拒絕、名額白佔一輪，而且錯誤要等到補償路徑跑完才浮出來。
	if a.registryUncertain() {
		return "", errRegistryUncertain
	}
	// Remove × New 共用 provider token（§3.6.2）：等待與持有涵蓋 Reserve→Commit
	// 整段，與 RemoveSession 對同一 provider 互斥（見 crTokens 欄位 doc 的鎖序）。
	crt := a.crToken(p)
	if h := a.hookCreateWaitingForToken; h != nil {
		h()
	}
	crt.Lock()
	if h := a.hookCreateAcquiredToken; h != nil {
		h()
	}
	defer crt.Unlock()
	w, tok, err := a.manager.ReserveSession(p)
	if err != nil {
		return "", err
	}
	if aerr := a.ensureAdmission().AdmitSession(p, w); aerr != nil {
		return "", errors.Join(aerr, a.manager.AbortCreate(tok))
	}
	if err := a.wsReg.Put(wsregistry.Entry{
		WSID: string(w), Provider: provider, TaskLabel: taskLabel,
		CreatedAt: time.Now().UTC().Format(time.RFC3339),
	}); err != nil {
		a.ensureAdmission().ReleaseSession(w)
		return "", errors.Join(a.noteRegistryUncertainErr("create_put", string(w), err),
			a.manager.AbortCreate(tok))
	}
	if cerr := a.commitCreate(tok); cerr != nil {
		if rerr := a.noteRegistryUncertainErr("create_rollback", string(w),
			a.wsReg.DeleteUncommitted(string(w))); rerr != nil {
			a.setCreateDegraded(p) // 雙失敗：保留名額、latch，等 app restart（§3.1）
			// WSID 一併帶進錯誤：這筆 reservation 被刻意保留、不 emit、不寫 audit，
			// registry 那筆 entry 也還在磁碟上——錯誤字串是 post-mortem 對帳的唯一線索。
			return "", errors.Join(cerr, rerr,
				fmt.Errorf("app: create degraded, orphan reservation wsid=%s: %w", w, errCreateDegraded))
		}
		a.ensureAdmission().ReleaseSession(w)
		return "", errors.Join(cerr, a.manager.AbortCreate(tok))
	}
	return string(w), nil
}

// SessionInfo：ListSessions 回傳的單筆 session 描述（前端 session 清單的唯一
// 資料來源）。
//
// **registry 與 working slot 的權責分工（Task 26 裁決）**：
//   - registry（workspace-sessions.json）是「這個 workspace 有哪些 session」的
//     durable 權威——清單一律以它為準逐筆列出（tombstone 不列）。
//   - Manager slot 是 lifecycle 入口能解析的對象；WSID 能不能被 StartSession／
//     SendMessage／EndSession 定址，只有它說了算。
//
// 兩邊本來就可能不一致（例：tombstone 已落盤但 RemoveSession 遞減名額失敗、或
// registry 有 entry 但 RestoreDormant 沒把它掛回去）。**不隱藏、不猜**：以
// Available=false ＋空 State 據實呈現一筆「有紀錄但目前不可操作」的 session，
// 讓使用者看得到並可重試移除；反過來把它從清單濾掉，會讓稽核裡有事件、UI 卻
// 沒有這個 session，等於把不一致藏起來。
//
// 只帶 durable metadata ＋ slot 可解析性：busy／待核可／unread 是 §3.2.1 明列
// 的 in-memory 推導值，由前端 store 從 runtime envelope 推導，不從這裡回傳。
type SessionInfo struct {
	WSID            string `json:"wsid"`
	Provider        string `json:"provider"`
	TaskLabel       string `json:"task_label"`
	ResumeSessionID string `json:"resume_session_id"`
	CreatedAt       string `json:"created_at"`
	Available       bool   `json:"available"` // Manager 有對應的 committed slot
	// State：reducer 的 contract.SessionState（idle／waiting／streaming／
	// tool_running／awaiting_approval／retrying／done／failed）——**不是** slot
	// phase（starting／active／ending／resetting，那是 Manager 內部的 lifecycle
	// 狀態機，沒有對外出口）。與 conversation lane 的 state_change envelope 同一個
	// reducer，前端因此可以直接覆寫、值域一致。Available=false 時為空字串。
	State          string `json:"state"`
	TaskRunID      string `json:"task_run_id,omitempty"`
	SnapshotDigest string `json:"snapshot_digest,omitempty"`
}

// ListSessions：Wails binding 的固定形狀——開交易 → defer 收尾 → 呼叫實作。
// 唯讀也要進閘（reviewer 2026-08-20）：它讀的是 startup 才發布的資源，
// 而 Wails 的 OnStartup 與 bindings 會並行——啟動期讀到的是半發布的狀態。
func (a *App) ListSessions() ([]SessionInfo, error) {
	if err := a.beginTxn(); err != nil {
		return nil, err
	}
	defer a.endTxn()
	return a.listSessions()
}

// ListSessions：前端 session 清單的來源（唯讀——不建立 slot、不寫 registry）。
// 排序以 WSID（ULID，建立時間單調）遞增，清單順序因此穩定、不隨 map 迭代漂移。
//
// registry 尚未接線（malformed／載入失敗，見 loadSessionRegistry 的 fail loud）
// 時回 errNoSessionRegistry：此時 CreateSession 也是同一個錯誤，UI 顯示的是
// 「registry 不可用」而不是「沒有 session」——後者會讓使用者以為 session 沒了。
func (a *App) listSessions() ([]SessionInfo, error) {
	if a.wsReg == nil {
		return nil, errNoSessionRegistry
	}
	entries := a.wsReg.Live()
	out := make([]SessionInfo, 0, len(entries))
	for _, e := range entries {
		info := SessionInfo{
			WSID: e.WSID, Provider: e.Provider, TaskLabel: e.TaskLabel,
			ResumeSessionID: e.ResumeSessionID, CreatedAt: e.CreatedAt,
			TaskRunID: e.TaskRunID, SnapshotDigest: e.SnapshotDigest,
		}
		if st, err := a.manager.State(appcore.WSID(e.WSID)); err == nil {
			info.Available, info.State = true, string(st)
		}
		out = append(out, info)
	}
	slices.SortFunc(out, func(x, y SessionInfo) int { return strings.Compare(x.WSID, y.WSID) })
	return out, nil
}

// ---- pane pins／focused pane 的持久化（§3.2.1 白名單、§3.8 啟動重建）----

// maxPinnedPanes：§3.7 凍結的並看 pane 數（固定 50/50 兩格，M3b 明確不含
// N-pane）。與前端 store 的 `pins: [a, b]` 兩格陣列同一個常數。
const maxPinnedPanes = 2

// PaneLayout：pane pins 與 focused pane 的 durable 排列。
//
// 為什麼要持久化（§3.2.1 白名單明列、§3.8 啟動只重建兩個釘選 pane）：pins 是
// 「重啟後要花錢重建哪兩個 pane」的唯一輸入。不存的話每次重啟兩個 pane 都是空
// 的、使用者得重新釘選一次，而 §3.8 的整套視窗化載入也就沒有起點。
//
// **不是 runtime state**：這裡只有使用者明確選定的排列，沒有 busy／unread／
// approval pending，白名單不因此鬆動。
//
// Pins 固定兩格、空字串代表該 pane 沒有釘選（不是「未設定」——沒有第三種狀態，
// 所以不用 pointer／omitempty）。Focused 是 Pins 其中一個 WSID，或空字串代表
// focused pane 目前是空的。
type PaneLayout struct {
	Pins    []string `json:"pins"`
	Focused string   `json:"focused"`
}

// PaneLayout：Wails binding 的固定形狀——開交易 → defer 收尾 → 呼叫實作。
// 唯讀也要進閘（reviewer 2026-08-20）：它讀的是 startup 才發布的資源，
// 而 Wails 的 OnStartup 與 bindings 會並行——啟動期讀到的是半發布的狀態。
func (a *App) PaneLayout() (PaneLayout, error) {
	if err := a.beginTxn(); err != nil {
		return PaneLayout{}, err
	}
	defer a.endTxn()
	return a.paneLayout()
}

// PaneLayout：讀出目前的釘選排列（唯讀——不建立 slot、不寫 registry）。
//
// **latch 期間刻意不擋**：errRegistryUncertain 的處置是「mutation 拒絕、讀取一律
// 放行」（見該變數 doc）。擋掉讀取只會讓 latch 之後的重啟連上一次的釘選都拿不到。
//
// 已 tombstone／已不存在的 WSID 在這裡就地濾成空字串，不留給前端判斷：registry
// 是「這個 WSID 還算不算數」的權威，而 pins 是使用者最後一次操作的快照，兩者
// 之間本來就可能落差（另一個路徑移除了 session、SetPaneLayout 又剛好失敗）。濾
// 掉之後 focused 若指向被濾掉的那一格，一併降級成空字串——否則會回傳一個指向空
// pane 的 focused，前端得再解釋一次同一件事。
func (a *App) paneLayout() (PaneLayout, error) {
	if a.wsReg == nil {
		return PaneLayout{}, errNoSessionRegistry
	}
	l := a.wsReg.Layout()
	pins := make([]string, maxPinnedPanes)
	for i := 0; i < maxPinnedPanes && i < len(l.Pins); i++ {
		w := l.Pins[i]
		if w == "" {
			continue
		}
		if e, ok := a.wsReg.Get(w); !ok || e.RemovedAt != "" {
			continue // 已移除／已不在 registry：該 pane 還原成空
		}
		pins[i] = w
	}
	out := PaneLayout{Pins: pins, Focused: l.Focused}
	if out.Focused != "" && !slices.Contains(pins, out.Focused) {
		out.Focused = ""
	}
	return out, nil
}

// SetPaneLayout：Wails binding 的固定形狀——開交易 → defer 收尾 → 呼叫實作。
// 形狀由 app_binding_surface_test.go 逐項驗證；不得在此插入任何其他敘述
// （含參數驗證與 provider 分支），那會讓一部分分支落在交易之外。
func (a *App) SetPaneLayout(pins []string, focused string) error {
	if err := a.beginTxn(); err != nil {
		return err
	}
	defer a.endTxn()
	return a.setPaneLayout(pins, focused)
}

// SetPaneLayout：使用者改變釘選或焦點時的 durable 寫入。
//
// **寫入頻率與 debounce（本票判斷，見 pane-pins-report.md）**：觸發點是離散的
// 使用者手勢（點 session 卡片、點另一個 pane、Cmd+1/2），不是資料流，速率上限就
// 是人手點擊；每次成本是 wsregistry 的四步落盤，且整段在 binding 的 goroutine
// 上、不在畫面更新路徑。因此**不做 debounce／batching**，與 persistLocked 那條
// 契約同一個結論（省下的 sync 換不到有意義的東西），而且 debounce 會多欠一筆
// 「shutdown 前要 flush」的義務——§3.6.5 的 shutdown 總序是凍結的，為一個 UI
// 偏好去動它不成比例。
//
// **失敗不擋路**：這裡照常 fail loud 回錯（含 latch 期間的 errRegistryUncertain），
// 但呼叫端（前端 store 的 persistLayout）只把錯誤送進 notices lane，不回滾使用者
// 剛做的釘選——pins 是 UI 偏好，不是 resume correctness，寫不進去的正確降級是
// 「這次的排列重啟後會遺失」，不是「不准釘選」。
//
// 走 beginTxn 的理由：§3.6.5 把 `session registry Sync` 凍結為 shutdown 的最後
// 一步，晚於它抵達的寫入不是遺失就是把已 flush 的內容再弄髒。shutdown 柵欄是既有
// 且唯一的擋法。
func (a *App) setPaneLayout(pins []string, focused string) error {
	if a.wsReg == nil {
		return errNoSessionRegistry
	}
	if len(pins) > maxPinnedPanes {
		return fmt.Errorf("app: SetPaneLayout 最多 %d 個 pane，got %d", maxPinnedPanes, len(pins))
	}
	// focused 必須是 pins 其中一格：不是的話代表呼叫端的兩個欄位已經不同步，
	// 寫進去只會在下一次啟動還原出一個指向不存在 pane 的焦點。
	if focused != "" && !slices.Contains(pins, focused) {
		return fmt.Errorf("app: SetPaneLayout focused %q 不在 pins %v 之中", focused, pins)
	}
	if a.registryUncertain() {
		return errRegistryUncertain
	}
	return a.noteRegistryUncertainErr("set_layout", focused,
		a.wsReg.SetLayout(wsregistry.Layout{Pins: pins, Focused: focused}))
}

// resolveWSID：exported WSID binding 共用的解析入口——WSID → provider，且保證
// 該 WSID 對應一個 Manager 能定址的 committed slot。Task 26 的原子切換之後，
// 前端一律直接帶 WSID（不再有 provider → WSID 的猜測層），這裡只做驗證。
//
// 解析不到一律 ErrSessionNotFound 包上呼叫端的操作名：使用者可能拿著一個已被
// 移除／尚未還原的 WSID（例如另一個視窗剛移除它），必須是明確錯誤而不是靜默
// 落到某個別的 session 上。
// 用 State 而非只用 ProviderOf 做存在性檢查：ProviderOf 連「尚未 CommitCreate
// 的 reservation」都認得，而那種 slot 對所有 lifecycle 入口都是
// ErrSessionNotFound——放行只會把錯誤延後到下一行才炸。
func (a *App) resolveWSID(op, wsid string) (appcore.WSID, contract.Provider, error) {
	w := appcore.WSID(wsid)
	if _, err := a.manager.State(w); err != nil {
		return "", "", fmt.Errorf("app: %s %s: %w", op, wsid, err)
	}
	p, ok := a.manager.ProviderOf(w)
	if !ok { // State 已成立卻查不到 provider＝slot registry 自相矛盾，fail loud
		return "", "", fmt.Errorf("app: %s %s: %w", op, wsid, appcore.ErrSessionNotFound)
	}
	return w, p, nil
}

// providerRestoreUnambiguous：provider-keyed 的 restore.json 是否能一一對應到
// 呼叫端的那個 WSID。
//
// **per-WSID writer 落地後，唯一的呼叫端是升級 backfill**（backfillResumeFromLegacy）：
// 每一輪的續聊身分現在都寫進該 WSID 自己的 registry entry，StartSession 不再需要
// 從 provider-keyed 記錄猜測。留著它的理由只有一個且要說準——backfill 的輸入
// 恰恰還是那份 provider-keyed 的 restore.json，「這個 provider 的 id 該搬給誰」
// 與本函式問的是同一個問題，判準也必須是同一個。
//
// restore.json（resume session id ＋ view 視窗）是 M3a 留下的 per-provider 結構。
// 同 provider 只有一個 session 時它仍是正確的續聊來源；一旦有第二個，它的語意
// 退化成「上一次是誰在講話」，套到別的 WSID 上就是把一個全新的 session 靜默接到
// 別人的對話上。
//
// 計數取 Manager slot 與 registry live entry 的**精確聯集**（以 WSID 為身分），
// 不是 max(|slots|, |live|)——後者是聯集的下界不是上界：兩邊各有一筆但**是不同
// 的 WSID** 時（Manager 有 X、registry live 只有 Y），max 得到 1 而誤判成明確。
//
// **這個改動單調收緊、不可能重新打開「並存」那條缺陷**：因為
// backed ≤ min(live, slots)，恆有 union = live + slots - backed ≥ max(live, slots)，
// 所以凡是 max 判為不明確的，聯集也一定判為不明確。這是它最重要的性質。
//
// 觸發那個誤判需要**四個條件同時成立**，不是「今天就會發生」：(1) Task 27 把
// RemoveSession 接上 UI；(2) Remove × Start 撞上 §3.6.2 的 TOCTOU 殘餘窗口，留下
// 一個 tombstone 已落盤、slot 卻還在的孤兒；(3) 同 provider **另有**一筆
// live-but-no-slot 的 entry（loadSessionRegistry Pass 1 跳過的壞 entry、或未還原
// 的 dormant）——只有孤兒 slot 的話 live=0、union=1，判定仍是明確；(4) 移除路徑的
// ClearResume 本身也失敗（否則 restore 早就空了，讀什麼都是空）。真正關掉時間軸
// 那幾條的是 RemoveSession 裡的**無條件 ClearResume**，本函式是第二道防線。
//
// 兩邊都要看的理由：Manager 看不到尚未還原成 slot 的 dormant entry，registry 未
// 接線（nil）時什麼都看不到。registry 為 nil 時只看 Manager 是安全的——
// CreateSession 同樣被 errNoSessionRegistry 擋著，UI 開不出第二個 session。
//
// 兩個已知的不精確處，方向都安全、刻意不修：
//   - backed 只比對 registry entry 的 provider，不比對 slot 的 provider。
//     production 兩者恆一致（CreateSession 同源寫入；RestoreDormant 對不上會回
//     ErrProviderMismatch），故不構成缺陷。
//   - SlotCount 含尚未 CommitCreate 的 reservation，而 manager.State 走
//     committedSlotLocked 會排除它 → backed 少算、union 高估。高估只會讓判定更
//     保守（少接續一次），不會漏放。
func (a *App) providerRestoreUnambiguous(p contract.Provider) bool {
	slots := a.manager.SlotCount(p)
	if slots > 1 {
		return false
	}
	if a.wsReg == nil {
		return true
	}
	live, backed := 0, 0
	for _, e := range a.wsReg.Live() {
		if contract.Provider(e.Provider) != p {
			continue
		}
		live++
		if _, err := a.manager.State(appcore.WSID(e.WSID)); err == nil {
			backed++ // 這筆 live entry 同時也是一個 Manager slot（交集）
		}
	}
	return live+(slots-backed) <= 1 // |A ∪ B| = |live| + |只存在於 Manager 的 slot|
}

// registryResume：StartSession 的 resume 參數留空時的續聊來源——**該 WSID 自己**
// 的 durable 續聊身分，不再是 provider-keyed 的猜測。
//
// 這是舊 providerResumeFallback 的取代品，同時也是它整套「不明確就不接續」防線
// 之所以可以拆掉的原因：來源本身就以 WSID 定址，「指不出是哪一個 session」這個
// 前提消失了。tombstone 一律回空字串（entry 還在磁碟上，但那個 session 已被使用者
// 移除，它的 id 不該再被任何人拿去續聊）。
func (a *App) registryResume(w appcore.WSID) string {
	if a.wsReg == nil { // registry 未接線：沒有可信來源，開新對話（安全方向）
		return ""
	}
	e, ok := a.wsReg.Get(string(w))
	if !ok || e.RemovedAt != "" {
		return ""
	}
	return e.ResumeSessionID
}

// commitSessionIdentity：Accept 成功後把該 WSID 的續聊身分與 task label 寫進
// durable registry（spec §3.2.1 白名單的 resume identity ＋ task label）。
func (a *App) commitSessionIdentity(w appcore.WSID, p contract.Provider, resumeID, taskLabel string) {
	if a.wsReg == nil {
		return
	}
	a.noteRegistryWriteResult(w, p, "commit_resume", a.wsReg.CommitResume(string(w), resumeID, taskLabel))
}

// noteRegistryWriteResult：per-WSID metadata 寫入的統一處置。
//
// 兩類分開：entry 不存在／已 tombstone 是**良性跳過**（判定發生在 store mutex
// 內，與 Remove 有全序——這正是取代掉 resumeWriteAllowed 那個 check-then-act 的
// 地方），只留 audit 軌跡，不打擾使用者；真正的 persist 失敗才 fail loud，沿用
// failLoudRestore 的凍結語意（session 保持 active、呼叫照樣成功）。
func (a *App) noteRegistryWriteResult(w appcore.WSID, p contract.Provider, op string, err error) {
	switch {
	case err == nil:
		return
	case errors.Is(err, wsregistry.ErrEntryNotFound), errors.Is(err, wsregistry.ErrTombstoned):
		a.audit("session_metadata_write_skipped", map[string]any{
			"op": op, "wsid": string(w), "provider": string(p), "reason": err.Error()})
	case errors.Is(err, wsregistry.ErrRegistryUncertain):
		// 自己的稽核標籤：這不是一次普通的寫入失敗，而是「不知道有沒有寫成功」
		// 的 latch。混進 restore_store_error 會讓 post-mortem 讀成可重試的 IO 錯誤。
		// 這裡不走 noteRegistryUncertainErr：per-WSID writer 這條額外知道
		// provider，丟掉那一欄是無聲的診斷降級。標籤與其他呼叫點一致。
		a.audit("session_registry_uncertain", map[string]any{
			"op": op, "wsid": string(w), "provider": string(p), "error": err.Error()})
		// 使用者可見出口＝**workspace lane**（同 failLoudCodexDispatch 的形狀）。
		//
		// 這裡刻意不用 a.emit 直接送一個 session-scope envelope：那個形狀沒有
		// workspace_session_id，前端 routeEnvelope 會判成 session lane，而
		// session store 的 apply() 對空 WSID 只做 `unrouted++` 然後丟棄——
		// unrouted 至今沒有任何渲染端，等於這條 fail loud 到不了使用者
		// （rev2 走證據鏈時抓到的缺口）。workspace lane 會進 notices，而
		// notices 被合併進**任何** focused pane 的 timeline：latch 是 registry
		// 全域的事實，本來就不該只在某一個 pane 看得到。
		//
		// payload 用 component ＋ error 兩個 key：Timeline.vue 的 summary()
		// 正是讀這兩個（頂層 Error 是 omitempty，EmitWorkspace 從不填它）。
		// wsid／op 一併帶著，讓使用者知道是哪一個 session 的哪一次寫入。
		a.manager.EmitWorkspace(string(contract.KindStreamError), nil, map[string]string{
			"component": "session-registry",
			"wsid":      string(w),
			"op":        op,
			"error":     errRegistryUncertain.Error(),
		})
	default:
		a.failLoudRestore(p, err)
	}
}

// noteWSEmitError：...WS 出口的錯誤處置（Emit／approval 共用）。舊的 provider-keyed
// 入口沒有回傳值，遷到 ...WS 之後多了三種錯誤：ErrClosed 是 shutdown 的正常收尾
// （Manager 自己已發過 closed-drop 通知，不重複記）；其餘（WSID 解析不到、
// provider 不符）是接線 bug，一律 fail loud 進 audit，不靜默吞掉。
func (a *App) noteWSEmitError(op string, w appcore.WSID, err error) {
	if err == nil || errors.Is(err, appcore.ErrClosed) {
		return
	}
	a.audit("ws_emit_error", map[string]any{"op": op, "wsid": string(w), "error": err.Error()})
}

// ---- session 綁定 ----

// StartSession：Wails binding 的固定形狀——開交易 → defer 收尾 → 呼叫實作。
// 形狀由 app_binding_surface_test.go 逐項驗證；不得在此插入任何其他敘述
// （含參數驗證與 provider 分支），那會讓一部分分支落在交易之外。
func (a *App) StartSession(wsid, prompt, resume, recordCase, taskLabel, approvalPolicy string) error {
	if err := a.beginTxn(); err != nil {
		return err
	}
	defer a.endTxn()
	return a.startSession(wsid, prompt, resume, recordCase, taskLabel, approvalPolicy)
}

// StartSession：單一 ownership 交易——BeginNewSessionSubmit 先佔（輸家在建立任何
// process／recorder／pump 之前就失敗）→ provider 同步啟動 → Accept／Reject。
func (a *App) startSession(wsid, prompt, resume, recordCase, taskLabel, approvalPolicy string) error {
	// Task 26 原子切換：WSID 直接來自前端（session 由 CreateSession 建立、
	// ListSessions 列出），不再有 provider → WSID 的解析層。
	w, prov, err := a.resolveWSID("start session", wsid)
	if err != nil {
		return err
	}
	// registry uncertain：在 BeginNewSessionSubmit／provider 啟動之前早退。
	// 放行的話會起一個 provider 子行程、拿到新的 resume id，而 CommitResume
	// 一定寫不進去——重啟後這個 session 會接回**上一次**的對話，使用者分辨不出來。
	if a.registryUncertain() {
		return errRegistryUncertain
	}
	// B4 確認閘（spec §5.4）：registryUncertain 之後、BeginNewSessionSubmit 之前。拒絕時
	// 尚未取得 submit ownership，所以不需要 RejectSubmit。
	if err := a.requireWorkspaceConfirmed("start_session", string(prov), wsid); err != nil {
		return err
	}
	var taskRunID, taskRunSettingsJSON string
	if trCtx, trID, ok, rerr := a.prepareTaskRunResumeContext(wsid, prov); rerr != nil {
		return rerr
	} else if ok {
		taskRunID = trID
		taskRunSettingsJSON = trCtx.SettingsJSON
	}
	contextBytes := len(taskRunSettingsJSON) + len(prompt)
	promptLogBytes := int64(len(prompt))
	if err := a.checkPromptTurn(w, contextBytes, promptLogBytes); err != nil {
		return err
	}
	if resume == "" { // 第三輪 P1-3：view 未被 New 清除時自動接續（plan D6 resume 意圖）
		resume = a.registryResume(w)
	}
	id, err := a.manager.BeginNewSessionSubmit(w, taskLabel)
	if err != nil {
		return err // ErrSessionActive／ErrSubmitActive 原樣回 UI
	}
	ticket, err := a.beginPromptTurn(w, contextBytes, promptLogBytes)
	if err != nil {
		_ = a.manager.RejectSubmit(w, id)
		return err
	}
	defer ticket.Rollback()
	if h := a.hookBeforeProviderStart; h != nil { // 測試 barrier：ownership 已取得、provider 未啟動
		h()
	}
	switch prov {
	case contract.ProviderClaude:
		commit, serr := a.startClaudeWithOptions(w, prompt, resume, recordCase, taskRunSettingsJSON, taskRunID, nil)
		if serr != nil {
			_ = a.manager.RejectSubmit(w, id)
			return serr
		}
		// host 指標先抓：commit() 之後 reaper 可能已把它自 registry 取走
		// （fast exit：done 已關、accepted 立刻收尾），此時 hostFor 會回 nil，
		// 但 init-before-Accept 暫存的 session id 仍在這個 host 上，補 commit
		// 必須讀得到它。
		host := a.hostFor(w)
		if h := a.hookAfterProviderStart; h != nil {
			h()
		}
		aerr := a.manager.AcceptSubmit(w, id, "", prompt)
		commit(aerr == nil) // 自然結束 goroutine 據此決定走 EndSessionFlow 或直接清理
		if aerr == nil {    // Accept 成功才 commit（staged candidate；D6）
			ticket.Commit()
			a.commitSessionIdentity(w, contract.ProviderClaude, a.hostSessionID(host), taskLabel)
			if taskRunID != "" && a.taskRunSvc != nil {
				if berr := a.taskRunSvc.CommitEntryBinding(taskRunID); berr != nil {
					a.noteRegistryWriteResult(w, contract.ProviderClaude, "commit_taskrun_binding", berr)
				}
			}
		}
		return aerr
	default: // codex
		threadID, alreadyEnded, serr := a.startCodex(w, prompt, resume, recordCase, approvalPolicy)
		if serr != nil {
			_ = a.manager.RejectSubmit(w, id)
			return serr
		}
		if h := a.hookAfterProviderStart; h != nil {
			h()
		}
		if err := a.manager.AcceptSubmit(w, id, threadID, prompt); err != nil {
			// 第三輪 P1-5：host（runner／lease／路由）已發布——Accept 失敗必須
			// 回收，否則 shutdown snapshot 之後才發布的資源會漏收（破壞
			// 「全部 finalize 後才 Manager.Close」保證）
			terr := a.codexTeardown(w, a.hostFor(w)) // 冪等：撤路由＋finalize＋session:done
			return errors.Join(err, terr)
		}
		ticket.Commit()
		// Accept 成功才 commit（已 tombstone 的 WSID 由 store 在自己的 mutex 內拒絕）
		a.commitSessionIdentity(w, contract.ProviderCodex, threadID, taskLabel)
		_ = alreadyEnded // completed 先到：busy 未設，無需額外收尾
		return nil
	}
}

// SendMessage：Wails binding 的固定形狀——開交易 → defer 收尾 → 呼叫實作。
// 形狀由 app_binding_surface_test.go 逐項驗證；不得在此插入任何其他敘述
// （含參數驗證與 provider 分支），那會讓一部分分支落在交易之外。
func (a *App) SendMessage(wsid, prompt string) error {
	if err := a.beginTxn(); err != nil {
		return err
	}
	defer a.endTxn()
	return a.sendMessage(wsid, prompt)
}

// SendMessage：指定 WSID 既有 session 的後續輪（僅該 slot phaseActive 允許；
// 錯誤原樣回 UI）。多 session 並存：一個 session busy 不影響另一個。
func (a *App) sendMessage(wsid, prompt string) error {
	w, pv, err := a.resolveWSID("send message", wsid)
	if err != nil {
		return err
	}
	// B4 確認閘（防禦性，spec §5.4）：一般情況下未確認時不會有 active session；若未來支援
	// restore 時自動啟動 host，這裡就是最後一道保護。必須早於兩個 BeginSubmit。
	if err := a.requireWorkspaceConfirmed("send_message", string(pv), wsid); err != nil {
		return err
	}
	contextBytes := len(prompt)
	promptLogBytes := int64(len(prompt))
	if err := a.checkPromptTurn(w, contextBytes, promptLogBytes); err != nil {
		return err
	}
	h := a.hostFor(w)
	if pv == contract.ProviderClaude {
		id, err := a.manager.BeginSubmit(w)
		if err != nil {
			return err
		}
		if h == nil || h.sess == nil {
			_ = a.manager.RejectSubmit(w, id)
			return errors.New("no active claude session")
		}
		ticket, err := a.beginPromptTurn(w, contextBytes, promptLogBytes)
		if err != nil {
			_ = a.manager.RejectSubmit(w, id)
			return err
		}
		defer ticket.Rollback()
		if err := h.sess.Send(prompt); err != nil {
			_ = a.manager.RejectSubmit(w, id)
			return err
		}
		if err := a.manager.AcceptSubmit(w, id, a.hostSessionID(h), prompt); err != nil {
			return err
		}
		ticket.Commit()
		return nil
	}
	id, err := a.manager.BeginSubmit(w)
	if err != nil {
		return err
	}
	if h == nil || h.runner == nil {
		_ = a.manager.RejectSubmit(w, id)
		return errors.New("no active codex thread")
	}
	ticket, err := a.beginPromptTurn(w, contextBytes, promptLogBytes)
	if err != nil {
		_ = a.manager.RejectSubmit(w, id)
		return err
	}
	defer ticket.Rollback()
	ctx, cancel := context.WithTimeout(a.ctx, 30*time.Second)
	defer cancel()
	if _, _, err := h.runner.StartTurn(ctx, prompt); err != nil {
		_ = a.manager.RejectSubmit(w, id)
		return err
	}
	if err := a.manager.AcceptSubmit(w, id, h.runner.ThreadID(), prompt); err != nil {
		return err
	}
	ticket.Commit()
	return nil
}

// EndSession：Wails binding 的固定形狀——開交易 → defer 收尾 → 呼叫實作。
// 形狀由 app_binding_surface_test.go 逐項驗證；不得在此插入任何其他敘述
// （含參數驗證與 provider 分支），那會讓一部分分支落在交易之外。
func (a *App) EndSession(wsid string) error {
	if err := a.beginTxn(); err != nil {
		return err
	}
	defer a.endTxn()
	return a.endSession(wsid)
}

// EndSession：指定 provider 的收尾編排（appcore.EndSessionFlow）。冪等；
// ErrProviderBusy 等真實錯誤原樣回 UI。
//
// review P1（fix/lifecycle-app-txn）：整段納入 app transaction（beginTxn／
// endTxn，沿 app.go:213 慣例，同 StartSession／ensureAppServer／B1 probe）。
// 修前的 gap：EndSession 完全不在 shutdown gate 之內——使用者已呼叫的 EndSession
// 若跟 shutdown() 同時發生，shutdown 的 inflight.Wait() 不會等它，會直接往下讀
// 該 session 的 host（M3b 前為 a.claudeSess）進 forcedShutdown；forcedShutdown
// 見到 BeginEndSession 失敗會套用 ErrEndInProgress benign 規則（review P2），但
// 那條規則的前提是「贏家是 startClaude 內建的自然收尾 reaper、且與
// forcedShutdown 共用同一份 host.teardownFn」——這裡贏家其實是 EndSession 自己
// 建的另一份獨立閉包，forcedShutdown 等的 teardownFn 從未被觸發，於是變成對同一
// 個 session 並行跑兩份 CloseSequence、重複發 session:done。納入 app transaction
// 後這個 race window 直接消失：EndSession 在 shuttingDown 之後一律被拒（不會冒出
// 新的 in-flight teardown）；EndSession 若已在 shuttingDown 之前開始，
// inflight.Wait() 保證等它完整返回（含 teardown／FinishEndSession）才會往下
// snapshot host——forcedShutdown 執行時看到的必是 EndSession 已經收乾淨的
// 狀態（host 已被 takeHost 取出），兩者時間上不再重疊。
//
// 沒有讓 EndSession 改共用 host.teardownFn（那個 OnceValue 只服務
// forcedShutdown「BeginEndSession 失敗仍重跑 teardown 兜底」的模式）：
// EndSession 本身沒有這種 fallback，appcore.BeginEndSession 失敗時
// EndSessionFlow 根本不會呼叫 teardown、直接把錯誤原樣回給呼叫端，不管閉包
// 是否共用都不會有第二次真正執行——與自然收尾 reaper 競速（跟 shutdown 無關
// 的既有情境，見 fix/shutdown-end-in-progress report concern 3）因此維持原行為
// 未變動，殘留面已知、非本輪修復範圍。
func (a *App) endSession(wsid string) error {
	w, p, err := a.resolveWSID("end session", wsid)
	if err != nil {
		return err
	}
	return a.endSessionFlowForWSID(w, p)
}

// endSessionFlowForWSID：provider-dispatch 的收尾編排本體，原內聯於 EndSession
// ——RemoveSession（Task 22）需要對任意 WSID 跑同一段收尾，抽出以供兩者共用。
func (a *App) endSessionFlowForWSID(w appcore.WSID, p contract.Provider) error {
	h := a.hostFor(w)
	if p == contract.ProviderClaude {
		return appcore.EndSessionFlow(a.manager, w, nil, a.claudeTeardown(h))
	}
	busy := func() bool { return h != nil && h.runner != nil && h.runner.ActiveTurnID() != "" }
	return appcore.EndSessionFlow(a.manager, w, busy, func() error { return a.codexTeardown(w, h) })
}

// removeStep：§3.6.2 凍結順序的探針（同 startupStep／hookWireStep 慣例——步驟名
// 代表「編排跑到了這裡」，不代表每一步都做了新工作；見 hookRemoveStep 欄位 doc）。
func (a *App) removeStep(step string) {
	if a.hookRemoveStep != nil {
		a.hookRemoveStep(step)
	}
}

// pendingApprovalIDs：目前待決 approval 的 id 快照（match 為 nil 代表全部）。
// 在 apprMu 下取得並排序，順序因此是決定性的、不隨 map 迭代漂移；呼叫端拿到的是
// 快照，之後才逐筆 deny——ResolveApproval 本身會重新取 apprMu，在鎖內呼叫會自我死鎖。
func (a *App) pendingApprovalIDs(match func(*pendingApproval) bool) []string {
	a.apprMu.Lock()
	var ids []string
	for id, p := range a.apprPending {
		if match == nil || match(p) {
			ids = append(ids, id)
		}
	}
	a.apprMu.Unlock()
	slices.Sort(ids)
	return ids
}

// denyApprovals：對快照到的 approval 逐筆 best-effort fail-closed deny。單筆失敗
// 不中斷其餘筆數，錯誤以 errors.Join 收集回傳；呼叫端不因此中斷 teardown（§3.6.3
// 原文：「deny 部分失敗時仍 terminate provider」，§3.6.5 的 shutdown 同此裁決）。
func (a *App) denyApprovals(ids []string, reason string) error {
	var errs []error
	for _, id := range ids {
		// 走實作而不是 exported binding：收尾路徑本身就在 shutdown 裡，交易閘
		// 此刻必然拒絕（phase 已是 shuttingDown），呼叫 binding 會讓 fail-closed
		// 的 deny 一筆都送不出去。
		if err := a.resolveApproval(id, false, reason); err != nil {
			errs = append(errs, fmt.Errorf("approval %s: %w", id, err))
		}
	}
	return errors.Join(errs...)
}

// denyApprovalsForRemove：§3.6.3——待移除 WSID 的全部顯示中／排隊 approval，一律
// best-effort fail-closed deny（reason=session_removed）。
func (a *App) denyApprovalsForRemove(w appcore.WSID) error {
	return a.denyApprovals(
		a.pendingApprovalIDs(func(p *pendingApproval) bool { return p.wsid == w }),
		"session_removed")
}

// cleanupRemovedFiles：per-WSID 殘留檔案清理（risk item 3：「Claude per-WSID
// socket／MCP config 的檔案數與清理」）。socket 檔已由 teardown 內的
// broker.Close() 處理（listener 一關就 unlink）；這裡補的是 teardown 不管的
// 那一份——per-WSID 的 MCP config 檔（`mcp-<wsid>.json`）本身從未被刪除過，見
// startClaude 對 host.mcpPath 的寫入。純粹依 WSID 算路徑，不需要 host 指標
// （此時 host 已由 teardown take-then-dispose 處置掉）；不存在（codex／從未啟動
// 過的 dormant session）視為已達目標狀態，不算錯誤。
func (a *App) cleanupRemovedFiles(w appcore.WSID) error {
	path := filepath.Join(a.stateDir, "mcp-"+string(w)+".json")
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("app: cleanup mcp config %s: %w", path, err)
	}
	return nil
}

// RemoveSession：Wails binding 的固定形狀——開交易 → defer 收尾 → 呼叫實作。
// 形狀由 app_binding_surface_test.go 逐項驗證；不得在此插入任何其他敘述
// （含參數驗證與 provider 分支），那會讓一部分分支落在交易之外。
func (a *App) RemoveSession(wsid string) error {
	if err := a.beginTxn(); err != nil {
		return err
	}
	defer a.endTxn()
	return a.removeSession(wsid)
}

// RemoveSession：使用者明確移除（§3.6.1-3；純新增 binding）——registry 留
// tombstone（`removed_at`／`remove_reason`），不是刪除 record；與建立失敗回滾的
// DeleteUncommitted（不留痕）語意不同，不得混用。
//
// 凍結順序（§3.6.2）：deny_approvals → teardown → lease_finalize →
// cleanup_files → tombstone_persist → decrement_count——釋放名額（Manager 側
// 刪除 slot）必須是最後一步，任一步失敗都保留 slot（fail loud，使用者可重試
// 移除）。lease_finalize 對 claude 是 teardown（CloseSequence）內已完成的檢查
// 點，不是另一次呼叫；codex 沒有 session-scoped lease，同樣是 no-op 檢查點——
// 兩者都只是步驟探針，不代表這裡對它們各自另做了一次副作用。
//
// 六步之前另有一道 manager.Removable 前置檢查（review round-2 Important；純
// 新增、不重排凍結的六步）：deny_approvals／cleanup_files 對外都有可見副作用
// （approval 被 deny、MCP config 被刪），若沒有先確認 teardown 這次真的會成
// 功，就有可能在 teardown 失敗、slot 保留（session 照常存活）的情況下，已經
// 對一個仍存活的 session 造成不可逆的傷害——「任一步失敗都保留 slot」的精神
// 是失敗不得留下傷害，不只是不遞減名額。
//
// Remove × New 同一 provider 序列化（見 crTokens 欄位 doc 的鎖序凍結）：token
// 涵蓋整段編排，過程中不會有 CreateSession 為同一 provider reserve／commit 新
// slot，也不會有另一個 RemoveSession 併發跑同一 provider 的收尾。
//
// 殘餘 TOCTOU 窗口（review round-2 Important，登記給 Task 26）：token **不**
// 涵蓋 StartSession——manager.Removable 只唯讀、不做狀態轉移，它回來之後到
// 真正呼叫 BeginEndSession 之間，另一條路徑（例如 StartSession）仍可能把同一
// WSID 的 phase 推成 starting。若恰好卡在這個窗口，tombstone_persist 可能已
// 成功落盤，但隨後 manager.RemoveSession 因 phase 非 idle 而回
// ErrSessionNotIdle——結果是 registry 說已移除、Manager 卻仍佔著名額、上面還
// 起了一個新的 provider 子行程，且重啟後這筆不會被 registry 還原（tombstone
// 已經生效）。錯誤本身是 fail loud 的，但 in-process 無法自行收斂；徹底關閉
// 需要一個獨立的 removing phase（會動到 phase 狀態機），超出本次改動範圍。
// 今天不可達：exported binding 只在 bindings.ts／bindings.test.ts 有 wiring，
// 前端沒有任何呼叫路徑會在使用者可觸及的時間點於同一 WSID 上讓 Remove 與
// StartSession 真正競速。
func (a *App) removeSession(wsid string) error {
	w := appcore.WSID(wsid)
	p, ok := a.manager.ProviderOf(w)
	if !ok {
		return fmt.Errorf("app: remove session %s: %w", wsid, appcore.ErrSessionNotFound)
	}
	if a.wsReg == nil {
		return errNoSessionRegistry
	}
	// registry uncertain：必須早於 deny_approvals／teardown／cleanup_files。
	// 那三步有不可逆的對外副作用，而 tombstone_persist 一定會被 store 拒絕
	// ——放行等於對一個仍會存活的 session 先造成傷害，違反上面「任一步失敗
	// 都不得留下傷害」的凍結精神。
	if a.registryUncertain() {
		return errRegistryUncertain
	}

	crt := a.crToken(p)
	crt.Lock()
	a.removeTokenHeld.Store(true)
	defer func() {
		a.removeTokenHeld.Store(false)
		crt.Unlock()
	}()
	if h := a.hookRemoveHoldingToken; h != nil {
		h()
	}

	if err := a.manager.Removable(w); err != nil {
		return fmt.Errorf("app: remove session %s: %w（slot 保留，可重試移除；未觸碰 approval／檔案）", wsid, err)
	}

	if err := a.abandonTaskRunOnRemove(wsid); err != nil {
		return fmt.Errorf("app: remove session %s: %w（slot 保留，可重試移除；未觸碰 approval／檔案）", wsid, err)
	}

	a.removeStep("deny_approvals")
	denyErr := a.denyApprovalsForRemove(w)

	a.removeStep("teardown")
	tearErr := a.endSessionFlowForWSID(w, p)
	if tearErr == nil {
		tearErr = a.drainPendingParkCleanup(w, p)
	}

	a.removeStep("lease_finalize")

	a.removeStep("cleanup_files")
	cleanupErr := a.cleanupRemovedFiles(w)

	if err := errors.Join(denyErr, tearErr, cleanupErr); err != nil {
		return fmt.Errorf("app: remove session %s: %w（slot 保留，可重試移除）", wsid, err)
	}

	a.removeStep("tombstone_persist")
	if err := a.noteRegistryUncertainErr("tombstone_persist", wsid,
		a.wsReg.Remove(wsid, "user_removed")); err != nil {
		// uncertain latch 是唯一「重試必然再被拒」的失敗原因（下一次呼叫會被
		// RemoveSession 開頭的 gate 直接擋掉），所以不能沿用「可重試移除」那句
		// ——兩句並列會讓使用者先去按重試，而正確處置是重啟（rev2 review M3）。
		if errors.Is(err, wsregistry.ErrRegistryUncertain) {
			return fmt.Errorf("app: remove session %s: tombstone persist 失敗：%w（slot 保留；重試無用，請依上述訊息重啟 app）", wsid, err)
		}
		return fmt.Errorf("app: remove session %s: tombstone persist 失敗：%w（slot 保留，可重試移除）", wsid, err)
	}

	// 這裡曾經有一段無條件的 restore.ClearResume（provider-keyed）：續聊身分是
	// provider 層的，移除 A 之後不清掉，下一個新建的 session 就會接到 A 的對話；
	// 而清掉的代價是同 provider 存活的手足**一併失去續聊**（Task 26 review
	// round-2 明文記載的已知代價）。
	//
	// per-WSID writer 落地後兩邊都不需要了：續聊身分存在各自的 entry 裡，
	// tombstone 之後 registryResume 對這個 WSID 回空字串，而手足的 entry 從頭到尾
	// 沒被碰過。tombstone_persist 這一步本身就是清除。

	a.removeStep("decrement_count")
	if err := a.manager.RemoveSession(w); err != nil {
		return fmt.Errorf("app: remove session %s: 已 tombstone 但釋放名額失敗：%w", wsid, err)
	}
	a.ensureAdmission().ReleaseSession(w)

	return nil
}

// TerminateSession：Wails binding 的固定形狀——開交易 → defer 收尾 → 呼叫實作。
// 形狀由 app_binding_surface_test.go 逐項驗證；不得在此插入任何其他敘述
// （含參數驗證與 provider 分支），那會讓一部分分支落在交易之外。
func (a *App) TerminateSession(wsid string) error {
	if err := a.beginTxn(); err != nil {
		return err
	}
	defer a.endTxn()
	return a.terminateSession(wsid)
}

func (a *App) terminateSession(wsid string) error {
	w, p, err := a.resolveWSID("terminate session", wsid)
	if err != nil {
		return err
	}
	h := a.hostFor(w)
	if p == contract.ProviderClaude {
		if h == nil || h.sess == nil {
			return errors.New("no active claude session")
		}
		return h.sess.Terminate()
	}
	// codex：長駐 server 不關（其他 session 共用它），只中斷這個 session 的 turn
	if h == nil {
		return errors.New("no active codex session")
	}
	params, err := h.track.InterruptParams()
	if err != nil {
		return err
	}
	a.mu.Lock()
	conn := a.codexConn
	a.mu.Unlock()
	if conn == nil {
		return errors.New("codex app-server not running")
	}
	ctx, cancel := context.WithTimeout(a.ctx, 10*time.Second)
	defer cancel()
	_, err = conn.Call(ctx, codex.MethodTurnInterrupt, params)
	return err
}

// NewSession：Wails binding 的固定形狀——開交易 → defer 收尾 → 呼叫實作。
// 形狀由 app_binding_surface_test.go 逐項驗證；不得在此插入任何其他敘述
// （含參數驗證與 provider 分支），那會讓一部分分支落在交易之外。
func (a *App) NewSession(wsid string) error {
	if err := a.beginTxn(); err != nil {
		return err
	}
	defer a.endTxn()
	return a.newSession(wsid)
}

// NewSession：New 專用原子流程（plan D4）。收尾成功才重設恢復視窗；失敗回錯、
// UI 不重設；另一 provider 完全不受影響。resetting phase 涵蓋
// 「teardown → restore reset」整段（期間 Start 回 ErrResetInProgress）。
//
// review P1（fix/lifecycle-app-txn）：整段納入 app transaction（beginTxn／
// endTxn）——理由與 EndSession 上方 doc 完全相同（同一類 shutdown race，
// NewSession 也是「BeginEndSession 成功才會呼叫 teardown、失敗就直接回錯」，
// 沒有 fallback 兜底重跑，故同樣不需要共用 host.teardownFn）。
func (a *App) newSession(wsid string) error {
	w, pv, err := a.resolveWSID("new session", wsid)
	if err != nil {
		return err
	}
	// registry uncertain：在 teardown 之前早退。放行的話對話會被真的結束、UI
	// 重設，但 view boundary 前移寫不進去——重啟後那些「已經開新對話」的舊
	// turn 會整批復活，正是 §3.8 boundary 要防的事。
	if a.registryUncertain() {
		return errRegistryUncertain
	}
	provider := string(pv)
	host := a.hostFor(w)

	var rtok appcore.ResetToken
	tok, err := a.manager.BeginEndSession(w)
	switch {
	case err == nil: // active session：teardown 後原子轉入 resetting
		if pv == contract.ProviderCodex && host != nil && host.runner != nil &&
			host.runner.ActiveTurnID() != "" {
			cerr := a.manager.CancelEndSession(w, tok)
			return errors.Join(appcore.ErrProviderBusy, cerr)
		}
		var tearErr error
		if pv == contract.ProviderClaude {
			tearErr = a.claudeTeardown(host)()
		} else {
			tearErr = a.codexTeardown(w, host)
		}
		if tearErr != nil { // 第三輪 P1-2：收尾失敗立即返回——lifecycle 以
			// FinishEndSession 收束回 idle、restore entry 保留、UI 不重設
			finErr := a.manager.FinishEndSession(w, tok)
			return errors.Join(tearErr, finErr)
		}
		rtok, err = a.manager.FinishEndSessionIntoReset(w, tok)
		if err != nil {
			return err
		}
	case errors.Is(err, appcore.ErrNoSession): // 無 active session：直接進 resetting
		rtok, err = a.manager.BeginReset(w)
		if err != nil {
			return err
		}
	default:
		return err
	}

	if h := a.hookDuringReset; h != nil { // 測試 barrier：teardown 完成與 restore reset 之間
		h()
	}
	// view boundary 前移 ＋ 清空續聊身分，一次交易寫進**該 WSID 自己的** entry
	// （owner 2026-08-17 D4 凍結）。以前這是 provider-keyed 的破壞性寫入，對 B 按
	// 「開新對話」會把 A 的 resume 一併清掉，所以只好在不明確時整段跳過——而跳過
	// 的代價是「開新對話」在跨重啟那一維完全沒有效果。per-WSID 之後兩難消失：
	// 無條件寫，且只影響自己。
	//
	// boundary 的消費端是 LoadTurnsBefore（§3.8 視窗化載入）；不得改用「刪掉
	// index 裡的舊 turn record」來實作——VerifyOrRebuild 會從 audit 全量重建，
	// 刪掉的下次啟動就長回來（§3.5.10：index 是快取，不是第二份事件格式）。
	var rerr error
	if a.wsReg != nil {
		hw, scanned, werr := auditHighWatermark(a.eventsPath())
		if werr != nil || !scanned {
			// §3：讀不到 events.jsonl 就沒有可信的高水位可寫——這裡的失敗不是
			// registry 寫入不確定（不經 noteRegistryUncertainErr），是讀檔失敗，
			// 兩者復原路徑不同：uncertain latch 管的是「寫了但不知道有沒有落
			// 盤」，這裡是「還沒寫、確定沒寫」。session 在 lifecycle 上已經收
			// 尾（下方 FinishReset 照常執行），但 boundary／LegacyTranscript
			// 維持原樣，UI 因 rerr 不重設——顯示暫時不一致，換取不把猜的高水
			// 位當真寫進 boundary（非原子失敗：teardown 已完成、ResetView 未
			// 執行）。
			errText := ""
			if werr != nil {
				errText = werr.Error()
			} else { // NotExist：函式層回報「未能確認」而非錯誤，補一句可操作的說明
				errText = "找不到 " + a.eventsPath() + "（events.jsonl 尚未建立，高水位視為未知）"
			}
			a.audit("reset_view_watermark_failed", map[string]any{
				"provider": provider, "wsid": string(w), "path": a.eventsPath(), "error": errText})
			rerr = fmt.Errorf("reset view watermark for %s: %s", w, errText)
		} else {
			err := a.noteRegistryUncertainErr("reset_view", wsid,
				a.wsReg.ResetView(wsid, hw))
			switch {
			case err == nil:
			case errors.Is(err, wsregistry.ErrEntryNotFound), errors.Is(err, wsregistry.ErrTombstoned):
				// 良性：這個 WSID 已不該有 durable view（已移除／未接線的測試路徑）。
				// lifecycle 照樣收束回 idle、UI 照樣重設，只留稽核軌跡。
				a.audit("reset_view_skipped", map[string]any{
					"provider": provider, "wsid": string(w), "reason": err.Error()})
			default:
				rerr = err
			}
		}
	}
	finErr := a.manager.FinishReset(w, rtok) // restore 失敗仍 FinishReset 回 idle
	if rerr != nil {
		return errors.Join(rerr, finErr) // 失敗回錯：UI 不重設
	}
	return finErr
}
