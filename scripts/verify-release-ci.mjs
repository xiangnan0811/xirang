import { spawnSync } from 'node:child_process';
import { createHash } from 'node:crypto';
import { appendFileSync } from 'node:fs';
import { fileURLToPath, pathToFileURL } from 'node:url';
import { setTimeout as delay } from 'node:timers/promises';

export const DEFAULT_CI_WAIT_SECONDS = 5400;

export class ReleaseCIRejected extends Error {
  constructor(sha, run, reason) {
    super(`CI run ${run.id} for ${sha} concluded ${reason}; release denied`);
    this.sha = sha;
    this.runId = run.id;
    this.attempt = run.run_attempt;
    this.reason = reason;
  }
}

const validator = fileURLToPath(new URL('./ci_attempt.py', import.meta.url));
const positiveInteger = value => Number.isSafeInteger(value) && value > 0;

async function listAll(request, path, key) {
  let total;
  const items = [];
  const ids = new Set();
  for (let page = 1; ; page++) {
    const response = await request(`${path}${page === 1 ? '' : `&page=${page}`}`);
    if (!Array.isArray(response?.[key]) || !Number.isSafeInteger(response.total_count)
        || response.total_count < 0 || (total !== undefined && response.total_count !== total)) {
      throw new Error('Invalid CI response; release denied');
    }
    total = response.total_count;
    const batch = response[key];
    if (batch.length !== Math.min(100, total - items.length)) {
      throw new Error('Incomplete CI inventory; release denied');
    }
    for (const item of batch) {
      if (!item || !positiveInteger(item.id) || ids.has(item.id)) {
        throw new Error('Invalid or duplicate CI identity; release denied');
      }
      ids.add(item.id);
      items.push(item);
    }
    if (items.length === total) return items;
  }
}

function runsPath(repository, sha) {
  return `/repos/${repository}/actions/workflows/ci.yml/runs?head_sha=${sha}&event=push&branch=main&per_page=100`;
}

const BACKEND_JOBS = ['Backend Full Test & Build', 'Backend Race', 'Backend Backup Asset', 'Backend Test & Build'];
const IMAGE_JOBS = ['Docker Build (amd64)', 'Docker Build (arm64)',
  'Asset Worker Build & Scan (amd64)', 'Asset Worker Build & Scan (arm64)'];
const IMAGE_POLICY_NAMES = ['Evaluate image security', 'Record image security evidence',
  'Confirm strict image security', 'Report upstream pending'];

function verifyImageJob(job, run, sha) {
  if (job.run_id !== run.id || job.run_attempt !== run.run_attempt || job.head_sha !== sha
      || job.status !== 'completed' || job.conclusion !== 'success') {
    throw new Error(`Image job ${job.name} unsuccessful or mismatched; release denied`);
  }
  const runStart = Date.parse(run.run_started_at);
  const jobStart = Date.parse(job.started_at);
  const jobEnd = Date.parse(job.completed_at);
  if (![runStart, jobStart, jobEnd].every(Number.isFinite) || jobStart < runStart || jobEnd < jobStart
      || !Array.isArray(job.steps)) {
    throw new Error(`Image job ${job.name} has invalid execution evidence; release denied`);
  }
  const scan = job.name.startsWith('Docker Build') ? 'Scan local Core image' : 'Scan local Worker image';
  const names = [scan, ...IMAGE_POLICY_NAMES];
  const steps = names.map(name => job.steps.filter(step => step?.name === name));
  if (steps.some(matches => matches.length !== 1)) {
    throw new Error(`Image job ${job.name} has incomplete or duplicate security steps; release denied`);
  }
  const [scanned, evaluated, recorded, strict, pending] = steps.map(matches => matches[0]);
  const base = [scanned, evaluated, recorded];
  const upstreamPending = strict.conclusion === 'skipped' && pending.conclusion === 'success';
  const strictPass = strict.conclusion === 'success' && pending.conclusion === 'skipped';
  const required = [...base, upstreamPending ? pending : strict];
  if ([...base, strict, pending].some(step => !Number.isSafeInteger(step.number) || step.number <= 0 || step.status !== 'completed')
      || !(scanned.number < evaluated.number && evaluated.number < recorded.number && recorded.number < strict.number)
      || pending.number <= recorded.number || pending.number === strict.number
      || (upstreamPending && pending.number < strict.number)
      || base.some(step => step.conclusion !== 'success') || (!strictPass && !upstreamPending)) {
    throw new Error(`Image job ${job.name} did not confirm strict security; release denied`);
  }
  let previousEnd = jobStart;
  for (const step of required) {
    const start = Date.parse(step.started_at);
    const end = Date.parse(step.completed_at);
    if (!Number.isFinite(start) || !Number.isFinite(end) || start < previousEnd || end < start || end > jobEnd) {
      throw new Error(`Image job ${job.name} has invalid step execution evidence; release denied`);
    }
    previousEnd = end;
  }
  return upstreamPending;
}

