# 🪉 gharp — GitHub Actions Runner Pool

Share one Docker host across GitHub repositories, including those on a
personal account. gharp listens for `workflow_job` webhooks, launches
ephemeral runners on demand and limits how many can run at once.

Use the dashboard to inspect jobs, retry or cancel local dispatches and
[rotate credentials](docs/app-config-rotation.md). Prometheus metrics
are available at `/metrics`.

## 🚀 Quick Start

Use a dedicated Docker host and install the App only on **trusted private
repositories**. The bundled Compose configuration gives workflows access
to the host Docker socket. See [Security](SECURITY.md) before deploying.

### 1. Run gharp

Route a stable HTTPS URL to port 8080. Only `/github/webhook` needs to be
reachable by GitHub. Restrict the other paths or set `ADMIN_TOKEN` to
protect job data, including stored webhook payloads.

**Docker Compose** — From a checkout of this repository, create `.env` with
`BASE_URL=https://gharp.example.com` and a random `ADMIN_TOKEN`. Replace
the example URL with yours, then run the published image.

```bash
docker compose pull
docker compose up -d --no-build
```

**Minimal Docker setup** — To run without Compose, export `BASE_URL` and
`ADMIN_TOKEN` in your shell and run the following command.

```bash
docker run -d --name gharp \
  -p 8080:8080 \
  -e BASE_URL -e ADMIN_TOKEN \
  -v /var/run/docker.sock:/var/run/docker.sock \
  -v gharp-data:/data \
  ghcr.io/muhac/gharp:1
```

The [published image](https://github.com/muhac/actions-runner-pool/pkgs/container/gharp)
is on GHCR. The older Docker Hub image `muhac/gharp` is no longer updated.
See the [deployment guide](docs/deploy.md) for source builds, volumes
and troubleshooting.

### 2. Create the GitHub App

Find the latest setup link in the startup log.

```bash
docker logs gharp 2>&1 | grep setup_link
```

Open the link and click **Create GitHub App**. Keep the link private.
By default it changes on every restart. If you configured `SETUP_TOKEN`,
replace the placeholder in the log with your token.

### 3. Install the App

Click **Install on GitHub** and select the repositories to serve.
You can reopen `/setup` to find the install link. Changing `BASE_URL`
requires [setting up a new App](docs/deploy.md#changing-the-public-url).

### 4. Add a workflow

Save this as `.github/workflows/hello.yml` in a selected repository.

```yaml
name: hello
on: [push, workflow_dispatch]
jobs:
  build:
    runs-on: [self-hosted]
    steps:
      - run: echo "hello from $(hostname)"
```

Push the file and check the job in GitHub Actions and the dashboard at
`/`. For more specific `runs-on` requirements, see
[label matching](docs/configuration.md#label-matching).

## 🏗️ Architecture

```mermaid
flowchart LR
    GH[GitHub] -->|workflow_job| WH[Webhook handler]
    WH -->|persist| DB[(SQLite)]
    WH -->|job ID| S[Scheduler]
    DB -->|replay| S
    S -->|docker run| R[Ephemeral runner]
    R -->|register and request work| GH
```

See [Architecture](docs/architecture.md) for setup, scheduling and cleanup.

## 📄 License

[Apache License 2.0](LICENSE) — Copyright 2026 Muhan Li.

## 🙌 Acknowledgements

* [GitHub Actions self-hosted runners](https://docs.github.com/en/actions/concepts/runners/self-hosted-runners)
* [Docker GitHub Actions Runner](https://github.com/myoung34/docker-github-actions-runner)
