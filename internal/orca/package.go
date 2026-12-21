package orca

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Trust the installed desktop's manifest, never a checksum supplied by
// the download cache. Include only the files named by the manifest.
func (s *Server) packageWindows(ctx context.Context) ([]byte, error) {
	root, cache := s.paths()
	target := "win32-x64"
	if s.Node.Arch == "arm64" {
		target = "win32-arm64"
	}
	var manifest struct {
		CommonSha256        map[string]string
		PackagedCommonPaths map[string]string
		Targets             map[string]struct{ Files map[string]string }
	}
	b, e := os.ReadFile(filepath.Join(root, "orcad-template", "orcad-template.json"))
	if e != nil || json.Unmarshal(b, &manifest) != nil || len(manifest.Targets[target].Files) == 0 || len(manifest.CommonSha256) == 0 {
		return nil, errors.New("missing Orca desktop manifest; check --resources")
	}
	files := manifest.CommonSha256
	for k, v := range manifest.Targets[target].Files {
		files[k] = v
	}
	dirs, _ := filepath.Glob(filepath.Join(cache, target, "*"))
	// Try the installed template after any preassembled caches.
	dirs = append([]string{""}, dirs...)
	for i := len(dirs) - 1; i >= 0; i-- {
		dir := dirs[i]
		version := filepath.Base(dir)
		if dir == "" {
			version = fmt.Sprintf("template-%x", sha256.Sum256(b))[:21]
		} else if !strings.HasPrefix(version, "0.") {
			continue
		}
		var buf bytes.Buffer
		gz := gzip.NewWriter(&buf)
		tarw := tar.NewWriter(gz)
		put := func(name string, data []byte) error {
			if e := tarw.WriteHeader(&tar.Header{Name: name, Mode: 0600, Size: int64(len(data))}); e != nil {
				return e
			}
			_, e := tarw.Write(data)
			return e
		}
		node := ""
		valid := true
		for name, hash := range files {
			if !filepath.IsLocal(name) || strings.ContainsAny(name, "\\:") {
				return nil, errors.New("invalid artifact name")
			}
			source := filepath.Join(dir, name)
			if dir == "" {
				source = filepath.Join(root, "orcad-template", name)
				if path, ok := manifest.PackagedCommonPaths[name]; ok {
					if !filepath.IsLocal(path) || strings.ContainsAny(path, "\\:") {
						return nil, errors.New("invalid packaged path")
					}
					source = filepath.Join(root, path)
				} else if strings.HasPrefix(name, "ripgrep/") {
					source = filepath.Join(root, name)
				} else if _, ok := manifest.Targets[target].Files[name]; ok {
					source = filepath.Join(root, "orcad-template", "targets", target, name)
				}
			}
			data, err := os.ReadFile(source)
			if err != nil || fmt.Sprintf("%x", sha256.Sum256(data)) != hash {
				valid = false
				break
			}
			if name == ".runtime-node" {
				node = strings.TrimSpace(string(data))
			}
			if e := put("server/"+name, data); e != nil {
				return nil, e
			}
		}
		if !valid || len(node) != 64 {
			continue
		}
		data, e := nodeBinary(cache, target, node)
		if e != nil {
			data, e = downloadNode(ctx, target, node)
		}
		if e != nil {
			return nil, e
		}
		if e = put("runtimes/node-"+node+"/node.exe", data); e != nil {
			return nil, e
		}
		if e = put("server/.version", []byte(version+"\n")); e != nil {
			return nil, e
		}
		if e = tarw.Close(); e != nil {
			return nil, e
		}
		if e = gz.Close(); e != nil {
			return nil, e
		}
		s.Version = version
		return buf.Bytes(), nil
	}
	return nil, errors.New("no matching verified server template or cache; check Orca Desktop resources")
}
func nodeBinary(cache, target, expected string) ([]byte, error) {
	paths, _ := filepath.Glob(filepath.Join(cache, "node", "archives", "node-*-"+strings.Replace(target, "win32", "win", 1)+".zip"))
	for _, path := range paths {
		z, e := zip.OpenReader(path)
		if e != nil {
			continue
		}
		for _, file := range z.File {
			if filepath.Base(file.Name) != "node.exe" || file.UncompressedSize64 > 200<<20 {
				continue
			}
			r, e := file.Open()
			if e != nil {
				continue
			}
			data, e := io.ReadAll(io.LimitReader(r, 200<<20))
			r.Close()
			if e == nil && fmt.Sprintf("%x", sha256.Sum256(data)) == expected {
				z.Close()
				return data, nil
			}
		}
		z.Close()
	}
	return nil, errors.New("no matching verified Node archive in the Orca desktop cache")
}

// Only fetch a known distribution. Verify the archive before extraction and
// independently check node.exe against the installed Desktop manifest.
func downloadNode(ctx context.Context, target, expected string) ([]byte, error) {
	const version = "v24.22.3"
	hashes := map[string]string{
		"win32-arm64": "b3cc74a295b39d4f273271e96f58c06dd2b35757ca12abec64c7d0598b434f14",
		"win32-x64":   "e612af99f626ab415ea225af6bce5c971feb448cb5cae250bb1c3fa50c5f7d9f",
	}
	if hashes[target] == "" || len(expected) != 64 {
		return nil, errors.New("unknown Node target or digest")
	}
	name := "node-" + version + "-" + strings.Replace(target, "win32", "win", 1) + ".zip"
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", "https://nodejs.org/dist/"+version+"/"+name, nil)
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, errors.New("Node download failed; provide a verified Desktop cache")
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil || resp.StatusCode != 200 || fmt.Sprintf("%x", sha256.Sum256(data)) != hashes[target] {
		return nil, errors.New("Node archive download or checksum failed")
	}
	tmp, err := os.MkdirTemp("", "orca-node-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	dir := filepath.Join(tmp, "node", "archives")
	if err = os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	if err = os.WriteFile(filepath.Join(dir, name), data, 0600); err != nil {
		return nil, err
	}
	return nodeBinary(tmp, target, expected)
}
