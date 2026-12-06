package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/slam0504/sdlc-workbench/internal/appcore"
	"github.com/slam0504/sdlc-workbench/internal/codex"
	"github.com/slam0504/sdlc-workbench/internal/contract"
	"github.com/slam0504/sdlc-workbench/internal/wirelog"
)

// ---- Codex 線 ----

// errCodexNotRunning：沒有已發布的長駐 server（不重建的讀取路徑用）。
var errCodexNotRunning = errors.New("codex app-server not running")

// ensureAppServer：取得長駐 app-server；沒有存活的就建一個新 generation。
//
// M3b §3.4：不再用 Single.Ensure——它不回傳 epoch，經它建立的 instance 掛不上
// WatchGeneration 死亡 reaper，那條路徑上的 wire log 在 server 意外死亡時永遠
// 不會 finalize（而且完全靜默）。改為「codexServerMu 內 check-then-act ＋
// RunOwnedHandshake 發布」：Ensure 的「存活就沿用」語意由這裡的 Current＋Done
// 檢查提供，序列化由 codexServerMu 提供（Ensure 原本是靠 Single.mu 提供的）。
//
// 鎖序：codexServerMu → Single.mu（RunOwnedHandshake 內部自持），呼叫端不得
// 再包一層 codexSingle 的鎖。
func (a *App) ensureAppServer() (codex.ProbeTarget, error) {
	// **不自己開交易**（reviewer 2026-08-20）：進得來的路徑都是已經持有交易的
	// binding 薄包裝（AuthStatus／StartLogin／Logout／StartSession／
	// RestartCodexServerRecorded／RecoverCodexRecording）。內層再開一次的話，
	// phase 可能在內外兩次之間翻成 shuttingDown，server 就會建到一半才失敗。
	// 「check 與建立對 shutdown 原子」這個性質改由外層那一筆交易提供。
	if h := a.hookInServerTxn; h != nil { // 測試 barrier：交易已登記、建立未開始
		h()
	}
	a.codexServerMu.Lock()
	defer a.codexServerMu.Unlock()
	if o, ok := a.codexSingle.Current(); ok && o.Server != nil {
		select {
		case <-o.Done(): // 已死：它自己的 watcher 負責收尾，這裡直接建新 generation
		default:
			return o.Server, nil
		}
	}
	// 收尾已開始就**不建新 generation**（既有存活的仍照樣沿用，見上面那段）。
	//
	// 這是**資源建立政策**，不是第二個 admission：它不登記交易、不會讓已經被放行
	// 的操作在別的地方被否決一次，擋的只有「收尾之後才生出一個新的子行程」。
	// 沒有它的話，一筆在 shutdown 之前就進場、之後才走到這裡的 start 交易會真的
	// spawn 一個 app-server；那個 server 雖然會被 shutdown 的 Take 收走，但期間
	// 已經動過磁碟與行程表，而且與 watcher 收斂競態。
	if a.phaseNow() == phaseShuttingDown {
		return nil, errors.New("app shutting down")
	}
	if err := a.replaceCodexGeneration(); err != nil {
		return nil, err
	}
	o, ok := a.codexSingle.Current()
	if !ok {
		return nil, errCodexNotRunning
	}
	return o.Server, nil
}

// currentAppServer 取得既有長駐 server（不重建、不清空 ownership）。
func (a *App) currentAppServer() (codex.ProbeTarget, error) {
	o, ok := a.codexSingle.Current()
	if !ok || o.Server == nil {
		return nil, errCodexNotRunning
	}
	return o.Server, nil
}

// ---- Codex connection-wide wire log：generation 生命週期＋recorder error latch ----
//
// §3.4.1／§3.4.6-7。每個 app-server generation 一份 always-on 錄流（wire_log_id
// 在掛 recorder 之前配置），錄到該 server 的生命終點才 finalize；寫入失敗即
// latch、發 workspace 通知並拒絕新 Codex session，只有受控復原能解除。

// errWireLogDegraded：latch 生效時新 Codex session 的拒絕原因。
var errWireLogDegraded = errors.New("codex wire log degraded: 已停止建立新 Codex session，請先執行錄流復原")

// wireLogDir：connection-wide wire log 的落點——每個 generation 一份
// <wire_log_id>.jsonl ＋ <wire_log_id>.meta.json（沿用 recorder 的檔案形狀）。
// 與 session 級錄流（recordings/）分開放：兩者的生命週期單位不同，一個是
// app-server generation、一個是 session。
func (a *App) wireLogDir() string { return filepath.Join(a.stateDir, "wire-logs") }

// ---- §3.4.4 session 級錄流證據：[]WireSegmentRef ----

// wireSegmentsPath：per-WSID segment 的 append-only journal 落點。
//
// 刻意**不放進 wire-logs/**：那個目錄的內容物是「一個 generation 一份實體錄流」，
// §3.4 的 connection-wide 不變量（TestWireLogCapturesFramesOfEverySession 的第 4
// 項）就是靠「該目錄下的 .jsonl 恰好一份」守的；把索引檔混進去會讓那條斷言失去
// 意義。segment 是索引不是錄流，放 stateDir 根目錄。
func (a *App) wireSegmentsPath() string { return filepath.Join(a.stateDir, "wire-segments.jsonl") }

// openWireSegments：startup 的 SegmentSet 開檔（跨 app 重啟的載入點——磁碟上既有
// 的 segment 在這裡 replay 回記憶體，For 因此從第一刻起就涵蓋前幾次執行的
// generation）。
//
// 失敗不阻擋啟動、但 fail loud（audit ＋ 啟動警告），比照 replay index 的處置：
// 錄流本體（wire log）仍照錄，缺的是 session 級歸屬索引。刻意不 fallback 到
// NewSegmentSet 的純記憶體版——那會讓「有記錄」與「記錄活不過重啟」在行為上無法
// 區分，正是 §3.4.4 要求 durable 的理由。
func (a *App) openWireSegments(lease *stateLease) {
	// SegmentSet 與 job journal 都是 append-only writer，同樣受 ownership
	// lease 管轄。capability **由參數傳入、不從 a.lease 自己讀**——後者正是
	// openStateWriters 的 doc 說的「退化成註解」的寫法：呼叫端不必出示任何東西，
	// 檢查就變成受測對象自己跟自己對帳。這個入口除了 openStateWriters 之外還被
	// 測試基盤直接呼叫，所以檢查留在這一層，兩層各自可被獨立打紅。
	if !lease.ownsStateDir(a.stateDir) {
		a.noteStartupBlocker("拒絕開啟 codex 錄流 segment 索引：沒有這個 state directory 的 ownership lease（" +
			a.stateDir + "）")
		return
	}
	if err := os.MkdirAll(a.stateDir, 0o755); err != nil {
		a.audit("wire_segments_open_error", map[string]any{"error": err.Error()})
		a.noteStartupWarning("codex 錄流 segment 索引開啟失敗（session 級錄流歸屬停用，wire log 本體不受影響）：" + err.Error())
		return
	}
	s, err := wirelog.OpenSegmentSet(a.wireSegmentsPath())
	if err != nil {
		a.audit("wire_segments_open_error", map[string]any{"error": err.Error()})
		a.noteStartupWarning("codex 錄流 segment 索引開啟失敗（session 級錄流歸屬停用，wire log 本體不受影響）：" + err.Error())
		return
	}
	a.wireSegments = s
	// 歷史歸屬展開的待辦紀錄（契約第 6 條：上次沒做完的在這裡補排進佇列）。
	a.openWireFrameJobs()
}

