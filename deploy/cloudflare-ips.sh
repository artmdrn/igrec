#!/usr/bin/env bash
# Writes the nginx include that names Cloudflare's address ranges, as Cloudflare
# publishes them. nginx then believes the visitor address in CF-Connecting-IP
# only when a request really comes from Cloudflare. Both deploy scripts run
# this on the server; an existing file stays when Cloudflare cannot be reached.
#
# Usage: sudo ./deploy/cloudflare-ips.sh [target file]
set -euo pipefail
target=${1:-/etc/nginx/snippets/igrec-cloudflare.conf}

v4=$(curl -fsS -m 20 https://www.cloudflare.com/ips-v4)
v6=$(curl -fsS -m 20 https://www.cloudflare.com/ips-v6)
if [ -z "$v4" ] || [ -z "$v6" ]; then
  echo "Cloudflare returned no address ranges" >&2
  exit 1
fi

new=$(mktemp)
trap 'rm -f "$new"' EXIT
{
  echo "# Written by deploy/cloudflare-ips.sh on $(date -u +%F)."
  echo "real_ip_header CF-Connecting-IP;"
  echo 'proxy_set_header CF-Connecting-IP "";'
} > "$new"
set -f
for range in $v4 $v6; do
  if ! [[ $range =~ ^([0-9]+\.[0-9.]+|[0-9a-f]+:[0-9a-f:]+)/[1-9][0-9]*$ ]]; then
    echo "not an address range from Cloudflare: ${range:0:80}" >&2
    exit 1
  fi
  echo "set_real_ip_from $range;" >> "$new"
done
install -D -m 644 "$new" "$target"
echo "Wrote $(grep -c set_real_ip_from "$target") ranges to $target"
