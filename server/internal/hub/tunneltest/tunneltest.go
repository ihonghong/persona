// Package tunneltest provides network fixtures for the mesh link tunnel tests (docs/server/mesh.md "Link tunnel through
// a member"): a test CA, a PROXY protocol v2 forwarder, a raw CONNECT client, a fake resident node, and a computer's
// network and persona-link run for the entry hub tests.
//
//persona:layer testkit
package tunneltest

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/link"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/proxyproto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/transcript"
)

// Certs is a test root CA and a CA-signed ECDSA P-256 leaf certificate for 127.0.0.1 / localhost.
type Certs struct {
	RootPool *x509.CertPool
	CertFile string
	KeyFile  string
	Cert     tls.Certificate
}

// NewCerts makes them for cn, the leaf in t's temporary directory.
func NewCerts(t *testing.T, cn string) Certs {
	t.Helper()
	now := time.Now()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "Persona Test CA " + cn},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}

	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	leafTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(2),
		Subject:               pkix.Name{CommonName: cn},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		DNSNames:              []string{"localhost"},
		IPAddresses:           []net.IP{net.ParseIP("127.0.0.1")},
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leafTmpl, caCert, &leafKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	certPEM := append(
		pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: leafDER}),
		pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})...,
	)
	keyDER, err := x509.MarshalPKCS8PrivateKey(leafKey)
	if err != nil {
		t.Fatal(err)
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
	certFile := filepath.Join(dir, "server.crt")
	keyFile := filepath.Join(dir, "server.key")
	if err := os.WriteFile(certFile, certPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, keyPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	cert, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(caCert)
	return Certs{RootPool: pool, CertFile: certFile, KeyFile: keyFile, Cert: cert}
}

// ProxyV2Forwarder simulates a layer-4 forwarder that prepends PROXY protocol v2 with a public client IP
// and relays raw TCP bytes to target without terminating TLS. If observer is non-nil, every raw relayed byte is copied to it.
func ProxyV2Forwarder(t *testing.T, target string, clientIP netip.Addr, observer io.Writer) (addr string, closeFn func()) {
	t.Helper()
	ln, err := osproc.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	conns := map[net.Conn]struct{}{}
	track := func(c net.Conn) {
		mu.Lock()
		conns[c] = struct{}{}
		mu.Unlock()
	}
	untrack := func(c net.Conn) {
		mu.Lock()
		delete(conns, c)
		mu.Unlock()
	}
	go func() {
		for {
			in, err := ln.Accept()
			if err != nil {
				return
			}
			wg.Add(1)
			go func(in net.Conn) {
				defer wg.Done()
				track(in)
				defer func() {
					untrack(in)
					_ = in.Close()
				}()
				out, err := net.DialTimeout("tcp", target, 5*time.Second)
				if err != nil {
					return
				}
				track(out)
				defer func() {
					untrack(out)
					_ = out.Close()
				}()
				srcPort := uint16(40000)
				if ta, ok := in.RemoteAddr().(*net.TCPAddr); ok && ta.Port > 0 && ta.Port <= 65535 {
					srcPort = uint16(ta.Port)
				}
				dstAP := netip.MustParseAddrPort("127.0.0.1:443")
				if ta, ok := out.RemoteAddr().(*net.TCPAddr); ok {
					if ip, ok := netip.AddrFromSlice(ta.IP); ok {
						dstAP = netip.AddrPortFrom(ip.Unmap(), uint16(ta.Port))
					}
				}
				hdr := proxyproto.AppendV2(nil, netip.AddrPortFrom(clientIP, srcPort), dstAP)
				if _, err := out.Write(hdr); err != nil {
					return
				}
				var wIn io.Writer = out
				var wOut io.Writer = in
				if observer != nil {
					wIn = io.MultiWriter(out, observer)
					wOut = io.MultiWriter(in, observer)
				}
				done := make(chan struct{}, 2)
				go func() { _, _ = io.Copy(wIn, in); done <- struct{}{} }()
				go func() { _, _ = io.Copy(wOut, out); done <- struct{}{} }()
				<-done
				_ = in.Close()
				_ = out.Close()
				<-done
			}(in)
		}
	}()
	var once sync.Once
	stop := func() {
		once.Do(func() {
			_ = ln.Close()
			mu.Lock()
			for c := range conns {
				_ = c.Close()
			}
			mu.Unlock()
			wg.Wait()
		})
	}
	t.Cleanup(stop)
	return ln.Addr().String(), stop
}

// ResidentNode serves Persona node JSON-line RPC over a real Unix socket for persona-link to dial.
func ResidentNode(t *testing.T, uid, sessionID, sessionTitle string, transcriptLines []string) (sockPath string, gotSent func() []string) {
	t.Helper()
	// A short directory, not t.TempDir(): a long subtest name under the test runner's TMPDIR passes sun_path's limit.
	dir, err := os.MkdirTemp("", "rn")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sockPath = filepath.Join(dir, "node-attach.sock")
	ln, err := osproc.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var sent []string
	rawTranscript := []byte(strings.Join(transcriptLines, "\n") + "\n")
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				p := rpc.New("test-resident-node", c)
				p.OnRequest = func(rctx context.Context, method string, params json.RawMessage) (any, error) {
					switch method {
					case "node.info":
						return proto.NodeInfo{
							MachineUID:   uid,
							Hostname:     "synthetic-mac",
							OS:           "darwin",
							Arch:         "arm64",
							Home:         "/synthetic",
							Version:      "test",
							Protocol:     nodeproto.Version,
							ProtocolMin:  nodeproto.MinManagerVersion,
							Capabilities: []string{nodeproto.Sessions, devicewire.CreationCapability, devicewire.ProjectionCapability, devicewire.AgyProjectionCapability},
						}, nil
					case "sessions.list":
						return map[string]any{
							"sessions": []proto.Session{{
								SessionID: sessionID,
								Title:     sessionTitle,
								Agent:     "antigravity",
								Status:    "idle",
								Cwd:       "/synthetic/work",
								UpdatedAt: time.Now().UTC(),
							}},
						}, nil
					case "session.send":
						var req struct {
							Text string `json:"text"`
						}
						_ = json.Unmarshal(params, &req)
						mu.Lock()
						sent = append(sent, req.Text)
						mu.Unlock()
						return map[string]any{"ok": true}, nil
					case devicewire.ProjectionMethod:
						var req devicewire.ShareProjectionRequest
						if err := json.Unmarshal(params, &req); err != nil {
							return nil, err
						}
						return transcript.ProjectShareBytes(rctx, rawTranscript, "source:"+string(req.SessionID), req.Incarnation, req.Previous)
					default:
						return map[string]any{}, nil
					}
				}
				_ = p.Serve(ctx, c)
			}(c)
		}
	}()
	t.Cleanup(func() {
		cancel()
		_ = ln.Close()
	})
	return sockPath, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string{}, sent...)
	}
}

