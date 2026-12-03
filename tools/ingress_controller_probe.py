"""Verify a rendered station upstream from a named running Linux ingress-nginx controller."""
import hashlib
import json
import secrets
import ssl
import subprocess

if __package__:
    from .check_station_https import CheckError, require, verify_upstream_challenge
else:
    from check_station_https import CheckError, require, verify_upstream_challenge


def controller_identity(kubectl, pod, container):
    try:
        reply = subprocess.run([*kubectl, 'get', 'pod', pod, '-o', 'json'],
                               capture_output=True, timeout=10)
    except subprocess.TimeoutExpired:
        raise CheckError('Timed out reading the selected ingress controller Pod') from None
    require(reply.returncode == 0, 'Cannot read the selected ingress controller Pod in this context')
    record = json.loads(reply.stdout)
    meta, status = record['metadata'], record['status']
    labels = meta.get('labels', {})
    require(meta.get('name') == pod and meta.get('uid') and not meta.get('deletionTimestamp')
            and labels.get('app.kubernetes.io/name') == 'ingress-nginx'
            and labels.get('app.kubernetes.io/component') == 'controller'
            and status.get('phase') == 'Running'
            and any(c.get('type') == 'Ready' and c.get('status') == 'True' for c in status.get('conditions', []))
            and any(c.get('name') == container and c.get('ready') for c in status.get('containerStatuses', [])),
            'Select a ready ingress-nginx controller Pod and container')
    return {'pod_uid': meta['uid'], 'pod_ip': status.get('podIP'), 'node_ip': status.get('hostIP')}


def check_controller_upstream(options, ca):
    namespace, pod = options.gateway_pod.split('/')
    kubectl = ['kubectl', '--context=' + options.kube_context, '--request-timeout=8s', '-n', namespace]
    container = options.gateway_container
    before = controller_identity(kubectl, pod, container)
    marker = '\nDECKLAB_' + secrets.token_hex(16) + '\n'
    authority = f'{options.upstream_name}:{options.upstream_port}'
    ip = str(options.upstream_ip)
    if options.upstream_ip.version == 6:
        ip = '[' + ip + ']'
    # Linux /proc/self/fd contains only numeric file names, never OpenSSL's
    # hashed CA names. The only trust roots for this request come from stdin.
    curl = ['curl', '--disable', '--silent', '--show-error', '--proto', '=https', '--noproxy', '*',
            '--connect-timeout', '3', '--max-time', '6', '--limit-rate', '32K', '--max-filesize', '8192',
            '--cacert', '/dev/stdin', '--capath', '/proc/self/fd', '--resolve', authority + ':' + ip,
            '--header', 'Host: ' + options.public_host, '--header', 'Origin: https://' + options.public_host,
            '--header', 'X-Forwarded-Proto: https', '--write-out',
            marker + '%{response_code}\n%header{www-authenticate}\n%{ssl_verify_result}\n%{certs}',
            'https://' + authority + '/api/access']
    try:
        reply = subprocess.run([*kubectl, 'exec', '-i', 'pod/' + pod, '-c', container, '--', *curl],
                               input=ca, capture_output=True, timeout=12)
    except subprocess.TimeoutExpired:
        raise CheckError('Timed out checking the station from the selected controller') from None
    if reply.returncode:
        raise CheckError(f'Controller upstream check failed (kubectl/curl exit {reply.returncode}); '
                         'check Pod exec access, curl support, TCP reachability, station CA and TLS name')
    require(len(reply.stdout) < 1024 * 1024, 'Controller response exceeded the certificate/report limit')
    body, delimiter, output = reply.stdout.partition(marker.encode('ascii'))
    require(delimiter and len(body) <= 8192, 'Controller returned an incomplete upstream report')
    fields = output.split(b'\n', 3)
    require(len(fields) == 4 and fields[0].isdigit() and fields[2] == b'0',
            'Controller did not return a verified TLS response')
    status = int(fields[0])
    verify_upstream_challenge(status, fields[1].decode('latin1'), body)
    begin, end = b'-----BEGIN CERTIFICATE-----', b'-----END CERTIFICATE-----'
    _, first, rest = fields[3].partition(begin)
    data, last, _ = rest.partition(end)
    require(first and last, 'Controller curl must report peer certificates (curl 7.88+ with OpenSSL)')
    leaf = ssl.PEM_cert_to_DER_cert((begin + data + end).decode('ascii'))
    require(controller_identity(kubectl, pod, container) == before,
            'Ingress controller changed while checking the station; repeat before activation')
    return {'leaf_sha256': hashlib.sha256(leaf).hexdigest(), 'http_status': status,
            'controller': {'namespace': namespace, 'pod': pod, 'container': container, **before}}
