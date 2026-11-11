package dnsfwd

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"sync"
	"time"
)

// Handler answers one DNS message (Resolver implements it).
type Handler interface {
	Handle(ctx context.Context, src netip.Addr, b []byte, udp bool) []byte
}

// Server serves DNS over UDP and TCP on one address.
type Server struct {
	H Handler
	// MaxInflight bounds concurrent UDP queries (default 1024); beyond it
	// queries are dropped (the client retries) instead of piling up.
	MaxInflight int
}

// Serve runs until ctx ends. udp and tcp are listening sockets on the
// same address (see Listen).
func (s *Server) Serve(ctx context.Context, udp net.PacketConn, tcp net.Listener) error {
	var wg sync.WaitGroup
	errc := make(chan error, 2)
	wg.Add(2)
	go func() { defer wg.Done(); errc <- s.serveUDP(ctx, udp) }()
	go func() { defer wg.Done(); errc <- s.serveTCP(ctx, tcp) }()
	<-ctx.Done()
	_ = udp.Close()
	_ = tcp.Close()
	wg.Wait()
	close(errc)
	for err := range errc {
		if err != nil && !errors.Is(err, net.ErrClosed) {
			return err
		}
	}
	return nil
}

func (s *Server) serveUDP(ctx context.Context, pc net.PacketConn) error {
	limit := s.MaxInflight
	if limit <= 0 {
		limit = 1024
	}
	sem := make(chan struct{}, limit)
	for {
		buf := make([]byte, 65535)
		n, addr, err := pc.ReadFrom(buf)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				continue
			}
			return err
		}
		src, ok := addrOf(addr)
		if !ok {
			continue
		}
		select {
		case sem <- struct{}{}:
		default:
			continue // overloaded: drop, the stub resolver retries
		}
		go func(b []byte) {
			defer func() { <-sem }()
			if out := s.H.Handle(ctx, src, b, true); out != nil {
				_, _ = pc.WriteTo(out, addr)
			}
		}(buf[:n])
	}
}

func (s *Server) serveTCP(ctx context.Context, ln net.Listener) error {
	for {
		c, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				continue
			}
			return err
		}
		go s.serveConn(ctx, c)
	}
}

// serveConn answers length-prefixed queries on one TCP connection (idle
// timeout 10s, at most 100 queries).
func (s *Server) serveConn(ctx context.Context, c net.Conn) {
	defer c.Close()
	src, ok := addrOf(c.RemoteAddr())
	if !ok {
		return
	}
	for i := 0; i < 100; i++ {
		_ = c.SetDeadline(time.Now().Add(10 * time.Second))
		b, err := readTCP(c)
		if err != nil {
			return
		}
		out := s.H.Handle(ctx, src, b, false)
		if out == nil || writeTCP(c, out) != nil {
			return
		}
	}
}

func addrOf(a net.Addr) (netip.Addr, bool) {
	switch v := a.(type) {
	case *net.UDPAddr:
		ip, ok := netip.AddrFromSlice(v.IP)
		return ip.Unmap(), ok
	case *net.TCPAddr:
		ip, ok := netip.AddrFromSlice(v.IP)
		return ip.Unmap(), ok
	}
	return netip.Addr{}, false
}
