package stationuart

import (
	"bytes"
	"reflect"
	"strings"
	"testing"
)

func TestWindowsAttachmentMatchesInstalledIdentityAndSurvivesCOMRenumber(t *testing.T) {
	row := WindowsPort{Device: "COM12", Vendor: "1234", Product: "4321", Serial: "ABCD", Location: "2-1",
		Interface: " 调试接口\u202f(COM12) ", HardwareID: "USB VID:PID=04D2:10E1"}
	want := Port{Key: "usb-2-1-调试接口", Device: "COM12", Identity: [3]uint64{1203388150, 3529434142, 3095440030}}
	ports, err := windowsSnapshot([]WindowsPort{row})
	if err != nil || !reflect.DeepEqual(ports, []Port{want}) {
		t.Fatalf("first port = %v, %v; want %v", ports, err, want)
	}
	row.Device, row.Interface = "COM18", "调试接口 (COM18)"
	want.Device = "COM18"
	ports, err = windowsSnapshot([]WindowsPort{row})
	if err != nil || !reflect.DeepEqual(ports, []Port{want}) {
		t.Fatalf("renumbered port = %v, %v; want %v", ports, err, want)
	}
}

func TestWindowsAmbiguousUSBKeysStayByCOMAndNeverDuplicatePhysicalPort(t *testing.T) {
	first := WindowsPort{Device: "COM7", Location: "3-7", Serial: "a"}
	second := WindowsPort{Device: "COM12", Location: "3-7", Serial: "b"}
	ports, err := windowsSnapshot([]WindowsPort{first, second, first})
	if err != nil || len(ports) != 2 || ports[0].Key != "COM12" || ports[1].Key != "COM7" {
		t.Fatalf("ambiguous topology ports = %v, %v", ports, err)
	}
	second.Device = first.Device
	ports, err = windowsSnapshot([]WindowsPort{first, second, {Device: "COM8", Location: "3-7"}, {Device: ""}})
	if err != nil || len(ports) != 1 || ports[0].Device != "COM8" || ports[0].Key != "usb-3-7" {
		t.Fatalf("conflicting physical COM identities = %v, %v", ports, err)
	}
}

func TestIOServesMultipleRequestsAndRejectsInvalidMode(t *testing.T) {
	input := strings.NewReader(`{"mode":"missing"}
{"mode":"windows-snapshot","windows":[]}
`)
	var output bytes.Buffer
	if err := Run(input, &output); err != nil {
		t.Fatal(err)
	}
	want := "{\"version\":1,\"ports\":[],\"matches\":false,\"error\":\"UART discovery unavailable\"}\n" +
		"{\"version\":1,\"ports\":[],\"matches\":false}\n"
	if output.String() != want {
		t.Fatalf("response = %q; want %q", output.String(), want)
	}
}

func TestProjectionDistinguishesObservationsAndPreservesConnectionScope(t *testing.T) {
	evidence := LinkEvidence{UartAlive: true, UartLocation: "1-2", AdbState: "registered", AdbLocation: "2-1",
		FlashState: "verified", FlashAvailable: true, FlashConfigured: true, FlashSupported: true,
		IdentityConflict: true, SshAddress: true, SshService: true,
		ControlActions: []string{"reset"}, ControlProviders: []string{"external", "external"}}
	link := projectLinks(evidence)
	if link.Adb.State != "configured" || len(link.Adb.Capabilities) != 0 || link.Adb.Location != "2-1" {
		t.Fatalf("registered ADB was promoted: %+v", link.Adb)
	}
	if link.Fastboot.State != "ambiguous" || len(link.Fastboot.Capabilities) != 0 || !*link.Fastboot.Configured {
		t.Fatalf("conflicting serial was offered Fastboot: %+v", link.Fastboot)
	}
	if link.Ssh.State != "observed" || !reflect.DeepEqual(link.Ssh.Capabilities, []string{"ssh"}) {
		t.Fatalf("SSH observation = %+v", link.Ssh)
	}
	if !reflect.DeepEqual(link.Control.Capabilities, []string{"hardware-reset"}) ||
		!reflect.DeepEqual(*link.Control.Providers, []string{"external"}) {
		t.Fatalf("board control result = %+v", link.Control)
	}
	evidence.SerialOnly = true
	link = projectLinks(evidence)
	if link.Serial.State != "connected" || link.Adb != nil || link.Ssh != nil || link.Fastboot != nil || link.Control != nil {
		t.Fatalf("connection-only result = %+v", link)
	}
}
