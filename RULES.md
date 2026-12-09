# live13cli Rules

Operational rules for LLM agents using live13cli. Read this file before your first command in a session. For installation, the full command reference and the security model, see `README.md`.

Every reply is JSON. Examples use `live13cli` for the binary; call it by absolute path when it is not on `PATH`.

## 1. Session Setup

1. **Find the Live that owns the socket.** With several Live versions installed, only the one with the `Live13CLI` Control Surface answers. Check `pgrep -fl "Ableton Live"` and address the Live you mean by app path (`open -a "/Applications/<your Live>.app"`), never by name: every version shares the bundle id `com.ableton.live`.
2. **Ping.** `live13cli ping` prints Live's, Python's and the script's version. Copy the version into results and reports; never take it from older notes. `no Live13CLI socket` means Live is not running, the Control Surface slot is not set, or another session's Live holds the socket.
3. **Compare hashes.** `ping` returns `loaded_hash` and `disk_hash`. Different values mean `install.sh` ran and Live has not picked the change up: restart Live (`live13cli restart`).
4. **Check that no other session is driving Live.** Another session's watch, test device or virtual Push run is disturbed by your loads and set changes. `live13cli raw '{"cmd":"watching"}'` lists open watches.
5. **Work on a saved set.** `set`, `undo`, `crop`, `stop_all_clips`, `load --replace` and `press_current_dialog_button` can destroy work. Never undo in a set another session has edited.

## 2. Look Up First

- `live13cli info <path>` lists every property (value, settable, observable), child list and function of an object. Run it before the first `get`, `set` or `call` on a class you have not used.
- `live13cli survey` prints every public class and member of Live's internal `Live` module as your Live reports it. Use it when `info` does not show what you need.
- Paths start at `live_set`, `live_app` or `id N`, then follow the Live Object Model: `live_set tracks 0 devices 1 parameters 3`. Names starting with `_` are refused.
- An `id` is valid for the life of the object, within one run of the script. After Live restarts the script, use paths again.
- `call` works on Live objects only. A string such as a track name is not a call target.

## 3. Reading and Writing

| Command | Use |
|---|---|
| `get <path> [--prop P]` | read an object or one property |
| `children <path> --prop tracks` | list a child list, each with id and path |
| `set <path> --prop P --value V` | write a property; V is JSON, else a plain string |
| `call <path> --fn F --args '[...]'` | call a function; objects as `{"id": N}` or `{"path": "..."}` |
| `batch '<steps>'` | several requests in one round trip; stops at the first error unless `--continue` |

- **Read back after every write.** A `set` can be accepted and clamped or ignored: `get` the property and compare.
- **Deleting needs `--expect`.** A `delete_*` or `remove_*` call is refused (`needs-expect`) unless `--expect '{"live_set tracks 1": "Bass"}'` names the exact object and its current name. Do not use `--force` or `call --unsafe` to get past a refusal; read the refusal and fix the target.
- **Never call** `store_chosen_bank` (crashes Live 13 betas), `show_on_the_fly_message`, `set_notes`, `remove_notes` or `replace_selected_notes`. For notes use `add_new_notes`, `get_all_notes_extended`, `apply_note_modifications` and `remove_notes_extended`.
- **Retry a write only with its key.** Each write carries an idempotency key. When the connection drops, the command prints the key; rerun with `--key K` so a write that already ran is not run twice.
- **Do not read the deprecated Track routing properties** (`current_input_routing` and the seven like it): each read writes an error line to Live's log. `info` lists them without reading them.
- **Undo is one step per `set`, `call` and `batch`**, but Live may group or split steps. Check the state after an undo instead of counting steps.

## 4. Browser and Loading

- `browse`, `search TEXT --loadable` and `load ITEM` take a path (`audio_effects/Reverb`) or an `id N` from an earlier reply.
- `Track.insert_device` accepts only Live's own device names, never an `.amxd` name or path. Load our devices with `load`.
- `load` appends at the chain end unless `--position N` is given, and an instrument loaded onto a track that already has one replaces it. Read `replaced` in the reply, tell the user, and mention undo.
- `load --replace <device>` hot-swaps and then clears the hot-swap target. Never leave `browser.hotswap_target` set, or the next load replaces that device too.
- A Max for Live device holds Live while Max loads it: several seconds on the first load of a session. `load` waits up to 60 s; do not send other commands meanwhile.

## 5. Watch and Wait

