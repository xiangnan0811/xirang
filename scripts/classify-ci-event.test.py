#!/usr/bin/env python3
"""Behavioral regressions for candidate evidence and the classifier CLI."""
import base64
import copy
import hashlib
import importlib.util
import io
import json
import os
import re
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest
import urllib.error
import zipfile
from unittest import mock

sys.dont_write_bytecode = True
ROOT = Path(__file__).resolve().parents[1]
SPEC = importlib.util.spec_from_file_location('ci_event', ROOT / 'scripts/classify-ci-event.py')
ci = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(ci)
A, B, C, D, E, F = (c * 40 for c in 'abcdef')
REPOSITORY = {'id': 10, 'full_name': 'owner/project'}
PREFIX = '/repos/owner/project'


def zip_record(record):
    data = io.BytesIO()
    with zipfile.ZipFile(data, 'w') as archive:
        archive.writestr('record.json', json.dumps(record))
    return data.getvalue()


def payload(merged=False):
    pr = {'number': 7, 'state': 'closed' if merged else 'open', 'merged': merged,
          'mergeable': None if merged else True, 'merge_commit_sha': C,
          'head': {'repo': REPOSITORY, 'ref': 'feature', 'sha': B},
          'base': {'repo': REPOSITORY, 'ref': 'main', 'sha': A}}
    return {'action': 'edited', 'number': 7, 'repository': REPOSITORY,
            'changes': {'title': {'from': 'ci: before'}}, 'pull_request': pr}


def context(merged=False):
    return {'repository': 'owner/project', 'repository_id': 10, 'event_name': 'pull_request',
            'event_ref': 'refs/heads/main' if merged else 'refs/pull/7/merge',
            'event_sha': D if merged else C, 'workflow_sha': F, 'run_id': 400, 'run_attempt': 1,
            'checkout_sha': D if merged else C, 'checkout_tree': E,
            'checkout_parents': [A, B]}


def source_record(merged=False, run_id=200):
    ctx = context(merged)
    return {'schema_version': 1, 'repository': 'owner/project', 'repository_id': 10,
            'workflow_path': ci.WORKFLOW, 'workflow_sha': F, 'run_id': run_id, 'run_attempt': 1,
            'event_name': 'push' if merged else 'pull_request', 'action': None if merged else 'opened',
            'event_ref': 'refs/heads/main' if merged else 'refs/pull/7/merge',
            'event_sha': C, 'checkout_sha': C, 'checkout_tree': E,
            'change_keys': None, 'pull_request': None if merged else ci.event_snapshot(payload(), ctx),
            'mode': 'source', 'reason': 'source-event', 'source_run': None}


def run_record(merged=False, run_id=200):
    return {'id': run_id, 'run_attempt': 1, 'path': ci.WORKFLOW, 'repository': REPOSITORY,
            'head_repository': REPOSITORY, 'head_sha': C if merged else B,
            'head_branch': 'main' if merged else 'feature', 'event': 'push' if merged else 'pull_request',
            'run_started_at': '2026-01-01T00:00:00Z',
            'pull_requests': [] if merged else [{'number': 7}], 'status': 'completed', 'conclusion': 'success'}


class FakeAPI:
    def __init__(self, merged=False):
        self.merged = merged
        self.event = payload(merged)
        self.ctx = context(merged)
        self.pr = copy.deepcopy(self.event['pull_request'])
        if merged:
            self.pr['base']['sha'] = D  # main advanced after the merge
        self.run = run_record(merged)
        self.record = source_record(merged)
        self.runs = [self.run]
        self.records = {200: self.record}
        self.run_objects = {200: self.run}
        self.artifacts = {200: 1200}
        self.expired = False
        self.fail = None
        self.changed_pr = None
        self.pr_reads = 0
        self.changed_ref = False
        self.ref_reads = 0
        self.zip_override = None
        self.producer_status = 'completed'
        self.producer_conclusion = 'success'
        self.attempt_change = False
        self.run_reads = {}

    def get_json(self, path):
        if self.fail:
            raise self.fail
        if path == PREFIX + '/pulls/7':
            self.pr_reads += 1
            return copy.deepcopy(self.changed_pr if self.pr_reads > 1 and self.changed_pr else self.pr)
        if path == PREFIX + '/git/ref/pull/7/merge':
            self.ref_reads += 1
            return {'ref': 'refs/pull/7/merge', 'object': {'type': 'commit',
                    'sha': D if self.changed_ref and self.ref_reads > 1 else C}}
        if path == PREFIX + '/git/commits/' + C:
            return {'sha': C, 'tree': {'sha': E}, 'parents': [{'sha': A}, {'sha': B}]}
        if '/actions/workflows/ci.yml/runs?' in path:
            return {'total_count': len(self.runs), 'workflow_runs': copy.deepcopy(self.runs)}
        if '/artifacts?' in path:
            run_id = int(path.split('/runs/')[1].split('/')[0])
            run = self.run_objects[run_id]
            artifact = {'id': self.artifacts[run_id], 'name': 'ci-event-%d-%d' % (run_id, run['run_attempt']),
                        'expired': self.expired, 'created_at': '2026-01-01T00:00:01Z',
                        'workflow_run': {'id': run_id, 'repository_id': 10, 'head_repository_id': 10,
                                         'head_sha': run['head_sha'], 'head_branch': run['head_branch']}}
            return {'total_count': 1, 'artifacts': [artifact]}
        if '/jobs?' in path:
            run_id = int(path.split('/runs/')[1].split('/')[0])
            run = self.run_objects[run_id]
            job = {'id': 500 + run_id, 'run_id': run_id, 'run_attempt': run['run_attempt'],
                   'head_sha': run['head_sha'], 'name': 'CI Event Classification', 'status': self.producer_status,
                   'conclusion': self.producer_conclusion, 'started_at': '2026-01-01T00:00:00Z',
                   'completed_at': '2026-01-01T00:00:02Z' if self.producer_status == 'completed' else None,
                   'steps': [{'name': 'Checkout', 'status': 'completed', 'conclusion': 'success'},
                             {'name': 'Classify CI event', 'status': 'completed', 'conclusion': 'success'},
                             {'name': 'Upload CI event record', 'status': 'completed', 'conclusion': 'success',
                              'completed_at': '2026-01-01T00:00:02Z'}]}
            return {'total_count': 1, 'jobs': [job]}
        if '/actions/runs/' in path:
            run_id = int(path.rsplit('/', 1)[1])
            self.run_reads[run_id] = self.run_reads.get(run_id, 0) + 1
            run = copy.deepcopy(self.run_objects[run_id])
            if self.attempt_change and self.run_reads[run_id] > 1:
                run['run_attempt'] = 2
            return run
        raise AssertionError('unexpected path ' + path)

    def get_artifact(self, artifact_id):
        if self.zip_override is not None:
            return self.zip_override
        run_id = next(k for k, v in self.artifacts.items() if v == artifact_id)
        return zip_record(self.records[run_id])

    def classify(self):
        return ci.classify_event(self.event, self.ctx, self)

    def add_metadata(self):
        run = run_record(run_id=300)
        record = copy.deepcopy(self.record)
        record.update(run_id=300, action='edited', mode='metadata', reason='unchanged-open-candidate',
                      change_keys=['title'], source_run={'run_id': 200, 'run_attempt': 1, 'artifact_id': 1200})
        self.runs.insert(0, run)
        self.run_objects[300] = run
        self.records[300] = record
        self.artifacts[300] = 1300

