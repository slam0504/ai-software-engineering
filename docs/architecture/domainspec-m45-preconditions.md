# D1 DomainSpec M4.5 採用前提與 Host I/O → Facts 邊界適配器設計

> **對應票號**：`docs/architecture/pre-m4-readiness-backlog.md` §軌道 D **`D1`**（第 421–427 行）
> **上游依據**：`docs/superpowers/specs/2026-08-26-domainspec-spike-results.md`（§五、§六）、`docs/superpowers/specs/2026-08-26-domainspec-spike-design.md`
> **設計參考**：`docs/architecture/external-references.md` §2.1–§2.3、§2.5、§2.6
> **執行期定位（不變）**：`internal/domainspec` 在 production **維持 shadow / explain-only**；`app_gate.go`（`gateDecide`）、`internal/gate`、`internal/gatepolicy` 仍為唯一權威判定路徑，本文件與工程前置項不掛載任何 production 接管 hook。

---

## 1. 工程前置項落地狀態總覽

依 `2026-08-26-domainspec-spike-results.md` §六與 `D1` 驗收條件，M4.5 採用評估前須先具備的五項前提中，**三項工程前置項**與**三項 Owner 裁決閘門**明確分離如下：

| 類別 | 項目 | 狀態 | 對應產出 / 閘門 |
|---|---|---|---|
| 工程項 1 | **自動化 `step_rank` precedence 交叉檢查** | **已實作** | `internal/domainspec/step_rank_check.go`、`step_rank_check_test.go` |
| 工程項 2 | **A9 穩定 fixture 回歸測試底座** | **已實作** | `internal/domainspec/a9_fixture_test.go`、`internal/domainspec/testdata/a9_fixture/scenario.json` |
| 工程項 3 | **Host I/O → pure `Facts` 邊界適配器設計** | **已設計定稿（文件）** | 本文 §4（維持 shadow / explain-only，不改 production 路徑） |
| Owner 裁決 1 | **`spec/rules/**` scope 擴充提案** | **Owner-Gated（待立項裁決）** | 本文 §6.1 |
| Owner 裁決 2 | **`CostEstimate.Max` 與 static cost limit 簽核** | **Owner-Gated（待裁決）** | 本文 §6.2 |
| Owner 裁決 3 | **DomainSpec 正式採用 GO / NO-GO** | **Owner-Gated（獨立決議）** | 本文 §6.3 |

---

## 2. 工程項 1：自動化 `step_rank` Precedence 交叉檢查

### 2.1 解決的風險
Spike 報告 §五第 1 項指出：`internal/domainspec/testdata/gate2-bundle.yaml` 的 `step_rank`／`stage`／`check_rank` 原本僅靠人工對照 `app_gate.go`（原 `app.go`）、`internal/gate/service.go`、`internal/gatepolicy/gate2.go` 轉譯。若 production 檢查序日後調整，bundle 可能靜默過期。

### 2.2 實作機制（`internal/domainspec/step_rank_check.go`）
維持 `internal/domainspec` **純套件、零 I/O、不匯入其他 `internal/*`** 之架構邊界，由呼叫端／測試傳入編譯或原始 bundle 與 `ProductionSources`（`AppGateGo`／`GateServiceGo`／`Gate2PolicyGo`）位元組：

1. **Bundle 內部四層 Precedence 驗證（`VerifyBundlePrecedence`）**：
   - 使用與 `compare.go` `PrimaryViolation` 完全一致的 `precedenceKey`（`phaseRank` → `StepRank` → `stageRank[Stage]` → `CheckRank`）。
   - 驗證 `submit` 全序鏈（`R5.submit < R6.submit < R7 < R8/R9`）、`decide` 全序鏈（`R3 < R1 < R2 < R4 < R5.decide < R11 < R12 < R21 < R6.decide < R24 < R25 < R27 < R28.minimum < R28.planner < R29 < R28.selected < R30 < R31 < R26 < R16`）、跨 phase 序（所有 `submit` 先於 `decide`）、`BuildDecision` 三階段（`R24` `pre_loop`、`R25..R31` `task_loop`、`R26` `post_loop` 共用相同 `step_rank`）。
   - 嚴格拒絕未對映規則（unmapped rules）、缺少既有 production 規則、`required_kinds` 順序偏移，以及除 `{R8, R9}`（由 `SourceIndex` 區分）外任何未錨定的 rank 碰撞。
