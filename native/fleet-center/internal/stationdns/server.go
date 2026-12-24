// Package stationdns answers authoritative queries for the workstation zone.
// Records come from the center database at query time, so an address change
// committed with a certificate assignment is visible to the next query.
package stationdns

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

// A workstation name may change hands immediately after certificate
// withdrawal. Keep both positive and negative address caching short.
const TTL = 1

// The authoritative servers themselves do not change on station rename.
const nameserverTTL = 60

const (
	udpPayload  = 1232
	maxTCPConns = 64
	tcpIdle     = 10 * time.Second
)

// Lookup returns the addresses for a fully qualified lowercase name without
// the trailing dot. found reports whether the name exists in the zone.
type Lookup func(ctx context.Context, name string) (addresses []netip.Addr, found bool, err error)

type Config struct {
	Zone        string
	Nameservers []string
	Lookup      Lookup
	Logger      *slog.Logger
	Now         func() time.Time
}

type Server struct {
	zone        string
	origin      dnsmessage.Name
	hostmaster  dnsmessage.Name
	nameservers []dnsmessage.Name
	lookup      Lookup
	logger      *slog.Logger
	now         func() time.Time
}

// CanonicalName lowercases a DNS name and checks each label.
func CanonicalName(value string) (string, error) {
	name := strings.ToLower(strings.TrimSuffix(value, "."))
	if name == "" || len(name) > 253 {
		return "", errors.New("invalid DNS name")
	}
	for _, label := range strings.Split(name, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return "", errors.New("invalid DNS name")
		}
		for _, ch := range label {
			if !(ch >= 'a' && ch <= 'z' || ch >= '0' && ch <= '9' || ch == '-') {
				return "", errors.New("invalid DNS name")
			}
		}
	}
	return name, nil
}

func New(config Config) (*Server, error) {
	zone, err := CanonicalName(config.Zone)
	if err != nil || !strings.Contains(zone, ".") {
		return nil, errors.New("invalid workstation DNS zone")
	}
	if len(config.Nameservers) == 0 || config.Lookup == nil {
		return nil, errors.New("workstation DNS needs name servers and a record source")
	}
	s := &Server{zone: zone, lookup: config.Lookup, logger: config.Logger, now: config.Now}
	if s.logger == nil {
		s.logger = slog.Default()
	}
	if s.now == nil {
		s.now = time.Now
	}
	if s.origin, err = dnsmessage.NewName(zone + "."); err != nil {
		return nil, err
	}
	if s.hostmaster, err = dnsmessage.NewName("hostmaster." + zone + "."); err != nil {
		return nil, err
	}
	for _, value := range config.Nameservers {
		host, err := CanonicalName(value)
		if err != nil {
			return nil, errors.New("invalid workstation DNS name server")
		}
		name, err := dnsmessage.NewName(host + ".")
		if err != nil {
			return nil, err
		}
		s.nameservers = append(s.nameservers, name)
	}
	return s, nil
}

func (s *Server) Zone() string { return s.zone }

// Serve answers UDP and TCP on the same address until ctx ends.
func (s *Server) Serve(ctx context.Context, address string) error {
	packets, err := net.ListenPacket("udp", address)
	if err != nil {
		return err
	}
	streams, err := net.Listen("tcp", address)
	if err != nil {
		packets.Close()
		return err
	}
	return s.ServeListeners(ctx, packets, streams)
}

func (s *Server) ServeListeners(ctx context.Context, packets net.PacketConn, streams net.Listener) error {
	var wait sync.WaitGroup
	done := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
		case <-done:
		}
		packets.Close()
		streams.Close()
	}()
	failures := make(chan error, 2)
	wait.Add(2)
	go func() {
		defer wait.Done()
		failures <- s.serveUDP(ctx, packets)
	}()
	go func() {
		defer wait.Done()
		failures <- s.serveTCP(ctx, streams)
	}()
	err := <-failures
	close(done)
	wait.Wait()
	if ctx.Err() != nil {
		return nil
	}
	return err
}

