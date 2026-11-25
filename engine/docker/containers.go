package docker

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/filters"
	"github.com/docker/docker/api/types/image"

	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/engine"
)

// notFound wraps a Docker "no such object" error with engine.ErrNotFound.
func notFound(err error) error {
	if err != nil && cerrdefs.IsNotFound(err) {
		return fmt.Errorf("%w: %w", engine.ErrNotFound, err)
	}
	return err
}

// Inspect implements engine.Containers.
func (d *Docker) Inspect(ctx context.Context, id string) (engine.State, error) {
	insp, err := d.c.ContainerInspect(ctx, id)
	if err != nil {
		return engine.State{}, notFound(err)
	}
	st := engine.State{ID: insp.ID, Name: strings.TrimPrefix(insp.Name, "/")}
	if insp.Config != nil {
		st.Labels = insp.Config.Labels
	}
	st.Running = insp.State != nil && insp.State.Running
	return st, nil
}

// List implements engine.Containers: running or not, every label matched
// by the daemon.
func (d *Docker) List(ctx context.Context, match map[string]string) ([]engine.State, error) {
	f := filters.NewArgs()
	for k, v := range match {
		f.Add("label", k+"="+v)
	}
	cs, err := d.c.ContainerList(ctx, container.ListOptions{All: true, Filters: f})
	if err != nil {
		return nil, err
	}
	out := make([]engine.State, 0, len(cs))
	for _, c := range cs {
		name := ""
		if len(c.Names) > 0 {
			name = strings.TrimPrefix(c.Names[0], "/")
		}
		out = append(out, engine.State{ID: c.ID, Name: name, Labels: c.Labels, Running: c.State == container.StateRunning})
	}
	return out, nil
}

// Stop implements engine.Containers.
func (d *Docker) Stop(ctx context.Context, id string, grace time.Duration) error {
	secs := int(grace.Round(time.Second) / time.Second)
	return notFound(d.c.ContainerStop(ctx, id, container.StopOptions{Timeout: &secs}))
}

// Remove implements engine.Containers.
func (d *Docker) Remove(ctx context.Context, id string) error {
	return notFound(d.c.ContainerRemove(ctx, id, container.RemoveOptions{Force: true, RemoveVolumes: true}))
}

// Wait implements engine.Containers.
func (d *Docker) Wait(ctx context.Context, id string) (int, error) {
	okC, errC := d.c.ContainerWait(ctx, id, container.WaitConditionNotRunning)
	select {
	case r := <-okC:
		if r.Error != nil && r.Error.Message != "" {
			return 0, errors.New(r.Error.Message)
		}
		return int(r.StatusCode), nil
	case err := <-errC:
		return 0, notFound(err)
	}
}

// Runtimes implements engine.Daemon.
func (d *Docker) Runtimes(ctx context.Context) ([]string, error) {
	info, err := d.c.Info(ctx)
	if err != nil {
		return nil, fmt.Errorf("docker info: %w", err)
	}
	names := make([]string, 0, len(info.Runtimes))
	for n := range info.Runtimes {
		names = append(names, n)
	}
	slices.Sort(names)
	return names, nil
}

// EnsureImage implements engine.Daemon: present, or pulled anonymously.
func (d *Docker) EnsureImage(ctx context.Context, ref string) error {
	_, err := d.c.ImageInspect(ctx, ref)
	if err == nil {
		return nil
	}
	if !cerrdefs.IsNotFound(err) {
		return fmt.Errorf("inspect %s: %w", ref, err)
	}
	rc, err := d.c.ImagePull(ctx, ref, image.PullOptions{})
	if err != nil {
		return fmt.Errorf("%s not present, and pulling it failed: %w", ref, err)
	}
	_, _ = io.Copy(io.Discard, rc)
	_ = rc.Close()
	if _, err := d.c.ImageInspect(ctx, ref); err != nil {
		return fmt.Errorf("%s not present after the pull: %w", ref, err)
	}
	return nil
}
