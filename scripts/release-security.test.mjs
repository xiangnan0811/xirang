import test from 'node:test';
import assert from 'node:assert/strict';
import { createVerifiedRelease, releaseNotes } from './release-security.mjs';
import { ReleaseCIRejected } from './verify-release-ci.mjs';

const repository = 'owner/repo';
const sha = 'a'.repeat(40);
const later = 'b'.repeat(40);
const notes = '## [1.2.3](https://github.com/owner/repo/compare/v1.2.2...v1.2.3) (2026-01-01)\n\n### Fixes\n\nHand edited release notes.';
const body = `:robot: Release\n---\n\n${notes}\n\n---\nGenerated footer`;
const changelog = `# Changelog\n\n## Unreleased\n\n${notes}\n\n## [1.2.2](old)\n\nOld notes.\n`;
const file = (path, text) => ({ type: 'file', path, encoding: 'base64', content: Buffer.from(text).toString('base64') });

function fixture() {
  const pr = { number: 42, state: 'closed', merged_at: '2026-01-01T00:00:00Z', merge_commit_sha: sha,
    title: 'chore(main): release 1.2.3', body, labels: [{ name: 'autorelease: pending' }],
    base: { ref: 'main', repo: { full_name: repository } },
    head: { ref: 'release-please--branches--main', label: 'owner:release-please--branches--main' } };
  const state = { pr, ref: null, release: null, writes: [], verified: [], issues: [{ number: 42, pull_request: {} }],
    comparison: { status: 'ahead', base_commit: { sha } }, failAfter: null, changed: false, mainSha: later };
  const prefix = `/repos/${repository}`;
  async function request(path) {
    if (path.startsWith(`${prefix}/issues?`)) return state.issues;
    if (path === `${prefix}/pulls/42`) return state.changed ? { ...pr, body: `${body} changed` } : structuredClone(pr);
    if (path.startsWith(`${prefix}/compare/`)) return state.comparison;
    if (path === `${prefix}/git/ref/heads/main`) return { ref: 'refs/heads/main', object: { type: 'commit', sha: state.mainSha } };
    if (path === `${prefix}/contents/.release-please-manifest.json?ref=${sha}`) return file('.release-please-manifest.json', '{".":"1.2.3"}');
    if (path === `${prefix}/contents/CHANGELOG.md?ref=${sha}`) return file('CHANGELOG.md', changelog);
    if (path === `${prefix}/git/ref/tags/v1.2.3`) return state.ref;
    if (path === `${prefix}/releases/tags/v1.2.3`) return state.release;
    throw new Error(`Unexpected GET ${path}`);
  }
  async function write(path, method, data) {
    state.writes.push({ path, method, data });
    if (path === `${prefix}/git/refs`) state.ref = { ref: data.ref, object: { type: 'commit', sha: data.sha } };
    else if (path === `${prefix}/releases`) state.release = { ...data };
    else if (path === `${prefix}/issues/42/labels` && method === 'POST') pr.labels.push({ name: 'autorelease: tagged' });
    else if (path === `${prefix}/issues/42/labels/autorelease%3A%20pending` && method === 'DELETE') {
      pr.labels = pr.labels.filter(label => label.name !== 'autorelease: pending');
      state.issues = [];
    } else throw new Error(`Unexpected ${method} ${path}`);
    if (state.failAfter === path) { state.failAfter = null; throw new Error('Simulated timeout after write'); }
  }
  async function verify(args) { state.verified.push(args); }
  const run = (extra = {}) => createVerifiedRelease({ repository, eventSha: later, request, write, verify, ...extra });
  return { state, run, prefix };
}

test('release preserves edited notes and verifies the merged SHA before any write', async () => {
  const { state, run } = fixture();
  const result = await run({ verify: async args => { assert.deepEqual(state.writes, []); state.verified.push(args); } });
  assert.deepEqual(result, { sha, tag: 'v1.2.3', number: 42 });
  assert.equal(state.verified[0].sha, sha);
  assert.equal(state.verified[0].repository, repository);
  assert.equal(state.release.body, notes);
  assert.deepEqual(state.writes.map(write => write.method), ['POST', 'POST', 'POST', 'DELETE']);
  assert.deepEqual(state.writes[0].data, { ref: 'refs/tags/v1.2.3', sha });
  assert.deepEqual(state.pr.labels, [{ name: 'autorelease: tagged' }]);
});

test('no merged pending PR skips verification and writes', async () => {
  const { state, run } = fixture();
  state.issues = [];
  assert.equal(await run(), null);
  assert.deepEqual(state.verified, []);
  assert.deepEqual(state.writes, []);
});

test('missing or failed CI prevents tags, releases and label writes', async () => {
  const { state, run } = fixture();
  await assert.rejects(run({ verify: async () => { throw new Error('CI pending'); } }), /CI pending/);
  assert.deepEqual(state.writes, []);
});

test('a later main push must descend from the exact release merge', async () => {
  const { state, run } = fixture();
  state.comparison.status = 'diverged';
  await assert.rejects(run(), /not an ancestor/);
  assert.deepEqual(state.writes, []);
});

test('ambiguous pending release PRs fail closed', async () => {
  const { state, run } = fixture();
  state.issues.push({ number: 42, pull_request: {} });
  await assert.rejects(run(), /Multiple merged pending/);
  assert.deepEqual(state.writes, []);
});

test('release notes require the matching complete committed changelog section', () => {
  assert.equal(releaseNotes(body, changelog, '1.2.3'), notes);
  assert.throws(() => releaseNotes(body.replace('Hand edited', 'Changed'), changelog, '1.2.3'), /committed changelog/);
  assert.throws(() => releaseNotes(body, changelog, '1.2.4'), /manifest version/);
  assert.throws(() => releaseNotes(body.replaceAll('---', '***'), changelog, '1.2.3'), /boundaries/);
});

