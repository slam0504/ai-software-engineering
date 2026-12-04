# 交接紀錄：wave1-track-d-p3-d1-d7a

- **目前狀態**：待審查（分支：`feat/wave1-track-d-p3-d1-d7a`，最新 SHA：`2438d9796e39306adb5f442b05f410358d6de932`）
- **基準起點**：`wave1-track-d-base-v1`（`3326bba794a0617020000e954413ba6bb49beb7f`）
- **相關連結**：規劃書 `wave1-track-d-plan-v1`（`docs/superpowers/plans/2026-12-05-wave1-track-d.md`）｜票單 `Refs: wave1-track-d-plan-v1`（D1 + D7a）｜審查紀錄 `wave1-track-d/review-p3-r1.md`（r1 需修正；r2 待 Codex 審查）

## 1. 已做的決定
- **依審查 r1 修正 A9 Fixture 重建與獨立比對（`2438d9796e39306adb5f442b05f410358d6de932`）**：
  - `internal/domainspec/a9_fixture_test.go`：
    - 移除 `buildA9SnapshotFromFixture` 中的硬編碼 `MinimumRiskTier`、`Impact`、`DefaultTier`、`Rules` 與直接取自 `cp` 的 `plannerTier`，改由 `buildA9SnapshotFromYAML` 透過 `gopkg.in/yaml.v3`（`KnownFields(true)`）直接解析 `PlanFacts`（`plan_id`、`spec_manifest`、`risk_policy`、`tasks` 含 `id`／`impact`／`minimum_risk_tier`／`planner_risk_tier`）與 `RiskPolicyFacts`（`version`、`default_tier`、`rules`），並驗證 `plan_id`／`spec_manifest`／`risk_policy` 與 `scenario.json` 的 `PlanID`／`RecordedDigests` 一致。
    - `TestA9FixtureReproducesCorpusWithoutExternalWorkspace` 改為直接將 frozen corpus 的 `*corpusCase.GoVerdict` 傳入 `CompareCase(bundle, snap, res1, *corpusCase.GoVerdict)` 作獨立真值比對（不再以待測的 `BuildShadowRiskDecisions` 構造 `GoVerdict`），同時驗證 `corpusCase.GoVerdict.Outcome == cp.ExpectedOutcome`、`PrimaryRuleID == cp.ExpectedPrimaryRuleID` 及 pass 案例 `BuildShadowRiskDecisions(snap)` 與 `corpusCase.GoVerdict.RiskDecisions` 一致。
    - `TestA9FixtureDeterministicSyntheticRepo` 新增 `replay_from_repo_commits` 子測試，從合成 git repo 實際以 `git show c1:plan/a9.yaml`、`git show c2:plan/a9.yaml`、`git show c2:plan/risk-policy.yaml` 讀回原始 YAML 位元組，重建 `FactsSnapshot` 後執行 `ValidateFactsSnapshot`、`SnapshotDigest`、`CanonicalJSON`、`Evaluate` 與 `CompareCase` 對齊 frozen corpus。
    - 新增 `TestA9FixtureDetectsArtifactCheckpointDrift`，涵蓋：同時竄改 `plan_v1_yaml` 與 `plan_v2_yaml` 的 `planner_risk_tier`（並保留版本間其他差異）、互換兩版 `planner_risk_tier`、錯置 `plan_id`／`spec_manifest`／`risk_policy` 中繼資料、竄改 `risk_policy_yaml` 的 `default_tier`，確認驗證皆會明確失敗。
  - `docs/architecture/domainspec-m45-preconditions.md` §3.2：明確釐清 YAML 產出（`PlanFacts`、`RiskPolicyFacts`）係直接從合成 repo commit 解析重建，而 `recorded_digests` 則保留為 `scenario.json` 中的固化摘要錨點（維持 `internal/domainspec` 零 `internal/*` 匯入邊界，不宣稱於執行期重算 `internal/plan` / `internal/spec` manifest 雜湊）。
