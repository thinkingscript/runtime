package sandbox

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/dop251/goja"
)

// SecretEnv are the variables a program run by a thought never inherits: the
// model credentials and thinkingscript's own settings. The one exception is
// think and thought themselves; see Config.Nested.
func SecretEnv(name string) bool {
	switch name {
	case "OPENAI_API_KEY", "ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "OPENROUTER_API_KEY":
		return true
	}
	return strings.HasPrefix(name, "THINKINGSCRIPT_")
}

func execEnv() []string {
	var env []string
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		if !SecretEnv(name) {
			env = append(env, kv)
		}
	}
	return env
}

// selfDir is the folder this binary lives in, with symlinks resolved.
var selfDir = sync.OnceValue(func() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	if real, err := filepath.EvalSymlinks(exe); err == nil {
		exe = real
	}
	return filepath.Dir(exe)
})

// isRuntime reports whether a program is the think or thought that ships with
// this binary. It goes by the file, not the name, so a different program
// called "think" somewhere on PATH never counts.
func isRuntime(resolved string) bool {
	real, err := filepath.EvalSymlinks(resolved)
	if err != nil || selfDir() == "" {
		return false
	}
	name := strings.TrimSuffix(filepath.Base(real), ".exe")
	return filepath.Dir(real) == selfDir() && (name == "think" || name == "thought")
}

// capped keeps the first max bytes written to it and notes if more arrived.
type capped struct {
	buf       bytes.Buffer
	max       int
	truncated bool
}

func (c *capped) Write(p []byte) (int, error) {
	if room := c.max - c.buf.Len(); room < len(p) {
		c.truncated = true
		if room > 0 {
			c.buf.Write(p[:room])
		}
	} else {
		c.buf.Write(p)
	}
	return len(p), nil
}

// registerExec wires exec.run: run one program with an argument list. There is
// no shell, so nothing in the arguments is interpreted: no pipes, globs,
// redirects or variable expansion. Each program needs the user's approval.
func (s *Sandbox) registerExec(vm *goja.Runtime) {
	obj := vm.NewObject()

	obj.Set("run", func(call goja.FunctionCall) goja.Value {
		command := call.Argument(0).String()
		if command == "" || goja.IsUndefined(call.Argument(0)) {
			throwError(vm, "exec.run: a program name is required")
		}

		var args []string
		if a := call.Argument(1); !goja.IsUndefined(a) && !goja.IsNull(a) {
			list, ok := a.Export().([]any)
			if !ok {
				throwError(vm, "exec.run: arguments must be an array, e.g. exec.run(\"git\", [\"status\"])")
			}
			for _, item := range list {
				args = append(args, fmt.Sprint(item))
			}
		}

		stdin := ""
		cwd := s.cfg.WorkDir
		timeout := DefaultExecTimeout
		if o := call.Argument(2); !goja.IsUndefined(o) && !goja.IsNull(o) {
			opts := o.ToObject(vm)
			if v := opts.Get("stdin"); v != nil && !goja.IsUndefined(v) {
				stdin = v.String()
			}
			if v := opts.Get("cwd"); v != nil && !goja.IsUndefined(v) {
				resolved, err := s.resolvePath("read", v.String())
				if err != nil {
					throwError(vm, "exec.run: cwd: "+err.Error())
				}
				cwd = resolved
			}
			if v := opts.Get("timeout"); v != nil && !goja.IsUndefined(v) {
				if ms := v.ToInteger(); ms > 0 {
					timeout = time.Duration(ms) * time.Millisecond
				}
			}
		}

		// A bare name is looked up on PATH and approved by name. Anything with
		// a path in it must be absolute and is approved as that exact file, so
		// approving "git" never covers some other file that happens to be
		// called git.
		key := command
		var resolved string
		if strings.ContainsRune(command, filepath.Separator) {
			if !filepath.IsAbs(command) {
				throwError(vm, "exec.run: use a program name or an absolute path, not a relative path")
			}
			real, err := filepath.EvalSymlinks(command)
			if err != nil {
				throwError(vm, fmt.Sprintf("exec.run: %s not found", command))
			}
			key, resolved = real, real
		} else {
			found, err := exec.LookPath(command)
			if err != nil {
				throwError(vm, fmt.Sprintf("exec.run: %s is not installed (not found on PATH)", command))
			}
			resolved = found
		}

		if s.cfg.ApproveExec == nil {
			throwError(vm, "exec.run: running programs is not available here")
		}
		allowed, err := s.cfg.ApproveExec(key, resolved)
		if err != nil {
			s.checkInterrupted(err)
			throwError(vm, "exec.run: "+err.Error())
		}
		if !allowed {
			throwError(vm, fmt.Sprintf("exec.run: running %s was denied", command))
		}

		ctx, cancel := context.WithTimeout(s.ctx, timeout)
		defer cancel()
		cmd := exec.CommandContext(ctx, resolved, args...)
		cmd.Dir = cwd
		cmd.Env = execEnv()
		if s.cfg.Nested != nil && isRuntime(resolved) {
			env, done, err := s.cfg.Nested()
			if err != nil {
				throwError(vm, "exec.run: "+err.Error())
			}
			defer done()
			cmd.Env = append(cmd.Env, env...)
		}
		cmd.Stdin = strings.NewReader(stdin)
		stdout := &capped{max: MaxExecOutput}
		stderr := &capped{max: MaxExecOutput}
		cmd.Stdout, cmd.Stderr = stdout, stderr
		// Don't let a program that leaves children holding its pipes hang us.
		cmd.WaitDelay = 2 * time.Second

		runErr := cmd.Run()
		code := 0
		var exitErr *exec.ExitError
		switch {
		case ctx.Err() == context.DeadlineExceeded:
			throwError(vm, fmt.Sprintf("exec.run: %s timed out after %s", command, timeout))
		case s.ctx.Err() != nil:
			throwError(vm, "exec.run: cancelled")
		case errors.As(runErr, &exitErr):
			code = exitErr.ExitCode()
		case runErr != nil:
			throwError(vm, fmt.Sprintf("exec.run: could not run %s: %s", command, runErr.Error()))
		}

		return vm.ToValue(map[string]any{
			"code":      code,
			"stdout":    stdout.buf.String(),
			"stderr":    stderr.buf.String(),
			"truncated": stdout.truncated || stderr.truncated,
		})
	})

	vm.Set("exec", obj)
}
