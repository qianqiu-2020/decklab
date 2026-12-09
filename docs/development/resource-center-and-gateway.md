# Resource center and native MCP gateway

The resource center uses Go, the MCP Go SDK, and SQLite. `packaging/kubernetes/fleet-center/Dockerfile` installs the compiled server and its browser assets. The version comes from the checkout. To rehearse reopening a database with a previous center, use the image digest captured when it was deployed.

The dashboard lives in `frontend/src/browser-modules/fleet-dashboard/` and builds to `native/fleet-center/ui/`. Its entry manages the project and allocation lifecycle, its Preact view renders project state, and its terminal watcher resumes reads from the last confirmed cursor. Packaging and tests build the browser assets automatically. Run `python3 tools/frontend_assets.py` to build them separately. `node tools/demo_smoke.js --fleet-only` builds a temporary Go center and uses a simulated station to check project login, allocation, observation of a terminal opened through Streamable HTTP MCP, and access revocation.

```sh
docker build -f packaging/kubernetes/fleet-center/Dockerfile -t decklab-center:local .
docker run --rm decklab-center:local --version
(cd native/fleet-center && go test -race ./...)
```

By default `decklab-center --db center.sqlite3 serve` listens on loopback port 8900. Use a private database directory. The command-line operations `project-token PROJECT` and `invite PROJECT --pool rack` issue separate credentials for client access and station registration. Remote clients and stations require a trusted HTTPS origin. The Web front end and the Streamable HTTP MCP endpoint use the same project grants as the HTTP API. Station software implements the outbound registration, inventory, claim and receipt protocol before a real device can be allocated. [Installation](../modules/fleet.md) · [Kubernetes release](../operations/release.md#发布-kubernetes-中心)

Build the native gateway with Go 1.26 or newer and the dependencies pinned in `native/mcp-gateway/go.sum`. The Windows packaging script can also use a cross-built gateway from the same sources and its license inventory. The gateway speaks Streamable HTTP on loopback. Its supervising station must implement the authenticated private catalog and call endpoints and supply the proxy and bridge keys. The standalone source includes a simulated host for protocol tests. To build the Linux gateway and collect the license notices for its linked modules, run the following from the checkout root.

```sh
python3 tools/build_native_gateway.py --platform linux-amd64 --output build/decklab-mcp-gateway
(cd native/fleet-center && go test ./...)
python3 -m unittest discover -s tests -p 'test_release_center.py'
python3 -m unittest discover -s tests -p 'test_fleet_frontend.py'
python3 -m unittest discover -s tests -p 'test_native_gateway.py'
(cd native/mcp-gateway && go test -race ./... && go vet ./...)
```

The center tests use simulated outbound nodes. The optional interoperability test uses the MCP Python SDK. The center's deployed process does not import that SDK. The native gateway builder writes a separate license inventory beside the executable. Refer to LICENSE and NOTICE for the application license.

Distributors can use `tools/record_shared_components.py` to bind their build inputs to an immutable component commit. Supply a checkout containing the reviewed commit, the actual distributor build tree, and the paths to the completed artifacts. This records the covered component source and tool digests, version metadata from the build tree, and artifact digests. Product integrations outside the component list need their own provenance.
