---
title: "Events and the reaper: the ledger, the log, the reconciliation of the two stores"
status: complete
track: core
depends_on:
  - specs/.archive/003-object-store.md
  - specs/.archive/004-metadata-store.md
  - specs/006-identity.md
affects: [authorizer/, internal/events/, internal/reaper/, internal/api/, cmd/arcad/, docs/]
effort: large
created: 2026-09-18
updated: 2026-12-22
author: changkun
---

# Events and the reaper

## Overview

Three jobs that are one job. A platform that builds on Arca has to know
how much a space holds, so there is a ledger that counts bytes per space
and keeps the number current. Everything that happens to a space must be
observable without polling it, so there is an append-only log a consumer
tails by cursor. And two stores that fail independently drift apart, so
there is a loop that finds the drift and resolves it.

They belong together because each is the other's evidence. The reaper's
recoveries are what keeps the ledger honest, the events are how a reaper
run is seen at all, and the ledger is the one number an operator cares
about enough to want both.

Arca holds no limit of its own. It counts and it reports; whether a
space may grow further is the platform's decision, and it reaches Arca
in the authorizer's answer ([[006-identity]]). Nothing here decides
access.

## Current state

Built and in the tree on 2026-09-18. `internal/events` holds the ledger, the
closed action table, the append and the cursor tail; `internal/reaper` holds
the reconciler with its findings table and its seams; `arcad` has the `reap`
subcommand and the loop inside `serve`. The commits are `1ff054d` (the
reference check held to the schema), `150a7d0` (the ledger, the log and the
tail with migration `0005_usage_events.up.sql`), `810329d` (the passes, the
findings and the seams), `ad6f1d3` (the subcommand, the two variables and the
in-serve loop) and `95d9f82` (the store and e2e tiers). The gate passes at
each of them. The route joined the `/v1` frame of [[013-api]] with the merge
to `main`, which is where the handler gave up its own error writer.

What arrived from Drive is `internal/handler/events.go` (the append and the
cursor tail), the usage accounting inside `internal/handler/quota.go` (the
admission delta and the charge, not the stored limit), `internal/gc`
(every pass and the first-seen grace window), and migrations
`000005_quotas_events` and `000008_events_move`, folded into `0005` with the
action `CHECK` dropped in favor of the table in `internal/events`. What
changed on the way is the table in "What arrives from Drive" below, as
written.

The merge with [005-files](.archive/005-files.md) and [007-uploads](.archive/007-uploads.md) bound the last two seams
this spec offers. `cmd/arcad`'s `fileLedger` is the usage counter and the
log behind those specs' `Ledger`: a write's delta is charged inside the
write's own transaction against the limit the authorizer's answer carried, a
delete and an abandoned session give the bytes back, and a put, a move, a
delete and a restore are rows of the closed vocabulary. A charge the limit
does not admit is rendered as the file plane's own refusal, so a space with
no room left reaches the handler as `quota_exceeded` and not as a fault of
the counter. Pass 4 is [007-uploads](.archive/007-uploads.md)' `Service.Sweep`, so an expired
session's parts and row leave and its declared bytes go back.

The merge with [012-administration](.archive/012-administration.md) bound the last two passes. Pass 6 is
`workspaces.Tombstones` and pass 7 is `shares.Expiry`, each a value of the
package that owns the rows it removes rather than a method of that package's
service: a service refuses to build without the authorizer its handlers
decide through, and binding either pass to one would have kept it off `arcad
reap`, which registers no handler and starts no verifier. Both are bound in
`serve` and in `reap`, so the line that process prints, that it runs nine of
the ten passes, is true of what it runs.

Pass 6 ends a tombstone the way a purge ends anything: the row goes first and
the delete is conditional on it still being a tombstone, so a restore that
landed after the page was read rolls the whole transaction back rather than
taking the subtree of a workspace somebody just brought back; then the
subtree's rows go, the trashed ones and the superseded contents with them,
the bytes they counted go back to the ledger, and a `purge` event is
appended in the same transaction. The keys go after the commit, which is
invariant 1 of [001-architecture](.archive/001-architecture.md)'s order for a delete. The pass reports
`workspace_purged` and not `file_purged`: a `Pass` answers one number, and
the second count would be a second seam rather than a binding, so the rows
the subtree held are visible in the `purge` event's detail and not in the
findings table.

Pass 7 removes what expired a whole retention window ago. It appends no
event: every read of a grant filters on `expires_at`, so one of these rows
has granted nothing since the moment it expired ([008-shares-and-links](.archive/008-shares-and-links.md)),
and the deletion is housekeeping rather than a change to who may act on a
space. The pass table said "revokes it" and now says "deletes it", which is
what [008-shares-and-links](.archive/008-shares-and-links.md) states and the only one of the two that has an
effect: a revoke of a row that already grants nothing changes nothing.

**Amended 2026-11-06:** pass 7 also clears what an expired public grant left
on its object. The grant granted nothing from its expiry, but the row's mark
and the bucket's ACL stayed, so the object was readable through the bucket
long after, and the purge deleted the only row that named it. The pass now
reads the objects whose last public grant expired, takes each one's ACL off
and then its mark, and the purge keeps an expired public grant whose object
is still marked; [008-shares-and-links](.archive/008-shares-and-links.md) records the order and why it is
the reverse of a revoke's. The purge runs first, so the dry count and the
live run read one state: a dry run counts the grants the purge takes and the
objects the clear would reach, and a live run answers the grants it removed
plus the objects it cleared, both under `share_expired`. The pass therefore
needs the bucket, which both `serve` and `reap` hand it. It still appends
no event: the expiry is what changed who may read, written on the grant when
it was made, and the clear brings the bucket to what the grants already say.

### The route

`GET /v1/events` is a handler function, `events.Handler(log, querier, guard,
refuse)`, and no mux of this package carries it. [[013-api]] owns the route
table and registers it there, behind the verifier of [[006-identity]], with
the action `event.read`; `internal/api/events.go` is the whole of the
binding, and the node hands the surface the log and the database it reads
through.

