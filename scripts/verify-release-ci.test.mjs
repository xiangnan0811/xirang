import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { createHash } from 'node:crypto';
import { appendFileSync, copyFileSync, cpSync, mkdirSync, mkdtempSync, readFileSync, rmSync, symlinkSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { dirname, join } from 'node:path';
import { test } from 'node:test';
import { fileURLToPath } from 'node:url';
import { DEFAULT_CI_WAIT_SECONDS, ReleaseCIRejected, selectReleaseCI, verifyReleaseCI } from './verify-release-ci.mjs';

const repository = 'owner/project';
const sha = 'a'.repeat(40);
const success = { id: 10, run_attempt: 1, head_sha: sha, event: 'push', head_branch: 'main',
  repository: { id: 123, full_name: repository }, head_repository: { id: 123, full_name: repository },
  path: '.github/workflows/ci.yml', status: 'completed', conclusion: 'success',
  run_started_at: '2026-01-01T00:00:00Z' };
const workflowPath = `/repos/${repository}/contents/.github/workflows/ci.yml?ref=${sha}`;
const lockPath = `/repos/${repository}/contents/deploy/build-inputs/lock.json?ref=${sha}`;
const blobFile = (path, content) => ({ type: 'file', path, encoding: 'base64',
  size: Buffer.byteLength(content), sha: createHash('sha1').update(`blob ${Buffer.byteLength(content)}\0`).update(content).digest('hex'),
  content: Buffer.from(content).toString('base64') });
const workflowFile = content => blobFile('.github/workflows/ci.yml', content);
const lockFile = content => blobFile('deploy/build-inputs/lock.json', content);
const runs = workflow_runs => ({ total_count: workflow_runs.length, workflow_runs });
const backendWorkflow = 'jobs:\n  backend-full:\n  backend-race:\n  backend-backupasset:\n  backend:\n';

// These names and steps represent the API's expanded source jobs, independently of the validator.
const baseSteps = {
  'CI Event Classification': ['Checkout', 'Classify CI event', 'Upload CI event record'],
  'Backend Test & Build': ['Checkout', 'Require successful backend jobs', 'Checkout metadata verifier', 'Verify source check'],
  'Frontend Test & Build': ['Checkout', 'Checkout metadata verifier', 'Verify source check', 'Setup Go', 'Setup Node.js', 'Test immutable release CI gate',
    'Test CI event classification', 'Install dependencies', 'Verify lint dependency patches', 'Check npm vulnerabilities',
    'Run frontend check', 'Install Playwright browsers', 'Run backup-asset Playwright matrix',
    'Prepare real-backend smoke build cache', 'Install isolated OpenSSH and sqlite3',
    'Run real-backend Playwright lifecycle', 'Upload browser execution evidence', 'Check frontend bundle budget', 'Check frontend coverage'],
  'Doc Freshness Check': ['Checkout', 'Checkout metadata verifier', 'Verify source check', 'Check doc freshness', 'Self-test doc freshness script',
    'Check migration documentation version', 'Self-test migration documentation checker', 'Self-test documentation structure checker'],
  'PostgreSQL Migration Parity': ['Require successful PostgreSQL shards', 'Checkout', 'Setup Go',
    'Download required PostgreSQL shard evidence', 'Verify required PostgreSQL shards', 'Upload required PostgreSQL evidence'],
  'Migration UTC Safety': ['Checkout', 'Lint migrations for UTC regression patterns', 'Self-test the lint script'],
  'Isolated Cron Backup Roundtrip': ['Checkout', 'Test isolated cron cleanup protocol', 'Run isolated SQLite and PostgreSQL cron roundtrip'],
  'Account Recovery Browser Acceptance': ['Checkout', 'Setup Go', 'Setup Node.js', 'Install dependencies',
    'Verify lint dependency patches', 'Verify Python fixture prerequisite', 'Install Chromium',
    'Run safe account recovery acceptance', 'Upload safe account recovery counts'],
  'Complete Browser Walkthrough': ['Checkout', 'Setup Node.js', 'Install dependencies', 'Verify lint dependency patches',
    'Install Chromium', 'Execute all walkthrough scenarios', 'Compile walkthrough evidence',
    'Execute Docker and history state scenarios', 'Compile Docker and history state evidence', 'Upload walkthrough and state evidence'],
  'Scanner Definitions': ['Checkout', 'Select signed scanner definitions'],
  'PostgreSQL Shard 1': ['Checkout', 'Identify PostgreSQL shard', 'Setup Go', 'Install recovery integration tools',
    'Download modules', 'Test required PostgreSQL runner protocol', 'Run required PostgreSQL inventory',
    'Upload required PostgreSQL shard evidence', 'Run PostgreSQL backup and restore round-trip'],
  'PostgreSQL Shard 2': ['Checkout', 'Identify PostgreSQL shard', 'Setup Go', 'Install recovery integration tools',
    'Download modules', 'Run required PostgreSQL inventory', 'Upload required PostgreSQL shard evidence'],
  'PostgreSQL Shard 3': ['Checkout', 'Identify PostgreSQL shard', 'Setup Go', 'Install recovery integration tools',
    'Download modules', 'Run required PostgreSQL inventory', 'Upload required PostgreSQL shard evidence'],
  'Backend Full Test & Build': ['Checkout', 'Setup Go', 'Install recovery integration tools',
    'Verify local lint toolchain launcher', 'Lint backend', 'Download modules', 'Run backend tests',
    'Check backend coverage', 'Build backend', 'Install govulncheck', 'Check Go vulnerabilities'],
  'Backend Race': ['Checkout', 'Setup Go', 'Install recovery integration tools', 'Download modules',
    'Race concurrency-sensitive backend packages'],
  'Backend Backup Asset': ['Checkout', 'Setup Go', 'Install recovery integration tools', 'Download modules',
    'Backup-asset coverage floor', 'Backup-asset load contract'],
};
for (const arch of ['amd64', 'arm64']) {
  baseSteps[`Docker Build (${arch})`] = ['Checkout', 'Require shared scanner definition input',
    'Test preserved build input policy', 'Verify preserved build input contract', 'Check asset-content Nginx policy',
    'Self-test asset-content Nginx checker', 'Run asset-content Nginx live gateway probe', 'Check Compose configuration',
    'Self-test database backup and restore scripts', 'Self-test predeploy backup state handling', 'Setup Docker Buildx',
    'Build Docker image', 'Inspect local Core image', 'Check cold runtime layer reuse',
    'Smoke test bundled scanner', 'Scan local Core image',
    'Evaluate image security', 'Record image security evidence', 'Confirm strict image security', 'Report upstream pending',
    'Self-test core-only Compose smoke', 'Run core-only Compose smoke'];
  baseSteps[`Asset Worker Runtime Closure (${arch})`] = ['Checkout', 'Verify preserved build input contract',
    'Build native Worker closure image', 'Extract and validate native runtime closure', 'Upload native runtime closure'];
  baseSteps[`Asset Worker Build & Scan (${arch})`] = ['Checkout', 'Setup Go', 'Download amd64 runtime closure',
    'Download arm64 runtime closure', 'Run malicious fixture and sandbox unit tests', 'Check Compose contracts',
    'Self-test core and Worker smoke scripts', 'Build local Worker image',
    'Inspect and smoke native Worker image', 'Build local Core image for Worker profile smoke',
    'Run complete Worker Compose profile smoke', 'Upload Worker profile signing evidence', 'Bind native Worker image',
    'Scan local Worker image',
    'Evaluate image security', 'Record image security evidence', 'Confirm strict image security', 'Report upstream pending'];
}
const currentWorkflow = readFileSync(new URL('../.github/workflows/ci.yml', import.meta.url), 'utf8');
// Historical shape is self-contained: these tests also run in shallow checkouts.
const legacyWorkflow = `jobs:
  backend:
    name: Backend Test & Build
    steps:
      - name: Checkout
      - name: Run backend tests
      - name: Build backend
  frontend:
    name: Frontend Test & Build
    steps:
      - name: Checkout
      - name: Run frontend check
  doc-freshness:
    name: Doc Freshness Check
    steps:
      - name: Checkout
      - name: Check doc freshness
  docker-build:
    name: Docker Build (\${{ matrix.arch }})
    strategy:
      matrix:
        arch: [amd64, arm64]
    steps:
      - name: Checkout
      - name: Build Docker image
`;
// Job and step names from the published pre-Docker workflows; kept local so
// the release verifier tests do not depend on historical Git objects.
const preDockerSteps = {
  'PR Title': ['Checkout', 'Validate pull request title'],
  'Backend Test & Build': ['Checkout', 'Setup Go', 'Lint backend', 'Download modules',
    'Run backend tests', 'Build backend', 'Install govulncheck', 'Check Go vulnerabilities', 'Upload backend coverage'],
  'Frontend Test & Build': ['Checkout', 'Setup Node.js', 'Install dependencies', 'Check npm vulnerabilities',
    'Run frontend check', 'Check frontend bundle budget', 'Upload frontend coverage'],
  'Doc Freshness Check': ['Checkout', 'Check doc freshness', 'Self-test doc freshness script'],
  'Migration UTC Safety': ['Checkout', 'Lint migrations for UTC regression patterns', 'Self-test the lint script'],
};
const preDockerWorkflow = `jobs:
  pr-title:
    name: PR Title
    if: github.event_name == 'pull_request'
    steps:
      - name: Checkout
      - name: Validate pull request title
  backend:
    name: Backend Test & Build
    steps:
      - name: Checkout
      - name: Setup Go
      - name: Lint backend
      - name: Download modules
      - name: Run backend tests
      - name: Build backend
      - name: Install govulncheck
      - name: Check Go vulnerabilities
      - name: Upload backend coverage
        if: always()
        continue-on-error: true
  frontend:
    name: Frontend Test & Build
    steps:
      - name: Checkout
      - name: Setup Node.js
      - name: Install dependencies
      - name: Check npm vulnerabilities
      - name: Run frontend check
      - name: Check frontend bundle budget
      - name: Upload frontend coverage
        if: always()
        continue-on-error: true
  doc-freshness:
    name: Doc Freshness Check
    steps:
      - name: Checkout
      - name: Check doc freshness
      - name: Self-test doc freshness script
  migration-utc-safety:
    name: Migration UTC Safety
    steps:
      - name: Checkout
      - name: Lint migrations for UTC regression patterns
      - name: Self-test the lint script
`;
function preDockerJobs() {
  return Object.entries(preDockerSteps).map(([name, steps], index) => ({
    id: 200 + index, name, run_id: success.id, run_attempt: success.run_attempt, head_sha: sha,
    status: 'completed', conclusion: name === 'PR Title' ? 'skipped' : 'success',
    started_at: '2026-01-01T00:01:00Z', completed_at: '2026-01-01T00:10:00Z',
    steps: name === 'PR Title' ? [] : steps.map(step => ({ name: step, status: 'completed', conclusion: 'success' })),
  }));
}
function attemptJobs(run = success, { legacy = false, gate = true } = {}) {
  const legacyNames = new Set(['Backend Test & Build', 'Frontend Test & Build', 'Doc Freshness Check',
    'Docker Build (amd64)', 'Docker Build (arm64)']);
  const entries = Object.entries(baseSteps).filter(([name]) => !legacy || legacyNames.has(name));
  if (legacy) {
    const legacySteps = {
      'Backend Test & Build': ['Checkout', 'Run backend tests', 'Build backend'],
      'Frontend Test & Build': ['Checkout', 'Run frontend check'],
      'Doc Freshness Check': ['Checkout', 'Check doc freshness'],
      'Docker Build (amd64)': ['Checkout', 'Build Docker image'],
      'Docker Build (arm64)': ['Checkout', 'Build Docker image'],
    };
    for (const entry of entries) entry[1] = legacySteps[entry[0]];
  }
  if (gate) entries.push(['CI Complete', ['Checkout', 'Verify CI completion']]);
  return entries.map(([name, names], index) => ({ id: 100 + index, name, run_id: run.id,
    run_attempt: run.run_attempt, head_sha: sha, status: 'completed', conclusion: 'success',
    started_at: '2026-01-01T00:01:00Z', completed_at: '2026-01-01T00:10:00Z',
    steps: names.map((step, index) => ({ name: step, number: index + 1, status: 'completed',
      started_at: new Date(Date.parse('2026-01-01T00:02:00Z') + index * 2000).toISOString(),
      completed_at: new Date(Date.parse('2026-01-01T00:02:01Z') + index * 2000).toISOString(),
      conclusion: ['Report upstream pending', 'Checkout metadata verifier', 'Verify source check'].includes(step) || (name.endsWith('(arm64)') &&
        ['Build local Core image for Worker profile smoke', 'Run complete Worker Compose profile smoke',
          'Upload Worker profile signing evidence'].includes(step)) ? 'skipped' : 'success' })) }));
}
function releaseRequest(run = success, jobs = attemptJobs(run), workflow = currentWorkflow) {
  return async path => {
    if (path === workflowPath) return workflowFile(workflow);
    if (path === lockPath) return lockFile(JSON.stringify(strictLock));
    if (path === `/repos/${repository}/actions/runs/${run.id}/attempts/${run.run_attempt}/jobs?per_page=100`) {
      return { total_count: jobs.length, jobs };
    }
    const detail = jobs.find(job => path === `/repos/${repository}/actions/jobs/${job.id}`);
    if (detail) return detail;
    if (path.startsWith(`/repos/${repository}/actions/workflows/ci.yml/runs?`)) {
      return { total_count: 1, workflow_runs: [run] };
    }
    assert.fail(`unexpected request ${path}`);
  };
}
function runList(runs) { return { total_count: runs.length, workflow_runs: runs }; }

const policyWorkflow = currentWorkflow.replace('scripts/test-input-lock-security.py', 'scripts/old-input-check.py');
const historicalPolicyWorkflow = policyWorkflow.replace(/\n  ci-complete:\n[\s\S]*$/, '\n');
const integratedWorkflow = currentWorkflow;
const strictLock = JSON.parse(readFileSync(new URL('../deploy/build-inputs/lock.json', import.meta.url), 'utf8'));
// A development-only checkout still needs a positive strict-release fixture.
delete strictLock.development_only;
const integratedRequest = (lock, jobs = policyJobs(), workflow = integratedWorkflow) => {
  const request = releaseRequest(imageRun, jobs, workflow);
  return async path => path === lockPath ? lock : request(path);
};
const imageRun = { ...success, run_started_at: '2026-01-01T00:00:00Z' };
const policyJobs = (run = imageRun) => attemptJobs(run);
const imageIndex = jobs => jobs.findIndex(job => job.name === 'Docker Build (amd64)');
const markPending = job => {
  job.steps.find(step => step.name === 'Confirm strict image security').conclusion = 'skipped';
  job.steps.find(step => step.name === 'Report upstream pending').conclusion = 'success';
};

test('only exact repository main push CI is release evidence', () => {
  const ineligible = [{ ...success, head_sha: 'b'.repeat(40) },
    { ...success, repository: { full_name: 'fork/project' } },
    { ...success, head_repository: { full_name: 'fork/project' } },
    { ...success, event: 'pull_request' }, { ...success, path: '.github/workflows/publish-images.yml' },
    { ...success, head_branch: 'topic' }];
  assert.equal(selectReleaseCI(ineligible, repository, sha), null);
  assert.equal(selectReleaseCI([...ineligible, success], repository, sha).id, 10);
});

test('newest failed or pending main attempt cannot be hidden by older success or PR runs', () => {
  const pr = { ...success, id: 20, event: 'pull_request' };
  for (const conclusion of ['failure', 'cancelled']) {
    assert.throws(() => selectReleaseCI([success, { ...success, id: 11, conclusion }, pr], repository, sha), /release denied/);
    assert.throws(() => selectReleaseCI([success, { ...success, run_attempt: 2, conclusion }, pr], repository, sha), /release denied/);
  }
  assert.equal(selectReleaseCI([success, { ...success, id: 11, status: 'in_progress', conclusion: null }, pr], repository, sha), null);
  assert.throws(() => selectReleaseCI([success, { ...success, id: 11, run_attempt: null }], repository, sha), /release denied/);
  assert.throws(() => selectReleaseCI([success, { ...success, id: 11,
    head_repository: { id: 456, full_name: repository } }], repository, sha), /release denied/);
});

test('complete source attempts validate with and without the completion gate', async () => {
  assert.equal((await verifyReleaseCI({ repository, sha, request: releaseRequest() })).id, success.id);
  const beforeGate = currentWorkflow.replace(/\n  ci-complete:\n[\s\S]*$/, '\n');
  assert.equal((await verifyReleaseCI({ repository, sha, request: releaseRequest(success,
    attemptJobs(success, { gate: false }), beforeGate) })).id, success.id);
  assert.equal((await verifyReleaseCI({ repository, sha, request: releaseRequest(success,
    attemptJobs(success, { legacy: true, gate: false }), legacyWorkflow) })).id, success.id);
});

test('pre-Docker release attempts require every historical job and step', async () => {
  const jobs = preDockerJobs();
  assert.equal((await verifyReleaseCI({ repository, sha,
    request: releaseRequest(success, jobs, preDockerWorkflow) })).id, success.id);

  // The older published layout predates migration lint and several later steps.
  const oldWorkflow = preDockerWorkflow.replace(/  migration-utc-safety:\n[\s\S]*$/, '')
    .replace(/^      - name: (Upload backend coverage|Upload frontend coverage)\n        if: always\(\)\n        continue-on-error: true\n/gm, '')
    .replace(/^      - name: (Lint backend|Install govulncheck|Check Go vulnerabilities|Check npm vulnerabilities|Self-test doc freshness script)\n/gm, '');
  const removedSteps = new Set(['Lint backend', 'Install govulncheck', 'Check Go vulnerabilities',
    'Upload backend coverage', 'Check npm vulnerabilities', 'Upload frontend coverage', 'Self-test doc freshness script']);
  const oldJobs = jobs.filter(job => job.name !== 'Migration UTC Safety')
    .map(job => ({ ...job, steps: job.steps.filter(step => !removedSteps.has(step.name)) }));
  assert.equal((await verifyReleaseCI({ repository, sha,
    request: releaseRequest(success, oldJobs, oldWorkflow) })).id, success.id);

  for (const job of jobs) {
    await assert.rejects(verifyReleaseCI({ repository, sha,
      request: releaseRequest(success, jobs.filter(candidate => candidate.id !== job.id), preDockerWorkflow) }),
    /release denied/, job.name);
  }
  for (const key of ['pr-title', 'backend', 'frontend', 'doc-freshness']) {
    const missing = preDockerWorkflow.replace(new RegExp(`  ${key}:\\n[\\s\\S]*?(?=  [a-z-]+:\\n|$)`), '');
    await assert.rejects(verifyReleaseCI({ repository, sha,
      request: releaseRequest(success, jobs, missing) }), /release denied/, key);
  }
  const failedStep = jobs.map(job => job.name === 'Migration UTC Safety' ? { ...job,
    steps: job.steps.map(step => step.name === 'Lint migrations for UTC regression patterns' ?
      { ...step, conclusion: 'failure' } : step) } : job);
  await assert.rejects(verifyReleaseCI({ repository, sha,
    request: releaseRequest(success, failedStep, preDockerWorkflow) }), /release denied/);

  const missingModernDocker = currentWorkflow.replace(/  docker-build:\n[\s\S]*?(?=  [a-z-]+:\n|$)/, '');
  const modernWithoutDocker = attemptJobs().filter(job => !job.name.startsWith('Docker Build ('));
  await assert.rejects(verifyReleaseCI({ repository, sha,
    request: releaseRequest(success, modernWithoutDocker, missingModernDocker) }), /release denied/);
});

test('historical skipped PR title permits empty steps without weakening executed jobs', async () => {
  const jobs = preDockerJobs();
  const title = jobs.find(job => job.name === 'PR Title');
  assert.deepEqual(title.steps, []);
  let detailsRead = false;
  const request = releaseRequest(success, jobs, preDockerWorkflow);
  assert.equal((await verifyReleaseCI({ repository, sha, request: path => {
    if (path.includes('/actions/jobs/')) detailsRead = true;
    return request(path);
  } })).id, success.id);
  assert.equal(detailsRead, false);
  for (const patch of [{ conclusion: 'success' }, { run_attempt: 2 }, { head_sha: 'b'.repeat(40) }]) {
    await assert.rejects(verifyReleaseCI({ repository, sha, request: releaseRequest(success,
      jobs.map(job => job === title ? { ...job, ...patch } : job), preDockerWorkflow) }), /release denied/);
  }
  await assert.rejects(verifyReleaseCI({ repository, sha, request: releaseRequest(success,
    jobs.map(job => job.name === 'Backend Test & Build' ? { ...job, steps: [] } : job), preDockerWorkflow) }), /release denied/);
});

test('historical empty steps require matching independent job details and unconditional jobs', async () => {
  const jobs = preDockerJobs().map(job => ({ ...job, steps: [],
    // GitHub may report a skipped job's completion one second before its start.
    ...(job.name === 'PR Title' ? { started_at: '2026-01-01T00:01:01Z', completed_at: '2026-01-01T00:01:00Z' } : {}) }));
  let detailsRead = 0;
  const request = releaseRequest(success, jobs, preDockerWorkflow);
  assert.equal((await verifyReleaseCI({ repository, sha, request: path => {
    if (path.includes('/actions/jobs/')) detailsRead++;
    return request(path);
  } })).id, success.id);
  assert.equal(detailsRead, jobs.length);

  const oldWorkflow = preDockerWorkflow.replace(/  migration-utc-safety:\n[\s\S]*$/, '')
    .replace(/^      - name: (Upload backend coverage|Upload frontend coverage)\n        if: always\(\)\n        continue-on-error: true\n/gm, '')
    .replace(/^      - name: (Lint backend|Install govulncheck|Check Go vulnerabilities|Check npm vulnerabilities|Self-test doc freshness script)\n/gm, '');
  assert.equal((await verifyReleaseCI({ repository, sha, request: releaseRequest(success,
    jobs.filter(job => job.name !== 'Migration UTC Safety'), oldWorkflow) })).id, success.id);

  for (const patch of [
    { id: 999 }, { run_id: 999 }, { run_attempt: 2 }, { head_sha: 'b'.repeat(40) },
    { status: 'in_progress' }, { conclusion: 'failure' }, { started_at: '2026-01-01T00:02:00Z' },
    { completed_at: '2026-01-01T00:11:00Z' }, { completed_at: undefined },
    { steps: null }, { steps: [{ name: 'Checkout' }] },
  ]) {
    await assert.rejects(verifyReleaseCI({ repository, sha, request: async path => {
      const response = await request(path);
      return path === `/repos/${repository}/actions/jobs/${jobs[1].id}` ? { ...response, ...patch } : response;
    } }), /release denied/, JSON.stringify(patch));
  }
  await assert.rejects(verifyReleaseCI({ repository, sha, request: path => {
    if (path.includes('/actions/jobs/')) throw new Error('unavailable');
    return request(path);
  } }), /release denied/);
  for (const invalid of [
    jobs.map((job, i) => i === 1 ? { ...job, steps: null } : job),
    jobs.map((job, i) => i === 1 ? { ...job, steps: [{ name: 'Checkout', status: 'completed', conclusion: 'success' }] } : job),
    jobs.map((job, i) => i === 1 ? (({ steps, ...rest }) => rest)(job) : job),
    jobs.map((job, i) => i === 1 ? { ...job, conclusion: 'failure' } : job),
    jobs.map((job, i) => i === 1 ? { ...job, started_at: '2025-01-01T00:00:00Z' } : job),
  ]) {
    await assert.rejects(verifyReleaseCI({ repository, sha,
      request: releaseRequest(success, invalid, preDockerWorkflow) }), /release denied/);
  }
  for (const workflow of [
    preDockerWorkflow.replace('    name: Backend Test & Build\n', '    name: Backend Test & Build\n    if: false\n'),
    preDockerWorkflow.replace('      - name: Run backend tests\n', '      - name: Run backend tests\n        if: false\n'),
    preDockerWorkflow.replace('      - name: Run frontend check\n', '      - name: Run frontend check\n        continue-on-error: true\n'),
    preDockerWorkflow.replace('        if: always()', '        if: false'),
    preDockerWorkflow.replace('        continue-on-error: true', '        continue-on-error: false'),
    preDockerWorkflow.replace("    if: github.event_name == 'pull_request'\n", ''),
    preDockerWorkflow.replace('      - name: Lint migrations for UTC regression patterns\n', ''),
  ]) {
    await assert.rejects(verifyReleaseCI({ repository, sha,
      request: releaseRequest(success, jobs, workflow) }), /release denied/);
  }
  const modernEmpty = attemptJobs().map(job => ({ ...job, steps: [] }));
  await assert.rejects(verifyReleaseCI({ repository, sha,
    request: releaseRequest(success, modernEmpty, currentWorkflow) }), /release denied/);
});

test('all selected attempt jobs and required steps must be successful and match identity', async () => {
  const jobs = attemptJobs();
  const changed = (name, patch) => jobs.map(job => job.name === name ? { ...job, ...patch } : job);
  const invalid = [jobs.slice(1), [...jobs, { ...jobs[0], id: 999 }],
    changed('Frontend Test & Build', { conclusion: 'failure' }),
    changed('PostgreSQL Shard 1', { conclusion: 'skipped' }),
    changed('CI Complete', { conclusion: 'skipped' }),
    changed('CI Complete', { run_id: 11 }), changed('CI Complete', { run_attempt: 2 }),
    changed('CI Complete', { head_sha: 'b'.repeat(40) }),
    changed('CI Complete', { steps: [{ name: 'Checkout', status: 'completed', conclusion: 'success' }] }),
    changed('CI Complete', { steps: [...jobs.find(job => job.name === 'CI Complete').steps,
      { name: 'Verify CI completion', status: 'completed', conclusion: 'success' }] }),
    changed('Backend Full Test & Build', { steps: jobs.find(j => j.name === 'Backend Full Test & Build').steps
      .map(step => step.name === 'Run backend tests' ? { ...step, conclusion: 'skipped' } : step) }),
    changed('CI Complete', { id: 999, started_at: '2025-01-01T00:00:00Z' })];
  for (const candidate of invalid) {
    await assert.rejects(verifyReleaseCI({ repository, sha, request: releaseRequest(success, candidate) }), /release denied/);
  }
});

test('classified source verifier jobs explicitly skip both metadata steps', async () => {
  const jobs = attemptJobs();
  for (const name of ['Backend Test & Build', 'Frontend Test & Build', 'Doc Freshness Check']) {
    for (const stepName of ['Checkout metadata verifier', 'Verify source check']) {
      for (const mode of ['missing', 'success', 'failure', 'in_progress']) {
        const changed = jobs.map(job => job.name !== name ? job : { ...job,
          steps: job.steps.flatMap(step => step.name !== stepName ? [step] : mode === 'missing' ? [] : [{ ...step,
            status: mode === 'in_progress' ? 'in_progress' : 'completed',
            conclusion: mode === 'in_progress' ? null : mode }]) });
        await assert.rejects(verifyReleaseCI({ repository, sha, request: releaseRequest(success, changed) }),
          /release denied/, `${name}: ${stepName}: ${mode}`);
      }
    }
  }
});

test('every source job, including the gate, must be present and successful', async () => {
  const jobs = attemptJobs();
  for (const target of jobs) {
    await assert.rejects(verifyReleaseCI({ repository, sha,
      request: releaseRequest(success, jobs.filter(job => job.id !== target.id)) }), /release denied/, target.name);
    for (const conclusion of ['failure', 'cancelled', 'skipped']) {
      const altered = jobs.map(job => job.id === target.id ? { ...job, conclusion } : job);
      await assert.rejects(verifyReleaseCI({ repository, sha,
        request: releaseRequest(success, altered) }), /release denied/, `${target.name}: ${conclusion}`);
    }
  }
});

test('workflow bytes, blob identity and complete job inventory are authenticated', async () => {
  const base = releaseRequest();
  for (const file of [{ ...workflowFile(currentWorkflow), sha: '0'.repeat(40) },
    { ...workflowFile(currentWorkflow), content: 'invalid!' },
    { ...workflowFile(currentWorkflow), path: '.github/workflows/copy.yml' }]) {
    await assert.rejects(verifyReleaseCI({ repository, sha, request: path => path === workflowPath ? file : base(path) }), /release denied/);
  }
  for (const response of [{ total_count: 101, jobs: attemptJobs() },
    { total_count: 2, jobs: [attemptJobs()[0], attemptJobs()[0]] }]) {
    await assert.rejects(verifyReleaseCI({ repository, sha, request: path => path.includes('/attempts/1/jobs?') ? response : base(path) }), /release denied/);
  }
  let secondPage = false;
  const expanded = Array.from({ length: 101 }, (_, index) => ({ ...attemptJobs()[0], id: 1000 + index }));
  await assert.rejects(verifyReleaseCI({ repository, sha, request: path => {
    if (!path.includes('/attempts/1/jobs?')) return base(path);
    if (path.endsWith('&page=2')) {
      secondPage = true;
      return { total_count: 101, jobs: expanded.slice(100) };
    }
    return { total_count: 101, jobs: expanded.slice(0, 100) };
  } }), /release denied/);
  assert.equal(secondPage, true);
});

test('reread detects a newer attempt or malformed newer run on both gate and legacy paths', async () => {
  for (const legacy of [false, true]) {
    for (const replacement of [{ ...success, run_attempt: 2, status: 'in_progress', conclusion: null },
      { ...success, run_started_at: '2026-01-01T00:00:01Z' },
      { ...success, id: 11, run_attempt: null }]) {
      let lists = 0;
      const base = releaseRequest(success, attemptJobs(success, { legacy, gate: !legacy }), legacy ? legacyWorkflow : currentWorkflow);
      await assert.rejects(verifyReleaseCI({ repository, sha, request: path =>
        path.includes('/actions/workflows/ci.yml/runs?') && ++lists === 2 ? runList([replacement]) : base(path) }), /release denied/);
    }
  }
});

test('run pagination cannot hide a newer failed run or accept incomplete pages', async () => {
  const runs = Array.from({ length: 100 }, (_, index) => ({ ...success, id: 1000 - index, event: 'pull_request' }));
  const base = releaseRequest();
  const paged = async path => {
    if (path.includes('/actions/workflows/ci.yml/runs?')) return path.endsWith('&page=2')
      ? { total_count: 101, workflow_runs: [success] } : { total_count: 101, workflow_runs: runs };
    return base(path);
  };
  assert.equal((await verifyReleaseCI({ repository, sha, request: paged })).id, success.id);
  for (const later of [{ ...success, id: 11, conclusion: 'failure' }, { ...success, id: 11, run_attempt: null }]) {
    await assert.rejects(verifyReleaseCI({ repository, sha, request: async path => {
      if (path.includes('/actions/workflows/ci.yml/runs?')) return path.endsWith('&page=2')
        ? { total_count: 102, workflow_runs: [success, later] } : { total_count: 102, workflow_runs: runs };
      return base(path);
    } }), /release denied/);
  }
  await assert.rejects(verifyReleaseCI({ repository, sha, request: async () => ({ total_count: 101, workflow_runs: [success] }) }), /release denied/);
});

test('pending CI settles within the wait bound and the promotion recheck does not wait', async () => {
  let clock = 0;
  let lists = 0;
  const base = releaseRequest();
  const request = path => path.includes('/actions/workflows/ci.yml/runs?') && ++lists === 1
    ? runList([{ ...success, status: 'in_progress', conclusion: null }]) : base(path);
  assert.equal((await verifyReleaseCI({ repository, sha, request, waitSeconds: 30,
    now: () => clock, sleep: async ms => { clock += ms; } })).id, success.id);
  assert.equal(clock, 15_000);
  for (const waitSeconds of [0, undefined]) {
    await assert.rejects(verifyReleaseCI({ repository, sha, waitSeconds,
      request: async () => runList([{ ...success, status: 'in_progress', conclusion: null }]),
      sleep: async () => { assert.fail('promotion must not wait'); } }), /missing or pending/);
  }
});

test('slow CI can succeed after 71 minutes but missing or pending CI stops at 90 minutes', async () => {
  assert.equal(DEFAULT_CI_WAIT_SECONDS, 5400);
  let clock = 0;
  const base = releaseRequest();
  const request = path => path.includes('/actions/workflows/ci.yml/runs?') && clock < 71 * 60_000
    ? runList([{ ...success, status: 'in_progress', conclusion: null }]) : base(path);
  assert.equal((await verifyReleaseCI({ repository, sha, request, waitSeconds: 5400,
    now: () => clock, sleep: async ms => { clock += ms; } })).id, success.id);
  assert.equal(clock, 71 * 60_000);
  for (const runs of [[], [{ ...success, status: 'in_progress', conclusion: null }]]) {
    clock = 0;
    await assert.rejects(verifyReleaseCI({ repository, sha, waitSeconds: 5400, request: async () => runList(runs),
      now: () => clock, sleep: async ms => { clock += ms; } }), /missing or pending/);
    assert.equal(clock, 90 * 60_000);
  }
});

test('failure and invalid inputs abort immediately', async () => {
  await assert.rejects(verifyReleaseCI({ repository, sha: 'main', request: async () => runList([success]) }), /immutable/);
  await assert.rejects(verifyReleaseCI({ repository, sha, request: async () => ({}) }), /Invalid CI response/);
  await assert.rejects(verifyReleaseCI({ repository, sha, waitSeconds: 5400,
    request: async () => runList([{ ...success, conclusion: 'failure' }]),
    sleep: async () => { assert.fail('failed run must not wait'); } }), /concluded failure/);
  for (const waitSeconds of [-1, NaN, Infinity, DEFAULT_CI_WAIT_SECONDS + 1]) {
    await assert.rejects(verifyReleaseCI({ repository, sha, waitSeconds,
      request: async () => { assert.fail('invalid wait must not query CI'); } }), /Invalid CI wait bound/);
  }
});

// Keep the original release-selection and wait-policy regressions independent.
test('newer metadata runs cannot replace or mask same-SHA main push evidence', () => {
  const metadata = [{ ...success, id: 12, event: 'pull_request' },
    { ...success, id: 13, event: 'pull_request', path: '.github/workflows/pr-metadata.yml' }];
  assert.equal(selectReleaseCI(metadata, repository, sha), null);
  assert.equal(selectReleaseCI([success, ...metadata], repository, sha).id, success.id);
  for (const conclusion of ['failure', 'cancelled']) {
    assert.throws(() => selectReleaseCI([success, { ...success, id: 11, conclusion }, ...metadata], repository, sha), /release denied/);
  }
  assert.equal(selectReleaseCI([success, { ...success, id: 11, status: 'in_progress', conclusion: null },
    ...metadata], repository, sha), null);
});

test('newer failed or unfinished CI cannot be hidden by earlier success', () => {
  assert.throws(() => selectReleaseCI([success, { ...success, id: 11, conclusion: 'failure' }], repository, sha), /release denied/);
  assert.equal(selectReleaseCI([success, { ...success, id: 11, status: 'in_progress', conclusion: null }], repository, sha), null);
  assert.throws(() => selectReleaseCI([{ ...success, conclusion: 'cancelled' }], repository, sha), /release denied/);
});

test('latest main rerun controls release despite earlier success and newer PR runs', () => {
  const pr = { ...success, id: 20, event: 'pull_request' };
  for (const conclusion of ['failure', 'cancelled']) {
    const rerun = { ...success, run_attempt: 2, conclusion };
    for (const runs of [[success, pr, rerun], [rerun, pr, success]]) {
      assert.throws(() => selectReleaseCI(runs, repository, sha), /release denied/);
    }
  }
  assert.equal(selectReleaseCI([success, pr, { ...success, run_attempt: 2,
    status: 'in_progress', conclusion: null }], repository, sha), null);
  assert.equal(selectReleaseCI([success, pr, { ...success, run_attempt: 2 }], repository, sha).run_attempt, 2);
});

test('a pending main rerun settles before release despite older success and newer PR', async () => {
  for (const conclusion of ['success', 'failure', 'cancelled']) {
    let clock = 0;
    const rerun = { ...success, run_attempt: 2 };
    const base = releaseRequest(rerun, attemptJobs(rerun));
    const request = path => path.includes('/actions/workflows/ci.yml/runs?')
      ? runList([{ ...success, id: 9 }, { ...rerun, status: clock ? 'completed' : 'in_progress',
        conclusion: clock ? conclusion : null }, { ...success, id: 20, event: 'pull_request' }]) : base(path);
    const result = verifyReleaseCI({ repository, sha, request, waitSeconds: 30,
      now: () => clock, sleep: async ms => { clock += ms; } });
    if (conclusion === 'success') assert.equal((await result).run_attempt, 2);
    else await assert.rejects(result, /release denied/);
    assert.equal(clock, 15_000);
  }
});

test('pending evidence remains denied until complete and only within the wait bound', async () => {
  let clock = 0;
  let checks = 0;
  const base = releaseRequest();
  const request = path => path.includes('/actions/workflows/ci.yml/runs?') && ++checks === 1
    ? runList([{ ...success, status: 'in_progress', conclusion: null }]) : base(path);
  assert.equal((await verifyReleaseCI({ repository, sha, request, waitSeconds: 30,
    now: () => clock, sleep: async ms => { clock += ms; } })).id, success.id);
  await assert.rejects(verifyReleaseCI({ repository, sha, request: async () => runList([]), waitSeconds: 1,
    now: () => clock, sleep: async ms => { clock += ms; } }), /missing or pending/);
});

test('split backend release evidence must come from the selected complete attempt', async () => {
  const rerun = { ...success, run_attempt: 2 };
  const jobs = attemptJobs(rerun);
  assert.equal((await verifyReleaseCI({ repository, sha, request: releaseRequest(rerun, jobs) })).run_attempt, 2);
  const backend = jobs.find(job => job.name === 'Backend Full Test & Build');
  for (const altered of [jobs.filter(job => job !== backend),
    [...jobs, { ...backend, id: 999 }],
    jobs.map(job => job === backend ? { ...job, run_attempt: 1 } : job),
    jobs.map(job => job === backend ? { ...job, run_id: 11 } : job),
    jobs.map(job => job === backend ? { ...job, head_sha: 'b'.repeat(40) } : job),
    ...['failure', 'cancelled', 'skipped'].map(conclusion =>
      jobs.map(job => job === backend ? { ...job, conclusion } : job)),
    jobs.map(job => job === backend ? { ...job, status: 'in_progress', conclusion: null } : job)]) {
    await assert.rejects(verifyReleaseCI({ repository, sha, request: releaseRequest(rerun, altered) }), /release denied/);
  }
});

test('a newer main attempt cannot replace the verified attempt during release verification', async () => {
  let lists = 0;
  const base = releaseRequest();
  await assert.rejects(verifyReleaseCI({ repository, sha, request: path =>
    path.includes('/actions/workflows/ci.yml/runs?') && ++lists === 2
      ? runList([{ ...success, run_attempt: 2, status: 'in_progress', conclusion: null }]) : base(path) }), /release denied/);
});

test('release refuses incomplete job inventories and invalid backend workflow declarations', async () => {
  const base = releaseRequest();
  const jobs = attemptJobs();
  for (const response of [{ total_count: jobs.length + 1, jobs }, { total_count: 101, jobs },
    { total_count: jobs.length, jobs: jobs.map(job => ({ ...job, id: 100 })) }]) {
    await assert.rejects(verifyReleaseCI({ repository, sha, request: path =>
      path.includes('/attempts/1/jobs?') ? response : base(path) }), /release denied/);
  }
  const invalidWorkflow = currentWorkflow.replace('  backend-race:\n', '  backend-other:\n');
  await assert.rejects(verifyReleaseCI({ repository, sha,
    request: releaseRequest(success, jobs, invalidWorkflow) }), /release denied/);
  await assert.rejects(verifyReleaseCI({ repository, sha,
    request: releaseRequest(success, jobs, 'jobs:\n  backend-full:\n  backend-race:\n') }), /release denied/);
  await assert.rejects(verifyReleaseCI({ repository, sha, request: async path => path === workflowPath
    ? { type: 'file', path: '.github/workflows/ci.yml', encoding: 'base64', content: 'invalid!' }
    : runs([success]) }), /release denied/);
});

test('strict image evidence requires four distinct same-attempt executions', async () => {
  const jobs = policyJobs();
  assert.deepEqual(await verifyReleaseCI({ repository, sha, request: releaseRequest(imageRun, jobs, policyWorkflow) }), imageRun);
  const index = imageIndex(jobs);
  const altered = changes => jobs.map((job, i) => i === index ? { ...job, ...changes } : job);
  const invalid = [
    jobs.slice(0, -1),
    [...jobs, { ...jobs[index], id: 999 }],
    altered({ run_attempt: 2 }),
    altered({ run_id: 11 }),
    altered({ head_sha: 'b'.repeat(40) }),
    altered({ status: 'in_progress', conclusion: null }),
    altered({ conclusion: 'skipped' }),
    altered({ started_at: '2025-12-31T23:59:00Z' }),
    altered({ started_at: null }),
  ];
  for (const candidate of invalid) {
    await assert.rejects(verifyReleaseCI({ repository, sha, request: releaseRequest(imageRun, candidate, policyWorkflow) }), /release denied/);
  }
});

test('strict supersession requires the image and split backend policy', async () => {
  await assert.rejects(verifyReleaseCI({ repository, sha, requireStrictImagePolicy: true,
    request: releaseRequest(success, attemptJobs(success, { legacy: true, gate: false }), legacyWorkflow) }), /Strict image and backend policy is missing/);
  assert.deepEqual(await verifyReleaseCI({ repository, sha, requireStrictImagePolicy: true,
    request: releaseRequest(imageRun, policyJobs(), policyWorkflow) }), imageRun);
});

test('only a conclusive failure or fully verified upstream-pending marker is typed for supersession', async () => {
  assert.throws(() => selectReleaseCI([{ ...success, conclusion: 'failure' }], repository, sha), error =>
    error instanceof ReleaseCIRejected && error.sha === sha && error.reason === 'failure'
      && error.runId === success.id && error.attempt === success.run_attempt);
  assert.throws(() => selectReleaseCI([{ ...success, conclusion: 'cancelled' }], repository, sha), error =>
    !(error instanceof ReleaseCIRejected));
  const jobs = policyJobs();
  markPending(jobs[imageIndex(jobs)]);
  await assert.rejects(verifyReleaseCI({ repository, sha, request: releaseRequest(imageRun, jobs, policyWorkflow) }), error =>
    error instanceof ReleaseCIRejected && error.sha === sha && error.reason === 'upstream_pending');
  const incomplete = jobs.slice(1);
  await assert.rejects(verifyReleaseCI({ repository, sha, request: releaseRequest(imageRun, incomplete, policyWorkflow) }), error =>
    !(error instanceof ReleaseCIRejected));
});

test('each matrix pending marker requires all other source evidence and a stable latest attempt', async () => {
  for (const name of ['Docker Build (amd64)', 'Docker Build (arm64)',
    'Asset Worker Build & Scan (amd64)', 'Asset Worker Build & Scan (arm64)']) {
    const jobs = policyJobs();
    markPending(jobs.find(job => job.name === name));
    const request = releaseRequest(imageRun, jobs, policyWorkflow);
    await assert.rejects(verifyReleaseCI({ repository, sha, request }), error =>
      error instanceof ReleaseCIRejected && error.reason === 'upstream_pending');
    const other = jobs.find(job => job.name !== name && job.name.startsWith('Docker Build ('));
    other.steps.find(step => step.name === 'Evaluate image security').conclusion = 'failure';
    await assert.rejects(verifyReleaseCI({ repository, sha, request }), error =>
      !(error instanceof ReleaseCIRejected));
  }
  const jobs = policyJobs();
  markPending(jobs[imageIndex(jobs)]);
  const request = releaseRequest(imageRun, jobs, policyWorkflow);
  let lists = 0;
  await assert.rejects(verifyReleaseCI({ repository, sha, request: path =>
    path.includes('/actions/workflows/ci.yml/runs?') && ++lists === 2
      ? runs([{ ...imageRun, run_attempt: 2, status: 'in_progress', conclusion: null }]) : request(path) }),
  error => !(error instanceof ReleaseCIRejected) && /attempt changed/.test(error.message));
});

test('strict image security rejects pending, missing, duplicated and copied step evidence', async () => {
  const jobs = policyJobs();
  const index = imageIndex(jobs);
  const steps = jobs[index].steps;
  const altered = changed => jobs.map((job, i) => i === index ? { ...job, steps: changed } : job);
  const patch = (name, changes) => steps.map(step => step.name === name ? { ...step, ...changes } : step);
  const strict = steps.find(step => step.name === 'Confirm strict image security');
  const invalid = [
    steps.filter(step => step.name !== 'Confirm strict image security'),
    [...steps, { ...strict, number: 99 }],
    patch('Confirm strict image security', { conclusion: 'skipped' }),
    patch('Scan local Core image', { conclusion: 'failure' }),
    patch('Evaluate image security', { status: 'in_progress', conclusion: null }),
    patch('Record image security evidence', { number: 1 }),
    patch('Confirm strict image security', { started_at: '2025-12-31T23:59:00Z' }),
    patch('Confirm strict image security', { completed_at: null }),
  ];
  for (const candidate of invalid) {
    await assert.rejects(verifyReleaseCI({ repository, sha, request: releaseRequest(imageRun, altered(candidate), policyWorkflow) }), /release denied/);
  }
});

test('integrated release authenticates a strict v1 or v2 input lock at the frozen SHA', async () => {
  for (const version of [1, 2]) {
    const lock = { ...strictLock, schema_version: version };
    assert.deepEqual(await verifyReleaseCI({ repository, sha,
      request: integratedRequest(lockFile(JSON.stringify(lock))) }), imageRun);
  }
  // Earlier image-policy workflows have no completion gate and retain their original contract.
  const historical = releaseRequest(imageRun, attemptJobs(imageRun, { gate: false }), historicalPolicyWorkflow);
  assert.deepEqual(await verifyReleaseCI({ repository, sha, request: path => {
    assert.notEqual(path, lockPath, 'historical policy must not request a lock');
    return historical(path);
  } }), imageRun);
});

test('completion gate with image policy requires a strict authenticated lock without the script marker', async () => {
  const jobs = policyJobs();
  assert.deepEqual(await verifyReleaseCI({ repository, sha,
    request: integratedRequest(lockFile(JSON.stringify(strictLock)), jobs, policyWorkflow) }), imageRun);
  for (const file of [undefined, { ...lockFile(JSON.stringify(strictLock)), size: 0 },
    lockFile(JSON.stringify({ ...strictLock, development_only: {} }))]) {
    await assert.rejects(verifyReleaseCI({ repository, sha, request: integratedRequest(file, jobs, policyWorkflow) }),
      error => !(error instanceof ReleaseCIRejected) && /build input lock.*release denied/.test(error.message));
  }
  markPending(jobs[imageIndex(jobs)]);
  await assert.rejects(verifyReleaseCI({ repository, sha, request: integratedRequest(
    lockFile(JSON.stringify({ ...strictLock, development_only: {} })), jobs, policyWorkflow) }),
  error => !(error instanceof ReleaseCIRejected) && /development-only build input lock/.test(error.message));
  const standalone = releaseRequest(success, attemptJobs(success, { legacy: true, gate: false }), legacyWorkflow);
  assert.deepEqual(await verifyReleaseCI({ repository, sha, request: path => {
    assert.notEqual(path, lockPath, 'standalone no-policy workflow must not request a lock');
    return standalone(path);
  } }), success);
});

test('integrated release rejects development-only or malformed input locks despite strict jobs', async () => {
  const invalid = [
    ...[{}, null, { 'linux/amd64': { 'core-runtime': { manifest_sha256: 'a'.repeat(64),
      evidence_sha256: 'b'.repeat(64) } } }, { 'linux/arm64': {} },
    { 'linux/amd64': { 'core-runtime': { manifest_sha256: 'a'.repeat(64), evidence_sha256: 'b'.repeat(64) } },
      'linux/arm64': { 'worker-runtime': { manifest_sha256: 'c'.repeat(64), evidence_sha256: 'd'.repeat(64) } } }]
      .map(development_only => ({ ...strictLock, development_only })),
    null, [], {}, { ...strictLock, schema_version: 3 }, { ...strictLock, schema_version: '1' },
    { ...strictLock, registry: 'other' }, { ...strictLock, spec_sha256: '0'.repeat(64) },
    { ...strictLock, bases: {} }, { ...strictLock, profiles: [] },
    { ...strictLock, bases: { ...strictLock.bases, alpine: {} } },
    { ...strictLock, profiles: { ...strictLock.profiles, 'worker-runtime': null } },
    { ...strictLock, profiles: { ...strictLock.profiles, 'worker-runtime': {} } },
  ];
  for (const value of invalid) {
    await assert.rejects(verifyReleaseCI({ repository, sha,
      request: integratedRequest(lockFile(JSON.stringify(value))) }), /build input lock.*release denied/);
  }
  await assert.rejects(verifyReleaseCI({ repository, sha,
    request: integratedRequest(lockFile('{broken')) }), /build input lock.*release denied/);
});

test('integrated release rejects unauthenticated or missing lock blobs', async () => {
  const file = lockFile(JSON.stringify(strictLock));
  for (const altered of [undefined, { ...file, type: 'dir' }, { ...file, path: 'other' },
    { ...file, encoding: 'utf-8' }, { ...file, content: 'invalid!' },
    { ...file, sha: 'b'.repeat(40) }, { ...file, sha: undefined }, { ...file, size: file.size + 1 },
    lockFile(Buffer.from([0xff]))]) {
    await assert.rejects(verifyReleaseCI({ repository, sha, request: integratedRequest(altered) }),
      /build input lock.*release denied/);
  }
});

test('integrated release requires strict job evidence and rechecks the selected attempt', async () => {
  const lock = lockFile(JSON.stringify(strictLock));
  const jobs = policyJobs();
  markPending(jobs[imageIndex(jobs)]);
  await assert.rejects(verifyReleaseCI({ repository, sha, request: integratedRequest(lock, jobs) }), error =>
    error instanceof ReleaseCIRejected && error.reason === 'upstream_pending');
  const pendingLock = lockFile(JSON.stringify({ ...strictLock, development_only: { 'linux/amd64': {} } }));
  await assert.rejects(verifyReleaseCI({ repository, sha, request: integratedRequest(pendingLock, jobs) }), error =>
    !(error instanceof ReleaseCIRejected) && /development-only build input lock/.test(error.message));
  await assert.rejects(verifyReleaseCI({ repository, sha,
    request: integratedRequest(lock, policyJobs(), backendWorkflow + 'scripts/test-input-lock-security.py') }),
  /Strict image and backend policy is missing/);
  const request = integratedRequest(lock);
  let lists = 0;
  await assert.rejects(verifyReleaseCI({ repository, sha, request: async path => {
    if (path.includes('/actions/workflows/ci.yml/runs?') && ++lists === 2) {
      return runs([{ ...imageRun, run_attempt: 2 }]);
    }
    return request(path);
  } }), /attempt changed/);
});

test('partial policy declarations and changed workflow blobs cannot downgrade to legacy', async () => {
  const jobs = policyJobs();
  for (const workflow of [policyWorkflow.replace('Confirm strict image security', 'Removed strict marker'),
    backendWorkflow + 'id: image-policy\n', backendWorkflow + 'trivy-image.json\n',
    policyWorkflow + 'scripts/image-security.py\n']) {
    await assert.rejects(verifyReleaseCI({ repository, sha, request: releaseRequest(imageRun, jobs, workflow) }), /release denied/);
  }
  for (const changes of [{ sha: 'b'.repeat(40) }, { size: 1 }, { sha: undefined }]) {
    const request = releaseRequest(imageRun, jobs, policyWorkflow);
    await assert.rejects(verifyReleaseCI({ repository, sha, request: async path => path === workflowPath
      ? { ...workflowFile(policyWorkflow), ...changes } : request(path) }), /release denied/);
  }
});

test('release rejects incomplete run listings and image attempt changes during verification', async () => {
  const request = releaseRequest(imageRun, policyJobs(), policyWorkflow);
  for (const response of [{ workflow_runs: [imageRun], total_count: 2 },
    { workflow_runs: [imageRun] }, { workflow_runs: [imageRun, imageRun], total_count: 2 }]) {
    await assert.rejects(verifyReleaseCI({ repository, sha, request: async path => path.includes('/actions/workflows/ci.yml/runs?')
      ? response : request(path) }), /release denied/);
  }
  for (const latest of [{ ...imageRun, run_attempt: 2 }, { ...imageRun, conclusion: 'failure' },
    { ...imageRun, run_started_at: '2026-01-01T00:01:00Z' },
    { ...imageRun, status: 'in_progress', conclusion: null }]) {
    let lists = 0;
    await assert.rejects(verifyReleaseCI({ repository, sha, request: async path => {
      if (path.includes('/actions/workflows/ci.yml/runs?') && ++lists === 2) return runs([latest]);
      return request(path);
    } }), /release denied/);
  }
});

test('a movable ref or malformed verification response never authorizes promotion', async () => {
  await assert.rejects(verifyReleaseCI({ repository, sha: 'main', request: async () => runList([success]) }), /immutable/);
  await assert.rejects(verifyReleaseCI({ repository, sha, request: async () => ({}) }), /Invalid CI response/);
});

test('slow complete CI can succeed after 71 minutes', async () => {
  let clock = 0;
  assert.equal(DEFAULT_CI_WAIT_SECONDS, 5400);
  const base = releaseRequest();
  const request = path => path.includes('/actions/workflows/ci.yml/runs?') && clock < 71 * 60_000
    ? runList([{ ...success, status: 'in_progress', conclusion: null }]) : base(path);
  assert.equal((await verifyReleaseCI({ repository, sha, request, waitSeconds: DEFAULT_CI_WAIT_SECONDS,
    now: () => clock, sleep: async ms => { clock += ms; } })).id, success.id);
  assert.equal(clock, 71 * 60_000);
});

test('extended wait denies missing or pending CI at 90 minutes', async () => {
  for (const runs of [[], [{ ...success, status: 'in_progress', conclusion: null }]]) {
    let clock = 0;
    await assert.rejects(verifyReleaseCI({ repository, sha, waitSeconds: 5400, request: async () => runList(runs),
      now: () => clock, sleep: async ms => { clock += ms; } }), /missing or pending/);
    assert.equal(clock, 90 * 60_000);
  }
});

test('failed CI aborts the extended wait immediately', async () => {
  let clock = 0;
  await assert.rejects(verifyReleaseCI({ repository, sha, waitSeconds: DEFAULT_CI_WAIT_SECONDS,
    request: async () => runList([{ ...success, status: clock ? 'completed' : 'in_progress',
      conclusion: clock ? 'failure' : null }]), now: () => clock, sleep: async ms => { clock += ms; } }), /concluded failure/);
  assert.equal(clock, 15_000);
});

test('promotion and the helper default refuse pending CI without sleeping', async () => {
  for (const waitSeconds of [0, undefined]) {
    await assert.rejects(verifyReleaseCI({ repository, sha, waitSeconds,
      request: async () => runList([{ ...success, status: 'in_progress', conclusion: null }]),
      sleep: async () => { assert.fail('verification must not wait'); } }), /missing or pending/);
  }
});

test('invalid wait bounds are rejected before querying CI', async () => {
  for (const waitSeconds of [-1, NaN, Infinity, DEFAULT_CI_WAIT_SECONDS + 1]) {
    await assert.rejects(verifyReleaseCI({ repository, sha, waitSeconds,
      request: async () => { assert.fail('invalid wait must not query CI'); } }), /Invalid CI wait bound/);
  }
});

const sourceRoot = fileURLToPath(new URL('../', import.meta.url));
const workerProjection = 'backend/internal/backupasset/processing/capabilities/production_apk_inputs.json';
const workerPackages = 'backend/internal/backupasset/processing/capabilities/production_apk_packages.json';

function publishScript(name) {
  const workflow = readFileSync(join(sourceRoot, '.github/workflows/publish-images.yml'), 'utf8');
  const marker = `      - name: ${name}\n`;
  assert.equal(workflow.split(marker).length, 2, `expected one ${name} step`);
  const lines = workflow.split(marker)[1].split(/\n      (?:- name:|#)/)[0].split('\n');
  const start = lines.indexOf('        run: |');
  assert.notEqual(start, -1, 'input adoption policy must live in the current workflow');
  return lines.slice(start + 1).map(line => {
    assert.ok(line === '' || line.startsWith('          '), 'unexpected workflow script indentation');
    return line.slice(10);
  }).join('\n');
}

test('build and manifest accept only one complete numeric release version', t => {
  const root = mkdtempSync(join(tmpdir(), 'xirang-build-version-'));
  t.after(() => rmSync(root, { recursive: true, force: true }));
  const steps = readFileSync(join(sourceRoot, '.github/workflows/publish-images.yml'), 'utf8')
    .split('      - name: Resolve release version\n').slice(1);
  assert.equal(steps.length, 2);
  for (const step of steps) {
    const script = step.split('        run: |\n')[1].split(/\n      (?:- name:|#)/)[0];
    for (const tag of ['v0.81.4', 'refs/tags/v0.81.4', '0.81.4\nextra', '0.81.4-beta']) {
      const output = join(root, 'output');
      writeFileSync(output, '');
      const result = spawnSync('bash', ['-c', script], { encoding: 'utf8', env: {
        GITHUB_EVENT_NAME: 'release', RELEASE_TAG: tag, GITHUB_OUTPUT: output,
      } });
      if (tag.endsWith('v0.81.4')) {
        assert.equal(result.status, 0, result.stderr);
        assert.equal(readFileSync(output, 'utf8').trim(), 'version=0.81.4');
      } else {
        assert.equal(result.status, 1);
      }
    }
  }
});

function runVersionSmoke(t, { adopted = true, response, running = true } = {}) {
  const root = mkdtempSync(join(tmpdir(), 'xirang-publish-version-'));
  t.after(() => rmSync(root, { recursive: true, force: true }));
  mkdirSync(join(root, 'deploy/allinone'), { recursive: true });
  writeFileSync(join(root, 'deploy/allinone/Dockerfile'), adopted ? 'ARG XIRANG_BUILD_VERSION=dev\n' : 'FROM scratch\n');
  writeFileSync(join(root, 'docker'), `#!/bin/sh
printf '%s\\n' "$*" >> "$CALLS"
case "$1" in
  pull) exit 0 ;;
  run) echo container-id ;;
  exec) if [ "$RUNNING" = false ]; then exit 1; fi; printf '%s\\n' "$RESPONSE" ;;
  inspect) echo "$RUNNING" ;;
  logs|rm) exit 0 ;;
  *) exit 1 ;;
esac
`, { mode: 0o755 });
  const expected = { code: 200, data: { version: '0.81.4', git_commit: sha, build_time: '2026-12-25T12:00:00Z' } };
  const calls = join(root, 'calls');
  const result = spawnSync('bash', ['-c', publishScript('Verify image version endpoint')], {
    cwd: root, encoding: 'utf8', timeout: 30_000,
    env: { ...process.env, PATH: `${root}:${process.env.PATH}`, CALLS: calls,
      IMAGE_REF: 'example.invalid/image@sha256:123', TARGET_PLATFORM: 'linux/amd64',
      EXPECTED_VERSION: expected.data.version, EXPECTED_COMMIT: sha, EXPECTED_TIME: expected.data.build_time,
      RESPONSE: JSON.stringify(response ?? expected), RUNNING: String(running) },
  });
  assert.ifError(result.error);
  return { ...result, calls: readFileSync(calls, { encoding: 'utf8', flag: 'a+' }) };
}

test('release version smoke accepts matching endpoint metadata and removes its isolated container', t => {
  const result = runVersionSmoke(t);
  assert.equal(result.status, 0, result.stderr);
  assert.match(result.calls, /exec container-id curl .*\/api\/v1\/version/);
  assert.match(result.calls, /rm -fv container-id/);
});

test('release version smoke rejects mismatched endpoint metadata and stopped servers', t => {
  for (const response of [
    { code: 200, data: { version: 'dev', git_commit: sha, build_time: '2026-12-25T12:00:00Z' } },
    { code: 200, data: { version: '0.81.4', git_commit: 'unknown', build_time: '2026-12-25T12:00:00Z' } },
    { code: 200, data: { version: '0.81.4', git_commit: sha, build_time: 'unknown' } },
  ]) {
    const result = runVersionSmoke(t, { response });
    assert.notEqual(result.status, 0);
    assert.match(result.calls, /rm -fv container-id/);
  }
  const stopped = runVersionSmoke(t, { running: false });
  assert.notEqual(stopped.status, 0);
  assert.match(stopped.calls, /logs container-id/);
  assert.match(stopped.calls, /rm -fv container-id/);
});

test('release version smoke retains historical source behavior', t => {
  const result = runVersionSmoke(t, { adopted: false });
  assert.equal(result.status, 0, result.stderr);
  assert.match(result.stdout, /Historical source predates embedded release metadata/);
  assert.equal(result.calls, '');
});

function inputSourceFixture(t, adopted = false) {
  const root = mkdtempSync(join(tmpdir(), 'xirang-publish-inputs-'));
  t.after(() => rmSync(root, { recursive: true, force: true }));
  if (adopted) {
    // Exercise the real verifier and committed lock, without registry/network access.
    for (const relative of ['scripts/build-inputs.py', 'scripts/capture-apk-inputs.sh',
      'scripts/install-apk-inputs.sh', 'scripts/install-bundled-worker-inputs.sh',
      'scripts/normalize-runtime.sh', 'scripts/test-build-inputs.py', 'deploy/build-inputs', workerProjection, workerPackages,
      'deploy/allinone/Dockerfile', 'deploy/worker/Dockerfile']) {
      const target = join(root, relative);
      mkdirSync(dirname(target), { recursive: true });
      cpSync(join(sourceRoot, relative), target, { recursive: true });
    }
    // Maintenance branches propose a new spec before its matching lock exists.
    // Recreate only the adopted fixture from the immutable lock under test.
    const dir = join(root, 'deploy/build-inputs');
    const { schema_version, registry, bases, profiles } = JSON.parse(readFileSync(join(dir, 'lock.json'), 'utf8'));
    writeFileSync(join(dir, 'spec.json'), JSON.stringify({
      schema_version, registry,
      bases: Object.fromEntries(Object.entries(bases).map(([key, base]) => [key, base.source])),
      profiles: Object.fromEntries(Object.entries(profiles).map(([role, { ref, platforms, ...profile }]) => [role, profile])),
    }));
  } else {
    // Exact v0.73.4 Dockerfiles from 6f3de179da6b6aae4671ef2ef4830e7c3b27b526.
    const originalDigests = {
      allinone: 'a2642bbb8600c1c170403ef89c899961ee0347c1463171ec5fd2d403be917bd1',
      worker: 'b7e510dd9019494ad5fda48f8ea1080964119b73148af52ba10964e2debe19f3',
    };
    for (const [role, digest] of Object.entries(originalDigests)) {
      const original = join(sourceRoot, `scripts/testdata/publish-legacy-0.73.4/${role}.Dockerfile`);
      assert.equal(createHash('sha256').update(readFileSync(original)).digest('hex'), digest);
      const target = join(root, `deploy/${role}/Dockerfile`);
      mkdirSync(dirname(target), { recursive: true });
      copyFileSync(original, target);
    }
  }
  return root;
}

function runPublishInputGate(root) {
  const result = spawnSync('bash', ['-c', publishScript('Verify preserved build input contract')], {
    cwd: root, encoding: 'utf8', timeout: 30_000,
  });
  assert.ifError(result.error);
  return result;
}

test('manifest promotion rejects expired or missing scanner evidence before invoking Docker', t => {
  const script = publishScript('Create and push manifest');
  const context = `scanner-definitions=docker-image://docker.io/clamav/clamav@sha256:${'a'.repeat(64)}`;
  const now = Math.floor(Date.now() / 1000);
  for (const [adopted, selected, expiry, allowed] of [
    [true, context, now + 3600, true], [true, context, now - 1, false],
    [true, context, '', false], [true, '', '', false], [false, '', '', true],
  ]) {
    const root = inputSourceFixture(t, adopted);
    const policy = join(root, '.release-policy/scripts');
    mkdirSync(policy, { recursive: true });
    for (const file of ['build-inputs.py', 'select-scanner-definitions.py']) {
      copyFileSync(join(sourceRoot, 'scripts', file), join(policy, file));
    }
    mkdirSync(join(root, 'digests'));
    for (const digit of ['1', '2']) writeFileSync(join(root, 'digests', digit.repeat(64)), '');
    writeFileSync(join(root, 'docker'), '#!/bin/sh\necho "$*" >> calls\n', { mode: 0o755 });
    writeFileSync(join(root, 'calls'), '');
    const result = spawnSync('bash', ['-c', script], { cwd: root, encoding: 'utf8', timeout: 30_000,
      env: { PATH: `${root}:${process.env.PATH}`, TAGS: 'example.invalid/image:v1',
        RUNNER_TEMP: root, GITHUB_OUTPUT: join(root, 'output'), REGISTRY_IMAGE: 'example.invalid/image',
        SCANNER_CONTEXT: selected, SCANNER_EXPIRES_AT: String(expiry) } });
    assert.ifError(result.error);
    const calls = readFileSync(join(root, 'calls'), 'utf8');
    if (allowed) {
      assert.equal(result.status, 0, result.stderr);
      assert.match(calls, /^buildx imagetools create .*@sha256:1{64} .*@sha256:2{64}/);
    } else {
      assert.notEqual(result.status, 0);
      assert.match(result.stderr, /scanner definition selection failed/);
      assert.equal(calls, '');
    }
  }
});

test('real v0.73.4 source may reach the original build path without an input contract', t => {
  const result = runPublishInputGate(inputSourceFixture(t));
  assert.equal(result.status, 0, result.stderr);
  assert.match(result.stdout, /Legacy source predates the preserved build-input contract/);
});

test('legacy source does not need the later Worker Dockerfile', t => {
  const root = inputSourceFixture(t);
  rmSync(join(root, 'deploy/worker/Dockerfile'));
  const result = runPublishInputGate(root);
  assert.equal(result.status, 0, result.stderr);
  assert.match(result.stdout, /Legacy source predates/);
});

test('an unadopted package version cannot be published with the prior lock', t => {
  const root = inputSourceFixture(t, true);
  const path = join(root, 'deploy/build-inputs/spec.json');
  const spec = JSON.parse(readFileSync(path, 'utf8'));
  const roots = spec.profiles['core-runtime'].roots;
  roots[0] = roots[0].replace(/=.*/, '=999.0-r0');
  writeFileSync(path, JSON.stringify(spec));
  const result = runPublishInputGate(root);
  assert.notEqual(result.status, 0);
  assert.match(result.stderr, /input requirements changed without a new verified snapshot/);
});

test('complete adopted source must pass the real input verifier', t => {
  const result = runPublishInputGate(inputSourceFixture(t, true));
  assert.equal(result.status, 0, result.stderr);
  assert.match(result.stdout, /Build input lock, full transaction manifests and consumer identities verified/);
  assert.doesNotMatch(result.stdout, /Legacy source predates/);
});

for (const [name, relative] of [
  ['verifier', 'scripts/build-inputs.py'],
  ['lock', 'deploy/build-inputs/lock.json'],
  ['installer', 'scripts/install-apk-inputs.sh'],
  ['bundled Worker installer', 'scripts/install-bundled-worker-inputs.sh'],
  ['runtime normalizer', 'scripts/normalize-runtime.sh'],
  ['platform manifests', 'deploy/build-inputs/manifests'],
  ['Worker projection', workerProjection],
  ['Worker packages', workerPackages],
]) {
  test(`adopted source with missing ${name} fails closed`, t => {
    const root = inputSourceFixture(t, true);
    rmSync(join(root, relative), { recursive: true, force: true });
    const result = runPublishInputGate(root);
    assert.notEqual(result.status, 0, 'partial adoption was accepted');
    assert.doesNotMatch(result.stdout, /Legacy source predates/);
  });
}

for (const relative of ['scripts/build-inputs.py', 'scripts/capture-apk-inputs.sh',
  'scripts/install-apk-inputs.sh', 'scripts/test-build-inputs.py', workerProjection, workerPackages]) {
  test(`an isolated ${relative} is not classified as legacy`, t => {
    const root = inputSourceFixture(t);
    const target = join(root, relative);
    mkdirSync(dirname(target), { recursive: true });
    writeFileSync(target, 'INVALID_PARTIAL_INPUT_CONTRACT_FOR_TEST_ONLY\n');
    const result = runPublishInputGate(root);
    assert.notEqual(result.status, 0, 'isolated contract file was accepted');
    assert.doesNotMatch(result.stdout, /Legacy source predates/);
  });
}

for (const [name, instruction] of [
  ['input stage', 'FROM scratch AS worker-runtime-inputs'],
  ['input mount', 'RUN --mount=type=bind,source=/inputs,target=/retained true'],
  ['installer call', 'RUN sh /build-inputs/install.sh worker-runtime "$TARGETARCH" --'],
]) {
  test(`a residual Dockerfile ${name} requires the full input contract`, t => {
    const root = inputSourceFixture(t);
    appendFileSync(join(root, 'deploy/worker/Dockerfile'), `\n${instruction}\n`);
    const result = runPublishInputGate(root);
    assert.notEqual(result.status, 0, 'residual Dockerfile input contract was accepted');
    assert.doesNotMatch(result.stdout, /Legacy source predates/);
  });
}

for (const dangling of [false, true]) {
  test(`${dangling ? 'dangling' : 'empty'} input directory cannot bypass input verification`, t => {
    const root = inputSourceFixture(t);
    const target = join(root, 'deploy/build-inputs');
    if (dangling) symlinkSync('missing-input-directory', target);
    else mkdirSync(target);
    const result = runPublishInputGate(root);
    assert.notEqual(result.status, 0, 'partial input directory was classified as legacy');
    assert.doesNotMatch(result.stdout, /Legacy source predates/);
  });
}
