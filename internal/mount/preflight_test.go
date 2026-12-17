package mount

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/csv"
	"encoding/pem"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/daviddwlee84/lazylongarm/internal/config"
)

func TestMountPreflight(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("PATH", root)
	write := func(name, value string) {
		t.Helper()
		if err := os.WriteFile(name, []byte(value), 0700); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(root, "longarm"), "#!/bin/sh\nexit 1\n")
	write(filepath.Join(root, "ssh"), `#!/bin/sh
[ "$1" = -G ] && [ "$2" = -- ] && [ "$3" = "$ALIAS" ] || exit 1
printf '%s\n' "$ROUTE"
`)
	write(filepath.Join(root, "rclone"), "#!/bin/sh\n[ \"$1\" = version ] && printf 'rclone v1.75.0\\n'\n")
	if got := Doctor()["rclone_version"]; got != "rclone v1.75.0" {
		t.Fatal(got)
	}
	var c config.Config
	for _, id := range []string{"first", "second"} {
		dir := filepath.Join(root, id+" client")
		if err := os.MkdirAll(filepath.Join(dir, "tls"), 0700); err != nil {
			t.Fatal(err)
		}
		pub, key, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		cert := &x509.Certificate{SerialNumber: big.NewInt(1)}
		der, err := x509.CreateCertificate(rand.Reader, cert, cert, pub, key)
		if err != nil {
			t.Fatal(err)
		}
		write(filepath.Join(dir, "tls", "ca.crt"), string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})))
		addr := id + ".example.com:7443"
		write(filepath.Join(dir, "hub.toml"), fmt.Sprintf("address=%q", addr))
		c.UpsertHub(config.Hub{ID: id, ConfigDir: dir, Address: addr})
	}
	setRoute := func(alias, dir string) {
		t.Setenv("ALIAS", alias)
		t.Setenv("ROUTE", fmt.Sprintf("proxycommand longarm --config-dir '%s' proxy build\nhostkeyalias longarm-build\nuserknownhostsfile %s/known_hosts\nstricthostkeychecking true", dir, dir))
	}
	const remote = "/data/測試 results"
	setRoute("longarm-first-build", c.Hubs[0].ConfigDir)
	first, err := Prepare(&c, "build", remote, "webdav", true)
	if err != nil {
		t.Fatal(err)
	}
	if err := Recheck(first); err != nil {
		t.Fatal(err)
	}
	args := SFTPArgs(first)
	if args[0] != ":sftp:"+remote || args[1] != "--sftp-ssh" || !slices.Contains(args, "--sftp-skip-links") || !slices.Contains(args, "--sftp-disable-hashcheck") {
		t.Fatal(args)
	}
	reader := csv.NewReader(strings.NewReader(args[2]))
	reader.Comma = ' '
	fields, err := reader.Read()
	if err != nil || !slices.Contains(fields, "-oBatchMode=yes") || !slices.Contains(fields, "-oStrictHostKeyChecking=yes") || !slices.Contains(fields, "-oProxyCommand='"+filepath.Join(root, "longarm")+"' --config-dir '"+first.ConfigDir+"' proxy build") || fields[len(fields)-1] != first.Alias {
		t.Fatalf("%v: %v", fields, err)
	}
	c.ActiveHub = "second"
	setRoute("longarm-second-build", first.ConfigDir)
	if _, err := Prepare(&c, "build", remote, "nfs", false); err == nil {
		t.Fatal("wrong client directory accepted")
	}
	setRoute("longarm-second-build", c.Hubs[1].ConfigDir)
	second, err := Prepare(&c, "build", remote, "nfs", false)
	if err != nil || second.Identity == first.Identity || second.Alias == first.Alias {
		t.Fatalf("second hub: %+v %v", second, err)
	}
	write(filepath.Join(second.ConfigDir, "hub.toml"), `address="changed.example.com:7443"`)
	if err := Recheck(second); err == nil {
		t.Fatal("client change accepted")
	}
	c.Hubs = c.Hubs[:1]
	c.ActiveHub = "first"
	setRoute("longarm-build", first.ConfigDir)
	if _, err := Prepare(&c, "build", remote, "nfs", false); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ROUTE", strings.Replace(os.Getenv("ROUTE"), "true", "no", 1))
	if _, err := Prepare(&c, "build", remote, "nfs", false); err == nil {
		t.Fatal("weak host key policy accepted")
	}
}

func TestMountInput(t *testing.T) {
	s := Spec{Hub: "one", Alias: "longarm-build", Worker: "build", Path: "/data", Backend: "nfs", RW: true}
	if checkSpec(s) == nil {
		t.Fatal("NFS writes allowed")
	}
	s.RW = false
	for _, p := range []string{"", "relative", "../dir", "/foo/../bar", "/x//y", "/x/./y", "/x\\y", "/x\x00", "/x\ny"} {
		s.Path = p
		if checkSpec(s) == nil {
			t.Fatalf("accepted %q", p)
		}
	}
	s.Path = "/dir"
	s.Backend = "other"
	if checkSpec(s) == nil {
		t.Fatal("unknown backend accepted")
	}
}
