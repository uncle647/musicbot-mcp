package mcpserver

// Batch jobs: the answer to "there are two hundred tracks and every one of them
// used to be its own tool call".
//
// The server does the loop. A batch call expands a playlist (or takes an
// explicit list), runs the items itself with bounded concurrency, and puts the
// payload where it belongs — lyric files on disk, audio files on disk, one JSON
// line per finished item in a manifest. Nothing large travels back through the
// tool result, so the caller's context stays small and a hundred lyrics do not
// cost a hundred round trips.
//
// A batch that outlives the client's timeout is not lost either: the call
// returns a job id as soon as wait_seconds expires, the work keeps running in
// the server, and batch_status follows it. Per-item records are flushed as they
// complete, so the job can be inspected (and its failures re-run) even while it
// is still working.

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/liuran001/MusicBot-Go/bot/platform"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	// batchMaxItems caps a single job. The limit exists so a mistyped playlist
	// cannot pin a server for an hour; split larger work into more calls.
	batchMaxItems = 500
	// batchMaxConcurrency keeps a batch from hammering the catalogues, which
	// rate-limit aggressively (netease starts returning empty results after a
	// few dozen rapid requests).
	batchMaxConcurrency = 8
	batchMaxWaitSeconds = 300

	batchDefaultWaitSeconds  = 20
	batchDefaultConcurrency  = 2
	batchDefaultReportItems  = 5
	batchDefaultReportErrors = 5
	batchMaxRetries          = 3
)

type batchKind string

const (
	batchKindLyrics   batchKind = "lyrics"
	batchKindDownload batchKind = "download"
)

const (
	batchStateRunning  = "running"
	batchStateDone     = "done"
	batchStateCanceled = "canceled"

	batchItemOK       = "ok"
	batchItemSkipped  = "skipped"
	batchItemFailed   = "failed"
	batchItemCanceled = "canceled"
)

// ---------------------------------------------------------------------------
// Tool-facing shapes
// ---------------------------------------------------------------------------

// BatchLyricsInput is the batch_lyrics request.
type BatchLyricsInput struct {
	Inputs []string `json:"inputs,omitempty" jsonschema:"explicit track list; each entry is a platform URL, share link, bare track ID or search phrase. Mutually exclusive with source."`
	Source string   `json:"source,omitempty" jsonschema:"one album/playlist URL or ID, expanded server-side into its tracks. Mutually exclusive with inputs."`
	// Keep this list in sync with lyricpkg.SupportedFormats.
	Format             string `json:"format,omitempty" jsonschema:"lrc | yrc | qrc | lys | krc | elrc | spl | ass | lqe | ttml | amjson | srt | txt | trans | roma | raw; empty uses the server default"`
	IncludeTranslation *bool  `json:"include_translation,omitempty" jsonschema:"merge the translated side-track; omit to use the format's own default"`
	IncludeRoma        bool   `json:"include_roma,omitempty" jsonschema:"merge the romanization side-track into the output"`
	RomaFirst          bool   `json:"roma_first,omitempty" jsonschema:"emit roma before translation when both are present"`
	Filename           string `json:"filename,omitempty" jsonschema:"file name template; default \"{artist} - {title}\". Placeholders: {artist} {title} {album} {track} {disc} {year} {platform} {id} {index}"`
	OutputDir          string `json:"output_dir" jsonschema:"required; absolute directory to write <filename>.<ext> into"`
	Platform           string `json:"platform,omitempty" jsonschema:"platform name or alias to pin every item to; empty resolves each input normally"`
	SkipExisting       *bool  `json:"skip_existing,omitempty" jsonschema:"skip items whose target file already exists (default true)"`
	Limit              int    `json:"limit,omitempty" jsonschema:"maximum items to process (default and max 500; source expansions are capped)"`
	Concurrency        int    `json:"concurrency,omitempty" jsonschema:"parallel workers, 1-8 (default 2)"`
	Retries            int    `json:"retries,omitempty" jsonschema:"retry one failed item up to this many extra times (default 0, max 3)"`
	WaitSeconds        *int   `json:"wait_seconds,omitempty" jsonschema:"how long to block before returning a running job (default 20, max 300; 0 returns immediately)"`
}

