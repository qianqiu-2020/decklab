# DeckLab Modbus relay driver

Install the executable in a directory managed by the workstation administrator.
Copy `manifest.example.json` to `manifest.json` and set the executable's absolute
path. In the DeckLab hardware configuration, set the board's control provider to
`external` and supply the manifest path, controller name, dedicated serial port,
relay slot and permitted action. The controller name must match the manifest's
`--controller` argument. The default Modbus address and baud rate are 1 and 9600.

Use a relay slot with a hardware timer that releases the reset signal. Check
the physical wiring before submitting a reset. The driver reports whether the
relay acknowledged the signal. Check the board's boot log for the reset result.

The executable uses DeckLab's external control protocol 1. The station launches
it for each operation. The workstation's regular installer is separate.

See `docs/modules/hardware-control.md` in the DeckLab release source for the
complete hardware configuration and protocol.
