CREATE TABLE IF NOT EXISTS projects(token TEXT PRIMARY KEY, project TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS invites(token TEXT PRIMARY KEY, project TEXT NOT NULL, pool TEXT NOT NULL,
    expires INTEGER NOT NULL, node TEXT);
CREATE TABLE IF NOT EXISTS nodes(id TEXT PRIMARY KEY, token TEXT NOT NULL UNIQUE, project TEXT NOT NULL,
    pool TEXT NOT NULL, name TEXT NOT NULL, seen INTEGER NOT NULL, paused INTEGER NOT NULL, revoked INTEGER NOT NULL DEFAULT 0);
CREATE TABLE IF NOT EXISTS node_versions(node TEXT PRIMARY KEY, version TEXT NOT NULL, seen INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS station_certificate_names(name TEXT PRIMARY KEY, node TEXT NOT NULL,
    position INTEGER, reserved_until INTEGER NOT NULL DEFAULT 0);
CREATE TABLE IF NOT EXISTS station_certificates(node TEXT PRIMARY KEY, request TEXT NOT NULL,
    issued INTEGER NOT NULL, response TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS resources(node TEXT NOT NULL, id TEXT NOT NULL, serial TEXT NOT NULL,
    model TEXT NOT NULL, caps TEXT NOT NULL, available INTEGER NOT NULL, connection TEXT NOT NULL,
    PRIMARY KEY(node,id));
CREATE INDEX IF NOT EXISTS inventory_serial ON resources(serial);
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
