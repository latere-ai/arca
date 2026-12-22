// SPDX-FileCopyrightText: 2026 Latere AI
// SPDX-License-Identifier: MIT

// Command arcad is the Arca server: durable storage for people, agents,
// and sandboxes over an S3 compatible bucket and a Postgres database. This
// file is the entry point and holds wiring only: configuration, the
// listeners, and the run group. The behavior lives in the packages under
// internal/ and in the exported packages at the module root.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"time"

	"latere.ai/x/pkg/health"

	"latere.ai/x/arca/internal/admin"
	"latere.ai/x/arca/internal/api"
	"latere.ai/x/arca/internal/auth"
	"latere.ai/x/arca/internal/blob"
	"latere.ai/x/arca/internal/check"
	"latere.ai/x/arca/internal/config"
	"latere.ai/x/arca/internal/erasure"
	"latere.ai/x/arca/internal/events"
	"latere.ai/x/arca/internal/files"
	"latere.ai/x/arca/internal/metrics"
	"latere.ai/x/arca/internal/reaper"
	"latere.ai/x/arca/internal/shares"
	"latere.ai/x/arca/internal/store"
	"latere.ai/x/arca/internal/uploads"
	"latere.ai/x/arca/internal/version"
)

// Shutdown timing of spec 002: readiness answers 503 at once, the drain
// delay lets a load balancer notice, then the servers close with the
// grace period.
const (
	drainDelay  = 3 * time.Second
	gracePeriod = 60 * time.Second
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Getenv, os.Stdout, os.Stderr))
}

// run dispatches the subcommand and returns the process exit code, so
// tests drive it without a subprocess: 0 on a clean stop, 1 on a start-up
// or runtime failure, 2 on a usage error. A call that names none serves;
// spec 002 keeps the table.
func run(ctx context.Context, args []string, getenv config.Getenv, stdout, stderr io.Writer) int {
	name, rest := subcommand(args)
	switch name {
	case "", "serve":
		return serve(ctx, rest, getenv, stdout, stderr)
	case "migrate":
		return migrate(rest, getenv, stdout, stderr)
	case "reap":
		return reap(ctx, rest, getenv, stdout, stderr)
	case "check":
		return check.Command(ctx, rest, getenv, stdout, stderr)
	default:
		_, _ = fmt.Fprintf(stderr, "arcad: unknown subcommand %q; serve, migrate, reap and check are the ones this binary has\n", name)
		return 2
	}
}

// reap runs the reconciler of spec 010 as a process of its own, for an
// installation that wants it off the API replicas. It reads the same
// configuration as the server, because a process reconciling against a
// different one would reconcile a different installation, and it opens no
// listener.
func reap(ctx context.Context, args []string, getenv config.Getenv, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("arcad reap", flag.ContinueOnError)
	fs.SetOutput(stderr)
	once := fs.Bool("once", false, "run one sequence of passes and exit, which is the shape a CronJob runs")
	dryRun := fs.Bool("dry-run", false, "report every finding and change nothing in either store")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	cfg, err := config.Load(getenv)
	if err != nil {
		return fail(stderr, err)
	}
	// Spec 018's exporter. This process opens no listener, so what it
	// publishes leaves over OTLP: the run's spans and its lines, each
	// carrying the trace id. Its counters are on the registry below and are
	// scraped from a replica that serves, which is what the Current state of
	// that spec records.
	recorder, flush := observe(ctx, cfg, stderr)
	defer func() { _ = flush(context.WithoutCancel(ctx)) }()
	// Zero is the value that turns the in-process loop of serve off. A
	// process whose whole job is that loop cannot take it, and exiting 0
	// having done nothing is how a CronJob looks healthy while nothing is
	// reconciled.
	if !*once && cfg.ReapInterval <= 0 {
		return fail(stderr, errors.New("ARCA_REAP_INTERVAL is 0, which turns the loop off; run arcad reap -once, or set an interval"))
	}

	s3, err := blob.NewS3(ctx, bucketOptions(cfg))
	if err != nil {
		return fail(stderr, err)
	}
	bucket := recorder.Bucket(s3)
	db, err := openServing(ctx, cfg)
	if err != nil {
		return fail(stderr, err)
	}
	defer db.Close()
	// Passes 4 and 7 are given: the expiry sweep of spec 007 and the grant
	// hygiene of spec 008 ask nothing of the authorizer, so every pass runs
	// wherever the two stores are reachable, and this process runs the same
	// eight a replica does.
	log := events.NewLog()
	grants, err := grantPass(cfg, db, bucket, store.NewShares())
	if err != nil {
		return fail(stderr, err)
	}
	sessions, err := uploadPass(cfg, db, bucket, log, recorder)
	if err != nil {
		return fail(stderr, err)
	}
	reconciler, err := reaper.New(reaperOptions(cfg, db, bucket, *dryRun, sessions, grants, recorder))
	if err != nil {
		return fail(stderr, err)
	}

	if !*once {
		_, _ = fmt.Fprintf(stdout, "arcad: the reconciler runs every %s\n", cfg.ReapInterval)
		reconciler.Loop(ctx, cfg.ReapInterval)
		return 0
	}
	findings, err := reconciler.Run(ctx)
	if err != nil {
		return fail(stderr, err)
	}
	report(stdout, findings, *dryRun)
	return 0
}

