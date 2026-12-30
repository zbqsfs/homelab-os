#!/bin/sh
# Offline, single-release acceptance on an isolated Linux/amd64 guest.
# From an existing private scratch directory on a separate test volume:
#   sh /path/to/observe-package-test.sh /path/to/homelab-observe-linux-amd64
# Verify the archive independently first. Never source this script.
set -efu
umask 077
export PATH=/usr/sbin:/usr/bin:/sbin:/bin LC_ALL=C
unset CDPATH
fail() { echo "BLOCK $1" >&2; exit 1; }
ok() { echo "OK $1"; }
absent() { [ ! -e "$1" ] && [ ! -L "$1" ]; }
[ "$#" -eq 1 ] || fail one-extracted-package-required
case "$1" in -*|'') fail package-path ;; esac
[ "$(uname -s)" = Linux ] && [ "$(uname -m)" = x86_64 ] || fail linux-amd64-only
for cmd in awk cat cmp cp find grep id ip jsonfilter mktemp openssl readlink rm rmdir sed sha256sum sort stat; do
    command -v "$cmd" >/dev/null || fail "missing-$cmd"
done

# Never create a scratch parent, mount a disk or change networking.
base=$(pwd -P)
case "$base" in
    *[!a-zA-Z0-9_./-]*|/mnt/hl-data/apps|/mnt/hl-data/apps/*|/mnt/hl-data/.homelab-lifecycle|/mnt/hl-data/.homelab-lifecycle/*)
        fail unsafe-scratch ;;
    /mnt/*/*) ;;
    *) fail private-scratch-needed ;;
esac
owner=$(id -u)
[ "$(stat -c %u:%a .)" = "$owner:700" ] || fail scratch-permissions
dev=$(stat -c %d .)
[ "$dev" != "$(stat -c %d /)" ] || fail system-volume
if [ -d /overlay ]; then [ "$dev" != "$(stat -c %d /overlay)" ] || fail system-overlay; fi
pkg=$(cd -P "$1" && pwd -P)
case "$pkg" in *[!a-zA-Z0-9_./-]*|/) fail package-path ;; esac
case "$base/" in "$pkg/"*) fail scratch-inside-package ;; esac
manager=$pkg/homelab
[ -x "$manager" ] && [ -x "$pkg/hlctl" ] && [ -x "$pkg/bundle/homelab-observe" ] || fail package-layout
[ -f "$pkg/SHA256SUMS" ] && [ ! -L "$pkg/SHA256SUMS" ] || fail manifest
awk 'NF!=2 || length($1)!=64 || $1~/[^a-f0-9]/ || $2!~/^[A-Za-z0-9_][A-Za-z0-9_.\/-]*$/ ||
     $2~/(^|\/)\.\.?(\/|$)/ || seen[$2]++ {exit 1}
     END {if(!seen["homelab"] || !seen["hlctl"] || !seen["BUNDLE.sha256"] ||
         !seen["bundle/homelab-observe"] || !seen["examples/site.example.json"] ||
         !seen["examples/offline.example.json"] || !seen["examples/observe.example.json"])exit 1}' \
    "$pkg/SHA256SUMS" || fail manifest-paths
while read -r checksum name; do
    [ -f "$pkg/$name" ] && [ "$(readlink -f "$pkg/$name")" = "$pkg/$name" ] || fail package-member
done <"$pkg/SHA256SUMS"

