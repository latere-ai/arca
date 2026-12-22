---
title: "Files: put, get, list, move, delete; versions, trash, stars"
status: complete
track: core
depends_on:
  - specs/.archive/001-architecture.md
  - specs/.archive/003-object-store.md
  - specs/.archive/004-metadata-store.md
affects: [internal/files/, internal/api/, internal/store/, internal/config/, cmd/arcad/, test/e2e/]
effort: large
created: 2026-09-18
updated: 2026-12-22
author: changkun
---

# Files

## Overview

The plane the other plane is built on. A file is a path in a space with
bytes behind it, and this spec is what happens to it: written, read,
listed, moved, deleted, versioned, trashed, restored, starred.

Two properties from [[001-architecture]] shape all of it. The bucket key
derives from an object id and never from the path (invariant 8), so a
move is one `UPDATE` and an overwrite leaves the previous bytes
addressable at their own key. Bytes stay off the hot path (invariant 4),
so a read of a large object is a redirect and a write of one is not this
spec's at all, it is [[007-uploads]]'s.

## Current state

Built and in the tree on 2026-09-18, phase 3 of [[019-migration-from-drive]].
`internal/files` holds the twelve handlers, the one write both this spec and
[[007-uploads]] commit through, and the path rules; `internal/store` gains
the write arms, the trash, the versions and the stars over the tables
[[004-metadata-store]] created; `internal/config` reads
`ARCA_INLINE_BYTES`, `ARCA_MAX_UPLOAD_BYTES` and `ARCA_TRASH_RETENTION`;
`internal/api` takes the rows of the specs that own their behavior; and
`arcad` mounts them. The commits are `d9622c5` (the queries), `3ba4536`
(the variables), `aebc79e` (the route seam and the JSON decoder), `8e106f0`
(the handlers), `0cb8d7e` (the wiring and the document), `2742b24` (the
store and e2e tiers) and `eee80ec` (the detail a refusal carries). The gate
passes at each of them, with `internal/files` at 91% and every other package
above 90%.

The merge to `main` bound the three seams this package declares.
`files.Ledger` is [[010-events-and-reaper]]'s usage counter and log: a
write's delta is charged inside the write's own transaction against the
limit the authorizer's answer carried, a delete gives the bytes back, and a
put, a move, a delete and a restore are rows of that spec's closed
vocabulary. `files.Workspaces` is `store.Workspaces.Live`, the lookup
[[009-workspaces]]' query set answers, so a path under `workspaces/<slug>/`
whose workspace is gone or behind a tombstone is a missing object to
everyone rather than always live. `files.References` was already the
statement over the schema. The read path is bound the other way round too:
`Service.ServeObject` is what `GET /v1/shares/links/{token}/files/{path...}`
of [[008-shares-and-links]] answers with. It puts no question of its own,
because the link route resolved the token, confined the path to the grant's
prefix and asked `link.read` with an anonymous subject, and it runs the same
half of a read an owner's own `GET` runs, so one object cannot be answered
two ways.

This spec writes no migration. `0001_files.up.sql` already creates
`subjects`, `files`, `file_versions` and `stars`, which is every table this
spec owns, and [[004-metadata-store]]'s ownership table says so.

Every criterion has a passing test; the Outcome below names each one and the
tier it runs at. Criterion 4 is proved at the store tier for the two answers
and for the loser's bytes. Criterion 15 is proved at the unit tier against a
recording seam, one case per handler, and the surface those handlers serve
is driven whole by the conformance rows of [[017-conformance-suite]], which
run green against this build on 2026-09-19: the files, bytes, versions,
trash, stars and conditional-write groups, nine cases. Criterion 8's share
half was the last one open. The grants table arrived with
[[008-shares-and-links]], `store.Shares.Move` is the fourth statement of the
move's transaction, and both tiers hold it.

What the implementation decided, where this spec was silent or where the
tree made another reading better:

- The usage admission is the charge itself, applied inside the write's own
  transaction, which is where [[010-events-and-reaper]] puts it and the only
  place it is atomic with the row. This spec orders it before the bucket
  write; a pre-read would compare a number a concurrent write could
  invalidate, and a put's body is bounded by `ARCA_INLINE_BYTES` either way.
  A refused charge rolls back and the handler deletes the key it just wrote,
  so nothing is left for the reaper.
- Every write holds its row with `SELECT ... FOR UPDATE` before it captures
  a version. The spec asks for the precondition repeated in SQL, and it
  still is, in the create-only and compare-and-swap arms; the lock is what
  stops two writers of one path from reading one version number, which the
  service Arca replaces left to the unique constraint and a rollback.
- A refusal is `forbidden` on the caller's own space and `not_found` on any
  other. One question cannot tell "may not see the space" from "may not do
  this here", and the space is the one thing the handler knows without
  asking twice. That is this spec's sentence about answering a refusal on a
  space the caller cannot see as a missing object, read as a rule.
- A `not_found` refusal carries the developer detail an absence carries and
  never the authorizer's reason. The status, the code and the user sentence
  were one answer from the first handler; the detail was not, and a field a
  caller can read is a field a caller can probe. `Service.Refused` writes
  the sentence the same handler writes when the path is not there. Commit
  `eee80ec` carries the change and the two cases that fail without it.
- A `list` question on the trash, on the star listing and on a purge that
  names no path carries the space and no `path`. [[006-identity]] says a
  `list` carries the prefix it lists, and these three list no one prefix:
  the trash and the stars cross the planes of a space, and an emptied trash
  is the whole of it. A purge that names `?path=` does carry it. The
  recording rows of [[017-conformance-suite]] confirm the reading or correct
  it.
- A read of a public object redirects at any size, which is the order of
  this spec's own table, and with `ARCA_PUBLIC_CDN_URL` unset it is the
  ordinary presigned redirect that [[003-object-store]] names as the
  fallback.
- A listing may name a plane root and a path may not: a listing of a whole
  plane is a question a caller asks, and an object at a plane root is not a
  path. `ValidatePrefix` is that one row removed from `ValidatePath`.
- A path holding a control character is `invalid_path`. The rules here name
  the segments; a NUL reaching a `TEXT` column is a fault rather than a
  verdict, so the refusal is in the rule.
- The trash listing is newest first, as this spec says, so its cursor is the
  pair the order is by, base64 of the deletion time and the path. A cursor
  this server did not write is `invalid_field`. Each entry carries
  `purges_at`, which is its deletion time plus `ARCA_TRASH_RETENTION`, so a
  caller reads how long it has.
- Emptying a trash answers `200` with the number of entries purged, which is
  what the service Arca replaces answered and the one fact a caller wants.
  It takes entries past the window too: those are the reaper's either way,
  and a caller asking for an empty trash is not asking for the subset
  retention still offers.
- `GET /v1/files/materialize` pages through the subtree internally rather
  than handing a caller a cursor, because a manifest is a snapshot a client
  mounts and half of one is not useful. A very large space narrows with
  `?prefix=`.
- A database or a bucket that answers nothing is `503`
  `storage_unavailable` and never `500`, so a caller retries. The one `500`
  a handler writes is the row whose bytes the bucket does not hold, which is
  criterion 14.
- The ledger and the log of [[010-events-and-reaper]] are one interface of
  `internal/files` with a no-op default, `Charge`, `Release` and `Append`,
  and the workspace liveness of [[009-workspaces]] is another. The node
  binds them when those specs land; until then nothing is counted, nothing
  is recorded, and every workspace is live, which is the honest answer from
  a build that holds no workspace.

## Design

### The target: owner, plane, path

A request names a space and a path inside it. The owner is the subject
`<issuer>|<sub>` or the alias `me`, in the URL form
[[013-api]] fixes; the path is plane rooted and validated before
anything else runs:

- the first segment is the plane of [[001-architecture]], `files`, and
  something follows it;
- no empty segment, no `..`, no leading or trailing `/`.

