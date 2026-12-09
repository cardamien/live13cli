package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// scriptedLive answers every request through reply(req) and records them all.
// One connection, one request, like the real script.
type scriptedLive struct {
	mu   sync.Mutex
	reqs []map[string]any
}

func (s *scriptedLive) start(t *testing.T, reply func(req map[string]any) string) string {
	t.Helper()
	sock, ln := listenUnix(t)
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				line, _ := bufio.NewReader(conn).ReadBytes('\n')
				if len(line) == 0 {
					return
				}
				var req map[string]any
				json.Unmarshal(line, &req)
				s.mu.Lock()
				s.reqs = append(s.reqs, req)
				s.mu.Unlock()
				conn.Write([]byte(batchReply(req, reply) + "\n"))
			}()
		}
	}()
	return sock
}

// batchReply answers a batch as the script does, one reply(step) per step (with
// continue semantics); any other request goes to reply unchanged.
func batchReply(req map[string]any, reply func(map[string]any) string) string {
	if req["cmd"] != "batch" {
		return reply(req)
	}
	a, _ := req["args"].(map[string]any)
	steps, _ := a["steps"].([]any)
	var results []any
	done := 0
	for _, st := range steps {
		step, _ := st.(map[string]any)
		var r map[string]any
		json.Unmarshal([]byte(reply(step)), &r)
		if r["ok"] == true {
			done++
			results = append(results, map[string]any{"ok": true, "result": r["result"]})
		} else {
			results = append(results, map[string]any{"ok": false, "error": r["error"], "message": r["message"]})
		}
	}
	out, _ := json.Marshal(map[string]any{"ok": true, "result": map[string]any{"steps": results, "done": done, "total": len(steps)}})
	return string(out)
}

func (s *scriptedLive) calls(fn string) []map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []map[string]any
	for _, r := range s.reqs {
		a, _ := r["args"].(map[string]any)
		if r["cmd"] == "call" && a["fn"] == fn {
			out = append(out, a)
		}
	}
	return out
}

// checkDeviceWorld is a Live with one track (id 3) and, once created, the test track (id 7) with device 9.
func checkDeviceWorld(s *scriptedLive, trackGone *bool, onCall func(fn string)) func(map[string]any) string {
	const null = `{"ok":true,"result":null}`
	return func(req map[string]any) string {
		a, _ := req["args"].(map[string]any)
		switch req["cmd"] {
		case "ping":
			return `{"ok":true,"result":{"pong":true}}`
		case "load":
			return `{"ok":true,"result":{"loaded":{"id":9,"name":"Reverb","type":"AudioDevice.AudioDevice"},"item_uri":"query:x"}}`
		case "get":
			switch {
			case a["prop"] == "value" && a["path"] == "live_set master_track mixer_device volume":
				return `{"ok":true,"result":0.85}`
			case a["path"] == "live_set" && a["prop"] == "tracks":
				if *trackGone {
					return `{"ok":true,"result":[{"id":3}]}`
				}
				return `{"ok":true,"result":[{"id":3},{"id":7}]}`
			case a["path"] == "id 7" && a["prop"] == "name":
				return `{"ok":true,"result":"check-device"}`
			case a["path"] == "id 9" && a["prop"] == "name":
				return `{"ok":true,"result":"Reverb"}`
			case a["path"] == "id 7" && a["prop"] == "devices":
				return `{"ok":true,"result":[{"id":9}]}`
			case a["prop"] == "parameters":
				return `{"ok":true,"result":[]}`
			}
			return null
		case "call":
			fn, _ := a["fn"].(string)
			if onCall != nil {
				onCall(fn)
			}
			if fn == "create_audio_track" {
				return `{"ok":true,"result":{"id":7}}`
			}
		}
		return null
	}
}

func runCheck(t *testing.T, sock string) (int, string, string) {
	t.Helper()
	logf := filepath.Join(t.TempDir(), "Log.txt")
	os.WriteFile(logf, nil, 0o600)
	t.Setenv("LIVE13CLI_LOG", logf)
	t.Setenv("LIVE13CLI_SOCK", sock)
	var out, errb bytes.Buffer
	code := run([]string{"check-device", "audio_effects/Reverb", "--kind", "audio", "--play", "0", "--settle", "0"}, &out, &errb)
	return code, out.String(), errb.String()
}

