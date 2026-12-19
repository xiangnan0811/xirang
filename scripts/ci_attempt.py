#!/usr/bin/env python3
"""Validate authenticated CI workflow attempts using only the standard library."""
import datetime
import json
import re
import sys

GATE = 'CI Complete'

# Stable display names are the API contract, including matrix expansion.
_NAMES = {
    'pr-title': 'PR Title', 'classify': 'CI Event Classification',
    'backend': 'Backend Test & Build', 'backend-full': 'Backend Full Test & Build',
    'backend-race': 'Backend Race', 'backend-backupasset': 'Backend Backup Asset',
    'postgres-migration': 'PostgreSQL Migration Parity',
    'postgres-shard-1': 'PostgreSQL Shard 1', 'postgres-shard-2': 'PostgreSQL Shard 2',
    'postgres-shard-3': 'PostgreSQL Shard 3', 'cron-backup': 'Isolated Cron Backup Roundtrip',
    'frontend': 'Frontend Test & Build', 'account-recovery': 'Account Recovery Browser Acceptance',
    'walkthrough': 'Complete Browser Walkthrough', 'scanner-definitions': 'Scanner Definitions',
    'docker-build': 'Docker Build', 'asset-worker-closure': 'Asset Worker Runtime Closure',
    'asset-worker': 'Asset Worker Build & Scan', 'doc-freshness': 'Doc Freshness Check',
    'migration-utc-safety': 'Migration UTC Safety', 'ci-complete': GATE,
}
_MATRIX = {'docker-build', 'asset-worker-closure', 'asset-worker'}
_VERIFIERS = ('Backend Test & Build', 'Frontend Test & Build', 'Doc Freshness Check')
_VERIFIER_KEYS = {'Backend Test & Build': 'backend', 'Frontend Test & Build': 'frontend',
                  'Doc Freshness Check': 'doc-freshness'}
_METADATA_STEPS = ('Checkout metadata verifier', 'Verify source check')
_IMAGE_POLICY = ('Evaluate image security', 'Record image security evidence',
                 'Confirm strict image security', 'Report upstream pending')
_IMAGE_SCANS = {'docker-build': 'Scan local Core image', 'asset-worker': 'Scan local Worker image'}


def _require(condition, message):
    if not condition:
        raise ValueError(message)


def _positive(value):
    return type(value) is int and value > 0


def _time(value):
    _require(isinstance(value, str) and re.fullmatch(r'\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d+)?Z', value), 'invalid UTC timestamp')
    try:
        return datetime.datetime.fromisoformat(value[:-1] + '+00:00')
    except ValueError as exc:
        raise ValueError('invalid UTC timestamp') from exc


def _identity(run, job):
    _require(isinstance(run, dict) and isinstance(job, dict), 'invalid run or job')
    _require(_positive(run.get('id')) and _positive(run.get('run_attempt')) and _positive(job.get('id')),
             'invalid run or job identity')
    _require(job.get('run_id') == run['id'] and type(job.get('run_id')) is int and
             job.get('run_attempt') == run['run_attempt'] and type(job.get('run_attempt')) is int,
             'job attempt identity mismatch')
    sha = run.get('head_sha')
    _require(isinstance(sha, str) and re.fullmatch(r'[0-9a-f]{40}', sha) and job.get('head_sha') == sha,
             'job head mismatch')


def validate_execution(run, job):
    _identity(run, job)
    started = _time(run.get('run_started_at'))
    job_started = _time(job.get('started_at'))
    job_ended = _time(job.get('completed_at'))
    _require(started <= job_started <= job_ended, 'job execution outside current attempt')
    if run.get('status') == 'completed' and 'updated_at' in run:
        _require(job_ended <= _time(run['updated_at']), 'job ended after workflow completion')
    _require(job.get('status') == 'completed' and job.get('conclusion') == 'success', 'job did not succeed')


