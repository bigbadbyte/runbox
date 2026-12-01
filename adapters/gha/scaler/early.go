package scaler

import (
	"bufio"
	"context"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/bigbadbyte/runbox/adapters/gha/ci"
	"github.com/bigbadbyte/runbox/adapters/gha/jobvol"
)

// Early per-job volume attach (gha-scaleset rfc GHA-038, ported). The
// image's job-started hook writes "job_claim <unix> <owner/repo> <run id>"
// to PhasesFile before the CI system's start message arrives (GitHub: up to
// one ~50 s long-poll later). The claim is only a pointer: it is accepted
// when a job this pool was given, and not yet started, has the same
// owner/repo and run id, and the attach uses THAT job's identity. The repo
// volume is attached at once; the workflow volume too when every open job
// of that run has the same workflow. The start message still confirms;
// a contradiction, or no start message within claimDeadline, kills the
// runner. All state here is guarded by s.mu; files are read outside it.

// offerTTL: an accepted offer no runner claimed or started within this is
// dropped (the job went elsewhere or was cancelled).
const offerTTL = 30 * time.Minute

// claimDeadline: an early attach the start message has not confirmed
// within this kills the runner.
const claimDeadline = 2 * time.Minute

// ClaimInterval: how often idle runners are checked for a job claim while
// an accepted job waits for its start message.
const ClaimInterval = 500 * time.Millisecond

// claimReadTimeout bounds one claim read (gha-scaleset's).
const claimReadTimeout = 2 * time.Second

// Early attach results (gha-scaleset volume_early_attach_total{result}).
const (
	EarlyAttached  = "attached"
	EarlyConfirmed = "confirmed"
	EarlyMismatch  = "mismatch"
	EarlyExpired   = "expired"
	EarlyNoOffer   = "no_offer"
)

// jobClaim is a job identity reported from inside a runner.
type jobClaim struct {
	At                       time.Time
	Owner, Repository, RunID string
}

var claimRE = regexp.MustCompile(`^job_claim ([0-9]+(?:\.[0-9]+)?) ([A-Za-z0-9][A-Za-z0-9._-]*)/([A-Za-z0-9._-]+) ([0-9]+)$`)

// parseClaim returns the first well-formed claim in a phases file.
func parseClaim(s string) (jobClaim, bool) {
	sc := bufio.NewScanner(strings.NewReader(s))
	for sc.Scan() {
		m := claimRE.FindStringSubmatch(strings.TrimSpace(sc.Text()))
		if m == nil || m[3] == "." || m[3] == ".." || strings.HasPrefix(m[2], ".") {
			continue
		}
		sec, err := strconv.ParseFloat(m[1], 64)
		if err != nil || sec <= 0 {
			continue
		}
		return jobClaim{At: time.Unix(0, int64(sec*1e9)), Owner: m[2], Repository: m[3], RunID: m[4]}, true
	}
	return jobClaim{}, false
}

// offerBook keeps the offers this pool accepted or was assigned until a
// runner claims or starts them. A run with several jobs offers each one.
type offerBook struct{ offers []bookedOffer }

type bookedOffer struct {
	job ci.Job
	at  time.Time
}

func repoKey(owner, repo string) string { return strings.ToLower(owner + "/" + repo) }

func (b *offerBook) add(now time.Time, os ...ci.Offer) {
	for _, o := range os {
		if o.Job.RunID != "" && o.Job.Owner != "" && o.Job.Repository != "" {
			b.offers = append(b.offers, bookedOffer{job: o.Job, at: now})
		}
	}
}

// take matches a claim against an open offer and removes it. oneWorkflow:
// every open offer of that run names the same, usable workflow.
func (b *offerBook) take(now time.Time, c jobClaim) (j ci.Job, oneWorkflow, ok bool) {
	b.expire(now)
	want := repoKey(c.Owner, c.Repository)
	at := -1
	oneWorkflow = true
	for i, o := range b.offers {
		if o.job.RunID != c.RunID || repoKey(o.job.Owner, o.job.Repository) != want {
			continue
		}
		if at < 0 {
			at, j = i, o.job
		} else if workflowOf(o.job) != workflowOf(j) {
			oneWorkflow = false
		}
	}
	if at < 0 {
		return ci.Job{}, false, false
	}
	b.offers = slices.Delete(b.offers, at, at+1)
	return j, oneWorkflow && workflowOf(j) != "", true
}

// started drops the offer a started job came from.
func (b *offerBook) started(j ci.Job) {
	want := repoKey(j.Owner, j.Repository)
	for i, o := range b.offers {
		if o.job.RunID == j.RunID && repoKey(o.job.Owner, o.job.Repository) == want && (j.ID == "" || o.job.ID == "" || o.job.ID == j.ID) {
			b.offers = slices.Delete(b.offers, i, i+1)
			return
		}
	}
}

// open drops expired offers and returns how many are left.
func (b *offerBook) open(now time.Time) int {
	b.expire(now)
	return len(b.offers)
}

func (b *offerBook) expire(now time.Time) {
	b.offers = slices.DeleteFunc(b.offers, func(o bookedOffer) bool { return now.Sub(o.at) >= offerTTL })
}

// workflowOf: the job's workflow volume key, "" when it has none usable.
func workflowOf(j ci.Job) string {
	k, err := jobvol.WorkflowKey(j.Owner, j.Repository, j.WorkflowRef)
	if err != nil {
		return ""
	}
	return strings.ToLower(strings.Join(k, "/"))
}

