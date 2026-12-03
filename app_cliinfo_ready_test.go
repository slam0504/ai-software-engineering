package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/slam0504/sdlc-workbench/internal/singleinstance"
)

// ---- CLIInfo ready 契約（spec: docs/superpowers/specs/2026-08-25-cliinfo-late-connect-design.md）----
//
// ready ＝ 唯一 startup owner 對快照的寫入已全部完成（owner 函式主體已返回）。
// 這裡守 §4 的 Go 測試格：ready 的四個時序格、事件恰發布一次、以及單一
// finalizer 的凍結順序（ready 旗標 → emit → endStartupLifecycle）。

// TestCLIInfoReadyFollowsStartupOwnerLifecycle（格 1＋2）
//
// startup 停在欄位發布中途（owner 未終止）：ready 必須回 "false"——呼叫端此刻
// 拿到的空欄位是「還沒定案」，不是「定案了就是空」。owner 收斂後同一個呼叫必須
// 回 "true"。
//
// 預期紅：CLIInfo 回傳 map 沒有 ready key（實得 ""）。
func TestCLIInfoReadyFollowsStartupOwnerLifecycle(t *testing.T) {
	a := auditLifecycleApp(t)
	a.emitUI = func(string, any) {}
	paused, release := make(chan struct{}), make(chan struct{})
	a.hookStartupPublish = func() {
		close(paused)
		<-release
	}
	done := make(chan struct{})
	go func() { a.startup(context.Background()); close(done) }()
	t.Cleanup(func() { a.shutdown(context.Background()) })

	<-paused
	if got := a.CLIInfo()["ready"]; got != "false" {
		t.Fatalf(`startup 進行中 ready 必須是 "false"，實得 %q`, got)
	}
	close(release)
	<-done
	if got := a.CLIInfo()["ready"]; got != "true" {
		t.Fatalf(`startup owner 收斂後 ready 必須是 "true"，實得 %q`, got)
	}
}

// TestCLIInfoReadyTrueWhenMigrationBlocked（格 3）
//
// migration 無法判定權威 → startup 提前返回、一個 state binding 都不開。ready
// 仍必須定案為 "true"：ready 表示「值已定案」，不是「一切健康」；晚連線者不能
// 因為 startup 被擋就永遠等不到 ready。
func TestCLIInfoReadyTrueWhenMigrationBlocked(t *testing.T) {
	a := auditLifecycleApp(t)
	a.emitUI = func(string, any) {}
	seedLegacyEscalation(t, legacyDirOf(a), "legacy-side")
	seedLegacyEscalation(t, a.stateDir, "current-side")

	a.startup(context.Background())
	t.Cleanup(func() { a.shutdown(context.Background()) })

	if a.wsReg != nil {
		t.Fatal("測試前提不成立：migration 衝突必須真的擋下 startup")
	}
	if got := a.CLIInfo()["ready"]; got != "true" {
		t.Fatalf(`migration 被擋的 startup 也必須定案 ready="true"，實得 %q`, got)
	}
}

// TestCLIInfoReadyTrueWhenLeaseBlocked（格 4）
//
// lease 被另一個持有者占住 → startup 在 openStateWriters 之前就提前返回。
// 同格 3：ready 仍必須定案為 "true"。
func TestCLIInfoReadyTrueWhenLeaseBlocked(t *testing.T) {
	a := auditLifecycleApp(t)
	a.emitUI = func(string, any) {}
	l, err := singleinstance.Acquire(a.stateDir)
	if err != nil {
		t.Fatalf("測試前提：先占住 lease 失敗：%v", err)
	}
	t.Cleanup(func() { _ = l.Release() })

	a.startup(context.Background())
	t.Cleanup(func() { a.shutdown(context.Background()) })

	if a.registry != nil || a.manager != nil {
		t.Fatal("測試前提不成立：lease 被占時 startup 必須被擋、不得開 writer")
	}
	if got := a.CLIInfo()["ready"]; got != "true" {
		t.Fatalf(`lease 被擋的 startup 也必須定案 ready="true"，實得 %q`, got)
	}
}

