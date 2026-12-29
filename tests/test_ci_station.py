import re
import subprocess
import unittest
from unittest.mock import patch

from tools import ci_station as ci


class StationRegression(unittest.TestCase):
    def test_first_matching_group_runs_each_case_once(self):
        for test, expected in (
            ('TestCLIVirtualPort', 'exclusive'),
            ('TestSlotLifecycle', 'exclusive'),
            ('TestSlotLifecycleExtended', 'identity'),
            ('TestSerialVerifiedInput', 'verified-input'),
            ('TestSerialCommandWithFile', 'serial-file'),
            ('TestSerialTurnsUnverifiedStdin', 'transfers'),
            ('TestReleasePersonalPlanRoundTrip', 'transfers'),
            ('TestFlashRestoreBoardKey', 'transfers'),
            ('TestDesktopAutoSerial', 'serial-file'),
            ('TestSerialTurnsLogin', 'serial'),
            ('TestIdentifyLateSerial', 'identity'),
            ('TestCollectorRestart', 'connections'),
            ('TestTeamBatchRoundTrip', 'team'),
            ('TestCasePlanFlash', 'case-plans'),
            ('TestTemporaryPlanRoundTrip', 'case-plans'),
            ('TestDiskPriority', 'verified-input'),
            ('TestNewModule', 'other'),
            ('ExampleCommand', 'other'),
            ('FuzzDecode', 'other'),
        ):
            selected = []
            for name, flags in ci.groups():
                filters = dict(flag.split('=', 1) for flag in flags)
                if (re.search(filters.get('-test.run', ''), test)
                        and not re.search(filters.get('-test.skip', '(?!)'), test)):
                    selected.append(name)
            self.assertEqual(selected, [expected], test)

    def test_one_compile_and_any_group_failure_fails_the_job(self):
        def result(args, **kwargs):
            status = int(any(str(arg).startswith('-test.run=^Test(SerialVerified') for arg in args))
            return subprocess.CompletedProcess(args, status, stdout=b'fixture')

        with (patch.object(ci.subprocess, 'run', side_effect=result) as run, patch('builtins.print'),
              patch.dict(ci.os.environ, {'GOMAXPROCS': '4'})):
            self.assertEqual(ci.core(), 1)
            self.assertEqual(ci.os.environ['GOMAXPROCS'], '4')
        self.assertNotIn('env', run.call_args_list[0].kwargs)
        for call in run.call_args_list[1:]:
            self.assertEqual(call.kwargs['env']['GOMAXPROCS'], '2')
        build, *groups = [call.args[0] for call in run.call_args_list]
        self.assertIn('-c', build)
        self.assertEqual(build[-1], './internal/stationcore')
        self.assertEqual(len(groups), 1 + ci.WORKERS)
        self.assertIn('-test.run=^TestCLIVirtualPort|^TestSlotLifecycle$', groups[0])
        for group in groups[1:]:
            self.assertIn('^TestCLIVirtualPort', group[-1].removeprefix('-test.skip=').split('|'))
        for group in groups:
            self.assertEqual(group[0], build[build.index('-o') + 1])
            self.assertIn('-test.timeout=15m', group)

    def test_all_other_tagged_packages_run_once(self):
        packages = 'decklab/mcp-gateway\ndecklab/mcp-gateway/internal/stationcore\ndecklab/mcp-gateway/internal/new\n'
        with (patch.object(ci.subprocess, 'check_output', return_value=packages) as lookup,
              patch.object(ci.subprocess, 'call', return_value=0) as run):
            self.assertEqual(ci.remaining(), 0)
        self.assertEqual(lookup.call_args.args[0], ['go', 'list', *ci.STATION_BUILD, './...'])
        run.assert_called_once_with(['go', 'test', '-p=3', *ci.STATION, 'decklab/mcp-gateway',
                                     'decklab/mcp-gateway/internal/new'], cwd=ci.GATEWAY)

    def test_workflow_uses_both_jobs(self):
        workflow = (ci.ROOT / '.github/workflows/ci.yml').read_text()
        self.assertIn('group: [connections, remaining]', workflow)
        self.assertIn('run: python tools/ci_station.py "$GROUP"', workflow)