def _workflow(workflow):
    if isinstance(workflow, bytes):
        try:
            workflow = workflow.decode('utf-8')
        except UnicodeDecodeError as exc:
            raise ValueError('workflow is not UTF-8') from exc
    _require(isinstance(workflow, str), 'workflow must be bytes or text')
    match = re.search(r'(?m)^jobs:\s*$', workflow)
    _require(match is not None and len(re.findall(r'(?m)^jobs:\s*$', workflow)) == 1, 'invalid jobs declaration')
    section = workflow[match.end():]
    _require(not re.search(r'(?m)^[^\s#]', section), 'unexpected content after workflow jobs')
    lines = list(re.finditer(r'(?m)^ {1,3}[^ \t#\r\n][^\r\n]*', section))
    for line in lines:
        _require(re.fullmatch(r'  [A-Za-z0-9_-]+:[ \t]*', line.group()), 'malformed workflow job declaration')
    declarations = list(re.finditer(r'(?m)^  ([A-Za-z0-9_-]+):[ \t]*$', section))
    _require(declarations, 'missing workflow jobs')
    jobs = {}
    for i, declaration in enumerate(declarations):
        key = declaration.group(1)
        _require(key in _NAMES and key not in jobs, 'unknown or duplicate workflow job: ' + key)
        block = section[declaration.end():declarations[i + 1].start() if i + 1 < len(declarations) else len(section)]
        name = re.findall(r'(?m)^    name: (.+?)\s*$', block)
        _require(len(name) == 1, 'invalid job name: ' + key)
        raw_name = name[0]
        expected = _NAMES[key]
        if '${{' in raw_name:
            _require(("|| '" + expected + "'") in raw_name or raw_name == expected + ' (${{ matrix.arch }})',
                     'unexpected job expression: ' + key)
        else:
            _require(raw_name == expected, 'unexpected job name: ' + key)
        matrix = bool(re.search(r'(?m)^      matrix:\s*$', block))
        if matrix:
            _require(key in _MATRIX and '${{ matrix.arch }}' in raw_name, 'unsupported matrix')
            arches = re.findall(r'(?m)^\s+- arch: ([A-Za-z0-9_-]+)\s*$', block)
            if not arches:
                inline = re.findall(r'(?m)^\s+arch: \[([^\]]+)\]\s*$', block)
                if len(inline) == 1:
                    arches = [v.strip().strip("'\"") for v in inline[0].split(',')]
            _require(sorted(arches) == ['amd64', 'arm64'], 'invalid architecture matrix')
            names = [expected + ' (' + arch + ')' for arch in arches]
        else:
            _require('${{ matrix.' not in raw_name, 'missing matrix declaration')
            names = [expected]
        steps = re.findall(r'(?m)^      - name: (.+?)\s*$', block)
        _require(len(steps) == len(set(steps)), 'duplicate workflow step: ' + key)
        jobs[key] = (names, steps, block)
    required = {'backend', 'frontend', 'doc-freshness'}
    _require(required <= jobs.keys(), 'missing required workflow jobs')
    # Published pre-Docker workflows contained these jobs, with migration lint
    # added later. All newer layouts still require Docker evidence.
    pre_docker = {'pr-title', 'backend', 'frontend', 'doc-freshness'}
    _require('docker-build' in jobs or set(jobs) in (pre_docker, pre_docker | {'migration-utc-safety'}),
             'missing required workflow jobs')
    _require(('asset-worker' in jobs) == ('asset-worker-closure' in jobs), 'incomplete worker jobs')
    shards = {'postgres-shard-1', 'postgres-shard-2', 'postgres-shard-3'}
    backends = {'backend-full', 'backend-race', 'backend-backupasset'}
    _require(not shards.intersection(jobs) or shards <= jobs.keys(), 'incomplete PostgreSQL shards')
    _require(not backends.intersection(jobs) or backends <= jobs.keys(), 'incomplete backend shards')
    _require(not backends.intersection(jobs) or shards <= jobs.keys(), 'backend shards without PostgreSQL shards')
    _require(not shards.intersection(jobs) or 'scanner-definitions' in jobs, 'PostgreSQL shards without scanner')
    if 'classify' in jobs:
        _require({'postgres-migration', 'cron-backup', 'account-recovery', 'walkthrough',
                  'asset-worker', 'asset-worker-closure', 'migration-utc-safety'} <= jobs.keys(),
                 'incomplete classified workflow')
        for key in _MATRIX:
            _require(len(jobs[key][0]) == 2, 'classified workflow requires architecture matrix: ' + key)
    if 'ci-complete' in jobs:
        _require({'classify', 'scanner-definitions'} | shards | backends <= jobs.keys(),
                 'incomplete gate workflow')
    for key in ('postgres-shard-2', 'postgres-shard-3'):
        if key in jobs:
            names, steps, block = jobs[key]
            _require(not steps and re.search(r'(?m)^    steps: \*postgres-steps\s*$', block),
                     'invalid PostgreSQL shard steps')
            jobs[key] = (names, jobs['postgres-shard-1'][1], block)
    baseline = {
        'backend': ('Checkout', 'Require successful backend jobs') if backends <= jobs.keys() else
                   ('Checkout', 'Run backend tests', 'Build backend'),
        'frontend': ('Checkout', 'Run frontend check'),
        'doc-freshness': ('Checkout', 'Check doc freshness'),
        'docker-build': ('Checkout', 'Build Docker image'),
        'classify': ('Checkout', 'Classify CI event', 'Upload CI event record'),
        'scanner-definitions': ('Checkout', 'Select signed scanner definitions'),
        'ci-complete': ('Checkout', 'Verify CI completion'),
        'asset-worker-closure': ('Checkout', 'Build native Worker closure image',
                                 'Extract and validate native runtime closure', 'Upload native runtime closure'),
        'asset-worker': ('Checkout', 'Build local Worker image', 'Scan local Worker image'),
        'backend-full': ('Checkout', 'Run backend tests', 'Build backend'),
        'backend-race': ('Checkout', 'Race concurrency-sensitive backend packages'),
        'backend-backupasset': ('Checkout', 'Backup-asset coverage floor', 'Backup-asset load contract'),
        'postgres-shard-1': ('Checkout', 'Run required PostgreSQL inventory', 'Upload required PostgreSQL shard evidence'),
        'postgres-shard-2': ('Checkout', 'Run required PostgreSQL inventory', 'Upload required PostgreSQL shard evidence'),
        'postgres-shard-3': ('Checkout', 'Run required PostgreSQL inventory', 'Upload required PostgreSQL shard evidence'),
    }
    for key, minimum in baseline.items():
        if key in jobs:
            _require(set(minimum) <= set(jobs[key][1]), 'missing critical workflow steps: ' + key)
    if 'classify' in jobs:
        critical = {
            'frontend': ('Check npm vulnerabilities', 'Install Playwright browsers', 'Run backup-asset Playwright matrix',
                         'Run real-backend Playwright lifecycle', 'Upload browser execution evidence'),
            'docker-build': ('Scan local Core image', 'Run core-only Compose smoke'),
            'postgres-migration': (('Require successful PostgreSQL shards', 'Verify required PostgreSQL shards',
                                    'Upload required PostgreSQL evidence') if shards <= jobs.keys() else
                                   ('Run required PostgreSQL inventory', 'Upload required PostgreSQL evidence',
                                    'Run PostgreSQL backup and restore round-trip')),
            'cron-backup': ('Run isolated SQLite and PostgreSQL cron roundtrip',),
            'account-recovery': ('Run safe account recovery acceptance', 'Upload safe account recovery counts'),
            'walkthrough': ('Execute all walkthrough scenarios', 'Compile walkthrough evidence',
                            'Execute Docker and history state scenarios', 'Compile Docker and history state evidence',
                            'Upload walkthrough and state evidence'),
            'migration-utc-safety': ('Lint migrations for UTC regression patterns',),
        }
        if 'scanner-definitions' in jobs:
            critical['docker-build'] += ('Require shared scanner definition input', 'Smoke test bundled scanner')
        for key, minimum in critical.items():
            _require(set(minimum) <= set(jobs[key][1]), 'missing critical workflow steps: ' + key)
    return jobs


