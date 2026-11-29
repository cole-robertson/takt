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
	project TEXT NOT NULL DEFAULT '',
	kind TEXT NOT NULL,
	machine TEXT NOT NULL,
	duration_sec REAL NOT NULL,
	peak_mem_mb INTEGER NOT NULL DEFAULT 0,
	avg_cpu_cores REAL NOT NULL DEFAULT 0,
	peak_cpu_cores REAL NOT NULL DEFAULT 0,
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
`
	if _, err := s.db.Exec(schema); err != nil {
		return err
	}
	for _, stmt := range []string{
		`ALTER TABLE job_history ADD COLUMN project TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE job_history ADD COLUMN avg_cpu_cores REAL NOT NULL DEFAULT 0`,
		`ALTER TABLE job_history ADD COLUMN peak_cpu_cores REAL NOT NULL DEFAULT 0`,
		`ALTER TABLE job_history ADD COLUMN sidecar_peak_mb INTEGER NOT NULL DEFAULT 0`,
	} {
		_, _ = s.db.Exec(stmt)
	}
	return nil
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

// DeleteMachine forgets a machine.
func (s *Store) DeleteMachine(name string) error {
	_, err := s.db.Exec(`DELETE FROM machines WHERE name = ?`, name)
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

// ListJobsEndedSince returns jobs in the given states that ended at or after since.
func (s *Store) ListJobsEndedSince(since time.Time, states ...model.JobState) ([]model.Job, error) {
	all, err := s.ListJobsByStates(states...)
	if err != nil {
		return nil, err
	}
	var out []model.Job
	for _, j := range all {
		if !j.EndedAt.Before(since) {
			out = append(out, j)
		}
	}
	return out, nil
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
	return s.RecordHistoryFull("", kind, machine, durationSec, peakMemMB, 0, 0, outcome, at)
}

func (s *Store) RecordHistoryFull(project, kind, machine string, durationSec float64, peakMemMB int, avgCores, peakCores float64, outcome string, at time.Time) error {
	return s.RecordHistoryRun(project, kind, machine, durationSec, peakMemMB, 0, avgCores, peakCores, outcome, at)
}

// RecordHistoryRun records a run, with its compose sidecars' summed peak.
func (s *Store) RecordHistoryRun(project, kind, machine string, durationSec float64, peakMemMB, sidecarPeakMB int, avgCores, peakCores float64, outcome string, at time.Time) error {
	_, err := s.db.Exec(
		`INSERT INTO job_history(project, kind, machine, duration_sec, peak_mem_mb, sidecar_peak_mb, avg_cpu_cores, peak_cpu_cores, outcome, recorded_at)
		 VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		project, kind, machine, durationSec, peakMemMB, sidecarPeakMB, avgCores, peakCores, outcome, at.Unix(),
	)
	return err
}

// TeachesSizing says whether a run's peak memory and cores should size later
// runs of its kind: passing runs, memory-cap kills, and failures that ran at
// least 10 seconds. A run that failed sooner (a typo, a missing file) or for
// an infrastructure reason never got to the real work.
func TeachesSizing(outcome string, durationSec float64) bool {
	switch outcome {
	case "done", "oom":
		return true
	case "failed":
		return durationSec >= 10
	}
	return false
}

// MaxSaneCores drops core measurements no machine could produce (a run once
// recorded 122,212 cores), so one bad sample can't size a job.
const MaxSaneCores = 512

func (s *Store) LoadHistoryStats() (map[string]model.HistoryStats, error) {
	rows, err := s.db.Query(
		`SELECT project, kind, machine, duration_sec, peak_mem_mb, sidecar_peak_mb, avg_cpu_cores, peak_cpu_cores, outcome FROM job_history ORDER BY recorded_at DESC LIMIT 2000`,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	type bucket struct {
		project, kind, machine string
		durs                   []float64
		mems                   []float64
		cores                  []float64
		peakMem, sidecarPeak   int
		pass, infra, sized     int
	}
	buckets := map[string]*bucket{}
	for rows.Next() {
		var project, kind, machine, outcome string
		var dur, avgC, peakC float64
		var peak, sidecarPeak int
		if err := rows.Scan(&project, &kind, &machine, &dur, &peak, &sidecarPeak, &avgC, &peakC, &outcome); err != nil {
			return nil, err
		}
		k := kind + "\x00" + machine
		b, ok := buckets[k]
		if !ok {
			b = &bucket{project: project, kind: kind, machine: machine}
			buckets[k] = b
		}
		if b.project == "" && project != "" {
			b.project = project
		}
		if outcome == "done" {
			b.durs = append(b.durs, dur)
			b.pass++
		} else if outcome == "infra" || outcome == "oom" {
			b.infra++
		}
		if TeachesSizing(outcome, dur) {
			b.sized++
			if peak > 0 {
				b.mems = append(b.mems, float64(peak))
			}
			if peak > b.peakMem {
				b.peakMem = peak
			}
			if sidecarPeak > b.sidecarPeak {
				b.sidecarPeak = sidecarPeak
			}
			// A run's average is what it keeps busy; its peak is a moment of
			// a link or a test boot, and reserving that idled whole machines.
			cVal := avgC
			if cVal <= 0 {
				cVal = peakC
			}
			if cVal > 0 && cVal <= MaxSaneCores && outcome != "oom" {
				b.cores = append(b.cores, cVal)
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	out := make(map[string]model.HistoryStats, len(buckets))
	for k, b := range buckets {
		sort.Float64s(b.durs)
		sort.Float64s(b.mems)
		sort.Float64s(b.cores)
		out[k] = model.HistoryStats{
			Project:       b.project,
			Kind:          b.kind,
			Machine:       b.machine,
			Samples:       len(b.durs),
			SizeRuns:      b.sized,
			P50Sec:        percentile(b.durs, 0.50),
			P80Sec:        percentile(b.durs, 0.80),
			PeakMemMB:     b.peakMem,
			P95MemMB:      int(percentile(b.mems, 0.95)),
			SidecarPeakMB: b.sidecarPeak,
			P95AvgCores:   percentile(b.cores, 0.95),
			PassCount:     b.pass,
			InfraFails:    b.infra,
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

func HistoryKey(kind, machine string) string {
	return fmt.Sprintf("%s\x00%s", kind, machine)
}