2. **Production Go AST 順序驗證（`VerifyProductionASTOrder`）**：
   - 使用標準庫 `go/parser` + `go/ast` 解析 `app_gate.go`（`(*App).gateDecide`）、`internal/gate/service.go`（`(*Service).Submit`、`(*Service).PrepareDecision`）與 `internal/gatepolicy/gate2.go`（`var gate2BindingReqs`、`ValidateRequest`、`validateGate2Bindings`、`ReconcileBindings`、`BuildDecision`）。
   - 直接檢查各規則檢查點在 Go AST 中的實際語句／呼叫相對位置，並比對 `gate2BindingReqs` 切片宣告序與 bundle `required_kinds` 一致。
   - 計算受保護函式 AST 的確定性雜湊指紋（`ProductionASTExtract.Fingerprint`，忽略純註解變動）。

### 2.3 漂移偵測使用限制（對齊 `external-references.md` §2.2）
- AST 指紋變更只代表「**production 相容性未重新確認**」狀態，**指紋不同不等於判定順序一定改變**；反之，指紋相同也僅涵蓋已納入雜湊之 AST 範圍。
- **解除未確認狀態的必要條件**：必須由針對 precedence 的回歸案例與 production 重放驗證（`ReplayCorpus` / `VerifyOracleFreshness` + `VerifyProductionASTOrder`）共同通過後方可解除，**嚴禁僅更新指紋值即宣告通過**。
- 此檢查僅影響 shadow 結果的可信度，不改變 production 執行序或授權狀態。

---

## 3. 工程項 2：A9 穩定 Fixture 回歸底座

### 3.1 解決的風險
Spike 報告 §五第 4 項與 §六第 3 項指出：既有 3 筆 A9 corpus 案例（`a9-1-initial-approved`、`a9-2-stale-blocked-r11`、`a9-3-corrected-approved-override`）原係從外部驗收 workspace（`~/playground/wb-accept-a9g2`）與其未入庫 git commit 擷取，若該外部工作區遭清理或 GC，將無法重現完整場景。

### 3.2 穩定 Fixture 設計（`a9_fixture_test.go` + `testdata/a9_fixture/scenario.json`）
- **完全庫內自足（Self-Contained）**：`testdata/a9_fixture/scenario.json` 保存 A9 場景所需的 spec、risk policy、permission、plan v1 / v2 文字檔內容、recorded digests、三階段 gate／escalation 事件時間線，以及與 `testdata/corpus/a9-*.json` 完全對齊的 canonical checkpoint。
- **YAML 產出解析與摘要邊界（Zero `internal/*` Import Boundary）**：`buildA9SnapshotFromYAML` 直接以 `gopkg.in/yaml.v3` 嚴格解析 `plan` YAML（`plan_id`、`spec_manifest`、`risk_policy`、`tasks` 含 `id`／`impact`／`minimum_risk_tier`／`planner_risk_tier`）與 `risk_policy` YAML（`default_tier`、`rules`），並核對 `plan_id`／`spec_manifest`／`risk_policy` 與 `scenario.json` 一致，藉此重建 `PlanFacts` 與 `RiskPolicyFacts`；而 `recorded_digests`（`spec_manifest`、`plan_v1`／`plan_v2`、`risk_policy`、`permission_manifest`、`base_commit_v1`／`base_commit_v2`）則保留為 `scenario.json` 中的固化摘要錨點（不於執行期在 `internal/domainspec` 內匯入或重算 `internal/plan` / `internal/spec` 的 manifest 雜湊，以維持純套件零外部內部依賴邊界）。
- **不破壞既有 corpus 與獨立 `GoVerdict` 比對**：保留 `testdata/corpus/a9-*.json` 原封不動，由 `TestA9FixtureReproducesCorpusWithoutExternalWorkspace` 驗證從保存的 YAML 解析重建出的 `FactsSnapshot` 產出逐位元組相同的 `CanonicalJSON` 與 `SnapshotDigest`，並直接取用 frozen corpus 的 `corpusCase.GoVerdict` 傳入 `CompareCase` 作為獨立真值比對（pass 案例同步驗證 `BuildShadowRiskDecisions(snap)` 與 `corpusCase.GoVerdict.RiskDecisions` 一致）。
- **Artifact ↔ Checkpoint 漂移偵測（`TestA9FixtureDetectsArtifactCheckpointDrift`）**：驗證同時竄改 `plan_v1_yaml` 與 `plan_v2_yaml` 的 `planner_risk_tier`（同時保留版本間其他差異）、互換兩版 `planner_risk_tier`、竄改 `risk_policy_yaml` 或錯置 `plan_id`／`spec_manifest`／`risk_policy` 中繼資料時，重建／摘要／`CompareCase` 皆會明確失敗。
- **完整 A9 Escalation / Shadow 生命週期回歸（`TestA9FixtureEscalationAndShadowLifecycle`）**：
  1. `a9-1-initial-approved`：綁定與現值一致、無 escalation → `pass`（輸出 `RiskDecisions`）。
  2. `a9-2-stale-blocked-r11`：plan 變更為 v2（bound plan v1 != current plan v2）→ `R11` 單獨命中並阻擋。
  3. **Stale + Open Escalation 同時存在**：`R11`（`step_rank: 6`）與 `R16`（`step_rank: 11`）同時觸發時，`PrimaryViolation` 必須穩定選出 `R11`。
  4. **Bindings 已同步但 Escalation 仍未解除**：`R11` 消除後，未解除之 `gate2:a9` escalation 仍透過 `R16` 阻擋。
  5. **無 `override_reason` 之降級選擇**：`planner=high` 降選 `selected=medium` 且 `override_reason == ""` 時由 `R31` 阻擋。
  6. `a9-3-corrected-approved-override`：commit 2 對齊 + escalation 轉 `resolved` + 填寫 `override_reason` → `pass` 且產出正確 `RiskDecisions`。
