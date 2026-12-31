//go:build decklab_registry_slice

package stationdb

// Descriptive steps are independent from executable commands. A revision
// match also keeps an older editor from attaching stale text on rollback.
const CaseDefinitionsTable = `CREATE TABLE IF NOT EXISTS board_case_definitions (
    case_id TEXT PRIMARY KEY REFERENCES board_test_cases(id) ON DELETE CASCADE,
    revision INTEGER NOT NULL, prerequisite TEXT NOT NULL, steps TEXT NOT NULL)`

// A step is indexed at admission. Until it settles the original task is
// authoritative. A non-NULL result is an archived, confirmed command.
const CommandStepsTable = `CREATE TABLE IF NOT EXISTS command_steps (
	id TEXT PRIMARY KEY, session_id TEXT NOT NULL REFERENCES tasks(id),
	seq INTEGER NOT NULL, request_id TEXT NOT NULL, kind TEXT NOT NULL, created REAL NOT NULL,
	updated REAL, exit_code INTEGER, result TEXT, progress TEXT, document TEXT,
	UNIQUE(session_id,seq), UNIQUE(session_id,request_id))`

// Each reservation pins its attachment. Generations are unique across
// concurrent sessions of the same transport, including during recovery.
const ChannelOwnersTable = `CREATE TABLE IF NOT EXISTS channel_input_owners (
	serial TEXT NOT NULL REFERENCES boards(serial) ON UPDATE CASCADE,
	channel TEXT NOT NULL CHECK(channel IN ('serial','adb','ssh')), connection_id TEXT NOT NULL,
	id TEXT NOT NULL UNIQUE, actor TEXT NOT NULL, client_id TEXT NOT NULL, session_name TEXT NOT NULL, generation INTEGER NOT NULL,
	token_hash TEXT NOT NULL, state TEXT NOT NULL, expires REAL NOT NULL, updated REAL NOT NULL,
	PRIMARY KEY(serial,channel,generation))`

// An extension owns a physical resource, not a command transport. Expiry
// invalidates input but only a confirmed close releases the handle.
const LinkLeasesTable = `CREATE TABLE IF NOT EXISTS link_leases (
	id TEXT PRIMARY KEY, actor TEXT NOT NULL, client_id TEXT NOT NULL,
	serial TEXT, connection_id TEXT NOT NULL,
	channel TEXT NOT NULL, resource TEXT NOT NULL, generation TEXT NOT NULL,
	mode TEXT NOT NULL CHECK(mode IN ('exclusive','shared')),
	board_policy TEXT NOT NULL CHECK(board_policy IN ('respect','independent')),
	conflicts TEXT NOT NULL, state TEXT NOT NULL CHECK(state IN ('active','recovery','released')),
	expires REAL NOT NULL, updated REAL NOT NULL)`

