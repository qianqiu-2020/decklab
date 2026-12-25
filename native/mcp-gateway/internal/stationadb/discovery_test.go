package stationadb

import (
	"context"
	"decklab/mcp-gateway/internal/stationusb"
	"errors"
	"slices"
	"strings"
	"testing"
)

const fakeBoot = "01234567-0123-4567-8901-0123456789ab"
const twoPorts = "a device usb:2-2 transport_id:7\nb device usb:2-3 transport_id:8\nc device transport_id:9\n"

func sampleClient(raw string, seen *[]string) *Client {
	return &Client{
		Listing: func(context.Context) (string, error) { return raw, nil },
		Identify: func(_ context.Context, id string) (Device, error) {
			*seen = append(*seen, id)
			return Device{Serial: map[string]string{"7": "OTHER", "8": "TEST", "9": "NET"}[id], BootID: fakeBoot}, nil
		},
		Generation: func(string) stationusb.Instance { return stationusb.Instance{Address: 1, Node: 2} },
		ExtraUSB:   func(context.Context) ([]string, error) { return []string{"7", "8"}, nil },
	}
}
func TestDiscoveryIdentity(t *testing.T) {
	valid := "serial=TEST\nboot_id=" + fakeBoot + "\nuid=0\nmodel=demo\n"
	d, e := ParseIdentity(valid)
	if e != nil || d.UID != "0" || d.Model != "demo" {
		t.Fatal(e)
	}
	for _, data := range []string{valid + "serial=OTHER\n", valid + "boot_id=" + fakeBoot + "\n", "serial=TEST", strings.Replace(valid, "TEST", " TEST", 1), strings.Replace(valid, "TEST", "unknown", 1)} {
		if _, e := ParseIdentity(data); !errors.Is(e, ErrUnknown) {
			t.Fatal("unverified identity accepted")
		}
	}
}
func TestDiscoveryOrderAndScope(t *testing.T) {
	var seen []string
	c := sampleClient(twoPorts, &seen)
	q := Search{Serial: "TEST", Remembered: "2-2", Registered: "2-3"}
	d, e := c.Find(t.Context(), q)
	if e != nil || d.Port != "2-3" || !slices.Equal(seen, []string{"7", "8"}) {
		t.Fatal(d, e, seen)
	}
	seen = nil
	q.Previous = &d
	c.ExtraUSB = func(context.Context) ([]string, error) { t.Fatal("eager enumeration"); return nil, ErrListing }
	_, e = c.Find(t.Context(), q)
	if e != nil || !slices.Equal(seen, []string{"8"}) {
		t.Fatal(e, seen)
	}
	c = sampleClient(twoPorts, &seen)
	seen = nil
	q.Registered = "2-2"
	q.Fixed = true
	if _, e = c.Find(t.Context(), q); !errors.Is(e, ErrOffline) || !slices.Equal(seen, []string{"7"}) {
		t.Fatal("fixed port escaped", e, seen)
	}
	q = Search{Serial: "TEST", Strict: true}
	seen = nil
	d, e = c.Find(t.Context(), q)
	if e != nil || d.Transport != "8" || slices.Contains(seen, "9") {
		t.Fatal("network candidate", e, seen)
	}
	c.Windows = true
	seen = nil
	d, e = c.Find(t.Context(), q)
	if e != nil || !strings.HasPrefix(d.Port, "win-") || slices.Contains(seen, "9") {
		t.Fatal("Windows selection", e, seen)
	}
}
func TestDiscoveryGuardPort(t *testing.T) {
	var seen []string
	c := sampleClient("a device usb:2-2 transport_id:7\n", &seen)
	q := Search{Serial: "TEST", Registered: "2-2", GuardPort: true}
	if _, err := c.Find(t.Context(), q); !errors.Is(err, ErrChanged) {
		t.Fatal("different board on registered cable treated as absent", err)
	}
	q.Registered, q.Remembered = "2-5", "2-2"
	if _, err := c.Find(t.Context(), q); !errors.Is(err, ErrChanged) {
		t.Fatal("conflict on last verified cable", err)
	}
	q.Remembered = ""
	if _, err := c.Find(t.Context(), q); !errors.Is(err, ErrOffline) {
		t.Fatal("unrelated board blocked a separate channel", err)
	}
	c = sampleClient(twoPorts, &seen)
	q.Registered = "2-2"
	if d, err := c.Find(t.Context(), q); err != nil || d.Port != "2-3" || d.Serial != q.Serial {
		t.Fatal("verified move was lost", d, err)
	}
	c.Windows = true
	q.Registered = ""
	d, err := c.Find(t.Context(), q)
	if err != nil || !strings.HasPrefix(d.Port, "win-") {
		t.Fatal("expected verified logical transport", d, err)
	}
	q.Registered = d.Port
	c.ExtraUSB = func(context.Context) ([]string, error) { return []string{"7"}, nil }
	if _, err := c.Find(t.Context(), q); !errors.Is(err, ErrOffline) {
		t.Fatal("shared logical port treated as physical cable", err)
	}
}

func TestDiscoveryUnknownIsNotOffline(t *testing.T) {
	for _, kind := range []string{"duplicate", "timeout", "late change", "multiple", "auto recovery", "no instance", "unknown boot"} {
		t.Run(kind, func(t *testing.T) {
			var seen []string
			raw := twoPorts
			if kind == "multiple" {
				raw += "d device usb:2-3 transport_id:12\n"
			}
			c := sampleClient(raw, &seen)
			q := Search{Serial: "TEST", Registered: "2-3", Strict: kind != "auto recovery"}
			if !q.Strict {
				q.Remembered = "2-2"
			}
			orig := c.Identify
			c.Identify = func(ctx context.Context, id string) (Device, error) {
				if id == "7" {
					switch kind {
					case "duplicate":
						return Device{Serial: "TEST", BootID: fakeBoot}, nil
					case "timeout", "auto recovery":
						return Device{}, context.DeadlineExceeded
					case "unknown boot":
						return Device{Serial: "OTHER"}, nil
					}
				}
				return orig(ctx, id)
			}
			if kind == "late change" || kind == "no instance" {
				c.Generation = func(string) stationusb.Instance {
					if len(seen) > 0 || kind == "no instance" {
						return stationusb.Instance{}
					}
					return stationusb.Instance{Address: 1, Node: 1}
				}
			}
			d, e := c.Find(t.Context(), q)
			if kind == "auto recovery" {
				if e != nil || d.Port != "2-3" {
					t.Fatal(e)
				}
			} else if e == nil || errors.Is(e, ErrOffline) {
				t.Fatal("ambiguity accepted or eligible for recovery", e)
			}
		})
	}
}
