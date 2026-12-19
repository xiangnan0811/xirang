#!/usr/bin/env python3
"""Qualify native replay images and record sanitized per-role scan evidence."""
import argparse
import hashlib
import importlib.util
import json
import os
from pathlib import Path
import re
import subprocess
import sys

from alpine_supply import check_supply

HERE = Path(__file__).resolve().parent

def load_script(name, filename):
    spec = importlib.util.spec_from_file_location(name, HERE / filename)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module

inputs = load_script('build_inputs_security', 'build-inputs.py')
image_security = load_script('image_security_inputs', 'image-security.py')


def inspect_image(role, arch):
    tag = f'xirang-build-inputs:{role}-{arch}'
    result = subprocess.run(['docker', 'image', 'inspect', tag], check=True,
                            stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
    value = json.loads(result.stdout, object_pairs_hook=image_security.unique_fields)
    inputs.require(isinstance(value, list) and len(value) == 1, 'invalid image inspect result')
    image = value[0]
    inputs.require(image['Os'] == 'linux' and image['Architecture'] == arch,
                   'image inspect platform mismatch')
    image_id = image['Id']
    inputs.require(isinstance(image_id, str) and re.fullmatch(r'sha256:[0-9a-f]{64}', image_id),
                   'invalid image inspect ID')
    return image_id


def baseline_plan(spec, baseline, record):
    inputs.require(baseline is not None, 'selective baseline required')
    updates = inputs.ROOT / 'deploy/build-inputs/refresh.json'
    plan = inputs.refresh_plan(spec, baseline, updates if updates.is_file() else None)
    inputs.require(record.get('selective') == inputs.selective_identity(plan),
                   'selective capture identity mismatch')
    return plan


def evaluate(report, evidence, manifest, record, spec, output, baseline):
    version, rows = image_security.findings(report, evidence['image_id'], evidence['arch'])
    evidence['findings'] = rows
    inputs.require(version in ('3.23', '3.24'), 'unsupported Alpine series')
    alpine_result = next(target for target in report['Results'] if target['Class'] == 'os-pkgs')
    scanned = {pkg['Name']: pkg['Version'] for pkg in alpine_result['Packages']}
    installed = {pkg['name']: pkg['version'] for pkg in manifest['installed']}
    inputs.require(scanned == installed, 'scanner inventory differs from captured manifest')
    inputs.require(re.fullmatch(re.escape(version) + r'(?:\.\d+)?-r\d+', installed.get('alpine-release', '')),
                   'Alpine release differs from package inventory')
    if not rows:
        return 'PASS'
    role, arch = evidence['role'], evidence['arch']
    if (version == '3.24' and role not in ('cgo-builder', 'supercronic-builder')) or any('status' in row for row in rows):
        return 'BLOCKED'

    plan = baseline_plan(spec, baseline, record)
    previous = plan['roles'][role][arch]['manifest']
    entry = plan['lock']['profiles'][role]['platforms']['linux/' + arch]
    inputs.require(manifest == previous and evidence['manifest_sha256'] == entry['manifest_sha256'],
                   'complete retained manifest changed')
    selective = inputs.read_json(output / 'snapshots' / role / 'evidence' / 'selective.json')
    expected = {**inputs.selective_identity(plan), 'carrier': entry['ref'], 'manifest': previous,
                'pins': plan['roles'][role][arch]['pins'], 'deltas': []}
    inputs.require(selective == expected, 'selective capture evidence mismatch')
    base = plan['lock']['bases']['go' if version == '3.24' else 'alpine']
    if version == '3.24':
        inputs.require(re.fullmatch(r'golang:\d+(?:\.\d+){1,2}-alpine3\.24@sha256:[a-f0-9]{64}', base['source']),
                       'untrusted Alpine series')
    else:
        inputs.require(base['source'].startswith('alpine:3.23@sha256:'), 'untrusted Alpine series')
    trusted = inputs.REGISTRY + '@' + base['platforms']['linux/' + arch]['digest']
    pending = {}
    for row in rows:
        inputs.require(installed.get(row['PkgName']) == row['InstalledVersion'], 'finding is not inherited')
        key = (row['PkgName'], row['InstalledVersion'], row['FixedVersion'])
        pending.setdefault(key, []).append(row)
    decisions = check_supply(trusted, version, arch, list(pending))
    inputs.require(len(decisions) == len(pending), 'incomplete supply verification')
    for group, decision in zip(pending.values(), decisions):
        inputs.require(isinstance(decision, dict) and decision.get('status') in ('UPSTREAM_PENDING', 'FIX_AVAILABLE', 'UNKNOWN')
                       and isinstance(decision.get('available'), str)
                       and re.fullmatch(r'[A-Za-z0-9_./:@~+, -]{0,256}', decision['available'])
                       and isinstance(decision.get('index_sha256'), str)
                       and re.fullmatch(r'[a-f0-9]{64}', decision['index_sha256']),
                       'invalid signed supply result')
        for row in group:
            row.update({key: decision[key] for key in ('status', 'available', 'index_sha256')})
    return 'UPSTREAM_PENDING' if all(row['status'] == 'UPSTREAM_PENDING' for row in rows) else 'BLOCKED'


def qualify_role(role, arch, output, reports, baseline, spec, record):
    evidence = {'arch': arch, 'role': role, 'manifest_sha256': '', 'image_id': '',
                'report_sha256': '', 'decision': 'BLOCKED', 'findings': [],
                'run_id': os.environ.get('GITHUB_RUN_ID', ''),
                'attempt': os.environ.get('GITHUB_RUN_ATTEMPT', '')}
    try:
        inputs.require_platform(record, spec, arch)
        profile = record['profiles'][role]
        manifest = inputs.validate_manifest(inputs.read_json(output / 'manifests' / inputs.manifest_name(role, arch)), role, arch)
        digest = inputs.sha(inputs.canonical(manifest))
        evidence['manifest_sha256'] = digest
        inputs.require(digest == profile['manifest_sha256'] and manifest['roots'] == inputs.effective_roots(spec['profiles'][role], arch)
                       and manifest['base_source_digest'] == record['bases'][inputs.BASES[role]]['digest'],
                       'captured manifest identity mismatch')
        snapshot = inputs.verify_snapshot(output / 'snapshots' / role, profile, role, arch)
        inputs.require(snapshot == manifest, 'captured snapshot manifest mismatch')
        evidence['image_id'] = inspect_image(role, arch)
        raw = (reports / (role + '.json')).read_bytes()
        evidence['report_sha256'] = hashlib.sha256(raw).hexdigest()
        report = json.loads(raw, object_pairs_hook=image_security.unique_fields)
        evidence['decision'] = evaluate(report, evidence, manifest, record, spec, output, baseline)
    except (ValueError, KeyError, TypeError, AttributeError, OSError, RuntimeError,
            IndexError, subprocess.SubprocessError):
        # Scanner contents and command errors can contain sensitive data.
        print(f'::warning::Input security evidence incomplete or invalid for {role} / {arch}.', file=sys.stderr)
    return evidence


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--arch', required=True, choices=tuple(inputs.ARCHES))
    parser.add_argument('--output', required=True, type=Path)
    parser.add_argument('--reports', required=True, type=Path)
    parser.add_argument('--baseline', type=Path)
    args = parser.parse_args()
    security = args.output / 'security'
    security.mkdir(parents=True, exist_ok=True)
    try:
        spec = inputs.load_spec()
        record = inputs.read_json(args.output / 'platform.json')
    except (ValueError, KeyError, TypeError, AttributeError, OSError):
        spec, record = None, None
    results = []
    for role in inputs.ROLES:
        evidence = qualify_role(role, args.arch, args.output, args.reports, args.baseline, spec, record)
        inputs.write_json(security / (role + '.json'), evidence)
        results.append(evidence)
        decision = evidence['decision']
        line = f'{role} / {args.arch}: {decision}'
        print(line)
        if decision != 'PASS':
            print(f'::warning::Build input security {line}', file=sys.stderr)
    summary = os.environ.get('GITHUB_STEP_SUMMARY')
    if summary:
        with open(summary, 'a') as stream:
            print(f'### Build input security / {args.arch}\n', file=stream)
            for evidence in results:
                print(f"- `{evidence['role']}`: **{evidence['decision']}**", file=stream)
                for row in evidence['findings']:
                    print(f"  - `{row['VulnerabilityID']} {row['Severity']} {row['PkgName']} {row['InstalledVersion']} fixed={row['FixedVersion']} available={row.get('available', '?')} {row.get('status', 'UNKNOWN')}`", file=stream)
            print(file=stream)
    return 0 if all(item['decision'] in ('PASS', 'UPSTREAM_PENDING') for item in results) else 1


if __name__ == '__main__':
    sys.exit(main())
