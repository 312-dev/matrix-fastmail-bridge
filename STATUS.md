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

## Next

- Step 3, incoming. `stubs.go` holds placeholders that later steps replace;
  delete it when empty.

## Blocked

Nothing. Live Fastmail calls are read-only (session, queries, gets,
changes); write paths are tested with fakes only.
