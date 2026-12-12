package mcpserver

// Lyric documents are materialised on disk, exactly like downloaded audio: the
// tool result carries paths and metadata, never the lyric text. That keeps a
// large library run out of the caller's context — a script can read the files —
// and makes "fetch lyrics" a batch operation instead of a transcription loop.
//
// Both get_lyrics (a synchronous, capped call) and the batch job runner use the
// helpers here, so file naming, skip/overwrite handling and atomic writes behave
// the same whichever entry point produced the file.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	lyricpkg "github.com/liuran001/MusicBot-Go/bot/lyric"
	"github.com/liuran001/MusicBot-Go/bot/platform"
)

// lyricsSaveOptions is one save request shared by the synchronous tool and the
// batch runner.
type lyricsSaveOptions struct {
	Platform           string
	Format             string
	FilenameTemplate   string
	Overwrite          bool
	IncludeTranslation *bool
	IncludeRoma        bool
	RomaFirst          bool
}

// lyricStatusSaved marks an item whose file was written by this call (as
// opposed to skipped because it already existed, or failed).
const lyricStatusSaved = "saved"

// LyricsFileResult is one saved, skipped or failed lyric document.
type LyricsFileResult struct {
	Input          string   `json:"input"`
	Status         string   `json:"status"`
	Path           string   `json:"path,omitempty"`
	Platform       string   `json:"platform,omitempty"`
	TrackID        string   `json:"track_id,omitempty"`
	Title          string   `json:"title,omitempty"`
	Artists        []string `json:"artists,omitempty"`
	Album          string   `json:"album,omitempty"`
	Format         string   `json:"format,omitempty"`
	Extension      string   `json:"extension,omitempty"`
	LineCount      int      `json:"line_count,omitempty"`
	Bytes          int64    `json:"bytes,omitempty"`
	HasTranslation bool     `json:"has_translation"`
	HasRoma        bool     `json:"has_roma"`
	HasWordTiming  bool     `json:"has_word_timing"`
	ResolvedBy     string   `json:"resolved_by,omitempty"`
	Error          string   `json:"error,omitempty"`
}

// saveLyricsInput resolves one input and writes its lyric file.
func (e *Engine) saveLyricsInput(ctx context.Context, input, outputDir string, index int, opts lyricsSaveOptions, reserver *fileReserver) LyricsFileResult {
	resolved, err := e.Resolve(ctx, input, opts.Platform)
	if err != nil {
		return LyricsFileResult{Input: input, Status: batchItemFailed, Error: err.Error()}
	}
	return e.saveLyricsResolved(ctx, input, resolved, outputDir, index, opts, reserver)
}

// saveLyricsResolved renders and writes lyrics for a track that was already
// routed. Batch jobs reach this directly for playlist tracks, which avoids one
// extra GetTrack round trip per track.
func (e *Engine) saveLyricsResolved(ctx context.Context, input string, resolved *Resolved, outputDir string, index int, opts lyricsSaveOptions, reserver *fileReserver) LyricsFileResult {
	result := LyricsFileResult{
		Input:      input,
		Platform:   resolved.PlatformName,
		TrackID:    resolved.TrackID,
		ResolvedBy: resolved.ResolvedBy,
	}
	fail := func(err error) LyricsFileResult {
		result.Status = batchItemFailed
		result.Error = err.Error()
		return result
	}

	if resolved.Platform == nil {
		return fail(fmt.Errorf("platform %q is not available", resolved.PlatformName))
	}
	if !resolved.Platform.SupportsLyrics() {
		return fail(fmt.Errorf("platform %s does not provide lyrics", resolved.PlatformName))
	}
	if resolved.Track == nil {
		return fail(fmt.Errorf("%s returned no metadata for track %q", resolved.PlatformName, resolved.TrackID))
	}

	result.Title = resolved.Track.Title
	result.Artists = artistNames(resolved.Track)
	result.Album = albumTitle(resolved.Track)

	format := e.effectiveLyricFormat(opts.Format)
	result.Format = format
	result.Extension = lyricpkg.FileExtension(format)

	target := reserver.reserve(
		outputDir,
		lyricFileName(resolved.Track, resolved.PlatformName, resolved.TrackID, opts.FilenameTemplate, format, index),
		resolved.PlatformName+":"+resolved.TrackID,
	)

	// The name is derivable before the network call, so an existing file can
	// skip the fetch entirely.
	if !opts.Overwrite {
		if stat, err := os.Stat(target); err == nil && stat.Size() > 0 {
			result.Status = batchItemSkipped
			result.Path = target
			result.Bytes = stat.Size()
			return result
		}
	}

	lyrics, err := e.lyricsResolved(ctx, resolved, LyricsOptions{
		Format:             format,
		IncludeTranslation: opts.IncludeTranslation,
		IncludeRoma:        opts.IncludeRoma,
		RomaFirst:          opts.RomaFirst,
	})
	if err != nil {
		return fail(err)
	}
	result.Format = lyrics.Format
	result.Extension = lyrics.Extension
	result.LineCount = lyrics.LineCount
	result.HasTranslation = lyrics.HasTranslation
	result.HasRoma = lyrics.HasRoma
	result.HasWordTiming = lyrics.HasWordTiming

	if err := writeFileAtomic(target, lyricFileBytes(lyrics.Content)); err != nil {
		return fail(err)
	}
	if stat, err := os.Stat(target); err == nil {
		result.Bytes = stat.Size()
	}
	result.Status = lyricStatusSaved
	result.Path = target
	return result
}

