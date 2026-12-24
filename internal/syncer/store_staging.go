package syncer

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
)

func (s *Store) cleanStaging() error {
	dir := filepath.Join(s.dir, "staging")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	rows, err := s.db.Query("SELECT stage_name FROM assets WHERE stage_name!=''")
	if err != nil {
		return err
	}
	used := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			rows.Close()
			return err
		}
		used[name] = true
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	files, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, entry := range files {
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() {
			return errors.New("storage_unavailable")
		}
		if strings.HasPrefix(entry.Name(), "original-") && !used[entry.Name()] {
			if err := os.Remove(filepath.Join(dir, entry.Name())); err != nil {
				return err
			}
			continue
		}
		s.stageBytes += info.Size()
		s.stageFiles++
	}
	return nil
}

// uncertainStages counts originals kept only as evidence of an unproven upload.
// They may stay forever, so they use the byte budget but no file slot.
func (s *Store) uncertainStages(ctx context.Context) (int, error) {
	var count int
	err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM assets WHERE state='unconfirmed' AND stage_name!=''").Scan(&count)
	if err != nil {
		return 0, errors.New("storage_unavailable")
	}
	return count, nil
}

func (s *Store) removeStage(name string) error {
	if name == "" {
		return nil
	}
	if filepath.Base(name) != name || !strings.HasPrefix(name, "original-") {
		return errors.New("storage_unavailable")
	}
	s.staging.Lock()
	defer s.staging.Unlock()
	path := filepath.Join(s.dir, "staging", name)
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return errors.New("storage_unavailable")
	}
	if err = os.Remove(path); err != nil {
		return errors.New("storage_unavailable")
	}
	s.stageBytes -= info.Size()
	s.stageFiles--
	return nil
}
