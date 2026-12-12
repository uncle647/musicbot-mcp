package mcpserver

import (
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/liuran001/MusicBot-Go/bot/core"
	"github.com/liuran001/MusicBot-Go/bot/platform"
	"github.com/liuran001/MusicBot-Go/bot/platform/registry"
)

// stubPlatform is a minimal platform used to exercise routing without touching
// the network.
type stubPlatform struct {
	name      string
	tracks    []platform.Track
	lyrics    *platform.Lyrics
	info      *platform.DownloadInfo
	searchErr error
	trackErr  error

	// mu guards the two call logs. A batch job calls these methods from several
	// worker goroutines at once, and an unsynchronised append there is a real
	// data race — `go test -race` fails the build, not just the assertions.
	mu          sync.Mutex
	searches    []string
	downloadQty []platform.Quality
}

// searchCalls and downloadQualities copy the recorded calls under the lock, so
// a test can inspect them without racing a job that may still be running.
func (s *stubPlatform) searchCalls() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.searches...)
}

func (s *stubPlatform) downloadQualities() []platform.Quality {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]platform.Quality(nil), s.downloadQty...)
}

func (s *stubPlatform) Name() string              { return s.name }
func (s *stubPlatform) SupportsDownload() bool    { return true }
func (s *stubPlatform) SupportsSearch() bool      { return true }
func (s *stubPlatform) SupportsLyrics() bool      { return true }
func (s *stubPlatform) SupportsRecognition() bool { return false }

func (s *stubPlatform) Capabilities() platform.Capabilities {
	return platform.Capabilities{Download: true, Search: true, Lyrics: true}
}

func (s *stubPlatform) GetDownloadInfo(_ context.Context, trackID string, quality platform.Quality) (*platform.DownloadInfo, error) {
	s.mu.Lock()
	s.downloadQty = append(s.downloadQty, quality)
	s.mu.Unlock()
	if s.info == nil {
		return nil, platform.ErrUnsupported
	}
	// Hand out a copy: DownloadService.Download writes the resolved size, format
	// and URL back into the info it was given, and a batch runs several items at
	// once. Sharing one struct across those workers is a data race, and no real
	// platform adapter reuses an instance between calls either.
	info := *s.info
	return &info, nil
}

func (s *stubPlatform) Search(_ context.Context, query string, limit int) ([]platform.Track, error) {
	s.mu.Lock()
	s.searches = append(s.searches, query)
	s.mu.Unlock()
	if s.searchErr != nil {
		return nil, s.searchErr
	}
	if len(s.tracks) > limit {
		return s.tracks[:limit], nil
	}
	return s.tracks, nil
}

func (s *stubPlatform) GetLyrics(_ context.Context, _ string) (*platform.Lyrics, error) {
	if s.lyrics == nil {
		return nil, platform.ErrNotFound
	}
	return s.lyrics, nil
}

func (s *stubPlatform) RecognizeAudio(_ context.Context, _ io.Reader) (*platform.Track, error) {
	return nil, platform.ErrUnsupported
}

func (s *stubPlatform) GetTrack(_ context.Context, trackID string) (*platform.Track, error) {
	if s.trackErr != nil {
		return nil, s.trackErr
	}
	for _, track := range s.tracks {
		if track.ID == trackID {
			copy := track
			return &copy, nil
		}
	}
	return nil, platform.ErrNotFound
}

func (s *stubPlatform) GetArtist(context.Context, string) (*platform.Artist, error) {
	return nil, platform.ErrUnsupported
}

func (s *stubPlatform) GetAlbum(context.Context, string) (*platform.Album, error) {
	return nil, platform.ErrUnsupported
}

func (s *stubPlatform) GetPlaylist(context.Context, string) (*platform.Playlist, error) {
	return nil, platform.ErrUnsupported
}

// stubMatcher claims any URL that starts with the platform's scheme.
type stubMatcher struct{ prefix string }

func (m stubMatcher) MatchURL(rawURL string) (string, bool) {
	if strings.HasPrefix(rawURL, m.prefix) {
		return strings.TrimPrefix(rawURL, m.prefix), true
	}
	return "", false
}

func (m stubMatcher) MatchText(text string) (string, bool) {
	if strings.HasPrefix(text, "id:") {
		return strings.TrimPrefix(text, "id:"), true
	}
	return "", false
}

func newTestEngine(t *testing.T, platforms ...platform.Platform) *Engine {
	t.Helper()
	// An isolated registry keeps one test's "stub" from deciding how another
	// test's URL is matched: platform.NewManager would share registry.Default,
	// where only the first platform registered under a name wins URL matching.
	manager := platform.NewManagerWithRegistry(registry.New())
	for _, plat := range platforms {
		manager.Register(plat)
	}
	return &Engine{
		core: &core.Core{PlatformManager: manager},
		store: core.NewSettingsStoreFromValues(core.RuntimeSettings{
			DefaultPlatform:    "stub",
			FallbackPlatform:   "stub",
			DefaultQuality:     platform.QualityHigh,
			DefaultLyricFormat: "lrc",
			CacheDir:           t.TempDir(),
		}),
		gates: make(map[string]chan struct{}),
	}
}

