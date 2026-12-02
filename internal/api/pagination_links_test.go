package api

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

// A cursor walk's final page must not advertise a next link: the offset
// builder derives one from offset+limit<count and copies the request's
// cursor, so following it re-serves rows (#1100).
func TestCollectionResponse_FinalCursorPageHasNoNextLink(t *testing.T) {
	req := httptest.NewRequest("GET", "/api/cost-management/v1/recommendations/openshift?limit=10&after=cursor-token", nil)

	resp := PaginatedCollectionResponse([]int{1, 2, 3}, req, 100, 10, 0, false, "")

	assert.Empty(t, resp.Links.Next, "a page with has_next=false must not offer a next link")
	assert.NotContains(t, resp.Links.First, "after=")
	assert.NotContains(t, resp.Links.Last, "after=")
}

func TestCollectionResponse_IntermediateCursorPageUsesCursorLink(t *testing.T) {
	req := httptest.NewRequest("GET", "/api/cost-management/v1/recommendations/openshift?limit=10&after=previous-token", nil)

	resp := PaginatedCollectionResponse([]int{1, 2, 3}, req, 100, 10, 0, true, "next-token")

	assert.Contains(t, resp.Links.Next, "after=next-token")
	assert.NotContains(t, resp.Links.Next, "previous-token")
	assert.NotContains(t, resp.Links.Next, "offset=")
}

func TestApplyKeysetNextLink_ClearsOnFinalPage(t *testing.T) {
	req := httptest.NewRequest("GET", "/api/cost-management/v1/recommendations/openshift/snapshots?limit=10&after=cursor-token", nil)
	links := Links{Next: "?limit=10&offset=10&after=cursor-token"}

	applyKeysetNextLink(&links, req, 10, false, "")

	assert.Empty(t, links.Next)
}

func TestBuildLinks_StripsCursorFromOffsetLinks(t *testing.T) {
	req := httptest.NewRequest("GET", "/api/cost-management/v1/recommendations/openshift/quota?limit=10&after=cursor-token", nil)

	links := buildLinks(req, 50, 10, 20)

	for name, link := range map[string]string{
		"first":    links.First,
		"previous": links.Previous,
		"next":     links.Next,
		"last":     links.Last,
	} {
		assert.NotContains(t, link, "after=", "%s must be an offset link, not a cursor hybrid", name)
	}
	assert.True(t, strings.Contains(links.Next, "offset=30"))
}
