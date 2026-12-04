# D7a：Gherkin Runner 選型與相容性評估報告（Spike）

> **狀態**：評估完成（D7a）；**回報 owner 決定——無單一跨層合格候選，不為了完成「導入」而硬選**。
> **依賴閘門**：`D7b` 受限於 **`D6b` 完成 ＋ 本報告（`D7a`）＋ owner 明確核准 runner 選型與相依套件**，目前未授權。
> **依據**：`docs/architecture/pre-m4-readiness-backlog.md`（D5、D7a、D7b，rev79）、`docs/architecture/sdlc-bdd-ddd-tdd-reference.md`（v2.1 §5、§10、附錄 A.4）、`docs/architecture/external-references.md`（§0、§3.2）。

---

## 1. 評估標的與現有測試架構基準

### 1.1 現有 `.feature` 規格分佈（`docs/architecture/features/*.feature`）

目前共有 **8 份 `.feature` 檔、71 條 active scenarios**（已於 D5 完成穩定 `@ID` 標記，並相容於 `app_plan.go:349` `parseScenarioTags` 只認 `Scenario:`／`Scenario Outline:` 上一行 `@tag` 的契約）：

| 檔案 | Scenario 數 | 主要驗證層級 |
|---|---|---|
| `dual-session.feature` (`DS-*`) | 9 | Go backend (`app_test.go`, `app_claude_multi_test.go`, `app_per_wsid_writer_test.go`) + Vue/Pinia (`DualPane.test.ts`, `ApprovalDialog.test.ts`, `SessionList.test.ts`, `session.test.ts`) + Playwright E2E (`claudeSessionRecovery.spec.ts`, `codexSessionRecovery.spec.ts`) |
| `escalation.feature` (`ESC-*`) | 5 | Go backend (`app_escalation_test.go`) |
| `plan-gate.feature` (`PG-*`) | 5 | Go backend (`app_plan_test.go`, `app_gate_test.go`, `internal/plan/*_test.go`) + Playwright E2E (`gate2.spec.ts`, `stale.spec.ts`) |
| `spec-plan-editing.feature` (`SPE-*`) | 25 | Vue/CM6/jsdom (`SpecWorkspace.test.ts`, `PlanWorkspace.test.ts`, `App.test.ts`) + Go backend (`app_spec_test.go`, `app_plan_test.go`, `app_write_conflict_message_test.go`) + Playwright E2E (`glossary.spec.ts`) |
| `spec-plan-external-change.feature` (`SPEC-EXT-*`) | 2 | Vue/CM6/jsdom (`SpecWorkspace.test.ts`, `PlanWorkspace.test.ts`) |
| `spec-plan-external-change-choice.feature` (`SPEC-EXT-C*`) | 8 | Vue/CM6/jsdom (`SpecWorkspace.test.ts`, `PlanWorkspace.test.ts`, `ExternalChangeCompare.test.ts`) |
| `test-contract.feature` (`TCA-*`) | 6 | Go backend (`app_tca_test.go`, `internal/gatepolicy/tca_test.go`, `internal/evidence/runner_test.go`) + Playwright E2E (`stale.spec.ts`) |
| `workspace-confirmation.feature` (`WC-*`) | 11 | Go backend (`workspace_*_test.go`) + Vue/Pinia (`WorkspaceConfirmBanner.test.ts`, `workspaceConfirmation.test.ts`) |
| **合計** | **71** | **横跨 Go internal/app、Vue/Vitest/jsdom、Playwright Browser E2E** |

### 1.2 現有工具鏈與限制（實測確認）
- **Go 層**：`go.mod` 宣告 `go 1.25.0`／`toolchain go1.26.5`、Wails `v2.13.0`；Go unit／integration 測試依賴 `go test -race` 與未匯出 `*App` seams（例如 `workflowMu`、`wsregistry`、fake `exec` / CLI）。離線建置環境受 `GOMODCACHE` 預載套件限制。
- **前端元件層**：`frontend/package.json` 採 `vitest ^4.1.10` + `@vue/test-utils` + `jsdom` + CodeMirror 6（含 B1b `beforeAll` CM6 預熱）。
- **瀏覽器 E2E 層**：`@playwright/test 1.63.0` 搭配自建 B3a harness（`run-e2e.mjs`、`ci-e2e-wrapper.mjs`、`b3a-e2e-ci.yml`、fake/replay server、network guard 與結構化 evidence 評估器）。
- **Native 層**：macOS WKWebView 打包 `.app`（`B3b-CI`／`B3b-RC`），不屬 Go unit、Vitest 或 Playwright browser harness 涵蓋範圍。

