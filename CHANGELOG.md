# Changelog

## Unreleased

- `restart [--discard] [--force]`: quits Live and relaunches it (the running app, or the `.app` in `LIVE13CLI_APP` when Live is not running), then waits for the script. Refused while another client has a watch open; a Save dialog is cancelled unless `--discard`. Measured on a Live 13 beta: quit 2.3 s, relaunch to script 7.1 s.

## 0.6.0 (2026-12-08)

First public release (MIT).

Security:

- The delete guard checks the object the call deletes. `--expect` must name that exact track, return track, scene, device or clip with its current name; before, any matching entry unlocked the call. `delete_*` and `remove_*` functions without a single target need `--force`.
- `call` works on Live objects only. Calling a method of a plain value (a string's `format`) could read Python internals; it is now refused (`bad-fn`).
- Functions and methods are never registered as ids, and are refused as arguments, so a client cannot install an arbitrary method as a Live listener.
- Functions known to crash Live or to block it behind a dialog are refused (`unsafe`) unless `call --unsafe` is given: `store_chosen_bank`, `show_on_the_fly_message`, `set_notes`, `remove_notes`, `replace_selected_notes`.
- `reload` is off unless Live starts with `LIVE13CLI_DEV=1`, since it re-runs code from a folder any of the user's programs can write. `ping` reports the setting.
- Socket: the folder is forced to 0700 and refused when it is a symlink or another user's; the socket is bound under umask 077; only a stale socket is removed at the path; each connection's user id is checked; the logs are opened without following symlinks and set to 0600, also when an older version made them. The command refuses a socket it does not own.
- Limits: 16 connections (then `busy`), idle connections closed after 300 s unless they hold a watch, 16 MB of buffered data per connection, 1 MB read per connection per tick, 1,000 steps per batch, 100,000 ids.
- Teardown no longer waits on each open connection (100 idle connections held Live's main thread for 20 s).

Changed:

- `check-device` sends no `--force`: it deletes its test device and track with `--expect`, never sends a negative index, and on Ctrl-C restores the main volume and removes the test track.
- `install.sh` honours `LIVE_USER_LIBRARY` and removes stale script files in the destination.
- Module path `github.com/cardamien/live13cli`.
- Python tests for the Remote Script against a stand-in for Live's modules (`remote_script/tests`).

Earlier development happened in a private repository; this public history starts at 0.6.0.
