"""Authentication of evidence from a specific workflow attempt."""
import datetime
import hashlib
import io
import json
import os
import zipfile
import re
import base64
import stat
import subprocess

import ci_attempt

from .capture import get_artifact
from .context import StaleError, canonical
from .store import IntegrityError, _fsync_dir, publish_bytes


class Pending(Exception):
    def __init__(self, operation):
        super().__init__()
        self.operation = operation if operation in ('source run pending', 'source producer pending') else 'source pending'


class RemoteFailure(Exception):
    def __init__(self, operation):
        super().__init__()
        self.operation = operation if operation in ('source run failed', 'source job failed', 'source upload failed') else 'source failed'


def _time(value):
    if not isinstance(value, str) or not value.endswith('Z'):
        raise ValueError('missing or invalid UTC timestamp')
    return datetime.datetime.fromisoformat(value[:-1] + '+00:00')


def _select_window_artifact(artifacts, run, name, repository_id, start, end):
    if end is not None and end < start:
        raise ValueError('invalid producer window')
    selected, excluded = [], []
    for artifact in artifacts:
        if artifact['name'] != name or artifact['expired'] is not False:
            continue
        origin = artifact['workflow_run']
        if (origin['id'] != run['id'] or origin['repository_id'] != repository_id or
                origin['head_repository_id'] != repository_id or origin['head_sha'] != run['head_sha'] or
                origin['head_branch'] != run['head_branch']):
            raise ValueError('artifact origin mismatch')
        created = _time(artifact['created_at'])
        if start <= created and (end is None or created <= end):
            selected.append(artifact)
        else:
            excluded.append(artifact['id'])
    if len(selected) != 1:
        raise ValueError('current attempt artifact missing or ambiguous')
    artifact = selected[0]
    if not isinstance(artifact.get('digest'), str) or not re.fullmatch(r'sha256:[0-9a-f]{64}', artifact['digest']):
        raise ValueError('artifact digest missing')
    return artifact, excluded


def validate_attempt_window(run, job):
    # Historical captures can lack run_started_at; current attempts must not reuse
    # execution or uploads from an earlier attempt of the same run.
    if 'run_started_at' not in run:
        return
    if job.get('status') == 'completed' and job.get('conclusion') == 'success':
        ci_attempt.validate_execution(run, job)
    elif job.get('started_at'):
        if _time(job['started_at']) < _time(run['run_started_at']):
            raise ValueError('job predates current attempt')


def protection_gate(workflow, protection):
    base = {(name, 15368) for name in ('Backend Test & Build', 'Frontend Test & Build',
                                       'Doc Freshness Check', 'PR Title')}
    try:
        checks = protection['required_status_checks']
        actual = [(item['context'], item['app_id']) for item in checks['checks']]
        allowed = [base, base | {(ci_attempt.GATE, 15368)}] if ci_attempt.has_gate(workflow) else [base]
        if (checks['strict'] is not True or protection['enforce_admins']['enabled'] is not True or
                len(actual) != len(set(actual)) or set(actual) not in allowed):
            raise ValueError('branch protection mismatch')
    except (KeyError, TypeError) as exc:
        raise ValueError('branch protection mismatch') from exc
    return (ci_attempt.GATE, 15368) in actual


def live_protection_gate(workflow, protection):
    if not protection_gate(workflow, protection):
        raise ValueError('branch protection mismatch')
    return True


def select_attempt_artifact(artifacts, jobs, run, expected_attempt, name, producer, upload_step, *, repository_id):
    if type(expected_attempt) is not int or expected_attempt <= 0 or run['run_attempt'] != expected_attempt:
        raise ValueError('current attempt mismatch')
    matching_jobs = [job for job in jobs if job['name'] == producer]
    if len(matching_jobs) != 1:
        raise ValueError('producer missing or ambiguous')
    job = matching_jobs[0]
    validate_attempt_window(run, job)
    if (job['run_id'] != run['id'] or job['run_attempt'] != expected_attempt or
            job['head_sha'] != run['head_sha'] or
            not (job['status'] == 'in_progress' or
                 (job['status'] == 'completed' and job['conclusion'] == 'success'))):
        raise ValueError('producer identity or outcome mismatch')
    steps = [step for step in job['steps'] if step['name'] == upload_step]
    if len(steps) != 1 or steps[0]['status'] != 'completed' or steps[0]['conclusion'] != 'success':
        raise ValueError('upload step missing or unsuccessful')
    start = _time(job['started_at'])
    end = _time(job['completed_at'] if job['status'] == 'completed' else steps[0]['completed_at'])
    artifact, excluded = _select_window_artifact(artifacts, run, name, repository_id, start, end)
    return artifact, {'producer': job, 'upload_step': steps[0], 'window_start': start.isoformat(),
                      'window_end': end.isoformat(), 'selected_id': artifact['id'],
                      'excluded_ids': excluded, 'digest': artifact['digest']}


def replay(raw, group):
    fields = ('tests', 'tests_run', 'tests_pass', 'required', 'required_run', 'required_pass', 'required_missing', 'required_skipped', 'required_failed', 'optional_skips')
    result = dict.fromkeys(fields, 0)
    result.update(package=group['package'], package_pass=False, errors=[])
    states = {}
    selected = {test['name'] for test in group['tests']}
    pkg = 'xirang/backend/' + group['package'].removeprefix('./')
    for line in raw.splitlines():
        if len(line) >= 4 * 1024 * 1024:
            result['errors'].append('event line exceeds limit')
            continue
        try:
            event = json.loads(line)
        except (ValueError, UnicodeError):
            result['errors'].append('invalid JSON event')
            continue
        if event.get('Package') != pkg:
            result['errors'].append('unexpected package identity')
            continue
        name, action = event.get('Test', ''), event.get('Action')
        if not name:
            if action == 'pass':
                result['package_pass'] = True
            if action == 'fail':
                result['errors'].append('package failed')
            continue
        if name.split('/', 1)[0] not in selected:
            result['errors'].append('unexpected test identity')
            continue
        state = states.setdefault(name, set())
        if action == 'run':
            if state:
                result['errors'].append('invalid run sequence: ' + name)
            state.add(action)
        elif action in ('pass', 'fail', 'skip'):
            if 'run' not in state or state.intersection(('pass', 'fail', 'skip')):
                result['errors'].append('invalid terminal sequence: ' + name)
            state.add(action)
        elif action not in ('output', 'pause', 'cont'):
            result['errors'].append('invalid test event action')
    if not result['package_pass']:
        result['errors'].append('missing package pass')
    required = []
    required_paths = []
    def passed(name):
        state = states.get(name, set())
        return 'pass' in state and not state.intersection(('fail', 'skip'))
    for test in group['tests']:
        name = test['name']
        result['tests'] += 1
        result['tests_run'] += 'run' in states.get(name, set())
        result['tests_pass'] += passed(name)
        required.append(name)
        for path in test['required_paths']:
            required.append(path)
            required_paths.append(path)
            state = states.get(path, set())
            result['required'] += 1
            result['required_run'] += 'run' in state
            result['required_pass'] += passed(path)
            result['required_missing'] += 'run' not in state or not state.intersection(('pass', 'fail', 'skip'))
    for name in required:
        if 'run' not in states.get(name, set()) or not passed(name):
            result['errors'].append('required test missing or failed: ' + name)
    for name, state in states.items():
        if not state.intersection(('skip', 'fail')):
            continue
        under = any(name == path or name.startswith(path + '/') for path in required_paths)
        if under:
            result['required_skipped'] += 'skip' in state
            result['required_failed'] += 'fail' in state
            result['errors'].append('required descendant skipped or failed: ' + name)
        elif 'skip' in state:
            result['optional_skips'] += 1
        else:
            result['errors'].append('test failed: ' + name)
    result['errors'].sort()
    return result

