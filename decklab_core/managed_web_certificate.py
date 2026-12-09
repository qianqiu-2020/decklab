"""Enroll and renew the Web certificate with the station's registered center."""
import ipaddress
from base64 import b64decode, b64encode
from datetime import timezone
import json
import os
from pathlib import Path
import ssl
import tempfile
import threading
import time

from .fleet_node_execution import FleetError
from .network import station_https_origin, url_host
from .web_settings import _disk_lock


def names_to_origins(names, port):
    if not isinstance(names, list) or not 1 <= len(names) <= 8 or not all(isinstance(n, str) for n in names):
        raise ValueError('Invalid station certificate addresses')
    origins = tuple(station_https_origin(f'https://{url_host(name)}:{port}') for name in names)
    if len(set(origins)) != len(origins):
        raise ValueError('Duplicate station certificate address')
    return origins


def san_names(names):
    from cryptography import x509

    values = []
    for name in names:
        try:
            values.append(x509.IPAddress(ipaddress.ip_address(name)))
        except ValueError:
            values.append(x509.DNSName(name))
    return values


def verify_tls_chain(server_context, root_pem, name):
    # Exercise the actual server context without opening a listener. OpenSSL
    # checks the entire chain and all SAN constraints during the handshake.
    trust = ssl.SSLContext(ssl.PROTOCOL_TLS_CLIENT)
    trust.verify_flags |= ssl.VERIFY_X509_STRICT
    trust.load_verify_locations(cadata=root_pem)
    client_to_server, server_to_client = ssl.MemoryBIO(), ssl.MemoryBIO()
    client = trust.wrap_bio(server_to_client, client_to_server, server_hostname=name)
    server = server_context.wrap_bio(client_to_server, server_to_client, server_side=True)
    for _ in range(8):
        try:
            client.do_handshake()
        except ssl.SSLWantReadError:
            pass
        try:
            server.do_handshake()
        except ssl.SSLWantReadError:
            continue
        client.do_handshake()
        return
    raise ssl.SSLError('Station certificate validation handshake did not complete')


