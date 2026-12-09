package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// exitFn ends the process after an interrupt (a variable so tests can intercept it).
var exitFn = os.Exit

// check-device ITEM [--kind audio|midi] [--play S] [--settle S] [--keep]
//
// Loads a device on a fresh track and takes it through load, select, play (with a
// clip of notes on MIDI tracks), a parameter sweep, stop and delete. After each
// step it waits for the log to settle and keeps the new error, warning, Max and
// MxDCore lines of Live's Log.txt. PASS means none in any step. The main volume
// is 0 for the run and restored after. Push views and Max's editor cannot be
// driven from the API; the report lists them as not covered.

type checkStep struct {
	Name     string   `json:"step"`
	Ok       bool     `json:"ok"`
	Note     string   `json:"note,omitempty"`
	Problems []string `json:"log,omitempty"`
}

type checkReport struct {
	Item       string      `json:"item"`
	Device     any         `json:"device,omitempty"`
	Track      string      `json:"track_kind"`
	Pass       bool        `json:"pass"`
	Steps      []checkStep `json:"steps"`
	Parameters int         `json:"parameters"`
	Banks      any         `json:"push_banks,omitempty"`
	NotCovered []string    `json:"not_covered"`
	Log        string      `json:"log_file"`
}

type liveClient struct{ sock string }

func (c liveClient) do(req map[string]any) (any, error) {
	out, err := sendRetrying(c.sock, req, io.Discard)
	if err != nil {
		return nil, err
	}
	if ok, _ := out["ok"].(bool); !ok {
		return nil, fmt.Errorf("%v: %v", out["error"], out["message"])
	}
	return out["result"], nil
}

func (c liveClient) get(path, prop string) (any, error) {
	a := map[string]any{"path": path}
	if prop != "" {
		a["prop"] = prop
	}
	return c.do(map[string]any{"cmd": "get", "args": a})
}

func (c liveClient) set(path, prop string, v any) error {
	_, err := c.do(map[string]any{"cmd": "set", "key": newKey(), "args": map[string]any{"path": path, "prop": prop, "value": v}})
	return err
}

func (c liveClient) call(path, fn string, args ...any) (any, error) {
	return c.callWith(path, fn, nil, args...)
}

// callWith adds extra request args (such as "expect") to a call.
func (c liveClient) callWith(path, fn string, extra map[string]any, args ...any) (any, error) {
	a := map[string]any{"path": path, "fn": fn}
	for k, v := range extra {
		a[k] = v
	}
	if len(args) > 0 {
		a["args"] = args
	}
	return c.do(map[string]any{"cmd": "call", "key": newKey(), "args": a})
}

// deleteChecked deletes the object `target` (a Live id) through owner.fn(idx). The script
// deletes only if the expect map names that exact object with its current name, so a
// wrong index deletes nothing. A negative index is never sent.
func (c liveClient) deleteChecked(owner, fn string, idx, target int) error {
	if idx < 0 {
		return fmt.Errorf("id %d is not in %s; nothing deleted", target, owner)
	}
	path := fmt.Sprintf("id %d", target)
	name, err := c.get(path, "name")
	nm, _ := name.(string)
	if err != nil || nm == "" {
		return fmt.Errorf("cannot read the name of %s to confirm the delete: %v", path, err)
	}
	_, err = c.callWith(owner, fn, map[string]any{"expect": map[string]any{path: nm}}, idx)
	return err
}

func idOf(v any) int {
	if m, ok := v.(map[string]any); ok {
		if f, ok := m["id"].(float64); ok {
			return int(f)
		}
	}
	return -1
}

