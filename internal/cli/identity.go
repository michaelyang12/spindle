package cli

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"

	"github.com/michaelyang12/spindle/internal/spotify"
	"github.com/michaelyang12/spindle/internal/store"
)

// checkIdentity refuses a login that is for another Spotify user than the
// one whose library the account's database holds, so one user's library is
// never synced into, or applied from, another's database. token.json names
// its user, so the check usually costs no request; a token saved before
// spindle recorded users costs one GET /me, once. A database that records
// no user yet takes the login's.
func (a *app) checkIdentity(ctx context.Context, client *spotify.Client) error {
	if a.identity {
		return nil
	}
	if _, err := os.Stat(a.paths.DBFile()); errors.Is(err, fs.ErrNotExist) {
		// A new account: its first sync records the user.
		return nil
	}
	db, err := a.openDB()
	if err != nil {
		return err
	}
	owner, err := db.GetState(ctx, "me.id")
	if err != nil {
		return err
	}
	tok, err := spotify.LoadToken(a.paths.TokenFile())
	if err != nil {
		return err
	}
	login := spotify.User{ID: tok.UserID, DisplayName: tok.DisplayName}
	if login.ID == "" {
		if owner == "" {
			return nil
		}
		u, err := client.Me(ctx)
		if err != nil {
			return err
		}
		if u.ID == "" {
			return errors.New("spotify returned no user ID for /me")
		}
		if err := spotify.RecordUser(ctx, a.paths.TokenFile(), u); err != nil {
			return err
		}
		login = *u
	}
	switch {
	case owner == "":
		if err := store.SetState(ctx, db, "me.id", login.ID); err != nil {
			return err
		}
		if err := store.SetState(ctx, db, "me.display_name", login.DisplayName); err != nil {
			return err
		}
	case owner != login.ID:
		ownerName, err := db.GetState(ctx, "me.display_name")
		if err != nil {
			return err
		}
		return a.identityError(ctx, spotify.User{ID: owner, DisplayName: ownerName}, login)
	}
	a.identity = true
	return nil
}

// identityError explains a login for another user than the database's and
// points at the account that user's library is in, if any.
func (a *app) identityError(ctx context.Context, owner, login spotify.User) error {
	note := "spindle keeps each Spotify user's library in its own account and will not mix them. Log in again as " +
		userText(owner) + " (the fix), or "
	if other := a.accountOf(ctx, login.ID); other != "" {
		note += "for " + userText(login) + "'s library use account " + other + ": pass --account " + other
	} else {
		note += "give " + userText(login) + " an account of their own: spindle auth login --account <name>"
	}
	return &cliError{
		err: fmt.Errorf("account %s holds the library of Spotify user %s, but its login is for %s",
			a.account.Name, userText(owner), userText(login)),
		fix:  "spindle auth login",
		note: note,
		code: exitAuth,
	}
}

// checkLoginOwner refuses to save a login for user u into an account whose
// database holds another user's library.
func (a *app) checkLoginOwner(ctx context.Context, u *spotify.User) error {
	ownerID, ownerName, err := dbOwner(ctx, a.paths.DBFile())
	if errors.Is(err, store.ErrNoDatabase) || (err == nil && (ownerID == "" || ownerID == u.ID)) {
		return nil
	}
	if err != nil {
		return err
	}
	owner := spotify.User{ID: ownerID, DisplayName: ownerName}
	fix := "spindle auth login --account <new account name>"
	note := "nothing was saved. Each Spotify user needs an account of their own; logging in to a new one creates it"
	if other := a.accountOf(ctx, u.ID); other != "" {
		fix = "spindle auth login --account " + other
		note = "nothing was saved. " + userText(*u) + "'s library is in account " + other
	}
	return &cliError{
		err: fmt.Errorf("account %s holds the library of Spotify user %s; refusing to log it in as %s",
			a.account.Name, userText(owner), userText(*u)),
		fix:  fix,
		note: note,
		code: exitAuth,
	}
}

// accountOf names another account whose library (or, before its first
// sync, login) belongs to userID, or "".
func (a *app) accountOf(ctx context.Context, userID string) string {
	infos, err := a.accounts(ctx)
	if err != nil {
		return ""
	}
	for _, in := range infos {
		if in.Name != a.account.Name && in.UserID == userID {
			return in.Name
		}
	}
	return ""
}

func userText(u spotify.User) string {
	if u.DisplayName == "" || u.DisplayName == u.ID {
		return u.ID
	}
	return u.DisplayName + " (" + u.ID + ")"
}

// staticToken lends a login that is not saved yet to an API client.
type staticToken struct{ tok *spotify.Token }

func (s staticToken) AccessToken(context.Context) (string, error) { return s.tok.AccessToken, nil }
func (s staticToken) ForceRefresh(context.Context, string) (string, error) {
	return "", spotify.ErrReauth
}

// loginUser asks Spotify whose a new, unsaved login is.
func (a *app) loginUser(ctx context.Context, tok *spotify.Token) (*spotify.User, error) {
	client := &spotify.Client{BaseURL: a.spotifyAPI, HTTP: a.httpClient, Tokens: staticToken{tok}, Sleep: a.spotifySleep}
	u, err := client.Me(ctx)
	if err == nil && u.ID == "" {
		err = errors.New("spotify returned no user ID for /me")
	}
	return u, err
}
