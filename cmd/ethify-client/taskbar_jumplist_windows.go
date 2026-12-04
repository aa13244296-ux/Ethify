//go:build windows

package main

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"syscall"
	"time"
	"unsafe"

	ole "github.com/go-ole/go-ole"
)

const splixoAppUserModelID = "org.splixo.desktop"

var (
	shell32DLL                   = syscall.NewLazyDLL("shell32.dll")
	setCurrentProcessAppIDProc   = shell32DLL.NewProc("SetCurrentProcessExplicitAppUserModelID")
	getPropertyStoreFromNameProc = shell32DLL.NewProc("SHGetPropertyStoreFromParsingName")
	ole32DLL                     = syscall.NewLazyDLL("ole32.dll")
	coTaskMemAllocProc           = ole32DLL.NewProc("CoTaskMemAlloc")
	coInitializeExProc           = ole32DLL.NewProc("CoInitializeEx")
	coUninitializeProc           = ole32DLL.NewProc("CoUninitialize")
	propVariantClearProc         = ole32DLL.NewProc("PropVariantClear")
	jumpListUpdateMu             sync.Mutex
)

type propertyKey struct {
	formatID ole.GUID
	property uint32
}

type propVariant struct {
	valueType uint16
	reserved  [3]uint16
	value     uintptr
	padding   [8]byte
}

func setSplixoAppUserModelID() error {
	appID, err := syscall.UTF16PtrFromString(splixoAppUserModelID)
	if err != nil {
		return err
	}
	result, _, _ := setCurrentProcessAppIDProc.Call(uintptr(unsafe.Pointer(appID)))
	return checkHRESULT(result, "set process AppUserModelID")
}

