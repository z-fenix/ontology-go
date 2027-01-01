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
	ApprovalOfAction   = "action"    // an approval request of the action service
	ApprovalOfAgent    = "agent"     // an approval an agent session waits for
	ApprovalOfWorkflow = "workflow"  // a workflow run whose current approval step has been decided
	ScheduledExecution = "scheduled" // a scheduled action that is due, whether it needed an approval or not
)

// ErrRequesterNeeded means that only the requester, with a token of their own, can have an approved request
// carried out: the identity provider issues none on their behalf.
var ErrRequesterNeeded = errors.New("the requester has to sign in to carry out the approved request")

// ErrRequesterRefused means that the request must not be carried out for its requester any more, for example
// because the account was disabled.
var ErrRequesterRefused = errors.New("the requester may not act any more")

// AutomationIDPrefix starts the ID of an automation, which acts as a service of its own: automate:<name>.
const AutomationIDPrefix = "automate:"

// ApplicationIDPrefix starts the ID of an application that signs in as itself: client:<client ID>.
const ApplicationIDPrefix = "client:"

// RequesterTokens obtains the credentials with which a service carries out an approved request as its requester,
// whose own token has usually expired by then, and those of automations, which have no token of their own.
type RequesterTokens struct {
	IAMURL       string
	ServiceToken string
	// Unverified is set in development mode, where services trust X-Actor headers and need no token.
	Unverified bool
	HTTP       *http.Client
}

// ErrNoAutomationTokens means that automations cannot sign in to other services: only the built-in IAM issues tokens
// for them.
var ErrNoAutomationTokens = errors.New("automations can only sign in with the built-in IAM (ONTO_IAM_URL and ONTO_IAM_SERVICE_TOKEN)")

// RequesterTokensFromEnv reads the same configuration as FromEnv.
func RequesterTokensFromEnv() *RequesterTokens {
	return &RequesterTokens{
		IAMURL:       strings.TrimRight(strings.TrimSpace(os.Getenv("ONTO_IAM_URL")), "/"),
		ServiceToken: strings.TrimSpace(os.Getenv("ONTO_IAM_SERVICE_TOKEN")),
		Unverified:   os.Getenv("ONTO_AUTH_DEV_HEADERS") == "true",
		HTTP:         &http.Client{Timeout: 5 * time.Second},
	}
}

// Available reports whether tokens can be obtained at all, or are not needed.
func (t *RequesterTokens) Available() bool {
	return t != nil && (t.Unverified || (t.IAMURL != "" && t.ServiceToken != ""))
}

// Header returns the Authorization header for the approved request of ctx's organization; it is empty when none is
// needed. ErrRequesterNeeded is returned without the built-in IAM.
func (t *RequesterTokens) Header(ctx context.Context, kind, approvalID string) (string, error) {
	if t == nil || t.Unverified {
		return "", nil
	}
	if !t.Available() {
		return "", ErrRequesterNeeded
	}
	return t.issue(ctx, "token of the requester", "/api/v1/iam/approval-token", map[string]string{"kind": kind, "approvalId": approvalID})
}

// AutomationHeader returns the Authorization header with which an automation of ctx's organization reads the ontology.
// ErrNoAutomationTokens is returned without the built-in IAM, and an empty header in development mode.
func (t *RequesterTokens) AutomationHeader(ctx context.Context, ontology, automation string) (string, error) {
	if !t.Available() {
		return "", ErrNoAutomationTokens
	}
	if t.Unverified {
		return "", nil
	}
	return t.issue(ctx, "token of the automation", "/api/v1/iam/automation-token", map[string]string{"ontology": ontology, "automation": automation})
}

// ErrNoComputeModuleTokens means managed compute modules require the built-in IAM service (ONTO_IAM_URL + ONTO_IAM_SERVICE_TOKEN).
var ErrNoComputeModuleTokens = errors.New("compute modules require built-in IAM token issuance (ONTO_IAM_URL and ONTO_IAM_SERVICE_TOKEN)")

