package hubrun

import (
	"fmt"
	"maps"
	"slices"

	"github.com/bigbadbyte/runbox/hub"
	"github.com/bigbadbyte/runbox/run/internal/eval"
	"github.com/bigbadbyte/runbox/spec"
	"github.com/bigbadbyte/runbox/spec/expr"
)

// imageAuth maps container or service credentials ({username, password},
// usually from secrets.*) to the hub job's image credentials; none = nil.
// Errors name keys only, never values.
func imageAuth(creds map[string]spec.String, env *expr.Env) (*hub.ImageAuth, error) {
	if len(creds) == 0 {
		return nil, nil
	}
	for _, k := range slices.Sorted(maps.Keys(creds)) {
		if k != "username" && k != "password" {
			return nil, fmt.Errorf("%w: key %q (username, password)", ErrUnsupported, k)
		}
	}
	v, err := eval.Map(creds, env)
	if err != nil {
		return nil, err
	}
	if v["username"] == "" || v["password"] == "" {
		return nil, fmt.Errorf("username and password are both required")
	}
	return &hub.ImageAuth{Username: v["username"], Password: v["password"]}, nil
}