// TestCLIReadyEventPublishedExactlyOncePerOwner
//
// cli-ready 事件的發布權只屬於唯一 startup owner：完整跑完的 owner 恰發布一次；
// 之後被拒的 startup 呼叫（ownership 不成立）一次都不得發布。
func TestCLIReadyEventPublishedExactlyOncePerOwner(t *testing.T) {
	a := auditLifecycleApp(t)
	count := 0
	a.emitUI = func(name string, _ any) {
		if name == "workbench:cli-ready" {
			count++
		}
	}
	a.startup(context.Background())
	t.Cleanup(func() { a.shutdown(context.Background()) })
	if count != 1 {
		t.Fatalf("startup owner 必須恰發布一次 cli-ready，實得 %d 次", count)
	}

	a.startup(context.Background()) // 被拒：ownership 已用掉
	if count != 1 {
		t.Fatalf("被拒的 startup 不得發布 cli-ready，實得 %d 次", count)
	}
}

// TestCLIReadyEventOrderContract（finalizer 凍結順序）
//
// 單一 defer 閉包內的順序是契約：①同鎖落 ready 旗標 → ②emit → ③
// endStartupLifecycle。在注入的 emitUI（＝②的當下）驗兩個邊界：
//   - ①→②：此刻 CLIInfo 必須已回 ready="true"（mutation：旗標晚於 emit 落地，紅）。
//   - ②→③：此刻 startup lifecycle 必須仍在 running（mutation：
//     endStartupLifecycle 提前到 emit 之前，紅）。
func TestCLIReadyEventOrderContract(t *testing.T) {
	a := auditLifecycleApp(t)
	seen := false
	var readyAtEmit string
	var runningAtEmit bool
	a.emitUI = func(name string, _ any) {
		if name != "workbench:cli-ready" {
			return
		}
		seen = true
		readyAtEmit = a.CLIInfo()["ready"]
		a.shutMu.Lock()
		runningAtEmit = a.startupRunning
		a.shutMu.Unlock()
	}

	a.startup(context.Background())
	t.Cleanup(func() { a.shutdown(context.Background()) })

	if !seen {
		t.Fatal("測試前提不成立：owner 收斂時必須發布 cli-ready")
	}
	if readyAtEmit != "true" {
		t.Fatalf(`順序①→②被破壞：emit 當下 CLIInfo 必須已回 ready="true"，實得 %q`, readyAtEmit)
	}
	if !runningAtEmit {
		t.Fatal("順序②→③被破壞：emit 當下 startup lifecycle 必須仍在 running——" +
			"owner 的收斂訊號（endStartupLifecycle）要在事件之後，shutdown 才不會與 ready 發布交錯")
	}
}

// ---- B3b-ready：ReadyAck 契約（docs/architecture/pre-m4-readiness-backlog.md lines 287–293）----

type readyAckAuditRecord struct {
	TS   string            `json:"ts"`
	Kind string            `json:"kind"`
	Data map[string]string `json:"data"`
}

func frontendReadyAuditRecords(t *testing.T, a *App) []readyAckAuditRecord {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(a.stateDir, "audit.jsonl"))
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		t.Fatal(err)
	}
	var out []readyAckAuditRecord
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if line == "" {
			continue
		}
		var rec readyAckAuditRecord
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("audit.jsonl line malformed: %v (%s)", err, line)
		}
		if rec.Kind == "frontend_ready" {
			out = append(out, rec)
		}
	}
	return out
}

