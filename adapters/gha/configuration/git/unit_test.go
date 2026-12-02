package git

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"

	"github.com/bigbadbyte/runbox/adapters/gha/configuration"
)

// fakeTransport serves a fixed advertisement and answers requests via fn.
type fakeTransport struct {
	adv    []byte
	advErr error
	fn     func(body []byte) ([]byte, error)
}

func (f *fakeTransport) advertise(context.Context) (io.ReadCloser, error) {
	if f.advErr != nil {
		return nil, f.advErr
	}
	return io.NopCloser(bytes.NewReader(f.adv)), nil
}

func (f *fakeTransport) request(_ context.Context, body []byte) (io.ReadCloser, error) {
	b, err := f.fn(body)
	if err != nil {
		return nil, err
	}
	return io.NopCloser(bytes.NewReader(b)), nil
}

func pkts(lines ...string) []byte {
	var b bytes.Buffer
	for _, l := range lines {
		b.Write(pktLine(l + "\n"))
	}
	b.Write(flush())
	return b.Bytes()
}

func packResponse(pack []byte) []byte {
	var b bytes.Buffer
	b.Write(pktLine("packfile\n"))
	b.Write(pktLine("\x01" + string(pack)))
	b.Write(flush())
	return b.Bytes()
}

var v2adv = pkts("version 2", "fetch=shallow filter", "ls-refs")