// Finding 10: every delete carries expect for its own target, never force, never a negative index.
func TestCheckDeviceDeletesWithExpect(t *testing.T) {
	var s scriptedLive
	gone := false
	sock := s.start(t, checkDeviceWorld(&s, &gone, nil))
	code, out, errb := runCheck(t, sock)
	if code != exitOK {
		t.Fatalf("exit %d\n%s\n%s", code, out, errb)
	}
	dels := append(s.calls("delete_device"), s.calls("delete_track")...)
	if len(dels) != 2 {
		t.Fatalf("want a delete_device and a delete_track, got %v", dels)
	}
	want := map[string]string{"delete_device": "id 9", "delete_track": "id 7"}
	for _, d := range dels {
		fn := d["fn"].(string)
		if _, ok := d["force"]; ok {
			t.Errorf("%s sent force: %v", fn, d)
		}
		idx := d["args"].([]any)[0].(float64)
		if idx < 0 {
			t.Errorf("%s sent a negative index: %v", fn, d)
		}
		ex, _ := d["expect"].(map[string]any)
		if len(ex) != 1 || ex[want[fn]] == nil || ex[want[fn]] == "" {
			t.Errorf("%s: expect %v, want a name for %q", fn, ex, want[fn])
		}
	}
	for _, r := range s.reqs {
		if a, _ := r["args"].(map[string]any); a != nil {
			if _, ok := a["force"]; ok {
				t.Errorf("a request carried force: %v", r)
			}
		}
	}
}

func TestCheckDeviceReportsALeftoverTrack(t *testing.T) {
	var s scriptedLive
	gone := true // the track list never shows track 7: its index is unknown
	sock := s.start(t, checkDeviceWorld(&s, &gone, nil))
	code, out, errb := runCheck(t, sock)
	if code != exitLive {
		t.Errorf("exit %d, want %d", code, exitLive)
	}
	if n := len(s.calls("delete_track")); n != 0 {
		t.Errorf("sent %d delete_track calls for a track with no index", n)
	}
	if !strings.Contains(out, "still in the set") {
		t.Errorf("report does not name the leftover track:\n%s\n%s", out, errb)
	}
}

// Ctrl-C: the main volume comes back and the test track is removed.
func TestCheckDeviceInterrupt(t *testing.T) {
	var s scriptedLive
	gone := false
	var mu sync.Mutex
	exits := []int{}
	old := exitFn
	exitFn = func(c int) { mu.Lock(); exits = append(exits, c); mu.Unlock() }
	t.Cleanup(func() { exitFn = old })
	sent := false
	sock := s.start(t, checkDeviceWorld(&s, &gone, func(fn string) {
		mu.Lock()
		first := fn == "start_playing" && !sent
		if first {
			sent = true
		}
		mu.Unlock()
		if first {
			syscall.Kill(os.Getpid(), syscall.SIGINT)
			time.Sleep(300 * time.Millisecond) // let the interrupt cleanup run first
		}
	}))
	runCheck(t, sock)
	mu.Lock()
	defer mu.Unlock()
	if len(exits) == 0 || exits[0] != 130 {
		t.Errorf("exit codes after Ctrl-C: %v, want 130 first", exits)
	}
	if len(s.calls("stop_playing")) == 0 {
		t.Error("playback was not stopped")
	}
	restored := false
	s.mu.Lock()
	for _, r := range s.reqs {
		a, _ := r["args"].(map[string]any)
		if r["cmd"] == "set" && a["prop"] == "value" && a["value"] == 0.85 {
			restored = true
		}
	}
	s.mu.Unlock()
	if !restored {
		t.Error("the main volume was not restored to 0.85")
	}
	if len(s.calls("delete_track")) == 0 {
		t.Error("the test track was not removed")
	}
}