// Connect sends a raw CONNECT for reqLine with Host hostHeader to addr (over TLS with tlsCfg, when set).
func Connect(t *testing.T, addr string, tlsCfg *tls.Config, reqLine, hostHeader string) (int, net.Conn, *bufio.Reader) {
	t.Helper()
	status, _, conn, br := ConnectResp(t, addr, tlsCfg, reqLine, hostHeader)
	return status, conn, br
}

// ConnectResp is Connect with the response's header.
func ConnectResp(t *testing.T, addr string, tlsCfg *tls.Config, reqLine, hostHeader string) (int, http.Header, net.Conn, *bufio.Reader) {
	t.Helper()
	raw, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		t.Fatalf("dial %s: %v", addr, err)
	}
	var conn net.Conn = raw
	if tlsCfg != nil {
		tc := tls.Client(raw, tlsCfg)
		if err := tc.Handshake(); err != nil {
			_ = raw.Close()
			t.Fatalf("TLS handshake %s: %v", addr, err)
		}
		conn = tc
	}
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	rawReq := fmt.Sprintf("CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", reqLine, hostHeader)
	if _, err := io.WriteString(conn, rawReq); err != nil {
		_ = conn.Close()
		t.Fatalf("write CONNECT: %v", err)
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodConnect})
	if err != nil {
		_ = conn.Close()
		t.Fatalf("read CONNECT response: %v", err)
	}
	_ = conn.SetDeadline(time.Time{})
	return resp.StatusCode, resp.Header, conn, br
}

