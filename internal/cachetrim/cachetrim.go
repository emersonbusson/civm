package cachetrim

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/emersonbusson/civm/internal/civm"
)

type Cap struct {
	Path         string
	MaxBytes     int64
	MinProtect   time.Duration
	PackageDepth int
	WipeWhole    bool
}

type Deps struct {
	GlobFn func(pattern string) ([]string, error)
	StatFn func(path string) (os.FileInfo, error)
}

func (d Deps) withDefaults() Deps {
	if d.GlobFn == nil {
		d.GlobFn = filepath.Glob
	}
	if d.StatFn == nil {
		d.StatFn = os.Stat
	}
	return d
}

func (d Deps) glob(pattern string) []string {
	m, _ := d.GlobFn(pattern)
	return m
}

func (d Deps) existingDirs(paths []string) []string {
	seen := make(map[string]struct{}, len(paths))
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		clean := filepath.Clean(p)
		if _, ok := seen[clean]; ok {
			continue
		}
		fi, err := d.StatFn(clean)
		if err != nil || !fi.IsDir() {
			continue
		}
		seen[clean] = struct{}{}
		out = append(out, clean)
	}
	return out
}

func Caps(homes []string, deps Deps) []Cap {
	deps = deps.withDefaults()
	const giB = int64(1) << 30
	protect := time.Duration(civm.DefaultCacheTrimMinProtectHours) * time.Hour
	var caps []Cap

	family := func(familyMaxGB, pkgDepth int, wipeWhole bool, glob string, extraSubs ...string) {
		var dirs []string
		for _, home := range homes {
			if home == "" {
				continue
			}
			dirs = append(dirs, deps.glob(filepath.Join(home, glob))...)
			for _, sub := range extraSubs {
				p := filepath.Join(home, sub)
				if strings.ContainsAny(sub, "*?[") {
					dirs = append(dirs, deps.glob(p)...)
					continue
				}
				dirs = append(dirs, p)
			}
		}
		dirs = deps.existingDirs(dirs)
		if len(dirs) == 0 {
			return
		}
		per := int64(familyMaxGB) * giB / int64(len(dirs))
		if per < 1 {
			per = 1
		}
		for _, d := range dirs {
			caps = append(caps, Cap{Path: d, MaxBytes: per, MinProtect: protect, PackageDepth: pkgDepth, WipeWhole: wipeWhole})
		}
	}

	family(civm.DefaultCacheGoBuildMaxGB, 0, true, ".cache/go-build*")
	family(civm.DefaultCacheYarnMaxGB, 2, false, ".cache/yarn*", ".yarn-berry-*", ".yarn/cache")
	family(civm.DefaultCacheGolangciLintMaxGB, 0, true, ".cache/golangci-lint*")
	family(civm.DefaultCachePlaywrightMaxGB, 0, true, ".cache/ms-playwright")

	for _, home := range homes {
		if home == "" {
			continue
		}
		caps = append(caps,
			Cap{Path: filepath.Join(home, ".npm", "_cacache"), MaxBytes: int64(civm.DefaultCacheNPMMaxGB) * giB, MinProtect: protect},
			Cap{Path: filepath.Join(home, ".pnpm-store"), MaxBytes: int64(civm.DefaultCachePNPMMaxGB) * giB, MinProtect: protect},
		)
	}
	return caps
}

func Paths(caps []Cap) []string {
	if len(caps) == 0 {
		return nil
	}
	paths := make([]string, len(caps))
	for i, c := range caps {
		paths[i] = c.Path
	}
	return paths
}

type Options struct {
	Execute     bool
	Now         time.Time
	WalkDirFn   func(root string, fn fs.WalkDirFunc) error
	RemoveAllFn func(path string) error

	InFlightFloor time.Duration
}

func (o Options) withDefaults() Options {
	if o.WalkDirFn == nil {
		o.WalkDirFn = filepath.WalkDir
	}
	if o.RemoveAllFn == nil {
		o.RemoveAllFn = os.RemoveAll
	}
	if o.Now.IsZero() {
		o.Now = time.Now()
	}
	return o
}

type Result struct {
	Path       string
	BytesFound int64
	BytesFreed int64
	Executed   bool
	Err        error

	SkippedInFlight bool
}

