package refuse

import (
	"errors"
	"strings"
	"testing"

	"github.com/bigbadbyte/runbox/spec"
)

func TestRules(t *testing.T) {
	all := []Rule{Services, Container, ContainerPorts, ContainerVolumes, ContainerOptions, ContainerCredentials, Volumes, Caches, Sandbox,
		Preset, Resources, Uses}
	if err := Check("x", &spec.Job{ID: "a"}, all...); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		job  *spec.Job
		rule Rule
	}{
		{&spec.Job{Services: map[string]*spec.Container{"db": {}}}, Services},
		{&spec.Job{Container: &spec.Container{}}, Container},
		{&spec.Job{Container: &spec.Container{Options: spec.String{Value: "--x"}}}, ContainerOptions},
		{&spec.Job{Container: &spec.Container{Ports: []spec.String{{Value: "80"}}}}, ContainerPorts},
		{&spec.Job{Container: &spec.Container{Volumes: []spec.String{{Value: "/a:/b"}}}}, ContainerVolumes},
		{&spec.Job{Container: &spec.Container{Credentials: map[string]spec.String{"username": {Value: "u"}}}}, ContainerCredentials},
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
	c := &spec.Job{Container: &spec.Container{Image: spec.String{Value: "i"}, Env: map[string]spec.String{"A": {Value: "1"}}}}
	if err := Check("x", c, ContainerPorts, ContainerVolumes, ContainerOptions, ContainerCredentials); err != nil {
		t.Fatal("image and env are no container extras:", err)
	}
}
