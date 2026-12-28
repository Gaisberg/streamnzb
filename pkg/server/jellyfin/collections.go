package jellyfin

import (
	"errors"
	"strings"

	"streamnzb/pkg/core/config"
	"streamnzb/pkg/core/logger"
	"streamnzb/pkg/server/stremio"

	"golang.org/x/sync/errgroup"
)

// A collection of catalogs is a Jellyfin box set, and all of them sit in one
// library typed "boxsets", as on a real server. A box set holds titles rather
// than the catalogs themselves: clients draw its movies and series and have no
// place for a library inside it.

const (
	// collectionsCatalogID names the Collections library where a catalog id
	// names any other. No catalog can take it: registry ids start with a
	// provider and imported ones with "external.".
	collectionsCatalogID = "streamnzb.collections"
	collectionsName      = "Collections"
	// boxSetType is IncludeItemTypes' BoxSet, lower-cased as listParam reads it.
	boxSetType = "boxset"
)

func (s *Server) collections(rq *request) []stremio.Collection {
	collections, err := s.opts.Catalog.Collections(rq.stream)
	if err != nil && !errors.Is(err, stremio.ErrMetadataDisabled) {
		logger.Warn("Jellyfin collections failed", "stream", rq.streamName(), "err", err)
	}
	return collections
}

// collectionByID resolves a decoded collection id against the stream's own
// collections. An unknown one is a collection with no catalogs.
func (s *Server) collectionByID(rq *request, id itemID) (stremio.Collection, bool) {
	for _, c := range s.collections(rq) {
		if collectionID(c.ID) == id.CollectionKey {
			return c, true
		}
	}
	return stremio.Collection{}, false
}

func (s *Server) collectionsView() *baseItem {
	return s.libraryItem(viewID(collectionsCatalogID), collectionsName, "boxsets")
}

func (s *Server) boxSets(rq *request) []*baseItem {
	var items []*baseItem
	for _, c := range s.collections(rq) {
		items = append(items, s.boxSetItem(c))
	}
	return items
}

func (s *Server) boxSetItem(c stremio.Collection) *baseItem {
	id := collectionID(c.ID)
	item := &baseItem{
		Name:                    c.Name,
		ServerID:                s.serverID(),
		ID:                      id,
		SortName:                strings.ToLower(c.Name),
		IsFolder:                true,
		ParentID:                viewID(collectionsCatalogID),
		Type:                    "BoxSet",
		LocationType:            "FileSystem",
		PlayAccess:              "Full",
		UserData:                &userData{Key: id, ItemID: id},
		PrimaryImageAspectRatio: floatPtr(aspectRatio(c.Shape)),
	}
	s.setImages(item, itemID{Kind: kindCollection, CollectionKey: id}, c.Poster, c.Background, c.Logo)
	s.setIdentity(item, "/collections/"+pathSlug(c.Name))
	return item
}

func aspectRatio(shape string) float64 {
	switch shape {
	case config.CollectionShapeLandscape:
		return 16.0 / 9
	case config.CollectionShapeSquare:
		return 1
	}
	return 2.0 / 3
}

// collectionPage serves titles [start, start+limit) of a collection, those of
// the named genres when names is set.
//
// The catalogs take turns, a page each, because one of them alone can fill
// maxLibraryRows and would leave the rest unreachable. A title several of them
// carry is listed once. Both make a title's position depend on everything
// before it, so the walk starts at the top for every page, as
// genreCatalogPage's does, over listings the metadata clients have cached.
func (s *Server) collectionPage(rq *request, c stremio.Collection, names, include []string, start, limit int) queryResult {
	var live []stremio.CatalogDef
	for _, def := range c.Defs {
		if wantsType(include, def.Type) && (len(names) == 0 || hasGenres(def)) {
			live = append(live, def)
		}
	}
	parent := collectionID(c.ID)
	bucket := stremio.CatalogPageSize
	var items []*baseItem
	seen := map[string]bool{}
	want := min(start+limit, maxLibraryRows)
	for skip := 0; len(live) > 0 && len(items) < want && skip < maxLibraryRows; skip += bucket {
		pages := make([][]stremio.MetaPreview, len(live))
		var g errgroup.Group
		g.SetLimit(metaFetchLimit)
		for i, def := range live {
			g.Go(func() error {
				metas, err := s.opts.Catalog.Catalog(rq.Context(), rq.stream, def.ID, def.Type, "", skip)
				if err != nil {
					logger.Debug("Jellyfin catalog page failed", "catalog", def.ID, "skip", skip, "err", err)
				}
				pages[i] = metas
				return nil
			})
		}
		_ = g.Wait()
		var next []stremio.CatalogDef
		for i, def := range live {
			for _, preview := range pages[i] {
				item, ok := s.previewItem(rq, preview, parent)
				if !ok || seen[item.ID] || (len(names) > 0 && !hasAnyGenre(item.Genres, names)) {
					continue
				}
				seen[item.ID] = true
				items = append(items, item)
			}
			// Only an empty page ends a catalog; see catalogPage.
			if len(pages[i]) > 0 && def.SupportsSkip {
				next = append(next, def)
			}
		}
		live = next
	}
	items = items[:min(len(items), maxLibraryRows)]
	result := page(items, start, limit, false)
	if len(live) > 0 && len(items) >= want && want < maxLibraryRows {
		// Open-ended, as catalogPage reports it.
		result.TotalRecordCount = max(len(items), want) + bucket
	}
	return result
}
