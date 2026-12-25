# Fastmail email bridge: design

Status: design agreed 2026-12-05; build in progress.

## Givens (from reading, 2026-12-05)

- Built like matrix-xbox-bridge and macoun-matrix: mautrix-go bridgev2, Go.
- Fastmail JMAP offers `urn:ietf:params:jmap:mail`, `submission` and `contacts`; the
  fastmail MCP in ~/repos/mcp-gateway/servers/fastmail already uses all three.
- Seam (FluffyChat fork, /mnt/c/src/fluffychat, branch feat/integration2) talks to bridges
  through bridgev2 provisioning proxied at
  `{homeserver}/_matrix/client/unstable/net.graysons.bridge/{name}/v3/...`, with names in
  `provisionedBridgeNames` (imessage, gmessages, telegram, linkedin, xbox). New Chat merges
  `GET /v3/contacts` from every bridge and starts chats with `POST /v3/create_dm/{id}`.
- Seam merged contacts (`im.fluffychat.merged_contacts` account data): one person's rooms
  across networks in one chat list entry and one merged timeline; at most one room per
  network; send mode `send_via` or `last_received`; replies stay on their message's network.
- Merge suggester reads ghost localparts shaped `<prefix>_mailto=3a<address>`, so an email
  ghost in that shape (`fastmail_mailto=3a<address>`) is recognised. The "Merge with..." candidate rule matches one-to-one
  chats on the same phone number only, so an email-only room is not a candidate today.
- Bridge-to-Seam contract precedent: docs/send-handle.md (state event + provisioning
  endpoint) in macoun-matrix.

## Standing principle (Grayson, 2026-12-05)

Everything must scale beyond email to every bridged network and use Matrix-wide conventions,
not email-only ones. Layering:
- Bridge: one room per person per network; folds that person's identifiers on the network
  into it. Publishes identifiers as URIs (`mailto:`, `tel:`) on the ghost profile, which
  bridgev2 already does for every bridge (`Identifiers` in the Beeper profile extra:
  remote_id, identifiers, service, network), and `m.bridge` state (MSC2346) per room.
- Client (Seam): the cross-network person, keyed on those URIs, in its namespaced account
  data. No email-specific code.
- Shared contract for all our bridges, not per bridge: one identifiers state event and
  provisioning endpoint (list, add, remove, which one replies use), generalising
  send-handle. Name and shape to settle when its decision comes up.

## Config toggles (Grayson, 2026-12-05: cheap ones become bridge config)

| Ruling | Key | Default |
|---|---|---|
| 2 (amended) | `sync_scope` (`vips` or `all`), `vip_group_name` | `vips`, `VIPs` |
| 3 | `backfill.initial_batch`, `backfill.max_age` | 50, unset (everything) |
| 5a | `send_delay_seconds` (0 = immediate), `pending_reaction` | 60, on |
| 7 | `strip_quotes`, `strip_signatures`, `attach_original` | on, on, on |
| 9 | `bridge_group_threads` | on |
| 9 (amended) | `max_new_group_rooms` | 25 |
| 10 | `min_inline_image_kb`, `max_attachment_mb` | 10, homeserver limit |
| 11 | `sync_read_state`, `sync_flags_as_pins` | on, on |
| 12 | `sync_deletes` | on |
| 13 | `remote_avatar_lookup` (Gravatar/BIMI) | off |
| 16 | `default_notifications` (`all` or `quiet`) | all |
| 21 | `send_corrections` | off |
| 5b | `quote_replies` (each account can override it) | on |
| 22 | `bridge_list_mail` | off |

Deliberately not toggles (a second code path each): 1a address storage, 4 push, 5 threading,
8 subjects. New rulings get checked against this rule as they land.

## Rulings

(one per decision, in order)

1. **Room model (2026-12-05): one room per person.** A room holds a set of the person's
   addresses. The set starts from their Fastmail contact card (or the one address, when there
   is no card) and the user can add more addresses to the chat by hand. Mail from or to any
   address in the set lands in that room. Ghost named after the primary address in the
   `<prefix>_mailto=3a<address>` shape (`fastmail_mailto=3a...`) so Seam's merge suggester recognises it.
