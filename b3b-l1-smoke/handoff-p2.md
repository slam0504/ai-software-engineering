# 交接紀錄：b3b-l1-smoke-p2-cli-ci

- **目前狀態**：待審查 r1（分支：`feat/b3b-l1-smoke-p2-cli-ci`，最新 SHA：`2ee9c11cc207553a6f4c0ea8aaa82d532ffef963`，未 push）
- **基準起點**：`feat/b3b-l1-smoke`（`b9dbb6e6690e5917fc09ae6a0def4ef457b3ac33`）
- **相關連結**：規劃書 `docs/superpowers/plans/2026-12-07-b3b-l1-smoke.md`（`b3b-l1-smoke-plan-v1`）｜ 票單 `Refs: b3b-l1-smoke-plan-v1`

## 1. 已做的決定
- **`cmd/smoke-packaged-app/main.go` 薄 CLI 包裝與 Fail-Closed 參數邊界**：
  - 提供完整旗標：`--artifact-zip` / `--artifact-tgz`（互斥且必須擇一）、`--run-id`、`--attempt`、`--head-sha`、`--artifact-id`、`--artifact-name`、`--api-digest`、`--expected-run-id`、`--expected-head-sha`、`--expected-artifact-id`、`--expected-artifact-name`、`--expected-sha256`、`--repo-root`、`--out-dir`、`--total-timeout`、`--teardown-reserve`、`--finalize-reserve`、`--identity-window`、`--audit-timeout`（對應 `packsmoke.Config.ObserveTimeout`）、`--post-audit-window`、`--require-frontend-ready`（預設 `true`）、`--allow-native`（預設 `false`）。
  - CLI 不暴露任何可繞過雙重 native gate（`--allow-native` + `B3B_ALLOW_NATIVE=1`）的 `--fake-mode` 旗標；`FakeMode` 固定為 `false`。
  - 缺乏 `--artifact-zip`/`--artifact-tgz`、同時提供兩者、帶入多餘位置參數或未知旗標時直接在 `runCLI` 回傳 exit code `2`；ZIP provenance 與 native gate 由 `packsmoke.Run` 驗證，確保在 `--out-dir` 有設定時仍可寫出結構化 `result.json` 與 `steps/*.json` 證據；唯有 `err == nil && res != nil && res.Overall == packsmoke.OverallPass && res.ExitCode == 0` 才回傳 `0`。
  - `main_test.go` 以 `TestMain`（`sdlc-workbench` symlink/binary 模擬受測 packaged app 與 chained `audit.jsonl`）透過 `runCLI(args, env, stdout, stderr)` 涵蓋缺必要旗標、未開雙重 native gate、ZIP provenance 不符、全流程 `PASS` 與 `--require-frontend-ready` 切換測試。
- **`.github/workflows/ci.yml` 新增 `b3b-l1-smoke` job**：
  - 完整保留既有 4 個 PR required check jobs（`frontend`、`go`、`wails-build`、`checksums`）名稱、觸發條件與步驟不變。
  - `b3b-l1-smoke` 設定 `needs: [wails-build]`、`if: (github.event_name == 'push' && github.ref == 'refs/heads/main') || github.event_name == 'workflow_dispatch'`、`runs-on: macos-15-intel`、`timeout-minutes: 20`、`permissions: { contents: read, actions: read }`。
  - 沿用 `ci.yml` 既有 pinned action SHAs（`actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1`、`actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e` `go-version: '1.26.5'`、`actions/setup-node@820762786026740c76f36085b0efc47a31fe5020` `node-version: '26'`、`actions/upload-artifact@043fb46d1a93c77aae656e7c1c64a875d1fc6a0a`），所有 `${{ }}` 表達式僅透過 `env:` 傳遞，不直接寫入 `run:`。
  - Step 2 透過 Node.js `fetch` 查詢同 run 的 GitHub Artifacts API，驗證唯一非過期 `wails-app-tar`、`workflow_run.id == GITHUB_RUN_ID`、`workflow_run.head_sha == GITHUB_SHA` 及 `sha256:...` 格式 `digest`，將 metadata 與診斷檔寫入 `b3b-l1-evidence/`（不含 `GITHUB_TOKEN`），並以 `redirect: 'manual'` 處理 302 轉址下載至 `b3b-l1-evidence/wails-app-tar.zip`；失敗時寫入 `artifact-download-error.json`。
  - Step 3 設定 `B3B_ALLOW_NATIVE: '1'` 並執行 `go run ./cmd/smoke-packaged-app --allow-native ... --out-dir b3b-l1-evidence`，同時保留 `smoke-cli.out` 與 `smoke-cli.rc`。
  - Step 4 使用 `actions/upload-artifact` 搭配 `if: always()`、`if-no-files-found: error`、`include-hidden-files: true` 固定上傳 `b3b-l1-evidence`。
