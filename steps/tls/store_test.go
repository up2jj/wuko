package tls

import (
	"crypto/x509"
	"encoding/pem"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/up2jj/wuko/internal/steptest"
	"github.com/up2jj/wuko/internal/testfs"
	"github.com/up2jj/wuko/step"
)

func TestTLSKeepsCertificateInDirectory(t *testing.T) {
	t.Parallel()
	runDir := t.TempDir()
	raw := map[string]any{"hosts": []any{"192.0.2.1"}, "validity": "720h", "directory": "state/tls"}
	directory := filepath.Join(runDir, "state", "tls")
	var previous map[string]string
	for range 2 {
		runner := steptest.BuildAs[*Runner](t, New, raw)
		result, err := runner.Run(t.Context(), step.Request{RunDir: runDir})
		if err != nil {
			t.Fatal(err)
		}
		if err := runner.Cleanup(t.Context(), result); err != nil {
			t.Fatal(err)
		}
		want := map[string]any{
			"cert_file": filepath.Join(directory, certFilename),
			"key_file":  filepath.Join(directory, keyFilename),
			"ca_file":   filepath.Join(directory, caFilename),
		}
		if diff := cmp.Diff(want, result.Outputs); diff != "" {
			t.Fatalf("outputs (-want +got):\n%s", diff)
		}
		current := readStored(t, directory)
		if previous != nil {
			if diff := cmp.Diff(previous, current); diff != "" {
				t.Fatalf("second run replaced the certificate (-want +got):\n%s", diff)
			}
		}
		previous = current
	}
	block, _ := pem.Decode([]byte(previous[certFilename]))
	leaf, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	if got := leaf.NotAfter.Sub(leaf.NotBefore) - clockSkew; (got - 720*time.Hour).Abs() > time.Second {
		t.Errorf("certificate lifetime = %s, want 720h", got)
	}
	for path, want := range map[string]os.FileMode{directory: 0o700, filepath.Join(directory, keyFilename): 0o600} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != want {
			t.Errorf("%s mode = %o, want %o", path, info.Mode().Perm(), want)
		}
	}
}

func TestStoredCertificateRenewal(t *testing.T) {
	t.Parallel()
	const validity = 720 * time.Hour
	issued := time.Now()
	for _, tc := range []struct {
		name     string
		change   func(*testing.T, string)
		host     string
		validity time.Duration
		elapsed  time.Duration
		renewed  bool
	}{
		{name: "unchanged"},
		{name: "more than a day left", elapsed: validity - 25*time.Hour},
		{name: "less than a day left", elapsed: validity - 23*time.Hour, renewed: true},
		{name: "expired", elapsed: validity + time.Hour, renewed: true},
		{name: "changed host", host: "192.0.2.2", renewed: true},
		{name: "changed validity", validity: 2 * validity, renewed: true},
		{name: "missing key", renewed: true, change: func(t *testing.T, directory string) {
			if err := os.Remove(filepath.Join(directory, keyFilename)); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "damaged certificate", renewed: true, change: func(t *testing.T, directory string) {
			testfs.WriteFile(t, filepath.Join(directory, certFilename), []byte("damaged"), 0o600)
		}},
		{name: "CA from an interrupted renewal", renewed: true, change: func(t *testing.T, directory string) {
			material, err := issueCertificate(testNames(t, "192.0.2.1"), validity, issued)
			if err != nil {
				t.Fatal(err)
			}
			testfs.WriteFile(t, filepath.Join(directory, caFilename), material.caPEM, 0o600)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			directory := t.TempDir()
			if err := ensureStored(t.Context(), directory, testNames(t, "192.0.2.1"), validity, issued); err != nil {
				t.Fatal(err)
			}
			before := readStored(t, directory)
			if tc.change != nil {
				tc.change(t, directory)
			}
			if tc.host == "" {
				tc.host = "192.0.2.1"
			}
			if tc.validity == 0 {
				tc.validity = validity
			}
			now := issued.Add(tc.elapsed)
			names := testNames(t, tc.host)
			if err := ensureStored(t.Context(), directory, names, tc.validity, now); err != nil {
				t.Fatal(err)
			}
			after := readStored(t, directory)
			for name := range before {
				if renewed := before[name] != after[name]; renewed != tc.renewed {
					t.Errorf("%s renewed = %v, want %v", name, renewed, tc.renewed)
				}
			}
			ca, err := storedCA(directory)
			if err != nil {
				t.Fatal(err)
			}
			if !reusable(directory, ca, names, tc.validity, now) {
				t.Error("stored certificate does not match the configuration")
			}
		})
	}
}

func TestStoredCertificateKeepsForeignFiles(t *testing.T) {
	t.Parallel()
	for _, name := range []string{caFilename, certFilename, keyFilename} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			directory := t.TempDir()
			path := filepath.Join(directory, name)
			testfs.WriteFile(t, path, []byte("foreign"), 0o600)
			err := ensureStored(t.Context(), directory, testNames(t, "192.0.2.1"), time.Hour, time.Now())
			if err == nil || !strings.Contains(err.Error(), "Wuko did not issue") {
				t.Fatalf("ensureStored() error = %v", err)
			}
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if string(data) != "foreign" {
				t.Fatalf("%s was overwritten", name)
			}
		})
	}
}

func TestStoredCertificateIsSharedByConcurrentRuns(t *testing.T) {
	t.Parallel()
	directory := filepath.Join(t.TempDir(), "tls")
	names := testNames(t, "192.0.2.1")
	var runs sync.WaitGroup
	for range 8 {
		runs.Go(func() {
			if err := ensureStored(t.Context(), directory, names, time.Hour, time.Now()); err != nil {
				t.Error(err)
			}
		})
	}
	runs.Wait()
	ca, err := storedCA(directory)
	if err != nil {
		t.Fatal(err)
	}
	if ca == nil || !reusable(directory, ca, names, time.Hour, time.Now()) {
		t.Fatal("concurrent runs left mismatched files")
	}
}

func TestTLSRejectsInvalidStorageConfig(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		raw   map[string]any
		error string
	}{
		{"bad validity", map[string]any{"validity": "30 days"}, "validity must be a duration"},
		{"empty validity", map[string]any{"validity": ""}, "validity must be a duration"},
		{"negative validity", map[string]any{"validity": "-1h"}, "validity must be at least"},
		{"short validity", map[string]any{"validity": "1s"}, "validity must be at least"},
		{"empty directory", map[string]any{"directory": " "}, "directory must not be empty"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, err := New(tc.raw); err == nil || !strings.Contains(err.Error(), tc.error) {
				t.Fatalf("New() error = %v, want %q", err, tc.error)
			}
		})
	}
	steptest.BuildAs[*Runner](t, New, map[string]any{"validity": "{{ .vars.validity }}", "directory": "{{ .vars.directory }}"})
}

func testNames(t *testing.T, host string) certificateNames {
	t.Helper()
	names, err := parseHosts([]string{host}, false)
	if err != nil {
		t.Fatal(err)
	}
	return names
}

func readStored(t *testing.T, directory string) map[string]string {
	t.Helper()
	files := make(map[string]string)
	for _, name := range []string{caFilename, certFilename, keyFilename} {
		data, err := os.ReadFile(filepath.Join(directory, name))
		if err != nil {
			t.Fatal(err)
		}
		files[name] = string(data)
	}
	return files
}
