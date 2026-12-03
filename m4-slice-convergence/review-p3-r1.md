m4-slice-convergence-p3 第 1 輪審查：需修正。五檔範圍、軌道 D 剝離及權限模板符合規劃，但 SC4 走查有兩項驗證缺口。

- 基準 SHA：`fcdeea36cab38cf7ac6a3c3c3faeb4c1946eefa5`
- 受審 SHA：`eaf85bd03adae5c336f4ee1e0e4449692d7ed607`
- 依據：草案 4.4、階段規劃書及指定交接紀錄。
- 本機 HEAD 與本機遠端追蹤分支均符合受審 SHA；基準是其祖先。審查前後工作樹乾淨，未修改檔案或執行 Git 寫入。

**問題清單**

1. **[P2] SC4 未實際走過 Plan 編輯與儲存。**  
   [sc4-authoring-to-gate3.spec.ts:522](/Users/eason/playground/project/ai-software-engineering-m4-p3/frontend/e2e/sc4/sc4-authoring-to-gate3.spec.ts:522) 建立 `plan/P1.yaml` 後，僅填寫送核用的 Plan ID，隨即提交 Gate 2，沒有修改編輯器內容、儲存或提交 Plan。骨架仍包含空白 `analysis_base_commit`、task title 等欄位；正式後端會讀取 committed plan 並執行驗證，但 mock 無條件建立核可請求。因此，即使 Plan 編輯或儲存流程損壞，此測試仍可能通過，無法支持 C2 的「plan 編輯 → Gate 2」承諾。  
   **修正：**在同一走查中編輯並儲存可送核的 Plan，操作所需提交步驟，並斷言 mock 收到預期內容與操作順序；不必在 mock 重寫完整後端驗證。

2. **[P2] 未驗證風險決議實際送出的值。**  
   [sc4-authoring-to-gate3.spec.ts:287](/Users/eason/playground/project/ai-software-engineering-m4-p3/frontend/e2e/sc4/sc4-authoring-to-gate3.spec.ts:287) 的 `GateDecide` 雖收集 `recordedRiskSelections`，後續沒有斷言；即使收到空陣列也會核可。TaskRun 又直接固定為 `medium`。因此，UI 選擇 `medium` 並填寫理由，不能證明兩者已傳至 binding。  
   **修正：**斷言 `G2-SC4` 收到 T1 的 `SelectedRiskTier: 'medium'` 與 `OverrideReason: 'SC4 risk selection'`，缺漏或值錯誤時測試必須失敗。

**範圍與設定核對**

- 差異恰為限定五檔：`planTemplates.ts`、其測試、預設 Playwright 設定、SC4 設定及 SC4 spec。
- 受審變更未包含 `VerifyAuditLog`、`AdmissionStatus`、`ensureAdmission` 或 `auditChain`；未變更 Go 或 backlog。
- 權限骨架為 `permission_schema: 1` 與空的 `allow`／`ask`／`deny` 陣列，符合現有 Go parser 契約。
- SC4 使用獨立目錄、單一 worker、零重試、preview server 與系統 Chrome，設定合理；執行前須先建置。`reuseExistingServer: true` 允許沿用既有服務，重跑時須確認服務對應受審建置。

**本次驗證結果**

- 通過：前端 `vue-tsc --noEmit`、`typecheck:e2e`、模板三項直接斷言、兩組 SHA-256 清單及指定 SHA 範圍的 `git diff --check`。
- SC4 `--list` 成功列出一檔一測試。
- 預設 suite 靜態設定已排除 `sc4/**`；動態收集因 Playwright transform cache 寫入遭 `EPERM`，未完成。
- Vitest 定向測試因無法寫入 `.vite-temp` 而未啟動。
- SC4 實跑未取得測試結果；等待期間中止，結束時另回報無法寫入 `.last-run.json`，不得記為通過。

**未驗證項目**

- 本次未重跑完整 Vitest、Vite build、Go build／vet／race tests 與 gofmt。交接紀錄記載其通過，但本次未取得完整原始輸出，僅列為執行者回報。
- 既有 `.last-run.json` 顯示 passed，未綁定 SHA，不能作為本次獨立重跑證據。
- 真實 Wails、Claude CLI、GitHub 與後端治理流程未驗證；目前走查使用 mock，不能據此宣告完整實機 SC4 驗收。

**試跑觀察**

唯讀環境阻擋 Vitest／Playwright 的暫存與結果寫入；未放寬沙箱。Git 亦回報系統快取寫入警告，但 SHA、差異及工作樹查詢成功。審查環境未重新安裝依賴；交接記載的安裝時間未於本次重測。上述限制與兩項測試缺口應由整合者轉記試跑紀錄。

審查結論：需修正