test('release PR changes while CI is running prevent writes', async () => {
  const { state, run } = fixture();
  await assert.rejects(run({ verify: async () => { state.changed = true; } }), /changed during CI/);
  assert.deepEqual(state.writes, []);
});

const failedRun = { id: 9, run_attempt: 1 };
const rejected = reason => new ReleaseCIRejected(sha, failedRun, reason);
const failedCandidate = reason => async args => {
  if (args.sha === sha) throw rejected(reason);
};

for (const reason of ['failure', 'upstream_pending']) {
  test(`strict current main supersedes an older ${reason} candidate without publishing`, async () => {
    const { state, run } = fixture();
    const verified = [];
    const result = await run({ verify: async args => {
      verified.push(args.sha);
      if (args.sha === later) assert.equal(args.requireStrictImagePolicy, true);
      await failedCandidate(reason)(args);
    } });
    assert.deepEqual(result, { sha, tag: 'v1.2.3', number: 42, supersededBy: later });
    assert.deepEqual(verified, [sha, later, sha, later]);
    assert.equal(state.ref, null);
    assert.equal(state.release, null);
    assert.deepEqual(state.pr.labels, []);
    assert.deepEqual(state.writes.map(item => item.method), ['DELETE']);
  });
}

test('unknown, cancelled, same-SHA, noncurrent-main and failed-current CI never supersede', async () => {
  for (const error of [new Error('GitHub request timed out'), new Error('CI cancelled')]) {
    const f = fixture();
    await assert.rejects(f.run({ verify: async () => { throw error; } }));
    assert.deepEqual(f.state.writes, []);
  }
  const same = fixture();
  same.state.comparison.status = 'identical';
  await assert.rejects(same.run({ eventSha: sha, verify: failedCandidate('failure') }), /release denied/);
  assert.deepEqual(same.state.writes, []);
  const stale = fixture();
  stale.state.mainSha = 'c'.repeat(40);
  await assert.rejects(stale.run({ verify: failedCandidate('failure') }), /Main changed/);
  assert.deepEqual(stale.state.writes, []);
  const currentFailed = fixture();
  await assert.rejects(currentFailed.run({ verify: async args => {
    if (args.sha === sha) throw rejected('failure');
    throw new Error('Current CI failed');
  } }), /Current CI failed/);
  assert.deepEqual(currentFailed.state.writes, []);
});

test('supersession refuses modified PRs and existing tags or releases', async () => {
  for (const type of ['changed', 'ref', 'release']) {
    const f = fixture();
    if (type === 'ref') f.state.ref = { ref: 'refs/tags/v1.2.3', object: { type: 'commit', sha } };
    if (type === 'release') f.state.release = { tag_name: 'v1.2.3' };
    await assert.rejects(f.run({ verify: async args => {
      if (type === 'changed' && args.sha === sha) f.state.changed = false;
      if (type === 'changed' && args.sha === later) f.state.changed = true;
      await failedCandidate('failure')(args);
    } }));
    assert.deepEqual(f.state.writes, []);
  }
});

test('a timed-out removal leaves no pending candidate to publish', async () => {
  const { state, run, prefix } = fixture();
  state.failAfter = `${prefix}/issues/42/labels/autorelease%3A%20pending`;
  await assert.rejects(run({ verify: failedCandidate('failure') }), /Simulated timeout/);
  assert.equal(await run(), null);
  assert.equal(state.ref, null);
  assert.deepEqual(state.pr.labels, []);
});

test('a newer old-candidate attempt prevents label removal', async () => {
  const { state, run } = fixture();
  let oldChecks = 0;
  await assert.rejects(run({ verify: async args => {
    if (args.sha === sha) {
      if (++oldChecks === 1) throw rejected('failure');
      throw new ReleaseCIRejected(sha, { id: 9, run_attempt: 2 }, 'failure');
    }
  } }), /release denied/);
  assert.deepEqual(state.writes, []);
  assert.deepEqual(state.pr.labels, [{ name: 'autorelease: pending' }]);
  assert.equal(state.ref, null);
});

test('foreign tags and releases are not overwritten', async () => {
  const first = fixture();
  first.state.ref = { ref: 'refs/tags/v1.2.3', object: { type: 'commit', sha: later } };
  await assert.rejects(first.run(), /does not point directly/);
  assert.deepEqual(first.state.writes, []);
  const second = fixture();
  second.state.ref = { ref: 'refs/tags/v1.2.3', object: { type: 'commit', sha } };
  second.state.release = { tag_name: 'v1.2.3', name: 'v1.2.3', body: 'foreign', draft: false, prerelease: false };
  await assert.rejects(second.run(), /conflicts/);
  assert.deepEqual(second.state.writes, []);
});

for (const stage of ['/git/refs', '/releases', '/issues/42/labels']) {
  test(`a timeout after ${stage} can resume at the same verified SHA`, async () => {
    const { state, run, prefix } = fixture();
    state.failAfter = `${prefix}${stage}`;
    await assert.rejects(run(), /Simulated timeout/);
    await run();
    assert.equal(state.verified.length, 2);
    assert.equal(state.ref.object.sha, sha);
    assert.equal(state.release.body, notes);
    assert.deepEqual(state.pr.labels, [{ name: 'autorelease: tagged' }]);
    assert.equal(state.writes.filter(item => item.path === `${prefix}/git/refs`).length, 1);
    assert.equal(state.writes.filter(item => item.path === `${prefix}/releases`).length, 1);
  });
}