// report is what one sequence prints: a summary line and the table of what
// it found, which is the whole output of a CronJob's log.
func report(stdout io.Writer, findings reaper.Findings, dryRun bool) {
	note := ""
	if dryRun {
		note = "; nothing was changed, because this was a dry run"
	}
	_, _ = fmt.Fprintf(stdout, "arcad: the reconciliation finished%s\n", note)
	for _, row := range findings.Rows() {
		_, _ = fmt.Fprintf(stdout, "  %-18s %-9s %d\n", row.Kind, row.Outcome, row.Count)
	}
}

// reaperOptions is what both roles build the reconciler from. serve and reap
// read the same configuration and reconcile the same way; what differs is
// where the loop lives.
func reaperOptions(cfg config.Config, db *store.DB, bucket blob.Store, dryRun bool, sessions, grants reaper.Pass, recorder reaper.Metrics) reaper.Options {
	return reaper.Options{
		DB:             db,
		Bucket:         bucket,
		Prefix:         cfg.BucketPrefix,
		TrashRetention: cfg.TrashRetention,
		PruneVersions:  cfg.PruneVersions,
		DryRun:         dryRun,
		Sessions:       sessions,
		Grants:         grants,
		Metrics:        recorder,
	}
}

// uploadPass builds pass 4 of spec 010's table: the expiry sweep of spec
// 007, over the session table that spec owns. It is the same service the
// routes are bound to on a replica, and its own on the reap process, which
// registers no handler and asks nothing: the sweep puts no question, so the
// service it runs on needs no authorizer.
func uploadPass(cfg config.Config, db *store.DB, bucket blob.Store, log events.Log, recorder *metrics.Set) (*uploads.Service, error) {
	return uploads.New(uploads.Options{
		DB: db, Bucket: bucket, Config: cfg,
		Ledger: fileLedger{log: log, usage: events.NewLedger(), metrics: recorder},
	})
}

// grantPass builds pass 7: the grant hygiene of spec 008, over the table
// that spec owns. The window is the trash retention, because an expired
// grant is kept for an audit as long as a deleted object is kept for a
// restore and there is no second retention setting. The bucket is the one
// the service stamps a public object through, so the pass takes off the ACL
// a public grant that has since expired put on.
func grantPass(cfg config.Config, db *store.DB, bucket blob.Store, grants store.Shares) (reaper.Pass, error) {
	return shares.NewExpiry(shares.ExpiryOptions{
		DB: db, Store: grants, Publisher: bucket, BucketPrefix: cfg.BucketPrefix,
		Window: cfg.TrashRetention,
	})
}

// The seams the packages above declared and spec 010 fills. They are here
// rather than in any one package, because a package that imported another
// to bind its own seam would be the dependency the seam exists to avoid.

