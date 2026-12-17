package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/acme/ontology/internal/auth"
)

func runCLILogin(args []string) {
	fs := flag.NewFlagSet("login", flag.ExitOnError)
	iamURL := fs.String("iam", envOr("ONTO_IAM_URL", "http://127.0.0.1:8087"), "IAM service URL")
	clientID := fs.String("client-id", "ontology-cli", "OAuth2 client ID")
	username := fs.String("username", "", "Optional username for direct password login (omit to use RFC 8628 browser Device Flow)")
	password := fs.String("password", "", "Password when --username is specified")
	mfaCode := fs.String("mfa", "", "Optional 6-digit TOTP MFA code")
	_ = fs.Parse(args)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	var (
		creds *auth.CLICredentials
		err   error
	)
	if strings.TrimSpace(*username) != "" {
		creds, err = auth.PasswordLogin(ctx, *iamURL, *clientID, *username, *password, *mfaCode)
	} else {
		creds, err = auth.DeviceLogin(ctx, *iamURL, *clientID, func(userCode, verifyURI, completeURI string) {
			fmt.Printf("Open the following URL in your browser to authorize onto-agent:\n\n  %s\n\nOr visit %s and enter code: %s\n\nWaiting for browser approval...\n", completeURI, verifyURI, userCode)
		})
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "login failed: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("Logged in as %s (%s) via %s\nCredentials saved with mode 0600.\n", creds.Username, creds.DisplayName, creds.Issuer)
}

func runCLILogout() {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := auth.ClearCLICredentials(ctx); err != nil {
		fmt.Fprintf(os.Stderr, "logout failed: %v\n", err)
		os.Exit(1)
	}
	fmt.Println("Logged out and removed saved CLI credentials.")
}

func runCLIWhoami() {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	tok, creds, err := auth.LoadCLIBearerToken(ctx)
	if err != nil || tok == "" {
		fmt.Fprintln(os.Stderr, "Not logged in. Run `onto-agent login` or set ONTO_API_TOKEN.")
		os.Exit(1)
	}
	iamURL := envOr("ONTO_IAM_URL", "http://127.0.0.1:8087")
	if creds != nil && creds.Issuer != "" {
		iamURL = creds.Issuer
	}
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(iamURL, "/")+"/oauth/userinfo", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
	if err != nil {
		fmt.Fprintf(os.Stderr, "userinfo failed: %v\n", err)
		os.Exit(1)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		fmt.Fprintf(os.Stderr, "token rejected by IAM (HTTP %d); run `onto-agent login` again\n", resp.StatusCode)
		os.Exit(1)
	}
	var info map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&info)
	b, _ := json.MarshalIndent(info, "", "  ")
	fmt.Println(string(b))
}
