package confluence_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/kovetskiy/mark/v17/confluence"
	"github.com/kovetskiy/mark/v17/confluence/confluencetest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// These cover issue #917: a scoped API token reaches Confluence through the
// api.atlassian.com gateway, which refuses every v1 endpoint to a token minted
// with the page scopes. Through the gateway, the page calls go to v2.

// newGatewayAPI stands in for the gateway: the base URL has the gateway's
// shape, and every v1 request is refused the way the gateway refuses one to a
// scoped token, so a call that still relies on v1 fails the test.
func newGatewayAPI(t *testing.T) (*confluence.API, *confluencetest.Server) {
	t.Helper()
	server := confluencetest.New(t)
	server.SetFail(func(r *http.Request) (int, string, bool) {
		if strings.Contains(r.URL.Path, "/rest/api/") {
			return http.StatusUnauthorized,
				`{"code":401,"message":"Unauthorized; scope does not match"}`, true
		}
		return 0, "", false
	})
	return confluence.NewAPI(server.URL+"/ex/confluence/cloud-id", confluence.Options{Username: "user", Password: "token"}), server
}

func TestGatewayFindPage(t *testing.T) {
	api, server := newGatewayAPI(t)
	root := server.AddPage("DOCS", "Root", "page", "")
	middle := server.AddPage("DOCS", "Middle", "page", root.ID)
	leaf := server.AddPage("DOCS", "Leaf", "page", middle.ID)

	page, err := api.FindPage(context.Background(), "DOCS", "Leaf", "page")
	require.NoError(t, err)
	require.NotNil(t, page)
	assert.Equal(t, leaf.ID, page.ID)
	assert.Equal(t, "Leaf", page.Title)
	assert.Equal(t, confluence.ContentPage, page.Type)
	assert.Equal(t, int64(1), page.Version.Number)

	// v2 names only the immediate parent; mark places pages by the whole
	// chain, root first, with the parent last.
	require.Len(t, page.Ancestors, 2)
	assert.Equal(t, root.ID, page.Ancestors[0].ID)
	assert.Equal(t, "Root", page.Ancestors[0].Title)
	assert.Equal(t, middle.ID, page.Ancestors[1].ID)
	assert.Equal(t, "Middle", page.Ancestors[1].Title)

	assert.Equal(t, 0, server.CountRequests("GET", "/rest/api/content"),
		"through the gateway v1 is not asked at all")
}

// A folder is not an ancestor, so the chain ends there rather than failing
// the lookup -- the same rule the v1 path lives by.
func TestGatewayFindPageStopsAtAFolder(t *testing.T) {
	api, server := newGatewayAPI(t)
	folder := server.AddFolder("DOCS", "Folder", "", "space")
	server.AddPage("DOCS", "Inside", "page", folder.ID)

	page, err := api.FindPage(context.Background(), "DOCS", "Inside", "page")
	require.NoError(t, err)
	require.NotNil(t, page)
	assert.Empty(t, page.Ancestors)
}

func TestGatewayFindPageReportsAbsence(t *testing.T) {
	api, server := newGatewayAPI(t)
	server.AddSpace("DOCS")

	page, err := api.FindPage(context.Background(), "DOCS", "Nope", "page")
	require.NoError(t, err)
	assert.Nil(t, page)
}

func TestGatewayGetPageByID(t *testing.T) {
	api, server := newGatewayAPI(t)
	parent := server.AddPage("DOCS", "Parent", "page", "")
	child := server.AddPage("DOCS", "Child", "page", parent.ID)
	server.EditPage(child.ID, "<p>stored</p>")

	page, err := api.GetPageByIDExpanded(context.Background(), child.ID, "ancestors,version,body.storage")
	require.NoError(t, err)
	assert.Equal(t, "Child", page.Title)
	assert.Equal(t, "<p>stored</p>", page.Body.Storage.Value)
	require.Len(t, page.Ancestors, 1)
	assert.Equal(t, parent.ID, page.Ancestors[0].ID)

	// Without ancestors in the expand list, no parent is read.
	server.ResetRequests()
	page, err = api.GetPageByIDExpanded(context.Background(), child.ID, "version")
	require.NoError(t, err)
	assert.Empty(t, page.Ancestors)
	assert.Equal(t, 0, server.CountRequests("GET", "/api/v2/pages/"+parent.ID))
}