func TestReadyAckBindingIsThinWrapperAndNotStartupSafe(t *testing.T) {
	_, files, info, pkg := typeCheckProductionPackage(t)
	appType := namedType(t, pkg, "App")
	methods := appMethodsByName(files, info, appType)
	fd := methods["ReadyAck"]
	if fd == nil {
		t.Fatal("找不到 binding ReadyAck")
	}
	if why := thinWrapperViolationTyped(fd, methods, methodSignature(info, fd)); why != "" {
		t.Fatalf("ReadyAck 不是合格的薄包裝：%s", why)
	}
	if startupSafeBindings["ReadyAck"] != "" {
		t.Fatal("ReadyAck 不得列入 startupSafeBindings")
	}
	if len(startupSafeBindings) != 1 || startupSafeBindings["CLIInfo"] == "" {
		t.Fatalf("startupSafeBindings 必須維持只有 CLIInfo：%v", startupSafeBindings)
	}
}

func TestReadyAckRejectedByLifecycle(t *testing.T) {
	// phaseInitializing（尚未進入 phaseReady）
	initApp := auditLifecycleApp(t)
	initApp.startupData.publishReady()
	if err := initApp.ReadyAck(); err == nil {
		t.Fatal("phaseInitializing 時 ReadyAck 必須被 beginTxn 拒絕")
	}
	if recs := frontendReadyAuditRecords(t, initApp); len(recs) != 0 {
		t.Fatalf("被拒的 ReadyAck 不得寫入 frontend_ready，實得 %d", len(recs))
	}

	// phaseBlocked
	blockedApp := auditLifecycleApp(t)
	blockedApp.startupData.publishReady()
	blockedApp.blockStateBindings("migration blocked")
	if err := blockedApp.ReadyAck(); err == nil {
		t.Fatal("phaseBlocked 時 ReadyAck 必須被 beginTxn 拒絕")
	}
	if recs := frontendReadyAuditRecords(t, blockedApp); len(recs) != 0 {
		t.Fatalf("phaseBlocked 時不得寫入 frontend_ready，實得 %d", len(recs))
	}

	// phaseShuttingDown
	shutApp, _ := newTestApp(t)
	enableAudit(t, shutApp)
	shutApp.publishWorkspace(shutApp.workspaceDir, "env")
	shutApp.startupData.publishReady()
	shutApp.setPhase(phaseShuttingDown)
	if err := shutApp.ReadyAck(); err == nil {
		t.Fatal("phaseShuttingDown 時 ReadyAck 必須被 beginTxn 拒絕")
	}
	if recs := frontendReadyAuditRecords(t, shutApp); len(recs) != 0 {
		t.Fatalf("phaseShuttingDown 時不得寫入 frontend_ready，實得 %d", len(recs))
	}
}

func TestReadyAckRejectedWhenSnapshotNotReady(t *testing.T) {
	a, _ := newTestApp(t) // phaseReady，但 startupData.ready 仍為 false
	enableAudit(t, a)
	a.publishWorkspace(a.workspaceDir, "env")

	if err := a.ReadyAck(); err == nil {
		t.Fatal("snapshot.ready != true 時 ReadyAck 必須 fail closed")
	}
	if recs := frontendReadyAuditRecords(t, a); len(recs) != 0 {
		t.Fatalf("snapshot 未就緒時不得寫入 frontend_ready，實得 %d", len(recs))
	}

	// snapshot 定案後，先前失敗不得 latch，後續合法呼叫必須成功
	a.startupData.publishReady()
	if err := a.ReadyAck(); err != nil {
		t.Fatalf("snapshot 就緒後 ReadyAck 必須成功：%v", err)
	}
	if recs := frontendReadyAuditRecords(t, a); len(recs) != 1 {
		t.Fatalf("snapshot 就緒後應寫入 1 筆 frontend_ready，實得 %d", len(recs))
	}
}

