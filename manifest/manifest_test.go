package manifest_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/bmatcuk/doublestar/v4"
	"github.com/kovetskiy/mark/v17/confluence"
	"github.com/kovetskiy/mark/v17/confluence/confluencetest"
	"github.com/kovetskiy/mark/v17/manifest"
	"github.com/kovetskiy/mark/v17/report"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newStore(t *testing.T) (*manifest.Store, *confluencetest.Server) {
	t.Helper()
	server := confluencetest.New(t)
	return newStoreOn(t, server), server
}

// newStoreOn builds a store already scoped to a run, since orphan reporting is
// deliberately silent about entries whose scope is unknown.
func newStoreOn(t *testing.T, server *confluencetest.Server) *manifest.Store {
	t.Helper()
	store := manifest.NewStore(confluence.NewAPI(server.URL, confluence.Options{Username: "user", Password: "token"}))
	store.SetRunFiles("*.md", nil)
	return store
}

// newReadOnlyStoreOn is newStoreOn for a dry run.
func newReadOnlyStoreOn(t *testing.T, server *confluencetest.Server) *manifest.Store {
	t.Helper()
	store := manifest.NewReadOnlyStore(confluence.NewAPI(server.URL, confluence.Options{Username: "user", Password: "token"}))
	store.SetRunFiles("*.md", nil)
	return store
}

// spaceID resolves a space key the way the store does, so assertions can look
// the property up by the same id.
func spaceID(t *testing.T, server *confluencetest.Server, key string) string {
	t.Helper()
	api := confluence.NewAPI(server.URL, confluence.Options{Username: "user", Password: "token"})
	id, err := api.GetSpaceID(context.Background(), key)
	require.NoError(t, err)
	return id
}

// manifestPages reads every shard held by owner and returns the whole mapping.
// The mapping is split across properties, so no single one of them is the
// manifest and assertions have to look at all of them.
func manifestPages(t *testing.T, server *confluencetest.Server, ownerID string) map[string]string {
	t.Helper()
	all := map[string]string{}
	for i := range manifest.ShardCount {
		property := server.SpaceProperty(ownerID, manifest.PropertyKey(i))
		if property == nil {
			continue
		}
		var doc struct {
			Pages map[string]struct {
				PageID string `json:"pageId"`
			} `json:"pages"`
		}
		require.NoError(t, json.Unmarshal(property.Value, &doc))
		for path, entry := range doc.Pages {
			all[path] = entry.PageID
		}
	}
	return all
}

// shardOf returns the stored property a path's mapping lives in, or nil.
func shardOf(server *confluencetest.Server, ownerID, path string) *confluencetest.SpaceProperty {
	return server.SpaceProperty(ownerID, manifest.PropertyKey(manifest.ShardFor(path)))
}

func TestRecordAndLookupRoundTrip(t *testing.T) {
	ctx := t.Context()
	store, server := newStore(t)
	server.AddSpace("DOCS")

	require.NoError(t, store.Record(ctx, "DOCS", "docs/intro.md", "1234", "T", ""))
	require.NoError(t, store.Save(ctx))

	// A fresh store, as the next run would have.
	next := newStoreOn(t, server)
	entry, ok, err := next.Lookup(ctx, "DOCS", "docs/intro.md")
	require.NoError(t, err)
	require.True(t, ok, "the mapping must survive a round trip through Confluence")
	assert.Equal(t, "1234", entry.PageID)
}

// TestRecordedForNamesThePathOfAPage: the path is the one whose entry names
// the page now, not one that has since recorded another.
func TestRecordedForNamesThePathOfAPage(t *testing.T) {
	ctx := t.Context()
	store, server := newStore(t)
	server.AddSpace("DOCS")

	require.NoError(t, store.Record(ctx, "DOCS", "docs/intro.md", "1234", "T", ""))

	paths, err := store.RecordedFor(ctx, "DOCS", "1234")
	require.NoError(t, err)
	assert.Equal(t, []string{"docs/intro.md"}, paths)

	paths, err = store.RecordedFor(ctx, "DOCS", "5678")
	require.NoError(t, err)
	assert.Empty(t, paths, "no path recorded the page")

	require.NoError(t, store.Record(ctx, "DOCS", "docs/intro.md", "5678", "T", ""))

	paths, err = store.RecordedFor(ctx, "DOCS", "1234")
	require.NoError(t, err)
	assert.Empty(t, paths, "the path publishes to another page now")
}

// TestRecordedForNamesEveryPathOfAPage: two runs can each record a document
// for one page, and the answer names both, the same on every load, rather
// than whichever the reverse index happened to keep. One of them recording
// another page since leaves the other.
func TestRecordedForNamesEveryPathOfAPage(t *testing.T) {
	ctx := t.Context()
	store, server := newStore(t)
	server.AddSpace("DOCS")

	require.NoError(t, store.Record(ctx, "DOCS", "one.md", "1", "Shared", "h1"))
	require.NoError(t, store.Record(ctx, "DOCS", "two.md", "1", "Shared", "h2"))
	require.NoError(t, store.Save(ctx))

	for range 20 {
		paths, err := newStoreOn(t, server).RecordedFor(ctx, "DOCS", "1")
		require.NoError(t, err)
		require.Equal(t, []string{"one.md", "two.md"}, paths)
	}

	require.NoError(t, store.Record(ctx, "DOCS", "two.md", "2", "Other", "h2"))
	require.NoError(t, store.Save(ctx))

	for range 20 {
		paths, err := newStoreOn(t, server).RecordedFor(ctx, "DOCS", "1")
		require.NoError(t, err)
		require.Equal(t, []string{"one.md"}, paths)
	}
}

// TestLookupMovedFollowsTheLatestOfTwoPathsOfAPage: of two entries naming
// one page, both gone from the run, a document moving onto the page takes the
// one that wrote it last, on every load of the manifest.
func TestLookupMovedFollowsTheLatestOfTwoPathsOfAPage(t *testing.T) {
	ctx := t.Context()
	store, server := newStore(t)
	server.AddSpace("DOCS")

	// f.md and two.md are kept in one shard, so only the order a map is read
	// in tells them apart.
	require.Equal(t, manifest.ShardFor("f.md"), manifest.ShardFor("two.md"))
	require.NoError(t, store.Record(ctx, "DOCS", "f.md", "1", "Doc", "h1"))
	require.NoError(t, store.RecordVersion(ctx, "DOCS", "f.md", 3))
	require.NoError(t, store.Record(ctx, "DOCS", "two.md", "1", "Doc", "h2"))
	require.NoError(t, store.RecordVersion(ctx, "DOCS", "two.md", 5))
	require.NoError(t, store.Save(ctx))

	for range 40 {
		entry, ok, err := runStore(t, server, "sub/doc.md").LookupMoved(ctx, "DOCS", "sub/doc.md", "1")
		require.NoError(t, err)
		require.True(t, ok)
		require.Equal(t, int64(5), entry.Version, "the entry that wrote the page last")
	}
}

// TestLookupSurvivesTitleChange is the point of the whole package: the title
// recorded last run is not what the entry is found by, so changing it -- via the
// Title header, the leading H1 or a file rename -- still resolves to the same
// page instead of publishing a second one.
func TestLookupSurvivesTitleChange(t *testing.T) {
	ctx := t.Context()
	store, server := newStore(t)
	server.AddSpace("DOCS")

	require.NoError(t, store.Record(ctx, "DOCS", "docs/intro.md", "1234", "T", ""))
	require.NoError(t, store.Save(ctx))

	next := newStoreOn(t, server)
	entry, ok, err := next.Lookup(ctx, "DOCS", "docs/intro.md")
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, "1234", entry.PageID,
		"the page is found by path, so its title is free to change")
}

func TestLookupMissReportsNotFound(t *testing.T) {
	ctx := t.Context()
	store, server := newStore(t)
	server.AddSpace("DOCS")

	_, ok, err := store.Lookup(ctx, "DOCS", "docs/never-published.md")
	require.NoError(t, err)
	assert.False(t, ok)
}

// TestFirstRunHasNoProperty covers the ordinary starting state: a space that has
// never been published to has no manifest, which is not an error.
func TestFirstRunHasNoProperty(t *testing.T) {
	ctx := t.Context()
	store, server := newStore(t)
	server.AddSpace("DOCS")

	_, ok, err := store.Lookup(ctx, "DOCS", "anything.md")
	require.NoError(t, err)
	assert.False(t, ok)
	assert.Nil(t, server.SpaceProperty(spaceID(t, server, "DOCS"), manifest.PropertyKey(manifest.ShardFor("a.md"))),
		"a read must not create the property")
}

func TestOrphansAreRecordedPathsThisRunDidNotSee(t *testing.T) {
	ctx := t.Context()
	store, server := newStore(t)
	server.AddSpace("DOCS")

	require.NoError(t, store.Record(ctx, "DOCS", "a.md", "1", "T", ""))
	require.NoError(t, store.Record(ctx, "DOCS", "b.md", "2", "T", ""))
	require.NoError(t, store.Record(ctx, "DOCS", "c.md", "3", "T", ""))
	require.NoError(t, store.Save(ctx))

	// Next run publishes only a.md and c.md.
	next := newStoreOn(t, server)
	require.NoError(t, next.Record(ctx, "DOCS", "a.md", "1", "T", ""))
	require.NoError(t, next.Record(ctx, "DOCS", "c.md", "3", "T", ""))

	assert.Equal(t, []string{"b.md"}, next.Orphans("DOCS"))
}

// TestLookupCountsAsSeen: a file that is looked up but has no entry yet is still
// part of this run, so it must not be reported as an orphan once recorded.
func TestLookupCountsAsSeen(t *testing.T) {
	ctx := t.Context()
	store, server := newStore(t)
	server.AddSpace("DOCS")

	require.NoError(t, store.Record(ctx, "DOCS", "a.md", "1", "T", ""))
	require.NoError(t, store.Save(ctx))

	next := newStoreOn(t, server)
	_, _, err := next.Lookup(ctx, "DOCS", "a.md")
	require.NoError(t, err)

	assert.Empty(t, next.Orphans("DOCS"))
}

func TestOrphansForUnloadedSpaceIsEmpty(t *testing.T) {
	store, _ := newStore(t)
	assert.Empty(t, store.Orphans("NEVER-TOUCHED"))
}

// TestSaveSkipsUnchangedSpaces pins that a repeat run over unchanged files does
// not write, so the property version does not climb for no reason.
func TestSaveSkipsUnchangedSpaces(t *testing.T) {
	ctx := t.Context()
	store, server := newStore(t)
	server.AddSpace("DOCS")
	id := spaceID(t, server, "DOCS")

	require.NoError(t, store.Record(ctx, "DOCS", "a.md", "1", "T", ""))
	require.NoError(t, store.Save(ctx))
	require.Equal(t, 1, server.SpaceProperty(id, manifest.PropertyKey(manifest.ShardFor("a.md"))).Version)

	next := newStoreOn(t, server)
	require.NoError(t, next.Record(ctx, "DOCS", "a.md", "1", "T", "")) // identical
	require.NoError(t, next.Save(ctx))

	assert.Equal(t, 1, server.SpaceProperty(id, manifest.PropertyKey(manifest.ShardFor("a.md"))).Version,
		"an unchanged manifest must not be rewritten")
}

func TestSaveUpdatesExistingProperty(t *testing.T) {
	ctx := t.Context()
	store, server := newStore(t)
	server.AddSpace("DOCS")
	id := spaceID(t, server, "DOCS")

	require.NoError(t, store.Record(ctx, "DOCS", "a.md", "1", "T", ""))
	require.NoError(t, store.Save(ctx))

	next := newStoreOn(t, server)
	require.NoError(t, next.Record(ctx, "DOCS", "b.md", "2", "T", ""))
	require.NoError(t, next.Save(ctx))

	assert.Equal(t, map[string]string{"a.md": "1", "b.md": "2"},
		manifestPages(t, server, id), "the earlier mapping must not be dropped")

	// Rewriting a path supersedes the version of the shard that holds it.
	third := newStoreOn(t, server)
	require.NoError(t, third.Record(ctx, "DOCS", "a.md", "99", "T", ""))
	require.NoError(t, third.Save(ctx))

	property := shardOf(server, id, "a.md")
	require.NotNil(t, property)
	assert.Equal(t, 2, property.Version, "the rewrite supersedes the first version")
	assert.Equal(t, "99", manifestPages(t, server, id)["a.md"])
}

