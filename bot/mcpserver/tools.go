package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/liuran001/MusicBot-Go/bot/core"
	lyricpkg "github.com/liuran001/MusicBot-Go/bot/lyric"
	"github.com/liuran001/MusicBot-Go/bot/platform"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// TrackView is the MCP-facing projection of a platform track.
type TrackView struct {
	Platform        string   `json:"platform"`
	ID              string   `json:"id"`
	Title           string   `json:"title"`
	Artists         []string `json:"artists,omitempty"`
	Album           string   `json:"album,omitempty"`
	Year            int      `json:"year,omitempty"`
	DurationSeconds float64  `json:"duration_seconds,omitempty"`
	URL             string   `json:"url,omitempty"`
	CoverURL        string   `json:"cover_url,omitempty"`
	TrackNumber     int      `json:"track_number,omitempty"`
	DiscNumber      int      `json:"disc_number,omitempty"`
}

func viewOf(track *platform.Track) TrackView {
	if track == nil {
		return TrackView{}
	}
	return TrackView{
		Platform:        track.Platform,
		ID:              track.ID,
		Title:           track.Title,
		Artists:         artistNames(track),
		Album:           albumTitle(track),
		Year:            track.Year,
		DurationSeconds: track.Duration.Seconds(),
		URL:             track.URL,
		CoverURL:        track.CoverURL,
		TrackNumber:     track.TrackNumber,
		DiscNumber:      track.DiscNumber,
	}
}

// ---------------------------------------------------------------------------
// list_platforms
// ---------------------------------------------------------------------------

type ListPlatformsInput struct{}

type PlatformView struct {
	Name        string   `json:"name"`
	DisplayName string   `json:"display_name,omitempty"`
	Aliases     []string `json:"aliases,omitempty"`
	Download    bool     `json:"download"`
	Search      bool     `json:"search"`
	Lyrics      bool     `json:"lyrics"`
	Recognition bool     `json:"recognition"`
	HiRes       bool     `json:"hi_res"`
	Atmos       bool     `json:"atmos"`
	Default     bool     `json:"default"`
	Fallback    bool     `json:"fallback"`
}

type ListPlatformsOutput struct {
	Platforms []PlatformView `json:"platforms"`
	Count     int            `json:"count"`
}

func (e *Engine) handleListPlatforms(ctx context.Context, _ *mcp.CallToolRequest, _ ListPlatformsInput) (*mcp.CallToolResult, any, error) {
	manager := e.core.PlatformManager
	names := manager.List()
	views := make([]PlatformView, 0, len(names))
	for _, name := range names {
		plat := manager.Get(name)
		if plat == nil {
			continue
		}
		meta, _ := manager.Meta(name)
		caps := plat.Capabilities()
		views = append(views, PlatformView{
			Name:        name,
			DisplayName: meta.DisplayName,
			Aliases:     meta.Aliases,
			Download:    caps.Download && plat.SupportsDownload(),
			Search:      caps.Search && plat.SupportsSearch(),
			Lyrics:      caps.Lyrics && plat.SupportsLyrics(),
			Recognition: caps.Recognition && plat.SupportsRecognition(),
			HiRes:       caps.HiRes,
			Atmos:       caps.Atmos,
			Default:     name == e.settings().DefaultPlatform,
			Fallback:    name == e.settings().FallbackPlatform,
		})
	}
	return jsonResult(ListPlatformsOutput{Platforms: views, Count: len(views)})
}

// ---------------------------------------------------------------------------
// search_music
// ---------------------------------------------------------------------------

type SearchMusicInput struct {
	Query    string `json:"query" jsonschema:"search keywords, e.g. '周杰伦 晴天'; required"`
	Platform string `json:"platform,omitempty" jsonschema:"platform name or alias (see list_platforms); empty searches the default platform"`
	Limit    int    `json:"limit,omitempty" jsonschema:"maximum number of results, 1-50 (default 10)"`
}

type SearchMusicOutput struct {
	Platform string      `json:"platform"`
	Query    string      `json:"query"`
	Tracks   []TrackView `json:"tracks"`
	Count    int         `json:"count"`
}

func (e *Engine) handleSearchMusic(ctx context.Context, _ *mcp.CallToolRequest, in SearchMusicInput) (*mcp.CallToolResult, any, error) {
	query := strings.TrimSpace(in.Query)
	if query == "" {
		return nil, nil, fmt.Errorf("query is required")
	}

	name, plat := e.settings().DefaultPlatform, e.core.PlatformManager.Get(e.settings().DefaultPlatform)
	if strings.TrimSpace(in.Platform) != "" {
		name, plat = e.lookupPlatform(in.Platform)
		if plat == nil {
			return nil, nil, fmt.Errorf("unknown platform %q", in.Platform)
		}
	}
	if plat == nil {
		return nil, nil, fmt.Errorf("default platform %q is not available", name)
	}
	if !plat.SupportsSearch() {
		return nil, nil, fmt.Errorf("platform %s does not support search", name)
	}

	limit := in.Limit
	if limit <= 0 {
		limit = 10
	}
	if limit > 50 {
		limit = 50
	}

	tracks, err := plat.Search(ctx, query, limit)
	if err != nil {
		return nil, nil, err
	}
	views := make([]TrackView, 0, len(tracks))
	for i := range tracks {
		normalizeTrack(&tracks[i], name, tracks[i].ID)
		views = append(views, viewOf(&tracks[i]))
	}
	return jsonResult(SearchMusicOutput{Platform: name, Query: query, Tracks: views, Count: len(views)})
}

