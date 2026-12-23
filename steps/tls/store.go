package tls

import (
	"context"
	cryptotls "crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/up2jj/wuko/internal/filelock"
	"github.com/up2jj/wuko/internal/fsutil"
)

const lockFilename = ".wuko-tls.lock"

// ensureStored leaves a certificate for names in directory, reusing the current
// one while it still matches the configuration.
func ensureStored(ctx context.Context, directory string, names certificateNames, validity time.Duration, now time.Time) (err error) {
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return fmt.Errorf("creating TLS directory: %w", err)
	}
	lock, err := filelock.Acquire(ctx, filepath.Join(directory, lockFilename))
	if err != nil {
		return fmt.Errorf("locking TLS directory: %w", err)
	}
	defer func() { err = errors.Join(err, lock.Release()) }()

	ca, err := storedCA(directory)
	if err != nil {
		return err
	}
	if ca != nil && reusable(directory, ca, names, validity, now) {
		if err := os.Chmod(filepath.Join(directory, keyFilename), 0o600); err != nil {
			return fmt.Errorf("protecting TLS %s: %w", keyFilename, err)
		}
		return nil
	}
	material, err := issueCertificate(names, validity, now)
	if err != nil {
		return err
	}
	// The CA goes first: it marks the directory as managed, so an interrupted
	// write is replaced by the next run rather than mistaken for foreign files.
	for _, file := range []struct {
		name string
		data []byte
	}{
		{caFilename, material.caPEM},
		{keyFilename, material.keyPEM},
		{certFilename, material.certPEM},
	} {
		if err := fsutil.WriteFileAtomic(filepath.Join(directory, file.name), file.data, 0o600); err != nil {
			return fmt.Errorf("writing TLS %s: %w", file.name, err)
		}
	}
	return nil
}

// storedCA returns the CA certificate Wuko stored in directory, or nil when the
// directory holds no certificate files. Files from another issuer are an error,
// so a mistyped directory never costs the user a private key.
func storedCA(directory string) (*x509.Certificate, error) {
	data, err := os.ReadFile(filepath.Join(directory, caFilename))
	if errors.Is(err, os.ErrNotExist) {
		for _, name := range []string{certFilename, keyFilename} {
			if _, err := os.Lstat(filepath.Join(directory, name)); err == nil {
				return nil, foreignFileError(directory, name)
			} else if !errors.Is(err, os.ErrNotExist) {
				return nil, fmt.Errorf("inspecting TLS %s: %w", name, err)
			}
		}
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading TLS %s: %w", caFilename, err)
	}
	block, _ := pem.Decode(data)
	if block == nil {
		return nil, foreignFileError(directory, caFilename)
	}
	ca, err := x509.ParseCertificate(block.Bytes)
	if err != nil || ca.Subject.CommonName != caCommonName {
		return nil, foreignFileError(directory, caFilename)
	}
	return ca, nil
}

func foreignFileError(directory, name string) error {
	return fmt.Errorf("directory %s contains a %s that Wuko did not issue; use another directory or move the file", directory, name)
}

func reusable(directory string, ca *x509.Certificate, names certificateNames, validity time.Duration, now time.Time) bool {
	pair, err := cryptotls.LoadX509KeyPair(filepath.Join(directory, certFilename), filepath.Join(directory, keyFilename))
	if err != nil {
		return false
	}
	leaf := pair.Leaf
	if !slices.Equal(leaf.DNSNames, names.dns) || !slices.EqualFunc(leaf.IPAddresses, names.ips, net.IP.Equal) {
		return false
	}
	// Certificates store whole seconds, so compare lifetimes with that precision.
	issuedFor := leaf.NotAfter.Sub(leaf.NotBefore) - clockSkew
	if (issuedFor - validity).Abs() > time.Second {
		return false
	}
	if leaf.NotAfter.Sub(now) < min(24*time.Hour, validity/10) {
		return false
	}
	roots := x509.NewCertPool()
	roots.AddCert(ca)
	_, err = leaf.Verify(x509.VerifyOptions{Roots: roots, CurrentTime: now})
	return err == nil
}
