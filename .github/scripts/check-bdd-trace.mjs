#!/usr/bin/env node
import { mkdirSync, readdirSync, readFileSync, statSync, writeFileSync } from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const SCENARIO_ID_RE = /^[A-Za-z][A-Za-z0-9]*(?:-[A-Za-z0-9]+)+$/;
const INACTIVE_TAGS = new Set(['skip', 'wip', 'pending', 'deferred']);
const ANNOTATION_RE = /^\s*\/\/\s*@bdd-scenario:\s*(.+?)\s*$/;
const GO_TEST_DECL_RE = /^func\s+(Test[A-Za-z0-9_]*|Benchmark[A-Za-z0-9_]*|Fuzz[A-Za-z0-9_]*)\s*\(/;
const TS_TEST_DECL_RE = /^(?:it|test|describe)(?:\.(?:each|skip|only|todo))?\s*\(\s*(?:'((?:\\.|[^'\\])+)'|"((?:\\.|[^"\\])+)"|`((?:\\.|[^`\\])+)`)/;
const SKIP_DIRS = new Set(['.git', 'node_modules', 'dist', 'build', 'wailsjs']);

function toPosix(p) {
  return p.split(path.sep).join('/');
}

function cutKeyword(line, prefix) {
  if (!line.startsWith(prefix)) return null;
  return line.slice(prefix.length).trim();
}

function parseScenarioHeader(line) {
  for (const kw of ['Scenario Outline:', 'Scenario:', 'Example:']) {
    if (line.startsWith(kw)) {
      return {
        kind: kw.slice(0, -1),
        title: line.slice(kw.length).trim(),
      };
    }
  }
  return null;
}

export function parseFeatureFile(relPath, content) {
  const normalized = content.replace(/\r\n/g, '\n');
  const lines = normalized.split('\n');
  const file = toPosix(relPath);
  let featureTitle = '';
  let currentRule = '';
  let pendingTags = [];
  const scenarios = [];

  for (let i = 0; i < lines.length; i += 1) {
    const lineNum = i + 1;
    const trimmed = lines[i].trim();

    if (trimmed === '' || trimmed.startsWith('#')) {
      if (trimmed === '') pendingTags = [];
      continue;
    }

    if (trimmed.startsWith('@')) {
      const fields = trimmed.split(/\s+/);
      if (fields.every((f) => f.startsWith('@') && f.length > 1)) {
        for (const f of fields) {
          pendingTags.push(f.slice(1));
        }
        continue;
      }
    }

    const feat = cutKeyword(trimmed, 'Feature:');
    if (feat !== null) {
      featureTitle = feat;
      pendingTags = [];
      continue;
    }

    const rule = cutKeyword(trimmed, 'Rule:');
    if (rule !== null) {
      currentRule = rule;
      pendingTags = [];
      continue;
    }

    if (cutKeyword(trimmed, 'Background:') !== null) {
      pendingTags = [];
      continue;
    }

    const header = parseScenarioHeader(trimmed);
    if (!header) {
      pendingTags = [];
      continue;
    }

    let active = true;
    const idCandidates = [];
    for (const tag of pendingTags) {
      if (INACTIVE_TAGS.has(tag.toLowerCase())) {
        active = false;
        continue;
      }
      if (SCENARIO_ID_RE.test(tag)) {
        idCandidates.push(tag);
      }
    }

    if (active) {
      if (idCandidates.length === 0) {
        throw new Error(`${file}:${lineNum}: active ${header.kind} ${JSON.stringify(header.title)} is missing a stable scenario ID tag (e.g. @DS-E1)`);
      }
      if (idCandidates.length > 1) {
        throw new Error(`${file}:${lineNum}: ${header.kind} ${JSON.stringify(header.title)} declares multiple scenario ID tags ${JSON.stringify(idCandidates)}`);
      }
    }

    scenarios.push({
      id: idCandidates.length === 1 ? idCandidates[0] : '',
      title: header.title,
      kind: header.kind,
      rule: currentRule || undefined,
      feature_title: featureTitle,
      file,
      line: lineNum,
      tags: [...pendingTags],
      active,
    });
    pendingTags = [];
  }

  return { file, title: featureTitle, scenarios };
}

