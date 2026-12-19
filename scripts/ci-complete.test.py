#!/usr/bin/env python3
"""Isolated completion-gate tests for classification, dependency and attempt identity."""
import copy
import importlib.util
import json
from pathlib import Path
import sys
import unittest
import urllib.error

sys.dont_write_bytecode = True
ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / 'scripts'))
SPEC = importlib.util.spec_from_file_location('ci_complete', ROOT / 'scripts/ci-complete.py')
gate = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(gate)
ci = gate.ci
A, B, C, D, E, F = (c * 40 for c in 'abcdef')
REPO = {'id': 10, 'full_name': 'owner/project'}
WORKFLOW = (ROOT / '.github/workflows/ci.yml').read_bytes()


def fixture(kind):
    merged = kind == 'merged-metadata'
    push = kind == 'main'
    metadata = kind in ('metadata', 'merged-metadata')
    context = {'repository': 'owner/project', 'repository_id': 10,
               'event_name': 'push' if push else 'pull_request',
               'event_ref': 'refs/heads/main' if push or merged else 'refs/pull/7/merge',
               'event_sha': D if push or merged else C, 'workflow_sha': F,
               'run_id': 400, 'run_attempt': 2, 'checkout_sha': D if push or merged else C,
               'checkout_tree': E, 'checkout_parents': [A, B]}
    event = {'repository': REPO}
    if not push:
        event.update(action='edited' if metadata else 'opened', number=7,
                     pull_request={'number': 7, 'state': 'closed' if merged else 'open', 'merged': merged,
                                   'merge_commit_sha': C, 'head': {'repo': REPO, 'ref': 'feature', 'sha': B},
                                   'base': {'repo': REPO, 'ref': 'main', 'sha': A}})
        if metadata:
            event['changes'] = {'title': {'from': 'ci: old'}}
        if kind == 'release-pr':
            event['pull_request']['head']['ref'] = 'release-please--branches--main'
    result = {'mode': 'metadata' if metadata else 'source',
              'reason': ('unchanged-merged-source' if merged else 'unchanged-open-candidate') if metadata else 'source-event',
              'source_run': {'run_id': 100, 'run_attempt': 1, 'artifact_id': 200} if metadata else None}
    record = ci.event_record(event, context, result)
    needs = {name: {'result': 'success' if not metadata or name in gate.METADATA_JOBS else 'skipped',
                    'outputs': {}} for name in gate.NEEDS}
    needs['classify']['outputs'] = dict(mode=result['mode'], reason=result['reason'], record=json.dumps(record))
    run = {'id': 400, 'run_attempt': 2, 'path': ci.WORKFLOW, 'event': context['event_name'],
           'repository': REPO, 'head_repository': REPO, 'head_sha': D if push else B,
           'head_branch': 'main' if push else event['pull_request']['head']['ref'],
           'status': 'in_progress', 'conclusion': None, 'run_started_at': '2026-01-01T00:00:00Z'}
    return event, context, needs, run


class API:
    def __init__(self, run, metadata=False, merged=False):
        self.run = run
        self.jobs = actual_jobs(run, metadata)
        self.reads = 0
        self.paths = []
        self.final = None
        self.total = None
        self.source = {'id': 100, 'run_attempt': 1, 'path': ci.WORKFLOW,
                       'event': 'push' if merged else 'pull_request',
                       'repository': REPO, 'head_repository': REPO,
                       'head_sha': C if merged else B, 'head_branch': 'main' if merged else 'feature',
                       'status': 'completed', 'conclusion': 'success'}

    def get_json(self, path):
        self.paths.append(path)
        if '/jobs?' in path:
            return {'total_count': len(self.jobs) if self.total is None else self.total, 'jobs': copy.deepcopy(self.jobs)}
        if path == '/repos/owner/project/actions/runs/100':
            if isinstance(self.source, Exception):
                raise self.source
            return copy.deepcopy(self.source)
        self.reads += 1
        return copy.deepcopy(self.final if self.final is not None and self.reads > 1 else self.run)


def executed_job(name, steps, run, job_id):
    return {'id': job_id, 'run_id': run['id'], 'run_attempt': run['run_attempt'],
            'head_sha': run['head_sha'], 'name': name, 'status': 'completed', 'conclusion': 'success',
            'started_at': '2026-01-01T00:00:01Z', 'completed_at': '2026-01-01T00:00:02Z',
            'steps': [{'name': step, 'status': 'completed', 'conclusion': 'success'} for step in steps]}