The seam the wiring binds is `events.Guard`, two methods and no more:

```go
// Guard is the authorizer seam of spec 006, as internal/events needs it.
type Guard interface {
	// Caller answers the subject the verified token identifies, rendered
	// <issuer>|<sub>, and "" for a request that carried no usable token.
	Caller(r *http.Request) string
	// Ask puts one question of the vocabulary and answers the decision
	// verbatim, Filter included, so the handler narrows its own query. An
	// error is a call that produced no decision and fails closed as 503.
	Ask(r *http.Request, action string, resource authz.Resource) (authz.Decision, error)
}
```

The answer is `latere.ai/x/pkg/authz`'s `Decision` and not a boolean, because
criterion 10 needs the `Filter` and because an adapter over the shared client
is then one method deep. The adapter is `internal/api`'s `eventGuard`, which
reads the caller off the request context and translates
`auth.Authorizer.Decide`: that seam collapses a deny and an outage into
errors, and this one reads a deny as a decision and an error as no decision
at all. `refuse` is the second seam, `events.Refuser`: the handler names a
row of [[013-api]]'s error table and the developer detail, and the frame
writes the status, the one user sentence and the request id.
`files.LimitsOf(decision)` reads
`limits.quota_bytes` off the same answer for the write paths of
[005-files](.archive/005-files.md) and [007-uploads](.archive/007-uploads.md).

### Where each criterion stands

| # | State |
|---|---|
| 1 | Holds. `TestTheAnswersLimitIsReadOffTheAnswerAndNowhereElse` and `TestChargeHonorsTheLimitTheAnswerCarried` over an answer with no limits, and `0005_usage_events.up.sql` holds no limit column |
| 2 | Holds. `TestTheLimitLivesAsLongAsTheAnswerAndNoLonger` runs the shared client over a stub authorizer on a clock the test moves |
| 3 | Holds at the ledger: `TestStoreUsageAdmitsTheLimitAndRefusesTheByteAfterIt` against Postgres carries the used and limit figures. The `413` itself waits on a write route ([005-files](.archive/005-files.md), [[013-api]]) |
| 4 | Holds. The same test releases bytes on a space over the limit |
| 5 | Holds. `TestAWriteKeepsNoVersionWhenTheAnswerSaysSo` in `internal/files`, over both kinds of overwrite |
| 6 | Holds. `TestUsageFailsClosed` at the seam and `TestStoreUsageFailsClosed` against Postgres, where the refused charge rolls back with the row. The `storage_unavailable` rendering is `TestTheTailAnswersEveryRowThroughTheFrame` |
| 7 | Holds. The third term joined: `events.Recompute` sums `files`, `file_versions` and `upload_sessions.declared_size`, and `TestStoreRecomputeCountsAnOpenSessionsDeclaredBytes` holds one settled file and one open session against it at the store tier. The three transitions are the unit tier's, each on the figure a fresh recomputation would answer over the rows left behind: `TestASessionOpensUploadsAndCompletes` for the charge at the open and for the completion settling on the assembled size, the abort cases of `internal/uploads` for the release, and `TestAnExpiredSessionIsSweptWithItsPartsAndItsCharge` for pass 4 |
| 8 | Holds. `TestEveryAppendedActionIsInTheTable` walks every Go file of the tree for an action built out of a literal |
| 9 | Holds. `TestStoreTheTailIsGaplessAcrossABurst`, eight writers and a keyset walk that reads each row once |
| 10 | Holds. `TestEventFilter`, and `TestTheEventTailAnswersThroughTheFrame` over the registered route. The conformance row is [017-conformance-suite](.archive/017-conformance-suite.md)'s |
| 11 | Holds. `TestStoreAPutThatFailedAfterTheBucketWriteIsReapedAfterTheWindow` against MinIO |
| 12 | Holds. `TestStoreADeleteThatFailedAfterTheRowIsReaped` |
| 13 | Holds. `upload_sessions` joined the union with the migration that creates it ([007-uploads](.archive/007-uploads.md)), and `TestObjectReferencedNamesEveryTableThatHoldsAnObjectID` reads the embedded schema for every table carrying an `object_id` and holds the statement to that list |
| 14 | Holds. `TestPassTwoReportsARowWithoutItsBytesAndDeletesNothing` and `TestStoreARowWithoutItsBytesIsReportedAndKept` |
| 15 | Holds. Pass 3 is a `Pass` the reconciler is given, bound in `cmd/arcad` to [009-workspaces](.archive/009-workspaces.md)' `Service.ExpireLeases`, with a unit test on a fake here and the expiry itself tested in that package. Pass 4 is bound the same way to [007-uploads](.archive/007-uploads.md)' `Service.Sweep`, which counts on a dry run and aborts the parts before it drops the row. Passes 6 and 7 are bound to `workspaces.Tombstones` and `shares.Expiry`, which are values of their own packages rather than methods of either service, so both run on `arcad reap` as well as on a replica |
| 16 | Holds. The trash half is `TestStoreTrashPastItsRetentionLeavesBothStores`; the tombstone half is pass 6, bound to `workspaces.Tombstones`, with `TestATombstonePastTheWindowTakesItsSubtreeItsBytesAndItsRow` in that package and `TestStoreDroppingASubtreeTakesTheTrashAndTheHistoryWithIt` against Postgres |
| 16b | Holds at the statement: `TestPassEightDropsAStarWhoseTargetIsGoneAndKeepsOneOnATrashedTarget`. The star routes are [005-files](.archive/005-files.md)'s |
| 17 | Holds. `TestStoreLedgerReconciles` against Postgres, with the healthy run correcting nothing |
| 18 | Holds. `TestARunTwiceLeavesWhatOneRunLeft` and the settled sweep of the store tier. Two reapers at once are two conditional statements, which is what the second run is |
| 19 | Holds as the criterion now reads. `TestDryRunReportsWhatARunWouldChange` runs one fixture dry and live and holds the found counts equal, over every pass whose statements this package owns. Pass 3 is the exception the criterion names: its sweep is [009-workspaces](.archive/009-workspaces.md)' and every statement it issues is a write, so a dry run does not call it and counts nothing for it. Closing that is a counting half in that package and is [009-workspaces](.archive/009-workspaces.md)' to write. Pass 4's sweep is [007-uploads](.archive/007-uploads.md)' in the same way and is not an exception: what it would change is a query, so a dry run counts and changes nothing, which `TestAnExpiredSessionIsSweptWithItsPartsAndItsCharge` holds |
| 20 | Holds. `TestServeSaysWhetherThisReplicaReconciles` and `TestE2EReapRunsOneSequenceAndExits` |

