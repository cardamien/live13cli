package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestBuildRequest(t *testing.T) {
	cases := []struct {
		argv []string
		want string
	}{
		{[]string{"ping"}, `{"cmd":"ping"}`},
		{[]string{"survey"}, `{"cmd":"survey","timeout":30}`},
		{[]string{"get", "live_set", "--prop", "tempo"}, `{"cmd":"get","args":{"path":"live_set","prop":"tempo"}}`},
		{[]string{"get", "live_set", "tracks", "0"}, `{"cmd":"get","args":{"path":"live_set tracks 0"}}`},
		{[]string{"get", "id", "7", "--timeout", "2"}, `{"cmd":"get","timeout":2,"args":{"path":"id 7"}}`},
		{[]string{"set", "live_set", "--prop", "tempo", "--value", "120"}, `{"cmd":"set","args":{"path":"live_set","prop":"tempo","value":120}}`},
		{[]string{"set", "live_set", "tracks", "0", "--prop", "name", "--value", "Bass"}, `{"cmd":"set","args":{"path":"live_set tracks 0","prop":"name","value":"Bass"}}`},
		{[]string{"set", "live_set", "--prop", "metronome", "--value", "true"}, `{"cmd":"set","args":{"path":"live_set","prop":"metronome","value":true}}`},
		{[]string{"call", "live_set", "--fn", "create_midi_track", "--args", "[-1]"}, `{"cmd":"call","args":{"path":"live_set","fn":"create_midi_track","args":[-1]}}`},
		{[]string{"call", "live_set", "--fn", "start_playing"}, `{"cmd":"call","args":{"path":"live_set","fn":"start_playing"}}`},
		{[]string{"children", "live_set", "--prop", "tracks"}, `{"cmd":"children","args":{"path":"live_set","prop":"tracks"}}`},
		{[]string{"info", "live_set", "tracks", "0"}, `{"cmd":"info","args":{"path":"live_set tracks 0"}}`},
		{[]string{"raw", `{"cmd":"probe"}`}, `{"cmd":"probe"}`},
		{[]string{"browse", "packs/Core Library"}, `{"cmd":"browse","args":{"path":"packs/Core Library"}}`},
		{[]string{"browse"}, `{"cmd":"browse","args":{"path":""}}`},
		{[]string{"search", "Warm", "Pad", "--root", "sounds,user_library", "--loadable", "--limit", "5"}, `{"cmd":"search","args":{"text":"Warm Pad","roots":["sounds","user_library"],"loadable":true,"limit":5}}`},
		{[]string{"load", "audio_effects/Reverb", "--track", "live_set tracks 1", "--position", "0"}, `{"cmd":"load","timeout":60,"args":{"item":"audio_effects/Reverb","track":"live_set tracks 1","position":0}}`},
		{[]string{"load", "id", "159", "--replace", "live_set tracks 1 devices 2"}, `{"cmd":"load","timeout":60,"args":{"item":{"id":159},"replace":"live_set tracks 1 devices 2"}}`},
		{[]string{"call", "live_set", "--fn", "delete_track", "--args", "[1]", "--expect", `{"live_set tracks 1":"Bass"}`}, `{"cmd":"call","args":{"path":"live_set","fn":"delete_track","args":[1],"expect":{"live_set tracks 1":"Bass"}}}`},
		{[]string{"call", "live_set", "--fn", "delete_track", "--args", "[1]", "--force"}, `{"cmd":"call","args":{"path":"live_set","fn":"delete_track","args":[1],"force":true}}`},
		{[]string{"batch", `[{"cmd":"get","args":{"path":"live_set","prop":"tempo"}}]`, "--continue"}, `{"cmd":"batch","args":{"steps":[{"cmd":"get","args":{"path":"live_set","prop":"tempo"}}],"continue":true}}`},
	}
	for _, c := range cases {
		got, err := buildRequest(c.argv)
		if err != nil {
			t.Errorf("%v: unexpected error %v", c.argv, err)
			continue
		}
		if isWrite(c.argv[0]) {
			if k, _ := got["key"].(string); len(k) != 16 {
				t.Errorf("%v: write without a 16-hex key: %v", c.argv, got["key"])
			}
			delete(got, "key")
		}
		var want map[string]any
		json.Unmarshal([]byte(c.want), &want)
		gotJSON, _ := json.Marshal(got)
		var gotNorm map[string]any
		json.Unmarshal(gotJSON, &gotNorm)
		if !reflect.DeepEqual(gotNorm, want) {
			t.Errorf("%v:\n got  %s\n want %s", c.argv, gotJSON, c.want)
		}
	}
}

