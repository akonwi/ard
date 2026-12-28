package gobuild

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/akonwi/ard/compiler/toolchain"
)

// listPackage is a package as `go list -json` reports it.
type listPackage struct {
	ImportPath     string
	Name           string
	Dir            string
	Export         string
	DefaultGODEBUG string
	Standard       bool
	Module         *listModule
	GoFiles        []string
	IgnoredGoFiles []string
	CgoFiles       []string
	CFiles         []string
	CXXFiles       []string
	MFiles         []string
	FFiles         []string
	SFiles         []string
	SwigFiles      []string
	SwigCXXFiles   []string
	SysoFiles      []string
	EmbedFiles     []string
	Imports        []string
	ImportMap      map[string]string
}

// listModule is a module as `go list -json` reports it.
type listModule struct {
	Path      string
	Version   string
	GoMod     string
	Sum       string
	GoVersion string
	Main      bool
	Replace   *listModule
}

const listFields = "ImportPath,Name,Dir,DefaultGODEBUG,Standard,Module,GoFiles,IgnoredGoFiles,CgoFiles,CFiles,CXXFiles,MFiles,FFiles,SFiles,SwigFiles,SwigCXXFiles,SysoFiles,EmbedFiles,Imports,ImportMap"

// resolve returns the package path imp names in p.
func (p *listPackage) resolve(imp string) string {
	if resolved, ok := p.ImportMap[imp]; ok {
		return resolved
	}
	return imp
}

// pureGo reports whether the compiler alone can build p: it has Go files and
// nothing that needs cgo, an assembler, a C compiler or an embed config.
func (p *listPackage) pureGo() bool {
	return len(p.CgoFiles)+len(p.CFiles)+len(p.CXXFiles)+len(p.MFiles)+len(p.FFiles)+
		len(p.SFiles)+len(p.SwigFiles)+len(p.SwigCXXFiles)+len(p.SysoFiles)+len(p.EmbedFiles) == 0
}

// plan divides a program's packages between Ard and the go command.
type plan struct {
	dir      string
	packages []*listPackage // dependencies first, the main package last
	byPath   map[string]*listPackage
	main     *listPackage
	// own holds the packages Ard compiles. Everything else, and anything
	// a package outside it imports, is built by the go command.
	own map[string]bool
}

// newPlan gives Ard the main module's pure Go packages outside goBuilt, then
// hands back to the go command any of them that a go-built package imports,
// since the go command cannot use an archive it did not build.
func newPlan(dir string, packages []*listPackage, goBuilt []string) (*plan, error) {
	if len(packages) == 0 {
		return nil, errors.New("go list reported no packages")
	}
	p := &plan{dir: dir, packages: packages, byPath: map[string]*listPackage{}, own: map[string]bool{}}
	for _, pkg := range packages {
		p.byPath[pkg.ImportPath] = pkg
	}
	p.main = packages[len(packages)-1]
	if p.main.Name != "main" {
		return nil, fmt.Errorf("%s is not a main package", p.main.ImportPath)
	}
	for _, pkg := range packages {
		if pkg.Module != nil && pkg.Module.Main && !pkg.Standard && pkg.pureGo() && !underAny(dir, pkg.Dir, goBuilt) {
			p.own[pkg.ImportPath] = true
		}
	}
	for changed := true; changed; {
		changed = false
		for _, pkg := range packages {
			if p.own[pkg.ImportPath] {
				continue
			}
			for _, imp := range pkg.Imports {
				if path := pkg.resolve(imp); p.own[path] {
					delete(p.own, path)
					changed = true
				}
			}
		}
	}
	return p, nil
}

// goBuilt returns the packages the go command builds, in dependency order.
func (p *plan) goBuilt() []*listPackage {
	var built []*listPackage
	for _, pkg := range p.packages {
		if !p.own[pkg.ImportPath] && pkg.ImportPath != "unsafe" {
			built = append(built, pkg)
		}
	}
	return built
}

// underAny reports whether pkgDir is one of dirs, relative to root, or
// inside one.
func underAny(root, pkgDir string, dirs []string) bool {
	rel, err := filepath.Rel(root, pkgDir)
	if err != nil {
		return false
	}
	rel = filepath.ToSlash(rel)
	for _, dir := range dirs {
		dir = strings.Trim(filepath.ToSlash(dir), "/")
		if rel == dir || strings.HasPrefix(rel, dir+"/") {
			return true
		}
	}
	return false
}

// goList runs `go list` and decodes the packages it prints.
func goList(ctx context.Context, tc toolchain.Toolchain, dir string, env []string, stderr io.Writer, args ...string) ([]*listPackage, error) {
	cmd := tc.Command(dir, env, append([]string{"list"}, args...)...)
	var errOut bytes.Buffer
	cmd.Stderr = &errOut
	out, err := runContext(ctx, cmd)
	if err != nil {
		if stderr != nil {
			stderr.Write(errOut.Bytes())
		}
		return nil, &BuildError{Step: "go list", Err: err}
	}
	var packages []*listPackage
	dec := json.NewDecoder(bytes.NewReader(out))
	for dec.More() {
		pkg := new(listPackage)
		if err := dec.Decode(pkg); err != nil {
			return nil, fmt.Errorf("go list: %v", err)
		}
		packages = append(packages, pkg)
	}
	return packages, nil
}

// runContext runs cmd and returns its standard output, stopping it when ctx
// is done.
func runContext(ctx context.Context, cmd *exec.Cmd) ([]byte, error) {
	var stdout bytes.Buffer
	if cmd.Stdout == nil {
		cmd.Stdout = &stdout
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		return stdout.Bytes(), err
	case <-ctx.Done():
		cmd.Process.Kill()
		<-done
		return nil, ctx.Err()
	}
}