func TestGatewayCreateAndUpdatePage(t *testing.T) {
	api, server := newGatewayAPI(t)
	parent := server.AddPage("DOCS", "Parent", "page", "")

	page, err := api.CreatePage(context.Background(), "DOCS", "page", &confluence.PageInfo{ID: parent.ID, Title: "Parent"}, "Child", "<p>one</p>")
	require.NoError(t, err)
	require.NotNil(t, page)
	assert.Equal(t, int64(1), page.Version.Number)
	require.Len(t, page.Ancestors, 1)

	stored := server.Page(page.ID)
	require.NotNil(t, stored)
	assert.Equal(t, parent.ID, stored.ParentID)
	assert.Equal(t, "<p>one</p>", stored.Body)

	require.NoError(t, api.UpdatePage(context.Background(), page, "<p>two</p>", confluence.UpdateOptions{VersionMessage: "second", Appearance: "full-width", Emoji: "🚀"}))
	assert.Equal(t, int64(2), page.Version.Number)

	stored = server.Page(page.ID)
	assert.Equal(t, int64(2), stored.Version)
	assert.Equal(t, "<p>two</p>", stored.Body)
	assert.Equal(t, parent.ID, stored.ParentID, "an update must not move the page")

	// v1 carries these inside the update; v2 keeps them as page properties.
	appearance := server.SpaceProperty(page.ID, "content-appearance-published")
	require.NotNil(t, appearance)
	assert.JSONEq(t, `"full-width"`, string(appearance.Value))
	emoji := server.SpaceProperty(page.ID, "emoji-title-published")
	require.NotNil(t, emoji)
	assert.JSONEq(t, `"1f680"`, string(emoji.Value))

	// A second update supersedes the properties rather than colliding with them.
	require.NoError(t, api.UpdatePage(context.Background(), page, "<p>three</p>", confluence.UpdateOptions{VersionMessage: "third", Appearance: "fixed-width"}))
	appearance = server.SpaceProperty(page.ID, "content-appearance-published")
	require.NotNil(t, appearance)
	assert.JSONEq(t, `"fixed-width"`, string(appearance.Value))
	assert.Equal(t, 2, appearance.Version)
}

func TestGatewayAttachmentsAndLabels(t *testing.T) {
	api, server := newGatewayAPI(t)
	page := server.AddPage("DOCS", "Doc", "page", "")
	server.AddAttachment(page.ID, "diagram.png", "[mark] abc123")
	server.AddLabel(page.ID, "from-mark")

	attachments, err := api.GetAttachments(context.Background(), page.ID)
	require.NoError(t, err)
	require.Len(t, attachments, 1)
	assert.Equal(t, "diagram.png", attachments[0].Filename)
	assert.Equal(t, "[mark] abc123", attachments[0].Metadata.Comment)
	assert.NotEmpty(t, attachments[0].Links.Download)
	assert.Equal(t, "image/png", attachments[0].Extensions.MediaType)
	assert.Equal(t, "image/png", attachments[0].Metadata.MediaType)
	require.NotNil(t, attachments[0].Extensions.FileSize)
	assert.Zero(t, *attachments[0].Extensions.FileSize)

	labels, err := api.GetPageLabels(context.Background(), &confluence.PageInfo{ID: page.ID}, "global")
	require.NoError(t, err)
	require.Len(t, labels.Labels, 1)
	assert.Equal(t, "from-mark", labels.Labels[0].Name)
}

// Outside the gateway nothing changes: v1 answers, and v2 is never asked about
// a page.
func TestFindPageOutsideTheGatewayStaysOnV1(t *testing.T) {
	api, server := newAPI(t)
	server.AddPage("DOCS", "Doc", "page", "")

	page, err := api.FindPage(context.Background(), "DOCS", "Doc", "page")
	require.NoError(t, err)
	require.NotNil(t, page)

	assert.Equal(t, 1, server.CountRequests("GET", "/rest/api/content"))
	assert.Equal(t, 0, server.CountRequests("GET", "/api/v2/pages"))
}

