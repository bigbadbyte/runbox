package hostsvc

import (
	"context"
	"net/http"
	"time"
)

// Listen is an announced address: where a service binds and the runner
// subnet behind it (empty if unknown).
type Listen struct {
	Addr   string `json:"addr"`
	Subnet string `json:"subnet,omitempty"`
}

// Announce tells the service behind the control socket sock where to
// listen (rfc GHA-020: with listen: auto only the daemon knows the runner
// network's gateway IP). It returns once the service is bound, or with
// its error.
func Announce(ctx context.Context, sock string, l Listen) error {
	s := newSock(sock, "svc", "announce "+l.Addr+" to "+sock+":", 10*time.Second)
	defer s.hc.Transport.(*http.Transport).CloseIdleConnections()
	return s.do(ctx, http.MethodPut, "/listen", l)
}

// AnnounceAll announces every target (control socket -> address) and
// returns the errors per socket.
func AnnounceAll(ctx context.Context, targets map[string]Listen) map[string]error {
	errs := map[string]error{}
	for sock, l := range targets {
		actx, cancel := context.WithTimeout(ctx, 10*time.Second)
		if err := Announce(actx, sock, l); err != nil {
			errs[sock] = err
		}
		cancel()
	}
	return errs
}
