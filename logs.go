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
	"time"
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
	// Stat each once: a log that vanishes or cannot be read is skipped, and the sort
	// compares fixed times even while Live writes to its log.
	type logFile struct {
		path string
		mod  time.Time
	}
	var logs []logFile
	for _, m := range matches {
		if fi, err := os.Stat(m); err == nil {
			logs = append(logs, logFile{m, fi.ModTime()})
		}
	}
	if len(logs) == 0 {
		return "", fmt.Errorf("no readable Live Log.txt under ~/Library/Preferences/Ableton")
	}
	sort.SliceStable(logs, func(i, j int) bool { return logs[i].mod.After(logs[j].mod) })
	return logs[0].path, nil
}

// logLines returns all lines of the log (Live's log is a few MB at most).
func logLines(path string) ([]string, error) {
	var out []string
	_, err := scanLines(path, 0, func(l string) { out = append(out, l) })
	return out, err
}

// scanLines streams the log: fn gets each line from index from on (fn nil: count only).
// It returns the number of lines. Lines before from are never kept.
func scanLines(path string, from int, fn func(string)) (int, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 1<<24)
	n := 0
	for sc.Scan() {
		if fn != nil && n >= from {
			fn(sc.Text())
		}
		n++
	}
	return n, sc.Err()
}

// linesSince returns the lines from index n on. A log shorter than n was started
// again (Live restarted): then it returns all of it.
func linesSince(path string, n int) ([]string, error) {
	var out []string
	total, err := scanLines(path, n, func(l string) { out = append(out, l) })
	if err != nil || n <= total {
		return out, err
	}
	return logLines(path)
}

// checkReadable fails as reading the log would (missing, or a folder), reading one byte.
func checkReadable(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := f.Read(make([]byte, 1)); err != nil && err != io.EOF {
		return err
	}
	return nil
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
	// Read only what each subcommand needs; an unreadable log still exits 1 first.
	if err := checkReadable(path); err != nil {
		fmt.Fprintln(stderr, err)
		return exitTransport
	}
	fail := func(err error) int { fmt.Fprintln(stderr, err); return exitTransport }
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
		n, err := scanLines(path, 0, nil)
		if err != nil {
			return fail(err)
		}
		fmt.Fprintln(stdout, n)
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
		lines, err := linesSince(path, n) // a rotated log (Live restarted): all of it
		if err != nil {
			return fail(err)
		}
		ps := pick(lines)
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
		lines, err := logLines(path)
		if err != nil {
			return fail(err)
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