// TestGatewayLinksUseTheSiteURL is #1019 on the v2 path: the configured base
// URL is the gateway, an API host a browser cannot open, so a page's base link
// has to be the site URL Confluence names in _links.base -- for a page found,
// one created in the same run, and one read by id.
func TestGatewayLinksUseTheSiteURL(t *testing.T) {
	const site = "https://tenant.atlassian.net/wiki"
	api, server := newGatewayAPI(t)
	server.SiteBase = site
	home := server.AddPage("DOCS", "Home", "page", "")

	found, err := api.FindPage(context.Background(), "DOCS", "Home", "page")
	require.NoError(t, err)
	require.NotNil(t, found)
	assert.Equal(t, site, found.Links.Base)

	created, err := api.CreatePage(context.Background(), "DOCS", "page", found, "New", "<p/>")
	require.NoError(t, err)
	assert.Equal(t, site, created.Links.Base)

	cached, err := api.FindPage(context.Background(), "DOCS", "New", "page")
	require.NoError(t, err)
	require.NotNil(t, cached)
	assert.Equal(t, site, cached.Links.Base, "the cache populated by CreatePage keeps the site URL")

	byID, err := api.GetPageByID(context.Background(), home.ID)
	require.NoError(t, err)
	assert.Equal(t, site, byID.Links.Base)
}

// Without a site URL in the responses, the configured one stands, as on v1.
func TestGatewayLinksFallBackToTheBaseURL(t *testing.T) {
	api, server := newGatewayAPI(t)
	server.AddPage("DOCS", "Home", "page", "")

	found, err := api.FindPage(context.Background(), "DOCS", "Home", "page")
	require.NoError(t, err)
	require.NotNil(t, found)
	assert.Equal(t, api.BaseURL(), found.Links.Base)
}

// requestsUnder counts the requests of any method whose path contains substr.
func requestsUnder(server *confluencetest.Server, substr string) int {
	var n int
	for _, r := range server.Requests() {
		if strings.Contains(r.Path, substr) {
			n++
		}
	}
	return n
}

// A blogpost lives under /blogposts on v2, and so do its properties,
// attachments and labels: /pages answers 404 for a blogpost id, and the
// update used to fail on its properties after the body had gone in.
func TestGatewayUpdateBlogpost(t *testing.T) {
	api, server := newGatewayAPI(t)
	post := server.AddPage("DOCS", "Post", "blogpost", "")

	page, err := api.FindPage(context.Background(), "DOCS", "Post", "blogpost")
	require.NoError(t, err)
	require.NotNil(t, page)

	require.NoError(t, api.UpdatePage(context.Background(), page, "<p>two</p>", confluence.UpdateOptions{VersionMessage: "second", Appearance: "full-width", Emoji: "🚀"}))
	assert.Equal(t, int64(2), page.Version.Number)

	stored := server.Page(post.ID)
	assert.Equal(t, int64(2), stored.Version)
	assert.Equal(t, "<p>two</p>", stored.Body)

	appearance := server.SpaceProperty(post.ID, "content-appearance-published")
	require.NotNil(t, appearance)
	assert.JSONEq(t, `"full-width"`, string(appearance.Value))
	emoji := server.SpaceProperty(post.ID, "emoji-title-published")
	require.NotNil(t, emoji)
	assert.JSONEq(t, `"1f680"`, string(emoji.Value))

	assert.Equal(t, 0, requestsUnder(server, "/api/v2/pages/"+post.ID),
		"a blogpost is never addressed as a page")
}

// The content is in once the PUT succeeds, and the version with it: a failed
// property write must not leave the caller holding the old number, or its next
// update is refused as a conflict.
func TestGatewayUpdateBumpsTheVersionBeforeProperties(t *testing.T) {
	api, server := newGatewayAPI(t)
	server.AddPage("DOCS", "Doc", "page", "")

	page, err := api.FindPage(context.Background(), "DOCS", "Doc", "page")
	require.NoError(t, err)
	require.NotNil(t, page)

	server.SetFail(func(r *http.Request) (int, string, bool) {
		if strings.Contains(r.URL.Path, "/rest/api/") {
			return http.StatusUnauthorized,
				`{"code":401,"message":"Unauthorized; scope does not match"}`, true
		}
		if strings.Contains(r.URL.Path, "/properties") {
			return http.StatusBadRequest, `{"message":"refused"}`, true
		}
		return 0, "", false
	})

	require.Error(t, api.UpdatePage(context.Background(), page, "<p>two</p>", confluence.UpdateOptions{VersionMessage: "second", Appearance: "full-width"}))
	assert.Equal(t, int64(2), page.Version.Number)

	cached, err := api.FindPage(context.Background(), "DOCS", "Doc", "page")
	require.NoError(t, err)
	require.NotNil(t, cached)
	assert.Equal(t, int64(2), cached.Version.Number)
}