- **可重現合成 repo 重放（`TestA9FixtureDeterministicSyntheticRepo`）**：以固定作者／時間戳在 `t.TempDir()` 建立雙 commit 合成 repo（`c1`、`c2`）並驗證確定性內容雜湊；隨後以 `git show c1:plan/a9.yaml`、`git show c2:plan/a9.yaml`、`git show c2:plan/risk-policy.yaml` 自合成 repo 讀回實際提交的 YAML 位元組，重建 `FactsSnapshot` 並重跑 `ValidateFactsSnapshot`、`SnapshotDigest`、`Evaluate` 與 `CompareCase` 對齊 frozen corpus，完全不依賴任何外部目錄或環境狀態。
- **案例紀律（對齊 `external-references.md` §2）**：既有 44 筆 corpus 與本 A9 fixture 屬於回歸資產，不當作新規則面的盲測集；未來 M4.5 若擴大規則面，必須另外建立獨立驗收案例家族。

---

## 4. 工程項 3：Host I/O → Pure `Facts` 邊界適配器設計

### 4.1 設計目標與不變式
1. **保持 `internal/domainspec` 純函式核心**：不得在 `internal/domainspec` 內執行 git 子行程、讀取檔案系統、存取 journal 或持有鎖；也不得依賴 `internal/gate`、`internal/gatepolicy`、`internal/plan`、`internal/escalation` 等套件。
2. **維持 Shadow / Explain-Only 定位**：適配器僅在觀察端（測試 harness、離線分析、或未來的非阻斷 shadow observer）把宿主 I/O 結果轉換成 `FactsSnapshot` 交由 `Evaluate` 產出 explain／比對結果；**絕不回寫 gate/escalation journal，也不改變 `gateDecide` 的錯誤碼或放行判定**。
3. **Fail-Closed 與 `acquisition_failed` 分離**：任何 I/O 或事實組裝錯誤發生於 evaluator 之外，標記為 `acquisition_failed`，**嚴禁**把讀取失敗塞成 `Presence=Missing`（`TruthUnknown`）、`stale` 或「無 blocker」。

### 4.2 四階段資料流架構

```text
[Production Host Layer: app.go / app_gate.go / gate.Service / gatepolicy / escalation / git]
   │  (1) Read-only snapshot acquisition (under caller's consistency boundary)
   │      - git rev-parse / merge-base / diff
   │      - current* manifest & worktree digest checks
   │      - gate projection + escalation entries + committed plan/risk_policy
   ▼
[Host I/O → Facts Boundary Adapter]  (lives outside internal/domainspec, e.g. app-level shadow adapter)
   │  ├─ Any I/O / parse / git-fatal error?
   │  │     └─ YES ──▶ Emit AcquisitionResult{Kind: "acquisition_failed", Reason: err} (DO NOT call Evaluate)
   │  └─ NO  ──▶ Map to typed FactsSnapshot + Presence matrix (known / not_applicable / missing)
   ▼
[Pure DomainSpec Core: internal/domainspec]  (zero I/O, zero locks)
   │  ValidateFactsSnapshot → CanonicalJSON / SnapshotDigest → Evaluate(bundle, snapshot, runtimeLimit)
   ▼
[ShadowResult / Explain Output]
   │  CompareCase / PrimaryViolation / ReasonGraph  (explain & drift telemetry only; never gates production)
```

### 4.3 既有豁免 Host 層規則與未來 M4.5 擴充之 Facts 映射設計

