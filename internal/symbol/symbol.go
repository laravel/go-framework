// Package symbol reads the function names the Go runtime reports.
package symbol

import "strings"

// Unescape returns a function name, as runtime.FuncForPC and stack traces
// report it, with its import path as the code imports it. The linker
// escapes the dots in an import path's last element, so the framework's
// own package, go.laravel.com, names its functions go%2elaravel%2ecom.Run,
// and Unescape returns go.laravel.com.Run. Dots are the only characters a
// module path can hold that the linker escapes.
//
// Find where the package ends before unescaping a name: in the unescaped
// name, the package's own dots and the dot before the function look alike.
func Unescape(name string) string {
	return strings.ReplaceAll(name, "%2e", ".")
}
