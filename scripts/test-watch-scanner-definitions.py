#!/usr/bin/env python3
"""Exercise the real selector with isolated registry and clock inputs."""
import contextlib
import datetime as dt
import hashlib
import importlib.util
import io
import json
from pathlib import Path
import tempfile
import unittest
from unittest import mock
import zipfile

spec = importlib.util.spec_from_file_location('watch', Path(__file__).with_name('watch-scanner-definitions.py'))
watch = importlib.util.module_from_spec(spec)
spec.loader.exec_module(watch)
s = watch.selector


class WatchTests(unittest.TestCase):
    def setUp(self):
        self.now = dt.datetime(2026, 12, 21, tzinfo=dt.timezone.utc)
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name)
        self.dockerfile = self.root / 'Dockerfile'
        self.dockerfile.write_text(f'FROM --platform=linux/amd64 {s.VERIFIER} AS scanner-definitions\n')
        self.env = dict(GITHUB_RUN_ID='124', GITHUB_RUN_ATTEMPT='1', GITHUB_SHA='a'*40,
                        RUNNER_TEMP=temp.name, GITHUB_STEP_SUMMARY=str(self.root / 'summary'),
                        GITHUB_OUTPUT=str(self.root / 'output'))
        self.inputs = {'baseline': self.cvd(1, -10)}
        self.refs = {}
        stack = contextlib.ExitStack()
        self.addCleanup(stack.close)
        clock = stack.enter_context(mock.patch.object(dt, 'datetime', wraps=dt.datetime))
        clock.now.return_value = self.now
        stack.enter_context(mock.patch.object(watch, 'DOCKERFILE', self.dockerfile))
        stack.enter_context(mock.patch.object(s, 'run'))
        stack.enter_context(mock.patch.object(s, 'image_digest', side_effect=lambda registry, ref: self.refs.get(ref.split(':')[-1], 'baseline')))
        def inspect(ref, directory):
            result = self.inputs[ref]
            if isinstance(result, Exception):
                raise result
            return result
        self.inspect = stack.enter_context(mock.patch.object(s, 'inspect', side_effect=inspect))

    def cvd(self, version, hours):
        return {n: (version, self.now - s.MAX_AGE + dt.timedelta(hours=hours), str(version)*64) for n in s.NAMES}

    def test_thresholds_and_expiry(self):
        for hours, expected in [(49, 'healthy'), (48, 'expiring'), (25, 'expiring'), (24, 'critical'),
                                (1, 'critical'), (0, 'unavailable'), (-1, 'unavailable')]:
            with self.subTest(hours=hours):
                self.inputs['baseline'] = self.cvd(1, hours)
                value = watch.observe(self.dockerfile)
                self.assertEqual(value['kind'], expected)
                if hours > 0:
                    self.assertEqual(value['selected']['remaining_seconds'], hours*3600)

    def test_advisory_does_not_change_normal_selection(self):
        self.refs.update({'1.4': 'first', 'stable': 'first', 'stable-debian': 'fresh'})
        self.inputs.update(first=self.cvd(2, 12), fresh=self.cvd(3, 140))
        self.assertEqual(s.select(self.dockerfile), 'scanner-definitions=docker-image://first')
        self.assertEqual(self.inspect.call_count, 2)
        self.inspect.reset_mock()
        state = watch.observe(self.dockerfile)
        self.assertEqual(state['kind'], 'critical')
        self.assertEqual(state['selected']['image'], 'first')
        self.assertEqual(state['alternative']['image'], 'fresh')
        self.assertEqual(state['sources']['stable']['result'], 'duplicate')
        self.assertEqual(self.inspect.call_count, 3)
        self.inputs['first'] = self.cvd(2, 60)
        state = watch.observe(self.dockerfile)
        self.assertEqual(state['sources']['stable-debian']['result'], 'unchecked')
        self.assertNotIn('alternative', state)

    def test_slow_or_malformed_optional_source_preserves_verified_warning(self):
        self.refs.update({'1.4': 'first', 'stable': 'failed'})
        for failure in (watch.Deadline(), KeyError('bad response')):
            self.inputs.update(first=self.cvd(2, 12), failed=failure)
            code, output, record = self.execute()
            self.assertEqual(code, 0)
            self.assertIn('inconclusive', output)
            self.assertEqual(record['status']['kind'], 'critical')
            self.assertEqual(record['status']['selected']['image'], 'first')
            self.assertEqual(record['status']['sources']['stable']['result'], 'unchecked')
        self.inputs['baseline'] = watch.Deadline()
        self.assertEqual(watch.observe(self.dockerfile)['kind'], 'error')

    def test_sigtool_rejection_vs_execution_failure(self):
        self.refs['1.4'] = 'invalid'
        self.inspect.side_effect = lambda ref, directory: self.inputs['baseline'] if ref == 'baseline' else s.verify_file(directory, 'daily')
        for message, expected in [("ERROR: cvdinfo: Verification: Can't verify database integrity\n", 'unavailable'),
                                  ('docker unavailable', 'error')]:
            s.run.side_effect = [None, s.subprocess.CalledProcessError(1, 'sigtool', stderr=message)]
            self.assertEqual(watch.observe(self.dockerfile)['kind'], expected)

    def test_invalid_sets_and_partial_outage(self):
        self.refs.update({'1.4': 'offline', 'stable': 'bad', 'latest': 'rollback', 'unstable': 'changed', 'stable-debian': 'good'})
        self.inputs.update(offline=TimeoutError(), bad=s.InvalidCandidate('bad signature'), rollback=self.cvd(0, 77),
                           changed=dict(self.cvd(2, 50), main=(1, self.now, 'different')), good=self.cvd(2, 50))
        state = watch.observe(self.dockerfile)
        self.assertEqual(state['kind'], 'healthy')
        self.assertEqual(state['selected']['image'], 'good')
        self.assertEqual([state['sources'][k]['result'] for k in self.refs],
                         ['error', 'invalid', 'rejected', 'rejected', 'eligible'])
        del self.refs['stable-debian']
        self.assertEqual(watch.observe(self.dockerfile)['kind'], 'error')
        del self.refs['1.4']
        self.assertEqual(watch.observe(self.dockerfile)['kind'], 'unavailable')

    def test_truncated_registry_response_does_not_erase_verified_selection(self):
        self.refs.update({'1.4': 'first', 'stable': 'truncated', 'latest': 'wrong-arch'})
        self.inputs.update(first=self.cvd(2, 8), truncated=watch.http.client.IncompleteRead(b'partial'))
        self.inputs['wrong-arch'] = s.InvalidCandidate('scanner image is not linux/amd64')
        code, output, record = self.execute()
        self.assertEqual(code, 0)
        self.assertIn('::warning::', output)
        self.assertEqual(record['status']['selected']['image'], 'first')
        self.assertEqual(record['status']['sources']['stable']['result'], 'error')
        self.assertEqual(record['status']['sources']['latest']['result'], 'invalid')
        self.inputs['baseline'] = self.inputs['truncated']
        self.assertEqual(watch.observe(self.dockerfile)['kind'], 'error')

    def test_unreadable_baseline_is_not_expiry(self):
        self.inputs['baseline'] = TimeoutError('sensitive diagnostic')
        state = watch.observe(self.dockerfile)
        self.assertEqual(state['kind'], 'error')
        self.assertNotIn('sensitive diagnostic', str(state))

    def execute(self, prior=None, corrupt=False):
        api = mock.Mock(repository='owner/repo')
        artifacts = []
        if prior:
            buf = io.BytesIO()
            with zipfile.ZipFile(buf, 'w') as z:
                z.writestr(watch.ARTIFACT + '.json', json.dumps(prior))
            raw = buf.getvalue()
            api.artifact.return_value = raw + b'x' if corrupt else raw
            artifacts.append(dict(name=watch.ARTIFACT, id=7, workflow_run={'id': 123},
                                  digest='sha256:' + hashlib.sha256(raw).hexdigest()))
        api.get.side_effect = [dict(artifacts=artifacts), dict(id=123, path='.github/workflows/' + watch.WORKFLOW,
                               head_branch='main', event='schedule', status='completed', head_repository={'full_name': api.repository})]
        file = self.root / (watch.ARTIFACT + '.json')
        file.unlink(missing_ok=True)
        out = io.StringIO()
        with contextlib.redirect_stdout(out), contextlib.redirect_stderr(out):
            code = watch.execute(api, self.env)
        return code, out.getvalue(), json.loads(file.read_bytes()) if file.exists() else None

    def test_failure_then_recovery_and_no_notification_churn(self):
        code, output, failed = self.execute()
        self.assertEqual(code, 1)
        self.assertIn('::error::', output)
        self.assertEqual(failed['status']['kind'], 'unavailable')
        self.inputs['baseline'] = self.cvd(2, 48)
        code, output, warning = self.execute(failed)
        self.assertEqual(code, 0)
        self.assertIn('::warning::', output)
        self.inputs['baseline'] = self.cvd(2, 37)
        self.env['GITHUB_SHA'] = 'b'*40
        self.assertNotIn('::warning::', self.execute(warning)[1])
        self.inputs['baseline'] = self.cvd(3, 123)
        code, output, recovered = self.execute(warning)
        self.assertEqual(code, 0)
        self.assertIn('::notice::', output)
        self.assertEqual(recovered['status']['selected']['databases']['daily']['version'], 3)
        self.assertNotIn('::notice::', self.execute(recovered)[1])

    def test_corrupt_previous_artifact_cannot_signal_recovery(self):
        _, _, prior = self.execute()
        self.inputs['baseline'] = self.cvd(3, 120)
        code, output, record = self.execute(prior, corrupt=True)
        self.assertEqual(code, 1)
        self.assertNotIn('::notice::', output)
        self.assertIsNone(record)


if __name__ == '__main__':
    unittest.main()
