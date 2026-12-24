// Command decklab-center runs the DeckLab registration and resource center.
package main

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"

	"decklab/fleet-center/internal/maintenance"
	"decklab/fleet-center/internal/server"
	"decklab/fleet-center/internal/stationcert"
	"decklab/fleet-center/internal/stationdns"
	"decklab/fleet-center/internal/store"
)

var version = "dev"

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string) error {
	flags := flag.NewFlagSet("decklab-center", flag.ContinueOnError)
	path := flags.String("db", "", "private SQLite database path")
	showVersion := flags.Bool("version", false, "print the build version")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *showVersion {
		fmt.Println(version)
		return nil
	}
	if *path == "" || flags.NArg() == 0 {
		return errors.New("usage: decklab-center --db PATH {serve|project-token|invite|nodes}")
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	storage, err := store.Open(ctx, *path)
	if err != nil {
		return err
	}
	defer storage.Close()
	rest := flags.Args()[1:]
	switch flags.Arg(0) {
	case "project-token":
		if len(rest) != 1 {
			return errors.New("usage: project-token PROJECT")
		}
		token, err := storage.IssueProjectToken(ctx, rest[0])
		if err == nil {
			fmt.Println(token)
		}
		return err
	case "invite":
		if len(rest) == 0 {
			return errors.New("usage: invite PROJECT [--pool personal|rack]")
		}
		invite := flag.NewFlagSet("invite", flag.ContinueOnError)
		pool := invite.String("pool", "personal", "station pool")
		stationName := invite.String("station-name", "", "emit a workstation bootstrap document with this display name")
		addresses := invite.String("certificate-addresses", "", "comma-separated addresses assigned on enrollment")
		if err := invite.Parse(rest[1:]); err != nil {
			return err
		}
		if invite.NArg() != 0 {
			return errors.New("unexpected invite options")
		}
		var names []string
		if *addresses != "" {
			names = strings.Split(*addresses, ",")
		}
		if *stationName != "" && (strings.TrimSpace(*stationName) != *stationName || len([]rune(*stationName)) > 80 ||
			strings.ContainsFunc(*stationName, unicode.IsControl)) {
			return errors.New("invalid workstation display name")
		}
		token, err := storage.Invite(ctx, rest[0], *pool, names...)
		if err != nil {
			return err
		}
		if *stationName != "" {
			return json.NewEncoder(os.Stdout).Encode(map[string]string{"station_name": *stationName, "registration_code": token})
		}
		fmt.Println(token)
		return nil
	case "nodes":
		if len(rest) != 1 {
			return errors.New("usage: nodes PROJECT")
		}
		result, err := storage.ProjectNodes(ctx, rest[0])
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(result)
	case "list-tokens":
		if len(rest) != 1 {
			return errors.New("usage: list-tokens PROJECT")
		}
		ids, err := storage.TokenIDs(ctx, rest[0])
		for _, id := range ids {
			fmt.Println(id)
		}
		return err
	case "revoke-token":
		if len(rest) != 2 {
			return errors.New("usage: revoke-token PROJECT TOKEN_ID")
		}
		return storage.RevokeToken(ctx, rest[0], rest[1])
	case "reclaim-station-name":
		if len(rest) < 1 {
			return errors.New("usage: reclaim-station-name NODE --project PROJECT --name NAME --last-seen SECONDS [--withdrawn-domain-crl SHA256] [--apply]")
		}
		reclaim := flag.NewFlagSet("reclaim-station-name", flag.ContinueOnError)
		req := store.ReclaimRequest{NodeID: rest[0]}
		reclaim.StringVar(&req.Project, "project", "", "project from nodes")
		reclaim.StringVar(&req.Name, "name", "", "exact self-enrolled station name")
		reclaim.Int64Var(&req.LastSeen, "last-seen", -1, "last_seen from nodes in Unix seconds")
		reclaim.StringVar(&req.Zone, "station-dns-zone", os.Getenv("DECKLAB_STATION_DNS_ZONE"), "managed zone used by serve")
		reclaim.BoolVar(&req.Apply, "apply", false, "apply this retirement or verified domain release")
		reclaim.StringVar(&req.WithdrawnCRL, "withdrawn-domain-crl", "", "confirm the retired station key was removed and supply the published CRL SHA-256")
		publicChain := reclaim.String("station-ca-chain", os.Getenv("DECKLAB_STATION_CA_CHAIN"), "public issuing CA chain used by serve")
		if err := reclaim.Parse(rest[1:]); err != nil {
			return err
		}
		if reclaim.NArg() != 0 {
			return errors.New("unexpected station release options")
		}
		req.Zone = strings.ToLower(strings.TrimSuffix(req.Zone, "."))
		provided := false
		reclaim.Visit(func(f *flag.Flag) {
			if f.Name == "withdrawn-domain-crl" {
				provided = true
			}
		})
		if provided {
			if len(req.WithdrawnCRL) != 64 || *publicChain == "" || os.Getenv("DECKLAB_STATION_CRL_URL") == "off" {
				return errors.New("domain release requires a published CRL digest and the active issuing CA")
			}
			data, err := os.ReadFile(*publicChain)
			if err != nil {
				return err
			}
			block, _ := pem.Decode(data)
			if block == nil || block.Type != "CERTIFICATE" {
				return errors.New("invalid issuing CA")
			}
			if req.IssuingCA, err = x509.ParseCertificate(block.Bytes); err != nil {
				return err
			}
		}
		result, err := storage.ReclaimStationName(ctx, req)
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(result)
	case "revoke-node":
		if len(rest) != 1 {
			return errors.New("usage: revoke-node NODE")
		}
		return storage.RevokeNode(ctx, rest[0])
	case "resolve-allocation":
		if len(rest) < 1 {
			return errors.New("usage: resolve-allocation ID --stopped --reason TEXT")
		}
		receipt := flag.NewFlagSet("resolve-allocation", flag.ContinueOnError)
		stopped := receipt.Bool("stopped", false, "confirm original physical execution stopped")
		reason := receipt.String("reason", "", "physical recovery evidence")
		if err := receipt.Parse(rest[1:]); err != nil {
			return err
		}
		if receipt.NArg() != 0 || !*stopped || *reason == "" {
			return errors.New("physical recovery requires --stopped and --reason")
		}
		return storage.ResolveRetired(ctx, rest[0], *reason, *stopped)
	case "station-certificate-addresses":
		if len(rest) < 1 {
			return errors.New("usage: station-certificate-addresses NODE [ADDRESS ...]")
		}
		names, err := storage.AssignCertificateNames(ctx, rest[0], rest[1:])
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(map[string]any{"node_id": rest[0], "names": names})
	case "serve":
		return serve(ctx, storage, rest)
	default:
		return errors.New("unknown center command")
	}
}

func serve(ctx context.Context, storage *store.Store, args []string) error {
	flags := flag.NewFlagSet("serve", flag.ContinueOnError)
	bind := flags.String("bind", "127.0.0.1", "listener address")
	port := flags.Int("port", 8900, "listener port")
	cert := flags.String("cert", "", "TLS certificate chain")
	key := flags.String("key", "", "TLS private key")
	origin := flags.String("public-origin", "", "external HTTPS origin")
	assets := flags.String("assets", os.Getenv("DECKLAB_CENTER_ASSETS"), "generated center Web assets directory")
	maintainerKey := flags.String("maintenance-signing-key", os.Getenv("DECKLAB_MAINTENANCE_SIGNING_KEY"), "Ed25519 PEM key for station maintenance tickets")
	caChain := flags.String("station-ca-chain", os.Getenv("DECKLAB_STATION_CA_CHAIN"), "PEM issuing CA and trust chain")
	crlURL := flags.String("station-crl-url", os.Getenv("DECKLAB_STATION_CRL_URL"), "station certificate revocation list URL (default: public HTTPS origin + "+server.StationCRLPath+" when supported; off disables)")
	caKey := flags.String("station-ca-key", os.Getenv("DECKLAB_STATION_CA_KEY"), "PEM issuing CA private key")
	enrollProject := flags.String("station-self-enroll-project", os.Getenv("DECKLAB_STATION_SELF_ENROLL_PROJECT"), "project for automatic workstation registration")
	enrollNetworks := flags.String("station-self-enroll-networks", os.Getenv("DECKLAB_STATION_SELF_ENROLL_NETWORKS"), "space-separated direct workstation CIDRs")
	enrollProxyIPs := flags.String("station-self-enroll-proxies", os.Getenv("DECKLAB_STATION_SELF_ENROLL_PROXIES"), "space-separated trusted proxy IPs that replace X-Real-IP")
	dnsZone := flags.String("station-dns-zone", os.Getenv("DECKLAB_STATION_DNS_ZONE"), "DNS zone that holds self-enrolled workstation names")
	dnsListen := flags.String("station-dns-listen", os.Getenv("DECKLAB_STATION_DNS_LISTEN"), "UDP and TCP address answering the workstation DNS zone")
	publicStations := flags.Bool("public-stations", os.Getenv("DECKLAB_PUBLIC_STATIONS") == "1", "list the workstation DNS zone on the home page without a project login")
	dnsServers := strings.Fields(os.Getenv("DECKLAB_STATION_DNS_NAMESERVERS"))
	flags.Func("station-dns-nameserver", "name server published for the workstation DNS zone (repeatable)", func(value string) error {
		dnsServers = append(dnsServers, value)
		return nil
	})
	allowedRanges := strings.Fields(os.Getenv("DECKLAB_STATION_CA_IP_RANGES"))
	allowedSuffixes := strings.Fields(os.Getenv("DECKLAB_STATION_CA_DNS_SUFFIXES"))
	flags.Func("station-ca-ip-range", "allowed station CIDR (repeatable)", func(value string) error {
		allowedRanges = append(allowedRanges, value)
		return nil
	})
	flags.Func("station-ca-dns-suffix", "allowed station DNS suffix (repeatable)", func(value string) error {
		allowedSuffixes = append(allowedSuffixes, value)
		return nil
	})
	if err := flags.Parse(args); err != nil {
		return err
	}
	tls := *cert != "" && *key != ""
	if (*cert == "") != (*key == "") || tls && *origin == "" {
		return errors.New("native HTTPS needs --cert, --key and --public-origin")
	}
	if !tls && *bind != "localhost" && !net.ParseIP(*bind).IsLoopback() {
		return errors.New("public listeners require TLS; bind to loopback behind a reverse proxy")
	}
	if *port < 1 || *port > 65535 || flags.NArg() != 0 {
		return errors.New("invalid serve options")
	}
	listenPort := strconv.Itoa(*port)
	var browserAssets fs.FS
	if *assets == "" {
		if binary, err := os.Executable(); err == nil {
			bundled := filepath.Join(filepath.Dir(binary), "ui")
			if info, err := os.Stat(bundled); err == nil && info.IsDir() {
				*assets = bundled
			}
		}
	}
	if *assets != "" {
		browserAssets = os.DirFS(*assets)
	}
	var issuer store.Issuer
	if (*caChain == "") != (*caKey == "") || *caKey != "" && !tls {
		return errors.New("station issuance requires both CA files and a native HTTPS listener")
	}
	if *caKey != "" {
		sign, err := stationcert.Load(*caChain, *caKey, allowedRanges, allowedSuffixes)
		if err != nil {
			return err
		}
		if *crlURL != "off" {
			address := *crlURL
			if address == "" {
				address = strings.TrimSuffix(*origin, "/") + server.StationCRLPath
			}
			enabled, err := sign.WithCRL(address)
			if err == nil {
				sign = enabled
			} else if *crlURL != "" {
				return err
			} else {
				fmt.Fprintln(os.Stderr, "station CRL unavailable; keeping DNS reservations until certificate expiry:", err)
			}
		}
		issuer = sign
	} else if *crlURL != "" && *crlURL != "off" {
		return errors.New("station CRL requires station certificate issuance")
	}
	var maintenanceSigner *maintenance.Signer
	if *maintainerKey != "" {
		if !tls {
			return errors.New("maintenance ticket signing requires a native HTTPS listener")
		}
		var err error
		maintenanceSigner, err = maintenance.Load(*maintainerKey, *origin)
		if err != nil {
			return err
		}
	}
	var enrollRanges []netip.Prefix
	for _, network := range strings.Fields(*enrollNetworks) {
		prefix, err := netip.ParsePrefix(network)
		if err != nil || prefix.Bits() < 1 || prefix.Addr() != prefix.Masked().Addr() {
			return errors.New("invalid workstation self-enrollment network")
		}
		enrollRanges = append(enrollRanges, prefix)
	}
	var enrollProxies []netip.Addr
	for _, literal := range strings.Fields(*enrollProxyIPs) {
		ip, err := netip.ParseAddr(literal)
		if err != nil || ip.Zone() != "" || ip.IsUnspecified() || ip.IsMulticast() {
			return errors.New("invalid workstation enrollment proxy address")
		}
		enrollProxies = append(enrollProxies, ip.Unmap())
	}
	var zone *stationdns.Server
	if *dnsZone != "" {
		if *dnsListen == "" {
			return errors.New("workstation DNS needs --station-dns-zone, --station-dns-listen and --station-dns-nameserver")
		}
		var err error
		zone, err = stationdns.New(stationdns.Config{Zone: *dnsZone, Nameservers: dnsServers, Lookup: storage.StationAddresses})
		if err != nil {
			return err
		}
		*dnsZone = zone.Zone()
	}
	h, err := server.New(storage, server.Options{Port: listenPort, NativeTLS: tls, PublicOrigin: *origin, Version: version,
		Assets: browserAssets, Issuer: issuer, Maintenance: maintenanceSigner,
		SelfEnrollProject: *enrollProject, SelfEnrollRanges: enrollRanges, EnrollmentProxies: enrollProxies,
		StationDNSZone: *dnsZone, PublicStations: *publicStations})
	if err != nil {
		return err
	}
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	dnsDone := make(chan error, 1)
	if zone != nil {
		go func() { dnsDone <- zone.Serve(ctx, *dnsListen) }()
	}
	addr := net.JoinHostPort(*bind, listenPort)
	httpServer := &http.Server{Addr: addr, Handler: h, ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout: 25 * time.Second, IdleTimeout: 60 * time.Second}
	done := make(chan error, 1)
	go func() {
		if tls {
			done <- httpServer.ListenAndServeTLS(*cert, *key)
		} else {
			done <- httpServer.ListenAndServe()
		}
	}()
	select {
	case err := <-done:
		return err
	case err := <-dnsDone:
		drain, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		httpServer.Shutdown(drain)
		return fmt.Errorf("workstation DNS stopped: %w", err)
	case <-ctx.Done():
		drain, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return httpServer.Shutdown(drain)
	}
}