// beginWireSegment：登記 h 在目前 generation 的錄流起點。
//
// **必須在送出 thread/start｜resume 之前呼叫**：那筆 c2s frame、以及 pending start
// 窗口內抵達的 s2c 通知都屬於這個 session，起點晚一步（例如等到 publishCodexHost）
// 就會把它們漏在 range 外——W6 的「codex resume 以錄流佐證」正是靠 range 涵蓋
// thread/resume 才成立。
//
// **generation 必須由本 session 的 conn 決定，不能讀全域 a.wireGen**（review
// Minor）：a.wireGen 是「目前這一代」，但這個 session 綁的是 ensureAppServer 當下
// 那一台 server；兩步之間若有另一個 goroutine 因 server 死亡換代，讀 a.wireGen 會
// 把 range 記在**這個 session 一個 frame 都沒寫過的那一代**上——不是漏證據，是假
// 證據。GenerationOwner 本來就把 server↔generation 綁成同一個 ownership 單位，
// 直接用 conn 反查即可（generationForConn）。
//
// 查不到（測試 seam codexHostOverride 的外來 conn、錄流尚未建立）時不記段：
// 沒有對得上的 connection-wide 錄流就沒有 frame range 可指，記一段只是造假。
func (a *App) beginWireSegment(h *sessionHost, conn *codex.Conn) {
	gen := a.generationForConn(conn)
	if gen == nil {
		return
	}
	h.wireGen = gen
	a.wireMu.Lock()
	defer a.wireMu.Unlock()
	h.wireStart = gen.Frames()
	// 並行重疊登記（§3.4.4 的誠實邊界）：同一 generation 上同時開著兩段以上時，
	// 每一段的 frame range 都不是排他的——共用一條 codex.Conn，連續 range 不可能
	// 互斥。這裡把重疊事實記進**雙方**（新來的與既有的），收尾時才有辦法在證據
	// 出口標明「此 range 非排他」，而不是讓稽核者照排他證據讀。
	if a.wireOpenSegs == nil {
		a.wireOpenSegs = map[string]map[appcore.WSID]*sessionHost{}
	}
	open := a.wireOpenSegs[gen.ID()]
	if open == nil {
		open = map[appcore.WSID]*sessionHost{}
		a.wireOpenSegs[gen.ID()] = open
	}
	if len(open) > 0 {
		h.wireOverlap.Store(true)
		for _, other := range open {
			other.wireOverlap.Store(true)
		}
	}
	open[h.wsid] = h
}

// generationForConn：conn 對應的 generation。server↔generation 的綁定權威是
// codexSingle 持有的 GenerationOwner，不是 a.wireGen（後者只是「最近一次發布的
// 那一代」，供 checkWireRecorder 輪詢用）。
func (a *App) generationForConn(conn *codex.Conn) *wirelog.Generation {
	if conn == nil {
		return nil
	}
	o, ok := a.codexSingle.Current()
	if !ok || o.Server == nil || o.Server.Conn() != conn {
		return nil
	}
	return o.Generation
}

// releaseWireSegment：把 h 自「目前開著段」的登記中移除，並回報這一段期間是否
// 曾與別的 session 重疊。
func (a *App) releaseWireSegment(h *sessionHost, genID string) bool {
	a.wireMu.Lock()
	defer a.wireMu.Unlock()
	if open := a.wireOpenSegs[genID]; open != nil {
		delete(open, h.wsid)
		if len(open) == 0 {
			delete(a.wireOpenSegs, genID)
		}
	}
	return h.wireOverlap.Load()
}

// closeWireSegment：session 收尾時把 [start, end] 這一段 SegmentRef 落盤，並把該
// WSID 的**完整有序 view** 寫進 audit（§3.4.4 的稽核可讀出口）。
//
// 尾界取自 h.wireGen 自己的 frame 計數，不是 a.wireGen：server 意外死亡後
// ensureAppServer 會把 a.wireGen 換成新 generation，用它算尾界會把別的 generation
// 的 frame 併進這一段。
//
// 冪等（h.wireSegOnce）：EndSession、forcedShutdown 與 StartTurn rollback 都可能
// 對同一個 host 呼叫收尾。
func (a *App) closeWireSegment(h *sessionHost) {
	h.wireSegOnce.Do(func() {
		gen := h.wireGen
		if gen == nil {
			return
		}
		overlapped := a.releaseWireSegment(h, gen.ID())
		if a.wireSegments == nil {
			return
		}
		ref := wirelog.SegmentRef{WireLogID: gen.ID(), StartFrame: h.wireStart, EndFrame: gen.Frames() - 1}
		if ref.EndFrame < ref.StartFrame {
			// 這個 session 期間該 generation 一個 frame 都沒寫（錄流已 latch 住寫入
			// 錯誤時可達）。不得補一段空 range 假裝有證據，但也不能無聲跳過。
			a.audit("codex_wire_segment_empty", map[string]any{
				"wsid": string(h.wsid), "wireLogId": ref.WireLogID, "startFrame": ref.StartFrame})
			return
		}
		if err := a.wireSegments.Append(string(h.wsid), ref); err != nil {
			a.audit("codex_wire_segment_error", map[string]any{
				"wsid": string(h.wsid), "wireLogId": ref.WireLogID, "error": err.Error()})
			a.manager.EmitWorkspace(string(contract.KindStreamError), nil, map[string]string{
				"component": "codex_wire_segments", "wsid": string(h.wsid), "error": err.Error()})
			return
		}
		// 寫的是**整份** view 而不只本次新增的那一段：§3.4.4 要回答的是「這個
		// WSID 的錄流散落在哪幾個 generation 的哪些 frame range」，增量回答不了
		// 跨 generation 的問題，而稽核者不該被迫自己重組。
		//
		// label：§3.4.4 末句「既有 recordCase 轉為**該 view 的 label**」——label
		// 屬於這份 view，不是另一條要靠 wsid 事後 join 的獨立稽核線。
		//
		// exclusive／note：**這一格是 Fail Loud 的要求**。range 是「本 session 在
		// 該 generation 存活期間的 frame 窗口」；同一 generation 上若有並行 session，
		// 它們的 frame 就落在這個窗口內。沒有這個限定詞，稽核者會把 range 當排他
		// 證據讀——長命 session 的單一 range 甚至會吞掉它之後在同一代起的每一個
		// session 的全部 frame，實質等於「整代錄流」。
		//
		// frames（§3.4.3 frame-level 歸屬）：range 是**窗口**、frames 是**歸屬**。
		// 上面那個限定詞只說得出「這個 range 不排他」，說不出「那 range 裡哪幾筆
		// 才是我的」——後者是 §5.2「錄流 frame 歸屬不串線」真正要的答案，也是
		// set-level 證據原理上答不出來的一格。
		//
		// **同步只做本代**（owner 契約第 1／2 條）：`gen` 的 FrameIndex 就在記憶體
		// 裡，結算它是 O(歸屬筆數)；先前那幾代要讀磁碟，而 `segs` 會隨這個 WSID 參與
		// 過的 app run 數無界成長（SegmentSet 是永不裁剪的 journal），放在這裡就是把
		// 無界 I/O 放進 EndSession（Wails RPC）與 forcedShutdown。歷史那一段改由
		// 背景 worker 展開（wire_frames.go）。
		segs := a.wireSegments.For(string(h.wsid))
		liveFrames := gen.FrameIndex().FramesOf(string(h.wsid))
		viewID := contract.NewULID(time.Now())
		rec := map[string]any{
			"viewId": viewID, "wsid": string(h.wsid), "label": h.recordLabel,
			"segments": segs, "exclusive": !overlapped,
			"frames": map[string][]int{gen.ID(): liveFrames}}
		if overlapped {
			rec["note"] = "本次 range 期間同一 generation 上有並行 session：" +
				"range 內含他 session 的 frame，不得當作排他證據讀（§3.4.4 已知邊界）；" +
				"逐 frame 的歸屬見 frames"
		}
		// framesStatus（契約第 5 條）：「證據還沒算完」必須是可觀測狀態，不能靠事後
		// 推測。沒有歷史 generation 要展開時直接 resolved，不排背景工作。
		pending := pendingWireLogIDs(segs, gen.ID())
		if len(pending) == 0 {
			rec["framesStatus"] = "resolved"
			a.audit("codex_wire_segments", rec)
			return
		}
		rec["framesStatus"] = "pending"
		rec["pendingWireLogs"] = pending
		a.audit("codex_wire_segments", rec)
		a.enqueueWireFrameJob(wireFrameJob{ViewID: viewID, WSID: string(h.wsid),
			LiveGenID: gen.ID(), LiveFrames: liveFrames, SegCount: len(segs)})
	})
}

// pendingWireLogIDs：segs 裡除了 live 那一代之外、還需要讀磁碟才知道歸屬的 generation
// （去重、保持 segs 的順序——證據出口不得有不決定性的順序）。
func pendingWireLogIDs(segs []wirelog.SegmentRef, liveID string) []string {
	seen := map[string]bool{liveID: true}
	var out []string
	for _, s := range segs {
		if seen[s.WireLogID] {
			continue
		}
		seen[s.WireLogID] = true
		out = append(out, s.WireLogID)
	}
	return out
}

// wireStep：受控復原／replacement 的步驟探針（測試注入，見 hookWireStep）。
func (a *App) wireStep(step string) {
	if h := a.hookWireStep; h != nil {
		h(step)
	}
}

