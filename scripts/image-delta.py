#!/usr/bin/env python3
"""Compare public Xirang release manifests without downloading layer payloads."""
import argparse
import importlib.util
import re
from pathlib import Path

SPEC = importlib.util.spec_from_file_location('build_inputs', Path(__file__).with_name('build-inputs.py'))
bi = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(bi)
MIB = 1024 * 1024


def release(registry, version):
    if re.fullmatch(r'sha256:[0-9a-f]{64}', version):
        return registry.get(bi.REGISTRY + '@' + version)
    bi.require(re.fullmatch(r'v?[0-9]+\.[0-9]+\.[0-9]+|latest', version), 'expected a release version or index digest')
    return registry.get(bi.REGISTRY + ':' + version)


def layers(registry, index, arch):
    child = bi.select_platform(index['value'], arch)
    manifest = registry.get(bi.REGISTRY + '@' + child)['value']
    descriptors = manifest.get('layers')
    bi.require(isinstance(descriptors, list) and descriptors, 'missing platform layers')
    result = []
    for layer in descriptors:
        digest, size = layer.get('digest'), layer.get('size')
        bi.require(isinstance(digest, str) and re.fullmatch(r'sha256:[0-9a-f]{64}', digest)
                   and type(size) is int and size > 0, 'invalid layer descriptor')
        result.append((digest, size))
    return result


def delta(old, new):
    sizes = {}
    for digest, size in old + new:
        bi.require(sizes.setdefault(digest, size) == size, 'conflicting sizes for the same blob')
    previous, current = dict(old), dict(new)
    shared = sum(current[d] for d in current.keys() & previous.keys())
    added = sum(current.values()) - shared
    prefix = 0
    for before, after in zip(old, new):
        if before != after:
            break
        prefix += 1
    # Classic stores look up a chain of parents. A missing parent can require
    # another download even for a digest present later in the old manifest.
    suffix = sum(dict(new[prefix:]).values())
    return added, shared, prefix, suffix


def report(registry, before, after):
    old, new = release(registry, before), release(registry, after)
    rows = ['### 镜像升级下载量估算', '', f"基线 `{old['digest']}` → `{new['digest']}`", '',
            '| 平台 | 新增压缩数据 | 相同摘要数据 | 连续相同前缀层数 | 经典存储下载估算 |', '|---|---:|---:|---:|---:|']
    for arch in bi.ARCHES:
        added, shared, prefix, suffix = delta(layers(registry, old, arch), layers(registry, new, arch))
        rows.append(f'| linux/{arch} | {added / MIB:.2f} MiB | {shared / MIB:.2f} MiB | {prefix} | {suffix / MIB:.2f} MiB |')
    rows.extend(['', '按同平台已有完整旧镜像估算。新增数据按摘要比较，经典存储按首个不同层至末尾估算，两者均去重。实际流量还受本地缓存和重试影响。'])
    return '\n'.join(rows)


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('before')
    parser.add_argument('after')
    args = parser.parse_args()
    print(report(bi.Registry(), args.before, args.after))