func runCheckDevice(argv []string, stdout, stderr io.Writer) int {
	item := ""
	kind := "auto"
	play := 4.0
	settle := 1.5
	keep := false
	for i := 1; i < len(argv); i++ {
		a := argv[i]
		next := func() (string, bool) {
			if i+1 < len(argv) {
				i++
				return argv[i], true
			}
			return "", false
		}
		switch a {
		case "--kind":
			v, ok := next()
			if !ok || (v != "audio" && v != "midi" && v != "auto") {
				fmt.Fprintln(stderr, "--kind is audio, midi or auto")
				return exitUsage
			}
			kind = v
		case "--play", "--settle":
			v, ok := next()
			f, valid := parseNumber(v, false)
			if !ok || !valid {
				fmt.Fprintln(stderr, a+" needs seconds")
				return exitUsage
			}
			if a == "--play" {
				play = f
			} else {
				settle = f
			}
		case "--keep":
			keep = true
		default:
			if strings.HasPrefix(a, "--") {
				fmt.Fprintln(stderr, "check-device: unknown flag "+a)
				return exitUsage
			}
			if item != "" {
				item += " "
			}
			item += a
		}
	}
	if item == "" {
		fmt.Fprintln(stderr, `usage: live13cli check-device ITEM [--kind audio|midi] [--play S] [--settle S] [--keep]`)
		return exitUsage
	}
	logPath, err := liveLogPath()
	if err != nil {
		fmt.Fprintln(stderr, err)
		return exitTransport
	}
	lc := liveClient{sockPath()}
	if _, err := lc.do(map[string]any{"cmd": "ping"}); err != nil {
		fmt.Fprintln(stderr, err)
		return exitTransport
	}
	rep := checkReport{Item: item, Log: logPath, NotCovered: []string{
		"Push views (device view and the takeover view): drive them on the Push or the virtual Push",
		"opening and closing the device in Max's editor",
		"Info View text of each control (annotations are not in the Live API)",
	}}
	// Ctrl-C closes interrupted; the main goroutine notices it between steps and runs
	// the cleanup itself, so the cleanup never races a step that is creating a track.
	interrupted := make(chan struct{})
	isInterrupted := func() bool {
		select {
		case <-interrupted:
			return true
		default:
			return false
		}
	}
	// sleep waits d, cut short by Ctrl-C.
	sleep := func(d time.Duration) {
		select {
		case <-interrupted:
		case <-time.After(d):
		}
	}
	// An unreadable log fails the step: no log lines must never read as PASS.
	mark := func() (int, error) { return scanLines(logPath, 0, nil) }
	collect := func(from int) ([]string, error) {
		sleep(time.Duration(settle * float64(time.Second)))
		ls, err := linesSince(logPath, from)
		return problems(ls), err
	}
	step := func(name string, run func() (string, error)) bool {
		if isInterrupted() {
			return false
		}
		m, merr := mark()
		note, err := run()
		s := checkStep{Name: name, Ok: err == nil, Note: note}
		if err != nil {
			s.Note = strings.TrimSpace(note + " " + err.Error())
		}
		ps, cerr := collect(m)
		s.Problems = ps
		if len(s.Problems) > 0 {
			s.Ok = false
		}
		if lerr := errors.Join(merr, cerr); lerr != nil {
			s.Ok = false
			s.Note = strings.TrimSpace(s.Note + " (cannot read Live's log: " + lerr.Error() + ")")
		}
		rep.Steps = append(rep.Steps, s)
		return err == nil
	}

	// main volume to 0 for the run, only when its value could be read for the restore
	vol, volErr := lc.get("live_set master_track mixer_device volume", "value")
	if volErr == nil {
		lc.set("live_set master_track mixer_device volume", "value", 0.0)
	} else {
		fmt.Fprintf(stderr, "check-device: cannot read the main volume, so it is left as it is: %v\n", volErr)
	}

	// cleanup runs once, at the end or on Ctrl-C: stop, restore the volume, remove the
	// test track unless --keep. testTrack is the id of a track this run made and has not deleted.
	var mu sync.Mutex
	testTrack := 0
	setTrack := func(id int) { mu.Lock(); testTrack = id; mu.Unlock() }
	var once sync.Once
	cleanup := func() {
		once.Do(func() {
			lc.call("live_set", "stop_playing")
			if volErr == nil {
				lc.set("live_set master_track mixer_device volume", "value", vol)
			}
			mu.Lock()
			id := testTrack
			mu.Unlock()
			if id != 0 && !keep {
				if err := lc.deleteChecked("live_set", "delete_track", trackIndex(lc, id), id); err != nil {
					fmt.Fprintf(stderr, "check-device: test track (id %d) is still in the set: %v\n", id, err)
				}
			}
		})
	}
	defer cleanup()
	sig := make(chan os.Signal, 2)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	done := make(chan struct{})
	defer func() { signal.Stop(sig); close(done) }()
	go func() {
		select {
		case <-sig:
		case <-done:
			return
		}
		fmt.Fprintln(stderr, "check-device: interrupted; restoring the main volume and removing the test track (Ctrl-C again to quit now)")
		close(interrupted)
		select {
		case <-sig:
			exitFn(130)
		case <-done:
		}
	}()
	abort := func() int {
		cleanup()
		exitFn(130)
		return 130
	}

	kinds := []string{kind}
	if kind == "auto" {
		low := strings.ToLower(item)
		if strings.HasPrefix(low, "instruments/") || strings.HasPrefix(low, "midi_effects/") ||
			strings.HasPrefix(low, "drums/") || strings.HasPrefix(low, "sounds/") {
			kinds = []string{"midi", "audio"}
		} else {
			kinds = []string{"audio", "midi"}
		}
	}

	var trackID, devID int
	var dev map[string]any
	itemURI := ""
	for _, k := range kinds {
		if isInterrupted() {
			return abort()
		}
		fn := "create_audio_track"
		if k == "midi" {
			fn = "create_midi_track"
		}
		t, err := lc.call("live_set", fn, -1)
		if err != nil {
			fmt.Fprintln(stderr, "cannot create a track:", err)
			return exitLive
		}
		trackID = idOf(t)
		setTrack(trackID)
		lc.set(fmt.Sprintf("id %d", trackID), "name", "check-device")
		var loaded map[string]any
		ok := step("load ("+k+" track)", func() (string, error) {
			r, err := lc.do(map[string]any{"cmd": "load", "key": newKey(), "timeout": 90.0,
				"args": map[string]any{"item": itemArg(item), "track": fmt.Sprintf("id %d", trackID)}})
			if err != nil {
				return "", err
			}
			res, _ := r.(map[string]any)
			loaded, _ = res["loaded"].(map[string]any)
			itemURI, _ = res["item_uri"].(string)
			if loaded == nil {
				return "", fmt.Errorf("no device on the track: %v", res["note"])
			}
			return fmt.Sprintf("%v (%v)", loaded["name"], loaded["type"]), nil
		})
		if ok && loaded != nil {
			rep.Track = k
			dev = loaded
			devID = idOf(loaded)
			break
		}
		// wrong track kind: drop this attempt's step unless it was the last kind
		if k != kinds[len(kinds)-1] {
			rep.Steps = rep.Steps[:len(rep.Steps)-1]
		}
		removeTestTrack(lc, trackID, &rep, setTrack)
	}
	if isInterrupted() {
		return abort()
	}
	if dev == nil {
		return finishCheck(rep, stdout)
	}
	rep.Device = dev
	devPath := fmt.Sprintf("id %d", devID)
	trackPath := fmt.Sprintf("id %d", trackID)

	step("select", func() (string, error) {
		if err := lc.set("live_set view", "selected_track", map[string]any{"id": trackID}); err != nil {
			return "", err
		}
		_, err := lc.call("live_set view", "select_device", map[string]any{"id": devID})
		return "track and device selected (what Push's device view follows)", err
	})

	if t, _ := dev["type"].(string); t == "MaxDevice.MaxDevice" && !isInterrupted() {
		banks := map[string]any{}
		if n, err := lc.call(devPath, "get_bank_count"); err == nil {
			var names []any
			if f, ok := n.(float64); ok {
				for b := 0; b < int(f); b++ {
					nm, _ := lc.call(devPath, "get_bank_name", b)
					names = append(names, nm)
				}
			}
			banks["live_count"] = n
			banks["live_names"] = names
		}
		// A Max for Live device should save its Push banks
		// inside the .amxd. Live's API reports its current banks, which a device can set at
		// run time (live.banks), so the saved ones are read from the file itself.
		s := checkStep{Name: "push banks (saved banks rule)"}
		if file := fileFromURI(itemURI); file != "" {
			saved, err := savedBanks(file)
			banks["file"] = file
			if err != nil {
				s.Note = "cannot read the saved banks: " + err.Error()
			} else {
				banks["saved_count"] = len(saved)
				banks["saved_names"] = saved
				s.Ok = len(saved) > 0
				s.Note = fmt.Sprintf("%d bank(s) saved in the device", len(saved))
				if len(saved) == 0 {
					s.Note = "no Push banks saved in the device (a released device should save them)"
					if c, _ := banks["live_count"].(float64); c > 0 {
						s.Note += fmt.Sprintf("; Live shows %d set at run time", int(c))
					}
				}
			}
		} else {
			c, _ := banks["live_count"].(float64)
			s.Ok = c > 0
			s.Note = fmt.Sprintf("%d bank(s) in Live; the item has no file path (%q), so saved banks were not read", int(c), itemURI)
		}
		rep.Banks = banks
		rep.Steps = append(rep.Steps, s)
	}

	step("play", func() (string, error) {
		note := "transport running"
		var clipErr error
		if rep.Track == "midi" {
			slot := trackPath + " clip_slots 0"
			if _, err := lc.call(slot, "create_clip", 4.0); err == nil {
				var specs []any
				for i, p := range []int{48, 55, 60, 64, 67, 72} {
					specs = append(specs, map[string]any{"new": "Clip.MidiNoteSpecification", "args": map[string]any{
						"pitch": p, "start_time": float64(i) * 0.5, "duration": 0.45, "velocity": 100}})
				}
				if _, err := lc.call(slot+" clip", "add_new_notes", specs); err != nil {
					clipErr = fmt.Errorf("add_new_notes: %w", err)
				} else if _, err := lc.call(slot, "fire"); err != nil {
					clipErr = fmt.Errorf("fire: %w", err)
				} else {
					note = "clip of 6 notes playing"
				}
			}
		}
		_, err := lc.call("live_set", "start_playing")
		sleep(time.Duration(play * float64(time.Second)))
		if err == nil {
			err = clipErr
		}
		return note, err
	})

	step("parameters (min, max, back, while playing)", func() (string, error) {
		ps, err := lc.get(devPath, "parameters")
		if err != nil {
			return "", err
		}
		list, _ := ps.([]any)
		rep.Parameters = len(list)
		meta, err := paramMeta(lc, list)
		if err != nil {
			return "", err
		}
		swept := 0
		// Writes stay one request each: parameter 0 is Device On, and min, max and back
		// in one tick could hide the passing values from the audio and Max threads.
		for k, p := range list {
			m := meta[k]
			if m[0] != true {
				continue
			}
			pp := fmt.Sprintf("id %d", idOf(p))
			lc.set(pp, "value", m[2])
			lc.set(pp, "value", m[3])
			lc.set(pp, "value", m[1])
			swept++
		}
		return fmt.Sprintf("%d of %d parameters swept", swept, len(list)), nil
	})

	step("stop", func() (string, error) {
		lc.call(trackPath, "stop_all_clips", false)
		_, err := lc.call("live_set", "stop_playing")
		return "", err
	})

	if isInterrupted() {
		return abort()
	}
	if !keep {
		step("delete device", func() (string, error) {
			return "", lc.deleteChecked(trackPath, "delete_device", deviceIndex(lc, trackPath, devID), devID)
		})
		removeTestTrack(lc, trackID, &rep, setTrack)
	}
	return finishCheck(rep, stdout)
}