def _image_policy(declarations):
    declared = [step for _, steps, _ in declarations.values() for step in steps]
    if not any(step in declared for step in _IMAGE_POLICY):
        blocks = '\n'.join(block for _, _, block in declarations.values())
        _require('scripts/image-security.py' not in blocks and
                 not re.search(r'\bid:\s*image-policy\b|trivy-image\.json', blocks),
                 'incomplete image security workflow declarations')
        return False
    _require(all(declared.count(step) == 2 for step in _IMAGE_POLICY),
             'invalid image security workflow declarations')
    for key, scan in _IMAGE_SCANS.items():
        _require(key in declarations, 'missing image security workflow job: ' + key)
        steps = declarations[key][1]
        _require(all(step in steps for step in (scan, *_IMAGE_POLICY)),
                 'incomplete image security workflow steps: ' + key)
        positions = [steps.index(step) for step in (scan, *_IMAGE_POLICY)]
        _require(positions[0] < positions[1] < positions[2] < positions[3] and
                 positions[2] < positions[4], 'image security workflow step order mismatch: ' + key)
    return True


def _image_decision(job, scan, run):
    for name in (scan, *_IMAGE_POLICY[:2]):
        _step(job, name)
    steps = job['steps']
    markers = []
    for name in _IMAGE_POLICY[2:]:
        matches = [step for step in steps if isinstance(step, dict) and step.get('name') == name]
        _require(len(matches) == 1 and matches[0].get('status') == 'completed',
                 str(job.get('name')) + ': missing or incomplete image security decision ' + name)
        markers.append(matches[0])
    outcomes = tuple(step.get('conclusion') for step in markers)
    _require(outcomes in (('success', 'skipped'), ('skipped', 'success')),
             str(job.get('name')) + ': invalid image security decision')
    branch = run.get('head_branch')
    _require(not (run.get('event') == 'pull_request' and isinstance(branch, str) and
                  branch.startswith('release-please--') and outcomes[1] == 'success'),
             str(job.get('name')) + ': release PR requires strict image security')
    positions = [next(i for i, step in enumerate(steps) if isinstance(step, dict) and step.get('name') == name)
                 for name in (scan, *_IMAGE_POLICY)]
    _require(positions[0] < positions[1] < positions[2] < positions[3] and positions[2] < positions[4],
             str(job.get('name')) + ': image security step order mismatch')


