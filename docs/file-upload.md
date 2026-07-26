# MinIO deployment record

Target: `43.156.83.60` (`storage.jadigampang.com`, `s3.storage.jadigampang.com`)

The deployed binary is built from archived MinIO commit
`7aac2a2c5b7c882e68c1ce017d8256be2feea27f` with Go 1.24.8.
The official `go1.24.8.linux-amd64.tar.gz` checksum is
`6842c516ca66c89d648a7f1dbe28e28c47b61b59f8f06633eb2ceb1188e9251d`.

MinIO listens only on `127.0.0.1:9000` and `127.0.0.1:9001`.
NGINX exposes the S3 API publicly and restricts the console to
`182.253.250.213/32` and `182.6.42.238/32`.

The console allowlist lives in the `storage.jadigampang.com` server block
of `minio-tls.conf`. It matches the real TCP peer address, so a client
behind a changed public IP gets an nginx `403` (logged as
`access forbidden by rule`) until its address is added. To change it, edit
`minio-tls.conf`, copy to `/etc/nginx/sites-available/minio`, then run
`./reload-nginx`.

`182.6.42.238/32` added 2026-07-25 after the operator's public IP changed;
`182.253.250.213/32` was retained.

## Admin client

`mc` is installed at `/usr/local/bin/mc` (release `2025-08-13T08-35-41Z`),
added 2026-07-25. The `local` alias lives in **root's** `~/.mc` and holds
the root credentials, so every `mc admin` command needs `sudo`. Recreate
it without exposing the password in shell history:

```bash
sudo bash -c 'set -a; . /etc/minio/minio.env; set +a; \
  /usr/local/bin/mc alias set local http://127.0.0.1:9000 \
  "$MINIO_ROOT_USER" "$MINIO_ROOT_PASSWORD"'
```

Use `127.0.0.1:9000`, not the public hostname — MinIO binds only to
loopback.

## Buckets

| Bucket | Created | Notes |
| --- | --- | --- |
| `second-house` | 2026-07-18 | Backend application storage |

## Backend application credential

Created 2026-07-25 for the backend app. The root credentials in
`/etc/minio/minio.env` are **not** used by any application: they cannot be
scoped and cannot be revoked without losing admin access.

| Field | Value |
| --- | --- |
| Access key (= MinIO username) | `second-house-backend` |
| Policy | `second-house-backend` |
| Scope | `second-house` only |
| Permissions | read + write, **no delete** |

The secret key is not recorded here or anywhere else on this host. MinIO
does not store it retrievably — if it is lost, reset it (see *Rotation*)
rather than attempting recovery.

### Policy definition

`second-house-backend` grants, on `arn:aws:s3:::second-house`:
`s3:ListBucket`, `s3:GetBucketLocation`, `s3:ListBucketMultipartUploads`;
and on `arn:aws:s3:::second-house/*`: `s3:GetObject`, `s3:PutObject`,
`s3:ListMultipartUploadParts`, `s3:AbortMultipartUpload`.

`s3:DeleteObject` is deliberately omitted. The multipart actions are
required for uploads above ~5 MB, which SDKs chunk automatically.

Note that omitting delete does **not** make objects immutable —
`s3:PutObject` overwrites an existing key. True immutability requires
bucket versioning or object locking, neither of which is enabled.

Inspect or reproduce:

```bash
sudo mc admin user info local second-house-backend
sudo mc admin policy info local second-house-backend
```

To change permissions, edit the JSON and re-run
`sudo mc admin policy create local second-house-backend <file>` — it
overwrites in place; the user does not need to be detached or recreated.

### Backend configuration

```
STORAGE_ACCESS_KEY=second-house-backend
STORAGE_SECRET_KEY=<held in the backend's secret store, not here>
STORAGE_ENDPOINT=https://s3.storage.jadigampang.com
STORAGE_BUCKET=second-house
STORAGE_REGION=us-east-1
```

Two required client settings:

1. **Path-style addressing** (`forcePathStyle`, `path_style_access`, or
   `use_path_style_endpoint` depending on the SDK). The `s3.` server block
   serves a single `server_name`; virtual-host-style requests to
   `second-house.s3.storage.jadigampang.com` match no server block and are
   not covered by the TLS certificate.
2. **Endpoint `s3.storage.jadigampang.com`**, not the bare hostname — the
   latter is the IP-allowlisted console and returns `403` to the backend.

`STORAGE_REGION` is arbitrary for MinIO, but SDKs require a value.

### Verification

Test through the public HTTPS endpoint, not loopback — a loopback test
passes even when TLS or proxying is misconfigured.

```bash
mc alias set verify https://s3.storage.jadigampang.com second-house-backend "$SECRET"
mc ls verify                                        # only second-house
mc cp ./probe.txt verify/second-house/_probe.txt    # succeeds
mc cat verify/second-house/_probe.txt               # correct content
mc rm verify/second-house/_probe.txt                # must fail: Access Denied
mc alias remove verify
```

The delete failing is the test passing — it proves the policy is enforced
rather than silently ignored. Clean up the probe object with the root
alias, since the backend credential cannot delete it.

Confirmed passing on 2026-07-25.

### Rotation and revocation

Reset the secret in place (access key unchanged, so backend config changes
in one field only):

```bash
NEW="$(openssl rand -base64 48 | tr -dc 'A-Za-z0-9' | cut -c1-40)"
sudo mc admin user add local second-house-backend "$NEW"
```

Strip `/`, `+` and `=` as above — they break URL-encoding and `.env`
parsing in some SDKs.

For zero-downtime rotation, use service accounts, which inherit the parent
user's policy, and retire the old key after the new one is deployed:

```bash
sudo mc admin user svcacct add local second-house-backend
sudo mc admin user svcacct ls local second-house-backend
sudo mc admin user svcacct rm local <old-access-key>
```

Revoke:

```bash
sudo mc admin user disable local second-house-backend   # reversible
sudo mc admin user rm local second-house-backend        # permanent
```

### Troubleshooting

| Symptom | Cause | Fix |
| --- | --- | --- |
| `SignatureDoesNotMatch` | wrong secret, or special chars mangled by `.env` parsing | quote the value; rotate |
| `AccessDenied` on upload | policy not attached | check `PolicyName` in `mc admin user info` |
| `AccessDenied` on delete | intended — no `s3:DeleteObject` | add the action only if genuinely needed |
| `403 access forbidden by rule` | backend hitting the console hostname | use the `s3.` prefix |
| TLS certificate name error | virtual-host addressing | enable path-style |
| Large uploads fail, small succeed | multipart actions missing from policy | already granted; verify policy is current |
| Works on server, fails from app host | DNS or firewall | `curl -I https://s3.storage.jadigampang.com` from the app host |
