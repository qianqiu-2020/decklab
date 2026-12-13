package stationusb

import "testing"

func TestWindowsPhysical(t *testing.T) {
	left := node{"path": "1-1", "connector": "A", "hub_ports": 10, "usb_id": "1000:1111", "revision": "1", "children": []node{{"path": "1-1.3"}}}
	right := node{"path": "2-1", "connector": "A", "hub_ports": 10, "usb_id": "1000:2222", "revision": "1"}
	build := func() node { return Physical([]node{{"children": []node{left, right}}}, false, nil)[0] }
	slots := build()["slots"].([]node)
	if len(slots) != 10 || slots[9]["port"] != "10" || slots[2]["device_path"] != "1-1.3" {
		t.Fatal(slots)
	}
	right["children"] = []node{{"path": "2-1.3"}}
	if build()["slots"] != nil {
		t.Fatal("ambiguous companion hub")
	}
	right["children"] = nil
	right["revision"] = ""
	if build()["slots"] != nil {
		t.Fatal("unverified companion hub")
	}
	left["children"] = []node{{"path": "1-1.3", "hub_ports": 3, "children": []node{{"path": "1-1.3.2"}}}}
	buses := []node{{"children": []node{left}}}
	if Physical(buses, false, nil)[0]["slots"] != nil {
		t.Fatal("unexpected unpaired hub")
	}
	slots = Physical(buses, true, nil)[0]["slots"].([]node)
	if len(slots) != 12 || slots[3]["device_path"] != "1-1.3.2" {
		t.Fatal(slots)
	}
	left["children"] = []node{{"path": "1-1.1", "network": []string{"test0"}, "billboard": true}}
	if Physical(buses, true, nil)[0]["kind"] != "dock" {
		t.Fatal("dock")
	}
}