class VerifyAPI(FakeAPI):
    def __init__(self, merged=False, name=ci.SOURCE_CHECKS[0]):
        super().__init__(merged)
        self.run['check_suite_id'] = 900
        self.job = {'id': 501, 'run_id': 200, 'run_attempt': 1, 'name': name,
                    'head_sha': self.run['head_sha'], 'status': 'completed', 'conclusion': 'success',
                    'started_at': '2026-01-01T00:00:00Z', 'completed_at': '2026-01-01T00:10:00Z',
                    'check_run_url': 'https://api.github.com/repos/owner/project/check-runs/601'}
        self.workflow = (ROOT / ci.WORKFLOW).read_bytes()
        self.extra_jobs = self.source_jobs()
        self.check = {'id': 601, 'name': name, 'head_sha': self.run['head_sha'],
                      'app': {'id': 15368}, 'check_suite': {'id': 900},
                      'status': 'completed', 'conclusion': 'success'}
        self.registered = True
        self.duplicate = False
        self.truncated = False
        self.calls = []

    def source_jobs(self):
        jobs = []
        for key, (names, steps, _) in ci.ci_attempt._workflow(self.workflow).items():
            for name in names:
                if name == 'CI Event Classification':
                    continue
                job = {'id': 1000 + len(jobs), 'run_id': 200, 'run_attempt': 1, 'head_sha': self.run['head_sha'],
                       'name': name, 'status': 'completed', 'conclusion': 'success',
                       'started_at': '2026-01-01T00:00:00Z', 'completed_at': '2026-01-01T00:10:00Z',
                        'steps': [{'name': step, 'status': 'completed', 'conclusion': 'success'} for step in steps]}
                skipped = {'Checkout metadata verifier', 'Verify source check',
                           'Reject cancelled backend gate', 'Reject cancelled CI gate'}
                if key in ('postgres-shard-2', 'postgres-shard-3'):
                    skipped.update(('Test required PostgreSQL runner protocol',
                                    'Run PostgreSQL backup and restore round-trip'))
                if key == 'asset-worker' and name.endswith('(arm64)'):
                    skipped.update(('Build local Core image for Worker profile smoke',
                                    'Run complete Worker Compose profile smoke',
                                    'Upload Worker profile signing evidence'))
                if key in ('docker-build', 'asset-worker'):
                    skipped.add('Report upstream pending')
                for step in job['steps']:
                    if step['name'] in skipped:
                        step['conclusion'] = 'skipped'
                if key == 'pr-title' and self.merged:
                    job['conclusion'] = 'skipped'
                if name == self.job['name']:
                    self.job['steps'] = job['steps']
                else:
                    jobs.append(job)
        return jobs

    def get_json(self, path):
        self.calls.append(path)
        if path == PREFIX + '/contents/' + ci.WORKFLOW + '?ref=' + self.record['workflow_sha']:
            blob = hashlib.sha1(b'blob ' + str(len(self.workflow)).encode() + b'\0' + self.workflow).hexdigest()
            return {'encoding': 'base64', 'content': base64.b64encode(self.workflow).decode(), 'sha': blob}
        if path == PREFIX + '/actions/jobs/501':
            return copy.deepcopy(self.job)
        if path == PREFIX + '/check-runs/601':
            return copy.deepcopy(self.check)
        result = super().get_json(path)
        if '/runs/200/attempts/1/jobs?' in path:
            result['jobs'].extend(copy.deepcopy(self.extra_jobs))
            if self.registered:
                result['jobs'].append(copy.deepcopy(self.job))
            if self.duplicate:
                result['jobs'].append(copy.deepcopy(self.job))
            result['total_count'] = len(result['jobs']) + int(self.truncated)
        return result

    def metadata(self):
        return ci.event_record(self.event, self.ctx, self.classify())


class Clock:
    def __init__(self, callback=None):
        self.now = 0
        self.sleeps = []
        self.callback = callback

    def monotonic(self):
        return self.now

    def sleep(self, duration):
        self.sleeps.append(duration)
        self.now += duration
        if self.callback:
            self.callback()