async function authenticatedFile(request, prefix, sha, path, label) {
  const file = await request(`${prefix}/contents/${path}?ref=${sha}`);
  if (file?.type !== 'file' || file.path !== path || file.encoding !== 'base64'
      || typeof file.content !== 'string') throw new Error(`Invalid ${label} response; release denied`);
  const encoded = file.content.replace(/\s/g, '');
  if (!encoded || !/^(?:[A-Za-z0-9+/]{4})*(?:[A-Za-z0-9+/]{2}==|[A-Za-z0-9+/]{3}=)?$/.test(encoded)) {
    throw new Error(`Invalid ${label} content; release denied`);
  }
  try {
    const content = Buffer.from(encoded, 'base64');
    const digest = createHash('sha1').update(`blob ${content.length}\0`).update(content).digest('hex');
    if (content.toString('base64') !== encoded || file.sha !== digest || file.size !== content.length) throw new Error();
    return new TextDecoder('utf-8', { fatal: true }).decode(content);
  } catch {
    throw new Error(`Invalid ${label} content; release denied`);
  }
}

function verifyStrictInputLock(content) {
  let lock;
  try {
    lock = JSON.parse(content);
  } catch {
    throw new Error('Invalid build input lock; release denied');
  }
  const object = value => value !== null && typeof value === 'object' && !Array.isArray(value);
  if (!object(lock) || Object.hasOwn(lock, 'development_only')
      || Object.keys(lock).sort().join(',') !== 'bases,profiles,registry,schema_version,spec_sha256'
      || ![1, 2].includes(lock.schema_version) || lock.registry !== 'docker.io/linnea7171/xirang'
      || typeof lock.spec_sha256 !== 'string' || !/^[a-f0-9]{64}$/.test(lock.spec_sha256)
      || /^0{64}$/.test(lock.spec_sha256)
      || !object(lock.bases) || !object(lock.profiles)
      || Object.keys(lock.bases).sort().join(',') !== 'alpine,go,nginx,node'
      || !['cgo-builder,core-runtime,supercronic-builder,worker-runtime',
        'cgo-builder,clamav-builder,core-runtime,supercronic-builder,worker-runtime']
        .includes(Object.keys(lock.profiles).sort().join(','))
      || Object.values(lock.bases).some(value => !object(value) || typeof value.source !== 'string'
        || typeof value.source_index !== 'string' || typeof value.ref !== 'string' || !object(value.platforms))
      || Object.values(lock.profiles).some(value => !object(value) || typeof value.base !== 'string'
        || !Array.isArray(value.roots) || typeof value.ref !== 'string' || !object(value.platforms))) {
    throw new Error('Invalid or development-only build input lock; release denied');
  }
}

