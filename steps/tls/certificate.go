package tls

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"net"
	"strings"
	"time"
)

const (
	defaultValidity = 24 * time.Hour
	minimumValidity = time.Minute
	// clockSkew backdates certificates for clients whose clock runs slightly behind.
	clockSkew    = time.Minute
	caCommonName = "Wuko workflow TLS CA"
)

type certificateNames struct {
	dns []string
	ips []net.IP
}

func parseHosts(hosts []string, allowTemplates bool) (certificateNames, error) {
	if len(hosts) == 0 {
		return certificateNames{}, fmt.Errorf("hosts must contain at least one DNS name or IP address")
	}
	var names certificateNames
	for index, host := range hosts {
		if allowTemplates && strings.Contains(host, "{{") {
			continue
		}
		if ip := net.ParseIP(host); ip != nil {
			names.ips = append(names.ips, ip)
			continue
		}
		name := strings.TrimSuffix(host, ".")
		if !validDNSName(name) {
			return certificateNames{}, fmt.Errorf("hosts[%d] must be a DNS name or IP address without a port, got %q", index, host)
		}
		names.dns = append(names.dns, name)
	}
	return names, nil
}

func validDNSName(name string) bool {
	if len(name) > 253 {
		return false
	}
	// A numeric final label can be a malformed IP address, not a DNS hostname.
	lastLabel := name[strings.LastIndexByte(name, '.')+1:]
	if strings.Trim(lastLabel, "0123456789") == "" {
		return false
	}
	for label := range strings.SplitSeq(name, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for i := range len(label) {
			char := label[i]
			if !(char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' ||
				char >= '0' && char <= '9' || char == '-') {
				return false
			}
		}
	}
	return true
}

type certificateMaterial struct {
	certPEM []byte
	keyPEM  []byte
	caPEM   []byte
}

func issueCertificate(names certificateNames, validity time.Duration, now time.Time) (certificateMaterial, error) {
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return certificateMaterial{}, fmt.Errorf("generating TLS CA key: %w", err)
	}
	caTemplate := &x509.Certificate{
		Subject:               pkix.Name{CommonName: caCommonName},
		NotBefore:             now.Add(-clockSkew),
		NotAfter:              now.Add(validity),
		KeyUsage:              x509.KeyUsageCertSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
		MaxPathLenZero:        true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTemplate, caTemplate, &caKey.PublicKey, caKey)
	if err != nil {
		return certificateMaterial{}, fmt.Errorf("creating TLS CA certificate: %w", err)
	}
	ca, err := x509.ParseCertificate(caDER)
	if err != nil {
		return certificateMaterial{}, fmt.Errorf("parsing TLS CA certificate: %w", err)
	}

	serverKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return certificateMaterial{}, fmt.Errorf("generating TLS server key: %w", err)
	}
	server := &x509.Certificate{
		NotBefore:             ca.NotBefore,
		NotAfter:              ca.NotAfter,
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		DNSNames:              names.dns,
		IPAddresses:           names.ips,
	}
	serverDER, err := x509.CreateCertificate(rand.Reader, server, ca, &serverKey.PublicKey, caKey)
	if err != nil {
		return certificateMaterial{}, fmt.Errorf("signing TLS server certificate: %w", err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(serverKey)
	if err != nil {
		return certificateMaterial{}, fmt.Errorf("encoding TLS server key: %w", err)
	}
	return certificateMaterial{
		certPEM: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: serverDER}),
		keyPEM:  pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}),
		caPEM:   pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}),
	}, nil
}
