package sandbox

import "context"

// Select returns the first backend in allow (preference order) that is
// registered, passes Preflight and provides every required property. It
// never downgrades: when none qualifies it returns an *UnavailableError
// (errors.Is ErrIsolationUnavailable) listing, per backend, what is missing.
// Backends not in allow are never used.
func Select(ctx context.Context, reg *Registry, required PropertySet, allow []string) (Backend, error) {
	var rejected []Rejection
	for _, name := range allow {
		b, ok := reg.Get(name)
		if !ok {
			rejected = append(rejected, Rejection{Backend: name, Reason: "not registered"})
			continue
		}
		rej := Rejection{Backend: name, Missing: b.Properties().Missing(required)}
		if err := b.Preflight(ctx); err != nil {
			rej.Reason = "unavailable: " + err.Error()
		}
		if rej.Missing.Len() == 0 && rej.Reason == "" {
			return b, nil
		}
		rejected = append(rejected, rej)
	}
	return nil, &UnavailableError{Required: required, Rejections: rejected}
}