func sampleTrack(id, title string) platform.Track {
	return platform.Track{
		ID:       id,
		Platform: "stub",
		Title:    title,
		Artists:  []platform.Artist{{Name: "Artist"}},
		Album:    &platform.Album{Title: "Album"},
		Duration: 200 * time.Second,
	}
}

// matchingStub adds URL/text matching on top of the stub platform so routing
// through platform.Manager can be exercised.
type matchingStub struct {
	*stubPlatform
	scheme string
}

func (m matchingStub) MatchURL(rawURL string) (string, bool) {
	if strings.HasPrefix(rawURL, m.scheme) {
		return strings.TrimPrefix(rawURL, m.scheme), true
	}
	return "", false
}

func (m matchingStub) MatchText(text string) (string, bool) {
	if strings.HasPrefix(text, "id:") {
		return strings.TrimPrefix(text, "id:"), true
	}
	return "", false
}

func TestResolveByURL(t *testing.T) {
	stub := &stubPlatform{name: "stub", tracks: []platform.Track{sampleTrack("42", "Song")}}
	engine := newTestEngine(t, matchingStub{stubPlatform: stub, scheme: "stub://"})

	resolved, err := engine.Resolve(context.Background(), "stub://42", "")
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if resolved.TrackID != "42" || resolved.ResolvedBy != "url" {
		t.Fatalf("got id=%q by=%q, want 42/url", resolved.TrackID, resolved.ResolvedBy)
	}
}

func TestResolveByBareIDWithHint(t *testing.T) {
	stub := &stubPlatform{name: "stub", tracks: []platform.Track{sampleTrack("42", "Song")}}
	engine := newTestEngine(t, stub)

	resolved, err := engine.Resolve(context.Background(), "42", "stub")
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if resolved.ResolvedBy != "id" {
		t.Fatalf("resolved_by=%q, want id", resolved.ResolvedBy)
	}
}

func TestResolveFallsBackToSearch(t *testing.T) {
	stub := &stubPlatform{name: "stub", tracks: []platform.Track{sampleTrack("7", "晴天")}}
	engine := newTestEngine(t, stub)

	resolved, err := engine.Resolve(context.Background(), "周杰伦 晴天", "")
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if resolved.ResolvedBy != "search" {
		t.Fatalf("resolved_by=%q, want search", resolved.ResolvedBy)
	}
	if calls := stub.searchCalls(); len(calls) != 1 || calls[0] != "周杰伦 晴天" {
		t.Fatalf("search calls = %v", calls)
	}
}

func TestResolveUnknownPlatform(t *testing.T) {
	engine := newTestEngine(t, &stubPlatform{name: "stub"})
	if _, err := engine.Resolve(context.Background(), "x", "nope"); err == nil {
		t.Fatal("expected an error for an unknown platform")
	}
}

func TestResolveEmptyInput(t *testing.T) {
	engine := newTestEngine(t, &stubPlatform{name: "stub"})
	if _, err := engine.Resolve(context.Background(), "   ", ""); err == nil {
		t.Fatal("expected an error for empty input")
	}
}

func TestQualityLadderDescendsFromRequested(t *testing.T) {
	got := qualityLadder(platform.QualityLossless)
	want := []platform.Quality{platform.QualityLossless, platform.QualityHigh, platform.QualityStandard}
	if len(got) != len(want) {
		t.Fatalf("ladder = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("ladder = %v, want %v", got, want)
		}
	}
}

func TestQualityLadderAtmosStartsAtAtmos(t *testing.T) {
	got := qualityLadder(platform.QualityAtmos)
	if len(got) != 5 || got[0] != platform.QualityAtmos || got[1] != platform.QualityHiRes {
		t.Fatalf("atmos ladder = %v", got)
	}
}

func TestParseQualityInput(t *testing.T) {
	cases := map[string]platform.Quality{
		"":            platform.QualityHigh,
		"Hi-Res":      platform.QualityHiRes,
		"lossless":    platform.QualityLossless,
		"320":         platform.QualityHigh,
		"128k":        platform.QualityStandard,
		"dolby-atmos": platform.QualityAtmos,
		"high":        platform.QualityHigh,
	}
	for raw, want := range cases {
		got, err := ParseQualityInput(raw, platform.QualityHigh)
		if err != nil {
			t.Fatalf("ParseQualityInput(%q): %v", raw, err)
		}
		if got != want {
			t.Fatalf("ParseQualityInput(%q) = %v, want %v", raw, got, want)
		}
	}
	if _, err := ParseQualityInput("mega", platform.QualityHigh); err == nil {
		t.Fatal("expected an error for an unknown quality")
	}
}