func TestReadyAckAuditFailureDoesNotLatchAndAllowsRetry(t *testing.T) {
	// 情境 A：auditF == nil（auditUnavailable 與 auditReady 兩種狀態都必須拒絕且不 latch）
	a, _ := newTestApp(t)
	a.publishWorkspace(a.workspaceDir, "env")
	a.startupData.publishReady()

	if err := a.ReadyAck(); err == nil {
		t.Fatal("auditUnavailable + auditF == nil 時 ReadyAck 必須回傳錯誤")
	}
	if recs := frontendReadyAuditRecords(t, a); len(recs) != 0 {
		t.Fatalf("audit 不可用時不得寫入 frontend_ready，實得 %d", len(recs))
	}

	a.auditMu.Lock()
	a.auditState = auditReady
	a.auditF = nil
	a.auditMu.Unlock()
	if err := a.ReadyAck(); err == nil {
		t.Fatal("auditReady + auditF == nil 時 ReadyAck 必須回傳錯誤")
	}
	if recs := frontendReadyAuditRecords(t, a); len(recs) != 0 {
		t.Fatalf("auditF == nil 時不得寫入 frontend_ready，實得 %d", len(recs))
	}

	// 情境 B：auditF 開成唯讀（寫入失敗）
	auditPath := filepath.Join(a.stateDir, "audit.jsonl")
	if err := os.WriteFile(auditPath, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	ro, err := os.Open(auditPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ro.Close() })
	a.auditMu.Lock()
	a.auditF = ro
	a.auditState = auditReady
	a.auditMu.Unlock()

	if err := a.ReadyAck(); err == nil {
		t.Fatal("audit 寫入失敗時 ReadyAck 必須回傳錯誤")
	}
	if recs := frontendReadyAuditRecords(t, a); len(recs) != 0 {
		t.Fatalf("audit 寫入失敗時不得產生 frontend_ready，實得 %d", len(recs))
	}

	// 恢復可寫 audit writer 後仍可重試成功（前兩次失敗沒有 latch）
	enableAudit(t, a)
	if err := a.ReadyAck(); err != nil {
		t.Fatalf("audit 恢復後重試 ReadyAck 必須成功：%v", err)
	}
	if recs := frontendReadyAuditRecords(t, a); len(recs) != 1 {
		t.Fatalf("重試成功後應恰好有 1 筆 frontend_ready，實得 %d", len(recs))
	}

	// 情境 C：寫入失敗後若已進入 shutdown，重試仍被 beginTxn 拒絕
	b, _ := newTestApp(t)
	b.publishWorkspace(b.workspaceDir, "env")
	b.startupData.publishReady()
	if err := b.ReadyAck(); err == nil {
		t.Fatal("前提：auditF == nil 時必須失敗")
	}
	b.setPhase(phaseShuttingDown)
	enableAudit(t, b)
	if err := b.ReadyAck(); err == nil {
		t.Fatal("shutdown 中不得允許重試 ReadyAck（必須由 beginTxn 拒絕）")
	}
	if recs := frontendReadyAuditRecords(t, b); len(recs) != 0 {
		t.Fatalf("shutdown 被拒後不得寫入 frontend_ready，實得 %d", len(recs))
	}
}

func TestReadyAckSucceedsOnceAndIsIdempotentSequentiallyAndConcurrently(t *testing.T) {
	a, _ := newTestApp(t)
	enableAudit(t, a)
	a.publishWorkspace(a.workspaceDir, "env")
	a.startupData.publishReady()

	if err := a.ReadyAck(); err != nil {
		t.Fatalf("首次 ReadyAck 失敗：%v", err)
	}
	// 連續重複呼叫回 idempotent success
	for i := range 3 {
		if err := a.ReadyAck(); err != nil {
			t.Fatalf("重複 ReadyAck #%d 失敗：%v", i+1, err)
		}
	}

	// 併發呼叫也必須全部回 nil 且不重複寫入
	const workers = 16
	start := make(chan struct{})
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			errs <- a.ReadyAck()
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("併發 ReadyAck 必須回 idempotent success，實得錯誤：%v", err)
		}
	}

	if recs := frontendReadyAuditRecords(t, a); len(recs) != 1 {
		t.Fatalf("同一 lifecycle 內 audit 必須恰好只有 1 筆 frontend_ready，實得 %d", len(recs))
	}
}

