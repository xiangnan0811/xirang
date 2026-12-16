import { spawnSync } from 'node:child_process';
import { createHash } from 'node:crypto';
import { appendFileSync } from 'node:fs';
import { fileURLToPath, pathToFileURL } from 'node:url';
import { setTimeout as delay } from 'node:timers/promises';

export const DEFAULT_CI_WAIT_SECONDS = 5400;

const validator = fileURLToPath(new URL('./ci_attempt.py', import.meta.url));
const positiveInteger = value => Number.isSafeInteger(value) && value > 0;

// Reject truncated or changing inventories instead of accepting the first page.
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

async function verifyAttempt(request, repository, sha, run) {
  const prefix = `/repos/${repository}`;
  const file = await request(`${prefix}/contents/.github/workflows/ci.yml?ref=${sha}`);
  if (file?.type !== 'file' || file.path !== '.github/workflows/ci.yml' || file.encoding !== 'base64'
      || typeof file.content !== 'string' || !/^[a-f0-9]{40}$/.test(file.sha)) {
    throw new Error('Invalid CI workflow response; release denied');
  }
  const encoded = file.content.replace(/\s/g, '');
  if (!encoded || !/^(?:[A-Za-z0-9+/]{4})*(?:[A-Za-z0-9+/]{2}==|[A-Za-z0-9+/]{3}=)?$/.test(encoded)) {
    throw new Error('Invalid CI workflow content; release denied');
  }
  const bytes = Buffer.from(encoded, 'base64');
  if (bytes.toString('base64') !== encoded || createHash('sha1').update(`blob ${bytes.length}\0`).update(bytes).digest('hex') !== file.sha) {
    throw new Error('CI workflow blob digest mismatch; release denied');
  }
  let workflow;
  try {
    workflow = new TextDecoder('utf-8', { fatal: true }).decode(bytes);
  } catch {
    throw new Error('Invalid CI workflow content; release denied');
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
  const latest = await listAll(request, runsPath(repository, sha), 'workflow_runs');
  const current = selectReleaseCI(latest, repository, sha);
  if (!current || current.id !== run.id || current.run_attempt !== run.run_attempt
      || current.run_started_at !== run.run_started_at) {
    throw new Error('CI attempt changed during verification; release denied');
  }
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
    throw new Error(`CI run ${latest.id} for ${sha} concluded ${latest.conclusion}; release denied`);
  }
  return latest;
}

export async function verifyReleaseCI({ repository, sha, request, waitSeconds = 0, now = Date.now, sleep = delay }) {
  if (!/^[\w.-]+\/[\w.-]+$/.test(repository) || !/^[a-f0-9]{40}$/.test(sha)) {
    throw new Error('A repository and immutable 40-hex source SHA are required');
  }
  if (!Number.isFinite(waitSeconds) || waitSeconds < 0 || waitSeconds > DEFAULT_CI_WAIT_SECONDS) throw new Error('Invalid CI wait bound');
  const deadline = now() + waitSeconds * 1000;
  while (true) {
    const runs = await listAll(request, runsPath(repository, sha), 'workflow_runs');
    const run = selectReleaseCI(runs, repository, sha);
    if (run) {
      await verifyAttempt(request, repository, sha, run);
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
