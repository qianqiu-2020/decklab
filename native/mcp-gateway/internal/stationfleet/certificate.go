//go:build decklab_registry_slice

package stationfleet

import (
	"bytes"
	"cmp"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"decklab/mcp-gateway/internal/hostnetwork"
	"decklab/mcp-gateway/internal/stationowner"
)

type certificateRecord struct {
	Identity [2]string `json:"identity"`
	Names    []string  `json:"names"`
	Expires  int64     `json:"expires"`
	Root     []byte    `json:"root"`
}

// Certificate is immutable after publication. Look it up for each TLS
// handshake so a renewal need not stop HTTP or interrupt active sessions.
type Certificate struct {
	certificateRecord
	Origins []string
	Pair    tls.Certificate
	file    os.FileInfo
}

func (n *Node) Active() (*Certificate, string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if c := n.certificate; c != nil {
		n.checkFileLocked(c)
		if c.Expires <= time.Now().Unix() {
			return nil, "retrying"
		}
	}
	return n.certificate, n.certificateStatus
}
func (n *Node) publish(c *Certificate, status string) {
	n.mu.Lock()
	changed := n.certificate != c
	if previous := n.certificate; previous != nil && previous != c {
		n.rememberLocked(previous.Names)
	}
	if c != nil {
		for _, name := range c.Names {
			delete(n.retiredDomains, name)
		}
	}
	n.certificate, n.certificateStatus = c, status
	n.mu.Unlock()
	if changed {
		n.notify(false)
	}
}

func (n *Node) PublicOrigin() string {
	if n.publicOrigin != "" {
		if u, err := url.Parse(n.publicOrigin); err == nil && !n.RetiredDomain(u.Host) {
			return n.publicOrigin
		}
	}
	return PreferredOrigin(n.ListenerOrigins(), "")
}

// SetHTTPSListeners publishes only sockets the Web server actually opened.
// Certificate refresh continues when the host has no usable LAN address.
func (n *Node) SetHTTPSListeners(addresses []string) {
	n.mu.Lock()
	n.httpsListeners = append([]string{}, addresses...)
	n.mu.Unlock()
	n.notify(false)
}

// ListenerOrigins keeps a renewed certificate available for TLS without
// directing setup, clients or center maintenance to a missing listener.
func (n *Node) ListenerOrigins() []string {
	c, _ := n.Active()
	if c == nil {
		return nil
	}
	n.mu.Lock()
	addresses := n.httpsListeners
	n.mu.Unlock()
	if addresses == nil {
		return c.Origins
	}
	return listeningOrigins(c, addresses)
}

func listeningOrigins(c *Certificate, addresses []string) []string {
	network := false
	for _, address := range addresses {
		ip, err := netip.ParseAddr(address)
		if err != nil || ip.IsLoopback() {
			continue
		}
		if ip.IsUnspecified() {
			return c.Origins
		}
		network = true
	}
	if !network {
		return nil
	}
	// With only part of the assignment bound we cannot assume which IP a
	// domain will resolve to. Still offer the working, certified IPs.
	var ips []string
	missing := false
	for i, name := range c.Names {
		if ip, err := netip.ParseAddr(name); err == nil {
			if !slices.Contains(addresses, ip.Unmap().String()) {
				missing = true
				continue
			}
			ips = append(ips, c.Origins[i])
		}
	}
	if missing {
		return ips
	}
	return c.Origins
}

// PreferredOrigin selects the first DNS name among verified certificate origins.
// For a LAN request, viaIP must also be covered and is the only IP fallback.
func PreferredOrigin(origins []string, viaIP string) string {
	var domain, ip string
	for _, origin := range origins {
		u, err := url.Parse(origin)
		if err != nil || u.Hostname() == "" || u.Scheme != "https" {
			continue
		}
		host := u.Hostname()
		if _, err := netip.ParseAddr(host); err != nil {
			domain = cmp.Or(domain, origin)
		} else if viaIP == "" || host == viaIP {
			ip = cmp.Or(ip, origin)
		}
	}
	if viaIP != "" && ip == "" {
		return ""
	}
	return cmp.Or(domain, ip)
}

type manager struct {
	node      *Node
	path      string
	port      int
	automatic bool
}

func (m manager) identity(ctx context.Context) (settings, [2]string, error) {
	c, err := m.node.config(ctx)
	if err != nil {
		return c, [2]string{}, err
	}
	address, e := origin(c.Center)
	if !c.Enrolled || e != nil || !strings.HasPrefix(address, "https://") || m.automatic && address != m.node.defaults.url {
		return c, [2]string{}, nil
	}
	return c, [2]string{c.Center, c.ID}, nil
}
func (m manager) load(identity [2]string) *Certificate {
	b, err := stationowner.ReadPrivate(m.path, 1<<20)
	if err != nil {
		return nil
	}
	line, material, ok := bytes.Cut(b, []byte("\n"))
	var r certificateRecord
	if !ok || len(line) > 32768 || json.Unmarshal(line, &r) != nil || r.Identity != identity {
		return nil
	}
	c, _ := verifyCertificate(r, material, m.port)
	if c != nil {
		if c.file, err = os.Lstat(m.path); err != nil {
			return nil
		}
	}
	return c
}

