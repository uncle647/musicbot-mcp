package mcpserver

import (
	"context"
	"errors"
	"net"
	"net/http"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// ServerName is the MCP implementation name advertised to clients.
const ServerName = "musicbot-go"

const serverInstructions = `MusicBot-Go exposes multi-platform music resolution over MCP.

Typical flow:
 1. list_platforms — see which catalogues are configured and what each can do.
 2. search_music   — turn keywords into platform tracks.
 3. get_download_info — inspect direct CDN URLs and sizes without writing files.
 4. download_music — resolve, download, duration-verify and tag one file on disk.
 5. get_lyrics     — render one or more tracks' lyrics and WRITE THEM TO FILES;
    output_dir is required and the lyric text itself is never returned.
 6. get_playlist   — enumerate album/playlist tracks.
 7. get_artist     — artist profile and published-work count.
 8. list_episodes  — multi-part resources (a Bilibili video's P1/P2/…).
 9. platform_status — per-platform credential health and auto-renew state.
 10. recognize_audio — identify a local audio file by fingerprint.
 11. batch_lyrics / batch_download — one call for a whole track list or playlist,
    written to disk server-side, with batch_status following a long job.

Multi-input: get_track, get_download_info and get_lyrics accept several tracks in
one call, separated by newlines, semicolons or commas (full-width forms work too).
The per-call cap is 50 for get_track, 32 for get_download_info and 32 for get_lyrics;
split larger lists into several calls. An item that fails is reported in place and
does not fail the rest of the call.

Pass a platform URL or share link directly to download_music / get_lyrics /
get_download_info; short links (v.douyin.com, b23.tv, …) are followed
automatically, and keyword resolution falls back to search.
Qualities are standard, high, lossless, hires and atmos, and an unavailable
tier degrades to the next one rather than failing outright.

Lyrics are files, not text. get_lyrics writes <output_dir>/<filename>.<ext> and
returns paths plus per-track metadata; read those files with a script instead of
asking the server to echo lyric documents back. Existing files are skipped unless
overwrite=true. For a library-sized run use batch_lyrics (a playlist source or a
long job) or call get_lyrics in chunks of 32; do not loop one track per call when
the list is already known.

Credentialed catalogues (QQ Music, Kugou, Spotify, Apple Music, ...) only reach
high tiers when their cookies or tokens are configured in the server's config.ini.`

// Description fragments shared by several tools. The same input grammar, quality
// policy and job model recur across the tool list, so the wording lives in one
// place: changing a policy updates every description that promises it, and the
// contract test can assert each fragment is present where it applies.
const (
	inputKindsDoc = "An input may be a platform URL, a share link (short links such as b23.tv or v.douyin.com are followed automatically), a bare track ID or a search phrase; a phrase resolves through search on the hinted or default platform."

	qualityLadderDoc = "An unavailable quality tier degrades to the next lower one instead of failing, and the result reports the tier actually used."

	resolvedByDoc = "resolved_by records how each input was matched: url (an exact link), text (a share code), id (a bare id) or search (a guess) — use it to tell a confident match from a search guess."

	batchWaitDoc = "The call returns when the job finishes or wait_seconds (default 20) expires; a job that outlives it keeps running server-side, so a client timeout or disconnect does not cancel it — follow it with batch_status and the returned job_id."
)

// NewServer builds the MCP server with every music tool registered.
//
// Every capability a caller can reach must be announced here or in the tool's
// input schema: a client injects exactly these strings and the JSON schema into
// its context, and nothing else — a feature that is missing from this file is a
// feature the model will never think to use.
func NewServer(engine *Engine, version string) *mcp.Server {
	server := mcp.NewServer(&mcp.Implementation{
		Name:        ServerName,
		Title:       "MusicBot-Go",
		Description: "Multi-platform music search, download and lyrics over MCP",
		Version:     version,
	}, &mcp.ServerOptions{
		Instructions: serverInstructions,
	})

	mcp.AddTool(server, &mcp.Tool{
		Name: "list_platforms",
		Description: "List the music platforms this server can talk to, with their capabilities (download/search/lyrics/recognition, Hi-Res, Atmos), which one is the default and which one is the search fallback. " +
			"Every \"platform\" argument elsewhere accepts either these names or their aliases, so call this once before guessing a platform name.",
	}, engine.handleListPlatforms)

	mcp.AddTool(server, &mcp.Tool{
		Name: "search_music",
		Description: "Search one music platform by keywords and return the matching tracks (title, artists, album, duration, cover). Use this to find a track when you do not have a link or ID. " +
			"The search runs on one platform only — query another for a second opinion; a platform without search support (see list_platforms) returns an error.",
	}, engine.handleSearchMusic)

	mcp.AddTool(server, &mcp.Tool{
		Name: "get_track",
		Description: "Resolve one or more track inputs into full track metadata without downloading audio. " + inputKindsDoc + " " +
			"Separate several inputs with newlines, semicolons or commas (max 50 per call; blanks and duplicates are dropped). " +
			"Each input gets its own result with status ok or failed — one bad input does not fail the call — and " + resolvedByDoc +
			" Check it before downloading when the input was a phrase rather than a link.",
	}, engine.handleGetTrack)

	mcp.AddTool(server, &mcp.Tool{
		Name: "get_download_info",
		Description: "Resolve one or more tracks and return their direct audio URL, format, bitrate, size and any required headers — no file is written. " + inputKindsDoc + " " +
			"Separate several inputs with newlines, semicolons or commas (max 32 per call). " + qualityLadderDoc + " " +
			"Each input gets its own result with status ok or failed — one bad input does not fail the call. " +
			"url may be short-lived: expires_at says when to resolve it again, candidate_urls are alternates for the same track, max_chunk_size is the range size the CDN accepts, and size_is_advisory marks a catalogue estimate instead of a measured length. " +
			"Useful when you want to stream or fetch the audio yourself.",
	}, engine.handleGetDownloadInfo)

	mcp.AddTool(server, &mcp.Tool{
		Name: "download_music",
		Description: "Resolve one track, download the best available quality to disk, verify the audio is the full track (not a preview) and optionally embed tags and cover art. " + inputKindsDoc + " " + qualityLadderDoc + " " +
			"The file lands at <output_dir>/<platform>/<quality>/<artist> - <title>.<ext>, the returned path is authoritative, and warnings collects any degradation, missing ffprobe or tagging/cover problem. " +
			"A repeat call reuses an already-completed file (cached_file=true) unless overwrite=true. Use batch_download for more than one track.",
	}, engine.handleDownloadMusic)

	mcp.AddTool(server, &mcp.Tool{
		Name: "get_lyrics",
		Description: "Fetch lyrics for one or more tracks and WRITE them to files; the rendered text is never returned, so a script can read the files directly. " + inputKindsDoc + " " +
			"Separate several inputs with newlines, semicolons or commas (max 32 per call); for a longer list or a whole playlist use batch_lyrics. " +
			"Every track becomes <output_dir>/<filename>.<ext> (filename defaults to \"{artist} - {title}\"; placeholders: {artist} {title} {album} {track} {disc} {year} {platform} {id} {index}) and output_dir is created when missing. " +
			"The result lists each path, format, size and per-track metadata with status saved, skipped or failed; an existing file is skipped unless overwrite=true, and two tracks that share a name get a [platform:id] suffix instead of overwriting each other. " +
			"Formats: " + lyricFormatList() + ", plus \"raw\" for the verbatim platform text; trans and roma emit only the translation or romanization side-track. " +
			"SPL, ASS, TTML, LQE and AMJSON merge the translated side-track by default; pass include_translation explicitly to override that. has_translation and has_roma report whether a side-track actually renders, and has_word_timing whether the platform supplied word-level timing — a word-timed format falls back to line-level output when it is false. " +
			"A platform that only serves untimed text cannot render a timing-based format: that item fails and names the formats that do work.",
	}, engine.handleGetLyrics)

	mcp.AddTool(server, &mcp.Tool{
		Name: "get_playlist",
		Description: "Resolve an album or playlist URL/ID and list its tracks (limit defaults to 50, max 500). " +
			"Pass a returned track id together with its platform to download_music or get_lyrics, or hand the playlist URL to batch_lyrics / batch_download as source.",
	}, engine.handleGetPlaylist)

	mcp.AddTool(server, &mcp.Tool{
		Name: "get_artist",
		Description: "Resolve an artist URL/ID into a profile (name, avatar, page URL) and, where the catalogue knows it, the number of published works. " +
			"It needs an artist link or artist id — for a bare artist name call search_music first.",
	}, engine.handleGetArtist)

	mcp.AddTool(server, &mcp.Tool{
		Name: "list_episodes",
		Description: "List the selectable sub-items of a multi-part resource — e.g. a Bilibili video with several parts (P1/P2/…). Only platforms that expose episodes support it; the error names the platform otherwise. " +
			"Pass a returned track_id to download_music or get_lyrics to fetch one specific part; base_track_id is the id of the whole resource.",
	}, engine.handleListEpisodes)

	mcp.AddTool(server, &mcp.Tool{
		Name: "get_settings",
		Description: "Read the hot-reloadable persistent settings and their live values. Settable keys: " +
			settingsCatalog() +
			" Also returns config_path, config_reloads, last_reload_error and the hot_reloadable / restart_required lists; " +
			"anything in restart_required (log level and format, download proxy, enable_recognize, [plugins.*] credentials, multipart/retry tuning) can only be changed by editing config.ini and restarting. " +
			"config.ini is re-read whenever it changes on disk, so an edit made outside this server shows up here without a restart.",
	}, engine.handleGetSettings)

	mcp.AddTool(server, &mcp.Tool{
		Name: "update_settings",
		Description: "Change persistent settings. Values apply to the very next call with no restart, and are written back to config.ini unless persist=false. Settable: " +
			settingsCatalog() +
			" persist (bool, default true) — false keeps the change in memory only until a restart or the next external config.ini reload. " +
			"Fields you omit keep their current value; the response lists the changed keys and whether they were persisted. " +
			"Validation runs before anything is applied: an unknown platform or an invalid value rejects the whole call and leaves the server unchanged. " +
			"Anything not listed here (log level and format, download proxy, enable_recognize, [plugins.*] credentials, multipart/retry tuning) needs a restart and must be edited in config.ini directly.",
	}, engine.handleUpdateSettings)

	mcp.AddTool(server, &mcp.Tool{
		Name: "platform_status",
		Description: "Report per-platform login/credential health and auto-renew state (whether a configured cookie is still valid, who it belongs to, when it expires). " +
			"A platform with has_account=true but logged_in=false has an expired or rejected credential. " +
			"Useful for diagnosing why a platform returns partial or low-quality results.",
	}, engine.handlePlatformStatus)

	mcp.AddTool(server, &mcp.Tool{
		Name: "recognize_audio",
		Description: "Identify a local audio file by audio fingerprint (听歌识曲). The path is read on the machine running this server, not the client. " +
			"Recognition needs EnableRecognize and a recognizer plugin (netease ships one); the error says which precondition is missing. " +
			"Returns the matched platform, track id and track metadata.",
	}, engine.handleRecognizeAudio)

	mcp.AddTool(server, &mcp.Tool{
		Name: "batch_lyrics",
		Description: "Batch version of get_lyrics for a playlist or a long list: pass source (one album/playlist URL, expanded server-side) or inputs (a list longer than the 32-item get_lyrics cap), plus an absolute output_dir. " +
			"Each track becomes <filename>.<ext> (filename template defaults to \"{artist} - {title}\"; placeholders: {artist} {title} {album} {track} {disc} {year} {platform} {id} {index}), and one JSON line per finished item is appended to <cache_dir>/jobs/<job_id>/items.jsonl. " +
			"The lyric text is never returned: the files are the output. " + batchWaitDoc + " " +
			"skip_existing (default true) makes a re-run cheap; use limit, concurrency and retries to bound and tune the job.",
	}, engine.handleBatchLyrics)

	mcp.AddTool(server, &mcp.Tool{
		Name: "batch_download",
		Description: "Download many tracks in one call. Pass source (an album/playlist URL, expanded server-side) or an explicit inputs list, plus an absolute output_dir. " +
			"Every track is resolved, downloaded at the best available quality, duration-verified and tagged exactly like download_music, but the list runs server-side with bounded concurrency (1-8 workers) and a per-item manifest under <cache_dir>/jobs/<job_id>/. " +
			batchWaitDoc + " skip_existing (default true) reuses files from earlier runs; quality and embed_tags behave as in download_music, and limit, concurrency and retries bound and tune the job.",
	}, engine.handleBatchDownload)

	mcp.AddTool(server, &mcp.Tool{
		Name: "batch_status",
		Description: "Report one batch job started by batch_lyrics or batch_download: state (running, done or canceled), counters, elapsed time, the most recent item records, the failures, the manifest path and the per-item resolved_by. " +
			"Pass wait_seconds to block until it finishes (max 300), cancel=true to stop it (finished items stay on disk), items=N (max 50) to see more records. " +
			"failed counts every failure while errors lists only the first 5 — read items.jsonl for the rest. " +
			"Jobs live under <cache_dir>/jobs/<job_id>/ (status.json, items.jsonl, request.json) and survive a server restart, so the manifest can be read, and its failures re-run, without this tool.",
	}, engine.handleBatchStatus)

	return server
}

// RunStdio serves MCP over stdin/stdout, the transport desktop clients use.
func RunStdio(ctx context.Context, server *mcp.Server) error {
	return server.Run(ctx, &mcp.StdioTransport{})
}

// RunHTTP serves MCP over the streamable HTTP transport. The handler is mounted
// at both "/" and "/mcp" so a client can use either conventional path.
func RunHTTP(ctx context.Context, server *mcp.Server, addr string) error {
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, nil)

	mux := http.NewServeMux()
	mux.Handle("/mcp", handler)
	mux.Handle("/", handler)
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok","server":"` + ServerName + `"}`))
	})

	httpServer := &http.Server{
		Addr:              addr,
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}

	// Bind explicitly so a port conflict is reported instead of racing inside
	// ListenAndServe, and so the caller learns the real address for ":0".
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}

	errCh := make(chan error, 1)
	go func() {
		errCh <- httpServer.Serve(listener)
	}()

	select {
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return httpServer.Shutdown(shutdownCtx)
	}
}
