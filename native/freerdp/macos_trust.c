/* SPDX-License-Identifier: Apache-2.0
 * Chain verifier for the Apple silicon desktop adapter. Keep FreeRDP's
 * hostname and IP matching, endpoint binding and pinned SHA-256 checks in
 * decklab_rdp.c. Only replace the POSIX CA directory lookup on macOS.
 */
#include <CoreFoundation/CoreFoundation.h>
#include <Security/SecCertificate.h>
#include <Security/SecPolicy.h>
#include <Security/SecTrust.h>
#include <limits.h>
#include <stdlib.h>
#include <openssl/pem.h>
#include <freerdp/crypto/certificate.h>

static CFArrayRef mac_certificates(const rdpCertificate* certificate)
{
    size_t size = 0;
    char* pem = freerdp_certificate_get_pem(certificate, &size);
    BIO* chain = pem && size && size <= INT_MAX ? BIO_new_mem_buf(pem, (int)size) : NULL;
    CFMutableArrayRef result = NULL;
    if (!chain) goto done;
    result = CFArrayCreateMutable(NULL, 0, &kCFTypeArrayCallBacks);
    if (!result) goto done;
    /* The leaf is first. Intermediates are chain candidates, never anchors. */
    while (BIO_ctrl_pending(chain)) {
        X509* entry = PEM_read_bio_X509(chain, NULL, NULL, NULL);
        unsigned char* der = NULL;
        int length = entry ? i2d_X509(entry, &der) : 0;
        CFDataRef data = length > 0 ? CFDataCreate(NULL, der, length) : NULL;
        SecCertificateRef item = data ? SecCertificateCreateWithData(NULL, data) : NULL;
        if (data) CFRelease(data);
        OPENSSL_free(der);
        X509_free(entry);
        if (!item) {
            CFRelease(result);
            result = NULL;
            goto done;
        }
        CFArrayAppendValue(result, item);
        CFRelease(item);
    }
done:
    BIO_free(chain);
    free(pem);
    return result;
}

static SecTrustRef mac_server_trust(CFArrayRef certificates)
{
    if (!certificates || !CFArrayGetCount(certificates)) return NULL;
    SecPolicyRef policy = SecPolicyCreateSSL(true, NULL);
    SecTrustRef trust = NULL;
    if (!policy) return NULL;
    if (SecTrustCreateWithCertificates(certificates, policy, &trust) != errSecSuccess ||
        !trust || SecTrustSetNetworkFetchAllowed(trust, false) != errSecSuccess) {
        if (trust) CFRelease(trust);
        trust = NULL;
    }
    CFRelease(policy);
    return trust;
}

BOOL dl_macos_verify_chain(const rdpCertificate* certificate, const char* unused_directory)
{
    (void)unused_directory;
    if (!certificate) return FALSE;
    CFArrayRef certificates = mac_certificates(certificate);
    SecTrustRef trust = mac_server_trust(certificates);
    BOOL trusted = trust && SecTrustEvaluateWithError(trust, NULL);
    if (trust) CFRelease(trust);
    if (certificates) CFRelease(certificates);
    return trusted;
}
