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
  head_repository: { full_name: repository }, path: '.github/workflows/ci.yml', status: 'completed', conclusion: 'success' };

const workflowPath = `/repos/${repository}/contents/.github/workflows/ci.yml?ref=${sha}`;
const lockPath = `/repos/${repository}/contents/deploy/build-inputs/lock.json?ref=${sha}`;
const blobFile = (path, content) => ({ type: 'file', path, encoding: 'base64',
  size: Buffer.byteLength(content), sha: createHash('sha1').update(`blob ${Buffer.byteLength(content)}\0`).update(content).digest('hex'),
  content: Buffer.from(content).toString('base64') });
const workflowFile = content => blobFile('.github/workflows/ci.yml', content);
const lockFile = content => blobFile('deploy/build-inputs/lock.json', content);
const runs = workflow_runs => ({ total_count: workflow_runs.length, workflow_runs });
const legacyRequest = request => async path => path === workflowPath
  ? workflowFile('jobs:\n  backend:\n    name: Backend Test & Build\n') : request(path);
const backendWorkflow = 'jobs:\n  backend-full:\n  backend-race:\n  backend-backupasset:\n  backend:\n';
const backendNames = ['Backend Full Test & Build', 'Backend Race', 'Backend Backup Asset', 'Backend Test & Build'];
const attemptJobs = attempt => backendNames.map((name, index) => ({ id: 100 + index, name, run_id: success.id,
  run_attempt: attempt, head_sha: sha, status: 'completed', conclusion: 'success' }));

function releaseRequest(run, jobs, workflow = backendWorkflow) {
  return async path => {
    if (path === workflowPath) return workflowFile(workflow);
    if (path === `/repos/${repository}/actions/runs/${run.id}/attempts/${run.run_attempt}/jobs?per_page=100`) {
      return { total_count: jobs.length, jobs };
    }
    if (path.startsWith(`/repos/${repository}/actions/workflows/ci.yml/runs?`)) return runs([run]);
    assert.fail(`unexpected request ${path}`);
  };
}

const policyFragment = `
    - run: python3 scripts/image-security.py
    - name: Evaluate image security
      id: image-policy
    - name: Record image security evidence
    - name: Confirm strict image security
    - name: Report upstream pending
`;
const policyWorkflow = backendWorkflow + '\n    - name: Scan local Core image\n' + policyFragment
  + '\n    - name: Scan local Worker image\n' + policyFragment;
const integratedWorkflow = policyWorkflow + '\n    - run: python3 scripts/test-input-lock-security.py\n';
const strictLock = JSON.parse(readFileSync(new URL('../deploy/build-inputs/lock.json', import.meta.url), 'utf8'));
// A development-only checkout still needs a positive strict-release fixture.
delete strictLock.development_only;
const integratedRequest = (lock, jobs = policyJobs(), workflow = integratedWorkflow) => {
  const request = releaseRequest(imageRun, jobs, workflow);
  return async path => path === lockPath ? lock : request(path);
};
const imageRun = { ...success, run_started_at: '2026-01-01T00:00:00Z' };
const imageNames = ['Docker Build (amd64)', 'Docker Build (arm64)',
  'Asset Worker Build & Scan (amd64)', 'Asset Worker Build & Scan (arm64)'];
const imageJobs = (run = imageRun) => imageNames.map((name, index) => ({
  id: 200 + index, name, run_id: run.id, run_attempt: run.run_attempt, head_sha: sha,
  status: 'completed', conclusion: 'success', started_at: '2026-01-01T00:01:00Z', completed_at: '2026-01-01T00:10:00Z',
  steps: [name.startsWith('Docker Build') ? 'Scan local Core image' : 'Scan local Worker image',
    'Evaluate image security', 'Record image security evidence', 'Confirm strict image security', 'Report upstream pending']
    .map((stepName, step) => ({ name: stepName, number: step + 1, status: 'completed',
      conclusion: step === 4 ? 'skipped' : 'success', started_at: `2026-01-01T00:0${step + 2}:00Z`,
      completed_at: `2026-01-01T00:0${step + 3}:00Z` })),
}));
const policyJobs = (run = imageRun) => [...attemptJobs(run.run_attempt), ...imageJobs(run)];

test('only exact repository main push CI is release evidence', () => {
  const ineligible = [
    { ...success, head_sha: 'b'.repeat(40) },
    { ...success, head_repository: { full_name: 'fork/project' } },
    { ...success, event: 'pull_request' },
    { ...success, path: '.github/workflows/publish-images.yml' },
    { ...success, head_branch: 'topic' },
  ];
  assert.equal(selectReleaseCI(ineligible, repository, sha), null);
  assert.equal(selectReleaseCI([...ineligible, success], repository, sha).id, 10);
});