// paramProps are read for each parameter before the sweep.
var paramProps = [4]string{"is_enabled", "value", "min", "max"}

// paramMeta reads paramProps of every parameter in batches of at most the script's
// 1000 steps, instead of one round trip per read. A read that fails gives nil, as a
// failed get did before.
func paramMeta(lc liveClient, list []any) ([][4]any, error) {
	const perBatch = 1000 / len(paramProps)
	meta := make([][4]any, len(list))
	for start := 0; start < len(list); start += perBatch {
		end := min(start+perBatch, len(list))
		var steps []any
		for _, p := range list[start:end] {
			pp := fmt.Sprintf("id %d", idOf(p))
			for _, prop := range paramProps {
				steps = append(steps, map[string]any{"cmd": "get", "args": map[string]any{"path": pp, "prop": prop}})
			}
		}
		r, err := lc.do(map[string]any{"cmd": "batch", "args": map[string]any{"steps": steps, "continue": true}})
		if err != nil {
			return nil, err
		}
		res, _ := r.(map[string]any)
		results, _ := res["steps"].([]any)
		for i, s := range results {
			k, j := start+i/len(paramProps), i%len(paramProps)
			if m, _ := s.(map[string]any); k < end && m["ok"] == true {
				meta[k][j] = m["result"]
			}
		}
	}
	return meta, nil
}

