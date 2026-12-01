package sysinstall

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Moving an install's folder into one that already has files (a Mac moving
// back from the system install finds files Takt kept for the person while
// it ran for the whole machine) merges them: a file only one side has
// moves or stays; for the few files both may hold, a rule says whose copy
// is current; any other file both hold is a real conflict, which stops the
// move before anything moves.

// mergeRules say, by file name, whose copy wins when both folders hold it.
type mergeRules struct {
	keepDst map[string]bool // the destination's copy is current (the person's own: agents.json)
	takeSrc map[string]bool // the source's copy is current (the worker's: interactive)
}

// personFolderRules are the files a person's Takt folder and the system
// install's state may both hold, and whose copy is current: the agents the
// person's CLI taught (agents.json) are theirs; the Interactive mode the
// worker last applied (interactive) and its probe caches are the worker's.
var personFolderRules = mergeRules{
	keepDst: map[string]bool{"agents.json": true},
	takeSrc: map[string]bool{"interactive": true, "capabilities.json": true, "probe-counters.json": true, "probe-power.json": true, "gpu-engines.json": true},
}

// mergeConflicts are the paths (relative to src) both folders hold that no
// rule settles: they stop a merge.
func mergeConflicts(src, dst string, rules mergeRules) []string {
	var out []string
	var walk func(rel string)
	walk = func(rel string) {
		entries, err := os.ReadDir(filepath.Join(src, rel))
		if err != nil {
			return
		}
		for _, e := range entries {
			r := filepath.Join(rel, e.Name())
			if e.Name() == "coord.sock" {
				continue
			}
			st, err := os.Lstat(filepath.Join(dst, r))
			if err != nil {
				continue // only the source has it
			}
			if rules.keepDst[e.Name()] || rules.takeSrc[e.Name()] {
				continue
			}
			if e.IsDir() && st.IsDir() {
				walk(r)
				continue
			}
			out = append(out, r)
		}
	}
	walk("")
	sort.Strings(out)
	return out
}

// mergeMove moves everything in src into dst by the rules (call it once
// mergeConflicts found none), and src goes.
func mergeMove(src, dst string, rules mergeRules) error {
	if !exists(dst) || isEmptyDir(dst) {
		_ = os.Remove(dst)
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		return moveInto(src, dst)
	}
	entries, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	for _, e := range entries {
		from, to := filepath.Join(src, e.Name()), filepath.Join(dst, e.Name())
		if e.Name() == "coord.sock" {
			continue
		}
		st, err := os.Lstat(to)
		switch {
		case err != nil: // only the source has it
			if err := moveInto(from, to); err != nil {
				return err
			}
		case rules.keepDst[e.Name()]:
			// the destination's stays
		case rules.takeSrc[e.Name()]:
			if err := os.RemoveAll(to); err != nil {
				return err
			}
			if err := moveInto(from, to); err != nil {
				return err
			}
		case e.IsDir() && st.IsDir():
			if err := mergeMove(from, to, rules); err != nil {
				return err
			}
		default:
			return fmt.Errorf("%s is in both %s and %s", e.Name(), src, dst)
		}
	}
	return os.RemoveAll(src)
}

// conflictError says which files stop a merge, plainly.
func conflictError(dst string, conflicts []string) error {
	return fmt.Errorf("%s already holds %s, which the system install has too; nothing was changed. Move %s aside (or delete it if it's old), then run this again", dst, strings.Join(conflicts, ", "), plural(len(conflicts), "that file", "those files"))
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}
