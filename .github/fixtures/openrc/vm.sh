#!/bin/sh
# Build a small Alpine initramfs and boot it in QEMU without host mounts,
# networking, or privileged Docker access inside the guest.
set -eu
case "$(uname -m)" in
    x86_64) machine=pc; cpu=max; console=ttyS0 ;;
    aarch64) machine=virt; cpu=cortex-a72; console=ttyAMA0 ;;
    *) exit 1 ;;
esac
apk add --no-cache "qemu-system-$(uname -m)" cpio
apk add --no-cache --no-scripts linux-virt
mkdir /guest
apk --root /guest --initdb --repositories-file /etc/apk/repositories --keys-dir /etc/apk/keys \
    add --no-cache alpine-baselayout busybox openrc
cd /guest
cp /input/wuko usr/local/bin/
cp /input/test.sh test.sh
echo '::once:/bin/sh /test.sh' > etc/inittab
find . | cpio -o -H newc > /guest.cpio
timeout 360 "qemu-system-$(uname -m)" -machine "$machine" -cpu "$cpu" -m 768 \
    -kernel /boot/vmlinuz-virt -initrd /guest.cpio -append "console=$console rdinit=/sbin/init quiet panic=1 wuko_openrc_guest" \
    -nographic -no-reboot -nic none -monitor none | tee /boot.log
grep -q '^WUKO_OPENRC_OK' /boot.log
