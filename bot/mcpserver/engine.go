package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"sync"

	"github.com/liuran001/MusicBot-Go/bot/core"
	"github.com/liuran001/MusicBot-Go/bot/platform"
)

// Engine is the Telegram-free music pipeline: it turns arbitrary user input
// (a platform URL, a share link, a bare track ID, or a search phrase) into
// platform calls, and exposes just enough of each result for an MCP client.
type Engine struct {
	core *core.Core

	// store overrides core.Settings() when an embedder or test supplies its own
	// settings source.
	store *core.SettingsStore

	// gates serializes downloads for platforms that share a single external
	// resource (Apple Music's FairPlay wrapper). See SerialDownloadGate.
	gatesMu sync.Mutex
	gates   map[string]chan struct{}

	// batches holds the live batch jobs this process started. batch_status can
	// still read a finished job off disk, so the map is a convenience rather
	// than the record of truth.
	batchOnce sync.Once
	batches   *batchRegistry

	httpOnce   sync.Once
	httpClient *http.Client
}

// NewEngine wraps a fully assembled core.
func NewEngine(c *core.Core) *Engine {
	return &Engine{core: c, gates: make(map[string]chan struct{})}
}

// Core exposes the underlying runtime (used by the server for metadata).
func (e *Engine) Core() *core.Core { return e.core }

// Resolved is one resolved track plus the routing that produced it.
type Resolved struct {
	PlatformName string
	Platform     platform.Platform
	TrackID      string
	Track        *platform.Track
	// ResolvedBy records how the input was understood: "url", "text", "id" or
	// "search". An MCP client can use it to tell an exact link from a guess.
	ResolvedBy string
}

// Resolve maps free-form input to a platform track.
//
// Order of attempts, mirroring the bot's behaviour without its chat context:
//  1. an explicit platform hint is honoured first (URL match, then bare ID,
//     then keyword search limited to that platform);
//  2. otherwise every registered platform gets a chance to claim the input as
//     its own URL;
//  3. then platform-specific text matchers (short links, share codes);
//  4. finally the input is treated as a search phrase on the default platform,
//     falling back to the configured fallback platform.
func (e *Engine) Resolve(ctx context.Context, input, platformHint string) (*Resolved, error) {
	e.refreshSettings()
	input = strings.TrimSpace(input)
	if input == "" {
		return nil, errors.New("input is empty: pass a track URL, a share link, a track ID, or a search phrase")
	}

	// Share links (v.douyin.com, b23.tv, 163cn.tv, ...) carry no track ID: they
	// only become usable after the HTTP redirect. This used to be done by the
	// Telegram handler, so without it a pasted share link silently fell through
	// to a keyword search.
	input = e.maybeResolveShortLink(ctx, input)

	if hint := strings.TrimSpace(platformHint); hint != "" {
		name, plat := e.lookupPlatform(hint)
		if plat == nil {
			return nil, fmt.Errorf("unknown platform %q (call list_platforms to see what is available)", hint)
		}
		if trackID, ok := matchOnPlatform(plat, input); ok {
			return e.loadTrack(ctx, name, plat, trackID, "url")
		}
		if looksLikeTrackID(input) {
			if resolved, err := e.loadTrack(ctx, name, plat, input, "id"); err == nil {
				return resolved, nil
			}
		}
		return e.searchOnPlatform(ctx, name, plat, input)
	}

	if name, trackID, ok := e.core.PlatformManager.MatchURL(input); ok {
		if plat := e.core.PlatformManager.Get(name); plat != nil {
			return e.loadTrack(ctx, name, plat, trackID, "url")
		}
	}
	if name, trackID, ok := e.core.PlatformManager.MatchText(input); ok {
		if plat := e.core.PlatformManager.Get(name); plat != nil {
			return e.loadTrack(ctx, name, plat, trackID, "text")
		}
	}

	return e.searchDefault(ctx, input)
}

func (e *Engine) lookupPlatform(hint string) (string, platform.Platform) {
	manager := e.core.PlatformManager
	if name, ok := manager.ResolveAlias(hint); ok {
		if plat := manager.Get(name); plat != nil {
			return name, plat
		}
	}
	cleaned := strings.ToLower(strings.TrimSpace(hint))
	if plat := manager.Get(cleaned); plat != nil {
		return cleaned, plat
	}
	return "", nil
}

func (e *Engine) loadTrack(ctx context.Context, name string, plat platform.Platform, trackID, how string) (*Resolved, error) {
	track, err := plat.GetTrack(ctx, trackID)
	if err != nil {
		return nil, err
	}
	if track == nil {
		return nil, fmt.Errorf("%s: track %q not found", name, trackID)
	}
	normalizeTrack(track, name, trackID)
	return &Resolved{PlatformName: name, Platform: plat, TrackID: trackID, Track: track, ResolvedBy: how}, nil
}

