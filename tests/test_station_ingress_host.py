"""Read-only ownership checks for a workstation's proposed Ingress host."""
from contextlib import redirect_stderr, redirect_stdout
import io
import json
import subprocess
import unittest
from unittest.mock import patch

from tools import check_station_ingress_host as check


HOST = 'one.lab.example.test'
ROUTE = {'path': '/mcp', 'pathType': 'Exact', 'backend': {'service': {'name': 'fleet', 'port': {'name': 'https'}}}}


def ingress(name, host, *, group='nginx', annotations=None):
    spec = {'rules': [{'host': host, 'http': {'paths': [ROUTE]}}]}
    if group:
        spec['ingressClassName'] = group
    return {'metadata': {'name': name, 'namespace': 'lab', 'annotations': annotations or {}}, 'spec': spec}


class HostInspectionTests(unittest.TestCase):
    def test_reports_current_service_and_path_without_unrelated_metadata(self):
        entry = ingress('existing', HOST, annotations={'test.example/other': 'irrelevant'})
        result = check.inspect_ingress([entry, ingress('private', HOST, group='other')], HOST, 'nginx')
        self.assertEqual(result['state'], 'declared-host')
        self.assertEqual(len(result['matches']), 1)
        match = result['matches'][0]
        self.assertEqual((match['namespace'], match['ingress'], match['class']), ('lab', 'existing', 'nginx'))
        self.assertEqual((match['paths'][0]['service'], match['paths'][0]['port'], match['paths'][0]['path']),
                         ('fleet', 'https', '/mcp'))
        self.assertNotIn('irrelevant', json.dumps(result))

    def test_classless_fallbacks_and_aliases_are_for_review(self):
        inherited = ingress('inherited', HOST, group=None)
        wildcard = ingress('wild', '*.lab.example.test')
        alias = ingress('alias', 'other.example.test',
                        annotations={'nginx.ingress.kubernetes.io/server-alias': HOST})
        default = ingress('default', 'other.example.test')
        default['spec']['defaultBackend'] = ROUTE['backend']
        result = check.inspect_ingress([inherited, wildcard, alias, default, ingress('any', '')], HOST, 'nginx')
        self.assertEqual(result['state'], 'review-overlap')
        self.assertEqual({m['match'] for m in result['matches']},
                         {'exact-host', 'wildcard-host', 'default-backend', 'hostless-rule', 'controller-alias'})
        self.assertNotIn('inherited', [m['ingress'] for m in result['matches'] if m['class']])
        inherited['metadata']['annotations'] = {'kubernetes.io/ingress.class': 'nginx'}
        self.assertEqual(check.inspect_ingress([inherited], HOST, 'nginx')['state'], 'declared-host')

    def test_kubernetes_wildcard_requires_exactly_one_dns_label(self):
        wildcard = ingress('wild', '*.example.test')
        for host in (HOST, 'example.test'):
            self.assertEqual(check.inspect_ingress([wildcard], host, 'nginx')['state'], 'no-matching-ingress-rule')

    def test_command_uses_only_clusterwide_ingress_list_and_never_reports_success_on_denial(self):
        cli = ['--kube-context', 'fixture', '--public-host', HOST]
        completed = subprocess.CompletedProcess([], 0, json.dumps({'kind': 'List', 'items': []}).encode())
        with patch.object(check.subprocess, 'run', return_value=completed) as run, redirect_stdout(io.StringIO()):
            self.assertEqual(check.main(cli), 0)
        self.assertEqual(run.call_args.args[0], ['kubectl', '--context=fixture', '--request-timeout=8s', 'get',
                                                  'ingress.networking.k8s.io', '--all-namespaces', '-o', 'json'])
        with patch.object(check.subprocess, 'run', side_effect=subprocess.CalledProcessError(1, ['kubectl'])), \
                redirect_stderr(io.StringIO()), self.assertRaises(SystemExit) as failed:
            check.main(cli)
        self.assertEqual(failed.exception.code, 1)