// TestMultipleSpaces: the `Space` header is per-document, so one run can publish
// into several spaces and each gets its own manifest.
func TestMultipleSpaces(t *testing.T) {
	ctx := t.Context()
	store, server := newStore(t)
	server.AddSpace("DOCS")
	server.AddSpace("OPS")

	require.NoError(t, store.Record(ctx, "DOCS", "a.md", "1", "T", ""))
	require.NoError(t, store.Record(ctx, "OPS", "b.md", "2", "T", ""))
	require.NoError(t, store.Save(ctx))

	assert.Equal(t, []string{"DOCS", "OPS"}, store.Spaces())

	next := newStoreOn(t, server)
	_, ok, err := next.Lookup(ctx, "OPS", "b.md")
	require.NoError(t, err)
	assert.True(t, ok)

	// A path recorded in one space must not resolve in another.
	_, ok, err = next.Lookup(ctx, "OPS", "a.md")
	require.NoError(t, err)
	assert.False(t, ok)
}

// TestUnreadableManifestIsIgnored: a corrupted property must not block
// publishing. Losing rename protection for one run is recoverable; refusing to
// publish is not.
func TestUnreadableManifestIsIgnored(t *testing.T) {
	ctx := t.Context()
	store, server := newStore(t)
	server.AddSpace("DOCS")
	server.SetSpaceProperty(spaceID(t, server, "DOCS"), manifest.PropertyKey(manifest.ShardFor("a.md")), []byte(`"not a manifest"`))

	_, ok, err := store.Lookup(ctx, "DOCS", "a.md")
	require.NoError(t, err, "an unreadable manifest must not fail the run")
	assert.False(t, ok)
}

// TestNewerFormatIsIgnored: a manifest written by a future mark whose shape this
// one does not know is left alone rather than misread.
func TestNewerFormatIsIgnored(t *testing.T) {
	ctx := t.Context()
	store, server := newStore(t)
	server.AddSpace("DOCS")
	server.SetSpaceProperty(spaceID(t, server, "DOCS"), manifest.PropertyKey(manifest.ShardFor("a.md")),
		[]byte(`{"version":99,"pages":{"a.md":{"pageId":"1","title":"A"}}}`))

	_, ok, err := store.Lookup(ctx, "DOCS", "a.md")
	require.NoError(t, err)
	assert.False(t, ok, "entries from an unknown format must not be trusted")
}

// TestConcurrentWriteIsSavedOverTheOther: two runs racing on the same manifest
// entry. The second to save reads what the first wrote and saves its own
// mapping over it, as it would have had it run afterwards.
func TestConcurrentWriteIsSavedOverTheOther(t *testing.T) {
	ctx := t.Context()
	first, server := newStore(t)
	server.AddSpace("DOCS")

	require.NoError(t, first.Record(ctx, "DOCS", "a.md", "1", "T", ""))
	require.NoError(t, first.Save(ctx))

	// Both write the same path, so both land in the same shard and genuinely
	// contend. Different paths usually fall in different shards and never meet.
	left := newStoreOn(t, server)
	right := newStoreOn(t, server)
	require.NoError(t, left.Record(ctx, "DOCS", "a.md", "2", "T", ""))
	require.NoError(t, right.Record(ctx, "DOCS", "a.md", "3", "T", ""))

	// ...and the second to write finds its version superseded.
	require.NoError(t, left.Save(ctx))
	require.NoError(t, right.Save(ctx))

	id := spaceID(t, server, "DOCS")
	property := shardOf(server, id, "a.md")
	require.NotNil(t, property)
	assert.Equal(t, 3, property.Version, "both writes landed")
	assert.Equal(t, map[string]string{"a.md": "3"}, manifestPages(t, server, id))
}

// serverInstance makes the fake behave like Confluence Server/Data Center:
// there is no v2 API at all, so the Cloud probe fails and every v2 route 404s.
func serverInstance(t *testing.T) (*manifest.Store, *confluencetest.Server, *confluence.API) {
	t.Helper()
	server := confluencetest.New(t)
	server.SetDataCenter()
	server.SetFail(func(r *http.Request) (int, string, bool) {
		if strings.HasPrefix(r.URL.Path, "/api/v2") {
			return http.StatusNotFound, `<html>404</html>`, true
		}
		return 0, "", false
	})
	api := confluence.NewAPI(server.URL, confluence.Options{Username: "user", Password: "token"})
	return manifest.NewStore(api), server, api
}

// docsWithHomepage gives a space the homepage the Server backend anchors to.
func docsWithHomepage(t *testing.T, server *confluencetest.Server) string {
	t.Helper()
	home := server.AddPage("DOCS", "Home", "page", "")
	server.SetHomepage("DOCS", home.ID)
	return home.ID
}

// TestServerBackendRoundTrip is the Data Center path: space properties do not
// exist there, so the manifest is a content property on the space homepage.
func TestServerBackendRoundTrip(t *testing.T) {
	ctx := t.Context()
	store, server, api := serverInstance(t)
	homeID := docsWithHomepage(t, server)
	require.False(t, mustCloud(t, api), "the fake must look like Server for this test")

	require.NoError(t, store.Record(ctx, "DOCS", "docs/intro.md", "1234", "T", ""))
	require.NoError(t, store.Save(ctx))

	require.NotNil(t, shardOf(server, homeID, "docs/intro.md"),
		"the manifest should be stored on the homepage")

	next := newStoreOn(t, server)
	entry, ok, err := next.Lookup(ctx, "DOCS", "docs/intro.md")
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, "1234", entry.PageID)
}

// TestServerBackendUpdatesExistingProperty exercises the v1 update path, which
// addresses a property by key where v2 addresses it by id.
func TestServerBackendUpdatesExistingProperty(t *testing.T) {
	ctx := t.Context()
	store, server, _ := serverInstance(t)
	homeID := docsWithHomepage(t, server)

	require.NoError(t, store.Record(ctx, "DOCS", "a.md", "1", "T", ""))
	require.NoError(t, store.Save(ctx))

	next := newStoreOn(t, server)
	require.NoError(t, next.Record(ctx, "DOCS", "b.md", "2", "T", ""))
	require.NoError(t, next.Save(ctx))

	assert.Equal(t, map[string]string{"a.md": "1", "b.md": "2"},
		manifestPages(t, server, homeID), "the earlier mapping must not be dropped")

	// Rewriting a path supersedes its shard, which on v1 is addressed by key.
	third := newStoreOn(t, server)
	require.NoError(t, third.Record(ctx, "DOCS", "a.md", "99", "T", ""))
	require.NoError(t, third.Save(ctx))

	property := shardOf(server, homeID, "a.md")
	require.NotNil(t, property)
	assert.Equal(t, 2, property.Version, "the rewrite supersedes the first version")
	assert.Equal(t, "99", manifestPages(t, server, homeID)["a.md"])
}

// TestServerBackendFirstRunHasNoProperty: a homepage that has never been
// published to has no property, and reading it must not create one.
func TestServerBackendFirstRunHasNoProperty(t *testing.T) {
	ctx := t.Context()
	store, server, _ := serverInstance(t)
	homeID := docsWithHomepage(t, server)

	_, ok, err := store.Lookup(ctx, "DOCS", "anything.md")
	require.NoError(t, err)
	assert.False(t, ok)
	assert.Nil(t, server.SpaceProperty(homeID, manifest.PropertyKey(manifest.ShardFor("a.md"))))
}

// TestServerBackendConcurrentWriteIsSavedOverTheOther mirrors the Cloud case:
// the v1 endpoint versions properties too, so the second to save is told.
func TestServerBackendConcurrentWriteIsSavedOverTheOther(t *testing.T) {
	ctx := t.Context()
	first, server, _ := serverInstance(t)
	homeID := docsWithHomepage(t, server)

	require.NoError(t, first.Record(ctx, "DOCS", "a.md", "1", "T", ""))
	require.NoError(t, first.Save(ctx))

	left := newStoreOn(t, server)
	right := newStoreOn(t, server)
	require.NoError(t, left.Record(ctx, "DOCS", "a.md", "2", "T", ""))
	require.NoError(t, right.Record(ctx, "DOCS", "a.md", "3", "T", ""))

	require.NoError(t, left.Save(ctx))
	require.NoError(t, right.Save(ctx))

	assert.Equal(t, 3, shardOf(server, homeID, "a.md").Version, "both writes landed")
	assert.Equal(t, map[string]string{"a.md": "3"}, manifestPages(t, server, homeID))
}

// TestCloudUsesSpaceNotHomepage pins the backend split: on Cloud the manifest
// must not land on the homepage, because v1 content properties are exactly what
// a scoped API token cannot reach.
func TestCloudUsesSpaceNotHomepage(t *testing.T) {
	ctx := t.Context()
	store, server := newStore(t)
	homeID := docsWithHomepage(t, server)

	require.NoError(t, store.Record(ctx, "DOCS", "a.md", "1", "T", ""))
	require.NoError(t, store.Save(ctx))

	assert.Nil(t, shardOf(server, homeID, "a.md"),
		"Cloud must not write the manifest to the homepage")
	assert.NotNil(t, shardOf(server, spaceID(t, server, "DOCS"), "a.md"),
		"Cloud writes it to the space")
}

// TestManifestSpreadsAcrossShards is the point of splitting it up: a repository
// large enough to matter must not put its whole mapping in one property, since
// Confluence bounds how big one can be.
func TestManifestSpreadsAcrossShards(t *testing.T) {
	ctx := t.Context()
	store, server := newStore(t)
	server.AddSpace("DOCS")
	id := spaceID(t, server, "DOCS")

	const files = 500
	want := map[string]string{}
	for i := range files {
		path := fmt.Sprintf("docs/section-%02d/page-%03d.md", i%20, i)
		pageID := strconv.Itoa(100000 + i)
		want[path] = pageID
		require.NoError(t, store.Record(ctx, "DOCS", path, pageID, fmt.Sprintf("Page %d", i), ""))
	}
	require.NoError(t, store.Save(ctx))

	// Every mapping survives...
	assert.Equal(t, want, manifestPages(t, server, id))

	// ...spread over the shards rather than piled into one.
	used, largest := 0, 0
	for i := range manifest.ShardCount {
		property := server.SpaceProperty(id, manifest.PropertyKey(i))
		if property == nil {
			continue
		}
		used++
		largest = max(largest, len(property.Value))
	}
	assert.Equal(t, manifest.ShardCount, used, "all shards should carry a share")

	// A single blob would be the sum of them; each is a fraction of that.
	assert.Less(t, largest, 8*1024,
		"no single property should be anywhere near a plausible size limit at this scale")
}

// TestShardAssignmentIsStable pins the one property sharding must have: a path
// always resolves to the same shard. If it drifted, every existing mapping
// would be looked for in the wrong property and silently lost.
func TestShardAssignmentIsStable(t *testing.T) {
	for _, path := range []string{
		"a.md", "docs/intro.md", "docs/deeply/nested/file.md", "", "unicode/ページ.md",
	} {
		first := manifest.ShardFor(path)
		assert.Equal(t, first, manifest.ShardFor(path), "%q moved between calls", path)
		assert.GreaterOrEqual(t, first, 0)
		assert.Less(t, first, manifest.ShardCount)
	}
}

// TestSaveWritesOnlyDirtyShards: adding one file must not rewrite the whole
// mapping, or every run would bump the version of all sixteen properties and
// turn a one-page change into sixteen writes.
func TestSaveWritesOnlyDirtyShards(t *testing.T) {
	ctx := t.Context()
	store, server := newStore(t)
	server.AddSpace("DOCS")
	id := spaceID(t, server, "DOCS")

	paths := []string{}
	for i := range 100 {
		paths = append(paths, fmt.Sprintf("docs/page-%03d.md", i))
	}
	for _, path := range paths {
		require.NoError(t, store.Record(ctx, "DOCS", path, "1", "T", ""))
	}
	require.NoError(t, store.Save(ctx))

	before := map[int]int{}
	for i := range manifest.ShardCount {
		if property := server.SpaceProperty(id, manifest.PropertyKey(i)); property != nil {
			before[i] = property.Version
		}
	}

	// One new file, in exactly one shard.
	next := newStoreOn(t, server)
	require.NoError(t, next.Record(ctx, "DOCS", "docs/brand-new.md", "999", "T", ""))
	require.NoError(t, next.Save(ctx))

	touched := 0
	for i := range manifest.ShardCount {
		property := server.SpaceProperty(id, manifest.PropertyKey(i))
		if property != nil && property.Version != before[i] {
			touched++
		}
	}
	assert.Equal(t, 1, touched, "only the shard holding the new path should be rewritten")
}