class ManagedWebCertificate:
    def __init__(self, base, fleet, port, *, deployment_only, update):
        self.path = Path(base) / 'web-tls' / 'center-server.pem'
        self.fleet = fleet
        self.port = port
        self.deployment_only = deployment_only
        self.update = update
        self.active = None
        self._stop = threading.Event()
        self._wake = threading.Event()
        self._thread = threading.Thread(target=self._run, name='decklab-https-renewal', daemon=True)

    def identity(self):
        return self.fleet.certificate_identity(deployment_only=self.deployment_only)

    def _install_from_disk(self, identity):
        try:
            with self.path.open('rb') as src:
                record = json.loads(src.readline(32768))
            if record.get('identity') != list(identity) or record['expires'] <= time.time():
                return None
            origins = names_to_origins(record['names'], self.port)
            root = b64decode(record['root'], validate=True)
            context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
            context.load_cert_chain(self.path)
        except (OSError, ValueError, TypeError, AttributeError, KeyError):
            return None
        return {'identity': identity, 'names': record['names'], 'expires': record['expires'],
                'origins': origins, 'context': context, 'root': root}

    def start(self):
        identity = self.identity()
        self.active = self._install_from_disk(identity) if identity else None
        self.update(self.active, 'checking')
        self._thread.start()

    def close(self):
        self._stop.set()
        self._wake.set()
        self._thread.join()

    def request_refresh(self):
        self._wake.set()

    def _run(self):
        while not self._stop.is_set():
            self._wake.clear()
            if self._stop.is_set():
                break
            self.refresh()
            self._wake.wait(60)

    def refresh(self):
        identity = self.identity()
        if not identity:
            self.active = None
            self.update(None, 'not-enrolled')
            return
        if self.active and (self.active['identity'] != identity or self.active['expires'] <= time.time()):
            self.active = None
        try:
            self.path.parent.mkdir(mode=0o700, parents=True, exist_ok=True)
            with _disk_lock(self.path):
                current = self._install_from_disk(identity)
                assignment = self.fleet.request_certificate(identity, {})
                names = assignment.get('names')
                names_to_origins(names, self.port)
                if not current or current['names'] != names or current['expires'] <= time.time() + 86400:
                    current = self._issue(identity, names)
                self.active = current
            self.update(self.active, 'active')
        except FleetError as error:
            if error.status in (401, 403, 409):
                self.active = None
            self.update(self.active, {401: 'registration-refused', 403: 'address-not-assigned',
                                      404: 'issuer-unavailable', 409: 'registration-changed'}.get(
                                          error.status, 'retrying'))
        except (ImportError, OSError, ValueError, TypeError, KeyError):
            self.update(self.active, 'retrying')

    def _issue(self, identity, names):
        from cryptography import x509
        from cryptography.hazmat.primitives import hashes, serialization
        from cryptography.hazmat.primitives.asymmetric import ec

        key = ec.generate_private_key(ec.SECP256R1())
        pem = serialization.Encoding.PEM
        expected = san_names(names)
        csr = (x509.CertificateSigningRequestBuilder().subject_name(x509.Name([]))
               .add_extension(x509.SubjectAlternativeName(expected), critical=True)
               .sign(key, hashes.SHA256()).public_bytes(pem).decode('ascii'))
        response = self.fleet.request_certificate(identity, {'csr': csr})
        if response.get('names') != names or self.identity() != identity:
            raise ValueError('Station certificate assignment changed')
        marker = b'-----END CERTIFICATE-----'
        *blocks, remaining = response['chain'].encode('ascii').split(marker)
        if not blocks or remaining.strip() or any(not block.strip().startswith(b'-----BEGIN CERTIFICATE-----') for block in blocks):
            raise ValueError('Invalid issued certificate chain')
        chain = [x509.load_pem_x509_certificate(block.strip() + b'\n' + marker + b'\n') for block in blocks]
        root = x509.load_pem_x509_certificate(response['root'].encode('ascii'))
        certificate = chain[0]
        valid_until = (certificate.not_valid_after_utc if hasattr(certificate, 'not_valid_after_utc')
                       else certificate.not_valid_after.replace(tzinfo=timezone.utc))
        expires = int(valid_until.timestamp())
        try:
            received_names = list(certificate.extensions.get_extension_for_class(x509.SubjectAlternativeName).value)
        except (x509.ExtensionNotFound, x509.DuplicateExtension):
            raise ValueError('Invalid certificate address extension') from None
        public_key = serialization.PublicFormat.SubjectPublicKeyInfo
        if (certificate.public_key().public_bytes(pem, public_key) != key.public_key().public_bytes(pem, public_key)
                or response.get('expires') != expires or received_names != expected):
            raise ValueError('Issued certificate differs from the station request')
        # OpenSSL ignores the metadata line preceding the PEM. Publish metadata,
        # certificate chain and local key in one atomic replacement.
        context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
        root_der = root.public_bytes(serialization.Encoding.DER)
        record = json.dumps({'identity': identity, 'names': names, 'expires': expires,
                             'root': b64encode(root_der).decode('ascii')}).encode('ascii')
        with tempfile.NamedTemporaryFile(dir=self.path.parent, delete=False) as stream:
            temporary = Path(stream.name)
        try:
            with temporary.open('wb') as stream:
                stream.write(record + b'\n')
                for cert in chain:
                    stream.write(cert.public_bytes(pem))
                stream.write(key.private_bytes(pem, serialization.PrivateFormat.PKCS8, serialization.NoEncryption()))
                stream.flush()
                os.fsync(stream.fileno())
            context.load_cert_chain(temporary)
            # Every SAN already matches the request. The handshake checks the
            # first name as a peer identity and applies CA constraints to all.
            verify_tls_chain(context, root.public_bytes(pem).decode('ascii'), names[0])
            os.replace(temporary, self.path)
        finally:
            temporary.unlink(missing_ok=True)
        return {'identity': identity, 'names': names, 'expires': expires,
                'origins': names_to_origins(names, self.port), 'context': context, 'root': root_der}
