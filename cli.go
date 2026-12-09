package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
)

// parseNumber reads a finite number of a flag: over 0 when positive, else 0 or more.
// NaN, Inf and trailing text are refused.
func parseNumber(s string, positive bool) (float64, bool) {
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) || f < 0 || (positive && f == 0) {
		return 0, false
	}
	return f, true
}

const usageText = `usage: live13cli <command> [args]

  version                                this CLI's version
  ping                                   Live, Python and handler versions
  get <path...> [--prop P]               read an object or one property
  set <path...> --prop P --value V       write a property (V is JSON, else a string)
  call <path...> --fn F [--args JSON]    call a function; JSON list, objects as {"id":N} or {"path":"..."}
  children <path...> [--prop P]          list a child list (tracks, devices, parameters...)
  info <path...>                         properties (value, settable, observable), child lists, functions
  batch '<json steps>' [--continue]      several requests in one round trip and one undo step;
                                         steps are [{"cmd":"set","args":{...}}, ...]; "-" reads stdin
  watch <path...> --prop P[,Q|*] [--every MS] [--count N] [--for S]
                                         one JSON line per change, until --count, --for or Ctrl-C
  wait <path...> --prop P --value V [--op eq|ne|gt|ge|lt|le] [--timeout S]
                                         return when the value matches (exit 0), else exit 4
  browse [root/Folder/...]               browser roots and Places, or a folder's items
  search TEXT [--root R,R] [--loadable] [--limit N] [--depth N]
                                         find browser items by name; one JSON line per match
  load ITEM [--track PATH] [--position N] [--replace DEVICE_PATH]
                                         load a browser item onto a track (ITEM: "id N" or
                                         "root/Folder/Name"; default track: the selected one)
  log mark | log since N [--all] | log tail [N] [--all] | log path
                                         Live's Log.txt on this computer; by default only errors,
                                         warnings, Max and MxDCore lines (exit 3 if since finds any)
  check-device ITEM [--kind audio|midi] [--play S] [--settle S] [--keep]
                                         load, select, play, sweep parameters, stop, delete on a
                                         fresh track; PASS when Live's log stays clean in every step
  survey                                 every class and member in Live's internal Live module
  reload                                 re-import the handlers after install.sh
  restart [--discard] [--force]          quit and relaunch Live, wait for the script; refused (exit 2)
                                         while another client watches, and when the set has unsaved
                                         changes unless --discard; never force-quits
  raw '<json>'                           send one request as is

paths start at live_set, live_app or "id N" (ids come from earlier replies)
writes (set, call, batch) are each one undo step in Live and carry an idempotency key
(--key K to choose it); delete_* and remove_* calls need --expect or --force:
  --expect '{"<path>": "<name>"}'   run only if each object exists with that name and the
                                    call's target (the track, device, scene or clip it deletes)
                                    is one of them; delete_* calls whose target cannot be
                                    derived need --force
  --force                           skip the check
call --unsafe                       allow the few functions known to crash or block Live
common flag: --timeout SECONDS (default 10)`

// usageError marks bad command lines (exit 2).
type usageError struct{ msg string }

func (e usageError) Error() string { return e.msg }

// parseValue reads V as JSON when it parses, else as a plain string.
func parseValue(s string) any {
	var v any
	if err := json.Unmarshal([]byte(s), &v); err == nil {
		return v
	}
	return s
}

