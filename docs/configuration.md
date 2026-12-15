# Configuration reference

All configuration is read from environment variables at startup
(`internal/config/config.go`). Empty-string and unset are treated the
same.

## Required

| Variable | Description |
| --- | --- |
| `BASE_URL` | Public HTTPS URL where GitHub can reach gharp (e.g. `https://gharp.example.com`). Trailing slash is stripped. **Sticky** — baked into the GitHub App's webhook + OAuth-callback URLs at `/setup` time; changing it later only triggers a `BASE_URL drift` warning. To migrate, re-run `/setup` (creating a fresh App) or revert. |

## Server

| Variable | Default | Description |
| --- | --- | --- |
| `PORT` | `8080` | HTTP listen port. |
| `ADMIN_TOKEN` | _(unset)_ | Optional bearer token for admin-capability APIs. Applies to jobs, stats, metrics, and rotation endpoints: `GET /jobs`, `GET /jobs/{job_id}`, `POST /jobs/{job_id}/retry`, `POST /jobs/{job_id}/cancel`, `GET /stats`, `GET /metrics`, `PATCH /admin/app-config`. If set, requests must send `Authorization: Bearer <token>`; if empty/unset, the read endpoints are open to anyone who can reach gharp and the mutating ones are disabled. Open reads include `GET /jobs/{job_id}`, which returns the stored webhook payload (repository and workflow names, branch, commit, sender), and gharp logs a line at startup naming them. **Mutating endpoints additionally require `ALLOW_ADMIN_EDIT=true`** — see below. |
| `SETUP_TOKEN` | _(unset)_ | Token `/setup` requires (as `?token=`) before it offers to create or replace the GitHub App. Unset: gharp generates a 128-bit token on every start and logs the full link as `setup_link=`. Set: the link is `${BASE_URL}/setup?token=<SETUP_TOKEN>`, stable across restarts, and the log shows it with a placeholder instead of the value. Must be at least 32 characters from `A-Z a-z 0-9 - . _ ~` (e.g. `openssl rand -hex 32`). Not needed once an App is stored for the current `BASE_URL`. See [deploy.md](./deploy.md#4-create-the-github-app). |
| `ALLOW_ADMIN_EDIT` | `false` | Master kill-switch for mutating admin endpoints: `POST /jobs/{id}/retry`, `POST /jobs/{id}/cancel`, `PATCH /admin/app-config`. Auth ordering: the bearer is checked first — a missing or wrong `ADMIN_TOKEN` always returns `401 Unauthorized`, regardless of the flag (this matters for the dashboard's auth-prompt flow). With a valid bearer (or `ADMIN_TOKEN` unset) and the flag still `false`, mutating endpoints return `403 Forbidden`. The dashboard renders a banner and disables the corresponding controls. **The flag takes effect only when `ADMIN_TOKEN` is also set:** without a token nothing would authenticate the caller, so the mutating endpoints keep returning `403`, the dashboard stays read-only, and gharp logs an error at startup. Set to `true` only when you need to perform a write — keeping this off by default means an accidentally-leaked admin token can't immediately damage state. See [app-config-rotation.md](./app-config-rotation.md). |
| `MAINTENANCE_COMMAND` | _(unset)_ | Optional JSON argv (no shell) to run periodically, e.g. `["docker","system","prune","-f","--volumes"]`. Requires `MAINTENANCE_INTERVAL` to be set; if only one is provided, a warning is logged and the feature is disabled. Non-zero exit is logged as a warning but does not crash the service. |
| `MAINTENANCE_INTERVAL` | _(unset)_ | How often to run `MAINTENANCE_COMMAND`. Parsed via Go's `time.ParseDuration` (`6h`, `24h`, `30m`). Requires `MAINTENANCE_COMMAND`; either missing disables periodic maintenance. |
| `STORE_DSN` | `file:/data/gharp.db?_pragma=journal_mode(WAL)` (in the published `ghcr.io/muhac/gharp` image) ・ `file:gharp.db?_pragma=journal_mode(WAL)` (when running the binary directly) | SQLite DSN. The image sets a default that lands in `/data`, which is declared as a `VOLUME` — mount a host directory or named volume there to survive container restarts. Override if you want the DB elsewhere. The file holds the App's private key and webhook secret in the clear, so gharp sets it and its `-wal`/`-shm` companions to mode `0600` on every start; anything that reads the database has to run as the same user. If gharp cannot change the mode it logs a warning and carries on. |
| `LOG_LEVEL` | `info` | One of `debug` / `info` / `warn` (alias `warning`) / `error`. Unknown values fall back to `info`. |

## Runners

| Variable | Default | Description |
| --- | --- | --- |
| `RUNNER_IMAGE` | `myoung34/github-runner:latest` | Image used as `{{.Image}}` in the dispatch command. Pin a tag or digest for reproducibility. |
| `RUNNER_NAME_PREFIX` | `gharp-` | Operator-facing prefix for runner/container names. The reconciler scopes its orphan sweep to `RUNNER_NAME_PREFIX + <instance id> + "-"` (see `GHARP_INSTANCE_ID` below), so two gharp deployments sharing one docker daemon can keep the default prefix and still stay isolated — each instance gets its own auto-generated id. Empty string fails startup. |
| `GHARP_INSTANCE_ID` | _(auto-generated, persisted in the store)_ | A short identifier embedded between `RUNNER_NAME_PREFIX` and the per-runner suffix to scope container names. Auto-generated on first boot and persisted in the `instance` table so it survives restarts. Must match `^[a-zA-Z0-9][a-zA-Z0-9_.-]*$` (docker's container-name charset) when set via env; an invalid value fails startup. Override only if you need a stable, human-readable id (e.g. `prod`, `staging`); when set via env, the env value wins and is **not** written back to the store. **Footgun:** if you set this env var, run for a while, then unset it, the store-generated id takes over, the effective prefix changes, and the previous run's containers / GitHub-side registrations stop matching the orphan sweep — they leak until manually cleaned. Either keep the env var set permanently or never set it. |
| `RUNNER_LABELS` | `self-hosted` | Comma-separated list of capability labels this pool can satisfy. A `workflow_job` is accepted only if **every** one of its `runs-on` labels appears here, is covered by `RUNNER_DYNAMIC_LABEL_PREFIXES`, or is the implicit `self-hosted` label (matching GitHub's cumulative `runs-on` semantics — a runner must have all required labels to be eligible). Comparison is case-insensitive. To partition multiple gharp deployments by capability, use a unique non-`self-hosted` label per pool. |
| `RUNNER_DYNAMIC_LABEL_PREFIXES` | `gharp-` | Comma-separated list of label prefixes accepted without predeclaring every generated value in `RUNNER_LABELS`. Use these for per-job routing labels such as `gharp-build-${{ github.run_id }}-${{ github.run_attempt }}` so the spawned runner registers with a label unique to that job. These prefixes are not capability labels; keep hardware/OS/runtime requirements in `RUNNER_LABELS`. Set to comma-only input such as `,` to disable dynamic labels. |
| `ALLOW_PUBLIC_REPOS` | `false` | Public-repo safety guard. By default, queued `workflow_job` webhooks whose payload has `repository.private=false` are dropped with a warning before any job is queued. Set to `true` only if you intentionally want this pool to serve all public repos where the App is installed. |
| `REPO_ALLOWLIST` | _(unset)_ | Comma-separated list of exact public repo full names (`owner/repo`) allowed even when `ALLOW_PUBLIC_REPOS=false`. Matching is case-insensitive. This is a public-repo bypass list only; private repo access is controlled by the GitHub App installation scope. |
| `MAX_CONCURRENT_RUNNERS` | `4` | Global cap on simultaneously running ephemeral runners. Must be `>= 1` (`0` or negative fails startup). Non-integer strings silently fall back to the default. |
| `RUNNER_MAX_LIFETIME` | `2h` | Hard upper bound on how long a runner row can stay in the active set before the reconciler force-removes its container and marks the row finished. Defends against EPHEMERAL runners that registered but never claimed a job (no `in_progress` webhook ever arrives, the cap slot would be held forever). Parsed via Go's `time.ParseDuration` (`90m`, `2h30m`, `45s`). Must be a positive duration; `0` or negative fails startup. Unparseable strings silently fall back to the default. **This is also the maximum wall-clock time a single job can run** — a runner mid-job at the threshold gets `docker rm -f`ed and the job will fail. If you have long-running jobs (builds, training, large test suites), raise this above your slowest expected job duration. |
| `SHUTDOWN_DRAIN_TIMEOUT` | `30s` | How long gharp waits for an in-flight runner dispatch to complete after receiving SIGTERM before forcibly cancelling it. The dispatch pipeline includes image pulls, `docker run`, and up to 3 retry attempts with exponential backoff — raise this if your environment has slow image pulls or high-latency Docker daemons. Must be a positive duration; `0` or negative fails startup. Parsed via Go's `time.ParseDuration`. |
| `RUNNER_WORKDIR_ROOT` | _(unset)_ | Optional host path containing per-runner workdirs (`<root>/<container_name>/...`). When set, the reconciler performs automatic cleanup in two paths: immediate cleanup after runner teardown and a 5-minute periodic orphan sweep (with 5-minute age grace) for crash leftovers. Use this when `RUNNER_COMMAND` mounts host workdirs such as `-v /tmp/gharp/{{.ContainerName}}:/_work` — set to `/tmp/gharp` to match. Leave unset to disable filesystem cleanup. |
| `DOCKER_HOST` | _(unset)_ | Docker daemon endpoint. Unset = use the default socket the Docker SDK picks (`/var/run/docker.sock` on Linux). Override for remote daemons (e.g. `tcp://docker:2375`). |
| `RUNNER_COMMAND` | _(see below)_ | JSON array of argv (no shell). Required placeholders are validated at startup: `{{.ContainerName}}`, `{{.RegistrationToken}}`, `{{.RunnerName}}`, `{{.RepoURL}}`, `{{.Labels}}`. Optional: `{{.Image}}`. Empty array, non-array JSON, or a missing required placeholder cause startup to fail. |

### Picking dynamic label prefixes

`RUNNER_DYNAMIC_LABEL_PREFIXES` is a routing escape hatch, not a
capability declaration. Use it for, and only for, per-job labels that
the workflow generates at run time:

- ✅ **Per-job isolation.** A label like
  `gharp-build-${{ github.run_id }}-${{ github.run_attempt }}` makes
  GitHub bind that one queued job to the runner gharp launches for it,
  eliminating the same-label assignment race between jobs in the same
  workflow.
- ❌ **Don't declare hardware/OS/runtime requirements through dynamic
  prefixes.** A label like `gharp-gpu` would be admitted without any
  guarantee the runner host actually has a GPU. Capability gating still
  belongs in `RUNNER_LABELS`, which is matched strictly.
- ❌ **Don't widen the prefix to a generic namespace** like `ci-` or
  `runner-`. Any `runs-on: [ci-foo]` from any installed repo would be
  admitted unconditionally — you lose the public-repo / capability
  guard for those labels. Keep the prefix narrow and gharp-owned.

Default `RUNNER_COMMAND`:

```text
docker run --rm \
  --name {{.ContainerName}} \
  -e REPO_URL={{.RepoURL}} \
  -e RUNNER_TOKEN={{.RegistrationToken}} \
  -e RUNNER_NAME={{.RunnerName}} \
  -e LABELS={{.Labels}} \
  -e EPHEMERAL=1 \
  {{.Image}}
```

Override to add `--network`, mount the Docker socket into the runner,
attach a workdir volume, set log limits, etc. See `docker-compose.yml`
for a worked example.

## GitHub Enterprise Server

| Variable | Default | Description |
| --- | --- | --- |
| `GITHUB_API_BASE` | `https://api.github.com` | API base. For GHES: `https://gh.example.com/api/v3`. Trailing slash is stripped; must be an absolute URL. |
| `GITHUB_WEB_BASE` | `https://github.com` | Web base used to build runner repository URLs (`{{.RepoURL}}`). For GHES, set to your enterprise host. |

## Validation behavior

- `BASE_URL` missing → startup fails.
- `GITHUB_API_BASE` / `GITHUB_WEB_BASE` not absolute (no scheme/host) → startup fails.
- `RUNNER_COMMAND` malformed JSON, empty array, or missing required placeholder → startup fails.
- `ALLOW_PUBLIC_REPOS` only enables on literal `true` (case-insensitive); unset, empty, or any other value is `false`.
- `ADMIN_TOKEN` is whitespace-trimmed at startup.
- `SETUP_TOKEN` is whitespace-trimmed; empty after trimming counts as unset. Shorter than 32 characters, or containing anything outside `A-Z a-z 0-9 - . _ ~` (standard base64's `+ / =` included) → startup fails. The error does not echo the value.
- `MAINTENANCE_COMMAND` malformed JSON or non-array → startup fails. Only one of `MAINTENANCE_COMMAND` / `MAINTENANCE_INTERVAL` set → warning logged, maintenance disabled.
- `MAINTENANCE_INTERVAL` unparseable → silently uses 0 (disabled).
- `REPO_ALLOWLIST` empty or unset means no public repo bypasses.
- `MAX_CONCURRENT_RUNNERS` non-integer → silently uses default. `0` or negative → startup fails (otherwise the cap-exceeded branch would re-enqueue every job forever).
- `RUNNER_MAX_LIFETIME` unparseable → silently uses default. `0` or negative → startup fails.
- `LOG_LEVEL` unknown → silently uses `info`.
- `BASE_URL` differs from value persisted in `app_config` → warning logged, startup continues.