1a. **Hand-added addresses (2026-12-05): saved to the Fastmail contact card.** The card is
   the source of truth: adding an address in Seam writes it to the card (creating a card if
   none exists), and card edits made anywhere (Fastmail web, phone) add or remove addresses
   from the chat. Bridge needs contacts write access. Seam reaches it through a provisioning
   endpoint, and the bridge publishes the address list as a state event (send-handle
   pattern). The Matrix spec does not govern either choice.
2. **Adding people (2026-12-05): only by starting them in Seam.** New Chat row, pick the
   network in the start sheet, bridge creates the room and backfills, through the standard
   bridgev2 `GET /v3/contacts` and `POST /v3/create_dm`. Mail from people never started stays
   in Fastmail only. No Fastmail contact-group automation (does not scale to other networks).
   New Chat row with many addresses: first address plus "+N more"; search matches any of them.
   **Amendment (Grayson, 2026-12-05): VIPs sync automatically.** With `sync_scope: vips`
   (the default) every person in the Fastmail VIPs group is started, and their room created
   and backfilled (ruling 3) without New Chat (see "no empty rooms" below), at login and whenever ContactCard/changes shows
   the group or a member changed. A Fastmail VIP is not a card property: it is membership in
   a ContactCard with `kind: "group"` named `vip_group_name` (default "VIPs"), whose
   `members` are keyed by the member card's `uid`. Mail whose people include no VIP and no
   already-bridged person is ignored (not bridged, not marked read, untouched). People
   started by hand still work and stay bridged; leaving VIPs stops nothing and deletes no
   room. `sync_scope: all` keeps the original behaviour (only people started by hand).
   Group threads (ruling 9) qualify when they include a bridged person.
   **Found live (same day): no empty rooms.** A VIP is started at login (their addresses
   recorded, so their mail and group threads are bridged), but their own room is created
   only when one of their newest `backfill.initial_batch` emails routes to it; otherwise the
   first such email creates it. Fastmail can hold one address on two cards (an "Autosaved"
   card beside the curated one); the card that owns an address decides the person, so the
   room, the group key and the ghost's name. A card in the VIPs group wins, then the lowest
   card id, and the choice never depends on map order. Before this, the owner changed from
   one contact sync to the next, which created group rooms that their own backfill then
   routed elsewhere (empty), and flipped ghost names between the two cards ("Pea" and
   "Payton Adams"). Rooms made empty before this are removed by hand with the
   `clean-empty-rooms` command (dry run by default, `--apply` deletes), which counts a room
   as empty only when the homeserver has no non-state event in it.
   **Name (same day):** the bridge is "fastmail": repo and binary
   `matrix-fastmail-bridge`, network id, appservice id and provisioning name `fastmail`,
   ghosts `@fastmail_mailto=3a<address>`, bot `@fastmailbot`, display name "Fastmail".
3. **History (2026-12-05): recent first, rest in the background.** Newest ~50 emails on
   creation, then the bridgev2 backfill queue imports everything older in batches, so the
   whole history ends up in Matrix and searchable. Trash and Spam skipped; sent mail comes in
   as the user's own messages.
4. **Live mail (2026-12-05): JMAP EventSource.** One outbound server-sent events connection
   to Fastmail; on reconnect, `Email/changes` from the last saved state so nothing is missed.
   No public endpoint, no polling.
5. **Which email thread a message joins (2026-12-05): thread-aware.** A plain message
   continues the most recent email thread with that person ("Re: <subject>", In-Reply-To and
   References set). A Matrix reply (`m.in_reply_to`) to a specific email answers that email,
   sent to the address it came from. Never one new email per chat message.
   Prior art: postmoogle maps email threads to Matrix threads (m.thread); famedly-email-bridge
   collects messages for a time window before sending one email.
