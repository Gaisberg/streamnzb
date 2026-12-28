package jellyfin

import (
	"net/http"
	"testing"
)

// A renamed catalog changes the library's label, never its id.
func TestRenamedCatalogKeepsViewID(t *testing.T) {
	f := newFixture()
	views := func() queryResult {
		var result queryResult
		decodeInto(t, f.do(http.MethodGet, "/jellyfin/UserViews", ""), &result)
		return result
	}
	before := views().Items[0]
	f.catalog.catalogs[0].Name = "Movie Night"
	after := views().Items[0]
	if after.Name != "Movie Night" || after.ID != before.ID {
		t.Fatalf("renamed view = %q %s, was %q %s", after.Name, after.ID, before.Name, before.ID)
	}
}
