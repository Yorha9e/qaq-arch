package contractaudit

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

var (
	goPackagePattern = regexp.MustCompile(`option\s+go_package\s*=\s*"([^"]+)"\s*;`)
	servicePattern   = regexp.MustCompile(`(?m)^\s*service\s+[A-Za-z_][A-Za-z0-9_]*\s*\{`)
)

func auditProtobufGeneratedFiles(root string) ([]string, error) {
	protoDir := filepath.Join(root, "api", "proto")
	var protoFiles []string
	if err := filepath.WalkDir(protoDir, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if !entry.IsDir() && strings.EqualFold(filepath.Ext(entry.Name()), ".proto") {
			protoFiles = append(protoFiles, path)
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read protobuf directory: %w", err)
	}
	if len(protoFiles) == 0 {
		return nil, errors.New("no .proto files found")
	}
	sort.Strings(protoFiles)

	var generated []string
	var failures []error
	for _, protoFile := range protoFiles {
		content, err := os.ReadFile(protoFile)
		if err != nil {
			failures = append(failures, fmt.Errorf("read %s: %w", protoFile, err))
			continue
		}
		match := goPackagePattern.FindSubmatch(content)
		if len(match) != 2 {
			failures = append(failures, fmt.Errorf("%s has no go_package option", protoFile))
			continue
		}
		goPackage := strings.SplitN(string(match[1]), ";", 2)[0]
		const generatedRoot = "/api/gen/go/"
		index := strings.Index(goPackage, generatedRoot)
		if index < 0 {
			failures = append(failures, fmt.Errorf("%s go_package %q is not under api/gen/go", protoFile, goPackage))
			continue
		}
		packageDir := filepath.FromSlash(goPackage[index+len(generatedRoot):])
		baseName := strings.TrimSuffix(filepath.Base(protoFile), filepath.Ext(protoFile))
		expected := []string{filepath.Join(packageDir, baseName+".pb.go")}
		if servicePattern.Match(content) {
			expected = append(expected, filepath.Join(packageDir, baseName+"_grpc.pb.go"))
		}
		for _, relative := range expected {
			path := filepath.Join(root, "api", "gen", "go", relative)
			info, err := os.Stat(path)
			if err != nil {
				failures = append(failures, fmt.Errorf("generated file for %s is missing: %s", protoFile, path))
				continue
			}
			if !info.Mode().IsRegular() || info.Size() == 0 {
				failures = append(failures, fmt.Errorf("generated file for %s is not a non-empty regular file: %s", protoFile, path))
				continue
			}
			rootRelative, err := filepath.Rel(root, path)
			if err != nil {
				failures = append(failures, fmt.Errorf("resolve generated file %s: %w", path, err))
				continue
			}
			generated = append(generated, filepath.ToSlash(rootRelative))
		}
	}
	sort.Strings(generated)
	return generated, errors.Join(failures...)
}