UPLOAD_STEPS = {
    'CI Event Classification': 'Upload CI event record',
    'Frontend Test & Build': 'Upload browser execution evidence',
    'Account Recovery Browser Acceptance': 'Upload safe account recovery counts',
    'Complete Browser Walkthrough': 'Upload walkthrough and state evidence',
    'Asset Worker Runtime Closure (amd64)': 'Upload native runtime closure',
    'Asset Worker Runtime Closure (arm64)': 'Upload native runtime closure',
}

ARTIFACTS = {
    'browser-execution-evidence': ('Frontend Test & Build', {
        'e2e-default/summary.json': ('playwright.config.ts', 87, True),
        'e2e-real-backend/summary.json': ('playwright.real-backend.config.ts', 31, True),
    }),
    'account-recovery-execution-evidence': ('Account Recovery Browser Acceptance', {
        'summary.json': ('playwright.account-recovery.config.ts', 13, True),
    }),
    'walkthrough-execution-evidence': ('Complete Browser Walkthrough', {
        'walkthrough-ci/execution-summary.json': ('playwright.walkthrough.config.ts', 464, False),
        'e2e-surface-states/execution-summary.json': ('playwright.surface-states.config.ts', 94, False),
        'e2e-surface-states/summary.json': ('playwright.surface-states.config.ts', 94, True),
    }),
    'asset-worker-runtime-closure-amd64': ('Asset Worker Runtime Closure (amd64)', {}),
    'asset-worker-runtime-closure-arm64': ('Asset Worker Runtime Closure (arm64)', {}),
}

SHARD_NAMES = {f'PostgreSQL Shard {index}' for index in (1, 2, 3)}

BACKEND_STEPS = {
    'Backend Full Test & Build': ('Checkout', 'Setup Go', 'Install recovery integration tools',
        'Verify local lint toolchain launcher', 'Lint backend', 'Download modules', 'Run backend tests',
        'Check backend coverage', 'Build backend', 'Install govulncheck', 'Check Go vulnerabilities'),
    'Backend Race': ('Checkout', 'Setup Go', 'Install recovery integration tools', 'Download modules',
        'Race concurrency-sensitive backend packages'),
    'Backend Backup Asset': ('Checkout', 'Setup Go', 'Install recovery integration tools', 'Download modules',
        'Backup-asset coverage floor', 'Backup-asset load contract'),
    'Backend Test & Build': ('Checkout', 'Require successful backend jobs'),
}
BACKEND_NAMES = set(BACKEND_STEPS) - {'Backend Test & Build'}

JOB_NAMES = {
    'CI Event Classification', 'Frontend Test & Build', 'Backend Test & Build',
    'Doc Freshness Check', 'PostgreSQL Migration Parity', 'Migration UTC Safety',
    'Isolated Cron Backup Roundtrip', 'Account Recovery Browser Acceptance',
    'Complete Browser Walkthrough',
    *(f'Docker Build ({arch})' for arch in ('amd64', 'arm64')),
    *(f'Asset Worker Runtime Closure ({arch})' for arch in ('amd64', 'arm64')),
    *(f'Asset Worker Build & Scan ({arch})' for arch in ('amd64', 'arm64')),
}

def require(condition, message):
    if not condition:
        raise RuntimeError(message)

def digest(raw):
    return hashlib.sha256(raw).hexdigest()

def unique(items, description):
    require(len(items) == 1, f'{description}: expected one, got {len(items)}')
    return items[0]

def archive_members(raw):
    z = zipfile.ZipFile(io.BytesIO(raw))
    names = z.namelist()
    require(len(names) == len(set(names)), 'duplicate archive members')
    return z

def assert_summary(data, config, count, nested, checkout):
    require(data.get('config') == config, f'{config}: wrong config')
    if nested:
        require(data.get('head') == checkout and data.get('exitCode') == 0 and data.get('invalidCandidate') is False,
                f'{config}: runner checkout or outcome mismatch')
        evidence = data['evidence']
    else:
        evidence = data
        # The walkthrough execution summary has no head field. Its producer's
        # independently verified checkout log supplies that identity instead.
        if 'head' in data:
            require(data['head'] == checkout, f'{config}: checkout mismatch')
    require(evidence.get('config') == config, f'{config}: evidence config mismatch')
    require(evidence['collected']['total'] == count and evidence['selected']['total'] == count,
            f'{config}: collected/selected count mismatch')
    require(evidence['notSelected']['total'] == 0 and evidence['notSelected']['tests'] == [],
            f'{config}: tests not selected')
    require(evidence['run'] == {'endStatus': 'passed', 'runnerErrors': 0,
                               'attemptsBegun': count, 'attemptsEnded': count},
            f'{config}: runner state mismatch')
    expected = {'passed': count, 'failed': 0, 'timedOut': 0, 'skipped': 0, 'interrupted': 0, 'missing': 0}
    require(evidence['first'] == expected and evidence['final'] == expected,
            f'{config}: first/final results mismatch')
    require(evidence['retries'] == {'retriedTests': 0, 'retryAttempts': 0, 'maxRetry': 0},
            f'{config}: retries occurred or unavailable')
    require(evidence['outcomes'] == {'expected': count, 'flaky': 0, 'unexpected': 0, 'skipped': 0, 'missing': 0},
            f'{config}: outcomes mismatch')
    for key in ('missing', 'nonContiguous', 'firstFailures', 'finalFailures', 'issues'):
        require(evidence[key] == [], f'{config}: {key} is not empty')
    return {'config': config, 'selected': count, 'first_passed': count,
            'checkout_evidence': 'summary head' if 'head' in data else 'producer checkout log'}

def required_step(job, name, expected='success'):
    step = unique([s for s in job['steps'] if s['name'] == name], f"{job['name']}: step {name}")
    require(step['status'] == 'completed' and step['conclusion'] == expected,
            f"{job['name']}: {name} is not {expected}")

