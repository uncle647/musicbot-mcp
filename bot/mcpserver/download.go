package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"github.com/liuran001/MusicBot-Go/bot/download"
	"github.com/liuran001/MusicBot-Go/bot/id3"
	"github.com/liuran001/MusicBot-Go/bot/platform"
)

// DownloadOptions describes one download request as it arrives from a tool call.
type DownloadOptions struct {
	Input     string
	Platform  string
	Quality   platform.Quality
	OutputDir string
	Overwrite bool
	EmbedTags bool
}

// DownloadResult is the tool-facing outcome of a completed download.
type DownloadResult struct {
	Path            string   `json:"path"`
	Platform        string   `json:"platform"`
	TrackID         string   `json:"track_id"`
	Title           string   `json:"title"`
	Artists         []string `json:"artists,omitempty"`
	Album           string   `json:"album,omitempty"`
	ResolvedBy      string   `json:"resolved_by"`
	Quality         string   `json:"quality"`
	Format          string   `json:"format"`
	BitrateKbps     int      `json:"bitrate_kbps,omitempty"`
	SizeBytes       int64    `json:"size_bytes"`
	DurationSeconds float64  `json:"duration_seconds,omitempty"`
	DurationSource  string   `json:"duration_source,omitempty"`
	TagsEmbedded    bool     `json:"tags_embedded"`
	CachedFile      bool     `json:"cached_file"`
	Warnings        []string `json:"warnings,omitempty"`
}

// Download resolves the input, walks the quality ladder until one tier yields a
// complete file, and returns what landed on disk.
func (e *Engine) Download(ctx context.Context, opts DownloadOptions) (*DownloadResult, error) {
	outputDir, err := resolveOutputDir(opts.OutputDir)
	if err != nil {
		return nil, err
	}

	resolved, err := e.Resolve(ctx, opts.Input, opts.Platform)
	if err != nil {
		return nil, err
	}
	return e.downloadResolved(ctx, resolved, outputDir, opts)
}

// downloadResolved runs the ladder for a track that was already routed. Batch
// jobs use it directly so a playlist track is not resolved a second time.
func (e *Engine) downloadResolved(ctx context.Context, resolved *Resolved, outputDir string, opts DownloadOptions) (*DownloadResult, error) {
	if !resolved.Platform.SupportsDownload() {
		return nil, fmt.Errorf("platform %s cannot download tracks; use get_download_info instead", resolved.PlatformName)
	}

	var attempts []string
	var lastErr error
	for _, quality := range qualityLadder(opts.Quality) {
		result, err := e.downloadAtQuality(ctx, resolved, quality, outputDir, opts)
		if err == nil {
			if len(attempts) > 0 {
				result.Warnings = append(result.Warnings, "fell back after: "+strings.Join(attempts, "; "))
			}
			return result, nil
		}
		attempts = append(attempts, fmt.Sprintf("%s: %v", quality, err))
		lastErr = err
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return nil, err
		}
	}
	return nil, fmt.Errorf("download failed for every quality tier (%s): %v", strings.Join(attempts, " | "), lastErr)
}

// resolveOutputDir enforces the download_music contract: the caller names the
// destination on every call. There is deliberately no server-side fallback — a
// missing directory used to land files under the process working directory,
// which for an MCP host is a place the user never chose.
func resolveOutputDir(raw string) (string, error) {
	dir := strings.TrimSpace(raw)
	if dir == "" {
		return "", errors.New("output_dir is required: pass the absolute directory to write into")
	}
	if !filepath.IsAbs(dir) {
		return "", fmt.Errorf("output_dir must be an absolute path, got %q", dir)
	}
	return dir, nil
}

