//go:build windows

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
)

const windowsServiceName = "PierWardHub"

type pierwardHubService struct {
	runFn func(context.Context) error
}

func (s *pierwardHubService) Execute(_ []string, r <-chan svc.ChangeRequest, changes chan<- svc.Status) (bool, uint32) {
	const cmdsAccepted = svc.AcceptStop | svc.AcceptShutdown
	changes <- svc.Status{State: svc.StartPending}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	errCh := make(chan error, 1)
	go func() {
		errCh <- s.runFn(ctx)
	}()

	changes <- svc.Status{State: svc.Running, Accepts: cmdsAccepted}

	for {
		select {
		case c := <-r:
			switch c.Cmd {
			case svc.Interrogate:
				changes <- c.CurrentStatus
			case svc.Stop, svc.Shutdown:
				changes <- svc.Status{State: svc.StopPending}
				cancel()
				<-errCh
				return false, 0
			}
		case err := <-errCh:
			if err != nil {
				return false, 1
			}
			return false, 0
		}
	}
}

func runAsWindowsServiceIfNeeded(runFn func(context.Context) error) (bool, error) {
	isSvc, err := svc.IsWindowsService()
	if err != nil || !isSvc {
		return false, err
	}
	return true, svc.Run(windowsServiceName, &pierwardHubService{runFn: runFn})
}

func handleServiceSubcommand(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: pierward-hub service [install|uninstall]")
	}
	exePath, err := os.Executable()
	if err != nil {
		return err
	}
	m, err := mgr.Connect()
	if err != nil {
		return fmt.Errorf("connect service manager: %w", err)
	}
	defer func() { _ = m.Disconnect() }()

	switch args[0] {
	case "install":
		s, err := m.CreateService(windowsServiceName, exePath, mgr.Config{
			DisplayName: "PierWard Control Plane Hub",
			Description: "PierWard Central Hub Control Plane",
			StartType:   mgr.StartAutomatic,
		}, args[1:]...)
		if err != nil {
			return fmt.Errorf("create service: %w", err)
		}
		defer func() { _ = s.Close() }()
		_ = s.SetRecoveryActions([]mgr.RecoveryAction{
			{Type: mgr.ServiceRestart, Delay: 5 * time.Second},
			{Type: mgr.ServiceRestart, Delay: 5 * time.Second},
			{Type: mgr.ServiceRestart, Delay: 15 * time.Second},
		}, 60)
		fmt.Printf("Windows service %q installed.\n", windowsServiceName)
		return nil
	case "uninstall":
		s, err := m.OpenService(windowsServiceName)
		if err != nil {
			return fmt.Errorf("open service: %w", err)
		}
		defer func() { _ = s.Close() }()
		if err := s.Delete(); err != nil {
			return fmt.Errorf("delete service: %w", err)
		}
		fmt.Printf("Windows service %q removed.\n", windowsServiceName)
		return nil
	default:
		return fmt.Errorf("unknown service action %q (expected install or uninstall)", args[0])
	}
}
