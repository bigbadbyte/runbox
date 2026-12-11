package agent

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
)

// loopback answers each request event by Serve on t, through a pipe that
// plays the agent's stdin.
func loopback(t Transfers, mangle func(*Reply)) *Remote {
	pr, pw := io.Pipe()
	sink := SinkFunc(func(e Event) error {
		if e.Type != EvRequest || e.Request == nil {
			return errors.New("not a request")
		}
		rep := Serve(context.Background(), t, *e.Request)
		if mangle != nil {
			mangle(&rep)
		}
		go json.NewEncoder(pw).Encode(rep) //nolint:errcheck // test pipe
		return nil
	})
	return NewRemote(sink, json.NewDecoder(pr), []string{StoreCaches})
}

func TestRemote(t *testing.T) {
	c := newCaches("k-1")
	r := loopback(c, nil)
	ctx := context.Background()
	if k, err := r.RestoreCache(ctx, "k-2", []string{"k-"}, []string{"/p"}); k != "k-1" || err != nil {
		t.Fatal(k, err)
	}
	if err := r.SaveCache(ctx, "k-2", []string{"/p"}); err != nil || c.paths["k-2"][0] != "/p" {
		t.Fatal(err, c.paths)
	}
	if err := r.SaveCache(ctx, "k-2", nil); !errors.Is(err, ErrCacheExists) {
		t.Fatal(err)
	}
	c.saveErr = errBoom
	if err := r.SaveCache(ctx, "k-3", nil); err == nil || err.Error() != "boom" {
		t.Fatal(err)
	}
}

func TestRemoteErrors(t *testing.T) {
	ctx := context.Background()
	if err := loopback(nil, nil).SaveCache(ctx, "k", nil); err == nil || !strings.Contains(err.Error(), "no stores") {
		t.Fatal(err)
	}
	if err := loopback(newCaches(), func(r *Reply) { r.ID = 99 }).SaveCache(ctx, "k", nil); err == nil {
		t.Fatal("id")
	}
	sinkErr := NewRemote(SinkFunc(func(Event) error { return errBoom }), json.NewDecoder(strings.NewReader("")), nil)
	if err := sinkErr.SaveCache(ctx, "k", nil); !errors.Is(err, errBoom) {
		t.Fatal(err)
	}
	eof := NewRemote(SinkFunc(func(Event) error { return nil }), json.NewDecoder(strings.NewReader("")), nil)
	if _, err := eof.RestoreCache(ctx, "k", nil, nil); err == nil {
		t.Fatal("eof")
	}
	if rep := Serve(ctx, newCaches(), TransferRequest{Op: "nope"}); !strings.Contains(rep.Error, "unknown") {
		t.Fatal(rep)
	}
}

func TestRemoteArtifacts(t *testing.T) {
	c := artifactStore("old")
	r := loopback(c, nil)
	ctx := context.Background()
	if !r.Has(StoreCaches) || r.Has(StoreArtifacts) {
		t.Fatal("has")
	}
	if err := r.PutArtifact(ctx, "a", "/root", []string{"f"}); err != nil || strings.Join(c.arts.files["a"], ",") != "/root,f" {
		t.Fatal(err, c.arts.files)
	}
	if err := r.PutArtifact(ctx, "a", "/root", nil); !errors.Is(err, ErrArtifactExists) {
		t.Fatal(err)
	}
	if err := r.GetArtifact(ctx, "a", "/d"); err != nil || c.arts.gets[0] != "a>/d" {
		t.Fatal(err, c.arts.gets)
	}
	if err := r.GetArtifact(ctx, "none", "/d"); !errors.Is(err, ErrArtifactNotFound) {
		t.Fatal(err)
	}
	if names, err := r.ListArtifacts(ctx); err != nil || strings.Join(names, ",") != "old,a" {
		t.Fatal(names, err)
	}
	if rep := Serve(ctx, c, TransferRequest{Op: OpArtifactGet, Name: "a"}); !strings.Contains(rep.Error, "one directory") {
		t.Fatal(rep)
	}
}
