# Security Policy

## Reporting a vulnerability

Please report security issues privately through GitHub:
[Report a vulnerability](https://github.com/muhac/actions-runner-pool/security/advisories/new).

Do not open a public issue or pull request for a suspected vulnerability.

A useful report says which version or commit you tested, what an attacker
needs (network access, credentials, configuration), and what they gain. A
failing test or a short reproduction helps most.

## Supported versions

Fixes are released for the latest `v1` release only. The `ghcr.io/muhac/gharp:1`
image tag follows it.

## Deployment notes

gharp starts GitHub Actions runners on the Docker host for the repositories
its GitHub App is installed on. Whoever controls the stored App controls
what runs on that host, so:

- Setting an instance up, or replacing its App after a `BASE_URL` change,
  takes the setup link gharp prints to its log. Treat that log as
  sensitive until setup is complete. If you set `SETUP_TOKEN` instead,
  the token stays out of the log but is a standing secret: it works
  again whenever `BASE_URL` changes.
- Without `ADMIN_TOKEN` the job, stats and metrics endpoints are readable
  by anyone who can reach gharp, including the stored webhook payload of
  each job (repository and workflow names, branches, senders). Set it,
  or restrict those paths at your reverse proxy, unless that is fine for
  your repositories. The mutating endpoints stay off without it, whatever
  `ALLOW_ADMIN_EDIT` says.
- Only `/github/webhook` has to be reachable by GitHub. Everything else can
  be restricted to your own network at the reverse proxy.
- Install the App only on trusted private repositories.

See [`docs/configuration.md`](docs/configuration.md) and
[`docs/deploy.md`](docs/deploy.md).
