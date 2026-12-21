package orca

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode/utf16"
)

func ps(text string) string {
	u := utf16.Encode([]rune(text))
	b := make([]byte, len(u)*2)
	for i, v := range u {
		binary.LittleEndian.PutUint16(b[i*2:], v)
	}
	return "powershell.exe -NoProfile -NonInteractive -EncodedCommand " + base64.StdEncoding.EncodeToString(b)
}

func (s *Server) dir() string {
	if s.Runtime == "legacy" {
		return ".orca-longarm"
	}
	return ".lazylongarm-orca/" + s.Session
}
func (s *Server) ssh(ctx context.Context, args []string, in []byte, timeout time.Duration) ([]byte, error) {
	cmd := strings.Join(args, " ")
	if len(args) > 1 && args[0] == "powershell.exe" {
		cmd = ps(args[len(args)-1])
	}
	if len(args) > 1 && args[0] == "sh" {
		cmd = args[len(args)-1]
	}
	return s.Client.Run(ctx, timeout, in, "ssh", s.Worker, "--", cmd)
}
func (s *Server) command(pair bool) []string {
	args := "serve --bind 127.0.0.1 --port " + s.port() + " --no-pairing --refuse-public --json"
	if pair {
		args = "pair --address 127.0.0.1 --json"
	}
	if s.windows() {
		prefix := `$ErrorActionPreference='Stop'; $base=Join-Path $HOME '` + s.dir() + `'; $env:ORCA_USER_DATA=Join-Path $base 'profile'; $env:ORCA_USER_DATA_PATH=$env:ORCA_USER_DATA; `
		invoke := "orca " + args
		if s.Runtime != "system" {
			if s.Runtime == "legacy" {
				prefix = `Set-Location $HOME/.orca-longarm; $env:ORCA_USER_DATA=Join-Path $PWD "profile"; $env:ORCA_USER_DATA_PATH=$env:ORCA_USER_DATA; $node=(Get-ChildItem runtimes/node-*/node.exe).FullName; `
			} else {
				prefix += `Set-Location $base; $node=(Get-ChildItem runtimes/node-*/node.exe).FullName; `
			}
			invoke = "& $node server/orcad.js " + strings.TrimPrefix(args, "serve ")
			if pair {
				invoke = "& $node server/out/cli/index.js " + args
			}
		}
		return []string{"powershell.exe", "-NoProfile", "-NonInteractive", "-Command", prefix + invoke}
	}
	executable := "orca-ide"
	if s.Node.OS == "darwin" {
		executable = "orca"
	}
	if s.Runtime == "bundle" {
		executable = `"$base/bin/orca-ide"`
	}
	return []string{"sh", "-c", `base="$HOME/` + s.dir() + `"; export PATH="$HOME/.local/bin:$PATH" ORCA_USER_DATA="$base/profile" ORCA_USER_DATA_PATH="$base/profile" ORCA_SERVE_RUNTIME=orcad; exec ` + executable + " " + args}
}

func (s *Server) Probe(ctx context.Context) error {
	cmd := `export PATH="$HOME/.local/bin:$PATH"; if test -x "$HOME/` + s.dir() + `/bin/orca-ide"; then echo bundle; elif command -v orca-ide >/dev/null; then echo system; else echo missing; fi`
	if s.Node.OS == "darwin" {
		cmd = "if command -v orca >/dev/null; then echo system; else echo missing; fi"
	}
	if s.windows() {
		cmd = ps(`$dir=Join-Path $HOME '` + s.dir() + `'; if ((Test-Path "$dir/server/orcad.js") -and (Test-Path "$dir/server/orcad-server.js") -and (Test-Path "$dir/runtimes/node-*/node.exe")) { 'bundle' } elseif (Get-Command orca -CommandType Application -ErrorAction SilentlyContinue) { 'system' } else { 'missing' }`)
	}
	b, e := s.ssh(ctx, []string{cmd}, nil, 45*time.Second)
	if e != nil {
		return errors.New("SSH probe failed; check longarm ssh and worker connectivity")
	}
	kind := strings.TrimSpace(string(b))
	if kind != "bundle" && kind != "system" && kind != "missing" {
		return errors.New("unexpected runtime probe response")
	}
	if s.Runtime == "auto" && kind != "missing" {
		s.Runtime = kind
	}
	if s.Runtime == "system" && kind != "system" || kind == "missing" || s.Runtime == "legacy" && kind != "bundle" || s.Runtime == "bundle" && kind != "bundle" {
		return ErrMissing
	}
	return nil
}

var ErrMissing = errors.New("runtime missing; run companion orca setup")

