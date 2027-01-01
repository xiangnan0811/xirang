#!/usr/bin/env python3
"""Offline functional tests for the read-only APK monitor."""
import base64
import hashlib
import importlib.util
import io
import json
import shutil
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
        shutil.copytree(watch.bi.LOCK.parent, baseline)
        self.baseline = baseline
        self.lock = watch.bi.read_json(baseline / 'lock.json')
        self.lock.pop('development_only', None)
        watch.bi.write_json(baseline / 'lock.json', self.lock)
        # A maintenance checkout has a candidate recipe alongside the adopted
        # lock. Model main from the latter, retaining its original spec digest.
        adopted = {
            'schema_version': self.lock['schema_version'], 'registry': self.lock['registry'],
            'bases': {name: base['source'] for name, base in self.lock['bases'].items()},
            'profiles': {role: {key: value for key, value in profile.items() if key not in ('ref', 'platforms')}
                         for role, profile in self.lock['profiles'].items()},
        }
        watch.bi.write_json(baseline / 'spec.json', adopted)
        self.spec = {'bases': adopted['bases'],
                     'profiles': {'worker-runtime': {'roots': ['curl=1-r0']}}}
        self.env = {'GITHUB_SHA': 'c' * 40, 'GITHUB_RUN_ID': '8', 'GITHUB_STEP_SUMMARY': str(self.root / 'summary'), 'GITHUB_OUTPUT': str(self.root / 'output'), 'RUNNER_TEMP': str(self.root)}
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
            self.success = watch.execute(api, self.env, run)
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

        self.assertIn('inactive', (self.root / 'summary').read_text())

    def restrict(self, arch, role, *thresholds):
        platform = 'linux/' + arch
        entry = self.lock['profiles'][role]['platforms'][platform]
        manifest = watch.bi.read_json(self.baseline / 'manifests' / watch.bi.manifest_name(role, arch))
        installed = next(p['version'] for p in manifest['installed'] if p['name'] == 'busybox')
        findings = [dict(PkgName='busybox', InstalledVersion=installed, FixedVersion=v,
                         VulnerabilityID=f'CVE-2026-{10000+i}', Severity='HIGH', available=installed,
                         status='UPSTREAM_PENDING', index_sha256='a' * 64) for i, v in enumerate(thresholds)]
        path = self.baseline / 'security' / arch / (role + '.json')
        watch.bi.write_json(path, dict(role=role, arch=arch, image_id='sha256:' + 'b' * 64,
                            manifest_sha256=entry['manifest_sha256'], report_sha256='c' * 64,
                            decision='UPSTREAM_PENDING', findings=findings, run_id='123', attempt='1'))
        self.lock.setdefault('development_only', {}).setdefault(platform, {})[role] = {
            'manifest_sha256': entry['manifest_sha256'], 'evidence_sha256': watch.bi.sha(path.read_bytes())}
        watch.bi.write_json(self.baseline / 'lock.json', self.lock)
        return path

    def test_automatic_partial_shared_thresholds_and_recovery(self):
        self.restrict('arm64', 'cgo-builder', '1.37.0-r40', '1.37.0-r42')
        self.restrict('arm64', 'supercronic-builder', '1.37.0-r40')
        self.restrict('amd64', 'worker-runtime', '1.37.0-r40')
        def supply(image, series, arch, requests):
            self.assertEqual((series, arch), ('3.24', 'arm64') if arch == 'arm64' else ('3.23', 'amd64'))
            self.assertEqual([r[2] for r in requests], ['1.37.0-r40', '1.37.0-r42'] if arch == 'arm64' else ['1.37.0-r40'])
            return [dict(status='FIX_AVAILABLE' if fixed <= current else 'UPSTREAM_PENDING',
                         available=current, index_sha256=index) for _, _, fixed in requests]
        current, index = '1.37.0-r41', 'a' * 64
        with mock.patch.object(watch, 'monitor_supply', side_effect=supply) as lookup:
            calls, output = self.execute(FakeAPI(None, absent=True), None)
            self.assertEqual(calls, [])
            self.assertEqual(lookup.call_count, 2)
            self.assertIn('::warning::', output)
            state = self.state()
            self.assertEqual(state['kind'], 'partial')
            self.assertEqual(state['main_sha'], self.env['GITHUB_SHA'])
            self.assertEqual(state['lock_sha256'], watch.bi.sha((self.baseline / 'lock.json').read_bytes()))
            summary = (self.root / 'summary').read_text()
            self.assertIn('arm64 cgo-builder: **partial**', summary)
            self.assertIn('arm64 supercronic-builder: **available**', summary)
            self.assertIn('amd64 worker-runtime: **available**', summary)
            index = 'b' * 64
            self.env['GITHUB_SHA'] = 'd' * 40
            _, output = self.execute(FakeAPI(None, absent=True, previous=state), None)
            self.assertEqual(output, '')
            current = '1.37.0-r43'
            _, output = self.execute(FakeAPI(None, absent=True, previous=state), None)
            self.assertIn('::notice::', output)
            self.assertEqual(self.state()['kind'], 'available')
            self.assertTrue(self.success)

    def test_exact_candidate_does_not_hide_pending_or_unknown_supply(self):
        self.restrict('arm64', 'worker-runtime', '1.37.0-r42')
        api = FakeAPI(self.candidate)
        with mock.patch.object(watch, 'monitor_supply') as lookup:
            lookup.return_value = [dict(status='UPSTREAM_PENDING', available='1.37.0-r41', index_sha256='b'*64)]
            self.execute(api, self.process())
            self.assertEqual(self.state()['kind'], 'partial')
            self.assertEqual(self.state()['watch_sha'], api.sha)
            self.assertIn('worker-runtime: **missing**', (self.root / 'summary').read_text())
            lookup.return_value = [dict(status='UNKNOWN', available='', index_sha256='b'*64)]
            self.execute(api, self.process())
            self.assertFalse(self.success)
            self.assertEqual(self.state()['kind'], 'error')
            lookup.side_effect = ValueError('untrusted raw input')
            self.execute(api, self.process())
            self.assertFalse(self.success)
            self.assertIn('Alpine 3.23 main for arm64', self.state()['reason'])
            self.assertNotIn('untrusted raw input', (self.root / 'summary').read_text())

    def test_index_failure_keeps_other_series_and_exact_observation(self):
        self.restrict('arm64', 'worker-runtime', '1.37.0-r40')
        self.restrict('arm64', 'cgo-builder', '1.37.0-r42')
        ready = [dict(status='FIX_AVAILABLE', available='1.37.0-r43', index_sha256='d'*64)]
        for outcomes in ([ValueError(), ready], [ready, ValueError()]):
            with self.subTest(first_failed=isinstance(outcomes[0], ValueError)), \
                 mock.patch.object(watch, 'monitor_supply', side_effect=outcomes):
                self.execute(FakeAPI(self.candidate), self.process())
                state = self.state()
                self.assertFalse(self.success)
                self.assertEqual(state['kind'], 'error')
                self.assertEqual(state['missing'], [])
                self.assertEqual(state['recipe'][0]['pin'], 'curl=1-r0')
                self.assertCountEqual([r['status'] for r in state['fixes']], ['INDEX_ERROR', 'FIX_AVAILABLE'])
                summary = (self.root / 'summary').read_text()
                self.assertIn('INDEX_ERROR', summary)
                self.assertIn('1.37.0-r43', summary)
                self.assertIn('All applicable exact pins are available', summary)

    def test_mismatched_main_recipe_stops_before_candidate_preflight(self):
        path = self.baseline / 'spec.json'
        recipe = watch.bi.load_spec(path)
        roots = recipe['profiles']['core-runtime']['roots']
        roots[0] = roots[0].split('=', 1)[0] + '=999.0-r0'
        watch.bi.validate_spec(recipe)
        watch.bi.write_json(path, recipe)
        calls, _ = self.execute(FakeAPI(self.candidate), self.process())
        self.assertFalse(self.success)
        self.assertEqual(self.state()['kind'], 'error')
        self.assertEqual(calls, [])

    def test_invalid_receipt_fails_before_lookup(self):
        path = self.restrict('arm64', 'worker-runtime', '1.37.0-r42')
        path.write_bytes(path.read_bytes() + b' ')
        with mock.patch.object(watch, 'monitor_supply') as lookup:
            self.execute(FakeAPI(None, absent=True), None)
            self.assertFalse(self.success)
            self.assertEqual(self.state()['kind'], 'error')
            lookup.assert_not_called()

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

    def test_platform_roots_track_swapped_versions_and_old_state(self):
        self.execute(FakeAPI(self.candidate), self.process())
        legacy = self.state()
        legacy['recipe'] = [{'role': 'worker-runtime', 'pin': 'curl=1-r0'}]
        _, output = self.execute(FakeAPI(self.candidate, previous=legacy), self.process())
        self.assertNotIn('::notice::', output)
        message = 'build-inputs: unavailable APK pins:\narm64 worker-runtime v3.23 curl=1-r0: available versions: (none)\n'
        self.execute(FakeAPI(self.candidate), self.process(message, 1))
        legacy_missing = self.state()
        legacy_missing['recipe'] = [{'role': 'worker-runtime', 'pin': 'curl=1-r0'}]
        _, output = self.execute(FakeAPI(self.candidate, previous=legacy_missing), self.process(message, 1))
        self.assertNotIn('::warning::', output)

        profile = {'roots': ['curl=1-r0'], 'platform_overrides': {'linux/arm64': {'curl': '2-r0'}}}
        candidate = json.dumps({**self.spec, 'schema_version': 2, 'profiles': {'worker-runtime': profile}}).encode()
        self.execute(FakeAPI(candidate), self.process())
        status = self.state()
        self.assertEqual(status['recipe'], [
            {'arch': 'amd64', 'role': 'worker-runtime', 'pin': 'curl=1-r0'},
            {'arch': 'arm64', 'role': 'worker-runtime', 'pin': 'curl=2-r0'},
        ])
        summary = (self.root / 'summary').read_text()
        self.assertIn('amd64 worker-runtime: `curl=1-r0`', summary)
        self.assertIn('arm64 worker-runtime: `curl=2-r0`', summary)
        swapped = {'roots': ['curl=2-r0'], 'platform_overrides': {'linux/arm64': {'curl': '1-r0'}}}
        swapped_candidate = json.dumps({**self.spec, 'schema_version': 2, 'profiles': {'worker-runtime': swapped}}).encode()
        _, output = self.execute(FakeAPI(swapped_candidate, previous=status), self.process())
        self.assertIn('::notice::', output)

    def test_missing_diagnostic_must_match_its_architecture(self):
        profile = {'roots': ['curl=1-r0'], 'platform_overrides': {'linux/arm64': {'curl': '2-r0'}}}
        candidate = json.dumps({**self.spec, 'schema_version': 2, 'profiles': {'worker-runtime': profile}}).encode()
        message = 'build-inputs: unavailable APK pins:\namd64 worker-runtime v3.23 curl=2-r0: available versions: (none)\n'
        self.execute(FakeAPI(candidate), self.process(message, 1))
        self.assertEqual(self.state()['kind'], 'error')
        self.assertEqual(self.state()['reason'], 'unexpected missing pin')
        self.execute(FakeAPI(candidate), self.process(message.replace('amd64', 'arm64'), 1))
        self.assertEqual(self.state()['kind'], 'missing')
        self.assertEqual(self.state()['missing'][0]['arch'], 'arm64')

    def test_platform_refresh_pins_are_isolated(self):
        updates = json.dumps({'worker-runtime': {
            'common': ['common=1-r0'],
            'linux/amd64': ['sqlite-libs=3-r1'],
            'linux/arm64': ['sqlite-libs=4-r1'],
        }}).encode()
        message = 'build-inputs: unavailable APK pins:\narm64 worker-runtime v3.23 sqlite-libs=3-r1: available versions: (none)\n'
        self.execute(FakeAPI(self.candidate, updates=updates), self.process(message, 1))
        self.assertEqual(self.state()['reason'], 'unexpected missing pin')
        self.execute(FakeAPI(self.candidate, updates=updates), self.process(message.replace('3-r1', '4-r1'), 1))
        status = self.state()
        self.assertEqual(status['kind'], 'missing')
        recipe = {(row['arch'], row['pin']) for row in status['recipe']}
        self.assertIn(('amd64', 'common=1-r0'), recipe)
        self.assertIn(('arm64', 'common=1-r0'), recipe)
        self.assertIn(('amd64', 'sqlite-libs=3-r1'), recipe)
        self.assertIn(('arm64', 'sqlite-libs=4-r1'), recipe)
        self.assertNotIn(('arm64', 'sqlite-libs=3-r1'), recipe)
        self.assertNotIn(('amd64', 'sqlite-libs=4-r1'), recipe)
        changed = json.dumps({'worker-runtime': {
            'common': ['common=1-r0'],
            'linux/amd64': ['sqlite-libs=4-r1'],
            'linux/arm64': ['sqlite-libs=3-r1'],
        }}).encode()
        _, output = self.execute(FakeAPI(self.candidate, updates=changed, previous=status), self.process(message, 1))
        self.assertIn('::warning::', output)
        self.execute(FakeAPI(self.candidate, updates=updates), self.process())
        available = self.state()
        _, output = self.execute(FakeAPI(self.candidate, updates=changed, previous=available), self.process())
        self.assertIn('::notice::', output)

    def test_invalid_refresh_selector_fails_before_preflight(self):
        updates = json.dumps({'worker-runtime': {'linux/arm64': ['sqlite-libs=3-r1'], 'other': []}}).encode()
        calls, _ = self.execute(FakeAPI(self.candidate, updates=updates), self.process())
        self.assertEqual(calls, [])
        self.assertEqual(self.state()['reason'], 'Invalid refresh selection')

    def test_changed_bases_never_call_preflight(self):
        candidate = dict(self.spec, bases={'alpine': 'different'})
        calls, output = self.execute(FakeAPI(json.dumps(candidate).encode()), self.process())
        self.assertEqual(calls, [])
        self.assertEqual(self.state()['kind'], 'error')
        self.assertIn('::warning::', output)

    def test_inaccessible_preflight_is_not_missing(self):
        _, output = self.execute(FakeAPI(self.candidate), self.process('build-inputs: APKINDEX lookup failure\n', 1))
        self.assertFalse(self.success)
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

    def test_missing_native_transitive_package_identifies_target(self):
        message = 'build-inputs: additional pin names unknown package worker-runtime arm64: libfoo\n'
        self.execute(FakeAPI(self.candidate, updates=b'{}'), self.process(message, 1))
        self.assertIn('libfoo is absent from the retained worker-runtime arm64 inventory',
                      (self.root / 'summary').read_text())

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
