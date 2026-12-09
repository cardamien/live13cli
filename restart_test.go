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
	liveApp = func() string {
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
