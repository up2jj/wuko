//go:build !linux

package service

import "errors"

// Supervise is only used by OpenRC on Linux.
func Supervise([]string) error { return errors.New("OpenRC supervision requires Linux") }
