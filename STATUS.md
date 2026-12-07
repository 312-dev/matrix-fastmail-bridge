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
  notices, `net.graysons.email.id` on every event of an email), `incoming.go` (EventSource loop with backoff, Email/changes with
  catch-up by date when the state is too old, bounces marked on the user's
  message, contact card sync).

- Renamed to matrix-fastmail-bridge (network id `fastmail`) and VIP sync
  (`sync_scope: vips`, the default): VIPs are started at login and on card
  changes, their rooms created once they have mail of their own
  (`people.go` ensureVIPRooms).
- Step 4, backfill: `backfill.go` (newest `initial_batch` on creation, older
  pages through the backfill queue with a JMAP anchor cursor, `max_age`,
  Trash and Spam skipped, only mail that routes to the room).

- Step 5, outgoing: `outgoing.go` (per-room cooldown queue; the bot's ⏳,
  📤 and ❌ on the newest waiting message, a user's 📤 or ❌ sending or
  cancelling it, the cancelled notice and `net.graysons.email.pending`
  state, tested in `controls_test.go`; rows under `pending:` ids so edits
  and deletes change the waiting email, restored after a restart with a
  fresh set of reactions; threading per ruling 5; send-from per ruling 6;
  attachments; edits after send refused or sent as corrections; deletes move
  sent mail to Trash; other reactions accepted and dropped), `commands.go`
  (`send-now`, `cancel`, `subject`, `send-from`, `forward`).
- Deployable: `./build.sh` builds; `-e` writes the config and `-g` the
  registration (checked by hand: appservice id `fastmail`, bot
  `@fastmailbot`, ghosts `@fastmail_.*`). The Docker image was not built
  here (no Docker access on this machine).

- Step 6, sync: `sync.go` (Fastmail seen marks the room read through
  double puppeting, flags pin and unpin, Trash/Spam or destroyed mail is
  redacted; Matrix read receipts set `$seen`, pins set `$flagged`, deletes
  move mail to Trash), `identifiers.go` (the `net.graysons.bridge.identifiers`
  state event and `GET`/`PUT`/`POST`/`DELETE /v3/identifiers/{roomID}`,
  documented in `docs/identifiers.md`). Default notifications (ruling 16) are
  in `chatinfo.go`.

- Live fix: past group threads (`groups.go`, `max_new_group_rooms`), and no
  VIP room for a card of only the user's own addresses (a Fastmail identity
  such as a family alias on a VIP card).