// newWireGeneration 配置新的 wire_log_id 並開檔。序號讓同一秒內的多次
// replacement 也不會撞 id（wirelog.NewGeneration 與 recorder.New 同慣例，同名
// 會直接覆寫舊檔，不做去重保護）。
//
// **run token（§3.4.4 接線時補）**：秒級時間戳＋序號只在同一個 app 執行內唯一，
// 序號每次啟動都從 1 重數——崩潰後立即重開、或使用者連續重啟，兩次執行的第一個
// generation 會落在同一秒而配到同一個 id，新檔直接覆寫舊檔。此前這只是「舊錄流
// 被蓋掉」，接上 []SegmentRef 之後更嚴重：上一次執行留下的 SegmentRef 會指向一
// 份內容已被換掉的 wire log，frame range 對應到別人的 frame。run token 是 app
// 啟動後第一次配置 generation 時取一次的 ULID 尾碼，把唯一性擴到跨執行。
func (a *App) newWireGeneration() (*wirelog.Generation, error) {
	a.wireMu.Lock()
	if a.wireRun == "" {
		u := contract.NewULID(time.Now())
		a.wireRun = strings.ToLower(u[len(u)-8:]) // 尾碼即 ULID 的 randomness 段
	}
	a.wireSeq++
	id := fmt.Sprintf("codex-wire-%s-%s-%03d", time.Now().UTC().Format("20060102T150405"),
		a.wireRun, a.wireSeq)
	a.wireMu.Unlock()
	// request id 隨新 conn 從 1 重新起算：舊 generation 的殘留登記必須在新 sink
	// 開始寫之前清掉，否則新連線的 id=1 response 會繼承到上一代某筆請求的歸屬。
	a.resetWireRequestWSID()
	gen, err := wirelog.NewGeneration(a.wireLogDir(), id, a.resolveWireFrameWSID)
	if err != nil {
		return nil, err
	}
	gen.SetBeforeWrite(func(wsid string, n int64) bool {
		return a.tryObserveSessionLogBytes(appcore.WSID(wsid), n)
	})
	return gen, nil
}

// wireLatched 回報 recorder error latch 是否生效。
func (a *App) wireLatched() bool {
	a.wireMu.Lock()
	defer a.wireMu.Unlock()
	return a.wireErr != nil
}

// latchWireRecorder：錄流寫入失敗的唯一入口（§3.4.6）——latch 首個錯誤、立刻發
// workspace 通知，自此拒絕新 Codex session（既有 session 仍可 bounded 收尾）。
//
// 「每個 degraded generation 只發一次通知」由 nil → non-nil 的狀態轉移保證：
// latch 只在新 generation 全部成功時清除（clearWireLatch），所以同一個
// generation 內至多發生一次轉移。刻意不另外放一個 per-generation sync.Once
// ——那是同一件事的第二份狀態，兩者一旦不同步就會多發或漏發。
func (a *App) latchWireRecorder(err error) {
	if err == nil {
		return
	}
	a.wireMu.Lock()
	first := a.wireErr == nil
	if first {
		a.wireErr = err
	}
	id := ""
	if a.wireGen != nil {
		id = a.wireGen.ID()
	}
	a.wireMu.Unlock()
	if !first { // 同一 generation 的後續錯誤：latch 已保留首因，不重複通知
		return
	}
	a.audit("codex_wire_log_degraded", map[string]any{"wireLogId": id, "error": err.Error()})
	a.manager.EmitWorkspace(string(contract.KindStreamError), nil, map[string]string{
		"component": "codex_wire_log", "wireLogId": id, "error": err.Error()})
}

// noteWireGeneration 把錄流監控對象換成新 generation。
//
// **只要 owner 有發布就必須更新，與 RunOwnedHandshake 是否回錯無關**：它的契約
// 明寫「err != nil 不代表沒有發布」——新 server handshake 成功、舊 owner 收尾失敗
// （drain 逾時、detach 或 meta 寫入失敗）就是這個組合。那時新 server 已經在服務，
// 若 wireGen 還指著舊的、已 Finalize 的 handle，checkWireRecorder 會永遠輪詢一個
// 死掉的 generation ⇒ 新 generation 的寫入失敗永遠不會 latch、不會通知，正是本
// task 要防的靜默降級。清 latch（clearWireLatch）才是「全部成功」才做的事，兩者
// 刻意分開。
func (a *App) noteWireGeneration(gen *wirelog.Generation) {
	a.wireMu.Lock()
	a.wireGen = gen
	a.wireMu.Unlock()
}

// clearWireLatch 在新 generation 的 recorder 掛載、handshake 與發布全部成功之後
// 解除 latch——這是 §3.4.6 凍結的**唯一**解除條件（不因時間或重試次數自動解除）。
// 監控對象的切換由 noteWireGeneration 負責（見其 doc：兩者的條件不同）。
func (a *App) clearWireLatch() {
	a.wireMu.Lock()
	was := a.wireErr
	a.wireErr = nil
	id := ""
	if a.wireGen != nil {
		id = a.wireGen.ID()
	}
	a.wireMu.Unlock()
	if was == nil {
		return
	}
	a.audit("codex_wire_log_recovered", map[string]any{"wireLogId": id, "previousError": was.Error()})
	a.manager.EmitWorkspace(string(contract.KindStreamError), nil, map[string]string{
		"component": "codex_wire_log", "wireLogId": id, "event": "recovered"})
}

// checkWireRecorder 把目前 generation latch 住的寫入錯誤升級成 App 層 latch。
//
// 為什麼要輪詢：錄流 sink 掛在 codex.Conn 內部，寫入錯誤只 latch 進
// wirelog.Generation.writeErr（Conn.record 看到 sink 回錯只記進 recErr，不通知
// 任何人），沒有推播管道。
//
// **取用點（精確覆蓋面）**：只有 wireCodexConn 安裝的 OnNotification 與
// OnUnknown 兩條 handler，以及新 Codex session 的建立閘門（codexWireGate）。
// **不含** client Call 的 response frame（readLoop 直接送進 pending map）、
// 也不含 OnServerRequest 的 approval 請求——那兩條路徑同樣會經 Conn.record 寫
// 錄流，但錯誤要等下一筆 notification／unknown frame 或下一次建立 session 才會
// 被看見。c2s 寫入失敗同理。這是有界的延遲，不是遺漏：latch 本身不會被清掉。
func (a *App) checkWireRecorder() {
	a.wireMu.Lock()
	gen := a.wireGen
	a.wireMu.Unlock()
	if gen == nil {
		return
	}
	a.latchWireRecorder(gen.Err())
}

// codexWireGate：latch 生效時拒絕新 Codex session（§3.4.6）。既有 session 的
// 收尾與**受控復原**（RecoverCodexRecording）刻意不經此閘門——復原正是唯一的
// 解除路徑，擋掉它 latch 就永遠解不開。
func (a *App) codexWireGate() error {
	a.checkWireRecorder()
	a.wireMu.Lock()
	defer a.wireMu.Unlock()
	if a.wireErr != nil {
		return fmt.Errorf("%w：%v", errWireLogDegraded, a.wireErr)
	}
	return nil
}

// onCodexGenerationFinalized 是 WatchGeneration 的回呼。
//
// **wasActive == false 不是異常**：每次受控 replacement 之後都會補發一次——舊
// owner 的 watcher 仍掛在舊 process 上，該 process 退出時就會以 false 回報。把
// 它當意外死亡處理（發事件、re-latch、觸發重啟）會在每次正常 restart 後誤觸，
// 故這裡只記 audit、不進任何反應路徑。
func (a *App) onCodexGenerationFinalized(err error, wasActive bool) {
	payload := map[string]any{"wasActive": wasActive}
	if err != nil {
		payload["error"] = err.Error()
	}
	if !wasActive {
		a.audit("codex_generation_finalized", payload)
		return
	}
	a.audit("codex_server_died", payload) // 現役 server 意外死亡：唯一該 fail loud 的分支
	a.manager.EmitWorkspace(string(contract.KindStreamError), nil, map[string]string{
		"component": "codex_app_server", "error": "codex app-server exited unexpectedly"})
}

