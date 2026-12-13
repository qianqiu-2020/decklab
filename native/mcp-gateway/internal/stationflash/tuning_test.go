package stationflash

import (
	"math"
	"os"
	"path/filepath"
	"testing"
)

func TestTuningCompatibility(t *testing.T) {
	root := t.TempDir()
	legacy := `{"version":1,"entries":[{"key":"k3@1-3","chip_family":"k3","measured_at":122,"tuning":{"codec":"DLZ1","usb_bps":21,"dlz_bps":70,"background":true},"measured":{"dlz_bps":70,"usb_bps":21},"predicted":{"mbps":77},"codecs":[{"name":"dlz1"}]},{"key":"k3@1-4","chip_family":"k3","measured_at":150,"tuning":{"codec":"raw","usb_bps":99}}]}`
	if e := os.WriteFile(filepath.Join(root, "tuning.json"), []byte(legacy), 0600); e != nil {
		t.Fatal(e)
	}
	s := new(TuningStore)
	d := Document{"port_path": []int{1, 3}}
	cfg := s.Find(root, d)
	if cfg["scope"] != "port" || sub(cfg, "tuning")["codec"] != "gzip" || len(sub(cfg, "predicted")) != 0 || len(cfg["codecs"].([]any)) != 0 || sub(cfg, "measured")["dlz_bps"] != nil {
		t.Fatal(cfg)
	}
	if !UseUSB2(d, "auto", " 1.3, 1.2 ") || UseUSB2(d, "auto", "1.30") || !UseUSB2(d, "usb2", "") {
		t.Fatal("bad USB speed selection")
	}
	cfg, e := s.Forget(root, d)
	if e != nil || cfg["scope"] != "chip" || sub(cfg, "tuning")["codec"] != "raw" {
		t.Fatal(cfg, e)
	}
	for _, v := range []Document{{"usb_bps": false}, {"unknown": nil}, {"codec": "zstd"}, {"gzip_level": true}, {"run_bytes": 1.5}, {"background": 1}, {"write_bps": -1}, {"gzip_bps": 1e12}, {"usb_bps": math.NaN()}} {
		if v["codec"] == nil {
			v["codec"] = "raw"
		}
		if v["usb_bps"] == nil {
			v["usb_bps"] = 1
		}
		if NormalizeTuning(v) != nil {
			t.Errorf("invalid tuning %v", v)
		}
	}
}
