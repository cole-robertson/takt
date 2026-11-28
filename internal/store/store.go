package store

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"time"

	_ "modernc.org/sqlite"
	"takt.now/takt/internal/model"
)

type Store struct {
	db *sql.DB
}

func Open(path string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", path+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=synchronous(NORMAL)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	s := &Store{db: db}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) Close() error { return s.db.Close() }

func (s *Store) migrate() error {
	const schema = `
CREATE TABLE IF NOT EXISTS machines (
	name TEXT PRIMARY KEY,
	ssh_host TEXT NOT NULL,
	data TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS jobs (
	id TEXT PRIMARY KEY,
	state TEXT NOT NULL,
	priority INTEGER NOT NULL,
	group_id TEXT NOT NULL DEFAULT '',
	supersede_key TEXT NOT NULL DEFAULT '',
	dedupe_key TEXT NOT NULL DEFAULT '',
	machine TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL,
	ended_at INTEGER NOT NULL DEFAULT 0,
	data TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_jobs_state ON jobs(state);
CREATE INDEX IF NOT EXISTS idx_jobs_group ON jobs(group_id);
CREATE INDEX IF NOT EXISTS idx_jobs_dedupe ON jobs(dedupe_key);
CREATE TABLE IF NOT EXISTS job_history (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	kind TEXT NOT NULL,
	machine TEXT NOT NULL,
	duration_sec REAL NOT NULL,
	peak_mem_mb INTEGER NOT NULL DEFAULT 0,
	outcome TEXT NOT NULL,
	recorded_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_history_kind_machine ON job_history(kind, machine);
CREATE TABLE IF NOT EXISTS pass_cache (
	dedupe_key TEXT PRIMARY KEY,
	job_id TEXT NOT NULL,
	machine TEXT NOT NULL,
	duration_sec REAL NOT NULL,
	expires_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS land_queue (
	id TEXT PRIMARY KEY,
	repo_root TEXT NOT NULL,
	branch TEXT NOT NULL,
	status TEXT NOT NULL,
	front_order INTEGER NOT NULL DEFAULT 0,
	created_at INTEGER NOT NULL,
	data TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_land_status ON land_queue(status);
`
	_, err := s.db.Exec(schema)
	return err
}

func (s *Store) UpsertMachine(m model.Machine) error {
	raw, err := json.Marshal(m)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(
		`INSERT INTO machines(name, ssh_host, data) VALUES(?, ?, ?)
		 ON CONFLICT(name) DO UPDATE SET ssh_host=excluded.ssh_host, data=excluded.data`,
		m.Name, m.SSHHost, string(raw),
	)
	return err
}

func (s *Store) ListMachines() ([]model.Machine, error) {
	rows, err := s.db.Query(`SELECT data FROM machines ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.Machine
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var m model.Machine
		if err := json.Unmarshal([]byte(raw), &m); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func (s *Store) GetMachine(name string) (model.Machine, bool, error) {
	var raw string
	err := s.db.QueryRow(`SELECT data FROM machines WHERE name = ?`, name).Scan(&raw)
	if err == sql.ErrNoRows {
		return model.Machine{}, false, nil
	}
	if err != nil {
		return model.Machine{}, false, err
	}
	var m model.Machine
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		return model.Machine{}, false, err
	}
	return m, true, nil
}

func (s *Store) SaveJob(j model.Job) error {
	raw, err := json.Marshal(j)
	if err != nil {
		return err
	}
	ended := int64(0)
	if !j.EndedAt.IsZero() {
		ended = j.EndedAt.Unix()
	}
	_, err = s.db.Exec(
		`INSERT INTO jobs(id, state, priority, group_id, supersede_key, dedupe_key, machine, created_at, ended_at, data)
		 VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(id) DO UPDATE SET
		   state=excluded.state, priority=excluded.priority, group_id=excluded.group_id,
		   supersede_key=excluded.supersede_key, dedupe_key=excluded.dedupe_key,
		   machine=excluded.machine, ended_at=excluded.ended_at, data=excluded.data`,
		j.ID, string(j.State), int(j.Priority), j.GroupID, j.SupersedeKey, j.DedupeKey,
		j.Machine, j.CreatedAt.Unix(), ended, string(raw),
	)
	return err
}

func (s *Store) GetJob(id string) (model.Job, bool, error) {
	var raw string
	err := s.db.QueryRow(`SELECT data FROM jobs WHERE id = ?`, id).Scan(&raw)
	if err == sql.ErrNoRows {
		return model.Job{}, false, nil
	}
	if err != nil {
		return model.Job{}, false, err
	}
	var j model.Job
	if err := json.Unmarshal([]byte(raw), &j); err != nil {
		return model.Job{}, false, err
	}
	return j, true, nil
}

func (s *Store) ListJobsByStates(states ...model.JobState) ([]model.Job, error) {
	if len(states) == 0 {
		return nil, nil
	}
	query := `SELECT data FROM jobs WHERE state IN (`
	args := make([]any, len(states))
	for i, st := range states {
		if i > 0 {
			query += ","
		}
		query += "?"
		args[i] = string(st)
	}
	query += `) ORDER BY priority DESC, created_at ASC`
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanJobs(rows)
}

func (s *Store) ListRecentJobs(limit int) ([]model.Job, error) {
	rows, err := s.db.Query(`SELECT data FROM jobs ORDER BY created_at DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanJobs(rows)
}

func (s *Store) ListGroupJobs(groupID string) ([]model.Job, error) {
	rows, err := s.db.Query(`SELECT data FROM jobs WHERE group_id = ? ORDER BY created_at ASC`, groupID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanJobs(rows)
}

func scanJobs(rows *sql.Rows) ([]model.Job, error) {
	var out []model.Job
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var j model.Job
		if err := json.Unmarshal([]byte(raw), &j); err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

func (s *Store) RecordHistory(kind, machine string, durationSec float64, peakMemMB int, outcome string, at time.Time) error {
	_, err := s.db.Exec(
		`INSERT INTO job_history(kind, machine, duration_sec, peak_mem_mb, outcome, recorded_at)
		 VALUES(?, ?, ?, ?, ?, ?)`,
		kind, machine, durationSec, peakMemMB, outcome, at.Unix(),
	)
	return err
}

func (s *Store) LoadHistoryStats() (map[string]model.HistoryStats, error) {
	rows, err := s.db.Query(
		`SELECT kind, machine, duration_sec, peak_mem_mb, outcome FROM job_history ORDER BY recorded_at DESC LIMIT 2000`,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	type bucket struct {
		kind, machine string
		durs          []float64
		peakMem       int
		pass, infra   int
	}
	buckets := map[string]*bucket{}
	for rows.Next() {
		var kind, machine, outcome string
		var dur float64
		var peak int
		if err := rows.Scan(&kind, &machine, &dur, &peak, &outcome); err != nil {
			return nil, err
		}
		k := kind + "\x00" + machine
		b, ok := buckets[k]
		if !ok {
			b = &bucket{kind: kind, machine: machine}
			buckets[k] = b
		}
		if outcome == "done" {
			b.durs = append(b.durs, dur)
			b.pass++
		} else if outcome == "infra" {
			b.infra++
		}
		if peak > b.peakMem {
			b.peakMem = peak
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	out := make(map[string]model.HistoryStats, len(buckets))
	for k, b := range buckets {
		sort.Float64s(b.durs)
		out[k] = model.HistoryStats{
			Kind:       b.kind,
			Machine:    b.machine,
			Samples:    len(b.durs),
			P50Sec:     percentile(b.durs, 0.50),
			P80Sec:     percentile(b.durs, 0.80),
			PeakMemMB:  b.peakMem,
			PassCount:  b.pass,
			InfraFails: b.infra,
		}
	}
	return out, nil
}

func (s *Store) PutPassCache(dedupeKey, jobID, machine string, durationSec float64, ttl time.Duration, now time.Time) error {
	if dedupeKey == "" {
		return nil
	}
	_, err := s.db.Exec(
		`INSERT INTO pass_cache(dedupe_key, job_id, machine, duration_sec, expires_at)
		 VALUES(?, ?, ?, ?, ?)
		 ON CONFLICT(dedupe_key) DO UPDATE SET
		   job_id=excluded.job_id, machine=excluded.machine,
		   duration_sec=excluded.duration_sec, expires_at=excluded.expires_at`,
		dedupeKey, jobID, machine, durationSec, now.Add(ttl).Unix(),
	)
	return err
}

func (s *Store) GetPassCache(dedupeKey string, now time.Time) (jobID, machine string, ok bool, err error) {
	if dedupeKey == "" {
		return "", "", false, nil
	}
	var expires int64
	err = s.db.QueryRow(
		`SELECT job_id, machine, expires_at FROM pass_cache WHERE dedupe_key = ?`, dedupeKey,
	).Scan(&jobID, &machine, &expires)
	if err == sql.ErrNoRows {
		return "", "", false, nil
	}
	if err != nil {
		return "", "", false, err
	}
	if now.Unix() > expires {
		return "", "", false, nil
	}
	return jobID, machine, true, nil
}

// ComputeMetrics returns p50/p90 submit-to-result seconds, waste hours by cause, and dedupe/cache counts.
func (s *Store) ComputeMetrics(since time.Time) (p50, p90 float64, waste map[string]float64, cacheHits, dedupeHits int, err error) {
	rows, err := s.db.Query(`SELECT data FROM jobs WHERE created_at >= ?`, since.Unix())
	if err != nil {
		return 0, 0, nil, 0, 0, err
	}
	defer rows.Close()
	waste = map[string]float64{}
	var latencies []float64
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return 0, 0, nil, 0, 0, err
		}
		var j model.Job
		if err := json.Unmarshal([]byte(raw), &j); err != nil {
			return 0, 0, nil, 0, 0, err
		}
		if j.CachedFrom != "" {
			cacheHits++
		}
		if j.AttachedTo != "" {
			dedupeHits++
		}
		if j.State.Terminal() && !j.EndedAt.IsZero() && !j.CreatedAt.IsZero() {
			latencies = append(latencies, j.EndedAt.Sub(j.CreatedAt).Seconds())
		}
		if j.WasteCause != "" && !j.StartedAt.IsZero() && !j.EndedAt.IsZero() {
			hrs := j.EndedAt.Sub(j.StartedAt).Hours()
			if hrs > 0 {
				waste[j.WasteCause] += hrs
			}
		}
	}
	if err := rows.Err(); err != nil {
		return 0, 0, nil, 0, 0, err
	}
	sort.Float64s(latencies)
	return percentile(latencies, 0.50), percentile(latencies, 0.90), waste, cacheHits, dedupeHits, nil
}

func percentile(sorted []float64, p float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	if len(sorted) == 1 {
		return sorted[0]
	}
	k := float64(len(sorted)-1) * p
	f := int(math.Floor(k))
	c := int(math.Ceil(k))
	if f == c {
		return sorted[f]
	}
	return sorted[f]*(float64(c)-k) + sorted[c]*(k-float64(f))
}

func (s *Store) SaveLandEntry(e model.LandEntry) error {
	raw, err := json.Marshal(e)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(
		`INSERT INTO land_queue(id, repo_root, branch, status, front_order, created_at, data)
		 VALUES(?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(id) DO UPDATE SET status=excluded.status, front_order=excluded.front_order, data=excluded.data`,
		e.ID, e.RepoRoot, e.Branch, e.Status, e.FrontOrder, e.CreatedAt.Unix(), string(raw),
	)
	return err
}

func (s *Store) GetLandEntry(id string) (model.LandEntry, bool, error) {
	var raw string
	err := s.db.QueryRow(`SELECT data FROM land_queue WHERE id=?`, id).Scan(&raw)
	if err == sql.ErrNoRows {
		return model.LandEntry{}, false, nil
	}
	if err != nil {
		return model.LandEntry{}, false, err
	}
	var e model.LandEntry
	if err := json.Unmarshal([]byte(raw), &e); err != nil {
		return model.LandEntry{}, false, err
	}
	return e, true, nil
}

func (s *Store) ListLandEntries(repoRoot string, limit int) ([]model.LandEntry, error) {
	if limit <= 0 {
		limit = 50
	}
	var rows *sql.Rows
	var err error
	if repoRoot != "" {
		rows, err = s.db.Query(`SELECT data FROM land_queue WHERE repo_root=? ORDER BY front_order DESC, created_at ASC LIMIT ?`, repoRoot, limit)
	} else {
		rows, err = s.db.Query(`SELECT data FROM land_queue ORDER BY front_order DESC, created_at ASC LIMIT ?`, limit)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.LandEntry
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var e model.LandEntry
		if err := json.Unmarshal([]byte(raw), &e); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func HistoryKey(kind, machine string) string {
	return fmt.Sprintf("%s\x00%s", kind, machine)
}
