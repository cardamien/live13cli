# Contributing

Issues and pull requests are welcome. For a larger change, open an issue first and describe what you want to do.

## Set up

Follow the README's Install section. For work on the Remote Script, start Live with `LIVE13CLI_DEV=1` (README, Security) so `reload` works. Use a throwaway Live set: the commands change the set that is open.

## Layout

| Path | Holds |
|---|---|
| `main.go`, `cli.go` | Command line parsing, the socket client, retries |
| `watch.go`, `logs.go`, `check.go` | `watch` and `wait`; `log`; `check-device` |
| `remote_script/Live13CLI/__init__.py` | The transport inside Live: socket, timer pump, limits |
| `remote_script/Live13CLI/handlers.py` | Every command, the guards, the id registry |
| `remote_script/tests/` | Python tests and the stand-in `Live` module |

## Rules for the Remote Script

- Python 3.11, standard library only. Live embeds its own Python; nothing can be installed into it.
- No threads and no blocking calls. Everything runs on Live's main thread from a 10 ms timer; a call that waits freezes Live's interface.
- Names starting with `_` stay unreachable from a request, on every route.
- Never hand a function or method to a client as an object, and never call a method of a plain Python value on a client's behalf.
- Do not copy code from Ableton's own Remote Scripts, and do not add dumps of Live's API or log output to the repository. Calls into Live's modules at run time are fine.

## Checks before a pull request

```bash
gofmt -l .                                             # prints nothing
go vet ./...
go test -race ./...
python3 -m unittest discover -s remote_script/tests
```

Add a test for each fix: a Go test for the command line, a Python test against the stand-in for the script. A test should fail without your change.

The tests do not start Live. If you change the Remote Script, also run this in Live on a throwaway set and paste the result in the pull request:

1. `./install.sh`, then `live13cli reload` (or restart Live after a change to `__init__.py`).
2. `live13cli ping`: the two hashes match and the version is right.
3. `live13cli children live_set --prop tracks`, one `set`, one `call`, then undo in Live.
4. `live13cli check-device audio_effects/Reverb`: PASS, and the test track is gone.
5. Whatever your change touches.

State the Live version you tested with.

## Style

- Keep changes small and tied to one purpose. Do not reformat code you do not change.
- Errors a client can see have a short code (`bad-arg`) and a message that says whether anything ran.
- Update `README.md` and add a `CHANGELOG.md` line for anything a user can notice. The command and the script share one version number (`main.go`, `handlers.py`).

## Security reports

Not in a public issue: see [SECURITY.md](SECURITY.md).

## Licence

By contributing you agree that your contribution is released under the MIT licence of this repository.
