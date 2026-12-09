# Security

## What live13cli protects

The Remote Script runs inside Live and serves one Unix socket. Its rules:

- Only the user who runs Live can connect (folder 0700, socket 0600, user id checked on every connection). Nothing listens on the network.
- A client can use the public Live API and nothing else. It cannot run its own Python inside Live.
- `reload`, which re-runs script code from disk, is off unless Live was started with `LIVE13CLI_DEV=1`.
- One client cannot stall Live's main thread: connections, buffers and batch sizes are capped.

Any program running as you can use the socket while the `Live13CLI` Control Surface is selected. That is by design. The `--expect`, `--force` and `--unsafe` flags prevent accidents; they do not stop a hostile client.

## Report a vulnerability

Use GitHub's private report form: the repository's **Security** tab, then **Report a vulnerability**. Do not open a public issue for it.

Include the version (`live13cli version` and `live13cli ping`), your Live and macOS versions, and the steps to reproduce.

Worth reporting: a client that runs its own code inside Live, another user who connects or reads the socket's data, a path outside the socket folder that the script writes to, a request that freezes or crashes Live through the script's own code.

Not a vulnerability here: a crash inside Live caused by a Live API function. Report the function in a normal issue so it can join the refused list.

Only the latest release gets fixes.
