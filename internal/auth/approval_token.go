package auth

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/acme/ontology/internal/tenant"
)

// The kinds of approved requests a requester's token can be obtained for.
const (
	ApprovalOfAction   = "action"   // an approval request of the action service
	ApprovalOfAgent    = "agent"    // an approval an agent session waits for
	ApprovalOfWorkflow = "workflow" // a workflow run whose current approval step has been decided
)

// ErrRequesterNeeded means that only the requester, with a token of their own, can have an approved request
// carried out: the identity provider issues none on their behalf.
var ErrRequesterNeeded = errors.New("the requester has to sign in to carry out the approved request")

// ErrRequesterRefused means that the request must not be carried out for its requester any more, for example
// because the account was disabled.
var ErrRequesterRefused = errors.New("the requester may not act any more")

// RequesterTokens obtains the credentials with which a service carries out an approved request as its requester,
// whose own token has usually expired by then.
type RequesterTokens struct {
	IAMURL       string
	ServiceToken string
	// Unverified is set in development mode, where services trust X-Actor headers and need no token.
	Unverified bool
	HTTP       *http.Client
}

// RequesterTokensFromEnv reads the same configuration as FromEnv.
func RequesterTokensFromEnv() *RequesterTokens {
	return &RequesterTokens{
		IAMURL:       strings.TrimRight(strings.TrimSpace(os.Getenv("ONTO_IAM_URL")), "/"),
		ServiceToken: strings.TrimSpace(os.Getenv("ONTO_IAM_SERVICE_TOKEN")),
		Unverified:   os.Getenv("ONTO_AUTH_DEV_HEADERS") == "true",
		HTTP:         &http.Client{Timeout: 5 * time.Second},
	}
}

// Header returns the Authorization header for the approved request of ctx's organization; it is empty when none is
// needed. ErrRequesterNeeded is returned without the built-in IAM.
func (t *RequesterTokens) Header(ctx context.Context, kind, approvalID string) (string, error) {
	if t == nil || t.Unverified {
		return "", nil
	}
	if t.IAMURL == "" || t.ServiceToken == "" {
		return "", ErrRequesterNeeded
	}
	body, err := json.Marshal(map[string]string{"kind": kind, "approvalId": approvalID, "orgId": tenant.OrgFrom(ctx)})
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.IAMURL+"/api/v1/iam/approval-token", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+t.ServiceToken)
	resp, err := t.HTTP.Do(req)
	if err != nil {
		return "", fmt.Errorf("token of the requester: %w", err)
	}
	defer resp.Body.Close()
	var out struct {
		AccessToken string `json:"access_token"`
		Message     string `json:"message"`
	}
	err = json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out)
	if resp.StatusCode == http.StatusForbidden {
		return "", fmt.Errorf("%w: %s", ErrRequesterRefused, out.Message)
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("token of the requester: HTTP %d %s", resp.StatusCode, out.Message)
	}
	if err != nil || out.AccessToken == "" {
		return "", fmt.Errorf("token of the requester: unreadable answer (%v)", err)
	}
	return "Bearer " + out.AccessToken, nil
}

// Outlives reports whether the credentials of an Authorization header are still good after d. It reads the expiry
// of a token that was verified when it arrived; personal access tokens do not say when they expire.
func Outlives(header string, d time.Duration) bool {
	token, ok := strings.CutPrefix(header, "Bearer ")
	if !ok {
		return false
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return strings.HasPrefix(token, "onto_pat_")
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	var claims struct {
		Exp float64 `json:"exp"`
	}
	return err == nil && json.Unmarshal(raw, &claims) == nil && time.Unix(int64(claims.Exp), 0).After(time.Now().Add(d))
}
