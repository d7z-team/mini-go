package exechost

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

// initPolicy snapshots caller-owned inputs before any binding can use them.
func (p *provider) initPolicy() error {
	options := &p.options
	dir, err := filepath.Abs(options.Directory)
	if err != nil {
		return err
	}
	options.Directory, err = filepath.EvalSymlinks(dir)
	if err != nil {
		return err
	}
	info, err := os.Stat(options.Directory)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return errors.New("exec directory must be a directory")
	}

	if options.Programs != nil {
		options.Programs = slices.Clone(options.Programs)
		p.programs = make(map[string]os.FileInfo, len(options.Programs))
	}
	for i, path := range options.Programs {
		if !filepath.IsAbs(path) {
			return fmt.Errorf("exec requires an absolute program path: %q", path)
		}
		path = filepath.Clean(path)
		info, err := os.Stat(path)
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
			return fmt.Errorf("program is not executable: %q", path)
		}
		options.Programs[i] = path
		p.programs[path] = info
	}

	// Cmd.Environ copies and deduplicates entries with Go's last-key-wins
	// semantics. A nil Cmd.Env would import the provider's own environment.
	if options.Environ == nil {
		options.Environ = []string{}
		return nil
	}
	for _, entry := range options.Environ {
		if strings.IndexByte(entry, 0) >= 0 {
			return errors.New("invalid process environment")
		}
		if path, ok := strings.CutPrefix(entry, "PATH="); ok {
			p.searchPath = filepath.SplitList(path)
		}
	}
	options.Environ = (&exec.Cmd{Env: options.Environ}).Environ()
	return nil
}

// Preserve each component for the OS. Cleaning a/../b could skip a missing
// directory or change the target when a is a symlink.
func absolutePath(base, path string) string {
	if filepath.IsAbs(path) {
		return path
	}
	return base + string(filepath.Separator) + path
}

func (p *provider) directory(dir string) (string, error) {
	root := p.options.Directory
	if dir == "" {
		return root, nil
	}
	dir = absolutePath(root, dir)
	if p.programs == nil {
		return dir, nil
	}
	rel, err := filepath.Rel(root, dir)
	if err != nil || !filepath.IsLocal(rel) {
		return "", os.ErrPermission
	}
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", err
	}
	rel, err = filepath.Rel(root, resolved)
	if err != nil || !filepath.IsLocal(rel) {
		return "", os.ErrPermission
	}
	return resolved, nil
}

func (p *provider) executable(dir, path string) (string, error) {
	path = absolutePath(dir, path)
	if p.programs == nil {
		// An absolute path keeps LookPath independent of the host process PATH.
		return exec.LookPath(path)
	}
	trusted := p.programs[filepath.Clean(path)]
	if trusted == nil {
		return "", os.ErrPermission
	}
	current, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if !os.SameFile(trusted, current) || current.Mode().Perm()&0o111 == 0 ||
		current.Size() != trusted.Size() || !current.ModTime().Equal(trusted.ModTime()) {
		return "", os.ErrPermission
	}
	return path, nil
}

func (p *provider) LookPath(_ context.Context, name string) (string, Fault, error) {
	if strings.ContainsRune(name, 0) {
		return "", failure(os.ErrInvalid), nil
	}
	if strings.Contains(name, "/") {
		if _, err := p.executable(p.options.Directory, name); err != nil {
			return "", failure(err), nil
		}
		return name, Fault{}, nil
	}
	if p.searchPath == nil {
		for _, path := range p.options.Programs {
			if filepath.Base(path) != name {
				continue
			}
			if _, err := p.executable(p.options.Directory, path); err == nil {
				return path, Fault{}, nil
			}
		}
	}
	for _, dir := range p.searchPath {
		candidate := filepath.Join(dir, name)
		if _, err := p.executable(p.options.Directory, candidate); err == nil {
			if !filepath.IsAbs(candidate) {
				return candidate, Fault{Code: "dot"}, nil
			}
			return candidate, Fault{}, nil
		}
	}
	return "", Fault{Code: "not_found"}, nil
}

func (p *provider) Environ(_ context.Context, dir string) ([]string, Fault, error) {
	if strings.IndexByte(dir, 0) >= 0 {
		return nil, failure(os.ErrInvalid), nil
	}
	return p.defaultEnv(dir), Fault{}, nil
}

func (p *provider) defaultEnv(dir string) []string {
	env := p.options.Environ
	if dir == "" {
		return slices.Clone(env)
	}
	out := make([]string, 0, len(env)+1)
	for _, entry := range env {
		if !strings.HasPrefix(entry, "PWD=") {
			out = append(out, entry)
		}
	}
	return append(out, "PWD="+filepath.Clean(absolutePath(p.options.Directory, dir)))
}

func (p *provider) authorize(ctx context.Context, request *Request) error {
	if request.Path == "" || strings.IndexByte(request.Path, 0) >= 0 || strings.IndexByte(request.Dir, 0) >= 0 ||
		request.NullRead|request.NullWrite > 7 || request.Setsid && request.Setpgid {
		return os.ErrInvalid
	}
	for _, entries := range [][]string{request.Args, request.Env} {
		for _, entry := range entries {
			if strings.IndexByte(entry, 0) >= 0 {
				return os.ErrInvalid
			}
		}
	}
	if request.Env == nil {
		request.Env = p.options.Environ
		if request.UpdatePWD && request.Dir != "" {
			request.Env = p.defaultEnv(request.Dir)
		}
	}
	dir, err := p.directory(request.Dir)
	if err != nil {
		return err
	}
	request.Dir = dir
	// With no program policy the native launch resolves the path in dir.
	if p.programs != nil || p.options.Authorize != nil {
		request.Path, err = p.executable(dir, request.Path)
		if err != nil {
			return err
		}
	}
	if check := p.options.Authorize; check != nil {
		snapshot := *request
		snapshot.Args = slices.Clone(request.Args)
		snapshot.Env = slices.Clone(request.Env)
		if err = check(ctx, snapshot); err != nil {
			return os.ErrPermission
		}
	}
	return ctx.Err()
}
