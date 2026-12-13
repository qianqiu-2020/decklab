# Resource center and native MCP gateway

The resource center uses Go, the MCP Go SDK, and SQLite. `packaging/kubernetes/fleet-center/Dockerfile` installs the compiled server and its browser assets. The Docker build and package builder both read `tools/release_inputs/version.py`. To rehearse reopening a database with a previous center, use the image digest captured when it was deployed.

The dashboard lives in `frontend/src/browser-modules/fleet-dashboard/` and builds to `native/fleet-center/ui/`. Its entry manages the project and allocation lifecycle, its Preact view renders project state, and its terminal watcher resumes reads from the last confirmed cursor. Packaging and tests build the browser assets automatically. Run `python3 tools/frontend_assets.py` to build them separately.

```sh
docker build -f packaging/kubernetes/fleet-center/Dockerfile -t decklab-center:local .
docker run --rm decklab-center:local --version
(cd native/fleet-center && go test -race ./...)
```

By default `decklab-center --db center.sqlite3 serve` listens on loopback port 8900. Use a private database directory. The command-line operations `project-token PROJECT` and `invite PROJECT --pool rack` issue separate credentials for client access and station registration. Remote clients and stations require a trusted HTTPS origin. The Web front end and the Streamable HTTP MCP endpoint use the same project grants as the HTTP API. Station software implements the outbound registration, inventory, claim and receipt protocol before a real device can be allocated. [Installation](../modules/fleet.md) · [Kubernetes release](../operations/release.md#发布-kubernetes-中心)

The workstation serves Streamable HTTP MCP at `/mcp` through its own authenticated Web listener. The Go collector and Agent run on the same machine. Only the station initiates connections to the center. The ordinary demo cannot enroll. The following integration checks use a test-only Go station with simulated boards and a loopback center.

```sh
python3 tools/test_fleet_station.py
node tools/demo_smoke.js --fleet-only
python3 -m unittest discover -s tests -p 'test_fleet*.py'
python3 -m unittest discover -s tests -p 'test_release_center.py'
go -C native/mcp-gateway test -race -tags decklab_registry_slice -modfile=registry-slice.mod ./internal/stationfleet ./internal/stationweb
```

Use Go 1.26.12 and the module files `native/mcp-gateway/registry-slice.mod` and `registry-slice.sum`. To collect the workstation binary and license inventory, run `python3 tools/build_native_gateway.py --station-registry --platform linux-amd64 --output build/decklab-mcp-gateway`. The optional MCP SDK client test runs on the build host. [Build the complete package](complete-build.md).

Distributors can use `tools/record_shared_components.py` to bind their build inputs to an immutable component commit. Supply a checkout containing the reviewed commit, the actual distributor build tree, and the paths to the completed artifacts. This records the covered component source and tool digests, version metadata from the build tree, and artifact digests. Product integrations outside the component list need their own provenance.
