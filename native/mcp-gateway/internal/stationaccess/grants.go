//go:build decklab_registry_slice

// Package stationaccess implements the shared station authorization store.
// The Web service and collector use the same local database.
package stationaccess

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"decklab/mcp-gateway/internal/stationdb"
)

const (
	grantFields = "id,actor,scope,serial,created,expires,revoked,key,connection_id,revocation_generation,backend_confirmed_generation,name,issuer,role," +
		"coalesce((SELECT case_code FROM case_debug_grants WHERE grant_id=grants.id),'')," +
		"coalesce((SELECT pc_script_sha256 FROM case_debug_grants WHERE grant_id=grants.id),'')"
	agentPrefix      = "decklab-ag-"
	fleetPrefix      = "decklab-fleet-ag-"
	allocationPrefix = "decklab-allocation-ag-"
)

var (
	ErrDenied    = errors.New("authorization denied or expired")
	actorPattern = regexp.MustCompile(`^shared-agent/[0-9a-f]{16}$`)
	memberID     = regexp.MustCompile(`^[0-9a-f]{16}$`)
)

type Grant struct {
	ID             string       `json:"id"`
	Actor          string       `json:"actor"`
	Scope          string       `json:"scope"`
	Serial         string       `json:"serial"`
	Created        int64        `json:"created"`
	Expires        *int64       `json:"expires"`
	Revoked        *int64       `json:"revoked"`
	Key            string       `json:"key"`
	Connection     string       `json:"connection_id"`
	Generation     int64        `json:"revocation_generation"`
	Confirmed      int64        `json:"backend_confirmed_generation"`
	Name           string       `json:"name"`
	Issuer         string       `json:"issuer"`
	Role           string       `json:"role"`
	CaseCode       string       `json:"case_code,omitempty"`
	PCScriptSHA256 string       `json:"pc_script_sha256,omitempty"`
	Fleet          *Maintenance `json:"fleet_maintenance,omitempty"`
}

type ListedGrant struct {
	Grant
	IssuerName *string `json:"issuer_name"`
}

type Maintenance struct {
	Node       string `json:"node_id"`
	Purpose    string `json:"purpose"`
	Allocation string `json:"allocation_id,omitempty"`
	Resource   string `json:"resource_id,omitempty"`
	Connection string `json:"connection_id,omitempty"`
}

type Ticket struct {
	Maintenance
	Nonce, Serial, Project string
	Expires                int64
}

type GrantRequest struct {
	Scope, Serial, Key, Connection string
	Name, Issuer, Role             string
	CaseCode, PCScriptSHA256       string
	TTL                            *int64
	Fleet                          *Ticket
}

type Store struct {
	db     *stationdb.Database
	now    func() time.Time
	gate   sync.Mutex
	active map[string]int
}

func Open(ctx context.Context, path string) (*Store, error) {
	db, err := stationdb.OpenGrants(ctx, path)
	if err != nil {
		return nil, err
	}
	return &Store{db: db, now: time.Now, active: map[string]int{}}, nil
}

func (s *Store) Close() error { return s.db.Close() }

func id() string {
	var data [8]byte
	rand.Read(data[:])
	return hex.EncodeToString(data[:])
}
func secret() string {
	var data [32]byte
	rand.Read(data[:])
	return base64.RawURLEncoding.EncodeToString(data[:])
}
func hash(value string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(value))) }

func rank(role string) int {
	switch role {
	case "maintainer":
		return 3
	case "operator":
		return 2
	case "observer":
		return 1
	}
	return 0
}
func name(value string, required bool) (string, error) {
	trimmed := strings.TrimSpace(value)
	invalid := required && trimmed == "" || !utf8.ValidString(value) || utf8.RuneCountInString(trimmed) > 64
	for _, r := range value {
		if !(unicode.IsGraphic(r) || unicode.In(r, unicode.Zl, unicode.Zp)) {
			invalid = true
			break
		}
	}
	if invalid {
		return "", errors.New("备注名应为 1 到 64 个可显示字符")
	}
	return trimmed, nil
}

func (g *Grant) destinations() []any {
	return []any{&g.ID, &g.Actor, &g.Scope, &g.Serial, &g.Created, &g.Expires, &g.Revoked, &g.Key, &g.Connection, &g.Generation, &g.Confirmed, &g.Name, &g.Issuer, &g.Role, &g.CaseCode, &g.PCScriptSHA256}
}

func (g Grant) DebugBinding() *CaseDebug {
	if g.Scope != CaseScope || g.Role != CaseDebugRole {
		return nil
	}
	return &CaseDebug{Serial: g.Serial, CaseCode: g.CaseCode, PCScriptSHA256: g.PCScriptSHA256}
}