A path that fails is `400`: `unknown_plane` for a first segment that is
not `files`, `invalid_path` for the rest.

**Amended 2026-10-12 ([[028-one-tree]]).** A space is one tree, so no
handler reads a row before it reads a path and no rule here depends on a
prefix. The second plane, its liveness lookup and the rules it hard-coded
are gone: a delete is soft and an overwrite keeps a version unless the
request or the answer's limits say otherwise, and every path moves. A
folder is a prefix, deleted with `?recursive=1` and copied with
`copy_to` and `recursive`; [[028-one-tree]] holds the rules of both and
of the three answer limits, `limits.versions`, `limits.trash` and
`limits.omit`. A folder is moved with `move_to` and `recursive`
([[030-moving-a-folder]], amended 2026-10-18).

Every handler below authorizes per [[006-identity]] before it acts and
names the action it asks with. A refusal on a space the caller cannot
see is answered as a missing object (invariant 6).

### Put

`PUT` writes one object at a path, at or below `ARCA_INLINE_BYTES`.
Above that the server refuses with `413` and names the session API of
[[007-uploads]]: streaming a gigabyte through a replica is the thing
invariant 4 exists to prevent.

```mermaid
sequenceDiagram
  participant C as client
  participant A as arcad
  participant B as bucket
  participant P as Postgres
  C->>A: PUT /v1/files/{owner}/{path}, If-Match
  A->>A: validate, authorize file.write, preconditions, usage
  A->>B: put <new object id>, sha256 as it streams
  A->>P: begin, capture version, write row WHERE checksum = If-Match
  A->>P: commit
  A-->>C: 201 or 200, ETag
```

In order, and the order is the contract:

1. Load the current row, live or trashed. Its absence is not an error.
2. Authorize `file.write` on the target.
3. Preconditions, below.
4. `Content-Length` is required (`411` without it: the store needs the
   length up front and Arca buffers no body to find it). Over
   `ARCA_MAX_UPLOAD_BYTES` is `413`, over `ARCA_INLINE_BYTES` is `413`
   naming [[007-uploads]].
5. Usage admission against the declared length
   ([[010-events-and-reaper]]), which for an overwrite is the delta plus
   the version the overwrite will keep, compared against the limit the
   authorizer's answer carried if it carried one.
6. Mint an object id, stream the body to the bucket, and take the
   sha256 in the same pass ([[003-object-store]]).
7. One transaction: capture the previous row as a version, then apply
   the write with the precondition repeated in SQL, so two writers that
   both passed step 3 cannot both commit. A path with no row has none to
   hold, so its first row is inserted and never overwritten in the same
   statement: of two first writes the second waits, finds the row, and
   goes on as an overwrite, or is refused by its precondition
   (`TestStoreTwoFirstWritesOfOnePathKeepBothContents`).
8. Commit, then emit the `put` event.

A failure between the bucket write and the commit leaves an object no
row points at, reaped by [[010-events-and-reaper]] and deletable
at once by the handler because the key is fresh and nothing else can
reference it. The predecessor had to reason about when deleting its own
upload would destroy the live file; keys derived from ids remove the
question.

**Amended 2026-12-22:** the handler deletes the object only when it
refused the write itself, which is every refusal below `500`. A database
that failed may have committed before its answer was lost, so the object is
left for the reaper, which reads the rows. A copy keeps the same rule for
every object it wrote. `TestAWriteWhoseCommitAnswerWasLostKeepsItsBytes`
holds it.

The response carries the checksum as the `ETag` and, for a public
object, the URL a reader can use:

```json
{ "path": "files/notes/plan.md", "size": 20481,
  "checksum": "a3f1…", "checksum_kind": "sha256" }
```

### Conditional writes

| Header | Meaning | Failure |
|---|---|---|
| `If-Match: "<checksum>"` | write only while the stored checksum is this | `412` |
| `If-None-Match: *` | write only if no live row holds the path | `412` |
| neither | last writer wins | none |