func TestReadyAckEmitsBackendDerivedFields(t *testing.T) {
	a, _ := newTestApp(t)
	enableAudit(t, a)
	// 設定與 snapshot 不同的裸欄位，證明 readyAck 只取 startupSnapshot() 的後端資料
	a.workspaceDir = "/untrusted/raw-workspace"
	a.workspaceSrc = "untrusted"
	a.publishWorkspace("/snap/ws", "env")
	a.publishToolsDir("/snap/tools", "bundle")
	a.noteStartupWarning("minor-warning")
	a.startupData.publishReady()

	if err := a.ReadyAck(); err != nil {
		t.Fatalf("ReadyAck 失敗：%v", err)
	}
	recs := frontendReadyAuditRecords(t, a)
	if len(recs) != 1 {
		t.Fatalf("預期 1 筆 frontend_ready，實得 %d", len(recs))
	}
	rec := recs[0]
	ts, err := time.Parse(time.RFC3339Nano, rec.TS)
	if err != nil {
		t.Fatalf("frontend_ready ts 必須為 RFC3339Nano：%q (%v)", rec.TS, err)
	}
	if !strings.HasSuffix(rec.TS, "Z") || ts.Location() != time.UTC {
		t.Fatalf("frontend_ready ts 必須為 UTC：%q", rec.TS)
	}
	want := map[string]string{
		"workspace":        "/snap/ws",
		"workspace_source": "env",
		"startup_error":    "minor-warning",
		"tools_dir":        "/snap/tools",
		"tools_source":     "bundle",
	}
	for k, wantVal := range want {
		if got := rec.Data[k]; got != wantVal {
			t.Errorf("frontend_ready.data[%q] = %q, want %q", k, got, wantVal)
		}
	}
	if len(rec.Data) != len(want) {
		t.Errorf("frontend_ready.data 欄位集合 = %v, want %v", rec.Data, want)
	}
}

func allAuditRecords(t *testing.T, a *App) []readyAckAuditRecord {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(a.stateDir, "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var out []readyAckAuditRecord
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if line == "" {
			continue
		}
		var rec readyAckAuditRecord
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("audit.jsonl line malformed: %v (%q)", err, line)
		}
		out = append(out, rec)
	}
	return out
}

