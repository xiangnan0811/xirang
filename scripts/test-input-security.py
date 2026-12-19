#!/usr/bin/env python3
"""Exercise input scan qualification without Docker, Trivy or network access."""
import hashlib
import importlib.util
import io
import json
import os
from pathlib import Path
import sys
import tempfile
import unittest
from unittest import mock

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE))
def load(name, filename):
    spec = importlib.util.spec_from_file_location(name, HERE / filename)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module

policy = load('input_security_tested', 'input-security.py')
fixtures = load('image_security_fixtures', 'test-image-security.py')
ROLE = 'worker-runtime'
ARCH = 'amd64'
DIGEST = 'a' * 64
INDEX = 'b' * 64
IMAGE = fixtures.IMAGE_ID


def manifest():
    report = fixtures.trivy_report()
    return {'installed': [{'name': p['Name'], 'version': p['Version']} for p in report['Results'][0]['Packages']]}


def result():
    return {'arch': ARCH, 'role': ROLE, 'manifest_sha256': DIGEST, 'image_id': IMAGE, 'findings': []}


def plan(old=None):
    old = manifest() if old is None else old
    return {'lock': {'bases': {'alpine': {'source': 'alpine:3.23@sha256:' + 'c' * 64,
                                           'platforms': {'linux/amd64': {'digest': 'sha256:' + 'd' * 64}}},
                               'go': {'source': 'golang:1.27.5-alpine3.24@sha256:' + 'e' * 64,
                                      'platforms': {'linux/amd64': {'digest': 'sha256:' + 'f' * 64},
                                                    'linux/arm64': {'digest': 'sha256:' + '1' * 64}}}},
                     'profiles': {ROLE: {'platforms': {'linux/amd64': {'manifest_sha256': DIGEST, 'ref': 'retained'}}}}},
            'roles': {ROLE: {ARCH: {'manifest': old, 'pins': ['musl=1.2.5-r20']}}}, 'updates': {}}