Every object under `files/` takes these headers, and none requires them.
The caller that needs them most is the agent that reads a file, thinks,
and writes it back, whose lost update is silent and expensive; an agent
that keeps such state conventionally puts it under a `files/memory/`
prefix of its own choosing, which is a name and not a rule. The server
reads the prefix for nothing.

`If-None-Match: *` still revives a trashed path: the conflict arm is
scoped to rows with `deleted_at` set, so exactly one of two racing
creators commits and the other reads `412`.

### Get and head

`GET` authorizes `file.read`, then answers by size:

| Condition | Answer |
|---|---|
| `If-None-Match` matches the stored checksum | `304`, no body |
| the object is public | `302` to `ARCA_PUBLIC_CDN_URL` over the key, or to a presigned URL when that variable is unset or the read is a download |
| `size <= ARCA_INLINE_BYTES` | `200`, the body streamed from the bucket, with `ETag`, `Content-Type`, `Content-Length` and `X-Content-Type-Options: nosniff` |
| `size > ARCA_INLINE_BYTES` | `302` to a presigned URL, five minute expiry |

`?inline=1` asks for the bytes and is honored only at or below the
inline size: above it the redirect stands, because invariant 4 is not a
default a caller may waive. `?inline=0` asks for the redirect at any
size, for a client that would rather not hold a connection open.
`?download=1` makes the read an attachment under the file's last
segment, so a browser saves it under its own name instead of the key:
the streamed answer carries the disposition and the presigned URL asks
the bucket for the same one. A read through a link is always one
([[031-download-only-link-reads]], amended 2026-10-18). [[013-api]] owns
the three parameters.

A row without bytes is `500` and a reaper finding, never `404`
(invariant 2).

`HEAD` runs the same gate and answers `Content-Type`,
`Content-Length`, `ETag`, `Last-Modified` and
`X-Content-Type-Options: nosniff` with no body, including for a public
object, where `GET` would redirect.

### List

`GET .../{prefix}?list=1&limit&cursor` asks `file.list` and returns the
live rows under the prefix, keyset paginated on `path`, plus the common
prefixes below it synthesised as directory entries so a browser can
render a tree Arca does not store.

```json
{ "entries": [ { "path": "files/notes/plan.md", "size": 20481,
                 "checksum": "a3f1…", "content_type": "text/markdown",
                 "is_public": false, "modified": "2026-09-18T09:12:44Z" } ],
  "prefixes": ["files/notes/archive/"],
  "next_cursor": "files/notes/plan.md" }
```

Trashed rows are absent. A cursor is a path, so a listing is stable
under concurrent inserts and a caller can resume it tomorrow.

**Amended 2026-10-18 ([[029-finding-files]]).** `?q=` narrows the same
listing to the files whose name contains a text, and `?recent=1` answers
the newest files under the prefix in one page. Both ask this `file.list`,
answer `prefixes` empty and carry no `space`.

A listing of the plane root, `GET /v1/files/{owner}/files?list=1`,
carries `space` beside `entries`:

```json
{ "entries": [ … ], "prefixes": [ … ],
  "space": {"bytes": 20481, "files": 3} }
```

`bytes` is the usage ledger of [[010-events-and-reaper]] and `files` the
live paths of the space, trash excluded, which is the pair
[[012-administration]]'s overview already reports per space. It is here
because an owner asking what its own space holds should not need an
administrator's action: the question is the `file.list` the listing
already asks, the answer is about the space that question named, there
is no new route and no new action. A listing deeper in the tree carries
no `space`, because the ledger counts a space and not a subtree; a plane
root is the one prefix that names a space rather than a subtree of one.
The pair is the whole space's under an answer whose `limits.omit` leaves
part of the page out ([[028-one-tree]]). A counter that
cannot be read is `storage_unavailable` and never a page reporting
nothing, which a caller would read as an empty space.

### Move

`POST` with `{"move_to": "<path>"}` changes a path and touches no
bytes. It asks `file.write` once, with the destination as the resource's
`path` and the source as its `from` ([[006-identity]]), so the
authorizer sees both ends of the move in one question: a move out of a
subtree the caller may write into one it may not is a copy with extra
steps.

