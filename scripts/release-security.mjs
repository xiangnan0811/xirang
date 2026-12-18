import { pathToFileURL } from 'node:url';
import { DEFAULT_CI_WAIT_SECONDS, ReleaseCIRejected, verifyReleaseCI } from './verify-release-ci.mjs';

const pending = 'autorelease: pending';
const tagged = 'autorelease: tagged';
const shaPattern = /^[a-f0-9]{40}$/;
const versionPattern = /^(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)$/;

function hasLabel(pr, label) {
  return Array.isArray(pr.labels) && pr.labels.some(item => item.name === label);
}

function candidate(pr, repository) {
  return pr?.state === 'closed' && pr.merged_at && shaPattern.test(pr.merge_commit_sha || '')
    && pr.base?.ref === 'main' && pr.base?.repo?.full_name === repository
    && pr.head?.ref === 'release-please--branches--main'
    && pr.head?.label === `${repository.split('/')[0]}:release-please--branches--main`
    && hasLabel(pr, pending);
}

function fileText(file, path) {
  if (file?.type !== 'file' || file.path !== path || file.encoding !== 'base64'
      || typeof file.content !== 'string') throw new Error(`Invalid ${path} response`);
  const encoded = file.content.replace(/\s/g, '');
  if (!encoded || !/^(?:[A-Za-z0-9+/]{4})*(?:[A-Za-z0-9+/]{2}==|[A-Za-z0-9+/]{3}=)?$/.test(encoded)) {
    throw new Error(`Invalid ${path} content`);
  }
  const bytes = Buffer.from(encoded, 'base64');
  if (bytes.toString('base64') !== encoded) throw new Error(`Invalid ${path} content`);
  return new TextDecoder('utf-8', { fatal: true }).decode(bytes).replace(/\r\n/g, '\n');
}

