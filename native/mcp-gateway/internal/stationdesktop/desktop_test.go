package stationdesktop

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"decklab/mcp-gateway/internal/stationadb"
)

func TestLegacyRDPFields(t *testing.T) {
	c := Object{"provider": "rdp", "secret_url": "rdp+ntlm-password://LAB\\operator:demo@example.test:3390?autologon_confirm=0"}
	fields := Fields(c)
	if fields["host"] != "example.test" || fields["port"] != 3390 || fields["username"] != "LAB\\operator" ||
		fields["certificate_policy"] != "system" || fields["password_saved"] != true || has(fields, "secret_url") || has(fields, "password") {
		t.Fatal("legacy RDP endpoint not restored safely")
	}
}

func TestDesktopNativeCertificateAndHosts(t *testing.T) {
	hosts := Hosts(Object{"ips": []string{"lo 127.0.0.1", "docker0 192.0.2.1", "eth0 192.0.2.2/24", "eth0 192.0.2.2", "veth1 192.0.2.3", "eth1 fe80::1", "eth2 2001:db8::1/64"}})
	if !slices.Equal(hosts, []string{"192.0.2.2", "2001:db8::1"}) {
		t.Fatal("invalid address selection")
	}
	fixture := httptest.NewTLSServer(nil)
	defer fixture.Close()
	listener, e := net.Listen("tcp4", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	defer listener.Close()
	done := make(chan struct{})
	go func() {
		defer close(done)
		peer, e := listener.Accept()
		if e != nil {
			return
		}
		defer peer.Close()
		if _, e = io.CopyN(io.Discard, peer, 19); e != nil {
			return
		}
		hello, _ := hex.DecodeString("030000130ed000000000000200080002000000")
		peer.Write(hello)
		conn := tls.Server(peer, fixture.TLS)
		conn.Handshake()
	}()
	var discover Discovery
	form := Object{"provider": "rdp", "host": "127.0.0.1", "port": listener.Addr().(*net.TCPAddr).Port}
	result, e := discover.Scan(t.Context(), "board", "attachment", hosts, form)
	if e != nil {
		t.Fatal(e)
	}
	<-done
	rows := result["candidates"].([]Object)
	hash := sha256.Sum256(fixture.Certificate().Raw)
	if len(rows) != 1 || rows[0]["certificate_sha256"] != hex.EncodeToString(hash[:]) || rows[0]["certificate_trusted"] != false {
		t.Fatal("observed certificate was not returned as untrusted")
	}
	form["username"], form["candidate_id"], form["certificate_sha256"] = "operator", rows[0]["id"], rows[0]["certificate_sha256"]
	if _, e = discover.Configure("board", "attachment", hosts, nil, form); !errors.Is(e, ErrChanged) {
		t.Fatal("new pin accepted without confirmation")
	}
	form["trust_certificate"] = true
	if _, e = discover.Configure("board", "changed", hosts, nil, form); !errors.Is(e, ErrChanged) {
		t.Fatal("stale candidate reused")
	}
	c, e := discover.Configure("board", "attachment", hosts, nil, form)
	if e != nil || Validate(Object{"boards": Object{"board": c}}) != nil || Fields(c)["certificate_policy"] != "pin" {
		t.Fatal("confirmed pin rejected")
	}
}

type desktopChannel struct {
	reply  string
	script string
}

func (c *desktopChannel) Engine() string { return "simulated" }
func (c *desktopChannel) Close() error   { return nil }
func (c *desktopChannel) Run(_ context.Context, script string, in io.Reader, out, stderr io.Writer) (int, error) {
	b, _ := io.ReadAll(in)
	c.script = script + "\n" + string(b)
	_, e := io.WriteString(out, c.reply)
	return 0, e
}

func TestDesktopNativeVerifiedLogin(t *testing.T) {
	d := stationadb.Device{Serial: "BOARD", Transport: "17", BootID: "12345678-0000-0000-0000-000000000001"}
	channel := new(desktopChannel)
	pin := strings.Repeat("a", 64)
	fixture := Object{"stage": "login", "username": "rdp", "password": "synthetic-value", "pin": pin, "port": 3389, "usb_handover_baseline": []any{}}
	raw, _ := json.Marshal(fixture)
	channel.reply = string(raw)
	saved := Object{"provider": "rdp", "transport": "usb", "allow_agent": true}
	c, stage, e := Login(t.Context(), channel, d, "adb", nil, saved, false, "login")
	if e != nil || stage != "login" || c["usb_rdp_endpoint"] != "17" || c["certificate_sha256"] != pin || c["allow_agent"] != true || c["certificate_policy"] != nil {
		t.Fatal("incorrect verified GNOME binding")
	}
	argv := c["usb_rdp_handover_argv"].([]string)
	if !strings.Contains(channel.script, "--usb-rdp") || !strings.Contains(channel.script, d.BootID) || !strings.Contains(argv[5], d.BootID) || strings.Contains(argv[5], "synthetic-value") {
		t.Fatal("unsafe transport handover")
	}
	channel.reply = `{"stage":"initial"}`
	c, stage, e = Login(t.Context(), channel, d, "adb", nil, saved, true, "")
	if e != nil || stage != "initial" || c != nil || !strings.Contains(channel.script, "--stage-only") {
		t.Fatal("incorrect stage-only query")
	}
	previous := Object{"provider": "vnc", "transport": "usb", "allow_agent": true}
	fixture["stage"] = "initial"
	raw, _ = json.Marshal(fixture)
	channel.reply = string(raw)
	c, stage, e = Login(t.Context(), channel, d, "adb", []string{"192.0.2.11"}, previous, false, "initial")
	if e != nil || stage != "initial" || c["provider"] != "rdp" || c["certificate_sha256"] != pin || previous["provider"] != "vnc" || previous["secret_url"] != nil {
		t.Fatal("initial setup should preserve the saved connection")
	}
	if c, _, e = Login(t.Context(), channel, d, "adb", []string{"192.0.2.11"}, previous, false, "login"); e != nil || c != nil {
		t.Fatal("initial setup accepted as system login")
	}
	channel.reply = `{"stage":"lxqt-initial","headless":true}`
	c, stage, e = Login(t.Context(), channel, d, "adb", nil, Object{"provider": "vnc", "transport": "usb"}, false, "")
	if e != nil || stage != "lxqt-initial" || c["display_kind"] != "virtual" || c["usb_vnc_argv"].([]string)[2] != d.Transport {
		t.Fatal("invalid WayVNC transport")
	}
}

func TestDesktopLoginAfterImageChange(t *testing.T) {
	d := stationadb.Device{Serial: "BOARD", Transport: "17", BootID: "12345678-0000-0000-0000-000000000001"}
	channel := &desktopChannel{reply: `{"stage":"lxqt-initial","headless":true}`}
	hosts := []string{"192.0.2.11"}
	rdp := Object{"provider": "rdp", "transport": "usb", "allow_agent": true, "engine": "freerdp",
		"certificate_policy": "accept", "text_input": "clipboard", "scale": 2}
	for _, saved := range []Object{rdp, nil} {
		c, stage, err := Login(t.Context(), channel, d, "adb", hosts, saved, false, "")
		if err != nil || stage != "lxqt-initial" || c["provider"] != "vnc" || c["transport"] != "usb" ||
			c["display_kind"] != "virtual" || c["usb_vnc_argv"] == nil || c["secret_url"] != nil ||
			c["engine"] != nil || c["certificate_policy"] != nil || c["text_input"] != nil {
			t.Fatal("verified USB connection did not select the current Bianbu display")
		}
		if saved != nil && (c["allow_agent"] != true || c["scale"] != 2 || saved["provider"] != "rdp" || saved["engine"] != "freerdp") {
			t.Fatal("protocol detection changed the saved configuration or dropped board settings")
		}
	}
	share := Object{"provider": "rdp", "secret_url": secretURL("rdp", hosts[0], 3390, "rdp", "")}
	if c, _, err := Login(t.Context(), channel, d, "adb", hosts, share, false, ""); err != nil || c != nil {
		t.Fatal("a saved network desktop share unexpectedly switched to USB")
	}
	for _, name := range []string{"lxqt-not-installed", "lxqt-unavailable"} {
		channel.reply = `{"stage":"` + name + `"}`
		for _, inspect := range []bool{true, false} {
			c, stage, err := Login(t.Context(), channel, d, "adb", hosts, rdp, inspect, "")
			if err != nil || stage != name || c != nil || !strings.Contains(channel.script, "\nreport_lxqt()\n") {
				t.Fatal("missing desktop was treated as an available seat")
			}
		}
	}
	channel.reply = `{"stage":"login","username":"rdp","password":"fixture","pin":"` + strings.Repeat("b", 64) + `","port":3389,"usb_handover_baseline":[]}`
	vnc := Object{"provider": "vnc", "transport": "usb"}
	c, stage, err := Login(t.Context(), channel, d, "adb", hosts, vnc, false, "")
	if err != nil || stage != "login" || c["provider"] != "rdp" || c["transport"] != "usb" ||
		c["usb_rdp_endpoint"] != d.Transport || c["usb_rdp_handover_argv"] == nil || !strings.Contains(channel.script, "--usb-rdp") ||
		c["certificate_sha256"] != strings.Repeat("b", 64) || !strings.Contains(str(c, "secret_url"), "127.0.0.1:3389") ||
		vnc["provider"] != "vnc" || vnc["secret_url"] != nil {
		t.Fatal("verified USB connection did not use the current GNOME login over USB")
	}
	c, stage, err = Login(t.Context(), channel, d, "adb", nil, nil, false, "")
	if err != nil || stage != "login" || c["provider"] != "rdp" || c["usb_rdp_endpoint"] != d.Transport || c["certificate_sha256"] != strings.Repeat("b", 64) {
		t.Fatal("verified USB recovery did not use the current GNOME login")
	}
}

func TestDesktopNativeReservation(t *testing.T) {
	var writes atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, value, ok := r.BasicAuth()
		if !ok || user != "operator" || value != "synthetic" {
			w.WriteHeader(401)
			return
		}
		lease := Object{"id": "lease", "task": "demo", "requester": "operator", "state": "reserved", "actions": []string{"desktop"}, "activity": "idle"}
		if r.Method == "POST" {
			writes.Add(1)
			w.WriteHeader(503)
			return
		}
		json.NewEncoder(w).Encode(Object{"data": []Object{{"id": "board", "lease": lease}}})
	}))
	defer server.Close()
	path := filepath.Join(t.TempDir(), "credentials")
	data, _ := json.Marshal(Object{"origin": server.URL, "username": "operator", "password": "synthetic"})
	if e := os.WriteFile(path, data, 0600); e != nil {
		t.Fatal(e)
	}
	r := Object{"credential_file": path, "origin": server.URL, "device_id": "board", "lease_id": "lease", "task": "demo", "requester": "operator"}
	c := Object{"reservation": r}
	if e := CheckReservation(t.Context(), c, "idle"); e != nil {
		t.Fatal(e)
	}
	if e := Activity(t.Context(), c, "running"); !errors.Is(e, ErrActivity) || writes.Load() != 1 {
		t.Fatal("lost mutation replayed")
	}
	r["task"] = "other"
	if e := CheckReservation(t.Context(), c); !errors.Is(e, ErrReservation) {
		t.Fatal("stale lease accepted")
	}
}