// fileLedger binds the usage counter and the log of spec 010 to the seam of
// specs 005 and 007. A charge runs inside the write's own transaction, so
// the commit that records an object and the commit that records its bytes
// are one commit and a refused charge takes the write down with it.
type fileLedger struct {
	log   events.Log
	usage events.Ledger
	// metrics is spec 018's counter of the rows the log took. It is here
	// rather than in internal/events because this is where a mutation of
	// the object plane becomes a row of that log. Nil counts nothing.
	metrics *metrics.Set
}

// Charge applies the write's delta and holds it to the limit the
// authorizer's answer carried. A refusal is rendered as the seam's own
// error, because the handler answers 413 quota_exceeded off that type and a
// space with no room left is not a fault of the counter.
func (l fileLedger) Charge(ctx context.Context, q store.Querier, owner string, delta int64, limit files.Limit) (int64, error) {
	total, err := l.usage.Charge(ctx, q, owner, delta, allowance(limit))
	var over *events.OverLimitError
	if errors.As(err, &over) {
		return total, &files.OverLimit{Owner: over.Owner, Used: over.Used, Limit: over.Limit, Delta: over.Delta}
	}
	return total, err
}

// Release gives bytes back, which is never refused.
func (l fileLedger) Release(ctx context.Context, q store.Querier, owner string, bytes int64) (int64, error) {
	return l.usage.Release(ctx, q, owner, bytes)
}

// Usage answers what a space holds, which a root listing of spec 005
// reports beside its page.
func (l fileLedger) Usage(ctx context.Context, q store.Querier, owner string) (files.Usage, error) {
	held, err := l.usage.Usage(ctx, q, owner)
	return files.Usage{Bytes: held.Bytes, Files: held.Files}, err
}

// Append records what happened to an object. It is the log's best-effort
// append: the mutation has already happened when the row is written, so a
// failed insert is a warning and never a refusal to the caller. The action
// is one word of spec 010's closed vocabulary, spelled the same on both
// sides, and a word the vocabulary does not name is dropped with a warning
// rather than written as a row no consumer can filter for.
func (l fileLedger) Append(ctx context.Context, q store.Querier, e files.Event) {
	if _, err := l.log.Append(ctx, q, events.Event{
		Owner: e.Owner, Path: e.Path, Action: events.Action(e.Action),
		Actor: e.Actor, Detail: e.Detail,
	}); err != nil {
		slog.WarnContext(ctx, "the event was not appended",
			"action", e.Action, "owner", e.Owner, "err", err)
		return
	}
	if l.metrics != nil {
		l.metrics.EventAppended(e.Action)
	}
}

// allowance carries the byte limit one authorizer answer named across the
// two spellings of it. Arca stores no limit, so an answer that named none
// leaves the space unlimited.
func allowance(l files.Limit) events.Limit {
	if !l.Set {
		return events.Unlimited()
	}
	return events.LimitBytes(l.Bytes)
}

// shareLedger binds the log of spec 010 to the seam of spec 008. The append
// runs inside the mutation's own transaction, which is what makes a grant
// that was made a grant that was recorded: a change to who may act on a
// space is not a notification that may go missing.
type shareLedger struct {
	log events.Log
	// metrics is spec 018's counter of the rows the log took. Nil counts
	// nothing.
	metrics *metrics.Set
}

// Append writes one row of the log and answers its id, which is the cursor a
// consumer reads the row back at. The action is one word of spec 010's
// closed vocabulary, spelled the same on both sides; the append refuses a
// word the vocabulary does not name, so a mapping that drifted is a refused
// transaction rather than a row no consumer can filter for.
func (l shareLedger) Append(ctx context.Context, q store.Querier, e shares.Event) (int64, error) {
	id, err := l.log.Append(ctx, q, events.Event{
		Owner: e.Owner, Path: e.Path, Action: events.Action(e.Action),
		Actor: e.Actor, Detail: e.Detail,
	})
	if err == nil && l.metrics != nil {
		l.metrics.EventAppended(e.Action)
	}
	return id, err
}

