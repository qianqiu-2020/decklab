"""Describe the exact Linux USB adapter for a journaled manual UART rebind."""
from dataclasses import dataclass
import errno
import os
from pathlib import Path
import re
import stat
import sys

from .usb_topology import TTY_DEVICES, USB_DEVICES, USB_PATH


TTY_NAME = re.compile(r'/dev/tty[A-Za-z0-9_-]{1,64}')


@dataclass(frozen=True)
class SerialRescueTarget:
    device: str
    tty_identity: tuple[int, int, int]
    usb_port: str
    usb_identity: tuple[int, int, int]

    def helper_arguments(self):
        """The approved helper validates these facts at both physical steps."""
        device, inode, rdev = self.tty_identity
        tty = f'{device}:{inode}:{os.major(rdev):x}:{os.minor(rdev):x}'
        usb = ':'.join(map(str, self.usb_identity))
        return self.usb_port, 'rebind', self.device, tty, usb


def _tty_identity(attachment, device):
    metadata = attachment.stat()
    if attachment.resolve(strict=True) != Path(device) or not stat.S_ISCHR(metadata.st_mode):
        raise OSError(errno.ENODEV, '原串口已变化，未执行重连')
    return metadata.st_dev, metadata.st_ino, metadata.st_rdev


def _usb_identity(node):
    before = node.stat()
    number = (node / 'devnum').read_text(encoding='ascii').strip()
    after = node.stat()
    if not os.path.samestat(before, after) or not number.isascii() or not number.isdecimal():
        raise OSError(errno.ENODEV, '原 USB 设备已变化，未执行重连')
    return before.st_dev, before.st_ino, int(number)


def snapshot_serial_rescue(attachment, device, identity):
    """Resolve the original TTY and its nearest USB ancestor without opening it."""
    if not sys.platform.startswith('linux'):
        raise OSError(errno.ENOTSUP, 'Windows 不支持 Linux USB 自愈')
    if not TTY_NAME.fullmatch(device):
        raise OSError(errno.ENODEV, '原串口没有可重连的 USB 设备')
    attachment = Path(attachment)
    if _tty_identity(attachment, device) != identity:
        raise OSError(errno.ENODEV, '原串口已变化，未执行重连')
    relation = (TTY_DEVICES / Path(device).name / 'device').resolve(strict=True)
    usb = next((parent for parent in (relation, *relation.parents) if USB_PATH.fullmatch(parent.name)), None)
    if usb is None or (USB_DEVICES / usb.name).resolve(strict=True) != usb:
        raise OSError(errno.ENODEV, '原串口没有可重连的 USB 设备')
    usb_identity = _usb_identity(USB_DEVICES / usb.name)
    if (_tty_identity(attachment, device) != identity or
            (TTY_DEVICES / Path(device).name / 'device').resolve(strict=True) != relation):
        raise OSError(errno.ENODEV, '原串口已变化，未执行重连')
    return SerialRescueTarget(device, identity, usb.name, usb_identity)
