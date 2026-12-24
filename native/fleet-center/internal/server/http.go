// Package server serves the resource-center HTTP API.
package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"decklab/fleet-center/internal/maintenance"
	"decklab/fleet-center/internal/store"
)

const (
	defaultBodyLimit = 1 << 20
	syncBodyLimit    = 8 << 20
)

type Options struct {
	Port              string
	NativeTLS         bool
	PublicOrigin      string
	Version           string
	Assets            fs.FS
	Issuer            store.Issuer
	SelfEnrollProject string
	SelfEnrollRanges  []netip.Prefix
	// StationDNSZone names self-enrolled stations <name>.<zone>; empty disables it.
	StationDNSZone string
	// PublicStations lists the zone's stations without a project login.
	PublicStations    bool
	EnrollmentProxies []netip.Addr
	Maintenance       *maintenance.Signer
	Logger            *slog.Logger
}

type Server struct {
	store   *store.Store
	options Options
	origins map[string]string
	crl     store.CRLIssuer
}

func New(storage *store.Store, options Options) (http.Handler, error) {
	if options.Logger == nil {
		options.Logger = slog.Default()
	}
	s := &Server{store: storage, options: options, origins: make(map[string]string)}
	scheme := "http"
	if options.NativeTLS {
		scheme = "https"
	}
	for _, host := range []string{"localhost", "127.0.0.1", "::1"} {
		at := net.JoinHostPort(host, options.Port)
		s.origins[at] = scheme + "://" + at
	}
	if options.PublicOrigin != "" {
		origin, err := url.Parse(options.PublicOrigin)
		if err != nil || origin.Scheme != "https" || origin.Hostname() == "" || origin.User != nil ||
			origin.Path != "" && origin.Path != "/" || origin.RawQuery != "" || origin.ForceQuery || origin.Fragment != "" {
			return nil, errors.New("public origin must be a complete HTTPS origin without path or credentials")
		}
		host := strings.ToLower(origin.Host)
		s.origins[host] = "https://" + host
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		s.respond(w, envelope{"service": "decklab-fleet", "api_version": 1, "version": options.Version}, nil)
	})
	mux.HandleFunc("GET /api/fleet/browser-session", s.browserSession)
	mux.HandleFunc("POST /api/fleet/browser-session", s.startBrowserSession)
	mux.HandleFunc("POST /api/fleet/browser-session/logout", s.endBrowserSession)
	mux.HandleFunc("POST /api/fleet/enroll", s.enroll)
	if options.SelfEnrollProject != "" {
		if !options.NativeTLS || options.Issuer == nil || len(options.SelfEnrollRanges) == 0 {
			return nil, errors.New("self-enrollment needs native HTTPS, a station issuer and explicit station networks")
		}
		if options.StationDNSZone != "" && !options.Issuer.Allowed(store.StationDomain("station", options.StationDNSZone)) {
			return nil, errors.New("the station DNS zone is outside the station CA DNS suffixes")
		}
		mux.HandleFunc("POST /api/fleet/self-enroll", s.selfEnroll)
		mux.HandleFunc("POST /api/fleet/self-rename", s.selfRename)
	}
	mux.HandleFunc("POST /api/fleet/unenroll", s.unenroll)
	mux.HandleFunc("POST /api/fleet/sync", s.sync)
	mux.HandleFunc("GET /api/fleet/work", s.waitForWork)
	mux.HandleFunc("POST /api/fleet/station-certificate", s.stationCertificate)
	if ca, ok := options.Issuer.(store.CRLIssuer); ok && ca.CRLURL() != "" {
		if !options.NativeTLS {
			return nil, errors.New("station CRL requires native HTTPS")
		}
		s.crl = ca
		mux.HandleFunc("GET "+StationCRLPath, s.stationCRL)
	}
	if options.Maintenance != nil {
		mux.HandleFunc("GET /api/fleet/maintenance-key", s.maintenanceKey)
		mux.HandleFunc("GET /api/fleet/maintenance-allocations/{allocation}", s.maintenanceAllocation)
		mux.HandleFunc("POST /api/fleet/maintenance-tickets", s.projectRequest(s.maintenanceTicket))
	}
	if options.PublicStations && options.StationDNSZone == "" {
		return nil, errors.New("a public station list needs a station DNS zone")
	}
	if options.PublicStations {
		mux.HandleFunc("GET /api/fleet/stations", s.zoneStations)
	} else {
		mux.HandleFunc("GET /api/fleet/stations", s.projectRequest(s.stations))
	}
	mux.HandleFunc("GET /api/fleet/nodes", s.projectRequest(s.nodes))
	mux.HandleFunc("GET /api/fleet/events", s.projectRequest(s.projectEvents))
	mux.HandleFunc("GET /api/fleet/resources", s.projectRequest(s.resources))
	mux.HandleFunc("GET /api/fleet/allocations", s.projectRequest(s.allocations))
	mux.HandleFunc("POST /api/fleet/allocations", s.projectRequest(s.allocate))
	mux.HandleFunc("GET /api/fleet/allocations/{allocation}", s.projectRequest(s.allocation))
	mux.HandleFunc("GET /api/fleet/allocations/{allocation}/commands", s.projectRequest(s.commands))
	mux.HandleFunc("POST /api/fleet/allocations/{allocation}/commands", s.projectRequest(s.submit))
	mux.HandleFunc("GET /api/fleet/allocations/{allocation}/commands/{command}", s.projectRequest(s.result))
	mcpHandler, err := s.mcp()
	if err != nil {
		return nil, err
	}
	mux.Handle("/mcp", mcpHandler)
	if err := registerBrowser(mux, options.Assets); err != nil {
		return nil, err
	}
	if s.crl != nil {
		if err := storage.PrepareStationCRL(context.Background(), s.crl); err != nil {
			return nil, err
		}
	}
	return s.requestOrigin(mux), nil
}

