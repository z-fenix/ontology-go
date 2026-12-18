package main

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/oauth2"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/spec"
)

// profileName is the --profile flag (see newRootCmd).
var profileName string

func currentProfile() string {
	if profileName != "" {
		return profileName
	}
	if p := os.Getenv("ONTOCTL_PROFILE"); p != "" {
		return p
	}
	return "default"
}

// storedToken is the persisted part of an OAuth 2.0 token.
type storedToken struct {
	AccessToken  string    `json:"accessToken"`
	TokenType    string    `json:"tokenType,omitempty"`
	RefreshToken string    `json:"refreshToken,omitempty"`
	IDToken      string    `json:"idToken,omitempty"`
	Expiry       time.Time `json:"expiry,omitempty"`
}

// loginProfile is one `ontoctl login` session.
type loginProfile struct {
	Issuer   string      `json:"issuer"`
	ClientID string      `json:"clientId"`
	TokenURL string      `json:"tokenUrl"`
	Scopes   []string    `json:"scopes,omitempty"`
	Audience string      `json:"audience,omitempty"`
	Token    storedToken `json:"token"`
}

type credentialFile struct {
	Profiles map[string]*loginProfile `json:"profiles"`
}

// configDir is where ontoctl keeps credentials: $ONTOCTL_CONFIG_DIR, else <user config dir>/ontoctl.
func configDir() (string, error) {
	if d := os.Getenv("ONTOCTL_CONFIG_DIR"); d != "" {
		return d, nil
	}
	base, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "ontoctl"), nil
}

func credentialsPath() (string, error) {
	dir, err := configDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "credentials.json"), nil
}

func loadCredentials() (*credentialFile, error) {
	path, err := credentialsPath()
	if err != nil {
		return nil, err
	}
	cf := &credentialFile{Profiles: map[string]*loginProfile{}}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return cf, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, cf); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if cf.Profiles == nil {
		cf.Profiles = map[string]*loginProfile{}
	}
	return cf, nil
}

