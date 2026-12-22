# Changelog

What changed for whoever stores an object, runs `arcad`, or builds on the
packages, one section per release. A `v*` tag without a section here is
refused before it is pushed.

## Unreleased

## v0.15.0 - 2026-12-22

### Added

- **An installation can limit how many old versions it keeps.** With
  `ARCA_PRUNE_VERSIONS=true` the reconciler keeps the 10 newest versions of
  each path and none replaced more than 30 days ago. It deletes the others for
  good and gives their bytes back to the space. The setting is off by default,
  and until you turn it on nothing is deleted: each run only counts what the
  limit would delete. [Limiting old
  versions](docs/operations.md#limiting-old-versions) says what to read first.

### Fixed

- **A version deleted while it is being read answers `404`.** The read had
  answered `500` when the version went between its two halves.

## v0.14.3 - 2026-12-22

### Fixed

- **The public mark of older content is settled with its link.** Since v0.14.2
  the bucket's public mark follows the content a public file holds. That now
  covers content stored before v0.14.2 too. Migration `0007_unsettled_marks`
  queues every stored object, and the reconciler works through 500 on each run
  in the background. The line that ends a run says how many are left, as
  [Running the reconciler on its own](docs/operations.md#running-the-reconciler-on-its-own)
  explains.

## v0.14.2 - 2026-12-22

### Added

- **`object.CheckPath` says whether a path has the shape Arca stores.** It is
  the check the server runs, so a client can run it before it sends one.

### Fixed

- **An upload that is closed twice gives its bytes back to the space once.**
  Two aborts at the same moment, or an abort while the session expired, had
  each taken the declared size off what the space is charged.

- **An upload completes once.** A completion sent again while the first was
  still running could remove the content the first had stored, or charge the
  space a second time. The second now answers 404, or 412 when its
  precondition no longer holds, and changes nothing.

- **A write keeps its content when the database's answer is lost.** When the
  connection dropped as a write or a copy was recorded, the file could be
  listed while its content was already removed. The content now stays, and
  what no file names is collected by the reaper a day later.

- **A public link serves the content its file holds now, and only that.** When
  a public file is overwritten or an earlier version is restored, the new
  content becomes readable without a token and the content it replaced stops
  being so. Revoking the last public link leaves nothing of the file public.

- **Restoring a version and deleting it at the same moment keeps the file
  readable.** One of the two now wins: the restore keeps the content and the
  delete answers 404, or the version is gone and the restore answers 404.

- **Two first writes of one path keep both contents.** When two clients
  created the same file at the same moment, both read 201 and the first one's
  content was not listed as a version. The second now reads 200, and the
  first content is version 1.

- **A file that leaves the trash at the end of its retention takes its
  versions with it.** They had stayed in storage and on the space's usage with
  no route left to read or delete them, unlike those of a file deleted
  permanently.

- **What was shared on a file goes when the file is gone for good.** A
  permanent delete, an emptied trash, and the end of the trash retention now
  remove the grants and links on the file's own path, as a permanent folder
  delete already did. A file in the trash keeps them until then, and a share
  on a folder that still holds files stays.

- **`arcad reap -once` removes orphaned content.** It only ever reported it,
  because the age of an orphan was counted from the first run of the same
  process that saw it. The age is now the time the bucket recorded for the
  write, so any run removes what is older than 24 hours. After you restore an
  older database, copy out newer content before the reconciler runs, as
  [Rolling back](docs/operations.md#rolling-back) says.

- **A public link whose request was cut off is taken back.** When the client
  disconnected while the link was being made, a link stayed listed that nobody
  had received. When it disconnected during a revoke, the file could answer
  differently from what the link said.

- **The event listing follows a label filter in the authorizer's answer.** A
  space carries no label, so an answer that filters by one now returns an
  empty page, as every other listing already did.

- **Deleting a space also discards an upload that opened while the deletion
  ran.** Its parts had stayed in the bucket, where no later run could find
  them.

- **`ARCA_MAX_UPLOAD_BYTES` holds for the object an upload assembles.** A
  completion above it answers `413 object_too_large`, and its content is
  removed and not charged.

## v0.14.1 - 2026-12-11

### Changed

- Built with Go 1.27.5 and `golang.org/x/net` v0.64.0, which fix GO-2026-7037,
  GO-2026-7038, GO-2026-7039, GO-2026-7049, GO-2026-7051, and GO-2026-7052.

## v0.14.0 - 2026-11-16

### Changed

- **A grant and a file now refuse any step their lifecycle does not have.**
  A grant goes from active to revoked and no further, and a file goes from
  live to the trash, back from the trash, or out for good, and never returns
  once it is gone. Every write checks the state the record is in as it
  writes, so two requests that race on one record cannot leave it somewhere
  neither meant. The lifecycles are checked by proofs and model checks that
  run with the tests.

### Fixed

- **Revoking a grant that is already revoked no longer records a second
  revoke.** The answer is still a success, but the ledger holds one
  `share_revoked` entry per grant, including when two revokes arrive at the
  same moment.

## v0.13.2 - 2026-11-15

- **v0.13.0 is published with this release.** The release of v0.13.1 also
  stopped before publishing: its conformance run could not load the image
  into the test cluster on GitHub's new Ubuntu 26.04 runner, so that job now
  runs on Ubuntu 24.04. Nothing else changed; the notes for v0.13.0 below
  apply.

## v0.13.1 - 2026-11-15

- **v0.13.0 is published with this release.** Its own release stopped before
  publishing, because the shared release pipeline wrongly refused the version
  its image reported. Nothing else changed; the notes for v0.13.0 below apply.

## v0.13.0 - 2026-11-15

### Changed

- Built with Go 1.27.4, which fixes GO-2026-6859.

### Fixed

- **A file whose public link expired stops being public.** The link
  stopped working at its expiry, but the bucket kept serving the file to
  anyone with its address. The reconciler now makes the file private on
  its next run after the last public link on it expires, and while the
  bucket refuses it keeps the file on its list for the next run.

- **A public link the bucket will not mark leaves nothing behind.** The
  create still answers `503 storage_unavailable`, and now takes back the
  link and the file's public mark, so other reads of the file answer as
  before and the same request can be retried. A revoke the bucket will
  not apply keeps the file marked public, as the bucket still has it,
  until the retry.

- **Revoking one of two public links on a file keeps the file public.**
  The file stays public until the last public link on it is revoked, so
  the other links read as before. Before, the first revoke made the file
  private while another public link still stood.

- **A public link can be made on a bucket with no per-object public
  setting,** such as the MinIO that `make run` starts. The file is then
  read through Arca's redirects, and the bucket's own policy decides
  whether anyone can read it directly.

## v0.12.2 - 2026-11-05

### Fixed

- **A list filter that names a label returns no space.** Arca writes no
  label on a space, and the filter was ignored, so the page was wider than
  the authorizer allowed.

- **An IPv4-mapped client address is told as plain IPv4,** in the peer
  address and in a forwarded entry alike.

- **A request id with a space is replaced,** so it no longer splits a log
  line.

- **A replica that starts while another runs the migrations waits up to 5
  minutes for them,** and `pool_*` parameters of the database URL no
  longer reach Postgres.

## v0.12.1 - 2026-11-05

### Changed

- **A release deploys through the shared image-deploy stage.** The deploy job
  of the release workflow now calls latere-ai/ci's `image-deploy.yml`: it pins
  `arcad` by digest in `deploy/prod`, applies the overlay, waits for `arcad`
  and `arcad-reaper` to roll, and runs the smoke again until the live service
  serves the tag. Nothing changes for an installation that deploys from its
  own tooling.

## v0.12.0 - 2026-11-04

### Added

- **`arcad` can serve through a transaction pooler.** Set `ARCA_DB_POOL_URL`
  to the connection string of a PgBouncer in transaction mode in front of
  your Postgres, and `arcad serve` and `arcad reap` open their connections
  there, so every replica shares the pooler's connections instead of holding
  its own. Unset, nothing changes: both use `ARCA_DB_URL`. `arcad migrate`
  always uses `ARCA_DB_URL`, because a migration needs a direct connection.
  A value that does not begin with `postgres://` or `postgresql://` is
  refused at start-up. The shipped Deployments read the optional key
  `ARCA_DATABASE_POOL_URL` of the `arcad-database` Secret, so an installation
  whose Secret does not have it serves over the direct endpoint as before.

## v0.11.0 - 2026-11-04

### Added

- **An administrator can delete a whole space.** `DELETE
  /v1/admin/spaces/{owner}` removes everything the owner's space holds:
  files and every version, the trash, stars, grants and links on the space,
  the stars and grants the owner held on other spaces, open uploads, the
  usage ledger, the log and the owner's directory entry. The answer counts
  each kind, a repeat answers zero counts, and the bytes go only when no
  remaining row names the object. The route asks a new action,
  `space.delete`, in the `Space` kind, so an authorizer can allow account
  closure without allowing `space.admin`'s overview and restore. The
  deletion leaves one `space_delete` event with the counts and no path.
  The action vocabulary is now sixteen actions and the event vocabulary ten;
  an authorizer that lists its actions adds `space.delete`.

## v0.10.4 - 2026-11-04

### Changed

- **The production overlay runs the reconciler as its own single replica.**
  `deploy/prod` sets `arcad-reaper` to one replica and the API replicas'
  `ARCA_REAP_INTERVAL` to 0, so the sweep runs once and the API replicas
  scale on requests alone.
- **Releases are built, signed and published by the shared release stages
  in latere-ai/ci.** The signatures on both images and on `checksums.txt`
  now name those stages, run for this repository, and the signature over
  `checksums.txt` is `checksums.txt.sigstore.json` in place of
  `checksums.txt.cosign.bundle`. docs/operations.md gives the commands that
  check a release, and the ones for releases up to v0.10.3; the release
  workflow runs the checks against every release it publishes.
- **A release carries one SPDX document per image and none for the module
  graph.** `sbom-module.spdx.json` is no longer published; the document of
  the `arcad` image lists the modules compiled into the binary.
  `checksums.txt` now covers the SPDX documents as well as the archives.
- **The images get the release tag only when the release is published,**
  after the conformance run and the deploy pass, so a release that stops
  on the way leaves no image under its tag. Latere's own deploy runs
  `arcad` by the digest the release built.
- **A tag is released only from a commit on `main` whose verify run
  passed,** and only once the `arcad` image reports the tag's version.
- **A fork moves its image namespace with the repository variable
  `RELEASE_IMAGE_NAMESPACE`,** a namespace under `ghcr.io`, in place of
  `ARCA_RELEASE_IMAGE_NAMESPACE`, which named the registry as well. An
  owner whose login carries capitals no longer has to set it: the
  namespace is lowered.

## v0.10.3 - 2026-10-30

### Fixed

- **A delete holds to `If-Match` and `If-None-Match`.** A `DELETE` whose
  `If-Match` names a checksum the object no longer carries, because
  something wrote it since, is now `412 precondition_failed` and the object
  stays, as a refused write does. Before, the object was deleted whatever
  its version. `If-None-Match` refuses a delete of what it names, and
  `If-Match: *` deletes whatever is there. `?version=N` compares the headers
  with that version's checksum, and a folder delete with either header is
  `400 invalid_field`, since a folder has no checksum.

## v0.10.2 - 2026-10-21

### Fixed

- **Built with Go 1.27.3,** which fixes GO-2026-6809, a flaw in the
  standard library's certificate verification that this code can reach.

## v0.10.1 - 2026-10-20

### Added

- **The Go runtime's metrics are exported with the rest of the
  telemetry.** With `OTEL_EXPORTER_OTLP_ENDPOINT` set, the server also
  sends memory, goroutine, GOGC, GOMAXPROCS and scheduling-latency metrics,
  as `go.memory.*`, `go.goroutine.count`, `go.config.gogc`,
  `go.processor.limit` and `go.schedule.duration`, through
  `latere.ai/x/pkg` v0.106.0.

## v0.10.0 - 2026-10-19

### Added

- **An authorizer question names everyone who holds a share on the
  file.** Every `File` and `Upload` question about a path in a space
  that is not the caller's own now carries `grants`, each subject that
  holds a share on the path with the highest permission it holds there,
  as `[{"subject": "...", "permission": "read"}]` sorted by subject, and
  an empty list when nobody does. On a move or a copy a subject is
  listed only when it holds a share on both paths, with the lower of the
  two. An endpoint that decides a question as somebody other than the
  caller, such as an agent's request decided as the person it acts for,
  reads that person's permission here; `grant`, the caller's own, is
  unchanged. The list holds at most 64 entries and 16 KiB of subjects
  and permissions, the first by subject, and a longer one is cut there
  and marked `"grants_truncated": true`, so an endpoint that does not
  find its subject in a cut list refuses.
  The question about the caller's own space and an anonymous one carry
  neither. An endpoint that does not read the two members answers as
  before. A question that carries them costs one more read of the
  shares table, and a table that cannot answer it is
  `authorizer_unavailable`, as for `grant`. In Go,
  `authorizer.File.Grants`, `authorizer.Upload.Grants`,
  `authorizer.Holder`, `authorizer.MaxGrants` and
  `authorizer.MaxGrantsBytes` name them.

### Changed

- **A share's grantee is at most 512 bytes.** `POST /v1/shares` refuses
  a longer `grantee` with `400` `invalid_field`, so no share can make
  the questions about its path too large for an authorizer to read.

## v0.9.2 - 2026-10-19

### Security

- **A public object is read on a site apart from the platform's.** An
  owner's read of a public object redirects to `ARCA_PUBLIC_CDN_URL`,
  whose host answers the object under the type it was written with, so a
  page someone stored runs there. The production overlay's base was on the
  origin's registrable domain, where such a page is same-site with the
  console and sign-in: `SameSite` cookies do not keep it out, and it can
  set cookies for the whole domain. The base is now a host on a
  registrable domain of its own, in front of the same CDN, so a key reads
  the same object there and an address already handed out on the old
  host keeps working. A deploy test fails the overlay when the base and
  `ARCA_PUBLIC_URL` share a registrable domain, and the configuration
  reference says to keep the base apart from the installation's own site.

## v0.9.1 - 2026-10-18

### Fixed

- **A release is published again after the previous release's suite
  passes.** The previous release's suite runs right after this release's
  against the same installation and as the same callers, and the two
  together sent more requests than one caller may send in a minute, so
  the v0.9.0 release stopped on `429` answers in that suite: its images
  were built, but nothing was deployed and no GitHub release was
  published. The second suite now starts a minute after the first. This
  release carries v0.9.0's changes, every link read as a download among
  them.

## v0.9.0 - 2026-10-18

### Changed

- **An owner's read is never sniffed, and `?download=1` works at every
  size.** `GET` and `HEAD` of an object answer
  `X-Content-Type-Options: nosniff`. `?download=1` now makes a read at or
  below the inline size an attachment too, where before only the redirect
  carried the name, and on a public object it is presigned rather than
  sent to `ARCA_PUBLIC_CDN_URL`. An owner's read is otherwise unchanged:
  inline, under the type the object was written with.

### Fixed

- **A download's name outside ASCII reaches the browser intact.** The
  presigned URL's disposition was written with Go's quoting, which put
  raw UTF-8 or Go escape sequences in the header. It is now written in
  both of RFC 6266's forms.

### Security

- **A file read through a link is always a download.** Every answer of
  the three link routes, `GET /v1/shares/links/{token}`, its `/meta` and
  its `/files/{path}`, refusals included, carries
  `Content-Disposition: attachment`, `X-Content-Type-Options: nosniff`
  and `Content-Security-Policy: sandbox`, so a browser that opens a link
  saves the file and never renders it as a page of the server's origin.
  The file route names the file, `attachment; filename="..."; filename*=UTF-8''...`,
  with a name outside ASCII carried exactly and no name able to break the
  header. Above the inline size the redirect asks the bucket for the same
  disposition whatever `?download=` says, and a public object read
  through its link is presigned rather than sent to `ARCA_PUBLIC_CDN_URL`,
  whose address cannot ask for one. A page that frames a link's file now
  saves it; an `img` element and `fetch` read it as before.

## v0.8.1 - 2026-10-18

### Fixed

- **A release is published again after the previous release's suite
  passes.** The suite's evidence was written relative to the package's
  directory, where the release job never looked, so the v0.8.0 release
  stopped after its suite passed: its images were built, but nothing was
  deployed and no GitHub release was published. This release carries
  v0.8.0's changes, the folder move among them.

## v0.8.0 - 2026-10-18

### Added

- **A folder is moved in one call.** `POST /v1/files/{owner}/{path}` with
  `{"move_to": "files/...", "recursive": true}` moves every object under
  the folder to the same path below `move_to`, all of them or none, and
  answers the number of files and bytes moved. No bytes are copied and
  the space's usage does not change. Each object keeps its versions, its
  stars and its public link, and a share or a link on the folder or
  inside it moves with the folder, unless the destination already holds
  something the share would then cover, in which case the share stays
  where it was. A trashed object under the folder stays where it was. Any path the move would take that is already held,
  by a live or a trashed object, is `409` `path_taken` and nothing moves;
  a folder of more than 10,000 objects is `422` `too_many_objects`, as
  for a copy. The authorizer is asked `file.write` once, with both
  folders and `recursive: true`, and the event log records one `move`
  with the counts.

### Changed

- **`move_to` with `recursive: true` is a folder move.** It answered
  `400` `invalid_field` before. The `too_many_objects` message now reads
  "The folder holds more objects than one copy or move accepts."
- **The conformance suite moves a folder.** `030/FolderMove` is a new
  case. v0.7.0's suite expects the refusal above in its `028/FolderCopy`
  case, so a run of that suite against this release fails that one
  case; skip it with `Options.Skip`. The release pipeline now runs the
  previous release's suite against each new release and lists every case
  it skips this way, with the reason, in the release notes.

### Fixed

- **A folder copy a few objects past the limit is refused whole.** When
  the authorizer's answer left some destination paths out, a folder just
  over 10,000 objects could copy its first 10,000 and answer as if it
  had copied everything. It is now `422` `too_many_objects`.

## v0.7.0 - 2026-10-18

### Added

- **A folder listing finds files by name and answers the newest ones.**
  `GET /v1/files/{owner}/{path}?list=1&q=plan` answers the files under
  the folder whose name contains `plan`, ignoring case, paged with
  `cursor` and `limit` like any listing. `&recent=1` answers the most
  recently modified files first, at most `limit` of them, in one page;
  with `q` it keeps the names that match. Both take the listing's own
  permission and leave out every folder the authorizer's `limits.omit`
  names. The text is matched literally and is at most 200 bytes; past
  that, or with a `cursor` beside `recent=1`, the answer is `400`.
  Letters outside ASCII match their other case when the database was
  created with a UTF-8 locale, as the official Postgres image creates it.

## v0.6.0 - 2026-10-17

### Added

- **`ARCA_TRUSTED_PROXIES` names the proxies in front of the server.**
  A comma separated list of CIDR ranges, such as an ingress's pod range.
  When a request comes from inside one, the client address is the last
  `X-Forwarded-For` entry outside every range, and that address is what
  the per-address limit counts and what the authorizer is told as
  `request.ip`. Unset, no forwarded header is read, as before.

### Fixed

- **An oversized `PUT` names the upload route under the installation's
  base.** The `object_too_large` detail said `POST /v1/uploads` whatever
  `ARCA_BASE_PATH` was; it now names the route the installation serves,
  such as `POST /v1/storage/uploads`.

## v0.5.0 - 2026-10-13

### Added

- **A folder is deleted or copied in one call.**
  `DELETE /v1/files/{owner}/{path}?recursive=1` trashes everything under
  the folder, and `&permanent=1` removes it with its versions.
  `POST /v1/files/{owner}/{path}` with `{"copy_to": "files/...",
  "recursive": true}` copies the folder on the server and answers the
  number of files and bytes copied; a folder of more than 10,000 objects
  is `422` `too_many_objects`.
- **An authorizer's answer can turn versions and the trash off, and leave
  folders out of a listing.** `limits.versions: false` on a write keeps no
  version of what it replaces, `limits.trash: false` on a delete makes it
  permanent, and `limits.omit`, a list of folder paths, leaves those
  folders out of every answer that lists or counts: folder listings,
  downloads of a folder, the trash, the stars, the event log, the share
  and link lists, and a folder delete or copy. A space's usage stays the
  whole space's.

### Removed

- **Breaking: a space is one tree under `files/`.** The `/v1/workspaces` routes, the
  `workspace.*` actions, the `Workspace` kind, the `workspaces` plane, the
  `attach`, `release` and `sync` events, the reaper's lease passes, the
  lease metrics and the codes `slug_taken`, `writer_held`,
  `lease_not_held`, `manifest_incomplete` and `attachment_gone` are
  removed. Migration `0006_one_tree` moves each workspace's objects, with
  their versions, stars, grants and links, to `files/workspaces/<slug>/`
  in the same space, and drops the two workspace tables. It runs forward
  only. A `/v1/workspaces` route now answers `404` `not_found`, and a path
  under `workspaces/` answers `400` `unknown_plane`.

### Fixed

- A grant id that is not an identifier answers `404`, not `500`.

## v0.4.2 - 2026-10-12

### Fixed

- A release deploys arcad and the reaper at its own tag. The apply took the tag `deploy/prod` names as committed, which rolled arcad to it for a moment before the release's tag replaced it, and left the reaper, which runs the same image, on the committed tag. `deploy/prod` now names v0.4.1, the running release.

### Security

- A question that names a source beside its path, a move or a copy, is decided on the grant the caller holds on both paths, the lower of the two.
- Built with Go 1.27.2 and golang.org/x/net v0.60.0, which fix GO-2026-6611, GO-2026-6612, GO-2026-6613 and GO-2026-6617.

## v0.4.1 - 2026-10-02

- **OpenTelemetry Go v1.46.0 and `latere.ai/x/pkg` v0.90.2, past
  GO-2026-6615 and GO-2026-6505.** The OpenTelemetry set is at v1.46.0, with
  the log modules at v0.22.0, the slog bridge at v0.20.1 and otelhttp at
  v0.71.0. `latere.ai/x/pkg` v0.90.2 names the service resource with semantic
  conventions v1.43.0, the schema of this SDK; with an older schema the two
  conflict when merged and `arcad` disables telemetry export at start.

## v0.4.0 - 2026-10-01

- **A request carries one route on its span, its metrics and its log line.**
  `arca_requests_total`, `arca_request_duration_seconds` and the request line
  now name a request refused with a 401 or a 429, and one the router
  redirects to a route, by the route it asked for, as its span already did.
  Those requests were counted under `unmatched` before, so a query that reads
  refusals from `route="unmatched"` now finds them under their routes. A path
  no route serves is still `unmatched` there.

- **A request no route serves carries no `http.route`.** Its span is named by
  its method alone, such as `GET`, and its measurement of
  `http.server.request.duration` has no `http.route`, where both carried
  `unmatched` before. This follows the OpenTelemetry HTTP conventions and
  comes with `latere.ai/x/pkg` v0.87.0.

### Fixed

- **The workspace listings apply the authorizer's filter.**
  `GET /v1/workspaces` and `GET /v1/workspaces/deleted` answer an empty page
  for a space the `workspace.list` answer's filter does not name, as the file
  listing already did. They listed the named space's workspaces whatever the
  filter said.

- **The star listing applies the authorizer's filter.** `GET /v1/stars`
  lists only stars on files of the spaces the `file.list` answer's filter
  names, where it listed the caller's stars in every space. An answer with
  no filter, which is what the built-in owner policy gives, still lists
  them all.

- **A trash restore asks before it reads the path.** `POST /v1/trash/restore`
  asks `file.restore` first, so a caller the space refuses gets the same
  `404` whether the path holds a live object, a trashed one, or nothing. It
  answered `409 path_taken` for a live object before asking. The question
  no longer carries the object's `id` or `size`, because no row has been
  read when it is asked.

## v0.3.0 - 2026-09-27

- **A stopping `arcad` pod keeps its listener open for 5 more seconds.** The
  base Deployment gives the container a `preStop` sleep, so requests an
  ingress controller still sends to a deleted pod's address are served
  rather than refused. The sleep, the drain delay and the shutdown grace
  period fit in the existing 90 second termination grace period. The sleep
  is the kubelet's own action, so the base now needs Kubernetes 1.30 or
  newer.

- **Every request is traced and measured.** `arcad` records each request
  either listener serves as one server span, named by its method and route
  pattern such as `GET /v1/files/{owner}/{path...}`, and as one measurement
  of `http.server.request.duration` with the same `http.route`, exported over
  OTLP beside the traces. A request refused for want of a valid bearer is
  recorded under the route it asked for, a path no route registers under
  `unmatched`, and the probes and the `/metrics` scrape are not recorded.
  Bucket calls are child spans of their request, the request line's
  `trace_id` now names a trace, and responses carry `X-Trace-Id`. A public
  link's token is replaced by `{token}` in the path a span records. An
  installation that exports nothing sees no change.

- **Under the owner policy, a token minted from a service account's key is
  narrowed by the grants it carries,** as a personal access token's already
  was. Such a token is refused, with reason `grant`, any action its grants do
  not name, and one carrying no grant at all is refused everything. This
  comes with `latere.ai/x/pkg` v0.86.0. An installation that sets
  `ARCA_AUTHORIZER_URL` is decided by its endpoint, which applies the same
  rule when it is built on `latere.ai/x/pkg/authz/server`.

- **The local stack and the kind example run MinIO
  `RELEASE.2026-09-25T12-30-31Z`,** which adds the maintained fork's
  security fixes. The conditional writes Arca relies on behave as before.

- **The production overlay no longer admits egress to 40318.** The
  telemetry collector the namespace injects is dialed on that host port,
  but Cilium translates it to the collector Pod's 4318 before policy is
  evaluated, so the base's 4318 rule is what admits the export and a rule
  naming 40318 matched nothing. Exports are unchanged. A test now refuses
  any policy that names the collector's host port.

## v0.2.1 - 2026-09-25

- **The local stack and the kind example run MinIO from the maintained
  fork's images.** `compose.yaml` and `deploy/examples/kind` pin
  `ghcr.io/latere-ai/minio` and `ghcr.io/latere-ai/mc` by tag and digest.
  MinIO's own community images no longer answer anonymous pulls, so the
  kind example of an earlier release stops at MinIO in `ImagePullBackOff`.

## v0.2.0 - 2026-09-20

- **The surface is served under `ARCA_BASE_PATH`, and the production origin
  moves to `/v1/storage`.** The new variable is the base every route is
  registered under. Its default is `/v1`, the root of the version, so a
  self-hosted installation serves exactly what it served before and sets
  nothing. An installation that shares an origin partitioned by capability
  sets the whole base it was given, and `deploy/prod` sets `/v1/storage`
  beside an Ingress that claims that one prefix and forwards it without a
  rewrite. The value begins with a slash, carries no trailing one, and names
  `v1` first, or the start-up fails with the variable named.

  The document the server serves moves with the router: its `paths` carry
  the base and its `servers` keeps naming `ARCA_PUBLIC_URL`, the origin
  root, so `servers` plus `paths` stays the address of a route. The URL a
  minted link answers with carries the base too. The presigned redirect and
  the CDN redirect are unchanged: neither is built on the public URL. The
  probes, `GET /` and `GET /openapi.json` stay at the origin root, where the
  release smoke reads them, and the smoke now reads one prefixed path for a
  401 so a rollout whose image and Ingress disagree fails the release.

  **Breaking at the platform origin only:** `api.latere.ai/v1/files/...` and
  every other flat prefix answer 404 from the ingress after this release,
  and the console and the avatar handler move in the same window. Nothing
  changes for an installation that owns its origin.

- **`ARCA_OIDC_AUDIENCE` is a comma separated list.** A token is accepted
  when its `aud` names any entry, and the first entry is the primary: the
  name the installation answers to and the one the start-up line names. Unset is still `arca` alone and a single value
  behaves as it always did. The production overlay verifies
  `arca,api.latere.ai`, because a platform key and a personal access token
  are addressed to the origin in front of the core rather than to the core.
  No core accepts another core's workload credentials, which is unchanged.

- **`arcad check` names the base path.** The `public-url` line reports the
  origin and the base the server serves under. It reports and does not dial
  it: that requirement passes on an address nothing answers, because the
  command runs beside a replica as often as in front of one.

- **The object move deletes the old keys when it is asked to.**
  `move-objects -delete-sources` runs the move as it always did and then, in
  a pass of its own, deletes each manifest source key whose destination that
  run verified, one key per request. A source whose destination mismatched,
  failed, or is not in the bucket is kept and named, and the run exits 1, so
  no object is left with one copy nobody proved. `-dry-run` names what the
  pass would delete and writes nothing, and `-verify-bytes=false` is refused
  with the flag: a length is not a proof to delete the other copy of an
  object on. Without the flag nothing about the command changes. This is step
  5 of the sunset of spec 019, and `docs/operations.md` carries the command
  line.

## v0.1.8 - 2026-09-20

- **The administration routes answer at the production origin.** The
  overlay's Ingress enumerates the path prefixes Arca claims, because the
  origin is shared and a catch-all would take the whole host, and `/v1/admin`
  was not among them. `GET /v1/admin/overview` and `POST
  /v1/admin/spaces/{owner}/restore` are in the served document and arcad
  served both, so a console that asked the origin for the administration
  screen took a 404 from nginx while every other prefix answered. The
  overlay claims the prefix.

  The list was a second copy of the route table, which is why it drifted.
  `TestProdRoutesEveryPrefixTheDocumentServes` now derives every `/v1`
  namespace from the committed `api/openapi.yaml` and asserts each one is
  routed, so a namespace the server grows fails the tree rather than the
  origin. An installation whose ingress routes `/` needs no change; the
  examples do.

- **Breaking: the connection string is read from `ARCA_DB_URL`.** The
  variable was `ARCA_DATABASE_URL`; every Latere open core with a database
  now reads `<PRODUCT>_DB_URL` for the direct endpoint and
  `<PRODUCT>_DB_POOL_URL` for a transaction pooler in front of it, so arca
  reads `ARCA_DB_URL` and will read `ARCA_DB_POOL_URL` when its serving path
  moves onto a pooler. An installation that sets the old name must set the
  new one before upgrading.

  The key inside the `arcad-database` Secret is unchanged and stays
  `ARCA_DATABASE_URL`: that key is the contract with whoever writes the
  Secret, and the Deployment maps it onto the variable arcad reads. An
  installation that keeps its Secret as it is needs no change there.

## v0.1.7 - 2026-09-19

- **A production replica reaches the decider.** arcad dials platformd's
  internal Service on port 80, and a NetworkPolicy is evaluated after the
  Service's address translation, on the pod's own port, 8081. The base
  admits 80 and the overlay did not admit 8081, so the authorizer probe
  was a dropped packet, the client reported the authorizer unavailable,
  and both replicas of the first production deploy held at 503. The
  overlay admits the pod port, with the test naming why. The platform's
  own policy also had to admit arcad on that port, which is its
  repository's change.

## v0.1.6 - 2026-09-19

- **The conformance suite reaches the bucket from outside the cluster.** A
  read above the inline threshold answers a redirect to a presigned URL and
  a multipart part goes to a presigned PUT, both signed for the bucket
  address the installation was configured with. On the kind stack that is a
  name only the cluster resolves, so a suite run on a CI runner failed
  `005/Bytes` and `007/Complete` on the dial. A presigned URL is signed over
  its host, so rewriting the URL would be refused by the store. The suite
  now takes `-s3-endpoint`, defaulting from `ARCA_TEST_S3_ENDPOINT`, and
  `Options.BucketDial` behind it: the address the bucket is reached at from
  where the suite runs. It dials that address and sends the signed host, so
  the store verifies the signature it made. The e2e tier never met this
  because its store is at one address for both sides.

## v0.1.5 - 2026-09-19

- **The kind stack's arcad becomes ready.** Its overlay gave arcad an
  authorizer URL with a path the stub authorizer never served: the shared
  stub decides at its root, and the e2e harness hands arcad the bare
  listener URL, so the tier that would have caught it never could. Every
  probe met a 404, the client reported the authorizer unavailable, and
  `/readyz` answered 503 for as long as the pod lived with nothing logged.
  Three release runs were lost to it and to a bearer named in two places
  before it. The overlay now gives the root, and a test asks the stub, as
  the binary builds it, the probe question at the overlay's URL with the
  overlay's bearer, so both the path and the bearer are held by execution
  rather than by a second copy of either value.

## v0.1.4 - 2026-09-19

- **A signature that meets a connection reset is retried.** Each signature
  reaches Sigstore's certificate and timestamp authorities over the
  network, and one reset from the timestamp authority failed the whole
  v0.1.3 release after its images were built and pushed. Signing is
  idempotent, so the release signs each artifact up to three times with a
  pause between, and reports a failure only when it survives all three.

## v0.1.3 - 2026-09-19

- **The kind stack's authorizer accepts the bearer arcad sends.** The stub
  authorizer requires a bearer and was started with none named, so it
  expected the package default while the overlay's Secret told arcad to
  send another. Every probe was refused, the client reported the authorizer
  unavailable, `/readyz` answered 503 for as long as the pod lived, and
  nothing logged: the v0.1.2 release run was lost in its conformance job
  exactly so, and the e2e tier never saw it because its harness hands both
  sides one value. The stub now reads the same Secret key arcad reads, a
  test holds the two to one value, and the release's failure dump prints
  `/readyz`'s body, which names the check that failed and would have made
  this a one-minute diagnosis.

## v0.1.2 - 2026-09-19

- **`make run` checks the installation it just started, and prints requests
  that write.** The one command from a clean clone now runs all seven of its
  steps: once the server is ready it runs `arcad check` against it, so the
  first thing a contributor reads is five `ok` lines naming the bucket, the
  database, the issuer, the authorizer and the public URL, and the lines it
  prints next put one object and read it back rather than fetching a probe.
- **A grant on a moved path follows the object.** A move rewrote the file
  row, its history and its bookmarks, and left the share behind. That is
  not only a lost grant: the old path becomes free, and the next object
  written there is covered by a grant its owner gave for something else,
  which hands the grantee an object nobody shared with them. The move's
  transaction now carries the grant too. A grant on an ancestor still
  covers a subtree and still stays where it is.
- **A space's usage counts the sessions it has open.** An upload session
  is charged its declared bytes the moment it opens, so that a caller
  cannot hold a thousand open at once, but the recomputation the reaper
  reconciles against summed only the settled tables. The correction wrote
  the lower number over the live charge, so opening a session and waiting
  one reap interval erased it, and repeating that meant a space was never
  charged for any session. The recomputation reads all three tables.
- **A namespace that instruments every workload in it instruments Arca
  too.** `internal/config` read `ARCA_OTEL_EXPORTER_OTLP_ENDPOINT` and
  nothing else, and an operator that instruments a namespace injects the
  OpenTelemetry standard `OTEL_EXPORTER_OTLP_ENDPOINT` instead. Export did
  happen, because `latere.ai/x/pkg/otel` reads that name off the process
  environment itself, but nothing in this repository said so, no test held
  it, and the criterion of spec 018 stated the opposite, so the one change
  that handed the exporter an endpoint rather than leaking the environment
  would have taken every trace and every log record with it and failed
  nothing. Both names are read now and the prefixed one wins wherever it is
  set, so an installation still points Arca at a collector of its own. The
  shape is checked against the prefixed name alone: an injected value is the
  platform's and the exporter that owns the standard name parses it, and a
  telemetry variable Arca did not ask for is not a reason a replica refuses
  to serve bytes. The collector joins the endpoints whose port every overlay
  must admit, under both names.
- **A route that would take a word out of a space's namespace fails the
  start-up.** Go's router prefers a literal over a wildcard in the same
  position and reports no conflict, so `GET /v1/workspaces/archived`
  registered beside `GET /v1/workspaces/{id}` would have made a workspace
  named `archived` unreachable on the day it was added, and nothing would
  have said so. `arcad` now refuses to start when one route's literal
  segment sits where another route of the same method has a wildcard,
  naming both routes, unless the literal is one of the four the API
  grammar reserves: `materialize`, `links`, `with-me` and `deleted`. An
  installation that registers none of its own routes sees no change.

- **A replica can reach the database it is configured with.** The base
  confines egress and admits 5432, which is where a Postgres an operator
  runs listens. A managed database listens elsewhere: this installation's
  is on 25060, with its connection pool on 25061. A port no policy names
  is a connection dropped rather than refused, so the pool would have
  waited out its own timeout, the database readiness check would have
  failed, and the rollout would have timed out with the image already
  built and signed. The production overlay admits both ports, the way the
  kind overlay admits its own stack's, and a test names the pairing
  because the ports live in a Secret no manifest test can read. The
  telemetry collector is admitted in the same policy and for the same
  reason: the namespace instruments every workload in it and the collector
  is reached on 40318, not on the 4317 and 4318 the base admits, and a
  dropped export fails nothing and says nothing.

- **The production Ingress applies.** `/openapi.json` was routed with
  `pathType: Exact`, and the nginx admission webhook refuses a path
  holding a dot under `Exact` or `Prefix`. It rejects the whole document
  rather than the one rule, so the deploy job's `kubectl apply -k` would
  have failed outright, after the image was built and signed and the
  approval given. The path is `ImplementationSpecific`, which matches the
  same requests here because nothing else on the origin begins with it,
  and the test that reads the smoke's paths now knows the webhook's rule.

- **A public object still redirects to the CDN after the cutover.** The
  production overlay sets `ARCA_PUBLIC_CDN_URL`, which the service it
  replaces served public objects from. An installation that leaves the
  base empty answers the ordinary presigned redirect instead, and nothing
  fails when it does, so every public link that already existed would have
  quietly started resolving somewhere else. The value is not a credential
  and sits beside the origin in the overlay rather than in a Secret; a
  test fails the tree when it is absent.

- A grantee is reachable under an external authorizer. Every question
  about a file, an upload session or a workspace now carries `grant`, the highest live grant
  the caller holds on a prefix of the resource's path, read from Arca's
  own grants table before the question is asked and sent in both modes.
  With `ARCA_AUTHORIZER_URL` set the endpoint saw an owner, a path, a
  plane and a size and could not tell a grantee from a stranger, so every
  read of a shared object was refused and `POST /v1/shares` wrote a row
  no decision consulted. An endpoint consumes it by admitting the actions
  of the rung's ladder: `read` admits `file.read`, `file.list`,
  `workspace.read`, `workspace.list`; `write` adds the writes, including
  the `upload.write` a multipart session asks, so a grantee's large write
  is admitted on the same rung as a small one; `manage` adds the
  `share.*` actions. A question about the caller's own space
  carries no `grant`, because ownership is not a grant. The stub
  authorizer's new `-grants` flag is that row, for a deployment to check
  its own endpoint against.

- An owner can read their own usage. A listing of a plane root, `GET
  /v1/files/{owner}/files?list=1` or the same for `workspaces`, now
  carries `space` beside `entries`: `{"bytes": N, "files": N}`, the bytes
  the usage ledger counts and the live paths of the space, trash
  excluded. It was only on `GET /v1/admin/overview` before, which takes
  `space.admin`, so a console could not show a person what they hold
  without an administrator's credential. There is no new route and no new
  action: the question is the `file.list` the listing already asks. A
  listing below a plane root carries no `space`.

- **The production overlay routes everything the release smoke reads.**
  The Ingress claimed `/readyz` and `/version` at the origin, and the
  smoke the deploy job runs after the rollout asks for `/livez` and
  `/openapi.json` as well, so a deploy would have taken a 404 at the
  origin after a rollout that worked, failed the job and skipped the
  publish. Both paths are routed. The test behind it no longer keeps its
  own copy of the list: it reads the paths out of `tools/smoke/release.sh`,
  which is how the two drifted apart, so a path the script grows is a red
  tree rather than a spent tag.

- **The kind stack comes up.** `deploy/examples/kind` reaches its stub
  issuer on 8081, its stub authorizer on 8082 and MinIO on 9000, and the
  base's egress policy admits 53, 80, 443, 5432 and the two OTLP ports
  and nothing else. The default CNI of a kind cluster enforces
  NetworkPolicy, which the overlay and `docs/operations.md` both said it
  does not, so every connection `arcad` opened to its issuer was dropped
  and the replica crash-looped against a stub that was up and answering.
  The overlay now carries the egress its own dependencies need, and a
  test reads the ports each overlay is configured to dial out of its own
  manifests and fails when no policy admits one. Point an installation at
  a bucket, an issuer or an authorizer on a port other than 443 or 80 and
  you must admit that port yourself; `docs/operations.md` says how.
- **An issuer that is not up yet no longer crash-loops a replica.** The
  discovery every issuer is warmed with at start is best-effort: a warm
  that fails writes one line naming `ARCA_OIDC_ISSUERS`, the process
  serves, the new `issuers` readiness check holds the replica out of
  rotation, and a retry from one second doubling to thirty brings it in
  as soon as the issuer answers. A request that arrives before the retry
  pays for the discovery itself. An installation's start no longer
  depends on the order its issuer and its API come up in, and a transient
  issuer outage no longer restarts the pod.

## v0.1.1 - 2026-09-19

`v0.1.0` was tagged with every note below it and failed in its build job
before any image was pushed; this tag carries the same service with the
two release files fixed. Its own run then failed in conformance, where the
kind stack's `arcad` crash-looped against a NetworkPolicy the overlay did
not carry, so the release did not publish either. v0.1.2 is the first tag
with a published release, and it carries everything below.

- The release image reads its platform. `Dockerfile.ci` declared the two
  platform arguments before the runtime stage's `FROM`, where an argument
  is in scope for `FROM` lines only, so the stage's `COPY` read them empty
  and the build looked for a binary at `bin/_/arcad`. The arguments are
  declared inside the stage, and a test reads where they are declared.
- The stubs image exists. `Dockerfile.stubs`, which the pipeline builds
  and the kind example and the conformance job run, compiles the stub
  issuer and the stub authorizer onto the same static runtime with their
  own ports and entrypoint. A test holds the file to what the workflow
  builds.

- `tools/migrate-drive`, the row copy of spec 019: it reads the
  predecessor's database, rewrites every owner to a subject, drops what
  did not arrive and counts each dropped row, writes one transaction per
  table, refuses a target that already holds rows, and verifies counts
  and a sample of checksums. Building it found that the predecessor's
  bucket keys hold no object id, so the bytes need a move the cutover
  has yet to plan; the spec records the finding and the tool mints a
  fresh id per key and says so.

Everything `v0.1.0`'s section says applies to this tag.

## v0.1.0 - 2026-09-19

Arca's first release is the storage service Drive was, moved into an
open core and simplified on the way: files, uploads, shares and links,
workspaces, an event log, a reaper, and the identity, API, tiers, threat
model, release, conformance and observability every core of the family
carries. Nothing here is deployed by the tag on its own; the deploy job
waits on the operator's variable and their approval.

- **Storage for people, agents and sandboxes.** A space per principal,
  addressed by the subject the token identifies. Two planes inside it:
  `files/` with versions, trash, restore and stars, and `workspaces/`
  with a writer lease a sandbox attaches to, materializes and syncs
  back. Bytes go to any S3 compatible bucket first and metadata to
  Postgres second, and a failure between the two leaves an invisible
  object the reaper removes, never a visible lie. Reads above the inline
  size redirect to a presigned URL; uploads above it go to the bucket in
  parts the client sends directly.
- **Shares and public links.** A grant on a subtree at read, write or
  manage; what a caller sees shared with them; a public link whose token
  resolves before any question is asked, and whose refusal names no
  token. The three link routes are the only routes outside the verifier.
- **Verify and ask.** Every `/v1` request carries a token from an OIDC
  issuer you list; Arca calls the issuer for its key set and nothing
  else. Whether the caller may act is a question to an authorizer you
  write, twenty-three actions over seven kinds, or the built-in owner
  policy: an owner acts on its own space, a grantee within its grant, an
  administrator on every space, and `space.admin` is the administrator's
  alone. A personal key narrowed by grants reaches only what its grants
  name. A deny at lookup answers exactly as a missing object.
- **Usage, not quota.** Bytes per space are counted in the write's own
  transaction and answered on the administrator's overview and to the
  authorizer; when the authorizer's answer carries a byte limit, a write
  past it is refused. Arca stores no limit of its own.
- **Events and the reaper.** Every change is an event a consumer tails
  by cursor. Ten reconciliation passes run inside `serve` and as
  `arcad reap`: orphan bytes and orphan rows, expired leases, upload
  sessions and links, trash and tombstones past retention, and a ledger
  check that corrects the usage counter when it drifts.
- **Operating it.** `arcad migrate` applies the forward-only schema,
  `arcad check` answers one line per requirement of an installation and
  exits non-zero on any failure, `/metrics` on the internal listener
  serves one registry whose table and thirteen alert rules are held equal
  to the manifest, and traces and logs leave over OTLP when an endpoint
  is set. `deploy/` holds a kustomize base, a bootstrap directory and
  overlays for kind, AWS and DigitalOcean; `docs/install.md` walks from
  an empty cluster to a serving installation.
- **Proving it.** `test/conformance` is an importable suite a consumer or
  another implementation runs against any base URL; the release
  pipeline runs it against the published image on a real cluster before
  the release is published. The gate holds every package at ninety
  percent, the store and end-to-end tiers run against MinIO and
  Postgres, and every artifact is signed keyless with an SPDX bill of
  materials and a provenance attestation.
- **What did not arrive from Drive, by decision:** a stored quota,
  outbound webhooks, provenance zones, the repos plane, a memory plane
  of its own, per-space administrator listings and an audit table,
  share approvals, agent visibility, grants to roles, teams or email
  addresses, and every reading of a token's claims for meaning. Spec 019
  records each with the reason and where the need is met.
- **Bugs fixed on the way, each under a test that fails without the
  fix:** the reference check that decided whether bytes may be deleted
  did not count upload sessions; a refused sync had already destroyed
  the subtree; the sync deleted bytes under a recomputed key and never
  the stored one, with no reference check; the reaper's dry run
  under-reported and one failed pass stopped the rest; the usage check
  admitted a write when its query failed; a share listing answered every
  link token to any caller who could list; a public grant admitted any
  authenticated caller; eight lookup refusals leaked the authorizer's
  reason where an absence gives a fixed sentence; `If-None-Match`
  admitted a matching write; the `?limit=` clamp was silent; a
  deadline was answered at a finer precision than it was stored; a
  fixed probe key would have failed every second `check`; and the kind
  example minted tokens under an issuer the server did not list.
