#!/usr/bin/env python3
"""Compare a read-only watch-apk recipe against current Alpine APK indexes."""
import base64
import hashlib
import importlib.util
import io
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile
import urllib.error
import urllib.parse
import urllib.request
import zipfile

ROOT = Path(__file__).resolve().parents[1]
WORKFLOW = 'watch-build-inputs.yml'
ARTIFACT = 'watch-build-inputs-state'
LIMIT = 1024 * 1024
SHA = re.compile(r'[a-f0-9]{40}\Z')
PIN = re.compile(r'[A-Za-z0-9][A-Za-z0-9+_.-]*=[A-Za-z0-9][A-Za-z0-9+_.~-]*\Z')
MISSING = re.compile(r'(amd64|arm64) ([A-Za-z0-9-]+) (v[0-9]+\.[0-9]+) ([^ :]+): available versions: (.*)\Z')

module_spec = importlib.util.spec_from_file_location('build_inputs', Path(__file__).with_name('build-inputs.py'))
bi = importlib.util.module_from_spec(module_spec)
module_spec.loader.exec_module(bi)


class MonitorError(Exception):
    def __init__(self, message, detail=None):
        super().__init__(message)
        self.detail = detail


def require(condition, message):
    if not condition:
        raise MonitorError(message)


def decode(data):
    require(len(data) <= LIMIT, 'data exceeds size limit')
    def unique(pairs):
        result = {}
        for key, value in pairs:
            require(key not in result, 'duplicate JSON key')
            result[key] = value
        return result
    try:
        return json.loads(data, object_pairs_hook=unique, parse_constant=lambda _: (_ for _ in ()).throw(MonitorError('invalid JSON')))
    except (ValueError, UnicodeError, RecursionError) as exc:
        raise MonitorError('invalid JSON') from exc


def bounded(response):
    data = response.read(LIMIT + 1)
    require(len(data) <= LIMIT, 'response exceeds size limit')
    return data


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        return None


class HTTPSRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        require(urllib.parse.urlsplit(newurl).scheme == 'https', 'invalid artifact redirect')
        return super().redirect_request(req, fp, code, msg, headers, newurl)


class API:
    def __init__(self, repository, token):
        require(re.fullmatch(r'[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+', repository) is not None, 'invalid repository')
        require(bool(token), 'missing GitHub token')
        self.prefix = '/repos/' + repository
        self.repository = repository
        self.token = token

    def request(self, path):
        return urllib.request.Request('https://api.github.com' + self.prefix + path, headers={
            'Authorization': 'Bearer ' + self.token,
            'Accept': 'application/vnd.github+json',
            'X-GitHub-Api-Version': '2022-11-28',
        })

    def get(self, path):
        with urllib.request.build_opener(NoRedirect()).open(self.request(path), timeout=30) as response:
            return decode(bounded(response))

    def contents(self, path, sha, optional=False):
        try:
            obj = self.get('/contents/' + path + '?ref=' + sha)
        except urllib.error.HTTPError as exc:
            if optional and exc.code == 404:
                exc.close()
                return None
            raise
        require(isinstance(obj, dict) and obj.get('type') == 'file' and obj.get('encoding') == 'base64', 'invalid candidate file')
        try:
            data = base64.b64decode(obj['content'].replace('\n', ''), validate=True)
        except (KeyError, ValueError, TypeError) as exc:
            raise MonitorError('invalid candidate file') from exc
        require(len(data) <= LIMIT, 'candidate file exceeds size limit')
        return data

    def artifact(self, artifact_id):
        try:
            with urllib.request.build_opener(NoRedirect()).open(self.request('/actions/artifacts/%d/zip' % artifact_id), timeout=30):
                raise MonitorError('artifact did not redirect')
        except urllib.error.HTTPError as exc:
            if exc.code != 302:
                raise
            location = exc.headers.get('Location')
            exc.close()
        require(isinstance(location, str) and urllib.parse.urlsplit(location).scheme == 'https', 'invalid artifact location')
        # A fresh request keeps the GitHub token out of the storage redirect.
        with urllib.request.build_opener(HTTPSRedirect()).open(urllib.request.Request(location), timeout=30) as response:
            return bounded(response)


