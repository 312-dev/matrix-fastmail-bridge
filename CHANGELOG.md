# Unreleased

* First version: incoming mail, VIP rooms, backfill, sending with a
  cooldown, read state, flags as pins and deletes both ways, and the
  identifiers contract (docs/identifiers.md).
* Past group threads with a bridged person get their group rooms at login
  and on contact changes (`max_new_group_rooms`).
* VIP cards that hold only your own addresses get no room.
* Group discovery spends `max_new_group_rooms` once per change in the people
  with rooms, not once per start, contact sync and reconnect.
* An email is bridged into one room only; backfill no longer copies it into
  a second room after routing changes.
* Ghost profiles are set one at a time by the bridge, so rooms created
  together no longer send concurrent display name updates.