// saveCredentials writes the file readable by its owner only (0600), atomically.
func saveCredentials(cf *credentialFile) error {
	path, err := credentialsPath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(cf, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".credentials-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) //nolint:errcheck // gone after the rename
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

func (p *loginProfile) oauthConfig() *oauth2.Config {
	return &oauth2.Config{ClientID: p.ClientID, Scopes: p.Scopes,
		Endpoint: oauth2.Endpoint{TokenURL: p.TokenURL, AuthStyle: oauth2.AuthStyleInParams}}
}

func (t storedToken) oauth() *oauth2.Token {
	return &oauth2.Token{AccessToken: t.AccessToken, TokenType: t.TokenType, RefreshToken: t.RefreshToken, Expiry: t.Expiry}
}

func fromOAuth(t *oauth2.Token, prev storedToken) storedToken {
	st := storedToken{AccessToken: t.AccessToken, TokenType: t.TokenType, RefreshToken: t.RefreshToken, Expiry: t.Expiry,
		IDToken: prev.IDToken}
	if st.RefreshToken == "" {
		st.RefreshToken = prev.RefreshToken // most servers omit it when it did not rotate
	}
	if id, ok := t.Extra("id_token").(string); ok && id != "" {
		st.IDToken = id
	}
	return st
}

// errNotLoggedIn means there is neither ONTO_TOKEN nor a stored login.
var errNotLoggedIn = errors.New("not logged in")

// bearerToken returns the token for OMS and OpenFGA calls: $ONTO_TOKEN when set, else the
// access token of the login profile, refreshed (and saved) when it expired. Without either it
// returns "" and errNotLoggedIn; callers then send no Authorization header.
func bearerToken(ctx context.Context) (string, error) {
	if tok := strings.TrimSpace(os.Getenv("ONTO_API_TOKEN")); tok != "" {
		return tok, nil
	}
	if tok := strings.TrimSpace(os.Getenv("ONTO_TOKEN")); tok != "" {
		return tok, nil
	}
	cf, err := loadCredentials()
	if err != nil {
		return "", err
	}
	p := cf.Profiles[currentProfile()]
	if p == nil || p.Token.AccessToken == "" {
		return "", errNotLoggedIn
	}
	if p.Token.Expiry.IsZero() || time.Until(p.Token.Expiry) > 30*time.Second {
		return p.Token.AccessToken, nil
	}
	if p.Token.RefreshToken == "" {
		return "", fmt.Errorf("the login of profile %q expired; run `ontoctl login` again", currentProfile())
	}
	// Refresh now (the stored token counts as expired) and keep the result.
	expired := p.Token.oauth()
	expired.Expiry = time.Now().Add(-time.Minute)
	fresh, err := p.oauthConfig().TokenSource(ctx, expired).Token()
	if err != nil {
		return "", fmt.Errorf("refresh the login of profile %q (run `ontoctl login` again): %w", currentProfile(), err)
	}
	p.Token = fromOAuth(fresh, p.Token)
	if err := saveCredentials(cf); err != nil {
		return "", err
	}
	return p.Token.AccessToken, nil
}

// authorize adds the bearer token (if any) and the development X-Actor header to req.
func authorize(req *http.Request, actor string) error {
	tok, err := bearerToken(req.Context())
	switch {
	case err == nil:
		req.Header.Set("Authorization", "Bearer "+tok)
	case !errors.Is(err, errNotLoggedIn):
		return err
	}
	if actor == "" {
		actor = os.Getenv("ONTO_ACTOR")
	}
	setDevIdentity(req, actor)
	return nil
}

// setDevIdentity names the caller for services that trust identity headers (development only; production uses the
// bearer token). ONTO_ACTOR_GROUPS lists the groups, e.g. the OMS owner group needed to publish.
func setDevIdentity(req *http.Request, actor string) {
	if actor == "" {
		return
	}
	req.Header.Set("X-Actor", actor)
	if groups := os.Getenv("ONTO_ACTOR_GROUPS"); groups != "" {
		req.Header.Set("X-Actor-Groups", groups)
	}
}

// fetchCompiled reads the active (version 0) or a given compiled version from OMS. It returns
// nil without error when the ontology has no active version yet.
func fetchCompiled(ctx context.Context, omsURL, ontology string, version int64, actor string) (*spec.CompiledOntology, error) {
	u := fmt.Sprintf("%s/api/v1/ontologies/%s/compiled", strings.TrimRight(omsURL, "/"), url.PathEscape(ontology))
	if version > 0 {
		u += fmt.Sprintf("?version=%d", version)
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	if err := authorize(req, actor); err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("read the compiled ontology from OMS: %w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if resp.StatusCode == http.StatusNotFound && version == 0 {
		return nil, nil
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("OMS returned %s: %s", resp.Status, strings.TrimSpace(string(raw)))
	}
	var ont spec.CompiledOntology
	if err := json.Unmarshal(raw, &ont); err != nil {
		return nil, fmt.Errorf("decode the compiled ontology: %w", err)
	}
	return &ont, nil
}

// ---------- login ----------

type discovery struct {
	Issuer                      string   `json:"issuer"`
	AuthorizationEndpoint       string   `json:"authorization_endpoint"`
	TokenEndpoint               string   `json:"token_endpoint"`
	DeviceAuthorizationEndpoint string   `json:"device_authorization_endpoint"`
	ScopesSupported             []string `json:"scopes_supported"`
}

func insecureOK(u *url.URL) bool {
	h := u.Hostname()
	return h == "localhost" || h == "127.0.0.1" || h == "::1" || os.Getenv("ONTO_OIDC_ALLOW_HTTP") == "true"
}

func checkEndpoint(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "https" && !(u.Scheme == "http" && insecureOK(u))) {
		return fmt.Errorf("endpoint %q must be an https URL (http only for localhost or ONTO_OIDC_ALLOW_HTTP=true)", raw)
	}
	return nil
}

func discover(ctx context.Context, issuer string) (*discovery, error) {
	issuer = strings.TrimRight(issuer, "/")
	if err := checkEndpoint(issuer); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, issuer+"/.well-known/openid-configuration", nil)
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("OIDC discovery: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("OIDC discovery: %s", resp.Status)
	}
	var d discovery
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&d); err != nil {
		return nil, fmt.Errorf("OIDC discovery: %w", err)
	}
	if strings.TrimRight(d.Issuer, "/") != issuer {
		return nil, fmt.Errorf("OIDC discovery: issuer is %q, expected %q", d.Issuer, issuer)
	}
	if d.TokenEndpoint == "" {
		return nil, errors.New("OIDC discovery: no token_endpoint")
	}
	for _, e := range []string{d.TokenEndpoint, d.AuthorizationEndpoint, d.DeviceAuthorizationEndpoint} {
		if e != "" {
			if err := checkEndpoint(e); err != nil {
				return nil, err
			}
		}
	}
	return &d, nil
}

