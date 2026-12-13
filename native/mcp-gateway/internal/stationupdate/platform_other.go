//go:build !linux && !windows

package stationupdate

import "context"

func assetDirectory(string) (string, error)              { return "", errUnavailable }
func trusted(string, bool, int) error                    { return errUnavailable }
func writable(string) bool                               { return false }
func (s *Service) available() bool                       { return false }
func (s *Service) submit(context.Context, request) error { return errUnavailable }
func (s *Service) installWindows(context.Context, request, packages, func() error, bool) error {
	return errUnavailable
}
func (s *Service) WebStatus() string                       { return "unavailable" }
func (s *Service) PackageAllowed() bool                    { return false }
func privileged() bool                                     { return false }
func (s *Service) restart(context.Context) (reload, error) { return nil, errUnavailable }
func quietInput() error                                    { return errUnavailable }
func launchRuntime(string) error                           { return errReady }