def workflow_has_image_security(workflow):
    names = (b'Evaluate image security', b'Record image security evidence',
             b'Confirm strict image security', b'Report upstream pending')
    declarations = re.findall(rb'(?m)^      - name: (.+)\s*$', workflow)
    if not any(name in declarations for name in names):
        require(b'scripts/image-security.py' not in workflow and
                not re.search(rb'\bid:\s*image-policy\b|trivy-image\.json', workflow),
                'incomplete image security workflow declarations')
        return False
    require(all(declarations.count(name) == 2 for name in names),
            'invalid image security workflow declarations')
    for job_name, scan_name in ((b'docker-build', b'Scan local Core image'),
                                (b'asset-worker', b'Scan local Worker image')):
        blocks = re.findall(rb'(?ms)^  ' + job_name + rb':\s*\n(.*?)(?=^  [A-Za-z0-9_-]+:\s*$|\Z)',
                            workflow)
        block = unique(blocks, 'image security workflow job')
        steps = re.findall(rb'(?m)^      - name: (.+)\s*$', block)
        for name in (scan_name, *names):
            require(steps.count(name) == 1, 'image security workflow step mismatch')
        scan, evaluate, record, strict, pending = (steps.index(name) for name in (scan_name, *names))
        require(scan < evaluate < record < strict and record < pending,
                'image security workflow step order mismatch')
    return True


def development_source(context):
    source = context['source']
    pr = context['pr']
    if source['event'] == 'push':
        return pr is None and source['branch'] == 'main'
    return (source['event'] == 'pull_request' and pr is not None and pr['base_ref'] == 'main' and
            pr['head_ref'] == source['branch'] and
            not pr['head_ref'].startswith('release-please--'))


def check_architecture(jobs, workflow, *, development=False):
    image_security = workflow_has_image_security(workflow)
    result = []
    for arch in ('amd64', 'arm64'):
        matrix = {
            f'Docker Build ({arch})': ['Run asset-content Nginx live gateway probe', 'Build Docker image',
                                      'Inspect local Core image', 'Scan local Core image', 'Run core-only Compose smoke'],
            f'Asset Worker Runtime Closure ({arch})': ['Build native Worker closure image',
                'Extract and validate native runtime closure', 'Upload native runtime closure'],
            f'Asset Worker Build & Scan ({arch})': ['Download amd64 runtime closure', 'Download arm64 runtime closure',
                'Run malicious fixture and sandbox unit tests', 'Build local Worker image',
                'Inspect and smoke native Worker image', 'Scan local Worker image'],
        }
        for name, steps in matrix.items():
            job = jobs[name]
            for step in steps:
                required_step(job, step)
            item = {'job': name, 'id': job['id'], 'steps': steps}
            if image_security and not name.startswith('Asset Worker Runtime Closure'):
                scan = 'Scan local Core image' if name.startswith('Docker Build') else 'Scan local Worker image'
                security_steps = ('Evaluate image security', 'Record image security evidence',
                                  'Confirm strict image security', 'Report upstream pending')
                for step in security_steps[:2]:
                    required_step(job, step)
                strict = unique([step for step in job['steps'] if step['name'] == security_steps[2]],
                                name + ': strict security step')
                pending = unique([step for step in job['steps'] if step['name'] == security_steps[3]],
                                 name + ': pending security step')
                outcomes = (strict.get('conclusion'), pending.get('conclusion'))
                require(strict.get('status') == pending.get('status') == 'completed' and
                        outcomes in (('success', 'skipped'), ('skipped', 'success')),
                        name + ': invalid image security decision')
                require(outcomes != ('skipped', 'success') or development,
                        name + ': upstream pending is not authorized')
                indexes = {step_name: next(i for i, step in enumerate(job['steps']) if step['name'] == step_name)
                           for step_name in (scan, *security_steps)}
                require(indexes[scan] < indexes[security_steps[0]] < indexes[security_steps[1]] <
                        indexes[security_steps[2]] and indexes[security_steps[1]] < indexes[security_steps[3]],
                        name + ': image security step order mismatch')
                item['image_security'] = 'strict' if outcomes[0] == 'success' else 'development_pending'
                steps.extend(security_steps[:2])
                steps.append(security_steps[2] if outcomes[0] == 'success' else security_steps[3])
            result.append(item)
        worker = jobs[f'Asset Worker Build & Scan ({arch})']
        for step in ('Build local Core image for Worker profile smoke', 'Run complete Worker Compose profile smoke'):
            required_step(worker, step, 'success' if arch == 'amd64' else 'skipped')
    return result


def strict_checkout_logs(raw, jobs, checkout):
    results = []
    with archive_members(raw) as archive:
        for name, job in jobs.items():
            required_step(job, 'Checkout')
            per_step = re.compile(re.escape(name) + r'/[0-9]+_Checkout\.txt\Z')
            matches = [member for member in archive.namelist() if per_step.fullmatch(member)]
            if not matches:
                combined = re.compile(r'[0-9]+_' + re.escape(name) + r'\.txt\Z')
                matches = [member for member in archive.namelist() if combined.fullmatch(member)]
            member = unique(matches, name + ': exact checkout log')
            text = archive.read(member).decode('utf-8')
            shas = re.findall(r'\[command\][^\r\n]*git log -1 --format=%H\r?\n[^\r\n]*?\s([0-9a-f]{40})\s*(?:\r?\n|\Z)', text)
            require(shas == [checkout], name + ': checkout log mismatch')
            results.append({'job': name, 'id': job['id'], 'member': member, 'checkout_sha': checkout})
    return results


def pr_checkout_prefixes(raw, jobs, checkout):
    """Extract bounded combined-log prefixes ending at the unique checkout SHA line."""
    pattern = re.compile(rb'\[command\][^\r\n]*git log -1 --format=%H\r?\n'
                         rb'[^\r\n]*?[^\S\r\n]([0-9a-f]{40})[^\S\r\n]*\r?\n')
    prefixes = {}
    with archive_members(raw) as archive:
        for name, job in jobs.items():
            job_id = job['id']
            require(type(job_id) is int and job_id > 0, name + ': invalid job ID')
            combined = re.compile(r'[0-9]+_' + re.escape(name) + r'\.txt\Z')
            member = unique([entry for entry in archive.namelist() if combined.fullmatch(entry)],
                            name + ': exact combined log')
            with archive.open(member) as log:
                initial = log.read(256 * 1024)
            matches = list(pattern.finditer(initial))
            require(len(matches) == 1 and matches[0].group(1).decode('ascii') == checkout,
                    name + ': combined checkout log mismatch')
            prefixes[job_id] = initial[:matches[0].end()]
    return prefixes


def verify_pr_checkout_prefixes(raw, jobs, checkout, observation):
    prefixes = pr_checkout_prefixes(raw, jobs, checkout)
    for job_id, prefix in prefixes.items():
        require((observation / ('checkout-log-' + str(job_id) + '.txt')).read_bytes() == prefix,
                'authenticated checkout log mismatch')
    return sorted(prefixes)