### Divergences

Each is a decision rather than a gap.

- **Migration 0005 applies across a gap.** [004-metadata-store](.archive/004-metadata-store.md) assigns
  `0005` to this spec and `0002` through `0004` to [007-uploads](.archive/007-uploads.md),
  [008-shares-and-links](.archive/008-shares-and-links.md) and [009-workspaces](.archive/009-workspaces.md), which do not exist yet.
  The migrator records one version, so a database that applies `0005` before
  those three exist will never receive them. No installation is on this
  schema, a fresh database applies all five in order, and a development stack
  that reached `0005` first is recreated with `make clean`. The file says so
  at its top and `TestStoreTheLedgerAndTheLogApplyOverTheNumbersTheirSpecsHaveNotFilled`
  proves the gap itself applies.
- **`events_created_idx` is in the migration** and not in
  [004-metadata-store](.archive/004-metadata-store.md)'s schema block. Pass 9 deletes by `created_at`, and
  the predecessor carried the same index.
- **A thirteenth finding kind, `lease_expired`.** [[018-observability]]'s
  `kind` vocabulary has twelve members and none for an expired attachment,
  because that table counts those with `arca_lease_expiries_total`. A pass
  whose findings no run reports is a pass an operator cannot see run at all,
  so the reconciler reports one. 018 absorbs the row when it is built.
- **Pass 8 follows criterion 16b and not the pass table's wording.** The
  table says "no live `files` row" and the criterion says a star on a
  trashed but restorable target is kept; the criterion is the narrower
  statement, so the pass keeps a star whose target is trashed.
- **Pass 2 asks the bucket once per row per run.** The alternative is holding
  every key of the bucket in memory for the run, which grows with the
  installation. The cost is the same order as pass 1's query per key, which
  is what the predecessor already paid.
- **Pass 10 walks `space_usage` rows.** A space that holds rows and has no
  ledger row at all is outside the walk, which is what the spec's wording
  says; every write path creates the row with its first charge.
- **The reaper's sweep statements live in `internal/reaper`.**
  [004-metadata-store](.archive/004-metadata-store.md) owns one query set per table for the handlers; the
  reaper sweeps across tables several specs own, and a query set per table
  for one caller would spread one pass over four packages.
- **`Older` joined the `Log` interface**, the count pass 9 reports in a dry
  run. Without it the dry run would carry the log's own SQL into the reaper.
- **`ARCA_TRASH_RETENTION` joined `internal/config`** beside
  `ARCA_REAP_INTERVAL`. It is [005-files](.archive/005-files.md)'s row of
  [002-repository-scaffold](.archive/002-repository-scaffold.md)'s table, and passes 5 and 6 read it.
- **The tail's `id` is a number and `next_cursor` a string**, which is the
  envelope this spec's own example shows. [[013-api]]'s "shapes a consumer
  meets more than once" renders an event id as a string; the tail is keyset
  paginated on a `BIGSERIAL` and the number is what a consumer compares.
- **A denied `event.read` is `403 forbidden`.** Invariant 6's 404 is about a
  reference the request named being denied at lookup, and this route names a
  space rather than an object. The predecessor answered 404.
- **A tail whose query failed is `503 storage_unavailable`.** The database
  did not answer, which is retryable, and a 500 says otherwise.
- **The handler names rows of [[013-api]]'s error table and writes none of
  them.** It carried an unexported writer of its own while no mux registered
  it; registering the route deleted that function, and the five rows it
  answers go out through `events.Refuser` in the frame's envelope, with the
  `details.request_id` the middleware that mints one puts there.
- **`events.id` is allocated before its transaction commits.** A row with a
  lower id can therefore become visible after a higher one, and a tail
  reading at that instant would step past it. The window is one statement
  wide for an append, the burst test reads after the burst, and nothing here
  adds a lag mechanism this spec did not ask for.

### The Drive bugs this port fixes

| Bug | Where | Fix |
|---|---|---|
| The reference check read two of the three tables that keep bytes alive, while calling itself the single invariant deciding whether a blob may be deleted | `drive/internal/store/refs.go`, `StorageKeyReferenced` | `store.objectReferencedSQL` is held to the schema by `TestObjectReferencedNamesEveryTableThatHoldsAnObjectID`, and `TestTheGuardFindsThePredecessorsGap` runs the comparison over the predecessor's own two table statement and reports `upload_sessions` missing |
| The dry run under-reported: `pruneStars` and `pruneEvents` returned before counting and `purgeWorkspaces` skipped both of its counters, so what a dry run printed was not what a run would do | `drive/internal/gc/reconciler.go` | Every pass counts what it found in both modes, and `TestDryRunReportsWhatARunWouldChange` holds the found counts of one fixture equal |
| `Reconcile` returned on the first pass that failed, so a bucket that was down kept the ledger from ever reconciling | the same | Every pass runs, the failures are joined, and the run reports itself failed. `TestAPassThatFailsDoesNotStopTheRest` |
| A usage query that failed admitted the write, with a warning nobody reads | `drive/internal/handler/quota.go`, `quotaAllows` | The charge is inside the write's transaction, so a ledger that cannot be written takes the write down with it. `TestUsageFailsClosed`, `TestStoreUsageFailsClosed` |

## Design

### Usage and the authorizer's limit

