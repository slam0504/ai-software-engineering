# D6a：AI 探索式測試與規格回饋流程契約（App. A.5）

> **狀態**：設計契約已完成（D6a 工程草擬）；**探索範圍與界線需 owner 裁決**；**D6b 受控 browser 試跑目前未授權（`未授權`，須另行取得 owner 執行授權）**。
> **依據**：`docs/architecture/pre-m4-readiness-backlog.md`（D6、rev79）、`docs/architecture/sdlc-bdd-ddd-tdd-reference.md`（v2.1 §5 與附錄 A.5）、`docs/architecture/external-references.md`（§0、§2.6、§3.1）。
> **基底**：B3a browser E2E harness（fake／replay provider、disposable workspace、browser network guard）。

---

## 1. 目標選擇與範圍（Target Selection & Scope）

每次探索式測試前必須先建立書面探索目標（Exploration Charter），不得無目標漫遊或任意修改規格：

1. **對齊既有規格與風險**：
   - 目標必須明確錨定 `docs/architecture/features/*.feature` 的既有 Rule／Example 及其穩定 scenario ID（例如 `DS-E1`、`PG-01`、`SPE-10`、`WC-01`），或具名之高風險邊界（例如非同步競態、fail-closed gate、錯誤復原、狀態機交錯）。
   - 嚴格區分兩種探索任務：
     - **A 類（既有 Rule 盲區探查）**：針對已核准 Rule／Example 尋找尚未測出的邊界條件或交互干擾。
     - **B 類（未規格化邊界探查）**：觀察跨元件、跨分頁、或未明定行為；產出僅能作為候選規格回饋，不得自動升格為驗收要求。
2. **Owner 決策閘（Scope Gate）**：
   - 本文件定義流程與證據契約；**實際執行時的具體探索範圍、風險優先序與數值界線，需由 owner 裁決核准**。
   - **D6b 執行授權閘**：即使本契約已完成，**D6b 受控 browser 試跑仍須另行取得 owner 明確執行授權**，並鎖定單一 `source`、`build` 與 `commit_sha`（40-hex OID）。

---

## 2. 硬性界線（Hard Boundaries）

所有受控探索（含未來獲授權之 D6b）必須同時滿足以下五項硬性界線，違反任一項即判為無效／違規執行：

| 維度 | 強制規則 | 驗證方式 |
|---|---|---|
| **資料與 Provider** | 僅限 **fake 或 replay provider**（例如 B3a 受控假 CLI／replay server）；禁止接線真實 LLM API 或真實 GitHub API。 | `boundaries.provider_mode ∈ {"fake", "replay"}` |
| **帳號與外部服務** | 嚴禁使用真實帳號、真實 token、真實憑證或外部網路服務；browser context 必須掛載 offline/loopback network guard。 | `boundaries.real_accounts_used === false` 且 `boundaries.external_network_blocked === true` |
| **工作區與副作用** | 僅限**拋棄式隔離暫存 workspace**（disposable temp workspace）；嚴禁觸碰使用者真實家目錄、開發中 working tree 或正式狀態目錄。 | `boundaries.disposable_workspace === true` |
| **時間與資源上限** | 每次探索必須設定單次時限（`time_budget_seconds`）與步驟上限，並標註為有界試跑；**具體預設數值待 owner 裁決，不得沿用外部專案（如 RB）預設值**。 | `boundaries.time_budget_seconds > 0` |
| **環境與外推界線** | Browser 探索經由 B3a harness 驗證前端與受控後端流程，**瀏覽器結果絕對不能外推到 native 路徑**（macOS WKWebView、`.app` 打包、Finder 啟動、系統權限）。 | `scope_claim.cannot_extrapolate_to_native === true` |

### 明確禁止事項（`external-references.md` §0, §2.6）
- 禁止使用 AI 自動起草或逕行修改正式業務規則（no AI-drafted rules）。
- 禁止導入 OCR、RAG 檢索增強生成，或多角色／多租戶權限技術棧。
- 禁止以「補回歸測試」為名義偷偷提高既有驗收門檻（App. A.5）。

---

## 3. 觀察證據 Schema 與結果解讀規則

所有探索產出必須符合 `schemas/exploratory-observation.schema.json`，並通過 `.github/scripts/validate-d6a-observation.mjs` 檢查。