// restorer binds the restore across owners of spec 012 to the package that
// owns what it undoes. It is here rather than in either of them for the
// reason every seam above is: internal/admin knows no trash,
// internal/files knows no administrator, and the node is what knows both.
type restorer struct {
	objects trashRestorer
}

// trashRestorer is spec 005's trash, keyed by the row's id. It is an
// interface so this adapter is driven with the two answers that decide it,
// an id that is not in the trash and a failure, without a bucket and a
// database behind it.
type trashRestorer interface {
	RestoreTrashed(ctx context.Context, owner, id string) (store.File, error)
}

// Restore brings back the trashed object the id names.
//
// The trash answers an id that is not its own as "not mine" rather than as
// a fault, which is the one answer the route renders for an id that names
// nothing this space can still bring back. It is scoped to the space the
// route named and asked about: an id of another owner is not this space's
// to restore.
func (r restorer) Restore(ctx context.Context, owner, id string) (admin.Restored, error) {
	switch _, err := r.objects.RestoreTrashed(ctx, owner, id); {
	case err == nil:
		return admin.Restored{ID: id, Kind: admin.KindFile}, nil
	case errors.Is(err, files.ErrNotTrashed):
		return admin.Restored{}, admin.ErrNotRestorable
	default:
		return admin.Restored{}, err
	}
}

// bucketOptions is the bucket client every role opens, from the one table of
// spec 002.
func bucketOptions(cfg config.Config) blob.Options {
	return blob.Options{
		Bucket:    cfg.Bucket,
		Endpoint:  cfg.BucketEndpoint,
		Region:    cfg.BucketRegion,
		AccessKey: cfg.BucketAccessKey,
		SecretKey: cfg.BucketSecretKey,
		PathStyle: cfg.BucketPathStyle,
	}
}

// migrate applies the pending migrations and exits. It reads the database
// variable and nothing else, so a migration job runs with the database alone
// configured (spec 002's subcommand table).
func migrate(args []string, getenv config.Getenv, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("arcad migrate", flag.ContinueOnError)
	fs.SetOutput(stderr)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	databaseURL, err := config.Database(getenv)
	if err != nil {
		return fail(stderr, err)
	}
	if err := applyMigrations(databaseURL); err != nil {
		return fail(stderr, err)
	}
	_, _ = fmt.Fprintln(stdout, "arcad: the database holds every migration this binary carries")
	return 0
}

// openServing opens the pool serve and reap run on: the pooler when
// ARCA_DB_POOL_URL is set, the direct endpoint otherwise. Migrations do not
// come through here; arcad migrate reads ARCA_DB_URL alone.
func openServing(ctx context.Context, cfg config.Config) (*store.DB, error) {
	if cfg.DatabasePoolURL != "" {
		return store.OpenPooled(ctx, cfg.DatabasePoolURL)
	}
	return store.Open(ctx, cfg.DatabaseURL)
}

// The two seams of spec 004's schema handling. Both reach a database, so a
// test drives them with a stub and the store tier runs the real ones.
var (
	// pendingMigrations reads what the database has not applied.
	pendingMigrations = store.Pending
	// applyMigrations is what the migrate subcommand runs.
	applyMigrations = store.Migrate
)

// subcommand is spec 002's rule: the first argument that does not start
// with a dash names the subcommand, and the arguments around it are the
// subcommand's own.
func subcommand(args []string) (string, []string) {
	for i, a := range args {
		if !strings.HasPrefix(a, "-") {
			rest := make([]string, 0, len(args)-1)
			rest = append(rest, args[:i]...)
			return a, append(rest, args[i+1:]...)
		}
	}
	return "", args
}

