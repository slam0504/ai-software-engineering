# 交接紀錄：b3b-l1-smoke-p1-core

- **目前狀態**：待審查 r5（分支：`feat/b3b-l1-smoke-p1-core`，最新 SHA：`8a0bd420fbcc7be41a098e3aaccb7b3114605504`，未 push）
- **基準起點**：`b3b-l1-smoke-base-v1`（`a38f9d4b986d36a9c04d395b261c49b4165cb608`）
- **相關連結**：規劃書 `docs/superpowers/plans/2026-12-07-b3b-l1-smoke.md`（`b3b-l1-smoke-plan-v1`）｜ 票單 `Refs: b3b-l1-smoke-plan-v1` ｜ r1 審查紀錄 `/Users/eason/playground/project/ai-software-engineering-records/b3b-l1-smoke/review-p1-r1.md` ｜ r2 審查紀錄 `/Users/eason/playground/project/ai-software-engineering-records/b3b-l1-smoke/review-p1-r2.md` ｜ r3 審查紀錄 `/Users/eason/playground/project/ai-software-engineering-records/b3b-l1-smoke/review-p1-r3.md` ｜ r4 審查紀錄 `/Users/eason/playground/project/ai-software-engineering-records/b3b-l1-smoke/review-p1-r4.md`

## 1. 已做的決定與 r1 審查修正摘要
- **單層 Direct Custody（`internal/proc`）**：直接以 `internal/proc.Start` / `Terminate` / `Done` / `Wait` 持有 App 子行程 process group，不另起中介 supervise 程序；teardown 於成功與失敗路徑統一執行，檢查 `Exited && !CleanupIncomplete && TermConverged && Residual == 0`（並以 `syscall.Kill(-pgid, 0)` 確認 `ESRCH`）。
- **單一絕對期限與 Probe 有界執行（P1 #2）**：
  - `resolveTimeouts` 強制校驗 `TotalTimeout > procGroupCleanupOverhead`（1s）及 `TermGrace + procGroupCleanupOverhead <= TeardownReserve`。
  - `cli_probe.go` 以 `runBoundedProbe`（`proc.Start` + 64 KiB 有界 stdout 讀取並持續排空防 pipe 卡死）取代 `proc.Output`，執行前自 `remaining(deadline)` 扣除 `TermGrace + 1s`；剩餘時間不足直接拒絕啟動，絕不在期限後追加清理時間。
  - `runner_test.go` 期限測試移除 `+1500ms` 容忍，嚴格驗證 `elapsed <= cfg.TotalTimeout`（包含 `no_audit` 與 `no_audit_ignore_sigterm` 情境）。
- **全 D2a 雜湊鏈保護與精確欄位比對（P1 #1、P2 #10）**：
  - `VerifyAuditFileContext` 強制要求 `vres.Valid && vres.TotalLines > 0 && vres.LegacyLines == 0 && vres.ChainedLines > 0 && vres.ChainedLines == vres.TotalLines`，拒絕 pure-legacy 與 legacy-prefix checkpoint。
  - `startup_error` 與所有 audit 字串欄位採精確比對（移除 `strings.TrimSpace`），拒絕純空白 `"   "`；CLI `--version` 解析改為單行 token 邊界與格式驗證（`exactSemverRe`），明確拒絕 `0.146.1.999` 截斷匹配。
- **防 FIFO 阻塞、大小上限與證據 bytes 一致保存（P1 #3、P2 #9）**：
  - `readRegularFileBounded` 先以 `os.Lstat` 確認 `mode.IsRegular()`，再以 `O_RDONLY|O_NONBLOCK|O_NOFOLLOW` 開檔並比對 `os.SameFile`，搭配 `io.LimitReader(f, maxBytes+1)` 與 `ctx.Err()` 檢查，立即拒絕 FIFO／symlink／超大檔。
  - `VerifyAuditFileContext` 回傳已驗證的 raw bytes；`finalizeResult(ctx, ...)` 檢查 `ctx.Err()` 並直接將同一份已驗證 bytes 寫入 `outputDir/audit.jsonl`（寫檔亦採 `Lstat` + `O_NOFOLLOW|O_NONBLOCK` 與 `f.Stat` 防 FIFO 阻塞），不再於 teardown 後重讀磁碟。
