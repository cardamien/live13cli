package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"time"
)

const exitTimeout = 4

// watchOpts are the command-line options of watch and wait that stay in the CLI.
type watchOpts struct {
	req     map[string]any
	count   int           // watch: stop after this many change events (0 = no limit)
	dur     time.Duration // watch: stop after this long (0 = no limit)
	isWait  bool          // wait: stop at the first value that matches
	op      string        // wait: eq ne gt ge lt le
	want    any           // wait: value to compare with
	timeout time.Duration // wait: give up after this long
}

// buildWatch parses: watch <path...> --prop P[,Q|*] [--every MS] [--count N] [--for S]
//
//	wait  <path...> --prop P --value V [--op eq|ne|gt|ge|lt|le] [--timeout S]
func buildWatch(argv []string) (*watchOpts, error) {
	cmd := argv[0]
	o := &watchOpts{isWait: cmd == "wait", op: "eq", timeout: 10 * time.Second}
	var path []string
	flags := map[string]string{}
	allowed := map[string]bool{"prop": true, "every": true}
	if o.isWait {
		allowed["value"], allowed["op"], allowed["timeout"] = true, true, true
	} else {
		allowed["count"], allowed["for"] = true, true
	}
	for i := 1; i < len(argv); i++ {
		w := argv[i]
		if strings.HasPrefix(w, "--") {
			name := strings.TrimPrefix(w, "--")
			if !allowed[name] {
				return nil, usageError{fmt.Sprintf("%s does not take %s", cmd, w)}
			}
			if i+1 >= len(argv) {
				return nil, usageError{w + " needs a value"}
			}
			flags[name] = argv[i+1]
			i++
			continue
		}
		path = append(path, w)
	}
	if len(path) == 0 {
		return nil, usageError{cmd + " needs a path"}
	}
	prop, ok := flags["prop"]
	if !ok || prop == "" {
		return nil, usageError{cmd + " needs --prop"}
	}
	var subs []any
	for _, p := range strings.Split(prop, ",") {
		subs = append(subs, map[string]any{"path": strings.Join(path, " "), "prop": strings.TrimSpace(p)})
	}
	args := map[string]any{"subs": subs}
	if e, ok := flags["every"]; ok {
		ms, err := strconv.ParseFloat(e, 64)
		if err != nil || ms < 0 {
			return nil, usageError{"--every needs milliseconds"}
		}
		args["every"] = ms
	}
	if c, ok := flags["count"]; ok {
		n, err := strconv.Atoi(c)
		if err != nil || n <= 0 {
			return nil, usageError{"--count needs a positive number"}
		}
		o.count = n
	}
	if f, ok := flags["for"]; ok {
		secs, err := strconv.ParseFloat(f, 64)
		if err != nil || secs <= 0 {
			return nil, usageError{"--for needs seconds"}
		}
		o.dur = time.Duration(secs * float64(time.Second))
	}
	if o.isWait {
		if strings.Contains(prop, ",") || prop == "*" {
			return nil, usageError{"wait takes one --prop"}
		}
		v, ok := flags["value"]
		if !ok {
			return nil, usageError{"wait needs --value"}
		}
		o.want = parseValue(v)
		if op, ok := flags["op"]; ok {
			switch op {
			case "eq", "ne", "gt", "ge", "lt", "le":
				o.op = op
			default:
				return nil, usageError{"--op is one of eq ne gt ge lt le"}
			}
		}
		if t, ok := flags["timeout"]; ok {
			secs, err := strconv.ParseFloat(t, 64)
			if err != nil || secs <= 0 {
				return nil, usageError{"--timeout needs seconds"}
			}
			o.timeout = time.Duration(secs * float64(time.Second))
		}
	}
	o.req = map[string]any{"cmd": "watch", "args": args}
	return o, nil
}

// matches compares a watched value with the wanted one. Numbers compare as numbers;
// objects match on their id or name; everything else on equality of the JSON text.
func matches(op string, got, want any) bool {
	if g, ok := got.(map[string]any); ok {
		if _, isNum := want.(float64); isNum {
			got = g["id"]
		} else {
			got = g["name"]
		}
	}
	gf, gok := got.(float64)
	wf, wok := want.(float64)
	if gok && wok {
		switch op {
		case "eq":
			return gf == wf
		case "ne":
			return gf != wf
		case "gt":
			return gf > wf
		case "ge":
			return gf >= wf
		case "lt":
			return gf < wf
		case "le":
			return gf <= wf
		}
	}
	gj, _ := json.Marshal(got)
	wj, _ := json.Marshal(want)
	switch op {
	case "eq":
		return string(gj) == string(wj)
	case "ne":
		return string(gj) != string(wj)
	}
	return false
}