Constraints: the same space and a destination that no live row holds
(`409`). Version rows, stars, and a share whose prefix is exactly this
path follow the file in the same transaction; a share on a parent prefix
covers a subtree and stays where it is. The `grant` the question carries
is the lower of the caller's rungs on the two paths ([[006-identity]]).

A test asserts this operation makes zero calls against `blob.Counting`
([[003-object-store]]), which is criterion 7 of [[001-architecture]].

**Amended 2026-10-18 ([[030-moving-a-folder]]).** With
`"recursive": true` the source is a folder, and every live object under
it moves to the same path below `move_to` in one transaction, each as a
move of one object moves it, with the grants and links under the folder
following the folder. [[030-moving-a-folder]] holds the rules.

### Delete, trash, restore

`DELETE` asks `file.delete`. It is soft: it sets `deleted_at`, the row
leaves every listing, read, share, and link, and the bytes stay.
`?permanent=1`, or an answer carrying `limits.trash: false`
([[028-one-tree]]), makes it hard.

A hard delete is row first and bytes second (invariant 1), taking the
path's version rows with it; the bytes of any version no longer
referenced go after the commit.

| Route | Does | Asks |
|---|---|---|
| `GET /v1/trash?owner=&limit&cursor` | the trashed paths of a space, newest first | `file.list` |
| `POST /v1/trash/restore` `{owner, path}` | clears `deleted_at`; `409` when a live row reoccupied the path | `file.restore` |
| `DELETE /v1/trash?owner=&path=` | purges one entry now | `file.delete` |
| `DELETE /v1/trash?owner=` | empties the space's trash | `file.delete` |

A trashed object is restorable for `ARCA_TRASH_RETENTION`, default 720
hours, after which [[010-events-and-reaper]] purges row and
bytes. Trashed bytes count towards the space's usage for the whole
window: a space that wants the bytes back empties its trash, and a
reader of the storage figure is not surprised later.

### Versions

An overwrite of a path under `files/` keeps what was there.
The previous row's metadata moves into `file_versions` inside the same
transaction as the write, and the bytes are not copied: the version row
keeps the object id the file had, and the new write is already at a new
id. Capture is `O(1)` whatever the file weighs.

| Route | Does |
|---|---|
| `GET .../{path}?versions=1` | the history, oldest first, keyset on `version_no` |
| `GET .../{path}?version=N` | one version, by the same size rule as a current read |
| `POST .../{path}` `{"restore_version": N}` | the current content becomes a new version and version `N` becomes current |
| `DELETE .../{path}?version=N` | prunes one version |

Versions ride the file routes because the path pattern swallows any
suffix a dedicated route would need, and a file legitimately named
`restore` must stay reachable.

Restore is itself non-destructive and swaps identities in one
transaction: the current row is captured, the restored version's
metadata becomes the row, and the restored version leaves the list,
because its object now backs the live file and a later retention pass
would otherwise delete bytes that are in use.

**Amended 2026-12-22:** the delete of one version holds the file's row
first, as every write of the path does, so it waits for a restore of that
version and then finds none, and a restore whose version left the list is
`404 not_found` and changes nothing.
`TestStoreAPruneWaitsForTheRestoreOfItsVersion` and
`TestARestoreOfAVersionThatIsGoneChangesNothing` hold it.

**Amended 2026-12-22:** a version deleted after a read found its row and
before the read has its bytes is `404 not_found`: the read looks at the row
again, and only a row that is still there without its bytes is a fault.
`TestAVersionThatGoesWhileItIsReadIsMissing` holds it.

