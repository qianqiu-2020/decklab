# Start an original system image in RAM

In DeckLab, open **内存启动**, enter USB download mode on the K1 MUSE Pi Pro
or K3 Pico-ITX, and detect its USB target. Select the original OS archive
from the local upload, image cache or repository, then choose **从镜像内存启动**.
MCP clients can use `boot_ram` as described in [the MCP guide](mcp.md#k1--k3-刷机回归).
The workstation needs a compatible DeckLab flash executor and the
matching RAM boot loader. On Apple silicon, use the
[complete package or USB preview](../operations/install-macos.md).
A K3 target already running a loader must report `spacemit-ram-v1`.
The board owner can follow or cancel the operation in the task panel.
Bind the K1 or K3 USB download target to a verified
board, for example by **进入下载模式并识别**. The K1 MUSE Pi Pro starts in
BootROM and uses its pinned RAM boot loader on the same physical USB port.
The loader proves the EEPROM identity and the supported DRAM layout before
receiving the system image. K3 uses the installed `spacemit-ram-v1` loader
and reserves both endpoints if the USB path changes. The original task
records the verified USB generation used for transfer.

DeckLab checks the EEPROM serial, the temporary loader's board model and its
reported DRAM. It reserves the download endpoint for the operation and stages
only volatile boot components. The task receipt reports the source SHA-256,
the minimum estimated memory and the generated payload checksums. Completion
confirms the loader accepted the boot command. Use the board console to check
that userspace started and verify the root backing mount. Rebooting from RAM
uses the board's normal boot settings.

If the browser loses the response, reopen RAM boot in the same tab.
With the same board still attached, DeckLab looks up the original request
and shows its unseen result once. It can also recognize the loader observed
by that task after BootROM reconnects. A matching port alone is insufficient.
If the device has left download mode, open the original task in history.
MCP clients can query `get_task` with the original `request_id`.

The task distinguishes device identification, image preparation, file
transfer and verification, and boot command handoff. If the command was
not acknowledged, check the board before starting another operation.
`write_result=not-started` describes disk writes only. It does not tell
you whether RAM boot was attempted.

When you choose a controller archive in **内存启动**, DeckLab records its
SHA-256 and reads the original file in place. Keep the file unchanged at
that path. RAM boot skips the ordinary flash workspace. It still needs
temporary space to extract the root and boot partitions, compress the ext4
root in gzip format and include it in `initrd.img`. The board decompresses the
ext4 image into RAM, mounts it read-only and keeps changes in a RAM overlay.

## Offline preparation

Use the original OS archive, the exact board model and the usable memory
capacity. No attached board is required. On an Apple silicon Mac, run the
command below from the DeckLab folder. Replace the Linux executable path
with `./decklab` and keep the same arguments.

```sh
/usr/lib/decklab/decklab-mcp-gateway prepare-ramboot \
    --board-model 'SpacemiT K3 Pico-ITX' --ram-bytes 32000000000 \
    --output ./ramboot-output system.tar.gz
```

The output directory must be new. It contains `Image`, `board.dtb`,
`initrd.img` and `ramboot.json`. The receipt records boot arguments, input
and output SHA-256 digests and a memory estimate. Use `--expected-sha256`
before the archive name to verify a known input digest.

The command uses the `ramboot/` scripts next to the executable and reads the
archive without mounting storage. The Mac package has built-in tools. Linux
requires `debugfs`, `fdtget`, `fdtput`, `gzip`, `lz4`, `lz4cat`, `xz` and
`zstd`. Linux uses `lsinitramfs` when installed and the built-in archive
reader on distributions such as Arch Linux where it is absent.

On Linux, the Web, MCP and offline commands use `pigz` with four threads
when available. A successful parallel run records
`pigz_threads: 4` in the RAM boot receipt. Otherwise the workstation uses
`gzip -1nc`. If pigz fails or the gzip header or trailer check fails, DeckLab
discards that output and tries gzip once. Cancellation, timeouts, write
errors and output limits stop preparation. Both tools produce standard
gzip data, but their `initrd.img` checksums can differ.

From a source checkout, the [development wrapper](https://github.com/qianqiu-2020/decklab/blob/main/tools/prepare_ramboot.py)
builds a temporary Go executable using the project's build toolchain. Pass
`--gateway` with a packaged executable to use that installation and its
adjacent assets instead.

```sh
python3 tools/prepare_ramboot.py system.tar.gz \
    --board-model 'SpacemiT K3 Pico-ITX' --ram-bytes 32000000000 \
    --output ./ramboot-output
```

The tool accepts a tar or ZIP partition archive containing `rootfs.ext4` and
an optional `bootfs.ext4` for Debian and Bianbu. K3 Pico-ITX also accepts
Buildroot archives with a FAT `bootfs.img` containing `Image`,
`initramfs-generic.img` and `k3-pico-itx.dtb`. DeckLab reads the boot assets
without mounting the image. The kernel must support initramfs, ext4,
the loop device and overlayfs. The board model must match the device tree
by model and compatible string. The supported offline preparation profiles
are the K1 MUSE Pi Pro and the K3 Pico-ITX.
A board image can have the boot files in the root partition or in a separate
boot partition. Raw disks, ISO images, and architectures other than RISC-V
64-bit are outside these layouts.

The temporary device tree disables storage buses. At boot, the initramfs
stops if it sees an unexpected block or MTD device. It mounts a read-only
loopback ext4 image stored in tmpfs, with a writable tmpfs overlay. Its
temporary root drops persistent mount entries and disables GPT auto-mount
and hibernation resume. The offline preparation command produces files for
diagnosis on the workstation. DeckLab checks its load addresses against the
DRAM boundaries reported by the temporary loader.

From the serial console, check the distribution and root mount, the ext4
lower mount, the loop backing file, and the tmpfs that contains it. Verify
independent reboot and persistent-storage readback before accepting a board:

```sh
cat /etc/os-release
findmnt -T / -o TARGET,SOURCE,FSTYPE,OPTIONS
findmnt -T /run/ramroot/lower -o TARGET,SOURCE,FSTYPE,OPTIONS
findmnt -T /run/ramroot/rootfs.ext4 -o TARGET,SOURCE,FSTYPE,OPTIONS
losetup --list --output NAME,BACK-FILE,RO
lsblk -o NAME,TYPE,MOUNTPOINTS
cat /proc/mtd
```

Linux 完整安装可以在锁定的组件清单中提供随包 LZ4 CLI。该工具只加入内存启动准备进程的辅助命令路径，来源和许可随包保存在 `ramboot-lz4` 文档目录。未提供组件时沿用发行版的 `lz4` 依赖。