func TestBuildRequestErrors(t *testing.T) {
	bad := [][]string{
		{},
		{"nope"},
		{"get"},
		{"get", "live_set", "--fn", "x"},
		{"set", "live_set", "--prop", "tempo"},
		{"call", "live_set"},
		{"call", "live_set", "--fn", "f", "--args", "1"},
		{"ping", "live_set"},
		{"get", "live_set", "--prop"},
		{"get", "live_set", "--bogus", "1"},
		{"get", "live_set", "--timeout", "0"},
		{"raw", "{bad"},
		{"get", "live_set", "--force"},
		{"set", "live_set", "--prop", "tempo", "--value", "1", "--expect", "nope"},
		{"batch", "[]"},
		{"batch", "a", "b"},
		{"search"},
		{"load"},
		{"load", "x", "--position", "-1"},
		{"browse", "x", "--track", "y"},
	}
	for _, argv := range bad {
		if _, err := buildRequest(argv); err == nil {
			t.Errorf("%v: expected a usage error", argv)
		} else if _, ok := err.(usageError); !ok {
			t.Errorf("%v: error %T is not a usageError", argv, err)
		}
	}
}

// fakeLive answers one request per connection with a canned reply chosen by cmd.
func fakeLive(t *testing.T, replies map[string]string) (string, func() int) {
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
	var mu sync.Mutex
	seen := 0
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			line, _ := bufio.NewReader(conn).ReadBytes('\n')
			if len(line) == 0 {
				conn.Close()
				continue
			}
			var req map[string]any
			json.Unmarshal(line, &req)
			mu.Lock()
			seen++
			mu.Unlock()
			reply, ok := replies[req["cmd"].(string)]
			if !ok {
				reply = `{"ok":false,"error":"unknown-command","message":"nope"}`
			}
			conn.Write([]byte(reply + "\n"))
			conn.Close()
		}
	}()
	return sock, func() int { mu.Lock(); defer mu.Unlock(); return seen }
}

func TestRunExitCodes(t *testing.T) {
	readyWait = time.Second
	sock, seen := fakeLive(t, map[string]string{
		"get": `{"ok":true,"result":113}`,
		"set": `{"ok":false,"error":"read-only","message":"can't set"}`,
	})
	t.Setenv("LIVE13CLI_SOCK", sock)

	var out, errb bytes.Buffer
	if code := run([]string{"get", "live_set", "--prop", "tempo"}, &out, &errb); code != exitOK {
		t.Fatalf("get: exit %d, stderr %s", code, errb.String())
	}
	if strings.TrimSpace(out.String()) != "113" {
		t.Errorf("get: printed %q", out.String())
	}

	out.Reset()
	if code := run([]string{"set", "live_set", "--prop", "x", "--value", "1"}, &out, &errb); code != exitLive {
		t.Errorf("set: exit %d, want %d", code, exitLive)
	}
	if !strings.Contains(out.String(), "read-only") {
		t.Errorf("set: error not printed: %q", out.String())
	}

	if code := run([]string{"get"}, &out, &errb); code != exitUsage {
		t.Errorf("usage: exit %d, want %d", code, exitUsage)
	}
	if seen() != 2 {
		t.Errorf("fake saw %d requests, want 2 (usage errors must not send)", seen())
	}

	t.Setenv("LIVE13CLI_SOCK", filepath.Join(t.TempDir(), "missing"))
	if code := run([]string{"ping"}, &out, &errb); code != exitTransport {
		t.Errorf("no socket: exit %d, want %d", code, exitTransport)
	}
}

// flakyLive drops or answers "restarting" on the first connection, then answers ok.
func flakyLive(t *testing.T, first string) (string, func() int) {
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
	var mu sync.Mutex
	n := 0
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			line, _ := bufio.NewReader(conn).ReadBytes('\n')
			if len(line) == 0 { // readiness probe, not a request
				conn.Close()
				continue
			}
			mu.Lock()
			n++
			k := n
			mu.Unlock()
			switch {
			case k == 1 && first == "drop":
			case k == 1:
				conn.Write([]byte(first + "\n"))
			default:
				conn.Write([]byte(`{"ok":true,"result":113}` + "\n"))
			}
			conn.Close()
		}
	}()
	return sock, func() int { mu.Lock(); defer mu.Unlock(); return n }
}

