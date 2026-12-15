# Credential rotation

After setup, use **Admin → Rotate credentials** on the dashboard or
`PATCH /admin/app-config` to update gharp's copy of a GitHub App secret.
Set both `ADMIN_TOKEN` and `ALLOW_ADMIN_EDIT=true` to enable writes.
[Access rules](configuration.md#admin-access) apply to both interfaces.

## Rotation order

- **Webhook secret** — Change the secret in the GitHub App settings and
  immediately enter the same value in gharp. While the values differ, gharp
  rejects deliveries with `401`. Check **Recent deliveries** in GitHub and
  [redeliver failed events](https://docs.github.com/en/webhooks/using-webhooks/handling-failed-webhook-deliveries)
  once the secrets match. GitHub does not retry them automatically.
- **Private key** — [Generate a key for the same App](https://docs.github.com/en/apps/creating-github-apps/authenticating-with-a-github-app/managing-private-keys-for-github-apps),
  upload the PEM to gharp, and verify a fresh installation token can be
  issued before deleting the old key on GitHub. A successful job can use
  a cached token. If the old key leaked, revoke it on GitHub immediately.
- **Client secret** — Update the stored copy after rotating it on GitHub.
  gharp does not use it to verify webhooks or dispatch runners.

No restart is required. Each webhook reads the stored secret, and new App
JWTs use the updated private key. Rotation leaves the installation token
cache intact. gharp reuses each token until five minutes before its reported
expiry.

## Request

Send a JSON object with at least one of these fields. Omitted fields stay
unchanged. **Updates are applied individually in the order below.** If a
later field fails validation or storage, earlier changes persist. Send one
field per request to make failures easier to recover from.

| Field | Validation |
| --- | --- |
| `webhook_secret` | At least 16 bytes after trimming whitespace. |
| `pem` | PEM-encoded RSA private key (PKCS#1 or PKCS#8). Formatting changes alone leave the stored key unchanged. |
| `client_secret` | Nonempty after trimming whitespace. |

With `BASE_URL`, `ADMIN_TOKEN` and `NEW_WEBHOOK_SECRET` exported, use
`jq` to encode the new secret or a multiline PEM file.

```sh
jq -n '{webhook_secret: env.NEW_WEBHOOK_SECRET}' |
  curl -X PATCH "$BASE_URL/admin/app-config" \
    -H "Authorization: Bearer $ADMIN_TOKEN" \
    -H "Content-Type: application/json" --data-binary @-

jq -Rs '{pem: .}' < ./new-private-key.pem |
  curl -X PATCH "$BASE_URL/admin/app-config" \
    -H "Authorization: Bearer $ADMIN_TOKEN" \
    -H "Content-Type: application/json" --data-binary @-
```

## Response

`rotated` lists changed fields. Sending an unchanged value returns `200`
with `rotated: []`. Each fingerprint contains the first 12 hex digits of
the stored value's SHA-256 digest, or an empty string for an absent value.

```json
{
  "rotated": ["pem"],
  "webhook_secret_fingerprint": "sha256:abcdef012345",
  "pem_fingerprint": "sha256:0123abcdef67",
  "client_secret_fingerprint": "sha256:fedcba987654"
}
```

| Code | Meaning |
| --- | --- |
| 200 | Request succeeded, including unchanged values. |
| 400 | Invalid JSON, unknown field, missing fields or invalid value. |
| 401 | Configured bearer token missing from the request or incorrect. |
| 403 | Admin writes disabled. |
| 409 | No stored App. Complete setup first. |
| 413 | Request exceeds 64 KiB. |
| 415 | Expected `Content-Type: application/json`. |
| 500 | Store error. Check the server log and which fields changed. |