Retention is the newest 10 versions per path and nothing older than 30
days, whichever trims first, applied by
[[010-events-and-reaper]]. Both are constants, not configuration:
they bound a cost the operator did not ask for, and an installation that
wants a different bound is asking for a feature, not a variable.
**Amended 2026-12-22:** the rule is built as pass 12 of
[[010-events-and-reaper]] and is off by default. `ARCA_PRUNE_VERSIONS` turns
it on. Until then a version is kept until it or its file is deleted for good,
and each run counts what the rule would delete. The newest are the highest
`version_no`, and the 30 days count from `superseded_at`. The rule covers a
path in the trash too, and a path whose versions have all gone numbers its
next one from 1.
Versions count towards the space's usage ([[010-events-and-reaper]]).
A write whose answer carries `limits.versions: false` keeps no version of
what it replaces ([[028-one-tree]]).

### Stars

A star is a bookmark belonging to a subject, not a property of a file,
so it lives in its own table and never appears in another reader's view.
`PUT /v1/stars` and `DELETE /v1/stars` are idempotent and ask
`file.write` on the target, which is where [[006-identity]] puts
starring in the vocabulary. That is stricter than the predecessor, where
a reader could star a file shared with them, and it is a decision to
review rather than a detail. `GET /v1/stars` joins the caller's stars
with live rows and asks `file.list`, so a star whose target was deleted
or trashed drops out of the listing and is pruned later. The listing
crosses spaces, and the answer's `filter` names which: a star on a space
outside it is not listed, and the narrowing is in the query, so a page is
never short for it.

### Provenance zones do not arrive

The predecessor gated writes by the caller's `principal_type` claim:
humans wrote `files/`, machines wrote `agents/` and a memory namespace,
and an `agent_visibility` table curated what machines could read. It does
not come across, for two reasons that are both structural.

Arca reads no claim for meaning (invariant 5). A rule keyed on
`principal_type` is exactly a claim read for meaning, and building it in
would fork the family's identity model in the one repository that is
meant to prove it. And [[001-architecture]]'s planes are two: there is
no second namespace to be the machine half of the pair.

What replaces it is the authorizer. Arca hands it the subject, the
plane, and the path with every question ([[006-identity]]), so an
operator who wants no machine subject writing under `files/` writes that
rule once, in the place where every other access rule of the
installation lives, and it applies to reads and writes alike. Arca's
built-in owner policy has no zones, which is the honest default for a
core that decides nothing.

This is a decision worth a maintainer's eye: it removes a shipped,
founder-requested guarantee from the server and makes it the operator's
to restate.

### Events and usage

Every mutation emits one event after its commit: `put`, `delete`,
`move`, `restore`. Every mutation that moves bytes applies its delta to
the space's usage in its own transaction, and a write is refused when
the authorizer's answer carried a limit the charge would cross. Both
belong to [[010-events-and-reaper]]; this spec only names where they
hang.

### What arrives from Drive

From `internal/handler/files.go`, `versions.go`, `trash.go`, and the
archived specs `002-file-plane`, `013-trash-stars`,
`014-provenance-zones`, and `018-file-versions`.

| Arrives | Changes |
|---|---|
| put, get, head, list, move, delete, and their ordering | the owner is the subject `<issuer>\|<sub>`, not `(owner_type, owner_id)`, and `me` is the only alias. There is no `org` alias, because there is no org claim to resolve it from |
| the authorization calls in each handler | replaced by one question per handler, `authorized per [[006-identity]]`, with the action named. No handler reads `org_id`, `roles`, or `principal_type` |
| the CAS contract | unchanged as an option on every object; the mandatory precondition on a memory namespace goes with the namespace, so no handler inspects a plane to decide whether a write needs one |
| trash, restore, purge, stars | unchanged in shape; retention becomes `ARCA_TRASH_RETENTION` |
| versions, including the restore identity swap and the retention rule | unchanged; capture is simpler because every write already lands on a new id, so the `@<random>` key suffix disappears |
| presign by default, `?dl=direct` to stream | inverted: stream at or below `ARCA_INLINE_BYTES`, redirect above, with `?inline=` naming the two modes |
| the public carve-out paths `files/avatar` and `files/public/**` | gone. Publicity is a column set by [[008-shares-and-links]] |
| provenance zones and agent visibility | gone, with the reasoning above |
| the `agents/` namespace and the separate memory plane | gone; two planes, per [[001-architecture]]. Conditional writes are the feature that namespace existed for, and every object has them |
| `MAX_UPLOAD_SIZE`, the 2 MB avatar limit | `ARCA_MAX_UPLOAD_BYTES`, one limit for every path |

