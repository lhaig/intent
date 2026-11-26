package main

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lhaig/intent/internal/compiler"
)

type testRelease struct {
	Version string `json:"version"`
	Archive string `json:"archive_sha256"`
	Tree    string `json:"tree_sha256"`
}

func publishRegistryRelease(t *testing.T, root, name, version, deps, source string) {
	t.Helper()
	files := t.TempDir()
	manifest := fmt.Sprintf("[package]\nname = %q\nversion = %q\n%s", name, version, deps)
	contents := map[string]string{"intent.toml": manifest, name + ".intent": source}
	var data bytes.Buffer
	archive := zip.NewWriter(&data)
	for file, content := range contents {
		if err := os.WriteFile(filepath.Join(files, file), []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}
	if err := archive.AddFS(os.DirFS(files)); err != nil {
		t.Fatal(err)
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	tree, err := compiler.TreeHash(files)
	if err != nil {
		t.Fatal(err)
	}
	zsum := sha256.Sum256(data.Bytes())
	packageDir := filepath.Join(root, "packages", name)
	if err := os.MkdirAll(packageDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(packageDir, version+".zip"), data.Bytes(), 0644); err != nil {
		t.Fatal(err)
	}
	indexPath := filepath.Join(packageDir, "index.json")
	var index struct {
		Releases []testRelease `json:"releases"`
	}
	if previous, err := os.ReadFile(indexPath); err == nil {
		if err := json.Unmarshal(previous, &index); err != nil {
			t.Fatal(err)
		}
	} else if !os.IsNotExist(err) {
		t.Fatal(err)
	}
	index.Releases = append(index.Releases, testRelease{version, compiler.FormatChecksum(zsum[:]), compiler.FormatChecksum(tree)})
	encoded, err := json.Marshal(index)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(indexPath, encoded, 0644); err != nil {
		t.Fatal(err)
	}
}

func TestRegistryPackageWorkflow(t *testing.T) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if errors.Is(err, os.ErrPermission) {
		t.Skip("loopback listener denied by the sandbox")
	}
	if err != nil {
		t.Fatal(err)
	}
	registryDir := t.TempDir()
	server := &http.Server{Handler: http.FileServer(http.Dir(registryDir))}
	t.Cleanup(func() { server.Close() })
	go server.Serve(listener)
	base := "http://" + listener.Addr().String()

	tkSource := `module toolkit version "1.0.0";
import math_lib;
public function answer() returns Int { return math_lib.value(); }
`
	publishToolkit := func(version, min string) {
		deps := fmt.Sprintf("\n[dependencies]\nmath_lib = { registry = %q, version = %q }\n", base, min)
		publishRegistryRelease(t, registryDir, "toolkit", version, deps, tkSource)
	}
	publishMath := func(version string, value int) {
		source := fmt.Sprintf("module math_lib version %q;\npublic function value() returns Int { return %d; }\n", version, value)
		publishRegistryRelease(t, registryDir, "math_lib", version, "", source)
	}
	publishMath("1.0.0", 10)
	publishMath("1.2.0", 12)
	publishToolkit("1.0.0", "1.0.0")
	publishToolkit("1.2.0", "1.1.0")
	publishToolkit("2.0.0", "1.0.0")

	binary, project, cache := buildTestBinary(t), t.TempDir(), t.TempDir()
	setupManifest(t, project)
	mainSource := `module example version "1.0.0";
import toolkit;
entry function main() returns Int { return toolkit.answer(); }
`
	if err := os.WriteFile(filepath.Join(project, "main.intent"), []byte(mainSource), 0644); err != nil {
		t.Fatal(err)
	}
	command := func(args ...string) *exec.Cmd {
		cmd := exec.Command(binary, args...)
		cmd.Dir = project
		cmd.Env = append(os.Environ(), "INTENT_PACKAGE_CACHE="+cache)
		return cmd
	}
	run := func(args ...string) string {
		t.Helper()
		out, err := command(args...).CombinedOutput()
		if err != nil {
			t.Fatalf("intentc %v: %v\n%s", args, err, out)
		}
		return string(out)
	}
	reject := func(diagnostic string, args ...string) {
		t.Helper()
		out, err := command(args...).CombinedOutput()
		if err == nil || !strings.Contains(string(out), diagnostic) {
			t.Fatalf("intentc %v should report %q: %v\n%s", args, diagnostic, err, out)
		}
	}
	assertVersions := func(toolkit, math string) {
		t.Helper()
		lock, err := compiler.ReadLockfile(filepath.Join(project, "intent.lock"))
		if err != nil {
			t.Fatal(err)
		}
		if len(lock.Packages) != 2 {
			t.Fatalf("lock entries: %+v", lock.Packages)
		}
		for _, p := range lock.Packages {
			want := toolkit
			if p.Name == "math_lib" {
				want = math
			}
			if p.Version.String() != want || p.Source != "registry+"+base || len(p.Rev) != 64 || p.Checksum == "" {
				t.Fatalf("unexpected lock entry: %+v", p)
			}
		}
	}
	assertBuild := func(value int) {
		t.Helper()
		run("build", "--target", "js", "main.intent")
		file := filepath.Join(project, "main.js")
		js, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(js), fmt.Sprintf("return %d;", value)) {
			t.Fatalf("generated JavaScript did not use the pinned dependency: %s", js)
		}
		if node, err := exec.LookPath("node"); err == nil {
			out, err := exec.Command(node, file).CombinedOutput()
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != value {
				t.Fatalf("compiled program should exit %d: %v\n%s", value, err, out)
			}
		}
	}

	run("pkg", "add", "toolkit", "--registry", base+"/", "1.0.0")
	archivePath := filepath.Join(registryDir, "packages", "toolkit", "1.2.0.zip")
	archive, err := os.ReadFile(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(archivePath, []byte("changed"), 0644); err != nil {
		t.Fatal(err)
	}
	reject("archive checksum mismatch", "pkg", "install")
	if _, err := os.Stat(filepath.Join(project, "intent.lock")); !os.IsNotExist(err) {
		t.Fatalf("failed install wrote a lockfile: %v", err)
	}
	if err := os.WriteFile(archivePath, archive, 0644); err != nil {
		t.Fatal(err)
	}
	run("pkg", "install")
	assertVersions("1.2.0", "1.2.0")
	assertBuild(12)
	run("pkg", "install", "--refresh")
	assertVersions("1.2.0", "1.2.0")

	publishMath("1.4.0", 14)
	publishToolkit("1.3.0", "1.4.0")
	run("pkg", "install")
	assertVersions("1.2.0", "1.2.0")
	run("pkg", "upgrade", "toolkit")
	run("pkg", "install")
	assertVersions("1.3.0", "1.4.0")
	assertBuild(14)
	if listed := run("pkg", "list"); !strings.Contains(listed, "math_lib 1.4.0 (registry)") {
		t.Fatalf("list did not show the locked transitive package: %s", listed)
	}
	run("pkg", "upgrade", "toolkit", "--major")
	run("pkg", "install")
	assertVersions("2.0.0", "1.4.0")

	if err := server.Close(); err != nil {
		t.Fatal(err)
	}
	run("pkg", "install")
	run("pkg", "vendor")
	if err := os.RemoveAll(cache); err != nil {
		t.Fatal(err)
	}
	reject("Error vendoring packages", "pkg", "vendor")
	assertBuild(14)

	if err := os.WriteFile(filepath.Join(project, "vendor", "math_lib-1.4.0", "math_lib.intent"), []byte("changed"), 0644); err != nil {
		t.Fatal(err)
	}
	reject("checksum mismatch", "check", "main.intent")
}
