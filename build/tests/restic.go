package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

const resticModule = "github.com/restic/restic"

// quickRestic is a restic that doesn't make passwords slow to guess, and is otherwise the release
// that build/quickrestic/go.mod names. It is built once, in about a minute, and again when
// something about it changes.
//
// What is different is one file more. Go refuses to add one to a module as it was downloaded, so
// that happens in a copy.
func quickRestic(ctx context.Context, root, out string) (string, error) {
	from := filepath.Join(root, "build", "quickrestic")
	sum := sha256.New()
	fmt.Fprintln(sum, runtime.Version())
	parts := map[string][]byte{}
	for _, name := range []string{"go.mod", "go.sum", "quick.go.txt"} {
		data, err := os.ReadFile(filepath.Join(from, name))
		if err != nil {
			return "", err
		}
		sum.Write(data)
		parts[name] = data
	}
	dir := filepath.Join(out, fmt.Sprintf("restic-%x", sum.Sum(nil)[:6]))
	bin := filepath.Join(dir, "restic.exe")
	if _, err := os.Stat(bin); err == nil {
		return bin, nil
	}

	fmt.Println("building a restic for tests, which takes a minute and is done once")
	if _, err := output(ctx, from, "go", "mod", "download", resticModule); err != nil {
		return "", err
	}
	source, err := output(ctx, from, "go", "list", "-m", "-f", "{{.Dir}}", resticModule)
	if err != nil {
		return "", err
	}
	work, err := os.MkdirTemp("", "spareshelf-quickrestic-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(work)
	copied := filepath.Join(work, "restic")
	if err := os.CopyFS(copied, os.DirFS(strings.TrimSpace(source))); err != nil {
		return "", err
	}
	mod := filepath.Join(work, "go.mod")
	if err := errors.Join(
		os.WriteFile(filepath.Join(copied, "internal", "repository", "quick.go"), parts["quick.go.txt"], 0o644),
		os.WriteFile(mod, parts["go.mod"], 0o644),
		os.WriteFile(filepath.Join(work, "go.sum"), parts["go.sum"], 0o644),
	); err != nil {
		return "", err
	}
	if _, err := output(ctx, from, "go", "mod", "edit", "-replace", resticModule+"="+copied, mod); err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	made := filepath.Join(work, "restic.exe")
	// The tags are those of the release.
	if _, err := output(ctx, from, "go", "build", "-trimpath", "-tags", "selfupdate,disable_grpc_modules",
		"-modfile", mod, "-o", made, resticModule+"/cmd/restic"); err != nil {
		return "", err
	}
	// Under its name only when it is whole.
	data, err := os.ReadFile(made)
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(bin+".new", data, 0o755); err != nil {
		return "", err
	}
	return bin, os.Rename(bin+".new", bin)
}
