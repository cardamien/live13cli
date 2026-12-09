package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"math"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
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
// listenUnix listens on a Unix socket in a short temporary folder (socket paths are
// limited to about 104 bytes); both are removed when the test ends.
func listenUnix(t testing.TB) (string, net.Listener) {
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
	return sock, ln
}

func fakeLive(t *testing.T, replies map[string]string) (string, func() int) {
	t.Helper()
	sock, ln := listenUnix(t)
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
	sock, ln := listenUnix(t)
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
	sock, ln := listenUnix(t)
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
	sock, ln := listenUnix(t)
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

func TestRunLogSubcommands(t *testing.T) {
	f := filepath.Join(t.TempDir(), "Log.txt")
	content := "t1: info: ok\nt2: error: one\nt3: info: ok2\nt4: warning: two\n"
	os.WriteFile(f, []byte(content), 0o600)
	t.Setenv("LIVE13CLI_LOG", f)

	var out, errb bytes.Buffer
	if code := runLog([]string{"log", "path"}, &out, &errb); code != exitOK || strings.TrimSpace(out.String()) != f {
		t.Fatalf("log path: exit %d out %q err %q", code, out.String(), errb.String())
	}

	out.Reset()
	if code := runLog([]string{"log", "tail", "1"}, &out, &errb); code != exitOK || strings.TrimSpace(out.String()) != "t4: warning: two" {
		t.Fatalf("log tail 1: exit %d out %q", code, out.String())
	}

	out.Reset()
	if code := runLog([]string{"log", "tail", "2", "--all"}, &out, &errb); code != exitOK || strings.Count(out.String(), "\n") != 2 {
		t.Fatalf("log tail 2 --all: exit %d out %q", code, out.String())
	}

	// Rotation: since > len(lines) resets to 0 and reports problems from start.
	out.Reset()
	if code := runLog([]string{"log", "since", "99"}, &out, &errb); code != exitLive || !strings.Contains(out.String(), "t2: error: one") {
		t.Fatalf("log since rotated: exit %d out %q", code, out.String())
	}

	// --all on since returns exitOK even when problem lines are present.
	out.Reset()
	if code := runLog([]string{"log", "since", "0", "--all"}, &out, &errb); code != exitOK || strings.Count(out.String(), "\n") != 4 {
		t.Fatalf("log since --all: exit %d out %q", code, out.String())
	}

	for _, bad := range [][]string{{"log"}, {"log", "since"}, {"log", "since", "-1"}, {"log", "bogus"}} {
		out.Reset()
		errb.Reset()
		if code := runLog(bad, &out, &errb); code != exitUsage {
			t.Errorf("runLog(%v): exit %d, want %d", bad, code, exitUsage)
		}
	}

	t.Setenv("LIVE13CLI_LOG", filepath.Join(t.TempDir(), "missing.txt"))
	out.Reset()
	errb.Reset()
	if code := runLog([]string{"log", "mark"}, &out, &errb); code != exitTransport {
		t.Errorf("missing log: exit %d, want %d", code, exitTransport)
	}
}

func TestRunReplayedWarningsAndHelp(t *testing.T) {
	sock, _ := fakeLive(t, map[string]string{
		"set": `{"ok":true,"replayed":true,"warnings":["deprecated prop"],"result":{"prop":"tempo","value":120}}`,
	})
	t.Setenv("LIVE13CLI_SOCK", sock)

	var out, errb bytes.Buffer
	if code := run([]string{"set", "live_set", "--prop", "tempo", "--value", "120"}, &out, &errb); code != exitOK {
		t.Fatalf("set exit %d err %q", code, errb.String())
	}
	if !strings.Contains(errb.String(), "already run with this key") || !strings.Contains(errb.String(), "live warning: deprecated prop") {
		t.Errorf("stderr missing replay/warning notices: %q", errb.String())
	}

	out.Reset()
	errb.Reset()
	if code := run([]string{"help"}, &out, &errb); code != exitOK || !strings.Contains(errb.String(), "usage: live13cli") {
		t.Errorf("help: exit %d err %q", code, errb.String())
	}
	if code := run(nil, &out, &errb); code != exitUsage {
		t.Errorf("empty argv: exit %d, want %d", code, exitUsage)
	}
}

func TestWatchResubscribeGoneAndFor(t *testing.T) {
	sock, ln := listenUnix(t)
	var mu sync.Mutex
	mode := "resub"
	connNum := 0
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			bufio.NewReader(c).ReadBytes('\n')
			mu.Lock()
			m := mode
			connNum++
			n := connNum
			mu.Unlock()
			switch m {
			case "resub":
				if n == 1 {
					c.Write([]byte(`{"ok":true,"result":{"watching":[{"sub":1,"path":"live_set","prop":"tempo","value":120}]}}` + "\n"))
					c.Close() // simulate script restart drop
				} else {
					c.Write([]byte(`{"ok":true,"result":{"watching":[{"sub":1,"path":"live_set","prop":"tempo","value":120}]}}` + "\n"))
					c.Write([]byte(`{"event":"change","sub":1,"path":"live_set","prop":"tempo","value":125}` + "\n"))
					time.Sleep(100 * time.Millisecond)
					c.Close()
				}
			case "gone":
				c.Write([]byte(`{"ok":true,"result":{"watching":[{"sub":1,"path":"id 5","prop":"name","value":"Bass"}]}}` + "\n"))
				c.Write([]byte(`{"event":"gone","sub":1,"path":"id 5","prop":"name"}` + "\n"))
				c.Close()
			case "for":
				c.Write([]byte(`{"ok":true,"result":{"watching":[{"sub":1,"path":"live_set","prop":"tempo","value":120}]}}` + "\n"))
				time.Sleep(500 * time.Millisecond)
				c.Close()
			}
		}
	}()
	t.Setenv("LIVE13CLI_SOCK", sock)

	var out, errb bytes.Buffer
	o, _ := buildWatch([]string{"watch", "live_set", "--prop", "tempo", "--count", "1"})
	if code := runWatch(o, &out, &errb); code != exitOK {
		t.Fatalf("watch resub: exit %d err %q", code, errb.String())
	}
	if !strings.Contains(out.String(), `"resubscribed"`) || !strings.Contains(out.String(), "125") {
		t.Errorf("watch resub output: %q", out.String())
	}

	mu.Lock()
	mode = "gone"
	mu.Unlock()
	out.Reset()
	errb.Reset()
	w, _ := buildWatch([]string{"wait", "id", "5", "--prop", "name", "--value", "Lead", "--timeout", "2"})
	if code := runWatch(w, &out, &errb); code != exitLive || !strings.Contains(out.String(), `"gone"`) {
		t.Errorf("wait gone: exit %d out %q", code, out.String())
	}

	mu.Lock()
	mode = "for"
	mu.Unlock()
	out.Reset()
	errb.Reset()
	o, _ = buildWatch([]string{"watch", "live_set", "--prop", "tempo", "--for", "0.15"})
	if code := runWatch(o, &out, &errb); code != exitOK {
		t.Errorf("watch --for: exit %d err %q", code, errb.String())
	}
}

