package auth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// CLICredentials stores persisted OAuth2 tokens for onto-agent / CLI tools (`~/.ontology/credentials.json`, mode 0600).
type CLICredentials struct {
	Issuer       string    `json:"issuer"`
	ClientID     string    `json:"clientId"`
	Username     string    `json:"username"`
	DisplayName  string    `json:"displayName,omitempty"`
	AccessToken  string    `json:"accessToken"`
	RefreshToken string    `json:"refreshToken,omitempty"`
	ExpiresAt    time.Time `json:"expiresAt"`
}

// DefaultCLICredentialsPath returns `~/.ontology/credentials.json` (or `$ONTO_CLI_CREDENTIALS`).
func DefaultCLICredentialsPath() (string, error) {
	if p := strings.TrimSpace(os.Getenv("ONTO_CLI_CREDENTIALS")); p != "" {
		return p, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".ontology", "credentials.json"), nil
}

// LoadCLICredentials reads persisted CLI credentials from disk.
func LoadCLICredentials() (*CLICredentials, error) {
	path, err := DefaultCLICredentialsPath()
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var c CLICredentials
	if err := json.Unmarshal(raw, &c); err != nil {
		return nil, err
	}
	return &c, nil
}

// SaveCLICredentials atomically persists CLI credentials with mode 0600.
func SaveCLICredentials(c *CLICredentials) error {
	path, err := DefaultCLICredentialsPath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o600)
}