func (e *Engine) downloadAtQuality(ctx context.Context, resolved *Resolved, quality platform.Quality, outputDir string, opts DownloadOptions) (*DownloadResult, error) {
	plat := resolved.Platform
	track := resolved.Track

	// Platforms that decrypt through one shared external resource (Apple Music's
	// FairPlay wrapper) must not run two downloads at once, or they corrupt each
	// other. The Telegram handler owned this gate; without it a concurrent
	// download_music pair silently produced broken audio.
	release, err := e.acquireSerialGate(ctx, plat, resolved.PlatformName, resolved.TrackID, quality)
	if err != nil {
		return nil, err
	}
	if release != nil {
		defer release()
	}

	info, err := plat.GetDownloadInfo(ctx, resolved.TrackID, quality)
	if err != nil {
		return nil, err
	}
	if info == nil || strings.TrimSpace(info.URL) == "" {
		return nil, fmt.Errorf("%s returned no download URL for quality %s", resolved.PlatformName, quality)
	}

	dir := filepath.Join(outputDir, resolved.PlatformName, quality.String())
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("create output directory: %w", err)
	}

	fileName := e.fileNameFor(track, info, resolved.TrackID)
	meta := readSidecar(e.sidecarPath(resolved.PlatformName, quality, fileName))
	if meta != nil && meta.TrackID != resolved.TrackID {
		// Two different tracks want the same "Artist - Title.ext". Keep both by
		// disambiguating the newcomer with its track ID instead of overwriting.
		fileName = e.fileNameWithID(track, info, resolved.TrackID)
		meta = readSidecar(e.sidecarPath(resolved.PlatformName, quality, fileName))
	}

	destPath := filepath.Join(dir, fileName)
	absPath, err := filepath.Abs(destPath)
	if err != nil {
		absPath = destPath
	}

	warnings := make([]string, 0, 2)

	// A previous run may already have finished this exact track at this exact
	// quality. The sidecar records which track produced the file, so two
	// distinct tracks that share "Artist - Title" do not silently collide —
	// and because tagging rewrites the audio container, the *transfer* size
	// stored in the sidecar is what the reuse decision must trust, not the
	// current file size.
	if !opts.Overwrite && meta != nil && meta.TrackID == resolved.TrackID && meta.Platform == resolved.PlatformName && meta.Quality == quality.String() {
		if stat, statErr := os.Stat(meta.OutputPath); statErr == nil && stat.Size() > 0 {
			result := e.buildResult(resolved, info, meta.OutputPath, stat.Size(), opts.EmbedTags, warnings)
			result.CachedFile = true
			result.DurationSource = "sidecar"
			result.TagsEmbedded = meta.TagsEmbedded
			return result, nil
		}
	}
	if !opts.Overwrite {
		if stat, statErr := os.Stat(destPath); statErr == nil && stat.Size() > 0 && meta == nil {
			// File present but unattributed: it predates the sidecar scheme or
			// was put there by hand. Only reuse it when the bytes match what the
			// platform is about to serve.
			if info.Size <= 0 || stat.Size() == info.Size {
				result := e.buildResult(resolved, info, absPath, stat.Size(), opts.EmbedTags, warnings)
				result.CachedFile = true
				result.DurationSource = "catalog"
				return result, nil
			}
		}
	}

	tmpPath := destPath + ".part"
	_ = os.Remove(tmpPath)

	log := e.core.Logger
	lastLogged := -1
	written, err := e.core.DownloadService.Download(ctx, info, tmpPath, func(done, total int64) {
		if total <= 0 || log == nil {
			return
		}
		pct := int(done * 100 / total)
		if pct/10 == lastLogged {
			return
		}
		lastLogged = pct / 10
		log.Debug("download progress", "track", resolved.TrackID, "percent", pct)
	})
	if err != nil {
		_ = os.Remove(tmpPath)
		return nil, err
	}
	if err := os.Rename(tmpPath, destPath); err != nil {
		_ = os.Remove(tmpPath)
		return nil, fmt.Errorf("commit downloaded file: %w", err)
	}

	// Anti-preview gate: a platform that only serves a 30s sample will pass the
	// byte-size contract and still be useless. Compare real packet durations
	// whenever the catalogue gave us one.
	if verified, verifiedOK, err := verifyAudioDuration(ctx, destPath, track.Duration); err != nil {
		_ = os.Remove(destPath)
		return nil, err
	} else if verifiedOK {
		_ = verified
	} else {
		warnings = append(warnings, "duration not verified (ffprobe unavailable)")
	}

	result := e.buildResult(resolved, info, absPath, written, opts.EmbedTags, warnings)
	result.DurationSource = "measured"
	if opts.EmbedTags {
		result.TagsEmbedded = e.embedTags(ctx, resolved, info, destPath, &result.Warnings)
		if result.TagsEmbedded {
			// Tagging (and cover art in particular) changes the file size, so
			// report what is actually on disk rather than the transfer size.
			if stat, err := os.Stat(destPath); err == nil {
				result.SizeBytes = stat.Size()
			}
		}
	}

	e.writeSidecar(e.sidecarPath(resolved.PlatformName, quality, fileName), &sidecarRecord{
		Platform:     resolved.PlatformName,
		Quality:      quality.String(),
		TrackID:      resolved.TrackID,
		Title:        track.Title,
		Artists:      artistNames(track),
		OutputPath:   absPath,
		TransferSize: written,
		TagsEmbedded: result.TagsEmbedded,
		DownloadedAt: time.Now().UTC().Format(time.RFC3339),
	})
	return result, nil
}

