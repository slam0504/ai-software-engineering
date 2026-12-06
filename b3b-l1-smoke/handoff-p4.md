# 交接紀錄：b3b-l1-smoke-p4-test-fixtures

- **目前狀態**：待審查 r1（分支：`feat/b3b-l1-smoke-p4-test-fixtures`，最新 SHA：`c5cc59c2c8be69e4d16ff1e3cc003cac73948b54`，未 push）
- **基準起點**：`feat/b3b-l1-smoke`（`ff1b26d241e84d23251b428e49a29a7472d9e9fe`）
- **相關連結**：規劃書 `docs/superpowers/plans/2026-12-07-b3b-l1-smoke.md`（`b3b-l1-smoke-plan-v1`）｜ 票單 `Refs: b3b-l1-smoke-plan-v1`

## 1. 已做的決定
- **輕量化 fake App fixture（`internal/packsmoke/helper_test.go`、`cmd/smoke-packaged-app/main_test.go`）**：
  - 不再將 30MB+ 的 `-race` Go test executable（`os.Executable()`）直接複製寫入測試用 `sdlc-workbench.app.tgz` 與 `wails-app-tar.zip`，消除慢速 `macos-15-intel` CI runner 在 `safe_extract` 解壓耗時約 `4049ms` 的瓶頸。
  - 改於 `sdlc-workbench.app/Contents/MacOS/sdlc-workbench` 寫入輕量 regular executable（`0o755`）`#!/bin/sh` wrapper 腳本（約 170–180 bytes），於執行時解析同 bundle 內 `../Resources` 路徑並以 `exec` 加上 `--packsmoke-fake-resources="$res_dir"` 呼叫正確 shell-single-quoted 的外部 Go test binary（`os.Executable()`）。
  - 使用 `exec` 原地替換 process image，確保 `internal/proc` 的單層 direct custody（leader PID == PGID）與 `SIGTERM`/`SIGKILL` process group 收尾行為完全不變；同時維持 regular file（非 symlink）屬性，100% 符合 `archive.go` 與 `runner.go` 檢查。
  - 保留 `DummyAppBinary: true` 之 `#!/bin/sh\nexit 0\n` 與 `filepath.Base(os.Args[0]) == "sdlc-workbench"` 既有 fallback 路徑，確保既有 fixture 行為相容。
- **調整測試寬裕預算與斷言（`internal/packsmoke/runner_test.go`、`cmd/smoke-packaged-app/main_test.go`）**：
  - `runner_test.go` `baseRunConfig` 調整為 `TotalTimeout: 20s`、`CLIProbeTimeout: 5s`、`ObserveTimeout: 10s`（使 `premature_crashes_fail_closed_with_teardown`、`corrupt_chain_and_fifo_audit_fail_closed_without_blocking` 及一般測試具備寬裕 CI 排程預算）。
  - `corrupt_chain_and_fifo_audit_fail_closed_without_blocking` 的 `fifo_audit` 斷言改為確認 `StepAuditCheckpoint` 明確以 `"not a regular file"` 失敗且於 `elapsed < 8s` 結束（`ObserveTimeout: 10s`），兼顧 fail-fast 驗證與慢速 CI 穩定性。
  - `single_monotonic_deadline_not_extended` 維持 `TotalTimeout: 6s` 與嚴格 `elapsed <= cfg.TotalTimeout` 斷言。
  - `cmd/smoke-packaged-app/main_test.go` `TestRunCLIFixtureEndToEndPassAndRequireFrontendReadyFlag`：`full_pass_with_frontend_ready` 調整為 `--total-timeout 20s`、`--audit-timeout 10s`；`missing_frontend_ready_fails_by_default_and_passes_when_disabled` 調整為 `--total-timeout 20s`、`--audit-timeout 2s`。
- **嚴格維持變更邊界**：僅修改上述 3 個測試檔，未更動任何 production 程式碼，並完整保留所有 `// @bdd-scenario:` 註解。

## 2. 已驗證／未驗證
- **已驗證**（於 `/Users/eason/playground/project/ai-software-engineering-b3b-p4`，最終 commit SHA：`c5cc59c2c8be69e4d16ff1e3cc003cac73948b54`，`go1.27.4 darwin/arm64`）：
  - `test -z "$(gofmt -l .)"` → 通過（無未格式化檔案）
  - `test -z "$(~/go/pkg/mod/golang.org/toolchain@v0.0.1-go1.26.5.darwin-arm64/bin/gofmt -l .)"` → 通過（無未格式化檔案）
  - `go test -race -count=1 ./internal/packsmoke/... ./cmd/smoke-packaged-app/...` → 通過（`internal/packsmoke` `47.646s`，基線為 `68.859s`；`cmd/smoke-packaged-app` `7.943s`，基線為 `15.854s`）
  - `node .github/scripts/check-bdd-trace.mjs` → 通過（`BDD traceability OK: 9 features, 79/79 active scenarios covered, 172 test mappings.`）
  - `git diff --check ff1b26d241e84d23251b428e49a29a7472d9e9fe...HEAD` → 通過（exit code 0）
  - `git diff --name-only ff1b26d241e84d23251b428e49a29a7472d9e9fe...HEAD` → 僅包含 `cmd/smoke-packaged-app/main_test.go`、`internal/packsmoke/helper_test.go`、`internal/packsmoke/runner_test.go`
- **未驗證**：
  - GitHub Actions `macos-15-intel` CI runner 上 `ci/go` 實跑結果 → 須待整合並推送後由 GitHub Actions 驗證。

## 3. 下一步
1. 由整合者呼叫 Codex（唯讀）審查 `b3b-l1-smoke-p4`（基準 SHA `ff1b26d241e84d23251b428e49a29a7472d9e9fe`，受審 SHA `c5cc59c2c8be69e4d16ff1e3cc003cac73948b54`，交接紀錄 `/Users/eason/playground/project/ai-software-engineering-records/b3b-l1-smoke/handoff-p4.md`）。
2. 審查通過並 squash 合併進 `feat/b3b-l1-smoke` 後，執行整合驗證並更新 PR #52 驗證 `macos-15-intel` `ci/go` 綠燈。

## 4. 環境設定（嚴禁寫入密碼或 Token）
- 本階段僅修改測試檔，使用既有 Go 工具鏈（`go1.27.4`／`go1.26.5`）與 Node（`check-bdd-trace.mjs`）即可，不需額外環境變數或 `frontend/dist`。
