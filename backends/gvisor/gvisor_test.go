package gvisor_test

import (
	"testing"

	"github.com/bigbadbyte/runbox/backends/gvisor"
	"github.com/bigbadbyte/runbox/sandboxtest"
)

func TestContract(t *testing.T) { sandboxtest.Contract(t, sandboxtest.EngineHarness(gvisor.New)) }
