package mcpserver

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/liuran001/MusicBot-Go/bot/platform"
)

// httpClient lazily builds the single outbound client used for share-link
// resolution and cover-art fetches. It is separate from the download service,
// which carries its own stricter timeout/retry policy.
func (e *Engine) shortLinkClient() *http.Client {
	e.httpOnce.Do(func() {
		transport := &http.Transport{
			DialContext: (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
			// Mobile share endpoints occasionally answer only to a phone UA.
			MaxIdleConns:        20,
			MaxIdleConnsPerHost: 4,
			IdleConnTimeout:     60 * time.Second,
		}
		if proxy := strings.TrimSpace(e.core.Config.GetString("DownloadProxy")); proxy != "" {
			if parsed, err := url.Parse(proxy); err == nil {
				transport.Proxy = http.ProxyURL(parsed)
			}
		}
		e.httpClient = &http.Client{
			Transport: transport,
			Timeout:   15 * time.Second,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				if len(via) >= 8 {
					return http.ErrUseLastResponse
				}
				return nil
			},
		}
	})
	return e.httpClient
}

var urlInTextPattern = regexp.MustCompile(`https?://[^\s<>"'` + "`" + `）】]+`)

// shortLinkHostIndex maps every declared short-link host to its platform.
func (e *Engine) shortLinkHostIndex() map[string]string {
	index := make(map[string]string)
	manager := e.core.PlatformManager
	for _, name := range manager.List() {
		plat := manager.Get(name)
		if plat == nil {
			continue
		}
		provider, ok := plat.(platform.ShortLinkProvider)
		if !ok {
			continue
		}
		for _, host := range provider.ShortLinkHosts() {
			if host = strings.TrimSpace(strings.ToLower(host)); host != "" {
				index[host] = name
			}
		}
	}
	return index
}

// maybeResolveShortLink follows a declared short link to its canonical URL.
//
// The input may be a bare link or a whole share blob ("3.21 复制打开抖音…").
// Anything that is not a known short-link host is returned untouched, so the
// common path never pays for a network round trip.
func (e *Engine) maybeResolveShortLink(ctx context.Context, input string) string {
	rawURL := extractURL(input)
	if rawURL == "" {
		return input
	}
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return input
	}
	platformName, ok := e.shortLinkHostIndex()[strings.ToLower(parsed.Hostname())]
	if !ok {
		return input
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return input
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (iPhone; CPU iPhone OS 17_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.0 Mobile/15E148 Safari/604.1")

	resp, err := e.shortLinkClient().Do(req)
	if err != nil {
		if e.core.Logger != nil {
			e.core.Logger.Warn("short link resolution failed", "url", rawURL, "error", err)
		}
		return input
	}
	defer func() { _ = resp.Body.Close() }()
	// The redirect target is all we need; drain a little so the connection can
	// be reused without pulling an entire page.
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))

	final := ""
	if resp.Request != nil && resp.Request.URL != nil {
		final = resp.Request.URL.String()
	}
	if final == "" || final == rawURL {
		return input
	}
	if e.core.Logger != nil {
		e.core.Logger.Info("resolved short link", "platform", platformName, "from", rawURL, "to", final)
	}
	return final
}

// extractURL returns the first http(s) URL inside text, or "".
func extractURL(text string) string {
	loc := urlInTextPattern.FindStringIndex(text)
	if loc == nil {
		return ""
	}
	raw := text[loc[0]:loc[1]]
	// Share text often appends Chinese punctuation or a sentence right after the
	// link; trim anything that cannot be part of a URL path.
	raw = strings.TrimRight(raw, "。，、；：！？.,;:!?)）】]}>\"'")
	return raw
}

// gateFor returns the size-1 semaphore for a platform, creating it on first use.
func (e *Engine) gateFor(platformName string) chan struct{} {
	e.gatesMu.Lock()
	defer e.gatesMu.Unlock()
	if e.gates == nil {
		e.gates = make(map[string]chan struct{})
	}
	gate, ok := e.gates[platformName]
	if !ok {
		gate = make(chan struct{}, 1)
		e.gates[platformName] = gate
	}
	return gate
}

// acquireSerialGate blocks until this platform's download slot is free, when the
// platform declares that (trackID, quality) uses a shared serialized resource.
// It reports whether a gate was taken so the caller can release it.
func (e *Engine) acquireSerialGate(ctx context.Context, plat platform.Platform, platformName, trackID string, quality platform.Quality) (func(), error) {
	gateProvider, ok := plat.(platform.SerialDownloadGate)
	if !ok || !gateProvider.NeedsSerialDownload(trackID, quality) {
		return nil, nil
	}
	gate := e.gateFor(platformName)
	select {
	case gate <- struct{}{}:
		return func() { <-gate }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