func itemArg(item string) any {
	f := strings.Fields(item)
	if len(f) == 2 && f[0] == "id" {
		if n, err := strconv.Atoi(f[1]); err == nil {
			return map[string]any{"id": n}
		}
	}
	return item
}

func trackIndex(lc liveClient, trackID int) int {
	ts, _ := lc.get("live_set", "tracks")
	list, _ := ts.([]any)
	for i, t := range list {
		if idOf(t) == trackID {
			return i
		}
	}
	return -1
}

func deviceIndex(lc liveClient, trackPath string, devID int) int {
	ds, _ := lc.get(trackPath, "devices")
	list, _ := ds.([]any)
	for i, d := range list {
		if idOf(d) == devID {
			return i
		}
	}
	return -1
}

// removeTestTrack deletes the test track after checking its name; when it cannot, the
// track stays in the set and the report says so (a failed step).
func removeTestTrack(lc liveClient, trackID int, rep *checkReport, setTrack func(int)) {
	err := lc.deleteChecked("live_set", "delete_track", trackIndex(lc, trackID), trackID)
	if err == nil {
		setTrack(0)
		return
	}
	rep.Steps = append(rep.Steps, checkStep{Name: "remove test track", Ok: false,
		Note: fmt.Sprintf("track id %d (check-device) is still in the set: %v", trackID, err)})
}

