package main

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

// fakeLiveApp models one Live process: quitLive starts the quit, a dirty set shows a Save dialog first.
type fakeLiveApp struct {
	running, quitting, dirty bool
	watches                  []any
	pressed                  []int
	opened                   []string
}

func (f *fakeLiveApp) install(t *testing.T) {
	oldApp, oldQuit, oldOpen, oldReq := liveApp, quitLive, openLive, liveRequest
	oldQ, oldL, oldP := restartQuitWait, restartLaunchWait, restartPoll
	t.Cleanup(func() {
		liveApp, quitLive, openLive, liveRequest = oldApp, oldQuit, oldOpen, oldReq
		restartQuitWait, restartLaunchWait, restartPoll = oldQ, oldL, oldP
	})
	t.Setenv("LIVE13CLI_APP", "")
	restartQuitWait, restartLaunchWait, restartPoll = 100*time.Millisecond, 100*time.Millisecond, time.Millisecond
	liveApp = func(want string) string {
		if f.quitting && !f.dirty {
			f.running, f.quitting = false, false
		}
		if f.running {
			return "/Applications/Live Test.app"
		}
		return ""
	}
	quitLive = func(string) error { f.quitting = true; return nil }
	openLive = func(app string) error { f.running = true; f.opened = append(f.opened, app); return nil }
	liveRequest = func(req map[string]any) (map[string]any, error) {
		switch req["cmd"] {
		case "watching":
			return map[string]any{"ok": true, "result": f.watches}, nil
		case "get":
			msg := ""
			if f.quitting && f.dirty {
				msg = `Save changes to "Untitled" before closing?`
			}
			return map[string]any{"ok": true, "result": msg}, nil
		case "call":
			b := req["args"].(map[string]any)["args"].([]any)[0].(int)
			f.pressed = append(f.pressed, b)
			if b == 0 {
				f.dirty = false
			} else {
				f.quitting = false
			}
			return map[string]any{"ok": true, "result": nil}, nil
		}
		return map[string]any{"ok": true, "result": map[string]any{"pong": true}}, nil
	}
}

func TestRestartRefusesWhileAnotherClientWatches(t *testing.T) {
	f := &fakeLiveApp{running: true, watches: []any{map[string]any{"path": "live_set", "prop": "tempo"}}}
	f.install(t)
	var out, errb bytes.Buffer
	if code := runRestart([]string{"restart"}, &out, &errb); code != exitUsage {
		t.Fatalf("exit %d, want %d; %s", code, exitUsage, errb.String())
	}
	if f.quitting || len(f.opened) != 0 || !strings.Contains(errb.String(), "live_set tempo") {
		t.Fatalf("quit sent or wrong message: %+v %s", f, errb.String())
	}
}

