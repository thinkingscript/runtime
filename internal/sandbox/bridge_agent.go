package sandbox

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/dop251/goja"
	"github.com/thinkingscript/cli/internal/provider"
)

// ResumeError signals that the agent should take over execution.
// It's used when memory.js needs help or can't complete the task.
type ResumeError struct {
	Context string
}

func (e *ResumeError) Error() string {
	if e.Context == "" {
		return "agent.resume"
	}
	return "agent.resume: " + e.Context
}

func (s *Sandbox) registerAgent(vm *goja.Runtime) {
	agent := vm.NewObject()

	agent.Set("resume", func(call goja.FunctionCall) goja.Value {
		ctx := ""
		if len(call.Arguments) > 0 {
			ctx = call.Argument(0).String()
		}
		panic(&ResumeError{Context: ctx})
	})

	// agent.ask(prompt, {files}) asks the model one question and returns the
	// answer as a string. Unlike agent.resume it doesn't hand over control: the
	// script keeps running. Files (images, PDFs, text) are shown to the model.
	agent.Set("ask", func(call goja.FunctionCall) goja.Value {
		if s.cfg.Ask == nil {
			throwError(vm, "agent.ask: no model is available here")
		}
		prompt := call.Argument(0).String()
		if goja.IsUndefined(call.Argument(0)) || strings.TrimSpace(prompt) == "" {
			throwError(vm, "agent.ask: a prompt is required")
		}

		var files []File
		if o := call.Argument(1); !goja.IsUndefined(o) && !goja.IsNull(o) {
			if list := o.ToObject(vm).Get("files"); list != nil && !goja.IsUndefined(list) && !goja.IsNull(list) {
				paths, ok := list.Export().([]any)
				if !ok {
					throwError(vm, "agent.ask: files must be an array of paths")
				}
				for _, item := range paths {
					path := fmt.Sprint(item)
					resolved, err := s.resolvePath("read", path)
					if err != nil {
						throwError(vm, "agent.ask: "+err.Error())
					}
					info, err := os.Stat(resolved)
					if err != nil || info.IsDir() {
						throwError(vm, fmt.Sprintf("agent.ask: %s is not a readable file", path))
					}
					if info.Size() > MaxAskFileSize {
						throwError(vm, fmt.Sprintf("agent.ask: %s is larger than %d MB", path, MaxAskFileSize>>20))
					}
					data, err := os.ReadFile(resolved)
					if err != nil {
						throwError(vm, fmt.Sprintf("agent.ask: cannot read %s", path))
					}
					kind := mediaType(resolved, data)
					if provider.FileKind(kind) == "" {
						throwError(vm, fmt.Sprintf("agent.ask: the model can't read %s (%s). It takes images, PDFs and text; use fs.readBytes to work with other files yourself.", path, kind))
					}
					files = append(files, File{Name: filepath.Base(resolved), MediaType: kind, Data: data})
				}
			}
		}

		answer, err := s.cfg.Ask(s.ctx, prompt, files)
		if err != nil {
			throwError(vm, "agent.ask: "+err.Error())
		}
		return vm.ToValue(answer)
	})

	vm.Set("agent", agent)
}
