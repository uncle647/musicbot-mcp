package core

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/liuran001/MusicBot-Go/bot/config"
)

func writeTempConfig(t *testing.T, body string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "config.ini")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	return path
}

const reloadBaseConfig = `DefaultPlatform = netease
SearchFallbackPlatform = netease
DefaultQuality = high
DefaultLyricFormat = lrc
DefaultLyricIncludeTranslation = auto
DefaultLyricIncludeRoma = auto
CacheDir = ./cache
DownloadDir = ./downloads
`

func newStoreForTest(t *testing.T, path string) *SettingsStore {
	t.Helper()
	conf, err := config.Load(path)
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	return newSettingsStore(path, conf, nil)
}

func TestSettingsStoreReadsInitialValues(t *testing.T) {
	path := writeTempConfig(t, reloadBaseConfig)
	store := newStoreForTest(t, path)

	settings := store.Snapshot()
	if settings.DefaultPlatform != "netease" {
		t.Errorf("default platform = %q", settings.DefaultPlatform)
	}
	if settings.DefaultQuality.String() != "high" {
		t.Errorf("default quality = %v", settings.DefaultQuality)
	}
	if settings.IncludeTranslation != nil {
		t.Errorf("auto should parse to nil, got %v", *settings.IncludeTranslation)
	}
}

func TestSettingsStoreReloadsOnFileChange(t *testing.T) {
	path := writeTempConfig(t, reloadBaseConfig)
	store := newStoreForTest(t, path)

	if store.ReloadIfChanged() {
		t.Fatal("a freshly loaded store must not report a change")
	}

	updated := `DefaultPlatform = kuwo
SearchFallbackPlatform = netease
DefaultQuality = lossless
DefaultLyricFormat = spl
DefaultLyricIncludeTranslation = on
DefaultLyricIncludeRoma = off
CacheDir = ./cache
DownloadDir = ./downloads
`
	if err := os.WriteFile(path, []byte(updated), 0o644); err != nil {
		t.Fatalf("rewrite config: %v", err)
	}

	if !store.ReloadIfChanged() {
		t.Fatal("expected the store to pick up the edited file")
	}
	settings := store.Snapshot()
	if settings.DefaultPlatform != "kuwo" {
		t.Errorf("default platform = %q, want kuwo", settings.DefaultPlatform)
	}
	if settings.DefaultQuality.String() != "lossless" {
		t.Errorf("default quality = %v, want lossless", settings.DefaultQuality)
	}
	if settings.DefaultLyricFormat != "spl" {
		t.Errorf("lyric format = %q, want spl", settings.DefaultLyricFormat)
	}
	if settings.IncludeTranslation == nil || !*settings.IncludeTranslation {
		t.Errorf("include_translation = %v, want true", settings.IncludeTranslation)
	}
	if settings.IncludeRoma == nil || *settings.IncludeRoma {
		t.Errorf("include_roma = %v, want false", settings.IncludeRoma)
	}
	if store.ReloadCount() != 1 {
		t.Errorf("reload count = %d, want 1", store.ReloadCount())
	}
}

func TestSettingsStoreKeepsValuesWhenFileIsBroken(t *testing.T) {
	path := writeTempConfig(t, reloadBaseConfig)
	store := newStoreForTest(t, path)
	before := store.Snapshot()

	// DefaultPlatform must not be empty, so this file fails validation.
	broken := `DefaultPlatform =
SearchFallbackPlatform = netease
DefaultQuality = high
`
	if err := os.WriteFile(path, []byte(broken), 0o644); err != nil {
		t.Fatalf("rewrite config: %v", err)
	}

	if store.ReloadIfChanged() {
		t.Fatal("a broken config must not be applied")
	}
	after := store.Snapshot()
	if after.DefaultPlatform != before.DefaultPlatform || after.DefaultQuality != before.DefaultQuality {
		t.Fatalf("broken reload changed settings: before=%+v after=%+v", before, after)
	}
	if store.LastError() == "" {
		t.Error("expected the reload error to be recorded")
	}

	// The broken file must not be re-parsed on every call: the stat is advanced.
	if store.ReloadIfChanged() {
		t.Fatal("the same broken file must not trigger a second parse")
	}
}

func TestSettingsStoreApplyUpdatesImmediately(t *testing.T) {
	path := writeTempConfig(t, reloadBaseConfig)
	store := newStoreForTest(t, path)

	next, previous, err := store.Apply(func(settings *RuntimeSettings) error {
		settings.DefaultPlatform = "kuwo"
		settings.DefaultQuality = 3 // hires
		return nil
	})
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	if next.DefaultPlatform != "kuwo" || previous.DefaultPlatform != "netease" {
		t.Fatalf("unexpected before/after: %+v -> %+v", previous, next)
	}
	if got := store.Snapshot().DefaultPlatform; got != "kuwo" {
		t.Fatalf("snapshot = %q, want kuwo", got)
	}
}

func TestSettingsStoreApplyRollsBackOnError(t *testing.T) {
	path := writeTempConfig(t, reloadBaseConfig)
	store := newStoreForTest(t, path)
	before := store.Snapshot()

	_, _, err := store.Apply(func(settings *RuntimeSettings) error {
		settings.DefaultPlatform = "changed"
		return os.ErrInvalid
	})
	if err == nil {
		t.Fatal("expected an error")
	}
	if store.Snapshot().DefaultPlatform != before.DefaultPlatform {
		t.Fatalf("a failed mutation must not be applied, got %q", store.Snapshot().DefaultPlatform)
	}
}