Arca stores no per-space limit. There is no limit column, no route that
sets one, no action that reads or writes one, and no default. What Arca
stores is usage: the bytes a space holds, in the ledger below, current
after every operation that moves bytes.

A limit reaches Arca one way. When the authorizer's answer carries
`limits.quota_bytes`, that number is the space's limit for the answer's
`ttl` ([[006-identity]]). A write whose charge would take the space past
it is refused with `413` `quota_exceeded`, with the used and limit
figures in the developer detail. An answer without the field leaves the
space with no limit at all, which is what a self-hosted installation
running the owner policy gets.

The comparison is one subtraction between a number the answer already
carried and a number the ledger already holds. It resolves nothing, it
reads no second source, and it stores nothing, which is the whole reason
the limit belongs to the platform: a platform that gives one space a
larger allowance than another changes its own answer and writes nothing
to Arca's database.

**Admission.** A write is charged what it adds, which is not always its
size. A versioned overwrite writes a fresh key and the replaced object
survives as a version, so the space grows by the full new size. A
non-versioned overwrite keeps no second copy and nets out the replaced
size. Every write path routes its charge through one function so the two
cases cannot diverge.

| Case | Charged |
|---|---|
| a new object | its size |
| a versioned overwrite | the new size |
| a non-versioned overwrite | the new size minus the replaced size |
| a delete | nothing; a negative delta always passes |

A full space must stay shrinkable, which is why a delete is never
refused.

The charge is applied to the ledger row inside the write's own
transaction, and the comparison reads that row in the same transaction.
A ledger read or write that fails therefore takes the write down with
it, and the caller is refused with `storage_unavailable`. There is no
admitting a write whose cost could not be recorded: a number that cannot
be written is a number that stops being current, and the failure belongs
to the caller rather than to the ledger.
[[015-security-and-threat-model]] states the same rule as a control.

Usage leaves Arca in two places. The administrative overview of
[012-administration](.archive/012-administration.md) names a space and the bytes it holds, and the
authorizer question carries `resource.size` on every write, so a
platform that keeps its own accounting sees each charge before it lands.

### The ledger

One row per space in `space_usage` ([004-metadata-store](.archive/004-metadata-store.md)): the owner
and the bytes it holds. Every statement that moves bytes applies its
delta to that row in the transaction that moves them, so the commit that
records a file and the commit that records its bytes are one commit and
there is no window in which the two disagree.

| Operation | Delta |
|---|---|
| a put | the size written, less the size a non-versioned overwrite replaced |
| an upload session opened | its declared size ([007-uploads](.archive/007-uploads.md)) |
| an upload session completed | the assembled size, less the declared size already charged |
| an upload session aborted or reaped | minus its declared size |
| a delete | nothing while the object sits in trash; minus its size when the row leaves |
| a purge | minus the bytes the purge removed |
| a version reaped | minus that version's size |

An open session's declared bytes count from the moment it opens, so a
caller cannot hold a thousand sessions open and fit them all under one
limit. Trashed bytes count for the whole retention window, because a
space that wants them back empties its trash and a reader of the number
is not surprised a month later. Versions count too: a space keeping ten
copies of a large file is storing ten copies, and saying otherwise would
make the ledger disagree with the bucket.

A counter can drift where a computed sum cannot, which is the price of
reading usage in one indexed lookup rather than summing two tables on
every write. Pass 10 of the reaper pays it: once per run it recomputes
each space from the rows that hold the bytes and corrects the ledger,
reporting every correction it makes.

```sql
SELECT (SELECT COALESCE(SUM(size_bytes),0)    FROM files           WHERE owner = $1)
     + (SELECT COALESCE(SUM(size_bytes),0)    FROM file_versions   WHERE owner = $1)
     + (SELECT COALESCE(SUM(declared_size),0) FROM upload_sessions WHERE owner = $1)
```

A correction is a finding, not routine housekeeping. A ledger that keeps
needing one has a write path that forgot its delta, which is a bug the
metric of [[018-observability]] makes visible.

### The log

Every mutation appends one row after it succeeds. The append is best
effort: a failed insert is logged and never fails the operation it
describes, because an event is a notification and the operation already
happened. There is one exception, and [012-administration](.archive/012-administration.md) owns it: an
administrative mutation appends its event inside the mutation's own
transaction, because that event is the record of what an administrator
did and a record that can go missing quietly is not a record.

The action vocabulary is closed. [004-metadata-store](.archive/004-metadata-store.md) ships the column
without a database constraint, so the closure is a table in
`internal/events` that every writer and every filter reads:

| Action | Appended by |
|---|---|
| `put` | [005-files](.archive/005-files.md), [007-uploads](.archive/007-uploads.md) |
| `move` | [005-files](.archive/005-files.md), the folder move of [030-moving-a-folder](.archive/030-moving-a-folder.md) |
| `copy` | [005-files](.archive/005-files.md), the copy of [028-one-tree](.archive/028-one-tree.md) |
| `delete` | [005-files](.archive/005-files.md) |
| `restore` | [005-files](.archive/005-files.md) |
| `purge` | this spec's reaper |
| `reap` | this spec's reaper |
| `share_created` | [008-shares-and-links](.archive/008-shares-and-links.md) |
| `share_revoked` | [008-shares-and-links](.archive/008-shares-and-links.md) |
| `space_delete` | the deletion of a whole space, [032-space-delete](.archive/032-space-delete.md) |

Ten actions. **Amended 2026-11-04 ([032-space-delete](.archive/032-space-delete.md)):** `space_delete` joined the table. **Amended 2026-10-12 ([028-one-tree](.archive/028-one-tree.md)):** `attach`,
`release` and `sync` left the table with the plane that appended them,
and `copy` joined it. A row already in a log under one of the three
stays until log retention removes it. Adding one is a change to that table and to the
conformance rows of [017-conformance-suite](.archive/017-conformance-suite.md), and it is not a migration.
A consumer that wants finer grain than an action reads `detail`, which is
why a link share appends `share_created` with its kind in the detail
rather than claiming an action of its own, and why a refused write
appends nothing at all: a write that did not happen is not something
that happened to the space.

