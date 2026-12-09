// Package maintenance signs a short-lived request for one station to
// exchange into its own board-scoped credential.
package maintenance

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net/url"
	"os"
	"strings"
	"time"

	"decklab/fleet-center/internal/store"
)

const exchangeLifetime = 2 * time.Minute

type Signer struct {
	issuer string
	key    ed25519.PrivateKey
}

type claims struct {
	Version    int    `json:"version"`
	Issuer     string `json:"issuer"`
	Project    string `json:"project"`
	Node       string `json:"node_id"`
	Resource   string `json:"resource_id"`
	Serial     string `json:"serial"`
	Connection string `json:"connection_id"`
	Station    string `json:"station_origin"`
	Purpose    string `json:"purpose"`
	Role       string `json:"role"`
	Nonce      string `json:"nonce"`
	Issued     int64  `json:"issued"`
	Expires    int64  `json:"expires"`
	Allocation string `json:"allocation_id,omitempty"`
}

type Ticket struct {
	Value   string `json:"ticket"`
	Expires int64  `json:"expires"`
}

func Load(path, issuer string) (*Signer, error) {
	value, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	block, rest := pem.Decode(value)
	if block == nil || block.Type != "PRIVATE KEY" || len(strings.TrimSpace(string(rest))) != 0 {
		return nil, errors.New("maintenance signer must be an Ed25519 PKCS#8 private key")
	}
	decoded, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	key, ok := decoded.(ed25519.PrivateKey)
	if err != nil || !ok {
		return nil, errors.New("maintenance signer must be an Ed25519 PKCS#8 private key")
	}
	return newSigner(key, issuer)
}

func newSigner(key ed25519.PrivateKey, issuer string) (*Signer, error) {
	u, err := url.Parse(issuer)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil ||
		u.Path != "" && u.Path != "/" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return nil, errors.New("maintenance signer requires a configured HTTPS center origin")
	}
	return &Signer{issuer: "https://" + strings.ToLower(u.Host), key: key}, nil
}

func (s *Signer) PublicKey() string {
	return base64.RawURLEncoding.EncodeToString(s.key.Public().(ed25519.PublicKey))
}

func (s *Signer) Issue(target store.MaintenanceTarget, purpose string, now time.Time) (Ticket, error) {
	if purpose != "web" && purpose != "mcp" {
		return Ticket{}, &store.Error{Status: 400, Code: "invalid-maintenance-purpose"}
	}
	nonce := make([]byte, 24)
	rand.Read(nonce)
	expires := now.Add(exchangeLifetime).Unix()
	version, framing := 1, "decklab-fleet-v1"
	if target.Allocation != "" {
		version, framing = 2, "decklab-fleet-v2"
	}
	message, err := json.Marshal(claims{Version: version, Issuer: s.issuer, Project: target.Project,
		Node: target.Node, Resource: target.Resource, Serial: target.Serial, Connection: target.Connection,
		Station: target.Origin, Purpose: purpose, Role: "maintainer", Nonce: base64.RawURLEncoding.EncodeToString(nonce),
		Issued: now.Unix(), Expires: expires, Allocation: target.Allocation})
	if err != nil {
		return Ticket{}, err
	}
	encoded := base64.RawURLEncoding.EncodeToString(message)
	signed := framing + "." + encoded
	signature := ed25519.Sign(s.key, []byte(signed))
	return Ticket{Value: signed + "." + base64.RawURLEncoding.EncodeToString(signature), Expires: expires}, nil
}