// serve is the node: the two listeners and the probes of spec 002, the
// stores, the API, and the reconciler where a replica runs one.
func serve(ctx context.Context, args []string, getenv config.Getenv, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("arcad serve", flag.ContinueOnError)
	fs.SetOutput(stderr)
	showVersion := fs.Bool("version", false, "print the build identity and exit")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *showVersion {
		_, _ = fmt.Fprintln(stdout, version.String())
		return 0
	}

	cfg, err := config.Load(getenv)
	if err != nil {
		return fail(stderr, err)
	}

	// Spec 018, before anything else is built: the logger every line goes
	// through, the tracer the spans go to, and the one registry the internal
	// listener serves. Nothing leaves the process without
	// ARCA_OTEL_EXPORTER_OTLP_ENDPOINT, and /metrics serves either way.
	recorder, flush := observe(ctx, cfg, stderr)
	defer func() { _ = flush(context.WithoutCancel(ctx)) }()

	// The bucket client opens no connection here: it is built from the
	// configuration, and the readiness check below is what reaches the
	// store. A store that is briefly unreachable at start-up therefore
	// delays readiness rather than crashing the process.
	s3, err := blob.NewS3(ctx, bucketOptions(cfg))
	if err != nil {
		return fail(stderr, err)
	}
	// Spec 018's decorator: every call this replica makes against the bucket
	// is counted by operation and result, timed, and opened as a span named
	// bucket.<op>. internal/blob is left holding the S3 contract alone.
	bucket := recorder.Bucket(s3)

	db, err := openServing(ctx, cfg)
	if err != nil {
		return fail(stderr, err)
	}
	defer db.Close()
	// A database that answers and is behind this binary is a deploy whose
	// migration job did not run, and serving against a schema the binary
	// does not have is how a write is lost. A database that does not answer
	// is not a verdict: the readiness check below carries it, and makes the
	// same comparison once the database is there.
	if pending, err := pendingMigrations(ctx, db.Querier()); err == nil && len(pending) > 0 {
		return fail(stderr, fmt.Errorf("the database is behind this binary: %s is not applied; run arcad migrate", pending[0]))
	}

	// The grants table of spec 008, read by two callers: the owner policy,
	// through the two seams of spec 006, and the routes of spec 008, through
	// the service below. One query set serves both.
	grants := store.NewShares()

	// Spec 006's two, built once: the verifier over the listed issuers, warm
	// before the first request, and the authorizer the operator configured or
	// the owner policy. An endpoint with no bearer is a start-up failure
	// naming its variable, so a deployment is fixed rather than left
	// answering 503 to everything. An issuer that does not answer is not: the
	// warm is best-effort, the readiness check issuers carries the failure,
	// and the replica starts rather than making this installation's start
	// order-dependent on its issuer.
	identity, err := auth.Start(ctx, auth.Options{
		Issuers: cfg.OIDCIssuers, Audiences: cfg.OIDCAudiences,
		InsecureIssuers: cfg.OIDCInsecureIssuers,
		AuthorizerURL:   cfg.AuthorizerURL, AuthorizerToken: cfg.AuthorizerToken,
		AdminSubjects: cfg.AdminSubjects,
		Grants:        shares.Grants(db, grants),
		Links:         shares.Links(db, grants),
		// Spec 018's identity row: the duration of a call to the operator's
		// endpoint, and the outcome of every decision this node acted on,
		// whichever of the two answered.
		Observe: recorder.AuthorizerCall, Decided: recorder.Decided,
	})
	if err != nil {
		return fail(stderr, err)
	}
	// The one log of spec 010 in this process, bound to every seam that
	// writes a row and to the tail that reads them back. It holds no state,
	// and one value rather than several is what makes a row appended by a
	// share and a row appended by a write the same log.
	log := events.NewLog()

	// The objects of spec 005 and the sessions of spec 007, built once and
	// reached three ways: the routes each package declares, the object route
	// of a public link, and the expiry sweep the reconciler runs. One service
	// rather than three is what makes those three the same read, the same
	// charge and the same log.
	content := files.Options{
		DB: db, Bucket: bucket, Decide: identity.Authorizer, Config: cfg,
		Ledger: fileLedger{log: log, usage: events.NewLedger(), metrics: recorder},
		// Spec 018's seam for the bytes a put takes in, the bytes a read
		// streams out, and the writes a limit refused.
		Metrics: recorder,
	}
	object, err := files.New(content)
	if err != nil {
		return fail(stderr, err)
	}
	session, err := uploads.New(uploads.Options{Options: content, Metrics: recorder})
	if err != nil {
		return fail(stderr, err)
	}

	// The shares and links of spec 008. The log of spec 010 is bound below,
	// so a grant made and a grant revoked are rows of it, and the read path
	// of spec 005 is bound too, so the object route of a link serves bytes.
	sharing, err := shares.New(shares.Options{
		Authorizer: identity.Authorizer, DB: db, Store: grants,
		Publisher: bucket, BucketPrefix: cfg.BucketPrefix,
		Ledger: shareLedger{log: log, metrics: recorder},
		Reader: object,
		// The base the surface is served under, so the URL a mint answers
		// with is the address the caller redeems the token at (spec 027).
		BasePath: cfg.BasePath,
	})
	if err != nil {
		return fail(stderr, err)
	}
	// The gauge of spec 018 that no process keeps a number for: a session
	// is held across replicas, so what it reads at a scrape is the
	// database's count at that instant and not this replica's share of it.
	recorder.SessionsOpen(sampling(ctx, "arca_upload_sessions_open", session.Open))

	// The administration of spec 012 over the packages that own what it
	// reaches: the restore across owners returns rows the trash of spec 005
	// owns, the link counter reads spec 008's table, and the deletion of a
	// whole space (spec 032) is the package that holds the order the rows and
	// the bytes go in.
	eraser, err := erasure.New(erasure.Options{
		DB: db, Bucket: bucket, Prefix: cfg.BucketPrefix, Log: log,
	})
	if err != nil {
		return fail(stderr, err)
	}
	administration, err := admin.New(admin.Options{
		Querier: db.Querier(), Spaces: store.NewAdmin(), Authorizer: identity.Authorizer,
		Links:    shares.LinkCounts(grants),
		Restorer: restorer{objects: object},
		Eraser:   eraser,
	})
	if err != nil {
		return fail(stderr, err)
	}
	// The drift seam of spec 017, before the surface is built: it is read by
	// the three places that own the answers it changes, and setting it after
	// a request could be served would make which answer a caller got depend
	// on when it asked.
	api.SetDrift(cfg.TestDrift)
	surface, err := api.New(api.Options{
		Verifier: identity.Verifier, Authorizer: identity.Authorizer,
		Links:                            sharing,
		PublicURL:                        cfg.PublicURL,
		BasePath:                         cfg.BasePath,
		RequestsPerMinute:                cfg.RequestsPerMinute,
		UnauthenticatedRequestsPerMinute: cfg.UnauthenticatedRequestsPerMinute,
		TrustedProxies:                   cfg.TrustedProxies,
		// The log of spec 010 and the database it reads through, which is
		// what GET /v1/events tails.
		Events: log, Querier: db.Querier(),
		// The twenty-five rows four packages own: the eight of spec 008 that
		// sit behind the verifier, the twelve of spec 005, the three of spec
		// 007 and the two of spec 012. Each is declared by the package that
		// answers it and registered through the one seam of register.go, in
		// the order tools/apidoc unions them, so the committed document and
		// the mux read one list the same way.
		Routes: slices.Concat(
			shares.Routes(sharing),
			files.Bind(object),
			uploads.Bind(session),
			admin.Routes(administration),
		),
		// Spec 018's request path: the counters and the one line per request.
		// The logger is slog's default, which the bootstrap above set.
		Metrics: recorder,
	})
	if err != nil {
		return fail(stderr, err)
	}

	// The reconciler of spec 010 runs on every replica, which is what a
	// small installation wants: one workload and nothing else to operate.
	// An installation that moves it off the API replicas sets
	// ARCA_REAP_INTERVAL to 0 here and runs arcad reap as a process of its
	// own. It starts before the listeners, so a reconciler that cannot be
	// built fails the start-up before a port is bound.
	expiredGrants, err := grantPass(cfg, db, bucket, grants)
	if err != nil {
		return fail(stderr, err)
	}
	if err := startReaper(ctx, cfg, db, bucket, session, expiredGrants, recorder, stdout); err != nil {
		return fail(stderr, err)
	}

	draining := make(chan struct{})
	probes := health.Handler(health.Options{
		Ready:     health.Checks(readiness(identity, draining, bucket.HeadBucket, databaseReady(db))...),
		Timeout:   2 * time.Second,
		Version:   version.Version,
		Commit:    version.Commit,
		BuildTime: version.Date,
	})

	var lc net.ListenConfig
	publicLn, err := lc.Listen(ctx, "tcp", cfg.PublicAddr)
	if err != nil {
		return fail(stderr, fmt.Errorf("ARCA_PUBLIC_ADDR: %w", err))
	}
	internalLn, err := lc.Listen(ctx, "tcp", cfg.InternalAddr)
	if err != nil {
		_ = publicLn.Close()
		return fail(stderr, fmt.Errorf("ARCA_INTERNAL_ADDR: %w", err))
	}
	// The mode is on the line an operator reads at start, so they know
	// whether the endpoint they configured was picked up (spec 006). Beside
	// it are the two of spec 027: the base path, so they read where the
	// surface answers rather than infer it from a 404, and the primary
	// audience, the first entry of a list that may hold several, so they
	// read which name this installation answers to.
	_, _ = fmt.Fprintf(stdout, "arcad: %s listening public=%s internal=%s base=%s audience=%s deciding=%q\n",
		version.Version, publicLn.Addr(), internalLn.Addr(),
		cfg.BasePath, identity.Verifier.Audience(), identity.Mode)
	// The drift seam of spec 017 is empty in every deployment, so a build
	// that has one says so where an operator reads the start-up. It refuses
	// what it should serve and grants nothing, which makes a seam set by
	// accident a visible defect rather than a hole.
	if drift := api.CurrentDrift(); drift != api.DriftNone {
		_, _ = fmt.Fprintf(stdout,
			"arcad: ARCA_TEST_DRIFT=%s, so this build answers the contract of spec 013 wrong in one named way; unset it for any installation that is not proving the conformance suite\n",
			drift)
	}

	servers := []*http.Server{
		{Handler: publicHandler(probes, surface), ReadHeaderTimeout: 10 * time.Second},
		{Handler: internalHandler(probes, recorder.Handler()), ReadHeaderTimeout: 10 * time.Second},
	}
	errc := make(chan error, len(servers))
	for i, ln := range []net.Listener{publicLn, internalLn} {
		go func(s *http.Server, ln net.Listener) {
			if err := s.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
				errc <- err
			}
		}(servers[i], ln)
	}

	select {
	case <-ctx.Done():
	case err := <-errc:
		return fail(stderr, err)
	}
	// The stop signal has fired, so the shutdown runs on a context that
	// keeps the request's values and outlives its cancellation.
	close(draining)
	stopping := context.WithoutCancel(ctx)
	sleepCtx(stopping, drainDelay)
	shutdownCtx, cancel := context.WithTimeout(stopping, gracePeriod)
	defer cancel()
	for _, s := range servers {
		_ = s.Shutdown(shutdownCtx)
	}
	return 0
}