// BatchDownloadInput is the batch_download request.
type BatchDownloadInput struct {
	Inputs       []string `json:"inputs,omitempty" jsonschema:"explicit track list; each entry is a platform URL, share link, bare track ID or search phrase. Mutually exclusive with source."`
	Source       string   `json:"source,omitempty" jsonschema:"one album/playlist URL or ID, expanded server-side into its tracks. Mutually exclusive with inputs."`
	OutputDir    string   `json:"output_dir" jsonschema:"required; absolute directory to write into"`
	Platform     string   `json:"platform,omitempty" jsonschema:"platform name or alias to pin every item to; empty resolves each input normally"`
	Quality      string   `json:"quality,omitempty" jsonschema:"standard | high | lossless | hires | atmos; empty uses the server default and falls back automatically"`
	EmbedTags    *bool    `json:"embed_tags,omitempty" jsonschema:"write ID3/Vorbis tags and cover art (default true)"`
	SkipExisting *bool    `json:"skip_existing,omitempty" jsonschema:"reuse a file already produced by an earlier call instead of downloading it again (default true)"`
	Limit        int      `json:"limit,omitempty" jsonschema:"maximum items to process (default and max 500; source expansions are capped)"`
	Concurrency  int      `json:"concurrency,omitempty" jsonschema:"parallel workers, 1-8 (default 2)"`
	Retries      int      `json:"retries,omitempty" jsonschema:"retry one failed item up to this many extra times (default 0, max 3)"`
	WaitSeconds  *int     `json:"wait_seconds,omitempty" jsonschema:"how long to block before returning a running job (default 20, max 300; 0 returns immediately)"`
}

// BatchStatusInput is the batch_status request.
type BatchStatusInput struct {
	JobID       string `json:"job_id" jsonschema:"required; the id batch_lyrics / batch_download returned"`
	WaitSeconds int    `json:"wait_seconds,omitempty" jsonschema:"wait up to this many seconds for completion before answering (default 0, max 300)"`
	Cancel      bool   `json:"cancel,omitempty" jsonschema:"stop the job; finished items stay on disk"`
	Items       int    `json:"items,omitempty" jsonschema:"how many recent per-item records to include (default 5, max 50)"`
}

// BatchItemView is one finished (or failed) item in a batch.
type BatchItemView struct {
	Index      int      `json:"index"`
	Input      string   `json:"input,omitempty"`
	Status     string   `json:"status"`
	Path       string   `json:"path,omitempty"`
	Platform   string   `json:"platform,omitempty"`
	TrackID    string   `json:"track_id,omitempty"`
	Title      string   `json:"title,omitempty"`
	Artists    []string `json:"artists,omitempty"`
	Album      string   `json:"album,omitempty"`
	Format     string   `json:"format,omitempty"`
	Extension  string   `json:"extension,omitempty"`
	ResolvedBy string   `json:"resolved_by,omitempty"`
	Bytes      int64    `json:"bytes,omitempty"`
	Lines      int      `json:"lines,omitempty"`
	Cached     bool     `json:"from_cache,omitempty"`
	Warnings   []string `json:"warnings,omitempty"`
	Error      string   `json:"error,omitempty"`
	StartedAt  string   `json:"started_at,omitempty"`
	FinishedAt string   `json:"finished_at,omitempty"`
	DurationMS int64    `json:"duration_ms,omitempty"`
}

// BatchJobView is what every batch tool returns: the job handle plus a bounded
// window onto its progress.
type BatchJobView struct {
	JobID          string          `json:"job_id"`
	Kind           string          `json:"kind"`
	Status         string          `json:"status"`
	Total          int             `json:"total"`
	Finished       int             `json:"finished"`
	Succeeded      int             `json:"succeeded"`
	Skipped        int             `json:"skipped"`
	Failed         int             `json:"failed"`
	Canceled       int             `json:"canceled,omitempty"`
	Progress       string          `json:"progress,omitempty"`
	StartedAt      string          `json:"started_at,omitempty"`
	FinishedAt     string          `json:"finished_at,omitempty"`
	ElapsedSeconds float64         `json:"elapsed_seconds,omitempty"`
	OutputDir      string          `json:"output_dir,omitempty"`
	Manifest       string          `json:"manifest,omitempty"`
	JobDir         string          `json:"job_dir,omitempty"`
	Items          []BatchItemView `json:"items,omitempty"`
	Errors         []BatchItemView `json:"errors,omitempty"`
	Note           string          `json:"note,omitempty"`
}

// ---------------------------------------------------------------------------
// Internal job model
// ---------------------------------------------------------------------------

type batchOptions struct {
	kind       batchKind
	platform   string
	outputDir  string
	format     string
	qualityRaw string
	quality    platform.Quality
	embedTags  bool
	// template is the lyric file name template; empty means "{artist} - {title}".
	template           string
	includeTranslation *bool
	includeRoma        bool
	romaFirst          bool
	skipExisting       bool
	limit              int
	concurrency        int
	retries            int
	waitSeconds        int
}

// batchWorkItem is one unit of work: either a raw input to resolve, or an
// already-resolved track when the list came from a playlist (which avoids one
// extra GetTrack round trip per track).
type batchWorkItem struct {
	input    string
	resolved *Resolved
}

type batchWork struct {
	index int
	item  batchWorkItem
}

