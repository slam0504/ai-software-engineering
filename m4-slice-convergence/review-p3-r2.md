m4-slice-convergence-p3 第 2 輪審查：需修正。前輪要求的操作與風險決議斷言已補上，但新增 Plan 的 scenario 引用仍不符合正式後端契約。

- 基準 SHA：`fcdeea36cab38cf7ac6a3c3c3faeb4c1946eefa5`
- 受審 SHA：`8a09313de5a4df85c56561e5faee4bc32258c5e8`
- 審查依據：草案 4.4、階段規劃書、指定交接紀錄及第 1 輪審查紀錄。
- HEAD 與本機遠端追蹤分支均符合受審 SHA；基準為其祖先。審查前後工作樹乾淨，未修改檔案或執行 Git 寫入。

**問題清單**

1. **[P2] 新增 Plan 引用 scenario 名稱，仍無法滿足「可送核 Plan」要求。**

   [sc4-authoring-to-gate3.spec.ts:604](/Users/eason/playground/project/ai-software-engineering-m4-p3/frontend/e2e/sc4/sc4-authoring-to-gate3.spec.ts:604) 新增 `scenarios: ["Complete flow"]`，但同檔第 571 行建立的 Spec 沒有任何 scenario tag。正式後端的 [app.go:4544](/Users/eason/playground/project/ai-software-engineering-m4-p3/app.go:4544) 明定只擷取 Scenario 上一行的 `@tag` 作為 ID；Scenario 名稱不能作為引用。送核時會經 `gate1ScenarioIDs` 與 `plan.Validate` 檢查，因此此引用會遭拒絕。

   目前 mock 僅檢查已提交便建立 Gate 2，故測試仍可能通過。這是依正式程式路徑判定的契約不一致，本次未實跑後端重現。

   **修正：**在 Spec 的 Scenario 上方加入例如 `@SC4`，並將 Plan 改成 `scenarios: ["SC4"]`；保留目前內容與操作順序斷言。不需在 mock 重寫完整後端驗證。

**前輪問題複核與範圍核對**

- Plan 編輯、儲存、預覽及確認提交已實際操作，並精確斷言內容、提交訊息、Plan ID 與呼叫順序；操作缺口已修正，但內容有效性仍有上述問題。
- `G2-SC4` 已精確斷言 T1、`medium` 與 `SC4 risk selection`；TaskRun 也改從已記錄的風險決議取得等級。前輪第 2 項已修正。
- 基準至受審 SHA 恰為規劃限定五檔；本輪修正僅變更 SC4 spec。未變更 Go 或 backlog。
- 權限模板符合現有 schema v1 parser；預設 E2E 設定已排除 `sc4/**`，SC4 使用獨立設定。

**本次驗證結果**

- 通過：`typecheck:e2e`、`vue-tsc --noEmit`、`gofmt -l .`、兩組 SHA-256 清單及指定 SHA 範圍的 `git diff --check`。
- 通過：以記憶體內轉譯執行模板三項直接斷言，未寫入檔案。
- Vitest 定向測試未啟動：載入設定時寫入 `.vite-temp` 遭 `EPERM`。
- SC4 Playwright `--list` 未完成：建立 transform cache 遭 `EPERM`。本次未取得瀏覽器測試結果。

**未驗證項目**

- 完整 Vitest、Vite build、SC4 瀏覽器實跑及 Go build／vet／race tests 未於本次重跑；唯讀限制阻擋必要的暫存或產物寫入。
- 交接記載上述完整驗證通過，包括 728 項單元測試及 1 項 SC4 測試；本次未取得完整原始輸出，僅列為執行者回報。
- 真實 Wails、CLI、GitHub 與後端治理整合未驗證；mock 走查不能作為完整實機 SC4 驗收或使用者驗收證據。

**試跑觀察**

唯讀環境阻擋 Vitest／Playwright 的快取寫入，未放寬沙箱；Playwright 暫存位置已指定於工作區既有產物目錄。Git 回報系統快取寫入警告，但 SHA、差異及工作樹查詢成功。本次未安裝依賴，無新增環境準備時間可回報。上述限制請由整合者轉記試跑紀錄。

審查結論：需修正