def actual_jobs(run, metadata=False):
    jobs = []
    for key, (names, steps, _) in gate.ci_attempt._workflow(WORKFLOW).items():
        if key == 'ci-complete':
            continue
        if metadata and key not in gate.METADATA_JOBS:
            # Skipped matrices may have a single unevaluated GitHub expression as their name.
            jobs.append({'id': len(jobs) + 1, 'name': '${{ skipped-%s }}' % key,
                         'run_id': run['id'], 'run_attempt': run['run_attempt'], 'head_sha': run['head_sha'],
                         'status': 'completed', 'conclusion': 'skipped'})
            continue
        for name in names:
            job = executed_job(name, steps, run, len(jobs) + 1)
            if name in gate.ci_attempt._VERIFIERS:
                for step in job['steps']:
                    alternate = step['name'] in gate.ci_attempt._METADATA_STEPS
                    if alternate != metadata and step['name'] not in ('Reject cancelled backend gate', 'Reject cancelled CI gate'):
                        step['conclusion'] = 'skipped'
            if not metadata and key in ('docker-build', 'asset-worker'):
                next(step for step in job['steps'] if step['name'] == 'Report upstream pending')['conclusion'] = 'skipped'
            jobs.append(job)
    jobs.append({'id': len(jobs) + 1, 'name': 'CI Complete', 'run_id': run['id'],
                 'run_attempt': run['run_attempt'], 'head_sha': run['head_sha'],
                 'status': 'in_progress', 'conclusion': None})
    return jobs


