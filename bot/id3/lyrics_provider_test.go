package id3

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/liuran001/MusicBot-Go/bot/platform"
)

type stubLyricsSource struct {
	lyrics *platform.Lyrics
	err    error
	calls  int
}

func (s *stubLyricsSource) Name() string { return "stub" }

func (s *stubLyricsSource) GetLyrics(_ context.Context, _ string) (*platform.Lyrics, error) {
	s.calls++
	return s.lyrics, s.err
}

func TestLyricsTagProviderRebuildsTimedLRC(t *testing.T) {
	src := &stubLyricsSource{lyrics: &platform.Lyrics{
		// Plain is documented as timestamp-free; the timed track must win.
		Plain: "hello\nworld\ncarry",
		Timestamped: []platform.LyricLine{
			{Time: 5120 * time.Millisecond, Text: " hello "},
			{Time: 60 * time.Second, Text: "world"},
			// 59.999s must carry into the next minute, not print "00:60.00".
			{Time: 59999 * time.Millisecond, Text: "carry"},
			// Blank lines are dropped instead of becoming empty timestamps.
			{Time: 70 * time.Second, Text: "   "},
		},
	}}

	got, err := NewLyricsTagProvider(src).GetTagData(context.Background(), &platform.Track{ID: "42"}, nil)
	if err != nil {
		t.Fatalf("GetTagData: %v", err)
	}
	if got == nil {
		t.Fatal("expected tag data")
	}
	const want = "[00:05.12]hello\n[01:00.00]world\n[01:00.00]carry"
	if got.Lyrics != want {
		t.Fatalf("lyrics = %q, want %q", got.Lyrics, want)
	}
	if src.calls != 1 {
		t.Fatalf("GetLyrics calls = %d, want 1", src.calls)
	}
}

func TestLyricsTagProviderFallsBackToPlain(t *testing.T) {
	src := &stubLyricsSource{lyrics: &platform.Lyrics{Plain: "  no timing here \n"}}

	got, err := NewLyricsTagProvider(src).GetTagData(context.Background(), &platform.Track{ID: "7"}, nil)
	if err != nil {
		t.Fatalf("GetTagData: %v", err)
	}
	if got == nil || got.Lyrics != "no timing here" {
		t.Fatalf("tag data = %#v", got)
	}
}

func TestLyricsTagProviderKeepsTimestampedPlain(t *testing.T) {
	// qqmusic/kugou/musiclib put the raw LRC document in Plain. Rebuilding from
	// Timestamped would drop the header lines and the platform's own wording.
	src := &stubLyricsSource{lyrics: &platform.Lyrics{
		Plain: "[ti:Song]\n[offset:100]\n[00:01.5]hello",
		Timestamped: []platform.LyricLine{
			{Time: time.Second, Text: "hello"},
		},
	}}

	got, err := NewLyricsTagProvider(src).GetTagData(context.Background(), &platform.Track{ID: "9"}, nil)
	if err != nil {
		t.Fatalf("GetTagData: %v", err)
	}
	const want = "[ti:Song]\n[offset:100]\n[00:01.50]hello"
	if got == nil || got.Lyrics != want {
		t.Fatalf("tag data = %#v, want lyrics %q", got, want)
	}
}

func TestLyricsTagProviderIsBestEffort(t *testing.T) {
	cases := []struct {
		name string
		src  *stubLyricsSource
		want int
	}{
		{"missing lyric", &stubLyricsSource{lyrics: &platform.Lyrics{}}, 1},
		{"nil lyric", &stubLyricsSource{}, 1},
		{"upstream error", &stubLyricsSource{err: errors.New("no session")}, 1},
		{"nil track", &stubLyricsSource{lyrics: &platform.Lyrics{Plain: "x"}}, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var track *platform.Track = &platform.Track{ID: "1"}
			if tc.name == "nil track" {
				track = nil
			}
			got, err := NewLyricsTagProvider(tc.src).GetTagData(context.Background(), track, nil)
			if err != nil {
				t.Fatalf("GetTagData must not fail a download: %v", err)
			}
			if got != nil {
				t.Fatalf("tag data = %#v, want nil (nothing to merge)", got)
			}
			if tc.src.calls != tc.want {
				t.Fatalf("GetLyrics calls = %d, want %d", tc.src.calls, tc.want)
			}
		})
	}
}

func TestLyricsTagProviderSkipsEmptyTrackID(t *testing.T) {
	src := &stubLyricsSource{lyrics: &platform.Lyrics{Plain: "x"}}

	got, err := NewLyricsTagProvider(src).GetTagData(context.Background(), &platform.Track{ID: "  "}, nil)
	if err != nil {
		t.Fatalf("GetTagData: %v", err)
	}
	if got != nil || src.calls != 0 {
		t.Fatalf("got = %#v, calls = %d; want nil, 0", got, src.calls)
	}
}

func TestLyricsTagProviderHandlesNilSource(t *testing.T) {
	var provider *LyricsTagProvider
	got, err := provider.GetTagData(context.Background(), &platform.Track{ID: "1"}, nil)
	if err != nil || got != nil {
		t.Fatalf("got = %#v, err = %v", got, err)
	}
	got, err = NewLyricsTagProvider(nil).GetTagData(context.Background(), &platform.Track{ID: "1"}, nil)
	if err != nil || got != nil {
		t.Fatalf("got = %#v, err = %v", got, err)
	}
}
