#!/bin/bash
# Runs INSIDE the image chroot (see RUNBOOK at bottom).
#
# Trims CUDA math libraries and other non-codec payload that the NVENC/NVDEC
# worker never touches. Unlike slim-cuda-video.sh / slim-cuda-minimal.sh, this
# derives the CUDA version from what is actually installed instead of hardcoding
# "13-2" -- that hardcoding is why those scripts silently no-op'd after the
# toolkit moved to 13.3 and the image grew back to 4.5 GB.
#
# NPP is deliberately KEPT.
#
# Complements slim-image-after-dkms.sh (dev toolchain + stale kernels). Run THIS
# script FIRST: the dkms script ends by wiping /var/lib/apt/lists, which leaves
# apt unable to simulate and trips the safety gate below. This script does not
# touch the DKMS module set.

set -euo pipefail
export LANG=C.UTF-8 LC_ALL=C.UTF-8 DEBIAN_FRONTEND=noninteractive

[ -e /usr/local/cuda ] || echo "NOTE: /usr/local/cuda absent -- continuing anyway"
command -v dpkg-query >/dev/null || { echo "ERROR: not a dpkg system"; exit 1; }

echo "=== size before ==="
du -sh /usr /opt 2>/dev/null

# ---------------------------------------------------------------------------
# 1. Protect the runtime we must keep.
#
# Removing the math libs drops the cuda-libraries-* / cuda-runtime-* metas,
# which is fine -- but autoremove would then happily sweep the driver runtime
# underneath them. Mark everything we depend on as manually installed first.
# ---------------------------------------------------------------------------
echo "Protecting NVIDIA/CUDA runtime from autoremove..."
dpkg-query -W -f='${Package}\n' 2>/dev/null \
    | grep -E '^(libnvidia-|nvidia-|libcuda1$|cuda-cudart-|libnpp-|libnvjpeg-|libcufile-|libnvfatbin-|libcuobjclient-|cuda-opencl-|cuda-keyring$)' \
    | while IFS= read -r pkg; do apt-mark manual "$pkg" >/dev/null 2>&1 || true; done

# ---------------------------------------------------------------------------
# 2. Build the purge list.
#
# CUDA math libs: version-agnostic match on the -MAJ-MIN suffix. Verified
# unused -- nothing outside the CUDA stack carries a DT_NEEDED on them, and
# there are no dlopen string references. libcublasLt/libcufftw/libcusolverMg
# live inside these same packages, so they go too.
#
# NPP is excluded by construction (no libnpp pattern below).
# ---------------------------------------------------------------------------
echo "Enumerating removable packages..."
TO_PURGE=$(dpkg-query -W -f='${Package}\n' 2>/dev/null | grep -E \
    -e '^libcublas-[0-9]+-[0-9]+$' \
    -e '^libcufft-[0-9]+-[0-9]+$' \
    -e '^libcusolver-[0-9]+-[0-9]+$' \
    -e '^libcusparse-[0-9]+-[0-9]+$' \
    -e '^libcurand-[0-9]+-[0-9]+$' \
    -e '^cuda-nvrtc-[0-9]+-[0-9]+$' \
    -e '^libnvjitlink-[0-9]+-[0-9]+$' \
    -e '^firmware-amd-graphics$' \
    -e '^intel-media-va-driver-non-free$' \
    -e '^apptainer$' \
    -e '^containernetworking-plugins$' \
    -e '^skopeo$' \
    || true)

[ -n "$TO_PURGE" ] || { echo "Nothing matched -- already slimmed?"; exit 0; }

echo "Candidates:"
echo "$TO_PURGE" | sed 's/^/  /'

