package sandbox

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/dop251/goja"
	"github.com/dop251/goja_nodejs/require"
	"github.com/thinkingscript/cli/internal/approval"
	"github.com/thinkingscript/cli/internal/trace"
)

// Resource limits
const (
	DefaultTimeout     = 30 * time.Second // Max execution time
	MaxWriteSize       = 10 << 20         // 10 MB max write per file
	MaxReadSize        = 50 << 20         // 50 MB max read per file
	MaxCopySize        = 50 << 20         // 50 MB max copy per file
	MaxAppendSize      = 10 << 20         // 10 MB max append per call
	MaxNetRespSize     = 50 << 20         // 50 MB max network response
	MaxExecOutput      = 10 << 20         // 10 MB max captured per output stream of a program
	MaxAskFileSize     = 20 << 20         // 20 MB max per file shown to the model
	DefaultExecTimeout = 60 * time.Second
)

// Config holds everything needed to create a sandbox.
type Config struct {
	AllowedPaths  []string                                            // Resolved absolute paths the sandbox may read freely (CWD, workspace)
	WritablePaths []string                                            // Resolved absolute paths the sandbox may write freely (workspace, memories)
	WorkDir       string                                              // CWD for relative path resolution
	Stderr        io.Writer                                           // Where console.log goes
	Args          []string                                            // Script arguments
	Stdin         string                                              // What was piped into the run; "" if nothing
	Timeout       time.Duration                                       // Max execution time (default 30s)
	ApprovePath   func(op, path string) (bool, error)                 // Called for paths outside AllowedPaths/WritablePaths; nil = deny all
	ApproveEnv    func(name string) (bool, error)                     // Called before reading env vars; nil = allow all
	ApproveNet    func(host string) (bool, error)                     // Called before network access; nil = deny all
	PromptInput   func(question, defaultValue string) (string, error) // Called by input.prompt; nil = no input available
	OnWrite       func(path, content string)                          // Called after successful file writes; nil = no-op
	// ApproveExec is called before running a program. command is the policy
	// key (bare name or absolute path), resolved is where it lives. nil = deny all.
	ApproveExec func(command, resolved string) (bool, error)
	// Ask sends a one-off question to the model, with optional files to look
	// at, and returns its answer. nil = agent.ask is unavailable.
	Ask func(ctx context.Context, prompt string, files []File) (string, error)
	// Nested is called when the script runs think or thought themselves. It
	// returns the settings that run inherits (the rest of the environment is
	// scrubbed as for any program) and a function to call once it has exited.
	// nil = they are run like any other program.
	Nested func() (env []string, done func(), err error)
	// Trace, when set, receives every call the script makes to the outside
	// world and everything it logs.
	Trace *trace.Recorder
}

// File is a file handed to the model with agent.ask.
type File struct {
	Name      string
	MediaType string
	Data      []byte
}

// Sandbox executes JavaScript code with restricted filesystem access.
type Sandbox struct {
	cfg           Config
	allowedPaths  []string // resolved + cleaned allowed paths (reads)
	writablePaths []string // resolved + cleaned writable paths (writes/deletes)
	ctx           context.Context
	interrupted   bool // set when a user prompt is interrupted (Ctrl+C)
}

// New creates a Sandbox. AllowedPaths are resolved via EvalSymlinks at
// creation time so that runtime path checks can't be tricked by symlinks.
func New(cfg Config) (*Sandbox, error) {
	resolved := make([]string, 0, len(cfg.AllowedPaths))
	for _, p := range cfg.AllowedPaths {
		abs, err := filepath.Abs(p)
		if err != nil {
			return nil, fmt.Errorf("resolving allowed path %q: %w", p, err)
		}
		// Try to resolve symlinks; if the path doesn't exist yet that's OK —
		// use the absolute path as-is (e.g., workspace dir created on first use).
		real, err := filepath.EvalSymlinks(abs)
		if err != nil {
			real = abs
		}
		resolved = append(resolved, real)
	}

	writable := make([]string, 0, len(cfg.WritablePaths))
	for _, p := range cfg.WritablePaths {
		abs, err := filepath.Abs(p)
		if err != nil {
			return nil, fmt.Errorf("resolving writable path %q: %w", p, err)
		}
		real, err := filepath.EvalSymlinks(abs)
		if err != nil {
			real = abs
		}
		writable = append(writable, real)
	}

	if cfg.Stderr == nil {
		cfg.Stderr = os.Stderr
	}

	// Resolve WorkDir symlinks so it matches the resolved AllowedPaths.
	if cfg.WorkDir != "" {
		if real, err := filepath.EvalSymlinks(cfg.WorkDir); err == nil {
			cfg.WorkDir = real
		}
	}

	// Apply default timeout if not set (negative = no timeout)
	if cfg.Timeout == 0 {
		cfg.Timeout = DefaultTimeout
	} else if cfg.Timeout < 0 {
		cfg.Timeout = 0 // Disable timeout
	}

	return &Sandbox{cfg: cfg, allowedPaths: resolved, writablePaths: writable}, nil
}

