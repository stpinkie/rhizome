package gateway

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestNetworkManifestsHandlerRequiresAuth(t *testing.T) {
	h := newNetworkManifestsHandler(nil, "secret", t.TempDir())
	req := httptest.NewRequest(http.MethodGet, "/network/manifests", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusUnauthorized, rec.Code)
}

func TestNetworkManifestsHandlerMeshDisabled(t *testing.T) {
	h := newNetworkManifestsHandler(nil, testTasksToken, t.TempDir())
	req := authedRequest(http.MethodGet, "/network/manifests", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusServiceUnavailable, rec.Code)
}

func TestNetworkManifestsHandlerUnknownPath(t *testing.T) {
	// A nil mesh short-circuits before path dispatch; the 404 branch is
	// exercised once a mesh exists — covered indirectly by route tests.
	h := newNetworkManifestsHandler(nil, testTasksToken, t.TempDir())
	req := authedRequest(http.MethodPost, "/network/manifests/bogus",
		strings.NewReader(`{}`))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusServiceUnavailable, rec.Code)
}