async function verifyReleaseAttempt(request, repository, sha, run, requireStrictImagePolicy) {
  const prefix = `/repos/${repository}`;
  const workflow = await authenticatedFile(request, prefix, sha, '.github/workflows/ci.yml', 'CI workflow');
  const declarations = [...workflow.matchAll(/^  backend-([A-Za-z0-9_-]+):\s*$/gm)].map(match => match[1]).sort();
  if (declarations.length && declarations.join(',') !== 'backupasset,full,race') {
    throw new Error('Invalid backend workflow topology; release denied');
  }
  const policySignals = ['scripts/image-security.py', ...IMAGE_POLICY_NAMES];
  const counts = policySignals.map(signal => workflow.split(signal).length - 1);
  const imagePolicy = counts.some(Boolean) || /\bid:\s*image-policy\b|trivy-image\.json/.test(workflow);
  if (imagePolicy && (counts.some(count => count !== 2)
      || ['Scan local Core image', 'Scan local Worker image']
        .some(name => workflow.split(name).length !== 2))) {
    throw new Error('Invalid image security workflow topology; release denied');
  }
  const inputSecurity = workflow.includes('scripts/test-input-lock-security.py');
  const integratedPolicy = imagePolicy && /^  ci-complete:[ \t]*$/m.test(workflow);
  if ((requireStrictImagePolicy || inputSecurity) && (!imagePolicy || !declarations.length)) {
    throw new Error('Strict image and backend policy is missing; release denied');
  }
  if (inputSecurity || integratedPolicy) {
    const lock = await authenticatedFile(request, prefix, sha, 'deploy/build-inputs/lock.json', 'build input lock');
    verifyStrictInputLock(lock);
  }
  if (!Number.isSafeInteger(run.run_attempt) || run.run_attempt <= 0) {
    throw new Error('Invalid CI attempt identity; release denied');
  }
  const jobs = await listAll(request, `${prefix}/actions/runs/${run.id}/attempts/${run.run_attempt}/jobs?per_page=100`, 'jobs');
  let jobDetails;
  if (jobs.length && jobs.every(job => Array.isArray(job.steps) && job.steps.length === 0)) {
    try {
      jobDetails = await Promise.all(jobs.map(job => request(`${prefix}/actions/jobs/${job.id}`)));
    } catch {
      throw new Error('CI job detail request failed; release denied');
    }
  }
  const result = spawnSync('python3', ['-I', '-B', validator], {
    input: JSON.stringify({ workflow, run, jobs, job_details: jobDetails }), encoding: 'utf8',
  });
  if (result.error || result.status !== 0) {
    throw new Error(`CI attempt validation failed; release denied${result.stderr ? `: ${result.stderr.trim()}` : ''}`);
  }
  for (const name of declarations.length ? BACKEND_JOBS : []) {
    const matches = jobs.filter(job => job.name === name);
    if (matches.length !== 1 || matches[0].run_id !== run.id || matches[0].run_attempt !== run.run_attempt
        || matches[0].head_sha !== sha || matches[0].status !== 'completed' || matches[0].conclusion !== 'success') {
      throw new Error(`Backend job ${name} missing, unsuccessful or mismatched in CI attempt; release denied`);
    }
  }
  let upstreamPending = false;
  for (const name of imagePolicy ? IMAGE_JOBS : []) {
    const matches = jobs.filter(job => job.name === name);
    if (matches.length !== 1) throw new Error(`Image job ${name} missing or duplicated; release denied`);
    // Always validate every image, even after detecting a pending marker.
    upstreamPending = verifyImageJob(matches[0], run, sha) || upstreamPending;
  }
  const latest = await listAll(request, runsPath(repository, sha), 'workflow_runs');
  const current = selectReleaseCI(latest, repository, sha);
  if (!current || current.id !== run.id || current.run_attempt !== run.run_attempt
      || current.run_started_at !== run.run_started_at) {
    throw new Error('CI attempt changed during verification; release denied');
  }
  if (upstreamPending) throw new ReleaseCIRejected(sha, run, 'upstream_pending');
}

