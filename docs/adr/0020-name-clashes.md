# 0020: Uploading past a name clash

Status: accepted. Date: 2026-12-24.

Amazon Photos refuses a second file with the same name in one folder, while an
Immich library commonly holds several, such as `image.png` or restarted camera
counters. Those originals stayed `unconfirmed` and were never backed up.

A refused upload is repeated once under a derived name, `name (<md5 prefix>).ext`,
only when the clash is proven: the target returns the file holding that name in
the destination folder with a different MD5, or this ledger has confirmed other
content under that name. The account-wide MD5 lookup already found no copy, and a
name held by other content shows that the refused write did not commit. This is
not a rename to hide a suspected duplicate.

The derived name depends only on the content, so a crash or retry cannot create
a second variant. Bytes, capture metadata and the Immich asset do not change. A
clash that cannot be proven stays `unconfirmed` and keeps `content_conflict` as
its code; later lookups no longer replace it with `upload_unconfirmed`.