// batchStatusRecord is the persisted job header. Items live in items.jsonl
// beside it, so rewriting this file on every completed item stays cheap.
type batchStatusRecord struct {
	ID         string `json:"id"`
	Kind       string `json:"kind"`
	State      string `json:"state"`
	Total      int    `json:"total"`
	Finished   int    `json:"finished"`
	Succeeded  int    `json:"succeeded"`
	Skipped    int    `json:"skipped"`
	Failed     int    `json:"failed"`
	Canceled   int    `json:"canceled,omitempty"`
	OutputDir  string `json:"output_dir,omitempty"`
	Manifest   string `json:"manifest,omitempty"`
	JobDir     string `json:"job_dir,omitempty"`
	Note       string `json:"note,omitempty"`
	StartedAt  string `json:"started_at,omitempty"`
	FinishedAt string `json:"finished_at,omitempty"`
}

type batchJob struct {
	id        string
	kind      batchKind
	dir       string
	manifest  string
	outputDir string
	total     int

	mu         sync.Mutex
	state      string
	finished   int
	succeeded  int
	skipped    int
	failed     int
	canceled   int
	startedAt  time.Time
	finishedAt time.Time
	note       string
	items      []BatchItemView
	reserver   *fileReserver
	itemsFile  *os.File
	done       chan struct{}
	cancel     context.CancelFunc
}

type batchRegistry struct {
	mu   sync.Mutex
	jobs map[string]*batchJob
}

func newBatchRegistry() *batchRegistry {
	return &batchRegistry{jobs: make(map[string]*batchJob)}
}

func (r *batchRegistry) add(job *batchJob) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.jobs[job.id] = job
}

func (r *batchRegistry) get(id string) *batchJob {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.jobs[id]
}

func (r *batchRegistry) cancel(job *batchJob) {
	if job == nil || job.cancel == nil {
		return
	}
	job.cancel()
}

// batchJobs lazily creates the per-engine registry, so an Engine built as a
// struct literal in tests works without extra wiring.
func (e *Engine) batchJobs() *batchRegistry {
	e.batchOnce.Do(func() {
		e.batches = newBatchRegistry()
	})
	return e.batches
}

// ---------------------------------------------------------------------------
// Tool handlers
// ---------------------------------------------------------------------------

func (e *Engine) handleBatchLyrics(ctx context.Context, _ *mcp.CallToolRequest, in BatchLyricsInput) (*mcp.CallToolResult, any, error) {
	skipExisting := true
	if in.SkipExisting != nil {
		skipExisting = *in.SkipExisting
	}
	waitSeconds := batchDefaultWaitSeconds
	if in.WaitSeconds != nil {
		waitSeconds = *in.WaitSeconds
	}

	opts := batchOptions{
		kind:               batchKindLyrics,
		platform:           strings.TrimSpace(in.Platform),
		outputDir:          strings.TrimSpace(in.OutputDir),
		format:             strings.TrimSpace(in.Format),
		template:           strings.TrimSpace(in.Filename),
		includeTranslation: in.IncludeTranslation,
		includeRoma:        in.IncludeRoma,
		romaFirst:          in.RomaFirst,
		skipExisting:       skipExisting,
		limit:              in.Limit,
		concurrency:        in.Concurrency,
		retries:            in.Retries,
		waitSeconds:        waitSeconds,
	}
	if err := e.finalizeBatchOptions(&opts); err != nil {
		return nil, nil, err
	}

	works, note, err := e.prepareBatch(ctx, opts, in.Inputs, in.Source)
	if err != nil {
		return nil, nil, err
	}

	job, err := e.startBatch(opts.kind, works, opts, in)
	if err != nil {
		return nil, nil, err
	}
	job.setNote(note)
	e.waitForBatch(ctx, job, opts.waitSeconds)
	return jsonResult(job.view(batchDefaultReportItems, batchDefaultReportErrors))
}

func (e *Engine) handleBatchDownload(ctx context.Context, _ *mcp.CallToolRequest, in BatchDownloadInput) (*mcp.CallToolResult, any, error) {
	skipExisting := true
	if in.SkipExisting != nil {
		skipExisting = *in.SkipExisting
	}
	embedTags := true
	if in.EmbedTags != nil {
		embedTags = *in.EmbedTags
	}
	waitSeconds := batchDefaultWaitSeconds
	if in.WaitSeconds != nil {
		waitSeconds = *in.WaitSeconds
	}

	opts := batchOptions{
		kind:         batchKindDownload,
		platform:     strings.TrimSpace(in.Platform),
		outputDir:    strings.TrimSpace(in.OutputDir),
		qualityRaw:   strings.TrimSpace(in.Quality),
		embedTags:    embedTags,
		skipExisting: skipExisting,
		limit:        in.Limit,
		concurrency:  in.Concurrency,
		retries:      in.Retries,
		waitSeconds:  waitSeconds,
	}
	if err := e.finalizeBatchOptions(&opts); err != nil {
		return nil, nil, err
	}

	works, note, err := e.prepareBatch(ctx, opts, in.Inputs, in.Source)
	if err != nil {
		return nil, nil, err
	}

	job, err := e.startBatch(opts.kind, works, opts, in)
	if err != nil {
		return nil, nil, err
	}
	job.setNote(note)
	e.waitForBatch(ctx, job, opts.waitSeconds)
	return jsonResult(job.view(batchDefaultReportItems, batchDefaultReportErrors))
}

