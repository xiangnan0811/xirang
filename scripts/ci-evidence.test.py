#!/usr/bin/env python3
"""Behavioral regressions for durable CI evidence and its real profile verifier."""
import argparse
import base64
import collections
import hashlib
import fcntl
import http.server
import io
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import threading
import urllib.parse
import unittest
from unittest import mock
import zipfile

ROOT = Path(__file__).resolve().parent.parent
sys.path.insert(0, str(ROOT / 'scripts'))
from ci_evidence import capture, cli, context, snapshot, source, store

VERIFIER = None
SCRATCH = ROOT / '.tmp/agent'
# A linked worktree has a .git file, not a directory; ask git for the real index.
ROOT_INDEX = Path(os.fsdecode(subprocess.run(
    ['git', 'rev-parse', '--path-format=absolute', '--git-path', 'index'], cwd=ROOT, env=context.git_env(),
    check=True, stdout=subprocess.PIPE, close_fds=True).stdout.rstrip(b'\n')))


def zip_bytes(files):
    out = io.BytesIO()
    with zipfile.ZipFile(out, 'w') as archive:
        for name, data in files.items():
            archive.writestr(name, data)
    return out.getvalue()


def signed_profile(directory, temp_root):
    env = dict(os.environ, TMPDIR=str(temp_root), CI_PROFILE_FIXTURE_OUTPUT=str(directory))
    env.pop('GOFLAGS', None)
    subprocess.run(['go', 'test', '-count=1', '-run', '^TestVerifyCIProfileEvidence$', './cmd/verify-ci-profile'],
                   cwd=ROOT / 'backend', env=env, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                   check=True, close_fds=True)


def prepare_checkout(root):
    env = {key: value for key, value in os.environ.items() if not key.startswith('GIT_')}
    env.update(GIT_CONFIG_GLOBAL=os.devnull, GIT_CONFIG_SYSTEM=os.devnull,
               GIT_AUTHOR_NAME='Fixture', GIT_AUTHOR_EMAIL='fixture@example.invalid',
               GIT_COMMITTER_NAME='Fixture', GIT_COMMITTER_EMAIL='fixture@example.invalid',
               GIT_AUTHOR_DATE='2026-01-01T00:00:00Z', GIT_COMMITTER_DATE='2026-01-01T00:00:00Z')
    subprocess.run(['git', 'init', '--quiet', str(root)], check=True, env=env,
                   stdout=subprocess.PIPE, stderr=subprocess.PIPE, close_fds=True)
    (root / 'scripts').mkdir()
    shutil.copytree(ROOT / 'scripts/ci_evidence', root / 'scripts/ci_evidence',
                    ignore=shutil.ignore_patterns('__pycache__'))
    names = ['scripts/ci-evidence.py', 'scripts/classify-ci-event.py', 'scripts/ci_attempt.py',
             'scripts/ci-complete.py', 'scripts/verify-release-ci.mjs', 'scripts/required-postgres-tests.json',
             '.github/workflows/ci.yml', '.github/workflows/pr-metadata.yml']
    build_files, _ = context.verifier_build_inputs(ROOT)
    names.extend(path.relative_to(ROOT).as_posix() for path in build_files)
    for name in names:
        destination = root / name
        destination.parent.mkdir(parents=True, exist_ok=True)
        shutil.copy2(ROOT / name, destination)
    subprocess.run(['git', 'add', '--', 'scripts', 'backend', '.github'], cwd=root, env=env, check=True,
                   stdout=subprocess.PIPE, stderr=subprocess.PIPE, close_fds=True)
    subprocess.run(['git', 'commit', '--quiet', '-m', 'fixture baseline'], cwd=root, env=env, check=True,
                   stdout=subprocess.PIPE, stderr=subprocess.PIPE, close_fds=True)


def source_fixture(profile, *, browser_count=87, real_browser_count=31, workflow=b'fixture workflow\n', fixture_workflow=None,
                   security_pending=False):
    topology = workflow if fixture_workflow is None else fixture_workflow
    head, tree, repo, repo_id = 'a' * 40, 'b' * 40, 'fixture/example', 1234
    workflow_blob = hashlib.sha1(b'blob ' + str(len(workflow)).encode() + b'\0' + workflow).hexdigest()
    run = {'id': 123, 'run_attempt': 1, 'event': 'push', 'path': '.github/workflows/ci.yml',
           'head_sha': head, 'head_branch': 'main', 'status': 'completed', 'conclusion': 'success',
           'run_started_at': '2026-01-01T00:00:00Z',
           'check_suite_id': 3000, 'repository': {'id': repo_id, 'full_name': repo},
           'head_repository': {'id': repo_id, 'full_name': repo}}
    steps = {name: {'Checkout': 'success'} for name in source.JOB_NAMES}
    if source.ci_attempt.has_gate(topology):
        steps[source.ci_attempt.GATE] = {'Checkout': 'success', 'Verify CI completion': 'success'}
    if source.workflow_has_scanner(topology):
        steps['Scanner Definitions'] = {'Checkout': 'success', 'Select signed scanner definitions': 'success'}
    if source.workflow_has_shards(topology):
        for name in source.SHARD_NAMES:
            steps[name] = {'Checkout': 'success', 'Run required PostgreSQL inventory': 'success',
                           'Upload required PostgreSQL shard evidence': 'success'}
        steps['PostgreSQL Shard 1'].update({'Test required PostgreSQL runner protocol': 'success',
                                           'Run PostgreSQL backup and restore round-trip': 'success'})
        steps['PostgreSQL Migration Parity']['Verify required PostgreSQL shards'] = 'success'
    if source.workflow_has_backend_shards(topology):
        for name, required in source.BACKEND_STEPS.items():
            steps[name] = {step: 'success' for step in required}
    if source.ci_attempt.has_gate(topology):
        for names, declared, _ in source.ci_attempt._workflow(topology).values():
            for name in names:
                for step in declared:
                    if step in ('Checkout metadata verifier', 'Verify source check'):
                        if name in source.ci_attempt._VERIFIERS:
                            steps[name][step] = 'skipped'
                    elif step not in ('Reject cancelled backend gate', 'Reject cancelled CI gate',
                                      'Evaluate image security', 'Record image security evidence',
                                      'Confirm strict image security', 'Report upstream pending'):
                        steps[name][step] = 'success'
    for arch in ('amd64', 'arm64'):
        steps[f'Docker Build ({arch})'].update({name: 'success' for name in (
            'Run asset-content Nginx live gateway probe', 'Build Docker image', 'Inspect local Core image',
            'Scan local Core image', 'Run core-only Compose smoke')})
        if source.workflow_has_scanner(topology):
            steps[f'Docker Build ({arch})'].update({name: 'success' for name in (
                'Require shared scanner definition input', 'Smoke test bundled scanner')})
        steps[f'Asset Worker Runtime Closure ({arch})'].update({name: 'success' for name in (
            'Build native Worker closure image', 'Extract and validate native runtime closure', 'Upload native runtime closure')})
        worker = steps[f'Asset Worker Build & Scan ({arch})']
        worker.update({name: 'success' for name in ('Download amd64 runtime closure', 'Download arm64 runtime closure',
                      'Run malicious fixture and sandbox unit tests', 'Build local Worker image',
                      'Inspect and smoke native Worker image', 'Scan local Worker image')})
        for name in ('Build local Core image for Worker profile smoke', 'Run complete Worker Compose profile smoke'):
            worker[name] = 'success' if arch == 'amd64' else 'skipped'
    for job, step in source.UPLOAD_STEPS.items():
        steps[job][step] = 'success'
    steps['PostgreSQL Migration Parity']['Upload required PostgreSQL evidence'] = 'success'
    steps['Asset Worker Build & Scan (amd64)']['Upload Worker profile signing evidence'] = 'success'
    jobs = []
    logs = {}
    for index, name in enumerate(sorted(steps), 1):
        job_steps = [{'name': step_name, 'status': 'completed', 'conclusion': conclusion,
                      'completed_at': '2026-01-01T00:01:00Z'} for step_name, conclusion in steps[name].items()]
        if source.workflow_has_image_security(topology):
            scan = ('Scan local Core image' if name.startswith('Docker Build (') else
                    'Scan local Worker image' if name.startswith('Asset Worker Build & Scan (') else None)
            if scan:
                position = next(i for i, step in enumerate(job_steps) if step['name'] == scan) + 1
                job_steps[position:position] = [
                    {'name': step_name, 'status': 'completed', 'conclusion': conclusion,
                     'completed_at': '2026-01-01T00:01:00Z'}
                    for step_name, conclusion in (('Evaluate image security', 'success'),
                                                  ('Record image security evidence', 'success'),
                                                  ('Confirm strict image security', 'skipped' if security_pending else 'success'),
                                                  ('Report upstream pending', 'success' if security_pending else 'skipped'))]
        jobs.append({'id': 1000 + index, 'name': name, 'run_id': 123, 'run_attempt': 1, 'head_sha': head,
                     'status': 'completed', 'conclusion': 'success', 'started_at': '2026-01-01T00:00:00Z',
                     'completed_at': '2026-01-01T00:10:00Z',
                     'check_run_url': f'https://api.github.com/repos/{repo}/check-runs/{4000 + index}',
                     'steps': job_steps})
        logs[f'{index}_{name}.txt'] = ('[command]git log -1 --format=%H\n2026-01-01 ' + head + '\n').encode()
    record = {'schema_version': 1, 'repository': repo, 'repository_id': repo_id,
              'workflow_path': '.github/workflows/ci.yml', 'workflow_sha': head, 'run_id': 123,
              'run_attempt': 1, 'event_name': 'push', 'action': None, 'event_ref': 'refs/heads/main',
              'event_sha': head, 'checkout_sha': head, 'checkout_tree': tree, 'change_keys': None,
              'pull_request': None, 'mode': 'source', 'reason': 'source-event', 'source_run': None}

    inventory = (ROOT / 'scripts/required-postgres-tests.json').read_bytes()
    groups, pg_files = json.loads(inventory)['groups'], {}
    for index, group in enumerate(groups, 1):
        pkg = 'xirang/backend/' + group['package'][2:]
        events = []
        for test in group['tests']:
            name = test['name']
            events.append({'Package': pkg, 'Test': name, 'Action': 'run'})
            for path in test['required_paths']:
                if path != name:
                    events.extend(({'Package': pkg, 'Test': path, 'Action': 'run'},
                                   {'Package': pkg, 'Test': path, 'Action': 'pass'}))
            if name == 'TestComposedDatabaseNaturalPostgresFailure':
                optional = name + '/docker-strict-ssh'
                events.extend(({'Package': pkg, 'Test': optional, 'Action': 'run'},
                               {'Package': pkg, 'Test': optional, 'Action': 'skip'}))
            events.append({'Package': pkg, 'Test': name, 'Action': 'pass'})
        events.append({'Package': pkg, 'Action': 'pass'})
        raw = b''.join(context.canonical(event) for event in events)
        summary = dict(source.replay(raw, group), exit=0)
        pg_files[f'{index:03d}.jsonl'] = raw
        pg_files[f'{index:03d}.stderr'] = b''
        pg_files[f'{index:03d}.summary.json'] = context.canonical(summary)

    def browser(config, count, nested):
        outcome = {'passed': count, 'failed': 0, 'timedOut': 0, 'skipped': 0, 'interrupted': 0, 'missing': 0}
        evidence = {'config': config, 'collected': {'total': count}, 'selected': {'total': count},
                    'notSelected': {'total': 0, 'tests': []},
                    'run': {'endStatus': 'passed', 'runnerErrors': 0, 'attemptsBegun': count, 'attemptsEnded': count},
                    'first': outcome, 'final': outcome, 'retries': {'retriedTests': 0, 'retryAttempts': 0, 'maxRetry': 0},
                    'outcomes': {'expected': count, 'flaky': 0, 'unexpected': 0, 'skipped': 0, 'missing': 0},
                    'missing': [], 'nonContiguous': [], 'firstFailures': [], 'finalFailures': [], 'issues': []}
        return context.canonical({'config': config, 'head': head, 'exitCode': 0, 'invalidCandidate': False,
                                  'evidence': evidence} if nested else evidence)

    payloads = {'ci-event-123-1': zip_bytes({'record.json': context.canonical(record)}),
                'required-postgres-evidence': zip_bytes(pg_files)}
    for name, (_, members) in source.ARTIFACTS.items():
        if name.startswith('asset-worker-runtime-closure-'):
            arch = name.rsplit('-', 1)[1]
            payloads[name] = zip_bytes({'runtime-closure.v1.json': (profile / f'native-{arch}.json').read_bytes()})
        else:
            payloads[name] = zip_bytes({member: browser(config, (browser_count if member == 'e2e-default/summary.json'
                                        else real_browser_count if member == 'e2e-real-backend/summary.json'
                                        else count) if name == 'browser-execution-evidence' else count, nested)
                                        for member, (config, count, nested) in members.items()})
    payloads['asset-worker-profile-signing-evidence-amd64'] = zip_bytes(
        {path.name: path.read_bytes() for path in (profile / 'profile').iterdir()})
    artifacts, downloads = [], {}
    for index, (name, raw) in enumerate(payloads.items(), 1):
        artifact_id = 2000 + index
        downloads[f'/repos/{repo}/actions/artifacts/{artifact_id}/zip'] = raw
        artifacts.append({'id': artifact_id, 'name': name, 'expired': False, 'digest': 'sha256:' + hashlib.sha256(raw).hexdigest(),
                          'created_at': '2026-01-01T00:00:30Z',
                          'workflow_run': {'id': 123, 'repository_id': repo_id, 'head_repository_id': repo_id,
                                           'head_sha': head, 'head_branch': 'main'}})
    prefix = f'/repos/{repo}/'
    def api_content(data):
        return context.canonical({'encoding': 'base64', 'content': base64.b64encode(data).decode(),
                                  'sha': hashlib.sha1(b'blob ' + str(len(data)).encode() + b'\0' + data).hexdigest()})
    routes = {prefix + 'actions/runs/123': context.canonical(run),
              prefix + 'actions/runs/123/attempts/1/jobs': context.canonical({'total_count': len(jobs), 'jobs': jobs}),
              prefix + 'actions/runs/123/artifacts': context.canonical({'total_count': len(artifacts), 'artifacts': artifacts}),
              prefix + 'actions/runs/123/attempts/1/logs': zip_bytes(logs),
              prefix + 'git/commits/' + head: context.canonical({'sha': head, 'tree': {'sha': tree}}),
              prefix + 'contents/.github/workflows/ci.yml': api_content(workflow),
              prefix + 'contents/scripts/required-postgres-tests.json': api_content(inventory), **downloads}
    routes[prefix + 'branches/main'] = context.canonical({'commit': {'sha': head}})
    routes[prefix + 'branches/main/protection'] = context.canonical({
        'required_status_checks': {'strict': True, 'checks': [{'context': name, 'app_id': 15368}
                                                             for name in (*snapshot.NAMES, 'PR Title',
                                                                          *((source.ci_attempt.GATE,) if source.ci_attempt.has_gate(topology) else ()))]},
        'enforce_admins': {'enabled': True}})
    for job in jobs:
        check_id = int(job['check_run_url'].rsplit('/', 1)[1])
        routes[prefix + 'check-runs/' + str(check_id)] = context.canonical({
            'id': check_id, 'name': job['name'], 'head_sha': head, 'status': job['status'],
            'conclusion': job['conclusion'], 'app': {'id': 15368}, 'check_suite': {'id': 3000}})
    checks = [json.loads(routes[prefix + 'check-runs/' + job['check_run_url'].rsplit('/', 1)[1]])
              for job in jobs if job['name'] in (*snapshot.NAMES, source.ci_attempt.GATE)]
    routes[prefix + 'commits/' + head + '/check-runs'] = context.canonical(
        {'total_count': len(checks), 'check_runs': checks})
    request = {'schema_version': 1, 'kind': 'source', 'task_id': 'fixture', 'repository': repo,
               'repository_id': repo_id, 'workflow_head_sha': head, 'workflow_blob': workflow_blob,
               'source': {'run_id': 123, 'attempt': 1, 'event': 'push', 'head_sha': head,
                          'branch': 'main', 'checkout_sha': head, 'checkout_tree': tree},
               'pr': None, 'metadata': None, 'title': None, 'expected': 'success', 'predecessor': None}
    return routes, request, next(path for path in downloads if path.endswith('/2002/zip'))


def pr_source_fixture(profile):
    routes, request, _ = source_fixture(profile)
    prefix = '/repos/fixture/example/'
    head, base, merge = 'c' * 40, 'd' * 40, 'a' * 40
    pr = {'number': 777, 'head_ref': 'feature', 'head_sha': head,
          'base_ref': 'main', 'base_sha': base, 'merge_sha': merge}
    request['workflow_head_sha'] = head
    request['source'].update(event='pull_request', head_sha=head, branch='feature')
    request['pr'] = pr
    run_path = prefix + 'actions/runs/123'
    run = json.loads(routes[run_path])
    run.update(event='pull_request', head_sha=head, head_branch='feature')
    routes[run_path] = context.canonical(run)
    jobs_path = prefix + 'actions/runs/123/attempts/1/jobs'
    jobs = json.loads(routes[jobs_path])
    for job in jobs['jobs']:
        job['head_sha'] = head
    routes[jobs_path] = context.canonical(jobs)
    artifact_path = prefix + 'actions/artifacts/2001/zip'
    with zipfile.ZipFile(io.BytesIO(routes[artifact_path])) as archive:
        record = json.loads(archive.read('record.json'))
    sides = {side + '_repo_id': 1234 for side in ('head', 'base')}
    sides.update({side + '_repo': 'fixture/example' for side in ('head', 'base')})
    sides.update({side + '_' + field: pr[side + '_' + field]
                  for side in ('head', 'base') for field in ('ref', 'sha')})
    record.update(workflow_sha=head, event_name='pull_request', action='synchronize',
                  event_ref='refs/pull/777/merge', change_keys=None,
                  pull_request=dict(sides, number=777, merged=False, merge_sha=merge))
    routes[artifact_path] = zip_bytes({'record.json': context.canonical(record)})
    listing_path = prefix + 'actions/runs/123/artifacts'
    listing = json.loads(routes[listing_path])
    for artifact in listing['artifacts']:
        artifact['workflow_run'].update(head_sha=head, head_branch='feature')
        if artifact['id'] == 2001:
            artifact['digest'] = 'sha256:' + hashlib.sha256(routes[artifact_path]).hexdigest()
    routes[listing_path] = context.canonical(listing)
    repo = {'id': 1234, 'full_name': 'fixture/example'}
    routes[prefix + 'pulls/777'] = context.canonical({
        'number': 777, 'state': 'open', 'merged': False, 'merge_commit_sha': merge,
        'head': {'ref': 'feature', 'sha': head, 'repo': repo},
        'base': {'ref': 'main', 'sha': base, 'repo': repo}})
    routes[prefix + 'git/ref/heads/main'] = context.canonical(
        {'ref': 'refs/heads/main', 'object': {'type': 'commit', 'sha': base}})
    routes[prefix + 'git/ref/pull/777/merge'] = context.canonical(
        {'ref': 'refs/pull/777/merge', 'object': {'type': 'commit', 'sha': merge}})
    routes[prefix + 'git/commits/' + merge] = context.canonical({
        'sha': merge, 'tree': {'sha': request['source']['checkout_tree']},
        'parents': [{'sha': base}, {'sha': head}]})
    members, prefixes = {}, {}
    for index, job in enumerate(jobs['jobs'], 1):
        name, job_id = job['name'], job['id']
        checkout = ('2026-01-01T00:00:00.1234567Z [command]git log -1 --format=%H\n'
                    '2026-01-01T00:00:01.1234567Z ' + merge + '\n').encode()
        combined = f'2026-01-01T00:00:00Z job {job_id}\n'.encode() + checkout
        prefixes[job_id] = combined
        members[f'{index}_{name}.txt'] = combined + b'finished\n'
        # GitHub's step and combined timestamps may differ while the SHA agrees.
        members[f'{name}/1_Checkout.txt'] = checkout.replace(b'1234567Z', b'1234568Z')
        routes[prefix + f'actions/jobs/{job_id}/logs'] = combined + b'x' * (512 * 1024)
    routes[prefix + 'actions/runs/123/attempts/1/logs'] = zip_bytes(members)
    return routes, request, members, prefixes


class EvidenceTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        SCRATCH.mkdir(mode=0o700, parents=True, exist_ok=True)
        cls.root = Path(tempfile.mkdtemp(prefix='regression-', dir=SCRATCH))
        cls.previous_tmpdir = os.environ.get('TMPDIR')
        os.environ['TMPDIR'] = str(cls.root)

    @classmethod
    def tearDownClass(cls):
        if cls.previous_tmpdir is None:
            os.environ.pop('TMPDIR', None)
        else:
            os.environ['TMPDIR'] = cls.previous_tmpdir
        shutil.rmtree(cls.root)

    def directory(self):
        return Path(tempfile.mkdtemp(prefix='case-', dir=self.root))

    def evidence_state_fixture(self):
        root = self.directory()
        prepare_checkout(root)
        case = root / '.tmp/agent/cases/current'
        case.parent.mkdir(parents=True)
        repository_key, workspace_key = context.workspace_identity(root)
        request = {'kind': 'source', 'task_id': 'fixture', 'repository_key': repository_key,
                   'workspace_key': workspace_key}
        with store.open_case(root, case, request, resume=False, make_current=True):
            pass
        return root, case, request

    def legacy_state_fixture(self):
        root, case, request = self.evidence_state_fixture()
        state = root / '.tmp/ci-evidence'
        legacy = root / '.agent-state'
        legacy.mkdir(mode=0o700)
        pointer = (state / 'current-evidence.json').read_bytes()
        (state / 'current-evidence.json').replace(legacy / 'current-evidence.json')
        (state / 'evidence.lock').unlink()
        state.rmdir()
        return root, case, request, legacy, pointer

    def test_legacy_current_status_is_read_only(self):
        root, case, request, legacy, pointer = self.legacy_state_fixture()
        case_files = {path.relative_to(case): path.read_bytes() for path in case.rglob('*') if path.is_file()}
        with mock.patch.object(cli, 'ROOT', root):
            found = cli.current_case()
            status = cli.command_status(argparse.Namespace(case=None, refresh=False, observation=None))
        self.assertEqual(found[0], case)
        self.assertEqual(found[1], request)
        self.assertEqual(status['state'], 'incomplete')
        self.assertEqual({path.relative_to(case): path.read_bytes() for path in case.rglob('*') if path.is_file()},
                         case_files)
        self.assertEqual((legacy / 'current-evidence.json').read_bytes(), pointer)
        self.assertEqual({path.name for path in legacy.iterdir()}, {'current-evidence.json'})
        self.assertFalse((root / '.tmp/ci-evidence').exists())

    def test_status_during_legacy_pointer_retirement(self):
        for before_open in (True, False):
            with self.subTest(before_open=before_open):
                root, case, request, legacy, pointer = self.legacy_state_fixture()
                old = legacy / 'current-evidence.json'
                other = case.parent / 'other'
                read = Path.read_bytes

                def concurrent_read(path):
                    if path != old:
                        return read(path)
                    with mock.patch.object(Path, 'read_bytes', read):
                        with store.open_case(root, other, request, resume=False, make_current=True):
                            pass
                    return read(path) if before_open else pointer

                with mock.patch.object(Path, 'read_bytes', concurrent_read), mock.patch.object(cli, 'ROOT', root):
                    self.assertEqual(cli.current_case()[0], other)

    def test_archived_legacy_case_does_not_block_collection(self):
        root, case, request, legacy, pointer = self.legacy_state_fixture()
        case.rename(root / 'archived')
        other = case.parent / 'other'
        with store.open_case(root, other, request, resume=False, make_current=False):
            pass
        self.assertEqual((root / '.tmp/ci-evidence/current-evidence.json').read_bytes(), pointer)
        with mock.patch.object(cli, 'ROOT', root):
            with self.assertRaises(context.InputError):
                cli.current_case()
            with store.open_case(root, other, request, resume=True, make_current=True):
                pass
            self.assertEqual(cli.current_case()[0], other)

    def test_checkout_migrates_legacy_pointer_without_make_current(self):
        root, case, request, legacy, pointer = self.legacy_state_fixture()
        unrelated = legacy / 'unrelated.txt'
        unrelated.write_bytes(b'keep this file\n')
        with store.open_case(root, case, request, resume=True, make_current=False):
            pass
        self.assertEqual((root / '.tmp/ci-evidence/current-evidence.json').read_bytes(), pointer)
        self.assertFalse((legacy / 'current-evidence.json').exists())
        self.assertEqual(unrelated.read_bytes(), b'keep this file\n')
        with mock.patch.object(cli, 'ROOT', root):
            self.assertEqual(cli.current_case()[0], case)

    def test_checkout_reconciles_identical_and_refuses_conflicting_pointers(self):
        for identical in (True, False):
            with self.subTest(identical=identical):
                root, case, request, legacy, pointer = self.legacy_state_fixture()
                state = root / '.tmp/ci-evidence'
                state.mkdir(mode=0o700)
                new_pointer = state / 'current-evidence.json'
                if identical:
                    new_bytes = pointer
                else:
                    (legacy / 'current-evidence.json').unlink()
                    other = case.parent / 'other'
                    with store.open_case(root, other, request, resume=False, make_current=True):
                        pass
                    new_bytes = new_pointer.read_bytes()
                    (legacy / 'current-evidence.json').write_bytes(pointer)
                new_pointer.write_bytes(new_bytes)
                if identical:
                    with store.open_case(root, case, request, resume=True, make_current=False):
                        pass
                    self.assertFalse((legacy / 'current-evidence.json').exists())
                else:
                    with self.assertRaises(store.IntegrityError):
                        with store.open_case(root, case, request, resume=True, make_current=False):
                            self.fail('conflicting pointers accepted')
                    self.assertEqual((legacy / 'current-evidence.json').read_bytes(), pointer)
                self.assertEqual(new_pointer.read_bytes(), new_bytes)

    def test_checkout_respects_legacy_lock_during_migration(self):
        root, case, request, legacy, pointer = self.legacy_state_fixture()
        with (legacy / 'evidence.lock').open('w+b') as lock:
            fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
            try:
                with self.assertRaises(store.BusyError):
                    with store.open_case(root, case, request, resume=True, make_current=False):
                        self.fail('legacy lock ignored')
            finally:
                fcntl.flock(lock, fcntl.LOCK_UN)
        self.assertEqual((legacy / 'current-evidence.json').read_bytes(), pointer)
        self.assertFalse((root / '.tmp/ci-evidence/current-evidence.json').exists())

    def test_new_checkout_does_not_create_legacy_state(self):
        root, _, _ = self.evidence_state_fixture()
        self.assertFalse((root / '.agent-state').exists())
        self.assertTrue((root / '.tmp/ci-evidence/current-evidence.json').is_file())

    def test_checkout_rejects_invalid_state_directories(self):
        for target, invalid in (('tmp', 'symlink'), ('state', 'symlink'),
                                ('state', 'file'), ('state', 'mode'),
                                ('legacy', 'symlink'), ('legacy', 'file'), ('legacy', 'mode')):
            with self.subTest(target=target, invalid=invalid):
                root = self.directory()
                prepare_checkout(root)
                repository_key, workspace_key = context.workspace_identity(root)
                request = {'kind': 'source', 'task_id': 'fixture', 'repository_key': repository_key,
                           'workspace_key': workspace_key}
                tmp = root / '.tmp'
                if target == 'tmp':
                    outside = root / 'outside'
                    outside.mkdir()
                    tmp.symlink_to(outside, target_is_directory=True)
                case = tmp / 'agent/cases/current'
                case.parent.mkdir(parents=True)
                path = root / ('.agent-state' if target == 'legacy' else '.tmp/ci-evidence')
                if target != 'tmp':
                    if invalid == 'symlink':
                        outside = root / 'outside'
                        outside.mkdir()
                        path.symlink_to(outside, target_is_directory=True)
                    elif invalid == 'file':
                        path.write_text('not a directory')
                    else:
                        path.mkdir(mode=0o700)
                        path.chmod(0o755)
                with self.assertRaises(context.InputError):
                    with store.open_case(root, case, request, resume=False, make_current=False):
                        self.fail('invalid state directory accepted')

    def test_checkout_rejects_tracked_new_state(self):
        root = self.directory()
        prepare_checkout(root)
        case = root / '.tmp/agent/cases/current'
        case.parent.mkdir(parents=True)
        tracked = root / '.tmp/ci-evidence/tracked'
        tracked.parent.mkdir(mode=0o700)
        tracked.write_bytes(b'tracked state\n')
        subprocess.run(['git', 'add', '-f', '--', '.tmp/ci-evidence/tracked'], cwd=root,
                       env=context.git_env(), check=True, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                       close_fds=True)
        repository_key, workspace_key = context.workspace_identity(root)
        request = {'kind': 'source', 'task_id': 'fixture', 'repository_key': repository_key,
                   'workspace_key': workspace_key}
        with self.assertRaises(context.InputError):
            with store.open_case(root, case, request, resume=False, make_current=False):
                self.fail('tracked state accepted')
        self.assertEqual(tracked.read_bytes(), b'tracked state\n')

    def ignored_nested_checkout(self, root):
        env = {key: value for key, value in os.environ.items() if not key.startswith('GIT_')}
        env.update(GIT_CONFIG_GLOBAL=os.devnull, GIT_CONFIG_SYSTEM=os.devnull)
        nested = root / 'fixture-ignored/nested'
        nested.mkdir(parents=True)
        with (root / '.git/info/exclude').open('a') as exclude:
            exclude.write('\n/fixture-ignored/nested/\n')
        subprocess.run(['git', 'init', '--quiet', str(nested)], env=env, check=True,
                       stdout=subprocess.PIPE, stderr=subprocess.PIPE, close_fds=True)
        (nested / 'content').write_text('unrelated checkout\n')
        ignored = subprocess.run(['git', 'check-ignore', '-q', '--', 'fixture-ignored/nested/'],
                                 cwd=root, env=env, close_fds=True)
        self.assertEqual(ignored.returncode, 0)
        self.assertTrue((nested / '.git').is_dir())
        _, specs = context.verifier_build_inputs(root)
        reported = subprocess.run(['git', 'ls-files', '--others', '--ignored', '--exclude-standard', '-z',
                                   '--', *specs], cwd=root, env=env, check=True, stdout=subprocess.PIPE,
                                  stderr=subprocess.PIPE, close_fds=True).stdout.split(b'\0')
        self.assertFalse(any(path.startswith(b'fixture-ignored/') for path in reported))
        return env

    def test_source_pr_import_authenticates_job_prefixes_and_preserves_legacy_download(self):
        profile = self.directory()
        signed_profile(profile, self.root)
        routes, request, members, prefixes = pr_source_fixture(profile)
        prefix = '/repos/fixture/example/'
        endpoint = 'repos/fixture/example/actions/runs/123/attempts/1/logs'
        log_route = '/' + endpoint
        counts = collections.Counter()
        headers = []
        allow_full_logs = [False]

        class Handler(http.server.BaseHTTPRequestHandler):
            def log_message(self, *args):
                pass

            def do_GET(self):
                path = urllib.parse.urlsplit(self.path).path
                counts[path] += 1
                headers.append((path, self.headers.get('Authorization')))
                if path == log_route and not allow_full_logs[0]:
                    self.send_error(503)
                    return
                data = routes.get(path)
                if data is None:
                    self.send_error(404)
                    return
                self.send_response(200)
                self.send_header('Content-Length', str(len(data)))
                self.end_headers()
                try:
                    self.wfile.write(data)
                except (BrokenPipeError, ConnectionResetError):
                    pass

        server = http.server.ThreadingHTTPServer(('127.0.0.1', 0), Handler)
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()
        root = self.directory()
        try:
            prepare_checkout(root)
            agent = root / '.tmp/agent'
            (agent / 'cases').mkdir(parents=True)
            (agent / 'bin').mkdir()
            verifier = agent / 'bin/verify-ci-profile'
            shutil.copy2(VERIFIER, verifier)
            verifier.chmod(0o700)
            gh = agent / 'bin/gh'
            gh.write_text('#!/bin/sh\nprintf "fixture-token\\n"\n')
            gh.chmod(0o700)
            request_path = agent / 'request.json'
            request_path.write_bytes(context.canonical(request))
            import_path = agent / 'operator-logs.zip'
            import_path.write_bytes(routes[log_route])
            trace = agent / 'job-reads.jsonl'
            wrapper = '''import http.client, json, os, sys, urllib.parse, urllib.request
port = int(sys.argv[1])
real_opener = urllib.request.build_opener
class LocalConnection(http.client.HTTPConnection):
    def __init__(self, host, timeout=None, **kwargs):
        super().__init__("127.0.0.1", port, timeout=timeout)
http.client.HTTPSConnection = LocalConnection
class Opener:
    def open(self, request, timeout=None):
        parts = urllib.parse.urlsplit(request.full_url)
        target = "http://127.0.0.1:" + str(port) + parts.path + (("?" + parts.query) if parts.query else "")
        local = urllib.request.Request(target, headers=dict(request.header_items()))
        return real_opener().open(local, timeout=timeout)
urllib.request.build_opener = lambda *handlers: Opener()
from ci_evidence import capture, cli
original = capture.Client.resource_stream
class TracedResponse:
    def __init__(self, response, path):
        self.response, self.path, self.reads = response, path, []
    def __getattr__(self, name):
        return getattr(self.response, name)
    def read(self, size=-1):
        data = self.response.read(size)
        self.reads.append([size, len(data)])
        return data
    def close(self):
        self.response.close()
        with open(os.environ['EVIDENCE_JOB_TRACE'], 'a') as output:
            output.write(json.dumps({'path': self.path, 'reads': self.reads}) + '\\n')
    def __enter__(self):
        return self
    def __exit__(self, *args):
        self.close()
def resource(client, path):
    response = original(client, path)
    return TracedResponse(response, path) if path.startswith('actions/jobs/') else response
capture.Client.resource_stream = resource
if os.environ.get('EVIDENCE_TEST_CAPTURE_POLICY') == 'changed':
    cli.POLICIES['capture'] = dict(cli.POLICIES['capture'], fixture_revision=2)
raise SystemExit(cli.main(sys.argv[2:]))
'''
            env = {key: value for key, value in os.environ.items() if not key.startswith('GIT_')}
            env.update(PYTHONPATH=str(root / 'scripts'), PATH=str(agent / 'bin') + os.pathsep + os.environ['PATH'],
                       GIT_CONFIG_GLOBAL=os.devnull, GIT_CONFIG_SYSTEM=os.devnull, EVIDENCE_JOB_TRACE=str(trace))
            env.pop('EVIDENCE_TEST_CAPTURE_POLICY', None)
            common = [sys.executable, '-B', '-c', wrapper, str(server.server_port)]

            def invoke(arguments, *, changed=False):
                run_env = dict(env)
                if changed:
                    run_env['EVIDENCE_TEST_CAPTURE_POLICY'] = 'changed'
                return subprocess.run(common + arguments, cwd=root, env=run_env, stdout=subprocess.PIPE,
                                      stderr=subprocess.PIPE, timeout=120, close_fds=True)

            case = agent / 'cases/pr-import'
            command = ['source', '--context', str(request_path), '--case', str(case), '--profile-verifier', str(verifier)]
            imported = invoke(command + ['--import-attempt-logs', endpoint, str(import_path)])
            self.assertEqual(imported.returncode, 0, imported.stderr.decode(errors='replace'))
            self.assertEqual(json.loads(imported.stdout)['attempt_logs_origin'], 'local_operator_import')
            self.assertEqual(counts[log_route], 0)
            observation = case / json.loads((case / 'summary.json').read_bytes())['observation']
            provenance = json.loads((observation / 'attempt-logs-import.json').read_bytes())
            self.assertEqual(provenance['pr_checkout_job_ids'], sorted(prefixes))
            self.assertEqual(provenance['zip_sha256'], hashlib.sha256(routes[log_route]).hexdigest())
            reads = [json.loads(line) for line in trace.read_text().splitlines()]
            self.assertEqual(len(reads), len(prefixes))
            for job_id, expected in prefixes.items():
                path = f'actions/jobs/{job_id}/logs'
                self.assertEqual([item['reads'] for item in reads if item['path'] == path],
                                 [[[len(expected), len(expected)]]])
                self.assertLess(len(expected), 256 * 1024)
                self.assertEqual((observation / f'checkout-log-{job_id}.txt').read_bytes(), expected)
                self.assertIn((prefix + path, 'Bearer fixture-token'), headers)

            import_path.unlink()
            before = dict(counts)
            for args in (['verify', '--case', str(case), '--profile-verifier', str(verifier)],
                         ['status', '--case', str(case)]):
                checked = invoke(args)
                self.assertEqual(checked.returncode, 0, checked.stderr.decode(errors='replace'))
                self.assertEqual(json.loads(checked.stdout)['attempt_logs_origin'], 'local_operator_import')
            self.assertEqual(dict(counts), before)
            resumed = invoke(command + ['--resume'])
            self.assertEqual(resumed.returncode, 0, resumed.stderr.decode(errors='replace'))
            self.assertEqual(json.loads(resumed.stdout)['attempt_logs_origin'], 'local_operator_import')
            self.assertEqual(sum(counts[prefix + f'actions/jobs/{job_id}/logs'] for job_id in prefixes), len(prefixes))

            proof = observation / f'checkout-log-{min(prefixes)}.txt'
            saved_proof = proof.read_bytes()
            proof.write_bytes(saved_proof.replace(b'job 1001', b'job 9001'))
            try:
                rejected = invoke(['verify', '--case', str(case), '--profile-verifier', str(verifier)])
                self.assertEqual(rejected.returncode, 4, rejected.stderr.decode(errors='replace'))
            finally:
                proof.write_bytes(saved_proof)
            summary_path = case / 'summary.json'
            saved_summary = summary_path.read_bytes()
            redirected = json.loads(saved_summary)
            redirected['observation'] = 'raw/unbound'
            shutil.copytree(observation, case / 'raw/unbound')
            (case / 'raw/unbound/attempt-logs-import.json').unlink()
            summary_path.write_bytes(context.canonical(redirected))
            try:
                rejected = invoke(['status', '--case', str(case)])
                self.assertEqual(rejected.returncode, 4, rejected.stderr.decode(errors='replace'))
            finally:
                summary_path.write_bytes(saved_summary)
            recaptured = invoke(command + ['--resume'], changed=True)
            self.assertEqual(recaptured.returncode, 0, recaptured.stderr.decode(errors='replace'))
            self.assertEqual(json.loads(recaptured.stdout)['attempt_logs_origin'], 'local_operator_import')
            self.assertEqual(sum(counts[prefix + f'actions/jobs/{job_id}/logs'] for job_id in prefixes), 2 * len(prefixes))
            self.assertEqual(counts[log_route], 0)

            # A valid archive from another attempt can have the same merge SHA.
            changed = dict(members)
            member = next(name for name in changed if name.startswith('1_'))
            changed[member] = changed[member].replace(b'job 1001', b'job 9001')
            import_path.write_bytes(zip_bytes(changed))
            wrong_case = agent / 'cases/wrong-attempt'
            wrong_command = ['source', '--context', str(request_path), '--case', str(wrong_case),
                             '--profile-verifier', str(verifier)]
            rejected = invoke(wrong_command + ['--import-attempt-logs', endpoint, str(import_path)])
            self.assertEqual(rejected.returncode, 4, rejected.stderr.decode(errors='replace'))
            self.assertNotIn('capture', json.loads((wrong_case / 'summary.json').read_bytes())['receipts'])
            self.assertEqual(counts[log_route], 0)

            import_path.write_bytes(routes[log_route])
            short_route = prefix + f'actions/jobs/{min(prefixes)}/logs'
            remote_log = routes[short_route]
            routes[short_route] = remote_log[:10]
            short_case = agent / 'cases/short-job-log'
            short_command = ['source', '--context', str(request_path), '--case', str(short_case),
                             '--profile-verifier', str(verifier)]
            try:
                interrupted = invoke(short_command + ['--import-attempt-logs', endpoint, str(import_path)])
                self.assertEqual(interrupted.returncode, 3, interrupted.stderr.decode(errors='replace'))
                self.assertNotIn('capture', json.loads((short_case / 'summary.json').read_bytes())['receipts'])
            finally:
                routes[short_route] = remote_log

            ambiguous = dict(members)
            ambiguous[member] += prefixes[min(prefixes)]
            import_path.write_bytes(zip_bytes(ambiguous))
            ambiguous_case = agent / 'cases/ambiguous-checkout'
            ambiguous_command = ['source', '--context', str(request_path), '--case', str(ambiguous_case),
                                 '--profile-verifier', str(verifier)]
            rejected = invoke(ambiguous_command + ['--import-attempt-logs', endpoint, str(import_path)])
            self.assertEqual(rejected.returncode, 4, rejected.stderr.decode(errors='replace'))
            self.assertNotIn('capture', json.loads((ambiguous_case / 'summary.json').read_bytes())['receipts'])

            # A PR captured through the original full-download path needs no import sidecar or job GETs.
            allow_full_logs[0] = True
            jobs_before = sum(counts[prefix + f'actions/jobs/{job_id}/logs'] for job_id in prefixes)
            legacy_case = agent / 'cases/pr-download'
            legacy_command = ['source', '--context', str(request_path), '--case', str(legacy_case),
                              '--profile-verifier', str(verifier)]
            legacy = invoke(legacy_command)
            self.assertEqual(legacy.returncode, 0, legacy.stderr.decode(errors='replace'))
            legacy_observation = legacy_case / json.loads((legacy_case / 'summary.json').read_bytes())['observation']
            self.assertFalse((legacy_observation / 'attempt-logs-import.json').exists())
            legacy_verify = invoke(['verify', '--case', str(legacy_case), '--profile-verifier', str(verifier)])
            self.assertEqual(legacy_verify.returncode, 0, legacy_verify.stderr.decode(errors='replace'))
            self.assertNotIn('attempt_logs_origin', json.loads(legacy_verify.stdout))
            self.assertEqual(counts[log_route], 1)
            self.assertEqual(sum(counts[prefix + f'actions/jobs/{job_id}/logs'] for job_id in prefixes), jobs_before)
        finally:
            server.shutdown()
            server.server_close()
            thread.join(timeout=10)

    def test_source_cli_download_kill_resume_and_offline_verify(self):
        profile = self.directory()
        signed_profile(profile, self.root)
        routes, request, blocked_path = source_fixture(profile)
        inventory_route = '/repos/fixture/example/contents/scripts/required-postgres-tests.json'
        inventory = json.loads(base64.b64decode(json.loads(routes[inventory_route])['content']))
        groups = inventory['groups']
        composed_index, composed_group = next((index, group) for index, group in enumerate(groups, 1)
            if any(test['name'] == 'TestComposedDatabaseNaturalPostgresFailure' for test in group['tests']))
        composed_test = next(test for test in composed_group['tests']
                             if test['name'] == 'TestComposedDatabaseNaturalPostgresFailure')
        optional = composed_test['name'] + '/docker-strict-ssh'
        self.assertFalse(any(optional == path or optional.startswith(path + '/')
                             for path in composed_test['required_paths']))
        with zipfile.ZipFile(io.BytesIO(routes[blocked_path])) as archive:
            replayed = source.replay(archive.read(f'{composed_index:03d}.jsonl'), composed_group)
            summary = json.loads(archive.read(f'{composed_index:03d}.summary.json'))
        self.assertEqual(replayed['optional_skips'], 1)
        self.assertEqual(summary, dict(replayed, exit=0))
        self.assertEqual(replayed['errors'], [])
        entered, release = threading.Event(), threading.Event()
        helper_ready, helper_release = threading.Event(), threading.Event()
        counts = collections.Counter()

        class Handler(http.server.BaseHTTPRequestHandler):
            def log_message(self, *args):
                pass

            def do_GET(self):
                path = urllib.parse.urlsplit(self.path).path
                counts[path] += 1
                if path == '/helper-hold':
                    helper_ready.set()
                    helper_release.wait(30)
                    self.send_response(200)
                    self.send_header('Content-Length', '0')
                    self.end_headers()
                    return
                data = routes.get(path)
                if data is None:
                    self.send_error(404)
                    return
                self.send_response(200)
                self.send_header('Content-Length', str(len(data)))
                self.end_headers()
                if path == blocked_path and counts[path] == 1:
                    self.wfile.write(data[:4096])
                    self.wfile.flush()
                    entered.set()
                    release.wait(30)
                    try:
                        self.wfile.write(data[4096:])
                    except (BrokenPipeError, ConnectionResetError):
                        pass
                else:
                    self.wfile.write(data)

        server = http.server.ThreadingHTTPServer(('127.0.0.1', 0), Handler)
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()
        root = self.directory()
        try:
            prepare_checkout(root)
            agent = root / '.tmp/agent'
            (agent / 'cases').mkdir(parents=True)
            (agent / 'bin').mkdir()
            verifier = agent / 'bin/verify-ci-profile'
            shutil.copy2(VERIFIER, verifier)
            verifier.chmod(0o700)
            gh = agent / 'bin/gh'
            gh.write_text('#!/bin/sh\nprintf "fixture-token\\n"\n')
            gh.chmod(0o700)
            request_path = agent / 'request.json'
            request_path.write_bytes(context.canonical(request))
            case = agent / 'cases/source'
            wrapper = '''import http.client, os, signal, sys, urllib.parse, urllib.request
port = int(sys.argv[1])
real_opener = urllib.request.build_opener
class LocalConnection(http.client.HTTPConnection):
    def __init__(self, host, timeout=None, **kwargs):
        super().__init__("127.0.0.1", port, timeout=timeout)
http.client.HTTPSConnection = LocalConnection
class Opener:
    def open(self, request, timeout=None):
        url = request.full_url if hasattr(request, "full_url") else request
        parts = urllib.parse.urlsplit(url)
        target = "http://127.0.0.1:" + str(port) + parts.path + (("?" + parts.query) if parts.query else "")
        return real_opener().open(target, timeout=timeout)
urllib.request.build_opener = lambda *handlers: Opener()
from ci_evidence import capture, cli, store
if os.environ.get("EVIDENCE_TEST_POLICY") == "changed":
    cli.POLICIES["verify"] = dict(cli.POLICIES["verify"], fixture_revision=2)
if os.environ.get("EVIDENCE_TEST_CAPTURE_POLICY") == "changed":
    cli.POLICIES["capture"] = dict(cli.POLICIES["capture"], fixture_revision=2)
mode = os.environ.get("EVIDENCE_TEST_KILL", "")
def kill():
    os.kill(os.getpid(), signal.SIGKILL)
if mode == "published-zip":
    original = capture.publish_bytes
    def capture_hook(path, data, **kwargs):
        if str(path).endswith("/artifacts/2002.json"):
            kill()
        return original(path, data, **kwargs)
    capture.publish_bytes = capture_hook
if mode == "verified":
    original_verify = cli.verify_observation
    def verify_hook(*args, **kwargs):
        value = original_verify(*args, **kwargs)
        kill()
        return value
    cli.verify_observation = verify_hook
if mode == "final-get":
    original_final = cli.final_authority
    def final_hook(*args, **kwargs):
        value = original_final(*args, **kwargs)
        kill()
        return value
    cli.final_authority = final_hook
if mode in ("current-before", "current-after"):
    original_publish = store.publish_bytes
    def pointer_hook(path, data, **kwargs):
        if str(path).endswith("/current-evidence.json"):
            if mode == "current-before":
                kill()
            value = original_publish(path, data, **kwargs)
            kill()
            return value
        return original_publish(path, data, **kwargs)
    store.publish_bytes = pointer_hook
if os.environ.get("EVIDENCE_TEST_PUBLICATION_DRIFT"):
    original_publish = store.publish_bytes
    def drift_hook(path, data, **kwargs):
        result = original_publish(path, data, **kwargs)
        if str(path).endswith("/verification.json"):
            if os.environ["EVIDENCE_TEST_PUBLICATION_DRIFT"] == "binary":
                binary = sys.argv[sys.argv.index("--profile-verifier") + 1]
                replacement = binary + ".replacement"
                with open(binary, "rb") as original, open(replacement, "wb") as changed:
                    changed.write(original.read() + b"\\0")
                os.chmod(replacement, 0o700)
                os.replace(replacement, binary)
            else:
                cli.POLICIES["verify"] = dict(cli.POLICIES["verify"], publication_drift=2)
        return result
    store.publish_bytes = drift_hook
raise SystemExit(cli.main(sys.argv[2:]))
'''
            env = {key: value for key, value in os.environ.items() if not key.startswith('GIT_')}
            env.update(PYTHONPATH=str(root / 'scripts'), PATH=str(agent / 'bin') + os.pathsep + os.environ['PATH'],
                       GIT_CONFIG_GLOBAL=os.devnull, GIT_CONFIG_SYSTEM=os.devnull)
            env.pop('GOFLAGS', None)
            env.pop('EVIDENCE_TEST_KILL', None)
            env.pop('EVIDENCE_TEST_POLICY', None)
            env.pop('EVIDENCE_TEST_PUBLICATION_DRIFT', None)
            env.pop('EVIDENCE_TEST_CAPTURE_POLICY', None)
            common = [sys.executable, '-B', '-c', wrapper, str(server.server_port)]
            command = ['source', '--context', str(request_path), '--case', str(case), '--profile-verifier', str(verifier)]
            process = subprocess.Popen(common + command + ['--make-current'], cwd=root, env=env,
                                       stdout=subprocess.PIPE, stderr=subprocess.PIPE)
            try:
                if not entered.wait(30):
                    out, err = process.communicate(timeout=10)
                    self.fail('download boundary not reached: ' + out.decode() + err.decode())
                process.kill()
                process.communicate(timeout=10)
            finally:
                release.set()
                if process.poll() is None:
                    process.kill()
                    process.communicate(timeout=10)
            invocations = list((case / 'invocations').glob('*/command.json'))
            self.assertEqual(len(invocations), 1)
            self.assertIsNone(json.loads(invocations[0].read_bytes())['exit'])
            original_command = invocations[0].read_bytes()
            completed = subprocess.run(common + command + ['--resume'], cwd=root, env=env,
                                       stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=120, close_fds=True)
            self.assertEqual(completed.returncode, 0, completed.stderr.decode(errors='replace'))
            self.assertEqual(json.loads(completed.stdout)['state'], 'complete')
            self.assertEqual(invocations[0].read_bytes(), original_command)
            sidecars = list(invocations[0].parent.glob('interruption-*.json'))
            self.assertEqual(len(sidecars), 1)
            interruption = json.loads(sidecars[0].read_bytes())
            self.assertEqual(interruption['invocation'], invocations[0].parent.name)
            self.assertEqual(interruption['command_sha256'], hashlib.sha256(original_command).hexdigest())
            self.assertIsNone(interruption['actual_exit'])
            self.assertIsNone(interruption['ended_at'])
            resumed_command = case / 'invocations' / interruption['recovery_invocation'] / 'command.json'
            self.assertEqual(json.loads(resumed_command.read_bytes())['exit'], 0)
            self.assertEqual(counts[blocked_path], 2)
            self.assertEqual(counts['/repos/fixture/example/actions/artifacts/2001/zip'], 1)
            before = dict(counts)
            files_before = {path.relative_to(case).as_posix(): hashlib.sha256(path.read_bytes()).hexdigest()
                            for path in case.rglob('*') if path.is_file()}
            expired = {key: routes.pop(key) for key in list(routes) if '/actions/artifacts/' in key}
            try:
                offline = subprocess.run(common + ['verify', '--case', str(case), '--profile-verifier', str(verifier)],
                                         cwd=root, env=env, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                                         timeout=60, close_fds=True)
            finally:
                routes.update(expired)
            self.assertEqual(offline.returncode, 0, offline.stderr.decode(errors='replace'))
            self.assertEqual(json.loads(offline.stdout)['verification'], 'passed')
            legacy_summary = json.loads((case / 'summary.json').read_bytes())
            legacy_verification = json.loads((case / legacy_summary['verification_path']).read_bytes())
            self.assertEqual(legacy_verification['jobs'], 15)
            for item in legacy_verification['architecture']:
                self.assertNotIn('Require shared scanner definition input', item['steps'])
                self.assertNotIn('Smoke test bundled scanner', item['steps'])
            self.assertEqual(dict(counts), before)
            self.assertEqual({path.relative_to(case).as_posix(): hashlib.sha256(path.read_bytes()).hexdigest()
                              for path in case.rglob('*') if path.is_file()}, files_before)
            # The run's authenticated workflow, not its uploaded summary, sets the count.
            workflow = (ROOT / '.github/workflows/ci.yml').read_bytes()
            bad_workflows = (
                workflow.replace(b"'153'", b'153'),
                workflow.replace(b"          XIRANG_DEFAULT_BROWSER_CASES: '153'\n",
                                 b"          XIRANG_DEFAULT_BROWSER_CASES: '153'\n" * 2),
                workflow.replace(b"        env:\n          XIRANG_DEFAULT_BROWSER_CASES: '153'\n",
                                 b"        run: echo misplaced\n          XIRANG_DEFAULT_BROWSER_CASES: '153'\n"),
                workflow.replace(b'  frontend:\n', b'  backend:\n'),
                workflow.replace(b"'32'", b'32'),
                workflow.replace(b"          XIRANG_REAL_BROWSER_CASES: '32'\n",
                                 b"          XIRANG_REAL_BROWSER_CASES: '32'\n" * 2),
                workflow.replace(b"        env:\n          XIRANG_REAL_BROWSER_CASES: '32'\n",
                                 b"        run: echo misplaced\n          XIRANG_REAL_BROWSER_CASES: '32'\n"),
                workflow.replace(b"          XIRANG_REAL_BROWSER_CASES: '32'\n",
                                 b"          XIRANG_REAL_BROWSER_CASES: '0'\n"),
            )
            old_workflow = workflow.replace(b"XIRANG_DEFAULT_BROWSER_CASES: '153'", b"XIRANG_DEFAULT_BROWSER_CASES: '105'")
            old_workflow = old_workflow.replace(
                b"        env:\n          XIRANG_REAL_BROWSER_CASES: '32'\n        run: |\n"
                b"          env -u NODE_ENV npm run e2e:evidence -- --config=playwright.real-backend.config.ts --output=.tmp/agent/e2e-real-backend\n"
                b"          node --input-type=module <<'NODE'\n"
                b"          import assert from 'node:assert/strict';\n"
                b"          import { readFileSync } from 'node:fs';\n"
                b"          const { evidence } = JSON.parse(readFileSync('../.tmp/agent/e2e-real-backend/summary.json', 'utf8'));\n"
                b"          const expected = Number(process.env.XIRANG_REAL_BROWSER_CASES);\n"
                b"          assert.equal(evidence.collected.total, expected);\n"
                b"          assert.equal(evidence.selected.total, expected);\n"
                b"          assert.equal(evidence.first.passed, expected);\n"
                b"          NODE\n",
                b"        run: env -u NODE_ENV npm run e2e:evidence -- --config=playwright.real-backend.config.ts --output=.tmp/agent/e2e-real-backend\n")
            original_routes, original_request, original_counts = dict(routes), request_path.read_bytes(), counts.copy()
            try:
                for label, browser_count, real_count, candidate_workflow, accepted in (
                    ('new-153', 153, 32, workflow, True),
                    ('new-153-pending', 153, 32, workflow, True),
                    ('new-105', 105, 32, workflow, False),
                    ('new-real-31', 153, 31, workflow, False),
                    ('new-real-33', 153, 33, workflow, False),
                    ('old-105', 105, 31, old_workflow, True),
                    ('old-105-real-32', 105, 32, old_workflow, False),
                    ('old-88', 88, 31, b'fixture workflow\n', False),
                    *((f'invalid-{index}', 153, 32, invalid, False)
                      for index, invalid in enumerate(bad_workflows)),
                ):
                    with self.subTest(browser_inventory=label):
                        candidate_routes, candidate_request, _ = source_fixture(
                            profile, browser_count=browser_count, real_browser_count=real_count, workflow=candidate_workflow,
                            fixture_workflow=workflow if label == 'invalid-3' else None,
                            security_pending=label == 'new-153-pending')
                        if label == 'new-153':
                            modern_routes, modern_request = dict(candidate_routes), candidate_request
                        routes.clear()
                        routes.update(candidate_routes)
                        request_path.write_bytes(context.canonical(candidate_request))
                        target = agent / 'cases' / label
                        cmd = ['source', '--context', str(request_path), '--case', str(target),
                               '--profile-verifier', str(verifier)]
                        result = subprocess.run(common + cmd, cwd=root, env=env, stdout=subprocess.PIPE,
                                                stderr=subprocess.PIPE, timeout=120, close_fds=True)
                        if accepted:
                            self.assertEqual(result.returncode, 0, result.stderr.decode(errors='replace'))
                            before = dict(counts)
                            replay = subprocess.run(common + ['verify', '--case', str(target),
                                '--profile-verifier', str(verifier)], cwd=root, env=env,
                                stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=60, close_fds=True)
                            self.assertEqual(replay.returncode, 0, replay.stderr.decode(errors='replace'))
                            self.assertEqual(dict(counts), before)
                            summary = json.loads((target / 'summary.json').read_bytes())
                            verification = json.loads((target / summary['verification_path']).read_bytes())
                            self.assertEqual(verification['jobs'], (22 if source.workflow_has_backend_shards(workflow) else
                                             19 if source.workflow_has_shards(workflow) else 16) +
                                             int(source.ci_attempt.has_gate(workflow)))
                            self.assertIn('verify', summary['receipts'])
                            self.assertIn('Scanner Definitions',
                                          {item['job'] for item in verification['checkout_logs']})
                            for arch in ('amd64', 'arm64'):
                                docker = next(item for item in verification['architecture']
                                              if item['job'] == f'Docker Build ({arch})')
                                self.assertIn('Require shared scanner definition input', docker['steps'])
                                self.assertIn('Smoke test bundled scanner', docker['steps'])
                                if source.workflow_has_image_security(workflow):
                                    worker = next(item for item in verification['architecture']
                                                  if item['job'] == f'Asset Worker Build & Scan ({arch})')
                                    expected_security = 'development_pending' if label == 'new-153-pending' else 'strict'
                                    self.assertEqual(docker['image_security'], expected_security)
                                    self.assertEqual(worker['image_security'], expected_security)
                            if label in ('new-153-pending', 'old-105'):
                                self.assertTrue(source.workflow_has_image_security(workflow))
                                self.assertTrue(source.ci_attempt.has_gate(workflow))
                                self.assertIn(source.ci_attempt.GATE,
                                              {item['job'] for item in verification['checkout_logs']})
                                continue
                            observation = target / summary['observation']
                            jobs_path = observation / 'jobs.json'
                            original_jobs = jobs_path.read_bytes()
                            try:
                                for job_name, step_name in (
                                    ('Scanner Definitions', 'Select signed scanner definitions'),
                                    *((f'Docker Build ({arch})', step)
                                      for arch in ('amd64', 'arm64')
                                      for step in ('Require shared scanner definition input',
                                                   'Smoke test bundled scanner')),
                                ):
                                    for outcome in ('missing', 'skipped', 'failure', 'duplicate'):
                                        with self.subTest(job=job_name, step=step_name, outcome=outcome):
                                            pages = json.loads(original_jobs)
                                            job = next(job for page in pages for job in page['jobs']
                                                       if job['name'] == job_name)
                                            step = next(step for step in job['steps'] if step['name'] == step_name)
                                            if outcome == 'missing':
                                                job['steps'].remove(step)
                                            elif outcome == 'duplicate':
                                                job['steps'].append(dict(step))
                                            else:
                                                step['conclusion'] = outcome
                                            jobs_path.write_bytes(context.canonical(pages))
                                            with self.assertRaises(RuntimeError):
                                                source.verify_source(candidate_request, target, observation, verifier)
                                if source.workflow_has_image_security(workflow):
                                    security_names = ('Evaluate image security', 'Record image security evidence',
                                                      'Confirm strict image security', 'Report upstream pending')
                                    for job_name in (f'{kind} ({arch})' for arch in ('amd64', 'arm64')
                                                     for kind in ('Docker Build', 'Asset Worker Build & Scan')):
                                        for step_name in security_names:
                                            for outcome in ('missing', 'duplicate', 'failure', 'in_progress'):
                                                with self.subTest(job=job_name, step=step_name, outcome=outcome):
                                                    pages = json.loads(original_jobs)
                                                    job = next(job for page in pages for job in page['jobs']
                                                               if job['name'] == job_name)
                                                    step = next(step for step in job['steps'] if step['name'] == step_name)
                                                    if outcome == 'missing':
                                                        job['steps'].remove(step)
                                                    elif outcome == 'duplicate':
                                                        job['steps'].append(dict(step))
                                                    elif outcome == 'in_progress':
                                                        step.update(status='in_progress', conclusion=None)
                                                    else:
                                                        step['conclusion'] = 'failure'
                                                    jobs_path.write_bytes(context.canonical(pages))
                                                    with self.assertRaises(RuntimeError):
                                                        source.verify_source(candidate_request, target, observation, verifier)
                                    pages = json.loads(original_jobs)
                                    job = next(job for page in pages for job in page['jobs']
                                               if job['name'] == 'Docker Build (amd64)')
                                    next(step for step in job['steps'] if step['name'] ==
                                         'Confirm strict image security')['conclusion'] = 'skipped'
                                    next(step for step in job['steps'] if step['name'] ==
                                         'Report upstream pending')['conclusion'] = 'success'
                                    jobs_path.write_bytes(context.canonical(pages))
                                    replayed = source.verify_source(candidate_request, target, observation, verifier)
                                    decision = next(item for item in replayed['architecture'] if item['job'] == job['name'])
                                    self.assertEqual(decision['image_security'], 'development_pending')
                            finally:
                                jobs_path.write_bytes(original_jobs)
                        else:
                            self.assertEqual(result.returncode, 5, result.stderr.decode(errors='replace'))
                            self.assertIn('E_VERIFY', result.stderr.decode(errors='replace'))
                            self.assertNotIn('verify', json.loads((target / 'summary.json').read_bytes())['receipts'])
            finally:
                routes.clear()
                routes.update(original_routes)
                request_path.write_bytes(original_request)
                counts.clear()
                counts.update(original_counts)
            # Import the same attempt through the public CLI, without using the log endpoint.
            endpoint = 'repos/fixture/example/actions/runs/123/attempts/1/logs'
            log_route = '/' + endpoint
            imported_path = agent / 'attempt-logs.zip'
            imported_path.write_bytes(routes[log_route])
            imported_case = agent / 'cases/imported'
            imported_command = ['source', '--context', str(request_path), '--case', str(imported_case),
                                '--profile-verifier', str(verifier)]
            import_args = ['--import-attempt-logs', endpoint, str(imported_path)]
            before_logs = counts[log_route]
            imported = subprocess.run(common + imported_command + import_args, cwd=root, env=env,
                                      stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=120, close_fds=True)
            self.assertEqual(imported.returncode, 0, imported.stderr.decode(errors='replace'))
            self.assertEqual(json.loads(imported.stdout)['attempt_logs_origin'], 'local_operator_import')
            self.assertNotIn(str(imported_path), imported.stdout.decode())
            self.assertEqual(counts[log_route], before_logs)
            imported_summary = json.loads((imported_case / 'summary.json').read_bytes())
            imported_observation = imported_case / imported_summary['observation']
            provenance = json.loads((imported_observation / 'attempt-logs-import.json').read_bytes())
            self.assertEqual(provenance, {'schema_version': 1, 'origin': 'local_operator_import',
                'endpoint': endpoint, 'context_sha256': imported_summary['context_sha256'],
                'zip_sha256': hashlib.sha256(routes[log_route]).hexdigest()})
            # A stale or unreferenced published capture must survive an explicit replacement attempt.
            summary_path = imported_case / 'summary.json'
            original_summary = summary_path.read_bytes()
            original_receipts = {path: path.read_bytes() for path in (imported_case / 'receipts').iterdir()}
            original_logs = (imported_observation / 'original-logs.zip').read_bytes()
            with zipfile.ZipFile(imported_path, 'a') as archive:
                archive.writestr('alternate.txt', 'Valid alternate ZIP')
            changed_env = dict(env, EVIDENCE_TEST_CAPTURE_POLICY='changed')
            unreferenced = dict(imported_summary, receipts={}, state='incomplete')
            try:
                for summary_bytes in (original_summary, context.canonical(unreferenced)):
                    summary_path.write_bytes(summary_bytes)
                    refused = subprocess.run(common + imported_command + ['--resume'] + import_args,
                                             cwd=root, env=changed_env, stdout=subprocess.PIPE,
                                             stderr=subprocess.PIPE, timeout=60, close_fds=True)
                    self.assertEqual(refused.returncode, 2, refused.stderr.decode(errors='replace'))
                    self.assertEqual(summary_path.read_bytes(), summary_bytes)
                    self.assertEqual({path: path.read_bytes() for path in (imported_case / 'receipts').iterdir()},
                                     original_receipts)
                    self.assertEqual((imported_observation / 'original-logs.zip').read_bytes(), original_logs)
            finally:
                summary_path.write_bytes(original_summary)
            imported_path.unlink()
            for operation in (['verify', '--case', str(imported_case), '--profile-verifier', str(verifier)],
                              ['status', '--case', str(imported_case)], imported_command + ['--resume']):
                checked = subprocess.run(common + operation, cwd=root, env=env, stdout=subprocess.PIPE,
                                         stderr=subprocess.PIPE, timeout=120, close_fds=True)
                self.assertEqual(checked.returncode, 0, checked.stderr.decode(errors='replace'))
                self.assertEqual(json.loads(checked.stdout)['attempt_logs_origin'], 'local_operator_import')
            self.assertEqual(counts[log_route], before_logs)
            recaptured = subprocess.run(common + imported_command + ['--resume'], cwd=root, env=changed_env,
                                        stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=120, close_fds=True)
            self.assertEqual(recaptured.returncode, 0, recaptured.stderr.decode(errors='replace'))
            self.assertEqual(json.loads(recaptured.stdout)['attempt_logs_origin'], 'local_operator_import')
            self.assertEqual(counts[log_route], before_logs)
            # A summary cannot redirect verification to an unbound observation.
            saved_summary = (imported_case / 'summary.json').read_bytes()
            redirected = json.loads(saved_summary)
            redirected['observation'] = 'raw/unbound'
            shutil.copytree(imported_case / json.loads(saved_summary)['observation'], imported_case / 'raw/unbound')
            (imported_case / 'summary.json').write_bytes(context.canonical(redirected))
            try:
                for operation in (['verify', '--case', str(imported_case), '--profile-verifier', str(verifier)],
                                  ['status', '--case', str(imported_case)], imported_command + ['--resume']):
                    checked = subprocess.run(common + operation, cwd=root, env=changed_env, stdout=subprocess.PIPE,
                                             stderr=subprocess.PIPE, timeout=120, close_fds=True)
                    self.assertEqual(checked.returncode, 4, checked.stderr.decode(errors='replace'))
            finally:
                (imported_case / 'summary.json').write_bytes(saved_summary)
            # Validate every member's CRC, including members unrelated to checkout.
            with zipfile.ZipFile(io.BytesIO(routes[log_route])) as archive:
                members = {name: archive.read(name) for name in archive.namelist()}
            members['unrelated.txt'] = b'unrelated log member'
            corrupt = bytearray(zip_bytes(members))
            corrupt[corrupt.index(b'unrelated log member')] ^= 1
            imported_path.write_bytes(corrupt)
            bad_case = agent / 'cases/bad-import'
            bad_command = ['source', '--context', str(request_path), '--case', str(bad_case),
                           '--profile-verifier', str(verifier)]
            bad = subprocess.run(common + bad_command + import_args, cwd=root, env=env, stdout=subprocess.PIPE,
                                 stderr=subprocess.PIPE, timeout=120, close_fds=True)
            self.assertEqual(bad.returncode, 4, bad.stderr.decode(errors='replace'))
            self.assertNotIn('capture', json.loads((bad_case / 'summary.json').read_bytes())['receipts'])
            imported_path.write_bytes(routes[log_route])
            mismatch = subprocess.run(common + bad_command + ['--resume', '--import-attempt-logs',
                                      '/' + endpoint, str(imported_path)], cwd=root, env=env,
                                      stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=60, close_fds=True)
            self.assertEqual(mismatch.returncode, 2)
            linked = agent / 'linked-attempt-logs.zip'
            linked.symlink_to(imported_path)
            owned = bad_case / 'operator-logs.zip'
            owned.write_bytes(routes[log_route])
            for rejected_path in (linked, owned):
                rejected = subprocess.run(common + bad_command + ['--resume', '--import-attempt-logs',
                                          endpoint, str(rejected_path)], cwd=root, env=env,
                                          stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=60, close_fds=True)
                self.assertEqual(rejected.returncode, 2)
            member = next(iter(members))
            members.pop('unrelated.txt')
            members[member] = members[member].replace(b'a' * 40, b'b' * 40)
            imported_path.write_bytes(zip_bytes(members))
            wrong_checkout = subprocess.run(common + bad_command + ['--resume'] + import_args, cwd=root, env=env,
                                            stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=120, close_fds=True)
            self.assertEqual(wrong_checkout.returncode, 4, wrong_checkout.stderr.decode(errors='replace'))
            self.assertNotIn('capture', json.loads((bad_case / 'summary.json').read_bytes())['receipts'])
            imported_path.write_bytes(routes[log_route])
            recovered = subprocess.run(common + bad_command + ['--resume'] + import_args, cwd=root, env=env,
                                       stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=120, close_fds=True)
            self.assertEqual(recovered.returncode, 0, recovered.stderr.decode(errors='replace'))
            self.assertEqual(json.loads(recovered.stdout)['attempt_logs_origin'], 'local_operator_import')
            self.assertEqual(counts[log_route], before_logs)
            module = root / 'scripts/ci_evidence/source.py'
            original_module = module.read_bytes()
            # Reconstruct the previous source verifier at the copied-tool boundary.
            # Its fixed-count verifier rejects this fixture after acquisition, so a
            # resume under the new verifier must reuse both upstream receipts.
            current_text = original_module.decode()
            before_helper, remainder = current_text.split('    def verify_inventory():\n', 1)
            _, after_helper = remainder.split('    pg = verify_inventory()\n', 1)
            previous_text = before_helper + '    pg = verify_postgres(inventory, pg_raw)\n' + after_helper
            before_workflow, remaining = previous_text.split('    workflow = verify_saved_contents(', 1)
            _, after_workflow = remaining.split('    inventory = json.loads(verify_saved_contents(', 1)
            previous_text = (before_workflow +
                "    verify_saved_contents(observation, repo, context['workflow_head_sha'], '.github/workflows/ci.yml',\n"
                "                          'workflow.yml', expected_blob=context['workflow_blob'])\n"
                "    verify_saved_contents(observation, repo, record['workflow_sha'], '.github/workflows/ci.yml',\n"
                "                          'record-workflow.yml', expected_blob=context['workflow_blob'])\n"
                '    inventory = json.loads(verify_saved_contents(' + after_workflow)
            before_browser, remaining = previous_text.split('    for name, (producer, members) in ARTIFACTS.items():\n', 1)
            _, after_browser = remaining.split("        if name.startswith('asset-worker-runtime-closure-'):\n", 1)
            previous_text = (before_browser +
                '    for name, (producer, _) in ARTIFACTS.items():\n'
                '        raw = artifact(name, producer, UPLOAD_STEPS[producer])\n'
                "        browsers.extend(verify_browser_artifact(name, raw, source['checkout_sha']))\n"
                "        if name.startswith('asset-worker-runtime-closure-'):\n" + after_browser)
            previous_dir = self.directory()
            previous_module = previous_dir / 'source.py'
            previous_module.write_text(previous_text)
            for kind in ('source', 'snapshot'):
                for stage in ('capture', 'authenticate'):
                    with self.subTest(identity_kind=kind, identity_stage=stage):
                        self.assertEqual(capture.projected_module(previous_module, stage, kind),
                                         capture.projected_module(module, stage, kind))
            self.assertNotEqual(hashlib.sha256(previous_text.encode()).digest(),
                                hashlib.sha256(original_module).digest())
            previous_case = agent / 'cases/previous-source-verifier'
            previous_command = ['source', '--context', str(request_path), '--case', str(previous_case),
                                '--profile-verifier', str(verifier)]
            module.write_text(previous_text)
            try:
                rejected = subprocess.run(common + previous_command, cwd=root, env=env,
                                          stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=120, close_fds=True)
                self.assertNotEqual(rejected.returncode, 0)
                previous_summary = json.loads((previous_case / 'summary.json').read_bytes())
                previous_refs = previous_summary['receipts']
                self.assertIn('capture', previous_refs)
                self.assertIn('authenticate', previous_refs)
                self.assertNotIn('verify', previous_refs)
                previous_downloads = {key: value for key, value in counts.items() if '/actions/artifacts/' in key}
            finally:
                module.write_bytes(original_module)
            resumed = subprocess.run(common + previous_command + ['--resume'], cwd=root, env=env,
                                     stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=120, close_fds=True)
            self.assertEqual(resumed.returncode, 0, resumed.stderr.decode(errors='replace'))
            updated_refs = json.loads((previous_case / 'summary.json').read_bytes())['receipts']
            self.assertEqual(updated_refs['capture'], previous_refs['capture'])
            self.assertEqual(updated_refs['authenticate'], previous_refs['authenticate'])
            self.assertIn('verify', updated_refs)
            self.assertEqual({key: value for key, value in counts.items() if '/actions/artifacts/' in key},
                             previous_downloads)
            before = dict(counts)
            original_summary = (case / 'summary.json').read_bytes()
            module.write_bytes(original_module + b'\n# fixture dirty verifier\n')
            try:
                readonly = subprocess.run(common + ['verify', '--case', str(case), '--profile-verifier', str(verifier)],
                                          cwd=root, env=env, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                                          timeout=60, close_fds=True)
                self.assertEqual(readonly.returncode, 6)
                self.assertEqual(json.loads(readonly.stdout)['verification'], 'passed')
                self.assertEqual((case / 'summary.json').read_bytes(), original_summary)
                self.assertEqual(dict(counts), before)
            finally:
                module.write_bytes(original_module)
            # A committed comment leaves the AST projection unchanged but changes adoption identity.
            module.write_bytes(original_module + b'\n# committed fixture drift\n')
            git_env = dict(env, GIT_AUTHOR_NAME='Fixture', GIT_AUTHOR_EMAIL='fixture@example.invalid',
                           GIT_COMMITTER_NAME='Fixture', GIT_COMMITTER_EMAIL='fixture@example.invalid')
            def commit_module(message):
                subprocess.run(['git', 'add', '--', 'scripts/ci_evidence/source.py'], cwd=root, env=git_env,
                               check=True, stdout=subprocess.PIPE, stderr=subprocess.PIPE, close_fds=True)
                subprocess.run(['git', 'commit', '--quiet', '-m', message], cwd=root, env=git_env,
                               check=True, stdout=subprocess.PIPE, stderr=subprocess.PIPE, close_fds=True)
            commit_module('fixture tool drift')
            try:
                stale_committed = subprocess.run(common + ['status', '--case', str(case)], cwd=root, env=env,
                                                  stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=30, close_fds=True)
                self.assertEqual(stale_committed.returncode, 0)
                self.assertEqual(json.loads(stale_committed.stdout)['state'], 'stale')
            finally:
                module.write_bytes(original_module)
                commit_module('restore fixture tool')
            # Keep the historical source case above for offline replay; use the
            # separately captured current topology for live eligibility checks.
            self.assertEqual(json.loads(completed.stdout)['verification'], 'passed')
            self.assertEqual(json.loads(completed.stdout)['live_eligibility'], 'blocked')
            routes.clear()
            routes.update(modern_routes)
            request_path.write_bytes(context.canonical(modern_request))
            case = agent / 'cases/new-153'
            command = ['source', '--context', str(request_path), '--case', str(case),
                       '--profile-verifier', str(verifier)]
            completed = subprocess.run(common + command + ['--resume'], cwd=root, env=env,
                                       stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=120, close_fds=True)
            self.assertEqual(completed.returncode, 0, completed.stderr.decode(errors='replace'))
            protected = '/repos/fixture/example/branches/main/protection'
            branch = '/repos/fixture/example/branches/main'
            self.ignored_nested_checkout(root)
            index_before = (root / '.git/index').read_bytes()
            files_before_refresh = {path.relative_to(case).as_posix(): path.read_bytes()
                                    for path in case.rglob('*') if path.is_file()}
            live = subprocess.run(common + ['status', '--case', str(case), '--refresh'], cwd=root, env=env,
                                  stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=60, close_fds=True)
            self.assertEqual(live.returncode, 0)
            self.assertEqual((json.loads(live.stdout)['state'], json.loads(live.stdout)['verification'],
                              json.loads(live.stdout)['live_eligibility']),
                             ('complete', 'passed', 'eligible_at_observation'))
            self.assertEqual((root / '.git/index').read_bytes(), index_before)
            self.assertEqual({path.relative_to(case).as_posix(): path.read_bytes()
                              for path in case.rglob('*') if path.is_file()}, files_before_refresh)
            self.assertEqual(json.loads(completed.stdout)['live_eligibility'], 'eligible_at_observation')
            original_protection = routes[protected]
            altered = json.loads(original_protection)
            altered['required_status_checks']['checks'][0]['app_id'] = 1
            routes[protected] = context.canonical(altered)
            try:
                blocked = subprocess.run(common + ['status', '--case', str(case), '--refresh'], cwd=root, env=env,
                                         stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=60, close_fds=True)
                self.assertEqual(json.loads(blocked.stdout)['live_eligibility'], 'blocked')
                collected_blocked = subprocess.run(common + command + ['--resume'], cwd=root, env=env,
                                                   stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=120, close_fds=True)
                self.assertEqual(collected_blocked.returncode, 0, collected_blocked.stderr.decode(errors='replace'))
                self.assertEqual((json.loads(collected_blocked.stdout)['state'], json.loads(collected_blocked.stdout)['live_eligibility']),
                                 ('complete', 'blocked'))
            finally:
                routes[protected] = original_protection
            del routes[protected]
            try:
                collected_unknown = subprocess.run(common + command + ['--resume'], cwd=root, env=env,
                                                   stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=120, close_fds=True)
                self.assertEqual(collected_unknown.returncode, 0, collected_unknown.stderr.decode(errors='replace'))
                self.assertEqual((json.loads(collected_unknown.stdout)['state'], json.loads(collected_unknown.stdout)['live_eligibility']),
                                 ('complete', 'unknown'))
            finally:
                routes[protected] = original_protection
            run_route = '/repos/fixture/example/actions/runs/123'
            original_run = routes[run_route]
            failed_run = json.loads(original_run)
            failed_run['conclusion'] = 'failure'
            routes[run_route] = context.canonical(failed_run)
            try:
                protection_reads = counts[protected]
                blocked = subprocess.run(common + ['status', '--case', str(case), '--refresh'], cwd=root, env=env,
                                         stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=60, close_fds=True)
                self.assertEqual(json.loads(blocked.stdout)['live_eligibility'], 'blocked')
                self.assertGreater(counts[protected], protection_reads)
            finally:
                routes[run_route] = original_run
            original_branch = routes[branch]
            routes[branch] = context.canonical({'commit': {'sha': 'c' * 40}})
            try:
                drift = subprocess.run(common + ['status', '--case', str(case), '--refresh'], cwd=root, env=env,
                                       stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=60, close_fds=True)
                self.assertEqual(json.loads(drift.stdout)['state'], 'stale')
            finally:
                routes[branch] = original_branch
            routes.clear()
            routes.update(original_routes)
            request_path.write_bytes(original_request)
            case = agent / 'cases/source'
            command = ['source', '--context', str(request_path), '--case', str(case),
                       '--profile-verifier', str(verifier)]
            summary_before = json.loads((case / 'summary.json').read_bytes())
            old_receipts = set((case / 'receipts').iterdir())
            with verifier.open('ab') as binary:
                binary.write(b'\0')
            stale = subprocess.run(common + ['status', '--case', str(case)], cwd=root, env=env,
                                   stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=30, close_fds=True)
            self.assertEqual(stale.returncode, 0, stale.stderr.decode(errors='replace'))
            self.assertEqual(json.loads(stale.stdout)['state'], 'stale')
            artifact_counts = {path: count for path, count in counts.items() if '/actions/artifacts/' in path}
            reverified = subprocess.run(common + command + ['--resume'], cwd=root, env=env,
                                       stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=120, close_fds=True)
            self.assertEqual(reverified.returncode, 0, reverified.stderr.decode(errors='replace'))
            self.assertEqual({path: count for path, count in counts.items() if '/actions/artifacts/' in path}, artifact_counts)
            summary_after = json.loads((case / 'summary.json').read_bytes())
            self.assertEqual(summary_before['receipts']['capture'], summary_after['receipts']['capture'])
            self.assertEqual(summary_before['receipts']['authenticate'], summary_after['receipts']['authenticate'])
            self.assertNotEqual(summary_before['receipts']['verify'], summary_after['receipts']['verify'])
            self.assertTrue(old_receipts.issubset(set((case / 'receipts').iterdir())))
            baseline = json.loads((case / 'summary.json').read_bytes())
            old_receipts = set((case / 'receipts').iterdir())
            policy_env = dict(env, EVIDENCE_TEST_POLICY='changed')
            artifact_counts = {path: count for path, count in counts.items() if '/actions/artifacts/' in path}
            policy_resume = subprocess.run(common + command + ['--resume'], cwd=root, env=policy_env,
                                           stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=120, close_fds=True)
            self.assertEqual(policy_resume.returncode, 0, policy_resume.stderr.decode(errors='replace'))
            self.assertEqual({path: count for path, count in counts.items() if '/actions/artifacts/' in path}, artifact_counts)
            updated = json.loads((case / 'summary.json').read_bytes())
            self.assertEqual(baseline['receipts']['capture'], updated['receipts']['capture'])
            self.assertEqual(baseline['receipts']['authenticate'], updated['receipts']['authenticate'])
            self.assertNotEqual(baseline['receipts']['verify'], updated['receipts']['verify'])
            self.assertTrue(old_receipts.issubset(set((case / 'receipts').iterdir())))
            reset_policy = subprocess.run(common + command + ['--resume'], cwd=root, env=env,
                                          stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=120, close_fds=True)
            self.assertEqual(reset_policy.returncode, 0, reset_policy.stderr.decode(errors='replace'))
            # Mutate actual copied inputs and require cached acquisition receipts to survive.
            for relative, old, new, changed_stage in (
                ('scripts/ci_evidence/source.py', '    """Reauthenticate saved original inputs and run the actual Go verifier offline."""',
                 '    """Reauthenticate saved original inputs and run the actual Go verifier offline."""\n    if False: raise RuntimeError("fixture")', 'verify'),
                ('scripts/ci_evidence/cli.py', "'name': 'complete-source-or-explicit-snapshot'",
                 "'name': 'complete-source-or-explicit-snapshot-v2'", 'verify'),
                ('scripts/ci_evidence/cli.py', "'name': 'artifact-origin-producer-window-digest'",
                 "'name': 'artifact-origin-producer-window-digest-v2'", 'authenticate'),
                ('backend/cmd/verify-ci-profile/main.go', 'package main', 'package main\n// changed build input', 'verify'),
            ):
                with self.subTest(actual_input=relative, stage=changed_stage):
                    path = root / relative
                    original = path.read_text()
                    self.assertIn(old, original)
                    original_summary = json.loads((case / 'summary.json').read_bytes())
                    original_refs = dict(original_summary['receipts'])
                    original_capture = (case / 'receipts' / original_refs['capture']['path']).read_bytes()
                    original_auth = (case / 'receipts' / original_refs['authenticate']['path']).read_bytes()
                    acquisition = {key: value for key, value in counts.items() if '/actions/artifacts/' in key or key.endswith('/logs')}
                    path.write_text(original.replace(old, new, 1))
                    try:
                        changed = subprocess.run(common + command + ['--resume'], cwd=root, env=env,
                                                 stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=120, close_fds=True)
                        self.assertEqual(changed.returncode, 0, changed.stderr.decode(errors='replace'))
                        updated = json.loads((case / 'summary.json').read_bytes())
                        self.assertEqual(updated['receipts']['capture'], original_refs['capture'])
                        self.assertEqual((case / 'receipts' / original_refs['capture']['path']).read_bytes(), original_capture)
                        if changed_stage == 'verify':
                            self.assertEqual(updated['receipts']['authenticate'], original_refs['authenticate'])
                            self.assertEqual((case / 'receipts' / original_refs['authenticate']['path']).read_bytes(), original_auth)
                        else:
                            self.assertNotEqual(updated['receipts']['authenticate'], original_refs['authenticate'])
                        self.assertNotEqual(updated['receipts'][changed_stage], original_refs[changed_stage])
                        self.assertEqual({key: value for key, value in counts.items() if '/actions/artifacts/' in key or key.endswith('/logs')}, acquisition)
                    finally:
                        path.write_text(original)
                    restored = subprocess.run(common + command + ['--resume'], cwd=root, env=env,
                                              stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=120, close_fds=True)
                    self.assertEqual(restored.returncode, 0, restored.stderr.decode(errors='replace'))
                    self.assertEqual(json.loads((case / 'summary.json').read_bytes())['receipts']['verify'], original_refs['verify'])
            # An upstream job inventory change invalidates acquisition, unlike the
            # verify-only changes above; existing immutable evidence must survive.
            module = root / 'scripts/ci_evidence/source.py'
            original = module.read_text()
            prior = json.loads((case / 'summary.json').read_bytes())
            old_receipts = {path: path.read_bytes() for path in (case / 'receipts').iterdir()}
            old_raw = {path: path.read_bytes() for path in (case / 'raw').rglob('*') if path.is_file()}
            logs_path = '/repos/fixture/example/actions/runs/123/attempts/1/logs'
            previous_logs = counts[logs_path]
            old_inventory = "'Race concurrency-sensitive backend packages'),"
            self.assertIn(old_inventory, original)
            module.write_text(original.replace(old_inventory,
                "'Race concurrency-sensitive backend packages', 'fixture inventory sentinel'),", 1))
            try:
                stale = subprocess.run(common + ['status', '--case', str(case)], cwd=root, env=env,
                                       stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=30, close_fds=True)
                self.assertEqual(stale.returncode, 0, stale.stderr.decode(errors='replace'))
                self.assertEqual(json.loads(stale.stdout)['state'], 'stale')
                changed = subprocess.run(common + command + ['--resume'], cwd=root, env=env,
                                         stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=120, close_fds=True)
                self.assertEqual(changed.returncode, 0, changed.stderr.decode(errors='replace'))
                after = json.loads((case / 'summary.json').read_bytes())
                for stage in ('capture', 'authenticate', 'verify'):
                    self.assertNotEqual(after['receipts'][stage], prior['receipts'][stage])
                self.assertEqual(counts[logs_path], previous_logs + 1)
                for path, raw in {**old_receipts, **old_raw}.items():
                    self.assertEqual(path.read_bytes(), raw)
            finally:
                module.write_text(original)
            restored = subprocess.run(common + command + ['--resume'], cwd=root, env=env,
                                      stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=120, close_fds=True)
            self.assertEqual(restored.returncode, 0, restored.stderr.decode(errors='replace'))
            for mutation in ('binary', 'policy'):
                with self.subTest(publication_drift=mutation):
                    target = agent / 'cases' / ('publication-drift-' + mutation)
                    race_command = ['source', '--context', str(request_path), '--case', str(target),
                                    '--profile-verifier', str(verifier)]
                    original_binary = verifier.read_bytes()
                    race_env = dict(env, EVIDENCE_TEST_PUBLICATION_DRIFT=mutation)
                    try:
                        raced = subprocess.run(common + race_command, cwd=root, env=race_env,
                                               stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=120, close_fds=True)
                        self.assertEqual(raced.returncode, 6, raced.stderr.decode(errors='replace'))
                        self.assertEqual(json.loads(raced.stdout)['state'], 'stale')
                        self.assertTrue(list((target / 'raw').glob('*/verification.json')))
                        self.assertFalse(list((target / 'receipts').glob('verify-*.json')))
                        self.assertFalse(list((target / 'receipts').glob('finalize-*.json')))
                        summary = json.loads((target / 'summary.json').read_bytes())
                        self.assertNotEqual(summary['state'], 'complete')
                        self.assertNotEqual(summary['live_eligibility'], 'eligible_at_observation')
                        if mutation == 'binary':
                            self.assertNotEqual(verifier.read_bytes(), original_binary)
                    finally:
                        verifier.write_bytes(original_binary)
                        verifier.chmod(0o700)
            helper = agent / 'bin/holding-helper'
            helper.write_text('#!' + sys.executable + '\nimport urllib.request\nurllib.request.urlopen("http://127.0.0.1:' +
                              str(server.server_port) + '/helper-hold", timeout=30).read()\n')
            helper.chmod(0o700)
            held_case = agent / 'cases/helper-lock'
            held = subprocess.Popen(common + ['source', '--context', str(request_path), '--case', str(held_case),
                                              '--profile-verifier', str(helper)], cwd=root, env=env,
                                    stdout=subprocess.PIPE, stderr=subprocess.PIPE)
            try:
                if not helper_ready.wait(30):
                    out, err = held.communicate(timeout=10)
                    self.fail('helper boundary not reached: ' + out.decode() + err.decode())
                current_before = (root / '.tmp/ci-evidence/current-evidence.json').read_bytes()
                blocked_case = '.tmp/agent/cases/blocked-writer'
                blocked = subprocess.run(common + ['source', '--context', str(request_path), '--case', blocked_case,
                                                   '--profile-verifier', str(verifier)], cwd=root, env=env,
                                         stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=30, close_fds=True)
                self.assertEqual(blocked.returncode, 7)
                self.assertFalse((root / blocked_case).exists())
                self.assertEqual((root / '.tmp/ci-evidence/current-evidence.json').read_bytes(), current_before)
                held.kill()
                held.communicate(timeout=10)
                with (root / '.tmp/ci-evidence/evidence.lock').open('rb') as lock:
                    fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
                    fcntl.flock(lock, fcntl.LOCK_UN)
            finally:
                helper_release.set()
                if held.poll() is None:
                    held.kill()
                    held.communicate(timeout=10)
            for mode in ('published-zip', 'verified', 'final-get', 'current-before', 'current-after'):
                with self.subTest(crash=mode):
                    target = agent / 'cases' / mode
                    cmd = ['source', '--context', str(request_path), '--case', str(target),
                           '--profile-verifier', str(verifier)]
                    pointer = root / '.tmp/ci-evidence/current-evidence.json'
                    old_pointer = pointer.read_bytes()
                    pointer_mode = mode.startswith('current-')
                    fault_env = dict(env, EVIDENCE_TEST_KILL=mode)
                    interrupted = subprocess.run(common + cmd + (['--make-current'] if pointer_mode else []),
                                                 cwd=root, env=fault_env, stdout=subprocess.PIPE,
                                                 stderr=subprocess.PIPE, timeout=120, close_fds=True)
                    self.assertEqual(interrupted.returncode, -9, interrupted.stderr.decode(errors='replace'))
                    if mode == 'current-before':
                        self.assertEqual(pointer.read_bytes(), old_pointer)
                    if mode == 'current-after':
                        self.assertEqual(json.loads(pointer.read_bytes())['case'], target.relative_to(root).as_posix())
                    original_commands = list((target / 'invocations').glob('*/command.json'))
                    self.assertEqual(len(original_commands), 1)
                    original_bytes = original_commands[0].read_bytes()
                    self.assertIsNone(json.loads(original_bytes)['exit'])
                    downloaded = counts[blocked_path]
                    resumed = subprocess.run(common + cmd + ['--resume'] + (['--make-current'] if pointer_mode else []),
                                             cwd=root, env=env, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                                             timeout=120, close_fds=True)
                    self.assertEqual(resumed.returncode, 0, resumed.stderr.decode(errors='replace'))
                    self.assertEqual(json.loads(resumed.stdout)['state'], 'complete')
                    self.assertEqual(original_commands[0].read_bytes(), original_bytes)
                    sidecars = list(original_commands[0].parent.glob('interruption-*.json'))
                    self.assertEqual(len(sidecars), 1)
                    interruption = json.loads(sidecars[0].read_bytes())
                    self.assertEqual(interruption['command_sha256'], hashlib.sha256(original_bytes).hexdigest())
                    self.assertIsNone(interruption['actual_exit'])
                    self.assertIsNone(interruption['ended_at'])
                    self.assertEqual(json.loads((target / 'invocations' / interruption['recovery_invocation'] /
                                                 'command.json').read_bytes())['exit'], 0)
                    if mode in ('published-zip', 'verified', 'final-get'):
                        self.assertEqual(counts[blocked_path], downloaded)
            prefix = '/repos/fixture/example/'
            artifacts_route = prefix + 'actions/runs/123/artifacts'
            jobs_route = prefix + 'actions/runs/123/attempts/1/jobs'
            run_route = prefix + 'actions/runs/123'
            workflow_route = prefix + 'contents/.github/workflows/ci.yml'
            event_route = prefix + 'actions/artifacts/2001/zip'
            target = agent / 'cases/remote-failure'
            cmd = ['source', '--context', str(request_path), '--case', str(target), '--profile-verifier', str(verifier)]
            original_run = routes[run_route]
            failed_run = json.loads(original_run)
            failed_run['conclusion'] = 'failure'
            routes[run_route] = context.canonical(failed_run)
            try:
                failed = subprocess.run(common + cmd, cwd=root, env=env, stdout=subprocess.PIPE,
                                        stderr=subprocess.PIPE, timeout=60, close_fds=True)
                self.assertEqual(failed.returncode, 9)
            finally:
                routes[run_route] = original_run
            first = next((target / 'invocations').glob('*/command.json'))
            failed_bytes = first.read_bytes()
            self.assertEqual(json.loads(failed_bytes)['exit'], 9)
            recovered = subprocess.run(common + cmd + ['--resume'], cwd=root, env=env, stdout=subprocess.PIPE,
                                       stderr=subprocess.PIPE, timeout=120, close_fds=True)
            self.assertEqual(recovered.returncode, 0, recovered.stderr.decode(errors='replace'))
            self.assertEqual(first.read_bytes(), failed_bytes)
            self.assertFalse(list(first.parent.glob('interruption-*.json')))
            self.assertEqual(sorted(json.loads(path.read_bytes())['exit'] for path in
                                    (target / 'invocations').glob('*/command.json')), [0, 9])
            cases = ('origin', 'producer', 'window', 'attempt', 'bad-zip', 'record', 'workflow', 'pagination',
                     'pg-missing', 'pg-summary', 'pg-member', 'pg-empty-inventory',
                     'pg-required-descendant-skip', 'pg-forged-optional-summary',
                     'pg-boolean-optional-summary', 'pg-float-optional-summary', 'pg-duplicate-optional-summary')
            for mutation in cases:
                with self.subTest(invalid=mutation):
                    saved = dict(routes)
                    try:
                        listing = json.loads(routes[artifacts_route])
                        if mutation == 'origin':
                            listing['artifacts'][0]['workflow_run']['repository_id'] = 99
                        elif mutation == 'window':
                            listing['artifacts'][0]['created_at'] = '2025-01-01T00:00:00Z'
                        elif mutation == 'pagination':
                            listing['total_count'] += 1
                        elif mutation == 'bad-zip':
                            routes[blocked_path] = b'not a zip'
                            listing['artifacts'][1]['digest'] = 'sha256:' + hashlib.sha256(routes[blocked_path]).hexdigest()
                        elif mutation.startswith('pg-') and mutation != 'pg-empty-inventory':
                            with zipfile.ZipFile(io.BytesIO(routes[blocked_path])) as archive:
                                pg_files = {name: archive.read(name) for name in archive.namelist()}
                            if mutation == 'pg-missing':
                                missing = groups[0]['tests'][0]['required_paths'][0]
                                pg_files['001.jsonl'] = b''.join(
                                    line for line in pg_files['001.jsonl'].splitlines(keepends=True)
                                    if json.loads(line).get('Test') != missing)
                            elif mutation == 'pg-summary':
                                summary = json.loads(pg_files['001.summary.json'])
                                summary['tests_pass'] = 0
                                pg_files['001.summary.json'] = context.canonical(summary)
                            elif mutation == 'pg-required-descendant-skip':
                                filename = f'{composed_index:03d}.jsonl'
                                events = [json.loads(line) for line in pg_files[filename].splitlines()]
                                descendant = composed_test['required_paths'][0] + '/skipped-child'
                                pkg = 'xirang/backend/' + composed_group['package'][2:]
                                terminal = next(index for index, event in enumerate(events)
                                                if event.get('Test') == composed_test['name'] and event['Action'] == 'pass')
                                events[terminal:terminal] = [{'Package': pkg, 'Test': descendant, 'Action': action}
                                                             for action in ('run', 'skip')]
                                pg_files[filename] = b''.join(context.canonical(event) for event in events)
                                replayed = source.replay(pg_files[filename], composed_group)
                                self.assertEqual(replayed['required_skipped'], 1)
                                pg_files[f'{composed_index:03d}.summary.json'] = context.canonical(
                                    dict(replayed, exit=0, errors=[]))
                            elif mutation.endswith('-optional-summary'):
                                filename = f'{composed_index:03d}.summary.json'
                                summary = json.loads(pg_files[filename])
                                self.assertEqual(summary['optional_skips'], 1)
                                if mutation == 'pg-duplicate-optional-summary':
                                    pg_files[filename] = context.canonical(summary).replace(
                                        b'"optional_skips":1', b'"optional_skips":0,"optional_skips":1')
                                else:
                                    summary['optional_skips'] = {
                                        'pg-forged-optional-summary': 0,
                                        'pg-boolean-optional-summary': True,
                                        'pg-float-optional-summary': 1.0,
                                    }[mutation]
                                    pg_files[filename] = context.canonical(summary)
                            else:
                                del pg_files['001.stderr']
                            routes[blocked_path] = zip_bytes(pg_files)
                            listing['artifacts'][1]['digest'] = 'sha256:' + hashlib.sha256(routes[blocked_path]).hexdigest()
                        elif mutation == 'pg-empty-inventory':
                            inventory_route = prefix + 'contents/scripts/required-postgres-tests.json'
                            data = context.canonical({'groups': []})
                            routes[inventory_route] = context.canonical({
                                'encoding': 'base64', 'content': base64.b64encode(data).decode(),
                                'sha': hashlib.sha1(b'blob ' + str(len(data)).encode() + b'\0' + data).hexdigest()})
                        elif mutation == 'record':
                            with zipfile.ZipFile(io.BytesIO(routes[event_route])) as archive:
                                record = json.loads(archive.read('record.json'))
                            record['repository_id'] = 99
                            routes[event_route] = zip_bytes({'record.json': context.canonical(record)})
                            listing['artifacts'][0]['digest'] = 'sha256:' + hashlib.sha256(routes[event_route]).hexdigest()
                        routes[artifacts_route] = context.canonical(listing)
                        if mutation == 'producer':
                            jobs = json.loads(routes[jobs_route])
                            producer = next(job for job in jobs['jobs'] if job['name'] == 'CI Event Classification')
                            next(step for step in producer['steps'] if step['name'] == 'Upload CI event record')['conclusion'] = 'failure'
                            routes[jobs_route] = context.canonical(jobs)
                        if mutation == 'attempt':
                            run = json.loads(routes[run_route])
                            run['run_attempt'] = 2
                            routes[run_route] = context.canonical(run)
                        if mutation == 'workflow':
                            data = b'changed workflow\n'
                            routes[workflow_route] = context.canonical({'encoding': 'base64', 'content': base64.b64encode(data).decode(),
                                'sha': hashlib.sha1(b'blob ' + str(len(data)).encode() + b'\0' + data).hexdigest()})
                        target = agent / 'cases' / ('invalid-' + mutation)
                        cmd = ['source', '--context', str(request_path), '--case', str(target), '--profile-verifier', str(verifier)]
                        rejected = subprocess.run(common + cmd, cwd=root, env=env, stdout=subprocess.PIPE,
                                                  stderr=subprocess.PIPE, timeout=90, close_fds=True)
                        self.assertNotEqual(rejected.returncode, 0)
                        self.assertNotEqual(json.loads(rejected.stdout)['command_exit'], 0)
                        if mutation.startswith('pg-'):
                            self.assertEqual(rejected.returncode, 5)
                            refs = json.loads((target / 'summary.json').read_bytes())['receipts']
                            self.assertIn('capture', refs)
                            self.assertIn('authenticate', refs)
                            self.assertNotIn('verify', refs)
                    finally:
                        routes.clear()
                        routes.update(saved)
        finally:
            release.set()
            helper_release.set()
            server.shutdown()
            server.server_close()
            thread.join(timeout=10)

    def modern_snapshot_files(self, sets):
        root = self.directory()
        contexts = {}
        for label, files in sets.items():
            obs = root / label / 'raw/observation'
            obs.mkdir(parents=True)
            for name, raw in files.items():
                (obs / name).write_bytes(raw)
            records = [json.loads(raw) for name, raw in files.items() if name.startswith('record-')]
            src = next(record for record in records if record['mode'] == 'source')
            meta = next(record for record in records if record['mode'] == 'metadata')
            contexts[label] = {'source': {'run_id': src['run_id'], 'attempt': src['run_attempt']},
                               'metadata': {'run_id': meta['run_id'], 'attempt': meta['run_attempt']},
                               'repository': src['repository']}
        observations, _ = self.modern_snapshots(root, contexts)
        result = {}
        for label, obs in observations.items():
            protection_path = obs / 'protection.json'
            protection = json.loads(protection_path.read_bytes())
            protection['required_status_checks']['checks'].append({'context': source.ci_attempt.GATE, 'app_id': 15368})
            protection_path.write_bytes(context.canonical(protection))
            graph_path = obs / 'graphql.json'
            graph = json.loads(graph_path.read_bytes())
            def require_gate(value):
                if isinstance(value, dict):
                    if value.get('__typename') == 'CheckRun' and value.get('name') == source.ci_attempt.GATE:
                        value['isRequired'] = True
                    for item in value.values():
                        require_gate(item)
                elif isinstance(value, list):
                    for item in value:
                        require_gate(item)
            require_gate(graph)
            graph_path.write_bytes(context.canonical(graph))
            result[label] = {path.name: path.read_bytes() for path in obs.iterdir() if path.is_file()}
        return result

    def modern_snapshots(self, root, contexts):
        current_workflow = (ROOT / '.github/workflows/ci.yml').read_bytes()
        current_blob = hashlib.sha1(b'blob ' + str(len(current_workflow)).encode() + b'\0' + current_workflow).hexdigest()
        content = {'encoding': 'base64', 'content': base64.b64encode(current_workflow).decode(), 'sha': current_blob}
        current_observations, current_contexts = {}, {}
        for label, original_context in contexts.items():
            copied = root / ('current-' + label)
            shutil.copytree(root / label, copied)
            obs = copied / 'raw/observation'
            current_observations[label] = obs
            current_contexts[label] = dict(original_context, workflow_blob=current_blob)
            for path in obs.glob('workflow*.yml'):
                path.write_bytes(current_workflow)
                path.with_name(path.name + '.api.json').write_bytes(context.canonical(content))
            for path in obs.glob('response-*.json'):
                path.write_bytes(context.canonical(content))
            for role in ('source', 'metadata'):
                spec = original_context[role]
                path = obs / f"jobs-{spec['run_id']}-{spec['attempt']}.json"
                pages = json.loads(path.read_bytes())
                jobs = pages[0]['jobs']
                aggregate = next(job for job in jobs if job['name'] == 'Backend Test & Build')
                if role == 'source':
                    if aggregate['status'] == 'completed' and aggregate['conclusion'] == 'success':
                        aggregate['steps'] = [{'name': step, 'status': 'completed', 'conclusion': 'success'}
                                              for step in source.BACKEND_STEPS[aggregate['name']]]
                    pg = next(job for job in jobs if job['name'] == 'PostgreSQL Migration Parity')
                    if pg['status'] == 'completed' and pg['conclusion'] == 'success':
                        pg['steps'].append({'name': 'Verify required PostgreSQL shards', 'status': 'completed', 'conclusion': 'success'})
                else:
                    aggregate['steps'] = [step for step in aggregate['steps'] if step['name'] not in
                                          set(source.BACKEND_STEPS['Backend Full Test & Build']) |
                                          {'Race concurrency-sensitive backend packages', 'Backup-asset coverage floor',
                                           'Backup-asset load contract'} or step['name'] == 'Checkout']
                    if not any(step['name'] == 'Require successful backend jobs' for step in aggregate['steps']):
                        aggregate['steps'].append({'name': 'Require successful backend jobs', 'status': 'completed', 'conclusion': 'skipped'})
                added = source.BACKEND_NAMES | source.SHARD_NAMES | {'Scanner Definitions'}
                for index, name in enumerate(sorted(added), 1):
                    extra = dict(next(job for job in jobs if job['name'] == 'CI Event Classification'),
                                 id=900000000000 + index, name=name)
                    if role == 'metadata':
                        extra.update(status='completed', conclusion='skipped', steps=[])
                    else:
                        names = source.BACKEND_STEPS.get(name, ('Checkout',))
                        if name == 'Scanner Definitions':
                            names = ('Checkout', 'Select signed scanner definitions')
                        elif name in source.SHARD_NAMES:
                            names = ('Checkout', 'Run required PostgreSQL inventory', 'Upload required PostgreSQL shard evidence')
                            if name == 'PostgreSQL Shard 1':
                                names += ('Test required PostgreSQL runner protocol', 'Run PostgreSQL backup and restore round-trip')
                        extra.update(status='completed', conclusion='success',
                                     steps=[{'name': step, 'status': 'completed', 'conclusion': 'success'} for step in names])
                    jobs.append(extra)
                if source.ci_attempt.has_gate(current_workflow):
                    for run_name in (f"run-{spec['run_id']}.json", f"run-final-{spec['run_id']}.json"):
                        run_path = obs / run_name
                        run = json.loads(run_path.read_bytes())
                        run['run_started_at'] = '2026-11-12T00:00:00Z'
                        run_path.write_bytes(context.canonical(run))
                    if role == 'source':
                        declarations = source.ci_attempt._workflow(current_workflow)
                        for names, declared, _ in declarations.values():
                            for name in names:
                                if name == source.ci_attempt.GATE:
                                    continue
                                job = next(item for item in jobs if item['name'] == name)
                                if job['status'] != 'completed' or job['conclusion'] != 'success':
                                    continue
                                present = {step['name']: step for step in job['steps']}
                                for step in declared:
                                    if step in ('Checkout metadata verifier', 'Verify source check'):
                                        if name in source.ci_attempt._VERIFIERS:
                                            if step in present:
                                                present[step].update(status='completed', conclusion='skipped')
                                            else:
                                                job['steps'].append({'name': step, 'status': 'completed', 'conclusion': 'skipped'})
                                    elif step not in present and step not in ('Reject cancelled backend gate', 'Reject cancelled CI gate'):
                                        job['steps'].append({'name': step, 'status': 'completed', 'conclusion': 'success'})
                                if source.workflow_has_image_security(current_workflow) and name.startswith(
                                        ('Docker Build (', 'Asset Worker Build & Scan (')):
                                    security_names = ('Evaluate image security', 'Record image security evidence',
                                                      'Confirm strict image security', 'Report upstream pending')
                                    decisions = {step['name']: step for step in job['steps']
                                                 if step['name'] in security_names}
                                    job['steps'] = [step for step in job['steps'] if step['name'] not in security_names]
                                    # The archived snapshot is a Release PR. Its source must qualify strictly.
                                    decisions['Confirm strict image security']['conclusion'] = 'success'
                                    decisions['Report upstream pending']['conclusion'] = 'skipped'
                                    scan_name = ('Scan local Core image' if name.startswith('Docker Build (') else
                                                 'Scan local Worker image')
                                    scan_index = next(i for i, step in enumerate(job['steps'])
                                                      if step['name'] == scan_name)
                                    job['steps'][scan_index + 1:scan_index + 1] = [decisions[step] for step in security_names]
                    else:
                        declarations = source.ci_attempt._workflow(current_workflow)
                        for name, key in source.ci_attempt._VERIFIER_KEYS.items():
                            job = next(item for item in jobs if item['name'] == name)
                            if job['status'] != 'completed' or job['conclusion'] != 'success':
                                continue
                            existing = {step['name']: step for step in job['steps']}
                            for step in source.ci_attempt._critical(key, declarations[key][1], declarations):
                                if step in existing:
                                    existing[step].update(status='completed', conclusion='skipped')
                                else:
                                    job['steps'].append({'name': step, 'status': 'completed', 'conclusion': 'skipped'})
                    if label != 'pending':
                        run = json.loads((obs / f"run-{spec['run_id']}.json").read_bytes())
                        gate_id = 990000000001 if role == 'source' else 990000000002
                        outcome = 'failure' if label == 'failure' else 'success'
                        gate = dict(aggregate, id=gate_id, name=source.ci_attempt.GATE,
                                    status='completed', conclusion=outcome,
                                    started_at='2026-11-12T03:00:00Z', completed_at='2026-11-12T03:01:00Z',
                                    check_run_url='https://api.github.com/repos/' + original_context['repository'] +
                                                  '/check-runs/' + str(gate_id),
                                    steps=[{'name': step, 'status': 'completed', 'conclusion': 'success'}
                                           for step in ('Checkout', 'Verify CI completion')])
                        jobs.append(gate)
                        check = {'id': gate_id, 'name': source.ci_attempt.GATE, 'head_sha': run['head_sha'],
                                 'status': 'completed', 'conclusion': outcome, 'app': {'id': 15368},
                                 'check_suite': {'id': run['check_suite_id']}}
                        for check_path in (obs / f"suite-{run['check_suite_id']}.json",
                                           obs / f"checks-{run['head_sha']}.json"):
                            listing = json.loads(check_path.read_bytes())
                            listing[0]['check_runs'].append(check)
                            listing[0]['total_count'] += 1
                            check_path.write_bytes(context.canonical(listing))
                        if role == 'metadata':
                            graph_path = obs / 'graphql.json'
                            graph = json.loads(graph_path.read_bytes())
                            direct = next(entry for entry in graph if entry['surface'] == 'direct')
                            graph_contexts = direct['response']['data']['repository']['pullRequest']['statusCheckRollup']['contexts']
                            graph_contexts['nodes'].append({'__typename': 'CheckRun', 'databaseId': gate_id,
                                'name': source.ci_attempt.GATE, 'status': 'COMPLETED', 'conclusion': outcome.upper(),
                                'isRequired': False, 'checkSuite': {'databaseId': run['check_suite_id'],
                                                                    'app': {'databaseId': 15368}}})
                            graph_path.write_bytes(context.canonical(graph))
                pages[0]['total_count'] = len(jobs)
                path.write_bytes(context.canonical(pages))
        return current_observations, current_contexts

    def test_snapshot_pending_terminal_and_integrity_boundaries(self):
        fixture = ROOT / 'scripts/testdata/ci-evidence/snapshots.zip'
        root = self.directory()
        observations = {}
        contexts = {}
        with zipfile.ZipFile(fixture) as archive:
            for label in ('pending', 'terminal'):
                case = root / label
                observation = case / 'raw' / 'observation'
                observation.mkdir(parents=True)
                (case / 'artifacts').mkdir()
                for info in archive.infolist():
                    if not info.filename.startswith(label + '/'):
                        continue
                    name = info.filename.split('/', 1)[1]
                    if name.startswith('candidate-'):
                        artifact_id = name.rsplit('-', 1)[1].removesuffix('.zip')
                        (case / 'artifacts' / (artifact_id + '.zip')).write_bytes(archive.read(info))
                    else:
                        (observation / name).write_bytes(archive.read(info))
                records = [json.loads(path.read_bytes()) for path in observation.glob('record-*.json')]
                source_record = next(item for item in records if item['mode'] == 'source')
                metadata = next(item for item in records if item['mode'] == 'metadata')
                runs = [json.loads(path.read_bytes()) for path in observation.glob('run-*.json')
                        if not path.name.startswith('run-final-')]
                title = next(item for item in runs if item['path'] == '.github/workflows/pr-metadata.yml')
                pr = source_record['pull_request']
                workflow = (observation / 'workflow.yml').read_bytes()
                blob = hashlib.sha1(b'blob ' + str(len(workflow)).encode() + b'\0' + workflow).hexdigest()
                contents = {'encoding': 'base64', 'content': base64.b64encode(workflow).decode(), 'sha': blob}
                refs = [(pr['head_sha'], 'workflow.yml')]
                refs += [(sha, 'workflow-record-' + sha + '.yml') for sha in sorted({record['workflow_sha'] for record in records})]
                request_entries = []
                for index, (ref, name) in enumerate(refs):
                    (observation / name).write_bytes(workflow)
                    (observation / (name + '.api.json')).write_bytes(context.canonical(contents))
                    response = 'response-' + format(index, '032x') + '.json'
                    (observation / response).write_bytes(context.canonical(contents))
                    request_entries.append({'method': 'GET', 'path': '/repos/' + source_record['repository'] +
                                            '/contents/.github/workflows/ci.yml?ref=' + ref, 'raw': response, 'link': None})
                (observation / 'requests.json').write_bytes(context.canonical(request_entries))
                contexts[label] = {'repository': source_record['repository'], 'repository_id': source_record['repository_id'],
                    'workflow_head_sha': pr['head_sha'], 'workflow_blob': blob, 'expected': 'pending' if label == 'pending' else 'success',
                    'source': {'run_id': source_record['run_id'], 'attempt': source_record['run_attempt'],
                               'event': 'pull_request', 'head_sha': pr['head_sha'], 'branch': pr['head_ref'],
                               'checkout_sha': source_record['checkout_sha'], 'checkout_tree': source_record['checkout_tree']},
                    'pr': {'number': pr['number'], 'head_ref': pr['head_ref'], 'head_sha': pr['head_sha'],
                           'base_ref': pr['base_ref'], 'base_sha': pr['base_sha'], 'merge_sha': pr['merge_sha']},
                    'metadata': {'run_id': metadata['run_id'], 'attempt': metadata['run_attempt']},
                    'title': {'run_id': title['id'], 'attempt': title['run_attempt']}}
                observations[label] = observation
        classifier = cli.classifier()
        pending = snapshot.verify_snapshot(contexts['pending'], observations['pending'], classifier)
        self.assertEqual(pending['effective_state'], 'BLOCKED')
        self.assertTrue(pending['waiting_on_whole_run'])
        terminal = snapshot.verify_snapshot(contexts['terminal'], observations['terminal'], classifier, predecessor=pending)
        self.assertEqual((terminal['effective_state'], terminal['skipped']), ('CLEAN', 37))
        failure_case = root / 'failure'
        shutil.copytree(root / 'terminal', failure_case)
        failed = failure_case / 'raw/observation'
        failure_context = dict(contexts['terminal'], expected='failure')
        failing_ids = {terminal['groups'][0]['source_check_id']}
        failing_ids.update(group['metadata_check_id'] for group in terminal['groups'])
        for spec in (failure_context['source'], failure_context['metadata']):
            rid, attempt = spec['run_id'], spec['attempt']
            for name in (f'run-{rid}.json', f'run-final-{rid}.json'):
                path = failed / name
                run = json.loads(path.read_bytes())
                run['status'], run['conclusion'] = 'completed', 'failure'
                path.write_bytes(context.canonical(run))
            path = failed / f'jobs-{rid}-{attempt}.json'
            pages = json.loads(path.read_bytes())
            for page in pages:
                for job in page['jobs']:
                    check_id = int(job['check_run_url'].rsplit('/', 1)[1])
                    if check_id in failing_ids:
                        job['status'], job['conclusion'] = 'completed', 'failure'
                        for step in job['steps']:
                            if step['name'] == 'Verify source check':
                                step['status'], step['conclusion'] = 'completed', 'failure'
            path.write_bytes(context.canonical(pages))
        for path in list(failed.glob('checks-*.json')) + list(failed.glob('suite-*.json')):
            pages = json.loads(path.read_bytes())
            for page in pages:
                for check in page['check_runs']:
                    if check['id'] in failing_ids:
                        check['status'], check['conclusion'] = 'completed', 'failure'
            path.write_bytes(context.canonical(pages))
        graph_path = failed / 'graphql.json'
        graph = json.loads(graph_path.read_bytes())
        def mark_failure(value):
            if isinstance(value, dict):
                if value.get('__typename') == 'CheckRun' and value.get('databaseId') in failing_ids:
                    value['status'], value['conclusion'] = 'COMPLETED', 'FAILURE'
                for child in value.values():
                    mark_failure(child)
            elif isinstance(value, list):
                for child in value:
                    mark_failure(child)
        for page in graph:
            node = page['response']['data']['repository']['pullRequest']
            node['mergeStateStatus'] = 'BLOCKED'
            mark_failure(node)
        graph_path.write_bytes(context.canonical(graph))
        failure = snapshot.verify_snapshot(failure_context, failed, classifier, predecessor=pending)
        self.assertEqual((failure['mode'], failure['effective_state'], failure['skipped']), ('failure', 'BLOCKED', 37))

        current_workflow = (ROOT / ".github/workflows/ci.yml").read_bytes()
        current_observations, current_contexts = self.modern_snapshots(root, {"pending": contexts["pending"], "terminal": contexts["terminal"], "failure": failure_context})
        current_pending = snapshot.verify_snapshot(current_contexts['pending'], current_observations['pending'], classifier)
        current_terminal = snapshot.verify_snapshot(current_contexts['terminal'], current_observations['terminal'], classifier,
                                                    predecessor=current_pending)
        self.assertEqual((current_terminal['effective_state'], current_terminal['skipped']), ('CLEAN', 25))
        if source.workflow_has_image_security(current_workflow) and source.ci_attempt.has_gate(current_workflow):
            spec = current_contexts['terminal']['source']
            job_path = current_observations['terminal'] / f"jobs-{spec['run_id']}-{spec['attempt']}.json"
            pages = json.loads(job_path.read_bytes())
            jobs = {job['name']: job for page in pages for job in page['jobs']}
            self.assertEqual(jobs[source.ci_attempt.GATE]['conclusion'], 'success')
            for arch in ('amd64', 'arm64'):
                for kind, scan in (('Docker Build', 'Scan local Core image'),
                                   ('Asset Worker Build & Scan', 'Scan local Worker image')):
                    job = jobs[f'{kind} ({arch})']
                    for step in (scan, 'Evaluate image security', 'Record image security evidence',
                                 'Confirm strict image security'):
                        source.required_step(job, step)
                    source.required_step(job, 'Report upstream pending', 'skipped')
        current_failure = snapshot.verify_snapshot(current_contexts['failure'], current_observations['failure'], classifier,
                                                   predecessor=current_pending)
        self.assertEqual((current_failure['mode'], current_failure['effective_state'], current_failure['skipped']),
                         ('failure', 'BLOCKED', 25))
        if source.ci_attempt.has_gate(current_workflow):
            # A pending observation may see either gate before the other is registered.
            pending_obs = current_observations['pending']
            terminal_obs = current_observations['terminal']
            for role in ('source', 'metadata'):
                spec = current_contexts['pending'][role]
                run = json.loads((pending_obs / f"run-{spec['run_id']}.json").read_bytes())
                job_path = pending_obs / f"jobs-{spec['run_id']}-{spec['attempt']}.json"
                pages = json.loads(job_path.read_bytes())
                terminal_pages = json.loads((terminal_obs / job_path.name).read_bytes())
                gate_job = next(job for job in terminal_pages[0]['jobs'] if job['name'] == source.ci_attempt.GATE)
                gate_job.update(status='in_progress', conclusion=None, completed_at=None)
                pages[0]['jobs'].append(gate_job)
                pages[0]['total_count'] += 1
                job_path.write_bytes(context.canonical(pages))
                for check_path in (pending_obs / f"suite-{run['check_suite_id']}.json",
                                   pending_obs / f"checks-{run['head_sha']}.json"):
                    listing = json.loads(check_path.read_bytes())
                    terminal_listing = json.loads((terminal_obs / check_path.name).read_bytes())
                    gate_check = next(check for check in terminal_listing[0]['check_runs']
                                      if check['id'] == gate_job['id'])
                    gate_check.update(status='in_progress', conclusion=None)
                    listing[0]['check_runs'].append(gate_check)
                    listing[0]['total_count'] += 1
                    check_path.write_bytes(context.canonical(listing))
                observed = snapshot.verify_snapshot(current_contexts['pending'], pending_obs, classifier)
                self.assertEqual(observed['gate'][role + '_job_id'], gate_job['id'])
                self.assertEqual(observed['gate'][role + '_check_id'], gate_job['id'])
                snapshot.verify_snapshot(current_contexts['terminal'], terminal_obs, classifier, predecessor=observed)
                for suffix in ('_job_id', '_check_id'):
                    changed = json.loads(json.dumps(observed))
                    changed['gate'][role + suffix] += 1
                    with self.assertRaisesRegex(ValueError, 'predecessor gate identity mismatch'):
                        snapshot.verify_snapshot(current_contexts['terminal'], terminal_obs, classifier, predecessor=changed)
                suite_path = pending_obs / f"suite-{run['check_suite_id']}.json"
                original_suite = suite_path.read_bytes()
                suite = json.loads(original_suite)
                next(check for check in suite[0]['check_runs'] if check['id'] == gate_job['id'])['app']['id'] = 1
                suite_path.write_bytes(context.canonical(suite))
                with self.assertRaisesRegex(ValueError, 'check identity or outcome mismatch'):
                    snapshot.verify_snapshot(current_contexts['pending'], pending_obs, classifier)
                suite_path.write_bytes(original_suite)
                head_path = pending_obs / f"checks-{run['head_sha']}.json"
                original_head = head_path.read_bytes()
                head_checks = json.loads(original_head)
                next(check for check in head_checks[0]['check_runs'] if check['id'] == gate_job['id'])['head_sha'] = '0' * 40
                head_path.write_bytes(context.canonical(head_checks))
                with self.assertRaisesRegex(ValueError, 'head check mismatch'):
                    snapshot.verify_snapshot(current_contexts['pending'], pending_obs, classifier)
                head_path.write_bytes(original_head)

            pending_with_gates = snapshot.verify_snapshot(current_contexts['pending'], pending_obs, classifier)
            obj = dict(current_contexts['pending'], kind='snapshot')
            runs = [json.loads((pending_obs / f"run-{obj[role]['run_id']}.json").read_bytes())
                    for role in ('source', 'metadata', 'title')]
            authority = {'runs': runs, 'pr': {'mergeable_state': 'blocked'}}
            protection = json.loads((pending_obs / 'protection.json').read_bytes())
            protection['required_status_checks']['checks'].append({'context': source.ci_attempt.GATE, 'app_id': 15368})
            pending_with_gates = dict(pending_with_gates, gate_enforced=True)
            live_pending = dict(current_pending, gate_enforced=True)
            class PendingClient:
                def __init__(self):
                    self.jobs = {run['id']: json.loads((pending_obs / f"jobs-{run['id']}-{run['run_attempt']}.json").read_bytes())[0]
                                 for run in runs}
                    self.checks = {check['id']: check for path in pending_obs.glob('suite-*.json')
                                   for page in json.loads(path.read_bytes()) for check in page['check_runs']}
                def json(self, method, path):
                    if path.endswith('/protection'):
                        return protection, None
                    if '/attempts/' in path:
                        return self.jobs[int(path.split('/actions/runs/')[1].split('/')[0])], None
                    return self.checks[int(path.rsplit('/', 1)[1])], None
            with mock.patch.object(cli, 'observe_authority', side_effect=lambda *args, **kwargs: json.loads(json.dumps(authority))):
                gate_check = protection['required_status_checks']['checks'].pop()
                with self.assertRaises(context.StaleError):
                    cli.final_authority(PendingClient(), obj, pending_obs, live_pending)
                protection['required_status_checks']['checks'].append(gate_check)
                cli.final_authority(PendingClient(), obj, pending_obs, pending_with_gates)
                # Neither gate was in the captured pending snapshot, but both appeared
                # by final authority. Their authenticated IDs remain predecessor evidence.
                final, _ = cli.final_authority(PendingClient(), obj, pending_obs, live_pending)
                previous = dict(obj, task_id='fixture', repository_key='repo', workspace_key='workspace')
                terminal_request = dict(previous, predecessor={'case': 'pending', 'context_sha256': 'case-id'})
                authority_path = root / 'late-authority.json'
                authority_path.write_bytes(context.canonical(final))
                summary = {'state': 'complete', 'observation': 'unused', 'authority_path': authority_path.name}
                with mock.patch.object(cli, 'read_case', return_value=(root, previous, summary, 'case-id')), \
                     mock.patch.object(cli, 'validate_receipts', return_value=({stage: 'bound' for stage in cli.STAGES}, False)), \
                     mock.patch.object(snapshot, 'verify_snapshot', return_value=json.loads(json.dumps(current_pending))):
                    late_predecessor = cli.predecessor_result(terminal_request)
                for role in ('source', 'metadata'):
                    for suffix in ('_job_id', '_check_id'):
                        key = role + suffix
                        self.assertEqual(late_predecessor['gate'][key], current_terminal['gate'][key])
                        changed = json.loads(json.dumps(late_predecessor))
                        changed['gate'][key] += 1
                        with self.assertRaisesRegex(ValueError, 'predecessor gate identity mismatch'):
                            snapshot.verify_snapshot(current_contexts['terminal'], terminal_obs, classifier, predecessor=changed)
                snapshot.verify_snapshot(current_contexts['terminal'], terminal_obs, classifier, predecessor=late_predecessor)
                conflict = json.loads(json.dumps(pending_with_gates))
                conflict['gate']['source_check_id'] += 1
                with mock.patch.object(cli, 'read_case', return_value=(root, previous, summary, 'case-id')), \
                     mock.patch.object(cli, 'validate_receipts', return_value=({stage: 'bound' for stage in cli.STAGES}, False)), \
                     mock.patch.object(snapshot, 'verify_snapshot', return_value=conflict):
                    with self.assertRaises(store.IntegrityError):
                        cli.predecessor_result(terminal_request)
                no_gates = PendingClient()
                for role in ('source', 'metadata'):
                    listing = no_gates.jobs[obj[role]['run_id']]
                    listing['jobs'] = [job for job in listing['jobs'] if job['name'] != source.ci_attempt.GATE]
                    listing['total_count'] = len(listing['jobs'])
                absent, _ = cli.final_authority(no_gates, obj, pending_obs, live_pending)
                authority_path.write_bytes(context.canonical(absent))
                with mock.patch.object(cli, 'read_case', return_value=(root, previous, summary, 'case-id')), \
                     mock.patch.object(cli, 'validate_receipts', return_value=({stage: 'bound' for stage in cli.STAGES}, False)), \
                     mock.patch.object(snapshot, 'verify_snapshot', return_value=json.loads(json.dumps(current_pending))):
                    self.assertEqual(cli.predecessor_result(terminal_request)['gate'], current_pending['gate'])
                for role in ('source', 'metadata'):
                    for drift in ('disappeared', 'job', 'check'):
                        client = PendingClient()
                        jobs = client.jobs[obj[role]['run_id']]['jobs']
                        gate_job = next(job for job in jobs if job['name'] == source.ci_attempt.GATE)
                        if drift == 'disappeared':
                            jobs.remove(gate_job)
                            client.jobs[obj[role]['run_id']]['total_count'] -= 1
                        elif drift == 'job':
                            gate_job['id'] += 1
                        else:
                            gate_job['check_run_url'] = gate_job['check_run_url'].rsplit('/', 1)[0] + '/123456'
                        with self.assertRaises(context.StaleError):
                            cli.final_authority(client, obj, pending_obs, pending_with_gates)

            self.assertFalse(current_terminal['gate']['enforced'])
            self.assertEqual(current_terminal['gate']['metadata_check_id'], 990000000002)
            self.assertEqual(current_failure['gate']['source_check_id'], 990000000001)
            obs = current_observations['terminal']
            protection_path = obs / 'protection.json'
            original_protection = protection_path.read_bytes()
            graph_path = obs / 'graphql.json'
            original_graph = graph_path.read_bytes()
            protection = json.loads(original_protection)
            protection['required_status_checks']['checks'].append({'context': source.ci_attempt.GATE, 'app_id': 15368})
            protection_path.write_bytes(context.canonical(protection))
            graph = json.loads(original_graph)
            direct = next(entry for entry in graph if entry['surface'] == 'direct')
            nodes = direct['response']['data']['repository']['pullRequest']['statusCheckRollup']['contexts']['nodes']
            gate_node = next(node for node in nodes if node.get('databaseId') == 990000000002)
            with self.assertRaises(ValueError):
                snapshot.verify_snapshot(current_contexts['terminal'], obs, classifier, predecessor=current_pending)
            gate_node['isRequired'] = True
            graph_path.write_bytes(context.canonical(graph))
            self.assertTrue(snapshot.verify_snapshot(current_contexts['terminal'], obs, classifier,
                                                     predecessor=current_pending)['gate']['enforced'])
            gate_node['checkSuite']['app']['databaseId'] = 1
            graph_path.write_bytes(context.canonical(graph))
            with self.assertRaises(ValueError):
                snapshot.verify_snapshot(current_contexts['terminal'], obs, classifier, predecessor=current_pending)
            graph_path.write_bytes(original_graph)
            protection_path.write_bytes(original_protection)
            spec = current_contexts['terminal']['source']
            path = obs / f"jobs-{spec['run_id']}-{spec['attempt']}.json"
            original = path.read_bytes()
            pages = json.loads(original)
            gate_job = next(job for job in pages[0]['jobs'] if job['name'] == source.ci_attempt.GATE)
            gate_job['started_at'] = '2026-11-11T23:59:59Z'
            path.write_bytes(context.canonical(pages))
            with self.assertRaises(ValueError):
                snapshot.verify_snapshot(current_contexts['terminal'], obs, classifier, predecessor=current_pending)
            path.write_bytes(original)
        bad_predecessor = json.loads(json.dumps(pending))
        bad_predecessor['groups'][0]['metadata_check_id'] += 1
        with self.assertRaises(ValueError):
            snapshot.verify_snapshot(contexts['terminal'], observations['terminal'], classifier, predecessor=bad_predecessor)

        observation = observations['terminal']
        for filename, mutate in (
            ('requests.json', lambda value: [dict(item, path=item['path'].replace('ref=', 'ref=bad')) for item in value]),
            ('workflow.yml.api.json', lambda value: dict(value, content='%%%')),
        ):
            path = observation / filename
            original = path.read_bytes()
            path.write_bytes(context.canonical(mutate(json.loads(original))))
            try:
                with self.assertRaises(store.IntegrityError):
                    snapshot.verify_snapshot(contexts['terminal'], observation, classifier, predecessor=pending)
            finally:
                path.write_bytes(original)
        record_sha = contexts['terminal']['source']['checkout_sha']
        requests_file = observation / 'requests.json'
        original = requests_file.read_bytes()
        entries = json.loads(original)
        for entry in entries:
            if entry['path'].endswith('ref=' + record_sha):
                entry['path'] += '0'
        requests_file.write_bytes(context.canonical(entries))
        try:
            with self.assertRaises(store.IntegrityError):
                snapshot.verify_snapshot(contexts['terminal'], observation, classifier, predecessor=pending)
        finally:
            requests_file.write_bytes(original)
        final = observation / ('run-final-' + str(contexts['terminal']['source']['run_id']) + '.json')
        original = final.read_bytes()
        final.unlink()
        try:
            with self.assertRaises(ValueError):
                snapshot.verify_snapshot(contexts['terminal'], observation, classifier, predecessor=pending)
        finally:
            final.write_bytes(original)
        graphql_path = observation / 'graphql.json'
        original = graphql_path.read_bytes()
        pages = json.loads(original)
        pages = [page for page in pages if page['surface'] != 'head']
        graphql_path.write_bytes(context.canonical(pages))
        try:
            with self.assertRaises(ValueError):
                snapshot.verify_snapshot(contexts['terminal'], observation, classifier, predecessor=pending)
        finally:
            graphql_path.write_bytes(original)
        source_run = json.loads((observation / ('run-' + str(contexts['terminal']['source']['run_id']) + '.json')).read_bytes())
        suite_path = observation / ('suite-' + str(source_run['check_suite_id']) + '.json')
        original = suite_path.read_bytes()
        pages = json.loads(original)
        target = terminal['groups'][0]['source_check_id']
        next(check for page in pages for check in page['check_runs'] if check['id'] == target)['app']['id'] = 1
        suite_path.write_bytes(context.canonical(pages))
        try:
            with self.assertRaises(ValueError):
                snapshot.verify_snapshot(contexts['terminal'], observation, classifier, predecessor=pending)
        finally:
            suite_path.write_bytes(original)

    def test_snapshot_refresh_rejects_final_protection_drift(self):
        obj = {'kind': 'snapshot', 'repository': 'owner/repo', 'repository_id': 1,
               'pr': {'base_ref': 'main'}, 'source': {'branch': 'feature'}}
        original = {'required_status_checks': {'checks': [{'context': 'CI Complete', 'app_id': 15368}]}}
        class Client:
            def json(self, method, path):
                return {'required_status_checks': {'checks': []}}, None
        evidence = {'protection': original, 'completion_gate_required': True}
        with mock.patch.object(cli, 'observe_authority', return_value={'runs': [], 'pr': {}}):
            self.assertEqual(cli.refresh(obj, Path('.'), {}, client=Client(), evidence=evidence), ('blocked', True))
        self.assertEqual(evidence, {'protection': original, 'completion_gate_required': True})

    def test_snapshot_cli_pending_to_terminal_and_readonly_refresh(self):
        fixture = ROOT / 'scripts/testdata/ci-evidence/snapshots.zip'
        sets = {}
        with zipfile.ZipFile(fixture) as archive:
            for label in ('pending', 'terminal'):
                sets[label] = {info.filename.split('/', 1)[1]: archive.read(info) for info in archive.infolist()
                               if info.filename.startswith(label + '/')}
        sets = self.modern_snapshot_files(sets)
        phase = {'name': 'pending'}
        counts = collections.Counter()

        def build(label):
            files = sets[label]
            def read(name):
                return json.loads(files[name])
            records = [json.loads(data) for name, data in files.items() if name.startswith('record-')]
            src = next(item for item in records if item['mode'] == 'source')
            meta = next(item for item in records if item['mode'] == 'metadata')
            runs = [json.loads(data) for name, data in files.items()
                    if name.startswith('run-') and not name.startswith('run-final-')]
            title = next(run for run in runs if run['path'] == '.github/workflows/pr-metadata.yml')
            pr = src['pull_request']
            workflow = files['workflow.yml']
            blob = hashlib.sha1(b'blob ' + str(len(workflow)).encode() + b'\0' + workflow).hexdigest()
            request = {'schema_version': 1, 'kind': 'snapshot', 'task_id': 'fixture',
                'repository': src['repository'], 'repository_id': src['repository_id'],
                'workflow_head_sha': pr['head_sha'], 'workflow_blob': blob,
                'source': {'run_id': src['run_id'], 'attempt': src['run_attempt'], 'event': 'pull_request',
                           'head_sha': pr['head_sha'], 'branch': pr['head_ref'], 'checkout_sha': src['checkout_sha'],
                           'checkout_tree': src['checkout_tree']},
                'pr': {'number': pr['number'], 'head_ref': pr['head_ref'], 'head_sha': pr['head_sha'],
                       'base_ref': pr['base_ref'], 'base_sha': pr['base_sha'], 'merge_sha': pr['merge_sha']},
                'metadata': {'run_id': meta['run_id'], 'attempt': meta['run_attempt']},
                'title': {'run_id': title['id'], 'attempt': title['run_attempt']},
                'expected': 'pending' if label == 'pending' else 'success', 'predecessor': None}
            prefix = '/repos/' + src['repository'] + '/'
            routes = {prefix + 'pulls/' + str(pr['number']): files['pr.json'],
                      prefix + 'branches/' + pr['base_ref'] + '/protection': files['protection.json'],
                      prefix + 'actions/workflows/ci.yml/runs': context.canonical(read('ci-runs.json')[0]),
                      prefix + 'actions/workflows/pr-metadata.yml/runs': context.canonical(read('title-runs.json')[0]),
                      prefix + 'contents/.github/workflows/ci.yml': context.canonical({
                          'encoding': 'base64', 'content': base64.b64encode(workflow).decode(), 'sha': blob})}
            routes[prefix + 'git/ref/heads/' + urllib.parse.quote(pr['base_ref'], safe='')] = context.canonical(
                {'ref': 'refs/heads/' + pr['base_ref'], 'object': {'type': 'commit', 'sha': pr['base_sha']}})
            routes[prefix + 'git/ref/pull/' + str(pr['number']) + '/merge'] = context.canonical(
                {'ref': 'refs/pull/' + str(pr['number']) + '/merge', 'object': {'type': 'commit', 'sha': pr['merge_sha']}})
            routes[prefix + 'git/commits/' + pr['merge_sha']] = context.canonical(
                {'sha': pr['merge_sha'], 'tree': {'sha': src['checkout_tree']},
                 'parents': [{'sha': pr['base_sha']}, {'sha': pr['head_sha']}]})
            routes[prefix + 'actions/runs'] = context.canonical({'total_count': len(runs), 'workflow_runs': runs})
            for run in runs:
                rid, attempt = run['id'], run['run_attempt']
                routes[prefix + 'actions/runs/' + str(rid)] = context.canonical(run)
                routes[prefix + f'actions/runs/{rid}/attempts/{attempt}/jobs'] = context.canonical(read(f'jobs-{rid}-{attempt}.json')[0])
                routes[prefix + f'actions/runs/{rid}/artifacts'] = context.canonical(read(f'artifacts-{rid}.json')[0])
                suite = read(f'suite-{run["check_suite_id"]}.json')[0]
                routes[prefix + f'check-suites/{run["check_suite_id"]}/check-runs'] = context.canonical(suite)
                for check in suite['check_runs']:
                    routes[prefix + 'check-runs/' + str(check['id'])] = context.canonical(check)
            for name, data in files.items():
                if name.startswith('checks-'):
                    routes[prefix + 'commits/' + name[7:-5] + '/check-runs'] = context.canonical(json.loads(data)[0])
                if name.startswith('candidate-'):
                    artifact_id = name.rsplit('-', 1)[1].removesuffix('.zip')
                    routes[prefix + 'actions/artifacts/' + artifact_id + '/zip'] = data
            latest = []
            for run, names in ((next(item for item in runs if item['id'] == src['run_id']),
                                (*snapshot.NAMES, *((source.ci_attempt.GATE,) if label != 'pending' else ()))),
                               (next(item for item in runs if item['id'] == meta['run_id']),
                                (*snapshot.NAMES, *((source.ci_attempt.GATE,) if label != 'pending' else ()))),
                               (title, ('PR Title',))):
                jobs = read(f"jobs-{run['id']}-{run['run_attempt']}.json")[0]['jobs']
                checks = read(f"suite-{run['check_suite_id']}.json")[0]['check_runs']
                for name in names:
                    job = next(item for item in jobs if item['name'] == name)
                    check_id = int(job['check_run_url'].rsplit('/', 1)[1])
                    latest.append(next(item for item in checks if item['id'] == check_id))
            # An earlier opened-title suite remains visible beside the edited title.
            opened_title = json.loads(json.dumps(latest[-1]))
            opened_title['id'] = max(check['id'] for check in latest) + 1
            opened_title['check_suite']['id'] = max(run['check_suite_id'] for run in runs) + 1
            latest.append(opened_title)
            routes[prefix + 'commits/' + pr['head_sha'] + '/check-runs?filter=latest'] = context.canonical({
                'total_count': len(latest), 'check_runs': latest})
            return request, routes, read('graphql.json')

        fixtures = {label: build(label) for label in sets}
        class Handler(http.server.BaseHTTPRequestHandler):
            def log_message(self, *args):
                pass
            def send_data(self, data):
                self.send_response(200)
                self.send_header('Content-Length', str(len(data)))
                self.end_headers()
                self.wfile.write(data)
            def do_GET(self):
                parts = urllib.parse.urlsplit(self.path)
                path = parts.path + ('?filter=latest' if 'filter=latest' in parts.query else '')
                counts[path] += 1
                data = fixtures[phase['name']][1].get(path)
                if data is None:
                    self.send_error(404)
                else:
                    self.send_data(data)
            def do_POST(self):
                counts['graphql'] += 1
                query = json.loads(self.rfile.read(int(self.headers['Content-Length'])))['query']
                surface = 'head' if 'commits(last: 1)' in query else 'merge' if 'potentialMergeCommit' in query else 'direct'
                import re
                match = re.search(r'after: ("(?:[^"\\\\]|\\\\.)*")', query)
                cursor = json.loads(match.group(1)) if match else None
                pages = fixtures[phase['name']][2]
                entry = next(item for item in pages if item['surface'] == surface and item['after'] == cursor)
                self.send_data(context.canonical(entry['response']))
        server = http.server.ThreadingHTTPServer(('127.0.0.1', 0), Handler)
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()
        root = self.directory()
        try:
            prepare_checkout(root)
            agent = root / '.tmp/agent'
            (agent / 'cases').mkdir(parents=True)
            (agent / 'bin').mkdir()
            gh = agent / 'bin/gh'
            gh.write_text('#!/bin/sh\nprintf "fixture-token\\n"\n')
            gh.chmod(0o700)
            wrapper = '''import http.client, sys, urllib.parse, urllib.request
port = int(sys.argv[1])
real_opener = urllib.request.build_opener
class LocalConnection(http.client.HTTPConnection):
    def __init__(self, host, timeout=None, **kwargs):
        super().__init__("127.0.0.1", port, timeout=timeout)
http.client.HTTPSConnection = LocalConnection
class Opener:
    def open(self, request, timeout=None):
        url = request.full_url if hasattr(request, "full_url") else request
        parts = urllib.parse.urlsplit(url)
        return real_opener().open("http://127.0.0.1:" + str(port) + parts.path + (("?" + parts.query) if parts.query else ""), timeout=timeout)
urllib.request.build_opener = lambda *handlers: Opener()
from ci_evidence.cli import main
raise SystemExit(main(sys.argv[2:]))
'''
            env = {key: value for key, value in os.environ.items() if not key.startswith('GIT_')}
            env.update(PYTHONPATH=str(root / 'scripts'), PATH=str(agent / 'bin') + os.pathsep + os.environ['PATH'],
                       GIT_CONFIG_GLOBAL=os.devnull, GIT_CONFIG_SYSTEM=os.devnull)
            env.pop('GOFLAGS', None)
            common = [sys.executable, '-B', '-c', wrapper, str(server.server_port)]
            empty = subprocess.run(common + ['status'], cwd=root, env=env, stdout=subprocess.PIPE,
                                   stderr=subprocess.PIPE, timeout=30, close_fds=True)
            self.assertEqual(empty.returncode, 0)
            self.assertEqual(json.loads(empty.stdout)['state'], 'none')
            self.assertFalse((root / '.tmp/ci-evidence').exists())
            pending_case = agent / 'cases/pending'
            pending_request = agent / 'pending.json'
            pending_request.write_bytes(context.canonical(fixtures['pending'][0]))
            for filename in ('scripts/ci_evidence/snapshot.py', 'backend/cmd/verify-ci-profile/main.go'):
                path = root / filename
                original = path.read_bytes()
                path.write_bytes(original + b'\n// dirty fixture\n' if path.suffix == '.go' else original + b'\n# dirty fixture\n')
                try:
                    rejected = subprocess.run(common + ['snapshot', '--context', str(pending_request), '--case',
                                                       str(pending_case), '--make-current'], cwd=root, env=env,
                                              stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=30, close_fds=True)
                    self.assertEqual(rejected.returncode, 6)
                    self.assertFalse((root / '.tmp/ci-evidence').exists())
                finally:
                    path.write_bytes(original)
            for filename, data in (('scripts/ci_evidence/untracked.py', '# fixture\n'),
                                   ('backend/cmd/verify-ci-profile/untracked.go', 'package main\n')):
                path = root / filename
                path.write_text(data)
                try:
                    rejected = subprocess.run(common + ['snapshot', '--context', str(pending_request), '--case',
                                                       str(pending_case), '--make-current'], cwd=root, env=env,
                                              stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=30, close_fds=True)
                    self.assertEqual(rejected.returncode, 6)
                    self.assertFalse((root / '.tmp/ci-evidence').exists())
                finally:
                    path.unlink()
            unrelated = root / 'unrelated-user-file'
            unrelated.write_text('preserve me\n')
            collected = subprocess.run(common + ['snapshot', '--context', str(pending_request), '--case', str(pending_case), '--make-current'],
                                       cwd=root, env=env, stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=90, close_fds=True)
            self.assertEqual(collected.returncode, 0, collected.stderr.decode(errors='replace'))
            self.assertEqual(json.loads(collected.stdout)['live_eligibility'], 'blocked')
            self.assertEqual(unrelated.read_text(), 'preserve me\n')
            pending_summary = (pending_case / 'summary.json').read_bytes()
            pointer = (root / '.tmp/ci-evidence/current-evidence.json').read_bytes()
            phase['name'] = 'terminal'
            terminal_request = dict(fixtures['terminal'][0])
            terminal_request['predecessor'] = {'case': pending_case.relative_to(root).as_posix(),
                                               'context_sha256': hashlib.sha256((pending_case / 'context.json').read_bytes()).hexdigest()}
            request_path = agent / 'terminal.json'
            request_path.write_bytes(context.canonical(terminal_request))
            terminal_case = agent / 'cases/terminal'
            terminal = subprocess.run(common + ['snapshot', '--context', str(request_path), '--case', str(terminal_case)],
                                      cwd=root, env=env, stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=90, close_fds=True)
            self.assertEqual(terminal.returncode, 0, terminal.stderr.decode(errors='replace'))
            self.assertEqual(json.loads(terminal.stdout)['live_eligibility'], 'eligible_at_observation')
            before = dict(counts)
            verified = subprocess.run(common + ['verify', '--case', str(terminal_case)], cwd=root, env=env,
                                      stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=60, close_fds=True)
            self.assertEqual(verified.returncode, 0, verified.stderr.decode(errors='replace'))
            self.assertEqual(dict(counts), before)
            module = root / 'scripts/ci_evidence/snapshot.py'
            original = module.read_text()
            marker = '    """Verify one captured observation without network access or mutations."""'
            self.assertIn(marker, original)
            prior = json.loads((terminal_case / 'summary.json').read_bytes())
            capture_bytes = (terminal_case / 'receipts' / prior['receipts']['capture']['path']).read_bytes()
            auth_bytes = (terminal_case / 'receipts' / prior['receipts']['authenticate']['path']).read_bytes()
            acquisitions = {key: value for key, value in counts.items() if '/actions/artifacts/' in key or key.endswith('/logs')}
            module.write_text(original.replace(marker, marker + '\n    if False: raise RuntimeError("fixture")', 1))
            try:
                resumed = subprocess.run(common + ['snapshot', '--context', str(request_path), '--case', str(terminal_case), '--resume'],
                                         cwd=root, env=env, stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=90, close_fds=True)
                self.assertEqual(resumed.returncode, 0, resumed.stderr.decode(errors='replace'))
                changed = json.loads((terminal_case / 'summary.json').read_bytes())
                self.assertEqual(changed['receipts']['capture'], prior['receipts']['capture'])
                self.assertEqual(changed['receipts']['authenticate'], prior['receipts']['authenticate'])
                self.assertNotEqual(changed['receipts']['verify'], prior['receipts']['verify'])
                self.assertEqual((terminal_case / 'receipts' / prior['receipts']['capture']['path']).read_bytes(), capture_bytes)
                self.assertEqual((terminal_case / 'receipts' / prior['receipts']['authenticate']['path']).read_bytes(), auth_bytes)
                self.assertEqual({key: value for key, value in counts.items() if '/actions/artifacts/' in key or key.endswith('/logs')}, acquisitions)
            finally:
                module.write_text(original)
            restored = subprocess.run(common + ['snapshot', '--context', str(request_path), '--case', str(terminal_case), '--resume'],
                                      cwd=root, env=env, stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=90, close_fds=True)
            self.assertEqual(restored.returncode, 0, restored.stderr.decode(errors='replace'))
            self.assertEqual(json.loads((terminal_case / 'summary.json').read_bytes())['receipts']['verify'], prior['receipts']['verify'])
            refreshed = subprocess.run(common + ['status', '--case', str(pending_case), '--refresh'], cwd=root, env=env,
                                       stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=60, close_fds=True)
            self.assertEqual(refreshed.returncode, 0, refreshed.stderr.decode(errors='replace'))
            self.assertEqual(json.loads(refreshed.stdout)['state'], 'stale')
            self.assertEqual((pending_case / 'summary.json').read_bytes(), pending_summary)
            self.assertEqual((root / '.tmp/ci-evidence/current-evidence.json').read_bytes(), pointer)
            terminal_summary = (terminal_case / 'summary.json').read_bytes()
            live = subprocess.run(common + ['status', '--case', str(terminal_case), '--refresh'], cwd=root, env=env,
                                  stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=60, close_fds=True)
            self.assertEqual(live.returncode, 0)
            self.assertEqual(json.loads(live.stdout)['live_eligibility'], 'eligible_at_observation')
            self.assertEqual((terminal_case / 'summary.json').read_bytes(), terminal_summary)
            source_view = agent / 'source-view'
            source_observation = source_view / 'raw/observation'
            source_observation.mkdir(parents=True)
            stored = terminal_case / json.loads(terminal_summary)['observation']
            rid = terminal_request['source']['run_id']
            attempt = terminal_request['source']['attempt']
            for old, new in ((f'record-{rid}-{attempt}.json', 'record.json'),
                             (f'jobs-{rid}-{attempt}.json', 'jobs.json'),
                             (f'artifacts-{rid}.json', 'artifacts.json')):
                shutil.copy2(stored / old, source_observation / new)
            source_context = dict(terminal_request, kind='source', metadata=None, title=None,
                                  expected='success', predecessor=None)
            direct_wrapper = wrapper.split('from ci_evidence.cli import main', 1)[0] + '''
import json
from pathlib import Path
from ci_evidence.cli import refresh
print(json.dumps(refresh(json.loads(sys.argv[2]), Path(sys.argv[3]), {"observation": sys.argv[4]})))
'''
            direct = [sys.executable, '-B', '-c', direct_wrapper, str(server.server_port),
                      json.dumps(source_context), str(source_view), 'raw/observation']
            current_routes = fixtures['terminal'][1]
            prefix = '/repos/' + source_context['repository'] + '/'
            latest_path = prefix + 'commits/' + source_context['source']['head_sha'] + '/check-runs?filter=latest'
            multiple_suites = current_routes[latest_path]
            listing = json.loads(multiple_suites)
            source_run = json.loads(current_routes[prefix + 'actions/runs/' + str(rid)])
            meta_run_object = json.loads(current_routes[prefix + 'actions/runs/' + str(terminal_request['metadata']['run_id'])])
            title_run_object = json.loads(current_routes[prefix + 'actions/runs/' + str(terminal_request['title']['run_id'])])
            suite_names = [(source_run['check_suite_id'], snapshot.NAMES[0]),
                           (meta_run_object['check_suite_id'], snapshot.NAMES[0]),
                           (title_run_object['check_suite_id'], 'PR Title')]
            snapshot_view = agent / 'snapshot-view'
            shutil.copytree(stored, snapshot_view / 'raw/observation')
            snapshot_direct = [sys.executable, '-B', '-c', direct_wrapper, str(server.server_port),
                               json.dumps(terminal_request), str(snapshot_view), 'raw/observation']
            accepted = subprocess.run(snapshot_direct, cwd=root, env=env, stdout=subprocess.PIPE,
                                      stderr=subprocess.PIPE, timeout=60, close_fds=True)
            self.assertEqual(accepted.returncode, 0)
            self.assertEqual(json.loads(accepted.stdout), ['eligible_at_observation', False])
            ambiguous = subprocess.run(direct, cwd=root, env=env, stdout=subprocess.PIPE,
                                       stderr=subprocess.PIPE, timeout=60, close_fds=True)
            self.assertEqual(ambiguous.returncode, 0)
            self.assertEqual(json.loads(ambiguous.stdout), ['blocked', False])
            protection_path = prefix + 'branches/' + terminal_request['pr']['base_ref'] + '/protection'
            original_protection = current_routes[protection_path]
            protection = json.loads(original_protection)
            protection['required_status_checks']['strict'] = False
            current_routes[protection_path] = context.canonical(protection)
            try:
                blocked = subprocess.run(snapshot_direct, cwd=root, env=env, stdout=subprocess.PIPE,
                                         stderr=subprocess.PIPE, timeout=60, close_fds=True)
                self.assertEqual(blocked.returncode, 0)
                self.assertEqual(json.loads(blocked.stdout), ['blocked', False])
            finally:
                current_routes[protection_path] = original_protection
            for suite_id, name in suite_names:
                for mutation in ('missing', 'duplicate', 'replacement_id', 'wrong_app'):
                    changed = json.loads(multiple_suites)
                    checks = changed['check_runs']
                    index = next(i for i, item in enumerate(checks)
                                 if item['name'] == name and item['check_suite']['id'] == suite_id)
                    if mutation == 'missing':
                        checks.pop(index)
                    elif mutation == 'duplicate':
                        duplicate = json.loads(json.dumps(checks[index]))
                        duplicate['id'] = max(item['id'] for item in checks) + 1
                        checks.append(duplicate)
                    elif mutation == 'replacement_id':
                        checks[index]['id'] = max(item['id'] for item in checks) + 1
                    else:
                        checks[index]['app']['id'] = 1
                    changed['total_count'] = len(checks)
                    current_routes[latest_path] = context.canonical(changed)
                    try:
                        rejected = subprocess.run(snapshot_direct, cwd=root, env=env, stdout=subprocess.PIPE,
                                                  stderr=subprocess.PIPE, timeout=60, close_fds=True)
                        self.assertEqual(rejected.returncode, 0)
                        self.assertEqual(json.loads(rejected.stdout), ['blocked', False], (suite_id, name, mutation))
                    finally:
                        current_routes[latest_path] = multiple_suites
            for role in ('source', 'metadata', 'title'):
                run_path = prefix + 'actions/runs/' + str(terminal_request[role]['run_id'])
                original_run = current_routes[run_path]
                changed = json.loads(original_run)
                changed['run_attempt'] += 1
                current_routes[run_path] = context.canonical(changed)
                try:
                    rejected = subprocess.run(snapshot_direct, cwd=root, env=env, stdout=subprocess.PIPE,
                                              stderr=subprocess.PIPE, timeout=60, close_fds=True)
                    self.assertEqual(rejected.returncode, 0)
                    self.assertEqual(json.loads(rejected.stdout), ['blocked', True], role)
                finally:
                    current_routes[run_path] = original_run
            # Source contexts have no declared metadata/title identities and remain conservative.
            selected_suites = {meta_run_object['check_suite_id'], title_run_object['check_suite_id']}
            listing['check_runs'] = [item for item in listing['check_runs']
                                     if item['check_suite']['id'] in selected_suites]
            listing['total_count'] = len(listing['check_runs'])
            current_routes[latest_path] = context.canonical(listing)
            source_live = subprocess.run(direct, cwd=root, env=env, stdout=subprocess.PIPE,
                                         stderr=subprocess.PIPE, timeout=60, close_fds=True)
            self.assertEqual(source_live.returncode, 0)
            self.assertEqual(json.loads(source_live.stdout), ['eligible_at_observation', False])
            current_routes = fixtures['terminal'][1]
            prefix = '/repos/' + source_context['repository'] + '/'
            meta_run = terminal_request['metadata']['run_id']
            meta_attempt = terminal_request['metadata']['attempt']
            listing_path = prefix + f'actions/runs/{meta_run}/artifacts'
            original_listing = current_routes[listing_path]
            listing = json.loads(original_listing)
            artifact = next(item for item in listing['artifacts'] if item['name'] == f'ci-event-{meta_run}-{meta_attempt}')
            zip_path = prefix + 'actions/artifacts/' + str(artifact['id']) + '/zip'
            original_zip = current_routes[zip_path]
            with zipfile.ZipFile(io.BytesIO(original_zip)) as archive:
                meta_record = json.loads(archive.read('record.json'))
            meta_record['source_run']['artifact_id'] += 1
            changed_zip = zip_bytes({'record.json': context.canonical(meta_record)})
            artifact['digest'] = 'sha256:' + hashlib.sha256(changed_zip).hexdigest()
            current_routes[listing_path] = context.canonical(listing)
            current_routes[zip_path] = changed_zip
            try:
                pointer_drift = subprocess.run(direct, cwd=root, env=env, stdout=subprocess.PIPE,
                                               stderr=subprocess.PIPE, timeout=60, close_fds=True)
                self.assertEqual(pointer_drift.returncode, 0)
                self.assertEqual(json.loads(pointer_drift.stdout), ['blocked', True])
                narrowed_listing = current_routes[latest_path]
                current_routes[latest_path] = multiple_suites
                try:
                    snapshot_drift = subprocess.run(snapshot_direct, cwd=root, env=env, stdout=subprocess.PIPE,
                                                    stderr=subprocess.PIPE, timeout=60, close_fds=True)
                    self.assertEqual(snapshot_drift.returncode, 0)
                    self.assertEqual(json.loads(snapshot_drift.stdout), ['blocked', True])
                finally:
                    current_routes[latest_path] = narrowed_listing
            finally:
                current_routes[listing_path] = original_listing
                current_routes[zip_path] = original_zip
            latest_path = prefix + 'commits/' + source_context['source']['head_sha'] + '/check-runs?filter=latest'
            original_latest = current_routes[latest_path]
            latest = json.loads(original_latest)
            latest['check_runs'][0]['app']['id'] = 1
            current_routes[latest_path] = context.canonical(latest)
            try:
                bad_app = subprocess.run(direct, cwd=root, env=env, stdout=subprocess.PIPE,
                                         stderr=subprocess.PIPE, timeout=60, close_fds=True)
                self.assertEqual(bad_app.returncode, 0)
                self.assertEqual(json.loads(bad_app.stdout), ['blocked', False])
            finally:
                current_routes[latest_path] = original_latest
            for mutation in ('missing', 'duplicate', 'different_attempt_id'):
                latest = json.loads(original_latest)
                if mutation == 'missing':
                    latest['check_runs'].pop(0)
                elif mutation == 'duplicate':
                    duplicate = dict(latest['check_runs'][0])
                    duplicate['id'] += 999999
                    latest['check_runs'].append(duplicate)
                else:
                    latest['check_runs'][0]['id'] += 999999
                latest['total_count'] = len(latest['check_runs'])
                current_routes[latest_path] = context.canonical(latest)
                try:
                    rejected = subprocess.run(direct, cwd=root, env=env, stdout=subprocess.PIPE,
                                              stderr=subprocess.PIPE, timeout=60, close_fds=True)
                    self.assertEqual(rejected.returncode, 0)
                    self.assertNotEqual(json.loads(rejected.stdout)[0], 'eligible_at_observation', mutation)
                finally:
                    current_routes[latest_path] = original_latest
            foreign_root = self.directory()
            prepare_checkout(foreign_root)
            foreign_case = foreign_root / '.tmp/agent/cases/copied'
            foreign_case.parent.mkdir(parents=True)
            shutil.copytree(terminal_case, foreign_case)
            foreign_env = dict(env, PYTHONPATH=str(foreign_root / 'scripts'))
            foreign = subprocess.run(common + ['status', '--case', str(foreign_case)], cwd=foreign_root,
                                     env=foreign_env, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                                     timeout=30, close_fds=True)
            self.assertEqual(foreign.returncode, 4)
            self.assertFalse((foreign_root / '.tmp/ci-evidence').exists())
            gh.write_text('#!/bin/sh\nexit 1\n')
            before = dict(counts)
            unknown = subprocess.run(common + ['status', '--case', str(terminal_case), '--refresh'], cwd=root, env=env,
                                     stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=30, close_fds=True)
            self.assertEqual(unknown.returncode, 0)
            self.assertEqual(json.loads(unknown.stdout)['live_eligibility'], 'unknown')
            self.assertEqual(dict(counts), before)
            module = root / 'scripts/ci_evidence/snapshot.py'
            original_module = module.read_bytes()
            module.write_bytes(original_module + b'\n# fixture identity change\n')
            try:
                dirty = subprocess.run(common + ['status', '--case', str(terminal_case)], cwd=root, env=env,
                                       stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=30, close_fds=True)
                self.assertEqual(dirty.returncode, 0)
                self.assertEqual(json.loads(dirty.stdout)['state'], 'stale')
            finally:
                module.write_bytes(original_module)
            pointer_path = root / '.tmp/ci-evidence/current-evidence.json'
            pointer_path.write_bytes(b'{bad')
            try:
                broken = subprocess.run(common + ['status'], cwd=root, env=env, stdout=subprocess.PIPE,
                                        stderr=subprocess.PIPE, timeout=30, close_fds=True)
                self.assertNotEqual(broken.returncode, 0)
            finally:
                pointer_path.write_bytes(pointer)
            pointer_path.unlink()
            try:
                missing = subprocess.run(common + ['status'], cwd=root, env=env, stdout=subprocess.PIPE,
                                         stderr=subprocess.PIPE, timeout=30, close_fds=True)
                self.assertNotEqual(missing.returncode, 0)
            finally:
                pointer_path.write_bytes(pointer)
        finally:
            server.shutdown()
            server.server_close()
            thread.join(timeout=10)

    def test_audited_projection_uses_real_module_structure(self):
        root = self.directory()
        for name, function in (('source.py', 'verify_source'), ('snapshot.py', 'verify_snapshot')):
            path = root / name
            original = (ROOT / 'scripts/ci_evidence' / name).read_text()
            path.write_text(original)
            baseline = capture.projected_module(path, 'capture', name[:-3])
            signature = 'def ' + function + '('
            start = original.index(signature)
            body = original.index('\n', original.index('):', start)) + 1
            path.write_text(original[:body] + '    if False: pass\n' + original[body:])
            self.assertEqual(capture.projected_module(path, 'capture', name[:-3]), baseline)
            self.assertNotEqual(capture.projected_module(path, 'verify', name[:-3]),
                                capture.projected_module(ROOT / 'scripts/ci_evidence' / name, 'verify', name[:-3]))
            path.write_text(original + '\ndef newly_added():\n    return 1\n')
            self.assertNotEqual(capture.projected_module(path, 'capture', name[:-3]), baseline)
            path.write_text(original.replace(signature, 'def ' + function + '(extra, ', 1))
            self.assertNotEqual(capture.projected_module(path, 'capture', name[:-3]), baseline)
            path.write_text(original.replace(signature, '@staticmethod\n' + signature, 1))
            self.assertNotEqual(capture.projected_module(path, 'capture', name[:-3]), baseline)
            path.write_text(original + '\n' + function + ' = None\n')
            self.assertNotEqual(capture.projected_module(path, 'capture', name[:-3]), baseline)
        path = root / 'source.py'
        original = (ROOT / 'scripts/ci_evidence/source.py').read_text()
        path.write_text(original.replace("def _time(value):", "def _time(value):\n    if False: pass", 1))
        self.assertNotEqual(capture.projected_module(path, 'capture', 'source'),
                            capture.projected_module(ROOT / 'scripts/ci_evidence/source.py', 'capture', 'source'))

    def test_missing_initial_command_recovered_after_child_kill(self):
        root = self.directory()
        prepare_checkout(root)
        case = root / '.tmp/agent/cases/interrupted'
        case.parent.mkdir(parents=True)
        repository_key, workspace_key = context.workspace_identity(root)
        request = {'kind': 'source', 'task_id': 'fixture', 'repository_key': repository_key,
                   'workspace_key': workspace_key}
        code = '''import json, os, signal, sys
from pathlib import Path
from ci_evidence import store
root, case = map(Path, sys.argv[1:3])
request = json.loads(sys.argv[3])
original = store.publish_bytes
def interrupt(path, data, **kwargs):
    if Path(path).name == "command.json":
        Path(str(path) + ".part.fixture").write_bytes(b"partial")
        os.kill(os.getpid(), signal.SIGKILL)
    return original(path, data, **kwargs)
store.publish_bytes = interrupt
with store.open_case(root, case, request, resume=False, make_current=False):
    pass
'''
        env = dict(os.environ, PYTHONPATH=str(root / 'scripts'))
        child = subprocess.run([sys.executable, '-B', '-c', code, str(root), str(case), json.dumps(request)],
                               cwd=root, env=env, close_fds=True)
        self.assertEqual(child.returncode, -9)
        invocations = case / 'invocations'
        child_dir = next(invocations.iterdir())
        child_id = child_dir.name
        with store.open_case(root, case, request, resume=True, make_current=False) as opened:
            recovery_id = opened[1]
        sidecar = child_dir / ('interruption-' + recovery_id + '.json')
        saved = sidecar.read_bytes()
        record = json.loads(saved)
        self.assertEqual(record['kind'], 'missing_command')
        self.assertIsNone(record['command_sha256'])
        self.assertIsNone(record['actual_exit'])
        self.assertIsNone(record['ended_at'])
        self.assertEqual((invocations / child_id / 'command.json.part.fixture').read_bytes(), b'partial')
        store.record_interruptions(case, 'c' * 32)
        self.assertEqual(sidecar.read_bytes(), saved)
        self.assertEqual(len(list((invocations / child_id).glob('interruption-*.json'))), 1)

    def test_atomic_faults_preserve_immutable_objects_and_orphans(self):
        from unittest.mock import patch
        root = self.directory()
        case = root / 'case'
        (case / 'receipts').mkdir(parents=True)
        target = case / 'input'
        store.publish_bytes(target, b'original')
        with patch.object(store, 'publish_part_noreplace', side_effect=OSError('rename failed')):
            with self.assertRaises(OSError):
                store.publish_bytes(target, b'changed')
        self.assertEqual(target.read_bytes(), b'original')
        inputs = store.file_hashes(root, ['case/input'])
        policy_sha = context.digest(b'policy')
        real_sync = store._fsync_dir
        with patch.object(store, '_fsync_dir', side_effect=OSError('fsync failed')):
            with self.assertRaises(OSError):
                store.publish_receipt(root, case, 'capture', 'a' * 64, inputs, {}, None, policy_sha, inputs)
        self.assertEqual(len(list((case / 'receipts').glob('capture-*.json'))), 1)
        calls = []
        def sync(path):
            calls.append(Path(path))
            real_sync(path)
        with patch.object(store, '_fsync_dir', side_effect=sync):
            receipt, _ = store.publish_receipt(root, case, 'capture', 'a' * 64, inputs, {}, None, policy_sha, inputs)
        self.assertEqual(receipt['result'], 'passed')
        self.assertIn(case / 'receipts', calls)
        self.assertIn(case, calls)
        failed_case = root / 'generation-failure'
        (failed_case / 'raw').mkdir(parents=True)
        (failed_case / 'receipts').mkdir()
        summary_path = failed_case / 'summary.json'
        initial_summary = context.canonical({'state': 'incomplete', 'receipts': {}})
        summary_path.write_bytes(initial_summary)
        def fail_raw(path):
            self.assertEqual(Path(path), failed_case / 'raw')
            raise OSError('raw directory fsync failed')
        with patch.object(capture, '_fsync_dir', side_effect=fail_raw):
            with self.assertRaises(OSError):
                capture.Client(failed_case, {}, 'a' * 32, token='fixture-token')
        self.assertTrue((failed_case / 'raw' / ('a' * 32)).is_dir())
        self.assertEqual(summary_path.read_bytes(), initial_summary)
        self.assertFalse(list((failed_case / 'receipts').iterdir()))

    def test_clean_adoption_ignored_go_inputs_with_unrelated_checkout(self):
        root = self.directory()
        prepare_checkout(root)
        env = self.ignored_nested_checkout(root)
        package = root / 'backend/cmd/verify-ci-profile'
        test_file = package / 'ignored_test.go'
        production_file = package / 'ignored_production.go'
        with (root / '.git/info/exclude').open('a') as exclude:
            exclude.write('\n/backend/cmd/verify-ci-profile/ignored_test.go\n'
                          '/backend/cmd/verify-ci-profile/ignored_production.go\n')
        test_file.write_text('package main\n')
        production_file.write_text('package main\n')
        for path in (test_file, production_file):
            ignored = subprocess.run(['git', 'check-ignore', '-q', '--', path.relative_to(root).as_posix()],
                                     cwd=root, env=env, close_fds=True)
            self.assertEqual(ignored.returncode, 0)
        _, specs = context.verifier_build_inputs(root)
        reported = subprocess.run(['git', 'ls-files', '--others', '--ignored', '--exclude-standard', '-z',
                                   '--', *specs], cwd=root, env=env, check=True, stdout=subprocess.PIPE,
                                  stderr=subprocess.PIPE, close_fds=True).stdout.split(b'\0')
        self.assertIn(b'backend/cmd/verify-ci-profile/ignored_test.go', reported)
        self.assertIn(b'backend/cmd/verify-ci-profile/ignored_production.go', reported)
        index_before = (root / '.git/index').read_bytes()
        with self.assertRaises(context.StaleError):
            context.require_clean_adoption(root)
        self.assertEqual((root / '.git/index').read_bytes(), index_before)
        production_file.unlink()
        context.require_clean_adoption(root)
        self.assertEqual((root / '.git/index').read_bytes(), index_before)

    def test_git_inspection_ignores_inherited_repository_environment(self):
        # Git hooks export GIT_DIR and friends; the tool must still inspect its own checkout.
        root = self.directory()
        prepare_checkout(root)
        identity = context.workspace_identity(root)
        foreign = self.directory()
        clean_env = {key: value for key, value in os.environ.items() if not key.startswith('GIT_')}
        subprocess.run(['git', 'init', '--quiet', str(foreign)], env=clean_env, check=True,
                       stdout=subprocess.PIPE, stderr=subprocess.PIPE, close_fds=True)
        (foreign / 'scripts').mkdir()
        (foreign / 'scripts/ci-evidence.py').write_text('untracked foreign change\n')
        hook_env = {'GIT_DIR': str(foreign / '.git'), 'GIT_WORK_TREE': str(foreign),
                    'GIT_INDEX_FILE': str(foreign / '.git/index')}
        from unittest.mock import patch
        with patch.dict(os.environ, hook_env):
            redirected = subprocess.run(['git', 'rev-parse', '--show-toplevel'], cwd=root, check=True,
                                        stdout=subprocess.PIPE, close_fds=True).stdout.rstrip(b'\n')
            self.assertEqual(Path(os.fsdecode(redirected)).resolve(), foreign.resolve())
            self.assertEqual(context.workspace_identity(root), identity)
            context.require_clean_adoption(root)
            (root / 'scripts/ci-evidence.py').write_text('local change\n')
            with self.assertRaises(context.StaleError):
                context.require_clean_adoption(root)

    def test_clean_adoption_rejects_ignored_embed_directories(self):
        root = self.directory()
        prepare_checkout(root)
        env = self.ignored_nested_checkout(root)
        package = root / 'backend/cmd/verify-ci-profile'
        embedded = package / 'fixture-inputs'
        embedded.mkdir()
        (embedded / 'tracked.txt').write_text('embedded fixture\n')
        (embedded / 'tracked_test.go').write_text('embedded fixture\n')
        (package / 'source_test.go').write_text('package main\n')
        (package / 'data_test.go').write_text('package main\n')
        source_file = package / 'main.go'
        source_file.write_bytes(source_file.read_bytes() +
                                b'\n//go:embed fixture-inputs data_test.go\nvar fixtureInputs string\n')
        git_env = dict(env, GIT_AUTHOR_NAME='Fixture', GIT_AUTHOR_EMAIL='fixture@example.invalid',
                       GIT_COMMITTER_NAME='Fixture', GIT_COMMITTER_EMAIL='fixture@example.invalid',
                       GIT_AUTHOR_DATE='2026-01-01T00:00:00Z', GIT_COMMITTER_DATE='2026-01-01T00:00:00Z')
        subprocess.run(['git', 'add', '--', 'backend/cmd/verify-ci-profile'], cwd=root, env=git_env,
                       check=True, stdout=subprocess.PIPE, stderr=subprocess.PIPE, close_fds=True)
        subprocess.run(['git', 'commit', '--quiet', '-m', 'fixture embedded directory'], cwd=root, env=git_env,
                       check=True, stdout=subprocess.PIPE, stderr=subprocess.PIPE, close_fds=True)
        with (root / '.git/info/exclude').open('a') as exclude:
            exclude.write('\n/backend/cmd/verify-ci-profile/fixture-inputs/opaque/\n'
                          '/backend/cmd/verify-ci-profile/fixture-inputs/opaque_test.go/\n'
                          '/backend/cmd/verify-ci-profile/fixture-inputs/ignored.txt\n'
                          '/backend/cmd/verify-ci-profile/fixture-inputs/ignored_test.go\n')
        index_before = (root / '.git/index').read_bytes()
        for name in ('opaque', 'opaque_test.go', 'untracked', 'untracked_test.go'):
            with self.subTest(name=name):
                directory = embedded / name
                directory.mkdir()
                subprocess.run(['git', 'init', '--quiet', str(directory)], env=env, check=True,
                               stdout=subprocess.PIPE, stderr=subprocess.PIPE, close_fds=True)
                (directory / 'content').write_text('ignored embedded content\n')
                relative = directory.relative_to(root).as_posix() + '/'
                ignored = subprocess.run(['git', 'check-ignore', '-q', '--', relative],
                                         cwd=root, env=env, close_fds=True)
                self.assertEqual(ignored.returncode, 0 if name.startswith('opaque') else 1)
                with self.assertRaises(context.StaleError):
                    context.require_clean_adoption(root)
                self.assertEqual((root / '.git/index').read_bytes(), index_before)
                shutil.rmtree(directory)
        for tracked in (embedded / 'tracked.txt', embedded / 'tracked_test.go', package / 'data_test.go'):
            with self.subTest(tracked=tracked.name):
                original = tracked.read_bytes()
                tracked.write_bytes(original + b'modified embedded content\n')
                with self.assertRaises(context.StaleError):
                    context.require_clean_adoption(root)
                tracked.write_bytes(original)
        source_test = package / 'source_test.go'
        source_test.write_text('package main\n// modified test source\n')
        context.require_clean_adoption(root)
        source_test.write_text('package main\n')
        for name in ('ignored.txt', 'untracked.txt', 'ignored_test.go', 'untracked_test.go'):
            with self.subTest(name=name):
                path = embedded / name
                path.write_text('embedded content\n')
                with self.assertRaises(context.StaleError):
                    context.require_clean_adoption(root)
                path.unlink()
        context.require_clean_adoption(root)
        self.assertEqual((root / '.git/index').read_bytes(), index_before)
        tracked = embedded / 'tracked_test.go'
        original = tracked.read_bytes()
        tracked.write_bytes(original + b'staged embedded content\n')
        subprocess.run(['git', 'add', '--', str(tracked.relative_to(root))], cwd=root, env=git_env,
                       check=True, stdout=subprocess.PIPE, stderr=subprocess.PIPE, close_fds=True)
        tracked.write_bytes(original)
        with self.assertRaises(context.StaleError):
            context.require_clean_adoption(root)

    def test_make_current_rechecks_dirty_inputs_under_lock(self):
        root = self.directory()
        prepare_checkout(root)
        agent = root / '.tmp/agent'
        (agent / 'cases').mkdir(parents=True)
        repository_key, workspace_key = context.workspace_identity(root)
        request = {'kind': 'source', 'task_id': 'fixture', 'repository_key': repository_key,
                   'workspace_key': workspace_key}
        context.require_clean_adoption(root)
        (root / 'scripts/ci_evidence/source.py').write_text('changed after preflight\n')
        case = agent / 'cases/dirty'
        with self.assertRaises(context.StaleError):
            with store.open_case(root, case, request, resume=False, make_current=True):
                self.fail('dirty adoption accepted')
        self.assertFalse((root / '.tmp/ci-evidence/current-evidence.json').exists())
        record = json.loads(next((case / 'invocations').glob('*/command.json')).read_bytes())
        self.assertEqual((record['exit'], record['stderr']), (6, 'E_STALE'))

    def refresh_observation_fixture(self, *, fallback=False):
        """Expose recorded terminal runs through an in-memory read-only GitHub client."""
        fixture = ROOT / 'scripts/testdata/ci-evidence/snapshots.zip'
        with zipfile.ZipFile(fixture) as archive:
            files = {info.filename.split('/', 1)[1]: archive.read(info) for info in archive.infolist()
                     if info.filename.startswith('terminal/')}
        files = self.modern_snapshot_files({'terminal': files})['terminal']
        def read(name):
            return json.loads(files[name])
        records = [json.loads(raw) for name, raw in files.items() if name.startswith('record-')]
        src = next(item for item in records if item['mode'] == 'source')
        meta = next(item for item in records if item['mode'] == 'metadata')
        runs = [json.loads(raw) for name, raw in files.items() if name.startswith('run-') and not name.startswith('run-final-')]
        source_run = next(run for run in runs if run['id'] == src['run_id'])
        ci_run = next(run for run in runs if run['id'] == meta['run_id'])
        title_run = next(run for run in runs if run['path'].endswith('pr-metadata.yml'))
        pr = read('pr.json')
        source_spec = {'run_id': src['run_id'], 'attempt': src['run_attempt'], 'event': 'pull_request',
                       'head_sha': src['pull_request']['head_sha'], 'branch': src['pull_request']['head_ref'],
                       'checkout_sha': src['checkout_sha'], 'checkout_tree': src['checkout_tree']}
        workflow = files['workflow.yml']
        blob = hashlib.sha1(b'blob ' + str(len(workflow)).encode() + b'\0' + workflow).hexdigest()
        obj = {'kind': 'source', 'expected': 'success', 'repository': src['repository'],
               'repository_id': src['repository_id'], 'source': source_spec, 'workflow_blob': blob,
               'pr': {'number': pr['number'], 'head_ref': pr['head']['ref'], 'head_sha': pr['head']['sha'],
                      'base_ref': pr['base']['ref'], 'base_sha': pr['base']['sha'], 'merge_sha': pr['merge_commit_sha']}}
        prefix = '/repos/' + obj['repository'] + '/'
        jobs = {run['id']: read(f"jobs-{run['id']}-{run['run_attempt']}.json")[0]['jobs'] for run in runs}
        artifacts = {run['id']: read(f"artifacts-{run['id']}.json")[0]['artifacts'] for run in runs}
        all_checks = {}
        for run in runs:
            for check in read(f"suite-{run['check_suite_id']}.json")[0]['check_runs']:
                all_checks[check['id']] = check
        def check_for(run, name):
            job = next(item for item in jobs[run['id']] if item['name'] == name)
            return all_checks[int(job['check_run_url'].rsplit('/', 1)[1])]
        old_title = json.loads(json.dumps(title_run))
        old_title['id'] += 10000000000
        old_title['check_suite_id'] += 10000000000
        old_title_jobs = json.loads(json.dumps(jobs[title_run['id']]))
        old_title_check = json.loads(json.dumps(check_for(title_run, 'PR Title')))
        old_title_check['id'] += 10000000000
        old_title_check['check_suite']['id'] = old_title['check_suite_id']
        old_title_jobs[0]['run_id'] = old_title['id']
        old_title_jobs[0]['check_run_url'] = 'https://api.github.com' + prefix + 'check-runs/' + str(old_title_check['id'])
        jobs[old_title['id']] = old_title_jobs
        all_checks[old_title_check['id']] = old_title_check
        old_source = source_run
        ci_names = (*snapshot.NAMES, source.ci_attempt.GATE)
        old_source_checks = {name: check_for(source_run, name) for name in ci_names}
        if fallback:
            old_source = json.loads(json.dumps(source_run))
            old_source['id'] += 10000000000
            old_source['check_suite_id'] += 10000000000
            old_jobs = json.loads(json.dumps(jobs[source_run['id']]))
            for job in old_jobs:
                job['run_id'] = old_source['id']
                if job['name'] in ci_names:
                    old_check = json.loads(json.dumps(old_source_checks[job['name']]))
                    old_check['id'] += 10000000000
                    old_check['check_suite']['id'] = old_source['check_suite_id']
                    job['check_run_url'] = 'https://api.github.com' + prefix + 'check-runs/' + str(old_check['id'])
                    all_checks[old_check['id']] = old_check
                    old_source_checks[job['name']] = old_check
            jobs[old_source['id']] = old_jobs
        baseline = {'context': obj, 'runs': {'source': old_source, 'title': old_title},
                    'checks': dict(old_source_checks, **{'PR Title': old_title_check})}
        declared_ci = source_run if fallback else ci_run
        request = {'ci': {'run_id': declared_ci['id'], 'attempt': declared_ci['run_attempt']},
                   'title': {'run_id': title_run['id'], 'attempt': title_run['run_attempt']}}
        relevant_runs = [old_source, old_title, declared_ci, title_run]
        required = list(old_source_checks.values()) + [old_title_check] + [check_for(declared_ci, name) for name in ci_names] + [check_for(title_run, 'PR Title')]
        protection = read('protection.json')
        case = self.directory()
        (case / 'raw/observation').mkdir(parents=True)
        (case / 'artifacts').mkdir()
        for name, raw in files.items():
            if name.startswith('candidate-'):
                (case / 'artifacts' / (name.rsplit('-', 1)[1])).write_bytes(raw)
        observation = case / 'raw/observation'
        (observation / 'record.json').write_bytes(context.canonical(src))
        (observation / 'workflow.yml').write_bytes(workflow)
        (observation / 'artifacts.json').write_bytes(files[f"artifacts-{source_run['id']}.json"])
        (observation / 'jobs.json').write_bytes(files[f"jobs-{source_run['id']}-{source_run['run_attempt']}.json"])

        class Client:
            def __init__(self):
                self.required = required
                self.runs = relevant_runs
                self.pr = pr
                self.protection = protection
                self.protection_reads = 0
                self.drift_second_protection = False
                self.jobs = jobs
                self.base_ref = {'ref': 'refs/heads/' + obj['pr']['base_ref'],
                                 'object': {'type': 'commit', 'sha': obj['pr']['base_sha']}}
                self.merge_ref = {'ref': 'refs/pull/' + str(obj['pr']['number']) + '/merge',
                                  'object': {'type': 'commit', 'sha': obj['pr']['merge_sha']}}
                self.commit = {'sha': source_spec['checkout_sha'], 'tree': {'sha': source_spec['checkout_tree']},
                               'parents': [{'sha': obj['pr']['base_sha']}, {'sha': obj['pr']['head_sha']}]}
                self.graphql_error = False
                self.graphql_duplicate = False
                self.graphql_duplicate_surface = None
                self.graphql_merge_rollup = None
                self.graphql_broken_cursor = False
                self.graphql_paginated = False
                self.graphql_merge_state = 'CLEAN'
                self.graphql_gate_required = True
                self.graphql_base_oid = obj['pr']['base_sha']
                self.graphql_base_target = obj['pr']['base_sha']
                self.pr_reads = 0
                self.drift_second_pr_base = False
                self.drift_second_checks = False
                self.check_calls = 0
            def change_keys(self, keys):
                record = dict(meta, change_keys=keys)
                raw = zip_bytes({'record.json': context.canonical(record)})
                artifact = next(item for item in artifacts[ci_run['id']]
                                if item['name'] == f"ci-event-{ci_run['id']}-{ci_run['run_attempt']}")
                artifact['digest'] = 'sha256:' + hashlib.sha256(raw).hexdigest()
                (case / 'artifacts' / (str(artifact['id']) + '.zip')).write_bytes(raw)

            def mutate_meta_record(self, **updates):
                record = dict(meta, **updates)
                raw = zip_bytes({'record.json': context.canonical(record)})
                artifact = next(item for item in artifacts[ci_run['id']]
                                if item['name'] == f"ci-event-{ci_run['id']}-{ci_run['run_attempt']}")
                artifact['digest'] = 'sha256:' + hashlib.sha256(raw).hexdigest()
                (case / 'artifacts' / (str(artifact['id']) + '.zip')).write_bytes(raw)

            def json(self, method, path, payload=None):
                if method == 'POST':
                    if self.graphql_error:
                        return {'errors': [{'message': 'fixture error'}]}, None
                    query = payload['query']
                    surface = 'head' if 'commits(last: 1)' in query else 'merge' if 'potentialMergeCommit' in query else 'direct'
                    nodes = [{'__typename': 'CheckRun', 'databaseId': check['id'], 'name': check['name'],
                              'status': 'COMPLETED', 'conclusion': 'SUCCESS',
                              'isRequired': self.graphql_gate_required if check['name'] == source.ci_attempt.GATE else True,
                              'checkSuite': {'databaseId': check['check_suite']['id'], 'app': {'databaseId': 15368}}}
                             for check in self.required]
                    if self.graphql_duplicate or self.graphql_duplicate_surface == surface:
                        nodes.append(nodes[0])
                    if self.graphql_broken_cursor:
                        page_info = {'hasNextPage': True, 'endCursor': ''}
                        page_nodes = nodes
                    elif self.graphql_paginated and 'after: "cursor-1"' not in query:
                        page_info = {'hasNextPage': True, 'endCursor': 'cursor-1'}
                        page_nodes = nodes[:4]
                    else:
                        page_info = {'hasNextPage': False, 'endCursor': None}
                        page_nodes = nodes[4:] if self.graphql_paginated else nodes
                    rollup = {'contexts': {'nodes': page_nodes, 'pageInfo': page_info}}
                    merge_rollup = rollup if (self.graphql_merge_rollup or self.graphql_duplicate_surface == 'merge') else None
                    node = {'headRefOid': source_spec['head_sha'], 'baseRefOid': self.graphql_base_oid,
                            'baseRef': {'target': {'oid': self.graphql_base_target}},
                            'mergeable': 'MERGEABLE', 'mergeStateStatus': self.graphql_merge_state, 'state': 'OPEN',
                            'merged': False, 'isDraft': False, 'statusCheckRollup': rollup,
                            'commits': {'nodes': [{'commit': {'oid': source_spec['head_sha'], 'statusCheckRollup': rollup}}]},
                            'potentialMergeCommit': {'oid': source_spec['checkout_sha'], 'statusCheckRollup': merge_rollup}}
                    return {'data': {'repository': {'pullRequest': node}}}, None
                if path == prefix + 'pulls/' + str(pr['number']):
                    self.pr_reads += 1
                    if self.drift_second_pr_base and self.pr_reads > 1:
                        changed = json.loads(json.dumps(self.pr))
                        changed['base']['sha'] = 'f' * 40
                        return changed, None
                    return self.pr, None
                if path == prefix + 'git/ref/heads/' + urllib.parse.quote(obj['pr']['base_ref'], safe=''):
                    return self.base_ref, None
                if path == prefix + 'git/ref/pull/' + str(obj['pr']['number']) + '/merge':
                    return self.merge_ref, None
                if path == prefix + 'git/commits/' + obj['pr']['merge_sha']:
                    return self.commit, None
                if '/protection' in path:
                    self.protection_reads += 1
                    if self.drift_second_protection and self.protection_reads > 1:
                        changed = json.loads(json.dumps(self.protection))
                        changed['required_status_checks']['checks'] = [
                            check for check in changed['required_status_checks']['checks']
                            if check['context'] != source.ci_attempt.GATE]
                        return changed, None
                    return self.protection, None
                if '/contents/.github/workflows/ci.yml?' in path:
                    return {'encoding': 'base64', 'content': base64.b64encode(workflow).decode(), 'sha': blob}, None
                if '/check-runs?filter=' in path:
                    self.check_calls += 1
                    items = list(self.required)
                    if self.drift_second_checks and self.check_calls >= 3:
                        items[0] = dict(items[0], id=items[0]['id'] + 777777)
                    return {'total_count': len(items), 'check_runs': items}, None
                if '/check-runs/' in path:
                    return all_checks[int(path.rsplit('/', 1)[1])], None
                if '/actions/runs?' in path:
                    return {'total_count': len(self.runs), 'workflow_runs': self.runs}, None
                if '/actions/runs/' in path:
                    parts = path.split('/actions/runs/', 1)[1].split('/')
                    rid = int(parts[0])
                    if len(parts) > 2 and parts[1] == 'attempts':
                        return {'total_count': len(jobs[rid]), 'jobs': jobs[rid]}, None
                    if len(parts) > 1 and parts[1].startswith('artifacts'):
                        return {'total_count': len(artifacts[rid]), 'artifacts': artifacts[rid]}, None
                    return next(run for run in self.runs if run['id'] == rid), None
                raise AssertionError('unexpected fixture path: ' + path)

        complete_summary = {'observation': 'raw/observation', 'state': 'complete', 'verification': 'passed',
                            'receipts': {stage: {'path': stage + '.json', 'sha256': '0' * 64} for stage in cli.STAGES}}
        return obj, case, complete_summary, {'request': request, 'baseline': baseline}, Client()

    def test_source_pr_authority_uses_current_refs_and_checkout_parents(self):
        import copy

        obj, case, summary, declared, api = self.refresh_observation_fixture(fallback=True)
        api.pr['base']['sha'] = 'f' * 40
        self.assertNotEqual(api.pr['base']['sha'], obj['pr']['base_sha'])
        self.assertEqual(cli.observe_authority(api, obj)['pr'], api.pr)
        self.assertEqual(cli.refresh(obj, case, summary, client=api, observation=declared),
                         ('eligible_at_observation', False))

        mutations = (
            ('base tip', lambda a: a.base_ref['object'].update(sha='f' * 40)),
            ('base ref name', lambda a: a.base_ref.update(ref='refs/heads/other')),
            ('base ref type', lambda a: a.base_ref['object'].update(type='tag')),
            ('merge tip', lambda a: a.merge_ref['object'].update(sha='f' * 40)),
            ('merge ref name', lambda a: a.merge_ref.update(ref='refs/pull/1/merge')),
            ('merge ref type', lambda a: a.merge_ref['object'].update(type='tag')),
            ('head', lambda a: a.pr['head'].update(sha='f' * 40)),
            ('head ref', lambda a: a.pr['head'].update(ref='other')),
            ('base ref', lambda a: a.pr['base'].update(ref='other')),
            ('merge sha', lambda a: a.pr.update(merge_commit_sha='f' * 40)),
            ('commit sha', lambda a: a.commit.update(sha='f' * 40)),
            ('tree', lambda a: a.commit['tree'].update(sha='f' * 40)),
            ('first parent', lambda a: a.commit['parents'][0].update(sha='f' * 40)),
            ('second parent', lambda a: a.commit['parents'][1].update(sha='f' * 40)),
            ('parent order', lambda a: a.commit['parents'].reverse()),
            ('extra parent', lambda a: a.commit['parents'].append({'sha': 'f' * 40})),
            ('missing parent', lambda a: a.commit['parents'].pop()),
        )
        for label, mutate in mutations:
            with self.subTest(drift=label):
                candidate = copy.deepcopy(api)
                mutate(candidate)
                with self.assertRaises(context.StaleError):
                    cli.observe_authority(candidate, obj)
                self.assertEqual(cli.refresh(obj, case, summary, client=candidate, observation=declared),
                                 ('blocked', True))

        metadata_obj, metadata_case, metadata_summary, metadata_declared, metadata_api = self.refresh_observation_fixture()
        metadata_api.pr['base']['sha'] = 'f' * 40
        metadata_api.mutate_meta_record(pull_request=cli.classifier().snapshot(metadata_api.pr, metadata_obj['pr']['number']))
        self.assertEqual(cli.refresh(metadata_obj, metadata_case, metadata_summary, client=metadata_api,
                                     observation=metadata_declared), ('blocked', True))

    def test_source_ref_drift_precedes_unavailable_commit(self):
        for stale_ref in ('base_ref', 'merge_ref', None):
            with self.subTest(stale_ref=stale_ref):
                obj, case, summary, declared, api = self.refresh_observation_fixture(fallback=True)
                if stale_ref:
                    getattr(api, stale_ref)['object']['sha'] = 'f' * 40
                original = api.json
                calls = []

                def unavailable_commit(method, path, payload=None):
                    calls.append(path)
                    if '/git/commits/' in path:
                        raise capture.TransportError('commit unavailable')
                    return original(method, path, payload)

                api.json = unavailable_commit
                expected = ('blocked', True) if stale_ref else ('unknown', False)
                self.assertEqual(cli.refresh(obj, case, summary, client=api, observation=declared), expected)
                self.assertEqual(any('/git/commits/' in path for path in calls), stale_ref is None)
                calls.clear()
                if stale_ref:
                    with self.assertRaises(context.StaleError):
                        cli.final_authority(api, obj, None, None)
                    self.assertFalse(any('/git/commits/' in path for path in calls))

    def test_source_pr_offline_checkout_and_original_record(self):
        from unittest.mock import patch

        obj, case, _, _, api = self.refresh_observation_fixture()
        observation = case / 'raw/observation'
        obj['workflow_head_sha'] = obj['source']['head_sha']
        run = next(item for item in api.runs if item['id'] == obj['source']['run_id'])
        for name in ('run.json', 'final-run.json'):
            (observation / name).write_bytes(context.canonical(run))
        prefix = '/repos/' + obj['repository'] + '/'
        rid, attempt = obj['source']['run_id'], obj['source']['attempt']
        links = [{'path': prefix + f'actions/runs/{rid}/attempts/{attempt}/jobs?per_page=100', 'link': None},
                 {'path': prefix + f'actions/runs/{rid}/artifacts?per_page=100', 'link': None}]
        (observation / 'rest-pagination.json').write_bytes(context.canonical(links))
        artifacts = json.loads((observation / 'artifacts.json').read_bytes())[0]['artifacts']
        jobs = api.jobs[rid]
        artifact, provenance = source.select_attempt_artifact(artifacts, jobs, run, attempt,
            f'ci-event-{rid}-{attempt}', 'CI Event Classification', 'Upload CI event record',
            repository_id=obj['repository_id'])
        archive = case / 'artifacts' / (str(artifact['id']) + '.zip')
        archive.with_suffix('.json').write_bytes(context.canonical({'artifact': artifact, 'provenance': provenance,
                                                                    'zip_sha256': source.digest(archive.read_bytes())}))
        record = json.loads((observation / 'record.json').read_bytes())
        source.validate_source_record(obj, record, cli.classifier())
        with self.assertRaises(RuntimeError):
            source.validate_source_record(obj, dict(record, pull_request=None), cli.classifier())
        commit_path = observation / 'checkout-commit.json'
        with patch.object(capture, 'verify_saved_contents', side_effect=RuntimeError('workflow reached')):
            commit_path.write_bytes(context.canonical(api.commit))
            with self.assertRaisesRegex(RuntimeError, 'workflow reached'):
                source.verify_source(obj, case, observation, '/unused')
            for parents in ([api.commit['parents'][1], api.commit['parents'][0]], api.commit['parents'][:1],
                            api.commit['parents'] + [{'sha': 'f' * 40}]):
                commit_path.write_bytes(context.canonical(dict(api.commit, parents=parents)))
                with self.assertRaisesRegex(RuntimeError, 'checkout parent mismatch'):
                    source.verify_source(obj, case, observation, '/unused')

        class CaptureClient:
            def __init__(self, target, checkout):
                self.observation = target
                self.checkout = checkout

            def rest(self, name, path, paginate=False):
                if name == 'run.json':
                    return run
                if name == 'jobs.json':
                    return [{'total_count': len(jobs), 'jobs': jobs}]
                if name == 'artifacts.json':
                    return [{'total_count': len(artifacts), 'artifacts': artifacts}]
                if name == 'checkout-commit.json':
                    return self.checkout
                raise RuntimeError('workflow reached')

        with patch.object(source, 'get_artifact', return_value=archive):
            for checkout, expected in ((api.commit, 'workflow reached'),
                                       (dict(api.commit, parents=api.commit['parents'][::-1]),
                                        'checkout parent mismatch')):
                target = self.directory()
                with self.assertRaisesRegex(RuntimeError, expected):
                    source.collect_source(obj, case, CaptureClient(target, checkout), '/unused')

    def frozen_refresh_baseline_fixture(self, *, fallback=False, current_identities=False, modern=False, stale=False):
        obj, case, _, declared, api = self.refresh_observation_fixture(fallback=fallback)
        if stale:
            api.pr['base']['sha'] = 'f' * 40
        obj['task_id'] = 'fixture'
        obj['workflow_head_sha'] = obj['source']['head_sha']
        obj['metadata'] = None
        obj['title'] = None
        obj['predecessor'] = None
        obj['schema_version'] = 1
        obj['repository_key'], obj['workspace_key'] = context.workspace_identity(ROOT)
        verifier = case / 'raw/observation/record.json'
        workflow = (case / 'raw/observation/workflow.yml').read_bytes()

        def populate_case(target_case, target_obj, source_run_obj, title_run_obj, checks_map):
            for name in ('raw', 'artifacts'):
                (target_case / name).mkdir(mode=0o700, exist_ok=True)
                (target_case / name).chmod(0o700)
            for name in ('receipts', 'invocations'):
                (target_case / name).mkdir(mode=0o700, exist_ok=True)
                (target_case / name).chmod(0o700)
            obs_dir = target_case / 'raw/observation'
            obs_dir.mkdir(mode=0o700, exist_ok=True)
            src_rec = context.strict_json((case / 'raw/observation/record.json').read_bytes())
            src_rec = dict(src_rec, run_id=source_run_obj['id'], run_attempt=source_run_obj['run_attempt'])
            (obs_dir / 'record.json').write_bytes(context.canonical(src_rec))
            (obs_dir / 'workflow.yml').write_bytes(workflow)
            (obs_dir / 'jobs.json').write_bytes(context.canonical([{'total_count': len(api.jobs[source_run_obj['id']]),
                                                                    'jobs': api.jobs[source_run_obj['id']]}]))
            if not (obs_dir / 'artifacts.json').exists():
                shutil.copy2(case / 'raw/observation/artifacts.json', obs_dir / 'artifacts.json')
            raw_ctx = context.canonical(target_obj)
            cid = context.digest(raw_ctx)
            (target_case / 'context.json').write_bytes(raw_ctx)
            auth_dir = target_case / 'raw/final'
            auth_dir.mkdir(mode=0o700)
            auth_path = auth_dir / 'authority-final.json'
            adopt = cli.adoption_identity('source', verifier) if current_identities else {}
            auth_path.write_bytes(context.canonical({'live_eligibility': 'eligible_at_observation',
                                                     'adoption_identity': adopt}))
            prefix = '/repos/' + target_obj['repository'] + '/'
            head = target_obj['source']['head_sha']
            base_runs = [source_run_obj, title_run_obj]
            base_checks = [checks_map[name] for name in (*snapshot.NAMES, source.ci_attempt.GATE, 'PR Title')]
            log = []

            def response(path, value, link=None):
                name = 'response-' + format(len(log) + 1, '032x') + '.json'
                (auth_dir / name).write_bytes(context.canonical(value))
                log.append({'method': 'GET', 'path': path, 'raw': name, 'link': link})

            response(prefix + 'commits/' + head + '/check-runs?filter=latest&per_page=100',
                     {'total_count': len(base_checks), 'check_runs': base_checks})
            response(prefix + 'actions/runs?event=pull_request&head_sha=' + head + '&per_page=100',
                     {'total_count': len(base_runs), 'workflow_runs': base_runs})
            response(prefix + 'pulls/' + str(target_obj['pr']['number']), api.pr)
            if modern:
                second_pr = json.loads(json.dumps(api.pr))
                second_pr['base']['sha'] = 'e' * 40
                response(prefix + 'pulls/' + str(target_obj['pr']['number']), second_pr)
                response(prefix + 'git/ref/heads/' + urllib.parse.quote(target_obj['pr']['base_ref'], safe=''), api.base_ref)
                response(prefix + 'git/ref/pull/' + str(target_obj['pr']['number']) + '/merge', api.merge_ref)
            response(prefix + 'git/commits/' + target_obj['source']['checkout_sha'],
                     api.commit if modern else {'sha': target_obj['source']['checkout_sha'],
                                                'tree': {'sha': target_obj['source']['checkout_tree']}})
            for run in base_runs:
                response(prefix + 'actions/runs/' + str(run['id']), run)
                run_jobs = api.jobs[run['id']]
                response(prefix + f"actions/runs/{run['id']}/attempts/{run['run_attempt']}/jobs?per_page=100",
                         {'total_count': len(run_jobs), 'jobs': run_jobs})
            for check in base_checks:
                response(prefix + 'check-runs/' + str(check['id']), check)
            (auth_dir / 'authority-requests.json').write_bytes(context.canonical(log))
            paths = [item.relative_to(ROOT).as_posix() for item in auth_dir.iterdir()]
            paths.append((obs_dir / 'jobs.json').relative_to(ROOT).as_posix())
            paths.append((obs_dir / 'record.json').relative_to(ROOT).as_posix())
            paths.append((obs_dir / 'workflow.yml').relative_to(ROOT).as_posix())
            inputs = store.file_hashes(ROOT, paths)
            dependencies, refs = {}, {}
            for stage in cli.STAGES:
                ver_sha = cli.identity(stage, 'source', verifier) if current_identities else 'a' * 64
                receipt, sha = store.publish_receipt(ROOT, target_case, stage, cid, inputs, dependencies,
                                                     ver_sha, cli.policy(stage, 'source'), {})
                receipt_path = next(p for p in (target_case / 'receipts').glob(stage + '-*.json')
                                    if hashlib.sha256(p.read_bytes()).hexdigest() == sha)
                refs[stage] = {'path': receipt_path.name, 'sha256': sha}
                dependencies[stage] = sha
            summary = {'schema_version': 1, 'context_sha256': cid, 'state': 'complete', 'verification': 'passed',
                       'live_eligibility': 'eligible_at_observation', 'missing_stages': [],
                       'observed_at': receipt['observed_at'], 'observation': 'raw/observation',
                       'authority_path': 'raw/final/authority-final.json', 'receipts': refs,
                       'profile_verifier': verifier.relative_to(ROOT).as_posix()}
            raw_sum = context.canonical(summary)
            (target_case / 'summary.json').write_bytes(raw_sum)
            return cid, raw_sum, auth_dir

        baseline = declared['baseline']
        if fallback:
            base_case = self.directory()
            base_obj = json.loads(json.dumps(obj))
            base_obj['source']['run_id'] = baseline['runs']['source']['id']
            base_obj['source']['attempt'] = baseline['runs']['source']['run_attempt']
            base_id, base_raw_summary, authority_dir = populate_case(
                base_case, base_obj, baseline['runs']['source'], baseline['runs']['title'], baseline['checks'])
            current_checks = {name: next(c for c in api.required if c['name'] == name and c['id'] != baseline['checks'][name]['id'])
                              for name in (*snapshot.NAMES, source.ci_attempt.GATE, 'PR Title')}
            current_source_run = next(r for r in api.runs if r['id'] == obj['source']['run_id'])
            current_title_run = next(r for r in api.runs if r['id'] == declared['request']['title']['run_id'])
            case_id, _, _ = populate_case(case, obj, current_source_run, current_title_run, current_checks)
            frozen = base_case / 'frozen.json'
            frozen.write_bytes(base_raw_summary)
            request = dict(declared['request'], schema_version=1, source_context_sha256=case_id,
                           baseline={'case': base_case.relative_to(ROOT).as_posix(), 'context_sha256': base_id,
                                     'summary': frozen.relative_to(ROOT).as_posix(), 'sha256': context.digest(base_raw_summary)})
            return obj, case, request, verifier, authority_dir, api, base_case
        case_id, raw_summary, authority_dir = populate_case(
            case, obj, baseline['runs']['source'], baseline['runs']['title'], baseline['checks'])
        frozen = case / 'frozen.json'
        frozen.write_bytes(raw_summary)
        request = dict(declared['request'], schema_version=1, source_context_sha256=case_id,
                       baseline={'case': case.relative_to(ROOT).as_posix(), 'context_sha256': case_id,
                                 'summary': frozen.relative_to(ROOT).as_posix(), 'sha256': context.digest(raw_summary)})
        return obj, case, request, verifier, authority_dir, api

    def test_source_refresh_observation_metadata_and_readonly(self):
        from contextlib import redirect_stderr, redirect_stdout
        from unittest.mock import patch

        obj, case, summary, declared, client = self.refresh_observation_fixture()
        before = {path.relative_to(case): path.read_bytes() for path in case.rglob('*') if path.is_file()}
        self.assertEqual(cli.refresh(obj, case, summary, client=client, observation=declared), ('eligible_at_observation', False))
        item, target, saved, explicit, api = self.refresh_observation_fixture()
        api.graphql_base_oid = 'f' * 40
        self.assertEqual(cli.refresh(item, target, saved, client=api, observation=explicit), ('blocked', False))
        item, target, saved, explicit, api = self.refresh_observation_fixture()
        api.drift_second_pr_base = True
        self.assertEqual(cli.refresh(item, target, saved, client=api, observation=explicit), ('blocked', True))
        item, target, saved, explicit, api = self.refresh_observation_fixture(fallback=True)
        api.pr['base']['sha'] = 'f' * 40
        api.graphql_base_oid = 'f' * 40
        self.assertEqual(cli.refresh(item, target, saved, client=api, observation=explicit), ('eligible_at_observation', False))
        api.graphql_base_target = 'e' * 40
        self.assertEqual(cli.refresh(item, target, saved, client=api, observation=explicit), ('blocked', False))
        self.assertEqual(cli.refresh(obj, case, summary, client=client), ('blocked', False))
        client.required.reverse()
        client.runs.reverse()
        self.assertEqual(cli.refresh(obj, case, summary, client=client, observation=declared), ('eligible_at_observation', False))
        client.graphql_paginated = True
        self.assertEqual(cli.refresh(obj, case, summary, client=client, observation=declared), ('eligible_at_observation', False))
        client.required.append(dict(client.required[0], id=999999999999))
        self.assertEqual(cli.refresh(obj, case, summary, client=client, observation=declared), ('blocked', False))
        self.assertEqual(before, {path.relative_to(case): path.read_bytes() for path in case.rglob('*') if path.is_file()})
        for keys in (['body'], ['title'], ['body', 'title']):
            with self.subTest(change_keys=keys):
                item, target, saved, explicit, api = self.refresh_observation_fixture()
                api.change_keys(keys)
                files_before = {path.relative_to(target): path.read_bytes() for path in target.rglob('*') if path.is_file()}
                self.assertEqual(cli.refresh(item, target, saved, client=api, observation=explicit), ('eligible_at_observation', False))
                self.assertEqual(files_before, {path.relative_to(target): path.read_bytes() for path in target.rglob('*') if path.is_file()})
        for failure in ('graphql_error', 'graphql_duplicate', 'graphql_broken_cursor', 'graphql_merge_state'):
            with self.subTest(failure=failure):
                item, target, saved, explicit, api = self.refresh_observation_fixture()
                setattr(api, failure, 'DIRTY' if failure == 'graphql_merge_state' else True)
                self.assertEqual(cli.refresh(item, target, saved, client=api, observation=explicit), ('blocked', False))
        for dup_surface in ('head', 'merge', 'direct'):
            with self.subTest(dup_surface=dup_surface):
                item, target, saved, explicit, api = self.refresh_observation_fixture()
                api.graphql_paginated = True
                api.graphql_duplicate_surface = dup_surface
                self.assertEqual(cli.refresh(item, target, saved, client=api, observation=explicit), ('blocked', False))
        item, target, saved, explicit, api = self.refresh_observation_fixture()
        api.drift_second_checks = True
        self.assertEqual(cli.refresh(item, target, saved, client=api, observation=explicit), ('blocked', True))
        for bad_meta in (
            {'checkout_sha': 'f' * 40, 'event_sha': 'f' * 40, 'pull_request': dict(cli.classifier().snapshot(client.pr, obj['pr']['number']), merge_sha='f' * 40)},
            {'checkout_tree': 'f' * 40},
            {'mode': 'source', 'reason': 'source-event', 'source_run': None, 'action': 'synchronize', 'change_keys': None},
            {'change_keys': ['base']},
        ):
            with self.subTest(bad_meta=list(bad_meta.keys())):
                item, target, saved, explicit, api = self.refresh_observation_fixture()
                api.mutate_meta_record(**bad_meta)
                self.assertEqual(cli.refresh(item, target, saved, client=api, observation=explicit), ('blocked', True))
        for old_role in ('ci', 'title'):
            with self.subTest(old_as_current=old_role):
                item, target, saved, explicit, api = self.refresh_observation_fixture()
                base_run = explicit['baseline']['runs']['source' if old_role == 'ci' else 'title']
                explicit['request'][old_role] = {'run_id': base_run['id'], 'attempt': base_run['run_attempt']}
                self.assertEqual(cli.refresh(item, target, saved, client=api, observation=explicit), ('blocked', False))
        item, target, saved, explicit, api = self.refresh_observation_fixture()
        ci_id = explicit['request']['ci']['run_id']
        next(run for run in api.runs if run['id'] == ci_id)['run_attempt'] += 1
        self.assertEqual(cli.refresh(item, target, saved, client=api, observation=explicit), ('blocked', True))
        item, target, saved, explicit, api = self.refresh_observation_fixture()
        api.protection['required_status_checks']['strict'] = False
        self.assertEqual(cli.refresh(item, target, saved, client=api, observation=explicit), ('blocked', False))
        item, target, saved, explicit, api = self.refresh_observation_fixture()
        api.graphql_gate_required = False
        self.assertEqual(cli.refresh(item, target, saved, client=api, observation=explicit), ('blocked', False))
        item, target, saved, explicit, api = self.refresh_observation_fixture()
        api.drift_second_protection = True
        self.assertEqual(cli.refresh(item, target, saved, client=api, observation=explicit), ('blocked', True))
        item, target, saved, explicit, api = self.refresh_observation_fixture()
        api.protection['required_status_checks']['checks'] = [
            check for check in api.protection['required_status_checks']['checks']
            if check['context'] != source.ci_attempt.GATE]
        self.assertEqual(cli.refresh(item, target, saved, client=api, observation=explicit), ('blocked', False))
        item, target, saved, explicit, api = self.refresh_observation_fixture()
        with zipfile.ZipFile(ROOT / 'scripts/testdata/ci-evidence/snapshots.zip') as archive:
            gate_name = snapshot.inventory(archive.read('terminal/workflow.yml'))[snapshot.NAMES[0]][0]
        job = next(job for job in api.jobs[explicit['request']['ci']['run_id']] if job['name'] == snapshot.NAMES[0])
        next(step for step in job['steps'] if step['name'] == gate_name)['conclusion'] = 'success'
        self.assertEqual(cli.refresh(item, target, saved, client=api, observation=explicit), ('blocked', False))
        for workflow in ('.github/workflows/ci.yml', '.github/workflows/pr-metadata.yml'):
            with self.subTest(extra_workflow=workflow):
                item, target, saved, explicit, api = self.refresh_observation_fixture()
                extra = dict(api.runs[0], id=999999999999, path=workflow)
                api.runs.append(extra)
                self.assertEqual(cli.refresh(item, target, saved, client=api, observation=explicit), ('blocked', False))
        item, target, saved, explicit, api = self.refresh_observation_fixture()
        old_id = explicit['baseline']['runs']['title']['id']
        index = next(index for index, run in enumerate(api.runs) if run['id'] == old_id)
        api.runs[index] = dict(api.runs[index], run_attempt=api.runs[index]['run_attempt'] + 1)
        self.assertEqual(cli.refresh(item, target, saved, client=api, observation=explicit), ('blocked', True))
        item, target, saved, explicit, api = self.refresh_observation_fixture()
        def unavailable(*args, **kwargs):
            raise capture.TransportError('secret-canary-token https://secret.example/api')
        api.json = unavailable
        self.assertEqual(cli.refresh(item, target, saved, client=api, observation=explicit), ('unknown', False))

        # End-to-end CLI status --refresh --observation, stale current identity, post-resume frozen baseline, and canary-free unknown
        obj_cli, case_cli, req_cli, verifier_cli, _, api_cli = self.frozen_refresh_baseline_fixture(current_identities=True)
        req_file = case_cli.parent / 'observation-request.json'
        req_file.write_bytes(context.canonical(req_cli))
        frozen_path = ROOT / req_cli['baseline']['summary']
        frozen_before = frozen_path.read_bytes()
        index_before = ROOT_INDEX.read_bytes()

        def run_cli_with_api(argv, client_instance):
            orig_refresh = cli.refresh
            def wrapped_refresh(o, c, s, *, client=None, observation=None):
                return orig_refresh(o, c, s, client=client_instance, observation=observation)
            out, err = io.StringIO(), io.StringIO()
            with patch.object(context, 'require_clean_adoption', return_value=None), \
                 patch.object(cli, 'refresh', side_effect=wrapped_refresh), \
                 redirect_stdout(out), redirect_stderr(err):
                code = cli.main(argv)
            return code, json.loads(out.getvalue()), out.getvalue(), err.getvalue()

        tree_before = {p.relative_to(case_cli): p.read_bytes() for p in case_cli.rglob('*') if p.is_file()}
        code, payload, raw_out, raw_err = run_cli_with_api(
            ['status', '--case', str(case_cli), '--refresh', '--observation', str(req_file)], api_cli)
        self.assertEqual((code, payload['state'], payload['verification'], payload['live_eligibility']),
                         (0, 'complete', 'passed', 'eligible_at_observation'))
        self.assertEqual(raw_err, '')
        self.assertEqual(len(raw_out.splitlines()), 1)
        code_no_obs, payload_no_obs, _, _ = run_cli_with_api(
            ['status', '--case', str(case_cli), '--refresh'], api_cli)
        self.assertEqual((code_no_obs, payload_no_obs['state'], payload_no_obs['live_eligibility']),
                         (0, 'complete', 'blocked'))
        self.assertEqual(tree_before, {p.relative_to(case_cli): p.read_bytes() for p in case_cli.rglob('*') if p.is_file()})
        self.assertEqual(frozen_path.read_bytes(), frozen_before)
        self.assertEqual(ROOT_INDEX.read_bytes(), index_before)

        # Simulate post-edit source --resume writing a new finalize authority & receipt with live_eligibility='blocked'
        resumed_dir = case_cli / 'raw/final-resumed'
        resumed_dir.mkdir(mode=0o700)
        resumed_auth = resumed_dir / 'authority-final.json'
        resumed_auth.write_bytes(context.canonical({
            'live_eligibility': 'blocked',
            'adoption_identity': cli.adoption_identity('source', verifier_cli),
        }))
        post_resume_summary = json.loads((case_cli / 'summary.json').read_bytes())
        verify_sha = post_resume_summary['receipts']['verify']['sha256']
        cap_sha = post_resume_summary['receipts']['capture']['sha256']
        auth_sha = post_resume_summary['receipts']['authenticate']['sha256']
        resumed_inputs = store.file_hashes(ROOT, [resumed_auth.relative_to(ROOT).as_posix()])
        resumed_rec, resumed_fin_sha = store.publish_receipt(
            ROOT, case_cli, 'finalize', req_cli['source_context_sha256'], resumed_inputs,
            {'capture': cap_sha, 'authenticate': auth_sha, 'verify': verify_sha},
            cli.identity('finalize', 'source', verifier_cli), cli.policy('finalize', 'source'), {})
        resumed_fin_path = next(p for p in (case_cli / 'receipts').glob('finalize-*.json')
                                if hashlib.sha256(p.read_bytes()).hexdigest() == resumed_fin_sha)
        post_resume_summary['live_eligibility'] = 'blocked'
        post_resume_summary['authority_path'] = 'raw/final-resumed/authority-final.json'
        post_resume_summary['observed_at'] = resumed_rec['observed_at']
        post_resume_summary['receipts']['finalize'] = {'path': resumed_fin_path.name, 'sha256': resumed_fin_sha}
        (case_cli / 'summary.json').write_bytes(context.canonical(post_resume_summary))
        code_resumed, payload_resumed, _, _ = run_cli_with_api(
            ['status', '--case', str(case_cli), '--refresh', '--observation', str(req_file)], api_cli)
        self.assertEqual((code_resumed, payload_resumed['state'], payload_resumed['live_eligibility']),
                         (0, 'complete', 'eligible_at_observation'))
        bad_req = json.loads(json.dumps(req_cli))
        bad_req['baseline']['summary'] = (case_cli / 'summary.json').relative_to(ROOT).as_posix()
        bad_req['baseline']['sha256'] = context.digest((case_cli / 'summary.json').read_bytes())
        bad_req_file = case_cli.parent / 'bad-post-resume-baseline.json'
        bad_req_file.write_bytes(context.canonical(bad_req))
        code_bad_base, payload_bad_base, _, err_bad_base = run_cli_with_api(
            ['status', '--case', str(case_cli), '--refresh', '--observation', str(bad_req_file)], api_cli)
        self.assertEqual((code_bad_base, payload_bad_base['command_exit']), (4, 4))
        self.assertTrue(err_bad_base.startswith('E_INTEGRITY: '))

        # Current code identity changed while baseline chain remains intact -> state=stale, live=blocked
        _, stale_case, stale_req, _, _, stale_api = self.frozen_refresh_baseline_fixture(current_identities=False)
        stale_req_file = stale_case.parent / 'stale-obs.json'
        stale_req_file.write_bytes(context.canonical(stale_req))
        code_stale, payload_stale, _, _ = run_cli_with_api(
            ['status', '--case', str(stale_case), '--refresh', '--observation', str(stale_req_file)], stale_api)
        self.assertEqual((code_stale, payload_stale['state'], payload_stale['live_eligibility']),
                         (0, 'stale', 'blocked'))

        # Canary-free unknown when transport fails via CLI
        api_cli.json = unavailable
        code_unk, payload_unk, out_unk, err_unk = run_cli_with_api(
            ['status', '--case', str(case_cli), '--refresh', '--observation', str(req_file)], api_cli)
        self.assertEqual((code_unk, payload_unk['live_eligibility']), (0, 'unknown'))
        self.assertNotIn('secret-canary-token', out_unk + err_unk)
        self.assertNotIn('secret.example', out_unk + err_unk)
        # R29-OBS-IMPL-002: incomplete current receipt prefix cannot report eligible_at_observation
        saved_cli_summary = (case_cli / 'summary.json').read_bytes()
        try:
            inc_summary = json.loads(saved_cli_summary)
            del inc_summary['receipts']['verify']
            del inc_summary['receipts']['finalize']
            inc_summary['state'] = 'incomplete'
            inc_summary['verification'] = 'not_run'
            inc_summary['live_eligibility'] = 'not_checked'
            inc_summary['missing_stages'] = ['verify', 'finalize']
            (case_cli / 'summary.json').write_bytes(context.canonical(inc_summary))
            _, _, _, _, fresh_api = self.refresh_observation_fixture()
            self.assertEqual(
                cli.refresh(obj_cli, case_cli, inc_summary, client=fresh_api,
                            observation={'request': req_cli, 'baseline': cli.load_refresh_baseline(obj_cli, case_cli, req_cli, verifier=verifier_cli)}),
                ('blocked', False))
            code_inc, payload_inc, _, _ = run_cli_with_api(
                ['status', '--case', str(case_cli), '--refresh', '--observation', str(req_file)], fresh_api)
            self.assertEqual((code_inc, payload_inc['state'], payload_inc['verification'], payload_inc['live_eligibility'], payload_inc['missing_stages']),
                             (0, 'incomplete', 'not_run', 'blocked', ['verify', 'finalize']))
        finally:
            (case_cli / 'summary.json').write_bytes(saved_cli_summary)
        # Standalone transport path over loopback HTTP in a clean checkout (without patching cli.refresh or require_clean_adoption)
        loopback_api = self.refresh_observation_fixture()[4]
        class LoopbackHandler(http.server.BaseHTTPRequestHandler):
            def log_message(self, *args):
                pass
            def send_json(self, value):
                raw = context.canonical(value)
                self.send_response(200)
                self.send_header('Content-Length', str(len(raw)))
                self.end_headers()
                self.wfile.write(raw)
            def do_GET(self):
                value, _ = loopback_api.json('GET', self.path)
                self.send_json(value)
            def do_POST(self):
                body = json.loads(self.rfile.read(int(self.headers['Content-Length'])))
                value, _ = loopback_api.json('POST', self.path, body)
                self.send_json(value)
        server = http.server.ThreadingHTTPServer(('127.0.0.1', 0), LoopbackHandler)
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()
        sub_root = self.directory()
        try:
            prepare_checkout(sub_root)
            sub_agent = sub_root / '.tmp/agent'
            sub_agent.mkdir(parents=True)
            sub_bin = sub_agent / 'bin'
            sub_bin.mkdir()
            sub_gh = sub_bin / 'gh'
            sub_gh.write_text('#!/bin/sh\nprintf "fixture-token\\n"\n')
            sub_gh.chmod(0o700)
            sub_env = {k: v for k, v in os.environ.items() if not k.startswith('GIT_')}
            sub_env.update(PYTHONPATH=str(sub_root / 'scripts'), PATH=str(sub_bin) + os.pathsep + os.environ['PATH'],
                           GIT_CONFIG_GLOBAL=os.devnull, GIT_CONFIG_SYSTEM=os.devnull)
            sub_code = '''import hashlib, http.client, json, sys
from pathlib import Path
port = int(sys.argv[1])
class LocalConnection(http.client.HTTPConnection):
    def __init__(self, host, timeout=None, **kwargs):
        super().__init__("127.0.0.1", port, timeout=timeout)
http.client.HTTPSConnection = LocalConnection
from ci_evidence import cli, context, snapshot, store
root = cli.ROOT
obj = json.loads(sys.argv[2])
obj["repository_key"], obj["workspace_key"] = context.workspace_identity(root)
src_case = Path(sys.argv[3])
dst_case = root / ".tmp/agent/live-case"
import shutil
shutil.copytree(src_case, dst_case)
for rfile in (dst_case / "receipts").glob("*.json"):
    rfile.unlink()
raw_ctx = context.canonical(obj)
cid = context.digest(raw_ctx)
(dst_case / "context.json").write_bytes(raw_ctx)
verifier = dst_case / "raw/observation/record.json"
auth_dir = dst_case / "raw/final"
(auth_dir / "authority-final.json").write_bytes(context.canonical({
    "live_eligibility": "eligible_at_observation",
    "adoption_identity": cli.adoption_identity("source", verifier),
}))
obs_dir = dst_case / "raw/observation"
paths = [item.relative_to(root).as_posix() for item in auth_dir.iterdir()]
paths.extend(((obs_dir / "jobs.json").relative_to(root).as_posix(),
              (obs_dir / "record.json").relative_to(root).as_posix(),
              (obs_dir / "workflow.yml").relative_to(root).as_posix()))
inputs = store.file_hashes(root, paths)
deps, refs = {}, {}
for stage in cli.STAGES:
    rec, sha = store.publish_receipt(root, dst_case, stage, cid, inputs, deps,
                                     cli.identity(stage, "source", verifier), cli.policy(stage, "source"), {})
    rpath = next(p for p in (dst_case / "receipts").glob(stage + "-*.json")
                 if hashlib.sha256(p.read_bytes()).hexdigest() == sha)
    refs[stage] = {"path": rpath.name, "sha256": sha}
    deps[stage] = sha
summary = {"schema_version": 1, "context_sha256": cid, "state": "complete", "verification": "passed",
           "live_eligibility": "eligible_at_observation", "missing_stages": [],
           "observed_at": rec["observed_at"], "observation": "raw/observation",
           "authority_path": "raw/final/authority-final.json", "receipts": refs,
           "profile_verifier": verifier.relative_to(root).as_posix()}
raw_sum = context.canonical(summary)
(dst_case / "summary.json").write_bytes(raw_sum)
frozen = dst_case / "frozen.json"
frozen.write_bytes(raw_sum)
req = json.loads(sys.argv[4])
req["source_context_sha256"] = cid
req["baseline"] = {"case": dst_case.relative_to(root).as_posix(), "context_sha256": cid,
                   "summary": frozen.relative_to(root).as_posix(), "sha256": context.digest(raw_sum)}
req_path = root / ".tmp/agent/obs-req.json"
req_path.write_bytes(context.canonical(req))
raise SystemExit(cli.main(["status", "--case", str(dst_case), "--refresh", "--observation", str(req_path)]))
'''
            proc = subprocess.run([sys.executable, '-B', '-c', sub_code, str(server.server_port),
                                   json.dumps(obj_cli), str(case_cli), json.dumps(req_cli)],
                                  cwd=sub_root, env=sub_env, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                                  timeout=30, close_fds=True)
            self.assertEqual(proc.returncode, 0, proc.stderr.decode(errors='replace'))
            self.assertEqual(json.loads(proc.stdout)['live_eligibility'], 'eligible_at_observation')
            self.assertFalse((sub_root / '.tmp/ci-evidence').exists())
        finally:
            server.shutdown()
            server.server_close()
            thread.join(timeout=10)

    def test_source_refresh_observation_full_source_fallback(self):
        obj, case, request, verifier, _, client, base_case = self.frozen_refresh_baseline_fixture(
            fallback=True, current_identities=True)
        baseline = cli.load_refresh_baseline(obj, case, request, verifier=verifier)
        summary = context.strict_json((case / 'summary.json').read_bytes())
        self.assertEqual(
            cli.refresh(obj, case, summary, client=client, observation={'request': request, 'baseline': baseline}),
            ('eligible_at_observation', False))
        # Old-as-current title or ci is rejected
        bad_title_req = json.loads(json.dumps(request))
        bad_title_req['title']['run_id'] = baseline['runs']['title']['id']
        self.assertEqual(
            cli.refresh(obj, case, summary, client=client, observation={'request': bad_title_req, 'baseline': baseline}),
            ('blocked', False))
        # Borrowing wrong context (mismatched head/checkout/workflow_blob or metadata borrowing distinct case) is rejected
        for field, value in (('workflow_blob', '9' * 40), ('head_sha', '8' * 40), ('checkout_tree', '7' * 40)):
            with self.subTest(wrong_context=field):
                wrong_obj = json.loads(json.dumps(obj))
                if field == 'workflow_blob':
                    wrong_obj['workflow_blob'] = value
                elif field == 'head_sha':
                    wrong_obj['source']['head_sha'] = value
                    wrong_obj['pr']['head_sha'] = value
                else:
                    wrong_obj['source']['checkout_tree'] = value
                wrong_req = json.loads(json.dumps(request))
                wrong_req['source_context_sha256'] = context.digest(context.canonical(wrong_obj))
                with self.assertRaises(store.IntegrityError):
                    cli.load_refresh_baseline(wrong_obj, case, wrong_req, verifier=verifier)
        meta_borrowing_other_case = json.loads(json.dumps(request))
        meta_borrowing_other_case['ci'] = {'run_id': 999999, 'attempt': 1}
        with self.assertRaises(store.IntegrityError):
            cli.load_refresh_baseline(obj, case, meta_borrowing_other_case, verifier=verifier)

    def test_refresh_observation_input_and_baseline_integrity(self):
        from contextlib import redirect_stderr, redirect_stdout

        root = self.directory()
        case = root / 'baseline'
        case.mkdir()
        frozen = root / 'frozen.json'
        frozen.write_bytes(b'{}\n')
        request = {'schema_version': 1, 'source_context_sha256': 'a' * 64,
                   'baseline': {'case': case.relative_to(ROOT).as_posix(), 'context_sha256': 'b' * 64,
                                'summary': frozen.relative_to(ROOT).as_posix(), 'sha256': 'c' * 64},
                   'ci': {'run_id': 1, 'attempt': 1}, 'title': {'run_id': 2, 'attempt': 1}}
        path = root / 'request.json'
        path.write_bytes(context.canonical(request))
        self.assertEqual(context.parse_refresh_observation(path, project_root=ROOT, context_sha256='a' * 64), request)
        invalid = [dict(request, schema_version=True), dict(request, extra=None), dict(request, source_context_sha256='d' * 64),
                   dict(request, ci={'run_id': True, 'attempt': 1}), dict(request, title={'run_id': 1, 'attempt': 1}),
                   dict(request, baseline=dict(request['baseline'], case=str(case))),
                   dict(request, baseline=dict(request['baseline'], summary='../outside.json'))]
        for candidate in invalid:
            path.write_bytes(context.canonical(candidate))
            with self.subTest(candidate=candidate), self.assertRaises(context.InputError):
                context.parse_refresh_observation(path, project_root=ROOT, context_sha256='a' * 64)
        for raw in (b'{"schema_version":1,"schema_version":1}', b'{"schema_version":NaN}', b' ' * (context.MAX_REQUEST + 1)):
            path.write_bytes(raw)
            with self.subTest(raw=raw[:40]), self.assertRaises(context.InputError):
                context.parse_refresh_observation(path, project_root=ROOT, context_sha256='a' * 64)
        path.write_bytes(context.canonical(request))
        link = root / 'link.json'
        link.symlink_to(path)
        with self.assertRaises(context.InputError):
            context.parse_refresh_observation(link, project_root=ROOT, context_sha256='a' * 64)
        link_case = root / 'link-case'
        link_case.symlink_to(case)
        symlink_base_req = dict(request, baseline=dict(request['baseline'], case=link_case.relative_to(ROOT).as_posix()))
        path.write_bytes(context.canonical(symlink_base_req))
        with self.assertRaises(context.InputError):
            context.parse_refresh_observation(path, project_root=ROOT, context_sha256='a' * 64)

        repository_key, workspace_key = context.workspace_identity(ROOT)
        head, checkout, tree = '1' * 40, '2' * 40, '3' * 40
        push_case = root / 'push-case'
        snap_case = root / 'snap-case'
        for target_case, target_obj in (
            (push_case, {'schema_version': 1, 'kind': 'source', 'task_id': 'fixture', 'repository': 'fixture/example',
                         'repository_id': 123, 'repository_key': repository_key, 'workspace_key': workspace_key,
                         'workflow_head_sha': head, 'workflow_blob': '4' * 40,
                         'source': {'run_id': 10, 'attempt': 1, 'event': 'push', 'head_sha': head,
                                    'branch': 'main', 'checkout_sha': head, 'checkout_tree': tree},
                         'pr': None, 'metadata': None, 'title': None, 'expected': 'success', 'predecessor': None}),
            (snap_case, {'schema_version': 1, 'kind': 'snapshot', 'task_id': 'fixture', 'repository': 'fixture/example',
                         'repository_id': 123, 'repository_key': repository_key, 'workspace_key': workspace_key,
                         'workflow_head_sha': head, 'workflow_blob': '4' * 40,
                         'source': {'run_id': 10, 'attempt': 1, 'event': 'pull_request', 'head_sha': head,
                                    'branch': 'feature', 'checkout_sha': checkout, 'checkout_tree': tree},
                         'pr': {'number': 1, 'head_ref': 'feature', 'head_sha': head, 'base_ref': 'main',
                                'base_sha': '5' * 40, 'merge_sha': checkout},
                         'metadata': {'run_id': 11, 'attempt': 1}, 'title': {'run_id': 12, 'attempt': 1},
                         'expected': 'pending', 'predecessor': None})):
            target_case.mkdir(mode=0o700)
            for name in ('raw', 'artifacts', 'receipts', 'invocations'):
                (target_case / name).mkdir(mode=0o700)
            raw_c = context.canonical(target_obj)
            cid = context.digest(raw_c)
            (target_case / 'context.json').write_bytes(raw_c)
            (target_case / 'summary.json').write_bytes(context.canonical({'context_sha256': cid}))

        path.write_bytes(context.canonical(request))
        for argv in (['status', '--observation', str(path)],
                     ['status', '--case', str(case), '--observation', str(path)],
                     ['status', '--refresh', '--observation', str(path)],
                     ['verify', '--case', str(case), '--observation', str(path)],
                     ['source', '--context', str(path), '--case', str(case), '--profile-verifier', str(path), '--observation', str(path)],
                     ['snapshot', '--context', str(path), '--case', str(case), '--observation', str(path)],
                     ['status', '--case', str(push_case), '--refresh', '--observation', str(path)],
                     ['status', '--case', str(snap_case), '--refresh', '--observation', str(path)]):
            stdout, stderr = io.StringIO(), io.StringIO()
            with self.subTest(argv=argv), redirect_stdout(stdout), redirect_stderr(stderr):
                self.assertEqual(cli.main(argv), 2)
            self.assertEqual(json.loads(stdout.getvalue())['command_exit'], 2)
            self.assertTrue(stderr.getvalue().startswith('E_INPUT: '))
            self.assertEqual(len(stdout.getvalue().splitlines()), 1)

        obj, case, request, verifier, authority_dir, _ = self.frozen_refresh_baseline_fixture()
        baseline = cli.load_refresh_baseline(obj, case, request, verifier=verifier)
        self.assertEqual(set(baseline['checks']), set((*snapshot.NAMES, source.ci_attempt.GATE, 'PR Title')))
        self.assertEqual(baseline['runs']['source']['id'], obj['source']['run_id'])
        frozen = ROOT / request['baseline']['summary']
        receipt_path = next((case / 'receipts').glob('finalize-*.json'))
        response_path = next(authority_dir.glob('response-*.json'))
        for target in (frozen, receipt_path, response_path, case / 'raw/observation/workflow.yml'):
            original = target.read_bytes()
            target.write_bytes(original + b' ')
            try:
                with self.subTest(tampered=target.name), self.assertRaises(store.IntegrityError):
                    cli.load_refresh_baseline(obj, case, request, verifier=verifier)
            finally:
                target.write_bytes(original)

        # Test baseline authority-requests.json corruptions: unbound response, missing page, duplicate ID, wrong total_count, conflicting repeated responses
        def check_corrupted_baseline(mutate_fn, *, modern=False, stale=False):
            b_obj, b_case, b_req, b_ver, b_auth_dir, _ = self.frozen_refresh_baseline_fixture(modern=modern, stale=stale)
            log_file = b_auth_dir / 'authority-requests.json'
            log_data = json.loads(log_file.read_bytes())
            rebind = mutate_fn(b_obj, b_case, b_auth_dir, log_data)
            log_file.write_bytes(context.canonical(log_data))
            if rebind:
                obs_dir = b_case / 'raw/observation'
                paths = [item.relative_to(ROOT).as_posix() for item in b_auth_dir.iterdir() if item.name != 'unbound.json']
                paths.extend(((obs_dir / 'jobs.json').relative_to(ROOT).as_posix(),
                              (obs_dir / 'record.json').relative_to(ROOT).as_posix(),
                              (obs_dir / 'workflow.yml').relative_to(ROOT).as_posix()))
                inputs = store.file_hashes(ROOT, paths)
                for rfile in (b_case / 'receipts').glob('*.json'):
                    rfile.unlink()
                deps, refs = {}, {}
                cid = b_req['source_context_sha256']
                for stage in cli.STAGES:
                    rec, sha = store.publish_receipt(ROOT, b_case, stage, cid, inputs, deps,
                                                     'a' * 64, cli.policy(stage, 'source'), {})
                    rpath = next((b_case / 'receipts').glob(stage + '-*.json'))
                    refs[stage] = {'path': rpath.name, 'sha256': sha}
                    deps[stage] = sha
                f_sum = json.loads((ROOT / b_req['baseline']['summary']).read_bytes())
                f_sum['receipts'] = refs
                f_sum['observed_at'] = rec['observed_at']
                raw_f = context.canonical(f_sum)
                (ROOT / b_req['baseline']['summary']).write_bytes(raw_f)
                b_req['baseline']['sha256'] = context.digest(raw_f)
            with self.assertRaises(store.IntegrityError):
                cli.load_refresh_baseline(b_obj, b_case, b_req, verifier=b_ver)

        def mutate_unbound(b_obj, b_case, b_auth_dir, log_data):
            extra_name = 'response-' + ('f' * 32) + '.json'
            (b_auth_dir / extra_name).write_bytes(b'{}\n')
            log_data.append({'method': 'GET', 'path': '/repos/x/y', 'raw': extra_name, 'link': None})
            # Rebind authority-requests.json but omit extra_name from finalize.inputs
            obs_dir = b_case / 'raw/observation'
            log_file = b_auth_dir / 'authority-requests.json'
            log_file.write_bytes(context.canonical(log_data))
            paths = [item.relative_to(ROOT).as_posix() for item in b_auth_dir.iterdir() if item.name != extra_name]
            paths.extend(((obs_dir / 'jobs.json').relative_to(ROOT).as_posix(),
                          (obs_dir / 'record.json').relative_to(ROOT).as_posix(),
                          (obs_dir / 'workflow.yml').relative_to(ROOT).as_posix()))
            inputs = store.file_hashes(ROOT, paths)
            for rfile in (b_case / 'receipts').glob('*.json'):
                rfile.unlink()
            deps, refs = {}, {}
            cid = context.digest((b_case / 'context.json').read_bytes())
            for stage in cli.STAGES:
                rec, sha = store.publish_receipt(ROOT, b_case, stage, cid, inputs, deps,
                                                 'a' * 64, cli.policy(stage, 'source'), {})
                rpath = next((b_case / 'receipts').glob(stage + '-*.json'))
                refs[stage] = {'path': rpath.name, 'sha256': sha}
                deps[stage] = sha
            f_sum = json.loads((b_case / 'frozen.json').read_bytes())
            f_sum['receipts'] = refs
            f_sum['observed_at'] = rec['observed_at']
            (b_case / 'frozen.json').write_bytes(context.canonical(f_sum))
            return False

        def mutate_missing_page(b_obj, b_case, b_auth_dir, log_data):
            log_data[0]['link'] = f'<https://api.github.com/repos/{b_obj["repository"]}/commits/{b_obj["source"]["head_sha"]}/check-runs?filter=latest&per_page=100&page=2>; rel="next"'
            return True

        def mutate_wrong_total(b_obj, b_case, b_auth_dir, log_data):
            resp_file = b_auth_dir / log_data[0]['raw']
            page = json.loads(resp_file.read_bytes())
            page['total_count'] += 1
            resp_file.write_bytes(context.canonical(page))
            return True

        def mutate_duplicate_check_id(b_obj, b_case, b_auth_dir, log_data):
            resp_file = b_auth_dir / log_data[0]['raw']
            page = json.loads(resp_file.read_bytes())
            page['check_runs'].append(page['check_runs'][0])
            page['total_count'] = len(page['check_runs'])
            resp_file.write_bytes(context.canonical(page))
            return True

        def mutate_conflicting_run_response(b_obj, b_case, b_auth_dir, log_data):
            run_entry = next(e for e in log_data if e['path'].endswith('/actions/runs/' + str(b_obj['source']['run_id'])))
            conflict_raw = 'response-' + ('e' * 32) + '.json'
            conflict_obj = json.loads((b_auth_dir / run_entry['raw']).read_bytes())
            conflict_obj['run_attempt'] += 1
            (b_auth_dir / conflict_raw).write_bytes(context.canonical(conflict_obj))
            log_data.append({'method': 'GET', 'path': run_entry['path'], 'raw': conflict_raw, 'link': None})
            return True

        def mutate_conflicting_jobs_response(b_obj, b_case, b_auth_dir, log_data):
            jobs_entry = next(e for e in log_data if '/attempts/' in e['path'])
            conflict_raw = 'response-' + ('d' * 32) + '.json'
            conflict_obj = json.loads((b_auth_dir / jobs_entry['raw']).read_bytes())
            conflict_obj['jobs'][0]['conclusion'] = 'failure'
            (b_auth_dir / conflict_raw).write_bytes(context.canonical(conflict_obj))
            log_data.append({'method': 'GET', 'path': jobs_entry['path'], 'raw': conflict_raw, 'link': None})
            return True

        for name, fn in (('unbound', mutate_unbound),
                         ('missing_page', mutate_missing_page),
                         ('wrong_total', mutate_wrong_total),
                         ('duplicate_check_id', mutate_duplicate_check_id),
                         ('conflicting_run', mutate_conflicting_run_response),
                         ('conflicting_jobs', mutate_conflicting_jobs_response)):
            with self.subTest(corruption=name):
                check_corrupted_baseline(fn)

        modern_obj, modern_case, modern_req, modern_ver, _, _ = self.frozen_refresh_baseline_fixture(modern=True, stale=True)
        self.assertEqual(cli.load_refresh_baseline(modern_obj, modern_case, modern_req, verifier=modern_ver)
                         ['runs']['source']['id'], modern_obj['source']['run_id'])
        check_corrupted_baseline(lambda *_: True, stale=True)

        def change_modern(kind):
            def mutate(obj, case, directory, log):
                if kind == 'missing base':
                    log[:] = [entry for entry in log if '/git/ref/heads/' not in entry['path']]
                elif kind == 'missing merge':
                    log[:] = [entry for entry in log if '/git/ref/pull/' not in entry['path']]
                elif kind == 'missing commit':
                    log[:] = [entry for entry in log if '/git/commits/' not in entry['path']]
                elif kind == 'conflicting pr head':
                    entries = [entry for entry in log if '/pulls/' in entry['path']]
                    path = directory / entries[-1]['raw']
                    value = json.loads(path.read_bytes())
                    value['head']['sha'] = 'f' * 40
                    path.write_bytes(context.canonical(value))
                else:
                    part = '/git/ref/heads/' if kind in ('base tip', 'base type') else '/git/ref/pull/' if kind == 'merge tip' else '/git/commits/'
                    entry = next(entry for entry in log if part in entry['path'])
                    path = directory / entry['raw']
                    value = json.loads(path.read_bytes())
                    if kind in ('base tip', 'merge tip'):
                        value['object']['sha'] = 'f' * 40
                    elif kind == 'base type':
                        value['object']['type'] = 'tag'
                    elif kind == 'malformed parent':
                        value['parents'][0] = None
                    elif kind == 'parent order':
                        value['parents'].reverse()
                    elif kind == 'extra parent':
                        value['parents'].append({'sha': 'f' * 40})
                    elif kind == 'tree':
                        value['tree']['sha'] = 'f' * 40
                    path.write_bytes(context.canonical(value))
                return True
            return mutate

        for kind in ('missing base', 'missing merge', 'missing commit', 'base tip', 'base type', 'merge tip',
                     'parent order', 'extra parent', 'malformed parent', 'tree', 'conflicting pr head'):
            with self.subTest(modern_authority=kind):
                check_corrupted_baseline(change_modern(kind), modern=True, stale=True)
    def test_strict_json_rejects_duplicates_and_nonfinite(self):
        for raw in (b'{"a":1,"a":2}', b'{"a":NaN}', b'{"x":{"a":1,"a":2}}'):
            with self.subTest(raw=raw), self.assertRaises(context.InputError):
                context.strict_json(raw)
        self.assertEqual(context.canonical({'z': 1, 'a': 'é'}), b'{"a":"\xc3\xa9","z":1}\n')

    def test_context_identity_and_rejected_requests(self):
        request = {'schema_version': 1, 'kind': 'source', 'task_id': 'fixture',
                   'repository': 'fixture/example', 'repository_id': 1,
                   'workflow_head_sha': 'a' * 40, 'workflow_blob': 'b' * 40,
                   'source': {'run_id': 2, 'attempt': 1, 'event': 'push',
                              'head_sha': 'a' * 40, 'branch': 'main',
                              'checkout_sha': 'a' * 40, 'checkout_tree': 'c' * 40},
                   'pr': None, 'metadata': None, 'title': None,
                   'expected': 'success', 'predecessor': None}
        path = self.directory() / 'request.json'
        path.write_bytes(context.canonical(request))
        parsed = context.parse_context(path, project_root=ROOT, kind='source')
        self.assertEqual(parsed['source'], request['source'])
        self.assertEqual(len(parsed['workspace_key']), 64)
        for change in ('boolean-id', 'unknown-key', 'bad-sha', 'push-mismatch'):
            candidate = json.loads(json.dumps(request))
            if change == 'boolean-id':
                candidate['repository_id'] = True
            elif change == 'unknown-key':
                candidate['extra'] = None
            elif change == 'bad-sha':
                candidate['workflow_blob'] = 'A' * 40
            else:
                candidate['source']['checkout_sha'] = 'd' * 40
            path.write_bytes(context.canonical(candidate))
            with self.subTest(change=change), self.assertRaises(context.InputError):
                context.parse_context(path, project_root=ROOT, kind='source')

    def test_pagination_rejects_cross_repository_and_cycles(self):
        valid = '<https://api.github.com/repositories/7/actions/runs?page=2>; rel="next"'
        self.assertEqual(capture.next_page(valid, 'fixture/example', 7), '/repositories/7/actions/runs?page=2')
        for link in ('<https://api.github.com/repositories/8/actions/runs?page=2>; rel="next"',
                     '<https://other.example/repos/fixture/example/runs?page=2>; rel="next"',
                     '<http://api.github.com/repos/fixture/example/runs?page=2>; rel="next"'):
            with self.subTest(link=link), self.assertRaises(store.IntegrityError):
                capture.next_page(link, 'fixture/example', 7)

    def test_immutable_publication_and_receipt_inputs(self):
        root = self.directory()
        case = root / 'case'
        case.mkdir()
        (case / 'receipts').mkdir()
        file = case / 'input'
        store.publish_bytes(file, b'first')
        store.publish_bytes(file, b'first')
        with self.assertRaises(store.IntegrityError):
            store.publish_bytes(file, b'second')
        inputs = store.file_hashes(root, ['case/input'])
        p = context.digest(b'policy')
        receipt, receipt_hash = store.publish_receipt(root, case, 'capture', 'a' * 64, inputs, {}, None, p, inputs)
        again, again_hash = store.publish_receipt(root, case, 'capture', 'a' * 64, inputs, {}, None, p, inputs)
        self.assertEqual((receipt, receipt_hash), (again, again_hash))
        changed_policy = context.digest(b'changed policy')
        _, alternate_hash = store.publish_receipt(root, case, 'capture', 'a' * 64, inputs, {}, None, changed_policy, inputs)
        self.assertNotEqual(receipt_hash, alternate_hash)
        self.assertEqual(len(list((case / 'receipts').glob('capture-*.json'))), 2)
        other = case / 'other-input'
        store.publish_bytes(other, b'other')
        other_inputs = store.file_hashes(root, ['case/other-input'])
        _, first_verify = store.publish_receipt(root, case, 'verify', 'a' * 64, inputs,
                                                {'capture': receipt_hash}, 'b' * 64, p, {})
        _, changed_input = store.publish_receipt(root, case, 'verify', 'a' * 64, other_inputs,
                                                 {'capture': receipt_hash}, 'b' * 64, p, {})
        _, changed_dependency = store.publish_receipt(root, case, 'verify', 'a' * 64, inputs,
                                                      {'capture': alternate_hash}, 'b' * 64, p, {})
        self.assertEqual(len({first_verify, changed_input, changed_dependency}), 3)
        self.assertEqual(len(list((case / 'receipts').glob('verify-*.json'))), 3)
        file.write_bytes(b'changed')
        with self.assertRaises(store.IntegrityError):
            store.get_receipt(root, case, 'capture', 'a' * 64, inputs, {}, None, p)

    def test_lock_held_by_process_and_released_after_kill(self):
        root = self.directory()
        code = ('import sys; from pathlib import Path; from ci_evidence.store import checkout_lock; '
                'c=checkout_lock(Path(sys.argv[1])); c.__enter__(); print("locked",flush=True); '
                'sys.stdin.read(); c.__exit__(None,None,None)')
        env = dict(os.environ, PYTHONPATH=str(ROOT / 'scripts'))
        process = subprocess.Popen([sys.executable, '-B', '-c', code, str(root)], env=env,
                                   stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.PIPE)
        try:
            self.assertEqual(process.stdout.readline(), b'locked\n')
            with self.assertRaises(store.BusyError):
                with store.checkout_lock(root):
                    self.fail('concurrent lock acquired')
        finally:
            process.kill()
            process.communicate(timeout=10)
        with store.checkout_lock(root):
            pass

    def test_artifact_reuse_checks_digest_without_redownload(self):
        import hashlib
        root = self.directory()
        (root / 'artifacts').mkdir()
        archive = zip_bytes({'record.json': b'{}'})
        digest = 'sha256:' + hashlib.sha256(archive).hexdigest()
        artifact = {'id': 7, 'digest': digest}
        provenance = {'selected_id': 7, 'digest': digest, 'producer': {'id': 4}, 'upload_step': {'name': 'upload'}}
        class Client:
            downloads = 0
            def artifact_stream(self, artifact_id):
                self.downloads += 1
                return io.BytesIO(archive)
        client = Client()
        (root / 'artifacts/7.zip.part.abandoned').write_bytes(archive)
        with self.assertRaises(store.IntegrityError):
            capture.get_artifact(root, client, artifact, dict(provenance, selected_id=8))
        self.assertEqual(client.downloads, 0)
        self.assertFalse((root / 'artifacts/7.zip').exists())
        first = capture.get_artifact(root, client, artifact, provenance)
        self.assertEqual(first.read_bytes(), archive)
        self.assertEqual(capture.get_artifact(root, client, artifact, provenance), first)
        self.assertEqual(client.downloads, 1)
        first.write_bytes(b'wrong')
        with self.assertRaises(store.IntegrityError):
            capture.get_artifact(root, client, artifact, provenance)
        self.assertEqual(client.downloads, 1)

    def test_checkout_log_formats_and_ambiguity(self):
        checkout = 'a' * 40
        text = ('[command]git log -1 --format=%H\n2026-01-01 ' + checkout + '\n').encode()
        job = {'id': 1, 'name': 'Build', 'steps': [{'name': 'Checkout', 'status': 'completed', 'conclusion': 'success'}]}
        for member in ('Build/1_Checkout.txt', '1_Build.txt'):
            with self.subTest(member=member):
                result = source.strict_checkout_logs(zip_bytes({member: text}), {'Build': job}, checkout)
                self.assertEqual(result[0]['checkout_sha'], checkout)
        with self.assertRaises(RuntimeError):
            source.strict_checkout_logs(zip_bytes({'Build/1_Checkout.txt': text + text}), {'Build': job}, checkout)

    def test_real_profile_verifier_positive_and_tampering(self):
        fixture = self.directory()
        signed_profile(fixture, self.root)
        args = [str(VERIFIER), str(fixture / 'profile'), str(fixture / 'native-amd64.json'),
                str(fixture / 'native-arm64.json'), 'fixture/example', '123', '1', 'a' * 40]
        result = subprocess.run(args, stdout=subprocess.PIPE, stderr=subprocess.PIPE, close_fds=True)
        self.assertEqual(result.returncode, 0, result.stderr.decode(errors='replace'))
        self.assertTrue(json.loads(result.stdout)['closures_verified'])
        closure = fixture / 'native-arm64.json'
        closure.write_bytes(closure.read_bytes() + b' ')
        self.assertNotEqual(subprocess.run(args, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                                          close_fds=True).returncode, 0)
        closure.write_bytes(closure.read_bytes()[:-1])
        receipt = fixture / 'profile/receipt.json'
        data = json.loads(receipt.read_bytes())
        data['post_restart_pipeline_fingerprint'] = '0' * 64
        receipt.write_text(json.dumps(data))
        self.assertNotEqual(subprocess.run(args, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                                          close_fds=True).returncode, 0)
        data['post_restart_pipeline_fingerprint'] = data['pipeline_fingerprint']
        receipt.write_text(json.dumps(data))
        for name in ('manifest.json', 'bundle.tar', 'attestations.v1.json', 'trust.json'):
            path = fixture / 'profile' / name
            original = path.read_bytes()
            with self.subTest(member=name):
                if name in ('manifest.json', 'trust.json'):
                    value = json.loads(original)
                    if name == 'manifest.json':
                        value['version'] = '1.0.1'
                    else:
                        value['keys'][0]['public_key'] = 'AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA='
                    path.write_text(json.dumps(value))
                else:
                    path.write_bytes(original + b' ')
                self.assertNotEqual(subprocess.run(args, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                                                  close_fds=True).returncode, 0)
            path.write_bytes(original)


    def test_transfer_interruptions_resume_and_corruption(self):
        import http.client
        root = self.directory()
        (root / 'artifacts').mkdir()
        raw = zip_bytes({'evidence': b'complete'})
        digest = 'sha256:' + hashlib.sha256(raw).hexdigest()
        artifact = {'id': 7, 'digest': digest}
        provenance = {'selected_id': 7, 'digest': digest, 'producer': {'id': 4}, 'upload_step': {}}

        class Response(io.BytesIO):
            def __init__(self, data, *, length=None, error=None):
                super().__init__(data)
                self.length, self.error = length, error

            def getheader(self, name):
                return str(self.length) if name == 'Content-Length' and self.length is not None else None

            def read(self, size=-1):
                data = super().read(size)
                if not data and self.error:
                    raise self.error
                return data

        class Client:
            def __init__(self):
                self.response = None
                self.downloads = 0

            def artifact_stream(self, artifact_id):
                self.downloads += 1
                return self.response

        client = Client()
        for response in (Response(raw[:5], length=len(raw)),
                         Response(raw[:5], error=http.client.IncompleteRead(b'partial')),
                         Response(raw[:5], error=TimeoutError('secret'))):
            client.response = response
            with self.assertRaises(capture.TransportError) as raised:
                capture.get_artifact(root, client, artifact, provenance)
            self.assertEqual(cli.error_details(raised.exception)[0], 3)
            self.assertNotIn('secret', cli.error_details(raised.exception)[1])
            self.assertFalse((root / 'artifacts/7.zip').exists())
            self.assertFalse(list((root / 'artifacts').glob('*.part.*')))
        client.response = Response(raw, length=len(raw))
        path = capture.get_artifact(root, client, artifact, provenance)
        self.assertEqual(path.read_bytes(), raw)
        downloads = client.downloads
        self.assertEqual(capture.get_artifact(root, client, artifact, provenance), path)
        self.assertEqual(client.downloads, downloads)
        other = dict(artifact, id=8)
        other_provenance = dict(provenance, selected_id=8)
        client.response = Response(raw[:-1], length=len(raw) - 1)
        with self.assertRaises(store.IntegrityError):
            capture.get_artifact(root, client, other, other_provenance)

        logs_client = object.__new__(capture.Client)
        logs_client.observation = root
        logs_client.resource_stream = lambda path: Response(raw[:5], length=len(raw))
        with self.assertRaises(capture.TransportError) as raised:
            logs_client.download_logs(123, 1)
        self.assertIn('source attempt logs', cli.error_details(raised.exception)[1])
        self.assertFalse((root / 'original-logs.zip').exists())
        self.assertFalse(list(root.glob('*.part.*')))
        logs_client.resource_stream = lambda path: Response(raw, length=len(raw))
        self.assertEqual(logs_client.download_logs(123, 1).read_bytes(), raw)
        logs_client.resource_stream = lambda path: Response(b'not a zip', length=9)
        with self.assertRaises(store.IntegrityError):
            logs_client.download_logs(123, 1)

        class DiskFailure:
            def write(self, data):
                raise OSError('local disk failure')

        with self.assertRaises(OSError):
            capture.transfer(Response(raw, length=len(raw)), DiskFailure(), 'source attempt logs')


    def test_readiness_api_reads_are_not_recorded(self):
        import time
        root = self.directory()

        class Response(io.BytesIO):
            status = 200

            def getheader(self, name):
                return '11' if name == 'Content-Length' else None

        class Connection:
            sock = None
            timeout = 30

            def request(self, *args, **kwargs):
                pass

            def getresponse(self):
                return Response(b'{"ok":true}')

        client = object.__new__(capture.Client)
        client.connection, client.token = Connection(), 'test-token'
        client.observation, client.requests = root, []
        client.deadline = time.monotonic() + 5
        client.record_responses = False
        self.assertEqual(client.json('GET', '/readiness')[0], {'ok': True})
        self.assertEqual(client.requests, [])
        self.assertEqual(list(root.iterdir()), [])
        client.deadline = None
        client.record_responses = True
        self.assertEqual(client.json('GET', '/capture')[0], {'ok': True})
        self.assertEqual(client.requests[0]['path'], '/capture')
        self.assertEqual(len(list(root.iterdir())), 1)

    def test_source_live_pending_provenance_and_wait_drift(self):
        from unittest.mock import patch
        head = 'a' * 40
        obj = {'kind': 'source', 'expected': 'success', 'pr': None,
               'repository': 'fixture/example', 'repository_id': 1234,
               'source': {'run_id': 123, 'attempt': 1, 'event': 'push', 'head_sha': head, 'branch': 'main'}}
        run = {'id': 123, 'run_attempt': 1, 'event': 'push', 'head_sha': head, 'head_branch': 'main',
               'path': '.github/workflows/ci.yml', 'status': 'completed', 'conclusion': 'success',
               'repository': {'id': 1234, 'full_name': 'fixture/example'},
               'head_repository': {'id': 1234, 'full_name': 'fixture/example'}}
        required = [('ci-event-123-1', 'CI Event Classification', 'Upload CI event record'),
                    ('required-postgres-evidence', 'PostgreSQL Migration Parity', 'Upload required PostgreSQL evidence'),
                    ('asset-worker-profile-signing-evidence-amd64', 'Asset Worker Build & Scan (amd64)',
                     'Upload Worker profile signing evidence')]
        required += [(name, producer, source.UPLOAD_STEPS[producer]) for name, (producer, _) in source.ARTIFACTS.items()]
        jobs = [{'id': index, 'name': name, 'run_id': 123, 'run_attempt': 1, 'head_sha': head,
                 'status': 'completed', 'conclusion': 'success', 'started_at': '2026-01-01T00:00:00Z',
                 'completed_at': '2026-01-01T00:10:00Z', 'steps': []}
                for index, name in enumerate(sorted(source.JOB_NAMES), 1)]
        by_name = {job['name']: job for job in jobs}
        artifacts = []
        for index, (name, producer, step) in enumerate(required, 1):
            if not any(item['name'] == step for item in by_name[producer]['steps']):
                by_name[producer]['steps'].append({'name': step, 'status': 'completed', 'conclusion': 'success',
                                                   'completed_at': '2026-01-01T00:01:00Z'})
            artifacts.append({'id': index, 'name': name, 'expired': False, 'digest': 'sha256:' + 'b' * 64,
                              'created_at': '2026-01-01T00:00:30Z',
                              'workflow_run': {'id': 123, 'repository_id': 1234, 'head_repository_id': 1234,
                                               'head_sha': head, 'head_branch': 'main'}})
        pg = by_name['PostgreSQL Migration Parity']
        step = next(item for item in pg['steps'] if item['name'] == 'Upload required PostgreSQL evidence')
        step.update(status='in_progress', conclusion=None)
        with self.assertRaises(source.Pending):
            source.validate_live_jobs(obj, run, jobs, artifacts)
        with self.assertRaises(ValueError):
            source.select_attempt_artifact(artifacts, jobs, run, 1, 'required-postgres-evidence', pg['name'],
                                           step['name'], repository_id=1234)
        with self.assertRaises(store.IntegrityError):
            source.validate_live_jobs(obj, run, jobs, artifacts + [dict(artifacts[1], id=999)])
        pg.update(status='completed', conclusion='failure')
        with self.assertRaises(source.RemoteFailure):
            source.validate_live_jobs(obj, run, jobs, artifacts)
        pg['conclusion'] = 'success'
        step.update(status='completed', conclusion='success')
        pg.update(status='in_progress', conclusion=None)
        with self.assertRaises(source.Pending):
            source.validate_live_jobs(obj, run, jobs, artifacts)
        pg.update(status='completed', conclusion='success')
        step.update(status='in_progress', conclusion=None)
        class SourceClient:
            observation = self.root

            def rest(self, name, path, paginate=False):
                if name == 'run.json':
                    return run
                if name == 'jobs.json':
                    return [{'jobs': jobs, 'total_count': len(jobs)}]
                if name == 'artifacts.json':
                    return [{'artifacts': artifacts, 'total_count': len(artifacts)}]
                raise AssertionError('pending source must not download artifacts')

        with self.assertRaises(source.Pending):
            source.collect_source(obj, self.root, SourceClient(), '/unused')
        run.update(status='in_progress', conclusion=None)

        class Client:
            def __init__(self, drift=False):
                self.paths, self.drift, self.runs = [], drift, 0

            def json(self, method, path):
                self.paths.append((method, path))
                if path.endswith('/actions/runs/123'):
                    self.runs += 1
                    return (dict(run, run_attempt=2) if self.drift and self.runs == 2 else run), None
                raise AssertionError('unexpected readiness request: ' + path)

        clock = [0.0]
        def sleep(duration):
            clock[0] += duration
        client = Client(drift=True)
        with patch.object(cli.time, 'monotonic', side_effect=lambda: clock[0]), patch.object(cli.time, 'sleep', side_effect=sleep):
            with self.assertRaises(context.StaleError):
                cli.wait_source_ready(client, obj, 3)
        self.assertEqual(client.runs, 2)
        self.assertTrue(all(method == 'GET' and path.startswith('/repos/fixture/example/') for method, path in client.paths))
        self.assertEqual(client.paths[-1][1], '/repos/fixture/example/actions/runs/123')
        clock[0] = 0
        client = Client()
        with patch.object(cli.time, 'monotonic', side_effect=lambda: clock[0]), patch.object(cli.time, 'sleep', side_effect=sleep):
            with self.assertRaises(source.Pending):
                cli.wait_source_ready(client, obj, 2)
        self.assertEqual(clock[0], 2)
        clock[0] = 0
        client = Client()
        def finish(duration):
            sleep(duration)
            run.update(status='completed', conclusion='success')
        with patch.object(cli.time, 'monotonic', side_effect=lambda: clock[0]), patch.object(cli.time, 'sleep', side_effect=finish):
            cli.wait_source_ready(client, obj, 3)
        self.assertEqual(client.runs, 2)
        self.assertIsNone(client.deadline)
        client = Client()
        original_json = client.json
        class Connection:
            timeout, sock, closes = 30, None, 0

            def close(self):
                self.closes += 1

        client.connection = Connection()
        def unavailable_once(method, path):
            if not client.paths:
                client.paths.append((method, path))
                raise capture.TransportError('private response', transient=True)
            return original_json(method, path)
        client.json = unavailable_once
        clock[0] = 0
        with patch.object(cli.time, 'monotonic', side_effect=lambda: clock[0]), patch.object(cli.time, 'sleep', side_effect=sleep):
            cli.wait_source_ready(client, obj, 3)
        self.assertEqual(len(client.paths), 2)
        self.assertEqual(clock[0], 1)
        self.assertEqual(client.connection.closes, 1)
        client = Client()
        def transient_then_drift(method, path):
            client.paths.append((method, path))
            if len(client.paths) == 1:
                raise capture.TransportError('private response', transient=True)
            return dict(run, run_attempt=2), None
        client.json = transient_then_drift
        clock[0] = 0
        with patch.object(cli.time, 'monotonic', side_effect=lambda: clock[0]), patch.object(cli.time, 'sleep', side_effect=sleep):
            with self.assertRaises(context.StaleError):
                cli.wait_source_ready(client, obj, 3)
        self.assertEqual(len(client.paths), 2)
        self.assertEqual(clock[0], 1)
        client = Client()
        def permanent_failure(method, path):
            client.paths.append((method, path))
            raise capture.TransportError('not transient')
        client.json = permanent_failure
        with self.assertRaises(capture.TransportError):
            cli.wait_source_ready(client, obj, 3)
        self.assertEqual(len(client.paths), 1)
        client = Client()
        run.update(status='completed', conclusion='failure')
        with self.assertRaises(source.RemoteFailure):
            cli.wait_source_ready(client, obj, 3)
        self.assertEqual(len(client.paths), 1)
        run['conclusion'] = 'success'
        client = Client()
        def transient_failure(method, path):
            client.paths.append((method, path))
            raise capture.TransportError('temporary', transient=True)
        client.json = transient_failure
        clock[0] = 0
        with patch.object(cli.time, 'monotonic', side_effect=lambda: clock[0]), patch.object(cli.time, 'sleep', side_effect=sleep):
            with self.assertRaises(capture.TransportError):
                cli.wait_source_ready(client, obj, 2)
        self.assertEqual(len(client.paths), 2)
        self.assertEqual(clock[0], 2)
        self.assertEqual(cli.error_details(source.Pending('source producer pending')),
                         (8, 'source producer pending'))
        self.assertEqual(cli.error_details(source.RemoteFailure('source job failed')),
                         (9, 'source job failed'))
        self.assertEqual(cli.wait_seconds('60'), 60)
        with self.assertRaises(argparse.ArgumentTypeError):
            cli.wait_seconds('61')

    def test_readiness_stops_on_pull_request_drift(self):
        from unittest.mock import patch
        obj, _, _, _, client = self.refresh_observation_fixture(fallback=True)
        run = next(item for item in client.runs if item['id'] == obj['source']['run_id'])
        run.update(status='in_progress', conclusion=None)
        clock = [0.0]
        def drift(seconds):
            clock[0] += seconds
            client.pr['merge_commit_sha'] = 'f' * 40
        with patch.object(cli.time, 'monotonic', side_effect=lambda: clock[0]), patch.object(cli.time, 'sleep', side_effect=drift):
            with self.assertRaises(context.StaleError):
                cli.wait_source_ready(client, obj, 5)
        self.assertEqual(client.pr_reads, 2)
        self.assertEqual(clock[0], 1)

    def test_readiness_wall_clock_and_timer_restoration(self):
        import http.client
        import signal
        import socketserver
        import time
        head = 'a' * 40
        obj = {'kind': 'source', 'expected': 'success', 'pr': None,
               'repository': 'fixture/example', 'repository_id': 1234,
               'source': {'run_id': 123, 'attempt': 1, 'event': 'push', 'head_sha': head, 'branch': 'main'}}
        original_handler = signal.getsignal(signal.SIGALRM)

        class Slow(socketserver.BaseRequestHandler):
            def handle(self):
                self.request.recv(8192)
                try:
                    if self.server.slow_headers:
                        chunks = [b'HTTP/1.1 200 OK\r\nX-Slow: '] + [b'x'] * 40
                    else:
                        chunks = [b'HTTP/1.1 200 OK\r\nContent-Length: 1000\r\n\r\n'] + [b' '] * 40
                    for chunk in chunks:
                        self.request.sendall(chunk)
                        time.sleep(0.2)
                except OSError:
                    pass

        class Server(socketserver.ThreadingTCPServer):
            allow_reuse_address = True
            daemon_threads = True

        for slow_headers in (True, False):
            with self.subTest(slow_headers=slow_headers):
                server = Server(('127.0.0.1', 0), Slow)
                server.slow_headers = slow_headers
                thread = threading.Thread(target=server.serve_forever, daemon=True)
                thread.start()
                client = object.__new__(capture.Client)
                client.connection = http.client.HTTPConnection('127.0.0.1', server.server_address[1], timeout=30)
                client.token = 'fixture-token'
                try:
                    started = time.monotonic()
                    with self.assertRaises(capture.TransportError):
                        cli.wait_source_ready(client, obj, 1)
                    client.close()
                    elapsed = time.monotonic() - started
                    self.assertLess(elapsed, 1.35)
                    self.assertGreater(elapsed, 0.8)
                    self.assertIs(signal.getsignal(signal.SIGALRM), original_handler)
                    self.assertEqual(signal.getitimer(signal.ITIMER_REAL), (0.0, 0.0))
                finally:
                    client.close()
                    server.shutdown()
                    server.server_close()
                    thread.join(timeout=2)
        signal.setitimer(signal.ITIMER_REAL, 10)
        try:
            with self.assertRaises(context.InputError):
                cli.wait_source_ready(object(), obj, 1)
            self.assertGreater(signal.getitimer(signal.ITIMER_REAL)[0], 9)
            self.assertIs(signal.getsignal(signal.SIGALRM), original_handler)
        finally:
            signal.setitimer(signal.ITIMER_REAL, 0)

    def test_archive_open_http_protocol_error_is_transport(self):
        import http.client
        from unittest.mock import patch
        client = object.__new__(capture.Client)
        client.context = {'repository': 'fixture/example'}
        client.token = 'fixture-token'
        class Opener:
            def open(self, request, timeout=None):
                raise http.client.BadStatusLine('private upstream response')
        with patch.object(capture.urllib.request, 'build_opener', return_value=Opener()):
            with self.assertRaises(capture.TransportError) as raised:
                client.artifact_stream(7)
        self.assertEqual(cli.error_details(raised.exception)[0], 3)
        self.assertNotIn('private', cli.error_details(raised.exception)[1])