# ---------------------------------------------------------------------------
# 3. Safety gate.
#
# Simulate the purge and refuse to proceed if apt would take the driver, the
# CUDA runtime, NPP, mesa or SDL with it. libnvoptix1 / libnvidia-rtcore /
# nvidia-opencl-icd are hard deps of nvidia-driver-cuda and nvidia-driver-libs;
# mesa-libgallium cascades to libglx0 and thence to nvidia-driver-libs. If a
# future package reshuffle drags any of those in, we want to stop, not guess.
# ---------------------------------------------------------------------------
echo "Simulating..."
SIM_ERR=$(mktemp)
# `|| SIM_RC=$?` is load-bearing: a bare `SIM_RAW=$(...); SIM_RC=$?` lets set -e
# kill the script on the assignment itself when apt-get -s fails, before $? can
# be read -- skipping the ABORT diagnostic below, i.e. the exact thing this gate
# exists to print.
SIM_RC=0
SIM_RAW=$(apt-get -s --no-install-recommends purge $(echo "$TO_PURGE" | tr '\n' ' ') 2>"$SIM_ERR") || SIM_RC=$?
# apt's simulate output labels a purge action "Purg", not "Remv" -- "Remv" is
# only used for plain `apt-get remove`. This always runs `purge`, so matching
# only Remv means the gate parses zero lines from every real invocation and
# aborts unconditionally, even on a perfectly clean plan. Confirmed against a
# live purge simulation (2026-08-10): apt printed 14 "Purg " lines, 0 "Remv ".
SIM=$(echo "$SIM_RAW" | awk '/^(Remv|Purg) /{print $2}')

# Fail closed. A gate that cannot see the plan is not a gate -- an earlier run
# of this script printed "Simulation clean. Will remove 0 package(s)" purely
# because /var/lib/apt/lists had already been wiped by slim-image-after-dkms.sh
# and apt's error went to /dev/null. It would have passed just as happily if the
# purge had been about to take the NVIDIA driver with it.
if [ "$SIM_RC" -ne 0 ] || [ -z "$SIM" ]; then
    echo "ABORT: cannot verify what this purge would do."
    [ "$SIM_RC" -ne 0 ] && echo "  apt-get -s exited $SIM_RC"
    [ -z "$SIM" ] && echo "  simulation listed no packages to remove, but $(echo "$TO_PURGE" | grep -c .) are installed"
    echo "  apt stderr:"; sed 's/^/    /' "$SIM_ERR" | head -10
    echo
    echo "  Most likely /var/lib/apt/lists is empty. Run this script BEFORE"
    echo "  slim-image-after-dkms.sh, or refresh with: apt-get update"
    rm -f "$SIM_ERR"
    exit 1
fi
rm -f "$SIM_ERR"

TRIPWIRE=$(echo "$SIM" | grep -E \
    -e '^libcuda1$' -e '^nvidia-driver' -e '^libnvidia-' -e '^nvidia-kernel-common$' \
    -e '^cuda-cudart-' -e '^libnpp-' -e '^libnvjpeg-' \
    -e '^mesa-libgallium$' -e '^libglx' -e '^libgl1$' -e '^libgbm1$' -e '^libsdl2' \
    || true)

if [ -n "$TRIPWIRE" ]; then
    echo "ABORT: purge would also remove protected packages:"
    echo "$TRIPWIRE" | sed 's/^/  !! /'
    exit 1
fi

echo "Simulation clean. Will remove $(echo "$SIM" | grep -c . ) package(s)."

# ---------------------------------------------------------------------------
# 4. Purge one at a time so a single failure doesn't abort the rest.
# ---------------------------------------------------------------------------
FAILED=()
while IFS= read -r pkg; do
    [ -z "$pkg" ] && continue
    apt-get -y --no-install-recommends purge "$pkg" >/dev/null 2>&1 || FAILED+=("$pkg")
done <<< "$TO_PURGE"

if [ "${#FAILED[@]}" -gt 0 ]; then
    echo "WARN: ${#FAILED[@]} package(s) failed to purge:"
    printf '  %s\n' "${FAILED[@]}"
fi

set +e

