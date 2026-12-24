package sandbox

import (
	"fmt"
	"time"

	"github.com/dop251/goja"
	"github.com/thinkingscript/cli/internal/trace"
)

// tracedGlobals are the globals whose calls go in the transcript: everything
// that reads from or acts on the world outside the script.
var tracedGlobals = []string{"fs", "net", "env", "exec", "agent", "input", "sys"}

// traceCalls wraps every function of the traced globals so each call is
// recorded with its arguments, its result or error, and how long it took.
func (s *Sandbox) traceCalls(vm *goja.Runtime) {
	rec := s.cfg.Trace
	if rec == nil {
		return
	}
	for _, global := range tracedGlobals {
		v := vm.Get(global)
		if v == nil || goja.IsUndefined(v) {
			continue
		}
		obj := v.ToObject(vm)
		for _, key := range obj.Keys() {
			name := global + "." + key
			if name == "agent.resume" {
				continue // hands over control by panicking; the run records it
			}
			fn, ok := goja.AssertFunction(obj.Get(key))
			if !ok {
				continue
			}
			obj.Set(key, func(call goja.FunctionCall) goja.Value {
				args := make([]any, len(call.Arguments))
				for i, a := range call.Arguments {
					args[i] = summarize(vm, a, 0)
				}
				start := time.Now()
				result, err := fn(call.This, call.Arguments...)
				fields := map[string]any{
					"name": name,
					"args": args,
					"ms":   time.Since(start).Milliseconds(),
				}
				if err != nil {
					fields["error"] = callError(err)
					rec.Event("call", fields)
					if ex, ok := err.(*goja.Exception); ok {
						panic(ex.Value())
					}
					panic(err)
				}
				if name == "env.get" && len(call.Arguments) > 0 {
					rec.Redact(result.String(), "env "+call.Argument(0).String())
				}
				fields["result"] = summarize(vm, result, 0)
				rec.Event("call", fields)
				return result
			})
		}
	}
}

func callError(err error) string {
	if ex, ok := err.(*goja.Exception); ok {
		return ex.Value().String()
	}
	return err.Error()
}

// summarize turns a JavaScript value into something small enough for the
// transcript: long strings are clipped, binary data becomes its size, and big
// objects and arrays keep only their first entries.
func summarize(vm *goja.Runtime, v goja.Value, depth int) any {
	if v == nil || goja.IsUndefined(v) {
		return nil
	}
	if goja.IsNull(v) {
		return nil
	}
	obj, isObject := v.(*goja.Object)
	if !isObject {
		if s, ok := v.Export().(string); ok {
			return trace.Clip(s, trace.MaxDetail)
		}
		return v.Export()
	}

	const maxEntries = 20
	switch obj.ClassName() {
	case "Function":
		return "<function>"
	case "ArrayBuffer":
		return fmt.Sprintf("<%d bytes>", obj.Get("byteLength").ToInteger())
	case "Array":
		n := int(obj.Get("length").ToInteger())
		if depth >= 3 {
			return fmt.Sprintf("<array of %d>", n)
		}
		out := make([]any, 0, min(n, maxEntries)+1)
		for i := 0; i < n && i < maxEntries; i++ {
			out = append(out, summarize(vm, obj.Get(fmt.Sprint(i)), depth+1))
		}
		if n > maxEntries {
			out = append(out, fmt.Sprintf("…[%d more]", n-maxEntries))
		}
		return out
	}
	if bl := obj.Get("byteLength"); bl != nil && !goja.IsUndefined(bl) {
		return fmt.Sprintf("<%d bytes>", bl.ToInteger()) // typed array
	}
	if depth >= 3 {
		return "<object>"
	}
	keys := obj.Keys()
	out := make(map[string]any, min(len(keys), maxEntries)+1)
	for i, k := range keys {
		if i == maxEntries {
			out["…"] = fmt.Sprintf("%d more keys", len(keys)-maxEntries)
			break
		}
		out[k] = summarize(vm, obj.Get(k), depth+1)
	}
	return out
}
