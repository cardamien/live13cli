package main

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"
)

// Replaced in tests.
var (
	// liveApp returns the .app path of the running Live ("" when none runs).
	liveApp = func() string {
		out, _ := exec.Command("pgrep", "-fl", `\.app/Contents/MacOS/Live$`).Output()
		for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			if i := strings.Index(line, "/Contents/MacOS/Live"); i > 0 {
				if j := strings.Index(line, " /"); j >= 0 && j < i {
					return line[j+1 : i]
				}
			}
		}
		return ""
	}
	quitLive = func(app string) error {
		// ignoring application responses: the quit is answered only after any Save dialog closes.
		script := fmt.Sprintf(`ignoring application responses
tell application %q to quit
end ignoring`, app)
		return exec.Command("osascript", "-e", script).Run()
	}
	openLive = func(app string) error {
		out, err := exec.Command("open", "-g", "-a", app).CombinedOutput()
		if err != nil {
			return fmt.Errorf("%v %s", err, strings.TrimSpace(string(out)))
		}
		return nil
	}
	liveRequest       = func(req map[string]any) (map[string]any, error) { return send(sockPath(), req) }
	restartQuitWait   = 60 * time.Second
	restartLaunchWait = 120 * time.Second
	restartPoll       = 500 * time.Millisecond
)

func liveResult(req map[string]any) (any, bool) {
	out, err := liveRequest(req)
	if err != nil {
		return nil, false
	}
	ok, _ := out["ok"].(bool)
	return out["result"], ok
}

func runRestart(argv []string, stdout, stderr io.Writer) int {
	force, discard := false, false
	for _, a := range argv[1:] {
		switch a {
		case "--force":
			force = true
		case "--discard":
			discard = true
		default:
			fmt.Fprintln(stderr, "live13cli: restart takes only --force and --discard")
			return exitUsage
		}
	}
	app := liveApp()
	running := app != ""
	if a := os.Getenv("LIVE13CLI_APP"); a != "" {
		app = a
	} else if app == "" {
		fmt.Fprintln(stderr, "live13cli: Live is not running, so there is no app to start; set LIVE13CLI_APP to its .app path")
		return exitUsage
	}
	start := time.Now()
	if running {
		if !force {
			w, ok := liveResult(map[string]any{"cmd": "watching"})
			if !ok {
				fmt.Fprintln(stderr, "live13cli: refused: Live runs but the script does not answer, so other clients cannot be checked; --force skips the check")
				return exitUsage
			}
			if l, _ := w.([]any); len(l) > 0 {
				fmt.Fprintf(stderr, "live13cli: refused: %d watch(es) from other live13cli clients are open, and a quit would end them:\n", len(l))
				for _, s := range l {
					m, _ := s.(map[string]any)
					fmt.Fprintf(stderr, "  %v %v\n", m["path"], m["prop"])
				}
				fmt.Fprintln(stderr, "ask before --force")
				return exitUsage
			}
		}
		if err := quitLive(app); err != nil {
			fmt.Fprintln(stderr, "live13cli: quit not sent:", err)
			return exitTransport
		}
		deadline := time.Now().Add(restartQuitWait)
		for liveApp() != "" {
			if time.Now().After(deadline) {
				fmt.Fprintln(stderr, "live13cli: Live did not quit within 60 s; left as it is")
				return exitTransport
			}
			if msg, ok := liveResult(map[string]any{"cmd": "get", "args": map[string]any{"path": "live_app", "prop": "current_dialog_message"}}); ok {
				if s, _ := msg.(string); s != "" {
					if !strings.HasPrefix(s, "Save changes") {
						fmt.Fprintf(stderr, "live13cli: Live shows a dialog this command does not answer: %q; left as it is\n", s)
						return exitTransport
					}
					button := 1 // Cancel; buttons count from the left: 0 Don't Save, 1 Cancel, 2 Save
					if discard {
						button = 0
					}
					liveRequest(map[string]any{"cmd": "call", "args": map[string]any{"path": "live_app", "fn": "press_current_dialog_button", "args": []any{button}}})
					if !discard {
						fmt.Fprintln(stderr, "live13cli: refused: the set has unsaved changes; quit cancelled. Save it, or pass --discard to drop them")
						return exitUsage
					}
				}
			}
			time.Sleep(restartPoll)
		}
	}
	quit := time.Since(start)
	if err := openLive(app); err != nil {
		fmt.Fprintln(stderr, "live13cli: relaunch failed:", err)
		return exitTransport
	}
	deadline := time.Now().Add(restartLaunchWait)
	for {
		if _, ok := liveResult(map[string]any{"cmd": "ping"}); ok {
			break
		}
		if time.Now().After(deadline) {
			fmt.Fprintln(stderr, "live13cli: Live relaunched but the script did not answer within 120 s (a dialog at start, or no Live13CLI control surface)")
			return exitTransport
		}
		time.Sleep(restartPoll)
	}
	fmt.Fprintf(stdout, "restarted: quit %.1f s, relaunch to script %.1f s\n", quit.Seconds(), (time.Since(start) - quit).Seconds())
	return exitOK
}
