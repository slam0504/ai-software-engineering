# wave1-track-d 規劃書

- Topic：`wave1-track-d`
- 整合分支：`feat/wave1-track-d`
- 基準 commit：`2308c78bfe4e43758ce1672d7124d87c44b2da4d`（`origin/main`）
- 紀錄分支：`workflow-records`（worktree：`../ai-software-engineering-records`）
- 整合 worktree：`../ai-software-engineering-wave1-integ`（主工作樹 `/Users/eason/playground/project/ai-software-engineering` 僅作為唯讀參考來源，保留其未提交工作樹不動）
- MR／遠端策略：本輪全程於本地完成整合與驗證，**不自動推送遠端（禁止 `git push`）**，亦不合併回 `main`；各階段經獨立 worktree 實作、驗證、Codex 唯讀審查通過後，依序 squash 合併至本地 `feat/wave1-track-d` 並執行 4.6／4.7 步驟 1 整合驗證。

## 目標

從 `origin/main`（`2308c78`）平行啟動 Wave 1 四張零重疊 Story（S1–S4）：
1. **p1（S1）**：同步 `README.md` 與 `docs/architecture/pre-m4-readiness-backlog.md` 至 PR #48（`m4-slice-convergence`：`B3b-ready`、`B3b-RC-1`、`C1a`–`C1c`、`C2`）與 PR #49（`docs-and-app-split`：`README.md` 瘦身、`docs/testing/browser-e2e.md`、`app.go` 拆為 14 檔與 `docs/architecture/internals.md`）合併後現況；保留 PR #49 的文件結構，且不偷跑未合併之軌道 D 項目。
2. **p2（S2）**：提取 D5（`internal/bddtrace/*`、`.github/scripts/check-bdd-trace.mjs`、`.github/scripts/check-bdd-trace.selftest.mjs`、8 份 `.feature` `@ID`、19 筆 `docs/architecture/features/bdd-bindings.json`、33 份既有測試檔 `// @bdd-scenario: <ID>` 註解；嚴禁夾帶 `app_tca_test.go` 內之 D3 測試與匯入）。
3. **p3（S3）**：提取 D1 前置項（`internal/domainspec/step_rank_check.go`、`step_rank_check_test.go`、`a9_fixture_test.go`、`testdata/a9_fixture/scenario.json`、`docs/architecture/domainspec-m45-preconditions.md`）與 D7a（`docs/architecture/gherkin-runner-spike.md`），並適配 PR #49 拆檔（`(*App).gateDecide` 位於 `app_gate.go`、`parseScenarioTags` 位於 `app_plan.go:349`）。
4. **p4（S4）**：提取 D6a（`docs/architecture/d6a-exploratory-workflow-contract.md`、`schemas/exploratory-observation.schema.json`、`.github/scripts/validate-d6a-observation.mjs`、`.github/scripts/validate-d6a-observation.selftest.mjs`）。

## 驗證指令

- **p1（純文件）**：
  - `(cd schemas/codex && shasum -a 256 -c SHA256SUMS) && (cd docs/architecture && shasum -a 256 -c SHA256SUMS) && git diff --check wave1-track-d-base-v1...HEAD`
  - 相對連結存在性檢查與 Mermaid 區塊檢查。
- **p2（D5 BDD 追蹤）**：
  ```bash
  npm --prefix frontend ci \
    && npm --prefix frontend run test \
    && npm --prefix frontend run build \
    && npm --prefix frontend run typecheck:e2e \
    && npm --prefix frontend run selftest:all \
    && test -f frontend/dist/index.html \
    && test -z "$(gofmt -l .)" \
    && go build ./... \
    && go vet ./... \
    && go test -race ./internal/bddtrace/... -count=1 \
    && go test -race ./... -count=1 \
    && node .github/scripts/check-bdd-trace.selftest.mjs \
    && node .github/scripts/check-bdd-trace.mjs \
    && node .github/scripts/workflow-and-syntax.selftest.mjs \
    && (cd schemas/codex && shasum -a 256 -c SHA256SUMS) \
    && (cd docs/architecture && shasum -a 256 -c SHA256SUMS) \
    && git diff --check wave1-track-d-base-v1...HEAD
  ```
- **p3（D1 前置項＋D7a）**：
  ```bash
  npm --prefix frontend ci \
    && npm --prefix frontend run build \
    && test -f frontend/dist/index.html \
    && test -z "$(gofmt -l .)" \
    && go build ./... \
    && go vet ./... \
    && go test -race ./internal/domainspec/... -count=1 \
    && go test -race ./... -count=1 \
    && (cd schemas/codex && shasum -a 256 -c SHA256SUMS) \
    && (cd docs/architecture && shasum -a 256 -c SHA256SUMS) \
    && git diff --check wave1-track-d-base-v1...HEAD
  ```
- **p4（D6a 契約／Schema／Validator）**：
  ```bash
  node .github/scripts/validate-d6a-observation.selftest.mjs \
    && node .github/scripts/workflow-and-syntax.selftest.mjs \
    && (cd schemas/codex && shasum -a 256 -c SHA256SUMS) \
    && (cd docs/architecture && shasum -a 256 -c SHA256SUMS) \
    && git diff --check wave1-track-d-base-v1...HEAD
  ```
