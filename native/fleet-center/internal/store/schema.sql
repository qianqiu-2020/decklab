CREATE TABLE IF NOT EXISTS projects(token TEXT PRIMARY KEY, project TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS project_browser_sessions(session TEXT PRIMARY KEY, project_token TEXT NOT NULL,
    expires INTEGER NOT NULL, FOREIGN KEY(project_token) REFERENCES projects(token) ON DELETE CASCADE);
CREATE INDEX IF NOT EXISTS browser_session_expiry ON project_browser_sessions(expires);
CREATE TABLE IF NOT EXISTS invites(token TEXT PRIMARY KEY, project TEXT NOT NULL, pool TEXT NOT NULL,
    expires INTEGER NOT NULL, node TEXT);
CREATE TABLE IF NOT EXISTS invite_certificate_names(invite TEXT PRIMARY KEY, addresses TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS nodes(id TEXT PRIMARY KEY, token TEXT NOT NULL UNIQUE, project TEXT NOT NULL,
    pool TEXT NOT NULL, name TEXT NOT NULL, seen INTEGER NOT NULL, paused INTEGER NOT NULL, revoked INTEGER NOT NULL DEFAULT 0);
CREATE TABLE IF NOT EXISTS node_versions(node TEXT PRIMARY KEY, version TEXT NOT NULL, seen INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS station_self_enrollments(node TEXT PRIMARY KEY REFERENCES nodes(id),
    name TEXT NOT NULL UNIQUE, address TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS station_name_releases(node TEXT PRIMARY KEY REFERENCES nodes(id),
    name TEXT NOT NULL, released_at INTEGER NOT NULL, allow_ip_only INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS station_certificate_names(name TEXT PRIMARY KEY, node TEXT NOT NULL,
    position INTEGER, reserved_until INTEGER NOT NULL DEFAULT 0);
CREATE TABLE IF NOT EXISTS station_certificates(node TEXT PRIMARY KEY, request TEXT NOT NULL,
    issued INTEGER NOT NULL, response TEXT NOT NULL);
-- The request cache above retains only the newest issuance. Revocation
-- must cover every still-valid leaf, even after renewal or an IP move.
CREATE TABLE IF NOT EXISTS station_leaves(issuer TEXT NOT NULL, serial TEXT NOT NULL,
    node TEXT NOT NULL REFERENCES nodes(id), fingerprint TEXT NOT NULL, dns TEXT NOT NULL,
    expires INTEGER NOT NULL, revoked INTEGER NOT NULL DEFAULT 0, PRIMARY KEY(issuer,serial));
CREATE INDEX IF NOT EXISTS station_leaves_node ON station_leaves(node,expires);
CREATE TABLE IF NOT EXISTS station_crls(issuer TEXT PRIMARY KEY, number INTEGER NOT NULL,
    issued INTEGER NOT NULL, refresh INTEGER NOT NULL, der BLOB);
CREATE TABLE IF NOT EXISTS station_domain_releases(node TEXT PRIMARY KEY REFERENCES nodes(id),
    domain TEXT NOT NULL, next_name TEXT NOT NULL, released_at INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS resources(node TEXT NOT NULL, id TEXT NOT NULL, serial TEXT NOT NULL,
    model TEXT NOT NULL, caps TEXT NOT NULL, available INTEGER NOT NULL, connection TEXT NOT NULL,
    PRIMARY KEY(node,id));
CREATE INDEX IF NOT EXISTS inventory_serial ON resources(serial);
CREATE TABLE IF NOT EXISTS resource_presence(node TEXT NOT NULL, id TEXT NOT NULL, serial TEXT NOT NULL,
    connection TEXT NOT NULL, present INTEGER, first_seen INTEGER NOT NULL, last_seen INTEGER NOT NULL,
    PRIMARY KEY(node,id), FOREIGN KEY(node,id) REFERENCES resources(node,id) ON DELETE CASCADE);
CREATE TABLE IF NOT EXISTS allocations(id TEXT PRIMARY KEY, project TEXT NOT NULL, request_key TEXT NOT NULL,
    spec TEXT NOT NULL, state TEXT NOT NULL, node TEXT, resource TEXT, serial TEXT, connection TEXT,
    created INTEGER NOT NULL, expires INTEGER NOT NULL DEFAULT 0, UNIQUE(project,request_key));
CREATE INDEX IF NOT EXISTS allocated_resource ON allocations(node,resource,state);
CREATE TABLE IF NOT EXISTS commands(id TEXT PRIMARY KEY, allocation TEXT NOT NULL, node TEXT,
    request_key TEXT, kind TEXT NOT NULL, args TEXT NOT NULL, args_hash TEXT NOT NULL, status TEXT NOT NULL, result TEXT NOT NULL,
    created INTEGER NOT NULL, UNIQUE(allocation,request_key));
CREATE INDEX IF NOT EXISTS node_mail ON commands(node,status);
CREATE TABLE IF NOT EXISTS handles(allocation TEXT NOT NULL, kind TEXT NOT NULL, value TEXT NOT NULL,
    PRIMARY KEY(allocation,kind,value));
CREATE TABLE IF NOT EXISTS maintenance_origins(node TEXT PRIMARY KEY, origin TEXT NOT NULL, hostname TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS project_revisions(project TEXT PRIMARY KEY, revision INTEGER NOT NULL);
CREATE TRIGGER IF NOT EXISTS project_allocation_insert AFTER INSERT ON allocations BEGIN
    INSERT INTO project_revisions VALUES(NEW.project,1)
    ON CONFLICT(project) DO UPDATE SET revision=revision+1;
END;
CREATE TRIGGER IF NOT EXISTS project_allocation_update AFTER UPDATE ON allocations
WHEN OLD.state<>NEW.state OR OLD.node IS NOT NEW.node OR OLD.resource IS NOT NEW.resource OR OLD.expires<>NEW.expires BEGIN
    INSERT INTO project_revisions VALUES(NEW.project,1)
    ON CONFLICT(project) DO UPDATE SET revision=revision+1;
END;
CREATE TRIGGER IF NOT EXISTS project_command_insert AFTER INSERT ON commands BEGIN
    INSERT INTO project_revisions SELECT project,1 FROM allocations WHERE id=NEW.allocation
    ON CONFLICT(project) DO UPDATE SET revision=revision+1;
END;
CREATE TRIGGER IF NOT EXISTS project_command_update AFTER UPDATE ON commands
WHEN OLD.status<>NEW.status OR OLD.result<>NEW.result BEGIN
    INSERT INTO project_revisions SELECT project,1 FROM allocations WHERE id=NEW.allocation
    ON CONFLICT(project) DO UPDATE SET revision=revision+1;
END;
