#!/usr/bin/env node
import assert from 'node:assert/strict';
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import {
  formatJsonReport,
  formatMarkdownReport,
  parseFeatureFile,
  verifyBddTraceability,
} from './check-bdd-trace.mjs';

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

function withTempRepo(fn) {
  const dir = mkdtempSync(path.join(os.tmpdir(), 'bddtrace-selftest-'));
  try {
    fn((rel, content) => {
      const abs = path.join(dir, ...rel.split('/'));
      mkdirSync(path.dirname(abs), { recursive: true });
      writeFileSync(abs, content, 'utf8');
    }, dir);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
}

const TAG_PREFIX = '// ' + '@bdd-scenario: ';

check('parseFeatureFile supports Rule/Example/Scenario Outline and @skip', () => {
  const ff = parseFeatureFile('docs/architecture/features/demo.feature', [
    'Feature: Demo',
    '  Rule: R1',
    '    @DEM-01',
    '    Example: E1',
    '      Given a',
    '    @skip',
    '    Scenario: Skipped',
    '      Given b',
  ].join('\n'));
  assert.equal(ff.scenarios.length, 2);
  assert.equal(ff.scenarios[0].id, 'DEM-01');
  assert.equal(ff.scenarios[0].active, true);
  assert.equal(ff.scenarios[1].active, false);
});

check('rejects active scenario missing ID', () => {
  assert.throws(
    () => parseFeatureFile('docs/architecture/features/bad.feature', 'Feature: Bad\n  Scenario: NoTag\n    Given x\n'),
    /missing a stable scenario ID tag/,
  );
});

check('rejects duplicate scenario IDs across feature files', () => {
  withTempRepo((write, dir) => {
    write('docs/architecture/features/a.feature', 'Feature: A\n  @DUP-01\n  Scenario: One\n    Given x\n');
    write('docs/architecture/features/b.feature', 'Feature: B\n  @DUP-01\n  Scenario: Two\n    Given y\n');
    write('a_test.go', `package main\n${TAG_PREFIX}DUP-01\nfunc TestOne(t *testing.T) {}\n`);
    assert.throws(() => verifyBddTraceability(dir), /duplicate scenario ID/);
  });
});

check('rejects unknown scenario ID in test metadata', () => {
  withTempRepo((write, dir) => {
    write('docs/architecture/features/a.feature', 'Feature: A\n  @A-01\n  Scenario: One\n    Given x\n');
    write('a_test.go', `package main\n${TAG_PREFIX}A-01, NOPE-99\nfunc TestOne(t *testing.T) {}\n`);
    assert.throws(() => verifyBddTraceability(dir), /NOPE-99/);
  });
});

check('rejects active scenario with zero mapped tests', () => {
  withTempRepo((write, dir) => {
    write('docs/architecture/features/a.feature', 'Feature: A\n  @A-01\n  Scenario: One\n    Given x\n  @A-02\n  Scenario: Two\n    Given y\n');
    write('a_test.go', `package main\n${TAG_PREFIX}A-01\nfunc TestOne(t *testing.T) {}\n`);
    assert.throws(() => verifyBddTraceability(dir), /A-02/);
  });
});

check('supports many-to-many mappings and deterministic Markdown/JSON reports', () => {
  withTempRepo((write, dir) => {
    write('docs/architecture/features/a.feature', 'Feature: Alpha\n  @ALP-01\n  Scenario: S1\n    Given x\n  @ALP-02\n  Scenario: S2\n    Given y\n');
    write('alpha_test.go', `package main\n${TAG_PREFIX}ALP-01, ALP-02\nfunc TestBoth(t *testing.T) {}\n`);
    write('frontend/src/alpha.test.ts', `${TAG_PREFIX}ALP-01\nit('ui check', () => {})\n`);
    write('frontend/e2e/alpha.spec.ts', `${TAG_PREFIX}ALP-02\ntest('e2e check', async () => {})\n`);
    const rep = verifyBddTraceability(dir);
    assert.equal(rep.active_scenarios, 2);
    assert.equal(rep.covered_scenarios, 2);
    assert.equal(rep.total_test_mappings, 4);
    const md1 = formatMarkdownReport(rep);
    const md2 = formatMarkdownReport(rep);
    assert.equal(md1, md2);
    assert.match(md1, /TestBoth/);
    const json = JSON.parse(formatJsonReport(rep));
    assert.equal(json.covered_scenarios, 2);
  });
});

check('handles mixed quotes and escaped quotes in TS test declarations', () => {
  withTempRepo((write, dir) => {
    write('docs/architecture/features/q.feature', [
      'Feature: Quotes',
      '  @Q-01',
      '  Scenario: Mixed quotes',
      '    Given x',
      '  @Q-02',
      '  Scenario: Escaped quotes',
      '    Given y',
    ].join('\n'));
    write('frontend/src/quotes.test.ts', [
      `${TAG_PREFIX}Q-01`,
      `it('required && !confirmed：role="alert"、\`code\`', () => {})`,
      `${TAG_PREFIX}Q-01`,
      `test("it's ok", () => {})`,
      `${TAG_PREFIX}Q-01`,
      'describe(`mixed \'single\' and "double"`, () => {})',
      `${TAG_PREFIX}Q-02`,
      `it('can\\'t fail', () => {})`,
      `${TAG_PREFIX}Q-02`,
      `test("say \\"hi\\"", () => {})`,
      `${TAG_PREFIX}Q-02`,
      'it(`tick \\`inside\\``, () => {})',
      `${TAG_PREFIX}Q-02`,
      `it('trailing\\\\', () => {})`,
    ].join('\n'));
    const rep = verifyBddTraceability(dir);
    const byLine = new Map(
      rep.features[0].scenarios.flatMap((s) => s.tests).map((t) => [t.line, t.test_name]),
    );
    assert.equal(byLine.get(2), 'required && !confirmed：role="alert"、`code`');
    assert.equal(byLine.get(4), "it's ok");
    assert.equal(byLine.get(6), `mixed 'single' and "double"`);
    assert.equal(byLine.get(8), `can\\'t fail`);
    assert.equal(byLine.get(10), `say \\"hi\\"`);
    assert.equal(byLine.get(12), 'tick \\`inside\\`');
    assert.equal(byLine.get(14), 'trailing\\\\');
  });
});

check('verifies live repository traceability (all 8 features, 100% active scenarios covered)', () => {
  const rep = verifyBddTraceability(REPO_ROOT);
  assert.ok(rep.total_features >= 8, `expected >= 8 features, got ${rep.total_features}`);
  assert.ok(rep.active_scenarios > 0);
  assert.equal(rep.covered_scenarios, rep.active_scenarios);
  assert.equal(rep.uncovered_scenarios.length, 0);
});

console.log(`\n${passed} passed, ${failed} failed`);
if (failed > 0) process.exitCode = 1;
