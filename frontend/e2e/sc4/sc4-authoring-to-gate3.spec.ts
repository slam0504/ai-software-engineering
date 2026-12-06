// C2 SC4 end-to-end acceptance walkthrough:
// Spec authoring -> Gate 1 -> Plan authoring (permission_schema: 1) -> Gate 2 (risk selection)
// -> TCA -> TaskRun creation -> Implementation Evidence -> PR -> Gate 3 resolution.
import { expect, test } from '@playwright/test';

test('SC4: continuous authoring-to-Gate-3 in-app walkthrough with permission_schema: 1', async ({ page }) => {
  await page.addInitScript(() => {
    type GateEntryState = {
      approval_id: string;
      state: string;
      gate: string;
      subject: string;
      bindings?: Array<{ kind: string; role?: string; ref: string; digest: string }>;
      base_commit?: string;
      terminal_cause?: string;
    };

    type TaskRunState = {
      task_run_id: string;
      state: string;
      plan_id: string;
      task_id: string;
      wsid: string;
      snapshot_digest: string;
      selected_risk_tier: string;
      permission_manifest_digest: string;
      oracle_surface_digest: string;
      test_commit: string;
      implementation_base_commit: string;
      gate1_approval_id: string;
      gate2_approval_id: string;
      tca_approval_id: string;
      gate3_approval_id?: string;
      created_at: string;
      bound_at?: string;
    };

    type ImplEvidenceState = {
      schema_version: number;
      evidence_id: string;
      task_run_id: string;
      kind: string;
      plan_commit: string;
      base_commit: string;
      head_commit: string;
      executable: string;
      argv: string[];
      cwd: string;
      exit_code: number;
      stdout_digest: string;
      stderr_digest: string;
      started_at: string;
      finished_at: string;
      result: string;
    };

    const listeners = new Map<string, Array<(payload?: unknown) => void>>();
    const emit = (name: string, payload?: unknown) => {
      for (const cb of listeners.get(name) ?? []) cb(payload);
    };

    const specFiles = new Map<string, { content: string; digest: string }>();
    const planFiles = new Map<string, { content: string; digest: string }>();
    const gates = new Map<string, GateEntryState>();
    const taskRuns = new Map<string, TaskRunState>();
    const implEvidences = new Map<string, ImplEvidenceState[]>();
    const sessions: Array<{
      wsid: string;
      provider: string;
      task_label: string;
      resume_session_id: string;
      created_at: string;
      available: boolean;
      state: string;
      task_run_id?: string;
      snapshot_digest?: string;
    }> = [];
    type RiskSelectionState = {
      TaskID: string;
      SelectedRiskTier: string;
      OverrideReason: string;
    };

    type PlanOpRecord = {
      op: 'PlanWrite' | 'PreviewPlanCommit' | 'ConfirmPlanCommit' | 'SubmitPlanForApproval';
      path?: string;
      content?: string;
      expectedDigest?: string;
      message?: string;
      planId?: string;
    };

    const tcaEvidenceRuns = new Map<string, Record<string, unknown>>();
    const recordedRiskSelections: Array<{ approvalId: string; selections: RiskSelectionState[] }> = [];
    const writtenPlanFiles: Array<{ path: string; content: string; expectedDigest: string }> = [];
    const planOps: PlanOpRecord[] = [];
    let planCommitted = false;
    let planPreviewToken: { HeadOID: string; TreeDigest: string; AnalysisBase: string } | null = null;

    const headOID = 'a'.repeat(40);
    const implHeadOID = 'b'.repeat(40);
    const baseOID = 'c'.repeat(40);
    const sha256Of = (tag: string) => `sha256:${tag.padEnd(64, '0').slice(0, 64)}`;

    let seq = 0;
    const nextDigest = (prefix: string) => `${prefix}-${++seq}`;

    const win = window as unknown as {
      runtime?: Record<string, unknown>;
      go?: { main?: { App?: Record<string, (...args: unknown[]) => unknown> } };
      __sc4State?: {
        recordedRiskSelections: typeof recordedRiskSelections;
        writtenPlanFiles: typeof writtenPlanFiles;
        planOps: typeof planOps;
      };
    };

    win.__sc4State = { recordedRiskSelections, writtenPlanFiles, planOps };

    win.runtime = {
      EventsOnMultiple(eventName: string, callback: (payload?: unknown) => void) {
        const list = listeners.get(eventName) ?? [];
        list.push(callback);
        listeners.set(eventName, list);
        return () => {
          const cur = listeners.get(eventName) ?? [];
          listeners.set(eventName, cur.filter(fn => fn !== callback));
        };
      },
      EventsOff(eventName: string) {
        listeners.delete(eventName);
      },
      EventsOffAll() {
        listeners.clear();
      },
      EventsOnce(eventName: string, callback: (payload?: unknown) => void) {
        const off = (win.runtime!.EventsOnMultiple as (n: string, cb: (p?: unknown) => void) => () => void)(
          eventName,
          (payload?: unknown) => {
            off();
            callback(payload);
          },
        );
      },
      EventsEmit(eventName: string, payload?: unknown) {
        emit(eventName, payload);
      },
      LogPrint() {},
      LogTrace() {},
      LogDebug() {},
      LogInfo() {},
      LogWarning() {},
      LogError() {},
      LogFatal() {},
    };

    win.go = {
      main: {
        App: {
          CLIInfo: async () => ({
            ready: 'true',
            workspace: '/tmp/sc4-workspace',
            workspaceSource: 'env',
            toolsDir: '/tmp/sc4-tools',
            toolsSource: 'env',
            node: 'v26.13.1',
            startupError: '',
          }),
          ReadyAck: async () => undefined,
          WorkspaceConfirmationStatus: async () => ({
            required: false,
            confirmed: true,
            workspace: '/tmp/sc4-workspace',
            source: 'env',
            reasons: [],
          }),
          ConfirmWorkspace: async () => undefined,
          ListSessions: async () => sessions.slice(),
          PaneLayout: async () => ({ pins: ['', ''], focused: '' }),
          SetPaneLayout: async () => undefined,
          ListWorkspace: async () => [],
          ReadWorkspaceFile: async () => '',
          LoadTurnsBefore: async () => [],
          CreateSession: async () => 'WSID-PLAIN',
          RemoveSession: async () => undefined,
          StartSession: async () => undefined,
          SendMessage: async () => undefined,
          EndSession: async () => undefined,
          NewSession: async () => undefined,
          TerminateSession: async () => undefined,
          RecoverCodexRecording: async () => undefined,
          AuthStatus: async () => 'ok',
          StartLogin: async () => undefined,
          CancelLogin: async () => undefined,
          Logout: async () => undefined,
          ResolveApproval: async () => undefined,
          RestartCodexServerRecorded: async () => undefined,
          RestoreViews: async () => ({}),
          ReadDiagram: async () => '',
          EscalationList: async () => [],
          EscalationCreate: async () => 'ESC-1',
          EscalationAck: async () => undefined,
          EscalationResolve: async () => undefined,

          // Spec authoring + Gate 1
          SpecList: async () => Array.from(specFiles.keys()).map(p => ({
            name: p.split('/').pop() ?? p, path: p, isDir: false,
          })),
          SpecRead: async (path: unknown) => {
            const p = String(path);
            return specFiles.get(p) ?? { content: '', digest: '' };
          },
          SpecWrite: async (path: unknown, content: unknown) => {
            const p = String(path);
            const d = nextDigest('spec');
            specFiles.set(p, { content: String(content), digest: d });
            return d;
          },
          SpecAssist: async () => 'corr-spec',
          PreviewSpecCommit: async () => ({
            token: { HeadOID: headOID, TreeDigest: sha256Of('spectree'), AnalysisBase: headOID },
            diff: '+ Feature: SC4',
          }),
          ConfirmSpecCommit: async () => undefined,
          SubmitForApproval: async () => {
            const id = 'G1-SC4';
            const bindings = [{ kind: 'spec_manifest', ref: 'workspace', digest: sha256Of('specm') }];
            gates.set(id, {
              approval_id: id,
              state: 'pending',
              gate: 'gate1',
              subject: 'workspace',
              bindings,
            });
            emit('workbench:event', {
              event_id: `ev-${id}`,
              ts: '2026-12-01T00:00:00Z',
              provider: '',
              scope: 'workspace',
              kind: 'gate_request',
              bindings,
              payload: { approval_id: id, gate: 'gate1', subject: 'workspace' },
            });
            return id;
          },

          // Plan authoring + Gate 2
          PlanList: async () => Array.from(planFiles.keys()).map(p => ({
            name: p.split('/').pop() ?? p, path: p, isDir: false,
          })),
          PlanRead: async (path: unknown) => {
            const p = String(path);
            return planFiles.get(p) ?? { content: '', digest: '' };
          },
          PlanWrite: async (path: unknown, content: unknown, expectedDigest?: unknown) => {
            const p = String(path);
            const c = String(content);
            const exp = expectedDigest === undefined ? '' : String(expectedDigest);
            const d = nextDigest('plan');
            planFiles.set(p, { content: c, digest: d });
            writtenPlanFiles.push({ path: p, content: c, expectedDigest: exp });
            planOps.push({ op: 'PlanWrite', path: p, content: c, expectedDigest: exp });
            planCommitted = false;
            return d;
          },
          PlanAssist: async () => 'corr-plan',
          PreviewPlanCommit: async () => {
            const token = { HeadOID: headOID, TreeDigest: sha256Of('plantree'), AnalysisBase: headOID };
            planPreviewToken = token;
            planOps.push({ op: 'PreviewPlanCommit' });
            return {
              token,
              diff: '+ plan_id: P1',
            };
          },
          ConfirmPlanCommit: async (token: unknown, message: unknown) => {
            const t = token as { HeadOID?: string; TreeDigest?: string } | null;
            if (!planPreviewToken || !t || t.HeadOID !== planPreviewToken.HeadOID || t.TreeDigest !== planPreviewToken.TreeDigest) {
              throw new Error('invalid plan commit preview token');
            }
            planPreviewToken = null;
            planCommitted = true;
            planOps.push({ op: 'ConfirmPlanCommit', message: String(message ?? '') });
          },
          PreviewAnalysisBaseBump: async () => ({
            token: { plan_rel: 'plan/P1.yaml', old: headOID, head: headOID, buffer_digest: 'd' },
            old: headOID, head: headOID, commits: [], touched_files: [], no_bump_needed: true,
          }),
          ConfirmAnalysisBaseBump: async () => 'd',
          SubmitPlanForApproval: async (planId: unknown) => {
            if (!planCommitted) {
              throw new Error('plan changes must be committed before submitting for Gate 2 approval');
            }
            const id = 'G2-SC4';
            const pid = String(planId);
            const subject = `plan:${pid}`;
            planOps.push({ op: 'SubmitPlanForApproval', planId: pid });
            const bindings = [
              { kind: 'gate1_approval', ref: 'approval:G1-SC4', digest: sha256Of('g1') },
              { kind: 'base_commit', ref: 'plan_commit', digest: `git:sha1:${headOID}` },
            ];
            gates.set(id, {
              approval_id: id,
              state: 'pending',
              gate: 'gate2',
              subject,
              base_commit: headOID,
              bindings,
            });
            emit('workbench:event', {
              event_id: `ev-${id}`,
              ts: '2026-12-01T00:00:00Z',
              provider: '',
              scope: 'workspace',
              kind: 'gate_request',
              bindings,
              payload: { approval_id: id, gate: 'gate2', subject, base_commit: headOID },
            });
            return id;
          },

          // Gate console & decision
          GateList: async () => Array.from(gates.values()),
          GateDecisionContext: async () => ({
            tasks: [{ task_id: 'T1', title: 'Implement SC4 slice', minimum_risk_tier: 'medium', planner_risk_tier: 'high' }],
          }),
          GateDecide: async (id: unknown, decision: unknown, _reason: unknown, riskSelections: unknown) => {
            const approvalId = String(id);
            const dec = String(decision);
            const entry = gates.get(approvalId);
            if (!entry) throw new Error(`unknown gate ${approvalId}`);
            if (entry.gate === 'gate2' && dec === 'approved') {
              if (!Array.isArray(riskSelections) || riskSelections.length === 0) {
                throw new Error(`gate2 approval ${approvalId} requires non-empty riskSelections`);
              }
              const normalized = riskSelections.map((sel) => {
                const s = sel as Partial<RiskSelectionState>;
                return {
                  TaskID: String(s.TaskID ?? ''),
                  SelectedRiskTier: String(s.SelectedRiskTier ?? ''),
                  OverrideReason: String(s.OverrideReason ?? ''),
                };
              });
              recordedRiskSelections.push({ approvalId, selections: normalized });
            } else if (Array.isArray(riskSelections) && riskSelections.length > 0) {
              const normalized = riskSelections.map((sel) => {
                const s = sel as Partial<RiskSelectionState>;
                return {
                  TaskID: String(s.TaskID ?? ''),
                  SelectedRiskTier: String(s.SelectedRiskTier ?? ''),
                  OverrideReason: String(s.OverrideReason ?? ''),
                };
              });
              recordedRiskSelections.push({ approvalId, selections: normalized });
            }
            entry.state = dec === 'approved' ? 'active' : 'rejected';
            if (entry.gate === 'gate3_promotion' && dec === 'approved') {
              const trId = entry.subject.replace(/^taskrun:/, '');
              const tr = taskRuns.get(trId);
              if (tr) {
                tr.state = 'completed';
                tr.gate3_approval_id = approvalId;
              }
            }
          },

          // TCA
          EvidenceCommitCandidates: async () => [{ oid: headOID, subject: 'test: add SC4 expected-red test' }],
          ValidateTestCommit: async () => undefined,
          RegisterMutation: async () => 'MUT-SC4',
          RunEvidence: async (_g2: unknown, _plan: unknown, _task: unknown, _tc: unknown, kind: unknown) => {
            const k = String(kind);
            const id = k === 'expected_red' ? 'EV-RED-SC4' : 'EV-NEG-SC4';
            tcaEvidenceRuns.set(id, {
              evidence_id: id,
              kind: k,
              result: 'passed',
              test_commit: headOID,
              observed_failure: '',
            });
            return id;
          },
          EvidenceGet: async (id: unknown) => tcaEvidenceRuns.get(String(id)) ?? { evidence_id: String(id), result: 'passed', test_commit: headOID },
          SubmitTestContract: async (planId: unknown, taskId: unknown) => {
            const id = 'TCA-SC4';
            const subject = `task:${String(planId)}/${String(taskId)}`;
            const bindings = [
              { kind: 'gate2_approval', ref: 'approval:G2-SC4', digest: sha256Of('g2') },
              { kind: 'base_commit', ref: 'plan_commit', digest: `git:sha1:${headOID}` },
              { kind: 'oracle_surface', ref: headOID, digest: sha256Of('oracle') },
              { kind: 'evidence_run', role: 'expected_red', ref: 'EV-RED-SC4', digest: sha256Of('red') },
              { kind: 'evidence_run', role: 'negative_control', ref: 'EV-NEG-SC4', digest: sha256Of('neg') },
              { kind: 'mutation', ref: 'MUT-SC4', digest: sha256Of('mut') },
            ];
            gates.set(id, {
              approval_id: id,
              state: 'pending',
              gate: 'test_contract_approval',
              subject,
              bindings,
            });
            emit('workbench:event', {
              event_id: `ev-${id}`,
              ts: '2026-12-01T00:00:00Z',
              provider: '',
              scope: 'workspace',
              kind: 'gate_request',
              bindings,
              payload: { approval_id: id, gate: 'test_contract_approval', subject },
            });
            return id;
          },

          // TaskRun + Implementation Evidence + Gate 3
          StartTaskRunSession: async (spec: unknown) => {
            const s = spec as { plan_id: string; task_id: string; gate1_approval_id?: string; gate2_approval_id?: string; tca_approval_id?: string };
            const gate2ApprovalId = s.gate2_approval_id ?? 'G2-SC4';
            const gate2Decision = recordedRiskSelections.find(r => r.approvalId === gate2ApprovalId);
            const selectedTier = gate2Decision?.selections.find(sel => sel.TaskID === s.task_id)?.SelectedRiskTier;
            if (!selectedTier) {
              throw new Error(`missing Gate 2 risk selection for ${gate2ApprovalId}/${s.task_id}`);
            }
            const taskRunId = '01JSC4TASKRUN0000000000001';
            const snapDigest = sha256Of('snapshot');
            const wsid = 'WSID-SC4';
            taskRuns.set(taskRunId, {
              task_run_id: taskRunId,
              state: 'bound',
              plan_id: s.plan_id,
              task_id: s.task_id,
              wsid,
              snapshot_digest: snapDigest,
              selected_risk_tier: selectedTier,
              permission_manifest_digest: sha256Of('perm'),
              oracle_surface_digest: sha256Of('oracle'),
              test_commit: headOID,
              implementation_base_commit: headOID,
              gate1_approval_id: s.gate1_approval_id ?? 'G1-SC4',
              gate2_approval_id: gate2ApprovalId,
              tca_approval_id: s.tca_approval_id ?? 'TCA-SC4',
              created_at: '2026-12-01T00:00:00Z',
              bound_at: '2026-12-01T00:00:01Z',
            });
            sessions.push({
              wsid,
              provider: 'claude',
              task_label: `${s.plan_id}/${s.task_id}`,
              resume_session_id: 'claude-sess-sc4',
              created_at: '2026-12-01T00:00:01Z',
              available: true,
              state: 'idle',
              task_run_id: taskRunId,
              snapshot_digest: snapDigest,
            });
            return {
              task_run_id: taskRunId,
              snapshot_digest: snapDigest,
              wsid,
              plan_id: s.plan_id,
              task_id: s.task_id,
            };
          },
          ResumeTaskRunSession: async (wsid: unknown) => ({
            task_run_id: '01JSC4TASKRUN0000000000001',
            snapshot_digest: sha256Of('snapshot'),
            wsid: String(wsid),
            plan_id: 'P1',
            task_id: 'T1',
          }),
          ListTaskRuns: async () => Array.from(taskRuns.values()),
          GetTaskRun: async (id: unknown) => taskRuns.get(String(id)),
          DetectTaskRunStale: async () => [],
          RunImplementationEvidence: async (taskRunId: unknown, _headRef: unknown) => {
            const trId = String(taskRunId);
            const ev: ImplEvidenceState = {
              schema_version: 1,
              evidence_id: 'EV-IMPL-SC4',
              task_run_id: trId,
              kind: 'test_run',
              plan_commit: headOID,
              base_commit: headOID,
              head_commit: implHeadOID,
              executable: 'go',
              argv: ['test', './...'],
              cwd: '/tmp/sc4-workspace',
              exit_code: 0,
              stdout_digest: sha256Of('stdout'),
              stderr_digest: sha256Of('stderr'),
              started_at: '2026-12-01T00:01:00Z',
              finished_at: '2026-12-01T00:01:02Z',
              result: 'passed',
            };
            const list = implEvidences.get(trId) ?? [];
            list.push(ev);
            implEvidences.set(trId, list);
            return ev;
          },
          ListImplementationEvidence: async (taskRunId: unknown) => implEvidences.get(String(taskRunId)) ?? [],
          EnsureTaskRunPullRequest: async (input: unknown) => {
            const req = input as { owner?: string; repo?: string };
            return {
              owner: req.owner || 'octo',
              repo: req.repo || 'demo',
              pr_number: 42,
              head_oid: implHeadOID,
              base_oid: baseOID,
              state: 'open',
            };
          },
          GetGate3Preview: async (taskRunId: unknown, prNumber: unknown, owner: unknown, repo: unknown) => {
            const trId = String(taskRunId);
            return {
              task_run_id: trId,
              owner: String(owner || 'octo'),
              repo: String(repo || 'demo'),
              pr_number: Number(prNumber),
              pr_state: 'open',
              promotion_head: implHeadOID,
              main_base: baseOID,
              oracle_surface_digest: sha256Of('oracle'),
              required_check_digest: sha256Of('checks'),
              provenance_digest: sha256Of('prov'),
              ready: true,
              checks: [{ context: 'ci/go-test', status: 'completed', conclusion: 'success' }],
              reviews: [{
                reviewer_login: 'reviewer-1',
                permission: 'write',
                review_id: 901,
                state: 'APPROVED',
                reviewed_head_sha: implHeadOID,
                submitted_at: '2026-12-01T00:02:00Z',
              }],
              evidence: implEvidences.get(trId) ?? [],
            };
          },
          SubmitGate3: async (input: unknown) => {
            const req = input as { task_run_id: string; pr_number: number; owner?: string; repo?: string };
            const approvalId = 'G3-SC4';
            const repoPR = `${req.owner || 'octo'}/${req.repo || 'demo'}#${req.pr_number}`;
            gates.set(approvalId, {
              approval_id: approvalId,
              state: 'pending',
              gate: 'gate3_promotion',
              subject: `taskrun:${req.task_run_id}`,
              bindings: [
                { kind: 'task_run', ref: `taskrun:${req.task_run_id}`, digest: sha256Of('snapshot') },
                { kind: 'promotion_head', ref: `pr:${req.pr_number}`, digest: `git:sha1:${implHeadOID}` },
                { kind: 'main_base', ref: repoPR, digest: `git:sha1:${baseOID}` },
                { kind: 'oracle_surface', ref: headOID, digest: sha256Of('oracle') },
                { kind: 'required_check_manifest', ref: repoPR, digest: sha256Of('checks') },
                { kind: 'review_evidence_provenance', ref: `pr:${req.pr_number}`, digest: sha256Of('prov') },
              ],
            });
            return approvalId;
          },
          VerifyAuditLog: async () => ({
            valid: true,
            total_lines: 0,
            legacy_lines: 0,
            chained_lines: 0,
            first_chained_line: 0,
            last_seq: 0,
            last_hash: '',
          }),
          AdmissionStatus: async () => ({
            active_by_provider: {},
            parked_by_provider: {},
            active_evidence_slots: 0,
          }),
        },
      },
    };
  });

  await page.goto('/');
  await expect(page.locator('.meta')).toContainText('/tmp/sc4-workspace');

  // 1. Spec authoring -> Gate 1
  await page.locator('[data-test="tab-spec"]').click();
  await page.locator('[data-test="new-file-path"]').fill('spec/features/sc4.feature');
  await page.locator('[data-test="new-file-submit"]').click();
  const specEditor = page.locator('[data-test="editor-host"] .cm-content');
  await specEditor.waitFor({ state: 'visible' });
  await specEditor.click();
  await page.keyboard.insertText('Feature: SC4 Walkthrough\n  @SC4\n  Scenario: Complete flow\n    Given ready\n');
  await page.locator('[data-test="save"]').click();
  await page.locator('[data-test="submit-for-approval"]').click();

  await expect(page.locator('[data-test="entry-G1-SC4"]')).toBeVisible();
  await page.locator('[data-test="entry-G1-SC4"] [data-test="approve"]').click();
  await expect(page.locator('[data-test="badge-G1-SC4"]')).toContainText('已生效');

  // 2. Plan authoring (permission_schema: 1 template) -> Gate 2 with risk selection
  await page.getByRole('button', { name: '計畫', exact: true }).click();
  await page.locator('[data-test="new-file-path"]').fill('plan/permissions/T1.yaml');
  await page.locator('[data-test="new-file-submit"]').click();
  const planEditor = page.locator('[data-test="editor-host"] .cm-content');
  await expect(planEditor).toContainText('permission_schema: 1');
  await expect(planEditor).toContainText('allow: []');
  await expect(planEditor).toContainText('ask: []');
  await expect(planEditor).toContainText('deny: []');

  await page.locator('[data-test="new-file-path"]').fill('plan/P1.yaml');
  await page.locator('[data-test="new-file-submit"]').click();
  await expect(planEditor).toContainText('plan_id: P1');
  await expect(page.locator('[data-test="editor-host"]')).not.toHaveAttribute('data-editing-suspended', 'true');

  const analysisBaseCommit = 'a'.repeat(40);
  const specManifestDigest = `sha256:${'specm'.padEnd(64, '0').slice(0, 64)}`;
  const editedPlanContent = [
    'plan_id: P1',
    `analysis_base_commit: "${analysisBaseCommit}"`,
    `spec_manifest: "${specManifestDigest}"`,
    'risk_policy: plan/risk-policy.yaml',
    'tasks:',
    '  - id: T1',
    '    title: "Implement SC4 slice"',
    '    scenarios: ["SC4"]',
    '    depends_on: []',
    '    impact:',
    '      contexts: []',
    '      modules: []',
    '    completion: []',
    '    minimum_risk_tier: medium',
    '    planner_risk_tier: high',
    '    permissions_ref: permissions/T1.yaml',
    '    test_contract:',
    '      command:',
    '        executable: "go"',
    '        argv: ["test", "./..."]',
    '      expected_failure:',
    '        test_ids: ["TestSC4"]',
    '        matcher: "FAIL"',
    '',
  ].join('\n');

  await planEditor.click();
  await page.keyboard.press('ControlOrMeta+A');
  await page.keyboard.insertText(editedPlanContent);
  const planSaveBtn = page.locator('[data-test="save"]');
  await expect(planSaveBtn).toBeEnabled();
  await planSaveBtn.click();
  await expect(planSaveBtn).toBeDisabled();

  await page.locator('[data-test="preview-commit"]').click();
  await expect(page.locator('[data-test="commit-diff"]')).toBeVisible();
  await page.locator('[data-test="commit-message"]').fill('feat(plan): add SC4 plan P1');
  await page.locator('[data-test="confirm-commit"]').click();
  await expect(page.locator('[data-test="commit-diff"]')).toHaveCount(0);

  await page.locator('[data-test="plan-id"]').fill('P1');
  await page.locator('[data-test="submit-gate2"]').click();

  await expect(page.locator('[data-test="entry-G2-SC4"]')).toBeVisible();

  const planState = await page.evaluate(() => {
    const w = window as unknown as {
      __sc4State?: {
        writtenPlanFiles: Array<{ path: string; content: string; expectedDigest: string }>;
        planOps: Array<{
          op: string;
          path?: string;
          content?: string;
          expectedDigest?: string;
          message?: string;
          planId?: string;
        }>;
      };
    };
    return w.__sc4State;
  });
  expect(planState).toBeDefined();
  const p1Writes = planState!.writtenPlanFiles.filter(f => f.path === 'plan/P1.yaml');
  expect(p1Writes).toHaveLength(2);
  expect(p1Writes[1].expectedDigest).not.toBe('');
  expect(p1Writes[1].content).toBe(editedPlanContent);
  expect(p1Writes[1].content).toContain(`analysis_base_commit: "${analysisBaseCommit}"`);
  expect(p1Writes[1].content).toContain('title: "Implement SC4 slice"');
  expect(p1Writes[1].content).toContain('scenarios: ["SC4"]');

  const createP1OpIdx = planState!.planOps.findIndex(
    o => o.op === 'PlanWrite' && o.path === 'plan/P1.yaml' && o.expectedDigest === '',
  );
  expect(createP1OpIdx).toBeGreaterThanOrEqual(0);
  const opsAfterCreate = planState!.planOps.slice(createP1OpIdx + 1);
  expect(opsAfterCreate.map(o => o.op)).toEqual([
    'PlanWrite',
    'PreviewPlanCommit',
    'ConfirmPlanCommit',
    'SubmitPlanForApproval',
  ]);
  expect(opsAfterCreate[0].path).toBe('plan/P1.yaml');
  expect(opsAfterCreate[0].content).toBe(editedPlanContent);
  expect(opsAfterCreate[2].message).toBe('feat(plan): add SC4 plan P1');
  expect(opsAfterCreate[3].planId).toBe('P1');

  await page.locator('[data-test="entry-G2-SC4"] [data-test="selected-T1"]').selectOption('medium');
  await page.locator('[data-test="entry-G2-SC4"] [data-test="override-reason-T1"]').fill('SC4 risk selection');
  await page.locator('[data-test="entry-G2-SC4"] [data-test="approve"]').click();
  await expect(page.locator('[data-test="badge-G2-SC4"]')).toContainText('已生效');

  const recordedRiskSelections = await page.evaluate(() => {
    const w = window as unknown as {
      __sc4State?: {
        recordedRiskSelections: Array<{
          approvalId: string;
          selections: Array<{ TaskID: string; SelectedRiskTier: string; OverrideReason: string }>;
        }>;
      };
    };
    return w.__sc4State?.recordedRiskSelections ?? [];
  });
  expect(recordedRiskSelections).toEqual([
    {
      approvalId: 'G2-SC4',
      selections: [
        {
          TaskID: 'T1',
          SelectedRiskTier: 'medium',
          OverrideReason: 'SC4 risk selection',
        },
      ],
    },
  ]);

  // 3. TCA -> Expected-Red + Negative-Control -> Approval
  await page.getByRole('button', { name: '測試契約核可', exact: true }).click();
  await page.locator('[data-test="test-commit-select-T1"]').selectOption({ index: 1 });
  await page.locator('[data-test="precheck-T1"]').click();
  await expect(page.locator('[data-test="precheck-ok-T1"]')).toBeVisible();
  await page.locator('[data-test="mutation-patch-T1"]').fill('diff --git a/x b/x\n--- a/x\n+++ b/x\n');
  await page.locator('[data-test="register-mutation-T1"]').click();
  await expect(page.locator('[data-test="mutation-id-T1"]')).toContainText('MUT-SC4');
  await page.locator('[data-test="run-expected_red-T1"]').click();
  await expect(page.locator('[data-test="run-result-expected_red-T1"]')).toContainText('通過');
  await page.locator('[data-test="run-negative_control-T1"]').click();
  await expect(page.locator('[data-test="run-result-negative_control-T1"]')).toContainText('通過');
  await page.locator('[data-test="submit-tca-T1"]').click();
  await expect(page.locator('[data-test="submit-result-T1"]')).toContainText('TCA-SC4');

  await expect(page.locator('[data-test="entry-TCA-SC4"]')).toBeVisible();
  await page.locator('[data-test="entry-TCA-SC4"] [data-test="approve"]').click();
  await expect(page.locator('[data-test="badge-TCA-SC4"]')).toContainText('已生效');

  // 4. TaskRun creation -> SessionList badge -> Implementation Evidence -> PR -> Gate 3 resolution
  await page.locator('[data-test="tab-taskrun"]').click();
  await expect(page.locator('[data-test="precond-gate1"]')).toContainText('G1-SC4');
  await expect(page.locator('[data-test="precond-gate2"]')).toContainText('G2-SC4');
  await expect(page.locator('[data-test="precond-tca"]')).toContainText('TCA-SC4');

  await page.locator('[data-test="taskrun-prompt"]').fill('Implement SC4 task T1');
  await page.locator('[data-test="taskrun-start"]').click();
  await expect(page.locator('[data-test="taskrun-start-result"]')).toContainText('01JSC4TASKRUN0000000000001');
  await expect(page.locator('[data-test="taskrun-badge-WSID-SC4"]')).toContainText('01JSC4TASKRUN0000000000001');

  await page.locator('[data-test="impl-head-ref"]').fill('HEAD');
  await page.locator('[data-test="impl-run-evidence"]').click();
  await expect(page.locator('[data-test="impl-ev-result-EV-IMPL-SC4"]')).toContainText('通過');

  await page.locator('[data-test="gate3-owner"]').fill('octo');
  await page.locator('[data-test="gate3-repo"]').fill('demo');
  await page.locator('[data-test="gate3-head-branch"]').fill('feat/sc4');
  await page.locator('[data-test="gate3-base-branch"]').fill('main');
  await page.locator('[data-test="gate3-ensure-pr"]').click();
  await expect(page.locator('[data-test="gate3-pr-summary"]')).toContainText('#42');
  await expect(page.locator('[data-test="gate3-preview-ready"]')).toContainText('符合 Gate 3 送核條件');
  await expect(page.locator('[data-test="gate3-preview-reviews"]')).toContainText('reviewer-1');

  await page.locator('[data-test="gate3-submit"]').click();
  await expect(page.locator('[data-test="gate3-submit-result"]')).toContainText('G3-SC4');

  await expect(page.locator('[data-test="gate3-section-G3-SC4"]')).toBeVisible();
  await page.locator('[data-test="entry-G3-SC4"] [data-test="approve"]').click();
  await expect(page.locator('[data-test="badge-G3-SC4"]')).toContainText('已生效');
  await expect(page.locator('[data-test="taskrun-state-01JSC4TASKRUN0000000000001"]')).toContainText('已完成');
});
