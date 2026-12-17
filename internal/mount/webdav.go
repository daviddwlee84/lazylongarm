package mount

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

func socketTransport(socket string) *http.Transport {
	return &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	}, DisableKeepAlives: true}
}

// An unavailable or incomplete stats result can never authorize discarding
// writeback state. The HTTP gateway separately tracks unclosed requests.
func checkVFS(runtime string, rw bool) error {
	client := http.Client{Transport: socketTransport(filepath.Join(runtime, "rc")), Timeout: 2 * time.Second}
	res, err := client.Post("http://localhost/vfs/stats", "application/json", strings.NewReader("{}"))
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("rclone vfs/stats: %s", res.Status)
	}
	var stats struct {
		Opt struct {
			ReadOnly  *bool
			CacheMode *int
		}
		DiskCache struct {
			UploadsQueued, UploadsInProgress, ErroredFiles *int
			OutOfSpace                                     *bool
		}
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&stats); err != nil {
		return err
	}
	if stats.Opt.ReadOnly == nil || *stats.Opt.ReadOnly == rw {
		return errors.New("rclone access mode not confirmed")
	}
	if !rw {
		return nil
	}
	d := stats.DiskCache
	if stats.Opt.CacheMode == nil || *stats.Opt.CacheMode != 2 || d.UploadsQueued == nil || d.UploadsInProgress == nil || d.ErroredFiles == nil || d.OutOfSpace == nil {
		return errors.New("cannot confirm rclone write cache status")
	}
	if *d.OutOfSpace || *d.ErroredFiles != 0 || *d.UploadsQueued != 0 || *d.UploadsInProgress != 0 {
		return fmt.Errorf("write cache: %d queued, %d uploading, %d errors, out of space: %t", *d.UploadsQueued, *d.UploadsInProgress, *d.ErroredFiles, *d.OutOfSpace)
	}
	return nil
}

// Only the authenticated gateway is reachable over TCP. rclone and its RC
// interface live on separate sockets in a private directory.
type gateway struct {
	readOnly bool
	password string
	server   *http.Server
	mu       sync.Mutex
	draining bool
	requests int
}

func (g *gateway) beginDrain() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.draining = true
	return g.requests == 0
}
func (g *gateway) handler(host string, upstream http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		if r.Host != host || !ok || user != "finder" || subtle.ConstantTimeCompare([]byte(pass), []byte(g.password)) != 1 {
			w.Header().Set("WWW-Authenticate", `Basic realm="Longarm Finder"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if g.readOnly {
			switch r.Method {
			case "GET", "HEAD", "OPTIONS", "PROPFIND":
			default:
				w.WriteHeader(http.StatusForbidden)
				return
			}
		}
		g.mu.Lock()
		if g.draining {
			g.mu.Unlock()
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		g.requests++
		g.mu.Unlock()
		defer func() { g.mu.Lock(); g.requests--; g.mu.Unlock() }()
		r.Header.Del("Authorization")
		upstream.ServeHTTP(w, r)
	})
}
func serveDAV(runtime string, rw bool) (*gateway, string, error) {
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, "", err
	}
	host := l.Addr().String()
	proxy := httputil.NewSingleHostReverseProxy(&url.URL{Scheme: "http", Host: host})
	proxy.Transport = socketTransport(filepath.Join(runtime, "dav"))
	proxy.ErrorLog = log.New(io.Discard, "", 0)
	g := &gateway{password: rand.Text(), readOnly: !rw}
	g.server = &http.Server{Handler: g.handler(host, proxy), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: time.Minute, ErrorLog: proxy.ErrorLog}
	go g.server.Serve(l)
	return g, "http://" + host + "/", nil
}
