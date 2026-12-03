# 交接紀錄：docs-and-app-split-p2-app-split

- **目前狀態**：待審查（分支：`feat/docs-and-app-split-p2-app-split`，最新 SHA：`ab8cd63190da7303ac24bdb076f0adfbea223566`）
- **基準起點**：`docs-and-app-split-base-v1`（`bc05596da0f6bfd68e702699a0eed594268a3186`）
- **相關連結**：規劃書 `docs-and-app-split-plan-v1`（`docs/superpowers/plans/2026-12-03-docs-and-app-split.md`） ｜ 票單 `docs-and-app-split-plan-v1` ｜ 審查紀錄（待整合者送審 Codex 建立）

## 1. 已做的決定
- **純搬移拆檔切分策略**：將 9,371 行的 `app.go` 在同一 `package main` 下依既有子領域邊界拆為 14 個高內聚檔案，確保每個檔案皆低於 1,300 行且 `app.go` 瘦身至 1,028 行；全程零函式邏輯變更、零錯誤訊息變更、零註解語意變更、零 exported／unexported 簽章變更、零 Wails binding surface 變更。
- **拆分細節微調**：相較規劃書建議的 12 檔，額外拆出 `app_lifecycle.go`（1,148 行，獨立承載 startup／shutdown 生命週期與 `stateLease`）與 `app_session_restore.go`（564 行，獨立承載啟動期 session registry 載入／legacy 遷移／dormant 還原／incomplete turn 修復／`RestoreViews`），使 `app.go` 與 `app_sessions.go` 皆維持在 ~1,000–1,140 行的高可讀區間。
- **各檔案行數與職責摘要**：
  - `app.go`（1,028 行）：`App` struct、`NewApp`、`beginTxn`/`endTxn`、`emit`、`knownProviders`、workspace／CLI／node 解析、audit 寫入生命週期、`CLIInfo`、`WorkspaceConfirmationStatus`、`ConfirmWorkspace`
  - `app_lifecycle.go`（1,148 行）：`startupState`、`appPhase`、`stateLease`、`startup`/`openStateWriters`/`migrateLegacyState`/`startupEvidence`、`shutdown`/`forcedShutdown`
  - `app_sessions.go`（1,137 行）：`CreateSession`/`ListSessions`/`PaneLayout`/`SetPaneLayout`、WSID 解析與 registry 寫入輔助、`StartSession`/`SendMessage`/`EndSession`/`RemoveSession`/`TerminateSession`/`NewSession`
  - `app_session_restore.go`（564 行）：`legacyEntries`、`loadSessionRegistry`、`backfillResumeFromLegacy`/`backfillLegacyTranscript`、`restoreSessions`、`repairIncompleteTurns`、`RestoreViews`
  - `app_workspace_files.go`（738 行）：`ListWorkspace`/`ReadWorkspaceFile`、`SpecList`/`SpecRead`/`SpecWrite`、`PreviewSpecCommit`/`ConfirmSpecCommit`、`ReadDiagram`、`spec/` 與 `plan/` 遞迴監看器
  - `app_gate.go`（397 行）：`gateEmitter`、`ensureGate`、`SubmitForApproval`、`GateDecisionContext`/`GateList`/`GateDecide`
  - `app_plan.go`（1,141 行）：git／plan／evidence／gate adapter、`PlanList`/`PlanRead`/`PlanWrite`、`PreviewPlanCommit`/`ConfirmPlanCommit`、`analysis_base` bump、`SubmitPlanForApproval`
  - `app_evidence.go`（536 行）：`RegisterMutation`、`RunEvidence`、`EvidenceGet`、`ValidateTestCommit`、`EvidenceCommitCandidates`、`SubmitTestContract`、`reclaimEvidenceRuns`
  - `app_escalation.go`（407 行）：`ensureEscalation`、`reconcileLocked`、證據／planner 系統升級接線、`EscalationList`/`Create`/`Ack`/`Resolve`
  - `app_assist.go`（555 行）：`assistGen`、`SpecAssist`、`PlanAssist`、preflight 與 shutdown assist 回收
  - `app_approvals.go`（162 行）：`pendingApproval`、`registerApproval`、`ResolveApproval`、`freezeImplementationSession`、`pumpApprovals`
  - `app_claude.go`（273 行）：`approvalTimeout`、`startClaude`、`claudeTeardown`
  - `app_codex.go`（1,291 行）：`ensureAppServer`、wire log generation／segment／latch／`RecoverCodexRecording`、Codex dispatcher 與 frame-level WSID 歸屬、`startCodex`/`codexTeardown`/`RestartCodexServerRecorded`
  - `app_auth.go`（195 行）：`AuthStatus`、`StartLogin`、`CancelLogin`、`pollClaudeAuth`、`Logout`
