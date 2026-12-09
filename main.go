// live13cli: command line for the Live13CLI Remote Script in Ableton Live 13.
// See README.md.
package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// Exit codes.
const (
	exitOK        = 0
	exitTransport = 1
	exitUsage     = 2
	exitLive      = 3
)

func sockPath() string {
	if p := os.Getenv("LIVE13CLI_SOCK"); p != "" {
		return p
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, "Library", "Application Support", "live13cli", "live.sock")
}

// checkSockOwner refuses a path that is not a socket owned by the current user, so a
// request never goes to a socket another user planted.
func checkSockOwner(sock string) error {
	fi, err := os.Lstat(sock)
	if err != nil {
		return fmt.Errorf("no Live13CLI socket at %s (is Live running with the Live13CLI control surface selected?): %w", sock, err)
	}
	if fi.Mode()&os.ModeSocket == 0 {
		return fmt.Errorf("%s is not a socket; refusing to connect", sock)
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok && int(st.Uid) != os.Getuid() {
		return fmt.Errorf("%s is owned by uid %d, not by you (uid %d); refusing to connect", sock, st.Uid, os.Getuid())
	}
	return nil
}

func send(sock string, req map[string]any) (map[string]any, error) {
	if err := checkSockOwner(sock); err != nil {
		return nil, err
	}
	conn, err := net.DialTimeout("unix", sock, 2*time.Second)
	if err != nil {
		return nil, fmt.Errorf("no Live13CLI socket at %s (is Live running with the Live13CLI control surface selected?): %w", sock, err)
	}
	defer conn.Close()
	wait := 10.0
	if t, ok := req["timeout"].(float64); ok {
		wait = t
	}
	conn.SetDeadline(time.Now().Add(time.Duration(wait+5) * time.Second))
	line, _ := json.Marshal(req)
	if _, err := conn.Write(append(line, '\n')); err != nil {
		return nil, err
	}
	resp, err := bufio.NewReaderSize(conn, 1<<20).ReadBytes('\n')
	if errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("Live13CLI closed the connection without a reply; see %s", filepath.Join(filepath.Dir(sock), "errors.log"))
	}
	if err != nil {
		return nil, err
	}
	var out map[string]any
	if err := json.Unmarshal(resp, &out); err != nil {
		return nil, fmt.Errorf("bad reply: %w", err)
	}
	return out, nil
}

// version is the release of the CLI and the Remote Script (handlers.py VERSION).
const version = "0.6.0"

// readOnly commands change nothing in Live, so a dropped connection can be retried.
var readOnly = map[string]bool{"ping": true, "get": true, "children": true, "info": true, "survey": true, "browse": true, "search": true}

// readyWait is how long to wait for Live to bring the script back after a restart.
var readyWait = 15 * time.Second

// sendRetrying sends once, and once more after the script comes back when Live was
// restarting it: always for a "restarting" reply (nothing ran), and for a dropped
// connection only on read-only commands (a write might already have run).
func sendRetrying(sock string, req map[string]any, stderr io.Writer) (map[string]any, error) {
	out, err := send(sock, req)
	cmd, _ := req["cmd"].(string)
	retry := false
	switch {
	case err == nil:
		retry = out["error"] == "restarting"
	case readOnly[cmd]:
		retry = true
	}
	if !retry {
		return out, err
	}
	fmt.Fprintln(stderr, "live13cli: Live is restarting the script; waiting for it")
	deadline := time.Now().Add(readyWait)
	for time.Now().Before(deadline) {
		time.Sleep(250 * time.Millisecond)
		if c, derr := net.DialTimeout("unix", sock, 500*time.Millisecond); derr == nil {
			c.Close()
			out2, err2 := send(sock, req)
			if err2 == nil && out2["error"] == "restarting" {
				continue
			}
			return out2, err2
		}
	}
	return out, err
}