// replaceCodexGeneration 是「建立或替換一個 codex app-server generation」的唯一
// 實作，三個呼叫端共用（ensureAppServer／RestartCodexServerRecorded／
// RecoverCodexRecording）。順序凍結於 codex.RunOwnedHandshake 內部：
// 收尾舊 owner（terminate → wait → drain → detach → finalize 舊 generation）→
// 配置新 wire_log_id → start → 掛 recorder → handshake → 發布（§3.4.2／§3.4.7）。
//
// **全段由 RunOwnedHandshake 自己的 WithExclusiveEpoch 單層互斥交易保護，這裡
// 不得再包一層 codexSingle 的鎖**——同一把 mutex，巢狀即死鎖。呼叫端必須先持有
// a.codexServerMu（見該欄位 doc）。
//
// 發布判定看 Single 本身、不看 err：RunOwnedHandshake 的契約是「err != nil 不
// 代表沒有發布」（新 server handshake 成功但舊 owner 收尾失敗時 ownership 已經
// 換手）。反過來失敗時 Single 必為空（keep=false 會清空 ownership），所以
// Current() 非空即代表本次已發布。
func (a *App) replaceCodexGeneration() error {
	_, hadOld := a.codexSingle.Current()
	newGen := func() (*wirelog.Generation, error) {
		if hadOld { // RunOwnedHandshake 在建新 generation 之前已收完舊 owner
			a.wireStep("finalize_old")
		}
		a.wireStep("new_wire_log_id")
		return a.newWireGeneration()
	}
	start := func() (codex.ProbeTarget, error) {
		a.wireStep("start")
		if a.codexServerFactory != nil { // 測試注入：fake wire 走同一段 production 編排
			return a.codexServerFactory()
		}
		srv, err := codex.StartAppServer(a.ctx, codex.Config{Binary: a.codexCLIPath(),
			CWD: a.workspaceDir, Env: a.childEnv()})
		if err != nil {
			return nil, err // 具體型別的 nil 不可直接回傳（會變成非 nil 介面值）
		}
		return srv, nil
	}
	hctx, cancel := context.WithTimeout(a.ctx, 30*time.Second)
	defer cancel()
	err := codex.RunOwnedHandshake(hctx, &a.codexSingle, newGen, start, clientInfo(),
		a.onCodexGenerationFinalized)
	if h := a.hookAfterCodexPublish; h != nil { // 測試 barrier：見該欄位 doc
		h()
	}
	o, published := a.codexSingle.Current()
	if published {
		a.wireCodexConn(o.Server.Conn()) // 發布成功即接上 handlers
		a.noteWireGeneration(o.Generation)
	}
	if err != nil {
		return err // §3.4.6：任一步失敗即 dispose 新 server 並保留 latch
	}
	if !published {
		// err == nil 但 Single 已空：新 server 在「發布」與這裡的 Current() 之間
		// 就死了，它自己的 watcher（RunOwnedHandshake 返回後立即啟動）以
		// CompareAndTakeEpoch 搶先取走並 finalize 了那份 generation。此時既沒有
		// 可用的 server 也沒有活著的錄流，**不得清 latch**（清了等於宣告錄流已
		// 復原，但下一次 ensureAppServer 才會重建）；fail loud 讓呼叫端知道這輪
		// 沒有成功。不加這個守衛就會對 nil owner 取 o.Generation → panic。
		return errCodexNotRunning
	}
	a.clearWireLatch()
	return nil
}

// refuseIfCodexLive：受控 replacement／復原的拒絕條件（§3.4.7）——存在 live
// Codex host 或 in-flight turn 一律拒絕，只有 dormant session 不阻擋。
// in-flight turn 先判：它是兩者中較嚴重、訊息也較精確的那一個。
//
// **已知 TOCTOU 窗口（Task 13 review Important-3，帶進 Phase 5）**：本檢查讀的是
// hostsOf（a.mu 下的快照），但 startCodex 只在 ensureAppServer 期間持
// codexServerMu，`startCodexHost`（EnsureThread → publishCodexHost）整段跑在鎖外。
// 因此「正在建立中、尚未 publish 的 codex host」看不到：replacement 可能在該窗口
// 內放行並 terminate 舊 server，讓那筆 EnsureThread 對已死連線失敗。失敗是**可見
// 的**（session 起不來、回錯），不是靜默漏錄；且 latch 情境下新 session 已被
// codexWireGate 擋住，故 RecoverCodexRecording 大致不受影響，暴露面是 B1 的
// RestartCodexServerRecorded。相對於改動前（完全沒有拒絕條件、直接換掉 server）
// 仍是淨改善。收法留給 Phase 5：把 host 建立一併納入 codexServerMu。
func (a *App) refuseIfCodexLive() error {
	hosts := a.hostsOf(contract.ProviderCodex)
	for _, h := range hosts {
		if h.runner != nil && h.runner.ActiveTurnID() != "" {
			return fmt.Errorf("codex 受控 replacement 被拒：session %s 仍有 in-flight turn（§3.4.7）", h.wsid)
		}
	}
	if len(hosts) > 0 {
		return fmt.Errorf("codex 受控 replacement 被拒：仍有 %d 個 live host（§3.4.7）", len(hosts))
	}
	return nil
}

// RecoverCodexRecording：Wails binding 的固定形狀——開交易 → defer 收尾 → 呼叫實作。
// 形狀由 app_binding_surface_test.go 逐項驗證；不得在此插入任何其他敘述
// （含參數驗證與 provider 分支），那會讓一部分分支落在交易之外。
func (a *App) RecoverCodexRecording() error {
	if err := a.beginTxn(); err != nil {
		return err
	}
	defer a.endTxn()
	return a.recoverCodexRecording()
}

// RecoverCodexRecording 是 §3.4.6 recorder error latch 的 in-process 復原入口，
// 同時是 §3.4.7 受控 app-server replacement 的最小方案。
//
// 為什麼它不能被 latch 擋住：latch 的唯一解除條件是「新 generation 的 recorder
// 掛載、handshake 與發布全部成功」，而新 generation 的觸發（新 session、
// ensureAppServer）都在被 latch 擋掉的那些路徑上——復原入口自己再被擋一次，
// latch 就永遠解不開。
//
// 順序：收乾 live host（此處為「確認沒有 live host／in-flight turn」，有就拒絕）
// → terminate → wait → finalize 舊 generation → 配置新 wire_log_id → 起新
// server → 掛 recorder → handshake → 發布；中段由 replaceCodexGeneration 委派
// 給 RunOwnedHandshake。拒絕不改變 latch 狀態。
func (a *App) recoverCodexRecording() error {
	a.codexServerMu.Lock()
	defer a.codexServerMu.Unlock()
	if err := a.refuseIfCodexLive(); err != nil {
		a.audit("codex_wire_recovery_refused", map[string]any{"error": err.Error()})
		return err
	}
	a.wireStep("drain")
	if err := a.replaceCodexGeneration(); err != nil {
		a.audit("codex_wire_recovery_failed", map[string]any{"error": err.Error()})
		return err
	}
	a.audit("codex_wire_recovery_ok", map[string]any{})
	return nil
}

// ---- Codex dispatcher（M3b §3.3；Task 9）----
//
// 共用 codex.Conn 上的每個 s2c frame 都必須被歸屬到唯一的 WSID，否則多 session
// 之間會串線。分流表：
//
//	帳號層廣播  account/login/completed｜account/updated
//	            → 既有語意（auth:status ＋ audit），不進 WSID 路由、不 fail loud
//	server 級廣播 codexBroadcastNotifications（見其 doc）
//	            → workspace lane，不進 WSID 路由、不 fail loud
//	thread-scoped 其餘 ServerNotifications ＋兩種 requestApproval
//	            → codexWSIDFor 歸屬；歸屬不到一律 fail loud
//	未知 method（OnUnknown）
//	            → 帶 identity 則同上；完全不帶 identity 視為 server 級廣播
//
// 「歸屬不到就 fail loud」與「廣播不 fail loud」的界線是刻意的（coordinator
// 2026-08-15 凍結，依 Task 0 live probe 實據）：account/rateLimits/updated 與
// remoteControl/status/changed 在真實 server 上**本來就不帶 threadId**，把它們
// 當成歸屬缺口會讓 app 在正常運作下持續報錯；反過來，本應帶 identity 的 frame
// 一旦歸屬不到，靜默丟棄或猜一個 session 都是資料正確性問題，必須吵。

// codexBroadcastNotifications：server／帳號層的廣播通知——不屬於任何 thread，
// 依定義沒有 threadId。account/rateLimits/updated 與 remoteControl/status/changed
// 由 Task 0 的 live probe 實測確認（`notif_missing_identity_methods`）；後者不在
// codex.ServerNotifications 白名單內，會走 OnUnknown，因此兩條路徑都要查這張表。
var codexBroadcastNotifications = map[string]bool{
	codex.MethodAccountRateLimitsUpdated:   true,
	codex.MethodRemoteControlStatusChanged: true,
}

