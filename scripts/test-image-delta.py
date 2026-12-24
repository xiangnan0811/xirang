import importlib.util
from pathlib import Path
import unittest

spec = importlib.util.spec_from_file_location('image_delta', Path(__file__).with_name('image-delta.py'))
images = importlib.util.module_from_spec(spec)
spec.loader.exec_module(images)


class ImageDeltaTest(unittest.TestCase):
    def test_reordered_blob_is_shared_but_not_part_of_prefix(self):
        old = [('base', 2), ('obsolete', 5), ('same', 11)]
        new = [('base', 2), ('same', 11), ('new', 7), ('new', 7)]
        self.assertEqual(images.delta(old, new), (7, 13, 1, 18))
        self.assertEqual(images.delta(new, new), (0, 20, 4, 0))
        self.assertEqual(images.delta(old, [('changed', 3), ('same', 11)]), (3, 11, 0, 14))
        with self.assertRaises(images.bi.InvalidInput):
            images.delta(old, [('same', 5)])

    def test_only_matching_platform_counts(self):
        def digest(n):
            return f'sha256:{n:064x}'

        def index(amd, arm):
            return {'digest': digest(amd + 100), 'value': {'manifests': [
                {'platform': {'os': 'unknown', 'architecture': 'unknown'}, 'digest': digest(0)},
                {'platform': {'os': 'linux', 'architecture': 'arm64', 'variant': 'v8'}, 'digest': digest(arm)},
                {'platform': {'os': 'linux', 'architecture': 'amd64'}, 'digest': digest(amd)}]}}

        repo = images.bi.REGISTRY
        registry = {repo + ':0.1.0': index(1, 2), repo + '@' + digest(103): index(3, 4)}
        for child, blobs in enumerate([[5], [6], [5, 6], [6, 7]], 1):
            registry[repo + '@' + digest(child)] = {'value': {'layers': [
                {'digest': digest(i), 'size': i * images.MIB} for i in blobs]}}
        summary = images.report(registry, '0.1.0', digest(103))
        self.assertIn('linux/amd64 | 6.00 MiB | 5.00 MiB | 1 | 6.00 MiB', summary)
        self.assertIn('linux/arm64 | 7.00 MiB | 6.00 MiB | 1 | 7.00 MiB', summary)
        registry[repo + '@' + digest(103)]['value']['manifests'].pop(1)
        with self.assertRaises(images.bi.InvalidInput):
            images.report(registry, '0.1.0', digest(103))


if __name__ == '__main__':
    unittest.main()