// TestUnreadableShardOnlyLosesItsOwnPaths: a corrupted property must not take
// the rest of the mapping down with it, which is the other reason to split.
func TestUnreadableShardOnlyLosesItsOwnPaths(t *testing.T) {
	ctx := t.Context()
	store, server := newStore(t)
	server.AddSpace("DOCS")
	id := spaceID(t, server, "DOCS")

	require.NoError(t, store.Record(ctx, "DOCS", "a.md", "1", "T", ""))
	require.NoError(t, store.Record(ctx, "DOCS", "b.md", "2", "T", ""))
	require.NoError(t, store.Save(ctx))
	require.NotEqual(t, manifest.ShardFor("a.md"), manifest.ShardFor("b.md"),
		"this test needs the two paths in different shards")

	server.SetSpaceProperty(id, manifest.PropertyKey(manifest.ShardFor("a.md")), []byte(`"corrupt"`))

	next := newStoreOn(t, server)
	_, ok, err := next.Lookup(ctx, "DOCS", "a.md")
	require.NoError(t, err)
	assert.False(t, ok, "the corrupted shard's paths are lost")

	entry, ok, err := next.Lookup(ctx, "DOCS", "b.md")
	require.NoError(t, err)
	require.True(t, ok, "an intact shard must still resolve")
	assert.Equal(t, "2", entry.PageID)
}

// TestReadTakesOneRequestPerSpace: sixteen properties must not mean sixteen
// round trips. They are listed in one call.
func TestReadTakesOneRequestPerSpace(t *testing.T) {
	ctx := t.Context()
	store, server := newStore(t)
	server.AddSpace("DOCS")

	require.NoError(t, store.Record(ctx, "DOCS", "a.md", "1", "T", ""))
	require.NoError(t, store.Save(ctx))

	next := newStoreOn(t, server)
	server.ResetRequests()
	_, _, err := next.Lookup(ctx, "DOCS", "a.md")
	require.NoError(t, err)

	assert.Equal(t, 1, server.CountRequests("GET", "/properties"),
		"all shards should be read in a single listing")
}

// TestFolderMappingRoundTrip covers the folder half. Folders are found by title
// and created when the title is not found, so one renamed in Confluence stops
// matching the header that declares it and mark builds a second beside it.
func TestFolderMappingRoundTrip(t *testing.T) {
	ctx := t.Context()
	store, server := newStore(t)
	server.AddSpace("DOCS")

	require.NoError(t, store.RecordFolder(ctx, "DOCS", "anchor\x00Guides", "folder-1"))
	require.NoError(t, store.Save(ctx))

	next := newStoreOn(t, server)
	id, ok, err := next.LookupFolder(ctx, "DOCS", "anchor\x00Guides")
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, "folder-1", id)
}

// TestFolderMappingIsKeptOutOfThePageShards: a folder key appearing among the
// page keys would be reported as a source file that had gone missing.
func TestFolderMappingIsKeptOutOfThePageShards(t *testing.T) {
	ctx := t.Context()
	store, server := newStore(t)
	server.AddSpace("DOCS")
	id := spaceID(t, server, "DOCS")

	require.NoError(t, store.Record(ctx, "DOCS", "a.md", "1", "A", ""))
	require.NoError(t, store.RecordFolder(ctx, "DOCS", "anchor\x00Guides", "folder-1"))
	require.NoError(t, store.Save(ctx))

	assert.Equal(t, map[string]string{"a.md": "1"}, manifestPages(t, server, id),
		"folders must not appear among the tracked source paths")
	assert.NotNil(t, server.SpaceProperty(id, manifest.FolderPropertyKey),
		"they live in their own property")

	next := newStoreOn(t, server)
	require.NoError(t, next.Record(ctx, "DOCS", "a.md", "1", "A", ""))
	assert.Empty(t, next.Orphans("DOCS"),
		"a folder key must never be reported as a missing file")
}

// TestParentMappingRoundTrip covers the parent half. Parents are found by title
// too, so one renamed in Confluence stops matching the header that declares it
// and mark creates an empty page under the old name.
func TestParentMappingRoundTrip(t *testing.T) {
	ctx := t.Context()
	store, server := newStore(t)
	server.AddSpace("DOCS")

	require.NoError(t, store.RecordParent(ctx, "DOCS", "Docs\x00Team", "page-1"))
	require.NoError(t, store.Save(ctx))

	next := newStoreOn(t, server)
	id, ok, err := next.LookupParent(ctx, "DOCS", "Docs\x00Team")
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, "page-1", id)
}

// TestParentMappingIsKeptOutOfThePageShards: a parent key among the page keys
// would be reported as a source file that had gone missing, and most parents
// have no source file at all.
func TestParentMappingIsKeptOutOfThePageShards(t *testing.T) {
	ctx := t.Context()
	store, server := newStore(t)
	server.AddSpace("DOCS")
	id := spaceID(t, server, "DOCS")

	require.NoError(t, store.Record(ctx, "DOCS", "a.md", "1", "A", ""))
	require.NoError(t, store.RecordParent(ctx, "DOCS", "Docs", "page-1"))
	require.NoError(t, store.Save(ctx))

	assert.Equal(t, map[string]string{"a.md": "1"}, manifestPages(t, server, id),
		"parents must not appear among the tracked source paths")
	assert.NotNil(t, server.SpaceProperty(id, manifest.ParentPropertyKey),
		"they live in their own property")

	next := newStoreOn(t, server)
	require.NoError(t, next.Record(ctx, "DOCS", "a.md", "1", "A", ""))
	assert.Empty(t, next.Orphans("DOCS"),
		"a parent key must never be reported as a missing file")
}

// TestParentMappingSkippedWhenUnchanged: parents move even less than folders do,
// so a run that resolves the same chain must not rewrite the property.
func TestParentMappingSkippedWhenUnchanged(t *testing.T) {
	ctx := t.Context()
	store, server := newStore(t)
	server.AddSpace("DOCS")
	id := spaceID(t, server, "DOCS")

	require.NoError(t, store.RecordParent(ctx, "DOCS", "Docs", "page-1"))
	require.NoError(t, store.Save(ctx))
	require.Equal(t, 1, server.SpaceProperty(id, manifest.ParentPropertyKey).Version)

	next := newStoreOn(t, server)
	require.NoError(t, next.RecordParent(ctx, "DOCS", "Docs", "page-1"))
	require.NoError(t, next.Save(ctx))

	assert.Equal(t, 1, server.SpaceProperty(id, manifest.ParentPropertyKey).Version,
		"an unchanged parent mapping must not be rewritten")
}

// TestFolderMappingSkippedWhenUnchanged: folders rarely move, so a run that
// resolves the same ones must not rewrite the property.
func TestFolderMappingSkippedWhenUnchanged(t *testing.T) {
	ctx := t.Context()
	store, server := newStore(t)
	server.AddSpace("DOCS")
	id := spaceID(t, server, "DOCS")

	require.NoError(t, store.RecordFolder(ctx, "DOCS", "anchor\x00Guides", "folder-1"))
	require.NoError(t, store.Save(ctx))
	require.Equal(t, 1, server.SpaceProperty(id, manifest.FolderPropertyKey).Version)

	next := newStoreOn(t, server)
	require.NoError(t, next.RecordFolder(ctx, "DOCS", "anchor\x00Guides", "folder-1"))
	require.NoError(t, next.Save(ctx))

	assert.Equal(t, 1, server.SpaceProperty(id, manifest.FolderPropertyKey).Version,
		"an unchanged folder mapping must not be rewritten")
}

// TestResolveStaleTitleReportsReadFailures: a manifest that cannot be read is
// not the same as a title that was never published. Folding the two together
// would create a duplicate page because the network hiccuped.
func TestResolveStaleTitleReportsReadFailures(t *testing.T) {
	ctx := t.Context()
	server := confluencetest.New(t)
	server.AddSpace("DOCS")
	server.SetFail(func(r *http.Request) (int, string, bool) {
		if strings.Contains(r.URL.Path, "/properties") {
			return http.StatusInternalServerError, `{"message":"nope"}`, true
		}
		return 0, "", false
	})

	store := newStoreOn(t, server)
	_, ok, err := store.ResolveStaleTitle(ctx, "DOCS", "Some Title")
	require.Error(t, err, "an unreadable manifest must be reported, not silently treated as empty")
	assert.False(t, ok)
}

// TestKeyNormalisesToTheWorkingDirectory pins what makes a key mean the same
// thing in two places. A glob of "$PWD/docs/*.md" and one of "docs/*.md" name
// the same files; keyed as given they would keep two disjoint mappings of one
// repository, and an absolute key would additionally embed a checkout
// directory that does not survive being moved.
func TestKeyNormalisesToTheWorkingDirectory(t *testing.T) {
	cwd, err := os.Getwd()
	require.NoError(t, err)

	assert.Equal(t, "docs/a.md", manifest.Key("docs/a.md"))
	assert.Equal(t, "docs/a.md", manifest.Key("./docs/a.md"))
	assert.Equal(t, "docs/a.md", manifest.Key("docs/../docs/a.md"))
	assert.Equal(t, "docs/a.md", manifest.Key(filepath.Join(cwd, "docs/a.md")),
		"an absolute path inside the working directory is stored relative to it")

	// Outside it there is no better anchor, and mark has no notion of a project
	// root to invent one from.
	outside := filepath.Join(filepath.Dir(cwd), "elsewhere", "a.md")
	assert.Equal(t, filepath.ToSlash(outside), manifest.Key(outside))
}

// TestAbsoluteAndRelativeRunsShareOneMapping is the behaviour that matters: the
// same file published twice, once through each form of glob, is one entry.
func TestAbsoluteAndRelativeRunsShareOneMapping(t *testing.T) {
	ctx := t.Context()
	store, server := newStore(t)
	server.AddSpace("DOCS")
	id := spaceID(t, server, "DOCS")

	cwd, err := os.Getwd()
	require.NoError(t, err)

	require.NoError(t, store.Record(ctx, "DOCS", "docs/a.md", "1", "A", "h"))
	require.NoError(t, store.Record(ctx, "DOCS", filepath.Join(cwd, "docs/a.md"), "1", "A", "h"))
	require.NoError(t, store.Save(ctx))

	assert.Equal(t, map[string]string{"docs/a.md": "1"}, manifestPages(t, server, id),
		"the two forms of the same path must be one entry, not two")
}

// TestManifestWrittenBeforeHashesAndGlobsStillResolves: entries written by an
// earlier mark carry no fingerprint and no pattern. They must still place their
// pages -- losing the mapping on upgrade would republish every renamed document
// as a duplicate, which is the failure the mapping exists to prevent.
func TestManifestWrittenBeforeHashesAndGlobsStillResolves(t *testing.T) {
	ctx := t.Context()
	store, server := newStore(t)
	server.AddSpace("DOCS")

	// The shape as an earlier version wrote it: page id and title only.
	server.SetSpaceProperty(spaceID(t, server, "DOCS"),
		manifest.PropertyKey(manifest.ShardFor("a.md")),
		[]byte(`{"version":1,"pages":{"a.md":{"pageId":"1234","title":"A"}}}`))

	entry, ok, err := store.Lookup(ctx, "DOCS", "a.md")
	require.NoError(t, err)
	require.True(t, ok, "an entry from before hashes and globs must still resolve")
	assert.Equal(t, "1234", entry.PageID)
	assert.Equal(t, "A", entry.Title)
	assert.Empty(t, entry.Hash)
	assert.Empty(t, entry.Glob)
}

