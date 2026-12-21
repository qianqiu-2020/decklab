//go:build decklab_registry_slice

package stationcore

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestUsageSamples(t *testing.T) {
	raw := "cpu_before=1000 640\ncpu_after=1100 670\nmem=4096 3072\ndisk=1000 610\nhost_key_1=fixture-key\n"
	sample, keys := parseUsage(raw, "adb", 42)
	if keys != "fixture-key" || sample == nil || sample.At != 42 || sample.Source != "adb" || *sample.CPU != 70 || sample.Cores != nil || sample.Memory.Percent != 25 || sample.Memory.Used != "1024" || sample.Disk.Percent != 61 {
		t.Fatal(sample)
	}
	out, _ := json.Marshal(sample)
	if strings.Contains(string(out), "fixture-key") {
		t.Fatal("public key leaked into history")
	}
	for _, invalid := range []string{"cpu_before=100 10\ncpu_after=100 10\nmem=0 4\ndisk=invalid", "cpu_before=100 10 8\ncpu_after=110 11 4", "cpu_before=100 10\ncpu_after=110 21", "cpu_before=100 10\ncpu_after=110 9", "disk=100 101\nmem=7 -1", "disk=123456789012345678901 1"} {
		if sample, _ := parseUsage(invalid, "serial", 42); sample != nil {
			t.Fatal("invalid counters accepted", invalid)
		}
	}
	sample, _ = parseUsage("cpu_before=99999999999999999989 8\ncpu_after=99999999999999999999 16", "ssh", 42)
	if sample == nil || *sample.CPU != 20 {
		t.Fatal(sample)
	}
}

func TestUsageClusters(t *testing.T) {
	raw := "cpu_before=2000 1200 16\ncpu_after=3600 2160 16\ncpu_models=X100:8 A100:8\n"
	for i := range 16 {
		raw += fmt.Sprintf("cpu_type_%[1]d=%[2]s\ncpu_before_core_%[1]d=125 75\ncpu_after_core_%[1]d=225 %[3]d\n", i, []string{"X100", "A100"}[i%2], 115+40*(i%2))
	}
	sample, _ := parseUsage(raw, "adb", 4000)
	if sample == nil || sample.Cores == nil || sample.Cores.Used != 6.4 || len(sample.Cores.Models) != 2 || *sample.Cores.Models[0].Used != 4.8 || *sample.Cores.Models[1].Used != 1.6 {
		t.Fatal(sample)
	}
	summary := usageSummary([]usageSample{sample.usageSample})
	trend, _ := json.Marshal(summary["trend"])
	if string(trend) != `[[4000,40,null,null,{"A100":20,"X100":60}]]` {
		t.Fatal(string(trend))
	}
	sample, _ = parseUsage(strings.Replace(raw, "cpu_after_core_15", "missing", 1), "adb", 4000)
	if sample.Cores.Models[1].Percent != nil || sample.Cores.Models[0].Percent == nil {
		t.Fatal("incomplete clusters")
	}
	k1 := "cpu_before=1000 640 8\ncpu_after=1100 738 8\nmodel=fixture K1\n"
	sample, _ = parseUsage(k1, "adb", 4000)
	if sample.Cores.Used != 0.16 || len(sample.Cores.Models) != 1 || sample.Cores.Models[0].Name != "X60" || *sample.Cores.Models[0].Percent != 2 {
		t.Fatal(sample)
	}
	sample, _ = parseUsage(k1+"cpu_models=X100:8 A100:8\n", "adb", 4000)
	if len(sample.Cores.Models) != 0 {
		t.Fatal("wrong cluster counts")
	}
}

func TestRuntimeEthernet(t *testing.T) {
	links := ethernetLinks([]string{"eth0 0x1003 1 1000", "end1 0x1003 0 100", "eth2 0x1002 0 100", "lan3 0x1 - -", "enx123456789abc - 1 100", "eth5 0x1003 1 -1"}, "6")
	want := []ethernetLink{{"eth0", "up", 1000}, {"end1", "down", 0}, {"eth2", "disabled", 0}, {"lan3", "unknown", 0}, {"enx123456789abc", "unknown", 0}, {"eth5", "up", 0}}
	if len(links) != len(want) {
		t.Fatal(links)
	}
	for i, l := range links {
		if l != want[i] {
			t.Fatal(l, want[i])
		}
	}
	for _, raw := range []string{
		"lan=eth0 0x3 1 1000\n",
		"lan=eth0 0x3 1 1000\nlan_count=2",
		"lan=eth0 0x3 1 1000\nlan=eth0 0x3 0 -\nlan_count=2",
		"lan=eth0 0x3 1 1000\nlan=wlan0 0x3 0 -\nlan_count=2",
		"lan=<eth1> 0x3 1 1000\nlan_count=1",
		"lan=eth0123456789012 0x3 1 1000\nlan_count=1",
		strings.Repeat("lan=eth0 0x1 1 1000\n", 9) + "lan_count=9",
	} {
		ob, _ := parseUsage("mem=100 88\n"+raw, "serial", 100)
		if ob == nil || len(ob.observation.Ethernet) != 0 || ob.Memory.Percent != 12 {
			t.Error("invalid list or lost counters", raw)
		}
	}
	if ob, _ := parseUsage("lan=eth0 0x3 1 -\nlan_count=1", "serial", 101); ob == nil || ob.Memory != nil || ob.observation.Ethernet[0].State != "up" {
		t.Fatal(ob)
	}
}