// ---------------------------------------------------------------------------
// get_track
// ---------------------------------------------------------------------------

type GetTrackInput struct {
	Input    string `json:"input" jsonschema:"required; one or more track URLs, share links, bare IDs or search phrases, separated by newlines, semicolons or commas (full-width ；， work too, max 50 per call); blanks and duplicates are dropped"`
	Platform string `json:"platform,omitempty" jsonschema:"platform name or alias to restrict matching"`
}

// GetTrackResult is one item of a multi-input get_track call. A failed item is
// reported in place instead of failing the whole call.
type GetTrackResult struct {
	Input      string     `json:"input"`
	Status     string     `json:"status"`
	Track      *TrackView `json:"track,omitempty"`
	ResolvedBy string     `json:"resolved_by,omitempty"`
	Error      string     `json:"error,omitempty"`
}

type GetTrackOutput struct {
	Count   int              `json:"count"`
	Results []GetTrackResult `json:"results"`
}

func (e *Engine) handleGetTrack(ctx context.Context, _ *mcp.CallToolRequest, in GetTrackInput) (*mcp.CallToolResult, any, error) {
	items, err := splitBatchInput(in.Input, trackBatchLimit)
	if err != nil {
		return nil, nil, err
	}

	results := make([]GetTrackResult, 0, len(items))
	for _, item := range items {
		resolved, err := e.Resolve(ctx, item, in.Platform)
		if err != nil {
			results = append(results, GetTrackResult{Input: item, Status: batchItemFailed, Error: err.Error()})
			continue
		}
		track := viewOf(resolved.Track)
		results = append(results, GetTrackResult{
			Input:      item,
			Status:     batchItemOK,
			Track:      &track,
			ResolvedBy: resolved.ResolvedBy,
		})
	}
	return jsonResult(GetTrackOutput{Count: len(results), Results: results})
}

// ---------------------------------------------------------------------------
// get_download_info
// ---------------------------------------------------------------------------

type GetDownloadInfoInput struct {
	Input    string `json:"input" jsonschema:"required; one or more track URLs, share links, bare IDs or search phrases, separated by newlines, semicolons or commas (full-width ；， work too, max 32 per call)"`
	Platform string `json:"platform,omitempty" jsonschema:"platform name or alias to restrict matching"`
	Quality  string `json:"quality,omitempty" jsonschema:"standard | high | lossless | hires | atmos; empty uses the server default; an unavailable tier degrades to the next lower one, so read the quality field of each result for the tier actually used"`
}

type DownloadInfoOutput struct {
	Platform       string            `json:"platform,omitempty"`
	TrackID        string            `json:"track_id,omitempty"`
	Title          string            `json:"title,omitempty"`
	Quality        string            `json:"quality,omitempty"`
	Format         string            `json:"format,omitempty"`
	BitrateKbps    int               `json:"bitrate_kbps,omitempty"`
	SizeBytes      int64             `json:"size_bytes,omitempty"`
	URL            string            `json:"url,omitempty"`
	CandidateURLs  []string          `json:"candidate_urls,omitempty"`
	Headers        map[string]string `json:"headers,omitempty"`
	ExpiresAt      string            `json:"expires_at,omitempty"`
	MaxChunkSize   int64             `json:"max_chunk_size,omitempty"`
	SizeIsAdvisory bool              `json:"size_is_advisory,omitempty"`
}

// GetDownloadInfoResult is one item of a multi-input get_download_info call;
// the resolved URL fields are inlined beside the input and status.
type GetDownloadInfoResult struct {
	Input  string `json:"input"`
	Status string `json:"status"`
	DownloadInfoOutput
	Error string `json:"error,omitempty"`
}

type GetDownloadInfoOutput struct {
	Count   int                     `json:"count"`
	Results []GetDownloadInfoResult `json:"results"`
}

func (e *Engine) handleGetDownloadInfo(ctx context.Context, _ *mcp.CallToolRequest, in GetDownloadInfoInput) (*mcp.CallToolResult, any, error) {
	items, err := splitBatchInput(in.Input, downloadInfoBatchLimit)
	if err != nil {
		return nil, nil, err
	}
	quality, err := ParseQualityInput(in.Quality, e.settings().DefaultQuality)
	if err != nil {
		return nil, nil, fmt.Errorf("invalid quality %q: %w", in.Quality, err)
	}

	results := make([]GetDownloadInfoResult, 0, len(items))
	for _, item := range items {
		info, err := e.downloadInfoFor(ctx, item, in.Platform, quality)
		if err != nil {
			results = append(results, GetDownloadInfoResult{Input: item, Status: batchItemFailed, Error: err.Error()})
			continue
		}
		results = append(results, GetDownloadInfoResult{Input: item, Status: batchItemOK, DownloadInfoOutput: *info})
	}
	return jsonResult(GetDownloadInfoOutput{Count: len(results), Results: results})
}