// Finding 8, Go side.
func TestCheckSockOwner(t *testing.T) {
	dir, err := os.MkdirTemp("", "l13")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	if err := checkSockOwner(filepath.Join(dir, "missing")); err == nil || !strings.Contains(err.Error(), "no Live13CLI socket") {
		t.Errorf("missing path: %v", err)
	}
	file := filepath.Join(dir, "plain")
	os.WriteFile(file, []byte("x"), 0o600)
	if err := checkSockOwner(file); err == nil || !strings.Contains(err.Error(), "not a socket") {
		t.Errorf("regular file: %v", err)
	}
	link := filepath.Join(dir, "link")
	sock, _ := listenUnix(t)
	os.Symlink(sock, link)
	if err := checkSockOwner(link); err == nil {
		t.Errorf("a symlink to a socket was accepted")
	}
	if err := checkSockOwner(sock); err != nil {
		t.Errorf("own socket refused: %v", err)
	}
	t.Setenv("LIVE13CLI_SOCK", file)
	oldWait := readyWait
	readyWait = 300 * time.Millisecond // ping is read-only: it retries until this runs out
	defer func() { readyWait = oldWait }()
	var out, errb bytes.Buffer
	if code := run([]string{"ping"}, &out, &errb); code != exitTransport || !strings.Contains(errb.String(), "not a socket") {
		t.Errorf("ping on a regular file: exit %d, stderr %q", code, errb.String())
	}
}

func TestUnsafeFlag(t *testing.T) {
	r, err := buildRequest([]string{"call", "live_set", "--fn", "show_on_the_fly_message", "--args", `["x"]`, "--unsafe"})
	if err != nil || r["unsafe"] != true {
		t.Fatalf("--unsafe not sent: %v %v", r, err)
	}
	r, _ = buildRequest([]string{"call", "live_set", "--fn", "start_playing"})
	if _, ok := r["unsafe"]; ok {
		t.Errorf("unsafe sent without the flag: %v", r)
	}
	if _, err := buildRequest([]string{"get", "live_set", "--unsafe"}); err == nil {
		t.Errorf("--unsafe accepted on get")
	}
}

func TestVersion(t *testing.T) {
	var out, errb bytes.Buffer
	run([]string{"version"}, &out, &errb)
	if strings.TrimSpace(out.String()) != "live13cli 0.7.0" {
		t.Errorf("version: %q", out.String())
	}
}

