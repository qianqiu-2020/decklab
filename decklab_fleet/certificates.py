"""Issue server certificates for addresses assigned by the center operator."""
from datetime import datetime, timedelta, timezone
import ipaddress
from pathlib import Path
import re
import shutil
import subprocess
import tempfile

from .store import FleetError


def certificate_name(value):
    if not isinstance(value, str) or not value.isascii():
        raise ValueError('certificate address must be an IP address or DNS name')
    try:
        address = ipaddress.ip_address(value)
    except ValueError:
        labels = value.lower().split('.')
        if (len(value) > 253 or len(labels) < 2 or re.fullmatch(r'(?:[0-9]+|0x[0-9a-f]+)', labels[-1])
                or any(not re.fullmatch(r'[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?', label) for label in labels)):
            raise ValueError('certificate address must be an IP address or DNS name') from None
        return '.'.join(labels)
    if (address.is_loopback or address.is_unspecified or address.is_multicast or address.is_link_local
            or '%' in str(address) or getattr(address, 'ipv4_mapped', None)):
        raise ValueError('certificate IP must be a usable unicast address of the station')
    return str(address)


def san_name(value):
    from cryptography import x509

    try:
        return x509.IPAddress(ipaddress.ip_address(value))
    except ValueError:
        return x509.DNSName(value)


class StationIssuer:
    def __init__(self, chain_file, key_file, allowed_ranges, allowed_domains):
        from cryptography import x509
        from cryptography.hazmat.primitives import serialization

        self.networks = tuple(ipaddress.ip_network(value) for value in allowed_ranges)
        self.domains = tuple(certificate_name(value) for value in allowed_domains)
        if not self.networks and not self.domains:
            raise ValueError('Configure at least one allowed station IP range or DNS suffix')
        if any(not isinstance(san_name(value), x509.DNSName) for value in self.domains):
            raise ValueError('DNS suffixes must be domain names')
        self.openssl = shutil.which('openssl')
        if self.openssl is None:
            raise ValueError('Station certificate issuance requires the OpenSSL command')
        chain = x509.load_pem_x509_certificates(Path(chain_file).read_bytes())
        self.key = serialization.load_pem_private_key(Path(key_file).read_bytes(), password=None)
        self.issuer, self.root = chain[0], chain[-1]
        if self.issuer.public_key() != self.key.public_key():
            raise ValueError('Station CA key does not match the issuing certificate')
        self.root.verify_directly_issued_by(self.root)
        for index, cert in enumerate(chain):
            constraints = cert.extensions.get_extension_for_class(x509.BasicConstraints).value
            usage = cert.extensions.get_extension_for_class(x509.KeyUsage).value
            if not constraints.ca or not usage.key_cert_sign or (
                    constraints.path_length is not None and constraints.path_length < index):
                raise ValueError('Invalid station CA chain')
            if index + 1 < len(chain):
                cert.verify_directly_issued_by(chain[index + 1])
        self.chain = chain
        pem = serialization.Encoding.PEM
        self.intermediates = ''.join(cert.public_bytes(pem).decode('ascii') for cert in chain[:-1])
        self.trust = self.root.public_bytes(pem).decode('ascii')

    def _verify_chain(self, leaf_pem, now):
        # OpenSSL checks every SAN and supports leading-dot DNS subtrees in CA constraints.
        try:
            with tempfile.TemporaryDirectory(prefix='decklab-verify-') as directory:
                root = Path(directory) / 'root.pem'
                root.write_text(self.trust, encoding='ascii')
                command = [self.openssl, 'verify', '-trusted', str(root), '-purpose', 'sslserver',
                           '-x509_strict', '-auth_level', '2', '-attime', str(now)]
                if self.intermediates:
                    chain = root.with_name('intermediates.pem')
                    chain.write_text(self.intermediates, encoding='ascii')
                    command.extend(['-untrusted', str(chain)])
                result = subprocess.run(command, input=leaf_pem, capture_output=True, timeout=5)
        except (OSError, subprocess.TimeoutExpired):
            raise FleetError(503, 'station-certificate-verifier-unavailable') from None
        if result.returncode != 0:
            raise FleetError(403, 'station-certificate-outside-issuer-constraints')

    def allowed(self, name):
        try:
            address = ipaddress.ip_address(name)
        except ValueError:
            return any(name == suffix or name.endswith('.' + suffix) for suffix in self.domains)
        return any(address in network for network in self.networks)

    def issue(self, request, names, now):
        from cryptography import x509
        from cryptography.hazmat.primitives import hashes, serialization
        from cryptography.hazmat.primitives.asymmetric import ec
        from cryptography.x509.oid import ExtendedKeyUsageOID

        if not names or any(not self.allowed(name) for name in names):
            raise FleetError(403, 'station-certificate-address-not-allowed')
        expected = [san_name(name) for name in names]
        try:
            csr = x509.load_pem_x509_csr(request.encode('ascii'))
            public_key = csr.public_key()
            if (not isinstance(public_key, ec.EllipticCurvePublicKey) or public_key.curve.name != 'secp256r1'
                    or not csr.is_signature_valid or len(csr.extensions) != 1
                    or list(csr.extensions.get_extension_for_class(x509.SubjectAlternativeName).value) != expected):
                raise ValueError()
        except (ValueError, x509.ExtensionNotFound, x509.DuplicateExtension):
            raise FleetError(400, 'invalid-station-certificate-request') from None
        now = datetime.fromtimestamp(now, timezone.utc)
        expires = min(now + timedelta(days=7), *(cert.not_valid_after_utc for cert in self.chain))
        starts = max(now - timedelta(minutes=5), *(cert.not_valid_before_utc for cert in self.chain))
        if starts > now or expires < now + timedelta(hours=1):
            raise FleetError(503, 'station-certificate-issuer-expires')
        certificate = (x509.CertificateBuilder().subject_name(x509.Name([])).issuer_name(self.issuer.subject)
                       .public_key(public_key).serial_number(x509.random_serial_number())
                       .not_valid_before(starts).not_valid_after(expires)
                       .add_extension(x509.SubjectAlternativeName(expected), critical=True)
                       .add_extension(x509.BasicConstraints(ca=False, path_length=None), critical=True)
                       .add_extension(x509.KeyUsage(True, False, False, False, False, False, False, None, None),
                                      critical=True)
                       .add_extension(x509.ExtendedKeyUsage([ExtendedKeyUsageOID.SERVER_AUTH]), critical=False)
                       .add_extension(x509.AuthorityKeyIdentifier.from_issuer_public_key(self.key.public_key()),
                                      critical=False)
                       .add_extension(x509.SubjectKeyIdentifier.from_public_key(public_key), critical=False)
                       .sign(self.key, hashes.SHA256()))
        leaf_pem = certificate.public_bytes(serialization.Encoding.PEM)
        self._verify_chain(leaf_pem, int(now.timestamp()))
        return {'chain': leaf_pem.decode('ascii') + self.intermediates,
                'root': self.trust, 'expires': int(expires.timestamp())}
