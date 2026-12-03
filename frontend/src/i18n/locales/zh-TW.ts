export default {
  app: {
    tab: {
      chat: '對話',
      preview: '預覽',
      spec: '規格',
      plan: '計畫',
      diagram: '表示圖',
      dag: '任務相依圖',
      tca: '測試契約核可',
      taskrun: 'TaskRun 實作',
    },
    sideTab: {
      gate: '核可',
      escalation: '升級收件匣',
    },
    timeline: {
      label: '執行時間軸',
      unreadTooltip: '時間軸收合期間有未讀錯誤——展開查看（含 registry 停用等需要重啟的狀況）',
    },
    resize: {
      width: '拖曳調整寬度',
      height: '拖曳調整高度',
    },
    startupError: '啟動：{error}',
    goResubmit: {
      integrityError: '資料完整性錯誤：無法解析重新送核目標——已取消導航',
    },
    paneLayout: {
      restoreFailed: '無法還原釘選的 pane——兩個 pane 以空白啟動，請重新釘選需要的 session：{error}',
    },
  },
  workspaceConfirm: {
    title: '高風險 workspace：AI 工作已停用',
    intro: 'AI 可以在這個目錄執行工具並修改檔案。確認之前，送出訊息與 Spec／Plan 的 AI 輔助都會停用。',
    field: {
      path: '實際目錄',
      source: '來源',
      reasons: '原因',
    },
    reason: {
      sourceHome: '退回使用者家目錄（從 Finder 開啟時工作目錄是 /）',
      sourceTmp: '所有候選目錄都無法使用，退回系統暫存目錄',
      envRejected: 'WORKBENCH_WORKSPACE 被拒絕，已退回其他候選目錄',
      envRejectedNormalize: 'WORKBENCH_WORKSPACE 指向的路徑無法解析（不存在或無法存取），已退回其他候選目錄',
      envRejectedMkdir: 'WORKBENCH_WORKSPACE 指向的目錄無法建立 .workbench，已退回其他候選目錄',
      isHome: '實際目錄就是使用者家目錄',
      homeIdentityUnknown: '無法判定這個目錄是不是使用者家目錄',
      unresolved: 'workspace 尚未解析完成',
    },
    action: {
      open: '確認在此目錄進行 AI 工作',
      confirm: '確認',
      cancel: '取消',
      retry: '重新查詢',
    },
    dialog: {
      prompt: '你要讓 AI 在這個目錄進行工作嗎？{path}',
    },
    confirming: '確認中…',
    confirmFailed: '確認失敗：{error}',
    loading: '正在取得 workspace 確認狀態…',
    queryFailed: '無法取得 workspace 確認狀態，AI 工作已停用：{error}',
    blocked: {
      loading: '正在取得 workspace 確認狀態，AI 工作暫時停用',
      failed: '無法取得 workspace 確認狀態，AI 工作已停用',
      pending: '尚未確認 workspace，AI 工作已停用——請先在畫面頂端確認',
    },
  },
  settings: {
    action: {
      new: '開新對話',
      terminate: '強制終止',
      end: '結束',
      authStatus: '登入狀態',
      login: '登入',
      cancelLogin: '取消登入',
      logout: '登出',
      b1Probe: 'B1',
    },
    operationAction: {
      new: '開新對話',
      create: '建立 session',
      terminate: '強制終止',
      end: '結束對話',
      authStatus: '查詢登入狀態',
      login: '登入',
      cancelLogin: '取消登入',
      logout: '登出',
      b1Probe: 'B1 探測',
    },
    operation: {
      success: '{action}成功',
      successDetail: '{action}成功：{detail}',
      failure: '{action}失敗：{error}',
    },
    taskId: {
      placeholder: '任務標籤（task id）',
    },
    recordCase: {
      placeholder: '{provider}-case（錄流，可空）',
      codexLabelOnly: 'codex 錄流已是 connection-wide（§3.4.4）：本欄僅作為稽核標籤，不控制錄製',
    },
    resumeId: {
      placeholder: 'resume id（可空）',
    },
    approvalPolicy: {
      tooltip: 'codex approvalPolicy',
      untrusted: 'untrusted（每次核可）',
      onRequest: 'on-request',
      never: 'never（不核可，風險自負）',
    },
    createSession: {
      tooltip: '建立新的 {provider} session 並釘到目前的 pane',
    },
    newSession: {
      tooltip: '結束目前 session，等待舊 provider 收尾後開新對話',
    },
    awaitingApproval: {
      tooltip: '等待核可',
    },
  },
  chat: {
    thinking: '思考過程',
    input: {
      placeholder: '輸入訊息，Enter 送出（Shift+Enter 換行）',
    },
    action: {
      send: '送出',
    },
  },
  dualPane: {
    empty: '這個 pane 還沒有釘選任何 session——從左側清單釘選一個',
  },
  gate: {
    action: {
      approve: '核可',
      reject: '退回',
    },
    state: {
      pending: '待核可',
      active: '已生效',
      stale: '已失效',
      superseded: '已取代',
      rejected: '已退回',
      expired: '已過期',
    },
    reason: {
      placeholder: '理由（退回時必填）',
    },
    reasonHint: '請先填理由再退回',
    degradedNotice: '核可記錄異常：核可與退回功能已暫停，目前僅供查看',
    empty: '目前沒有核可項目',
    label: {
      approvalId: '核可編號（approval_id）',
      baseCommit: '基準 commit（base_commit）',
      specManifest: '規格 manifest（spec_manifest）',
      terminalCause: '終止原因（terminal_cause）',
    },
    gate3: {
      taskRun: 'task_run',
      promotionHead: 'promotion_head',
      mainBase: 'main_base',
      requiredCheckManifest: 'required_check_manifest',
      reviewEvidenceProvenance: 'review_evidence_provenance',
      oracleSurface: 'oracle_surface',
    },
    risk: {
      minimum: '最低風險層級',
      planner: '規劃風險層級',
      overrideReasonPlaceholder: '覆寫理由（selected 低於 planner 時必填）',
    },
    tca: {
      gate2Link: '對應 Gate 2：{id}',
      viewEvidence: '查看證據',
      mutationDigest: 'mutation digest',
      evidenceIntegrityError: '資料完整性錯誤：evidence binding role 不完整，無法顯示證據',
      evidenceIntegrityMissing: '缺漏：{roles}',
      evidenceIntegrityDuplicate: '重複：{roles}',
      evidenceIntegrityUnknown: '未知 role：{roles}',
    },
    stale: {
      goResubmit: '前往重新送核',
      navError: '資料完整性錯誤：無法判定重新送核目標',
    },
  },
  spec: {
    action: {
      draftGherkin: '產生驗收情境草稿',
      detectAmbiguity: '檢查規格歧義',
      checkOracle: '檢查驗收條件涵蓋度',
      acceptDraft: '套用草稿',
      save: '儲存',
      submit: '送核',
      previewCommit: '預覽 commit',
      confirmCommit: '建立 commit',
    },
    assist: {
      drafting: 'AI 產生中…',
    },
    commitMessage: {
      placeholder: 'commit 訊息',
    },
    submittedApprovalId: '核可編號（approval_id）：{id}',
  },
  planWorkspace: {
    action: {
      generateDraft: '產生計畫草稿',
      applyDraft: '套用草稿',
      save: '儲存',
      submit: '送核 Gate 2',
      previewCommit: '預覽 commit',
      confirmCommit: '建立 commit',
    },
    assist: {
      drafting: 'AI 產生中…',
    },
    provider: {
      label: 'AI provider',
    },
    prompt: {
      placeholder: '描述要草擬的計畫內容',
    },
    planId: {
      placeholder: '計畫編號（plan_id）',
    },
    commitMessage: {
      placeholder: 'commit 訊息',
    },
    submittedApprovalId: '核可編號（approval_id）：{id}',
  },
  tcaWorkspace: {
    empty: '目前沒有已生效的 Gate 2 計畫可操作',
    testCommit: {
      pick: '選擇近期 commit…',
      placeholder: 'test commit（手動輸入）',
      precheckOk: 'commit 版本關係預檢通過',
    },
    action: {
      precheck: '預檢',
      registerMutation: '登記 mutation',
      runExpectedRed: '執行 expected-red',
      runNegativeControl: '執行 negative-control',
      retry: '重跑',
      submit: '送核 TCA',
    },
    mutationPatch: {
      placeholder: 'negative-control 用的 unified diff patch',
    },
    mutationId: 'mutation 編號（mutation_id）：{id}',
    submittedApprovalId: '核可編號（approval_id）：{id}',
    staleGeneration: {
      hint: '狀態已更新，請重新確認後再執行',
    },
  },
  evidence: {
    title: 'evidence：{id}',
    loading: '載入中…',
    result: {
      passed: '通過',
      failed: '失敗',
      error: '錯誤',
    },
    run: {
      running: '執行中…',
    },
    action: {
      close: '關閉',
    },
    label: {
      evidenceId: 'evidence_id',
      kind: 'kind',
      result: 'result',
      baseCommit: 'base_commit',
      testCommit: 'test_commit',
      oracleSurfaceDigest: 'oracle_surface_digest',
      mutationDigest: 'mutation_digest',
      command: 'command',
      cwd: 'cwd',
      startedAt: 'started_at',
      finishedAt: 'finished_at',
      exitCode: 'exit_code',
      expectedFailure: 'expected_failure',
      observedFailure: 'observed_failure',
      stdoutDigest: 'stdout_digest',
      stderrDigest: 'stderr_digest',
      recordingRef: 'recording_ref',
      runnerVersion: 'runner_version',
    },
  },
  approval: {
    action: {
      allow: '允許',
      deny: '拒絕',
    },
    reason: {
      placeholder: '理由（拒絕時建議填寫）',
    },
    toolRequest: '工具權限請求：{tool}',
    pendingCount: '＋{n} 筆等待中',
  },
  diagram: {
    empty: '尚無可顯示的圖表',
  },
  dag: {
    empty: '尚無可顯示的任務相依圖',
    parseError: '無法解析目前的 plan 內容',
  },
  risk: {
    tier: {
      low: '低',
      medium: '中',
      high: '高',
    },
  },
  preview: {
    empty: '在左側選擇檔案以預覽',
  },
  session: {
    state: {
      idle: '待命',
      waiting: '等待回覆',
      streaming: '回覆中',
      toolRunning: '工具執行中',
      awaitingApproval: '等待核可',
      retrying: '重試中',
      done: '完成',
      failed: '失敗',
    },
  },
  statusbar: {
    task: '任務：{id}',
    session: 'session：{id}',
    usage: {
      providerLatest: 'provider 最新回報值',
      sessionTotal: '本 session 累計',
    },
  },
  timeline: {
    result: {
      completed: '完成',
      failed: '失敗',
    },
    toolStatus: {
      completed: '已完成',
      inProgress: '執行中',
      failed: '失敗',
    },
    summary: {
      toolCall: '工具呼叫',
      toolWithStatus: '{label}（{status}）',
      approvalRequest: '核可請求：{text}',
      approvalDecision: '核可決定：{text}',
      stateChange: '狀態 → {state}',
      retry: 'provider 重試',
      codexBroadcast: 'codex 廣播：{method}',
      toolResult: '工具結果',
    },
    raw: '原始資料',
    systemEvents: '系統事件 ×{count}',
  },
  store: {
    bindingsNotReady: '綁定尚未就緒',
    noFocusedSession: '焦點 pane 沒有釘選任何 session——請先建立或釘選一個',
    paneLayoutPersistFailed: 'pane 釘選沒有存檔，這次的排列重啟後會遺失（釘選本身仍然有效）：{error}',
    sessionUnavailable: 'session {wsid} 有紀錄但目前無法操作（沒有對應的 working slot）；請重啟 app 或將它移除',
    turnsLoadFailed: 'session {wsid} 的歷史對話載入失敗，可再試一次（重新釘選）：{error}',
    olderTurnsLoadFailed: 'session {wsid} 往前分頁載入失敗，可再試一次：{error}',
  },
  sessionList: {
    empty: '目前沒有任何 session——用上方的建立按鈕開一個',
    action: {
      create: '建立',
      pin: '釘選',
      remove: '移除',
    },
    busyTooltip: '等待回覆中',
    pin: {
      blockedByApproval: '此窗格正在顯示待核准操作；完成或離開核准流程後即可切換。',
    },
    create: {
      failed: '建立 {provider} session 失敗：{error}',
    },
    remove: {
      confirmText: '移除後這個 session 會從清單消失，但稽核事件與錄流會永久保留（不會被刪除）。確定要移除嗎？',
      confirmTaskRunText: '移除這個 session 將會把進行中的 TaskRun {taskRunId} 標記為放棄（abandoned，不可再恢復）；稽核事件與錄流會永久保留。確定要移除並放棄嗎？',
      confirmSubmit: '確認移除',
      cancel: '取消',
      failed: '移除 session {wsid} 失敗：{error}',
    },
    taskRun: {
      badge: 'TaskRun: {id}',
    },
  },
  taskRun: {
    state: {
      created: '已建立',
      bound: '已綁定',
      aborted: '已中止',
      stale: '已失效',
      completed: '已完成',
      abandoned: '已放棄',
    },
    preconditions: {
      title: '前置核可條件',
      gate1: 'Gate 1',
      gate2: 'Gate 2',
      tca: 'TCA',
      missing: '缺少',
    },
    create: {
      title: '啟動 TaskRun',
      tcaSelect: '選擇已生效的 TCA…',
      planIdPlaceholder: '計畫編號（plan_id）',
      taskIdPlaceholder: '任務編號（task_id）',
      promptPlaceholder: '實作指令 prompt（可空）',
      start: '啟動 TaskRun',
      started: '已啟動 TaskRun {id}（wsid: {wsid}）',
    },
    list: {
      title: 'TaskRun 清單',
      empty: '目前沒有任何 TaskRun',
      detectStale: '偵測 STALE',
      wsid: 'wsid：{wsid}',
      snapshotDigest: 'snapshot：{digest}',
      staleCause: 'stale_cause：{cause}',
      terminalReason: 'terminal_reason：{reason}',
      gate3Approval: 'gate3：{id}',
      select: '選取',
      resumePromptPlaceholder: '續接指令 prompt（可空）',
      resume: '續接 session',
    },
    evidence: {
      title: '實作證據（Implementation Evidence）',
      empty: '尚未紀錄任何實作證據',
      headRefPlaceholder: 'head commit 或 ref（例如 HEAD）',
      run: '執行實作證據',
      refresh: '重新整理證據',
      headCommit: 'head：{oid}',
    },
    gate3: {
      title: 'Gate 3 送核（Promotion）',
      ownerPlaceholder: 'GitHub owner（可空）',
      repoPlaceholder: 'GitHub repo（可空）',
      headBranchPlaceholder: 'head branch',
      baseBranchPlaceholder: 'base branch',
      prTitlePlaceholder: 'PR 標題（可空）',
      ensurePR: '建立或同步 PR',
      prSummary: 'PR #{number}（{owner}/{repo}）— {state}',
      prNumberPlaceholder: 'PR 編號',
      loadPreview: '預覽 Gate 3',
      ready: '符合 Gate 3 送核條件',
      notReady: '尚未符合 Gate 3 送核條件',
      checks: '必要檢查（Checks）',
      reviews: '審查紀錄（Reviews）',
      evidenceList: '已驗證實作證據',
      submit: '送核 Gate 3',
      submittedApprovalId: 'Gate 3 核可編號（approval_id）：{id}',
    },
  },
  escalation: {
    section: {
      open: '待處理',
      acknowledged: '已知悉',
      resolved: '已解除（{n}）',
    },
    empty: {
      open: '目前沒有待處理的升級項目',
      acknowledged: '目前沒有已知悉的升級項目',
      resolved: '目前沒有已解除的升級項目',
    },
    action: {
      retry: '重試',
      ack: '標記為已知悉',
    },
    badge: {
      source: {
        system: '系統',
        manual: '手動',
      },
      hard: '系統強制',
      occurrence: '第 {n} 次',
    },
    label: {
      blockScope: '阻擋範圍（block_scope）',
      sourceRef: '來源參照（source_ref）',
      noScope: '（不阻擋）',
    },
    hardNotice: '系統強制項目：僅能由系統解除',
    resolve: {
      resolutionPlaceholder: '選擇解除方式…',
      resolution: {
        fixed: '已修復（fixed）',
        accepted_risk: '接受風險（accepted_risk）',
        other: '其他（other）',
      },
      reasonPlaceholder: '理由（必填）',
      submit: '解除',
    },
    create: {
      title: '建立升級項目',
      sourceRefPlaceholder: '來源 ref（必填，例如 plan_id/task_id）',
      scope: {
        none: '（不阻擋）',
        workspace: 'workspace',
        gate2: 'gate2:<id>',
        tca: 'tca:<plan>/<task>',
        custom: '自由輸入',
      },
      scopeIdPlaceholder: 'ID',
      scopeCustomPlaceholder: '完整阻擋範圍（block_scope）',
      scopeIdRequired: '請填寫阻擋範圍的 ID 或完整值',
      summaryPlaceholder: '摘要（必填）',
      submit: '建立',
      buttonFrom: '建立升級項目',
    },
    staleNav: {
      goResubmit: '前往重新送核',
      integrityError: '資料完整性錯誤：無法解析重新送核目標',
    },
  },
  newFile: {
    path: {
      placeholder: '路徑（例如 spec/features/foo.feature 或 plan/my-plan.yaml）',
    },
    action: {
      create: '建立檔案',
    },
    scopeHint: '路徑不在管理範圍內',
    singlePlanBlocked: '已存在主要 plan 文件，一次僅允許一份主要 plan（單一 plan 限制）',
  },
  unsaved: {
    message: '這個檔案有未儲存的變更。',
    action: { keep: '保留（留在原處）', discard: '捨棄變更並離開' },
  },
  // A1b-1：外部檔案變更。使用者可見訊息只有三類——變更提示、讀取失敗、操作中止
  // 原因；同步三值屬內部判定，不外顯為常駐狀態或 badge（設計稿條款 14）。
  externalChange: {
    notice: '這個檔案在編輯器外被改動過，已載入磁碟上的最新版本。',
    detected: '這個檔案在編輯器外被改動過，你的未儲存內容仍保留在編輯器裡。',
    writeAborted: '這個檔案在編輯器外被改動過，本次儲存已中止，未寫入任何內容；你的編輯內容與寫入基準都保持不變。',
    readFailed: '無法讀取這個檔案以確認是否被外部改動：{error}',
    deleted: '這個檔案在磁碟上已不存在；編輯器內容保持不變。',
    // A1b-2 Phase 1：三選一按鈕列與並列比較的文字（元件見
    // ExternalChangeChoice.vue／ExternalChangeCompare.vue）。接線由 Phase 2 完成。
    choice: {
      reload: '重新載入',
      compare: '比較',
      keep: '保留本地',
    },
    compare: {
      left: '目前編輯器內容（擷取於 {time}）',
      right: '磁碟內容（讀取於 {time}）',
      rightLoading: '正在讀取磁碟內容…',
      rightFailed: '無法讀取磁碟內容：{error}。你的編輯內容保持不變。',
      close: '關閉比較',
    },
    reloadKeptNewInput: '按下重新載入後你又修改了內容，為避免捨棄新的輸入，這次沒有重新載入。',
  },
  bump: {
    banner: {
      message: '分析基準（analysis_base_commit）落後目前 HEAD，建議更新',
    },
    noBumpNeeded: '不需要更新',
    action: {
      viewDiff: '檢視差異',
      rerunAssist: '重新執行 PlannerAssist',
      confirm: '確認更新',
    },
    warning: '更新代表你已檢視這段 code 變更，並確認現有計畫仍適用',
    staleVersion: '內容已變更，請重新預覽',
  },
}