**The tail.** `GET /v1/events?owner=&cursor=&limit=` is a keyset tail on
the primary key, authorized with `event.read`:

```json
200
{
  "entries": [
    {"id": 41822, "action": "put", "path": "files/reports/q3.pdf",
     "actor": "https://issuer.example|0f5c...", "at": "2026-09-18T10:02:11Z",
     "detail": {"size": 48213}}
  ],
  "next_cursor": "41822"
}
```

A consumer replays from any cursor it kept; the envelope is [[013-api]]'s, `entries` and `next_cursor`, and an absent `next_cursor` is the end of the log. A page is ordered by id and
a walk reads every event committed before it started, each once. An id is
taken when an event is written and is visible when its transaction commits,
so an event can appear behind one with a higher id that was already read,
and an id a write rolled back never appears. A consumer that must miss
nothing therefore overlaps: it asks again from an id it read some time
before the last one, a minute is far longer than any append takes, and
skips the ids it has handled. An authorizer that wants a caller to see only
part of a space's log answers the `event.read` question with a `filter` and
the handler narrows its own query ([[006-identity]]); Arca applies no
scoping of its own.

An answer's `limits.omit` leaves subtrees out of the tail
([028-one-tree](.archive/028-one-tree.md)): an event whose `path`, or whose `detail.from`, is at
or under an omitted prefix is on no page. The omission is in the query,
so a page is as full as the rows the caller may read allow, and
`next_cursor` is the id of a row the caller read: the next page starts
after it and passes over every omitted row in between.

This log is the whole integration point for a consumer that wants to
know what happened. It is a tail and not an archive: the reaper prunes
rows older than thirty days, administrative events included, so an
installation that needs durable history tails the log and keeps the
result somewhere built for keeping things.

### The reaper

One loop, a sequence of passes, each idempotent and each safe to run
while another replica runs it, because every destructive statement is
conditional on the state it read. The passes exist because the two stores
of [001-architecture](.archive/001-architecture.md) fail independently and its invariants 1 and 2 say
what each failure leaves behind.

| # | Pass | Finds | Does |
|---|---|---|---|
| 1 | orphan bytes | a key under `ARCA_BUCKET_PREFIX` that no `files`, `file_versions`, or `upload_sessions` row references | deletes it, once the grace window has passed since the store wrote it |
| 2 | orphan rows | a row whose key the bucket does not hold | reports it; never deletes |
| 3 | retired | retired 2026-10-12 by [028-one-tree](.archive/028-one-tree.md) with the lease it expired; the number is not reused | |
| 4 | expired uploads | an upload session idle past its TTL | aborts the multipart, then deletes the row ([007-uploads](.archive/007-uploads.md)) |
| 5 | trash | a trashed object past `ARCA_TRASH_RETENTION`, with every version of its path and every grant and link on exactly it | deletes the rows, then the keys |
| 6 | retired | retired 2026-10-12 by [028-one-tree](.archive/028-one-tree.md) with the record it purged; the number is not reused. What a soft deleted workspace held is trashed objects, which pass 5 purges | |
| 7 | grant hygiene | a grant expired long ago; an object whose last public grant expired | clears the object's public mark and ACL, the bucket first, then deletes a grant expired long ago once nothing it marked is still public ([008-shares-and-links](.archive/008-shares-and-links.md)) |
| 8 | stale stars | a star whose path has no live `files` row | deletes it ([005-files](.archive/005-files.md)) |
| 9 | log retention | an event older than thirty days | deletes it |
| 12 | old versions | a version past the newest ten of its path, or superseded more than thirty days ago ([005-files](.archive/005-files.md)) | with `ARCA_PRUNE_VERSIONS` on, deletes the row, then the key; off, which is the default, counts it and leaves it |
| 10 | ledger reconciliation | a `space_usage` row that differs from the sum over the rows that hold the bytes | corrects the row and reports the difference |
| 11 | public marks | an object queued in `unsettled_marks`, whose public mark in the bucket was written before a write moved it with the path | puts the ACL on when a live, public path names the object and takes it off otherwise, then takes the object out of the queue ([008-shares-and-links](.archive/008-shares-and-links.md)) |

Pass 1 is invariant 1's cleanup: a put writes the bucket first, so a
crash between the two stores leaves bytes nothing points at. The
referenced set is the union of three tables and not just `files`, because
an incomplete multipart's parts are invisible to object listing and the
session row is their only pointer ([003-object-store](.archive/003-object-store.md)). A key written
inside the grace window is left alone, which is what stops the pass from
deleting bytes whose row is one statement away from existing. The time is
the store's own record of the write, which the listing answers, so a run
needs no memory of the one before it: a restart changes nothing, and
`arcad reap -once` deletes what a process that stays up would. A key the
store names no time for is reported and kept.

Pass 2 is invariant 2's alarm, and it is deliberately not a deletion. A
row without bytes is a lie the database is telling, and the right answer
is a server error on read and a finding an operator looks at, never a
quiet delete of the only record that something existed.

Passes 5 and 6 delete rows before keys, which is invariant 1's order for
a delete, so a failure between them leaves bytes that pass 1 will find.
Deletes are batched through `DeleteMany` ([003-object-store](.archive/003-object-store.md)), so a
large subtree costs a number of calls proportional to the keys over a
thousand. Each applies its delta to the ledger in the transaction that
removes the rows, so pass 10 has nothing to correct after a healthy run.

Pass 12 applies the version rule of [005-files](.archive/005-files.md), and
deletes nothing until an operator sets `ARCA_PRUNE_VERSIONS`, because
nothing brings a version back. Off, it reports what is outside the rule as
`found` and the same number as `deferred`, so the run's line says what
turning it on would delete. On, `repaired` is what the run deleted and
`deferred` what it left for the next: a run takes at most a thousand
versions, the ones superseded longest ago first.