# Frozen to preserve existing upstream capture and authentication receipt identities.
def verify_postgres(inventory, archive_raw):
    groups = inventory['groups']
    require(len(groups) == 22, 'PostgreSQL group inventory mismatch')
    expected = {f'{index:03d}.{suffix}' for index in range(1, len(groups) + 1)
                for suffix in ('jsonl', 'stderr', 'summary.json')}
    results = []
    with archive_members(archive_raw) as archive:
        require(set(archive.namelist()) == expected, 'PostgreSQL archive inventory mismatch')
        for index, group in enumerate(groups, 1):
            result = replay(archive.read(f'{index:03d}.jsonl'), group)
            summary = json.loads(archive.read(f'{index:03d}.summary.json'))
            require(summary.get('exit') == 0 and not summary.get('errors') and not result['errors'],
                    'PostgreSQL group failed')
            require(all(summary.get(key) == value for key, value in result.items()),
                    'PostgreSQL group summary mismatch')
            results.append(result)
    require(sum(result['tests'] for result in results) == 531, 'PostgreSQL root count mismatch')
    require(sum(result['required'] for result in results) == 900, 'PostgreSQL required count mismatch')
    for key in ('required_missing', 'required_skipped', 'required_failed', 'optional_skips'):
        require(sum(result[key] for result in results) == 0, 'PostgreSQL evidence not complete')
    return results


def validate_job_inventory(jobs):
    names = {job['name'] for job in jobs}
    historical = (JOB_NAMES, JOB_NAMES | {'Scanner Definitions'},
                  JOB_NAMES | {'Scanner Definitions'} | SHARD_NAMES,
                  JOB_NAMES | {'Scanner Definitions'} | SHARD_NAMES | BACKEND_NAMES)
    allowed = historical + tuple(names | {ci_attempt.GATE} for names in historical)
    require(names in allowed and len(jobs) == len(names) == len({job['id'] for job in jobs}),
            'source job inventory mismatch')
    validate_successful_postgres_jobs(jobs)
    if BACKEND_NAMES.issubset(names):
        validate_successful_backend_jobs(jobs)
    scanner = next((job for job in jobs if job['name'] == 'Scanner Definitions'), None)
    if scanner and scanner['status'] == 'completed' and scanner['conclusion'] == 'success':
        required_step(scanner, 'Checkout')
        required_step(scanner, 'Select signed scanner definitions')


def validate_successful_postgres_jobs(jobs):
    by_name = {job['name']: job for job in jobs}
    if not SHARD_NAMES.intersection(by_name):
        return
    for name in SHARD_NAMES:
        job = by_name.get(name)
        if job and job['status'] == 'completed' and job['conclusion'] == 'success':
            for step in ('Run required PostgreSQL inventory', 'Upload required PostgreSQL shard evidence'):
                required_step(job, step)
            if name == 'PostgreSQL Shard 1':
                for step in ('Test required PostgreSQL runner protocol',
                             'Run PostgreSQL backup and restore round-trip'):
                    required_step(job, step)
    aggregate = by_name.get('PostgreSQL Migration Parity')
    if aggregate and aggregate['status'] == 'completed' and aggregate['conclusion'] == 'success':
        for step in ('Verify required PostgreSQL shards', 'Upload required PostgreSQL evidence'):
            required_step(aggregate, step)


def validate_successful_backend_jobs(jobs):
    for job in jobs:
        if job['name'] in BACKEND_STEPS and job['status'] == 'completed' and job['conclusion'] == 'success':
            for step in BACKEND_STEPS[job['name']]:
                required_step(job, step)


def workflow_has_backend_shards(workflow):
    declarations = re.findall(rb'(?m)^  backend-(?:full|race|backupasset|[A-Za-z0-9_-]+):\s*$', workflow)
    expected = [b'  backend-backupasset:', b'  backend-full:', b'  backend-race:']
    require(not declarations or sorted(item.strip() for item in declarations) ==
            [item.strip() for item in expected], 'invalid backend job declarations')
    require(not declarations or workflow_has_shards(workflow), 'backend jobs missing PostgreSQL shards')
    return bool(declarations)


def workflow_has_shards(workflow):
    declarations = re.findall(rb'(?m)^  postgres-shard-([A-Za-z0-9_-]+):\s*$', workflow)
    require(not declarations or sorted(declarations) == [b'1', b'2', b'3'],
            'invalid PostgreSQL shard declarations')
    require(not declarations or workflow_has_scanner(workflow), 'sharded workflow missing scanner')
    return bool(declarations)


def workflow_has_scanner(workflow):
    declarations = re.findall(rb'(?m)^  scanner-definitions:\s*$', workflow)
    require(len(declarations) <= 1, 'duplicate scanner job declaration')
    return bool(declarations)


def validate_workflow_jobs(workflow, jobs):
    validate_job_inventory(jobs)
    expected = JOB_NAMES | ({'Scanner Definitions'} if workflow_has_scanner(workflow) else set())
    if workflow_has_shards(workflow):
        expected |= SHARD_NAMES
    if workflow_has_backend_shards(workflow):
        expected |= BACKEND_NAMES
    if ci_attempt.has_gate(workflow):
        expected.add(ci_attempt.GATE)
    require({job['name'] for job in jobs} == expected, 'source jobs differ from authenticated workflow')


def validate_metadata_scanner(workflow, jobs):
    matches = [job for job in jobs if job['name'] == 'Scanner Definitions']
    if workflow_has_scanner(workflow):
        require(len(matches) == 1 and matches[0]['status'] == 'completed' and
                matches[0]['conclusion'] == 'skipped',
                'metadata scanner job was not skipped')
    else:
        require(not matches, 'unexpected metadata scanner job')
    sharded = workflow_has_shards(workflow)
    for name in SHARD_NAMES:
        matches = [job for job in jobs if job['name'] == name]
        if sharded:
            require(len(matches) == 1 and matches[0]['status'] == 'completed' and
                    matches[0]['conclusion'] == 'skipped', 'metadata shard job was not skipped')
        else:
            require(not matches, 'unexpected metadata shard job')
    backend_sharded = workflow_has_backend_shards(workflow)
    for name in BACKEND_NAMES:
        matches = [job for job in jobs if job['name'] == name]
        if backend_sharded:
            require(len(matches) == 1 and matches[0]['status'] == 'completed' and
                    matches[0]['conclusion'] == 'skipped', 'metadata backend job was not skipped')
        else:
            require(not matches, 'unexpected metadata backend job')


def validate_run_jobs(context, run, jobs):
    source = context['source']
    require(run['id'] == source['run_id'] and run['run_attempt'] == source['attempt'] and
            run['event'] == source['event'] and run['head_sha'] == source['head_sha'] and
            run['head_branch'] == source['branch'] and run['path'] == '.github/workflows/ci.yml',
            'source run identity mismatch')
    for field in ('repository', 'head_repository'):
        require(run[field]['id'] == context['repository_id'] and
                run[field]['full_name'] == context['repository'], 'source repository mismatch')
    require(run['status'] == 'completed' and run['conclusion'] == 'success', 'source run unsuccessful')
    validate_job_inventory(jobs)
    for job in jobs:
        validate_attempt_window(run, job)
        require(job['run_id'] == source['run_id'] and job['run_attempt'] == source['attempt'] and
                job['head_sha'] == source['head_sha'] and job['status'] == 'completed' and
                job['conclusion'] == 'success', 'source job identity or outcome mismatch')
    return {job['name']: job for job in jobs}


