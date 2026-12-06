package mcpserver

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/liuran001/MusicBot-Go/bot/core"
	"github.com/liuran001/MusicBot-Go/bot/platform"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// ---------------------------------------------------------------------------
// short links
// ---------------------------------------------------------------------------

func TestExtractURLFromShareText(t *testing.T) {
	cases := map[string]string{
		"https://v.douyin.com/iRNBho6u/": "https://v.douyin.com/iRNBho6u/",
		"3.21 复制打开抖音，看看【某人的作品】https://v.douyin.com/abc123/ 01/23": "https://v.douyin.com/abc123/",
		"看这个 https://b23.tv/abc。": "https://b23.tv/abc",
		"没有链接":                    "",
		"":                        "",
	}
	for in, want := range cases {
		if got := extractURL(in); got != want {
			t.Errorf("extractURL(%q) = %q, want %q", in, got, want)
		}
	}
}

type shortLinkStub struct {
	*stubPlatform
	hosts []string
}

func (s shortLinkStub) ShortLinkHosts() []string { return s.hosts }

func TestShortLinkHostIndexUsesPlatformDeclarations(t *testing.T) {
	engine := newTestEngine(t,
		shortLinkStub{stubPlatform: &stubPlatform{name: "douyin"}, hosts: []string{"v.douyin.com"}},
		shortLinkStub{stubPlatform: &stubPlatform{name: "bilibili"}, hosts: []string{"b23.tv", "bili2233.cn"}},
		&stubPlatform{name: "plain"},
	)

	index := engine.shortLinkHostIndex()
	if index["v.douyin.com"] != "douyin" {
		t.Fatalf("v.douyin.com -> %q, want douyin", index["v.douyin.com"])
	}
	if index["b23.tv"] != "bilibili" || index["bili2233.cn"] != "bilibili" {
		t.Fatalf("bilibili hosts not indexed: %v", index)
	}
	if _, ok := index["music.163.com"]; ok {
		t.Fatalf("a non-short-link host must not be indexed: %v", index)
	}
}

func TestNonShortLinkInputSkipsNetwork(t *testing.T) {
	engine := newTestEngine(t, shortLinkStub{stubPlatform: &stubPlatform{name: "douyin"}, hosts: []string{"v.douyin.com"}})
	const direct = "https://music.163.com/song?id=186016"
	if got := engine.maybeResolveShortLink(context.Background(), direct); got != direct {
		t.Fatalf("a canonical URL must pass through untouched, got %q", got)
	}
}

// ---------------------------------------------------------------------------
// serial download gate
// ---------------------------------------------------------------------------

type serialStub struct{ *stubPlatform }

func (serialStub) NeedsSerialDownload(string, platform.Quality) bool { return true }

func TestSerialGateSerializesAcquisitions(t *testing.T) {
	stub := &stubPlatform{name: "applemusic"}
	engine := newTestEngine(t, serialStub{stubPlatform: stub})

	release1, err := engine.acquireSerialGate(context.Background(), serialStub{stubPlatform: stub}, "applemusic", "1", platform.QualityLossless)
	if err != nil {
		t.Fatalf("first acquire: %v", err)
	}
	if release1 == nil {
		t.Fatal("a platform reporting NeedsSerialDownload must hand out a gate")
	}

	// The second acquisition must block until the first is released.
	acquired := make(chan func(), 1)
	go func() {
		release2, err := engine.acquireSerialGate(context.Background(), serialStub{stubPlatform: stub}, "applemusic", "2", platform.QualityLossless)
		if err != nil {
			acquired <- nil
			return
		}
		acquired <- release2
	}()

	select {
	case <-acquired:
		t.Fatal("second acquisition returned while the gate was held")
	case <-time.After(150 * time.Millisecond):
	}

	release1()
	select {
	case release2 := <-acquired:
		if release2 == nil {
			t.Fatal("second acquisition failed after the gate was released")
		}
		release2()
	case <-time.After(2 * time.Second):
		t.Fatal("second acquisition never proceeded after release")
	}
}

func TestSerialGateSkippedWhenNotNeeded(t *testing.T) {
	stub := &stubPlatform{name: "stub"}
	engine := newTestEngine(t, stub)
	release, err := engine.acquireSerialGate(context.Background(), stub, "stub", "1", platform.QualityHigh)
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	if release != nil {
		t.Fatal("a platform without SerialDownloadGate must not take a gate")
	}
}

// ---------------------------------------------------------------------------
// lyric defaults from config
// ---------------------------------------------------------------------------

