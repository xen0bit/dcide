//go:build !linux

package gui

import "errors"

func grabWindow(uint64, int, int, string) error {
	return errors.New("--screenshot works on Linux only")
}
