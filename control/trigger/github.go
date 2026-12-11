package trigger

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
)

func init() { RegisterForge("github", GitHub{}) }

// GitHub reads GitHub (and Gitea/Forgejo-compatible) webhooks: the
// X-Hub-Signature-256 HMAC, X-GitHub-Event and X-GitHub-Delivery.
type GitHub struct{}

// Verify checks X-Hub-Signature-256: "sha256=" + HMAC-SHA256(secret, body).
func (GitHub) Verify(h http.Header, body []byte, secret string) error {
	sig, ok := strings.CutPrefix(h.Get("X-Hub-Signature-256"), "sha256=")
	got, err := hex.DecodeString(sig)
	if !ok || err != nil {
		return ErrSignature
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	if !hmac.Equal(got, mac.Sum(nil)) {
		return ErrSignature
	}
	return nil
}

type ghRepo struct {
	FullName      string `json:"full_name"`
	DefaultBranch string `json:"default_branch"`
}

type ghDelivery struct {
	Ref     string `json:"ref"`
	After   string `json:"after"`
	Deleted bool   `json:"deleted"`
	Action  string `json:"action"`
	Commits []struct {
		Added, Removed, Modified []string
	} `json:"commits"`
	Repository ghRepo `json:"repository"`
	Sender     struct {
		Login string `json:"login"`
	} `json:"sender"`
	PullRequest *struct {
		Head struct {
			Ref, SHA string
			Repo     *ghRepo `json:"repo"`
		} `json:"head"`
		Base struct {
			Ref string `json:"ref"`
		} `json:"base"`
	} `json:"pull_request"`
	ghActivity
}

// ghParse turns one kind of delivery into events; e has the name,
// delivery ID and payload (repository, actor, event) filled in.
type ghParse func(d *ghDelivery, e Event) ([]Event, error)

// ghEvents are the deliveries GitHub.Parse reads (add one: an entry).
var ghEvents = map[string]ghParse{
	"push":          ghPush,
	"pull_request":  ghPullRequest,
	"release":       ghRelease,
	"issues":        ghDefaultBranch,
	"issue_comment": ghDefaultBranch,
	"merge_group":   ghMergeGroup,
	"workflow_run":  ghWorkflowRun,
}

// Parse reads the deliveries in ghEvents; a pull request also fires
// pull_request_target (trusted: it runs the base's workflow). Other events
// (ping, …) fire nothing.
func (GitHub) Parse(h http.Header, body []byte) ([]Event, error) {
	name := h.Get("X-GitHub-Event")
	parse, ok := ghEvents[name]
	if !ok {
		return nil, nil
	}
	var d ghDelivery
	if err := json.Unmarshal(body, &d); err != nil {
		return nil, fmt.Errorf("github %s delivery: %w", name, err)
	}
	var raw map[string]any
	_ = json.Unmarshal(body, &raw) // d decoded, so this does too
	gh := map[string]any{"event": raw, "repository": d.Repository.FullName, "actor": d.Sender.Login}
	e := Event{Name: name, Delivery: h.Get("X-GitHub-Delivery"), Action: d.Action, Payload: gh}
	if e.Delivery == "" {
		sum := sha256.Sum256(body)
		e.Delivery = hex.EncodeToString(sum[:])
	}
	return parse(&d, e)
}

func ghPush(d *ghDelivery, e Event) ([]Event, error) {
	if d.Deleted {
		return nil, nil
	}
	e.Action, e.Ref = "", d.Ref
	e.Payload["ref"], e.Payload["sha"] = d.Ref, d.After
	for _, c := range d.Commits {
		e.Paths = append(append(append(e.Paths, c.Added...), c.Removed...), c.Modified...)
	}
	return []Event{e}, nil
}

func ghPullRequest(d *ghDelivery, e Event) ([]Event, error) {
	if d.PullRequest == nil {
		return nil, fmt.Errorf("github pull_request delivery without pull_request")
	}
	pr := d.PullRequest
	e.Ref = "refs/heads/" + pr.Base.Ref
	e.Fork = pr.Head.Repo == nil || pr.Head.Repo.FullName != d.Repository.FullName
	gh := e.Payload
	gh["ref"], gh["sha"], gh["head_ref"], gh["base_ref"] = e.Ref, pr.Head.SHA, pr.Head.Ref, pr.Base.Ref
	target := e
	target.Name, target.Fork = "pull_request_target", false
	return []Event{e, target}, nil
}