export function releaseNotes(body, changelog, version) {
  if (typeof body !== 'string') throw new Error('Release PR body is missing');
  const lines = body.trim().replace(/\r\n/g, '\n').split('\n');
  const first = lines.indexOf('---');
  const last = lines.lastIndexOf('---');
  if (first < 0 || last <= first) throw new Error('Release PR notes boundaries are missing');
  const notes = lines.slice(first + 1, last).join('\n').trim();
  const heading = `## [${version}]`;
  if (!notes.startsWith(`${heading}(`) && !notes.startsWith(`${heading}\n`)) {
    throw new Error('Release PR notes do not match the manifest version');
  }
  const sections = changelog.split(/(?=^## )/m).filter(section => section.startsWith(heading));
  if (sections.length !== 1 || sections[0].trim() !== notes) {
    throw new Error('Release PR notes do not match the committed changelog version section');
  }
  return notes;
}

async function pendingPulls(request, prefix, repository) {
  const matches = [];
  for (let page = 1; ; page++) {
    const issues = await request(`${prefix}/issues?state=closed&labels=${encodeURIComponent(pending)}&per_page=100&page=${page}`);
    if (!Array.isArray(issues)) throw new Error('Invalid pending release list');
    for (const issue of issues) {
      if (!issue.pull_request) continue;
      if (!Number.isSafeInteger(issue.number) || issue.number <= 0) throw new Error('Invalid pending PR number');
      const pr = await request(`${prefix}/pulls/${issue.number}`);
      if (candidate(pr, repository)) matches.push(pr);
    }
    if (issues.length < 100) break;
  }
  if (matches.length > 1) throw new Error('Multiple merged pending release PRs require manual resolution');
  return matches[0];
}

function checkRef(ref, tag, sha) {
  if (!ref || ref.ref !== `refs/tags/${tag}` || ref.object?.type !== 'commit' || ref.object.sha !== sha) {
    throw new Error(`Tag ${tag} does not point directly to the verified commit`);
  }
}

function checkRelease(release, tag, notes) {
  if (!release || release.tag_name !== tag || release.name !== tag || release.body !== notes
      || release.draft !== false || release.prerelease !== false) {
    throw new Error(`Existing release ${tag} conflicts with the verified PR`);
  }
}

function sameCandidate(current, pr, repository) {
  const labels = value => value.labels.map(label => label.name).sort().join('\n');
  return candidate(current, repository) && current.number === pr.number
    && current.merge_commit_sha === pr.merge_commit_sha && current.merged_at === pr.merged_at
    && current.title === pr.title && current.body === pr.body && labels(current) === labels(pr);
}

async function requireCurrentMain(request, prefix, eventSha) {
  const ref = await request(`${prefix}/git/ref/heads/main`);
  if (ref?.ref !== 'refs/heads/main' || ref.object?.type !== 'commit' || ref.object.sha !== eventSha) {
    throw new Error('Main changed before release supersession');
  }
}

// Reads use the workflow token; writes use the release token. A failed write is
// reconciled on the next run against the immutable source, tag and PR notes.
export async function createVerifiedRelease({ repository, eventSha, request, write, verify = verifyReleaseCI,
  waitSeconds = DEFAULT_CI_WAIT_SECONDS }) {
  if (!/^[\w.-]+\/[\w.-]+$/.test(repository || '') || !shaPattern.test(eventSha || '')) {
    throw new Error('Repository and main push SHA are required');
  }
  const prefix = `/repos/${repository}`;
  const pr = await pendingPulls(request, prefix, repository);
  if (!pr) return null;
  const sha = pr.merge_commit_sha;
  const comparison = await request(`${prefix}/compare/${sha}...${eventSha}`);
  if (!comparison || !['identical', 'ahead'].includes(comparison.status)
      || comparison.base_commit?.sha !== sha) {
    throw new Error('Release PR merge is not an ancestor of this main push');
  }
  if (comparison.status === 'identical' && sha !== eventSha) throw new Error('Invalid identical commit comparison');
  const manifestPath = '.release-please-manifest.json';
  const manifestText = fileText(await request(`${prefix}/contents/${manifestPath}?ref=${sha}`), manifestPath);
  let manifest;
  try { manifest = JSON.parse(manifestText); } catch { throw new Error('Invalid release manifest'); }
  const version = manifest?.['.'];
  if (typeof version !== 'string' || !versionPattern.test(version)
      || Object.keys(manifest).length !== 1 || pr.title !== `chore(main): release ${version}`) {
    throw new Error('Release PR and manifest version do not match');
  }
  const changelog = fileText(await request(`${prefix}/contents/CHANGELOG.md?ref=${sha}`), 'CHANGELOG.md');
  const notes = releaseNotes(pr.body, changelog, version);
  const tag = `v${version}`;
  const refPath = `${prefix}/git/ref/tags/${tag}`;
  const releasePath = `${prefix}/releases/tags/${tag}`;

  let rejection;
  try {
    await verify({ repository, sha, request, waitSeconds });
  } catch (error) {
    if (!(error instanceof ReleaseCIRejected) || error.sha !== sha
        || !['failure', 'upstream_pending'].includes(error.reason)) throw error;
    rejection = error;
  }
  if (rejection) {
    if (sha === eventSha || comparison.status !== 'ahead') throw rejection;
    await requireCurrentMain(request, prefix, eventSha);
    await verify({ repository, sha: eventSha, request, waitSeconds, requireStrictImagePolicy: true });
    if (!sameCandidate(await request(`${prefix}/pulls/${pr.number}`), pr, repository)) {
      throw new Error('Release PR changed during CI verification');
    }
    if (await request(refPath) || await request(releasePath)) {
      throw new Error('Cannot supersede a release with an existing tag or release');
    }
    // Recheck both attempts after waiting for the corrective push. The only
    // supersession write removes the old candidate from the pending queue.
    try {
      await verify({ repository, sha, request, waitSeconds: 0 });
      throw new Error('Superseded release CI no longer rejects the candidate');
    } catch (error) {
      if (!(error instanceof ReleaseCIRejected) || error.sha !== sha || error.reason !== rejection.reason
          || error.runId !== rejection.runId || error.attempt !== rejection.attempt) throw error;
    }
    await verify({ repository, sha: eventSha, request, waitSeconds: 0, requireStrictImagePolicy: true });
    await requireCurrentMain(request, prefix, eventSha);
    if (!sameCandidate(await request(`${prefix}/pulls/${pr.number}`), pr, repository)) {
      throw new Error('Release PR changed before supersession');
    }
    if (await request(refPath) || await request(releasePath)) {
      throw new Error('Cannot supersede a release with an existing tag or release');
    }
    await write(`${prefix}/issues/${pr.number}/labels/${encodeURIComponent(pending)}`, 'DELETE');
    return { sha, tag, number: pr.number, supersededBy: eventSha };
  }
  const current = await request(`${prefix}/pulls/${pr.number}`);
  if (!sameCandidate(current, pr, repository)) {
    throw new Error('Release PR changed during CI verification');
  }
  let ref = await request(refPath);
  let release = await request(releasePath);
  if (ref) checkRef(ref, tag, sha);
  if (release) {
    if (!ref) throw new Error('Existing release has no matching verified tag');
    checkRelease(release, tag, notes);
  }
  if (!ref) {
    await write(`${prefix}/git/refs`, 'POST', { ref: `refs/tags/${tag}`, sha });
    ref = await request(refPath);
    checkRef(ref, tag, sha);
  }
  if (!release) {
    await write(`${prefix}/releases`, 'POST', { tag_name: tag, target_commitish: sha, name: tag,
      body: notes, draft: false, prerelease: false });
    release = await request(releasePath);
    checkRelease(release, tag, notes);
  }
  checkRef(await request(refPath), tag, sha);
  // Add first: interruption between the two label writes leaves the PR discoverable.
  if (!hasLabel(current, tagged)) await write(`${prefix}/issues/${pr.number}/labels`, 'POST', { labels: [tagged] });
  await write(`${prefix}/issues/${pr.number}/labels/${encodeURIComponent(pending)}`, 'DELETE');
  return { sha, tag, number: pr.number };
}

async function main() {
  const { GITHUB_REPOSITORY: repository, GITHUB_SHA: eventSha, GH_TOKEN: token,
    RELEASE_PLEASE_TOKEN: releaseToken } = process.env;
  if (!token || !releaseToken) throw new Error('GitHub release tokens are unavailable');
  const api = async (path, method, body, credential) => {
    const response = await fetch(`https://api.github.com${path}`, {
      method, headers: { Authorization: `Bearer ${credential}`, Accept: 'application/vnd.github+json',
        'X-GitHub-Api-Version': '2022-11-28', ...(body ? { 'Content-Type': 'application/json' } : {}) },
      ...(body ? { body: JSON.stringify(body) } : {}), signal: AbortSignal.timeout(15000),
    });
    if (method === 'GET' && response.status === 404 && (path.includes('/git/ref/tags/') || path.includes('/releases/tags/'))) return null;
    if (!response.ok) throw new Error(`GitHub ${method} failed (${response.status}) for ${path}`);
    return response.status === 204 ? null : response.json();
  };
  const result = await createVerifiedRelease({ repository, eventSha,
    request: path => api(path, 'GET', undefined, token),
    write: (path, method, body) => api(path, method, body, releaseToken),
  });
  if (result?.supersededBy) {
    console.log(`::warning::Release PR #${result.number} (${result.tag}) was superseded. During the usual review of the corrected release PR, check and carry forward its release notes as appropriate.`);
    console.log(`Superseded ${result.tag} at ${result.sha} after strict CI for ${result.supersededBy}`);
  } else {
    console.log(result ? `Verified release ${result.tag} at ${result.sha}` : 'No merged pending release PR');
  }
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
  main().catch(error => { console.error(error.message); process.exitCode = 1; });
}
