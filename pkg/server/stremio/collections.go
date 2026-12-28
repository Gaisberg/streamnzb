package stremio

import (
	"net/http"
	"strings"

	"streamnzb/pkg/auth"
	"streamnzb/pkg/core/config"
)

// A collection groups several catalogs of a metadata profile under one tile.
// The Stremio protocol cannot express that, so each surface gets what it can
// show: Jellyfin clients a box set (pkg/server/jellyfin), Nuvio a folder it
// imports from handleNuvioCollections, and every manifest reader the grouped
// catalogs kept off the home screen.

// Collection is a profile's collection with its catalogs resolved.
type Collection struct {
	config.CatalogCollection
	// Defs are the collection's catalogs the profile enables, in the
	// collection's order. Never empty.
	Defs []CatalogDef
}

// noGenre is the genre option that means "no genre". A grouped catalog offers
// it first so a client that must send a genre can still ask for the whole
// list. It is the word other addons use, and Nuvio and AIOStreams know it.
const noGenre = "None"

// markGrouped sets InCollection on the catalogs a collection holds, and Grouped
// on those whose home row it replaces. One collection asking to keep the rows
// is enough to keep them.
func markGrouped(profile *config.MetadataProfileConfig, defs []CatalogDef) []CatalogDef {
	grouped := make(map[string]bool)
	kept := make(map[string]bool)
	for _, c := range usableCollections(profile) {
		for _, id := range c.Catalogs {
			if c.KeepRows {
				kept[id] = true
			} else {
				grouped[id] = true
			}
		}
	}
	for i := range defs {
		id := defs[i].ID
		defs[i].InCollection = grouped[id] || kept[id]
		defs[i].Grouped = grouped[id] && !kept[id]
	}
	return defs
}

// usableCollections drops entries no client could show. Saving refuses them;
// a hand-edited config must not hide rows behind a collection nobody sees.
func usableCollections(profile *config.MetadataProfileConfig) []config.CatalogCollection {
	if profile == nil {
		return nil
	}
	out := make([]config.CatalogCollection, 0, len(profile.Collections))
	seen := make(map[string]bool, len(profile.Collections))
	for _, c := range profile.Collections {
		c.ID, c.Name = strings.TrimSpace(c.ID), strings.TrimSpace(c.Name)
		if c.ID == "" || c.Name == "" || seen[c.ID] {
			continue
		}
		seen[c.ID] = true
		c.Poster, c.Background, c.Logo = strings.TrimSpace(c.Poster), strings.TrimSpace(c.Background), strings.TrimSpace(c.Logo)
		out = append(out, c)
	}
	return out
}

// profileCollections resolves a profile's collections against its enabled
// catalogs. One left with no catalog is dropped, as it would open on nothing.
func profileCollections(profile *config.MetadataProfileConfig, dropProviders ...string) []Collection {
	usable := usableCollections(profile)
	if len(usable) == 0 {
		return nil
	}
	enabled := make(map[string]CatalogDef)
	for _, def := range enabledCatalogDefs(profile) {
		enabled[def.ID] = def
	}
	for id, def := range enabled {
		for _, provider := range dropProviders {
			if def.Provider == provider {
				delete(enabled, id)
			}
		}
	}
	var out []Collection
	for _, c := range usable {
		collection := Collection{CatalogCollection: c}
		seen := make(map[string]bool, len(c.Catalogs))
		for _, id := range c.Catalogs {
			if def, ok := enabled[id]; ok && !seen[id] {
				seen[id] = true
				collection.Defs = append(collection.Defs, def)
			}
		}
		if len(collection.Defs) > 0 {
			out = append(out, collection)
		}
	}
	return out
}

// hideFromHome keeps a grouped catalog in the manifest, where Discover and an
// imported Nuvio collection still find it, but off the home screen. Nuvio
// reads showInHome. Stremio has no such flag, but its board skips a catalog
// with a required extra; Discover then preselects the first option, noGenre.
func hideFromHome(cat *Catalog, genres []string) {
	show := false
	cat.ShowInHome = &show
	cat.Extra = append(cat.Extra, CatalogExtra{Name: "genre", IsRequired: true, Options: append([]string{noGenre}, genres...)})
}

// NuvioCollectionsPath serves a stream's collections as the JSON Nuvio's
// collection import reads, under the stream's token like its manifest.
const NuvioCollectionsPath = "/nuvio-collections.json"

// nuvioCollection is a home row in Nuvio; its folders are the tiles. Every
// StreamNZB collection is one folder of a single row. Fields without omitempty
// have to be sent: Nuvio TV reads one that is missing as null, not as its
// default, and then drops the whole import.
type nuvioCollection struct {
	ID         string        `json:"id"`
	Title      string        `json:"title"`
	ViewMode   string        `json:"viewMode"`
	ShowAllTab bool          `json:"showAllTab"`
	Folders    []nuvioFolder `json:"folders"`
}

type nuvioFolder struct {
	ID              string `json:"id"`
	Title           string `json:"title"`
	CoverImageURL   string `json:"coverImageUrl,omitempty"`
	HeroBackdropURL string `json:"heroBackdropUrl,omitempty"`
	TitleLogoURL    string `json:"titleLogoUrl,omitempty"`
	TileShape       string `json:"tileShape"`
	// Sources is what current versions read, CatalogSources what older ones
	// do; Nuvio's own export writes both.
	Sources        []nuvioSource `json:"sources"`
	CatalogSources []nuvioSource `json:"catalogSources"`
}

// nuvioSource names a catalog by the manifest id of the addon serving it.
type nuvioSource struct {
	Provider  string `json:"provider,omitempty"`
	AddonID   string `json:"addonId"`
	Type      string `json:"type"`
	CatalogID string `json:"catalogId"`
}

func nuvioCollections(collections []Collection, addonID string) []nuvioCollection {
	row := nuvioCollection{ID: "streamnzb-collections", Title: "Collections", ViewMode: "TABBED_GRID", ShowAllTab: true}
	for _, c := range collections {
		shape := c.Shape
		if shape == "" {
			shape = config.CollectionShapePoster
		}
		folder := nuvioFolder{
			ID:              c.ID,
			Title:           c.Name,
			CoverImageURL:   c.Poster,
			HeroBackdropURL: c.Background,
			TitleLogoURL:    c.Logo,
			TileShape:       strings.ToUpper(shape),
		}
		for _, def := range c.Defs {
			source := nuvioSource{AddonID: addonID, Type: def.Type, CatalogID: def.ID}
			folder.CatalogSources = append(folder.CatalogSources, source)
			source.Provider = "addon"
			folder.Sources = append(folder.Sources, source)
		}
		row.Folders = append(row.Folders, folder)
	}
	return []nuvioCollection{row}
}

// handleNuvioCollections answers 404 when there is nothing to import: Nuvio on
// phones replaces its collections with what it imports.
func (s *Server) handleNuvioCollections(w http.ResponseWriter, r *http.Request) {
	stream, _ := auth.StreamFromContext(r)
	collections := profileCollections(s.metadataProfileFor(stream), s.unavailableCatalogProviders()...)
	if len(collections) == 0 {
		http.Error(w, "This stream's metadata profile has no collections", http.StatusNotFound)
		return
	}
	s.mu.RLock()
	addonID := s.manifest.ID
	s.mu.RUnlock()
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, nuvioCollections(collections, addonID))
}