// Only a complete CI push run in this repository's main branch is release evidence.
// A newer failed/pending attempt must never be hidden by an older successful run.
export function selectReleaseCI(runs, repository, sha) {
  const matching = runs.filter(run => {
    if (!run || !positiveInteger(run.id) || !positiveInteger(run.run_attempt)
        || typeof run.head_sha !== 'string' || typeof run.event !== 'string'
        || typeof run.head_branch !== 'string' || typeof run.head_repository?.full_name !== 'string'
        || typeof run.repository?.full_name !== 'string' || typeof run.path !== 'string') {
      throw new Error('Invalid CI run identity; release denied');
    }
    const matches = run.head_sha === sha && run.event === 'push' && run.head_branch === 'main'
      && run.repository.full_name === repository && run.head_repository.full_name === repository
      && run.path === '.github/workflows/ci.yml';
    if (matches && (!positiveInteger(run.repository.id) || run.head_repository.id !== run.repository.id)) {
      throw new Error('Invalid CI repository identity; release denied');
    }
    return matches;
  });
  matching.sort((a, b) => b.id - a.id || b.run_attempt - a.run_attempt);
  const latest = matching[0];
  if (!latest || latest.status !== 'completed') return null;
  if (latest.conclusion !== 'success') {
    if (latest.conclusion === 'failure' && Number.isSafeInteger(latest.id) && latest.id > 0
        && Number.isSafeInteger(latest.run_attempt) && latest.run_attempt > 0) {
      throw new ReleaseCIRejected(sha, latest, 'failure');
    }
    throw new Error(`CI run ${latest.id} for ${sha} concluded ${latest.conclusion}; release denied`);
  }
  return latest;
}

export async function verifyReleaseCI({ repository, sha, request, waitSeconds = 0, now = Date.now, sleep = delay,
  requireStrictImagePolicy = false }) {
  if (!/^[\w.-]+\/[\w.-]+$/.test(repository) || !/^[a-f0-9]{40}$/.test(sha)) {
    throw new Error('A repository and immutable 40-hex source SHA are required');
  }
  if (!Number.isFinite(waitSeconds) || waitSeconds < 0 || waitSeconds > DEFAULT_CI_WAIT_SECONDS) throw new Error('Invalid CI wait bound');
  const deadline = now() + waitSeconds * 1000;
  while (true) {
    const runs = await listAll(request, runsPath(repository, sha), 'workflow_runs');
    const run = selectReleaseCI(runs, repository, sha);
    if (run) {
      await verifyReleaseAttempt(request, repository, sha, run, requireStrictImagePolicy);
      return run;
    }
    if (now() >= deadline) throw new Error(`Complete successful CI for ${sha} is missing or pending; release denied`);
    await sleep(Math.min(15000, deadline - now()));
  }
}

async function main() {
  const repository = process.env.GITHUB_REPOSITORY;
  const token = process.env.GH_TOKEN;
  if (!token || !repository || !/^[\w.-]+\/[\w.-]+$/.test(repository)) throw new Error('GitHub repository/token unavailable');
  const request = async path => {
    const response = await fetch(`https://api.github.com${path}`, {
      headers: { Authorization: `Bearer ${token}`, Accept: 'application/vnd.github+json', 'X-GitHub-Api-Version': '2022-11-28' },
      signal: AbortSignal.timeout(15000),
    });
    if (!response.ok) throw new Error(`GitHub verification failed (${response.status}); release denied`);
    return response.json();
  };
  let sha = process.argv[2];
  if (sha === '--ref') {
    const ref = process.argv[3];
    if (!ref || ref.startsWith('-')) throw new Error('Source ref is required');
    // Resolve once, before any matrix job. No worker is allowed to resolve this ref again.
    const commit = await request(`/repos/${repository}/commits/${encodeURIComponent(ref)}`);
    sha = commit.sha;
  }
  const run = await verifyReleaseCI({ repository, sha, request, waitSeconds: Number(process.env.CI_WAIT_SECONDS ?? DEFAULT_CI_WAIT_SECONDS) });
  const evidence = `source_sha=${sha}\nci_run_id=${run.id}\nci_run_attempt=${run.run_attempt}\n`;
  if (process.env.GITHUB_OUTPUT) appendFileSync(process.env.GITHUB_OUTPUT, evidence);
  if (process.env.GITHUB_STEP_SUMMARY) appendFileSync(process.env.GITHUB_STEP_SUMMARY,
    `### Verified release source\n- SHA: \`${sha}\`\n- CI: https://github.com/${repository}/actions/runs/${run.id} (attempt ${run.run_attempt})\n`);
  console.log(evidence.trim());
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
  main().catch(error => { console.error(error.message); process.exitCode = 1; });
}