// seqLive serves each connection with handle(n, line, conn), n counting from 1;
// empty is the number of connections that sent nothing (probes).
func seqLive(t *testing.T, handle func(n int, line []byte, c net.Conn)) (sock string, empty func() int) {
	t.Helper()
	sock, ln := listenUnix(t)
	var mu sync.Mutex
	n, probes := 0, 0
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			line, _ := bufio.NewReader(c).ReadBytes('\n')
			mu.Lock()
			if len(line) == 0 {
				probes++
				mu.Unlock()
				c.Close()
				continue
			}
			n++
			k := n
			mu.Unlock()
			handle(k, line, c)
			c.Close()
		}
	}()
	return sock, func() int { mu.Lock(); defer mu.Unlock(); return probes }
}

// Phase 2C, B5: a Log.txt that cannot be stat'ed is skipped, not a nil-pointer panic.
func TestLiveLogPathSkipsUnreadableLogs(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("LIVE13CLI_LOG", "")
	base := filepath.Join(home, "Library", "Preferences", "Ableton")
	good := filepath.Join(base, "Live 13.0", "Log.txt")
	os.MkdirAll(filepath.Dir(good), 0o700)
	os.WriteFile(good, []byte("x\n"), 0o600)
	os.MkdirAll(filepath.Join(base, "Live 12.0"), 0o700)
	os.Symlink(filepath.Join(home, "gone"), filepath.Join(base, "Live 12.0", "Log.txt")) // dangling: Glob lists it, Stat fails
	got, err := liveLogPath()
	if err != nil || got != good {
		t.Fatalf("liveLogPath() = %q, %v; want %q", got, err, good)
	}
	os.Remove(good)
	if _, err := liveLogPath(); err == nil {
		t.Errorf("only an unreadable log left: want an error")
	}
}

