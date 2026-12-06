package mcpserver

import (
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"

	"github.com/liuran001/MusicBot-Go/bot/platform"
)

// sidecarRecord remembers which track produced a file on disk. It exists
// because tagging rewrites the audio container: the file size after tagging no
// longer equals the platform's declared size, so "same size as the catalogue"
// cannot be the cache-hit test. Storing the transfer size and the track
// identity instead keeps reuse correct without polling the network.
//
// Records live under <CacheDir>/.meta so the user's download directory only
// ever contains audio.
type sidecarRecord struct {
	Platform     string   `json:"platform"`
	Quality      string   `json:"quality"`
	TrackID      string   `json:"track_id"`
	Title        string   `json:"title,omitempty"`
	Artists      []string `json:"artists,omitempty"`
	OutputPath   string   `json:"output_path"`
	TransferSize int64    `json:"transfer_size"`
	TagsEmbedded bool     `json:"tags_embedded"`
	DownloadedAt string   `json:"downloaded_at"`
}

func (e *Engine) sidecarPath(platformName string, quality platform.Quality, fileName string) string {
	sum := sha1.Sum([]byte(platformName + "|" + quality.String() + "|" + fileName))
	digest := hex.EncodeToString(sum[:])
	base := e.settings().CacheDir
	if base == "" {
		base = "./cache"
	}
	return filepath.Join(base, ".meta", platformName, digest+".json")
}

func readSidecar(path string) *sidecarRecord {
	if path == "" {
		return nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var record sidecarRecord
	if err := json.Unmarshal(data, &record); err != nil {
		return nil
	}
	if record.OutputPath == "" {
		return nil
	}
	return &record
}

func (e *Engine) writeSidecar(path string, record *sidecarRecord) {
	if path == "" || record == nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		if e.core.Logger != nil {
			e.core.Logger.Warn("cannot create sidecar directory", "path", path, "error", err)
		}
		return
	}
	data, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		return
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		if e.core.Logger != nil {
			e.core.Logger.Warn("cannot write download sidecar", "path", path, "error", err)
		}
	}
}