def _historical_empty_steps(declarations, run, jobs, details):
    historical = {'pr-title', 'backend', 'frontend', 'doc-freshness'}
    _require(set(declarations) in (historical, historical | {'migration-utc-safety'}) and
             run.get('event') == 'push', 'empty steps require a historical push workflow')
    _require(isinstance(details, list), 'missing independent job details')
    independent = _index(details)
    _require(set(independent) == set(jobs), 'job detail inventory mismatch')
    fields = ('id', 'name', 'run_id', 'run_attempt', 'head_sha', 'status', 'conclusion',
              'started_at', 'completed_at', 'steps')
    for name, job in jobs.items():
        detail = independent[name]
        _require(all(field in job and field in detail and type(job[field]) is type(detail[field]) and
                     job[field] == detail[field] for field in fields), 'job detail mismatch: ' + name)
    for key, (_, steps, block) in declarations.items():
        # Only the PR title job and the two non-blocking coverage uploads had
        # conditions in these layouts. Other conditional execution cannot be
        # proven by a successful job result without individual step results.
        step_blocks = re.split(r'(?m)^      - name: (.+?)\s*$', block)
        _require(len(step_blocks) == 1 + 2 * len(steps), 'invalid historical steps')
        _require(not re.search(r'(?m)^      - (?!name: )', block), 'unnamed historical step')
        header = step_blocks[0]
        controls = re.findall(r'(?m)^[ \t]*(?:-[ \t]*)?(?:if|continue-on-error):[^\n]*', header)
        expected = ["    if: github.event_name == 'pull_request'"] if key == 'pr-title' else []
        _require(controls == expected, 'conditional historical job: ' + key)
        for index in range(1, len(step_blocks), 2):
            step, body = step_blocks[index:index + 2]
            controls = re.findall(r'(?m)^[ \t]*(?:-[ \t]*)?(?:if|continue-on-error):[^\n]*', body)
            allowed = {'backend': 'Upload backend coverage', 'frontend': 'Upload frontend coverage'}
            if allowed.get(key) == step:
                _require(controls in ([], ['        if: always()', '        continue-on-error: true']),
                         'invalid historical coverage conditions')
            else:
                _require(not controls, 'conditional historical step: ' + step)
    if 'migration-utc-safety' in declarations:
        _require({'Checkout', 'Lint migrations for UTC regression patterns'} <= set(declarations['migration-utc-safety'][1]),
                 'missing historical migration steps')


