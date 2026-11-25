package gvisor_test

import (
	"testing"

	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/backends/gvisor"
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/sandboxtest"
)

func TestContract(t *testing.T) { sandboxtest.Contract(t, sandboxtest.EngineHarness(gvisor.New)) }