type envelope map[string]any

var fleetID = regexp.MustCompile(`^[a-f0-9]{32}$`)

func (s *Server) requestOrigin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin, found := s.origins[strings.ToLower(r.Host)]
		if !found {
			s.respond(w, nil, &store.Error{Status: 421, Code: "invalid-host"})
			return
		}
		sent := r.Header.Values("Origin")
		if len(sent) > 1 || len(sent) == 1 && !strings.EqualFold(sent[0], origin) {
			s.respond(w, nil, &store.Error{Status: 403, Code: "invalid-origin"})
			return
		}
		// net/http canonicalizes some paths with a redirect. Fleet requests
		// use fixed paths and carry credentials, so reject ambiguous paths.
		if r.URL.RawPath != "" || strings.Contains(r.URL.Path, "//") || strings.Contains(r.URL.Path, "/..") {
			s.respond(w, nil, &store.Error{Status: 404, Code: "not-found"})
			return
		}
		// Only the signed, public CRL supports metadata-only requests.
		crlRequest := s.crl != nil && r.URL.Path == StationCRLPath
		if r.Method == http.MethodHead && strings.HasPrefix(r.URL.Path, "/api/fleet/") && !crlRequest {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) respond(w http.ResponseWriter, value envelope, err error) {
	status := http.StatusOK
	if err != nil {
		var known *store.Error
		if errors.As(err, &known) {
			status = known.Status
			value = envelope{"error": known.Code}
		} else {
			s.options.Logger.Error("fleet request failed", "error", err)
			status = http.StatusInternalServerError
			value = envelope{"error": "internal-error"}
		}
	}
	if status == http.StatusUnauthorized {
		w.Header().Set("WWW-Authenticate", `Bearer realm="DeckLab Fleet"`)
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func bearer(r *http.Request) (string, error) {
	values := r.Header.Values("Authorization")
	if len(values) != 1 || !strings.HasPrefix(values[0], "Bearer ") {
		return "", &store.Error{Status: 401, Code: "bearer-required"}
	}
	return strings.TrimPrefix(values[0], "Bearer "), nil
}

func decode[T any](w http.ResponseWriter, r *http.Request, limit int64) (T, error) {
	var out *T
	var zero T
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "application/json" {
		return zero, &store.Error{Status: 415, Code: "json-required"}
	}
	if r.ContentLength < 0 || len(r.TransferEncoding) > 0 {
		return zero, &store.Error{Status: 400, Code: "invalid-content-length"}
	}
	if r.ContentLength > limit {
		return zero, &store.Error{Status: 413, Code: "body-too-large"}
	}
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	decoder := json.NewDecoder(r.Body)
	decoder.UseNumber()
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&out); err != nil || out == nil {
		if err != nil && strings.HasPrefix(err.Error(), "json: unknown field ") {
			return zero, &store.Error{Status: 400, Code: "invalid-fields"}
		}
		return zero, &store.Error{Status: 400, Code: "invalid-json"}
	}
	if decoder.Decode(new(any)) != io.EOF {
		return zero, &store.Error{Status: 400, Code: "invalid-json"}
	}
	return *out, nil
}

func withBody[T any](s *Server, w http.ResponseWriter, r *http.Request, limit int64, call func(string, T) (envelope, error)) {
	token, err := requestCredential(r)
	if err != nil {
		s.respond(w, nil, err)
		return
	}
	data, err := decode[T](w, r, limit)
	if err != nil {
		s.respond(w, nil, err)
		return
	}
	value, err := call(token, data)
	s.respond(w, value, err)
}

func withToken(s *Server, w http.ResponseWriter, r *http.Request, call func(string) (envelope, error)) {
	token, err := requestCredential(r)
	if err != nil {
		s.respond(w, nil, err)
		return
	}
	value, err := call(token)
	if r.Context().Err() == nil {
		s.respond(w, value, err)
	}
}

func (s *Server) enroll(w http.ResponseWriter, r *http.Request) {
	withBody(s, w, r, defaultBodyLimit, func(token string, input store.Enrollment) (envelope, error) {
		id, err := s.store.Enroll(r.Context(), token, input)
		return envelope{"node_id": id}, err
	})
}

func (s *Server) stationPeerIP(r *http.Request) netip.Addr {
	host, _, _ := net.SplitHostPort(r.RemoteAddr)
	ip, _ := netip.ParseAddr(host)
	ip = ip.Unmap()
	for _, proxy := range s.options.EnrollmentProxies {
		if proxy == ip {
			values := r.Header.Values("X-Real-IP")
			if len(values) != 1 {
				return netip.Addr{}
			}
			address, _ := netip.ParseAddr(values[0])
			return address.Unmap()
		}
	}
	return ip
}

func (s *Server) selfEnroll(w http.ResponseWriter, r *http.Request) {
	type request struct {
		Name    string `json:"name"`
		Address string `json:"address"`
	}
	token, err := bearer(r)
	if err != nil {
		s.respond(w, nil, err)
		return
	}
	input, err := decode[request](w, r, 2048)
	if err != nil {
		s.respond(w, nil, err)
		return
	}
	peer := s.stationPeerIP(r)
	candidate, _ := netip.ParseAddr(input.Address)
	if r.TLS != nil && candidate.Unmap() == peer && s.selfEnrollAddress(peer) {
		id, err := s.store.SelfEnroll(r.Context(), s.options.SelfEnrollProject, token, input.Name, peer.String(),
			s.options.StationDNSZone)
		s.respond(w, envelope{"node_id": id}, err)
		return
	}
	s.respond(w, nil, &store.Error{Status: 403, Code: "station-source-address-not-allowed"})
}

func (s *Server) stations(w http.ResponseWriter, r *http.Request) {
	withToken(s, w, r, func(token string) (envelope, error) {
		listed, err := s.store.Stations(r.Context(), token, s.options.StationDNSZone)
		return envelope{"zone": s.options.StationDNSZone, "stations": listed}, err
	})
}

// zoneStations reports what the center's DNS zone answers, plus each station's
// connection and certificate state.
func (s *Server) zoneStations(w http.ResponseWriter, r *http.Request) {
	listed, err := s.store.ZoneStations(r.Context(), s.options.StationDNSZone)
	s.respond(w, envelope{"zone": s.options.StationDNSZone, "stations": listed}, err)
}

func (s *Server) selfRename(w http.ResponseWriter, r *http.Request) {
	type request struct {
		Name string `json:"name"`
	}
	withBody(s, w, r, 2048, func(token string, input request) (envelope, error) {
		ca, err := s.releaseIssuer(r)
		if err != nil {
			return nil, err
		}
		name, released, err := s.store.RenameStation(r.Context(), token, input.Name, s.options.StationDNSZone, ca)
		out := envelope{"name": name}
		if released {
			out["domain_released"] = true
		}
		return out, err
	})
}

// selfEnrollAddress reports whether a verified peer IP may hold a
// self-enrolled station, either on first registration or after it moves.
func (s *Server) selfEnrollAddress(peer netip.Addr) bool {
	if s.options.SelfEnrollProject == "" || !peer.IsValid() || s.options.Issuer == nil || !s.options.Issuer.Allowed(peer.String()) {
		return false
	}
	for _, prefix := range s.options.SelfEnrollRanges {
		if prefix.Contains(peer) {
			return true
		}
	}
	return false
}

func (s *Server) unenroll(w http.ResponseWriter, r *http.Request) {
	type request struct {
		ID string `json:"node_id"`
	}
	withBody(s, w, r, defaultBodyLimit, func(token string, input request) (envelope, error) {
		ca, err := s.releaseIssuer(r)
		if err != nil {
			return nil, err
		}
		released, err := s.store.UnenrollStation(r.Context(), token, input.ID, s.options.StationDNSZone, ca)
		out := envelope{"node_id": input.ID, "retired": true}
		if released {
			out["domain_released"] = true
		}
		return out, err
	})
}

func (s *Server) sync(w http.ResponseWriter, r *http.Request) {
	withBody(s, w, r, syncBodyLimit, func(token string, input store.SyncRequest) (envelope, error) {
		version := ""
		if values := r.Header.Values("X-DeckLab-Station-Version"); len(values) == 1 {
			version = values[0]
		}
		items, err := s.store.Sync(r.Context(), token, version, input)
		return envelope{"commands": items}, err
	})
}

func (s *Server) waitForWork(w http.ResponseWriter, r *http.Request) {
	withToken(s, w, r, func(token string) (envelope, error) {
		ready, err := s.store.WaitForWork(r.Context(), token, 20*time.Second)
		return envelope{"ready": ready}, err
	})
}

func (s *Server) projectEvents(w http.ResponseWriter, r *http.Request) {
	withToken(s, w, r, func(token string) (envelope, error) {
		var after *int64
		if fields, exists := r.URL.Query()["after"]; exists {
			if len(fields) != 1 {
				return nil, &store.Error{Status: 400, Code: "invalid-event-cursor"}
			}
			value, err := strconv.ParseInt(fields[0], 10, 64)
			if err != nil || value < 0 {
				return nil, &store.Error{Status: 400, Code: "invalid-event-cursor"}
			}
			after = &value
		}
		revision, err := s.store.WaitForProject(r.Context(), token, after, 20*time.Second)
		return envelope{"revision": strconv.FormatInt(revision, 10)}, err
	})
}

func (s *Server) nodes(w http.ResponseWriter, r *http.Request) {
	withToken(s, w, r, func(token string) (envelope, error) {
		items, err := s.store.Nodes(r.Context(), token)
		return envelope{"nodes": items}, err
	})
}

func (s *Server) resources(w http.ResponseWriter, r *http.Request) {
	withToken(s, w, r, func(token string) (envelope, error) {
		items, err := s.store.Resources(r.Context(), token)
		return envelope{"resources": items}, err
	})
}

func (s *Server) allocate(w http.ResponseWriter, r *http.Request) {
	withBody(s, w, r, defaultBodyLimit, func(token string, input store.AllocationRequest) (envelope, error) {
		item, err := s.store.Allocate(r.Context(), token, input)
		return envelope{"allocation": item}, err
	})
}

func (s *Server) allocations(w http.ResponseWriter, r *http.Request) {
	withToken(s, w, r, func(token string) (envelope, error) {
		items, err := s.store.Allocations(r.Context(), token)
		return envelope{"allocations": items}, err
	})
}

func allocationPath(r *http.Request) (string, error) {
	id := r.PathValue("allocation")
	if !fleetID.MatchString(id) {
		return "", &store.Error{Status: 404, Code: "not-found"}
	}
	return id, nil
}

func (s *Server) allocation(w http.ResponseWriter, r *http.Request) {
	withToken(s, w, r, func(token string) (envelope, error) {
		id, err := allocationPath(r)
		if err != nil {
			return nil, err
		}
		item, err := s.store.Allocation(r.Context(), token, id)
		return envelope{"allocation": item}, err
	})
}

func (s *Server) commands(w http.ResponseWriter, r *http.Request) {
	withToken(s, w, r, func(token string) (envelope, error) {
		id, err := allocationPath(r)
		if err != nil {
			return nil, err
		}
		items, err := s.store.Commands(r.Context(), token, id)
		return envelope{"commands": items}, err
	})
}

func (s *Server) submit(w http.ResponseWriter, r *http.Request) {
	withBody(s, w, r, defaultBodyLimit, func(token string, input store.CommandRequest) (envelope, error) {
		id, err := allocationPath(r)
		if err != nil {
			return nil, err
		}
		item, err := s.store.Submit(r.Context(), token, id, input)
		return envelope{"command": item}, err
	})
}

func (s *Server) result(w http.ResponseWriter, r *http.Request) {
	withToken(s, w, r, func(token string) (envelope, error) {
		id, err := allocationPath(r)
		if err != nil {
			return nil, err
		}
		cid := r.PathValue("command")
		if !fleetID.MatchString(cid) {
			return nil, &store.Error{Status: 404, Code: "not-found"}
		}
		item, err := s.store.Result(r.Context(), token, id, cid)
		return envelope{"command": item}, err
	})
}

func (s *Server) stationCertificate(w http.ResponseWriter, r *http.Request) {
	if _, err := bearer(r); err != nil {
		s.respond(w, nil, err)
		return
	}
	if s.options.Issuer == nil {
		s.respond(w, nil, &store.Error{Status: 404, Code: "station-certificate-service-disabled"})
		return
	}
	if r.TLS == nil {
		s.respond(w, nil, &store.Error{Status: 403, Code: "station-certificate-requires-tls"})
		return
	}
	type request struct {
		CSR *string `json:"csr"`
	}
	withBody(s, w, r, 10000, func(token string, input request) (envelope, error) {
		peer := s.stationPeerIP(r)
		policy := store.StationPolicy{Zone: s.options.StationDNSZone, Movable: s.selfEnrollAddress(peer)}
		result, err := s.store.StationCertificate(r.Context(), token, peer.String(), policy, input.CSR, s.options.Issuer)
		if err == nil && result.Moved != nil {
			s.options.Logger.Info("workstation address changed", "node", result.Moved.Node,
				"from", result.Moved.From, "to", result.Moved.To, "names", result.Names)
		}
		value := envelope{"names": result.Names}
		if input.CSR == nil {
			if result.SelfEnrolledName != "" {
				value["self_enrolled_name"] = result.SelfEnrolledName
			}
			if s.crl != nil {
				value["crl_url"] = s.crl.CRLURL()
			}
		}
		if result.Chain != "" {
			value["chain"], value["root"], value["expires"] = result.Chain, result.Root, result.Expires
		}
		return value, err
	})
}

func (s *Server) maintenanceKey(w http.ResponseWriter, r *http.Request) {
	token, err := bearer(r)
	if err == nil && r.TLS == nil {
		err = &store.Error{Status: 403, Code: "maintenance-requires-https"}
	}
	if err == nil {
		err = s.store.AuthenticateStation(r.Context(), token)
	}
	s.respond(w, envelope{"algorithm": "Ed25519", "public_key": s.options.Maintenance.PublicKey()}, err)
}

type maintenanceRequest struct {
	Node       string `json:"node_id"`
	Resource   string `json:"resource_id"`
	Purpose    string `json:"purpose"`
	Allocation string `json:"allocation_id,omitempty"`
}

func (s *Server) issueMaintenance(ctx context.Context, secure bool, token string, input maintenanceRequest) (envelope, error) {
	if !secure {
		return nil, &store.Error{Status: 403, Code: "maintenance-requires-https"}
	}
	if input.Allocation != "" && !fleetID.MatchString(input.Allocation) {
		return nil, &store.Error{Status: 400, Code: "invalid-allocation-id"}
	}
	target, err := s.store.MaintenanceTarget(ctx, token, input.Node, input.Resource, input.Allocation)
	if err != nil {
		return nil, err
	}
	ticket, err := s.options.Maintenance.Issue(target, input.Purpose, time.Now())
	return envelope{"ticket": ticket.Value, "expires": ticket.Expires, "station_origin": target.Origin}, err
}

func (s *Server) maintenanceAllocation(w http.ResponseWriter, r *http.Request) {
	withToken(s, w, r, func(token string) (envelope, error) {
		id := r.PathValue("allocation")
		if !fleetID.MatchString(id) {
			return nil, &store.Error{Status: 400, Code: "invalid-allocation-id"}
		}
		expires, err := s.store.MaintenanceLease(r.Context(), token, id)
		return envelope{"expires": expires}, err
	})
}

func (s *Server) maintenanceTicket(w http.ResponseWriter, r *http.Request) {
	withBody(s, w, r, defaultBodyLimit, func(token string, input maintenanceRequest) (envelope, error) {
		return s.issueMaintenance(r.Context(), r.TLS != nil, token, input)
	})
}