// TestHashlessEntryIsNeverMatchedAsARename: with no fingerprint there is
// nothing to match on, and matching everything with an empty hash would rebind
// unrelated documents onto each other.
func TestHashlessEntryIsNeverMatchedAsARename(t *testing.T) {
	ctx := t.Context()
	store, server := newStore(t)
	server.AddSpace("DOCS")
	server.SetSpaceProperty(spaceID(t, server, "DOCS"),
		manifest.PropertyKey(manifest.ShardFor("a.md")),
		[]byte(`{"version":1,"pages":{"a.md":{"pageId":"1234","title":"A"}}}`))

	_, _, ok, err := store.ResolveRenamed(ctx, "DOCS", "")
	require.NoError(t, err)
	assert.False(t, ok, "an empty fingerprint must match nothing")
}

// TestGloblessEntryIsNeverReportedMissing: without a recorded pattern there is
// no way to know whether a run was looking where the file used to be, so its
// absence proves nothing.
func TestGloblessEntryIsNeverReportedMissing(t *testing.T) {
	ctx := t.Context()
	store, server := newStore(t)
	server.AddSpace("DOCS")
	server.SetSpaceProperty(spaceID(t, server, "DOCS"),
		manifest.PropertyKey(manifest.ShardFor("a.md")),
		[]byte(`{"version":1,"pages":{"a.md":{"pageId":"1234","title":"A"}}}`))

	_, _, err := store.Lookup(ctx, "DOCS", "unrelated.md")
	require.NoError(t, err)
	assert.Empty(t, store.Orphans("DOCS"),
		"an entry of unknown scope must not be reported as a deleted file")
}