// earlyAttach is a runner's claim state: seen (read once, never again) and,
// when it matched an offer, the identity attached and when.
type earlyAttach struct {
	job      ci.Job
	at       time.Time // zero: claim seen but matched nothing
	workflow bool      // the workflow volume was attached too
}

func (s *Scaler) hasVolume(kind string) bool {
	return s.o.JobVolumes.on() && slices.Contains(s.o.JobVolumes.Kinds, kind)
}

// earlyOn: early attach applies (a repo volume and a way to read claims).
func (s *Scaler) earlyOn() bool { return s.hasVolume(jobvol.KindRepo) && s.files != nil }

// WatchClaims checks idle runners for a job claim every ClaimInterval until
// ctx ends. It returns at once when early attach does not apply.
func (s *Scaler) WatchClaims(ctx context.Context) {
	if !s.earlyOn() {
		return
	}
	t := time.NewTicker(ClaimInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.checkClaims(ctx)
		}
	}
}

// checkClaims reads the claim of every idle runner whose claim wasn't seen
// yet, while an offer is open.
func (s *Scaler) checkClaims(ctx context.Context) {
	s.mu.Lock()
	var cand []*runner
	if s.book.open(s.o.Now()) > 0 {
		for _, r := range s.runners {
			if !r.busy && !r.pending && r.early == nil {
				cand = append(cand, r)
			}
		}
	}
	s.mu.Unlock()
	for _, r := range cand {
		s.checkClaim(ctx, r)
	}
}

// checkClaim reads one runner's claim and, when it matches an open offer,
// attaches the offer's volumes.
func (s *Scaler) checkClaim(ctx context.Context, r *runner) {
	rctx, cancel := context.WithTimeout(ctx, claimReadTimeout)
	b, err := s.files.ReadFile(rctx, s.o.Client, r.handle, PhasesFile)
	cancel()
	if err != nil {
		return
	}
	c, ok := parseClaim(string(b))
	if !ok {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.runners[r.name] != r || r.busy || r.pending || r.early != nil {
		return // the start message (or a removal) came first
	}
	j, oneWorkflow, ok := s.book.take(s.o.Now(), c)
	if !ok {
		s.log.Warn("job claim matches no accepted job: waiting for the start message", "runner", r.name,
			"repo", c.Owner+"/"+c.Repository, "run", c.RunID)
		s.vrec().EarlyAttach(EarlyNoOffer)
		r.early = &earlyAttach{}
		return
	}
	kinds := []string{jobvol.KindRepo}
	if oneWorkflow && s.hasVolume(jobvol.KindWorkflow) {
		kinds = append(kinds, jobvol.KindWorkflow)
	}
	r.early = &earlyAttach{job: j, at: s.o.Now(), workflow: len(kinds) > 1}
	s.startAttach(ctx, r, j, kinds, c.At)
	s.vrec().EarlyAttach(EarlyAttached)
	s.log.Info("attaching volumes on the job's claim", "runner", r.name, "kinds", strings.Join(kinds, ","),
		"repo", j.Owner+"/"+j.Repository, "run", j.RunID)
}

// confirmEarlyLocked runs on the start message: the kinds still to attach,
// or ok=false when the runner was killed (the start message names another
// repo, or another workflow than the one attached).
func (s *Scaler) confirmEarlyLocked(ctx context.Context, r *runner, j ci.Job) (rest []string, ok bool) {
	a := r.early
	r.early = &earlyAttach{} // seen, and no deadline any more
	if a == nil || a.at.IsZero() {
		return s.o.JobVolumes.Kinds, true
	}
	done := []string{jobvol.KindRepo}
	match := repoKey(a.job.Owner, a.job.Repository) == repoKey(j.Owner, j.Repository)
	if a.workflow {
		done = append(done, jobvol.KindWorkflow)
		match = match && workflowOf(a.job) == workflowOf(j)
	}
	if !match {
		s.log.Error("start message contradicts the job's claim: killing the runner", "runner", r.name,
			"claimed", a.job.Owner+"/"+a.job.Repository+" "+a.job.WorkflowRef, "started", j.Owner+"/"+j.Repository+" "+j.WorkflowRef)
		s.vrec().EarlyAttach(EarlyMismatch)
		s.retireLocked(ctx, r.name, "job claim contradicted by the start message", ReasonOther)
		return nil, false
	}
	s.vrec().EarlyAttach(EarlyConfirmed)
	for _, k := range s.o.JobVolumes.Kinds {
		if !slices.Contains(done, k) {
			rest = append(rest, k)
		}
	}
	return rest, true
}

// expireEarlyLocked kills runners whose early attach no start message
// confirmed within claimDeadline.
func (s *Scaler) expireEarlyLocked(ctx context.Context) {
	now := s.o.Now()
	for name, r := range s.runners {
		if r.pending || r.early == nil || r.early.at.IsZero() || now.Sub(r.early.at) <= claimDeadline {
			continue
		}
		s.log.Error("no start message within the claim deadline: killing the runner", "runner", name, "deadline", claimDeadline)
		s.vrec().EarlyAttach(EarlyExpired)
		s.retireLocked(ctx, name, "job claim not confirmed in time", ReasonOther)
	}
}