type loginOptions struct {
	issuer, clientID, audience, flow, listen string
	scopes                                   []string
	defaultScopes                            bool // scopes were not chosen by the user
	noBrowser                                bool
	timeout                                  time.Duration
}

func newLoginCmd(stdout, stderr io.Writer) *cobra.Command {
	var o loginOptions
	var scopes string
	cmd := &cobra.Command{
		Use:   "login",
		Short: "Sign in with OIDC and store the token for OMS and OpenFGA calls",
		Long: "Sign in to the identity provider and store the tokens (0600) under the user config\\n" +
			"directory ($ONTOCTL_CONFIG_DIR to override). publish, diff --against-server and fga then\\n" +
			"send the access token, refreshing it when it expires; $ONTO_TOKEN still takes precedence.\\n\\n" +
			"--flow device uses the device authorization grant (RFC 8628): open the printed URL on any\\n" +
			"device and enter the code. --flow browser uses the authorization code grant with PKCE and a\\n" +
			"redirect to http://127.0.0.1:<port>/callback (register it for the client). The default is\\n" +
			"device when the provider supports it, else browser.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			o.scopes = strings.Fields(strings.ReplaceAll(scopes, ",", " "))
			o.defaultScopes = !cmd.Flags().Changed("scopes") && os.Getenv("ONTO_CLI_SCOPES") == ""
			return runLogin(cmd.Context(), o, stdout, stderr)
		},
	}
	cmd.Flags().StringVar(&o.issuer, "issuer", os.Getenv("ONTO_OIDC_ISSUER"), "OIDC issuer URL (default $ONTO_OIDC_ISSUER)")
	cmd.Flags().StringVar(&o.clientID, "client-id", envOr("ONTO_CLI_CLIENT_ID", "ontoctl"), "public OAuth client id (default $ONTO_CLI_CLIENT_ID or ontoctl)")
	cmd.Flags().StringVar(&scopes, "scopes", envOr("ONTO_CLI_SCOPES", "openid profile offline_access"), "requested scopes (default $ONTO_CLI_SCOPES); ontology:read and ontology:write are added when the provider offers them")
	cmd.Flags().StringVar(&o.audience, "audience", os.Getenv("ONTO_CLI_AUDIENCE"),
		"audience parameter for providers that need one to issue API tokens (default $ONTO_CLI_AUDIENCE)")
	cmd.Flags().StringVar(&o.flow, "flow", "auto", "auto|device|browser")
	cmd.Flags().StringVar(&o.listen, "listen", "127.0.0.1:0", "browser flow: local address for the redirect")
	cmd.Flags().BoolVar(&o.noBrowser, "no-browser", false, "browser flow: print the URL instead of opening a browser")
	cmd.Flags().DurationVar(&o.timeout, "timeout", 5*time.Minute, "how long to wait for the sign-in")
	return cmd
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func runLogin(ctx context.Context, o loginOptions, stdout, stderr io.Writer) error {
	if o.issuer == "" {
		return errors.New("--issuer (or ONTO_OIDC_ISSUER) is required")
	}
	if o.clientID == "" {
		return errors.New("--client-id is required")
	}
	d, err := discover(ctx, o.issuer)
	if err != nil {
		return err
	}
	if o.defaultScopes {
		for _, s := range []string{auth.ScopeOntologyRead, auth.ScopeOntologyWrite} { // the platform's own IAM requires them
			if slices.Contains(d.ScopesSupported, s) {
				o.scopes = append(o.scopes, s)
			}
		}
	}
	cfg := &oauth2.Config{ClientID: o.clientID, Scopes: o.scopes,
		Endpoint: oauth2.Endpoint{AuthURL: d.AuthorizationEndpoint, TokenURL: d.TokenEndpoint,
			DeviceAuthURL: d.DeviceAuthorizationEndpoint, AuthStyle: oauth2.AuthStyleInParams}}
	var extra []oauth2.AuthCodeOption
	if o.audience != "" {
		extra = append(extra, oauth2.SetAuthURLParam("audience", o.audience))
	}
	flow := o.flow
	if flow == "auto" {
		flow = "browser"
		if d.DeviceAuthorizationEndpoint != "" {
			flow = "device"
		}
	}
	ctx, cancel := context.WithTimeout(ctx, o.timeout)
	defer cancel()
	var tok *oauth2.Token
	switch flow {
	case "device":
		if d.DeviceAuthorizationEndpoint == "" {
			return errors.New("the provider does not support the device flow (no device_authorization_endpoint); use --flow browser")
		}
		tok, err = deviceLogin(ctx, cfg, extra, stderr)
	case "browser":
		if d.AuthorizationEndpoint == "" {
			return errors.New("the provider has no authorization_endpoint; use --flow device")
		}
		tok, err = browserLogin(ctx, cfg, extra, o, stderr)
	default:
		return fmt.Errorf("unknown --flow %q (want auto|device|browser)", o.flow)
	}
	if err != nil {
		return err
	}
	cf, err := loadCredentials()
	if err != nil {
		return err
	}
	p := &loginProfile{Issuer: strings.TrimRight(o.issuer, "/"), ClientID: o.clientID, TokenURL: d.TokenEndpoint,
		Scopes: o.scopes, Audience: o.audience}
	p.Token = fromOAuth(tok, storedToken{})
	cf.Profiles[currentProfile()] = p
	if err := saveCredentials(cf); err != nil {
		return err
	}
	who := "unknown subject"
	if c := tokenClaims(p.Token); c["sub"] != nil {
		who = fmt.Sprint(c["sub"])
	}
	fmt.Fprintf(stdout, "logged in to %s as %s (profile %q)\n", p.Issuer, who, currentProfile())
	return nil
}

