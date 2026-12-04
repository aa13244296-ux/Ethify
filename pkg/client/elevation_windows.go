//go:build windows

package client

import (
	"fmt"
	"strconv"
	"unsafe"

	"golang.org/x/sys/windows"
)

func isProcessElevated() bool {
	token := windows.GetCurrentProcessToken()
	return token.IsElevated()
}

func relaunchAsAdministrator(executable, httpAddress string) error {
	return runAsAdministrator(executable, "--restart-as-admin --http "+strconv.Quote(httpAddress))
}

func runAsAdministrator(executable, parameters string) error {
	verb, err := windows.UTF16PtrFromString("runas")
	if err != nil {
		return fmt.Errorf("prepare Windows elevation request: %w", err)
	}
	file, err := windows.UTF16PtrFromString(executable)
	if err != nil {
		return fmt.Errorf("prepare Splixo executable path: %w", err)
	}
	arguments, err := windows.UTF16PtrFromString(parameters)
	if err != nil {
		return fmt.Errorf("prepare elevated task arguments: %w", err)
	}
	shell32 := windows.NewLazySystemDLL("shell32.dll")
	if err := shell32.Load(); err != nil {
		return fmt.Errorf("load Windows shell: %w", err)
	}
	result, _, _ := shell32.NewProc("ShellExecuteW").Call(
		0,
		uintptr(unsafe.Pointer(verb)),
		uintptr(unsafe.Pointer(file)),
		uintptr(unsafe.Pointer(arguments)),
		0,
		1,
	)
	if result <= 32 {
		return fmt.Errorf("could not launch elevated Splixo task (ShellExecuteW error %d)", result)
	}
	return nil
}
