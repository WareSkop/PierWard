//go:build !windows

package main

import (
	"context"
	"fmt"
)

func runAsWindowsServiceIfNeeded(_ func(context.Context) error) (bool, error) {
	return false, nil
}

func handleServiceSubcommand(args []string) error {
	action := ""
	if len(args) > 0 {
		action = args[0]
	}
	return fmt.Errorf("windows service action %q is only supported on Windows; on Linux use deploy/systemd/pierward-proxy.service", action)
}
