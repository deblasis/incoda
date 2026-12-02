package cli

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/deblasis/incoda/internal/tripwire"
)

func TestRunChildEnvInertWithoutShims(t *testing.T) {
	saved := startEnv
	defer func() { startEnv = saved }()
	startEnv = []string{"A=1", "PATH=/usr/bin", "B=2"}

	got := runChildEnv("k=1.ticket", "")
	want := childEnv(startEnv, "k=1.ticket")
	if !slices.Equal(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
}

func TestRunChildEnvPrependsShimDir(t *testing.T) {
	saved := startEnv
	defer func() { startEnv = saved }()
	startEnv = []string{"A=1", "PATH=/usr/bin"}

	got := runChildEnv("", "/shims")
	want := []string{"A=1", "PATH=/shims" + string(os.PathListSeparator) + "/usr/bin"}
	if !slices.Equal(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
}

func TestTrustTripwiresFromEnv(t *testing.T) {
	for _, tt := range []struct {
		val  string
		want bool
	}{
		{"1", true},
		{" 1 ", true},
		{"0", false},
		{"true", false},
		{"", false},
	} {
		t.Setenv("INCODA_TRUST_TRIPWIRES", tt.val)
		if got := trustTripwiresFromEnv(); got != tt.want {
			t.Fatalf("%q: got %v want %v", tt.val, got, tt.want)
		}
	}
}

func TestManifestSkipNotice(t *testing.T) {
	got := manifestSkipNotice("/repo/.incoda-tripwires.toml")
	if !strings.Contains(got, "--trust-tripwires") {
		t.Fatalf("notice does not name the flag: %q", got)
	}
	if strings.Contains(got, "\n") {
		t.Fatalf("notice is not one line: %q", got)
	}
}

func TestPrepareTripwiresInertWithoutManifest(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	_, s, skipped, err := prepareTripwires(root, true)
	if err != nil {
		t.Fatal(err)
	}
	if s != nil || skipped != "" {
		t.Fatalf("got %+v, skipped %q; want inert", s, skipped)
	}
}

func TestPrepareTripwiresUntrustedSkipsManifest(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	// Malformed on purpose: an untrusted run must not parse it at all.
	if err := os.WriteFile(filepath.Join(root, tripwire.FileName), []byte("[[shim]]\nname = \"x\"\nbogus = \"b\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, s, skipped, err := prepareTripwires(root, false)
	if err != nil {
		t.Fatalf("untrusted run read the manifest: %v", err)
	}
	if s != nil {
		t.Fatalf("untrusted run materialised shims: %+v", s)
	}
	// The same fixture must fail once trusted, so err == nil above proves
	// the content was never parsed rather than that it happened to parse.
	if _, _, _, err := prepareTripwires(root, true); err == nil {
		t.Fatal("fixture manifest parsed cleanly; the untrusted test proves nothing")
	}
	want := filepath.Join(root, tripwire.FileName)
	if skipped != want {
		t.Fatalf("skipped = %q want %q", skipped, want)
	}
}

func TestPrepareTripwiresUntrustedWithoutManifestInert(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	_, s, skipped, err := prepareTripwires(root, false)
	if err != nil {
		t.Fatal(err)
	}
	if s != nil || skipped != "" {
		t.Fatalf("got %+v, skipped %q; want inert", s, skipped)
	}
}

func TestPrepareTripwiresMaterialisesAndCleans(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := "[[shim]]\nname = \"x\"\nbody = \"#!/bin/sh\\nexit 0\\n\"\n"
	if err := os.WriteFile(filepath.Join(root, tripwire.FileName), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	_, s, skipped, err := prepareTripwires(root, true)
	if err != nil {
		t.Fatal(err)
	}
	if skipped != "" {
		t.Fatalf("trusted run reported a skipped manifest: %q", skipped)
	}
	if s == nil || s.Dir == "" {
		t.Fatal("nothing materialised")
	}
	dir := s.Dir
	if _, err := os.Stat(filepath.Join(dir, "x")); err != nil {
		t.Fatalf("shim missing: %v", err)
	}
	if err := s.Cleanup(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("shim directory survived cleanup: %v", err)
	}
}

func TestPrepareTripwiresRefusesMalformedManifest(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := "[[shim]]\nname = \"x\"\nbogus = \"b\"\n"
	if err := os.WriteFile(filepath.Join(root, tripwire.FileName), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := prepareTripwires(root, true); err == nil {
		t.Fatal("want an error")
	}
}

func TestPrepareTripwiresSkippedPathIsAbsolute(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, tripwire.FileName), []byte(""), 0o644); err != nil {
		t.Fatal(err)
	}
	_, _, skipped, err := prepareTripwires(root, false)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(root, tripwire.FileName); skipped != want {
		t.Fatalf("skipped = %q, want %q", skipped, want)
	}
}