class SourceVerificationTest(unittest.TestCase):
    def verify(self, api, record=None, clock=None, timeout=180):
        clock = clock or Clock()
        return ci.verify_source_check(api.event, api.ctx, record or api.metadata(), api.job['name'], api,
                                      timeout_seconds=timeout, poll_seconds=60,
                                      monotonic=clock.monotonic, sleep=clock.sleep)

    def test_success_for_each_name_and_merged_advanced_main(self):
        for merged in (False, True):
            for name in ci.SOURCE_CHECKS:
                with self.subTest(merged=merged, name=name):
                    api = VerifyAPI(merged, name)
                    result = self.verify(api)
                    self.assertEqual(result, {'source_run_id': 200, 'source_run_attempt': 1,
                                              'source_artifact_id': 1200, 'source_job_id': 501,
                                              'source_check_id': 601, 'source_job_name': name,
                                              'source_conclusion': 'success'})
                    self.assertTrue(all(path.startswith(PREFIX + '/') for path in api.calls))

    def test_title_and_body_edits_verify_each_successful_source_check(self):
        for changes in ({'title': {'from': 'before'}}, {'body': {'from': None}},
                        {'title': {'from': 'before'}, 'body': {'from': 'old'}}):
            for name in ci.SOURCE_CHECKS:
                with self.subTest(changes=changes, name=name):
                    api = VerifyAPI(name=name)
                    api.event['changes'] = changes
                    result = self.verify(api)
                    self.assertEqual(result['source_run_id'], 200)
                    self.assertEqual(result['source_run_attempt'], 1)
                    self.assertEqual(result['source_job_name'], name)
                    self.assertEqual(result['source_conclusion'], 'success')

    def test_failed_conclusions_rejected(self):
        for target in ('run', 'job', 'check'):
            for conclusion in ('failure', 'cancelled', 'timed_out', 'skipped', 'neutral'):
                with self.subTest(target=target, conclusion=conclusion):
                    api = VerifyAPI()
                    record = api.metadata()
                    getattr(api, target)['conclusion'] = conclusion
                    with self.assertRaises(ci.EvidenceError):
                        self.verify(api, record)

    def test_wait_for_whole_run_and_delayed_registration(self):
        api = VerifyAPI()
        api.run.update(status='in_progress', conclusion=None)
        api.registered = False
        record = api.metadata()
        def advance():
            if not api.registered:
                api.registered = True
            else:
                api.run.update(status='completed', conclusion='success')
        clock = Clock(advance)
        self.verify(api, record, clock)
        self.assertEqual(clock.sleeps, [60, 60])

    def test_backend_aggregate_not_yet_registered_then_failed_or_changed(self):
        for target in ('run-failure', 'run-cancelled', 'job-failure', 'job-cancelled', 'attempt'):
            with self.subTest(target=target):
                api = VerifyAPI(name='Backend Test & Build')
                api.run.update(status='in_progress', conclusion=None)
                api.registered = False
                record = api.metadata()

                def advance():
                    if target.startswith('run-'):
                        api.run.update(status='completed', conclusion=target.removeprefix('run-'))
                    elif target.startswith('job-'):
                        api.registered = True
                        api.job.update(status='completed', conclusion=target.removeprefix('job-'))
                    else:
                        api.run['run_attempt'] = 2

                clock = Clock(advance)
                with self.assertRaises(ci.EvidenceError):
                    self.verify(api, record, clock)
                self.assertEqual(clock.sleeps, [60])

    def test_successful_job_waits_for_run_with_two_requests(self):
        api = VerifyAPI()
        api.run.update(status='in_progress', conclusion=None)
        record = api.metadata()
        checkpoints = []
        pending_calls = []
        def advance():
            if not checkpoints:
                checkpoints.append(len(api.calls))
            else:
                pending_calls.extend(api.calls[checkpoints[0]:])
                api.run.update(status='completed', conclusion='success')
        clock = Clock(advance)
        self.verify(api, record, clock)
        self.assertEqual(clock.sleeps, [60, 60])
        self.assertEqual(pending_calls, [PREFIX + '/actions/runs/200', PREFIX + '/actions/jobs/501'])

    def test_pending_then_cancellation_and_timeout(self):
        api = VerifyAPI()
        api.run.update(status='in_progress', conclusion=None)
        api.job.update(status='in_progress', conclusion=None)
        api.check.update(status='in_progress', conclusion=None)
        record = api.metadata()
        clock = Clock(lambda: api.job.update(status='completed', conclusion='cancelled'))
        with self.assertRaises(ci.EvidenceError):
            self.verify(api, record, clock)
        self.assertEqual(clock.sleeps, [60])
        api = VerifyAPI()
        api.run.update(status='in_progress', conclusion=None)
        record = api.metadata()
        clock = Clock()
        with self.assertRaises(ci.EvidenceError):
            self.verify(api, record, clock, timeout=100)
        self.assertEqual(clock.sleeps, [60, 40])

    def test_check_propagation_waits_then_succeeds(self):
        api = VerifyAPI()
        api.check.update(status='queued', conclusion=None)
        record = api.metadata()
        clock = Clock(lambda: api.check.update(status='completed', conclusion='success'))
        self.verify(api, record, clock)
        self.assertEqual(clock.sleeps, [60])

    def test_successful_run_requires_complete_authenticated_attempt(self):
        api = VerifyAPI()
        record = api.metadata()
        copied = copy.deepcopy(api.extra_jobs[0])
        copied['run_attempt'] = 2
        api.extra_jobs[0] = copied
        with self.assertRaises(ci.EvidenceError):
            self.verify(api, record)

        api = VerifyAPI()
        record = api.metadata()
        gate = next(job for job in api.extra_jobs if job['name'] == ci.ci_attempt.GATE)
        api.extra_jobs.remove(gate)
        with self.assertRaises(ci.EvidenceError):
            self.verify(api, record)

    def test_legacy_source_without_gate_still_verifies(self):
        api = VerifyAPI()
        api.workflow = re.sub(rb'(?ms)^  ci-complete:\s*\n.*?(?=^  [A-Za-z0-9_-]+:\s*\n|\Z)', b'', api.workflow)
        self.assertFalse(ci.ci_attempt.has_gate(api.workflow))
        api.extra_jobs = [job for job in api.extra_jobs if job['name'] != ci.ci_attempt.GATE]
        result = self.verify(api)
        self.assertEqual(result['source_conclusion'], 'success')

    def test_workflow_content_is_pinned_and_blob_checked(self):
        api = VerifyAPI()
        record = api.metadata()
        original = api.get_json
        def corrupt(path):
            result = original(path)
            if '/contents/' in path:
                result['sha'] = '0' * 40
            return result
        api.get_json = corrupt
        with self.assertRaises(ci.EvidenceError):
            self.verify(api, record)
        self.assertIn(PREFIX + '/contents/' + ci.WORKFLOW + '?ref=' + api.record['workflow_sha'], api.calls)

    def test_artifact_producer_identity_and_upload_are_bound(self):
        mutations = [lambda job: job.update(run_id=201), lambda job: job.update(run_attempt=2),
                     lambda job: job.update(head_sha=D), lambda job: job.update(id=0),
                     lambda job: job['steps'][-1].update(conclusion='failure'),
                     lambda job: job['steps'][-1].update(completed_at='2025-12-31T23:59:59Z')]
        for mutate in mutations:
            api = VerifyAPI()
            record = api.metadata()
            original = api.get_json
            def altered(path):
                result = original(path)
                if '/jobs?' in path:
                    mutate(result['jobs'][0])
                return result
            api.get_json = altered
            with self.subTest(mutation=mutate), self.assertRaises(ci.EvidenceError):
                self.verify(api, record)

    def test_final_job_and_attempt_drift_rejected(self):
        for drift in ('job', 'attempt', 'artifact'):
            api = VerifyAPI()
            record = api.metadata()
            original = api.get_json
            seen = []
            def changed(path):
                result = original(path)
                if path == PREFIX + '/check-runs/601':
                    seen.append(path)
                    if len(seen) == 1:
                        if drift == 'job':
                            api.job['id'] = 777
                        elif drift == 'attempt':
                            api.run['run_attempt'] = 2
                        else:
                            api.artifacts[200] = 7777
                return result
            api.get_json = changed
            with self.subTest(drift=drift), self.assertRaises(ci.EvidenceError):
                self.verify(api, record)

    def test_identity_and_listing_fail_closed(self):
        mutations = [lambda a: a.job.update(id=0), lambda a: a.job.update(run_id=999),
                     lambda a: a.job.update(run_attempt=2), lambda a: a.job.update(head_sha=D),
                     lambda a: a.job.update(check_run_url='https://evil.example/check-runs/601'),
                     lambda a: a.check.update(id=602), lambda a: a.check.update(name='wrong'),
                     lambda a: a.check.update(head_sha=D), lambda a: a.check.update(app={'id': 1}),
                     lambda a: a.check.update(check_suite={'id': 901}),
                     lambda a: setattr(a, 'duplicate', True), lambda a: setattr(a, 'truncated', True),
                     lambda a: setattr(a, 'registered', False), lambda a: a.run.update(check_suite_id=0),
                     lambda a: a.job.update(status='mystery'), lambda a: a.check.update(status='queued', conclusion='success')]
        for mutate in mutations:
            api = VerifyAPI()
            record = api.metadata()
            mutate(api)
            with self.subTest(mutation=mutate), self.assertRaises(ci.EvidenceError):
                self.verify(api, record)

    def test_source_and_candidate_drift_rejected(self):
        mutations = [lambda a: setattr(a, 'expired', True), lambda a: setattr(a, 'attempt_change', True),
                     lambda a: setattr(a, 'zip_override', b'bad'), lambda a: a.pr['head'].update(sha=D),
                     lambda a: setattr(a, 'producer_status', 'queued'),
                     lambda a: setattr(a, 'fail', TimeoutError('secret token'))]
        for mutate in mutations:
            api = VerifyAPI()
            record = api.metadata()
            mutate(api)
            with self.subTest(mutation=mutate), self.assertRaises(ci.EvidenceError):
                self.verify(api, record)

    def test_final_revalidation_detects_drift(self):
        api = VerifyAPI()
        record = api.metadata()
        original = api.get_json
        reads = []
        def changed(path):
            result = original(path)
            if path == PREFIX + '/check-runs/601':
                reads.append(path)
                if len(reads) == 1:
                    api.pr['head']['sha'] = D
            return result
        api.get_json = changed
        with self.assertRaises(ci.EvidenceError):
            self.verify(api, record)

    def test_invalid_deadlines_and_record(self):
        api = VerifyAPI()
        record = api.metadata()
        for timeout, poll in ((0, 1), (1, 0), (-1, 1)):
            with self.assertRaises(ci.EvidenceError):
                ci.verify_source_check(api.event, api.ctx, record, api.job['name'], api,
                                       timeout_seconds=timeout, poll_seconds=poll)
        record['change_keys'] = ['body']
        with self.assertRaises(ci.EvidenceError):
            self.verify(api, record)



