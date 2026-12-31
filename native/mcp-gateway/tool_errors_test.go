package main

import (
	"strings"
	"testing"

	"decklab/mcp-gateway/internal/stationapi"
)

func TestLeaseCleanupGuidance(t *testing.T) {
	for _, tc := range []struct {
		code   string
		detail stationapi.Object
		hints  []string
	}{
		{"serial-input-held", stationapi.Object{"code": "serial-input-held"}, []string{"list_terminal_sessions", "manage_terminal_input", "observed=serial_input_owner.id", "get_input_owner"}},
		{"http-423", stationapi.Object{"blocking_task_id": "aabbccddeeff001122334455"}, []string{"get_task"}},
		{"lease-unconfirmed", stationapi.Object{"code": "lease-unconfirmed"}, []string{"get_input_owner", "Do not repeat an uncertain write", "action=release"}},
	} {
		t.Run(tc.code, func(t *testing.T) {
			fields, plain := failureDetails(&stationapi.Failure{Status: 423, Detail: tc.detail, Message: "HTTP 423: fixture"})
			if fields["code"] != tc.code || fields["blocking_task_id"] != tc.detail["blocking_task_id"] {
				t.Fatal(fields)
			}
			for _, want := range tc.hints {
				if !strings.Contains(fields["hint"].(string), want) || !strings.Contains(plain, want) {
					t.Fatal(plain)
				}
			}
		})
	}
}
