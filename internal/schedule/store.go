package schedule

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"
)

const (
	schedule_file_bytes_max int64  = 256 << 10
	schedule_jobs_max       uint32 = 128
	interval_seconds_min    uint32 = 60
	interval_seconds_max    uint32 = 30 * 24 * 3600
	summary_bytes_max       uint32 = 512
	schedule_file_mode             = 0o600
	schedule_dir_mode              = 0o700
)

type Job struct {
	ID           string    `yaml:"id" json:"id"`
	Name         string    `yaml:"name" json:"name"`
	WorkDir      string    `yaml:"work_dir" json:"work_dir"`
	Prompt       string    `yaml:"prompt" json:"prompt"`
	EverySeconds uint32    `yaml:"every_seconds" json:"every_seconds"`
	Profile      string    `yaml:"profile,omitempty" json:"profile,omitempty"`
	Enabled      bool      `yaml:"enabled" json:"enabled"`
	LastRunAt    time.Time `yaml:"last_run_at,omitempty" json:"last_run_at,omitempty"`
	LastStatus   string    `yaml:"last_status,omitempty" json:"last_status,omitempty"`
	LastSummary  string    `yaml:"last_summary,omitempty" json:"last_summary,omitempty"`
}

func (job Job) EffectiveProfile(server_default string) string {
	if trimmed := strings.TrimSpace(job.Profile); trimmed != "" {
		return trimmed
	}
	return strings.TrimSpace(server_default)
}

func ParseIntervalSeconds(raw string) (uint32, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return 0, errors.New("interval cannot be empty (e.g. 30m, 1h)")
	}
	dur, err := time.ParseDuration(trimmed)
	if err != nil {
		return 0, fmt.Errorf("invalid interval %q: %w", raw, err)
	}
	secs := int64(dur.Seconds())
	if secs < int64(interval_seconds_min) || secs > int64(interval_seconds_max) {
		return 0, fmt.Errorf(
			"interval must be between %ds and %ds",
			interval_seconds_min,
			interval_seconds_max,
		)
	}
	return uint32(secs), nil
}

type diskFile struct {
	Jobs []Job `yaml:"jobs"`
}

type Store struct {
	mu   sync.RWMutex
	path string
	jobs []Job
}

func StorePath(data_dir string) string {
	return filepath.Join(data_dir, "schedules.yaml")
}

func OpenStore(data_dir string) (*Store, error) {
	store := &Store{path: StorePath(data_dir)}
	if err := store.Reload(); err != nil {
		return nil, err
	}
	return store, nil
}

func (store *Store) Reload() error {
	file, err := os.Open(store.path)
	if errors.Is(err, os.ErrNotExist) {
		store.mu.Lock()
		store.jobs = nil
		store.mu.Unlock()
		return nil
	}
	if err != nil {
		return fmt.Errorf("open schedules: %w", err)
	}
	defer func() { _ = file.Close() }()

	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > schedule_file_bytes_max {
		return errors.New("schedules file must be a bounded regular file")
	}
	var disk diskFile
	decoder := yaml.NewDecoder(io.LimitReader(file, schedule_file_bytes_max+1))
	if err := decoder.Decode(&disk); err != nil && !errors.Is(err, io.EOF) {
		return fmt.Errorf("decode schedules YAML: %w", err)
	}
	store.mu.Lock()
	store.jobs = disk.Jobs
	store.mu.Unlock()
	return nil
}

func (store *Store) List() []Job {
	store.mu.RLock()
	defer store.mu.RUnlock()
	return slices.Clone(store.jobs)
}

func (store *Store) Get(id string) (Job, bool) {
	store.mu.RLock()
	defer store.mu.RUnlock()
	for _, job := range store.jobs {
		if job.ID == id {
			return job, true
		}
	}
	return Job{}, false
}

func (store *Store) Add(job Job) (Job, error) {
	job.Name = strings.TrimSpace(job.Name)
	job.WorkDir = strings.TrimSpace(job.WorkDir)
	job.Prompt = strings.TrimSpace(job.Prompt)
	job.Profile = strings.TrimSpace(job.Profile)
	if job.Name == "" || job.WorkDir == "" || job.Prompt == "" {
		return Job{}, errors.New("name, work_dir, and prompt are required")
	}
	if job.EverySeconds < interval_seconds_min || job.EverySeconds > interval_seconds_max {
		return Job{}, fmt.Errorf(
			"every_seconds must be between %d and %d",
			interval_seconds_min,
			interval_seconds_max,
		)
	}
	if job.ID == "" {
		job.ID = newJobID()
	}
	job.Enabled = true

	store.mu.Lock()
	if uint32(len(store.jobs)) >= schedule_jobs_max {
		store.mu.Unlock()
		return Job{}, fmt.Errorf("maximum scheduled jobs (%d) reached", schedule_jobs_max)
	}
	store.jobs = append(store.jobs, job)
	err := store.saveLocked()
	store.mu.Unlock()
	if err != nil {
		return Job{}, err
	}
	return job, nil
}

func (store *Store) Delete(id string) error {
	store.mu.Lock()
	defer store.mu.Unlock()

	found := false
	kept := make([]Job, 0, len(store.jobs))
	for _, job := range store.jobs {
		if job.ID == id {
			found = true
			continue
		}
		kept = append(kept, job)
	}
	if !found {
		return fmt.Errorf("scheduled job %q not found", id)
	}
	store.jobs = kept
	return store.saveLocked()
}

func (store *Store) RecordRun(id string, run_at time.Time, status string, summary string) error {
	if uint32(len(summary)) > summary_bytes_max {
		summary = summary[:summary_bytes_max]
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	for idx := range store.jobs {
		if store.jobs[idx].ID == id {
			store.jobs[idx].LastRunAt = run_at.UTC()
			store.jobs[idx].LastStatus = status
			store.jobs[idx].LastSummary = strings.TrimSpace(summary)
			return store.saveLocked()
		}
	}
	return fmt.Errorf("scheduled job %q not found", id)
}

func (store *Store) saveLocked() error {
	data, err := yaml.Marshal(diskFile{Jobs: store.jobs})
	if err != nil {
		return err
	}
	return writeFileAtomic(store.path, data, schedule_file_mode)
}

func newJobID() string {
	buf := make([]byte, 4)
	if _, err := io.ReadFull(rand.Reader, buf); err != nil {
		return fmt.Sprintf("job-%d", time.Now().Unix())
	}
	return "job-" + hex.EncodeToString(buf)
}

func writeFileAtomic(target_path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(target_path)
	if err := os.MkdirAll(dir, schedule_dir_mode); err != nil {
		return err
	}
	temp, err := os.CreateTemp(dir, ".hex-sched-*")
	if err != nil {
		return err
	}
	temp_name := temp.Name()
	success := false
	defer func() {
		if !success {
			_ = os.Remove(temp_name)
		}
	}()
	if err := temp.Chmod(mode); err != nil {
		_ = temp.Close()
		return err
	}
	if _, err := temp.Write(data); err != nil {
		_ = temp.Close()
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	if err := os.Rename(temp_name, target_path); err != nil {
		return err
	}
	success = true
	return nil
}
