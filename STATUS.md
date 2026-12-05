# Build status

Branch `feat/initial`. Design: `docs/design.md`. Build order from the brief:
1 skeleton, 2 people, 3 incoming, 4 backfill, 5 outgoing, 6 sync.

## Done

- Step 1, skeleton: `pkg/jmap` (session, Email query/get/changes/set,
  EmailSubmission, Thread, Mailbox, Identity, blobs, ContactCard,
  AddressBook, EventSource) with httptest tests; connector config with every
  toggle from the design's table (`config_test.go` checks each default);
  one-step token login (ruling 18) checking the Email, Email submission and
  Contacts scopes; `MailAPI` interface with an in-memory fake
  (`fake_test.go`); bridge tables in `store.go`.

- Step 2, people: `people.go` (directory of contact cards, person = card
  or bare address, ghost `mailto:<primary>`, identifiers mailto:/tel:, names
  and card photos, opt-in Gravatar, card edits moving addresses, add/remove
  writing the card), `contacts.go` (contact list, search, ResolveIdentifier
  and create_dm), `chatinfo.go` (person and group rooms, quiet
  notifications), `capabilities.go`.

- Step 3, incoming: `pkg/mailbody` (quote, signature and legal footer
  stripping, Matrix-safe HTML, layout tables unwrapped; samples in
  `pkg/mailbody/testdata`), `route.go` (person, BCC, group, list mail,
  thread continuity with newly CC'd people), `convert.go` (cleaned body,
  bold subject plus `net.graysons.email.subject` on the first message of a
  thread, attachment filter, too-large note, original .html, auto-replies as
  notices), `incoming.go` (EventSource loop with backoff, Email/changes with
  catch-up by date when the state is too old, bounces marked on the user's
  message, contact card sync).

- Renamed to matrix-fastmail-bridge (network id `fastmail`) and VIP sync
  (`sync_scope: vips`, the default): VIPs get rooms at login and on card
  changes (`people.go` ensureVIPRooms).
- Step 4, backfill: `backfill.go` (newest `initial_batch` on creation, older
  pages through the backfill queue with a JMAP anchor cursor, `max_age`,
  Trash and Spam skipped, only mail that routes to the room).

- Step 5, outgoing: `outgoing.go` (per-room cooldown queue with ⏳, rows
  under `pending:` ids so edits and deletes change the waiting email,
  restored after a restart; threading per ruling 5; send-from per ruling 6;
  attachments; edits after send refused or sent as corrections; deletes move
  sent mail to Trash; reactions accepted and dropped), `commands.go`
  (`send-now`, `cancel`, `subject`, `send-from`, `forward`).
- Deployable: `./build.sh` builds; `-e` writes the config and `-g` the
  registration (checked by hand: appservice id `fastmail`, bot
  `@fastmailbot`, ghosts `@fastmail_.*`). The Docker image was not built
  here (no Docker access on this machine).

## Next

- Step 6: Fastmail changes to existing mail (read state, flags as pins,
  deletes) in `handleUpdated`/`handleDestroyed`, Matrix read receipts and
  pins to Fastmail, the identifiers state event and provisioning endpoints
  (ruling 17) with docs/identifiers.md. Placeholders are in `stubs.go`. `stubs.go` holds placeholders that later steps replace;
  delete it when empty.

## Blocked

Nothing. Live Fastmail calls are read-only (session, queries, gets,
changes); write paths are tested with fakes only.
