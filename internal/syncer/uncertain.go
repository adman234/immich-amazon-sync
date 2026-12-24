package syncer

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/thedavidweng/immich-amazon-sync/internal/bridge"
)

// uncertainRecheck is how long an uncertain upload that used up its attempts
// rests before the target is read for it again.
const uncertainRecheck = 24 * time.Hour

// Uncertain is one upload whose result Amazon never proved.
type Uncertain struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	TakenAt   time.Time `json:"taken_at"`
	Size      int64     `json:"size"`
	LastCheck time.Time `json:"last_check"`
	// Resendable is false when Amazon returned a node for the upload, because
	// that node has to be inspected instead.
	Resendable bool `json:"resendable"`
}

// TargetIdentity is the remote account this ledger is bound to, or empty.
func (s *Store) TargetIdentity(ctx context.Context, accountID string) (string, error) {
	var identity string
	err := s.db.QueryRowContext(ctx, "SELECT coalesce(max(target_identity),'') FROM accounts WHERE id=?", accountID).Scan(&identity)
	if err != nil {
		return "", errors.New("storage_unavailable")
	}
	return identity, nil
}

// Uncertain lists unproven uploads from the ledger only.
func (s *Store) Uncertain(ctx context.Context, accountID string) ([]Uncertain, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,metadata,size,next_at,node_id='' FROM assets
		WHERE account_id=? AND state='unconfirmed' ORDER BY id`, accountID)
	if err != nil {
		return nil, errors.New("storage_unavailable")
	}
	defer func() { _ = rows.Close() }()
	result := []Uncertain{}
	for rows.Next() {
		var item Uncertain
		var metadata string
		var next int64
		if err := rows.Scan(&item.ID, &metadata, &item.Size, &next, &item.Resendable); err != nil {
			return nil, errors.New("storage_unavailable")
		}
		var asset bridge.Asset
		if json.Unmarshal([]byte(metadata), &asset) == nil {
			item.Name, item.TakenAt = asset.Name, asset.TakenAt
		}
		// The retry delay is seconds, so this is close to the last lookup.
		if next > 0 {
			item.LastCheck = time.UnixMilli(next).UTC()
		}
		result = append(result, item)
	}
	if rows.Err() != nil {
		return nil, errors.New("storage_unavailable")
	}
	return result, nil
}

// recheckUncertain gives an exhausted uncertain upload one more lookup a day.
// The upload stays uncertain, so this can find a copy but never sends one.
func (e *Engine) recheckUncertain(ctx context.Context) error {
	_, err := e.store.db.ExecContext(ctx, `UPDATE assets SET attempts=? WHERE account_id=? AND state='unconfirmed'
		AND error_code!='source_changed' AND NOT (`+e.attemptLimit("")+`) AND next_at<=?`,
		e.opts.MaxAttempts-1, e.opts.AccountID, e.opts.Now().Add(-uncertainRecheck).UnixMilli())
	if err != nil {
		return errors.New("storage_unavailable")
	}
	return nil
}

// ResolveUncertain applies an explicit user request. recheck makes every
// uncertain upload due for a lookup now. The uploads named in resend become
// ordinary work again: the target is searched once more, and only a complete
// search without a match sends the original a second time.
func (e *Engine) ResolveUncertain(ctx context.Context, recheck bool, resend []string) error {
	tx, err := e.store.db.BeginTx(ctx, nil)
	if err != nil {
		return errors.New("storage_unavailable")
	}
	defer func() { _ = tx.Rollback() }()
	if recheck {
		_, err = tx.ExecContext(ctx, `UPDATE assets SET attempts=0,next_at=0
			WHERE account_id=? AND state='unconfirmed' AND error_code!='source_changed'`, e.opts.AccountID)
	}
	for _, id := range resend {
		if err == nil {
			_, err = tx.ExecContext(ctx, `UPDATE assets SET state=CASE WHEN stage_name='' THEN 'pending' ELSE 'staged' END,
				error_code='',attempts=0,next_at=0
				WHERE account_id=? AND id=? AND state='unconfirmed' AND node_id='' AND error_code!='source_changed'`,
				e.opts.AccountID, id)
		}
	}
	if err != nil || tx.Commit() != nil {
		return errors.New("storage_unavailable")
	}
	return nil
}