5a. **Cooldown (2026-12-05, controls 2026-12-06): grouping, native controls.** The bridge
   holds outgoing mail for a debounce window (default 60 s, a setting; reset by every new
   line or edit), then sends one email; separate messages from any client are grouped. Edits
   and deletes before the timer fires change the email. Everything is native Matrix, so it
   works in every client (Grayson, 2026-12-06):
   - The bridge bot reacts to the waiting email's newest message with ⏳, 📤 (send now) and
     ❌ (cancel); when a newer line joins, the set moves to it, so one set per waiting email.
     A restart puts a fresh set on the newest waiting message and removes any left behind.
   - 📤 from anyone but the bridge bot or a ghost, on any message of the waiting email,
     sends all of it now; ❌ cancels all of it. Both are consumed: nothing reaches Fastmail.
     On a message that is no longer waiting they are ordinary reactions (ruling 20). The
     `send-now` and `cancel` commands do the same, and deleting a waiting message takes it
     out of the email (the email is dropped when nothing is left).
   - On send (timer, 📤 or command), cancel or failure the bot redacts its three reactions,
     and the user's 📤 or ❌ that did it too (Grayson, 2026-12-08: a spent control left on a
     sent email reads as a reaction to it).
   - Cancel marks each message's status failed with the reason "Cancelled" and the bot posts
     an `m.notice` "Cancelled. Not sent." with the text in a code block and any file names
     listed below it.
   - Room state `net.graysons.email.pending` (state key `""`, from the bridge bot) holds
     `{"send_at": <ms epoch>, "events": ["$ev", ...]}` while an email waits, rewritten each
     time the timer restarts, and `{}` after send, cancel or failure. Seam draws its
     countdown from it.
   - Delivery receipts (`delivery_receipts`) arrive when the email is actually sent.
   After the timer fires the email is handed to Fastmail and cannot be recalled; no second
   undo-send delay. Rejected: holding the homeserver's acknowledgement (no spec mechanism;
   MSC4140 delayed events is opt-in in Synapse, unstable, invisible to the bridge and to
   other clients); a provisioning API for send-now and cancel (client-specific, where
   reactions and state work everywhere).
   `pending_reaction: false` leaves out the bot's reactions; 📤 and ❌ from the user still
   work.
