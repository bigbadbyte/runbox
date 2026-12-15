package main

import (
	"net"
	"net/url"
	"os"
	"testing"
	"time"
)

func TestDB(t *testing.T) {
	u, err := url.Parse(os.Getenv("DATABASE_URL"))
	if err != nil || u.Host == "" {
		t.Skip("no DATABASE_URL")
	}
	c, err := net.DialTimeout("tcp", u.Host, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	c.Close()
}
