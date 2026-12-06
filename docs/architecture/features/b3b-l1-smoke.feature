Feature: B3b L1 Packaged-App Startup 與 Bundle Smoke 驗證（Go 單層 Direct Custody）

  @B3B-L1-01
  Scenario: Artifact 身分核對與雙重 SHA-256 驗證
    Given 一份來自指定 GitHub Actions workflow run 的外層 ZIP artifact（wails-app-tar）
    When smoke runner 核對 run_id、head_sha、artifact_id、artifact_name、API digest 與實算 ZIP SHA-256
    Then 所有身分欄位必須精確相符且 API digest 等於實算 ZIP SHA-256
    When 任一身分欄位缺漏不符或 API digest 與實算 ZIP SHA-256 不一致
    Then 驗證 fail-closed，不得解壓或啟動 App

  @B3B-L1-02
  Scenario: 安全解壓與不安全 archive 結構拒絕
    Given 一份外層 ZIP（僅含單一 sdlc-workbench.app.tgz）或直接傳入的 sdlc-workbench.app.tgz
    When smoke runner 執行 safe extract 至隔離目錄
    Then 僅允許頂層目錄 sdlc-workbench.app 及其內部合法條目被寫出，且內部相對 symlink（如 node_modules/.bin）不得逃出解壓根目錄
    When archive 包含 .. traversal、絕對路徑、逃逸 symlink、逃逸或無效 hardlink、FIFO/device/socket 特殊檔、額外頂層條目或超出大小/檔案數上限
    Then safe extract 立即拒絕並 fail-closed，不殘留越權寫出

  @B3B-L1-03
  Scenario: 隔離 workspace 啟動、環境淨化與雙重 native gate
    Given 已完成安全解壓的 sdlc-workbench.app 與乾淨的暫存根目錄
    When smoke runner 建立全新、空、canonical、非 symlink 的 workspace，並明確設定 WORKBENCH_WORKSPACE 且清除 WORKBENCH_TOOLS_DIR 與 dev override 環境變數
    Then 若為非 fake-only 模式且未同時滿足 AllowNative=true 與 B3B_ALLOW_NATIVE=1，立即拒絕啟動真實 App（fail-closed）
    And fake-only 測試模式僅於明確標記下執行，子行程只收到淨化後且綁定該隔離 workspace 的環境

  @B3B-L1-04
  Scenario: Startup audit checkpoint 嚴格核對
    Given 受測 App 已於隔離 workspace 啟動並寫入 .workbench/audit.jsonl
    When smoke runner 驗證 audit.jsonl（含 internal/audit.VerifyReader 雜湊鏈與尾行 \n 檢查）
    Then audit.jsonl 必須存在、以 \n 結尾、雜湊鏈完整，且恰好包含 1 筆 startup 紀錄
    And 該筆 startup 必須滿足 workspace_source=env、workspace 等於 canonical fixture、startup_error=""、tools_source=bundle、tools_dir 等於解出 App 內 canonical Resources/tools
    When startup 為 0 筆、多筆、缺少尾行 \n、JSON 格式錯誤、雜湊鏈破損或任一欄位不符
    Then audit 驗證 fail-closed

  @B3B-L1-05
  Scenario: frontend_ready audit checkpoint 與一致性核對
    Given RequireFrontendReady 啟用（預設 true）且 startup checkpoint 已通過
    When smoke runner 核對 audit.jsonl 中的 frontend_ready 紀錄
    Then 必須恰好存在 1 筆 frontend_ready 紀錄、startup_error=""，且其 workspace、workspace_source、tools_dir、tools_source 與 startup 紀錄完全一致
    When frontend_ready 為 0 筆、多筆、startup_error 非空或欄位與 startup 不一致
    Then audit 驗證 fail-closed（除非明確設定 RequireFrontendReady=false）

  @B3B-L1-06
  Scenario: Bundle CLI 存在性、canonical 邊界、pinned 版本與 node 紀錄
    Given 解壓後 App 內的 Contents/Resources/tools 目錄與 repo 的 tools/claude-cli/package.json、tools/codex-cli/package.json
    When smoke runner 檢查 claude-cli/node_modules/.bin/claude 與 codex-cli/node_modules/.bin/codex
    Then 兩者皆必須存在、經 EvalSymlinks 解析後為 regular file、具可執行權限且 canonical path 仍在 Resources/tools 內
    And 動態讀取 package.json 的 pinned 版本，以有界 --version probe 取得 rc=0 且版本精確相符
    And 記錄實際解析到的 node 路徑與版本（不主張精確 pin）
    When 任一 CLI 缺失、逃出 Resources/tools、不可執行、版本不符或 probe 超時／失敗
    Then bundle CLI 驗證 fail-closed

  @B3B-L1-07
  Scenario: 單層 internal/proc direct custody、單一絕對期限與有界 teardown
    Given smoke runner 以單一絕對期限 deadline 啟動（不再於 phase 超時後加時間）
    When runner 透過 internal/proc.Start 直接持有 App process group，於 identity 與 post-audit 觀察窗確認持續存活
    Then 成功與失敗路徑皆進入同一條有界 teardown（不突破絕對期限），確認子行程已退出、!CleanupIncomplete、term_converged=true 且 residual=0
    When App 提早崩潰、超過絕對期限未收斂、發生 CleanupIncomplete、存在殘留子行程或 custody 不明
    Then 整體執行 fail-closed

  @B3B-L1-08
  Scenario: 證據寫出與 overall 嚴格交叉核對
    Given 各階段執行結果與 teardown 證據
    When smoke runner 寫出步驟證據與 result.json 並計算 overall
    Then overall 僅於所有必要步驟完整存在、皆為 status=PASS 且 rc=0、teardown 收斂無殘留且無 result IO 錯誤時才為 PASS（rc=0）
    When 任一步驟缺失、非 PASS、rc 非 0 或寫出結果／證據檔案發生 IO 錯誤
    Then overall 強制為 FAIL（rc 非 0）且 fail-closed
