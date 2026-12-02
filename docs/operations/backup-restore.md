# Backup and restore

Everything Flimsi stores — users, sessions, API tokens, folders, document revisions, and every uploaded bundle file — lives in the SQLite database (`/data/flimsi.db` by default).

## Back up the database

Use `flimsi backup` while the server is running. It runs SQLite's `VACUUM INTO` to produce a consistent, compacted standalone snapshot without stopping traffic:

```sh
# Docker Compose (writes /data/backups/flimsi-YYYYMMDD-HHMMSS.db)
docker compose exec flimsi flimsi backup

# Kubernetes
kubectl exec -n flimsi deploy/flimsi -- flimsi backup -o /data/backups/pre-upgrade.db
```

Copy the snapshot file off the host or volume alongside your `FLIMSI_SECRET_KEY` (or `/data/secret.key` if auto-generated). Snapshot files inside `/data/backups` only protect against application mistakes if `/data` itself is backed up externally.

## Restore from a snapshot

1. Stop the Flimsi container or scale the Kubernetes Deployment to `0` so nothing holds the database open:
   ```sh
   docker compose stop flimsi
   ```
2. Replace `/data/flimsi.db` with your backup snapshot, remove any stale `-wal` and `-shm` sidecar files from the previous database, and ensure UID/GID `65532` owns the file:
   ```sh
   rm -f /path/to/data/flimsi.db-wal /path/to/data/flimsi.db-shm
   cp /path/to/backups/flimsi-20261202-030000.db /path/to/data/flimsi.db
   chown 65532:65532 /path/to/data/flimsi.db
   ```
3. Start Flimsi again and check `/readyz`:
   ```sh
   docker compose start flimsi
   ```

## Reset a locked-out password

If you forget an admin or user password, reset it directly against the database from inside the container:

```sh
docker compose exec flimsi flimsi admin reset-password admin
```

Pass `--password-stdin` to supply your own password on standard input; otherwise Flimsi generates a random 16-character password and prints it once.