// probePatterns are the three probes of spec 002, which both listeners
// register path by path.
var probePatterns = []string{"GET /livez", "GET /readyz", "GET /version"}

// publicHandler is the public listener of spec 002: the probes, for a smoke
// that reaches the installation through an ingress, GET / with the build
// identity, and the surface of spec 013, inside the request span.
func publicHandler(probes http.Handler, surface *api.API) http.Handler {
	public := http.NewServeMux()
	for _, p := range probePatterns {
		public.Handle(p, probes)
	}
	const root = "GET /{$}"
	public.HandleFunc(root, identify)
	surface.Mount(public)
	return instrument(listener{
		mux: public, own: append(slices.Clone(probePatterns), root),
		surface: surface, skip: polled,
	})
}

// internalHandler is the internal listener of spec 002: the probes, and
// GET /metrics beside them, inside the request span. The scrape endpoint is
// on this listener and on no other.
func internalHandler(probes, scrape http.Handler) http.Handler {
	internal := http.NewServeMux()
	for _, p := range probePatterns {
		internal.Handle(p, probes)
	}
	const scrapePattern = "GET " + scraped
	internal.Handle(scrapePattern, scrape)
	return instrument(listener{
		mux: internal, own: append(slices.Clone(probePatterns), scrapePattern),
		skip: append(slices.Clone(polled), scraped),
	})
}