Each path is one transaction, and no transaction holds two. It holds the
path's `files` row, as every write of the path does, and then reads the
rule again over the rows the run chose, so a write, a restore or a delete
of the path waits for the pass or the pass for it. A version a restore made
current is out of the history by then, and one that is among the newest ten
again stays. The usage falls in the same transaction by what the statement
deleted. The rule is the path's: it holds for a path in the trash, and for a
history whose file is gone. The bytes go after the commits, and only those
no row names any more. A bucket that refuses leaves them to pass 1.

The table is in the order the passes run. A number is never given twice, so
pass 12 stands before pass 10.

Pass 10 runs after every pass that moves bytes, because a
reconciliation over a moving ledger corrects numbers that were about to
be right anyway. It reads and writes one row per space, so it is the one
pass whose cost grows with the number of spaces rather than with the
work the installation did.

Pass 11 works through a queue that nothing adds to. Migration
`0007_unsettled_marks.up.sql` fills it once with every object a file or a
version names, because no row says which of them carries the ACL, and an
empty table means the work is done. A run takes at most 500 objects, the
ones not tried yet first, and leaves the rest to the runs after it. Its
finding is `unsettled_mark`: `found` is the length of the queue, `repaired`
what the run settled and `deferred` what is left, so the run's line and the
metric both say how far it is.

Each object is settled in a transaction of its own. It holds the object's
row in the queue, then the `files` row that names the object, or the
`file_versions` row when none does, so a write, a restore or a link that
would change the answer waits until the ACL is on or off, and reads the
rows as they are then. Three objects are left for a later run: one that a
public path in the trash names, whose mark stays as it is until the path is
restored or gone; one whose last public link has expired, which pass 7
clears; and one that a restore made current while the pass took its locks.
An object the bucket does not hold has no mark to take off, and a bucket
that holds no object ACLs empties the queue at once. Any other refusal
leaves the object queued, behind the ones not tried yet, and is a warning
in the log; after ten of them the run stops asking. The pass appends no
event, as pass 7 appends none.

Each pass counts what it found and what it changed, appends a `reap`
event when it changed anything in a space, and reports through the
metrics of [[018-observability]]. A `purge` event marks a trashed object
leaving for good, which is the last thing said about it.

**Where it runs.** The loop runs inside `serve` on every replica, every
`ARCA_REAP_INTERVAL`. An installation that wants it off the API replicas
sets `ARCA_REAP_INTERVAL` to `0` there, which disables the in-process
loop, and runs `arcad reap` as a Deployment or a CronJob of its own
([002-repository-scaffold](.archive/002-repository-scaffold.md) owns the subcommand table). `arcad reap`
runs the same passes on the same interval and takes `-dry-run`, which
logs every finding and changes nothing; `-once` runs one pass sequence
and exits, which is the CronJob shape.

`arcad reap` runs every pass a replica runs. Pass 4's sweep is
[007-uploads](.archive/007-uploads.md)' and pass 7's is [008-shares-and-links](.archive/008-shares-and-links.md)', and neither
puts a question of the authorizer, so each builds wherever the two stores
are reachable. Until [028-one-tree](.archive/028-one-tree.md) retired it, pass 3 was the one
`arcad reap` could not run, because its sweep was a method of a service
that refused to build without an authorizer.

Concurrency needs no lease. Two replicas running pass 5 at the same
moment both issue a conditional delete and the second matches no rows.
That is cheaper than a lock and it removes the failure mode where a
crashed holder stops housekeeping for everyone. Pass 10 is the one pass
that has to be told this: it writes the recomputed value only where the
row still holds the value it read, so a correction racing a live charge
loses and is recomputed on the next run instead of erasing the charge.
Pass 11 is the one that takes a lock, because what it settles is in the
bucket and no statement can make that conditional: it claims an object with
`FOR UPDATE SKIP LOCKED`, so two replicas share the queue and never wait
for each other.

### What arrives from Drive

| From | What changes |
|---|---|
| `.archive/008-quotas-gc-events.md` | the ledger, the log, and the reconciliation passes arrive; the stored limit does not |
| `drive/internal/handler/quota.go` | the admission delta and the charge, now applied to a stored counter inside the write's own transaction rather than recomputed per request behind a thirty second cache |
| `drive/internal/handler/events.go` | the append and the cursor tail |
| `drive/internal/gc` | every pass, and the grace window, which counted from the first run that saw a key until 2026-12-22 and counts from the key's write since |
| migrations `000005_quotas_events`, `000008_events_move` | folded into `0005_usage_events.up.sql` of [004-metadata-store](.archive/004-metadata-store.md), with the action `CHECK` dropped in favor of the table in `internal/events` |

Owner addressing changes from `(owner_type, owner_id)` to the subject
`<issuer>|<sub>`, and the event's `actor_id` becomes the subject
`actor`. The nightly interval becomes `ARCA_REAP_INTERVAL`, and the two
purge windows of the predecessor, two constants there, become the one
`ARCA_TRASH_RETENTION` that [002-repository-scaffold](.archive/002-repository-scaffold.md) already carries.

Left behind with the hosted service: the stored limit, its two routes,
and the two defaults beside it, one for a person and one for an
organization. Arca has one kind of owner and no opinion about how much
it may hold, so a platform that wants a limit sends one in an answer and
Arca stores none.

Removed with the org claim: the event tail's scoping, which let an
organization's administrator see every actor and a member only itself.
That was a decision read from `roles` and `org_id`; it is now the
authorizer's `filter` on `event.read`, and with no authorizer the owner
policy answers for the space.

Also removed: the `share_resolved` action, which recorded an approval,
because the approval queue does not move into the core
([008-shares-and-links](.archive/008-shares-and-links.md)). The star-pruning pass stays, as pass 8: a
star is its own row and [005-files](.archive/005-files.md) hides a star whose target is gone
by joining against live rows, so nothing is ever wrong before the pass
runs and nothing grows without bound after it.

## Not in this spec

