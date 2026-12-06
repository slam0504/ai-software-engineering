wave2-track-d-p1 第 2 輪審查通過。r1 兩項 P2 問題已於程式路徑修正，未發現新的阻擋問題或範圍漂移；Go 動態驗證仍受唯讀環境限制。

- 基準 SHA：`6efa3171d79992db3ef3bbb2cc9bdf358200c20f`
- 受審 SHA：`ca1f81fa70da668c298ebbe25956898daf78a3ea`
- 前次受審 SHA：`c9fc70a00cfe0b2849b58840d25ae975a68cb3f5`
- 審查依據：git-branch-workflow 草案 4.4、專案規劃書、指定 r1 審查紀錄與交接紀錄。
- 本次 HEAD 等於受審 SHA，基準為其祖先；審查前後工作樹均無未提交變更。全程未修改檔案或執行 git 寫入。

**問題清單與 r1 修正核對**

本輪無新增阻擋問題。

1. **r1 P2：ReconcileBindings fail-closed——已修正。**  
   [tca.go:404](/Users/eason/playground/project/ai-software-engineering-wave2-s1/internal/gatepolicy/tca.go:404) 在綁定 repoRoot 時，現在獨立執行信任檢查，不再依附 `oracle_surface` binding 是否存在。repoRoot、subject、base_commit binding、loader、plan 讀取、task 查找及命令驗證任一步失敗，均回傳錯誤。  
   已追查 Gate 的核可、清單偵測及 reconciliation 呼叫端，均會傳遞該錯誤，沒有把錯誤轉成成功結果。新增的 [回歸測試](/Users/eason/playground/project/ai-software-engineering-wave2-s1/internal/gatepolicy/tca_test.go:980) 涵蓋正常路徑、subject 格式錯誤、LoadAt 失敗、task 不存在、缺少 base_commit 且無 oracle_surface，以及不受信任命令。

2. **r1 P2：反斜線路徑繞過——已修正。**  
   Gate 與 evidence helper 已移除將反斜線轉為正斜線的目標路徑正規化，改為直接拒絕含反斜線的路徑或命令 token；`--flag=value` 的值也會檢查。原本「驗證 `scripts/run.sh`，執行含反斜線檔名」的分歧已消除。  
   [Run:191](/Users/eason/playground/project/ai-software-engineering-wave2-s1/internal/evidence/runner.go:191) 在建立 worktree 前檢查命令；[runCommand:344](/Users/eason/playground/project/ai-software-engineering-wave2-s1/internal/evidence/runner.go:344) 再依實際執行目錄檢查。測試包含實體反斜線檔名、escaping symlink、committed symlink、Gate 決議與 reconciliation，以及直接呼叫 runCommand 的拒絕斷言。

**範圍核對**

- 相對基準的差異仍僅涉及規劃允許的 7 個檔案；r2 相對 r1 僅修改 Gate／runner 實作及其測試，共 4 個檔案。
- `impl_evidence.go`、`impl_evidence_test.go` 在基準與受審 SHA 的 Git blob 完全相同。
- 基準既有 `@bdd-scenario:` 行逐檔比對均保留。
- 未帶入 D2a、D4 實作、前端或 backlog 修改。Sandbox 提案仍保留 owner 立項及退出條件，未將現行宿主執行方式視為完整隔離沙箱。

**驗證結果**

- `gofmt -l .`：exit 0，無輸出。
- `git diff --check <基準 SHA> <受審 SHA>`：exit 0。
- `node .github/scripts/check-bdd-trace.mjs`：通過；8 features、71/71 active scenarios covered、162 test mappings。
- `GOTMPDIR="$PWD" go test -race ./internal/gatepolicy/... ./internal/evidence/... -count=1`：exit 1；建立工作目錄時遭唯讀沙箱拒絕，測試未開始。

**未驗證項目**

- 本次未完成 Go 單元測試、race、App TCA 測試、build／vet及全套整合驗證。交接紀錄載有相同受審 SHA 的通過結果，但不視為本次獨立重跑。
- 未動態重現兩項舊漏洞或執行修正後回歸；修正判定依據為程式路徑與測試內容審查。
- Sandbox 候選平台能力與實際隔離效果未獨立驗證。
- 交接紀錄明載分支尚未推送；本次結論僅綁定指定本機 SHA，未確認遠端狀態。

**試跑觀察**

- 唯讀環境阻擋 Go 建置目錄建立，未繞過限制；環境準備僅進行讀取與現有工具檢查，未安裝相依。
- Git 顯示無法建立 `/tmp/xcrun_db-*` 的環境訊息，但 SHA、差異、blob 與狀態查詢均取得結果。
- committed 反斜線 symlink 測試會在 Run 的前置檢查即遭拒絕，因此不能單獨證明 worktree 建立後的檢查有執行；該層另有直接 runCommand 測試及一般 committed escaping symlink 測試。此為證據解讀限制，不構成新增阻擋問題。

審查結論：通過