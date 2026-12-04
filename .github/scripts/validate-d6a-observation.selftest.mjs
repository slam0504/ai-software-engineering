#!/usr/bin/env node
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { validateObservation } from './validate-d6a-observation.mjs';

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const REPO_ROOT = path.resolve(__dirname, '..', '..');

let passed = 0;
let failed = 0;
function check(name, fn) {
  try {
    fn();
    passed += 1;
    console.log(`ok - ${name}`);
  } catch (e) {
    failed += 1;
    console.error(`FAIL - ${name}`);
    console.error(e);
  }
}

function baseObservation() {
  return {
    schema_version: 1,
    observation_id: 'obs-2026-001',
    run_id: 'run-20261201T000000Z',
    status: 'no_candidate_found',
    source: {
      repo: 'slam0504/ai-software-engineering',
      ref: 'refs/heads/main',
      commit_sha: 'a'.repeat(40),
      build_id: 'b3a-browser-local',
      mode: 'browser_fake_replay',
    },
    target: {
      feature_file: 'docs/architecture/features/spec-plan-editing.feature',
      related_scenario_ids: ['SPE-05', 'SPE-06'],
      risk_area: 'concurrent save and edit',
      goal: 'Probe overlapping typing during slow save response',
    },
    boundaries: {
      provider_mode: 'fake',
      disposable_workspace: true,
      real_accounts_used: false,
      external_network_blocked: true,
      time_budget_seconds: 120,
    },
    scope_claim: {
      claims_bug_free: false,
      cannot_extrapolate_to_native: true,
    },
    repro_steps: [],
    artifacts: {
      screenshots: [{ path: 'artifacts/s1.png', sha256: '1'.repeat(64) }],
      console_logs: [{ path: 'artifacts/console.log', sha256: '2'.repeat(64) }],
      network_logs: [{ path: 'artifacts/network.log', sha256: '3'.repeat(64) }],
    },
    triage: {
      classification: 'no_issue_observed',
      authorization_status: 'not_applicable',
      expected_red_test_authorized: false,
      notes: 'Bounded fake browser run completed cleanly.',
    },
    created_at: '2026-12-01T10:00:00Z',
  };
}

check('schema file is valid JSON matching expected id', () => {
  const schemaPath = path.join(REPO_ROOT, 'schemas', 'exploratory-observation.schema.json');
  const schema = JSON.parse(readFileSync(schemaPath, 'utf8'));
  assert.equal(schema.properties.schema_version.const, 1);
  assert.equal(schema.properties.scope_claim.properties.claims_bug_free.const, false);
  assert.equal(schema.properties.scope_claim.properties.cannot_extrapolate_to_native.const, true);
});

check('accepts valid no_candidate_found observation', () => {
  const errors = validateObservation(baseObservation());
  assert.deepEqual(errors, []);
});

check('accepts valid candidate_found observation with authorized bugfix TDD', () => {
  const obs = baseObservation();
  obs.status = 'candidate_found';
  obs.repro_steps = [
    { step_index: 1, action: 'Edit spec file', observed: 'Dirty state shown' },
    { step_index: 2, action: 'Trigger save and type immediately', observed: 'Observed drift' },
  ];
  obs.triage = {
    classification: 'existing_rule_regression',
    authorization_status: 'authorized_bugfix_scope',
    expected_red_test_authorized: true,
    notes: 'Matches SPE-05 regression under authorized bugfix scope.',
  };
  assert.deepEqual(validateObservation(obs), []);
});

check('accepts valid inconclusive infrastructure failure', () => {
  const obs = baseObservation();
  obs.status = 'inconclusive';
  obs.inconclusive_reason = 'Playwright browser launch timed out in sandbox';
  obs.triage = {
    classification: 'infrastructure_inconclusive',
    authorization_status: 'not_applicable',
    expected_red_test_authorized: false,
    notes: 'Setup failure must not be marked pass or red test.',
  };
  assert.deepEqual(validateObservation(obs), []);
});

check('rejects real accounts, unblocked external network, or native extrapolation claim', () => {
  const obs = baseObservation();
  obs.boundaries.real_accounts_used = true;
  obs.boundaries.external_network_blocked = false;
  obs.scope_claim.claims_bug_free = true;
  obs.scope_claim.cannot_extrapolate_to_native = false;
  const errors = validateObservation(obs);
  assert.ok(errors.some((e) => e.includes('real_accounts_used')));
  assert.ok(errors.some((e) => e.includes('external_network_blocked')));
  assert.ok(errors.some((e) => e.includes('claims_bug_free')));
  assert.ok(errors.some((e) => e.includes('cannot_extrapolate_to_native')));
});

check('rejects expected_red test authorization without matching scope/owner authorization', () => {
  const obs = baseObservation();
  obs.status = 'candidate_found';
  obs.repro_steps = [{ step_index: 1, action: 'Click tab', observed: 'Unexpected switch' }];
  obs.triage = {
    classification: 'candidate_rule_or_scope_change',
    authorization_status: 'pending_owner_approval',
    expected_red_test_authorized: true,
    candidate_rule_summary: 'New rule candidate for tab switch',
    notes: 'Cannot authorize expected-red test before owner approval.',
  };
  const errors = validateObservation(obs);
  assert.ok(errors.some((e) => e.includes('expected_red_test_authorized')));
});

check('rejects inconclusive status trying to authorize expected-red test or lacking reason', () => {
  const obs = baseObservation();
  obs.status = 'inconclusive';
  obs.triage = {
    classification: 'infrastructure_inconclusive',
    authorization_status: 'not_applicable',
    expected_red_test_authorized: true,
    notes: 'bad',
  };
  const errors = validateObservation(obs);
  assert.ok(errors.some((e) => e.includes('inconclusive_reason')));
  assert.ok(errors.some((e) => e.includes('setup/infrastructure failure')));
});

check('rejects non-string optional fields when present while allowing valid optional strings or omission', () => {
  const invalid = baseObservation();
  invalid.inconclusive_reason = { bad: true };
  invalid.triage.candidate_rule_summary = 17;
  const errors = validateObservation(invalid);
  assert.ok(errors.some((e) => e.includes('observation.inconclusive_reason must be a string')));
  assert.ok(errors.some((e) => e.includes('observation.triage.candidate_rule_summary must be a string')));

  const validWithOptionals = baseObservation();
  validWithOptionals.inconclusive_reason = '';
  validWithOptionals.triage.candidate_rule_summary = 'Optional summary text';
  assert.deepEqual(validateObservation(validWithOptionals), []);
});

check('rejects invalid calendar dates and out-of-range times in created_at while accepting valid leap day', () => {
  for (const badTs of [
    '2026-02-30T10:00:00Z',
    '2025-02-29T10:00:00Z',
    '2026-04-31T10:00:00Z',
    '2026-12-01T24:00:00Z',
    '2026-12-01T10:00:00+25:00',
  ]) {
    const obs = baseObservation();
    obs.created_at = badTs;
    const errors = validateObservation(obs);
    assert.ok(
      errors.some((e) => e.includes('observation.created_at must be a valid RFC3339 timestamp')),
      `expected rejection for ${badTs}`,
    );
  }

  for (const goodTs of ['2024-02-29T10:00:00Z', '2024-02-29T23:30:00+08:00']) {
    const obs = baseObservation();
    obs.created_at = goodTs;
    assert.deepEqual(validateObservation(obs), [], `expected acceptance for ${goodTs}`);
  }
});

console.log(`\n${passed} passed, ${failed} failed`);
if (failed > 0) process.exitCode = 1;
