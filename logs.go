package main

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
)

// Live writes ~/Library/Preferences/Ableton/Live <version>/Log.txt. The newest
// one (by modification time) is the running Live's; LIVE13CLI_LOG overrides it.
func liveLogPath() (string, error) {
	if p := os.Getenv("LIVE13CLI_LOG"); p != "" {
		return p, nil
	}
	home, _ := os.UserHomeDir()
	matches, _ := filepath.Glob(filepath.Join(home, "Library", "Preferences", "Ableton", "Live *", "Log.txt"))
	if len(matches) == 0 {
		return "", fmt.Errorf("no Live Log.txt under ~/Library/Preferences/Ableton")
	}
	sort.Slice(matches, func(i, j int) bool {
		a, _ := os.Stat(matches[i])
		b, _ := os.Stat(matches[j])
		return a.ModTime().After(b.ModTime())
	})
	return matches[0], nil
}

// logLines returns all lines of the log (Live's log is a few MB at most).
func logLines(path string) ([]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<24)
	for sc.Scan() {
		out = append(out, sc.Text())
	}
	return out, sc.Err()
}

// A line counts as a problem when it is an error or warning, a message from Max,
// or from MxDCore (Max for Live's bridge). Memory reports never count.
var (
	problemRe = regexp.MustCompile(`(?i)(: error: |: warning: |Message from Max|MxDCore|RemoteScriptError|Traceback|Exception)`)
	ignoreRe  = regexp.MustCompile(`MemoryUsage`)
)

// stackRe matches the frame lines Live writes after an exception; they are
// folded into one "(N stack-trace lines)" entry.
var stackRe = regexp.MustCompile(`Exception: (0x[0-9a-f]+:0x|=== (Begin|End) stack trace|Stack trace format)`)

func problems(lines []string) []string {
	var out []string
	stack := 0
	flush := func() {
		if stack > 0 {
			out = append(out, fmt.Sprintf("(%d stack-trace lines)", stack))
			stack = 0
		}
	}
	for _, l := range lines {
		if stackRe.MatchString(l) {
			stack++
			continue
		}
		if problemRe.MatchString(l) && !ignoreRe.MatchString(l) {
			flush()
			out = append(out, l)
		}
	}
	flush()
	return out
}

// runLog: log mark | log since N [--all] | log tail [N] [--all]
func runLog(argv []string, stdout, stderr io.Writer) int {
	path, err := liveLogPath()
	if err != nil {
		fmt.Fprintln(stderr, err)
		return exitTransport
	}
	lines, err := logLines(path)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return exitTransport
	}
	all := false
	var rest []string
	for _, a := range argv[1:] {
		if a == "--all" {
			all = true
			continue
		}
		rest = append(rest, a)
	}
	pick := func(ls []string) []string {
		if all {
			return ls
		}
		return problems(ls)
	}
	if len(rest) == 0 {
		fmt.Fprintln(stderr, "usage: live13cli log mark | log since N [--all] | log tail [N] [--all]")
		return exitUsage
	}
	switch rest[0] {
	case "mark":
		fmt.Fprintln(stdout, len(lines))
		return exitOK
	case "since":
		if len(rest) != 2 {
			fmt.Fprintln(stderr, "log since needs the number from log mark")
			return exitUsage
		}
		n, err := strconv.Atoi(rest[1])
		if err != nil || n < 0 {
			fmt.Fprintln(stderr, "log since needs the number from log mark")
			return exitUsage
		}
		if n > len(lines) {
			n = 0 // the log was rotated (Live restarted): show everything
		}
		ps := pick(lines[n:])
		for _, l := range ps {
			fmt.Fprintln(stdout, l)
		}
		if !all && len(ps) > 0 {
			return exitLive // problems found
		}
		return exitOK
	case "tail":
		n := 50
		if len(rest) > 1 {
			if v, err := strconv.Atoi(rest[1]); err == nil && v > 0 {
				n = v
			}
		}
		ps := pick(lines)
		if len(ps) > n {
			ps = ps[len(ps)-n:]
		}
		for _, l := range ps {
			fmt.Fprintln(stdout, l)
		}
		return exitOK
	case "path":
		fmt.Fprintln(stdout, path)
		return exitOK
	}
	fmt.Fprintln(stderr, "usage: live13cli log mark | log since N [--all] | log tail [N] [--all] | log path")
	return exitUsage
}
