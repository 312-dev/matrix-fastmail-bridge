# Unreleased

* The history of a new group room no longer adds someone to it: a person
  whom an old thread later left out was taken for one newly CC'd, joined
  the room, and mail with them landed there too. Rooms already changed
  this way are not repaired.
* A sent reply quotes the email it answers below your text ("On <date>,
  <name> wrote:" and the original), as an email client's Reply does. On by
  default (`quote_replies`); each account can turn it off with
  `quote-replies off` or `PUT /v3/settings`.
* A 📤 or ❌ that sends or cancels a waiting email is removed along with
  the bot's own, instead of staying on the sent email as a reaction.
* Every Matrix event made from an email carries its JMAP id in
  `net.graysons.email.id`, so a client can pair the attached original with
  its text. Events bridged before do not have it.
* A group room is named with one entry per person, after the contact card
  that owns their address, also when new mail arrives: a contact change
  could leave a room named "Alice, Emily, Payton, Pea, ..." with a person
  twice and their ghost named after an old card. A restart repairs rooms
  and ghosts left that way.
* A contact or display name of only spaces is treated as no name, so the
  person shows as their address instead of a blank name.

* Every new room has its `net.graysons.email.capabilities` and
  identifiers state as soon as it exists, New Chat rooms included.
* Mail forwarded by addy.io (From rewritten to an alias at one of your
  domains) is no longer bridged as a note to self, or at all.
  `clean-alias-mail [--apply]` removes forwards bridged before.
* New Chat answers as soon as the room exists instead of after its
  history: the newest emails fill in right after, oldest first, and a
  message typed meanwhile goes out after them. A room whose history was
  cut short by a restart gets it at the next connect.
* With `remote_avatar_lookup` on, an address without a Gravatar is looked
  up once, not again for every email in a backfill.
* Mail from your own addresses no longer creates a Matrix ghost per
  address (one for every reply alias at a catch-all domain), which slowed
  a note-to-self backfill by about 0.2 s an email.

* A waiting email shows ⏳, 📤 and ❌ from the bridge bot on its newest
  message, in every client: react 📤 to send it now or ❌ to cancel it.
  A cancel marks the messages failed ("Cancelled") and the bot posts
  "Cancelled. Not sent." with the text; the `cancel` command does the same
  instead of replying with a count. Rooms carry `net.graysons.email.pending`
  (when it goes out and which events it holds) and
  `net.graysons.email.capabilities` state for clients.

* An email that is only an attachment arrives as that attachment, without
  an empty text message (shown in Seam as an unknown message) or an
  `email.html` original with nothing in it.

* New Chat with one of your own addresses starts a note-to-self chat
  instead of failing with "that is one of your own addresses". Mail you
  send only to your own addresses lands there, once per note.
* Send-from picker: `GET`/`PUT /v3/send_handle/{roomId}` and the
  `net.graysons.fastmail.handles` state event, the iMessage bridge's
  contract plus `available_patterns` for wildcard identities; group rooms
  can choose too, and a send from another identity in Fastmail moves the
  choice (`chosen_by: "fastmail"`).
* First version: incoming mail, VIP rooms, backfill, sending with a
  cooldown, read state, flags as pins and deletes both ways, and the
  identifiers contract (docs/identifiers.md).
* Past group threads with a bridged person get their group rooms at login
  and on contact changes (`max_new_group_rooms`).
* VIP cards that hold only your own addresses get no room.
* Group discovery spends `max_new_group_rooms` once per change in the people
  with rooms, not once per start, contact sync and reconnect.
* Group rooms follow contact changes: a member's new name rebuilds the
  room's generated name, and an address that moves to another card keeps
  mail with the same people in the same room. Names set by hand are left
  alone, also when someone is newly CC'd.
* Group discovery creates one room per thread, so a thread where someone
  was newly CC'd no longer leaves an empty room for its earlier people, and
  it skips mail already bridged into another room.
* An email is bridged into one room only; backfill no longer copies it into
  a second room after routing changes.
* Ghost profiles are set one at a time by the bridge, so rooms created
  together no longer send concurrent display name updates.
* An address on two contact cards belongs to the VIP card, else the lowest
  card id, every time; it used to change between contact syncs, creating
  empty group rooms and switching a person's name between the two cards.
* Ghost names and pictures are checked against the contact cards at
  connect and after each contact change, so a renamed card or an address
  that moved to another card reaches Matrix without waiting for new mail.
* A VIP's own room is created once there is mail with them alone, not
  empty at login.
* Pictures that appear only in the quoted part of a reply are no longer
  bridged again as attachments.
* The attached original is sent before the email's text, so chat lists
  preview the text instead of "Re.html".
* `clean-empty-rooms [--apply]` lists, then deletes, rooms with nothing
  but state in them.
* Group rooms carry `dev.macoun.group_name` (`{"generated": true}`) so
  clients know the bridge built their name; existing rooms get it at the
  next start.
