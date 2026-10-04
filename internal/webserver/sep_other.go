//go:build !windows

package webserver

// pathSeparators are the characters os.path.basename splits on (posixpath).
const pathSeparators = `/`

const isWindows = false