func TestGatewayBlogpostAttachmentsAndLabels(t *testing.T) {
	api, server := newGatewayAPI(t)
	post := server.AddPage("DOCS", "Post", "blogpost", "")
	server.AddAttachment(post.ID, "diagram.png", "[mark] abc123")
	server.AddLabel(post.ID, "from-mark")

	page, err := api.FindPage(context.Background(), "DOCS", "Post", "blogpost")
	require.NoError(t, err)
	require.NotNil(t, page)

	attachments, err := api.GetAttachments(context.Background(), page.ID)
	require.NoError(t, err)
	require.Len(t, attachments, 1)
	assert.Equal(t, "diagram.png", attachments[0].Filename)

	labels, err := api.GetPageLabels(context.Background(), page, "global")
	require.NoError(t, err)
	require.Len(t, labels.Labels, 1)
	assert.Equal(t, "from-mark", labels.Labels[0].Name)

	assert.Equal(t, 0, requestsUnder(server, "/api/v2/pages/"+post.ID))
}

// GetAttachments is handed an id alone. One not seen yet is looked up rather
// than assumed to be a page, since a listing under the wrong collection reads
// as empty and would have every attachment uploaded again.
func TestGatewayAttachmentsOfAnUnseenBlogpost(t *testing.T) {
	api, server := newGatewayAPI(t)
	post := server.AddPage("DOCS", "Post", "blogpost", "")
	server.AddAttachment(post.ID, "diagram.png", "[mark] abc123")

	attachments, err := api.GetAttachments(context.Background(), post.ID)
	require.NoError(t, err)
	require.Len(t, attachments, 1)
	assert.Equal(t, "diagram.png", attachments[0].Filename)
}

// --page-id and --preserve-comments read by id, and the id may be a blogpost's.
func TestGatewayGetBlogpostByID(t *testing.T) {
	api, server := newGatewayAPI(t)
	post := server.AddPage("DOCS", "Post", "blogpost", "")
	server.EditPage(post.ID, "<p>stored</p>")

	page, err := api.GetPageByIDExpanded(context.Background(), post.ID, "ancestors,version,body.storage")
	require.NoError(t, err)
	require.NotNil(t, page)
	assert.Equal(t, post.ID, page.ID)
	assert.Equal(t, "Post", page.Title)
	assert.Equal(t, confluence.ContentBlogPost, page.Type)
	assert.Equal(t, int64(2), page.Version.Number)
	assert.Equal(t, "<p>stored</p>", page.Body.Storage.Value)
	assert.Empty(t, page.Ancestors)

	// Once known to be a blogpost, it is asked of /blogposts straight away.
	server.ResetRequests()
	_, err = api.GetPageByID(context.Background(), post.ID)
	require.NoError(t, err)
	assert.Equal(t, 0, requestsUnder(server, "/api/v2/pages/"+post.ID))

	// An id in neither collection is still reported as gone.
	_, err = api.GetPageByID(context.Background(), "does-not-exist")
	require.ErrorIs(t, err, confluence.ErrNotFound)
}

// A token granted the page scopes and not the blogpost ones is refused
// /blogposts. Looking there for a page that has gone must not turn the 404
// into that refusal: --track-pages recreates a page it is told is gone, and
// stops the run on any other failure.
func TestGatewayGetPageByIDWithoutBlogpostScopes(t *testing.T) {
	api, server := newGatewayAPI(t)
	server.AddSpace("DOCS")
	server.SetFail(func(r *http.Request) (int, string, bool) {
		if strings.Contains(r.URL.Path, "/rest/api/") || strings.Contains(r.URL.Path, "/api/v2/blogposts") {
			return http.StatusUnauthorized,
				`{"code":401,"message":"Unauthorized; scope does not match"}`, true
		}
		return 0, "", false
	})

	_, err := api.GetPageByID(context.Background(), "deleted")
	require.ErrorIs(t, err, confluence.ErrNotFound)
}

