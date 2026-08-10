#!/bin/bash
# Runs INSIDE the debian13-blackwell image chroot via `wwctl image exec`.
# v2: enumerate the actually-installed dev/build packages with dpkg-query and
# purge them one-at-a-time so a single unknown name doesn't abort the rest.

set -euo pipefail
export LANG=C.UTF-8 LC_ALL=C.UTF-8 DEBIAN_FRONTEND=noninteractive

# Pick the newest kernel that already has NVIDIA modules — not simply the
# newest kernel, since full-upgrade may pull in a kernel we haven't built
# modules for. Glob for nvidia.ko* directly so set -e can't trip on grep.
KVER=$(ls /lib/modules/*/updates/dkms/nvidia.ko* 2>/dev/null \
    | sed 's|/lib/modules/||;s|/.*||' \
    | sort -V | tail -1)
[ -n "$KVER" ] || { echo "ERROR: no kernel with NVIDIA modules found under /lib/modules/"; exit 1; }
echo "Slimming for kernel: $KVER"

# 1. Remove DKMS's archived "original" modules for the nvidia module before
#    any purges happen. dkms install --force archives the old 595 modules;
#    without this, purging nvidia-kernel-open-dkms restores them via postrm.
rm -rf /var/lib/dkms/nvidia 2>/dev/null || true

# 2. Snapshot the NVIDIA kernel modules as a belt-and-suspenders backup.
SAVE=/tmp/nv-modules-save
rm -rf "$SAVE"
mkdir -p "$SAVE"
cp -a "/lib/modules/$KVER/updates/dkms/." "$SAVE/"
echo "Snapshotted $(ls $SAVE | wc -l) module files"

# 3. Mark NVIDIA + CUDA *runtime* packages as manually installed so the
#    autoremove below doesn't sweep them up when their nvidia-open meta dep
#    goes away.
for pkg in nvidia-driver-cuda nvidia-driver-libs nvidia-modprobe \
           nvidia-persistenced nvidia-smi nvidia-kernel-common \
           nvidia-egl-common nvidia-egl-icd nvidia-modesetting nvidia-firmware \
           cuda-keyring; do
    apt-mark manual "$pkg" 2>/dev/null || true
done
# Mark versioned libnvidia-* and cuda-runtime-* dynamically so this script
# doesn't need updating when the driver branch changes.
dpkg-query -W -f='${Package}\n' 2>/dev/null \
    | grep -E '^(libnvidia-|cuda-runtime-)' \
    | while IFS= read -r pkg; do apt-mark manual "$pkg" 2>/dev/null || true; done

# 4. Build the purge list from what's actually installed. Patterns cover:
#    - gcc / g++ / cpp (meta + versioned + arch-tuple variants)
#    - build-essential + the toolchain it pulls
#    - binutils variants
#    - linux-headers / linux-kbuild
#    - dkms + nvidia DKMS source + nvidia branch-pinning
#    - all -dev packages (image is runtime; no compilation needed)
echo "Enumerating installed dev/build packages..."
TO_PURGE=$(dpkg-query -W -f='${Package}\n' 2>/dev/null | grep -E \
    -e '^gcc(-[0-9]+)?(-base|-x86-64-linux-gnu)?$' \
    -e '^g\+\+(-[0-9]+)?(-x86-64-linux-gnu)?$' \
    -e '^cpp(-[0-9]+)?(-x86-64-linux-gnu)?$' \
    -e '^build-essential$' \
    -e '^binutils(-.*)?$' \
    -e '^libc6-dev$' -e '^libc-dev-bin$' -e '^libc-devtools$' -e '^linux-libc-dev$' \
    -e '^libgcc-[0-9]+-dev$' -e '^libstdc\+\+-[0-9]+-dev$' \
    -e '^make$' -e '^dpkg-dev$' -e '^fakeroot$' \
    -e '^linux-headers-.*$' -e '^linux-kbuild-.*$' \
    -e '^dkms$' \
    -e '^nvidia-kernel-open-dkms$' -e '^nvidia-kernel-source-.*$' \
    -e '^nvidia-driver-pinning-.*$' \
    -e '^nvidia-open$' \
    -e '^.+-dev$' \
    || true)

if [ -z "$TO_PURGE" ]; then
    echo "Nothing matched — strange. Listing installed packages for diagnosis:"
    dpkg-query -W -f='${Package}\n' | head -30
    exit 1
fi

COUNT=$(echo "$TO_PURGE" | wc -l)
echo "Will purge $COUNT packages:"
echo "$TO_PURGE" | head -40
[ "$COUNT" -gt 40 ] && echo "... and $((COUNT - 40)) more"

# 5. Per-package purge, ignoring individual failures. Suppresses normal output
#    so the log shows only failures.
FAILED=()
while IFS= read -r pkg; do
    [ -z "$pkg" ] && continue
    if ! apt-get -y --no-install-recommends purge "$pkg" >/dev/null 2>&1; then
        FAILED+=("$pkg")
    fi
done <<< "$TO_PURGE"

if [ "${#FAILED[@]}" -gt 0 ]; then
    echo "WARN: ${#FAILED[@]} package(s) failed to purge (likely already gone or held by deps):"
    printf '  %s\n' "${FAILED[@]}"
fi

# Steps 6-10 are cleanup/restore — disable errexit so a transient apt or
# dpkg error in orphan removal can't prevent the module restore from running.
set +e

# 7. Remove any kernels that don't match KVER — full-upgrade can pull in kernels
#    from non-target suites (e.g. testing/forky deb14). Also remove testing.sources
#    so future updates can't repeat this.
rm -f /etc/apt/sources.list.d/testing.sources
dpkg-query -W -f='${Package}\n' 2>/dev/null \
    | grep -E '^linux-(image|headers|kbuild)-[0-9]' \
    | grep -Fv "$KVER" \
    | while IFS= read -r pkg; do
        echo "Purging non-target kernel package: $pkg"
        apt-get purge -y "$pkg" 2>/dev/null || true
    done || true

# 8. Sweep up orphans — but protect cuda-keyring first: nothing runtime-depends
#    on it so autoremove sees it as orphaned, but we need it for future updates.
apt-mark manual cuda-keyring 2>/dev/null || true
echo "Autoremoving orphans..."
apt-get autoremove --purge -y 2>&1 | tail -10 || true

# 9. Restore the snapshotted NVIDIA modules and rebuild module deps.
echo "Restoring $(ls $SAVE 2>/dev/null | wc -l) NVIDIA modules from snapshot..."
ls -lh "$SAVE/" 2>/dev/null || true
mkdir -p "/lib/modules/$KVER/updates/dkms"
cp -a "$SAVE/." "/lib/modules/$KVER/updates/dkms/"
rm -rf "$SAVE"
echo "Restored:"
ls -lh "/lib/modules/$KVER/updates/dkms/" | grep -i nvidia || true
rm -rf /usr/src/linux-headers-* /usr/src/nvidia-* /var/lib/dkms
rm -f "/lib/modules/$KVER/build" "/lib/modules/$KVER/source"
depmod -a "$KVER"

# 10. Clear apt caches.
apt-get clean
rm -rf /var/lib/apt/lists/* /var/cache/apt/archives/*

# 11. Report.
echo
echo "=== final NVIDIA modules ==="
ls -la "/lib/modules/$KVER/updates/dkms/" | grep -i nvidia | awk '{printf "  %-30s %s\n", $NF, $5}'

echo
echo "=== modprobe sanity ==="
modprobe --dry-run --show-depends nvidia 2>&1 | head -5 || true

echo
echo "=== installed package count ==="
dpkg -l | grep '^ii' | wc -l

echo
echo "=== rootfs sizes ==="
du -sh /usr /var /lib /boot /opt /etc /home /root 2>/dev/null

echo
echo "=== /usr breakdown ==="
du -sh /usr/share /usr/lib /usr/local /usr/bin /usr/sbin 2>/dev/null

echo
echo "=== /usr/local breakdown ==="
du -sh /usr/local/* 2>/dev/null | sort -h

echo
echo "DONE — rerun \`wwctl image build --force debian13-blackwell\`."
