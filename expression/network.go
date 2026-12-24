package expression

import (
	"fmt"
	"net"
	"net/mail"
	"net/netip"
	"strconv"
	"strings"
)

// IsIP reports whether value is an IPv4 or IPv6 address.
func IsIP(value string) bool {
	_, err := netip.ParseAddr(value)
	return err == nil
}

// IsIPv6 includes IPv4-mapped IPv6 addresses.
func IsIPv6(value string) bool {
	addr, _ := netip.ParseAddr(value)
	return addr.Is6()
}

// IsPrivateIP reports whether value is a private IPv4 or unique local IPv6 address.
func IsPrivateIP(value string) bool {
	addr, _ := netip.ParseAddr(value)
	return addr.IsPrivate()
}

// IsLoopbackIP reports whether value is a loopback address.
func IsLoopbackIP(value string) bool {
	addr, _ := netip.ParseAddr(value)
	return addr.IsLoopback()
}

// CIDRContains tests an address against a prefix without resolving hostnames.
// It ignores IPv6 zones and matches IPv4-mapped addresses against IPv4 prefixes.
func CIDRContains(cidr, value string) (bool, error) {
	prefix, err := netip.ParsePrefix(cidr)
	if err != nil {
		return false, fmt.Errorf("parsing CIDR prefix: %w", err)
	}
	addr, err := netip.ParseAddr(value)
	if err != nil {
		return false, fmt.Errorf("parsing IP address: %w", err)
	}
	addr = addr.WithZone("")
	if prefix.Addr().Is4() {
		addr = addr.Unmap()
	}
	return prefix.Contains(addr), nil
}

// JoinHostPort combines a bare host and a numeric port, adding IPv6 brackets.
func JoinHostPort(host string, port any) (string, error) {
	if err := checkHost(host); err != nil {
		return "", err
	}
	number, err := portNumber(port)
	if err != nil {
		return "", err
	}
	return net.JoinHostPort(host, strconv.Itoa(number)), nil
}

// SplitHostPort returns a bare host and an integer port.
func SplitHostPort(value string) (map[string]any, error) {
	host, port, err := net.SplitHostPort(value)
	if err != nil {
		return nil, fmt.Errorf("splitting host and port: %w", err)
	}
	if err := checkHost(host); err != nil {
		return nil, err
	}
	number, err := portNumber(port)
	if err != nil {
		return nil, err
	}
	return map[string]any{"host": host, "port": number}, nil
}

func checkHost(host string) error {
	if strings.ContainsAny(host, "[]/ \t\r\n") || (strings.Contains(host, ":") && !IsIPv6(host)) {
		return fmt.Errorf("expected a bare host or unbracketed IPv6 address")
	}
	return nil
}

func portNumber(value any) (int, error) {
	if text, ok := value.(string); ok {
		number, err := strconv.ParseUint(text, 10, 16)
		if err != nil {
			return 0, fmt.Errorf("parsing port: %w", err)
		}
		return int(number), nil
	}
	number, err := integerArgument("port", value)
	if err != nil {
		return 0, err
	}
	if number < 0 || number > 65535 {
		return 0, fmt.Errorf("port must be between 0 and 65535")
	}
	return number, nil
}

// ParseEmail parses one mailbox, with an optional display name.
func ParseEmail(value string) (map[string]any, error) {
	addr, err := mail.ParseAddress(value)
	if err != nil {
		return nil, fmt.Errorf("parsing email address: %w", err)
	}
	return map[string]any{"name": addr.Name, "address": addr.Address}, nil
}
