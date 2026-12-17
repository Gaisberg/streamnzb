package stremio

import (
	"streamnzb/pkg/core/config"
	"streamnzb/pkg/services/metadata/animelists"
	"streamnzb/pkg/services/metadata/kitsu"
	"streamnzb/pkg/services/metadata/tmdb"
)

// NewServerForTest is the addon with a metadata profile and two provider
// clients and nothing else, for the tests of the packages built on it (the
// Jellyfin layer's, which this package cannot import).
func NewServerForTest(profiles []config.MetadataProfileConfig, tmdbClient *tmdb.Client, kitsuClient *kitsu.Client) *Server {
	return &Server{config: &config.Config{MetadataProfiles: profiles}, tmdbClient: tmdbClient, kitsuClient: kitsuClient}
}

// SetAnimeListsForTest installs the anime lists a filmography reads.
func (s *Server) SetAnimeListsForTest(lists *animelists.Store) { s.animeLists = lists }

// ReloadTMDBForTest is a settings reload that keeps the configuration and
// installs client (nil for none), as a reload that changes only the TMDB
// source would.
func (s *Server) ReloadTMDBForTest(client *tmdb.Client) {
	s.Reload(&ServerOptions{Config: s.config, TMDBClient: client})
}
