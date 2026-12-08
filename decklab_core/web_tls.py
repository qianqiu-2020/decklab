"""A second public listener for the same Web handler and control-plane state."""
from contextlib import contextmanager
from datetime import datetime, timedelta, timezone
import ipaddress
import os
from pathlib import Path
import socket
import ssl
import sys
import tempfile
import threading
import time
from urllib.parse import urlsplit

from .httpd import WebTCPServer
from .network import https_listen_addresses, ip_address, lan_hosts, station_https_origin, url_host


def local_certificate(folder, hosts):
    from cryptography import x509
    from cryptography.hazmat.primitives import hashes, serialization
    from cryptography.hazmat.primitives.asymmetric import ec
    from cryptography.x509.oid import ExtendedKeyUsageOID, NameOID

    folder.mkdir(parents=True, mode=0o700, exist_ok=True)
    now = datetime.now(timezone.utc)
    pem = serialization.Encoding.PEM

    def issue(common_name, issuer=None, issuer_key=None):
        key = ec.generate_private_key(ec.SECP256R1())
        subject = x509.Name([x509.NameAttribute(NameOID.COMMON_NAME, common_name)])
        ca = issuer is None
        builder = (x509.CertificateBuilder().subject_name(subject)
                   .issuer_name(subject if ca else issuer.subject).public_key(key.public_key())
                   .serial_number(x509.random_serial_number()).not_valid_before(now - timedelta(minutes=10))
                   .not_valid_after(now + timedelta(days=3650 if ca else 365))
                   .add_extension(x509.SubjectKeyIdentifier.from_public_key(key.public_key()), critical=False)
                   .add_extension(x509.AuthorityKeyIdentifier.from_issuer_public_key(
                       key.public_key() if ca else issuer.public_key()), critical=False)
                   .add_extension(x509.BasicConstraints(ca=ca, path_length=0 if ca else None), critical=True)
                   .add_extension(x509.KeyUsage(not ca, False, False, False, False, ca, ca, None, None), critical=True))
        if not ca:
            builder = builder.add_extension(x509.SubjectAlternativeName(names), critical=False).add_extension(
                x509.ExtendedKeyUsage([ExtendedKeyUsageOID.SERVER_AUTH]), critical=False)
        cert = builder.sign(key if ca else issuer_key, hashes.SHA256())
        return cert.public_bytes(pem) + key.private_bytes(pem, serialization.PrivateFormat.PKCS8,
                                                          serialization.NoEncryption())

    names = []
    for host in sorted(set(hosts)):
        try:
            names.append(x509.IPAddress(ipaddress.ip_address(host)))
        except ValueError:
            names.append(x509.DNSName(host.encode('idna').decode('ascii')))

    def write_pem(path, value, *, create=False):
        with tempfile.NamedTemporaryFile(dir=folder, delete=False) as out:
            tmp = Path(out.name)
        try:
            with tmp.open('wb') as dest:
                dest.write(value)
                dest.flush()
                os.fsync(dest.fileno())
            if create:
                try:
                    os.link(tmp, path)  # Publish one complete identity across simultaneous first starts.
                except FileExistsError:
                    pass
            else:
                os.replace(tmp, path)
        finally:
            tmp.unlink(missing_ok=True)

    authority = folder / 'issuer.pem'
    if not authority.exists():
        write_pem(authority, issue('DeckLab Local CA'), create=True)
    issuer_pem = authority.read_bytes()
    issuer = x509.load_pem_x509_certificate(issuer_pem)
    leaf = folder / 'server.pem'
    current = x509.load_pem_x509_certificate(leaf.read_bytes()) if leaf.exists() else None
    expires = (current.not_valid_after_utc if hasattr(current, 'not_valid_after_utc')
               else current.not_valid_after.replace(tzinfo=timezone.utc)) if current else now
    if (not current or set(current.extensions.get_extension_for_class(x509.SubjectAlternativeName).value) != set(names)
            or expires <= now + timedelta(days=30)):
        key = serialization.load_pem_private_key(issuer_pem[issuer_pem.index(b'-----BEGIN PRIVATE KEY'):], None)
        write_pem(leaf, issue('DeckLab Web', issuer, key))
    return leaf, issuer.public_bytes(serialization.Encoding.DER)


class WebTLSListener(WebTCPServer):
    def tls_context(self, request):
        managed = self.managed.active if self.managed else None
        if managed and managed['expires'] > time.time():
            return managed['context']
        if self.local_identity:
            destination = str(ip_address(request.getsockname()[0]))
            if destination not in self.certificate_hosts:
                with self.certificate_lock:
                    if destination not in self.certificate_hosts:
                        hosts = self.certificate_hosts | {destination}
                        cert, _ = local_certificate(self.local_identity, hosts)
                        context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
                        context.load_cert_chain(cert)
                        self.context, self.certificate_hosts = context, hosts
        return self.context

    def finish_request(self, request, client_address):
        # Run the TLS handshake inside the bounded worker, not the accept loop.
        try:
            with self.tls_context(request).wrap_socket(request, server_side=True) as secured:
                self.RequestHandlerClass(secured, client_address, self.control)
        except (ssl.SSLError, ConnectionError, TimeoutError):
            pass