5b. **Reply quoting (Grayson, 2026-12-08): like an email client's Reply.** An email that
   answers another (a Matrix reply, or a plain message continuing the latest thread) carries
   that email below the user's text: "On Fri, Dec 4, 2026 at 3:04 PM, Bob <bob@example.net>
   wrote:", then the whole original, its own quoted history included, as `> ` lines in the
   text part and a `<blockquote type="cite">` in the HTML part. The original is cleaned to
   the HTML the bridge posts to Matrix (no scripts, styles or pictures). The time is in the
   sender's zone from their Date header. A message with a subject starts a thread and quotes
   nothing; a correction (21) quotes nothing. If Fastmail cannot return the original the
   reply goes without a quote. On by default (`quote_replies`); each account overrides it
   with `quote-replies on|off` or `PUT /v3/settings` (Seam's account settings). Incoming
   replies are unaffected: `strip_quotes` still removes quoted history before Matrix.
6. **Sending address (2026-12-05): the iMessage send-handle rule.** Per chat: chosen address,
   else the one they last wrote to, else the default Fastmail identity. Candidates are the
   Fastmail identities (incl. aliases). Same state event and provisioning endpoint shape as
   send-handle, as part of the shared all-bridge contract; Seam's existing send-from menu
   shows it; other clients use the `send-from` command. Group rooms choose too. Contract:
   "Client contract", send-from picker, below.
7. **Email body (2026-12-05): cleaned, original attached.** Strip quoted history, signature
   and legal footer; keep formatting as Matrix `formatted_body` HTML (links, bold, lists);
   attach the full original as an `.html` file (Seam may render it in a reader). Trimming is
   heuristic, which is why the original is attached. The original is its own
   `m.file` event sent before the text, so a room's newest event, which chat lists preview,
   is the text or an attachment (Grayson, same day: other clients keep the file). Pictures shown only inside the
   stripped quote are not bridged as attachments: a Fastmail reply re-embeds the quoted
   message's pictures, which arrived with that message (found live, same day). They stay in
   the original. No original is attached when its HTML shows nothing (whitespace, empty tags,
   `<br>`, an empty signature wrapper), and an email with no text but attachments sends no
   text event: its first attachment carries the email's state in the text part's place. One
   with neither shows its subject in bold, or "(empty email)" (found live 2026-12-06: a
   file-only note to self arrived as an 11-byte `email.html` and an empty `m.text`).
9. **Group emails (2026-12-05): their own group chat.** One group room per set of people
   (you + everyone on To/CC), named after them; subjects mark separate threads inside it.
   The name is built by the bridge, so the room carries the state event
   `dev.macoun.group_name` (state key `""`, content `{"generated": true}`), the marker the
   iMessage bridge sets for names it builds; Seam ranks a user-given name above it. Rooms
   made before the marker get it at the next start. The built name follows the members:
   at connect and after each contact change, a group room's people are mapped to the cards
   that own their addresses now, and the name is rebuilt. A name set by hand (the room shows
   a name other than the last the bridge set) is never replaced, there or when someone is
   newly CC'd. Found live 2026-12-06: after Payton's address moved to his own card, his
   group room kept "Pea" in its name and its people key still named the old card, so new
   mail with the same people would have routed to a new group room. Every path that names
   a group room or syncs its members' ghosts (the connect and contact-change resync, live
   mail, discovery, a portal sync through `GetChatInfo`) reads its stored people as the
   cards that own their addresses now: one entry per person, named after that card, and a
   card no longer in the contacts is dropped. Found live 2026-12-06 23:16: the resync's
   corrected people were written over an older row of the room, behind a newer stale one,
   so the next email read the stale set, added the current cards to it, and named the room
   "Alice, Emily, Payton, Pea, <Alice's address> and <Taylor's address>" (six entries
   for four people) and Payton's ghost "Pea"; the newest write now always becomes
   the room's newest row, and a restart repairs such a room.
   Typing is reply-all with To and CC preserved; a label above the composer shows who it goes
   to. Someone newly CC'd joins with a notice. Only live mail adds people: backfill reads
   newest first, so someone on an older email of a thread who is not in its room was left
   out later, and that email goes to the group of the people it was between, if it has a
   room. Found live 2026-12-25: someone who wrote to three people, and whom the answer left
   out, was added to a new room for the other two and the user. Replying to one person happens from their own
   chat. BCC'd mail goes to the sender's own chat and replies go only to the sender. Only
   threads including at least one added person are bridged. All plain Matrix (rooms,
   members, notices).
   **Amendment (Grayson, 2026-12-05): past group threads get rooms too.** At login and
   whenever the people with rooms change, the bridge looks through each bridged person's
   newest `backfill.initial_batch` emails (within `backfill.max_age`), routes them as live
   mail would, and creates and backfills the group room of each thread that includes a
   bridged person (your own identities left out, BCC and list mail as above). At most
   `max_new_group_rooms` new rooms per pass (default 25), most recently active first. A
   pass runs only when the set of person rooms changes, one at a time, so a start (login
   plus the first contact sync) or a reconnect does not spend the cap twice. Each email
   lands in exactly one room: the first room to take it keeps it, and later routing
   cannot move or copy it. Found live: most of some VIPs' mail is family or team threads, so
   their own rooms were empty while the group rooms never existed. A pass treats a thread
   as one room, as live mail does: the room its newest email routes to, recorded before any
   backfill, and it skips mail already in a room. Found live 2026-12-06: Payton's address moved
   from one card to another when the card-owner rule changed (VIP first, then lowest card
   id), so discovery computed a new set of people for a thread already in a group room and
   created a second room, whose backfill skipped the mail the first room had claimed and left
   it empty. The thread rule covers the same failure for a thread whose people changed
   partway (someone newly CC'd), found while fixing it.
8. **Subjects (2026-12-05): set on demand.** Matrix has no per-message subject. Shown as a
   bold first line (`**Subject**` / `<strong>`) on the first message of each email thread,
   as macoun-matrix renders iMessage subjects, plus an exact copy in a namespaced custom key
   for Seam's styling and the bridge's own use. Replies do not repeat it. New thread with a
   subject: Seam's "S" button (sets the key) or the `subject <text>` bridge command in any
   client; without one, messages continue the latest thread (ruling 5).
10. **Attachments (2026-12-05): real attachments only.** Each attached file or photo is its
   own image/file part below the email text (bridgev2 multi-part message). Tracking pixels,
   logos, signature icons and small layout images are skipped (still in the attached
   original). Outgoing files join the pending grouped email (5a). Over the homeserver upload
   limit: a note linking the email in Fastmail.
11. **Read state and flags (2026-12-05): both synced both ways.** Matrix read receipt marks
   the emails `$seen`; reading in Fastmail marks the room read via double puppeting. Never
   send MDN read receipts to senders. Fastmail flag (`$flagged`) maps to a pinned message
   (`m.room.pinned_events`) in both directions.
12. **Delete and archive (2026-12-05): deletes sync both ways; archive does not.** Matrix
   redaction moves the email to Fastmail Trash; deleting in Fastmail redacts the chat
   message. Only the user's copy; sent mail cannot be unsent, except a message still in the
   cooldown, which is cancelled. Archiving in Fastmail leaves the chat alone; Seam never
   moves Fastmail folders.
13. **Names and pictures (2026-12-05): local only.** Name: contact card, else the From
   display name, else the address; kept in sync. A name that is empty after trimming
   whitespace counts as none (found live: a card named " " gave a ghost a blank name). Picture: contact card photo, else initials.
   A card-backed ghost is checked at connect and after each contact change and updated
   when its name or picture differs (`resyncGhosts`), so a renamed card or an address that
   moved to another card needs no new mail; only existing ghosts are touched.
   No outside lookups by default (`remote_avatar_lookup` off). A picture that cannot be
   fetched (no Gravatar for the address) is tried once per ghost and avatar id, not again
   for every email the ghost sent.
14. **Search (2026-12-05): Matrix search only.** Portal rooms unencrypted like the other
   bridges (only the Xbox bridge sets `encryption.allow: true`, for its login DM), so Synapse
   server-side search works in every client and covers the full backfilled history of added
   people. Mail from others: Fastmail's own search. Plaintext in Synapse's database, as with
   the other bridges.
15. **Merging with other networks (2026-12-05): match on any shared identifier.** The bridge
   publishes every email and phone number on the contact card as ghost identifiers
   (`mailto:`/`tel:` in the bridgev2 profile identifiers). Seam change (design note, not
   requested): merge candidates and suggestions match on any shared `tel:` or `mailto:`
   identifier instead of phone only; still suggest-then-accept. Existing send modes apply in
   the merged screen.
16. **Notifications (2026-12-05): like any chat.** New email rooms keep the default push
   rules; per-room mute in any client. Toggle `default_notifications: all | quiet` (quiet
   sets the room to mentions-only via double puppeting), default `all`.
17. **Shared contract (2026-12-05): one generic contract for all bridges.** State event
   `net.graysons.bridge.identifiers`, state_key "", content version 1: `network`, `theirs`
   (list of `{uri, source: card|added|seen, last_wrote_from}`), `send_from`, `reason`,
   `available`, `changeable`. Provisioning `GET`/`PUT .../v3/identifiers/{roomID}` (read,
   set send_from) and `POST`/`DELETE` to add or remove one of theirs. Email bridge ships it
   first; macoun-matrix adds it beside `send_handle` and retires `send_handle` once Seam has
   moved over. Exact error codes follow the send-handle table.
18. **Login (2026-12-05): the standard bridgev2 login flow, one token-paste step.** The
   Matrix spec defines homeserver login only; bridgev2 login flows are the bridge-side
   standard (bot `login` command in any client, provisioning `/v3/login/*` for Seam). Needs
   a NEW dedicated Fastmail API token with Email (full), Email submission and Contacts.
   Checked 2026-12-05 by read-only session lookup: `2fa-notify` has mail only and
   `portfolio-site` mail + submission; neither has contacts, and sharing would tie
   revocation together. The token is stored in the operator's secret manager.
19. **Forwarding (2026-12-05): copies, plus a `forward` command.** Matrix has no forward
   relation; client forwards arrive as ordinary new messages and follow rules 5 and 5a.
   Replying to an email with `forward <address or added person>` sends a real "Fwd:" email
   with the original text, headers and attachments. Seam may offer it as "Forward as email"
   in the message menu.
20. **Reactions (2026-12-05): stay on the Matrix side.** The bridge ignores reactions to
   emails; nothing is sent. (The bridge's own ⏳, 📤 and ❌ from 5a, and a user's 📤 or ❌
   on a waiting email, are 5a's controls.)
21. **Edits after sending (2026-12-05): refused visibly.** Room features declare sent
   messages not editable (Seam hides Edit); in other clients the edit gets bridgev2's
   standard "not delivered" error notice. Toggle `send_corrections` (send the new text as a
   "Correction:" reply), default off.
22. **Automatic mail (2026-12-05): handled by type.** Out-of-office (`Auto-Submitted:
   auto-replied`): an `m.notice`, no notification. Bounces: attached to the user's own
   message as a failure (⚠️ + standard error notice). Mailing-list posts (`List-Id`): left
   out of person chats, stay in Fastmail; toggle `bridge_list_mail`, default off.
23. **Note to self (Grayson, 2026-12-06): your own address is a chat.** New Chat with one of
   your own addresses starts an email chat with yourself, as emailing yourself in Fastmail
   does. One room per address, `mailto:<address>`, created by `create_dm` (a second call
   returns it) and never ahead of time for every identity. The other party is the ghost of
   that address, named after the identity that sends as it (else the address), never after a
   contact card that lists it. Your messages there are yours (double puppeting), as in every
   room; the ghost only stands in for the address. Mail from any of your addresses, a
   reply alias at a wildcard identity's domain included, is sent as you under the login's
   one remote id, never through a ghost of that address (found live 2026-12-06: 16 alias
   ghosts in one backfill). **Amendment (Grayson, 2026-12-06): forwards are not notes.**
   Mail an alias service forwarded is someone else's and is not bridged at all, in any
   room; it stays in Fastmail like mail from anyone not started. addy.io rewrites From to a
   reply address at the alias's domain (`alias+sender=domain@aliasdomain`), which a wildcard
   identity makes one of yours; it is recognised by the `X-AnonAddy-Original-Sender` and
   `X-AnonAddy-Original-From-Header` headers addy.io adds to every forward, not by the
   address's shape. Notes to self are only mail you wrote. Forwards bridged before this are
   removed with `clean-alias-mail` (dry run by default, `--apply` redacts them, drops their
   rows and kicks the aliases' ghosts from the room). For the default identity the ghost's id is the login's own
   remote id, so the room's member list seats the user without one (bridgev2
   accepts a member that is only "from me") and the ghost keeps its entry. Routing: mail from
   one of your identities whose To and CC are all your own addresses goes to the note-to-self
   room of the first of those recipients that has one, live and in history; without one it
   stays in Fastmail like mail from anyone not started. Mail with anyone else on it routes as
   before. A note to self can be in Fastmail twice (the copy in Sent and the one delivered to
   the inbox, sharing a Message-ID), so only the first copy seen is bridged (`email_copy`),
   and a send from the room records its own copy so the delivered one is not echoed. History
   asks Fastmail only for mail to the address from your identities. Sending from the room
   writes to its address alone, from the address the send-from picker gives (send_handle). Its
   identifiers are fixed, as a group's are: `changeable: false`, and adding, removing or
   choosing through `/v3/identifiers` is refused (`NOT_CHANGEABLE`). VIP sync is unchanged: a
   VIP card holding only your own addresses still gets no room.

## Client contract (for Seam)

What a client can rely on, beyond the identifiers contract (`docs/identifiers.md`).

**Capabilities (Grayson, 2026-12-06).** Every Fastmail room (person, group, note to self)
has room state `net.graysons.email.capabilities`, state key `""`, from the bridge bot:
`{"subject": 2, "cooldown": 2}`, each the version of a contract the room supports. `subject`
is the `net.graysons.email.subject` key on a message (ruling 8); `cooldown` is ruling 5a's
reactions and `net.graysons.email.pending` state. Sent when a room is created and once at
connect for older rooms; not resent while the content is unchanged.

**Message keys.** Custom keys in the content of the `m.room.message` events made from an
email (live mail and backfill alike):

| Key | On | Value |
|---|---|---|
| `net.graysons.email.subject` | the first message of a thread (ruling 8) | the email's exact subject |
| `net.graysons.email.original` | the attached original `.html` `m.file` (ruling 7) | `true` |
| `net.graysons.email.id` | every event of the email: the original, the text, each attachment (or its too-large notice) and a newly-CC'd notice (Grayson, 2026-12-06) | the email's JMAP id, the same on all of them |

`net.graysons.email.id` pairs an original with its text. Events bridged before it was
added do not carry it and are not edited to add it; for those a client falls back to the
events' order (the original is sent just before its text).

**New Chat with any address (Grayson, 2026-12-05).** Any valid email address starts a
Fastmail chat, VIP or not, card or not, through the standard bridgev2 provisioning API
under the `fastmail` login (the same calls Seam's New Chat makes for other networks):

- `GET /_matrix/provision/v3/resolve_identifier/{identifier}` checks it and returns the
  ghost (`fastmail_mailto=3a<address>`), the name and the `mailto:`/`tel:` identifiers,
  plus the room if a chat already exists.
- `POST /_matrix/provision/v3/create_dm/{identifier}` creates the room (or returns the
  existing one) and answers as soon as the room exists; its history (the newest
  `backfill.initial_batch` emails) follows in the background, oldest first. Mail that
  arrives while the room is made, and a message the user sends meanwhile, are handled after
  it, so every history event is older than them. A restart before the history is in sends
  it at the next connect. `resolve_identifier` with `createChat` and the `start-chat`
  command do the same. Found live 2026-12-06: a note-to-self `create_dm` took 12 s, 4 s
  of it the history query and 7 s sending the history, with Seam on "Loading..."
  throughout.

`{identifier}` may be a bare address, a `mailto:` URI or `Name <address>` (the name is used
when no contact card names the person); a phone number or `tel:` URI works only when a
contact card holds it. An address on a contact card opens that card's room, which holds
every address on the card (ruling 1). One of the user's own addresses (an identity, or any
address at a wildcard identity's domain) resolves like anyone else and opens that address's
note-to-self room (ruling 23). Errors: a malformed identifier is `M_INVALID_PARAM`; an
unknown phone number gives bridgev2's not-found response (`M_NOT_FOUND`). A chat started
this way is created even with no mail yet, since the user is about to write.

**Send-from picker (Grayson, 2026-12-05): the iMessage send-handle contract, v1.** Mirrors
the iMessage bridge (Seam's `imessage_handles_contract.dart`) so one client picker serves
both; Seam keeps a per-bridge contract file (`fastmail_handles_contract.dart`).

- `GET /_matrix/provision/v3/send_handle/{roomId}` (through Seam's proxy,
  `/_matrix/client/unstable/net.graysons.bridge/fastmail/v3/send_handle/{roomId}`), with the
  same authentication as the bridge's other provisioning calls, returns the content below.
- `PUT` on the same path with `{"send_from": "<uri>"}` chooses an address and
  `{"send_from": null}` clears the choice. The choice is stored before the answer, which is
  the new content, and every later email from the room uses it. A client treats an answer
  whose `send_from` differs from what it asked for as "not applied".
- Room state `net.graysons.fastmail.handles`, state key `""`, sent by the bridge bot only
  when the content changes. Same content as the endpoint:

| Field | Meaning |
|---|---|
| `send_from` | `mailto:` URI the next email goes from, or null when the account has no identity |
| `reason` | `"chosen"` (a choice is set), `"addressed"` (the identity they last wrote to, the default for replies), or `"default"` (the account's default identity) |
| `chosen_by` | with `"chosen"`: `"client"` (this API, or the `send-from` command) or `"fastmail"` (the user sent from another identity in Fastmail itself, which moves the choice there); otherwise null |
| `addressed` | `mailto:` URI of the user's address they last wrote to, or null |
| `their_address` | person room: `mailto:` URI of their address they last wrote from (else their first); group room: null |
| `available` | the account's concrete identities as `mailto:` URIs |
| `available_patterns` | wildcard identities as `mailto:*@domain` URIs (Fastmail addition): any address at the domain can send, so the picker offers "type a local part" for each |
| `changeable` | always true: email groups can send from any identity, unlike iMessage groups |

  No `service` field (iMessage's `"SMS"` does not apply).
- `PUT` accepts an identity's own address or any address matching a pattern (recorded as
  typed, lowercased); the pattern itself, a `tel:` URI or any other address is refused.
- Errors, by HTTP status with errcode and message: 400 `NET.GRAYSONS.BRIDGE.NOT_YOUR_ADDRESS`
  (not an address the account can send from) or `M_BAD_JSON`; 404 `M_NOT_FOUND` (not a
  bridged room of this user); 503 `NET.GRAYSONS.BRIDGE.NOT_CONNECTED` (identities not loaded
  yet). Never 409: nothing is unchangeable.

The identifiers contract (`docs/identifiers.md`) still carries `send_from` for its own
clients; both read and write the same per-room choice.

**Account settings (2026-12-08).** `GET /_matrix/provision/v3/settings` (through Seam's
proxy, `/_matrix/client/unstable/net.graysons.bridge/fastmail/v3/settings`) returns the
calling user's Fastmail account settings; `PUT` with the fields to change stores them and
returns the new settings. One field so far:

| Field | Meaning |
|---|---|
| `quote_replies` | bool: sent replies quote the email they answer (5b). Defaults to the bridge's `quote_replies` until the account sets it. |

Errors: 400 `M_BAD_JSON` (a `PUT` without `quote_replies` as a bool); 404 `M_NOT_FOUND` (the
user has no Fastmail login). A client hides its setting when the route answers 404 for an
older bridge.

## Open, in order

(none; design walkthrough complete 2026-12-05)

