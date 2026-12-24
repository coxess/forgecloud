# Secrets management

## Inventory

| Secret | Location | Protection |
|---|---|---|
| Master key | File on the Control Plane host | Mode 0400, never in the database |
| Internal CA key | File on the Control Plane host | Encrypted with the master key |
| Environment variables, deployment snapshots, Git tokens | PostgreSQL | Envelope encryption |
| Passwords | PostgreSQL | Argon2id |
| Session, invitation and enrolment tokens | PostgreSQL | SHA-256 of 32 random bytes |
| Agent private key | Managed server | Mode 0600, never transmitted |
| ACME account and certificates | Caddy volume on each server | Root-only directory |

All environment variable values are encrypted, including those not marked secret, because users misclassify them.

## Encryption format

Each value has its own random 256-bit data key. The data key encrypts the value, and the master key encrypts the data key, both with AES-256-GCM from the Go standard library.

```text
version (1 byte) | master key ID (4) | wrapped data key nonce (12) | wrapped data key and tag (48) | nonce (12) | ciphertext and tag
```

Additional authenticated data is `table:column:row identifier`. A ciphertext copied to another row or column therefore fails to decrypt. The row identifier is generated before encryption, and composite keys are joined with `/`.

## Master key

- 32 random bytes in base64, created by the installer at `/etc/forgecloud/master.key`.
- The key file can hold one current key and several older ones, each with an ID.
- Rotation: add a new key, restart, run `forgecloud-server keys rotate` (not implemented yet) to wrap data keys again in batches, then remove the old key once no row uses it. Values themselves are not re-encrypted.
- **Losing the key makes stored secrets unrecoverable.** Back it up separately from the database, since a backup containing both protects neither.

A plain file is chosen over a key management service to keep installation simple. The `secrets` module has one interface for wrapping keys, so a service can be added later.

## Delivery

1. The gateway decrypts values when it sends the job offer, and does not store them in `jobs`.
2. They travel inside the mTLS stream.
3. The agent keeps them in memory, and writes only build secrets and the Git token to tmpfs, removed after use.
4. Runtime values become container environment variables. Docker stores these on disk, and anyone with Docker access on that server can read them.

If the agent restarts mid-job its secrets are gone, which is one reason jobs are not resumed.

## Preventing leaks

- Secret Go values use a type whose `String`, `LogValue` and JSON methods return `[redacted]`.
- The API returns `null` for secret values.
- The agent replaces exact occurrences of secrets with 8 or more characters in build output before sending. Shorter ones are skipped, because replacing them would damage normal text. This is a safety net, not a guarantee.
- Runtime logs are not scrubbed.
- Request bodies are never logged.
- Tests place unique canary values and search every output for them.

## Rotating an application's secret

Changing a variable takes effect at the next `redeploy`. A rollback restores the variables stored with the chosen deployment, which can bring back a revoked credential. The dashboard warns when variables have changed since that deployment.
