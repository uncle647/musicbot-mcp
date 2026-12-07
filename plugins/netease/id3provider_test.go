package netease

import (
	"strings"
	"testing"
)

// The "163 key(...)" comment is a blob only the official NetEase client can
// read; every other player shows it as garbage. It must stay out of downloaded
// files unless [plugins.netease] write_163key opts back in.
func TestID3Provider163KeyCommentIsOptIn(t *testing.T) {
	off := NewID3Provider(nil, false)
	if got := off.commentFor(SongDetailData{}, SongURLData{}); got != "" {
		t.Fatalf("default comment = %q, want empty", got)
	}

	on := NewID3Provider(nil, true)
	got := on.commentFor(SongDetailData{}, SongURLData{})
	if !strings.HasPrefix(got, "163 key(Don't modify):") {
		t.Fatalf("enabled comment = %q, want the 163 key prefix", got)
	}
	if len(got) <= len("163 key(Don't modify):") {
		t.Fatalf("enabled comment = %q, want an encrypted payload", got)
	}

	var nilProvider *ID3Provider
	if got := nilProvider.commentFor(SongDetailData{}, SongURLData{}); got != "" {
		t.Fatalf("nil provider comment = %q, want empty", got)
	}
}