// ComputeModuleToken requests a short-lived 15-minute RS256 JWT for a managed Compute Module bound to principalID.
// When IAM refuses issuance with HTTP 403 (inactive principal, revoked ontology grant, or suspended org), revoked=true is returned.
func (t *RequesterTokens) ComputeModuleToken(ctx context.Context, ontology, principalID, moduleName string) (token string, expiresAt time.Time, revoked bool, err error) {
	if t == nil || t.IAMURL == "" || t.ServiceToken == "" {
		return "", time.Time{}, false, ErrNoComputeModuleTokens
	}
	payload := map[string]string{
		"orgId":       tenant.OrgFrom(ctx),
		"ontology":    ontology,
		"principalId": principalID,
		"moduleName":  moduleName,
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return "", time.Time{}, false, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.IAMURL+"/api/v1/iam/compute-module-token", bytes.NewReader(body))
	if err != nil {
		return "", time.Time{}, false, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+t.ServiceToken)
	cli := t.HTTP
	if cli == nil {
		cli = &http.Client{Timeout: 5 * time.Second}
	}
	resp, err := cli.Do(req)
	if err != nil {
		return "", time.Time{}, false, fmt.Errorf("compute module token: %w", err)
	}
	defer resp.Body.Close()
	var out struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
		ErrorCode   string `json:"errorCode"`
		Message     string `json:"message"`
	}
	decErr := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out)
	if resp.StatusCode == http.StatusForbidden {
		msg := out.Message
		if out.ErrorCode != "" {
			msg = out.ErrorCode + ": " + msg
		}
		return "", time.Time{}, true, fmt.Errorf("%w: %s", ErrRequesterRefused, msg)
	}
	if resp.StatusCode != http.StatusOK {
		return "", time.Time{}, false, fmt.Errorf("compute module token: HTTP %d %s", resp.StatusCode, out.Message)
	}
	if decErr != nil || out.AccessToken == "" {
		return "", time.Time{}, false, fmt.Errorf("compute module token: unreadable response (%v)", decErr)
	}
	ttl := time.Duration(out.ExpiresIn) * time.Second
	if ttl <= 0 {
		ttl = 15 * time.Minute
	}
	exp := time.Now().UTC().Add(ttl)
	if claims, ok := unverifiedClaims(out.AccessToken); ok {
		if rawExp, ok := claims["exp"].(float64); ok && rawExp > 0 {
			exp = time.Unix(int64(rawExp), 0).UTC()
		}
	}
	return out.AccessToken, exp, false, nil
}

// issue asks iam-service for a token in ctx's organization; what names the token in errors.
func (t *RequesterTokens) issue(ctx context.Context, what, path string, request map[string]string) (string, error) {
	request["orgId"] = tenant.OrgFrom(ctx)
	body, err := json.Marshal(request)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.IAMURL+path, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+t.ServiceToken)
	resp, err := t.HTTP.Do(req)
	if err != nil {
		return "", fmt.Errorf("%s: %w", what, err)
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
		return "", fmt.Errorf("%s: HTTP %d %s", what, resp.StatusCode, out.Message)
	}
	if err != nil || out.AccessToken == "" {
		return "", fmt.Errorf("%s: unreadable answer (%v)", what, err)
	}
	return "Bearer " + out.AccessToken, nil
}

// Requester returns the requester of a request with the rights they have now, and the Authorization header that Header
// returns for it. The errors are those of Header; there is no requester to ask about in development mode.
func (t *RequesterTokens) Requester(ctx context.Context, kind, id string) (Principal, string, error) {
	header, err := t.Header(ctx, kind, id)
	if err != nil {
		return Principal{}, "", err
	}
	claims, ok := unverifiedClaims(strings.TrimPrefix(header, "Bearer ")) // it comes from iam-service itself
	if !ok {
		return Principal{}, "", errors.New("token of the requester: unreadable")
	}
	p, err := Mapping{RequireOrgClaim: true}.Principal(claims)
	return p, header, err
}

// unverifiedClaims reads the claims of a token without checking its signature.
func unverifiedClaims(token string) (Claims, bool) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil, false
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	var claims Claims
	return claims, err == nil && json.Unmarshal(raw, &claims) == nil
}

// Outlives reports whether the credentials of an Authorization header are still good after d. It reads the expiry
// of a token that was verified when it arrived; personal access tokens do not say when they expire.
func Outlives(header string, d time.Duration) bool {
	token, ok := strings.CutPrefix(header, "Bearer ")
	if !ok {
		return false
	}
	claims, ok := unverifiedClaims(token)
	if !ok {
		return strings.HasPrefix(token, "onto_pat_")
	}
	exp, _ := claims["exp"].(float64)
	return time.Unix(int64(exp), 0).After(time.Now().Add(d))
}