func TestConfiguredLyricDefaultsApply(t *testing.T) {
	on := true
	engine := newTestEngine(t, &stubPlatform{
		name:   "stub",
		tracks: []platform.Track{sampleTrack("1", "Song")},
		lyrics: &platform.Lyrics{
			Plain:       "[00:01.00]hello",
			Translation: "[00:01.00]你好",
		},
	})
	engine.store = core.NewSettingsStoreFromValues(core.RuntimeSettings{DefaultPlatform: "stub", FallbackPlatform: "stub", DefaultQuality: platform.QualityHigh, DefaultLyricFormat: "lrc", IncludeTranslation: &on})

	// lrc does not merge translations by default; the server-level default must
	// turn it on for callers that do not pass include_translation.
	result, err := engine.Lyrics(context.Background(), LyricsOptions{Input: "1", Platform: "stub", Format: "lrc"})
	if err != nil {
		t.Fatalf("lyrics: %v", err)
	}
	if !strings.Contains(result.Content, "你好") {
		t.Fatalf("configured default should have merged the translation:\n%s", result.Content)
	}

	// An explicit caller choice still wins.
	off := false
	explicit, err := engine.Lyrics(context.Background(), LyricsOptions{
		Input:              "1",
		Platform:           "stub",
		Format:             "lrc",
		IncludeTranslation: &off,
	})
	if err != nil {
		t.Fatalf("lyrics: %v", err)
	}
	if strings.Contains(explicit.Content, "你好") {
		t.Fatalf("explicit false must override the configured default:\n%s", explicit.Content)
	}
}

func TestAutoLyricDefaultLeavesFormatBehaviour(t *testing.T) {
	engine := newTestEngine(t, &stubPlatform{
		name:   "stub",
		tracks: []platform.Track{sampleTrack("1", "Song")},
		lyrics: &platform.Lyrics{
			Plain:       "[00:01.00]hello",
			Translation: "[00:01.00]你好",
		},
	})
	engine.store = core.NewSettingsStoreFromValues(core.RuntimeSettings{DefaultPlatform: "stub", FallbackPlatform: "stub", DefaultQuality: platform.QualityHigh, DefaultLyricFormat: "lrc"}) // auto

	spl, err := engine.Lyrics(context.Background(), LyricsOptions{Input: "1", Platform: "stub", Format: "spl"})
	if err != nil {
		t.Fatalf("lyrics: %v", err)
	}
	if !strings.Contains(spl.Content, "你好") {
		t.Fatalf("auto should keep SPL's own merge-by-default:\n%s", spl.Content)
	}

	lrc, err := engine.Lyrics(context.Background(), LyricsOptions{Input: "1", Platform: "stub", Format: "lrc"})
	if err != nil {
		t.Fatalf("lyrics: %v", err)
	}
	if strings.Contains(lrc.Content, "你好") {
		t.Fatalf("auto should keep LRC's single-track default:\n%s", lrc.Content)
	}
}

// ---------------------------------------------------------------------------
// artist / episodes / platform status
// ---------------------------------------------------------------------------

type artistStub struct {
	*stubPlatform
	artist *platform.Artist
	count  int
}

func (a artistStub) MatchArtistURL(rawURL string) (string, bool) {
	if strings.HasPrefix(rawURL, "artist://") {
		return strings.TrimPrefix(rawURL, "artist://"), true
	}
	return "", false
}

func (a artistStub) GetArtistDetails(context.Context, string) (*platform.Artist, int, error) {
	return a.artist, a.count, nil
}

func TestGetArtistTool(t *testing.T) {
	stub := artistStub{
		stubPlatform: &stubPlatform{name: "stub", tracks: []platform.Track{sampleTrack("1", "Song")}},
		artist:       &platform.Artist{ID: "a1", Platform: "stub", Name: "Some Artist", URL: "https://example.test/a1"},
		count:        42,
	}
	engine := newTestEngine(t, stub)
	session := connectTestClient(t, engine)

	call, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "get_artist", Arguments: map[string]any{"input": "artist://a1"}})
	if err != nil {
		t.Fatalf("call: %v", err)
	}
	if call.IsError {
		t.Fatalf("tool error: %s", firstText(t, call))
	}

	var out GetArtistOutput
	if err := json.Unmarshal([]byte(firstText(t, call)), &out); err != nil {
		t.Fatal(err)
	}
	if out.Artist.Name != "Some Artist" || out.Artist.TrackCount != 42 {
		t.Fatalf("unexpected artist: %+v", out.Artist)
	}
}

type episodeStub struct {
	*stubPlatform
	episodes []platform.Episode
}

func (e episodeStub) ListEpisodes(context.Context, string) ([]platform.Episode, error) {
	return e.episodes, nil
}

func TestListEpisodesTool(t *testing.T) {
	stub := episodeStub{
		stubPlatform: &stubPlatform{name: "bilibili", tracks: []platform.Track{sampleTrack("BV1xx_p1", "Video")}},
		episodes: []platform.Episode{
			{Index: 1, Title: "P1", TrackID: "BV1xx_p1", Duration: 90 * time.Second},
			{Index: 2, Title: "P2", TrackID: "BV1xx_p2"},
		},
	}
	engine := newTestEngine(t, stub)
	session := connectTestClient(t, engine)

	call, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "list_episodes", Arguments: map[string]any{"input": "BV1xx_p1", "platform": "bilibili"}})
	if err != nil {
		t.Fatalf("call: %v", err)
	}
	if call.IsError {
		t.Fatalf("tool error: %s", firstText(t, call))
	}

	var out ListEpisodesOutput
	if err := json.Unmarshal([]byte(firstText(t, call)), &out); err != nil {
		t.Fatal(err)
	}
	if out.Count != 2 || out.Episodes[1].TrackID != "BV1xx_p2" {
		t.Fatalf("unexpected episodes: %+v", out)
	}
}