- **架構文件同步**：更新 `docs/architecture/internals.md` 的「模組結構」清單與 Bounded Context Map 節點標示（`app.go ／ app_*.go`）。

## 2. 已驗證／未驗證
- **已驗證**（受測 SHA：`ab8cd63190da7303ac24bdb076f0adfbea223566`）：
  - `test -f frontend/dist/index.html` → 通過
  - `test -z "$(gofmt -l .)"` → 通過（無未格式化檔案）
  - `go build ./...` → 通過
  - `go vet ./...` → 通過
  - `go test -race ./... -count=1` → 全部 package 通過（root `github.com/slam0504/sdlc-workbench` 144.200s 及全部 `internal/*`、`cmd/*`，既有 `*_test.go` 未做任何修改）
  - `(cd schemas/codex && shasum -a 256 -c SHA256SUMS)` → 全部 OK
  - `(cd docs/architecture && shasum -a 256 -c SHA256SUMS)` → 全部 OK
  - `git diff --check origin/main...HEAD` → 通過（無空白／衝突標記異常）
  - `git status --porcelain` → 為空（`frontend/dist` 與 `frontend/node_modules` 受 `.gitignore` 排除）
- **未驗證**：
  - 與 `p1` 合併後的整合驗證（4.6／4.7）→ 需待審查通過並由整合者合併至 `feat/docs-and-app-split` 後執行。

## 3. 下一步
1. 整合者呼叫 Codex（`-s read-only`）審查 `docs-and-app-split-p2`（基準 SHA：`bc05596da0f6bfd68e702699a0eed594268a3186`，受審 SHA：`ab8cd63190da7303ac24bdb076f0adfbea223566`）。
2. 審查通過後，整合者依草案 4.5 將 `feat/docs-and-app-split-p2-app-split` squash 合併進 `feat/docs-and-app-split`，並依 4.6 執行整合驗證。

## 4. 環境設定（嚴禁寫入密碼或 Token）
- 本 worktree（`/Users/eason/playground/project/ai-software-engineering-p2`）需要 `frontend/dist/index.html` 供 `go:embed all:frontend/dist` 編譯使用。
- 取得方式：於 worktree 根目錄執行 `npm --prefix frontend ci && npm --prefix frontend run build`（產物 `frontend/dist` 與 `frontend/node_modules` 已列於 `.gitignore`）。
- **Worktree 環境準備時間與試跑觀察（草案 8.1）**：
  - `npm --prefix frontend ci`（7s）＋ `npm --prefix frontend run build`（4.91s）總計約 **15 秒**，成本極低，平行 worktree 驗證完全可接受。
  - 試跑觀察：子 agent 執行環境之預設 sandbox 僅掛載主工作區（`ai-software-engineering`），在獨立階段 worktree（`ai-software-engineering-p2`）執行 git／go／npm 指令時需跳脫預設工作區 sandbox 邊界（`BypassSandbox: true`），屬平行 worktree 與沙盒白名單互動的正常現象。