export function loadFeatures(repoRoot) {
  const featuresDir = path.join(repoRoot, 'docs', 'architecture', 'features');
  const names = readdirSync(featuresDir)
    .filter((n) => !statSync(path.join(featuresDir, n)).isDirectory() && n.endsWith('.feature'))
    .sort();
  if (names.length === 0) {
    throw new Error(`no .feature files found in ${featuresDir}`);
  }

  const seenIDs = new Map();
  const features = [];
  for (const name of names) {
    const absPath = path.join(featuresDir, name);
    const relPath = toPosix(path.join('docs', 'architecture', 'features', name));
    const ff = parseFeatureFile(relPath, readFileSync(absPath, 'utf8'));
    for (const sc of ff.scenarios) {
      if (!sc.id) continue;
      if (seenIDs.has(sc.id)) {
        throw new Error(`duplicate scenario ID ${JSON.stringify(sc.id)} at ${sc.file}:${sc.line} (already defined at ${seenIDs.get(sc.id)})`);
      }
      seenIDs.set(sc.id, `${sc.file}:${sc.line}`);
    }
    features.push(ff);
  }
  return features;
}

function isSupportedTestFile(rel) {
  if (rel.endsWith('_test.go')) return true;
  if (rel.startsWith('frontend/src/') && rel.endsWith('.test.ts')) return true;
  if (rel.startsWith('frontend/e2e/') && rel.endsWith('.spec.ts')) return true;
  return false;
}

function classifyLayer(rel) {
  if (rel.startsWith('frontend/e2e/')) return 'frontend-e2e';
  if (rel.startsWith('frontend/src/')) return 'frontend-unit';
  if (rel.startsWith('internal/') || rel.startsWith('cmd/')) return 'go-internal';
  return 'go-app';
}

function collectTestFiles(repoRoot) {
  const out = [];
  function walk(dir) {
    const entries = readdirSync(dir, { withFileTypes: true });
    for (const entry of entries) {
      const full = path.join(dir, entry.name);
      if (entry.isDirectory()) {
        if (!SKIP_DIRS.has(entry.name)) walk(full);
        continue;
      }
      const rel = toPosix(path.relative(repoRoot, full));
      if (isSupportedTestFile(rel)) out.push(rel);
    }
  }
  walk(repoRoot);
  out.sort();
  return out;
}

function matchTestDeclaration(relPath, trimmedLine) {
  if (relPath.endsWith('.go')) {
    const m = GO_TEST_DECL_RE.exec(trimmedLine);
    return m ? m[1] : null;
  }
  const m = TS_TEST_DECL_RE.exec(trimmedLine);
  return m ? (m[1] || m[2] || m[3] || null) : null;
}

function parseInlineAnnotations(relPath, content) {
  const lines = content.replace(/\r\n/g, '\n').split('\n');
  const layer = classifyLayer(relPath);
  const mappings = [];
  let pendingIDs = [];
  let pendingLine = 0;

  for (let i = 0; i < lines.length; i += 1) {
    const lineNum = i + 1;
    const m = ANNOTATION_RE.exec(lines[i]);
    if (m) {
      const ids = m[1]
        .replace(/,/g, ' ')
        .split(/\s+/)
        .map((s) => s.replace(/^@/, '').trim())
        .filter(Boolean);
      if (ids.length === 0) {
        throw new Error(`${relPath}:${lineNum}: empty @bdd-scenario annotation`);
      }
      if (pendingLine === 0) pendingLine = lineNum;
      pendingIDs.push(...ids);
      continue;
    }

    if (pendingIDs.length === 0) continue;
    const trimmed = lines[i].trim();
    if (trimmed === '' || trimmed.startsWith('//')) continue;

    const testName = matchTestDeclaration(relPath, trimmed);
    if (!testName) {
      throw new Error(`${relPath}:${pendingLine}: @bdd-scenario annotation (${pendingIDs.join(', ')}) must immediately precede a test declaration, found ${JSON.stringify(trimmed)}`);
    }

    for (const id of pendingIDs) {
      mappings.push({
        scenario_id: id,
        file: relPath,
        line: lineNum,
        test_name: testName,
        layer,
        source: 'inline',
      });
    }
    pendingIDs = [];
    pendingLine = 0;
  }

  if (pendingIDs.length > 0) {
    throw new Error(`${relPath}:${pendingLine}: dangling @bdd-scenario annotation at end of file (${pendingIDs.join(', ')})`);
  }

  return mappings;
}

