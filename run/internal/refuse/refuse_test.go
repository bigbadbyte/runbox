package refuse

import (
	"errors"
	"strings"
	"testing"

	"github.com/bigbadbyte/runbox/spec"
)

func TestRules(t *testing.T) {
	all := []Rule{Services, Container, ContainerExtras, Volumes, Caches, Sandbox, Preset, Resources, Uses}
	if err := Check("x", &spec.Job{ID: "a"}, all...); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		job  *spec.Job
		rule Rule
	}{
		{&spec.Job{Services: map[string]*spec.Container{"db": {}}}, Services},
		{&spec.Job{Container: &spec.Container{}}, Container},
		{&spec.Job{Container: &spec.Container{Options: spec.String{Value: "--x"}}}, ContainerExtras},
		{&spec.Job{Ext: spec.JobExt{Volumes: []*spec.Volume{{}}}}, Volumes},
		{&spec.Job{Ext: spec.JobExt{Caches: []*spec.Cache{{}}}}, Caches},
		{&spec.Job{Ext: spec.JobExt{Sandbox: &spec.Sandbox{}}}, Sandbox},
		{&spec.Job{Ext: spec.JobExt{Sandbox: &spec.Sandbox{Preset: spec.String{Value: "p"}}}}, Preset},
		{&spec.Job{Ext: spec.JobExt{Resources: &spec.Resources{}}}, Resources},
		{&spec.Job{Uses: spec.String{Value: "./w.yml"}}, Uses},
	} {
		c.job.ID = "j"
		err := Check("local", c.job, c.rule)
		if !errors.Is(err, ErrUnsupported) || !strings.Contains(err.Error(), "runner local, job j: "+c.rule.What) {
			t.Errorf("%s: %v", c.rule.What, err)
		}
	}
	if ContainerExtras.Has(&spec.Job{Container: &spec.Container{Image: spec.String{Value: "i"}}}) {
		t.Fatal("image alone is not an extra")
	}
}