| 規則 / 項目 | 現行處置（Spike） | Host I/O → Facts 適配器邊界設計 | 不可越界原則 |
|---|---|---|---|
| **R13**（`current*` 讀取錯誤） | 宿主 `ReconcileBindings` 直接回錯 fail-closed | 宿主先執行 4 個 `current*()`；任一失敗即中止建構並回傳 `acquisition_failed`（不填半套 `Current`）。若未來需在 shadow 層表達讀取結果，僅可於獨立事實欄記錄 `status ∈ {ok, read_error}`，且不併入 `unknown_leaves` | 讀取錯誤不得偽裝為 digest 不符（R11）或 `missing` |
| **R17**（escalation 讀取失敗） | `app_gate.go` `escBlockingForLocked` 直接回錯 | 宿主在讀取 `escalation.Service.Entries()` 失敗時立即中止並回傳 `acquisition_failed`，不得傳入空的 `Escalations` slice | 不得把讀取失敗當成 `[]`（無 blocker） |
| **R12**（`base_commit` 存在性） | `git rev-parse --verify --quiet <oid>^{commit}` 三態 | 宿主把 exit code 解析為三態：exit 0 → `BaseCommitState="ok"`；exit 1 → `BaseCommitState="missing"`；exit 128 或非 `ExitError` → `acquisition_failed` | 嚴禁把 fatal git error 映成 `"missing"` |
| **Lineage**（`plan.VerifyLineage`） | 僅在 `submit` 路徑由宿主執行 | 若 M4.5 納入 shadow：宿主先執行 `git merge-base --is-ancestor` 與 `git diff --name-status`，轉譯為純事實 `lineage{base_is_ancestor: bool, touched_paths: []string}`；CEL 只對 `touched_paths` 做純字串／glob 匹配 | CEL 不得呼叫 git；dirty-tree 仍在送核前由宿主攔截為 `acquisition_failed` |
| **R19 / R20**（跨鎖重驗與原子 supersession） | 鎖與 journal 生命週期語意，永久豁免 | **維持宿主權責**（`gate.Service.s.mu` + `workflowMu`）；屬於雙階段鎖內重驗與單一 `gate_op` 寫入原子性，不轉換為純 CEL 規則 | 不得宣稱 pure evaluator 可替代鎖與原子 append |
| **M4.5 候選：`STALE facts` / `TCA consistency`** | Spike §6 明確排除 | 適配器須從 **已凍結的 B5/B6 契約**唯讀投影事實：TaskRun journal 投影狀態（`created/bound/stale/completed/abandoned`）、`TaskRunPayloadV1.snapshot_digest`、TCA `expected_red` / `negative_control` 證據摘要與 `base_commit` 祖先檢查結果；**嚴禁**修改 `TaskRunPayloadV1` 欄位序或摘要格式 | 遵守 `external-references.md` §0：已凍結契約優先，不因 shadow 需求修改 `TaskRunPayloadV1` |

### 4.4 語意邊界與禁區檢查（`external-references.md` §2.5、§2.6）
1. **全域 Truth 順序不可混淆（§2.5）**：
   - DomainSpec 的全域 `Truth` 化簡順序固定為 **`conflict → deny (false) → unknown → true`**（見 `internal/domainspec/eval.go:10-12, 657-665`），且 `Status == evaluation_error` 與 `Truth` 正交（`eval.go:21-28, 667-670`）。
   - 外部參考（GR）的「未知或衝突先轉人工」與 DomainSpec 語意**不可互換**：當同時存在 `deny` 與 `unknown` 時，DomainSpec 仍回傳 `TruthFalse`（因為已有明確違規足以阻擋），而 `unknown_leaves` 仍保留於 `Result.UnknownLeaves` 供 explain。
2. **禁止納入項目（§2.6）**：
   - 不採用 **AI 起草規則**（bundle YAML 須由人工編寫與審核，並受 `step_rank_check.go` 與回歸案例把關）。
   - 不導入 **OCR / RAG**。
   - 不導入 **多角色權限與多租戶技術棧**。

---

## 5. 發布生命週期與維護成本評估框架（M4.5 立項參考）

### 5.1 規則包發布生命週期限制（`external-references.md` §2.1）
若 M4.5 評估把 DomainSpec 從測試／離線 shadow 推向受控版本化規則包，設計上必須嚴格區分兩件獨立決策，不可混為一談：
- **`spec/rules/**` scope 擴充**：回答「哪些檔案變動會影響 Gate 核准的有效性與 stale 判定」。
- **發布切換（Release Lifecycle）**：回答「執行期到底鎖定並使用哪一版規則包」。

