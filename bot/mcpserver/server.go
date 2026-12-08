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
  3. get_download_info — inspect a direct CDN URL and its size without writing files.
  4. download_music — resolve, download, duration-verify and tag a file on disk.
  5. get_lyrics     — render lyrics in LRC/SPL/SRT/ASS/YRC/TTML and other formats.
  6. get_playlist   — enumerate album/playlist tracks.
  7. get_artist     — artist profile and published-work count.
  8. list_episodes  — multi-part resources (a Bilibili video's P1/P2/…).
  9. platform_status — per-platform credential health and auto-renew state.
 10. recognize_audio — identify a local audio file by fingerprint.

Pass a platform URL or share link directly to download_music / get_lyrics /
get_download_info; short links (v.douyin.com, b23.tv, …) are followed
automatically, and keyword resolution falls back to search.
Qualities are standard, high, lossless, hires and atmos, and an unavailable
tier degrades to the next one rather than failing outright.

Credentialed catalogues (QQ Music, Kugou, Spotify, Apple Music, ...) only reach
high tiers when their cookies or tokens are configured in the server's config.ini.`

// NewServer builds the MCP server with every music tool registered.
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
		Name:        "list_platforms",
		Description: "List the music platforms this server can talk to, with their capabilities (download/search/lyrics/recognition, Hi-Res, Atmos) and which one is the default.",
	}, engine.handleListPlatforms)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "search_music",
		Description: "Search a music platform by keywords and return the matching tracks (title, artists, album, duration, cover). Use this to find a track when you do not have a link or ID.",
	}, engine.handleSearchMusic)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "get_track",
		Description: "Resolve a platform URL, share link or raw track ID into full track metadata without downloading audio.",
	}, engine.handleGetTrack)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "get_download_info",
		Description: "Resolve a track and return its direct audio URL, format, bitrate, size and any required headers — no file is written. Useful when you want to stream or fetch the audio yourself.",
	}, engine.handleGetDownloadInfo)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "download_music",
		Description: "Resolve a track, download the best available quality to disk, verify the audio is the full track (not a preview) and optionally embed tags and cover art. Returns the absolute file path.",
	}, engine.handleDownloadMusic)

	mcp.AddTool(server, &mcp.Tool{
		Name: "get_lyrics",
		Description: "Fetch a track's lyrics and render them in a chosen format. Formats: " +
			lyricFormatList() + ", plus \"raw\" for the verbatim platform text. " +
			"SPL, ASS, TTML, LQE and AMJSON merge the translated side-track by default; " +
			"pass include_translation explicitly to override that.",
	}, engine.handleGetLyrics)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "get_playlist",
		Description: "Resolve an album or playlist URL/ID and list its tracks (with a configurable cap).",
	}, engine.handleGetPlaylist)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "get_artist",
		Description: "Resolve an artist URL/ID into a profile (name, avatar, page URL) and, where the catalogue knows it, the number of published works.",
	}, engine.handleGetArtist)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "list_episodes",
		Description: "List the selectable sub-items of a multi-part resource — e.g. a Bilibili video with several parts (P1/P2/…). Pass the returned track_id to download_music to fetch one specific part.",
	}, engine.handleListEpisodes)

	mcp.AddTool(server, &mcp.Tool{
		Name: "get_settings",
		Description: "Read every persistent setting this server exposes, with its live value. Settable, hot-reloadable keys: " +
			settingsCatalog() +
			" Also returns config_path, config_reloads, last_reload_error, and the hot_reloadable / restart_required lists. " +
			"config.ini is re-read whenever it changes on disk, so an edit made outside this server shows up here without a restart.",
	}, engine.handleGetSettings)

	mcp.AddTool(server, &mcp.Tool{
		Name: "update_settings",
		Description: "Change persistent settings. Values apply to the very next call with no restart, and are written back to config.ini unless persist=false. Settable: " +
			settingsCatalog() +
			" persist (bool, default true) — false keeps the change in memory only until a restart or the next external config.ini reload. " +
			"Fields you omit keep their current value; the response lists the changed keys and whether they were persisted. " +
			"Anything not listed here (log level and format, download proxy, enable_recognize, [plugins.*] credentials, multipart/retry tuning) needs a restart and must be edited in config.ini directly.",
	}, engine.handleUpdateSettings)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "platform_status",
		Description: "Report per-platform login/credential health and auto-renew state (whether a configured cookie is still valid, who it belongs to, when it expires). Useful for diagnosing why a platform returns partial or low-quality results.",
	}, engine.handlePlatformStatus)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "recognize_audio",
		Description: "Identify a local audio file by audio fingerprint (听歌识曲). Reads the file from the machine running this server and returns the matched track.",
	}, engine.handleRecognizeAudio)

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
