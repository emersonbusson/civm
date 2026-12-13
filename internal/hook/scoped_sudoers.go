package hook

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/emersonbusson/civm/internal/civm"
)

const (
	safeDeleteWrapperPerm = os.FileMode(0o755)
	scopedSudoersPerm     = os.FileMode(0o440)

	sudoersTempSuffix = ".tmp"
)

func installScopedSudoers(ctx context.Context, opts InstallOptions) error {
	if err := installSafeDeleteWrapper(opts); err != nil {
		return err
	}
	if err := installGenerationBoundaryWrapper(opts); err != nil {
		return err
	}
	return installSudoersDropIn(ctx, opts)
}

func installSafeDeleteWrapper(opts InstallOptions) error {
	return installPrivilegedWrapper(
		opts,
		civm.DefaultSafeDeleteWrapperSource,
		civm.DefaultSafeDeleteWrapperPath,
		"safedelete",
	)
}

func installGenerationBoundaryWrapper(opts InstallOptions) error {
	return installPrivilegedWrapper(
		opts,
		civm.DefaultGenerationBoundaryWrapperSource,
		civm.DefaultGenerationBoundaryWrapperPath,
		"generation-boundary",
	)
}

func installPrivilegedWrapper(opts InstallOptions, source, destination, name string) error {
	src := filepath.Join(opts.DeploySourceDir, source)
	content, err := opts.ReadFileFn(src)
	if err != nil {
		return fmt.Errorf("read %s wrapper source %s: %w", name, src, err)
	}
	if len(content) == 0 {
		return fmt.Errorf("%s wrapper source %s is empty", name, src)
	}
	if err := opts.MkdirAllFn(filepath.Dir(destination), 0o755); err != nil {
		return fmt.Errorf("mkdir for %s wrapper %s: %w", name, destination, err)
	}
	if err := opts.WriteFileFn(destination, content, safeDeleteWrapperPerm); err != nil {
		return fmt.Errorf("write %s wrapper %s: %w", name, destination, err)
	}
	return nil
}

func installSudoersDropIn(ctx context.Context, opts InstallOptions) error {
	src := filepath.Join(opts.DeploySourceDir, civm.DefaultScopedSudoersSource)
	content, err := opts.ReadFileFn(src)
	if err != nil {
		return fmt.Errorf("read scoped sudoers source %s: %w", src, err)
	}
	if len(content) == 0 {
		return fmt.Errorf("scoped sudoers source %s is empty", src)
	}
	final := civm.DefaultScopedSudoersDropIn
	tmp := final + sudoersTempSuffix
	if err := opts.MkdirAllFn(filepath.Dir(final), 0o755); err != nil {
		return fmt.Errorf("mkdir for sudoers drop-in %s: %w", final, err)
	}

	if err := opts.WriteFileFn(tmp, content, scopedSudoersPerm); err != nil {
		return fmt.Errorf("write sudoers temp %s: %w", tmp, err)
	}

	if out, err := opts.RunFn(ctx, "visudo", "-c", "-f", tmp); err != nil {
		_ = opts.RemoveFn(tmp)
		return fmt.Errorf("visudo rejected scoped sudoers (%s): %w", trimVisudoOutput(out), err)
	}
	if err := opts.RenameFn(tmp, final); err != nil {
		_ = opts.RemoveFn(tmp)
		return fmt.Errorf("activate sudoers drop-in %s: %w", final, err)
	}
	return nil
}

func trimVisudoOutput(out []byte) string {
	const max = 200
	s := string(out)
	if len(s) > max {
		s = s[:max]
	}
	return s
}