// TestGatewayPageReadSurvivesTheSpaceKey: v2 names a page's space by id, and a
// token that may read the page but not the space still reads the page, with no
// key; a caller that knows the space goes on with it. A key read once is not
// read again.
func TestGatewayPageReadSurvivesTheSpaceKey(t *testing.T) {
	t.Run("refused", func(t *testing.T) {
		server := confluencetest.New(t)
		page := server.AddPage("DOCS", "Page", "page", "")
		server.SetFail(func(r *http.Request) (int, string, bool) {
			return http.StatusUnauthorized, `{"code":401,"message":"Unauthorized; scope does not match"}`,
				strings.Contains(r.URL.Path, "/rest/api/") || strings.Contains(r.URL.Path, "/api/v2/spaces/")
		})
		api := confluence.NewAPI(server.URL+"/ex/confluence/cloud-id", confluence.Options{Username: "user", Password: "token"})

		read, err := api.GetPageByIDExpanded(context.Background(), page.ID, "body.storage,version,space")
		require.NoError(t, err)
		assert.Equal(t, page.ID, read.ID)
		assert.Empty(t, read.Space.Key)
	})

	t.Run("read once", func(t *testing.T) {
		api, server := newGatewayAPI(t)
		first := server.AddPage("DOCS", "First", "page", "")
		second := server.AddPage("DOCS", "Second", "page", first.ID)

		for _, id := range []string{first.ID, second.ID} {
			read, err := api.GetPageByIDExpanded(context.Background(), id, "space")
			require.NoError(t, err)
			assert.Equal(t, "DOCS", read.Space.Key)
		}
		assert.Equal(t, 1, server.CountRequests("GET", "/api/v2/spaces/"))
	})
}

// TestGatewayUpdateFinishesItsPropertiesWhenTheRunStops: through the gateway,
// the properties go in after the content, in requests of their own. A run
// stopped between the two would fail an update whose new version already
// exists, so it would not be recorded, and --no-overwrite would then take the
// page for one edited in Confluence on every later run.
func TestGatewayUpdateFinishesItsPropertiesWhenTheRunStops(t *testing.T) {
	api, server := newGatewayAPI(t)
	server.AddPage("DOCS", "Doc", "page", "")

	page, err := api.FindPage(context.Background(), "DOCS", "Doc", "page")
	require.NoError(t, err)
	require.NotNil(t, page)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Stopped as the content arrives: the write itself is let finish, and the
	// properties are asked for after it.
	server.SetFail(func(r *http.Request) (int, string, bool) {
		if strings.Contains(r.URL.Path, "/rest/api/") {
			return http.StatusUnauthorized,
				`{"code":401,"message":"Unauthorized; scope does not match"}`, true
		}
		if r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "/pages/"+page.ID) {
			cancel()
		}
		return 0, "", false
	})

	require.NoError(t, api.UpdatePage(ctx, page, "<p>two</p>", confluence.UpdateOptions{VersionMessage: "second", Appearance: "full-width"}))
	assert.Equal(t, int64(2), page.Version.Number)
	assert.Positive(t, server.CountRequests(http.MethodPost, "/properties"), "the properties were written")
}

// TestGatewayUpdateWithoutPropertiesReadsNone: an update that carries no
// property has none to compare, so the listing is not read.
func TestGatewayUpdateWithoutPropertiesReadsNone(t *testing.T) {
	api, server := newGatewayAPI(t)
	server.AddPage("DOCS", "Doc", "page", "")

	page, err := api.FindPage(context.Background(), "DOCS", "Doc", "page")
	require.NoError(t, err)
	require.NotNil(t, page)

	require.NoError(t, api.UpdatePage(context.Background(), page, "<p>two</p>", confluence.UpdateOptions{VersionMessage: "second"}))
	assert.Equal(t, 0, server.CountRequests(http.MethodGet, "/properties"))
}

// Through the gateway a page's version still says when it was written and by
// whom, as v1's does: an OKF export records both.
func TestGatewayPageVersionTimeAndAuthor(t *testing.T) {
	api, server := newGatewayAPI(t)
	page := server.AddPage("DOCS", "Page", "page", "")
	page.When = "2026-05-01T10:30:00.000Z"

	got, err := api.GetPageByIDExpanded(context.Background(), page.ID, "version")
	require.NoError(t, err)
	assert.Equal(t, "2026-05-01T10:30:00.000Z", got.Version.When)
	require.NotNil(t, got.Version.By)
	assert.Equal(t, "acct-current", got.Version.By.AccountID)
}

