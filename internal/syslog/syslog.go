// Package syslog sends bounded datagrams to the host's local syslog socket.
package syslog

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"regexp"
	"strings"
	"syscall"
	"time"
	"unicode"
)

const (
	DefaultTag      = "wuko"
	DefaultFacility = "user"

	// macOS rejects local datagrams over 2048 bytes. Use one limit on every host.
	maxRecordBytes = 2000
	writeTimeout   = time.Second
	retryDelay     = 5 * time.Millisecond
)

// Syslog priority encodes the facility in the high bits and severity in the low three.
var facilities = map[string]int{
	"kern": 0, "user": 1, "mail": 2, "daemon": 3, "auth": 4, "syslog": 5,
	"lpr": 6, "news": 7, "uucp": 8, "cron": 9, "authpriv": 10, "ftp": 11,
	"local0": 16, "local1": 17, "local2": 18, "local3": 19,
	"local4": 20, "local5": 21, "local6": 22, "local7": 23,
}

var levels = map[string]int{
	"emerg": 0, "alert": 1, "crit": 2, "err": 3, "error": 3,
	"warning": 4, "warn": 4, "notice": 5, "info": 6, "debug": 7,
}

var tagPattern = regexp.MustCompile(`^[a-zA-Z0-9_.-]{1,48}$`)

func ValidateTag(tag string) error {
	if !tagPattern.MatchString(tag) {
		return fmt.Errorf("syslog tag must contain 1 to 48 ASCII letters, digits, dots, underscores or hyphens")
	}
	return nil
}

func ValidateFacility(facility string) error {
	if _, ok := facilities[facility]; !ok {
		return fmt.Errorf("unknown syslog facility (use user, daemon, local0 to local7 or another standard facility)")
	}
	return nil
}

func ValidateLevel(level string) error {
	if _, ok := levels[level]; !ok {
		return fmt.Errorf("syslog level must be emerg, alert, crit, err, error, warning, warn, notice, info or debug")
	}
	return nil
}

// Write uses a fresh socket per record so a daemon restart needs no reconnect logic.
// Unlike log/syslog, the write has a deadline even when the daemon's queue is full. A write
// that runs out of time returns an error matching os.ErrDeadlineExceeded.
func Write(ctx context.Context, tag, facility, level, message string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := ValidateTag(tag); err != nil {
		return err
	}
	if err := ValidateFacility(facility); err != nil {
		return err
	}
	if err := ValidateLevel(level); err != nil {
		return err
	}
	record := formatRecord(tag, facility, level, message)
	paths := []string{"/dev/log", "/var/run/syslog", "/var/run/log"}
	if socket := os.Getenv("WUKO_SYSLOG_SOCKET"); socket != "" {
		paths = []string{socket}
	}
	deadline := time.Now().Add(writeTimeout)
	if limit, ok := ctx.Deadline(); ok && limit.Before(deadline) {
		deadline = limit
	}
	dialer := net.Dialer{Deadline: deadline}
	var firstErr error
	for _, path := range paths {
		conn, err := dialer.DialContext(ctx, "unixgram", path)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		defer conn.Close()
		if err := conn.SetWriteDeadline(deadline); err != nil {
			return fmt.Errorf("setting syslog deadline: %w", err)
		}
		if err := send(ctx, conn, record, deadline); err != nil {
			return fmt.Errorf("writing syslog message: %w", err)
		}
		return nil
	}
	return fmt.Errorf("connecting to local syslog: %w", firstErr)
}

// formatRecord builds one single-line record, shortening the message to fit maxRecordBytes.
func formatRecord(tag, facility, level, message string) []byte {
	// Shorten first so a huge message is not copied, then again because mapping can grow it.
	message = message[:min(len(message), maxRecordBytes+1)]
	message = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == '\u2028' || r == '\u2029' {
			return ' '
		}
		return r
	}, message)
	priority := facilities[facility]<<3 | levels[level]
	record := fmt.Sprintf("<%d>%s %s[%d]: %s", priority, time.Now().Format(time.Stamp), tag, os.Getpid(), message)
	if len(record) > maxRecordBytes {
		const marker = "..."
		record = strings.ToValidUTF8(record[:maxRecordBytes-len(marker)], "") + marker
	}
	return []byte(record)
}

// send retries while the receiver's queue is full. Linux blocks in Write until the deadline,
// but macOS returns ENOBUFS at once.
func send(ctx context.Context, conn net.Conn, record []byte, deadline time.Time) error {
	for {
		_, err := conn.Write(record)
		if !errors.Is(err, syscall.ENOBUFS) {
			return err
		}
		if !time.Now().Add(retryDelay).Before(deadline) {
			return fmt.Errorf("%w: %w", os.ErrDeadlineExceeded, err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(retryDelay):
		}
	}
}