func TestRetryOnRestart(t *testing.T) {
	readyWait = 3 * time.Second
	cases := []struct {
		first string
		argv  []string
		code  int
		sends int
	}{
		{`{"ok":false,"error":"restarting","message":"x"}`, []string{"set", "live_set", "--prop", "tempo", "--value", "1"}, exitOK, 2},
		{`{"ok":false,"error":"restarting","message":"x"}`, []string{"get", "live_set"}, exitOK, 2},
		{"drop", []string{"get", "live_set"}, exitOK, 2},
		{"drop", []string{"set", "live_set", "--prop", "tempo", "--value", "1"}, exitTransport, 1},
		{"drop", []string{"call", "live_set", "--fn", "stop_playing"}, exitTransport, 1},
		{`{"ok":false,"error":"bad-path","message":"x"}`, []string{"get", "live_set"}, exitLive, 1},
	}
	for _, c := range cases {
		sock, n := flakyLive(t, c.first)
		t.Setenv("LIVE13CLI_SOCK", sock)
		var out, errb bytes.Buffer
		code := run(c.argv, &out, &errb)
		time.Sleep(50 * time.Millisecond)
		if code != c.code || n() != c.sends {
			t.Errorf("%s %v: exit %d sends %d, want exit %d sends %d (stderr %q)", c.first, c.argv, code, n(), c.code, c.sends, errb.String())
		}
	}
}

func TestKeyChoice(t *testing.T) {
	r, err := buildRequest([]string{"set", "live_set", "--prop", "tempo", "--value", "1", "--key", "abc"})
	if err != nil || r["key"] != "abc" {
		t.Fatalf("--key not used: %v %v", r, err)
	}
	r, _ = buildRequest([]string{"get", "live_set"})
	if _, ok := r["key"]; ok {
		t.Errorf("reads must not carry a key: %v", r)
	}
}

func TestBuildWatch(t *testing.T) {
	o, err := buildWatch([]string{"watch", "live_set", "--prop", "tempo,is_playing", "--every", "50", "--count", "3"})
	if err != nil {
		t.Fatal(err)
	}
	subs := o.req["args"].(map[string]any)["subs"].([]any)
	if len(subs) != 2 || o.count != 3 || o.req["args"].(map[string]any)["every"] != 50.0 {
		t.Errorf("watch parsed wrong: %v count %d", o.req, o.count)
	}
	w, err := buildWatch([]string{"wait", "live_set", "--prop", "tempo", "--value", "120", "--op", "ge", "--timeout", "2"})
	if err != nil || !w.isWait || w.op != "ge" || w.want != 120.0 || w.timeout != 2*time.Second {
		t.Errorf("wait parsed wrong: %+v %v", w, err)
	}
	for _, bad := range [][]string{
		{"watch", "live_set"},
		{"watch", "--prop", "tempo"},
		{"wait", "live_set", "--prop", "tempo"},
		{"wait", "live_set", "--prop", "a,b", "--value", "1"},
		{"wait", "live_set", "--prop", "tempo", "--value", "1", "--op", "like"},
		{"watch", "live_set", "--prop", "tempo", "--value", "1"},
	} {
		if _, err := buildWatch(bad); err == nil {
			t.Errorf("%v: expected a usage error", bad)
		}
	}
}

func TestMatches(t *testing.T) {
	cases := []struct {
		op        string
		got, want any
		ok        bool
	}{
		{"eq", 120.0, 120.0, true},
		{"ge", 121.0, 120.0, true},
		{"lt", 121.0, 120.0, false},
		{"eq", true, true, true},
		{"ne", false, true, true},
		{"eq", "Bass", "Bass", true},
		{"eq", map[string]any{"id": 5.0, "name": "Bass"}, "Bass", true},
		{"eq", map[string]any{"id": 5.0, "name": "Bass"}, 5.0, true},
		{"gt", "b", "a", false},
	}
	for _, c := range cases {
		if got := matches(c.op, c.got, c.want); got != c.ok {
			t.Errorf("matches(%s, %v, %v) = %v", c.op, c.got, c.want, got)
		}
	}
}