// Phase 2C, B6: runWatch's Ctrl-C goroutine ends when runWatch returns.
func TestRunWatchLeavesNoGoroutine(t *testing.T) {
	sock, _ := seqLive(t, func(n int, line []byte, c net.Conn) {
		c.Write([]byte(`{"ok":true,"result":{"watching":[{"sub":1,"path":"live_set","prop":"tempo","value":120}]}}` + "\n"))
		c.Write([]byte(`{"event":"change","sub":1,"path":"live_set","prop":"tempo","value":121}` + "\n"))
	})
	t.Setenv("LIVE13CLI_SOCK", sock)
	watch := func() {
		o, _ := buildWatch([]string{"watch", "live_set", "--prop", "tempo", "--count", "1"})
		var out, errb bytes.Buffer
		if code := runWatch(o, &out, &errb); code != exitOK {
			t.Fatalf("watch: exit %d err %q", code, errb.String())
		}
	}
	watch() // warm-up: os/signal starts its own goroutine once
	settle := func(limit int) int {
		n := runtime.NumGoroutine()
		for i := 0; i < 100 && n > limit; i++ {
			time.Sleep(10 * time.Millisecond)
			n = runtime.NumGoroutine()
		}
		return n
	}
	time.Sleep(50 * time.Millisecond)
	base := runtime.NumGoroutine()
	for i := 0; i < 5; i++ {
		watch()
	}
	if n := settle(base); n > base {
		t.Errorf("goroutines: %d after 5 watches, %d before", n, base)
	}
}

// Phase 2C, B7 and S8: the wait timeout message goes to the given stderr; a reconnect
// pause never outlasts --for.
func TestWatchTimeoutStderrAndDeadline(t *testing.T) {
	sock, _ := seqLive(t, func(n int, line []byte, c net.Conn) {
		c.Write([]byte(`{"ok":true,"result":{"watching":[{"sub":1,"path":"live_set","prop":"tempo","value":120}]}}` + "\n"))
	})
	t.Setenv("LIVE13CLI_SOCK", sock)
	w, _ := buildWatch([]string{"wait", "live_set", "--prop", "tempo", "--value", "130", "--timeout", "0.2"})
	var out, errb bytes.Buffer
	if code := runWatch(w, &out, &errb); code != exitTimeout || !strings.Contains(errb.String(), "no matching value") {
		t.Errorf("wait timeout: exit %d stderr %q", code, errb.String())
	}

	// every connection drops right after its reply: watch reconnects until --for is up
	o, _ := buildWatch([]string{"watch", "live_set", "--prop", "tempo", "--for", "0.05"})
	t0 := time.Now()
	if code := runWatch(o, &out, &errb); code != exitOK {
		t.Errorf("watch --for: exit %d", code)
	}
	if took := time.Since(t0); took > 200*time.Millisecond {
		t.Errorf("watch --for 0.05 took %v: the 250 ms reconnect pause ignored the deadline", took)
	}
}

// Phase 2C, S8: a "restarting" reply before any subscription is not a resubscribe.
func TestWatchNoResubscribedBeforeFirstSubscription(t *testing.T) {
	sock, _ := seqLive(t, func(n int, line []byte, c net.Conn) {
		if n == 1 {
			c.Write([]byte(`{"ok":false,"error":"restarting","message":"x"}` + "\n"))
			return
		}
		c.Write([]byte(`{"ok":true,"result":{"watching":[{"sub":1,"path":"live_set","prop":"tempo","value":120}]}}` + "\n"))
		c.Write([]byte(`{"event":"change","sub":1,"path":"live_set","prop":"tempo","value":121}` + "\n"))
	})
	t.Setenv("LIVE13CLI_SOCK", sock)
	o, _ := buildWatch([]string{"watch", "live_set", "--prop", "tempo", "--count", "1"})
	var out, errb bytes.Buffer
	if code := runWatch(o, &out, &errb); code != exitOK {
		t.Fatalf("exit %d err %q", code, errb.String())
	}
	if strings.Contains(out.String(), "resubscribed") {
		t.Errorf("resubscribed printed before any subscription: %q", out.String())
	}
}