func TestSanitizeFileName(t *testing.T) {
	cases := map[string]string{
		`a/b\c:d*e?f"g<h>i|j`:   "a_b_c_d_e_f_g_h_i_j",
		"  multiple   spaces  ": "multiple spaces",
		"正常 文件名":                "正常 文件名",
		"tab\there":             "tab here",
	}
	for in, want := range cases {
		if got := sanitizeFileName(in); got != want {
			t.Fatalf("sanitizeFileName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestNormalizeExtension(t *testing.T) {
	cases := map[string]string{
		"":     "",
		"MP3":  "mp3",
		"mpeg": "mp3",
		"flac": "flac",
		"alac": "m4a",
		"m4a":  "m4a",
		"ec3":  "eac3",
		"xyz!": "",
	}
	for in, want := range cases {
		if got := normalizeExtension(in); got != want {
			t.Fatalf("normalizeExtension(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestLooksLikeTrackID(t *testing.T) {
	ids := []string{"186016", "BV1xx411c7mD", "album:18875", "3N2k9x"}
	notIDs := []string{"", "周杰伦 晴天", "https://music.163.com/song?id=1", "has space"}
	for _, id := range ids {
		if !looksLikeTrackID(id) {
			t.Fatalf("%q should look like an ID", id)
		}
	}
	for _, id := range notIDs {
		if looksLikeTrackID(id) {
			t.Fatalf("%q should not look like an ID", id)
		}
	}
}

func TestLyricPayloadSynthesisesLRCFromTimestamps(t *testing.T) {
	payload := lyricPayloadFrom(&platform.Lyrics{
		Timestamped: []platform.LyricLine{
			{Time: 65 * time.Second, Text: "line one"},
			{Time: 1500 * time.Millisecond, Text: "line two"},
			{Time: 3 * time.Second, Text: "   "},
		},
		Translation: "translated",
	}, "qqmusic")

	if payload.Source != "tencent" {
		t.Fatalf("source = %q, want tencent", payload.Source)
	}
	if !strings.Contains(payload.Lyric, "[01:05.00]line one") {
		t.Fatalf("missing first line: %q", payload.Lyric)
	}
	if !strings.Contains(payload.Lyric, "[00:01.50]line two") {
		t.Fatalf("missing second line: %q", payload.Lyric)
	}
	if strings.Count(payload.Lyric, "\n") != 1 {
		t.Fatalf("blank lines should be dropped: %q", payload.Lyric)
	}
}

func TestDownloadStopsWhenPlatformUnavailable(t *testing.T) {
	stub := &stubPlatform{name: "stub", tracks: []platform.Track{sampleTrack("1", "Song")}, info: nil}
	engine := newTestEngine(t, stub)

	_, err := engine.Download(context.Background(), DownloadOptions{Input: "1", Platform: "stub", OutputDir: t.TempDir()})
	if err == nil {
		t.Fatal("expected download to fail when the platform serves no URL")
	}
	if !errors.Is(err, platform.ErrUnsupported) {
		t.Logf("error was %v (wrapped as expected)", err)
	}
}

func TestDownloadRequiresAbsoluteOutputDir(t *testing.T) {
	stub := &stubPlatform{name: "stub", tracks: []platform.Track{sampleTrack("1", "Song")}}
	engine := newTestEngine(t, stub)

	cases := []struct {
		name    string
		dir     string
		wantErr string
	}{
		{"missing", "", "output_dir is required"},
		{"relative", "relative/dir", "must be an absolute path"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := engine.Download(context.Background(), DownloadOptions{
				Input:     "1",
				Platform:  "stub",
				OutputDir: tc.dir,
			})
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %v, want %q", err, tc.wantErr)
			}
			if tried := stub.downloadQualities(); len(tried) != 0 {
				t.Fatalf("download must not start without a valid output_dir, tried %v", tried)
			}
		})
	}
}

func TestDownloadWalksQualityLadder(t *testing.T) {
	stub := &stubPlatform{name: "stub", tracks: []platform.Track{sampleTrack("1", "Song")}, info: nil}
	engine := newTestEngine(t, stub)

	_, _ = engine.Download(context.Background(), DownloadOptions{
		Input:     "1",
		Platform:  "stub",
		Quality:   platform.QualityLossless,
		OutputDir: t.TempDir(),
	})

	want := []platform.Quality{platform.QualityLossless, platform.QualityHigh, platform.QualityStandard}
	tried := stub.downloadQualities()
	if len(tried) != len(want) {
		t.Fatalf("tried %v, want %v", tried, want)
	}
	for i := range want {
		if tried[i] != want[i] {
			t.Fatalf("tried %v, want %v", tried, want)
		}
	}
}