// Network is a computer's network: it reaches the entry hub under its public name, and the center only while
// CenterOpen is set. Every TCP connection persona-link opens goes through it, counted by where it went.
type Network struct {
	entryName   string // host:port, as the center names the entry hub
	entryAddr   atomic.Value
	centerAddrs []string
	CenterOpen  atomic.Bool
	EntryDown   atomic.Bool
	EntryDials  atomic.Int32
	CenterDials atomic.Int32
}

// NewNetwork puts persona-link on that network until t ends: entryName leads to entryAddr, and centerAddrs are the
// center's addresses.
func NewNetwork(t *testing.T, entryName, entryAddr string, centerAddrs ...string) *Network {
	t.Helper()
	n := &Network{entryName: entryName, centerAddrs: centerAddrs}
	n.entryAddr.Store(entryAddr)
	t.Cleanup(link.UseDialerForTesting(n.dial))
	return n
}

// MoveEntry: the entry hub's name leads to addr now.
func (n *Network) MoveEntry(addr string) { n.entryAddr.Store(addr) }

func (n *Network) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	d := &net.Dialer{Timeout: 5 * time.Second}
	host, _, _ := net.SplitHostPort(addr)
	switch {
	case addr == n.entryName:
		n.EntryDials.Add(1)
		if n.EntryDown.Load() {
			return nil, &net.OpError{Op: "dial", Net: network, Err: syscall.ECONNREFUSED}
		}
		return d.DialContext(ctx, network, n.entryAddr.Load().(string))
	case slices.Contains(n.centerAddrs, addr):
		n.CenterDials.Add(1)
		if n.CenterOpen.Load() {
			return d.DialContext(ctx, network, addr)
		}
		return nil, &net.OpError{Op: "dial", Net: network, Err: syscall.EHOSTUNREACH}
	case strings.HasSuffix(host, ".persona.invalid"):
		return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
	}
	return nil, &net.OpError{Op: "dial", Net: network, Err: syscall.ENETUNREACH}
}

// RunLink runs persona-link on path, with node as the resident node, until t ends: its statuses come on the channel,
// and last is the latest one.
func RunLink(t *testing.T, path, node string) (statuses chan link.Status, last func() link.Status) {
	t.Helper()
	statuses = make(chan link.Status, 512)
	var latest atomic.Value
	latest.Store(link.Status{})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = link.Run(ctx, link.Options{Path: path, Target: node, Version: "test", PingEvery: 300 * time.Millisecond,
			PingTimeout: 2 * time.Second, PairCheck: 50 * time.Millisecond, Status: func(s link.Status) {
				latest.Store(s)
				select {
				case statuses <- s:
				default:
				}
			}})
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	return statuses, func() link.Status { return latest.Load().(link.Status) }
}

// WaitStatus is the first status on ch that ok takes, within 30 seconds.
func WaitStatus(t *testing.T, ch chan link.Status, what string, ok func(link.Status) bool) link.Status {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	for {
		select {
		case s := <-ch:
			if ok(s) {
				return s
			}
		case <-ctx.Done():
			t.Fatalf("no status: %s", what)
		}
	}
}

// LinkedToNode: the hub took the link and got through to the computer's node over it.
func LinkedToNode(s link.Status) bool { return s.State == "connected" && s.Node == "online" }