// downloadInfoFor resolves one input and walks the quality ladder.
func (e *Engine) downloadInfoFor(ctx context.Context, input, platformHint string, quality platform.Quality) (*DownloadInfoOutput, error) {
	resolved, err := e.Resolve(ctx, input, platformHint)
	if err != nil {
		return nil, err
	}
	if !resolved.Platform.SupportsDownload() {
		return nil, fmt.Errorf("platform %s cannot resolve download URLs", resolved.PlatformName)
	}

	var lastErr error
	for _, candidate := range qualityLadder(quality) {
		info, err := resolved.Platform.GetDownloadInfo(ctx, resolved.TrackID, candidate)
		if err != nil {
			lastErr = err
			continue
		}
		if info == nil || strings.TrimSpace(info.URL) == "" {
			lastErr = fmt.Errorf("%s returned no URL", candidate)
			continue
		}
		out := DownloadInfoOutput{
			Platform:       resolved.PlatformName,
			TrackID:        resolved.TrackID,
			Title:          resolved.Track.Title,
			Quality:        info.Quality.String(),
			Format:         info.Format,
			BitrateKbps:    info.Bitrate,
			SizeBytes:      info.Size,
			URL:            info.URL,
			CandidateURLs:  info.CandidateURLs,
			Headers:        info.Headers,
			MaxChunkSize:   info.MaxChunkSize,
			SizeIsAdvisory: info.SizeIsAdvisory,
		}
		if info.ExpiresAt != nil {
			out.ExpiresAt = info.ExpiresAt.Format("2006-01-02T15:04:05Z07:00")
		}
		return &out, nil
	}
	return nil, fmt.Errorf("no download URL available: %v", lastErr)
}

// ---------------------------------------------------------------------------
// download_music
// ---------------------------------------------------------------------------

type DownloadMusicInput struct {
	Input     string `json:"input" jsonschema:"track URL, share link, platform track ID or search phrase; required"`
	Platform  string `json:"platform,omitempty" jsonschema:"platform name or alias to restrict matching"`
	Quality   string `json:"quality,omitempty" jsonschema:"standard | high | lossless | hires | atmos; empty uses the server default and falls back automatically to the next lower tier"`
	OutputDir string `json:"output_dir" jsonschema:"required; absolute directory to write into, no server-side default; the file lands in <output_dir>/<platform>/<quality>/"`
	Overwrite bool   `json:"overwrite,omitempty" jsonschema:"re-download even when a file of the same name already exists"`
	EmbedTags *bool  `json:"embed_tags,omitempty" jsonschema:"write ID3/Vorbis tags and cover art (default true)"`
}

func (e *Engine) handleDownloadMusic(ctx context.Context, _ *mcp.CallToolRequest, in DownloadMusicInput) (*mcp.CallToolResult, any, error) {
	quality, err := ParseQualityInput(in.Quality, e.settings().DefaultQuality)
	if err != nil {
		return nil, nil, fmt.Errorf("invalid quality %q: %w", in.Quality, err)
	}
	embed := true
	if in.EmbedTags != nil {
		embed = *in.EmbedTags
	}

	result, err := e.Download(ctx, DownloadOptions{
		Input:     in.Input,
		Platform:  in.Platform,
		Quality:   quality,
		OutputDir: in.OutputDir,
		Overwrite: in.Overwrite,
		EmbedTags: embed,
	})
	if err != nil {
		return nil, nil, err
	}
	return jsonResult(result)
}

// ---------------------------------------------------------------------------
// get_lyrics
// ---------------------------------------------------------------------------

type GetLyricsInput struct {
	Input     string `json:"input" jsonschema:"required; one or more track URLs, share links, bare IDs or search phrases, separated by newlines, semicolons or commas (full-width ；， work too, max 32 per call)"`
	OutputDir string `json:"output_dir" jsonschema:"required; absolute directory the lyric files are written into, created when missing"`
	Platform  string `json:"platform,omitempty" jsonschema:"platform name or alias to restrict matching"`
	// Keep this list in sync with lyric.SupportedFormats: TestLyricsFormatDocCoversAllSupportedFormats
	// fails when a format is added to the lyric package but not documented here.
	Format             string `json:"format,omitempty" jsonschema:"lrc | yrc | qrc | lys | krc | elrc | spl | ass | lqe | ttml | amjson | srt | txt | trans | roma | raw; empty uses the server default"`
	IncludeTranslation *bool  `json:"include_translation,omitempty" jsonschema:"merge the translated side-track; omit to use the format's own default (on for spl/ass/ttml/amjson/lqe, off otherwise)"`
	IncludeRoma        bool   `json:"include_roma,omitempty" jsonschema:"merge the romanization side-track into the output"`
	RomaFirst          bool   `json:"roma_first,omitempty" jsonschema:"emit roma before translation when both are present"`
	Filename           string `json:"filename,omitempty" jsonschema:"file name template; default \"{artist} - {title}\". Placeholders: {artist} {title} {album} {track} {disc} {year} {platform} {id} {index}"`
	Overwrite          bool   `json:"overwrite,omitempty" jsonschema:"re-fetch and rewrite a file that already exists (default false: an existing file is skipped)"`
}

type GetLyricsOutput struct {
	OutputDir string             `json:"output_dir"`
	Count     int                `json:"count"`
	Saved     int                `json:"saved"`
	Skipped   int                `json:"skipped"`
	Failed    int                `json:"failed"`
	Results   []LyricsFileResult `json:"results"`
}

