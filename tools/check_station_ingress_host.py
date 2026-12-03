#!/usr/bin/env python3
"""Report which Kubernetes Ingress rules already use a proposed workstation host."""
import argparse
from fnmatch import fnmatchcase
import json
import subprocess
import sys

if __package__:
    from .render_station_ingress import hostname, subdomain
else:
    from render_station_ingress import hostname, subdomain


def match_rule(rule, host):
    if not rule:
        return 'hostless-rule'
    if rule == host:
        return 'exact-host'
    if rule.startswith('*.') and host.partition('.')[2] == rule[2:]:
        return 'wildcard-host'
    return None


def describe_paths(paths):
    result = []
    for route in paths:
        backend = route.get('backend', {})
        service = backend.get('service', {})
        port = service.get('port', {})
        result.append({'path': route.get('path'), 'path_type': route.get('pathType'),
                       'service': service.get('name'), 'port': port.get('number') or port.get('name'),
                       'resource': backend.get('resource', {}).get('name')})
    return result


def inspect_ingress(items, host, ingress_class):
    owners = []
    for entry in items:
        metadata, spec = entry['metadata'], entry['spec']
        annotations = metadata.get('annotations') or {}
        assigned = spec.get('ingressClassName') or annotations.get('kubernetes.io/ingress.class')
        if assigned and assigned != ingress_class:
            continue
        owner = {'namespace': metadata['namespace'], 'ingress': metadata['name'], 'class': assigned}
        for rule in spec.get('rules', []):
            rule_host = rule.get('host', '')
            match = match_rule(rule_host, host)
            if match:
                owners.append({**owner, 'match': match, 'declared_host': rule_host,
                               'paths': describe_paths((rule.get('http') or {}).get('paths', []))})
        aliases = annotations.get('nginx.ingress.kubernetes.io/server-alias', '').split(',')
        for value in aliases:
            alias = value.strip().lower()
            if alias and (alias.startswith('~') or fnmatchcase(host, alias)):
                owners.append({**owner, 'match': 'controller-alias', 'declared_host': alias})
        if spec.get('defaultBackend'):
            owners.append({**owner, 'match': 'default-backend',
                           'paths': describe_paths([{'backend': spec['defaultBackend']}])})
    owners.sort(key=lambda o: (o['namespace'], o['ingress'], o['match']))
    declared = any(o['match'] == 'exact-host' and o['class'] == ingress_class for o in owners)
    state = 'declared-host' if declared else 'review-overlap' if owners else 'no-matching-ingress-rule'
    return {'host': host, 'ingress_class': ingress_class, 'state': state, 'matches': owners}


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--public-host', type=hostname, required=True)
    parser.add_argument('--kube-context', required=True, help='Approved read-only Kubernetes context')
    parser.add_argument('--ingress-class', type=subdomain, default='nginx')
    args = parser.parse_args(argv)
    try:
        response = subprocess.run(['kubectl', '--context=' + args.kube_context, '--request-timeout=8s',
                                   'get', 'ingress.networking.k8s.io', '--all-namespaces', '-o', 'json'],
                                  capture_output=True, check=True, timeout=12)
        inventory = json.loads(response.stdout)
        if inventory.get('kind') not in ('IngressList', 'List') or not isinstance(inventory.get('items'), list):
            raise ValueError('expected an Ingress list')
        result = inspect_ingress(inventory['items'], args.public_host, args.ingress_class)
    except (OSError, subprocess.SubprocessError, ValueError, KeyError, TypeError, AttributeError) as error:
        parser.exit(1, f'Cannot read the cluster-wide Ingress inventory ({type(error).__name__}). '
                       'Verify the context and cluster-wide list permission.\n')
    print(json.dumps(result, indent=2))
    return 0 if result['state'] == 'no-matching-ingress-rule' else 2


if __name__ == '__main__':
    sys.exit(main())