class EvaluationTests(unittest.TestCase):
    def setUp(self):
        self.output = Path('/capture')
        self.record = {}
        self.spec = {}
        self.evidence = result()
        self.manifest = manifest()
        self.plan = plan(self.manifest)
        self.selective = {'baseline_lock_sha256': 'identity', 'updates': {}, 'carrier': 'retained',
                          'manifest': self.manifest, 'pins': ['musl=1.2.5-r20'], 'deltas': []}
        self.patches = [mock.patch.object(policy, 'baseline_plan', return_value=self.plan),
                        mock.patch.object(policy.inputs, 'selective_identity', return_value={'baseline_lock_sha256': 'identity', 'updates': {}}),
                        mock.patch.object(policy.inputs, 'read_json', return_value=self.selective),
                        mock.patch.object(policy, 'check_supply', return_value=[{'status': 'UPSTREAM_PENDING', 'available': '1.2.5-r20', 'index_sha256': INDEX}])]
        self.mocks = [patcher.start() for patcher in self.patches]
        self.addCleanup(lambda: [patcher.stop() for patcher in reversed(self.patches)])

    def evaluate(self, report):
        return policy.evaluate(report, self.evidence, self.manifest, self.record, self.spec, self.output, Path('/baseline'))

    def test_clean_supported_series_pass_without_baseline(self):
        for series in ('3.23', '3.24'):
            report = fixtures.trivy_report()
            report['Metadata']['OS']['Name'] = series + '.2'
            report['Results'][0]['Packages'][0]['Version'] = series + '.2-r0'
            self.manifest['installed'][0]['version'] = series + '.2-r0'
            self.assertEqual(self.evaluate(report), 'PASS')
        self.mocks[0].assert_not_called()
        self.mocks[3].assert_not_called()

    def test_unchanged_complete_manifest_uses_signed_supply(self):
        report = fixtures.trivy_report(issues=[fixtures.vulnerability(), fixtures.vulnerability(VulnerabilityID='CVE-2026-99999')])
        self.assertEqual(self.evaluate(report), 'UPSTREAM_PENDING')
        self.mocks[3].assert_called_once_with('docker.io/linnea7171/xirang@sha256:' + 'd' * 64, '3.23', 'amd64', [('musl', '1.2.5-r20', '1.2.5-r21')])
        self.assertTrue(all(row['index_sha256'] == INDEX for row in self.evidence['findings']))
        self.assertNotIn('Description', json.dumps(self.evidence))

    def test_changed_manifest_or_selective_identity_rejected(self):
        report = fixtures.trivy_report(issues=[fixtures.vulnerability()])
        self.plan['roles'][ROLE][ARCH]['manifest'] = {**self.manifest, 'changed': True}
        with self.assertRaises(ValueError):
            self.evaluate(report)
        self.plan['roles'][ROLE][ARCH]['manifest'] = self.manifest
        self.selective['deltas'] = [{'name': 'musl'}]
        with self.assertRaises(ValueError):
            self.evaluate(report)
        self.mocks[3].assert_not_called()

    def test_critical_unknown_non_alpine_and_324_other_role_findings_block(self):
        cases = [fixtures.vulnerability(Severity='CRITICAL'), fixtures.vulnerability(Status='unknown'),
                 fixtures.vulnerability(DataSource={'ID': 'other'})]
        for issue in cases:
            with self.subTest(issue=issue):
                self.assertEqual(self.evaluate(fixtures.trivy_report(issues=[issue])), 'BLOCKED')
        report = fixtures.trivy_report()
        report['Results'].append({'Target': 'binary', 'Class': 'lang-pkgs', 'Type': 'gobinary',
                                  'Vulnerabilities': [fixtures.vulnerability()]})
        self.assertEqual(self.evaluate(report), 'BLOCKED')
        report = fixtures.trivy_report(issues=[fixtures.vulnerability()])
        report['Metadata']['OS']['Name'] = '3.24.2'
        report['Results'][0]['Packages'][0]['Version'] = '3.24.2-r0'
        self.manifest['installed'][0]['version'] = '3.24.2-r0'
        self.assertEqual(self.evaluate(report), 'BLOCKED')
        self.mocks[3].assert_not_called()

    def test_324_go_roles_use_retained_platform_digest(self):
        for role in ('cgo-builder', 'supercronic-builder'):
            for arch, digest in (('amd64', 'f'), ('arm64', '1')):
                with self.subTest(role=role, arch=arch):
                    report = fixtures.trivy_report(arch=arch, issues=[fixtures.vulnerability()])
                    report['Metadata']['OS']['Name'] = '3.24.2'
                    report['Results'][0]['Packages'][0]['Version'] = '3.24.2-r0'
                    self.manifest['installed'][0]['version'] = '3.24.2-r0'
                    self.evidence['role'] = role
                    self.evidence['arch'] = arch
                    self.plan['roles'][role] = {arch: self.plan['roles'][ROLE][ARCH]}
                    self.plan['lock']['profiles'][role] = {'platforms': {'linux/' + arch: self.plan['lock']['profiles'][ROLE]['platforms']['linux/amd64']}}
                    self.assertEqual(self.evaluate(report), 'UPSTREAM_PENDING')
                    self.mocks[3].assert_called_with('docker.io/linnea7171/xirang@sha256:' + digest * 64,
                                                     '3.24', arch, [('musl', '1.2.5-r20', '1.2.5-r21')])
                    self.assertEqual(self.evidence['findings'][0]['index_sha256'], INDEX)

    def test_324_requires_unchanged_manifest_and_pending_supply(self):
        report = fixtures.trivy_report(issues=[fixtures.vulnerability()])
        report['Metadata']['OS']['Name'] = '3.24.2'
        report['Results'][0]['Packages'][0]['Version'] = '3.24.2-r0'
        self.manifest['installed'][0]['version'] = '3.24.2-r0'
        self.evidence['role'] = 'cgo-builder'
        self.plan['roles']['cgo-builder'] = self.plan['roles'][ROLE]
        self.plan['lock']['profiles']['cgo-builder'] = self.plan['lock']['profiles'][ROLE]
        self.plan['roles']['cgo-builder'][ARCH]['manifest'] = {**self.manifest, 'changed': True}
        with self.assertRaises(ValueError):
            self.evaluate(report)
        self.mocks[3].assert_not_called()
        self.plan['roles']['cgo-builder'][ARCH]['manifest'] = self.manifest
        for status in ('FIX_AVAILABLE', 'UNKNOWN'):
            self.mocks[3].return_value = [{'status': status, 'available': '1.2.5-r21' if status == 'FIX_AVAILABLE' else '', 'index_sha256': INDEX}]
            self.assertEqual(self.evaluate(report), 'BLOCKED')

    def test_324_other_roles_block_without_supply_lookup(self):
        report = fixtures.trivy_report(issues=[fixtures.vulnerability()])
        report['Metadata']['OS']['Name'] = '3.24.2'
        report['Results'][0]['Packages'][0]['Version'] = '3.24.2-r0'
        self.manifest['installed'][0]['version'] = '3.24.2-r0'
        for role in ('core-runtime', 'worker-runtime', 'clamav-builder'):
            with self.subTest(role=role):
                self.evidence['role'] = role
                self.assertEqual(self.evaluate(report), 'BLOCKED')
        self.mocks[3].assert_not_called()

    def test_324_rejects_wrong_go_base_source(self):
        report = fixtures.trivy_report(issues=[fixtures.vulnerability()])
        report['Metadata']['OS']['Name'] = '3.24.2'
        report['Results'][0]['Packages'][0]['Version'] = '3.24.2-r0'
        self.manifest['installed'][0]['version'] = '3.24.2-r0'
        self.evidence['role'] = 'cgo-builder'
        self.plan['roles']['cgo-builder'] = self.plan['roles'][ROLE]
        self.plan['lock']['profiles']['cgo-builder'] = self.plan['lock']['profiles'][ROLE]
        for source in ('alpine:3.24@sha256:' + 'e' * 64,
                       'golang:1.27.5-alpine3.23@sha256:' + 'e' * 64,
                       'golang:1.27.5-alpine3.240@sha256:' + 'e' * 64,
                       'golang:1.27.5-alpine3.24@sha256:' + 'x' * 64):
            with self.subTest(source=source):
                self.plan['lock']['bases']['go']['source'] = source
                with self.assertRaises(ValueError):
                    self.evaluate(report)
        self.mocks[3].assert_not_called()

    def test_signed_supply_requires_every_high_to_be_pending(self):
        report = fixtures.trivy_report(issues=[fixtures.vulnerability()])
        for status in ('FIX_AVAILABLE', 'UNKNOWN'):
            self.mocks[3].return_value = [{'status': status, 'available': '1.2.5-r21' if status == 'FIX_AVAILABLE' else '', 'index_sha256': INDEX}]
            self.assertEqual(self.evaluate(report), 'BLOCKED')
        self.mocks[3].return_value = []
        with self.assertRaises(ValueError):
            self.evaluate(report)

    def test_mixed_high_findings_must_all_be_pending(self):
        report = fixtures.trivy_report(issues=[fixtures.vulnerability(),
            fixtures.vulnerability(name='busybox', installed='1.37.0-r0', fixed='1.37.0-r1')])
        self.mocks[3].return_value = [
            {'status': 'UPSTREAM_PENDING', 'available': '1.2.5-r20', 'index_sha256': INDEX},
            {'status': 'FIX_AVAILABLE', 'available': '1.37.0-r1', 'index_sha256': INDEX},
        ]
        self.assertEqual(self.evaluate(report), 'BLOCKED')
        self.assertEqual([row['status'] for row in self.evidence['findings']],
                         ['UPSTREAM_PENDING', 'FIX_AVAILABLE'])

    def test_untrusted_baseline_alpine_source_is_rejected(self):
        self.plan['lock']['bases']['alpine']['source'] = 'alpine:3.24@sha256:' + 'c' * 64
        with self.assertRaises(ValueError):
            self.evaluate(fixtures.trivy_report(issues=[fixtures.vulnerability()]))
        self.mocks[3].assert_not_called()

    def test_inventory_mismatch_unsupported_release_and_bad_report_rejected(self):
        report = fixtures.trivy_report()
        report['Results'][0]['Packages'][1]['Version'] = 'changed'
        with self.assertRaises(ValueError):
            self.evaluate(report)
        report = fixtures.trivy_report()
        report['Metadata']['OS']['Name'] = '3.25.0'
        with self.assertRaises(ValueError):
            self.evaluate(report)
        report = fixtures.trivy_report()
        report['Metadata']['ImageID'] = 'sha256:' + '0' * 64
        with self.assertRaises(ValueError):
            self.evaluate(report)


