#!/usr/bin/env python3
"""Classify an immutable CI image. Only strict reports qualify for release."""
import argparse
import hashlib
import json
import os
import re
import sys
from pathlib import Path

from alpine_supply import check_supply
from image_baseline import baseline_context, clean_context


def require(condition, message):
    if not condition:
        raise ValueError(message)


def unique_fields(pairs):
    result = {}
    for key, value in pairs:
        require(key not in result, 'duplicate JSON field')
        result[key] = value
    return result


def findings(report, image_id, arch):
    require(re.fullmatch(r'sha256:[0-9a-f]{64}', image_id) and report['SchemaVersion'] == 2
            and report['ArtifactType'] == 'container_image', 'invalid image report')
    metadata = report['Metadata']
    config = metadata['ImageConfig']
    require(metadata['ImageID'] == image_id and config['architecture'] == arch and config['os'] == 'linux',
            'report does not match the local image and platform')
    system = metadata['OS']
    require(system['Family'] == 'alpine' and not system.get('EOSL'), 'unsupported operating system')
    match = re.fullmatch(r'(\d+\.\d+)(?:\.\d+)?', system['Name'])
    require(match, 'invalid Alpine version')
    os_results = 0
    rows = []
    require(isinstance(report['Results'], list), 'missing scan results')
    for target in report['Results']:
        kind = target['Class']
        require(kind in ('os-pkgs', 'lang-pkgs', 'secret') and target['Target'], 'unexpected scanner result')
        for key in ('Secrets', 'Misconfigurations', 'Licenses', 'CustomResources', 'ModifiedFindings'):
            require(target.get(key, []) == [], 'non-package security finding or unsupported scan result')
        if kind == 'os-pkgs':
            os_results += 1
            require(target['Type'] == 'alpine' and target.get('Packages'), 'missing Alpine inventory')
            inventory = {pkg['Name']: pkg['Version'] for pkg in target['Packages']}
            require(len(inventory) == len(target['Packages']) and 'alpine-release' in inventory,
                    'incomplete or ambiguous Alpine inventory')
        issues = target.get('Vulnerabilities', [])
        require(isinstance(issues, list), 'invalid findings')
        for issue in issues:
            row = {key: issue.get(key, '') for key in ('VulnerabilityID', 'Severity', 'PkgName',
                                                       'InstalledVersion', 'FixedVersion')}
            # Do not publish raw scanner output, source excerpts or secret matches.
            require(all(isinstance(value, str) and re.fullmatch(r'[A-Za-z0-9_./:@~+, -]{0,256}', value)
                        for value in row.values()) and row['VulnerabilityID'] and row['PkgName']
                    and row['InstalledVersion'], 'invalid finding identity')
            if row['Severity'] == 'CRITICAL':
                row['status'] = 'CRITICAL'
            elif kind != 'os-pkgs':
                row['status'] = 'NON_ALPINE'
            elif (row['Severity'] != 'HIGH' or not row['FixedVersion'] or issue.get('Status') != 'fixed'
                  or issue.get('DataSource', {}).get('ID') != 'alpine'
                  or inventory.get(row['PkgName']) != row['InstalledVersion']):
                row['status'] = 'UNKNOWN'
            rows.append(row)
    require(os_results == 1, 'expected exactly one Alpine result')
    return match[1], rows


def evaluate(report, evidence, event_name, event):
    version, rows = findings(report, evidence['image_id'], evidence['arch'])
    evidence.update(alpine=version, findings=rows)
    context = (baseline_context(event_name, event, evidence['sha'], evidence['arch'], evidence['image'])
               if rows else clean_context(event_name, event, evidence['sha']))
    evidence.update(base_sha=context['base_sha'], release=context['strict'],
                    development_only=context['development_only'])
    if not rows:
        if context['development_only']:
            return 'BLOCKED' if context['strict'] else 'UPSTREAM_PENDING'
        return 'PASS'
    if any('status' not in row for row in rows):
        require(version == context['alpine'], 'Alpine series mismatch')
        pending = {}
        for row in rows:
            if 'status' in row:
                continue
            key = row['PkgName'], row['InstalledVersion'], row['FixedVersion']
            if context['inherited'].get(key[0]) != key[1]:
                row['status'] = 'NEW_OR_CHANGED'
            else:
                pending.setdefault(key, []).append(row)
        if pending:
            decisions = check_supply(context['trusted_image'], version, evidence['arch'], list(pending))
            require(len(decisions) == len(pending), 'incomplete supply verification')
            for group, decision in zip(pending.values(), decisions):
                require(re.fullmatch('[a-f0-9]{64}', decision['index_sha256']), 'missing index evidence')
                for row in group:
                    row.update(decision)
    if not evidence.get('release', True) and all(row['status'] == 'UPSTREAM_PENDING' for row in rows):
        return 'UPSTREAM_PENDING'
    return 'BLOCKED'


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument('image', choices=['core', 'worker'])
    parser.add_argument('arch', choices=['amd64', 'arm64'])
    parser.add_argument('image_id')
    args = parser.parse_args()
    directory = Path(os.environ['RUNNER_TEMP'])
    evidence = dict(vars(args), sha=os.environ['GITHUB_SHA'], run_id=os.environ['GITHUB_RUN_ID'],
                    attempt=os.environ['GITHUB_RUN_ATTEMPT'], decision='UNKNOWN')
    try:
        data = (directory / 'trivy-image.json').read_bytes()
        evidence['report_sha256'] = hashlib.sha256(data).hexdigest()
        report = json.loads(data, object_pairs_hook=unique_fields)
        event = json.loads(Path(os.environ['GITHUB_EVENT_PATH']).read_bytes())
        evidence['decision'] = evaluate(report, evidence, os.environ['GITHUB_EVENT_NAME'], event)
    except (ValueError, KeyError, TypeError, AttributeError, OSError, RuntimeError) as error:
        print('::error::Image security evidence incomplete. Strict release denied.', file=sys.stderr)
        print('Verification error:', str(error).replace('\n', ' ')[:300], file=sys.stderr)
    decision = evidence['decision']
    (directory / 'image-security.json').write_text(json.dumps(evidence, indent=2) + '\n')
    with open(os.environ['GITHUB_STEP_SUMMARY'], 'a') as summary:
        print(f'### {args.image} / {args.arch} — {decision}\n', file=summary)
        print(f"Image `{args.image_id}` · baseline `{evidence.get('base_sha', 'n/a')}`\n", file=summary)
        if evidence.get('development_only'):
            print('Development-only input lock. Release requires a fresh strict capture.', file=summary)
        for row in evidence.get('findings', []):
            line = (f"{row['VulnerabilityID']} {row['Severity']} {row['PkgName']} {row['InstalledVersion']} "
                    f"fixed={row['FixedVersion']} available={row.get('available', '?')} {row.get('status', 'UNKNOWN')}")
            print(f'- `{line}`', file=summary)
            print('Finding:', line)
    with open(os.environ['GITHUB_OUTPUT'], 'a') as output:
        print('decision=' + decision, file=output)
    return 0 if decision in ('PASS', 'UPSTREAM_PENDING') else 1


if __name__ == '__main__':
    sys.exit(main())
