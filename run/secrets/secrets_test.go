package secrets

import (
	"context"
	"os"
	"strings"
	"testing"
)

func files(m map[string]string) func(string) ([]byte, error) {
	return func(p string) ([]byte, error) {
		s, ok := m[p]
		if !ok {
			return nil, os.ErrNotExist
		}
		return []byte(s), nil
	}
}

func TestLoad(t *testing.T) {
	read := files(map[string]string{"a": "# c\n\nA=1\nB=x=y\n", "b": "A=2\n"})
	got, err := Load(context.Background(), File{"a", read}, File{"b", read}, Env{[]string{"E"}, map[string]string{"E": "e"}})
	if err != nil || len(got) != 3 || got["A"] != "2" || got["B"] != "x=y" || got["E"] != "e" {
		t.Fatal(got, err)
	}
}

func TestErrors(t *testing.T) {
	read := files(map[string]string{"bad": "ok=1\nnokey\n", "empty": "=v\n"})
	for _, c := range []struct {
		src  Source
		want string
	}{
		{File{"none", read}, "secret file: file does not exist"},
		{File{"bad", read}, "bad:2: want NAME=value"},
		{File{"empty", read}, "empty:1"},
		{Env{[]string{"X"}, nil}, "secret X: not in the environment"},
	} {
		if _, err := Load(context.Background(), c.src); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%v: %v", c.src, err)
		}
	}
}
