# 交接紀錄：wave2-track-d-p2-d2a-audit-chain

- **目前狀態**：待複審（r2 已修正 Codex r1 兩項 P2，分支：`feat/wave2-track-d-p2-d2a-audit-chain`，最新 SHA：`13891df2bd639ac056edee2b37b76ee6dfa92d58`，前版 SHA：`05275669a935ebd9d73602efa15c40fc9c0ac248`）
- **基準起點**：`wave2-track-d-base-v1`（`6efa3171d79992db3ef3bbb2cc9bdf358200c20f`）
- **相關連結**：規劃書 `docs/superpowers/plans/2026-12-05-wave2-track-d.md`（tag `wave2-track-d-plan-v1`）｜ 票單 `wave2-track-d-plan-v1` ｜ 審查紀錄 [review-p2-r1.md](/Users/eason/playground/project/ai-software-engineering-records/wave2-track-d/review-p2-r1.md)

## 1. 已做的決定
- **技術方案（D2a）**：從唯讀參考來源提取無金鑰 SHA-256 逐行雜湊鏈實作（`internal/audit/chain.go`、`internal/audit/chain_test.go`）與邊界文件（`docs/architecture/d2a-audit-tamper-evident-boundaries.md`，第 70 行對齊 PR #49 拆分調整為 `app.go`、`app_lifecycle.go` 及 `app_taskrun.go`），並於 `openStateWriters`（`app_lifecycle.go`）在開啟 `audit.jsonl` 時呼叫 `audit.ResumeChainFromFile` 初始化 `a.auditChain`（失敗即 `noteStartupBlocker` fail closed）。
- **`auditErr` × B3b-ready 回滾與 chain 原子性**：在 `app.go` 新增 `auditSyncTxWriter`，將 `a.auditF.Stat`、`Write`（含 `hookAuditErrWrite`）、`Sync`（含 `hookAuditErrSync`）與失敗時 `Truncate(origSize)` + `Seek(origSize, io.SeekStart)` 封裝為傳給 `a.auditChain.AppendEventAt` 的 `io.Writer`。因 `ChainWriter.AppendJSON` 僅在 `w.Write` 回傳 `(len(out), nil)` 後才推進 `seq` 與 `lastHash`，寫入或 `Sync` 失敗回滾時 `auditChain` 狀態絕不前進，確保 `ReadyAck` 重試時雜湊鏈連續不中斷。
- **D4 / D3 隔離與前端 binding 表面**：僅移植 `AuditVerifyResultDTO`、`VerifyAuditLog()`、`verifyAuditLog()` 與對應前端 Wails binding／TS 型別／`bindings.ts`／mock 測試檔；不含任何 D4（`Admission*`）或 D3 程式碼，未修改 `pre-m4-readiness-backlog.md`。
- **回歸測試補強**：於 `app_taskrun_test.go` 拆出僅含 D2a 的 `TestVerifyAuditLog_D2a`，移植 `TestAuditFailClosedOnCorruptChain_D2a`，並新增 `TestReadyAckRollbackPreservesAuditChainAndVerifyFile_D2a`（驗證 sync/partial-write 失敗回滾後鏈狀態不變，重試後通過 `audit.VerifyFile` 與 `VerifyAuditLog`）及 `TestAuditOpenStateWritersFailsClosedOnCorruptChain_D2a`。
- **r2 審查修正（Codex r1 P2 × 2）**：
  - **續寫尾行缺少 `\n` fail-closed（`internal/audit/chain.go`、`internal/audit/chain_test.go`、`app_taskrun_test.go`）**：`verifyReader` 改為同時追蹤 `trailingNewlineOK`（非空串流最後一筆須以 `'\n'` 結尾），維持 `VerifyFile`/`VerifyReader` 既有驗證語意，並由 `ResumeChainFromReader`/`ResumeChainFromFile` 嚴格拒絕未以 `'\n'` 結尾的非空記錄（回傳 `*VerifyError` 包裝 `ErrMalformedJSON`、`Valid=false`、`ChainWriter=nil`），連帶確保 `openStateWriters` fail-closed；於 `internal/audit/chain_test.go` 補上 `TestResumeFailsClosedOnMissingTrailingNewline`（涵蓋 legacy 與 chained 缺換行），於 `app_taskrun_test.go` 補上 `TestAuditOpenStateWritersFailsClosedOnMissingTrailingNewline_D2a`。
  - **`auditWriter.Write` 分離輸入格式驗證與底層 I/O 錯誤（`internal/audit/chain.go`、`app.go`、`app_taskrun_test.go`）**：新增 `audit.ValidateJSONPayload`（與 `FormatChainedLine` 共用 `validateAndDecodeChainedPayload` 嚴格檢查 JSON object 與保留欄位），`auditWriter.Write` 僅在輸入未通過 `ValidateJSONPayload` 時才走 `cli-stream` 包裝；底層寫入透過共用 `writeAuditLineTx`（含 `Truncate(origSize)` + `Seek(origSize, io.SeekStart)` 回滾，不改動 `auditSyncTxWriter` 的 `hookAuditErrWrite`/`hookAuditErrSync` 機制），一旦發生任何 I/O 錯誤或 short/partial write 絕不進入 fallback，立即呼叫 `noteAuditInvariantBrokenLocked("cli-stream")` 並回傳錯誤；補上 `TestAuditWriterDoesNotFallbackOnPartialWriteIOError_D2a`（涵蓋首次寫入 partial write 失敗＋二次寫入可成功情境、無 error short write 及混合輸入包裝）。