class ImageSecurityEvidenceTests(unittest.TestCase):
    workflow = (b'jobs:\n'
                b'  docker-build:\n'
                b'      - name: Scan local Core image\n'
                b'      - name: Evaluate image security\n'
                b'      - name: Record image security evidence\n'
                b'      - name: Confirm strict image security\n'
                b'      - name: Report upstream pending\n'
                b'  asset-worker:\n'
                b'      - name: Scan local Worker image\n'
                b'      - name: Evaluate image security\n'
                b'      - name: Record image security evidence\n'
                b'      - name: Confirm strict image security\n'
                b'      - name: Report upstream pending\n')

    def jobs(self, security=True):
        jobs = {}
        for arch in ('amd64', 'arm64'):
            for kind, names in (
                ('Docker Build', ['Run asset-content Nginx live gateway probe', 'Build Docker image',
                                  'Inspect local Core image', 'Scan local Core image', 'Run core-only Compose smoke']),
                ('Asset Worker Runtime Closure', ['Build native Worker closure image',
                                                 'Extract and validate native runtime closure',
                                                 'Upload native runtime closure']),
                ('Asset Worker Build & Scan', ['Download amd64 runtime closure', 'Download arm64 runtime closure',
                                               'Run malicious fixture and sandbox unit tests', 'Build local Worker image',
                                               'Inspect and smoke native Worker image', 'Scan local Worker image',
                                               'Build local Core image for Worker profile smoke',
                                               'Run complete Worker Compose profile smoke'])):
                job_name = f'{kind} ({arch})'
                steps = [{'name': name, 'status': 'completed',
                          'conclusion': 'skipped' if arch == 'arm64' and name in (
                              'Build local Core image for Worker profile smoke',
                              'Run complete Worker Compose profile smoke') else 'success'} for name in names]
                if security and kind != 'Asset Worker Runtime Closure':
                    index = next(i for i, step in enumerate(steps) if step['name'].startswith('Scan local ')) + 1
                    steps[index:index] = [{'name': name, 'status': 'completed', 'conclusion': conclusion}
                                          for name, conclusion in (
                                              ('Evaluate image security', 'success'),
                                              ('Record image security evidence', 'success'),
                                              ('Confirm strict image security', 'success'),
                                              ('Report upstream pending', 'skipped'))]
                jobs[job_name] = {'id': len(jobs) + 1, 'name': job_name, 'steps': steps}
        return jobs

    def test_strict_and_legacy_architecture(self):
        result = source.check_architecture(self.jobs(), self.workflow)
        images = [item for item in result if 'image_security' in item]
        self.assertEqual(len(images), 4)
        self.assertEqual({item['image_security'] for item in images}, {'strict'})
        legacy = source.check_architecture(self.jobs(security=False), b'jobs:\n')
        self.assertTrue(all('image_security' not in item for item in legacy))
        with self.assertRaises(RuntimeError):
            source.check_architecture(self.jobs(security=False), self.workflow)

    def test_workflow_partial_security_is_not_legacy(self):
        for name in (b'Evaluate image security', b'Record image security evidence',
                     b'Confirm strict image security', b'Report upstream pending'):
            for invalid in (self.workflow.replace(name, b'Unrelated step', 1),
                            self.workflow + b'      - name: ' + name + b'\n'):
                with self.subTest(name=name), self.assertRaises(RuntimeError):
                    source.check_architecture(self.jobs(), invalid)
        with self.assertRaises(RuntimeError):
            source.check_architecture(self.jobs(security=False), b'jobs:\n  test:\n    run: python3 scripts/image-security.py\n')

    def test_pending_is_limited_to_development_source_identity(self):
        jobs = self.jobs()
        job = jobs['Docker Build (amd64)']
        next(step for step in job['steps'] if step['name'] == 'Confirm strict image security')['conclusion'] = 'skipped'
        next(step for step in job['steps'] if step['name'] == 'Report upstream pending')['conclusion'] = 'success'
        cases = (
            ({'source': {'event': 'push', 'branch': 'main'}, 'pr': None}, True),
            ({'source': {'event': 'push', 'branch': 'other'}, 'pr': None}, False),
            ({'source': {'event': 'pull_request', 'branch': 'feature'},
              'pr': {'head_ref': 'feature', 'base_ref': 'main'}}, True),
            ({'source': {'event': 'pull_request', 'branch': 'feature'},
              'pr': {'head_ref': 'feature', 'base_ref': 'other'}}, False),
            ({'source': {'event': 'pull_request', 'branch': 'release-please--branches--main'},
              'pr': {'head_ref': 'release-please--branches--main', 'base_ref': 'main'}}, False),
            ({'source': {'event': 'pull_request', 'branch': 'feature'},
              'pr': {'head_ref': 'release-please--branches--main', 'base_ref': 'main'}}, False),
        )
        for candidate, allowed in cases:
            with self.subTest(source=candidate):
                development = source.development_source(candidate)
                self.assertEqual(development, allowed)
                if allowed:
                    result = source.check_architecture(jobs, self.workflow, development=development)
                    self.assertEqual(next(item for item in result if item['job'] == job['name'])['image_security'],
                                     'development_pending')
                else:
                    with self.assertRaises(RuntimeError):
                        source.check_architecture(jobs, self.workflow, development=development)

    def test_each_architecture_requires_one_ordered_security_decision(self):
        for job_name in (f'{kind} ({arch})' for arch in ('amd64', 'arm64')
                         for kind in ('Docker Build', 'Asset Worker Build & Scan')):
            for outcome in ('both', 'neither', 'reordered'):
                jobs = self.jobs()
                steps = jobs[job_name]['steps']
                strict = next(step for step in steps if step['name'] == 'Confirm strict image security')
                pending = next(step for step in steps if step['name'] == 'Report upstream pending')
                if outcome == 'both':
                    pending['conclusion'] = 'success'
                elif outcome == 'neither':
                    strict['conclusion'] = 'skipped'
                else:
                    steps.remove(pending)
                    steps.insert(0, pending)
                with self.subTest(job=job_name, outcome=outcome), self.assertRaises(RuntimeError):
                    source.check_architecture(jobs, self.workflow, development=True)
            jobs = self.jobs()
            steps = jobs[job_name]['steps']
            next(step for step in steps if step['name'] == 'Confirm strict image security')['conclusion'] = 'skipped'
            next(step for step in steps if step['name'] == 'Report upstream pending')['conclusion'] = 'success'
            with self.assertRaises(RuntimeError):
                source.check_architecture(jobs, self.workflow, development=False)
            result = source.check_architecture(jobs, self.workflow, development=True)
            decision = next(item for item in result if item['job'] == job_name)
            self.assertEqual(decision['image_security'], 'development_pending')


