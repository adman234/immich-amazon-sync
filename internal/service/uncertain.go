package service

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"

	"github.com/thedavidweng/immich-amazon-sync/internal/config"
	"github.com/thedavidweng/immich-amazon-sync/internal/syncer"
)

// uncertainRequest carries a user decision to the process that owns the ledger,
// so the command works while the service is running.
type uncertainRequest struct {
	Recheck bool     `json:"recheck"`
	Resend  []string `json:"resend"`
}

func requestPrefix(account config.Account) string {
	return "unconfirmed-" + AccountHash(account.ID) + "-"
}

// Uncertain lists unproven uploads without contacting either remote.
func Uncertain(ctx context.Context, cfg config.Config, account config.Account) ([]syncer.Uncertain, error) {
	store, err := syncer.OpenReadOnly(cfg.DataDir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = store.Close() }()
	return store.Uncertain(ctx, account.ID)
}

// RequestRecheck asks the service to look for every uncertain upload again.
func RequestRecheck(cfg config.Config, account config.Account) error {
	return writeRequest(cfg, account, uncertainRequest{Recheck: true})
}

// RequestResend asks the service to send the named uploads again, or every
// resendable one listed now when all is set. It returns how many were accepted.
func RequestResend(ctx context.Context, cfg config.Config, account config.Account, ids []string, all bool) (int, error) {
	items, err := Uncertain(ctx, cfg, account)
	if err != nil {
		return 0, err
	}
	var resendable []string
	for _, item := range items {
		if item.Resendable {
			resendable = append(resendable, item.ID)
		}
	}
	if all {
		ids = resendable
	}
	ids = slices.Compact(slices.Sorted(slices.Values(ids)))
	for _, id := range ids {
		if !slices.Contains(resendable, id) {
			return 0, errors.New("unconfirmed_not_found")
		}
	}
	if len(ids) == 0 {
		return 0, nil
	}
	return len(ids), writeRequest(cfg, account, uncertainRequest{Resend: ids})
}

func writeRequest(cfg config.Config, account config.Account, request uncertainRequest) error {
	data, err := json.Marshal(request)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(cfg.DataDir, "."+requestPrefix(account)+"*")
	if err != nil {
		return errors.New("storage_unavailable")
	}
	defer func() { _ = os.Remove(f.Name()) }()
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	target := filepath.Join(cfg.DataDir, filepath.Base(f.Name())[1:]+".json")
	if errors.Join(err, f.Close()) != nil || os.Rename(f.Name(), target) != nil {
		return errors.New("storage_unavailable")
	}
	return nil
}

// applyRequests removes each request before acting on it. A crash in between
// loses the request, which the user can repeat; the other order could send an
// original twice.
func applyRequests(ctx context.Context, cfg config.Config, account config.Account, engine *syncer.Engine) error {
	paths, err := filepath.Glob(filepath.Join(cfg.DataDir, requestPrefix(account)+"*.json"))
	if err != nil {
		return errors.New("storage_unavailable")
	}
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil || os.Remove(path) != nil {
			return errors.New("storage_unavailable")
		}
		var request uncertainRequest
		if json.Unmarshal(data, &request) != nil {
			continue
		}
		if err := engine.ResolveUncertain(ctx, request.Recheck, request.Resend); err != nil {
			return err
		}
	}
	return nil
}
