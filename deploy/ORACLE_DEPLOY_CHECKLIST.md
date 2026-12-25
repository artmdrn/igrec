# Oracle Deployment Checklist

This checklist is for deploying `igrec` to Oracle with Cloudflare DNS/email routing, Resend outbound mail, and GitHub Actions deploy.

## 1) Required state before deploy

- Oracle host reachable by SSH as `ubuntu` and app directory exists at `/opt/igrec`.
- Systemd unit installed: `deploy/systemd/igrec.service`.
- Nginx site installed: `deploy/nginx/igrec.net`.
- Cloudflare zone active for `igrec.net` with proxied `A` records for `@` and `www`.
- Cloudflare Email Routing enabled and inbound worker route configured.
- Resend domain `igrec.net` verified (SPF/DKIM green in Resend dashboard).
- GitHub repo secrets set:
  - `ORACLE_HOST`
  - `ORACLE_USER`
  - `ORACLE_SSH_KEY`
  - `CLOUDFLARE_ORIGIN_CERT`
  - `CLOUDFLARE_ORIGIN_KEY`

## 2) Cloudflare origin certificate

Create a Cloudflare Origin CA certificate for `igrec.net` and
`*.igrec.net`, then store the PEM certificate and private key as the
GitHub environment secrets `CLOUDFLARE_ORIGIN_CERT` and
`CLOUDFLARE_ORIGIN_KEY`. The Deploy workflow installs them on Oracle at:

- `/etc/ssl/cloudflare/igrec.net.pem`
- `/etc/ssl/cloudflare/igrec.net.key`

After the first successful deploy, set Cloudflare SSL/TLS encryption mode
to `Full (strict)` for the zone.

For exposed or stale credentials, follow the key rotation runbook:
`deploy/KEY_ROTATION.md`.

## 3) One-command post-deploy verification sequence

Run this after the GitHub Deploy workflow finishes:

```sh
curl -fsS https://igrec.net/healthz \
  && curl -fsSI https://igrec.net/ | head -n 1 \
  && curl -fsSI https://igrec.net/login | head -n 1 \
  && curl -fsSI https://igrec.net/api/@nobody/words | head -n 1
```

Expected results:

- `/healthz` returns body `ok`.
- `/` returns `HTTP/2 200`.
- `/login` returns `HTTP/2 200`.
- `/api/@nobody/words` returns `HTTP/2 404` (route reachable, user missing).

## 4) Operational checks on Oracle host

```sh
ssh ubuntu@79.72.31.189 'systemctl status igrec --no-pager; sudo nginx -t; sudo test -s /etc/ssl/cloudflare/igrec.net.pem; sudo test -s /etc/ssl/cloudflare/igrec.net.key'
```

- `igrec.service` is active.
- `nginx -t` reports config is successful.
- Origin certificate and key files exist.

Deploy also installs and starts three timers. `systemctl list-timers
'igrec*'` should show all of them:

- `igrec-daily-email.timer`: daily prompts by email and push.
- `igrec-activitypub-retry.timer`: failed fediverse deliveries, and the
  announcement of an account move, every 10 minutes.
- `igrec-backup.timer`: nightly database backup, see `deploy/BACKUPS.md`.

To run one of the program's commands by hand, give it the service's
environment. This prints an invite link:

```sh
sudo systemd-run --wait --pipe -p User=igrec -p WorkingDirectory=/opt/igrec/src \
  -p EnvironmentFile=/opt/igrec/.env /opt/igrec/bin/igrec create-invite
```

## 5) Email path checks

- Magic-link sender uses `LOGIN_EMAIL_FROM` (`!@igrec.net` path).
- Daily nudge sender uses `DAILY_EMAIL_FROM` (`_@igrec.net` path).
- Inbound reply route forwards to the Cloudflare worker and reaches `/inbound/email`.

## 6) Rollback

The Deploy workflow runs `deploy/release.sh` on the host. It builds and
tests next to the running version, so a failed build changes nothing. If
the new version is not healthy within about 20 seconds, the script puts
the previous source, binary and nginx site back and restarts
`igrec.service`. Confirm service health with sections 3 and 4, then fix
the failed commit before running Deploy again.

To go back by hand after a deploy that passed its checks, use the
commands in `deploy/V2_SWITCHOVER.md` under Rollback.