## Not in this spec

Writes above `ARCA_INLINE_BYTES` ([[007-uploads]]), who may act
([[006-identity]]), sharing and publicity
([[008-shares-and-links]]), workspace trees ([[009-workspaces]]), the
purge and retention passes ([[010-events-and-reaper]]), and the
wire details of every route here ([[013-api]]).

## Acceptance criteria

| # | Criterion | Proved by |
|---|---|---|
| 1 | A put round-trips: `PUT`, `GET`, `HEAD`, `DELETE`, with the checksum returned matching the bytes stored | the e2e tier against MinIO and Postgres |
| 2 | A put above `ARCA_INLINE_BYTES` is `413` and names the session API | `internal/files` handler test |
| 3 | A put without `Content-Length` is `411`, and one over `ARCA_MAX_UPLOAD_BYTES` is `413` | `internal/files` handler tests |
| 4 | Two concurrent `If-Match` writes of the same checksum leave one `200` and one `412`, and the bytes of the loser are gone | the store tier, two goroutines |
| 5 | A write with neither precondition succeeds on any path, and no handler branches on a prefix inside `files/` | `internal/files` handler test |
| 6 | `If-None-Match: *` revives a trashed path and conflicts with a live one | handler tests, both arms |
| 7 | A read at or below the inline size streams, one above it redirects, and `?inline=1` does not override the redirect | handler tests at both sides of the boundary |
| 8 | A move makes zero bucket calls and carries versions, stars, and an exact-path share with it | `blob.Counting` plus a store tier assertion on each table |
| 9 | A move onto an occupied path is `409` and changes nothing | handler test |
| 10 | A delete is soft and the path vanishes from listing, read, and share; `?permanent=1` is hard. Amended 2026-10-12: the second plane's hard delete is gone with the plane | handler tests |
| 11 | Restore after a trash returns the bytes, and restore onto a reoccupied path is `409` | the e2e tier |
| 12 | Two overwrites leave two versions, a restore round-trips the bytes, and the restored version leaves the list | the e2e tier |
| 13 | A listing pages stably under concurrent inserts and synthesises directory prefixes | the store tier |
| 14 | A row whose bytes are missing answers `500`, not `404` | handler test with `blob.Memory` emptied behind the row |
| 15 | Every handler asks exactly one authorization question, with the action this spec names | the conformance rows of [[017-conformance-suite]] |
| 16 | A listing of the plane root carries `space` with the ledger's bytes and the live paths, a listing below one carries none, and a counter that cannot be read is `storage_unavailable` | handler test; `test/conformance` `case005RootUsage` |


## Outcome

**Amended 2026-10-12 by [[028-one-tree]].** `files.Workspaces`, the
liveness lookup and every rule keyed on the second plane are gone; the
folder delete is `folder.go`'s `removeFolder`, the copy its
`copyObject` and `copyFolder`, and `LimitsOf` reads an answer's limits
whole. Criterion 10's test is now `TestADeleteIsSoftAndKeepsTheBytes`.
The text below this paragraph is the record of 2026-09-19.

Complete on 2026-09-19. The object plane is `internal/files`: twelve
handlers, the one write this spec and [[007-uploads]] both commit through,
the path rules, and the four seams the node binds. `internal/store` carries
the query sets over the tables [[004-metadata-store]] created,
`internal/config` the three variables, `internal/api` the route rows, and
`arcad` the mounting.

The last criterion to close was 8's share half. A move now writes four
statements in one transaction, the row, the history, the bookmarks and the
grants, and `store.Shares.Move` carries a grant whose prefix is exactly the
path the object left. A grant on an ancestor stays where it is: the object
left that subtree or stayed inside it, and either way the ancestor still
means what it meant. Leaving the exact grant behind would not merely lose
it. The old path becomes free, and the next object written there would be
covered by a grant its owner gave for something else, handing the grantee an
object nobody shared with them.