// handleGetLyrics writes lyric documents to disk. The rendered text is never
// part of the response: a caller with a library runs a script over the files
// instead of pushing every document back through its context.
func (e *Engine) handleGetLyrics(ctx context.Context, _ *mcp.CallToolRequest, in GetLyricsInput) (*mcp.CallToolResult, any, error) {
	items, err := splitBatchInput(in.Input, lyricsBatchLimit)
	if err != nil {
		return nil, nil, err
	}
	outputDir, err := resolveLyricOutputDir(in.OutputDir)
	if err != nil {
		return nil, nil, err
	}

	opts := lyricsSaveOptions{
		Platform:           strings.TrimSpace(in.Platform),
		Format:             strings.TrimSpace(in.Format),
		FilenameTemplate:   strings.TrimSpace(in.Filename),
		Overwrite:          in.Overwrite,
		IncludeTranslation: in.IncludeTranslation,
		IncludeRoma:        in.IncludeRoma,
		RomaFirst:          in.RomaFirst,
	}
	reserver := newFileReserver()
	out := GetLyricsOutput{OutputDir: outputDir, Count: len(items), Results: make([]LyricsFileResult, 0, len(items))}
	for index, item := range items {
		result := e.saveLyricsInput(ctx, item, outputDir, index, opts, reserver)
		switch result.Status {
		case lyricStatusSaved:
			out.Saved++
		case batchItemSkipped:
			out.Skipped++
		default:
			out.Failed++
		}
		out.Results = append(out.Results, result)
	}
	return jsonResult(out)
}

// ---------------------------------------------------------------------------
// get_playlist
// ---------------------------------------------------------------------------

type GetPlaylistInput struct {
	Input    string `json:"input" jsonschema:"playlist/album URL or ID; required"`
	Platform string `json:"platform,omitempty" jsonschema:"platform name or alias to restrict matching"`
	Limit    int    `json:"limit,omitempty" jsonschema:"maximum tracks to return (default 50, max 500)"`
}

type PlaylistOutput struct {
	Platform   string      `json:"platform"`
	ID         string      `json:"id"`
	Title      string      `json:"title"`
	Creator    string      `json:"creator,omitempty"`
	TrackCount int         `json:"track_count"`
	Returned   int         `json:"returned"`
	Tracks     []TrackView `json:"tracks"`
}

func (e *Engine) handleGetPlaylist(ctx context.Context, _ *mcp.CallToolRequest, in GetPlaylistInput) (*mcp.CallToolResult, any, error) {
	input := strings.TrimSpace(in.Input)
	if input == "" {
		return nil, nil, fmt.Errorf("input is required")
	}

	name, plat, playlistID := e.matchPlaylist(input, in.Platform)
	if plat == nil {
		return nil, nil, fmt.Errorf("could not match %q to a playlist on any available platform", in.Input)
	}
	if !plat.SupportsDownload() && !plat.SupportsSearch() {
		return nil, nil, fmt.Errorf("platform %s does not expose playlists", name)
	}

	playlist, err := plat.GetPlaylist(ctx, playlistID)
	if err != nil {
		return nil, nil, err
	}
	if playlist == nil {
		return nil, nil, fmt.Errorf("%s returned no playlist for %q", name, playlistID)
	}

	limit := in.Limit
	if limit <= 0 {
		limit = 50
	}
	if limit > 500 {
		limit = 500
	}

	views := make([]TrackView, 0, len(playlist.Tracks))
	for i := range playlist.Tracks {
		if len(views) >= limit {
			break
		}
		normalizeTrack(&playlist.Tracks[i], name, playlist.Tracks[i].ID)
		views = append(views, viewOf(&playlist.Tracks[i]))
	}

	return jsonResult(PlaylistOutput{
		Platform:   name,
		ID:         playlist.ID,
		Title:      playlist.Title,
		Creator:    playlist.Creator,
		TrackCount: playlist.TrackCount,
		Returned:   len(views),
		Tracks:     views,
	})
}

func (e *Engine) matchPlaylist(input, hint string) (string, platform.Platform, string) {
	manager := e.core.PlatformManager

	if strings.TrimSpace(hint) != "" {
		name, plat := e.lookupPlatform(hint)
		if plat == nil {
			return "", nil, ""
		}
		if matcher, ok := plat.(platform.PlaylistURLMatcher); ok {
			if id, matched := matcher.MatchPlaylistURL(input); matched && id != "" {
				return name, plat, id
			}
		}
		if looksLikeTrackID(input) {
			return name, plat, input
		}
		return name, plat, ""
	}

	for _, name := range manager.List() {
		plat := manager.Get(name)
		if plat == nil {
			continue
		}
		if matcher, ok := plat.(platform.PlaylistURLMatcher); ok {
			if id, matched := matcher.MatchPlaylistURL(input); matched && id != "" {
				return name, plat, id
			}
		}
	}
	if looksLikeTrackID(input) {
		plat := manager.Get(e.settings().DefaultPlatform)
		return e.settings().DefaultPlatform, plat, input
	}
	return "", nil, ""
}

// ---------------------------------------------------------------------------
// recognize_audio
// ---------------------------------------------------------------------------

type RecognizeAudioInput struct {
	Path string `json:"path" jsonschema:"local path to an audio file (mp3/flac/m4a/wav/ogg) on the machine running this server; required"`
}

type RecognizeAudioOutput struct {
	MatchedTrack TrackView `json:"matched_track"`
	Platform     string    `json:"platform"`
	TrackID      string    `json:"track_id"`
	URL          string    `json:"url,omitempty"`
}