- **CI 結構自動化測試（`cmd/smoke-packaged-app/ci_workflow_test.go`）**：
  - 以 `gopkg.in/yaml.v3` 解析 `.github/workflows/ci.yml`，驗證 5 個 job 完整性、PR required checks 未被改動、`b3b-l1-smoke` 條件與權限、pinned action SHAs、`run:` 無 `${{`、以及 `upload-artifact` 參數。

## 2. 已驗證／未驗證
- **已驗證**（於 `/Users/eason/playground/project/ai-software-engineering-b3b-p2`，最終 commit SHA：`2ee9c11cc207553a6f4c0ea8aaa82d532ffef963`）：
  - `test -z "$(gofmt -l .)"` → 通過（exit code 0）
  - `test -z "$(~/go/pkg/mod/golang.org/toolchain@v0.0.1-go1.26.5.darwin-arm64/bin/gofmt -l .)"` → 通過（exit code 0）
  - `go build ./... && go vet ./...` → 通過（exit code 0）
  - `go test -race ./cmd/smoke-packaged-app/... ./internal/packsmoke/... -count=1` → 通過（exit code 0：`cmd/smoke-packaged-app` `15.195s`，`internal/packsmoke` `66.912s`）
  - `ruby -e 'require "yaml"; y = YAML.load_file(".github/workflows/ci.yml"); raise "bad jobs" unless y["jobs"].keys.sort == ["b3b-l1-smoke","checksums","frontend","go","wails-build"]; puts "YAML OK"'` → 通過（`YAML OK`，exit code 0）
  - `node .github/scripts/check-bdd-trace.mjs && node .github/scripts/workflow-and-syntax.selftest.mjs` → 通過（`BDD traceability OK: 9 features, 79/79 active scenarios covered, 172 test mappings.`；`52 passed, 0 failed`，exit code 0）
  - `git diff --check b9dbb6e6690e5917fc09ae6a0def4ef457b3ac33...HEAD` → 通過（exit code 0）
- **未驗證**：
  - GitHub Actions `macos-15-intel` runner 上實際 `main` push / `workflow_dispatch` 觸發與 `wails-app-tar` 下載＋真實 `.app` 啟動（需於合併進 `main` 後由 GitHub Actions 實際執行驗證）。
  - 全套整合驗證（Gate 1：frontend tests/build/typecheck/selftest、`go test -race ./...`）→ 依規劃書於整合階段執行。

## 3. 下一步
1. 由整合者呼叫 Codex（唯讀）審查 `b3b-l1-smoke-p2`（基準 SHA `b9dbb6e6690e5917fc09ae6a0def4ef457b3ac33`，受審 SHA `2ee9c11cc207553a6f4c0ea8aaa82d532ffef963`，交接紀錄 `/Users/eason/playground/project/ai-software-engineering-records/b3b-l1-smoke/handoff-p2.md`）。
2. 審查通過並 squash 合併＋`chore(verify)` 後，接續 `b3b-l1-smoke-p3` 文件同步。

## 4. 環境設定（嚴禁寫入密碼或 Token）
- 新建 worktree 執行 `go build ./...` 需先具備 gitignored 的 `frontend/dist`（本 worktree 已從主工作樹複製）。
- CI 執行 `b3b-l1-smoke` 使用 GitHub Actions 自動提供之 `secrets.GITHUB_TOKEN`（僅請求 `contents: read` 與 `actions: read`）。
