package mcpserver

import (
	"context"
	"fmt"
	"strings"
	"time"

	lyricpkg "github.com/liuran001/MusicBot-Go/bot/lyric"
	"github.com/liuran001/MusicBot-Go/bot/platform"
)

// LyricsOptions describes one lyrics request.
type LyricsOptions struct {
	Input    string
	Platform string
	Format   string
	// IncludeTranslation is tri-state on purpose. A nil value means "leave it to
	// the format": the lyric package merges the translation track by default for
	// spl/ttml/amjson/ass/lqe and does not for lrc/txt/srt. Passing a concrete
	// bool either way overrides that per-format default.
	IncludeTranslation *bool
	IncludeRoma        bool
	RomaFirst          bool
}

// LyricsResult is the rendered lyrics document plus the metadata an MCP client
// needs to present it.
type LyricsResult struct {
	Platform       string   `json:"platform"`
	TrackID        string   `json:"track_id"`
	Title          string   `json:"title"`
	Artists        []string `json:"artists,omitempty"`
	Format         string   `json:"format"`
	Extension      string   `json:"extension"`
	Content        string   `json:"content"`
	HasTranslation bool     `json:"has_translation"`
	HasRoma        bool     `json:"has_roma"`
	HasWordTiming  bool     `json:"has_word_timing"`
	LineCount      int      `json:"line_count"`
	Source         string   `json:"source,omitempty"`
}

// Lyrics fetches and renders lyrics in the requested format.
func (e *Engine) Lyrics(ctx context.Context, opts LyricsOptions) (*LyricsResult, error) {
	resolved, err := e.Resolve(ctx, opts.Input, opts.Platform)
	if err != nil {
		return nil, err
	}
	return e.lyricsResolved(ctx, resolved, opts)
}

// lyricsResolved renders lyrics for a track that was already routed. Batch jobs
// reach this directly when the track list came from a playlist, which saves one
// GetTrack round trip per track.
func (e *Engine) lyricsResolved(ctx context.Context, resolved *Resolved, opts LyricsOptions) (*LyricsResult, error) {
	if !resolved.Platform.SupportsLyrics() {
		return nil, fmt.Errorf("platform %s does not provide lyrics", resolved.PlatformName)
	}

	lyrics, err := resolved.Platform.GetLyrics(ctx, resolved.TrackID)
	if err != nil {
		return nil, err
	}
	if lyrics == nil {
		return nil, fmt.Errorf("%s returned no lyrics for %q", resolved.PlatformName, resolved.Track.Title)
	}

	payload := lyricPayloadFrom(lyrics, resolved.PlatformName)
	format := lyricpkg.NormalizeFormat(opts.Format)
	if strings.TrimSpace(opts.Format) == "" {
		format = lyricpkg.NormalizeFormat(e.settings().DefaultLyricFormat)
	}

	// Server-level defaults, mirroring the per-user toggles the bot persisted.
	// A nil from the caller means "I did not ask"; only then does the configured
	// default apply, and only if the operator set one (auto keeps the format's
	// own behaviour).
	includeTranslation := opts.IncludeTranslation
	if includeTranslation == nil {
		includeTranslation = e.settings().IncludeTranslation
	}
	includeRoma := opts.IncludeRoma
	if !includeRoma && e.settings().IncludeRoma != nil {
		includeRoma = *e.settings().IncludeRoma
	}

	// IncludeTranslation stays nil when neither the caller nor the config asked,
	// which lets the lyric package apply each format's own default (see
	// defaultsIncludeTranslation in bot/lyric). Handing it a pointer here used to
	// force "off", silently stripping translations from SPL/ASS/TTML/LQE/AMJSON.
	content := lyricpkg.Convert(payload, format, lyricpkg.Options{
		IncludeTranslation: includeTranslation,
		IncludeRoma:        includeRoma,
		RomaFirst:          opts.RomaFirst,
	})
	if strings.TrimSpace(content) == "" {
		if strings.TrimSpace(payload.Lyric) == "" {
			return nil, fmt.Errorf("%s returned lyrics for %q but they are empty in format %q", resolved.PlatformName, resolved.Track.Title, format)
		}
		// Something came back, it just has no timeline. Several catalogues serve
		// tagless plain text (kuwo does), and every timing-dependent format then
		// renders nothing. Say which formats still work instead of echoing the
		// requested one back as "empty".
		return nil, fmt.Errorf("%s lyrics for %q carry no time codes, so format %q renders empty; request \"txt\", \"raw\" or \"lrc\" instead", resolved.PlatformName, resolved.Track.Title, format)
	}

	return &LyricsResult{
		Platform:  resolved.PlatformName,
		TrackID:   resolved.TrackID,
		Title:     resolved.Track.Title,
		Artists:   artistNames(resolved.Track),
		Format:    format,
		Extension: lyricpkg.FileExtension(format),
		Content:   content,
		// Report whether a side-track actually renders, not whether the raw field
		// is non-empty. Providers routinely fill the translation slot with
		// credit lines ("作词 : X"), which the converter drops — claiming
		// has_translation there sends clients chasing a document that is empty.
		HasTranslation: strings.TrimSpace(lyricpkg.Convert(payload, "trans", lyricpkg.Options{})) != "",
		HasRoma:        strings.TrimSpace(lyricpkg.Convert(payload, "roma", lyricpkg.Options{})) != "",
		HasWordTiming:  lyricpkg.HasWordTiming(payload),
		LineCount:      countLines(content),
		Source:         payload.Source,
	}, nil
}

