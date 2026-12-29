package main

import (
	"bytes"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/trust"
	"github.com/witwave-ai/witself/tools/internal/apppacker"
)

const testTag = "v0.0.999"

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func load(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	must(t, err)
	return b
}

func keyPEM(t *testing.T, k *rsa.PrivateKey) []byte {
	der, err := x509.MarshalPKIXPublicKey(&k.PublicKey)
	must(t, err)
	return pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})
}

func encode(t *testing.T, v any) []byte {
	t.Helper()
	raw, err := json.Marshal(v)
	must(t, err)
	return raw
}

// The native test links this test executable under just the two network tool
// names. Its release is a private sibling directory, never the caller's repo.
func TestMain(m *testing.M) {
	switch filepath.Base(os.Args[0]) {
	case "gh":
		path, _ := exec.LookPath(os.Args[0])
		if err := localGitHub(filepath.Dir(path), os.Args[1:]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	case "cosign":
		return
	}
	os.Exit(m.Run())
}

func localGitHub(base string, args []string) error {
	dir := filepath.Join(base, "assets")
	switch args[0] {
	case "api":
		switch args[1] {
		case api + "/commits/" + testTag:
			b, err := os.ReadFile(filepath.Join(base, "commit"))
			fmt.Println(string(b))
			return err
		case api + "/releases/tags/" + testTag:
			fmt.Printf(`{"id":123,"tag_name":%q,"draft":false,"prerelease":false}`, testTag)
			return nil
		case "--paginate":
			entries, err := os.ReadDir(dir)
			if err != nil {
				return err
			}
			var page []asset
			for _, e := range entries {
				n, d, err := measure(filepath.Join(dir, e.Name()))
				if err != nil {
					return err
				}
				page = append(page, asset{e.Name(), n, "sha256:" + d, "uploaded"})
			}
			return json.NewEncoder(os.Stdout).Encode([][]asset{page})
		}
	case "release":
		switch args[1] {
		case "download":
			for i := 7; i < len(args); i += 2 {
				if err := copyFiles(".", dir, args[i+1]); err != nil {
					return err
				}
			}
			return nil
		case "upload":
			return copyFiles(dir, ".", args[3])
		}
	case "attestation":
		return nil
	}
	return fmt.Errorf("unexpected local gh call")
}

func nativeRun(t *testing.T, dir, name string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), name, args...)
	cmd.Dir = dir
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("%s %s: %v %s", filepath.Base(name), args[0], err, stderr.String())
	}
	return strings.TrimSpace(string(out))
}

func opensslSign(t *testing.T, key *rsa.PrivateKey, path string) []byte {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "openssl", "dgst", "-sha256", "-sign", "/dev/stdin", path)
	cmd.Stdin = bytes.NewReader(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
	raw, err := cmd.Output()
	must(t, err)
	return raw
}

func nativeAssets(t *testing.T, repoDir, bin, archive, commit string) {
	dir := filepath.Join(bin, "assets")
	must(t, os.Mkdir(dir, 0700))
	const prefix = "github.com/witwave-ai/witself/internal/version."
	flags := "-s -w -X " + prefix + "Version=0.0.999 -X " + prefix + "Commit=" + commit[:7] + " -X " + prefix + "Date=" + time.Now().UTC().Format(time.RFC3339)
	var sums strings.Builder
	for _, role := range []string{"app", "service-host", "server", "worker"} {
		program := "witself-" + role
		ext := ".zip"
		if role == "app" {
			program = "witself"
			ext = ".tar.gz"
		}
		path := filepath.Join(bin, program)
		nativeRun(t, repoDir, "go", "build", "-ldflags", flags, "-o", path, "./cmd/"+program)
		name := "witself-set-" + role + "_0.0.999_linux_amd64" + ext
		out := filepath.Join(dir, name)
		args := []string{role, "--program", path, "--out", out}
		if role == "app" {
			ch := filepath.Join(bin, "witself_0.0.999_linux_amd64.tar.gz")
			data, err := apppacker.Pack(load(t, path))
			must(t, err)
			must(t, write(ch, data))
			args[0] = "set-app"
			args = append(args, "--channel-archive", ch)
		}
		nativeRun(t, bin, filepath.Join(bin, builder), args...)
		must(t, os.Remove(out+".info.json"))
		_, digest, err := measure(out)
		must(t, err)
		fmt.Fprintf(&sums, "%s  %s\n", digest, name)
	}
	must(t, copyFiles(dir, filepath.Dir(archive), filepath.Base(archive)))
	must(t, write(filepath.Join(dir, sbom), []byte("{}")))
	must(t, write(filepath.Join(dir, license), []byte("test license")))
	for _, name := range []string{filepath.Base(archive), sbom, license} {
		_, digest, err := measure(filepath.Join(dir, name))
		must(t, err)
		fmt.Fprintf(&sums, "%s  %s\n", digest, name)
	}
	for _, name := range []string{checks, setChecks, checks + bundle, setChecks + bundle} {
		must(t, write(filepath.Join(dir, name), []byte(sums.String())))
	}
}