func (s *Server) serveUDP(ctx context.Context, conn net.PacketConn) error {
	buffer := make([]byte, 65535)
	for {
		n, peer, err := conn.ReadFrom(buffer)
		if err != nil {
			return err
		}
		response := s.Answer(ctx, buffer[:n], udpPayload)
		if response != nil {
			conn.WriteTo(response, peer)
		}
	}
}

func (s *Server) serveTCP(ctx context.Context, listener net.Listener) error {
	slots := make(chan struct{}, maxTCPConns)
	for {
		conn, err := listener.Accept()
		if err != nil {
			return err
		}
		select {
		case slots <- struct{}{}:
		default:
			conn.Close()
			continue
		}
		go func() {
			defer func() { <-slots }()
			defer conn.Close()
			for {
				conn.SetDeadline(time.Now().Add(tcpIdle))
				var size [2]byte
				if _, err := io.ReadFull(conn, size[:]); err != nil {
					return
				}
				query := make([]byte, binary.BigEndian.Uint16(size[:]))
				if _, err := io.ReadFull(conn, query); err != nil {
					return
				}
				response := s.Answer(ctx, query, 65535)
				if response == nil {
					return
				}
				framed := binary.BigEndian.AppendUint16(nil, uint16(len(response)))
				if _, err := conn.Write(append(framed, response...)); err != nil {
					return
				}
			}
		}()
	}
}

func (s *Server) inZone(name string) bool {
	return name == s.zone || strings.HasSuffix(name, "."+s.zone)
}

// Answer builds the response to one DNS message. It returns nil for input
// that cannot be answered, such as responses or truncated headers.
func (s *Server) Answer(ctx context.Context, query []byte, limit int) []byte {
	var parser dnsmessage.Parser
	header, err := parser.Start(query)
	if err != nil || header.Response {
		return nil
	}
	reply := dnsmessage.Header{ID: header.ID, Response: true, OpCode: header.OpCode,
		RecursionDesired: header.RecursionDesired}
	questions, err := parser.AllQuestions()
	if err != nil {
		return s.build(reply, nil, dnsmessage.RCodeFormatError, false, limit)
	}
	if err := parser.SkipAllAnswers(); err != nil {
		return s.build(reply, nil, dnsmessage.RCodeFormatError, false, limit)
	}
	if err := parser.SkipAllAuthorities(); err != nil {
		return s.build(reply, nil, dnsmessage.RCodeFormatError, false, limit)
	}
	edns := false
	for {
		resource, err := parser.AdditionalHeader()
		if errors.Is(err, dnsmessage.ErrSectionDone) {
			break
		}
		if err != nil {
			return s.build(reply, nil, dnsmessage.RCodeFormatError, false, limit)
		}
		if resource.Type == dnsmessage.TypeOPT {
			edns = true
		}
		if err := parser.SkipAdditional(); err != nil {
			return s.build(reply, nil, dnsmessage.RCodeFormatError, false, limit)
		}
	}
	if header.OpCode != 0 {
		return s.build(reply, questions, dnsmessage.RCodeNotImplemented, edns, limit)
	}
	if len(questions) != 1 {
		return s.build(reply, questions, dnsmessage.RCodeFormatError, edns, limit)
	}
	question := questions[0]
	name, err := CanonicalName(question.Name.String())
	if err != nil || question.Class != dnsmessage.ClassINET || !s.inZone(name) {
		return s.build(reply, questions, dnsmessage.RCodeRefused, edns, limit)
	}
	reply.Authoritative = true
	var answers []dnsmessage.Resource
	var addresses []netip.Addr
	found := name == s.zone
	if !found {
		addresses, found, err = s.lookup(ctx, name)
		if err != nil {
			s.logger.Warn("workstation DNS lookup failed", "name", name, "error", err)
			reply.Authoritative = false
			return s.build(reply, questions, dnsmessage.RCodeServerFailure, edns, limit)
		}
	}
	resource := dnsmessage.ResourceHeader{Name: question.Name, Class: dnsmessage.ClassINET, TTL: TTL}
	for _, address := range addresses {
		switch {
		case address.Is4() && (question.Type == dnsmessage.TypeA || question.Type == dnsmessage.TypeALL):
			answers = append(answers, dnsmessage.Resource{Header: resource, Body: &dnsmessage.AResource{A: address.As4()}})
		case address.Is6() && (question.Type == dnsmessage.TypeAAAA || question.Type == dnsmessage.TypeALL):
			answers = append(answers, dnsmessage.Resource{Header: resource, Body: &dnsmessage.AAAAResource{AAAA: address.As16()}})
		}
	}
	if name == s.zone {
		if question.Type == dnsmessage.TypeSOA || question.Type == dnsmessage.TypeALL {
			answers = append(answers, s.soa(question.Name))
		}
		if question.Type == dnsmessage.TypeNS || question.Type == dnsmessage.TypeALL {
			resource.TTL = nameserverTTL
			for _, server := range s.nameservers {
				answers = append(answers, dnsmessage.Resource{Header: resource, Body: &dnsmessage.NSResource{NS: server}})
			}
		}
	}
	code := dnsmessage.RCodeSuccess
	if !found {
		code = dnsmessage.RCodeNameError
	}
	reply.RCode = code
	builder := dnsmessage.NewBuilder(make([]byte, 0, 512), reply)
	builder.EnableCompression()
	if builder.StartQuestions() != nil || builder.Question(question) != nil {
		return nil
	}
	if len(answers) != 0 {
		if builder.StartAnswers() != nil {
			return nil
		}
		for _, answer := range answers {
			if appendResource(&builder, answer) != nil {
				return nil
			}
		}
	} else {
		// Negative answers carry the SOA so resolvers can cache them.
		if builder.StartAuthorities() != nil || appendResource(&builder, s.soa(s.origin)) != nil {
			return nil
		}
	}
	if edns && addOPT(&builder) != nil {
		return nil
	}
	message, err := builder.Finish()
	if err != nil || len(message) > limit {
		return s.build(dnsmessage.Header{ID: header.ID, Response: true, Authoritative: true, Truncated: true,
			RecursionDesired: header.RecursionDesired}, questions, code, edns, limit)
	}
	return message
}

