wave2-track-d-p1 第 1 輪審查結果：需修正。發現兩項信任邊界問題。

- 基準 SHA：`6efa3171d79992db3ef3bbb2cc9bdf358200c20f`
- 受審 SHA：`c9fc70a00cfe0b2849b58840d25ae975a68cb3f5`
- 審查依據：git-branch-workflow 草案 4.4、專案規劃書及指定交接紀錄。
- 本次 HEAD 等於受審 SHA；基準為其祖先；工作樹無未提交變更。全程未修改檔案或執行 git 寫入。

**問題清單**

1. **[P2] ReconcileBindings 遇到讀取異常時略過信任檢查。**  
   [internal/gatepolicy/tca.go:422](/Users/eason/playground/project/ai-software-engineering-wave2-s1/internal/gatepolicy/tca.go:422) 新增的命令檢查，只在 subject 可解析、`LoadAt` 成功且 task 存在時執行；其餘情況直接繼續。若 plan 讀取失敗，但 oracle 與其餘 binding 檢查成功，方法仍可能回傳沒有原因、沒有錯誤，讓既有核可繼續呈現 Active，違反 fail-closed（異常時預設拒絕）語意。  
   應明確回傳解析失敗、讀取失敗及 task 不存在的錯誤，並補上綁定 repoRoot 的 reconciliation 測試。此問題由程式路徑確認，未執行動態重現。

2. **[P2] 反斜線正規化造成驗證與執行指向不同檔案，可漏掉 symlink escape。**  
   [internal/gatepolicy/tca.go:579](/Users/eason/playground/project/ai-software-engineering-wave2-s1/internal/gatepolicy/tca.go:579) 與 [internal/evidence/runner.go:711](/Users/eason/playground/project/ai-software-engineering-wave2-s1/internal/evidence/runner.go:711) 將相對目標中的 `\` 改成 `/`，但 [runCommand:353](/Users/eason/playground/project/ai-software-engineering-wave2-s1/internal/evidence/runner.go:353) 執行原始參數。macOS／Unix 允許檔名含反斜線，例如 `sh` 的參數 `scripts\run.sh`：驗證器檢查 `scripts/run.sh`，實際讀取的卻是含反斜線的檔案。如果後者是指向 repo 外的 symlink，便可能通過檢查。  
   應依實際平台檢查原始路徑，或明確拒絕這類反斜線輸入，並補上包含該檔名之 committed symlink 測試。Evidence helper 雖已存在於基準，本次將它啟用於 TCA Run／runCommand，仍須處理此缺口。此為靜態推導，未執行逃逸重現。

**範圍與保留項目**

- 差異嚴格限於規劃允許的 7 個檔案；未修改 D2a、D4 實作、前端或 backlog。提案中的 D4 依賴屬未來啟用條件。
- `impl_evidence.go` 與 `impl_evidence_test.go` 在兩個 SHA 的 Git blob 完全相同，沒有覆蓋或回退；但共用 `runCommand` 行為已改變，仍需回歸驗證。
- 基準中 140 行既有 `@bdd-scenario:` 註解逐檔比對完全保留。
- repo／workDir、命令、外部絕對路徑、URL／UNC、路徑穿越及一般 symlink escape 均有檢查與負面測試；上述兩項問題使本輪尚不能確認完整符合信任邊界要求。
- Sandbox 文件保留 owner 立項與退出條件，未將目前宿主執行方式宣稱為完整隔離沙箱。

**驗證結果**

- `gofmt -l .`：exit 0，無輸出。
- `git diff --check <基準> <受審>`：exit 0。
- `node .github/scripts/check-bdd-trace.mjs`：通過，8 features、71/71 active scenarios covered、162 test mappings。
- `go test -race ./internal/gatepolicy/... ./internal/evidence/... -count=1`：未能啟動測試；Go 建立建置目錄時遭唯讀沙箱拒絕，exit 1。

**未驗證項目**

- 本次未完成 Go 單元測試、race、App TCA 測試、build／vet及全套整合驗證。交接紀錄載有階段執行者的通過結果，但不視為本次獨立重跑。
- 兩項問題的動態重現、修正後回歸測試，以及 sandbox 選型的平台能力與實際隔離效果，均未驗證。

**試跑觀察**

- 唯讀限制阻擋 Go 建置目錄建立；未繞過限制。
- Git 多次顯示無法建立 `/tmp/xcrun_db-*` 的環境訊息，但本次 SHA、diff、blob 與狀態查詢均取得結果。
- 首次以 shell here-document 執行比對遭暫存檔限制，改用不需暫存檔的 `python3 -B -c` 後完成核對。
- 交接紀錄明載分支尚未推送；本次結論只綁定指定本機受審 SHA，未確認遠端狀態。

審查結論：需修正