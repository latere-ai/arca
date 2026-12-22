---
title: "Shares and links: grants and the permission ladder, public links, what a caller sees shared with them"
status: complete
track: core
depends_on:
  - specs/.archive/004-metadata-store.md
  - specs/.archive/005-files.md
  - specs/006-identity.md
affects: [space/, authorizer/, internal/shares/, internal/api/, internal/store/, docs/]
effort: large
created: 2026-09-18
updated: 2026-12-22
author: changkun
---

# Shares and links

## Overview

A space belongs to one subject, and most of what a space holds is meant
for exactly one reader. The rest is not. A person hands a directory to a
colleague, a service is given write access to one prefix so it can drop
artifacts there, an organization is given read access to a release tree,
and a browser with no token at all is handed one file by URL. This spec
is the record Arca keeps of all four: the grant.

A grant says that one grantee holds one permission on one subtree of one
space. Grants are data, not decisions. Arca stores them, lists them,
revokes them, and offers them to the decision [[006-identity]] makes; it
never reads a claim to work out who a grantee is. An organization is a
subject the authorizer names, exactly like a person or a service, so Arca
holds no group table, no membership cache, and no org claim.

Public links are the same record with no grantee subject and a token
instead. The token is the capability: whoever holds it reads the subtree
it names, carrying no token of their own. That is the one place in `/v1`
where the verification half of invariant 5 of [[001-architecture]] does
not apply, and this spec states the exception in full so
[[015-security-and-threat-model]] can reason about it. The asking half
still holds: a redeemed token still asks `link.read`.

## Current state