- **整合分支全量驗證（4.6 全階段合併後與 4.7 步驟 1）**：
  ```bash
  npm --prefix frontend run test \
    && npm --prefix frontend run build \
    && npm --prefix frontend run typecheck:e2e \
    && npm --prefix frontend run selftest:all \
    && test -f frontend/dist/index.html \
    && test -z "$(gofmt -l .)" \
    && go build ./... \
    && go vet ./... \
    && go test -race ./... -count=1 \
    && node .github/scripts/check-bdd-trace.selftest.mjs \
    && node .github/scripts/check-bdd-trace.mjs \
    && node .github/scripts/validate-d6a-observation.selftest.mjs \
    && node .github/scripts/workflow-and-syntax.selftest.mjs \
    && (cd schemas/codex && shasum -a 256 -c SHA256SUMS) \
    && (cd docs/architecture && shasum -a 256 -c SHA256SUMS) \
    && git diff --check origin/main...HEAD
  ```

## 階段規劃（零重疊，可平行）

### p1：`feat/wave1-track-d-p1-docs-sync`（S1）

| 欄位 | 內容 |
|---|---|
| 範圍 | `README.md`、`docs/architecture/pre-m4-readiness-backlog.md` |
| 前置階段 | 無 |
| 共用檔案負責者 | 上列 2 檔僅由 p1 修改；不修改其他任何檔案 |
| 允許開始條件 | `wave1-track-d-base-v1` 已建立 |
| 完成條件 | 1. `README.md` 保留 PR #49 瘦身與架構圖，更新運作流程、Enforcement 邊界、`.workbench/` 狀態表（含 `taskruns.jsonl` 與 `frontend_ready`）、架構圖（`app.go ／ app_*.go`、`taskrun`、`forge`）與開發藍圖至 PR #48/#49 合併後現況。<br>2. `pre-m4-readiness-backlog.md` 同步 PR #48/#49（`B3b-ready`／`B3b-RC-1`／`C1a`–`C1c`／`C2`／`B5`–`B6b`），保留歷史紀錄與未合併軌道 D 分離邊界，不連結尚未進 `main` 的文件。<br>3. 相對連結、checksums、`git diff --check` 全數通過。 |

### p2：`feat/wave1-track-d-p2-d5-bddtrace`（S2）

| 欄位 | 內容 |
|---|---|
| 範圍 | `internal/bddtrace/*`、`.github/scripts/check-bdd-trace.mjs`、`.github/scripts/check-bdd-trace.selftest.mjs`、`docs/architecture/features/*.feature`（8 檔）、`docs/architecture/features/bdd-bindings.json`、33 份既有測試檔之 `// @bdd-scenario:` 註解 |
| 前置階段 | 無 |
| 共用檔案負責者 | 上列 49 檔僅由 p2 修改（`app_tca_test.go` 僅新增 2 行 `@bdd-scenario` 註解，不含 D3 測試） |
| 允許開始條件 | `wave1-track-d-base-v1` 已建立 |
| 完成條件 | 1. 71 條 active scenarios 100% 覆蓋，無重複／未知／懸空 ID。<br>2. `internal/bddtrace` 與 `check-bdd-trace.mjs` 結果一致。<br>3. Go／前端／BDD trace／`workflow-and-syntax.selftest.mjs`／checksums／`git diff --check` 全數通過。 |

### p3：`feat/wave1-track-d-p3-d1-d7a`（S3）

| 欄位 | 內容 |
|---|---|
| 範圍 | `internal/domainspec/step_rank_check.go`、`internal/domainspec/step_rank_check_test.go`、`internal/domainspec/a9_fixture_test.go`、`internal/domainspec/testdata/a9_fixture/scenario.json`、`docs/architecture/domainspec-m45-preconditions.md`、`docs/architecture/gherkin-runner-spike.md` |
| 前置階段 | 無 |
| 共用檔案負責者 | 上列 6 檔僅由 p3 修改；不修改 `app_gate.go`、`app_plan.go` 或其他 package |
| 允許開始條件 | `wave1-track-d-base-v1` 已建立 |
| 完成條件 | 1. `step_rank_check.go`／`step_rank_check_test.go`／`domainspec-m45-preconditions.md` 適配為解析 `app_gate.go`（`(*App).gateDecide`）；`gherkin-runner-spike.md` 適配 `app_plan.go:349`（`parseScenarioTags`）。<br>2. `go test -race ./internal/domainspec/... -count=1`、全量 `go test -race ./... -count=1`、checksums、`git diff --check` 全數通過。 |

### p4：`feat/wave1-track-d-p4-d6a-contract`（S4）

| 欄位 | 內容 |
|---|---|
| 範圍 | `docs/architecture/d6a-exploratory-workflow-contract.md`、`schemas/exploratory-observation.schema.json`、`.github/scripts/validate-d6a-observation.mjs`、`.github/scripts/validate-d6a-observation.selftest.mjs` |
| 前置階段 | 無 |
| 共用檔案負責者 | 上列 4 檔僅由 p4 修改；不新增或修改其他檔案 |
| 允許開始條件 | `wave1-track-d-base-v1` 已建立 |
| 完成條件 | 1. 契約、JSON Schema 與 validator／selftest 完整落地，未授權 `D6b` 試跑。<br>2. `validate-d6a-observation.selftest.mjs`、`workflow-and-syntax.selftest.mjs`、checksums、`git diff --check` 全數通過。 |
