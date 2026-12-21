package agent

import (
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"terva.sh/terva/packages/agent/config"
	"terva.sh/terva/packages/agent/swarm"
)

// reportState prints how much disk terva state takes, and the files that
// grew past the size where terva warns (docs/resource-limits.md, "What terva
// writes"). Each line names the command or the action that frees it.
//
// 🔑 It deletes nothing and reads no log or transcript. A size comes from
// the directory walk's file info, and an agent's id and task come from its
// small meta.json. A 2.47 GB log is the case this section exists to show,
// and a report that read it would cost what the report warns about.
func reportState(w io.Writer) {
	home := config.TervaHome()
	swarmRoot := swarm.DefaultRoot(home)
	areas := []struct{ label, dir, free string }{
		{"sessions", filepath.Join(home, "sessions"), "the /sessions picker archives (a) or deletes (d) a session"},
		{"swarm agents", filepath.Join(swarmRoot, "agents"), "/swarm archive <id>, or the retention sweep after swarm_retention_days"},
		{"swarm archive", filepath.Join(swarmRoot, "archive"), "terva never reads it again: remove an <id> directory by hand"},
		{"extensions", filepath.Join(home, "extensions"), "terva ext remove <name>"},
	}
	for _, a := range areas {
		n, files, skipped, err := treeSize(a.dir)
		switch {
		case os.IsNotExist(err):
			doctorLine(w, a.label, a.dir+"  absent")
		case err != nil:
			doctorLine(w, a.label, a.dir+"  unknown: "+err.Error())
		case skipped > 0:
			// A size that left entries out is a floor, and says so.
			doctorLine(w, a.label, fmt.Sprintf("%s  at least %s in %d file(s), %d entr(ies) unreadable · frees: %s",
				a.dir, doctorSize(n), files, skipped, a.free))
		default:
			doctorLine(w, a.label, fmt.Sprintf("%s  %s in %d file(s) · frees: %s", a.dir, doctorSize(n), files, a.free))
		}
	}

	limit := doctorSize(swarm.LargeLogBytes)
	logs := swarm.LargeLogsIn(swarmRoot)
	if len(logs) == 0 {
		doctorLine(w, "large logs", "no sub-agent event log is larger than "+limit)
	} else {
		doctorLine(w, "large logs", fmt.Sprintf("%d sub-agent event log(s) larger than %s · frees: /swarm archive <id>", len(logs), limit))
		for _, l := range logs {
			doctorLine(w, "", fmt.Sprintf("%s  %s  %q", l.ID, doctorSize(l.Bytes), l.Task))
		}
	}

	big := largeTranscripts(filepath.Join(home, "sessions"))
	if len(big) == 0 {
		doctorLine(w, "large sessions", "no session transcript is larger than "+limit)
	} else {
		doctorLine(w, "large sessions", fmt.Sprintf("%d session transcript(s) larger than %s · frees: the /sessions picker", len(big), limit))
		for _, t := range big {
			doctorLine(w, "", fmt.Sprintf("%s  %s", t.path, doctorSize(t.bytes)))
		}
	}

	count, total := spillFiles(os.TempDir())
	if count == 0 {
		doctorLine(w, "spill files", "none in "+os.TempDir())
	} else {
		doctorLine(w, "spill files", fmt.Sprintf("%d terva-*.log file(s), %s in %s · a session removes its own when it ends, so these are left from one that did not end; remove them while no terva runs",
			count, doctorSize(total), os.TempDir()))
	}
}

// treeSize sums the sizes of the regular files under dir from their file
// info. It opens no file. skipped counts the entries the walk could not
// read, so a caller can say the sum is a floor.
func treeSize(dir string) (bytes int64, files, skipped int, err error) {
	if _, err := os.Stat(dir); err != nil {
		return 0, 0, 0, err
	}
	err = filepath.WalkDir(dir, func(_ string, d fs.DirEntry, werr error) error {
		if werr != nil {
			skipped++
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		info, ierr := d.Info()
		if ierr != nil {
			skipped++
			return nil
		}
		bytes += info.Size()
		files++
		return nil
	})
	return bytes, files, skipped, err
}

type bigFile struct {
	path  string
	bytes int64
}

// largeTranscripts lists the .jsonl files under dir larger than
// swarm.LargeLogBytes. It reads none of them.
func largeTranscripts(dir string) []bigFile {
	var out []bigFile
	_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, werr error) error {
		if werr != nil {
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() || !strings.HasSuffix(d.Name(), ".jsonl") {
			return nil
		}
		if info, err := d.Info(); err == nil && info.Size() > swarm.LargeLogBytes {
			out = append(out, bigFile{path: path, bytes: info.Size()})
		}
		return nil
	})
	return out
}

// spillFiles counts the terva-*.log spill files in dir, the name
// resultcap.SpillWriter gives them, and sums their sizes.
func spillFiles(dir string) (count int, total int64) {
	matches, _ := filepath.Glob(filepath.Join(dir, "terva-*.log"))
	for _, m := range matches {
		info, err := os.Lstat(m)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		count++
		total += info.Size()
	}
	return count, total
}

// doctorSize writes n in the largest unit that keeps it at 1 or more.
func doctorSize(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GiB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MiB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KiB", float64(n)/(1<<10))
	default:
		return fmt.Sprintf("%d B", n)
	}
}
