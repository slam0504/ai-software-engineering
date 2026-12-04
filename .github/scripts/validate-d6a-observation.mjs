#!/usr/bin/env node
import { readFileSync } from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const SHA1_HEX_RE = /^[0-9a-f]{40}$/;
const SHA256_HEX_RE = /^[0-9a-f]{64}$/;
const RFC3339_RE = /^(\d{4})-(\d{2})-(\d{2})T(\d{2}):(\d{2}):(\d{2})(?:\.\d+)?(Z|[+-](\d{2}):(\d{2}))$/;

const ALLOWED_TOP_KEYS = new Set([
  'schema_version',
  'observation_id',
  'run_id',
  'status',
  'inconclusive_reason',
  'source',
  'target',
  'boundaries',
  'scope_claim',
  'repro_steps',
  'artifacts',
  'triage',
  'created_at',
]);

const ALLOWED_STATUS = new Set(['candidate_found', 'no_candidate_found', 'inconclusive']);
const ALLOWED_CLASSIFICATION = new Set([
  'observation_only',
  'existing_rule_regression',
  'candidate_rule_or_scope_change',
  'infrastructure_inconclusive',
  'no_issue_observed',
]);
const ALLOWED_AUTH_STATUS = new Set([
  'not_applicable',
  'pending_scope_authorization',
  'authorized_bugfix_scope',
  'pending_owner_approval',
  'approved_by_owner',
]);

function assertPlainObject(val, label, errors) {
  if (!val || typeof val !== 'object' || Array.isArray(val)) {
    errors.push(`${label} must be an object`);
    return false;
  }
  return true;
}

function checkAllowedKeys(obj, allowed, label, errors) {
  for (const key of Object.keys(obj)) {
    if (!allowed.has(key)) {
      errors.push(`${label} contains unexpected field ${JSON.stringify(key)}`);
    }
  }
}

function assertNonEmptyString(val, label, errors) {
  if (typeof val !== 'string' || val.trim() === '') {
    errors.push(`${label} must be a non-empty string`);
    return false;
  }
  return true;
}

function validateArtifactArray(arr, label, errors) {
  if (!Array.isArray(arr)) {
    errors.push(`${label} must be an array`);
    return;
  }
  arr.forEach((item, idx) => {
    const itemLabel = `${label}[${idx}]`;
    if (!assertPlainObject(item, itemLabel, errors)) return;
    checkAllowedKeys(item, new Set(['path', 'sha256']), itemLabel, errors);
    assertNonEmptyString(item.path, `${itemLabel}.path`, errors);
    if (typeof item.sha256 !== 'string' || !SHA256_HEX_RE.test(item.sha256)) {
      errors.push(`${itemLabel}.sha256 must be 64 lowercase hex characters`);
    }
  });
}

function isValidRfc3339Timestamp(value) {
  if (typeof value !== 'string') return false;
  const match = RFC3339_RE.exec(value);
  if (!match) return false;

  const year = Number(match[1]);
  const month = Number(match[2]);
  const day = Number(match[3]);
  const hour = Number(match[4]);
  const minute = Number(match[5]);
  const second = Number(match[6]);
  const tz = match[7];

  if (month < 1 || month > 12 || day < 1 || day > 31) return false;
  if (hour > 23 || minute > 59 || second > 59) return false;
  if (tz !== 'Z') {
    const tzHour = Number(match[8]);
    const tzMinute = Number(match[9]);
    if (tzHour > 23 || tzMinute > 59) return false;
  }

  const utcDate = new Date(Date.UTC(year, month - 1, day));
  utcDate.setUTCFullYear(year);
  if (
    utcDate.getUTCFullYear() !== year ||
    utcDate.getUTCMonth() !== month - 1 ||
    utcDate.getUTCDate() !== day
  ) {
    return false;
  }

  return !Number.isNaN(Date.parse(value));
}

