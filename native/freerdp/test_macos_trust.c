/* SPDX-License-Identifier: Apache-2.0
 * The test root is private to one trust evaluation. No keychain changes.
 */
#include <assert.h>
#include <stdio.h>
#include "macos_trust.c"

int main(int argc, char** argv)
{
    assert(argc == 3);
    rdpCertificate* root = freerdp_certificate_new_from_file(argv[1]);
    rdpCertificate* server = freerdp_certificate_new_from_file(argv[2]);
    assert(root && server);
    CFArrayRef anchors = mac_certificates(root);
    CFArrayRef presented = mac_certificates(server);
    assert(anchors && CFArrayGetCount(anchors) == 1);
    assert(presented && CFArrayGetCount(presented) >= 2);
    assert(!dl_macos_verify_chain(server, NULL));
    SecTrustRef trust = mac_server_trust(presented);
    assert(trust);
    assert(SecTrustSetAnchorCertificates(trust, anchors) == errSecSuccess);
    assert(SecTrustSetAnchorCertificatesOnly(trust, true) == errSecSuccess);
    assert(SecTrustEvaluateWithError(trust, NULL));
    const char host[] = "desktop.example.test";
    const char other[] = "other.example.test";
    assert(freerdp_certificate_matches_hostname(server, host, sizeof(host) - 1));
    assert(!freerdp_certificate_matches_hostname(server, other, sizeof(other) - 1));
    CFRelease(trust);
    CFRelease(anchors);
    CFRelease(presented);
    freerdp_certificate_free(root);
    freerdp_certificate_free(server);
    puts("PASS: macOS rejected an untrusted chain, accepted the isolated trust anchor and checked hostnames");
    return 0;
}
