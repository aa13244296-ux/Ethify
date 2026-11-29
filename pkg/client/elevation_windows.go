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
	verb, err := windows.UTF16PtrFromString("runas")
	if err != nil {
		return fmt.Errorf("prepare Windows elevation request: %w", err)
	}
	file, err := windows.UTF16PtrFromString(executable)
	if err != nil {
		return fmt.Errorf("prepare Ethify executable path: %w", err)
	}
	parameters, err := windows.UTF16PtrFromString("--restart-as-admin --http " + strconv.Quote(httpAddress))
	if err != nil {
		return fmt.Errorf("prepare Ethify restart arguments: %w", err)
	}
	shell32 := windows.NewLazySystemDLL("shell32.dll")
	if err := shell32.Load(); err != nil {
		return fmt.Errorf("load Windows shell: %w", err)
	}
	result, _, _ := shell32.NewProc("ShellExecuteW").Call(
		0,
		uintptr(unsafe.Pointer(verb)),
		uintptr(unsafe.Pointer(file)),
		uintptr(unsafe.Pointer(parameters)),
		0,
		1,
	)
	if result <= 32 {
		return fmt.Errorf("windows could not restart Ethify as Administrator (ShellExecuteW error %d)", result)
	}
	return nil
}