def previous_state(api, run_id, run_attempt):
    # Bound both response size and API calls, including long inactive periods.
    for page in range(1, 11):
        listing = api.get('/actions/artifacts?name=' + ARTIFACT + '&per_page=30&page=' + str(page))
        require(isinstance(listing, dict) and isinstance(listing.get('artifacts'), list), 'invalid artifact listing')
        artifacts = listing['artifacts']
        for artifact in artifacts:
            if not isinstance(artifact, dict) or artifact.get('expired') or artifact.get('name') != ARTIFACT:
                continue
            source = artifact.get('workflow_run')
            require(isinstance(source, dict) and type(source.get('id')) is int, 'invalid artifact producer')
            same_run = source['id'] == run_id
            if same_run and run_attempt <= 1:
                continue
            run = api.get('/actions/runs/%d' % source['id'])
            require(isinstance(run, dict) and run.get('id') == source['id'], 'invalid artifact producer')
            if (run.get('path') != '.github/workflows/' + WORKFLOW or run.get('head_branch') != 'main' or
                    run.get('event') not in ('schedule', 'workflow_dispatch') or
                    (run.get('head_repository') or {}).get('full_name') != api.repository or
                    (same_run and (run.get('status') != 'in_progress' or run.get('run_attempt') != run_attempt)) or
                    (not same_run and run.get('status') != 'completed')):
                continue
            require(type(artifact.get('id')) is int and isinstance(artifact.get('digest'), str) and re.fullmatch(r'sha256:[0-9a-f]{64}', artifact['digest']), 'invalid artifact identity')
            data = api.artifact(artifact['id'])
            require('sha256:' + hashlib.sha256(data).hexdigest() == artifact['digest'], 'artifact digest mismatch')
            try:
                with zipfile.ZipFile(io.BytesIO(data)) as archive:
                    members = archive.infolist()
                    require(len(members) == 1 and members[0].filename == 'watch-build-inputs-state.json' and members[0].file_size <= LIMIT, 'invalid state artifact')
                    with archive.open(members[0]) as stream:
                        state = decode(bounded(stream))
            except (zipfile.BadZipFile, OSError, EOFError, RuntimeError, NotImplementedError) as exc:
                raise MonitorError('invalid state artifact') from exc
            require(isinstance(state, dict) and set(state) == {'schema_version', 'status'} and state['schema_version'] == 1 and isinstance(state['status'], dict), 'invalid monitor state')
            return state['status']
        if len(artifacts) < 30:
            return None
    raise MonitorError('previous monitor artifact beyond search limit')


def pin_rows(spec, updates):
    require(isinstance(spec, dict) and isinstance(spec.get('profiles'), dict), 'invalid candidate profiles')
    require(updates is None or isinstance(updates, dict), 'invalid refresh selection')
    rows = []
    for role, profile in sorted(spec['profiles'].items()):
        require(isinstance(role, str) and re.fullmatch(r'[A-Za-z0-9-]+', role) and isinstance(profile, dict) and isinstance(profile.get('roots'), list), 'invalid candidate profile')
        for arch in ('amd64', 'arm64'):
            try:
                roots = bi.effective_roots(profile, arch)
            except (bi.InvalidInput, KeyError, TypeError):
                raise MonitorError('invalid candidate profile') from None
            try:
                extra = bi.extra_pins((updates or {}).get(role, []), arch)
            except (bi.InvalidInput, KeyError, TypeError):
                raise MonitorError('Invalid refresh selection', 'Check refresh.json for invalid additional pins.') from None
            for pin in roots + extra:
                require(isinstance(pin, str) and PIN.fullmatch(pin), 'invalid candidate pin')
                rows.append((arch, role, pin))
    require(updates is None or set(updates) <= set(spec['profiles']), 'invalid refresh role')
    return rows