class ClassificationTest(unittest.TestCase):
    def test_open_metadata_changes(self):
        for changes in ({'title': {'from': 'before'}}, {'body': {'from': None}},
                        {'title': {'from': ''}, 'body': {'from': 'old'}}):
            with self.subTest(changes=changes):
                api = FakeAPI()
                api.event['changes'] = changes
                self.assertEqual(api.classify(), {'mode': 'metadata', 'reason': 'unchanged-open-candidate',
                                                 'source_run': {'run_id': 200, 'run_attempt': 1, 'artifact_id': 1200}})

    def test_merged_metadata_with_main_advanced(self):
        api = FakeAPI(merged=True)
        self.assertEqual(api.classify()['reason'], 'unchanged-merged-source')

    def test_full_events_never_use_api(self):
        for name, action in [('push', None), ('pull_request', 'opened'), ('pull_request', 'synchronize'),
                             ('pull_request', 'reopened'), ('other', 'edited')]:
            api = FakeAPI()
            api.ctx['event_name'] = name
            api.event['action'] = action
            api.fail = AssertionError('API called for full event')
            self.assertEqual(api.classify()['reason'], 'source-event')

    def test_unknown_changes(self):
        for changes in (None, {}, [], {'base': {'from': 'main'}}, {'title': {'from': 'x'}, 'base': {'from': 'x'}},
                        {'title': {}}, {'title': {'from': None}}, {'body': {'from': 1}},
                        {'body': {'from': '', 'extra': 1}}):
            api = FakeAPI()
            api.event['changes'] = changes
            self.assertEqual(api.classify()['reason'], 'unknown-changes')

    def test_stale_base_only_repairs_source_record(self):
        api = FakeAPI()
        api.event['pull_request']['base']['sha'] = D
        result = api.classify()
        self.assertEqual(result['mode'], 'source')
        record = ci.event_record(api.event, api.ctx, result)
        self.assertEqual(record, source_record(run_id=400) | {'action': 'edited', 'change_keys': ['title'],
                                                              'reason': 'evidence-unavailable'})
        metadata = {'mode': 'metadata', 'reason': 'unchanged-open-candidate',
                    'source_run': {'run_id': 200, 'run_attempt': 1, 'artifact_id': 1200}}
        self.assertIsNone(ci.event_record(api.event, api.ctx, metadata)['pull_request'])

    def test_stale_base_rejects_unbound_checkout(self):
        mutations = {
            'wrong ref': lambda event, ctx: ctx.__setitem__('event_ref', 'refs/pull/8/merge'),
            'wrong head': lambda event, ctx: event['pull_request']['head'].__setitem__('sha', C),
            'wrong head repository': lambda event, ctx: event['pull_request']['head'].__setitem__('repo', {'id': 11, 'full_name': 'other/project'}),
            'wrong base repository': lambda event, ctx: event['pull_request']['base'].__setitem__('repo', {'id': 11, 'full_name': 'other/project'}),
            'wrong event repository': lambda event, ctx: event.__setitem__('repository', {'id': 11, 'full_name': 'other/project'}),
            'closed': lambda event, ctx: event['pull_request'].__setitem__('state', 'closed'),
            'missing parent': lambda event, ctx: ctx.__setitem__('checkout_parents', [A]),
            'extra parent': lambda event, ctx: ctx.__setitem__('checkout_parents', [A, B, C]),
            'invalid parent': lambda event, ctx: ctx.__setitem__('checkout_parents', ['invalid', B]),
            'duplicate parents': lambda event, ctx: ctx.__setitem__('checkout_parents', [B, B]),
        }
        for name, mutate in mutations.items():
            with self.subTest(name=name):
                event, ctx = copy.deepcopy(payload()), context()
                event['pull_request']['base']['sha'] = D
                mutate(event, ctx)
                result = {'mode': 'source', 'reason': 'source-event', 'source_run': None}
                self.assertIsNone(ci.event_record(event, ctx, result)['pull_request'])
        event, ctx = copy.deepcopy(payload()), context()
        event['pull_request']['base']['sha'] = D
        event['pull_request']['merged'] = True
        self.assertIsNone(ci.source_event_snapshot(event, ctx))
        event, ctx = copy.deepcopy(payload()), context()
        event['pull_request']['base']['sha'] = D
        ctx['event_sha'] = D
        self.assertIsNone(ci.source_event_snapshot(event, ctx))
        with self.assertRaises(ci.EvidenceError):
            ci.event_record(event, ctx, {'mode': 'source', 'reason': 'source-event', 'source_run': None})

    def test_exact_and_merged_snapshots_are_unchanged(self):
        result = {'mode': 'source', 'reason': 'source-event', 'source_run': None}
        for merged in (False, True):
            event, ctx = payload(merged), context(merged)
            self.assertEqual(ci.event_record(event, ctx, result)['pull_request'], ci.event_snapshot(event, ctx))

    def test_candidate_differences_and_races_fail_closed(self):
        cases = [lambda a: a.pr['head'].__setitem__('sha', D),
                 lambda a: a.pr['base'].__setitem__('sha', D),
                 lambda a: a.pr['base'].__setitem__('ref', 'other'),
                 lambda a: a.pr['head']['repo'].__setitem__('id', 11),
                 lambda a: a.pr.__setitem__('merge_commit_sha', D),
                 lambda a: a.ctx.__setitem__('checkout_tree', D),
                 lambda a: a.ctx.__setitem__('event_sha', D),
                 lambda a: setattr(a, 'changed_ref', True),
                 lambda a: setattr(a, 'changed_pr', dict(a.pr, mergeable=False))]
        for change in cases:
            api = FakeAPI()
            change(api)
            self.assertEqual(api.classify()['mode'], 'source')

    def test_merged_identity_and_snapshot_races_fail_closed(self):
        mutations = [lambda a: a.pr.__setitem__('merge_commit_sha', D),
                     lambda a: a.pr.__setitem__('merged', False),
                     lambda a: a.pr['head'].__setitem__('sha', D),
                     lambda a: a.pr['base'].__setitem__('ref', 'other'),
                     lambda a: a.record.__setitem__('checkout_tree', D),
                     lambda a: a.record.__setitem__('event_sha', D),
                     lambda a: setattr(a, 'changed_pr', dict(a.pr, state='open'))]
        for mutate in mutations:
            api = FakeAPI(merged=True)
            mutate(api)
            self.assertEqual(api.classify()['mode'], 'source')

    def test_newer_ambiguous_or_unrelated_runs(self):
        api = FakeAPI()
        newer = run_record(run_id=300)
        newer['pull_requests'] = []
        api.runs.insert(0, newer)
        self.assertEqual(api.classify()['mode'], 'source')
        api = FakeAPI()
        newer = run_record(run_id=300)
        newer['pull_requests'] = [{'number': 8}]
        api.runs.insert(0, newer)
        self.assertEqual(api.classify()['mode'], 'metadata')

    def test_wrong_source_run_origin_does_not_authorize_metadata(self):
        for merged in (False, True):
            mutations = {
                'repository': ('repository', {'id': 11, 'full_name': 'other/project'}),
                'head repository': ('head_repository', {'id': 11, 'full_name': 'other/project'}),
                'workflow': ('path', '.github/workflows/other.yml'),
                'event': ('event', 'pull_request' if merged else 'push'),
                'branch': ('head_branch', 'other'),
            }
            for name, (field, value) in mutations.items():
                with self.subTest(merged=merged, origin=name):
                    api = FakeAPI(merged=merged)
                    api.run[field] = value
                    self.assertEqual(api.classify()['mode'], 'source')

    def test_json_and_archive_limits(self):
        with self.assertRaises(ci.EvidenceError):
            ci.decode(b'{"a":1,"a":2}', ci.MAX_JSON)
        with self.assertRaises(ci.EvidenceError):
            ci.decode(b'x' * (ci.MAX_JSON + 1), ci.MAX_JSON)
        raw = io.BytesIO()
        with zipfile.ZipFile(raw, 'w') as archive:
            archive.writestr('record.json', 'x' * (ci.MAX_RECORD + 1))
        with self.assertRaises(ci.EvidenceError):
            ci.archive_record(raw.getvalue())

    def test_artifact_provenance_is_authoritative(self):
        for field, value in [('id', 999), ('repository_id', 999), ('head_repository_id', 999), ('head_sha', D), ('head_branch', 'other')]:
            api = FakeAPI()
            original = api.get_json
            def altered(path):
                result = original(path)
                if '/artifacts?' in path:
                    result['artifacts'][0]['workflow_run'][field] = value
                return result
            api.get_json = altered
            self.assertEqual(api.classify()['mode'], 'source')

    def test_source_run_conclusion_does_not_become_pass_certificate(self):
        for merged in (False, True):
            for status, conclusion in [('completed', 'success'), ('completed', 'failure'),
                                       ('completed', 'cancelled'), ('queued', None), ('in_progress', None)]:
                for producer_conclusion in ('success', 'failure', 'cancelled'):
                    with self.subTest(merged=merged, status=status, conclusion=conclusion,
                                      producer_conclusion=producer_conclusion):
                        api = FakeAPI(merged=merged)
                        api.run.update(status=status, conclusion=conclusion)
                        api.producer_conclusion = producer_conclusion
                        result = api.classify()
                        self.assertEqual(result['mode'], 'metadata')
                        self.assertEqual(set(result), {'mode', 'reason', 'source_run'})
                        self.assertEqual(result['source_run'], {'run_id': 200, 'run_attempt': 1, 'artifact_id': 1200})

    def test_failed_metadata_producer_can_reference_source_record(self):
        api = FakeAPI()
        api.add_metadata()
        api.producer_conclusion = 'failure'
        self.assertEqual(api.classify()['source_run'], {'run_id': 200, 'run_attempt': 1, 'artifact_id': 1200})

    def test_producer_timestamp_and_status_are_required(self):
        mutations = [lambda job: job.__setitem__('started_at', '2026-01-01T00:00:02Z'),
                     lambda job: job.__setitem__('completed_at', '2026-01-01T00:00:00Z'),
                     lambda job: job.__setitem__('completed_at', None),
                     lambda job: job.__setitem__('status', 'queued')]
        for mutate in mutations:
            api = FakeAPI()
            original = api.get_json
            def altered(path):
                result = original(path)
                if '/jobs?' in path:
                    mutate(result['jobs'][0])
                return result
            api.get_json = altered
            self.assertEqual(api.classify()['reason'], 'evidence-unavailable')

    def test_metadata_pointer_only_one_hop(self):
        api = FakeAPI()
        api.add_metadata()
        self.assertEqual(api.classify()['source_run']['run_id'], 200)
        for mutation in ('cycle', 'attempt', 'artifact', 'cross_pr', 'wrong_repo', 'wrong_workflow'):
            api = FakeAPI()
            api.add_metadata()
            if mutation == 'cycle':
                api.records[300]['source_run']['run_id'] = 300
            elif mutation == 'attempt':
                api.records[300]['source_run']['run_attempt'] = 2
            elif mutation == 'artifact':
                api.records[300]['source_run']['artifact_id'] = 999
            elif mutation == 'cross_pr':
                api.records[200]['pull_request']['number'] = 8
            elif mutation == 'wrong_repo':
                api.records[200]['repository'] = 'other/repo'
            else:
                api.records[200]['workflow_path'] = '.github/workflows/other.yml'
            self.assertEqual(api.classify()['mode'], 'source', mutation)

    def test_latest_missing_evidence_never_uses_older_success(self):
        for newest_mode in ('source', 'metadata'):
            api = FakeAPI()
            api.add_metadata()
            if newest_mode == 'source':
                api.records[300] = source_record(run_id=300)
            # A missing artifact is represented by an empty authoritative listing.
            original = api.get_json
            def missing(path):
                if '/runs/300/artifacts?' in path:
                    return {'total_count': 0, 'artifacts': []}
                return original(path)
            api.get_json = missing
            self.assertEqual(api.classify()['mode'], 'source')
            self.assertNotIn(200, api.run_reads)

    def test_evidence_errors_fail_closed(self):
        failures = [urllib.error.HTTPError('https://api.github.com', 403, 'forbidden', {}, None),
                    urllib.error.HTTPError('https://api.github.com', 404, 'missing', {}, None),
                    urllib.error.HTTPError('https://api.github.com', 410, 'gone', {}, None),
                    TimeoutError('timeout')]
        for failure in failures:
            api = FakeAPI()
            api.fail = failure
            self.assertEqual(api.classify()['reason'], 'evidence-unavailable')
        for mutation in ('expired', 'attempt', 'invalid_producer_status', 'oversize', 'duplicate', 'extra', 'path', 'symlink', 'malformed'):
            api = FakeAPI()
            if mutation == 'expired':
                api.expired = True
            elif mutation == 'attempt':
                api.attempt_change = True
            elif mutation == 'invalid_producer_status':
                api.producer_status = 'queued'
            elif mutation == 'oversize':
                api.zip_override = b'x' * (ci.MAX_ZIP + 1)
            elif mutation == 'malformed':
                api.zip_override = b'not a zip'
            else:
                raw = io.BytesIO()
                with zipfile.ZipFile(raw, 'w') as archive:
                    if mutation == 'duplicate':
                        archive.writestr('record.json', '{"schema_version":1,"schema_version":1}')
                    elif mutation == 'extra':
                        archive.writestr('record.json', '{}')
                        archive.writestr('extra', '{}')
                    elif mutation == 'path':
                        archive.writestr('../record.json', '{}')
                    else:
                        member = zipfile.ZipInfo('record.json')
                        member.create_system = 3
                        member.external_attr = (0o120777 << 16)
                        archive.writestr(member, '{}')
                api.zip_override = raw.getvalue()
            self.assertEqual(api.classify()['mode'], 'source', mutation)

    def test_redirect_never_forwards_token(self):
        calls = []
        redirect_body = io.BytesIO(b'redirect')
        class Opener:
            def open(self, request, timeout):
                calls.append(request)
                if len(calls) == 1:
                    raise urllib.error.HTTPError(request.full_url, 302, 'redirect',
                                                 {'Location': 'https://storage.example/object'}, redirect_body)
                return io.BytesIO(b'archive')
        api = ci.GitHubAPI('secret')
        api.prefix = PREFIX
        with mock.patch.object(ci.urllib.request, 'build_opener', return_value=Opener()):
            self.assertEqual(api.get_artifact(1), b'archive')
        self.assertTrue(redirect_body.closed)
        self.assertEqual(calls[0].get_header('Authorization'), 'Bearer secret')
        self.assertIsNone(calls[1].get_header('Authorization'))
        handler = ci.HTTPSRedirect()
        redirected = handler.redirect_request(calls[1], None, 302, 'redirect', {}, 'https://other.example/object')
        self.assertIsNone(redirected.get_header('Authorization'))
        with self.assertRaises(ci.EvidenceError):
            handler.redirect_request(calls[1], None, 302, 'redirect', {}, 'http://other.example/object')


