export default {
  app: {
    tab: {
      chat: 'Chat',
      preview: 'Preview',
      spec: 'Spec',
      plan: 'Plan',
      diagram: 'Diagram',
      dag: 'Task DAG',
      tca: 'TCA',
      taskrun: 'TaskRun',
    },
    sideTab: {
      gate: 'Gate',
      escalation: 'Escalation Inbox',
    },
    timeline: {
      label: 'Timeline',
      unreadTooltip: 'Unread errors arrived while the timeline was collapsed — expand to read them',
    },
    resize: {
      width: 'Drag to resize width',
      height: 'Drag to resize height',
    },
    startupError: 'startup: {error}',
    goResubmit: {
      integrityError: 'Data integrity error: the resubmit target could not be parsed — navigation cancelled',
    },
    paneLayout: {
      restoreFailed: 'Pinned panes could not be restored — both panes start empty; pin the sessions you want again: {error}',
    },
  },
  workspaceConfirm: {
    title: 'High-risk workspace: AI work is disabled',
    intro: 'The AI can run tools and modify files in this directory. Until you confirm, sending messages and Spec/Plan AI assist stay disabled.',
    field: {
      path: 'Actual directory',
      source: 'Source',
      reasons: 'Reasons',
    },
    reason: {
      sourceHome: 'Fell back to the home directory (a Finder launch starts in /)',
      sourceTmp: 'Every candidate directory was unusable; fell back to the system temp directory',
      envRejected: 'WORKBENCH_WORKSPACE was rejected; fell back to another candidate',
      envRejectedNormalize: 'The path in WORKBENCH_WORKSPACE could not be resolved (missing or inaccessible); fell back to another candidate',
      envRejectedMkdir: 'WORKBENCH_WORKSPACE points to a directory where .workbench cannot be created; fell back to another candidate',
      isHome: 'The actual directory is your home directory',
      homeIdentityUnknown: 'Could not determine whether this directory is your home directory',
      unresolved: 'The workspace has not been resolved yet',
    },
    action: {
      open: 'Confirm AI work in this directory',
      confirm: 'Confirm',
      cancel: 'Cancel',
      retry: 'Retry',
    },
    dialog: {
      prompt: 'Let the AI work in this directory? {path}',
    },
    confirming: 'Confirming…',
    confirmFailed: 'Confirmation failed: {error}',
    loading: 'Fetching the workspace confirmation status…',
    queryFailed: 'Could not fetch the workspace confirmation status; AI work is disabled: {error}',
    blocked: {
      loading: 'Fetching the workspace confirmation status; AI work is temporarily disabled',
      failed: 'Could not fetch the workspace confirmation status; AI work is disabled',
      pending: 'The workspace is not confirmed; AI work is disabled — confirm it at the top of the window first',
    },
  },
  settings: {
    action: {
      new: 'New',
      terminate: 'Terminate',
      end: 'End',
      authStatus: 'Auth',
      login: 'Login',
      cancelLogin: 'Cancel',
      logout: 'Logout',
      b1Probe: 'B1',
    },
    operationAction: {
      new: 'new session',
      create: 'create session',
      terminate: 'terminate',
      end: 'end session',
      authStatus: 'auth status query',
      login: 'login',
      cancelLogin: 'cancel login',
      logout: 'logout',
      b1Probe: 'B1 probe',
    },
    operation: {
      success: '{action} ok',
      successDetail: '{action} ok: {detail}',
      failure: '{action} failed: {error}',
    },
    taskId: {
      placeholder: 'Task label (task id)',
    },
    recordCase: {
      placeholder: '{provider}-case (recording, optional)',
      codexLabelOnly: 'codex recording is connection-wide (§3.4.4): this field is an audit label only',
    },
    resumeId: {
      placeholder: 'resume id (optional)',
    },
    approvalPolicy: {
      tooltip: 'codex approvalPolicy',
      untrusted: 'untrusted (approve each)',
      onRequest: 'on-request',
      never: 'never (no approval, at your own risk)',
    },
    createSession: {
      tooltip: 'create a new {provider} session and pin it to the focused pane',
    },
    newSession: {
      tooltip: 'End current session, wait for the old provider to wind down, then start a new chat',
    },
    awaitingApproval: {
      tooltip: 'Awaiting approval',
    },
  },
  chat: {
    thinking: 'thinking',
    input: {
      placeholder: 'Type a message, Enter to send (Shift+Enter for newline)',
    },
    action: {
      send: 'Send',
    },
  },
  dualPane: {
    empty: 'No session pinned to this pane yet — pin one from the list on the left',
  },
  gate: {
    action: {
      approve: 'Approve',
      reject: 'Reject',
    },
    state: {
      pending: 'PENDING',
      active: 'ACTIVE',
      stale: 'STALE',
      superseded: 'SUPERSEDED',
      rejected: 'REJECTED',
      expired: 'EXPIRED',
    },
    reason: {
      placeholder: 'Reason (required to reject)',
    },
    reasonHint: 'Enter a reason before rejecting',
    degradedNotice: 'Approval journal degraded: approve/reject paused, view only',
    empty: 'No approval items',
    label: {
      approvalId: 'approval_id',
      baseCommit: 'base_commit',
      specManifest: 'spec_manifest',
      terminalCause: 'terminal_cause',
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
      minimum: 'Minimum risk tier',
      planner: 'Planner risk tier',
      overrideReasonPlaceholder: 'Override reason (required when selected is below planner)',
    },
    tca: {
      gate2Link: 'Gate 2: {id}',
      viewEvidence: 'View evidence',
      mutationDigest: 'mutation digest',
      evidenceIntegrityError: 'Data integrity error: evidence binding roles are incomplete, evidence cannot be shown',
      evidenceIntegrityMissing: 'missing: {roles}',
      evidenceIntegrityDuplicate: 'duplicate: {roles}',
      evidenceIntegrityUnknown: 'unknown role: {roles}',
    },
    stale: {
      goResubmit: 'Go to resubmit',
      navError: 'Data integrity error: the resubmit target could not be determined',
    },
  },
  spec: {
    action: {
      draftGherkin: 'Draft Gherkin',
      detectAmbiguity: 'Detect ambiguity',
      checkOracle: 'Oracle coverage check',
      acceptDraft: 'Accept',
      save: 'Save',
      submit: 'Submit for Approval',
      previewCommit: 'Preview commit',
      confirmCommit: 'Confirm commit',
    },
    assist: {
      drafting: 'Generating…',
    },
    commitMessage: {
      placeholder: 'commit message',
    },
    submittedApprovalId: 'approval_id: {id}',
  },
  planWorkspace: {
    action: {
      generateDraft: 'Generate plan draft',
      applyDraft: 'Apply draft',
      save: 'Save',
      submit: 'Submit for Gate 2',
      previewCommit: 'Preview commit',
      confirmCommit: 'Confirm commit',
    },
    assist: {
      drafting: 'Generating…',
    },
    provider: {
      label: 'AI provider',
    },
    prompt: {
      placeholder: 'Describe the plan to draft',
    },
    planId: {
      placeholder: 'plan ID',
    },
    commitMessage: {
      placeholder: 'commit message',
    },
    submittedApprovalId: 'approval_id: {id}',
  },
  tcaWorkspace: {
    empty: 'No active Gate 2 plan to work on',
    testCommit: {
      pick: 'Pick a recent commit…',
      placeholder: 'test commit (manual entry)',
      precheckOk: 'Lineage precheck passed',
    },
    action: {
      precheck: 'Precheck',
      registerMutation: 'Register mutation',
      runExpectedRed: 'Run expected-red',
      runNegativeControl: 'Run negative-control',
      retry: 'Retry',
      submit: 'Submit TCA',
    },
    mutationPatch: {
      placeholder: 'unified diff patch for negative-control',
    },
    mutationId: 'mutation_id: {id}',
    submittedApprovalId: 'approval_id: {id}',
    staleGeneration: {
      hint: 'State has changed — please re-check before running again',
    },
  },
  evidence: {
    title: 'evidence: {id}',
    loading: 'Loading…',
    result: {
      passed: 'passed',
      failed: 'failed',
      error: 'error',
    },
    run: {
      running: 'Running…',
    },
    action: {
      close: 'Close',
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
      allow: 'Allow',
      deny: 'Deny',
    },
    reason: {
      placeholder: 'Reason (suggested when denying)',
    },
    toolRequest: 'Tool permission request: {tool}',
    pendingCount: '+{n} pending',
  },
  diagram: {
    empty: 'No diagram to display',
  },
  dag: {
    empty: 'No task DAG to display',
    parseError: 'Could not parse the current plan content',
  },
  risk: {
    tier: {
      low: 'low',
      medium: 'medium',
      high: 'high',
    },
  },
  preview: {
    empty: 'Select a file on the left to preview',
  },
  session: {
    state: {
      idle: 'idle',
      waiting: 'waiting',
      streaming: 'streaming',
      toolRunning: 'tool running',
      awaitingApproval: 'awaiting approval',
      retrying: 'retrying',
      done: 'done',
      failed: 'failed',
    },
  },
  statusbar: {
    task: 'Task: {id}',
    session: 'session: {id}',
    usage: {
      providerLatest: 'provider latest',
      sessionTotal: 'session total',
    },
  },
  timeline: {
    result: {
      completed: 'ok',
      failed: 'ERROR',
    },
    toolStatus: {
      completed: 'completed',
      inProgress: 'in progress',
      failed: 'failed',
    },
    summary: {
      toolCall: 'tool call',
      toolWithStatus: '{label} ({status})',
      approvalRequest: 'Approval request: {text}',
      approvalDecision: 'Approval decision: {text}',
      stateChange: 'State → {state}',
      retry: 'provider retry',
      codexBroadcast: 'codex broadcast: {method}',
      toolResult: 'tool result',
    },
    raw: 'raw',
    systemEvents: 'System events ×{count}',
  },
  store: {
    bindingsNotReady: 'bindings not ready',
    noFocusedSession: 'no session is pinned to the focused pane — create or pin one first',
    paneLayoutPersistFailed: 'pane pins were not saved, so this arrangement will be lost on restart (the pins themselves still work): {error}',
    sessionUnavailable: 'session {wsid} is recorded but not addressable (no working slot); restart the app or remove it',
    turnsLoadFailed: 'failed to load transcript history for session {wsid}; retry by pinning it again: {error}',
    olderTurnsLoadFailed: 'failed to load older turns for session {wsid}; retry is available: {error}',
  },
  sessionList: {
    empty: 'No sessions yet — use the create buttons above to start one',
    action: {
      create: 'Create',
      pin: 'Pin',
      remove: 'Remove',
    },
    busyTooltip: 'Waiting on a reply',
    pin: {
      blockedByApproval: 'This pane is showing an approval request; you can switch once the approval is completed or dismissed.',
    },
    create: {
      failed: 'Create {provider} session failed: {error}',
    },
    remove: {
      confirmText: 'The session will disappear from this list, but audit events and recordings are retained permanently (not deleted). Remove it?',
      confirmTaskRunText: 'Removing this session will abandon active TaskRun {taskRunId} (cannot be resumed). Audit events and recordings are retained permanently. Remove and abandon TaskRun?',
      confirmSubmit: 'Confirm removal',
      cancel: 'Cancel',
      failed: 'Remove session {wsid} failed: {error}',
    },
    taskRun: {
      badge: 'TaskRun: {id}',
    },
  },
  taskRun: {
    state: {
      created: 'created',
      bound: 'bound',
      aborted: 'aborted',
      stale: 'stale',
      completed: 'completed',
      abandoned: 'abandoned',
    },
    preconditions: {
      title: 'Gate Preconditions',
      gate1: 'Gate 1',
      gate2: 'Gate 2',
      tca: 'TCA',
      missing: 'missing',
    },
    create: {
      title: 'Start TaskRun',
      tcaSelect: 'Select active TCA…',
      planIdPlaceholder: 'plan_id',
      taskIdPlaceholder: 'task_id',
      promptPlaceholder: 'Implementation prompt (optional)',
      start: 'Start TaskRun',
      started: 'Started TaskRun {id} (wsid: {wsid})',
    },
    list: {
      title: 'TaskRuns',
      empty: 'No TaskRuns yet',
      detectStale: 'Detect STALE',
      wsid: 'wsid: {wsid}',
      snapshotDigest: 'snapshot: {digest}',
      staleCause: 'stale_cause: {cause}',
      terminalReason: 'terminal_reason: {reason}',
      gate3Approval: 'gate3: {id}',
      select: 'Select',
      resumePromptPlaceholder: 'Resume prompt (optional)',
      resume: 'Resume session',
    },
    evidence: {
      title: 'Implementation Evidence',
      empty: 'No implementation evidence recorded yet',
      headRefPlaceholder: 'head commit or ref (e.g. HEAD)',
      run: 'Run implementation evidence',
      refresh: 'Refresh evidence',
      headCommit: 'head: {oid}',
    },
    gate3: {
      title: 'Gate 3 Promotion',
      ownerPlaceholder: 'GitHub owner (optional)',
      repoPlaceholder: 'GitHub repo (optional)',
      headBranchPlaceholder: 'head branch',
      baseBranchPlaceholder: 'base branch',
      prTitlePlaceholder: 'PR title (optional)',
      ensurePR: 'Ensure Pull Request',
      prSummary: 'PR #{number} ({owner}/{repo}) — {state}',
      prNumberPlaceholder: 'PR number',
      loadPreview: 'Preview Gate 3',
      ready: 'Ready for Gate 3',
      notReady: 'Not ready for Gate 3',
      checks: 'Required Checks',
      reviews: 'Reviews',
      evidenceList: 'Verified Evidence',
      submit: 'Submit Gate 3',
      submittedApprovalId: 'Gate 3 approval_id: {id}',
    },
  },
  escalation: {
    section: {
      open: 'Open',
      acknowledged: 'Acknowledged',
      resolved: 'Resolved ({n})',
    },
    empty: {
      open: 'No open escalation items',
      acknowledged: 'No acknowledged escalation items',
      resolved: 'No resolved escalation items',
    },
    action: {
      retry: 'Retry',
      ack: 'Acknowledge',
    },
    badge: {
      source: {
        system: 'system',
        manual: 'manual',
      },
      hard: 'hard',
      occurrence: 'occurrence {n}',
    },
    label: {
      blockScope: 'block scope',
      sourceRef: 'source',
      noScope: '(non-blocking)',
    },
    hardNotice: 'Hard item: only the system may resolve it',
    resolve: {
      resolutionPlaceholder: 'Pick a resolution…',
      resolution: {
        fixed: 'Fixed',
        accepted_risk: 'Accepted risk',
        other: 'Other',
      },
      reasonPlaceholder: 'Reason (required)',
      submit: 'Resolve',
    },
    create: {
      title: 'Create escalation item',
      sourceRefPlaceholder: 'Source ref (required, e.g. plan_id/task_id)',
      scope: {
        none: '(non-blocking)',
        workspace: 'workspace',
        gate2: 'gate2:<id>',
        tca: 'tca:<plan>/<task>',
        custom: 'Custom',
      },
      scopeIdPlaceholder: 'ID',
      scopeCustomPlaceholder: 'Full block scope',
      scopeIdRequired: 'A scope is selected but its ID/value is empty — this block scope will not take effect',
      summaryPlaceholder: 'Summary (required)',
      submit: 'Create',
      buttonFrom: 'Create escalation item',
    },
    staleNav: {
      goResubmit: 'Go to resubmit',
      integrityError: 'Data integrity error: the resubmit target could not be parsed',
    },
  },
  newFile: {
    path: {
      placeholder: 'Path (e.g. spec/features/foo.feature or plan/my-plan.yaml)',
    },
    action: {
      create: 'Create file',
    },
    scopeHint: 'Path is outside the managed scope',
    singlePlanBlocked: 'A primary plan file already exists — only one primary plan is allowed at a time',
  },
  unsaved: {
    message: 'This file has unsaved changes.',
    action: { keep: 'Keep editing', discard: 'Discard and leave' },
  },
  // A1b-1: external file change. Only three user-visible message kinds — change
  // notice, read failure, and abort reason; the three-valued sync state stays
  // internal (no persistent status or badge).
  externalChange: {
    notice: 'This file was changed outside the editor. The latest version on disk has been loaded.',
    detected: 'This file was changed outside the editor. Your unsaved changes are still in the editor.',
    writeAborted: 'This file was changed outside the editor. The save was aborted and nothing was written; your edits and the write baseline are unchanged.',
    readFailed: 'Could not read this file to check for external changes: {error}',
    deleted: 'This file no longer exists on disk. The editor content is unchanged.',
    // A1b-2 Phase 1: text for the three-way choice row and side-by-side compare
    // (components: ExternalChangeChoice.vue / ExternalChangeCompare.vue).
    // Wiring is done in Phase 2.
    choice: {
      reload: 'Reload from disk',
      compare: 'Compare',
      keep: 'Keep local',
    },
    compare: {
      left: 'Current editor content (captured at {time})',
      right: 'Disk content (read at {time})',
      rightLoading: 'Reading disk content…',
      rightFailed: 'Could not read the disk content: {error}. Your edits are unchanged.',
      close: 'Close comparison',
    },
    reloadKeptNewInput: 'You edited the file after choosing Reload, so it was not reloaded to avoid discarding your new input.',
  },
  bump: {
    banner: {
      message: 'analysis_base_commit is behind the current HEAD — an update is recommended',
    },
    noBumpNeeded: 'No update needed',
    action: {
      viewDiff: 'View diff',
      rerunAssist: 'Re-run PlannerAssist',
      confirm: 'Confirm update',
    },
    warning: 'Confirming means you have reviewed this code change and confirm the current plan still applies',
    staleVersion: 'Content has changed — please re-run the preview',
  },
}