// Each group is one historical user_version. Additive tables are also
// installed on an already current database so older releases can reopen it.
var registry = layout{application: 0x444c5247, root: "boards", revisions: [][]string{
	{ // 1 initial
		`CREATE TABLE IF NOT EXISTS boards (serial TEXT PRIMARY KEY, label TEXT NOT NULL UNIQUE, info TEXT NOT NULL, first_seen REAL NOT NULL, last_seen REAL NOT NULL, last_path TEXT NOT NULL, last_dev TEXT NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS sessions (sid TEXT PRIMARY KEY, serial TEXT NOT NULL REFERENCES boards(serial), actor TEXT NOT NULL, title TEXT NOT NULL, ip TEXT NOT NULL, started REAL NOT NULL, ended REAL, status TEXT NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS events (id INTEGER PRIMARY KEY, serial TEXT NOT NULL REFERENCES boards(serial), ts REAL NOT NULL, actor TEXT NOT NULL, action TEXT NOT NULL, detail TEXT NOT NULL)`,
		`CREATE INDEX IF NOT EXISTS session_board ON sessions(serial, started DESC)`,
		`CREATE INDEX IF NOT EXISTS event_board ON events(serial, id DESC)`,
	},
	{ // 2 history
		`ALTER TABLE sessions ADD COLUMN completed INTEGER`,
		`ALTER TABLE sessions ADD COLUMN exit_code INTEGER`,
		`CREATE TABLE IF NOT EXISTS identity_conflicts (serial TEXT PRIMARY KEY, detected REAL NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS commands (serial TEXT NOT NULL REFERENCES boards(serial), command TEXT NOT NULL, first_used REAL NOT NULL, last_used REAL NOT NULL, use_count INTEGER NOT NULL, PRIMARY KEY(serial, command))`,
		`CREATE INDEX IF NOT EXISTS command_board ON commands(serial, use_count DESC, last_used DESC)`,
	},
	{ // 3 tasks
		`CREATE TABLE IF NOT EXISTS tasks (id TEXT PRIMARY KEY, kind TEXT NOT NULL, actor TEXT NOT NULL, client_id TEXT NOT NULL, state TEXT NOT NULL, progress TEXT NOT NULL, result TEXT, error TEXT NOT NULL, created REAL NOT NULL, updated REAL NOT NULL, cancel_requested INTEGER NOT NULL DEFAULT 0)`,
		`CREATE TABLE IF NOT EXISTS task_targets (task_id TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE, serial TEXT NOT NULL, connection_id TEXT NOT NULL, PRIMARY KEY(task_id, serial, connection_id))`,
		`CREATE INDEX IF NOT EXISTS task_history ON tasks(created DESC, id DESC)`,
		`CREATE INDEX IF NOT EXISTS task_board ON task_targets(serial, task_id)`,
	},
	{ // 4 artifacts
		`CREATE TABLE IF NOT EXISTS transfer_artifacts (id TEXT PRIMARY KEY, actor TEXT NOT NULL, serial TEXT NOT NULL, direction TEXT NOT NULL, name TEXT NOT NULL, size INTEGER NOT NULL, received INTEGER NOT NULL, sha256 TEXT NOT NULL, state TEXT NOT NULL, task_id TEXT REFERENCES tasks(id), created REAL NOT NULL, updated REAL NOT NULL)`,
		`CREATE INDEX IF NOT EXISTS artifact_expiry ON transfer_artifacts(state,updated)`,
	},
	{ // 5 connections
		`CREATE TABLE IF NOT EXISTS connection_identities (connection_id TEXT PRIMARY KEY, serial TEXT NOT NULL REFERENCES boards(serial), identified REAL NOT NULL)`,
		`CREATE INDEX IF NOT EXISTS connection_board ON connection_identities(serial)`,
	},
	{ // 6 probe settings
		`CREATE TABLE IF NOT EXISTS probe_settings (port TEXT PRIMARY KEY, document TEXT NOT NULL)`,
	},
	{ // 7 ssh credentials
		`CREATE TABLE IF NOT EXISTS ssh_credentials (serial TEXT PRIMARY KEY REFERENCES boards(serial) ON UPDATE CASCADE, ssh_user TEXT NOT NULL, ssh_password TEXT NOT NULL, revision INTEGER NOT NULL)`,
	},
	{ // 8 flashing
		`CREATE TABLE IF NOT EXISTS task_board_targets (task_id TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE, serial TEXT NOT NULL REFERENCES boards(serial) ON UPDATE CASCADE, PRIMARY KEY(task_id,serial))`,
		`CREATE INDEX IF NOT EXISTS task_board_identity ON task_board_targets(serial,task_id)`,
		`CREATE TABLE IF NOT EXISTS flash_plans (id TEXT PRIMARY KEY, actor TEXT NOT NULL, serial TEXT NOT NULL REFERENCES boards(serial) ON UPDATE CASCADE, digest TEXT NOT NULL, document TEXT NOT NULL, created REAL NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS flash_requests (actor TEXT NOT NULL, request_id TEXT NOT NULL, input_digest TEXT NOT NULL, task_id TEXT NOT NULL REFERENCES tasks(id), PRIMARY KEY(actor,request_id))`,
		`CREATE TABLE IF NOT EXISTS flash_details (task_id TEXT PRIMARY KEY REFERENCES tasks(id), document TEXT NOT NULL, next_event INTEGER NOT NULL DEFAULT 0)`,
		`CREATE TABLE IF NOT EXISTS flash_events (task_id TEXT NOT NULL REFERENCES tasks(id), cursor INTEGER NOT NULL, document TEXT NOT NULL, PRIMARY KEY(task_id,cursor))`,
		`CREATE TABLE IF NOT EXISTS flash_resource_holds (resource TEXT PRIMARY KEY, task_id TEXT NOT NULL REFERENCES tasks(id), state TEXT NOT NULL, updated REAL NOT NULL)`,
	},
	{ // 9 attachment labels
		`CREATE TABLE IF NOT EXISTS attachment_labels (port TEXT PRIMARY KEY, label TEXT NOT NULL)`,
	},
	{ // 10 flash targets
		`CREATE TABLE IF NOT EXISTS flash_targets (id TEXT PRIMARY KEY, generation TEXT NOT NULL, serial TEXT REFERENCES boards(serial) ON UPDATE CASCADE, document TEXT NOT NULL, seen REAL NOT NULL, present INTEGER NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS task_flash_targets (task_id TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE, target_id TEXT NOT NULL REFERENCES flash_targets(id), generation TEXT NOT NULL, PRIMARY KEY(task_id,target_id))`,
		`CREATE INDEX IF NOT EXISTS task_flash_endpoint ON task_flash_targets(target_id,task_id)`,
		`ALTER TABLE flash_plans RENAME TO flash_plans_before_targets`,
		`CREATE TABLE flash_plans (id TEXT PRIMARY KEY, actor TEXT NOT NULL, serial TEXT REFERENCES boards(serial) ON UPDATE CASCADE, digest TEXT NOT NULL, document TEXT NOT NULL, created REAL NOT NULL, target_id TEXT REFERENCES flash_targets(id), CHECK(serial IS NOT NULL OR target_id IS NOT NULL))`,
		`INSERT INTO flash_plans(id,actor,serial,digest,document,created) SELECT id,actor,serial,digest,document,created FROM flash_plans_before_targets`,
		`DROP TABLE flash_plans_before_targets`,
	},
	{ // 11 board input owners
		`CREATE INDEX IF NOT EXISTS flash_request_task ON flash_requests(task_id)`,
		`CREATE TABLE IF NOT EXISTS board_input_owners (serial TEXT PRIMARY KEY REFERENCES boards(serial) ON UPDATE CASCADE, id TEXT NOT NULL, actor TEXT NOT NULL, client_id TEXT NOT NULL, generation INTEGER NOT NULL, token_hash TEXT NOT NULL, state TEXT NOT NULL, expires REAL NOT NULL, updated REAL NOT NULL)`,
	},
	{ // 12 board test cases
		`CREATE TABLE IF NOT EXISTS board_test_cases (id TEXT PRIMARY KEY, name TEXT NOT NULL, script TEXT NOT NULL, timeout INTEGER NOT NULL, revision INTEGER NOT NULL)`,
	},
	{ // 13 board test commands
		`ALTER TABLE board_test_cases ADD COLUMN commands TEXT NOT NULL DEFAULT '[]'`,
	},
	{ // 14 log aliases
		`CREATE TABLE IF NOT EXISTS log_aliases (serial TEXT NOT NULL REFERENCES boards(serial) ON UPDATE CASCADE ON DELETE CASCADE, kind TEXT NOT NULL, name TEXT NOT NULL, alias TEXT NOT NULL, PRIMARY KEY(serial, kind, name))`,
	},
	{ // 15 board usage history
		`CREATE TABLE IF NOT EXISTS board_usage_history (serial TEXT NOT NULL REFERENCES boards(serial) ON UPDATE CASCADE ON DELETE CASCADE, sampled_at REAL NOT NULL, document TEXT NOT NULL, PRIMARY KEY(serial, sampled_at))`,
		`CREATE INDEX IF NOT EXISTS board_usage_history_sampled ON board_usage_history(sampled_at)`,
	},
	{ // 16 fleet claims
		`CREATE TABLE IF NOT EXISTS fleet_claims (id TEXT PRIMARY KEY, serial TEXT NOT NULL, connection_id TEXT NOT NULL, actor TEXT NOT NULL, generation INTEGER NOT NULL)`,
	},
	{ // 17 terminal audit routes
		`CREATE TABLE IF NOT EXISTS terminal_audit_routes (serial TEXT PRIMARY KEY REFERENCES boards(serial) ON UPDATE CASCADE, audit_key TEXT NOT NULL UNIQUE)`,
	},
}, additions: []string{
	`CREATE TABLE IF NOT EXISTS managed_ports(path TEXT PRIMARY KEY, id TEXT UNIQUE NOT NULL, connection_id TEXT UNIQUE NOT NULL)`,
	`CREATE TABLE IF NOT EXISTS task_cancellations(task_id TEXT PRIMARY KEY REFERENCES tasks(id) ON DELETE CASCADE, requested_at REAL NOT NULL)`,
	`CREATE TABLE IF NOT EXISTS port_intervals(id INTEGER PRIMARY KEY, port TEXT NOT NULL, alias TEXT NOT NULL DEFAULT '', serial TEXT NOT NULL REFERENCES boards(serial) ON UPDATE CASCADE, connection_id TEXT NOT NULL DEFAULT '', from_ts REAL NOT NULL, to_ts REAL, source TEXT NOT NULL, CHECK (to_ts IS NULL OR to_ts >= from_ts))`,
	`CREATE UNIQUE INDEX IF NOT EXISTS port_intervals_open_port ON port_intervals(port) WHERE to_ts IS NULL`,
	`CREATE UNIQUE INDEX IF NOT EXISTS port_intervals_open_serial ON port_intervals(serial) WHERE to_ts IS NULL`,
	`CREATE INDEX IF NOT EXISTS port_intervals_serial_time ON port_intervals(serial, from_ts DESC)`,
	`CREATE INDEX IF NOT EXISTS port_intervals_port_time ON port_intervals(port, from_ts DESC)`,
	`CREATE TABLE IF NOT EXISTS station_usb_enumeration(task_id TEXT PRIMARY KEY, mode TEXT NOT NULL CHECK (mode IN ('shared','exclusive')), created REAL NOT NULL)`,
	CaseDefinitionsTable,
	CommandStepsTable,
	ChannelOwnersTable,
	LinkLeasesTable,
	LinkBindingsTable,
	LinkRequestsTable,
	`CREATE INDEX IF NOT EXISTS link_occupied ON link_leases(serial,resource) WHERE state!='released'`,
	`CREATE INDEX IF NOT EXISTS command_steps_time ON command_steps(kind,created)`,
	`CREATE INDEX IF NOT EXISTS command_session_leases ON tasks(json_extract(result,'$.reservation_id')) WHERE kind='command-session' AND state='running'`,
	`CREATE INDEX IF NOT EXISTS command_artifact_task ON transfer_artifacts(task_id) WHERE task_id IS NOT NULL`,
	// Restart and periodic expiry must not walk the station's entire history.
	`CREATE INDEX IF NOT EXISTS switch_events ON events(detail,id DESC)
		WHERE action IN ('switch-armed','switch-port','attachment-bound','identified','identified-usb-link')`,
	`CREATE INDEX IF NOT EXISTS adb_path_events ON events(serial,id DESC) WHERE action='adb-usb-path'`,
	`CREATE INDEX IF NOT EXISTS collector_events ON events(detail) WHERE actor='collector'`,
	`CREATE INDEX IF NOT EXISTS task_connection ON task_targets(connection_id,task_id)`,
	`CREATE INDEX IF NOT EXISTS task_state_kind ON tasks(state,kind)`,
}, columns: map[string]string{
	"boards":                  "serial label info first_seen last_seen last_path last_dev",
	"sessions":                "sid serial actor title ip started ended status completed exit_code",
	"events":                  "id serial ts actor action detail",
	"identity_conflicts":      "serial detected",
	"commands":                "serial command first_used last_used use_count",
	"tasks":                   "id kind actor client_id state progress result error created updated cancel_requested",
	"command_steps":           "id session_id seq request_id kind created updated exit_code result progress document",
	"managed_ports":           "path id connection_id",
	"task_cancellations":      "task_id requested_at",
	"task_targets":            "task_id serial connection_id",
	"transfer_artifacts":      "id actor serial direction name size received sha256 state task_id created updated",
	"connection_identities":   "connection_id serial identified",
	"probe_settings":          "port document",
	"ssh_credentials":         "serial ssh_user ssh_password revision",
	"task_board_targets":      "task_id serial",
	"flash_plans":             "id actor serial digest document created target_id",
	"flash_requests":          "actor request_id input_digest task_id",
	"flash_details":           "task_id document next_event",
	"flash_events":            "task_id cursor document",
	"flash_resource_holds":    "resource task_id state updated",
	"attachment_labels":       "port label",
	"flash_targets":           "id generation serial document seen present",
	"task_flash_targets":      "task_id target_id generation",
	"board_input_owners":      "serial id actor client_id generation token_hash state expires updated",
	"channel_input_owners":    "serial channel connection_id id actor client_id session_name generation token_hash state expires updated",
	"link_leases":             "id actor client_id serial connection_id channel resource generation mode board_policy conflicts state expires updated",
	"link_bindings":           "resource definition revision serial display",
	"link_requests":           "caller request_id digest created updated state receipt",
	"fleet_claims":            "id serial connection_id actor generation",
	"board_case_definitions":  "case_id revision prerequisite steps",
	"board_test_cases":        "id name script timeout revision commands",
	"log_aliases":             "serial kind name alias",
	"board_usage_history":     "serial sampled_at document",
	"port_intervals":          "id port alias serial connection_id from_ts to_ts source",
	"station_usb_enumeration": "task_id mode created",
	"terminal_audit_routes":   "serial audit_key",
}}
var grants = layout{application: 0x444c4147, root: "grants", revisions: [][]string{
	{ // 1 initial
		`CREATE TABLE IF NOT EXISTS grants (id TEXT PRIMARY KEY, token_hash TEXT UNIQUE NOT NULL, actor TEXT NOT NULL, scope TEXT NOT NULL, serial TEXT NOT NULL, created INTEGER NOT NULL, expires INTEGER, revoked INTEGER)`,
	},
	{ // 2 connections
		`ALTER TABLE grants ADD COLUMN key TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE grants ADD COLUMN connection_id TEXT NOT NULL DEFAULT ''`,
	},
	{ // 3 revocations
		`ALTER TABLE grants ADD COLUMN revocation_generation INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE grants ADD COLUMN backend_confirmed_generation INTEGER NOT NULL DEFAULT 0`,
		`UPDATE grants SET revocation_generation=1 WHERE revoked IS NOT NULL AND revocation_generation=0`,
		`CREATE TABLE IF NOT EXISTS actor_revocations (actor TEXT PRIMARY KEY, generation INTEGER NOT NULL, updated REAL NOT NULL)`,
	},
	{ // 4 collaboration
		`CREATE TABLE IF NOT EXISTS collaborators (id TEXT PRIMARY KEY, token_hash TEXT UNIQUE NOT NULL, name TEXT NOT NULL, role TEXT NOT NULL, delegate INTEGER NOT NULL, created INTEGER NOT NULL, expires INTEGER NOT NULL, revoked INTEGER)`,
		`ALTER TABLE grants ADD COLUMN name TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE grants ADD COLUMN issuer TEXT NOT NULL DEFAULT ''`,
	},
	{ // 5 roles
		`ALTER TABLE grants ADD COLUMN role TEXT NOT NULL DEFAULT ''`,
		`UPDATE grants SET role=COALESCE((SELECT role FROM collaborators WHERE collaborators.id=grants.issuer), 'observer') WHERE issuer<>''`,
	},
	{ // 6 admin sessions
		`CREATE TABLE IF NOT EXISTS administrator_sessions (token_hash TEXT PRIMARY KEY, password_proof TEXT NOT NULL, expires INTEGER NOT NULL)`,
	},
}, additions: []string{
	`CREATE TABLE IF NOT EXISTS mcp_tasks (id TEXT PRIMARY KEY, actor TEXT NOT NULL, tool TEXT NOT NULL, replay TEXT UNIQUE, created INTEGER NOT NULL, updated INTEGER NOT NULL, expires INTEGER NOT NULL, status TEXT NOT NULL, message TEXT NOT NULL, receipts TEXT NOT NULL, sealed BLOB)`,
	`CREATE INDEX IF NOT EXISTS mcp_tasks_expiry ON mcp_tasks(expires)`,
	`CREATE TABLE IF NOT EXISTS case_debug_grants (grant_id TEXT PRIMARY KEY, case_code TEXT NOT NULL, pc_script_sha256 TEXT NOT NULL)`,
	`CREATE TABLE IF NOT EXISTS fleet_maintenance_redemptions (nonce TEXT PRIMARY KEY, grant_id TEXT NOT NULL UNIQUE, node_id TEXT NOT NULL, purpose TEXT NOT NULL, ticket_expires INTEGER NOT NULL)`,
	`CREATE TABLE IF NOT EXISTS fleet_maintenance_allocations (grant_id TEXT PRIMARY KEY, allocation_id TEXT NOT NULL, resource_id TEXT NOT NULL, connection_id TEXT NOT NULL)`,
}, columns: map[string]string{
	"grants":                        "id token_hash actor scope serial created expires revoked key connection_id revocation_generation backend_confirmed_generation name issuer role",
	"actor_revocations":             "actor generation updated",
	"collaborators":                 "id token_hash name role delegate created expires revoked",
	"administrator_sessions":        "token_hash password_proof expires",
	"mcp_tasks":                     "id actor tool replay created updated expires status message receipts sealed",
	"case_debug_grants":             "grant_id case_code pc_script_sha256",
	"fleet_maintenance_redemptions": "nonce grant_id node_id purpose ticket_expires",
	"fleet_maintenance_allocations": "grant_id allocation_id resource_id connection_id",
}}
