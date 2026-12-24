package stationdns

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/netip"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

func testServer(t *testing.T) *Server {
	t.Helper()
	records := map[string][]netip.Addr{
		"bench.stations.example.test": {netip.MustParseAddr("192.0.2.10"), netip.MustParseAddr("2001:db8::10")},
		"named.stations.example.test": nil,
	}
	server, err := New(Config{Zone: "Stations.Example.Test.", Nameservers: []string{"ns1.example.test", "ns2.example.test"},
		Now: func() time.Time { return time.Unix(1800000000, 0) },
		Lookup: func(_ context.Context, name string) ([]netip.Addr, bool, error) {
			if name == "broken.stations.example.test" {
				return nil, false, errors.New("database unavailable")
			}
			addresses, found := records[name]
			return addresses, found, nil
		}})
	if err != nil {
		t.Fatal(err)
	}
	return server
}

func query(t *testing.T, name string, kind dnsmessage.Type, edns bool) []byte {
	t.Helper()
	builder := dnsmessage.NewBuilder(nil, dnsmessage.Header{ID: 4242, RecursionDesired: true})
	if err := builder.StartQuestions(); err != nil {
		t.Fatal(err)
	}
	if err := builder.Question(dnsmessage.Question{Name: dnsmessage.MustNewName(name), Type: kind, Class: dnsmessage.ClassINET}); err != nil {
		t.Fatal(err)
	}
	if edns {
		if err := addOPT(&builder); err != nil {
			t.Fatal(err)
		}
	}
	message, err := builder.Finish()
	if err != nil {
		t.Fatal(err)
	}
	return message
}

func parse(t *testing.T, raw []byte) dnsmessage.Message {
	t.Helper()
	var message dnsmessage.Message
	if err := message.Unpack(raw); err != nil {
		t.Fatalf("unpack response: %v", err)
	}
	if message.ID != 4242 || !message.Response {
		t.Fatalf("response header: %+v", message.Header)
	}
	return message
}

func TestAnswersStationAddressesAuthoritatively(t *testing.T) {
	server := testServer(t)
	ctx := context.Background()

	reply := parse(t, server.Answer(ctx, query(t, "BENCH.stations.example.test.", dnsmessage.TypeA, true), udpPayload))
	if reply.RCode != dnsmessage.RCodeSuccess || !reply.Authoritative || len(reply.Answers) != 1 {
		t.Fatalf("A reply: %+v", reply)
	}
	if a := reply.Answers[0].Body.(*dnsmessage.AResource).A; netip.AddrFrom4(a) != netip.MustParseAddr("192.0.2.10") ||
		reply.Answers[0].Header.TTL != 1 || reply.Answers[0].Header.Name.String() != "BENCH.stations.example.test." {
		t.Fatalf("A record: %+v", reply.Answers[0])
	}
	if len(reply.Additionals) != 1 || reply.Additionals[0].Header.Type != dnsmessage.TypeOPT {
		t.Fatalf("EDNS query must receive an OPT record: %+v", reply.Additionals)
	}

	reply = parse(t, server.Answer(ctx, query(t, "bench.stations.example.test.", dnsmessage.TypeAAAA, false), udpPayload))
	if len(reply.Answers) != 1 || netip.AddrFrom16(reply.Answers[0].Body.(*dnsmessage.AAAAResource).AAAA) != netip.MustParseAddr("2001:db8::10") {
		t.Fatalf("AAAA reply: %+v", reply.Answers)
	}
	if len(reply.Additionals) != 0 {
		t.Fatalf("plain DNS query received EDNS: %+v", reply.Additionals)
	}
}

func TestNegativeAnswersCarryTheZoneSOA(t *testing.T) {
	server := testServer(t)
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		kind dnsmessage.Type
		code dnsmessage.RCode
	}{
		{"missing.stations.example.test.", dnsmessage.TypeA, dnsmessage.RCodeNameError},
		{"named.stations.example.test.", dnsmessage.TypeA, dnsmessage.RCodeSuccess},
		{"bench.stations.example.test.", dnsmessage.TypeTXT, dnsmessage.RCodeSuccess},
		{"stations.example.test.", dnsmessage.TypeA, dnsmessage.RCodeSuccess},
	} {
		reply := parse(t, server.Answer(ctx, query(t, tc.name, tc.kind, false), udpPayload))
		if reply.RCode != tc.code || !reply.Authoritative || len(reply.Answers) != 0 || len(reply.Authorities) != 1 {
			t.Fatalf("%s %v: %+v", tc.name, tc.kind, reply)
		}
		soa, ok := reply.Authorities[0].Body.(*dnsmessage.SOAResource)
		if !ok || reply.Authorities[0].Header.Name.String() != "stations.example.test." || soa.NS.String() != "ns1.example.test." ||
			reply.Authorities[0].Header.TTL != 1 || soa.MinTTL != 1 || soa.Serial != 1800000000 {
			t.Fatalf("%s SOA: %+v", tc.name, reply.Authorities[0])
		}
	}
}