func TestCheckDeviceMidiParametersAndMaxBanks(t *testing.T) {
	amxdDir := t.TempDir()
	amxdPath := filepath.Join(amxdDir, "Echo.amxd")
	amxdBody := "ampf\x04\x00\x00\x00aaaameta\x04\x00\x00\x00\x07\x00\x00\x00ptch\x00\x00\x00\x00" +
		`{"patcher":{"parameters":{"parameterbanks":{"0":{"index":0,"name":"Main","parameters":["gain","-","-","-","-","-","-","-"]}}}}}`
	os.WriteFile(amxdPath, []byte(amxdBody), 0o600)
	uri := "userfolder:" + amxdDir + "#Echo.amxd"

	var s scriptedLive
	const null = `{"ok":true,"result":null}`
	loadAttempts := 0
	sock := s.start(t, func(req map[string]any) string {
		a, _ := req["args"].(map[string]any)
		switch req["cmd"] {
		case "ping":
			return `{"ok":true,"result":{"pong":true}}`
		case "load":
			loadAttempts++
			if loadAttempts == 1 {
				// First attempt (audio track for auto on user Place) fails -> fallback to midi.
				return `{"ok":true,"result":{"loaded":null,"note":"midi device only"}}`
			}
			return `{"ok":true,"result":{"loaded":{"id":20,"name":"Echo","type":"MaxDevice.MaxDevice"},"item_uri":"` + uri + `"}}`
		case "get":
			switch {
			case a["path"] == "live_set master_track mixer_device volume" && a["prop"] == "value":
				return `{"ok":true,"result":0.75}`
			case a["path"] == "live_set" && a["prop"] == "tracks":
				return `{"ok":true,"result":[{"id":10},{"id":11}]}`
			case (a["path"] == "id 10" || a["path"] == "id 11") && a["prop"] == "name":
				return `{"ok":true,"result":"check-device"}`
			case a["path"] == "id 11" && a["prop"] == "devices":
				return `{"ok":true,"result":[{"id":20}]}`
			case a["path"] == "id 20" && a["prop"] == "name":
				return `{"ok":true,"result":"Echo"}`
			case a["path"] == "id 20" && a["prop"] == "parameters":
				return `{"ok":true,"result":[{"id":30},{"id":31}]}`
			case a["path"] == "id 30" && a["prop"] == "is_enabled":
				return `{"ok":true,"result":true}`
			case a["path"] == "id 30" && a["prop"] == "value":
				return `{"ok":true,"result":0.5}`
			case a["path"] == "id 30" && a["prop"] == "min":
				return `{"ok":true,"result":0.0}`
			case a["path"] == "id 30" && a["prop"] == "max":
				return `{"ok":true,"result":1.0}`
			case a["path"] == "id 31" && a["prop"] == "is_enabled":
				return `{"ok":true,"result":false}`
			}
			return null
		case "call":
			switch a["fn"] {
			case "create_audio_track":
				return `{"ok":true,"result":{"id":10}}`
			case "create_midi_track":
				return `{"ok":true,"result":{"id":11}}`
			case "get_bank_count":
				return `{"ok":true,"result":1}`
			case "get_bank_name":
				return `{"ok":true,"result":"Main"}`
			}
		}
		return null
	})

	logf := filepath.Join(t.TempDir(), "Log.txt")
	os.WriteFile(logf, nil, 0o600)
	t.Setenv("LIVE13CLI_LOG", logf)
	t.Setenv("LIVE13CLI_SOCK", sock)
	var out, errb bytes.Buffer
	code := run([]string{"check-device", "My Devices/Echo.amxd", "--play", "0", "--settle", "0"}, &out, &errb)
	if code != exitOK {
		t.Fatalf("exit %d\nout=%s\nerr=%s", code, out.String(), errb.String())
	}
	var rep checkReport
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
		t.Fatalf("bad report JSON: %v\n%s", err, out.String())
	}
	if !rep.Pass || rep.Track != "midi" || rep.Parameters != 2 {
		t.Fatalf("unexpected report: %+v", rep)
	}
	if len(s.calls("create_clip")) != 1 || len(s.calls("add_new_notes")) != 1 || len(s.calls("fire")) != 1 {
		t.Errorf("expected MIDI clip creation/notes/fire calls, got create_clip=%d add_new_notes=%d fire=%d",
			len(s.calls("create_clip")), len(s.calls("add_new_notes")), len(s.calls("fire")))
	}
	var sweptVals []any
	s.mu.Lock()
	for _, r := range s.reqs {
		a, _ := r["args"].(map[string]any)
		if r["cmd"] == "set" && a["path"] == "id 30" && a["prop"] == "value" {
			sweptVals = append(sweptVals, a["value"])
		}
	}
	s.mu.Unlock()
	if len(sweptVals) != 3 || sweptVals[0] != 0.0 || sweptVals[1] != 1.0 || sweptVals[2] != 0.5 {
		t.Errorf("param 30 sweep values = %v, want [0 1 0.5]", sweptVals)
	}
}

// runCheckWith runs check-device with the log at logPath and extra flags.
func runCheckWith(t *testing.T, sock, logPath string, extra ...string) (int, string, string) {
	t.Helper()
	t.Setenv("LIVE13CLI_LOG", logPath)
	t.Setenv("LIVE13CLI_SOCK", sock)
	var out, errb bytes.Buffer
	argv := append([]string{"check-device", "audio_effects/Reverb", "--play", "0", "--settle", "0"}, extra...)
	code := run(argv, &out, &errb)
	return code, out.String(), errb.String()
}

func (s *scriptedLive) sets(path string) []any {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []any
	for _, r := range s.reqs {
		if a, _ := r["args"].(map[string]any); r["cmd"] == "set" && a["path"] == path {
			out = append(out, a["value"])
		}
	}
	return out
}

