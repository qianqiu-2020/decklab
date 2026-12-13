package main

import (
	"fmt"
	"strings"
)

type nativeError struct {
	code   uint32
	reason string
}

func (e *nativeError) Error() string { return "native RDP connection failed" }

// Report the specific native failure without forwarding a server message,
// an address, or a URL. Only known names and fixed descriptions may leave
// the worker, even when a different bridge is loaded during an upgrade.
func nativeReason(reason string) string {
	for _, item := range []string{
		"certificate: system trust or hostname verification rejected",
		"certificate: pinned SHA-256 or endpoint mismatch",
		"certificate: server certificate could not be parsed",
		"certificate: endpoint mismatch",
	} {
		if strings.HasPrefix(reason, item) {
			return item
		}
	}
	name, _, _ := strings.Cut(reason, ":")
	name = strings.TrimPrefix(name, "FREERDP_ERROR_")
	switch name {
	case "ERRCONNECT_AUTHENTICATION_FAILED", "ERRCONNECT_LOGON_FAILURE", "ERRCONNECT_WRONG_PASSWORD",
		"ERRCONNECT_ACCOUNT_DISABLED", "ERRCONNECT_ACCOUNT_EXPIRED", "ERRCONNECT_ACCOUNT_RESTRICTION",
		"ERRCONNECT_ACCOUNT_LOCKED_OUT", "ERRCONNECT_PASSWORD_EXPIRED", "ERRCONNECT_PASSWORD_MUST_CHANGE",
		"ERRCONNECT_LOGON_TYPE_NOT_GRANTED", "ERRCONNECT_NO_OR_MISSING_CREDENTIALS", "STATUS_LOGON_FAILURE",
		"ERRCONNECT_DNS_ERROR", "ERRCONNECT_DNS_NAME_NOT_FOUND", "ERRCONNECT_CONNECT_FAILED",
		"ERRCONNECT_TLS_CONNECT_FAILED", "ERRCONNECT_SECURITY_NEGO_CONNECT_FAILED", "ERRCONNECT_CONNECT_TRANSPORT_FAILED":
		return name
	}
	return ""
}

func (e *nativeError) describe(d object) {
	d["native_code"] = fmt.Sprintf("0x%08X", e.code)
	if name := nativeReason(e.reason); name != "" {
		d["native_reason"] = name
	}
	reason := strings.ToLower(e.reason)
	// Use the ABI's bounded reason for classification only.
	for _, rule := range []struct{ match, code, stage string }{
		{"certificate:", "desktop-certificate-rejected", "certificate"},
		{"errconnect_authentication", "desktop-authentication-failed", "authentication"},
		{"errconnect_logon", "desktop-authentication-failed", "authentication"},
		{"errconnect_wrong_password", "desktop-authentication-failed", "authentication"},
		{"errconnect_account_", "desktop-authentication-failed", "authentication"},
		{"errconnect_password_", "desktop-authentication-failed", "authentication"},
		{"errconnect_no_or_missing_credentials", "desktop-authentication-failed", "authentication"},
		{"status_logon_failure", "desktop-authentication-failed", "authentication"},
		{"errconnect_dns_", "desktop-dns-failed", "dns"},
		{"errconnect_tls_connect_failed", "desktop-tls-failed", "tls"},
		{"errconnect_security_nego_connect_failed", "desktop-protocol-failed", "negotiation"},
		{"errconnect_connect", "desktop-network-failed", "transport"},
	} {
		if strings.Contains(reason, rule.match) {
			d["code"], d["stage"], d["reason"] = rule.code, rule.stage, rule.code
			return
		}
	}
}