no_network() {
    routes4=$(ip -4 route show table all) || fail ipv4-check
    routes6=$(ip -6 route show table all) || fail ipv6-check
    links=$(ip -o link show up) || fail link-check
    printf '%s\n' "$routes4" "$routes6" | awk 'NF && !/ dev lo( |$)/ {exit 1}' || fail routed-guest
    printf '%s\n' "$links" | awk 'NF && $2!="lo:" {exit 1}' || fail non-loopback-link
}
no_network
work=$(mktemp -d "$base/.hl-check.XXXXXX") || fail mktemp
case "$work" in "$base"/.hl-check.??????) ;; *) fail unexpected-temp-path ;; esac
[ "$(readlink -f "$work")" = "$work" ] && [ "$(stat -c %u:%a "$work")" = "$owner:700" ] || fail temp-permissions
identity=$(stat -c %d:%i "$work")
step=prepare
# Bound cleanup to this invocation's private directory. Never follow a
# replaced path or descend into a new mount. Keep ambiguous state for review.
cleanup() {
    rc=$?
    trap - EXIT HUP INT TERM
    if [ "$rc" != 0 ]; then echo "BLOCK phase-$step" >&2; fi
    [ "$(readlink -f "$work")" = "$work" ] && [ "$(stat -c %d:%i "$work")" = "$identity" ] || fail temp-changed
    awk -v p="$work" '$5==p || index($5,p"/")==1 {exit 1}' /proc/self/mountinfo || fail unexpected-mount
    cd -P "$work" || fail temp-inaccessible
    [ "$(stat -c %d:%i .)" = "$identity" ] || fail temp-moved
    # Paths in the disposable image are shell-safe package names and fixtures.
    # Do not use a recursive remove, even for a failed run.
    find . -xdev -depth > .cleanup-list || fail cleanup-list
    while IFS= read -r path; do
        case "$path" in .|./.cleanup-list) continue ;; *[!a-zA-Z0-9_./-]*|*/../*|*/..) fail unsafe-cleanup-path ;;
            ./*) ;; *) fail unsafe-cleanup-path ;; esac
        if [ -L "$path" ] || [ -f "$path" ]; then rm "$path" || fail cleanup-file
        elif [ -d "$path" ]; then rmdir "$path" || fail cleanup-directory
        else fail unexpected-cleanup-object
        fi
    done < .cleanup-list
    rm .cleanup-list || fail cleanup-list
    cd -P "$base" || fail scratch-inaccessible
    [ "$(stat -c %d:%i "$work")" = "$identity" ] && rmdir "$work" || fail cleanup-root
    if [ "$rc" = 0 ]; then ok disposable-directory-removed; fi
    exit "$rc"
}
trap cleanup EXIT
trap 'exit 1' HUP INT TERM
cd -P "$work"
export HOME="$work" TMPDIR="$work"
image=$work/image
cfg=$work/private
volume=$image/mnt/hl-data
app=$volume/apps/hl-home
ledger=$volume/.homelab-lifecycle
init=$image/etc/init.d/homelab-observe
start=$image/etc/rc.d/S95homelab-observe
stop=$image/etc/rc.d/K10homelab-observe
(cd "$pkg" && sha256sum -c SHA256SUMS >/dev/null) || fail package-checksums
"$manager" package >package-report
version=$(cat "$pkg/BUNDLE.sha256")
printf '%s\n' "$version" | grep -Eq '^[a-f0-9]{64}$' || fail bundle-id
mkdir -m 700 "$image" "$cfg"
mkdir -p "$image/etc/init.d" "$image/etc/rc.d" "$image/lib/upgrade/keep.d" "$volume/apps"
echo independent > "$volume/apps/not-managed"
echo existing > "$image/etc/init.d/existing"
echo untouched > "$image/etc/network"
for example in site offline; do
    dst=$cfg/site.json
    if [ "$example" = offline ]; then dst=$image/.hlctl-offline.json; fi
    sed 's/REPLACE-WITH-VERIFIED-ID/00000000-0000-4000-8000-000000000099/g' \
        "$pkg/examples/$example.example.json" >"$dst"
done
cp "$pkg/examples/observe.example.json" "$cfg/observe.json"
openssl rand -hex 28 | "$pkg/bundle/homelab-observe" -init-auth -out "$cfg/auth.json" >auth-report 2>&1
"$manager" check "$cfg" >check-report
ok archive-and-synthetic-configuration

# Compare structure, owners, permissions, link targets and regular file bytes.
# Preserve find/sort exit status independently of any digest command.
inventory() (
    cd "$image"
    find . -xdev >"$work/paths"
    sort "$work/paths" >"$work/sorted"
    while IFS= read -r path; do
        stat -c '%n:%u:%g:%a:%F' "$path"
        if [ -L "$path" ]; then readlink "$path"
        elif [ -f "$path" ]; then sha256sum "$path"
        elif [ ! -d "$path" ]; then fail unexpected-object
        fi
    done <"$work/sorted" >"$work/$1"
)
field() { jsonfilter -i "$1" -e "@.$2"; }
unchanged() { inventory after; cmp "$1" after >/dev/null || fail "changed-$step"; }
deny() {
    step=deny-$1
    shift
    inventory before
    if "$manager" trial "$@" -root "$image" >denial 2>&1; then fail "$step"; fi
    unchanged before
    ok "$step"
}
plan() {
    step=plan-$1
    inventory before
    "$manager" trial plan "$@" -root "$image" >proposal
    unchanged before
    approved=$(field proposal planDigest)
    printf '%s\n' "$approved" | grep -Eq '^[a-f0-9]{64}$' || fail missing-plan
}
apply() {
    step=apply-$1
    "$manager" trial "$@" -root "$image" -confirm-plan "$approved" >result
    [ "$(field result phase)" = "$(field proposal targetPhase)" ] || fail phase
    ok "trial-$1"
}
verify() {
    step=verify-$1
    inventory before
    "$manager" trial verify -root "$image" >review
    unchanged before
    [ "$(field review phase)" = "$1" ] && [ "$(field review bootRegistered)" = "$2" ] || fail unexpected-state
    if [ "$1" = installed ]; then
        [ "$(field review release)" = "$version" ] || fail unexpected-version
        cmp "$pkg/bundle/homelab-observe" "$app/homelab-observe" >/dev/null || fail unexpected-binary
    fi
    for file in site.json observe.json auth.json; do
        cmp "$cfg/$file" "$app/$file" >/dev/null || fail changed-profile
    done
}
withdraw() {
    plan disable
    apply disable
    [ ! -x "$app/homelab-observe" ] || fail still-executable
    deny premature-purge plan purge
    plan uninstall
    deny implicit-removal uninstall -confirm-plan "$approved"
    apply uninstall -keep-data
    verify retained false
    absent "$app/homelab-observe" && absent "$app/dist" || fail retained-code
    ok retained-profile
}

inventory initial
plan install -config "$cfg"
deny missing-plan install -config "$cfg"
deny wrong-plan install -config "$cfg" -confirm-plan "$(printf '%064d' 0)"
apply install -config "$cfg"
verify installed false
absent "$init" && absent "$start" && absent "$stop" || fail implicit-registration
deny same-version plan upgrade

echo foreign >"$init"
deny existing-service plan register
rm "$init"
plan register
apply register
verify installed true
/bin/sh -n "$init"
for link in "$start" "$stop"; do
    [ -L "$link" ] && [ "$(readlink "$link")" = ../init.d/homelab-observe ] || fail boot-link
done
absent "$image/lib/upgrade/keep.d/homelab-observe" || fail unexpected-keep-file
deny still-registered plan disable
plan unregister
apply unregister
verify installed false
absent "$init" && absent "$start" && absent "$stop" && absent "$ledger/boot-registration.json" || fail registration-residue
ok registration-reversed

withdraw
plan install
apply install
verify installed false
ok retained-reinstall
withdraw

plan purge
revision=$(field proposal revision)
printf '%s\n' "$revision" | grep -Eq '^[a-f0-9]{32}$' || fail purge-revision
deny missing-purge-confirmation purge -confirm-plan "$approved"
echo foreign > "$ledger/unknown"
deny unrelated-file purge -confirm-plan "$approved" -confirm-purge "$revision"
rm "$ledger/unknown"
apply purge -confirm-purge "$revision"
step=final-inventory
absent "$app" && absent "$ledger" && absent "$volume/.homelab-cleanup.json" || fail purge-residue
"$manager" trial plan purge -root "$image" >empty
[ "$(field empty phase)" = clean ] || fail expected-clean
unchanged initial
no_network
ok complete-inventory-restored