func setPinnedTaskbarShortcutAppID() error {
	appData := os.Getenv("APPDATA")
	if appData == "" {
		return nil
	}
	taskbarDir := filepath.Join(appData, "Microsoft", "Internet Explorer", "Quick Launch", "User Pinned", "TaskBar")
	var shortcut string
	for _, name := range []string{"Splixo.lnk", "Ethify.lnk"} {
		candidate := filepath.Join(taskbarDir, name)
		if _, err := os.Stat(candidate); err == nil {
			shortcut = candidate
			break
		} else if !os.IsNotExist(err) {
			return fmt.Errorf("inspect pinned shortcut %q: %w", candidate, err)
		}
	}
	if shortcut == "" {
		return nil
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	result, _, _ := coInitializeExProc.Call(0, uintptr(ole.COINIT_APARTMENTTHREADED))
	if err := checkHRESULT(result, "initialize COM for pinned shortcut"); err != nil {
		return err
	}
	defer coUninitializeProc.Call()

	path, err := syscall.UTF16PtrFromString(shortcut)
	if err != nil {
		return err
	}
	storeIID := ole.NewGUID("886D8EEB-8CF2-4446-8D02-CDBA1DBDCF99")
	var store *ole.IUnknown
	result, _, _ = getPropertyStoreFromNameProc.Call(
		uintptr(unsafe.Pointer(path)),
		0,
		2, // GPS_READWRITE
		uintptr(unsafe.Pointer(storeIID)),
		uintptr(unsafe.Pointer(&store)),
	)
	if err := checkHRESULT(result, "open pinned shortcut property store"); err != nil {
		return err
	}
	if store == nil {
		return fmt.Errorf("open pinned shortcut property store returned no interface")
	}
	defer store.Release()

	appIDKey := propertyKey{
		formatID: *ole.NewGUID("9F4C2855-9F79-4B39-A8D0-E1D42DE1D5F3"),
		property: 5,
	}
	value, err := setPropertyString(store, appIDKey, splixoAppUserModelID)
	if err != nil {
		return fmt.Errorf("set pinned shortcut AppUserModelID: %w", err)
	}
	if err := callCOM(store, 7); err != nil {
		if clearErr := clearPropertyValue(value); clearErr != nil {
			return fmt.Errorf("commit pinned shortcut AppUserModelID: %w; %v", err, clearErr)
		}
		return fmt.Errorf("commit pinned shortcut AppUserModelID: %w", err)
	}
	return clearPropertyValue(value)
}

func startTaskbarJumpList(bridge *DesktopBridge) {
	go func() {
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()

		var lastActive *bool
		statusErrorLogged := false
		for {
			active, err := bridge.localRouterActive()
			if err != nil {
				if !statusErrorLogged {
					log.Printf("[Taskbar] Could not read Master Router status: %v", err)
					statusErrorLogged = true
				}
			} else {
				statusErrorLogged = false
				if lastActive == nil || *lastActive != active {
					if err := updateTaskbarJumpList(active); err != nil {
						log.Printf("[Taskbar] Could not update Jump List: %v", err)
					} else {
						current := active
						lastActive = &current
					}
				}
			}

			select {
			case <-bridge.runtimeContext().Done():
				return
			case <-ticker.C:
			}
		}
	}()
}

func refreshTaskbarJumpList(routerActive bool) {
	if err := updateTaskbarJumpList(routerActive); err != nil {
		log.Printf("[Taskbar] Could not update Jump List: %v", err)
	}
}

func updateTaskbarJumpList(routerActive bool) error {
	jumpListUpdateMu.Lock()
	defer jumpListUpdateMu.Unlock()

	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	result, _, _ := coInitializeExProc.Call(0, uintptr(ole.COINIT_APARTMENTTHREADED))
	if err := checkHRESULT(result, "initialize COM"); err != nil {
		return err
	}
	defer coUninitializeProc.Call()

	destinationList, err := ole.CreateInstance(
		ole.NewGUID("77F10CF0-3DB5-4966-B520-B7C54FD35ED6"),
		ole.NewGUID("6332DEBF-87B5-4670-90C0-5E57B408A49E"),
	)
	if err != nil {
		return fmt.Errorf("create custom destination list: %w", err)
	}
	defer destinationList.Release()

	appID, err := syscall.UTF16PtrFromString(splixoAppUserModelID)
	if err != nil {
		return err
	}
	if err := callCOM(destinationList, 3, uintptr(unsafe.Pointer(appID))); err != nil {
		return fmt.Errorf("set Jump List AppUserModelID: %w", err)
	}

	var slots uint32
	var removedItems *ole.IUnknown
	objectArrayIID := ole.NewGUID("92CA9DCD-5622-4BBA-A805-5E9F541BD8C9")
	if err := callCOM(destinationList, 4,
		uintptr(unsafe.Pointer(&slots)),
		uintptr(unsafe.Pointer(objectArrayIID)),
		uintptr(unsafe.Pointer(&removedItems)),
	); err != nil {
		return fmt.Errorf("begin Jump List update: %w", err)
	}
	if removedItems != nil {
		defer removedItems.Release()
	}
	committed := false
	defer func() {
		if !committed {
			_ = callCOM(destinationList, 11)
		}
	}()

	collection, err := ole.CreateInstance(
		ole.NewGUID("2D3468C1-36A7-43B6-AC24-D3F02FD9607A"),
		ole.NewGUID("5632B1A4-E38A-400A-928A-D4CD63230295"),
	)
	if err != nil {
		return fmt.Errorf("create task collection: %w", err)
	}
	defer collection.Release()

	executable, err := os.Executable()
	if err != nil {
		return fmt.Errorf("resolve Splixo executable: %w", err)
	}
	tasks := []struct {
		title       string
		description string
		action      string
	}{
		{routerMenuTitle(routerActive), routerMenuTitle(routerActive), taskbarActionRouterToggle},
	}
	for _, task := range tasks {
		if err := addJumpListTask(collection, executable, task.title, task.description, task.action); err != nil {
			return err
		}
	}

	if err := callCOM(destinationList, 7, uintptr(unsafe.Pointer(collection))); err != nil {
		return fmt.Errorf("add Jump List tasks: %w", err)
	}
	if err := callCOM(destinationList, 8); err != nil {
		return fmt.Errorf("commit Jump List: %w", err)
	}
	committed = true
	return nil
}

func addJumpListTask(collection *ole.IUnknown, executable, title, description, action string) error {
	shellLink, err := ole.CreateInstance(
		ole.NewGUID("00021401-0000-0000-C000-000000000046"),
		ole.NewGUID("000214F9-0000-0000-C000-000000000046"),
	)
	if err != nil {
		return fmt.Errorf("create task link %q: %w", title, err)
	}
	defer shellLink.Release()

	path, err := syscall.UTF16PtrFromString(executable)
	if err != nil {
		return err
	}
	args, err := syscall.UTF16PtrFromString("--taskbar-action=" + action)
	if err != nil {
		return err
	}
	helpText, err := syscall.UTF16PtrFromString(description)
	if err != nil {
		return err
	}
	if err := callCOM(shellLink, 20, uintptr(unsafe.Pointer(path))); err != nil {
		return fmt.Errorf("set task executable %q: %w", title, err)
	}
	if err := callCOM(shellLink, 11, uintptr(unsafe.Pointer(args))); err != nil {
		return fmt.Errorf("set task arguments %q: %w", title, err)
	}
	if err := callCOM(shellLink, 7, uintptr(unsafe.Pointer(helpText))); err != nil {
		return fmt.Errorf("set task description %q: %w", title, err)
	}

	propertyStoreIID := ole.NewGUID("886D8EEB-8CF2-4446-8D02-CDBA1DBDCF99")
	var propertyStore *ole.IUnknown
	if err := shellLink.PutQueryInterface(propertyStoreIID, &propertyStore); err != nil {
		return fmt.Errorf("get task property store %q: %w", title, err)
	}
	defer propertyStore.Release()

	titleKey := propertyKey{
		formatID: *ole.NewGUID("F29F85E0-4FF9-1068-AB91-08002B27B3D9"),
		property: 2,
	}
	value, err := setPropertyString(propertyStore, titleKey, title)
	if err != nil {
		return fmt.Errorf("set task title %q: %w", title, err)
	}
	if err := callCOM(propertyStore, 7); err != nil {
		if clearErr := clearPropertyValue(value); clearErr != nil {
			return fmt.Errorf("save task title %q: %w; %v", title, err, clearErr)
		}
		return fmt.Errorf("save task title %q: %w", title, err)
	}
	if err := clearPropertyValue(value); err != nil {
		return fmt.Errorf("clear task title %q: %w", title, err)
	}
	if err := callCOM(collection, 5, uintptr(unsafe.Pointer(shellLink))); err != nil {
		return fmt.Errorf("add task %q: %w", title, err)
	}
	return nil
}

func setPropertyString(store *ole.IUnknown, key propertyKey, value string) (*propVariant, error) {
	utf16Value, err := syscall.UTF16FromString(value)
	if err != nil {
		return nil, err
	}
	byteSize := uintptr(len(utf16Value) * 2)
	allocation, _, _ := coTaskMemAllocProc.Call(byteSize)
	if allocation == 0 {
		return nil, fmt.Errorf("allocate property string")
	}
	copy(unsafe.Slice((*uint16)(unsafe.Pointer(allocation)), len(utf16Value)), utf16Value)

	variant := &propVariant{valueType: 31, value: allocation} // VT_LPWSTR
	if err := callCOM(store, 6,
		uintptr(unsafe.Pointer(&key)),
		uintptr(unsafe.Pointer(variant)),
	); err != nil {
		if clearErr := clearPropertyValue(variant); clearErr != nil {
			return nil, fmt.Errorf("%w; %v", err, clearErr)
		}
		return nil, err
	}
	return variant, nil
}

func clearPropertyValue(value *propVariant) error {
	result, _, _ := propVariantClearProc.Call(uintptr(unsafe.Pointer(value)))
	return checkHRESULT(result, "clear property value")
}

func callCOM(object *ole.IUnknown, methodIndex uintptr, args ...uintptr) error {
	vtable := *(*uintptr)(unsafe.Pointer(object))
	method := *(*uintptr)(unsafe.Pointer(vtable + methodIndex*unsafe.Sizeof(uintptr(0))))
	callArgs := make([]uintptr, 1, len(args)+1)
	callArgs[0] = uintptr(unsafe.Pointer(object))
	callArgs = append(callArgs, args...)
	result, _, _ := syscall.SyscallN(method, callArgs...)
	runtime.KeepAlive(object)
	return checkHRESULT(result, "call COM method")
}

func checkHRESULT(result uintptr, operation string) error {
	if int32(result) >= 0 {
		return nil
	}
	return fmt.Errorf("%s failed with HRESULT 0x%08X", operation, uint32(result))
}
