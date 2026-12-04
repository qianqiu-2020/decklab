# DeckLab ESPHome board control driver

This driver uses a dedicated USB serial connection to the ESPHome board
controller. It works locally with the control cable connected.

Use the archive for the workstation's operating system. Install the executable
in a directory managed by the workstation administrator. Copy
`manifest.example.json` to `manifest.json` and enter the executable's absolute
path and a controller name. In the DeckLab hardware configuration select the
`external` control provider, then enter the manifest path, controller name,
dedicated serial port, wired slot (0 to 3) and the `reset` action. The controller
name must match the driver's `--controller` argument.

The default `reset-only` profile checks the controller's status before
sending `reset <slot>`. The optional `four-slot` profile checks both the `help` and
`status` responses. To use it, append `"--profile", "four-slot"` to `argv`
and set the manifest's `actions` to
`["reset", "enter-download", "power-on", "power-off", "wake"]`. Slot numbering starts
at 0. `enter-download` sends `fastboot <slot>` for slots 0 through 3. Power
control is available for slot 0. It presses for one second to wake, three
to turn on, and eight to turn off. Set the hardware binding timeout to
at least 20 seconds for power operations.

Both profiles require the controller's matching acknowledgement. If a write
finishes without that receipt, use the original task and the board's log to
check the result before taking another action. DeckLab records the request
and authorization in the standard task and audit records. The workstation's
regular installer is separate.

See `docs/modules/hardware-control.md` in the DeckLab release source for the
complete hardware configuration and protocol.
