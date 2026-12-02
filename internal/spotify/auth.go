package spotify

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const DefaultAccountsURL = "https://accounts.spotify.com"

// Scopes are the OAuth scopes spindle asks for: read access to the library,
// follows, top items, history and playlists, and write access to playlists
// (only managed playlists are ever written).
var Scopes = []string{
	"user-library-read",
	"user-follow-read",
	"user-top-read",
	"user-read-recently-played",
	"playlist-read-private",
	"playlist-read-collaborative",
	"playlist-modify-private",
	"playlist-modify-public",
	"user-library-modify",
}

type Auth struct {
	ClientID    string
	AccountsURL string
	HTTP        *http.Client
	Now         func() time.Time
}

func (a *Auth) accounts() string {
	if a.AccountsURL != "" {
		return strings.TrimRight(a.AccountsURL, "/")
	}
	return DefaultAccountsURL
}

func (a *Auth) httpClient() *http.Client {
	if a.HTTP != nil {
		return a.HTTP
	}
	return &http.Client{Timeout: 30 * time.Second}
}

func (a *Auth) now() time.Time {
	if a.Now != nil {
		return a.Now()
	}
	return time.Now()
}

func RedirectURI(port int) string {
	return fmt.Sprintf("http://127.0.0.1:%d/callback", port)
}

func (a *Auth) AuthorizeURL(redirectURI, state, challenge string) string {
	q := url.Values{
		"client_id":             {a.ClientID},
		"response_type":         {"code"},
		"redirect_uri":          {redirectURI},
		"state":                 {state},
		"scope":                 {strings.Join(Scopes, " ")},
		"code_challenge_method": {"S256"},
		"code_challenge":        {challenge},
	}
	return a.accounts() + "/authorize?" + q.Encode()
}

// Login runs the PKCE authorization-code flow: it listens on
// 127.0.0.1:port, sends the user to Spotify's consent page through open, and
// exchanges the returned code for a token.
func (a *Auth) Login(ctx context.Context, port int, open func(string) error, w io.Writer) (*Token, error) {
	if a.ClientID == "" {
		return nil, ErrNoClientID
	}
	verifier, err := randomString(64)
	if err != nil {
		return nil, err
	}
	state, err := randomString(16)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])

	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return nil, fmt.Errorf("listening for the login callback on port %d: %w", port, err)
	}
	redirect := RedirectURI(ln.Addr().(*net.TCPAddr).Port)

	type result struct {
		code string
		err  error
	}
	done := make(chan result, 1)
	mux := http.NewServeMux()
	mux.HandleFunc("/callback", func(rw http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("state") != state {
			// A stale tab or stray request: refuse it but keep waiting.
			http.Error(rw, "spindle: this login link is stale; use the most recent one", http.StatusBadRequest)
			return
		}
		var res result
		switch {
		case q.Get("error") != "":
			res.err = fmt.Errorf("spotify refused the login: %s", q.Get("error"))
		case q.Get("code") == "":
			res.err = errors.New("login callback had no code")
		default:
			res.code = q.Get("code")
		}
		if res.err != nil {
			http.Error(rw, "spindle: "+res.err.Error(), http.StatusBadRequest)
		} else {
			fmt.Fprintln(rw, "spindle: logged in. You can close this tab.")
		}
		select {
		case done <- res:
		default:
		}
	})
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go srv.Serve(ln)
	defer srv.Close()

	authURL := a.AuthorizeURL(redirect, state, challenge)
	fmt.Fprintf(w, "Log in to Spotify in your browser. If it does not open, visit:\n\n  %s\n\nWaiting for the callback on %s ...\n", authURL, redirect)
	if open != nil {
		if err := open(authURL); err != nil {
			fmt.Fprintf(w, "(could not open a browser: %v)\n", err)
		}
	}

	var res result
	select {
	case <-ctx.Done():
		return nil, fmt.Errorf("waiting for login: %w", ctx.Err())
	case res = <-done:
	}
	if res.err != nil {
		return nil, res.err
	}
	return a.tokenRequest(ctx, url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {res.code},
		"redirect_uri":  {redirect},
		"client_id":     {a.ClientID},
		"code_verifier": {verifier},
	})
}

// Refresh trades a refresh token for a new access token. Spotify may or may
// not rotate the refresh token; callers keep the old one when none is returned.
func (a *Auth) Refresh(ctx context.Context, refreshToken string) (*Token, error) {
	if a.ClientID == "" {
		return nil, ErrNoClientID
	}
	return a.tokenRequest(ctx, url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {refreshToken},
		"client_id":     {a.ClientID},
	})
}

func (a *Auth) tokenRequest(ctx context.Context, form url.Values) (*Token, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.accounts()+"/api/token", strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := a.httpClient().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	var tr struct {
		AccessToken      string `json:"access_token"`
		TokenType        string `json:"token_type"`
		Scope            string `json:"scope"`
		ExpiresIn        int    `json:"expires_in"`
		RefreshToken     string `json:"refresh_token"`
		Error            string `json:"error"`
		ErrorDescription string `json:"error_description"`
	}
	if err := json.Unmarshal(body, &tr); err != nil && resp.StatusCode == http.StatusOK {
		return nil, fmt.Errorf("decoding token response: %w", err)
	}
	if resp.StatusCode != http.StatusOK || tr.AccessToken == "" {
		if tr.Error == "invalid_grant" {
			return nil, fmt.Errorf("%w: %s", ErrReauth, tr.ErrorDescription)
		}
		msg := tr.ErrorDescription
		if msg == "" {
			msg = tr.Error
		}
		if msg == "" {
			msg = strings.TrimSpace(string(body))
		}
		return nil, fmt.Errorf("token request failed (%d): %s", resp.StatusCode, msg)
	}
	return &Token{
		AccessToken:  tr.AccessToken,
		TokenType:    tr.TokenType,
		Scope:        tr.Scope,
		RefreshToken: tr.RefreshToken,
		ExpiresAt:    a.now().Add(time.Duration(tr.ExpiresIn) * time.Second).UTC(),
	}, nil
}

func randomString(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b)[:n], nil
}
