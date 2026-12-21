#!/usr/bin/env python3
"""Report the production ClamAV selector's remaining validity without building a product."""
import datetime as dt
import http.client
import importlib.util
import json
import os
from pathlib import Path
import signal
import subprocess
import sys
import tempfile

from monitor_state import API, MonitorError, previous_state, require

spec = importlib.util.spec_from_file_location('selector', Path(__file__).with_name('select-scanner-definitions.py'))
selector = importlib.util.module_from_spec(spec)
spec.loader.exec_module(selector)
WORKFLOW = 'watch-scanner-definitions.yml'
ARTIFACT = 'watch-scanner-definitions-state'
DOCKERFILE = Path(__file__).resolve().parents[1] / 'deploy/allinone/Dockerfile'
WARNING = dt.timedelta(hours=48)
CRITICAL = dt.timedelta(hours=24)
FAILURES = ('unavailable', 'error')
LOOKUP_ERRORS = (OSError, ValueError, subprocess.SubprocessError, http.client.HTTPException,
                 KeyError, OverflowError, TypeError, AttributeError)


def expires(value):
    return value['daily'][1] + selector.MAX_AGE


def describe(ref, value, now):
    databases = {name: dict(version=version, built_at=built.isoformat(), sha256=digest)
                 for name, (version, built, digest) in value.items()}
    return dict(image=ref, databases=databases, expires_at=expires(value).isoformat(),
                remaining_seconds=int((expires(value) - now).total_seconds()))


class Deadline(Exception):
    pass


def timed_out(signum, frame):
    raise Deadline()


def observe(dockerfile):
    # Bound the whole selector, including slow HTTPS reads. Leave five minutes
    # for authenticated history, summary and artifact upload on the Linux runner.
    previous = signal.signal(signal.SIGALRM, timed_out)
    signal.alarm(15 * 60)
    try:
        return _observe(dockerfile)
    finally:
        signal.alarm(0)
        signal.signal(signal.SIGALRM, previous)


def _observe(dockerfile):
    rows = []
    incomplete = False
    try:
        source = selector.baseline_ref(dockerfile)
        if not source:
            raise ValueError('missing pinned baseline')
        with tempfile.TemporaryDirectory(prefix='watch-cvd-') as temp:
            root = Path(temp)
            root.chmod(0o755)
            selected, rest = selector.choose(source, root, rows)
            # Preserve exactly what CI chose. Later tags are advisory only.
            if selected and expires(selected[1]) - dt.datetime.now(dt.timezone.utc) <= WARNING:
                try:
                    rows.extend(rest)
                except (Deadline, *LOOKUP_ERRORS):
                    incomplete = True
    except (Deadline, *LOOKUP_ERRORS) as exc:
        return dict(kind='error', reason='Cannot verify baseline or read candidates: ' + type(exc).__name__)

    now = dt.datetime.now(dt.timezone.utc)
    baseline = rows[0][2]
    sources = {tag: {'result': 'unchecked'} for tag in ('baseline', *selector.TAGS)}
    alternatives = []
    for tag, ref, value, problem in rows:
        if problem:
            sources[tag] = dict(result=problem, image=ref)
            continue
        valid = selector.eligible(value, baseline, now)
        result = 'eligible' if valid else 'expired' if expires(value) <= now else 'rejected'
        sources[tag] = dict(result=result, image=ref, daily=value['daily'][0], expires_at=expires(value).isoformat())
        if valid and selected and expires(value) > expires(selected[1]):
            alternatives.append((ref, value))

    status = dict(sources=sources)
    if incomplete:
        status['reason'] = 'Additional checks interrupted. Unchecked sources are inconclusive.'
    if alternatives:
        status['alternative'] = describe(*max(alternatives, key=lambda item: expires(item[1])), now)
    if selected:
        status['selected'] = describe(*selected, now)
        left = expires(selected[1]) - now
        if left > dt.timedelta(0):
            status['kind'] = 'critical' if left <= CRITICAL else 'expiring' if left <= WARNING else 'healthy'
            return status
        status.update(kind='error', reason='Selected daily.cvd expired during observation. Run the selector again.')
    elif any(s['result'] in ('error', 'unchecked') for s in sources.values()):
        status.update(kind='error', reason='No usable set confirmed and some sources could not be checked.')
    else:
        status.update(kind='unavailable', reason='No eligible signed set among the official sources.')
    return status


def transition(status):
    if status is None:
        return None
    require(status.get('kind') in ('healthy', 'expiring', 'critical', *FAILURES), 'invalid historical status')
    return status['kind'], bool(status.get('alternative'))


def render(state):
    lines = ['### ClamAV build definitions — ' + state['kind'], '',
             f"Main `{state['main_sha']}` · run {state['run_id']} / {state['attempt']} · {state['observed_at']}", '',
             'Build supply only. CI and release independently verify their own inputs.', '']
    if 'reason' in state:
        lines += [state['reason'], '']
    for key in ('selected', 'alternative'):
        if key in state:
            item = state[key]
            daily = item['databases']['daily']
            lines += [f"**{key}** `{item['image']}`",
                      f"Daily {daily['version']} built {daily['built_at']}, expires {item['expires_at']} "
                      f"({item['remaining_seconds'] / 3600:.1f} hours remaining).", '']
    for tag, row in state.get('sources', {}).items():
        lines.append(f"- `{tag}`: {row['result']}")
    return '\n'.join(lines) + '\n'


def execute(api, env):
    state = observe(DOCKERFILE)
    state.update(main_sha=env['GITHUB_SHA'], run_id=env['GITHUB_RUN_ID'], attempt=env['GITHUB_RUN_ATTEMPT'],
                 observed_at=dt.datetime.now(dt.timezone.utc).isoformat())
    summary = render(state)
    print(summary)
    with open(env['GITHUB_STEP_SUMMARY'], 'a', encoding='utf-8') as out:
        out.write(summary)
        try:
            prior = previous_state(api, int(state['run_id']), int(state['attempt']), WORKFLOW, ARTIFACT)
            changed = transition(state) != transition(prior)
        except (MonitorError, OSError, KeyError, TypeError, ValueError, http.client.HTTPException):
            out.write('\nPrevious state unverifiable. No comparison or state replacement.\n')
            print('::error::Cannot verify previous scanner monitor state', file=sys.stderr)
            return 1
    record = dict(schema_version=1, status=state)
    (Path(env['RUNNER_TEMP']) / (ARTIFACT + '.json')).write_text(json.dumps(record, indent=2) + '\n')
    with open(env['GITHUB_OUTPUT'], 'a', encoding='utf-8') as out:
        out.write('active=true\n')
    if changed:
        kind = state['kind']
        level = 'error' if kind in FAILURES else 'notice' if kind == 'healthy' else 'warning'
        suffix = ' (newer verified alternative available)' if 'alternative' in state else ''
        print(f'::{level}::ClamAV build definitions: {kind}{suffix}')
    return int(state['kind'] in FAILURES)


if __name__ == '__main__':
    sys.exit(execute(API(os.environ['GITHUB_REPOSITORY'], os.environ['GH_TOKEN']), os.environ))