test('newer metadata runs cannot replace or mask same-SHA main push evidence', () => {
  const metadataRuns = [
    { ...success, id: 12, event: 'pull_request' },
    { ...success, id: 13, event: 'pull_request', path: '.github/workflows/pr-metadata.yml' },
  ];
  assert.equal(selectReleaseCI(metadataRuns, repository, sha), null);
  assert.equal(selectReleaseCI([success, ...metadataRuns], repository, sha).id, success.id);
  for (const conclusion of ['failure', 'cancelled']) {
    assert.throws(() => selectReleaseCI([
      success, { ...success, id: 11, conclusion }, ...metadataRuns,
    ], repository, sha), /release denied/);
  }
  assert.equal(selectReleaseCI([
    success, { ...success, id: 11, status: 'in_progress', conclusion: null }, ...metadataRuns,
  ], repository, sha), null);
});

test('newer failed or unfinished CI cannot be hidden by earlier success', () => {
  assert.throws(() => selectReleaseCI([success, { ...success, id: 11, conclusion: 'failure' }], repository, sha), /release denied/);
  assert.equal(selectReleaseCI([success, { ...success, id: 11, status: 'in_progress', conclusion: null }], repository, sha), null);
  assert.throws(() => selectReleaseCI([{ ...success, conclusion: 'cancelled' }], repository, sha), /release denied/);
});

test('latest main rerun controls release despite earlier success and newer PR runs', () => {
  const pr = { ...success, id: 20, run_attempt: 5, event: 'pull_request' };
  for (const conclusion of ['failure', 'cancelled']) {
    const rerun = { ...success, run_attempt: 2, conclusion };
    for (const runs of [[success, pr, rerun], [rerun, pr, success]]) {
      assert.throws(() => selectReleaseCI(runs, repository, sha), /release denied/);
    }
  }
  const pending = { ...success, run_attempt: 2, status: 'in_progress', conclusion: null };
  assert.equal(selectReleaseCI([success, pr, pending], repository, sha), null);
  const passed = { ...success, run_attempt: 2 };
  assert.deepEqual(selectReleaseCI([success, pr, passed], repository, sha), passed);
});

test('a pending main rerun settles before release despite older success and newer PR', async () => {
  for (const conclusion of ['success', 'failure', 'cancelled']) {
    let clock = 0;
    const request = legacyRequest(async () => runs([success,
      { ...success, run_attempt: 2, status: clock ? 'completed' : 'in_progress',
        conclusion: clock ? conclusion : null },
      { ...success, id: 20, event: 'pull_request' }]));
    const verification = verifyReleaseCI({ repository, sha, request, waitSeconds: 30,
      now: () => clock, sleep: async ms => { clock += ms; } });
    if (conclusion === 'success') {
      assert.equal((await verification).run_attempt, 2);
    } else {
      await assert.rejects(verification, /release denied/);
    }
    assert.equal(clock, 15_000);
  }
});

test('pending evidence remains denied until complete and only within the wait bound', async () => {
  let clock = 0;
  let checks = 0;
  const request = legacyRequest(async () => runs([{ ...success, status: ++checks < 2 ? 'in_progress' : 'completed' }]));
  const run = await verifyReleaseCI({ repository, sha, request, waitSeconds: 30, now: () => clock, sleep: async ms => { clock += ms; } });
  assert.equal(run.id, 10);
  await assert.rejects(verifyReleaseCI({ repository, sha, request: async () => runs([]),
    waitSeconds: 1, now: () => clock, sleep: async ms => { clock += ms; } }), /missing or pending/);
});

test('split backend release evidence must come from the selected complete attempt', async () => {
  const rerun = { ...success, run_attempt: 2 };
  assert.equal((await verifyReleaseCI({ repository, sha, request: releaseRequest(rerun, attemptJobs(2)) })).run_attempt, 2);
  const invalid = [
    [],
    attemptJobs(2).slice(1),
    [...attemptJobs(2), { ...attemptJobs(2)[0], id: 200 }],
    attemptJobs(1),
    attemptJobs(2).map((job, index) => index ? job : { ...job, run_id: 11 }),
    attemptJobs(2).map((job, index) => index ? job : { ...job, head_sha: 'b'.repeat(40) }),
    ...['failure', 'cancelled', 'skipped'].map(conclusion => attemptJobs(2).map((job, index) =>
      index ? job : { ...job, conclusion })),
    attemptJobs(2).map((job, index) => index ? job : { ...job, status: 'in_progress', conclusion: null }),
  ];
  for (const jobs of invalid) {
    await assert.rejects(verifyReleaseCI({ repository, sha, request: releaseRequest(rerun, jobs) }), /release denied/);
  }
});