class CheckoutDiagnosticTest(unittest.TestCase):
    def diagnostic(self, event, ctx):
        stderr = io.StringIO()
        with mock.patch('sys.stderr', stderr):
            ci.checkout_diagnostic(event, ctx)
        line = stderr.getvalue()
        self.assertTrue(line.startswith('CI checkout identity: '))
        self.assertEqual(len(line.splitlines()), 1)
        return json.loads(line.removeprefix('CI checkout identity: '))

    def test_confirmed_and_event_base_differences(self):
        event, ctx = copy.deepcopy(payload()), context()
        self.assertEqual(self.diagnostic(event, ctx), {
            'status': 'confirmed', 'run_id': 400, 'run_attempt': 1, 'pull_request': 7,
            'event_sha': C, 'tested_checkout_sha': C, 'tested_checkout_tree': E,
            'event_base_sha': A, 'checkout_parents': [A, B],
        })
        event['pull_request']['base']['sha'] = D
        diagnostic = self.diagnostic(event, ctx)
        self.assertEqual(diagnostic['status'], 'event-base-differs')
        self.assertEqual(diagnostic['event_base_sha'], D)
        self.assertEqual(diagnostic['checkout_parents'], [A, B])

    def test_unconfirmed_origin_and_checkout_mismatches(self):
        mutations = {
            'fork': lambda event, ctx: event['pull_request']['head'].__setitem__('repo', {'id': 11, 'full_name': 'other/project'}),
            'wrong base repository': lambda event, ctx: event['pull_request']['base'].__setitem__('repo', {'id': 11, 'full_name': 'other/project'}),
            'wrong event repository': lambda event, ctx: event.__setitem__('repository', {'id': 11, 'full_name': 'other/project'}),
            'repository id mismatch': lambda event, ctx: ctx.__setitem__('repository_id', 11),
            'wrong ref': lambda event, ctx: ctx.__setitem__('event_ref', 'refs/pull/8/merge'),
            'wrong event sha': lambda event, ctx: ctx.__setitem__('event_sha', D),
            'wrong head': lambda event, ctx: event['pull_request']['head'].__setitem__('sha', D),
            'one parent': lambda event, ctx: ctx.__setitem__('checkout_parents', [A]),
            'three parents': lambda event, ctx: ctx.__setitem__('checkout_parents', [A, B, C]),
            'invalid parent': lambda event, ctx: ctx.__setitem__('checkout_parents', ['invalid', B]),
            'duplicate parents': lambda event, ctx: ctx.__setitem__('checkout_parents', [B, B]),
            'closed': lambda event, ctx: event['pull_request'].__setitem__('state', 'closed'),
            'merged': lambda event, ctx: event['pull_request'].__setitem__('merged', True),
            'wrong PR': lambda event, ctx: event['pull_request'].__setitem__('number', 8),
        }
        for name, mutate in mutations.items():
            with self.subTest(name=name):
                event, ctx = copy.deepcopy(payload()), context()
                event['pull_request']['base']['sha'] = D
                mutate(event, ctx)
                self.assertEqual(self.diagnostic(event, ctx)['status'], 'unconfirmed')

    def test_diagnostic_never_includes_event_text(self):
        event, ctx = copy.deepcopy(payload()), context()
        event['changes']['title']['from'] = 'SECRET\nmisleading output'
        event['pull_request']['head']['ref'] = 'SECRET\nhead'
        stderr = io.StringIO()
        with mock.patch('sys.stderr', stderr):
            ci.checkout_diagnostic(event, ctx)
        self.assertNotIn('SECRET', stderr.getvalue())
        self.assertEqual(json.loads(stderr.getvalue().split(': ', 1)[1])['status'], 'confirmed')

    def test_edited_diagnostic_is_flushed_before_network(self):
        class FlushedOutput(io.StringIO):
            flushed = False
            def flush(self):
                self.flushed = True
                super().flush()

        scratch = ROOT / '.tmp/agent'
        scratch.mkdir(parents=True, exist_ok=True)
        for fork, expected in ((False, 'confirmed'), (True, 'unconfirmed')):
            with self.subTest(fork=fork), tempfile.TemporaryDirectory(dir=scratch) as directory:
                event, ctx = copy.deepcopy(payload()), context()
                if fork:
                    event['pull_request']['head']['repo'] = {'id': 11, 'full_name': 'other/project'}
                stderr = FlushedOutput()
                api = FakeAPI()
                def request(path):
                    self.assertTrue(stderr.flushed)
                    self.assertEqual(json.loads(stderr.getvalue().split(': ', 1)[1])['status'], expected)
                    raise ci.EvidenceError('unavailable')
                api.get_json = mock.Mock(side_effect=request)
                record = Path(directory) / 'record.json'
                output = Path(directory) / 'output'
                env = {'GITHUB_OUTPUT': str(output)}
                args = ['classifier', '--record', str(record)]
                with mock.patch.object(sys, 'argv', args), mock.patch.dict(os.environ, env, clear=True), \
                        mock.patch.object(ci, 'execution_inputs', return_value=(event, ctx)), \
                        mock.patch.object(ci, 'GitHubAPI', return_value=api), \
                        mock.patch('sys.stdout', io.StringIO()), mock.patch('sys.stderr', stderr):
                    self.assertEqual(ci.cli(), 0)
                self.assertTrue(api.get_json.called)
                self.assertEqual(json.loads(record.read_text())['reason'], 'evidence-unavailable')
                self.assertIn('mode=source\n', output.read_text())