func TestHandshakeErrors(t *testing.T) {
	cases := map[string]*fakeTransport{
		"advertise": {advErr: errors.New("boom")},
		"bad pkt":   {adv: []byte("zzzz")},
		"not v2":    {adv: pkts("fetch=filter")},
		"no filter": {adv: pkts("version 2", "fetch=shallow")},
	}
	for name, tr := range cases {
		if err := (&fetcher{t: tr}).handshake(context.Background()); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	f := &fetcher{t: &fakeTransport{adv: pkts("version 2", "fetch=filter", "object-format=sha256")}}
	if err := f.handshake(context.Background()); err != nil || f.hash != sha256Algo {
		t.Fatal(err, f.hash)
	}
	if c := f.baseCaps(); len(c) != 2 || c[1] != "object-format=sha256" {
		t.Fatal(c)
	}
}

// fixture: a commit whose tree holds a.yaml, reached through two tags.
type fixture struct {
	commit, tag1, tag2, blobID string
	meta, blob                 []byte
}

func newFixture(h hashAlgo) fixture {
	var fx fixture
	fx.blob = []byte("k: v\n")
	fx.blobID = h.id(objBlob, fx.blob)
	raw := mustHex(fx.blobID)
	tree := append([]byte("100644 a.yaml\x00"), raw...)
	treeID := h.id(objTree, tree)
	commit := []byte("tree " + treeID + "\nauthor x\n\nmsg\n")
	fx.commit = h.id(objCommit, commit)
	tag1 := []byte("object " + fx.commit + "\ntype commit\n")
	fx.tag1 = h.id(objTag, tag1)
	tag2 := []byte("object " + fx.tag1 + "\ntype tag\n")
	fx.tag2 = h.id(objTag, tag2)
	var t testing.T
	fx.meta = buildPack(&t, h, []pe{{typ: objTree, data: tree}, {typ: objCommit, data: commit},
		{typ: objTag, data: tag1}, {typ: objTag, data: tag2}})
	return fx
}

func mustHex(s string) []byte {
	var out []byte
	for i := 0; i+1 < len(s); i += 2 {
		var v byte
		for _, c := range s[i : i+2] {
			v <<= 4
			switch {
			case c >= '0' && c <= '9':
				v |= byte(c - '0')
			default:
				v |= byte(c-'a') + 10
			}
		}
		out = append(out, v)
	}
	return out
}

func fixtureTransport(t *testing.T, fx fixture, refID string, blobPack []byte) *fakeTransport {
	return &fakeTransport{adv: v2adv, fn: func(body []byte) ([]byte, error) {
		s := string(body)
		switch {
		case strings.Contains(s, "command=ls-refs"):
			return pkts(refID + " refs/tags/v1 peeled:" + refID), nil
		case strings.Contains(s, "filter blob:none"):
			return packResponse(fx.meta), nil
		}
		return packResponse(blobPack), nil
	}}
}

func TestFetchFileThroughTagChain(t *testing.T) {
	fx := newFixture(sha1Algo)
	blobPack := buildPack(t, sha1Algo, []pe{{typ: objBlob, data: fx.blob}})
	f := &fetcher{t: fixtureTransport(t, fx, fx.tag2, blobPack)}
	b, id, err := f.fetchFile(context.Background(), "v1", "a.yaml")
	if err != nil || string(b) != "k: v\n" || id != fx.tag2 {
		t.Fatal(string(b), id, err)
	}
	other := buildPack(t, sha1Algo, []pe{{typ: objBlob, data: []byte("other")}})
	f = &fetcher{t: fixtureTransport(t, fx, fx.tag2, other)}
	if _, _, err := f.fetchFile(context.Background(), "v1", "a.yaml"); err == nil || !strings.Contains(err.Error(), "missing") {
		t.Fatal("missing blob accepted", err)
	}
	f = &fetcher{t: fixtureTransport(t, fx, fx.tag2, blobPack)}
	if _, _, err := f.fetchFile(context.Background(), "v1", "nope.yaml"); err == nil {
		t.Fatal("missing path accepted")
	}
	f = &fetcher{t: fixtureTransport(t, fx, strings.Repeat("0", 40), blobPack)}
	if _, _, err := f.fetchFile(context.Background(), "v1", "a.yaml"); err == nil {
		t.Fatal("missing commit accepted")
	}
}

func TestFetchFileRequestErrors(t *testing.T) {
	boom := errors.New("boom")
	cases := map[string]func([]byte) ([]byte, error){
		"ls-refs err":  func([]byte) ([]byte, error) { return nil, boom },
		"ls-refs bad":  func([]byte) ([]byte, error) { return []byte("zz"), nil },
		"not found":    func([]byte) ([]byte, error) { return pkts("short", "abc refs/heads/x"), nil },
		"fetch failed": failFetch(nil, boom),
		"fetch bad":    failFetch([]byte("PACKnope"), nil),
	}
	for name, fn := range cases {
		f := &fetcher{t: &fakeTransport{adv: v2adv, fn: fn}}
		if _, _, err := f.fetchFile(context.Background(), "main", "a.yaml"); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	f := &fetcher{t: &fakeTransport{advErr: boom}}
	if _, _, err := f.fetchFile(context.Background(), "", "a"); err == nil {
		t.Fatal("advertise error ignored")
	}
}

func failFetch(resp []byte, err error) func([]byte) ([]byte, error) {
	return func(body []byte) ([]byte, error) {
		if strings.Contains(string(body), "command=ls-refs") {
			return pkts("abc HEAD", "abc refs/heads/main"), nil
		}
		if err != nil {
			return nil, err
		}
		return packResponse(resp), nil
	}
}

func TestCommitTreeOfChain(t *testing.T) {
	objs := map[string]object{}
	for i := 0; i < 6; i++ {
		objs[string(rune('a'+i))] = object{objTag, []byte("object " + string(rune('a'+i+1)) + "\n")}
	}
	if _, err := commitTreeOf(objs, "a"); err == nil || !strings.Contains(err.Error(), "too long") {
		t.Fatal(err)
	}
	objs = map[string]object{"a": {objTag, []byte("type commit\n")}}
	if _, err := commitTreeOf(objs, "a"); err == nil {
		t.Fatal("tag without object accepted")
	}
	if short("abc") != "abc" {
		t.Fatal(short("abc"))
	}
}

func TestSkipToPackfileAndResponse(t *testing.T) {
	if _, err := readFetchResponse(newPktReader(bytes.NewReader(pkts("ERR nope")))); err == nil {
		t.Fatal("ERR accepted")
	}
	if _, err := readFetchResponse(newPktReader(bytes.NewReader(nil))); err == nil {
		t.Fatal("EOF before packfile accepted")
	}
	var b bytes.Buffer
	b.Write(delim())
	b.Write(pktLine("packfile\n"))
	b.Write(delim())
	b.Write(pktLine(""))
	b.Write(pktLine("\x01AB"))
	b.WriteString("zzzz")
	// As in the source: a read error after "packfile" reports kind 0 (==
	// pktFlush) and ends the pack; the pack checksum catches truncation.
	if got, err := readFetchResponse(newPktReader(&b)); err != nil || string(got) != "AB" {
		t.Fatal(string(got), err)
	}
	b.Reset()
	b.Write(pktLine("packfile\n"))
	b.Write(pktLine("\x01AB"))
	if got, err := readFetchResponse(newPktReader(&b)); err != nil || string(got) != "AB" {
		t.Fatal(string(got), err)
	}
}

func TestPackEntryErrors(t *testing.T) {
	h := sha1Algo
	if _, _, err := readEntry([]byte{}, 0, h); err == nil {
		t.Fatal("empty")
	}
	if _, _, err := readEntry([]byte{0xb5}, 0, h); err == nil {
		t.Fatal("truncated header")
	}
	if _, _, err := readEntry([]byte{0x65}, 0, h); err == nil {
		t.Fatal("truncated ofs_delta")
	}
	if _, _, err := readEntry([]byte{0x65, 0x80}, 0, h); err == nil {
		t.Fatal("truncated ofs_delta continuation")
	}
	if _, _, err := readEntry([]byte{0x75, 1, 2}, 0, h); err == nil {
		t.Fatal("truncated ref_delta")
	}
	if _, _, err := readEntry([]byte{0xbf, 0xff, 0xff, 0xff, 0x7f}, 0, h); err == nil {
		t.Fatal("too large")
	}
	if _, _, err := readEntry([]byte{0x35, 'n', 'o', 't', 'z'}, 0, h); err == nil {
		t.Fatal("bad zlib")
	}
	p := buildPack(t, h, []pe{{typ: objBlob, data: []byte("hello")}})
	p[12] = 0x33 // header says 3 bytes, stream holds 5
	if _, _, err := readEntry(p[:len(p)-20], 12, h); err == nil {
		t.Fatal("longer than header")
	}
	p[12] = 0x36 // header says 6 bytes, stream holds 5
	if _, _, err := readEntry(p[:len(p)-20], 12, h); err == nil {
		t.Fatal("shorter than header")
	}
	if v, n := varint([]byte{0x80, 0x80}); v != 0 || n != 2 {
		t.Fatal(v, n)
	}
}

func TestResolveDeltas(t *testing.T) {
	h := sha1Algo
	base := []byte("0123456789")
	baseID := h.id(objBlob, base)
	d := append(append(uvar(10), uvar(3)...), 0x80|0x01|0x10, 2, 3)
	objs, err := resolve([]rawEntry{{offset: 1, typ: objBlob, data: base}, {offset: 2, typ: 7, baseID: baseID, data: d}}, h)
	if err != nil || len(objs) != 2 || string(objs[h.id(objBlob, []byte("234"))].data) != "234" {
		t.Fatal(objs, err)
	}
	if _, err := resolve([]rawEntry{{offset: 2, typ: 7, baseID: "ff", data: d}}, h); err == nil {
		t.Fatal("thin pack accepted")
	}
	if _, err := resolve([]rawEntry{{offset: 2, typ: 6, base: 1, data: d}}, h); err == nil {
		t.Fatal("missing ofs base accepted")
	}
	bad := []byte{10, 3, 0x80 | 0x01, 2}
	if _, err := resolve([]rawEntry{{offset: 1, typ: objBlob, data: base}, {offset: 2, typ: 6, base: 1, data: bad}}, h); err == nil {
		t.Fatal("truncated copy accepted")
	}
	chain := []rawEntry{{offset: 0, typ: objBlob, data: base}}
	for i := 1; i < 60; i++ {
		chain = append(chain, rawEntry{offset: int64(i), typ: 6, base: int64(i - 1), data: append(uvar(10), uvar(10)...)})
	}
	if _, err := resolve(append(chain[1:], chain[0]), h); err == nil {
		t.Fatal("long chain accepted")
	}
	big := append(uvar(10), uvar(maxObject+1)...)
	if _, err := applyDelta(base, big); err == nil {
		t.Fatal("big target accepted")
	}
	if _, err := applyDelta(base, append(append(uvar(10), uvar(0x10000)...), 0x80)); err == nil {
		t.Fatal("size 0 copy (64KiB) out of range accepted")
	}
}

func TestSkipServiceHeader(t *testing.T) {
	read := func(in []byte) (string, error) {
		rc, err := skipServiceHeader(io.NopCloser(bytes.NewReader(in)))
		if err != nil {
			return "", err
		}
		defer rc.Close()
		b, err := io.ReadAll(rc)
		return string(b), err
	}
	hdr := append(pktLine("# service=git-upload-pack\n"), flush()...)
	if got, err := read(append(append([]byte{}, hdr...), pkts("version 2")...)); err != nil || got != string(pkts("version 2")) {
		t.Fatal(got, err)
	}
	if got, err := read(pkts("version 2")); err != nil || got != string(pkts("version 2")) {
		t.Fatal("replay data", got, err)
	}
	if got, err := read([]byte("0000")); err != nil || got != "0000" {
		t.Fatal("replay flush", got, err)
	}
	bad := map[string][]byte{
		"short":     []byte("00"),
		"bad pkt":   []byte("zzzz"),
		"no flush":  append(pktLine("# service=git-upload-pack\n"), pktLine("x")...),
		"truncated": []byte("00ffab"),
	}
	for name, in := range bad {
		if _, err := read(in); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestRegisteredAndTransport(t *testing.T) {
	if _, err := configuration.NewSource("git", map[string]any{"url": "https://h/r", "path": "a"}); err != nil {
		t.Fatal(err)
	}
	if _, err := configuration.NewSource("git", map[string]any{}); err == nil {
		t.Fatal("empty settings accepted")
	}
	s := &Source{URL: "https://h/r", Path: "a", Secret: "tok"}
	tr, err := s.transport()
	if err != nil || tr.(*httpTransport).user != "x-access-token" || tr.(*httpTransport).client == nil {
		t.Fatal(tr, err)
	}
	if _, _, err := (&Source{URL: "ftp://h/r", Path: "a"}).Fetch(context.Background()); err == nil {
		t.Fatal("bad url fetched")
	}
	if httpBase("ftp://x") != "ftp://x" {
		t.Fatal(httpBase("ftp://x"))
	}
	if _, err := FromSettings(map[string]any{"url": "https://h/r", "path": "x", "secretFile": writeTemp(t, "pw\n")}); err != nil {
		t.Fatal(err)
	}
	k, _ := FromSettings(map[string]any{"url": "https://h/r", "path": "x", "secretFile": writeTemp(t, "-----BEGIN PRIVATE KEY-----\n")})
	if !strings.HasSuffix(k.Secret, "\n") {
		t.Fatal("PEM key lost its newline")
	}
}

func writeTemp(t *testing.T, s string) string {
	p := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestSSHTransportSetup(t *testing.T) {
	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	key := pemKey(t, priv)
	kh := writeTemp(t, "")
	cases := map[string]*Source{
		"no knownHosts":  {URL: "ssh://git@h/r", Secret: key},
		"no key":         {URL: "ssh://git@h/r", KnownHosts: kh},
		"bad key":        {URL: "ssh://git@h/r", Secret: "nope", KnownHosts: kh},
		"bad knownHosts": {URL: "ssh://git@h/r", Secret: key, KnownHosts: "/nonexistent/kh"},
	}
	for name, s := range cases {
		if _, err := s.transport(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	tr, err := (&Source{URL: "ssh://h:2222/r", Secret: key, KnownHosts: kh}).transport()
	st, _ := tr.(*sshTransport)
	if err != nil || st.user != "git" || st.addr != "h:2222" {
		t.Fatal(tr, err)
	}
	st.dial = func(context.Context, string, string) (net.Conn, error) { return nil, errors.New("refused") }
	if _, err := st.advertise(context.Background()); err == nil || !strings.Contains(err.Error(), "refused") {
		t.Fatal(err)
	}
}

func TestSSHErrorMessages(t *testing.T) {
	pub, _, _ := ed25519.GenerateKey(rand.Reader)
	k, _ := ssh.NewPublicKey(pub)
	cases := map[string]error{
		"host not in knownHosts": &knownhosts.KeyError{},
		"HOST KEY MISMATCH":      &knownhosts.KeyError{Want: []knownhosts.KnownKey{{Key: k}}},
		"authentication failed":  errors.New("ssh: unable to authenticate"),
		"other":                  errors.New("other"),
	}
	for want, in := range cases {
		if err := sshError("h:22", in); !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", want, err)
		}
	}
	var buf bytes.Buffer
	base := errors.New("base")
	if withStderr(base, &buf) != base {
		t.Fatal("empty stderr changed the error")
	}
	buf.WriteString("fatal: no repo\n")
	if err := withStderr(base, &buf); !errors.Is(err, base) || !strings.Contains(err.Error(), "no repo") {
		t.Fatal(err)
	}
	r := &errOnEOF{r: bytes.NewReader(nil), stderr: &buf}
	if _, err := r.Read(make([]byte, 1)); err == nil || err == io.EOF {
		t.Fatal(err)
	}
}
