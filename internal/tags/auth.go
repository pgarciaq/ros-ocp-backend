package tags

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/internal/logging"
)

const defaultSACACertPath = "/var/run/secrets/kubernetes.io/serviceaccount/ca.crt"

const (
	defaultSATokenPath    = "/var/run/secrets/kubernetes.io/serviceaccount/token"                       //nolint:gosec // G101: well-known SA mount path, not a credential
	defaultTokenReviewURL = "https://kubernetes.default.svc/apis/authentication.k8s.io/v1/tokenreviews" //nolint:gosec // G101: in-cluster API URL, not a credential
)

var log = logging.GetLogger()

type tokenReviewSpec struct {
	Token     string   `json:"token"`
	Audiences []string `json:"audiences,omitempty"`
}

type tokenReviewRequest struct {
	APIVersion string          `json:"apiVersion"`
	Kind       string          `json:"kind"`
	Spec       tokenReviewSpec `json:"spec"`
}

type tokenReviewResponse struct {
	Status struct {
		Authenticated bool `json:"authenticated"`
		User          struct {
			Username string `json:"username"`
		} `json:"user"`
		// Audiences echoes the audiences the API server validated the token
		// for. Pinning means checking this response, not just the request
		// (#1067).
		Audiences []string `json:"audiences"`
		Error     string   `json:"error"`
	} `json:"status"`
}

// ValidateBearerToken authorizes internal tag sync requests.
// When ROS_TAGS_DEV_TOKEN is set, matching tokens are accepted (dev-only).
// Otherwise the token is validated via the Kubernetes TokenReview API.
func ValidateBearerToken(ctx context.Context, bearerToken string) error {
	_, err := AuthenticateInternalCaller(ctx, bearerToken)
	return err
}

// AuthenticateInternalCaller validates the bearer token and returns the caller
// service account name (short form) for audit logging.
func AuthenticateInternalCaller(ctx context.Context, bearerToken string) (string, error) {
	bearerToken = strings.TrimSpace(bearerToken)
	if bearerToken == "" {
		return "", fmt.Errorf("missing bearer token")
	}

	cfg := config.GetConfig()
	if devToken := strings.TrimSpace(cfg.TagsDevToken); devToken != "" && bearerToken == devToken {
		log.Warn("tag sync auth: accepting ROS_TAGS_DEV_TOKEN (dev-only fallback)")
		return "dev-token", nil
	}

	username, err := validateSATokenViaTokenReview(ctx, bearerToken, cfg.TagsAllowedServiceAccounts)
	if err != nil {
		return "", err
	}
	return serviceAccountName(username), nil
}

func validateSATokenViaTokenReview(ctx context.Context, token string, allowedAccounts string) (string, error) {
	cfg := config.GetConfig()
	tokenPath := strings.TrimSpace(cfg.KubernetesSATokenPath)
	if tokenPath == "" {
		tokenPath = defaultSATokenPath
	}
	reviewerToken, err := readFileTrim(tokenPath)
	if err != nil || reviewerToken == "" {
		reviewerToken, err = readFileTrim(defaultSATokenPath)
	}
	if err != nil || reviewerToken == "" {
		return "", fmt.Errorf("service account reviewer token unavailable: %w", err)
	}

	reviewURL := strings.TrimSpace(cfg.KubernetesTokenReviewURL)
	if reviewURL == "" {
		reviewURL = defaultTokenReviewURL
	}

	// #1067: the audience is ROS's, never the token's own claim. Forwarding
	// the token's aud (the old behaviour) asked the API server to validate
	// the token against whatever audience it already carried, so a projected
	// token minted for another service (aud koku-api) authenticated here.
	audience := strings.TrimSpace(cfg.TagsTokenAudience)
	if audience == "" {
		audience = "ros-api"
	}
	body, err := json.Marshal(tokenReviewRequest{
		APIVersion: "authentication.k8s.io/v1",
		Kind:       "TokenReview",
		Spec:       tokenReviewSpec{Token: token, Audiences: []string{audience}},
	})
	if err != nil {
		return "", fmt.Errorf("marshal token review request: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, reviewURL, bytes.NewReader(body))
	if err != nil {
		return "", fmt.Errorf("create token review request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+reviewerToken)
	req.Header.Set("Content-Type", "application/json")

	client := kubeHTTPClient()
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("token review request failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", fmt.Errorf("read token review response: %w", err)
	}
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		return "", fmt.Errorf("token review returned %d: %s", resp.StatusCode, strings.TrimSpace(string(respBody)))
	}

	var review tokenReviewResponse
	if err := json.Unmarshal(respBody, &review); err != nil {
		return "", fmt.Errorf("decode token review response: %w", err)
	}
	if !review.Status.Authenticated {
		if review.Status.Error != "" {
			return "", fmt.Errorf("token not authenticated: %s", review.Status.Error)
		}
		return "", fmt.Errorf("token not authenticated")
	}

	if !containsString(review.Status.Audiences, audience) {
		return "", fmt.Errorf(
			"token review did not confirm audience %q for the presented token (got %v); "+
				"a token minted for another service must not call this API (#1067)",
			audience, review.Status.Audiences,
		)
	}

	username := review.Status.User.Username
	if !strings.HasPrefix(username, "system:serviceaccount:") {
		return "", fmt.Errorf("token user is not a service account: %q", username)
	}

	allowed := parseAllowedServiceAccounts(allowedAccounts)
	if len(allowed) == 0 {
		if config.IsDevelopment() {
			return username, nil
		}
		return "", fmt.Errorf("service account allowlist is not configured (ROS_TAGS_ALLOWED_SERVICE_ACCOUNTS)")
	}

	// #1067: match only qualified identities. The old short-name branch
	// (candidate == saName) let "koku" in ANY namespace through, so the
	// documented simple form was strictly weaker than its allowlist implied.
	qualified := strings.TrimPrefix(username, "system:serviceaccount:")
	for _, candidate := range allowed {
		if candidate == username || candidate == qualified {
			return username, nil
		}
	}
	return "", fmt.Errorf(
		"service account %q is not allowed (allowlist entries must be namespace:name or system:serviceaccount:namespace:name)", username)
}

func containsString(values []string, want string) bool {
	for _, v := range values {
		if v == want {
			return true
		}
	}
	return false
}

func parseAllowedServiceAccounts(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part != "" {
			out = append(out, part)
		}
	}
	return out
}

func serviceAccountName(username string) string {
	// system:serviceaccount:<namespace>:<name>
	parts := strings.Split(username, ":")
	if len(parts) == 0 {
		return username
	}
	return parts[len(parts)-1]
}

func kubeHTTPClient() *http.Client {
	caCert, err := os.ReadFile(defaultSACACertPath)
	if err != nil {
		return &http.Client{Timeout: 10 * time.Second}
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(caCert)
	return &http.Client{
		Timeout: 10 * time.Second,
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{RootCAs: pool},
		},
	}
}

func readFileTrim(path string) (string, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return "", fmt.Errorf("empty path")
	}
	data, err := os.ReadFile(filepath.Clean(path)) //nolint:gosec // G304: operator-configured SA/token path
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(data)), nil
}

// BearerTokenFromHeader extracts the token from an Authorization: Bearer header.
func BearerTokenFromHeader(header string) string {
	header = strings.TrimSpace(header)
	if header == "" {
		return ""
	}
	const prefix = "Bearer "
	if !strings.HasPrefix(header, prefix) {
		return ""
	}
	return strings.TrimSpace(strings.TrimPrefix(header, prefix))
}
