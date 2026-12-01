package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"terva.sh/terva/packages/agent/config"
	"terva.sh/terva/packages/agent/tools"
	"terva.sh/terva/packages/i18n"
	"terva.sh/terva/packages/privfs"
	"terva.sh/terva/packages/session"
)

// sessionOut is where `terva session inspect` and `export` print. A test
// swaps it to read the output.
var sessionOut io.Writer = os.Stdout

// sessionCmdVersion is the terva version that Run passes in. The export
// manifest records it.
var sessionCmdVersion string

// looksLikeTranscriptPath tells a path from an id. An id never holds a
// separator, and a transcript file ends in .jsonl or is a sub-agent's
// session.json.
func looksLikeTranscriptPath(arg string) bool {
	return strings.ContainsAny(arg, `/\`) || strings.HasSuffix(arg, ".jsonl") || strings.HasSuffix(arg, ".json")
}

// runSessionInspect prints what the session_inspect tool prints for the same
// arguments.
//
// 🔑 It calls the tool itself (tools.InspectSession). A remote diagnosis can
// then run `ssh host terva session inspect ID`: the command names an id and no
// path, so terva stays the only reader of its own transcripts, with the
// tool's redaction and bounds (TKT-01M8HW5BD).
func runSessionInspect(args []string) error {
	var a tools.SessionInspectArgs
	var target string
	intFlag := func(name, v string) (int, error) {
		n, err := strconv.Atoi(v)
		if err != nil {
			return 0, i18n.Errorf("%s wants a whole number, not %q", name, v)
		}
		return n, nil
	}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		name, val, hasVal := strings.Cut(arg, "=")
		next := func() (string, error) {
			if hasVal {
				return val, nil
			}
			if i+1 >= len(args) {
				return "", i18n.Errorf("%s needs a value", name)
			}
			i++
			return args[i], nil
		}
		var err error
		switch name {
		case "-h", "--help":
			printSessionHelp()
			return nil
		case "--stats":
			a.Stats = true
		case "--failures-only":
			a.FailuresOnly = true
		case "--kinds":
			var v string
			if v, err = next(); err == nil {
				for _, k := range strings.Split(v, ",") {
					if k = strings.TrimSpace(k); k != "" {
						a.EventKinds = append(a.EventKinds, k)
					}
				}
			}
		case "--tool":
			a.ToolName, err = next()
		case "--limit", "--cursor", "--expand", "--text-offset":
			var v string
			var n int
			if v, err = next(); err == nil {
				if n, err = intFlag(name, v); err == nil {
					switch name {
					case "--limit":
						a.Limit = n
					case "--cursor":
						a.Cursor = n
					case "--expand":
						a.Expand = n
					default:
						a.TextOffset = n
					}
				}
			}
		default:
			if strings.HasPrefix(arg, "-") && !isNegativeNumber(arg) {
				printSessionHelp()
				return i18n.Errorf("unknown flag for `session inspect`: %s", arg)
			}
			if target != "" {
				printSessionHelp()
				return i18n.Errorf("`session inspect` takes one session, not %q and %q", target, arg)
			}
			target = arg
		}
		if err != nil {
			printSessionHelp()
			return err
		}
	}
	if target == "" {
		printSessionHelp()
		return i18n.Errorf("name a session id, a sub-agent id, or a transcript path")
	}
	if looksLikeTranscriptPath(target) {
		a.Path = target
	} else {
		a.SessionID = target
	}
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	text, isErr, err := tools.InspectSession(context.Background(), config.TervaHome(), cwd, a)
	if err != nil {
		return err
	}
	if isErr {
		return errors.New(strings.TrimSpace(text))
	}
	_, err = fmt.Fprintln(sessionOut, strings.TrimRight(text, "\n"))
	return err
}

func isNegativeNumber(s string) bool {
	_, err := strconv.Atoi(s)
	return err == nil && strings.HasPrefix(s, "-")
}

// exportManifest is the record `terva session export` writes beside the copy.
type exportManifest struct {
	Source   string    `json:"source"`
	ID       string    `json:"id"`
	Kind     string    `json:"kind"`
	Host     string    `json:"host"`
	Version  string    `json:"terva_version"`
	CopiedAt time.Time `json:"copied_at"`
	Files    []string  `json:"files"`
	Skipped  []string  `json:"skipped,omitempty"`
}

const exportManifestName = "export-manifest.json"

// runSessionExport copies a session, or a sub-agent's state directory, into a
// directory a person can carry off the host.
//
// It copies regular files only. A sub-agent's directory can hold its inbox
// socket, and scp refused that socket on brokkr on 2026-11-28. Lock files stay
// behind too, because a lock on the copy means nothing and can confuse a
// reader. Every skipped name goes in the manifest with its reason.
func runSessionExport(args []string) error {
	var pos []string
	for _, arg := range args {
		switch {
		case arg == "-h" || arg == "--help":
			printSessionHelp()
			return nil
		case strings.HasPrefix(arg, "-"):
			printSessionHelp()
			return i18n.Errorf("unknown flag for `session export`: %s", arg)
		default:
			pos = append(pos, arg)
		}
	}
	if len(pos) != 2 {
		printSessionHelp()
		return i18n.Errorf("`session export` takes a session and a destination directory")
	}
	// 🔑 Export copies transcripts unredacted, so it is off until the user
	// layer turns it on. A project config cannot, because a cloned repository
	// must not let an agent with bash move raw transcripts into its workspace.
	if !config.SessionExportEnabled() {
		return i18n.Errorf("`session export` is off. It copies transcripts unredacted, so turn it on yourself: set \"session_export_enabled\": true in %s. `terva session inspect` needs no setting", filepath.Join(config.TervaHome(), "config.json"))
	}
	target, dest := pos[0], pos[1]
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}

	var transcript, id, kind string
	var sources []string
	if looksLikeTranscriptPath(target) {
		transcript = target
		if !filepath.IsAbs(transcript) {
			transcript = filepath.Join(cwd, transcript)
		}
		id, kind = session.SessionIDFromPath(transcript), "session"
		// A sub-agent's transcript is session.json inside its own state
		// directory (swarm.AgentSessionPath), and the directory carries its
		// id. A project transcript is a .jsonl file. By path or by id, a
		// sub-agent then exports the same evidence.
		if filepath.Base(transcript) == "session.json" {
			id, kind = filepath.Base(filepath.Dir(transcript)), "sub-agent"
		}
	} else {
		p, child, err := tools.ResolveSessionID(config.TervaHome(), cwd, target)
		if err != nil {
			return err
		}
		transcript, id, kind = p, target, "session"
		if child {
			kind = "sub-agent"
		}
	}
	if kind == "sub-agent" {
		entries, err := os.ReadDir(filepath.Dir(transcript))
		if err != nil {
			return err
		}
		for _, e := range entries {
			sources = append(sources, filepath.Join(filepath.Dir(transcript), e.Name()))
		}
	} else {
		sources = append([]string{transcript}, session.SessionSidecarPaths(transcript)...)
	}
	if _, err := os.Lstat(transcript); err != nil {
		return i18n.Errorf("cannot read %s: %v", transcript, err)
	}
	// 🔑 The source must lie inside the terva home whose config turned export
	// on, after symlinks. TERVA_HOME comes from the environment, so without
	// this an agent could point it at a directory with its own config and
	// then name the real transcript, or plant a symlink to it.
	if err := insideTervaHome(filepath.Dir(transcript)); err != nil {
		return err
	}

	out := filepath.Join(dest, id)
	if _, err := os.Lstat(out); err == nil {
		return i18n.Errorf("%s already exists; pick another destination", out)
	}
	if err := privfs.MkdirAll(out); err != nil {
		return err
	}
	locks := map[string]bool{}
	for _, p := range session.SessionLockArtifactPaths(transcript) {
		locks[p] = true
	}
	host, _ := os.Hostname()
	m := exportManifest{Source: transcript, ID: id, Kind: kind, Host: host, Version: sessionCmdVersion, CopiedAt: time.Now().UTC()}
	for _, src := range sources {
		name := filepath.Base(src)
		info, err := os.Lstat(src)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue // an absent sidecar is the ordinary case
			}
			m.Skipped = append(m.Skipped, name+": "+err.Error())
			continue
		}
		switch {
		case locks[src] || strings.HasSuffix(name, ".lock") || strings.HasSuffix(name, ".lock.json"):
			m.Skipped = append(m.Skipped, name+": lock file")
			continue
		case !info.Mode().IsRegular():
			m.Skipped = append(m.Skipped, name+": "+exportKind(info.Mode()))
			continue
		}
		if err := copyRegular(src, info, filepath.Join(out, name)); err != nil {
			return err
		}
		m.Files = append(m.Files, name)
	}
	sort.Strings(m.Files)
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	if err := privfs.WriteFile(filepath.Join(out, exportManifestName), append(b, '\n')); err != nil {
		return err
	}
	fmt.Fprintln(sessionOut, i18n.T("copied %d file(s) of %s to %s, unredacted (session_export_enabled is on)", len(m.Files), id, out))
	for _, s := range m.Skipped {
		fmt.Fprintln(sessionOut, i18n.T("  left out %s", s))
	}
	return nil
}

// insideTervaHome refuses a directory that does not resolve under the terva
// home. Both sides go through EvalSymlinks, so a link out of the home fails.
func insideTervaHome(dir string) error {
	home, err := filepath.EvalSymlinks(config.TervaHome())
	if err != nil {
		return i18n.Errorf("cannot resolve the terva home: %v", err)
	}
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return i18n.Errorf("cannot resolve %s: %v", dir, err)
	}
	rel, err := filepath.Rel(home, real)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return i18n.Errorf("`session export` copies only from the terva home (%s), and %s is outside it; copy a file from elsewhere with cp", home, dir)
	}
	return nil
}

func exportKind(m fs.FileMode) string {
	switch {
	case m&fs.ModeSocket != 0:
		return "socket"
	case m&fs.ModeSymlink != 0:
		return "symlink"
	case m&fs.ModeNamedPipe != 0:
		return "named pipe"
	case m.IsDir():
		return "directory"
	default:
		return "not a regular file"
	}
}

// copyRegular copies one regular file. The copy is user-private, like the
// transcript it came from, and it never replaces a file that exists.
//
// 🔑 seen is the Lstat the caller classified. os.Open follows a symlink, so
// an entry swapped for a link between the two calls would copy the link's
// target. The opened file must be the same regular file the caller saw.
func copyRegular(src string, seen fs.FileInfo, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	got, err := in.Stat()
	if err != nil {
		return err
	}
	if !got.Mode().IsRegular() || !os.SameFile(seen, got) {
		return i18n.Errorf("%s changed while the export read it; run the export again", src)
	}
	out, err := privfs.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}