// Run executes JavaScript code and returns the last expression value as a string.
func (s *Sandbox) Run(ctx context.Context, code string) (result string, err error) {
	s.ctx = ctx
	vm := goja.New()

	// Wire bridges
	s.registerConsole(vm)
	s.registerFS(vm)
	s.registerNet(vm)
	s.registerEnv(vm)
	s.registerProcess(vm)
	s.registerSys(vm)
	s.registerAgent(vm)
	s.registerInput(vm)
	s.registerExec(vm)
	s.traceCalls(vm)

	// Enable require() with sandbox-aware source loading
	registry := require.NewRegistry(
		require.WithLoader(func(path string) ([]byte, error) {
			resolved, err := s.resolvePath("read", path)
			if err != nil {
				return nil, require.ModuleFileDoesNotExistError
			}
			return os.ReadFile(resolved)
		}),
	)
	registry.Enable(vm)

	// Context cancellation via interrupt
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			vm.Interrupt("execution cancelled")
		case <-done:
		}
	}()

	// Timeout (only if configured)
	if s.cfg.Timeout > 0 {
		timer := time.AfterFunc(s.cfg.Timeout, func() {
			vm.Interrupt("execution timed out")
		})
		defer timer.Stop()
	}

	// Catch panics from goja (e.g., process.exit, agent.resume)
	defer func() {
		if r := recover(); r != nil {
			if resumeErr, ok := r.(*ResumeError); ok {
				// agent.resume() was called - pass the error up
				err = resumeErr
			} else if exitErr, ok := r.(*exitError); ok {
				if exitErr.code == 0 {
					err = nil
				} else {
					err = fmt.Errorf("script exited with code %d", exitErr.code)
				}
			} else {
				err = fmt.Errorf("script panic: %v", r)
			}
		}
	}()

	v, runErr := vm.RunString(code)
	if s.interrupted {
		return "", approval.ErrInterrupted
	}
	if runErr != nil {
		// Extract just the error message, not Go internals
		if ex, ok := runErr.(*goja.Exception); ok {
			return "", fmt.Errorf("%s", ex.Value().String())
		}
		return "", fmt.Errorf("%s", runErr.Error())
	}

	if v == nil || goja.IsUndefined(v) || goja.IsNull(v) {
		return "", nil
	}
	return stringify(vm, v), nil
}

// resolvePath takes a user-supplied path (possibly relative), resolves it
// against WorkDir, evaluates symlinks, and checks that the result falls
// within one of the allowed paths. The op parameter describes the operation
// (e.g. "read", "write", "delete") and is shown in approval prompts.
func (s *Sandbox) resolvePath(op, userPath string) (string, error) {
	var abs string
	if filepath.IsAbs(userPath) {
		abs = filepath.Clean(userPath)
	} else {
		abs = filepath.Join(s.cfg.WorkDir, userPath)
	}

	// For files that don't exist yet (write), resolve the parent and append the base.
	real, err := filepath.EvalSymlinks(abs)
	if err != nil {
		// Path doesn't exist — resolve parent instead
		parent := filepath.Dir(abs)
		realParent, err2 := filepath.EvalSymlinks(parent)
		if err2 != nil {
			return "", fmt.Errorf("path not accessible: %s", userPath)
		}
		real = filepath.Join(realParent, filepath.Base(abs))
	}

	// For write/delete ops, check writable paths; for read/list, check allowed paths.
	checkPaths := s.allowedPaths
	if op == "write" || op == "delete" {
		checkPaths = s.writablePaths
	}
	for _, allowed := range checkPaths {
		if real == allowed || strings.HasPrefix(real, allowed+string(filepath.Separator)) {
			return real, nil
		}
	}

	// Path is outside the sandbox — ask for approval if a callback is set.
	if s.cfg.ApprovePath != nil {
		approved, err := s.cfg.ApprovePath(op, real)
		if err != nil {
			if errors.Is(err, approval.ErrInterrupted) {
				s.interrupted = true
			}
			return "", err
		}
		if approved {
			return real, nil
		}
	}

	return "", fmt.Errorf("access denied: path %q is outside the sandbox", userPath)
}

// checkInterrupted sets the interrupted flag if err is ErrInterrupted.
func (s *Sandbox) checkInterrupted(err error) {
	if errors.Is(err, approval.ErrInterrupted) {
		s.interrupted = true
	}
}

// throwError panics with a clean JS Error (no Go stack traces).
func throwError(vm *goja.Runtime, msg string) {
	panic(vm.ToValue(msg))
}

// exitError is used with panic to implement process.exit().
type exitError struct {
	code int
}
