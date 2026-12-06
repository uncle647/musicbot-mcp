// Command musicbot-mcp serves the MusicBot-Go music backend over the Model
// Context Protocol.
//
// It replaces the former Telegram entry point: same 15+ platform adapters, same
// download/verification/tagging pipeline, but the transport is MCP (stdio or
// streamable HTTP) instead of a chat bot.
package main

import (
	"context"
	_ "embed"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"runtime"
	"strings"
	"syscall"

	"github.com/liuran001/MusicBot-Go/bot/config"
	"github.com/liuran001/MusicBot-Go/bot/core"
	logpkg "github.com/liuran001/MusicBot-Go/bot/logger"
	"github.com/liuran001/MusicBot-Go/bot/mcpserver"
	_ "github.com/liuran001/MusicBot-Go/plugins/all"
	"github.com/liuran001/MusicBot-Go/plugins/spotify"
)

// configTemplate is the example config compiled into the binary. A missing
// config file is written out so a fresh deployment only needs the binary to
// bootstrap its own configuration.
//
//go:embed config_example.ini
var configTemplate []byte

var (
	versionName = "dev"
	commitSHA   = ""
	buildTime   = ""
)

// ensureConfig writes the embedded template to path when no config file exists
// yet.
func ensureConfig(path string) (created bool, err error) {
	if _, statErr := os.Stat(path); statErr == nil {
		return false, nil
	} else if !os.IsNotExist(statErr) {
		return false, statErr
	}

	if dir := strings.TrimSpace(path); dir != "" {
		if parent := dir[:strings.LastIndexAny(dir, `/\`)+1]; parent != "" {
			if err := os.MkdirAll(parent, 0o755); err != nil {
				return false, err
			}
		}
	}

	if err := os.WriteFile(path, configTemplate, 0o644); err != nil {
		return false, err
	}
	return true, nil
}

func main() {
	configPath := flag.String("c", "config.ini", "配置文件路径")
	transport := flag.String("transport", "stdio", "MCP 传输方式: stdio 或 http")
	addr := flag.String("addr", "127.0.0.1:8080", "HTTP 传输监听地址（仅 -transport http 时使用）")
	showVersion := flag.Bool("version", false, "打印版本信息后退出")

	spotifyLogin := flag.Bool("spotify-login", false, "运行一次性 Spotify 授权登录（获取原生音频下载所需的长期凭据），完成后退出")
	spotifyLoginPort := flag.Int("spotify-login-port", 0, "Spotify 授权回调监听端口（0 为随机，远程服务器可固定后做端口转发）")
	spotifyVerify := flag.Bool("spotify-verify", false, "探测 AAC+Widevine 链路是否可用（诊断用）。先不带 code 运行获取授权链接，授权后用 -spotify-code 粘贴回来")
	spotifyCode := flag.String("spotify-code", "", "授权后从回调地址里复制的 code（配合 -spotify-verify 使用）")
	spotifyCookie := flag.String("spotify-cookie", "", "用 sp_dc cookie 探测 Widevine 链路（诊断用，从浏览器登录 open.spotify.com 后复制 sp_dc）")
	spotifyWvdDir := flag.String("spotify-wvd-dir", "", "批量测试一个目录里的所有 .wvd 设备，找出未被 Spotify 吊销的（配合 -spotify-cookie 用）")
	spotifyUser := flag.String("spotify-user", "", "测试 device-free 的 OGG 路径：账号用户名（配合 -spotify-pass）")
	spotifyPass := flag.String("spotify-pass", "", "测试 device-free 的 OGG 路径：账号密码")
	spotifyOgg := flag.Bool("spotify-ogg", false, "测试 device-free 的 OGG 路径（sp_dc → AP token，无 Widevine 设备，配合 -spotify-cookie）")
	spotifyTrack := flag.String("spotify-track", "", "测试用的曲目 ID（默认 Mr. Brightside）")
	flag.Parse()

	build := core.BuildInfo{
		RuntimeVer: runtime.Version(),
		BinVersion: versionName,
		CommitSHA:  commitSHA,
		BuildTime:  buildTime,
		BuildArch:  fmt.Sprintf("%s/%s", runtime.GOOS, runtime.GOARCH),
	}

	if *showVersion {
		fmt.Fprintf(os.Stderr, "%s (%s, %s, %s %s)\n", versionName, commitSHA, buildTime, runtime.GOOS, runtime.GOARCH)
		return
	}

	if created, err := ensureConfig(*configPath); err != nil {
		fmt.Fprintf(os.Stderr, "Failed to write config file: %v\n", err)
		os.Exit(1)
	} else if created {
		fmt.Fprintf(os.Stderr, "未找到配置文件，已生成默认配置: %s\n请填写平台凭证后重新启动。\n", *configPath)
		os.Exit(0)
	}

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	// One-shot Spotify diagnostics. They only need config + logger, and they
	// exist so the operator can obtain credentials without the bot UI.
	if handled, err := runSpotifyDiagnostics(ctx, *configPath, spotifyDiagnostics{
		login:     *spotifyLogin,
		loginPort: *spotifyLoginPort,
		verify:    *spotifyVerify,
		code:      *spotifyCode,
		cookie:    *spotifyCookie,
		wvdDir:    *spotifyWvdDir,
		user:      *spotifyUser,
		pass:      *spotifyPass,
		ogg:       *spotifyOgg,
		track:     *spotifyTrack,
	}); handled {
		if err != nil {
			fmt.Fprintf(os.Stderr, "Spotify 诊断失败: %v\n", err)
			os.Exit(1)
		}
		return
	}

	appRuntime, err := core.New(ctx, *configPath, build)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Failed to start: %v\n", err)
		os.Exit(1)
	}
	defer func() { _ = appRuntime.Close() }()

	if err := appRuntime.Start(ctx); err != nil {
		appRuntime.Logger.Warn("background services failed to start", "error", err)
	}

	engine := mcpserver.NewEngine(appRuntime)
	server := mcpserver.NewServer(engine, versionName)

	initial := appRuntime.Settings().Snapshot()
	appRuntime.Logger.Info("musicbot-go MCP server starting",
		"transport", *transport,
		"platforms", appRuntime.PlatformManager.List(),
		"default_platform", initial.DefaultPlatform,
		"default_quality", initial.DefaultQuality.String(),
		"download_dir", initial.DownloadDir,
		"config_hot_reload", true,
	)

	var runErr error
	switch strings.ToLower(strings.TrimSpace(*transport)) {
	case "stdio":
		runErr = mcpserver.RunStdio(ctx, server)
	case "http", "streamable-http", "sse":
		appRuntime.Logger.Info("listening", "addr", *addr, "path", "/mcp")
		runErr = mcpserver.RunHTTP(ctx, server, *addr)
	default:
		fmt.Fprintf(os.Stderr, "unknown transport %q: use stdio or http\n", *transport)
		os.Exit(1)
	}

	if runErr != nil && ctx.Err() == nil {
		fmt.Fprintf(os.Stderr, "MCP server stopped: %v\n", runErr)
		os.Exit(1)
	}
}

type spotifyDiagnostics struct {
	login     bool
	loginPort int
	verify    bool
	code      string
	cookie    string
	wvdDir    string
	user      string
	pass      string
	ogg       bool
	track     string
}

// runSpotifyDiagnostics dispatches the one-shot Spotify flags. handled reports
// whether any of them was requested.
func runSpotifyDiagnostics(ctx context.Context, configPath string, opts spotifyDiagnostics) (handled bool, err error) {
	needsConfig := opts.login || opts.verify || opts.cookie != "" || opts.wvdDir != "" || (opts.user != "" && opts.pass != "") || opts.ogg
	if !needsConfig {
		return false, nil
	}

	conf, log, err := loadConfigAndLogger(configPath)
	if err != nil {
		return true, err
	}

	switch {
	case opts.ogg && opts.cookie != "":
		return true, spotify.RunVerifyOGGCookie(ctx, conf, log, opts.cookie, opts.user, opts.track)
	case opts.user != "" && opts.pass != "":
		return true, spotify.RunVerifyPassword(ctx, conf, log, opts.user, opts.pass, "")
	case opts.wvdDir != "":
		if opts.cookie == "" {
			return true, fmt.Errorf("需要 -spotify-cookie <sp_dc> 一起用")
		}
		return true, spotify.RunBatchWvd(ctx, conf, log, opts.cookie, opts.wvdDir, "")
	case opts.cookie != "":
		return true, spotify.RunVerifyCookie(ctx, conf, log, opts.cookie, "")
	case opts.verify:
		return true, spotify.RunVerifyManual(ctx, conf, log, opts.code, "")
	case opts.login:
		return true, spotify.RunLogin(ctx, conf, log, opts.loginPort, nil)
	}
	return false, nil
}

func loadConfigAndLogger(configPath string) (*config.Config, *logpkg.Logger, error) {
	conf, err := config.Load(configPath)
	if err != nil {
		return nil, nil, fmt.Errorf("failed loading config: %w", err)
	}
	log, err := logpkg.NewWithWriter(conf.GetString("LogLevel"), conf.GetString("LogFormat"), conf.GetBool("LogSource"), os.Stderr)
	if err != nil {
		log, _ = logpkg.NewWithWriter("info", "text", false, os.Stderr)
	}
	return conf, log, nil
}
