wave1-track-d-p2 第 1 輪審查：發現 2 項需修正問題，均涉及 BDD 追溯資料的準確性。

- 基準 SHA：`3326bba794a0617020000e954413ba6bb49beb7f`
- 受審 SHA：`50fe69421902d2e2d2071c9cfe34e92907e102bc`
- 依據：草案 4.4、p2 規劃書及指定交接紀錄。
- 範圍：純本地整合試跑；未推送遠端不列為缺失。

**問題清單**

1. **[P2] TypeScript 測試名稱遇到不同種類的引號會被截斷。**  
   [Node 解析式](/Users/eason/playground/project/ai-software-engineering-wave1-s2/.github/scripts/check-bdd-trace.mjs:10) 與 [Go 解析式](/Users/eason/playground/project/ai-software-engineering-wave1-s2/internal/bddtrace/scanner.go:38) 都允許任一種類的引號結束名稱，沒有核對起始引號。本次實測已有 3 筆映射受影響，例如 `WorkspaceConfirmBanner.test.ts:27` 的完整名稱包含 `role="alert"`，報告卻只保留 `required && !confirmed：role=`。這會使報告記錄錯誤名稱，也可能讓 registry 無法找到實際存在的完整名稱。請修正兩份解析器，並補上混用引號及跳脫字元的回歸測試。

2. **[P2] PG-03、PG-04 的 Go 映射未驗證對應 scenario 的核可規則。**  
   [PG-03 標記](/Users/eason/playground/project/ai-software-engineering-wave1-s2/internal/plan/riskpolicy_test.go:15) 指向 `TestComputeMinimum`，只驗證最低風險計算；[PG-04 標記](/Users/eason/playground/project/ai-software-engineering-wave1-s2/internal/plan/validate_test.go:57) 指向 `TestValidateRiskErrorsWrapSentinel`，只驗證 plan 風險錯誤分類。兩者都沒有操作核可者的 `selected_risk_tier`／`override_reason`，與 [scenario 要求](/Users/eason/playground/project/ai-software-engineering-wave1-s2/docs/architecture/features/plan-gate.feature:21) 不符。請移除不準確的映射，改指向實際驗證該行為的既有測試；[TestGate2BuildDecisionApproved](/Users/eason/playground/project/ai-software-engineering-wave1-s2/internal/gatepolicy/gate2_test.go:329) 已包含相關案例，可供核對。兩個 scenario 另有 E2E 映射，本項不代表完全沒有測試覆蓋。

**本次驗證結果**

- HEAD 等於受審 SHA；基準 SHA 是其共同祖先；工作樹與 index 均無未提交變更。
- 差異為 49 檔、1853 行新增。程式化比對確認 33 份既有測試僅增加標記與空註解行，8 份 feature 僅增加 tag；`app_tca_test.go` 未夾帶 D3 實作。
- Node 追溯檢查通過：8 features、71/71 active scenarios、162 mappings。這是 metadata 映射完整率，不代表完整行為驗收。
- Node 兩份腳本語法檢查、JSON 解析、Markdown 重複輸出一致性，以及缺少／多個 ID 的拒絕檢查通過。
- 新增 Go 套件的 `gofmt`、兩組 SHA-256 清單及指定 SHA 差異的 `git diff --check` 通過。
- 實測確認問題 1 的 3 筆名稱截斷。

**未驗證項目**

- `go test -race ./internal/bddtrace/... -count=1` 在建立工作目錄時遭唯讀限制拒絕，尚未執行測試。
- 未重跑 npm 安裝、前端測試／build／typecheck／selftests、Go 全量 build／vet／race tests；這些需要寫入產物或暫存資料。交接所列通過結果屬執行者回報，本次未獨立重驗。
- 未執行 Go／Node 報告的執行結果比對、瀏覽器 E2E，以及全階段合併後整合驗證。

**試跑觀察**

- 全程未修改 repo 或執行 git 寫入。
- Git 唯讀查詢雖成功，仍出現 macOS `xcrun` 快取寫入被拒訊息。
- 交接記載曾使用 `/tmp` 產生報告，與全域暫存路徑規則不符；後續應改用工作目錄內 `.scratch/`。本次沒有建立暫存檔。
- 整合分支目前已前進至其他 SHA；本紀錄仍僅綁定上述基準與受審 SHA，後續同步或解決衝突須依 4.4 重驗受影響部分。

審查結論：需修正