def validate_live_run(context, run):
    if not isinstance(run, dict):
        raise IntegrityError('invalid source run')
    spec = context['source']
    if (run.get('id') != spec['run_id'] or run.get('run_attempt') != spec['attempt'] or
            run.get('event') != spec['event'] or run.get('head_sha') != spec['head_sha'] or
            run.get('head_branch') != spec['branch'] or run.get('path') != '.github/workflows/ci.yml' or
            any(not isinstance(run.get(field), dict) or run[field].get('id') != context['repository_id'] or
                run[field].get('full_name') != context['repository'] for field in ('repository', 'head_repository'))):
        raise StaleError('source run identity changed')
    status, conclusion = run.get('status'), run.get('conclusion')
    if status == 'completed':
        if not isinstance(conclusion, str) or not conclusion:
            raise IntegrityError('invalid source run conclusion')
        if conclusion != 'success':
            raise RemoteFailure('source run failed')
    elif status in ('queued', 'in_progress', 'waiting', 'pending', 'requested') and conclusion is None:
        raise Pending('source run pending')
    else:
        raise IntegrityError('invalid source run status')


def validate_live_jobs(context, run, jobs, artifacts, *, workflow=None):
    """Classify live status without changing the strict offline selector."""
    try:
        validate_job_inventory(jobs)
        by_name = {job['name']: job for job in jobs}
        pending_jobs = set()
        gate_pending = workflow is not None and ci_attempt.has_gate(workflow) and ci_attempt.GATE not in by_name
        for job in jobs:
            validate_attempt_window(run, job)
            require(type(job['id']) is int and job['id'] > 0 and type(job['run_id']) is int and
                    type(job['run_attempt']) is int and job['run_id'] == run['id'] and
                    job['run_attempt'] == run['run_attempt'] and job['head_sha'] == run['head_sha'],
                    'source job identity mismatch')
            status, conclusion = job['status'], job['conclusion']
            if status == 'completed':
                require(isinstance(conclusion, str) and conclusion, 'invalid job conclusion')
                if conclusion != 'success':
                    raise RemoteFailure('source job failed')
            else:
                require(status in ('queued', 'in_progress', 'waiting', 'pending', 'requested') and
                        conclusion is None, 'invalid job status')
                pending_jobs.add(job['name'])
        required = [(f"ci-event-{run['id']}-{run['run_attempt']}", 'CI Event Classification', 'Upload CI event record'),
                    ('required-postgres-evidence', 'PostgreSQL Migration Parity', 'Upload required PostgreSQL evidence'),
                    ('asset-worker-profile-signing-evidence-amd64', 'Asset Worker Build & Scan (amd64)',
                     'Upload Worker profile signing evidence')]
        required.extend((name, producer, UPLOAD_STEPS[producer]) for name, (producer, _) in ARTIFACTS.items())
        pending = False
        for name, producer, step_name in required:
            job = by_name[producer]
            steps = [step for step in job['steps'] if step['name'] == step_name]
            require(len(steps) == 1, 'upload step missing or ambiguous')
            step = steps[0]
            if step['status'] == 'completed':
                require(isinstance(step['conclusion'], str) and step['conclusion'], 'invalid upload conclusion')
                if step['conclusion'] != 'success':
                    raise RemoteFailure('source upload failed')
                select_attempt_artifact(artifacts, jobs, run, run['run_attempt'], name, producer, step_name,
                                        repository_id=context['repository_id'])
            else:
                require(step['status'] in ('queued', 'in_progress', 'waiting', 'pending', 'requested') and
                        step['conclusion'] is None, 'invalid upload status')
                start = _time(job['started_at'])
                end = _time(job['completed_at']) if job['status'] == 'completed' else None
                candidate, _ = _select_window_artifact(artifacts, run, name, context['repository_id'], start, end)
                require(type(candidate['id']) is int and candidate['id'] > 0, 'invalid artifact id')
                pending = True
            if producer in pending_jobs:
                pending = True
                pending_jobs.remove(producer)
        if ci_attempt.GATE in pending_jobs:
            pending_jobs.remove(ci_attempt.GATE)
            pending = True
        pending = pending or gate_pending
        if 'Scanner Definitions' in pending_jobs:
            pending_jobs.remove('Scanner Definitions')
            pending_jobs.difference_update({'Docker Build (amd64)', 'Docker Build (arm64)'})
            pending = True
        if SHARD_NAMES.intersection(pending_jobs):
            pending_jobs.difference_update(SHARD_NAMES)
            pending = True
        if BACKEND_NAMES.intersection(pending_jobs):
            pending_jobs.difference_update(BACKEND_NAMES | {'Backend Test & Build'})
            pending = True
        elif BACKEND_NAMES.issubset(by_name) and 'Backend Test & Build' in pending_jobs:
            pending_jobs.remove('Backend Test & Build')
            pending = True
        require(not pending_jobs, 'non-producer job pending')
        if pending:
            raise Pending('source producer pending')
    except (KeyError, TypeError, ValueError, RuntimeError) as exc:
        failure = IntegrityError('invalid live source provenance')
        failure.operation = 'source provenance'
        raise failure from exc


def validate_source_record(context, record, classifier):
    record = classifier.validate_record(record)
    source = context['source']
    require(record['repository'] == context['repository'] and
            record['repository_id'] == context['repository_id'] and
            record['run_id'] == source['run_id'] and record['run_attempt'] == source['attempt'] and
            record['event_name'] == source['event'] and record['mode'] == 'source' and
            record['checkout_sha'] == source['checkout_sha'] and
            record['checkout_tree'] == source['checkout_tree'], 'source record identity mismatch')
    pr = context['pr']
    if pr is None:
        require(record['pull_request'] is None and record['event_ref'] == 'refs/heads/' + source['branch'],
                'source push record mismatch')
    else:
        expected = {'number': pr['number'], 'merged': False, 'merge_sha': pr['merge_sha']}
        for side in ('head', 'base'):
            expected.update({side + '_repo_id': context['repository_id'],
                             side + '_repo': context['repository'], side + '_ref': pr[side + '_ref'],
                             side + '_sha': pr[side + '_sha']})
        require(record['pull_request'] == expected and
                record['event_ref'] == 'refs/pull/' + str(pr['number']) + '/merge',
                'source pull request record mismatch')
    return record

def validate_checkout_commit(context, commit):
    source = context['source']
    require(commit['sha'] == source['checkout_sha'] and commit['tree']['sha'] == source['checkout_tree'],
            'checkout commit mismatch')
    if context['pr'] is not None:
        require([parent['sha'] for parent in commit['parents']] ==
                [context['pr']['base_sha'], context['pr']['head_sha']], 'checkout parent mismatch')