### 3.1 必填證據欄位
- **身份與版本鎖定 (`source`)**：`repo`、`ref`、`commit_sha`（40 字元完整 hex OID）、`build_id`、`mode`（固定為 `browser_fake_replay`）。
- **目標與界線 (`target`, `boundaries`)**：對應的 `feature_file`、`related_scenario_ids`（須對齊 D5 scenario ID）、`risk_area`、`goal`、以及 §2 五項硬性界線宣告。
- **重現步驟 (`repro_steps`)**：有序陣列，每步包含 `step_index`、`action`、`observed`（若 `status === "candidate_found"`，則不得為空）。
- **原始佐證 (`artifacts`)**：
  - `screenshots`：擷取影像路徑與 SHA-256 摘要；
  - `console_logs`：browser console / uncaught error 日誌路徑與 SHA-256 摘要；
  - `network_logs`：network guard 攔截／放行紀錄路徑與 SHA-256 摘要。
- **結果狀態與解讀限制 (`status`, `scope_claim`)**：
  - `status ∈ {"candidate_found", "no_candidate_found", "inconclusive"}`。
  - **`no_candidate_found` 語意限制**：當未發現候選問題時，必須顯式記錄 `scope_claim.claims_bug_free === false` —— **「沒有發現候選」只證明本次受控流程有執行，絕不證明產品沒有缺陷**。
  - **`inconclusive` 語意限制**：凡屬 harness 崩潰、browser 啟動失敗、setup／fixture 錯誤、port 佔用或環境基礎設施異常（infrastructure failure），一律標記為 `status: "inconclusive"` 並填寫 `inconclusive_reason`，**不得記為通過（`no_candidate_found`），亦不得記為產品紅燈測試**。

---

## 4. 結果分流與授權矩陣（App. A.5）

所有探索結果在寫入檔案後**一律先視為 `observation`（觀察紀錄）**，不可直接當作已確認需求或產品缺陷結論，必須依下表分流並取得對應授權：

| 觀察分類 (`triage.classification`) | 定義 | 必要前置授權 (`triage.authorization_status`) | 允許的後續行動 | 禁止事項 |
|---|---|---|---|---|
| `existing_rule_regression` | 重現步驟明確違反 `.feature` 中已核准的既有 Rule／Example | **已授權之既有 bugfix scope**（`authorized_bugfix_scope`） | 進入標準 TDD 循環（依授權寫預期於目標 assertion 失敗的紅燈測試 → 修復 → 照一般 code review 推進） | 不得藉機修改或提高既有 Rule 驗收門檻 |
| `candidate_rule_or_scope_change` | 發現需新增或修改 Rule、改變範圍、調整驗收門檻或涉及商業選擇 | **Owner 或明確授權決策者核准**（`pending_owner_approval` → `approved_by_owner`） | 先整理為 **candidate Rule／Example** 提案送審；取得 owner 核准後才得寫入 `.feature` 檔並進入 BDD／TDD | 未核准前嚴禁寫入正式 `.feature`、嚴禁自訂紅燈門檻 |
| `infrastructure_inconclusive` | Setup、假 provider、Playwright 環境或基礎設施失敗 | 無須功能授權（屬 harness 修復） | `status` 固定記為 `inconclusive`，追蹤並修復測試環境／harness 問題 | **Setup 或環境失敗不算紅燈**，不得歸類為產品缺陷或 `no_candidate_found` |
| `no_issue_observed` | 本次有界探索在目標範圍內未發現候選異常 | 不適用（或維持既定探索紀錄） | 封存完整 observation 證據包；僅證明本次流程已執行 | 嚴禁宣稱「產品無缺陷」或「已涵蓋 native 路徑」 |

### 紅燈測試撰寫前置條件（強制檢查）
只有同時符合以下兩項條件，才允許將探索發現轉為「預期會在目標 assertion 失敗」的紅燈測試（`triage.expected_red_test_authorized === true`）：
1. 已完成上述 **結果分流（triage）**，且結果**不屬於** `infrastructure_inconclusive` 或 `no_issue_observed`；
2. 已取得對應類別的 **授權**（`existing_rule_regression` 須具 `authorized_bugfix_scope`；`candidate_rule_or_scope_change` 須具 `approved_by_owner`）。

---

## 5. 與 D5／D7 的關係

- D6a 的 `target.related_scenario_ids` 直接引用 D5 在 `docs/architecture/features/*.feature` 定義的穩定 scenario ID，不另建平行編號系統。
- 只有在 D6a 獲 owner 裁決範圍界線並取得授權完成 **D6b 受控試跑** 之後，才進入 `D7` 的下一階段考量（`D7a` 本身已完成評估並待 owner 裁決）。