// buildRequest turns command-line words into one request for the Remote Script.
func buildRequest(argv []string) (map[string]any, error) {
	if len(argv) == 0 {
		return nil, usageError{"missing command"}
	}
	cmd, rest := argv[0], argv[1:]
	if cmd == "raw" {
		if len(rest) != 1 {
			return nil, usageError{"raw takes one JSON argument"}
		}
		var req map[string]any
		if err := json.Unmarshal([]byte(rest[0]), &req); err != nil {
			return nil, usageError{"raw: bad json: " + err.Error()}
		}
		return req, nil
	}

	flags := map[string]string{}
	var path []string
	for i := 0; i < len(rest); i++ {
		w := rest[i]
		if strings.HasPrefix(w, "--") {
			name := strings.TrimPrefix(w, "--")
			switch name {
			case "prop", "value", "fn", "args", "timeout", "expect", "key", "track", "position", "replace", "root", "limit", "depth":
			case "force", "continue", "loadable", "unsafe":
				flags[name] = "true"
				continue
			default:
				return nil, usageError{"unknown flag " + w}
			}
			if i+1 >= len(rest) {
				return nil, usageError{w + " needs a value"}
			}
			flags[name] = rest[i+1]
			i++
			continue
		}
		path = append(path, w)
	}

	req := map[string]any{"cmd": cmd}
	if t, ok := flags["timeout"]; ok {
		secs, ok := parseNumber(t, true)
		if !ok {
			return nil, usageError{"--timeout needs a positive number"}
		}
		req["timeout"] = secs
	}
	args := map[string]any{}
	needPath := func() error {
		if len(path) == 0 {
			return usageError{cmd + " needs a path"}
		}
		args["path"] = strings.Join(path, " ")
		return nil
	}
	allow := func(names ...string) error {
		ok := map[string]bool{"timeout": true, "key": true}
		for _, n := range names {
			ok[n] = true
		}
		for f := range flags {
			if !ok[f] {
				return usageError{fmt.Sprintf("%s does not take --%s", cmd, f)}
			}
		}
		return nil
	}

	switch cmd {
	case "ping", "survey", "reload":
		if len(path) > 0 {
			return nil, usageError{cmd + " takes no path"}
		}
		if err := allow(); err != nil {
			return nil, err
		}
		if cmd == "survey" {
			if _, ok := req["timeout"]; !ok {
				req["timeout"] = 30.0
			}
		}
		return req, nil
	case "get", "children":
		if err := allow("prop"); err != nil {
			return nil, err
		}
		if err := needPath(); err != nil {
			return nil, err
		}
		if p, ok := flags["prop"]; ok {
			args["prop"] = p
		}
	case "info":
		if err := allow(); err != nil {
			return nil, err
		}
		if err := needPath(); err != nil {
			return nil, err
		}
	case "browse":
		if err := allow(); err != nil {
			return nil, err
		}
		args["path"] = strings.Join(path, " ")
	case "search":
		if err := allow("root", "loadable", "limit", "depth"); err != nil {
			return nil, err
		}
		if len(path) == 0 {
			return nil, usageError{"search needs text"}
		}
		args["text"] = strings.Join(path, " ")
		if r, ok := flags["root"]; ok {
			args["roots"] = strings.Split(r, ",")
		}
		if flags["loadable"] == "true" {
			args["loadable"] = true
		}
		for _, k := range []string{"limit", "depth"} {
			if v, ok := flags[k]; ok {
				n, err := strconv.Atoi(v)
				if err != nil || n <= 0 {
					return nil, usageError{"--" + k + " needs a positive number"}
				}
				args[k] = n
			}
		}
	case "load":
		if err := allow("track", "position", "replace", "expect"); err != nil {
			return nil, err
		}
		if len(path) == 0 {
			return nil, usageError{`load needs an item: "id N" or "root/Folder/Name"`}
		}
		item := strings.Join(path, " ")
		if len(path) == 2 && path[0] == "id" {
			n, err := strconv.Atoi(path[1])
			if err != nil {
				return nil, usageError{"load: bad id"}
			}
			args["item"] = map[string]any{"id": n}
		} else {
			args["item"] = item
		}
		if t, ok := flags["track"]; ok {
			args["track"] = t
		}
		if r, ok := flags["replace"]; ok {
			args["replace"] = r
		}
		if p, ok := flags["position"]; ok {
			n, err := strconv.Atoi(p)
			if err != nil || n < 0 {
				return nil, usageError{"--position needs a device index"}
			}
			args["position"] = n
		}
		if _, ok := req["timeout"]; !ok {
			req["timeout"] = 60.0 // Max for Live devices block Live while Max starts
		}
	case "batch":
		if err := allow("continue"); err != nil {
			return nil, err
		}
		if len(path) != 1 {
			return nil, usageError{"batch takes one JSON list of steps (or - for stdin)"}
		}
		var steps []any
		if err := json.Unmarshal([]byte(path[0]), &steps); err != nil || len(steps) == 0 {
			return nil, usageError{"batch: steps must be a non-empty JSON list"}
		}
		args["steps"] = steps
		if flags["continue"] == "true" {
			args["continue"] = true
		}
	case "set":
		if err := allow("prop", "value", "expect"); err != nil {
			return nil, err
		}
		if err := needPath(); err != nil {
			return nil, err
		}
		p, okP := flags["prop"]
		v, okV := flags["value"]
		if !okP || !okV {
			return nil, usageError{"set needs --prop and --value"}
		}
		args["prop"] = p
		args["value"] = parseValue(v)
	case "call":
		if err := allow("fn", "args", "expect", "force", "unsafe"); err != nil {
			return nil, err
		}
		if err := needPath(); err != nil {
			return nil, err
		}
		fn, ok := flags["fn"]
		if !ok {
			return nil, usageError{"call needs --fn"}
		}
		args["fn"] = fn
		if a, ok := flags["args"]; ok {
			var list []any
			if err := json.Unmarshal([]byte(a), &list); err != nil {
				return nil, usageError{"--args must be a JSON list: " + err.Error()}
			}
			args["args"] = list
		}
	default:
		return nil, usageError{"unknown command " + cmd}
	}
	if e, ok := flags["expect"]; ok {
		var m map[string]any
		if err := json.Unmarshal([]byte(e), &m); err != nil || len(m) == 0 {
			return nil, usageError{`--expect must be a JSON map {"<path>": "<name>"}`}
		}
		args["expect"] = m
	}
	if flags["force"] == "true" {
		args["force"] = true
	}
	if flags["unsafe"] == "true" {
		req["unsafe"] = true
	}
	if isWrite(cmd) {
		if k, ok := flags["key"]; ok {
			req["key"] = k
		} else {
			req["key"] = newKey()
		}
	}
	req["args"] = args
	return req, nil
}

func isWrite(cmd string) bool {
	return cmd == "set" || cmd == "call" || cmd == "batch" || cmd == "load"
}

func newKey() string {
	b := make([]byte, 8)
	rand.Read(b)
	return hex.EncodeToString(b)
}