func (s *Store) Issue(ctx context.Context, req GrantRequest) (string, Grant, error) {
	var g Grant
	if (req.CaseCode != "" || req.PCScriptSHA256 != "") && (req.Scope != CaseScope || req.Role != CaseDebugRole) {
		return "", Grant{}, ErrDenied
	}
	switch req.Scope {
	case CaseScope:
		if req.Connection != "" || req.Key != "" || req.Issuer != "" || req.Fleet != nil || req.TTL == nil || *req.TTL < 1 || *req.TTL > CaseTTL {
			return "", Grant{}, ErrDenied
		}
		switch req.Role {
		case CaseRole:
			if req.Serial != "" {
				return "", Grant{}, ErrDenied
			}
		case CaseDebugRole:
			binding := CaseDebug{Serial: req.Serial, CaseCode: req.CaseCode, PCScriptSHA256: req.PCScriptSHA256}
			if !binding.Valid() {
				return "", Grant{}, ErrDenied
			}
			g.Serial, g.CaseCode, g.PCScriptSHA256 = binding.Serial, binding.CaseCode, binding.PCScriptSHA256
		default:
			return "", Grant{}, ErrDenied
		}
	case "all":
	case "device":
		if req.Serial == "" {
			return "", Grant{}, errors.New("invalid grant scope")
		}
		g.Serial = req.Serial
	case "connection":
		if req.Key == "" || req.Connection == "" || utf8.RuneCountInString(req.Key) > 256 || utf8.RuneCountInString(req.Connection) > 80 {
			return "", Grant{}, errors.New("invalid connection grant target")
		}
		g.Key, g.Connection = req.Key, req.Connection
	default:
		return "", Grant{}, errors.New("invalid grant scope")
	}
	label, err := name(req.Name, false)
	if err != nil {
		return "", Grant{}, err
	}
	if req.Scope != CaseScope && req.Role != "" && rank(req.Role) == 0 {
		return "", Grant{}, errors.New("请选择有效的 Agent 角色")
	}
	g.ID = id()
	g.Name, g.Scope, g.Actor, g.Issuer, g.Role = label, req.Scope, "shared-agent/"+g.ID, req.Issuer, req.Role
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", Grant{}, err
	}
	defer tx.Rollback()
	now := s.now().Unix()
	g.Created = now
	if req.TTL != nil {
		if *req.TTL < 1 || *req.TTL > math.MaxInt64-now {
			return "", Grant{}, errors.New("invalid grant lifetime")
		}
		until := now + *req.TTL
		g.Expires = &until
	}
	prefix := agentPrefix
	if ticket := req.Fleet; ticket != nil {
		if g.Scope != "device" || g.Role != "maintainer" || req.TTL == nil || g.Issuer != "" || g.Serial != ticket.Serial {
			return "", Grant{}, errors.New("invalid maintenance grant")
		}
		if err = redeem(ctx, tx, g, *ticket); err != nil {
			return "", Grant{}, err
		}
		prefix = fleetPrefix
		if ticket.Allocation != "" {
			prefix = allocationPrefix
		}
	}
	if g.Issuer != "" {
		var role string
		var expires int64
		err = tx.QueryRowContext(ctx, "SELECT role,expires FROM collaborators WHERE id=? AND revoked IS NULL AND expires>? AND delegate=1", req.Issuer, now).Scan(&role, &expires)
		if errors.Is(err, sql.ErrNoRows) {
			return "", Grant{}, fmt.Errorf("%w: 该协作者当前无权发放 Agent 授权", ErrDenied)
		}
		if err != nil {
			return "", Grant{}, err
		}
		if g.Expires == nil || *g.Expires > expires {
			g.Expires = &expires
		}
		if g.Role == "" {
			g.Role = role
		}
		if rank(role) == 0 || rank(g.Role) > rank(role) {
			return "", Grant{}, fmt.Errorf("%w: Agent 的角色不能超过授权人的权限", ErrDenied)
		}
	}
	token := prefix + secret()
	_, err = tx.ExecContext(ctx, `INSERT INTO grants
 (id,token_hash,actor,scope,serial,created,expires,revoked,key,connection_id,name,issuer,role)
 VALUES (?,?,?,?,?,?,?,NULL,?,?,?,?,?)`, g.ID, hash(token), g.Actor, g.Scope, g.Serial, now, g.Expires, g.Key, g.Connection, g.Name, g.Issuer, g.Role)
	if err != nil {
		return "", Grant{}, err
	}
	if g.Scope == CaseScope && g.Role == CaseDebugRole {
		if _, err = tx.ExecContext(ctx, "INSERT INTO case_debug_grants (grant_id,case_code,pc_script_sha256) VALUES(?,?,?)", g.ID, g.CaseCode, g.PCScriptSHA256); err != nil {
			return "", Grant{}, err
		}
	}
	if err = tx.Commit(); err != nil {
		return "", Grant{}, err
	}
	return token, g, nil
}

