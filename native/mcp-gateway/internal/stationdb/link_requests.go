package stationdb

// Channel requests use a principal-scoped digest. The request body, driver
// path, parameters and credentials do not belong in the receipt journal.
const LinkRequestsTable = `CREATE TABLE IF NOT EXISTS link_requests (
	caller TEXT NOT NULL, request_id TEXT NOT NULL, digest TEXT NOT NULL,
	created REAL NOT NULL, updated REAL NOT NULL, state TEXT NOT NULL, receipt TEXT NOT NULL,
	PRIMARY KEY(caller,request_id))`

// Manual wiring follows the physical interface, including protocol aliases.
// A changed administrator definition invalidates a prior binding.
const LinkBindingsTable = `CREATE TABLE IF NOT EXISTS link_bindings (
	resource TEXT PRIMARY KEY NOT NULL, definition TEXT NOT NULL, revision TEXT NOT NULL,
	serial TEXT NOT NULL, display TEXT NOT NULL)`