// Phase 2D, B11: an unreadable main volume is neither zeroed nor "restored" to null.
func TestCheckDeviceLeavesAnUnreadableVolumeAlone(t *testing.T) {
	var s scriptedLive
	gone := false
	world := checkDeviceWorld(&s, &gone, nil)
	sock := s.start(t, func(req map[string]any) string {
		if a, _ := req["args"].(map[string]any); req["cmd"] == "get" && a["path"] == "live_set master_track mixer_device volume" {
			return `{"ok":false,"error":"bad-path","message":"no master"}`
		}
		return world(req)
	})
	logf := filepath.Join(t.TempDir(), "Log.txt")
	os.WriteFile(logf, nil, 0o600)
	code, out, errb := runCheckWith(t, sock, logf, "--kind", "audio")
	if code != exitOK {
		t.Fatalf("exit %d\n%s\n%s", code, out, errb)
	}
	if v := s.sets("live_set master_track mixer_device volume"); len(v) != 0 {
		t.Errorf("volume writes %v, want none", v)
	}
	if !strings.Contains(errb, "cannot read the main volume") {
		t.Errorf("stderr does not say why: %q", errb)
	}
}

// Phase 2D, B11: a log that cannot be read fails the steps instead of passing them.
func TestCheckDeviceUnreadableLogFails(t *testing.T) {
	var s scriptedLive
	gone := false
	sock := s.start(t, checkDeviceWorld(&s, &gone, nil))
	code, out, _ := runCheckWith(t, sock, t.TempDir(), "--kind", "audio") // a folder: Open works, reading fails
	if code != exitLive || !strings.Contains(out, "cannot read Live's log") {
		t.Errorf("exit %d, report:\n%s", code, out)
	}
}

// Phase 2D, B11: Ctrl-C while a track is being created: the cleanup waits for the step,
// removes that track, runs nothing new afterwards and leaves no goroutine behind.
func TestCheckDeviceInterruptDuringTrackCreation(t *testing.T) {
	var s scriptedLive
	gone := false
	var mu sync.Mutex
	exits := []int{}
	old := exitFn
	exitFn = func(c int) { mu.Lock(); exits = append(exits, c); mu.Unlock() }
	t.Cleanup(func() { exitFn = old })
	sock := s.start(t, checkDeviceWorld(&s, &gone, func(fn string) {
		if fn == "create_audio_track" {
			syscall.Kill(os.Getpid(), syscall.SIGINT)
			time.Sleep(200 * time.Millisecond) // the reply comes after the interrupt
		}
	}))
	logf := filepath.Join(t.TempDir(), "Log.txt")
	os.WriteFile(logf, nil, 0o600)
	time.Sleep(50 * time.Millisecond)
	base := runtime.NumGoroutine()
	runCheckWith(t, sock, logf, "--kind", "audio")
	mu.Lock()
	if len(exits) != 1 || exits[0] != 130 {
		t.Errorf("exit calls %v, want [130]", exits)
	}
	mu.Unlock()
	s.mu.Lock()
	for _, r := range s.reqs {
		if r["cmd"] == "load" {
			t.Errorf("a load was sent after Ctrl-C")
		}
	}
	s.mu.Unlock()
	if d := s.calls("delete_track"); len(d) != 1 {
		t.Errorf("delete_track calls %v, want one for the new track", d)
	}
	if v := s.sets("live_set master_track mixer_device volume"); len(v) != 2 || v[1] != 0.85 {
		t.Errorf("volume writes %v, want [0 0.85]", v)
	}
	n := runtime.NumGoroutine()
	for i := 0; i < 100 && n > base; i++ {
		time.Sleep(10 * time.Millisecond)
		n = runtime.NumGoroutine()
	}
	if n > base {
		t.Errorf("goroutines: %d after, %d before", n, base)
	}
}

// Phase 2D, S10: failed add_new_notes or fire fails the play step.
func TestCheckDevicePlayReportsClipErrors(t *testing.T) {
	for _, bad := range []string{"add_new_notes", "fire"} {
		var s scriptedLive
		gone := false
		world := checkDeviceWorld(&s, &gone, nil)
		sock := s.start(t, func(req map[string]any) string {
			a, _ := req["args"].(map[string]any)
			if req["cmd"] == "call" && a["fn"] == "create_midi_track" {
				return `{"ok":true,"result":{"id":7}}`
			}
			if req["cmd"] == "call" && a["fn"] == bad {
				return `{"ok":false,"error":"live-refused","message":"no"}`
			}
			return world(req)
		})
		logf := filepath.Join(t.TempDir(), "Log.txt")
		os.WriteFile(logf, nil, 0o600)
		code, out, _ := runCheckWith(t, sock, logf, "--kind", "midi")
		var rep checkReport
		json.Unmarshal([]byte(out), &rep)
		var play *checkStep
		for i := range rep.Steps {
			if rep.Steps[i].Name == "play" {
				play = &rep.Steps[i]
			}
		}
		if code != exitLive || play == nil || play.Ok || !strings.Contains(play.Note, bad) || strings.Contains(play.Note, "6 notes playing") {
			t.Errorf("%s refused: exit %d play %+v", bad, code, play)
		}
	}
}