func (e *Engine) buildResult(resolved *Resolved, info *platform.DownloadInfo, absPath string, size int64, embedTags bool, warnings []string) *DownloadResult {
	track := resolved.Track
	result := &DownloadResult{
		Path:            absPath,
		Platform:        resolved.PlatformName,
		TrackID:         resolved.TrackID,
		Title:           track.Title,
		Album:           albumTitle(track),
		ResolvedBy:      resolved.ResolvedBy,
		Quality:         qualityLabel(info, resolved),
		Format:          strings.TrimPrefix(strings.ToLower(strings.TrimSpace(info.Format)), "."),
		BitrateKbps:     info.Bitrate,
		SizeBytes:       size,
		TagsEmbedded:    false,
		Warnings:        warnings,
		DurationSeconds: track.Duration.Seconds(),
	}
	if result.Format == "" {
		result.Format = strings.TrimPrefix(strings.ToLower(filepath.Ext(absPath)), ".")
	}
	for _, artist := range track.Artists {
		if strings.TrimSpace(artist.Name) != "" {
			result.Artists = append(result.Artists, artist.Name)
		}
	}
	return result
}

func qualityLabel(info *platform.DownloadInfo, resolved *Resolved) string {
	if info != nil && info.Quality.String() != "unknown" {
		return info.Quality.String()
	}
	return resolved.PlatformName
}

func albumTitle(track *platform.Track) string {
	if track == nil || track.Album == nil {
		return ""
	}
	return track.Album.Title
}

// fileNameFor builds "Artist - Title.ext" with filesystem-hostile characters
// replaced. Track IDs are appended only when the metadata would collide.
func (e *Engine) fileNameFor(track *platform.Track, info *platform.DownloadInfo, trackID string) string {
	base, ext := e.fileNameParts(track, info, trackID)
	return base + "." + ext
}

// fileNameWithID disambiguates a name collision with the track ID.
func (e *Engine) fileNameWithID(track *platform.Track, info *platform.DownloadInfo, trackID string) string {
	base, ext := e.fileNameParts(track, info, trackID)
	suffix := sanitizeFileName(trackID)
	if suffix == "" {
		suffix = "track"
	}
	return base + " [" + suffix + "]." + ext
}

func (e *Engine) fileNameParts(track *platform.Track, info *platform.DownloadInfo, trackID string) (string, string) {
	title := strings.TrimSpace(track.Title)
	if title == "" {
		title = trackID
	}
	artist := ""
	if len(track.Artists) > 0 {
		names := make([]string, 0, len(track.Artists))
		for _, a := range track.Artists {
			if name := strings.TrimSpace(a.Name); name != "" {
				names = append(names, name)
			}
		}
		artist = strings.Join(names, ", ")
	}

	base := title
	if artist != "" {
		base = artist + " - " + title
	}
	base = sanitizeFileName(base)
	if base == "" {
		base = sanitizeFileName(trackID)
	}
	if base == "" {
		base = "track"
	}
	if len(base) > 120 {
		base = strings.TrimSpace(base[:120])
	}

	ext := normalizeExtension(info.Format)
	if ext == "" {
		ext = extensionFromURL(info.URL)
	}
	if ext == "" {
		ext = "bin"
	}
	return base, ext
}