def preflight_error(stderr):
    # Use only recognized diagnostics; never render arbitrary process output.
    index = re.match(r'build-inputs: APKINDEX lookup failure for (v[0-9]{1,4}\.[0-9]{1,4})/(main|community)/(x86_64|aarch64):', stderr)
    if index:
        return MonitorError('Alpine index inaccessible or invalid',
                            'Check the official Alpine index for ' + '/'.join(index.groups()) + '.')
    refresh = re.match(r'build-inputs: (invalid additional pins|duplicate additional pin|additional pin overrides a root) for ([A-Za-z0-9-]{1,64})(?:\n|$)', stderr)
    if refresh:
        return MonitorError('Invalid refresh selection',
                            'Check refresh.json for ' + refresh.group(2) + ': ' + refresh.group(1) + '.')
    unknown = re.match(r'build-inputs: additional pin names unknown package ([A-Za-z0-9-]{1,64}(?: amd64| arm64)?): ([A-Za-z0-9+_.-]{1,128})(?:\n|$)', stderr)
    if unknown:
        return MonitorError('Invalid refresh selection',
                            'Check refresh.json: ' + unknown.group(2) + ' is absent from the retained ' + unknown.group(1) + ' inventory.')
    if stderr.startswith('build-inputs: additional pins contain unknown roles'):
        return MonitorError('Invalid refresh selection', 'Check refresh.json for unrecognized roles.')
    return MonitorError('Preflight failed', 'Check the candidate recipe and run trusted preflight locally for details.')


def notification_status(status):
    if status is None or status.get('kind') == 'error':
        return status
    recipe = status.get('recipe')
    if recipe is not None:
        # State artifacts written before platform-specific pins had no arch field.
        recipe = sorted({(arch, row.get('role'), row.get('pin'))
                         for row in recipe
                         for arch in ([row['arch']] if 'arch' in row else ('amd64', 'arm64'))})
    return {'kind': status.get('kind'), 'recipe': recipe,
            'missing': [{key: row.get(key) for key in ('arch', 'role', 'pin')}
                        for row in status.get('missing', [])]}


def check_candidate(spec_data, updates_data, baseline, run=subprocess.run):
    spec = decode(spec_data)
    updates = decode(updates_data) if updates_data is not None else None
    current = decode((baseline / 'spec.json').read_bytes())
    require(isinstance(spec, dict) and spec.get('bases') == current.get('bases'), 'candidate base images differ from main')
    rows = pin_rows(spec, updates)
    with tempfile.TemporaryDirectory(prefix='watch-build-inputs-') as temp:
        spec_path = Path(temp) / 'spec.json'
        spec_path.write_bytes(spec_data)
        cmd = [sys.executable, str(ROOT / 'scripts/build-inputs.py'), 'preflight', '--spec', str(spec_path)]
        if updates_data is not None:
            updates_path = Path(temp) / 'refresh.json'
            updates_path.write_bytes(updates_data)
            cmd += ['--baseline', str(baseline), '--updates', str(updates_path)]
        result = run(cmd, capture_output=True, text=True, timeout=420)
    missing = {}
    if result.returncode:
        prefix = 'build-inputs: unavailable APK pins:\n'
        if not result.stderr.startswith(prefix):
            raise preflight_error(result.stderr)
        for line in result.stderr[len(prefix):].splitlines():
            match = MISSING.fullmatch(line)
            require(match is not None, 'invalid preflight result')
            arch, role, branch, pin, versions = match.groups()
            require((arch, role, pin) in rows, 'unexpected missing pin')
            missing[(arch, role, pin)] = {'branch': branch, 'versions': sorted(versions.split(', ')) if versions != '(none)' else []}
        require(bool(missing), 'invalid preflight result')
    recipe = [{'arch': arch, 'role': role, 'pin': pin} for arch, role, pin in sorted(set(rows))]
    absent = [{'arch': arch, 'role': role, 'pin': pin, **detail} for (arch, role, pin), detail in sorted(missing.items())]
    return {'kind': 'missing' if missing else 'available', 'recipe': recipe, 'missing': absent}