func (e *Engine) handleRecognizeAudio(ctx context.Context, _ *mcp.CallToolRequest, in RecognizeAudioInput) (*mcp.CallToolResult, any, error) {
	service := e.core.RecognizeService
	if service == nil {
		return nil, nil, fmt.Errorf("audio recognition is not available: no recognizer plugin is loaded (netease provides one)")
	}
	if !e.core.RecognizeEnabled {
		return nil, nil, fmt.Errorf("audio recognition is disabled (EnableRecognize = false)")
	}

	path := strings.TrimSpace(in.Path)
	if path == "" {
		return nil, nil, fmt.Errorf("path is required")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, fmt.Errorf("read audio file: %w", err)
	}

	result, err := service.Recognize(ctx, data)
	if err != nil {
		return nil, nil, err
	}
	if result == nil {
		return nil, nil, fmt.Errorf("no match found for %s", path)
	}

	out := RecognizeAudioOutput{Platform: result.Platform, TrackID: result.TrackID, URL: result.URL}
	if plat := e.core.PlatformManager.Get(result.Platform); plat != nil && result.TrackID != "" {
		if track, err := plat.GetTrack(ctx, result.TrackID); err == nil && track != nil {
			normalizeTrack(track, result.Platform, result.TrackID)
			out.MatchedTrack = viewOf(track)
		}
	}
	return jsonResult(out)
}

// ---------------------------------------------------------------------------
// helpers
// ---------------------------------------------------------------------------

func jsonResult(v any) (*mcp.CallToolResult, any, error) {
	encoded, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return nil, nil, fmt.Errorf("encode result: %w", err)
	}
	return &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.TextContent{Text: string(encoded)}},
	}, v, nil
}

// ---------------------------------------------------------------------------
// platform_status
// ---------------------------------------------------------------------------

type PlatformStatusInput struct {
	Platform string `json:"platform,omitempty" jsonschema:"platform name or alias; empty reports every platform"`
}

type RenewView struct {
	Enabled         bool `json:"enabled"`
	IntervalSeconds int  `json:"interval_seconds,omitempty"`
}

type PlatformStatusView struct {
	Name        string     `json:"name"`
	DisplayName string     `json:"display_name,omitempty"`
	Default     bool       `json:"default"`
	HasAccount  bool       `json:"has_account"`
	LoggedIn    bool       `json:"logged_in,omitempty"`
	Nickname    string     `json:"nickname,omitempty"`
	UserID      string     `json:"user_id,omitempty"`
	AuthMode    string     `json:"auth_mode,omitempty"`
	Summary     string     `json:"summary,omitempty"`
	ExpiresAt   string     `json:"expires_at,omitempty"`
	AutoRenew   *RenewView `json:"auto_renew,omitempty"`
}

type PlatformStatusOutput struct {
	Platforms []PlatformStatusView `json:"platforms"`
	Count     int                  `json:"count"`
}

func (e *Engine) handlePlatformStatus(ctx context.Context, _ *mcp.CallToolRequest, in PlatformStatusInput) (*mcp.CallToolResult, any, error) {
	manager := e.core.PlatformManager

	names := manager.List()
	if strings.TrimSpace(in.Platform) != "" {
		name, plat := e.lookupPlatform(in.Platform)
		if plat == nil {
			return nil, nil, fmt.Errorf("unknown platform %q", in.Platform)
		}
		names = []string{name}
	}

	views := make([]PlatformStatusView, 0, len(names))
	for _, name := range names {
		plat := manager.Get(name)
		if plat == nil {
			continue
		}
		meta, _ := manager.Meta(name)
		view := PlatformStatusView{
			Name:        name,
			DisplayName: meta.DisplayName,
			Default:     name == e.settings().DefaultPlatform,
		}

		if provider, ok := plat.(platform.AccountStatusProvider); ok {
			status, err := provider.AccountStatus(ctx)
			if err != nil {
				view.Summary = "account status unavailable: " + err.Error()
			} else {
				view.HasAccount = true
				view.LoggedIn = status.LoggedIn
				view.Nickname = status.Nickname
				view.UserID = status.UserID
				view.AuthMode = status.AuthMode
				view.Summary = status.Summary
				if status.ExpiresAt != nil {
					view.ExpiresAt = status.ExpiresAt.Format(time.RFC3339)
				}
			}
		}

		// Only the getter is needed here, so accept the narrower shape rather
		// than the full platform.AutoRenewer (which also requires the setter —
		// a read-only status report has no business demanding write access).
		if renewer, ok := plat.(interface {
			GetAutoRenewStatus(context.Context) (platform.AutoRenewStatus, error)
		}); ok {
			if status, err := renewer.GetAutoRenewStatus(ctx); err == nil {
				view.AutoRenew = &RenewView{Enabled: status.Enabled, IntervalSeconds: int(status.Interval.Seconds())}
			}
		}

		views = append(views, view)
	}
	return jsonResult(PlatformStatusOutput{Platforms: views, Count: len(views)})
}

// ---------------------------------------------------------------------------
// get_artist
// ---------------------------------------------------------------------------

type GetArtistInput struct {
	Input    string `json:"input" jsonschema:"artist URL or artist ID; required"`
	Platform string `json:"platform,omitempty" jsonschema:"platform name or alias to restrict matching"`
}

type ArtistView struct {
	Platform   string `json:"platform"`
	ID         string `json:"id"`
	Name       string `json:"name"`
	TrackCount int    `json:"track_count,omitempty"`
	AvatarURL  string `json:"avatar_url,omitempty"`
	URL        string `json:"url,omitempty"`
}

type GetArtistOutput struct {
	Artist ArtistView `json:"artist"`
	// Tracks is a convenience preview filled from search when the catalogue can
	// enumerate an artist's works that way. It is never exhaustive.
	Tracks []TrackView `json:"tracks,omitempty"`
}

