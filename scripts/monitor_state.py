"""Read bounded, authenticated monitor artifacts from a trusted main workflow."""
import base64
import hashlib
import io
import json
import re
import urllib.error
import urllib.parse
import urllib.request
import zipfile

LIMIT = 1024 * 1024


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


def previous_state(api, run_id, run_attempt, workflow, artifact_name):
    # Bound both response size and API calls, including long inactive periods.
    for page in range(1, 11):
        listing = api.get('/actions/artifacts?name=' + artifact_name + '&per_page=30&page=' + str(page))
        require(isinstance(listing, dict) and isinstance(listing.get('artifacts'), list), 'invalid artifact listing')
        artifacts = listing['artifacts']
        for artifact in artifacts:
            if not isinstance(artifact, dict) or artifact.get('expired') or artifact.get('name') != artifact_name:
                continue
            source = artifact.get('workflow_run')
            require(isinstance(source, dict) and type(source.get('id')) is int, 'invalid artifact producer')
            same_run = source['id'] == run_id
            if same_run and run_attempt <= 1:
                continue
            run = api.get('/actions/runs/%d' % source['id'])
            require(isinstance(run, dict) and run.get('id') == source['id'], 'invalid artifact producer')
            if (run.get('path') != '.github/workflows/' + workflow or run.get('head_branch') != 'main' or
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
                    require(len(members) == 1 and members[0].filename == artifact_name + '.json' and members[0].file_size <= LIMIT, 'invalid state artifact')
                    with archive.open(members[0]) as stream:
                        state = decode(bounded(stream))
            except (zipfile.BadZipFile, OSError, EOFError, RuntimeError, NotImplementedError) as exc:
                raise MonitorError('invalid state artifact') from exc
            require(isinstance(state, dict) and set(state) == {'schema_version', 'status'} and state['schema_version'] == 1 and isinstance(state['status'], dict), 'invalid monitor state')
            return state['status']
        if len(artifacts) < 30:
            return None
    raise MonitorError('previous monitor artifact beyond search limit')
