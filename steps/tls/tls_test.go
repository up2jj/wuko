package tls

import (
	"context"
	cryptotls "crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/up2jj/wuko/internal/steptest"
	"github.com/up2jj/wuko/internal/testfs"
	"github.com/up2jj/wuko/step"
)

func TestTLSIssuesServerCertificate(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		raw  map[string]any
		dns  []string
		ips  []net.IP
	}{
		{name: "default hosts", dns: []string{"localhost"}, ips: []net.IP{net.ParseIP("127.0.0.1").To4(), net.ParseIP("::1")}},
		{
			name: "explicit hosts replace defaults",
			raw:  map[string]any{"hosts": []any{"api.test", "alt-api.test.", "192.0.2.1", "2001:db8::1"}},
			dns:  []string{"api.test", "alt-api.test"},
			ips:  []net.IP{net.ParseIP("192.0.2.1").To4(), net.ParseIP("2001:db8::1")},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			runner := steptest.BuildAs[*Runner](t, New, tt.raw)
			result, err := runner.Run(t.Context(), step.Request{})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := runner.Cleanup(t.Context(), result); err != nil {
					t.Error(err)
				}
			})
			certPath := result.Outputs["cert_file"].(string)
			keyPath := result.Outputs["key_file"].(string)
			caPath := result.Outputs["ca_file"].(string)
			directory := filepath.Dir(keyPath)
			for _, path := range []string{certPath, keyPath, caPath} {
				if !filepath.IsAbs(path) || filepath.Dir(path) != directory {
					t.Fatalf("path %q should be absolute and under %q", path, directory)
				}
			}
			for _, path := range []string{directory, keyPath} {
				info, err := os.Stat(path)
				if err != nil {
					t.Fatal(err)
				}
				if info.Mode().Perm()&0o077 != 0 {
					t.Errorf("%s is not private: %o", path, info.Mode().Perm())
				}
			}
			entries, err := os.ReadDir(directory)
			if err != nil {
				t.Fatal(err)
			}
			var filenames []string
			for _, entry := range entries {
				filenames = append(filenames, entry.Name())
			}
			if diff := cmp.Diff([]string{"ca.pem", "cert.pem", "key.pem"}, filenames); diff != "" {
				t.Errorf("TLS files (-want +got):\n%s", diff)
			}

			pair, err := cryptotls.LoadX509KeyPair(certPath, keyPath)
			if err != nil {
				t.Fatal(err)
			}
			leaf := pair.Leaf
			if diff := cmp.Diff(tt.dns, leaf.DNSNames); diff != "" {
				t.Errorf("DNS names (-want +got):\n%s", diff)
			}
			if diff := cmp.Diff(tt.ips, leaf.IPAddresses); diff != "" {
				t.Errorf("IP addresses (-want +got):\n%s", diff)
			}
			caPEM, err := os.ReadFile(caPath)
			if err != nil {
				t.Fatal(err)
			}
			block, remainder := pem.Decode(caPEM)
			if block == nil || block.Type != "CERTIFICATE" || len(remainder) != 0 {
				t.Fatal("ca_file must contain only a certificate")
			}
			ca, err := x509.ParseCertificate(block.Bytes)
			if err != nil {
				t.Fatal(err)
			}
			if !ca.IsCA || leaf.IsCA || !leaf.NotAfter.Equal(ca.NotAfter) {
				t.Fatalf("unexpected certificate constraints: CA=%v leaf CA=%v leaf expires=%v CA expires=%v", ca.IsCA, leaf.IsCA, leaf.NotAfter, ca.NotAfter)
			}
			roots := x509.NewCertPool()
			roots.AddCert(ca)
			if _, err := leaf.Verify(x509.VerifyOptions{Roots: roots, DNSName: tt.dns[0]}); err != nil {
				t.Fatalf("verifying server certificate: %v", err)
			}
			if _, err := leaf.Verify(x509.VerifyOptions{Roots: roots, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}); err == nil {
				t.Error("server certificate verified for client authentication")
			}
		})
	}
}