The tables ([004-metadata-store](.archive/004-metadata-store.md)). The bucket calls a pass makes
([003-object-store](.archive/003-object-store.md)). What a trashed object or a version is
([005-files](.archive/005-files.md)). The cross-space overview and the administrative
restore, which read this spec's numbers but are their own surface
([012-administration](.archive/012-administration.md)). The metric names and the alert rules
([[018-observability]]).

## Acceptance criteria

| # | Criterion | Proved by |
|---|---|---|
| 1 | With no `limits.quota_bytes` in the answer no write is refused for size at any usage, and no table holds a limit | `internal/events` test over a stub authorizer that sends no limits, plus a schema test |
| 2 | A limit from the authorizer's `limits` is honored for that answer's `ttl` and no longer | `internal/files` test with a stub authorizer and a fake clock |
| 3 | A write exactly at that limit is admitted and the next byte over is refused `413` with used and limit in the developer detail | store-tier test against Postgres |
| 4 | A delete on a space over the answer's limit is admitted | the same |
| 5 | A versioned overwrite is charged the full new size and a non-versioned one the difference | `internal/files` test |
| 6 | A ledger read or write that fails refuses the write with `storage_unavailable` and leaves neither a row nor a charge | `TestUsageFailsClosed`, with a failing stub |
| 7 | An open upload session's declared bytes count against the space, and completing, aborting, and reaping each leave the ledger equal to a fresh recomputation | `TestOpenSessionsCount`, a store-tier test with [007-uploads](.archive/007-uploads.md) |
| 8 | Every action a handler appends is in the closed table, and no handler appends an action outside it | a test that walks the append sites against `internal/events`'s table |
| 9 | A walk of the tail from any cursor, begun after a concurrent write burst has committed, reads every row of the burst once | store-tier test |
| 10 | An `event.read` answer carrying a `filter` narrows the page, and no handler scopes by a claim | `TestEventFilter`, plus [017-conformance-suite](.archive/017-conformance-suite.md)'s row with a recording authorizer |
| 11 | A put that fails after the bucket write leaves bytes with no row, and pass 1 reaps them after the grace window and not before | the fault test [001-architecture](.archive/001-architecture.md) criterion 5 names, run against MinIO |
| 12 | A delete that fails after the row is gone leaves no visible object, and pass 1 reaps the bytes | criterion 6 of the same |
| 13 | An incomplete multipart's key is never reaped while its session row lives | store-tier test against MinIO |
| 14 | A row whose key the bucket does not hold is reported and not deleted | `internal/reaper` test |
| 15 | Retired 2026-10-12 by [028-one-tree](.archive/028-one-tree.md) with pass 3. It read: an expired lease is cleared and its attachment marked reaped | none |
| 16 | Trash past `ARCA_TRASH_RETENTION` is purged from both stores, lowers the ledger, and appears as `purge` events. The tombstone half is retired with pass 6 | e2e |
| 16b | A star whose target was purged is deleted by pass 8, and a star on a trashed but restorable target is kept | store-tier test with [005-files](.archive/005-files.md) |
| 17 | A ledger row altered by hand is corrected by pass 10 and reported as a finding, and a healthy run corrects nothing | `TestLedgerReconciles` in `internal/reaper`, against Postgres |
| 18 | Every pass is idempotent, and two reapers running together produce the same end state as one | a test that runs the sequence twice and concurrently |
| 19 | `-dry-run` changes nothing in either store, and reports the same findings for every pass. The exception this row named, pass 3, is retired | `TestDryRunReportsWhatARunWouldChange` in `internal/reaper`, one fixture run dry and live with the found counts held equal |
| 20 | `ARCA_REAP_INTERVAL` of `0` leaves `serve` with no reaper loop, and `arcad reap -once` runs one sequence and exits 0 | `cmd/arcad` test |
| 21 | Every queued object ends public when a live, public path names it and private otherwise, whatever write, restore or link lands while it is settled; a refused bucket call keeps it queued, and a run after the last finds nothing | store-tier tests against Postgres |
| 22 | With `ARCA_PRUNE_VERSIONS` on, a path keeps its ten newest versions and none superseded more than thirty days ago, whatever write, restore or delete of the path lands meanwhile; usage falls by what went, and an object a row still names keeps its bytes. Off, the same versions are counted and both stores stay as they are | store-tier tests against Postgres |


## Outcome

**Amended 2026-12-22.** Pass 12 joined the table with the setting
`ARCA_PRUNE_VERSIONS`, off by default, so the reconciler runs ten passes and
the finding `version_pruned` has a pass that reports it. Criterion 22 is
proved in `internal/reaper` by `TestStoreTheNewestTenVersionsAreKept`,
`TestStoreAVersionIsKeptThirtyDays`,
`TestStoreBothHalvesOfTheRuleTogether`,
`TestStoreBytesALiveFileNamesOutliveTheirVersion`,
`TestStoreTheLimitDeletesNothingWhileItIsOff`,
`TestStoreTheRunWaitsForARestore`, `TestStoreARestoreWaitsForTheRun`,
`TestStoreTheRunWaitsForADeleteOfAVersion`,
`TestStoreTwoRunsPruneAVersionOnce` and
`TestStoreARunTakesTheVersionsSupersededLongestAgo`.

**Amended 2026-12-22.** Pass 11 and its finding `unsettled_mark` joined the
table, with migration `0007_unsettled_marks.up.sql`, which made
nine passes. Criterion 21 is proved by `TestStoreTheQueueSettlesEveryMark`,
`TestStoreAnObjectInTheTrashWaitsForItsPath`,
`TestStoreALinkWaitsForTheObjectBeingSettled`,
`TestStoreTheRunWaitsForALinkBeingMadeOrTakenBack`,
`TestStoreAnObjectBeingRestoredIsLeftForTheNextRun`,
`TestStoreTwoRunsShareTheQueue`,
`TestStoreARefusedMarkStaysQueued` and
`TestStoreADryRunLeavesTheQueue` in `internal/reaper`, and by
`TestStoreTheQueueHoldsEveryObjectARowNames` in `internal/store` for the
migration.