function loadVerifiedBindings(repoRoot) {
  const regPath = path.join(repoRoot, 'docs', 'architecture', 'features', 'bdd-bindings.json');
  let raw;
  try {
    raw = readFileSync(regPath, 'utf8');
  } catch (e) {
    if (e && e.code === 'ENOENT') return [];
    throw e;
  }

  const reg = JSON.parse(raw);
  if (reg.schema_version !== 1) {
    throw new Error(`bdd-bindings.json: unsupported schema_version ${reg.schema_version}`);
  }
  const cache = new Map();
  const mappings = [];
  for (let idx = 0; idx < (reg.bindings || []).length; idx += 1) {
    const entry = reg.bindings[idx];
    if (!entry.scenario_id || !entry.file || !entry.test_name) {
      throw new Error(`bdd-bindings.json: entry ${idx} has empty field`);
    }
    const cleanRel = toPosix(path.posix.normalize(entry.file));
    if (cleanRel.startsWith('../') || path.isAbsolute(cleanRel) || !isSupportedTestFile(cleanRel)) {
      throw new Error(`bdd-bindings.json: entry ${idx} invalid test file ${JSON.stringify(entry.file)}`);
    }
    let lines = cache.get(cleanRel);
    if (!lines) {
      const abs = path.join(repoRoot, ...cleanRel.split('/'));
      lines = readFileSync(abs, 'utf8').replace(/\r\n/g, '\n').split('\n');
      cache.set(cleanRel, lines);
    }
    let matchedLine = 0;
    for (let i = 0; i < lines.length; i += 1) {
      const name = matchTestDeclaration(cleanRel, lines[i].trim());
      if (name === entry.test_name) {
        matchedLine = i + 1;
        break;
      }
    }
    if (matchedLine === 0) {
      throw new Error(`bdd-bindings.json: entry ${idx} test ${JSON.stringify(entry.test_name)} not found in ${cleanRel}`);
    }
    mappings.push({
      scenario_id: entry.scenario_id,
      file: cleanRel,
      line: matchedLine,
      test_name: entry.test_name,
      layer: classifyLayer(cleanRel),
      source: 'binding-registry',
    });
  }
  return mappings;
}

function compareMappings(a, b) {
  if (a.scenario_id !== b.scenario_id) return a.scenario_id < b.scenario_id ? -1 : 1;
  if (a.file !== b.file) return a.file < b.file ? -1 : 1;
  if (a.line !== b.line) return a.line - b.line;
  if (a.test_name !== b.test_name) return a.test_name < b.test_name ? -1 : 1;
  return 0;
}

export function scanTests(repoRoot) {
  const testFiles = collectTestFiles(repoRoot);
  const all = [];
  for (const rel of testFiles) {
    const abs = path.join(repoRoot, ...rel.split('/'));
    all.push(...parseInlineAnnotations(rel, readFileSync(abs, 'utf8')));
  }
  all.push(...loadVerifiedBindings(repoRoot));

  const seen = new Set();
  const deduped = [];
  for (const m of all) {
    const key = `${m.scenario_id}\0${m.file}\0${m.line}\0${m.test_name}`;
    if (seen.has(key)) continue;
    seen.add(key);
    deduped.push(m);
  }
  deduped.sort(compareMappings);
  return deduped;
}