// Phase 2C, S4: a path that is not our socket fails at once; a dropped read retries
// until it gets a reply; no empty probe connection is made.
func TestSendRetryingFailFastAndRetry(t *testing.T) {
	old := readyWait
	readyWait = 3 * time.Second
	defer func() { readyWait = old }()

	file := filepath.Join(t.TempDir(), "plain")
	os.WriteFile(file, []byte("x"), 0o600)
	t.Setenv("LIVE13CLI_SOCK", file)
	var out, errb bytes.Buffer
	t0 := time.Now()
	if code := run([]string{"ping"}, &out, &errb); code != exitTransport {
		t.Errorf("ping on a file: exit %d", code)
	}
	if took := time.Since(t0); took > time.Second {
		t.Errorf("ping on a file took %v: a permanent refusal must not wait for readyWait", took)
	}

	sock, probes := seqLive(t, func(n int, line []byte, c net.Conn) {
		switch n {
		case 1:
			c.Write([]byte(`{"ok":false,"error":"restarting","message":"x"}` + "\n"))
		case 2: // dropped without a reply
		default:
			c.Write([]byte(`{"ok":true,"result":113}` + "\n"))
		}
	})
	t.Setenv("LIVE13CLI_SOCK", sock)
	out.Reset()
	if code := run([]string{"get", "live_set", "--prop", "tempo"}, &out, &errb); code != exitOK || strings.TrimSpace(out.String()) != "113" {
		t.Errorf("get after restarting then a drop: exit %d out %q err %q", code, out.String(), errb.String())
	}
	if probes() != 0 {
		t.Errorf("%d empty probe connections", probes())
	}
}

// Phase 2C, S5: an unencodable request is refused before sending; fractional
// timeouts are not truncated.
func TestSendEncodeErrorAndFractionalDeadline(t *testing.T) {
	sock, _ := seqLive(t, func(n int, line []byte, c net.Conn) {
		time.Sleep(50 * time.Millisecond)
		c.Write([]byte(`{"ok":true,"result":1}` + "\n"))
	})
	if _, err := send(sock, map[string]any{"cmd": "get", "args": math.NaN()}); err == nil || !strings.Contains(err.Error(), "cannot encode") {
		t.Errorf("NaN request: %v", err)
	}
	// wait+5 = 0.5 s: truncated to whole seconds it was 0, an immediate timeout
	out, err := send(sock, map[string]any{"cmd": "get", "timeout": -4.5})
	if err != nil || out["ok"] != true {
		t.Errorf("fractional deadline: %v %v", out, err)
	}
}

// Phase 2C, S6: batch - works with flags; search continuations keep the timeout and
// print warnings.
func TestBatchStdinWithFlagsAndSearchContinuation(t *testing.T) {
	var mu sync.Mutex
	var reqs []map[string]any
	sock, _ := seqLive(t, func(n int, line []byte, c net.Conn) {
		var req map[string]any
		json.Unmarshal(line, &req)
		mu.Lock()
		reqs = append(reqs, req)
		mu.Unlock()
		switch {
		case req["cmd"] == "batch":
			c.Write([]byte(`{"ok":true,"result":{"steps":[],"done":1,"total":1}}` + "\n"))
		case n == 2:
			c.Write([]byte(`{"ok":true,"result":{"matches":[{"name":"A","uri":"u:a"}],"token":"t1","visited":1}}` + "\n"))
		default:
			c.Write([]byte(`{"ok":true,"warnings":["slow folder"],"result":{"matches":[{"name":"B","uri":"u:b"}],"visited":2}}` + "\n"))
		}
	})
	t.Setenv("LIVE13CLI_SOCK", sock)

	stdin, err := os.CreateTemp(t.TempDir(), "steps")
	if err != nil {
		t.Fatal(err)
	}
	stdin.WriteString(`[{"cmd":"ping"}]`)
	stdin.Seek(0, 0)
	oldStdin := os.Stdin
	os.Stdin = stdin
	defer func() { os.Stdin = oldStdin }()
	var out, errb bytes.Buffer
	if code := run([]string{"batch", "-", "--continue", "--timeout", "30"}, &out, &errb); code != exitOK {
		t.Fatalf("batch - --continue: exit %d err %q", code, errb.String())
	}

	out.Reset()
	if code := run([]string{"search", "x", "--timeout", "30"}, &out, &errb); code != exitOK {
		t.Fatalf("search: exit %d err %q", code, errb.String())
	}
	mu.Lock()
	defer mu.Unlock()
	if len(reqs) != 3 {
		t.Fatalf("%d requests: %v", len(reqs), reqs)
	}
	if a, _ := reqs[0]["args"].(map[string]any); a["continue"] != true || reqs[0]["timeout"] != 30.0 {
		t.Errorf("batch request: %v", reqs[0])
	}
	if reqs[2]["timeout"] != 30.0 {
		t.Errorf("continuation lost the timeout: %v", reqs[2])
	}
	if !strings.Contains(errb.String(), "live warning: slow folder") {
		t.Errorf("continuation warnings not printed: %q", errb.String())
	}
}

