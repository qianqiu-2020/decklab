# HTTP API reference

An enrolled workstation uses the center endpoint `POST /api/fleet/station-certificate` over native HTTPS.
Authenticate with the workstation bearer token. Send `{}` to read the assigned IP addresses or DNS names.
Send `{"csr": "..."}` with those names in the certificate signing request to receive `chain`, `root`,
`names` and `expires` (Unix seconds). The first assigned name becomes the suggested sharing address.
Discovery can include `self_enrolled_name` and `crl_url`. When enabled,
`GET /api/fleet/station.crl` serves a signed full DER revocation list without authentication
as `application/pkix-crl`. `HEAD` and ETag revalidation are supported. The issuing CA
must support CRL signing and have a subject key identifier.

Use the public control URL, normally `http://127.0.0.1:8898`. Do not expose the
collector directly. Linux uses its private Unix socket; Windows uses the host's
private loopback collector. Both expose the following operations through control.
Use the installed `decklabctl` (`decklabctl.cmd` on Windows) with `--help` for CLI
options. API version and optional features come from `GET /api/capabilities`.

## Workstation sharing and the optional resource center

On a workstation, `GET /api/fleet-node` shows registration and sharing settings
to its administrator. A JSON `POST /api/fleet-node` enrolls the station with
a one-time code or saves a new selection against the observed revision.
Browser requests require the workstation's same origin. An explicit owner
Bearer can also submit a request without an `Origin` over HTTPS or direct
loopback. Cross-site requests are rejected. After saving, `synced_revision`
reports the last revision this Web process sent and the center acknowledged.
With `action: "unenroll"` and the observed `revision`, the station retires its
registration and clears local sharing after the center confirms. Responses
omit registration credentials.

Internal installations with a configured center can submit `{"action":"self-enroll","name":"example-station"}`
to the same workstation endpoint. The workstation uses `POST /api/fleet/self-enroll` over HTTPS with
its new persistent station credential and the local address of the outgoing connection.
The center confirms that address against the connection and its enrollment policy, reserves the
case-insensitive name, and assigns that IP for certificate issuance and renewal. When the center
manages a station DNS zone it also assigns `<name>.<zone>`. Retrying with the same name and
station credential recovers the original registration, also from a new address.

A self-enrolled station submits `{"action":"rename","name":"new-name","revision":…}` with the
observed `revision` to correct its name. The workstation sends `POST /api/fleet/self-rename` with
`{"name": "new-name"}` and its station credential. The center returns `{"name": "new-name"}`
after checking that the name and its DNS name are free, renames the managed DNS name, and the
workstation then requests a certificate for it. A taken name returns HTTP 409.

A self-enrolled workstation that has withdrawn its managed certificate can send
`X-DeckLab-Release-Domain: 1` over HTTPS with its authenticated center rename or
unenroll request. This is a withdrawal declaration, never an access grant.
The center checks the old node, the managed name and pending work. It commits
the signed revocation and releases the managed name together. Only a positive
`domain_released` receipt confirms early reuse. Missing support preserves the
certificate hold. Operator-managed aliases and unrelated assignments stay
reserved. Reconcile a lost rename response with the original registration's
`station-certificate` discovery response before making any new change.

The center's `GET /api/fleet/stations` lists live stations for a project credential. Each entry
holds the station's name, connection state, assigned DNS names and IP addresses, and
`certificate_expires`, which is `0` while no certificate covers all of its assigned names. `answered` marks the
names that the center's own DNS zone resolves. A center started with `--public-stations` serves
this list without credentials, limited to the stations and names in that zone.

The separate center accepts `POST /api/fleet/enroll`, `POST /api/fleet/sync` and
`POST /api/fleet/unenroll` from stations. To retire, send `{"node_id": "…"}` with
that node's station credential. An unsettled allocation returns HTTP 409. On
success the center returns `{"node_id": "…", "retired": true}`. The same node
credential can repeat the retirement request after a lost reply to recover that
confirmation. Projects use the center's `/mcp` or `/api/fleet/resources` and
`/api/fleet/allocations`. [Center deployment and usage](../modules/fleet.md)

`GET /api/fleet/work` lets an authenticated station wait for queued operations. Project clients can
use `GET /api/fleet/events` with an optional `after` cursor to wait for a change to allocations or receipts.