test('a newer main attempt cannot replace the verified attempt during release verification', async () => {
  let lists = 0;
  const request = releaseRequest(success, attemptJobs(1));
  await assert.rejects(verifyReleaseCI({ repository, sha, request: async path => {
    if (path.includes('/actions/workflows/ci.yml/runs?') && ++lists === 2) {
      return runs([{ ...success, run_attempt: 2, status: 'in_progress', conclusion: null }]);
    }
    return request(path);
  } }), /release denied/);
});

test('release refuses incomplete job inventories and invalid backend workflow declarations', async () => {
  const jobs = attemptJobs(1);
  for (const response of [{ total_count: jobs.length + 1, jobs }, { total_count: 101, jobs },
    { total_count: jobs.length, jobs: jobs.map(job => ({ ...job, id: 100 })) }]) {
    const request = releaseRequest(success, jobs);
    await assert.rejects(verifyReleaseCI({ repository, sha, request: async path =>
      path.includes('/attempts/1/jobs?') ? response : request(path) }), /release denied/);
  }
  await assert.rejects(verifyReleaseCI({ repository, sha,
    request: releaseRequest(success, jobs, 'jobs:\n  backend-full:\n  backend-race:\n') }), /release denied/);
  await assert.rejects(verifyReleaseCI({ repository, sha, request: async path => path === workflowPath
    ? { type: 'file', path: '.github/workflows/ci.yml', encoding: 'base64', content: 'invalid!' }
    : runs([success]) }), /release denied/);
});

test('strict image evidence requires four distinct same-attempt executions', async () => {
  const jobs = policyJobs();
  assert.deepEqual(await verifyReleaseCI({ repository, sha, request: releaseRequest(imageRun, jobs, policyWorkflow) }), imageRun);
  const altered = (index, changes) => jobs.map((job, i) => i === index ? { ...job, ...changes } : job);
  const invalid = [
    jobs.slice(0, -1),
    [...jobs, { ...jobs[4], id: 999 }],
    altered(4, { run_attempt: 2 }),
    altered(4, { run_id: 11 }),
    altered(4, { head_sha: 'b'.repeat(40) }),
    altered(4, { status: 'in_progress', conclusion: null }),
    altered(4, { conclusion: 'skipped' }),
    altered(4, { started_at: '2025-12-31T23:59:00Z' }),
    altered(4, { started_at: null }),
  ];
  for (const candidate of invalid) {
    await assert.rejects(verifyReleaseCI({ repository, sha, request: releaseRequest(imageRun, candidate, policyWorkflow) }), /release denied/);
  }
});

test('strict supersession requires the image and split backend policy', async () => {
  await assert.rejects(verifyReleaseCI({ repository, sha, requireStrictImagePolicy: true,
    request: releaseRequest(success, attemptJobs(1)) }), /Strict image and backend policy is missing/);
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
  jobs[4].steps[3].conclusion = 'skipped';
  jobs[4].steps[4].conclusion = 'success';
  await assert.rejects(verifyReleaseCI({ repository, sha, request: releaseRequest(imageRun, jobs, policyWorkflow) }), error =>
    error instanceof ReleaseCIRejected && error.sha === sha && error.reason === 'upstream_pending');
  const incomplete = jobs.slice(1);
  await assert.rejects(verifyReleaseCI({ repository, sha, request: releaseRequest(imageRun, incomplete, policyWorkflow) }), error =>
    !(error instanceof ReleaseCIRejected));
});