// codexFrameIdentity：s2c frame 的 identity 欄位。turnId 有兩種 wire 形狀——
// turn/started｜turn/completed 是巢狀的 turn.id，requestApproval 是扁平的 turnId
// （pinned schema 覆核），兩者都要認。
//
// 巢狀形狀刻意委派給 appcore.ParseTurnStarted（TurnTrack.NoteStarted 用的同一份）：
// 兩處解析同一個 wire shape，各寫一份在 shape 變動時必然漂移。
func codexFrameIdentity(params []byte) (threadID, turnID string) {
	threadID, nested := appcore.ParseTurnStarted(params) // threadId ＋ 巢狀 turn.id
	var p struct {
		TurnID string `json:"turnId"`
	}
	_ = json.Unmarshal(params, &p)
	turnID = p.TurnID
	if turnID == "" {
		turnID = nested
	}
	return threadID, turnID
}

// codexWSIDFor：identity → WSID，查找順序 turnId → threadId → pending start。
//
// 第三順位的語意：thread/start｜resume 送出到 response 抵達之間，server 可能先
// 送帶著「client 尚不知道的 threadId」的通知（thread/started 即是），此時前兩個
// 索引必然落空。這個窗口由 codexStartMu 保證至多一筆 pending start，因此「恰好
// 一筆」即可唯一歸屬；出現兩筆以上代表 codexStartMu 的不變量被破壞，寧可回
// false 讓上層 fail loud，也不猜。
//
// **第三順位要求 identity 非空**（review Important）：pending tier 的存在理由是
// 「frame 帶著 client 還不知道的 threadId」——它從來不是為「完全沒有 identity 的
// frame」準備的。少了這個條件，一筆本應帶 identity 卻缺漏的白名單通知（server bug）
// 只要剛好落在 pending 窗口內，就會被靜默塞進「正在啟動的那個 session」，正是凍結
// (1) 後半要 fail loud 的案例；approval 走同一條路徑，後果是核可對話框掛到錯的
// session——本 task 的核心動機形狀。
//
// 已知殘留窗口：pending start 進行中時，一筆來自「剛被 teardown、路由已撤掉的
// 舊 thread」的晚到 frame 會被歸到這筆 pending start。兩者在 wire 上無法區分
// （晚到 frame 帶的就是一個查不到的 threadId），而另一個選項——fail loud——會把
// 正常的 pending start 通知也一起吵掉。窗口只有一次 thread/start 往返、且只影響
// 一筆已結束 session 的殘留事件，取捨後選擇歸屬。
func (a *App) codexWSIDFor(threadID, turnID string) (appcore.WSID, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if turnID != "" {
		if w, ok := a.codexTurnWSID[turnID]; ok {
			return w, true
		}
	}
	if threadID != "" {
		if w, ok := a.codexThreadWSID[threadID]; ok {
			return w, true
		}
	}
	if (threadID != "" || turnID != "") && len(a.codexPendingStarts) == 1 {
		for _, w := range a.codexPendingStarts {
			return w, true
		}
	}
	return "", false
}

// ---- §3.4.3 frame-level 歸屬：wire log 每一筆 frame 的 WSID ----
//
// SegmentSet（§3.4.4）回答「某 WSID 橫跨哪些 generation 的哪些 range」；並行
// session 共用同一條 codex.Conn，那些 range 必然互相涵蓋（closeWireSegment 的
// exclusive 限定詞就是在講這件事）。「重疊 range 裡的**這一個** frame 到底屬於誰」
// 只有 frame-level 歸屬答得出來，兩者不可互相替代。
//
// 判定發生在**寫入當下**（wirelog.WSIDResolver），結果寫進該 frame 自己那一行的
// wsid 欄位，因此 app 重啟後 RebuildFrameIndex 讀得回來——歸屬不是只活在記憶體裡的
// 註記。判不出來就留空、frame 照寫（§3.4.5）。
//
// 三條判定路徑（依 frame 形狀分流，見 resolveWireFrameWSID）：
//
//	response（有 id、無 method）  → 繼承對應 request 的歸屬（wireReqWSID）
//	request（有 id、有 method）   → identity 判定；判到就登記給未來的 response 繼承
//	notification（無 id）         → identity 判定
//
// identity 判定一律走 dispatcher 的同一支 codexWSIDFor（turnId → threadId →
// pending start）。**刻意共用而不另寫一份**：兩份查找表在路由規則變動時必然漂移，
// 而漂移的後果正是「事件送對 session、錄流證據卻歸錯」這種最難察覺的形狀。

// resolveWireFrameWSID 是掛進 wirelog.Generation 的 write-time 歸屬判定。
//
// 併發：由 codex.Conn.record 呼叫——c2s 在送訊息的 goroutine 內（Conn.send）、s2c
// 在 readLoop 內，兩者都不持有 a.mu（repo 既有慣例是「取 a.mu 讀出 conn → 放鎖 →
// 才 Call」，見 forcedShutdown 與 InterruptTurn），所以這裡取 a.mu 不會與送訊息端
// 死鎖。wirelog.Line 也刻意在自己的鎖之外呼叫（見 WSIDResolver doc）。
//
// s2c 的判定順序天然正確：Conn.readLoop 先 record 再 dispatch，所以 turn/completed
// 這一筆 frame 是在 unbindCodexTurn **之前**判定的；反過來，turn/start 的 response
// 是在 unbind 之後才抵達的，那筆靠 wireReqWSID 繼承，不靠 identity。
func (a *App) resolveWireFrameWSID(dir wirelog.Direction, raw []byte) string {
	var f struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params json.RawMessage `json:"params"`
	}
	if err := json.Unmarshal(raw, &f); err != nil {
		return "" // 解不開的 frame 照寫、WSID 留空（§3.4.5），不猜、不丟
	}
	id := strings.TrimSpace(string(f.ID))
	if id == "null" {
		id = ""
	}
	switch {
	case id != "" && f.Method == "":
		// response：id 是**對方**發的 request 的 id，歸屬繼承自那一筆。
		return a.takeWireRequestWSID(oppositeWireDir(dir), id)
	case id != "":
		// request：c2s 的 thread/turn 呼叫、s2c 的兩種 requestApproval。
		w := a.wireIdentityWSID(dir, f.Method, f.Params)
		if w != "" {
			a.rememberWireRequestWSID(dir, id, w)
		}
		return w
	default:
		// notification：沒有 request id，只有 thread／turn identity 能區分。
		return a.wireIdentityWSID(dir, f.Method, f.Params)
	}
}

// wireIdentityWSID：以 frame 的 threadId／turnId 判定歸屬。
//
// thread/start 的 c2s frame 是唯一「屬於某個 session、卻連 threadId 都還沒有」的
// 形狀：thread id 是這一筆請求的**回傳值**。thread/resume 帶 threadId、turn/* 帶
// threadId，都走得到 codexWSIDFor；只有它需要退回 pending start 登記。
//
// 這個退路刻意**只認 thread/start**，不是「c2s 沒有 identity 就歸給 pending」：
// initialize／initialized／account/* 也沒有 identity，它們是連線層的 frame，不屬於
// 任何 session，落在 pending 窗口內就被吞進某個 session 是假證據。
func (a *App) wireIdentityWSID(dir wirelog.Direction, method string, params []byte) string {
	threadID, turnID := codexFrameIdentity(params)
	if w, ok := a.codexWSIDFor(threadID, turnID); ok {
		return string(w)
	}
	if dir == wirelog.DirClientToServer && method == codex.MethodThreadStart {
		if w, ok := a.soleCodexPendingStart(); ok {
			return string(w)
		}
	}
	return ""
}

// soleCodexPendingStart：恰好一筆 pending start 時回傳它（理由與 codexWSIDFor 的
// 第三順位相同：codexStartMu 保證至多一筆，出現兩筆代表不變量已破，寧可不歸屬）。
func (a *App) soleCodexPendingStart() (appcore.WSID, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.codexPendingStarts) != 1 {
		return "", false
	}
	for _, w := range a.codexPendingStarts {
		return w, true
	}
	return "", false
}

// oppositeWireDir：response 的方向 → 它所回應的那筆 request 的方向。
func oppositeWireDir(dir wirelog.Direction) wirelog.Direction {
	if dir == wirelog.DirClientToServer {
		return wirelog.DirServerToClient
	}
	return wirelog.DirClientToServer
}

func wireReqKey(reqDir wirelog.Direction, id string) string { return string(reqDir) + ":" + id }