func finishCheck(rep checkReport, stdout io.Writer) int {
	rep.Pass = len(rep.Steps) > 0
	for _, s := range rep.Steps {
		if !s.Ok {
			rep.Pass = false
		}
	}
	newEncoder(stdout, true).Encode(rep)
	if rep.Pass {
		return exitOK
	}
	return exitLive
}

// fileFromURI turns a browser uri such as
// "userfolder:/Users/x/Devices#Effects:Echo:Echo.amxd" into a file path, or "".
func fileFromURI(uri string) string {
	rest, ok := strings.CutPrefix(uri, "userfolder:")
	if !ok {
		return ""
	}
	root, sub, _ := strings.Cut(rest, "#")
	parts := []string{root}
	for _, p := range strings.Split(sub, ":") {
		if p == "" {
			continue
		}
		u, err := url.PathUnescape(p)
		if err != nil {
			return ""
		}
		parts = append(parts, u)
	}
	f := filepath.Join(parts...)
	if st, err := os.Stat(f); err != nil || st.IsDir() {
		return ""
	}
	return f
}

// savedBanks reads the Push banks saved in an .amxd: patcher.parameters.parameterbanks.
// A bank whose eight slots are all "-" is Max's empty placeholder and does not count.
func savedBanks(file string) ([]string, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	// The patcher JSON follows the "ptch" chunk header (tag + 4-byte length); a '{' byte
	// in an earlier binary header must not be taken for it. Files without one: first '{'.
	i := -1
	if p := bytes.Index(b, []byte("ptch")); p >= 0 && p+8 <= len(b) {
		if j := bytes.IndexByte(b[p+8:], '{'); j >= 0 {
			i = p + 8 + j
		}
	}
	if i < 0 {
		i = bytes.IndexByte(b, '{')
	}
	if i < 0 {
		return nil, fmt.Errorf("no patcher JSON in the file")
	}
	var d struct {
		Patcher struct {
			Parameters struct {
				Banks map[string]struct {
					Index      int      `json:"index"`
					Name       string   `json:"name"`
					Parameters []string `json:"parameters"`
				} `json:"parameterbanks"`
			} `json:"parameters"`
		} `json:"patcher"`
	}
	if err := json.NewDecoder(bytes.NewReader(b[i:])).Decode(&d); err != nil {
		return nil, err
	}
	type bank struct {
		i    int
		name string
	}
	var got []bank
	for _, bk := range d.Patcher.Parameters.Banks {
		used := false
		for _, p := range bk.Parameters {
			if p != "-" && p != "" {
				used = true
			}
		}
		if used {
			got = append(got, bank{bk.Index, bk.Name})
		}
	}
	for a := 1; a < len(got); a++ {
		for c := a; c > 0 && got[c].i < got[c-1].i; c-- {
			got[c], got[c-1] = got[c-1], got[c]
		}
	}
	names := make([]string, len(got))
	for k, g := range got {
		names[k] = g.name
	}
	return names, nil
}
