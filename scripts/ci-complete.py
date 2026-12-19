#!/usr/bin/env python3
"""Verify that this CI attempt actually completed every required job."""
import importlib.util
import json
import os
from pathlib import Path
import subprocess
import sys
import urllib.error

import ci_attempt

SPEC = importlib.util.spec_from_file_location('ci_event', Path(__file__).with_name('classify-ci-event.py'))
ci = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(ci)

NEEDS = frozenset(('classify', 'backend-full', 'backend-race', 'backend-backupasset', 'backend',
                   'postgres-shard-1', 'postgres-shard-2', 'postgres-shard-3', 'postgres-migration',
                   'cron-backup', 'frontend', 'account-recovery', 'walkthrough', 'scanner-definitions',
                   'docker-build', 'asset-worker-closure', 'asset-worker', 'doc-freshness', 'migration-utc-safety'))
METADATA_JOBS = frozenset(('classify', 'backend', 'frontend', 'doc-freshness'))


def verify(event, context, needs, api, workflow):
    ci.require(isinstance(needs, dict) and set(needs) == NEEDS, 'invalid CI dependencies')
    classifier = needs['classify']
    ci.require(isinstance(classifier, dict) and classifier.get('result') == 'success'
               and isinstance(classifier.get('outputs'), dict), 'classification failed')
    outputs = classifier['outputs']
    mode = outputs.get('mode')
    ci.require(mode in ('source', 'metadata'), 'invalid classification mode')
    encoded = outputs.get('record')
    ci.require(isinstance(encoded, str), 'missing classification record')
    record = ci.validate_record(ci.decode(encoded.encode('utf-8'), ci.MAX_RECORD))
    ci.require(record['mode'] == mode and outputs.get('reason') == record['reason'], 'classification outputs disagree')
    result = {key: record[key] for key in ('mode', 'reason', 'source_run')}
    ci.require(ci.event_record(event, context, result) == record, 'classification record does not match this attempt')
    for name, entry in needs.items():
        expected = 'success' if mode == 'source' or name in METADATA_JOBS else 'skipped'
        ci.require(isinstance(entry, dict) and entry.get('result') == expected, 'unexpected result for ' + name)

    prefix = '/repos/' + context['repository']
    path = prefix + '/actions/runs/%d' % context['run_id']
    run = api.get_json(path)
    ci.run_identity(run, context['repository'], context['repository_id'])
    ci.require(run['id'] == context['run_id'] and run['run_attempt'] == context['run_attempt']
               and run.get('event') == context['event_name'] and run.get('status') == 'in_progress'
               and run.get('conclusion') is None, 'current run identity changed')
    if context['event_name'] == 'pull_request':
        pr = event.get('pull_request')
        head = pr.get('head') if isinstance(pr, dict) else None
        head_sha = head.get('sha') if isinstance(head, dict) else None
    else:
        head_sha = context['event_sha']
    ci.require(ci.digest(head_sha) and run['head_sha'] == head_sha, 'current run head mismatch')
    listing = api.get_json(path + '/attempts/%d/jobs?per_page=100' % context['run_attempt'])
    ci.require(isinstance(listing, dict) and isinstance(listing.get('jobs'), list)
               and type(listing.get('total_count')) is int and listing['total_count'] == len(listing['jobs']),
               'incomplete current attempt jobs')
    ci.require(ci_attempt.has_gate(workflow), 'CI completion gate missing from workflow')
    if mode == 'source':
        ci_attempt.validate_source(workflow, run, listing['jobs'], running_gate=True)
    else:
        ci_attempt.validate_metadata(run, listing['jobs'], workflow=workflow, running_gate=True)
    final = api.get_json(path)
    ci.run_identity(final, context['repository'], context['repository_id'])
    ci.require(all(final.get(key) == run.get(key) for key in
                   ('id', 'run_attempt', 'event', 'head_sha', 'path', 'repository', 'head_repository',
                    'run_started_at', 'status', 'conclusion')), 'current run changed during verification')
    if mode == 'metadata':
        pointer = record['source_run']
        pr = record['pull_request']
        ci.require(pr is not None and pointer['run_id'] < context['run_id'], 'invalid metadata source lineage')
        source = api.get_json(prefix + '/actions/runs/%d' % pointer['run_id'])
        ci.run_identity(source, context['repository'], context['repository_id'])
        ci.require(source['id'] == pointer['run_id'] and source['run_attempt'] == pointer['run_attempt']
                   and source.get('status') == 'completed' and source.get('conclusion') == 'success',
                   'source run changed or did not succeed')
        if pr['merged']:
            ci.require(record['reason'] == 'unchanged-merged-source' and source.get('event') == 'push'
                       and source.get('head_branch') == 'main' and source['head_sha'] == pr['merge_sha']
                       and ci.repo_identity(source['head_repository']) == (context['repository_id'], context['repository']),
                       'merged source identity mismatch')
        else:
            ci.require(record['reason'] == 'unchanged-open-candidate' and source.get('event') == 'pull_request'
                       and source['head_sha'] == pr['head_sha'] and source.get('head_branch') == pr['head_ref']
                       and ci.repo_identity(source['head_repository']) == (pr['head_repo_id'], pr['head_repo']),
                       'PR source identity mismatch')


def main():
    event, context = ci.execution_inputs(os.environ)
    needs = ci.decode(os.environ['CI_NEEDS'].encode('utf-8'), ci.MAX_JSON)
    token = os.environ.get('GH_TOKEN', '')
    ci.require(bool(token), 'missing API token')
    api = ci.GitHubAPI(token)
    workflow = Path(ci.WORKFLOW).read_bytes()
    verify(event, context, needs, api, workflow)
    print('CI completion verified for this attempt')
    return 0


def cli():
    try:
        return main()
    except (ValueError, KeyError, TypeError, OSError, subprocess.CalledProcessError, urllib.error.URLError) as exc:
        print('CI completion verification failed: ' + str(exc).replace('\n', ' ')[:300], file=sys.stderr)
        return 1


if __name__ == '__main__':
    sys.exit(cli())
