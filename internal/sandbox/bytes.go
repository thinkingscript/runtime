package sandbox

import (
	"mime"
	"net/http"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/dop251/goja"
)

// toBytes hands binary data to JavaScript as a Uint8Array.
func (s *Sandbox) toBytes(vm *goja.Runtime, data []byte) goja.Value {
	arr, err := vm.New(vm.Get("Uint8Array"), vm.ToValue(vm.NewArrayBuffer(data)))
	if err != nil {
		throwError(vm, "could not allocate a byte array")
	}
	return arr
}

// bytesFrom reads binary data out of a JavaScript value: a typed array, an
// ArrayBuffer, or a plain array of byte values. Strings are not bytes.
func bytesFrom(v goja.Value) ([]byte, bool) {
	if v == nil || goja.IsUndefined(v) || goja.IsNull(v) {
		return nil, false
	}
	switch data := v.Export().(type) {
	case []byte:
		return data, true
	case goja.ArrayBuffer:
		return data.Bytes(), true
	case []any:
		out := make([]byte, len(data))
		for i, item := range data {
			switch n := item.(type) {
			case int64:
				if n < 0 || n > 255 {
					return nil, false
				}
				out[i] = byte(n)
			case float64:
				if n < 0 || n > 255 || n != float64(int(n)) {
					return nil, false
				}
				out[i] = byte(n)
			default:
				return nil, false
			}
		}
		return out, true
	}
	return nil, false
}

// mediaType works out what a file is, from its name first and its content
// second. Anything that is valid UTF-8 and not otherwise recognised is text.
func mediaType(name string, data []byte) string {
	if byExt := mime.TypeByExtension(strings.ToLower(filepath.Ext(name))); byExt != "" {
		t, _, _ := mime.ParseMediaType(byExt)
		if strings.HasPrefix(t, "image/") || t == "application/pdf" {
			return t
		}
	}
	sniffed, _, _ := mime.ParseMediaType(http.DetectContentType(data))
	if strings.HasPrefix(sniffed, "image/") || sniffed == "application/pdf" {
		return sniffed
	}
	if utf8.Valid(data) {
		return "text/plain"
	}
	return sniffed
}
