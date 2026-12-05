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

## Next

- Step 2, people. `stubs.go` holds placeholders that later steps replace;
  delete it when empty.

## Blocked

Nothing. Live Fastmail calls are read-only (session, queries, gets,
changes); write paths are tested with fakes only.