def has_gate(workflow):
    if isinstance(workflow, bytes):
        marker = b'ci-complete:'
    elif isinstance(workflow, str):
        marker = 'ci-complete:'
    else:
        raise ValueError('workflow must be bytes or text')
    return marker in workflow and 'ci-complete' in _workflow(workflow)


def _step(job, name, conclusion='success'):
    steps = job.get('steps')
    _require(isinstance(steps, list), 'missing job steps: ' + str(job.get('name')))
    matches = [s for s in steps if isinstance(s, dict) and s.get('name') == name]
    _require(len(matches) == 1 and matches[0].get('status') == 'completed' and
             matches[0].get('conclusion') == conclusion,
             str(job.get('name')) + ': missing or unsuccessful step ' + name)


def _index(jobs):
    _require(isinstance(jobs, list), 'jobs must be a list')
    result = {}
    ids = set()
    for job in jobs:
        _require(isinstance(job, dict) and isinstance(job.get('name'), str) and _positive(job.get('id')),
                 'invalid job')
        name = job['name']
        _require(name not in result and job['id'] not in ids, 'duplicate job name or ID')
        result[name] = job
        ids.add(job['id'])
    return result


def _run(run, running_gate):
    _require(isinstance(run, dict), 'invalid run')
    if running_gate:
        _require(run.get('status') == 'in_progress' and run.get('conclusion') is None, 'gate run is not in progress')
    else:
        _require(run.get('status') == 'completed' and run.get('conclusion') == 'success', 'run did not succeed')


def _critical(key, names, workflow_jobs):
    # Require every declared execution step except the explicit alternate metadata
    # and cancellation paths. Conditional arch/shard steps are handled by caller.
    return [name for name in names if name not in ('Checkout metadata verifier', 'Verify source check',
                                                    'Reject cancelled backend gate', 'Reject cancelled CI gate')]


