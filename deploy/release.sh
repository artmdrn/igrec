#!/usr/bin/env bash
# Runs on the server, started by the Deploy workflow. Builds the uploaded
# source next to the running version, swaps source, binary and configuration
# together, and puts all of them back if the new version is not healthy.
#
# The source belongs to the release: v1 reads its templates from there.
set -Eeuo pipefail

archive=${1:-/tmp/igrec-deploy.tgz}
root=${IGREC_ROOT:-} # only for deploy/release_test.sh
app=$root/opt/igrec
units=$root/etc/systemd/system
site=$root/etc/nginx/sites-available/igrec.net

sudo mkdir -p "$app/bin" "$app/data/uploads" "$app/data/backups"
sudo rm -rf "$app/src.new"
sudo mkdir "$app/src.new"
sudo tar -xzf "$archive" -C "$app/src.new"
sudo chown -R "$(id -un):$(id -gn)" "$app/src.new"
cd "$app/src.new"
go test ./...
CGO_ENABLED=1 go build -o igrec.new ./cmd/igrec

healthy() {
  local try
  for try in $(seq 20); do
    if systemctl is-active --quiet igrec &&
      curl -fsS -m 5 -H 'Host: igrec.net' http://127.0.0.1/healthz >/dev/null &&
      curl -fsSk -m 5 -H 'Host: igrec.net' https://127.0.0.1/healthz >/dev/null &&
      curl -fsS -m 5 -H 'Host: igrec.net' http://127.0.0.1/ >/dev/null; then
      return 0
    fi
    sleep 1
  done
  return 1
}

rollback() {
  local status=$?
  trap - ERR
  set +e
  echo "Deploy failed; restoring the previous version"
  cd "$app"
  if sudo test -d "$app/src.previous"; then
    sudo rm -rf "$app/src"
    sudo mv "$app/src.previous" "$app/src"
  fi
  if sudo test -f "$app/bin/igrec.previous"; then
    sudo cp -a "$app/bin/igrec.previous" "$app/bin/igrec"
  fi
  if sudo test -f "$site.previous"; then
    sudo cp "$site.previous" "$site"
    sudo nginx -t && sudo systemctl reload nginx
  fi
  sudo systemctl restart igrec
  if healthy; then
    echo "The previous version is running again"
  else
    echo "The previous version is NOT healthy; check: journalctl -u igrec -n 50"
  fi
  exit "$status"
}

if sudo test -f "$app/bin/igrec"; then
  sudo cp -a "$app/bin/igrec" "$app/bin/igrec.previous"
fi
if sudo test -f "$site"; then
  sudo cp "$site" "$site.previous"
fi
sudo rm -rf "$app/src.previous"

trap rollback ERR
if sudo test -d "$app/src"; then
  sudo mv "$app/src" "$app/src.previous"
fi
sudo mv "$app/src.new" "$app/src"
cd "$app/src"
# Not cp: the running binary cannot be written to, only replaced.
sudo mv igrec.new "$app/bin/igrec"
sudo chown -R igrec:igrec "$app"
sudo chmod 755 "$app/bin/igrec"

for unit in igrec igrec-daily-email igrec-activitypub-retry igrec-backup; do
  sudo cp "deploy/systemd/$unit".* "$units/"
done
sudo bash deploy/cloudflare-ips.sh "$root/etc/nginx/snippets/igrec-cloudflare.conf" ||
  echo "WARNING: no new Cloudflare address ranges; run deploy/cloudflare-ips.sh again later"
sudo cp deploy/nginx/igrec.net "$site"
sudo ln -sf "$site" "$root/etc/nginx/sites-enabled/igrec.net"
sudo systemctl daemon-reload
sudo nginx -t
sudo systemctl reload nginx
sudo systemctl restart igrec
healthy
sudo systemctl enable --now igrec-daily-email.timer igrec-activitypub-retry.timer igrec-backup.timer
trap - ERR
echo "Deployed. The version before it stays in src.previous and igrec.previous."
