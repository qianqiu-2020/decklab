#!/bin/sh
# Use the original initramfs tools to start the temporary Buildroot root.
export PATH=/sbin:/bin:/usr/sbin:/usr/bin
. /scripts/ramroot

mount -t devtmpfs devtmpfs /dev || ramroot_stop "cannot mount devtmpfs"
exec </dev/console >/dev/console 2>&1
mount -t proc proc /proc || ramroot_stop "cannot mount proc"
mount -t sysfs sysfs /sys || ramroot_stop "cannot mount sysfs"
read -r expected </ramroot/checksum || ramroot_stop "missing RAM root checksum"
actual=$(cat /ramroot/rootfs.* | /usr/bin/busybox sha256sum) ||
    ramroot_stop "cannot check compressed RAM root"
[ "${actual%% *}" = "$expected" ] ||
    ramroot_stop "compressed RAM root checksum differs: got ${actual%% *}, expected $expected"
mkdir -p /run /newroot || ramroot_stop "cannot create RAM boot mount points"
mount -t tmpfs tmpfs /run || ramroot_stop "cannot mount /run"
rootmnt=/newroot
mountroot
for directory in dev proc sys run; do
    mkdir -p "$rootmnt/$directory" || ramroot_stop "cannot create /$directory mount point"
    mount -o move "/$directory" "$rootmnt/$directory" || ramroot_stop "cannot move /$directory"
done
exec switch_root -c /dev/console "$rootmnt" /sbin/init
