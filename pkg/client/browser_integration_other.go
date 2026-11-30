//go:build !windows

package client

func browserNativeMessagingSupported() bool {
	return false
}

func registerBrowserNativeHost(string) error {
	return nil
}

func readBrowserNativeHostRegistration() (string, bool) {
	return "", false
}

func readBrowserNativeHostExtensionIDs() ([]string, bool) {
	return nil, false
}