test('strict image security rejects pending, missing, duplicated and copied step evidence', async () => {
  const jobs = policyJobs();
  const steps = jobs[4].steps;
  const altered = changed => jobs.map((job, index) => index === 4 ? { ...job, steps: changed } : job);
  const invalid = [
    steps.filter(step => step.name !== 'Confirm strict image security'),
    [...steps, { ...steps[3], number: 6 }],
    steps.map((step, i) => i === 3 ? { ...step, conclusion: 'skipped' } : i === 4 ? { ...step, conclusion: 'success' } : step),
    steps.map((step, i) => i === 0 ? { ...step, conclusion: 'failure' } : step),
    steps.map((step, i) => i === 1 ? { ...step, status: 'in_progress', conclusion: null } : step),
    steps.map((step, i) => i === 2 ? { ...step, number: 1 } : step),
    steps.map((step, i) => i === 3 ? { ...step, started_at: '2025-12-31T23:59:00Z' } : step),
    steps.map((step, i) => i === 3 ? { ...step, completed_at: null } : step),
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
  // Earlier image-policy workflows retain their original contract and never request a lock.
  assert.deepEqual(await verifyReleaseCI({ repository, sha,
    request: releaseRequest(imageRun, policyJobs(), policyWorkflow) }), imageRun);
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
  jobs[4].steps[3].conclusion = 'skipped';
  jobs[4].steps[4].conclusion = 'success';
  await assert.rejects(verifyReleaseCI({ repository, sha, request: integratedRequest(lock, jobs) }), error =>
    error instanceof ReleaseCIRejected && error.reason === 'upstream_pending');
  const pendingLock = lockFile(JSON.stringify({ ...strictLock, development_only: { 'linux/amd64': {} } }));
  await assert.rejects(verifyReleaseCI({ repository, sha, request: integratedRequest(pendingLock, jobs) }),
    /development-only build input lock/);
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
  await assert.rejects(verifyReleaseCI({ repository, sha: 'main', request: async () => ({ workflow_runs: [success] }) }), /immutable/);
  await assert.rejects(verifyReleaseCI({ repository, sha, request: async () => ({}) }), /Invalid CI response/);
});

test('slow complete CI can succeed after 71 minutes', async () => {
  let clock = 0;
  assert.equal(DEFAULT_CI_WAIT_SECONDS, 5400);
  const run = await verifyReleaseCI({ repository, sha, waitSeconds: DEFAULT_CI_WAIT_SECONDS,
    request: legacyRequest(async () => runs([{ ...success, status: clock < 71 * 60_000 ? 'in_progress' : 'completed' }])),
    now: () => clock, sleep: async ms => { clock += ms; } });
  assert.equal(run.id, success.id);
  assert.equal(clock, 71 * 60_000);
});

test('extended wait denies missing or pending CI at 90 minutes', async () => {
  for (const workflow_runs of [[], [{ ...success, status: 'in_progress', conclusion: null }]]) {
    let clock = 0;
    await assert.rejects(verifyReleaseCI({ repository, sha, waitSeconds: 5400,
      request: async () => runs(workflow_runs), now: () => clock,
      sleep: async ms => { clock += ms; } }), /missing or pending/);
    assert.equal(clock, 90 * 60_000);
  }
});

test('failed CI aborts the extended wait immediately', async () => {
  let clock = 0;
  await assert.rejects(verifyReleaseCI({ repository, sha, waitSeconds: DEFAULT_CI_WAIT_SECONDS,
    request: async () => runs([{ ...success, status: clock === 0 ? 'in_progress' : 'completed', conclusion: 'failure' }]),
    now: () => clock, sleep: async ms => { clock += ms; } }), /concluded failure/);
  assert.equal(clock, 15_000);
});

test('promotion and the helper default refuse pending CI without sleeping', async () => {
  for (const waitSeconds of [0, undefined]) {
    await assert.rejects(verifyReleaseCI({ repository, sha, waitSeconds,
      request: async () => runs([{ ...success, status: 'in_progress' }]),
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

function publishInputGate() {
  const workflow = readFileSync(join(sourceRoot, '.github/workflows/publish-images.yml'), 'utf8');
  const marker = '      - name: Verify preserved build input contract\n';
  assert.equal(workflow.split(marker).length, 2, 'publish workflow must have one preserved-input gate');
  const lines = workflow.split(marker)[1].split('\n      - name:')[0].split('\n');
  const start = lines.indexOf('        run: |');
  assert.notEqual(start, -1, 'input adoption policy must live in the current workflow');
  return lines.slice(start + 1).map(line => {
    assert.ok(line === '' || line.startsWith('          '), 'unexpected workflow script indentation');
    return line.slice(10);
  }).join('\n');
}

function inputSourceFixture(t, adopted = false) {
  const root = mkdtempSync(join(tmpdir(), 'xirang-publish-inputs-'));
  t.after(() => rmSync(root, { recursive: true, force: true }));
  if (adopted) {
    // Exercise the real verifier and committed lock, without registry/network access.
    for (const relative of ['scripts/build-inputs.py', 'scripts/capture-apk-inputs.sh',
      'scripts/install-apk-inputs.sh', 'scripts/install-bundled-worker-inputs.sh',
      'scripts/test-build-inputs.py', 'deploy/build-inputs', workerProjection, workerPackages,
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
  const result = spawnSync('bash', ['-c', publishInputGate()], { cwd: root, encoding: 'utf8', timeout: 30_000 });
  assert.ifError(result.error);
  return result;
}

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
