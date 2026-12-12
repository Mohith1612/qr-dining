# Overnight soak rehearsal

Last verified: 2026-12-12. This was a rehearsal on a shared hobby VM, not production. The first run covers one night and at most 16 concurrent simulated tables; its results do not establish production capacity.

## Stack and boundaries

The compose project `qr-soak` lives at `/data/qr-soak`. It uses the VM's system Docker daemon through the `docker` group. Four long-running containers are `qr_soak_cloudflared` (128 MB limit), `qr_soak_app` (512 MB), `qr_soak_postgres` (512 MB), and `qr_soak_redis` (192 MB, with Redis maxmemory 128 MB). The load driver is `qr_soak_driver`. The edge network connects the tunnel, app and driver; the internal backend network connects the app, Postgres and Redis. The stack has its own Cloudflare tunnel at https://qr-soak.mohith16.com; its token is held in a Docker secret file outside the repo. Other tenants share the VM. Do not touch containers outside `qr_soak_*`, including `proxy_nginx` and `pdg-cloudflared`.

| | Rehearsal | Production |
|---|---|---|
| Location | `/data/qr-soak` | `/opt/qr-dining` |
| Edge | Tunnel directly to one app | Shared nginx, two app instances ([Operations](OPERATIONS.md#deployment-shape)) |
| Metrics | `/metrics` publicly accessible through the tunnel: soak-only exposure | nginx denies external access (`deploy/vm/nginx/qr-dining-beta.conf:212-216`) |
| Deploy | Manual compose recreation of the app | Deploy agent ([Operations](OPERATIONS.md#automatic-deployment)) |
| Alerting | No alerting, dead man's switch or Telegram | See [Operations](OPERATIONS.md#metrics-and-alerts) |
| Backups | Manual, `BACKUP_PROVIDER=local`, under `/data/qr-soak/backups` | Nightly offsite backups; see [Recovery](RECOVERY.md) |
| Rate limit | Default 60 per client IP; simulated devices used distinct addresses | Set for the shared venue address before service, as below |

## Start, stop and resume

From `/data/qr-soak`, run `docker compose up -d` to start the stack and `docker compose stop` to stop it. Do not use `down -v`.

To resume load, choose an end time understood by `date -d`:

```bash
cd /data/qr-soak/soak
rm -f ABORTED STOP
END_EPOCH=$(date -d '<end time>' +%s) PHASES="8:30 16:30 0:10" setsid nohup ./soak2.sh >/dev/null 2>&1 < /dev/null &
# Start the sampler if it is not running:
setsid nohup ./sample.sh >/dev/null 2>&1 < /dev/null &
```

Stop load from that directory with `touch STOP`, `kill $(pgrep -f '^/bin/bash ./sample.sh')`, and `docker stop qr_soak_driver`. The sampler aborts on whole-VM MemAvailable below 600 MB or load1 above 1.8 twice consecutively; other tenants can trigger that guard.

## Images and load

The first run had load from 2026-12-11 19:08 to 2026-12-12 01:57 UTC. Its 87 five-minute samples continued through 02:17 UTC, including four idle samples after load stopped. Seed, smoke and initial load used `sha-f175e99`; a redeploy and rollback probe moved `sha-f175e99` → `sha-c211287` → `sha-f175e99` → `sha-c211287`. Subsequent load used `sha-c211287`.

A second, short soak ran on the newest image, `sha-325587f` (revision `325587f6`), from 02:19 to 03:06 UTC on 2026-12-12: 25 minutes at 8 workers, then 20 minutes at 16 workers, with the driver stopped gracefully at the end. Pre-flight `/app/migrate pending` exited 0 (version 40, nothing pending) and the app recreation was healthy in under 60 seconds. Over its 9 five-minute samples the driver sent 10,950 requests with 0 failed and a worst p95 of 22 ms. Readiness returned 200 in every sample, the app logged 0 error-level lines and no HTTP 500 appeared in the 50 minutes. Load1 peaked at 0.56 and app memory was 16 MB. The stack was left running on `sha-325587f`. Backup and restore were not repeated on this image, and no rollback was needed.

The driver cycled 8 workers, 16 workers and 10 minutes idle. Each simulated table scanned, joined, used websockets, ordered, followed staff fulfillment and paid cash. Worker 0 used the public URL; the others used the Docker network with distinct forwarded addresses per device.

| Phase | Samples | Requests | Failed | Maximum p95 |
|---|---:|---:|---:|---:|
| 8 workers | 49 | 47,431 | 68 | 67 ms (first sample after a restart) |
| 16 workers | 24 | 39,161 | 255 | 22 ms |
| Idle | remaining | 0 | 0 | — |

Across the run there were 89,474 requests, 323 failures, no driver 5xx or 429, and readiness returned 200 in every sample. The soak driver's measurements recorded a mean p95 of 18 ms and p99 mostly 20–45 ms. The soak driver's measurement attributes all 323 failures to `POST /sessions` returning 409 `SESSION_ALREADY_ACTIVE` after the harness killed a driver mid-session. The driver's measurements also recorded about 13,000 sessions started, 12,349 verified closed, 405,000 websocket events, about 36,000 drops, 13,000 reconnects and no failed dials.

App CPU peaked at 4.2% and memory at 30 MB; Postgres memory peaked at 346 MB including page cache, with at most 8 connections and a 91 MB database at the end. Redis used 1.6 MB. Whole-VM MemAvailable stayed above 9.5 GB. Load1 reached 3.04 then 4.24, triggering the guard and stopping the controller at 01:57 UTC. Another tenant is an inferred cause, not a confirmed one.

## Backup, restore and deployment probes

A local backup under 16-worker load completed successfully; the soak driver's measurements recorded a size of 1.97 MB and a matching manifest checksum. The soak driver's measurements of a scratch restore recorded 694 sessions, 993 orders, 618 payments, schema version 40 with dirty=false, and a rejected audit-log update. A production-style restore against the rehearsal database succeeded, with schema version 40 and dirty=false, and the restarted app became ready. The soak driver's measurements recorded the same counts and rejected audit-log update. The backup files appeared root-owned to the operator and the backup path had a duplicated directory component; this cosmetic observation was not filed.

The soak driver's measurement recorded migration preflight reporting version 40 up to date. Manual recreation on `sha-c211287` became healthy in 5.7 seconds (driver measurement). Rollback and forward swaps were healthy; the probe saw two 502 responses across the two swaps, with the remaining 88 responses 200. This was a single replica.

## Lifecycle timer checks

The soak driver's measurements showed host transfer after 180 seconds, idle transition to awaiting reactivation at about 6 minutes, and abandonment with table release at about 12 minutes. A guest snapshot reactivated an idle session and an order succeeded; the stale cleaner also abandoned previously open sessions.

## Defects

The following issues were found during the rehearsal and are closed: #40 closed-session snapshot contract mismatch; #41 active-sessions gauge never set; #42 duplicate log level; #45 NUL input causing 500; #46 cross-restaurant cart item accepted; #47 unbounded input sizes. #53 remains open for the rate-limit default.

The second soak re-checked four of the six fixes by hand on `sha-325587f`: a NUL in `display_name` now returns 400 (#45); a menu item from another branch in the cart now returns 404 (#46); an oversized note (100k, body cap 65,536 bytes), an idempotency key over 128 characters and 501 order lines each return 400 (#47); and `active_sessions_total` reads 3 with sessions live (#41). Two were not re-checked as fixed. For #40, a closed session's guest still gets 401 `credential_revoked`; that behaviour is unchanged and is the documented contract (`docs/ARCHITECTURE.md:182`). #42, the duplicate `level` key on the settlement-stalled log line, was not triggered again.

## Rate limit sizing

`RATE_LIMIT_RPM` defaults to 60 requests per minute per client IP (`backend/internal/config/config.go:172`, `backend/internal/middleware/ratelimit.go:71`). Guest, staff and platform routes use the same per-IP bucket (`backend/internal/server/server.go:202`, `backend/internal/server/server.go:292`, `backend/internal/server/server.go:390`, `backend/internal/redis/ratelimit.go:33-37`). Guests and staff tablets behind venue Wi-Fi therefore share it. The driver measured roughly 60 requests for ten guests reaching the cart.

Before the first service, set `RATE_LIMIT_RPM` in `/opt/qr-dining/.env`, which the app compose service reads (`deploy/vm/docker-compose.yml:53`). Allow at least 60 requests per minute per table seated at once; 1000 covers 16 tables. The largest five-minute sample at 16 tables contained 1,998 requests, roughly 400 per minute across the venue or 25 per table per minute, at a six-second mean think time. This advice is based on one simulated night, not a real room; the shared bucket was not load-tested because simulated devices had distinct addresses. The code default remains the decision in #53.

## Not exercised

- Real payment provider or webhooks, R2 uploads, platform admin and MFA, loyalty and promotions, menu edits mid-session, staff logout revocation, PIN reset, and tenant suspension.
- Redis or Postgres restart under load, multiple replicas, nginx in front of the app, shared-NAT load at the default limit, or `AUTH_RATE_LIMIT_RPM` at shift start.
- The automatic deploy agent and its cron, CI gate and Telegram path; a migration-bearing deploy; or a failing-health rollback.
- More than 16 concurrent tables, runs beyond 6.8 hours, or the planned 08:30 IST end: the load guard stopped the first run early, and the second soak lasted 45 minutes of load.

## Evidence

Under `/data/qr-soak/soak`, the retained evidence includes `metrics.csv`, `driver-errors.jsonl`, `guard.log`, `phases.log`, `probe-rollback.txt`, restore logs, `backup-run1.log` and `README.md`. The `app_log_errors_5m` column counted only error level until 21:30 UTC, then error, critical, fatal and panic.
