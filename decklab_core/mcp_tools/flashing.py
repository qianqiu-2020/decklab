"""Remote USB flashing, storage inspection and board identity tools."""

from dataclasses import dataclass
from typing import Any, Literal


OWNER_TOOLS = frozenset({
    'save_board_eeprom',
})


@dataclass(frozen=True)
class FlashTarget:
    """Use device for a registered board, or target_id + target_generation from USB discovery. The flash_target returned by reboot_to_bootrom can be passed unchanged; its optional serial must match the board verified for the target."""
    device: str = ''
    target_id: str = ''
    target_generation: str = ''
    serial: str = ''


def register_flash_tools(server, adapter, Context, read_only, write, staging, call, owner_call, ToolError):
    @server.tool(annotations=read_only, structured_output=True)
    def list_flash_targets(ctx: Context) -> dict[str, Any]:
        """List USB download attachments without loading RAM or writing storage. Requires an all-devices grant. Keep exact target_id and target_generation. To put one board into BootROM download mode and get its verified target, call reboot_to_bootrom(device, request_id) instead."""
        return call(ctx, adapter.flash_targets)

    @server.tool(annotations=staging, structured_output=True)
    def probe_flash_target(target: FlashTarget, ctx: Context,
                           execution_lease: dict[str, Any] | None = None) -> dict[str, Any]:
        """Read capabilities/physical EEPROM identity of a discovered USB target. May associate a verified board; never writes storage or changes EEPROM. Use the returned target generation. If an unverified BootROM attachment returns usb-target-verification-required, call reboot_to_bootrom(device, request_id) to get a verified target instead of retrying here."""
        return call(ctx, adapter.probe_flash, target=target, execution_lease=execution_lease)

    @server.tool(annotations=read_only, structured_output=True)
    def flash_capabilities(target: FlashTarget, ctx: Context) -> dict[str, Any]:
        """Read cached storage layout, supported modes, binding_revision and verification/backup capabilities. Target is device OR target_id + target_generation. A device alone does not select a USB attachment; get the verified target_id and target_generation from reboot_to_bootrom(device, request_id)."""
        return call(ctx, adapter.flash_capabilities, target=target)

    @server.tool(annotations=staging, structured_output=True)
    def read_device_storage(target: FlashTarget, binding_revision: int, request_id: str, ctx: Context,
                            read_system: bool = True, execution_lease: dict[str, Any] | None = None,
                            temporary_snapshot: bool = False) -> dict[str, Any]:
        """Read a whole-chip NOR backup and, with read_system, system-disk partitions and OS versions. Go stations require owner access or a maintainer grant for the board, and its exact verified USB target. Choose temporary_snapshot to match the Web storage workspace. It is eligible for cleanup when the workspace ends. To keep that snapshot, set retain_backup when confirming a reviewed write. Poll get_task by request_id and use cancel_task to close a read-only workspace."""
        return call(ctx, adapter.read_storage, target=target, binding_revision=binding_revision,
                    request_id=request_id, read_system=read_system, execution_lease=execution_lease,
                    temporary_snapshot=temporary_snapshot)

    @server.tool(annotations=staging, structured_output=True)
    def preview_flash(target: FlashTarget, artifact_id: str, mode: Literal['full', 'partitions'],
                      binding_revision: int, ctx: Context, selections: list[dict[str, str]] | None = None,
                      verify: Literal['required', 'if-supported', 'none'] = 'required', target_storage: str = '',
                      execution_lease: dict[str, Any] | None = None, reset_after: bool = False, skip_ec: bool = False,
                      request_id: str = '', firmware_artifact_id: str = '', firmware_table: str = '',
                      loader_source: Literal['', 'builtin', 'image'] = '') -> dict[str, Any]:
        """Preview full-image or selected-partition writes without writing board storage. Go stations require a maintainer grant for the board or the owner credential, the exact verified USB target and a stable request_id. Read the original task by request_id and review result.plan after it completes. Full mode accepts a companion firmware_artifact_id or a firmware_table from the same OS archive. A BootROM preview can use builtin or image loader_source from flash_capabilities. If the task records a verified prepared loader, use its prepared_target_generation when confirming the plan. Partition selections contain storage, partition and optional artifact_id. Review erase, write_layout and verification before asking the user to authorize start_flash. skip_ec omits the optional embedded controller update. reset_after requests a reset after successful writes and verification."""
        return call(ctx, adapter.preview_flash, target=target, artifact_id=artifact_id, mode=mode,
                    binding_revision=binding_revision, selections=selections, verify=verify,
                    target_storage=target_storage, execution_lease=execution_lease, reset_after=reset_after, skip_ec=skip_ec,
                    request_id=request_id, firmware_artifact_id=firmware_artifact_id, firmware_table=firmware_table,
                    loader_source=loader_source)

    @server.tool(annotations=write, structured_output=True)
    def start_flash(target: FlashTarget, plan_id: str, binding_revision: int, request_id: str,
                    ctx: Context, execution_lease: dict[str, Any] | None = None,
                    temporary_snapshot: bool = False, retain_backup: bool = False) -> dict[str, Any]:
        """Start the exact reviewed preview plan asynchronously. Writes board storage; user must authorize its concrete scope. When the plan supports a NOR snapshot, temporary_snapshot stages one and retain_backup keeps the confirmed snapshot. After a lost response, query the original request_id before taking another action. Check verification after the task finishes. For a task awaiting selection, use preview_flash_selection and confirm_flash_selection."""
        return call(ctx, adapter.start_flash, target=target, plan_id=plan_id,
                    binding_revision=binding_revision, request_id=request_id, execution_lease=execution_lease,
                    temporary_snapshot=temporary_snapshot, retain_backup=retain_backup)

    @server.tool(annotations=write, structured_output=True)
    def boot_ram(target: FlashTarget, artifact_id: str, binding_revision: int, request_id: str,
                 ctx: Context, execution_lease: dict[str, Any] | None = None) -> dict[str, Any]:
        """Boot a prepared K1/K3 Linux image from memory on an identified USB target. Use a fresh request_id for a new boot, query the original task on timeout, and confirm Linux startup in the serial console."""
        return call(ctx, adapter.boot_ram, target=target, artifact_id=artifact_id,
                    binding_revision=binding_revision, request_id=request_id, execution_lease=execution_lease)

    @server.tool(annotations=write, structured_output=True)
    def stream_flash(target: FlashTarget, url: str, system_storage: str, request_id: str, ctx: Context,
                     sha256: str = '', reset_after: bool = True, media: list[str] | None = None,
                     verify_archive: bool = False,
                     execution_lease: dict[str, Any] | None = None) -> dict[str, Any]:
        """Stream a trusted tar or ZIP image onto explicitly authorized media.
        Select media system, nor or both. The default is system. Use system_storage
        usb:0 for a board-side USB disk, or leave it empty when writing only NOR.
        The package tables define which boot areas and partitions are replaced.
        Optional whole-archive verification completes after the writes. Use
        flash_capabilities first. If it reports stream_prepare_only, use prepare_stream_flash
        and then confirm_prepared_stream_flash. Query the original task after a lost reply.
        If a failed task offers built-in layouts, review it with get_task before
        explicitly confirming one via confirm_stream_flash_layout."""
        return call(ctx, adapter.stream_flash, target=target, url=url, system_storage=system_storage,
                    request_id=request_id, sha256=sha256, reset_after=reset_after, media=media,
                    verify_archive=verify_archive, execution_lease=execution_lease)

    @server.tool(annotations=staging, structured_output=True)
    def prepare_stream_flash(target: FlashTarget, url: str, system_storage: str, binding_revision: int,
                             request_id: str, ctx: Context, sha256: str = '', reset_after: bool = True,
                             media: list[str] | None = None, verify_archive: bool = False) -> dict[str, Any]:
        """Use a board maintainer grant or owner credential when flash_capabilities reports stream_prepare_only. Load the K3 temporary USB loader into RAM and record the proposed URL, media and verification options. Board storage writes require a separate confirmation. Use get_task with the supplied request_id to read the original result and verified loader generation."""
        return call(ctx, adapter.stream_flash, target=target, url=url, system_storage=system_storage,
                    request_id=request_id, sha256=sha256, reset_after=reset_after,
                    media=media, verify_archive=verify_archive, prepare_revision=binding_revision)

    @server.tool(annotations=write, structured_output=True)
    def confirm_prepared_stream_flash(target: FlashTarget, task_id: str, request_id: str, ctx: Context) -> dict[str, Any]:
        """After the user authorizes the prepared URL and media, use the credential that prepared the original task and its verified USB loader generation to start the writes. The station reuses the recorded URL, media and verification options. If the response is lost, query get_task with this confirmation's request_id before another action."""
        return call(ctx, adapter.confirm_prepared_stream_flash, target=target, task_id=task_id, request_id=request_id)

    @server.tool(annotations=write, structured_output=True)
    def confirm_stream_flash_layout(target: FlashTarget, task_id: str, layout_sha256: str, request_id: str,
                                    ctx: Context, execution_lease: dict[str, Any] | None = None) -> dict[str, Any]:
        """Retry a failed URL flash that wrote nothing and offered built-in layouts. Use the original USB target and task, and the explicitly approved archive_sha256 from flash.builtin_layout.choices. The server reuses the original URL, storage and media. This writes storage; after a lost response query the same request_id."""
        return call(ctx, adapter.confirm_stream_flash_layout, target=target, task_id=task_id,
                    layout_sha256=layout_sha256, request_id=request_id, execution_lease=execution_lease)

    @server.tool(annotations=staging, structured_output=True)
    def preview_flash_selection(target: FlashTarget, task_id: str, layout_digest: str,
                                selections: list[dict[str, str]], ctx: Context,
                                execution_lease: dict[str, Any] | None = None,
                                artifact_id: str = '', target_storage: str = '', source_plan_id: str = '',
                                verify: Literal['required', 'if-supported', 'none'] = 'if-supported',
                                reset_after: bool = False, skip_ec: bool = False,
                                mode: Literal['full', 'partitions'] = 'partitions',
                                firmware_artifact_id: str = '', firmware_table: str = '') -> dict[str, Any]:
        """Preview writes under an existing awaiting-selection task. Use its flash_targets and layout_digest. In a storage workspace, pass artifact_id and empty selections to inspect the source catalogue. Full mode previews the whole package and accepts a companion firmware_artifact_id or firmware_table. Partitions mode preserves the partition table and uses storage, partition and artifact_id for each selection. Use source_plan_id to reuse a catalogue with unchanged source options. This tool previews; confirm separately after reviewing the write scope."""
        return call(ctx, adapter.select_flash, target=target, task_id=task_id,
                    layout_digest=layout_digest, selections=selections, execution_lease=execution_lease,
                    artifact_id=artifact_id, target_storage=target_storage, source_plan_id=source_plan_id,
                    verify=verify, reset_after=reset_after, skip_ec=skip_ec, mode=mode,
                    firmware_artifact_id=firmware_artifact_id, firmware_table=firmware_table)

    @server.tool(annotations=write, structured_output=True)
    def confirm_flash_selection(target: FlashTarget, task_id: str, layout_digest: str, plan_id: str,
                                request_id: str, ctx: Context,
                                execution_lease: dict[str, Any] | None = None,
                                retain_backup: bool = False) -> dict[str, Any]:
        """Confirm the exact reviewed selection plan and resume writing in the same task. Requires user authorization of that scope. Set retain_backup to keep the workspace's confirmed NOR snapshot. Query the original task after a lost response, then check readback verification when it finishes."""
        return call(ctx, adapter.select_flash, target=target, task_id=task_id,
                    layout_digest=layout_digest, plan_id=plan_id, request_id=request_id, preview=False,
                    execution_lease=execution_lease, retain_backup=retain_backup)

    @server.tool(annotations=write, structured_output=True)
    def set_boot_priority(target: FlashTarget, task_id: str, expected: Literal['-', 'SSD', 'UFS', 'MMC', 'USB'],
                          value: Literal['SSD', 'UFS', 'MMC', 'USB'], request_id: str, ctx: Context,
                          execution_lease: dict[str, Any] | None = None) -> dict[str, Any]:
        """Change the EEPROM second-stage boot priority on the exact USB target. On a Go station use the same credential that ran the completed disk inventory, with its task ID and result.target_generation. On a legacy station use the awaiting-selection storage task. Ask the user to authorize the value. expected is the read priority or '-' for RAM policy. Follow the returned task for readback; if the reply is lost, use the original request ID before any other write."""
        return call(ctx, adapter.boot_priority, target=target, task_id=task_id,
                    expected=expected, value=value, request_id=request_id, execution_lease=execution_lease)

    @server.tool(annotations=read_only, structured_output=True)
    def get_flash_events(task_id: str, ctx: Context, after: int = 0, target: FlashTarget | None = None,
                         wait_seconds: int = 0) -> dict[str, Any]:
        """Read an authorized flash task's events by ID, including after its USB device is unplugged. Continue with next_after and check truncated_before for a gap. Set wait_seconds (0-60) to wait inside this call until events after `after` exist or the task ends; the call returns within 45 s whatever the value. The default returns immediately. An optional target filters by the recorded task attachment."""
        return call(ctx, adapter.flash_events, target=target, task_id=task_id, after=after,
                    wait_seconds=wait_seconds)

    @server.tool(annotations=write, structured_output=True)
    def reboot_to_bootrom(device: str, request_id: str, ctx: Context, connection_id: str = '',
                          wait_seconds: int = 60, execution_lease: dict[str, Any] | None = None) -> dict[str, Any]:
        """Reset the board into USB BootROM download mode and return the verified USB target (flash_target) to use with run_fastboot_sequence and flashing tools. This is the recommended way back to BootROM from Linux, U-Boot, a hung SPL or BootROM itself. One call reads the current connection and wiring revision, starts hardware-enter-download with resolve_flash_target, waits until the task ends (up to wait_seconds, 0-60; the whole call returns within 45 s), and returns ok, task_id, state, outcome, flash_target (target_id, target_generation, serial), elapsed_s, error, download_error, timed_out, a heuristic stage and, while still running, a hint with the get_task call that continues the wait. Pass flash_target unchanged as the target of run_fastboot_sequence or probe_flash_target. Each successful call yields a new target_generation; target_id often stays the same, so compare target_generation to tell a new target. Called while the board is already in BootROM it still resets the board, so anything staged in RAM is lost. Reusing a request_id returns that original task, so after a lost reply or a timeout call again with the same request_id; use a new request_id for a new attempt. Requires the same grant as start_task with resolve_flash_target."""
        return call(ctx, adapter.reboot_to_bootrom, device=device, request_id=request_id,
                    connection_id=connection_id, wait_seconds=wait_seconds, execution_lease=execution_lease)

    @server.tool(annotations=read_only, structured_output=True)
    def get_board_stage(device: str, ctx: Context) -> dict[str, Any]:
        """Read a heuristic boot stage for an identified board: bootrom, spl, uboot-download, linux or unknown. Uses only existing data: the mode of present USB download targets verified for this board, then stage banners in the live serial log (ROM: usb download handler, U-Boot SPL, U-Boot, Linux login). Fastboot command echoes and "unknown variable" warnings are ignored. A newer banner overrides the USB mode only when the log shows the board leaving that stage, because the host can keep a BootROM enumeration after BootROM jumps to SPL; those enumerations are then marked stale (usb_targets[].stale, evidence.stale_usb_stage) and evidence.usb_stage is null. basis names the evidence used. Makes no hardware control calls and does not guarantee the physical state; read the serial console when the result matters."""
        return call(ctx, adapter.board_stage, device=device)

    @server.tool(annotations=write, structured_output=True)
    def skip_flash_verification(target: FlashTarget, task_id: str, confirm_skip: bool, ctx: Context) -> dict[str, Any]:
        """Stop the remaining readback of your original task when its current phase allows it. Use its exact USB target and effective generation, or its registered board for a fixed binding. Set confirm_skip after operator confirmation. Read the final verify_result from the task."""
        return call(ctx, adapter.skip_flash_verification, target=target, task_id=task_id, confirm_skip=confirm_skip)

    @server.tool(annotations=write, structured_output=True)
    def confirm_flash_recovery(target: FlashTarget, task_id: str, attempt_id: str, confirm_stopped: bool,
                               reason: str, ctx: Context) -> dict[str, Any]:
        """Record the human operator's confirmation that the original process stopped. Board maintainers can release their own USB flashing recovery holds using the original USB target and generation. Station owners can also recover board case tasks. Review the original task and attempt ID first. Check that same task after a lost response."""
        return call(ctx, adapter.confirm_flash_recovery, target=target, task_id=task_id,
                    attempt_id=attempt_id, confirm_stopped=confirm_stopped, reason=reason)

    @server.tool(annotations=staging, structured_output=True)
    def create_flash_artifact(target: FlashTarget, name: str, size: int, ctx: Context,
                              task_id: str = '', execution_lease: dict[str, Any] | None = None) -> dict[str, Any]:
        """Reserve an upload for an image or partition file. For a file on your computer, use the returned direct_upload paths with the same origin and Bearer token, or decklabctl flash-upload. The recipient is the station. For an awaiting-selection task include task_id and its original target generation."""
        return call(ctx, adapter.create_flash_artifact, target=target, name=name, size=size,
                    task_id=task_id, execution_lease=execution_lease)

    @server.tool(annotations=staging, structured_output=True)
    def download_image(target: FlashTarget, url: str, request_id: str, ctx: Context, name: str = '',
                       sha256: str = '', task_id: str = '',
                       execution_lease: dict[str, Any] | None = None) -> dict[str, Any]:
        """Import an HTTP(S) image on the control machine as an async task. Reuse request_id; poll get_task for its artifact. Optional SHA-256 checks the source. For an awaiting-selection task supply task_id and its original target. No board storage writes."""
        return call(ctx, adapter.download_image, target=target, url=url, request_id=request_id,
                    name=name, sha256=sha256, task_id=task_id, execution_lease=execution_lease)

    @server.tool(annotations=staging, structured_output=True)
    def inspect_flash_disks(target: FlashTarget, binding_revision: int, request_id: str,
                            ctx: Context, include_versions: bool = False) -> dict[str, Any]:
        """Inspect disks on a verified USB target as the owner or a board maintainer. Optionally read partitions and OS versions. May load RAM; performs no storage writes. Poll get_task for inventory; preparation releases the target when finished."""
        return call(ctx, adapter.inspect_flash_disks, target=target, binding_revision=binding_revision,
                    request_id=request_id, include_versions=include_versions)

    @server.tool(annotations=read_only, structured_output=True)
    def list_fastboot_sequences(ctx: Context) -> dict[str, Any]:
        """List saved Fastboot sequences and bundled diagnostic examples available to this credential."""
        return call(ctx, adapter.fastboot_sequences, action='sequence-list')

    @server.tool(annotations=staging, structured_output=True)
    def save_fastboot_sequence(ctx: Context, name: str = '', script: str = '', preset_id: str = '',
                               revision: str = '', files: dict[str, str] | None = None,
                               example_id: str = '', serial: str = '') -> dict[str, Any]:
        """Save an explicit sequence, or copy an example from list_fastboot_sequences without running it. Use name and script to edit; map staged filenames to sealed uploads. To copy an example, pass example_id alone. A multi-board maintainer also supplies the intended board serial.

        One step per line; # starts a comment. Syntax: fastboot stage <file> loads a workspace file into RAM, fastboot continue, fastboot getvar X, oem ..., download <artifact id> loads a sealed upload, and wait-usb <hex product id> <stage> <1-60 s> waits until the same board enumerates again and reaches the boot stage (stage is exactly bootrom, spl or uboot; chip names are rejected)."""
        if example_id:
            if name or script or preset_id or revision or files is not None:
                raise ToolError('Copy an example before editing the saved sequence')
            fields = {'serial': serial} if serial else {}
            return call(ctx, adapter.fastboot_sequences, action='sequence-save', example_id=example_id, **fields)
        if bool(preset_id) != bool(revision):
            raise ToolError('Provide both preset_id and revision to update a saved sequence')
        fields = {'id': preset_id, 'revision': revision} if preset_id else {}
        if files is not None:
            fields['files'] = files
        return call(ctx, adapter.fastboot_sequences, action='sequence-save', name=name, script=script, **fields)

    @server.tool(annotations=write, structured_output=True)
    def delete_fastboot_sequence(preset_id: str, revision: str, ctx: Context) -> dict[str, Any]:
        """Delete a preset visible to this credential at the reviewed revision. Existing tasks retain their receipts."""
        return call(ctx, adapter.fastboot_sequences, action='sequence-delete', id=preset_id, revision=revision)

    @server.tool(annotations=write, structured_output=True)
    def run_fastboot_sequence(target: FlashTarget, preset_id: str, revision: str, request_id: str,
                              ctx: Context, execution_lease: dict[str, Any] | None = None,
                              wait_seconds: int = 0) -> dict[str, Any]:
        """Run a saved sequence on the exact USB download attachment. Pass the flash_target returned by reboot_to_bootrom(device, request_id) unchanged as target; that call puts the board in BootROM and verifies it. Maintainers need a previously verified, authorized board. Review the script, target, and revision with the user. Sequence syntax: fastboot stage <file>, fastboot continue, fastboot getvar X, oem ..., download <artifact id>, and wait-usb <hex product id> <bootrom|spl|uboot> <1-60 s>, which DeckLab runs itself: it matches the new enumeration by the same USB port chain or by the board serial, re-verifies the identity, checks the stage and continues on the new target generation. Set wait_seconds (0-60) to wait until the task ends and return compact per-step receipts with storage_writes; the call returns within 45 s, and a still-running task comes back with timed_out and a hint naming the get_task call that continues the wait. The default returns the task receipt immediately. A completed sequence only proves its steps; read the serial log for the stage the board reached. Steps may reset the board or write storage. Recover an uncertain reply using the original request_id. Use get_task and get_flash_events for receipts."""
        return call(ctx, adapter.run_fastboot_sequence, target=target, preset_id=preset_id,
                    revision=revision, request_id=request_id, execution_lease=execution_lease,
                    wait_seconds=wait_seconds)

    @server.tool(annotations=staging, structured_output=True)
    def read_board_eeprom(target: FlashTarget, request_id: str, ctx: Context,
                          execution_lease: dict[str, Any] | None = None) -> dict[str, Any]:
        """Read the board serial and base Ethernet MAC on the specified USB attachment. A single-board maintainer must use a target already verified for the authorized board. BootROM may need a temporary loader in RAM. Poll get_task for the completed result and final USB generation."""
        return call(ctx, adapter.read_board_eeprom, target=target, request_id=request_id, execution_lease=execution_lease)

    @server.tool(annotations=write, structured_output=True)
    def save_board_eeprom(target: FlashTarget, read_id: str, field: Literal['serial', 'mac'], value: str,
                          request_id: str, ctx: Context) -> dict[str, Any]:
        """Owner only. Write one identity field and verify it on the same USB attachment. Confirm the physical USB position and old/new value with the user first. Use the completed read task ID and USB target generation from its result. Poll get_task for verification. After an uncertain reply query the original request ID before any new write."""
        return owner_call(ctx, adapter.save_board_eeprom, target=target, read_id=read_id, field=field,
                          value=value, request_id=request_id)