func deviceLogin(ctx context.Context, cfg *oauth2.Config, extra []oauth2.AuthCodeOption, stderr io.Writer) (*oauth2.Token, error) {
	da, err := cfg.DeviceAuth(ctx, extra...)
	if err != nil {
		return nil, fmt.Errorf("device authorization: %w", err)
	}
	if da.VerificationURIComplete != "" {
		fmt.Fprintf(stderr, "Open %s\nand confirm the code %s to sign in.\n", da.VerificationURIComplete, da.UserCode)
	} else {
		fmt.Fprintf(stderr, "Open %s\nand enter the code %s to sign in.\n", da.VerificationURI, da.UserCode)
	}
	tok, err := cfg.DeviceAccessToken(ctx, da, extra...)
	if err != nil {
		return nil, fmt.Errorf("device sign-in: %w", err)
	}
	return tok, nil
}

func randomString(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

func browserLogin(ctx context.Context, cfg *oauth2.Config, extra []oauth2.AuthCodeOption, o loginOptions, stderr io.Writer) (*oauth2.Token, error) {
	ln, err := net.Listen("tcp", o.listen)
	if err != nil {
		return nil, fmt.Errorf("listen for the redirect: %w", err)
	}
	defer ln.Close()
	cfg.RedirectURL = "http://" + ln.Addr().String() + "/callback"
	verifier := oauth2.GenerateVerifier()
	state := randomString(24)
	authURL := cfg.AuthCodeURL(state, append([]oauth2.AuthCodeOption{oauth2.S256ChallengeOption(verifier)}, extra...)...)

	type result struct {
		code string
		err  error
	}
	done := make(chan result, 1)
	srv := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/callback" {
			http.NotFound(w, r)
			return
		}
		q := r.URL.Query()
		var res result
		switch {
		case q.Get("state") != state:
			res.err = errors.New("the redirect carried an unexpected state (possible CSRF); try again")
		case q.Get("error") != "":
			res.err = fmt.Errorf("sign-in failed: %s %s", q.Get("error"), q.Get("error_description"))
		case q.Get("code") == "":
			res.err = errors.New("the redirect carried no authorization code")
		default:
			res.code = q.Get("code")
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		if res.err != nil {
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprintln(w, "ontoctl: "+res.err.Error())
		} else {
			fmt.Fprintln(w, "ontoctl: signed in. You can close this window.")
		}
		select {
		case done <- res:
		default:
		}
	})}
	go func() { _ = srv.Serve(ln) }()
	defer srv.Close()

	fmt.Fprintf(stderr, "Sign in at:\n%s\n", authURL)
	if !o.noBrowser {
		if err := openBrowser(authURL); err != nil {
			fmt.Fprintf(stderr, "(could not open a browser: %v)\n", err)
		}
	}
	select {
	case <-ctx.Done():
		return nil, fmt.Errorf("sign-in timed out: %w", ctx.Err())
	case res := <-done:
		if res.err != nil {
			return nil, res.err
		}
		tok, err := cfg.Exchange(ctx, res.code, oauth2.VerifierOption(verifier))
		if err != nil {
			return nil, fmt.Errorf("exchange the authorization code: %w", err)
		}
		return tok, nil
	}
}