// runWatch streams events. It resubscribes when Live restarts the script.
func runWatch(o *watchOpts, stdout, stderr io.Writer) int {
	enc := json.NewEncoder(stdout)
	enc.SetEscapeHTML(false)
	start := time.Now()
	var deadline time.Time
	if o.isWait {
		deadline = start.Add(o.timeout)
	} else if o.dur > 0 {
		deadline = start.Add(o.dur)
	}
	// One Ctrl-C handler for the whole run: it closes whichever connection is current
	// (a handler per connection would close an old one after a resubscribe).
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt)
	defer signal.Stop(sig)
	stop := make(chan struct{})
	var mu sync.Mutex
	var current net.Conn
	go func() {
		if _, ok := <-sig; !ok {
			return
		}
		mu.Lock()
		close(stop)
		if current != nil {
			current.Close()
		}
		mu.Unlock()
	}()
	stopped := func() bool {
		select {
		case <-stop:
			return true
		default:
			return false
		}
	}
	changes := 0
	sock := sockPath()
	first := true
	for {
		var conn net.Conn
		err := checkSockOwner(sock)
		if err == nil {
			conn, err = net.DialTimeout("unix", sock, 2*time.Second)
		}
		if err != nil {
			if first {
				fmt.Fprintf(stderr, "no Live13CLI socket at %s: %v\n", sock, err)
				return exitTransport
			}
			if !deadline.IsZero() && time.Now().After(deadline) {
				return timeoutExit(o)
			}
			if stopped() {
				return exitOK
			}
			time.Sleep(250 * time.Millisecond)
			continue
		}
		mu.Lock()
		if stopped() {
			mu.Unlock()
			conn.Close()
			return exitOK
		}
		current = conn
		mu.Unlock()
		line, _ := json.Marshal(o.req)
		conn.Write(append(line, '\n'))
		r := bufio.NewReaderSize(conn, 1<<20)
		code, done := func() (int, bool) {
			defer conn.Close()
			for {
				if !deadline.IsZero() {
					conn.SetReadDeadline(deadline)
				} else {
					conn.SetReadDeadline(time.Time{})
				}
				b, err := r.ReadBytes('\n')
				if err != nil {
					if ne, ok := err.(net.Error); ok && ne.Timeout() {
						return timeoutExit(o), true
					}
					if stopped() {
						return exitOK, true
					}
					return 0, false // dropped: resubscribe
				}
				var m map[string]any
				if json.Unmarshal(b, &m) != nil {
					continue
				}
				if _, isReply := m["ok"]; isReply {
					if ok, _ := m["ok"].(bool); !ok {
						if m["error"] == "restarting" {
							return 0, false
						}
						enc.Encode(m)
						return exitLive, true
					}
					res, _ := m["result"].(map[string]any)
					subs, _ := res["watching"].([]any)
					for _, s := range subs {
						sm, _ := s.(map[string]any)
						ev := map[string]any{"event": "initial", "sub": sm["sub"], "path": sm["path"], "prop": sm["prop"], "value": sm["value"]}
						if o.isWait {
							if matches(o.op, sm["value"], o.want) {
								enc.Encode(ev)
								return exitOK, true
							}
							continue
						}
						enc.Encode(ev)
					}
					if !first && !o.isWait {
						enc.Encode(map[string]any{"event": "resubscribed"})
					}
					continue
				}
				if o.isWait {
					if m["event"] == "change" && matches(o.op, m["value"], o.want) {
						enc.Encode(m)
						return exitOK, true
					}
					if m["event"] == "gone" {
						enc.Encode(m)
						return exitLive, true
					}
					continue
				}
				enc.Encode(m)
				if m["event"] == "change" {
					changes++
					if o.count > 0 && changes >= o.count {
						return exitOK, true
					}
				}
			}
		}()
		if done {
			return code
		}
		if stopped() {
			return exitOK
		}
		first = false
		fmt.Fprintln(stderr, "live13cli: Live restarted the script; resubscribing")
		time.Sleep(250 * time.Millisecond)
	}
}

func timeoutExit(o *watchOpts) int {
	if o.isWait {
		fmt.Fprintf(os.Stderr, "live13cli: no matching value within %s\n", o.timeout)
		return exitTimeout
	}
	return exitOK // watch --for: the time is up
}
