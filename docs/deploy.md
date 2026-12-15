# Deployment guide

## Requirements

Use a dedicated host with Docker and the Compose plugin. Install the App
only on trusted private repositories. The bundled [Compose file](../docker-compose.yml)
mounts the host Docker socket into gharp **and each runner**. Workflow
code can control the host. See [Security](../SECURITY.md).

## 1. Get the code

```bash
git clone https://github.com/muhac/actions-runner-pool
cd actions-runner-pool
cp .env.example .env
```

Set `BASE_URL` and a random `ADMIN_TOKEN` in `.env`. Use `openssl rand -hex 32`
to generate a token. Protect the file and keep it out of version control.
See the [configuration reference](configuration.md) for overrides.

## 2. Provide a public HTTPS URL

Route a stable URL such as `https://gharp.example.com` to gharp on port
8080. GitHub needs access to `POST /github/webhook`. Your browser needs
`/setup` and `/github/app/callback` during setup. Restrict other routes
to your own network where possible.

- **Production** — Terminate TLS at a reverse proxy or use a named
  Cloudflare Tunnel or Tailscale Funnel.
- **Development** — Run `cloudflared tunnel --url http://localhost:8080`
  or `ngrok http 8080` and copy the HTTPS URL to `BASE_URL`. If the
  hostname changes, follow [Changing the public URL](#changing-the-public-url).

To change only the host port, keep `PORT=8080` in `.env` and edit the
Compose port mapping (for example, `"9090:8080"`). The container health
check expects port 8080.

## 3. Boot the stack

Choose the published image or build locally.

```bash
# Published image
docker compose pull
docker compose up -d --no-build

# Local build
docker compose up -d --build
```

Check `docker compose ps` and `docker compose logs gharp`. The default
mounts provide access to the Docker daemon (`/var/run/docker.sock`),
persistent SQLite storage (`gharp-data` at `/data`) and runner workdirs
(`/tmp/gharp` at the same path on the host and in gharp).

## 4. Create the GitHub App

Find the most recent `setup_link=` line. It appears at every log level
when setup is needed.

```bash
docker logs gharp 2>&1 | grep setup_link
```

1. Open the link in a browser. Without a valid token, `/setup` returns
   `403`. A generated link expires on restart. If you set `SETUP_TOKEN`,
   substitute its value for `<SETUP_TOKEN>` in the log. Treat a fixed
   token as a long-lived secret because it works again after a URL change.
2. Click **Create GitHub App** and confirm on GitHub. The callback stores
   the App credentials in SQLite. Finish within ten minutes of opening
   the form. If the callback fails, retry while the state and code are
   valid. If the code was consumed or the state expired, start again
   from the current setup link.
3. Click **Install on GitHub** and choose repositories. Add or remove
   repositories later in the installation settings on GitHub.

After setup, `/setup` shows the install link without a token and the
callback returns `409`. If you rename the App later, the stored link
may be stale. Use the App's current installation page on GitHub.

### Changing the public URL

Changing `BASE_URL` leaves the existing App pointing at the old address.
If you see `BASE_URL drift`, either restore the previous value or open
the new setup link and install a replacement App. Verify the new App
before retiring the old one. **Keep the data volume**. gharp can replace
the stored App when the URL changes.

## 5. Verify end-to-end

Push the [example workflow](../README.md#4-add-a-workflow) to an installed
repository. Look for `dispatch: runner launched` in `docker logs gharp`
and check the result in Actions. While the job runs, `docker ps` should
show a container named `gharp-<instance_id>-<job_id>-<suffix>`. The
runner exits after one job and Docker removes the container.

## Operations

### Upgrades

Back up the database, then repeat the [startup commands](#3-boot-the-stack)
for your image source. Recreating the container preserves `/data`.
Check release notes for schema changes before upgrading.

### Backup

Use SQLite's `.backup` command for a live snapshot. The example runs on
a host with `sqlite3` installed and access to the mounted database.
Replace the source path with the actual path on that host.

```sh
umask 077
sqlite3 /path/to/gharp.db ".backup 'gharp-$(date +%F).db'"
```

Alternatively, stop gharp and back up the entire `/data` volume,
including any WAL files, before restarting it. Compose may prefix
the volume name with the project name. The database contains plaintext
App credentials. gharp attempts to set mode `0600` on the database and
its `-wal` and `-shm` files at startup. Check for permission warnings
and protect backups like the App's private key.

### Rotating credentials

Use the [credential rotation guide](app-config-rotation.md) to update
the webhook secret, private key or client secret without restarting.

### Troubleshooting

| Symptom | What to check |
| --- | --- |
| No webhook events | Check **Recent deliveries** in the App settings and the proxy route for `POST /github/webhook`. Verify the App is installed on the repository. |
| Webhook `401` | Match the signing secret in GitHub and gharp, then [redeliver failed events](app-config-rotation.md#rotation-order). |
| A queued job is missing | Verify [every label](configuration.md#label-matching). Public repositories are blocked by default. `REPO_ALLOWLIST` permits selected exceptions. |
| Runners pick up other jobs | Give each parallel job a distinct routing label alongside its capability labels. See the example below. |
| Capacity stays full | Check `docker ps -a` and `reconciler: tick complete` at `LOG_LEVEL=debug`. Missing containers normally release their slots on the next one-minute sweep. Check `RUNNER_MAX_LIFETIME` for unclaimed runners. |
| Exited containers accumulate | Keep `--rm` in custom runner commands and use an ephemeral runner image. |

GitHub can assign a job to any eligible runner. Use a different label
for **each** job to reduce assignment races. A job requesting only
`self-hosted` can still use a runner with extra labels.

```yaml
jobs:
  build:
    runs-on:
      - self-hosted
      - "gharp-build-${{ github.run_id }}-${{ github.run_attempt }}"
    steps:
      - run: echo build
  test:
    runs-on:
      - self-hosted
      - "gharp-test-${{ github.run_id }}-${{ github.run_attempt }}"
    steps:
      - run: echo test
```

### Known limitations

The Compose runner uses host networking and the host Docker daemon.
Parallel workflows can collide on fixed host ports, container names,
networks and volumes. Use unique names and dynamically assigned ports
where possible. Workflows that need separate Docker daemons require
a custom runner setup.

### Ops APIs

`GET /` serves the dashboard. `GET /healthz` returns `ok` for liveness.
The dashboard stores an entered token in `sessionStorage` and calls
the same APIs as other clients.

**Protect job data.** Without `ADMIN_TOKEN` anyone who can reach the read
APIs can see private job details. Writes require both `ADMIN_TOKEN` and
`ALLOW_ADMIN_EDIT=true`. See [Admin access](configuration.md#admin-access).

| Endpoint | Behavior |
| --- | --- |
| `GET /jobs` | Recent jobs, newest update first. Includes `job_name`, `run_id`, `run_attempt` and `workflow_name`. |
| `GET /jobs/{id}` | Job details including the stored webhook payload. |
| `GET /stats` | Counts by status in `jobs` and `runners`, plus `capacity` with `max_concurrent_runners`, `active_runners` and `available_slots`. |
| `GET /metrics` | Prometheus gauges `gharp_jobs_total{status}`, `gharp_runners_total{status}` and `gharp_max_concurrent_runners`. |
| `POST /jobs/{id}/retry` | Reset a completed local job to pending and enqueue it. |
| `POST /jobs/{id}/cancel` | Mark a pending or dispatched job cancelled locally. |
| `PATCH /admin/app-config` | [Rotate stored credentials](app-config-rotation.md). |

Retry and cancel affect local scheduling only. Use GitHub Actions to rerun
or cancel a workflow. A local retry still checks the job status on GitHub.

Filter `/jobs` by exact `repo=owner/name`, `limit` (default 100, maximum
500) and `status` (`pending`, `dispatched`, `in_progress`, `completed`).
Repeat `status` or separate values with commas.

```bash
curl -H "Authorization: Bearer $ADMIN_TOKEN" \
  "$BASE_URL/jobs?status=pending,dispatched&repo=owner/repo&limit=50"

curl -X POST -H "Authorization: Bearer $ADMIN_TOKEN" \
  "$BASE_URL/jobs/123456789/retry"
```

### Logs

gharp writes structured logs to stderr. Use `LOG_LEVEL=debug` for
dispatch decisions and reconciliation summaries. Treat startup logs as
sensitive while they contain a valid setup link.
