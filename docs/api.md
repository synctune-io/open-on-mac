# API

The helper listens on `127.0.0.1:21030`. Tailscale Serve publishes it at `https://<mac>.<tailnet>.ts.net:8445`.

| Request | Answer |
| --- | --- |
| `GET /api/v1/identity` | `{ "app": "open-on-mac", "apiVersion": 1 }`, without a login |
| `GET /api/v1/apps` | `{ "apps": [status] }` |
| `GET /api/v1/apps/{id}` | One status |
| `POST /api/v1/apps/{id}/open` | `202` and the status. Needs the header `X-Open-On-Mac: 1` |
| `POST /api/v1/apps/{id}/close` | `202` and the status. Needs the same header |

A status is `{ "id", "name", "state", "canClose", "error"? }`. `state` is `stopped`, `starting`, `running` or `closing`;
`error` says why the last opening or closing failed. Opening an app that is running brings it to the front. While an app
is starting or closing, both requests change nothing.

Closing asks a Mac app to quit, as its own menu does, and runs the `stopCommand` of a stack. Nothing is forced: an app
that still runs after 20 seconds is `running` again, with an `error`. `canClose` is false for a stack without a
`stopCommand`.

IDs are the ones in the settings. The phone apps ask for `moguri`, `denote` and `fire-tools`; leave those as they are.

Failures are `{ "error": { "code", "message" } }`: `identity_not_allowed`, `origin_denied` and `host_denied` (403),
`unknown_app` (404), `cannot_close` (409).

## Clients

The name `open-on-mac` in the identity and the header is the project's first one. It stays, because released apps look
for it.

Check the identity first, with redirects off and a short timeout. No answer, a 502 or another `app` means there is no
helper: hide the button. After opening, ask for the status until it is `running` or has an `error`, then reconnect to
the app itself.

## Passing pages on

With `passOn` in the settings, `GET` and `HEAD` requests whose user agent contains `passOn.userAgent` go to
`http://127.0.0.1:<passOn.port>`, except those under `/api/`. The other app gets the same host and Tailscale login, and
decides itself whether to answer. When it is not running, the answer is a 502 with `app_not_running`.

## Security

- A phone can only name an app from the list in the settings. No request carries a command, path or address.
- Only the Tailscale logins in `allowedLogins` are accepted. Tailscale Serve sets that header and removes copies
  sent by callers. Programs on the Mac could forge it, but they can open and close apps anyway.
- Other websites cannot use it: opening and closing need a header they may not send, the `Origin` must match, and the host name
  must be a Tailscale or local one.
- It is never published with Tailscale Funnel.
