package id3

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/liuran001/MusicBot-Go/bot/platform"
)

// LyricsSource is the slice of platform.Platform a LyricsTagProvider needs.
//
// Narrowing it to Name+GetLyrics has two effects: every plugin already
// satisfies it, and the provider can be exercised in tests without building a
// whole platform stub.
type LyricsSource interface {
	Name() string
	GetLyrics(ctx context.Context, trackID string) (*platform.Lyrics, error)
}

// LyricsTagProvider embeds the platform's own lyrics when download_music writes
// tags, so the audio file carries its lyric like commercial downloaders do.
//
// It is deliberately best-effort: a missing lyric, an unauthenticated client or
// an unsupported track must leave the download untouched. Only the lyrics are
// returned — title/artist/album/track fields already come from the resolved
// track, and returning them again would just overwrite identical values.
type LyricsTagProvider struct {
	source LyricsSource
}

// NewLyricsTagProvider adapts a platform's GetLyrics into an ID3TagProvider.
func NewLyricsTagProvider(source LyricsSource) *LyricsTagProvider {
	return &LyricsTagProvider{source: source}
}

var _ ID3TagProvider = (*LyricsTagProvider)(nil)

// GetTagData fetches lyrics for the track and hands them to the tag writer.
//
// nil, nil means "nothing to merge" and is the normal answer for instrumental
// tracks, anonymous clients and platforms with no lyric for this ID: the
// download continues and only the LYRICS field stays empty.
func (p *LyricsTagProvider) GetTagData(ctx context.Context, track *platform.Track, _ *platform.DownloadInfo) (*TagData, error) {
	if p == nil || p.source == nil || track == nil {
		return nil, nil
	}
	trackID := strings.TrimSpace(track.ID)
	if trackID == "" {
		return nil, nil
	}

	lyrics, err := p.source.GetLyrics(ctx, trackID)
	if err != nil || lyrics == nil {
		return nil, nil
	}
	text := lyricTagText(lyrics)
	if text == "" {
		return nil, nil
	}
	return &TagData{Lyrics: text}, nil
}

// lyricTagText renders a platform payload into tag content.
//
// Platforms disagree about Plain: the interface documents it as timestamp-free,
// but qqmusic/kugou/musiclib fill it with the raw LRC document (headers
// included). When it already carries timestamps, keep that document verbatim —
// rebuilding from Timestamped would drop [ti:]/[offset:] headers and lose the
// platform's exact wording. Otherwise rebuild LRC from the timed lines, and
// fall back to Plain for lyrics that genuinely have no timing.
//
// Translation/roma side-tracks are intentionally not merged: the tag holds the
// original lyric, matching the NetEase provider's behaviour.
func lyricTagText(lyrics *platform.Lyrics) string {
	if lyrics == nil {
		return ""
	}
	plain := strings.TrimSpace(lyrics.Plain)
	if plain != "" && lrcTimestampRe.MatchString(plain) {
		return platform.NormalizeLRCTimestamps(plain)
	}
	if lrc := renderLRCLines(lyrics.Timestamped); lrc != "" {
		return lrc
	}
	return plain
}

// lrcTimestampRe matches an LRC timestamp such as [01:02.34] or [1:02.345].
var lrcTimestampRe = regexp.MustCompile(`\[\d{1,3}:\d{1,2}(?:[.:]\d{1,3})?\]`)

// renderLRCLines rebuilds `[mm:ss.xx]text` lines from the parsed lyric track.
// Centiseconds are rounded once, then split into minutes/seconds so a value
// like 59.999s carries into 01:00.00 instead of printing "00:60.00".
func renderLRCLines(lines []platform.LyricLine) string {
	var b strings.Builder
	for _, line := range lines {
		text := strings.TrimSpace(line.Text)
		if text == "" {
			continue
		}
		centis := int64((line.Time + 5*time.Millisecond) / (10 * time.Millisecond))
		if centis < 0 {
			centis = 0
		}
		minutes := centis / 6000
		rest := centis % 6000
		fmt.Fprintf(&b, "[%02d:%02d.%02d]%s\n", minutes, rest/100, rest%100, text)
	}
	return strings.TrimRight(b.String(), "\n")
}