// TestKeyIsSlashSeparated: the separator is a property of the machine, not of
// the repository. Leaving it in gives a team publishing from Windows and from
// Linux CI two entries for every file.
//
// What this can check is limited by where it runs. filepath is compiled for one
// platform, so on a slash platform Join already produces slashes and the
// assertion is nearly free; it earns its keep on Windows, and here it stands as
// a statement of the invariant rather than a demonstration of it.
func TestKeyIsSlashSeparated(t *testing.T) {
	assert.Equal(t, "docs/guides/a.md", manifest.Key("docs/guides/a.md"))
	assert.NotContains(t, manifest.Key(filepath.Join("docs", "guides", "a.md")), `\`,
		"a key must never carry a platform separator")

	cwd, err := os.Getwd()
	require.NoError(t, err)
	assert.NotContains(t, manifest.Key(filepath.Join(cwd, "docs", "a.md")), `\`)
}

// TestKeyOfADocumentDirectoryIsItsOwnSpelling: filepath.Clean puts ".\" before
// a path whose first element holds a colon on Windows, which would turn the
// key of a directory's page into one IsDocumentDirectoryKey does not know, and
// into another key than the one a Linux run records.
func TestKeyOfADocumentDirectoryIsItsOwnSpelling(t *testing.T) {
	key := manifest.DocumentDirectoryKey("reference", "reference/api")

	assert.Equal(t, key, manifest.Key(key))
	assert.True(t, manifest.IsDocumentDirectoryKey(key))
}

// TestKeysWrittenBeforeNormalisationAreMigrated: an upgrade must not strand the
// mapping. A stranded entry has no pattern to report it and no fingerprint to
// match it, so it becomes dead weight that arrives once and never leaves.
func TestKeysWrittenBeforeNormalisationAreMigrated(t *testing.T) {
	ctx := t.Context()
	store, server := newStore(t)
	server.AddSpace("DOCS")
	id := spaceID(t, server, "DOCS")

	cwd, err := os.Getwd()
	require.NoError(t, err)
	oldKey := filepath.Join(cwd, "docs", "a.md")

	// The shape an earlier mark wrote: an absolute, unnormalised key.
	old, err := json.Marshal(map[string]any{
		"version": 1,
		"pages":   map[string]any{oldKey: map[string]any{"pageId": "1234", "title": "A"}},
	})
	require.NoError(t, err)
	server.SetSpaceProperty(id, manifest.PropertyKey(manifest.ShardFor(oldKey)), old)

	// The same file, asked for the way it is written now.
	entry, ok, err := store.Lookup(ctx, "DOCS", "docs/a.md")
	require.NoError(t, err)
	require.True(t, ok, "an entry written before normalisation must still be found")
	assert.Equal(t, "1234", entry.PageID)

	// And the repair is persisted, so it happens once rather than every run.
	require.NoError(t, store.Record(ctx, "DOCS", "docs/a.md", "1234", "A", "h"))
	require.NoError(t, store.Save(ctx))
	assert.Equal(t, map[string]string{"docs/a.md": "1234"}, manifestPages(t, server, id),
		"the old key should be gone, not sitting beside the new one")
}

// TestUnseenPropertyDoesNotAbandonTheRestOfTheSave: a 409 on a create raises
// ErrPropertyUnseen, which was deliberately not an ErrPropertyConflict -- so no
// caller recognised it, Save returned on the first one, and the run failed.
//
// Save writes the folder mapping, then the parents, then seventeen shards, so a
// collision on the first of those abandoned everything after it. Every one of
// those describes pages the failed write says nothing about.
func TestUnseenPropertyDoesNotAbandonTheRestOfTheSave(t *testing.T) {
	ctx := t.Context()
	store, server := newStore(t)
	server.AddSpace("DOCS")
	id := spaceID(t, server, "DOCS")

	// Recording loads the space, so the listing this run works from happens
	// here -- and finds nothing.
	require.NoError(t, store.RecordFolder(ctx, "DOCS", "anchor\x00Guides", "folder-1"))
	require.NoError(t, store.Record(ctx, "DOCS", "a.md", "1", "A", ""))

	// Only then does the folder mapping appear, so the create below collides
	// with a key this run's listing never showed.
	server.SetSpaceProperty(id, manifest.FolderPropertyKey, []byte(`{"version":1,"folders":{}}`))

	require.NoError(t, store.Save(ctx),
		"one unseen property must not fail the whole save")

	assert.Equal(t, map[string]string{"a.md": "1"}, manifestPages(t, server, id),
		"the page shards are written even though the folder mapping collided")
}

// TestManifestPageOnCloud is issue #1020: creating a space property takes
// space administration, and a scoped API token is refused it outright, so the
// mapping can be kept as content properties of a page instead -- through v2,
// which such a token can reach.
func TestManifestPageOnCloud(t *testing.T) {
	ctx := t.Context()
	store, server := newStore(t)
	homeID := docsWithHomepage(t, server)
	handbook := server.AddPage("DOCS", "Team Handbook", "page", homeID)
	store.SetManifestPage("Team Handbook")

	require.NoError(t, store.Record(ctx, "DOCS", "a.md", "1", "T", ""))
	require.NoError(t, store.Save(ctx))

	assert.NotNil(t, shardOf(server, handbook.ID, "a.md"), "the manifest lives on the page named")
	assert.Nil(t, shardOf(server, spaceID(t, server, "DOCS"), "a.md"), "and not on the space")
	assert.Nil(t, shardOf(server, homeID, "a.md"), "nor on the homepage")

	assert.Equal(t, 0, server.CountRequests("GET", "/rest/api/content/"+handbook.ID+"/property"),
		"read through v2, which a scoped token can reach")
	assert.Equal(t, 0, server.CountRequests("POST", "/rest/api/content/"+handbook.ID+"/property"),
		"written through v2 too")

	next := newStoreOn(t, server)
	next.SetManifestPage("Team Handbook")
	entry, ok, err := next.Lookup(ctx, "DOCS", "a.md")
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, "1", entry.PageID)
}

// TestManifestPageByID: an id is used as it is.
func TestManifestPageByID(t *testing.T) {
	ctx := t.Context()
	store, server := newStore(t)
	homeID := docsWithHomepage(t, server)
	handbook := server.AddPage("DOCS", "Team Handbook", "page", homeID)
	store.SetManifestPage(handbook.ID)

	require.NoError(t, store.Record(ctx, "DOCS", "a.md", "1", "T", ""))
	require.NoError(t, store.Save(ctx))

	assert.NotNil(t, shardOf(server, handbook.ID, "a.md"))
}

// TestManifestPageByIDRefusesASecondSpace: an id names the same page for every
// space, and one page holds one space's manifest. Two spaces sharing it used to
// write the same shard twice -- the second write against a version the first
// had superseded -- and the second space's mapping was lost with Save
// returning nil. The second space is refused instead, and the first space's
// mapping is kept.
func TestManifestPageByIDRefusesASecondSpace(t *testing.T) {
	ctx := t.Context()
	store, server := newStore(t)
	homeID := docsWithHomepage(t, server)
	server.AddSpace("OPS")
	handbook := server.AddPage("DOCS", "Team Handbook", "page", homeID)
	store.SetManifestPage(handbook.ID)

	// A path in the same shard as a.md, which is where the writes collided.
	other := ""
	for i := 0; other == "" || manifest.ShardFor(other) != manifest.ShardFor("a.md"); i++ {
		other = fmt.Sprintf("b%d.md", i)
	}

	require.NoError(t, store.Record(ctx, "DOCS", "a.md", "1", "A", ""))
	err := store.Record(ctx, "OPS", other, "2", "B", "")
	require.Error(t, err, "a second space on the same page is refused")
	assert.Contains(t, err.Error(), "--manifest-page")
	assert.Contains(t, err.Error(), `"DOCS"`)
	assert.Contains(t, err.Error(), `"OPS"`)
	require.NoError(t, store.Save(ctx))

	next := newStoreOn(t, server)
	next.SetManifestPage(handbook.ID)
	entry, ok, err := next.Lookup(ctx, "DOCS", "a.md")
	require.NoError(t, err)
	require.True(t, ok, "the first space's mapping is kept")
	assert.Equal(t, "1", entry.PageID)
}

// TestManifestPageByTitleKeepsSpacesApart: a title is looked up in each space,
// so two spaces in one run find a page each and keep a manifest each.
func TestManifestPageByTitleKeepsSpacesApart(t *testing.T) {
	ctx := t.Context()
	store, server := newStore(t)
	homeID := docsWithHomepage(t, server)
	server.AddSpace("OPS")
	docs := server.AddPage("DOCS", "Manifest", "page", homeID)
	ops := server.AddPage("OPS", "Manifest", "page", "")
	store.SetManifestPage("Manifest")

	require.NoError(t, store.Record(ctx, "DOCS", "a.md", "1", "A", ""))
	require.NoError(t, store.Record(ctx, "OPS", "b.md", "2", "B", ""))
	require.NoError(t, store.Save(ctx))

	assert.NotNil(t, shardOf(server, docs.ID, "a.md"))
	assert.NotNil(t, shardOf(server, ops.ID, "b.md"))
}

// TestManifestPageMustExist: a page that cannot be found is refused rather
// than the mapping being quietly kept somewhere else.
func TestManifestPageMustExist(t *testing.T) {
	ctx := t.Context()
	store, server := newStore(t)
	docsWithHomepage(t, server)
	store.SetManifestPage("Nowhere")

	err := store.Record(ctx, "DOCS", "a.md", "1", "T", "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "--manifest-page")
	assert.Contains(t, err.Error(), "Nowhere")

	var missing *manifest.MissingPageError
	require.ErrorAs(t, err, &missing, "a caller can tell a missing page from a failed lookup")
	assert.Equal(t, manifest.MissingPageError{Page: "Nowhere", Space: "DOCS"}, *missing)
}

// TestManifestPageOptionalMissing: under SetManifestPageOptional a missing
// manifest page leaves the space untracked instead of failing. It starts from
// an empty manifest, reports no orphans, and Save writes nothing anywhere.
func TestManifestPageOptionalMissing(t *testing.T) {
	ctx := t.Context()
	store, server := newStore(t)
	homeID := docsWithHomepage(t, server)
	store.SetManifestPage("Nowhere")
	store.SetManifestPageOptional(true)

	assert.False(t, store.Untracked("DOCS"), "not loaded yet")
	_, ok, err := store.Lookup(ctx, "DOCS", "a.md")
	require.NoError(t, err)
	assert.False(t, ok)
	assert.True(t, store.Untracked("DOCS"))

	require.NoError(t, store.Record(ctx, "DOCS", "a.md", "1", "A", ""))
	assert.Empty(t, store.Orphans("DOCS"))
	assert.Empty(t, store.OrphanEntries("DOCS"))

	server.ResetRequests()
	require.NoError(t, store.Save(ctx))
	require.NoError(t, store.Save(ctx))
	assert.Equal(t, 0, server.CountRequests("POST", ""), "nothing is written")
	assert.Equal(t, 0, server.CountRequests("PUT", ""), "nothing is written")
	assert.Nil(t, shardOf(server, spaceID(t, server, "DOCS"), "a.md"), "not on the space")
	assert.Nil(t, shardOf(server, homeID, "a.md"), "nor on the homepage")

	assert.Equal(t, []string{"DOCS"}, store.UntrackedSpaces())
}

// TestManifestPageCreateAtSave: under MissingPageCreate a missing manifest page
// is created by Save, not by the read that found it missing, at the top level
// of the space, and what the run recorded is saved on it.
func TestManifestPageCreateAtSave(t *testing.T) {
	ctx := t.Context()
	store, server := newStore(t)
	docsWithHomepage(t, server)
	store.SetManifestPage("Team <Handbook> & Co")
	store.SetMissingPage(manifest.MissingPageCreate)

	require.NoError(t, store.Record(ctx, "DOCS", "a.md", "1", "A", ""))
	assert.False(t, store.Untracked("DOCS"))
	assert.Empty(t, store.HoldingPage("DOCS"))
	assert.Equal(t, 0, server.CountRequests("POST", "/content"), "nothing is created before Save")

	require.NoError(t, store.Save(ctx))
	require.NoError(t, store.Save(ctx))

	pageID := store.HoldingPage("DOCS")
	require.NotEmpty(t, pageID)
	page := server.Page(pageID)
	assert.Equal(t, "Team <Handbook> & Co", page.Title)
	assert.Empty(t, page.ParentID)
	assert.Contains(t, page.Body, "page manifest of space DOCS")
	assert.NotNil(t, shardOf(server, pageID, "a.md"))
	assert.Empty(t, store.UntrackedSpaces())

	next := newStoreOn(t, server)
	next.SetManifestPage("Team <Handbook> & Co")
	next.SetMissingPage(manifest.MissingPageCreate)
	entry, ok, err := next.Lookup(ctx, "DOCS", "a.md")
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, "1", entry.PageID)
	assert.Equal(t, pageID, next.HoldingPage("DOCS"), "found, not created again")
}

// TestManifestPageCreatePublishedByTheRun: a page of the title the run
// published itself is kept, not created beside.
func TestManifestPageCreatePublishedByTheRun(t *testing.T) {
	ctx := t.Context()
	store, server := newStore(t)
	homeID := docsWithHomepage(t, server)
	store.SetManifestPage("Team Handbook")
	store.SetMissingPage(manifest.MissingPageCreate)

	require.NoError(t, store.Record(ctx, "DOCS", "a.md", "1", "A", ""))
	published := server.AddPage("DOCS", "Team Handbook", "page", homeID)
	require.NoError(t, store.Save(ctx))

	assert.Equal(t, published.ID, store.HoldingPage("DOCS"))
	assert.NotNil(t, shardOf(server, published.ID, "a.md"))
}

// TestManifestPageCreateRefusedTitle: a create refused because the title is
// taken -- another run made the page between the lookup and the create --
// keeps the manifest on the page that took it.
func TestManifestPageCreateRefusedTitle(t *testing.T) {
	ctx := t.Context()
	store, server := newStore(t)
	docsWithHomepage(t, server)
	store.SetManifestPage("Team Handbook")
	store.SetMissingPage(manifest.MissingPageCreate)

	var other string
	server.SetFail(func(r *http.Request) (int, string, bool) {
		if other == "" && r.Method == http.MethodPost && strings.TrimSuffix(r.URL.Path, "/") == "/rest/api/content" {
			other = server.AddPage("DOCS", "Team Handbook", "page", "").ID
		}
		return 0, "", false
	})

	require.NoError(t, store.Record(ctx, "DOCS", "a.md", "1", "A", ""))
	require.NoError(t, store.Save(ctx))

	require.NotEmpty(t, other)
	assert.Equal(t, other, store.HoldingPage("DOCS"))
	assert.NotNil(t, shardOf(server, other, "a.md"))
}

// TestManifestPageCreateGateway is the v2 path a connection through the API
// gateway takes: v2 puts a page given no parent under the space homepage, so
// the create asks for the top level, and a create refused because another run
// took the title keeps the manifest on that run's page.
func TestManifestPageCreateGateway(t *testing.T) {
	for _, race := range []bool{false, true} {
		t.Run(fmt.Sprintf("race=%v", race), func(t *testing.T) {
			ctx := t.Context()
			server := confluencetest.New(t)
			docsWithHomepage(t, server)
			var other string
			server.SetFail(func(r *http.Request) (int, string, bool) {
				if strings.Contains(r.URL.Path, "/rest/api/") {
					return http.StatusUnauthorized, `{"code":401,"message":"Unauthorized; scope does not match"}`, true
				}
				if race && other == "" && r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/api/v2/pages") {
					other = server.AddPage("DOCS", "Team Handbook", "page", "").ID
				}
				return 0, "", false
			})
			store := manifest.NewStore(confluence.NewAPI(server.URL+"/ex/confluence/cloud-id",
				confluence.Options{Username: "user", Password: "token"}))
			store.SetRunFiles("*.md", nil)
			store.SetManifestPage("Team Handbook")
			store.SetMissingPage(manifest.MissingPageCreate)

			require.NoError(t, store.Record(ctx, "DOCS", "a.md", "1", "A", ""))
			require.NoError(t, store.Save(ctx))

			pageID := store.HoldingPage("DOCS")
			require.NotEmpty(t, pageID)
			assert.Empty(t, server.Page(pageID).ParentID)
			if race {
				assert.Equal(t, other, pageID)
			}
			assert.NotNil(t, shardOf(server, pageID, "a.md"))
		})
	}
}

// TestManifestPageCreateForbidden: a create Confluence refuses is an error of
// Save that names the page and keeps the refusal, and nothing is written.
func TestManifestPageCreateForbidden(t *testing.T) {
	ctx := t.Context()
	store, server := newStore(t)
	docsWithHomepage(t, server)
	store.SetManifestPage("Team Handbook")
	store.SetMissingPage(manifest.MissingPageCreate)
	server.SetFail(func(r *http.Request) (int, string, bool) {
		if r.Method == http.MethodPost && strings.TrimSuffix(r.URL.Path, "/") == "/rest/api/content" {
			return http.StatusForbidden, `{"statusCode":403,"message":"Not permitted to create a page"}`, true
		}
		return 0, "", false
	})

	require.NoError(t, store.Record(ctx, "DOCS", "a.md", "1", "A", ""))
	err := store.Save(ctx)
	require.ErrorIs(t, err, confluence.ErrForbidden)
	assert.ErrorContains(t, err, `unable to create the manifest page "Team Handbook" in space "DOCS"`)
	assert.ErrorContains(t, err, "Not permitted to create a page")
	assert.Empty(t, store.HoldingPage("DOCS"))
}

// TestManifestPageCreateEachSpace: each space whose manifest page is missing
// gets a page of its own, in that space, and one the run only read from gets
// none.
func TestManifestPageCreateEachSpace(t *testing.T) {
	ctx := t.Context()
	store, server := newStore(t)
	for _, key := range []string{"DOCS", "OPS", "READ"} {
		home := server.AddPage(key, "Home", "page", "")
		server.SetHomepage(key, home.ID)
	}
	store.SetManifestPage("Team Handbook")
	store.SetMissingPage(manifest.MissingPageCreate)

	require.NoError(t, store.Record(ctx, "DOCS", "a.md", "1", "A", ""))
	require.NoError(t, store.Record(ctx, "OPS", "b.md", "2", "B", ""))
	_, _, err := store.Lookup(ctx, "READ", "c.md")
	require.NoError(t, err)
	require.NoError(t, store.Save(ctx))

	for key, path := range map[string]string{"DOCS": "a.md", "OPS": "b.md"} {
		pageID := store.HoldingPage(key)
		require.NotEmpty(t, pageID, key)
		created := server.Page(pageID)
		assert.Equal(t, key, created.SpaceKey)
		assert.Equal(t, "Team Handbook", created.Title)
		assert.NotNil(t, shardOf(server, pageID, path), key)
	}
	assert.NotEqual(t, store.HoldingPage("DOCS"), store.HoldingPage("OPS"))
	assert.Empty(t, store.HoldingPage("READ"))
}

// TestManifestPageCreateNothingRecorded: a run that recorded nothing has no
// mapping to keep, and no page is created for it.
func TestManifestPageCreateNothingRecorded(t *testing.T) {
	ctx := t.Context()
	store, server := newStore(t)
	docsWithHomepage(t, server)
	store.SetManifestPage("Team Handbook")
	store.SetMissingPage(manifest.MissingPageCreate)

	_, ok, err := store.Lookup(ctx, "DOCS", "a.md")
	require.NoError(t, err)
	require.False(t, ok)
	require.NoError(t, store.Save(ctx))
	assert.Equal(t, 0, server.CountRequests("POST", ""))
	assert.Empty(t, store.HoldingPage("DOCS"))
}

// TestManifestPageCreateReadOnly: a read-only store creates nothing, and
// tracks the space from the empty manifest the page would hold.
func TestManifestPageCreateReadOnly(t *testing.T) {
	ctx := t.Context()
	server := confluencetest.New(t)
	docsWithHomepage(t, server)
	store := newReadOnlyStoreOn(t, server)
	store.SetManifestPage("Team Handbook")
	store.SetMissingPage(manifest.MissingPageCreate)

	server.ResetRequests()
	require.NoError(t, store.Record(ctx, "DOCS", "a.md", "1", "A", ""))
	require.NoError(t, store.Save(ctx))
	assert.False(t, store.Untracked("DOCS"))
	assert.Empty(t, store.UntrackedSpaces())
	assert.Equal(t, 0, server.CountRequests("POST", ""))
	assert.Equal(t, 0, server.CountRequests("PUT", ""))
}

// TestManifestPageCreateNotByID: an id cannot be given to a new page, so a
// missing page named by one is still a *MissingPageError.
func TestManifestPageCreateNotByID(t *testing.T) {
	ctx := t.Context()
	store, server := newStore(t)
	docsWithHomepage(t, server)
	store.SetManifestPage("999999")
	store.SetMissingPage(manifest.MissingPageCreate)

	_, _, err := store.Lookup(ctx, "DOCS", "a.md")
	var missing *manifest.MissingPageError
	require.ErrorAs(t, err, &missing)
	assert.NotContains(t, err.Error(), "--manifest-page-create")
	assert.Equal(t, 0, server.CountRequests("POST", ""))
}

// TestManifestPageOptionalPublishedLate: a run may publish the manifest page
// itself after the documents under it. The space ran untracked, from an empty
// manifest, which is what a tracked run would have started from, so what it
// recorded is saved on the page once it exists.
func TestManifestPageOptionalPublishedLate(t *testing.T) {
	ctx := t.Context()
	server := confluencetest.New(t)
	api := confluence.NewAPI(server.URL, confluence.Options{Username: "user", Password: "token"})
	store := manifest.NewStore(api)
	store.SetRunFiles("*.md", nil)
	docsWithHomepage(t, server)
	store.SetManifestPage("Team Handbook")
	store.SetManifestPageOptional(true)

	require.NoError(t, store.Record(ctx, "DOCS", "a.md", "1", "A", ""))
	require.True(t, store.Untracked("DOCS"))

	// Published by the run, through the API the store reads with.
	handbook, err := api.CreatePage(ctx, "DOCS", confluence.ContentPage, nil, "Team Handbook", "")
	require.NoError(t, err)
	require.NoError(t, store.Save(ctx))

	assert.NotNil(t, shardOf(server, handbook.ID, "a.md"), "saved on the page the run published")
	assert.False(t, store.Untracked("DOCS"))
	assert.Empty(t, store.UntrackedSpaces())

	next := newStoreOn(t, server)
	next.SetManifestPage("Team Handbook")
	entry, ok, err := next.Lookup(ctx, "DOCS", "a.md")
	require.NoError(t, err)
	require.True(t, ok, "the next run is tracked")
	assert.Equal(t, "1", entry.PageID)
}

// TestManifestPageOptionalOnlyExcusesAMissingPage: a lookup that fails is
// still an error; only a page that is not there runs untracked.
func TestManifestPageOptionalOnlyExcusesAMissingPage(t *testing.T) {
	ctx := t.Context()
	store, server := newStore(t)
	docsWithHomepage(t, server)
	store.SetManifestPage("Team Handbook")
	store.SetManifestPageOptional(true)
	server.SetFail(func(r *http.Request) (int, string, bool) {
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/rest/api/content/") {
			return http.StatusForbidden, `{"message":"not permitted"}`, true
		}
		return 0, "", false
	})

	_, _, err := store.Lookup(ctx, "DOCS", "a.md")
	require.Error(t, err)
	assert.False(t, store.Untracked("DOCS"))
}

// TestManifestPageOnServer: the same choice on Server and Data Center moves the
// mapping off the homepage, through the v1 endpoint that is all they have.
func TestManifestPageOnServer(t *testing.T) {
	ctx := t.Context()
	store, server, api := serverInstance(t)
	homeID := docsWithHomepage(t, server)
	handbook := server.AddPage("DOCS", "Team Handbook", "page", homeID)
	require.False(t, mustCloud(t, api))
	store.SetManifestPage("Team Handbook")

	require.NoError(t, store.Record(ctx, "DOCS", "a.md", "1", "T", ""))
	require.NoError(t, store.Save(ctx))

	assert.NotNil(t, shardOf(server, handbook.ID, "a.md"), "the manifest lives on the page named")
	assert.Nil(t, shardOf(server, homeID, "a.md"), "and not on the homepage")
	assert.Equal(t, 1, server.CountRequests("GET", "/rest/api/content/"+handbook.ID+"/property"),
		"read through v1, which is all Server has")
}

// TestPrefixKeepsTwoProjectsApart is issue #1016: two projects publishing into
// one space each keep a manifest of their own, and neither reads the other's
// entries nor reports the other's files as gone.
func TestPrefixKeepsTwoProjectsApart(t *testing.T) {
	ctx := t.Context()
	server := confluencetest.New(t)
	docsWithHomepage(t, server)
	id := spaceID(t, server, "DOCS")

	api := manifest.NewStore(confluence.NewAPI(server.URL, confluence.Options{Username: "user", Password: "token"}))
	require.NoError(t, api.SetPropertyKeyPrefix("mark.manifest.api"))
	api.SetRunFiles("api/*.md", []string{"api/a.md"})
	require.NoError(t, api.Record(ctx, "DOCS", "api/a.md", "1", "A", ""))
	require.NoError(t, api.RecordFolder(ctx, "DOCS", "API Folder", "f1"))
	require.NoError(t, api.Save(ctx))

	sdk := manifest.NewStore(confluence.NewAPI(server.URL, confluence.Options{Username: "user", Password: "token"}))
	require.NoError(t, sdk.SetPropertyKeyPrefix("mark.manifest.sdk"))
	sdk.SetRunFiles("sdk/*.md", []string{"sdk/b.md"})
	require.NoError(t, sdk.Record(ctx, "DOCS", "sdk/b.md", "2", "B", ""))
	require.NoError(t, sdk.Save(ctx))

	// Each under its own keys.
	assert.NotNil(t, server.SpaceProperty(id, manifest.PropertyKeyFor("mark.manifest.api", manifest.ShardFor("api/a.md"))))
	assert.NotNil(t, server.SpaceProperty(id, manifest.FolderPropertyKeyFor("mark.manifest.api")))
	assert.NotNil(t, server.SpaceProperty(id, manifest.PropertyKeyFor("mark.manifest.sdk", manifest.ShardFor("sdk/b.md"))))
	assert.Nil(t, server.SpaceProperty(id, manifest.PropertyKey(manifest.ShardFor("api/a.md"))),
		"nothing under the default prefix")

	// The SDK's next run knows nothing of the API's files.
	next := manifest.NewStore(confluence.NewAPI(server.URL, confluence.Options{Username: "user", Password: "token"}))
	require.NoError(t, next.SetPropertyKeyPrefix("mark.manifest.sdk"))
	next.SetRunFiles("sdk/*.md", []string{"sdk/b.md"})
	_, ok, err := next.Lookup(ctx, "DOCS", "api/a.md")
	require.NoError(t, err)
	assert.False(t, ok, "the API project's entry is not the SDK project's to see")
	_, ok, err = next.Lookup(ctx, "DOCS", "sdk/b.md")
	require.NoError(t, err)
	assert.True(t, ok)
	assert.Empty(t, next.Orphans("DOCS"), "and its files are not the SDK project's to report")
}

// TestPrefixIsValidated: a prefix that could not name a property is refused
// before anything is read, and an empty one means the default.
func TestPrefixIsValidated(t *testing.T) {
	store, _ := newStore(t)

	for _, bad := range []string{"has space", "trailing.", ".leading", "a..b", "semi;colon"} {
		assert.Error(t, store.SetPropertyKeyPrefix(bad), bad)
	}
	for _, good := range []string{"mark.manifest", "team-docs", "api_v2.manifest", "x"} {
		assert.NoError(t, store.SetPropertyKeyPrefix(good), good)
	}

	require.NoError(t, store.SetPropertyKeyPrefix(""), "empty means the default")
}

// TestNormalizePropertyKeyPrefix: what a caller checks up front is what the
// Store will use.
func TestNormalizePropertyKeyPrefix(t *testing.T) {
	for given, want := range map[string]string{
		"":            manifest.PropertyKeyPrefix,
		"  ":          manifest.PropertyKeyPrefix,
		" team.docs ": "team.docs",
	} {
		got, err := manifest.NormalizePropertyKeyPrefix(given)
		require.NoError(t, err, given)
		assert.Equal(t, want, got, given)
	}

	_, err := manifest.NormalizePropertyKeyPrefix("has space")
	assert.EqualError(t, err, manifest.ValidatePropertyKeyPrefix("has space").Error())
}

// captureLog sends the package logger to a buffer for the rest of the test.
func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var logged bytes.Buffer
	restore := log.Logger
	log.Logger = zerolog.New(&logged)
	t.Cleanup(func() { log.Logger = restore })
	return &logged
}

// runStore is the store of a later run of "*.md" publishing exactly files.
func runStore(t *testing.T, server *confluencetest.Server, files ...string) *manifest.Store {
	t.Helper()
	store := manifest.NewStore(confluence.NewAPI(server.URL, confluence.Options{Username: "user", Password: "token"}))
	store.SetRunFiles("*.md", files)
	return store
}

// TestRecordFollowsAMovedDocument: a path recorded under this run's pattern
// and absent from it, whose page another path now publishes to, is that
// document moved. Its entry goes, the move is said, and the version
// --no-overwrite compares against comes along to the new path rather than
// starting again from nothing.
func TestRecordFollowsAMovedDocument(t *testing.T) {
	ctx := t.Context()
	store, server := newStore(t)
	server.AddSpace("DOCS")
	require.NoError(t, store.Record(ctx, "DOCS", "doc.md", "1", "Doc", "h"))
	require.NoError(t, store.RecordVersion(ctx, "DOCS", "doc.md", 7))
	require.NoError(t, store.Save(ctx))

	logged := captureLog(t)
	next := runStore(t, server, "sub/doc.md")
	require.NoError(t, next.Record(ctx, "DOCS", "sub/doc.md", "1", "Doc", "h"))

	assert.Contains(t, logged.String(), "doc.md moved to sub/doc.md; page 1 follows it")
	assert.NotContains(t, logged.String(), "both publish")

	entry, ok, err := next.Lookup(ctx, "DOCS", "sub/doc.md")
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, int64(7), entry.Version, "the moved document keeps its version baseline")
	assert.Empty(t, next.Orphans("DOCS"))

	require.NoError(t, next.Save(ctx))
	assert.Equal(t, map[string]string{"sub/doc.md": "1"}, manifestPages(t, server, spaceID(t, server, "DOCS")),
		"the path it moved from is dropped")

	// The page is the new path's now: a third document claiming it is in
	// conflict with that one, not with the path that is gone.
	logged.Reset()
	require.NoError(t, next.Record(ctx, "DOCS", "other.md", "1", "Other", "o"))
	assert.Contains(t, logged.String(), "other.md and sub/doc.md both publish to page 1")
}

// TestLookupMovedAnswersForTheMovingRun: before Record carries a moved
// document's entry across, its new path has none, and what the manifest knows
// about the page is in the entry of the path it moved from. Nothing is
// answered for a page whose owner the run still publishes.
func TestLookupMovedAnswersForTheMovingRun(t *testing.T) {
	ctx := t.Context()
	store, server := newStore(t)
	server.AddSpace("DOCS")
	require.NoError(t, store.Record(ctx, "DOCS", "doc.md", "1", "Doc", "h"))
	require.NoError(t, store.RecordVersion(ctx, "DOCS", "doc.md", 7))
	require.NoError(t, store.Save(ctx))

	next := runStore(t, server, "sub/doc.md")
	entry, ok, err := next.LookupMoved(ctx, "DOCS", "sub/doc.md", "1")
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, int64(7), entry.Version)

	_, ok, err = next.LookupMoved(ctx, "DOCS", "sub/doc.md", "2")
	require.NoError(t, err)
	assert.False(t, ok, "a page nobody recorded has no previous owner")

	stays := runStore(t, server, "doc.md", "sub/doc.md")
	_, ok, err = stays.LookupMoved(ctx, "DOCS", "sub/doc.md", "1")
	require.NoError(t, err)
	assert.False(t, ok, "an owner this run publishes has not moved")
}

// TestRecordDoesNotFollowAnotherPatternsDocument: a path recorded by another
// --files pattern is not this run's to call gone, so a second document
// publishing to its page is a conflict, warned about, and the entry stays.
func TestRecordDoesNotFollowAnotherPatternsDocument(t *testing.T) {
	ctx := t.Context()
	server := confluencetest.New(t)
	server.AddSpace("DOCS")
	other := manifest.NewStore(confluence.NewAPI(server.URL, confluence.Options{Username: "user", Password: "token"}))
	other.SetRunFiles("other/*.md", []string{"other/doc.md"})
	require.NoError(t, other.Record(ctx, "DOCS", "other/doc.md", "1", "Doc", "h"))
	require.NoError(t, other.RecordVersion(ctx, "DOCS", "other/doc.md", 7))
	require.NoError(t, other.Save(ctx))

	logged := captureLog(t)
	next := runStore(t, server, "doc.md")
	require.NoError(t, next.Record(ctx, "DOCS", "doc.md", "1", "Doc", "h"))

	assert.Contains(t, logged.String(), "doc.md and other/doc.md both publish to page 1")
	assert.NotContains(t, logged.String(), "moved")

	entry, ok, err := next.Lookup(ctx, "DOCS", "doc.md")
	require.NoError(t, err)
	require.True(t, ok)
	assert.Zero(t, entry.Version, "a version belongs to the path that wrote it")

	require.NoError(t, next.Save(ctx))
	assert.Equal(t, map[string]string{"other/doc.md": "1", "doc.md": "1"},
		manifestPages(t, server, spaceID(t, server, "DOCS")))
}

// TestRecordUpdatesTheOwnerOfAnUnchangedEntry: a path whose entry is already
// exactly right returns early, and the page it took over from a moved owner
// must still be its own afterwards rather than the deleted path's.
//
// Two entries for one page are loaded in shard order, the later shard's path
// becoming the owner, so the moved path is chosen to sit in a later shard than
// the one that stays.
func TestRecordUpdatesTheOwnerOfAnUnchangedEntry(t *testing.T) {
	ctx := t.Context()
	const current = "sub/doc.md"
	gone := ""
	for i := range 100 {
		candidate := fmt.Sprintf("doc%d.md", i)
		if manifest.ShardFor(candidate) > manifest.ShardFor(current) {
			gone = candidate
			break
		}
	}
	require.NotEmpty(t, gone, "no path found in a later shard than %s", current)

	// Both published by one run, so neither is taken for the other moved.
	server := confluencetest.New(t)
	server.AddSpace("DOCS")
	store := runStore(t, server, current, gone)
	require.NoError(t, store.Record(ctx, "DOCS", current, "1", "Doc", "h"))
	require.NoError(t, store.Record(ctx, "DOCS", gone, "1", "Doc", "h"))
	require.NoError(t, store.Save(ctx))

	logged := captureLog(t)
	next := runStore(t, server, current, "other.md")
	require.NoError(t, next.Record(ctx, "DOCS", current, "1", "Doc", "h"))
	assert.Contains(t, logged.String(), gone+" moved to "+current)

	logged.Reset()
	require.NoError(t, next.Record(ctx, "DOCS", "other.md", "1", "Other", "o"))
	assert.Contains(t, logged.String(), "other.md and "+current+" both publish to page 1",
		"the conflict is with the path that publishes the page, not the one that moved away")
}

// TestOrphansForgetStaleEntriesForAClaimedPage: a page this run published is
// the publishing document's, so no other entry for it is offered as an
// orphan -- and one whose path is gone from the run is forgotten, rather than
// lingering to be matched by its fingerprint or title on every run after.
func TestOrphansForgetStaleEntriesForAClaimedPage(t *testing.T) {
	ctx := t.Context()
	// Both published by one run, so neither is taken for the other moved.
	server := confluencetest.New(t)
	server.AddSpace("DOCS")
	store := runStore(t, server, "a.md", "b.md", "kept.md")
	require.NoError(t, store.Record(ctx, "DOCS", "a.md", "1", "Doc", "h"))
	require.NoError(t, store.Record(ctx, "DOCS", "b.md", "1", "Doc", "h"))
	require.NoError(t, store.Record(ctx, "DOCS", "kept.md", "2", "Kept", "k"))
	require.NoError(t, store.Save(ctx))

	// a.md and b.md are both gone; c.md publishes their page. Only one of
	// them is the page's owner and so followed as a move; the other is stale.
	next := runStore(t, server, "c.md", "kept.md")
	require.NoError(t, next.Record(ctx, "DOCS", "c.md", "1", "Doc", "h"))
	require.NoError(t, next.Record(ctx, "DOCS", "kept.md", "2", "Kept", "k"))

	assert.Empty(t, next.Orphans("DOCS"), "a page this run published is never an orphan")

	require.NoError(t, next.Save(ctx))
	assert.Equal(t, map[string]string{"c.md": "1", "kept.md": "2"},
		manifestPages(t, server, spaceID(t, server, "DOCS")),
		"the stale entry is forgotten, not kept forever")
}

// TestOrphansKeepAnUnseenPathThisRunPublishes: a path the run publishes that
// was not seen failed before it was recorded. Its page being claimed by
// another document says nothing about the file being gone, so it is neither
// offered as an orphan nor forgotten.
func TestOrphansKeepAnUnseenPathThisRunPublishes(t *testing.T) {
	ctx := t.Context()
	store, server := newStore(t)
	server.AddSpace("DOCS")
	require.NoError(t, store.Record(ctx, "DOCS", "a.md", "1", "Doc", "h"))
	require.NoError(t, store.Save(ctx))

	next := runStore(t, server, "a.md", "c.md")
	require.NoError(t, next.Record(ctx, "DOCS", "c.md", "1", "Doc", "h"))

	assert.Empty(t, next.Orphans("DOCS"))

	require.NoError(t, next.Save(ctx))
	assert.Equal(t, map[string]string{"a.md": "1", "c.md": "1"},
		manifestPages(t, server, spaceID(t, server, "DOCS")))
}

// TestRecordDoesNotFollowAPathThisRunRecorded: a directory's page is recorded
// under a key that is never among the run's files, so only having been seen
// says that it is not gone. A document landing on a directory page recorded
// earlier in the same run is a conflict to report, not the directory moved,
// and the directory keeps its entry.
func TestRecordDoesNotFollowAPathThisRunRecorded(t *testing.T) {
	ctx := t.Context()
	server := confluencetest.New(t)
	server.AddSpace("DOCS")
	store := runStore(t, server, "doc.md")

	logged := captureLog(t)
	require.NoError(t, store.Record(ctx, "DOCS", "dir", "1", "Dir", "d"))
	require.NoError(t, store.Record(ctx, "DOCS", "doc.md", "1", "Doc", "h"))

	assert.Contains(t, logged.String(), "dir and doc.md both publish to page 1")
	assert.NotContains(t, logged.String(), "moved")

	require.NoError(t, store.Save(ctx))
	assert.Equal(t, map[string]string{"dir": "1", "doc.md": "1"},
		manifestPages(t, server, spaceID(t, server, "DOCS")),
		"the directory's entry is kept")
}

// TestPartialRecordHintsAtTheMissingPath: a partial run that cannot follow a
// move because it does not name the old path says to name it -- unless the old
// entry has no pattern, which naming it would not change.
func TestPartialRecordHintsAtTheMissingPath(t *testing.T) {
	ctx := t.Context()
	server := confluencetest.New(t)
	server.AddSpace("DOCS")
	api := confluence.NewAPI(server.URL, confluence.Options{Username: "user", Password: "token"})

	legacy := manifest.NewStore(api)
	require.NoError(t, legacy.Record(ctx, "DOCS", "old.md", "1", "Old", "o"))
	first := runStore(t, server, "doc.md")
	require.NoError(t, first.Record(ctx, "DOCS", "doc.md", "2", "Doc", "h"))
	require.NoError(t, legacy.Save(ctx))
	require.NoError(t, first.Save(ctx))

	logged := captureLog(t)
	partial := manifest.NewStore(api)
	partial.SetPartial(true)
	partial.SetRunFiles("{new,moved}.md", []string{"new.md", "moved.md"})
	require.NoError(t, partial.Record(ctx, "DOCS", "moved.md", "2", "Doc", "h"))
	assert.Contains(t, logged.String(), "if doc.md moved to moved.md, name both paths")

	logged.Reset()
	require.NoError(t, partial.Record(ctx, "DOCS", "new.md", "1", "Old", "o"))
	assert.Contains(t, logged.String(), "new.md and old.md both publish to page 1")
	assert.NotContains(t, logged.String(), "name both paths")
}

// TestRecordDoesNotFollowAnEntryWithNoPattern: an entry recorded before
// patterns were has no scope to be absent from, so a run with no pattern of
// its own must not read the two empty patterns as a match and take the entry
// for a moved document.
func TestRecordDoesNotFollowAnEntryWithNoPattern(t *testing.T) {
	ctx := t.Context()
	server := confluencetest.New(t)
	server.AddSpace("DOCS")
	legacy := manifest.NewStore(confluence.NewAPI(server.URL, confluence.Options{Username: "user", Password: "token"}))
	require.NoError(t, legacy.Record(ctx, "DOCS", "doc.md", "1", "Doc", "h"))
	require.NoError(t, legacy.Save(ctx))

	logged := captureLog(t)
	next := manifest.NewStore(confluence.NewAPI(server.URL, confluence.Options{Username: "user", Password: "token"}))
	_, ok, err := next.LookupMoved(ctx, "DOCS", "sub/doc.md", "1")
	require.NoError(t, err)
	assert.False(t, ok, "an entry with no pattern has not moved")

	require.NoError(t, next.Record(ctx, "DOCS", "sub/doc.md", "1", "Doc", "h"))
	assert.Contains(t, logged.String(), "doc.md and sub/doc.md both publish to page 1")
	assert.NotContains(t, logged.String(), "moved")

	require.NoError(t, next.Save(ctx))
	assert.Equal(t, map[string]string{"doc.md": "1", "sub/doc.md": "1"},
		manifestPages(t, server, spaceID(t, server, "DOCS")),
		"the legacy entry is kept")
}

// mustCloud is api.Cloud for a target that has to be identified.
func mustCloud(t *testing.T, api *confluence.API) bool {
	t.Helper()

	cloud, err := api.Cloud(context.Background())
	require.NoError(t, err)

	return cloud
}

// TestRecordWarnsBothDocumentsOfASharedPage: two documents recorded for one
// page are each told so, through the collector the caller gives for its key,
// once in the run and in one wording, even when one of them is recorded again,
// as a deferred republish records it.
func TestRecordWarnsBothDocumentsOfASharedPage(t *testing.T) {
	ctx := context.Background()
	store, server := newStore(t)
	server.AddSpace("DOCS")

	collectors := map[string]*report.Warnings{}
	store.SetWarningsFor(func(key string) *report.Warnings {
		if collectors[key] == nil {
			collectors[key] = report.NewWarnings(key)
		}

		return collectors[key]
	})

	require.NoError(t, store.Record(ctx, "DOCS", "b.md", "1", "A", "b"))
	require.NoError(t, store.Record(ctx, "DOCS", "a.md", "1", "A", "a"))
	collectors["b.md"].Reread()
	require.NoError(t, store.Record(ctx, "DOCS", "b.md", "1", "A", "b"))

	for _, key := range []string{"a.md", "b.md"} {
		require.Contains(t, collectors, key)
		list := collectors[key].List()
		require.Len(t, list, 1, key)
		assert.Equal(t, report.WarningSharedPage, list[0].Kind)
		assert.Equal(t, key, list[0].File)
		assert.Contains(t, list[0].Message, "a.md and b.md both publish to page 1")
	}
}

// TestManifestPageOptionalByIDOnlyExcusesAMissingPage: a manifest page given
// by id that cannot be read is an error, not a missing page; one that is gone
// runs untracked.
func TestManifestPageOptionalByIDOnlyExcusesAMissingPage(t *testing.T) {
	ctx := t.Context()
	store, server := newStore(t)
	homeID := docsWithHomepage(t, server)
	handbook := server.AddPage("DOCS", "Team Handbook", "page", homeID)
	store.SetManifestPage(handbook.ID)
	store.SetManifestPageOptional(true)
	server.SetFail(func(r *http.Request) (int, string, bool) {
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/rest/api/content/"+handbook.ID) {
			return http.StatusForbidden, `{"message":"not permitted"}`, true
		}
		return 0, "", false
	})

	_, _, err := store.Lookup(ctx, "DOCS", "a.md")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not permitted")
	assert.False(t, store.Untracked("DOCS"))

	gone := newStoreOn(t, server)
	gone.SetManifestPage("999999")
	gone.SetManifestPageOptional(true)
	_, _, err = gone.Lookup(ctx, "DOCS", "a.md")
	require.NoError(t, err)
	assert.True(t, gone.Untracked("DOCS"))
}

// TestManifestPageOptionalLatePageWithAManifest: a manifest page that turns
// up by Save already holding a mapping another run kept is left as it is. The
// mapping this run built from an empty start is not merged into it.
func TestManifestPageOptionalLatePageWithAManifest(t *testing.T) {
	ctx := t.Context()
	server := confluencetest.New(t)
	api := confluence.NewAPI(server.URL, confluence.Options{Username: "user", Password: "token"})
	store := manifest.NewStore(api)
	store.SetRunFiles("*.md", nil)
	docsWithHomepage(t, server)
	store.SetManifestPage("Team Handbook")
	store.SetManifestPageOptional(true)

	require.NoError(t, store.Record(ctx, "DOCS", "a.md", "1", "A", ""))

	handbook, err := api.CreatePage(ctx, "DOCS", confluence.ContentPage, nil, "Team Handbook", "")
	require.NoError(t, err)
	theirs := manifest.PropertyKey((manifest.ShardFor("a.md") + 1) % manifest.ShardCount)
	server.SetSpaceProperty(handbook.ID, theirs, []byte(`{"version":1,"pages":{"b.md":{"pageId":"2"}}}`))

	require.NoError(t, store.Save(ctx))

	assert.Nil(t, shardOf(server, handbook.ID, "a.md"), "nothing is added to the other run's manifest")
	assert.JSONEq(t, `{"version":1,"pages":{"b.md":{"pageId":"2"}}}`, string(server.SpaceProperty(handbook.ID, theirs).Value))
	assert.Equal(t, []string{"DOCS"}, store.UntrackedSpaces())

	server.ResetRequests()
	require.NoError(t, store.Save(ctx))
	assert.Empty(t, server.Requests(), "the save on the way out of a run does not look again")
}

// TestManifestPageOptionalLateLookupFailureSavesOtherSpaces: a space whose
// manifest page cannot be read at Save keeps no other space from being saved,
// and Save still fails.
func TestManifestPageOptionalLateLookupFailureSavesOtherSpaces(t *testing.T) {
	ctx := t.Context()
	server := confluencetest.New(t)
	api := confluence.NewAPI(server.URL, confluence.Options{Username: "user", Password: "token"})
	store := manifest.NewStore(api)
	store.SetRunFiles("*.md", nil)
	server.AddSpace("ADOCS")
	server.AddSpace("ZDOCS")
	tracked := server.AddPage("ZDOCS", "Team Handbook", "page", "")
	store.SetManifestPage("Team Handbook")
	store.SetManifestPageOptional(true)

	require.NoError(t, store.Record(ctx, "ADOCS", "a.md", "1", "A", ""))
	require.NoError(t, store.Record(ctx, "ZDOCS", "z.md", "2", "Z", ""))
	require.True(t, store.Untracked("ADOCS"))

	late, err := api.CreatePage(ctx, "ADOCS", confluence.ContentPage, nil, "Team Handbook", "")
	require.NoError(t, err)
	server.SetFail(func(r *http.Request) (int, string, bool) {
		if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/"+late.ID+"/propert") {
			return http.StatusForbidden, `{"message":"not permitted"}`, true
		}
		return 0, "", false
	})

	err = store.Save(ctx)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not permitted")
	assert.NotNil(t, shardOf(server, tracked.ID, "z.md"), "the other space is saved")
	assert.Equal(t, []string{"ADOCS"}, store.UntrackedSpaces())
}

// TestManifestPageOptionalLateLookupFailureOutlivesAFailedWrite: a later
// space's failed write does not hide that an earlier space's mapping was not
// saved because its manifest page could not be read.
func TestManifestPageOptionalLateLookupFailureOutlivesAFailedWrite(t *testing.T) {
	ctx := t.Context()
	server := confluencetest.New(t)
	api := confluence.NewAPI(server.URL, confluence.Options{Username: "user", Password: "token"})
	store := manifest.NewStore(api)
	store.SetRunFiles("*.md", nil)
	server.AddSpace("ADOCS")
	server.AddSpace("ZDOCS")
	tracked := server.AddPage("ZDOCS", "Team Handbook", "page", "")
	store.SetManifestPage("Team Handbook")
	store.SetManifestPageOptional(true)

	require.NoError(t, store.Record(ctx, "ADOCS", "a.md", "1", "A", ""))
	require.NoError(t, store.Record(ctx, "ZDOCS", "z.md", "2", "Z", ""))

	late, err := api.CreatePage(ctx, "ADOCS", confluence.ContentPage, nil, "Team Handbook", "")
	require.NoError(t, err)
	server.SetFail(func(r *http.Request) (int, string, bool) {
		if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/"+late.ID+"/propert") {
			return http.StatusForbidden, `{"message":"not permitted"}`, true
		}
		if r.Method != http.MethodGet && strings.Contains(r.URL.Path, "/"+tracked.ID+"/propert") {
			return http.StatusBadRequest, `{"message":"refused the write"}`, true
		}
		return 0, "", false
	})

	err = store.Save(ctx)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not permitted")
	assert.Contains(t, err.Error(), "refused the write")
}

// TestUntrackedOnANilStore: a caller holding no store, because it does not
// track pages, can ask without a check of its own.
func TestUntrackedOnANilStore(t *testing.T) {
	var store *manifest.Store
	assert.False(t, store.Untracked("DOCS"))
	assert.Empty(t, store.UntrackedSpaces())
}

// TestNamedPathsAreRecordedUnderThemselves: a path a run names exactly, and
// its pattern does not match, is recorded under a pattern matching only that
// path, whatever glob characters it holds; one the pattern matches is recorded
// under the pattern. However many paths a run names, an entry's pattern stays
// the size of one path, and the next run naming the path covers it.
func TestNamedPathsAreRecordedUnderThemselves(t *testing.T) {
	ctx := t.Context()
	server := confluencetest.New(t)
	server.AddSpace("DOCS")
	api := confluence.NewAPI(server.URL, confluence.Options{Username: "user", Password: "token"})

	weird := "we{ird},x/[1]*?.md"
	named := []string{weird, "docs/a,b/c.md"}
	for i := range 200 {
		named = append(named, fmt.Sprintf("many/file-%03d.md", i))
	}

	first := manifest.NewStore(api)
	first.SetRunFiles("docs/a,b/*.md", named)
	first.SetRunPaths(named)
	for i, path := range named {
		require.NoError(t, first.Record(ctx, "DOCS", path, strconv.Itoa(i+1), path, "h"))
	}
	require.NoError(t, first.Save(ctx))

	lookup := manifest.NewStore(api)
	entry, ok, err := lookup.Lookup(ctx, "DOCS", "docs/a,b/c.md")
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, "docs/a,b/*.md", entry.Glob, "a path the pattern matches keeps the pattern")

	entry, ok, err = lookup.Lookup(ctx, "DOCS", weird)
	require.NoError(t, err)
	require.True(t, ok)
	for path, want := range map[string]bool{weird: true, "weird.md": false, "we{ird},x/1z.md": false} {
		matched, err := doublestar.Match(entry.Glob, path)
		require.NoError(t, err)
		assert.Equal(t, want, matched, "%s against %s", path, entry.Glob)
	}

	entry, ok, err = lookup.Lookup(ctx, "DOCS", "many/file-000.md")
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, "many/file-000.md", entry.Glob, "the pattern does not grow with the paths named")

	// A later run naming fewer paths finds the one it names, now deleted.
	second := manifest.NewStore(api)
	second.SetRunFiles("", []string{"many/file-001.md"})
	second.SetRunPaths([]string{"many/file-000.md", "many/file-001.md"})
	require.NoError(t, second.Record(ctx, "DOCS", "many/file-001.md", "4", "many/file-001.md", "h"))
	assert.Equal(t, []string{"many/file-000.md"}, second.Orphans("DOCS"))
}

// TestSpaceKeyIsReadWithoutRegardToCase: Confluence reads docs and DOCS as one
// space, so both spellings share one manifest, kept under the first one seen.
func TestSpaceKeyIsReadWithoutRegardToCase(t *testing.T) {
	ctx := t.Context()
	store, server := newStore(t)
	server.AddSpace("DOCS")

	require.NoError(t, store.Record(ctx, "DOCS", "upper.md", "1", "Upper", ""))
	require.NoError(t, store.Record(ctx, "docs", "lower.md", "2", "Lower", ""))
	require.NoError(t, store.Save(ctx))

	assert.Equal(t, []string{"DOCS"}, store.Spaces())
	assert.Equal(t, map[string]string{"upper.md": "1", "lower.md": "2"},
		manifestPages(t, server, spaceID(t, server, "DOCS")))

	// The next run publishes both again, one under each spelling.
	next := newStoreOn(t, server)
	entry, ok, err := next.Lookup(ctx, "docs", "upper.md")
	require.NoError(t, err)
	require.True(t, ok, "recorded as DOCS, found as docs")
	assert.Equal(t, "1", entry.PageID)
	require.NoError(t, next.Record(ctx, "docs", "upper.md", "1", "Upper", ""))
	require.NoError(t, next.Record(ctx, "DOCS", "lower.md", "2", "Lower", ""))

	assert.Equal(t, []string{"docs"}, next.Spaces())
	for _, key := range []string{"docs", "DOCS"} {
		assert.Empty(t, next.Orphans(key), "no file of %s is gone", key)
		assert.Empty(t, next.OrphanEntries(key))
		assert.Equal(t, 2, next.Published(key))
		assert.Equal(t, 2, next.Survivors(key, "*.md"))
		assert.False(t, next.Untracked(key))
	}

	// A file that is gone is reported under either spelling.
	last := newStoreOn(t, server)
	require.NoError(t, last.Record(ctx, "DOCS", "upper.md", "1", "Upper", ""))
	assert.Equal(t, []string{"lower.md"}, last.Orphans("docs"))
}

// TestSpacesOfDifferentKeysStayApart: only case is disregarded.
func TestSpacesOfDifferentKeysStayApart(t *testing.T) {
	ctx := t.Context()
	store, server := newStore(t)
	server.AddSpace("DOCS")
	server.AddSpace("DOCS2")

	require.NoError(t, store.Record(ctx, "DOCS", "one.md", "1", "One", ""))
	require.NoError(t, store.Record(ctx, "DOCS2", "two.md", "2", "Two", ""))

	assert.Equal(t, []string{"DOCS", "DOCS2"}, store.Spaces())
	assert.Equal(t, 1, store.Published("DOCS"))
	assert.Equal(t, 1, store.Published("docs2"))
}

// TestOrphansForgetAPathWhosePageAnotherPatternRecords: a page recorded under
// a path of another run's pattern is that run's to look for. This run's own
// path for it, gone from the run, is stale: not offered as an orphan, and
// forgotten.
func TestOrphansForgetAPathWhosePageAnotherPatternRecords(t *testing.T) {
	ctx := t.Context()
	server := confluencetest.New(t)
	server.AddSpace("DOCS")
	api := confluence.NewAPI(server.URL, confluence.Options{Username: "user", Password: "token"})

	guides := manifest.NewStore(api)
	guides.SetRunFiles("guides/*.md", []string{"guides/doc.md", "guides/keep.md"})
	require.NoError(t, guides.Record(ctx, "DOCS", "guides/doc.md", "1", "Doc", "h"))
	require.NoError(t, guides.Record(ctx, "DOCS", "guides/keep.md", "2", "Keep", "k"))
	require.NoError(t, guides.Save(ctx))

	notes := manifest.NewStore(api)
	notes.SetRunFiles("notes/*.md", []string{"notes/doc.md"})
	require.NoError(t, notes.Record(ctx, "DOCS", "notes/doc.md", "1", "Doc", "h"))
	require.NoError(t, notes.Save(ctx))

	logged := captureLog(t)
	next := manifest.NewStore(api)
	next.SetRunFiles("guides/*.md", []string{"guides/keep.md"})
	require.NoError(t, next.Record(ctx, "DOCS", "guides/keep.md", "2", "Keep", "k"))

	assert.Empty(t, next.Orphans("DOCS"), "a page another path still records is not an orphan")
	assert.Contains(t, logged.String(), "guides/doc.md is gone and its page 1 is still tracked under notes/doc.md")

	require.NoError(t, next.Save(ctx))
	assert.Equal(t, map[string]string{"guides/keep.md": "2", "notes/doc.md": "1"},
		manifestPages(t, server, spaceID(t, server, "DOCS")))
}

// TestOrphansOfOnePageAreAllReturned: two paths recorded for one page, both
// gone from the run that covers them, leave no path recording it, so both are
// orphans.
func TestOrphansOfOnePageAreAllReturned(t *testing.T) {
	ctx := t.Context()
	server := confluencetest.New(t)
	server.AddSpace("DOCS")
	store := runStore(t, server, "a.md", "b.md", "kept.md")
	require.NoError(t, store.Record(ctx, "DOCS", "a.md", "1", "Doc", "h"))
	require.NoError(t, store.Record(ctx, "DOCS", "b.md", "1", "Doc", "h"))
	require.NoError(t, store.Record(ctx, "DOCS", "kept.md", "2", "Kept", "k"))
	require.NoError(t, store.Save(ctx))

	next := runStore(t, server, "kept.md")
	require.NoError(t, next.Record(ctx, "DOCS", "kept.md", "2", "Kept", "k"))

	assert.Equal(t, []string{"a.md", "b.md"}, next.Orphans("DOCS"))
}

// TestOrphansIncludeARunFileTheSpaceDidNotSee: a path among the run's files
// that published nothing to the space is gone from it, and records no page
// there for itself.
func TestOrphansIncludeARunFileTheSpaceDidNotSee(t *testing.T) {
	ctx := t.Context()
	server := confluencetest.New(t)
	server.AddSpace("DOCS")
	store := runStore(t, server, "doc.md", "kept.md")
	require.NoError(t, store.Record(ctx, "DOCS", "doc.md", "1", "Doc", "h"))
	require.NoError(t, store.Record(ctx, "DOCS", "kept.md", "2", "Kept", "k"))
	require.NoError(t, store.Save(ctx))

	next := runStore(t, server, "doc.md", "kept.md")
	require.NoError(t, next.Record(ctx, "DOCS", "kept.md", "2", "Kept", "k"))

	assert.Equal(t, []string{"doc.md"}, next.Orphans("DOCS"))
}