func (e *Engine) handleGetArtist(ctx context.Context, _ *mcp.CallToolRequest, in GetArtistInput) (*mcp.CallToolResult, any, error) {
	input := strings.TrimSpace(in.Input)
	if input == "" {
		return nil, nil, fmt.Errorf("input is required")
	}
	name, plat, artistID := e.matchArtist(input, in.Platform)
	if plat == nil {
		return nil, nil, fmt.Errorf("could not match %q to an artist on any available platform", input)
	}

	var (
		artist *platform.Artist
		count  int
		err    error
	)
	if details, ok := plat.(platform.ArtistDetailsProvider); ok {
		artist, count, err = details.GetArtistDetails(ctx, artistID)
	} else {
		artist, err = plat.GetArtist(ctx, artistID)
	}
	if err != nil {
		return nil, nil, err
	}
	if artist == nil {
		return nil, nil, fmt.Errorf("%s returned no artist for %q", name, artistID)
	}
	if strings.TrimSpace(artist.ID) == "" {
		artist.ID = artistID
	}
	if strings.TrimSpace(artist.Platform) == "" {
		artist.Platform = name
	}

	return jsonResult(GetArtistOutput{
		Artist: ArtistView{
			Platform:   artist.Platform,
			ID:         artist.ID,
			Name:       artist.Name,
			TrackCount: count,
			AvatarURL:  artist.AvatarURL,
			URL:        artist.URL,
		},
	})
}

func (e *Engine) matchArtist(input, hint string) (string, platform.Platform, string) {
	manager := e.core.PlatformManager

	if strings.TrimSpace(hint) != "" {
		name, plat := e.lookupPlatform(hint)
		if plat == nil {
			return "", nil, ""
		}
		if matcher, ok := plat.(platform.ArtistURLMatcher); ok {
			if id, matched := matcher.MatchArtistURL(input); matched && id != "" {
				return name, plat, id
			}
		}
		if looksLikeTrackID(input) {
			return name, plat, input
		}
		return name, plat, ""
	}

	for _, name := range manager.List() {
		plat := manager.Get(name)
		if plat == nil {
			continue
		}
		if matcher, ok := plat.(platform.ArtistURLMatcher); ok {
			if id, matched := matcher.MatchArtistURL(input); matched && id != "" {
				return name, plat, id
			}
		}
	}
	if looksLikeTrackID(input) {
		return e.settings().DefaultPlatform, manager.Get(e.settings().DefaultPlatform), input
	}
	return "", nil, ""
}

// ---------------------------------------------------------------------------
// list_episodes
// ---------------------------------------------------------------------------

type ListEpisodesInput struct {
	Input    string `json:"input" jsonschema:"video/album URL or track ID; required"`
	Platform string `json:"platform,omitempty" jsonschema:"platform name or alias to restrict matching"`
}

type EpisodeView struct {
	Index           int     `json:"index"`
	Title           string  `json:"title"`
	TrackID         string  `json:"track_id"`
	URL             string  `json:"url,omitempty"`
	DurationSeconds float64 `json:"duration_seconds,omitempty"`
	CreatorName     string  `json:"creator_name,omitempty"`
}

type ListEpisodesOutput struct {
	Platform    string        `json:"platform"`
	BaseTrackID string        `json:"base_track_id"`
	Title       string        `json:"title"`
	Episodes    []EpisodeView `json:"episodes"`
	Count       int           `json:"count"`
}

func (e *Engine) handleListEpisodes(ctx context.Context, _ *mcp.CallToolRequest, in ListEpisodesInput) (*mcp.CallToolResult, any, error) {
	resolved, err := e.Resolve(ctx, in.Input, in.Platform)
	if err != nil {
		return nil, nil, err
	}
	provider, ok := resolved.Platform.(platform.EpisodeProvider)
	if !ok {
		return nil, nil, fmt.Errorf("platform %s does not expose selectable sub-items (episodes/parts)", resolved.PlatformName)
	}

	episodes, err := provider.ListEpisodes(ctx, resolved.TrackID)
	if err != nil {
		return nil, nil, err
	}
	views := make([]EpisodeView, 0, len(episodes))
	for _, episode := range episodes {
		views = append(views, EpisodeView{
			Index:           episode.Index,
			Title:           episode.Title,
			TrackID:         episode.TrackID,
			URL:             episode.URL,
			DurationSeconds: episode.Duration.Seconds(),
			CreatorName:     episode.CreatorName,
		})
	}

	// Hand back the base ID so the client can request a specific part through
	// download_music without re-deriving the ID scheme itself.
	baseTrackID := resolved.TrackID
	if resolver, ok := resolved.Platform.(platform.EpisodeTrackIDResolver); ok {
		base, _, _ := resolver.ParseEpisodeTrackID(resolved.TrackID)
		if strings.TrimSpace(base) != "" {
			baseTrackID = base
		}
	}

	return jsonResult(ListEpisodesOutput{
		Platform:    resolved.PlatformName,
		BaseTrackID: baseTrackID,
		Title:       resolved.Track.Title,
		Episodes:    views,
		Count:       len(views),
	})
}

// ---------------------------------------------------------------------------
// get_settings / update_settings
// ---------------------------------------------------------------------------

type GetSettingsInput struct{}