// A fake script that answers a watch, then streams two changes.
func TestRunWatchAndWait(t *testing.T) {
	dir := t.TempDir()
	sock := filepath.Join(dir, "s")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			bufio.NewReader(c).ReadBytes('\n')
			c.Write([]byte(`{"ok":true,"result":{"watching":[{"sub":1,"path":"live_set","prop":"tempo","value":113}]}}` + "\n"))
			time.Sleep(20 * time.Millisecond)
			c.Write([]byte(`{"event":"change","sub":1,"path":"live_set","prop":"tempo","value":120}` + "\n"))
			c.Write([]byte(`{"event":"change","sub":1,"path":"live_set","prop":"tempo","value":130}` + "\n"))
			time.Sleep(200 * time.Millisecond)
			c.Close()
		}
	}()
	t.Setenv("LIVE13CLI_SOCK", sock)
	var out, errb bytes.Buffer
	o, _ := buildWatch([]string{"watch", "live_set", "--prop", "tempo", "--count", "2"})
	if code := runWatch(o, &out, &errb); code != exitOK {
		t.Fatalf("watch exit %d: %s", code, errb.String())
	}
	if n := strings.Count(out.String(), "\n"); n != 3 {
		t.Errorf("watch printed %d lines, want 3 (initial + 2 changes):\n%s", n, out.String())
	}
	out.Reset()
	w, _ := buildWatch([]string{"wait", "live_set", "--prop", "tempo", "--value", "125", "--op", "gt", "--timeout", "2"})
	if code := runWatch(w, &out, &errb); code != exitOK || !strings.Contains(out.String(), "130") {
		t.Errorf("wait exit %d, printed %q", code, out.String())
	}
	out.Reset()
	w, _ = buildWatch([]string{"wait", "live_set", "--prop", "tempo", "--value", "999", "--timeout", "0.5"})
	if code := runWatch(w, &out, &errb); code != exitTimeout {
		t.Errorf("wait without a match: exit %d, want %d", code, exitTimeout)
	}
}

func TestProblemsFilter(t *testing.T) {
	lines := []string{
		"2026-11-25T01:00:00.1: info: MemoryUsage: V: 1 GB",
		"2026-11-25T01:00:00.2: error: [PushApiApplyChangesFromClients] Error: std::bad_cast",
		"2026-11-25T01:00:00.3: info: Message from Max: something",
		"2026-11-25T01:00:00.4: info: Python: INFO:_Framework.ControlSurface: LOG: (Live13CLI) Initializing...",
		"2026-11-25T01:00:00.5: warning: RemoteUpdateBanner: response is not a non-empty array",
		"2026-11-25T01:00:00.6: info: Exception: The Max function returned with error 9999",
	}
	got := problems(lines)
	if len(got) != 4 {
		t.Errorf("problems kept %d lines, want 4: %q", len(got), got)
	}
}

func TestLogSince(t *testing.T) {
	f := filepath.Join(t.TempDir(), "Log.txt")
	os.WriteFile(f, []byte("a: info: ok\nb: error: bad\n"), 0o600)
	t.Setenv("LIVE13CLI_LOG", f)
	var out, errb bytes.Buffer
	if code := runLog([]string{"log", "mark"}, &out, &errb); code != exitOK || strings.TrimSpace(out.String()) != "2" {
		t.Fatalf("mark: %d %q", code, out.String())
	}
	os.WriteFile(f, []byte("a: info: ok\nb: error: bad\nc: warning: new\n"), 0o600)
	out.Reset()
	if code := runLog([]string{"log", "since", "2"}, &out, &errb); code != exitLive || !strings.Contains(out.String(), "c: warning: new") || strings.Contains(out.String(), "b: error") {
		t.Errorf("since: exit %d, printed %q", code, out.String())
	}
}