type cacheEntry struct {
	path  string
	size  int64
	mtime time.Time
}

func collectUnits(c Cap, walkDir func(string, fs.WalkDirFunc) error) ([]cacheEntry, int64, error) {
	type agg struct {
		size  int64
		mtime time.Time
	}
	pkgs := make(map[string]*agg)
	var files []cacheEntry
	var total int64
	err := walkDir(c.Path, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		total += info.Size()
		if root := packageRoot(c, p); root != "" {
			a := pkgs[root]
			if a == nil {
				a = &agg{}
				pkgs[root] = a
			}
			a.size += info.Size()
			if info.ModTime().After(a.mtime) {
				a.mtime = info.ModTime()
			}
			return nil
		}
		files = append(files, cacheEntry{path: p, size: info.Size(), mtime: info.ModTime()})
		return nil
	})
	if err != nil {
		return nil, total, err
	}
	units := files
	for root, a := range pkgs {
		units = append(units, cacheEntry{path: root, size: a.size, mtime: a.mtime})
	}
	return units, total, nil
}

func packageRoot(c Cap, p string) string {
	if c.PackageDepth <= 0 {
		return ""
	}
	rel, err := filepath.Rel(c.Path, p)
	if err != nil {
		return ""
	}
	parts := strings.Split(rel, string(filepath.Separator))
	if len(parts) <= c.PackageDepth {
		return ""
	}
	return filepath.Join(append([]string{c.Path}, parts[:c.PackageDepth]...)...)
}

func TrimByAge(opts Options, c Cap) Result {
	opts = opts.withDefaults()
	r := Result{Path: c.Path, Executed: opts.Execute}

	entries, total, done := trimGuards(opts, c, &r)
	if done {
		return r
	}

	sort.Slice(entries, func(i, j int) bool { return entries[i].mtime.Before(entries[j].mtime) })
	target := total - c.MaxBytes
	removed := make([]bool, len(entries))

	freed, err := trimEntries(entries, removed, target, 0, false, opts, c)
	if err != nil {
		r.Err = err
		r.BytesFreed = freed
		return r
	}
	if freed < target {
		freed, err = trimEntries(entries, removed, target, freed, true, opts, c)
		if err != nil {
			r.Err = err
		}
	}
	r.BytesFreed = freed
	return r
}

func trimGuards(opts Options, c Cap, r *Result) (entries []cacheEntry, total int64, done bool) {
	if strings.TrimSpace(c.Path) == "" || c.Path == "/" || c.Path == os.Getenv("HOME") {
		r.Err = errors.New("unsafe cache path")
		return nil, 0, true
	}
	entries, total, walkErr := collectUnits(c, opts.WalkDirFn)
	if walkErr != nil {
		if errors.Is(walkErr, fs.ErrNotExist) {
			return nil, 0, true
		}
		r.Err = walkErr
		return nil, 0, true
	}
	r.BytesFound = total
	if total <= c.MaxBytes {
		return nil, total, true
	}

	if opts.InFlightFloor > 0 {
		floor := opts.Now.Add(-opts.InFlightFloor)
		for i := range entries {
			if entries[i].mtime.After(floor) {
				r.SkippedInFlight = true
				return nil, total, true
			}
		}
	}
	if c.WipeWhole {

		if opts.Execute {
			if err := opts.RemoveAllFn(c.Path); err != nil && !errors.Is(err, fs.ErrNotExist) {
				r.Err = err
				return nil, total, true
			}
		}
		r.BytesFreed = total
		return nil, total, true
	}
	return entries, total, false
}

func trimEntries(entries []cacheEntry, removed []bool, target, freed int64, allowProtected bool, opts Options, c Cap) (int64, error) {

	protectCutoff := opts.Now.Add(-c.MinProtect)
	for i := range entries {
		if freed >= target {
			return freed, nil
		}
		if removed[i] {
			continue
		}
		if !allowProtected && c.MinProtect > 0 && entries[i].mtime.After(protectCutoff) {
			continue
		}
		if opts.Execute {
			if err := opts.RemoveAllFn(entries[i].path); err != nil {
				if errors.Is(err, fs.ErrNotExist) {
					removed[i] = true
					continue
				}
				return freed, err
			}
		}
		removed[i] = true
		freed += entries[i].size
	}
	return freed, nil
}