func run(argv []string, stdout, stderr io.Writer) int {
	if len(argv) == 0 || argv[0] == "help" || argv[0] == "-h" || argv[0] == "--help" {
		fmt.Fprintln(stderr, usageText)
		if len(argv) == 0 {
			return exitUsage
		}
		return exitOK
	}
	if len(argv) == 2 && argv[0] == "batch" && argv[1] == "-" {
		data, err := io.ReadAll(os.Stdin)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return exitUsage
		}
		argv = []string{"batch", string(data)}
	}
	if argv[0] == "version" {
		fmt.Fprintln(stdout, "live13cli "+version)
		return exitOK
	}
	if argv[0] == "log" {
		return runLog(argv, stdout, stderr)
	}
	if argv[0] == "restart" {
		return runRestart(argv, stdout, stderr)
	}
	if argv[0] == "check-device" {
		return runCheckDevice(argv, stdout, stderr)
	}
	if argv[0] == "watch" || argv[0] == "wait" {
		o, err := buildWatch(argv)
		if err != nil {
			fmt.Fprintln(stderr, "live13cli:", err)
			return exitUsage
		}
		return runWatch(o, stdout, stderr)
	}
	req, err := buildRequest(argv)
	if err != nil {
		var ue usageError
		if errors.As(err, &ue) {
			fmt.Fprintln(stderr, "live13cli:", ue.msg)
			fmt.Fprintln(stderr, "run 'live13cli help' for usage")
			return exitUsage
		}
		fmt.Fprintln(stderr, err)
		return exitUsage
	}
	out, err := sendRetrying(sockPath(), req, stderr)
	if err != nil {
		fmt.Fprintln(stderr, err)
		if k, ok := req["key"].(string); ok {
			fmt.Fprintf(stderr, "live13cli: this change may have run; repeating it with --key %s is safe until Live restarts the script\n", k)
		}
		return exitTransport
	}
	if r, _ := out["replayed"].(bool); r {
		fmt.Fprintln(stderr, "live13cli: already run with this key; showing the first reply")
	}
	if ws, ok := out["warnings"].([]any); ok {
		for _, w := range ws {
			fmt.Fprintln(stderr, "live warning:", w)
		}
	}
	if req["cmd"] == "search" {
		return runSearch(req, out, stdout, stderr)
	}
	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	if ok, _ := out["ok"].(bool); !ok {
		enc.Encode(out)
		return exitLive
	}
	enc.Encode(out["result"])
	return exitOK
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// runSearch prints matches as JSON lines and keeps asking for the next chunk.
func runSearch(req map[string]any, out map[string]any, stdout, stderr io.Writer) int {
	enc := json.NewEncoder(stdout)
	enc.SetEscapeHTML(false)
	// A continuation token lives in one script instance. If Live restarts the script
	// mid-search, the search starts again from the first request once the script is
	// back, and matches already printed (same uri) are skipped.
	printed := map[string]bool{}
	restarted := false
	for {
		if ok, _ := out["ok"].(bool); !ok {
			enc.Encode(out)
			return exitLive
		}
		res, _ := out["result"].(map[string]any)
		ms, _ := res["matches"].([]any)
		for _, m := range ms {
			if mm, ok := m.(map[string]any); ok {
				if u, _ := mm["uri"].(string); u != "" {
					if printed[u] {
						continue
					}
					printed[u] = true
				}
			}
			enc.Encode(m)
		}
		tok, more := res["token"].(string)
		if !more {
			fmt.Fprintf(stderr, "live13cli: searched %v items\n", res["visited"])
			return exitOK
		}
		next := map[string]any{"cmd": "search", "args": map[string]any{"token": tok}}
		var err error
		out, err = send(sockPath(), next)
		if (err != nil || out["error"] == "restarting") && !restarted {
			restarted = true
			fmt.Fprintln(stderr, "live13cli: Live restarted the script mid-search; searching again")
			out, err = sendRetrying(sockPath(), req, stderr)
		}
		if err != nil {
			fmt.Fprintln(stderr, err)
			return exitTransport
		}
	}
}