func TestReadyAckRollbackWhenSyncFailsAndRetrySucceedsOnce(t *testing.T) {
	a, _ := newTestApp(t)
	enableAudit(t, a)
	a.publishWorkspace(a.workspaceDir, "env")
	a.startupData.publishReady()

	a.audit("startup", map[string]any{"marker": "before-sync-fail"})
	auditPath := filepath.Join(a.stateDir, "audit.jsonl")
	priorRaw, err := os.ReadFile(auditPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(priorRaw) == 0 {
		t.Fatal("測試前提不成立：既有 audit 紀錄不可為空")
	}

	syncSawWrittenBytes := false
	a.hookAuditErrSync = func(f *os.File) error {
		info, serr := f.Stat()
		if serr != nil {
			t.Fatalf("hookAuditErrSync Stat 失敗：%v", serr)
		}
		syncSawWrittenBytes = info.Size() > int64(len(priorRaw))
		return errors.New("injected sync failure")
	}

	if err := a.ReadyAck(); err == nil {
		t.Fatal("Sync() 失敗時 ReadyAck 必須回傳錯誤")
	}
	if !syncSawWrittenBytes {
		t.Fatal("測試前提不成立：Sync() 必須發生在實際寫入位元組之後")
	}
	afterFailRaw, err := os.ReadFile(auditPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(afterFailRaw) != string(priorRaw) {
		t.Fatalf("Sync() 失敗後必須回滾至原長度且保留既有紀錄：\ngot:  %q\nwant: %q", afterFailRaw, priorRaw)
	}
	if recs := frontendReadyAuditRecords(t, a); len(recs) != 0 {
		t.Fatalf("Sync() 失敗後不得留下 frontend_ready，實得 %d", len(recs))
	}

	// 恢復 Sync 後重試應成功，且恰好只有 1 筆 frontend_ready、既有紀錄完好無損
	a.hookAuditErrSync = nil
	if err := a.ReadyAck(); err != nil {
		t.Fatalf("Sync() 恢復後重試 ReadyAck 失敗：%v", err)
	}
	if err := a.ReadyAck(); err != nil {
		t.Fatalf("重試成功後重複 ReadyAck 必須回 idempotent success：%v", err)
	}

	all := allAuditRecords(t, a)
	if len(all) != 2 {
		t.Fatalf("預期共有 2 筆 audit（1 startup + 1 frontend_ready），實得 %d：%v", len(all), all)
	}
	if all[0].Kind != "startup" || all[0].Data["marker"] != "before-sync-fail" {
		t.Fatalf("既有 startup audit 紀錄受損：%v", all[0])
	}
	if all[1].Kind != "frontend_ready" {
		t.Fatalf("第 2 筆必須為 frontend_ready，實得 %v", all[1])
	}
	if recs := frontendReadyAuditRecords(t, a); len(recs) != 1 {
		t.Fatalf("重試成功後必須恰好只有 1 筆 frontend_ready，實得 %d", len(recs))
	}
}

func TestReadyAckRollbackWhenPartialWriteFailsAndRetrySucceedsOnce(t *testing.T) {
	a, _ := newTestApp(t)
	enableAudit(t, a)
	a.publishWorkspace(a.workspaceDir, "env")
	a.startupData.publishReady()

	a.audit("startup", map[string]any{"marker": "before-partial-fail"})
	auditPath := filepath.Join(a.stateDir, "audit.jsonl")
	priorRaw, err := os.ReadFile(auditPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(priorRaw) == 0 {
		t.Fatal("測試前提不成立：既有 audit 紀錄不可為空")
	}

	a.hookAuditErrWrite = func(f *os.File, p []byte) error {
		if len(p) <= 7 {
			t.Fatalf("測試前提不成立：payload 太短 (%d bytes)", len(p))
		}
		if _, werr := f.Write(p[:7]); werr != nil {
			return werr
		}
		return errors.New("injected partial write failure")
	}

	if err := a.ReadyAck(); err == nil {
		t.Fatal("部分寫入失敗時 ReadyAck 必須回傳錯誤")
	}
	afterFailRaw, err := os.ReadFile(auditPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(afterFailRaw) != string(priorRaw) {
		t.Fatalf("部分寫入失敗後必須截斷回滾並保留既有紀錄：\ngot:  %q\nwant: %q", afterFailRaw, priorRaw)
	}
	if recs := frontendReadyAuditRecords(t, a); len(recs) != 0 {
		t.Fatalf("部分寫入失敗後不得留下 frontend_ready，實得 %d", len(recs))
	}

	// 恢復寫入後重試應成功，audit.jsonl 保持合法 JSONL 且恰好只有 1 筆 frontend_ready
	a.hookAuditErrWrite = nil
	if err := a.ReadyAck(); err != nil {
		t.Fatalf("寫入恢復後重試 ReadyAck 失敗：%v", err)
	}

	all := allAuditRecords(t, a)
	if len(all) != 2 {
		t.Fatalf("預期共有 2 筆合法 JSONL（1 startup + 1 frontend_ready），實得 %d：%v", len(all), all)
	}
	if all[0].Kind != "startup" || all[0].Data["marker"] != "before-partial-fail" {
		t.Fatalf("既有 startup audit 紀錄受損：%v", all[0])
	}
	if all[1].Kind != "frontend_ready" {
		t.Fatalf("第 2 筆必須為 frontend_ready，實得 %v", all[1])
	}
	if recs := frontendReadyAuditRecords(t, a); len(recs) != 1 {
		t.Fatalf("重試成功後必須恰好只有 1 筆 frontend_ready，實得 %d", len(recs))
	}
}