// UsesCenterCertificate is true even before the first certificate arrives.
// The temporary local certificate must not become the guide's destination.
func (n *Node) UsesCenterCertificate(mode string) bool {
	return mode == "center-issued" || mode == "auto" && n != nil && n.defaults.url != ""
}

func (n *Node) Manage(ctx context.Context, port int, mode string) func() {
	if !n.UsesCenterCertificate(mode) {
		return func() {}
	}
	m := manager{node: n, path: certificatePath(n.base), port: port, automatic: mode == "auto"}
	if guard, err := certificateLock(ctx, n.base); err == nil {
		_, identity, err := m.identity(ctx)
		var current *Certificate
		if err == nil && identity[1] != "" {
			current = m.load(identity)
		}
		n.publish(current, "checking")
		guard.Close()
	}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for ctx.Err() == nil {
			m.refresh(ctx)
			select {
			case <-ctx.Done():
				return
			case <-n.refresh:
			case <-time.After(time.Minute):
			}
		}
	}()
	return func() { cancel(); <-done }
}

func (m manager) refresh(ctx context.Context) {
	guard, err := certificateLock(ctx, m.node.base)
	if err != nil {
		m.node.publish(nil, "retrying")
		return
	}
	defer guard.Close()
	cfg, identity, err := m.identity(ctx)
	if err != nil {
		m.node.publish(nil, "retrying")
		return
	}
	if identity[1] == "" {
		m.node.publish(nil, "not-enrolled")
		return
	}
	result, err := m.renew(ctx, cfg, identity)
	if err == nil {
		m.node.publish(result, "active")
		return
	}
	status := "retrying"
	active, _ := m.node.Active()
	if active != nil && active.Identity != identity {
		active = nil
	}
	var e *Error
	if errors.As(err, &e) {
		switch e.Status {
		case 401:
			_, _ = m.node.withdraw()
			active, status = nil, "registration-refused"
		case 403:
			_, _ = m.node.withdraw()
			active, status = nil, "address-not-assigned"
		case 404:
			status = "issuer-unavailable"
		case 409:
			_, _ = m.node.withdraw()
			active, status = nil, "registration-changed"
		}
	}
	m.node.publish(active, status)
}
func (m manager) renew(ctx context.Context, cfg settings, identity [2]string) (*Certificate, error) {
	current := m.load(identity)
	check := func() error {
		now, id, err := m.identity(ctx)
		if err != nil {
			return err
		}
		if id != identity || cfg.Name != now.Name {
			return changed
		}
		return nil
	}
	request := func(body object) (object, error) {
		if err := check(); err != nil {
			return nil, err
		}
		return m.node.center(ctx, cfg.Center, "station-certificate", cfg.Token, body)
	}
	answer, err := request(object{})
	if err != nil {
		return nil, err
	}
	names := certificateNames(answer)
	if _, err = origins(names, m.port); err != nil {
		return nil, err
	}
	if current != nil && !slices.Equal(current.Names, names) {
		if _, err := m.node.withdraw(); err != nil {
			return nil, err
		}
		current = nil
	}
	if cfg.Automatic && answer["self_enrolled_name"] != nil && answer["self_enrolled_name"] != cfg.Name {
		if err := m.node.reconcileName(ctx, &cfg, str(answer, "self_enrolled_name")); err != nil {
			return nil, err
		}
	}
	crl, valid := answer["crl_url"].(string)
	if answer["crl_url"] != nil && (!valid || !validDistributionPoint(crl)) {
		return nil, invalidCertificate
	}
	if current != nil && current.Expires > time.Now().Unix()+86400 && current.coversCRL(crl) {
		return current, check()
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	csr, err := signRequest(key, names)
	if err != nil {
		return nil, err
	}
	reply, err := request(object{"csr": csr})
	if err != nil {
		return nil, err
	}
	expires, ok := integer(reply["expires"])
	if !ok || !slices.Equal(certificateNames(reply), names) {
		return nil, invalidCertificate
	}
	root, rest := pem.Decode([]byte(str(reply, "root")))
	if root == nil || root.Type != "CERTIFICATE" || len(bytes.TrimSpace(rest)) > 0 {
		return nil, invalidCertificate
	}
	chain := bytes.TrimSpace([]byte(str(reply, "chain")))
	if len(chain) == 0 {
		return nil, invalidCertificate
	}
	for b := chain; len(b) > 0; {
		cert, remaining := pem.Decode(b)
		if !bytes.HasPrefix(b, []byte("-----BEGIN CERTIFICATE-----")) || cert == nil || cert.Type != "CERTIFICATE" || bytes.Count(b[:len(b)-len(remaining)], []byte("-----BEGIN")) != 1 {
			return nil, invalidCertificate
		}
		b = bytes.TrimSpace(remaining)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, err
	}
	material := append(append(chain, '\n'), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})...)
	record := certificateRecord{Identity: identity, Names: names, Root: root.Bytes, Expires: expires}
	c, err := verifyCertificate(record, material, m.port)
	if err != nil {
		return nil, err
	}
	if !c.coversCRL(crl) {
		return nil, invalidCertificate
	}
	header, err := json.Marshal(record)
	if err != nil {
		return nil, err
	}
	// The first metadata line and PEM bundle are compatible with existing
	// installations. Publish only after verifying the leaf and every SAN.
	if err = stationowner.ReplacePrivate(m.path, append(append(header, '\n'), material...), check); err != nil {
		return nil, err
	}
	if c.file, err = os.Lstat(m.path); err != nil {
		return nil, err
	}
	return c, nil
}

