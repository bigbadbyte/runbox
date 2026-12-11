package cli

import (
	"context"
	"fmt"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/bigbadbyte/runbox/control/api"
	"github.com/bigbadbyte/runbox/control/client"
)

// adminGroup is `runbox admin` (RFC 009 slice 8): manage a runbox server
// with a token of scope admin.
func adminGroup(r remote) *Group {
	return NewGroup("runbox admin", "Manage a runbox server: pools, workers, tokens (token scope admin).").
		Add(adminCmd{r, "pools", "list the pools and their runners", "", 0, adminPools}).
		Add(adminCmd{r, "revoke-runner", "revoke a pool's runner", "<pool> <runner-id>", 2, adminRevokeRunner}).
		Add(adminCmd{r, "workers", "list which worker runs what now", "", 0, adminWorkers}).
		Add(adminCmd{r, "tokens", "list the API tokens' names and scopes", "", 0, adminTokens}).
		Add(adminCmd{r, "issue-token", "issue an API token (printed once; the server keeps its hash)",
			"<name> <scope>[,<scope>…]", 2, adminIssueToken}).
		Add(adminCmd{r, "revoke-token", "revoke an API token by name", "<name>", 1, adminRevokeToken})
}

// adminCmd is one `runbox admin` command: nargs arguments, then do.
type adminCmd struct {
	remote
	name, summary, usage string
	nargs                int
	do                   func(ctx context.Context, cl *client.Client, args []string, out adminOut) error
}

// adminOut is where a command prints, and whether as JSON.
type adminOut struct {
	io   IO
	json bool
}

func (c adminCmd) Name() string    { return c.name }
func (c adminCmd) Summary() string { return c.summary }

func (c adminCmd) Run(ctx context.Context, args []string, io IO) int {
	cmd := "runbox admin " + c.name
	c.remote = c.withDefaults()
	fs := flags(cmd, strings.TrimSpace("[flags] "+c.usage), io)
	rf := c.flags(fs)
	asJSON := fs.Bool("json", false, "print JSON")
	if code, ok := parse(fs, args); !ok {
		return code
	}
	if fs.NArg() != c.nargs {
		fs.Usage()
		return ExitUsage
	}
	cl, err := c.client(rf)
	if err != nil {
		return failWith(io, cmd, err)
	}
	if err := c.do(ctx, cl, fs.Args(), adminOut{io, *asJSON}); err != nil {
		return failWith(io, cmd, err)
	}
	return ExitOK
}

// table prints v as JSON, or rows as tab-aligned columns.
func (o adminOut) table(v any, rows [][]string) {
	if o.json {
		printJSON(o.io, v)
		return
	}
	tw := tabwriter.NewWriter(o.io.Stdout, 0, 4, 2, ' ', 0)
	for _, r := range rows {
		fmt.Fprintln(tw, strings.Join(r, "\t"))
	}
	_ = tw.Flush()
}

func adminPools(ctx context.Context, cl *client.Client, _ []string, out adminOut) error {
	pools, err := cl.Pools(ctx)
	if err != nil {
		return err
	}
	rows := [][]string{{"POOL", "RUNNER", "ID", "RUN"}}
	for _, p := range pools {
		for _, r := range p.Runners {
			rows = append(rows, []string{p.Name, r.Name, r.ID, dash(r.Run)})
		}
	}
	out.table(pools, rows)
	return nil
}

func adminRevokeRunner(ctx context.Context, cl *client.Client, args []string, _ adminOut) error {
	return cl.RevokeRunner(ctx, args[0], args[1])
}

func adminWorkers(ctx context.Context, cl *client.Client, _ []string, out adminOut) error {
	leases, err := cl.Workers(ctx)
	if err != nil {
		return err
	}
	rows := [][]string{{"WORKER", "RUN", "WORKFLOW", "ATTEMPT", "EXPIRES"}}
	for _, l := range leases {
		rows = append(rows, []string{l.Worker, l.Run, dash(l.Workflow), fmt.Sprint(l.Attempt), l.Expires.Format(time.RFC3339)})
	}
	out.table(leases, rows)
	return nil
}

func adminTokens(ctx context.Context, cl *client.Client, _ []string, out adminOut) error {
	toks, err := cl.Tokens(ctx)
	if err != nil {
		return err
	}
	rows := [][]string{{"NAME", "SCOPES"}}
	for _, t := range toks {
		ss := make([]string, len(t.Scopes))
		for i, s := range t.Scopes {
			ss[i] = string(s)
		}
		rows = append(rows, []string{t.Name, strings.Join(ss, ",")})
	}
	out.table(toks, rows)
	return nil
}

func adminIssueToken(ctx context.Context, cl *client.Client, args []string, out adminOut) error {
	var scopes []api.Scope
	for _, s := range strings.Split(args[1], ",") {
		scopes = append(scopes, api.Scope(s))
	}
	tok, err := cl.IssueToken(ctx, args[0], scopes)
	if err != nil {
		return err
	}
	if out.json {
		printJSON(out.io, api.TokenReply{Name: args[0], Token: tok})
		return nil
	}
	fmt.Fprintln(out.io.Stdout, tok)
	return nil
}

func adminRevokeToken(ctx context.Context, cl *client.Client, args []string, _ adminOut) error {
	return cl.RevokeToken(ctx, args[0])
}

func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}