type accountStub struct {
	*stubPlatform
	status platform.AccountStatus
}

func (a accountStub) AccountStatus(context.Context) (platform.AccountStatus, error) {
	return a.status, nil
}

func (a accountStub) GetAutoRenewStatus(context.Context) (platform.AutoRenewStatus, error) {
	return platform.AutoRenewStatus{Enabled: true, Interval: time.Hour}, nil
}

func TestPlatformStatusTool(t *testing.T) {
	stub := accountStub{
		stubPlatform: &stubPlatform{name: "netease"},
		status:       platform.AccountStatus{Platform: "netease", LoggedIn: true, Nickname: "tester", AuthMode: "cookie"},
	}
	engine := newTestEngine(t, stub)
	session := connectTestClient(t, engine)

	call, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "platform_status", Arguments: map[string]any{"platform": "netease"}})
	if err != nil {
		t.Fatalf("call: %v", err)
	}
	if call.IsError {
		t.Fatalf("tool error: %s", firstText(t, call))
	}

	var out PlatformStatusOutput
	if err := json.Unmarshal([]byte(firstText(t, call)), &out); err != nil {
		t.Fatal(err)
	}
	if out.Count != 1 || !out.Platforms[0].LoggedIn || out.Platforms[0].Nickname != "tester" {
		t.Fatalf("unexpected status: %+v", out)
	}
	if out.Platforms[0].AutoRenew == nil || !out.Platforms[0].AutoRenew.Enabled {
		t.Fatalf("auto renew not reported: %+v", out.Platforms[0])
	}
}

// ---------------------------------------------------------------------------
// settings tools
// ---------------------------------------------------------------------------

func TestUpdateSettingsAppliesWithoutRestart(t *testing.T) {
	engine := newTestEngine(t, &stubPlatform{name: "stub"})
	session := connectTestClient(t, engine)

	call, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "update_settings",
		Arguments: map[string]any{
			"default_quality":      "lossless",
			"include_translation":  "on",
			"default_lyric_format": "spl",
			"persist":              false,
		},
	})
	if err != nil {
		t.Fatalf("call: %v", err)
	}
	if call.IsError {
		t.Fatalf("tool error: %s", firstText(t, call))
	}

	var out UpdateSettingsOutput
	if err := json.Unmarshal([]byte(firstText(t, call)), &out); err != nil {
		t.Fatal(err)
	}
	if out.Settings.DefaultQuality != "lossless" {
		t.Errorf("default_quality = %q, want lossless", out.Settings.DefaultQuality)
	}
	if out.Settings.IncludeTranslation != "on" {
		t.Errorf("include_translation = %q, want on", out.Settings.IncludeTranslation)
	}
	if len(out.Changed) != 3 {
		t.Errorf("changed = %v, want three fields", out.Changed)
	}

	// The very next call must see the new values: no restart, no reload.
	read, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "get_settings", Arguments: map[string]any{}})
	if err != nil {
		t.Fatalf("call: %v", err)
	}
	var view SettingsView
	if err := json.Unmarshal([]byte(firstText(t, read)), &view); err != nil {
		t.Fatal(err)
	}
	if view.DefaultQuality != "lossless" || view.DefaultLyricFormat != "spl" || view.IncludeTranslation != "on" {
		t.Fatalf("settings did not stick: %+v", view)
	}
	if view.RestartRequired == nil || view.HotReloadable == nil {
		t.Fatalf("expected the reloadable/restart split to be reported: %+v", view)
	}
}

func TestUpdateSettingsRejectsBadValues(t *testing.T) {
	engine := newTestEngine(t, &stubPlatform{name: "stub"})
	session := connectTestClient(t, engine)

	before := settingsView(engine)

	for name, args := range map[string]map[string]any{
		"unknown platform": {"default_platform": "does-not-exist"},
		"bad quality":      {"default_quality": "ultra-mega"},
		"bad tri-state":    {"include_roma": "maybe"},
	} {
		call, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "update_settings", Arguments: args})
		if err != nil {
			t.Fatalf("%s: call: %v", name, err)
		}
		if !call.IsError {
			t.Errorf("%s: expected an error result", name)
		}
	}

	after := settingsView(engine)
	if before.DefaultPlatform != after.DefaultPlatform ||
		before.DefaultQuality != after.DefaultQuality ||
		before.DefaultLyricFormat != after.DefaultLyricFormat ||
		before.IncludeTranslation != after.IncludeTranslation ||
		before.IncludeRoma != after.IncludeRoma {
		t.Fatalf("a rejected update must leave settings untouched:\nbefore=%+v\nafter=%+v", before, after)
	}
}
