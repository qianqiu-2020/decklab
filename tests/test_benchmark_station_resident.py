import sys
import tempfile
import unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
from tools.benchmark_station_resident import measure, slope_per_hour  # noqa: E402


class StationResidentBenchmarkTest(unittest.TestCase):
    def test_reports_cpu_share_memory_and_trend_from_cgroup_files(self):
        with tempfile.TemporaryDirectory() as work:
            root = Path(work)
            unit = root / 'decklab-collector.service'
            unit.mkdir()
            ticks = iter(range(0, 1000, 10))
            state = {'t': 0}

            def clock():
                state['t'] = next(ticks)
                second = state['t']
                # 0.5 CPU seconds per wall second and 1 MB more memory every 10 seconds.
                (unit / 'cpu.stat').write_text(f'usage_usec {second * 500000}\nuser_usec 1\n')
                (unit / 'memory.current').write_text(str(100_000_000 + second * 100_000))
                (unit / 'cgroup.procs').write_text('10\n11\n')
                return second

            [row] = measure(['decklab-collector.service'], duration=60, interval=10, root=root,
                            clock=clock, sleep=lambda _: None)
        self.assertEqual(row['samples'], 7)
        self.assertEqual(row['cpu_percent'], 50.0)
        self.assertEqual(row['memory_mb'], {'min': 100.0, 'median': 103.0, 'max': 106.0})
        self.assertEqual(row['memory_trend_mb_per_hour'], 360.0)
        self.assertEqual(row['processes'], {'min': 2, 'max': 2})

    def test_flat_or_single_sample_has_no_trend(self):
        self.assertEqual(slope_per_hour([(0, 5)]), 0.0)
        self.assertEqual(slope_per_hour([(0, 5), (10, 5)]), 0.0)


if __name__ == '__main__':
    unittest.main()