type SettingsView struct {
	ConfigPath         string   `json:"config_path"`
	DefaultPlatform    string   `json:"default_platform"`
	FallbackPlatform   string   `json:"fallback_platform"`
	DefaultQuality     string   `json:"default_quality"`
	DefaultLyricFormat string   `json:"default_lyric_format"`
	IncludeTranslation string   `json:"include_translation"`
	IncludeRoma        string   `json:"include_roma"`
	CacheDir           string   `json:"cache_dir"`
	Reloads            int      `json:"config_reloads"`
	LastReloadError    string   `json:"last_reload_error,omitempty"`
	HotReloadable      []string `json:"hot_reloadable"`
	RestartRequired    []string `json:"restart_required"`
}

func triStateLabel(v *bool) string {
	switch {
	case v == nil:
		return "auto"
	case *v:
		return "on"
	default:
		return "off"
	}
}

// settingsCatalog documents every persistent setting the settings tools expose.
//
// get_settings and update_settings build their MCP descriptions from it, so the
// documented list stays in step with RuntimeSettings instead of drifting: a new
// hot-reloadable field shows up in both descriptions the moment it is added
// here, and a lyric format added to the lyric package shows up with it.
func settingsCatalog() string {
	qualities := make([]string, 0, 5)
	for _, q := range []platform.Quality{
		platform.QualityStandard,
		platform.QualityHigh,
		platform.QualityLossless,
		platform.QualityHiRes,
		platform.QualityAtmos,
	} {
		qualities = append(qualities, q.String())
	}
	return "default_platform (config DefaultPlatform; platform name or alias, default netease) — the platform used whenever a call omits one; " +
		"fallback_platform (config SearchFallbackPlatform; platform name or alias, default netease) — tried when the default platform cannot resolve a search; " +
		"default_quality (config DefaultQuality; " + strings.Join(qualities, " | ") + "; default high when the key is absent) — used when a call omits quality, and an unavailable tier degrades to the next one; " +
		"default_lyric_format (config DefaultLyricFormat; " + lyricFormatList() + "; default lrc when the key is absent) — used by get_lyrics when format is omitted, where spl is the word-timed format with inline <mm:ss.xxx> marks; " +
		"include_translation (config DefaultLyricIncludeTranslation; auto | on | off; default auto) — server-level default for the translated lyric side-track, where auto keeps each format's own default; " +
		"include_roma (config DefaultLyricIncludeRoma; auto | on | off; default auto) — the same for the romanized side-track; " +
		"cache_dir (config CacheDir; directory path, default ./cache) — where the cache, the per-download metadata sidecars and the batch job records (<cache_dir>/jobs/<job_id>/) are written."
}

func settingsView(e *Engine) SettingsView {
	store := e.settingsStore()
	snapshot := core.RuntimeSettings{}
	view := SettingsView{
		ConfigPath:      e.core.ConfigPath,
		HotReloadable:   []string{"default_platform", "fallback_platform", "default_quality", "default_lyric_format", "include_translation", "include_roma", "cache_dir"},
		RestartRequired: []string{"log level/format", "download proxy", "enable_recognize", "[plugins.*] credentials", "multipart/retry tuning"},
	}
	if store != nil {
		snapshot = store.Snapshot()
		view.Reloads = store.ReloadCount()
		view.LastReloadError = store.LastError()
	}
	view.DefaultPlatform = snapshot.DefaultPlatform
	view.FallbackPlatform = snapshot.FallbackPlatform
	view.DefaultQuality = snapshot.DefaultQuality.String()
	view.DefaultLyricFormat = snapshot.DefaultLyricFormat
	view.IncludeTranslation = triStateLabel(snapshot.IncludeTranslation)
	view.IncludeRoma = triStateLabel(snapshot.IncludeRoma)
	view.CacheDir = snapshot.CacheDir
	return view
}

func (e *Engine) handleGetSettings(ctx context.Context, _ *mcp.CallToolRequest, _ GetSettingsInput) (*mcp.CallToolResult, any, error) {
	e.refreshSettings()
	return jsonResult(settingsView(e))
}

type UpdateSettingsInput struct {
	DefaultPlatform    *string `json:"default_platform,omitempty" jsonschema:"platform name or alias — the platform used when a call omits one (default: config DefaultPlatform, netease when absent)"`
	FallbackPlatform   *string `json:"fallback_platform,omitempty" jsonschema:"platform name or alias used when the default platform cannot resolve a search (default: config SearchFallbackPlatform, netease when absent)"`
	DefaultQuality     *string `json:"default_quality,omitempty" jsonschema:"standard | high | lossless | hires | atmos (default: config DefaultQuality, high when absent)"`
	DefaultLyricFormat *string `json:"default_lyric_format,omitempty" jsonschema:"lyric format used by get_lyrics when format is omitted (default: config DefaultLyricFormat, lrc when absent); the tool description lists every accepted format"`
	IncludeTranslation *string `json:"include_translation,omitempty" jsonschema:"auto | on | off — server-level default for the translated lyric side-track (default: config DefaultLyricIncludeTranslation, auto when absent)"`
	IncludeRoma        *string `json:"include_roma,omitempty" jsonschema:"auto | on | off — server-level default for the romanized lyric side-track (default: config DefaultLyricIncludeRoma, auto when absent)"`
	CacheDir           *string `json:"cache_dir,omitempty" jsonschema:"cache and per-download metadata directory (default: config CacheDir, ./cache when absent)"`
	Persist            *bool   `json:"persist,omitempty" jsonschema:"write the values back to config.ini so they survive a restart (default true)"`
}

