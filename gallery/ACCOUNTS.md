# Accounts and phone setup

Enabled only with `-auth-file F -admin USER` (+ `-hub-enrol-socket SOCK -apk FILE`).
Pages: `/setup` (download, one-time QR), `/accounts` (admin), `/account` (password).
`accounts-import F DRAFT.json` sets names and phone-model owners.
Auth file gains `accounts` and `modelOwners` (an older binary ignores them, but its
`passwd` would drop them). New accounts get a one-time first password and can do
nothing but replace it. Password change ends that user's other sessions. Signing out ends that one session,
also for a copy of its cookie (recorded as `revoked`; an older binary forgets it). The account
routes need a real session (not the loopback shortcut). Viewing is not restricted.
No account or phone removal. QR: rsc.io/qr. Hub side: `hub/enrol.go`.
