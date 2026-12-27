//go:build !linux && !darwin && !windows

package stationupdate

import "context"

func trusted(string, bool, int) error                    { return errUnavailable }
func writable(string) bool                               { return false }
func (s *Service) available() bool                       { return false }
func (s *Service) submit(context.Context, request) error { return errUnavailable }
func (s *Service) installWindows(context.Context, request, packages, func() error, bool) error {
	return errUnavailable
}

func privileged() bool  { return false }
func quietInput() error { return errUnavailable }