func TestRestartForceIgnoresWatches(t *testing.T) {
	f := &fakeLiveApp{running: true, watches: []any{map[string]any{"path": "live_set", "prop": "tempo"}}}
	f.install(t)
	var out, errb bytes.Buffer
	if code := runRestart([]string{"restart", "--force"}, &out, &errb); code != exitOK {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	if len(f.opened) != 1 || f.opened[0] != "/Applications/Live Test.app" {
		t.Fatalf("relaunched %v", f.opened)
	}
}

func TestRestartCancelsQuitOnUnsavedSet(t *testing.T) {
	f := &fakeLiveApp{running: true, dirty: true}
	f.install(t)
	var out, errb bytes.Buffer
	if code := runRestart([]string{"restart"}, &out, &errb); code != exitUsage {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	if len(f.pressed) != 1 || f.pressed[0] != 1 || !f.running || len(f.opened) != 0 {
		t.Fatalf("want Cancel and Live left running: %+v", f)
	}
}

func TestRestartDiscardAnswersDontSave(t *testing.T) {
	f := &fakeLiveApp{running: true, dirty: true}
	f.install(t)
	var out, errb bytes.Buffer
	if code := runRestart([]string{"restart", "--discard"}, &out, &errb); code != exitOK {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	if len(f.pressed) != 1 || f.pressed[0] != 0 || !strings.Contains(out.String(), "restarted:") {
		t.Fatalf("want Don't Save then relaunch: %+v %s", f, out.String())
	}
}

func TestRestartRejectsUnknownFlag(t *testing.T) {
	f := &fakeLiveApp{running: true}
	f.install(t)
	var out, errb bytes.Buffer
	if code := runRestart([]string{"restart", "--now"}, &out, &errb); code != exitUsage || f.quitting {
		t.Fatalf("exit %d quitting %v", code, f.quitting)
	}
}

func TestRestartNotRunningEnvAndMissingApp(t *testing.T) {
	f := &fakeLiveApp{running: false}
	f.install(t)
	var out, errb bytes.Buffer
	if code := runRestart([]string{"restart"}, &out, &errb); code != exitUsage || !strings.Contains(errb.String(), "LIVE13CLI_APP") {
		t.Fatalf("not running without env: exit %d err %q", code, errb.String())
	}

	t.Setenv("LIVE13CLI_APP", "/Applications/Ableton Live 13.app")
	out.Reset()
	errb.Reset()
	if code := runRestart([]string{"restart"}, &out, &errb); code != exitOK {
		t.Fatalf("not running with env: exit %d err %q", code, errb.String())
	}
	if len(f.opened) != 1 || f.opened[0] != "/Applications/Ableton Live 13.app" {
		t.Fatalf("opened = %v", f.opened)
	}
}

func TestRestartRefusesUnreachableScriptAndUnknownDialog(t *testing.T) {
	f := &fakeLiveApp{running: true}
	f.install(t)
	liveRequest = func(req map[string]any) (map[string]any, error) {
		return map[string]any{"ok": false, "error": "exception"}, nil
	}
	var out, errb bytes.Buffer
	if code := runRestart([]string{"restart"}, &out, &errb); code != exitUsage || f.quitting {
		t.Fatalf("unreachable script: exit %d quitting %v err %q", code, f.quitting, errb.String())
	}

	f2 := &fakeLiveApp{running: true, dirty: true}
	f2.install(t)
	origReq := liveRequest
	liveRequest = func(req map[string]any) (map[string]any, error) {
		if req["cmd"] == "get" {
			return map[string]any{"ok": true, "result": "Audio engine error"}, nil
		}
		return origReq(req)
	}
	out.Reset()
	errb.Reset()
	if code := runRestart([]string{"restart", "--discard"}, &out, &errb); code != exitTransport || len(f2.pressed) != 0 {
		t.Fatalf("unknown dialog: exit %d pressed %v err %q", code, f2.pressed, errb.String())
	}
}

func TestRestartQuitAndLaunchTimeouts(t *testing.T) {
	f := &fakeLiveApp{running: true}
	f.install(t)
	quitLive = func(string) error { return nil } // Live stays running
	var out, errb bytes.Buffer
	if code := runRestart([]string{"restart"}, &out, &errb); code != exitTransport || !strings.Contains(errb.String(), "did not quit") {
		t.Fatalf("quit timeout: exit %d err %q", code, errb.String())
	}

	f2 := &fakeLiveApp{running: false}
	f2.install(t)
	t.Setenv("LIVE13CLI_APP", "/Applications/Ableton Live 13.app")
	liveRequest = func(req map[string]any) (map[string]any, error) {
		return map[string]any{"ok": false, "error": "restarting"}, nil
	}
	out.Reset()
	errb.Reset()
	if code := runRestart([]string{"restart"}, &out, &errb); code != exitTransport || !strings.Contains(errb.String(), "did not answer") {
		t.Fatalf("launch timeout: exit %d err %q", code, errb.String())
	}
}

// Phase 2D, B12: the app path reaches osascript as an argument, never inside the script.
func TestQuitArgsPassThePathAsAnArgument(t *testing.T) {
	app := `/Applications/Live “Bêta” "q".app`
	args := quitArgs(app)
	if args[len(args)-1] != app {
		t.Fatalf("last argument %q, want the path", args[len(args)-1])
	}
	for _, a := range args[:len(args)-1] {
		if strings.Contains(a, "Live") {
			t.Errorf("the path is spliced into the script: %q", a)
		}
	}
}

// Phase 2D, B12: --discard presses Don't Save once (with a key and a short timeout) even
// while the dialog is still closing; a failed press is reported, not called a cancel.
func TestRestartPressesTheDialogOnceAndReportsAFailure(t *testing.T) {
	f := &fakeLiveApp{running: true, dirty: true}
	f.install(t)
	polls := 0
	liveApp = func(string) string { // Live takes a few polls to go once Don't Save is pressed
		if len(f.pressed) > 0 {
			polls++
			if polls > 5 {
				f.running = false
			}
		}
		if f.running {
			return "/Applications/Live Test.app"
		}
		return ""
	}
	var reqs []map[string]any
	liveRequest = func(req map[string]any) (map[string]any, error) {
		reqs = append(reqs, req)
		switch req["cmd"] {
		case "get":
			if f.running {
				return map[string]any{"ok": true, "result": `Save changes to "Untitled" before closing?`}, nil
			}
		case "call":
			f.pressed = append(f.pressed, req["args"].(map[string]any)["args"].([]any)[0].(int))
		case "ping":
			f.running = true
		}
		return map[string]any{"ok": true, "result": nil}, nil
	}
	var out, errb bytes.Buffer
	if code := runRestart([]string{"restart", "--discard"}, &out, &errb); code != exitOK {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	if len(f.pressed) != 1 || f.pressed[0] != 0 {
		t.Errorf("pressed %v, want [0] once", f.pressed)
	}
	for _, r := range reqs {
		if r["cmd"] == "call" && r["key"] == nil {
			t.Errorf("press_current_dialog_button without a key: %v", r)
		}
		if (r["cmd"] == "get" || r["cmd"] == "ping") && r["timeout"] != pollTimeout {
			t.Errorf("poll without the short timeout: %v", r)
		}
	}

	f2 := &fakeLiveApp{running: true, dirty: true}
	f2.install(t)
	orig := liveRequest
	liveRequest = func(req map[string]any) (map[string]any, error) {
		if req["cmd"] == "call" {
			return map[string]any{"ok": false, "error": "live-refused", "message": "no dialog"}, nil
		}
		return orig(req)
	}
	out.Reset()
	errb.Reset()
	code := runRestart([]string{"restart"}, &out, &errb)
	if code != exitTransport || strings.Contains(errb.String(), "quit cancelled") || !strings.Contains(errb.String(), "could not answer") {
		t.Errorf("failed press: exit %d err %q", code, errb.String())
	}
}

// Phase 2D, B12: with LIVE13CLI_APP set, another running Live version is not taken for it.
func TestRestartMatchesLIVE13CLIApp(t *testing.T) {
	f := &fakeLiveApp{running: true} // "/Applications/Live Test.app" runs
	f.install(t)
	fakeApp := liveApp
	liveApp = func(want string) string {
		if app := fakeApp(want); want == "" || app == want {
			return app
		}
		return ""
	}
	t.Setenv("LIVE13CLI_APP", "/Applications/Ableton Live 13.app")
	var out, errb bytes.Buffer
	if code := runRestart([]string{"restart"}, &out, &errb); code != exitOK {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	if f.quitting || len(f.opened) != 1 || f.opened[0] != "/Applications/Ableton Live 13.app" {
		t.Errorf("want no quit of the other Live and a launch of the target: %+v", f)
	}
}
