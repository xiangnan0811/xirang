import { appendFileSync } from 'node:fs';
import { pathToFileURL } from 'node:url';
import { setTimeout as delay } from 'node:timers/promises';

export const DEFAULT_CI_WAIT_SECONDS = 5400;

const BACKEND_JOBS = ['Backend Full Test & Build', 'Backend Race', 'Backend Backup Asset', 'Backend Test & Build'];

async function verifyBackendAttempt(request, repository, sha, run) {
  const prefix = `/repos/${repository}`;
  const file = await request(`${prefix}/contents/.github/workflows/ci.yml?ref=${sha}`);
  if (file?.type !== 'file' || file.path !== '.github/workflows/ci.yml' || file.encoding !== 'base64'
      || typeof file.content !== 'string') throw new Error('Invalid CI workflow response; release denied');
  const encoded = file.content.replace(/\s/g, '');
  if (!encoded || !/^(?:[A-Za-z0-9+/]{4})*(?:[A-Za-z0-9+/]{2}==|[A-Za-z0-9+/]{3}=)?$/.test(encoded)) {
    throw new Error('Invalid CI workflow content; release denied');
  }
  let workflow;
  try {
    workflow = new TextDecoder('utf-8', { fatal: true }).decode(Buffer.from(encoded, 'base64'));
  } catch {
    throw new Error('Invalid CI workflow content; release denied');
  }
  const declarations = [...workflow.matchAll(/^  backend-([A-Za-z0-9_-]+):\s*$/gm)].map(match => match[1]).sort();
  if (!declarations.length) return;
  if (declarations.join(',') !== 'backupasset,full,race') {
    throw new Error('Invalid backend workflow topology; release denied');
  }
  if (!Number.isSafeInteger(run.run_attempt) || run.run_attempt <= 0) {
    throw new Error('Invalid CI attempt identity; release denied');
  }
  const response = await request(`${prefix}/actions/runs/${run.id}/attempts/${run.run_attempt}/jobs?per_page=100`);
  if (!Array.isArray(response?.jobs) || !Number.isSafeInteger(response.total_count)
      || response.total_count !== response.jobs.length || response.total_count > 100
      || response.jobs.some(job => !job || !Number.isSafeInteger(job.id) || job.id <= 0)
      || new Set(response.jobs.map(job => job.id)).size !== response.jobs.length) {
    throw new Error('Incomplete CI attempt jobs; release denied');
  }
  for (const name of BACKEND_JOBS) {
    const matches = response.jobs.filter(job => job.name === name);
    if (matches.length !== 1 || matches[0].run_id !== run.id || matches[0].run_attempt !== run.run_attempt
        || matches[0].head_sha !== sha || matches[0].status !== 'completed' || matches[0].conclusion !== 'success') {
      throw new Error(`Backend job ${name} missing, unsuccessful or mismatched in CI attempt; release denied`);
    }
  }
  const latest = await request(`${prefix}/actions/workflows/ci.yml/runs?head_sha=${sha}&event=push&branch=main&per_page=100`);
  if (!Array.isArray(latest?.workflow_runs)) throw new Error('Invalid CI response; release denied');
  const current = selectReleaseCI(latest.workflow_runs, repository, sha);
  if (!current || current.id !== run.id || current.run_attempt !== run.run_attempt) {
    throw new Error('CI attempt changed during verification; release denied');
  }
}

// Only a complete CI push run in this repository's main branch is release evidence.
// A newer failed/pending attempt must never be hidden by an older successful run.
export function selectReleaseCI(runs, repository, sha) {
  const matching = runs.filter(run => run.head_sha === sha && run.event === 'push'
    && run.head_branch === 'main' && run.head_repository?.full_name === repository
    && run.path === '.github/workflows/ci.yml');
  matching.sort((a, b) => b.id - a.id || b.run_attempt - a.run_attempt);
  const latest = matching[0];
  if (!latest || latest.status !== 'completed') return null;
  if (latest.conclusion !== 'success') {
    throw new Error(`CI run ${latest.id} for ${sha} concluded ${latest.conclusion}; release denied`);
  }
  if (!Number.isSafeInteger(latest.id) || latest.id <= 0) throw new Error('Invalid CI run identity');
  return latest;
}

export async function verifyReleaseCI({ repository, sha, request, waitSeconds = 0, now = Date.now, sleep = delay }) {
  if (!/^[\w.-]+\/[\w.-]+$/.test(repository) || !/^[a-f0-9]{40}$/.test(sha)) {
    throw new Error('A repository and immutable 40-hex source SHA are required');
  }
  if (!Number.isFinite(waitSeconds) || waitSeconds < 0 || waitSeconds > DEFAULT_CI_WAIT_SECONDS) throw new Error('Invalid CI wait bound');
  const deadline = now() + waitSeconds * 1000;
  while (true) {
    const result = await request(`/repos/${repository}/actions/workflows/ci.yml/runs?head_sha=${sha}&event=push&branch=main&per_page=100`);
    if (!Array.isArray(result.workflow_runs)) throw new Error('Invalid CI response; release denied');
    const run = selectReleaseCI(result.workflow_runs, repository, sha);
    if (run) {
      await verifyBackendAttempt(request, repository, sha, run);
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
