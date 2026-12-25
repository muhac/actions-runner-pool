# Configuration reference

[gharp](../internal/config/config.go) reads the environment at startup.
The tables give binary defaults. In the bundled [Compose file](../docker-compose.yml),
`environment` [takes precedence over `env_file`](https://docs.docker.com/compose/how-tos/environment-variables/envvars-precedence/).
Edit `RUNNER_IMAGE`, `MAX_CONCURRENT_RUNNERS`, `RUNNER_WORKDIR_ROOT` and
`RUNNER_COMMAND` there. Recreate the container after changes.

## Required

Set `BASE_URL` to a stable HTTPS URL such as `https://gharp.example.com`.
gharp strips trailing slashes. GitHub must reach `/github/webhook` at this
address. A change triggers a drift warning and a new setup link. See
[Changing the public URL](deploy.md#changing-the-public-url).

## Server

| Variable | Default | Description |
| --- | --- | --- |
| `PORT` | `8080` | HTTP listen port. The image health check and Compose target port expect 8080. |
| `ADMIN_TOKEN` | unset | Bearer token for job data, metrics and admin actions. See [Admin access](#admin-access). |
| `ALLOW_ADMIN_EDIT` | `false` | Enables retry, cancel and credential rotation when `ADMIN_TOKEN` is set. |
| `SETUP_TOKEN` | generated per start | Fixed token for `/setup?token=…`. Use at least 32 characters from `A-Z a-z 0-9 - . _ ~`. Generate one with `openssl rand -hex 32`. |
| `STORE_DSN` | `file:gharp.db?_pragma=journal_mode(WAL)` | SQLite DSN. The image sets `file:/data/gharp.db?_pragma=journal_mode(WAL)`. Mount a persistent volume at `/data`. |
| `LOG_LEVEL` | `info` | `debug`, `info`, `warn` (or `warning`), `error`. Unknown values fall back to `info`. |
| `SHUTDOWN_DRAIN_TIMEOUT` | `30s` | Grace period for in-flight dispatch and HTTP shutdown. Allow time for launch retries. |
| `MAINTENANCE_COMMAND` | unset | Nonempty JSON array of strings executed directly, without template expansion. Arguments and output appear in logs. |
| `MAINTENANCE_INTERVAL` | disabled | Positive duration between runs, e.g. `6h`. A missing command or invalid interval disables maintenance. |

## Admin access

`ADMIN_TOKEN` and `SETUP_TOKEN` are independent. Both are trimmed.
An empty admin token makes `/jobs`, `/jobs/{id}`, `/stats` and `/metrics`
readable by anyone who can reach them. Job details include the stored
webhook payload, including private repository names, branches and senders.

| `ADMIN_TOKEN` | `ALLOW_ADMIN_EDIT` | Read APIs | Write APIs |
| --- | --- | --- | --- |
| Unset | Either | Open | Disabled (`403`) |
| Set | `false` | Bearer required | Disabled (`403`) |
| Set | `true` | Bearer required | Bearer required |

When a token is configured, a missing or incorrect `Authorization: Bearer <token>`
returns `401` before the write check. See [Ops APIs](deploy.md#ops-apis).

## Runners

| Variable | Default | Description |
| --- | --- | --- |
| `RUNNER_IMAGE` | `myoung34/github-runner:latest` | Value of `{{.Image}}`. Compose selects `myoung34/github-runner:ubuntu-noble`. |
| `RUNNER_NAME_PREFIX` | `gharp-` | Leading part of runner and container names. An empty value uses the default. |
| `GHARP_INSTANCE_ID` | generated | Stable ID stored in SQLite unless overridden. An override must match `^[a-zA-Z0-9][a-zA-Z0-9_.-]*$` and is never persisted. |
| `RUNNER_LABELS` | `self-hosted` | Comma-separated capabilities. See [Label matching](#label-matching). |
| `RUNNER_DYNAMIC_LABEL_PREFIXES` | `gharp-` | Comma-separated routing prefixes. Use `,` to disable them. |
| `ALLOW_PUBLIC_REPOS` | `false` | Accept queued jobs from all public repositories in the installation. Prefer trusted private repositories. |
| `REPO_ALLOWLIST` | unset | Comma-separated public exceptions by exact `owner/repo`, case-insensitive. Private repositories are controlled by the App installation. |
| `MAX_CONCURRENT_RUNNERS` | `4` | Global limit on active runner rows across all repositories. |
| `RUNNER_MAX_LIFETIME` | `2h` | Measured from runner creation. The reconciler can force-remove **busy runners** past this age. Allow for startup and your longest job. |
| `RUNNER_WORKDIR_ROOT` | unset | Enables cleanup of `<root>/<container_name>`. Compose mounts `/tmp/gharp` on the host and in gharp. Use a dedicated directory. |
| `DOCKER_HOST` | unset | Docker CLI daemon endpoint for launch and reconciliation. |
| `RUNNER_COMMAND` | [below](#runner-command) | Nonempty JSON array of strings. Compose supplies a detached command with host networking and the Docker socket. |

Keep the effective prefix (`RUNNER_NAME_PREFIX` + instance ID + `-`)
distinct across pools sharing a Docker daemon. Changing the prefix or
removing an ID override can leave old containers, workdirs and GitHub
registrations outside the cleanup scope.

### Label matching

Every `runs-on` label must be `self-hosted`, match a configured capability,
or start with a dynamic prefix. Matching ignores case. An empty
`RUNNER_LABELS` uses the default. **Avoid comma-only or whitespace-only
values for `RUNNER_LABELS`**. They produce an empty set, which accepts
every label.

Reserve dynamic prefixes for job-specific routing. For example,
`gharp-build-${{ github.run_id }}-${{ github.run_attempt }}` distinguishes
a build from other jobs with their own routing labels. Include matrix
values for parallel variants. A label such as `gharp-gpu` passes the
default prefix check on any host. Require `gpu` in `runs-on` and advertise
it in `RUNNER_LABELS` only on capable hosts.

### Runner command

The binary defaults to this argument list.

```json
[
  "docker", "run", "--rm",
  "--name", "{{.ContainerName}}",
  "-e", "REPO_URL={{.RepoURL}}",
  "-e", "RUNNER_TOKEN={{.RegistrationToken}}",
  "-e", "RUNNER_NAME={{.RunnerName}}",
  "-e", "LABELS={{.Labels}}",
  "-e", "EPHEMERAL=1",
  "{{.Image}}"
]
```

At startup gharp checks for the literal placeholders `{{.ContainerName}}`,
`{{.RunnerName}}`, `{{.RepoURL}}`, `{{.Labels}}`, and exactly one credential
placeholder: `{{.RegistrationToken}}` or `{{.JITConfig}}` (with `{{.Image}}`
optional). It renders each argument as a Go template at launch and invokes the
command directly. Keep the container name for reconciliation and configure your
image to exit after one job.

When `RUNNER_COMMAND` uses `{{.JITConfig}}`, gharp calls GitHub's
`POST /repos/{owner}/{repo}/actions/runners/generate-jitconfig` endpoint with
the reserved runner name, the job's full label set, work folder `_work`, and
`RUNNER_GROUP_ID` (default `1`, must be a positive integer). The worker can
start directly with `run.sh --jitconfig <encoded_jit_config>` (or
`run.cmd --jitconfig <encoded_jit_config>` on Windows) without calling
`config.sh` or `config.cmd` at startup.

## GitHub endpoints

| Variable | Default | Description |
| --- | --- | --- |
| `GITHUB_API_BASE` | `https://api.github.com` | API root, e.g. `https://gh.example.com/api/v3`. |
| `GITHUB_WEB_BASE` | `https://github.com` | Base for `{{.RepoURL}}`, e.g. `https://gh.example.com`. |

Both require a scheme and host. Trailing slashes are stripped. Setup
forms, settings and installation links still target `github.com`.

## Validation behavior

- Only `true` (case-insensitive, trimmed) enables a boolean option.
- Durations use Go syntax such as `90m` or `2h30m`. Invalid durations
  and non-integer concurrency limits fall back to their defaults.
  Nonpositive concurrency, lifetime or drain timeout fails startup.
- Malformed command arrays, missing required placeholders, invalid
  setup tokens and inaccessible workdir roots also fail startup.