// ClearCLICredentials revokes the saved refresh token (best effort) and removes the credentials file.
func ClearCLICredentials(ctx context.Context) error {
	if cur, err := LoadCLICredentials(); err == nil && cur.Issuer != "" && cur.RefreshToken != "" {
		cli := &http.Client{Timeout: 5 * time.Second}
		form := url.Values{"token": {cur.RefreshToken}, "client_id": {cur.ClientID}}
		req, _ := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(cur.Issuer, "/")+"/oauth/revoke", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if resp, err := cli.Do(req); err == nil {
			resp.Body.Close()
		}
	}
	path, err := DefaultCLICredentialsPath()
	if err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// LoadCLIBearerToken returns a ready-to-use bearer token:
// 1. $ONTO_API_TOKEN (supports `onto_pat_*` PATs or JWTs directly)
// 2. ~/.ontology/credentials.json (automatically refreshing via refresh_token when near expiry)
func LoadCLIBearerToken(ctx context.Context) (string, *CLICredentials, error) {
	if tok := strings.TrimSpace(os.Getenv("ONTO_API_TOKEN")); tok != "" {
		return tok, nil, nil
	}
	creds, err := LoadCLICredentials()
	if err != nil {
		return "", nil, err
	}
	if creds.AccessToken != "" && time.Now().Add(60*time.Second).Before(creds.ExpiresAt) {
		return creds.AccessToken, creds, nil
	}
	if creds.RefreshToken != "" && creds.Issuer != "" {
		refreshed, rerr := RefreshCLICredentials(ctx, creds)
		if rerr == nil {
			_ = SaveCLICredentials(refreshed)
			return refreshed.AccessToken, refreshed, nil
		}
	}
	return creds.AccessToken, creds, nil
}

// RefreshCLICredentials exchanges a refresh token for a fresh Access/Refresh token pair.
func RefreshCLICredentials(ctx context.Context, cur *CLICredentials) (*CLICredentials, error) {
	cli := &http.Client{Timeout: 10 * time.Second}
	form := url.Values{
		"grant_type":    {"refresh_token"},
		"client_id":     {cur.ClientID},
		"refresh_token": {cur.RefreshToken},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(cur.Issuer, "/")+"/oauth/token", strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := cli.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return nil, fmt.Errorf("refresh token failed HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var tok struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int    `json:"expires_in"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&tok); err != nil {
		return nil, err
	}
	next := *cur
	next.AccessToken = tok.AccessToken
	if tok.RefreshToken != "" {
		next.RefreshToken = tok.RefreshToken
	}
	if tok.ExpiresIn <= 0 {
		tok.ExpiresIn = 900
	}
	next.ExpiresAt = time.Now().UTC().Add(time.Duration(tok.ExpiresIn) * time.Second)
	return &next, nil
}

// DeviceLogin performs an RFC 8628 Device Authorization Flow against iamURL.
func DeviceLogin(ctx context.Context, iamURL, clientID string, notify func(userCode, verifyURI, completeURI string)) (*CLICredentials, error) {
	iamURL = strings.TrimRight(strings.TrimSpace(iamURL), "/")
	if iamURL == "" {
		iamURL = "http://127.0.0.1:8087"
	}
	if clientID == "" {
		clientID = "ontology-cli"
	}
	cli := &http.Client{Timeout: 15 * time.Second}
	form := url.Values{"client_id": {clientID}, "scope": {"openid profile email groups offline_access ontology:read ontology:write"}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, iamURL+"/oauth/device_authorization", strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := cli.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return nil, fmt.Errorf("device_authorization HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var dev struct {
		DeviceCode              string `json:"device_code"`
		UserCode                string `json:"user_code"`
		VerificationURI         string `json:"verification_uri"`
		VerificationURIComplete string `json:"verification_uri_complete"`
		ExpiresIn               int    `json:"expires_in"`
		Interval                int    `json:"interval"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&dev); err != nil {
		return nil, err
	}
	if notify != nil {
		notify(dev.UserCode, dev.VerificationURI, dev.VerificationURIComplete)
	}
	interval := time.Duration(dev.Interval) * time.Second
	if interval < time.Second {
		interval = 2 * time.Second
	}
	deadline := time.Now().Add(time.Duration(dev.ExpiresIn) * time.Second)
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(interval):
		}
		pform := url.Values{
			"grant_type":  {"urn:ietf:params:oauth:grant-type:device_code"},
			"client_id":   {clientID},
			"device_code": {dev.DeviceCode},
		}
		preq, _ := http.NewRequestWithContext(ctx, http.MethodPost, iamURL+"/oauth/token", strings.NewReader(pform.Encode()))
		preq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		presp, err := cli.Do(preq)
		if err != nil {
			continue
		}
		raw, _ := io.ReadAll(io.LimitReader(presp.Body, 2<<20))
		presp.Body.Close()
		if presp.StatusCode == http.StatusOK {
			var tok struct {
				AccessToken  string `json:"access_token"`
				RefreshToken string `json:"refresh_token"`
				ExpiresIn    int    `json:"expires_in"`
			}
			if err := json.Unmarshal(raw, &tok); err != nil {
				return nil, err
			}
			creds := &CLICredentials{
				Issuer:       iamURL,
				ClientID:     clientID,
				AccessToken:  tok.AccessToken,
				RefreshToken: tok.RefreshToken,
				ExpiresAt:    time.Now().UTC().Add(time.Duration(tok.ExpiresIn) * time.Second),
			}
			populateUserInfo(ctx, cli, iamURL, creds)
			_ = SaveCLICredentials(creds)
			return creds, nil
		}
		var oauthErr struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(raw, &oauthErr)
		if oauthErr.Error == "authorization_pending" || oauthErr.Error == "slow_down" {
			continue
		}
		return nil, fmt.Errorf("device login failed: %s", strings.TrimSpace(string(raw)))
	}
	return nil, errors.New("device authorization timed out")
}

// PasswordLogin authenticates via password grant and persists CLI credentials.
func PasswordLogin(ctx context.Context, iamURL, clientID, username, password, mfaCode string) (*CLICredentials, error) {
	iamURL = strings.TrimRight(strings.TrimSpace(iamURL), "/")
	if iamURL == "" {
		iamURL = "http://127.0.0.1:8087"
	}
	if clientID == "" {
		clientID = "ontology-cli"
	}
	cli := &http.Client{Timeout: 15 * time.Second}
	form := url.Values{
		"grant_type": {"password"},
		"client_id":  {clientID},
		"username":   {username},
		"password":   {password},
		"scope":      {"openid profile email groups offline_access ontology:read ontology:write"},
	}
	if mfaCode != "" {
		form.Set("mfa_code", mfaCode)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, iamURL+"/oauth/token", strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := cli.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("login failed HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var tok struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int    `json:"expires_in"`
	}
	if err := json.Unmarshal(raw, &tok); err != nil {
		return nil, err
	}
	creds := &CLICredentials{
		Issuer:       iamURL,
		ClientID:     clientID,
		Username:     username,
		AccessToken:  tok.AccessToken,
		RefreshToken: tok.RefreshToken,
		ExpiresAt:    time.Now().UTC().Add(time.Duration(tok.ExpiresIn) * time.Second),
	}
	populateUserInfo(ctx, cli, iamURL, creds)
	_ = SaveCLICredentials(creds)
	return creds, nil
}

func populateUserInfo(ctx context.Context, cli *http.Client, iamURL string, creds *CLICredentials) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, iamURL+"/oauth/userinfo", nil)
	if err != nil {
		return
	}
	req.Header.Set("Authorization", "Bearer "+creds.AccessToken)
	resp, err := cli.Do(req)
	if err != nil {
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		var ui struct {
			Sub  string `json:"sub"`
			Name string `json:"name"`
		}
		if json.NewDecoder(resp.Body).Decode(&ui) == nil {
			if ui.Sub != "" {
				creds.Username = ui.Sub
			}
			creds.DisplayName = ui.Name
		}
	}
}