func TestZoneApexPublishesSOAAndNameServers(t *testing.T) {
	server := testServer(t)
	ctx := context.Background()
	reply := parse(t, server.Answer(ctx, query(t, "stations.example.test.", dnsmessage.TypeNS, false), udpPayload))
	if len(reply.Answers) != 2 || reply.Answers[0].Header.TTL != 60 || reply.Answers[1].Header.TTL != 60 ||
		reply.Answers[0].Body.(*dnsmessage.NSResource).NS.String() != "ns1.example.test." ||
		reply.Answers[1].Body.(*dnsmessage.NSResource).NS.String() != "ns2.example.test." {
		t.Fatalf("NS reply: %+v", reply.Answers)
	}
	reply = parse(t, server.Answer(ctx, query(t, "stations.example.test.", dnsmessage.TypeSOA, false), udpPayload))
	if len(reply.Answers) != 1 || reply.Answers[0].Header.Type != dnsmessage.TypeSOA {
		t.Fatalf("SOA reply: %+v", reply.Answers)
	}
}

func TestRefusesOtherZonesAndReportsLookupFailure(t *testing.T) {
	server := testServer(t)
	ctx := context.Background()
	for _, name := range []string{"example.test.", "otherstations.example.test.", "bench.example.test."} {
		reply := parse(t, server.Answer(ctx, query(t, name, dnsmessage.TypeA, false), udpPayload))
		if reply.RCode != dnsmessage.RCodeRefused || reply.Authoritative {
			t.Fatalf("%s: %+v", name, reply.Header)
		}
	}
	reply := parse(t, server.Answer(ctx, query(t, "broken.stations.example.test.", dnsmessage.TypeA, false), udpPayload))
	if reply.RCode != dnsmessage.RCodeServerFailure || reply.Authoritative {
		t.Fatalf("lookup failure: %+v", reply.Header)
	}
	if server.Answer(ctx, []byte{1, 2, 3}, udpPayload) != nil {
		t.Fatal("a truncated header must not be answered")
	}
	response := server.Answer(ctx, query(t, "bench.stations.example.test.", dnsmessage.TypeA, false), udpPayload)
	if server.Answer(ctx, response, udpPayload) != nil {
		t.Fatal("responses must not be answered")
	}
}

func TestServesUDPAndTCP(t *testing.T) {
	server := testServer(t)
	packets, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	streams, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan error, 1)
	go func() { stopped <- server.ServeListeners(ctx, packets, streams) }()

	udp, err := net.Dial("udp", packets.LocalAddr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer udp.Close()
	udp.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := udp.Write(query(t, "bench.stations.example.test.", dnsmessage.TypeA, true)); err != nil {
		t.Fatal(err)
	}
	buffer := make([]byte, 2048)
	n, err := udp.Read(buffer)
	if err != nil {
		t.Fatal(err)
	}
	if reply := parse(t, buffer[:n]); len(reply.Answers) != 1 {
		t.Fatalf("UDP reply: %+v", reply)
	}

	tcp, err := net.Dial("tcp", streams.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer tcp.Close()
	tcp.SetDeadline(time.Now().Add(5 * time.Second))
	for range 2 {
		message := query(t, "bench.stations.example.test.", dnsmessage.TypeAAAA, false)
		if _, err := tcp.Write(append(binary.BigEndian.AppendUint16(nil, uint16(len(message))), message...)); err != nil {
			t.Fatal(err)
		}
		var size [2]byte
		if _, err := io.ReadFull(tcp, size[:]); err != nil {
			t.Fatal(err)
		}
		raw := make([]byte, binary.BigEndian.Uint16(size[:]))
		if _, err := io.ReadFull(tcp, raw); err != nil {
			t.Fatal(err)
		}
		if reply := parse(t, raw); len(reply.Answers) != 1 {
			t.Fatalf("TCP reply: %+v", reply)
		}
	}

	cancel()
	select {
	case err := <-stopped:
		if err != nil {
			t.Fatalf("shutdown: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("DNS server did not stop")
	}
}

func TestRejectsInvalidConfiguration(t *testing.T) {
	lookup := func(context.Context, string) ([]netip.Addr, bool, error) { return nil, false, nil }
	for _, config := range []Config{
		{Zone: "test", Nameservers: []string{"ns1.example.test"}, Lookup: lookup},
		{Zone: "stations.example.test", Lookup: lookup},
		{Zone: "stations.example.test", Nameservers: []string{"ns_1.example.test"}, Lookup: lookup},
		{Zone: "-bad.example.test", Nameservers: []string{"ns1.example.test"}, Lookup: lookup},
		{Zone: "stations.example.test", Nameservers: []string{"ns1.example.test"}},
	} {
		if _, err := New(config); err == nil {
			t.Fatalf("accepted %+v", config)
		}
	}
}