The Go center's optional board-maintenance service exposes `GET /api/fleet/maintenance-key`
to enrolled stations for ticket verification. `POST /api/fleet/maintenance-tickets` issues
a one-time ticket to a project for a single board that the station has opted in. Include
`allocation_id` to bind the ticket to a matching, active center allocation. Redeem
it on the assigned workstation over HTTPS at `POST /fleet-maintenance` with `ticket`
and `purpose` (`web` or `mcp`). [Board maintenance](../modules/fleet.md#从中心维护单块板卡)

The workstation calls `GET /api/fleet/maintenance-allocations/<allocation>` with its own
station credential before admitting a direct write. An inactive, expired or mismatched lease
returns HTTP 409. Renew and release remain center operations.

## ADB discovery rounds

Collectors with `hardware.adb_discovery_scan` support shared discovery.
On `GET /api/hardware`, supply the authorized board's `key`, `serial` and
`connection_id` with `adb_discovery=start` to enumerate ADB once. Use the
returned `adb_scan` with `adb_binding=1` for each board in the round, passing
that board's own credentials and identity. A scan that has expired returns
HTTP 409. Omit `adb_scan` for a fresh binding check before execution.

## Capability and compatibility contract

`GET /api/capabilities` is a read-only protocol manifest. It does not resolve a
board, open a port, test an executor or grant permission to operate a device.
`features.* = true` means the interface exists; the current credential, board
configuration and connection still determine availability. Query
`/api/hardware`, `/api/desktop/sessions` or `/api/flash-capabilities` for the
actual target. NOR backup and storage inventory additionally require the
corresponding `nor_workspace_supported` / `storage_inventory_supported` flags.

When `storage_inventory_supported` is true, request a disk read by sending
a POST to `/api/task-start` with the verified
`target_id`, `target_generation`, `serial`, `binding_revision`, a unique
`request_id`, `kind: "nor-backup"`, `read_system: true` and `inventory_only: true`.
No image or NOR backup is needed. BootROM may load temporary U-Boot into RAM.
Poll the original task and use `result.target_generation` for the next query.
On K1, check `storage_inventory_scope` in capabilities and `inventory_scope` in
`result.storage_inventory`. The bundled maintenance loader supports `physical`.
Each entry in `storages` carries its `id`, `media_type`, byte size and available
GPT partitions with byte offsets and sizes. A disk without a readable GPT has
`state: "layout-unavailable"` and an empty partition list. Only USB disks already
enumerated by the loader are included. When `k1_disk_write` is true, use an ID whose capacity comes from an exact
block count (`capacity_source: "block-count"`, `capacity_verified: true`).
Approximate MMC sizes from older loaders (`mmc-info`) are for display only. Slots where card initialization failed appear separately in
`unresponsive_slots`. The list is read-only and `default_storage` is empty.
With scope `active`, only the current Fastboot disk's visible GPT is available.
Its size is GPT-derived and the medium is unconfirmed. A disk list alone
cannot identify the active write target.
Request `include_versions: true` only when `storage_inventory_versions_supported` is true.
The `reading-system-metadata` phase reports actual bytes in `done` with an
unknown `total` (zero). Earlier collectors may report the 32 MiB budget as
`total`. Use `storage_inventory.metadata_bytes_read` for the amount sampled.
An empty FAT root can report `content.filesystem.empty=true`. A kernel path
in `content.boot.kernel_files` identifies a file only. For kernel banners in
storage or image metadata, `content.kernels[].release` retains the kernel
release used for module matching. Optional `build` includes the leading
`#`, and `build_info` carries any flags and timestamp that follow it.
A kernel version label includes the build when available, for example
`Linux 6.18.9-generic #5.4.3.2`. The running kernel must be checked after boot.

Linux collectors that support a durable USB serial reconnect expose
`features.serial_reconnect_task`. Submit `request_id` to `/api/rescue` and
use the original ID with `/api/task` to resolve an uncertain response.
Check `features.usb_only_download` before submitting a USB-only controlled
download. The Web entry is hidden when this field is absent.

The response retains `api_version: 1` and adds
`contract: {name: "decklab-execution", revision: 1, compatibility: ...}`.
Clients must support the advertised API major and required contract revision,
then inspect the specific capability they need. Ignore unknown response fields;
treat absent capabilities as unsupported and unknown physical outcomes as
unknown. Additive fields can appear without an API major change; a breaking
change requires a new `api_version`. The software `version` is separate from
these interface versions.

`scope` describes one collector as the executor. Serial/USB use its host;
configured SSH, desktop and BMC endpoints can be remote. Independent remote
executor nodes are not advertised. The manifest explicitly reports
`cross_platform_exclusive: false`, `fleet_scheduling: false` and
`high_availability: false`. Local admission and input ownership do not reserve
hardware against BMC, Studio or another service that can bypass this collector.
`execution_lease.supported` separately advertises the optional board lease
interface; clients must check it before using lease operations.

`tasks.kinds` lists accepted `/api/task-start` submission kinds.
`tasks.produced_kinds` also includes tasks produced by other endpoints:
`desktop-input`, `image-download`, `command-session` and internal `flash-inspect` records.
`nor-backup` is a submission kind whose durable task kind is `flash`; use its
flash details to distinguish the NOR workspace. `tasks.submission` maps the
submission endpoints. MCP has dedicated tools for some operations rather than
accepting every HTTP kind through `start_task`; `get_capabilities` returns this
same HTTP manifest without selecting a device.

`tasks.request_dedup` declares which kinds accept a `request_id`, which require
one, and the persistent scope `actor + request_id`. For the same normalized
input, the same ID returns the original task; changed input returns HTTP 409.
Authorization and target visibility still apply. After a lost response, query
`GET /api/task?request_id=...` under the same actor instead of creating another
operation. Requests without an ID retain legacy submission semantics. Continuous
terminal input is not replayed or deduplicated as a task. MCP `start_task` accepts
an optional `request_id`; `get_task` accepts either `task_id` or `request_id`.

Task lifecycle `state` and physical `outcome` are independent. The advertised
outcomes are `not-issued`, `issued`, `acknowledged`, `observed`, `verified` and
`unknown`. A provider acknowledgement does not prove a successful boot, and a
completed task does not imply content verification. Inspect the operation's
result, flash write/verify/boot details and evidence before acceptance. Restart
interrupts unfinished tasks without replaying commands. Cancellation requests
cooperative stopping; neither the request nor a cancelled lifecycle is proof of
rollback or of an external operation having stopped.

## Owner configuration API

The Web service and collector share one workstation configuration. Omit
`target` on HTTP requests. A `target` query parameter or top-level request
field returns HTTP 400. The owner-only
MCP tools `get_station_settings`, `export_station_settings`,
`preview_station_settings`, `save_station_settings` and
`activate_station_settings` take no `target` argument. Use the revision
returned by this workstation.

`GET /api/settings` returns `configuration` (version 1, unprefixed host keys in
`environment`, optional `profiles`, `hardware`, `flash`, `desktop`, `agent_tokens` objects
in `documents`), `revision`, `active_revision`, field metadata, restart
availability and activation state. Secrets are hidden. Only the primary
credential can access it; Agent tokens and webpage-share credentials cannot.
An open-access installation retains its existing open-owner semantics.
Responses use `Cache-Control: no-store`.

The optional top-level flag `hardware_external: true` indicates that
`configuration.documents.hardware` was loaded from the external hardware
file. To keep using that file, omit `hardware` from the documents you save.
Saving a hardware document, including an empty object, stores it inline
and takes precedence over the file on subsequent loads. The external file
remains unchanged. The flag is read-only and is omitted for inline hardware.

The `activation` receipt keeps the most recent apply attempt across process
restart. It reports the target revision, restart scope, current phase, and
timestamped steps. An interrupted or unknown attempt has no confirmed result.
The receipt contains no configuration values.

`POST /api/settings` requires `application/json`, UTF-8, `Content-Length`, and a
body of at most 2 MiB. Supported actions:

- `preview` / `save`: `{action, revision, configuration}`. Existing loaders
  validate the complete result. Imports are patches; omitted keys retain existing
  values and `{"$redacted":true}` preserves a same-field secret. Both return
  changed field names; only save persists. Stale revisions return 409. Saving
  applies live fields immediately. Other changes require activation.
- `export`: `{action:"export", include_secrets:false}`. Explicit `true` includes
  private host configuration values for an owner-requested backup. Registry
  identity/history and verified per-device SSH credentials are not included.
- `activate`: `{action:"activate", revision}`. Returns 202 after admission,
  409/423 for stale/busy settings. GET reports `activation` status. Control-only
  changes preserve the collector. Other changes refuse active tasks, recovery
  holds, transactions and input reservations before restarting the collector.
  Successful activation may change the address/password and disconnect HTTP.
- An all-device maintainer grant can read a filtered `titanx-status`, add a
  board with `titanx-add-board`, or pause and resume a board with
  `titanx-maintain` on an already configured station. These requests cannot
  change the endpoint, credentials or workstation registration. Other settings
  actions remain restricted to the owner.
- `titanx-status` reads the standalone station, configured and applied board
  assignments, the next slot, and platform registration. Before setup it
  offers `personal_supported` and optional site and broker defaults. Owner
  board rows may include a current `usb_path` and `usb_kind` (`adb` or
  `serial`) as local sorting hints. These fields do not identify boards.
- The owner sends `titanx-initialize` with `configuration.mode="personal"`,
  `api_url`, `broker`, `mcp_token`, `agent_key` and a `slots` object mapping
  distinct slot numbers (1–65535) to unique confirmed board serials. Plain MQTT requires
  `allow_plain_mqtt:true`. No automatic station or account switch is supported.
  Credentials are independent. One all-device maintainer grant is issued
  locally for the worker. A successful save still requires a status readback
  to check applied slots, reported slots and matching board serials.
  Before setup, optional `personal_node_id` previews the stable PC identity
  for the suggested site. Reuse the existing node token for a bound PC.
- Personal status separates `worker_state` from TitanX board availability.
  `local_board_states` maps enabled serials with local evidence to
  `adb_verified`, `adb_unverified` or `disconnected`. The aggregate
  `platform_state` is `online` when at least one slot is online, `offline`
  when all enabled boards are explicitly offline, `paused` when all slots
  are paused, or `unconfirmed` when matching data is insufficient.
  A failed lookup sets `platform_error`. Missing boards do not establish
  whether the MQTT connection is live.
- For a personal profile, `titanx-add-board` uses `revision`, `node_id`,
  `serial` and the reported `next_slot` as `slot`. When the owner receives
  `custom_slot_supported:true`, the owner can add `custom_slot:true` to
  select another free slot (1–65535). Paused and applied slots stay reserved.
  The station checks reported bindings for the same node before initial setup
  or custom slot selection. Delegated and older clients keep using `next_slot`.
  Maintenance supports pause, resume, individual
  credential rotation via `connection` and `operation:"disconnect"`.
  Disconnect revokes the worker grant and removes the local personal
  profile. Platform tokens and task history remain intact. Earlier station
  profiles and catalogue environment variables are no longer consulted.
  Installation requires local Web access. State and changes never echo stored credentials.

`GET /api/settings-health` and `POST /api/settings-activate` are private
collector coordination routes. Public control returns 404 for them. They check
revisions and stop the existing collector before that same process re-executes.

`GET /api/device-preferences` is owner-only and returns `configuration`,
`revision` and current connection proofs. Its version-1 configuration contains
`boards: {serial: {label}}` and `ports: {attachment: {label, probe}}`; it never
contains SSH passwords, identity/archive data or grants. `probe` uses the
existing `{mode, command}` schema.

`GET /api/port-aliases` returns `{ports, revision, guarded:true}` to the owner.
`ports` maps the `by_path` strings in `/api/devices` to physical port aliases.
Only the owner can read or write this map. New pages require `guarded:true`
before enabling either form of `POST /api/port-aliases`.

* Send `{port, alias, revision, connection_id}` to edit one port. Use the
  observed connection ID, or an empty string for an empty port. A nonempty
  alias has 1–32 characters, excludes control characters and must be unique
  ignoring case. An empty alias removes the mapping.
* Send `{action:"number", ports, connection_ids, remove_ports, revision}` to
  assign `"0"` through `"N-1"` in display order. Supply one connection ID for
  each live, addressable port in the same order. Include only confirmed,
  unoccupied historical ports in `remove_ports`, or pass an empty array.

The collector rechecks the revision, attachments and removals before replacing
`port-aliases.json` atomically. It returns the updated map and revision with
`guarded:true`. A malformed list returns 400. A stale revision or attachment,
an alias collision or a full map returns 409. Refresh and confirm the new list
before retrying. An unavailable registry blocks writes with 503. Older clients
can still send `{port, alias}` or `{action:"number", ports}` without revision
checks. Legacy numbering cannot request removals. Editing an alias never
changes a board identity.

`GET /api/port-history` returns read-only interface intervals recorded at
identity binding. Query exactly one of `port` (the serial attachment path from
`/api/devices`), `serial`, or `alias`; `alias` is resolved case-insensitively
against the current `port-aliases.json`, and an unknown alias returns
`{"intervals":[]}`. `limit` defaults to 200 and accepts 1–500. The reply is
`{"intervals":[{port, alias, serial, connection_id, from, to, source}]}` ordered
by `from` descending; `source` is `bind`, `slot-control`, `uart-identify`,
`promote`, `batch-identify`, or `usb-link`. `to: null` means no other board has been
identified on that port and this board has not been identified on another port
since; it does not mean the board is attached now. Primary Web access may query
by port, serial or alias. A device or connection grant may query only `serial`
equal to its own board; a port or alias query, another serial, an all-board
grant, a share link, or a named collaborator returns 403 with the same message
(`接口历史查询未授权`), which does not distinguish a missing serial or port from
a forbidden one. The collector answers this route only when the Web service
forwards `X-DeckLab-Owner`: `1` for primary access, `0` for a grant. A request
without the header gets the same 403. History starts when the station first records an
interval and is not recorded while an older DeckLab build runs after a rollback;
the additive table stays in the registry and recording resumes after upgrading
again.

`POST /api/device-preferences` requires JSON of at most 1 MiB and
`{action:"preview"|"save", revision, configuration}`. Patches preserve omitted
entries; a port's explicit `label:null` or `probe:null` removes that override.
Unknown board serials, duplicate final board labels and invalid probes are
rejected. Changed configuration or connection proofs return 409; affected input
reservations/operations or maintenance holds block writes. Preview is read-only;
save applies immediately in the existing registry, with audit, without running
commands, binding identities or migrating logs. Host and device sections are
saved independently and have independent revisions. Control denies Agent and
web-share credentials before proxying this API.

### Case plans and execution history

`POST /api/case-plans` accepts one recognized attachment (`key`, `serial`,
`connection_id`), `action` and a [plan definition](../modules/case-plans.md).
If the installed catalogue has a release index, `action:"template"` and
`template:{"id":"debian-release","chip":"K1","suite":"release"}` read a draft
and its coverage for one board. Do not supply a plan, review, request ID or
flash approval when generating a draft. The response contains `plan`,
`coverage.selected`, `coverage.excluded` and the original attachment.
Both `daily` and `version` use the running system by default. Neither
suite authorizes a write. For an explicit check against a previous flash,
when the catalogue advertises `debian_release_image=true`, send
`template.auto_image=true` to link the latest confirmed system write for
the selected serial. `coverage.image` contains the receipt ID (`task_id`),
archive name and SHA-256, plus any known version, kernel and target disk.
A null image limits the gate to Debian ID. Preserve `image_task_id` on
the returned check and any matching shell steps. Review and admission
reject stale bindings. Execution checks the available versions and the
mounted root's bus type, not the loader's disk index. `coverage.verify_case`
indicates whether the original successful plan's saved verifier is included.
For automation with an explicit image, `verify_case` pins a saved board
script by ID and revision. Omit `auto_image` when using this option.
The template never installs test tools, selects a disk or starts a task.

To test a specific image on a station with `debian_release_after_flash=true`,
prepend one full `flash` step to an unbound draft. Use the chosen prepared
artifact, optional separate firmware, explicit physical disk and verification
policy. Increment every one-based step in `team_batches` by one. Set
`after_flash:true` on the original first `check` only. It must immediately
follow the write, require `systems:["debian"]` and `channels:["adb"]`, and
omit `image_task_id`. Verify the marker and chip in the preview. A write
requires separate approval with `confirm_flash:true`. The check matches
the actual flash child, artifact digests and selected disk, then checks
the root bus and available version fields. A bus match cannot distinguish
disks of the same type. After an OTA use an ordinary current-system check
and explicit assertions for the upgraded version and retained data.

`GET /api/visual-case-catalog?template=debian-release` lists the check IDs,
titles and modes for the editor. For maintainers, `debian_release_layers=true`
adds `release_selection.layers` with ordered `checks`, `group_id` and station
suites where applicable. `release_selection.rounds` lists the per-board daily
lab counts (`RBT-01` software reboots and `PWR-02` consecutive deep suspend
and timer wake cycles) and the station's `aging` default. These daily counts
are informational. They never schedule a station task.

With `debian_release_full=true`, read `release_selection.full` and use
`suite:"daily"` to generate one plan with 46 checks in six ordered batches.
For `suite:"version"` the inventory must also include aging. The plan adds
the K3 supplement on K3, USB login and desktop checks including Pinyin,
web video if configured and two 500-round aging checks. Verify the ordered
`coverage.groups`, chip, personal device and prerequisites before preview.
Neither suite accepts `layer`, `checks`, `rounds` or `desktop_transport`.
First-user setup, camera sampling, post-upgrade checks and lab jobs remain
separate. The plan limit is 96 steps within 24 KiB. A plan with mixed cases
is limited to 32 steps after expansion.

For `suite:"board"` provide exactly one `layer`
(`kernel`, `io`, `system`, `media`, `desktop`) and optionally an ordered subset
of its check IDs. `suite:"system"` selects the separate K3 supplement.
`suite:"daily-batch"` returns one ordered eight-step `team_batches` group.
All three use one round per check. The draft specifies `coverage.group_id`
and, for board layers, `coverage.layer`. Check actual prerequisites and the
signed preview before starting. Use the [template reference](../modules/mcp.md#生成-debian-自测草稿)
for phase selection.

The `Debian` project supports multiple chips. Check the approved board model
against the project's current list. For graphical cases compare `project`,
`chip` and the personal `device_code` in preview, parent and child receipts.
Only a K1 graphical case using the legacy K3 project carries `release_check`.

When the catalogue reports `debian_release_k1_setup=true`, a K1 MUSE-Pi-Pro
may use approved Debian setup cases or a legacy K3 setup group. Request
`chip:"K1"`, `suite:"setup"` and `desktop_transport:"usb"`. Select
`checks:["GUI-01"]` to observe the first screen or explicitly select
`checks:["GUI-01","GUI-02","GUI-03","GUI-17"]` to include interaction.
Check the personal mapping, desktop access, case definitions and the Debian
ADB check. Check the
actual USB boot ID, environment, cleanup and lease release on the original
child runs. An older worker cannot execute this cross-project selection.

The catalogue reports `debian_release_k1_login`, `debian_release_k1_desktop`
and `debian_release_k1_pinyin` independently. Only explicit true permits
checking that group on the same K1 board. Each
group needs a separate plan, one dedicated account, Debian GNOME, no
existing graphical user session and verified USB. Use the
[exact group order](../modules/mcp.md#生成-debian-自测草稿) in `checks`
for `login` or `desktop`. Pinyin uses the `check` template without
`checks` or `desktop_transport`. Append one USB `team-login-desktop`
visual step for the reviewed ten-step `TX-4990` definition. Repeat any
candidate verification unchanged after it. Preview the final draft and
check each handoff and original step before starting. Inspect the original
child run IDs, actual sessions and separate cleanup and release receipts.

On either chip, selecting the reviewed Pinyin case requires
`pinyin_input_supported=true` from `GET /api/visual-case-catalog`.
This flag is independent of K1 group eligibility. Historical `TX-4931`
receipts retain their original identifiers and digests. Read the original run with `GET /api/visual-case-run`.
Check `pinyin_input_confirmed=true` on the run and each of the ten passing
business results in order, from `TX-4990-1` through `TX-4990-10`.
Verify sign-in separately. The same confirmation is present in the
corresponding replay result. For K1 login, desktop and
Pinyin, and K3 Pinyin, match the child run's `released_lease.serial`
with the original board. Compare its `id` and `generation` with `lease`
and require `lease_released=true`. Keep older receipts unchanged.

Use `action:"preview"` to check the referenced versions without dispatching.
Inspect `steps` and `writes_disk`. For `action:"start"` repeat the unchanged
attachment and plan with its `review` and a unique `request_id`. Full image
writes also require `confirm_flash:true`. The owner and maintainers of the
selected board may submit. Each child uses its original authorization and
admission checks. Port mode and external lease proofs are not supported.

A `mixed` step pins a local mixed case by `case_id` and `case_revision`.
Review the flattened steps, including `mixed_id`, `mixed_revision` and
`mixed_step`. The original plan remains the request identity. If a referenced
version changes, preview it again before starting a new request.

To group adjacent personal board scripts, set `plan.team_batches` to ordered,
non-overlapping arrays of consecutive one-based step numbers, for example
`[[2,3,4]]`. Omit the field for the original dispatch rules. Each group has
2–16 distinct cases and at most 100 rounds in total. Pin the original codes,
IDs, board script digests, explicit project and round counts. Check the
`plan_team_batch` capability in the personal authoring devices view. The
optional eight-script Debian group also requires `debian_release_batch`.
Verify the echoed `team_batches`, each step's `team_batch` and `batch_index`
and the same `device_code` before using the review. One group creates one
platform plan. A later member may run after a failure within that plan.
The parent retains a separate report entry for each member.

A single-board [temporary upload](../modules/case-plans.md#离线测试工具的准备与清理)
uses one reviewed ADB preparation, a one-round personal board script with
`temporary_upload`, then one reviewed ADB cleanup. Preview can precede the
upload. Start checks the caller's verified, non-overwriting upload against
the device, connection, boot, path, size and digest. A second parent cannot
reuse it. Once preparation succeeds, a confirmed stop can permit cleanup
even on failure or cancellation. Unknown outcomes never permit a retry.
Read `temporary_role`, `upload_task_id`, `temporary_stopped` and each
`lease_released` from the full report. A successful cleanup counts toward
`progress.done` and does not change the original test result.

An optional `case_code` on a TitanX step or a team visual step resolves
the original definition after a restart. Its ID must match `case_id`.
Flash steps may set the boolean `skip_ec` to exclude embedded controller
updates. Omitting it or setting it to false keeps the package and board
policy. Check `steps[].skip_ec` during review. An independent
`firmware_artifact_id` supplies the NOR layout. Do not pass a second table.
A second copy of the OS archive or a companion with an active system
partition table fails review. Full flash previews accept `firmware_table`
for embedded NOR instead of a second artifact. `target_storage` applies only
to the system component.
Changing the scope requires a new review.

A 202 response contains `task_id`, `request_id` and `replayed`. Query the
original `GET /api/task` after a lost response. The `case-plan` task stores
`result.case_plan` and ordered `result.report` entries with original task or
visual run IDs. `progress.degraded` flags a transport retry or route change.

Before a step's first dispatch intent, only an explicitly degraded directory
with the same authorized, online board and connection permits up to two extra
reads. The check has a five-second budget. `progress` and the matching
`result.report` entry may include `directory_retries` and `dispatch_check`
(`directory-retrying`, `directory-recovered`, `directory-unavailable`,
`identity-changed`, `authorization-changed` or `cancelled`). These reads never
resubmit a command. A step can include a check result without a child ID.

`POST /api/task-cancel` stops further tests and leaves an accepted action
to finish. The reviewed temporary file cleanup above may still run once.
Reopening the page does not replay any step.
`POST /api/case-plan-journal` is private to Web and the collector. It only
records admissions and checkpoints and cannot be invoked by Web clients.

`GET /api/tasks?category=cases` returns the existing case receipts and local
plan summaries. `GET /api/team-test-cases?view=plans` lists TitanX assignments
for this station, including plans created outside DeckLab. Use `key` and
`serial` to narrow the scope to one board, `page` to paginate, `status=running`
to select running plans, or `plan_id` alone to look up an assigned plan.
The server checks platform mapping and board access on each page.

### Case definitions and runs

`GET /api/board-test-cases` lists the built-in and saved board, PC and mixed cases with
their current revisions. For owners and all-device maintainers, each built-in case includes ordered
`step_pairs` of `{command, expected}` describing actions and checks. Legacy
`steps` text is derived from the same pairs. `POST /api/board-test-cases`
accepts `{target:"mixed",name,steps}` for an ordered local script and AI case.
Pin at least one saved script and one local visual step. Nested compositions,
team execution, flash steps and inline commands are rejected. Use the returned
ID and revision with `/api/case-plans`. To create a Shell case,
send `{name, commands, timeout}`. A command entry is
`{command, expected}` with optional literal UART text. Cases can have up to
16 commands, with at most 256 UTF-8 bytes of expected text each. Original
clients can still send a single `script` instead of `commands`. The default target
is `board`. For `target:"pc"`, use a complete script marked `# @case.target pc`
in the first 20 lines. Run it with a `pc` step in `/api/case-plans`, referencing
the saved ID and revision. The local host interpreter checks every command
before dispatch and permits only the [documented subset](../modules/case-plans.md#先在本机调试).
A host script cannot run as a board or serial-port case. The target cannot
change when editing. A full script may include a `prerequisite` (500 characters)
and up to 16 descriptive `step_pairs` of `{command, expected}` (8 KiB combined).
These pairs describe the case for review. Only the script executes.
Use the original `id` and `revision` to edit a case. Script input is limited
to 8 KiB, with a per-round timeout of 1–180 seconds. A stale revision returns 409. Saving or deleting requires
owner access or an all-device maintainer grant.
Single-board maintainers can list case metadata and test connection availability
with the authorized device `key` and current `connection_id`.
To remove a saved Shell case, POST `{action:"delete", id, revision}` to the same
route. The response gives the removed ID and revision under `deleted`. A missing
case or changed revision returns 409. Built-in cases and past task records are preserved.
Start a saved board case through `/api/task-start` using `kind:"board-test"`, the
case ID in `case`, and its revision in `case_revision`. The Go workstation
accepts single-board and all-device maintainer credentials for the current board attachment.
Use `GET /api/board-test-cases?view=round` with `key`, `serial`, `task_id` and
`round` to read a local run's original round summary, including rounds outside
the recent task list. `serial_artifact`, when present, gives the original
download artifact ID, byte offset, size of this round's segment and whole-file
SHA-256. The report and serial artifact must belong to the same task and board.
Maintainers use the credential that started the task.

`POST /api/desktop/login-stage` lets the controller of an active Debian setup viewer check whether the greeter has finished. Send the session and active `connection_id`. Use the original Web client ID or single-board maintenance credential. It returns only the login stage.

`GET /api/team-test-cases` lets the owner and authorized maintainers browse
the signed-in account's catalogue. Use `view=cases` for a paginated list and
`view=detail&id=…&case_code=…` for a definition. A matching case code avoids
relying on a previous list query. Include the board and its current connection
to verify eligibility and the actual execution target.

For `view=cases`, the first request can omit `project`. On platforms that
support project filtering, the response includes the selected `project` code
and the enabled `projects` as pairs of `code` and `name`. The default is the
recognized board chip when it matches an enabled code, otherwise the first
code in lexical order. Pass that code with `page` and `name` to keep the
filter while paging. A search includes general cases. To change projects,
start at page 1 with the new code. If a project becomes unavailable, reload
without a filter. Legacy responses omit both fields. The filter has no effect
on plan ownership or execution eligibility.

An unconfigured collector returns `{"configured":false}`. To run one eligible
automated case, send `kind:"board-test"`, `source:"titanx"`, its numeric `case`
and `rounds` through the task API for the mapped board. Personal script plans
accept 1–1000 rounds. Visual plans accept 1–100. The seven-day timeout
covers the whole plan. Individual command timeouts still apply.

For plans over 100 rounds the final result includes `total_rounds`, the number
of confirmed passes in `completed_rounds`, the last 20 entries in `recent_rounds`
and the first non-passing round in `first_issue` if present. Read the original
board's receipts with `GET /api/team-test-cases`, using `view=round`, `key`,
`serial`, `task_id` and a one-based `round`.

For a grouped `team-plan`, include the positive `task_case_id` from the
selected member of `result.cases` on every page and detail request.
Use the same local child `task_id` throughout the group. Do not substitute
a case library ID or the remote plan ID. Omit `task_case_id` for single cases.

- Add `page_size` (1–100) for saved summaries in ascending order. Use
  `next_round` as the next starting round until the field is absent.
- Omit `page_size` for a single round and its evidence. For personal scripts,
  pass `next_log_cursor` back as `log_cursor` on the same task and round for
  another page of up to 100 log entries. Keep cursors as decimal strings.
  Continue using the command receipts from the first response.

See [team workstation configuration](../modules/platform-integration.md#团队用例与测试工位).

With a personal TitanX connection, the owner can author team cases without
selecting a board. Use `GET /api/team-test-cases?view=authoring&action=…`.

| Read action | Parameters | Result |
| --- | --- | --- |
| `options`, `reviewers`, `guide` | None | Current taxonomy and projects, eligible reviewers, or Shell guide and commit |
| `case`, `script` | `case_code` | Definition, optional draft, revision and self-review eligibility, or main-branch script |
| `devices` | Optional `source`, `query` and `page` | Verification targets. Omit `source` for `room` or use `personal` for the current workstation's boards |
| `verification` | `case_code`, optional `verify_id` | Exact run when an ID is provided, otherwise the latest run for this case |
| `receipt` | `request_id` | Original submission outcome on this station |

Use `POST /api/team-test-cases` with JSON `action` set to `create`, `update`,
`submit_review`, `self_review` or `submit_script`. The other fields match the corresponding
[MCP tools](../modules/mcp.md#创建和发布-titanx-团队用例). Use a fresh
32-character lowercase hex `request_id` for each distinct submission.

For `update`, supply the original `case_code`, the latest `revision` and at
least one of `name`, `prerequisite` or the full set of `steps`. Check the
definition again after submission. An active draft, a review in progress or
a stale revision prevents the edit. The upstream API has no atomic
compare-and-set operation across clients.

`submit_review` notifies reviewers. For `self_review`, first read `action=case`
and check `self_review.available`. Only the connected TitanX account with
review permission and ownership of both the case and any draft can proceed.
Confirm the displayed draft or current definition. Submit `case_code`, the
original `revision`, `decision` (`pass` or `reject`) and optional `comment`
(up to 256 UTF-16 code units, required for rejection). A case in formal
review requires its assigned reviewers. A changed revision requires a fresh
read and confirmation.

An accepted self-review receipt includes `review_id`, `review_url`,
`reviewed_draft`, `decision`, `review_status` and the submitted `revision`.
Approval (2) applies the draft. Rejection (3) keeps it. Both have
`state=accepted` when recorded. Read the case again to check its current
state. Self-review does not validate or merge a script.

A script submission can reboot
the selected device and may merge into GitLab automatically. For a personal
board, copy `devices[].code` to `device_code` and `board_sn` from that same available row.
A PC script also requires `pc_shell=true`. Omit `board_sn` for a room device.
Automatic selection uses only room devices.
Use LF and at most 60 KiB of UTF-8 Shell source. For a lost reply or
`pending` or `unknown` state, read the original receipt before taking
further action. Check `verification_error`, `output` and `merge_error`
separately. Only `merge_status=merged` confirms a merge.

For a personal test plan, send the selected `case.projects[].code` as
`project` on task start. When available, `case.project` identifies the
default for this case or board. Older servers omit the project fields.

In [personal mode](../modules/titanx-workbench.md#接入个人设备) this API uses
the station's MCP credential. If the code is unknown, query `view=cases`
before `view=detail` to resolve the case ID to its platform code. Personal mode supports
board Shell cases, effective PC Shell cases and reviewed `ai_visual` cases.
For multiple boards, preflight each connection, then submit a separate request
ID per board. The per-board details include `case.device_code` and
`case.device_state`. The collector rechecks the connected device and task.

The optional boolean `effective` on list entries refers to the published
version. For PC Shell details, the collector checks the enabled project
from `caseLabels` and matches both the numeric ID and the entire case code
against a fresh catalogue search. The latest review can concern a draft.
An effective main version can therefore run with `review_status` 0, 1, 2
or 3. Only 2 sets `reviewed=true`. Explicit `effective=false` blocks execution.
Older servers without the flag still require status 2. A failed or ambiguous
lookup blocks execution. The collector ignores draft contents and never
accepts a client-supplied effectiveness flag. PC plan previews include the
flag when available. Release templates retain their own review checks.

For a personal PC Shell case, the owner must check `case.pc_shell_access`
is `allowed`, confirm the full script and supply `case.script_sha256` as
`script_sha256` on task start. The script runs directly on the host with
the worker's privileges. If the personal device list omits `capabilities`,
the collector can confirm PC Shell support from a current local Edge report.
An explicit empty or incompatible list, or `present=false`, still blocks PC
execution.

For personal Shell verification the collector checks the selected account,
board serial, slot, online state and availability again before submission.
When the service omits `scriptVerificationSupported`, the collector checks
whether the MCP `submitCaseScript` tool names `listPersonalDevices` as a
source for `deviceCode`. It reads `tools/list` without submitting a script.
If `present` is omitted, the collector requires a live local board with
the selected serial. Explicit negative values take precedence. A failed
check stops submission without selecting another device.

The provisioned personal Edge posts `POST /api/team-pc-worker` over loopback
with `node_id`, `capability="pc-shell-compat-v1"` and a `devices` array.
Each row contains `key`, `serial`, `connection_id` and `device_code` for one
connected board. A valid report replaces the whole set and returns
`{"ok":true}`. An empty array clears it. Reports expire after 75 seconds
and are never persisted. Only the current local worker grant may report.
A report grants no permission to run a case.

The local Edge uses `POST /api/team-pc-script`
over loopback to redeem the approved version once for each round.
The collector checks the worker's own grant, connection, execution lease,
job, case, round and digest. Neither internal endpoint has an MCP tool.

For completed personal script runs, `view=round` reports the recorded
`script_sha256` and execution `target` (`pc` or `board`) when available.
Older receipts may omit `target`. The board command channel alone does
not identify where the script ran. The response can include `plan_url`
when the workstation still points at the original personal platform.

For visual cases,
include the board identity and connection in the detail query, verify
`case.desktop_access` is `allowed` and `case.runnable` is true, and send
the returned `case.visual_sha256` in the task body as `visual_sha256`.
This binds the ordered steps, prerequisites and expectations to the request.
TitanX can complete desktop setup and create a test account. The round
response includes the platform log and a `plan_url` on the original site.
For a running visual plan, query `view=round` with the local task ID, board
and round number. Once the job emits logs, the response has `pending:true`
and `round.status=pending`. A 404 can mean that no lines are available yet.
Only the final plan receipt establishes the verdict. When the platform
supplies a complete pair of timestamps for this round, DeckLab can also
show the matching local serial interval. Platform steps and video remain
available through the plan link under the viewer's TitanX login.
After dispatch, stop the plan in TitanX.
Inspect the existing task and plan after an uncertain reply.

The primary Web client can query `GET /api/team-test-cases` with
`view=personal-logs`, `key`, `serial`, `connection_id` and `plan_id`. DeckLab
locates a unique job for the current node and slot from the plan overview.
A link from local run history also supplies `task_id` to verify the
original site, board, slot and plan before requesting logs.
The default view covers the job. Supply `task_case_id` from the returned
`cases[].id` and a one-based `round` for case output and matching local
command receipts. Preserve IDs and the optional paging `cursor` as decimal
strings. Pages show up to 100 lines, newest first. A long line is marked
after 8192 characters. Poll the first page while `running` is true.

When `tasks.titanx_command_output` is available, the owner or the issuing
actor can request `GET /api/task` for a TitanX board command with its
`id` or `request_id` and `stdout_offset` or `stderr_offset`. Each stream
in `command_output` has a byte `offset`, base64 `data`, `more` and
`incomplete`. Read up to 64 KiB per stream per page. Advance each cursor
by the decoded byte count, keeping partial UTF-8 characters across pages.
A live stream can receive more bytes after `more:false`. Drain the final
pages after completion. Beyond the 4 KiB receipt preview, a successful
archive adds `stdout_artifact_id` or `stderr_artifact_id`. A stream over
8 MiB or a failed archive is marked incomplete. The exit code still
reports the board result.

### Serial command timeouts

When the host finishes writing a command and times out waiting for the
response on the same connection, `result.serial_receipt.wait_rx_bytes`
counts bytes received from the start of the write until timeout. This
excludes earlier prompt checks, stdin staging and previous case steps.
Zero means silence. A positive count may include echoes or unrelated
output. An absent field means no measurement. Without a confirmed exit
code the outcome stays unknown. Check the original task before retrying.

### Protected command receipts

Serial, ADB and SSH command receipts set `command_redacted:true` when
the collector recognizes an inline wireless credential. It replaces the
command and suppresses both output streams before recording the receipt.
`output_redacted:true` also covers sensitive script previews or detected
echoes in historical receipts. For protected output, paged reads return
empty streams and the receipt omits output artifact IDs. Use the original
task ID, outcome and board exit code to check execution. Task and round
previews suppress serial lines during protected UART commands on that
board, including other lines in the same seconds. These filters do not
rewrite prior records, raw serial logs or upstream platform logs.

For a new masked inline command submitted under a board lease, Edge checks
`command_hmac` against the original command using the lease token as the
HMAC-SHA256 key. The message is the UTF-8 string `decklab-command-v1`, a
zero byte, the task ID, a zero byte and the unmodified command bytes. The
tag is lowercase hexadecimal. Keep the token private. If a masked receipt
has no matching tag, the client cannot confirm that command. Query the
original request before taking any further action.

## Requests, identity and errors

The workstation negotiates HTTP/2 over HTTPS on both the standard HTTPS port
and the listener started with `--tls-cert` and `--tls-key`. Terminal event
streams, API requests and MCP calls can share one connection. Each request
still needs its own authorization. HTTP/1.1 remains available for older clients
and WebSocket upgrades. The plain HTTP listener uses HTTP/1.1.

GET parameters go in the query string. POST bodies are UTF-8 JSON objects with
`Content-Length`; chunked request bodies are unsupported. The ordinary body limit
is 64 KiB; `/api/artifact-append` permits 2 MiB for at most 1 MiB decoded bytes.
`/api/artifact-upload-token` and `/api/artifact-download-token` each accept at most 4 KiB.
JSON responses use UTF-8. Downloads and SSE use separate streaming formats.
Request JSON rejects duplicate fields, non-finite numbers (including exponent
overflow), lone Unicode surrogates and nesting beyond 64 levels. Malformed
objects return HTTP 400 before device operations; valid Unicode commands and
escaped surrogate pairs are preserved.

Device operations take `key` (current label) and should include expected `serial`
to reject label reassignment. Background operations additionally pin the
`connection_id` returned by `/api/devices`; a changed connection invalidates old
work. `serial` may describe a provisional identity: inspect
`info.identity_status`, not the label or tty node. An offline device can retain
archives and independent SSH sessions. `capture_paused=true` means collection is
paused, including an exclusive external-tool handoff.

Use `Authorization: Bearer <token>` when authentication is enabled. Agent grants
pin the actor and optional board serial server-side; supplied actor fields cannot
widen their scope. Ordinary access uses POST `actor` (default `web`) for audit.
Browser input ownership also uses a per-page `client_id`. Actor names alone are
not authentication. Avoid putting credentials in URLs, screenshots or issues.

Errors contain `error` and `code`. Generic codes include `invalid-argument`,
`unauthorized`, `forbidden`, `not-found`, `conflict`, `too-large`, `input-owned`,
`internal-error`, `operation-failed`, `remote-failure`, `unavailable` and `timeout`; transaction-specific codes also
include `not-idle`, `cancelled`, `stale`, `disconnected` and `transfer-busy`. Inspect HTTP
status as well as JSON: success of an input request does not prove command
completion, and cancellation is not rollback.
`session-controlled` means another client controls this shared SSH terminal;
explicit takeover is required before writing, resizing or closing it.
`terminal-mode-disabled` is HTTP 409 when serial terminal size setup is requested
outside the `linux` probe mode; it is distinct from the temporary `not-idle` state.
Some synchronous operations return HTTP 200 with `ok=false` and a failure code;
check both fields. JSON errors are not guaranteed after a streaming response has
begun: a truncated download or dropped SSE connection requires client recovery.

## Discovery and captured output

| Method and route | Parameters / behavior |
| --- | --- |
| GET `/healthz` | Control-process health, not proof of board health |
| GET `/api/components/desktop` | The primary Web operator can resolve the missing desktop component for the installed station version and release channel. The response gives the name, URL, SHA-256 and size. Use `?status=1` to check installation locally without contacting the repository. On Apple silicon both requests check the bundled worker. If it is missing, `needed: true`, `platform: darwin` and `local_install: false` mean the complete Mac ZIP is required. There is no separate package. |
| POST `/api/components/desktop/install` | Same-origin loopback and primary credential. Accepts only `{ "version": "…" }`. Linux installs the matching Debian add-on. Windows installs the matching desktop ZIP or opens the verified full installer when needed. |
| GET `/api/update-check` | Primary Web credential. Returns the current and latest versions, release notes, installer metadata and `local_install`. Offer preparation only when `local_install` and `local_prepare` are both true. Recognized Linux `+local.g…` builds report their exact `package_version` and compare the base version to offer strictly newer whole packages from the same channel. Show the update notice for `available` even when no installer is available. `install_blocker` can be `local-browser-required`, `installer-unavailable` or `mac-foreground`. The last value also applies to offline packages. Wait for idle and stop the foreground workstation with Control-C in its launch terminal before switching packages. Use `?history=summary` to show the latest release first. When `history_pending` is true, request `?history=1` separately for changes since the current version. Match both versions and the channel before displaying the result. Install only from the original checked offer. Use `?installed_since=X.Y.Z` for local notes through the installed version without a channel request. `history` contains `version`, optional `date` and `notes` in descending order, excluding the starting version. Check `history_complete` before presenting the list as complete. Background, CLI and MCP checks request only the latest release. |
| GET `/api/update-status` | Primary Web credential. Reports `version`, `package_version` and recorded progress or failures from local data. `local_web_actions` has `install_package`, `install_desktop` and `install_titanx`. These flags indicate local availability. Each request still checks origin, channel and version. |
| POST `/api/components/titanx/install` | Primary credential and same-origin loopback. Accepts only `{ "version": "…" }` for the current internal station. Installs the hash-verified matching optional component and retains the station configuration. |
| POST `/api/update-install` | Primary Web credential and same origin. Connect directly through loopback or use an authenticated administrator browser on the same host at its own active HTTPS origin. Remote and forwarded requests cannot install. Send exactly one field. `{ "prepare_version": "…" }` downloads and verifies the full package and returns `state: "prepare-started"`. `{ "version": "…" }` requests installation and returns `state: "install-started"`. Check the original receipt on local `/api/access` and verify the installed version after restart. A completed package receipt may include `previous_version` for the upgrade summary. |
| GET `/api/health` | Collector uptime, version, device counts, disk and logging status; unavailable to single-board grants |
| GET `/api/capabilities` | Protocol version/features; no board commands |
| GET `/api/devices` | Online, pending and historical device snapshots; grants filter by serial or live connection. Each returned row carries `port_alias` and `port_addressable`, derived from its `by_path` or offline `last_path`; aliases are present only on rows the caller can already see. If the alias file is unreadable or damaged, rows get `port_alias: ""` and the list still returns 200. |
| GET `/api/board-usage-history?key=…&serial=…&range=week` | Read retained resource samples for one known board, including offline boards. Range is `hour` (default), `day` or `week`. Returns Unix-second `start` and `end` bounds and `usage.trend` if data exists. Pass a previous response's `end` to keep the same upper bound for subsequent reads. Requires board-level access. |
| GET `/api/port-history?port=…&serial=…&alias=…&limit=…` | Recorded board/interface intervals; exactly one of `port`, `serial` or `alias`. Primary access may use all three; device and connection grants only their own `serial`; see the authorization paragraph above. `to: null` is a historical interval bound, not a live attachment state. |
| GET `/api/sessions` | `key`, `serial`; serial, ADB and SSH sessions |
| GET `/api/session` | `key`, `serial`, `sid` (default `serial`), `off` byte cursor; snapshot or long poll. Pass the device's current `connection_id` to restrict reads to that attachment. |
| GET `/api/serial` | Serial-only cursor read, same byte semantics |
| GET `/api/session-events` | Same session and attachment selection. SSE resumes from `Last-Event-ID` or `off`. Keep the original `connection_id` to prevent a resumed read from switching to a new attachment. Serial output continues if the registry cannot report the input owner. A missing `input_owner` means the owner is unknown. Only an explicit `null` reports free input. Active terminal streams have a separate limit from short requests. At the stream limit, the server returns HTTP 503 with `terminal-stream-limit`. The Web client polls the same session and retries the stream. |
| GET `/api/operation` | Active console lease and optional input owner |
| POST `/api/control-slots` | Owner-only workstation wiring. `list` returns known boards and saved slots, `discover` reads Home Assistant registries over its upstream `/api/websocket`, `saved` opens offline bindings, and `save` applies the reviewed batch atomically with its revision and scan ID. `retry-slot-save` rewrites one already identified slot after its automatic save failed. |
| POST `/api/identify-batch` | Owner-only. Resets the listed Home Assistant slots of one controller one at a time, identifies each board and saves each bound slot. Takes `scan`, `slots`, `revision`, `request_id` and optional `allow_agent` and `restore_os`; returns `{task}`. Poll `/api/task`, cancel with `/api/task-cancel`. See below. |
| POST `/api/usb-download-resolve` | Owner-only. Given a bound board serial, reports how one-click download is available. A live serial console answers `{available: true, mode: "console"}` and starts nothing; a board with only USB answers `{task}` and runs the Go USB-only controlled download. Missing a verified flashing port, a slot controller or the Go capability answers 409 with a Chinese reason before any controller command. |
| GET `/api/hardware` | Configured actions and provider names allowed for the caller; never executes tools |
| GET `/api/diagnostics` | Sanitized platform diagnostic summary. `management` lists verification states for configured management targets, including unregistered targets. `registry_slow` contains recent slow registry operations. Unavailable to single-board grants. |

Preparation leaves the station open for work. Its receipt moves from
`preparing` to `prepared`. Installation always requires a separate request.
If the client loses a response, read the original receipt before retrying.
Closing the dialog does not cancel a submitted request. At installation time
the updater checks the current release channel and validates cached bytes again.

The local Web installer checks station activity before starting, then requires
a fresh exclusive lease at cutover. The private `GET /api/local-update-lease`
requires a local root peer on Linux or the Windows supervisor's private TLS
connection and lease credential. Tasks, recovery holds, input leases, active
SSH or ADB terminals, remote desktops and transfers prevent shutdown. A busy or
unverified Agent also prevents cutover. An early refusal returns HTTP 423.
A late refusal appears in `update_install_failure` on local `/api/access`.
When `blocking_task_id` is present, inspect that original task before retrying.

`GET /api/session-events` sends an initial event even when the terminal has
no output. If no valid first event arrives within three seconds, the Web client
closes the stream and polls `GET /api/session` with the same attachment, cursor
and screen revision. A poll that stalls for eight seconds is canceled and
retried with backoff. A quiet stream after the first event stays open.
Read retries never resend terminal input.

`GET /api/session` also supports `window=page` or `window=tail` with `max_bytes`
between 1 and 65536. Polling returns immediately by default. With the original
`connection_id` and a positive cursor, `wait_seconds` can wait up to five
seconds for fresh output at the capture head. The request is denied if the
connection changes or the grant expires or is revoked while it waits.
`page` returns consecutive bytes from `off`. Continue with the returned `off`
while `more` is true. `tail` returns the most recent bytes at or after that
cursor and reports omitted bytes as `truncated_bytes`. `start_off` identifies
the first returned byte, `head_off` is the capture head, and `gap` indicates
that the requested nonzero cursor fell behind the retained buffer. Decode
`data_b64` for exact bytes, including across UTF-8 boundaries. Window reads use
the raw stream and cannot be combined with `screen=1`. A serial read with
`include_owner=1` also returns the current `input_owner`.

`POST /api/identify-batch` starts one batch identification of a Home Assistant
controller. Send `scan` from a live `discover` of that controller, `slots` as
one to four distinct slot keys of that scan, the current `revision` and a
stable `request_id`. Optional `allow_agent` applies only to boards new to
their slot and defaults to `true`; optional `restore_os` resets bound slots
back to their OS after the batch and defaults to `false`. The response is
`{task}`. The same
`request_id` with the same input returns the original task. Only primary
access may call it: Agent grants, share links and collaborators get 403.
Read progress and the per-slot receipts in `result.slots` through `/api/task`; cancel with
`/api/task-cancel`. A slot receipt over 2 KiB, a diagnosis over 4 KiB or a
result over 48 KiB is refused with 413 and never stored truncated. See
[batch slot identification](../modules/hardware-control.md#批量识别槽位).

Pass one gathers evidence for all requested slots. Pass two excludes duplicate
serials and saves each eligible binding immediately. Check the per-slot
`slot_binding.state`, `diagnosis.code`, `message` and any `blocking_task_id`.
`control-not-sent` indicates a failure before dispatch. A missing acknowledgement
after dispatch leaves the outcome uncertain. Poll the original request.

With `restore_os=true`, resets start at least two seconds apart after pass two.
The station observes the original UARTs concurrently for up to 90 seconds
each. A `restore.result` of `reset` records an acknowledgement. Look for
`restore.verification=linux` and `restore.verified=true` for a Linux boot marker.
Failures during this phase leave the recorded identities and saves intact.

`POST /api/usb-download-resolve` takes `{serial, request_id, client_id}` from
the primary caller. A live serial console keeps the existing controlled
download and answers 200 with `{available: true, mode: "console"}`; nothing is
reset. Without a console the board must have a verified USB flashing port in
`flash_targets` and a bound slot controller. The route then starts the Go
USB-only controlled download and answers 202 with `mode=usb-only` and a task. Only a new
enumeration on that port is a candidate. A BootROM candidate is read through
its EEPROM child to load the RAM loader, and only a loader whose strong serial
equals the board is published. Missing a verified port, a controller or the Go
`usb_only_download` capability answers 409 with a Chinese reason before any
controller command. A board swap or rotation removes the port's last verified
serial, so the route refuses instead of guessing.
An absent or ambiguous known flashing port adds the machine-readable
`code` `usb-download-no-known-port` or `usb-download-multiple-ports`, respectively.
Read `reason` when an older collector omits the code. A 423 response may include
`blocking_task_id` when the caller may inspect the task that holds the resource.
After a lost reply, query the original request ID and serial. Never resubmit
the reset to find out what happened.

For a download target published by this USB-only route,
`result.serial_evidence` accompanies the
existing `result.flash_target`. Match the serial and target generation before
using a verified reading. `previous_source` describes a past observation.
Fastboot sequence task details may include `flash.failure`, `step_receipts`,
`steps_completed` and `last_step`. Check `steps_truncated` and `script_truncated`
before interpreting a partial record. `storage_writes` classifies the complete
script. Check the task state, `result.steps_completed` and any recorded
`flash.step_receipts` to see what ran. A completed Go sequence clears
`flash.write_result`. An empty value alone proves neither a write nor its
absence. After a failure following dispatch, `not-started` indicates evidence
that writing did not begin. If the result is `unknown`, inspect the original
task and board state without resubmitting the sequence.

The owner can read the four-bay drawing with `POST /api/control-slots` and
`{"action":"list"}`. A supporting collector returns `rack_revision` and, when
configured, `rack_layout`. The Web editor posts `action="save-rack-layout"` with
that `rack_revision` and a `rack_layout` object. For example, use
`{"bays":["Pico","CoM260","empty","K1 MUSE Pi Pro"],"acrylic":[true,false,false,false],"slot0":2}`.
Arrays start at the bottom. `slot0` is an occupied bay numbered 1 to 4, or
0 for automatic placement. Setting `slot0` to 1 maps bays 1–4 directly to
Board0–3, reserving ports for empty bays. Other settings use the
[example wiring](../modules/hardware-control.md#核对层位和线长). The receipt includes the layout and its new
revision. A conflicting edit returns 409. After a lost reply read the list
again before editing. If `rack_unavailable` is true, the drawing cannot be
read or replaced. Older collectors omit all three fields. Drawing changes
never authorize or reassign hardware and leave the wiring revision intact.

`/api/control-slots` lists saved controller IDs with their `origin`, `name`,
`area` and `credential_saved`. A `discover` request with `origin` and a
new `token` can preview controller IDs without returning a writable `scan`.
Send the chosen `controller` ID with `origin` and the same token to get a
reviewable slot scan. An already saved controller can be scanned without a
token in the request. A scoped `save` or `identify-slot` only accepts slots
under the controller recorded by that scan. `save` accepts an empty `changes`
object to store the controller credential without binding a board. Home
Assistant checks control permission when the selected action is sent. The
destination change can include `move_from: {origin, key}` when the user
confirms a move from an already saved slot. The station checks that the
source still belongs to the same board and commits both slot changes together.

Only read-only `discover` and `saved` scans can use an omitted or empty
`revision` to select the current snapshot. A stale explicit revision returns 409.
Use the resulting version and exact slot key for writes. Match the returned
`slot_digest` before displaying a historical diagnosis on a slot.
`verify-slot` takes a live `scan`, `slot`, `revision` and `request_id`. It resets
the saved board, records the verified download target and does not change the
binding. On success the board remains in download mode. Returning to the OS
requires a separate approved `hardware-reset` after checking the connection.

`retry-slot-save` rewrites one Home Assistant slot whose identity is already
bound while its automatic save failed. Send `origin`, the slot `key` from the
scan and the identified `serial`. Send the reviewed `expected_serial` (empty
for an empty slot) together with a boolean `allow_agent`. A changed binding
returns `wiring-changed`. A matching board keeps its current permission.
For a new board the page passes the original batch choice, or false when
that choice is unavailable. Legacy clients omitting both fields default to
enabled on a new board.
The action does not bind an identity or reset a board. It returns `{ok, state,
reason, revision}` with the same meanings as the automatic save. Only the
primary access identity may call it.
The registry lists controller and entity metadata visible to the credentials used
for discovery. The collector calls Home Assistant directly. Button entities
use `POST /api/services/button/press` and switch entities use
`POST /api/services/switch/turn_on`. Slots with a power button and duration
control advertise `timed_power`. The collector first sets the duration with
`POST /api/services/number/set_value`, verifies it by reading it back and then
sends a single button press. These are Home Assistant services, outside the
workstation API.

For direct physical access, the owner first reads `POST /api/control-slots`
with `action="list"`. Require `serial_slot_control=true`. Older collectors
without this field retain the original wiring and identification workflow.
Select the controller by its current key and connection, and confirm the
physical slot with the operator. Never infer it from the board's UART number.

Send `action="control-serial-slot"` to the same endpoint with `command` set to
`reset` or `enter-download`, the wiring `revision`, current `controller_key` and
`controller_connection_id`, numeric `slot` (0–3), `request_id` and a required
`expected_serial`. For a bound slot copy the exact `serial` from the unique
matching `serial_bindings` row with `controller_current=true`. For a fixed
port also send `port_connections` containing just that port reference and
its current connection ID. Use an empty string only for an unbound slot.
No target UART, image or storage parameters are accepted.

The response contains the original `task`. A completed operation confirms
the command with `outcome="acknowledged"`, `result.action` and
`result.control` containing `provider="esphome-board"`, `transport="serial"`,
`slot`, `acknowledged=true` and `observation="not-checked"`. Check boot or
USB separately. These actions do not read or write board storage, change
bindings or switch to a network controller. On a lost reply query
`GET /api/task` by the original `request_id`. Do not issue a second action.
Stale wiring fails with 409 and conflicting operations with 423.

For a board without a registered identity, `identify-serial-slot` accepts the
current wiring `revision`, the board's `key` and `connection_id`, the
`controller_key` and `controller_connection_id` from the serial controller
list, a numeric `slot`, and a `request_id`. The task reserves the slot and
original serial connection, sends the controller's Fastboot action, and waits
for a newly enumerated download device. The station can load a temporary
reader into RAM. The reader verifies the original UART with a one-time USB
query before reading the EEPROM serial number. The task returns that verified
serial and leaves the board in the download environment.
On stations with `serial_slot_control=true` an existing offline serial
binding may be reidentified with the same request plus `expected_serial`
set to its saved serial. This requires a board EEPROM reader and an exact
match. It preserves the existing binding and permissions. A live board,
a fixed port or a different serial cannot be replaced this way.
`save-serial` uses that serial number to save the wiring and requires an
explicit boolean `allow_agent`. The Web form selects it by default for a
new binding to a verified board. It preserves the saved value for an existing
binding and leaves it unchecked for a new port-only binding.

Session packets contain `off`, `alive` and `data_b64`. Decode bytes incrementally
for split UTF-8 characters. `off` is the position after returned bytes; if
`off - decoded_length` exceeds the requested cursor, output was evicted from
scrollback. CLI reports this as `gap`. SSE event IDs are byte offsets, with a JSON
packet in `data:` and comment heartbeats. Serial packets also carry nullable `terminal_geometry` (`cols`, `rows`), retained
beyond live-buffer eviction. `terminal_initial_geometry` describes dimensions
before the first returned byte; apply it before replay, then process in-stream
resize markers. Do not use the final geometry to reinterpret earlier controls.
Serial SSE packets also carry
`input_owner` (an owner object or `null`). Ownership changes can produce an empty
`data_b64` packet with the **same `off`**; apply metadata before deduplicating
output bytes. Quiet serial streams check this state within about one second;
device-list polling remains a fallback. Reconnect reads do not send board input.
Use archives for earlier output that no longer fits the live buffer.
Browsers opt into canonical presentation with `screen=1&terminal_rev=<revision>`
and their per-page `client_id`. The packet includes `terminal_state` (geometry,
revision, phase, cursor, modes, controller and control_revision). A new/evicted
cursor or changed geometry returns `terminal_snapshot`: base64 `data`, followed
by base64 `pending` (unfinished UTF-8/control prefix), with its own `off` and
geometry. Reset the local emulator before applying it. Otherwise `data_b64`
contains ordered presentation bytes; their length can differ from raw captured
bytes, so use the returned `off`, never compute the next cursor from that length.
Apply metadata even at unchanged offsets. `terminal_writable` tells an SSH or
ADB viewer whether its actor/client controls that specific terminal. Independent
command sessions do not change its controller. Screen reads check quiet state at
least once a second. Raw CLI reads without `screen=1` retain byte/gap semantics.
Only the collector responds to live terminal protocol queries; viewers must
suppress automatic replies, including DSR, DA and terminal-mode queries.

`off=0` returns an immediate buffered snapshot. A cursor at the current end can
long-poll for up to 15 seconds while the stream is alive; there is no public
`wait` parameter. `/api/operation` and `/api/hardware` require `key` and support
expected `serial`, like session routes. `/api/commands` returns at most 20 frequent entries by default.

Board controls use existing `POST /api/task-start` kinds `hardware-reset`,
`hardware-power-on`, `hardware-power-off`, `hardware-wake` and `hardware-enter-download`.
Only administrator-configured actions are accepted; clients cannot supply a BMC
address, target mapping, credential, reset type or helper arguments. The BMC
provider's outbound `/api/v1/login` belongs to the configured BMC service, not
DeckLab's public API. For Redfish systems the optional `management` field on
`/api/devices` includes the verified resource ID, BMC reachability, sampled
power state, supported power actions and check time. A server can be powered
off and available for a power-on task without any UART attachment. Use
`/api/hardware` to check the actions available to the authenticated caller.
For SpacemiT BMC observations, `/api/devices` exposes `management_observation`
with controller reachability, verified board identity, agent availability and observation time.
The observation does not grant serial access, power control or allocation.
See [control adapters](../modules/hardware-control.md).

Stations with serial driver support advertise `hardware.serial_driver_schema = 1`
and `hardware.driver_task = "hardware-driver"` in `GET /api/capabilities`.
For a configured controller, call `GET /api/hardware` with the current
`key`, `serial` and `connection_id`. Each optional `serial_drivers[]` entry
contains `id`, `name`, `version`, `revision` and `actions[]` with `id`, `label`
and `unit`. Use that entry's `revision` for `wiring_revision` even when the
driver supplies a standard control. Existing standard controls keep their
original kinds. Older clients can omit their revision for standard controls.
When a custom action is missing, stop and check the current board connection
and configuration before submitting.

For a **custom** action send `POST /api/task-start` with the board's `key`,
`serial`, `connection_id`, a stable `request_id`, `kind="hardware-driver"`,
`driver_action` and the same driver's 64-character lowercase hex
`wiring_revision`. The action ID must come from that driver's current list
and match `^[a-z][a-z0-9-]{0,47}$`. The IDs `reset`, `power-on`, `power-off`,
`wake`, `enter-download`, `flash` and `driver` are reserved. Custom actions
accept no serial paths, frames or controller addresses. A non-owner needs
board control access and an explicit `allow_agent` binding. Shared links,
observers, port-only grants and center allocations cannot run custom actions.

If the reply is lost, look up `GET /api/task?request_id=…` as the original
caller before considering any new operation. Check the original attachment,
state and outcome. Once available, `task.result.control` gives
`provider="serial-driver"`, `driver`, `driver_action`, numeric `unit` and `slot`.
An instrument can also return `task.result.reading`, for example
`{"value":"3.300","unit":"V"}`. The value preserves the instrument's decimal
text. An acknowledged relay command alone does not prove a physical state.

When `/api/hardware` reports `controlled_download_supported=true`, the power
dialog defaults to `resolve_flash_target=true` on `hardware-enter-download`.
Send a stable `request_id`, the original live board connection and the current
`wiring_revision`. Omit the flag for a control-only request. Connection-only
grants cannot resolve a flashing target.

DeckLab records the existing USB connections before issuing the control request.
It checks a new attachment against the original port or a unique echo on the
original UART. The original task returns `result.flash_target` with the serial,
`target_id` and `target_generation` for that attachment. It retains the
controller acknowledgement if resolution fails. A verified BootROM attachment
can be reused while that generation is current. This check leaves BootROM
running and does not replace the EEPROM check before storage writes. The
separate USB-only workflow may need a temporary RAM loader to read the serial.

If waiting expires before a download device is selected, `result.download_observation`
records `original-adb-still-enumerated` when the original physical ADB enumeration
is still present at the deadline, or `no-matching-download-device` otherwise.
The original control receipt remains available in `result.control`.

The workstation owner can request `/api/devices?desktop_access=1` to see the
active desktop policy on each identified board. The optional `desktop_access`
field is `unconfigured`, `disabled` (configured with Agent access off), or
`allowed`. A missing field means the policy was not returned. Reading the
policy neither opens a session nor checks current availability.

`/api/devices` reports a boolean `registry_degraded` even when the device
list is empty. If it or any row reports degradation, suspend writes and refresh
the directory and wiring after recovery. An owner may see `port_candidate`
on an idle, unidentified attachment. Its `source` is `last-path` or `handoff`.
`ambiguous` and `others` indicate alternative matches. Optional
`port_candidate.reconnected: true` means the collector saw a different
serial endpoint at the same location within two minutes. For an interruption of
at most two seconds, the last confirmed board at that port can also carry
`port_candidate.reconnect_ms` (1–2000). It measures the interval from a read
failure to opening the replacement. The new connection's `bytes` counter can
be zero on a quiet port. These hints do not identify the attached board.
Never select a board or resume an old terminal from history.
For a short interruption, a `serial-capture-started` event can include
`reconnect_ms` and the matching disconnect event's timestamp in `disconnected_at`.
Keep other disconnect events separate even when they are close together.
Check `flash_mode_current` for a verified current mode. `flash_mode` and
`flash_last_seen` may describe an earlier observation. A stale, mismatched
or degraded observation cannot establish a verified serial in the directory.

The directory and the live terminal read committed ownership snapshots. An
expired lease may briefly appear as `recovery` while the collector checks the
original connection for conflicting work.
Every write checks the current owner and attachment again. A directory row
cannot authorize a write or confirm release. Missing optional SSH metadata
does not by itself make a serial terminal read-only.

`/api/diagnostics` keeps up to 32 entries in `registry_slow` since collector
startup for operations lasting at least 250 ms. Each entry gives the UTC
completion time (`at`), a fixed `operation` name, time spent waiting for access
(`queue_ms`), time holding it (`work_ms`), and `failed`. Inputs, device IDs,
credentials and SQL are excluded. Older collectors may omit this field.

`/api/health` reports `registry_owner` and `registry.state`. A slow registry
can report `degraded` while the collector still responds. Loss of the Go
registry process returns 503. Check these fields separately from HTTP status.

`/api/health` returns process responsiveness separately from logging and storage
status: HTTP 200 and `ok=true` do not imply a healthy board or successful log
writes. Inspect `logging_ok`, `log_errors` and `storage.warning`. If disk status
cannot be read, `storage.available=false`, `reason=unavailable` and the legacy
`disk_total`/`disk_free` fields are zero; zero here is not a capacity measurement.

On stations with per-board audit files, `input_audit_issue` can report
`directory-permissions` (group or other users may write) or
`directory-unavailable` (the path cannot be inspected or is not a directory).
The same codes can appear in the read-only support summary. This check
only inspects directory metadata. The directory is created on first use.
An absent field does not confirm database writes.

Device entries and live serial reads may include `serial_conflict`. Its
`kind` is `reader` for a verified external read handle, `lock` for an
advisory lock with limited process visibility, `busy` for an open conflict,
or `access_denied` when permissions or another application may prevent
access. The owner’s device directory can also include `process` and `pid`.
For example, `{"alive":false,"serial_conflict":{"kind":"busy"}}` describes
an unavailable port waiting for an automatic retry. A live reader can lose
output when another program opens the same Linux port. An absent warning
does not guarantee exclusive access. This observation grants no input rights
and is independent of `busy` and `input_owner`.

Each `/api/devices` entry includes `serial_health`: `status` (`pending`, `waiting`,
`ok`, `error`), `running`, `reason`, `last_attempt`, `last_success` and `next_check`
(Unix timestamps). The collector verifies an idle Linux shell hourly; busy or
owned input defers the check by a minute. A valid host-side handle alone does not
prove board responsiveness. `alive` and `last_health_check` track host
capture, while `last_rx` records received bytes. After a command times out
with zero bytes, the optional `serial_health.no_rx_since` on devices and live
serial pages records when the host began sending it (Unix seconds). The next
byte or a new attachment clears that notice. The original receipt and the
independent active check are unchanged. Silence alone triggers no new probe.

The device directory may add `serial_health.wiring_hint` and the current
byte offset `wiring_off`. `no-output` follows 10 seconds without RX since
attachment. `reset-silent` follows an acknowledged reset and 10 seconds
without RX. `no-response` follows a silent command on a previously readable
line. `garbled` indicates repeated invalid characters or unexpected control
codes. These hints never establish physical wiring, change the command
receipt or trigger input. Discard stale silence hints when the connection
or terminal offset changes.

Internal setup, probe and transfer echoes are hidden
from managed screens and serial archives; raw session cursors remain available
for protocol clients.

`recent_output` contains up to three live serial text lines and their host
capture timestamps. `system_usage` contains a read-only Linux resource sample
when available, with `sampled_at`, `source` (`adb`, `ssh` or `serial`), CPU
percentage, and memory and root filesystem usage. Capacity fields use KiB.
The optional `cpu_cores` object gives average used cores, online core count and
recognized models. Each model includes `name`, `count` and, when measured,
`used` equivalent cores and `percent` of that model's online capacity. `trend`
is a bounded, collector-local one-hour series of
`[sampled_at, cpu_percent, memory_percent, disk_percent]` with an optional fifth
object mapping CPU model names to utilization percentages. Missing metrics use
null values, and missing CPU models are omitted from that object.

The owner Web directory can also include `runtime_observation` for a live
identified board. It carries Unix-second `sampled_at`, `source` (`adb`, `ssh`,
`serial`) and optional `ethernet` entries with `name`, `state` and optional
`speed_mbps`. Compare the timestamp with the reply's `server_time`. The Linux
collector reads physical Ethernet devices named `eth*`, `en*` or `lan*` in the
existing resource sample. It omits incomplete lists and lists over eight entries.

| Ethernet state | Evidence on the target |
| --- | --- |
| `up` | Interface enabled, carrier present. Speed is the negotiated link rate when available. |
| `down` | Interface enabled, no carrier. Check both ends and switch power. |
| `disabled` | Interface administratively down. Cable state is unknown. |
| `unknown` | No usable flags or carrier reading. |

This observation expires after 90 seconds and is scoped to the current attachment.
It is withheld on conflicting boot or USB evidence, during verified download
mode and on registry degradation. It is never restored from resource history or
included in compact device lists or delegated views. Missing data is inconclusive.
An active SSH connection alone cannot identify an Ethernet jack. Reading the
directory never initiates a board command.

`usb_wiring` lists available `serial`, `adb` and `flash` observations for the
collector's host. Rows may include a USB `path` (for example `3-4.2`) and
`speed_mbps`. When the current USB enumeration is unverified, ADB and flash
retain the most recently verified path as `last_verified`. `registered`
means the path was supplied in configuration. `unverified` indicates that
no path is recorded. A directory poll only reads host information. A fresh
`adb_binding=1` request verifies ADB separately and records the confirmed
USB path by board serial.

`GET /api/usb-topology` is available to the owner. It reads the USB tree on
the Linux, Windows or macOS collector and returns `available`, `buses` and `recorded`.
On macOS, `platform` is `darwin`. The collector reads the I/O Registry on demand.
It reports `hub` even when the port count is unknown. A recognised serial adapter
can report `serial_state` as `no_callout` (no matching serial client), `unbound`
(a serial client with no live collector binding) or `connected`. Only `bindings`
can associate a current serial connection with a board. A missing `serial_state`
means no serial information was recognised. An empty bus with `available: true`
is distinct from a failed registry read. This view does not open serial ports.
The optional `throughput_scope` value `payload` enables sampling on macOS.
Older Mac packages omit this field and have no sampling support.
On Windows, `platform` is `windows` and each bus represents a root hub.
Bus entries contain nested `children`. USB device entries include their
physical path and current DeckLab `bindings`. Enumeration number, enumeration
`instance`, drivers and speed are included when available. Connections that need a fresh verification appear in `recorded`.
The optional `port_protocols` map gives the known signaling class by USB port
path. Values 12, 480, and 5000 denote full speed, high speed, and SuperSpeed or
higher. The device's negotiated `speed_mbps` is reported separately.
The `physical` list groups root device paths by the kernel's Type-C connector.
It includes network interfaces on each group, estimated downstream hub ports
when consistent across companion branches, and directly attached managed serial
ports.
The `slots` array on a paired hub contains the relative port, its companion USB
paths and the occupied device path, if any. On an ADB-capable installation, opening the owner topology can
read board identity over currently available ADB sessions. An enumerated
ADB interface can report `adb_state` without a verified board binding.

`GET /api/usb-throughput` is available to the owner on supported collectors. It
samples for one second on demand and returns
`available`, `dropped` and a `devices` object keyed by USB path. Each entry
includes the current `instance` and separate `tx_bytes_per_second` (host to
device) and `rx_bytes_per_second` (device to host). Use entries whose instance
matches the topology snapshot. A concurrent read can return `pending: true`.
An unavailable monitor returns `available: false` with a reason.
On Windows, USB UCX tracing requires administrator or performance logging
permissions. A connected endpoint without a verified trace mapping is marked
`supported: false` and carries no rates.

On macOS, `throughput_scope: "payload"` reports byte rates from observed
channels. Each measured device lists its `sources`. The collector counts
serial input and accepted writes (`serial`), standard input and output including
stderr from native ADB channels (`adb`), USB storage reads and writes reported
by the OS block storage driver (`storage`), and completed bulk transfers on
the flash executor’s claimed device (`flash`). Storage counters include other
applications. Flash counters include command and response bytes. A legacy
executor, a changed USB attachment or a detected gap in the sample supplies
no flash rate. USB framing, external ADB clients and flash progress estimates
are excluded. These rates do not measure total bus
traffic. A device without a matching counter, or with a changed or reset
counter, returns `supported: false` and no rates. An absent device or a changed
`instance` requires a topology refresh.

Device snapshots also include `ssh_settings`. `saved` indicates
whether this device has reusable server-side SSH credentials; `user` is the
saved username, or the configured profile username when no credentials are
saved. With an active verified key, `user` names the key account. Optional
`key_status` is `ready`, `pending` or `error`. A readable key record includes
`key_user` and `key_fingerprint`. The primary station user sees
`key_management=true` on eligible live boards. No password or private key
is returned. Credentials are bound to a known board
serial, independently of its current label, IP address or serial-port name.

## Archives and history

Archive/history routes take `key`; include expected `serial` to protect against
label reassignment. Boot comparison instead requires both explicit key/serial/ID
triples, without a separate top-level `key`.
For an unidentified UART, an authorized client can select an earlier capture by
passing an `archive_connection` from `/api/logs` in archive requests. A grant
limited to the current UART connection cannot read these earlier captures.

For station-wide readers, an attached UART can advertise `archive_keys` in
`/api/devices`. These are historical log identifiers only. To reopen a link
after a management mode change, match its original device key to exactly one
row's `archive_keys`. On `/api/log` or `/api/boot-log`, use `view=preview`,
the row's current `key`, the original `archive_key` and the original
`archive_connection`. Leave `serial` empty. The collector checks the port and
reads only that earlier capture. Single-board and single-connection grants
cannot use this selector. If the port or capture is unavailable, do not
substitute the current board's file.

| GET route | Additional parameters / result |
| --- | --- |
| `/api/logs` | File list and detected boots with stable IDs and their saved aliases. Use `view=page` for a bounded index. Each of `boots`, `files` and authorized `connections` uses the same `offset` (default 0) and `limit` (1–50, default 10). Check `totals`, then use `next_offset` while `more` is true. Omit `view` for the original full index. With `task_window=<task ID>`, reads up to five minutes of board serial archive within the original task's time range. The identified board must belong to the task. Agent grants may select their own tasks, excluding grants limited to a single attachment. |
| `/api/log` | `file`; default last 64 KiB, or `off` for 64 KiB pages; `full=1` reads the full snapshot, `download=1` streams attachment. With `view=lines`, return a bounded window around `off`. With `view=preview`, return at most 128 rows from a bounded byte window, and provide `previous` and `next` cursors. |
| `/api/boot-log` | Pass an `id` from the boots list. The default returns the complete archived boot, including cross-day parts. With `view=preview`, page through parts using the returned `file`, `off`, and optional `before` cursor fields. With `view=bytes`, use a boot-relative byte `off` (default 0) and `limit` (1–65536, default 32768). Set `tail=1` for the newest bytes since that offset. Check `view=bytes` in the response, as older collectors may return the complete boot. `start_off` and `off` bound this page, `truncated_bytes` counts skipped bytes, `more` indicates another page and `current` marks the current live boot. |
| `/api/boot-search` | `q` (1–200 characters after trimming), `offset=0`, `limit=20` (1–50), optional `since`, `until`, `recent=1`, `count=1`, `anchor_file`, `anchor_off`; case-insensitive search across archived boots |
| `/api/activity` | `session_offset=0`, `event_offset=0`, `limit=50` (1–50); independent history pages. With `capture=1`, return recent serial capture and archive boundaries. Pass `connection_id` to verify the selected attachment. A connection grant receives boundaries for its own attachment only. |
| `/api/commands` | Recorded commands by default. `view=frequent` includes commands found in retained serial, SSH and ADB logs. `view=history` returns recognized user shell echoes with `file`, byte `off`, `kind`, `at` and `repeat_count`, newest first. Repeats in the same file are grouped before pagination; `total` counts groups and `off` points to the most recent echo. Use `offset=0` and `limit=20` (1–50) for history pages. |
| `/api/boot-compare` | `left_key`, `left_serial`, `left_id`, `right_key`, `right_serial`, `right_id` |

Both archive preview routes return `range.start`, `range.end`, and `range.size` in bytes across the selected file or boot. Use `view=preview&seek=<byte position>` for a direct jump. Positions near a line boundary are aligned to the beginning of the line. Seeking to the end reads the final page.

`view=preview`, `view=live` and boot search apply backspaces within each line. Use the returned byte offsets for links and pagination because the displayed text can be shorter than the stored line. `view=lines` preserves backspaces. For the exact bytes, use `data_b64` or download the file.

Boot search applies the optional inclusive bounds to each line's collector-local timestamp. Use `YYYY-MM-DDTHH:MM[:SS]`. When a bound is set, lines without a collector timestamp are excluded. Results include the capture timestamp (`at`) and file position for opening the matching line. With `count=1`, `total` gives the exact match count on every page. With the default `count=0`, search can stop after the next match beyond the requested page and returns `total` if it reached the end.

Search results run from newest to oldest. `recent=1` without explicit bounds selects the preceding 24 hours and returns the effective collector-local values in `bounds`. A non-empty first page returns `anchor.file` and `anchor.file_off`. Pass these as `anchor_file` and `anchor_off` on subsequent pages and in count requests, with the same query, archive connection and effective time range, to keep newer entries out of the result sequence.

Use `view=preview&complete=auto` on the initial request to receive small files or boots in one response. A complete response has `complete: true` and includes each row's `file` and `archive_off`, its byte position within the viewed archive. Archives over 512 KiB or 4096 rows use the regular paging cursors.

`GET /api/log?key=…&serial=…&view=live` returns a bounded tail of the latest serial archive for an identified board. Rows include file-relative byte offsets and are shareable as soon as the collector writes them. The archive file and offset still address the same row after it leaves this tail. Connection-only credentials cannot access the shareable board archive.

History listings identify the active entries with `current_serial_log` and `current_boot`. Preview requests use `tail=1` for the newest page and `after=<range.end>` for appended bytes across days. The response's `current` field indicates whether the requested archive is still the active entry.

Boot comparison uses two explicit identities; single-board grants cannot compare
another board. It limits each side to 4 MiB / 12000 lines and at most 1500 diff
context rows. Full boot retrieval has no such comparison limit. The newest boot
ID means the newest detected boundary, not necessarily a currently running board.

An owner or the board's scoped maintainer can submit `POST /api/log-alias` with `key`, `serial`, `kind`
(`file` or `boot`), `name` (the original filename or boot ID), and `alias`
(up to 80 characters, or empty to clear). Aliases leave file and boot IDs intact.
Copied web links carry the board identity, filename, and byte offset in the URL
fragment and use existing web authentication.

### Lease-scoped command history

Check `GET /api/capabilities` for `tasks.command_session.version=1`,
`scope=execution_lease`, `parameter=command_session` and the requested kind
in `kinds`. Add `command_session:true` to an ordinary `POST /api/task-start`
for `serial-command`, `adb-command` or `ssh-command` with a verified connection,
an execution lease and a fresh `request_id`. All channel-specific checks still
apply. Omit the flag for legacy one-off commands. An explicit session request
requires a supporting collector. Never retry a lost response as a one-off
command. Look up the original request under the same actor.

The child keeps its own `task.id`, `request_id`, state, outcome and channel
receipt. It also has `command_session_id` and a one-based `command_index`.
Wait for that command to settle and check its exit code and cleanup before
submitting the next one. Commands may use different channels and run in
separate shells. A verified SSH connection may be reused with a fresh exec
channel. The SSH receipt reports `transport_reused` when applicable.

`GET /api/tasks` groups the commands by actor, client, board, attachment and
lease generation. A command needing recovery stays visible on its own as
well. The session needs no extra worker or reservation. Its progress phase
is `executing` or `waiting` while the lease is active. Use the individual ID
in `result.active_command_id` for `POST /api/task-cancel`. Returning the
original lease closes the session. An unknown outcome remains unknown
after recovery. A confirmed nonzero exit counts as a failure.

Read the session with `GET /api/task?id=<session>&commands_after=0&commands_limit=20`.
The optional `command_page` contains metadata in ascending order. Pass
`next_after` as the next exclusive index while `has_more` is true. Page size
defaults to 20 and ranges from 1 to 100. Omit both parameters for just the
summary. Use `GET /api/task?id=<command>` for the original individual receipt.
MCP exposes the same fields through `execute_session_command` and `get_task`.

### Durable serial command receipt

On a DeckLab-managed Linux station, submit `kind=ssh-command` with the board serial, connection ID, request ID, active board lease and shell command. TitanX can supply an optional per-command `ssh_login` with `user` and `password` over the authenticated connection. The collector prefers the board's verified SSH key, then a saved password, then an applicable DeckLab profile. It uses the job login only when none of those are available. A rejected local login stops that SSH attempt without trying job credentials. The collector verifies the server host key over the bound ADB connection or the reserved serial console when ADB is unavailable.

Round evidence includes a phase and channel for each matched command and the receipt of the actual script upload. Read `result.ssh_receipt` on the original task for stdout, stderr and the board exit code. The optional `login_source` field records the selected account source (`key`, `saved`, `profile` or `job`) once an SSH connection is attempted. Earlier receipts and failures before this point omit it. An SSH login failure occurs before the command is issued.

Submit `kind=serial-command` to `POST /api/task-start` with the board identity
`key`, `serial`, and `connection_id`, the current board `execution_lease`,
a stable `request_id`, and a shell `command` of up to 2048 UTF-8 bytes. Literal terminal control
characters are rejected.
Optional fields are `timeout` (1–3600 seconds, default 60, or up to the advertised reserved_command_max_seconds with a current board lease) and `titanx`
with the original `job_id`, `command_id`, optional `case_code`, and optional `round`.

On a recognized K1 or K1-X console, the collector alternates writes and
acknowledgements for short commands, long commands and staged input. This
requires an echoing interactive shell with `stty` and `dd` on the board.
During `verifying-command` the collector has yet to send the execution
instruction. On a mismatch, query the original task and check its
`cleanup_confirmed` field before attempting recovery.

For a local Shell command on a managed port (`management_mode="port"`), the
owner uses its `key`, `serial=""` and current `connection_id`. Omit
`execution_lease`. The task reserves the UART and its physical path and uses
the task ID as `reservation_id`. Log in on that console first. DeckLab will
not log in automatically or reuse credentials from a previous board.

The shared collector verifies the shell response and records
`result.serial_receipt` with the command, combined console output, confirmed exit code
and the byte range in the original serial connection. Query the same request
after transport errors. A task with an unconfirmed exit keeps the original
board or port protected for human recovery via `/api/task-recovery`.

### Saved Shell cases on managed serial ports

The owner or a maintainer with all-device access or an exact connection
grant can submit one `kind=serial-command` per managed port
using its exact `key`, empty `serial`, current `connection_id`, and a unique
`request_id`. Set `serial_case` to the saved Shell case ID and `revision` to
the version from `GET /api/board-test-cases`. Omit `command`, `timeout`,
`stdin_artifact`, `titanx` and `execution_lease`. Each task holds one UART for
the entire case and runs one pass as the current console user. The saved
timeout applies to all steps together. A nonzero exit or missing expected
text stops the remaining steps on that port.

Read `result.serial_receipt.local_case` for the ID, name, revision, timeout
and ordered `steps`. Each observed step reports its command, expected text,
timestamps, exit code, combined output preview (up to 4096 bytes), omitted
byte count when truncated, and `expected_matched` when text was requested.
The matcher uses the full received step output. If delivery is uncertain,
look up the original request. A new connection cannot resume that task.

## Input and sessions

POST device requests use `key`, expected `serial`, `actor` and optional human
`client_id`. Use these operations only within the user's task authorization.

To open a separate interactive SSH terminal, check that
`tasks.ssh_new_session_parameter` is `new_session` in the capabilities.
POST `/api/task-start` with `kind="ssh-connect"`, `new_session=true`, a
unique `request_id` and the current `serial` and `connection_id`. The
completed task returns `result.sid` and `result.already_connected=false`.
The live session lists `dedicated=true`. Default agent connections never
reuse a dedicated terminal. Each new `adb-connect` request opens a separate
terminal. Look up the original request after a lost reply. Use the returned
`sid` for input, output and closure. Each terminal has one input controller.
The command lease selector `session_name` does not select an interactive terminal.

| POST route | Main additional fields |
| --- | --- |
| `/api/send` | `data`; literal serial input |
| `/api/session-send` | `sid` and exactly one of `data` (text) or `data_b64` (standard padded Base64) for serial, SSH or ADB input. The decoded limit is 32 KiB on serial and 1 MiB on SSH or ADB. The response field `written` counts bytes. On success the optional boolean `commands_changed` indicates whether to refresh recorded commands. It gives no evidence of command execution. Never replay unconfirmed input. |
| `/api/adb-connect` | Open an interactive USB shell for the selected board and current connection. Returns its session ID in `sid`. |
| `/api/ssh-connect` | Optional `title`, `ssh_user`, `ssh_password`; returns sid, session persistence policy and credential-save status; authentication rejection uses `code=ssh-authentication-failed` and nonsecret `ssh_user` |
| `/api/session-resize` | `sid`, `cols`, `rows`; serial also requires `observed_off`, with optional `automatic` boolean, `presentation` boolean and per-page `client_id` |
| `/api/session-close` | `sid` |
| `/api/session-result` | `sid`, `completed`, `exit_code`; records command outcome |
| `/api/session-takeover` | `sid`; take control of shared SSH or ADB input and dimensions |
| `/api/session-release` | `sid` and current `control_revision`; the current controller returns input to the recorded original operator, or frees it when no original operator was identified |
| `/api/input-claim` | Default console ownership supports an optional human `takeover=true`. Use `scope="board"` for exclusive work or `scope="channel"` with `channel` for command debugging. Optional `ttl=300` (30–3600) |
| `/api/input-renew` | `ttl` and `execution_lease={id,generation,token}` for a board lease. For a command channel include its original scope, channel, connection and proof |
| `/api/input-release` | Console ownership `id` or the original board or channel `execution_lease`. Recovery requires `process_stopped_confirmed=true` and a reason |
| `/api/operation-cancel` | Active operation `id` |
| `/api/identify` | Active serial shell probe, may log in. Optional `init_boot_marker=true` or `association={nonce,serial,reason}`. On Go-owned stations the primary operator's request is backed by an identify task and returns `task_id` and `request_id` after admission. To safely retry an explicit `request_id`, supply the original `serial` (empty for an unidentified connection) and `connection_id`. |
| `/api/probe` | Sends CR to request a prompt; this writes to the shared console |
| `/api/ssh-enable` | Explicitly install/start SSH from an already-root serial shell; requires authorization for board changes |
| `/api/label` | `label`. The owner or the board's scoped maintainer can rename without moving archives. A maintainer must provide the confirmed board `serial` and its current `connection_id`. Owners can also rename pending serial attachments with expected `serial=""` and `connection_id`. The display label for a pending attachment leaves the API key and board registry intact. |
| `/api/switch-mode` | Prepare this physical attachment for another board or change how this interface is managed |
| `/api/rescue` | Explicit host USB recovery where supported |

For the owner, `GET /api/devices?session_activity=1` includes `session_active` and
`task_busy` per identified board. A missing status or a degraded directory cannot establish that a board is idle.
A pending or running job and unreleased holds also block worker retirement.

| Optional field | Meaning |
| --- | --- |
| `serial_input_owner` | Current serial keyboard owner, independent of the effective `input_owner` |
| `session_counts` | Open SSH and ADB terminals, with 1 for an active desktop or direct serial transfer. Omitted counts in a present map mean zero. A missing map means unknown |
| `desktop_activity` | Actor and client on the current connection, with mode `view`, `control`, `connected` or `busy`. Provider and transport may be absent during setup or I/O |
| `transfer_activity` | Actor, client and transfer channel on this connection |
| `task_activity` | When busy, `exclusive` indicates a board-level conflict and `recovery` flags unresolved work. Optional `paths` maps serial, adb, ssh, desktop, flash, transfer or control to queued, running, held or recovery |

An unbound USB task can block the board without identifying a specific path.
These fields are display hints. Always check authorization and current connection at admission.

Each `GET /api/devices` row has a `management_mode`. The default is `board`.
In `port` mode an active UART has an empty `serial`, a stable key and a fresh
`connection_id` after each reconnect or explicit swap. A COM-only port supports
alias addressing in this mode. The owner or an all-device maintainer can change
mode with `POST /api/switch-mode`. Use `management_mode="port"` or `"board"` and the observed
`key`, `serial`, `connection_id` and `by_path`. Omit `management_mode` to swap
the board while retaining the current mode. Read `device_key` and `connection_id`
from the reply and refresh the inventory before writing again.
If a resource hold blocks the switch, the owner's HTTP 423 response can include
`blocking_task_id`. Inspect the original task via `GET /api/task?id=…` and
confirm that the operation has stopped before using the relevant recovery action.

Single-board and all-device maintainers can inspect the login policy for a
current UART via `GET /api/probe-settings`. Only the all-device grant may
also select `linux` or `manual` via POST. Custom commands require owner access.
For routine serial identification, submit `kind="identify"` with the current
attachment and a unique request ID to `/api/task-start`. An unidentified UART
needs all-device access. Marker creation and archive association require owner
access. MCP [batch calls](../modules/mcp.md#向多个设备发送命令或运行用例)
submit a separate request per target to these existing single-device routes.

When capabilities list `tasks.identify_login_os_parameter` as `login_os`,
the owner or an all-device maintainer may include `login_os` in an
`identify` task with a current `connection_id` and a unique `request_id`.
Choose `bianbu`, `debian`, `ubuntu` or `buildroot` only for a known system
on a built-in Linux probe. Omit it to keep automatic login selection.
This selects one console login profile for that request only. Dedicated
board and port settings take priority. The field cannot be combined with
marker creation or identity association. A conflicting banner stops login
with `serial-login-os-mismatch`. Other diagnostics include
`serial-prompt-missing` and `serial-login-refused`. If present, `result.os_id`
comes from the board. Use the original request ID to reconcile a lost reply.

The owner wiring inventory (`POST /api/control-slots` with `action="list"`)
keeps `managed_ports` separate from `boards`. To bind a fixed port, use its
opaque `port_ref` in the wiring selection field (`serial`) and include
`port_connections` mapping every affected reference to the observed
`connection_id`. These references are only valid for wiring. They never
identify boards or grant access to a replacement.

For each entry in `serial_bindings`, `controller_current` is true only when
one connected controller matches the saved hardware identity. Otherwise
`controller_key` can refer to the previously used socket. The 3D view requires
an explicit true value and the same current controller connection in the
device list. A missing field on older stations leaves the binding unverified.
Hub numbers and rack positions come from the local diagram.

For USB controller bindings, `GET /api/hardware` reports
`wiring.controller_state`. A unique match is `connected`, even after a USB
port change. An empty original port is `offline` and may permit the configured
network fallback. A different controller (`replaced`), an unidentified device
on that port (`unverified`) or a duplicate identity (`duplicate`) blocks the
USB route and its fallback. When that route would enter download mode,
both the hardware and flash capability responses set
`controlled_download_supported` to false. Manual USB flashing is independent
of this check. An older server may omit `controller_state`.

When the original controller is absent and the same USB port has a unique
replacement, the owner's `action="list"` response may include
`serial_controllers[].replacement_slots`, for example
`{"0":"BOARD-1","2":"BOARD-3"}`. Check the physical wiring first. Send
`POST /api/control-slots` with `action="replace-serial"`, the current
`revision`, the controller's `key` as `controller_key`, its `connection_id`
and the exact `replacement_slots` map. The collector updates the controller
identity in one transaction for all listed boards, preserving slots, Agent
access and fallback bindings. No device action is sent. A changed connection,
stale revision or partial map rejects the entire change. If the response is
lost, list again and compare the connection, serials, slots and
`controller_current` flags. If no map is supplied, use individual bindings.

The Web terminal attaches a fresh `request_id` to every intentional
`POST /api/session-send`, including another press of the same key. Older
clients can omit it. Use 8 to 100 ASCII letters, digits, hyphens or underscores.
For each live serial connection or shell session, the collector remembers the
64 most recent input IDs with their actors and client IDs. A matching transport
retry returns HTTP 409 with `outcome="unknown"` without a second write.
These IDs expire with the live terminal and are not task receipts. Check
the original terminal if a response is lost or incomplete.

HTTP 503 with `code="input-audit-unavailable"` and `outcome="not-issued"`
means the collector rejected this input before writing. Older versions can
omit the outcome on that rejection. A conflicting byte count makes delivery
uncertain. Check the station's input audit directory.
If the audit fails after a write, `code="input-audit-unconfirmed"` and
`outcome="unknown"` mean the terminal may have received the input. Inspect
the original session before taking further action. Never automatically
resend buffered input.

The browser's multi-terminal send uses up to four concurrent `POST /api/session-send`
requests. Each request pins the selected key, serial, connection and session.
A full byte count confirms input delivery. It does not report a command exit code.
If delivery is uncertain, check that session before sending anything else.

For [serial-only identification](../modules/device-identity.md#批量识别串口),
the primary operator's browser queues up to four independent `POST /api/task-start`
requests at a time. Each uses `kind="identify"`, `actor="web"`, the original
`key`, `connection_id`, `serial` (empty for pending ports) and a distinct
`request_id`. A probe can sign in to Linux and send commands. It needs no
controller or reset. To reconcile a lost response, query `GET /api/task` with
that request ID and connection ID. Check the individual terminal states and
confirmed serials. `/api/identify-batch` is reserved for controller slots.

`GET /api/input-owner` returns public ownership including scope, board identity,
integer generation, state and expiry; it never returns the proof token. Board
claim/renew additionally return `execution_lease={id,generation,token}` once to
the caller. Keep that proof private and attach it to subsequent writes.

#### Command channel leases

Existing clients can omit `channel` and keep their current board or console
ownership behavior. Check `execution_lease.channel_lease` in `/api/capabilities`
before opting in. Version 1 advertises `scope="channel"`, `bound_to="connection_id"`,
`commands_only=true`, `restart="recovery"` and the supported `channels`.
Serial has one writer. For parallel requests on the same board check
`parallel_channels=["adb","ssh"]` and `session_parameter="session_name"`.
If the capability is absent, do not translate a channel request into a console
claim, a board claim or a recovery of a different scope.

1. Select a live, identified board. POST to `/api/input-claim` with `serial`,
   `connection_id`, `scope="channel"`, one of `channel="serial"`, `"adb"` or
   `"ssh"`, and an optional `ttl` of 30–3600 seconds. Retain the returned
   `execution_lease={id,generation,token,channel}` privately. Its public
   `input_owner` identifies the scope, channel and pinned connection.
   On ADB or SSH each caller has one default session per channel and can
   claim additional streams with distinct public `session_name` values
   matching `^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$`. Keep secrets out of names.
   Send the name on claim and lookup only. All subsequent writes use the
   exact proof. Each session can run one command at a time. Commands on
   separate ADB or SSH sessions may overlap, including on the same channel.
2. Submit `serial-command`, `adb-command` or `ssh-command` on that same
   transport and attachment with this proof and a unique `request_id`.
   `command_session=true` groups repeated commands within the lease.
   Scoped tasks and their session retain `lease_channel`, `lease_generation`
   and the optional public `session_name`. Match the channel and generation
   to the original claim when reconciling a lost response. Each request
   has its own exit, cancellation and recovery record. SSH host verification
   uses an independent ADB stream or an idle serial port. The SSH receipt
   identifies which one was used in `result.ssh_receipt.identity_channel`
   (`adb` or `uart`). No command is retried on a second transport.
3. Repeat `scope`, `channel`, `serial` and the original proof when renewing
   or releasing. Renewals also require the original `connection_id`. Releasing
   one session leaves other sessions untouched. The proof cannot be used
   for interactive input, power, files, flashing, formal tests or desktop work.
4. GET `/api/input-owner` with `serial` to read the board `input_owner` and
   optional `channel_owners` map. Each value is an array ordered by
   generation. With `scope=channel&channel=ssh`, `channel_owners.ssh` lists
   all SSH sessions, `input_owner` selects the caller's default session
   and `board_owner` reports a conflicting board lease if present.
   Add `session_name` to look up one of your named sessions, or `generation`
   to inspect one exact reservation before recovery. A null `input_owner`
   alone does not indicate an idle board. The original holder can add
   `check_release=1` to verify a lost release reply. Match `released_lease`
   against the original `serial`, `id` and `generation`. ADB and SSH keep
   the last release per caller, client and session name within the most
   recent 128 generations of that channel on the board. A new claim of
   the same session replaces that receipt. Missing evidence is inconclusive.
   On `/api/devices` and live serial reads, a serial command reservation
   appears as `input_owner` ahead of console ownership. ADB and SSH leases
   alone do not block console input. Passive reads require no lease.
5. Claims expire into recovery and cannot move to a replacement connection.
   A collector restart fences all command channels. For authorized recovery
   select the exact entry in `channel_owners` and use its original
   `scope="channel"`, `channel`, `serial`, `expected_generation`,
   `process_stopped_confirmed=true` and a reason on `/api/input-release`.
   An unknown command exit protects the board across channels until the
   original task is reconciled. Do not resubmit.

Channel leases isolate transport writes only. Use an exclusive board lease
for a shell command that changes shared state, reboots or affects other users.
The collector checks both claim scopes in the same transaction. A board
claim conflicts with every reserved channel, including idle command sessions.

#### Board lease release

After a successful proof-bound release, the collector returns
`released_lease` with only the original `serial`, `id` and `generation`.
Match these fields against the claim. Older versions can omit this receipt.
An operator recovering a different client's lease does not receive it.

For a pending board release, the original holder can add
`scope=board&check_release=1` to the same owner query. An active matching
owner may report `input_owner.release_ready=true` when the collector finds no
blocking tasks or recovery holds. This hint does not grant permission or
confirm that a command stopped. Check the original serial, lease ID and
generation before submitting the original proof. The collector checks again
inside the release transaction. A false or absent flag on a current owner
does not authorize a retry. After a lost response, an explicit
`input_owner: null` on a successful query means there is no current owner.

If the station has already released the last lease for this board, the
same query can also return `released_lease` with `id`, `serial` and
`generation`. Only the original actor and client receive this confirmation,
and only while the collector sees no blocking tasks or recovery holds.
After a lost release request or response, the executor can use this
confirmation to retire its matching idle reservation locally. A rejected
renewal, a null owner or a missing confirmation alone cannot identify the
ended lease. Keep the reservation if the job changed or is still busy.

With `execution_lease.restart="preserve-on-verified-handoff"`, a clean collector
restart keeps the original proof, generation and expiry if the first scan
verifies the same serial attachment and board, the lease is valid, and there
is no interrupted task or outstanding hold. Refresh the connection ID before
writing. Revocation, a crash or a failed handoff can require recovery.

Expiry invalidates the old proof immediately. Once a second, the original
collector checks expired direct claims on the same live connection. It releases
the matching idle reservation and, for a board claim, the original same-owner
keyboard if unchanged and no handoff is pending. Active writes, transfers and
conflicting task holds prevent release. Separate command channels are checked
individually. This check does not query processes running on the board. Center
allocations and ambiguous handoffs are excluded.

A primary human credential or an authorized board maintainer can recover a lost
proof with `/api/input-release`, `scope="board"`, `expected_generation`,
`process_stopped_confirmed=true` and a reason after verifying the original
execution stopped. This does not prove the board's final contents or boot state.
Use `GET /api/input-owner` with `scope=serial` to check the keyboard owner
independently of a board or channel lease. Recovery blocked by that owner
returns HTTP 423 with `code="serial-input-held"`. Once work has stopped, the
original controller can return the observed keyboard via `/api/input-release`
with its `id` and current `connection_id`, omitting `scope`. Recheck the keyboard
and the lease generation separately. A handoff may restore the previous
controller. A task conflict can include `blocking_task_id` if the caller can
read that task.

MCP exposes `claim_board`, `renew_board`, `release_board` and `get_input_owner`.
Its bounded in-memory credential cache is keyed by the authenticated Bearer,
selected board serial and optional command channel. Tools return only public ownership. Normal writes use
the cached proof or a per-call `execution_lease`. Unconfirmed lease changes
retain the proof but block subsequent writes pending explicit reconciliation.
For a known expiry MCP discards the secret. For up to an hour, a local guard
prevents the same credential from silently falling back to unreserved writes.
It reserves no station resource. A matching `released_lease` from
`get_input_owner` or a new successful claim clears that guard immediately.
A missing renewal reply requires explicit reconciliation. Returning your own serial keyboard and closing your own desktop
remain available in either case. Neither operation clears the board lease.
Restarting MCP loses the cache. Inspect public ownership and recover the
original lease if it remains unresolved. The collector remains the sole lease authority.

Pending attachment labels use the existing label format (1–64 ASCII letters,
digits, dots, underscores or hyphens). They persist by the serial attachment's
stable location and return as `attachment_label` and `label`, with `serial=""` and
the existing pending `device_key`. Reconnecting the same attachment restores the
name. First identification may inherit an unused attachment label; reconnecting
an existing board preserves that board's stored label and archive. Labels never
match or merge board identities.

If identification finds an existing offline archive with a previously conflicted
serial, a web caller can receive `code=identity-confirmation-required` and
`identity_confirmation`. The offer contains `nonce`, `serial`, `label`, `hostname`,
`last_seen`, `last_dev`, `last_path`, `detected_at`, `expires_at` and `connection_id`;
times are Unix seconds. After a human verifies uniqueness and archive ownership,
submit another identify request for the same pending connection with
`association={nonce,serial,reason}`. The reason must be nonempty. Only actor `web`
can confirm; agent callers cannot use this mechanism. Offers last 600 seconds
and are invalidated by reconnection, collector restart or changed archive/conflict
state. Confirmation probes the board again before binding and records the reason.
Another online connection reporting the serial prevents confirmation. Ordinary
offline reconnects without a recorded conflict need no extra confirmation.

For long identify/SSH operations, prefer background tasks. Non-web actors reuse
persistent SSH terminals, but CLI `exec` executes each command in a child `sh -c`.
It preserves the terminal, not changes made to the child shell's directory or
variables. Use one command for dependent steps, or interactive session input.
SSH output can be read by collaborators. Input, resize and close require both
session access and the current controlling actor/client. Another page using
the same web actor still needs explicit takeover. Resize/close/takeover select an SSH
`sid`; they do not close or resize the physical serial collector.

### Board SSH key setup

The primary station user may submit `POST /api/task-start` with `kind=ssh-enable`,
`actor=web`, the current board `key`, `serial`, `connection_id`, a unique
`request_id`, `ssh_key_action` (`install`, `remove` or `preference`), `ssh_user` and
`ssh_key_fingerprint`. Use an empty fingerprint only for the first install.
For a retry, preference change or removal, copy the current fingerprint from `ssh_settings`.
Reuse an existing execution lease when held. Otherwise the collector requests
a temporary board lease and refuses a conflicting operation. The direct
`/api/ssh-enable` action retains its separate service setup behavior.

For each `install`, the collector reads the board identity, boot ID, SSH host
public keys and current IPv4 addresses together over the selected USB ADB or
serial link. The request cannot supply an address. An empty or stale device
list does not prevent this check. If no usable address is found, the task
ends with `state=failed` and `outcome=not-issued` before a key edit, without
an `ssh_enable_receipt`. A successful sign-in updates the address used by
the device list and subsequent SSH operations on that same board connection.
Removing a key does not require an IP address.

Read the original task by ID or request ID if the response is lost.
`result.ssh_enable_receipt` identifies the action, account, public fingerprint,
channel (`adb` or `uart`) and serial window. Only a completed task with
`key_status=verified` or `removed` confirms success. A failed verification
leaves a pending key for re-verification or removal. An unconfirmed dispatch
keeps the resource hold for recovery. No arbitrary key or command is accepted.

Set the boolean `ssh_key_auto_restore` on install or submit it with `preference`
to change only the saved setting for this board. New and existing keys default
to enabled. A preference change returns `channel=station`, `key_status=saved`
and `key_auto_restore`. It does not test the login. The board's `ssh_settings`
includes `key_auto_restore` and the most recent `key_restore` when available.

After an OS flash and reset, the collector can restore a previously verified
public key for the same board and account under the flash task's reservation.
Check `result.ssh_key_restore` separately from write and readback results.
The receipt contains the task ID, status, message, timestamps and, when used,
the setup channel. Final statuses are `verified`, `skipped`, `failed` and
`unconfirmed`. Only `verified` confirms an actual key login to the new boot.

### SSH connection selection

By default a verified board key takes priority. A rejected key or host-key
mismatch returns `code=ssh-key-failed` on terminal opens and stops the attempt.
Without a verified key, SSH opens use the server-saved account and password when
available, with one authentication attempt. Without saved credentials, they try
the profile password, then the built-in development defaults, skipping duplicates. Only authentication
denial advances that list; network failures and timeouts stop. An explicit
`ssh_user` or `ssh_password` override attempts only that credential pair.
Authentication failure returns HTTP 502 with `code=ssh-authentication-failed`
and `ssh_user`, without a password. A failed durable SSH task preserves those
nonsecret fields in its result so the web UI can offer credential entry.

Successful web password connections save the verified pair for an identified board.
Explicit web overrides replace the previous pair only on success. Non-web
actors may use saved credentials, but do not update them. Unidentified targets
do not persist credentials by IP address or COM/tty port. A successful response
and durable task result include `ssh_credentials_saved` and may include a safe
`ssh_credentials_note` explaining why a working connection was not saved.
Credential storage failure does not turn a working SSH session into a connection
failure. Cancellation and connection state are checked before the save; a later
cancellation does not roll back a committed credential update. Reusing saved
credentials does not update their revision. The private server record is separate
from public board metadata; passwords never appear in task records or responses.
Profile files and serial console credentials are unchanged. See
[remembered SSH credentials](environment.md#remembered-ssh-credentials)
for storage and reuse rules. Normal SSH opens do not reset root's password or
edit sshd configuration; manual root setup is documented in
[configuration](environment.md#manual-root-ssh-setup).

SSH resizes the actual PTY/channel and canonical screen; applications receive
the normal window-size change. Pure UART has no out-of-band window-size message.
Serial size setup requires a fresh idle Linux shell prompt and matching offset;
it accepts complete user/host prompts and BusyBox path prompts such as `~ #`,
`/ #`, `/etc #` and `~/work $`. The path form requires a space or tab before
`#`/`$`; login/password prompts, U-Boot and a prompt with typed input are not idle
shells. The existing two-stage setup sends the short size command before the
environment command and completes before queued browser input; baud, parity and
serial framing are unchanged. Busy applications retain the established grid.

In `manual` or `custom` probe mode, serial size setup sends no Linux commands and
returns HTTP 409 with `code=terminal-mode-disabled` and
`error=当前探测模式未启用 Linux 终端尺寸同步`. In `linux` mode, a stale offset or a
non-idle shell instead returns `code=not-idle`. `presentation=true` adjusts
boot-text display only, writes nothing to the board, and is ignored during
firmware or active programs.

## Tasks, file transfer and sharing

See [TASKS.md](../modules/tasks.md) for task submission payloads, states, pagination,
cancellation and collector-restart behavior, and
[TRANSFER_ARTIFACTS.md](../modules/file-transfer.md) for quotas/expiry. Preferred transfers
use `/api/task-start`, `/api/tasks`, `/api/task` and `/api/task-cancel`, with host
staging through `/api/artifact-create`, `/api/artifact-append`,
`/api/artifact-seal`, `/api/artifact-delete`, `/api/artifact` and
`/api/artifact-download`. Downloads include `Content-Length` and
`X-Checksum-SHA256`; verify both before publishing a local file.

For an uploader behind an MCP proxy, the proxy can keep its original Bearer.
The `prepare_direct_upload` tool uses `POST /api/artifact-upload-token` over
HTTPS with that same Bearer. Send `id` and `token_sha256` as JSON. The latter
is the lowercase SHA-256 digest of the **64 ASCII lowercase hex characters**
encoding 32 fresh random bytes generated on the uploading machine, with no
newline. Keep those characters on the uploader. The caller must own the
unfinished upload and have permission to append and seal it. Browser sessions,
observer grants and connection-only grants cannot issue these tickets.

The response contains `artifact_id`, `received`, `size`, `expires_at` (Unix
seconds) and a public `token_prefix`. Append the local secret text to that
prefix without another delimiter to form a temporary Bearer. Only send it to
the verified station HTTPS origin, with no query parameters or cookies.
It allows exactly `POST /api/artifact-append` with `id`, `offset`, `data_b64`
and `POST /api/artifact-seal` with `id` for this one upload. It cannot read
metadata, prepare an image or start a task. Each issuance replaces the previous
ticket for this file. Tickets live in memory for at most 15 minutes and are
checked against the original grant on each request. After a lost response,
check the original artifact through MCP before resuming. See the
[upload workflow](../modules/mcp.md#代理保管-mcp-令牌时直传文件).

For a completed download, `prepare_direct_download` uses
`POST /api/artifact-download-token` over HTTPS with the same `id` and
`token_sha256` fields. Use a fresh local secret for each request. Only the
original actor with board download access may delegate an available file.
The response includes `artifact_id`, `download_path`, `size`, `sha256`,
`expires_at` and `token_prefix`. Form the temporary Bearer as above.
It permits only `GET /api/artifact-download?id=<artifact_id>` with the
exact query returned in `download_path`, without cookies or redirects.
An optional `Range: bytes=<first>-<last>` selects a single inclusive range.
Check the returned `Content-Range` on a 206 response. Verify the assembled
size and digest locally. The same 15-minute maximum, credential checks
and ticket replacement rules apply. Deletion or service restart invalidates
the ticket. A ticket cannot be used at `/mcp` or to request another ticket.

`GET /api/capabilities` advertises supported `file_transfer.channels`. If the
field is absent the collector supports serial only. For `file-upload` and
`file-download`, the optional `channel` is `serial`, `adb` or `ssh`.
For `file-copy` use `source_channel` and `destination_channel` independently.
Each defaults to `serial`. These are explicit choices with no automatic fallback.
Connection grants allow serial transfers only. The two non-serial channels need
an identified board and the applicable board access.

An `adb-command` may pass `stdin_artifact` through `POST /api/task-start`.
Use a sealed upload of at most 1 MiB staged for the same board and actor.
DeckLab checks the physical serial and boot ID before starting the shell.
The task receipt records the input size and SHA-256. The command consumes
the staged input only after a confirmed zero exit code.

A leased `adb-command` may also pass `titanx` with `job_id` and `command_id`,
plus optional `case_code` and `round`. The DeckLab receipt stores those
identifiers. Use the original task, job and round to find
matching command receipts. A missing or stale connection does not authorize
replaying a command. For a new run, check that the original job has stopped,
then confirm the current board and case again and use a fresh request ID.

Low-level POST `/api/file-transfer/start`, `/api/file-transfer/chunk`,
`/api/file-transfer/batch`, `/api/file-transfer/finish` and
`/api/file-transfer/abort` remain available. They use a
transfer ID, connection ID and byte offsets; new clients should prefer tasks to
avoid coordinating serial chunks themselves. A direct transfer locks the UART.
Independent ADB and SSH command leases may coexist with that transfer. SSH host
key discovery over the UART must still wait for the transfer to finish.
Task-based transfers retain their own admission checks. Hardware task configuration and
exclusive UART ownership are documented in [HARDWARE_EXTENSIONS.md](../modules/hardware-control.md).

### Board-level flashing

The dedicated `flash` task is separate from the legacy `hardware-flash` fixed
command. It supports an automatically discovered USB download target, or an
administrator-configured binding for a registered board. Automatic discovery
does not require prior UART identification or a configuration JSON file when the
local executor is installed. Enter download mode before submitting; this flow
does not operate reset pins. UART is optional and its connection generation is
not the flash target. Other connection-bound operations keep their existing guards.

#### USB-only identification and removable media

1. Select a physical entry from `GET /api/flash-discover` after the board has entered download mode. Send its `id` and `generation` as `target_id` and `target_generation` to `POST /api/flash-target`. The owner or an all-device maintainer can probe an unidentified attachment and read its identity without a UART. For this initial read omit `serial` and `execution_lease`. Require `eeprom_identity_supported` before reading. A single-board grant still requires a verified attachment. POST the pair with `action="eeprom-read"` and a distinct `request_id`. No EEPROM write is needed. Editing also requires `eeprom_identity_write_supported` and owner permission. The loader may move to a different USB path.
2. For accepted jobs, poll `GET /api/task?id=…` until terminal. On a lost response look up the original `request_id` with the same actor. Re-probe the target pair from the read result and compare the board serial. Use the current pair plus `serial` for subsequent operations and for `GET /api/flash-capabilities`. Use the returned `binding_revision`. A controller reset or serial connection is unnecessary. No operation may fall back to a nearby UART.

   A successful K3 `eeprom-read` may include `result.priority_source` from
   EEPROM TLV `0x83` alongside `serial` and `mac`. The values `eeprom:SSD`,
   `eeprom:UFS`, `eeprom:MMC` and `eeprom:USB` describe the preferred second
   boot medium after NOR. `eeprom-unset` means the field was absent and
   `eeprom-unrecognized` means it was present with an unknown value. Older
   readers may omit this property. Always verify the write target separately.
   The owner restriction for serial and MAC edits applies to `eeprom-save`.
   K3 boot priority uses the independent `boot-priority` operation with a
   completed, editable storage inventory for the same caller and attachment.

3. For a removable SD card or USB drive inserted **into the board**, require `removable_media_supported=true`. Check `removable_media_kinds` (K1 SD, K3 SD or USB with a separate host port). POST the following read-only request to `/api/task-start`. The legacy `kind` selects the existing inventory worker. This does not create a NOR backup. Do not include system version inspection.

```json
{"kind":"nor-backup","inventory_only":true,"read_system":true,"removable":true,
 "target_id":"0123456789abcdef01234567","target_generation":"89abcdef0123456789abcdef",
 "serial":"BOARD-1","binding_revision":1,"request_id":"media-scan-01"}
```

4. Check the resulting generation and serial again. Select an exact entry in `result.storage_inventory.media[]` by its `id` and `media_id` after reviewing `kind`, `size` in bytes, `capacity_verified` and `sector_size=512`. For USB drives, the optional display hint `usb_hint` contains `VID:PID` and may append `/` and the last four serial characters. Do not send this hint as a parameter or use it as the identifier. The same inventory is exposed separately under `removable_media` in capabilities. An empty or missing list does not select any medium. For a staged local upload or a fully downloaded and prepared URL, POST to `/api/flash-plan` with the **actual** identifiers, for example

```json
{"target_id":"0123456789abcdef01234567","target_generation":"89abcdef0123456789abcdef",
 "serial":"BOARD-1","binding_revision":1,"request_id":"media-preview-01",
 "artifact_id":"abcdef0123456789abcdef01","mode":"boot-card","verify":"none",
 "target_storage":"mmc:0","media_id":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"}
```

5. Choose `boot-card` for a compatible system package or a complete boot disk image. Choose `production-card` for a package with the production FAT32 recipe. See [media and package requirements](../modules/flashing.md#用板卡制作-sd-卡或-u-盘). Readback is optional and defaults to `verify="none"` in both modes. For a full readback request `verify="required"` in the preview. Current card writers also verify all writes with `if-supported`. These modes forbid system/firmware combinations, individual partition selections, a reboot, backup options, streaming and changing verification during a write. Older components must reject these modes. Never infer a removable medium from a system-disk entry, even when its storage ID is identical.
6. Check `result.plan.ready`, `mode`, `media`, `target_storage`, `board_serial`, generation, artifact SHA-256, `verify`, `writes` and `total_bytes`. Only after explicit overwrite confirmation, POST `kind="flash"` to `/api/task-start` with the current pair, serial, binding revision, `plan_id` from this preview and a new `request_id`. Use `GET /api/flash-events` and the original task to follow progress. Cancellation may leave a partially written disk. A medium or attachment change requires a new inventory and preview.
7. A successful card task carries `result.media_result` with `mode`, `media`, `board_serial`, `target_generation`, `artifact_sha256`, `written_bytes` and `verified_bytes`. Match these to the plan and require `write_result="completed"` and both written counts equal to `total_bytes`. For `none`, require `verify_result="not-requested"` and both verified counts equal to zero. For readback, require `verify_result="verified"` and both verified counts equal to `total_bytes`. `boot_result="not-requested"` records that no reboot was requested. Remove production media before restarting. Booting from it can overwrite internal storage.

#### Flash routes

| Method and route | Parameters / behavior |
| --- | --- |
| GET `/api/flash-discover` | USB download-device discovery within the caller's scope. Returns candidate target IDs and observed target generations, without resetting or writing storage |
| POST `/api/flash-stream` | Fast media write for a detected K1/K3 target. Accepts `target_id`, `target_generation`, `url` (`.tar.gz`, `.tgz`, `.tar` or `.zip`), `system_storage`, `reset_after`, `memory_budget`, and `request_id`. Set `media` to a list containing `system`, `nor`, or both. The default is `["system"]`. The executor uses the package's corresponding GPT and MTD tables. `system_storage` can identify an explicit device such as `usb:0` and is ignored for NOR-only writes. On K1 and K3, `stream_nor_supported=true` permits NOR alone or both media from one archive. For separate OS and firmware archives use a full preview with `firmware_artifact_id`. For system writes on K1 with `k1_disk_write`, supply a verified disk ID such as `mmc:2` or omit it when the only disk has verified capacity. When writing NOR, `result.media_written` must identify every requested target, partition table and written partition. Older system-only executors may omit it. Missing required or conflicting receipts leave `flash.write_result=partial-or-unknown`. Query the original task without retrying the write. ZIP requires HTTP Range. Optional `verify_archive: true` resolves a repository digest, or an explicit `sha256` pins the expected digest. Whole-archive verification completes during the same write pass, before any requested reset. Returns a durable `flash` task with `operation: stream` |
| POST `/api/flash-stream` with `prepare_only` | For a verified K1 or K3 BootROM target advertising `stream_prepare_only`, submit the fast media options with `prepare_only: true` and the current `binding_revision`. The `stream-prepare` task starts a temporary RAM loader, rechecks the board and reads storage information without writing. If `stream_active_only` is true, use `media: ["system"]` and omit `system_storage` or use `active`. For system media K1 records a read-only physical list in `flash.storage_inventory`. With `k1_disk_write`, verify that `result.stream_preparation.system_storage` matches the selected physical disk. A list alone cannot identify the legacy active disk. Review `result.stream_preparation` and explicitly confirm a separate request with a fresh `request_id`, the returned `target_generation`, serial and sealed options, and `prepared_stream_from` set to the preparation task ID. K1 rechecks the list before dispatch for system media. NOR alone requires no disk inventory. Recover a lost reply by looking up the original request ID |
| POST `/api/flash-stream` with `builtin_layout_from` | Retry a legacy tar fast flash whose `flash.builtin_layout.choices` lists layouts for all media selected from the same image. Submit the original task ID, the same `target_id` and `target_generation`, and a fresh `request_id`. Set `builtin_layout_sha256` to a listed choice, or omit it to use `recommended_sha256` when available. The retry inherits the image URL, selected media, target disk, and reset behavior. A successful retry reports `layout_source: builtin` and `verify_result: pinned-archive` |

Fast flash reports compressed archive bytes in `progress.stream.read` and confirmed
partition bytes in `progress.stream.write`. The write sample includes
`bytes_per_second` once a rate can be measured.
| POST `/api/flash-calibrate` | Web owner only. Measurement for a detected K3 target with `target_id`, `target_generation`, `request_id` and optional `system_storage`. The default measures USB and RAM. Set `measure_write: true` to read up to 128 MiB, write the same bytes back and compare a second read. Returns a durable `flash` task with `operation: calibrate`. Its `flash.configuration` holds the measured rates and the tuning used by later flashes of this USB port. An unconfirmed write retains the selected USB and board reservations until human recovery. `action: forget` removes this port's configuration and returns the one now in effect. `GET /api/flash-capabilities` reports `calibrate_supported` and `flash_configuration` |
| POST `/api/flash-target` | Select `target_id` and expected `target_generation`; reads supported device identity/layout information and rejects a changed or ambiguous target. A board-scoped agent needs an already identified target for its board and the matching execution lease if the board is occupied |
| GET `/api/flash-capabilities` | `key`, expected `serial`; configured execution location, supported modes and ready artifacts. With `resolve_target=1`, refresh USB presence and return `automatic_target` for the uniquely identified download target of this board. No reset, USB identity probe or storage write |
| POST `/api/image-prepare` | Prepare a controller-cached image without a connected board. An owner can select a cached image. Single-board and all-device maintainers can prepare artifacts owned by their current grant. The `image-prepare` task reports extraction, payload checks and filesystem metadata. After a collector restart, poll the original task while `image_recovery_pending` is true. If the station verified worker exit and admitted a single retry of the stored package, follow `flash.recovery_confirmation.retry_task_id` and check the new task’s `flash.retry_of`. The original remains `interrupted`. Manual release does not start a retry. |
| POST `/api/image-workspace` | Owner access to controller images. The primary Web user can inspect storage with `usage` and confirm cache cleanup with `clear-cache`. `directories` lists local sources. `import` with `path` and `request_id` queues a directory or an archive. Keep the original archive in place and unchanged. The station verifies and references it without making a second copy. For RAM boot, `import-archive` accepts only archives and skips flash preparation (`result.preparation_task` is null). Use `result.artifact.id` for subsequent operations. After a lost reply, call `import-status` with the original path and request ID. Add `archive_only=true` to this lookup if the original action was `import-archive`. |
| POST `/api/flash-plan` | Supply `artifact_id`, `mode` (`full`, `partitions`, `boot-card` or `production-card`), `binding_revision`, `verify`, and optional `reset_after`, `selections` or `target_storage`. Full mode can include `firmware_artifact_id` for an accompanying package or `firmware_table` for a NOR table in the main archive. A BootROM preview can take `loader_source` from the target capabilities. Go stations require owner access, `target_id`, `target_generation` and a stable `request_id`. The response is HTTP 202 with a durable `flash-preview` task. Poll the original `/api/task` for `result.plan` or cancel via `/api/task-cancel`. Identical submissions return the original task. Changed input with the same ID is rejected. Legacy fixed board bindings use `key` and `serial`, and can return a synchronous plan when the request ID is omitted |
| GET `/api/flash-events` | Task `id` and nonnegative `after` event cursor. Optional `serial` or `target_id` filters the recorded task. Returns bounded events and flash details under the task's original access scope. Set `include_task=1` to include `task_id`, `state`, `outcome` and `error` from the same receipt. Continue with `after=next_after` and check `truncated_before` for gaps. |
| POST `/api/flash-selection` | For the same task in `awaiting-selection`, `id`, `layout_digest` and `selections` with `preview=true` return a preview; optional boolean `reset_after` is sealed with this preview; a storage workspace can also choose `verify=none|if-supported|required`; submit its `plan_id` and unique `request_id` to continue |
| POST `/api/flash-recovery` | Human-only recovery receipt: `key`, `serial`, task `id`, expected `attempt_id`, nonempty `reason` and `confirm_stopped=true`; releases recovery resources after the operator verifies the original executor stopped |
| POST `/api/task-start`, `kind=flash` | `key`, `serial`, `plan_id`, `binding_revision` and unique `request_id`; creates or retrieves the same durable task |
| POST `/api/task-start`, `kind=nor-backup` | Human-only K3 NOR workspace: `target_id`, `target_generation`, `binding_revision` and unique `request_id`; no image or write scope. Loads pinned RAM materials, backs up the entire NOR, then waits for selection in the same `flash` task |

Use `list` to obtain the current workspace revision and member paths.
Single-board and all-device maintainers can list, read, edit, fork and select partition tables
for uploads owned by the current grant and board. Replacement files and any
source partition table must also belong to that grant. Each edit creates a new
artifact under the same grant. Workspace listings use relative member paths and
omit the host directory. Browsing or importing host directories requires the
owner credential.
`read` accepts the artifact ID, revision, and relative member path and returns
up to 1 MiB of UTF-8 text. No filename extension is required. A stale revision
returns 409, an oversized file returns 413, and invalid UTF-8 or binary control
bytes such as NUL return 415.
`save` takes text, `replace` takes the ID of a sealed replacement from `stage`, and
`fork` takes the workspace ID and revision. Each edit returns an image preparation task.
On collectors advertising `features.image_workspace_edit_lookup`, add `lookup_only: true`
to the original edit payload to read its task. The collector checks the original workspace
and input digest and returns HTTP 200 for a match. A lookup never starts an edit.

Go 工位支持通过 `POST /api/flash-selection` 的 `action=boot-priority` 修改 K3 的优先启动介质。`id` 指向已完成的设备存储读取任务，`target_generation` 使用该任务结果所给的连接代号。`expected` 和 `value` 使用 `SSD`、`UFS`、`MMC` 或 `USB`，原值为空时 `expected` 使用 `-`。返回 202 及独立修改任务，相同 `request_id` 和内容返回原任务。通过 `GET /api/task` 查看回读和执行状态。

当原刷机任务允许停止回读且正在校验时，任务的发起者可提交 `action=skip-verification`，传入原任务的 `id`、`target_id` 和当前有效的 `target_generation`。单板和全设备维护者使用发起任务时的授权。响应返回原任务，最终校验状态以该任务的 `verify_result` 为准。

For the normal and URL disk pickers, `kind=nor-backup` accepts `read_system: true` and
`inventory_only: true` from the owner or authorized board maintainer. The same preparation checks the USB board
and, when required, loads the RAM environment. The task completes with the disk
list in `flash.storage_inventory` and the accepted USB generation in
`result.target_generation`. Set `include_versions: true` together with
`inventory_only: true` to sample filesystem and system-version metadata.
Both variants skip the NOR backup, release the target when the read ends, and
do not wait for a write selection.

NOR workspaces expose `flash.nor_before` and `flash.nor_after` with scoped download
artifact IDs and bounded partition content metadata. Versions are embedded fields
or component banners; build timestamps are not firmware versions. Environment values
are opaque. The immutable executor plan is unchanged by `payload_metadata` sidecars.
The Web UI defaults to selected partitions and required readback in this workflow.
`readback_bytes` counts all returned bytes; `verified_bytes` counts exact padded
payload bytes and bytes outside the selected partition capacities. Selected tails
remain in the readback file without an invented expected value.

The same task stops in `awaiting-selection` before any storage write. Uploads and
URL imports may include its `task_id` plus the **original** target generation, even
when the task loaded a new RAM USB generation. The collector checks the waiting task
and lease before accepting host-side imports. Preview with `/api/flash-selection`,
then confirm its fixed `plan_id` in the original task. Cancelling preparation keeps
the completed backup. `flash.request_id` comes from the durable request table and
allows recovery of an uncertain submission without replaying it.

For automatically discovered devices, `target_id` and `target_generation`
replace the configured board's `key`/`serial` scope in capability, artifact
creation, plan and task requests. The caller cannot supply a USB path or turn a
target ID into an arbitrary board identity. A reliable, unconflicted serial can
associate the target with its existing board; otherwise task history retains a
USB target and no invented serial or UART connection. Target-specific task/event
queries use `target_id` and the original task ID. Human callers may use automatic
targets; agent grants do not gain access by guessing their target IDs.

An integration that already knows the board can pass `resolve_target=1` with
its board key and serial. `automatic_target` contains the verified serial, USB
target ID and connection generation, or `null` if no unique supported target is
currently identified. Use those target fields in the existing target-scoped
requests. The top-level `supported` describes the fixed configuration.
The lookup only refreshes USB enumeration. Start active detection through
`hardware-enter-download` with `resolve_flash_target=true` and the authorization
required by the station coordinator. Use board-scoped or owner authorization
for the read-only lookup.

Detection checks the last verified USB socket first. If one new download
device appears on a different path, DeckLab accepts it only after a unique
serial console echo from the original board. A BootROM target still needs an
EEPROM serial readback before flashing.

Automatic partition capabilities require reliable live GPT/layout and target
partition-size checks. Raw full-disk capability additionally requires an
independently verified storage capacity and supported whole-disk target; a GPT
backup location or the sum of partition sizes is not evidence of device capacity.

A detected SpacemiT K1/K3 BootROM may report `preparable=true` and
`can_prepare_from_image=true` before a live layout is available. The caller can
upload a standard flashing package and preview its fixed loader preparation;
only the submitted task loads the verified package members. Loader paths and the
derived execution profile remain private. The task retains its original USB
target/generation snapshot while accepting its bounded, verified loader-mode
transition on the same physical socket. Selection and continuation submit that
original task snapshot; clients do not start another flash task or switch to an
unrelated newly enumerated device. Storage writes require the final live layout
and a separately previewed partition selection.

While that original task is `awaiting-selection`, `/api/artifact-create` may
include its `task_id` together with the original `target_id` and
`target_generation`. This stages an additional payload under the task's approved
USB transition; it does not create another task or load the temporary environment
again. Normal uploads keep their current-generation checks.

Partition selections contain `storage`, `partition` and `artifact_id`. Storage
and partition together identify a destination; two disks may have the same
partition name. A partition plan retains `write_layout=false`. Preview shows
all writes, sizes and SHA-256 values. Missing reliable target layout, unsupported
raw disk handling, capacity mismatch or required verification prevents writing.
No request accepts an executable, command arguments or an arbitrary host path.
For a full system image, `target_storage` can specify a physical disk ID.
For a full package this selects the OS disk and leaves the firmware scope intact.
A Go station also accepts `target_storage=auto` in a full preview. For K3 it
matches the EEPROM second-stage boot medium to the live disk inventory and
checks capacity and the loader's default disk. If the boot priority is unavailable,
only a single verified default disk qualifies. With `k1_disk_write=true`, a K1 full
preview accepts a verified physical ID in `target_storage` and uses the built-in
loader. Match both `target_storage` and `physical_storage` in the returned plan.
On a live K1 disk loader, `auto` requires a single disk with verified capacity.
A K1 BootROM preview without a physical ID uses the ordinary loader's active medium.
The preview returns `result.plan.storage_selection` with `storage` and `source`
(for example `nvme:0` and `eeprom:SSD`) when `auto` is requested. The Web
picker can also resolve a live K3 inventory first and submit the exact
physical ID for review. Other sources include `eeprom:UFS`,
`eeprom:MMC`, `eeprom:USB`, `single` and `loader`. Omit `target_storage` to keep
the existing interactive selection behavior. A failed preview can report
`flash.error_code` on its task, with `system-disk-selection-required`,
`system-disk-unavailable`, `capacity-mismatch`, `verify-unavailable` or
`target-changed`. Check the original task before attempting recovery.
When inspection requires a temporary loader, the preview marks preparation as
pending; only the submitted task may load it. A partition task without a final
selection waits for up to ten minutes after reading the real layout. Preview
and commit refer to that same layout digest and task; they do not repeat loader
preparation. Missing or changed layout rejects the selection before writing.

Keep a submission's `request_id` when its response is lost. Reusing it with the
same input retrieves the original task; different input is rejected. Poll the
existing task and event cursor after a page reload. Closing a page does not stop
execution. Query and cancellation use the ordinary task endpoints and actor
scope. Cancellation may leave a partially written target. Write, verification
and boot results are recorded separately; writing does not prove that an
operating system booted. A restart never replays the write, and uncertain process
cleanup keeps the board reserved for recovery.
An inspection process with uncertain cleanup also creates a failed
`flash-inspect` record with `recovery_required=true`; the failed preview response
includes its `task_id`. Query it without retrying the inspection. Recovery
confirmation records the operator's check, keeps the original task result and
state, and does not retry, resume or declare the image successfully written.

All low-level transfer POSTs include `key`, expected `serial`, `actor`, optional
human `client_id` and the current `connection_id`. They return HTTP 200 plus
`ok=true` on success; the transfer ID is separate from a background task ID.

| Suffix under `/api/file-transfer/` | Additional fields / response |
| --- | --- |
| `start` | `direction=upload` or `download`, absolute board `path`, upload `size` (nonnegative integer), optional `overwrite=true`; returns `id`, `size`, `offset=0`, `chunk_size`, `batch_size`, `gzip_available` and download `sha256` |
| `chunk` | `id`, exact integer `offset`, upload `data_b64`; download returns `data_b64`; response `offset` is committed end and `bytes` is this chunk's length |
| `batch` | Upload only: `id`, exact integer `offset`, `data_b64`; bounded by returned batch size and terminal input-line limits |
| `finish` | `id`; requires complete data, verifies integrity and commits an upload; returns `path`, `size`, `sha256`, `direction` |
| `abort` | `id`; releases the operation and attempts remote temporary-file cleanup; returns `aborted=true` |

Use the chunk and batch sizes from each `start` response. A minimal serial
shell may require smaller uploads using `printf`. If `sha256sum` is missing,
the workstation verifies SHA-256 by reading back the file over the same serial
connection. This adds transfer time. The API still uses `data_b64`.

Offsets advance only on successful responses. Do not blindly replay a chunk
whose response was lost; this protocol is not the host artifact append protocol.
An idle low-level transfer expires after ten minutes. Compressed data and framed
shell commands are handled internally; API `data_b64` represents original bytes.
Uploads may require smaller chunks when encoded commands exceed the board's
terminal line limit. Task-based clients handle this adaptation automatically.

## Browser device assistant

`GET /api/device-agent` returns `available`, `configured`, `url`, and
the model readiness `runtime` state. `POST /api/device-agent/config`
accepts a model service `url` and `key`. A blank `key` retains the credential
only for the same HTTPS origin. Responses never include the API key.
When status includes `model_url_guard=true`, clients can supply the last
saved URL as `expected_url`. A different saved URL returns HTTP 409 with
`code="model-endpoint-changed"` and leaves the saved settings intact.
New clients pass the latest `config_revision` as `expected_revision` and a
fresh 32-character lowercase hexadecimal `request_id` when saving. The
revision also changes when only the key is changed. A stale revision returns
HTTP 409. A successful save uses the request ID as the new `config_revision`.
If the reply is lost, GET the current status and check that revision before
submitting anything again. The revision contains no key material.
These endpoints require the main Web credential, or loopback access on an
instance that has no access credential set. A maintainer — a named Web
invitation with the maintainer role, a device-scope maintenance grant, or a
center maintenance allocation — may read readiness (`available`, `configured`,
`runtime`) but not `url`; the reply then reports `can_configure=false`.
Model and runtime configuration (`POST /api/device-agent/config` and
`/api/device-agent/runtime`) stay with the main Web credential.

Read tool availability separately from model readiness. On macOS
`desktop_available=false` means the bundled desktop components are missing.
Send `desktop=none` in that case. `visual_cases` indicates whether the caller
can request graphical runs with the installed components. It does not check
the selected board or its desktop settings. Older workers may omit these
fields. Keep `allow_visual_cases` off for callers with `can_configure=false`.
Board commands, terminal observation and the case assistant use their own
`board_commands`, `terminal_observe` and `case_tools` flags.

`POST /api/device-agent/runtime` refreshes the saved model readiness status for
older clients. It requires primary Web access and an empty JSON object.

The browser can send `browser_execution: true` to `POST /api/device-agent` to
begin a turn without calling the model. An accepted request returns
`browser_step`, `browser_method`, and a transient `browser_token`. Use
`POST /api/device-agent/step` with `request_id`, `step`, `method`, and `token`
to perform the next step. Repeating the same
step returns the original receipt without re-executing a tool. The final
response contains the archived answer.
`POST /api/device-agent/check` checks the configured model with a generated
image and one expected tool call. The main Web credential may send an empty
JSON object. A device grant supplies its `key` and current `connection_id`.
The reply reports `ready`, `runtime`, `answer` and a sanitized `model_error`
on model failure. The check sends no board content and needs no execution lease.
The MCP tool `check_board_visual_agent` exposes the same check for automation.

`POST /api/device-agent` accepts a `message` and optional `key`, `connection_id`
and `share_serial`. It returns `answer` and the tools called during this turn.
With `share_serial=true`, the exact selected connection may contribute up to
4 KiB of recent serial output to the configured model. Device inventory is
available through a tool. Maintainers must include an authorized board's
`key` and current `connection_id`.

Send a 32-character lowercase hexadecimal `chat_id` and `request_id` to
continue a Web chat and identify one turn. Repeating the same request returns its
existing state. Reusing the ID with changed content, device connection or tool
permissions returns HTTP 409. Further messages in a board chat use the same physical board,
with its current connection. A fresh Web chat can omit both identifiers.
Set `stream_answer: true` on a Web chat to receive updates in the saved turn's
`answer` while its `state` is `running`. The final answer replaces the preview.
Providers that only return a complete reply can still be used.

Ordinary chats allow up to 16 tool calls per turn. The time limit is 180 seconds
for browser steps and 120 seconds for a synchronous request. At the tool limit,
or when at most 30 seconds remain, the assistant requests a final answer
without tools. Pending actions that have yet to start are withheld. The
case assistant and graphical assertions keep their own limits.

To follow up after a failed or interrupted turn, read its original receipt first.
Send a new `request_id` in the same chat. Web chats include up to six previous
turns for that principal and board. A failed or interrupted turn contributes
the question and a bounded summary of recorded steps in place of a final
answer. A step without a result has an unknown outcome. The summary omits
command text, output, screenshots and partial model text. A new turn uses its
own tool permissions and does not replay the interrupted turn.

An owner can select the case assistant for a browser turn when
`case_tools` is advertised. Set `allow_case_tools:true`,
`browser_execution:true`, `desktop:"none"`, the board key and its current
`connection_id`. Do not combine this with terminal sharing, unrestricted
commands, a desktop assertion or direct desktop access. Reads use the
owner's current board scope. Every save, local start, shared definition,
script submission or review request requires a separate browser decision.
When `case_approval` is present, show the owner its exact target and
arguments. Continue on `POST /api/device-agent/step` with the original
request, step, token and method, `allow_case_tools:true` and the matching
`case_approval_id`. Add `decline_case:true` to decline. Never generate an
approval ID or treat a lost reply as a new operation. To rejoin an existing
turn after refresh, repeat its input with the same chat and request IDs and
`resume_only:true`. An expired turn cannot be restarted by this read.
The saved events retain identifiers and status, including script verification,
merge and synchronization, without storing approval arguments in the trace.

For an owner or maintainer chat, set `allow_board_commands: true` with the
selected board's `key` and current `connection_id`. A maintainer's turn is
checked against the grant's board on every tool call and is recorded under the
invited member, never the owner. The assistant can submit a shell command on
that identified board through the collector and return its channel, exit code,
output and session or task ID. Assistant ADB commands run in a shared terminal
visible in the normal ADB tab and its session archive. Automatic selection tries SSH, ADB, then serial when
the prior attempt is confirmed to have issued no command. An unknown outcome
is reported using the original session, task or request ID. Diagnostic grants and
graphical test executors do not receive this tool.
The owner Web sidebar enables supported tools by default on an identified board,
including commands, recent serial output, desktop interaction and graphical runs.
Each may be disabled for an individual message.
When the assistant reports `port_commands: true`, an owner, named workstation
maintainer or all-device maintainer can set `allow_board_commands: true` for
the current `key` and `connection_id` of a live `management_mode: "port"`
attachment. This opt-in resets after each sidebar message. Only single-line
serial commands (up to 2048 UTF-8 bytes plus an appended CR) are available.
There is no automatic login, terminal takeover, SSH, ADB, desktop or case access.
An `acknowledged` receipt reports `written` bytes. Check the terminal for
execution results or set `share_serial: true` to allow the assistant to read
them. An unknown write blocks further input for that turn. Reconnects invalidate
the selection. Unidentified ports in board mode remain ineligible.

Set `share_terminal: true` to let the owner assistant read recent output from an
identified board's live ADB or SSH terminal. This setting also works with board
commands disabled. The owner Web sidebar enables terminal observation for an
identified board. While another operator controls input, the assistant can read
recent serial, ADB, or SSH output and check who controls the session. A pending
command stays unsent while control is held elsewhere. An authorized assistant can
explicitly claim terminal input when the user's task requires it and release
its own claim to return input to the original operator.

`GET /api/device-agent/chats` lists Web chats, delegated diagnostic turns and
graphical test runs for the current DeckLab instance. Use `q` to filter titles
or target names and `source` (`web`, `visual`, or `diagnostics`) to filter by role.
Pass the returned `next` as `before` for the next page.
With `chat_id` the endpoint returns conversation turns and tool events, including
while a turn runs. Pass `previous` as `before` for earlier messages in that
conversation. Supply both `chat_id` and `turn_id` to read one turn independently
of its position in the history. These records require the main Web credential; a maintainer reads only the
chats it started, and the archive still lists every chat for the owner. The
records contain prompts, answers and redacted tool receipts, and exclude raw tool
responses, image bytes and typed input. A step can include `decision`, a
short description supplied by the executing model. A saved capture advertises
`replay_frame` and the original dimensions. The `frame_id` on an input receipt
identifies the exact capture from which the coordinates were chosen.
`GET /api/device-agent/frame?chat_id=…&turn_id=…&frame_id=…` returns the saved
PNG with the same owner authorization. Each turn can retain up to 24 MiB of
PNG data. Older steps and captures beyond the limit may lack replay frames.
With `format=json` the same route returns the original PNG as `png_base64` and
the chat, turn and frame identifiers. Web reads the archive directly. If a
graphical suite's saved record still says `running`, Web checks the same
conversation or turn with the separate Agent. If it is unreachable, reopen
the original conversation after recovery. Both conversation and single-turn
responses include `visual_run_state` for a graphical suite, and each turn includes
`recorded_frames` when the suite saved captures for it. When an interrupted
suite left an unfinished turn, the response reports the turn as interrupted
and preserves its partial answer and execution receipts.
Each model exchange also records its duration and completion or failure. A
failed exchange reports the transport failure or upstream HTTP status with
fixed guidance. Upstream error bodies and credentials are excluded.

`desktop` defaults to `none`. With `observe` or `interact`, the request pins an
online board's `key` and `connection_id` and uses its configured Agent-enabled
desktop. `observe` can share screenshots with the configured model.
`interact` can also send clicks and named keys against the latest screenshot.
Input traces include the original `request_id` and task `id` when known.
For an owner turn dedicated to a registered graphical run, set
`allow_visual_cases=true` with `desktop=none` and the identified board's current
`key` and `connection_id`. DeckLab starts the same background run used by the
case library and external MCP. The assistant turn records the returned run ID.
Optional `assertion` (up to 2000 characters) turns either desktop mode into a
graphical test with `verdict` equal to `PASS`, `FAIL`, or `INCONCLUSIVE`.
The verdict requires a screenshot after the last input, if any. Interactive
tests also require a confirmed input. Desktop runs report
`desktop_cleanup_confirmed` once a session grant was issued.
The graphical test runner receives only the selected desktop's tools and a
verdict tool. Each graphical run has a separate, read-only archive.

`POST /api/board-agent` delegates a diagnostic turn to the same assistant. Use
a device-scoped bearer grant and the selected board's current `key` and
`connection_id`. Send `message` and optionally `share_serial` (default `false`).
The assistant sees that board only. This route uses cached device status and,
when shared, recent UART output. It returns `answer` and `tools`.

`POST /api/board-visual-test` runs the same visual assertion from a scheduled
job. It requires a device-scoped bearer grant, the board's current `key` and
`connection_id`, and the `execution_lease` from a successful board-scope
`/api/input-claim`. Send `message`, `assertion` and `desktop` (`observe` or
`interact`). DeckLab holds a separate desktop session for the round and
checks the occupation before each screenshot and input. The response contains
the verdict, tool receipts and desktop cleanup status. The caller retains
responsibility for releasing the occupation at the end of the job.
For `desktop: "interact"`, an optional `input_limits` object names the tools
this turn can use and the maximum number of requests for each tool. For
example, `{"click_desktop":1,"press_desktop_key":1}` permits one click and one
key request. Values are integers from 1 to 20. Omitted input tools are
unavailable. Screenshots remain available, and the input limits and rejected
requests appear in the run history. The Streamable HTTP tool
`run_board_visual_test` accepts the same object.
Set `initial_setup: true` to require the GNOME initial-setup desktop verified
over USB. This uses the board's existing Agent desktop authorization, obtains
temporary connection settings from the verified board, and rejects other login
stages. The saved desktop connection stays available for tests after login.
To archive consecutive cases as one conversation, reuse a fresh 32-character
lowercase hexadecimal `chat_id` for the batch. The first request may set
`run_title`. DeckLab accepts later cases only from the same board and device
grant. Each visual case starts with fresh model conversation history. Its
response includes the configured model and image reference in `agent_runtime`.
For live tracking or recovery after a lost response, also send a unique
32-character lowercase hexadecimal `request_id` for each new case. It
becomes the response's `turn_id`. Once registered, a second submission with
that ID returns a conflict. Use the read endpoint to reconcile the first
submission before starting another test.
When the model request fails, the result includes `model_error.code`, with
values `timeout`, `dns`, `tls`, `connection`, `proxy-config`, `invalid-response`, or `http`.
An `http` error includes the provider's numeric status in
`model_error.http_status`. This lets a batch detect a common provider failure
before retrying additional cases.
If the local runtime remains unavailable after a short readiness wait, the
result contains `runtime_error` and confirms that no desktop session was opened.
A caller that requests `include_screenshot=true` receives `screenshot.frame`
and `screenshot.png_base64` for the latest capture, when available. Input
invalidates the preceding capture as the final image. The response can also
include up to four input observations in `screenshots_before_input`, with at
most 6 MiB of aggregate Base64 data for those observations. Each input trace
includes the associated `frame_id` and action. Named keys and key combinations
can appear in receipts. Typed text and individual printable keys are omitted.
Execution requires the board and execution lease throughout.
The broker uses the private collector routes `/api/desktop/reserved-open`,
`/api/desktop/reserved-frame`, `/api/desktop/reserved-input`, and
`/api/desktop/reserved-close` for the original round's session. The close
route can clean up that session after a board disconnects. These routes are
accessible only through the private collector connection.

The dedicated first-user flow also uses the private collector route
`/api/desktop/reserved-initial-user` for the original reserved setup session.
The collector verifies the board, connection, boot, run, lease and phase.
Web requests, MCP tools and ordinary desktop input cannot call this route.
Creation has no model turn and does not archive credential fields or images.

To read live progress or review an ad-hoc test afterward, call
`GET /api/board-visual-test` with its original `chat_id` and `turn_id`.
Use the same device grant that submitted the test. If the POST response was
lost, pass its `request_id` as `turn_id`. The reply contains the turn state,
timing, model and tool events, input receipts, available frames, and final
verdict when recorded. Use a returned `frame_id` to read the original PNG as
Base64 JSON or add `format=png` for binary PNG. The board may be offline and
the execution lease may already have been released.

The MCP tools `diagnose_board`, `run_board_visual_test`, and
`get_board_visual_test` use these routes.
`diagnose_board` and `run_board_visual_test` need the current `connection_id`
from `list_devices`. For a graphical test,
use `claim_board` in the same MCP service or supply the job's existing lease
proof. The tool defaults to `observe`. Use `interact` for authorized input.

If an older request without a known turn ID lost its response, inspect the
board's current desktop and task receipts before deciding whether to run it again.

Example graphical test body. Get the board key and current connection from
`GET /api/devices`.

```json
{
  "message": "Open the settings menu and inspect the page title.",
  "assertion": "The settings screen displays the Network tab.",
  "key": "board-example",
  "connection_id": "current-connection-id",
  "desktop": "interact"
}
```

### Registered graphical cases

`GET /api/visual-case-catalog` returns the registered `gui_checks` and their
revision. The station loads `visual-cases.json` from its runtime data directory,
then checks the Linux system configuration folder and the installer catalogue.
A retained catalogue without a `release_plan` uses the packaged index only when
the entire catalogue matches the bundle after resolving legacy login actions.
Local edits and explicit indexes take priority. A malformed explicit index
stops execution. This lookup never rewrites the catalogue.

On macOS, `desktop_available=false` on the catalogue or a TitanX graphical
case detail means the bundled desktop worker is unavailable. The station
rejects new graphical runs and their plan previews. Existing receipts remain
readable. Protocol flags such as `desktop_usb_supported` and the board's
`desktop_access` policy do not confirm that a worker is installed or a USB
device is connected. Older stations can omit `desktop_available`.

Each case has a unique `id` for selection and archived evidence. Each case with
`session: "login"` must also declare its GNOME action in `login_action`.
Setup and desktop cases omit this field.

| `login_action` | What the runner verifies |
| --- | --- |
| `reject-password` | GDM rejects an incorrect password and leaves the greeter active. |
| `sign-in` | The configured test account signs in and reaches an active desktop. |
| `lock-unlock` | The session locks, then the test account unlocks the same desktop. |
| `logout-login` | The account logs out and signs in to a new session. |

The group runs these actions in table order before running desktop cases.
Organizations can keep their existing case IDs when adding `login_action` to their catalogue.

The catalogue includes station-managed custom desktop cases. `POST /api/visual-case-definition`
is private Web access. `action=draft` accepts `description` and optional current
`title`, `steps` and `assertion` in a `current` object. `action=save` saves the three
reviewed fields. For a multi-step custom case the Web editor or MCP client submits `title`
and `step_pairs` in place of the two text fields. Each of the 2–16 entries
requires a non-empty `command` and `expected`. The catalogue preserves the
pairs and supplies numbered `steps` and `assertion` text for the runner
(2,000 characters per field including numbering and newlines). Existing
unstructured text stays intact. The whole case has one input budget and
one verdict. Set `desktop` to `observe` for screenshot-only execution, or
`interact` for desktop input. With `interact`, an `input_limits` object grants
only its listed inputs with 1 to 20 uses each. Explicit `interact` with omitted or
null `input_limits` grants all desktop inputs. With no policy fields, creation
defaults to `observe` and editing keeps the saved policy. A registered
interactive case can declare limits in `visual-cases.json` that cover any
declared `required_inputs`. The owner-only
Streamable HTTP tool `save_visual_case` accepts the same definitions and policies.
Edits replace the whole definition. Sending only the legacy text fields with the
title replaces a structured definition with a single unstructured case.
Include `case_id` and `version` to update a custom case. Custom cases
run by exact ID and do not alter the bundled release groups.
`POST /api/visual-case-run` starts a background run under a board occupation.
Send the board `key` and current `connection_id`, the catalogue `revision`,
the `stage` (`setup`, `desktop`, `login`, `login-desktop`, or `post-setup`), and a new lowercase hexadecimal
32-character `run_id`. Omit `case_id` to select the entire stage except for `login-desktop`.

For disposable Debian GNOME images, the catalogue exposes `test_user` to
the owner and board maintainers. Start a login or login-and-desktop run
with the matching board's login account revision. The runner checks the
current boot over USB. It reuses a verified setup on this boot or runs the
system wizard once if no users exist. A previously installed account alone
does not qualify, even with the same name. Read `test_setup.run_id` with
the original run endpoint to inspect creation independently of the test.
The first user has the administrator role granted by the image. Keep
these images isolated and reimage them before everyday use.

To create the user separately after the four setup checks, the owner or
a maintainer can request `stage="initial-user"`. Check
`initial_user_supported` on the catalogue and `can_start_initial_user` on the
selected board's login account. Include the current board key, connection,
catalogue revision and fresh run ID as above, plus `desktop_transport="usb"`,
`boot_id` (the current lowercase UUID) and `login_account_revision`. Do not
include a case, account details, input text or a lease. This operation uses
the board's initial setup wizard and the station's fixed test profile.
Running the setup checks alone never creates a user. Ordinary device
grants and the device assistant cannot start this stage.

Retrieve the same run even if the connection closes. A true
`initial_user.submission_started` means that the wizard could have saved
the account already. Require a completed run with `initial_user.login_ready`,
the same boot and connection, verified account and administrator status, a
closed wizard, empty desktop, confirmed cleanup and matching lease return.
Use `initial_user_run_id` on every visual step of one continuous USB login
or desktop group on that board. Check the binding in preview, the parent
report and each child run. Only the last child reports
`initial_user_desktop_exit`. Require `empty_confirmed=true` and state
`logged_out` or `already_empty` before starting the next group.

The station owner can also select `team-desktop` or `team-login-desktop`
to run a reviewed personal TitanX graphical case locally. Both require the
current local catalogue `revision`, `case_id` in the form `TX-42` (the
decimal team case ID with a `TX-` prefix), and `visual_sha256` from the
board-scoped team detail. The login variant also requires
`login_account_revision`. The station re-reads the case on that attachment,
checks its digest and runs one round without creating a remote plan or
editing the local catalogue. The receipt includes the snapshot in `team_case`,
the original digest, a separate result per step, and the final
`team_verdict`. An unsuccessful step stops later steps. Use
`team_stopped_at` when present and check both `desktop_cleanup_confirmed`
and `lease_released`. History counts `team_completed` and `team_total`
exclude the optional login.

The station owner can set `preferred_app` for a single desktop case
with or without login, including either team stage. Use an application
name of up to 80 characters. Omit it to follow the case as written.
The local model uses the name only when the definition leaves the
application unspecified. The name belongs to the run identity, receipt
and history. It leaves the case definition and digest unchanged.
Check screenshots to confirm which application actually ran.
Older team clients may still send `preferred_browser` on its own.

An existing device-granted scheduler can pass its `execution_lease` for one
desktop case. The runner verifies and reuses that proof. The scheduler owns release
and can resume it after a terminal response with `lease_reusable=true`.
Set `camera_test_card=true` only after confirming that the camera is connected
and aimed solely at the test card. A desktop case with a media sample uses the
catalogue's `media_test_user`, the account's live GNOME session, and the pinned
samples installed on the station. Preparation checks the original files,
uploads missing samples, and compares the board's SHA-256 readback before
the Agent uses a sample. The run records these operations under `media`.
If the first read-only ADB request is rejected before execution, preparation
can use UART on the same board and lease. The receipt records the boot ID and
command transport. Unknown command results keep the original lease for review.
`GET /api/visual-case-run?run_id=…` reads the original run. Use the same ID
after a transport error. Results record requirements, case definitions, model,
verdicts, screenshot references, and the board release outcome. The runner
archives Agent cases in one chat using the run ID. Prerequisite-dependent
cases report `INCONCLUSIVE` when their runner or hardware is unavailable.
Private Web clients can use `GET /api/visual-case-run?serial=…` for the board's
history and pass the returned `next` value as `before` for older results.
`GET /api/visual-case-screenshot?run_id=…&case_id=…` returns the final PNG
with the same authorization as the run. The owner and the device grant that
started a run can read that run.
Add `before=1` through `before=4` to fetch a frame recorded before input.
The case's `input_observations` array identifies the available frames.
The saved position starts at 1. For reviewed volume steps, the optional
`input_index` on an observation and its input event identifies the original
input within the step. The two drag frames take priority over navigation
within the same four-image, 6 MiB Base64 limit. For example, if the saved
inputs are 1, 2, 8 and 9, use `before=4` for the image before input 9.
Older records without `input_index` retain their original ordering.

`GET /api/visual-case-replay?run_id=…&case_id=…` returns the case instructions,
assertion, result and ordered execution steps. Supply `frame_id` for one
archived PNG as `png_base64` plus its dimensions and ID. The `frames` map
lists the available image IDs. For existing runs, DeckLab reuses retained
evidence when its frame ID matches. The MCP tool
`get_visual_case_replay` returns the same step data and sends a requested
PNG as image content. The primary credential and device-scoped grants for the
recorded board can review a registered case, including runs started in the
Web UI. Steps and frames are readable as the runner saves them, including
evidence saved before an interruption. The case result appears after the
runner saves it. This endpoint only reads stored data.
With `format=png` and an image selection, the HTTP endpoint returns the archived PNG directly.
Use `recorded=1` for the saved final image, `recorded=1&before=1` through `before=4` for
an input observation, or `recorded=1&frame_id=…` for a saved result frame ID.
The MCP equivalents are `recorded=true`, `before_input`, and `frame_id`.

For the reviewed playback check, `results[i].video_comparison.previous` and
`current` refer to two consecutive captures from the same step and desktop
session. Each contains `replay_frame`, the one-based replay `index`, the tool
`step` and its `at` timestamp in milliseconds. Use `frame_id` with each
`replay_frame` and omit `recorded`. The optional `previous_ms` and `current_ms`
are the model's readings of the embedded video timer. Read the verdict
separately. On a refined volume return drag, `volume_comparison.restore_drag`
links `requested` and `actual` coordinates to the input `request_id`. The replay
step keeps `input` as dispatched and adds `requested_input` only when adjusted.
Older runs can omit these fields.

The reviewed music step uses `results[i].music_comparison` with the same
`previous` and `current` references. The corresponding `call_model` step
links the two captures supplied to the model. A result can include those
references without a verdict. Check `reported`, `same_image` and the
step verdict. For a pass, `player=target-and-pause-in-both` records that
the model saw the target title and Pause button in both bottom players.
The elapsed readings `previous_ms` and `current_ms` come from the left
of the progress bar. The latter must be greater. This check evaluates the
screen only.

The Web process reads saved result images and completed execution records even when
the Agent runner is unavailable. The runner remains responsible for confirming live execution state.

`GET /api/visual-login-account?key=…&connection_id=…` returns the effective
test username, `password_saved`, `allow_mcp` and `revision`. With
`source="titanx"`, the fixed credentials are available to the runner.
This does not establish that the target account exists. If configured,
the legacy account summary and its separate revision appear under
`saved_account`. Credentials are never returned.
Before the checks, read `can_start_login` and `can_start_initial_user`
without a boot ID. Both must be true. After the checks the owner or a
board maintainer must query again with `initial_setup_boot_id` to recover
`initial_setup_run_id` for the same boot. If that ID is present, look it
up and do not submit a new request. Require the matching boot ID, empty
`initial_setup_run_id`, unchanged revision and explicit `can_start_initial_user=true`
before creation. For reuse, the owner or an authorized
maintainer can instead query with `initial_user_run_id` to confirm the
account binding and read `initial_user_boot_id`. Both selectors are
read-only and mutually exclusive. Require the matching selector to be
echoed. An older station may ignore unknown query fields.

`POST /api/visual-login-account` takes the same board identity fields.
Use `action="save"` with `username`, `password` and optional `allow_mcp`.
An empty password reuses the saved password when the username matches.
Use `action="remove"` to remove the account. The owner and authorized
board maintainers can manage this configuration. Use HTTPS or the control host's
loopback interface when supplying a new password.
Supply the saved account's `expected_revision` when saving or removing.
When the GET response uses `source="titanx"`, use `saved_account.revision`
or the empty string if absent. Changing this configuration leaves the
automatic test profile unchanged.
The empty revision identifies an unconfigured account. The station returns HTTP 409
when the account has changed. Older clients can still use `expected_username` when
removing a previously read account.

For `stage="login"` the local executor verifies the USB-bound GNOME System
Login endpoint, signs in and checks actual session and GDM state. Inside
an interactive desktop step on that same test session, the station can
handle one verified GNOME Shell system password prompt. It obtains a new
frame and continues the original test. Authentication alone never passes
a case. The password is kept out of the model, regular input and replay.
Legacy grants can still use the configured account with `allow_mcp`.

The owner or a board maintainer can send `stage="login-desktop"` with one desktop `case_id`
and `login_account_revision` from the current board's account response.
The station runs just the catalogue's single `sign-in` action and that case
under one reservation and RDP session. The dedicated account can be signed out
or have one locked remote Wayland session. In the latter case the station
authenticates through GDM, verifies the original session ID and records
`login.resumed=true`. Other graphical user sessions prevent sign-in.
The station checks the account revision and any camera or media prerequisites
before signing in. Login input is local to the executor. The desktop case
retains its original input policy, including observation-only mode. The two
results share a run ID. A failed sign-in stops the desktop case. This stage
does not accept a caller's lease, run lock or logout tests, or change MCP access.

`stage="post-setup"` runs all registered login and desktop cases under the same
board occupation and archive. Omit `case_id`. Start with the dedicated GNOME
account signed out. The desktop cases reuse the RDP connection authenticated
by the login stage. `login.desktop_handoff` records its boot and session IDs.
The runner checks the original GNOME session before each desktop case. Media
preparation checks the same boot and session before writing. An unconfirmed
desktop input stops the run and keeps the board occupation for reconciliation.
The `setup` and `post-setup` stages record the installed package-set digest, kernel
release, and boot ID before and after the cases in `release_identity`.
The board-command task IDs let the caller retrieve both original readbacks.
The run records an identity error when a readback fails or the values change.

The matching MCP tools are `list_visual_cases`, `start_visual_case_run`,
and `get_visual_case_run`. On an already signed-in desktop the owner
can select `team-desktop` through MCP. Both Web and MCP support
`login-desktop` and `team-login-desktop` with the current account revision.
[Authoring and replay](../modules/mcp.md#让开发者的-ai-编写调试和运行用例)
covers editing, version checks and original screenshots.

## Web sharing and Agent grants

Control owns GET `/api/access`, `/api/collaborators`, `/api/agent-grants` and POST `/api/agent-share`,
`/api/agent-revoke`, `/api/share-link`, `/api/collaborators`. Administrators manage
browser invitations. A named collaborator with delegation permission can issue
and revoke their own Agent grants up to their role. Agent grants cannot mint
further grants. Browser roles apply across the station. Agent tokens can limit
the same role to one board or connection. See [Agent access](../modules/agent-access.md) for sharing, revocation
and command examples; do not call the collector's internal revocation endpoint.

| Control route | Payload / response |
| --- | --- |
| GET `/api/access` | `version` (application), `package_version` (installation package or `null`), `share_enabled`, `agent_share_enabled`, `board_recovery_authorized`, `image_storage_authorized` (shared storage management in a primary Web session), `open_access`, `loopback_open` (false), `lan_hosts`, `share_local_only` (true when listeners are local only, so no LAN address is suggested), `public_origin` (configured HTTPS address or empty, takes precedence for sharing), `local_origin` (station loopback listener), `share_host_allowed` (the presented Host is recognized), `default_language` (`en`, `zh-CN` or empty), `mcp_enabled`, `mcp_url`, `mcp_error`. For the primary user, `internal_image_catalog` indicates a configured organization catalog independently of network reachability. For the primary user, `prefer_internal_images` is true when the internal edition has a configured catalog. An absent field keeps the public default. For an Agent grant, `grant_scope` is `all`, `device` or `connection` and `grant_expires` is its Unix expiry in seconds when set. Both are `null` for browser and owner access. |
| GET / POST `/api/support` | A direct loopback or HTTPS administrator browser can GET a sanitized `report` and `support` state, or POST JSON `{"action":"share"}` to create a summary-only 30-minute read-only link. To attach logs, include `logs` when creating the link. Recheck `support` in `/api/access` after a lost response. State includes `available` and optionally `id`, `expires` and `logs`, never the link. POST `{"action":"share","id":"<current id>"}` to copy again without extending expiry or `{"action":"stop","id":"<current id>"}` to revoke. Revoke before changing scope. Only one active link per station. |
| GET `/support` | Direct workstation HTTPS viewer. The browser removes the fragment and requests only `GET /api/support` with `Authorization: DeckLab-Support <fragment>`, omitting cookies. Returns version, platform, HTTPS and collector status and up to five failure summaries among the last 20 tasks. When available, `collector.holds` lists up to five current task IDs, known kinds and hold states (`recovery` first, then `active`) regardless of task age. The optional `logs` selection is separate from the sanitized report. No terminal or device control. The link expires on revocation, issuer logout, address change or Web restart. |
| GET / POST `/setup` | First-run password form on the direct loopback listener. The optional `fill=domain` checkbox allows a single fill of the newly submitted password on the first accepted switch to the verified HTTPS name during the original local administrator session (up to 48 hours, lost on sign-out or Web restart). The browser receives an HttpOnly, SameSite=Strict cookie containing encrypted form input scoped to `/setup/https`. The temporary key stays in memory. Omit the field to continue with the session alone. |
| GET / POST `/setup/https` | Browser-only continuation after local setup. A direct loopback administrator session receives `setup_https_origins` and `setup_https_state` in `/api/access`. With `https_center_managed=true`, only active center-issued origins qualify. An anonymous TLS GET proves the selected origin belongs to this Web process. When `setup_https_check` is true, a same-origin JSON POST on loopback with `origin`, `proof` and `check:true` verifies the destination without issuing a ticket or consuming the fill. On explicit navigation, omit `check` to verify the proof again and issue a single-use ticket valid for 30 seconds. Reissuing replaces a lost ticket. Only the ticket goes in the cross-origin form POST. For an eligible DNS name, the HTTPS document can POST its one-time `challenge` as same-origin JSON using the original active browser session to receive the temporary `key` once, within the ticket's remaining lifetime. IP destinations only continue the session. No credentials in URLs. |
| GET / POST `/login` | Administrator sign-in from the station or over the network. The form submits `password` and starts a browser session. The initial HTTPS form at `/login?setup=wiring` verifies the password and keeps the existing session and expiry. Users may skip saving and continue to quick start. |
| POST `/logout` | Ends the current administrator browser session. |
| GET `/manage` | Uses administrator sign-in and opens System Settings. |
| POST `/api/access-password` | Legacy development mode only. Returns the password to an authenticated direct loopback request with the matching `Origin` and an empty JSON object. |
| GET `/api/agent-grants` | `grants` metadata, at most 200 newest rows; includes revoked rows and never returns token secrets |
| GET `/api/collaborators` | Station administrator only. Returns `members` without invitation secrets |
| POST `/api/collaborators` | Station administrator only. `invite` takes `name`, `role` (`observer`, `operator`, `maintainer`), `ttl` in seconds and optional `delegate`. Returns `path` once. `update` takes `id`, `name`, `role`, `delegate`. `revoke` takes `id` |
| POST `/api/agent-share` | `scope=all`, `device`, or `connection`. Optional `role` is `observer`, `operator`, or `maintainer`. Device scope requires `serial` (at most 128 characters). Connection scope requires a live `key` and expected `connection_id`. Returns `token` once and `grant` metadata. |
| POST `/api/agent-share` with `scope=team-cases` | HTTPS owner session only. `role=author` grants definition creation. `role=debugger` requires `confirmed=true` and the live `serial`, `key` and `connection_id` of an identified board. Optional `case_code` selects one existing case. `pc_script_sha256` requires that code and pins the approved host file. Both roles expire in one hour and work over MCP only. |
| POST `/api/agent-revoke` | Grant `id` (16 lowercase hex characters); returns `id`, `revocation_generation`, `sessions_closed` and `revocation_pending`; repeat calls query/reconcile the same revocation |
| POST `/api/share-link` | No payload required; primary credential only; returns relative `path` and `expires_in` |

**Optional diagnostic logs.** The administrator selects at most one flash
task and one serial source in the `logs` object of a support share request.
Omit `logs` for the default summary. The following scopes are available.

- `{"task_id":"<flash task id>"}` shares retained flash events, including
  preview and inspection tasks. The same task can be read again as it advances.
- `{"task_id":"<flash task id>","serial":"<board serial>"}` also shares
  archived serial lines for that board between task creation and the last
  update (or link creation for an active task), inclusive to the second.
- `{"serial":"<board serial>","file":"serial-20260105.log"}` shares one
  entire archive. For an unidentified port, use its exact `connection_id`
  in place of `serial`. Either form accepts an optional `task_id` to attach
  a flash log independently. A file can contain other tasks.

On the same authenticated viewer GET, send `X-DeckLab-Support-Log: flash` or
`X-DeckLab-Support-Log: serial` and `X-DeckLab-Support-After: 0`. Use the
returned `next` as the next cursor while `more` is true, even if the current
page has no matching lines. Keep a separate cursor for each log. Responses
include `kind`, `after`, `next`, `more` and either `events` with task metadata
and a retention `gap` flag, or UTF-8 serial `data`. Flash events with a
`received_ms` timestamp also include `station_time` with the UTC offset at
that instant for comparison with local serial timestamps. The viewer cannot
supply selectors or access the collector. Serial reads stop at the original file
sizes and require the same files and collector process. Protected serial
intervals and recognized credentials are masked. Other sensitive content
may remain. Revocation blocks further reads but cannot retract downloads.
The internal `GET /api/support-serial` route resolves a selection and reads
the pinned archive for Web. External HTTP, MCP and CLI clients have no access
to that route.

The browser waits for its first successful `GET /api/access` response before
showing flash actions. Older stations can omit `flashing_enabled`. Observers
and operators can still review their existing tasks.

Windows administrator browser sessions can receive `windows_firewall.port` for an active LAN listener. With the same-origin request header `X-DeckLab-Check: windows-firewall`, the station also checks local Windows inbound rules for that executable and TCP port. No program path or port is accepted from the client. The regular access poll does not run this check.

The optional `windows_firewall.profiles` maps active network categories (`Domain`, `Private`, `Public`) to `Allowed`, `Subnet` (local subnet only), `Review` (blocked or scoped), `Missing` or `FirewallOff`. Treat a missing result as unverified. A local rule check cannot confirm remote reachability. This request does not change the firewall or create a share link.

On macOS, `GET /api/access` reports `flashing_enabled` from the collector.
If Web cannot reach the collector, it reports `flashing_enabled=false`
and sets `collector_capabilities_pending=true` for owners and board maintainers.
Leave flashing disabled until access is confirmed. After a successful device
list refresh, even an empty one, the browser checks access once before
returning to the normal polling interval. This check does not start a task.

For installed stations, `GET /api/access` reports `station_name` (empty if not registered), `managed_auth`, `admin_signed_in`,
and `grant_role` (the Agent's role, or `null`).
Grant creation requests are limited to 4 KiB. Device grants remain revocable and do not expire by default. Team case grants have a fixed one-hour lifetime. Revocation rejects
new authenticated operations immediately; `sessions_closed=false` means collector
cleanup could not be confirmed, rather than that the grant remains valid.
Pending notifications survive control restart and retry the original actor and
generation after reconnection. The collector persists the actor fence before
cancelling work. Confirmation waits for admitted synchronous requests, workers,
sessions and recovery resources; it never proves an interrupted write was undone.

`POST /api/task-recovery` is human-owner only for a configured helper whose
process-tree cleanup was not confirmed. Submit task `id`, observed
`expected_updated`, `process_stopped_confirmed:true`, and a nonempty `reason`.
The service checks the terminal task and original recovery resources, appends
`result.recovery_confirmation`, and releases those resources. The original
state, outcome and `cleanup_confirmed:false` remain as recorded. Flash recovery
continues through its existing `/api/flash-recovery` attempt-bound contract.

## Agent grant restrictions

Web-issued agent grants, including all-board grants, cannot call `/api/switch-mode`,
`/api/rescue`, `/api/ssh-enable` or `/api/session-takeover`. Device label and log alias
writes by an agent require a scoped board maintainer grant.
GET/POST `/api/probe-settings` is restricted to human web access, including when
using an environment-configured agent credential.
They cannot start `kind=ssh-enable` tasks or create board identity markers through
either identify interface. They can create SSH sessions, including default
password fallback attempts, but authentication rejection does not trigger root
password or sshd policy changes. Configured hardware actions require their
explicit agent policy.

A single-board grant additionally cannot copy between boards, read global health
or diagnostics, or compare another board. Its device-scoped requests require
`key`, including task and artifact queries/cancellation; control pins `serial`
to the grant. Ordinary full-platform task/artifact requests can use IDs without
device selection. Environment-configured agent credentials identify an actor but
do not receive these web-issued grant restrictions. Open anonymous access also
retains full platform access; issuing a grant does not restrict other clients.

A connection grant allows raw terminal access even without a successful probe or
serial number. Control pins its `connection_id` on every scoped request and the
collector verifies the same live generation. It follows an identity discovered
within that connection, but unplugging/replacing it or preparing a board switch
invalidates access. It never authorizes another connection at the same port.
An empty device list means the granted connection is no longer available; ask a
human to issue a new grant. Do not silently retry against another device.

## Custom probe settings

GET `/api/probe-settings` takes `key` and expected `connection_id`, returning
`mode`, `command`, `default_command` and the current `connection_id`. POST the
same route with `key`, `connection_id`, `mode` and `command` to save. Modes are
`linux` (built-in probe), `custom` (1–16384 UTF-8 bytes of POSIX shell script) and
`manual` (no automatic shell login or probing). Non-custom modes use an empty
command. Saving is passive: the human invokes Identify separately to execute.
Preferences persist by physical attachment; they are not board identity and must
be reviewed when attaching a different target to that port.

Custom scripts can output `HOST=`, `SERIAL=`, `MODEL=`, `SSHD=` and `IP=interface
address/prefix` lines, plus the standard optional identity fields. Metadata-only
output is useful without binding a board. A serial still passes the normal
hardware-identity validation, duplicate checks and human archive-association
rules; missing metadata never fabricates a serial. Arbitrary non-POSIX consoles
can use manual mode and the raw terminal instead.

`/healthz` and API routes require the selected access mode's
credential. Browser share links default to 24 hours. Agent grants default to no expiry
and remain revocable. Query parameters are URL-encoded; POST JSON uses actual
booleans, not strings such as `"true"`.

## Remote MCP

`/mcp` is the same-origin Streamable HTTP endpoint, independently of the
`/api/*` JSON API. It accepts MCP protocol messages without rewriting their
actor or JSON-RPC fields. Board clients use a revocable Agent Bearer grant.
Trusted owner clients can use the configured primary Bearer token on the
built-in HTTPS listener. Browser cookies and anonymous access are excluded.
The Web process serves MCP directly and uses the same collector as HTTP.
`mcp_enabled` reports current server availability; when unavailable, terminal
and log API access continue. Clients only configure the public URL and token.
See [MCP deployment and client configuration](../modules/mcp.md).

## Source review coverage

The workstation dispatchers live under `native/mcp-gateway/internal/`.
Review `stationweb` for public access policy, `stationcore` for collector
operations and `stationtask` for [task receipts](../modules/tasks.md).
The documentation inventory includes private and outgoing requests.
It checks names only. Payloads, permissions, cancellation and native platform
behavior need their own contract and installation tests.

## Automatic flash targets

Automatic flash-target responses can include a bounded, printable `diagnostic`
string alongside their stable `reason` code, including `target-unavailable` or
`probe-protocol-failed`. The string explains the opening/read-only probe error;
it never changes `supported`, grants preparation/writes or triggers retries.
Absent layout/readback information during a failed connection remains unknown.

Automatic flash targets also return `console_link` (or `null`). A probe sends
one read-only `getvar:decklab-link-<nonce>`; the console that echoes the nonce
is paired with that USB attachment. `state` is `linked`, `paired`, `pending-bind`, `mismatch`,
`ambiguous` or `bind-failed`, with `serial`/`serial_label` for the console's
board and `usb_serial`/`usb_label` for a differing USB identity. `pending-bind`
means the USB serial was verified and one unidentified console echoed, but the
console is not bound yet; it stays so when the Go station component predates
USB-link binding. `bind-failed` means the console echoed but was not bound;
`reason` gives the cause in one short sentence.
Pairing never
changes the target's flashing `serial`; see
[hardware identity](../modules/device-identity.md#usb-刷机线配对串口).

## Image imports

`GET /api/image-catalog?source=public|internal&path=k3/version/` browses direct
children of the configured public archive or administrator-provided organization catalog. Empty `path` lists
K1/K3. `refresh=1` bypasses the 60-second metadata cache. Responses contain
`entries` with `name`, `path`, `kind` and, for images, `url`, available size/date
metadata and `validation: preview-required`. Repository failures return 502;
no image download or board action occurs. See [image store](../modules/image-store.md).
`GET /api/image-library` returns ready uploads and active image tasks.
With `group=fastboot-sequences`, it groups files attached to saved sequences into
`sequences`. Each visible directory contains its ID, revision, script, and
relative filenames. The Web identity or Agent grant sees only its own sequence
directories. Normal image pickers can use the ungrouped library.
`GET /api/image-library?history=1` returns the most recent 20 scoped download and
preparation tasks, including failed or interrupted tasks. Scoped callers see
the artifacts and tasks visible to their grant. URL import requires a Web operator.

The primary Web user can send `{"action":"usage"}` to `POST /api/image-workspace`
when `GET /api/access` reports `image_storage_authorized=true`. Treat an absent
flag as unsupported. These actions do not accept a board grant or an Agent token.
The response contains byte counts and file counts, without paths or filenames.

* `disk` reports `available` (whether the measurement succeeded), `total`, `free`
  and the safety `margin` on the cache volume.
* `flash` reports `temporary`, `images`, `workdirs`, their sum `used`, task
  reservations `reserved`, `limit`, `remaining` after reservations, and the
  single-image `expansion_limit`. With a valid disk measurement, `available`
  is the smaller of the remaining quota and free disk space after the margin
  and reservations. The collector measures again when admitting work.
* `transfers` reports the separate artifact quota including registered local
  references. `pending` bytes are already included in `used`. Compare `used` with
  `limit`, and `count` with `max_files`. `max_file` limits a single file.
* `reclaim` reports `count`, logical `bytes` and `status` for disposable
  extracted images. Only `ready` supplies a nonempty `revision`. Other states
  are `empty`, `protected`, `busy` and `unavailable`.

After user confirmation, send `{"action":"clear-cache","revision":"<revision>"}`
to the same endpoint. The collector checks the selection again and skips images
that became unsafe to remove. Success returns `removed`, `skipped` and logical
`released_bytes`. Source archives and editable workspaces are preserved.
After a conflict (409) or a lost reply, read `usage` again. Do not replay
cleanup automatically. No MCP tool or CLI subcommand performs this operation.

`POST /api/image-download` accepts an optional Web-operated device/USB target scope,
`url`, required stable `request_id`, optional `name` and `sha256`. During prepared
USB selection, include `task_id` and the original USB scope as described above. It returns
HTTP 202 and the existing durable task. Without a device scope, the ready upload
is stored in the shared image cache (`serial: ""`), reusable for different boards
by human operators. An invalid nonempty device scope never becomes a shared import. Poll `/api/task?id=...`, cancel with
`/api/task-cancel`. Completion returns `result.artifact` (`id`, `name`, `size`,
`sha256`, `serial`, `state: ready`), usable by `/api/flash-plan`. Reusing an ID
with identical input retrieves its original task; different input returns 409.
No client token/cookie is forwarded to image servers. URL imports are denied
to Agent tokens. Downloading never prepares or writes a board.

## Desktop sessions

Remote keyboard, pointer and clipboard writes use the managed desktop controller.
They do not acquire or return serial keyboard ownership. Serial, ADB and SSH command
reservations can coexist with desktop control. A serial discovery probe still
needs the UART. A whole-board reservation, a disruptive operation or a recovery
hold can still block desktop input. Viewing does not acquire keyboard control.
When the collector returns an expired local board reservation, it closes the
desktop controller acquired with that exact reservation. Viewers and controls
established independently of the reservation are unaffected.

`GET /api/desktop/sessions?key=...&serial=...` reports configured support, display and managed sessions. Owner responses also include redacted connection metadata and the existing settings revision for the device connection form. `POST /api/desktop/discover` identifies VNC/RDP on at most four known board IPs and fixed ports, without authentication or graphical input. The human owner may instead supply an explicit `host`, `port`, and `provider`. An RDP request for 3389 or 3390 checks both ports on that host; custom RDP ports and VNC check only the supplied port. Agent grants cannot choose arbitrary targets. `POST /api/desktop/configure` is owner-only and saves the selected device into the existing private desktop settings document with revision checking, preserving other devices and original reservation constraints. It applies that binding without restarting the collector; an active graphical session must first be explicitly closed. Newly observed RDP pins are saved only by the owner configure action. New Web connections default to accepting the current certificate for the selected endpoint. Choosing fixed SHA-256 enables fingerprint checking on subsequent connections. Discovery alone never saves trust. Passwords and credential-bearing URLs are never returned. `POST /api/desktop/open` uses the same board selector and opens one server-managed native connection. `GET /api/desktop/frame` adds `sid` and the Web `client_id`, and returns PNG plus frame ID, dimensions, scale, display kind and capture time. Connection-scoped Agent grants are denied.

Board-scoped agents with desktop operation rights and TitanX may use a desktop by default. A saved `allow_agent: false` blocks agent desktop access, including preview and reserved visual sessions. Omitting the flag when saving settings preserves the existing value. With no saved connection, agent `POST /api/desktop/open` requires the current `connection_id` and uses verified USB ADB only. A session query reports local support without probing the board. Check the original session after a lost response.

`POST /api/desktop/configure` also accepts `transport: "usb"` with `provider: "rdp"` or `provider: "vnc"`. Omit host, port, credentials and certificate settings for USB. The stored USB provider is a compatibility hint. Both `open` and `quick-open` determine the protocol from the current board and boot over verified USB ADB on each new session. This works for existing USB settings without a configuration change. Bianbu LXQt uses WayVNC. Debian GNOME uses RDP with the certificate read from the board for that session. While a session is open, the session list reports the live provider and display. Use `session.provider` and `session.transport` for the actual route. The original configuration remains in `setup.connection`.

For the primary Web owner, `setup.auto_detect: true` also offers a combined path on a live, identified board. Send `POST /api/desktop/quick-open` with the current `serial`, `connection_id`, `client_id`, `revision` from setup and `auto_detect: true`. This one-off choice leaves the saved connection unchanged. Do not combine it with `auto_usb`, `system_login`, a target address or credentials. Saving the choice uses `POST /api/desktop/configure` with `transport: "auto"`, current board, attachment, revision, provider hint and existing access options. Omit manual endpoint and credential fields. Send the explicit quick-open flag for every serial-capable open, including after saving. If the capability is absent, use the existing USB or manual path.

The collector tries USB ADB first. An unavailable transport or a confirmed lack of permission to read desktop settings can trigger one read-only identity command in an idle, already signed-in Linux console. If ADB identified the board, the serial result must also match that boot ID. Conflicting identities, ambiguous probe results and rejected desktop credentials stop the operation. A verified SSH connection checks the same serial and boot before use. GNOME uses a pinned network RDP connection. Bianbu streams WayVNC through SSH without a network VNC listener. Listing sessions and background reconnection do not write to the serial port. Agents, shared access and reserved runs cannot request this serial fallback.

When a primary Web user receives `desktop-authentication-failed`, `saved_entry: true` identifies a rejected saved RDP connection even if a quick open tried USB first. A rejected temporary connection reports `false`. Clients can suppress further automatic attempts with the same rejected settings until the user chooses to retry.

The controlling session reports `auto_detect: true` and `identified_via` (`adb` or `serial-ssh`), in addition to the actual provider and transport. After a lost response, query the original board, connection and client in `/api/desktop/sessions` before opening again. A blocked fallback returns a reason such as `desktop-serial-not-ready`, `desktop-serial-unconfirmed`, `desktop-identity-changed`, `desktop-network-required`, `desktop-ssh-required`, `desktop-ssh-unavailable` or `desktop-auto-unavailable`. An owner may receive current `serial_hosts` after successful identity verification. These addresses are hints for the manual form.

If USB ADB is unavailable when the requested desktop requires it, the open request returns HTTP 409 with `code: "desktop-usb-unavailable"` and `login_stage: "usb-unavailable"`. The device's activity log records the ADB discovery failure.

A USB-only Web owner request can also return `desktop-usb-unavailable` with `login_stage` set to `initial`, `finishing` or `login` when the current board was identified but the GNOME entry could not be verified. Keep that distinction in the UI. Wait for the operator to choose another connection. A missing certificate or an incomplete response never starts an automatic UART probe.

A slow `POST /api/desktop/login-stage` check does not block desktop frames or input. An overlapping check returns HTTP 409. Closing the session cancels the pending check and discards its result.

`GET /api/desktop/preview` requires Web spectator access or a board maintainer grant with desktop access. Supply `key`, `serial`, and the active `connection_id`. It reads the existing session and returns `state` (`waiting`, `busy` or `watching`). `watching` includes `png_base64` and the active session's `provider` and `transport`. The response contains no frame ID or session ID and preserves the session owner's observation and input state.

`POST /api/desktop/quick-open` is the automatic connection entry for the Web owner
and the board's maintainer. A maintenance credential requires desktop access
and the active `connection_id`. The board can use verified USB without prior setup.
For supported images it uses a verified USB ADB connection to identify the board
and its desktop setup state. Send `connection_id` to bind the request to that
attachment. Session metadata includes the attachment's `connection_id` for
refreshing the session list after a lost reply. See [remote desktop setup](../modules/remote-desktop.md).

Send `system_login: true` to require the verified system remote login entry,
even when the saved desktop targets an already signed-in desktop. The setup
still checks the board identity, connection, and reservation. An unavailable
system login returns 409. The saved desktop remains available for later use.

If `setup.usb_recovery` is true, the Web owner can send `auto_usb: true` with
the current `connection_id` to `POST /api/desktop/quick-open`. This opens a
temporary USB session using the verified board's current desktop protocol.
It preserves the reservation, saved configuration and Agent access setting.
Do not combine this option with `system_login: true`. The controlling client
receives `session.auto_usb: true` and can request the same mode on reconnect.

The Bianbu login stage `lxqt-not-installed` indicates no supported desktop
components or active display. A direct USB attempt reports `desktop-not-installed`.
The stage `lxqt-unavailable` means a usable Wayland session could not be
confirmed. After a network connection failure, the Web owner or a device or
all-device maintainer with Agent desktop access enabled for this board can
receive a read-only USB diagnosis by including the current `connection_id`
in `desktop/open`. The HTTP error retains the network code and protocol
details alongside the observed `login_stage`. Only the Web owner can switch
the session to USB with `auto_usb`.

`POST /api/desktop/input` requires `sid`, `frame_id`, `request_id`, `action` and its parameters: click `{x,y,button}`, scroll `{x,y,steps}` (positive down), key `{keys}`, or text `{text}`. It returns 202 and the original task. Poll `/api/task`; input delivery does not prove application effect. Mode/attachment changes invalidate observations; uncertain input requires a new observation, never a new write request. Typed text/images are not stored in task history.

The owner can use `action: "secret"` with `{text}` on a certificate-pinned FreeRDP system-login session opened by the same `client_id`. This sends keyboard input without clipboard transfer. Use it only after confirming the target's password prompt. Agent grants and the MCP tool cannot request this action. Neither the typed value nor an unkeyed digest of it is kept in the task record.

`POST /api/desktop/clipboard` requires `key`, `serial`, `connection_id`, `sid` and a frame
observed within 30 seconds. A browser operator reuses the `client_id` that opened the desktop.
Single-board and all-device maintainers reuse the grant that opened the session on the authorized board. On
`action: "read"` it returns whether text is available and the text if present.
Session metadata includes `clipboard.read`, `clipboard.write` and `clipboard.encoding` when the
provider supports single-request clipboard access.
`action: "write"` takes `text` and a stable `request_id` and returns a desktop input task.
Reusing that ID returns the original task. The task confirms transfer to the clipboard.
An application paste uses a separate input action. Text stays in the response or request
and the native session. Task history stores the request's keyed digest and action receipt.
A continuous desktop attachment handles clipboard operations on its original stream.
The text limit is 32 KiB, subject to the request envelope and the provider's native encoding.

`POST /api/desktop/close` closes the attachment and releases its input ownership. Human Web access may explicitly set `takeover:true` to disconnect the exact old session after reviewing its board/display; Agent access cannot close another grant's session. Browser JSON POSTs use the common per-page `client_id`; frame GETs pass that ID explicitly.

If a board reboot already ended a leased Agent desktop, the collector can
confirm the last session with HTTP 200, `ok:true`, `already_closed:true`,
`sid`, `serial` and `connection_id`. Check all three identifiers. This
requires the original grant, live connection and current lease proof.
Opening another session invalidates the confirmation. A 404 or missing
response leaves closure unconfirmed.

### Continuous browser desktop

`GET /api/desktop/stream?key=...&serial=...&sid=...&client_id=...` upgrades an
existing native VNC/RDP session using WebSocket subprotocol `decklab-desktop-v1`.
Normal control authentication, exact same-origin Host/Origin validation, device
authorization and the original session owner/client apply. Connection-scoped
grants are denied. The browser receives neither target credentials nor a target
TCP socket. The helper provider does not implement this stream.

An observation-only client offers the single subprotocol `decklab-desktop-view-v1`
and requires the same value in the upgrade response. A collector supporting it
sends `ready.view_only=true` and accepts only `observed` and `heartbeat` from
the client. Input, clipboard access, lease binding and key-release requests
are rejected before any native input call. A gateway exposing observation
must enforce this protocol on its station connection and restrict other entry
points to the viewer's permissions. A peer that cannot negotiate observation
must fail the request. This mode uses the session's live-channel slot. Use
`GET /api/desktop/preview` for concurrent observation of an existing controller.

The server sends `ready` with capabilities and incremental `frame` messages:
`sequence`, `frame_id`, `generation`, `width`, `height`, `x`, `y`, `rect_width`,
`rect_height`, `mime:"image/png"`, `png_base64`, `reset` and `source_updated_at`.
A reset contains the complete new display. The browser acknowledges only a
frame it has drawn with `{type:"observed",frame_id,sequence}`. The heartbeat may
renew that same observation while visible; it does not capture another image.
Retired observations cannot authorize input. A new mode or attachment needs a
fresh observation. PNG is a wire field here, not the MCP image representation.

An input is `{type:"input",seq,frame_id,event}` with monotonically increasing
`seq`. Event shapes are `pointer {x,y,buttons}`, `key {keysym,code,down}`,
`wheel {x,y,steps}`, `text {text}`, `clipboard {text}` and `clipboard-read {}`;
each event also includes its `type`. Pointer buttons use the native RFB mask
left=1, middle=2, right=4; positive wheel steps mean down. Text is limited to
1024 Unicode characters and clipboard text to 32 KiB. VNC clipboard supports
Latin-1; its ordinary text-input path supports Unicode. Capabilities report the
provider's support and clipboard encoding.

Only one input may await its `ack`; no keyboard/pointer replay or automatic
reconnection is supported. `release_all {seq}` releases held inputs and forces
a fresh complete display/observation. Explicit `clipboard-read` additionally
returns `{type:"clipboard",available,text?,encoding}`; spontaneous remote
clipboard contents are never pushed. The client sends `heartbeat` while active.
An optional `bind {execution_lease}` supplies the original board proof, never in
the URL. All input checks use existing board ownership and maintenance guards.
Continuous events do not create a durable task per keystroke and are not part
of request-ID replay. Disconnect/revocation releases input; unconfirmed input
or cleanup closes the native connection. Summaries omit keys, text and images.

Managed external devices query the **original console**, not DeckLab, at `GET /api/ops/v1/devices`; activity updates go to that console's `/api/ops/v1/devices/<device>/reservations/<lease>`. These are integration dependencies, not additional DeckLab public routes. See [desktop configuration and reservation boundaries](../modules/remote-desktop.md).

主访问身份可以识别仅接 USB 的未知下载目标。已授权的维护者和持板卡维护权限的网页分享会话只能读取范围内已核实的目标。支持只读识别的执行器不一定支持修改。读取时对 `POST /api/flash-target` 提交 `action=eeprom-read`。单板维护授权可读取已经核实属于该板的 USB 目标。仅主访问身份可以提交 `action=eeprom-save`。两种操作均通过 `target_id` 和 `target_generation` 指定物理下载连接，`request_id` 用于幂等。接口返回 202 和任务，可从 `GET /api/task?id=…` 查询。保存还需提供同一连接的已完成读取任务 `read_id`、`field`（`serial` 或 `mac`）和 `value`。K3 从 BootROM 单独读取时优先尝试 USB 3.0，保留仅 USB 2.0 设置和端口例外。若 USB 路径变化，成功回执的 `previous_usb_endpoint` 和 `previous_target_generation` 标明原端口及代次。核对原连接和板号后，使用返回的 `usb` 和 `target_generation` 继续操作。保存尝试后需重新读取才能再次修改。

Go 工位可在同一路由管理自定义 Fastboot。`sequence-list` 读取工位命令库。`sequence-save` 接收 `name` 和 `script`，编辑时另传 `id` 和 `revision`。`sequence-delete` 接收 `id` 和 `revision`。执行器声明 `custom_fastboot_sequence` 时，主访问身份可用 `sequence-run` 提交 `id`、`revision`、`target_id`、`target_generation` 和唯一的 `request_id`。接口返回 202 和 `flash.operation=fastboot-sequence` 的任务记录。`GET /api/flash-events` 读取 `sequence-step` 记录。出现提交超时，应按原 `request_id` 和 USB 目标查询。命令格式见[自定义 Fastboot](../modules/flashing.md#自定义-fastboot)。

Go 工位在刷机执行器声明板载身份能力时提供读取和修改。读取按物理 USB 口识别设备，支持空白或重复序列号。写入前会校验同一连接的读取回执并更新连接代号，执行器再核对读取摘要。相同的 `request_id` 和请求内容返回原任务。写入结果无法确认时，原任务保留端口占用，直到通过 `POST /api/flash-recovery` 确认恢复。

### Extension channels

`POST /api/channels` accepts a JSON object with an `action`. All actions except
`list` require a stable `X-DeckLab-Client-Id` header or `client_id` field
of 1–80 ASCII letters, digits, underscores or hyphens. Keep the
same credential and client for the session and subsequent receipt checks.
The browser, embedded MCP and direct API use separate client identities.
The CLI supplies a stable client ID derived from `--actor`. Keep that value
unchanged when running a follow-up CLI command.
The proxy derives the actor and scope from the credential.

The primary Web user can manage channels when `GET /api/access` returns
`extension_channels_authorized=true`. This flag describes permission.
Use `{"action":"list"}` to check which extensions are configured. An older
workstation can lack the flag or endpoint. The demo disables extensions.
MCP, CLI and direct token access also require the driver's `allow_agent`.
Only the owner can use standalone probes. A workstation maintainer grant
can access bound probes, including managed ports. A device maintainer
grant can access only probes bound to its board serial. Connection grants,
center allocations, browser shares and collaborator logins have no access.

| Action | Fields in addition to `action` |
| --- | --- |
| `list` | Optional `channel`, `serial` and `connection_id` filters. |
| `open` | `request_id`, `channel`, `revision`, `generation`, the exact target fields from the list, and optional `ttl`. |
| `call` | `request_id`, `session_id`, `operation` and optional `params` object. Use only parameters declared by the selected operation. |
| `renew` | `request_id`, `session_id` and optional `ttl`. |
| `close` | `request_id` and `session_id`. Release promptly after use. |
| `status` | The original `request_id` only. |
| `bind` | Primary Web user only. For a manual channel send `request_id`, `channel`, `revision`, board `serial` or a live managed port's `connection_id`, and optional `display` (`device` or `station`). To unbind, send `serial:""` and omit the connection. |
| `recover` | Primary Web user only. Send `request_id`, the recovery `session_id` and `process_stopped_confirmed:true` after checking that the driver has stopped. Active sessions cannot be cleared this way. |

`list` returns `channels[]` and `can_manage`. Each row identifies the channel
by `id` and describes the protocol, sharing mode, binding, conflicts, current
state, sessions and `actions[]`. For an available channel, copy `id` into
`channel`, the 64-character hex `revision`, the opaque probe `generation`
and any `serial` and 24-character hex `connection_id` present. A managed port has
`management_mode:"port"` and uses only its current connection ID. Standalone
probes omit both target fields. The optional `usb_path` is for display.
Refresh the list and verify the target after a reconnect or wiring change.
Opening reserves the configured physical resource and checks conflicts
across protocols. A successful open returns a 24-character hex `session_id`
and `expires` in Unix seconds. The default `ttl` is 300 seconds, range 30–3600.

Use a fresh `request_id` of 8–100 ASCII letters, digits, underscores or
hyphens per operation. A receipt identifies the request, original action
and state (`running`, `completed`, `failed` or `unknown`). Inspect `result`
or `error` when present. After a timeout or lost response query `status`
first. If the result is unknown, inspect the device before any further
operation. Reusing an ID with different arguments returns a conflict.
See the [MCP and CLI walkthrough](../modules/mcp.md#使用扩展通路) and
[local configuration](environment.md#hardware-helpers).

### Board control plugins

The workstation owner can call `POST /api/plugins/serial-preview` to simulate a
serial driver without opening a port, saving settings or starting a task.
Send only the original driver text in `profile_json` (up to 64 KiB) to validate
an import. This returns the parsed `profile` without assigning an address.
For a frame preview add both `slot` and `unit` as integers from 0 through 255.
For Modbus RTU commands starting with `{unit}` and ending in `{crc16}`, use a
device address from 1 through 247. To check a simulated reply,
include both `action_id` and `reply_hex` (up to 256 bytes encoded as hex).
The response contains the parsed `profile` and `frames[]` with `id`, `send_hex`
and `example_hex`. A reply check also returns `matched` and, for a successful
measurement match, `reading` with a decimal string `value` and its `unit`.

`GET /api/plugins/board-control` lists the optional board control plugins on the
hardware-owning workstation. `POST /api/plugins/board-control` accepts a catalogue
`id` and queues installation of the matching archive from that workstation's
installed channel and version. Poll the same GET endpoint for installation
state, the current phase during installation, and the manifest path after
installation on the hardware-owning workstation. Both require
the main Web credential.

The Web service forwards these requests over its private connection to the local collector.