func (e *Engine) handleBatchStatus(ctx context.Context, _ *mcp.CallToolRequest, in BatchStatusInput) (*mcp.CallToolResult, any, error) {
	id := strings.TrimSpace(in.JobID)
	if id == "" {
		return nil, nil, errors.New("job_id is required: batch_lyrics and batch_download both return one")
	}
	if !batchJobIDPattern.MatchString(id) {
		return nil, nil, fmt.Errorf("invalid job_id %q", id)
	}

	itemLimit := in.Items
	if itemLimit <= 0 {
		itemLimit = batchDefaultReportItems
	}
	if itemLimit > 50 {
		itemLimit = 50
	}

	job := e.batchJobs().get(id)
	if job == nil {
		root, err := e.batchRootDir()
		if err != nil {
			return nil, nil, err
		}
		view, err := readBatchJobView(root, id, itemLimit, batchDefaultReportErrors)
		if err != nil {
			return nil, nil, err
		}
		if in.Cancel {
			view.Note = joinBatchNotes(view.Note, "cancel was ignored: the job is not running in this process")
		}
		return jsonResult(view)
	}

	if in.Cancel {
		e.batchJobs().cancel(job)
	}
	wait := in.WaitSeconds
	if wait < 0 {
		wait = 0
	}
	if wait > batchMaxWaitSeconds {
		wait = batchMaxWaitSeconds
	}
	e.waitForBatch(ctx, job, wait)
	return jsonResult(job.view(itemLimit, batchDefaultReportErrors))
}

// ---------------------------------------------------------------------------
// Request preparation
// ---------------------------------------------------------------------------

func (e *Engine) finalizeBatchOptions(opts *batchOptions) error {
	if opts.concurrency <= 0 {
		opts.concurrency = batchDefaultConcurrency
	}
	if opts.concurrency > batchMaxConcurrency {
		opts.concurrency = batchMaxConcurrency
	}
	if opts.retries < 0 {
		opts.retries = 0
	}
	if opts.retries > batchMaxRetries {
		opts.retries = batchMaxRetries
	}
	if opts.limit <= 0 {
		opts.limit = batchMaxItems
	}
	if opts.limit > batchMaxItems {
		opts.limit = batchMaxItems
	}
	if opts.waitSeconds < 0 {
		opts.waitSeconds = 0
	}
	if opts.waitSeconds > batchMaxWaitSeconds {
		opts.waitSeconds = batchMaxWaitSeconds
	}

	if opts.kind == batchKindDownload {
		quality, err := ParseQualityInput(opts.qualityRaw, e.settings().DefaultQuality)
		if err != nil {
			return fmt.Errorf("invalid quality %q: %w", opts.qualityRaw, err)
		}
		opts.quality = quality
	}

	dir := strings.TrimSpace(opts.outputDir)
	if dir == "" {
		return errors.New("output_dir is required: pass the absolute directory to write into")
	}
	if !filepath.IsAbs(dir) {
		return fmt.Errorf("output_dir must be an absolute path, got %q", dir)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create output directory: %w", err)
	}
	// Fail here rather than per item: the common cause is a sandboxed server
	// process (low integrity) that may write its own tree but not the user's
	// music folder, and "access is denied" on the first item is a worse
	// diagnostic than one at the start.
	if err := probeWritableDir(dir); err != nil {
		return err
	}
	opts.outputDir = dir
	return nil
}

// prepareBatch turns the request into the flat list the runner consumes.
func (e *Engine) prepareBatch(ctx context.Context, opts batchOptions, inputs []string, source string) ([]batchWorkItem, string, error) {
	source = strings.TrimSpace(source)
	cleaned := make([]string, 0, len(inputs))
	seen := make(map[string]struct{}, len(inputs))
	for _, raw := range inputs {
		entry := strings.TrimSpace(raw)
		if entry == "" {
			continue
		}
		if _, dup := seen[entry]; dup {
			continue
		}
		seen[entry] = struct{}{}
		cleaned = append(cleaned, entry)
	}

	if source != "" && len(cleaned) > 0 {
		return nil, "", errors.New("pass either inputs or source, not both")
	}
	if source == "" && len(cleaned) == 0 {
		return nil, "", errors.New("nothing to do: pass inputs (one or more tracks) or source (an album/playlist URL)")
	}

	if source != "" {
		return e.expandBatchSource(ctx, source, opts)
	}

	if len(cleaned) > batchMaxItems {
		return nil, "", fmt.Errorf("inputs has %d entries, the per-call maximum is %d; split the list", len(cleaned), batchMaxItems)
	}
	works := make([]batchWorkItem, 0, len(cleaned))
	for _, entry := range cleaned {
		works = append(works, batchWorkItem{input: entry})
	}
	return works, "", nil
}

