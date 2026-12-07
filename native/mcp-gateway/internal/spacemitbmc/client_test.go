package spacemitbmc

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestPrepareRefusesAChangedMappingBeforeControl(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		switch {
		case r.Method == "POST" && r.URL.Path == "/api/v1/login":
			fmt.Fprint(w, `{"code":0,"data":{"access_token":"fixture-token"}}`)
		case r.Method == "GET" && r.URL.Path == "/api/v1/devices/name/board-1":
			if r.Header.Get("Authorization") != "Bearer fixture-token" {
				t.Error("control preflight lost the login receipt")
			}
			fmt.Fprint(w, `{"code":0,"data":{"name":"board-1","module_index":4,"adb_port":"usb:3-4.2","status":"online"}}`)
		default:
			t.Errorf("unexpected controller request: %s %s", r.Method, r.URL.RequestURI())
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer server.Close()
	target := Target{Origin: server.URL, Board: "board-1", ModuleIndex: 2, USBPort: "3-4.2", Action: "reset",
		Username: "fixture", Password: "fixture-password", TimeoutMS: 1000}
	session, err := Prepare(context.Background(), target)
	if session != nil || !errors.Is(err, ErrMappingChanged) || requests.Load() != 2 {
		t.Fatalf("control preflight = %v, %v, %d requests", session != nil, err, requests.Load())
	}
}

func TestObserveUsesOneBasicReadAndReportsOnlyVerifiedAvailability(t *testing.T) {
	tests := []struct {
		name, data   string
		status       int
		responseCode int
		want         Observation
	}{
		{"online", `{"name":"board-1","module_index":2,"adb_port":"usb:3-4.2","status":"online","power_state":"secret"}`, 200, 0, Observation{Reachable: true, IdentityVerified: true, Availability: "online"}},
		{"offline", `{"name":"board-1","module_index":2,"adb_port":"usb:3-4.2","status":"offline"}`, 200, 0, Observation{Reachable: true, IdentityVerified: true, Availability: "offline"}},
		{"unknown status", `{"name":"board-1","module_index":2,"adb_port":"usb:3-4.2","status":"elsewhere"}`, 200, 0, Observation{Reachable: true, IdentityVerified: true, Availability: "unknown"}},
		{"absent status", `{"name":"board-1","module_index":2,"adb_port":"usb:3-4.2"}`, 200, 0, Observation{Reachable: true, IdentityVerified: true, Availability: "unknown"}},
		{"other board", `{"name":"other","module_index":2,"adb_port":"usb:3-4.2","status":"online"}`, 200, 0, Observation{Reachable: true, Availability: "unknown"}},
		{"other module", `{"name":"board-1","module_index":1,"adb_port":"usb:3-4.2","status":"online"}`, 200, 0, Observation{Reachable: true, Availability: "unknown"}},
		{"other USB path", `{"name":"board-1","module_index":2,"adb_port":"usb:3-4.3","status":"online"}`, 200, 0, Observation{Reachable: true, Availability: "unknown"}},
		{"non-integer module", `{"name":"board-1","module_index":"2","adb_port":"usb:3-4.2","status":"online"}`, 200, 0, Observation{Reachable: true, Availability: "unknown"}},
		{"absent identity", `null`, 200, 0, Observation{Reachable: true, Availability: "unknown"}},
		{"rejected credentials", `null`, 401, 0, Observation{Availability: "unknown"}},
		{"application error", `null`, 200, 1, Observation{Availability: "unknown"}},
		{"redirect", `null`, 307, 0, Observation{Availability: "unknown"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				if r.Method != "GET" || r.URL.RequestURI() != "/api/v1/devices/name/board-1" || r.ContentLength != 0 {
					t.Errorf("unexpected BMC request: %s %s, body length %d", r.Method, r.URL.RequestURI(), r.ContentLength)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				if user, pass, ok := r.BasicAuth(); !ok || user != "fixture" || pass != "fixture:password" {
					t.Error("expected the configured Basic credentials")
				}
				if tc.status == http.StatusTemporaryRedirect {
					w.Header().Set("Location", "/api/v1/login")
				}
				w.WriteHeader(tc.status)
				fmt.Fprintf(w, `{"code":%d,"data":%s}`, tc.responseCode, tc.data)
			}))
			defer server.Close()
			target := Target{Origin: server.URL, Board: "board-1", ModuleIndex: 2, USBPort: "3-4.2",
				Username: "fixture", Password: "fixture:password", TimeoutMS: 1000}
			if got := Observe(context.Background(), target); got != tc.want {
				t.Errorf("Observe = %+v, want %+v", got, tc.want)
			}
			if got := requests.Load(); got != 1 {
				t.Errorf("BMC received %d requests, want 1", got)
			}
		})
	}
}

func TestObserveRejectsInventoryPlaceholderAsExpectedSerial(t *testing.T) {
	var reads atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reads.Add(1)
		fmt.Fprint(w, `{"code":0,"data":{"name":"board-1","module_index":2,"adb_port":"usb:3-4.2","status":"offline","serial":"UnKnow"}}`)
	}))
	defer server.Close()
	target := Target{Origin: server.URL, Board: "board-1", ModuleIndex: 2, USBPort: "3-4.2",
		ExpectedSerial: "UnKnow", Username: "fixture", Password: "fixture-password", TimeoutMS: 1000}
	if got := Observe(context.Background(), target); got != (Observation{Availability: "unknown"}) || reads.Load() != 0 {
		t.Fatalf("placeholder observation = %+v, %d requests", got, reads.Load())
	}
}
