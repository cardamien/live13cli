package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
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
	dir, err := os.MkdirTemp("", "l13")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "s")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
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
				conn.Write([]byte(reply(req) + "\n"))
			}()
		}
	}()
	return sock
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
	sock := filepath.Join(dir, "s")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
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
	if strings.TrimSpace(out.String()) != "live13cli 0.6.0" {
		t.Errorf("version: %q", out.String())
	}
}
