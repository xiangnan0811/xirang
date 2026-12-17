#!/usr/bin/env python3
"""Offline functional tests for the read-only APK monitor."""
import base64
import hashlib
import importlib.util
import io
import json
import os
from pathlib import Path
import subprocess
import tempfile
import unittest
import urllib.error
from unittest import mock
import zipfile

spec = importlib.util.spec_from_file_location('watch_build_inputs', Path(__file__).with_name('watch-build-inputs.py'))
watch = importlib.util.module_from_spec(spec)
spec.loader.exec_module(watch)


class FakeAPI:
    def __init__(self, candidate, updates=None, previous=None, absent=False):
        self.repository = 'owner/repo'
        self.candidate = candidate
        self.updates = updates
        self.previous = previous
        self.absent = absent
        self.sha = 'a' * 40
        self.source_id = 7
        self.source_attempt = 1
        self.source_status = 'completed'
        self.missing_response = io.BytesIO()
        self.calls = []

    def get(self, path):
        self.calls.append(path)
        if path == '/git/ref/heads/watch-apk':
            if self.absent:
                raise urllib.error.HTTPError(path, 404, 'missing', {}, self.missing_response)
            return {'object': {'sha': self.sha}}
        if path == '/actions/artifacts?name=watch-build-inputs-state&per_page=30&page=1':
            if self.previous is None:
                return {'artifacts': []}
            data = self.archive()
            return {'artifacts': [{'id': 5, 'name': watch.ARTIFACT, 'expired': False, 'digest': 'sha256:' + hashlib.sha256(data).hexdigest(), 'workflow_run': {'id': self.source_id}}]}
        if path == '/actions/runs/%d' % self.source_id:
            return {'id': self.source_id, 'run_attempt': self.source_attempt, 'head_branch': 'main', 'head_repository': {'full_name': self.repository}, 'event': 'schedule', 'status': self.source_status, 'path': '.github/workflows/watch-build-inputs.yml'}
        raise AssertionError(path)

    def contents(self, path, sha, optional=False):
        self.calls.append((path, sha))
        assert sha == self.sha
        return self.updates if path.endswith('refresh.json') else self.candidate

    def archive(self):
        stream = io.BytesIO()
        with zipfile.ZipFile(stream, 'w') as archive:
            archive.writestr('watch-build-inputs-state.json', json.dumps({'schema_version': 1, 'status': self.previous}))
        return stream.getvalue()

    def artifact(self, artifact_id):
        assert artifact_id == 5
        return self.archive()


class MonitorTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name)
        baseline = self.root / 'deploy/build-inputs'
        baseline.mkdir(parents=True)
        self.baseline = baseline
        self.spec = {'bases': {'alpine': 'same'}, 'profiles': {'worker-runtime': {'roots': ['curl=1-r0']}}}
        (baseline / 'spec.json').write_text(json.dumps(self.spec))
        self.env = {'GITHUB_RUN_ID': '8', 'GITHUB_STEP_SUMMARY': str(self.root / 'summary'), 'GITHUB_OUTPUT': str(self.root / 'output'), 'RUNNER_TEMP': str(self.root)}
        self.patch = mock.patch.object(watch, 'ROOT', self.root)
        self.patch.start()
        self.addCleanup(self.patch.stop)
        self.candidate = json.dumps(self.spec).encode()

    def process(self, stderr='', rc=0):
        return subprocess.CompletedProcess([], rc, stdout='', stderr=stderr)

    def execute(self, api, result):
        calls = []
        def run(cmd, **kwargs):
            calls.append(cmd)
            return result
        output = io.StringIO()
        with mock.patch('sys.stdout', output):
            watch.execute(api, self.env, run)
        return calls, output.getvalue()

    def state(self):
        return json.loads((self.root / 'watch-build-inputs-state.json').read_text())['status']

    def test_absent_branch_skips_all_preflight_and_state_lookup(self):
        api = FakeAPI(self.candidate, absent=True)
        calls, output = self.execute(api, self.process())
        self.assertEqual(calls, [])
        self.assertEqual(api.calls, ['/git/ref/heads/watch-apk'])
        self.assertIn('skipped', output)
        self.assertTrue(api.missing_response.closed)
        self.assertFalse((self.root / 'watch-build-inputs-state.json').exists())

    def test_first_ready_then_unchanged_and_recovered(self):
        first = FakeAPI(self.candidate)
        calls, output = self.execute(first, self.process())
        self.assertIn('::notice::', output)
        self.assertNotIn('--baseline', calls[0])
        self.assertEqual(self.state()['kind'], 'available')
        self.assertEqual(self.state()['missing'], [])
        self.assertEqual(self.state()['recipe'][0]['pin'], 'curl=1-r0')
        self.assertIn('curl=1-r0', (self.root / 'summary').read_text())
        previous = self.state()
        changed_sha = FakeAPI(self.candidate, previous=previous)
        changed_sha.sha = 'b' * 40
        _, output = self.execute(changed_sha, self.process())
        self.assertNotIn('::notice::', output)
        self.assertNotIn('::warning::', output)
        _, output = self.execute(FakeAPI(self.candidate, previous={'kind': 'missing', 'pins': []}), self.process())
        self.assertIn('::notice::', output)

    def test_missing_changed_versions_and_refresh_selection(self):
        updates = json.dumps({'worker-runtime': ['sqlite-libs=3-r1']}).encode()
        message = 'build-inputs: unavailable APK pins:\narm64 worker-runtime v3.23 sqlite-libs=3-r1: available versions: 4-r0, 3-r2\n'
        api = FakeAPI(self.candidate, updates=updates)
        calls, output = self.execute(api, self.process(message, 1))
        self.assertIn('--baseline', calls[0])
        self.assertIn('--updates', calls[0])
        self.assertIn('::warning::', output)
        status = self.state()
        self.assertEqual(status['kind'], 'missing')
        missing = status['missing']
        self.assertEqual(missing[0]['versions'], ['3-r2', '4-r0'])
        self.assertEqual(missing[0]['arch'], 'arm64')
        _, output = self.execute(FakeAPI(self.candidate, updates=updates, previous=status), self.process(message, 1))
        self.assertNotIn('::warning::', output)
        changed = message.replace('4-r0, 3-r2', '4-r1')
        _, output = self.execute(FakeAPI(self.candidate, updates=updates, previous=status), self.process(changed, 1))
        self.assertNotIn('::warning::', output)
        self.assertIn('4-r1', (self.root / 'summary').read_text())
        changed_arch = message.replace('arm64 worker-runtime', 'amd64 worker-runtime')
        _, output = self.execute(FakeAPI(self.candidate, updates=updates, previous=status), self.process(changed_arch, 1))
        self.assertIn('::warning::', output)

    def test_changed_bases_never_call_preflight(self):
        candidate = dict(self.spec, bases={'alpine': 'different'})
        calls, output = self.execute(FakeAPI(json.dumps(candidate).encode()), self.process())
        self.assertEqual(calls, [])
        self.assertEqual(self.state()['kind'], 'error')
        self.assertIn('::warning::', output)

    def test_inaccessible_preflight_is_not_missing(self):
        _, output = self.execute(FakeAPI(self.candidate), self.process('build-inputs: APKINDEX lookup failure\n', 1))
        self.assertEqual(self.state()['kind'], 'error')
        self.assertIn('::warning::', output)

    def test_rerun_reads_prior_attempt_without_repeating_notice(self):
        self.execute(FakeAPI(self.candidate), self.process())
        previous = self.state()
        api = FakeAPI(self.candidate, previous=previous)
        api.source_id = 8
        api.source_attempt = 2
        api.source_status = 'in_progress'
        self.env['GITHUB_RUN_ATTEMPT'] = '2'
        _, output = self.execute(api, self.process())
        self.assertNotIn('::notice::', output)
        self.assertIn('/actions/runs/8', api.calls)

    def test_same_run_requires_matching_authenticated_attempt(self):
        self.execute(FakeAPI(self.candidate), self.process())
        api = FakeAPI(self.candidate, previous=self.state())
        api.source_id = 8
        api.source_attempt = 1
        api.source_status = 'in_progress'
        self.env['GITHUB_RUN_ATTEMPT'] = '2'
        _, output = self.execute(api, self.process())
        self.assertIn('::notice::', output)

    def test_preflight_diagnostics_are_actionable_and_sanitized(self):
        index = 'build-inputs: APKINDEX lookup failure for v3.23/main/aarch64: secret ::warning::\n'
        _, output = self.execute(FakeAPI(self.candidate), self.process(index, 1))
        summary = (self.root / 'summary').read_text()
        self.assertIn('v3.23/main/aarch64', summary)
        self.assertNotIn('secret', summary)
        self.assertNotIn('secret', output)
        prior = self.state()
        _, output = self.execute(FakeAPI(self.candidate, previous=prior), self.process(index.replace('secret', 'different'), 1))
        self.assertNotIn('::warning::', output)
        refresh = 'build-inputs: duplicate additional pin for worker-runtime\n'
        self.execute(FakeAPI(self.candidate, updates=b'{}'), self.process(refresh, 1))
        self.assertIn('Check refresh.json for worker-runtime', (self.root / 'summary').read_text())
        self.assertEqual(self.state()['reason'], 'Invalid refresh selection')

    def test_previous_state_failure_does_not_save_or_announce(self):
        api = FakeAPI(self.candidate, previous={'kind': 'available'})
        api.artifact = lambda _: b'bad digest'
        with self.assertRaises(watch.MonitorError):
            self.execute(api, self.process())
        self.assertFalse((self.root / 'watch-build-inputs-state.json').exists())
        self.assertIn('Previous monitor state is inaccessible', (self.root / 'summary').read_text())

    def test_only_one_resolved_sha_is_used_for_candidate_files(self):
        api = FakeAPI(self.candidate)
        self.execute(api, self.process())
        self.assertEqual([item[1] for item in api.calls if isinstance(item, tuple)], ['a' * 40, 'a' * 40])

    def test_content_bytes_are_decoded_as_data(self):
        api = watch.API('owner/repo', 'token')
        with mock.patch.object(api, 'get', return_value={'type': 'file', 'encoding': 'base64', 'content': base64.b64encode(self.candidate).decode()}):
            self.assertEqual(api.contents('deploy/build-inputs/spec.json', 'a' * 40), self.candidate)


if __name__ == '__main__':
    unittest.main()
