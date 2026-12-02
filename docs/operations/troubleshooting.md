# Troubleshooting

## Signing in loops back to `/login`

Session cookies set `Secure: true` by default. If you access Flimsi over plain `http://` (for example `http://127.0.0.1:8080` or an unencrypted LAN IP), browsers discard the `flimsi_session` cookie and redirect back to `/login`.

- **Production fix:** Serve Flimsi behind TLS (Caddy, Traefik, or a Kubernetes Ingress / Gateway).
- **Local testing fix:** Set `FLIMSI_INSECURE_COOKIES=true` and restart.

## `/setup` redirects to `/login` or `/`

`/setup` only stays open while zero users exist in the database. Once an admin account is created, `/setup` permanently redirects away.

- If you forgot the admin password, reset it with `flimsi admin reset-password <username>` (see [Backup and restore](backup-restore.md)).
- If no user was created yet and you lost the token, restart the container and look for `"first-run setup is open"` and `setup_token` in the logs.

## Stylesheets, images, or scripts are missing inside an HTML brief

Flimsi serves HTML bundles inside a sandboxed iframe from `/raw/{ticket}/{rel_path}` with no `allow-same-origin` privilege:

- Links like `<link rel="stylesheet" href="/styles/theme.css">` (leading slash) resolve against the server root instead of the bundle directory and `404`. Use relative paths (`styles/theme.css` or `./styles/theme.css`).
- Make sure companion CSS, image, SVG, and JS files were uploaded together inside a `.zip` or via `flimsi publish ./dir` (not just the single `.html` file).
- Check the manifest under **Files** at the bottom of `/d/{slug}` while logged in to confirm every asset path was stored in the current revision.

## `413 Request Entity Too Large` when uploading

1. Increase `FLIMSI_MAX_BUNDLE_MB` (default `25`, maximum `200`).
2. Check your reverse proxy (`client_max_body_size` in Nginx, Traefik buffering middleware, or Ingress annotations) if requests fail before reaching Flimsi.

## `403 forbidden` when loading an HTML iframe

Signed `/raw/{ticket}/...` render tickets expire after 2 hours, or immediately if:

- The document's visibility changed between `public` and `private`
- A new revision was published
- Flimsi restarted with an ephemeral secret key because `FLIMSI_SECRET_KEY` was unset and `/data` was not writable

Reload `/d/{slug}` to mint a fresh render ticket, and ensure `/data` is persistent or `FLIMSI_SECRET_KEY` is configured.
