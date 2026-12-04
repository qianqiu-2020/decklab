# DeckLab ESPHome board control driver

This driver controls the four-slot ESPHome controller that exposes `status`
and `reset <slot>` over a dedicated USB serial connection. It works locally
with the control cable connected and does not require Home Assistant.

Use the archive for the workstation's operating system. Install the executable
in a directory managed by the workstation administrator. Copy
`manifest.example.json` to `manifest.json` and enter the executable's absolute
path and a controller name. In the DeckLab hardware configuration select the
`external` control provider, then enter the manifest path, controller name,
dedicated serial port, wired slot (0 to 3) and the `reset` action. The controller
name must match the driver's `--controller` argument.

The driver checks the controller's status response before sending a reset and
requires an acknowledgement for the selected slot. Check the board's boot log
for the reset result. DeckLab uses its normal task, authorization and audit
records for this driver. The workstation's regular installer is separate.

See `docs/modules/hardware-control.md` in the DeckLab release source for the
complete hardware configuration and protocol.