def render(status, sha, detail=None):
    lines = ['### APK build input monitor', '', 'Watched commit: `' + (sha or 'unavailable') + '`', '', 'Status: **' + status['kind'] + '**', '']
    if detail:
        lines += [detail, '']
    if status.get('reason'):
        lines += [status['reason'], '']
    if status.get('recipe'):
        lines += ['All applicable requested pins are available on each architecture.' if status['kind'] == 'available' else 'Unavailable exact pins:', '']
    if status.get('missing'):
        lines += ['| Architecture | Role | Exact pin | Alpine branch | Available versions |', '| --- | --- | --- | --- | --- |']
        for row in status['missing']:
            lines.append('| {arch} | {role} | `{pin}` | {branch} | {versions} |'.format(**{**row, 'versions': ', '.join(row['versions']) or '(none)'}))
        lines.append('')
    if status.get('recipe'):
        lines += ['Requested pins:', '']
        lines += ['- ' + row['arch'] + ' ' + row['role'] + ': `' + row['pin'] + '`' for row in status['recipe']]
    return '\n'.join(lines) + '\n'


def execute(api, env, run=subprocess.run):
    sha = None
    detail = None
    try:
        try:
            ref = api.get('/git/ref/heads/watch-apk')
        except urllib.error.HTTPError as exc:
            if exc.code == 404:
                exc.close()
                print('watch-apk branch absent; monitor skipped')
                return
            raise
        watched_sha = ref['object']['sha']
        require(isinstance(watched_sha, str) and SHA.fullmatch(watched_sha), 'invalid watched commit')
        sha = watched_sha
        spec = api.contents('deploy/build-inputs/spec.json', sha)
        updates = api.contents('deploy/build-inputs/refresh.json', sha, optional=True)
        status = check_candidate(spec, updates, ROOT / 'deploy/build-inputs', run)
    except (MonitorError, OSError, KeyError, TypeError, subprocess.SubprocessError) as exc:
        status = {'kind': 'error', 'reason': str(exc) if isinstance(exc, MonitorError) else 'GitHub or preflight inaccessible'}
        detail = exc.detail if isinstance(exc, MonitorError) else None
    try:
        prior = previous_state(api, int(env['GITHUB_RUN_ID']), int(env.get('GITHUB_RUN_ATTEMPT', '1')))
    except (MonitorError, OSError, KeyError, TypeError, ValueError) as exc:
        with open(env['GITHUB_STEP_SUMMARY'], 'a', encoding='utf-8') as summary:
            summary.write(render(status, sha, 'Previous monitor state is inaccessible; transition comparison and state saving were skipped.'))
        raise MonitorError('previous monitor state inaccessible') from exc
    with open(env['GITHUB_STEP_SUMMARY'], 'a', encoding='utf-8') as summary:
        summary.write(render(status, sha, detail))
    state = {'schema_version': 1, 'status': status}
    (Path(env['RUNNER_TEMP']) / 'watch-build-inputs-state.json').write_text(json.dumps(state, sort_keys=True, indent=2) + '\n', encoding='utf-8')
    with open(env['GITHUB_OUTPUT'], 'a', encoding='utf-8') as output:
        output.write('active=true\n')
    if notification_status(status) != notification_status(prior):
        level = 'notice' if status['kind'] == 'available' else 'warning'
        print('::' + level + '::APK build input monitor status changed: ' + status['kind'])


def main():
    try:
        execute(API(os.environ['GITHUB_REPOSITORY'], os.environ['GH_TOKEN']), os.environ)
    except (MonitorError, OSError, KeyError, ValueError) as exc:
        print('watch-build-inputs: ' + str(exc), file=sys.stderr)
        return 1
    return 0


if __name__ == '__main__':
    sys.exit(main())
