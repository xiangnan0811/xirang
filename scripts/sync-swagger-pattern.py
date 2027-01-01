#!/usr/bin/env python3
"""Keep the scan interest constraint that swag v1.16.6 omits from body fields."""

import json
import re
import sys
from pathlib import Path

API = Path(__file__).resolve().parents[1] / 'backend/internal/api'
SCHEMA = 'internal_api_handlers.backupProcessingCreatePayload'
FIELD = 'scan_interest_id'


def sync(text, pattern, yaml=False):
    # Match only the named property of the generated request definition. Keep
    # swag's ordering, Go template expressions and other schemas byte-for-byte.
    if yaml:
        section = rf'^  {re.escape(SCHEMA)}:\n(?:^    .*\n)*?^      {FIELD}:\n((?:^        .*\n)+)'
        marker = '        type: string\n'
        replacement = f'        pattern: {json.dumps(pattern)}\n' + marker
    else:
        section = rf'^        "{re.escape(SCHEMA)}": {{\n(?:^            .*\n)*?^                "{FIELD}": {{\n((?:^                    .*\n)+)'
        marker = '                    "type": "string"\n'
        replacement = marker.rstrip() + ',\n                    "pattern": ' + json.dumps(pattern) + '\n'
    matches = list(re.finditer(section, text, re.MULTILINE))
    if len(matches) != 1:
        raise ValueError(f'expected one {SCHEMA}.{FIELD} definition')
    block = matches[0].group(1)
    if replacement in block:
        return text
    if block.count(marker) != 1 or re.search(r'^ +"?pattern"?:', block, re.MULTILINE):
        raise ValueError(f'unexpected generated {FIELD} schema')
    start, end = matches[0].span(1)
    return text[:start] + block.replace(marker, replacement) + text[end:]


def main():
    source = (API / 'handlers/backup_processing_handler.go').read_text()
    pattern, = re.findall(r'\bScanInterestID\s+optionalScanInterestID\s+`json:"scan_interest_id,omitempty"[^`]* pattern:"([^"]+)"', source)
    outputs = {}
    for name in ('swagger.json', 'docs.go', 'swagger.yaml'):
        path = API / 'docs' / name
        original = path.read_text()
        updated = sync(original, pattern, name.endswith('.yaml'))
        if name == 'swagger.json':
            expected = json.loads(original)
            expected['definitions'][SCHEMA]['properties'][FIELD]['pattern'] = pattern
            if json.loads(updated) != expected:
                raise ValueError('unexpected change outside the scan interest constraint')
        if updated != original:
            outputs[path] = updated
    for path, text in outputs.items():
        path.write_text(text)


if __name__ == '__main__':
    if sys.argv[1:] == ['--self-test']:
        import unittest

        class PatternTest(unittest.TestCase):
            def test_scope_and_repeat(self):
                for yaml in (False, True):
                    if yaml:
                        sample = f'  {SCHEMA}:\n    properties:\n      profile:\n        type: string\n      {FIELD}:\n        type: string\n'
                    else:
                        properties = {'profile': {'type': 'string'}, FIELD: {'type': 'string'}}
                        sample = json.dumps({'definitions': {SCHEMA: {'properties': properties}}}, indent=4)
                    other = sample.replace(SCHEMA, 'other') + '\n'
                    result = sync(other + sample, '^a$', yaml)
                    self.assertTrue(result.startswith(other))
                    self.assertEqual(result.count('^a$'), 1)
                    self.assertEqual(sync(result, '^a$', yaml), result)
                    for invalid in (other, sample + '\n' + sample, sample.replace('string', 'integer'), result):
                        with self.assertRaises(ValueError):
                            sync(invalid, '^b$', yaml)

        unittest.main(argv=sys.argv[:1])
    else:
        main()