class ScannerJobEvidenceTests(unittest.TestCase):
    def jobs(self, *, scanner=False, shards=False, backend=False):
        names = sorted(source.JOB_NAMES | ({'Scanner Definitions'} if scanner else set()) |
                       (source.SHARD_NAMES if shards else set()) | (source.BACKEND_NAMES if backend else set()))
        jobs = [{'id': index, 'name': name, 'status': 'completed', 'conclusion': 'success',
                 'steps': [{'name': step, 'status': 'completed', 'conclusion': 'success'}
                           for step in (('Checkout', 'Select signed scanner definitions')
                                        if name == 'Scanner Definitions' else ('Checkout',))]}
                for index, name in enumerate(names, 1)]
        if shards:
            for job in jobs:
                steps = []
                if job['name'] in source.SHARD_NAMES:
                    steps = ['Run required PostgreSQL inventory', 'Upload required PostgreSQL shard evidence']
                    if job['name'] == 'PostgreSQL Shard 1':
                        steps += ['Test required PostgreSQL runner protocol',
                                  'Run PostgreSQL backup and restore round-trip']
                elif job['name'] == 'PostgreSQL Migration Parity':
                    steps = ['Verify required PostgreSQL shards', 'Upload required PostgreSQL evidence']
                job['steps'].extend({'name': step, 'status': 'completed', 'conclusion': 'success'} for step in steps)
        if backend:
            for job in jobs:
                if job['name'] in source.BACKEND_STEPS:
                    job['steps'] = [{'name': step, 'status': 'completed', 'conclusion': 'success'}
                                    for step in source.BACKEND_STEPS[job['name']]]
        return jobs

    def test_shard_topology_and_successful_steps_are_strict(self):
        old = b'jobs:\n  scanner-definitions:\n'
        current = b'jobs:\n  scanner-definitions:\n  postgres-shard-1:\n  postgres-shard-2:\n  postgres-shard-3:\n'
        self.assertTrue(source.workflow_has_shards(current))
        jobs = self.jobs(scanner=True, shards=True)
        source.validate_workflow_jobs(current, jobs)
        self.assertEqual(len(jobs), 19)
        for workflow, candidate in ((old, jobs), (current, self.jobs(scanner=True)),
                                    (current, jobs[:-1]), (current, jobs + [dict(jobs[-1], id=999)])):
            with self.subTest(count=len(candidate)), self.assertRaises(RuntimeError):
                source.validate_workflow_jobs(workflow, candidate)
        for name, step_name in (
            *((name, step) for name in sorted(source.SHARD_NAMES)
              for step in ('Run required PostgreSQL inventory', 'Upload required PostgreSQL shard evidence')),
            ('PostgreSQL Shard 1', 'Test required PostgreSQL runner protocol'),
            ('PostgreSQL Shard 1', 'Run PostgreSQL backup and restore round-trip'),
            ('PostgreSQL Migration Parity', 'Verify required PostgreSQL shards'),
            ('PostgreSQL Migration Parity', 'Upload required PostgreSQL evidence')):
            for outcome in ('missing', 'duplicate', 'failure', 'cancelled', 'skipped'):
                candidate = self.jobs(scanner=True, shards=True)
                job = next(job for job in candidate if job['name'] == name)
                step = next(step for step in job['steps'] if step['name'] == step_name)
                if outcome == 'missing':
                    job['steps'].remove(step)
                elif outcome == 'duplicate':
                    job['steps'].append(dict(step))
                else:
                    step['conclusion'] = outcome
                with self.subTest(job=name, step=step_name, outcome=outcome), self.assertRaises(RuntimeError):
                    source.validate_workflow_jobs(current, candidate)
        for malformed in (current.replace(b'  postgres-shard-1:\n', b''),
                          current + b'\n  postgres-shard-1:\n',
                          current + b'\n  postgres-shard-4:\n'):
            with self.assertRaises(RuntimeError):
                source.workflow_has_shards(malformed)

    def test_backend_topology_steps_and_metadata_are_strict(self):
        workflow = (ROOT / '.github/workflows/ci.yml').read_bytes()
        if source.ci_attempt.has_gate(workflow):
            workflow = workflow.split(b'\n  ci-complete:\n', 1)[0] + b'\n'
        self.assertTrue(source.workflow_has_backend_shards(workflow))
        old = b'jobs:\n  scanner-definitions:\n  postgres-shard-1:\n  postgres-shard-2:\n  postgres-shard-3:\n'
        jobs = self.jobs(scanner=True, shards=True, backend=True)
        legacy = self.jobs(scanner=True, shards=True)
        self.assertEqual(len(jobs), 22)
        source.validate_workflow_jobs(workflow, jobs)
        source.validate_workflow_jobs(old, legacy)
        for raw, candidate in ((workflow, legacy), (old, jobs), (workflow, jobs[:-1]),
                               (workflow, jobs + [dict(jobs[-1], id=999)])):
            with self.subTest(count=len(candidate)), self.assertRaises(RuntimeError):
                source.validate_workflow_jobs(raw, candidate)
        for raw in (workflow.replace(b'  backend-full:\n', b''),
                    workflow + b'\n  backend-full:\n', workflow + b'\n  backend-extra:\n',
                    b'jobs:\n  backend-full:\n  backend-race:\n  backend-backupasset:\n'):
            with self.assertRaises(RuntimeError):
                source.workflow_has_backend_shards(raw)
        for name, steps in source.BACKEND_STEPS.items():
            for step_name in steps:
                for outcome in ('missing', 'duplicate', 'failure', 'cancelled', 'skipped'):
                    candidate = self.jobs(scanner=True, shards=True, backend=True)
                    job = next(job for job in candidate if job['name'] == name)
                    step = next(step for step in job['steps'] if step['name'] == step_name)
                    if outcome == 'missing':
                        job['steps'].remove(step)
                    elif outcome == 'duplicate':
                        job['steps'].append(dict(step))
                    else:
                        step['conclusion'] = outcome
                    with self.subTest(job=name, step=step_name, outcome=outcome), self.assertRaises(RuntimeError):
                        source.validate_workflow_jobs(workflow, candidate)
        skipped = [{'name': name, 'status': 'completed', 'conclusion': 'skipped'}
                   for name in sorted(source.SHARD_NAMES | source.BACKEND_NAMES | {'Scanner Definitions'})]
        snapshot.verify_job_inventory(workflow, jobs, skipped)
        for name in source.BACKEND_STEPS:
            for outcome in ('failure', 'cancelled', 'skipped'):
                failed = self.jobs(scanner=True, shards=True, backend=True)
                next(job for job in failed if job['name'] == name).update(conclusion=outcome, steps=[])
                snapshot.verify_job_inventory(workflow, failed, skipped)
        for name in source.BACKEND_NAMES:
            for outcome in ('missing', 'duplicate', 'failure', 'cancelled', 'success', 'pending'):
                candidate = [dict(job) for job in skipped]
                job = next(job for job in candidate if job['name'] == name)
                if outcome == 'missing':
                    candidate.remove(job)
                elif outcome == 'duplicate':
                    candidate.append(dict(job))
                elif outcome == 'pending':
                    job.update(status='in_progress', conclusion=None)
                else:
                    job['conclusion'] = outcome
                with self.subTest(job=name, outcome=outcome), self.assertRaises(RuntimeError):
                    source.validate_metadata_scanner(workflow, candidate)
        gates = snapshot.inventory(workflow)
        self.assertEqual([len(gates[name]) for name in snapshot.NAMES], [2, 17, 6])
        self.assertEqual(gates[snapshot.NAMES[0]], ['Checkout', 'Require successful backend jobs'])
        for old_gate, new_gate in (
            (b'- name: Require successful backend jobs', b'- name: Unrelated backend step'),
            (b'if: ${{ always() && (needs.classify.result != \'success\' || needs.classify.outputs.mode != \'metadata\') }}\n        working-directory: .',
             b'if: ${{ needs.classify.result != \'success\' || needs.classify.outputs.mode != \'metadata\' }}\n        working-directory: .'),
        ):
            self.assertIn(old_gate, workflow)
            with self.assertRaises(ValueError):
                snapshot.inventory(workflow.replace(old_gate, new_gate, 1))

    def test_protection_transition_and_attempt_windows(self):
        import copy
        workflow = (ROOT / '.github/workflows/ci.yml').read_bytes()
        self.assertTrue(source.ci_attempt.has_gate(workflow))
        checks = [{'context': name, 'app_id': 15368} for name in (*snapshot.NAMES, 'PR Title')]
        protection = {'required_status_checks': {'strict': True, 'checks': checks},
                      'enforce_admins': {'enabled': True}}
        self.assertFalse(source.protection_gate(workflow, protection))
        with self.assertRaises(ValueError):
            source.live_protection_gate(workflow, protection)
        with self.assertRaises(ValueError):
            source.live_protection_gate(b'fixture workflow\n', protection)
        protection['required_status_checks']['checks'].append({'context': source.ci_attempt.GATE, 'app_id': 15368})
        self.assertTrue(source.protection_gate(workflow, protection))
        self.assertTrue(source.live_protection_gate(workflow, protection))
        with self.assertRaises(ValueError):
            source.protection_gate(b'fixture workflow\n', protection)
        for mutate in (lambda p: p['required_status_checks']['checks'].append(dict(checks[0])),
                       lambda p: p['required_status_checks']['checks'][-1].update(app_id=1),
                       lambda p: p['enforce_admins'].update(enabled=False),
                       lambda p: p['required_status_checks'].update(strict=False)):
            candidate = copy.deepcopy(protection)
            mutate(candidate)
            with self.assertRaises(ValueError):
                source.protection_gate(workflow, candidate)
            with self.assertRaises(ValueError):
                source.live_protection_gate(workflow, candidate)
        head = 'a' * 40
        run = {'id': 123, 'run_attempt': 2, 'head_sha': head,
               'run_started_at': '2026-01-02T00:00:00Z'}
        job = {'id': 456, 'run_id': 123, 'run_attempt': 2, 'head_sha': head,
               'status': 'completed', 'conclusion': 'success',
               'started_at': '2026-01-02T00:00:01Z', 'completed_at': '2026-01-02T00:01:00Z'}
        source.validate_attempt_window(run, job)
        for field, value in (('started_at', '2026-01-01T00:00:00Z'),
                             ('completed_at', '2026-01-01T00:00:00Z')):
            candidate = dict(job, **{field: value})
            with self.assertRaises(ValueError):
                source.validate_attempt_window(run, candidate)
        # Legacy archives may omit the run timestamp; do not invent one for replay.
        source.validate_attempt_window({k: v for k, v in run.items() if k != 'run_started_at'}, job)
        run['head_branch'] = 'main'
        job.update(name='producer', steps=[{'name': 'upload', 'status': 'completed', 'conclusion': 'success'}])
        artifact = {'id': 1, 'name': 'evidence', 'expired': False, 'digest': 'sha256:' + 'b' * 64,
                    'created_at': '2026-01-02T00:00:30Z',
                    'workflow_run': {'id': 123, 'repository_id': 9, 'head_repository_id': 9,
                                     'head_sha': head, 'head_branch': 'main'}}
        source.select_attempt_artifact([artifact], [job], run, 2, 'evidence', 'producer', 'upload', repository_id=9)
        copied = dict(job, started_at='2026-01-01T00:00:00Z')
        with self.assertRaises(ValueError):
            source.select_attempt_artifact([artifact], [copied], run, 2, 'evidence', 'producer', 'upload', repository_id=9)

    def test_shard_run_outcomes_and_attempt_identity(self):
        head = 'a' * 40
        repository = {'id': 1234, 'full_name': 'fixture/example'}
        run = {'id': 123, 'run_attempt': 2, 'event': 'push', 'head_sha': head,
               'head_branch': 'main', 'path': '.github/workflows/ci.yml',
               'repository': repository, 'head_repository': repository,
               'status': 'completed', 'conclusion': 'success'}
        obj = {'repository': 'fixture/example', 'repository_id': 1234,
               'source': {'run_id': 123, 'attempt': 2, 'event': 'push', 'head_sha': head, 'branch': 'main'}}
        jobs = self.jobs(scanner=True, shards=True)
        for job in jobs:
            job.update(run_id=123, run_attempt=2, head_sha=head)
        source.validate_run_jobs(obj, run, jobs)
        for outcome in ('failure', 'cancelled', 'skipped'):
            for name in sorted(source.SHARD_NAMES | {'PostgreSQL Migration Parity'}):
                candidate = [dict(job) for job in jobs]
                next(job for job in candidate if job['name'] == name)['conclusion'] = outcome
                with self.subTest(name=name, outcome=outcome), self.assertRaises(RuntimeError):
                    source.validate_run_jobs(obj, run, candidate)
        for field, value in (('run_attempt', 1), ('run_id', 124), ('head_sha', 'b' * 40)):
            candidate = [dict(job) for job in jobs]
            next(job for job in candidate if job['name'] == 'PostgreSQL Shard 2')[field] = value
            with self.subTest(field=field), self.assertRaises(RuntimeError):
                source.validate_run_jobs(obj, run, candidate)

    def test_live_shards_preserve_pending_and_reject_failed_attempts(self):
        head = 'a' * 40
        run = {'id': 123, 'run_attempt': 2, 'head_sha': head, 'head_branch': 'main'}
        obj = {'repository_id': 1234}
        jobs = self.jobs(scanner=True, shards=True, backend=True)
        for job in jobs:
            job.update(run_id=123, run_attempt=2, head_sha=head,
                       started_at='2026-01-01T00:00:00Z', completed_at='2026-01-01T00:10:00Z')
        by_name = {job['name']: job for job in jobs}
        required = [('ci-event-123-2', 'CI Event Classification', 'Upload CI event record'),
                    ('required-postgres-evidence', 'PostgreSQL Migration Parity', 'Upload required PostgreSQL evidence'),
                    ('asset-worker-profile-signing-evidence-amd64', 'Asset Worker Build & Scan (amd64)',
                     'Upload Worker profile signing evidence')]
        required += [(name, producer, source.UPLOAD_STEPS[producer])
                     for name, (producer, _) in source.ARTIFACTS.items()]
        artifacts = []
        for index, (name, producer, step_name) in enumerate(required, 1):
            step = next((step for step in by_name[producer]['steps'] if step['name'] == step_name), None)
            if step is None:
                step = {'name': step_name, 'status': 'completed', 'conclusion': 'success'}
                by_name[producer]['steps'].append(step)
            step['completed_at'] = '2026-01-01T00:01:00Z'
            artifacts.append({'id': index, 'name': name, 'expired': False, 'digest': 'sha256:' + 'b' * 64,
                              'created_at': '2026-01-01T00:00:30Z',
                              'workflow_run': {'id': 123, 'repository_id': 1234, 'head_repository_id': 1234,
                                               'head_sha': head, 'head_branch': 'main'}})
        source.validate_live_jobs(obj, run, jobs, artifacts)
        workflow = (ROOT / '.github/workflows/ci.yml').read_bytes()
        with self.assertRaises(source.Pending):
            source.validate_live_jobs(obj, run, jobs, artifacts, workflow=workflow)
        gate = {'id': 9999, 'name': source.ci_attempt.GATE, 'run_id': 123, 'run_attempt': 2,
                'head_sha': head, 'status': 'in_progress', 'conclusion': None,
                'started_at': '2026-01-01T00:00:00Z', 'completed_at': None, 'steps': []}
        jobs.append(gate)
        with self.assertRaises(source.Pending):
            source.validate_live_jobs(obj, run, jobs, artifacts, workflow=workflow)
        gate.update(status='completed', conclusion='success')
        source.validate_live_jobs(obj, run, jobs, artifacts, workflow=workflow)
        gate['conclusion'] = 'cancelled'
        with self.assertRaises(source.RemoteFailure):
            source.validate_live_jobs(obj, run, jobs, artifacts, workflow=workflow)
        jobs.remove(gate)
        for name in sorted(source.BACKEND_NAMES | {'Backend Test & Build'}):
            backend = by_name[name]
            backend.update(status='in_progress', conclusion=None)
            with self.subTest(job=name), self.assertRaises(source.Pending):
                source.validate_live_jobs(obj, run, jobs, artifacts)
            for conclusion in ('failure', 'cancelled', 'skipped'):
                backend.update(status='completed', conclusion=conclusion)
                with self.subTest(job=name, conclusion=conclusion), self.assertRaises(source.RemoteFailure):
                    source.validate_live_jobs(obj, run, jobs, artifacts)
            backend.update(status='completed', conclusion='success')
            for field, wrong in (('run_id', 124), ('run_attempt', 1), ('head_sha', 'b' * 40)):
                original = backend[field]
                backend[field] = wrong
                with self.subTest(job=name, field=field), self.assertRaises(store.IntegrityError):
                    source.validate_live_jobs(obj, run, jobs, artifacts)
                backend[field] = original
        shard = by_name['PostgreSQL Shard 2']
        shard.update(status='in_progress', conclusion=None)
        with self.assertRaises(source.Pending):
            source.validate_live_jobs(obj, run, jobs, artifacts)
        for conclusion in ('failure', 'cancelled', 'skipped'):
            shard.update(status='completed', conclusion=conclusion)
            with self.subTest(conclusion=conclusion), self.assertRaises(source.RemoteFailure):
                source.validate_live_jobs(obj, run, jobs, artifacts)
        shard.update(status='completed', conclusion='success', run_attempt=1)
        with self.assertRaises(store.IntegrityError):
            source.validate_live_jobs(obj, run, jobs, artifacts)

    def test_metadata_shards_and_terminal_failure_snapshots(self):
        workflow = b'jobs:\n  scanner-definitions:\n  postgres-shard-1:\n  postgres-shard-2:\n  postgres-shard-3:\n'
        jobs = self.jobs(scanner=True, shards=True)
        skipped = [{'name': name, 'status': 'completed', 'conclusion': 'skipped'}
                   for name in sorted(source.SHARD_NAMES | {'Scanner Definitions'})]
        snapshot.verify_job_inventory(workflow, jobs, skipped)
        for outcome in ('failure', 'cancelled', 'skipped'):
            failed = self.jobs(scanner=True, shards=True)
            next(job for job in failed if job['name'] == 'PostgreSQL Shard 2').update(
                conclusion=outcome, steps=[])
            snapshot.verify_job_inventory(workflow, failed, skipped)
        for outcome in ('missing', 'duplicate', 'failure', 'cancelled', 'success', 'pending'):
            candidate = [dict(job) for job in skipped]
            shard = next(job for job in candidate if job['name'] == 'PostgreSQL Shard 2')
            if outcome == 'missing':
                candidate.remove(shard)
            elif outcome == 'duplicate':
                candidate.append(dict(shard))
            elif outcome == 'pending':
                shard.update(status='in_progress', conclusion=None)
            else:
                shard['conclusion'] = outcome
            with self.subTest(outcome=outcome), self.assertRaises(RuntimeError):
                source.validate_metadata_scanner(workflow, candidate)

    def test_source_inventory_bound_to_authenticated_old_or_new_workflow(self):
        old, new = b'jobs:\n  classify:\n', b'jobs:\n  scanner-definitions:\n'
        legacy, current = self.jobs(), self.jobs(scanner=True)
        source.validate_workflow_jobs(old, legacy)
        source.validate_workflow_jobs(new, current)
        for workflow, jobs in ((new, legacy), (old, current),
                               (new, current + [dict(current[-1], id=999, name='Unexpected')])):
            with self.subTest(workflow=workflow, count=len(jobs)), self.assertRaises(RuntimeError):
                source.validate_workflow_jobs(workflow, jobs)
        broken = self.jobs(scanner=True)
        next(job for job in broken if job['name'] == 'Scanner Definitions')['steps'].pop()
        with self.assertRaises(RuntimeError):
            source.validate_workflow_jobs(new, broken)

    def test_snapshot_binds_both_source_and_metadata_to_workflow(self):
        old, new = b'jobs:\n  classify:\n', b'jobs:\n  scanner-definitions:\n'
        legacy, current = self.jobs(), self.jobs(scanner=True)
        skipped = {'name': 'Scanner Definitions', 'status': 'completed', 'conclusion': 'skipped'}
        snapshot.verify_job_inventory(old, legacy, [])
        snapshot.verify_job_inventory(new, current, [skipped])
        for status, conclusion in (('in_progress', None), ('completed', 'failure')):
            unfinished = self.jobs(scanner=True)
            scanner = next(job for job in unfinished if job['name'] == 'Scanner Definitions')
            scanner.update(status=status, conclusion=conclusion, steps=[])
            snapshot.verify_job_inventory(new, unfinished, [skipped])
            unfinished = self.jobs(scanner=True)
            docker = next(job for job in unfinished if job['name'] == 'Docker Build (amd64)')
            docker.update(status=status, conclusion=conclusion, steps=[])
            snapshot.verify_job_inventory(new, unfinished, [skipped])
        for workflow, source_jobs, metadata_jobs in ((new, legacy, [skipped]),
                                                      (new, current, []),
                                                      (old, current, []),
                                                      (new, current, [dict(skipped, conclusion='success')])):
            with self.subTest(workflow=workflow, count=len(source_jobs)), self.assertRaises((ValueError, RuntimeError)):
                snapshot.verify_job_inventory(workflow, source_jobs, metadata_jobs)

    def test_metadata_requires_scanner_skipped_only_for_new_workflow(self):
        old, new = b'jobs:\n  classify:\n', b'jobs:\n  scanner-definitions:\n'
        skipped = {'name': 'Scanner Definitions', 'status': 'completed', 'conclusion': 'skipped'}
        source.validate_metadata_scanner(old, [])
        # Skipped non-matrix jobs with dynamic names can retain their expression.
        other = dict(skipped, name="needs.classify.result == 'success' && needs.classify.outputs.mode == 'metadata' "
                                  "&& 'Metadata only / PostgreSQL Migration Parity' || 'PostgreSQL Migration Parity'")
        source.validate_metadata_scanner(new, [other, skipped])
        expression = other['name'].replace('PostgreSQL Migration Parity', 'Scanner Definitions')
        for workflow, jobs in ((new, []), (old, [skipped]),
                               (new, [dict(skipped, name=expression)]),
                               (new, [dict(skipped, name='Metadata only / Scanner Definitions')]),
                               (new, [dict(skipped, status='in_progress', conclusion=None)]),
                               (new, [dict(skipped, conclusion='success')]),
                               (new, [dict(skipped, conclusion='failure')]),
                               (new, [skipped, skipped])):
            with self.subTest(workflow=workflow, jobs=jobs), self.assertRaises(RuntimeError):
                source.validate_metadata_scanner(workflow, jobs)


if __name__ == '__main__':
    parser = argparse.ArgumentParser()
    parser.add_argument('--profile-verifier', required=True)
    args, remaining = parser.parse_known_args()
    VERIFIER = Path(args.profile_verifier).resolve(strict=True)
    unittest.main(argv=[sys.argv[0], *remaining])