- **Native Gate 提前與環境覆寫防護（P1 #4、P2 #8）**：
  - `StepNativeGate`（含雙重 opt-in 與隔離 workspace / `ExtraChildEnv` 檢查）移至 `StepBundleCLI` 之前，阻擋時不執行任何 CLI probe 或 App。
  - `buildChildEnv` 明確拒絕 `ExtraChildEnv` 覆寫 `WORKBENCH_WORKSPACE`、`WORKBENCH_TOOLS_DIR` 及所有已清除之 dev/E2E/MCP override 變數，並將清除項目與 `WORKBENCH_WORKSPACE` 置於環境陣列尾端雙重防護。
- **安全解壓與 ZIP Provenance 強化（P1 #5、P1 #6、P2 #7）**：
  - `auditExtractedBundleSymlinks` 改用逐段解析之 `resolveSymlinkWithinRoot`（深度上限 40、含迴圈與 dangling tail `..` 逃逸防護），拒絕 `a -> .`、`b -> a/a/../../outside`（即使 `outside` 不存在）。
  - `extractTGZ` 以自訂 `limitErrorReader` 回傳 `ErrArchiveLimitExceeded`，不讓上限耗盡於 tar header 邊界被誤判為 `io.EOF`。
  - ZIP 模式 `VerifyArtifact` 強制 `RunID`、`HeadSHA`、`ArtifactID`、`ArtifactName`、`APIDigest` 與對應 `Expected*` 全部非空且精確一致。

