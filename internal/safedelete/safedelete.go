package safedelete

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/emersonbusson/civm/internal/civm"
)

var ErrUnsafePath = errors.New("safedelete: unsafe path")

const rootUID = 0

type Options struct {
	WrapperPath string

	GuardFn func(path string) error

	RunFn func(ctx context.Context, name string, args ...string) ([]byte, error)

	RemoveAllFn func(path string) error

	EvalSymlinksFn func(path string) (string, error)

	LstatFn func(path string) (fs.FileInfo, error)

	OwnerUIDFn func() int

	FileOwnerUIDFn func(fs.FileInfo) (int, bool)
}

type Result struct {
	Escalated bool

	Err error
}

func Remove(ctx context.Context, opts Options, path string) Result {
	applyDefaults(&opts)

	target, err := opts.resolveSafeTarget(path)
	if err != nil {
		return Result{Err: err}
	}

	if err := opts.RemoveAllFn(target); err == nil {
		return Result{}
	} else if !errors.Is(err, fs.ErrPermission) {

		return Result{Err: err}
	}

	return opts.escalate(ctx, target)
}

func Chown(ctx context.Context, opts Options, path string) Result {
	applyDefaults(&opts)

	target, err := opts.resolveSafeTarget(path)
	if err != nil {
		return Result{Err: err}
	}
	uidgid := fmt.Sprintf("%d:%d", opts.OwnerUIDFn(), opts.OwnerUIDFn())
	if err := opts.runWrapper(ctx, "chown", uidgid, target); err != nil {
		return Result{Escalated: true, Err: fmt.Errorf("wrapper chown failed: %w", err)}
	}
	return Result{Escalated: true}
}

func (opts Options) resolveSafeTarget(path string) (string, error) {

	clean, err := validateFixed(path)
	if err != nil {
		return "", err
	}

	if opts.GuardFn == nil {
		return "", fmt.Errorf("%w: nil GuardFn (escalation must be scoped)", ErrUnsafePath)
	}
	if err := opts.GuardFn(clean); err != nil {
		return "", fmt.Errorf("%w: guard rejected %q: %s", ErrUnsafePath, clean, err.Error())
	}

	real, err := opts.resolveAndAffirmOwner(clean)
	if err != nil {
		return "", err
	}
	return real, nil
}

func validateFixed(path string) (string, error) {
	if strings.TrimSpace(path) == "" {
		return "", fmt.Errorf("%w: empty path", ErrUnsafePath)
	}
	if strings.ContainsRune(path, 0) {
		return "", fmt.Errorf("%w: path contains NUL", ErrUnsafePath)
	}
	clean := filepath.Clean(path)
	if !filepath.IsAbs(clean) {
		return "", fmt.Errorf("%w: path not absolute: %q", ErrUnsafePath, clean)
	}
	if clean == "/" {
		return "", fmt.Errorf("%w: refusing to delete root", ErrUnsafePath)
	}
	if home := os.Getenv("HOME"); home != "" && clean == filepath.Clean(home) {
		return "", fmt.Errorf("%w: refusing to delete $HOME: %q", ErrUnsafePath, clean)
	}
	if isBareHome(clean) {
		return "", fmt.Errorf("%w: refusing to delete a bare home dir: %q", ErrUnsafePath, clean)
	}
	return clean, nil
}

func isBareHome(clean string) bool {
	if !strings.HasPrefix(clean, "/home/") {
		return false
	}
	return strings.Count(strings.Trim(clean, "/"), "/") == 1
}

func (opts Options) resolveAndAffirmOwner(clean string) (string, error) {
	real, err := opts.EvalSymlinksFn(clean)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return clean, nil
		}
		return "", fmt.Errorf("%w: cannot resolve %q: %s", ErrUnsafePath, clean, err.Error())
	}

	if real != clean {
		if _, err := validateFixed(real); err != nil {
			return "", err
		}
		if err := opts.GuardFn(real); err != nil {
			return "", fmt.Errorf("%w: resolved target %q escapes the validated tree: %s", ErrUnsafePath, real, err.Error())
		}
	}
	info, err := opts.LstatFn(real)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return real, nil
		}
		return "", fmt.Errorf("%w: cannot lstat %q: %s", ErrUnsafePath, real, err.Error())
	}
	uid, ok := opts.FileOwnerUIDFn(info)
	if !ok {

		return "", fmt.Errorf("%w: cannot determine owner of %q", ErrUnsafePath, real)
	}

	if want := opts.OwnerUIDFn(); uid != want && uid != rootUID {
		return "", fmt.Errorf("%w: %q owned by uid %d, runner is uid %d", ErrUnsafePath, real, uid, want)
	}
	return real, nil
}

func (opts Options) escalate(ctx context.Context, target string) Result {
	uidgid := fmt.Sprintf("%d:%d", opts.OwnerUIDFn(), opts.OwnerUIDFn())

	chownErr := opts.runWrapper(ctx, "chown", uidgid, target)
	if chownErr == nil {
		if err := opts.RemoveAllFn(target); err == nil {
			return Result{Escalated: true}
		}
	}

	if rmErr := opts.runWrapper(ctx, "rm", target); rmErr != nil {

		if chownErr != nil {
			return Result{Escalated: true, Err: fmt.Errorf("chown failed (%s) and rm failed: %w", chownErr.Error(), rmErr)}
		}
		return Result{Escalated: true, Err: fmt.Errorf("wrapper rm failed: %w", rmErr)}
	}
	return Result{Escalated: true}
}

func (opts Options) runWrapper(ctx context.Context, op string, args ...string) error {
	cmd := append([]string{"-n", opts.WrapperPath, op}, args...)
	if _, err := opts.RunFn(ctx, "sudo", cmd...); err != nil {
		return err
	}
	return nil
}

func applyDefaults(opts *Options) {
	if opts.WrapperPath == "" {
		opts.WrapperPath = civm.DefaultSafeDeleteWrapperPath
	}
	if opts.RunFn == nil {
		opts.RunFn = defaultRun
	}
	if opts.RemoveAllFn == nil {
		opts.RemoveAllFn = os.RemoveAll
	}
	if opts.EvalSymlinksFn == nil {
		opts.EvalSymlinksFn = filepath.EvalSymlinks
	}
	if opts.LstatFn == nil {
		opts.LstatFn = os.Lstat
	}
	if opts.OwnerUIDFn == nil {
		opts.OwnerUIDFn = os.Getuid
	}
	if opts.FileOwnerUIDFn == nil {
		opts.FileOwnerUIDFn = defaultFileOwnerUID
	}
}
