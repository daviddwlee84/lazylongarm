package orca

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// Trust the installed desktop's manifest, never a checksum supplied by
// the download cache. Include only the files named by the manifest.
func (s *Server) packageWindows() ([]byte, error) {
	root, cache := s.paths()
	target := "win32-x64"
	if s.Node.Arch == "arm64" {
		target = "win32-arm64"
	}
	var manifest struct {
		CommonSha256 map[string]string
		Targets      map[string]struct{ Files map[string]string }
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
	for i := len(dirs) - 1; i >= 0; i-- {
		dir := dirs[i]
		version := filepath.Base(dir)
		if !strings.HasPrefix(version, "0.") {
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
			data, err := os.ReadFile(filepath.Join(dir, name))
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
	return nil, errors.New("no matching verified Orca server cache; stage the target in Orca Desktop or install the official CLI on the worker")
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
