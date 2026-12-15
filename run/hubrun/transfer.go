package hubrun

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"

	"github.com/bigbadbyte/runbox"
	"github.com/bigbadbyte/runbox/hub"
	"github.com/bigbadbyte/runbox/run/agent"
	"github.com/bigbadbyte/runbox/run/pack"
	"github.com/bigbadbyte/runbox/run/transfer"
)

// boxPacker packs and unpacks inside the box with the agent's pack and
// unpack commands, so the runner never reads the box's files itself.
type boxPacker struct {
	r *Runner
	h hub.Handle
}

// Pack implements transfer.Packer.
func (p boxPacker) Pack(ctx context.Context, w io.Writer, paths []string) error {
	return p.run(ctx, "pack", paths, nil, w)
}

// Unpack implements transfer.Packer.
func (p boxPacker) Unpack(ctx context.Context, r io.Reader, paths []string) error {
	return p.run(ctx, "unpack", paths, r, nil)
}

// PackFiles implements transfer.Packer: the names go on stdin.
func (p boxPacker) PackFiles(ctx context.Context, w io.Writer, root string, files []string) error {
	return p.run(ctx, "pack-files", []string{root}, strings.NewReader(strings.Join(files, "\x00")), w)
}

func (p boxPacker) run(ctx context.Context, cmd string, paths []string, stdin io.Reader, stdout io.Writer) error {
	var stderr bytes.Buffer
	proc, err := p.r.cfg.Hub.Exec(ctx, p.r.cfg.Client, p.h, sandbox.ProcessSpec{
		Args: append([]string{p.r.cfg.Agent, cmd}, paths...), Env: p.r.agentEnv(), Stdin: stdin, Stdout: stdout, Stderr: &stderr,
	})
	if err != nil {
		return fmt.Errorf("%s in the box: %w", cmd, err)
	}
	st, err := proc.Wait(ctx)
	switch {
	case err != nil:
		return fmt.Errorf("%s in the box: %w", cmd, err)
	case st.Code == agent.ExitNothing:
		return pack.ErrEmpty
	case st.Code != 0:
		return fmt.Errorf("%s in the box (exit %d): %s", cmd, st.Code, strings.TrimSpace(stderr.String()))
	}
	return nil
}

// replies answers the agent's request events on its stdin (after the
// input). With no stores the agent gets no channel and asks nothing.
type replies struct {
	stores agent.Transfers
	pw     *io.PipeWriter
	enc    *json.Encoder
	once   sync.Once
}

// newReplies returns the agent's stdin and its replier (nil: no stores).
func (r *Runner) newReplies(h hub.Handle, input []byte) (io.Reader, *replies) {
	st := r.stores(boxPacker{r: r, h: h})
	if len(st.Names()) == 0 {
		return bytes.NewReader(input), nil
	}
	pr, pw := io.Pipe()
	rp := &replies{stores: st, pw: pw, enc: json.NewEncoder(pw)}
	return io.MultiReader(bytes.NewReader(input), pr), rp
}

// stores are the runner's stores, packing with p.
func (r *Runner) stores(p transfer.Packer) transfer.Stores {
	return transfer.Stores{Caches: r.cfg.Caches, Artifacts: r.cfg.Artifacts, Run: r.cfg.RunID, Packer: p}
}

// answer serves a request event; the answer is written to the agent.
func (rp *replies) answer(ctx context.Context, e agent.Event) error {
	if rp == nil || e.Request == nil {
		return fmt.Errorf("hubrun: unexpected %s event", e.Type)
	}
	return rp.enc.Encode(agent.Serve(ctx, rp.stores, *e.Request))
}

// close ends the agent's stdin (it asks nothing more after job-end).
func (rp *replies) close() {
	if rp != nil {
		rp.once.Do(func() { rp.pw.Close() })
	}
}

// seed copies Seed into the box's workspace (the agent unpacks it there).
func (r *Runner) seed(ctx context.Context, h hub.Handle) error {
	if r.cfg.Seed == "" {
		return nil
	}
	if ents, err := os.ReadDir(r.cfg.Seed); err != nil || len(ents) == 0 {
		return nil //nolint:nilerr // nothing to copy
	}
	pr, pw := io.Pipe()
	go func() { pw.CloseWithError(pack.Pack(pw, []string{r.cfg.Seed})) }()
	err := boxPacker{r: r, h: h}.Unpack(ctx, pr, []string{r.cfg.Workdir})
	pr.Close()
	if err != nil {
		return fmt.Errorf("workspace %s: %w", r.cfg.Seed, err)
	}
	return nil
}
