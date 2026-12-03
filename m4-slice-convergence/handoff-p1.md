# 交接紀錄：m4-slice-convergence-p1-b3b-ready-rc

- **目前狀態**：待審查（r1 修正完成，待 r2 審查；分支：`feat/m4-slice-convergence-p1-b3b-ready-rc`，最新 SHA：`aa4b8567d8668f8b1cde505f10f069f9ed8de824`）
- **基準起點**：`m4-slice-convergence-base-v1`（`c161d44e5fadda659899b392916bc7f02b76500f`）
- **相關連結**：規劃書 `m4-slice-convergence-plan-v1`（`docs/superpowers/plans/2026-12-04-m4-slice-convergence.md`） ｜ 票單 `m4-slice-convergence-plan-v1` ｜ 審查紀錄 [review-p1-r1.md](/Users/eason/playground/project/ai-software-engineering-records/m4-slice-convergence/review-p1-r1.md)（待產生 `review-p1-r2.md`）

## 1. 已做的決定
- **`auditErr()` 剝離軌道 D（`D2a` `auditChain`）**：`app.go` 的 `auditErr(kind string, v any) error` 不使用主工作樹的 `a.auditChain`，改為在持有 `auditMu` 且確認 `a.auditState == auditReady && a.auditF != nil` 後，直接以 `json.Marshal` 序列化與 `audit()` 相同格式的 JSON 行寫入並呼叫 `a.auditF.Sync()`。寫入或 sync 失敗時回傳 error 且不將 `readyAckRecorded` 設為 `true`（不 latch、可重試），成功後後續重複／並行呼叫回傳 idempotent success，同時維持既有 `audit()` 不變量與 `noteAuditInvariantBrokenLocked` 契約。
- **`auditErr()` 寫入／`Sync()` 失敗回滾與確定性測試（r1 P1 修正）**：在 `auditErr()` 持有 `auditMu` 寫入前先以 `a.auditF.Stat()` 取得 `origSize`；若寫入（含部分寫入／short write）或 `Sync()` 失敗，立即執行 `a.auditF.Truncate(origSize)` 與 `a.auditF.Seek(origSize, io.SeekStart)` 回滾，確保失敗時不留下破損或多餘 `frontend_ready` 行且不破壞既有其他稽核紀錄，後續重試成功後恰好只有 1 筆 `frontend_ready`；若回滾失敗則以 `errors.Join` 明確納入回傳 error。並在 `App` 加入最小 unexported 測試 seam（`hookAuditErrWrite`／`hookAuditErrSync`，production 恆為 `nil`，不改變公開 API 或 Wails binding），於 `app_cliinfo_ready_test.go` 補齊 `TestReadyAckRollbackWhenSyncFailsAndRetrySucceedsOnce` 與 `TestReadyAckRollbackWhenPartialWriteFailsAndRetrySucceedsOnce`。
- **RC 檢查清單區分三層雜湊（r1 P2 修正）**：於 `docs/architecture/b3b-rc-checklist.md` Check 1 與 §4 簽核範本明確分列三項 SHA-256——原始下載外層 artifact ZIP（與 GitHub Actions artifact API `digest` 比對）、解壓後 `sdlc-workbench.app.tgz`，以及 `sdlc-workbench.app/Contents/MacOS/sdlc-workbench`。
- **嚴格範圍隔離**：未更動 `frontend/wailsjs/**`，未引入 `C1a`/`C1b`/`C1c`/`C2` 或任何軌道 D（`D1`–`D7a`）。

## 2. 已驗證／未驗證
- **已驗證**（受測程式碼與 `aa4b8567d8668f8b1cde505f10f069f9ed8de824` 完全一致）：
  - `npm --prefix frontend run test` → 通過（49 test files / 713 tests passed）
  - `npm --prefix frontend run build && test -f frontend/dist/index.html` → 通過（`built in 4.68s`）
  - `test -z "$(gofmt -l .)"` → 通過
  - `go build ./...` → 通過
  - `go vet ./...` → 通過
  - `go test -race ./... -count=1` → 通過（全 23 個 Go packages 通過，含 `TestReadyAckRollbackWhenSyncFailsAndRetrySucceedsOnce` 與 `TestReadyAckRollbackWhenPartialWriteFailsAndRetrySucceedsOnce`）
  - `(cd schemas/codex && shasum -a 256 -c SHA256SUMS)` → 通過
  - `(cd docs/architecture && shasum -a 256 -c SHA256SUMS)` → 通過
  - `git diff --check origin/main...HEAD` → 通過（於 commit `aa4b8567d8668f8b1cde505f10f069f9ed8de824` 建立後執行確認通過）
- **未驗證**：
  - `B3b-RC-2` 實體 macOS 打包 `.app` 實機視覺驗收 → 依 `docs/architecture/b3b-rc-checklist.md` 為外部實體 Mac 與 CI artifact 任務，非 p1 分支範圍。
  - Codex r2 唯讀審查 → 待整合者針對 `aa4b8567d8668f8b1cde505f10f069f9ed8de824` 執行並產出 `review-p1-r2.md`。

## 3. 下一步
1. 整合者依 `git-branch-workflow` skill 第 5 節對 `/Users/eason/playground/project/ai-software-engineering-m4-p1` 呼叫 `codex exec -s read-only` 審查 `aa4b8567d8668f8b1cde505f10f069f9ed8de824`，產出 `m4-slice-convergence/review-p1-r2.md`。
2. r2 審查通過後，整合者於 `../ai-software-engineering-m4-integ` 依草案 4.5／4.6 執行 squash merge 至 `feat/m4-slice-convergence` 與整合驗證，並建立 `m4-slice-convergence-base-v2` 以啟動 p2。

## 4. 環境設定（嚴禁寫入密碼或 Token）
- 本階段無新增 `.env` 變數或外部服務金鑰。
- 每個 worktree 需各自安裝前端依賴：`cd /Users/eason/playground/project/ai-software-engineering-m4-p1 && npm --prefix frontend ci`。
- 因 p1 worktree 位於主工作樹外且 Go 測試需使用 unix socket／loopback，在 AI agent 沙箱中執行需開啟 `BypassSandbox: true`。
