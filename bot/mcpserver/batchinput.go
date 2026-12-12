package mcpserver

// Multi-input support for the get_* tools.
//
// A caller with a hundred tracks should not need a hundred tool calls: the
// tools that only read platform metadata accept several inputs in one call,
// separated by newlines, semicolons or commas. The cap is what keeps the call
// inside a client's timeout — metadata lookups are cheap, lyric fetches are
// not, so they get different limits.

import (
	"errors"
	"fmt"
	"strings"
)

const (
	// trackBatchLimit bounds get_track: one catalogue call per item.
	trackBatchLimit = 50
	// downloadInfoBatchLimit bounds get_download_info. It is lower than
	// get_track because a failing item walks the whole quality ladder (up to
	// four platform calls) before it reports "no URL", so the worst case is
	// several times more expensive per item.
	downloadInfoBatchLimit = 32
	// lyricsBatchLimit is lower because every lyric costs a platform request
	// plus a render and a file write.
	lyricsBatchLimit = 32
)

// splitBatchInput splits a multi-item input on newlines, semicolons and commas
// (full-width forms included), trims each entry, drops blanks and duplicates,
// and enforces the per-call cap.
func splitBatchInput(raw string, limit int) ([]string, error) {
	normalized := strings.NewReplacer(
		"；", ";",
		"，", ",",
		"\r\n", "\n",
		"\r", "\n",
	).Replace(raw)

	fields := strings.FieldsFunc(normalized, func(r rune) bool {
		return r == '\n' || r == ';' || r == ','
	})

	items := make([]string, 0, len(fields))
	seen := make(map[string]struct{}, len(fields))
	for _, field := range fields {
		item := strings.TrimSpace(field)
		if item == "" {
			continue
		}
		if _, duplicate := seen[item]; duplicate {
			continue
		}
		seen[item] = struct{}{}
		items = append(items, item)
	}

	if len(items) == 0 {
		return nil, errors.New("input is empty: pass at least one track URL, share link, track ID or search phrase")
	}
	if len(items) > limit {
		return nil, fmt.Errorf("input lists %d items; the per-call maximum is %d — split it into several calls", len(items), limit)
	}
	return items, nil
}
