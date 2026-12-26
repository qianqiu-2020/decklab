package mcptasks_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
)

// Set MCP_TASKS_SCHEMA_DIR to ext-tasks/schema/2026-07-28 from the official
// repository to also check SDK wire messages against the published snapshot.
// Normal tests need no network or checkout of external schemas.
func checkOfficialSchemas(t *testing.T, method string, request, response []byte) {
	t.Helper()
	dir := os.Getenv("MCP_TASKS_SCHEMA_DIR")
	if dir == "" {
		return
	}
	var reply struct{ Result object }
	if err := json.Unmarshal(response, &reply); err != nil {
		t.Fatal(err)
	}
	if reply.Result["resultType"] == nil { // Legacy response or JSON-RPC error.
		return
	}
	check := func(file, name string, value any) {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(dir, file))
		if err != nil {
			t.Fatal(err)
		}
		var schema jsonschema.Schema
		if err := json.Unmarshal(data, &schema); err != nil {
			t.Fatal(err)
		}
		schema.Ref = "#/$defs/" + name
		validator, err := schema.Resolve(nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := validator.Validate(value); err != nil {
			t.Fatalf("%s %s: %v", method, name, err)
		}
	}
	switch method {
	case "server/discover":
		check("spec.schema.json", "DiscoverResult", reply.Result)
	case "tools/call":
		if reply.Result["resultType"] == "task" {
			check("schema.json", "CreateTaskResult", reply.Result)
		} else {
			check("spec.schema.json", "CallToolResult", reply.Result)
		}
	case "tasks/get", "tasks/cancel", "tasks/update":
		var req object
		if err := json.Unmarshal(request, &req); err != nil {
			t.Fatal(err)
		}
		prefix := map[string]string{"tasks/get": "GetTask", "tasks/cancel": "CancelTask", "tasks/update": "UpdateTask"}[method]
		check("schema.json", prefix+"Request", req)
		check("schema.json", prefix+"Result", reply.Result)
		if result, ok := reply.Result["result"]; ok {
			check("spec.schema.json", "CallToolResult", result)
		}
	}
}