func TestProblemsFoldsStackTraces(t *testing.T) {
	lines := []string{
		"t: info: Exception: The Max function \"GetBankParameters\" returned with error 9999: Internal error.",
		"t: info: Exception: Stack trace format version: 1 (Mac)",
		" Exception: === Begin stack trace (pc:fn) ===",
		" Exception: 0x0000000103fb6eb8:0x0000000000000000",
		" Exception: 0x000000010405050c:0x0000000000000000",
		" Exception: === End stack trace ===",
	}
	got := problems(lines)
	if len(got) != 2 || got[1] != "(5 stack-trace lines)" {
		t.Errorf("got %q", got)
	}
}

func TestSavedBanksFromAmxd(t *testing.T) {
	dir := t.TempDir()
	sub := filepath.Join(dir, "My Dev")
	os.MkdirAll(sub, 0o755)
	write := func(name, banks string) string {
		f := filepath.Join(sub, name)
		body := "ampf\x04\x00\x00\x00aaaameta\x04\x00\x00\x00\x07\x00\x00\x00ptch\x00\x00\x00\x00" +
			`{"patcher":{"parameters":{"parameterbanks":` + banks + `}}}` + "\n\x00"
		os.WriteFile(f, []byte(body), 0o644)
		return f
	}
	empty := `{"0":{"index":0,"name":"","parameters":["-","-","-","-","-","-","-","-"]}}`
	full := `{"1":{"index":1,"name":"Env","parameters":["a","-","-","-","-","-","-","-"]},` +
		`"0":{"index":0,"name":"Osc","parameters":["b","c","-","-","-","-","-","-"]}}`
	fe, ff := write("Empty.amxd", empty), write("Full.amxd", full)
	if got, err := savedBanks(fe); err != nil || len(got) != 0 {
		t.Fatalf("placeholder bank counted: %v %v", got, err)
	}
	if got, err := savedBanks(ff); err != nil || !reflect.DeepEqual(got, []string{"Osc", "Env"}) {
		t.Fatalf("saved banks: %v %v", got, err)
	}
	uri := "userfolder:" + dir + "#My%20Dev:Full.amxd"
	if f := fileFromURI(uri); f != ff {
		t.Fatalf("fileFromURI(%q) = %q, want %q", uri, f, ff)
	}
	for _, u := range []string{"query:M4L#Max%20Instrument:FileId_1", "userfolder:" + dir + "#My%20Dev:Missing.amxd", ""} {
		if f := fileFromURI(u); f != "" {
			t.Fatalf("fileFromURI(%q) = %q, want empty", u, f)
		}
	}
}

// TestSearchRestartMidway: Live restarts the script between search chunks; the
// search starts again and matches already printed are not printed twice.
func TestSearchRestartMidway(t *testing.T) {
	readyWait = 3 * time.Second
	replies := []string{
		`{"ok":true,"result":{"matches":[{"name":"A","uri":"u:a"}],"token":"t1","visited":10}}`,
		`{"ok":false,"error":"restarting","message":"x"}`,
		`{"ok":true,"result":{"matches":[{"name":"A","uri":"u:a"},{"name":"B","uri":"u:b"}],"visited":20}}`,
	}
	dir := t.TempDir()
	sock := filepath.Join(dir, "s")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	var mu sync.Mutex
	var reqs []map[string]any
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			line, _ := bufio.NewReader(conn).ReadBytes('\n')
			if len(line) == 0 {
				conn.Close()
				continue
			}
			var req map[string]any
			json.Unmarshal(line, &req)
			mu.Lock()
			i := len(reqs)
			reqs = append(reqs, req)
			mu.Unlock()
			r := `{"ok":false,"error":"unknown-command","message":"extra"}`
			if i < len(replies) {
				r = replies[i]
			}
			conn.Write([]byte(r + "\n"))
			conn.Close()
		}
	}()
	t.Setenv("LIVE13CLI_SOCK", sock)
	var out, errb bytes.Buffer
	code := run([]string{"search", "x"}, &out, &errb)
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if code != exitOK || len(lines) != 2 || !strings.Contains(lines[1], `"B"`) {
		t.Fatalf("exit %d, out %q, stderr %q", code, out.String(), errb.String())
	}
	mu.Lock()
	defer mu.Unlock()
	if len(reqs) != 3 {
		t.Fatalf("%d requests, want 3", len(reqs))
	}
	if args, _ := reqs[2]["args"].(map[string]any); args["token"] != nil {
		t.Fatalf("third request should be a fresh search, got %v", reqs[2])
	}
}
