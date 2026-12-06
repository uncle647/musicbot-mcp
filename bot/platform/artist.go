package platform

import "context"

// ArtistDetailsProvider is an optional interface for platforms that can return
// an artist profile together with the number of published works.
//
// GetArtist alone returns metadata only. The work count is what lets a caller
// tell a one-off feature credit from a catalogue artist, so platforms that know
// it implement this in addition to the core Platform interface.
//
// The interface used to live in the Telegram handler layer; it is declared here
// so non-chat front ends can consume it.
type ArtistDetailsProvider interface {
	// GetArtistDetails returns the artist and its published work count. A count
	// of 0 means "unknown", not "no works".
	GetArtistDetails(ctx context.Context, artistID string) (*Artist, int, error)
}