Built and in the tree on 2026-09-18, phase 4 of [[019-migration-from-drive]].
Migration `0003_shares.up.sql` creates the table, the number
[[004-metadata-store]]'s ownership table gives this spec;
`internal/store/shares.go` and `links.go` hold the query set;
`internal/shares` holds the eleven handlers, the two lookups
[[006-identity]] reads a decision through, the token, and the eight rows of
[[013-api]] the node registers through `api.Options.Routes`; `internal/api`
keeps the three that redeem a token, which no contributed row may be, and
takes the service that answers them through a `Links` seam; `cmd/arcad`
binds one query set to both readers. The commits are `850e0b6` (the migration and the queries),
`91ad501` (the grants), `16a35a7` (the links), `2976467` (the wiring and
the e2e tier), `a2dabc0` (the refusal that names no token), `32fdacc` (the
rows declared where they are answered) and `0390a84` (those rows held to
spec 013's table), each followed by the note it put in this section. The
gate passes with all fifteen gates on at every one of them.

The merge with [[012-administration]] bound two seams onto this table.
`shares.LinkCounts` answers that spec's link counter, and it reads the same
predicate every other token query carries, so the number the overview reports
and the rows `GET /v1/shares/links` lists are one reading of what a live link
is. `shares.Expiry` is pass 7 of [[010-events-and-reaper]]: it removes the
grants whose expiry passed a whole `ARCA_TRASH_RETENTION` ago and appends no
event, because such a row has granted nothing since the moment it expired.
Both are values of this package rather than methods of the service, which
refuses to build without an authorizer; the pass puts no question, and the
node binds it in `arcad reap` as well as in `serve`.

What arrived from the service Arca replaces is
`drive/internal/handler/shares.go` (create, list, what is shared with the
caller, revoke), `drive/internal/handler/links.go` (the three token routes),
the ladder of `drive/internal/handler/authz.go`, which is now the owner
policy's, and migrations `000002`, `000010`, `000013` and `000017`, which
become the one table above. The share-request routes, the approval statuses,
the resolution columns, and the grantee kinds read from a claim do not
arrive; three CHECK constraints hold the narrowing in the schema.

Two defects of the code this port carries over are fixed here, each with a
test that fails without the fix:

- `drive/internal/handler/shares.go:358`, the listing of a space's shares,
  answers the `token` column to every caller that may list. A token is the
  capability, so a listing that carries one hands the capability to
  everyone who may read the listing; only the grantee's own listing stripped
  it (`shares.go:397`). Here the token is answered once, by the create, and
  no other shape carries it (`TestMintingALinkAnswersTheTokenOnce`).
- `drive/internal/handler/authz.go:166`, the grant step, admits a `public`
  grant for any authenticated caller asking to read. A token grant is the
  link step's, and answering it in the grant step gives every signed-in
  caller whatever the public holds without a token. Here only a `subject`
  grant answers that step (`TestWhatTheGrantStepDoesNotAdmit`).

Criteria 1, 3, 4, 5, 5b, 6, 7, 8, 9, 10 and 11 have passing tests;
criterion 2 is proved per route in `internal/shares` and closes with
[[017-conformance-suite]]'s row per action. Criterion 10 closed when this
spec merged with [[010-events-and-reaper]]: `cmd/arcad` binds `Ledger` to
that spec's log through `shareLedger`, so a grant made and a grant revoked
are rows of the closed vocabulary written inside the mutation's own
transaction, and `GET /v1/events` is the tail that reads them back. The
merge with [[005-files]] bound the other seam: `Reader` is that package's
`ServeObject`, so `GET /v1/shares/links/{token}/files/{path...}` serves the
bytes at or below `ARCA_INLINE_BYTES`, a presigned redirect above it and
`ARCA_PUBLIC_CDN_URL` for an object a public grant marked, rather than
`not_implemented`. The token still decides who may read and the prefix still
confines what may be read; what a read looks like once allowed is that
spec's. The spec stays at `testing` until criterion 2 closes.

Of the two seams declared here, one is bound and one is not. `Ledger` is
bound, above. `ObjectReader` is the read path of [[005-files]], which the
third link route serves an object through, and [[005-files]] has not
landed: no build binds it, so `GET /v1/shares/links/{token}/files/{path...}`
resolves its token, asks `link.read`, confines what may be read, and then
answers `not_implemented`. The other two link routes serve. The node binds
it with that spec.

What the implementation decided, where this spec was silent:

- The route is `GET /v1/shares/with-me`, which is [[013-api]]'s grammar and
  the rename [[019-migration-from-drive]] names. The table above said
  `/v1/shared-with-me`, the predecessor's path, and is corrected.
- `POST /v1/shares` grants to a subject and takes no kind; a token grant is
  minted at `POST /v1/shares/links`, which takes `kind`, `link` or `public`.
  A `permission` on that route is `read` or absent, and anything else is
  `link_read_only`, which is where criterion 4 is answered.
- The two kinds are read and revoked at their own routes, because they ask
  two different actions. A link reached through `/v1/shares/{id}`, and a
  subject grant reached through `/v1/shares/links/{id}`, are each the answer
  a grant that is not there gets.
- A deny of `link.read` is answered `not_found` rather than `forbidden`, so
  an installation that turned public reading off is indistinguishable from a
  token that never existed. The three redemption routes carry the token in
  their path, so their refusal is one fixed sentence that names neither the
  URL nor the endpoint's reason: the developer detail is the field an error
  log and a trace record, and [[015-security-and-threat-model]] keeps the capability out of
  recorded text. Every other route still reads the reason a deny carried.
- `GET /v1/shares/with-me` asks `share.list` with both `owner` and `grantee`
  set to the caller, where the table below names only the grantee. The
  built-in owner policy decides a list on the space it names, and a question
  with no owner is a question about nobody's space; the two are the same
  subject on this route, so the filter a foreign authorizer reads is
  unchanged.
- The file route asks `link.read` on the path the request named rather than
  on the grant's prefix, after checking that the prefix covers it. The seam
  [[006-identity]] declares takes a path and checks coverage, so an
  authorizer that narrows a link to part of its subtree can answer, which it
  could not if every read asked about the prefix.
- An `expires_at` already past is `invalid_field`. A grant that grants
  nothing from the instant it is written is a caller's mistake, not a state
  worth storing.
- The event detail carries the grant's id beside the three fields the table
  below names, so a consumer can pair a create with its revoke.
- A public grant's two writes are ordered so that a failure grants less than
  the caller asked for and never more: the row is marked inside the
  transaction and the bucket is stamped after it commits, and a revoke
  clears the bucket first. A bucket that will not answer is
  `storage_unavailable`. **Amended 2026-11-05:** a create whose stamp fails
  takes back what its transaction wrote, in a second one: the grant is
  revoked, the revoke is recorded beside the create under the same id, and
  the row's mark is cleared unless another live public grant names the
  object. Before, both stayed: the caller was given no token, so the grant
  was one nobody held, and the mark sent every read of the object to a
  redirect over an object the bucket did not serve. A revoke whose clear
  fails puts the mark back, so the row says public for as long as the
  bucket's ACL does, and the grant stays live for the retry. A database
  that will not take either back is logged, and what it leaves grants less
  than was asked. `TestARefusedStampLeavesNoLinkBehind` and
  `TestARefusedClearLeavesTheLinkAndItsMark` hold it.
- **Amended 2026-11-05:** an object is public for as long as a live public
  grant names it. Only the first public grant on an object marks the row and
  stamps the bucket, and only the revoke of the last clears them: a grant
  made or revoked while another live one names the object writes only its own
  grant and makes no bucket call. Before, every revoke cleared the object, so
  revoking one of two links made the object private while the other still
  stood. Each of these writes first holds the object's row
  (`SELECT ... FOR UPDATE`, `Shares.Hold`) and then reads the other grants,
  so two revokes of the last two links wait for each other and the second
  reads the first's revoke; without the hold both read the other as live and
  the object stays public with no grant. The undo of a refused stamp clears
  the row it marked, because a create marks only a row that was not marked.
  A link made in between, on that row, is left live over a row that is not
  marked, which grants less than was asked until the next public link
  stamps it. `TestRevokingOneOfTwoPublicLinksKeepsTheMark`,
  `TestOnlyTheFirstAndTheLastPublicLinkCallTheBucket`,
  `TestARevokeThatCannotReadTheOtherLinksChangesNothing` and
  `TestStoreLinksAHoldWaitsAndThenReadsTheRevokeBeforeIt` hold it.
- **Amended 2026-11-06:** an object whose last public grant has expired
  stops being public on the next run of pass 7 ([[010-events-and-reaper]]).
  The grant stopped granting at its expiry, but the row's mark and the
  bucket's ACL it put on stayed, and the purge removed the grant a retention
  window later without touching either, so on a bucket with object ACLs the
  object stayed readable without a token. `Expiry.Sweep` now reads the
  lapsed objects (`Shares.Lapsed`: a live row still marked, named by an
  active public grant that has expired and by no live one) and clears each,
  the bucket first: the ACL comes off while the row is still marked, then the
  row is held, the other grants are read again, and the mark is cleared. The
  order is the reverse of `withdraw`'s because the retry is different: a
  revoke's retry is the caller's same request against a grant still live,
  and this pass's retry is the next read of `Lapsed`, which finds only a row
  still marked. A row unmarked before a bucket that then refused, with a
  database that would not put the mark back, would be an object readable
  without a token that nothing looks at again. A refused bucket call
  therefore changes nothing and the next run tries again, and the purge
  keeps an expired public grant whose object is still lapsed however old it
  is, so the only row that names the object is never removed before its
  clear lands. A public link made between the read and the hold found the
  row marked and stamped nothing, so the pass leaves the mark and puts the
  ACL back; a bucket that will not put it back is the run's failure, and the
  link grants less than was asked until the last public link on the object
  goes. A clear of a key the bucket does not hold is done, for the pass and
  a revoke alike, because a missing object carries no ACL. The pass starts
  from the expired grants and never from the marked rows: a row the
  migration from Drive carried over public has no grant behind it, and its
  publicity is not this pass's to take. A trashed object's mark is outside
  it, as it is outside a revoke's. `TestAnExpiredPublicLinkLeavesNoMarkAndNoACL`,
  `TestASecondLivePublicLinkKeepsTheMarkAndTheACL`,
  `TestARefusedClearKeepsTheObjectForTheNextRun`,
  `TestALinkMadeWhileTheObjectClearsKeepsItPublic`,
  `TestStoreAnObjectWhoseLastPublicGrantExpiredIsLapsedUntilItClears` and
  `TestE2EAnExpiredPublicLinkIsClearedByTheReaper` hold it.
- **Amended 2026-12-22:** the ACL follows the object a public path names.
  A write and a version restore keep the row's mark and give the path
  another object, so once they commit they take the ACL off the object they
  replaced and put it on the new one, then read the row again: a row whose
  mark a revoke cleared meanwhile, or that another write gave a third
  object, has the ACL taken off again. The create of a public link reads the
  row again after its stamp for the same reason, and pass 7 clears the
  object the held row names as well as the one it read. A bucket that
  refuses one of these calls after a write is logged with the object's id,
  because the write stands. The mark of a trashed object stays as it is.
  `TestAPublicPathServesOnlyTheContentItNames`,
  `TestAWriteAgainstARevokeLeavesNothingPublic`,
  `TestALinkMadeWhileTheObjectIsReplacedStampsNothingElse` and
  `TestAnObjectReplacedWhileItClearsIsClearedToo` hold it.
- **Amended 2026-12-22:** the ACL of content written before the one above is
  settled by pass 11 of [[010-events-and-reaper]]. Every object a file or a
  version named when migration `0007` ran is looked at once: a live, public
  path's object carries the ACL, and every other object carries none. The
  mark of a trashed object stays as it is until its path is restored or
  gone, and is settled then. The pass holds the row a link holds, so a link
  made or taken back meanwhile waits for it, and a create that is taken back
  reads the row again too, because the pass may have put the ACL on for the
  mark the create had written. `TestStoreALinkWaitsForTheObjectBeingSettled`,
  `TestStoreTheRunWaitsForALinkBeingMadeOrTakenBack` and
  `TestALinkTakenBackLeavesNoACLWhoeverPutItOn` hold it.
- **Amended 2026-11-05:** a store that holds no object ACLs answers
  `ErrNotSupported`, which [[003-object-store]] has a caller carry on from,
  and the create carries on: the grant is written and the row marked, and
  nothing is stamped or cleared. A read of the object is then the presigned
  redirect, and whether the world reads it directly is the bucket policy's,
  which the operator sets and `arcad` does not. The MinIO the local stack
  and the tiers run is such a store, so a public link is made there too;
  before, every create there answered `storage_unavailable`.
  `TestAStoreWithoutObjectACLsStillMakesAPublicLink` and
  `TestE2EAPublicLinkOnAStoreWithoutObjectACLs` hold it.
- The prefix a grant carries is normalized: a trailing slash is not part of
  a subtree's name, and the whole of a plane is a prefix, since a path in no
  plane is a path this server does not serve.
- A grant's listing is keyset paginated on the id as text, and the cursor is
  compared in the same domain the order is taken in, so a walk resumes where
  it stopped whatever collation the database was created with.
- `internal/api` gained two pieces of [[013-api]]'s frame that a route with
  a body needs and phase 2 had no caller for: the strict JSON decoder in the
  error envelope, and the `{owner}` rule with its one alias.
- The eight rows behind the verifier are declared in `internal/shares` and
  contributed through `api.Options.Routes`, which is the registration seam
  [[009-workspaces]] introduced; `Routes` binds the handlers for the node
  and `Table` answers the generator of the committed document, which builds
  no service. The three that redeem a token stay in the frame's own table: a
  contributed row is refused when it asks nothing, so the exception to the
  verifier is written where the test that names the three can read it, and
  the service that answers them is handed over instead.

## Design

### The grant

| Field | Meaning |
|---|---|
| `id` | the grant's identity, the handle a revoke names |
| `owner` | the space the grant is on, the subject `<issuer>\|<sub>` |
| `path_prefix` | the subtree the grant covers, a path inside the space |
| `grantee_kind` | `subject`, `link`, or `public` |
| `grantee` | the grantee subject, set when `grantee_kind` is `subject` |
| `token` | the capability, set when `grantee_kind` is `link` or `public` |
| `permission` | `read`, `write`, or `manage` |
| `status` | `active` or `revoked` |
| `expires_at` | when the grant stops counting, null for no expiry |
| `created_by` | the subject that created the grant |
| `created_at` | when |

[[004-metadata-store]] owns the table and its indexes. The columns above
are the ones behavior in this spec depends on.

A grant covers a subtree. **Amended 2026-10-12 ([[028-one-tree]]):** a
space is one tree, so a grant's `path_prefix` is a path under `files/`,
the plane itself included, and a prefix in no plane is `unknown_plane`.
`path_prefix` is matched by path segment: `files/reports` covers
`files/reports` and `files/reports/q3.pdf` and does not cover
`files/reports-archive`.

### The permission ladder

```
read  <  write  <  manage
```

| Permission | Holds |
|---|---|
| `read` | list and download inside the subtree |
| `write` | read, plus put, move, and delete inside the subtree |
| `manage` | write, plus create and revoke grants on the subtree |

Each grade holds every grade below it. A question about two paths, a
move or a copy, is decided on the lower of the rungs the caller holds on
them ([[006-identity]]). A permanent folder delete removes the grants and
links on the folder and under it ([[028-one-tree]]), for the reason a
move carries an exact-path grant. The pages of this spec, the grants of
a space, what is shared with a caller, the links of a space and a link's
own listing, leave out what an answer's `limits.omit` names.

`manage` exists so a space owner can delegate sharing without delegating
ownership. Whether a given `manage` holder may mint a given grant is not
decided here: the `share.create` question carries the permission being
minted and the grantee, so the deciding side sees an attempted
escalation and can refuse it. The built-in owner policy's answer is
[[006-identity]]'s.

### Grantee kinds

| Kind | Grantee | How access is presented |
|---|---|---|
| `subject` | a person, a service, or an organization, all one subject string the authorizer names | a token from a listed issuer |
| `link` | nobody; the token is the grantee | the token in the URL |
| `public` | nobody; the token is the grantee, and the grant is advertised as public | the token in the URL, or a direct object URL |

Arca does not interpret the subject. `<issuer>|<sub>` for a person, for a
service account, and for an organization are the same shape and take the
same code path. An installation whose authorizer names organizations gets
organization sharing with no schema in Arca.

`link` and `public` grants carry `read` only. A create that asks for
`write` or `manage` on a token grant is a request error.

### The lookup

One query, and no decision:

```go
// Covering returns the active, unexpired grants on owner's space whose
// prefix covers path, highest permission first.
func (s Shares) Covering(ctx context.Context, q Querier, owner, path string) ([]Grant, error)
```

One indexed statement fetches every candidate grant for the space and the
prefixes of `path`, and the filter on `status` and `expires_at` is in the
statement. [[006-identity]] owns what a decision does with the result.
Nothing in `internal/shares` reads a claim.

The query lives in `internal/store` with the table and the rest of the query
set ([[004-metadata-store]]), and `internal/shares` binds it to the two
seams [[006-identity]] declares:

```go
// Grants answers the grant step of the owner policy's flowchart, and Links
// the link step. Both are read only and take no transaction.
func Grants(db Database, queries store.Shares) auth.GrantLookup
func Links(db Database, queries store.Shares) auth.LinkResolver
```

Only a `subject` grant answers the grant step. A token grant is the link
step's, one branch further down the flowchart, and reading one in the grant
step would hand every caller with a token of their own whatever the public
holds.

### Routes

| Method | Path | Action | Resource fields carried |
|---|---|---|---|
| POST | `/v1/shares` | `share.create` | `owner`, `path`, `permission`, `grantee` |
| GET | `/v1/shares` | `share.list` | `owner`, `path` |
| GET | `/v1/shares/{id}` | `share.read` | `id`, `owner`, `path`, `grantee`, `permission` |
| DELETE | `/v1/shares/{id}` | `share.revoke` | `id`, `owner`, `path`, `grantee`, `permission` |
| GET | `/v1/shares/with-me` | `share.list` | `grantee`, the caller's own subject |
| POST | `/v1/shares/links` | `link.create` | `owner`, `path` |
| GET | `/v1/shares/links` | `link.read` | `owner`, `path` |
| DELETE | `/v1/shares/links/{id}` | `link.revoke` | `id`, `owner`, `path` |

Every route above is authorized per [[006-identity]] with the action
named. The grant's `path_prefix` is carried to the authorizer as the
resource field `path`, which is the name [[006-identity]] fixes for every
kind. The `Link` kind has no `list` action in that vocabulary, so a
listing of a space's links asks `link.read` for the prefix it lists.
[[013-api]] owns the status codes, the pagination, and the encoding of
`owner`.

A create:

```json
POST /v1/shares
{
  "owner": "me",
  "path_prefix": "files/reports",
  "grantee": "https://issuer.example|c2f1a0e4-...",
  "permission": "write",
  "expires_at": "2026-10-18T00:00:00Z"
}
```

```json
201
{
  "id": "0f1b...",
  "owner": "https://issuer.example|9ab3...",
  "path_prefix": "files/reports",
  "grantee_kind": "subject",
  "grantee": "https://issuer.example|c2f1a0e4-...",
  "permission": "write",
  "status": "active",
  "expires_at": "2026-10-18T00:00:00Z",
  "created_at": "2026-09-18T10:02:11Z"
}
```

`GET /v1/shares/with-me` answers the grants whose `grantee` is the
caller's own subject. It is one query on the grantee index and needs no
membership anywhere. An authorizer that narrows a list answers the
`share.list` question with a `filter`, and the handler applies it to its
own query; [[006-identity]] owns the filter's shape.

### Public links

A token grant is minted with 256 bits from `crypto/rand`, rendered
base64url, stored under a unique index. Three routes redeem it, and all
three are the same three routes the service Arca replaces served:

| Method | Path | Answers |
|---|---|---|
| GET | `/v1/shares/links/{token}/meta` | `{"kind","owner","path_prefix"}`, what a viewer needs before it fetches anything |
| GET | `/v1/shares/links/{token}` | a listing of the subtree, paginated |
| GET | `/v1/shares/links/{token}/files/{path...}` | one object, as a redirect to a presigned URL, or inline below `ARCA_INLINE_BYTES`, always as a download |

These three require no bearer token, and the order they work in is
fixed. The handler resolves the token to its grant first, refuses it
unless `status` is `active` and `expires_at` is in the future, and only
then asks `link.read` per [[006-identity]] with the resolved grant's
`id`, `owner`, and `path` and an empty subject. The token is what
identifies the resource; the question is what an operator can still
refuse, so an installation that wants no public reading denies
`link.read` for the empty subject and every link in the database stops
working at once. The owner policy allows a `link.read` whose token
resolved, which is the branch [[006-identity]]'s diagram draws.

Serving is confined to the grant: only paths the prefix covers, and reads
only, because a token grant carries `read`.

**Amended 2026-10-18 ([[031-download-only-link-reads]]):** every answer
of the three routes is a download. Each carries
`Content-Disposition: attachment`, `X-Content-Type-Options: nosniff` and
`Content-Security-Policy: sandbox`, set by the frame before the handler
writes, refusals included. The file route names the file in the
disposition, and its redirect above `ARCA_INLINE_BYTES` asks the bucket
for the same disposition whatever `?download=` says. A URL alone opens
these routes in a browser, so a file a program wrote is saved and never
rendered as a page of the server's origin.

Requiring no bearer token is deliberate: a link that needed one would not
be a link. [[015-security-and-threat-model]] carries the consequences,
which are that the token is a bearer secret, that it must not appear in a
log, and that the only revocation is the row. [[013-api]] records that
these three routes are the unauthenticated part of `/v1`.

The `public` kind differs from `link` in two respects. `meta` says so,
and a `public` grant whose prefix is one object marks that object public
in the bucket: the handler calls `SetPublic` ([[003-object-store]]) on
create and clears it on revoke, and a read then answers `302` to
`ARCA_PUBLIC_CDN_URL` rather than to a presigned URL. Publicity is
therefore a property of the object recorded in its row, derived from the
grant and never from the path: the service Arca replaces read
`files/avatar` and `files/public/**` as public by name, and Arca reads
no such convention. Nothing else depends on the distinction.

**Amended 2026-11-05:** on a store that holds no object ACLs the row is
marked and the bucket is not, as [[003-object-store]] describes, and the
create still succeeds; Current state records it. The handler calls
`SetPublic` on the first public grant on an object and clears it on the
revoke of the last, not on every create and revoke; Current state records
that too.

**Amended 2026-11-06:** when the last public grant on an object expires
rather than being revoked, pass 7 of [[010-events-and-reaper]] clears it on
its next run. Current state records how.

**Amended 2026-10-18 ([[031-download-only-link-reads]]):** the `302` to
`ARCA_PUBLIC_CDN_URL` is the owner's own read of a public object. A read
of it through the link is presigned with the attachment disposition,
because the CDN's URL is unsigned and can ask for no disposition, and
the object would be answered under the type it was written with on the
CDN's host. The object stays public in the bucket.

There is no HTML page. The service Arca replaces rendered `/s/{token}` as
a branded viewer; Arca serves JSON and bytes, and the hosted platform
that builds on Arca renders whatever page it wants on top of these three
routes. Since [[031-download-only-link-reads]] such a page reads them
with `fetch` or shows an image in an `img` element, neither of which
reads the disposition; a frame that loads the file route saves the file
rather than showing it.

### Revocation

`DELETE` sets `status` to `revoked` and stamps nothing else. The effect is
immediate and there is no grace window: the next `Covering` call does not
return the grant, and the next redemption of a revoked token is a
not-found. A revoked row is kept so an audit can see the grant existed
([[012-administration]]); the reaper of [[010-events-and-reaper]]
deletes grants that expired long ago, which is pass 7 of that spec's table
and `shares.Expiry` here. A revoked row with no expiry is not its business:
the sweep takes what stopped granting on its own, and the window it works to
is `ARCA_TRASH_RETENTION`, because there is no second retention setting
([[009-workspaces]]).

Expiry needs no sweep to take effect. `Covering` and the token lookup both
filter on `expires_at`, so an expired grant stops granting at the moment
it expires whether or not anything has run.

**Amended 2026-11-06:** what a public grant put on its object is the
exception. The row's mark and the bucket's ACL stay until pass 7 next runs,
every `ARCA_REAP_INTERVAL` on a replica or on the operator's `arcad reap`
schedule, and until then the object is readable through the bucket without a
token. The pass clears both once no live public grant names the object, and
the purge keeps the expired grant until it has; Current state records the
order.

### Events

Every mutation appends to the log of [[010-events-and-reaper]]:

| Mutation | Action | Detail |
|---|---|---|
| a grant is created | `share_created` | `grantee_kind`, `permission`, `path_prefix` |
| a grant is revoked | `share_revoked` | `grantee_kind`, `path_prefix` |

A link is a grant, so a link create emits `share_created` with
`grantee_kind` `link` rather than an action of its own. The event action
enum is closed and small on purpose; a filter that wants links alone reads
the detail.

### What arrives from Drive

| From | What changes |
|---|---|
| `.archive/003-sharing-acl.md` | the grant, the subtree model, the ladder, the token routes |
| `.archive/017-manage-permission.md` | the `manage` grade and the no-escalation constraints, now carried as resource fields into the `share.create` question instead of decided in the handler |
| `.archive/013` and `drive/internal/handler/links.go` | the three token routes, unchanged in shape; the HTML viewer they fed is gone |
| `drive/internal/handler/shares.go` | create, list, shared-with-me, revoke |
| `drive/internal/handler/authz.go` | replaced. The resolution it performed is [[006-identity]]'s; what survives is `Covering`, a query |
| migration `000010_public_share_tokens` | tokens on public grants, folded into the initial schema of [[004-metadata-store]] |

Owner addressing changes from `(owner_type, owner_id)` with a `u-`/`o-`
prefix to the single subject `<issuer>|<sub>`. The `org` owner alias goes
with it: `me` survives, `org` does not, because it was read from a claim.

Left behind, and named for [[019-migration-from-drive]]:

1. **Share requests and approvals.** `GET /v1/orgs/{org}/share-requests`,
   `POST /v1/orgs/{org}/share-requests/{id}/resolve`, the `pending` and
   `denied` statuses, and the `resolved_by`, `resolved_at`, and
   `resolution_note` columns (`drive/internal/handler/shares.go`,
   `.archive/004-share-approvals.md`). An approval queue is a policy about
   who may share with whom, which is the authorizer's question, and a
   workflow with notifications and an inbox, which is a product. Neither
   belongs in a storage core. The hosted platform that builds on Arca
   keeps its queue and calls `share.create` once it has decided.
2. **Email invites.** The `email` grantee kind, the invite mailer, and the
   lazy resolution that matched `claims.Email` on every request. Resolving
   an address to a subject is the issuer's job, and reading `email` for
   meaning is what invariant 5 forbids. A platform that invites by address
   resolves the address itself and creates a `subject` grant.
3. **Role grants.** The `role` grantee kind, which matched a name against
   the `roles` claim. Same reason.
4. **Team grants.** Already removed by drive's own migration
   `000017_drop_team_grants`, for this reason, before Arca existed.

## Not in this spec

The decision a grant takes part in, and the built-in owner policy
([[006-identity]]). The table and its indexes ([[004-metadata-store]]).
The status codes, pagination, and error bodies ([[013-api]]). What a read
of a shared path does once allowed ([[005-files]]). Usage accounting on a
shared write: bytes are charged to the space that owns them, never to the
grantee ([[010-events-and-reaper]]).

## Acceptance criteria

| # | Criterion | Proved by |
|---|---|---|
| 1 | `Covering` returns only active, unexpired grants whose prefix covers the path, highest permission first, and `files/reports` does not cover `files/reports-archive` | `internal/shares` table test over the prefix, status, and expiry cases |
| 2 | Every share and link route asks the action its row names before it acts | [[017-conformance-suite]]'s row per action, driven against a recording authorizer |
| 3 | A `share.create` question carries the permission and the grantee, so a refusal of escalation is possible on the deciding side | the same, asserting the resource fields of the recorded question |
| 4 | A create of a `link` or `public` grant with `write` or `manage` is refused | `internal/shares` test |
| 5 | The three token routes serve with no bearer token, and answer not-found for a revoked, expired, or unknown token before any question is asked | e2e against a recording stub authorizer, asserting no question for an unresolvable token |
| 5b | A resolvable token asks `link.read` with the grant's `id`, `owner`, and `path` and an empty subject, and an authorizer that denies it stops every link | the same, driven twice against an allowing and a denying stub |
| 6 | A token route refuses a path outside the grant's prefix | the same |
| 7 | A revoke takes effect on the next request with no sweep in between | e2e: read, revoke, read again |
| 8 | `GET /v1/shares/with-me` answers grants where the caller is the grantee and reads no claim beyond the subject | e2e with two subjects from one issuer |
| 9 | An organization grantee takes the same code path as a person, with no group table and no org claim read | e2e where the authorizer names an organization subject as the grantee |
| 10 | A create and a revoke each append one event with the grantee kind in the detail | [[010-events-and-reaper]]'s tail test |
| 11 | No handler in `internal/shares` reads `org_id`, `roles`, or `email` | the `identity` gate's rule, plus a grep test in `internal/shares` |

## Outcome

**Amended 2026-12-22.** A grant or link on exactly the path of an object
goes with the object when it leaves for good: by a permanent delete, by
emptying the trash, or by the reaper's trash pass, in the transaction that
removes the row (`store.Shares.DeletePath`). It stays while the object is in
the trash, and it stays when its path is also a folder that still holds
objects. `TestStoreAPermanentDeleteTakesTheGrantsOnThePath` and
`TestPassFiveTakesTheHistoryWithThePath` hold it.

**Amended 2026-10-12 by [[028-one-tree]].** A grant's prefix is a path
under `files/`; the workspace reading of a grant and its attach rungs are
gone with the plane. The listing queries take an answer's omitted
prefixes, and `store.Shares.DeleteUnder` is the permanent folder
delete's. The text below this paragraph is the record of 2026-09-19.

Complete on 2026-09-19. The grant is one table and one query set:
migration `0003_shares.up.sql`, `internal/store/shares.go` and
`internal/store/links.go`. `internal/shares` holds the eleven handlers, the
`Grants` and `Links` lookups the owner policy of [[006-identity]] decides
through, the token, `Expiry` as pass 7 of [[010-events-and-reaper]] and
`LinkCounts` for [[012-administration]]. `internal/api` keeps the three rows
that redeem a token, which sit outside the verifier. `cmd/arcad` binds one
query set to both readers, `Ledger` to the log of
[[010-events-and-reaper]] through `shareLedger`, and `Reader` to
`ServeObject` of [[005-files]].

Where each criterion is proved:

| # | Proved by |
|---|---|
| 1 | `internal/store`'s `TestCoveringAsksForThePrefixesOfThePathHighestFirst` and the `PrefixesOf` case that holds `files/reports` off `files/reports-archive`; `internal/shares`' `TestWhatTheGrantStepDoesNotAdmit` over the segment, expiry, revoke and kind cases, and `TestARevokeTakesEffectOnTheNextCovering` |
| 2 | `TestEveryRowAsksTheActionItDeclares`, one request per declared row against the family's stub endpoint, asserting exactly one question and the action the row names; `TestAnAuthorizerThatDeniesLinkReadStopsEveryLink` for the three redemption routes |
| 3 | `TestACreateAsksShareCreateCarryingThePermissionAndTheGrantee`, which reads `owner`, `path`, `grantee` and `permission` off the recorded question and asserts a create carries no id |
| 4 | `TestALinkThatWouldGrantMoreThanReadingIsRefused`, and `TestE2EALinkThatWouldWriteIsRefused` through the binary |
| 5 | `TestTheThreeRoutesRedeemATokenWithNoBearer` and `TestATokenThatResolvesToNothingIsNotFoundBeforeAnyQuestion`, which drives the unknown, the revoked and the expired token over all three routes and asserts no question was asked at all |
| 5b | the same, reading the question's action, resource id, owner and empty subject, with `TestAnAuthorizerThatDeniesLinkReadStopsEveryLink` as the denying half |
| 6 | `TestALinkServesNothingOutsideItsPrefix`, which also asserts the read path was never reached |
| 7 | `TestRevokingALinkStopsTheNextRedemption` and `TestARevokeTakesEffectOnTheNextCovering`; `TestE2EAGrantIsCreatedReadAndRevoked` through the binary |
| 8 | `TestWithMeAnswersTheGranteesGrants`, and `TestE2EAGrantIsCreatedReadAndRevoked` with two subjects of one issuer |
| 9 | the same e2e case, which grants to `<issuer>\|org-6f2c` and asserts the row, the kind and the read-back are a person's |
| 10 | `TestACreateWritesTheGrantAndAppendsOneEvent` and the revoke's half of `TestRevokingALinkStopsTheNextRedemption`; `cmd/arcad`'s `shareLedger` case for the closed vocabulary, and the e2e tail asserting two `share_created` and one `share_revoked` |
| 11 | `TestNoHandlerReadsAClaimForMeaning`, which reads this package's own non-test files, beside the `identity` rule of `.lateregate.yaml` |

Two of those proofs are not the artifact the table above named, and the
substitution is deliberate. Criterion 2 named a conformance row per action
driven against a recording authorizer; the conformance suite of
[[017-conformance-suite]] is black box and cannot see what was asked, so the
proof is `TestEveryRowAsksTheActionItDeclares` at the unit tier, which reads
the question off the stub endpoint and holds the whole declared table to it,
and `cases008.go` covers the same routes on the wire. Criterion 3's
resource fields are read the same way.

The permission ladder resolves consistently across the three places that
carry it. `internal/auth`'s `ladder` puts `share.create`, `share.read`,
`share.list` and `share.revoke` at `manage` and `upload.write` at `write`,
and leaves all three `link.*` actions reachable by no grant, which is
[[006-identity]]'s rule that minting or revoking a token anyone may read is
a power over the space rather than over a subtree of it. The ladder table in
this spec defers that reading to that spec, and
`internal/auth`'s `TestTheLadderMatchesSpec006` reads the ladder out of
[[006-identity]]'s own text and holds `auth.ladder` to it, so the three
cannot drift apart silently.

The seam paragraph in Current state above is stale and the tree is the
authority: `cmd/arcad` binds `Reader` to the object read path, and
`not_implemented` survives only as what a build that binds no reader answers,
which is `TestTheFileRouteNeedsTheReadPathOfSpec005`.
`TestE2EAPublicLinkServesTheObjectsBytes` shows the route serving.

Coverage of the owning package is 92.8% of statements at the unit tier,
`go test ./internal/shares/...` with no build tag. The store and e2e tiers
named in the table above were verified by reading the tests rather than by
running them, because they need `-tags=tiers` and the compose stack, and the
gate runs them in CI.
