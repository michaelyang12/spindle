package cli

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/michaelyang12/spindle/internal/contract"
	"github.com/michaelyang12/spindle/internal/spotify"
	"github.com/michaelyang12/spindle/internal/store"
)

// authDoc is urn:spindle:auth.status:2 data, for auth status and auth
// login.
type authDoc struct {
	LoggedIn             bool         `json:"logged_in"`
	TokenFile            string       `json:"token_file"`
	Scopes               []string     `json:"scopes"`
	MissingScopes        []string     `json:"missing_scopes"`
	AccessTokenExpiresAt *string      `json:"access_token_expires_at"`
	Refreshable          bool         `json:"refreshable"`
	Account              accountCheck `json:"account"`
}

// accountCheck is the result of reading the account (GET /me).
type accountCheck struct {
	Status      string        `json:"status"`
	SkipReason  *string       `json:"skip_reason"`
	UserID      *string       `json:"user_id"`
	DisplayName *string       `json:"display_name"`
	Error       *accountError `json:"error"`
}

// accountError is why the account check failed (common.v2.json
// EmbeddedError).
type accountError struct {
	Code     contract.Code   `json:"code"`
	ExitCode int             `json:"exit_code"`
	Message  string          `json:"message"`
	Retry    *contract.Retry `json:"retry"`
}

// accountErrorCodes are the failures auth status reports in the document;
// every other failure (back-offs above all) fails the command.
var accountErrorCodes = []contract.Code{contract.AuthRequired, contract.Forbidden, contract.SpotifyUnavailable, contract.ConfigMissing}

// withToken fills in what the saved login says.
func (d authDoc) withToken(t *spotify.Token) authDoc {
	d.LoggedIn = true
	d.Scopes = strings.Fields(t.Scope)
	slices.Sort(d.Scopes)
	d.Scopes = slices.Compact(d.Scopes)
	d.MissingScopes = missingScopes(d.Scopes)
	d.AccessTokenExpiresAt = contract.TimeOrNull(t.ExpiresAt)
	d.Refreshable = t.RefreshToken != ""
	return d
}

// missingScopes lists the scopes spindle needs that granted lacks, in the
// order spindle requests them.
func missingScopes(granted []string) []string {
	out := []string{}
	for _, s := range spotify.Scopes {
		if !slices.Contains(granted, s) {
			out = append(out, s)
		}
	}
	return out
}

// checkAuth reports the saved login and checks the account. gate checks
// and records Spotify's back-offs in the database, when there is one;
// force skips the check, never the recording. Failures of the account
// check go in the document; back-offs and local failures are returned.
func (a *app) checkAuth(ctx context.Context, gate, force bool) (authDoc, error) {
	doc := authDoc{TokenFile: a.paths.TokenFile(), Scopes: []string{}, MissingScopes: missingScopes(nil)}
	tok, err := spotify.LoadToken(doc.TokenFile)
	if errors.Is(err, spotify.ErrNotLoggedIn) {
		reason := "not_logged_in"
		doc.Account = accountCheck{Status: "skipped", SkipReason: &reason}
		return doc, nil
	}
	if err != nil {
		return doc, err
	}
	doc = doc.withToken(tok)
	me, err := a.readAccount(ctx, gate, force)
	if err != nil {
		e := a.classify(err)
		if !slices.Contains(accountErrorCodes, e.Code) {
			return doc, err
		}
		doc.Account = accountCheck{Status: "error", Error: &accountError{Code: e.Code, ExitCode: e.ExitCode, Message: e.Message, Retry: e.Retry}}
		return doc, nil
	}
	doc.Account = accountCheck{Status: "ok", UserID: &me.ID, DisplayName: &me.DisplayName}
	// Reading the account may have refreshed the access token.
	if tok, err := spotify.LoadToken(doc.TokenFile); err == nil {
		doc = doc.withToken(tok)
	}
	return doc, nil
}

// readAccount calls GET /me.
func (a *app) readAccount(ctx context.Context, gate, force bool) (*spotify.User, error) {
	client, err := a.spotifyClient()
	if err != nil {
		return nil, err
	}
	var db *store.DB
	if gate {
		db, err = a.existingDB()
		switch {
		case errors.Is(err, store.ErrNoDatabase):
			db = nil
		case err != nil:
			return nil, err
		}
	}
	if db != nil {
		// /me counts against no known bucket, so only the app-wide
		// back-off holds it.
		if err := spotifyGate(ctx, db, force, ""); err != nil {
			return nil, err
		}
	}
	me, err := client.Me(ctx)
	if db != nil {
		err = noteRateLimit(context.WithoutCancel(ctx), db, client, err)
	}
	return me, err
}

// printAuth renders the auth status document for a person.
func (a *app) printAuth(doc authDoc, banner string) {
	if !doc.LoggedIn {
		a.printFields("logged in", "no", "token", doc.TokenFile)
		fmt.Fprintf(a.stdout, "\nlog in with: %s\n", a.color.command("spindle auth login"))
		return
	}
	if banner != "" {
		fmt.Fprintln(a.stdout, a.color.green(banner))
	}
	account := ""
	switch acc := doc.Account; acc.Status {
	case "ok":
		account = a.color.bold(*acc.DisplayName) + " " + a.color.dim("("+*acc.UserID+")")
	case "error":
		account = a.color.red("check failed (" + string(acc.Error.Code) + "): " + acc.Error.Message)
	}
	expires := ""
	if doc.AccessTokenExpiresAt != nil {
		if t, err := contract.ParseTime(*doc.AccessTokenExpiresAt); err == nil {
			expires = t.Local().Format("2006-01-02 15:04:05") + " (refreshed automatically)"
		}
	}
	missing := ""
	if len(doc.MissingScopes) > 0 {
		missing = a.color.red(strings.Join(doc.MissingScopes, " "))
	}
	a.printFields(
		"user", account,
		"scopes", strings.Join(doc.Scopes, " "),
		"missing", missing,
		"access token expires", expires,
		"token", doc.TokenFile,
	)
	switch {
	case doc.Account.Error != nil && doc.Account.Error.Code == contract.AuthRequired:
		a.warn("Spotify no longer accepts the saved login; fix: %s", a.color.command("spindle auth login"))
	case doc.Account.Error != nil && doc.Account.Error.Code == contract.ConfigMissing:
		a.warn("no client ID configured; fix: %s", a.color.command("spindle config set client_id <client ID>"))
	case doc.Account.Error != nil && doc.Account.Error.Code == contract.Forbidden:
		a.warn("Spotify refused access: in development mode your account must be listed under User Management in the app's dashboard, and the app owner needs Premium")
	case len(doc.MissingScopes) > 0:
		a.warn("some scopes are missing; fix: %s", a.color.command("spindle auth login"))
	}
}