def verify_browser_artifact(name, archive_raw, checkout):
    _, members = ARTIFACTS[name]
    results = []
    with archive_members(archive_raw) as archive:
        for member, (config, count, nested) in members.items():
            require(member in archive.namelist(), 'browser evidence member missing')
            result = assert_summary(json.loads(archive.read(member)), config, count, nested, checkout)
            result.update(artifact=name, member=member)
            results.append(result)
    return results


def collect_source(context, case, client, profile_verifier, *, imported_logs=None):
    """Preserve the declared successful source attempt and its authenticated inputs."""
    source = context['source']
    run_id, attempt = source['run_id'], source['attempt']
    prefix = 'repos/' + context['repository'] + '/'
    observation = client.observation

    def api(name, path, paginate=False):
        return client.rest(name, prefix + path, paginate=paginate)

    def contents(path, sha, name):
        obj = api(name + '.api.json', 'contents/' + path + '?ref=' + sha)
        require(obj.get('encoding') == 'base64' and isinstance(obj.get('content'), str), 'contents unavailable')
        raw = base64.b64decode(''.join(obj['content'].split()), validate=True)
        blob = hashlib.sha1(b'blob ' + str(len(raw)).encode('ascii') + b'\0' + raw).hexdigest()
        require(blob == obj.get('sha'), 'content blob mismatch')
        publish_bytes(observation / name, raw)
        return blob

    run = api('run.json', f'actions/runs/{run_id}')
    validate_live_run(context, run)
    job_pages = api('jobs.json', f'actions/runs/{run_id}/attempts/{attempt}/jobs?per_page=100', True)
    artifact_pages = api('artifacts.json', f'actions/runs/{run_id}/artifacts?per_page=100', True)
    try:
        jobs = [job for page in job_pages for job in page['jobs']]
        artifacts = [item for page in artifact_pages for item in page['artifacts']]
        require(job_pages and all(page['total_count'] == len(jobs) for page in job_pages), 'incomplete job pages')
        require(artifact_pages and all(page['total_count'] == len(artifacts) for page in artifact_pages) and
                len({item['id'] for item in artifacts}) == len(artifacts), 'incomplete artifact pages')
    except (KeyError, TypeError, ValueError, RuntimeError) as exc:
        failure = IntegrityError('invalid source listing')
        failure.operation = 'source provenance'
        raise failure from exc
    validate_live_jobs(context, run, jobs, artifacts)
    by_name = validate_run_jobs(context, run, jobs)

    from importlib.util import module_from_spec, spec_from_file_location
    classifier_path = __import__('pathlib').Path(__file__).resolve().parent.parent / 'classify-ci-event.py'
    spec = spec_from_file_location('ci_evidence_classifier', classifier_path)
    classifier = module_from_spec(spec)
    spec.loader.exec_module(classifier)

    def artifact(name, producer, step):
        selected, provenance = select_attempt_artifact(artifacts, jobs, run, attempt, name, producer, step,
                                                       repository_id=context['repository_id'])
        return get_artifact(case, client, selected, provenance)

    record_archive = artifact(f'ci-event-{run_id}-{attempt}', 'CI Event Classification', 'Upload CI event record')
    record = validate_source_record(context, classifier.archive_record(record_archive.read_bytes()), classifier)
    publish_bytes(observation / 'record.json', canonical(record))
    commit = api('checkout-commit.json', 'git/commits/' + source['checkout_sha'])
    validate_checkout_commit(context, commit)
    require(contents('.github/workflows/ci.yml', context['workflow_head_sha'], 'workflow.yml') == context['workflow_blob'],
            'workflow input mismatch')
    workflow = (observation / 'workflow.yml').read_bytes()
    validate_workflow_jobs(workflow, jobs)
    if ci_attempt.has_gate(workflow):
        ci_attempt.validate_source(workflow, run, jobs)
    require(contents('.github/workflows/ci.yml', record['workflow_sha'], 'record-workflow.yml') == context['workflow_blob'],
            'record workflow mismatch')
    contents('scripts/required-postgres-tests.json', source['checkout_sha'], 'inventory.json')
    artifact('required-postgres-evidence', 'PostgreSQL Migration Parity', 'Upload required PostgreSQL evidence')
    for name, (producer, _) in ARTIFACTS.items():
        artifact(name, producer, UPLOAD_STEPS[producer])
    profile = artifact('asset-worker-profile-signing-evidence-amd64', 'Asset Worker Build & Scan (amd64)',
                       'Upload Worker profile signing evidence')
    expected = {'manifest.json', 'bundle.tar', 'trust.json', 'runtime-closure-amd64.v1.json',
                'runtime-closure-arm64.v1.json', 'attestations.v1.json', 'receipt.json'}
    directory = observation / 'profile'
    directory.mkdir(mode=0o700)
    _fsync_dir(observation)
    with archive_members(profile.read_bytes()) as archive:
        require(set(archive.namelist()) == expected, 'profile archive inventory mismatch')
        for info in archive.infolist():
            mode = info.external_attr >> 16
            require(not info.is_dir() and not stat.S_ISLNK(mode) and
                    (stat.S_IFMT(mode) == 0 or stat.S_ISREG(mode)), 'profile archive member invalid')
            publish_bytes(directory / info.filename, archive.read(info))
    client.closure_cache = {}
    for arch in ('amd64', 'arm64'):
        path = artifact('asset-worker-runtime-closure-' + arch, 'Asset Worker Runtime Closure (' + arch + ')',
                        'Upload native runtime closure')
        with archive_members(path.read_bytes()) as archive:
            require(archive.namelist() == ['runtime-closure.v1.json'], 'native closure archive mismatch')
            closure = archive.read('runtime-closure.v1.json')
            client.closure_cache[arch] = closure
            publish_bytes(observation / ('native-' + arch + '.json'), closure)
    if imported_logs is None:
        client.download_logs(run_id, attempt)
    else:
        from .capture import import_logs
        path, endpoint, context_sha = imported_logs
        logs, zip_sha = import_logs(path, observation)
        try:
            raw = logs.read_bytes()
            strict_checkout_logs(raw, by_name, source['checkout_sha'])
            prefixes = pr_checkout_prefixes(raw, by_name, source['checkout_sha']) if source['event'] == 'pull_request' else None
        except (RuntimeError, ValueError, KeyError, UnicodeError, zipfile.BadZipFile) as exc:
            raise IntegrityError('invalid attempt logs') from exc
        record = {'schema_version': 1, 'origin': 'local_operator_import', 'endpoint': endpoint,
                  'context_sha256': context_sha, 'zip_sha256': zip_sha}
        if prefixes is not None:
            for job_id, checkout_prefix in prefixes.items():
                remote = client.checkout_log_prefix(job_id, len(checkout_prefix))
                publish_bytes(observation / ('checkout-log-' + str(job_id) + '.txt'), remote)
                if remote != checkout_prefix:
                    raise IntegrityError('authenticated checkout log mismatch')
            record['pr_checkout_job_ids'] = sorted(prefixes)
            # The separate job-log requests can outlast the REST connection's idle lifetime.
            client.close()
        publish_bytes(observation / 'attempt-logs-import.json', canonical(record))
    final = api('final-run.json', f'actions/runs/{run_id}')
    if (any(final.get(key) != run[key] for key in ('id', 'run_attempt', 'head_sha', 'head_branch', 'event',
                                                   'path', 'status', 'conclusion', 'repository', 'head_repository')) or
            final.get('run_started_at') != run.get('run_started_at')):
        raise StaleError('source run changed during capture')
    client.save_links()
    return observation


