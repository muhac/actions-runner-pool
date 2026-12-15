# Architecture

[gharp](../cmd/gharp/main.go) runs an HTTP server, a scheduler and a
reconciler in one Go process. SQLite holds the durable state. Docker
runs ephemeral runners on a single host. All repositories share the
same concurrency limit.

## GitHub App setup

Each deployment creates a private GitHub App. The
[manifest](../internal/github/manifest.go) derives the default name
(`gharp-` plus six hex digits), homepage, webhook and redirect URLs from
`BASE_URL`. It requests repository administration write access for
runner registration, Actions read access for jobs, and metadata read
access. It subscribes to `workflow_job`. GitHub also sends installation
events.

```mermaid
sequenceDiagram
    participant B as Browser
    participant G as gharp
    participant H as GitHub
    B->>G: GET /setup?token=…
    G-->>B: Manifest form and signed state cookie
    B->>H: Submit manifest and confirm App creation
    H-->>B: Redirect with code and state
    B->>G: GET /github/app/callback
    G->>H: Exchange code for App credentials
    H-->>G: App ID, slug and secrets
    G->>G: Save app_config in SQLite
    G-->>B: Installation link
    B->>H: Install on selected repositories
    H->>G: installation webhook
```

The [setup handler](../internal/httpapi/handlers/setup.go) requires the
setup token to issue a state. The callback checks that the query state
matches the browser cookie and verifies its signature and ten-minute
expiry. A caller can supply both query and cookie, so equality alone
cannot prove gharp issued the state. SQLite persists the signing key
across restarts, even when the generated setup link changes.

Once an App is stored for the current URL, `/setup` shows its install
link and the callback refuses replacement. `SaveAppConfig` repeats the
URL check in SQL so racing callbacks cannot overwrite each other.
See [URL changes](deploy.md#changing-the-public-url) and
[credential rotation](app-config-rotation.md).

## Webhook admission

[The webhook handler](../internal/httpapi/handlers/webhook.go) limits the
body to 1 MiB and checks `X-Hub-Signature-256` against the original bytes
before decoding JSON. It reads the webhook secret from SQLite on each
request.

- `installation` and `installation_repositories` events maintain the
  repository mappings. Removal deletes the mapping before cancelling
  pending and dispatched jobs for that repository.
- All `workflow_job` actions pass through [label matching](configuration.md#label-matching).
  The public-repository guard applies only to `queued`. It uses repository
  visibility when recognized and otherwise falls back to `private`.
- A queued event can refresh the repository mapping. The handler saves
  the payload and a `pending` job, using the job ID as the deduplication
  key. Only a new row triggers an immediate enqueue.

The buffered channel carries IDs. If it fills, the handler can still
acknowledge a stored job without waiting for a worker. Replay recovers
work already in SQLite. A delivery that failed before insertion needs
[redelivery](https://docs.github.com/en/webhooks/using-webhooks/handling-failed-webhook-deliveries).

## Dispatch and replay

The [scheduler](../internal/scheduler/scheduler.go) dispatches one job
at a time. Launched containers run concurrently. At startup and every
minute, it re-enqueues pending jobs and dispatched jobs whose last update
was more than five minutes ago.

| Local job status | Meaning |
| --- | --- |
| `pending` | Accepted and awaiting dispatch. |
| `dispatched` | Launch reported success. GitHub has yet to confirm a runner binding locally. |
| `in_progress` | A webhook supplied a runner name and ID for a pending or dispatched job. |
| `completed` | Terminal result, including local cancellation. A local retry resets it to pending. |

1. Reload the job. Backoff and replay can enqueue the same ID, so skip
   recently dispatched jobs as well as running and completed jobs.
2. Count `starting`, `idle` and `busy` runner rows before calling GitHub.
   At capacity, retry after two seconds. If the installation mapping is
   missing, allow a minute from job receipt for out-of-order webhooks
   before cancelling locally.
3. Sign an App JWT, obtain an installation token and request a repository
   runner registration token. The [GitHub client](../internal/github/auth.go)
   caches installation tokens until five minutes before expiry.
4. Check the live job after the token requests. Record completed jobs
   and skip other non-queued statuses. A `404` prompts a second lookup
   after two seconds. Another `404` or an authorization failure on that
   lookup cancels the local job. Transient lookup errors allow launch.
5. Insert a `starting` runner row and launch with the job's full label
   list. [The launcher](../internal/runner/docker.go) renders each
   [command argument](configuration.md#runner-command) separately and
   watches the process for up to two seconds for early failure.
   Dispatch allows three attempts with one- and two-second delays.
6. On failure, mark the runner finished and leave the job eligible for
   replay. On success, mark the job dispatched or refresh its replay
   window, unless a webhook already advanced it.

GitHub assigns work to an eligible runner. A container can pick up a
different job from the one that triggered its launch. A named
`in_progress` event binds the actual runner. An empty name leaves the job
eligible for replay. A `completed` event records the conclusion. Both
handlers update the named runner only when the job transition succeeds,
so late events cannot undo a completed job.

## Reconciliation

The [reconciler](../internal/reconciler/reconciler.go) runs independent
sweeps at startup and on the intervals below. The deployment prefix
includes the instance ID so pools sharing a daemon can distinguish
their containers, workdirs and GitHub registrations.

| Interval | Sweep |
| --- | --- |
| 1 minute | Finish active rows whose containers disappeared. Force-remove runners past `RUNNER_MAX_LIFETIME`, including busy ones. Inspection errors leave the row active. |
| 1 minute | Remove containers with this instance's prefix and no matching active row. Each container gets 30 seconds of grace when its creation time is known. |
| 5 minutes | List registered runners for every mapped repository. Skip busy runners and recheck active rows before deleting unclaimed registrations with this instance's prefix. |
| 5 minutes | Check up to 500 recently updated `in_progress` jobs for missing completion events. For rows at least `RUNNER_MAX_LIFETIME` old, record GitHub's result or cancel locally on missing jobs or authorization failures. |
| 5 minutes | When `RUNNER_WORKDIR_ROOT` is set, remove matching directories at least five minutes old whose containers are gone. The reconciler also cleans workdirs when it removes containers or finds them missing. |

On SIGINT or SIGTERM, gharp begins HTTP shutdown and stops the scheduler
loop. In-flight dispatch has up to `SHUTDOWN_DRAIN_TIMEOUT` to finish.
Pending work survives in the [SQLite tables](../internal/store/schema.sql).
