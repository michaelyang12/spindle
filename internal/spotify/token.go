package spotify

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"sync"
	"time"

	"github.com/michaelyang12/spindle/internal/fsutil"
)

var (
	ErrNotLoggedIn = errors.New("not logged in to Spotify")
	ErrReauth      = errors.New("the saved Spotify login is no longer valid")
	ErrNoClientID  = errors.New("no Spotify client ID configured")
)

type Token struct {
	AccessToken  string    `json:"access_token"`
	RefreshToken string    `json:"refresh_token"`
	TokenType    string    `json:"token_type"`
	Scope        string    `json:"scope"`
	ExpiresAt    time.Time `json:"expires_at"`
	// UserID and DisplayName record whose login this is (GET /me at login,
	// or the first time spindle needs it), so checking that a login matches
	// a database costs no request.
	UserID      string `json:"user_id,omitempty"`
	DisplayName string `json:"display_name,omitempty"`
}

// Fresh reports whether the access token is usable for at least another minute.
func (t *Token) Fresh(now time.Time) bool {
	return t != nil && t.AccessToken != "" && now.Add(time.Minute).Before(t.ExpiresAt)
}

func LoadToken(path string) (*Token, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrNotLoggedIn
	}
	if err != nil {
		return nil, err
	}
	var t Token
	if err := json.Unmarshal(data, &t); err != nil {
		return nil, fmt.Errorf("reading %s: %w", path, err)
	}
	if t.AccessToken == "" && t.RefreshToken == "" {
		return nil, ErrNotLoggedIn
	}
	return &t, nil
}

func SaveToken(path string, t *Token) error {
	data, err := json.MarshalIndent(t, "", "  ")
	if err != nil {
		return err
	}
	return fsutil.WriteFileAtomic(path, append(data, '\n'), 0o600)
}

// TokenStore hands out access tokens from token.json and refreshes them when
// they expire. Refreshes happen under a file lock and re-read the file first,
// so a CLI command and the scheduled sync never race to rotate the same
// refresh token.
type TokenStore struct {
	Path string
	Auth *Auth

	mu  sync.Mutex
	cur *Token
}

func (s *TokenStore) now() time.Time { return s.Auth.now() }

func (s *TokenStore) AccessToken(ctx context.Context) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cur.Fresh(s.now()) {
		return s.cur.AccessToken, nil
	}
	t, err := s.refresh(ctx, "")
	if err != nil {
		return "", err
	}
	return t.AccessToken, nil
}

// ForceRefresh is called after a 401. stale is the token that was rejected;
// if another process already replaced it, that newer token is used instead of
// refreshing again.
func (s *TokenStore) ForceRefresh(ctx context.Context, stale string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, err := s.refresh(ctx, stale)
	if err != nil {
		return "", err
	}
	return t.AccessToken, nil
}

// tokenLockWait outlasts one refresh request (30s HTTP timeout), so a process
// waiting on another's slow refresh does not give up first.
const tokenLockWait = 90 * time.Second

func lockToken(ctx context.Context, path string) (func(), error) {
	unlock, err := fsutil.Lock(ctx, path+".lock", tokenLockWait)
	if err != nil {
		return nil, fmt.Errorf("waiting for the token lock: %w", err)
	}
	return unlock, nil
}

// StoreToken saves a new login under the token lock, so an in-flight refresh
// in another process cannot overwrite it.
func StoreToken(ctx context.Context, path string, t *Token) error {
	unlock, err := lockToken(ctx, path)
	if err != nil {
		return err
	}
	defer unlock()
	return SaveToken(path, t)
}

// RecordUser notes in the saved login whose it is, under the token lock.
// It does nothing when the login changed to another refresh token meanwhile.
func RecordUser(ctx context.Context, path string, refreshToken string, u *User) error {
	unlock, err := lockToken(ctx, path)
	if err != nil {
		return err
	}
	defer unlock()
	t, err := LoadToken(path)
	if err != nil {
		return err
	}
	if t.RefreshToken != refreshToken {
		return nil
	}
	t.UserID, t.DisplayName = u.ID, u.DisplayName
	return SaveToken(path, t)
}

// RemoveToken deletes the saved login under the token lock. It reports
// whether a token existed.
func RemoveToken(ctx context.Context, path string) (bool, error) {
	unlock, err := lockToken(ctx, path)
	if err != nil {
		return false, err
	}
	defer unlock()
	err = os.Remove(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

func (s *TokenStore) refresh(ctx context.Context, stale string) (*Token, error) {
	unlock, err := lockToken(ctx, s.Path)
	if err != nil {
		return nil, err
	}
	defer unlock()
	t, err := LoadToken(s.Path)
	if err != nil {
		return nil, err
	}
	if t.Fresh(s.now()) && t.AccessToken != stale {
		s.cur = t
		return t, nil
	}
	if t.RefreshToken == "" {
		return nil, ErrReauth
	}
	nt, err := s.Auth.Refresh(ctx, t.RefreshToken)
	if err != nil {
		return nil, err
	}
	if nt.RefreshToken == "" {
		nt.RefreshToken = t.RefreshToken
	}
	if nt.Scope == "" {
		nt.Scope = t.Scope
	}
	nt.UserID, nt.DisplayName = t.UserID, t.DisplayName
	if err := SaveToken(s.Path, nt); err != nil {
		return nil, fmt.Errorf("saving refreshed token: %w", err)
	}
	s.cur = nt
	return nt, nil
}
