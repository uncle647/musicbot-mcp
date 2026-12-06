package core

import (
	"os"
	"sync"
	"time"

	"github.com/liuran001/MusicBot-Go/bot/config"
	logpkg "github.com/liuran001/MusicBot-Go/bot/logger"
	"github.com/liuran001/MusicBot-Go/bot/platform"
)

// RuntimeSettings are the knobs a running server can change without restarting.
//
// Everything here is read per tool call rather than captured at construction
// time, which is what makes hot reload safe. Settings that build long-lived
// objects — log level, HTTP proxy, the enabled plugin set, credentials — are
// deliberately NOT part of this struct: changing those mid-flight would leave
// half the process on the old value.
type RuntimeSettings struct {
	DefaultPlatform    string
	FallbackPlatform   string
	DefaultQuality     platform.Quality
	DefaultLyricFormat string
	IncludeTranslation *bool
	IncludeRoma        *bool
	DownloadDir        string
	CacheDir           string
}

// SettingsStore holds the live settings and reloads them when config.ini changes
// on disk.
//
// The reload is lazy: every tool call does one os.Stat, and only a changed
// mtime/size triggers a re-read. No watcher goroutine, no inotify dependency,
// nothing to leak between calls.
type SettingsStore struct {
	mu      sync.RWMutex
	path    string
	logger  *logpkg.Logger
	current RuntimeSettings
	mtime   time.Time
	size    int64
	// reloads counts successful reloads, surfaced in get_settings so an operator
	// can tell "my edit was picked up" from "my edit was ignored".
	reloads   int
	lastError string
}

// NewSettingsStoreFromValues builds a store with explicit values and no backing
// file: ReloadIfChanged is a no-op for it. Embedders and tests use it to supply
// settings without going through config.ini.
func NewSettingsStoreFromValues(initial RuntimeSettings) *SettingsStore {
	return &SettingsStore{current: initial}
}

func newSettingsStore(path string, conf *config.Config, log *logpkg.Logger) *SettingsStore {
	store := &SettingsStore{path: path, logger: log, current: runtimeSettingsFrom(conf)}
	if info, err := os.Stat(path); err == nil {
		store.mtime = info.ModTime()
		store.size = info.Size()
	}
	return store
}

// Snapshot returns a consistent copy of the current settings.
func (s *SettingsStore) Snapshot() RuntimeSettings {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.current
}

// Path is the config file these settings came from.
func (s *SettingsStore) Path() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.path
}

// ReloadCount reports how many times the file has been picked up.
func (s *SettingsStore) ReloadCount() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.reloads
}

// LastError is the most recent reload failure, if any.
func (s *SettingsStore) LastError() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.lastError
}

// ReloadIfChanged re-reads config.ini when its mtime or size moved.
//
// A failed parse (the operator saved a half-written or invalid file) keeps the
// previous settings and records the error; the mtime is still advanced so the
// same broken file is not re-parsed on every single call.
func (s *SettingsStore) ReloadIfChanged() bool {
	if s == nil {
		return false
	}
	info, err := os.Stat(s.path)
	if err != nil {
		return false
	}
	s.mu.RLock()
	unchanged := info.ModTime().Equal(s.mtime) && info.Size() == s.size
	s.mu.RUnlock()
	if unchanged {
		return false
	}

	conf, loadErr := config.Load(s.path)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.mtime = info.ModTime()
	s.size = info.Size()

	if loadErr != nil {
		s.lastError = loadErr.Error()
		if s.logger != nil {
			s.logger.Warn("config changed but could not be reloaded; keeping previous settings", "path", s.path, "error", loadErr)
		}
		return false
	}

	next := runtimeSettingsFrom(conf)
	previous := s.current
	s.current = next
	s.reloads++
	s.lastError = ""

	if s.logger != nil {
		s.logger.Info("runtime settings reloaded from config",
			"default_platform", next.DefaultPlatform,
			"default_quality", next.DefaultQuality.String(),
			"changed", describeSettingsChange(previous, next))
	}
	return true
}

// Apply mutates the live settings under the write lock. It returns the applied
// snapshot plus the previous one so the caller can report what changed.
func (s *SettingsStore) Apply(mutate func(*RuntimeSettings) error) (next RuntimeSettings, previous RuntimeSettings, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	previous = s.current
	next = s.current
	if err = mutate(&next); err != nil {
		return s.current, previous, err
	}
	s.current = next
	return next, previous, nil
}

// MarkPersisted records that the current values were written back to disk, so a
// stat triggered by our own write does not count as an external change.
func (s *SettingsStore) MarkPersisted() {
	info, err := os.Stat(s.path)
	if err != nil {
		return
	}
	s.mu.Lock()
	s.mtime = info.ModTime()
	s.size = info.Size()
	s.mu.Unlock()
}

func runtimeSettingsFrom(conf *config.Config) RuntimeSettings {
	quality, err := platform.ParseQuality(firstNonEmpty(conf.GetString("DefaultQuality"), "high"))
	if err != nil {
		quality = platform.QualityHigh
	}
	settings := RuntimeSettings{
		DefaultPlatform:    firstNonEmpty(conf.GetString("DefaultPlatform"), "netease"),
		FallbackPlatform:   firstNonEmpty(conf.GetString("SearchFallbackPlatform"), "netease"),
		DefaultQuality:     quality,
		DefaultLyricFormat: firstNonEmpty(conf.GetString("DefaultLyricFormat"), "lrc"),
		DownloadDir:        firstNonEmpty(conf.GetString("DownloadDir"), "./downloads"),
		CacheDir:           firstNonEmpty(conf.GetString("CacheDir"), "./cache"),
	}
	if v, err := parseTriState(conf.GetString("DefaultLyricIncludeTranslation")); err == nil {
		settings.IncludeTranslation = v
	}
	if v, err := parseTriState(conf.GetString("DefaultLyricIncludeRoma")); err == nil {
		settings.IncludeRoma = v
	}
	return settings
}

// describeSettingsChange lists the fields that actually moved, so a reload log
// line says something useful instead of dumping the whole struct.
func describeSettingsChange(before, after RuntimeSettings) []string {
	var changed []string
	if before.DefaultPlatform != after.DefaultPlatform {
		changed = append(changed, "default_platform")
	}
	if before.FallbackPlatform != after.FallbackPlatform {
		changed = append(changed, "fallback_platform")
	}
	if before.DefaultQuality != after.DefaultQuality {
		changed = append(changed, "default_quality")
	}
	if before.DefaultLyricFormat != after.DefaultLyricFormat {
		changed = append(changed, "default_lyric_format")
	}
	if !sameTriState(before.IncludeTranslation, after.IncludeTranslation) {
		changed = append(changed, "include_translation")
	}
	if !sameTriState(before.IncludeRoma, after.IncludeRoma) {
		changed = append(changed, "include_roma")
	}
	if before.DownloadDir != after.DownloadDir {
		changed = append(changed, "download_dir")
	}
	if before.CacheDir != after.CacheDir {
		changed = append(changed, "cache_dir")
	}
	if len(changed) == 0 {
		return []string{"(none)"}
	}
	return changed
}

func sameTriState(a, b *bool) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}
