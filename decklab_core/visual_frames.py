"""Pixel checks used by GUI case assertions. Installed stations use the native helper."""
from io import BytesIO
import json
import os
import struct
import subprocess

from .native_binary import bundled_gateway


def _check(native, arguments, images):
    if any(len(frame) > 64 * 1024 * 1024 for frame in images):
        raise ValueError('Screenshot exceeds the visual check size')
    payload = b''.join(part for frame in images for part in (struct.pack('!I', len(frame)), frame))
    try:
        completed = subprocess.run([native, '--check-visual-frame', *arguments], input=payload,
                                   stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, check=True, timeout=20,
                                   creationflags=subprocess.CREATE_NO_WINDOW if os.name == 'nt' else 0)
        return json.loads(completed.stdout)
    except (OSError, ValueError, subprocess.SubprocessError) as error:
        raise ValueError('Unable to verify screenshot pixels') from error


def nonblack(pixels):
    native = bundled_gateway()
    if native is not None:
        return _check(native, ['nonblack'], [pixels])
    # Source-only installations may use the image library already used by their desktop.
    from PIL import Image
    with Image.open(BytesIO(pixels)) as image:
        if image.width * image.height > 3840 * 2160:
            raise ValueError('invalid image dimensions')
        gray = image.convert('L').resize((160, 90))
        return sum(value > 24 for value in gray.getdata()) / (160 * 90)


def prompt_changed(before, after, fraction):
    native = bundled_gateway()
    if native is not None:
        # A waiting greeter often captures the same immutable PNG repeatedly.
        if before == after:
            return _check(native, ['prompt-changed', str(fraction), 'identical'], [before])
        return _check(native, ['prompt-changed', str(fraction)], [before, after])
    from PIL import Image, ImageChops

    def center(frame):
        with Image.open(BytesIO(frame)) as image:
            width, height = image.size
            if width * height > 3840 * 2160:
                raise ValueError('invalid image dimensions')
            return image.convert('RGB').crop((width // 4, height // 4, 3 * width // 4, 3 * height // 4))

    old, new = center(before), center(after)
    if old.size != new.size:
        return False
    delta = ImageChops.difference(old, new).convert('L')
    pixels = old.width * old.height
    return (sum(new.convert('L').histogram()[16:]) >= pixels // 20
            and sum(delta.histogram()[20:]) >= max(1, int(pixels * fraction)))
