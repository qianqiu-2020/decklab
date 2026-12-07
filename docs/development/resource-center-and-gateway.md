# Resource center and native MCP gateway

The resource center runs on Python 3.10 or newer with the standard library and SQLite. Build it with `python3 tools/build_fleet_center.py decklab-center.pyz`. The application version comes from the checkout that builds the archive.

The dashboard lives in `frontend/src/browser-modules/fleet-dashboard/`. Its entry manages the project and allocation lifecycle, its Preact view renders project state, and its terminal watcher resumes reads from the last confirmed cursor. Packaging and tests build the browser assets automatically. Run `python3 tools/frontend_assets.py` to build them separately. Run `node tools/demo_smoke.js --fleet-only` to exercise project login, allocation, and observation of a terminal opened through Streamable HTTP MCP against a local simulated station. The standalone archive includes the generated JavaScript and a local copy of Preact.

```sh
python3 decklab-center.pyz --db center.sqlite3 serve
```

This starts the center on the loopback interface, port 8900. Use a private database directory. The command-line operations `project-token PROJECT` and `invite PROJECT --pool rack` issue separate credentials for client access and station registration. Remote clients and stations require a trusted HTTPS origin. The Web front end and the Streamable HTTP MCP endpoint use the same project grants as the HTTP API. Station software must implement the outbound registration, inventory, claim and receipt protocol before a real device can be allocated.

Build the native gateway with Go 1.26 or newer and the dependencies pinned in `native/mcp-gateway/go.sum`. The Windows packaging script can also use a cross-built gateway from the same sources and its license inventory. The gateway speaks Streamable HTTP on loopback. Its supervising station must implement the authenticated private catalog and call endpoints and supply the proxy and bridge keys. The standalone source includes a simulated host for protocol tests. To build the Linux gateway and collect the license notices for its linked modules, run the following from the checkout root.

```sh
python3 tools/build_native_gateway.py --platform linux-amd64 --output build/decklab-mcp-gateway
python3 -m unittest discover -s tests -p 'test_fleet_center.py'
python3 -m unittest discover -s tests -p 'test_fleet_frontend.py'
python3 -m unittest discover -s tests -p 'test_native_gateway.py'
(cd native/mcp-gateway && go test -race ./... && go vet ./...)
```

The center tests use simulated outbound nodes. The optional interoperability test uses the MCP Python SDK. The center's deployed process does not import that SDK. The native gateway builder writes a separate license inventory beside the executable. Refer to LICENSE and NOTICE for the application license.

Distributors can use `tools/record_shared_components.py` to bind their build inputs to an immutable component commit. Supply a checkout containing the reviewed commit, the actual distributor build tree, and the paths to the completed artifacts. This records the covered component source and tool digests, version metadata from the build tree, and artifact digests. Product integrations outside the component list need their own provenance.
