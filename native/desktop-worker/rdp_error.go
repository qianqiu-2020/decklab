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
func (e *nativeError) describe(d object) {
	d["native_code"] = fmt.Sprintf("0x%08X", e.code)
	reason := strings.ToLower(e.reason)
	// Use the ABI's bounded reason for classification only.
	for _, rule := range []struct{ match, code, stage string }{
		{"certificate:", "desktop-certificate-rejected", "certificate"},
		{"errconnect_authentication", "desktop-authentication-failed", "authentication"},
		{"errconnect_logon", "desktop-authentication-failed", "authentication"},
		{"errconnect_wrong_password", "desktop-authentication-failed", "authentication"},
		{"errconnect_account_", "desktop-authentication-failed", "authentication"},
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