// openBrowser opens u in the default browser (a variable so tests can play the browser).
var openBrowser = func(u string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", u)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", u)
	default:
		cmd = exec.Command("xdg-open", u)
	}
	return cmd.Start()
}

// ---------- logout / whoami ----------

func newLogoutCmd(stdout io.Writer) *cobra.Command {
	return &cobra.Command{
		Use:   "logout",
		Short: "Forget the stored login of the profile",
		Args:  cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			cf, err := loadCredentials()
			if err != nil {
				return err
			}
			if _, ok := cf.Profiles[currentProfile()]; !ok {
				fmt.Fprintf(stdout, "profile %q is not logged in\n", currentProfile())
				return nil
			}
			delete(cf.Profiles, currentProfile())
			if err := saveCredentials(cf); err != nil {
				return err
			}
			fmt.Fprintf(stdout, "logged out (profile %q)\n", currentProfile())
			return nil
		},
	}
}

// tokenClaims decodes the payload of the access token (or else the ID token) without verifying
// it: for display only. Opaque tokens yield nil.
func tokenClaims(t storedToken) map[string]any {
	for _, raw := range []string{t.AccessToken, t.IDToken} {
		parts := strings.Split(raw, ".")
		if len(parts) != 3 {
			continue
		}
		b, err := base64.RawURLEncoding.DecodeString(parts[1])
		if err != nil {
			continue
		}
		var c map[string]any
		if json.Unmarshal(b, &c) == nil {
			return c
		}
	}
	return nil
}

func newWhoamiCmd(stdout io.Writer) *cobra.Command {
	var format string
	cmd := &cobra.Command{
		Use:   "whoami",
		Short: "Show who the stored login is for (claims are decoded, not verified)",
		Args:  cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			cf, err := loadCredentials()
			if err != nil {
				return err
			}
			p := cf.Profiles[currentProfile()]
			if p == nil {
				if os.Getenv("ONTO_TOKEN") != "" {
					fmt.Fprintln(stdout, "using $ONTO_TOKEN (no stored login)")
					return nil
				}
				return fmt.Errorf("profile %q is not logged in; run `ontoctl login`", currentProfile())
			}
			claims := tokenClaims(p.Token)
			info := map[string]any{"profile": currentProfile(), "issuer": p.Issuer, "clientId": p.ClientID,
				"expiry": p.Token.Expiry, "refreshable": p.Token.RefreshToken != "", "claims": claims}
			if format == "json" {
				enc := json.NewEncoder(stdout)
				enc.SetIndent("", "  ")
				return enc.Encode(info)
			}
			fmt.Fprintf(stdout, "profile:  %s\nissuer:   %s\nclient:   %s\n", currentProfile(), p.Issuer, p.ClientID)
			for _, k := range []string{"sub", "preferred_username", "email", "aud", "act"} {
				if v, ok := claims[k]; ok {
					fmt.Fprintf(stdout, "%-9s %v\n", k+":", v)
				}
			}
			if groups, ok := claims["groups"].([]any); ok {
				names := make([]string, 0, len(groups))
				for _, g := range groups {
					names = append(names, fmt.Sprint(g))
				}
				sort.Strings(names)
				fmt.Fprintf(stdout, "groups:   %s\n", strings.Join(names, ", "))
			}
			switch {
			case p.Token.Expiry.IsZero():
				fmt.Fprintln(stdout, "expires:  never")
			case time.Until(p.Token.Expiry) > 0:
				fmt.Fprintf(stdout, "expires:  in %s", time.Until(p.Token.Expiry).Round(time.Second))
				if p.Token.RefreshToken != "" {
					fmt.Fprint(stdout, " (refreshed automatically)")
				}
				fmt.Fprintln(stdout)
			case p.Token.RefreshToken != "":
				fmt.Fprintln(stdout, "expires:  expired; refreshed on the next call")
			default:
				fmt.Fprintln(stdout, "expires:  expired; run `ontoctl login`")
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&format, "format", "text", "output format: text|json")
	return cmd
}