export function verifyBddTraceability(repoRoot) {
  const features = loadFeatures(repoRoot);
  const mappings = scanTests(repoRoot);

  const knownIDs = new Map();
  for (const ff of features) {
    for (const sc of ff.scenarios) {
      if (sc.id) knownIDs.set(sc.id, sc);
    }
  }

  const byID = new Map();
  const unknownErrors = [];
  for (const m of mappings) {
    if (!knownIDs.has(m.scenario_id)) {
      unknownErrors.push(`${m.file}:${m.line} (${m.test_name}) references unknown scenario ID ${JSON.stringify(m.scenario_id)}`);
      continue;
    }
    if (!byID.has(m.scenario_id)) byID.set(m.scenario_id, []);
    byID.get(m.scenario_id).push(m);
  }
  if (unknownErrors.length > 0) {
    unknownErrors.sort();
    throw new Error(`unknown scenario IDs in test metadata:\n  - ${unknownErrors.join('\n  - ')}`);
  }

  const report = {
    total_features: features.length,
    total_scenarios: 0,
    active_scenarios: 0,
    covered_scenarios: 0,
    uncovered_scenarios: [],
    total_test_mappings: mappings.length,
    features: [],
  };

  for (const ff of features) {
    const ft = {
      file: ff.file,
      title: ff.title,
      total_scenarios: ff.scenarios.length,
      active_scenarios: 0,
      covered_scenarios: 0,
      scenarios: [],
    };
    for (const sc of ff.scenarios) {
      report.total_scenarios += 1;
      const tests = [...(byID.get(sc.id) || [])].sort(compareMappings);
      const covered = tests.length > 0;
      if (sc.active) {
        report.active_scenarios += 1;
        ft.active_scenarios += 1;
        if (covered) {
          report.covered_scenarios += 1;
          ft.covered_scenarios += 1;
        } else {
          report.uncovered_scenarios.push(`${sc.id} (${sc.file}:${sc.line})`);
        }
      }
      ft.scenarios.push({ scenario: sc, tests, covered });
    }
    report.features.push(ft);
  }

  if (report.uncovered_scenarios.length > 0) {
    throw new Error(`active scenarios without mapped tests (${report.uncovered_scenarios.length}): ${report.uncovered_scenarios.join(', ')}`);
  }

  return report;
}

export function formatMarkdownReport(report) {
  const escapePipe = (s) => String(s).replace(/\|/g, '\\|');
  const lines = [
    '# BDD Acceptance Traceability Report',
    '',
    `- Features: ${report.total_features}`,
    `- Scenarios: ${report.total_scenarios} total (${report.active_scenarios} active, ${report.covered_scenarios} covered, ${report.uncovered_scenarios.length} uncovered)`,
    `- Test Mappings: ${report.total_test_mappings} (many-to-many)`,
    '',
  ];

  for (const ft of report.features) {
    lines.push(`## ${ft.file} — ${ft.title} (${ft.covered_scenarios}/${ft.active_scenarios} active covered)`, '');
    lines.push('| Scenario ID | Active | Scenario | Mapped Tests |');
    lines.push('|---|---|---|---|');
    for (const st of ft.scenarios) {
      const activeStr = st.scenario.active ? 'yes' : 'no';
      const mapped = st.tests.length > 0
        ? st.tests.map((tm) => `\`${tm.file}:${tm.line}\` (${tm.layer}, \`${escapePipe(tm.test_name)}\`)`).join('<br>')
        : '_NONE_';
      lines.push(`| \`${escapePipe(st.scenario.id)}\` | ${activeStr} | ${escapePipe(st.scenario.title)} | ${mapped} |`);
    }
    lines.push('');
  }
  return lines.join('\n');
}

export function formatJsonReport(report) {
  return `${JSON.stringify(report, null, 2)}\n`;
}

function main() {
  const args = process.argv.slice(2);
  let repoRoot = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..', '..');
  let format = 'summary';
  let outPath = '';

  for (let i = 0; i < args.length; i += 1) {
    if (args[i] === '--root' && args[i + 1]) {
      repoRoot = path.resolve(args[++i]);
    } else if (args[i] === '--json') {
      format = 'json';
    } else if (args[i] === '--markdown') {
      format = 'markdown';
    } else if (args[i] === '--out' && args[i + 1]) {
      outPath = path.resolve(args[++i]);
    }
  }

  const report = verifyBddTraceability(repoRoot);
  const rendered = format === 'json'
    ? formatJsonReport(report)
    : format === 'markdown'
      ? formatMarkdownReport(report)
      : `BDD traceability OK: ${report.total_features} features, ${report.covered_scenarios}/${report.active_scenarios} active scenarios covered, ${report.total_test_mappings} test mappings.\n`;

  if (outPath) {
    mkdirSync(path.dirname(outPath), { recursive: true });
    writeFileSync(outPath, rendered, 'utf8');
  }
  process.stdout.write(rendered);
}

const isMain = process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url);
if (isMain) {
  main();
}