// Phase 2D, S10: a 0x7b byte in a header before the ptch chunk is not the patcher JSON.
func TestSavedBanksSkipsABraceInTheHeader(t *testing.T) {
	f := filepath.Join(t.TempDir(), "Echo.amxd")
	body := "ampf\x04\x00\x00\x00aaaameta\x04\x00\x00\x00{\x00\x00\x00ptch\x60\x00\x00\x00" +
		`{"patcher":{"parameters":{"parameterbanks":{"0":{"index":0,"name":"Main","parameters":["gain","-","-","-","-","-","-","-"]}}}}}`
	os.WriteFile(f, []byte(body), 0o600)
	got, err := savedBanks(f)
	if err != nil || len(got) != 1 || got[0] != "Main" {
		t.Errorf("savedBanks = %v, %v", got, err)
	}
}

// Phase 3C, S9: parameter metadata is read in batches of at most 1000 steps; writes
// stay one request each, in min, max, back order.
func TestCheckDeviceBatchesParameterReads(t *testing.T) {
	const params = 300
	var s scriptedLive
	gone := false
	world := checkDeviceWorld(&s, &gone, nil)
	sock := s.start(t, func(req map[string]any) string {
		a, _ := req["args"].(map[string]any)
		if req["cmd"] == "get" && a["prop"] == "parameters" && a["path"] == "id 9" {
			var ps []string
			for i := 0; i < params; i++ {
				ps = append(ps, fmt.Sprintf(`{"id":%d}`, 1000+i))
			}
			return `{"ok":true,"result":[` + strings.Join(ps, ",") + `]}`
		}
		if p, _ := a["path"].(string); req["cmd"] == "get" && strings.HasPrefix(p, "id 1") && len(p) == 7 {
			var id int
			fmt.Sscanf(p, "id %d", &id)
			switch a["prop"] {
			case "is_enabled":
				return fmt.Sprintf(`{"ok":true,"result":%v}`, id%2 == 0)
			case "value":
				return `{"ok":true,"result":0.5}`
			case "min":
				return `{"ok":true,"result":0.0}`
			case "max":
				return `{"ok":true,"result":1.0}`
			}
		}
		return world(req)
	})
	logf := filepath.Join(t.TempDir(), "Log.txt")
	os.WriteFile(logf, nil, 0o600)
	code, out, errb := runCheckWith(t, sock, logf, "--kind", "audio")
	if code != exitOK {
		t.Fatalf("exit %d\n%s\n%s", code, out, errb)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	batches, paramGets, sets := 0, 0, map[string][]any{}
	for _, r := range s.reqs {
		a, _ := r["args"].(map[string]any)
		p, _ := a["path"].(string)
		switch r["cmd"] {
		case "batch":
			batches++
			if steps, _ := a["steps"].([]any); len(steps) > 1000 {
				t.Errorf("a batch of %d steps", len(steps))
			}
		case "get":
			if strings.HasPrefix(p, "id 1") && len(p) == 7 {
				paramGets++
			}
		case "set":
			if strings.HasPrefix(p, "id 1") && len(p) == 7 {
				sets[p] = append(sets[p], a["value"])
			}
		}
	}
	if batches != 2 || paramGets != 0 {
		t.Errorf("batches %d, single parameter reads %d; want 2 and 0", batches, paramGets)
	}
	if len(sets) != params/2 || !reflect.DeepEqual(sets["id 1000"], []any{0.0, 1.0, 0.5}) || sets["id 1001"] != nil {
		t.Errorf("sweep writes: %d parameters, id 1000 %v, id 1001 %v", len(sets), sets["id 1000"], sets["id 1001"])
	}
	if !strings.Contains(out, fmt.Sprintf("%d of %d parameters swept", params/2, params)) {
		t.Errorf("report:\n%s", out)
	}
}