// TestGatewayReadsATrashedPageAsNotFound: v1 answers a read of a page in the
// trash with 404, and callers take that as the page being gone. v2 hands the
// page back with its status, so the read by id says the same thing there.
func TestGatewayReadsATrashedPageAsNotFound(t *testing.T) {
	for _, pageType := range []string{"page", "blogpost"} {
		t.Run(pageType, func(t *testing.T) {
			ctx := context.Background()
			api, server := newGatewayAPI(t)
			parent := server.AddPage("DOCS", "Parent", "page", "")
			gone := server.AddPage("DOCS", "Gone", pageType, parent.ID)
			server.TrashPage(gone.ID)

			_, err := api.GetPageByIDExpanded(ctx, gone.ID, "ancestors,version,space")
			require.ErrorIs(t, err, confluence.ErrNotFound)
			assert.Contains(t, err.Error(), "trash", "the error says why a page v2 answered is not found")

			_, _, err = api.ParentOfV2(ctx, gone.ID)
			require.ErrorIs(t, err, confluence.ErrNotFound)

			_, err = api.AncestryV2(ctx, gone.ID)
			require.ErrorIs(t, err, confluence.ErrNotFound)
		})
	}
}

// TestAnArchivedPageIsRead: an archived page is still a page, on v1 and
// through the gateway alike.
func TestAnArchivedPageIsRead(t *testing.T) {
	for name, prefix := range map[string]string{"v1": "", "gateway": "/ex/confluence/cloud-id"} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			server := confluencetest.New(t)
			api := confluence.NewAPI(server.URL+prefix, confluence.Options{Username: "user", Password: "token"})
			kept := server.AddPage("DOCS", "Kept", "page", "")
			require.NoError(t, api.ArchivePage(ctx, kept.ID))

			page, err := api.GetPageByID(ctx, kept.ID)
			require.NoError(t, err)
			assert.Equal(t, "archived", page.Status)
		})
	}
}

// A scoped token is refused v1's DELETE /content, so through the gateway a
// page or blog post is trashed through v2.
func TestGatewayDeletePage(t *testing.T) {
	for _, pageType := range []string{"page", "blogpost"} {
		t.Run(pageType, func(t *testing.T) {
			api, server := newGatewayAPI(t)
			page := server.AddPage("DOCS", "Gone", pageType, "")

			require.NoError(t, api.DeletePage(context.Background(), page.ID))

			got := server.Page(page.ID)
			require.NotNil(t, got, "the page must be trashed, not purged")
			assert.True(t, got.Trashed)
			assert.Equal(t, 0, server.CountRequests("DELETE", "/rest/api/content"),
				"through the gateway v1 is not asked at all")
		})
	}
}

// A page already gone, purged or in the trash, is the outcome that was wanted.
func TestGatewayDeleteAPageAlreadyGone(t *testing.T) {
	api, server := newGatewayAPI(t)
	trashed := server.AddPage("DOCS", "Trashed", "page", "")
	server.TrashPage(trashed.ID)

	require.NoError(t, api.DeletePage(context.Background(), trashed.ID))
	require.NoError(t, api.DeletePage(context.Background(), "424242"))
}

// v2 answers 404 to a delete it refuses, so a page that reads back live is
// not taken for one already gone; one that reads back trashed is.
func TestGatewayDeleteAnswered404(t *testing.T) {
	api, server := newGatewayAPI(t)
	page := server.AddPage("DOCS", "Kept", "page", "")
	server.SetFail(func(r *http.Request) (int, string, bool) {
		if strings.Contains(r.URL.Path, "/rest/api/") {
			return http.StatusUnauthorized, `{"code":401,"message":"Unauthorized; scope does not match"}`, true
		}
		if r.Method == http.MethodDelete {
			return http.StatusNotFound, `{"errors":[{"status":404,"title":"Not Found"}]}`, true
		}
		return 0, "", false
	})

	_, err := api.GetPageByID(context.Background(), page.ID)
	require.NoError(t, err)

	err = api.DeletePage(context.Background(), page.ID)
	require.Error(t, err)
	assert.NotErrorIs(t, err, confluence.ErrNotFound)
	assert.False(t, server.Page(page.ID).Trashed)

	server.TrashPage(page.ID)
	require.NoError(t, api.DeletePage(context.Background(), page.ID))
}

func TestGatewayGetChildPages(t *testing.T) {
	api, server := newGatewayAPI(t)
	parent := server.AddPage("DOCS", "Parent", "page", "")
	child := server.AddPage("DOCS", "Child", "page", parent.ID)
	server.AddFolder("DOCS", "Folder", parent.ID, "page")

	children, err := api.GetChildPages(context.Background(), parent.ID)
	require.NoError(t, err)
	require.Len(t, children, 1, "folders are not pages")
	assert.Equal(t, child.ID, children[0].ID)
	assert.Equal(t, "Child", children[0].Title)
	assert.Equal(t, 0, server.CountRequests("GET", "/rest/api/content"))
}