// rememberWireRequestWSID：登記某筆 request frame 的歸屬，供其 response 繼承。
func (a *App) rememberWireRequestWSID(reqDir wirelog.Direction, id, wsid string) {
	a.wireReqMu.Lock()
	defer a.wireReqMu.Unlock()
	if a.wireReqWSID == nil {
		a.wireReqWSID = map[string]string{}
	}
	a.wireReqWSID[wireReqKey(reqDir, id)] = wsid
}

// takeWireRequestWSID：取出並移除登記（一筆 request 至多一筆 response）。
func (a *App) takeWireRequestWSID(reqDir wirelog.Direction, id string) string {
	a.wireReqMu.Lock()
	defer a.wireReqMu.Unlock()
	k := wireReqKey(reqDir, id)
	w := a.wireReqWSID[k]
	delete(a.wireReqWSID, k)
	return w
}

// resetWireRequestWSID：換 generation 時清空（見 wireReqWSID 欄位 doc）。
func (a *App) resetWireRequestWSID() {
	a.wireReqMu.Lock()
	defer a.wireReqMu.Unlock()
	a.wireReqWSID = map[string]string{}
}

// beginCodexPendingStart／endCodexPendingStart：pending start 登記（見 codexWSIDFor）。
func (a *App) beginCodexPendingStart(w appcore.WSID) uint64 {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.codexPendingStarts == nil {
		a.codexPendingStarts = map[uint64]appcore.WSID{}
	}
	a.codexPendingSeq++
	a.codexPendingStarts[a.codexPendingSeq] = w
	return a.codexPendingSeq
}

func (a *App) endCodexPendingStart(seq uint64) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.codexPendingStarts, seq)
}

// publishCodexHost：把 host 登記進 registry 並同時綁定 threadId → WSID。兩者必須
// 在同一個臨界區完成：分兩次鎖的話，中間抵達的通知會歸屬到 WSID 卻查不到 host
// （turn/completed 因此漏掉 NoteTurnEnded，busy 永久殘留）。
func (a *App) publishCodexHost(h *sessionHost) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.sessionHosts == nil {
		a.sessionHosts = make(map[appcore.WSID]*sessionHost)
	}
	if a.codexThreadWSID == nil {
		a.codexThreadWSID = map[string]appcore.WSID{}
	}
	a.sessionHosts[h.wsid] = h
	if h.threadID != "" {
		a.codexThreadWSID[h.threadID] = h.wsid
	}
}

// bindCodexTurn／unbindCodexTurn：turnId → WSID 的次級索引。thread-scoped frame
// 幾乎都帶 threadId（Task 0 live probe：107 筆通知中 102 筆帶、5 筆是廣播），
// 這層是給「只帶 turnId」的形狀用的，同時讓 turn 收尾能精確定位。
func (a *App) bindCodexTurn(turnID string, w appcore.WSID) {
	if turnID == "" {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.codexTurnWSID == nil {
		a.codexTurnWSID = map[string]appcore.WSID{}
	}
	a.codexTurnWSID[turnID] = w
}

func (a *App) unbindCodexTurn(turnID string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.codexTurnWSID, turnID)
}

// forgetCodexHostRouting：teardown 時撤掉該 host 的全部路由（thread 與它名下的
// turn）。identity check 與 takeHost 同理：同一個 threadId 若已被下一輪 resume
// 綁到別的 WSID，不得誤刪。
func (a *App) forgetCodexHostRouting(h *sessionHost) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if h.threadID != "" && a.codexThreadWSID[h.threadID] == h.wsid {
		delete(a.codexThreadWSID, h.threadID)
	}
	for turnID, w := range a.codexTurnWSID {
		if w == h.wsid {
			delete(a.codexTurnWSID, turnID)
		}
	}
}

// failLoudCodexDispatch：歸屬失敗的唯一出口（audit ＋ workspace lane stream_error）。
// 走 workspace lane 而非某個 session slot：這筆 frame 的 session 正是查不到的那個，
// 隨便挑一個 slot 發就是它要防的那種串線。
// a.manager 在這條路徑上必定非 nil：dispatch 只在 wireCodexConn 之後可達，而
// wireCodexConn 只在 startup 建好 manager 之後才被呼叫。刻意不加 nil guard——
// 同一條路徑上的 emitCodexBroadcast／Manager.Emit 也都沒有，只在其中一處加會讓
// 「哪些地方可能 nil」變成一個沒人說得清的問題。
func (a *App) failLoudCodexDispatch(msg string) {
	a.audit("codex_dispatch_error", map[string]any{"error": msg})
	a.manager.EmitWorkspace(string(contract.KindStreamError), nil, map[string]string{"error": msg})
}

// emitCodexBroadcast：server／帳號層廣播的出口——workspace lane，不碰任何 slot。
func (a *App) emitCodexBroadcast(method string, params json.RawMessage) {
	a.manager.EmitWorkspace(string(contract.KindCodexBroadcast), nil, map[string]any{
		"provider": "codex", "method": method, "params": json.RawMessage(params)})
}

// emitCodexUnknownBroadcast：OnUnknown 的廣播出口——payload 帶**完整 raw frame**。
// 這條路徑上的 frame 連 method／params 都可能解不出來（JSON 壞掉、或既無 id 也無
// method），遷移前的 KindUnknown 事件是保留 raw 的，換到 workspace lane 之後同樣
// 不能把它丟掉，否則故障排查時證據會憑空消失。
func (a *App) emitCodexUnknownBroadcast(raw []byte) {
	a.manager.EmitWorkspace(string(contract.KindCodexBroadcast), nil, map[string]any{
		"provider": "codex", "raw": string(raw)})
}

// dispatchCodexNotification：thread-scoped 通知的分流入口。回傳非 nil 代表本 frame
// 無法歸屬且**本應帶 identity**（呼叫端 fail loud）；廣播類一律回 nil。
func (a *App) dispatchCodexNotification(method string, params json.RawMessage) error {
	switch {
	case method == codex.MethodAccountLoginCompleted || method == codex.MethodAccountUpdated:
		a.emit("auth:status", map[string]any{"provider": "codex",
			"event": method, "payload": string(params)})
		a.audit("codex_auth", map[string]any{"method": method, "params": json.RawMessage(params)})
		return nil
	case codexBroadcastNotifications[method]:
		a.emitCodexBroadcast(method, params)
		return nil
	}
	threadID, turnID := codexFrameIdentity(params)
	w, ok := a.codexWSIDFor(threadID, turnID)
	if !ok {
		return fmt.Errorf("codex: 無法歸屬的 notification %s（threadId=%q turnId=%q）", method, threadID, turnID)
	}
	switch method {
	case codex.MethodTurnStarted:
		a.bindCodexTurn(turnID, w)
		if h := a.hostFor(w); h != nil {
			h.track.NoteStarted(params) // TerminateSession 需要 turnId
		}
	case codex.MethodTurnCompleted:
		if h := a.hostFor(w); h != nil {
			h.track.NoteEnded()
			if h.runner != nil {
				h.runner.NoteTurnEnded(turnID) // 解 busy；不動 recorder（session-scoped 錄流）
			}
		}
		a.unbindCodexTurn(turnID)
	}
	a.noteWSEmitError("emit", w, a.manager.Emit(w, codex.MapEvent(method, params)))
	return nil
}

// dispatchCodexUnknown：OnUnknown 的分流（未列入 codex.ServerNotifications 的通知、
// 或解不開的 frame）。帶 identity 就照 thread-scoped 規則走（歸屬不到 fail loud）；
// 完全不帶 identity 則歸為 server 級廣播——這類 frame 連 method 白名單都不在，host
// 無從判斷它「本應」帶不帶 identity，把它一律當成缺口會製造大量假警報
// （remoteControl/status/changed 正是這個形狀）。
func (a *App) dispatchCodexUnknown(raw []byte) error {
	var f struct {
		Method string          `json:"method"`
		Params json.RawMessage `json:"params"`
	}
	_ = json.Unmarshal(raw, &f)
	if codexBroadcastNotifications[f.Method] {
		a.emitCodexBroadcast(f.Method, f.Params)
		return nil
	}
	threadID, turnID := codexFrameIdentity(f.Params)
	if threadID == "" && turnID == "" {
		a.emitCodexUnknownBroadcast(raw)
		return nil
	}
	w, ok := a.codexWSIDFor(threadID, turnID)
	if !ok {
		return fmt.Errorf("codex: 無法歸屬的 unknown frame（method=%q threadId=%q turnId=%q）",
			f.Method, threadID, turnID)
	}
	a.noteWSEmitError("emit", w, a.manager.Emit(w, contract.Event{Provider: contract.ProviderCodex,
		Kind: contract.KindUnknown, Raw: append([]byte(nil), raw...)}))
	return nil
}

