package amazonlogin

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

const (
	renewAfter = 12 * time.Hour
	forceAfter = time.Hour
)

// Session is the private state kept in the data directory.
type Session struct {
	Region       string    `json:"region"`
	RefreshToken string    `json:"refresh_token"`
	Registered   time.Time `json:"registered"`
	Cookie       string    `json:"cookie"`
	Renewed      time.Time `json:"renewed"`
}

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

// Refresh renews an old session, or a rejected one at most hourly. The cached
// cookie stays usable when it returns an error other than a refusal.
func (s *Session) Refresh(ctx context.Context, path string, rejected bool) (bool, error) {
	age := time.Since(s.Renewed)
	if age < forceAfter || (age < renewAfter && !rejected) {
		return false, nil
	}
	if err := s.Renew(ctx); err != nil {
		return false, err
	}
	current, err := Load(path)
	if err != nil {
		return true, err
	}
	// A login or logout that finished meanwhile owns the file.
	if current == nil || current.RefreshToken != s.RefreshToken {
		return true, nil
	}
	return true, s.Save(path)
}