---

## 2. 候選方案比較

依 `pre-m4-readiness-backlog.md` D7a 三項評估面向，比較 **`godog`（Go）**、**`@cucumber/cucumber`（`cucumber-js`，Node/TS）** 與 **既有 `D5`（`internal/bddtrace` + `.github/scripts/check-bdd-trace.mjs`）**：

### 2.1 各層定位與覆蓋缺口

| 評估維度 | `godog` (Go) | `@cucumber/cucumber` (Node/TS) | `D5` (`internal/bddtrace` + `check-bdd-trace.mjs`) |
|---|---|---|---|
| **Go `internal/*` & `*App` 白箱／`-race` 測試** | **可覆蓋**（直接呼叫 Go package／`*App`） | **無法覆蓋**（Node 行程無法存取 Go packages／未匯出狀態；只能透過外部二進位黑箱間接測） | **已覆蓋**（直接追蹤 `*_test.go`） |
| **前端 Vue／CM6／Pinia (`vitest` + `jsdom`)** | **無法覆蓋**（35 條以上以 CM6/Vue 互動為主的編輯與外部變更情境無法直呼） | **整合困難**（Vitest 本身不跑 Cucumber runner；另起 Node/jsdom step runner 需重接 Vue SFC／Vite transform／CM6 prewarm） | **已覆蓋**（直接追蹤 `frontend/src/**/*.test.ts`） |
| **Browser E2E (`@playwright/test`)** | **無法覆蓋**（需額外自建 Go→Node Playwright RPC 橋接層） | **可包裝執行**（可作為 Playwright step wrapper，但與 B3a 現有 `run-e2e.mjs`／`b3a-e2e-ci.yml` 測試入口衝突） | **已覆蓋**（直接追蹤 `frontend/e2e/**/*.spec.ts`） |
| **Native WKWebView / `.app` 打包** | **不涵蓋** | **不涵蓋** | **不涵蓋**（另歸 B3b-CI / B3b-RC） |
| **單一 runner 可直接涵蓋的 active scenarios** | 約 29–33 / 71（僅純 Go 後端相關情境） | 約 15–40 / 71（僅若將 Vitest/Playwright 重寫為 Cucumber step glue） | **71 / 71（100% 跨 Go、Vitest、Playwright 多對多追蹤）** |

### 2.2 相依套件與維護成本

1. **`godog` (`github.com/cucumber/godog`)**：
   - **相依成本**：須在 `go.mod`／`go.sum` 引入 `godog`、`cucumber/gherkin/go`、`cucumber/messages/go`、`spf13/pflag` 等套件，增加離線快取（`GOMODCACHE`）與 CI `wails-build`/`go` 供應鏈維護面。
   - **維護成本**：須以 Go regex／cucumber-expressions 撰寫並維護繁體中文 step definitions；面對 `spec-plan-editing.feature` 等 35 條純前端 CM6／焦點／三選一情境，Go 端無法合理實作 step glue。
   - **既有測試雙重維護風險**：`app_escalation_test.go`、`app_plan_test.go`、`workspace_*_test.go` 已有高確定性 Go 測試；若同時保留兩套將增加雙重維護，若強行搬遷則須重寫既有的 barrier／race 測試。
2. **`@cucumber/cucumber` (`cucumber-js`)**：
   - **相依成本**：須在 `frontend/package.json`／`package-lock.json` 引入 `@cucumber/cucumber` 及對應 Gherkin／messages 相依套件，影響 `npm ci` lockfile、CI cache 指紋與 `B3a` 依賴隔離。
   - **維護成本**：須額外處理 TypeScript ESM loader、Vite／Vue SFC 編譯（或被迫放棄元件層測試只包 Playwright）、以及與現有 `run-e2e.mjs`／`evaluate-e2e-evidence.mjs`／`b3a-e2e-ci.yml` 的產出格式對齊；無法執行 Go 層白箱／`-race` 測試（`ESC-*`、`TCA-*`、`WC-*`、`PG-*` 核心不變式）。