@contextmanager
def https_listener(control, base):
    bind = getattr(control, 'bind_host', control.server_address[0])
    listeners, workers = [], []
    managed = None
    original_handler = control.RequestHandlerClass
    phase, port = 'configuration', None
    control.https_status = {'state': 'disabled', 'port': 0}
    try:
        port = int(os.environ.get('DECKLAB_HTTPS_PORT', '8443'))
        if port:
            if not 1 <= port <= 65535 or port == control.server_address[1]:
                raise ValueError('HTTPS requires a separate port in 1..65535')
            tls_handler = original_handler
            dedicated_bind = os.environ.get('DECKLAB_HTTPS_BIND', '')
            addresses = https_listen_addresses(os.environ.get('DECKLAB_HTTPS_LISTEN_ADDRESSES', ''), bind)
            if addresses and dedicated_bind:
                raise ValueError('DECKLAB_HTTPS_BIND conflicts with DECKLAB_HTTPS_LISTEN_ADDRESSES')
            if dedicated_bind:
                if not ip_address(control.server_address[0]).is_loopback:
                    raise ValueError('DECKLAB_HTTPS_BIND requires HTTP bound to loopback')
                if not getattr(original_handler, 'auth_token', ''):
                    raise ValueError('DECKLAB_HTTPS_BIND requires a Web owner credential')
                bind = str(ip_address(dedicated_bind))

                class OrganizationHTTPS(original_handler):
                    organization_https = True
                    trust_loopback = False

                    # This port remains remote even for an on-host proxy or tunnel.
                    def _direct_loopback_origin(self):
                        return None

                tls_handler = OrganizationHTTPS
            phase = 'bind'
            for host in addresses or (bind,):
                listeners.append(WebTLSListener((host, port), tls_handler))
            phase = 'certificate'
            ctx = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
            cert = os.environ.get('DECKLAB_HTTPS_CERT')
            key = os.environ.get('DECKLAB_HTTPS_KEY')
            mode = os.environ.get('DECKLAB_HTTPS_CERT_MODE', 'auto')
            if mode not in ('auto', 'center-issued', 'provided', 'self-signed'):
                raise ValueError('invalid HTTPS certificate mode')
            if mode in ('center-issued', 'self-signed'):
                cert = key = None
            ca = None
            if bool(cert) != bool(key):
                raise ValueError('set both DECKLAB_HTTPS_CERT and DECKLAB_HTTPS_KEY')
            if mode == 'provided' and not cert:
                raise ValueError('provided HTTPS mode requires a certificate and a private key')
            identity = None
            wildcard = not addresses and bind in ('', '0.0.0.0', '::')
            if not cert:
                hosts = {'localhost', '127.0.0.1', '::1', socket.gethostname()}
                public = station_https_origin(os.environ.get('DECKLAB_PUBLIC_ORIGIN', ''))
                if public:
                    hosts.add(urlsplit(public).hostname)
                hosts.update(lan_hosts() if wildcard else addresses or (bind,))
                identity = Path(base) / 'web-tls'
                cert, ca = local_certificate(identity, hosts)
            ctx.load_cert_chain(cert, key or None)
            control.https_port, control.https_ca = port, ca
            control.organization_https_bind = bind if dedicated_bind else None
            control.https_status = {'state': 'active', 'port': port,
                                    'certificate': 'decklab-local' if ca else 'provided'}
            fleet = getattr(control, 'fleet_node', None)
            if ca and fleet and (mode == 'center-issued' or mode == 'auto' and fleet.deployment_center_configured):
                from .managed_web_certificate import ManagedWebCertificate

                def update_certificate(active, status):
                    result = {
                        'state': 'active', 'port': port, 'certificate': 'center-issued' if active else 'decklab-local',
                        'certificate_status': status,
                    }
                    if active:
                        result['certificate_expires'] = active['expires']
                    control.https_ca = active['root'] if active else ca
                    control.https_status = result

                managed = ManagedWebCertificate(base, fleet, port, deployment_only=mode == 'auto',
                                                update=update_certificate)
                managed.start()
                control.managed_web_certificate = managed
            for listener in listeners:
                listener.control = control
                listener.context = ctx
                listener.managed = managed
                listener.local_identity = identity if wildcard else None
                if listener.local_identity:
                    listener.certificate_hosts = hosts
                    listener.certificate_lock = threading.Lock()
                # Limit concurrent HTTPS requests across addresses of the same port.
                listener._workers = listeners[0]._workers
                worker = threading.Thread(target=listener.serve_forever, name='decklab-https', daemon=True)
                worker.start()
                workers.append(worker)
                print('decklab control on https://%s:%d/' % (url_host(listener.bind_host), port), flush=True)
    except (OSError, ValueError, ImportError) as error:
        for listener in listeners:
            listener.server_close()
        listeners.clear()
        managed = None
        control.https_status = {'state': 'failed', 'port': port, 'phase': phase}
        print('decklab: native HTTPS unavailable (%s); HTTP remains active' % error, file=sys.stderr, flush=True)
    try:
        yield
    finally:
        control.RequestHandlerClass = original_handler
        for listener, worker in zip(listeners, workers):
            listener.shutdown()
            worker.join()
            listener.server_close()
        if managed:
            managed.close()