func (a *App) wireCodexConn(conn *codex.Conn) {
	a.mu.Lock()
	a.codexConn = conn
	a.mu.Unlock()
	conn.OnNotification(func(method string, params json.RawMessage) {
		if err := a.dispatchCodexNotification(method, params); err != nil {
			a.failLoudCodexDispatch(err.Error())
		}
		a.checkWireRecorder() // 每筆入站 frame 後取用錄流 latch（見 checkWireRecorder）
	})
	conn.OnUnknown(func(raw []byte) {
		if err := a.dispatchCodexUnknown(raw); err != nil {
			a.failLoudCodexDispatch(err.Error())
		}
		a.checkWireRecorder()
	})
	conn.OnServerRequest(func(method string, params json.RawMessage) (any, error) {
		switch method {
		case codex.MethodCmdExecRequestApproval, codex.MethodFileChangeRequestApproval:
			return a.codexApproval(method, params), nil
		default:
			return nil, fmt.Errorf("unsupported server request %s", method)
		}
	})
}

// codexApproval：核可請求 → 同一 ApprovalDialog → allow=accept / deny=decline；逾時 decline（fail closed）。
//
// M3b §3.3：identity 路由。approval request 的 params 帶 threadId／turnId／itemId
// （pinned schema 兩種 requestApproval 的 required 皆含前二者；fileChange 形態另有
// Task 0 的 live frame 佐證），因此 approval 一律歸屬到提出請求的那個 WSID——原本
// 靠 currentRunner() 取「當前那個」的做法在多 session 下會把核可對話框送到錯的
// session，是 P1 級正確性問題。歸屬不到即 fail loud ＋ fail closed（decline），
// 不猜一個 session。
func (a *App) codexApproval(method string, params json.RawMessage) map[string]string {
	id := fmt.Sprintf("codex-%d", time.Now().UnixNano())
	threadID, turnID := codexFrameIdentity(params)
	w, ok := a.codexWSIDFor(threadID, turnID)
	if !ok {
		a.failLoudCodexDispatch(fmt.Sprintf(
			"codex: 無法歸屬的 approval 請求 %s（threadId=%q turnId=%q）→ decline", method, threadID, turnID))
		a.audit("codex_approval_unattributable",
			map[string]any{"id": id, "method": method, "raw_params": json.RawMessage(params)})
		return map[string]string{"decision": "decline"}
	}
	type codexDecision struct {
		allow  bool
		reason string
	}
	ch := make(chan codexDecision, 1)
	a.registerApproval(id, w, "codex", func(allow bool, reason string) error {
		ch <- codexDecision{allow, reason} // reason（如 Esc 的 "esc"）保留進 envelope
		return nil
	})
	a.audit("codex_approval_request", map[string]any{"id": id, "method": method,
		"wsid": string(w), "raw_params": json.RawMessage(params)})
	a.noteWSEmitError("approval_request", w,
		a.manager.EmitApprovalRequest(w, id, threadID, method, params))
	a.emit("approval:request", map[string]any{
		"id": id, "wsid": string(w), "provider": "codex", "toolName": method, "inputJson": string(params)})
	decision := "decline"
	uiDecision := "deny"
	reason := ""
	select {
	case d := <-ch:
		reason = d.reason
		if d.allow {
			decision, uiDecision = "accept", "allow"
		}
	case <-time.After(approvalTimeout()):
		a.apprMu.Lock()
		delete(a.apprPending, id)
		a.removeApprOrderLocked(id)
		a.apprMu.Unlock()
		uiDecision = "timeout"
		a.audit("codex_approval_timeout", map[string]any{"id": id})
		a.emit("approval:dismiss", map[string]any{"id": id, "wsid": string(w), "cause": "timeout"})
	}
	a.noteWSEmitError("approval_decision", w,
		a.manager.EmitApprovalDecision(w, id, threadID, uiDecision, reason))
	a.audit("codex_approval_decision", map[string]any{"id": id, "decision": decision})
	return map[string]string{"decision": decision}
}

// codexHost：startCodexHost 對長駐 server 的最小依賴（fake wire 測試注入點）。
//
// Task 13 之後只剩 Conn()：Argv()／StderrSnapshot() 原本只服務 session-scoped
// 錄流的 meta，而 §3.4.4 已把 codex 的錄流證據整個移到 connection-wide wire log
// （那份 meta 由 GenerationOwner.FinalizeWith 從 ProbeTarget 取得）。
type codexHost interface {
	Conn() *codex.Conn
}

func (a *App) startCodex(w appcore.WSID, prompt, resume, recordCase, approvalPolicy string) (string, bool, error) {
	// §3.4.6：latch 期間不得再開新的 provider session——那等於在明知錄流已壞的
	// 情況下累積不可稽核的活動。既有 session 的收尾（EndSession／turn 完成）不
	// 經此路徑，受控復原也不經（見 RecoverCodexRecording）。
	if err := a.codexWireGate(); err != nil {
		return "", false, err
	}
	if a.codexHostOverride != nil { // 測試 seam：fake wire 走同一 production 分支
		return a.startCodexHost(w, a.codexHostOverride, prompt, resume, recordCase, approvalPolicy)
	}
	srv, err := a.ensureAppServer()
	if err != nil {
		return "", false, err
	}
	return a.startCodexHost(w, srv, prompt, resume, recordCase, approvalPolicy)
}