## 1b. r2 審查修正摘要（第 3 輪，SHA `879f62a4315fee31e9e80e14ef225b14ff2a8327`）
- **[P1 #1] 證據寫入嚴格受 `ctx` 絕對期限約束（`runner.go`、`runner_test.go`）**：
  - 新增 `writeFileSyncedCtx(ctx, path, data)`（經受控 goroutine 與可測 hook `writeFileSyncedFn` 執行，以 `select { case err := <-done: ... case <-ctx.Done(): return ctx.Err() }` 遵守期限並在寫入前後皆重查 `ctx.Err()`）。
  - `finalizeResult`、`writeAuxiliaryEvidence`、`writeResultJSON` 在進入前、每次寫入前後及寫完 `result.json` 後皆檢查 `ctx.Err()`；`ctx` 一旦過期即禁止啟動新阻塞寫入並強制 `Overall=FAIL`、`ExitCode=1`（絕不回傳 `PASS`）。
  - 新增 `runner_test.go` 反例測試：慢速／阻塞輔助證據寫入、慢速／阻塞 `result.json` 寫入、以及寫完 `result.json` 當下過期三種情境皆有界返回 `FAIL`。
- **[P1 #2] Probe 父 context 取消完成回收與 reader 收斂（`cli_probe.go`、`cli_probe_test.go`）**：
  - 修正 `runBoundedProbe` 取消分支：觸發 `childCancel()` 與 `p.Terminate()` 後不再提前返回，改為等待 `<-p.Done()`、`p.Wait()` 及 stdout reader `<-outCh` 完全收斂，並於 `ex.CleanupIncomplete`（或 `Terminate` 非 `ESRCH` 錯誤）時明確傳回 `proc.ErrCleanupIncomplete` / 錯誤。
  - 新增 `parent_cancel_reaps_probe_and_converges_reader` 反例測試：對忽略 `SIGTERM` 且含孤兒孫行程的 probe 提早取消父 `ctx`，驗證返回當下 `kill(-pgid, 0)` 回 `ESRCH` 且 `readBoundedAndDrain` goroutine 已收斂。
- **[P1 #3] 區分 leader 存活與 group cleanup 完成（`internal/proc/proc.go`、`proc_test.go`、`runner.go`、`helper_test.go`、`runner_test.go`）**：
  - 於 `internal/proc/proc.go` 新增純唯讀 `LeaderExited() bool`（`cmd.Wait()` 返回後立刻 `leaderExited.Store(true)`，不更動 `internal/proc` 任何生命週期行為），並於 `proc_test.go` 補上 `TestLeaderExitedTrueWhileGroupCleanupPending`。
  - `runner.go` 透過 `checkPrematureExit` 於 identity window、audit observation window、post-audit window 及進入 teardown 前同時檢查 `p.Done()` 與 `p.LeaderExited()`；一旦 `LeaderExited()` 為 `true` 即判定提早退出（`FAIL`），不因 `cleanupGroup` 尚未結束而誤判為存活。
  - 新增 `crash_after_frontend_ready_with_orphan` fake App 情境與 `leader_exited_while_group_cleanup_pending_fails_closed` 確定性回歸測試，驗證 leader 寫完合法 `startup` 與 `frontend_ready` 後退出且 `Done()` 被持留跨過觀察窗時仍明確判定 `FAIL` 並正常收斂 teardown。
- **[P1 #4] node probe 清理／custody 失敗與版本文字分離（`cli_probe.go`、`cli_probe_test.go`、`runner_test.go`）**：
  - 修正 `probeNodeRuntime` 與 `VerifyBundledCLIs`：除本機無 `node` 可執行檔回傳 `("missing", nil)` 外，只要實際進入 node probe，任何 `CleanupIncomplete`、custody 失敗、或超時未收斂均回傳明確錯誤，使 `StepBundleCLI` 與 `overall` 判定為 `FAIL`。
  - 新增 `node_probe_cleanup_incomplete_fails_verify_bundled_clis`、`node_probe_timeout_fails_verify_bundled_clis`（`cli_probe_test.go`）與 `node_probe_cleanup_incomplete_fails_overall_even_when_clis_and_app_pass`（`runner_test.go`）。
- **[P2 #5] tar EOF 後以同一期限與上限驗證完整 gzip 串流（`archive.go`、`archive_test.go`）**：
  - `extractTGZ` 以 `bufio.NewReader(f)` 搭配 `gz.Multistream(false)`；於 `tar.Next() == io.EOF` 後在同一 `limitErrorReader` 與 `ctx.Err()` 檢查下讀至 `gz` 真正的 `io.EOF`（觸發 CRC32 與 ISIZE 驗證），並以 `br.ReadByte()` 檢查底層檔案無殘留位元組或追加的第二個 gzip member。
  - 新增反例測試：`corrupted_gzip_trailer_crc32_and_isize`、`truncated_gzip_stream`、`appended_second_gzip_member`、`trailing_uncompressed_padding_exceeds_limit`。

## 1c. r3 審查修正摘要（第 4 輪，SHA `8b691e72dfd8780026ac4b430c63665d1be7eace` → `2c7e2d55f1ea28d771a6cfce025f8a2eac65f395`）
- **[r3 #1] `result.json` 兩階段原子發布與 PASS 失效保護（`runner.go`、`runner_test.go`）**：
  - `writeFileSynced(ctx, path, data)` 改為先透過 `checkEvidenceTargetRegular`（`os.Lstat` 拒絕 symlink／FIFO／目錄）後，於同目錄透過 `createPrivateTempFile`（`O_CREATE|O_EXCL|O_WRONLY|syscall.O_NOFOLLOW`，`0o600`）建立私有暫存檔，以 `32 KiB` 分塊 `Write`、`f.Chmod(0o644)`、`f.Sync()`、`f.Close()`，再次以 `os.Lstat` 與 `ctx.Err()` 確認未取消後始執行 `os.Rename(tmpPath, path)`。
  - 若於 `Rename` 前任何步驟失敗或 `ctx.Err() != nil`，立即關閉開啟檔案並 `os.Remove(tmpPath)`，絕不呼叫 `Rename`；若 `Rename` 剛完成隨即發現 `ctx.Err() != nil`（包含 `writeFileSynced` 內部、`runEvidenceIOCtx` 完成後檢核、以及 `finalizeResult` 的 `failExpiredResultJSON`），立即透過 `removeRegularFile` / `invalidateResultJSON` 刪除磁碟上之 `result.json`，確保回傳 `FAIL` 時磁碟絕不殘留或稍後寫出 `overall=PASS`。
  - 補齊 `runner_test.go` 回歸斷言：在 `blocked_before_rename_with_pass_bytes_written`、`blocked_during_chunked_write`、`cancelled_immediately_after_rename_inside_writeFileSynced` 與 `cancelled_immediately_after_write_fn_returns` 中於解除阻塞並等待 `<-writerDone` 及 `evidenceIOWG.Wait()` 完全結束後，檢查無殘留 `.tmp-*` 暫存檔、無後續 `Rename`/寫入，且實際讀取磁碟確認 `result.json` 不存在或絕非 `overall=PASS`；另補 `writeFileSynced_rejects_symlink_and_fifo_and_leaves_no_temp`。
- **[r3 #2] 整段證據 I/O 全面接受 `ctx`、受絕對期限約束並收斂生命週期（`runner.go`、`runner_test.go`）**：
  - 新增 `mkdirAllCtx(ctx, dir, perm)` 與 `mkdirAll(ctx, dir, perm)`（含可注入測試 hook `mkdirAllFn`），並與 `writeFileSyncedCtx(ctx, path, data)` 共用 `runEvidenceIOCtx`：向底層傳入可取消子 `ioCtx`（`context.WithCancel(ctx)`），一旦 `ctx.Done()` 觸發即刻呼叫 `ioCancel()` 並返回 `ctx.Err()`，使底層於目前阻塞操作返回或分塊界線立即收斂退出而不執行後續步驟。
  - `writeFileSynced` 於每一步前後（`Lstat`、`createPrivateTempFile`、`f.Stat`、分塊 `Write`、`Chmod`、`Sync`、`Close`、重檢 `Lstat`、`Rename` 及 `Rename` 後）皆檢查 `ctx.Err()`。
  - 補齊 `finalize_result_slow_mkdir_respects_deadline_and_never_passes`（涵蓋 `steps_dir_blocked` 與 `result_dir_blocked`），將所有 `80ms` deadline 測試的耗時上限從 `500ms` 收緊至 `160ms`，並驗證取消後無後續檔案／目錄寫入。

## 1d. r4 審查修正摘要（第 5 輪，SHA `2c7e2d55f1ea28d771a6cfce025f8a2eac65f395` → `8a0bd420fbcc7be41a098e3aaccb7b3114605504`）
- **[r4 #1、#2 根治] 移除背景放生證據 I/O goroutine，改為全程同步執行與 `FinalizeReserve` 預算控管（`types.go`、`runner.go`）**：
  - 徹底移除 `runEvidenceIOCtx` 與 `evidenceIOWG`，改由 `callMkdirAll`、`callWriteFileSynced` 與 `callRemoveRegularFile` 於呼叫端 goroutine 全程同步執行，確保 `finalizeResult` 返回時不存在任何仍在執行的證據 I/O goroutine 或未關閉的證據檔描述符。
  - 於 `Config` / `resolvedTimeouts` 新增 `FinalizeReserve`（預設 `defaultFinalizeReserve = 500ms`），納入 `resolveTimeouts` 預算校驗（要求 `TotalTimeout > procGroupCleanupOverhead + FinalizeReserve` 且 `TeardownReserve + FinalizeReserve < TotalTimeout`、`FinalizeReserve >= 0`）；`Run` 將工作截止線設於 `absoluteDeadline - TeardownReserve - FinalizeReserve`、teardown 截止線設於 `absoluteDeadline - FinalizeReserve`，為 `finalizeResult` 預留專屬收尾視窗。
  - 於 `runner.go` 註解誠實說明 POSIX 本機 regular-file syscall 無法由同行程 `context` 強制中斷的 OS 邊界。
- **[r4 #1] 同步原子發布／取消／失效順序與錯誤傳播（`runner.go`）**：
  - 新增 `checkEvidenceCtx(ctx)` 同時檢查 `ctx.Err()` 與 `time.Now().Before(deadline)`，貫穿 `finalizeResult`、`writeAuxiliaryEvidence`、`writeResultJSON`、`mkdirAll` 與 `writeFileSynced` 每一步前後。
  - `writeFileSynced` 於 `os.Rename` 前任一步驟發現取消或逾時即關閉檔案並刪除 `.tmp-*`，絕不呼叫 `os.Rename`；`os.Rename` 完成後立即再次執行 `checkEvidenceCtx(ctx)`，若已過期或取消即同步呼叫 `callRemoveRegularFile(path)` 使該檔案失效，並透過 `errors.Join` 完整回傳失效刪除失敗錯誤（包含 `finalizeResult` 的 `writeResultJSON` 失敗分支與 `failExpiredResultJSON` 皆不再吞錯）。
- **確定性回歸測試（`runner_test.go`）**：
  - 移除依賴背景放生與手動 `unblock` / `evidenceIOWG.Wait()` 的舊測試，補齊並通過：
    1. `finalize_result_result_json_cancel_before_rename_never_publishes`（分塊寫入取消、`before_rename` 取消與 wall-clock deadline 逾時：絕不 `Rename`、清理 `.tmp-*`、磁碟無 `result.json`、回傳 `FAIL`）。
    2. `finalize_result_cancelled_after_rename_invalidates_synchronously`（`after_rename` 取消、`writeFileSyncedFn` 返回後取消、wall-clock deadline 於 rename 期間逾時：立即同步失效刪除、`result.json` 不存在、回傳 `FAIL`）。
    3. `finalize_result_invalidation_failure_is_never_swallowed`（透過 `removeRegularFileFn` 注入刪除失敗，驗證 `errors.Is` 與 `Result.Error` 明確保留刪除失敗錯誤且回傳 `Overall=FAIL`、`ExitCode=1`）。
    4. `finalize_result_mkdir_cancel_stops_immediately_and_writes_no_evidence` 與 `finalize_result_aux_write_cancel_aborts_before_result_json`（`MkdirAll` 前／後及輔助證據寫入途中取消：立即停止、不寫出 `result.json`）。
    5. `rejects_insufficient_timeout_configuration` 新增 `FinalizeReserve` 預算不足／相等／負值拒絕案例。

## 2. 已驗證／未驗證
- **已驗證**（於 `/Users/eason/playground/project/ai-software-engineering-b3b-p1`，最新 SHA：`8a0bd420fbcc7be41a098e3aaccb7b3114605504`）：
  - `test -z "$(gofmt -l .)"`（`go1.27.4`）→ 通過（exit code 0）
  - `test -z "$(~/go/pkg/mod/golang.org/toolchain@v0.0.1-go1.26.5.darwin-arm64/bin/gofmt -l .)"` → 通過（exit code 0）
  - `go build ./... && go vet ./...` → 通過（exit code 0）
  - `go test -race -timeout 180s ./internal/proc/... ./internal/packsmoke/... -count=1` → 通過（exit code 0：`internal/proc` `7.969s`，`internal/packsmoke` `66.445s`）
  - `node .github/scripts/check-bdd-trace.selftest.mjs && node .github/scripts/check-bdd-trace.mjs` → 通過（exit code 0：`8 passed, 0 failed`；`9 features, 79/79 active scenarios covered, 172 test mappings`）
  - `git diff --check b3b-l1-smoke-base-v1...HEAD` → 通過（exit code 0）
- **未驗證**：
  - 真實 native `.app` 與 CI `wails-app-tar` 下載流程 → 屬 `b3b-l1-smoke-p2` 及 GitHub Actions macOS runner 驗證範圍，p1 僅於離線 fake-only 模式測試。
  - 全 repo 其餘套件測試（`go test -race ./...`）與 frontend tests → 規劃書規定於 p1-p3 整合時由 Gate 1 執行。

## 3. 下一步
1. 由整合者呼叫 Codex（唯讀）進行 r5 審查（基準 `a38f9d4b986d36a9c04d395b261c49b4165cb608`，受審 `8a0bd420fbcc7be41a098e3aaccb7b3114605504`）。
2. 審查通過並 squash 合併＋`chore(verify)` 後，接續 `b3b-l1-smoke-p2`。

## 4. 環境設定（嚴禁寫入密碼或 Token）
- 新建 worktree 執行 `go build ./...` 需先具備 `frontend/dist`（可從主工作樹複製或執行 `npm --prefix frontend ci && npm --prefix frontend run build`；`frontend/dist/` 已列於 `.gitignore`）。
- 雙版本 `gofmt` 檢查依賴本機 toolchain cache：`~/go/pkg/mod/golang.org/toolchain@v0.0.1-go1.26.5.darwin-arm64/bin/gofmt`。