Where each criterion is proved:

| # | Proved by |
|---|---|
| 1 | `TestStoreAPutRoundTripsAgainstBothStores` at the store tier, and `TestE2EAPutRoundTripsAndAReadAboveTheBoundaryRedirects` through the binary |
| 2 | `TestAPutIsRefusedWithoutALengthAndAboveTheTwoSizes`, the arm that reads the refusal for the session API of [[007-uploads]] |
| 3 | the same test, the `411` arm and the `ARCA_MAX_UPLOAD_BYTES` arm |
| 4 | `TestStoreTwoConditionalWritersOfOnePathLeaveOneWinner`, two goroutines on one checksum against Postgres, holding one `200`, one `412`, and the loser's bytes gone |
| 5 | `TestAWriteWithNeitherPreconditionSucceedsOnAnyPathUnderFiles`, which writes `files/memory/`, `files/agents/` and `files/public/` beside an ordinary path: the prefixes the predecessor read for meaning are ordinary paths here |
| 6 | `TestIfMatchIsACompareAndSwapAndIfNoneMatchIsCreateOnly` and `TestACreateOnlyWriteRevivesATrashedPath` |
| 7 | `TestAReadAtOrBelowTheInlineSizeStreamsAndOneAboveItRedirects`, both sides of the boundary and the `?inline=1` arm that does not override the redirect |
| 8 | `TestAMoveTouchesNoBytesAndCarriesTheHistoryAndTheBookmarks` at the unit tier over `blob.Counting` and a recording grant seam, and `TestStoreAMoveMakesNoBucketCallAndCarriesWhatKeysOnThePath` at the store tier, which reads the history, the bookmarks, the grant on the exact path at the destination, and the grant on the parent prefix unchanged |
| 9 | `TestAMoveOntoAnOccupiedPathIsAConflictAndChangesNothing` |
| 10 | `TestADeleteUnderFilesIsSoftAndOneUnderWorkspacesIsHard`, with `TestAPermanentDeleteTakesTheHistoryAndTheBytesWithIt` for `?permanent=1` |
| 11 | `TestTheTrashListsWhatIsRestorableAndRestoreReturnsTheBytes` and `TestARestoreOntoAReoccupiedPathIsAConflictAndOnePastTheWindowIsGone`; `TestE2EATrashedObjectIsRestorableAndAVersionRoundTrips` through the binary, and `TestStoreTheVersionsAndTheTrashRoundTripAgainstBothStores` against both stores |
| 12 | `TestTwoOverwritesLeaveTwoVersionsAndARestoreSwapsTheIdentities`, with the store tier and the e2e case of row 11 |
| 13 | `TestStoreAListingPagesStablyUnderConcurrentInserts`, a keyset walk with a row inserted per page |
| 14 | `TestARowWhoseBytesAreMissingIsAFaultAndNeverAMissingObject` |
| 15 | `TestEveryHandlerAsksExactlyOneActionBeforeItActs` at the unit tier, one case per handler against a recording seam, and the nine conformance cases of [[017-conformance-suite]] on the wire |
| 16 | `TestARootListingCarriesWhatTheSpaceHolds` over both plane roots and a prefix below one, `TestARootListingWhoseLedgerCannotAnswerIsAnOutage`, and `test/conformance`'s `case005RootUsage` |

Two provers are not the artifact the criteria table named, and each
substitution is deliberate. Criterion 8's table assertion is at the store
tier for the grants and at the unit tier for all four, because a recording
seam sees the statement and Postgres sees the row, and neither alone answers
the criterion. Criterion 15 named the conformance rows alone; the suite is
black box and cannot see what was asked, so the one-question claim is held
at the unit tier and the conformance cases drive the same routes on the
wire.

`internal/files` is at 91% of statements at the unit tier. The store tier
runs green with `make test-store` and the e2e tier with `make test-e2e`.
