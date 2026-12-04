"""USB and console evidence for an ESPHome board controller."""
import hashlib
from pathlib import Path
import re


ESP_USB_IDS = (0x303a, 0x1001)
HELP_LINE = re.compile(r'(?:^|\n)reset <n> \| fastboot <n> \| power <n> \[sec\] \| status\r?\n')


def linux_candidate(dev, sys_class_tty=Path('/sys/class/tty')):
    """Return the USB serial of a candidate, empty when the descriptor omits it."""
    try:
        endpoint = (sys_class_tty / Path(dev).name / 'device').resolve(strict=True)
        for ancestor in (endpoint, *endpoint.parents):
            vid = ancestor / 'idVendor'
            pid = ancestor / 'idProduct'
            if vid.is_file() and pid.is_file():
                if (int(vid.read_text(), 16), int(pid.read_text(), 16)) != ESP_USB_IDS:
                    return None
                serial = ancestor / 'serial'
                return serial.read_text().strip() if serial.is_file() else ''
    except (OSError, RuntimeError, ValueError):
        pass
    return None


def windows_candidate(dev, ports):
    matches = [port for port in ports if port.device.casefold() == dev.casefold()]
    if len(matches) != 1:
        return None
    port = matches[0]
    if (port.vid, port.pid) != ESP_USB_IDS:
        return None
    return (port.serial_number or '').strip()


def usb_identity(serial):
    if not serial:
        return ''
    evidence = '303a:1001:' + serial.casefold()
    return hashlib.sha256(evidence.encode()).hexdigest()