// Ticket reuse and creation of the resulting single-board grant share one
// transaction. Active ticket grants retain their own expiry after redemption.
func redeem(ctx context.Context, tx *sql.Tx, g Grant, t Ticket) error {
	if t.Expires <= g.Created || t.Nonce == "" {
		return fmt.Errorf("%w: 维护票据已过期，请回中心重新获取", ErrDenied)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM fleet_maintenance_redemptions WHERE ticket_expires<=? AND NOT EXISTS
 (SELECT 1 FROM grants WHERE grants.id=grant_id AND grants.expires>?)`, g.Created, g.Created); err != nil {
		return err
	}
	r, err := tx.ExecContext(ctx, "INSERT OR IGNORE INTO fleet_maintenance_redemptions VALUES(?,?,?,?,?)", t.Nonce, g.ID, t.Node, t.Purpose, t.Expires)
	if err != nil {
		return err
	}
	if n, err := r.RowsAffected(); err != nil || n != 1 {
		return fmt.Errorf("%w: 维护票据已使用，请回中心重新获取", ErrDenied)
	}
	if t.Allocation != "" {
		if _, err = tx.ExecContext(ctx, `DELETE FROM fleet_maintenance_allocations WHERE NOT EXISTS
  (SELECT 1 FROM fleet_maintenance_redemptions r WHERE r.grant_id=fleet_maintenance_allocations.grant_id)`); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, "INSERT INTO fleet_maintenance_allocations VALUES(?,?,?,?)", g.ID, t.Allocation, t.Resource, t.Connection)
	}
	return err
}

func IsAgent(token string) bool {
	return len(token) <= 128 && (strings.HasPrefix(token, agentPrefix) || strings.HasPrefix(token, "seriald-ag-") || strings.HasPrefix(token, fleetPrefix) || strings.HasPrefix(token, allocationPrefix))
}

// GrantReference can recheck a delegated operation without retaining its
// parent bearer. Only the original credential can construct a reference.
type GrantReference struct {
	digest           string
	allocated, fleet bool
}

func Reference(token string) GrantReference {
	if !IsAgent(token) {
		return GrantReference{}
	}
	return GrantReference{digest: hash(token), allocated: strings.HasPrefix(token, allocationPrefix), fleet: strings.HasPrefix(token, fleetPrefix)}
}

func (s *Store) lookup(ctx context.Context, ref GrantReference) (Grant, error) {
	if ref.digest == "" {
		return Grant{}, ErrDenied
	}
	var g Grant
	err := s.db.QueryRowContext(ctx, "SELECT "+grantFields+" FROM grants WHERE token_hash=?", ref.digest).Scan(g.destinations()...)
	if errors.Is(err, sql.ErrNoRows) {
		return Grant{}, ErrDenied
	}
	if err != nil {
		return Grant{}, err
	}
	if g.Revoked != nil || g.Expires != nil && *g.Expires <= s.now().Unix() {
		return Grant{}, ErrDenied
	}
	if ref.allocated || ref.fleet {
		var m Maintenance
		err = s.db.QueryRowContext(ctx, `SELECT r.node_id,r.purpose,coalesce(a.allocation_id,''),coalesce(a.resource_id,''),coalesce(a.connection_id,'')
   FROM fleet_maintenance_redemptions r LEFT JOIN fleet_maintenance_allocations a ON a.grant_id=r.grant_id WHERE r.grant_id=?`, g.ID).Scan(&m.Node, &m.Purpose, &m.Allocation, &m.Resource, &m.Connection)
		if errors.Is(err, sql.ErrNoRows) || (m.Allocation != "") != ref.allocated {
			return Grant{}, ErrDenied
		}
		if err != nil {
			return Grant{}, err
		}
		g.Fleet = &m
	}
	return g, nil
}

// Lookup rechecks the live sharing policy on every use of a center ticket.
// A local agent token is never a browser session.
func (s *Store) Lookup(ctx context.Context, token, purpose string, allowed func(node, serial string) bool) (Grant, error) {
	return s.LookupReference(ctx, Reference(token), purpose, allowed)
}

func (s *Store) LookupReference(ctx context.Context, ref GrantReference, purpose string, allowed func(node, serial string) bool) (Grant, error) {
	g, err := s.lookup(ctx, ref)
	if err != nil {
		return Grant{}, err
	}
	if g.Fleet != nil {
		if g.Fleet.Purpose != purpose || allowed == nil || !allowed(g.Fleet.Node, g.Serial) {
			return Grant{}, ErrDenied
		}
	} else if purpose == "web" {
		return Grant{}, ErrDenied
	}
	return g, nil
}

func (s *Store) CenterActor(ctx context.Context, actor string) (bool, error) {
	var found bool
	err := s.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM grants g JOIN fleet_maintenance_redemptions r ON r.grant_id=g.id WHERE g.actor=?)", actor).Scan(&found)
	return found, err
}

func (s *Store) List(ctx context.Context, issuer *string) ([]ListedGrant, error) {
	query := "SELECT " + grantFields + ",(SELECT name FROM collaborators WHERE id=grants.issuer) FROM grants"
	var args []any
	if issuer != nil {
		query += " WHERE issuer=?"
		args = append(args, *issuer)
	}
	rows, err := s.db.QueryContext(ctx, query+" ORDER BY created DESC,id DESC LIMIT 200", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []ListedGrant{}
	for rows.Next() {
		var g ListedGrant
		if err = rows.Scan(append(g.destinations(), &g.IssuerName)...); err != nil {
			return nil, err
		}
		result = append(result, g)
	}
	return result, rows.Err()
}
