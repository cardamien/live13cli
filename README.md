# live13cli

Drive a running Ableton Live 13 set from the terminal: read and write properties, call functions, watch for changes, browse and load devices, and check a device against Live's log. Built for coding agents and scripts; every reply is JSON. macOS.

`live13cli` is not made, endorsed or supported by Ableton. It uses the Remote Script interface, which Ableton does not document and may change in any Live update.

- [How it works](#how-it-works)
- [Install](#install)
- [First commands](#first-commands)
- [Commands](#commands)
- [Paths, ids and values](#paths-ids-and-values)
- [Browser: browse, search, load](#browser-browse-search-load)
- [Watching for changes](#watching-for-changes)
- [Checking a device: check-device](#checking-a-device-check-device)
- [Safety](#safety)
- [Security](#security)
- [Reference](#reference)
- [Tests](#tests)

## How it works

Live talks to control surfaces through small Python programs called Remote Scripts. Push and Launchkey each have one. `Live13CLI` is one more. It listens on a socket file instead of a hardware controller, and `live13cli` sends it commands.

```
live13cli (Go)  --one JSON line per request-->  ~/Library/Application Support/live13cli/live.sock
                                                Live13CLI Remote Script, on Live's main thread:
                                                a Live timer every 10 ms: accept, read, run, reply
```

The script uses no threads. It polls non-blocking sockets from a `Live.Base.Timer` every 10 ms, so a request takes about 10 ms. Each timer tick stops starting new requests after 20 ms of work, so a burst never stalls Live's interface.

The script has two files. `__init__.py` is the transport. `handlers.py` holds every command.

## Install

You need:

- macOS and Ableton Live 13. Development and testing used Live 13.0 beta builds. Live 12 is untested.
- Go 1.26 or later, to build the command.

```bash
git clone https://github.com/cardamien/live13cli.git
cd live13cli
go build -o live13cli .
./install.sh
```

`install.sh` copies the two script files to `~/Music/Ableton/User Library/Remote Scripts/Live13CLI/`. If your User Library is somewhere else, give its folder: `LIVE_USER_LIBRARY="/path/to/User Library" ./install.sh`.

Then, once:

1. Restart Live. Live scans the Remote Scripts folder only at launch.
2. Open Live's Settings, then Tempo & MIDI.
3. Choose `Live13CLI` in an empty Control Surface slot.
4. Leave Input and Output on None.

Put the command on your `PATH` so the examples below work as written, for example `ln -s "$PWD/live13cli" /usr/local/bin/live13cli`.

Uninstall: set the Control Surface slot back to None, delete the `Live13CLI` folder from Remote Scripts, and delete `~/Library/Application Support/live13cli/`.

## First commands

```bash
live13cli ping                                        # Live, Python and script versions
live13cli children live_set --prop tracks             # the tracks, each with an id and a path
live13cli get live_set --prop tempo
live13cli set live_set --prop tempo --value 120
live13cli call live_set --fn create_midi_track --args '[-1]'
live13cli set id 5 --prop name --value Bass           # ids come from earlier replies
live13cli get live_set tracks 0 mixer_device volume --prop value
live13cli info live_set tracks 0                      # every property, child list and function
```

If `ping` answers `no Live13CLI socket`, Live is not running or the Control Surface slot is not set.

## Commands

| Command | Does |
|---|---|
| `version` | This command's version. The script's version is in `ping`; the two share one number |
| `ping` | Live version, Python version, script version, ids handed out, whether `reload` is enabled |
| `get <path...> [--prop P]` | Read an object (as `{id, type, name, path}`) or one property |
| `set <path...> --prop P --value V` | Write a property. V is JSON (`120`, `true`, `"text"`), else a plain string. Integers become floats where Live wants a float |
| `call <path...> --fn F [--args JSON]` | Call a function. Arguments are a JSON list; objects are given as `{"id": N}` or `{"path": "..."}` |
| `children <path...> [--prop P]` | List a child list (`tracks`, `devices`, `parameters`, `clip_slots`...) |
| `info <path...>` | Every property (value, settable, observable), child list (count) and function of an object |
| `watch <path...> --prop P[,Q\|*] [--every MS] [--count N] [--for S]` | Stream changes as JSON lines |
| `wait <path...> --prop P --value V [--op OP] [--timeout S]` | Return when the value matches (exit 0) or time out (exit 4) |
| `browse [root/Folder/...]` | Browser roots and Places, or a folder's items |
| `search TEXT [--root R,R] [--loadable] [--limit N] [--depth N]` | Find browser items by name |
| `load ITEM [--track PATH] [--position N] [--replace DEVICE]` | Load a device or preset onto a track, or hot-swap one |
| `check-device ITEM [--kind audio\|midi] [--play S] [--settle S] [--keep]` | Load, select, play, sweep parameters, stop and delete on a fresh track, reading Live's log after each step |
| `log mark \| since N \| tail [N] \| path [--all]` | Live's `Log.txt`, problem lines only by default |
| `batch '<steps>' [--continue]` | Several requests in one round trip (`-` reads stdin). Stops at the first error unless `--continue`. At most 1,000 steps |
| `survey` | Every public class and member of Live's internal `Live` module, as your Live reports it |
| `reload` | Re-import `handlers.py` without restarting Live. Off by default; see [Security](#security) |
| `restart [--discard] [--force]` | Quit Live and relaunch it, then wait for the script. Refused (exit 2) while another client has a watch open (`--force` skips that), and when the set has unsaved changes: the quit is cancelled unless `--discard` answers Don't Save. Never force-quits; exit 1 if Live does not quit within 60 s |
| `raw '<json>'` | Send one request as is |

Common flag: `--timeout SECONDS` (default 10).

## Paths, ids and values

Paths start at `live_set`, `live_app` or `id N`, then follow the Live Object Model: `live_set tracks 0 devices 1 parameters 3`. Run `info` on any object to see what it offers, or `survey` for the whole API.

Each object in a reply carries an `id` and its canonical `path`. An id stays valid for the life of the object, within one run of the script. After Live restarts the script, use paths again. Names starting with `_` are refused.

Build Live's value types with `{"new": "Module.Class", "args": {...}}`. For example, notes:

```bash
live13cli call live_set tracks 0 clip_slots 0 clip --fn add_new_notes \
  --args '[[{"new":"Clip.MidiNoteSpecification","args":{"pitch":60,"start_time":0.0,"duration":1.0,"velocity":100}}]]'
```

Value objects that Live returns (notes, routing types, browser items) come back with an `id` and their readable fields. Pass them back by id, or change them with `set id N`. Live's vector types cannot be built from Python. To edit notes, read them, change them, and pass the same items back:

```bash
live13cli call id 25 --fn get_all_notes_extended            # notes with ids, e.g. 300, 301
live13cli set id 300 --prop velocity --value 42
live13cli call id 25 --fn apply_note_modifications \
  --args '[{"vector":"Clip.MidiNoteVector","items":[{"id":300},{"id":301}]}]'
```

Use the current note functions: `add_new_notes`, `get_all_notes_extended`, `apply_note_modifications`, `remove_notes_extended`.

`call` works on Live objects only. A plain value such as a track's name (a string) is not a call target.

## Browser: browse, search, load

```bash
live13cli browse                                            # roots and your Places
live13cli browse "audio_effects/Reverb"
live13cli search Hybrid --root audio_effects,instruments --loadable --limit 8   # one JSON line per match
live13cli load audio_effects/Reverb --track "live_set tracks 1" --position 0
live13cli load "audio_effects/Chorus-Ensemble/Warm Chorale.adv" --track "live_set tracks 1"
live13cli load "My Devices/Echo/Echo.amxd" --track "live_set tracks 1"         # a file in a Place
live13cli load audio_effects/Delay --replace "live_set tracks 1 devices 0"     # hot-swap in place
```

- Give an item as `"root/Folder/Name"` or as `id N` from a `browse` or `search` reply. Roots: `audio_effects clips current_project drums instruments max_for_live midi_effects packs plugins samples sounds user_library`, plus each Place by its name. Add a folder to Live's Places to load your own `.amxd` files from it.
- Device files show without their extension (`Echo`), presets with it (`Warm Chorale.adv`). The path matcher accepts either form for devices.
- `search` walks the browser in 150 ms chunks and continues by itself. It goes into folders, roots and devices (where presets live).
- `load` selects the track, loads the item, and moves the new device to `--position`. Live itself always appends at the end. The reply holds the new device, its index and the track's devices. An instrument loaded onto a track that already has one replaces it; the reply lists the old one under `replaced`, and undo brings it back.
- `--replace` hot-swaps through Live's hot-swap target, then clears the target. Otherwise Live would stay in hot-swap mode and the next load would replace that device too.
- Loading a Max for Live device holds Live while Max loads it, several seconds the first time in a session. `load` waits up to 60 s by default.

## Watching for changes

```bash
live13cli watch live_set --prop tempo,is_playing           # one JSON line per change, Ctrl-C to stop
live13cli watch id 5 --prop '*' --for 10                   # every observable property of an object
live13cli watch live_set --prop current_song_time --every 250   # at most 4 updates a second
live13cli wait live_set --prop is_playing --value true --timeout 5
live13cli wait live_set tracks 0 mixer_device volume --prop value --value 0.5 --op ge
```

`watch` prints the current value first (`"event": "initial"`), then `"change"` events with a timestamp. It uses Live's own listeners, so a change arrives as Live makes it. `--every MS` merges fast changes. `--count N` and `--for S` end the watch.

Closing a watch (Ctrl-C, the end of `--count` or `--for`, the process exiting) removes its listeners in Live. `live13cli raw '{"cmd":"watching"}'` lists any still open. Deleting a watched object ends its subscriptions with `"event": "gone"`.

`wait` returns as soon as the value matches (exit 0, printing the event) or after `--timeout` (exit 4). `--op` is `eq` (default), `ne`, `gt`, `ge`, `lt` or `le`. Objects match on their name or id. With `--prop '*'`, the properties Live refuses to observe on that object are listed under `skipped`.

## Checking a device: check-device

```bash
live13cli check-device audio_effects/Reverb --play 2
live13cli check-device "My Devices/Echo/Echo.amxd" --kind midi
live13cli log mark            # prints a position N; later:
live13cli log since N         # new errors, warnings, Max and MxDCore lines; exit 3 if any
```

`check-device` answers one question: does this device load, play and unload without writing a problem line to Live's log? It turns the main volume to 0 and makes a fresh track. `--kind` is `audio` or `midi`; by default it follows the item's root and tries the other one if the load fails. Then it runs:

| Step | What happens |
|---|---|
| load | The item is loaded onto the new track (Max devices: up to 90 s) |
| select | The track and the device are selected, which is what Push's device view follows |
| push banks | Max devices only: the Push parameter banks saved inside the `.amxd` are counted; none fails |
| play | Transport on. On a MIDI track a 4-beat clip of 6 notes is fired. `--play S` sets the length (default 4) |
| parameters | Every enabled parameter goes to its minimum, its maximum and back, while playing |
| stop | Clips and transport are stopped |
| delete device | The device is deleted, then the track (`--keep` leaves both) |

After each step it waits `--settle S` (default 1.5) and collects the new problem lines from Live's `Log.txt`: errors, warnings, "Message from Max", MxDCore, Python errors and exceptions. Stack-trace lines are folded into a count. A step fails on any such line, whichever device wrote it. PASS exits 0; FAIL exits 3.

The banks step reads the `.amxd` file itself when the browser item is a file, because a device can also set banks at run time. Live's run-time banks are reported beside the saved ones.

`check-device` cannot cover Push's own views, opening the device in Max's editor, or Info View text; the report says so. Ctrl-C restores the main volume and removes the test track.

## Safety

These guards prevent accidents. They are not a security boundary: see [Security](#security).

- **Undo.** Every `set`, `call` and `batch` is wrapped in one Live undo step. Live may still group or split steps by its own rules, so check the state after an undo instead of counting on a fixed number.
- **Repeats.** Each write carries an idempotency key (random, or `--key K`). A repeat with the same key returns the first reply with `replayed: true` and runs nothing. When a write's connection drops, the command prints the key to retry with.
- **Deleting.** A `delete_*` or `remove_*` call is refused (`needs-expect`) unless `--expect` names the exact object the call deletes, with its current name:

  ```bash
  live13cli call live_set --fn delete_track --args '[1]' --expect '{"live_set tracks 1": "Bass"}'
  ```

  If track 1 is not called "Bass", or the map names another object, nothing runs (`expect-failed`). This works for tracks, return tracks, scenes, devices and clips. Other `delete_*` and `remove_*` functions have no single target to confirm and need `--force`. `--force` skips the check everywhere. `--expect` also works on `set`.
- **Refused functions.** A few functions are refused (`unsafe`) because they are known to crash Live or to block it until someone answers a dialog: `store_chosen_bank`, `show_on_the_fly_message`, `set_notes`, `remove_notes`, `replace_selected_notes`. `call --unsafe` runs them anyway.
- **Stale script.** `ping` returns `loaded_hash` (the script files when Live loaded them) and `disk_hash` (the files now). Different values mean `install.sh` ran and Live has not picked the change up.

Functions outside these guards can still destroy work or quit Live: `undo`, `stop_all_clips`, `crop`, `press_current_dialog_button`, `load --replace`, and every `set`. Work on a saved set.

## Security

`live13cli` gives a terminal the same control over Live that a control surface has. Treat it that way.

- **Who can connect.** Only your own user. The socket folder is created with mode 0700 and the socket with 0600. The script refuses to start if the folder is a symlink or belongs to another user, and it checks the user id of every connection. Nothing listens on the network.
- **What a client can do.** Everything the public Live API allows, including deleting tracks, sending MIDI to hardware and answering Live's dialogs. Any program running as you can use the socket while the Control Surface slot is set. Set the slot to None when you do not use it.
- **What a client cannot do.** Run Python of its own inside Live. Names starting with `_` are refused on every route, functions and methods are never handed out as objects, and `call` refuses plain Python values.
- **`reload` is off by default.** It re-runs `handlers.py` from the Remote Scripts folder, which any program running as you can rewrite. Enable it for development only, by starting Live with a variable set:

  ```bash
  open -a "/Applications/<your Live>.app" --env LIVE13CLI_DEV=1
  ```

- **Limits.** 16 connections at once (the next one gets `busy`), 16 MB of buffered data per connection, 1,000 steps per batch. An idle connection is closed after 300 s unless it holds a watch.

To report a vulnerability, see [SECURITY.md](SECURITY.md).

## Reference

### Dialogs

Live's modal dialogs can be read and answered through the API, and the script keeps answering while one is open:

```bash
live13cli get live_app --prop current_dialog_message
live13cli get live_app --prop current_dialog_button_count
live13cli call live_app --fn press_current_dialog_button --args '[N]'
```

Buttons count from the left. Read the message first: pressing the wrong button on a save dialog loses work.

### Exit codes

| Code | Meaning |
|---|---|
| 0 | OK |
| 1 | No socket, or a transport error |
| 2 | Bad command line |
| 3 | Live answered with an error; `check-device` FAIL; `log since` found lines |
| 4 | `wait` timed out |

Error names with exit 3: `bad-path`, `bad-prop`, `bad-fn`, `bad-arg`, `bad-id`, `stale-id` (the object was deleted), `read-only`, `live-refused`, `needs-expect`, `expect-failed`, `unsafe`, `reload-disabled`, `busy`, `unknown-command`, `exception`.

Warnings that Python raises during a command (Live's deprecation notices) are printed on stderr as `live warning: ...`. They never reach Live's log.

### Environment variables

| Variable | Read by | Does |
|---|---|---|
| `LIVE13CLI_SOCK` | command and script | Another socket path. The script still requires a folder you own, and sets it to 0700 |
| `LIVE13CLI_LOG` | command | Another `Log.txt` for `log` and `check-device` |
| `LIVE13CLI_DEV` | script, at Live's start | `1` enables `reload` |
| `LIVE13CLI_APP` | command | The Live `.app` that `restart` starts when Live is not running |
| `LIVE_USER_LIBRARY` | `install.sh` | The User Library folder, when it was moved |

### Files

The script writes two files beside the socket, in `~/Library/Application Support/live13cli/`: `errors.log` (script failures) and `events.log` (start and teardown times). It never writes to Live's log.

### When Live restarts the script

Live starts every control surface script twice at launch, a few seconds apart. It also restarts scripts when it re-scans MIDI devices, for example when a controller reconnects.

- A request that reaches the copy being torn down gets `restarting`; nothing ran. The command waits up to 15 s for the new copy and retries once.
- A dropped connection is retried only for read-only commands (`ping`, `get`, `children`, `info`, `survey`), since a write might already have run.
- `watch` and `wait` resubscribe by themselves and print `"resubscribed"`.
- A `search` in progress starts again and skips the matches it already printed.
- Ids from before the restart are gone. Use paths.

### Development

Start Live with `LIVE13CLI_DEV=1`, edit `remote_script/Live13CLI/handlers.py`, then run `./install.sh && live13cli reload`. A change to `__init__.py` needs a Live restart. See [CONTRIBUTING.md](CONTRIBUTING.md).

## Tests

```bash
go test -race ./...
python3 -m unittest discover -s remote_script/tests
```

The Go tests cover the command line, exit codes, retry rules and `check-device` against a fake socket. The Python tests run the Remote Script against a stand-in for Live's modules: the delete guard, refused functions, connection and buffer limits, socket permissions and the peer check. No test starts Live; changes to the script also need a manual check in Live, listed in [CONTRIBUTING.md](CONTRIBUTING.md).

## Credits and licence

MIT; see [LICENSE](LICENSE). The 10 ms `Live.Base.Timer` pump follows an idea from whybothercoding/ableton-mcp-server.

Ableton, Live and Push are trademarks of Ableton AG.