# ---------------------------------------------------------------------------
# 5. Orphan CUDA trees: directories under /usr/local that no package owns and
#    that are not the current alternatives target. Catches the stale
#    /usr/local/cuda-12.4 (239 MB of unowned NPP/cudart) left by an earlier
#    install -- it is not even on the ld.so path.
# ---------------------------------------------------------------------------
CURRENT=$(readlink -f /usr/local/cuda 2>/dev/null)
for d in /usr/local/cuda-*; do
    [ -d "$d" ] || continue
    [ "$(readlink -f "$d")" = "$CURRENT" ] && continue
    if ! dpkg-query -S "$d" >/dev/null 2>&1; then
        echo "Removing unowned CUDA tree $d ($(du -sh "$d" 2>/dev/null | cut -f1))"
        rm -rf "$d"
    fi
done

# ---------------------------------------------------------------------------
# 6. Build-time tooling that is not a dpkg package: uv only materialises the
#    worker venv, which is already built into the image.
# ---------------------------------------------------------------------------
[ -f /usr/local/bin/uv ] && { echo "Removing uv ($(du -h /usr/local/bin/uv | cut -f1))"; rm -f /usr/local/bin/uv /usr/local/bin/uvx; }

echo "Sweeping orphans..."
apt-get autoremove --purge -y 2>&1 | tail -5
apt-get clean
rm -rf /var/cache/apt/archives/*
# NB: /var/lib/apt/lists is deliberately left intact -- the safety gate above
# needs it, so wiping it here would make a re-run of this script abort on
# itself. slim-image-after-dkms.sh clears it at the end of the sequence.
ldconfig

# ---------------------------------------------------------------------------
# 7. Verify the codec runtime survived.
# ---------------------------------------------------------------------------
echo
echo "=== runtime sanity ==="
# Match libcudart by prefix, not a pinned soname -- hardcoding "libcudart.so.13"
# is the same mistake that made slim-cuda-video.sh no-op after the 13.2 -> 13.3
# bump. Anything version-specific here must be derived.
SANITY_FAIL=0
for lib in libcuda.so.1 libnvidia-encode.so.1 libnvcuvid.so.1 libcudart.so.; do
    p=$(ldconfig -p 2>/dev/null | awk -v l="$lib" 'index($1,l)==1 {print $NF; exit}')
    printf "  %-26s %s\n" "$lib" "${p:-MISSING !!}"
    [ -z "$p" ] && SANITY_FAIL=1
done
if [ "$SANITY_FAIL" -ne 0 ]; then
    echo
    echo "  WARNING: a codec runtime library is missing. Do NOT provision this"
    echo "  image until resolved."
fi

echo
echo "=== size after ==="
du -sh /usr /opt 2>/dev/null
du -sh /usr/local/* 2>/dev/null | sort -h

echo
echo "DONE -- now run: wwctl image build --force <image>"

# ===========================================================================
# RUNBOOK (from the master, as root):
#
# Never work in place -- clone the live image first.
#
#   SRC=debian13-blackwell           # whatever nodes currently boot
#   IMG=${SRC}-slim
#   wwctl image copy $SRC $IMG
#   R=/var/local/warewulf/chroots/$IMG/rootfs
#   cp slim-cuda-runtime.sh slim-image-after-dkms.sh $R/root/
#   for m in proc sys dev dev/pts; do mount --bind /$m $R/$m; done
#   chroot $R /bin/bash /root/slim-cuda-runtime.sh    2>&1 | tee /tmp/slim1.log
#   chroot $R /bin/bash /root/slim-image-after-dkms.sh 2>&1 | tee /tmp/slim2.log
#   for m in dev/pts dev sys proc; do umount -l $R/$m; done
#   rm -f $R/root/slim-*.sh
#   wwctl image build --force $IMG
#
# ORDER MATTERS: this script runs FIRST. slim-image-after-dkms.sh ends by wiping
# /var/lib/apt/lists, which blinds the safety gate here.
#
# Use chroot, not `wwctl image exec` -- and note wwctl exits 1 even on success,
# so do not chain these with &&.
#
# Verify the canary with real exit codes. Do NOT use `ffmpeg ... | tail -3 &&
# echo OK` -- tail always exits 0, so that reports success on a failed encode.
# Check $? and grep the output for error text.
# ===========================================================================