func (s *Server) Deploy(ctx context.Context) error {
	e := s.Probe(ctx)
	if !errors.Is(e, ErrMissing) {
		return e
	}
	if s.Runtime == "system" || s.Runtime == "legacy" {
		return e
	}
	if s.Node.Arch != "amd64" && s.Node.Arch != "arm64" {
		return errors.New("unsupported CPU")
	}
	var cmd string
	var archive []byte
	if s.windows() {
		var err error
		archive, err = s.packageWindows(ctx)
		if err != nil {
			return err
		}
		cmd = ps(fmt.Sprintf(`$ErrorActionPreference='Stop'
$dest=Join-Path $HOME '%s'
if(Test-Path $dest){throw 'destination exists'}
$stage=$dest+'.stage-'+[guid]::NewGuid()
$null=New-Item -ItemType Directory -Path $stage -Force
try {
 $zip=Join-Path $stage 'server.tgz'
 $file=[IO.File]::Create($zip)
 try {[Console]::OpenStandardInput().CopyTo($file)} finally {$file.Dispose()}
 if((Get-FileHash -LiteralPath $zip).Hash -ne '%x'){throw 'checksum'}
 tar.exe -xzf $zip -C $stage
 if($LASTEXITCODE -ne 0){throw 'tar'}
 Remove-Item -LiteralPath $zip
 [IO.Directory]::Move($stage,$dest)
} finally {if(Test-Path $stage){Remove-Item -LiteralPath $stage -Recurse -Force}}`, s.dir(), sha256.Sum256(archive)))
	} else if s.Node.OS == "linux" {
		arch, hash := "x64", "f78927d4d2a484f7747e6ccf1ddae3c682527e6c8d2ce56a5156a6b52eba9d19"
		if s.Node.Arch == "arm64" {
			arch, hash = "arm64", "49c41e645df3fe0739edb4d42ff09af5e144aa768ebffc445c1cbb4fb956861a"
		}
		cmd = fmt.Sprintf(`set -eu; umask 077; dest="$HOME/%s"; test ! -e "$dest"; mkdir -p "$HOME/.lazylongarm-orca"; d=$(mktemp -d "$dest.stage.XXXXXX"); trap 'rm -r -- "$d"' EXIT; cd "$d"; curl -fsSL --max-time 300 https://github.com/stablyai/orca/releases/download/v1.4.316/orca-server-linux-%s.tar.gz -o server.tgz; echo "%s  server.tgz" | sha256sum -c -; mkdir app; tar xzf server.tgz -C app --strip-components=1; app/bin/orca-ide --version; mv -T app "$dest"`, s.dir(), arch, hash)
	} else {
		return errors.New("install the official Orca desktop CLI on the Mac first")
	}
	if _, e = s.ssh(ctx, []string{cmd}, archive, 12*time.Minute); e != nil {
		return errors.New("runtime transfer or verification failed; check disk space, file locks and archive support")
	}
	s.Runtime = "bundle"
	if s.Node.OS == "linux" {
		s.Version = "1.4.316"
	}
	return s.Probe(ctx)
}
func (s *Server) wait(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	c := http.Client{Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for {
		req, _ := http.NewRequestWithContext(ctx, "GET", "http://127.0.0.1:"+s.port()+"/", nil)
		resp, e := c.Do(req)
		if e == nil {
			resp.Body.Close()
			return nil
		}
		select {
		case <-ctx.Done():
			return errors.New("server did not respond; run doctor and inspect session startup")
		case <-time.After(2 * time.Second):
		}
	}
}

// Check the worker independently of the client's loopback reservation.
func (s *Server) checkPort(ctx context.Context) error {
	cmd := `if command -v ss >/dev/null; then ss -lnt; elif command -v netstat >/dev/null; then netstat -an; else exit 1; fi`
	if s.windows() {
		cmd = ps(`$ErrorActionPreference='Stop'; [Net.NetworkInformation.IPGlobalProperties]::GetIPGlobalProperties().GetActiveTcpListeners() | ForEach-Object { $_.Port }`)
	}
	b, e := s.ssh(ctx, []string{cmd}, nil, 30*time.Second)
	if e != nil {
		return errors.New("cannot check remote listeners; check SSH and install ss or netstat on Unix")
	}
	for _, line := range strings.Split(string(b), "\n") {
		for _, v := range strings.Fields(line) {
			if s.windows() && v == s.port() || !s.windows() && (strings.HasSuffix(v, ":"+s.port()) || strings.HasSuffix(v, "."+s.port())) {
				return errors.New("worker port occupied; inspect the listener or select another port")
			}
		}
	}
	return nil
}
