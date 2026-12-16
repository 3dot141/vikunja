# Native APNs push (`pkg/apns`)

Vikunja natively registers Atask devices and delivers task reminders and daily
summaries through Apple APNs. Credentials live only in configuration/environment;
the module stays disabled when they are absent.

## Configuration

| Key | Env | Default |
|---|---|---|
| `apns.enabled` | `VIKUNJA_APNS_ENABLED` | unset (auto-enable) |
| `apns.team_id` | `VIKUNJA_APNS_TEAM_ID` | empty |
| `apns.key_id` | `VIKUNJA_APNS_KEY_ID` | empty |
| `apns.private_key_path` | `VIKUNJA_APNS_PRIVATE_KEY_PATH` | empty |
| `apns.bundle_id` | `VIKUNJA_APNS_BUNDLE_ID` | `com.yes365.atask` |
| `apns.poll_interval` | `VIKUNJA_APNS_POLL_INTERVAL` | `30s` |
| `apns.trigger_lookback` | `VIKUNJA_APNS_TRIGGER_LOOKBACK` | `2m` |
| `apns.trigger_grace` | `VIKUNJA_APNS_TRIGGER_GRACE` | `15s` |
| `apns.default_timezone` | `VIKUNJA_APNS_DEFAULT_TIMEZONE` | `Asia/Shanghai` |
| `apns.sandbox_host` | `VIKUNJA_APNS_SANDBOX_HOST` | `https://api.sandbox.push.apple.com` |
| `apns.production_host` | `VIKUNJA_APNS_PRODUCTION_HOST` | `https://api.push.apple.com` |

### Enable rule

- When `apns.enabled` is **explicitly set**, its boolean value is used, but APNs
  still requires `team_id`, `key_id` and `private_key_path` to all be non-empty;
  `true` without complete credentials logs a warning and stays disabled, and an
  explicit `false` disables APNs even when credentials exist.
- When `apns.enabled` is **unset**, APNs auto-enables only when `team_id`,
  `key_id` and `private_key_path` are all non-empty; otherwise it is disabled.

The private key is an Apple `.p8` PKCS#8 ECDSA P-256 key. Provider JWTs are
ES256 and cached for 45 minutes. Requests use HTTP/2 and choose the sandbox or
production host from the device's registered `environment`.

## REST API (authenticated user JWT or API token)

All routes isolate rows by the authenticated user ID:

- `POST /api/v1/user/push-devices` — upsert a device by `device_token`; an
  existing token is reassigned to the current user and preferences update.
  Returns `{"ok":true,"apns_enabled":bool,"device":{...}}`.
- `GET /api/v1/user/push-devices` — list the current user's devices with tokens
  masked as first 6 + `...` + last 4, plus `apns_enabled`.
- `DELETE /api/v1/user/push-devices/:token` — idempotently delete only a device
  owned by the current user; returns `{"ok":true}`.

Device tokens must be valid hexadecimal (16–255 chars, normalized to lowercase);
`environment` must be `sandbox` or `production`; `platform` is `ios` or `macos`.
API tokens may use these account routes even though sibling `/user/*` routes are
excluded from Vikunja's scoped token route table; ownership still comes from the
validated token's owner.

## Scheduler

`apns.StartScheduler` starts with the `web` command and stops gracefully on
shutdown. Every poll it:

- loads each user's accessible, unfinished, non-trashed (filters `deleted_at`),
  non-hidden (`<!-- vicu-` metadata) tasks;
- fires explicit reminders (absolute or `relative_to` + `relative_period`) and
  concrete `due_date` fallbacks, excluding all-day `23:59:59`/`00:00:00` dates,
  inside `[now - lookback, now + grace]`;
- fires per-device morning/afternoon summaries in the device timezone, skipping
  slots with zero pending tasks;
- records successful deliveries in `apns_deliveries` so retries/restarts do not
  resend and rescheduled reminders fire under a new timestamp key; records older
  than 30 days are pruned;
- deletes devices when APNs returns `410 Unregistered` or `400 BadDeviceToken`.

## Tables and migration

Migration `20261216223000` creates `apns_devices` and `apns_deliveries`; the
tables are also included in the fresh-install schema. Tables work on SQLite,
MySQL and PostgreSQL.

## Build notes

The frontend is embedded from `frontend/dist` via `//go:embed all:dist`. For a
release-style static Linux binary:

```sh
cd frontend && pnpm install --frozen-lockfile && pnpm run build && cd ..
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -tags "osusergo netgo" -o vikunja .
```

For a full self-contained build (frontend + static API binary), use the
repository `Dockerfile`: `docker build -t vikunja-apns .`. The Docker builder
runs the frontend build first so the embedded `frontend/dist` contains real
assets, then cross-compiles via xgo with `osusergo netgo`. Because the bundled
SQLite driver needs CGO at runtime, a `CGO_ENABLED=0` binary uses MySQL or
PostgreSQL; SQLite instances should keep the standard CGO/xgo build.