class CommandTests(unittest.TestCase):
    def test_all_five_evidence_written_when_report_missing_and_no_secrets_leak(self):
        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp)
            reports = root / 'reports'
            reports.mkdir()
            output = root / 'capture'
            output.mkdir()
            summary = root / 'summary'
            report = fixtures.trivy_report()
            report['secret'] = 'PRIVATE_SCANNER_CONTENT'
            raw = json.dumps(report).encode()
            for role in policy.inputs.ROLES[:-1]:
                (reports / (role + '.json')).write_bytes(raw)
            fake_manifest = manifest()
            fake_profile = {'manifest_sha256': policy.inputs.sha(policy.inputs.canonical(fake_manifest))}
            fake_record = {'profiles': {r: fake_profile for r in policy.inputs.ROLES},
                           'bases': {v: {'digest': 'base'} for v in policy.inputs.BASES.values()}}
            fake_manifest.update(roots=['package=1'], base_source_digest='base')
            fake_profile['manifest_sha256'] = policy.inputs.sha(policy.inputs.canonical(fake_manifest))
            spec = {'profiles': {r: {} for r in policy.inputs.ROLES}}
            def read_json(path):
                return fake_record if path.name == 'platform.json' else fake_manifest
            env = {'GITHUB_RUN_ID': '123', 'GITHUB_RUN_ATTEMPT': '2', 'GITHUB_STEP_SUMMARY': str(summary)}
            args = ['input-security.py', '--arch', ARCH, '--output', str(output), '--reports', str(reports)]
            with mock.patch.object(sys, 'argv', args), mock.patch.dict(os.environ, env), \
                 mock.patch.object(policy.inputs, 'load_spec', return_value=spec), \
                 mock.patch.object(policy.inputs, 'read_json', side_effect=read_json), \
                 mock.patch.object(policy.inputs, 'require_platform'), \
                 mock.patch.object(policy.inputs, 'validate_manifest', side_effect=lambda x, *_: x), \
                 mock.patch.object(policy.inputs, 'effective_roots', return_value=['package=1']), \
                 mock.patch.object(policy.inputs, 'verify_snapshot', return_value=fake_manifest), \
                 mock.patch.object(policy, 'inspect_image', return_value=IMAGE), \
                 mock.patch('sys.stdout', new_callable=io.StringIO) as stdout, \
                 mock.patch('sys.stderr', new_callable=io.StringIO) as stderr:
                self.assertEqual(policy.main(), 1)
            evidence = [json.loads((output / 'security' / (role + '.json')).read_text()) for role in policy.inputs.ROLES]
            self.assertEqual([item['decision'] for item in evidence], ['PASS'] * 4 + ['BLOCKED'])
            self.assertTrue(all(item['run_id'] == '123' and item['attempt'] == '2' for item in evidence))
            self.assertEqual(evidence[0]['report_sha256'], hashlib.sha256(raw).hexdigest())
            self.assertEqual(set(evidence[0]), {'arch', 'role', 'manifest_sha256', 'image_id', 'report_sha256', 'decision', 'findings', 'run_id', 'attempt'})
            self.assertNotIn('PRIVATE_SCANNER_CONTENT', json.dumps(evidence) + summary.read_text() + stdout.getvalue() + stderr.getvalue())

    def test_image_inspect_validates_real_docker_result(self):
        completed = mock.Mock(stdout=json.dumps([{'Id': IMAGE, 'Os': 'linux', 'Architecture': ARCH}]))
        with mock.patch.object(policy.subprocess, 'run', return_value=completed) as run:
            self.assertEqual(policy.inspect_image(ROLE, ARCH), IMAGE)
            self.assertEqual(run.call_args.args[0], ['docker', 'image', 'inspect', 'xirang-build-inputs:worker-runtime-amd64'])
            completed.stdout = json.dumps([{'Id': IMAGE, 'Os': 'linux', 'Architecture': 'arm64'}])
            with self.assertRaises(ValueError):
                policy.inspect_image(ROLE, ARCH)

    def test_baseline_identity_is_bound_to_validated_plan(self):
        with mock.patch.object(policy.inputs, 'refresh_plan', return_value=plan()) as refresh, \
             mock.patch.object(policy.inputs, 'selective_identity', return_value={'baseline_lock_sha256': 'identity', 'updates': {}}):
            self.assertEqual(policy.baseline_plan({}, Path('/baseline'), {'selective': {'baseline_lock_sha256': 'identity', 'updates': {}}}), plan())
            self.assertEqual(refresh.call_args.args[1], Path('/baseline'))
            with self.assertRaises(ValueError):
                policy.baseline_plan({}, Path('/baseline'), {'selective': {'baseline_lock_sha256': 'wrong', 'updates': {}}})


if __name__ == '__main__':
    unittest.main()