func TestTLSRejectsInvalidHosts(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		raw   map[string]any
		error string
	}{
		{"empty list", map[string]any{"hosts": []any{}}, "hosts must contain at least one"},
		{"null list", map[string]any{"hosts": nil}, "hosts must contain at least one"},
		{"scalar", map[string]any{"hosts": "api.test"}, "want []string"},
		{"non-string host", map[string]any{"hosts": []any{123}}, "want string"},
		{"blank host", map[string]any{"hosts": []any{""}}, "hosts[0]"},
		{"URL", map[string]any{"hosts": []any{"https://api.test"}}, "hosts[0]"},
		{"port", map[string]any{"hosts": []any{"api.test", "[::1]:8443"}}, "hosts[1]"},
		{"malformed IP", map[string]any{"hosts": []any{"127.0.0.999"}}, "hosts[0]"},
		{"wildcard", map[string]any{"hosts": []any{"*.api.test"}}, "hosts[0]"},
		{"unknown field", map[string]any{"host": "api.test"}, "field host"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if _, err := New(tt.raw); err == nil || !strings.Contains(err.Error(), tt.error) {
				t.Fatalf("New() error = %v, want %q", err, tt.error)
			}
		})
	}

	runner := steptest.BuildAs[*Runner](t, New, map[string]any{"hosts": []any{"{{ .vars.name }}"}})
	if _, err := runner.Run(t.Context(), step.Request{}); err == nil || !strings.Contains(err.Error(), "hosts[0]") {
		t.Fatalf("unresolved host error = %v", err)
	}
}

func TestTLSRunsHaveIsolatedFilesAndAuthorities(t *testing.T) {
	t.Parallel()
	runner := steptest.BuildAs[*Runner](t, New, nil)
	var results [2]step.Result
	var runErrors [2]error
	var runs sync.WaitGroup
	for index := range results {
		runs.Go(func() {
			results[index], runErrors[index] = runner.Run(t.Context(), step.Request{})
		})
	}
	runs.Wait()
	for index, result := range results {
		if runErrors[index] == nil {
			t.Cleanup(func() {
				if err := runner.Cleanup(t.Context(), result); err != nil {
					t.Error(err)
				}
			})
		}
	}
	if err := errors.Join(runErrors[:]...); err != nil {
		t.Fatal(err)
	}
	firstCA := results[0].Outputs["ca_file"].(string)
	secondCA := results[1].Outputs["ca_file"].(string)
	if filepath.Dir(firstCA) == filepath.Dir(secondCA) {
		t.Fatal("concurrent steps shared a directory")
	}
	firstPEM, err := os.ReadFile(firstCA)
	if err != nil {
		t.Fatal(err)
	}
	secondPEM, err := os.ReadFile(secondCA)
	if err != nil {
		t.Fatal(err)
	}
	if string(firstPEM) == string(secondPEM) {
		t.Fatal("concurrent steps shared a CA")
	}
	if err := runner.Cleanup(t.Context(), results[0]); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Dir(firstCA)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("first TLS directory remains: %v", err)
	}
	if _, err := os.Stat(secondCA); err != nil {
		t.Errorf("first cleanup affected the second directory: %v", err)
	}
}

func TestTLSRollsBackIncompleteWrites(t *testing.T) {
	t.Parallel()
	directory := filepath.Join(t.TempDir(), "credentials")
	// Force the last write to fail after the two certificates have been written.
	testfs.MkdirAll(t, filepath.Join(directory, keyFilename), 0o700)
	material := certificateMaterial{certPEM: []byte("cert"), caPEM: []byte("CA"), keyPEM: []byte("key")}
	if err := writeMaterial(t.Context(), directory, material); err == nil || !strings.Contains(err.Error(), keyFilename) {
		t.Fatalf("writeMaterial() error = %v, want key write error", err)
	}
	if _, err := os.Stat(directory); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("incomplete TLS directory remains: %v", err)
	}
}

func TestTLSHonorsCancellation(t *testing.T) {
	t.Parallel()
	runner := steptest.BuildAs[*Runner](t, New, nil)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := runner.Run(ctx, step.Request{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("Run() error = %v, want context.Canceled", err)
	}
}
