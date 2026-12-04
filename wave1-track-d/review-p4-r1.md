wave1-track-d-p4 第 1 輪審查：需修正。既定檢查均通過，但額外反例確認 validator 存在兩項資料驗證缺漏。

- **基準 SHA**：`3326bba794a0617020000e954413ba6bb49beb7f`
- **受審 SHA**：`a320b5776e707c20893f658a1745ec29943c3e89`
- **交接紀錄**：[handoff-p4.md](/Users/eason/playground/project/ai-software-engineering-records/wave1-track-d/handoff-p4.md)
- **審查依據**：工作流草案 §4.4、規劃書 `wave1-track-d-plan-v1` 的 p4 範圍與完成條件，以及本次純本地整合限制。

**問題清單**

1. **[P2] 選填欄位存在時，未檢查 Schema 要求的型別。**  
   [validate-d6a-observation.mjs:214](/Users/eason/playground/project/ai-software-engineering-wave1-s4/.github/scripts/validate-d6a-observation.mjs:214) 只在 `inconclusive` 狀態檢查 `inconclusive_reason`；[同檔第 242 行](/Users/eason/playground/project/ai-software-engineering-wave1-s4/.github/scripts/validate-d6a-observation.mjs:242) 只在特定分類檢查 `candidate_rule_summary`。但 Schema 規定這兩個欄位一旦存在，都必須是字串。

   重現：以 selftest 的合法 `no_candidate_found` 資料為基底，加入 `inconclusive_reason: {"bad":true}` 與 `triage.candidate_rule_summary: 17`。函式回傳 `[]`，CLI 也回傳 exit 0、印出 `D6a observation OK`，讓不符合 Schema 的資料被當成有效證據。

   **修正要求**：補上兩個欄位存在時的型別檢查，保留既有條件式必填規則，並加入對應回歸測試。

2. **[P2] 不存在的日期仍被判定為有效 RFC3339 時間。**  
   [validate-d6a-observation.mjs:100](/Users/eason/playground/project/ai-software-engineering-wave1-s4/.github/scripts/validate-d6a-observation.mjs:100) 使用正規表示式與 `Date.parse` 檢查；後者會將部分無效日期自動換算成其他日期。

   重現：將合法資料的 `created_at` 改為 `2026-02-30T10:00:00Z`。函式回傳 `[]`，CLI 回傳 exit 0，與程式宣告的「valid RFC3339 timestamp」不符。

   **修正要求**：補上實際日曆日期有效性檢查，加入無效日期與合法閏日的回歸測試。

**驗證結果**

本輪實際執行／核對：

- HEAD 等於受審 SHA；基準為受審版本的祖先，且本地整合分支、base tag、plan tag 均指向指定基準。
- 差異僅新增規劃允許的 4 個檔案，且逐位元組比對與唯讀參考來源一致。
- commit 的 `Refs`、`Phase` trailer 符合 §5.1。
- Node.js `v26.13.1`：D6a selftest **7 passed、0 failed**；workflow／syntax selftest **50 passed、0 failed**。
- 兩組 `SHA256SUMS` 檢查、指定 SHA 範圍的 `git diff --check` 均通過。
- 契約引用的三份架構文件存在。
- CLI 經 `/dev/stdin` 測試：合法資料 exit 0；不合法的預期失敗測試授權 exit 1；上述兩項缺漏均重現為錯誤接受。
- 審查前後工作樹乾淨，HEAD 未變；未修改檔案或執行 git 寫入。

**未驗證項目**

- Go／前端完整測試、build、typecheck 及跨階段整合：本輪未執行，依規劃留待整合階段驗證。
- D6b browser 試跑與 native 行為：未執行，仍未授權。
- 遠端推送、CI、MR 與跨環境接手：純本地試跑範圍內未驗證；未推送不列為缺失。
- 交接引用的 `SPEC.md` 未在本次查閱位置取得，未獨立核對其條文；本輪範圍依使用者指示與已讀規劃書判定。
- Schema 未使用獨立 draft 2020-12 引擎驗證；既有 selftest 的 JSON 解析與局部斷言不能代表完整 Schema 相容性。

**試跑觀察**

- 交接記載先前 CLI 測試使用 `/tmp`，偏離本次全域暫存目錄規則；本輪改用記憶體與 stdin，未建立暫存檔。
- 唯讀環境阻擋 heredoc 的暫存檔建立，改用 `node -e` 後完成反例驗證。
- 系統 git 輸出 xcrun 快取寫入遭拒訊息，但相關唯讀指令仍回傳 exit 0 並取得結果。
- 交接所載環境準備與約 75 秒執行時間屬執行者紀錄，本輪未獨立量測。
- 精確提取來源檔案已確認，但來源本身的驗證缺漏仍需處理；現有測試通過不足以支持本輪通過。

審查結論：需修正