func (s *Server) soa(owner dnsmessage.Name) dnsmessage.Resource {
	// No secondary transfers this zone, so the serial only needs to move forward.
	return dnsmessage.Resource{
		Header: dnsmessage.ResourceHeader{Name: owner, Class: dnsmessage.ClassINET, TTL: TTL},
		Body: &dnsmessage.SOAResource{NS: s.nameservers[0], MBox: s.hostmaster, Serial: uint32(s.now().Unix()),
			Refresh: 3600, Retry: 600, Expire: 604800, MinTTL: TTL},
	}
}

func (s *Server) build(header dnsmessage.Header, questions []dnsmessage.Question, code dnsmessage.RCode, edns bool, limit int) []byte {
	header.RCode = code
	builder := dnsmessage.NewBuilder(make([]byte, 0, 512), header)
	builder.EnableCompression()
	if builder.StartQuestions() != nil {
		return nil
	}
	for _, question := range questions {
		if builder.Question(question) != nil {
			return nil
		}
	}
	if edns && addOPT(&builder) != nil {
		return nil
	}
	message, err := builder.Finish()
	if err != nil || len(message) > limit {
		return nil
	}
	return message
}

func addOPT(builder *dnsmessage.Builder) error {
	if err := builder.StartAdditionals(); err != nil {
		return err
	}
	var header dnsmessage.ResourceHeader
	if err := header.SetEDNS0(udpPayload, dnsmessage.RCodeSuccess, false); err != nil {
		return err
	}
	return builder.OPTResource(header, dnsmessage.OPTResource{})
}

func appendResource(builder *dnsmessage.Builder, resource dnsmessage.Resource) error {
	switch body := resource.Body.(type) {
	case *dnsmessage.AResource:
		return builder.AResource(resource.Header, *body)
	case *dnsmessage.AAAAResource:
		return builder.AAAAResource(resource.Header, *body)
	case *dnsmessage.NSResource:
		return builder.NSResource(resource.Header, *body)
	case *dnsmessage.SOAResource:
		return builder.SOAResource(resource.Header, *body)
	}
	return errors.New("unsupported DNS record")
}
