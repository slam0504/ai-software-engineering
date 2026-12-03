# docs-and-app-split 規劃書

- Topic：`docs-and-app-split`
- 整合分支：`feat/docs-and-app-split`
- 基準 commit：`22d8851d2010aace33f4ddc357542f142dd74312`（`origin/main`）
- 紀錄分支：`workflow-records`（worktree：`../ai-software-engineering-records`）
- 整合 worktree：`../ai-software-engineering-integ`（主 checkout 保留未提交的 `rev90` 工作樹不動）
- MR 策略：預設不走 MR（4.5、4.7 於本機整合 worktree 合併；4.7 步驟 3 與 4.8 遠端刪除前先向使用者確認）

## 目標

1. **p1（README 瘦身與文件門面更新）**：將 `README.md` 內過於冗長的 Browser E2E（B3a-1）底層維運與負控制細節拆出至 `docs/testing/browser-e2e.md`，在 `README.md` 補入系統整體架構圖（參考 `docs/architecture/diagrams/c4-container.mmd`）並對齊 `origin/main` 的實際進度（例如 B3a-1 已合併、B3a-CI 已存在 `.github/workflows/b3a-e2e-ci.yml` 與 backlog rev77–rev89 狀態；不提前宣稱未合併進 `main` 的本機工作樹內容）。
2. **p2（`app.go` 依子領域拆檔）**：將 `origin/main` 上 9,371 行的 `app.go` 在同一個 `package main` 下依既有子領域區塊拆成多個高內聚的 `app_*.go` 檔案，維持 **零邏輯變更、零簽章變更、零 Wails binding 變更**，並同步更新 `docs/architecture/internals.md` 的模組結構說明。

## 驗證指令

- **p1（純文件階段）**：
  - `(cd schemas/codex && shasum -a 256 -c SHA256SUMS) && (cd docs/architecture && shasum -a 256 -c SHA256SUMS) && git diff --check origin/main...HEAD`
  - 檢查 `README.md` 與 `docs/testing/browser-e2e.md` 內部連結皆指向存在檔案、Mermaid 語法正確。
- **p2（Go 重構階段）與 4.6／4.7 整合驗證**：
  - 準備工作樹 `frontend/dist/index.html`（`go:embed all:frontend/dist` 所需；`frontend/dist` 屬 `.gitignore`，不得納入 commit）。
  - 完整驗證指令：
    ```bash
    test -f frontend/dist/index.html \
      && test -z "$(gofmt -l .)" \
      && go build ./... \
      && go vet ./... \
      && go test -race ./... -count=1 \
      && (cd schemas/codex && shasum -a 256 -c SHA256SUMS) \
      && (cd docs/architecture && shasum -a 256 -c SHA256SUMS) \
      && git diff --check origin/main...HEAD
    ```

## 階段規劃

### p1：`feat/docs-and-app-split-p1-readme-docs`

| 欄位 | 內容 |
|---|---|
| 範圍 | `README.md`、`docs/testing/browser-e2e.md`（新增） |
| 前置階段 | 無 |
| 共用檔案負責者 | `README.md` 與 `docs/testing/browser-e2e.md` 僅由 p1 修改；不修改 `docs/architecture/internals.md`、不修改任何凍結文件（`docs/architecture/SHA256SUMS` 內檔案）或 Go／前端程式碼 |
| 允許開始條件 | `docs-and-app-split-base-v1` 已建立並推送 |
| 完成條件 | 1. `README.md` 的 Browser E2E 段落精簡為定位、與 native GUI 界線、常用指令與導引連結，原底層細節（證據目錄、StartHidden 限制、兩層網路判定、受版控產物檢查、負控制環境變數表、selftest 說明、offline sandbox 模式、歷史限制）完整搬移至 `docs/testing/browser-e2e.md` 且無資訊遺漏。<br>2. `README.md` 的「架構」段落加入清楚的 Mermaid 系統整體架構圖（呈現 Vue 3 UI ⇄ Go Host／Core ⇄ Claude／Codex CLI 與 `.workbench/` 持久層資料流，與 `docs/architecture/diagrams/c4-container.mmd` 一致）。<br>3. `README.md` 的 Pre-M4／B3a-1／B3a-CI 狀態與 `origin/main` 事實一致（反映 B3a-1 已合併、`.github/workflows/b3a-e2e-ci.yml` 已整合為 non-required label-triggered workflow、backlog rev89 狀態；不偷跑尚未進 `main` 的內容）。<br>4. 凍結檔案 checksum 檢查與 `git diff --check` 全數通過。 |

### p2：`feat/docs-and-app-split-p2-app-split`

| 欄位 | 內容 |
|---|---|
| 範圍 | `app.go`、同 `package main` 下拆出的 `app_*.go` 檔案、`docs/architecture/internals.md` |
| 前置階段 | 無 |
| 共用檔案負責者 | `app.go`、新增的 `app_*.go` 與 `docs/architecture/internals.md` 僅由 p2 修改；不修改 `README.md`、不修改既有 `*_test.go`（除非純屬註解不必要，原則上完全不動既有測試檔以證明零行為破壞）、不修改 `frontend/wailsjs/**` |
| 允許開始條件 | `docs-and-app-split-base-v1` 已建立並推送 |
| 完成條件 | 1. 將 `app.go`（9,371 行）依既有子領域邊界拆為多個高內聚檔案（全部維持 `package main`，建議切分：`app.go` 核心結構與生命週期/啟動/收尾/helpers、`app_sessions.go`、`app_workspace_files.go`、`app_gate.go`、`app_plan.go`、`app_evidence.go`、`app_escalation.go`、`app_assist.go`、`app_approvals.go`、`app_claude.go`、`app_codex.go`、`app_auth.go`——可依程式碼內聚性微調，但單檔目標控制在 ~1,500 行以內且 `app.go` 明顯瘦身）。<br>2. 純搬移重構：不改動任何函式邏輯、錯誤字串、exported／unexported 簽章或 Wails binding surface。<br>3. `docs/architecture/internals.md` 同步更新 `app*.go` 的模組結構說明。<br>4. `gofmt`、`go build ./...`、`go vet ./...`、`go test -race ./... -count=1`、checksums、`git diff --check` 全數通過。 |