// identify answers GET / with the build identity, one line of plain text.
func identify(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = fmt.Fprintln(w, version.String())
}

// startReaper starts the in-process reconciliation loop, or says on the
// start-up line that this replica runs none. Which it is, is a fact an
// operator reads once rather than infers from a missing metric.
func startReaper(ctx context.Context, cfg config.Config, db *store.DB, bucket blob.Store, sessions, grants reaper.Pass, recorder reaper.Metrics, stdout io.Writer) error {
	if cfg.ReapInterval <= 0 {
		_, _ = fmt.Fprintln(stdout, "arcad: the reconciler is off on this replica; ARCA_REAP_INTERVAL is 0")
		return nil
	}
	reconciler, err := reaper.New(reaperOptions(cfg, db, bucket, false, sessions, grants, recorder))
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(stdout, "arcad: the reconciler runs every %s\n", cfg.ReapInterval)
	go reconciler.Loop(ctx, cfg.ReapInterval)
	return nil
}

// fail writes the one line an operator reads on a start-up or runtime
// failure and returns exit code 1.
func fail(stderr io.Writer, err error) int {
	_, _ = fmt.Fprintf(stderr, "arcad: %v\n", err)
	return 1
}

// readiness is the checks /readyz runs, in the order it reports them. The
// draining check is spec 002's and is always first, and the bucket and the
// database of specs 003 and 004 follow it.
//
// The last two are spec 006's. The issuers check reads the last warm's
// verdict and reaches no network: a replica whose issuers have not answered
// yet cannot verify a bearer, so it stays out of rotation until one does
// rather than exiting and crash-looping until its issuer is up. The
// authorizer check is there only where an endpoint is configured: it sends
// the probe every authorizer of the family denies, so a replica whose
// endpoint is out of reach, or whose endpoint answers an allow without
// reading the request, leaves rotation rather than serving decisions nobody
// made. With no endpoint configured the owner policy decides in process, and
// a check of it would be a check of this binary against itself.
func readiness(identity *auth.Identity, draining <-chan struct{}, bucket, database func(context.Context) error) []health.Check {
	checks := []health.Check{
		{Name: "draining", Run: notDraining(draining)},
		{Name: "bucket", Run: bucket},
		{Name: "database", Run: database},
		{Name: "issuers", Run: identity.Verifier.Check},
	}
	if identity.Mode == auth.ModeAuthorizer {
		checks = append(checks, health.Check{Name: "authorizer", Run: identity.Authorizer.Check})
	}
	return checks
}

// databaseReady is the readiness check of spec 002 and the other half of
// the schema check above: the database answers, and it holds every migration
// this binary carries.
func databaseReady(db *store.DB) func(context.Context) error {
	return func(ctx context.Context) error {
		if err := db.Ping(ctx); err != nil {
			return err
		}
		return schemaReady(ctx, db.Querier())
	}
}

// schemaReady answers whether the database holds every migration this binary
// carries.
func schemaReady(ctx context.Context, q store.Querier) error {
	pending, err := pendingMigrations(ctx, q)
	if err != nil {
		return err
	}
	if len(pending) > 0 {
		return fmt.Errorf("%s is not applied; run arcad migrate", pending[0])
	}
	return nil
}

// notDraining fails readiness once shutdown has begun, so a load balancer
// stops routing before the servers close.
func notDraining(draining <-chan struct{}) func(context.Context) error {
	return func(context.Context) error {
		select {
		case <-draining:
			return errors.New("shutting down")
		default:
			return nil
		}
	}
}

// sleepCtx waits d or until ctx ends, whichever is first.
func sleepCtx(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}
