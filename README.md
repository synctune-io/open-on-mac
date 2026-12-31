# Tailnet Launcher

Opens chosen apps on your Mac from your phone, over your own [Tailscale](https://tailscale.com) network. It also
works when the app was fully quit, because this small helper is what stays running.

Use the web page it serves, or the **Open on Mac** button in the phone apps of
[Moguri](https://github.com/moguri-dev/moguri-android), [Denote](https://github.com/denote-io/denote-android) and
[Fire Tools](https://github.com/fire-tools-inc/fire-tools-mobile). The button appears by itself when the helper runs.

- A phone can only pick from your list. It cannot run commands or quit apps.
- Only the Tailscale logins you allow can use it. Nothing is reachable from the internet.
- One binary, no dependencies, no account and no telemetry.

## Install

You need macOS, [Go](https://go.dev/dl/) 1.27 or newer, and Tailscale signed in on the Mac and the phone, with
[HTTPS certificates](https://tailscale.com/kb/1153/enabling-https) on.

```bash
git clone https://github.com/synctune-io/tailnet-launcher.git && cd tailnet-launcher
go build -o tailnet-launcher . && ./tailnet-launcher install
```

This starts the helper now and at every login, publishes it on port 8445 of your tailnet, and prints its address.
Open the address on your phone. In Chrome, **Add to Home screen** keeps it as an app.

To update, run `git pull` and the second line again. To remove it:

```bash
./tailnet-launcher uninstall
```

## Choose the apps

Edit `~/Library/Application Support/tailnet-launcher/config.json`, then run `install` again.

**A Mac app** needs its bundle ID, which `osascript -e 'id of app "Notes"'` prints:

```json
{ "id": "notes", "name": "Notes", "bundleId": "com.apple.Notes" }
```

**A stack**, such as a Docker Compose project, needs the command that starts it and a way to recognize it:

```json
{
  "id": "my-stack",
  "name": "My stack",
  "stack": {
    "dir": "/Users/ada/my-stack",
    "command": ["docker", "compose", "up", "-d", "--wait"],
    "envFile": ".env",
    "identityPort": { "key": "WEB_PORT", "default": 8080 },
    "identityApp": "my-stack",
    "pagePort": { "key": "WEB_PORT", "default": 8080 }
  }
}
```

It counts as running when `http://127.0.0.1:<identityPort>/api/v1/identity` answers with `{ "app": "my-stack" }`.
A port saved under `key` in `envFile` wins over the default. `pagePort` is the page to show on the Mac.

`httpsPort` can be changed too, but the phone apps look for the helper on 8445.

## When it does not work

- **Your Mac does not answer:** it is asleep or shut down, or Tailscale is off. After a restart, sign in on the Mac first.
- **The app opened but you see nothing:** the Mac is locked, and the app is behind the lock screen.
- **A stack did not start:** the page shows the last line of its command. Docker must be running if it needs it.
- The log is `~/Library/Logs/tailnet-launcher.log`.

## More

[API and security model](docs/api.md) · [Contributing](CONTRIBUTING.md) · [Report a vulnerability](SECURITY.md) ·
[MIT license](LICENSE)
