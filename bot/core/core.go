// Package core assembles the Telegram-free runtime that backs the MCP server.
//
// It is the MCP counterpart of the former bot/app wiring: configuration,
// logging, the platform plugin registry, dynamic plugins, the recognition
// service, the download service and ID3 tagging. Nothing here knows about
// Telegram, message handlers, download queues or the SQLite send cache — those
// exist to push files into chats, which is exactly what this build does not do.
package core

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/liuran001/MusicBot-Go/bot/config"
	"github.com/liuran001/MusicBot-Go/bot/download"
	"github.com/liuran001/MusicBot-Go/bot/dynplugin"
	"github.com/liuran001/MusicBot-Go/bot/id3"
	logpkg "github.com/liuran001/MusicBot-Go/bot/logger"
	"github.com/liuran001/MusicBot-Go/bot/platform"
	platformplugins "github.com/liuran001/MusicBot-Go/bot/platform/plugins"
	"github.com/liuran001/MusicBot-Go/bot/recognize"
)

// BuildInfo carries build-time metadata reported by the MCP server.
type BuildInfo struct {
	RuntimeVer string
	BinVersion string
	CommitSHA  string
	BuildTime  string
	BuildArch  string
}

// Core holds every dependency the music tools need.
type Core struct {
	ConfigPath string
	Config     *config.Config
	Logger     *logpkg.Logger

	PlatformManager  platform.Manager
	DynPlugins       *dynplugin.Manager
	RecognizeService recognize.Service
	TagProviders     map[string]id3.ID3TagProvider

	DownloadService *download.DownloadService
	ID3Service      *id3.ID3Service

	// settings holds every knob that may change while the process runs. Read it
	// through Settings().Snapshot() on each call; do not cache the snapshot
	// across calls, or a hot reload will not be visible.
	settings *SettingsStore

	RecognizeEnabled    bool
	DurationVerifyLimit time.Duration

	Build BuildInfo
}

// Settings exposes the hot-reloadable settings store.
func (c *Core) Settings() *SettingsStore {
	if c == nil {
		return nil
	}
	return c.settings
}

// New loads config and wires the runtime. Log records go to stderr so the MCP
// stdio transport keeps an uncorrupted stdout.
func New(ctx context.Context, configPath string, build BuildInfo) (*Core, error) {
	conf, err := config.Load(configPath)
	if err != nil {
		return nil, fmt.Errorf("load config: %w", err)
	}

	log, err := logpkg.NewWithWriter(conf.GetString("LogLevel"), conf.GetString("LogFormat"), conf.GetBool("LogSource"), os.Stderr)
	if err != nil {
		return nil, fmt.Errorf("init logger: %w", err)
	}

	manager, dynManager, tagProviders, recognizer := initPlatforms(ctx, conf, log)

	c := &Core{
		ConfigPath:       configPath,
		Config:           conf,
		Logger:           log,
		PlatformManager:  manager,
		DynPlugins:       dynManager,
		RecognizeService: recognizer,
		TagProviders:     tagProviders,
		ID3Service:       id3.NewID3Service(log),
		settings:         newSettingsStore(configPath, conf, log),
		RecognizeEnabled: conf.GetBool("EnableRecognize"),
		Build:            build,
	}

	if _, err := parseTriState(conf.GetString("DefaultLyricIncludeTranslation")); err != nil {
		log.Warn("invalid DefaultLyricIncludeTranslation, falling back to auto", "error", err)
	}
	if _, err := parseTriState(conf.GetString("DefaultLyricIncludeRoma")); err != nil {
		log.Warn("invalid DefaultLyricIncludeRoma, falling back to auto", "error", err)
	}

	c.DownloadService = download.NewDownloadService(download.DownloadServiceOptions{
		Timeout:              time.Duration(conf.GetInt("DownloadTimeout")) * time.Second,
		Proxy:                strings.TrimSpace(conf.GetString("DownloadProxy")),
		CheckMD5:             conf.GetBool("CheckMD5"),
		MaxRetries:           conf.GetInt("DownloadMaxRetries"),
		EnableMultipart:      conf.GetBool("EnableMultipartDownload"),
		MultipartConcurrency: conf.GetInt("MultipartConcurrency"),
		MultipartMinSize:     int64(conf.GetInt("MultipartMinSizeMB")) * 1024 * 1024,
	})

	return c, nil
}

// Start brings up background services. Plugin platforms that need a session
// (cookie refreshers, recognition runtimes) are started by their own factories,
// so only the recognizer is started here.
func (c *Core) Start(ctx context.Context) error {
	if c == nil || c.RecognizeService == nil {
		return nil
	}
	if !c.RecognizeEnabled {
		return nil
	}
	if err := c.RecognizeService.Start(ctx); err != nil {
		// Recognition is an optional tool; a failure must not take the server
		// down with it.
		c.Logger.Warn("audio recognition service failed to start", "error", err)
		return nil
	}
	c.Logger.Info("audio recognition service started")
	return nil
}

// Close releases held resources.
func (c *Core) Close() error {
	if c == nil {
		return nil
	}
	var errs []string
	if c.RecognizeService != nil {
		if err := c.RecognizeService.Stop(); err != nil {
			errs = append(errs, err.Error())
		}
	}
	if c.Logger != nil {
		if err := c.Logger.Close(); err != nil {
			errs = append(errs, err.Error())
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("%s", strings.Join(errs, "; "))
	}
	return nil
}

// initPlatforms replays the static/dynamic plugin registration the bot used to
// perform, minus every handler-side concern.
func initPlatforms(
	ctx context.Context,
	conf *config.Config,
	log *logpkg.Logger,
) (
	platform.Manager,
	*dynplugin.Manager,
	map[string]id3.ID3TagProvider,
	recognize.Service,
) {
	manager := platform.NewManager()
	dynManager := dynplugin.NewManager(log)
	tagProviders := make(map[string]id3.ID3TagProvider)
	var recognizer recognize.Service

	names := conf.PluginNames()
	if len(names) == 0 {
		names = platformplugins.Names()
	}
	for _, name := range names {
		enabled := true
		if pluginCfg, ok := conf.GetPluginConfig(name); ok {
			if _, hasKey := pluginCfg["enabled"]; hasKey {
				enabled = conf.GetPluginBool(name, "enabled")
			}
		}
		if !enabled {
			log.Info("plugin disabled by config", "plugin", name)
			continue
		}
		factory, ok := platformplugins.Get(name)
		if !ok {
			continue
		}
		contrib, err := factory(conf, log)
		if err != nil {
			log.Error("plugin init failed", "plugin", name, "error", err)
			continue
		}
		if contrib == nil {
			continue
		}
		platformsToRegister := contrib.Platforms
		if len(platformsToRegister) == 0 && contrib.Platform != nil {
			platformsToRegister = []platform.Platform{contrib.Platform}
		}
		for _, plat := range platformsToRegister {
			if plat == nil {
				continue
			}
			manager.Register(plat)
			if contrib.ID3 != nil {
				tagProviders[plat.Name()] = contrib.ID3
			}
		}
		if contrib.Recognizer != nil {
			if recognizer == nil {
				recognizer = contrib.Recognizer
			} else {
				log.Warn("multiple recognizers configured; ignoring extra")
			}
		}
	}

	if err := dynManager.Load(ctx, conf, manager); err != nil {
		log.Warn("dynamic plugin load failed", "error", err)
	}

	return manager, dynManager, tagProviders, recognizer
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

// parseTriState maps a config string onto the tri-state used for lyric
// side-tracks: nil (auto — leave it to the format), true, or false.
func parseTriState(raw string) (*bool, error) {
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
