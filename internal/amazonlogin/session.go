package amazonlogin

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/thedavidweng/immich-amazon-sync/internal/bridge"
)

const (
	renewAfter = 12 * time.Hour
	forceAfter = time.Hour
	// An outage says nothing about the device, so it is retried sooner than a
	// refusal.
	outageRetry = 10 * time.Minute
)

// Session is the private state kept in the data directory.
type Session struct {
	Region       string    `json:"region"`
	RefreshToken string    `json:"refresh_token"`
	Registered   time.Time `json:"registered"`
	Cookie       string    `json:"cookie"`
	Renewed      time.Time `json:"renewed"`
	// RetryAt delays the next renewal after a failed one.
	RetryAt time.Time `json:"retry_at,omitzero"`
	// Refused means Amazon turned down the last renewal. Rejected adds that
	// Amazon Photos turned down the cookie as well, so neither is usable.
	Refused  bool `json:"refused,omitempty"`
	Rejected bool `json:"rejected,omitempty"`
}

// Usable reports whether the cached cookie is still worth sending.
func (s *Session) Usable() bool { return s.Cookie != "" && !s.Rejected }

func Path(dataDir, accountHash string) string {
	return filepath.Join(dataDir, "amazon-login-"+accountHash+".json")
}

// Load returns nil without an error when no device login exists.
func Load(path string) (*Session, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, errors.New("secret_unreadable")
	}
	var session Session
	if json.Unmarshal(data, &session) != nil || session.RefreshToken == "" {
		return nil, errors.New("secret_invalid")
	}
	return &session, nil
}

func (s *Session) Save(path string) error {
	data, err := json.Marshal(s)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".amazon-login-*")
	if err != nil {
		return errors.New("storage_unavailable")
	}
	defer func() { _ = os.Remove(f.Name()) }()
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return errors.New("storage_unavailable")
	}
	if os.Rename(f.Name(), path) != nil {
		return errors.New("storage_unavailable")
	}
	return nil
}

// Refresh renews an old session, or a rejected one at most hourly. A failed
// renewal keeps the cached cookie until Amazon Photos rejects it too, and is
// remembered so that later cycles do not repeat it at once.
func (s *Session) Refresh(ctx context.Context, path string, rejected bool) (bool, error) {
	previous := *s
	if rejected && s.Refused {
		s.Rejected = true
	}
	age := time.Since(s.Renewed)
	if age < forceAfter || (age < renewAfter && !rejected && !s.Rejected) || time.Now().Before(s.RetryAt) {
		if *s != previous {
			return false, s.replace(path, previous)
		}
		return false, nil
	}
	err := s.Renew(ctx)
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	if err == nil {
		s.RetryAt, s.Refused, s.Rejected = time.Time{}, false, false
		return true, s.replace(path, previous)
	}
	wait := forceAfter
	if remote, ok := errors.AsType[*bridge.Error](err); ok {
		switch remote.Code {
		case bridge.Unavailable:
			wait = outageRetry
		case bridge.RateLimit:
		default:
			s.Refused = true
			s.Rejected = s.Rejected || rejected
		}
	}
	s.RetryAt = time.Now().UTC().Add(wait)
	return false, errors.Join(err, s.replace(path, previous))
}

// replace saves s unless a login, logout or renewal that finished meanwhile
// already changed the file.
func (s *Session) replace(path string, previous Session) error {
	current, err := Load(path)
	if err != nil {
		return err
	}
	if current == nil || current.RefreshToken != previous.RefreshToken || !current.Renewed.Equal(previous.Renewed) {
		return nil
	}
	return s.Save(path)
}
