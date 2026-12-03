# git-branch-workflow 試跑紀錄

- **2026-12-03｜整合者｜4.1 規劃與整合 worktree 建立**：主 checkout（`/Users/eason/playground/project/ai-software-engineering`）的 `main` 工作樹上已有約 100 檔尚未提交的 `rev90` 開發改動。依使用者指示保留主工作樹不動，改以 `git worktree add -b feat/docs-and-app-split ../ai-software-engineering-integ origin/main` 建立獨立整合 worktree，不直接於主 checkout 執行 `git switch -c`。後續 4.7 合併回 `main` 時亦須注意主 checkout 的 dirty 狀態。
