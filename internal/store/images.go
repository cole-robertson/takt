package store

import (
	"strings"
	"time"
)

// The images table records which machine pushed or pulled which tag of the
// coordinator's registry: the scheduler prefers a machine that already holds
// a project's newest image, and garbage collection forgets dropped tags.

// RecordImageUse notes that machine pushed (built) or pulled repo:tag.
func (s *Store) RecordImageUse(repo, tag, machine string, pushed bool, at time.Time) error {
	p := 0
	if pushed {
		p = 1
	}
	_, err := s.db.Exec(`INSERT INTO images(repo, tag, machine, pushed, used_at) VALUES(?, ?, ?, ?, ?)
		ON CONFLICT(repo, tag, machine) DO UPDATE SET used_at = excluded.used_at, pushed = MAX(pushed, excluded.pushed)`,
		repo, tag, machine, p, at.UnixNano())
	return err
}

// ForgetImageTag drops a tag the registry no longer keeps.
func (s *Store) ForgetImageTag(repo, tag string) error {
	_, err := s.db.Exec(`DELETE FROM images WHERE repo = ? AND tag = ?`, repo, tag)
	return err
}

// imageBuild is a tag without its architecture: one build's inputs.
func imageBuild(tag string) string {
	for _, a := range []string{"-amd64", "-arm64"} {
		if strings.HasSuffix(tag, a) {
			return strings.TrimSuffix(tag, a)
		}
	}
	return tag
}

// WarmImages maps each repository to the machines that hold its newest
// build: the one pushed last, in any architecture.
func (s *Store) WarmImages() (map[string]map[string]bool, error) {
	rows, err := s.db.Query(`SELECT repo, tag, machine, pushed, used_at FROM images`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type row struct {
		repo, build, machine string
	}
	var all []row
	newest := map[string]string{}
	newestAt := map[string]int64{}
	for rows.Next() {
		var repo, tag, machine string
		var pushed int
		var at int64
		if err := rows.Scan(&repo, &tag, &machine, &pushed, &at); err != nil {
			return nil, err
		}
		b := imageBuild(tag)
		all = append(all, row{repo, b, machine})
		if pushed == 1 && at > newestAt[repo] {
			newest[repo], newestAt[repo] = b, at
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := map[string]map[string]bool{}
	for _, r := range all {
		if newest[r.repo] != r.build {
			continue
		}
		if out[r.repo] == nil {
			out[r.repo] = map[string]bool{}
		}
		out[r.repo][r.machine] = true
	}
	return out, nil
}