// startCodexHost：EnsureThread＋StartTurn bounded synchronous（ctx 30s；turn/start
// response 立即回）。回傳 threadID 供 AcceptSubmit。
//
// M3b §3.3 的發布順序（凍結）：
//
//  1. beginCodexPendingStart：**送出 thread/start 之前**登記。這段窗口內 server 會
//     送帶著 client 尚不知道的 threadId 的通知，pending 登記是它們唯一的歸屬依據。
//     整段 EnsureThread 由 codexStartMu 序列化，保證至多一筆 pending（見 codexWSIDFor）。
//  2. publishCodexHost（EnsureThread 成功後、StartTurn 前）：host 與 threadId → WSID
//     在同一臨界區內生效，首輪事件因此找得到 runner／track——completed-before-response
//     由 ThreadRunner 的 earlyEnded latch 對消，前提正是 handler 這時已能命中 runner。
//  3. pending 登記直到 host publish 完成才解除（defer 順序）：中間沒有「兩個索引都
//     查不到」的空隙。
//
// host 填滿才 publish、publish 後不可變（見 sessionHost 併發規約）：runner／
// threadID 都在 publishCodexHost 之前寫定。StartTurn 失敗即 takeHost rollback，
// registry 不留半成品。
//
// **錄流（§3.4.4，Task 13 凍結）**：這裡**不再** attach 任何 session-scoped
// recorder。一條 codex.Conn 只容許一個 sink，而該 sink 已經是 §3.4.1 的
// connection-wide always-on wire log（由 GenerationOwner 在 handshake 之前掛上、
// 錄到 server 生命終點）；session 若再 attach 一次只會拿到「recording already in
// progress」，整個 session 起不來。recordCase 因此降為 **label**：不控制 recorder
// attach，改掛在該 session 的 []WireSegmentRef view 上（`sessionHost.recordLabel`
// → `codex_wire_segments` 的 label 欄位，§3.4.4 末句的「轉為該 view 的 label」）。
// 起始那筆獨立 audit（codex_record_label）保留：它記的是「這個 session 起手時宣告
// 的 label」，與收尾時附在證據上的那份是不同時點的事實。W6 的「codex resume 以
// JSON-RPC 錄流佐證」改由 wire log 承載——**錨點也換了人守**：舊版是這裡的
// attach 鎖住「送 resume 之前就開錄」，新版由 RunOwnedHandshake 的
// gen_id → start → attach → handshake 順序負責（見 owner_test.go 與
// app_wirelog_latch_test.go 的順序測試）。
func (a *App) startCodexHost(w appcore.WSID, host codexHost, prompt, resume, recordCase, approvalPolicy string) (string, bool, error) {
	conn := host.Conn()
	if approvalPolicy == "" { // M0 驗證定位沿用：commandExecution 一律 requestApproval
		approvalPolicy = "untrusted"
	}
	runner := codex.NewThreadRunner(conn)
	// B1（owner 2026-08-21）：每一輪 turn/start 帶 workspace-write sandbox，否則
	// codex 預設 read-only、approval 的 accept 也放寬不了 sandbox → workspace 內
	// 寫入必然 EPERM（見 docs/spikes/codex-approval-eperm.md）。untrusted 下寫入
	// **仍會出 approval**；workspace 外與網路仍受 sandbox 邊界。thread/start 帶此
	// 欄無效（被靜默忽略），故設在 runner、由每輪 StartTurn 帶出。
	runner.SetTurnSandbox(codex.SandboxWorkspaceWrite)
	if recordCase != "" { // label-only：留下可觀測軌跡，不影響任何錄流行為
		a.audit("codex_record_label", map[string]any{"wsid": string(w), "label": recordCase})
	}

	// §3.4.4 錄流 segment：host 先建、起點先記，兩者都必須早於 thread/start 送出
	// （見 beginWireSegment 的 doc）。h 在 publishCodexHost 之前只有本 goroutine
	// 看得到，threadID 補上去仍符合「publish 前寫定」的規約。
	h := &sessionHost{wsid: w, provider: contract.ProviderCodex, sockIndex: -1,
		runner: runner, recordLabel: recordCase}
	a.beginWireSegment(h, conn) // generation 由本 session 的 conn 決定，不讀全域 a.wireGen

	// pending start 窗口：登記 → 送 thread/start｜resume → response 抵達 → host
	// publish 完成才解除（見函式 doc 的發布順序）。codexStartMu 讓同一時間至多
	// 一筆 pending，pending 歸屬因此唯一。
	a.codexStartMu.Lock()
	pendingSeq := a.beginCodexPendingStart(w)
	pendingDone := false
	endPending := func() {
		if !pendingDone {
			pendingDone = true
			a.endCodexPendingStart(pendingSeq)
			a.codexStartMu.Unlock()
		}
	}
	defer endPending()

	// 30s 預算在**取得鎖之後**才起算（review Minor）：建在 Lock 之前的話，第二筆
	// start 在鎖上等前一筆 EnsureThread 的時間會全數從自己的預算扣掉，可能連
	// thread/start 都還沒送出就 context deadline exceeded——有界但訊息誤導。
	ctx, cancel := context.WithTimeout(a.ctx, 30*time.Second)
	defer cancel()

	threadID, err := runner.EnsureThread(ctx, resume, approvalPolicy)
	if err != nil {
		// session 起不來，但 thread/start｜resume 那幾筆 frame 已經進了 wire log
		// ——證據照留（失敗的嘗試同樣要可稽核，比照失敗 generation 仍保留
		// wire_log_id 與收尾證據）。
		a.closeWireSegment(h)
		return "", false, err
	}

	h.threadID = threadID
	a.publishCodexHost(h) // 發布：首輪事件的 handler ownership（host ＋ threadId 路由）
	endPending()          // host 已可經 threadId 命中：pending 窗口到此為止

	_, alreadyEnded, err := runner.StartTurn(ctx, prompt)
	if err != nil {
		a.takeHost(h) // rollback：registry 不留半成品
		a.forgetCodexHostRouting(h)
		a.closeWireSegment(h) // 同上：已寫進 wire log 的 frame 仍要歸屬得到
		return "", false, err
	}

	// init envelope（M0 行為保留）：UI 的 sessionId／taskId 來源。此刻 submit
	// 仍 pending → 進 queue，Accept 後依序 flush（user → waiting → init）。
	a.noteWSEmitError("emit", w, a.manager.Emit(w, contract.Event{
		Provider: contract.ProviderCodex, Kind: contract.KindInit,
		SessionID: threadID, Raw: fmt.Appendf(nil, `{"threadId":%q}`, threadID)}))

	// 舊版在這裡起一條 goroutine 等 conn.Done() 收尾 session 錄流；§3.4.4 之後
	// codex 已無 session-scoped 錄流，而 wire EOF（server 死亡）的收尾由
	// GenerationOwner 的 WatchGeneration reaper 負責（§3.4.2），不需要 per-session
	// 的第二個 watcher。
	return threadID, alreadyEnded, nil
}

// codexTeardown：長駐 server 不關（其他 session 還在用同一條 conn）；
// lease.Finalize(Exited=false) 收錄流、撤掉該 host 的路由與 registry 登記，
// 再發 session:done。
//
// take-then-dispose（見 dropHost doc）：先 takeHost 取出——此後沒有新讀者能拿到
// 這個 host——才撤路由與 finalize；順序反過來的話，dispatcher 可能剛好把一個
// frame 路由到一個 lease 已經 finalize 的 host。
//
// host 為 nil：**仍發 session:done**（與 Task 9 之前的 codexTeardown(nil lease)
// 逐字一致）。review 指出這是 UI 可見行為、不在凍結清單內，裁決要求二選一，這裡
// 選「恢復發送」——這條路徑的唯一可達形狀是「Manager slot 仍 phaseActive、但 host
// 已不在 registry」（EndSessionFlow 只在 BeginEndSession 成功時才呼叫 teardown）。
// 那正是 UI 最需要 session:done 的時刻：不發的話，收尾流程會把 slot 收回 idle，
// 而前端那個 session 永遠停在「執行中」。沒有 host 就沒有 lease／track 可收，
// 因此只發事件、回 nil。
// w 只服務 h == nil 的分支（那條路徑沒有 host 可問 WSID）；h != nil 時一律用
// h.wsid。兩者恆等——全部呼叫端傳的 w 都是取得該 host 的同一個 WSID（`hostFor(w)`
// 或 `h.wsid` 本身），host registry 也以 WSID 為 key，不可能取到別人的 host。
func (a *App) codexTeardown(w appcore.WSID, h *sessionHost) error {
	if h == nil {
		a.emitCodexSessionDone(w, "")
		return nil
	}
	a.takeHost(h)
	a.clearPendingParkCleanup(h.wsid, h)
	a.forgetCodexHostRouting(h)
	h.track.NoteEnded()
	// §3.4.4：session 級錄流證據在這裡落盤——收尾點正是 frame range 的尾界。
	// 排在 takeHost 之後：此後沒有新讀者能拿到這個 host，也就不會再有新的 frame
	// 被歸屬到它。
	a.closeWireSegment(h)
	// §3.4.4 之後 codex 已無 session-scoped 錄流可 finalize（lease 只由
	// startClaude 寫入），這裡因此沒有 recorder 錯誤可回報。簽名保留 error 是
	// EndSessionFlow 的 teardown 契約要求。
	a.emitCodexSessionDone(h.wsid, "")
	return nil
}

// emitCodexSessionDone：codex 收尾的 UI 事件（長駐 server 不隨 session 退出，
// 因此 processStillRunning 恆為 true、stderr 取 live snapshot）。
func (a *App) emitCodexSessionDone(w appcore.WSID, recorderErr string) {
	stderr := ""
	if srv, serr := a.currentAppServer(); serr == nil {
		stderr = srv.StderrSnapshot()
	}
	a.emit("session:done", map[string]any{"provider": "codex", "wsid": string(w),
		"processStillRunning": true, "stderrTail": stderr, "recorderError": recorderErr})
}

// RestartCodexServerRecorded：Wails binding 的固定形狀——開交易 → defer 收尾 → 呼叫實作。
// 形狀由 app_binding_surface_test.go 逐項驗證；不得在此插入任何其他敘述
// （含參數驗證與 provider 分支），那會讓一部分分支落在交易之外。
func (a *App) RestartCodexServerRecorded(recordCase string) error {
	if err := a.beginTxn(); err != nil {
		return err
	}
	defer a.endTxn()
	return a.restartCodexServerRecorded(recordCase)
}

// RestartCodexServerRecorded：B1 受控重啟 probe。
//
// M3b §3.4 之後它與 RecoverCodexRecording 是同一件事的兩個入口，共用
// replaceCodexGeneration：錄流不再是 probe-scoped（原本成功前會 StopRecording ＋
// CloseWith），而是交棒給 connection-level 的 always-on wire log，錄到該 server
// 終止為止。recordCase 因此**只剩 label**（進 audit），不再控制 recorder attach
// （§3.4.4）；拒絕條件與復原入口相同（§3.4.7：live host／in-flight turn 一律拒絕）。
func (a *App) restartCodexServerRecorded(recordCase string) error {
	a.codexServerMu.Lock()
	defer a.codexServerMu.Unlock()
	if err := a.refuseIfCodexLive(); err != nil {
		a.audit("codex_probe_refused", map[string]any{"case": recordCase, "error": err.Error()})
		return err
	}
	a.wireStep("drain")
	if err := a.replaceCodexGeneration(); err != nil {
		a.audit("codex_probe_failed", map[string]any{"case": recordCase, "error": err.Error()})
		return err
	}
	a.audit("codex_probe_ok", map[string]any{"case": recordCase})
	return nil
}