- **PR #49 拆分適配（`app.go` → `app_gate.go` / `app_plan.go`）**：
  - `internal/domainspec/step_rank_check.go`：將 `ProductionSources.AppGo` 更名為 `AppGateGo []byte // app_gate.go`（`2308c78` 尚無其他呼叫端引用 `ProductionSources`），並將 `VerifyProductionASTOrder` 的缺檔檢查、AST parse 檔名、註解、錯誤訊息與 `CrossCheckBundlePrecedence` 文件註解由 `app.go` 更新為 `app_gate.go`（`(*App).gateDecide`、`gitIdentity`、`PrepareDecision`、`escBlockingForLocked` 現皆位於 `app_gate.go`）。
  - `internal/domainspec/step_rank_check_test.go`：`loadProductionSources` 改讀 `app_gate.go`（`AppGateGo: read("app_gate.go")`）；`TestStepRankCrossCheckDetectsProductionASTDrift` 改寫 `mut.AppGateGo`。
  - `docs/architecture/domainspec-m45-preconditions.md`：將 `(*App).gateDecide`、`escBlockingForLocked` 與 `ProductionSources` 對應欄位改寫為 `app_gate.go`／`ProductionSources.AppGateGo`，維持 `internal/domainspec` 純套件／零 I/O／shadow & explain-only 邊界；另移除開頭 blockquote 3 處行尾空白（第 3–5 行）以通過 `git diff --check`。
  - `docs/architecture/gherkin-runner-spike.md`：將第 13 行與第 67 行的 `app.go:4411 parseScenarioTags` 更新為 `app_plan.go:349 parseScenarioTags`，完整保留原 spike 結論（無單一跨層合格候選、不硬選、維持 `D5` 並於 `D6b` 後提請 owner 裁決選項 A/B/C）。
- **僅本地提交（不推送）**：依 Track D 本地整合規範，未執行 `git push`。

## 2. 已驗證／未驗證
- **已驗證**（全數於受測 SHA `2438d9796e39306adb5f442b05f410358d6de932` / 對應工作樹執行通過）：
  - `test -f frontend/dist/index.html` → 通過
  - `test -z "$(gofmt -l .)"` → 通過（無未格式化 Go 檔）
  - `go build ./...` → 通過
  - `go vet ./...` → 通過
  - `go test -race ./internal/domainspec/... -count=1` → 通過（含 `TestStepRankCrossCheckLiveBundleAndProductionAST`、`TestStepRankCrossCheckDetectsBundleDrift`、`TestStepRankCrossCheckDetectsProductionASTDrift`、`TestProductionASTFingerprintDeterministicAndCommentInsensitive`、`TestA9FixtureReproducesCorpusWithoutExternalWorkspace`、`TestA9FixtureEscalationAndShadowLifecycle`、`TestA9FixtureDeterministicSyntheticRepo`、`TestA9FixtureDetectsArtifactCheckpointDrift`）
  - `go test -race ./... -count=1` → 通過（全 repo 所有 Go 套件全數通過）
  - `(cd schemas/codex && shasum -a 256 -c SHA256SUMS)` → 通過
  - `(cd docs/architecture && shasum -a 256 -c SHA256SUMS)` → 通過
  - `git diff --check wave1-track-d-base-v1...HEAD` → 通過（無空白／衝突標記錯誤）
  - `test -z "$(git status --porcelain)"` 且 `git diff --name-only wave1-track-d-base-v1...HEAD` → 通過（恰好 6 個 S3 擁有檔案）
  - `go list -f '{{.Imports}}' ./internal/domainspec` → 通過（無任何 `internal/*` 匯入，僅 stdlib、`cel.dev/cel-go`、`gopkg.in/yaml.v3`）
- **未驗證**：
  - `git push` 遠端推送 → 依本次本地整合規範禁止執行 `git push`。
  - 前端單元測試（`npm --prefix frontend run test`）與 E2E 型別檢查／Playwright → 非 S3 變更範圍（S3 未修改前端程式碼），留待整合者於 4.6 整合驗證統一執行。

## 3. 下一步
1. 由整合者呼叫 Codex 唯讀審查第 2 輪（`codex exec -C /Users/eason/playground/project/ai-software-engineering-wave1-s3 -s read-only -o /Users/eason/playground/project/ai-software-engineering-records/wave1-track-d/review-p3-r2.md ...`），審查基準 `3326bba794a0617020000e954413ba6bb49beb7f` 到受審 SHA `2438d9796e39306adb5f442b05f410358d6de932`。
2. 審查結論為「審查結論：通過」後，依 4.5 / 4.6 本地整合流程將 `feat/wave1-track-d-p3-d1-d7a` squash 合併進 `feat/wave1-track-d` 並執行完整整合驗證。

## 4. 環境設定（嚴禁寫入密碼或 Token）
- Worktree 路徑：`/Users/eason/playground/project/ai-software-engineering-wave1-s3`
- Go embed 資產準備：需於該 worktree 執行 `npm --prefix frontend ci && npm --prefix frontend run build` 產生 gitignored 的 `frontend/dist/index.html`（本次實測耗時：**12 秒**，`SETUP_SECONDS=12`）。
- 額外環境變數／Token：無（不需密碼、API key 或外部服務）。