- `watch` ends with Ctrl-C, `--count N` or `--for S`. Always give `--for` or `--count` in an unattended command.
- Closing a watch removes its listeners. A watch left open blocks `live13cli restart`.
- `wait ... --timeout S` exits 0 on a match and 4 on a timeout. Treat 4 as a failed condition, not an error in the tool.

## 6. Checking a Device

- `live13cli check-device "<browser path>.amxd"` before releasing a device. PASS exits 0, FAIL exits 3. It fails on any problem line in Live's log, whichever device wrote it.
- Run it on a set with no other Max devices. To attribute a failure, remove your device and rerun: lines that persist belong to another device. Record the log's tail before loading, then compare against it.
- It does not cover Push's own views, the device in Max's editor or Info View text.
- `live13cli log mark` prints a position N; `live13cli log since N` prints the problem lines after it and exits 3 if there are any. Use the pair around any manual test.
- Ctrl-C during `check-device` restores the main volume and removes the test track. If a run is killed any other way, check the volume and the leftover track.

## 7. Dialogs and Restart

- Read a modal dialog before answering: `get live_app --prop current_dialog_message` and `current_dialog_button_count`. Buttons count from the left (on the save dialog 0 is Don't Save, 1 is Cancel). Pressing the wrong button loses work.
- Live's Quit menu reports disabled while a save dialog is open. Resolve the dialog first.
- **Restart Live only with `live13cli restart`.** It is refused while another client holds a watch (exit 2) and while the set has unsaved changes. `--discard` answers Don't Save; `--force` skips the watch check. Use neither without the user's say-so.
- A restart is needed only for: a changed `__init__.py` of the Remote Script, or after long runs of opening and closing Max devices, which Live never frees memory for. A changed `handlers.py` needs only `reload`, which works only when Live started with `LIVE13CLI_DEV=1`.
- After a force-quit, move (do not delete) `CrashDetection.cfg`, `CrashRecoveryInfo.cfg`, `Undo/` and `Undo.lock` from the newest `~/Library/Preferences/Ableton/Live <version>/` to a temporary folder before relaunching, so no recover-the-set prompt appears.
- Live starts every control surface script twice at launch. A request that gets `restarting` ran nothing; the command retries once by itself.

## 8. Exit Codes and Errors

| Code | Meaning |
|---|---|
| 0 | OK |
| 1 | no socket, or a transport error |
| 2 | bad command line; `restart` refused |
| 3 | Live answered with an error; `check-device` FAIL; `log since` found lines |
| 4 | `wait` timed out |

Error names with exit 3: `bad-path`, `bad-prop`, `bad-fn`, `bad-arg`, `bad-id`, `stale-id` (the object was deleted), `read-only`, `live-refused`, `needs-expect`, `expect-failed`, `unsafe`, `reload-disabled`, `busy` (16 connections in use), `unknown-command`, `exception`. A failing command is a result to report, not an error to hide: never add `|| true` or discard stderr.

## 9. Several Agents on One Live

All clients share one Live, one set, one selection and one `browser.hotswap_target`; there are no sessions. Measured on a Live 13 beta, 2026-12-09: 18 parallel `load` commands (3 devices onto each of 2 tracks, 3 rounds) all exited 0 and every device landed on the track it named; two parallel loads of different devices onto different tracks also worked; `hotswap_target` stayed `None`.

- **Own one track each.** Create your own track and write only to it. Loads and writes to different tracks, and several loads onto one track, are safe in parallel.
- **Reads are free.** `get`, `info`, `children` and `watch` do not disturb anyone. Give every `watch` a `--for` or `--count`: an open watch blocks another agent's `restart`.
- **The selection is shared.** `load` selects the target track and leaves it selected, so another agent's selected track changes under it. Select the track you need again before any command that depends on the selection, and never rely on it holding across commands.
- **Do not touch what you did not create.** Delete only with `--expect` naming your own object. Never `undo`, `restart`, answer a dialog or run `check-device` while another agent works in the set: `check-device` fails on any device's log line and changes the main volume.
- **Max devices serialize everyone.** Loading a Max for Live device holds Live for seconds; every other client waits. Announce a Max load, do it alone, then continue.
- **Limits.** The 17th connection gets `busy` (16 at once). Retry after a pause; do not open a pool of long-lived connections.
- **A shared log is shared blame.** Record `log mark` before your test and read `log since N`, but check lines against another agent's device before attributing them (section 6).
- **The rest is not measured.** Parallel `set` on one property, parallel `--replace` onto one device and parallel `batch` ordering are untested: serialize them between agents.

## 10. Adding a Rule

A tested fact that applies to nearly every session goes here. Change the command reference in `README.md`, not here.