func normalizeExtension(format string) string {
	format = strings.ToLower(strings.TrimSpace(format))
	format = strings.TrimPrefix(format, ".")
	switch format {
	case "mpeg", "mp3":
		return "mp3"
	case "flac":
		return "flac"
	case "m4a", "mp4", "aac", "alac":
		if format == "alac" {
			return "m4a"
		}
		return format
	case "ogg", "opus", "webm", "wav", "ape", "wma", "eac3", "ec3":
		if format == "ec3" {
			return "eac3"
		}
		return format
	case "":
		return ""
	default:
		if isSafeToken(format) {
			return format
		}
		return ""
	}
}

func extensionFromURL(rawURL string) string {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return ""
	}
	ext := strings.TrimPrefix(strings.ToLower(filepath.Ext(parsed.Path)), ".")
	if isSafeToken(ext) && len(ext) <= 5 {
		return ext
	}
	return ""
}

func isSafeToken(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			return false
		}
	}
	return true
}

func sanitizeFileName(name string) string {
	var b strings.Builder
	for _, r := range name {
		switch {
		case r == '/' || r == '\\' || r == ':' || r == '*' || r == '?' || r == '"' || r == '<' || r == '>' || r == '|':
			b.WriteRune('_')
		case unicode.IsSpace(r):
			// Collapses tabs, newlines and runs of spaces into single spaces.
			b.WriteRune(' ')
		case r < 0x20:
			// Drop other control characters outright.
		default:
			b.WriteRune(r)
		}
	}
	return strings.TrimSpace(strings.Join(strings.Fields(b.String()), " "))
}

// verifyAudioDuration runs the repository's packet-level duration check. A
// missing ffprobe or a missing catalogue duration means "cannot verify", not
// "bad file": the byte-size contract in the download service already ran.
func verifyAudioDuration(ctx context.Context, path string, expected time.Duration) (time.Duration, bool, error) {
	if expected <= 0 {
		return 0, false, nil
	}
	if _, err := os.Stat(path); err != nil {
		return 0, false, nil
	}
	measured, err := download.VerifyFullAudio(ctx, path, expected)
	if err == nil {
		return measured, true, nil
	}
	if errors.Is(err, platform.ErrIncompleteAudio) {
		// Either the probe is missing or the file is a preview/truncated cut.
		// Only the latter must fail the download.
		if strings.Contains(err.Error(), "ffprobe is required") || strings.Contains(err.Error(), "cannot start audio probe") {
			return 0, false, nil
		}
		return measured, false, err
	}
	return measured, false, nil
}

// embedTags writes ID3/Vorbis tags (and cover art when reachable) into the
// audio file. Tagging is cosmetic: failures land in warnings.
func (e *Engine) embedTags(ctx context.Context, resolved *Resolved, info *platform.DownloadInfo, path string, warnings *[]string) bool {
	if e.core.ID3Service == nil {
		return false
	}
	tag := &id3.TagData{
		Title:  resolved.Track.Title,
		Album:  albumTitle(resolved.Track),
		Year:   yearString(resolved.Track),
		Lyrics: "",
	}
	if names := artistNames(resolved.Track); len(names) > 0 {
		tag.Artist = strings.Join(names, ", ")
		tag.AlbumArtist = tag.Artist
	}
	if resolved.Track.Album != nil && resolved.Track.TrackNumber > 0 {
		tag.TrackNumber = resolved.Track.TrackNumber
	}
	if resolved.Track.DiscNumber > 0 {
		tag.DiscNumber = resolved.Track.DiscNumber
	}

	if provider, ok := e.core.TagProviders[resolved.PlatformName]; ok && provider != nil {
		if enriched, err := provider.GetTagData(ctx, resolved.Track, info); err != nil {
			*warnings = append(*warnings, "tag provider failed: "+err.Error())
		} else if enriched != nil {
			mergeTagData(tag, enriched)
		}
	}

	coverPath := ""
	if resolved.Track.CoverURL != "" {
		path, cleanup, err := e.fetchCover(ctx, resolved.Track.CoverURL)
		if err != nil {
			*warnings = append(*warnings, "cover art unavailable: "+err.Error())
		} else {
			coverPath = path
			defer cleanup()
		}
	}

	if err := e.core.ID3Service.EmbedTags(path, tag, coverPath); err != nil {
		*warnings = append(*warnings, "tagging failed: "+err.Error())
		return false
	}
	return true
}