**Amended 2026-10-12 by [028-one-tree](.archive/028-one-tree.md).** The event table is nine
actions and the reconciler runs eight passes: 3 and 6 are retired and
their numbers kept unused, the finding kinds `workspace_purged`,
`file_purged` and `lease_expired` are gone, and `arcad reap` runs every
pass a replica runs. `internal/reaper` `TestThePassesAreTheTableOfSpec010`
holds the reconciler's passes to the table above. The tail honors an
answer's `limits.omit`. The text below this paragraph and the Current
state section are the record of 2026-09-19 and name what was built then.

Complete on 2026-09-19. Three jobs in two packages. `internal/events` holds
the ledger, the closed action table, the append and the cursor tail;
`internal/reaper` holds the reconciler with its ten passes, its findings
table and its seams; `arcad` carries the `reap` subcommand and the in-serve
loop. Migration `0005_usage_events.up.sql` creates `space_usage` and
`events`, and no table holds a limit: Arca counts and reports, and whether a
space may grow is the platform's decision, carried in the authorizer's
answer.

Two criteria closed after the first verification pass. Criterion 7's
recomputation summed two tables when [007-uploads](.archive/007-uploads.md)' did not exist; it
exists, and the statement now sums three. That mattered beyond a number: an
upload session is charged its declared bytes the moment it opens, the reaper
writes a recomputation over the counter, and a sum that missed the third
table would have erased every open session's charge once per reap interval.
Criterion 19 was written as an absolute and the tree could not keep it for
pass 3, whose sweep belongs to [009-workspaces](.archive/009-workspaces.md) and issues nothing but
writes; the criterion now says what the implementation does and names the
one pass that under-reports, and closing that is a counting half in that
package.

Where each criterion is proved:

| # | Proved by |
|---|---|
| 1 | `TestTheAnswersLimitIsReadOffTheAnswerAndNowhereElse` and `TestChargeHonorsTheLimitTheAnswerCarried`; `0005_usage_events.up.sql` holds no limit column |
| 2 | `TestTheLimitLivesAsLongAsTheAnswerAndNoLonger`, the shared client over a stub authorizer on a clock the test moves |
| 3 | `TestStoreUsageAdmitsTheLimitAndRefusesTheByteAfterIt` against Postgres, with the used and limit figures in the refusal; the `413` rendering is [005-files](.archive/005-files.md)' |
| 4 | the same test's release arm, on a space already over the answer's limit |
| 5 | `TestAWriteKeepsNoVersionWhenTheAnswerSaysSo` in `internal/files`, over both kinds of overwrite |
| 6 | `TestUsageFailsClosed` at the seam and `TestStoreUsageFailsClosed` against Postgres, where the refused charge rolls back with the row |
| 7 | `TestStoreRecomputeCountsAnOpenSessionsDeclaredBytes` at the store tier for the three-table sum, and the unit tier of `internal/uploads` for the three transitions: `TestASessionOpensUploadsAndCompletes` for the charge at the open and the settle on the assembled size, its abort cases for the release, and `TestAnExpiredSessionIsSweptWithItsPartsAndItsCharge` for pass 4 |
| 8 | `TestEveryAppendedActionIsInTheTable`, which walks every Go file of the tree for an action built out of a literal |
| 9 | `TestStoreTheTailIsGaplessAcrossABurst`, eight writers and a keyset walk that reads each row once |
| 10 | `TestEventFilter` and `TestTheEventTailAnswersThroughTheFrame` over the registered route |
| 11 | `TestStoreAPutThatFailedAfterTheBucketWriteIsReapedAfterTheWindow` against MinIO |
| 12 | `TestStoreADeleteThatFailedAfterTheRowIsReaped` |
| 13 | `TestObjectReferencedNamesEveryTableThatHoldsAnObjectID`, which reads the embedded schema for every table carrying an `object_id` and holds the statement to that list |
| 14 | `TestPassTwoReportsARowWithoutItsBytesAndDeletesNothing` and `TestStoreARowWithoutItsBytesIsReportedAndKept` |
| 15 | pass 3 as a `Pass` the reconciler is given, bound in `cmd/arcad` to [009-workspaces](.archive/009-workspaces.md)' `Service.ExpireLeases`, with a unit test on a fake here and the expiry itself tested in that package |
| 16 | `TestStoreTrashPastItsRetentionLeavesBothStores` for the trash, and `TestPassFiveTakesTheHistoryWithThePath` for the versions of a purged path; pass 6 for the tombstone, with `TestATombstonePastTheWindowTakesItsSubtreeItsBytesAndItsRow` in [009-workspaces](.archive/009-workspaces.md)' package and `TestStoreDroppingASubtreeTakesTheTrashAndTheHistoryWithIt` against Postgres |
| 16b | `TestPassEightDropsAStarWhoseTargetIsGoneAndKeepsOneOnATrashedTarget` |
| 17 | `TestStoreLedgerReconciles` against Postgres, with the healthy run correcting nothing |
| 18 | `TestARunTwiceLeavesWhatOneRunLeft` and the settled sweep of the store tier |
| 19 | `TestDryRunReportsWhatARunWouldChange`, one fixture run dry and live with the found counts held equal, over every pass whose statements this package owns |
| 20 | `TestServeSaysWhetherThisReplicaReconciles` and `TestE2EReapRunsOneSequenceAndExits` |

Three provers are not the artifact the criteria table named, and each
substitution is deliberate. Criterion 7 named `TestOpenSessionsCount`; no
test shipped under that name, and the claim is split across the two tiers
above because the three-table sum is a claim about one SQL statement and the
three transitions are claims about the arithmetic, which a fake ledger
answers and Postgres need not. Criterion 17 named `TestLedgerReconciles`,
which is `TestStoreLedgerReconciles` at the store tier. Criterion 3's `413`
is [005-files](.archive/005-files.md)' rendering of the refusal this package raises, so the
figures are held here and the status there.

The store tier runs green with `make test-store` and the e2e tier with
`make test-e2e`.