export function validateObservation(obs) {
  const errors = [];
  if (!assertPlainObject(obs, 'observation', errors)) {
    return errors;
  }

  checkAllowedKeys(obs, ALLOWED_TOP_KEYS, 'observation', errors);

  if (obs.schema_version !== 1) {
    errors.push('observation.schema_version must equal 1');
  }
  assertNonEmptyString(obs.observation_id, 'observation.observation_id', errors);
  assertNonEmptyString(obs.run_id, 'observation.run_id', errors);

  if (!ALLOWED_STATUS.has(obs.status)) {
    errors.push(`observation.status must be one of ${Array.from(ALLOWED_STATUS).join(', ')}`);
  }

  if (obs.inconclusive_reason !== undefined && typeof obs.inconclusive_reason !== 'string') {
    errors.push('observation.inconclusive_reason must be a string');
  }

  if (!isValidRfc3339Timestamp(obs.created_at)) {
    errors.push('observation.created_at must be a valid RFC3339 timestamp');
  }

  // source
  if (assertPlainObject(obs.source, 'observation.source', errors)) {
    checkAllowedKeys(obs.source, new Set(['repo', 'ref', 'commit_sha', 'build_id', 'mode']), 'observation.source', errors);
    assertNonEmptyString(obs.source.repo, 'observation.source.repo', errors);
    assertNonEmptyString(obs.source.ref, 'observation.source.ref', errors);
    assertNonEmptyString(obs.source.build_id, 'observation.source.build_id', errors);
    if (typeof obs.source.commit_sha !== 'string' || !SHA1_HEX_RE.test(obs.source.commit_sha)) {
      errors.push('observation.source.commit_sha must be a 40-char lowercase hex SHA');
    }
    if (obs.source.mode !== 'browser_fake_replay') {
      errors.push('observation.source.mode must equal "browser_fake_replay"');
    }
  }

  // target
  if (assertPlainObject(obs.target, 'observation.target', errors)) {
    checkAllowedKeys(obs.target, new Set(['feature_file', 'related_scenario_ids', 'risk_area', 'goal']), 'observation.target', errors);
    assertNonEmptyString(obs.target.feature_file, 'observation.target.feature_file', errors);
    assertNonEmptyString(obs.target.risk_area, 'observation.target.risk_area', errors);
    assertNonEmptyString(obs.target.goal, 'observation.target.goal', errors);
    if (!Array.isArray(obs.target.related_scenario_ids)) {
      errors.push('observation.target.related_scenario_ids must be an array');
    } else {
      obs.target.related_scenario_ids.forEach((id, idx) => {
        assertNonEmptyString(id, `observation.target.related_scenario_ids[${idx}]`, errors);
      });
    }
  }

  // boundaries
  if (assertPlainObject(obs.boundaries, 'observation.boundaries', errors)) {
    checkAllowedKeys(
      obs.boundaries,
      new Set(['provider_mode', 'disposable_workspace', 'real_accounts_used', 'external_network_blocked', 'time_budget_seconds']),
      'observation.boundaries',
      errors,
    );
    if (obs.boundaries.provider_mode !== 'fake' && obs.boundaries.provider_mode !== 'replay') {
      errors.push('observation.boundaries.provider_mode must be "fake" or "replay"');
    }
    if (obs.boundaries.disposable_workspace !== true) {
      errors.push('observation.boundaries.disposable_workspace must be true');
    }
    if (obs.boundaries.real_accounts_used !== false) {
      errors.push('observation.boundaries.real_accounts_used must be false');
    }
    if (obs.boundaries.external_network_blocked !== true) {
      errors.push('observation.boundaries.external_network_blocked must be true');
    }
    if (!Number.isInteger(obs.boundaries.time_budget_seconds) || obs.boundaries.time_budget_seconds < 1) {
      errors.push('observation.boundaries.time_budget_seconds must be a positive integer');
    }
  }

  // scope_claim
  if (assertPlainObject(obs.scope_claim, 'observation.scope_claim', errors)) {
    checkAllowedKeys(obs.scope_claim, new Set(['claims_bug_free', 'cannot_extrapolate_to_native']), 'observation.scope_claim', errors);
    if (obs.scope_claim.claims_bug_free !== false) {
      errors.push('observation.scope_claim.claims_bug_free must be false (0 candidates cannot claim product bug-freeness)');
    }
    if (obs.scope_claim.cannot_extrapolate_to_native !== true) {
      errors.push('observation.scope_claim.cannot_extrapolate_to_native must be true');
    }
  }

  // repro_steps
  if (!Array.isArray(obs.repro_steps)) {
    errors.push('observation.repro_steps must be an array');
  } else {
    obs.repro_steps.forEach((step, idx) => {
      const label = `observation.repro_steps[${idx}]`;
      if (!assertPlainObject(step, label, errors)) return;
      checkAllowedKeys(step, new Set(['step_index', 'action', 'observed']), label, errors);
      if (step.step_index !== idx + 1) {
        errors.push(`${label}.step_index must equal ${idx + 1}`);
      }
      assertNonEmptyString(step.action, `${label}.action`, errors);
      assertNonEmptyString(step.observed, `${label}.observed`, errors);
    });
  }

  // artifacts
  if (assertPlainObject(obs.artifacts, 'observation.artifacts', errors)) {
    checkAllowedKeys(obs.artifacts, new Set(['screenshots', 'console_logs', 'network_logs']), 'observation.artifacts', errors);
    validateArtifactArray(obs.artifacts.screenshots, 'observation.artifacts.screenshots', errors);
    validateArtifactArray(obs.artifacts.console_logs, 'observation.artifacts.console_logs', errors);
    validateArtifactArray(obs.artifacts.network_logs, 'observation.artifacts.network_logs', errors);
  }

  // triage & semantic invariants
  if (assertPlainObject(obs.triage, 'observation.triage', errors)) {
    checkAllowedKeys(
      obs.triage,
      new Set(['classification', 'authorization_status', 'expected_red_test_authorized', 'candidate_rule_summary', 'notes']),
      'observation.triage',
      errors,
    );
    if (!ALLOWED_CLASSIFICATION.has(obs.triage.classification)) {
      errors.push(`observation.triage.classification must be one of ${Array.from(ALLOWED_CLASSIFICATION).join(', ')}`);
    }
    if (!ALLOWED_AUTH_STATUS.has(obs.triage.authorization_status)) {
      errors.push(`observation.triage.authorization_status must be one of ${Array.from(ALLOWED_AUTH_STATUS).join(', ')}`);
    }
    if (typeof obs.triage.expected_red_test_authorized !== 'boolean') {
      errors.push('observation.triage.expected_red_test_authorized must be a boolean');
    }
    if (obs.triage.candidate_rule_summary !== undefined && typeof obs.triage.candidate_rule_summary !== 'string') {
      errors.push('observation.triage.candidate_rule_summary must be a string');
    }
    if (typeof obs.triage.notes !== 'string') {
      errors.push('observation.triage.notes must be a string');
    }

    if (obs.status === 'inconclusive') {
      assertNonEmptyString(obs.inconclusive_reason, 'observation.inconclusive_reason (required when status is inconclusive)', errors);
      if (obs.triage.classification !== 'infrastructure_inconclusive') {
        errors.push('status="inconclusive" requires triage.classification="infrastructure_inconclusive"');
      }
      if (obs.triage.expected_red_test_authorized !== false) {
        errors.push('setup/infrastructure failure cannot authorize an expected-red test');
      }
    }

    if (obs.status === 'no_candidate_found') {
      if (obs.triage.classification !== 'no_issue_observed') {
        errors.push('status="no_candidate_found" requires triage.classification="no_issue_observed"');
      }
      if (obs.triage.expected_red_test_authorized !== false) {
        errors.push('no_candidate_found cannot authorize an expected-red test');
      }
    }

    if (obs.status === 'candidate_found') {
      if (!Array.isArray(obs.repro_steps) || obs.repro_steps.length === 0) {
        errors.push('status="candidate_found" requires at least 1 repro_step');
      }
      if (obs.triage.classification === 'infrastructure_inconclusive' || obs.triage.classification === 'no_issue_observed') {
        errors.push(`status="candidate_found" cannot use classification ${JSON.stringify(obs.triage.classification)}`);
      }
    }

    if (obs.triage.classification === 'candidate_rule_or_scope_change') {
      assertNonEmptyString(obs.triage.candidate_rule_summary, 'observation.triage.candidate_rule_summary', errors);
    }

    if (obs.triage.expected_red_test_authorized === true) {
      const validExisting =
        obs.triage.classification === 'existing_rule_regression' &&
        obs.triage.authorization_status === 'authorized_bugfix_scope';
      const validCandidate =
        obs.triage.classification === 'candidate_rule_or_scope_change' &&
        obs.triage.authorization_status === 'approved_by_owner';
      if (!validExisting && !validCandidate) {
        errors.push('expected_red_test_authorized=true requires triaged classification with matching scope/owner authorization');
      }
    }
  }

  return errors;
}

function main() {
  const filePath = process.argv[2];
  if (!filePath) {
    console.error('Usage: node .github/scripts/validate-d6a-observation.mjs <observation.json>');
    process.exit(2);
  }
  const parsed = JSON.parse(readFileSync(path.resolve(filePath), 'utf8'));
  const errors = validateObservation(parsed);
  if (errors.length > 0) {
    for (const err of errors) {
      console.error(`ERROR: ${err}`);
    }
    process.exit(1);
  }
  console.log(`D6a observation OK: ${parsed.observation_id} (${parsed.status})`);
}

const isMain = process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url);
if (isMain) {
  main();
}