class CLITest(unittest.TestCase):
    def setUp(self):
        scratch = ROOT / '.tmp/agent'
        scratch.mkdir(parents=True, exist_ok=True)
        self.tmp = tempfile.TemporaryDirectory(prefix='ci-event-test-', dir=scratch)
        self.addCleanup(self.tmp.cleanup)
        self.directory = Path(self.tmp.name)
        self.env = {k: v for k, v in os.environ.items() if not k.startswith('GIT_') and not k.startswith('GITHUB_')}
        self.env.update(GIT_CONFIG_NOSYSTEM='1', GIT_CONFIG_GLOBAL='/dev/null',
                        GIT_AUTHOR_NAME='Test', GIT_AUTHOR_EMAIL='test@example.invalid',
                        GIT_COMMITTER_NAME='Test', GIT_COMMITTER_EMAIL='test@example.invalid')
        self.git('init', '-q')
        (self.directory / 'fixture').write_text('input')
        self.git('add', 'fixture')
        self.git('-c', 'core.hooksPath=/dev/null', 'commit', '-qm', 'fixture')
        sha = self.git('rev-parse', 'HEAD')
        self.event = self.directory / 'event.json'
        self.event.write_text(json.dumps({'repository': REPOSITORY}))
        self.output = self.directory / 'output'
        self.record = self.directory / 'record.json'
        self.env.update(GITHUB_REPOSITORY='owner/project', GITHUB_REPOSITORY_ID='10', GITHUB_EVENT_NAME='push',
                        GITHUB_REF='refs/heads/main', GITHUB_SHA=sha, CI_WORKFLOW_SHA=sha,
                        GITHUB_RUN_ID='400', GITHUB_RUN_ATTEMPT='1', GITHUB_EVENT_PATH=str(self.event),
                        GITHUB_OUTPUT=str(self.output), GH_TOKEN='unused')

    def git(self, *args):
        return subprocess.run(['git', *args], cwd=self.directory, env=self.env, check=True,
                              stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True).stdout.strip()

    def invoke(self):
        return subprocess.run([sys.executable, str(ROOT / 'scripts/classify-ci-event.py'), '--record', str(self.record)],
                              cwd=self.directory, env=self.env, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)

    def test_real_checkout_record_and_output(self):
        result = self.invoke()
        self.assertEqual(result.returncode, 0, result.stderr)
        record = json.loads(self.record.read_text())
        self.assertNotIn('CI checkout identity:', result.stderr)
        self.assertEqual(record['checkout_sha'], self.env['GITHUB_SHA'])
        self.assertEqual(record['mode'], 'source')
        outputs = dict(line.split('=', 1) for line in self.output.read_text().splitlines())
        self.assertEqual(outputs['mode'], 'source')
        self.assertEqual(outputs['reason'], 'source-event')
        self.assertEqual(json.loads(outputs['record']), record)

    def test_cli_requires_one_supported_operation(self):
        script = str(ROOT / 'scripts/classify-ci-event.py')
        for args in ([], ['--record', str(self.record), '--source-check', ci.SOURCE_CHECKS[0]],
                     ['--source-check', 'unexpected']):
            result = subprocess.run([sys.executable, script, *args], cwd=self.directory, env=self.env,
                                    stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
            self.assertNotEqual(result.returncode, 0)
            self.assertFalse(self.record.exists())

    def test_real_merge_parents_record_candidate(self):
        branch = self.git('branch', '--show-current')
        self.git('checkout', '-qb', 'feature')
        (self.directory / 'head').write_text('head')
        self.git('add', 'head')
        self.git('-c', 'core.hooksPath=/dev/null', 'commit', '-qm', 'head')
        head = self.git('rev-parse', 'HEAD')
        self.git('checkout', '-q', branch)
        (self.directory / 'base').write_text('base')
        self.git('add', 'base')
        self.git('-c', 'core.hooksPath=/dev/null', 'commit', '-qm', 'base')
        base = self.git('rev-parse', 'HEAD')
        self.git('-c', 'core.hooksPath=/dev/null', 'merge', '--no-ff', '-qm', 'merge', 'feature')
        merge = self.git('rev-parse', 'HEAD')
        event = payload()
        event['action'] = 'opened'
        event['pull_request']['head']['sha'] = head
        event['pull_request']['base']['sha'] = A
        event['pull_request']['merge_commit_sha'] = None
        self.event.write_text(json.dumps(event))
        self.env.update(GITHUB_EVENT_NAME='pull_request', GITHUB_REF='refs/pull/7/merge', GITHUB_SHA=merge)
        result = self.invoke()
        self.assertEqual(result.returncode, 0, result.stderr)
        pr = json.loads(self.record.read_text())['pull_request']
        diagnostic = json.loads(result.stderr.split(': ', 1)[1])
        self.assertEqual(diagnostic['status'], 'event-base-differs')
        self.assertEqual(diagnostic['event_base_sha'], A)
        self.assertEqual(diagnostic['checkout_parents'], [base, head])
        self.assertEqual(pr['merge_sha'], merge)
        self.assertEqual(pr['base_sha'], base)
        self.assertEqual(pr['head_sha'], head)
        event['pull_request']['head']['sha'] = 'a' * 40
        self.event.write_text(json.dumps(event))
        result = self.invoke()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIsNone(json.loads(self.record.read_text())['pull_request'])
        self.assertEqual(json.loads(result.stderr.split(': ', 1)[1])['status'], 'unconfirmed')

    def test_verifier_cli_uses_real_checkout_and_stateful_api(self):
        branch = self.git('branch', '--show-current')
        self.git('checkout', '-qb', 'feature')
        (self.directory / 'head').write_text('head')
        self.git('add', 'head')
        self.git('-c', 'core.hooksPath=/dev/null', 'commit', '-qm', 'head')
        head = self.git('rev-parse', 'HEAD')
        self.git('checkout', '-q', branch)
        (self.directory / 'base').write_text('base')
        self.git('add', 'base')
        self.git('-c', 'core.hooksPath=/dev/null', 'commit', '-qm', 'base')
        base = self.git('rev-parse', 'HEAD')
        self.git('-c', 'core.hooksPath=/dev/null', 'merge', '--no-ff', '-qm', 'merge', 'feature')
        merge = self.git('rev-parse', 'HEAD')
        tree = self.git('rev-parse', 'HEAD^{tree}')
        replacements = {A: base, B: head, C: merge, E: tree}
        def translate(value):
            if isinstance(value, dict):
                return {k: translate(v) for k, v in value.items()}
            if isinstance(value, list):
                return [translate(v) for v in value]
            return replacements.get(value, value) if isinstance(value, str) else value
        class RealCheckoutAPI(VerifyAPI):
            def get_json(self, path):
                return translate(super().get_json(path.replace(merge, C)))
            def get_artifact(self, artifact_id):
                run_id = next(k for k, v in self.artifacts.items() if v == artifact_id)
                return zip_record(translate(self.records[run_id]))
        api = RealCheckoutAPI()
        self.event.write_text(json.dumps(translate(api.event)))
        self.env.update(GITHUB_EVENT_NAME='pull_request', GITHUB_REF='refs/pull/7/merge', GITHUB_SHA=merge)
        self.env.pop('GITHUB_OUTPUT')
        previous = os.getcwd()
        try:
            os.chdir(self.directory)
            with mock.patch.dict(os.environ, self.env, clear=True), mock.patch.object(ci, 'GitHubAPI', return_value=api):
                event, ctx = ci.execution_inputs(os.environ)
                metadata = ci.event_record(event, ctx, ci.classify_event(event, ctx, api))
                os.environ['CI_METADATA_RECORD'] = json.dumps(metadata)
                args = ['classifier', '--source-check', ci.SOURCE_CHECKS[0]]
                stdout, stderr = io.StringIO(), io.StringIO()
                with mock.patch.object(sys, 'argv', args), mock.patch('sys.stdout', stdout), mock.patch('sys.stderr', stderr):
                    self.assertEqual(ci.cli(), 0, stderr.getvalue())
                self.assertEqual(json.loads(stdout.getvalue())['source_check_id'], 601)
                api.job['conclusion'] = 'failure'
                stdout, stderr = io.StringIO(), io.StringIO()
                with mock.patch.object(sys, 'argv', args), mock.patch('sys.stdout', stdout), mock.patch('sys.stderr', stderr):
                    self.assertEqual(ci.cli(), 1)
                self.assertEqual(stdout.getvalue(), '')
                self.assertIn('CI source verification failed:', stderr.getvalue())
        finally:
            os.chdir(previous)


    def test_invalid_inputs_and_write_failures(self):
        for failure in ('head', 'json', 'record', 'output'):
            with self.subTest(failure=failure):
                if failure == 'head':
                    self.env['GITHUB_SHA'] = 'a' * 40
                elif failure == 'json':
                    self.event.write_text('{broken')
                elif failure == 'record':
                    self.record = self.directory / 'missing-parent-file' / 'record.json'
                    self.record.parent.write_text('not a directory')
                else:
                    self.env['GITHUB_OUTPUT'] = str(self.directory)
                result = self.invoke()
                self.assertNotEqual(result.returncode, 0)
                if self.output.exists():
                    self.assertNotIn('mode=metadata', self.output.read_text())
                # Reset shared fixture between subtests.
                self.env['GITHUB_SHA'] = self.git('rev-parse', 'HEAD')
                self.env['GITHUB_OUTPUT'] = str(self.output)
                self.event.write_text(json.dumps({'repository': REPOSITORY}))
                self.record = self.directory / 'record.json'

    def test_existing_title_validator(self):
        validator = str(ROOT / 'scripts/check-pr-title.sh')
        for title, expected in [('ci: isolate pull request metadata validation', 0), ('Round29 invalid title', 1)]:
            result = subprocess.run(['bash', validator, title], stdout=subprocess.PIPE, stderr=subprocess.PIPE)
            self.assertEqual(result.returncode, expected)


if __name__ == '__main__':
    unittest.main()
