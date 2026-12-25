#!/usr/bin/env bash
# Runs release.sh against a temporary directory with stand-ins for the system
# commands, and checks what is live after a good and after a broken release.
set -euo pipefail
cd "$(dirname "$0")/.."
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
mkdir -p "$work/stubs"
export IGREC_ROOT=$work/root PATH=$work/stubs:$PATH TEST_LOG=$work/log CLOUDFLARE_V4=$work/ips-v4
printf '192.0.2.0/24\n198.51.100.0/24' > "$CLOUDFLARE_V4"

stub() { printf '#!/usr/bin/env bash\n%s\n' "$2" > "$work/stubs/$1"; chmod +x "$work/stubs/$1"; }
stub sudo 'exec "$@"'
stub chown 'exit 0'
stub sleep 'exit 0'
stub nginx 'exit 0'
stub systemctl 'echo "systemctl $*" >> "$TEST_LOG"'
stub go 'if [ "$1" = build ]; then cp version igrec.new; fi'
# The app answers like v1: only while the source of the same version is there.
stub curl 'case "$*" in
  *cloudflare.com/ips-v4) cat "$CLOUDFLARE_V4"; exit ;;
  *cloudflare.com/ips-v6) echo 2001:db8::/32; exit ;;
esac
cd "$IGREC_ROOT/opt/igrec"; [ "$(cat bin/igrec)" = "$(cat src/version)" ] && [ "$(cat bin/igrec)" != broken ]'

archive() {
  rm -rf "$work/tree"
  mkdir -p "$work/tree/deploy"
  cp -r deploy/systemd deploy/nginx deploy/cloudflare-ips.sh "$work/tree/deploy/"
  echo "$1" > "$work/tree/version"
  echo "# $1" >> "$work/tree/deploy/nginx/igrec.net"
  tar -C "$work/tree" -czf "$work/$1.tgz" .
}
expect_live() {
  local app=$IGREC_ROOT/opt/igrec live
  live="$(cat "$app/bin/igrec") $(cat "$app/src/version") $(tail -n 1 "$IGREC_ROOT/etc/nginx/sites-available/igrec.net")"
  [ "$live" = "$1 $1 # $1" ] || { echo "FAIL: $2: live is '$live', want $1"; exit 1; }
  echo "ok: $2"
}
release() { bash deploy/release.sh "$work/$1.tgz" > "$work/out" 2>&1; }

mkdir -p "$IGREC_ROOT"/opt/igrec "$IGREC_ROOT"/etc/{systemd/system,nginx/sites-available,nginx/sites-enabled}
for version in one two broken; do archive "$version"; done

release one || { cat "$work/out"; exit 1; }
expect_live one "first release"
ranges=$IGREC_ROOT/etc/nginx/snippets/igrec-cloudflare.conf
[ "$(grep -c '^set_real_ip_from .*;$' "$ranges")" = 3 ]
echo "ok: Cloudflare ranges installed"

cp "$ranges" "$work/ranges"
for answer in "" "<html>try again</html>" "192.0.2.0/24; deny all" "0.0.0.0/0"; do
  echo "$answer" > "$CLOUDFLARE_V4"
  if bash deploy/cloudflare-ips.sh "$ranges" > /dev/null 2>&1; then echo "FAIL: accepted '$answer'"; exit 1; fi
  cmp "$ranges" "$work/ranges"
done
echo "ok: a bad answer keeps the ranges"

release two || { cat "$work/out"; exit 1; }
expect_live two "second release"
grep -q "WARNING: no new Cloudflare" "$work/out"
cmp "$ranges" "$work/ranges"
grep -q 'enable --now igrec-daily-email.timer igrec-activitypub-retry.timer igrec-backup.timer' "$TEST_LOG"
for unit in igrec.service igrec-{daily-email,activitypub-retry,backup}.{service,timer}; do
  test -f "$IGREC_ROOT/etc/systemd/system/$unit"
done
echo "ok: units installed"

if release broken; then echo "FAIL: broken release reported success"; exit 1; fi
grep -q 'previous version is running again' "$work/out"
expect_live two "broken release rolled back"

stub nginx 'exit 1'
if release one; then echo "FAIL: bad nginx config reported success"; exit 1; fi
expect_live two "bad nginx config rolled back"
stub nginx 'exit 0'

stub go 'exit 1'
if release one; then echo "FAIL: failing tests reported success"; exit 1; fi
expect_live two "failing tests change nothing"