func (e *Engine) expandBatchSource(ctx context.Context, source string, opts batchOptions) ([]batchWorkItem, string, error) {
	name, plat, playlistID := e.matchPlaylist(source, opts.platform)
	if plat == nil || strings.TrimSpace(playlistID) == "" {
		return nil, "", fmt.Errorf("could not match %q to an album/playlist on any available platform; pass inputs instead", source)
	}
	playlist, err := plat.GetPlaylist(ctx, playlistID)
	if err != nil {
		return nil, "", fmt.Errorf("read playlist %q on %s: %w", playlistID, name, err)
	}
	if playlist == nil {
		return nil, "", fmt.Errorf("%s returned no playlist for %q", name, playlistID)
	}

	limit := opts.limit
	note := ""
	if len(playlist.Tracks) > limit {
		note = fmt.Sprintf("playlist %q has %d tracks; limited to the first %d", playlist.Title, len(playlist.Tracks), limit)
	}

	works := make([]batchWorkItem, 0, min(len(playlist.Tracks), limit))
	for i := range playlist.Tracks {
		if len(works) >= limit {
			break
		}
		track := playlist.Tracks[i]
		if strings.TrimSpace(track.ID) == "" {
			continue
		}
		normalizeTrack(&track, name, track.ID)
		works = append(works, batchWorkItem{
			input: track.ID,
			resolved: &Resolved{
				PlatformName: name,
				Platform:     plat,
				TrackID:      track.ID,
				Track:        &track,
				ResolvedBy:   "playlist",
			},
		})
	}
	if len(works) == 0 {
		return nil, "", fmt.Errorf("playlist %q has no usable tracks", playlist.Title)
	}
	return works, note, nil
}

// ---------------------------------------------------------------------------
// Job lifecycle
// ---------------------------------------------------------------------------

var batchJobIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{4,80}$`)

func newBatchID(kind batchKind) string {
	prefix := "batch"
	switch kind {
	case batchKindLyrics:
		prefix = "lyr"
	case batchKindDownload:
		prefix = "dl"
	}
	var buf [3]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return prefix + "-" + time.Now().UTC().Format("20060102-150405.000000")
	}
	return fmt.Sprintf("%s-%s-%s", prefix, time.Now().UTC().Format("20060102-150405"), hex.EncodeToString(buf[:]))
}

// batchRootDir is where job records live. It follows CacheDir because that is
// the one directory the operator already points at server-side state.
func (e *Engine) batchRootDir() (string, error) {
	base := strings.TrimSpace(e.settings().CacheDir)
	if base == "" {
		base = "./cache"
	}
	abs, err := filepath.Abs(filepath.Join(base, "jobs"))
	if err != nil {
		return "", fmt.Errorf("resolve batch job directory: %w", err)
	}
	if err := os.MkdirAll(abs, 0o755); err != nil {
		return "", fmt.Errorf("create batch job directory: %w", err)
	}
	return abs, nil
}

func (e *Engine) startBatch(kind batchKind, works []batchWorkItem, opts batchOptions, request any) (*batchJob, error) {
	root, err := e.batchRootDir()
	if err != nil {
		return nil, err
	}
	id := newBatchID(kind)
	dir := filepath.Join(root, id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("create batch job: %w", err)
	}

	job := &batchJob{
		id:        id,
		kind:      kind,
		dir:       dir,
		manifest:  filepath.Join(dir, "items.jsonl"),
		outputDir: opts.outputDir,
		total:     len(works),
		state:     batchStateRunning,
		startedAt: time.Now().UTC(),
		reserver:  newFileReserver(),
		done:      make(chan struct{}),
	}

	if request != nil {
		if data, err := json.MarshalIndent(request, "", "  "); err == nil {
			_ = os.WriteFile(filepath.Join(dir, "request.json"), data, 0o644)
		}
	}

	fh, err := os.OpenFile(job.manifest, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil, fmt.Errorf("create batch manifest: %w", err)
	}
	job.itemsFile = fh
	job.writeStatusLocked()

	// Publish the job only once it can be cancelled and reported: batch_status
	// may look it up the moment the start tool returns.
	ctx, cancel := context.WithCancel(context.Background())
	job.cancel = cancel
	e.batchJobs().add(job)

	go func() {
		defer close(job.done)
		defer fh.Close()
		e.runBatch(ctx, job, works, opts)
	}()
	return job, nil
}

func (e *Engine) runBatch(ctx context.Context, job *batchJob, works []batchWorkItem, opts batchOptions) {
	workers := opts.concurrency
	if workers < 1 {
		workers = 1
	}
	if workers > len(works) {
		workers = len(works)
	}

	queue := make(chan batchWork, len(works))
	for i, item := range works {
		queue <- batchWork{index: i, item: item}
	}
	close(queue)

	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for work := range queue {
				if ctx.Err() != nil {
					return
				}
				job.record(e.runBatchItem(ctx, job, work, opts))
			}
		}()
	}
	wg.Wait()
	job.finish(ctx.Err() != nil)
}

func (e *Engine) runBatchItem(ctx context.Context, job *batchJob, work batchWork, opts batchOptions) BatchItemView {
	started := time.Now().UTC()
	var (
		item BatchItemView
		err  error
	)
	for attempt := 0; attempt <= opts.retries; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				err = ctx.Err()
			case <-time.After(time.Duration(attempt) * 500 * time.Millisecond):
			}
			if ctx.Err() != nil {
				break
			}
		}
		item, err = e.runOneBatchItem(ctx, job, work, opts)
		if err == nil {
			break
		}
	}

	item.Index = work.index
	if item.Input == "" {
		item.Input = work.item.input
	}
	item.StartedAt = started.Format(time.RFC3339)
	item.FinishedAt = time.Now().UTC().Format(time.RFC3339)
	item.DurationMS = time.Since(started).Milliseconds()
	if err != nil {
		if ctx.Err() != nil && errors.Is(err, context.Canceled) {
			item.Status = batchItemCanceled
			item.Error = "canceled"
		} else {
			item.Status = batchItemFailed
			item.Error = err.Error()
		}
	}
	if item.Status == "" {
		item.Status = batchItemOK
	}
	return item
}

func (e *Engine) runOneBatchItem(ctx context.Context, job *batchJob, work batchWork, opts batchOptions) (BatchItemView, error) {
	if opts.kind == batchKindDownload {
		return e.runDownloadBatchItem(ctx, job, work, opts)
	}
	return e.runLyricsBatchItem(ctx, job, work, opts)
}

func (e *Engine) resolveBatchItem(ctx context.Context, work batchWork, opts batchOptions) (*Resolved, error) {
	if work.item.resolved != nil {
		return work.item.resolved, nil
	}
	return e.Resolve(ctx, work.item.input, opts.platform)
}

func (e *Engine) runLyricsBatchItem(ctx context.Context, job *batchJob, work batchWork, opts batchOptions) (BatchItemView, error) {
	resolved, err := e.resolveBatchItem(ctx, work, opts)
	if err != nil {
		return BatchItemView{}, err
	}

	saved := e.saveLyricsResolved(ctx, work.item.input, resolved, opts.outputDir, work.index, lyricsSaveOptions{
		Platform:           opts.platform,
		Format:             opts.format,
		FilenameTemplate:   opts.template,
		Overwrite:          !opts.skipExisting,
		IncludeTranslation: opts.includeTranslation,
		IncludeRoma:        opts.includeRoma,
		RomaFirst:          opts.romaFirst,
	}, job.reserver)

	item := BatchItemView{
		Input:      work.item.input,
		Platform:   saved.Platform,
		TrackID:    saved.TrackID,
		Title:      saved.Title,
		Artists:    saved.Artists,
		Album:      saved.Album,
		Format:     saved.Format,
		Extension:  saved.Extension,
		ResolvedBy: saved.ResolvedBy,
		Bytes:      saved.Bytes,
		Lines:      saved.LineCount,
		Path:       saved.Path,
	}
	switch saved.Status {
	case batchItemSkipped:
		item.Status = batchItemSkipped
		return item, nil
	case batchItemFailed:
		return item, errors.New(saved.Error)
	default:
		item.Status = batchItemOK
		return item, nil
	}
}

func (e *Engine) runDownloadBatchItem(ctx context.Context, job *batchJob, work batchWork, opts batchOptions) (BatchItemView, error) {
	resolved, err := e.resolveBatchItem(ctx, work, opts)
	if err != nil {
		return BatchItemView{}, err
	}
	if resolved.Platform == nil {
		return BatchItemView{}, fmt.Errorf("platform %q is not available", resolved.PlatformName)
	}
	if !resolved.Platform.SupportsDownload() {
		return BatchItemView{}, fmt.Errorf("platform %s cannot download tracks; use get_download_info instead", resolved.PlatformName)
	}
	if e.core == nil || e.core.DownloadService == nil {
		return BatchItemView{}, errors.New("download service is not available in this server")
	}

	result, err := e.downloadResolved(ctx, resolved, opts.outputDir, DownloadOptions{
		OutputDir: opts.outputDir,
		Quality:   opts.quality,
		Overwrite: !opts.skipExisting,
		EmbedTags: opts.embedTags,
	})
	if err != nil {
		return BatchItemView{}, err
	}
	return BatchItemView{
		Status:     batchItemOK,
		Path:       result.Path,
		Platform:   result.Platform,
		TrackID:    result.TrackID,
		Title:      result.Title,
		Artists:    result.Artists,
		Album:      result.Album,
		Format:     result.Format,
		ResolvedBy: result.ResolvedBy,
		Bytes:      result.SizeBytes,
		Cached:     result.CachedFile,
		Warnings:   result.Warnings,
	}, nil
}

func (j *batchJob) setNote(note string) {
	if strings.TrimSpace(note) == "" {
		return
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	j.note = joinBatchNotes(j.note, note)
	j.writeStatusLocked()
}

func (j *batchJob) record(item BatchItemView) {
	j.mu.Lock()
	defer j.mu.Unlock()

	j.items = append(j.items, item)
	switch item.Status {
	case batchItemOK:
		j.succeeded++
	case batchItemSkipped:
		j.skipped++
	case batchItemCanceled:
		j.canceled++
	case batchItemFailed:
		j.failed++
	}
	j.finished++

	if j.itemsFile != nil {
		if data, err := json.Marshal(item); err == nil {
			_, _ = j.itemsFile.Write(append(data, '\n'))
			_ = j.itemsFile.Sync()
		}
	}
	j.writeStatusLocked()
}

func (j *batchJob) finish(canceled bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if canceled {
		j.state = batchStateCanceled
	} else {
		j.state = batchStateDone
	}
	j.finishedAt = time.Now().UTC()
	j.writeStatusLocked()
}

func (j *batchJob) writeStatusLocked() {
	if j.dir == "" {
		return
	}
	record := batchStatusRecord{
		ID:        j.id,
		Kind:      string(j.kind),
		State:     j.state,
		Total:     j.total,
		Finished:  j.finished,
		Succeeded: j.succeeded,
		Skipped:   j.skipped,
		Failed:    j.failed,
		Canceled:  j.canceled,
		OutputDir: j.outputDir,
		Manifest:  j.manifest,
		JobDir:    j.dir,
		Note:      j.note,
	}
	if !j.startedAt.IsZero() {
		record.StartedAt = j.startedAt.Format(time.RFC3339)
	}
	if !j.finishedAt.IsZero() {
		record.FinishedAt = j.finishedAt.Format(time.RFC3339)
	}
	data, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		return
	}
	target := filepath.Join(j.dir, "status.json")
	if err := os.WriteFile(target+".tmp", data, 0o644); err != nil {
		return
	}
	_ = os.Rename(target+".tmp", target)
}

func (e *Engine) waitForBatch(ctx context.Context, job *batchJob, seconds int) {
	if seconds <= 0 || job == nil {
		return
	}
	timer := time.NewTimer(time.Duration(seconds) * time.Second)
	defer timer.Stop()
	select {
	case <-job.done:
	case <-timer.C:
	case <-ctx.Done():
	}
}

// ---------------------------------------------------------------------------
// Views
// ---------------------------------------------------------------------------

type batchJobMeta struct {
	ID         string
	Kind       string
	State      string
	Total      int
	Finished   int
	Succeeded  int
	Skipped    int
	Failed     int
	Canceled   int
	OutputDir  string
	Manifest   string
	JobDir     string
	Note       string
	StartedAt  time.Time
	FinishedAt time.Time
}

func (j *batchJob) view(itemLimit, errorLimit int) BatchJobView {
	j.mu.Lock()
	meta := batchJobMeta{
		ID:         j.id,
		Kind:       string(j.kind),
		State:      j.state,
		Total:      j.total,
		Finished:   j.finished,
		Succeeded:  j.succeeded,
		Skipped:    j.skipped,
		Failed:     j.failed,
		Canceled:   j.canceled,
		OutputDir:  j.outputDir,
		Manifest:   j.manifest,
		JobDir:     j.dir,
		Note:       j.note,
		StartedAt:  j.startedAt,
		FinishedAt: j.finishedAt,
	}
	items := make([]BatchItemView, len(j.items))
	copy(items, j.items)
	j.mu.Unlock()

	return buildBatchJobView(meta, items, itemLimit, errorLimit)
}

func buildBatchJobView(meta batchJobMeta, items []BatchItemView, itemLimit, errorLimit int) BatchJobView {
	view := BatchJobView{
		JobID:     meta.ID,
		Kind:      meta.Kind,
		Status:    meta.State,
		Total:     meta.Total,
		Finished:  meta.Finished,
		Succeeded: meta.Succeeded,
		Skipped:   meta.Skipped,
		Failed:    meta.Failed,
		Canceled:  meta.Canceled,
		OutputDir: meta.OutputDir,
		Manifest:  meta.Manifest,
		JobDir:    meta.JobDir,
		Progress:  fmt.Sprintf("%d/%d", meta.Finished, meta.Total),
	}
	if !meta.StartedAt.IsZero() {
		view.StartedAt = meta.StartedAt.Format(time.RFC3339)
		end := meta.FinishedAt
		if end.IsZero() {
			end = time.Now().UTC()
		}
		if end.After(meta.StartedAt) {
			view.ElapsedSeconds = math.Round(end.Sub(meta.StartedAt).Seconds()*10) / 10
		}
	}
	if !meta.FinishedAt.IsZero() {
		view.FinishedAt = meta.FinishedAt.Format(time.RFC3339)
	}

	sort.SliceStable(items, func(a, b int) bool { return items[a].Index < items[b].Index })
	view.Items = tailBatchItems(items, itemLimit)
	view.Errors = failedBatchItems(items, errorLimit)
	view.Note = joinBatchNotes(meta.Note, batchStatusNote(view))
	return view
}

func tailBatchItems(items []BatchItemView, limit int) []BatchItemView {
	if limit <= 0 || len(items) == 0 {
		return nil
	}
	start := len(items) - limit
	if start < 0 {
		start = 0
	}
	return items[start:]
}

func failedBatchItems(items []BatchItemView, limit int) []BatchItemView {
	if limit <= 0 {
		return nil
	}
	failed := make([]BatchItemView, 0, limit)
	for _, item := range items {
		if item.Status != batchItemFailed {
			continue
		}
		failed = append(failed, item)
		if len(failed) >= limit {
			break
		}
	}
	if len(failed) == 0 {
		return nil
	}
	return failed
}

func batchStatusNote(view BatchJobView) string {
	switch view.Status {
	case batchStateRunning:
		return fmt.Sprintf("the job is still running (%s); call batch_status with job_id %q to follow it", view.Progress, view.JobID)
	case batchStateDone:
		if view.Failed > 0 {
			return fmt.Sprintf("%d of %d items failed; the manifest keeps the exact inputs, so re-run just those", view.Failed, view.Total)
		}
		return "all items finished"
	case batchStateCanceled:
		return fmt.Sprintf("canceled after %d of %d items; finished files were kept", view.Finished, view.Total)
	}
	return ""
}

func joinBatchNotes(notes ...string) string {
	parts := make([]string, 0, len(notes))
	for _, note := range notes {
		if trimmed := strings.TrimSpace(note); trimmed != "" {
			parts = append(parts, trimmed)
		}
	}
	return strings.Join(parts, "; ")
}

func readBatchJobView(root, id string, itemLimit, errorLimit int) (BatchJobView, error) {
	dir := filepath.Join(root, id)
	data, err := os.ReadFile(filepath.Join(dir, "status.json"))
	if err != nil {
		return BatchJobView{}, fmt.Errorf("unknown batch job %q: no job record under %s", id, dir)
	}
	var record batchStatusRecord
	if err := json.Unmarshal(data, &record); err != nil {
		return BatchJobView{}, fmt.Errorf("read batch job %q: %w", id, err)
	}
	meta := batchJobMeta{
		ID:         record.ID,
		Kind:       record.Kind,
		State:      record.State,
		Total:      record.Total,
		Finished:   record.Finished,
		Succeeded:  record.Succeeded,
		Skipped:    record.Skipped,
		Failed:     record.Failed,
		Canceled:   record.Canceled,
		OutputDir:  record.OutputDir,
		Manifest:   record.Manifest,
		JobDir:     record.JobDir,
		Note:       record.Note,
		StartedAt:  parseBatchTime(record.StartedAt),
		FinishedAt: parseBatchTime(record.FinishedAt),
	}
	return buildBatchJobView(meta, readBatchManifest(filepath.Join(dir, "items.jsonl")), itemLimit, errorLimit), nil
}

func parseBatchTime(raw string) time.Time {
	if strings.TrimSpace(raw) == "" {
		return time.Time{}
	}
	parsed, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return time.Time{}
	}
	return parsed
}

// readBatchManifest replays the per-item log.
func readBatchManifest(path string) []BatchItemView {
	file, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer file.Close()

	var items []BatchItemView
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var item BatchItemView
		if err := json.Unmarshal([]byte(line), &item); err != nil {
			continue
		}
		items = append(items, item)
	}
	return items
}