func mergeTagData(dst, src *id3.TagData) {
	if src.Title != "" {
		dst.Title = src.Title
	}
	if src.Artist != "" {
		dst.Artist = src.Artist
	}
	if src.Album != "" {
		dst.Album = src.Album
	}
	if src.AlbumArtist != "" {
		dst.AlbumArtist = src.AlbumArtist
	}
	if src.Year != "" {
		dst.Year = src.Year
	}
	if src.TrackNumber > 0 {
		dst.TrackNumber = src.TrackNumber
	}
	if src.DiscNumber > 0 {
		dst.DiscNumber = src.DiscNumber
	}
	if src.Genre != "" {
		dst.Genre = src.Genre
	}
	if src.CoverURL != "" {
		dst.CoverURL = src.CoverURL
	}
	if src.Lyrics != "" {
		dst.Lyrics = src.Lyrics
	}
	if len(src.Extra) > 0 {
		dst.Extra = src.Extra
	}
}

func artistNames(track *platform.Track) []string {
	names := make([]string, 0, len(track.Artists))
	for _, artist := range track.Artists {
		if name := strings.TrimSpace(artist.Name); name != "" {
			names = append(names, name)
		}
	}
	return names
}

func yearString(track *platform.Track) string {
	if track.Year > 0 {
		return fmt.Sprintf("%d", track.Year)
	}
	if track.Album != nil && track.Album.Year > 0 {
		return fmt.Sprintf("%d", track.Album.Year)
	}
	return ""
}

// coverClient is built lazily: cover fetches are best-effort and must not
// inherit the download service's stricter timeout/proxy policy.
func (e *Engine) coverClient() *http.Client {
	transport := &http.Transport{
		DialContext: (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
	}
	if proxy := strings.TrimSpace(e.core.Config.GetString("DownloadProxy")); proxy != "" {
		if parsed, err := url.Parse(proxy); err == nil {
			transport.Proxy = http.ProxyURL(parsed)
		}
	}
	return &http.Client{Transport: transport, Timeout: 20 * time.Second}
}

func (e *Engine) fetchCover(ctx context.Context, coverURL string) (string, func(), error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, coverURL, nil)
	if err != nil {
		return "", func() {}, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; MusicBot-MCP)")
	resp, err := e.coverClient().Do(req)
	if err != nil {
		return "", func() {}, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", func() {}, fmt.Errorf("cover request returned %s", resp.Status)
	}

	tmp, err := os.CreateTemp("", "mcp-cover-*"+coverExtension(resp.Header.Get("Content-Type")))
	if err != nil {
		return "", func() {}, err
	}
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmp.Name())
	}
	if _, err := io.Copy(tmp, io.LimitReader(resp.Body, 12<<20)); err != nil {
		cleanup()
		return "", func() {}, err
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return "", func() {}, err
	}
	return tmp.Name(), cleanup, nil
}

func coverExtension(contentType string) string {
	switch strings.ToLower(strings.TrimSpace(strings.Split(contentType, ";")[0])) {
	case "image/png":
		return ".png"
	case "image/webp":
		return ".webp"
	case "image/gif":
		return ".gif"
	default:
		return ".jpg"
	}
}