func TestDesktopAgentPolicy(t *testing.T) {
	var discovery Discovery
	if !AgentAllowed(nil) || AgentAllowed(Object{"allow_agent": "false"}) || AgentAllowed(Object{"allow_agent": nil}) {
		t.Fatal("only an absent policy may use the default")
	}
	for _, tc := range []struct {
		name         string
		old, request Object
		want         bool
	}{
		{"new", nil, Object{}, true},
		{"legacy", Object{"provider": "rdp", "transport": "usb"}, Object{}, true},
		{"preserve", Object{"allow_agent": false}, Object{}, false},
		{"disabled", nil, Object{"allow_agent": false}, false},
		{"reenabled", Object{"allow_agent": false}, Object{"allow_agent": true}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.request["provider"], tc.request["transport"] = "vnc", "usb"
			saved, e := discovery.Configure("BOARD", "current", nil, tc.old, tc.request)
			if e != nil || AgentAllowed(saved) != tc.want || Fields(saved)["allow_agent"] != tc.want {
				t.Fatalf("unexpected policy %v, %v", saved["allow_agent"], e)
			}
		})
	}
}

func TestDesktopAutomaticConnection(t *testing.T) {
	var discovery Discovery
	req := Object{"provider": "rdp", "transport": "auto"}
	c, err := discovery.Configure("BOARD", "link", nil, Object{"allow_agent": false, "secret_url": "obsolete"}, req)
	if err != nil || !Eligible(c, nil) || Validate(Object{"boards": Object{"BOARD": c}}) != nil || Fields(c)["transport"] != "auto" || AgentAllowed(c) || c["secret_url"] != nil {
		t.Fatal("automatic connection not saved safely", err)
	}
	for _, field := range []string{"host", "port", "password", "certificate_sha256", "reuse_password", "candidate_id"} {
		req[field] = "inapplicable"
		if _, err = discovery.Configure("BOARD", "link", nil, nil, req); err == nil {
			t.Fatal("accepted", field)
		}
		delete(req, field)
	}
	board := stationadb.Device{Serial: "BOARD", BootID: "12345678-0000-0000-0000-000000000001"}
	pin := strings.Repeat("b", 64)
	ch := &desktopChannel{reply: `{"stage":"login","username":"rdp","password":"synthetic-value","pin":"` + pin + `","port":3389}`}
	for _, bad := range []stationadb.Device{{Serial: "BOARD"}, {BootID: board.BootID}, {Serial: "BOARD", BootID: "wrong"}} {
		if _, _, e := LoginOverSSH(t.Context(), ch, bad, "192.0.2.10", false); e == nil {
			t.Fatal("accepted missing serial or boot proof")
		}
	}
	if _, _, e := LoginOverSSH(t.Context(), ch, board, "", false); e == nil || ch.script != "" {
		t.Fatal("attempted SSH login without a proven address")
	}
	cfg, stage, err := LoginOverSSH(t.Context(), ch, board, "192.0.2.10", false)
	if err != nil || stage != "login" || cfg["provider"] != "rdp" || cfg["certificate_sha256"] != pin || Fields(cfg)["host"] != "192.0.2.10" ||
		cfg["transport"] != nil || cfg["usb_rdp_endpoint"] != nil || !strings.Contains(ch.script, board.BootID) || !strings.Contains(ch.script, board.Serial) ||
		strings.Contains(ch.script, "synthetic-value") || strings.Contains(ch.script, "python3 -I - --usb-rdp") {
		t.Fatal("unverified SSH desktop")
	}
	ch.reply = `{"stage":"lxqt-desktop"}`
	if cfg, _, err := LoginOverSSH(t.Context(), ch, board, "192.0.2.10", false); err != nil || cfg["provider"] != "vnc" || cfg["usb_vnc_argv"] != nil || cfg["secret_url"] != nil || cfg["transport"] != nil {
		t.Fatal("expected a private SSH stream without a USB or network VNC endpoint")
	}
}