def validate_source(workflow, run, jobs, *, running_gate=False, job_details=None):
    declarations = _workflow(workflow)
    image_policy = _image_policy(declarations)
    _run(run, running_gate)
    actual = _index(jobs)
    expected = {name for names, _, _ in declarations.values() for name in names}
    if running_gate:
        _require('ci-complete' in declarations, 'running gate absent from workflow')
        _require(set(actual) in (expected, expected - {GATE}), 'source job inventory mismatch')
    else:
        _require(set(actual) == expected, 'source job inventory mismatch')
    historical = set(declarations) in ({'pr-title', 'backend', 'frontend', 'doc-freshness'},
                                       {'pr-title', 'backend', 'frontend', 'doc-freshness', 'migration-utc-safety'})
    empty_steps = bool(actual) and all(isinstance(job.get('steps'), list) and not job['steps'] for job in actual.values())
    if empty_steps:
        _require(not running_gate, 'empty steps cannot prove a running gate')
        _historical_empty_steps(declarations, run, actual, job_details)
    elif historical:
        _require(all(isinstance(job.get('steps'), list) and
                     (job['steps'] or (name == _NAMES['pr-title'] and run.get('event') == 'push'))
                     for name, job in actual.items()), 'incomplete historical steps')
    for key, (names, steps, _) in declarations.items():
        for name in names:
            if key == 'ci-complete' and running_gate:
                if name in actual:
                    _identity(run, actual[name])
                    _require(actual[name].get('status') in ('queued', 'in_progress'), 'gate unexpectedly terminal')
                continue
            job = actual[name]
            if key == 'pr-title' and run.get('event') == 'push':
                _identity(run, job)
                _require(job.get('status') == 'completed' and job.get('conclusion') == 'skipped', 'push PR title was not skipped')
                if historical:
                    started = _time(run.get('run_started_at'))
                    _require(started <= _time(job.get('started_at')) and started <= _time(job.get('completed_at')),
                             'skipped job outside current attempt')
                    if 'updated_at' in run:
                        ended = _time(run['updated_at'])
                        _require(_time(job['started_at']) <= ended and _time(job['completed_at']) <= ended,
                                 'skipped job after workflow completion')
                continue
            validate_execution(run, job)
            if empty_steps:
                continue
            if image_policy and key in _IMAGE_SCANS:
                _image_decision(job, _IMAGE_SCANS[key], run)
            if name in _VERIFIER_KEYS:
                for step in _METADATA_STEPS:
                    if step in steps:
                        _step(job, step, 'skipped')
            for step in steps if historical else _critical(key, steps, declarations):
                if image_policy and key in _IMAGE_SCANS and step in _IMAGE_POLICY[2:]:
                    continue
                if key in ('postgres-shard-2', 'postgres-shard-3') and step in (
                    'Test required PostgreSQL runner protocol', 'Run PostgreSQL backup and restore round-trip'):
                    continue
                if key == 'asset-worker' and name.endswith('(arm64)') and step in (
                    'Build local Core image for Worker profile smoke', 'Run complete Worker Compose profile smoke',
                    'Upload Worker profile signing evidence'):
                    continue
                _step(job, step)


def validate_metadata(run, jobs, *, workflow, running_gate=False):
    declarations = _workflow(workflow)
    _run(run, running_gate)
    _require(isinstance(jobs, list), 'jobs must be a list')
    required = {'CI Event Classification', *_VERIFIERS}
    if not running_gate:
        required.add(GATE)
    seen = set()
    names = set()
    ids = set()
    for job in jobs:
        _require(isinstance(job, dict) and isinstance(job.get('name'), str) and _positive(job.get('id')),
                 'invalid job')
        name = job['name']
        _require(job['id'] not in ids and name not in names, 'duplicate job name or ID')
        ids.add(job['id'])
        names.add(name)
        _identity(run, job)
        if name in required or name == GATE:
            _require(name not in seen, 'duplicate metadata verifier')
            seen.add(name)
        if name in required:
            validate_execution(run, job)
            if name == 'CI Event Classification':
                for step in ('Checkout', 'Classify CI event', 'Upload CI event record'):
                    _step(job, step)
            elif name in _VERIFIERS:
                for step in _METADATA_STEPS:
                    _step(job, step)
                key = _VERIFIER_KEYS[name]
                for step in _critical(key, declarations[key][1], declarations):
                    _step(job, step, 'skipped')
            else:
                for step in ('Checkout', 'Verify CI completion'):
                    _step(job, step)
        elif name == GATE and running_gate:
            _require(job.get('status') in ('queued', 'in_progress'), 'gate unexpectedly terminal')
        else:
            _require(job.get('status') == 'completed' and job.get('conclusion') == 'skipped',
                     'unexpected executed metadata job: ' + name)
    _require(required <= seen, 'missing metadata job')


def main():
    try:
        data = json.load(sys.stdin)
        validate_source(data['workflow'], data['run'], data['jobs'], job_details=data.get('job_details'))
    except (ValueError, KeyError, TypeError) as exc:
        print(str(exc), file=sys.stderr)
        return 1
    return 0


if __name__ == '__main__':
    sys.exit(main())
