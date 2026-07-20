#!/bin/bash

check() {
    # Don't include in hostonly mode
    [[ $hostonly ]] && return 1

    # Don't include by default
    return 255
}

depends() {
    echo network
    return 0
}

install() {
    # zstd is required when the server's warewulf.image_compression is set
    # to zstd. Tracking it via inst_optional would be ideal but isn't
    # available in older dracut; inst_multiple will fail loudly if zstd
    # really is missing from the image, which is the right signal.
    inst_multiple cpio curl dmidecode zstd
    inst_hook cmdline 30 "$moddir/parse-wwinit.sh"
    inst_hook pre-mount 30 "$moddir/load-wwinit.sh"
    if dracut_module_included "network-manager" && dracut_module_included "systemd"
    then
        inst_simple "$moddir/nm-wait-online-initrd.service.override" "/etc/systemd/system/nm-wait-online-initrd.service.d/override.conf"
    fi
}