// The children come in the order of the tree, as v1 gives them, for the
// ordering of siblings and the check after a move.
func TestGatewayGetChildPagesInTreeOrder(t *testing.T) {
	api, server := newGatewayAPI(t)
	parent := server.AddPage("DOCS", "Parent", "page", "")
	first := server.AddPage("DOCS", "First", "page", parent.ID)
	second := server.AddPage("DOCS", "Second", "page", parent.ID)
	server.MovePage(first.ID, parent.ID)

	children, err := api.GetChildPages(context.Background(), parent.ID)
	require.NoError(t, err)
	require.Len(t, children, 2)
	assert.Equal(t, []string{second.ID, first.ID}, []string{children[0].ID, children[1].ID})
}

// A page can sit in a folder, which v2 lists under its own route, and a
// parent that is gone is reported, not read as childless.
func TestGatewayGetChildPagesOfAFolder(t *testing.T) {
	api, server := newGatewayAPI(t)
	folder := server.AddFolder("DOCS", "Folder", "", "")
	child := server.AddPage("DOCS", "Child", "page", folder.ID)

	children, err := api.GetChildPages(context.Background(), folder.ID)
	require.NoError(t, err)
	require.Len(t, children, 1)
	assert.Equal(t, child.ID, children[0].ID)

	_, err = api.GetChildPages(context.Background(), "424242")
	require.ErrorIs(t, err, confluence.ErrNotFound)
}

func TestGatewayInlineCommentsPaginate(t *testing.T) {
	api, server := newGatewayAPI(t)
	post := server.AddPage("DOCS", "Guide", "blogpost", "")
	server.SetFail(func(r *http.Request) (int, string, bool) {
		if !strings.HasSuffix(r.URL.Path, "/api/v2/blogposts/"+post.ID+"/inline-comments") {
			return 0, "", false
		}
		assert.Equal(t, "current", r.URL.Query().Get("status"))
		switch r.URL.Query().Get("cursor") {
		case "":
			return http.StatusOK, `{"results":[{"properties":{"inlineMarkerRef":"one","inlineOriginalSelection":"first"}}],
				"_links":{"next":"/wiki/api/v2/blogposts/123/inline-comments?cursor=a%2Bb"}}`, true
		case "a+b":
			return http.StatusOK, `{"results":[{"properties":{"inlineMarkerRef":"two","inlineOriginalSelection":"next"}}]}`, true
		default:
			return http.StatusBadRequest, "{}", true
		}
	})
	comments, err := api.GetInlineComments(t.Context(), post.ID)
	require.NoError(t, err)
	require.Len(t, comments.Results, 2)
	assert.Equal(t, "inline", comments.Results[0].Extensions.Location)
	assert.Equal(t, "one", comments.Results[0].Extensions.InlineProperties.MarkerRef)
	assert.Equal(t, "next", comments.Results[1].Extensions.InlineProperties.OriginalSelection)
}

func TestGatewayInlineCommentsFailOnUnavailableListing(t *testing.T) {
	api, server := newGatewayAPI(t)
	page := server.AddPage("DOCS", "Guide", "page", "")
	server.SetFail(func(r *http.Request) (int, string, bool) {
		if strings.HasSuffix(r.URL.Path, "/inline-comments") {
			return http.StatusNotFound, "{}", true
		}
		return 0, "", false
	})
	comments, err := api.GetInlineComments(t.Context(), page.ID)
	require.ErrorIs(t, err, confluence.ErrNotFound)
	assert.Nil(t, comments)
}

func TestGatewayInlineCommentsRejectMissingMarkerRef(t *testing.T) {
	api, server := newGatewayAPI(t)
	page := server.AddPage("DOCS", "Guide", "page", "")
	server.SetFail(func(r *http.Request) (int, string, bool) {
		if strings.HasSuffix(r.URL.Path, "/inline-comments") {
			return http.StatusOK, `{"results":[{"properties":{"inlineOriginalSelection":"text"}}]}`, true
		}
		return 0, "", false
	})
	comments, err := api.GetInlineComments(t.Context(), page.ID)
	require.ErrorContains(t, err, "marker reference")
	assert.Nil(t, comments)
}
