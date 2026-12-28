package stationrelease

import (
	"encoding/json"
	"encoding/pem"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestMacUpdateParent(t *testing.T) {
	server := httptest.NewTLSServer(nil)
	defer server.Close()
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	const base = "https://mirror.example.test/repository/test/releases"
	write := func(root, name string, b []byte) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, name), b, 0600); err != nil {
			t.Fatal(err)
		}
	}
	bundle := func(addr, version string, cert []byte) string {
		t.Helper()
		root := t.TempDir()
		cfg := object{"nexus_base": addr}
		if cert != nil {
			cfg["nexus_ca"] = true
			write(root, "update-nexus-ca.pem", cert)
		}
		data, _ := json.Marshal(cfg)
		write(root, "update-channel.json", data)
		write(root, "release-edition.txt", []byte("internal\n"))
		record, _ := json.Marshal(object{"version": version, "profile": "macos-complete", "platform": "darwin-arm64", "offline_updates": false, "titanx_worker": true})
		write(root, "installation.json", record)
		return root
	}
	previous := bundle(base+"/macos", "1.0.0", ca)
	next := bundle(base, "1.0.1", ca)
	if !MacUpdateParent(previous, next) {
		t.Fatal("rejected exact parent")
	}
	for name, pair := range map[string][2]string{
		"reverse":         {next, previous},
		"same-version":    {previous, bundle(base, "1.0.0", ca)},
		"older":           {previous, bundle(base, "0.9.9", ca)},
		"other-parent":    {previous, bundle(base+"/other", "1.0.1", ca)},
		"other-origin":    {previous, bundle("https://other.example.test/repository/test/releases", "1.0.1", ca)},
		"repeated-suffix": {bundle(base+"/macos/macos", "1.0.0", ca), bundle(base+"/macos", "1.0.1", ca)},
		"trailing-slash":  {bundle(base+"/macos/", "1.0.0", ca), next},
		"other-ca-file":   {previous, bundle(base, "1.0.1", append(ca, '\n'))},
		"removed-ca":      {previous, bundle(base, "1.0.1", nil)},
	} {
		if MacUpdateParent(pair[0], pair[1]) {
			t.Errorf("accepted %s", name)
		}
	}
	for name, value := range map[string]string{
		"release-edition.txt":   "community",
		"station-defaults.json": `{"DECKLAB_DEVICE_AGENT_URL":"https://agent.example.test"}`,
		"fleet-center.json":     `{"url":"https://center.example.test"}`,
		"update-channel.json":   `{"nexus_base":"` + base + `","nexus_ca":true,"override":true}`,
		"installation.json":     `{"version":"1.0.1","platform":"darwin-arm64","profile":"macos-complete","titanx_worker":true,"offline_updates":true}`,
	} {
		changed := bundle(base, "1.0.1", ca)
		write(changed, name, []byte(value))
		if MacUpdateParent(previous, changed) {
			t.Errorf("accepted change to %s", name)
		}
	}
}