func validDistributionPoint(value string) bool {
	u, err := url.Parse(value)
	if err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Hostname() == "" ||
		u.User != nil || u.Path == "" || u.RawQuery != "" || u.ForceQuery || strings.Contains(value, "#") ||
		strings.HasSuffix(u.Host, ":") || u.String() != value {
		return false
	}
	if port := u.Port(); port != "" {
		n, err := strconv.ParseUint(port, 10, 16)
		return err == nil && n > 0
	}
	return true
}

func (c *Certificate) coversCRL(value string) bool {
	return value == "" || slices.Equal(c.Pair.Leaf.CRLDistributionPoints, []string{value})
}

var invalidCertificate = errors.New("invalid center-issued Web certificate")
var sanOID = asn1.ObjectIdentifier{2, 5, 29, 17}

func certificateNames(m object) []string {
	list, _ := m["names"].([]any)
	names := make([]string, len(list))
	for i, v := range list {
		names[i], _ = v.(string)
	}
	return names
}
func origins(names []string, port int) ([]string, error) {
	if len(names) < 1 || len(names) > 8 {
		return nil, invalidCertificate
	}
	var result []string
	for _, name := range names {
		origin, err := hostnetwork.HTTPSOrigin("https://" + hostnetwork.URLHost(name) + ":" + strconv.Itoa(port))
		if err != nil || slices.Contains(result, origin) {
			return nil, invalidCertificate
		}
		result = append(result, origin)
	}
	return result, nil
}

// The issuer compares the CSR in assignment order. x509's standard
// DNSNames/IPAddresses fields group names by type, so encode it explicitly.
func signRequest(key *ecdsa.PrivateKey, names []string) (string, error) {
	values := []asn1.RawValue{}
	for _, name := range names {
		v := asn1.RawValue{Class: asn1.ClassContextSpecific, Tag: 2, Bytes: []byte(name)}
		if addr, err := netip.ParseAddr(name); err == nil {
			v.Tag, v.Bytes = 7, addr.AsSlice()
		}
		values = append(values, v)
	}
	encoded, err := asn1.Marshal(values)
	if err != nil {
		return "", err
	}
	csr, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{ExtraExtensions: []pkix.Extension{{Id: sanOID, Critical: true, Value: encoded}}}, key)
	if err != nil {
		return "", err
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: csr})), nil
}
func verifyCertificate(r certificateRecord, material []byte, port int) (*Certificate, error) {
	addresses, err := origins(r.Names, port)
	if err != nil || r.Expires <= time.Now().Unix() {
		return nil, invalidCertificate
	}
	ca, err := x509.ParseCertificate(r.Root)
	if err != nil || !ca.IsCA {
		return nil, invalidCertificate
	}
	pair, err := tls.X509KeyPair(material, material)
	if err != nil {
		return nil, invalidCertificate
	}
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil || leaf.IsCA || leaf.NotAfter.Unix() != r.Expires {
		return nil, invalidCertificate
	}
	roots, intermediates := x509.NewCertPool(), x509.NewCertPool()
	roots.AddCert(ca)
	for _, der := range pair.Certificate[1:] {
		cert, err := x509.ParseCertificate(der)
		if err != nil {
			return nil, invalidCertificate
		}
		intermediates.AddCert(cert)
	}
	// Reject additional SAN kinds, even ones ignored by crypto/x509.
	names := []string{}
	for _, ext := range leaf.Extensions {
		if !ext.Id.Equal(sanOID) {
			continue
		}
		var values []asn1.RawValue
		rest, err := asn1.Unmarshal(ext.Value, &values)
		if err != nil || len(rest) > 0 {
			return nil, invalidCertificate
		}
		for _, v := range values {
			if v.Class != asn1.ClassContextSpecific || v.IsCompound {
				return nil, invalidCertificate
			}
			switch v.Tag {
			case 2:
				names = append(names, string(v.Bytes))
			case 7:
				ip, ok := netip.AddrFromSlice(v.Bytes)
				if !ok {
					return nil, invalidCertificate
				}
				names = append(names, ip.String())
			default:
				return nil, invalidCertificate
			}
		}
	}
	if len(names) != len(r.Names) {
		return nil, invalidCertificate
	}
	for _, name := range r.Names {
		if !slices.Contains(names, name) {
			return nil, invalidCertificate
		}
		if _, err := leaf.Verify(x509.VerifyOptions{DNSName: name, Roots: roots, Intermediates: intermediates}); err != nil {
			return nil, invalidCertificate
		}
	}
	pair.Leaf = leaf
	return &Certificate{certificateRecord: r, Origins: addresses, Pair: pair}, nil
}
