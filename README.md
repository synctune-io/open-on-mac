# Tailnet Launcher

Opens and closes chosen apps on your Mac from your phone, over your own [Tailscale](https://tailscale.com) network. It also
works when the app was fully quit, because this small helper is what stays running.

Use the web page it serves, or the **Open on Mac** button in the phone apps of
[Moguri](https://github.com/moguri-dev/moguri-android), [Denote](https://github.com/denote-io/denote-android) and
[Fire Tools](https://github.com/fire-tools-inc/fire-tools-mobile). The button appears by itself when the helper runs.

- A phone can only open and close what is on your list. It cannot run commands.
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
    "stopCommand": ["docker", "compose", "stop"],
    "envFile": ".env",
    "identityPort": { "key": "WEB_PORT", "default": 8080 },
    "identityApp": "my-stack",
    "pagePort": { "key": "WEB_PORT", "default": 8080 }
  }
}
```

It counts as running when `http://127.0.0.1:<identityPort>/api/v1/identity` answers with `{ "app": "my-stack" }`.
A port saved under `key` in `envFile` wins over the default. `pagePort` is the page to show on the Mac.

Without `stopCommand`, the page has no **Close** button for the stack. Mac apps always have one.

`httpsPort` can be changed too, but the phone apps look for the helper on 8445.

`port` is the local port, 21030 unless you change it. Installs from before that default keep 21010, which
[stainless-searxng](https://github.com/stainless-browser/stainless-searxng) also uses. To move, set `port`, then run
this before `install`:

```bash
tailscale serve --bg --https=8445 http://127.0.0.1:21030
```

## Use the address without a port

To also open the page at `https://<mac>.<tailnet>.ts.net`, leave `httpsPort` alone and run this once:

```bash
tailscale serve --bg --https=443 http://127.0.0.1:21030
```

Use the `port` from your settings. Check `tailscale serve status` first: the command replaces what is there. `uninstall` does not undo it;
`tailscale serve --https=443 off` does.

**If Moguri was there**, its Android app saved that address. Keep it working without pairing again:

1. Add this to `config.json`, with Moguri's local port, and run `install` again. Android apps that show a web page have
   `; wv)` in their user agent, and browsers do not.

   ```json
   "passOn": { "userAgent": "; wv)", "port": 47831 }
   ```

2. Run the command above, then these two. The first keeps Moguri's API at the old address. The second gives Moguri its
   own address for browsers, `https://<mac>.<tailnet>.ts.net:47831`.

   ```bash
   tailscale serve --bg --https=443 --set-path=/phone http://127.0.0.1:47831/phone
   tailscale serve --bg --https=47831 http://127.0.0.1:47831
   ```

A browser, or Moguri added to the Home screen from one, has to pair again at the new address. Do not run the `tailscale serve`
command in Moguri's settings after this: it gives the address back to Moguri.

## When it does not work

- **Your Mac does not answer:** it is asleep or shut down, or Tailscale is off. After a restart, sign in on the Mac first.
- **The app opened but you see nothing:** the Mac is locked, and the app is behind the lock screen.
- **A stack did not start:** the page shows the last line of its command. Docker must be running if it needs it.
- **An app did not close:** it is asked to quit, never forced, so it may be waiting for an answer about unsaved work.
- The log is `~/Library/Logs/tailnet-launcher.log`.

## More

[API and security model](docs/api.md) · [Contributing](CONTRIBUTING.md) · [Report a vulnerability](SECURITY.md) ·
[MIT license](LICENSE)