## 2. 已驗證／未驗證
- **已驗證**（皆於 worktree `/Users/eason/playground/project/ai-software-engineering-wave2-s2`，受測 SHA：`13891df2bd639ac056edee2b37b76ee6dfa92d58`）：
  - `test -z "$(gofmt -l .)"` → 通過（exit code 0）
  - `go build ./... && go vet ./...` → 通過（exit code 0）
  - `go test -race ./internal/audit/... -count=1` → 通過（exit code 0，`1.453s`）
  - `go test -race -run 'TestReadyAckRollback|TestAudit|TestVerifyAuditLog_D2a|TestBindingSurface' . -count=1` → 通過（exit code 0，`2.022s`）
  - `npm --prefix frontend run test` → 通過（exit code 0，50 files / 729 tests passed）
  - `npm --prefix frontend run build` → 通過（exit code 0，`vue-tsc --noEmit && vite build`）
  - `npm --prefix frontend run typecheck:e2e` → 通過（exit code 0）
  - `node .github/scripts/check-bdd-trace.mjs` → 通過（exit code 0，`8 features, 71/71 active scenarios covered, 162 test mappings`）
  - `git diff --check wave2-track-d-base-v1...HEAD` → 通過（exit code 0，無空白錯誤）
  - 補充：新增回歸測試單獨 `-v` 實跑通過（`TestResumeFailsClosedOnMissingTrailingNewline`、`TestAuditOpenStateWritersFailsClosedOnMissingTrailingNewline_D2a`、`TestAuditWriterDoesNotFallbackOnPartialWriteIOError_D2a`）。
- **未驗證**：
  - 本輪未重跑全量 `go test -race ./... -count=1`（r1 SHA `05275669a935ebd9d73602efa15c40fc9c0ac248` 曾通過；r2 僅跑上述指定 Go 測試集）。
  - 未推送至遠端（依任務規範本機保留 commit）。
  - 未執行真實瀏覽器 Playwright E2E（`npm --prefix frontend run test:e2e*`）與 `wails build` 打包測試；需於整合階段或對應環境驗證。

## 3. 下一步
1. 整合者送交 Codex 複審 `feat/wave2-track-d-p2-d2a-audit-chain`（受審 SHA：`13891df2bd639ac056edee2b37b76ee6dfa92d58`，基準 SHA：`6efa3171d79992db3ef3bbb2cc9bdf358200c20f`）。
2. 依審查意見修正（若需修正）或經 4.5 squash 合併進 `feat/wave2-track-d` 並執行 4.6 整合驗證。

## 4. 環境設定（嚴禁寫入密碼或 Token）
- 階段 worktree 內已執行 `npm --prefix frontend ci --offline` 安裝 `frontend/node_modules` 並透過 `npm --prefix frontend run build` 產生 `frontend/dist/`（兩者皆已 `.gitignore`，不進 git）。
