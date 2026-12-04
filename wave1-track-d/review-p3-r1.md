wave1-track-d-p3 第 1 輪審查需修正：發現 1 項 A9 fixture 驗證缺口。

- 基準 SHA：`3326bba794a0617020000e954413ba6bb49beb7f`
- 受審 SHA：`4a92c2420a82ab04d994e0cfe9b72ca3818442b9`
- 交接紀錄：[handoff-p3.md](/Users/eason/playground/project/ai-software-engineering-records/wave1-track-d/handoff-p3.md)
- 審查依據：工作流草案 §4.4、Track D 規劃書與指定兩個 SHA 的完整差異。

### 問題清單

**[P2] A9 合成 repo 尚未連接至 Facts 重建，無法驗證保存的檔案足以重放場景。**

[buildA9SnapshotFromFixture](/Users/eason/playground/project/ai-software-engineering-wave1-s3/internal/domainspec/a9_fixture_test.go:84) 直接使用 `RecordedDigests`、checkpoint 風險欄位與固定的 policy 建立 Facts，沒有從 `Artifacts` 解析或重算。[合成 repo 測試](/Users/eason/playground/project/ai-software-engineering-wave1-s3/internal/domainspec/a9_fixture_test.go:303) 則只確認同一份字串的雜湊一致、兩版內容不同，以及 `git show` 能讀回寫入內容；未將該 repo 產生的資料交給場景驗證。

因此，例如把兩版 plan 的 `planner_risk_tier` 一起改錯、但保留版本間其他差異，現有斷言仍無法發現保存檔案與 checkpoint 不一致。這使文件所稱的「A9 穩定 fixture 回歸底座」缺少關鍵證據。

此外，[corpus 比對](/Users/eason/playground/project/ai-software-engineering-wave1-s3/internal/domainspec/a9_fixture_test.go:223) 未比對讀入的 `corpusCase.GoVerdict`；pass 側的預期 `RiskDecisions` 又由待驗的 `BuildShadowRiskDecisions` 產生，不能支持文件所稱已重建相同 `GoVerdict`。

修正要求：連接保存檔案／合成 repo 與 Facts 重建，加入能偵測 artifact 與 checkpoint 不一致的測試，並使用 frozen corpus 的 `GoVerdict` 作獨立比對。若本階段僅交付固定 Facts 回歸，應明列完整場景重放仍未完成，收斂文件的完成宣稱。

### 驗證結果

本次獨立執行：

- HEAD、分支頂端與交接紀錄的受審 SHA 一致。
- 基準 tag、兩個 SHA 的 merge-base 均為指定基準 SHA。
- 差異恰為規劃指定的 6 個檔案；工作樹乾淨。
- `git diff --check`、全 repo `gofmt` 檢查通過。
- `schemas/codex`、`docs/architecture` 的 checksum 檢查通過。
- `frontend/dist/index.html` 存在。
- 靜態核對確認 AST 來源已改為 `app_gate.go`，`parseScenarioTags` 位於 `app_plan.go:349`；未修改正式 Gate 判定路徑。

### 未驗證項目

- 嘗試執行 `go test -race ./internal/domainspec/... -count=1`，但 Go 在建立工作目錄前即停止：指定的工作區內暫存目錄不存在，唯讀環境也無法建立。測試未啟動。
- 未重跑 `go build`、`go vet`、全量 race tests 與前端建置；交接紀錄記載這些項目通過，但本次未取得原始執行輸出，不能列為獨立驗證通過。
- 未執行前端單元測試、E2E 或跨階段整合驗證，留待整合者依規劃執行。

### 試跑觀察

- 本輪明確限定純本地整合；未推送遠端符合授權範圍，不列為缺失。
- Git 讀取時出現 macOS `xcrun` 暫存快取寫入遭拒訊息，但讀取指令仍回傳成功並取得 SHA／差異。
- 交接紀錄記載環境準備耗時 12 秒；本次未重新量測。
- 本次未修改檔案，未執行任何 Git 寫入。

審查結論：需修正