// Phase 2C, S7: float flags reject NaN, Inf and trailing garbage; --prop rejects empty names.
func TestFloatFlagsAndEmptyProps(t *testing.T) {
	for _, v := range []string{"10abc", "NaN", "Inf", "+Inf"} {
		if _, err := buildRequest([]string{"get", "live_set", "--timeout", v}); err == nil {
			t.Errorf("--timeout %s accepted", v)
		}
	}
	bad := [][]string{
		{"watch", "live_set", "--prop", "tempo", "--every", "NaN"},
		{"watch", "live_set", "--prop", "tempo", "--every", "Inf"},
		{"watch", "live_set", "--prop", "tempo", "--for", "Inf"},
		{"watch", "live_set", "--prop", "tempo,"},
		{"watch", "live_set", "--prop", "tempo, ,is_playing"},
		{"wait", "live_set", "--prop", "tempo", "--value", "1", "--timeout", "NaN"},
	}
	for _, argv := range bad {
		if _, err := buildWatch(argv); err == nil {
			t.Errorf("%v accepted", argv)
		}
	}
	for _, flag := range []string{"--play", "--settle"} {
		var out, errb bytes.Buffer
		if code := runCheckDevice([]string{"check-device", "x.amxd", flag, "NaN"}, &out, &errb); code != exitUsage {
			t.Errorf("check-device %s NaN: exit %d", flag, code)
		}
	}
}

// allocated returns the bytes fn allocates (heap, cumulative).
func allocated(fn func()) uint64 {
	var a, b runtime.MemStats
	runtime.ReadMemStats(&a)
	fn()
	runtime.ReadMemStats(&b)
	return b.TotalAlloc - a.TotalAlloc
}

// Phase 3C, S5: a request no longer allocates a 1 MiB reader.
func TestSendAllocatesLittlePerRequest(t *testing.T) {
	sock, _ := fakeLive(t, map[string]string{"ping": `{"ok":true,"result":1}`})
	got := allocated(func() {
		for i := 0; i < 20; i++ {
			if _, err := send(sock, map[string]any{"cmd": "ping"}); err != nil {
				t.Fatal(err)
			}
		}
	})
	if got > 4<<20 {
		t.Errorf("20 requests allocated %d bytes", got)
	}
}

func bigLog(t testing.TB, lines int) string {
	f := filepath.Join(t.TempDir(), "Log.txt")
	var b strings.Builder
	for i := 0; i < lines; i++ {
		if i%1000 == 999 {
			b.WriteString("t: error: problem line\n")
		} else {
			b.WriteString("2026-12-09T10:00:00 info: an ordinary log line of some length\n")
		}
	}
	os.WriteFile(f, []byte(b.String()), 0o600)
	return f
}

// Phase 3C, S11: log path, mark and since stream the log instead of keeping it.
func TestLogMarkAndSinceStream(t *testing.T) {
	const n = 150000 // about 9 MB
	f := bigLog(t, n)
	t.Setenv("LIVE13CLI_LOG", f)
	var out, errb bytes.Buffer
	for _, c := range []struct {
		argv []string
		code int
		want string
	}{
		{[]string{"log", "path"}, exitOK, f},
		{[]string{"log", "mark"}, exitOK, "150000"},
		// --all: the problem filter's regexps allocate per match under -race (sync.Pool
		// is disabled there), which would swamp what reading the log costs
		{[]string{"log", "since", "149998", "--all"}, exitOK, "2026-12-09T10:00:00 info: an ordinary log line of some length\nt: error: problem line"},
	} {
		out.Reset()
		var code int
		got := allocated(func() { code = runLog(c.argv, &out, &errb) })
		if code != c.code || strings.TrimSpace(out.String()) != c.want {
			t.Errorf("%v: exit %d out %q", c.argv, code, out.String())
		}
		if got > 2<<20 {
			t.Errorf("%v allocated %d bytes for a %d-line log", c.argv, got, n)
		}
	}
}

func BenchmarkSend(b *testing.B) {
	sock, _ := fakeLive(&testing.T{}, map[string]string{"ping": `{"ok":true,"result":1}`})
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if _, err := send(sock, map[string]any{"cmd": "ping"}); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkLogMark(b *testing.B) {
	f := bigLog(b, 150000)
	b.Setenv("LIVE13CLI_LOG", f)
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		runLog([]string{"log", "mark"}, io.Discard, io.Discard)
	}
}
