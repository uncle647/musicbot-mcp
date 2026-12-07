package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const persistFixture = `# 顶部注释，必须保留
DefaultPlatform = netease
DefaultQuality = high

# 小节之前的注释
[plugins.netease]
music_u = keep-me

[plugins.qqmusic]
cookie = also-keep
`

func TestPersistTopLevelKeysUpdatesExistingKeys(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.ini")
	if err := os.WriteFile(path, []byte(persistFixture), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}

	conf, err := Load(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if err := conf.PersistTopLevelKeys(map[string]string{
		"DefaultPlatform": "kuwo",
		"DefaultQuality":  "lossless",
	}); err != nil {
		t.Fatalf("persist: %v", err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	content := string(data)

	if !strings.Contains(content, "DefaultPlatform = kuwo") {
		t.Errorf("root key not updated:\n%s", content)
	}
	if !strings.Contains(content, "DefaultQuality = lossless") {
		t.Errorf("root key not updated:\n%s", content)
	}
	if !strings.Contains(content, "# 顶部注释，必须保留") || !strings.Contains(content, "# 小节之前的注释") {
		t.Errorf("comments were dropped:\n%s", content)
	}
	if !strings.Contains(content, "music_u = keep-me") || !strings.Contains(content, "cookie = also-keep") {
		t.Errorf("plugin sections were modified:\n%s", content)
	}
	if strings.Count(content, "DefaultPlatform") != 1 {
		t.Errorf("key duplicated:\n%s", content)
	}

	// The in-memory config must agree with the file it just wrote.
	if got := conf.GetString("DefaultPlatform"); got != "kuwo" {
		t.Errorf("in-memory value = %q, want kuwo", got)
	}
}

func TestPersistTopLevelKeysAppendsMissingKeys(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.ini")
	if err := os.WriteFile(path, []byte(persistFixture), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}

	conf, err := Load(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if err := conf.PersistTopLevelKeys(map[string]string{
		"DefaultLyricIncludeTranslation": "on",
		"DownloadProxy":                  "http://127.0.0.1:7890",
	}); err != nil {
		t.Fatalf("persist: %v", err)
	}

	content := string(readFile(t, path))
	if !strings.Contains(content, "DefaultLyricIncludeTranslation = on") {
		t.Errorf("missing key not appended:\n%s", content)
	}
	if !strings.Contains(content, "DownloadProxy = http://127.0.0.1:7890") {
		t.Errorf("missing key not appended:\n%s", content)
	}

	// Appended keys must land in the root region, before any [section] header,
	// or they would silently belong to that section.
	firstSection := strings.Index(content, "[plugins.")
	for _, key := range []string{"DefaultLyricIncludeTranslation = on", "DownloadProxy = http://127.0.0.1:7890"} {
		if idx := strings.Index(content, key); idx < 0 || idx > firstSection {
			t.Errorf("%q landed after the first section header:\n%s", key, content)
		}
	}

	// The file still parses and the new values are readable.
	reloaded, err := Load(path)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if got := reloaded.GetString("DownloadProxy"); got != "http://127.0.0.1:7890" {
		t.Errorf("DownloadProxy = %q, want http://127.0.0.1:7890", got)
	}
	if got := reloaded.GetString("DefaultLyricIncludeTranslation"); got != "on" {
		t.Errorf("DefaultLyricIncludeTranslation = %q, want on", got)
	}
}

func readFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return data
}