func (e *Engine) searchOnPlatform(ctx context.Context, name string, plat platform.Platform, query string) (*Resolved, error) {
	if !plat.SupportsSearch() {
		return nil, fmt.Errorf("%s cannot search; pass a %s track URL or ID instead", name, name)
	}
	tracks, err := plat.Search(ctx, query, 5)
	if err != nil {
		return nil, err
	}
	if len(tracks) == 0 {
		return nil, fmt.Errorf("%s: no results for %q", name, query)
	}
	best := tracks[0]
	normalizeTrack(&best, name, best.ID)
	return &Resolved{PlatformName: name, Platform: plat, TrackID: best.ID, Track: &best, ResolvedBy: "search"}, nil
}

// searchDefault tries the default platform first and then the fallback, so a
// phrase that the default catalogue does not know still resolves.
func (e *Engine) searchDefault(ctx context.Context, query string) (*Resolved, error) {
	order := []string{e.settings().DefaultPlatform, e.settings().FallbackPlatform}
	seen := make(map[string]struct{}, len(order))
	var lastErr error
	for _, name := range order {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		if _, dup := seen[name]; dup {
			continue
		}
		seen[name] = struct{}{}
		plat := e.core.PlatformManager.Get(name)
		if plat == nil || !plat.SupportsSearch() {
			continue
		}
		resolved, err := e.searchOnPlatform(ctx, name, plat, query)
		if err == nil {
			return resolved, nil
		}
		lastErr = err
	}
	if lastErr != nil {
		return nil, fmt.Errorf("could not resolve %q as a link or a search phrase: %w", query, lastErr)
	}
	return nil, fmt.Errorf("could not resolve %q: no platform accepted it as a link and no search platform is available", query)
}

func normalizeTrack(track *platform.Track, platformName, fallbackID string) {
	if track == nil {
		return
	}
	if strings.TrimSpace(track.Platform) == "" {
		track.Platform = platformName
	}
	if strings.TrimSpace(track.ID) == "" {
		track.ID = fallbackID
	}
}

func matchOnPlatform(plat platform.Platform, input string) (string, bool) {
	if matcher, ok := plat.(platform.URLMatcher); ok {
		if trackID, matched := matcher.MatchURL(input); matched && strings.TrimSpace(trackID) != "" {
			return trackID, true
		}
	}
	if matcher, ok := plat.(platform.TextMatcher); ok {
		if trackID, matched := matcher.MatchText(input); matched && strings.TrimSpace(trackID) != "" {
			return trackID, true
		}
	}
	return "", false
}

var trackIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_:.,\-]{0,127}$`)

// looksLikeTrackID keeps bare identifiers ("186016", "BV1xx411c7mD",
// "base62:spotify-id") out of the search path, while a phrase with spaces never
// reaches here.
func looksLikeTrackID(input string) bool {
	if strings.Contains(input, "://") || strings.ContainsAny(input, " \t\n") {
		return false
	}
	return trackIDPattern.MatchString(input)
}

// qualityLadder returns the qualities to attempt, in order, for a request.
//
// Atmos is a separate rendition rather than a rung above Hi-Res, so a request
// for it starts there and then degrades along the normal ladder. Everything
// else walks down from the requested rung: platforms reject unsupported tiers
// with ErrUnsupported, and a tier they "support" may still only yield a
// preview, which the duration check rejects — both cases fall through to the
// next rung instead of failing the whole call.
func qualityLadder(requested platform.Quality) []platform.Quality {
	ladder := []platform.Quality{
		platform.QualityHiRes,
		platform.QualityLossless,
		platform.QualityHigh,
		platform.QualityStandard,
	}
	if requested == platform.QualityAtmos {
		return append([]platform.Quality{platform.QualityAtmos}, ladder...)
	}
	for i, q := range ladder {
		if q == requested {
			return ladder[i:]
		}
	}
	return ladder
}

// ParseQualityInput accepts the MCP-facing spellings plus the platform enum's
// own strings, defaulting to defaultValue when the field is empty.
func ParseQualityInput(raw string, defaultValue platform.Quality) (platform.Quality, error) {
	cleaned := strings.ToLower(strings.TrimSpace(raw))
	if cleaned == "" {
		return defaultValue, nil
	}
	switch cleaned {
	case "hi-res", "hi_res", "hires", "high-res":
		return platform.QualityHiRes, nil
	case "lossless", "flac":
		return platform.QualityLossless, nil
	case "high", "320", "320k":
		return platform.QualityHigh, nil
	case "standard", "normal", "128", "128k":
		return platform.QualityStandard, nil
	case "atmos", "dolby", "dolby-atmos":
		return platform.QualityAtmos, nil
	}
	return platform.ParseQuality(cleaned)
}

// settings returns the current runtime settings snapshot. Every request takes a
// fresh copy, so a hot reload is visible to the very next tool call; caching a
// snapshot across calls would pin the old values.
func (e *Engine) settingsStore() *core.SettingsStore {
	if e.store != nil {
		return e.store
	}
	return e.core.Settings()
}

func (e *Engine) settings() core.RuntimeSettings {
	if store := e.settingsStore(); store != nil {
		return store.Snapshot()
	}
	return core.RuntimeSettings{}
}

// refreshSettings picks up edits made to config.ini on disk. Cheap: one stat per
// call, and a re-parse only when mtime or size moved.
func (e *Engine) refreshSettings() {
	if store := e.settingsStore(); store != nil {
		store.ReloadIfChanged()
	}
}