// effectiveLyricFormat resolves what an item will render, so the file extension
// and the rendered document cannot disagree.
func (e *Engine) effectiveLyricFormat(raw string) string {
	if value := strings.TrimSpace(raw); value != "" {
		return lyricpkg.NormalizeFormat(value)
	}
	if value := strings.TrimSpace(e.settings().DefaultLyricFormat); value != "" {
		return lyricpkg.NormalizeFormat(value)
	}
	return "lrc"
}

// fileReserver keeps two tracks in one call from writing to the same path. The
// usual name (artist - title) is reused when it is already owned by the same
// track, and disambiguated with the track id when it is not.
type fileReserver struct {
	mu      sync.Mutex
	claimed map[string]string
}

func newFileReserver() *fileReserver {
	return &fileReserver{claimed: make(map[string]string)}
}

func (r *fileReserver) reserve(dir, name, key string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.claimed == nil {
		r.claimed = make(map[string]string)
	}

	candidate := filepath.Join(dir, name)
	ext := filepath.Ext(candidate)
	stem := strings.TrimSuffix(candidate, ext)
	suffix := sanitizeFileName(key)
	for attempt := 0; ; attempt++ {
		if owner, ok := r.claimed[candidate]; !ok || owner == key {
			r.claimed[candidate] = key
			return candidate
		}
		label := suffix
		if label == "" {
			label = strconv.Itoa(attempt + 2)
		} else if attempt > 0 {
			label = fmt.Sprintf("%s-%d", label, attempt+2)
		}
		candidate = filepath.Join(dir, sanitizeFileName(stem+" ["+label+"]")+ext)
	}
}

// lyricFileName renders "<template>.<ext>" for one track. The template is a
// small, documented placeholder language; anything unrecognised is kept as
// literal text.
func lyricFileName(track *platform.Track, platformName, trackID, template, format string, index int) string {
	base := expandFilenameTemplate(template, track, platformName, trackID, index)
	ext := strings.TrimPrefix(strings.TrimSpace(lyricpkg.FileExtension(format)), ".")
	if ext == "" {
		ext = "txt"
	}
	return base + "." + ext
}

func expandFilenameTemplate(template string, track *platform.Track, platformName, trackID string, index int) string {
	tmpl := strings.TrimSpace(template)
	if tmpl == "" {
		tmpl = "{artist} - {title}"
	}

	title, album := "", ""
	artists := []string(nil)
	trackNumber, discNumber, year := 0, 0, 0
	if track != nil {
		title = track.Title
		album = albumTitle(track)
		artists = artistNames(track)
		trackNumber = track.TrackNumber
		discNumber = track.DiscNumber
		year = track.Year
	}

	replacer := strings.NewReplacer(
		"{artist}", strings.Join(artists, ", "),
		"{title}", title,
		"{album}", album,
		"{track}", numberAsString(trackNumber),
		"{disc}", numberAsString(discNumber),
		"{year}", numberAsString(year),
		"{platform}", platformName,
		"{id}", trackID,
		"{index}", strconv.Itoa(index+1),
	)
	base := sanitizeFileName(replacer.Replace(tmpl))
	// An empty artist leaves a dangling " - " that the sanitizer keeps.
	base = strings.Trim(strings.TrimSpace(base), "- ")
	if base == "" {
		base = sanitizeFileName(trackID)
	}
	if base == "" {
		base = "track"
	}
	if runes := []rune(base); len(runes) > 120 {
		base = strings.TrimSpace(string(runes[:120]))
	}
	return base
}

func numberAsString(value int) string {
	if value <= 0 {
		return ""
	}
	return strconv.Itoa(value)
}

// lyricFileBytes normalises the line ending before writing: a text file that
// ends without a newline trips up some players.
func lyricFileBytes(content string) []byte {
	data := []byte(content)
	if len(data) == 0 || data[len(data)-1] != '\n' {
		data = append(data, '\n')
	}
	return data
}

// writeFileAtomic writes via a sibling temp file and renames, so a crash or a
// reader racing the call never sees a half-written lyric.
func writeFileAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create lyric directory: %w", err)
	}
	file, err := os.CreateTemp(dir, ".musicbot-lyric-*"+filepath.Ext(path))
	if err != nil {
		return fmt.Errorf("create lyric file: %w", err)
	}
	tmpName := file.Name()
	defer os.Remove(tmpName)

	if _, err := file.Write(data); err != nil {
		_ = file.Close()
		return fmt.Errorf("write lyric file: %w", err)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("close lyric file: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("commit lyric file: %w", err)
	}
	return nil
}

// resolveLyricOutputDir enforces the same contract download_music has: the
// caller names the destination, it must be absolute, and the server must be able
// to write there. The last check matters on Windows when the server runs at low
// integrity: it can write its own tree but not the user's music folder.
func resolveLyricOutputDir(raw string) (string, error) {
	dir := strings.TrimSpace(raw)
	if dir == "" {
		return "", errors.New("output_dir is required: pass the absolute directory to write the lyric files into")
	}
	if !filepath.IsAbs(dir) {
		return "", fmt.Errorf("output_dir must be an absolute path, got %q", dir)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("create output directory: %w", err)
	}
	if err := probeWritableDir(dir); err != nil {
		return "", err
	}
	return dir, nil
}

func probeWritableDir(dir string) error {
	file, err := os.CreateTemp(dir, ".musicbot-write-test-*")
	if err != nil {
		return fmt.Errorf("output_dir is not writable by the server: %w", err)
	}
	name := file.Name()
	_ = file.Close()
	_ = os.Remove(name)
	return nil
}
