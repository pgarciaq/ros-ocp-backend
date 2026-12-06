package tags_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/internal/tags"
)

func TestValidateBearerToken_DevTokenFallback(t *testing.T) {
	config.ResetTagsForTest()
	t.Setenv("ROS_TAGS_DEV_TOKEN", "dev-only-token")

	err := tags.ValidateBearerToken(context.Background(), "dev-only-token")
	require.NoError(t, err)
}

func TestValidateBearerToken_RejectsMissingToken(t *testing.T) {
	config.ResetTagsForTest()

	err := tags.ValidateBearerToken(context.Background(), "")
	require.Error(t, err)
}

func TestBearerTokenFromHeader(t *testing.T) {
	assert.Equal(t, "abc", tags.BearerTokenFromHeader("Bearer abc"))
	assert.Equal(t, "", tags.BearerTokenFromHeader("Basic abc"))
	assert.Equal(t, "", tags.BearerTokenFromHeader(""))
}

func craftJWT(t *testing.T, aud []string) string {
	t.Helper()
	payload := `{}`
	if aud != nil {
		b, err := json.Marshal(aud)
		require.NoError(t, err)
		payload = `{"aud":` + string(b) + `}`
	}
	enc := base64.RawURLEncoding.EncodeToString([]byte(payload))
	return "h." + enc + ".s"
}

// tokenReviewServer fakes the API server's TokenReview endpoint. It records the
// audiences the caller asked to validate against and answers as Kubernetes
// does: status.audiences echoes what was validated.
func tokenReviewServer(t *testing.T, username string, responseAudiences []string) *[]string {
	t.Helper()
	got := new([]string)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Spec struct {
				Token     string   `json:"token"`
				Audiences []string `json:"audiences"`
			} `json:"spec"`
		}
		require.NoError(t, json.NewDecoder(r.Body).Decode(&req))
		*got = req.Spec.Audiences
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": map[string]any{
				"authenticated": true,
				"user":          map[string]any{"username": username},
				"audiences":     responseAudiences,
			},
		})
	}))
	t.Cleanup(srv.Close)

	t.Setenv("KUBERNETES_TOKEN_REVIEW_URL", srv.URL)
	reviewerFile := filepath.Join(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(reviewerFile, []byte("reviewer"), 0600))
	t.Setenv("KUBERNETES_SA_TOKEN_PATH", reviewerFile)
	return got
}

// #1067: the review must validate against ROS's audience, not the token's own
// aud claim. Forwarding the token's claim let a projected token minted for a
// different service authenticate.
func TestValidateBearerToken_PinsConfiguredAudience(t *testing.T) {
	config.ResetTagsForTest()
	t.Setenv("ROS_TAGS_ALLOWED_SERVICE_ACCOUNTS", "cost-onprem:koku")

	gotAudiences := tokenReviewServer(t,
		"system:serviceaccount:cost-onprem:koku", []string{"ros-api"})

	// A token carrying its own aud must still be reviewed for ros-api.
	require.NoError(t, tags.ValidateBearerToken(context.Background(), craftJWT(t, []string{"some-other-api"})))
	assert.Equal(t, []string{"ros-api"}, *gotAudiences,
		"the review must ask for the configured audience, never the token's claim")

	// Audience-less token: the pinned audience is still requested.
	require.NoError(t, tags.ValidateBearerToken(context.Background(), craftJWT(t, nil)))
	assert.Equal(t, []string{"ros-api"}, *gotAudiences)
}

func TestValidateBearerToken_RejectsForeignAudience(t *testing.T) {
	config.ResetTagsForTest()
	t.Setenv("ROS_TAGS_ALLOWED_SERVICE_ACCOUNTS", "cost-onprem:koku")
	t.Setenv("ROS_TAGS_TOKEN_AUDIENCE", "ros-api")

	// The API server validated the token for a different audience; the
	// response must not be accepted just because it says authenticated.
	tokenReviewServer(t, "system:serviceaccount:cost-onprem:koku", []string{"koku-api"})

	err := tags.ValidateBearerToken(context.Background(), craftJWT(t, []string{"koku-api"}))
	require.Error(t, err)
	assert.Contains(t, err.Error(), `did not confirm audience "ros-api"`,
		"a token validated for another service must be rejected by name")
}

// #1067: a bare allowlist entry used to match the SA name in ANY namespace.
// Qualified entries must not.
func TestValidateBearerToken_ShortNameDoesNotCrossNamespaces(t *testing.T) {
	// "koku" is the shape the old docs showed. Startup now refuses it (#1067),
	// but auth must not honour it either: a bare entry cannot express a
	// namespace, so honouring it would match this SA in ANY namespace.
	config.ResetTagsForTest()
	t.Setenv("ROS_TAGS_ALLOWED_SERVICE_ACCOUNTS", "koku")

	tokenReviewServer(t, "system:serviceaccount:attacker:koku", []string{"ros-api"})
	err := tags.ValidateBearerToken(context.Background(), craftJWT(t, nil))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "attacker:koku", "the rejection must name the full identity")

	// The allowlisted namespace passes.
	config.ResetTagsForTest()
	t.Setenv("ROS_TAGS_ALLOWED_SERVICE_ACCOUNTS", "cost-onprem:koku")
	tokenReviewServer(t, "system:serviceaccount:cost-onprem:koku", []string{"ros-api"})
	require.NoError(t, tags.ValidateBearerToken(context.Background(), craftJWT(t, nil)))
}

// The fully qualified username form stays accepted (operators who pasted the
// TokenReview username rather than namespace:name).
func TestValidateBearerToken_AcceptsFullUsernameForm(t *testing.T) {
	config.ResetTagsForTest()
	t.Setenv("ROS_TAGS_ALLOWED_SERVICE_ACCOUNTS", "system:serviceaccount:cost-onprem:koku")
	tokenReviewServer(t, "system:serviceaccount:cost-onprem:koku", []string{"ros-api"})

	require.NoError(t, tags.ValidateBearerToken(context.Background(), craftJWT(t, nil)))
}