class ActualAttemptTest(unittest.TestCase):
    def test_needs_cover_all_declared_jobs(self):
        self.assertEqual(gate.NEEDS, set(gate.ci_attempt._workflow(WORKFLOW)) - {'ci-complete'})

    def test_full_pr_main_release_and_metadata_attempts(self):
        for kind in ('pr', 'main', 'release-pr', 'metadata', 'merged-metadata'):
            with self.subTest(kind=kind):
                event, context, needs, run = fixture(kind)
                api = API(run, 'metadata' in kind, kind == 'merged-metadata')
                gate.verify(event, context, needs, api, WORKFLOW)
                if 'metadata' in kind:
                    self.assertEqual(api.paths, ['/repos/owner/project/actions/runs/400',
                                                 '/repos/owner/project/actions/runs/400/attempts/2/jobs?per_page=100',
                                                 '/repos/owner/project/actions/runs/400',
                                                 '/repos/owner/project/actions/runs/100'])

    def test_image_security_accepts_either_decision_for_every_image_job(self):
        for kind in ('pr', 'main'):
            for image in ('Docker Build', 'Asset Worker Build & Scan'):
                for arch in ('amd64', 'arm64'):
                    with self.subTest(kind=kind, image=image, arch=arch):
                        event, context, needs, run = fixture(kind)
                        api = API(run)
                        job = next(job for job in api.jobs if job['name'] == f'{image} ({arch})')
                        for step in job['steps']:
                            if step['name'] == 'Confirm strict image security':
                                step['conclusion'] = 'skipped'
                            elif step['name'] == 'Report upstream pending':
                                step['conclusion'] = 'success'
                        gate.verify(event, context, needs, api, WORKFLOW)

    def test_image_security_rejects_incomplete_or_invalid_evidence(self):
        names = (('Docker Build', 'Scan local Core image'),
                 ('Asset Worker Build & Scan', 'Scan local Worker image'))
        for image, scan in names:
            for arch in ('amd64', 'arm64'):
                for step_name in (scan, *gate.ci_attempt._IMAGE_POLICY):
                    for change in ('missing', 'duplicate', 'failure', 'in_progress'):
                        with self.subTest(image=image, arch=arch, step=step_name, change=change):
                            event, context, needs, run = fixture('pr')
                            api = API(run)
                            job = next(job for job in api.jobs if job['name'] == f'{image} ({arch})')
                            step = next(step for step in job['steps'] if step['name'] == step_name)
                            if change == 'missing':
                                job['steps'].remove(step)
                            elif change == 'duplicate':
                                job['steps'].append(dict(step))
                            elif change == 'failure':
                                step['conclusion'] = 'failure'
                            else:
                                step.update(status='in_progress', conclusion=None)
                            with self.assertRaises(ValueError):
                                gate.verify(event, context, needs, api, WORKFLOW)
                for change in ('both-success', 'both-skipped', 'out-of-order'):
                    with self.subTest(image=image, arch=arch, change=change):
                        event, context, needs, run = fixture('pr')
                        api = API(run)
                        job = next(job for job in api.jobs if job['name'] == f'{image} ({arch})')
                        strict = next(step for step in job['steps'] if step['name'] == 'Confirm strict image security')
                        pending = next(step for step in job['steps'] if step['name'] == 'Report upstream pending')
                        if change == 'both-success':
                            pending['conclusion'] = 'success'
                        elif change == 'both-skipped':
                            strict['conclusion'] = 'skipped'
                        else:
                            job['steps'].remove(pending)
                            job['steps'].insert(0, pending)
                        with self.assertRaises(ValueError):
                            gate.verify(event, context, needs, api, WORKFLOW)

    def test_release_pr_requires_strict_decision_in_every_image_job(self):
        for image in ('Docker Build', 'Asset Worker Build & Scan'):
            for arch in ('amd64', 'arm64'):
                with self.subTest(image=image, arch=arch):
                    event, context, needs, run = fixture('release-pr')
                    api = API(run)
                    job = next(job for job in api.jobs if job['name'] == f'{image} ({arch})')
                    for step in job['steps']:
                        if step['name'] == 'Confirm strict image security':
                            step['conclusion'] = 'skipped'
                        elif step['name'] == 'Report upstream pending':
                            step['conclusion'] = 'success'
                    with self.assertRaisesRegex(ValueError, 'release PR requires strict'):
                        gate.verify(event, context, needs, api, WORKFLOW)

    def test_partial_or_unordered_policy_declarations_are_rejected(self):
        event, context, needs, run = fixture('pr')
        for name in gate.ci_attempt._IMAGE_POLICY:
            with self.subTest(missing=name):
                workflow = WORKFLOW.replace(name.encode(), b'Removed image security step', 1)
                with self.assertRaises(ValueError):
                    gate.verify(event, context, needs, API(run), workflow)
        workflow = WORKFLOW
        for name in gate.ci_attempt._IMAGE_POLICY:
            workflow = workflow.replace(name.encode(), ('Removed ' + name).encode())
        with self.assertRaises(ValueError):
            gate.verify(event, context, needs, API(run), workflow)
        scan = b'      - name: Scan local Core image'
        evaluation = b'      - name: Evaluate image security'
        workflow = WORKFLOW.replace(scan, b'      - name: temporary scan', 1)
        workflow = workflow.replace(evaluation, scan, 1).replace(b'      - name: temporary scan', evaluation, 1)
        with self.assertRaises(ValueError):
            gate.verify(event, context, needs, API(run), workflow)

    def test_stale_executed_job_attempt_is_rejected(self):
        for kind in ('pr', 'metadata'):
            with self.subTest(kind=kind):
                event, context, needs, run = fixture(kind)
                api = API(run, kind == 'metadata')
                next(job for job in api.jobs if job['name'] == 'CI Event Classification')['run_attempt'] -= 1
                with self.assertRaises(ValueError):
                    gate.verify(event, context, needs, api, WORKFLOW)

    def test_old_execution_time_rejected_even_with_new_job_id(self):
        for kind in ('pr', 'metadata'):
            with self.subTest(kind=kind):
                event, context, needs, run = fixture(kind)
                api = API(run, kind == 'metadata')
                job = next(job for job in api.jobs if job['name'] == 'CI Event Classification')
                job['id'] = 10000
                job['started_at'] = '2025-12-31T23:59:59Z'
                with self.assertRaisesRegex(ValueError, 'job execution outside current attempt'):
                    gate.verify(event, context, needs, api, WORKFLOW)

    def test_failed_or_missing_execution_is_rejected(self):
        for kind in ('pr', 'metadata'):
            for failure in ('job', 'step', 'missing'):
                with self.subTest(kind=kind, failure=failure):
                    event, context, needs, run = fixture(kind)
                    api = API(run, kind == 'metadata')
                    job = next(job for job in api.jobs if job['name'] == 'Frontend Test & Build')
                    if failure == 'job':
                        job['conclusion'] = 'failure'
                    elif failure == 'step':
                        job['steps'][0]['conclusion'] = 'failure'
                    else:
                        api.jobs.remove(job)
                    with self.assertRaises(ValueError):
                        gate.verify(event, context, needs, api, WORKFLOW)


