package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/build"
	"os"
	"os/exec"
	"strconv"
	"strings"
)

type packageInfo struct {
	Dir   string
	Name  string
	Error *struct{ Err string }
}

func (pkg *sourcePackage) packageInfo(path string) (packageInfo, error) {
	info, err := pkg.lookupPackage(path)
	if err != nil {
		return packageInfo{}, err
	}
	if info.Error != nil {
		return packageInfo{}, fmt.Errorf("resolve import %q: %s", path, info.Error.Err)
	}
	if info.Dir == "" || info.Name == "" {
		return packageInfo{}, fmt.Errorf("resolve import %q: no package source", path)
	}
	return info, nil
}

func (pkg *sourcePackage) lookupPackage(path string) (packageInfo, error) {
	key := pkg.dir + "\x00" + path
	if info, ok := pkg.metadata[key]; ok {
		return info, nil
	}
	args := []string{"list", "-e", "-json", "-find", "-mod=readonly"}
	if len(build.Default.BuildTags) > 0 {
		args = append(args, "-tags="+strings.Join(build.Default.BuildTags, ","))
	}
	args = append(args, path)
	cmd := exec.Command("go", args...)
	cmd.Dir = pkg.dir
	cmd.Env = append(os.Environ(), "GOOS="+build.Default.GOOS, "GOARCH="+build.Default.GOARCH)
	output, err := cmd.Output()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && len(exitErr.Stderr) > 0 {
			return packageInfo{}, fmt.Errorf("resolve import %q: %w: %s", path, err, strings.TrimSpace(string(exitErr.Stderr)))
		}
		return packageInfo{}, fmt.Errorf("resolve import %q: %w", path, err)
	}
	var info packageInfo
	if err := json.Unmarshal(output, &info); err != nil {
		return packageInfo{}, fmt.Errorf("resolve import %q: %w", path, err)
	}
	pkg.metadata[key] = info
	return info, nil
}

func (pkg *sourcePackage) sourceImports(file *ast.File) map[string]string {
	if names, ok := pkg.names[file]; ok {
		return names
	}
	names := map[string]string{}
	for _, spec := range file.Imports {
		path, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			continue
		}
		name := ""
		if spec.Name != nil {
			name = spec.Name.Name
		} else if info, err := pkg.packageInfo(path); err == nil {
			name = info.Name
		}
		if name != "" && name != "_" && name != "." {
			names[name] = path
		}
	}
	pkg.names[file] = names
	return names
}

// importPackage locates an imported package with the Go tool, then parses its
// source. It never builds or runs the importing application.
func (pkg *sourcePackage) importPackage(path string) (*sourcePackage, error) {
	if cached, ok := pkg.imports[path]; ok {
		return cached, nil
	}
	info, err := pkg.packageInfo(path)
	if err != nil {
		return nil, err
	}
	imported, err := readPackageSource(info.Dir, path, pkg.fset, pkg.imports, pkg.metadata)
	if err != nil {
		return nil, fmt.Errorf("resolve import %q: %w", path, err)
	}
	imported.root = pkg.root
	pkg.imports[path] = imported
	return imported, nil
}
