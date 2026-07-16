# Navidrome Cover Proxy

A tiny HTTP server that serves Navidrome cover art to Discord's media proxy without exposing your Navidrome credentials. It's used by RichPresence's **Navidrome via Cover Proxy** album art mode.

Every URL is signed by the plugin with a secret that only you and the proxy know. Nobody else can request covers from your library, and a URL stops working a few minutes after the song ends.

## URL format

```
GET /c/<exp>/<coverArtId>/<sig>
```

- `exp` is a unix timestamp in seconds. The plugin sets it to the end of the track plus 5 minutes, rounded up to the minute. While a track is paused, the plugin re-signs the URL before it expires.
- `coverArtId` is the Subsonic `coverArt` id of the track and must match `[A-Za-z0-9_-]{1,128}`.
- `sig` is `base64url(HMAC-SHA256(secret, "<exp>/<coverArtId>"))` truncated to 16 bytes, without padding.

The proxy answers `404` for expired, tampered or malformed URLs, and for any `exp` more than `MAX_TTL` in the future. It only passes through JPEG, PNG, WebP, GIF and AVIF responses from Navidrome. Anything else becomes a `502`.

`GET /health` returns `ok`.

## Configuration

Configuration comes from environment variables and from `navidrome-cover-proxy.env` in the working directory, if it exists. Use `-config <path>` to read a different file. The file holds one `KEY=VALUE` per line, without quotes. Blank lines and lines starting with `#` are ignored. Variables already set in the environment win over the file.

```sh
# navidrome-cover-proxy.env
SIGNING_SECRET=...
NAVIDROME_URL=https://navidrome.example.com
NAVIDROME_USER=covers
NAVIDROME_PASSWORD=...
LISTEN_ADDR=127.0.0.1:8085
```

Keep it private with `chmod 600 navidrome-cover-proxy.env`. Secrets can also be read from their own file by setting `<NAME>_FILE` instead.

| Variable             | Required | Default    | Meaning                                                                 |
| -------------------- | -------- | ---------- | ----------------------------------------------------------------------- |
| `SIGNING_SECRET`     | yes      |            | Shared secret, at least 32 characters. Same value goes into the plugin. |
| `NAVIDROME_URL`      | yes      |            | Base URL of Navidrome, e.g. `http://127.0.0.1:4533`.                    |
| `NAVIDROME_USER`     | yes      |            | Navidrome user the proxy logs in as.                                    |
| `NAVIDROME_PASSWORD` | yes      |            | Password of that user.                                                  |
| `LISTEN_ADDR`        | no       | `:8080`    | Address to listen on.                                                   |
| `COVER_SIZE`         | no       | `512`      | Size passed to `getCoverArt`.                                           |
| `MAX_TTL`            | no       | `24h`      | Furthest into the future an `exp` may be.                               |
| `MAX_BYTES`          | no       | `10485760` | Largest cover the proxy will pass through.                              |

Generate a secret with:

```sh
navidrome-cover-proxy -gen-secret
```

To print a signed path for testing (valid for 10 minutes), run:

```sh
SIGNING_SECRET=... navidrome-cover-proxy -sign <coverArtId>
```

## Building

```sh
nix build .#default        # static binary in ./result/bin
nix develop                # shell with go and gopls
CGO_ENABLED=0 go build -ldflags "-s -w" .   # without nix
```

## Deploying

Put the proxy behind your reverse proxy on a public HTTPS domain, since Discord fetches the images from the internet. If you mount it under a path prefix, strip the prefix before forwarding, because the proxy only serves `/c/...` and `/health`.

Then open the Navidrome tab in RichPresence settings, set **Album Art Mode** to **Navidrome via Cover Proxy**, and fill in the proxy URL and the same secret.

### With cron

On hosts without user systemd, put the binary and its `.env` file in one directory and keep it alive from `crontab -e`. `flock -n` makes the extra runs exit right away while the proxy is already up, so cron restarts it within a few minutes of a crash or reboot.

```cron
*/5 * * * * cd ~/cover-proxy && flock -n .lock ./navidrome-cover-proxy >> proxy.log 2>&1
```

### NixOS

```nix
systemd.services.navidrome-cover-proxy = {
  wantedBy = [ "multi-user.target" ];
  after = [ "network.target" ];
  environment = {
    LISTEN_ADDR = "127.0.0.1:8085";
    NAVIDROME_URL = "http://127.0.0.1:4533";
    NAVIDROME_USER = "covers";
  };
  serviceConfig = {
    ExecStart = lib.getExe inputs.navidrome-cover-proxy.packages.${pkgs.system}.default;
    EnvironmentFile = "/run/secrets/navidrome-cover-proxy"; # SIGNING_SECRET=... and NAVIDROME_PASSWORD=...
    DynamicUser = true;
  };
};
```
