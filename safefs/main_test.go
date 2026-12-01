package safefs

import (
	"fmt"
	"os"
	"testing"

	"github.com/bigbadbyte/runbox/internal/testenv"
)

// As root, these tests really unmount and delete: refuse to run at all
// outside a disposable container.
func TestMain(m *testing.M) {
	if err := testenv.Gate("safefs"); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	os.Exit(m.Run())
}
