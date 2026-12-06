# Identifiers contract

One person can reach you from several addresses, and you can answer from
several of yours. Each chat records which of their identifiers it holds and
which of yours it sends from, and publishes both in one state event and one
provisioning endpoint. The shape is the same for every bridge (design
ruling 17): this bridge ships it first; other bridges will add it beside
their own versions (macoun-matrix's `send_handle`, which it generalises).
The code is `pkg/connector/identifiers.go`.

Identifiers are URIs: `mailto:<lowercase address>` here, `tel:+<E.164>` on
networks with phone numbers.

## Which address a chat sends from

1. An address you picked for the chat, through the provisioning API or the
   `send-from` command.
2. Otherwise your address they last wrote to.
3. Otherwise your default Fastmail identity (the one that cannot be
   deleted).

A Matrix reply to a specific email answers it from the address that email
was sent to. Group rooms always use the rule above and cannot be changed
through the API, since every message goes to everyone in the thread.

## State event

Type `net.graysons.bridge.identifiers`, state key `""`, sent by the bridge
bot with a room's first bridged message (and when a VIP's room is created),
then whenever the content changes. A room without it has no record yet; use
`GET` instead.

```json
{
  "version": 1,
  "network": "fastmail",
  "theirs": [
    {"uri": "mailto:alice@example.com", "source": "card", "last_wrote_from": false},
    {"uri": "mailto:alice@work.example.org", "source": "card", "last_wrote_from": true}
  ],
  "send_from": "mailto:me@example.org",
  "reason": "addressed",
  "available": ["mailto:me@example.org", "mailto:alias@example.org"],
  "changeable": true
}
```

| Field | Meaning |
|---|---|
| `version` | `1` |
| `network` | the bridge's network id, `fastmail` |
| `theirs` | the identifiers of theirs the chat holds |
| `theirs[].source` | `card` (on their Fastmail contact card), `added` (added from a client, and written to the card) or `seen` (an address with no card, taken from mail) |
| `theirs[].last_wrote_from` | the address their last live email came from |
| `send_from` | the address the next email leaves from; always set |
| `reason` | `chosen`, `addressed` (the address they last wrote to) or `default` |
| `available` | your Fastmail identities, the valid values for `send_from`. A wildcard identity appears as `mailto:*@<domain>` and accepts any address at that domain, named in full |
| `changeable` | `false` for group rooms and note-to-self rooms (their sending address is chosen through `/v3/send_handle`, see `docs/design.md`) |

In a group room `theirs` lists each person's primary address with source
`seen`.

## Provisioning API

Same authentication as the rest of the bridge's provisioning API: the
provisioning shared secret as a bearer token with `?user_id=`, or the
user's own access token. The routes are relative to the provisioning
prefix (`/_matrix/provision` by default; a deployment may expose the same
router elsewhere). `{roomID}` is URL-encoded. Every successful call returns
the content above and, if it changed anything, sends the state event.

- `GET /v3/identifiers/{roomID}` reads the record.
- `PUT /v3/identifiers/{roomID}` with `{"send_from": "<uri>"}` picks one of
  `available`; `{"send_from": null}` returns the chat to automatic.
- `POST /v3/identifiers/{roomID}` with `{"uri": "<uri>"}` adds one of
  theirs. It is written to their Fastmail contact card; a person without a
  card gets one, holding all the room's addresses (ruling 1a).
- `DELETE /v3/identifiers/{roomID}` with `{"uri": "<uri>"}` removes one of
  theirs, from the room and from the card.

| Status | `errcode` | When |
|---|---|---|
| 400 | `M_BAD_JSON` | the body is not the shape above |
| 400 | `NET.GRAYSONS.BRIDGE.NOT_YOUR_ADDRESS` | `send_from` is not in `available` |
| 400 | `NET.GRAYSONS.BRIDGE.BAD_IDENTIFIER` | `uri` is not an identifier this network uses (here: not a `mailto:` address) |
| 400 | `NET.GRAYSONS.BRIDGE.OWN_ADDRESS` | `uri` is one of your own addresses |
| 404 | `NET.GRAYSONS.BRIDGE.NOT_IN_CHAT` | `DELETE` of an identifier the chat does not hold |
| 409 | `NET.GRAYSONS.BRIDGE.ALREADY_PRESENT` | `POST` of an identifier the chat already holds |
| 409 | `NET.GRAYSONS.BRIDGE.IN_ANOTHER_CHAT` | `POST` of an identifier that belongs to another chat |
| 409 | `NET.GRAYSONS.BRIDGE.LAST_IDENTIFIER` | `DELETE` of the chat's only identifier |
| 409 | `NET.GRAYSONS.BRIDGE.NOT_CHANGEABLE` | any change in a group room or a note-to-self room |
| 404 | `M_NOT_FOUND` | not a bridged room of this login |
| 503 | `NET.GRAYSONS.BRIDGE.NOT_CONNECTED` | the bridge has not loaded the account's identities yet |

## Command

In a chat room, `send-from` lists your addresses and marks the current one,
and `send-from <address>` picks one.