class CompletionTest(unittest.TestCase):
    def test_dependency_and_classification_failures(self):
        for kind in ('pr', 'metadata'):
            for change in ('missing', 'extra', 'failure', 'cancelled', 'mode', 'reason', 'record', 'attempt'):
                with self.subTest(kind=kind, change=change):
                    event, context, needs, run = fixture(kind)
                    if change == 'missing':
                        del needs['docker-build']
                    elif change == 'extra':
                        needs['unexpected'] = {'result': 'success'}
                    elif change in ('failure', 'cancelled'):
                        needs['frontend']['result'] = change
                    elif change == 'mode':
                        needs['classify']['outputs']['mode'] = 'unknown'
                    elif change == 'reason':
                        needs['classify']['outputs']['reason'] = 'wrong'
                    elif change == 'record':
                        needs['classify']['outputs']['record'] = '{}'
                    else:
                        context['run_attempt'] += 1
                    with self.assertRaises(ValueError):
                        gate.verify(event, context, needs, API(run, kind == 'metadata'), WORKFLOW)

    def test_metadata_cannot_hide_executed_source_or_skipped_verifier(self):
        for name, value in (('docker-build', 'success'), ('frontend', 'skipped'), ('classify', 'skipped')):
            with self.subTest(name=name):
                event, context, needs, run = fixture('metadata')
                needs[name]['result'] = value
                with self.assertRaises(ValueError):
                    gate.verify(event, context, needs, API(run, True), WORKFLOW)

    def test_open_metadata_accepts_pinned_fork_source(self):
        event, context, needs, run = fixture('metadata')
        fork = {'id': 11, 'full_name': 'contributor/project'}
        event['pull_request']['head']['repo'] = fork
        outputs = needs['classify']['outputs']
        result = {'mode': 'metadata', 'reason': outputs['reason'],
                  'source_run': json.loads(outputs['record'])['source_run']}
        outputs['record'] = json.dumps(ci.event_record(event, context, result))
        api = API(run, True)
        api.source['head_repository'] = fork
        gate.verify(event, context, needs, api, WORKFLOW)

    def test_metadata_source_api_failure_is_not_accepted(self):
        event, context, needs, run = fixture('metadata')
        api = API(run, True)
        api.source = urllib.error.URLError('unavailable')
        with self.assertRaises(urllib.error.URLError):
            gate.verify(event, context, needs, api, WORKFLOW)
        self.assertEqual(api.paths[-1], '/repos/owner/project/actions/runs/100')

    def test_metadata_source_must_still_be_the_successful_pinned_attempt(self):
        for kind in ('metadata', 'merged-metadata'):
            for change in ('attempt', 'id', 'status', 'failure', 'cancelled', 'repository', 'workflow',
                           'event', 'head', 'branch', 'head-repository', 'missing'):
                with self.subTest(kind=kind, change=change):
                    event, context, needs, run = fixture(kind)
                    api = API(run, True, kind == 'merged-metadata')
                    if change == 'attempt':
                        api.source['run_attempt'] += 1
                    elif change == 'id':
                        api.source['id'] += 1
                    elif change == 'status':
                        api.source.update(status='in_progress', conclusion=None)
                    elif change in ('failure', 'cancelled'):
                        api.source['conclusion'] = change
                    elif change == 'repository':
                        api.source['repository'] = {'id': 11, 'full_name': 'owner/other'}
                    elif change == 'workflow':
                        api.source['path'] = '.github/workflows/other.yml'
                    elif change == 'event':
                        api.source['event'] = 'pull_request' if kind == 'merged-metadata' else 'push'
                    elif change == 'head':
                        api.source['head_sha'] = A
                    elif change == 'branch':
                        api.source['head_branch'] = 'other'
                    elif change == 'head-repository':
                        api.source['head_repository'] = {'id': 11, 'full_name': 'owner/other'}
                    else:
                        api.source = None
                    with self.assertRaises(ValueError):
                        gate.verify(event, context, needs, api, WORKFLOW)
                    self.assertEqual(api.paths[-1], '/repos/owner/project/actions/runs/100')

    def test_run_or_listing_drift_rejected(self):
        for change in ('head', 'checkout-head', 'attempt', 'event', 'status', 'missing-jobs', 'final-attempt'):
            with self.subTest(change=change):
                event, context, needs, run = fixture('pr')
                api = API(run)
                if change == 'head':
                    run['head_sha'] = A
                elif change == 'checkout-head':
                    run['head_sha'] = context['checkout_sha']
                elif change == 'attempt':
                    run['run_attempt'] -= 1
                elif change == 'event':
                    run['event'] = 'push'
                elif change == 'status':
                    run.update(status='completed', conclusion='success')
                elif change == 'missing-jobs':
                    api.total = 2
                else:
                    api.final = dict(run, run_attempt=run['run_attempt'] + 1)
                expected = 'current run changed during verification' if change == 'final-attempt' else None
                if expected:
                    with self.assertRaisesRegex(ValueError, expected):
                        gate.verify(event, context, needs, api, WORKFLOW)
                else:
                    with self.assertRaises(ValueError):
                        gate.verify(event, context, needs, api, WORKFLOW)


if __name__ == '__main__':
    unittest.main()