即使參考「不可變版本、執行期鎖定快照、保留歷史回滾」三項骨架，M4.5 仍必須額外定義並驗證：
1. **預期版本核對**：啟動與每次評估須核對 `bundle_digest` 與預期固定版本一致，不符即 fail closed。
2. **中斷與寫入失敗恢復序**：切換／寫入中斷時的 recovery 順序須獨立驗證。
3. **Workbench 規則失效條件**：必須依本專案的 git commit／manifest／Gate 機制定義失效條件，**不得沿用外部參考（GR）的制度生效日期模型**。
4. **原子性宣稱限制**：「單一寫入者＋journal」本身**不足以證明**規則包版本切換是原子的；若無對應交易錨定與雙向驗證，不得宣稱原子切換。

### 5.2 維護成本估算框架（`external-references.md` §2.3）
- **估算單位候選**：以「**一次規則變更**」或「**一次審核與追查**」為單位（可參考 GR §21 `F/s` 框架作結構估算，不沿用未實測工時或「低成本／便宜」等無依據宣稱）。
- **必須計入的五類成本**：
  1. **雙份規則維護**：Go production 實作（`gate2.go` / `service.go` / `app_gate.go`）與 CEL bundle YAML 同步修改。
  2. **漂移交叉檢查維護**：`step_rank_check.go` AST 錨點與 `ProductionSources`（含 `AppGateGo`）維護。
  3. **Host I/O → Facts 適配器**：新增事實擷取、presence matrix 驗證與 `acquisition_failed` 處理。
  4. **獨立驗收與回歸測試**：新增 corpus 隔離／precedence 案例（不得只依賴既有 44 筆回歸集）。
  5. **Bundle 遷移成本**：`schema_version` / `bundle_digest` 更新與現有測試固化重算。
- **明確判準**：shadow 44/44 一致性只證明「既有規則可被表達且目前無漂移」，**不足以單獨推論 DomainSpec 在 M4.5 值得取代或接管 production**。

---

## 6. Owner-Gated Decisions（待 Owner 明確裁決事項）

以下三項決策明確超出工程前置實作授權範圍，**在 owner 書面／明確裁決前不得自行放行或實作**：

### 6.1 `spec/rules/**` Scope 擴充提案（Owner 裁決）
- **現況**：`internal/spec/scope.go` 的 `SpecScope`（`ScopePatterns`）與 `PlanScope`（`plan/**`）皆**不包含** `spec/rules/**`；`gate2-bundle.yaml` 目前僅為 `internal/domainspec/testdata/` 測試資產，且 `2026-08-26-domainspec-spike-design.md` §6 明定未經立項擴充 `spec/` scope 屬強制停止邊界。
- **待裁決問題**：
  - [ ] 是否將規則包納入受控 `spec/rules/**`（或獨立規則 scope）管理並影響 Gate 1／Gate 2 manifest digest？
  - [ ] 若納入，是否同步新增獨立的 `Scope` 版本與遷移策略，以及明確區分「scope 擴充」與「發布版本切換」（§5.1）？

### 6.2 `CostEstimate.Max` 與 Static Cost Limit 簽核（Owner 裁決）
- **現況**：`internal/domainspec/bundle.go:166-174, 206-212` 採用 `fixedSizeCostEstimator`（固定 size hint `64`）並以 `cost.Max > staticCostLimit` 進行靜態檢查；目前測試常數 `gate2BundleStaticCostLimit = 50_000_000`（`gate2_bundle_test.go:13`）係為容納 R27 雙層 `.exists()` 重算下的保守寬鬆上限。
- **待裁決問題**：
  - [ ] Owner 是否正式簽核以 `CostEstimate.Max`（最壞情況靜態上限）搭配 `fixedSizeCostEstimator` 作為長期靜態成本防線？
  - [ ] 若未來擴充規則面，是否維持 `50_000_000` 上限、依實際規則複雜度另定上限，或要求改寫 R27 類雙層 comprehension 以壓低靜態成本？

### 6.3 M4.5 正式採用 GO / NO-GO（獨立決議）
- **現況**：M4 期間 `internal/domainspec` 僅作為 shadow / explain-only 評估工具，`gateDecide` 維持既有 Go production 權威路徑。
- **待裁決問題**：
  - [ ] 綜合 §5.2 雙份維護成本、§5.1 發布生命週期複雜度與 M4.5 規則擴充需求（STALE / TCA）後，正式判定 **GO**（維持 shadow 擴充或有限採用）或 **NO-GO**（維持純 Go 規則實作、停止擴充 CEL bundle）？
