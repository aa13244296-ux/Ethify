package client

import (
	"errors"
	"fmt"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

func openTransferPath(path string, reveal bool) error {
	if reveal {
		return execHidden("explorer.exe", "/select,", path).Start()
	}
	verb, err := windows.UTF16PtrFromString("open")
	if err != nil {
		return fmt.Errorf("prepare Windows file action: %w", err)
	}
	target, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return fmt.Errorf("prepare file path: %w", err)
	}
	shell32 := windows.NewLazySystemDLL("shell32.dll")
	if err := shell32.Load(); err != nil {
		return fmt.Errorf("load Windows shell: %w", err)
	}
	result, _, _ := shell32.NewProc("ShellExecuteW").Call(
		0,
		uintptr(unsafe.Pointer(verb)),
		uintptr(unsafe.Pointer(target)),
		0,
		0,
		1,
	)
	if result <= 32 {
		return fmt.Errorf("could not open %q (ShellExecuteW error %d)", path, result)
	}
	return nil
}

func chooseTransferDirectory() (string, error) {
	command := `$dialog = New-Object System.Windows.Forms.FolderBrowserDialog; if ($dialog.ShowDialog() -eq [System.Windows.Forms.DialogResult]::OK) { [Console]::Write($dialog.SelectedPath) }`
	output, err := execHidden("powershell.exe", "-NoProfile", "-STA", "-Command", "Add-Type -AssemblyName System.Windows.Forms; "+command).Output()
	if err != nil {
		return "", err
	}
	path := strings.TrimSpace(string(output))
	if path == "" {
		return "", errors.New("folder selection was cancelled")
	}
	return path, nil
}
