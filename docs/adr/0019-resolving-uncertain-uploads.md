# 0019: Resolving uncertain uploads

Status: accepted. Date: 2026-12-24.

An `unconfirmed` upload used up its bounded lookups within minutes and was then
never read again, so a copy that appeared later stayed unnoticed and a missing
original could not be backed up without editing SQLite.

- An exhausted uncertain upload gets one more lookup every 24 hours. It stays
  `unconfirmed`, so this can find a copy but never sends one.
- `unconfirmed resend` is an explicit user decision for named uploads. They
  become ordinary queued work, and the account-wide MD5 lookup still runs first:
  only a complete search without a match permits the second POST. Uploads for
  which Amazon returned a Node ID are refused, because that Node must be
  inspected instead. No timer, retry setting or dashboard Retry resends.
- The command writes a request file in the data directory, and the process that
  owns the ledger applies it at its next cycle. The single-writer boundary holds
  and the service keeps running. The file is removed before it is applied, so a
  crash can lose a request but cannot repeat an upload.
- Evidence originals no longer reduce the transfer budget. They have a budget of
  the same size; beyond it new uploads wait, so a target that never confirms
  anything cannot fill the disk.

A remote index that lags behind can still hide a copy, so a resend shortly after
the failure may create a duplicate. Waiting a day before resending avoids this.