- Live fixes (second round): discovery passes serialized and run only when
  the person-room set changes (`RoomScan` in the login metadata); the
  `email_room` table gives every email one room (`claimEmail`, also checking
  bridgev2's message table for mail bridged before it existed); ghost
  profiles left out of member lists and set by `syncGhosts` under one lock.

- Live fixes (third round): shared addresses (an Autosaved card beside the
  curated one) owned deterministically, VIP card first (`people.go`
  indexLocked), which caused empty group rooms and ghost names flipping
  between two cards; VIP rooms wait for mail of their own; pictures only in
  the stripped quote are not bridged (`mailbody` `Body.CIDs`); group rooms
  carry `dev.macoun.group_name` `{"generated": true}` and every room
  `net.graysons.email.capabilities` (`names.go`), both sent to existing
  rooms at connect. The attached original goes before the text,
  and is left out when it shows nothing (`mailbody.HasContent`); an email
  with no text but attachments sends no empty text event;
  `clean-empty-rooms` (`cleanup.go`) removes rooms with no non-state event
  (its homeserver check and deletion are tested against fakes only).
  Discovery gives a thread one room (its newest email's, recorded with
  `putThread` before backfill) and skips mail already in a room (`inRoom`);
  the live empty group room (2026-12-06) was the second: a card-owner change
  gave a claimed thread a new set of people.

- Ghost resync (`ghosts.go` `resyncGhosts`): at connect and after each
  contact change, every existing card-backed ghost whose name or avatar id
  differs from its card is synced through `syncGhosts`. Found live: the
  ghost of an address shared by two cards kept the old card's name ("Pea")
  after the owner fix, because profiles were only pushed on room creation
  and new mail. Tested against fakes; not yet run on the box.

- Group resync (`groups.go` `resyncGroups`): at connect and after each
  contact change, before discovery, each group room's people keys are
  mapped to the cards that own their addresses now (`currentKey`) and
  re-recorded, and its generated name rebuilt; a hand-set name (the room's
  `m.room.name` differs from `portal.Name`, read through the bot) is kept,
  also on the newly-CC'd resync (`groupInfoFor`). Tested against fakes.
  Live mail, group names and `GetChatInfo` read stored people the same way
  (`currentPeople`), and `putGroup` makes the latest write the room's newest
  row; the six-entry name and "Pea" ghost of 2026-12-06 23:16 replay in
  `livenames_test.go`, including the repair a restart makes. Not yet run on
  the box.

- Send-from picker (`sendhandle.go`): the iMessage send-handle contract
  v1 for fastmail, documented in `docs/design.md` "Client contract".
  Tested against fakes; the provisioning route is not exercised end to end.

- Note to self (ruling 23): one of the user's own addresses resolves to a
  person and `create_dm` makes its `mailto:<address>` room; self-sent mail
  routes there live and in backfill, one copy per Message-ID
  (`email_copy`); sending writes to that address. Tested against fakes;
  bridgev2's room creation with the user's own address as the DM ghost, and
  Fastmail's two copies of a self-send, are not yet seen live.

- New Chat without the wait (`history.go`): a room made by `create_dm`
  (or `resolve_identifier` with `createChat`, `start-chat`) is marked
  `HistoryPending`, and its creation queues a chat resync into the room's
  event queue before the homeserver makes the room; the creation's own
  backfill returns nothing and the resync runs the same forward backfill,
  so the call answers once the room exists, and live mail that arrives
  during creation or a message sent meanwhile is handled after the
  history (otherwise bridgev2 would cut off the history older than it).
  The mark clears when the history is sent; at connect, marked rooms are
  queued again before live mail.
  Found live 2026-12-06: a note-to-self `create_dm` answered after 12.25 s.
  Tested end to end against an in-process bridgev2 Bridge with a fake
  homeserver (`bridge_test.go`, `createdm_test.go`), not yet on the box.
- Missing avatars (`people.go` `ghostInfo`): a ghost whose avatar failed
  to fetch is not refetched by bridgev2 before each message it sends.
  Reproduced in the fakes with `remote_avatar_lookup` on and Gravatar
  answering 404; the live config has the lookup off, so it was not the
  live slowdown.
- Mail from the user's own addresses (`client.go` `senderFor`) is sent
  under the login's one remote id. Found live 2026-12-06: the note-to-self
  backfill created, registered and named a ghost for each of 16 reply
  aliases at the catch-all domain (`grayson+<sender>=<domain>@...`), one
  "Updating ghost info in IfNecessary call" (`has_name: false`) and ~0.2 s
  each, because every from-me message carried its own address as sender
  and bridgev2 loads that ghost (portal.go:2705-2711). The 16 ghosts made
  that day stay registered on the homeserver.

- Alias forwards (`aliasmail.go`): mail carrying addy.io's
  `X-AnonAddy-Original-Sender` / `X-AnonAddy-Original-From-Header` is not
  routed anywhere (ruling 23 amendment). Header names come from addy.io's
  `app/Mail/ForwardEmail.php`; the live mail's bodies carry addy.io's
  banner and `app.addy.io/deactivate` links and their From has addy.io's
  reply-address shape, but the headers themselves were not read on the
  live mailbox. The `clean-alias-mail` dry run is the check: forwards it
  cannot see as marked show under "not marked as forwarded" and are kept.
  `clean-alias-mail --apply` redacts the forwards in note-to-self rooms,
  deletes their message, email_room, email_copy and thread rows, and has
  the bot kick the aliases' ghosts; the ghosts are not deactivated on
  Synapse. Tested against the in-process bridge only.

- Room state at creation (`backfill.go` FetchMessages): identifiers,
  handles, capabilities and the group marker go out from the first
  backfill call bridgev2 makes inside room creation, so every creation
  path has them at once. Found live 2026-12-06: a create_dm room
  (`mailto:test@graysonadams.com`) had no
  `net.graysons.email.capabilities`, since create_dm has no remote event
  to run publishRoomState after, and the group resync live mail queues
  had none either until the first message.

## Next

- Live checks the parent session runs itself: sending, flags, Trash moves,
  card writes (all tested against fakes only).
- Not verified here: the Docker image build, and pins and read markers
  against a real homeserver (the bot needs power to change
  `m.room.pinned_events`, which bridgev2 normally grants it).

## Known limits

- A 📤 or ❌ whose email ends up cancelled or failed has no message row to
  be stored against, so the connector answers it with a success status as
  an error and bridgev2 logs "Failed to handle Matrix reaction" for it.
- A crash between sending an email and writing `{}` to
  `net.graysons.email.pending` leaves the old content in the room until
  the room's next waiting email.

- Room features cannot say "editable only while waiting": with a cooldown,
  edits are declared partial and an edit to a sent email is refused with an
  error notice (ruling 21). An accepted edit's success status also gives the
  edit event a delivery receipt.
- An email marked unread again in Fastmail is not marked unread in Matrix
  (Matrix has no per-message unread).

## Blocked

Nothing. Live Fastmail calls are read-only (session, queries, gets,
changes); write paths are tested with fakes only.
