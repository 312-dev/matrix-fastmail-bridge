# matrix-fastmail-bridge

A Matrix puppeting bridge for Fastmail email, built on
[mautrix-go bridgev2](https://github.com/mautrix/go). Each person you email
is a Matrix room, with a ghost user for them; email with several people gets
its own group room. The agreed behaviour is in
[docs/design.md](docs/design.md), and what is built so far in
[STATUS.md](STATUS.md).

It talks to Fastmail over JMAP with an API token: an EventSource push
connection for new mail and contact changes, `Email/changes` to catch up
after any gap, and `EmailSubmission/set` to send. Nothing polls and no
public endpoint is needed.

## What it does

- **Who gets a room.** With `sync_scope: vips` (the default) everyone in your
  Fastmail VIPs is bridged automatically, at login and whenever someone is
  added to VIPs; their own room appears once there is mail with them alone
  in it. Anyone else gets one when you start a chat with them from a
  client (New Chat, `create_dm`, or `start-chat <address>`). One of your own
  addresses works too: it starts a note-to-self chat, which gets the mail
  you send to that address and nobody else. Mail with nobody
  who has a room stays in Fastmail, untouched. `sync_scope: all` turns the
  automatic VIP rooms off. Group threads with anyone who has a room get
  their own group room (its built name marked as generated for clients,
  and rebuilt when a member's contact name changes; a name you set by hand
  stays),
  both as new mail arrives and from recent history
  (`max_new_group_rooms` new ones each time the set of people with rooms
  changes, 25 by default).
- **Incoming mail.** Quoted history, signatures and legal footers are
  removed; the full original is attached as an `.html` file, sent just
  before the text so chat lists preview the text (not when it shows
  nothing). An email with no text but attachments is just its
  attachments; one with neither shows its subject. The first
  message of each email thread starts with its subject in bold. Real
  attachments become their own messages; small inline images (logos,
  signature icons, tracking pixels) and pictures that are only in the quoted
  history are left out. Out-of-office replies
  arrive as notices; bounces mark your own message as failed with ⚠️;
  mailing-list mail stays in Fastmail.
- **History.** The newest 50 emails when a room is created, the rest in the
  background, Trash and Spam left out.
- **Sending.** A message continues the latest email thread with that
  person; a Matrix reply answers that specific email. Messages wait for a
  cooldown (`send_delay_seconds`, 60 by default) and go out together as one
  email. Until then the bridge bot reacts to the newest waiting message with
  ⏳, 📤 and ❌: react 📤 yourself to send it now, ❌ to cancel it (the bot
  answers "Cancelled. Not sent." with the text). The bot removes your 📤 or
  ❌ along with its own once it has acted. The delivery receipt
  arrives when the email is actually sent. Edits and deletes during the
  cooldown change the email. After sending, edits are refused with an error
  notice (or sent as a "Correction:" reply with `send_corrections: true`).
  A reply quotes the email it answers below your text, as an email client's
  Reply does (`quote_replies`, on by default; `quote-replies off` turns it
  off for your account).
  Reactions stay on the Matrix side.
- **Sending address.** Per chat: the address you chose, else the one they
  last wrote to, else your default Fastmail identity.
- **Read state, flags, deletes.** Reading in Matrix marks the email seen in
  Fastmail and the reverse; Fastmail's flag and Matrix pins mirror each
  other; deleting moves the email to Trash, and mail deleted or trashed in
  Fastmail is removed from Matrix. Each is a toggle. Read receipts are
  never sent to the other person.
- **Identifiers.** Each room publishes which addresses of theirs it holds
  and which of yours it sends from, in a state event and a provisioning
  endpoint shared with other bridges: see
  [docs/identifiers.md](docs/identifiers.md).

## Commands

In a chat room, with the command prefix (`!fastmail` by default):

| Command | Does |
|---|---|
| `send-now` | Sends the waiting email now. |
| `cancel` | Drops the waiting email. |
| `subject <text>` | The next message starts a new thread with this subject. |
| `send-from [address]` | Chooses the address this chat sends from; lists them without one. |
| `forward <address or name>` | As a reply to an email: forwards it with its attachments. |

In the management room with the bridge bot:

| Command | Does |
|---|---|
| `quote-replies [on\|off]` | Whether the emails you send quote the email they answer; shows the setting without an argument. |
| `clean-empty-rooms [--apply]` | Lists your Fastmail rooms that hold nothing but state (asking the homeserver, not the bridge's tables); `--apply` deletes them. For rooms made before rooms waited for mail. |
| `clean-alias-mail [--apply]` | Lists mail forwarded by addy.io that was bridged as notes to self; `--apply` removes it from Matrix. |

## Setup

1. **Fastmail token.** Settings, Privacy & Security, Manage API tokens, New
   API token, with access to Email (read and write), Email submission and
   Contacts. The bridge checks all three at login.
2. **Config.** Generate the example config and edit the homeserver,
   appservice and database sections as for any mautrix bridge:

   ```sh
   matrix-fastmail-bridge -e            # writes config.yaml
   ```

   Then set, in `config.yaml`:

   - `matrix.delivery_receipts: true`, so a message's delivery receipt means
     the email was sent;
   - `backfill.enabled: true` and `backfill.queue.enabled: true`, for
     history;
   - the `network:` section for the bridge's own options, each documented
     in place (`pkg/connector/example-config.yaml`).

3. **Registration.**

   ```sh
   matrix-fastmail-bridge -g            # writes registration.yaml
   ```

   Add it to the homeserver's `app_service_config_files` and restart the
   homeserver. The bot is `@fastmailbot`, ghosts are
   `@fastmail_mailto=3a<address>`.
4. **Run** the bridge, DM the bot, send `login`, and paste the token.

### Docker

```sh
docker build -t matrix-fastmail-bridge .
docker run --rm -v "$PWD/data:/data" matrix-fastmail-bridge
```

The first run writes `/data/config.yaml` and stops; edit it, run again to
write `/data/registration.yaml`, then start it for real. The image runs as
UID/GID 1337 (`UID` and `GID` environment variables).

## Building

```sh
./build.sh        # needs Go 1.26 and a C compiler (SQLite)
go test -tags goolm ./...
```

## License

AGPL-3.0-or-later, like mautrix-go.
