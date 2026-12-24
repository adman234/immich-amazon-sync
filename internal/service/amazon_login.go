package service

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"time"

	"github.com/thedavidweng/immich-amazon-sync/internal/amazon"
	"github.com/thedavidweng/immich-amazon-sync/internal/amazonlogin"
	"github.com/thedavidweng/immich-amazon-sync/internal/config"
	"github.com/thedavidweng/immich-amazon-sync/internal/syncer"
)

func loginPath(cfg config.Config, account config.Account) string {
	return amazonlogin.Path(cfg.DataDir, AccountHash(account.ID))
}

func hasAmazonLogin(cfg config.Config, account config.Account) bool {
	_, err := os.Stat(loginPath(cfg, account))
	return err == nil
}

// ErrDeviceNotRemoved means a registered device still needs manual removal.
var ErrDeviceNotRemoved = errors.New("amazon_device_not_removed")

// accountSecrets prefers a device login over the configured cookie. rejected
// asks for a new cookie because Amazon refused the current one.
func accountSecrets(ctx context.Context, cfg config.Config, account config.Account, rejected bool, logger *slog.Logger) (config.Secrets, error) {
	path := loginPath(cfg, account)
	session, err := amazonlogin.Load(path)
	if err != nil {
		return config.Secrets{}, err
	}
	if session == nil || session.Region != account.AmazonRegion {
		return account.Secrets()
	}
	renewed, err := session.Refresh(ctx, path, rejected)
	if logger != nil && (renewed || err != nil) {
		logger.Info("amazon_session", "account", AccountHash(account.ID), "stage", "renew", "error_code", Code(err))
	}
	if ctx.Err() != nil {
		return config.Secrets{}, ctx.Err()
	}
	if !session.Usable() {
		return account.Secrets()
	}
	key, err := account.SourceKey()
	return config.Secrets{APIKey: key, Cookie: session.Cookie}, err
}

// boundIdentity returns the Amazon account this ledger already backs up to, or
// nothing before the first sync.
func boundIdentity(ctx context.Context, cfg config.Config, account config.Account) (string, error) {
	store, err := syncer.OpenReadOnly(cfg.DataDir)
	if err != nil {
		if Code(err) == "ledger_absent" {
			return "", nil
		}
		return "", err
	}
	defer func() { _ = store.Close() }()
	return store.TargetIdentity(ctx, account.ID)
}

// CompleteAmazonLogin registers the device, proves that Amazon Photos accepts
// its cookies for the account already in use, and only then saves it. A failed
// proof removes the new device and keeps any previous login. The
// result says whether the login was saved, even when removing an old one failed.
func CompleteAmazonLogin(ctx context.Context, cfg config.Config, account config.Account, attempt *amazonlogin.Attempt, pasted string) (bool, error) {
	if err := os.MkdirAll(cfg.DataDir, 0700); err != nil {
		return false, errors.New("storage_unavailable")
	}
	bound, err := boundIdentity(ctx, cfg, account)
	if err != nil {
		return false, err
	}
	path := loginPath(cfg, account)
	previous, _ := amazonlogin.Load(path)
	session, err := attempt.Redeem(ctx, pasted)
	if err != nil {
		return false, err
	}
	session.Region = account.AmazonRegion
	err = session.Renew(ctx)
	if err == nil {
		var identity string
		identity, err = probeAmazon(ctx, session)
		if err == nil && bound != "" && identity != bound {
			err = errors.New("identity_mismatch")
		}
	}
	if err == nil {
		err = session.Save(path)
	}
	if err != nil {
		return false, errors.Join(err, removeDevice(ctx, session))
	}
	if previous != nil {
		return true, removeDevice(ctx, previous)
	}
	return true, nil
}

func probeAmazon(ctx context.Context, session *amazonlogin.Session) (string, error) {
	target, err := amazon.New(session.Region, session.Cookie, 0)
	if err != nil {
		return "", err
	}
	capabilities, err := target.Probe(ctx)
	return capabilities.Identity, err
}

func removeDevice(ctx context.Context, session *amazonlogin.Session) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer cancel()
	if session.Deregister(ctx) != nil {
		return ErrDeviceNotRemoved
	}
	return nil
}

// AmazonLogout forgets the login even when Amazon no longer knows the device.
func AmazonLogout(ctx context.Context, cfg config.Config, account config.Account) error {
	path := loginPath(cfg, account)
	session, err := amazonlogin.Load(path)
	if err != nil {
		return err
	}
	if session == nil {
		return errors.New("amazon_login_absent")
	}
	err = removeDevice(ctx, session)
	if os.Remove(path) != nil {
		err = errors.Join(err, errors.New("storage_unavailable"))
	}
	return err
}