3. **`D5`（`internal/bddtrace` + `check-bdd-trace.mjs`）**：
   - **相依成本**：**零外部依賴**（僅使用 Go stdlib 與 Node.js 內建模組），不改動 `go.mod`、`go.sum` 或 `frontend/package.json`。
   - **維護成本**：測試作者只需在既有 Go／Vitest／Playwright 測試上方維護 `// @bdd-scenario: <ID>`；CI 與本機自動檢查遺漏、未知 ID 與重複 ID，並自動產生 Markdown/JSON 驗收追蹤報告。
   - **已知功能差距（相較於 Gherkin runner）**：D5 檢查「scenario ID ↔ 測試存在性與覆蓋完整性」，**不解析或執行 Given/When/Then 單句 step**，因此無法自動偵測 `.feature` 新增或修改單一 step 時的 *undefined / ambiguous step*（此為 `sdlc-bdd-ddd-tdd-reference.md` 附錄 A.4 明載的 runner 專屬收益）。

### 2.3 與現有 `.feature` 檔及測試架構的適配度

- **繁體中文 Gherkin 語法相容性**：8 份 `.feature` 皆使用標準英文關鍵字（`Feature:`、`Background:`、`Scenario:`、`Scenario Outline:`、`Examples:`、`Given/When/Then/And/But`）搭配繁體中文描述與 `@ID` tag，兩款 runner 理論上皆可 parse。
- **語意與分層邊界**：本專案刻意採 **分層測試策略**（Go `-race` 驗後端不變式、Vitest+jsdom 驗 CM6/Vue 狀態同步、Playwright 驗 browser 整合、B3b 驗 native）。兩款單一語言 runner 皆無法在**不犧牲既有分層邊界或重複實作假層**的前提下直接驅動全 8 份 `.feature` 檔。
- **與 `app_plan.go:349` `parseScenarioTags` 的相容性**：D5 將 `@ID` 置於 `Scenario:`／`Scenario Outline:` 正上方一行，同時相容於 D5、標準 Gherkin runner 與產品既有的 Gate 2 plan `scenarios` 引用檢查。

---

## 3. 評估結論與 Owner 決策選項

### 3.1 評估結論（不硬選）

依 `pre-m4-readiness-backlog.md` D7a 明確規則：

> **「沒有合格候選時，回報 owner 決定，不得為了完成『導入』而硬選。」**

本 spike 結論為：**目前沒有任何單一 Gherkin runner（`godog` 或 `@cucumber/cucumber`）合格作為全 repo 8 份 `.feature` 檔的跨層統一執行器**：
- `godog` 無法覆蓋佔半數以上的前端 CM6／Vue／Browser E2E 情境；
- `@cucumber/cucumber` 無法觸及 Go `internal/*`／`-race` 領域邊界，且與現有 Vitest 及 B3a Playwright evidence pipeline 產生重疊與整合成本；
- 兩者皆不涵蓋 native macOS `.app` 層。

因此，**本 spike 不強行選定或導入 runner**，維持 **`D5`（`internal/bddtrace` + `check-bdd-trace.mjs`）持續有效**，並保留 `docs/architecture/sdlc-bdd-ddd-tdd-reference.md` 附錄 A.4 與 §10 現況措辭（「**runner 不是通用 BDD 的必備條件**」）。

### 3.2 提交 Owner 裁決之選項（供 `D6b` 完成後拍板）

待 `D6b` 受控 browser 試跑完成後，請 owner 就以下三個方向裁決（`D7b` 須待本裁決與依賴核准後始得立項實作）：

1. **選項 A（建議）：維持 `D5` 為正式跨層追蹤機制，不導入 Gherkin runner**
   - 理由：零額外相依成本、100% 覆蓋 Go / Vitest / Playwright 三層且不破壞既有分層測試邊界；持續受 CI `go test -race` 與 `check-bdd-trace.mjs` 守門。
2. **選項 B（僅後端 Bounded Slice）：在 `D7b` 僅針對純 Go `.feature`（例如 `escalation.feature`）導入 `godog`**
   - 限制：必須依 `D7b` 條件限定為單一具名 vertical slice，新增 `go.mod` 依賴須經 owner 核准；前端與跨層情境仍維持 `D5` 追蹤，**不得**把 `D5` 標為 superseded。
3. **選項 C（僅瀏覽器 E2E Bounded Slice）：在 `D7b` 僅針對 browser E2E（例如 `plan-gate.feature`）試用 `@cucumber/cucumber` 包裝 Playwright**
   - 限制：不得取代 Go `-race` 或 Vitest 元件測試，須整合進 B3a evidence 契約且 lockfile 變更須經 owner 核准；其餘層級仍以 `D5` 為主。