type UpdateSettingsOutput struct {
	Settings  SettingsView `json:"settings"`
	Changed   []string     `json:"changed"`
	Persisted bool         `json:"persisted"`
	Note      string       `json:"note,omitempty"`
}

func (e *Engine) handleUpdateSettings(ctx context.Context, _ *mcp.CallToolRequest, in UpdateSettingsInput) (*mcp.CallToolResult, any, error) {
	e.refreshSettings()

	store := e.settingsStore()
	if store == nil {
		return nil, nil, fmt.Errorf("settings store is not available")
	}

	// Validate everything before touching the live values, so a bad argument
	// leaves the server exactly as it was.
	if in.DefaultPlatform != nil {
		if _, plat := e.lookupPlatform(*in.DefaultPlatform); plat == nil {
			return nil, nil, fmt.Errorf("unknown platform %q", *in.DefaultPlatform)
		}
	}
	if in.FallbackPlatform != nil {
		if _, plat := e.lookupPlatform(*in.FallbackPlatform); plat == nil {
			return nil, nil, fmt.Errorf("unknown platform %q", *in.FallbackPlatform)
		}
	}
	var quality platform.Quality
	if in.DefaultQuality != nil {
		parsed, err := ParseQualityInput(*in.DefaultQuality, platform.QualityHigh)
		if err != nil {
			return nil, nil, fmt.Errorf("invalid default_quality: %w", err)
		}
		quality = parsed
	}
	var translation, roma *bool
	if in.IncludeTranslation != nil {
		parsed, err := parseTriStateInput(*in.IncludeTranslation)
		if err != nil {
			return nil, nil, fmt.Errorf("invalid include_translation: %w", err)
		}
		translation = parsed
	}
	if in.IncludeRoma != nil {
		parsed, err := parseTriStateInput(*in.IncludeRoma)
		if err != nil {
			return nil, nil, fmt.Errorf("invalid include_roma: %w", err)
		}
		roma = parsed
	}

	next, previous, err := store.Apply(func(settings *core.RuntimeSettings) error {
		if in.DefaultPlatform != nil {
			settings.DefaultPlatform = strings.TrimSpace(*in.DefaultPlatform)
		}
		if in.FallbackPlatform != nil {
			settings.FallbackPlatform = strings.TrimSpace(*in.FallbackPlatform)
		}
		if in.DefaultQuality != nil {
			settings.DefaultQuality = quality
		}
		if in.DefaultLyricFormat != nil {
			settings.DefaultLyricFormat = lyricpkg.NormalizeFormat(*in.DefaultLyricFormat)
		}
		if in.IncludeTranslation != nil {
			settings.IncludeTranslation = translation
		}
		if in.IncludeRoma != nil {
			settings.IncludeRoma = roma
		}
		if in.CacheDir != nil {
			settings.CacheDir = strings.TrimSpace(*in.CacheDir)
		}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}

	changed := describeSettingsDelta(previous, next)

	persist := true
	if in.Persist != nil {
		persist = *in.Persist
	}
	out := UpdateSettingsOutput{
		Settings:  settingsView(e),
		Changed:   changed,
		Persisted: false,
	}
	if len(changed) == 0 {
		out.Note = "no values changed"
		return jsonResult(out)
	}

	if persist && e.core.Config == nil {
		out.Note = "settings applied in memory, but there is no config file to write to"
		return jsonResult(out)
	}

	if persist {
		pairs := map[string]string{
			"DefaultPlatform":                next.DefaultPlatform,
			"SearchFallbackPlatform":         next.FallbackPlatform,
			"DefaultQuality":                 next.DefaultQuality.String(),
			"DefaultLyricFormat":             next.DefaultLyricFormat,
			"DefaultLyricIncludeTranslation": triStateLabel(next.IncludeTranslation),
			"DefaultLyricIncludeRoma":        triStateLabel(next.IncludeRoma),
			"CacheDir":                       next.CacheDir,
		}
		if err := e.core.Config.PersistTopLevelKeys(pairs); err != nil {
			out.Note = "settings applied in memory, but writing config.ini failed: " + err.Error()
			return jsonResult(out)
		}
		store.MarkPersisted()
		out.Persisted = true
		out.Note = "applied immediately and written to config.ini"
	} else {
		out.Note = "applied in memory only; the previous value returns after a restart"
	}

	if e.core.Logger != nil {
		e.core.Logger.Info("runtime settings updated", "changed", changed, "persisted", out.Persisted)
	}
	return jsonResult(out)
}

func parseTriStateInput(raw string) (*bool, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "auto", "default":
		return nil, nil
	case "true", "on", "yes", "1", "enable", "enabled":
		v := true
		return &v, nil
	case "false", "off", "no", "0", "disable", "disabled":
		v := false
		return &v, nil
	default:
		return nil, fmt.Errorf("expected auto, on or off, got %q", raw)
	}
}

func describeSettingsDelta(before, after core.RuntimeSettings) []string {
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
	if (before.IncludeTranslation == nil) != (after.IncludeTranslation == nil) ||
		(before.IncludeTranslation != nil && *before.IncludeTranslation != *after.IncludeTranslation) {
		changed = append(changed, "include_translation")
	}
	if (before.IncludeRoma == nil) != (after.IncludeRoma == nil) ||
		(before.IncludeRoma != nil && *before.IncludeRoma != *after.IncludeRoma) {
		changed = append(changed, "include_roma")
	}
	if before.CacheDir != after.CacheDir {
		changed = append(changed, "cache_dir")
	}
	return changed
}