func TestNative(t *testing.T) {
	archive := os.Getenv("WITSELF_TEST_SET_POSTGRES_ARCHIVE")
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" || archive == "" {
		t.Skip("NOT RUN: needs Linux amd64 and WITSELF_TEST_SET_POSTGRES_ARCHIVE")
	}
	repoDir, err := filepath.Abs("../..")
	must(t, err)
	if nativeRun(t, repoDir, "git", "status", "--porcelain") != "" {
		t.Fatal("use a clean checkout")
	}
	commit := nativeRun(t, repoDir, "git", "rev-parse", "HEAD")
	bin := t.TempDir()
	t.Setenv("WITSELF_HOME", t.TempDir())
	t.Setenv("DSH_HOME", t.TempDir())
	t.Setenv("CGO_ENABLED", "0")
	root, _, err := newKey()
	must(t, err)
	rootPath := filepath.Join(bin, rootFile)
	must(t, write(rootPath, keyPEM(t, root)))
	// The owner's program accepts only its build's production root. This test
	// holds no such private key, so its build gets the test's root instead.
	overlay := filepath.Join(bin, "overlay.json")
	must(t, write(overlay, encode(t, map[string]map[string]string{"Replace": {
		filepath.Join(repoDir, "internal", "localcell", "trust", "production_root.txt"): rootPath,
	}})))
	for _, name := range []string{command, builder, ceremony} {
		nativeRun(t, repoDir, "go", "build", "-overlay", overlay, "-o", filepath.Join(bin, name), "./tools/"+name)
	}
	nativeAssets(t, repoDir, bin, archive, commit)
	exe, err := os.Executable()
	must(t, err)
	for _, name := range []string{"gh", "cosign"} {
		must(t, os.Symlink(exe, filepath.Join(bin, name)))
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	must(t, write(filepath.Join(bin, "commit"), []byte(commit)))
	signer, pub, err := newKey()
	must(t, err)
	keyPath, dPath := filepath.Join(bin, releaseFile), filepath.Join(bin, delegationFile)
	must(t, write(keyPath, keyPEM(t, signer)))
	now := time.Now().UTC()
	d := trust.Delegation{FormatVersion: 1, Critical: []string{}, Kind: "delegation", RootSequence: 1, DelegationSequence: 2,
		IssuedAt: now.Add(-day).Format(time.RFC3339), ExpiresAt: now.Add(365 * day).Format(time.RFC3339), Keys: []trust.PublicKey{pub}, RevokedKeyIDs: []string{}}
	must(t, write(dPath, encode(t, d)))
	rootPub, err := trust.PublicKeyFromRSA(&root.PublicKey)
	must(t, err)
	must(t, write(dPath+sig, encode(t, trust.Envelope{FormatVersion: 1, Kind: "delegation", Algorithm: trust.Algorithm, Signatures: []trust.Signature{{KeyID: rootPub.KeyID, Signature: base64.StdEncoding.EncodeToString(opensslSign(t, root, dPath))}}})))
	invoke := func(action string, opts ...string) string {
		t.Helper()
		out := nativeRun(t, bin, filepath.Join(bin, command), append([]string{action, "--tag", testTag, "--dir", bin}, opts...)...)
		// Keep paths and digests out of routine test logs.
		last := out[strings.LastIndex(out, "\n")+1:]
		if !strings.HasPrefix(last, "next: ") && !strings.HasPrefix(last, "complete: ") {
			t.Fatal("missing final instruction")
		}
		t.Log(action, strings.Fields(last)[0], testTag)
		return out
	}
	prepared := invoke("prepare", "--commit", commit, "--clone", repoDir, "--root", rootPath, "--release-key", keyPath, "--delegation", dPath)
	// A build without a root would accept the same file on the owner's word.
	if !strings.Contains(prepared, "root key ID: "+rootPub.KeyID+"\nThis key is a production root of this build.\n") ||
		strings.Contains(prepared, "This build holds no production root.") {
		t.Fatal("the owner's program did not match the root of its build")
	}
	invoke("rehearse")
	work := filepath.Join(bin, testTag)
	install := func(dir string) string {
		check := filepath.Join(work, dir)
		nativeRun(t, bin, "sh", filepath.Join(check, "install-check.sh"), testTag)
		result := filepath.Join(check, "result.txt")
		lines := strings.Split(string(load(t, result)), "\n")
		if len(lines) != 9 {
			t.Fatal("install result line count")
		}
		t.Log(dir, lines[0], lines[1], lines[6], lines[7])
		return result
	}
	invoke("rehearse", "--result", install("rehearsal"))
	doc := filepath.Join(work, "document", docFile)
	signature := filepath.Join(bin, "signature")
	must(t, write(signature, opensslSign(t, signer, doc)))
	digest := sum(load(t, doc))
	sheet := invoke("finish", "--signature", signature)
	if !strings.HasSuffix(sheet, "--publish "+testTag+":"+digest) {
		t.Fatal("publish value")
	}
	invoke("finish", "--publish", testTag+":"+digest)
	if !strings.HasSuffix(invoke("finish", "--result", install("published")), "complete: "+testTag+" "+digest) {
		t.Fatal("completion")
	}
	if nativeRun(t, repoDir, "git", "status", "--porcelain") != "" {
		t.Fatal("test dirtied checkout")
	}
}