// lyricPayloadFrom mirrors the bot's lyric handler: prefer a plain LRC track,
// synthesise one from timestamped lines when the platform only supplies those,
// and pass every native word-timed track through untouched.
func lyricPayloadFrom(lyrics *platform.Lyrics, platformName string) lyricpkg.Payload {
	if lyrics == nil {
		return lyricpkg.Payload{}
	}
	plain := strings.TrimSpace(lyrics.Plain)
	if plain == "" && len(lyrics.Timestamped) > 0 {
		plain = buildLRCFromTimestamped(lyrics.Timestamped)
	} else if plain != "" {
		plain = platform.NormalizeLRCTimestamps(lyrics.Plain)
	}

	source := platformName
	if source == "qqmusic" {
		source = "tencent"
	}
	return lyricpkg.Payload{
		Lyric:       plain,
		Translation: lyrics.Translation,
		Roma:        lyrics.Roma,
		RawYRC:      lyrics.RawYRC,
		RawQRC:      lyrics.RawQRC,
		RawLYS:      lyrics.RawLYS,
		RawTTML:     lyrics.RawTTML,
		Source:      source,
	}
}

func buildLRCFromTimestamped(lines []platform.LyricLine) string {
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		text := strings.TrimSpace(line.Text)
		if text == "" {
			continue
		}
		out = append(out, fmt.Sprintf("[%s]%s", formatLyricTimestamp(line.Time), text))
	}
	return strings.Join(out, "\n")
}

func formatLyricTimestamp(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	total := int(d.Milliseconds())
	minutes := total / 60000
	seconds := (total % 60000) / 1000
	centis := (total % 1000) / 10
	return fmt.Sprintf("%02d:%02d.%02d", minutes, seconds, centis)
}

func countLines(content string) int {
	trimmed := strings.TrimSpace(content)
	if trimmed == "" {
		return 0
	}
	return len(strings.Split(trimmed, "\n"))
}

// lyricFormatList renders the formats the lyric package can produce. The MCP
// tool description is built from it so the documented list cannot drift away
// from what actually renders (SPL was missing from the first cut of this
// server's docs for exactly that reason).
func lyricFormatList() string {
	return strings.Join(lyricpkg.SupportedFormats, " | ")
}