def verify_source(context, case, observation, profile_verifier, *, closure_cache=None, verifier_sha256=None):
    """Reauthenticate saved original inputs and run the actual Go verifier offline."""
    from importlib.util import module_from_spec, spec_from_file_location
    from pathlib import Path
    from .capture import next_page, verify_saved_contents

    case, observation = Path(case), Path(observation)
    source = context['source']
    run_id, attempt = source['run_id'], source['attempt']
    repo = context['repository']

    def read(name):
        return json.loads((observation / name).read_bytes())

    classifier_path = Path(__file__).resolve().parent.parent / 'classify-ci-event.py'
    spec = spec_from_file_location('ci_evidence_classifier', classifier_path)
    classifier = module_from_spec(spec)
    spec.loader.exec_module(classifier)
    run, final = read('run.json'), read('final-run.json')
    links = read('rest-pagination.json')

    def pages(name, endpoint, key):
        data = read(name)
        require(isinstance(data, list) and data, 'missing listing')
        path = '/repos/' + repo + '/' + endpoint
        for index in range(len(data)):
            entry = unique([item for item in links if item['path'] == path], 'pagination link')
            path = next_page(entry['link'], repo, context['repository_id'])
            require((path is not None) == (index + 1 < len(data)), 'pagination chain mismatch')
        items = [item for page in data for item in page[key]]
        require(all(page['total_count'] == len(items) for page in data) and
                len({item['id'] for item in items}) == len(items), 'listing incomplete')
        return items

    jobs = pages('jobs.json', f'actions/runs/{run_id}/attempts/{attempt}/jobs?per_page=100', 'jobs')
    artifacts = pages('artifacts.json', f'actions/runs/{run_id}/artifacts?per_page=100', 'artifacts')
    by_name = validate_run_jobs(context, run, jobs)
    require(all(final[key] == run[key] for key in ('id', 'run_attempt', 'head_sha', 'head_branch', 'event',
                                                   'path', 'status', 'conclusion', 'repository', 'head_repository')) and
            final.get('run_started_at') == run.get('run_started_at'), 'final source authority mismatch')

    def artifact(name, producer, step):
        selected, provenance = select_attempt_artifact(artifacts, jobs, run, attempt, name, producer, step,
                                                       repository_id=context['repository_id'])
        path = case / 'artifacts' / (str(selected['id']) + '.zip')
        require(not path.is_symlink() and path.is_file(), 'artifact missing')
        raw = path.read_bytes()
        require(selected['digest'] == 'sha256:' + digest(raw), 'artifact digest mismatch')
        stored = json.loads(path.with_suffix('.json').read_bytes())
        require(stored['artifact']['id'] == selected['id'] and stored['artifact']['digest'] == selected['digest'] and
                stored['provenance']['selected_id'] == selected['id'] and
                stored['provenance']['producer']['id'] == provenance['producer']['id'] and
                stored['zip_sha256'] == digest(raw), 'artifact provenance mismatch')
        return raw

    event_raw = artifact(f'ci-event-{run_id}-{attempt}', 'CI Event Classification', 'Upload CI event record')
    record = validate_source_record(context, classifier.archive_record(event_raw), classifier)
    require(record == read('record.json'), 'saved source record mismatch')
    commit = read('checkout-commit.json')
    validate_checkout_commit(context, commit)

    workflow = verify_saved_contents(observation, repo, context['workflow_head_sha'], '.github/workflows/ci.yml',
                                     'workflow.yml', expected_blob=context['workflow_blob'])
    validate_workflow_jobs(workflow, jobs)
    architecture = check_architecture(by_name, workflow, development=development_source(context))
    if workflow_has_scanner(workflow):
        for item in architecture:
            if item['job'].startswith('Docker Build ('):
                for step in ('Require shared scanner definition input', 'Smoke test bundled scanner'):
                    required_step(by_name[item['job']], step)
                    item['steps'].append(step)
    if ci_attempt.has_gate(workflow):
        ci_attempt.validate_source(workflow, run, jobs)
    verify_saved_contents(observation, repo, record['workflow_sha'], '.github/workflows/ci.yml',
                          'record-workflow.yml', expected_blob=context['workflow_blob'])
    # The authenticated workflow owns each inventory; absent declarations retain
    # the fixed counts used by historical workflows.
    lines = workflow.decode('utf-8').splitlines()
    def browser_count(variable, step_name, legacy_count):
        declarations = [i for i, line in enumerate(lines)
                        if re.match(r'^\s*' + variable + r'\b', line)]
        if not declarations:
            return legacy_count
        require(len(declarations) == 1, 'duplicate browser inventory declaration')
        index = declarations[0]
        match = re.fullmatch(r"          " + variable + r": '([1-9][0-9]*)'", lines[index])
        require(match is not None, 'invalid browser inventory declaration')
        steps = [i for i, line in enumerate(lines) if line == '      - name: ' + step_name]
        require(len(steps) == 1, 'browser inventory step mismatch')
        step = steps[0]
        job_lines = [i for i, line in enumerate(lines[:step]) if re.match(r'^  [A-Za-z0-9_-]+:\s*$', line)]
        require(job_lines and lines[job_lines[-1]] == '  frontend:', 'browser inventory job mismatch')
        require(step < index and not any(re.match(r'^ {0,6}\S', line) for line in lines[step + 1:index]),
                'browser inventory step mismatch')
        envs = [i for i in range(step + 1, index) if lines[i] == '        env:']
        require(len(envs) == 1 and not any(re.match(r'^ {0,8}\S', line)
                                            for line in lines[envs[0] + 1:index]),
                'browser inventory env mismatch')
        return int(match.group(1))
    default_browser_count = browser_count('XIRANG_DEFAULT_BROWSER_CASES', 'Run backup-asset Playwright matrix', 87)
    real_browser_count = browser_count('XIRANG_REAL_BROWSER_CASES', 'Run real-backend Playwright lifecycle', 31)
    inventory = json.loads(verify_saved_contents(observation, repo, source['checkout_sha'],
                                               'scripts/required-postgres-tests.json', 'inventory.json'))
    pg_raw = artifact('required-postgres-evidence', 'PostgreSQL Migration Parity', 'Upload required PostgreSQL evidence')
    def verify_inventory():
        from .context import strict_json

        require(isinstance(inventory, dict), 'PostgreSQL inventory is not an object')
        groups = inventory.get('groups')
        require(isinstance(groups, list) and groups, 'PostgreSQL group inventory is empty or invalid')
        roots = paths = 0
        for index, group in enumerate(groups, 1):
            label = f'PostgreSQL group {index:03d}'
            require(isinstance(group, dict), f'{label}: invalid group')
            package, tests = group.get('package'), group.get('tests')
            require(isinstance(package, str) and package.startswith('./') and len(package) > 2,
                    f'{label}: invalid package')
            require(isinstance(tests, list) and tests, f'{label} ({package}): empty or invalid tests')
            for test in tests:
                require(isinstance(test, dict), f'{label} ({package}): invalid test')
                name, required_paths = test.get('name'), test.get('required_paths')
                require(isinstance(name, str) and name and '/' not in name,
                        f'{label} ({package}): invalid test name')
                require(isinstance(required_paths, list) and all(isinstance(path, str) and
                        (path == name or path.startswith(name + '/') and all(path.split('/')))
                        for path in required_paths), f'{label} ({package}): invalid required paths for {name}')
                roots += 1
                paths += len(required_paths)
        if (len(groups), roots, paths) == (22, 531, 900):
            return verify_postgres(inventory, pg_raw)
        expected = {f'{index:03d}.{suffix}' for index in range(1, len(groups) + 1)
                    for suffix in ('jsonl', 'stderr', 'summary.json')}
        results = []
        with archive_members(pg_raw) as archive:
            require(set(archive.namelist()) == expected, 'PostgreSQL archive inventory mismatch')
            for index, group in enumerate(groups, 1):
                result = replay(archive.read(f'{index:03d}.jsonl'), group)
                label = f"PostgreSQL group {index:03d} ({group['package']})"
                try:
                    summary = strict_json(archive.read(f'{index:03d}.summary.json'))
                except ValueError as exc:
                    raise RuntimeError(f'{label}: invalid group summary JSON') from exc
                require(not result['errors'], f"{label}: {'; '.join(result['errors'])}")
                for key in ('required_missing', 'required_skipped', 'required_failed'):
                    require(result[key] == 0, f'{label}: {key} is not zero')
                require(canonical(summary) == canonical(dict(result, exit=0)), f'{label}: group summary mismatch')
                results.append(result)
        require(sum(result['tests'] for result in results) == roots, 'PostgreSQL root count mismatch')
        require(sum(result['required'] for result in results) == paths, 'PostgreSQL required count mismatch')
        return results

    pg = verify_inventory()
    logs_raw = (observation / 'original-logs.zip').read_bytes()
    sidecar = observation / 'attempt-logs-import.json'
    if source['event'] == 'pull_request' and (sidecar.exists() or sidecar.is_symlink()):
        from .context import strict_json
        try:
            checkout_logs = strict_checkout_logs(logs_raw, by_name, source['checkout_sha'])
            provenance = strict_json(sidecar.read_bytes())
            ids = verify_pr_checkout_prefixes(logs_raw, by_name, source['checkout_sha'], observation)
            if provenance.get('pr_checkout_job_ids') != ids:
                raise IntegrityError('checkout proof inventory mismatch')
        except (OSError, RuntimeError, ValueError, KeyError, TypeError, zipfile.BadZipFile) as exc:
            raise IntegrityError('invalid authenticated checkout logs') from exc
    else:
        checkout_logs = strict_checkout_logs(logs_raw, by_name, source['checkout_sha'])
    browsers = []
    closures = {}
    for name, (producer, members) in ARTIFACTS.items():
        raw = artifact(name, producer, UPLOAD_STEPS[producer])
        with archive_members(raw) as archive:
            for member, (config, count, nested) in members.items():
                require(member in archive.namelist(), 'browser evidence member missing')
                if name == 'browser-execution-evidence':
                    if member == 'e2e-default/summary.json':
                        count = default_browser_count
                    elif member == 'e2e-real-backend/summary.json':
                        count = real_browser_count
                result = assert_summary(json.loads(archive.read(member)), config, count, nested, source['checkout_sha'])
                result.update(artifact=name, member=member)
                browsers.append(result)
        if name.startswith('asset-worker-runtime-closure-'):
            arch = name.rsplit('-', 1)[1]
            if closure_cache is not None and arch in closure_cache:
                closure = closure_cache[arch]
            else:
                with archive_members(raw) as archive:
                    require(archive.namelist() == ['runtime-closure.v1.json'], 'native closure archive mismatch')
                    closure = archive.read('runtime-closure.v1.json')
            obj = json.loads(closure)
            require(obj['schema_version'] == 1 and obj['platform'] == 'linux/' + arch and
                    isinstance(obj['files'], list) and obj['files'], 'native closure invalid')
            require((observation / ('native-' + arch + '.json')).read_bytes() == closure, 'native closure mismatch')
            closures[arch] = closure
    profile_raw = artifact('asset-worker-profile-signing-evidence-amd64', 'Asset Worker Build & Scan (amd64)',
                           'Upload Worker profile signing evidence')
    profile = observation / 'profile'
    expected = {'manifest.json', 'bundle.tar', 'trust.json', 'runtime-closure-amd64.v1.json',
                'runtime-closure-arm64.v1.json', 'attestations.v1.json', 'receipt.json'}
    require({entry.name for entry in profile.iterdir()} == expected, 'profile directory mismatch')
    with archive_members(profile_raw) as archive:
        require(set(archive.namelist()) == expected, 'profile archive mismatch')
        for info in archive.infolist():
            path = profile / info.filename
            mode = info.external_attr >> 16
            require(not info.is_dir() and not stat.S_ISLNK(mode) and
                    (stat.S_IFMT(mode) == 0 or stat.S_ISREG(mode)) and not path.is_symlink() and
                    path.is_file() and path.read_bytes() == archive.read(info), 'profile member mismatch')
    for arch in ('amd64', 'arm64'):
        require((profile / ('runtime-closure-' + arch + '.v1.json')).read_bytes() == closures[arch],
                'profile closure mismatch')
    fd = os.open(str(profile_verifier), os.O_RDONLY | getattr(os, 'O_NOFOLLOW', 0))
    try:
        require(stat.S_ISREG(os.fstat(fd).st_mode), 'profile verifier is not a regular file')
        hasher = hashlib.sha256()
        for chunk in iter(lambda: os.read(fd, 1024 * 1024), b''):
            hasher.update(chunk)
        if verifier_sha256 is not None:
            require(hasher.hexdigest() == verifier_sha256, 'profile verifier changed')
        result = subprocess.run(['/proc/self/fd/' + str(fd), str(profile), str(observation / 'native-amd64.json'),
                                 str(observation / 'native-arm64.json'), repo, str(run_id), str(attempt),
                                 source['checkout_sha']], stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                                close_fds=True, pass_fds=(fd,), timeout=300)
    finally:
        os.close(fd)
    require(result.returncode == 0, 'profile verifier rejected evidence')
    profile_result = json.loads(result.stdout)
    return {'jobs': len(jobs), 'pg_groups': len(pg), 'checkout_logs': checkout_logs,
            'architecture': architecture, 'browser_summaries': browsers, 'profile': profile_result}
