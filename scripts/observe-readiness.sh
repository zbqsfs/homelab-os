#!/bin/sh
# Run on the intended OpenWrt host under a trusted administrator session.
# Passive first look only. Prints no addresses, MACs, UUIDs or credentials.
set -eu
PATH=/usr/sbin:/usr/bin:/sbin:/bin
export PATH
if [ "$#" -ne 0 ] || [ ! -f /etc/openwrt_release ] || [ "$(uname -m)" != x86_64 ]; then
    printf '%s\n' 'BLOCK expected OpenWrt x86_64 without arguments'
    exit 2
fi
blocked=0
check() {
    status=$1
    shift
    if "$@"; then printf 'OK %s\n' "$status"
    else printf 'BLOCK %s\n' "$status"; blocked=1
    fi
}
inactive() {
    [ ! -e "$1" ] && [ ! -L "$1" ]
}
available() {
    awk '$2 ~ /:(1054|115B)$/ && $4=="0A" {busy=1} END {exit busy}' /proc/net/tcp /proc/net/tcp6
}
controller() {
    grep -qw "$1" /sys/fs/cgroup/cgroup.controllers &&
    grep -qw "$1" /sys/fs/cgroup/cgroup.subtree_control
}
mounted() {
    awk '$5=="/mnt/hl-data" && $6 ~ /(^|,)rw(,|$)/ && $6 !~ /(^|,)noexec(,|$)/ && $0 ~ / - ext4 / {ok=1} END {exit !ok}' /proc/self/mountinfo
}
check admin test "$(id -u)" = 0
check server test -x /usr/sbin/nginx
check init test -x /sbin/procd
check ubus test -x /bin/ubus
check nlbw test -x /usr/sbin/nlbw
check conntrack test -r /proc/net/nf_conntrack
check firewall-inventory test -x /usr/sbin/nft
check dedicated-ext4 mounted
check dedicated-directory test -d /mnt/hl-data/apps
for c in cpu memory pids; do check "delegated-$c" controller "$c"; done
check no-previous-resource-group inactive /sys/fs/cgroup/homelab-observe
check listeners-4180-4443-free available
check no-previous-transaction inactive /etc/homelab-safeops/pending.json
check no-previous-agent inactive /etc/init.d/homelab-agent
check no-previous-guardian inactive /etc/init.d/homelab-guardian
check no-existing-installation inactive /mnt/hl-data/apps/hl-home
check no-existing-ledger inactive /mnt/hl-data/.homelab-lifecycle
printf '%s\n' 'REVIEW disk identity, limits, existing rules, TLS, recovery path and current backup separately'
exit "$blocked"
