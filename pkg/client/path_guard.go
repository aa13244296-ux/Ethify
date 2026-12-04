package client

var filesystemPathGuard func(string)

func guardFilesystemPath(path string) {
	if filesystemPathGuard != nil {
		filesystemPathGuard(path)
	}
}
