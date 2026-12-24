package config

import (
	"context"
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
	cache_bytes_max         int64  = 256 << 10
	cache_refresh_ms_max    uint32 = 10_000
	cache_models_per_max    uint32 = 1024
	cache_file_mode_private        = 0o600
	cache_dir_mode_private         = 0o700
)

type modelCacheDisk struct {
	Providers map[string][]string `yaml:"providers"`
}

type ModelCache struct {
	mu        sync.RWMutex
	path      string
	providers map[string][]string
}

func CachePath(config_path string) string {
	return filepath.Join(filepath.Dir(config_path), "models.yaml")
}

func LoadModelCache(path string) (*ModelCache, error) {
	cache := &ModelCache{
		path:      path,
		providers: make(map[string][]string),
	}
	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return cache, nil
	}
	if err != nil {
		return nil, fmt.Errorf("open model cache: %w", err)
	}
	defer func() { _ = file.Close() }()

	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > cache_bytes_max {
		return nil, errors.New("model cache must be a bounded regular file")
	}

	var disk modelCacheDisk
	decoder := yaml.NewDecoder(io.LimitReader(file, cache_bytes_max+1))
	if err := decoder.Decode(&disk); err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("decode model cache: %w", err)
	}
	if disk.Providers != nil {
		cache.providers = disk.Providers
	}
	return cache, nil
}

func (cache *ModelCache) Models(provider string) []string {
	cache.mu.RLock()
	defer cache.mu.RUnlock()

	items := cache.providers[provider]
	if len(items) == 0 {
		return nil
	}
	return slices.Clone(items)
}

func (cache *ModelCache) Set(provider string, models []string) {
	cleaned := make([]string, 0, len(models))
	for _, name := range models {
		trimmed := strings.TrimSpace(name)
		if trimmed != "" && uint32(len(cleaned)) < cache_models_per_max {
			cleaned = append(cleaned, trimmed)
		}
	}

	cache.mu.Lock()
	cache.providers[provider] = cleaned
	cache.mu.Unlock()
}

func (cache *ModelCache) Save() error {
	cache.mu.RLock()
	snapshot := modelCacheDisk{
		Providers: make(map[string][]string, len(cache.providers)),
	}
	for name, items := range cache.providers {
		snapshot.Providers[name] = slices.Clone(items)
	}
	cache.mu.RUnlock()

	data, err := yaml.Marshal(snapshot)
	if err != nil {
		return fmt.Errorf("marshal model cache: %w", err)
	}
	return writeFileAtomic(cache.path, data, cache_file_mode_private)
}

func (cache *ModelCache) RefreshAsync(
	ctx context.Context,
	provider string,
	fetcher func(context.Context) ([]string, error),
) <-chan error {
	done := make(chan error, 1)
	go func() {
		timeout := time.Duration(cache_refresh_ms_max) * time.Millisecond
		run_ctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()

		models, err := fetcher(run_ctx)
		if err != nil {
			done <- err
			return
		}
		cache.Set(provider, models)
		done <- cache.Save()
	}()
	return done
}

func writeFileAtomic(target_path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(target_path)
	if err := os.MkdirAll(dir, cache_dir_mode_private); err != nil {
		return fmt.Errorf("create directory %q: %w", dir, err)
	}
	temp, err := os.CreateTemp(dir, ".hex-tmp-*")
	if err != nil {
		return fmt.Errorf("create temp file: %w", err)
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
